package backup

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"time"

	"roostack.cloud/roostack/internal/activity"
	"roostack.cloud/roostack/internal/agent"
	"roostack.cloud/roostack/internal/generate"
	"roostack.cloud/roostack/internal/kept"
	"roostack.cloud/roostack/internal/machine"
	"roostack.cloud/roostack/internal/parked"
	"roostack.cloud/roostack/internal/pkgspec"
)

// Units starts and stops a service's systemd units.
type Units interface {
	Stop(ctx context.Context, units ...string) error
	Start(ctx context.Context, units ...string) error
}

// unitResetter clears units systemd has given up on (internal/systemd);
// Units that can't, such as tests' fakes, start them as they are.
type unitResetter interface {
	ResetFailed(ctx context.Context, units ...string) error
}

// start starts units, first clearing any that systemd has given up on: a
// service that crash-looped before its restore is often why it's being
// restored, and systemd refuses to start it again until it's reset.
func (r *Restorer) start(ctx context.Context, units ...string) error {
	if rf, ok := r.Units.(unitResetter); ok {
		// A unit that isn't failed is left as it is; an error here shows
		// again, clearer, when starting it.
		rf.ResetFailed(ctx, units...)
	}
	return r.Units.Start(ctx, units...)
}

// Restorer puts one service's data back from a snapshot (SPEC.md §6.9).
type Restorer struct {
	Repo  *Repo
	Units Units
	// Launch runs podman commands (via systemd-run --user in production).
	Launch      func(ctx context.Context, env []string, name string, args ...string) *exec.Cmd
	RoostackBin string
	Now         func() time.Time
	// Log shows the restore's steps live in the UI (optional, per run).
	Log *activity.Log
	// Parked keeps the service from starting meanwhile, whatever else
	// starts services, and is how a restore that's cut short is undone
	// (RecoverRestores). Optional: LoadDumps needs none.
	Parked *parked.Store
	// DBWait is how long a database may take to answer before its dump is
	// loaded (dbStartWait if 0).
	DBWait time.Duration
}

// dbStartWait is long enough for a database container to make its first,
// empty database on a slow disk.
const dbStartWait = 5 * time.Minute

// RestoreResult says what happened, for the person running the restore.
type RestoreResult struct {
	Snapshot Snapshot
	// MovedAside maps each data directory to where its previous contents
	// were moved. Nothing is deleted; remove them once happy.
	MovedAside map[string]string
}

// DumpsError is a restore whose files are back from the backup but whose
// databases couldn't be loaded: the service must stay stopped until the
// Owner chooses what to do (SPEC.md §6.9, "A restore that didn't
// finish"). Its data from before is in the .before-restore folders.
type DumpsError struct{ Err error }

func (e *DumpsError) Error() string {
	return "restoring databases: " + e.Err.Error() + " (the previous data is in the .before-restore directories)"
}

func (e *DumpsError) Unwrap() error { return e.Err }

// NotLoadedMsg is a restore log's last line when a service's files are back
// from the backup taken at taken, but its databases didn't load (the
// Owner's wording, 2026-10-22).
func NotLoadedMsg(title string, taken time.Time) string {
	return fmt.Sprintf("%s's files are back from the backup of %s, but its database couldn't be loaded, so Roostack is keeping it stopped. "+
		"Choose what to do on %s's page.", title, taken.Local().Format("Mon 2 Jan 15:04"), title)
}

