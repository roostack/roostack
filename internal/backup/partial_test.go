package backup

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"roostack.cloud/roostack/internal/config"
	"roostack.cloud/roostack/internal/generate"
	"roostack.cloud/roostack/internal/pkgspec"
	"roostack.cloud/roostack/internal/store"
	"roostack.cloud/roostack/internal/store/storetest"
)

// threeServices is a backup of a server with services a, b and c, each
// with a file and a Postgres database whose dump works unless it's in
// broken.
func threeServices(t *testing.T, repo *Repo, broken ...string) (JobDeps, string) {
	t.Helper()
	root := t.TempDir()
	paths := config.Paths{StateDir: filepath.Join(root, "state"), HomeDir: filepath.Join(root, "state", "home")}
	writeFile(t, filepath.Join(paths.StateDir, "lab.yaml"), "domain: x")
	var outs []*generate.Output
	for _, name := range []string{"a", "b", "c"} {
		dir := filepath.Join(root, "srv", name)
		writeFile(t, filepath.Join(dir, "data", "file"), name)
		outs = append(outs, &generate.Output{Service: name, Backup: generate.BackupPlan{
			Include: []string{filepath.Join(dir, "data"), filepath.Join(dir, "db-dump")},
			Prepare: []generate.PrepareStep{{Type: pkgspec.DBPostgres, Container: name + "-db", Target: filepath.Join(dir, "db-dump", "main.dump")}},
		}})
	}
	launch := func(ctx context.Context, _ []string, _ string, args ...string) *exec.Cmd {
		if slices.Contains(broken, strings.TrimSuffix(args[1], "-db")) {
			return exec.CommandContext(ctx, "sh", "-c", "echo 'pg_dump: error:' >&2; echo 'permission denied' >&2; exit 1")
		}
		return exec.CommandContext(ctx, "echo", "dump")
	}
	return JobDeps{Repo: repo, Preparer: &Preparer{Launch: launch}, Paths: paths, Host: "test",
		DumpState: func(_ context.Context, path string) error { writeFile(t, path, "db copy"); return nil },
		Plan:      func() (Plan, error) { return LabPlan(paths, outs), nil }}, root
}

// backedUp are the services with a snapshot in a repository, with "server"
// for its own.
func backedUp(t *testing.T, repo *Repo) []string {
	t.Helper()
	snaps, err := repo.Snapshots(context.Background(), TagRoostack)
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, s := range snaps {
		if s.Service() == "" {
			out = append(out, "server")
		} else {
			out = append(out, s.Service())
		}
	}
	slices.Sort(out)
	return out
}

// A service whose database can't be dumped is left out, at the main
// backup and the copies, and everything else is backed up.
func TestFailedDumpLeavesOutOnlyItsService(t *testing.T) {
	t.Parallel()
	repo, extra := testRepo(t), testRepo(t)
	d, _ := threeServices(t, repo, "a")
	var copied *Summary
	var copyErr error
	d.Copies = []Copy{{Name: "c", Title: "a copy", Repo: extra}}
	d.OnCopy = func(_ Copy, _ time.Time, sum *Summary, err error) { copied, copyErr = sum, err }
	sum, err := Run(context.Background(), d, nopReporter{})
	for where, got := range map[string]struct {
		repo *Repo
		sum  *Summary
		err  error
	}{"main": {repo, sum, err}, "copy": {extra, copied, copyErr}} {
		var p *PartialError
		if !errors.As(got.err, &p) || len(p.Failed) != 1 || p.Failed[0].Service != "a" {
			t.Fatalf("%s: %v, want a's failure", where, got.err)
		}
		if msg := got.err.Error(); msg != "a wasn't backed up because its database couldn't be copied" {
			t.Errorf("%s: %q", where, msg)
		}
		if why := p.Failed[0].Err.Error(); !strings.Contains(why, "permission denied") {
			t.Errorf("%s: the reason, for the log: %q", where, why)
		}
		if got.sum == nil || !slices.Equal(got.sum.Services, []string{"b", "c"}) {
			t.Errorf("%s: summary %+v, want b and c", where, got.sum)
		}
		if names := backedUp(t, got.repo); !slices.Equal(names, []string{"b", "c", "server"}) {
			t.Errorf("%s has %v", where, names)
		}
	}
}

