package web

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"testing"

	"roostack.cloud/roostack/authkit"
	"roostack.cloud/roostack/internal/auth"
	"roostack.cloud/roostack/internal/osupdate"
	"roostack.cloud/roostack/internal/setup"
	"roostack.cloud/roostack/internal/store"
)

func TestUsersPage(t *testing.T) {
	h, _ := loggedIn(t, auth.RoleOwner)
	h.setSetup(&fakeSetup{p: setup.Progress{TimezoneDone: true, SSHDone: true, DomainDone: true, BackupLater: true}})
	ctx := context.Background()

	if _, body := h.get("/settings"); !strings.Contains(body, `href="/settings/people"`) || !strings.Contains(body, "1 person can sign in") {
		t.Error("settings should link to People")
	}

	// Add someone: a temporary password is shown once.
	for _, bad := range []string{"", "a b", "<script>", strings.Repeat("x", 33)} {
		if code, _ := h.post("/users", url.Values{"username": {bad}, "role": {"member"}}, h.srv.URL); code != http.StatusBadRequest {
			t.Errorf("username %q accepted", bad)
		}
	}
	code, body := h.post("/users", url.Values{"username": {"dad"}, "role": {"admin"}}, h.srv.URL)
	m := regexp.MustCompile(`<code class="secret">([^<]+)</code>`).FindStringSubmatch(body)
	if code != http.StatusOK || m == nil || !strings.Contains(body, "dad can now sign in") {
		t.Fatalf("add: %d", code)
	}
	dad, _ := h.store.UserByUsername(ctx, "dad")
	if dad.Role != auth.RoleAdmin || !dad.MustChangePassword {
		t.Errorf("dad = %+v", dad)
	}
	if ok, _ := authkit.VerifyPassword(dad.PasswordHash, m[1]); !ok {
		t.Error("the shown password doesn't work")
	}
	if code, _ := h.post("/users", url.Values{"username": {"Dad"}, "role": {"member"}}, h.srv.URL); code != http.StatusBadRequest {
		t.Error("duplicate username accepted")
	}

	// Change a role, reset password and 2FA.
	path := fmt.Sprintf("/users/%d/", dad.ID)
	h.post(path+"role", url.Values{"role": {"member"}}, h.srv.URL)
	h.store.SetTOTP(ctx, dad.ID, "SECRET", 1)
	h.post(path+"reset-2fa", nil, h.srv.URL)
	_, body = h.post(path+"reset-password", nil, h.srv.URL)
	if dad, _ = h.store.UserByID(ctx, dad.ID); dad.Role != auth.RoleMember || dad.TOTPSecret != "" ||
		!strings.Contains(body, "New password for dad") {
		t.Errorf("after changes: %+v", dad)
	}

	// Not on yourself, and the last Owner stays.
	me, _ := h.store.UserByUsername(ctx, "u")
	if code, body := h.post(fmt.Sprintf("/users/%d/role", me.ID), url.Values{"role": {"member"}}, h.srv.URL); code != http.StatusBadRequest ||
		!strings.Contains(body, "can&#39;t change your own account") {
		t.Errorf("changing own role: %d", code)
	}
	if u, _ := h.store.UserByID(ctx, me.ID); u.Role != auth.RoleOwner {
		t.Error("own role changed")
	}

	// Remove.
	h.post(path+"remove", nil, h.srv.URL)
	if _, err := h.store.UserByID(ctx, dad.ID); err != store.ErrNotFound {
		t.Errorf("dad not removed: %v", err)
	}

	// Admins can't manage people.
	ha, _ := loggedIn(t, auth.RoleAdmin)
	if code, _ := ha.get("/users"); code != http.StatusForbidden {
		t.Errorf("admin users page: %d", code)
	}
}

func TestQRSVG(t *testing.T) {
	svg, err := qrSVG("otpauth://totp/Roostack:mum?secret=ABC&issuer=Roostack")
	if err != nil || !strings.HasPrefix(string(svg), `<svg class="qr"`) || !strings.Contains(string(svg), `fill="#fff"`) {
		t.Errorf("svg = %.80s, %v", svg, err)
	}
}

