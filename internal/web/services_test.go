package web

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"

	"roostack.cloud/roostack/internal/activity"
	"roostack.cloud/roostack/internal/agent"
	"roostack.cloud/roostack/internal/auth"
	"roostack.cloud/roostack/internal/backup"
	"roostack.cloud/roostack/internal/config"
	"roostack.cloud/roostack/internal/destination"
	"roostack.cloud/roostack/internal/dnsrecords"
	"roostack.cloud/roostack/internal/generate"
	"roostack.cloud/roostack/internal/kept"
	"roostack.cloud/roostack/internal/manager"
	"roostack.cloud/roostack/internal/node"
	"roostack.cloud/roostack/internal/osupdate"
	"roostack.cloud/roostack/internal/setup"
	"roostack.cloud/roostack/internal/store"
	"roostack.cloud/roostack/internal/usererr"
	"roostack.cloud/roostack/units"
)

func TestInstallFlow(t *testing.T) {
	h, fm := loggedIn(t, auth.RoleAdmin)
	h.confirmed(t) // asked again, and right (confirmIt): see TestStepUpActions

	_, body := h.get("/services")
	if !strings.Contains(body, `href="/catalog"`) || !strings.Contains(body, `href="/services/vaultwarden"`) {
		t.Error("admins should see Add, and links to each service")
	}
	_, body = h.get("/services/vaultwarden")
	if !strings.Contains(body, "/services/vaultwarden/remove") || !strings.Contains(body, "passwords.lab.example.com") {
		t.Error("the service page should show its address and a Remove link")
	}
	if code, _ := h.get("/services/nope"); code != http.StatusNotFound {
		t.Errorf("unknown service page: %d", code)
	}
	if _, body := h.get("/catalog"); !strings.Contains(body, `href="/install/immich">Install`) ||
		!strings.Contains(body, `href="/install/vaultwarden">Add another…`) {
		t.Error("catalog should offer Immich, and another Vaultwarden")
	}
	// Another copy needs a name and title of its own, and its own address.
	_, body = h.get("/install/vaultwarden")
	for _, want := range []string{"Add another Vaultwarden", `name="name_suffix" value="2"`, `name="title" value="Vaultwarden (2)"`,
		`value="vault-2"`, `<span>vaultwarden-</span>`} {
		if !strings.Contains(body, want) {
			t.Errorf("another copy's form is missing %q", want)
		}
	}

	_, body = h.get("/install/immich")
	for _, want := range []string{`value="photos"`, `name="title" value="Immich"`, `name="name_suffix" value=""`, `.lab.example.com`, `name="setting.machine_learning" checked`,
		`name="setting.hardware_acceleration" checked`} { // auto + GPU
		if !strings.Contains(body, want) {
			t.Errorf("install form missing %s", want)
		}
	}

	// Installing goes to the new service's page, which shows the install
	// step by step (the maintainer, 2026-11-06).
	services := h.server.Services
	h.server.Services = func(ctx context.Context) ([]ServiceView, error) {
		out, err := services(ctx)
		if len(fm.installs) > 0 {
			out = append(out, ServiceView{Name: "immich", Title: "Immich", Status: "installing"})
		}
		return out, err
	}
	code, body := h.post("/install/immich", url.Values{"subdomain": {"pics"}, "setting.machine_learning": {"on"}}, h.srv.URL)
	if code != http.StatusOK || len(fm.installs) != 1 {
		t.Fatalf("install: status %d, calls %d", code, len(fm.installs))
	}
	if !strings.Contains(body, "<title>Immich · Roostack</title>") {
		t.Error("installing should go to the service's page")
	}
	req := fm.installs[0]
	if req.Subdomain != "pics" || req.Settings["machine_learning"] != "on" {
		t.Errorf("request = %+v", req)
	}
	if _, ticked := req.Settings["hardware_acceleration"]; ticked {
		t.Error("unticked checkbox must not be sent as set")
	}

	// A form error re-renders the form with the user's values.
	fm.failWith = &usererr.Error{Msg: "That web address is already used"}
	code, body = h.post("/install/immich", url.Values{"subdomain": {"pics"}}, h.srv.URL)
	if code != http.StatusBadRequest || !strings.Contains(body, "already used") || !strings.Contains(body, `value="pics"`) {
		t.Errorf("form error: %d", code)
	}
	if strings.Contains(body, `name="setting.machine_learning" checked`) {
		t.Error("re-rendered form must keep the user's unticked box")
	}

	// Other failures are server errors, not shown in detail.
	fm.failWith = errors.New("disk on fire")
	if code, body := h.post("/install/immich", nil, h.srv.URL); code != http.StatusInternalServerError || strings.Contains(body, "disk on fire") {
		t.Errorf("server error: %d", code)
	}
	fm.failWith = nil

	if code, _ := h.get("/install/nope"); code != http.StatusNotFound {
		t.Errorf("unknown package: %d", code)
	}

	_, body = h.get("/services/vaultwarden/remove")
	if !strings.Contains(body, "Your data will be kept") || !strings.Contains(body, "/srv/roostack/services/vaultwarden") {
		t.Error("remove page should explain that data is kept, and where")
	}
	h.post("/services/vaultwarden/remove", nil, h.srv.URL)
	if len(fm.removed) != 1 || fm.removed[0] != "vaultwarden" {
		t.Errorf("removed = %v", fm.removed)
	}
}

func TestSecretFieldsAreNotEchoed(t *testing.T) {
	h, fm := loggedIn(t, auth.RoleAdmin)
	fm.failWith = &usererr.Error{Msg: "nope"}
	// Vaultwarden's only secret is generated, so it must not be on the form.
	if _, body := h.get("/install/vaultwarden"); strings.Contains(body, `name="setting.admin_token"`) {
		t.Error("generated secrets must not appear on the form")
	}
	_, body := h.post("/install/vaultwarden", url.Values{"subdomain": {"vault"}, "setting.admin_token": {"hunter2hunter2"}}, h.srv.URL)
	if strings.Contains(body, "hunter2hunter2") {
		t.Error("submitted secrets must never be echoed back")
	}
}

func TestMembersCannotManage(t *testing.T) {
	h, _ := loggedIn(t, auth.RoleMember)
	for _, path := range []string{"/", "/services", "/catalog", "/install/immich", "/services/vaultwarden", "/services/vaultwarden/remove", "/settings"} {
		h.toAccount(http.MethodGet, path)
	}
	h.toAccount(http.MethodPost, "/services/vaultwarden/remove")
}

func TestApplyBanner(t *testing.T) {
	h, fm := loggedIn(t, auth.RoleAdmin)
	fm.status = manager.ApplyStatus{Running: true}
	for _, path := range []string{"/partials/services", "/partials/home"} {
		if _, body := h.get(path); !strings.Contains(body, "Applying changes") {
			t.Errorf("%s: expected the applying banner", path)
		}
	}
	fm.status = manager.ApplyStatus{Finished: true, LastErr: errors.New("image pull failed")}
	if _, body := h.get("/partials/home"); !strings.Contains(body, "image pull failed") || !strings.Contains(body, "Needs attention") {
		t.Error("expected the last error on the home page's attention list")
	}
}

func TestNavigationByRole(t *testing.T) {
	for role, want := range map[string][]string{
		auth.RoleOwner: {`href="/services"`, `href="/backups"`, `href="/settings"`, `href="/account"`},
		auth.RoleAdmin: {`href="/services"`, `href="/backups"`, `href="/account"`},
	} {
		h, _ := loggedIn(t, role)
		_, body := h.get("/appearance")
		for _, w := range want {
			if !strings.Contains(body, w) {
				t.Errorf("%s: nav missing %s", role, w)
			}
		}
		if role != auth.RoleOwner && strings.Contains(body, `href="/settings"`) {
			t.Errorf("%s must not see Settings", role)
		}
		if role == auth.RoleMember && strings.Contains(body, `href="/backups"`) {
			t.Error("members must not see Backups")
		}
	}
}

func TestHomeAllGood(t *testing.T) {
	h, _ := loggedIn(t, auth.RoleOwner) // owners have 2FA in this harness
	h.server.Node = nil
	_, body := h.get("/partials/home")
	if !strings.Contains(body, "Everything&#39;s working") && !strings.Contains(body, "Everything's working") {
		t.Error("with nothing to do, home should say everything's working")
	}
	if !strings.Contains(body, "Vaultwarden") {
		t.Error("home should show the services")
	}
}

func TestServicePorts(t *testing.T) {
	h, fm := loggedIn(t, auth.RoleAdmin)
	fm.ports = []manager.PortStatus{{Name: "ssh", Title: "Git over SSH", Description: "Clone with SSH keys",
		PortContext: generate.PortContext{HostPort: 2222, Protocol: "tcp", Exposure: "private"}}}

	_, body := h.get("/services/vaultwarden")
	if !strings.Contains(body, "Git over SSH") || !strings.Contains(body, `action="/services/vaultwarden/ports/ssh"`) ||
		!strings.Contains(body, `value="2222"`) {
		t.Fatal("service page should list the package's ports")
	}

	if code, body := h.post("/services/vaultwarden/ports/ssh", url.Values{"enabled": {"on"}, "host_port": {"ssh"}}, h.srv.URL); code != http.StatusBadRequest ||
		!strings.Contains(body, "Enter a port number") {
		t.Errorf("bad number: %d", code)
	}
	fm.portErr = &usererr.Error{Msg: "Port 8480 is already used by the Roostack admin UI."}
	if code, body := h.post("/services/vaultwarden/ports/ssh", url.Values{"enabled": {"on"}, "host_port": {"8480"}}, h.srv.URL); code != http.StatusBadRequest ||
		!strings.Contains(body, "already used by the Roostack admin UI") {
		t.Errorf("clash: %d", code)
	}
	fm.portErr = nil
	h.post("/services/vaultwarden/ports/ssh", url.Values{"enabled": {"on"}, "host_port": {"2200"}}, h.srv.URL)
	h.post("/services/vaultwarden/ports/ssh", url.Values{"host_port": {"2200"}}, h.srv.URL)
	if got := strings.Join(fm.setPort, "; "); got != "vaultwarden ssh true 2200; vaultwarden ssh false 2200" {
		t.Errorf("SetPort calls: %s", got)
	}
}

// TestServicePortExposure: who can connect to a port is the Owner's
// choice; once it's from anywhere, the page says how it's reached from
// outside (SPEC.md §8.1, "Public ports").
func TestServicePortExposure(t *testing.T) {
	h, fm := loggedIn(t, auth.RoleAdmin)
	fm.ports = []manager.PortStatus{{Name: "id", Title: "ID server",
		PortContext: generate.PortContext{Enabled: true, HostPort: 31116, Protocol: "udp", Exposure: "private"}}}
	if _, body := h.get("/services/vaultwarden"); strings.Contains(body, `name="exposure"`) {
		t.Error("an Admin is offered who can connect")
	}
	if code, _ := h.post("/services/vaultwarden/ports/id", url.Values{"enabled": {"on"}, "host_port": {"31116"}, "exposure": {"public"}}, h.srv.URL); code != http.StatusForbidden {
		t.Errorf("an Admin made a port public: %d", code)
	}

	h, fm = loggedIn(t, auth.RoleOwner)
	fm.portHost = "rustdesk.lab.example.com"
	fm.ports = []manager.PortStatus{{Name: "id", Title: "ID server",
		PortContext: generate.PortContext{Enabled: true, HostPort: 31116, Protocol: "udp", Exposure: "private"}}}
	if _, body := h.get("/services/vaultwarden"); !strings.Contains(body, `name="exposure" value="public"`) {
		t.Error("the Owner isn't offered who can connect")
	}
	h.post("/services/vaultwarden/ports/id", url.Values{"enabled": {"on"}, "host_port": {"31116"}, "exposure": {"public"}}, h.srv.URL)
	if got := strings.Join(fm.setPort, "; "); got != "vaultwarden id true 31116; vaultwarden id public true" {
		t.Errorf("calls: %s", got)
	}
	fm.ports[0].Exposure = "public"
	// On a bridge network, every connection reaches the app from Podman's
	// address, edge or not: the card says what that means (the security
	// review of 2026-11-19, L3).
	const podmans = "will see every connection as coming from the same private address on its server rather than the visitor's"
	if _, body := h.get("/services/vaultwarden"); !strings.Contains(body, "connect to <code>") || !strings.Contains(body, "UDP port 31116") ||
		!strings.Contains(body, podmans) {
		t.Error("a public port doesn't say how it's reached from outside, or whose address the app sees")
	}
	fm.ports[0].KeepsAddresses = true
	if _, body := h.get("/services/vaultwarden"); strings.Contains(body, podmans) || strings.Contains(body, "not the visitor's") {
		t.Error("a port whose container keeps addresses says the app won't see the visitor's")
	}
	// Through an edge, visitors keep their addresses (SPEC.md §10.5).
	fm.edge = "vps-sydney"
	if _, body := h.get("/services/vaultwarden"); !strings.Contains(body, "connections come in through vps-sydney") ||
		strings.Contains(body, "not the visitor's") {
		t.Error("a port that keeps addresses through an edge says the app won't see the visitor's")
	}
	fm.ports[0].KeepsAddresses = false
	if _, body := h.get("/services/vaultwarden"); !strings.Contains(body, podmans) || strings.Contains(body, "vps-sydney's address") {
		t.Error("through an edge, a bridge network's port doesn't say whose address the app sees")
	}
	// Roostack Cloud's relay won't carry it (SPEC.md §10.5, 2026-12-20).
	fm.edge, fm.relay = "", true
	if _, body := h.get("/services/vaultwarden"); !strings.Contains(body, "nobody outside your home can reach this connection") ||
		!strings.Contains(body, "port forwarding at home or a cloud server in the lab") || strings.Contains(body, "connect to <code>") {
		t.Error("a relayed lab's public port doesn't say the relay won't carry it, or offers an address")
	}
	fm.relay = false
	// A port whose app trusts local addresses says why it stays home, and
	// offers no choice.
	fm.ports[0].StaysHome, fm.ports[0].Exposure = true, "private"
	if _, body := h.get("/services/vaultwarden"); !strings.Contains(body, "This connection stays on your home network and the lab's VPN") ||
		strings.Contains(body, `value="public"`) {
		t.Error("a port that stays home offers the internet, or doesn't say why")
	}
}

