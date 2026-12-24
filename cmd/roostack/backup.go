package main

import (
	"cmp"
	"context"
	"errors"
	"flag"
	"fmt"
	"os"
	"os/exec"
	"os/signal"
	"strings"
	"sync"
	"syscall"
	"time"

	"roostack.cloud/roostack/cloudapi"
	"roostack.cloud/roostack/internal/backup"
	"roostack.cloud/roostack/internal/cloudkeys"
	"roostack.cloud/roostack/internal/config"
	"roostack.cloud/roostack/internal/fsutil"
	"roostack.cloud/roostack/internal/generate"
	"roostack.cloud/roostack/internal/parked"
	"roostack.cloud/roostack/internal/podman"
	"roostack.cloud/roostack/internal/state"
	"roostack.cloud/roostack/internal/store"
	"roostack.cloud/roostack/internal/systemd"
)

const backupUsage = `Usage:
  roostack backup init                          Create the recovery key (first time) and the repository
  roostack backup run                           Back up now
  roostack backup snapshots                     List backups
  roostack backup restore <service> [-snapshot ID]
                                             Restore a service (latest backup by default).
                                             Current data will be moved aside, never deleted.

The repository is set in lab.yaml (backup.repository). Run as root or the
roostack user: started as root, it will run as the roostack user.
`

func backupCmd(args []string) error {
	if len(args) == 0 {
		fmt.Print(backupUsage)
		return errors.New("backup: missing command")
	}
	fs := flag.NewFlagSet("backup", flag.ExitOnError)
	labPath := fs.String("lab", config.Default().Paths.LabFile(), "lab config file")
	direct := fs.Bool("direct", false, "run restic and podman directly instead of via systemd-run --user (development)")
	snapshot := fs.String("snapshot", "", "backup to restore (ID from 'roostack backup snapshots'; default latest)")
	rest := args[1:]
	var target string
	if args[0] == "restore" && len(rest) > 0 && !strings.HasPrefix(rest[0], "-") {
		target, rest = rest[0], rest[1:]
	}
	fs.Parse(rest)

	lab, err := config.Load(*labPath)
	if err != nil {
		return err
	}
	if _, err := withNode(&lab); err != nil {
		return err
	}
	if lab.Backup.Repository == "" {
		return errors.New("backup: no repository configured (backup.repository in lab.yaml)")
	}
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	launch := userLaunch
	if *direct {
		launch = backup.DirectLaunch
	}
	// Only Roostack Cloud backup's keys already kept work here: new ones
	// come through Roostack while it runs.
	repo, err := newRepo(lab, launch, nil)
	if err != nil {
		return err
	}

	switch args[0] {
	case "init":
		return backupInit(ctx, lab, repo)
	case "snapshots":
		snaps, err := repo.Snapshots(ctx, backup.TagRoostack)
		if err != nil {
			return err
		}
		for _, s := range snaps {
			fmt.Printf("%s  %s  %-12s  %s\n", s.Short, s.Time.Local().Format("2006-01-02 15:04"),
				cmp.Or(s.Service(), "(server)"), strings.Join(s.Paths, " "))
		}
		return nil
	case "run":
		return backupRun(ctx, lab, repo, launch)
	case "restore":
		if target == "" {
			return errors.New("backup: restore needs a service name")
		}
		return backupRestore(ctx, lab, repo, launch, target, *snapshot)
	}
	fmt.Print(backupUsage)
	return fmt.Errorf("backup: unknown command %q", args[0])
}

// backupInit creates the recovery key if needed and initialises the
// repository. The key is shown once so it can be written down (SPEC.md §6.9).
func backupInit(ctx context.Context, lab config.Lab, repo *backup.Repo) error {
	keyFile := backup.KeyFile(lab.Paths)
	if _, err := os.Stat(keyFile); errors.Is(err, os.ErrNotExist) {
		key := backup.NewRecoveryKey()
		if err := fsutil.WritePrivate(keyFile, []byte(key+"\n")); err != nil {
			return err
		}
		fmt.Println("Recovery key (write it down or print it; without it, backups can't be restored):")
		fmt.Println()
		fmt.Println("    " + key)
		fmt.Println()
	} else if err != nil {
		return err
	}
	if err := repo.Init(ctx); err != nil {
		return err
	}
	fmt.Println("Backup repository ready:", lab.Backup.Repository)
	return nil
}

