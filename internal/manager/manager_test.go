package manager

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"roostack.cloud/roostack/internal/agent"
	"roostack.cloud/roostack/internal/config"
	"roostack.cloud/roostack/internal/dns"
	"roostack.cloud/roostack/internal/instance"
	"roostack.cloud/roostack/internal/node"
	"roostack.cloud/roostack/internal/nodeid"
	"roostack.cloud/roostack/internal/pkgspec"
	"roostack.cloud/roostack/internal/pkgtest"
	"roostack.cloud/roostack/internal/reconcile"
	"roostack.cloud/roostack/internal/s3api"
	"roostack.cloud/roostack/internal/s3api/s3fake"
	"roostack.cloud/roostack/internal/state"
	"roostack.cloud/roostack/internal/trust"
	"roostack.cloud/roostack/internal/usererr"
)

type fakeSystemd struct {
	mu    sync.Mutex
	calls []string
}

func (f *fakeSystemd) rec(verb string, u []string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, verb+" "+strings.Join(u, " "))
	return nil
}
func (f *fakeSystemd) DaemonReload(context.Context) error         { return f.rec("daemon-reload", nil) }
func (f *fakeSystemd) Start(_ context.Context, u ...string) error { return f.rec("start", u) }
func (f *fakeSystemd) StartNoBlock(_ context.Context, u ...string) error {
	return f.rec("start --no-block", u)
}
func (f *fakeSystemd) Restart(_ context.Context, u ...string) error { return f.rec("restart", u) }
func (f *fakeSystemd) Stop(_ context.Context, u ...string) error    { return f.rec("stop", u) }
func (f *fakeSystemd) ReloadOrRestart(_ context.Context, u ...string) error {
	return f.rec("reload-or-restart", u)
}
func (f *fakeSystemd) SetProperty(context.Context, string, ...string) error { return nil }

type fakeSecrets struct {
	mu     sync.Mutex
	values map[string][]byte
}

func (f *fakeSecrets) List(context.Context) (map[string]bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := map[string]bool{}
	for k := range f.values {
		out[k] = true
	}
	return out, nil
}
func (f *fakeSecrets) Read(_ context.Context, name string) ([]byte, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	v, ok := f.values[name]
	if !ok {
		return nil, errors.New("no such secret")
	}
	return v, nil
}
func (f *fakeSecrets) Remove(_ context.Context, name string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	delete(f.values, name)
	return nil
}
func (f *fakeSecrets) Replace(_ context.Context, name string, v []byte) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.values[name] = v
	return nil
}
func (f *fakeSecrets) Create(_ context.Context, name string, v []byte) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.values[name] = v
	return nil
}

// local is the manager's server, which does the work.
func local(m *Manager) *node.Local { return m.Node.(*node.Local) }

func newManager(t *testing.T) (*Manager, *fakeSecrets) {
	t.Helper()
	root := t.TempDir()
	lab := config.Default()
	lab.Domain = "lab.example.com"
	lab.DNS.Provider = "cloudflare"
	lab.Paths = config.Paths{
		StateDir: filepath.Join(root, "state"), HomeDir: filepath.Join(root, "home"),
		ServicesDir: filepath.Join(root, "srv"), MediaDir: filepath.Join(root, "media"),
		CatalogDir: filepath.Join(root, "catalog"),
	}
	pkgtest.Catalog(t, lab.Paths.CatalogDir)
	// Forgejo is added by the tests that want it (addForgejo).
	os.RemoveAll(lab.Paths.CatalogPackageDir("forgejo"))
	os.MkdirAll(lab.Paths.InstancesDir(), 0o755)
	secrets := &fakeSecrets{values: map[string][]byte{dns.SecretName("api_token"): []byte("existing")}}
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	m := &Manager{Lab: lab, Log: log, Node: &node.Local{
		Lab:        lab,
		Reconciler: &reconcile.Reconciler{Paths: lab.Paths, Systemd: &fakeSystemd{}, Secrets: secrets},
		Log:        log,
	}}
	// Online storage is a bucket that keeps no versions, unless a test
	// gives one that does: no test reaches a real provider.
	plain := httptest.NewServer(&s3fake.Bucket{Name: "b"})
	t.Cleanup(plain.Close)
	m.NewS3 = func(s3 S3Provider) *s3api.Client {
		return &s3api.Client{Endpoint: plain.URL, Bucket: "b", AccessKey: s3.AccessKey, SecretKey: s3.SecretKey}
	}
	// A test may end while an apply it started is still writing files
	// (e.g. state/caddy): wait for it before the temporary directory goes.
	// Cleanups run last-registered first, so this runs before root's removal.
	t.Cleanup(m.Wait)
	return m, secrets
}