func TestServiceSetupAndActions(t *testing.T) {
	h, fm := loggedIn(t, auth.RoleAdmin)
	h.server.Services = func(context.Context) ([]ServiceView, error) {
		return []ServiceView{{Name: "forgejo", Title: "Forgejo", Status: "running", URLs: []string{"https://git.lab.example.com"}}}, nil
	}

	// The install form enforces what the package asks for.
	_, body := h.get("/install/forgejo")
	if !strings.Contains(body, `name="setting.admin_password" value="" autocomplete="new-password"`) ||
		!strings.Contains(body, `minlength="8"`) || strings.Count(body, "required") < 4 {
		t.Error("install form: admin fields should be required, the password at least 8 characters")
	}

	fm.setup = map[string]manager.HookStatus{"forgejo": {Pending: true}}
	_, body = h.get("/services/forgejo")
	if !strings.Contains(body, `id="setup-status"`) || !strings.Contains(body, `hx-select="#setup-status"`) {
		t.Error("pending setup: want a polling notice that only swaps itself")
	}
	if _, home := h.get("/partials/home"); !strings.Contains(home, "Finishing setting up Forgejo") {
		t.Error("home: pending setup should be listed")
	}

	fm.setup["forgejo"] = manager.HookStatus{Failed: "Forgejo didn't finish setting up: username is invalid"}
	_, body = h.get("/services/forgejo")
	if !strings.Contains(body, "username is invalid") || !strings.Contains(body, `action="/services/forgejo/setup/retry"`) {
		t.Error("failed setup: want the reason and a retry button")
	}
	if _, home := h.get("/partials/home"); !strings.Contains(home, "Forgejo didn&#39;t finish setting up.") {
		t.Error("home: failed setup should need attention")
	}
	h.post("/services/forgejo/setup/retry", nil, h.srv.URL)
	if len(fm.retried) != 1 {
		t.Error("retry not called")
	}

	fm.setup = nil
	_, body = h.get("/services/forgejo")
	if !strings.Contains(body, `action="/services/forgejo/actions/reset-password"`) || !strings.Contains(body, `name="input.password"`) {
		t.Fatal("service page should offer the package's actions")
	}
	fm.actionOut = "Password changed for mum."
	code, body := h.post("/services/forgejo/actions/reset-password", url.Values{"input.username": {"mum"}, "input.password": {"a new password"}}, h.srv.URL)
	if code != http.StatusOK || !strings.Contains(body, "Password changed for mum.") || !strings.Contains(body, `<details class="action" id="action-reset-password" open>`) {
		t.Errorf("action result not shown: %d", code)
	}
	fm.actionErr = &manager.ActionError{Title: "Reset a password", Output: "user does not exist"}
	if code, body := h.post("/services/forgejo/actions/reset-password", url.Values{"input.username": {"dad"}, "input.password": {"a new password"}}, h.srv.URL); code != http.StatusBadRequest ||
		!strings.Contains(body, "Reset a password didn&#39;t work.") || !strings.Contains(body, "user does not exist") {
		t.Errorf("failed action: %d", code)
	}
	logs, _ := h.store.RecentAudit(context.Background(), 10)
	for _, l := range logs {
		if strings.Contains(l.Detail, "a new password") {
			t.Error("action inputs must not be written to the audit log")
		}
	}
}

// A service's scheduled tasks (SPEC.md §8.1): when each runs and how its
// last run went, Run now, and two failures in a row under "Needs
// attention" with Try again.
func TestServiceScheduledTasks(t *testing.T) {
	h, fm := loggedIn(t, auth.RoleAdmin)
	h.server.Services = func(context.Context) ([]ServiceView, error) {
		return []ServiceView{{Name: "forgejo", Title: "Forgejo", Status: "running", URLs: []string{"https://git.lab.example.com"}}}, nil
	}
	started := time.Now().Add(-time.Hour)
	task := node.ScheduledStatus{Name: "free-space", Title: "Free up space", Description: "Removes unused blocks.",
		Every: "week", Day: int(time.Tuesday), Started: started, Finished: started.Add(12 * time.Minute), OK: true}
	fm.setup = map[string]manager.HookStatus{"forgejo": {Scheduled: []node.ScheduledStatus{task}}}
	_, body := h.get("/services/forgejo")
	for _, want := range []string{`id="scheduled"`, "Free up space", "Removes unused blocks.", "Weekly, early on Tuesdays",
		"took 12 min", `action="/services/forgejo/scheduled/free-space/run"`, ">Run now<"} {
		if !strings.Contains(body, want) {
			t.Errorf("service page: no %q", want)
		}
	}
	h.post("/services/forgejo/scheduled/free-space/run", nil, h.srv.URL)
	if len(fm.scheduled) != 1 || fm.scheduled[0] != "forgejo free-space" {
		t.Errorf("ran %v", fm.scheduled)
	}

	// Queued: no button, and it says why it waits.
	task.Queued = true
	fm.setup["forgejo"] = manager.HookStatus{Scheduled: []node.ScheduledStatus{task}}
	if _, body := h.get("/services/forgejo"); !strings.Contains(body, "Waiting for other maintenance") || strings.Contains(body, ">Run now<") {
		t.Error("queued: want it waiting, without Run now")
	}

	// One failure: on the page, not under "Needs attention".
	task.Queued, task.OK, task.Error, task.Failures = false, false, "the database is locked (exit status 1)", 1
	fm.setup["forgejo"] = manager.HookStatus{Scheduled: []node.ScheduledStatus{task}}
	_, body = h.get("/services/forgejo")
	if !strings.Contains(body, "Didn't work last time, so Roostack will try again early on Tuesday.") ||
		!strings.Contains(body, "the database is locked") {
		t.Error("one failure: want what went wrong and when it will try again")
	}
	if _, home := h.get("/partials/home"); strings.Contains(home, "scheduled task") {
		t.Error("home: one failure shouldn't need attention")
	}

	// Two in a row: under "Needs attention", and Try again.
	task.Failures = 2
	fm.setup["forgejo"] = manager.HookStatus{Scheduled: []node.ScheduledStatus{task}}
	_, body = h.get("/services/forgejo")
	if !strings.Contains(body, "Didn't work the last 2 times") || !strings.Contains(body, ">Try again<") {
		t.Error("two failures: want them said, with Try again")
	}
	if _, home := h.get("/partials/home"); !strings.Contains(home, "Forgejo&#39;s scheduled task “Free up space” didn&#39;t work the last 2 times.") ||
		!strings.Contains(home, "/services/forgejo#scheduled") {
		t.Error("home: two failures should need attention")
	}

	// A task that can't run now says why.
	fm.scheduledErr = usererr.New("Free up space can't run now: Forgejo isn't running.")
	if code, body := h.post("/services/forgejo/scheduled/free-space/run", nil, h.srv.URL); code != http.StatusBadRequest ||
		!strings.Contains(body, "Forgejo isn&#39;t running.") {
		t.Errorf("can't run: %d", code)
	}

	// Members see the tasks but can't run them.
	m, mm := loggedIn(t, auth.RoleMember)
	m.server.Services = h.server.Services
	mm.setup = fm.setup
	if _, body := m.get("/services/forgejo"); strings.Contains(body, `/scheduled/free-space/run"`) {
		t.Error("a member was offered Try again")
	}
}

func TestTemporaryPasswordMustBeChanged(t *testing.T) {
	h := newHarness(t, "")
	hash := testHash("temporary password")
	h.store.CreateUser(context.Background(), store.User{Username: "dad", PasswordHash: hash, Role: auth.RoleMember,
		MustChangePassword: true})
	h.post("/login", url.Values{"username": {"dad"}, "password": {"temporary password"}}, h.srv.URL)

	if _, body := h.get("/partials/home"); !strings.Contains(body, "using a temporary password") {
		t.Fatal("a temporary password should send the user to choose their own first")
	}
	_, body := h.post("/account/password", url.Values{"current": {"temporary password"},
		"password": {"my own long password"}, "confirm": {"my own long password"}}, h.srv.URL)
	if !strings.Contains(body, "<title>Your services · ") {
		t.Error("after choosing a password, a Member should continue to Your account")
	}
	if u, _ := h.store.UserByUsername(context.Background(), "dad"); u.MustChangePassword {
		t.Error("flag not cleared")
	}
}

func TestThemeToggle(t *testing.T) {
	h, _ := loggedIn(t, auth.RoleAdmin)
	if _, body := h.get("/services"); !strings.Contains(body, `<html lang="en" data-palette="teal">`) ||
		!strings.Contains(body, `name="theme" value="light"`) {
		t.Fatal("new users follow the device; the toggle offers light next")
	}
	req, _ := http.NewRequest(http.MethodPost, h.srv.URL+"/account/theme", strings.NewReader("theme=dark"))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Origin", h.srv.URL)
	req.Header.Set("Referer", h.srv.URL+"/services")
	resp, err := h.client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if !strings.Contains(string(body), `data-palette="teal" data-mode="dark"`) || !strings.Contains(string(body), "<title>Services") {
		t.Error("choosing dark should return to the same page, in dark")
	}
	if code, _ := h.post("/account/theme", url.Values{"theme": {"purple"}}, h.srv.URL); code != http.StatusBadRequest {
		t.Errorf("unknown theme: %d", code)
	}
}

func TestServiceSettings(t *testing.T) {
	h, fm := loggedIn(t, auth.RoleAdmin)
	h.server.Services = func(context.Context) ([]ServiceView, error) {
		return []ServiceView{{Name: "forgejo", Title: "Forgejo", Status: "running", URLs: []string{"https://git.lab.example.com"}},
			{Name: "vaultwarden", Title: "Vaultwarden", Status: "running", URLs: []string{"https://vault.lab.example.com"}}}, nil
	}

	// Its page: the links into the app, and a summary of its settings.
	_, body := h.get("/services/forgejo")
	for _, want := range []string{`href="https://git.lab.example.com/admin"`, "Site administration<span class=\"new-window\">",
		`<code>git.lab.example.com</code>`, `href="/services/forgejo/settings">Edit settings`} {
		if !strings.Contains(body, want) {
			t.Errorf("forgejo's page missing %q", want)
		}
	}
	if strings.Contains(body, `name="subdomain"`) {
		t.Error("the settings form is on its own page")
	}
	_, body = h.get("/services/forgejo/settings")
	for _, want := range []string{`name="subdomain" value="git"`, `name="setting.signups_allowed"`} {
		if !strings.Contains(body, want) {
			t.Errorf("forgejo settings missing %q", want)
		}
	}
	if strings.Contains(body, "setting.admin_username") || strings.Contains(body, "setting.admin_password") {
		t.Error("install-only settings must not be offered again")
	}

	h.post("/services/forgejo/settings", url.Values{"subdomain": {"code"}, "setting.signups_allowed": {"on"}}, h.srv.URL)
	if len(fm.updated) != 1 || fm.updated[0].Subdomain != "code" || fm.updated[0].Settings["signups_allowed"] != "on" {
		t.Errorf("updated %+v", fm.updated)
	}
	code, body := h.post("/services/forgejo/settings", url.Values{"subdomain": {"taken"}}, h.srv.URL)
	if code != http.StatusBadRequest || !strings.Contains(body, "already used") || !strings.Contains(body, `value="taken"`) {
		t.Errorf("clash: %d", code)
	}

	// One form, one Save: how it updates and the libraries it reads are on
	// it too; a mistake saves none of it and keeps what was chosen.
	libs := newFakeLibraries()
	libs.reader = "forgejo"
	h.server.Libraries = libs
	_, body = h.get("/services/forgejo/settings")
	for _, want := range []string{`name="updates" value="notify" checked`, `name="library" value="films" checked`, `name="library" value="music">`,
		`name="libraries_chosen"`, `class="switch" role="switch" name="setting.signups_allowed"`} {
		if !strings.Contains(body, want) {
			t.Errorf("the settings form lacks %q", want)
		}
	}
	if strings.Contains(body, `action="/services/forgejo/updates"`) || strings.Contains(body, `action="/services/forgejo/libraries"`) {
		t.Error("updates and libraries still have forms of their own")
	}
	code, body = h.post("/services/forgejo/settings", url.Values{"subdomain": {"taken"}, "updates": {"minor"},
		"libraries_chosen": {"1"}, "library": {"music"}}, h.srv.URL)
	if code != http.StatusBadRequest || !strings.Contains(body, `value="minor" checked`) || !strings.Contains(body, `value="music" checked`) ||
		fm.UpdatePolicy("forgejo") != "notify" || libs.svcLibs["forgejo"] != nil {
		t.Errorf("a mistake: %d, policy %s, libraries %v", code, fm.UpdatePolicy("forgejo"), libs.svcLibs["forgejo"])
	}
	n := len(fm.updated)
	h.post("/services/forgejo/settings", url.Values{"settings_shown": {"1"}, "subdomain": {"code"}, "updates": {"minor"},
		"libraries_chosen": {"1"}, "library": {"music"}}, h.srv.URL)
	if len(fm.updated) != n+1 || fm.UpdatePolicy("forgejo") != "minor" || !slices.Equal(libs.svcLibs["forgejo"], []string{"music"}) {
		t.Errorf("saved: %d settings, policy %s, libraries %v", len(fm.updated)-n, fm.UpdatePolicy("forgejo"), libs.svcLibs["forgejo"])
	}
	// Unchanged libraries aren't set again (that would apply for nothing).
	before := libs.setLibs
	h.post("/services/forgejo/settings", url.Values{"subdomain": {"code"}, "libraries_chosen": {"1"}, "library": {"music"}}, h.srv.URL)
	if libs.setLibs != before {
		t.Error("unchanged libraries set again")
	}
	// A library at a place of its own (SPEC.md §8.4), under Details.
	_, body = h.get("/services/forgejo/settings")
	if !strings.Contains(body, `name="library_path.films" value=""`) || !strings.Contains(body, `placeholder="/media/films"`) ||
		!strings.Contains(body, "all in <code>/media</code>") {
		t.Error("no place for a library's path")
	}
	h.post("/services/forgejo/settings", url.Values{"subdomain": {"code"}, "libraries_chosen": {"1"}, "library": {"music"},
		"library_paths_shown": {"1"}, "library_path.music": {"/music"}}, h.srv.URL)
	if libs.setLibs != before+1 || libs.svcPaths["music"] != "/music" {
		t.Errorf("a library's path: %d calls, %v", libs.setLibs-before, libs.svcPaths)
	}
	_, body = h.get("/services/forgejo/settings")
	if !strings.Contains(body, `name="library_path.music" value="/music"`) || !strings.Contains(body, "Music at <code>/music</code>, the rest in") {
		t.Error("the library's path isn't shown")
	}
	h.server.Libraries = nil

	// Vaultwarden's admin token is shown on request, and audited.
	_, body = h.get("/services/vaultwarden")
	if !strings.Contains(body, `action="/services/vaultwarden/reveal/admin_token"`) || strings.Contains(body, "s3cret-token") {
		t.Error("the token should be behind a Show button")
	}
	_, body = h.post("/services/vaultwarden/reveal/admin_token", nil, h.srv.URL)
	if !strings.Contains(body, "s3cret-token") {
		t.Error("token not shown")
	}
	// The service's own server answers; a query can't send it elsewhere.
	if _, body := h.post("/services/vaultwarden/reveal/admin_token?server=no-such-server", nil, h.srv.URL); !strings.Contains(body, "s3cret-token") {
		t.Error("?server= overrode the service's server")
	}
	if code, _ := h.post("/services/vaultwarden/reveal/signups_allowed", nil, h.srv.URL); code != http.StatusNotFound {
		t.Errorf("revealing a non-revealable setting: %d", code)
	}
	logs, _ := h.store.RecentAudit(context.Background(), 5)
	if len(logs) == 0 || logs[0].Action != "secret shown" {
		t.Errorf("reveal not audited: %+v", logs)
	}
}

