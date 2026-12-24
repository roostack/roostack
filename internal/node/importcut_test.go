package node

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"roostack.cloud/roostack/internal/activity"
	"roostack.cloud/roostack/internal/backup"
	"roostack.cloud/roostack/internal/config"
	"roostack.cloud/roostack/internal/importer"
	"roostack.cloud/roostack/internal/instance"
	"roostack.cloud/roostack/internal/parked"
	"roostack.cloud/roostack/internal/pkgspec"
	"roostack.cloud/roostack/internal/pkgtest"
	"roostack.cloud/roostack/internal/reconcile"
	"roostack.cloud/roostack/internal/state"
)

// cutImport is a server with Vaultwarden, whose data and key are ready to
// be switched for an old one's.
type cutImport struct {
	t       *testing.T
	n       *Local
	secrets *memSecrets
	// live is a file of its data, and other one in its media folder, which
	// nothing is brought into.
	live, other string
}

const cutToken = "roostack-vaultwarden-admin_token"

func newCutImport(t *testing.T) *cutImport {
	root := t.TempDir()
	importRoot = filepath.Join(root, "import")
	t.Cleanup(func() { importRoot = config.ImportRoot })
	c := &cutImport{t: t, secrets: &memSecrets{m: map[string][]byte{cutToken: []byte("made")}}}
	lab := config.Lab{Paths: config.Paths{ServicesDir: filepath.Join(root, "srv"), MediaDir: filepath.Join(root, "media"),
		StateDir: filepath.Join(root, "state"), HomeDir: filepath.Join(root, "home")}}
	sd := &fakeUnits{active: true}
	c.n = &Local{Lab: lab, Log: slog.New(slog.NewTextHandler(io.Discard, nil)), Activity: activity.New(), Units: sd, Secrets: c.secrets,
		Reconciler: &reconcile.Reconciler{Systemd: sd}, State: &syncKV{m: map[string]string{}}, ImportAgent: &fakeImportAgent{}, Launch: fakePodman(t)}
	p, err := pkgspec.Load(pkgtest.File("vaultwarden"))
	c.must(err)
	in := &instance.Instance{Package: "vaultwarden", Version: p.Version, Updates: "notify",
		Routes: map[string]instance.RouteOverride{"web": {Port: 20001}}, Settings: map[string]any{"signups_allowed": false}}
	c.n.assignment = Assignment{Services: []state.Service{{Package: p, Instance: in}}}
	c.live = filepath.Join(lab.Paths.ServicesDir, "vaultwarden", "data", "f")
	c.other = filepath.Join(lab.Paths.MediaDir, "vaultwarden", "f")
	c.write(c.live, "before")
	c.write(c.other, "untouched")
	c.write(filepath.Join(importRoot, "vaultwarden", "vw", "f"), "old")
	x := c.n.imports()
	c.must(x.updateImport(t.Context(), "vaultwarden", func(st *ImportState) error {
		st.Source = &ImportSource{Kind: "folder", Title: "/old"}
		st.Setup = &importer.Setup{From: importer.FromInspect, Containers: []importer.Container{{Name: "vw", Image: "vaultwarden/server:1.37.1",
			Env: map[string]string{"ADMIN_TOKEN": importer.Masked}}}}
		st.Choices.Storage = map[string]string{"data": "vw"}
		return nil
	}))
	c.must(x.SetImportKeys(t.Context(), "vaultwarden", map[string]string{"admin_token": "theirs"}))
	return c
}

func (c *cutImport) must(err error) {
	c.t.Helper()
	if err != nil {
		c.t.Fatal(err)
	}
}

func (c *cutImport) write(path, data string) {
	c.t.Helper()
	c.must(errors.Join(os.MkdirAll(filepath.Dir(path), 0o755), os.WriteFile(path, []byte(data), 0o644)))
}

func (c *cutImport) step(name string) *SwitchStep {
	c.t.Helper()
	c.must(c.n.imports().SwitchImport(c.t.Context(), "vaultwarden", name))
	return waitImport(c.t, c.n, "vaultwarden").Step
}

// want checks the data and the key in use, and that what wasn't brought is
// where it was.
func (c *cutImport) want(when, data, key string) {
	c.t.Helper()
	got, _ := os.ReadFile(c.live)
	other, _ := os.ReadFile(c.other)
	if string(got) != data || string(c.secrets.m[cutToken]) != key || string(other) != "untouched" {
		c.t.Errorf("%s: data %q, key %q, the folder nothing was brought into %q", when, got, c.secrets.m[cutToken], other)
	}
}

// Going back from a switch leaves alone a folder nothing was brought into.
func TestImportUndoLeavesOthers(t *testing.T) {
	c := newCutImport(t)
	for _, s := range []string{SwitchStop, SwitchCopy, SwitchCommit} {
		if st := c.step(s); st == nil || st.Err != "" {
			t.Fatalf("%s: %+v", s, st)
		}
	}
	c.want("switched", "old", "theirs")
	c.step(SwitchUndo)
	c.want("undone", "before", "made")
}