func backupRun(ctx context.Context, lab config.Lab, repo *backup.Repo, launch backupLaunch) error {
	st, err := store.Open(lab.Paths.DatabaseFile())
	if err != nil {
		return err
	}
	defer st.Close()
	deps, err := newBackupDeps(lab, st, repo, launch, diskServices(lab), nil)
	if err != nil {
		return err
	}
	// Recorded as the daemon records its own runs, so the Backups page and
	// each service's page show it too.
	deps.OnCopy = func(c backup.Copy, started time.Time, sum *backup.Summary, err error) {
		if rerr := st.RecordBackup(context.WithoutCancel(ctx), backup.RunRecord(c.Repo.URL, started, sum, err)); rerr != nil {
			fmt.Fprintln(os.Stderr, "backup: recording the copy's result:", rerr)
		}
	}
	start := time.Now()
	sum, err := backup.Run(ctx, *deps, &printReporter{})
	fmt.Println()
	if rerr := st.RecordBackup(context.WithoutCancel(ctx), backup.RunRecord(deps.Repo.URL, start, sum, err)); rerr != nil && err == nil {
		err = fmt.Errorf("backup: recording its result: %w", rerr)
	}
	if err != nil {
		return err
	}
	fmt.Printf("Backup %s done: %d new files, %d bytes added, took %s.\n",
		sum.SnapshotID[:8], sum.FilesNew, sum.DataAdded, sum.Duration.Round(1e9))
	return nil
}

// newRepo returns the configured restic repository, run inside podman
// unshare so it can read and restore files of container users. In
// Roostack Cloud backup, its keys are fetched before each command, from
// keys.
func newRepo(lab config.Lab, launch backupLaunch, keys *cloudBackupKeys) (*backup.Repo, error) {
	restic, err := exec.LookPath("restic")
	if err != nil {
		return nil, errors.New("backup: restic is not installed")
	}
	r := &backup.Repo{
		Bin: restic, URL: lab.Backup.Repository, PasswordFile: backup.KeyFile(lab.Paths),
		Env: lab.Backup.Env, LimitUploadKiB: lab.Backup.LimitUploadKiB, Launch: unshared(launch),
		Hints: backup.Hints(lab.Paths),
	}
	if lab.Backup.Cloud {
		r.Credentials = keys.cache(lab).Keys
	}
	return r, nil
}

// cloudBackupKeys is where this server's Roostack Cloud backup keys come
// from: the controller asks Cloud, and another server asks the controller.
// Its repositories are made before Roostack knows which (before the link
// to Cloud, or the lab's membership, is ready), so it's set afterwards.
// Without one, on the command line, only keys already kept work.
type cloudBackupKeys struct {
	mu     sync.Mutex
	source cloudkeys.Source
}

// set says where the keys come from.
func (k *cloudBackupKeys) set(source cloudkeys.Source) {
	k.mu.Lock()
	defer k.mu.Unlock()
	k.source = source
}

// cache keeps this server's keys (state/cloud-backup-keys.json), asking
// k's source for new ones.
func (k *cloudBackupKeys) cache(lab config.Lab) *cloudkeys.Cache {
	return &cloudkeys.Cache{Path: cloudkeys.File(lab.Paths.StateDir, "backup"),
		Source: func(ctx context.Context) (cloudapi.StorageKeys, error) {
			var source cloudkeys.Source
			if k != nil {
				k.mu.Lock()
				source = k.source
				k.mu.Unlock()
			}
			if source == nil {
				return cloudapi.StorageKeys{}, errors.New("Roostack Cloud backup's keys come through Roostack while it runs")
			}
			return source(ctx)
		}}
}

// drivePrecheck checks the backup drive is connected, when backups go on
// one (a USB drive or second disk).
func drivePrecheck(d config.BackupDrive) func() error {
	if d.UUID == "" {
		return nil
	}
	return func() error { return backup.CheckDrive(d.Mount, d.UUID, d.Name) }
}

// copyRepos opens this server's extra backup copies (SPEC.md §6.9).
func copyRepos(lab config.Lab, launch backupLaunch, keys *cloudBackupKeys) []backup.Copy {
	restic, err := exec.LookPath("restic")
	if err != nil {
		restic = "restic"
	}
	var out []backup.Copy
	for _, c := range lab.Backup.Copies {
		keyFile := cmp.Or(c.KeyFile, backup.KeyFile(lab.Paths))
		r := &backup.Repo{Bin: restic, URL: c.Repository, PasswordFile: keyFile, Env: c.Env,
			LimitUploadKiB: lab.Backup.LimitUploadKiB, Launch: unshared(launch), Hints: backup.Hints(lab.Paths)}
		if c.Cloud {
			r.Credentials = keys.cache(lab).Keys
		}
		out = append(out, backup.Copy{Name: c.Name, Title: c.Title, Precheck: drivePrecheck(c.Drive), Repo: r})
	}
	return out
}

// serverServices returns this server's services and the lab config to
// generate them with.
type serverServices func() (config.Lab, []state.Service, error)

// diskServices reads the services placed on this server from the
// instance files (on the controller, which keeps them).
func diskServices(lab config.Lab) serverServices {
	return func() (config.Lab, []state.Service, error) {
		all, err := state.LoadServices(lab)
		return lab, state.OnNode(all, lab.NodeID), err
	}
}