// RestoreService restores a service from one of its snapshots ("" = the
// latest).
//
// The service is stopped, its current data directories and live databases
// are moved aside, the snapshot is restored, databases start empty and are
// put back from their dumps, and the service is started again. If getting
// the files back fails, the original directories are put back. A database
// moved aside is its only copy of what changed since the backup, as a
// backup holds its dump and not its folder (SPEC.md §6.9, "What a restore
// keeps").
func (r *Restorer) RestoreService(ctx context.Context, svc *generate.Output, snapshotID string) (*RestoreResult, error) {
	snap, err := r.Repo.ServiceSnapshot(ctx, svc.Service, snapshotID)
	if err != nil {
		return nil, err
	}
	dirs := svc.Backup.Include
	if len(dirs) == 0 {
		return nil, fmt.Errorf("%s has no backed-up data", svc.Service)
	}
	r.Log.Printf("Backup taken %s (%s)", snap.Time.Local().Format("2006-01-02 15:04"), snap.Short)
	res := &RestoreResult{Snapshot: *snap, MovedAside: map[string]string{}}
	at := r.Now()
	var swaps []parked.Swap
	for _, dir := range svc.Backup.KeptDirs() {
		_, err := os.Stat(dir)
		swaps = append(swaps, parked.Swap{Dir: dir, Aside: dir + kept.Suffix(kept.BeforeRestore, "", at), Had: err == nil,
			Partial: dir + kept.Suffix(kept.FailedRestore, "", at)})
	}
	done, err := r.stop(ctx, svc, parked.Service{Kind: parked.Restore, Backup: snap.ID, Taken: snap.Time, Swaps: swaps})
	if err != nil {
		return nil, err
	}
	defer done()
	r.Log.Step("Moving the current data aside (nothing will be deleted)")
	for _, w := range swaps {
		if !w.Had {
			continue
		}
		if err := os.Rename(w.Dir, w.Aside); err != nil {
			return nil, r.undo(ctx, svc, swaps, fmt.Errorf("moving %s aside: %w", w.Dir, err))
		}
		res.MovedAside[w.Dir] = w.Aside
		r.Log.Printf("%s → %s", w.Dir, w.Aside)
	}

	r.Log.Step("Restoring files from the backup")
	for _, dir := range dirs {
		if !slices.Contains(snap.Paths, dir) {
			// It didn't exist when the backup was made (e.g. no media yet),
			// so it doesn't now either.
			r.Log.Printf("%s (not in the backup: it was empty)", dir)
			continue
		}
		r.Log.Printf("%s", dir)
		err := r.Repo.RestoreDir(ctx, snap.ID, dir)
		if err != nil {
			return nil, r.undo(ctx, svc, swaps, err)
		}
	}

	r.sayLoading(svc)
	for _, step := range svc.Backup.Prepare {
		if step.DataDir == "" {
			continue
		}
		// Its container needs the folder there to start, and will make an
		// empty database in it.
		if err := os.MkdirAll(step.DataDir, 0o750); err != nil {
			return res, r.notLoaded(svc, res, err)
		}
	}
	if err = r.allowDatabases(ctx, svc); err == nil {
		err = r.LoadDumps(ctx, svc)
	}
	if err != nil {
		return res, r.notLoaded(svc, res, err)
	}
	if err := r.unpark(ctx, svc.Service); err != nil {
		return res, err
	}
	r.Log.Step("Starting %s", svc.Service)
	if err := r.start(ctx, svc.Units...); err != nil {
		return res, fmt.Errorf("starting %s: %w", svc.Service, err)
	}
	return res, nil
}

// stop keeps a service from starting until its data is whole again
// (parked), and stops it. done ends this process's claim on the work. If
// it fails, the service may be stopped, and is started again.
func (r *Restorer) stop(ctx context.Context, svc *generate.Output, p parked.Service) (done func(), err error) {
	done = func() {}
	if r.Parked != nil {
		if done, err = r.Parked.Lock(svc.Service); err != nil {
			return nil, err
		}
		p.Service, p.Units, p.Stage, p.Since, p.PID = svc.Service, svc.Units, parked.Placing, r.Now(), os.Getpid()
		if err := r.Parked.Park(ctx, p); err != nil {
			done()
			return nil, fmt.Errorf("keeping %s stopped: %w", svc.Service, err)
		}
	}
	r.Log.Step("Stopping %s", svc.Service)
	if err := r.Units.Stop(ctx, svc.Units...); err != nil {
		ctx := context.WithoutCancel(ctx)
		if uerr := r.unpark(ctx, svc.Service); uerr == nil {
			r.start(ctx, svc.Units...)
		}
		done()
		return nil, fmt.Errorf("stopping %s: %w", svc.Service, err)
	}
	return done, nil
}

