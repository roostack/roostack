package web

import (
	"context"
	"html"
	"net/http"
	"net/url"
	"strings"
	"testing"

	"roostack.cloud/roostack/internal/auth"
	"roostack.cloud/roostack/internal/config"
	"roostack.cloud/roostack/internal/instance"
	"roostack.cloud/roostack/internal/manager"
	"roostack.cloud/roostack/internal/node"
	"roostack.cloud/roostack/internal/setup"
	"roostack.cloud/roostack/internal/sso"
	"roostack.cloud/roostack/internal/usererr"
)

// fakeExisting is the manager's existing services: existing-nas, once
// there is one.
type fakeExisting struct {
	existing        *manager.ExistingInfo
	existingCheck   node.ExistingCheck
	existingAdded   []manager.ExistingRequest
	existingChanged []manager.ExistingRequest
	noHomeServer    bool
}

func (f *fakeExisting) ExistingServers(context.Context) ([]manager.ExistingServer, error) {
	if f.noHomeServer {
		return nil, nil
	}
	return []manager.ExistingServer{{ID: "n-0123456789", Name: "home-server", This: true}, {ID: "n-aaaaaaaaaa", Name: "attic"}}, nil
}

func (f *fakeExisting) CheckExisting(_ context.Context, _, address string) (node.ExistingCheck, error) {
	if _, err := instance.ParseExisting(address); err != nil {
		return node.ExistingCheck{}, err
	}
	return f.existingCheck, nil
}

func (f *fakeExisting) AddExisting(_ context.Context, req manager.ExistingRequest) (string, error) {
	if req.Subdomain == "taken" {
		return "", usererr.New("Another service is already using that address.")
	}
	f.existingAdded = append(f.existingAdded, req)
	return "existing-nas", nil
}

func (f *fakeExisting) ChangeExisting(_ context.Context, _ string, req manager.ExistingRequest) error {
	f.existingChanged = append(f.existingChanged, req)
	return nil
}

func (f *fakeExisting) ExistingService(name string) *manager.ExistingInfo {
	if name != "existing-nas" {
		return nil
	}
	return f.existing
}

func nasInfo() *manager.ExistingInfo {
	return &manager.ExistingInfo{Title: "NAS", Subdomain: "nas", At: instance.Existing{Scheme: "https", Address: "192.168.1.20", Port: 5001},
		Host: "n-0123456789", HostName: "home-server", Unit: "roostack-existing-nas-web"}
}

// existingHarness is a lab with an existing service whose status its
// server reports as status, with change made to its row.
func existingHarness(t *testing.T, change func(*ServiceView)) (*harness, *fakeManager) {
	t.Helper()
	h, fm := loggedIn(t, auth.RoleOwner)
	fm.existing = nasInfo()
	h.server.Services = func(context.Context) ([]ServiceView, error) {
		sv := ServiceView{Name: "existing-nas", Title: "NAS", Package: "existing", Existing: true, Status: "running", Server: "home-server",
			URLs: []string{"https://nas.lab.example.com"}}
		if change != nil {
			change(&sv)
		}
		return []ServiceView{sv}, nil
	}
	return h, fm
}

func wantAll(t *testing.T, where, body string, want ...string) {
	t.Helper()
	text := html.UnescapeString(strings.Join(strings.Fields(body), " "))
	for _, w := range want {
		if !strings.Contains(text, w) {
			t.Errorf("%s doesn't say %q", where, w)
		}
	}
}

func wantNone(t *testing.T, where, body string, not ...string) {
	t.Helper()
	for _, n := range not {
		if strings.Contains(html.UnescapeString(body), n) {
			t.Errorf("%s says %q", where, n)
		}
	}
}

