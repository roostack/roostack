package node

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"

	"roostack.cloud/roostack/internal/activity"
	"roostack.cloud/roostack/internal/backup"
	"roostack.cloud/roostack/internal/fsutil"
	"roostack.cloud/roostack/internal/generate"
	"roostack.cloud/roostack/internal/importer"
	"roostack.cloud/roostack/internal/parked"
	"roostack.cloud/roostack/internal/pkgspec"
	"roostack.cloud/roostack/internal/state"
	"roostack.cloud/roostack/internal/usererr"
	"roostack.cloud/roostack/units"
)

// The copy and the switch (SPEC.md §8.4, docs/MIGRATION-PLAN.md §3.7):
// each storage brought is copied into the service's staging folders
// (<data>.incoming/<storage>, as a move's are) and each dump beside them as
// its database's backup dump (db-dump/<database>.sql) while everything
// runs, again and again; the switch stops the service, copies once more,
// puts the copy in place (the data there aside, as .before-import-<time>),
// loads the dumps with the restore loader, and starts it.

// keptImport names a service's data set aside by a switch.
const keptImport = ".before-import-"

// importSaveEvery is how often a copy's progress is saved, so a restart
// knows how far it got.
const importSaveEvery = 10 * time.Second

func (x localImports) CopyImport(ctx context.Context, service string) error {
	s, err := x.importService(service)
	if err != nil {
		return err
	}
	if st := x.loadImport(ctx, service); !st.Check.Ready() {
		return usererr.New("Check your files first: the copy will start once the check finds nothing in the way.")
	}
	return x.startImportRun(service, func(ctx context.Context) { x.runImportCopy(ctx, s) })
}

// runImportCopy copies what's brought into the staging folders.
func (x localImports) runImportCopy(ctx context.Context, s state.Service) error {
	service, title := s.Name(), s.Title()
	st := x.loadImport(ctx, service)
	var act *activity.Log
	if x.n.Activity != nil {
		act = x.n.Activity.Start(activity.ImportRunFor(service), "Copying "+title+"'s data")
	}
	total := st.Check.Bytes
	cp := &ImportCopy{Running: true, Started: time.Now(), Files: st.Check.Files, Bytes: total}
	if st.Copy != nil {
		cp.Passes = st.Copy.Passes
	}
	save := func() {
		c := *cp
		x.updateImport(context.WithoutCancel(ctx), service, func(st *ImportState) error {
			st.Copy = &c
			return nil
		})
	}
	save()
	err := x.copyImport(ctx, s, st, act, func(p importer.Progress) {
		cp.Progress = p
		if time.Since(cp.Started) > importSaveEvery {
			save()
		}
	}, &cp.Progress)
	cp.Running, cp.Finished = false, time.Now()
	switch {
	case errors.Is(err, context.Canceled):
		cp.Stopped, cp.Err = true, ""
		act.Printf("Stopped: copy again to continue from here.")
	case err != nil:
		cp.Err = err.Error()
	default:
		cp.Passes++
	}
	save()
	if errors.Is(err, context.Canceled) {
		err = nil
	}
	act.Finish(err)
	return err
}

// copyImport copies each storage and dump brought; progress hears how far
// it got overall, and at is left where it ended.
func (x localImports) copyImport(ctx context.Context, s state.Service, st ImportState, act *activity.Log,
	progress func(importer.Progress), at *importer.Progress) error {
	service, p := s.Name(), s.Package
	files := importFiles(service, st)
	if files == nil {
		return fmt.Errorf("your files aren't mounted at %s", filepath.Join(importRoot, service))
	}
	base := filepath.Join(importRoot, service)
	plan := importer.Match(p, st.Setup, st.Prefixes, st.Choices, files, x.libraryFinder(s, files))
	var done importer.Progress
	for _, sp := range plan.Storage {
		dst := x.stagingDir(service, sp)
		if sp.From == "" {
			continue
		}
		act.Step("Copying %s", strings.ToLower(sp.Title[:1])+sp.Title[1:])
		act.Printf("From %s, into %s%s", sp.From, dst, excludedText(sp.Exclude))
		before := done
		got, err := importer.Copy(ctx, importer.Rel(base, sp.From), dst, sp.Exclude, func(pr importer.Progress) {
			now := before
			now.Files, now.Bytes, now.Copied = now.Files+pr.Files, now.Bytes+pr.Bytes, now.Copied+pr.Copied
			now.Now = sp.Title + ": " + pr.Now
			*at = now
			progress(now)
		})
		done.Files, done.Bytes, done.Copied, done.Removed, done.Special =
			done.Files+got.Files, done.Bytes+got.Bytes, done.Copied+got.Copied, done.Removed+got.Removed, done.Special+got.Special
		*at = done
		progress(done)
		if err != nil {
			return err
		}
		act.Printf("%s: %d files looked at, %s copied, %d removed", sp.Title, got.Files, units.Bytes(got.Copied), got.Removed)
		if err := x.chownStorage(ctx, p, sp.Name, dst); err != nil {
			return err
		}
	}
	for _, db := range plan.Databases {
		if db.From == "" {
			continue
		}
		act.Step("Copying the dump of database %s", db.Name)
		dst := filepath.Join(x.n.Lab.Paths.ServicesDir, service+staging, "db-dump", db.Name+".sql")
		if err := copyOne(importer.Rel(base, db.From), dst); err != nil {
			return err
		}
	}
	return nil
}