func TestInstallAndRemove(t *testing.T) {
	m, secrets := newManager(t)
	ctx := context.Background()

	items, err := m.Catalog() // every fixture but Forgejo (newManager)
	if err != nil || len(items) != len(pkgtest.Names)-1 || items[0].Title != "Immich" || items[0].Installed {
		t.Fatalf("catalog: %+v %v", items, err)
	}

	err = m.Install(ctx, "vaultwarden", InstallRequest{Subdomain: "Passwords", Settings: map[string]string{}})
	if err != nil {
		t.Fatal(err)
	}
	m.Wait()
	if st := m.Status(); st.LastErr != nil || st.Running || !st.Finished {
		t.Fatalf("apply status: %+v", st)
	}

	in, err := instance.Load(state.InstanceFile(m.Lab, "vaultwarden"))
	if err != nil {
		t.Fatal(err)
	}
	if in.Local {
		t.Error("a registry package's service isn't the Owner's own")
	}
	r := in.Routes["web"]
	if r.Subdomain != "passwords" || r.Port != config.DefaultRoutePortMin {
		t.Errorf("route = %+v, want subdomain passwords and the first port", r)
	}
	if in.Settings["signups_allowed"] != false {
		t.Errorf("unticked checkbox should be false, got %v", in.Settings["signups_allowed"])
	}
	if _, ok := secrets.values["roostack-vaultwarden-admin_token"]; !ok {
		t.Error("generated secret not created")
	}
	if _, err := os.Stat(filepath.Join(m.Lab.Paths.QuadletDir(), "roostack-vaultwarden-app.container")); err != nil {
		t.Error("quadlet not written:", err)
	}
	// The lab keeps the package file it installed from (SPEC.md §8.3.1).
	kept := m.Lab.Paths.LabPackageFile("vaultwarden", in.Version)
	if fi, err := os.Stat(kept); err != nil || fi.Mode().Perm() != 0o644 {
		t.Errorf("the lab's copy of the package: %v %v", fi, err)
	}

	items, _ = m.Catalog()
	if !items[len(items)-1].Installed { // Vaultwarden comes last
		t.Error("vaultwarden should show as installed")
	}

	// Same name twice, and a clashing web address, are user errors.
	var fe *usererr.Error
	if err := m.Install(ctx, "vaultwarden", InstallRequest{}); !errors.As(err, &fe) {
		t.Errorf("second install: %v, want a form error", err)
	}
	err = m.Install(ctx, "immich", InstallRequest{Subdomain: "passwords", Settings: map[string]string{"machine_learning": "on"}})
	if !errors.As(err, &fe) || !strings.Contains(fe.Msg, "already used") {
		t.Errorf("clashing subdomain: %v", err)
	}
	if _, err := os.Stat(state.InstanceFile(m.Lab, "immich")); !os.IsNotExist(err) {
		t.Error("a rejected install must not save anything")
	}

	// A second service gets the next port.
	if err := m.Install(ctx, "immich", InstallRequest{Settings: map[string]string{"machine_learning": "on"}}); err != nil {
		t.Fatal(err)
	}
	m.Wait()
	im, _ := instance.Load(state.InstanceFile(m.Lab, "immich"))
	if im.Routes["web"].Port != config.DefaultRoutePortMin+1 || im.Settings["machine_learning"] != true {
		t.Errorf("immich instance: %+v", im)
	}

	// Turned off for a while, only its network stays; turned on, it's
	// back (SPEC.md §6.3.5).
	container := filepath.Join(m.Lab.Paths.QuadletDir(), "roostack-vaultwarden-app.container")
	if err := m.SetOff(ctx, "vaultwarden", true, "sam"); err != nil {
		t.Fatal(err)
	}
	m.Wait()
	if vw, _ := instance.Load(state.InstanceFile(m.Lab, "vaultwarden")); vw.Off == nil || vw.Off.By != "sam" {
		t.Errorf("turned off: %+v", vw.Off)
	}
	if _, err := os.Stat(container); !os.IsNotExist(err) {
		t.Error("turned off, its container's file is still there")
	}
	if _, err := os.Stat(filepath.Join(m.Lab.Paths.QuadletDir(), "roostack-vaultwarden.network")); err != nil {
		t.Errorf("turned off, its network goes: %v", err)
	}
	if u := m.AvailableUpdates(ctx)["vaultwarden"]; u != nil && !strings.Contains(u.Blocked, "Turn") {
		t.Errorf("an update of a service turned off isn't blocked: %+v", u)
	}
	if err := m.SetOff(ctx, "vaultwarden", false, "sam"); err != nil {
		t.Fatal(err)
	}
	m.Wait()
	if _, err := os.Stat(container); err != nil {
		t.Errorf("turned on, its container's file isn't back: %v", err)
	}

	// After a lab restore, turned off: turned on, only its databases run
	// and its dumps are loaded; then its app starts (labrestore).
	file := state.InstanceFile(m.Lab, "vaultwarden")
	vw, _ := instance.Load(file)
	taken := time.Now().Add(-time.Hour)
	vw.DumpsPending = &instance.Restored{Backup: "backup:n1@abc", Taken: taken}
	vw.Off = &config.Pause{Since: time.Now(), By: "sam"}
	vw.Save(file)
	loads := 0
	m.LoadDumps = func() { loads++ }
	if err := m.SetOff(ctx, "vaultwarden", false, "sam"); err != nil {
		t.Fatal(err)
	}
	m.Wait()
	if _, err := os.Stat(container); !os.IsNotExist(err) || loads != 1 {
		t.Errorf("turned on with its dumps waiting: the app's file is there (%v), or %d loads asked for", err, loads)
	}
	if err := m.DumpsLoaded("vaultwarden", nil); err != nil {
		t.Fatal(err)
	}
	m.Wait()
	if vw, _ := instance.Load(file); vw.DumpsPending != nil || vw.Held != nil {
		t.Errorf("its dumps loaded: %+v", vw)
	}
	if _, err := os.Stat(container); err != nil {
		t.Errorf("its dumps loaded, its app's file isn't back: %v", err)
	}
	// Dumps that don't load: held stopped, with the backup they came from.
	vw, _ = instance.Load(file)
	vw.DumpsPending = &instance.Restored{Backup: "backup:n1@abc", Taken: taken}
	vw.Save(file)
	if err := m.DumpsLoaded("vaultwarden", errors.New("pg_restore failed")); err != nil {
		t.Fatal(err)
	}
	m.Wait()
	if vw, _ := instance.Load(file); vw.DumpsPending != nil || vw.Held == nil || vw.Held.Backup != "backup:n1@abc" ||
		!vw.Held.Taken.Equal(taken) || vw.Held.Error != "pg_restore failed" {
		t.Errorf("its dumps didn't load: %+v", vw)
	}
	if _, err := os.Stat(container); !os.IsNotExist(err) {
		t.Error("held, its app's file is still there")
	}
	vw, _ = instance.Load(file)
	vw.Held = nil
	vw.Save(file)

	// Remove keeps the data.
	os.MkdirAll(filepath.Join(m.Lab.Paths.ServicesDir, "vaultwarden", "data"), 0o755)
	if err := m.Remove(ctx, "vaultwarden"); err != nil {
		t.Fatal(err)
	}
	m.Wait()
	if _, err := os.Stat(filepath.Join(m.Lab.Paths.QuadletDir(), "roostack-vaultwarden-app.container")); !os.IsNotExist(err) {
		t.Error("quadlet should be removed")
	}
	if _, err := os.Stat(filepath.Join(m.Lab.Paths.ServicesDir, "vaultwarden", "data")); err != nil {
		t.Error("data must be kept")
	}
	if _, err := os.Stat(kept); !os.IsNotExist(err) {
		t.Errorf("no service uses the lab's copy of vaultwarden's package: it goes (%v)", err)
	}
	if _, err := os.Stat(m.Lab.Paths.LabPackageFile("immich", im.Version)); err != nil {
		t.Errorf("immich's copy stays: %v", err)
	}
	if err := m.Remove(ctx, "vaultwarden"); !errors.Is(err, ErrNotFound) {
		t.Errorf("removing twice: %v", err)
	}
}