// unpark lets a service start again.
func (r *Restorer) unpark(ctx context.Context, service string) error {
	if r.Parked == nil {
		return nil
	}
	return r.Parked.Clear(ctx, service)
}

// allowDatabases lets a stopped service's databases start, for loading them.
func (r *Restorer) allowDatabases(ctx context.Context, svc *generate.Output) error {
	var units []string
	for _, step := range svc.Backup.Prepare {
		if step.Container != "" {
			units = append(units, step.Container+".service")
		}
	}
	if r.Parked == nil || len(units) == 0 {
		return nil
	}
	return r.Parked.Allow(ctx, svc.Service, units...)
}

// notLoaded is a restore whose databases didn't load. The service stays
// stopped until the controller has taken that over (instance.Hold).
func (r *Restorer) notLoaded(svc *generate.Output, res *RestoreResult, cause error) error {
	if r.Parked != nil {
		err := r.Parked.Update(svc.Service, func(p *parked.Service) {
			p.Stage, p.Error, p.Kept = parked.NotLoaded, cause.Error(), nil
			if k := res.firstKept(svc); k != "" {
				p.Kept = []string{k}
			}
		})
		if err != nil {
			r.Log.Printf("%v", err)
		}
	}
	return &DumpsError{Err: cause}
}

// firstKept is where the first of the service's folders went, for PutBack.
func (res *RestoreResult) firstKept(svc *generate.Output) string {
	for _, dir := range svc.Backup.Include {
		if aside := res.MovedAside[dir]; aside != "" {
			return aside
		}
	}
	return ""
}

// ServiceSnapshot finds a backup of a service by ID, or its latest ("" or
// "latest").
func (r *Repo) ServiceSnapshot(ctx context.Context, service, id string) (*Snapshot, error) {
	snaps, err := r.Snapshots(ctx, TagRoostack, ServiceTag(service))
	if err != nil {
		return nil, err
	}
	if len(snaps) == 0 {
		return nil, fmt.Errorf("there's no backup of %s yet", service)
	}
	slices.SortFunc(snaps, func(a, b Snapshot) int { return a.Time.Compare(b.Time) })
	if id == "" || id == "latest" {
		return &snaps[len(snaps)-1], nil
	}
	for i := range snaps {
		if snaps[i].ID == id || snaps[i].Short == id || strings.HasPrefix(snaps[i].ID, id) {
			return &snaps[i], nil
		}
	}
	return nil, fmt.Errorf("no backup with ID %q", id)
}

// undo puts the original data back after a failed restore or put back, and
// starts the service again, as it was before. The error adds to cause
// whether that worked, so nobody is told their data is back when it isn't.
// What had replaced it is moved out of the way rather than deleted: its
// files may belong to container users that can't be removed from here.
func (r *Restorer) undo(ctx context.Context, svc *generate.Output, swaps []parked.Swap, cause error) error {
	// Even if the work was cancelled.
	ctx = context.WithoutCancel(ctx)
	r.Log.Step("Putting the current data back")
	if err := parked.SwapBack(swaps); err != nil {
		r.Log.Printf("%v", err)
		if r.Parked != nil {
			perr := r.Parked.Update(svc.Service, func(p *parked.Service) { p.Stage, p.Error = parked.Stuck, err.Error() })
			if perr != nil {
				r.Log.Printf("%v", perr)
			}
		}
		return fmt.Errorf("%w; putting your data back failed too, so %s stays stopped: %w", cause, svc.Service, err)
	}
	if err := r.unpark(ctx, svc.Service); err != nil {
		return fmt.Errorf("%w; your data was put back unchanged, but %s can't start yet: %w", cause, svc.Service, err)
	}
	r.Log.Step("Starting %s again", svc.Service)
	if err := r.start(ctx, svc.Units...); err != nil {
		return fmt.Errorf("%w; your data was put back unchanged, but starting %s again failed: %w", cause, svc.Service, err)
	}
	return fmt.Errorf("%w; your data was put back unchanged", cause)
}

