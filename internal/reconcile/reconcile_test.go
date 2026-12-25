package reconcile

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"roostack.cloud/roostack/internal/config"
	"roostack.cloud/roostack/internal/dns"
	"roostack.cloud/roostack/internal/generate"
	"roostack.cloud/roostack/internal/instance"
	"roostack.cloud/roostack/internal/pkgspec"
	"roostack.cloud/roostack/internal/pkgtest"
	"roostack.cloud/roostack/internal/podman"
	"roostack.cloud/roostack/internal/systemd"
)

type fakeSystemd struct{ calls []string }

func (f *fakeSystemd) record(verb string, units []string) error {
	if len(units) > 0 || verb == "daemon-reload" {
		f.calls = append(f.calls, strings.TrimSpace(verb+" "+strings.Join(units, " ")))
	}
	return nil
}
func (f *fakeSystemd) DaemonReload(context.Context) error { return f.record("daemon-reload", nil) }
func (f *fakeSystemd) Start(_ context.Context, u ...string) error {
	return f.record("start", u)
}
func (f *fakeSystemd) StartNoBlock(_ context.Context, u ...string) error {
	return f.record("start --no-block", u)
}
func (f *fakeSystemd) Restart(_ context.Context, u ...string) error {
	return f.record("restart", u)
}
func (f *fakeSystemd) Stop(_ context.Context, u ...string) error { return f.record("stop", u) }
func (f *fakeSystemd) ReloadOrRestart(_ context.Context, u ...string) error {
	return f.record("reload-or-restart", u)
}
func (f *fakeSystemd) SetProperty(_ context.Context, unit string, props ...string) error {
	return f.record("set-property", append([]string{unit}, props...))
}

type fakeSecrets struct{ values map[string][]byte }

func (f *fakeSecrets) List(context.Context) (map[string]bool, error) {
	names := map[string]bool{}
	for k := range f.values {
		names[k] = true
	}
	return names, nil
}
func (f *fakeSecrets) Create(_ context.Context, name string, v []byte) error {
	f.values[name] = v
	return nil
}
func (f *fakeSecrets) Read(_ context.Context, name string) ([]byte, error) {
	v, ok := f.values[name]
	if !ok {
		return nil, fmt.Errorf("no secret %s", name)
	}
	return v, nil
}

// fakeNetworks records removed networks, as calls on the fake systemd's
// list so their order shows.
type fakeNetworks struct{ sd *fakeSystemd }

func (f *fakeNetworks) Remove(_ context.Context, name string) error {
	f.sd.calls = append(f.sd.calls, "network rm "+name)
	return nil
}

type env struct {
	lab     config.Lab
	r       *Reconciler
	systemd *fakeSystemd
	secrets *fakeSecrets
	pulled  []string // images downloaded
	events  []string // progress, as "<stage> <unit>[ done]"
}

func newEnv(t *testing.T) *env {
	t.Helper()
	root := t.TempDir()
	lab := config.Default()
	lab.Domain = "lab.example.com"
	lab.DNS.Provider = "cloudflare"
	lab.Paths = config.Paths{
		StateDir:    filepath.Join(root, "state"),
		HomeDir:     filepath.Join(root, "home"),
		ServicesDir: filepath.Join(root, "services"),
		MediaDir:    filepath.Join(root, "media"),
	}
	e := &env{lab: lab, systemd: &fakeSystemd{}, secrets: &fakeSecrets{values: map[string][]byte{}}}
	e.r = &Reconciler{
		Paths: lab.Paths, Systemd: e.systemd, Secrets: e.secrets, Networks: &fakeNetworks{e.systemd},
		UserSecret: func(name string) ([]byte, bool) {
			return []byte("dns-token"), name == dns.SecretName("api_token")
		},
		Pull: func(_ context.Context, image string, w io.Writer) error {
			e.pulled = append(e.pulled, image)
			fmt.Fprintln(w, "Copying blob sha256:0123")
			return nil
		},
		Progress: func(ev Event) {
			s := strings.TrimSpace(ev.Stage + " " + ev.Unit)
			if ev.Done {
				s += " done"
			}
			e.events = append(e.events, s)
		},
	}
	return e
}

func (e *env) desired(t *testing.T, services ...string) Desired {
	t.Helper()
	sys, err := generate.System(e.lab, false)
	if err != nil {
		t.Fatal(err)
	}
	d := Desired{System: sys}
	for _, name := range services {
		p, err := pkgspec.Load(pkgtest.File(name))
		if err != nil {
			t.Fatal(err)
		}
		out, err := generate.Service(e.lab, p, &instance.Instance{Package: name, Version: p.Version, Updates: "notify",
			Routes: map[string]instance.RouteOverride{"web": {Port: 20001}}})
		if err != nil {
			t.Fatal(err)
		}
		d.Services = append(d.Services, out)
	}
	return d
}

func (e *env) apply(t *testing.T, d Desired) *Plan {
	t.Helper()
	ctx := context.Background()
	plan, err := e.r.Plan(ctx, d)
	if err != nil {
		t.Fatal(err)
	}
	if err := e.r.Apply(ctx, plan); err != nil {
		t.Fatal(err)
	}
	return plan
}

