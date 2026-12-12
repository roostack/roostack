package handover

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"net/netip"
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
	// A server backing up to the old controller's disk, at its store.
	if err := old.st.SetBackupTarget(ctx, store.BackupTarget{ServerID: "n-0000000002", Provider: "server:n-0000000001",
		Repository: "rest:http://100.96.0.1:8000/n-0000000002/lab-1", StoreHost: "n-0000000001"}); err != nil {
		t.Fatal(err)
	}
	write(t, filepath.Join(old.paths.InstancesDir(), "immich.yaml"), "package: immich\nversion: \"2.0\"\nhost: n-0000000001\n")
	write(t, filepath.Join(old.paths.InstancesDir(), "forgejo.yaml"), "package: forgejo\nversion: \"15.0\"\nhost: n-0000000002\n")
	write(t, filepath.Join(old.paths.StateDir, "labca", "ca.key"), "the CA's key")
	write(t, filepath.Join(old.paths.StateDir, "packages", "immich", "2.0.yaml"), "name: immich")
	write(t, filepath.Join(old.paths.StateDir, "mail-password"), "smtp")
	write(t, filepath.Join(old.paths.StateDir, "backup-key"), "the recovery key")
	old.sec.m = map[string][]byte{"roostack-caddy-dns-api_token": []byte("dns"), "roostack-immich-sso-client-secret": []byte("sso"),
		"roostack-immich-mail-password": []byte("mail"), "roostack-immich-db-password": []byte("old's own"),
		"roostack-forgejo-sso-client-secret": []byte("forgejo's sso"), "roostack-forgejo-mail-password": []byte("forgejo's mail")}
	write(t, filepath.Join(old.paths.StateDir, "node.json"), `{"id": "n-0000000001", "name": "nuc"}`)

	// The next one, a node: its own SSH setting and backup key.
	nextLab := config.Default()
	nextLab.Firewall.SSH = "any"
	next := newServer(t, nextLab)
	write(t, filepath.Join(next.paths.StateDir, "backup-key"), "next's own backup key")
	next.sec.m = map[string][]byte{"roostack-forgejo-db-password": []byte("next's own")}

	var buf bytes.Buffer
	err := Make(ctx, &buf, Source{Paths: old.paths, LabFile: old.lab, Store: old.st, Secrets: old.sec, Self: "n-0000000001", Next: "n-0000000002",
		Old: store.Server{ID: "n-0000000001", Name: "nuc", Addr: "100.96.0.3", PublicKey: "kold"}, Moved: netip.MustParseAddr("100.96.0.3")})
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
	if srv, _ := next.st.Servers(ctx); len(srv) != 1 || srv[0].ID != "n-0000000001" || srv[0].Addr != "100.96.0.3" {
		t.Errorf("servers: %+v", srv)
	}
	// Backups at the old controller's store follow it to its new address.
	if ts, _ := next.st.BackupTargets(ctx); len(ts) != 1 || ts[0].Repository != "rest:http://100.96.0.3:8000/n-0000000002/lab-1" {
		t.Errorf("backup targets: %+v", ts)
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
	to := newServer(t, config.Default())
	es := filepath.Join(to.paths.StateDir, "staged")
	if err := Stage(&eb, es); err != nil {
		t.Fatal(err)
	}
	if err := Install(ctx, es, to.paths, to.lab, to.st, to.sec); err != nil {
		t.Fatal(err)
	}
	if got, _ := config.Load(to.lab); got.Firewall.SSH != "lan" {
		t.Errorf("a new controller with no SSH choice of its own has %q, want the lab's", got.Firewall.SSH)
	}
	if fi, err := os.Stat(to.paths.InstancesDir()); err != nil || !fi.IsDir() {
		t.Errorf("no services' folder after a lab with no services: %v", err)
	}

	// The old controller drops the lab's part.
	if err := Drop(ctx, old.paths, old.lab, old.st, old.sec, "old's own key", nil); err != nil {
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
	for _, kept := range []string{"roostack-immich-mail-password", "roostack-immich-sso-client-secret", "roostack-immich-db-password"} {
		if _, ok := old.sec.m[kept]; !ok {
			t.Errorf("the old controller's own service lost %s", kept)
		}
	}
	// Forgejo runs on next, which has its own copies from its assignment.
	for _, gone := range []string{"roostack-forgejo-sso-client-secret", "roostack-forgejo-mail-password"} {
		if _, ok := old.sec.m[gone]; ok {
			t.Errorf("%s, for a service on another server, is still on the old controller", gone)
		}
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

// The old controller's backups on its own disk become a store on it; a
// drive, or a folder elsewhere, stops the hand-over first.
func TestStoreMove(t *testing.T) {
	ctx := context.Background()
	lab := config.Default()
	s := newServer(t, lab)
	lab.Paths = s.paths
	lab.Paths.MediaDir = filepath.Join(s.paths.StateDir, "srv", "media")
	if err := lab.Save(s.lab); err != nil {
		t.Fatal(err)
	}
	labID, _ := s.st.LabID(ctx)
	repo := filepath.Join(lab.Paths.BackupStoreDir(), "roostack", labID, "n-0000000001")
	write(t, filepath.Join(repo, "config"), "a restic repository")

	// None yet: nothing to do.
	if m, err := PlanStoreMove(ctx, lab.Paths, s.st, "n-0000000001", "100.96.0.4"); m != nil || err != nil {
		t.Fatalf("no backups: %+v, %v", m, err)
	}
	// A drive: refused, saying what to do.
	s.st.SetBackupTarget(ctx, store.BackupTarget{ServerID: "n-0000000001", Provider: "drive:abc", Repository: "/mnt/roostack-backup/roostack/x"})
	if _, err := PlanStoreMove(ctx, lab.Paths, s.st, "n-0000000001", "100.96.0.4"); err == nil || !strings.Contains(err.Error(), "choose another place") {
		t.Errorf("a drive: %v", err)
	}
	// Online storage: nothing to do.
	s.st.SetBackupTarget(ctx, store.BackupTarget{ServerID: "n-0000000001", Provider: "provider:1", Repository: "s3:https://s3.example.com/b/x"})
	if m, err := PlanStoreMove(ctx, lab.Paths, s.st, "n-0000000001", "100.96.0.4"); m != nil || err != nil {
		t.Errorf("online storage: %+v, %v", m, err)
	}
	// Its own disk: a store on it.
	s.st.SetBackupTarget(ctx, store.BackupTarget{ServerID: "n-0000000001", Provider: "folder:own", Repository: repo})
	m, err := PlanStoreMove(ctx, lab.Paths, s.st, "n-0000000001", "100.96.0.4")
	if err != nil || m == nil {
		t.Fatalf("its own disk: %+v, %v", m, err)
	}
	want := "rest:http://100.96.0.4:8000/n-0000000001/" + labID
	if m.Target.Repository != want || m.Target.StoreHost != "n-0000000001" || m.Target.StoreHash == "" || m.AdminHash == "" {
		t.Errorf("the store's record: %+v", m)
	}
	if err := m.record(ctx, s.st); err != nil {
		t.Fatal(err)
	}
	if _, _, ok, _ := s.st.StoreAdmin(ctx, "n-0000000001"); !ok {
		t.Error("no admin access to the store")
	}
	if err := m.apply(s.lab); err != nil {
		t.Fatal(err)
	}
	if data, _ := os.ReadFile(filepath.Join(lab.Paths.BackupStoreDir(), "n-0000000001", labID, "config")); string(data) != "a restic repository" {
		t.Error("the repository didn't move into the store")
	}
	if _, err := os.Stat(filepath.Join(lab.Paths.BackupStoreDir(), "roostack")); err == nil {
		t.Error("the empty folders it was in are still there")
	}
	got, _ := config.Load(s.lab)
	if got.Backup.Repository != want || !got.Backup.PrunedByController || len(got.Backup.Env) != 2 {
		t.Errorf("lab.yaml's backup: %+v", got.Backup)
	}
	// A copy on a drive: refused.
	s.st.SetBackupCopy(ctx, store.BackupTarget{ServerID: "n-0000000001", Provider: "drive:def", Repository: "/mnt/other/x"})
	if _, err := PlanStoreMove(ctx, lab.Paths, s.st, "n-0000000001", "100.96.0.4"); err == nil || !strings.Contains(err.Error(), "copy") {
		t.Errorf("a copy on a drive: %v", err)
	}
}

// A hand-over between home and the internet moves the lab's kind of
// place with the job: on the internet the edge and the relay go; at home
// the chosen way in comes; where each server is, the relay's note, and
// the old controller's own LAN address don't come along.
func TestBundleCrossing(t *testing.T) {
	ctx := context.Background()
	for _, tc := range []struct {
		name    string
		before  func(*config.Lab)
		cross   Crossing
		check   func(t *testing.T, l config.Lab)
		relay   string
		nextLoc string
		oldLoc  string
	}{
		{"to the internet", func(l *config.Lab) { l.Public.Edge, l.Public.Relay = "n-0000000005", true },
			Crossing{Network: config.NetworkInternet, UITunnelOnly: true},
			func(t *testing.T, l config.Lab) {
				if !l.OnInternet() || !l.Public.UITunnelOnly || l.Public.Edge != "" {
					t.Errorf("lab.yaml: network %q, tunnel %v, edge %q", l.Network, l.Public.UITunnelOnly, l.Public.Edge)
				}
			}, "off", "away", "home"},
		{"home through the old server", func(l *config.Lab) { l.Network, l.Public.UITunnelOnly = config.NetworkInternet, true },
			Crossing{Network: config.NetworkHome, Edge: "n-0000000001"},
			func(t *testing.T, l config.Lab) {
				if l.OnInternet() || l.Public.UITunnelOnly || l.Public.Edge != "n-0000000001" {
					t.Errorf("lab.yaml: network %q, tunnel %v, edge %q", l.Network, l.Public.UITunnelOnly, l.Public.Edge)
				}
			}, "", "home", "away"},
		{"home through the relay", func(l *config.Lab) { l.Network = config.NetworkInternet },
			Crossing{Network: config.NetworkHome, Relay: true},
			func(t *testing.T, l config.Lab) {
				if l.OnInternet() || l.Public.Edge != "" {
					t.Errorf("lab.yaml: network %q, edge %q", l.Network, l.Public.Edge)
				}
			}, "on", "home", "away"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			oldLab := config.Default()
			oldLab.Domain = "example.com"
			oldLab.DNS.LANIP = "192.168.1.20"
			tc.before(&oldLab)
			old := newServer(t, oldLab)
			old.st.AddJoinCode(ctx, store.JoinCode{TokenHash: "t", Addr: "100.96.0.2", PublicKey: "knext", Expires: time.Now().Add(time.Hour)})
			old.st.Join(ctx, "t", store.Server{ID: "n-0000000002", Name: "next", PublicKey: "knext"}, time.Now())
			var buf bytes.Buffer
			cross := tc.cross
			if err := Make(ctx, &buf, Source{Paths: old.paths, LabFile: old.lab, Store: old.st, Secrets: old.sec, Self: "n-0000000001",
				Next: "n-0000000002", Old: store.Server{ID: "n-0000000001", Addr: "100.96.0.3", PublicKey: "kold"}, Cross: &cross,
				Dials: map[string]string{"n-0000000001": "203.0.113.5:51820"}}); err != nil {
				t.Fatal(err)
			}
			next := newServer(t, config.Default())
			staged := filepath.Join(next.paths.StateDir, "staged")
			if err := Stage(&buf, staged); err != nil {
				t.Fatal(err)
			}
			if err := Install(ctx, staged, next.paths, next.lab, next.st, next.sec); err != nil {
				t.Fatal(err)
			}
			got, err := config.Load(next.lab)
			if err != nil {
				t.Fatal(err)
			}
			tc.check(t, got)
			if got.DNS.LANIP != "" {
				t.Errorf("the old controller's LAN address came along: %q", got.DNS.LANIP)
			}
			if v, _ := next.st.Setting(ctx, RelayKey); v != tc.relay {
				t.Errorf("relay note %q, want %q", v, tc.relay)
			}
			if v, _ := next.st.Setting(ctx, "server-location.n-0000000002"); v != tc.nextLoc {
				t.Errorf("next's location %q, want %q", v, tc.nextLoc)
			}
			if v, _ := next.st.Setting(ctx, "server-location.n-0000000001"); v != tc.oldLoc {
				t.Errorf("the old controller's location %q, want %q", v, tc.oldLoc)
			}
			if srv, _ := next.st.Servers(ctx); len(srv) != 1 || srv[0].Dial != "203.0.113.5:51820" {
				t.Errorf("servers: %+v", srv)
			}
		})
	}
}