// A second copy of a package is a service of its own: its own name,
// title, address, units, secrets and data, and removed on its own
// (SPEC.md §8.2).
func TestSecondCopy(t *testing.T) {
	m, secrets := newManager(t)
	ctx := context.Background()
	if err := m.Install(ctx, "vaultwarden", InstallRequest{Settings: map[string]string{}}); err != nil {
		t.Fatal(err)
	}
	m.Wait()
	var fe *usererr.Error
	for _, bad := range []string{"Work Vault", "work", "passwords-work"} {
		if err := m.Install(ctx, "vaultwarden", InstallRequest{Name: bad}); !errors.As(err, &fe) || !strings.Contains(fe.Msg, "vaultwarden-") {
			t.Errorf("name %q: %v", bad, err)
		}
	}
	if err := m.Install(ctx, "vaultwarden", InstallRequest{Name: "vaultwarden-work", Settings: map[string]string{}}); !errors.As(err, &fe) ||
		!strings.Contains(fe.Msg, "already used") {
		t.Errorf("the same address as the first: %v", err)
	}
	err := m.Install(ctx, "vaultwarden", InstallRequest{Name: "vaultwarden-work", Title: "Vaultwarden (work)", Subdomain: "vault-work",
		Settings: map[string]string{}})
	if err != nil {
		t.Fatal(err)
	}
	m.Wait()
	if st := m.Status(); st.LastErr != nil {
		t.Fatalf("apply: %v", st.LastErr)
	}
	in, err := instance.Load(state.InstanceFile(m.Lab, "vaultwarden-work"))
	if err != nil || in.Name != "vaultwarden-work" || in.Package != "vaultwarden" || in.Title != "Vaultwarden (work)" {
		t.Fatalf("instance: %+v %v", in, err)
	}
	for _, f := range []string{"roostack-vaultwarden-app.container", "roostack-vaultwarden-work-app.container"} {
		if _, err := os.Stat(filepath.Join(m.Lab.Paths.QuadletDir(), f)); err != nil {
			t.Errorf("%s: %v", f, err)
		}
	}
	if _, ok := secrets.values["roostack-vaultwarden-work-admin_token"]; !ok {
		t.Error("its own generated secret")
	}
	if p, err := m.ServicePackage("vaultwarden-work"); err != nil || p.Title != "Vaultwarden (work)" || p.Name != "vaultwarden" {
		t.Errorf("its package, titled as itself: %+v %v", p, err)
	}
	if err := m.Install(ctx, "vaultwarden", InstallRequest{Name: "vaultwarden-work", Subdomain: "vault-3"}); !errors.As(err, &fe) ||
		!strings.Contains(fe.Msg, "already installed") {
		t.Errorf("the same name twice: %v", err)
	}
	// The title changes later; back to the package's when cleared.
	if err := m.SetTitle(ctx, "vaultwarden-work", "Work passwords"); err != nil {
		t.Fatal(err)
	}
	if p, _ := m.ServicePackage("vaultwarden-work"); p.Title != "Work passwords" {
		t.Errorf("title = %q", p.Title)
	}
	if err := m.SetTitle(ctx, "vaultwarden-work", "Vaultwarden"); err != nil {
		t.Fatal(err)
	}
	if in, _ := instance.Load(state.InstanceFile(m.Lab, "vaultwarden-work")); in.Title != "" {
		t.Errorf("the package's own title isn't stored: %q", in.Title)
	}
	if err := m.SetTitle(ctx, "../etc", "x"); !errors.Is(err, ErrNotFound) {
		t.Errorf("a bad name: %v", err)
	}
	if err := m.Remove(ctx, "vaultwarden-work"); err != nil {
		t.Fatal(err)
	}
	m.Wait()
	if _, err := os.Stat(filepath.Join(m.Lab.Paths.QuadletDir(), "roostack-vaultwarden-app.container")); err != nil {
		t.Error("removing the copy leaves the first alone")
	}
}