// An image with no build for this server's processor fails the apply with
// the Owner's sentence, not "downloading …" around Podman's (ARM64-PLAN.md 1.3).
func TestPullNoImageForArch(t *testing.T) {
	e := newEnv(t)
	e.apply(t, e.desired(t))
	e.r.Pull = func(_ context.Context, image string, _ io.Writer) error {
		return &podman.NoImageForArch{Image: image, Arch: "arm64"}
	}
	var failed error
	e.r.Progress = func(ev Event) {
		if ev.Err != nil {
			failed = ev.Err
		}
	}
	ctx := context.Background()
	plan, err := e.r.Plan(ctx, e.desired(t, "vaultwarden"))
	if err != nil {
		t.Fatal(err)
	}
	err = e.r.Apply(ctx, plan)
	if err == nil || !strings.HasPrefix(err.Error(), "This service has no version for this server's kind of processor (arm64)") {
		t.Errorf("apply: %v", err)
	}
	if failed == nil || !errors.Is(err, failed) {
		t.Errorf("install step's error %v, want the apply's", failed)
	}
}

// An apply that fails after writing its files (here a download) still
// reloads Caddy with them, so a change to web addresses, such as pausing
// public access, doesn't wait for the next apply that works (SPEC.md
// §6.16); AfterWrite runs once the files are written, before anything
// starts.
func TestFailedApplyReloadsCaddy(t *testing.T) {
	e := newEnv(t)
	e.apply(t, e.desired(t))
	e.systemd.calls = nil
	e.r.Pull = func(context.Context, string, io.Writer) error { return errors.New("no network") }
	var order []string
	e.r.AfterWrite = func(context.Context) error {
		_, err := os.Stat(filepath.Join(e.lab.Paths.CaddySitesDir(), "vaultwarden.caddy"))
		order = append(order, fmt.Sprintf("after write (site written: %v, calls %d)", err == nil, len(e.systemd.calls)))
		return nil
	}
	ctx := context.Background()
	plan, err := e.r.Plan(ctx, e.desired(t, "vaultwarden"))
	if err != nil || !plan.ReloadCaddy {
		t.Fatalf("plan: %v, reload %v", err, plan.ReloadCaddy)
	}
	if err := e.r.Apply(ctx, plan); err == nil || !strings.Contains(err.Error(), "no network") {
		t.Fatalf("apply: %v", err)
	}
	if got := e.systemd.calls; len(got) == 0 || got[len(got)-1] != "reload-or-restart "+generate.CaddyUnit+".service" {
		t.Errorf("Caddy wasn't reloaded after the failure: %v", got)
	}
	if len(order) != 1 || !strings.HasPrefix(order[0], "after write (site written: true, calls 0)") {
		t.Errorf("AfterWrite: %v (calls %v)", order, e.systemd.calls)
	}
}

// Caddy checks a new configuration, staged as the plan leaves its files,
// before any file is replaced: one it refuses changes nothing and the
// apply says why; when Caddy can't be asked (not running), the apply goes
// on without the check.
func TestCaddyChecksFirst(t *testing.T) {
	e := newEnv(t)
	e.apply(t, e.desired(t))
	ctx := context.Background()
	var staged []string
	var answer error
	e.r.CheckCaddy = func(_ context.Context, rel string) error {
		stage := filepath.Join(e.lab.Paths.CaddyDir(), filepath.Dir(rel))
		filepath.WalkDir(stage, func(path string, d fs.DirEntry, err error) error {
			if err == nil && !d.IsDir() {
				r, _ := filepath.Rel(stage, path)
				staged = append(staged, r)
			}
			return nil
		})
		return answer
	}
	site := filepath.Join(e.lab.Paths.CaddySitesDir(), "vaultwarden.caddy")

	answer = &CaddyRefused{Reason: "unrecognized directive: nonsense"}
	plan, err := e.r.Plan(ctx, e.desired(t, "vaultwarden"))
	if err != nil || !plan.ReloadCaddy {
		t.Fatalf("plan: %v", err)
	}
	e.systemd.calls = nil
	err = e.r.Apply(ctx, plan)
	if err == nil || err.Error() != "Caddy refused the new configuration for web addresses, so Roostack kept the one it has: unrecognized directive: nonsense" {
		t.Fatalf("refused: %v", err)
	}
	if !slices.Contains(staged, "Caddyfile") || !slices.Contains(staged, filepath.Join("sites", "vaultwarden.caddy")) {
		t.Errorf("staged: %v", staged)
	}
	if _, err := os.Stat(site); err == nil || len(e.systemd.calls) != 0 {
		t.Errorf("changed after a refusal: site %v, calls %v", err, e.systemd.calls)
	}
	if left, _ := filepath.Glob(filepath.Join(e.lab.Paths.CaddyDir(), ".check-*")); len(left) != 0 {
		t.Errorf("the staged files were left: %v", left)
	}
	if _, err := e.r.ApplyCaddy(ctx, plan); err == nil {
		t.Error("ApplyCaddy without the check")
	}

	answer = errors.New("podman exec: exit status 125")
	if err := e.r.Apply(ctx, plan); err != nil {
		t.Fatalf("couldn't check: %v", err)
	}
	if _, err := os.Stat(site); err != nil {
		t.Error("not applied when Caddy couldn't be asked")
	}
}

