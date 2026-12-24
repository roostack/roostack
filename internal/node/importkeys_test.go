package node

import (
	"io"
	"log/slog"
	"maps"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"roostack.cloud/roostack/internal/activity"
	"roostack.cloud/roostack/internal/config"
	"roostack.cloud/roostack/internal/importer"
	"roostack.cloud/roostack/internal/instance"
	"roostack.cloud/roostack/internal/pkgspec"
	"roostack.cloud/roostack/internal/pkgtest"
	"roostack.cloud/roostack/internal/reconcile"
	"roostack.cloud/roostack/internal/state"
)

// The old app's key goes with its data: kept apart until the switch, in
// place after it, and back with the data from before when it's undone or
// put back (SPEC.md §8.4, "The old app's keys").
func TestImportKeys(t *testing.T) {
	root := t.TempDir()
	importRoot = filepath.Join(root, "import")
	t.Cleanup(func() { importRoot = config.ImportRoot })
	const token = "roostack-vaultwarden-admin_token"
	secrets := &memSecrets{m: map[string][]byte{token: []byte("made"), "roostack-vaultwarden-2-admin_token.incoming": []byte("another's")}}
	lab := config.Lab{Paths: config.Paths{ServicesDir: filepath.Join(root, "srv"), MediaDir: filepath.Join(root, "media"), StateDir: filepath.Join(root, "state"), HomeDir: filepath.Join(root, "home")}}
	sd := &fakeUnits{active: true}
	n := &Local{Lab: lab, Log: slog.New(slog.NewTextHandler(io.Discard, nil)), Activity: activity.New(), Units: sd, Secrets: secrets,
		Reconciler: &reconcile.Reconciler{Systemd: sd}, State: &syncKV{m: map[string]string{}}, ImportAgent: &fakeImportAgent{}, Launch: fakePodman(t)}
	p, err := pkgspec.Load(pkgtest.File("vaultwarden"))
	if err != nil {
		t.Fatal(err)
	}
	in := &instance.Instance{Package: "vaultwarden", Version: p.Version, Updates: "notify",
		Routes: map[string]instance.RouteOverride{"web": {Port: 20001}}, Settings: map[string]any{"signups_allowed": false}}
	n.assignment = Assignment{Services: []state.Service{{Package: p, Instance: in}}}
	ctx, x := t.Context(), n.imports()
	write := func(path, data string) {
		os.MkdirAll(filepath.Dir(path), 0o755)
		if err := os.WriteFile(path, []byte(data), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	live := filepath.Join(lab.Paths.ServicesDir, "vaultwarden", "data", "f")
	write(live, "before")
	write(filepath.Join(importRoot, "vaultwarden", "vw", "f"), "old")
	secret := func(name string) string { return string(secrets.m[name]) }
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	must(x.updateImport(ctx, "vaultwarden", func(st *ImportState) error {
		st.Source = &ImportSource{Kind: "folder", Title: "/old"}
		st.Setup = &importer.Setup{From: importer.FromInspect, Containers: []importer.Container{{Name: "vw", Image: "vaultwarden/server:1.37.1",
			Env: map[string]string{"ADMIN_TOKEN": importer.Masked}}}}
		st.Choices.Storage = map[string]string{"data": "vw"}
		return nil
	}))
	if err := x.SetImportKeys(ctx, "vaultwarden", map[string]string{"nope": "x"}); err == nil {
		t.Error("a key the package doesn't have")
	}
	if err := x.SetImportKeys(ctx, "vaultwarden", map[string]string{"admin_token": "a\nb"}); err == nil || len(secrets.m) != 2 {
		t.Errorf("a key that can't be used: %v %v", err, secrets.m)
	}
	step := func(name string) ImportState {
		t.Helper()
		must(x.SwitchImport(ctx, "vaultwarden", name))
		st := waitImport(t, n, "vaultwarden")
		if st.Step == nil || st.Step.Err != "" {
			t.Fatalf("%s: %+v", name, st.Step)
		}
		return st
	}
	bring := func() ImportState {
		t.Helper()
		must(x.SetImportKeys(ctx, "vaultwarden", map[string]string{"admin_token": "ADMIN_TOKEN=theirs"}))
		if secret(token) != "made" || secret(token+".incoming") != "theirs" {
			t.Fatalf("before the switch: %v", secrets.m)
		}
		must(x.CheckImport(ctx, "vaultwarden"))
		st := waitImport(t, n, "vaultwarden")
		if !st.Check.Ready() || !strings.Contains(st.Check.Items[len(st.Check.Items)-1].Text+items(st.Check), "The old ADMIN_TOKEN:") {
			t.Fatalf("check %+v %s", st.Check, st.CheckErr)
		}
		if strings.Contains(n.State.(*syncKV).m[importKey("vaultwarden")], "theirs") {
			t.Error("the key is kept with the import's settings")
		}
		step(SwitchCopy)
		st = step(SwitchCommit)
		if secret(token) != "theirs" || len(st.Kept) != 1 || secret(token+strings.TrimPrefix(st.Kept[0], filepath.Join(lab.Paths.ServicesDir, "vaultwarden"))) != "made" {
			t.Fatalf("after the switch: %v, kept %v", secrets.m, st.Kept)
		}
		return st
	}
	// A copy kept from an earlier import, made with the key in use.
	older := filepath.Join(lab.Paths.ServicesDir, "vaultwarden.before-import-20260101-000000")
	bring()
	step(SwitchUndo)
	if got, _ := os.ReadFile(live); string(got) != "before" || secret(token) != "made" || secret(token+".incoming") != "theirs" || len(secrets.m) != 3 {
		t.Errorf("undone: %q %v", got, secrets.m)
	}

	// Switched for good: the key from before stays with the data kept, and
	// both go back, then forward again.
	st := bring()
	step(SwitchFinish)
	if _, ok := secrets.m[token+".incoming"]; ok || secret(token) != "theirs" || len(secrets.m) != 3 {
		t.Errorf("finished: %v", secrets.m)
	}
	must(n.PutBackKept(ctx, st.Kept[0]))
	if got, _ := os.ReadFile(live); string(got) != "before" || secret(token) != "made" || len(secrets.m) != 3 {
		t.Errorf("put back: %q %v", got, secrets.m)
	}
	copies, err := n.keptCopies()
	must(err)
	for _, c := range copies {
		if c.Why == "before-put-back" {
			must(n.RemoveKept(ctx, c.Paths[0]))
		}
	}
	if len(secrets.m) != 2 || secret("roostack-vaultwarden-2-admin_token.incoming") != "another's" {
		t.Errorf("a kept copy deleted: its key too, and no other's: %v", maps.Clone(secrets.m))
	}

	// A copy set aside while another key was in use keeps that key when a
	// later import or a put back changes it.
	write(filepath.Join(older, "data", "f"), "older")
	st = bring()
	step(SwitchFinish)
	if secret(token+".before-import-20260101-000000") != "made" {
		t.Errorf("an older copy's key: %v", secrets.m)
	}
	must(n.PutBackKept(ctx, older))
	if got, _ := os.ReadFile(live); string(got) != "older" || secret(token) != "made" {
		t.Errorf("an older copy put back: %q %v", got, secrets.m)
	}
	copies, err = n.keptCopies()
	must(err)
	for _, c := range copies {
		must(n.RemoveKept(ctx, c.Paths[0]))
	}
	if len(secrets.m) != 2 {
		t.Errorf("every kept copy deleted: %v", secrets.m)
	}

	// Cancelled: the key given is forgotten.
	must(x.SetImportKeys(ctx, "vaultwarden", map[string]string{"admin_token": "theirs"}))
	must(x.CancelImport(ctx, "vaultwarden"))
	if len(secrets.m) != 2 {
		t.Errorf("cancelled: %v", maps.Clone(secrets.m))
	}
}

func items(r *importer.Report) string {
	var out []string
	for _, i := range r.Items {
		out = append(out, i.Text)
	}
	return strings.Join(out, "\n")
}
