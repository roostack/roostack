package handover

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"roostack.cloud/roostack/internal/config"
	"roostack.cloud/roostack/internal/instance"
	"roostack.cloud/roostack/internal/store"
)

// fakeSecrets is a Podman secrets store.
type fakeSecrets struct {
	mu sync.Mutex
	m  map[string][]byte
}

func (f *fakeSecrets) List(context.Context) (map[string]bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := map[string]bool{}
	for k := range f.m {
		out[k] = true
	}
	return out, nil
}
func (f *fakeSecrets) Read(_ context.Context, name string) ([]byte, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.m[name], nil
}
func (f *fakeSecrets) Replace(_ context.Context, name string, v []byte) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.m[name] = v
	return nil
}
func (f *fakeSecrets) Remove(_ context.Context, name string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	delete(f.m, name)
	return nil
}

// server is a server's state folder, lab.yaml and database.
type server struct {
	paths config.Paths
	lab   string
	st    *store.Store
	sec   *fakeSecrets
}

func newServer(t *testing.T, lab config.Lab) server {
	t.Helper()
	dir := t.TempDir()
	lab.Paths = config.Default().Paths
	lab.Paths.StateDir = dir
	s := server{paths: lab.Paths, lab: lab.Paths.LabFile(), sec: &fakeSecrets{m: map[string][]byte{}}}
	if err := lab.Save(s.lab); err != nil {
		t.Fatal(err)
	}
	st, err := store.Open(lab.Paths.DatabaseFile())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	s.st = st
	return s
}