// A file that can't be read leaves only that file out, and its service
// doesn't count as backed up; the services after it are backed up.
func TestUnreadableFileLeavesOutOnlyItself(t *testing.T) {
	t.Parallel()
	if os.Getuid() == 0 {
		t.Skip("root can read every file")
	}
	repo := testRepo(t)
	d, root := threeServices(t, repo)
	bad := filepath.Join(root, "srv", "a", "data", "bad")
	writeFile(t, bad, "x")
	if err := os.Chmod(bad, 0); err != nil {
		t.Fatal(err)
	}
	sum, err := Run(context.Background(), d, nopReporter{})
	if err == nil || err.Error() != "the backup of a is missing 1 file or folder that couldn't be read: "+bad {
		t.Errorf("err = %v", err)
	}
	if sum == nil || !slices.Equal(sum.Services, []string{"b", "c"}) {
		t.Errorf("summary %+v, want b and c", sum)
	}
	if names := backedUp(t, repo); !slices.Equal(names, []string{"a", "b", "c", "server"}) {
		t.Errorf("snapshots of %v", names)
	}
}

// The repository failing stops the run there, with its own error, so it's
// tried again; what was backed up before is reported.
func TestRepositoryErrorStopsTheRun(t *testing.T) {
	t.Parallel()
	repo := testRepo(t)
	d, _ := threeServices(t, repo, "a")
	log := filepath.Join(t.TempDir(), "log")
	wrapped := *repo
	wrapped.Bin = filepath.Join(t.TempDir(), "restic")
	script := "#!/bin/sh\necho \"$*\" >>'" + log + "'\ncase \"$*\" in backup*service=c*) echo 'connection reset' >&2; exit 1;; esac\nexec '" + repo.Bin + "' \"$@\"\n"
	if err := os.WriteFile(wrapped.Bin, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	d.Repo = &wrapped
	inner := d.Plan
	d.Plan = func() (Plan, error) { // c, then b
		p, err := inner()
		slices.Reverse(p.Services[1:])
		return p, err
	}
	sum, err := Run(context.Background(), d, nopReporter{})
	var p *PartialError
	if err == nil || errors.As(err, &p) || !strings.Contains(err.Error(), "connection reset") {
		t.Errorf("err = %v, want the repository's", err)
	}
	if sum == nil || sum.SnapshotID == "" || len(sum.Services) != 0 {
		t.Errorf("summary %+v, want only the server's own", sum)
	}
	if ran, _ := os.ReadFile(log); strings.Contains(string(ran), "service=b") {
		t.Errorf("b was tried after the repository failed:\n%s", ran)
	}
}

// Another try wouldn't fix one service's failure, so none is planned.
func TestPartialErrorIsNotRetried(t *testing.T) {
	s := &Service{Deps: &JobDeps{}}
	s.updateRetries(time.Now(), map[string]error{"": &PartialError{Failed: []ServiceFailure{{Service: "a", Err: errors.New("exit status 1")}}}}, true)
	if r := s.retryFor(""); r != nil {
		t.Errorf("retry %+v", r)
	}
	if err := partial(ErrLocked, []ServiceFailure{{Service: "a"}}); err != ErrLocked {
		t.Errorf("an error that stopped the run: %v", err)
	}
}

// A service's last backup is the newest run with it in, whether or not
// that run worked for the others.
func TestStatusLastOf(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := storetest.Open(t)
	repo := "/mnt/usb/roostack"
	t0 := time.Now().Add(-100 * time.Hour).Truncate(time.Second)
	at := func(day int) time.Time { return t0.Add(time.Duration(day) * 24 * time.Hour) }
	for day, r := range []store.BackupRun{
		{Services: []string{"old"}},
		{OK: true, Services: []string{"a", "b"}},
		{Services: []string{"b", "c"}, Error: "a failed"},
		{Services: []string{}, Error: "no network"},
	} {
		r.Started, r.Finished, r.Repository = at(day), at(day).Add(time.Hour), repo
		if err := st.RecordBackup(ctx, r); err != nil {
			t.Fatal(err)
		}
	}
	svc := &Service{Store: st, Deps: &JobDeps{Repo: &Repo{URL: repo}}, Coord: idleCoordinator()}
	s, err := svc.Status(ctx)
	if err != nil {
		t.Fatal(err)
	}
	for name, day := range map[string]int{"a": 1, "b": 2, "c": 2} {
		if b, ok := s.LastOf(name); !ok || !b.Started.Equal(at(day)) || !b.Finished.Equal(at(day).Add(time.Hour)) {
			t.Errorf("%s: %+v %v, want day %d", name, b, ok, day)
		}
	}
	if b, ok := s.LastOf("old"); ok {
		t.Errorf("not in a backup since the last good one: %+v", b)
	}
}