// RecoverRestores puts right the restores and put backs of this server's
// that ended with the process doing them (Roostack or the server
// restarted, or a roostack restore was stopped): the service's data from
// before goes back, whatever stage the work had reached, and the service
// can start again at the next apply. The controller is told (parked.Undone).
// It tries again one whose data couldn't go back, and reports whether any
// service can start again now.
//
// undoKeys puts back the secrets that were swapped with the data.
func RecoverRestores(ctx context.Context, store parked.Store, units Units, undoKeys func(context.Context, []parked.Swap) error, log *slog.Logger) (undone bool) {
	all, err := store.List()
	if err != nil {
		log.Error("reading which services are stopped for a restore", "err", err)
		return false
	}
	for _, p := range all {
		// A file that can't be read says nothing about whose it is.
		if p.Lab || p.Stage == parked.Undone || p.Stage == parked.NotLoaded || p.Kind == "" {
			continue
		}
		done, err := store.Lock(p.Service)
		if err != nil {
			continue // a command is still at it (roostack restore)
		}
		// Its commands may have outlived it: restic, and Roostack's helper,
		// in units of their own.
		stop := slices.Clone(p.Units)
		if p.PID != os.Getpid() {
			stop = append(stop, fmt.Sprintf("roostack-restic-%d-*.service", p.PID), fmt.Sprintf("roostack-roostack-%d-*.service", p.PID))
		}
		err = units.Stop(ctx, stop...)
		if err == nil {
			err = parked.SwapBack(p.Swaps)
		}
		if err == nil && len(p.Keys) > 0 {
			err = undoKeys(ctx, p.Keys)
		}
		if err == nil {
			err = store.Undo(ctx, p)
		}
		if err != nil {
			log.Error("undoing a restore that was cut short", "service", p.Service, "err", err)
			if serr := store.Update(p.Service, func(p *parked.Service) { p.Stage, p.Error = parked.Stuck, err.Error() }); serr != nil {
				log.Error("recording that", "service", p.Service, "err", serr)
			}
		} else {
			undone = true
			log.Warn("a restore was cut short, so the data from before it is back", "service", p.Service)
		}
		done()
	}
	return undone
}

// LoadDumps puts each database back from its dump in the service's data
// (after a restore, or a move through a backup). The service's containers
// must be stopped; the database's own is started for it.
func (r *Restorer) LoadDumps(ctx context.Context, svc *generate.Output) error {
	return r.loadDumps(ctx, svc, nil)
}