func TestExistingAdd(t *testing.T) {
	h, fm := existingHarness(t, nil)
	if _, body := h.get("/catalog"); !strings.Contains(body, `href="/catalog/existing"`) {
		t.Error("the catalogue doesn't offer to add an existing service")
	}
	code, body := h.get("/catalog/existing")
	if code != http.StatusOK {
		t.Fatalf("the form: %d", code)
	}
	wantAll(t, "the form", body, "Add an existing service", "home-server (this server)", "attic", "Roostack won't back it up", "Ask for the lab's sign-in first")

	form := url.Values{"title": {"NAS"}, "address": {"https://192.168.1.20:5001"}, "subdomain": {"nas"}, "host": {"n-aaaaaaaaaa"}, "sso": {"on"}}
	code, to := h.sent("POST", "/catalog/existing", form)
	if code != http.StatusSeeOther || to != "/services/existing-nas" {
		t.Errorf("adding: %d to %q", code, to)
	}
	want := manager.ExistingRequest{Title: "NAS", Address: "https://192.168.1.20:5001", Subdomain: "nas", Host: "n-aaaaaaaaaa", SSO: true}
	if len(fm.existingAdded) != 1 || fm.existingAdded[0] != want {
		t.Errorf("asked for %+v, want %+v", fm.existingAdded, want)
	}

	// A mistake shows the form again, as it was filled in.
	form.Set("subdomain", "taken")
	code, body = h.post("/catalog/existing", form, h.srv.URL)
	if code != http.StatusBadRequest {
		t.Errorf("a taken address: %d", code)
	}
	wantAll(t, "the form again", body, "already using that address", `value="https://192.168.1.20:5001"`, `value="n-aaaaaaaaaa" selected`)

	// Public from the start asks about CrowdSec's sharing first.
	form.Set("subdomain", "nas")
	form.Set("public", "on")
	if code, _ = h.post("/catalog/existing", form, h.srv.URL); code != http.StatusBadRequest || len(fm.existingAdded) != 1 {
		t.Errorf("public without the sharing answer: %d, %d added", code, len(fm.existingAdded))
	}

	fm.noHomeServer = true
	_, body = h.get("/catalog/existing")
	wantAll(t, "with no server at home", body, "None of your lab's servers is on a home network")
}

func TestExistingCheck(t *testing.T) {
	h, fm := existingHarness(t, nil)
	check := func(address string) string {
		t.Helper()
		code, body := h.post("/catalog/existing/check", url.Values{"address": {address}, "host": {"n-aaaaaaaaaa"}}, h.srv.URL)
		if code != http.StatusOK {
			t.Fatalf("checking: %d", code)
		}
		return body
	}
	fm.existingCheck = node.ExistingCheck{Answered: true, Title: "Synology <NAS>"}
	wantAll(t, "a page", check("https://192.168.1.20:5001"), "attic reached it.", "a page called “Synology <NAS>”", "without checking its certificate")
	wantNone(t, "plain HTTP", check("http://192.168.1.20:5000"), "certificate")
	fm.existingCheck = node.ExistingCheck{OtherScheme: true}
	wantAll(t, "the other scheme", check("http://192.168.1.20:5001"), "not over plain HTTP", "<code>https://</code>")
	fm.existingCheck = node.ExistingCheck{}
	wantAll(t, "no answer", check("http://192.168.1.20:81"), "attic couldn't reach it.", "Nothing answered at 192.168.1.20, port 81.")
	wantAll(t, "a mistake", check("nas"), "notice-error")
}