func TestBadNames(t *testing.T) {
	m, _ := newManager(t)
	for _, name := range []string{"../etc", "", "Vault", "a/b"} {
		if _, err := m.Package(name); !errors.Is(err, ErrNotFound) {
			t.Errorf("Package(%q) = %v", name, err)
		}
		if err := m.Remove(context.Background(), name); !errors.Is(err, ErrNotFound) {
			t.Errorf("Remove(%q) = %v", name, err)
		}
	}
}

func TestApplyErrorIsReported(t *testing.T) {
	m, secrets := newManager(t)
	// Without the DNS token (the domain step was skipped), Caddy waits and
	// the rest applies.
	delete(secrets.values, dns.SecretName("api_token"))
	if err := m.Install(context.Background(), "vaultwarden", InstallRequest{}); err != nil {
		t.Fatal(err)
	}
	m.Wait()
	if st := m.Status(); st.LastErr != nil {
		t.Errorf("a lab without its domain set up should still apply: %v", st.LastErr)
	}
	if _, err := os.Stat(filepath.Join(m.Lab.Paths.QuadletDir(), "roostack-vaultwarden-app.container")); err != nil {
		t.Error(err)
	}
	// A failing apply is reported.
	addForgejo(t, m)
	dir := m.Lab.Paths.QuadletDir()
	os.Chmod(dir, 0o500)
	defer os.Chmod(dir, 0o755)
	if err := m.Install(context.Background(), "forgejo", forgejoRequest()); err != nil {
		t.Fatal(err)
	}
	m.Wait()
	if st := m.Status(); st.LastErr == nil || !strings.Contains(st.LastErr.Error(), "permission denied") {
		t.Errorf("status: %+v, want the failure reported", st)
	}
}

func TestPorts(t *testing.T) {
	m, _ := newManager(t)
	ctx := context.Background()
	addForgejo(t, m)
	if err := m.Install(ctx, "forgejo", forgejoRequest()); err != nil {
		t.Fatal(err)
	}
	m.Wait()

	ports, err := m.Ports("forgejo")
	if err != nil || len(ports) != 1 || ports[0].Name != "ssh" || ports[0].Enabled || ports[0].HostPort != 2222 {
		t.Fatalf("ports = %+v, %v; want ssh off on 2222", ports, err)
	}

	var fe *usererr.Error
	if err := m.SetPort(ctx, "forgejo", "ssh", true, m.Lab.UIPort); !errors.As(err, &fe) || !strings.Contains(fe.Msg, "admin UI") {
		t.Errorf("UI port: %v", err)
	}
	if err := m.SetPort(ctx, "forgejo", "ssh", true, 22); !errors.As(err, &fe) {
		t.Errorf("port 22: %v", err)
	}
	if err := m.SetPort(ctx, "forgejo", "nope", true, 2222); !errors.Is(err, ErrNotFound) {
		t.Errorf("unknown port: %v", err)
	}

	if err := m.SetPort(ctx, "forgejo", "ssh", true, 2200); err != nil {
		t.Fatal(err)
	}
	m.Wait()
	unit, _ := os.ReadFile(filepath.Join(m.Lab.Paths.QuadletDir(), "roostack-forgejo-app.container"))
	if !strings.Contains(string(unit), "PublishPort=2200:2222/tcp") {
		t.Errorf("ssh port not published:\n%s", unit)
	}
	// Back to the package's default port: the override is dropped.
	m.SetPort(ctx, "forgejo", "ssh", false, 2222)
	m.Wait()
	in, _ := instance.Load(state.InstanceFile(m.Lab, "forgejo"))
	if o := in.Ports["ssh"]; o.HostPort != 0 || o.Enabled == nil || *o.Enabled {
		t.Errorf("override = %+v, want disabled with the default port", o)
	}
}