// newBackupDeps wires a backup job to this lab. Used by the CLI and by
// roostack serve's nightly backups.
func newBackupDeps(lab config.Lab, st *store.Store, repo *backup.Repo, launch backupLaunch, services serverServices,
	keys *cloudBackupKeys) (*backup.JobDeps, error) {
	roostackBin, err := os.Executable()
	if err != nil {
		return nil, err
	}
	host, _ := os.Hostname()
	return &backup.JobDeps{
		Repo:       repo,
		Preparer:   &backup.Preparer{Launch: launch, RoostackBin: roostackBin, QuadletDir: lab.Paths.QuadletDir()},
		DumpState:  st.Backup,
		Copies:     copyRepos(lab, launch, keys),
		Precheck:   drivePrecheck(lab.Backup.Drive),
		Paths:      lab.Paths,
		Host:       host,
		ReadSecret: podman.NewSecrets().Read,
		Generation: backup.ReadGeneration(lab.Paths),
		Plan: func() (backup.Plan, error) {
			lab, services, err := services()
			if err != nil {
				return backup.Plan{}, err
			}
			d, err := state.Desired(lab, services)
			if err != nil {
				return backup.Plan{}, err
			}
			keepDumps(services, d.Services)
			return backup.LabPlan(lab.Paths, d.Services), nil
		},
	}, nil
}

func backupRestore(ctx context.Context, lab config.Lab, repo *backup.Repo, launch backupLaunch, name, snapshot string) error {
	all, err := state.LoadServices(lab)
	if err != nil {
		return err
	}
	services := state.OnNode(all, lab.NodeID)
	var svc *state.Service
	for i := range services {
		if services[i].Name() == name {
			svc = &services[i]
		}
	}
	if svc == nil {
		return fmt.Errorf("restore: %s is not installed", name)
	}
	out, err := generate.Service(lab, svc.Package, svc.Instance)
	if err != nil {
		return err
	}
	roostackBin, err := os.Executable()
	if err != nil {
		return err
	}
	units := systemd.New()
	store := parked.New(lab.Paths, units.DaemonReload)
	r := &backup.Restorer{Repo: repo, Units: units, Launch: launch, RoostackBin: roostackBin, Now: time.Now, Parked: &store}
	fmt.Printf("Restoring %s...\n", svc.Title())
	res, err := r.RestoreService(ctx, out, snapshot)
	if res != nil {
		fmt.Printf("Restored from the backup taken %s (%s).\n", res.Snapshot.Time.Local().Format("2006-01-02 15:04"), res.Snapshot.Short)
		for dir, aside := range res.MovedAside {
			fmt.Printf("  previous %s kept in %s\n", dir, aside)
		}
	}
	if err != nil {
		return err
	}
	fmt.Println("Done. Remove the kept copies once you're happy with the restore.")
	return nil
}

type backupLaunch = func(ctx context.Context, env []string, name string, args ...string) *exec.Cmd

// userLaunch runs a command through the roostack user's systemd manager, so
// podman never runs inside roostack's sandbox (SPEC.md §6.1).
func userLaunch(ctx context.Context, env []string, name string, args ...string) *exec.Cmd {
	return systemd.UserCommand(ctx, systemd.TransientUnit(name, args...), env, name, args...)
}

// unshared runs commands inside podman unshare, so restic can read (and
// restore with the right owners) files belonging to container users
// (docs/ASSUMPTIONS.md B2).
func unshared(launch backupLaunch) backupLaunch {
	return func(ctx context.Context, env []string, name string, args ...string) *exec.Cmd {
		return launch(ctx, env, "podman", append([]string{"unshare", name}, args...)...)
	}
}

// printReporter shows progress on the terminal.
type printReporter struct{ last int }

func (*printReporter) SetInterruptible(bool) {}

func (p *printReporter) SetProgress(pct int) {
	// Below zero is "not known yet" (backup.Run, before an upload reports).
	if pct >= 0 && pct != p.last {
		fmt.Printf("\rBacking up: %3d%%", pct)
		p.last = pct
	}
}

// backupHelper holds commands run by Roostack itself inside podman unshare.
func backupHelper(args []string) error {
	if len(args) == 3 {
		switch args[0] {
		case "sqlite-copy":
			return backup.SQLiteCopy(context.Background(), args[1], args[2])
		case "sqlite-restore":
			return backup.SQLiteRestore(context.Background(), args[1], args[2])
		}
	}
	return errors.New("backup-helper: usage: sqlite-copy|sqlite-restore <src> <dst>")
}

// keepDumps leaves out the database dumps of services whose databases
// aren't what they should be: one waiting for a lab restore to load them
// (instance.DumpsPending) and one held after a restore that didn't finish
// (instance.Held). Their databases run, but empty or half loaded, so a
// dump of them would replace the good one in their folder, which the
// backup keeps instead.
func keepDumps(services []state.Service, outs []*generate.Output) {
	keep := map[string]bool{}
	for _, s := range services {
		if s.Instance != nil && (s.Instance.DumpsPending != nil || s.Instance.Held != nil) {
			keep[s.Name()] = true
		}
	}
	for _, out := range outs {
		if keep[out.Service] {
			out.Backup.Prepare = nil
		}
	}
}