func write(t *testing.T, file, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(file), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(file, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestBundle(t *testing.T) {
	ctx := context.Background()
	now := time.Now()

	// The old controller: the lab's settings, people, servers, services,
	// certificate authority and secrets, and its own SSH setting.
	oldLab := config.Default()
	oldLab.Domain, oldLab.Name = "example.com", "Smith family"
	oldLab.Firewall.SSH = "lan"
	oldLab.VPN.On = true
	old := newServer(t, oldLab)
	if _, err := old.st.CreateUser(ctx, store.User{Username: "alice", PasswordHash: "hash", Role: "owner"}); err != nil {
		t.Fatal(err)
	}
	if err := old.st.AddJoinCode(ctx, store.JoinCode{TokenHash: "t", Addr: "100.96.0.2", PublicKey: "knext", Expires: now.Add(time.Hour)}); err != nil {
		t.Fatal(err)
	}
	if _, err := old.st.Join(ctx, "t", store.Server{ID: "n-0000000002", Name: "next", PublicKey: "knext"}, now); err != nil {
		t.Fatal(err)
	}
	write(t, filepath.Join(old.paths.InstancesDir(), "immich.yaml"), "package: immich\nversion: \"2.0\"\nhost: n-0000000001\n")
	write(t, filepath.Join(old.paths.InstancesDir(), "forgejo.yaml"), "package: forgejo\nversion: \"15.0\"\nhost: n-0000000002\n")
	write(t, filepath.Join(old.paths.StateDir, "labca", "ca.key"), "the CA's key")
	write(t, filepath.Join(old.paths.StateDir, "packages", "immich", "2.0.yaml"), "name: immich")
	write(t, filepath.Join(old.paths.StateDir, "mail-password"), "smtp")
	write(t, filepath.Join(old.paths.StateDir, "backup-key"), "the recovery key")
	old.sec.m = map[string][]byte{"roostack-caddy-dns-api_token": []byte("dns"), "roostack-immich-sso-client-secret": []byte("sso"),
		"roostack-immich-mail-password": []byte("mail"), "roostack-immich-db-password": []byte("old's own")}

	// The next one, a node: its own SSH setting and backup key.
	nextLab := config.Default()
	nextLab.Firewall.SSH = "any"
	next := newServer(t, nextLab)
	write(t, filepath.Join(next.paths.StateDir, "backup-key"), "next's own backup key")
	next.sec.m = map[string][]byte{"roostack-forgejo-db-password": []byte("next's own")}

	var buf bytes.Buffer
	err := Make(ctx, &buf, Source{Paths: old.paths, LabFile: old.lab, Store: old.st, Secrets: old.sec, Self: "n-0000000001", Next: "n-0000000002",
		Old: store.Server{ID: "n-0000000001", Name: "nuc", Addr: "100.96.0.2", PublicKey: "kold"}})
	if err != nil {
		t.Fatal(err)
	}
	staged := filepath.Join(next.paths.StateDir, "labnet", "handover-bundle")
	os.MkdirAll(filepath.Dir(staged), 0o700)
	if err := Stage(bytes.NewReader(buf.Bytes()), staged); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(staged, "backup-key")); err == nil {
		t.Error("the bundle has a backup-key of its own")
	}
	if err := Install(ctx, staged, next.paths, next.lab, next.st, next.sec); err != nil {
		t.Fatal(err)
	}

	got, err := config.Load(next.lab)
	if err != nil {
		t.Fatal(err)
	}
	if got.Domain != "example.com" || got.Name != "Smith family" || got.Firewall.SSH != "any" || got.Paths.StateDir != next.paths.StateDir {
		t.Errorf("the new controller's lab.yaml: domain %q, name %q, SSH %q, state %q", got.Domain, got.Name, got.Firewall.SSH, got.Paths.StateDir)
	}
	// The VPN and the DNS server at home stay on the old controller (and
	// other labs' backups, had it stored any).
	if got.VPN.Server != "n-0000000001" || got.Resolver.Server != "n-0000000001" {
		t.Errorf("VPN on %q, DNS on %q: want both left on the old controller", got.VPN.Server, got.Resolver.Server)
	}
	if v, _ := next.st.Setting(ctx, "guests.server"); v != "" {
		t.Errorf("other labs' backups pinned to %q, though it stores none", v)
	}
	if us, _ := next.st.ListUsers(ctx); len(us) != 1 {
		t.Errorf("people: %+v", us)
	}
	if srv, _ := next.st.Servers(ctx); len(srv) != 1 || srv[0].ID != "n-0000000001" || srv[0].Addr != "100.96.0.2" {
		t.Errorf("servers: %+v", srv)
	}
	in, err := instance.Load(filepath.Join(next.paths.InstancesDir(), "immich.yaml"))
	if err != nil || in.Host != "n-0000000001" {
		t.Errorf("immich on the new controller: %+v, %v", in, err)
	}
	for file, want := range map[string]string{"labca/ca.key": "the CA's key", "packages/immich/2.0.yaml": "name: immich",
		"mail-password": "smtp", "backup-key": "the recovery key", "backup-key.own": "next's own backup key"} {
		if data, _ := os.ReadFile(filepath.Join(next.paths.StateDir, file)); string(data) != want {
			t.Errorf("%s = %q, want %q", file, data, want)
		}
	}
	for name, want := range map[string]string{"roostack-caddy-dns-api_token": "dns", "roostack-immich-sso-client-secret": "sso",
		"roostack-immich-mail-password": "mail", "roostack-forgejo-db-password": "next's own", "roostack-immich-db-password": ""} {
		if string(next.sec.m[name]) != want {
			t.Errorf("secret %s = %q, want %q", name, next.sec.m[name], want)
		}
	}
	if _, err := os.Stat(staged); err == nil {
		t.Error("the staged bundle is still there")
	}
	// A lab with no services still gets the services' folder.
	empty := newServer(t, oldLab)
	var eb bytes.Buffer
	if err := Make(ctx, &eb, Source{Paths: empty.paths, LabFile: empty.lab, Store: empty.st, Secrets: empty.sec, Self: "n-0000000001",
		Next: "n-0000000002", Old: store.Server{ID: "n-0000000001", Addr: "100.96.0.2", PublicKey: "kold"}}); err == nil {
		t.Error("a bundle for a server that isn't in the lab")
	}
	if err := empty.st.AddJoinCode(ctx, store.JoinCode{TokenHash: "t", Addr: "100.96.0.2", PublicKey: "knext", Expires: now.Add(time.Hour)}); err != nil {
		t.Fatal(err)
	}
	if _, err := empty.st.Join(ctx, "t", store.Server{ID: "n-0000000002", Name: "next", PublicKey: "knext"}, now); err != nil {
		t.Fatal(err)
	}
	eb.Reset()
	if err := Make(ctx, &eb, Source{Paths: empty.paths, LabFile: empty.lab, Store: empty.st, Secrets: empty.sec, Self: "n-0000000001",
		Next: "n-0000000002", Old: store.Server{ID: "n-0000000001", Addr: "100.96.0.2", PublicKey: "kold"}}); err != nil {
		t.Fatal(err)
	}
	to := newServer(t, nextLab)
	es := filepath.Join(to.paths.StateDir, "staged")
	if err := Stage(&eb, es); err != nil {
		t.Fatal(err)
	}
	if err := Install(ctx, es, to.paths, to.lab, to.st, to.sec); err != nil {
		t.Fatal(err)
	}
	if fi, err := os.Stat(to.paths.InstancesDir()); err != nil || !fi.IsDir() {
		t.Errorf("no services' folder after a lab with no services: %v", err)
	}

	// The old controller drops the lab's part.
	if err := Drop(ctx, old.paths, old.lab, old.st, old.sec, "old's own key"); err != nil {
		t.Fatal(err)
	}
	ol, err := config.Load(old.lab)
	if err != nil {
		t.Fatal(err)
	}
	if ol.Domain != "" || ol.Firewall.SSH != "lan" {
		t.Errorf("the old controller's lab.yaml: domain %q, SSH %q", ol.Domain, ol.Firewall.SSH)
	}
	for _, gone := range []string{"labca", "packages", "services", "mail-password"} {
		if _, err := os.Stat(filepath.Join(old.paths.StateDir, gone)); err == nil {
			t.Errorf("%s is still on the old controller", gone)
		}
	}
	if data, _ := os.ReadFile(filepath.Join(old.paths.StateDir, "backup-key")); string(data) != "old's own key\n" {
		t.Errorf("the old controller's backup key is %q, want its own, not the recovery key", data)
	}
	if _, ok := old.sec.m["roostack-caddy-dns-api_token"]; ok {
		t.Error("the DNS login is still on the old controller")
	}
	if _, ok := old.sec.m["roostack-immich-mail-password"]; !ok {
		t.Error("the old controller's service lost its mail password")
	}
	if us, _ := old.st.ListUsers(ctx); len(us) != 0 {
		t.Errorf("people left on the old controller: %+v", us)
	}
}

// A bundle writes only where the lab's state goes.
func TestStageRefuses(t *testing.T) {
	for _, name := range []string{"../etc/passwd", "/etc/passwd", "node.json", "labnet/node.key", "services/../x.yaml", "services/a/b.yaml", "backup-key"} {
		var buf bytes.Buffer
		gz := gzip.NewWriter(&buf)
		tw := tar.NewWriter(gz)
		for _, n := range []string{labEntry, dbEntry, secretsEntry, name} {
			tw.WriteHeader(&tar.Header{Name: n, Mode: 0o600, Size: 1, Typeflag: tar.TypeReg})
			tw.Write([]byte("x"))
		}
		tw.Close()
		gz.Close()
		err := Stage(&buf, filepath.Join(t.TempDir(), "staged"))
		if err == nil || !strings.Contains(err.Error(), "isn't part of a lab's state") {
			t.Errorf("%s: %v", name, err)
		}
	}
}