// TestPortExposure: a port made public by the Owner gets a public DNS
// record at the service's name, and back to home only, not; a well-known
// port can't be public (SPEC.md §8.1, "Public ports").
func TestPortExposure(t *testing.T) {
	m, _ := newManager(t)
	ctx := context.Background()
	addForgejo(t, m)
	if err := m.Install(ctx, "forgejo", forgejoRequest()); err != nil {
		t.Fatal(err)
	}
	m.Wait()
	in, _ := instance.Load(state.InstanceFile(m.Lab, "forgejo"))
	in.SettingUp = false
	in.Save(state.InstanceFile(m.Lab, "forgejo"))
	host := m.PortHost("forgejo")
	if host != "git.lab.example.com" { // its web address's
		t.Fatalf("port host %q", host)
	}
	m.SetPort(ctx, "forgejo", "ssh", true, 2222)
	if slices.Contains(m.PublicHosts(), host) {
		t.Error("a home-only port has a public record")
	}
	if err := m.SetPortExposure(ctx, "forgejo", "ssh", true); err != nil {
		t.Fatal(err)
	}
	m.Wait()
	if !slices.Contains(m.PublicHosts(), host) {
		t.Errorf("public hosts %v lack %s", m.PublicHosts(), host)
	}
	in, _ = instance.Load(state.InstanceFile(m.Lab, "forgejo"))
	if in.Ports["ssh"].Exposure != "public" {
		t.Errorf("saved %+v", in.Ports["ssh"])
	}
	if err := m.SetPortExposure(ctx, "forgejo", "ssh", false); err != nil {
		t.Fatal(err)
	}
	m.Wait()
	in, _ = instance.Load(state.InstanceFile(m.Lab, "forgejo"))
	if in.Ports["ssh"].Exposure != "" || slices.Contains(m.PublicHosts(), host) {
		t.Errorf("back home: %+v %v", in.Ports["ssh"], m.PublicHosts())
	}
	if err := m.SetPortExposure(ctx, "forgejo", "nope", true); !errors.Is(err, ErrNotFound) {
		t.Errorf("unknown port: %v", err)
	}

	// A port whose app trusts local addresses stays home, even if it was
	// public before its package said so (the security review of
	// 2026-11-19, L3).
	if err := m.SetPortExposure(ctx, "forgejo", "ssh", true); err != nil {
		t.Fatal(err)
	}
	m.Wait()
	file := m.Lab.Paths.LabPackageFile("forgejo", in.Version)
	data, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	os.WriteFile(file, bytes.Replace(data, []byte("trusts_local: false"), []byte("trusts_local: true"), 1), 0o644)
	ports, err := m.Ports("forgejo")
	if err != nil || len(ports) != 1 || !ports[0].StaysHome || ports[0].Exposure != pkgspec.ExposurePrivate {
		t.Errorf("ports %+v, %v", ports, err)
	}
	if err := m.SetPortExposure(ctx, "forgejo", "ssh", true); err == nil || !strings.Contains(err.Error(), "lets nearby addresses in more easily") {
		t.Errorf("made public: %v", err)
	}
}

// A clash state.Desired finds says what clashed: a port clash isn't
// reported as a web address's (it once was, by matching "already used").
func TestClashError(t *testing.T) {
	var fe *usererr.Error
	port := errors.Join(errors.New("other"), &state.PortInUseError{Service: "forgejo-work", Port: 2222, UsedBy: "forgejo"})
	if err := clashError(port); !errors.As(err, &fe) || !strings.Contains(fe.Msg, "port 2222") || strings.Contains(fe.Msg, "web address") {
		t.Errorf("port clash: %v", err)
	}
	host := errors.Join(&state.HostInUseError{Service: "immich", Host: "photos.lab.example.com", UsedBy: "vaultwarden"})
	if err := clashError(host); !errors.As(err, &fe) || !strings.Contains(fe.Msg, "web address") {
		t.Errorf("hostname clash: %v", err)
	}
	other := errors.New("no such package")
	if err := clashError(other); err != other {
		t.Errorf("anything else: %v", err)
	}
}