// loadDumps is LoadDumps, leaving out the databases and files keep says
// are already what they should be (PutBack).
func (r *Restorer) loadDumps(ctx context.Context, svc *generate.Output, keep func(generate.PrepareStep) bool) error {
	for _, step := range svc.Backup.Prepare {
		if keep != nil && keep(step) {
			continue
		}
		switch step.Type {
		case generate.StepMachine:
			if err := machine.Restore(step.Source); err != nil {
				return err
			}
		case pkgspec.DBSQLite:
			// The live file was excluded from the backup; the consistent copy
			// becomes the live database.
			if err := r.run(ctx, nil, "podman", "unshare", r.RoostackBin, "backup-helper", "sqlite-restore", step.Target, step.Source); err != nil {
				return err
			}
		case pkgspec.DBPostgres:
			if err := r.start(ctx, step.Container+".service"); err != nil {
				return err
			}
			// Over TCP: while it makes a new database, a Postgres container
			// answers only on its socket, then restarts.
			if err := r.waitForDB(ctx, step, "pg_isready", "-h", "127.0.0.1", "-U", step.User, "-d", step.Database); err != nil {
				return err
			}
			dump, err := os.Open(step.Target)
			if err != nil {
				return err
			}
			err = r.run(ctx, dump, "podman", "exec", "-i", step.Container,
				"pg_restore", "--clean", "--if-exists", "--no-owner",
				"--username="+step.User, "--dbname="+step.Database)
			dump.Close()
			if err != nil {
				return err
			}
		case pkgspec.DBMySQL, pkgspec.DBMariaDB:
			if err := r.start(ctx, step.Container+".service"); err != nil {
				return err
			}
			// Over TCP, as the same goes for MySQL and MariaDB. The app's
			// user exists only once a new database is ready.
			if err := r.waitForDB(ctx, step, "sh", "-c", generate.MySQLCommand(step.Type, "client")+` -h 127.0.0.1 -u "$1" -e "DO 1"`,
				"ready", step.User); err != nil {
				return err
			}
			// The app's user may drop and recreate its own database and
			// schemas: what the app made since the backup goes, then the
			// dump goes in. A dump with its schemas makes them itself, as
			// they were (--databases); one from before has only the
			// database's tables. Then schemas the package has but the
			// backup didn't are made empty, as its database container's
			// start would. Names are letters, digits and _
			// (generate.mysqlIdent, pkgspec's schemaRe), so they need no
			// quoting.
			dump, err := os.Open(step.Target)
			if err != nil {
				return err
			}
			before := "DROP DATABASE IF EXISTS " + step.Database + "; CREATE DATABASE " + step.Database
			after := "DO 1"
			for _, s := range step.Schemas {
				before += "; DROP DATABASE IF EXISTS " + s
				after += "; CREATE DATABASE IF NOT EXISTS " + s
			}
			client := "(" + generate.MySQLCommand(step.Type, "client") + ` -h 127.0.0.1 -u "$1"`
			err = r.run(ctx, dump, "podman", "exec", "-i", step.Container, "sh", "-c",
				client+` -e "$2") && `+client+` "$3") && `+client+` -e "$4")`,
				"restore", step.User, before, step.Database, after)
			dump.Close()
			if err != nil {
				return err
			}
		}
	}
	return nil
}

// waitForDB runs a command in a database's container until it succeeds,
// or says what it last said once the wait is over.
func (r *Restorer) waitForDB(ctx context.Context, step generate.PrepareStep, check ...string) error {
	wait := r.DBWait
	if wait == 0 {
		wait = dbStartWait
	}
	deadline := time.Now().Add(wait)
	for {
		err := r.run(ctx, nil, "podman", append([]string{"exec", "-i", step.Container}, check...)...)
		if err == nil {
			return nil
		}
		if time.Now().After(deadline) {
			return fmt.Errorf("%s didn't answer within %s: %w", step.Container, wait, err)
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(time.Second):
		}
	}
}

func (r *Restorer) run(ctx context.Context, stdin *os.File, name string, args ...string) error {
	cmd := r.Launch(ctx, nil, name, args...)
	if stdin != nil {
		cmd.Stdin = stdin
	}
	out, err := cmd.CombinedOutput()
	if err != nil {
		return fmt.Errorf("%s %s: %w: %s", name, strings.Join(args, " "), err, strings.TrimSpace(string(out)))
	}
	return nil
}