func TestAppearance(t *testing.T) {
	h, _ := loggedIn(t, auth.RoleAdmin)
	_, body := h.get("/appearance")
	if !strings.Contains(body, `name="palette" value="teal" checked`) || !strings.Contains(body, `data-palette="catppuccin" data-mode="dark"`) {
		t.Fatal("account page should offer every theme, with the default chosen")
	}
	h.post("/appearance", url.Values{"palette": {"catppuccin"}, "mode": {"dark"}}, h.srv.URL)
	_, body = h.get("/services")
	if !strings.Contains(body, `<html lang="en" data-palette="catppuccin" data-mode="dark">`) {
		t.Error("pages should use the chosen theme and mode")
	}
	// Saved in the background (htmx): no redirect, nothing to swap.
	req, _ := http.NewRequest(http.MethodPost, h.srv.URL+"/appearance", strings.NewReader("palette=nord&mode=auto"))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Origin", h.srv.URL)
	req.Header.Set("HX-Request", "true")
	resp, err := h.client.Do(req)
	oob, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if err != nil || resp.StatusCode != http.StatusOK || !strings.Contains(string(oob), `id="theme-toggle" hx-swap-oob="true"`) ||
		!strings.Contains(string(oob), "</svg>Auto</button>") {
		t.Fatalf("background save: %v %v %s", resp.StatusCode, err, oob)
	}
	if _, body := h.get("/services"); !strings.Contains(body, `<html lang="en" data-palette="nord">`) {
		t.Error("background save not applied")
	}
	if code, _ := h.post("/appearance", url.Values{"palette": {"../../evil"}, "mode": {"dark"}}, h.srv.URL); code != http.StatusBadRequest {
		t.Errorf("unknown theme accepted: %d", code)
	}
}

func TestAccent(t *testing.T) {
	h, _ := loggedIn(t, auth.RoleAdmin)
	h.post("/appearance", url.Values{"palette": {"catppuccin"}, "accent-catppuccin": {"peach"}, "mode": {"auto"}}, h.srv.URL)
	_, body := h.get("/appearance")
	if !strings.Contains(body, `<html lang="en" data-palette="catppuccin" data-accent="peach">`) ||
		!strings.Contains(body, `name="accent-catppuccin" value="peach"
          checked`) {
		t.Error("the chosen accent should be applied and selected")
	}
	if code, _ := h.post("/appearance", url.Values{"palette": {"catppuccin"}, "accent-catppuccin": {"red"}, "mode": {"auto"}}, h.srv.URL); code != http.StatusBadRequest {
		t.Errorf("red isn't offered: %d", code)
	}
	// Switching to a theme without accents drops it.
	h.post("/appearance", url.Values{"palette": {"nord"}, "accent-catppuccin": {"peach"}, "mode": {"auto"}}, h.srv.URL)
	if _, body := h.get("/services"); !strings.Contains(body, `<html lang="en" data-palette="nord">`) {
		t.Error("nord has no accents")
	}
}

func TestServers(t *testing.T) {
	h, fm := loggedIn(t, auth.RoleOwner)
	fm.status = manager.ApplyStatus{Finished: true, LastRun: time.Now()}
	_, body := h.get("/servers")
	for _, want := range []string{"<h2>nuc", "This server", "Runs the lab", `href="/services/vaultwarden"`, "Up to date", "n-0123456789"} {
		if !strings.Contains(body, want) {
			t.Errorf("servers page missing %q", want)
		}
	}
	if _, body := h.get("/settings"); !strings.Contains(body, "1 server: nuc") {
		t.Error("settings overview should summarise the servers")
	}

	// With several servers, problems say which one.
	fm.servers = []manager.Server{
		{ID: "n-0123456789", Name: "nuc", Controller: true, This: true, Status: manager.ApplyStatus{Finished: true}},
		{ID: "n-9876543210", Name: "vps", Status: manager.ApplyStatus{Finished: true, LastErr: errors.New("image pull failed")}},
	}
	if _, body := h.get("/partials/home"); !strings.Contains(body, "The last change on vps didn&#39;t finish: image pull failed") {
		t.Errorf("home should name the server:\n%s", body)
	}
	if _, body := h.get("/settings"); !strings.Contains(body, "A change on vps didn&#39;t finish") {
		t.Error("settings overview should flag the server")
	}
	// The vps (the same fake here) has no SSH choice yet: anyone can try SSH.
	fm.settings = &fakeSetup{}
	if _, body := h.get("/partials/home"); !strings.Contains(body, "Anyone who can reach vps can try to log in to it over SSH until you choose who may.") ||
		!strings.Contains(body, `href="/settings/servers/n-9876543210/remote-access"`) {
		t.Errorf("home should ask for vps's SSH choice:\n%s", body)
	}

	ha, _ := loggedIn(t, auth.RoleAdmin)
	if code, _ := ha.get("/servers"); code == http.StatusOK {
		t.Error("only Owners see servers")
	}

	// Other servers' backups and updates show up too, named.
	fm.backups = &fakeBackups{status: backup.Status{Configured: true, Progress: -1,
		Last: &store.BackupRun{OK: false, Error: "repository locked"}}}
	fm.settings = &fakeSetup{ssh: "lan"}
	if _, body := h.get("/partials/home"); !strings.Contains(body, "The last backup on vps had a problem: repository locked") ||
		!strings.Contains(body, `href="/settings/servers/n-9876543210/backups"`) {
		t.Errorf("home should flag vps's backups:\n%s", body)
	}

	// Renaming and removing.
	if code, body := h.post("/settings/servers/n-9876543210/remove", nil, h.srv.URL); code != http.StatusBadRequest ||
		!strings.Contains(body, "vps is still running Forgejo") {
		t.Errorf("removing a server with services: %d", code)
	}
	h.post("/settings/servers/n-9876543210/rename", url.Values{"name": {"cloud"}}, h.srv.URL)
	if len(fm.serverOps) != 1 || fm.serverOps[0] != "rename n-9876543210 cloud" {
		t.Errorf("ops = %v", fm.serverOps)
	}
	if _, body := h.post("/settings/servers/n-0123456789/rename", url.Values{"name": {"nuc2"}}, h.srv.URL); !strings.Contains(body, "Applying your settings") {
		t.Error("renaming this server restarts Roostack")
	}

	// Kept copies moves left behind, and deleting one.
	fm.serverOps = nil
	_, body = h.get("/servers")
	if !strings.Contains(body, "forgejo.moved-to-nuc-20260928-002806") || !strings.Contains(body, "70.0 MB") ||
		!strings.Contains(body, "From before a move") || !strings.Contains(body, "Its old copy, from before it moved to nuc") ||
		!strings.Contains(body, "forgejo is running on nuc now, so this copy can&#39;t be put back on vps") || strings.Contains(body, "Put back…") {
		t.Errorf("servers page should list kept copies:\n%s", body)
	}
	h.post("/settings/servers/n-9876543210/kept/remove", url.Values{"path": {"/srv/roostack/services/forgejo.moved-to-nuc-20260928-002806"}}, h.srv.URL)
	if len(fm.serverOps) != 1 || fm.serverOps[0] != "delete /srv/roostack/services/forgejo.moved-to-nuc-20260928-002806 on n-9876543210" {
		t.Errorf("ops = %v", fm.serverOps)
	}
	// A copy that can go back has Put back here too; one a restore kept
	// goes back in the background, so its restore page follows.
	fm.kept = []manager.KeptCopy{{Copy: kept.Copy{Service: "vaultwarden", Why: kept.BeforeRestore, Time: time.Now(), Size: -1,
		Paths: []string{"/srv/roostack/services/vaultwarden/data.before-restore-20260926-130602"}},
		Server: "n-0123456789", Host: "n-0123456789", CanPutBack: true}}
	if _, body = h.get("/servers"); !strings.Contains(body, "Put back…") || !strings.Contains(body, `name="restore" value="vaultwarden"`) {
		t.Error("no Put back on the Servers page")
	}
	fm.serverOps = nil
	h.post("/settings/servers/n-0123456789/kept/put-back", url.Values{"path": {fm.kept[0].Paths[0]}, "restore": {"vaultwarden"}}, h.srv.URL)
	if len(fm.serverOps) != 1 || fm.serverOps[0] != "put back "+fm.kept[0].Paths[0]+" on n-0123456789" {
		t.Errorf("ops = %v", fm.serverOps)
	}
	fm.kept = nil

	// A server's own pages; an unknown server is not found.
	fm.updates = &fakeUpdates{}
	if code, body := h.get("/settings/servers/n-0123456789/updates"); code != http.StatusOK || !strings.Contains(body, "Updates and restarts") {
		t.Errorf("server updates page: %d", code)
	}
	if code, _ := h.get("/settings/servers/n-9999999999/updates"); code != http.StatusNotFound {
		t.Errorf("unknown server: %d", code)
	}
}

// The Backups page's plan: numbered backups, empty slots with
// suggestions, and one chooser for adding anywhere (SPEC.md §6.9).
func TestBackupPlan(t *testing.T) {
	h, fm := loggedIn(t, auth.RoleOwner)
	_, body := h.get("/backups")
	for _, want := range []string{"Your backup plan", "a drive at home", `href="/backups?add=2#plan"`, "2 kinds of storage", "Tell me more",
		"Your data on this server"} {
		if !strings.Contains(body, want) {
			t.Errorf("empty plan missing %q", want)
		}
	}
	// Backups are added in order: only the next one.
	if _, body := h.get("/backups?add=3"); strings.Contains(body, "Where should backup 3 go?") || strings.Contains(body, `href="/backups?add=3#plan"`) {
		t.Error("backup 3 before the main backup")
	}
	_, body = h.get("/backups?add=2")
	for _, want := range []string{"Where should your main backup go?", `value="provider:1"`, "Another Roostack instance", `value="server:n-0123456789"`} {
		if !strings.Contains(body, want) {
			t.Errorf("chooser missing %q", want)
		}
	}
	if code, body := h.post("/backups/plan", url.Values{"add": {"2"}}, h.srv.URL); code != http.StatusBadRequest ||
		!strings.Contains(body, "Choose where this backup goes.") || !strings.Contains(body, "Where should your main backup go?") {
		t.Errorf("no choice: %d", code)
	}
	// A new online account: an error keeps the chooser, never the secret.
	code, body := h.post("/backups/plan", url.Values{"add": {"2"}, "choice": {"online"}, "provider": {"new"}, "name": {"B2"},
		"secret_key": {"SUPERSECRET"}}, h.srv.URL)
	if code != http.StatusBadRequest || !strings.Contains(body, "bucket name") || strings.Contains(body, "SUPERSECRET") {
		t.Errorf("bad provider: %d", code)
	}
	// Roostack Cloud, when the lab's account may use it; listed either
	// way, saying why it can't be chosen (the Owner, 2026-11-06).
	for off, want := range map[string]string{
		manager.CloudOffUnlinked:    `once the lab is linked to it: <a href="/settings/cloud">link it to Roostack Cloud</a>.`,
		manager.CloudOffNoStorage:   "its account doesn't include backup storage yet",
		manager.CloudOffUnreachable: "Roostack couldn't reach Roostack Cloud just now",
	} {
		fm.cloudOff = off
		_, body := h.get("/backups?add=2")
		if !strings.Contains(body, `<input type="radio" name="choice" value="cloud" disabled aria-describedby="cloud-off">`) || !strings.Contains(body, want) {
			t.Errorf("%s: Roostack Cloud isn't listed as unavailable, saying %q", off, want)
		}
	}
	fm.cloudOff = ""
	fm.cloudBackup = true
	if _, body := h.get("/backups?add=2"); !strings.Contains(body, `value="cloud"`) || !strings.Contains(body, "120.0 GB of 500.0 GB") {
		t.Error("Roostack Cloud not offered")
	}
	h.post("/backups/plan", url.Values{"add": {"2"}, "choice": {"cloud"}}, h.srv.URL)
	if fm.destination != destination.Cloud {
		t.Fatalf("backup 1 to Roostack Cloud = %q", fm.destination)
	}
	fm.cloudBackup, fm.destination = false, ""
	h.post("/backups/plan", url.Values{"add": {"2"}, "choice": {"server"}, "server": {"server:n-0123456789"}}, h.srv.URL)
	if fm.destination != "server:n-0123456789" {
		t.Fatalf("backup 1 = %q", fm.destination)
	}
	h.post("/backups/plan", url.Values{"add": {"3"}, "choice": {"online"}, "provider": {"provider:1"}}, h.srv.URL)
	if len(fm.copies) != 1 || fm.copies[0].Ref != "provider:1" {
		t.Fatalf("backup 2 = %+v", fm.copies)
	}
	_, body = h.get("/backups?add=4")
	for _, want := range []string{"nuc&#39;s disk", "Backblaze", "Make this the main backup", "Stop this backup", "Where should the extra backup go?",
		`<span class="sr-only">Extra</span>`, "Main backup ·", `pill-ok plan-ok">3 copies`, `pill-ok plan-ok">2 kinds of storage`} {
		if !strings.Contains(body, want) {
			t.Errorf("plan missing %q", want)
		}
	}
	if strings.Contains(body, `name="provider" value="provider:1"`) {
		t.Error("where backups already go isn't offered again")
	}
	h.post("/backups/plan/promote", url.Values{"destination": {"provider:1"}}, h.srv.URL)
	if fm.destination != "provider:1" || fm.copies[0].Ref != "server:n-0123456789" {
		t.Errorf("promote: %q %+v", fm.destination, fm.copies)
	}
	// Changing the main backup keeps the others.
	h.post("/backups/plan", url.Values{"replace": {"1"}, "choice": {"server"}, "server": {"server:n-0123456789"}}, h.srv.URL)
	if fm.destination != "server:n-0123456789" || len(fm.copies) != 1 {
		t.Errorf("replace: %q %+v", fm.destination, fm.copies)
	}
	h.post("/backups/plan/remove", url.Values{"destination": {"server:n-0123456789"}}, h.srv.URL)
	if len(fm.copies) != 0 {
		t.Error("remove")
	}
	// Another server's plan lives under its settings.
	if _, body := h.get("/settings/servers/n-0123456789/backups"); !strings.Contains(body, "<h2>Your backup plan</h2>") {
		t.Error("server backups page")
	}
	// Admins don't choose destinations.
	ha, _ := loggedIn(t, auth.RoleAdmin)
	if _, body := ha.get("/backups"); strings.Contains(body, "<h2>Your backup plan</h2>") {
		t.Error("only Owners manage the plan")
	}
}