func addForgejo(t *testing.T, m *Manager) {
	t.Helper()
	dir := m.Lab.Paths.CatalogPackageDir("forgejo")
	os.MkdirAll(dir, 0o755)
	os.WriteFile(filepath.Join(dir, filepath.Base(pkgtest.File("forgejo"))), pkgtest.Read(t, "forgejo"), 0o644)
}

func forgejoRequest() InstallRequest {
	return InstallRequest{
		Settings: map[string]string{"admin_username": "mum", "admin_email": "mum@example.com"},
		Secrets:  map[string]string{"admin_password": "correct horse"},
	}
}

type fakeFirewall struct {
	mu      sync.Mutex
	applied []agent.Firewall
}

func (f *fakeFirewall) ApplyFirewall(_ context.Context, fw agent.Firewall) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.applied = append(f.applied, fw)
	return nil
}

func TestFirewallFollowsServices(t *testing.T) {
	m, _ := newManager(t)
	ctx := context.Background()
	fw := &fakeFirewall{}
	local(m).Firewall = fw
	addForgejo(t, m)

	m.Apply()
	m.Wait()
	for _, a := range fw.applied {
		if !a.Unchosen || a.SetupPort != 0 {
			t.Fatalf("the firewall must be left alone until the Owner chose SSH access: %+v", a)
		}
	}
	// During first-run setup, only the setup pages' port, for the home
	// network; then it goes (SPEC.md §6.3.2).
	local(m).SetSetupPort(config.SetupPort)
	m.Apply()
	m.Wait()
	if last := fw.applied[len(fw.applied)-1]; !last.Unchosen || last.SetupPort != config.SetupPort {
		t.Errorf("during setup: %+v", last)
	}
	local(m).SetSetupPort(0)
	local(m).Reapply("setup is finished")
	m.Wait()
	if last := fw.applied[len(fw.applied)-1]; !last.Unchosen || last.SetupPort != 0 {
		t.Errorf("after setup: %+v", last)
	}

	m.Lab.Firewall.SSH = config.SSHFromLAN
	local(m).Lab = m.Lab
	m.Install(ctx, "forgejo", forgejoRequest())
	m.Wait()
	m.SetPort(ctx, "forgejo", "ssh", true, 2222)
	m.Wait()
	last := fw.applied[len(fw.applied)-1]
	want := agent.Rule{Port: 2222, Proto: "tcp", For: trust.Home, Reason: "forgejo ssh"}
	if last.SSHFrom != agent.FromLAN || !slices.Contains(last.Allow, want) {
		t.Errorf("firewall = %+v, want SSH from the LAN and forgejo's port", last)
	}

	// A new SSH choice while running: the firewall is rebuilt at once,
	// with the service's port still there.
	local(m).UseSSH(config.SSHOff)
	m.Wait()
	fw.mu.Lock()
	last = fw.applied[len(fw.applied)-1]
	fw.mu.Unlock()
	if last.SSHFrom != agent.FromOff || !slices.Contains(last.Allow, want) {
		t.Errorf("after UseSSH: %+v", last)
	}
}

func TestOnlyThisNodesServices(t *testing.T) {
	m, _ := newManager(t)
	m.Lab.NodeID = "n-0000000001"
	local(m).ID = nodeid.Identity{ID: "n-0000000001", Name: "nuc"}
	ctx := context.Background()
	// Vaultwarden is installed here; Immich is placed on another server.
	if err := m.Install(ctx, "vaultwarden", InstallRequest{Settings: map[string]string{}}); err != nil {
		t.Fatal(err)
	}
	m.Wait()
	os.WriteFile(state.InstanceFile(m.Lab, "immich"), []byte("package: immich\nversion: 2.1.0-roostack.1\nhost: n-0000000002\n"), 0o640)
	m.Apply()
	m.Wait()
	if st := m.Status(); st.LastErr != nil {
		t.Fatal(st.LastErr)
	}
	in, _ := instance.Load(state.InstanceFile(m.Lab, "vaultwarden"))
	if in.Host != "n-0000000001" {
		t.Errorf("installed service's host = %q", in.Host)
	}
	if _, err := os.Stat(filepath.Join(m.Lab.Paths.QuadletDir(), "roostack-vaultwarden-app.container")); err != nil {
		t.Error("this server's service should be applied:", err)
	}
	if _, err := os.Stat(filepath.Join(m.Lab.Paths.QuadletDir(), "roostack-immich-server.container")); err == nil {
		t.Error("a service placed on another server must not be applied here")
	}
	// The controller gives every server's routes ports, each server from
	// its own range: the other server's first port is the same as ours.
	other, _ := instance.Load(state.InstanceFile(m.Lab, "immich"))
	mine, _ := instance.Load(state.InstanceFile(m.Lab, "vaultwarden"))
	if other.Routes["web"].Port == 0 || other.Routes["web"].Port != mine.Routes["web"].Port {
		t.Errorf("ports: other server %d, this one %d", other.Routes["web"].Port, mine.Routes["web"].Port)
	}
	servers, err := m.Servers()
	if err != nil || len(servers) != 1 {
		t.Fatal(servers, err)
	}
	if mc := servers[0]; mc.Name != "nuc" || !mc.Controller || !mc.This || !slices.Equal(mc.Services, []string{"vaultwarden"}) ||
		!mc.Status.Finished {
		t.Errorf("server = %+v", mc)
	}
}