func TestSettingsOverview(t *testing.T) {
	h, _ := loggedIn(t, auth.RoleOwner)
	h.setSetup(&fakeSetup{ssh: "lan", p: setup.Progress{TimezoneDone: true, SSHDone: true, DomainDone: true, BackupLater: true}})
	h.server.Domain = "lab.example.com"
	h.node().updates = &fakeUpdates{restart: osupdate.RestartStatus{Needed: true}}

	_, body := h.get("/settings")
	for _, want := range []string{"People and access", "This server", `href="/settings/remote-access"`,
		"SSH from your home network only", `class="dot dot-ok"`, "lab.example.com", fmt.Sprintf("Restarting around 04:%02d", restartMinute("n-0123456789"))} {
		if !strings.Contains(body, want) {
			t.Errorf("overview missing %q", want)
		}
	}
	// In Settings the sidebar lists every settings page under Settings,
	// the current one marked and Settings marked as its main area; on the
	// overview, Settings is the page; elsewhere it lists none.
	for _, path := range []string{"/settings/updates", "/settings/people", "/settings/domain", "/settings/history",
		"/settings/remote-access", "/settings/time-zone", "/settings/home-network"} {
		code, body := h.get(path)
		if code != http.StatusOK || !strings.Contains(body, `<a class="nav-sub" href="`+path+`" aria-current="page">`) ||
			!strings.Contains(body, `<a class="nav-sub" href="/settings/storage">`) ||
			!strings.Contains(body, `<a class="nav-item" href="/settings" aria-current="true">`) {
			t.Errorf("%s: %d, want every settings page under Settings with its own marked", path, code)
		}
	}
	if !strings.Contains(body, `<a class="nav-item" href="/settings" aria-current="page">`) || !strings.Contains(body, `<a class="nav-sub" href="/settings/people">`) {
		t.Error("on the overview, Settings should be the page, with every settings page under it")
	}
	if _, body := h.get("/services"); strings.Contains(body, `href="/settings/people"`) ||
		!strings.Contains(body, `<a class="nav-item" href="/settings">`) || strings.Contains(body, "All settings") {
		t.Error("outside Settings, the sidebar should show Settings alone")
	}
	// The first-run wizard isn't a settings page.
	h.setSetup(&fakeSetup{})
	if _, body := h.get("/setup/timezone"); strings.Contains(body, `<a class="nav-sub" href="/settings/time-zone" aria-current="page">`) {
		t.Error("the wizard shouldn't be marked as Settings' time zone page")
	}
}

// Adding someone chooses their role with a segmented control; a form
// that comes back keeps the role chosen, and one that isn't a role comes
// back as Member rather than breaking the page.
func TestUsersAddRoleChoice(t *testing.T) {
	h, _ := loggedIn(t, auth.RoleOwner)
	_, body := h.get("/users")
	for _, want := range []string{`class="segmented"`, `name="role" value="member" checked`, `value="owner"`,
		`class="switch" role="switch" name="remember"`, `name="idle" class="inline"`} {
		if !strings.Contains(body, want) {
			t.Errorf("the page lacks %q", want)
		}
	}
	if !strings.Contains(body, `id="add-someone" aria-labelledby="add-someone-title">`) {
		t.Error("the add dialog is open, or missing")
	}
	if _, body := h.get("/settings/people?add=someone"); !strings.Contains(body, `id="add-someone" aria-labelledby="add-someone-title" open>`) {
		t.Error("?add=someone doesn't open the dialog")
	}
	if code, body := h.post("/users", url.Values{"username": {"bad name"}, "role": {"admin"}}, h.srv.URL); code != http.StatusBadRequest ||
		!strings.Contains(body, `name="role" value="admin" checked`) || !strings.Contains(body, `aria-labelledby="add-someone-title" open>`) {
		t.Errorf("a refused form keeps its role: %d", code)
	}
	if code, body := h.post("/users", url.Values{"username": {"sam"}, "role": {"king"}}, h.srv.URL); code != http.StatusBadRequest ||
		!strings.Contains(body, `name="role" value="member" checked`) {
		t.Errorf("an unknown role: %d", code)
	}
}