// PutBack puts a copy a restore on this server kept (kept.Copy, not
// Whole) back in place of a service's data, with the copies of its other
// folders from the same moment, and its databases from the dumps among
// them (SPEC.md §8.4: every kept copy can be put back). A database kept
// whole goes back as it was: its dump, from the backup before, is older.
// The data it replaces is kept in turn (kept.BeforePutBack), so changing
// one's mind again is a put back too. The service is stopped meanwhile and
// started again.
func (r *Restorer) PutBack(ctx context.Context, svc *generate.Output, path string) error {
	f, err := keptInside(svc, path)
	if err != nil {
		return err
	}
	suffix := strings.TrimPrefix(f.Path, f.Of)
	now := kept.Suffix(kept.BeforePutBack, "", r.Now())
	whole := map[string]bool{}
	var swaps []parked.Swap
	for _, dir := range svc.Backup.KeptDirs() {
		if _, err := os.Stat(dir + suffix); err != nil {
			continue
		}
		whole[dir] = true
		_, err := os.Stat(dir)
		swaps = append(swaps, parked.Swap{Dir: dir, Aside: dir + now, Had: err == nil, From: dir + suffix})
	}
	done, err := r.stop(ctx, svc, parked.Service{Kind: parked.PutBack, Swaps: swaps})
	if err != nil {
		return err
	}
	defer done()
	r.Log.Step("Putting the kept copy back (what's there now will be kept)")
	for _, w := range swaps {
		if w.Had {
			if err := os.Rename(w.Dir, w.Aside); err != nil {
				return r.undo(ctx, svc, swaps, err)
			}
			r.Log.Printf("%s → %s", w.Dir, w.Aside)
		}
		if err := os.Rename(w.From, w.Dir); err != nil {
			return r.undo(ctx, svc, swaps, err)
		}
		r.Log.Printf("%s → %s", w.From, w.Dir)
	}
	r.sayLoading(svc)
	if err := r.allowDatabases(ctx, svc); err != nil {
		return r.undo(ctx, svc, swaps, err)
	}
	err = r.loadDumps(ctx, svc, func(step generate.PrepareStep) bool {
		if step.Type == pkgspec.DBSQLite {
			// Live in the data that went back, unless that's a backup's,
			// which leaves it out.
			_, err := os.Stat(step.Source)
			return err == nil
		}
		if step.Type == generate.StepMachine {
			_, err := os.Stat(filepath.Join(step.Source, agent.MachineDisk))
			return err == nil
		}
		return whole[step.DataDir]
	})
	if err != nil {
		// Its databases may be running, on the folders going back.
		if serr := r.Units.Stop(context.WithoutCancel(ctx), svc.Units...); serr != nil {
			return errors.Join(err, serr)
		}
		return r.undo(ctx, svc, swaps, err)
	}
	if err := r.unpark(ctx, svc.Service); err != nil {
		return err
	}
	r.Log.Step("Starting %s", svc.Service)
	return r.start(ctx, svc.Units...)
}

// keptInside is the kept folder at path, if it's one of a service's
// backed-up folders that can go back (kept.Find).
func keptInside(svc *generate.Output, path string) (kept.Folder, error) {
	copies, err := kept.Find(nil, map[string][]string{svc.Service: svc.Backup.KeptDirs()})
	if err != nil {
		return kept.Folder{}, err
	}
	f, ok := kept.Parse(path)
	if !ok || !slices.ContainsFunc(copies, func(c kept.Copy) bool { return c.Has(path) && c.Why.CanGoBack() }) {
		return kept.Folder{}, fmt.Errorf("%s is not a copy of %s's data that can be put back", path, svc.Service)
	}
	return f, nil
}

// SQLiteRestore replaces a live SQLite database with a backed-up copy. The
// app must be stopped. Its stale -wal/-shm files are removed first, since
// they belong to the old database. The new file gets the owner of its
// directory (restored with its original owner), so apps running as a
// non-root container user can still write to it. Runs inside podman
// unshare via `roostack backup-helper sqlite-restore`.
func SQLiteRestore(ctx context.Context, src, dst string) error {
	for _, f := range []string{dst + "-wal", dst + "-shm"} {
		if err := os.Remove(f); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
	}
	if err := SQLiteCopy(ctx, src, dst); err != nil {
		return err
	}
	dir, err := os.Stat(filepath.Dir(dst))
	if err != nil {
		return err
	}
	if st, ok := dir.Sys().(*syscall.Stat_t); ok {
		if err := os.Chown(dst, int(st.Uid), int(st.Gid)); err != nil && !errors.Is(err, os.ErrPermission) {
			return err
		}
	}
	return nil
}

// sayLoading starts the step that puts back what a backup keeps copies of.
func (r *Restorer) sayLoading(svc *generate.Output) {
	switch steps := svc.Backup.Prepare; {
	case len(steps) == 0:
	case steps[0].Type == generate.StepMachine:
		r.Log.Step("Putting the virtual machine's disk back")
	default:
		r.Log.Step("Putting the database back")
	}
}
