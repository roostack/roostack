package backup

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"roostack.cloud/roostack/internal/config"
	"roostack.cloud/roostack/internal/generate"
	"roostack.cloud/roostack/internal/parked"
	"roostack.cloud/roostack/internal/pkgspec"
)

// dies runs f in a goroutine that ends where f calls runtime.Goexit, as
// Roostack's process does when the server restarts: nothing f would do
// afterwards happens, and its files are closed.
func dies(f func()) {
	done := make(chan struct{})
	go func() {
		defer close(done)
		f()
	}()
	<-done
}

// A restore or put back that ends with Roostack leaves the service
// stopped, whatever starts services, and the next start puts back the data
// from before (SPEC.md §6.9, "Stopped for a move or a restore").
func TestRestoreCutShort(t *testing.T) {
	t.Parallel()
	repo := testRepo(t)
	ctx := context.Background()
	root := t.TempDir()
	paths := config.Paths{StateDir: filepath.Join(root, "state"), HomeDir: filepath.Join(root, "state", "home")}
	data, db := filepath.Join(root, "srv", "app", "data"), filepath.Join(root, "srv", "app", "db", "main")
	dump := filepath.Join(root, "srv", "app", "db-dump")
	const app, dbUnit = "roostack-app-app.service", "roostack-app-db-main"
	svc := &generate.Output{Service: "app", Units: []string{app, dbUnit + ".service"}, Backup: generate.BackupPlan{
		Include: []string{data, dump}, Prepare: []generate.PrepareStep{{Type: pkgspec.DBPostgres, Container: dbUnit, DataDir: db,
			Target: filepath.Join(dump, "main.dump")}}}}
	put := func(when string) {
		writeFile(t, filepath.Join(data, "a.txt"), when)
		writeFile(t, filepath.Join(db, "pg"), when)
		writeFile(t, filepath.Join(dump, "main.dump"), when)
	}
	put("backup")
	backUp := *svc
	backUp.Backup.Prepare = nil
	if _, err := Run(ctx, JobDeps{
		Repo: repo, Preparer: &Preparer{Launch: helperLaunch, RoostackBin: "roostack"}, Paths: paths, Host: "t",
		DumpState: func(context.Context, string) error { return nil },
		Plan:      func() (Plan, error) { return LabPlan(paths, []*generate.Output{&backUp}), nil },
	}, nopReporter{}); err != nil {
		t.Fatal(err)
	}
	put("now")

	units := &fakeUnits{}
	store := parked.New(paths, func(context.Context) error { return nil })
	hour := 0
	restorer := func(launch func(args []string)) *Restorer {
		hour++
		at := time.Date(2026, 9, 26, hour, 0, 0, 0, time.Local)
		return &Restorer{Repo: repo, Units: units, RoostackBin: "roostack", Parked: &store, Now: func() time.Time { return at },
			Launch: func(ctx context.Context, _ []string, name string, args ...string) *exec.Cmd {
				launch(args)
				return exec.CommandContext(ctx, "true")
			}}
	}
	blocked := func(unit string) bool {
		conf, err := os.ReadFile(filepath.Join(paths.UserUnitDir(), unit+".d", "roostack-parked.conf"))
		return err == nil && strings.Contains(string(conf), "ConditionPathExists=!"+filepath.Join(paths.StateDir, "parked", "app.json"))
	}
	marker := filepath.Join(paths.StateDir, "parked", "app.json")
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	recovered := func(kind parked.Kind) {
		t.Helper()
		if _, err := os.Stat(marker); err != nil || !blocked(app) {
			t.Fatalf("%s: nothing keeps the app stopped: %v", kind, err)
		}
		if !RecoverRestores(ctx, store, units, nil, log) {
			t.Fatalf("%s: not undone", kind)
		}
		for _, f := range []string{filepath.Join(data, "a.txt"), filepath.Join(db, "pg"), filepath.Join(dump, "main.dump")} {
			if got, _ := os.ReadFile(f); string(got) != "now" {
				t.Errorf("%s: %s is %q, want what was there before", kind, f, got)
			}
		}
		if _, err := os.Stat(marker); err == nil || blocked(app) || blocked(dbUnit+".service") {
			t.Errorf("%s: it still can't start", kind)
		}
		all, _ := store.List()
		if len(all) != 1 || all[0].Stage != parked.Undone || all[0].Kind != kind {
			t.Errorf("%s: the controller would hear %+v", kind, all)
		}
		store.Clear(ctx, "app")
		if all, _ := store.List(); len(all) != 0 {
			t.Errorf("%s: still listed: %+v", kind, all)
		}
	}

	// While its database loads: only that may run.
	dies(func() {
		restorer(func([]string) {
			if blocked(dbUnit + ".service") {
				t.Error("its database can't start to be loaded")
			}
			runtime.Goexit()
		}).RestoreService(ctx, svc, "")
	})
	if got, _ := os.ReadFile(filepath.Join(data, "a.txt")); string(got) != "backup" {
		t.Fatalf("cut short after the files were restored, but they're %q", got)
	}
	recovered(parked.Restore)

	// While restic restores the files.
	real := repo.Launch
	repo.Launch = func(ctx context.Context, env []string, name string, args ...string) *exec.Cmd {
		if len(args) > 0 && strings.Contains(strings.Join(args, " "), "restore ") {
			writeFile(t, filepath.Join(data, "half.txt"), "half")
			runtime.Goexit()
		}
		cmd := exec.CommandContext(ctx, name, args...)
		cmd.Env = append(os.Environ(), env...)
		return cmd
	}
	dies(func() { restorer(func([]string) {}).RestoreService(ctx, svc, "") })
	repo.Launch = real
	recovered(parked.Restore)

	// While a kept copy goes back.
	r := restorer(func([]string) {})
	if _, err := r.RestoreService(ctx, svc, ""); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(marker); err == nil || blocked(app) {
		t.Error("a restore that worked still keeps it stopped")
	}
	put("now")
	before := data + ".before-restore-20260926-030000"
	os.RemoveAll(db + ".before-restore-20260926-030000") // so its dump is loaded
	dies(func() { restorer(func([]string) { runtime.Goexit() }).PutBack(ctx, svc, before) })
	recovered(parked.PutBack)
	if _, err := os.Stat(before); err != nil {
		t.Errorf("the kept copy isn't kept any more: %v", err)
	}

	// One whose databases don't load stays stopped until the controller
	// holds it, also after Roostack restarts, which says how it ended.
	fail := restorer(func([]string) {})
	fail.DBWait = time.Millisecond
	fail.Launch = func(ctx context.Context, _ []string, _ string, _ ...string) *exec.Cmd {
		return exec.CommandContext(ctx, "false")
	}
	var de *DumpsError
	if _, err := fail.RestoreService(ctx, svc, ""); !errors.As(err, &de) {
		t.Fatalf("err = %v", err)
	}
	if RecoverRestores(ctx, store, units, nil, log) || !blocked(app) {
		t.Error("a restore whose databases didn't load isn't undone: the Owner chooses")
	}
	o, err := (&Restores{Restorer: fail}).Outcome(ctx, "app")
	if err != nil || !o.Finished || !o.DumpsFailed || o.Kept == "" || o.Taken.IsZero() || o.Err == "" {
		t.Errorf("outcome after a restart: %+v, %v", o, err)
	}
	// Nothing else begins on it meanwhile.
	if _, err := restorer(func([]string) {}).RestoreService(ctx, svc, ""); err == nil || !blocked(app) {
		t.Errorf("a second restore began: %v", err)
	}
}