func TestMovePage(t *testing.T) {
	h, fm := loggedIn(t, auth.RoleOwner)
	fm.servers = []manager.Server{{ID: "n-0123456789", Name: "nuc", This: true, Controller: true},
		{ID: "n-9876543210", Name: "vps"}}
	if _, body := h.get("/services/vaultwarden"); !strings.Contains(body, `href="/services/vaultwarden/move"`) {
		t.Error("service page should offer moving when there are several servers")
	}
	_, body := h.get("/services/vaultwarden/move")
	for _, want := range []string{"Move Vaultwarden to another server", "5.0 MB", `value="n-9876543210"`} {
		if !strings.Contains(body, want) {
			t.Errorf("move page missing %q", want)
		}
	}
	if strings.Contains(body, `value="n-0123456789"`) {
		t.Error("it can't move to where it runs")
	}
	if code, _ := h.post("/services/vaultwarden/move", url.Values{}, h.srv.URL); code != http.StatusBadRequest {
		t.Errorf("no target: %d", code)
	}
	if !strings.Contains(body, `value="backup"  disabled`) && !strings.Contains(body, `value="backup" disabled`) &&
		!strings.Contains(body, "disabled") {
		t.Error("through a backup needs backups set up through Roostack")
	}
	h.post("/services/vaultwarden/move", url.Values{"to": {"n-9876543210"}, "way": {"copy"}}, h.srv.URL)
	if len(fm.moves) != 1 || fm.moves[0] != "vaultwarden → n-9876543210 (copy)" {
		t.Errorf("moves = %v", fm.moves)
	}
	if code, _ := h.get("/services/nope/move"); code != http.StatusNotFound {
		t.Errorf("unknown service: %d", code)
	}

	// The controller moves it, even when it ran on another server: the
	// page shows how it's going there, then that it's done.
	fm.serviceNode = otherServer{fm}
	move := h.acts().Start(activity.Move, "Moving Vaultwarden to vps")
	move.Step("Copying Vaultwarden's data to vps while it keeps running")
	_, body = h.get("/services/vaultwarden/move")
	if !strings.Contains(body, "Copying Vaultwarden&#39;s data to vps") || !strings.Contains(body, "Vaultwarden is moving.") ||
		strings.Contains(body, `name="to"`) {
		t.Error("while it moves: its progress, no form")
	}
	move.Finish(nil)
	_, body = h.get("/services/vaultwarden/move")
	if !strings.Contains(body, "Vaultwarden now runs on") || !strings.Contains(body, "<summary>Move it again…</summary>") {
		t.Error("once it's moved: say so, the form a click away")
	}
	fm.serviceNode = nil

	ha, _ := loggedIn(t, auth.RoleAdmin)
	if code, _ := ha.get("/services/vaultwarden/move"); code == http.StatusOK {
		t.Error("only Owners move services")
	}
}

func TestStorageForOthers(t *testing.T) {
	h, fm := loggedIn(t, auth.RoleOwner)
	// The space the manager reports (its sums are tested in the manager).
	fm.disk = &node.DiskSpace{Total: 250 * units.GB, Used: 70 * units.GB, Free: 180 * units.GB, Services: 12 * units.GB, Backups: 3 * units.GB, Guests: 10 * units.GB}
	fm.guestSpace = manager.GuestSpace{Free: 180 * units.GB, Total: 250 * units.GB, Promised: 40 * units.GB, Left: 16_300 * units.MB}
	fm.guests = []manager.GuestView{{Guest: store.Guest{ID: 1, Name: "Sam's lab", Quota: 50 * units.GB, Joined: true},
		Used: 3 * units.GB, LastSeen: time.Now()}}
	// The lab's address isn't set up, so there's no name to offer.
	h.server.Setup = &fakeSetup{p: setup.Progress{TimezoneDone: true, SSHDone: true, DomainLater: true, BackupLater: true}}
	_, body := h.get("/settings/storage")
	for _, want := range []string{"Sam&#39;s lab", "3.0 GB", "50.0 GB", "Data from labs you removed", "g9", "UDP", "51821",
		"Space on nuc", "<strong>180.0 GB free</strong> of 250.0 GB", "Backups of other labs",
		"can be given up to <strong>16.3 GB</strong> more", `value="16"`,
		"will leave about\n            <strong x-text=\"roostackSize(free - promised - gb * 1e9)\">124.0 GB</strong> free on",
		// Nothing known yet: they type it.
		`value="other" x-model="choice" checked`, `name="address_other"`,
		// The invite is a form in a dialog, closed until asked for.
		`data-dialog="add-invite"`, `<dialog class="dialog form-dialog" id="add-invite" aria-labelledby="add-invite-title">`} {
		if !strings.Contains(body, want) {
			t.Errorf("storage page missing %q", want)
		}
	}
	// On a lab on the internet, Roostack knows the address to give them.
	h.setSetup(&fakeSetup{p: allDone, network: config.NetworkInternet})
	h.server.DNS = &fakeDNS{st: dnsrecords.Status{Internet: true, IP: "203.0.113.7"}}
	_, body = h.get("/settings/storage")
	if !strings.Contains(body, "The public address: <code>203.0.113.7:51821</code>") ||
		!strings.Contains(body, `value="link.lab.example.com:51821" x-model="choice" required checked`) ||
		!strings.Contains(body, "Letting them in: your provider's firewall") {
		t.Errorf("the address should be filled in:\n%s", body[strings.Index(body, `id="invite"`):])
	}
	if code, body := h.post("/settings/storage/invite", url.Values{"name": {"Sam"}, "quota": {"0"}, "address": {"other"}, "address_other": {"1.2.3.4:51821"}}, h.srv.URL); code != http.StatusBadRequest ||
		!strings.Contains(body, "at least 1 GB") {
		t.Errorf("zero quota: %d", code)
	}
	_, body = h.post("/settings/storage/invite", url.Values{"name": {"Sam"}, "quota": {"20"}, "address": {"other"}, "address_other": {"1.2.3.4:51821"}}, h.srv.URL)
	if !strings.Contains(body, "Invite for Sam") || !strings.Contains(body, `class="copy-box"`) ||
		strings.Contains(body, `action="/settings/storage/invite#invite"`) ||
		strings.Contains(body, `action="/settings/storage/invite"`) {
		t.Error("the invite should be shown once, with a Copy button, in place of the form")
	}
	// Where it goes, in the Backups page's own words (the plan chooser).
	if !strings.Contains(body, "<strong>A friend's lab</strong>") || !strings.Contains(body, "<strong>Their invite code</strong>") {
		t.Error("the invite should say where it's pasted, as the Backups page names it")
	}
	h.post("/settings/storage/guests/1/quota", url.Values{"quota": {"80"}}, h.srv.URL)
	h.post("/settings/storage/guests/1/remove", nil, h.srv.URL)
	h.post("/settings/storage/leftover/g9/delete", nil, h.srv.URL)
	if code, _ := h.post("/settings/storage/leftover/g1/delete", nil, h.srv.URL); code != http.StatusNotFound {
		t.Errorf("deleting a current guest's data: %d", code)
	}
	want := []string{"invite Sam 20 1.2.3.4:51821", "quota 1 80", "remove 1", "delete g9"}
	if !slices.Equal(fm.guestOps, want) {
		t.Errorf("ops = %v", fm.guestOps)
	}
	// The guest side: the Backups page shows storage at other labs.
	_, body = h.get("/backups")
	if !strings.Contains(body, "Mum&#39;s lab</strong>: 3.0 GB of 50.0 GB used") || !strings.Contains(body, "no server backs up here yet") {
		t.Errorf("backups page should show storage at other labs")
	}
	// It's the whole lab's: shown on every server's page, naming who uses it.
	fm.destination = "provider:7"
	fm.servers = []manager.Server{{ID: "n-0123456789", Name: "nuc", This: true, Controller: true}, {ID: "n-9876543210", Name: "vps"}}
	if _, body := h.get("/settings/servers/n-9876543210/backups"); !strings.Contains(body, "used by nuc, vps") {
		t.Errorf("another server's page should show storage at other labs and who uses it")
	}
	if code, _ := h.post("/backups/plan", url.Values{"add": {"2"}, "choice": {"friend"}, "invite": {"hello"}}, h.srv.URL); code != http.StatusBadRequest {
		t.Errorf("bad invite: %d", code)
	}
	ha, _ := loggedIn(t, auth.RoleAdmin)
	if code, _ := ha.get("/settings/storage"); code == http.StatusOK {
		t.Error("only Owners")
	}
}

func TestServiceCardsAndBuiltIns(t *testing.T) {
	h, _ := loggedIn(t, auth.RoleOwner)
	h.server.Services = func(context.Context) ([]ServiceView, error) {
		return []ServiceView{{Name: "vaultwarden", Title: "Vaultwarden", Status: "running", Server: "nuc",
			URLs: []string{"https://vault.lab.example.com"}, LastBackup: time.Now(),
			ServiceDetail: node.ServiceDetail{Containers: []node.Container{{Name: "roostack-vaultwarden-app",
				Image: "docker.io/vaultwarden/server:1.34.1", State: "active (running)"}},
				Routes: []string{"vault.lab.example.com → 127.0.0.1:18000"}, DataDirs: []string{"/srv/roostack/services/vaultwarden"},
				DataSize: 12 * units.MB}}}, nil
	}
	// The lists: where each runs, its address, its last backup.
	for _, path := range []string{"/partials/home", "/services"} {
		_, body := h.get(path)
		for _, want := range []string{`<td class="hide-phone">nuc</td>`, `<span class="num">today `,
			`href="https://vault.lab.example.com" target="_blank" rel="noopener">vault.lab.example.com`} {
			if !strings.Contains(body, want) {
				t.Errorf("%s missing %q", path, want)
			}
		}
	}
	// Its page's technical view: what runs it and where its data is.
	_, body := h.get("/services/vaultwarden")
	for _, want := range []string{`class="view-switch"`, "roostack-vaultwarden-app", "docker.io/vaultwarden/server:1.34.1",
		"roostack-vaultwarden-app.container", "vault.lab.example.com → 127.0.0.1:18000", "/srv/roostack/services/vaultwarden", "12.0 MB",
		"journalctl --user -u 'roostack-vaultwarden-*'",
		// Its config files, secrets as placeholders (SPEC.md §8.1).
		"/srv/roostack/services/vaultwarden/data/settings.yaml", "token: ‹secret: Admin token›"} {
		if !strings.Contains(body, want) {
			t.Errorf("service page missing %q", want)
		}
	}
	if _, body := h.get("/services"); strings.Contains(body, "Roostack&#39;s own services</h2>") {
		t.Error("built-ins are hidden by default")
	}
	_, body = h.get("/services?builtin=1")
	if !strings.Contains(body, "</svg>nuc</span></h2>") || !strings.Contains(body, "Caddy") || !strings.Contains(body, `hx-get="/partials/services?builtin=1"`) {
		t.Errorf("built-ins should show and stay shown:\n%s", body)
	}
}