func TestAssignmentHandsOverSecretsAndSetUp(t *testing.T) {
	m, secrets, kv, _ := newHookManager(t)
	ctx := context.Background()
	if err := m.Install(ctx, "forgejo", forgejoRequest()); err != nil {
		t.Fatal(err)
	}
	m.mu.Lock()
	kept, setUp := m.secrets, m.setUp
	m.mu.Unlock()
	if kept != nil || setUp != nil {
		t.Errorf("the manager must forget what it handed to the node: %v %v", kept, setUp)
	}
	m.Wait()
	local(m).WaitHooks()
	if _, ok := secrets.values["roostack-forgejo-admin_password"]; ok {
		t.Error("the node should have used and deleted the typed password")
	}
	if err := m.Remove(ctx, "forgejo"); err != nil {
		t.Fatal(err)
	}
	m.Wait()
	if v := kv.m["hooks.forgejo.install"]; v != "" {
		t.Errorf("setup progress after removing = %q", v)
	}
}

// On a lab on the internet a service starts public (SPEC.md §6.12), and
// its package's private paths stay closed until the Owner opens them.
func TestInstallPublic(t *testing.T) {
	m, _ := newManager(t)
	if err := m.Install(context.Background(), "vaultwarden", InstallRequest{Settings: map[string]string{}, Public: true}); err != nil {
		t.Fatal(err)
	}
	m.Wait()
	routes, err := m.Access("vaultwarden")
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range routes {
		if !r.Public {
			t.Errorf("%s should be public", r.Route)
		}
		for _, pp := range r.PrivatePaths {
			if pp.Open {
				t.Errorf("%s: %s opened without asking", r.Route, pp.Path)
			}
		}
	}
	if hosts := m.PublicHosts(); len(hosts) == 0 {
		t.Error("its address should be listed as public")
	}
}

// On a lab on the internet, CrowdSec starts with the public UI before
// anything has asked about sharing: it shares nothing until the Owner
// answers (SPEC.md §6.11, §6.12).
func TestNoSharingUntilAsked(t *testing.T) {
	m, _ := newManager(t)
	m.Lab.Network = config.NetworkInternet
	m.Node.(*node.Local).Lab.Network = config.NetworkInternet
	m.UpdateLab = func(change func(*config.Lab)) error { change(&m.Lab); return nil }
	quadlet := filepath.Join(m.Lab.Paths.QuadletDir(), "roostack-crowdsec.container")
	m.Apply()
	m.Wait()
	if data, err := os.ReadFile(quadlet); err != nil || !strings.Contains(string(data), "DISABLE_ONLINE_API=true") {
		t.Fatalf("before the Owner answers, CrowdSec shares nothing: %v\n%s", err, data)
	}
	if err := m.SetSignalSharing(true); err != nil {
		t.Fatal(err)
	}
	m.Wait()
	if data, _ := os.ReadFile(quadlet); strings.Contains(string(data), "DISABLE_ONLINE_API") {
		t.Error("once the Owner chooses to share, it does")
	}
}