// stagingDir is where a storage's copy goes before the switch.
func (x localImports) stagingDir(service string, sp importer.Storage) string {
	dir := x.n.Lab.Paths.ServicesDir
	if sp.Media {
		dir = x.n.Lab.Paths.MediaDir
	}
	return filepath.Join(dir, service+staging, sp.Name)
}

// excludedText says what a copy leaves out.
func excludedText(ex []string) string {
	if len(ex) == 0 {
		return ""
	}
	return ", without " + strings.Join(ex, ", ")
}

// copyOne copies a file (a dump), unless one of the same size and time
// is there already: atomically, then with its time.
func copyOne(src, dst string) error {
	si, err := os.Stat(src)
	if err != nil {
		return err
	}
	if di, err := os.Stat(dst); err == nil && di.Size() == si.Size() && di.ModTime().Equal(si.ModTime()) {
		return nil
	}
	if err := os.MkdirAll(filepath.Dir(dst), 0o750); err != nil {
		return err
	}
	if err := fsutil.CopyFile(src, dst, 0o600); err != nil {
		return err
	}
	return os.Chtimes(dst, si.ModTime(), si.ModTime())
}

// userRe is a container's numeric user in its Quadlet lines (User=1000 or
// 1000:1000).
var userRe = regexp.MustCompile(`^(\d+)(?::(\d+))?$`)

// chownStorage gives a storage's copy the owner its containers run as
// inside, if they run as a numeric user without keep-id (their files must
// be that user's mapped ID); otherwise everything stays Roostack's, the
// containers' root, as in folders Roostack makes.
func (x localImports) chownStorage(ctx context.Context, p *pkgspec.Package, storage, dir string) error {
	for _, cn := range slices.Sorted(maps.Keys(p.Containers)) {
		c := p.Containers[cn]
		if !slices.ContainsFunc(c.Mounts, func(m pkgspec.Mount) bool { return m.Storage == storage }) {
			continue
		}
		sec := c.Quadlet["Container"]
		user, _ := sec["User"].(string)
		if ns, _ := sec["UserNS"].(string); user == "" || strings.HasPrefix(ns, "keep-id") {
			continue
		}
		m := userRe.FindStringSubmatch(user)
		if m == nil {
			continue
		}
		owner := m[1] + ":" + firstNonEmpty(m[2], m[1])
		if out, err := x.n.unshare(ctx, "chown", "-R", owner, dir).CombinedOutput(); err != nil {
			return fmt.Errorf("giving %s to user %s: %w: %s", dir, owner, err, strings.TrimSpace(string(out)))
		}
		return nil
	}
	return nil
}

func firstNonEmpty(a, b string) string {
	if a != "" {
		return a
	}
	return b
}

func (x localImports) SwitchImport(ctx context.Context, service, step string) error {
	s, err := x.importService(service)
	if err != nil {
		return err
	}
	if !slices.Contains([]string{SwitchStop, SwitchCopy, SwitchCommit, SwitchLoad, SwitchStart, SwitchUndo, SwitchFinish}, step) {
		return fmt.Errorf("no such step %q", step)
	}
	set := func(st SwitchStep) {
		x.updateImport(context.Background(), service, func(is *ImportState) error {
			is.Step = &st
			return nil
		})
	}
	set(SwitchStep{Name: step, Running: true})
	err = x.startImportRun(service, func(ctx context.Context) {
		err := x.switchStep(ctx, s, step)
		st := SwitchStep{Name: step}
		if err != nil {
			st.Err = err.Error()
		}
		set(st)
	})
	if err != nil {
		set(SwitchStep{Name: step, Err: err.Error()})
	}
	return err
}