func TestPerServerSettings(t *testing.T) {
	h, fm := loggedIn(t, auth.RoleOwner)
	h.setSetup(&fakeSetup{ssh: "lan", p: setup.Progress{TimezoneDone: true, SSHDone: true, DomainDone: true, BackupLater: true}})
	fm.updates = &fakeUpdates{restart: osupdate.RestartStatus{Needed: true}}
	// One server: no switcher.
	if _, body := h.get("/settings/updates"); strings.Contains(body, "server-switcher") {
		t.Error("a single server needs no switcher")
	}
	fm.servers = []manager.Server{{ID: "n-0123456789", Name: "nuc", This: true, Controller: true, Status: manager.ApplyStatus{Finished: true}},
		{ID: "n-9876543210", Name: "vps", Status: manager.ApplyStatus{Finished: true}}}
	_, body := h.get("/settings/updates")
	for _, want := range []string{"server-switcher", `href="/settings/updates" aria-current="page"`,
		`href="/settings/servers/n-9876543210/updates"`, "Needs a restart to finish updates"} {
		if !strings.Contains(body, want) {
			t.Errorf("updates page missing %q", want)
		}
	}
	// The other server's page marks it current.
	if _, body := h.get("/settings/servers/n-9876543210/time-zone"); !strings.Contains(body, `href="/settings/servers/n-9876543210/time-zone" aria-current="page"`) {
		t.Error("the switcher should mark vps")
	}
	// The overview summarises every server, a line each.
	if _, body := h.get("/settings"); strings.Count(body, `<strong>nuc</strong><br><span class="area-summary">SSH from your home network only`) != 1 ||
		strings.Count(body, `<strong>vps</strong><br><span class="area-summary">SSH from your home network only`) != 1 {
		t.Errorf("overview should summarise each server")
	}
	// A server's own page.
	_, body = h.get("/settings/servers/n-9876543210")
	if !strings.Contains(body, "<h2>vps") || strings.Contains(body, "<h2>nuc") || !strings.Contains(body, "<h3>Settings</h3>") ||
		strings.Contains(body, "Add a server") && strings.Contains(body, "Make a join code") {
		t.Errorf("server page:\n%s", body)
	}
	if code, _ := h.get("/settings/servers/n-1111111111"); code != http.StatusNotFound {
		t.Errorf("unknown server: %d", code)
	}
	// Home: the servers, with a link to each server's settings.
	_, home := h.get("/partials/home")
	if body := home; !strings.Contains(body, "<h2>Servers</h2>") || !strings.Contains(body, `href="/settings/servers/n-9876543210"`) ||
		!strings.Contains(body, `<span class="pill pill-warn">Needs a restart</span>`) {
		t.Errorf("home should show the servers")
	}
	// What Home found (both report a restart due, which the controller
	// alone doesn't know) counts beside Servers in the sidebar for a while.
	if _, body := h.get("/services"); !strings.Contains(home, "2 need attention") ||
		!strings.Contains(body, `<span class="nav-count" title="2 need attention">2</span>`) {
		t.Error("the sidebar should count the servers needing a restart, as Home found")
	}
}

// Restoring is the whole lab's: every service, by the server it runs on,
// whichever server's backups the page shows.
func TestBackupsPageRestoresEveryService(t *testing.T) {
	h, fm := loggedIn(t, auth.RoleOwner)
	h.node().restores = &fakeRestores{}
	fm.servers = []manager.Server{{ID: "n-0123456789", Name: "nuc", This: true, Controller: true}, {ID: "n-9876543210", Name: "vps"}}
	h.server.Services = func(context.Context) ([]ServiceView, error) {
		return []ServiceView{{Name: "forgejo", Title: "Forgejo", Server: "vps"}, {Name: "vaultwarden", Title: "Vaultwarden", Server: "nuc"}}, nil
	}
	for _, page := range []string{"/backups", "/backups?server=n-9876543210"} {
		_, body := h.get(page)
		nuc, vps := strings.Index(body, "<td>nuc</td>"), strings.Index(body, "<td>vps</td>")
		if nuc < 0 || vps < nuc || !strings.Contains(body[nuc:vps], `href="/backups/restore/vaultwarden"`) ||
			!strings.Contains(body[vps:], `href="/backups/restore/forgejo"`) {
			t.Errorf("%s: every service should be restorable, by server", page)
		}
		if !strings.Contains(body, "Each server's backups") || !strings.Contains(body, "Your whole lab") {
			t.Errorf("%s: the per-server and whole-lab parts should be named", page)
		}
	}
}

func TestCertificateExpiry(t *testing.T) {
	h, fm := loggedIn(t, auth.RoleOwner)
	fm.servers = []manager.Server{{ID: "n-0123456789", Name: "nuc", This: true, Controller: true, CertExpires: time.Now().Add(300 * 24 * time.Hour)},
		{ID: "n-9876543210", Name: "vps", CertExpires: time.Now().Add(10 * 24 * time.Hour)}}
	if _, body := h.get("/servers"); strings.Count(body, "Certificate</dt>") != 2 || !strings.Contains(body, "<dd>Expires ") {
		t.Error("Servers should show each certificate")
	}
	_, body := h.get("/partials/home")
	if !strings.Contains(body, "vps&#39;s certificate on Roostack&#39;s network will expire") || strings.Contains(body, "nuc&#39;s certificate") {
		t.Errorf("a certificate that isn't renewing should need attention")
	}
	fm.servers[1].CertExpires = time.Now().Add(-time.Hour)
	if _, body := h.get("/partials/home"); !strings.Contains(body, "has expired") {
		t.Error("an expired certificate")
	}
}

func TestLabName(t *testing.T) {
	h, _ := loggedIn(t, auth.RoleOwner)
	fs := &fakeSetup{p: setup.Progress{TimezoneDone: true, SSHDone: true, DomainDone: true, BackupLater: true}}
	h.setSetup(fs)
	h.server.LabName = "lab.example.com"
	if _, body := h.get("/settings"); !strings.Contains(body, `<strong title="lab.example.com">lab.example.com</strong>`) ||
		!strings.Contains(body, "Name and look") {
		t.Error("the header and Settings should show the lab's name")
	}
	// Its page was Lab name until 2026-11-06.
	if code, body := h.get("/settings/lab"); code != http.StatusOK || !strings.Contains(body, "<h1>Name and look</h1>") {
		t.Errorf("/settings/lab: %d, not Name and look", code)
	}
	if code, body := h.post("/settings/lab", url.Values{"name": {" "}}, h.srv.URL); code != http.StatusBadRequest || !strings.Contains(body, "<h1>Name and look</h1>") {
		t.Errorf("an empty name: %d", code)
	}
	h.post("/settings/lab", url.Values{"name": {"The Smiths' lab"}}, h.srv.URL)
	if fs.labName != "The Smiths' lab" || !fs.restarted {
		t.Errorf("rename: %q %v", fs.labName, fs.restarted)
	}
}

func TestRemovedGuestLabs(t *testing.T) {
	h, fm := loggedIn(t, auth.RoleOwner)
	fm.guests = []manager.GuestView{
		{Guest: store.Guest{ID: 1, Name: "Sam's lab", Joined: true, Quota: 10 * units.GB}, Used: 1 * units.GB},
		{Guest: store.Guest{ID: 2, Name: "Old lab", Joined: true, Quota: 10 * units.GB, Removed: time.Now().Add(-24 * time.Hour)}, Used: 2 * units.GB},
	}
	_, body := h.get("/settings/storage")
	i := strings.Index(body, "Labs you removed")
	if i < 0 || !strings.Contains(body[i:], "Old lab") || strings.Contains(body[:i], "Old lab") || !strings.Contains(body[i:], "deleted on") {
		t.Fatalf("removed labs are listed apart:\n%s", body)
	}
	h.post("/settings/storage/guests/2/delete", nil, h.srv.URL)
	if !slices.Contains(fm.guestOps, "delete now 2") {
		t.Errorf("ops = %v", fm.guestOps)
	}
	// The guest's side: a host that stopped storing its backups needs attention.
	fm.ending = []manager.EndingStorage{{HostName: "Mum's lab", DeleteOn: time.Now().Add(29 * 24 * time.Hour)}}
	if _, body := h.get("/partials/home"); !strings.Contains(body, "Mum&#39;s lab has stopped storing your backups") {
		t.Error("an ending storage needs attention")
	}
}

func TestRetryInstallWithChangedSettings(t *testing.T) {
	h, fm := loggedIn(t, auth.RoleAdmin)
	h.server.Services = func(context.Context) ([]ServiceView, error) {
		return []ServiceView{{Name: "forgejo", Title: "Forgejo", Status: "running"}}, nil
	}
	fm.values = map[string]any{"admin_username": "Tyris Smith", "admin_email": "tyris@example.com", "signups_allowed": false}
	fm.setup = map[string]manager.HookStatus{"forgejo": {Failed: "username is invalid"}}
	_, body := h.get("/services/forgejo")
	if !strings.Contains(body, "Change what you entered") || !strings.Contains(body, `name="setting.admin_username" value="Tyris Smith"`) ||
		!strings.Contains(body, "Leave empty to keep what you typed before") {
		t.Fatalf("a failed install offers its settings:\n%s", body)
	}
	form := url.Values{"setting.admin_username": {""}, "setting.admin_email": {"tyris@example.com"}}
	if code, body := h.post("/services/forgejo/setup/retry-with", form, h.srv.URL); code != http.StatusBadRequest ||
		!strings.Contains(body, "username is required") {
		t.Errorf("an empty username: %d", code)
	}
	form.Set("setting.admin_username", "tyris")
	form.Set("setting.admin_password", "a better password")
	h.post("/services/forgejo/setup/retry-with", form, h.srv.URL)
	if !slices.Equal(fm.retriedWith, []string{"forgejo tyris a better password"}) {
		t.Errorf("retried with %v", fm.retriedWith)
	}
}

func TestHostChanges(t *testing.T) {
	h, fm := loggedIn(t, auth.RoleOwner)
	h.setSetup(&fakeSetup{p: setup.Progress{TimezoneDone: true, SSHDone: true, DomainDone: true, BackupLater: true}})
	up := &fakeUpdates{}
	up.changes.AptSources = []string{"docker.list: https://download.docker.com/linux/debian"}
	up.changes.Held = []string{"linux-image-amd64"}
	fm.updates = up
	if _, body := h.get("/partials/home"); !strings.Contains(body, "Changes Roostack didn&#39;t make: software from outside Debian, packages held back from updates") {
		t.Error("host changes need attention")
	}
	_, body := h.get("/settings/updates")
	if !strings.Contains(body, `id="host-changes"`) || !strings.Contains(body, "download.docker.com") || !strings.Contains(body, "I made these changes") {
		t.Fatalf("the updates page lists them:\n%s", body)
	}
	h.post("/settings/host-changes/known", nil, h.srv.URL)
	if !up.known {
		t.Fatal("marking them known")
	}
	if _, body := h.get("/partials/home"); strings.Contains(body, "Changes Roostack didn") {
		t.Error("known changes don't need attention")
	}
	if _, body := h.get("/settings/updates"); !strings.Contains(body, "You said these were made on purpose") {
		t.Error("the page says they're known")
	}
}

func TestStorageOfferedByAnotherServer(t *testing.T) {
	h, fm := loggedIn(t, auth.RoleOwner)
	fm.servers = []manager.Server{{ID: "n-0123456789", Name: "nuc", This: true, Controller: true}, {ID: "n-9876543210", Name: "bigdisk"}}
	_, body := h.get("/settings/storage")
	if !strings.Contains(body, `name="server"`) || !strings.Contains(body, "Address their lab reaches nuc at") {
		t.Fatalf("the offering server can be chosen:\n%s", body)
	}
	h.post("/settings/storage/server", url.Values{"server": {"n-9876543210"}}, h.srv.URL)
	if fm.guestServer != "n-9876543210" {
		t.Fatalf("server = %q", fm.guestServer)
	}
	if _, body := h.get("/settings/storage"); !strings.Contains(body, "Address their lab reaches bigdisk at") || !strings.Contains(body, "to bigdisk") {
		t.Error("the page names the server other labs reach")
	}
	fm.guests = []manager.GuestView{{Guest: store.Guest{ID: 1, Name: "Sam's lab", Joined: true}}}
	if code, body := h.post("/settings/storage/server", url.Values{"server": {"n-0123456789"}}, h.srv.URL); code != http.StatusBadRequest ||
		!strings.Contains(body, "Other labs store backups") {
		t.Errorf("can't move while a lab stores there: %d", code)
	}
}

func TestHomeShowsWhatAnApplyDoes(t *testing.T) {
	h, _ := loggedIn(t, auth.RoleOwner)
	log := h.acts().Start(activity.Apply, "Applying changes")
	log.Step("Starting Caddy: once its image has downloaded")
	if _, body := h.get("/"); !strings.Contains(body, "once its image has downloaded") {
		t.Error("the home page shows what the apply is doing")
	}
	log.Finish(nil)
	if _, body := h.get("/partials/home"); strings.Contains(body, "once its image has downloaded") {
		t.Error("a finished apply isn't shown")
	}
}

// Another server's disk is at home or away as the Owner says (SPEC.md
// §6.9): asked on the plan, and on the Servers page.
func TestBackupOnAnotherServerLocation(t *testing.T) {
	h, fm := loggedIn(t, auth.RoleOwner)
	fm.servers = []manager.Server{{ID: "n-0123456789", Name: "nuc", This: true, Controller: true}, {ID: "n-9876543210", Name: "vps"}}
	fm.destination = "server:n-9876543210"
	_, body := h.get("/backups")
	if !strings.Contains(body, "Where is nuc?") || !strings.Contains(body, "Where is vps?") || !strings.Contains(body, "at home or away?") {
		t.Fatal("the plan should ask where both servers are")
	}
	h.post("/settings/servers/n-0123456789/location", url.Values{"location": {"home"}, "back": {"/backups#plan"}}, h.srv.URL)
	if code, _ := h.post("/settings/servers/n-9876543210/location", url.Values{"location": {"moon"}}, h.srv.URL); code != http.StatusBadRequest {
		t.Errorf("unknown location: %d", code)
	}
	h.post("/settings/servers/n-9876543210/location", url.Values{"location": {"away"}}, h.srv.URL)
	_, body = h.get("/backups")
	if strings.Contains(body, "Where is") || !strings.Contains(body, "away from home") ||
		!strings.Contains(body, `<li class="pill pill-ok plan-ok">1 away from home`) {
		t.Error("vps somewhere else: the backup there is away from home")
	}
	if _, body := h.get("/servers"); !strings.Contains(body, `name="location" value="away" checked`) {
		t.Error("the Servers page shows where each server is")
	}
	// Both at home: at home.
	h.post("/settings/servers/n-9876543210/location", url.Values{"location": {"home"}}, h.srv.URL)
	if _, body := h.get("/backups"); !strings.Contains(body, "Another Roostack instance · at home") {
		t.Error("both at home")
	}
}