// The install page's summary comes from the same draft as Install, with
// the port Install would pick, and saves nothing (SPEC.md §8.3.4).
func TestInstallSummary(t *testing.T) {
	m, _ := newManager(t)
	ctx := context.Background()
	if err := m.Install(ctx, "vaultwarden", InstallRequest{Settings: map[string]string{}}); err != nil {
		t.Fatal(err)
	}
	m.Wait()

	s, err := m.InstallSummary("immich", InstallRequest{Subdomain: "pics", Settings: map[string]string{"machine_learning": "on"}})
	if err != nil {
		t.Fatal(err)
	}
	if s.Memory != 2_750_000_000 || len(s.Addresses) != 1 || s.Addresses[0].Host != "pics.lab.example.com" {
		t.Errorf("summary: memory %d, addresses %+v", s.Memory, s.Addresses)
	}
	// The server it would run on: its memory (this test's machine's), and
	// what Vaultwarden, already there, expects.
	// The memory is read from /proc/meminfo, which only Linux has.
	if sv := s.Server; !sv.This || sv.Servers != 1 || sv.Expected != 50_000_000 ||
		runtime.GOOS == "linux" && (sv.Total <= 0 || sv.Available <= 0) {
		t.Errorf("server memory = %+v", sv)
	}
	caddy := s.Files[len(s.Files)-1]
	if want := fmt.Sprint(config.DefaultRoutePortMin + 1); !strings.Contains(caddy.Content, want) {
		t.Errorf("the Caddy site should use the next free port, %s:\n%s", want, caddy.Content)
	}
	if _, err := os.Stat(state.InstanceFile(m.Lab, "immich")); !os.IsNotExist(err) {
		t.Errorf("the summary saved an instance: %v", err)
	}

	// The form's mistakes are the same as Install's.
	var fe *usererr.Error
	if _, err := m.InstallSummary("immich", InstallRequest{Name: "other"}); !errors.As(err, &fe) {
		t.Errorf("a bad name: %v, want a form error", err)
	}

	data, err := m.PackageFile("vaultwarden")
	if err != nil || !strings.Contains(string(data), "name: vaultwarden") {
		t.Errorf("package file: %v", err)
	}
	if _, err := m.PackageFile("../etc"); !errors.Is(err, ErrNotFound) {
		t.Errorf("a bad name: %v, want not found", err)
	}
	// The logo is beside the package's files in the catalog.
	if icon, err := m.PackageIcon("vaultwarden"); err != nil || !strings.HasPrefix(string(icon), "\x89PNG") {
		t.Errorf("icon: %v", err)
	}
	if _, err := m.PackageIcon("nope"); !errors.Is(err, ErrNotFound) {
		t.Errorf("an unknown package's icon: %v, want not found", err)
	}
	// A package needing a newer Roostack has only its logo: it's served,
	// but not listed or offered.
	icon, _ := m.PackageIcon("vaultwarden")
	if err := os.MkdirAll(m.Lab.Paths.CatalogPackageDir("later"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(m.Lab.Paths.CatalogPackageDir("later"), "icon.png"), icon, 0o644); err != nil {
		t.Fatal(err)
	}
	if got, err := m.PackageIcon("later"); err != nil || string(got) != string(icon) {
		t.Errorf("the logo of a package needing a newer Roostack: %v", err)
	}
	if _, err := m.Package("later"); !errors.Is(err, ErrNotFound) {
		t.Errorf("a package needing a newer Roostack is offered: %v", err)
	}
	if items, _ := m.Catalog(); len(items) != len(pkgtest.Names)-1 || !items[1].Icon || len(items[1].Categories) == 0 {
		t.Errorf("catalog: %+v", items)
	}
}

// The controller's first join code sets up Roostack's network while
// Roostack runs: its firewall lets servers join at once, with no restart
// (which waits for first-run setup to finish).
func TestFirewallTakesTheNetwork(t *testing.T) {
	m, _ := newManager(t)
	fw := &fakeFirewall{}
	local(m).Firewall = fw
	m.Lab.Firewall.SSH = config.SSHFromLAN
	local(m).Lab = m.Lab
	m.Apply()
	m.Wait()
	wg := func() bool {
		fw.mu.Lock()
		defer fw.mu.Unlock()
		last := fw.applied[len(fw.applied)-1]
		return slices.ContainsFunc(last.Allow, func(r agent.Rule) bool { return r.Port == agent.WireGuardPort && r.Proto == "udp" })
	}
	if wg() {
		t.Fatal("WireGuard's port before the network")
	}
	local(m).UseNetwork(config.RoleController, "100.96.0.1")
	m.Wait()
	if !wg() {
		t.Error("WireGuard's port isn't open once the network is set up")
	}
}

// TestPortOnlyAddress: a package with ports and no web address offers a
// name for them, its own by default, chosen at install like a web
// address (SPEC.md §8.1, "Public ports").
func TestPortOnlyAddress(t *testing.T) {
	m, _ := newManager(t)
	p, err := pkgspec.Parse([]byte(`schema: roostack/v1alpha1
name: relay
title: Relay
version: "1"
containers:
  app: { image: x }
ports:
  id: { title: ID, container: app, port: 21116, host_port: 31116, enabled: true }
`))
	if err != nil {
		t.Fatal(err)
	}
	if BaseSubdomain(p) != "relay" || !HasAddress(p) {
		t.Errorf("base %q", BaseSubdomain(p))
	}
	if sub, _, _ := NewServiceNames(p, true); sub != "relay-2" {
		t.Errorf("another copy's: %q", sub)
	}
	in, _, err := m.draft(p, InstallRequest{Subdomain: "desk"}, true, false)
	if err != nil || in.Subdomain != "desk" {
		t.Fatalf("chosen: %+v %v", in, err)
	}
	in, _, err = m.draft(p, InstallRequest{Subdomain: "relay"}, true, false)
	if err != nil || in.Subdomain != "" {
		t.Errorf("its own needs no saying: %+v %v", in, err)
	}
	none, _ := pkgspec.Parse([]byte("schema: roostack/v1alpha1\nname: plain\ntitle: Plain\nversion: \"1\"\ncontainers:\n  app: { image: x }\n"))
	if _, _, err := m.draft(none, InstallRequest{Subdomain: "x"}, true, false); err == nil {
		t.Error("an address for a package with none")
	}
}