func TestHomeAssistant(t *testing.T) {
	h, fm := existingHarness(t, nil)
	_, body := h.get("/catalog")
	wantAll(t, "the catalogue", body, `href="/catalog/home-assistant"`, `data-categories="home"`)
	wantNone(t, "the catalogue", body, "/install/home-assistant")
	_, body = h.get("/catalog/home-assistant")
	wantAll(t, "its page", body, "I already have it", `href="/catalog/existing?for=home-assistant"`, `href="/help/services/home-assistant/"`)
	_, body = h.get("/catalog/existing?for=home-assistant")
	wantAll(t, "its form", body, "Connect Home Assistant", `name="for" value="home-assistant"`, `value="Home Assistant"`, `value="home"`, "turn on automatic backups in Home Assistant")
	wantNone(t, "its form", body, "Ask for the lab's sign-in first")

	check := func(c node.ExistingCheck) string {
		t.Helper()
		fm.existingCheck = c
		_, body := h.post("/catalog/existing/check", url.Values{"for": {"home-assistant"}, "address": {"http://192.168.1.50"}, "host": {"n-0123456789"}}, h.srv.URL)
		return body
	}
	found := node.ExistingCheck{Answered: true, Title: "Home Assistant", HomeAssistant: true, From: "192.168.1.10"}
	wantAll(t, "trusted", check(found), "it's accepting visitors from your lab")
	found.RefusesProxy = true
	wantAll(t, "not trusted", check(found), "it's refusing visitors from your lab", "<code>192.168.1.10</code>", "within 5 minutes")
	wantAll(t, "still being installed", check(node.ExistingCheck{Answered: true, Title: "Home Assistant"}), "it's still getting ready")
	wantAll(t, "something else", check(node.ExistingCheck{Answered: true, Title: "Router"}), "doesn't look like Home Assistant", "a page called “Router”")

	// A mistake shows Home Assistant's form again.
	_, body = h.post("/catalog/existing", url.Values{"for": {"home-assistant"}, "title": {"Home Assistant"}, "address": {"http://192.168.1.50"}, "subdomain": {"taken"}}, h.srv.URL)
	wantAll(t, "the form again", body, "already using that address", "Connect Home Assistant")
}

func TestExistingPage(t *testing.T) {
	h, fm := existingHarness(t, nil)
	code, body := h.get("/services/existing-nas")
	if code != http.StatusOK {
		t.Fatalf("its page: %d", code)
	}
	wantAll(t, "its page", body, "An existing service at 192.168.1.20, through home-server", "https://192.168.1.20:5001", "Its own, which Roostack isn't checking",
		"roostack-existing-nas-web.socket", "doesn't back it up or update it", "status-not-checked")
	wantNone(t, "its page", body, "Restore", "Move to another server", "Memory")
	if _, list := h.get("/services"); !strings.Contains(list, "Existing service") || !strings.Contains(list, "Not by Roostack") {
		t.Error("the list doesn't say it's an existing service that isn't backed up")
	}

	// Pages for what Roostack runs aren't for it.
	if code, to := h.sent("GET", "/services/existing-nas/move", nil); code != http.StatusSeeOther || to != "/services/existing-nas/existing" {
		t.Errorf("moving: %d to %q", code, to)
	}
	if code, _ := h.get("/backups/restore/existing-nas"); code != http.StatusNotFound {
		t.Errorf("restoring: %d", code)
	}
	_, body = h.get("/services/existing-nas/remove")
	wantAll(t, "removing", body, "<strong>The service itself won't be changed</strong>")
	wantNone(t, "removing", body, "Its data")

	// Changing it.
	_, body = h.get("/services/existing-nas/existing")
	wantAll(t, "the change form", body, "Change NAS", `value="https://192.168.1.20:5001"`, `value="nas"`)
	if code, _ := h.sent("POST", "/services/existing-nas/existing", url.Values{"title": {"NAS"}, "address": {"http://192.168.1.21"}, "subdomain": {"nas"}, "host": {"n-0123456789"}}); code != http.StatusSeeOther {
		t.Errorf("changing: %d", code)
	}
	if len(fm.existingChanged) != 1 || fm.existingChanged[0].Address != "http://192.168.1.21" {
		t.Errorf("changed to %+v", fm.existingChanged)
	}
	if code, _ := h.get("/services/vaultwarden/existing"); code != http.StatusNotFound {
		t.Errorf("the change form of a service Roostack runs: %d", code)
	}
}