// A new container whose download failed (or Roostack restarted halfway)
// has its Quadlet file already: listed as unfinished, the next apply
// starts it as a new one again, downloading first.
func TestUnfinishedStartsAgain(t *testing.T) {
	e := newEnv(t)
	e.apply(t, e.desired(t))
	e.r.Pull = func(context.Context, string, io.Writer) error { return errors.New("connection reset by peer") }
	ctx := context.Background()
	plan, err := e.r.Plan(ctx, e.desired(t, "vaultwarden"))
	if err != nil {
		t.Fatal(err)
	}
	if err := e.r.Apply(ctx, plan); err == nil || !strings.Contains(err.Error(), "connection reset") {
		t.Fatalf("apply: %v", err)
	}
	e.r.Pull = func(_ context.Context, image string, _ io.Writer) error {
		e.pulled = append(e.pulled, image)
		return nil
	}
	e.pulled, e.events = nil, nil
	if plan := e.apply(t, e.desired(t, "vaultwarden")); !plan.Empty() || len(e.pulled) != 0 {
		t.Errorf("without being told, it's only started: %v", e.pulled)
	}
	e.r.Unfinished = map[string]bool{"roostack-vaultwarden-app.service": true}
	plan = e.apply(t, e.desired(t, "vaultwarden"))
	if plan.Empty() || len(plan.Write) != 0 || plan.Pulls["roostack-vaultwarden-app.service"] == "" || len(e.pulled) != 1 ||
		!slices.Contains(e.events, "download roostack-vaultwarden-app.service done") {
		t.Errorf("unfinished: plan\n%s\npulled %v, events %v", plan, e.pulled, e.events)
	}
}