// A backup on the server's own disk says what it doesn't protect against.
func TestBackupOnTheSameDiskWarns(t *testing.T) {
	h, fm := loggedIn(t, auth.RoleOwner)
	fm.destination = "provider:1"
	if _, body := h.get("/backups"); strings.Contains(body, "same disk as your data") {
		t.Error("online storage isn't on the same disk")
	}
	fm.destination = "drive:system"
	if _, body := h.get("/backups"); !strings.Contains(body, "If the disk fails or ransomware gets onto the server") {
		t.Error("a backup on this server's disk should warn")
	}
}

// Each backup shows the space it takes, and what's free where that's known.
func TestBackupPlanSpace(t *testing.T) {
	h, fm := loggedIn(t, auth.RoleOwner)
	fs := &fakeSetup{p: setup.Progress{TimezoneDone: true, SSHDone: true, DomainDone: true, BackupDone: true, RecoverySaved: true}}
	h.setSetup(fs)
	fm.destination = "drive:system"
	h.node().backups = &fakeBackups{status: backup.Status{Configured: true, Progress: -1, Repository: fakeMainRepo,
		LastOK: &store.BackupRun{OK: true, Finished: time.Now(), Stored: uint64(1536 * units.MB)}}}
	_, body := h.get("/backups")
	if !strings.Contains(body, "Backups here take <strong>1.5 GB</strong> · <span>30.0 GB free on this server&#39;s disk</span>") {
		t.Errorf("space on the main backup:\n%s", body[strings.Index(body, `id="plan"`):])
	}
	// Nearly full: the card says so, starting with a capital whatever
	// the place is called.
	fs.drives = []agent.Drive{{ID: "system", Kind: "system", Name: "This server's own disk", Usable: true, Size: 100 * units.GB, Free: units.GB}}
	if _, body := h.get("/backups"); !strings.Contains(body, "Nearly full: 1.0 GB free on this server&#39;s disk. When it&#39;s full, backups here will fail.") {
		t.Errorf("a nearly full disk on the plan:\n%s", body[strings.Index(body, `id="plan"`):])
	}
}

// Settings → Servers shows each server's disk; the home page warns when
// one runs low, or when other labs were promised more than is free.
func TestServerDiskSpace(t *testing.T) {
	h, fm := loggedIn(t, auth.RoleOwner)
	fm.disk = &node.DiskSpace{Total: 100 * units.GB, Used: 40 * units.GB, Free: 55 * units.GB, Services: 12 * units.GB, Backups: 3 * units.GB, Guests: 1 * units.GB}
	_, body := h.get("/servers")
	for _, want := range []string{"<strong>55.0 GB free</strong> of 100.0 GB", "<dt>In use</dt><dd>40.0 GB</dd>",
		`class="space-reserved" data-width="5"`, "Reserved by the system</dt><dd>5.0 GB",
		"Services&#39; data</dt><dd>12.0 GB", "Backups of your lab&#39;s servers</dt><dd>3.0 GB", "Backups of other labs</dt><dd>1.0 GB",
		"The system and everything else</dt><dd>24.0 GB", "Free</dt><dd>55.0 GB",
		// Each part a coloured segment, with its swatch in the key.
		`class="space-services" data-width="12"`, `class="space-backups" data-width="3"`, `class="space-guests" data-width="1"`,
		`class="space-other" data-width="24"`, `<span class="swatch space-guests" aria-hidden="true"></span>Backups of other labs`} {
		if !strings.Contains(body, want) {
			t.Errorf("servers page missing %q", want)
		}
	}
	if _, body := h.get("/partials/home"); strings.Contains(body, "disk space") {
		t.Error("plenty of space: nothing to say")
	}
	fm.guests = []manager.GuestView{{Guest: store.Guest{ID: 1, Name: "Sam's lab", Quota: 80 * units.GB, Joined: true}, Used: 5 * units.GB}}
	if _, body := h.get("/partials/home"); !strings.Contains(body, "Other labs could fill this server&#39;s disk: they&#39;ve been promised 75.0 GB more") {
		t.Error("promised more than is free")
	}
	// 55 GB still to come of 55 GB free reaches into the 10 GB kept free.
	fm.guests[0].Quota = 60 * units.GB
	if _, body := h.get("/partials/home"); !strings.Contains(body, "Space promised to other labs is cutting into what&#39;s kept free on this server&#39;s disk") {
		t.Error("promised space reaching into the headroom")
	}
	fm.guests[0].Quota = 45 * units.GB
	if _, body := h.get("/partials/home"); strings.Contains(body, "Space promised") {
		t.Error("40 GB to come leaves the 10 GB kept free")
	}
	fm.guests = nil
	fm.disk.Free = 3 * units.GB
	if _, body := h.get("/partials/home"); !strings.Contains(body, "This server is running out of disk space: 3.0 GB free of 100.0 GB") {
		t.Error("low space should need attention")
	}
}

// A self-refreshing part answers 204 when the page already shows it.
func TestLivePartsSkipUnchanged(t *testing.T) {
	h, _ := loggedIn(t, auth.RoleOwner)
	get := func(have string) *http.Response {
		req, _ := http.NewRequest(http.MethodGet, h.srv.URL+"/partials/services", nil)
		if have != "" {
			req.Header.Set(haveHeader, have)
		}
		resp, err := h.client.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		return resp
	}
	first := get("")
	fp := first.Header.Get(fingerprintHeader)
	if first.StatusCode != http.StatusOK || fp == "" {
		t.Fatalf("first: %d, fingerprint %q", first.StatusCode, fp)
	}
	if again := get(fp); again.StatusCode != http.StatusNoContent {
		t.Errorf("unchanged: %d, want 204", again.StatusCode)
	}
	if other := get("stale"); other.StatusCode != http.StatusOK {
		t.Errorf("changed: %d, want 200", other.StatusCode)
	}
}

// While Caddy's image downloads, the Services page says so, with its log;
// once it's here, nothing is shown.
func TestCaddyImageShown(t *testing.T) {
	h, _ := loggedIn(t, auth.RoleOwner)
	if _, body := h.get("/services"); strings.Contains(body, "<h2>Roostack's web proxy</h2>") {
		t.Error("no download, no notice")
	}
	log := h.acts().Start(activity.Build, "Downloading Roostack's web proxy")
	log.Printf("Copying blob 1f3e done")
	if _, body := h.get("/services"); !strings.Contains(body, "<h2>Roostack's web proxy</h2>") || !strings.Contains(body, "Copying blob") {
		t.Error("a running download should be shown with its log")
	}
	log.Finish(nil)
	if _, body := h.get("/services"); strings.Contains(body, "<h2>Roostack's web proxy</h2>") {
		t.Error("a finished download isn't shown")
	}
}

// While a service installs, its page lists the steps (with the log), its
// address isn't a link yet, and the Services list and Home say how far
// it's got instead of offering Open; once it's done, the page reloads.
func TestInstallingShown(t *testing.T) {
	h, fm := loggedIn(t, auth.RoleOwner)
	started := time.Now().Add(-14 * time.Second)
	install := &node.InstallProgress{Log: activity.Apply, Steps: []node.InstallStep{
		{Key: "download a", Title: "Downloading the database (Postgres)", Started: started.Add(-time.Minute), Finished: started},
		{Key: "download b", Title: "Downloading Vaultwarden", Started: started},
		{Key: "start b", Title: "Starting Vaultwarden"},
	}}
	installing := true
	h.server.Services = func(context.Context) ([]ServiceView, error) {
		v := ServiceView{Name: "vaultwarden", Title: "Vaultwarden", Status: "running", URLs: []string{"https://passwords.lab.example.com"}}
		if installing {
			v.Status, v.Install = "installing", install
		}
		return []ServiceView{v}, nil
	}
	h.acts().Start(activity.Apply, "Applying changes").Printf("Copying blob sha256:0123")

	_, body := h.get("/services/vaultwarden")
	for _, want := range []string{`class="step-done"`, "Downloading the database (Postgres)", "1 min",
		`class="step-now"`, "Downloading Vaultwarden…", "for 14 s", `class="step-todo"`, "Copying blob sha256:0123",
		`<span class="address-pending">https://passwords.lab.example.com</span>`, "ready once installed"} {
		if !strings.Contains(body, want) {
			t.Errorf("service page missing %q", want)
		}
	}
	if strings.Contains(body, `href="https://passwords.lab.example.com"`) {
		t.Error("no link to the address while installing")
	}
	for _, path := range []string{"/services", "/partials/home"} {
		_, body := h.get(path)
		if !strings.Contains(body, "Step 2 of 3: downloading Vaultwarden…") || strings.Contains(body, `href="https://passwords.lab.example.com"`) {
			t.Errorf("%s: should show the step, not Open", path)
		}
	}

	// A step running for longer than usual says so, and that it's moving.
	install.Steps[1].Started = time.Now().Add(-6 * time.Minute)
	if _, body := h.get("/services/vaultwarden"); !strings.Contains(body, "Still downloading Vaultwarden, for 6 min.") {
		t.Error("a slow step should say it's still going")
	}

	// A failed download can be tried again straight away.
	install.Failed = "downloading docker.io/vaultwarden/server:1.34.3: connection reset by peer"
	_, body = h.get("/services/vaultwarden")
	if !strings.Contains(body, "Installing Vaultwarden didn't finish:</strong> downloading docker.io/vaultwarden/server:1.34.3") ||
		!strings.Contains(body, `action="/services/vaultwarden/setup/retry"><button type="submit">Try again</button>`) {
		t.Error("a failed install should offer Try again")
	}
	if code, _ := h.post("/services/vaultwarden/setup/retry", url.Values{}, h.srv.URL); code >= 400 || !slices.Equal(fm.retried, []string{"vaultwarden"}) {
		t.Errorf("try again: %d %v", code, fm.retried)
	}
	install.Failed = ""

	// Done: the step list's next poll reloads the page.
	installing = false
	req, _ := http.NewRequest("GET", h.srv.URL+"/services/vaultwarden?installing=1", nil)
	req.Header.Set("HX-Request", "true")
	resp, err := h.client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.Header.Get("HX-Refresh") != "true" {
		t.Error("a finished install should reload the page")
	}
}

// While a server counts what uses its disk, the disk block says so and
// refreshes itself; once counted, it shows the sizes and stops.
func TestDiskSpaceWhileCounting(t *testing.T) {
	h, fm := loggedIn(t, auth.RoleOwner)
	fm.disk = &node.DiskSpace{Total: 100 * units.GB, Used: 40 * units.GB, Free: 55 * units.GB, Services: -1, Backups: -1, Guests: -1, Counting: true}
	_, body := h.get("/servers")
	if !strings.Contains(body, `hx-get="/settings/servers/n-0123456789/disk"`) || !strings.Contains(body, "counting…") {
		t.Errorf("counting: %s", body[strings.Index(body, "Disk"):][:1500])
	}
	fm.disk.Services, fm.disk.Backups, fm.disk.Guests, fm.disk.Counting = 12*units.GB, 3*units.GB, 0, false
	code, part := h.get("/settings/servers/n-0123456789/disk")
	if code != http.StatusOK || !strings.Contains(part, "12.0 GB") || strings.Contains(part, "hx-get") {
		t.Errorf("counted: %d %s", code, part)
	}
	if code, _ := h.get("/settings/servers/n-nope/disk"); code != http.StatusNotFound {
		t.Errorf("unknown server: %d", code)
	}
}

// A server with more than one disk shows each, named, with the parts on
// it; a nearly full one is named in its warning.
func TestServerDisks(t *testing.T) {
	h, fm := loggedIn(t, auth.RoleOwner)
	fm.disk = &node.DiskSpace{Total: 100 * units.GB, Used: 40 * units.GB, Free: 55 * units.GB, Services: 12 * units.GB, Backups: 3 * units.GB}
	fm.disks = []node.DiskSpace{
		{Kind: node.DiskMedia, Mount: "/srv/roostack/media", Total: 2000 * units.GB, Used: 800 * units.GB, Free: 1200 * units.GB, Services: 790 * units.GB},
		{Kind: node.DiskBackup, Name: "USB drive BACKUP", Mount: "/media/backup", Total: 500 * units.GB, Used: 490 * units.GB, Free: 10 * units.GB, Backups: 480 * units.GB},
	}
	_, body := h.get("/servers")
	for _, want := range []string{"Disks</dt>", "<strong>System disk</strong>", "<strong>Media disk</strong>", "mounted at <code>/srv/roostack/media</code>",
		"<strong>USB drive BACKUP</strong>", "Services&#39; data</dt><dd>790.0 GB", "Everything else</dt><dd>10.0 GB",
		"This server&#39;s USB drive BACKUP is running out of disk space: 10.0 GB free of 500.0 GB"} {
		if !strings.Contains(body, want) {
			t.Errorf("servers page missing %q", want)
		}
	}
	if _, body := h.get("/partials/home"); !strings.Contains(body, "This server&#39;s USB drive BACKUP is running out") {
		t.Error("the full drive needs attention")
	}
}