// switchStep does one step of the switch.
func (x localImports) switchStep(ctx context.Context, s state.Service, step string) error {
	service := s.Name()
	switch step {
	case SwitchStop:
		return x.n.Park(ctx, parked.Service{Service: service, Kind: parked.Import})
	case SwitchCopy:
		var at importer.Progress
		return x.copyImport(ctx, s, x.loadImport(ctx, service), nil, func(importer.Progress) {}, &at)
	case SwitchCommit:
		st := x.loadImport(ctx, service)
		files := importFiles(service, st)
		plan := importer.Match(s.Package, st.Setup, st.Prefixes, st.Choices, files, x.libraryFinder(s, files))
		var brought []string
		for _, sp := range plan.Storage {
			if sp.From != "" {
				brought = append(brought, sp.Title)
			}
		}
		for _, db := range plan.Databases {
			if db.From != "" {
				brought = append(brought, fmt.Sprintf("database %q", db.Name))
			}
		}
		var libs []importer.Library
		for _, l := range plan.Libraries {
			if l.Library != "" {
				libs = append(libs, l)
			}
		}
		now := time.Now().Format(timeLayout)
		at := keptImport + now
		swaps, err := x.stagedSwaps(service, now)
		if err != nil {
			return err
		}
		var keys []string
		for _, k := range plan.Keys {
			if slices.Contains(st.Keys, k.Setting) {
				keys = append(keys, k.Setting)
				brought = append(brought, "the old "+k.Env)
			}
		}
		// What it's about to replace is written down first, so that a
		// restart in the middle can be undone.
		err = x.updateImport(ctx, service, func(st *ImportState) error {
			st.Kept, st.KeysKept, st.Swaps = nil, at, swaps
			return nil
		})
		if err != nil {
			return err
		}
		if err := x.n.ParkStage(ctx, service, parked.Placing); err != nil {
			return err
		}
		if err := x.commitKeys(ctx, service, keys, at); err != nil {
			return err
		}
		kept, err := commitStaged(swaps)
		x.updateImport(ctx, service, func(st *ImportState) error {
			st.Kept, st.Brought, st.BroughtLibraries = kept, brought, libs
			return nil
		})
		if err != nil {
			if len(kept) == 0 {
				// Nothing to undo but the keys: its data is where it was.
				return errors.Join(err, x.n.putBackSecrets(ctx, service, at, ""))
			}
			return err
		}
		out, err := generate.Service(x.n.currentLab(), s.Package, s.Instance)
		if err != nil {
			return err
		}
		// Its folders that weren't brought (a database's, say) are made
		// empty, as an apply would.
		return makeDirs(out.Dirs)
	case SwitchLoad:
		if err := x.loadImported(ctx, s); err != nil {
			return err
		}
		return x.n.Unpark(ctx, service, false)
	case SwitchStart:
		if err := x.n.Unpark(ctx, service, false); err != nil {
			return err
		}
		out, err := generate.Service(x.n.currentLab(), s.Package, s.Instance)
		if err != nil {
			return err
		}
		if err := makeDirs(out.Dirs); err != nil {
			return err
		}
		live, err := state.Output(x.n.currentLab(), s)
		if err != nil {
			return err
		}
		return x.n.Reconciler.Systemd.Start(ctx, live.Units...)
	case SwitchUndo:
		return x.undoImport(ctx, service)
	case SwitchFinish:
		if err := x.n.ImportAgent.UnmountImport(ctx, service); err != nil {
			x.n.Log.Warn("unmounting the copy data was brought in from", "service", service, "err", err)
		}
		x.forgetSamples(service)
		st := x.loadImport(ctx, service)
		x.finishKeys(ctx, service, len(st.Kept) > 0, st.KeysKept)
		return x.updateImport(ctx, service, func(st *ImportState) error {
			st.Switched, st.Swaps = time.Now(), nil
			return nil
		})
	}
	return nil
}

// makeDirs makes the folders of a service that aren't there.
func makeDirs(dirs []string) error {
	for _, d := range dirs {
		if err := os.MkdirAll(d, 0o750); err != nil {
			return err
		}
	}
	return nil
}

// stagedSwaps are the folders of a service that have a copy waiting to
// take their place (commitStaged). now ends the names of what's set aside.
func (x localImports) stagedSwaps(service, now string) ([]parked.Swap, error) {
	if _, err := x.n.dataDir(service, 0); err != nil {
		return nil, err
	}
	var out []parked.Swap
	for _, d := range x.n.DataDirs(service) {
		if !there(d + staging) {
			continue
		}
		// A service waiting for its data may have only the empty folders
		// its install made: nothing to keep, as the page promised.
		out = append(out, parked.Swap{Dir: d, Aside: d + keptImport + now, Had: there(d) && !onlyFolders(d),
			From: d + staging, Partial: d + ".failed-import-" + now})
	}
	return out, nil
}

func there(path string) bool { _, err := os.Lstat(path); return err == nil }

// commitStaged puts a service's staging folders in place, setting aside
// what's there; it returns where.
func commitStaged(swaps []parked.Swap) ([]string, error) {
	var kept []string
	for _, w := range swaps {
		// (Empty folders a container's user owns may not go: then they're
		// kept like data.)
		if there(w.Dir) && (w.Had || os.RemoveAll(w.Dir) != nil) {
			if err := os.Rename(w.Dir, w.Aside); err != nil {
				return kept, err
			}
			kept = append(kept, w.Aside)
		}
		if err := os.Rename(w.From, w.Dir); err != nil {
			return kept, err
		}
	}
	return kept, nil
}