// stoppedFor is why the service is kept stopped ("" if it isn't).
func (c *cutImport) stoppedFor() parked.Stage {
	c.t.Helper()
	p, _, err := c.n.parkedStore().Get("vaultwarden")
	c.must(err)
	return p.Stage
}

// The service is kept stopped from when the switch stops it until its data
// is whole, and a switch that a restart cut short is undone, however far it
// was (SPEC.md §6.9, "Stopped for a move or a restore").
func TestImportCutShort(t *testing.T) {
	c := newCutImport(t)
	c.step(SwitchStop)
	if c.stoppedFor() != parked.Copying {
		t.Errorf("stopped: %q", c.stoppedFor())
	}
	c.step(SwitchCopy)
	c.step(SwitchCommit)
	if c.stoppedFor() != parked.Placing {
		t.Errorf("in place: %q", c.stoppedFor())
	}
	c.step(SwitchLoad)
	if c.stoppedFor() != "" {
		t.Errorf("whole: %q", c.stoppedFor())
	}
	c.want("switched", "old", "theirs")

	for done := range 4 { // how much of the swap was done
		c := newCutImport(t)
		x := c.n.imports()
		c.step(SwitchStop)
		c.step(SwitchCopy)
		swaps, err := x.stagedSwaps("vaultwarden", "20270101-000000")
		c.must(err)
		if len(swaps) != 1 {
			t.Fatalf("%+v", swaps)
		}
		at := strings.TrimPrefix(swaps[0].Aside, swaps[0].Dir)
		c.must(x.updateImport(t.Context(), "vaultwarden", func(st *ImportState) error {
			st.Swaps, st.KeysKept, st.Step = swaps, at, &SwitchStep{Name: SwitchCommit, Running: true}
			return nil
		}))
		c.must(c.n.ParkStage(t.Context(), "vaultwarden", parked.Placing))
		if done > 0 {
			c.must(x.commitKeys(t.Context(), "vaultwarden", []string{"admin_token"}, at))
		}
		if done > 1 {
			c.must(os.Rename(swaps[0].Dir, swaps[0].Aside))
		}
		if done > 2 {
			c.must(os.Rename(swaps[0].From, swaps[0].Dir))
		}
		x.resumeImports(t.Context()) // the server has started again
		if st := x.loadImport(t.Context(), "vaultwarden").Step; st.Running || st.Err == "" {
			t.Errorf("%d: the controller isn't told: %+v", done, st)
		}
		if st := c.step(SwitchUndo); st.Err != "" {
			t.Fatalf("%d: %s", done, st.Err)
		}
		c.want("cut short", "before", "made")
		if c.stoppedFor() != "" {
			t.Errorf("%d: still stopped: %q", done, c.stoppedFor())
		}
	}
}

// failingSecrets is a secret store that stops working after some changes,
// as at a power cut.
type failingSecrets struct {
	*memSecrets
	left int
}

func (s *failingSecrets) change(do func() error) error {
	if s.left == 0 {
		return errors.New("cut short")
	}
	s.left--
	return do()
}
func (s *failingSecrets) Remove(ctx context.Context, name string) error {
	return s.change(func() error { return s.memSecrets.Remove(ctx, name) })
}
func (s *failingSecrets) Replace(ctx context.Context, name string, v []byte) error {
	return s.change(func() error { return s.memSecrets.Replace(ctx, name, v) })
}

// Putting a whole kept copy back that's cut short, whichever of its changes
// was the last, leaves the data and keys as they were, and both keys kept.
func TestPutBackKeptCutShort(t *testing.T) {
	const ending = ".before-import-20260101-000000"
	for left := 0; ; left++ {
		c := newCutImport(t)
		older := filepath.Join(c.n.Lab.Paths.ServicesDir, "vaultwarden"+ending)
		c.write(filepath.Join(older, "data", "f"), "older")
		c.secrets.m[cutToken+ending] = []byte("oldest")
		c.n.Secrets = &failingSecrets{c.secrets, left}
		err := c.n.PutBackKept(t.Context(), older)
		if err == nil {
			c.want("put back", "older", "oldest")
			if c.stoppedFor() != "" {
				t.Errorf("still stopped: %q", c.stoppedFor())
			}
			if left < 3 {
				t.Errorf("only %d changes to the keys", left)
			}
			return
		}
		if left > 10 {
			t.Fatal(err)
		}
		if c.stoppedFor() != "" { // it couldn't be put right at once
			undo := func(ctx context.Context, keys []parked.Swap) error { return UndoKeys(ctx, c.secrets, keys) }
			if !backup.RecoverRestores(t.Context(), c.n.parkedStore(), c.n.Reconciler.Systemd, undo, c.n.Log) {
				t.Fatalf("%d: not put right: %v", left, err)
			}
		}
		c.want("cut short", "before", "made")
		if got, _ := os.ReadFile(filepath.Join(older, "data", "f")); string(got) != "older" || string(c.secrets.m[cutToken+ending]) != "oldest" {
			t.Errorf("%d: the kept copy: %q, its key %q", left, got, c.secrets.m[cutToken+ending])
		}
	}
}