// Home shows the lab's memory and CPU, and Servers each server's
// (docs/DESIGN.md "Layout"); a server that can't say is unknown there.
func TestHomeUsage(t *testing.T) {
	h, fm := loggedIn(t, auth.RoleOwner)
	_, body := h.get("/partials/home")
	if strings.Contains(body, `figure-label">Memory`) {
		t.Error("no figures from a server that can't say")
	}
	fm.usage = &node.Usage{Memory: node.MemoryInfo{Total: 8 * units.GB, Available: 5 * units.GB}, CPUs: 4, CPUBusy: 12}
	_, body = h.get("/partials/home")
	for _, want := range []string{`figure-label">Memory`, "3.0 GB <small>of 8.0 GB used", "5.0 GB free",
		`figure-label">CPU`, "12% <small>busy", "Across 4 processors"} {
		if !strings.Contains(body, want) {
			t.Errorf("home missing %q", want)
		}
	}
	// Servers has each server's.
	_, body = h.get("/servers")
	for _, want := range []string{`title="37% in memory"`, "3.0 GB of 8.0 GB</small>", `title="12% busy"`, "12% of 4 processors"} {
		if !strings.Contains(body, want) {
			t.Errorf("servers missing %q", want)
		}
	}
	// Programs holding more than the server has, the rest in swap.
	fm.usage = &node.Usage{Memory: node.MemoryInfo{Total: 2 * units.GB, Available: units.GB, Swapped: 3 * units.GB / 2}, CPUs: 1, CPUBusy: 5}
	if _, body = h.get("/partials/home"); !strings.Contains(body, "Programs need more than it has: 1.5 GB is on disk (swap)") {
		t.Error("home doesn't say programs need more than the server has")
	}
	if _, body = h.get("/servers"); !strings.Contains(body, "1.0 GB of 2.0 GB, 1.5 GB in swap</small>") || !strings.Contains(body, `class="meter-swap"`) {
		t.Error("servers don't show swap")
	}
	fm.usage = &node.Usage{Memory: node.MemoryInfo{Total: 8 * units.GB, Available: units.GB / 2}, CPUs: 1, CPUBusy: 95}
	_, body = h.get("/partials/home")
	for _, want := range []string{"Nearly all in use", "Very busy"} {
		if !strings.Contains(body, want) {
			t.Errorf("a busy server: home missing %q", want)
		}
	}
	if _, body = h.get("/servers"); !strings.Contains(body, "meter meter-warning") || !strings.Contains(body, "95% of 1 processor") {
		t.Error("a busy server: no warning on Servers")
	}
}

// Before the lab has an address, services say so and can't go public
// (SPEC.md §6.6).
func TestServicesWithoutAddress(t *testing.T) {
	h, _ := loggedIn(t, auth.RoleOwner)
	h.server.Domain = ""
	h.server.Services = func(context.Context) ([]ServiceView, error) {
		return []ServiceView{{Name: "vaultwarden", Title: "Vaultwarden", Status: "running", NoAddress: true}}, nil
	}
	for _, path := range []string{"/partials/home", "/services", "/services/vaultwarden"} {
		_, body := h.get(path)
		if !strings.Contains(body, "Waiting for an address") || !strings.Contains(body, `href="/setup/domain">Give your lab an address`) {
			t.Errorf("%s should say the service waits for an address", path)
		}
	}
	if _, body := h.get("/services/vaultwarden"); strings.Contains(body, "Make public") || strings.Contains(body, "Reachable from") {
		t.Error("nothing to make public without an address")
	}
	resp, err := h.client.Get(h.srv.URL + "/services/vaultwarden/public/web")
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.Request.URL.Path != "/services/vaultwarden" {
		t.Errorf("public access without an address: %s", resp.Request.URL.Path)
	}
}

// A package's about.notice, what to know before installing it, is an
// amber notice on the install page and in the service page's About card
// (SPEC.md §8.3.6, "What to know before installing").
func TestPackageNotice(t *testing.T) {
	h, fm := loggedIn(t, auth.RoleAdmin)
	want := `<p class="notice notice-warn" role="status">
  Its web app will send usage data to its makers from each person&#39;s browser.</p>`
	for _, path := range []string{"/install/immich", "/services/vaultwarden"} {
		if _, body := h.get(path); strings.Contains(body, "notice-warn") && strings.Contains(body, "usage data") {
			t.Errorf("%s: a notice without one in the package", path)
		}
	}
	fm.notices = map[string]string{"immich": "Its web app will send usage data to its makers from each person's browser.",
		"vaultwarden": "Its web app will send usage data to its makers from each person's browser."}
	if _, body := h.get("/install/immich"); !strings.Contains(body, want) {
		t.Errorf("install page without the notice:\n%s", body)
	}
	_, body := h.get("/services/vaultwarden")
	if i, j := strings.Index(body, "About Vaultwarden"), strings.Index(body, want); i < 0 || j < i {
		t.Errorf("service page without the notice in its About card:\n%s", body)
	}
}

// Before installing, the page says what the service would set up, from its
// package and the form as it stands, and credits its project (SPEC.md
// §8.3.4, §8.3.6).
func TestInstallSummary(t *testing.T) {
	h, fm := loggedIn(t, auth.RoleAdmin)

	_, body := h.get("/install/immich")
	for _, want := range []string{
		"What Immich sets up", "Your photos and videos, and its database: <strong>backed up</strong>",
		"Not backed up, as Immich makes them again: converted videos, smart search models and thumbnails.",
		"photos.lab.example.com", "About 2.8 GB", "graphics chip", // machine learning and the GPU are on
		`<code>machine-learning</code>: 1.5 GB`, `<code>cache</code> (Redis database): 50.0 MB`,
		`<code>/srv/roostack/media/immich/library</code>: backed up`,
		`href="/install/immich/package.yaml"`, "<code>roostack-immich-server.container</code>", "<code>immich.caddy</code>", "In <code>/var/lib/roostack/caddy/sites</code>",
		// The project's credit.
		`<img src="/install/immich/icon.png"`, "Made by a full-time team backed by FUTO.",
		`href="https://spdx.org/licenses/AGPL-3.0-only.html"`, "AGPL-3.0 licence", `href="https://buy.immich.app"`,
		`hx-post="/install/immich/summary"`, `hx-params="*"`,
	} {
		if !strings.Contains(body, want) {
			t.Errorf("install page is missing %q", want)
		}
	}
	// The first summary is for the form's own defaults.
	if req := fm.summaries[len(fm.summaries)-1]; req.Subdomain != "photos" || req.Settings["machine_learning"] != "on" {
		t.Errorf("first summary for %+v", req)
	}

	// It compares the memory with what's free on the server, and warns
	// (only) when it won't fit.
	if !strings.Contains(body, "This server (nuc) has 8.0 GB, and 3.6 GB is free right now.") ||
		!strings.Contains(body, "Services already on it expect 50.0 MB, and all of them together may use 7.4 GB, so the rest stays for the system and Roostack.") ||
		strings.Contains(body, "needs about") || strings.Contains(body, "would together need") {
		t.Error("install page: the server's memory, without a warning, is missing")
	}
	fm.serverMemory = manager.ServerMemory{Name: "pi", Servers: 2, Total: 4_000_000_000, Available: 1_900_000_000}
	_, body = h.get("/install/immich")
	if !strings.Contains(body, "pi has 4.0 GB, and 1.9 GB is free right now.") ||
		!strings.Contains(body, "Immich needs about 2.8 GB of memory, but only 1.9 GB is free on pi, so it may be slow or stop working. Run it on another server or free some memory first.") ||
		!strings.Contains(body, `<button type="submit">Install</button>`) {
		t.Error("install page: the warning when it won't fit is missing")
	}
	// What every service on the server expects, the new one included,
	// against what they may use together: a warning of its own, even with
	// enough free right now, and both together.
	fm.serverMemory = manager.ServerMemory{Name: "pi", Servers: 2, Total: 4_000_000_000, Available: 3_500_000_000, Expected: 1_000_000_000}
	if _, body = h.get("/install/immich"); !strings.Contains(body, "With Immich, the services on pi would together need about 3.8 GB of memory, more than the 3.4 GB it can give them. There&#39;s enough free right now, but they&#39;ll be slow when several are busy at once.") ||
		strings.Contains(body, "needs about") {
		t.Error("install page: the warning when the services together would need too much is missing")
	}
	fm.serverMemory.Available = 1_900_000_000
	if _, body = h.get("/install/immich"); !strings.Contains(body, "Immich needs about 2.8 GB of memory, but only 1.9 GB is free on pi. The services there would then need about 3.8 GB together, more than the 3.4 GB it can give them, so they may be slow or stop working.") {
		t.Error("install page: both warnings together are missing")
	}
	fm.serverMemory = manager.ServerMemory{Name: "pi", Servers: 2}
	if _, body = h.get("/install/immich"); !strings.Contains(body, "pi didn't say how much memory is free.") || strings.Contains(body, "needs about") {
		t.Error("install page: a server that doesn't say its memory")
	}
	fm.serverMemory = manager.ServerMemory{}

	// Its config files, with their secrets as placeholders (SPEC.md §8.1).
	_, body = h.post("/install/pingvin-share-x/summary", url.Values{"subdomain": {"share"}, "title": {"Pingvin Share X"},
		"setting.admin_email": {"me@example.com"}}, h.srv.URL)
	for _, want := range []string{`id="install-config-config"`, "<code>config.yaml</code>: Pingvin Share X&#39;s settings",
		"In <code>/srv/roostack/services/pingvin-share-x/config</code>. Roostack will fill in each ‹secret› as it writes the file.",
		"password: ‹secret: Your password, until setup has finished›"} {
		if !strings.Contains(body, want) {
			t.Errorf("install page is missing %q", want)
		}
	}

	// Data from before on the server: the page says it's used.
	if strings.Contains(body, "data from before") {
		t.Error("data from before, with none")
	}
	fm.leftData = []string{"/srv/roostack/services/immich", "/srv/roostack/media/immich"}
	if _, body = h.get("/install/immich"); !strings.Contains(body, "<strong>Immich's data from before is still on nuc</strong>") ||
		!strings.Contains(body, "In <code>/srv/roostack/services/immich</code> and <code>/srv/roostack/media/immich</code>.") {
		t.Error("install page: data from before isn't said")
	}
	// Forgejo's administrator may then be left empty (it keeps its own).
	_, body = h.get("/install/forgejo")
	field, _, _ := strings.Cut(body[strings.Index(body, `name="setting.admin_username"`):], ">")
	if !strings.Contains(body, "With its data from before, leave these empty: Forgejo will keep what it has") || strings.Contains(field, "required") {
		t.Errorf("install page over data from before: the administrator is still asked for (%s)", field)
	}
	fm.leftData = nil
	_, body = h.get("/install/forgejo")
	field, _, _ = strings.Cut(body[strings.Index(body, `name="setting.admin_username"`):], ">")
	if strings.Contains(body, "With its data from before") || !strings.Contains(field, "required") {
		t.Error("install page, afresh: the administrator should be required")
	}

	// As the form changes, the summary follows: no machine learning, less
	// memory, and its container isn't written.
	code, body := h.post("/install/immich/summary", url.Values{"subdomain": {"pics"}, "title": {"Immich"}}, h.srv.URL)
	if code != http.StatusOK || !strings.Contains(body, "About 1.2 GB") || !strings.Contains(body, "pics.lab.example.com") ||
		strings.Contains(body, "<code>machine-learning</code>") || strings.Contains(body, "roostack-immich-machine-learning.container") ||
		strings.Contains(body, "graphics chip") || strings.Contains(body, "<html") {
		t.Errorf("summary after a change: %d\n%s", code, body)
	}
	code, body = h.post("/install/immich/summary", url.Values{"name_suffix": {"bad"}}, h.srv.URL)
	if code != http.StatusOK || !strings.Contains(body, "It can't be worked out yet: Choose another name.") {
		t.Errorf("summary of a form with a mistake: %d\n%s", code, body)
	}
	if code, _ := h.post("/install/nope/summary", nil, h.srv.URL); code != http.StatusNotFound {
		t.Errorf("unknown package's summary: %d", code)
	}

	// Forgejo's passwords aren't sent for the summary; its SSH port is
	// off until it's turned on.
	_, body = h.get("/install/forgejo")
	for _, want := range []string{`hx-params="not setting.admin_password"`, "Git over SSH, port 2222",
		"Off until you turn it on, on its page; your home network only", "GPL-3.0 or later licence"} {
		if !strings.Contains(body, want) {
			t.Errorf("forgejo's install page is missing %q", want)
		}
	}

	resp, err := h.client.Get(h.srv.URL + "/install/vaultwarden/package.yaml")
	if err != nil {
		t.Fatal(err)
	}
	data, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.Header.Get("Content-Type") != "text/plain; charset=utf-8" || !strings.Contains(string(data), "name: vaultwarden") {
		t.Errorf("package file: %s", resp.Header.Get("Content-Type"))
	}
	resp, err = h.client.Get(h.srv.URL + "/install/vaultwarden/icon.png")
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK || resp.Header.Get("Content-Type") != "image/png" {
		t.Errorf("icon: %d %s", resp.StatusCode, resp.Header.Get("Content-Type"))
	}
	if code, _ := h.get("/install/nope/package.yaml"); code != http.StatusNotFound {
		t.Errorf("unknown package's file: %d", code)
	}

	// Only people who manage services see any of it.
	m, _ := loggedIn(t, auth.RoleMember)
	m.toAccount(http.MethodGet, "/install/immich/package.yaml")
}

func TestListText(t *testing.T) {
	for _, tc := range []struct {
		items []string
		lower bool
		want  string
	}{
		{nil, false, ""},
		{[]string{"Data"}, true, "data"},
		{[]string{"Thumbnails", "Converted videos", "Smart search models"}, true, "thumbnails, converted videos and smart search models"},
		{[]string{"Your photos and videos", "its database"}, false, "Your photos and videos, and its database"},
		{[]string{"Notes", "PostgreSQL dumps"}, false, "Notes and PostgreSQL dumps"},
		{[]string{"Seafile's logs", "Thumbnails"}, true, "Seafile's logs and thumbnails"},
	} {
		if got := listText(tc.items, tc.lower, "Seafile"); got != tc.want {
			t.Errorf("listText(%q, %t) = %q, want %q", tc.items, tc.lower, got, tc.want)
		}
	}
}