// onlyFolders says whether dir holds no files, only (empty) folders.
func onlyFolders(dir string) bool {
	empty := true
	filepath.WalkDir(dir, func(_ string, e fs.DirEntry, err error) error {
		if err != nil || !e.IsDir() {
			empty = false
			return fs.SkipAll
		}
		return nil
	})
	return empty
}

// loadImported loads the dumps brought (SQLite came with its folder),
// starting only the databases; the service's units must be stopped.
func (x localImports) loadImported(ctx context.Context, s state.Service) error {
	out, err := generate.Service(x.n.currentLab(), s.Package, s.Instance)
	if err != nil {
		return err
	}
	loading := *out
	loading.Backup.Prepare = slices.DeleteFunc(slices.Clone(out.Backup.Prepare), func(st generate.PrepareStep) bool {
		_, err := os.Stat(st.Target)
		return st.Type == pkgspec.DBSQLite || err != nil
	})
	exe, err := os.Executable()
	if err != nil {
		return err
	}
	// Only its databases may start.
	var units []string
	for _, st := range loading.Backup.Prepare {
		if st.Container != "" {
			units = append(units, st.Container+".service")
		}
	}
	if len(units) > 0 {
		if err := x.n.parkedStore().Allow(ctx, s.Name(), units...); err != nil {
			return err
		}
	}
	r := &backup.Restorer{Units: x.n.Reconciler.Systemd, Launch: x.n.Launch, RoostackBin: exe}
	return r.LoadDumps(ctx, &loading)
}

// undoImport puts a service's data and keys from before the switch back,
// and lets it start again: what the switch brought is set aside in turn (as
// .failed-import-<time>). A folder the switch didn't get to stays as it is.
// It can be run again after being cut short itself.
func (x localImports) undoImport(ctx context.Context, service string) error {
	store := x.n.parkedStore()
	p, stopped, err := store.Get(service)
	switch {
	case err != nil:
		return err
	case stopped && p.Stage == parked.Copying:
		return x.n.Unpark(ctx, service, false) // nothing was replaced yet
	case stopped:
		err = x.n.StopService(ctx, service)
	default: // it had its data already
		err = x.n.Park(ctx, parked.Service{Service: service, Kind: parked.Import, Stage: parked.Placing})
	}
	if err != nil {
		return err
	}
	st := x.loadImport(ctx, service)
	var errs []error
	if st.KeysKept != "" {
		if err := x.n.putBackSecrets(ctx, service, st.KeysKept, ""); err != nil {
			errs = append(errs, fmt.Errorf("its keys from before aren't back: %w", err))
		}
	}
	for _, w := range st.Swaps {
		if !there(w.From) && there(w.Dir) && (there(w.Aside) || !w.Had) {
			if err := os.Rename(w.Dir, w.Partial); err != nil {
				errs = append(errs, err)
				continue
			}
		}
		if there(w.Aside) {
			if err := os.Rename(w.Aside, w.Dir); err != nil {
				errs = append(errs, fmt.Errorf("the data from before is still at %s: %w", w.Aside, err))
			}
		}
	}
	if err := errors.Join(errs...); err != nil {
		return err // it stays stopped, and the controller tries again
	}
	err = x.updateImport(ctx, service, func(st *ImportState) error {
		st.Swaps = nil
		return nil
	})
	if err != nil {
		return err
	}
	return x.n.Unpark(ctx, service, false)
}

// resumeImports carries on copies a restart interrupted.
func (x localImports) resumeImports(ctx context.Context) {
	x.n.mu.Lock()
	services := slices.Clone(x.n.assignment.Services)
	x.n.mu.Unlock()
	for _, s := range services {
		st := x.loadImport(ctx, s.Name())
		if st.Copy != nil && st.Copy.Running {
			x.n.Log.Info("continuing bringing data in", "service", s.Name())
			x.startImportRun(s.Name(), func(ctx context.Context) { x.runImportCopy(ctx, s) })
		}
		if st.Checking {
			x.updateImport(ctx, s.Name(), func(st *ImportState) error {
				st.Checking, st.CheckErr = false, "Roostack restarted during the check: check again."
				return nil
			})
		}
		// The controller is told, and undoes the switch.
		if st.Step != nil && st.Step.Running {
			x.updateImport(ctx, s.Name(), func(st *ImportState) error {
				st.Step = &SwitchStep{Name: st.Step.Name, Err: "Roostack restarted meanwhile"}
				return nil
			})
		}
	}
}