// A lab from before Caddy's image was published has a build file for it,
// which an upgrade removes, stopping its unit, while Caddy's container
// changes to the published image (SPEC.md §6.5).
func TestCaddyBuildFileRemoved(t *testing.T) {
	e := newEnv(t)
	e.apply(t, e.desired(t, "vaultwarden"))
	old := filepath.Join(e.lab.Paths.QuadletDir(), "roostack-caddy.build")
	if err := os.WriteFile(old, []byte("[Build]\nImageTag=localhost/roostack-caddy:latest\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	e.systemd.calls = nil
	plan := e.apply(t, e.desired(t, "vaultwarden"))
	if !slices.Contains(plan.StopUnits, "roostack-caddy-build.service") {
		t.Errorf("the build's unit isn't stopped:\n%s", plan)
	}
	if _, err := os.Stat(old); !os.IsNotExist(err) {
		t.Errorf("the build file is still there: %v", err)
	}
}

func TestInstallUpdateRemove(t *testing.T) {
	e := newEnv(t)

	// First apply: everything is created and started.
	plan := e.apply(t, e.desired(t, "vaultwarden"))
	if !plan.DaemonReload || !plan.ReloadCaddy || len(plan.RestartUnits) != 0 {
		t.Errorf("first apply plan unexpected:\n%s", plan)
	}
	// New containers say what their first start involves, and start one by
	// one after the rest.
	if n := plan.StartNotes["roostack-vaultwarden-app.service"]; !strings.HasPrefix(n, "downloading docker.io/vaultwarden/server:") ||
		strings.Contains(n, "sha256") {
		t.Errorf("vaultwarden's note = %q", n)
	}
	if n := plan.StartNotes["roostack-caddy.service"]; n != "once its image has downloaded" {
		t.Errorf("caddy's note = %q", n)
	}
	// Caddy's image download starts in the background as soon as its file
	// is written; new services download and start one at a time; a new
	// Caddy starts last, since its first start waits for that download.
	if want := []string{"daemon-reload",
		"set-property roostack-core.slice MemoryLow=96M CPUWeight=200 MemoryHigh=infinity",
		"set-property roostack-services.slice CPUWeight=100 MemoryHigh=infinity",
		"set-property roostack.slice MemoryLow=96M MemoryHigh=infinity",
		"start --no-block roostack-caddy-image.service",
		"start roostack-vaultwarden-app.service", "reload-or-restart roostack-caddy.service"}; !slices.Equal(e.systemd.calls, want) {
		t.Errorf("calls %v, want %v", e.systemd.calls, want)
	}
	if want := []string{"docker.io/vaultwarden/server"}; len(e.pulled) != 1 || !strings.HasPrefix(e.pulled[0], want[0]) {
		t.Errorf("pulled %v", e.pulled)
	}
	if want := []string{"download roostack-vaultwarden-app.service", "download roostack-vaultwarden-app.service done",
		"start roostack-vaultwarden-app.service", "start roostack-vaultwarden-app.service done", "proxy", "proxy done"}; !slices.Equal(e.events, want) {
		t.Errorf("events %v", e.events)
	}
	if got := string(e.secrets.values[dns.SecretName("api_token")]); got != "dns-token" {
		t.Errorf("DNS secret = %q, want the user-provided value", got)
	}
	if v := e.secrets.values["roostack-vaultwarden-admin_token"]; len(v) < 32 {
		t.Errorf("generated secret too short: %q", v)
	}
	if _, err := os.Stat(filepath.Join(e.lab.Paths.QuadletDir(), "roostack-vaultwarden-app.container")); err != nil {
		t.Error(err)
	}
	if _, err := os.Stat(filepath.Join(e.lab.Paths.ServicesDir, "vaultwarden", "data")); err != nil {
		t.Error(err)
	}

	// Second apply with the same state: nothing to do.
	e.systemd.calls = nil
	plan = e.apply(t, e.desired(t, "vaultwarden"))
	if !plan.Empty() {
		t.Errorf("second apply should be empty, got:\n%s", plan)
	}
	if slices.Contains(e.systemd.calls, "daemon-reload") || slices.Contains(e.systemd.calls, "start --no-block roostack-caddy-image.service") {
		t.Errorf("unexpected daemon-reload or download on a no-op apply: %v", e.systemd.calls)
	}

	// Changing a setting restarts only the affected unit.
	d := e.desired(t)
	p, _ := pkgspec.Load(pkgtest.File("vaultwarden"))
	out, err := generate.Service(e.lab, p, &instance.Instance{
		Package: "vaultwarden", Version: p.Version, Updates: "notify",
		Settings: map[string]any{"signups_allowed": true},
		Routes:   map[string]instance.RouteOverride{"web": {Port: 20001}},
	})
	if err != nil {
		t.Fatal(err)
	}
	d.Services = []*generate.Output{out}
	plan = e.apply(t, d)
	if want := []string{"roostack-vaultwarden-app.service"}; !reflect.DeepEqual(plan.RestartUnits, want) {
		t.Errorf("restart = %v, want %v", plan.RestartUnits, want)
	}

	// Removing the service stops its units and removes its files, but keeps data.
	e.systemd.calls = nil
	plan = e.apply(t, e.desired(t))
	wantStop := []string{"roostack-vaultwarden-app.service", "roostack-vaultwarden-network.service"}
	if !reflect.DeepEqual(plan.StopUnits, wantStop) {
		t.Errorf("stop = %v, want %v", plan.StopUnits, wantStop)
	}
	if e.systemd.calls[0] != "stop "+strings.Join(wantStop, " ") {
		t.Errorf("units must be stopped before files are removed; calls: %v", e.systemd.calls)
	}
	// Its network goes too, once its containers have stopped (ASSUMPTIONS C9).
	if want := []string{"roostack-vaultwarden"}; !slices.Equal(plan.RemoveNetworks, want) {
		t.Errorf("remove networks = %v, want %v", plan.RemoveNetworks, want)
	}
	if i := slices.Index(e.systemd.calls, "network rm roostack-vaultwarden"); i < 1 {
		t.Errorf("the network must be removed after its units stop; calls: %v", e.systemd.calls)
	}
	if _, err := os.Stat(filepath.Join(e.lab.Paths.QuadletDir(), "roostack-vaultwarden-app.container")); !os.IsNotExist(err) {
		t.Error("quadlet file should be removed")
	}
	if _, err := os.Stat(filepath.Join(e.lab.Paths.CaddySitesDir(), "vaultwarden.caddy")); !os.IsNotExist(err) {
		t.Error("caddy site should be removed")
	}
	if _, err := os.Stat(filepath.Join(e.lab.Paths.ServicesDir, "vaultwarden", "data")); err != nil {
		t.Error("service data must never be deleted by reconcile")
	}
}

// A stopped service keeps its network (SPEC.md §6.4, "What stopping
// does"): only removing it takes the network away.
func TestStopKeepsNetwork(t *testing.T) {
	e := newEnv(t)
	d := e.desired(t, "vaultwarden")
	e.apply(t, d)
	p, err := pkgspec.Load(pkgtest.File("vaultwarden"))
	if err != nil {
		t.Fatal(err)
	}
	generate.Stop(d.Services[0], p, false)
	e.systemd.calls = nil
	plan := e.apply(t, d)
	if want := []string{"roostack-vaultwarden-app.service"}; !slices.Equal(plan.StopUnits, want) {
		t.Errorf("stop = %v, want %v", plan.StopUnits, want)
	}
	if len(plan.RemoveNetworks) > 0 || slices.ContainsFunc(e.systemd.calls, func(c string) bool { return strings.HasPrefix(c, "network rm") }) {
		t.Errorf("a stop removed the network: %v, calls %v", plan.RemoveNetworks, e.systemd.calls)
	}
}

// TestSystemFileRestarts: CrowdSec reads its files only when it starts, so
// a changed one (a new Hub commit) restarts it; a first start doesn't.
func TestSystemFileRestarts(t *testing.T) {
	e := newEnv(t)
	sys, err := generate.System(e.lab, true)
	if err != nil {
		t.Fatal(err)
	}
	if plan := e.apply(t, Desired{System: sys}); slices.Contains(plan.RestartUnits, "roostack-crowdsec.service") {
		t.Errorf("first start restarts CrowdSec:\n%s", plan)
	}
	local := filepath.Join(e.lab.Paths.CrowdSecDir(), "config.yaml.local")
	os.WriteFile(local, []byte("an older commit"), 0o644)
	plan := e.apply(t, Desired{System: sys})
	if !slices.Equal(plan.RestartUnits, []string{"roostack-crowdsec.service"}) {
		t.Errorf("a changed file doesn't restart CrowdSec:\n%s", plan)
	}
	if b, _ := os.ReadFile(local); !strings.Contains(string(b), generate.CrowdSecHub) {
		t.Errorf("not rewritten: %s", b)
	}
	if plan := e.apply(t, Desired{System: sys}); len(plan.RestartUnits) != 0 {
		t.Errorf("nothing changed:\n%s", plan)
	}
}

// A database URL secret is made from the database's password: one made
// in the same apply, or (made again, say after it was lost) the one
// Podman already has (SPEC.md §8.1).
func TestDatabaseURLSecret(t *testing.T) {
	e := newEnv(t)
	p, err := pkgspec.Parse([]byte(`
schema: roostack/v1alpha1
name: app
title: App
version: "1"
databases:
  main: { type: postgres }
containers:
  web:
    image: example/app:1
    secrets: { DATABASE_URL: databases.main.url }
`))
	if err != nil {
		t.Fatal(err)
	}
	out, err := generate.Service(e.lab, p, &instance.Instance{Package: "app", Version: "1", Updates: "notify"})
	if err != nil {
		t.Fatal(err)
	}
	sys, err := generate.System(e.lab, false)
	if err != nil {
		t.Fatal(err)
	}
	d := Desired{System: sys, Services: []*generate.Output{out}}
	plan := e.apply(t, d)
	if s := plan.String(); !strings.Contains(s, "roostack-app-db-main-url (made from roostack-app-db-main-password)") {
		t.Errorf("plan:\n%s", s)
	}
	pw := string(e.secrets.values["roostack-app-db-main-password"])
	want := "postgresql://app:" + pw + "@roostack-app-db-main:5432/app"
	if pw == "" || string(e.secrets.values["roostack-app-db-main-url"]) != want {
		t.Fatalf("URL = %q, want %q", e.secrets.values["roostack-app-db-main-url"], want)
	}
	delete(e.secrets.values, "roostack-app-db-main-url")
	e.apply(t, d)
	if got := string(e.secrets.values["roostack-app-db-main-url"]); got != want {
		t.Errorf("made again from the existing password: %q", got)
	}
}

// Single sign-on's secret env is made from the client secret put into
// its template, made in the same apply or already in Podman (SPEC.md
// §5.2, "Secrets inside JSON").
func TestSecretFromTemplate(t *testing.T) {
	e := newEnv(t)
	p, err := pkgspec.Parse([]byte(`
schema: roostack/v1alpha1
name: docs
title: Docs
version: "1"
containers:
  web: { image: example/docs:1 }
routes:
  web: { container: web, port: 8000, subdomain: docs }
sso:
  oidc: { route: web, redirect_paths: [/cb] }
  secret_env:
    web: { PROVIDERS: '{"secret": {{ json .SSO.ClientSecret }}}' }
`))
	if err != nil {
		t.Fatal(err)
	}
	e.lab.Domain = "lab.example.com"
	in := &instance.Instance{Package: "docs", Version: "1", Updates: "notify", SSO: true,
		Routes: map[string]instance.RouteOverride{"web": {Port: 20050}}}
	out, err := generate.Service(e.lab, p, in)
	if err != nil {
		t.Fatal(err)
	}
	sys, err := generate.System(e.lab, false)
	if err != nil {
		t.Fatal(err)
	}
	d := Desired{System: sys, Services: []*generate.Output{out}}
	plan := e.apply(t, d)
	var name string
	for _, s := range out.Secrets {
		if s.Template != nil {
			name = s.Name
		}
	}
	if s := plan.String(); name == "" || !strings.Contains(s, name+" (made from "+generate.SSOSecretName("docs")+")") {
		t.Errorf("plan:\n%s", s)
	}
	secret := string(e.secrets.values[generate.SSOSecretName("docs")])
	want := `{"secret": "` + secret + `"}`
	if secret == "" || string(e.secrets.values[name]) != want {
		t.Fatalf("value = %q, want %q", e.secrets.values[name], want)
	}
	delete(e.secrets.values, name)
	e.apply(t, d)
	if got := string(e.secrets.values[name]); got != want {
		t.Errorf("made again from the existing secret: %q", got)
	}
}

func TestLeavesUnownedFilesAlone(t *testing.T) {
	e := newEnv(t)
	dir := e.lab.Paths.QuadletDir()
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	mine := filepath.Join(dir, "personal.container")
	if err := os.WriteFile(mine, []byte("[Container]\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	e.apply(t, e.desired(t))
	if _, err := os.Stat(mine); err != nil {
		t.Error("files not named roostack-* must not be touched")
	}
}

// Until the domain step gives Caddy its DNS credentials, Caddy waits and
// the rest of the lab is applied.
func TestMissingUserSecret(t *testing.T) {
	e := newEnv(t)
	userSecret := e.r.UserSecret
	e.r.UserSecret = nil
	ctx := context.Background()
	plan, err := e.r.Plan(ctx, e.desired(t))
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(plan.Waiting, []string{"roostack-caddy.container"}) || slices.Contains(plan.StartUnits, "roostack-caddy.service") ||
		plan.ReloadCaddy || !strings.Contains(plan.String(), "Waiting for a secret") {
		t.Errorf("Caddy should wait: %+v", plan)
	}
	for _, s := range plan.Secrets {
		if s.Name == dns.SecretName("api_token") {
			t.Error("the DNS secret can't be created without a value")
		}
	}
	if err := e.r.Apply(ctx, plan); err != nil {
		t.Fatalf("the rest of the lab should apply: %v", err)
	}
	if _, err := os.Stat(filepath.Join(e.r.Paths.QuadletDir(), "roostack-caddy.container")); err == nil {
		t.Error("Caddy's unit must not be written yet")
	}
	// Once the secret is given, Caddy follows.
	e.r.UserSecret = userSecret
	plan, err = e.r.Plan(ctx, e.desired(t))
	if err != nil {
		t.Fatal(err)
	}
	if len(plan.Waiting) != 0 || !slices.Contains(plan.StartUnits, "roostack-caddy.service") {
		t.Errorf("Caddy should start once its secret is given: %+v", plan)
	}
}

// flakySystemd fails to start units, as at boot before the network is up,
// then reports them as it's told (systemd restarting them).
type flakySystemd struct {
	fakeSystemd
	state string
}

func (f *flakySystemd) Start(_ context.Context, u ...string) error {
	f.record("start", u)
	return errors.New("Job for roostack-crowdsec.service failed")
}
func (f *flakySystemd) Status(_ context.Context, units ...string) ([]systemd.UnitStatus, error) {
	var out []systemd.UnitStatus
	for _, u := range units {
		out = append(out, systemd.UnitStatus{Unit: u, ActiveState: f.state})
	}
	return out, nil
}

// A failed start that systemd's restart recovers from isn't a failure; one
// that stays down is (docs/ASSUMPTIONS.md C11).
func TestStartSettles(t *testing.T) {
	for _, c := range []struct {
		state   string
		wantErr bool
	}{{"active", false}, {"failed", true}} {
		f := &flakySystemd{state: c.state}
		r := &Reconciler{Systemd: f, Settle: 100 * time.Millisecond}
		err := r.start(context.Background(), nil, "roostack-crowdsec.service")
		if (err != nil) != c.wantErr {
			t.Errorf("%s: err %v", c.state, err)
		}
	}
}

// Slices (generate/slices.go) are written to the roostack user's unit
// folder with a reload and no restart, changed the same way, and removed
// with their service; a slice of someone else's is left alone.
func TestSlices(t *testing.T) {
	e := newEnv(t)
	sys, err := generate.System(e.lab, false)
	if err != nil {
		t.Fatal(err)
	}
	dir := e.lab.Paths.UserUnitDir()
	os.MkdirAll(dir, 0o750)
	os.WriteFile(filepath.Join(dir, "mine.slice"), []byte("someone else's"), 0o644)
	svc := generate.ServiceSliceFile("forgejo", 0)
	plan := e.apply(t, Desired{System: sys, Services: []*generate.Output{{Service: "forgejo", Slice: &svc}}})
	if !plan.DaemonReload || len(plan.RestartUnits) != 0 {
		t.Errorf("first apply:\n%s", plan)
	}
	for _, name := range []string{generate.CoreSlice, generate.ServicesSlice, "roostack-services-forgejo.slice"} {
		if _, err := os.Stat(filepath.Join(dir, name)); err != nil {
			t.Errorf("%s: %v", name, err)
		}
	}
	svc = generate.ServiceSliceFile("forgejo", 600_000_000)
	plan = e.apply(t, Desired{System: sys, Services: []*generate.Output{{Service: "forgejo", Slice: &svc}}})
	if !plan.DaemonReload || len(plan.RestartUnits) != 0 || len(plan.Write) != 1 {
		t.Errorf("a new limit:\n%s", plan)
	}
	if !slices.Contains(e.systemd.calls, "set-property roostack-services-forgejo.slice MemoryHigh=600000000") {
		t.Errorf("the new limit isn't set on the running slice: %v", e.systemd.calls)
	}
	svc = generate.ServiceSliceFile("forgejo", 0)
	e.apply(t, Desired{System: sys, Services: []*generate.Output{{Service: "forgejo", Slice: &svc}}})
	if !slices.Contains(e.systemd.calls, "set-property roostack-services-forgejo.slice MemoryHigh=infinity") {
		t.Errorf("the limit taken away isn't taken off the running slice: %v", e.systemd.calls)
	}
	if plan := e.apply(t, Desired{System: sys}); len(plan.Remove) != 1 || !plan.DaemonReload {
		t.Errorf("the service gone:\n%s", plan)
	}
	if _, err := os.Stat(filepath.Join(dir, "roostack-services-forgejo.slice")); err == nil {
		t.Error("its slice is still there")
	}
	if _, err := os.Stat(filepath.Join(dir, "mine.slice")); err != nil {
		t.Errorf("someone else's slice: %v", err)
	}
}

// When the same apply changes Caddy's own unit (its secrets), the running
// Caddy isn't asked to check files written for the one that will start:
// it would refuse CrowdSec without the key it's about to get.
func TestCaddyCheckSkippedForNewUnit(t *testing.T) {
	e := newEnv(t)
	e.apply(t, e.desired(t))
	asked := false
	e.r.CheckCaddy = func(context.Context, string) error {
		asked = true
		return &CaddyRefused{Reason: "crowdsec API key must not be empty"}
	}
	p := &Plan{Write: []FileChange{
		{Path: filepath.Join(e.lab.Paths.QuadletDir(), generate.CaddyUnit+".container"), Content: "[Container]\n"},
		{Path: filepath.Join(e.lab.Paths.CaddyDir(), "Caddyfile"), Content: "{\n}\n"},
	}}
	var said []string
	if err := e.r.checkCaddy(context.Background(), p, func(f string, a ...any) { said = append(said, fmt.Sprintf(f, a...)) }); err != nil || asked {
		t.Errorf("checked anyway: %v, asked %v", err, asked)
	}
	if len(said) != 1 || !strings.Contains(said[0], "start again") {
		t.Errorf("the log: %q", said)
	}
}

// An existing service's forwarder (generate/existing.go) is written with
// the drop-in that opens it at boot; a changed one is stopped, socket and
// service, before it starts again; and it's removed with its service.
func TestForwarders(t *testing.T) {
	e := newEnv(t)
	sys, err := generate.System(e.lab, false)
	if err != nil {
		t.Fatal(err)
	}
	desired := func(addr string) Desired {
		out, err := generate.Service(e.lab, pkgspec.Existing(), &instance.Instance{Package: pkgspec.ExistingName, Name: "existing-nas",
			Version: pkgspec.Existing().Version, Updates: "notify", Existing: &instance.Existing{Scheme: "http", Address: addr, Port: 80},
			Routes: map[string]instance.RouteOverride{"web": {Subdomain: "nas", Port: 20001}}})
		if err != nil {
			t.Fatal(err)
		}
		return Desired{System: sys, Services: []*generate.Output{out}}
	}
	dir := e.lab.Paths.UserUnitDir()
	files := []string{"roostack-existing-nas-web.socket", "roostack-existing-nas-web.service", "sockets.target.d/roostack-existing-nas-web.conf"}
	const stop = "stop roostack-existing-nas-web.socket roostack-existing-nas-web.service"

	e.apply(t, desired("192.168.1.20"))
	for _, f := range files {
		if _, err := os.Stat(filepath.Join(dir, f)); err != nil {
			t.Error(err)
		}
	}
	if slices.Contains(e.systemd.calls, stop) {
		t.Errorf("a new forwarder was stopped: %v", e.systemd.calls)
	}
	if plan := e.apply(t, desired("192.168.1.20")); !plan.Empty() || plan.DaemonReload {
		t.Errorf("nothing changed, but:\n%s", plan)
	}

	e.systemd.calls = nil
	e.apply(t, desired("192.168.1.21"))
	stopped := slices.Index(e.systemd.calls, stop)
	started := slices.IndexFunc(e.systemd.calls, func(c string) bool {
		return strings.HasPrefix(c, "start ") && strings.Contains(c, "roostack-existing-nas-web.socket")
	})
	if stopped < 0 || started < stopped {
		t.Errorf("a changed forwarder isn't stopped and then started: %v", e.systemd.calls)
	}

	e.systemd.calls = nil
	e.apply(t, Desired{System: sys})
	if !slices.Contains(e.systemd.calls, stop) {
		t.Errorf("a removed forwarder isn't stopped: %v", e.systemd.calls)
	}
	for _, f := range files {
		if _, err := os.Stat(filepath.Join(dir, f)); err == nil {
			t.Errorf("%s is still there", f)
		}
	}
}

// Home Assistant's supervisor (generate/machine.go) starts at boot, is
// stopped before it starts again with other choices, and is removed with
// its service.
func TestMachineUnits(t *testing.T) {
	e := newEnv(t)
	sys, err := generate.System(e.lab, false)
	if err != nil {
		t.Fatal(err)
	}
	desired := func(mb int) Desired {
		out, err := generate.Service(e.lab, pkgspec.HomeAssistant(), &instance.Instance{Package: pkgspec.HomeAssistantName,
			Version: pkgspec.HomeAssistant().Version, Updates: "notify", Machine: &instance.Machine{MemoryMB: mb},
			Routes: map[string]instance.RouteOverride{"web": {Subdomain: "home", Port: 20001}}})
		if err != nil {
			t.Fatal(err)
		}
		return Desired{System: sys, Services: []*generate.Output{out}}
	}
	const unit = "roostack-home-assistant-machine.service"
	files := []string{unit, "default.target.d/roostack-home-assistant-machine.conf", "roostack-home-assistant-web.socket"}
	index := func(verb string) int {
		return slices.IndexFunc(e.systemd.calls, func(c string) bool { return strings.HasPrefix(c, verb+" ") && strings.Contains(c, unit) })
	}
	e.apply(t, desired(4096))
	for _, f := range files {
		if _, err := os.Stat(filepath.Join(e.lab.Paths.UserUnitDir(), f)); err != nil {
			t.Error(err)
		}
	}
	if index("start") < 0 || index("stop") >= 0 {
		t.Errorf("a new one: %v", e.systemd.calls)
	}
	if plan := e.apply(t, desired(4096)); !plan.Empty() || plan.DaemonReload {
		t.Errorf("nothing changed, but:\n%s", plan)
	}
	e.systemd.calls = nil
	e.apply(t, desired(6144))
	if stop := index("stop"); stop < 0 || index("start") < stop {
		t.Errorf("a changed one isn't stopped and then started: %v", e.systemd.calls)
	}
	e.systemd.calls = nil
	e.apply(t, Desired{System: sys})
	if index("stop") < 0 {
		t.Errorf("a removed one isn't stopped: %v", e.systemd.calls)
	}
	for _, f := range files {
		if _, err := os.Stat(filepath.Join(e.lab.Paths.UserUnitDir(), f)); err == nil {
			t.Errorf("%s is still there", f)
		}
	}
}

// downSystemd has units that never start, whatever happens to the others.
type downSystemd struct {
	fakeSystemd
	down map[string]bool
}

func (f *downSystemd) job(verb string, units []string) error {
	f.record(verb, units)
	for _, u := range units {
		if f.down[u] {
			return fmt.Errorf("systemctl --user %s %s: Job for %s failed", verb, strings.Join(units, " "), u)
		}
	}
	return nil
}
func (f *downSystemd) Start(_ context.Context, u ...string) error   { return f.job("start", u) }
func (f *downSystemd) Restart(_ context.Context, u ...string) error { return f.job("restart", u) }
func (f *downSystemd) Status(_ context.Context, units ...string) ([]systemd.UnitStatus, error) {
	var out []systemd.UnitStatus
	for _, u := range units {
		st := systemd.UnitStatus{Unit: u, ActiveState: "active", SubState: "running"}
		if f.down[u] {
			st = systemd.UnitStatus{Unit: u, ActiveState: "failed", SubState: "failed", Result: "exit-code"}
		}
		out = append(out, st)
	}
	return out, nil
}

// A service that doesn't start, whether it was there already, restarts for
// a change, or is new, holds back only its own new containers: the rest
// starts, Caddy reloads, and the error says which service it was.
func TestOneServiceDown(t *testing.T) {
	const app = "roostack-vaultwarden-app.service"
	ctx := context.Background()
	for _, c := range []struct {
		name string
		// change is made to its Quadlet once it runs.
		change string
	}{
		{name: "running before"},
		{name: "changed", change: "# changed\n"},
	} {
		t.Run(c.name, func(t *testing.T) {
			e := newEnv(t)
			e.apply(t, e.desired(t, "vaultwarden"))
			sd := &downSystemd{down: map[string]bool{app: true}}
			e.r.Systemd, e.r.Settle = sd, 10*time.Millisecond
			d := e.desired(t, "vaultwarden", "immich")
			for i, f := range d.Services[0].Quadlets {
				if UnitFor(f.Name) == app {
					d.Services[0].Quadlets[i].Content += c.change
				}
			}
			plan, err := e.r.Plan(ctx, d)
			if err != nil {
				t.Fatal(err)
			}
			err = e.r.Apply(ctx, plan)
			var down NotStarted
			if !errors.As(err, &down) || len(down) != 1 || down[0].Unit != app || down[0].Service != "vaultwarden" {
				t.Fatalf("apply: %#v", err)
			}
			for _, u := range d.Services[1].Units {
				if !slices.Contains(sd.calls, "start "+u) {
					t.Errorf("%s wasn't started: %q", u, sd.calls)
				}
			}
			if last := sd.calls[len(sd.calls)-1]; last != "reload-or-restart "+generate.CaddyUnit+".service" {
				t.Errorf("Caddy wasn't reloaded last: %q", sd.calls)
			}
		})
	}
}

// A new service whose first container doesn't download isn't started any
// further, and the next service is.
func TestFailedDownloadHoldsItsServiceOnly(t *testing.T) {
	e := newEnv(t)
	e.apply(t, e.desired(t))
	d := e.desired(t, "immich", "vaultwarden")
	first := ""
	e.r.Pull = func(_ context.Context, image string, _ io.Writer) error {
		if first == "" {
			first = image
			return errors.New("no route to host")
		}
		return nil
	}
	ctx := context.Background()
	plan, err := e.r.Plan(ctx, d)
	if err != nil {
		t.Fatal(err)
	}
	e.systemd.calls = nil
	err = e.r.Apply(ctx, plan)
	var down NotStarted
	if !errors.As(err, &down) || len(down) != 1 || down[0].Service != "immich" || !strings.Contains(err.Error(), "no route to host") {
		t.Fatalf("apply: %#v", err)
	}
	for _, u := range d.Services[0].Units {
		if slices.Contains(e.systemd.calls, "start "+u) {
			t.Errorf("%s was started without the rest of Immich", u)
		}
	}
	if !slices.Contains(e.systemd.calls, "start roostack-vaultwarden-app.service") {
		t.Errorf("Vaultwarden wasn't started: %q", e.systemd.calls)
	}
}

// A changed image is downloaded before its unit restarts. If the download
// fails, the unit keeps its old file and isn't restarted, and it's the
// unit's service that failed.
func TestPullBeforeRestart(t *testing.T) {
	e := newEnv(t)
	e.apply(t, e.desired(t, "vaultwarden"))
	ctx := context.Background()
	const unit = "roostack-vaultwarden-app.service"
	const image = "docker.io/vaultwarden/server:9.9.9"
	d := e.desired(t, "vaultwarden")
	name := strings.TrimSuffix(unit, ".service") + ".container"
	var was string
	for i, f := range d.Services[0].Quadlets {
		if f.Name == name {
			was = quadletImage(f.Content)
			d.Services[0].Quadlets[i].Content = strings.Replace(f.Content, "Image="+was, "Image="+image, 1)
		}
	}
	if was == "" {
		t.Fatalf("no %s to change", name)
	}
	file := func() string {
		have, err := readOwned(e.lab.Paths.QuadletDir(), isOwnedQuadlet)
		if err != nil {
			t.Fatal(err)
		}
		return quadletImage(have[name])
	}
	restarted := func() bool {
		return slices.ContainsFunc(e.systemd.calls, func(c string) bool {
			return strings.HasPrefix(c, "restart ") && strings.Contains(c, unit)
		})
	}

	pull := e.r.Pull
	e.r.Pull = func(context.Context, string, io.Writer) error { return errors.New("no network") }
	e.systemd.calls = nil
	plan, err := e.r.Plan(ctx, d)
	if err != nil {
		t.Fatal(err)
	}
	err = e.r.Apply(ctx, plan)
	var down NotStarted
	if !errors.As(err, &down) || len(down) != 1 || down[0].Service != "vaultwarden" || !strings.Contains(err.Error(), "no network") {
		t.Fatalf("apply: %#v", err)
	}
	if restarted() || file() != was {
		t.Errorf("after a failed download: restarted %v, image %s", restarted(), file())
	}
	// It's still started as it was, in case it wasn't running.
	if !slices.ContainsFunc(e.systemd.calls, func(c string) bool { return strings.HasPrefix(c, "start ") && strings.Contains(c, unit) }) {
		t.Errorf("not started on its old image: %q", e.systemd.calls)
	}

	e.r.Pull = pull
	e.systemd.calls, e.pulled = nil, nil
	e.apply(t, d)
	if !slices.Equal(e.pulled, []string{image}) || !restarted() || file() != image {
		t.Errorf("pulled %v, restarted %v, image %s", e.pulled, restarted(), file())
	}
}