// Listing the lab's services asks every server, so only the pages that
// show them ask: Settings' pages don't, a page under Services asks once
// for the sidebar, and a service's page once for itself and the sidebar.
func TestServicesAskedForOnlyWhereShown(t *testing.T) {
	h, _ := loggedIn(t, auth.RoleOwner)
	h.setSetup(&fakeSetup{p: allDone})
	list, asked := h.server.Services, 0
	h.server.Services = func(ctx context.Context) ([]ServiceView, error) { asked++; return list(ctx) }
	for path, want := range map[string]int{"/settings/lab": 0, "/settings/updates": 0, "/services/vaultwarden/move": 1, "/services/vaultwarden": 1} {
		asked = 0
		if code, _ := h.get(path); code != http.StatusOK || asked != want {
			t.Errorf("%s: %d, asked for the services %d times, want %d", path, code, asked, want)
		}
	}
	// A page that doesn't show them works when they can't be listed.
	h.server.Services = func(context.Context) ([]ServiceView, error) { return nil, errors.New("a server didn't answer") }
	if code, _ := h.get("/settings/lab"); code != http.StatusOK {
		t.Errorf("Settings → Name and look without the services: %d", code)
	}
}

// Data left by removed services (SPEC.md §8.1): Services lists it once
// there is some, by what the store noted or by its folder's name; Install
// again fills in its name, title and server; Owners delete it, ticking
// that they understand; removing a service notes what it was, and can
// delete its data too.
func TestRemovedServicesData(t *testing.T) {
	h, fm := loggedIn(t, auth.RoleOwner)
	h.confirmed(t) // asked again, and right (confirmIt): see TestStepUpActions
	ctx := context.Background()
	if _, body := h.get("/services"); strings.Contains(body, "Removed, data kept") {
		t.Error("the view is offered with nothing removed")
	}
	fm.left = []node.LeftService{
		{Name: "vaultwarden-2", Dirs: []string{"/srv/roostack/services/vaultwarden-2"}, Size: 2400 * units.MB},
		{Name: "seafile", Dirs: []string{"/srv/roostack/services/seafile", "/srv/roostack/media/seafile"}, Size: -1},
	}
	h.store.RecordRemoved(ctx, store.RemovedService{Server: "n-0123456789", Name: "vaultwarden-2", Package: "vaultwarden", Title: "Passwords",
		Version: "1.34.0-roostack.2", At: time.Date(2026, 11, 2, 9, 0, 0, 0, time.Local), By: "sam"})
	if _, body := h.get("/services"); !strings.Contains(body, "Removed, data kept · 2") {
		t.Error("Services doesn't offer the removed view")
	}
	_, body := h.get("/services?removed=1")
	for _, want := range []string{"Passwords<small>vaultwarden 1.34.0</small>", "2 November 2026, by sam", "2.4 GB", "<code>seafile</code>",
		"Roostack has no record of what this was", "Counting…", `href="/install/vaultwarden?host=n-0123456789&amp;name=vaultwarden-2&amp;title=Passwords"`,
		`data-dialog="delete-n-0123456789-seafile"`, `action="/services/removed/n-0123456789/seafile/delete"`} {
		if !strings.Contains(body, want) {
			t.Errorf("the removed view lacks %q", want)
		}
	}
	if _, body := h.get("/services?removed=1&delete=delete-n-0123456789-seafile"); !strings.Contains(body, `id="delete-n-0123456789-seafile" aria-labelledby="delete-n-0123456789-seafile-title" open>`) ||
		!strings.Contains(body, "No backup has it.") {
		t.Error("?delete= doesn't open the dialog, with what the backups have")
	}
	// Installing it again starts from its name, title and server.
	if _, body := h.get("/install/vaultwarden?name=vaultwarden-2&title=Passwords&host=n-0123456789"); !strings.Contains(body, `name="name_suffix" value="2"`) ||
		!strings.Contains(body, `name="title" value="Passwords"`) {
		t.Error("Install again doesn't fill in its name and title")
	}
	// Deleting needs the tick.
	h.post("/services/removed/n-0123456789/vaultwarden-2/delete", url.Values{}, h.srv.URL)
	if fm.wasDeleted("vaultwarden-2") {
		t.Fatal("deleted without the tick")
	}
	_, body = h.post("/services/removed/n-0123456789/vaultwarden-2/delete", url.Values{"sure": {"on"}}, h.srv.URL)
	if !fm.wasDeleted("vaultwarden-2") || !strings.Contains(body, "Deleted vaultwarden-2&#39;s data.") {
		t.Errorf("deleted %v", fm.deletedLeft)
	}
	if recs, _ := h.store.RemovedServices(ctx); len(recs) != 0 {
		t.Errorf("its record is still there: %+v", recs)
	}

	// Removing a service notes what it was; with the tick, its data goes
	// once it's off its server.
	fm.left = append(fm.left, node.LeftService{Name: "vaultwarden", Dirs: []string{"/srv/roostack/services/vaultwarden"}, Size: 10})
	if _, body := h.get("/services/vaultwarden/remove"); !strings.Contains(body, `name="delete_data"`) {
		t.Error("the Remove page doesn't offer deleting its data")
	}
	h.post("/services/vaultwarden/remove", url.Values{}, h.srv.URL)
	recs, _ := h.store.RemovedServices(ctx)
	if len(recs) != 1 || recs[0].Package != "vaultwarden" || recs[0].Title != "Vaultwarden" || recs[0].By != "u" {
		t.Errorf("removal noted as %+v", recs)
	}
	h.post("/services/vaultwarden/remove", url.Values{"delete_data": {"on"}}, h.srv.URL)
	deadline := time.Now().Add(5 * time.Second)
	for !fm.wasDeleted("vaultwarden") && time.Now().Before(deadline) {
		time.Sleep(20 * time.Millisecond)
	}
	if !fm.wasDeleted("vaultwarden") {
		t.Error("its data wasn't deleted after removing it")
	}
}

// Who can sign in to a service is kept when it's removed, as its data is,
// and forgotten with its data, unless a service of that name is installed
// or another server still has data of one (SPEC.md §5.2).
func TestRemovedServiceAccess(t *testing.T) {
	h, fm := loggedIn(t, auth.RoleOwner)
	h.confirmed(t)
	ctx := context.Background()
	chosen := func(name string) bool {
		a, err := h.store.ServiceAccess(ctx, name)
		if err != nil {
			t.Fatal(err)
		}
		return a.Chosen
	}
	for _, name := range []string{"vaultwarden", "mealie", "forgejo"} {
		h.store.SetServiceAccess(ctx, name, store.Access{Chosen: true})
		fm.left = append(fm.left, node.LeftService{Name: name})
	}
	h.post("/services/vaultwarden/remove", url.Values{}, h.srv.URL)
	if !chosen("vaultwarden") {
		t.Error("removing a service with its data kept forgot who can sign in")
	}
	h.store.RecordRemoved(ctx, store.RemovedService{Server: "n-aaaaaaaaaa", Name: "forgejo", Package: "forgejo", At: time.Now()})
	for name, want := range map[string]bool{
		"vaultwarden": true, // still listed as installed
		"forgejo":     true, // its data is on another server too
		"mealie":      false,
	} {
		h.post("/services/removed/n-0123456789/"+name+"/delete", url.Values{"sure": {"on"}}, h.srv.URL)
		if !fm.wasDeleted(name) || chosen(name) != want {
			t.Errorf("%s: deleted %v, still chosen %v, want %v", name, fm.wasDeleted(name), chosen(name), want)
		}
	}
}

// A server's Clean up page (SPEC.md §6.7, "Cleaning up"): old versions of
// services by what they were, Roostack's own leftovers, links to removed
// services' data and kept copies, deleting what's chosen, and the nightly
// clean-up's switch. Servers links to it.
func TestCleanUpPage(t *testing.T) {
	h, fm := loggedIn(t, auth.RoleOwner)
	day := time.Date(2026, 10, 21, 9, 0, 0, 0, time.Local)
	fm.cleanUp = &fakeCleanUp{report: node.CleanUpReport{AutoClean: true,
		Old: []node.ImageInfo{
			{ID: "sha256:a", Names: []string{"docker.io/vaultwarden/server:1.33.0"}, Size: 300 * units.MB, Kind: node.ImageService, Service: "vaultwarden", Version: "1.33.0-roostack.1", LastUsed: day},
			{ID: "sha256:b", Names: []string{"docker.io/library/nginx:1"}, Size: 50 * units.MB, Kind: node.ImageService},
			{ID: "sha256:c", Size: 96 * units.MB, Kind: node.ImageOwn},
		},
		Kept: []node.ImageInfo{{ID: "sha256:k", Kind: node.ImageService, Service: "vaultwarden", Version: "1.34.0-roostack.1", KeptUntil: day.AddDate(0, 0, 20)}},
	}}
	if _, body := h.get("/servers"); !strings.Contains(body, `href="/settings/servers/n-0123456789/clean-up">Clean up nuc…`) {
		t.Error("Servers doesn't link to cleaning up")
	}
	_, body := h.get("/settings/servers/n-0123456789/clean-up")
	for _, want := range []string{"<h1>Clean up nuc</h1>", "Vaultwarden 1.33.0", "Vaultwarden, until 21 October 2026", "300.0 MB",
		"docker.io/library/nginx", "Not known", "Kept in case Roostack has to undo an update, so not listed: Vaultwarden 1.34.0 until 10 November 2026",
		"Delete them · 96.0 MB", `name="on" checked`, `<a href="/servers">Servers</a><a href="/servers#server-n-0123456789">nuc</a>`} {
		if !strings.Contains(body, want) {
			t.Errorf("Clean up lacks %q", want)
		}
	}
	_, body = h.post("/settings/servers/n-0123456789/clean-up/remove", url.Values{"id": {"sha256:a", "sha256:k"}}, h.srv.URL)
	if !slices.Equal(fm.cleanUp.removed, []string{"sha256:a"}) || !strings.Contains(body, "Deleted 1 image, freeing up to 300.0 MB.") {
		t.Errorf("removed %v", fm.cleanUp.removed)
	}
	h.post("/settings/servers/n-0123456789/clean-up/auto", url.Values{}, h.srv.URL)
	if fm.cleanUp.report.AutoClean {
		t.Error("the nightly clean-up is still on")
	}
}

// Turning a service off for a while (SPEC.md §6.3.5): its page offers it,
// and once it's off says who and when, with Turn it on in place of Open;
// it's "Off" everywhere, not a problem, and Members see it's off.
func TestTurnServiceOff(t *testing.T) {
	h, fm := loggedIn(t, auth.RoleAdmin)
	_, body := h.get("/services/vaultwarden")
	if !strings.Contains(body, "Turn it off for a while") || !strings.Contains(body, `action="/services/vaultwarden/off"`) {
		t.Fatal("the service page doesn't offer turning it off")
	}
	h.post("/services/vaultwarden/off", url.Values{}, h.srv.URL)
	if !slices.Equal(fm.offs, []string{"vaultwarden off by u"}) {
		t.Errorf("turned off: %v", fm.offs)
	}

	since := time.Now().Add(-time.Hour)
	h.server.Services = func(context.Context) ([]ServiceView, error) {
		return []ServiceView{{Name: "vaultwarden", Title: "Vaultwarden", Package: "vaultwarden", Status: StatusOff, URLs: []string{"https://vault.lab.example.com"},
			Off: &config.Pause{Since: since, By: "sam"}}}, nil
	}
	_, body = h.get("/services/vaultwarden")
	for _, want := range []string{"Vaultwarden is turned off.", "sam turned it off", `action="/services/vaultwarden/on"`, `class="status status-off">Off`} {
		if !strings.Contains(body, want) {
			t.Errorf("the page of a service turned off lacks %q", want)
		}
	}
	if strings.Contains(body, "Open Vaultwarden") || strings.Contains(body, "Turn it off for a while") {
		t.Error("a service turned off offers Open, or turning it off")
	}
	h.post("/services/vaultwarden/on", url.Values{}, h.srv.URL)
	if !slices.Contains(fm.offs, "vaultwarden on by u") {
		t.Errorf("turned on: %v", fm.offs)
	}
	if _, body := h.get("/partials/home"); !strings.Contains(body, "1 turned off") || strings.Contains(body, "not running") {
		t.Error("Home counts a service turned off as a problem")
	}
	member, _ := loggedIn(t, auth.RoleMember)
	member.server.Services = h.server.Services
	if _, body := member.get(acctPagesServices); !strings.Contains(body, "Turned off for now") {
		t.Error("Members aren't told it's turned off")
	}
}

// TestHomeFrameFirst: Home's frame comes at once, its live part loading
// straight after, so a slow server doesn't leave the page blank.
func TestHomeFrameFirst(t *testing.T) {
	h, _ := loggedIn(t, auth.RoleOwner)
	_, body := h.get("/")
	if !strings.Contains(body, `hx-trigger="load, every 10s`) || !strings.Contains(body, "Checking your services and servers") ||
		strings.Contains(body, "Everything&#39;s working") {
		t.Errorf("frame:\n%s", body)
	}
	if _, live := h.get("/partials/home"); !strings.Contains(live, `<h2>Services</h2>`) || strings.Contains(live, "Checking your services") {
		t.Error("the live part isn't the whole of it")
	}
}

// Removing a service that's being moved says so on the page.
func TestRemoveWhileBusy(t *testing.T) {
	h, fm := loggedIn(t, auth.RoleOwner)
	h.confirmed(t) // asked again, and right (confirmIt)
	fm.removeErr = usererr.New("Vaultwarden is being moved to nuc, so try again once that's done.")
	code, body := h.post("/services/vaultwarden/remove", url.Values{"confirm": {"on"}}, h.srv.URL)
	if code != http.StatusConflict || !strings.Contains(body, "Vaultwarden is being moved to nuc, so try again once that&#39;s done.") {
		t.Errorf("%d:\n%s", code, body)
	}
}