// Public access warns that Roostack can't update it and, while the lab's
// sign-in isn't in front of it, that it takes every visitor for a device
// at home. So do adding it as public, and turning that sign-in off while
// it's public.
func TestExistingPublic(t *testing.T) {
	const suggestion, seen = "Asking for the lab's sign-in first", "look like a device on your home network"
	const tick = `name="accept_seen_as_home" required`
	h, fm := existingHarness(t, nil)
	_, body := h.get("/services/existing-nas/public/web")
	wantAll(t, "the public page", body, "Roostack can't update NAS", suggestion, seen, tick, "I've checked what NAS lets people do without a password")
	h.post("/services/existing-nas/public/web", url.Values{"public": {"on"}, "share": {"no"}, "accept_seen_as_home": {"on"}}, h.srv.URL)
	if len(fm.publicReqs) != 1 || !fm.publicReqs[0].AcceptSeenAsHome {
		t.Errorf("ticked: %+v", fm.publicReqs)
	}
	h.server.SSO = &fakeSSO{on: map[string]bool{"existing-nas": true}}
	_, body = h.get("/services/existing-nas/public/web")
	wantAll(t, "behind the sign-in", body, "Roostack can't update NAS")
	wantNone(t, "behind the sign-in", body, suggestion, seen, tick)
	_, body = h.get("/services/vaultwarden/public/web")
	wantNone(t, "a service Roostack runs", body, tick)

	_, body = h.get("/catalog/existing")
	wantNone(t, "adding it at home, where it starts private", body, "home devices in without a password")
	h.setSetup(&fakeSetup{p: setup.Progress{TimezoneDone: true, SSHDone: true, DomainDone: true, BackupDone: true, RecoverySaved: true}, network: config.NetworkInternet})
	_, body = h.get("/catalog/existing")
	wantAll(t, "adding it on the internet", body, "home devices in without a password", "I've checked what it lets people do without a password")
	h.post("/catalog/existing", url.Values{"title": {"NAS"}, "address": {"http://192.168.1.20"}, "subdomain": {"nas"}, "public": {"on"},
		"share": {"no"}, "accept_seen_as_home": {"on"}}, h.srv.URL)
	if len(fm.existingAdded) != 1 || !fm.existingAdded[0].AcceptSeenAsHome {
		t.Errorf("added ticked: %+v", fm.existingAdded)
	}

	h.server.SignIn = &sso.Provider{}
	for _, public := range []bool{false, true} {
		on := map[string]bool{"existing-nas": true}
		h.server.SSO = &fakeSSO{on: on, public: public}
		fm.existing.Public = public
		_, body = h.get("/services/existing-nas")
		wantAll(t, "its page", body, "Stop using the lab's sign-in page…")
		if public {
			wantAll(t, "turning the sign-in off", body, "they'll "+seen, tick)
			if code, _ := h.post("/services/existing-nas/sso", url.Values{"sso": {"off"}}, h.srv.URL); code != http.StatusBadRequest || !on["existing-nas"] {
				t.Errorf("turned off without the tick: %d", code)
			}
		} else {
			wantNone(t, "turning the sign-in off while it's private", body, seen, tick)
		}
		h.post("/services/existing-nas/sso", url.Values{"sso": {"off"}, "accept_seen_as_home": {"on"}}, h.srv.URL)
		if on["existing-nas"] {
			t.Error("not turned off with the tick")
		}
	}
}

func TestExistingPageStates(t *testing.T) {
	for _, c := range []struct {
		name   string
		change func(*ServiceView)
		want   string
	}{
		{"off", func(sv *ServiceView) { sv.Status, sv.Off = StatusOff, &config.Pause{By: "ana"} }, "NAS is turned off here."},
		{"its server gone", func(sv *ServiceView) { sv.Status, sv.Server, sv.WasOn = StatusWaiting, "", "pi" }, "NAS can't be reached: pi is gone."},
		{"refused by its server", func(sv *ServiceView) { sv.Problem = "192.168.1.20 isn't on its home network." }, "home-server isn't passing visitors on to NAS."},
	} {
		h, _ := existingHarness(t, c.change)
		_, body := h.get("/services/existing-nas")
		wantAll(t, c.name, body, c.want)
	}
}

func TestExistingOwnersOnly(t *testing.T) {
	h, _ := loggedIn(t, auth.RoleAdmin)
	for _, path := range []string{"/catalog/existing", "/catalog/home-assistant", "/services/existing-nas/existing"} {
		if code, _ := h.get(path); code != http.StatusForbidden {
			t.Errorf("%s for an admin: %d", path, code)
		}
	}
	if _, body := h.get("/catalog"); strings.Contains(body, "/catalog/existing") || strings.Contains(body, "/catalog/home-assistant") {
		t.Error("the catalogue offers it to an admin")
	}
}
