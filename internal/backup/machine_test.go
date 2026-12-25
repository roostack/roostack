package backup

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"roostack.cloud/roostack/internal/agent"
	"roostack.cloud/roostack/internal/config"
	"roostack.cloud/roostack/internal/generate"
	"roostack.cloud/roostack/internal/machine"
)

// Home Assistant's virtual machine (SPEC.md §8.7): a backup takes the copy
// of its disk, not the live one, and deletes the copy afterwards; a restore
// puts it in the disk's place; and one that isn't set up yet is left out
// without the backup counting as a failure.
func TestMachineBackup(t *testing.T) {
	t.Parallel()
	repo := testRepo(t)
	ctx := context.Background()
	root := t.TempDir()
	paths := config.Paths{StateDir: filepath.Join(root, "state"), HomeDir: filepath.Join(root, "state", "home")}
	writeFile(t, filepath.Join(paths.StateDir, "lab.yaml"), "domain: x")
	dir, disk := filepath.Join(root, "srv", "machine"), agent.MachineDisk
	svc := &generate.Output{Service: "home-assistant", Units: []string{"roostack-home-assistant-machine.service"},
		Backup: generate.BackupPlan{Include: []string{dir}, Prepare: []generate.PrepareStep{{Type: generate.StepMachine, Source: dir, Target: machine.CopyDir(dir)}}}}
	for _, name := range machine.NotBackedUp {
		svc.Backup.Exclude = append(svc.Backup.Exclude, filepath.Join(dir, name))
	}
	d := JobDeps{Repo: repo, Preparer: &Preparer{}, Paths: paths, Host: "test",
		DumpState: func(_ context.Context, path string) error { writeFile(t, path, "db copy"); return nil },
		Plan:      func() (Plan, error) { return LabPlan(paths, []*generate.Output{svc}), nil }}

	os.MkdirAll(dir, 0o750)
	if sum, err := Run(ctx, d, nopReporter{}); err != nil || len(sum.Services) != 0 {
		t.Fatalf("one that isn't set up yet: %+v %v", sum, err)
	}
	for name, content := range map[string]string{disk: "monday", agent.MachineVars: "firmware", "mac": "52:54:00:aa:bb:cc"} {
		writeFile(t, filepath.Join(dir, name), content)
	}
	if sum, err := Run(ctx, d, nopReporter{}); err != nil || len(sum.Services) != 1 {
		t.Fatalf("%+v %v", sum, err)
	}
	if _, err := os.Stat(machine.CopyDir(dir)); !os.IsNotExist(err) {
		t.Errorf("the copy was left on the disk: %v", err)
	}
	snap, err := repo.ServiceSnapshot(ctx, svc.Service, "")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := repo.DumpFile(ctx, snap.ID, filepath.Join(dir, disk)); err == nil {
		t.Error("the live disk is in the backup")
	}

	writeFile(t, filepath.Join(dir, disk), "tuesday")
	r := &Restorer{Repo: repo, Units: &fakeUnits{}, Now: time.Now}
	if _, err := r.RestoreService(ctx, svc, snap.ID); err != nil {
		t.Fatal(err)
	}
	for name, want := range map[string]string{disk: "monday", agent.MachineVars: "firmware", "mac": "52:54:00:aa:bb:cc"} {
		if got, _ := os.ReadFile(filepath.Join(dir, name)); string(got) != want {
			t.Errorf("%s is %q, want %q", name, got, want)
		}
	}
	kept, _ := filepath.Glob(dir + ".before-restore-*")
	if len(kept) != 1 {
		t.Fatalf("what was there isn't kept: %q", kept)
	}
	if err := r.PutBack(ctx, svc, kept[0]); err != nil {
		t.Fatal(err)
	}
	if got, _ := os.ReadFile(filepath.Join(dir, disk)); string(got) != "tuesday" {
		t.Errorf("put back %q", got)
	}
}
