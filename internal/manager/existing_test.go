package manager

import (
	"context"
	"errors"
	"os"
	"slices"
	"strings"
	"testing"

	"roostack.cloud/roostack/cloudapi"
	"roostack.cloud/roostack/internal/instance"
	"roostack.cloud/roostack/internal/node"
	"roostack.cloud/roostack/internal/pkgspec"
	"roostack.cloud/roostack/internal/state"
	"roostack.cloud/roostack/internal/usererr"
)

// fakeExisting is a server's own check, which answers err or that
// something's there.
type fakeExisting struct {
	asked []instance.Existing
	err   error
	check node.ExistingCheck
}

func (f *fakeExisting) CheckExisting(_ context.Context, e instance.Existing) (node.ExistingCheck, error) {
	f.asked = append(f.asked, e)
	c := f.check
	c.Answered = f.err == nil
	return c, f.err
}

// setUpExisting is a lab whose controller is in the cloud, with a server
// at home (n-0000000002) and another in the cloud (n-0000000003).
func setUpExisting(t *testing.T) (*Manager, *movingServer, *fakeExisting) {
	t.Helper()
	m, home, vps, _ := setUpLinks(t)
	m.Lab.Domain = "smith.family"
	x := &fakeExisting{}
	home.fakeRemote.existing, home.home, vps.publicIPv4 = x, []string{"192.168.1.10"}, true
	wasAddrs, wasPublic := homeAddrs, hasPublicIPv4
	homeAddrs, hasPublicIPv4 = func() []string { return []string{"203.0.113.5"} }, func() bool { return true }
	t.Cleanup(func() { homeAddrs, hasPublicIPv4 = wasAddrs, wasPublic })
	return m, home, x
}

const homeID = "n-0000000002"

func TestAddExisting(t *testing.T) {
	m, home, x := setUpExisting(t)
	ctx := context.Background()
	if s, err := m.ExistingServers(ctx); err != nil || len(s) != 1 || s[0].ID != homeID {
		t.Errorf("only the server at home can be chosen: %+v %v", s, err)
	}
	nas := ExistingRequest{Title: "NAS", Address: "https://192.168.1.20:5001", Subdomain: "NAS", Host: homeID, SSO: true}
	id, err := m.AddExisting(ctx, nas)
	if err != nil || id != "existing-nas" {
		t.Fatalf("id %q, err %v", id, err)
	}
	m.Wait()
	in, err := instance.Load(state.InstanceFile(m.Lab, id))
	if err != nil || in.Title != "NAS" || in.Host != homeID || !in.SSO || in.Existing.URL() != nas.Address ||
		in.Routes["web"].Subdomain != "nas" || in.Routes["web"].Port == 0 || in.Routes["web"].Exposure == pkgspec.ExposurePublic {
		t.Errorf("saved %+v, err %v", in, err)
	}
	if _, err := os.Stat(m.Lab.Paths.LabPackageFile(pkgspec.ExistingName, in.Version)); err != nil {
		t.Errorf("the lab keeps the package it uses: %v", err)
	}
	home.fakeRemote.mu.Lock()
	sent := home.last.Services
	home.fakeRemote.mu.Unlock()
	if !slices.ContainsFunc(sent, func(s state.Service) bool { return s.Name() == id }) {
		t.Errorf("its server wasn't told: %+v", sent)
	}
	if info := m.ExistingService(id); info == nil || info.Subdomain != "nas" || info.Host != homeID || info.At.Port != 5001 {
		t.Errorf("info %+v", info)
	}
	if m.ExistingService("vaultwarden") != nil {
		t.Error("another service isn't an existing one")
	}

	var ue *usererr.Error
	for _, tt := range []struct {
		name   string
		change func(*ExistingRequest)
		want   string
	}{
		{"no name", func(r *ExistingRequest) { r.Title = " " }, "Give it a name"},
		{"no web address", func(r *ExistingRequest) { r.Subdomain = "" }, "Choose its web address"},
		{"a web address in use", func(r *ExistingRequest) {}, "already used"},
		{"a bad web address", func(r *ExistingRequest) { r.Subdomain = "my nas" }, "subdomain"},
		{"a server's own address", func(r *ExistingRequest) { r.Address, r.Subdomain = "http://192.168.1.10", "x" }, "one of this lab's own servers"},
		{"a server that can't", func(r *ExistingRequest) { r.Host, r.Subdomain = "n-0000000003", "x" }, "can't reach services on your home network"},
		{"no such server", func(r *ExistingRequest) { r.Host, r.Subdomain = "n-9", "x" }, "Choose the server"},
	} {
		req := nas
		tt.change(&req)
		if _, err := m.AddExisting(ctx, req); !errors.As(err, &ue) || !strings.Contains(ue.Msg, tt.want) {
			t.Errorf("%s: %v, want %q", tt.name, err, tt.want)
		}
	}
	// What the server refuses is refused, and an older one says so.
	x.err = usererr.New("192.168.7.1 isn't on this server's home network.")
	if _, err := m.AddExisting(ctx, ExistingRequest{Title: "X", Address: "http://192.168.7.1", Subdomain: "x", Host: homeID}); !errors.As(err, &ue) ||
		!strings.Contains(ue.Msg, "isn't on this server's home network") {
		t.Errorf("refused by its server: %v", err)
	}
	x.err = node.ErrNotFound
	if _, err := m.CheckExisting(ctx, homeID, "http://192.168.1.20"); !errors.As(err, &ue) || !strings.Contains(ue.Msg, "update it first") {
		t.Errorf("an older server: %v", err)
	}
}

// A Home Assistant that refuses visitors from the server can't be added or
// moved to, but one that's there can still be renamed.
func TestExistingRefusesProxy(t *testing.T) {
	m, _, x := setUpExisting(t)
	ctx := context.Background()
	x.check = node.ExistingCheck{HomeAssistant: true, RefusesProxy: true, From: "192.168.1.10"}
	req := ExistingRequest{Title: "Home Assistant", Address: "http://192.168.1.50", Subdomain: "home", Host: homeID}
	var ue *usererr.Error
	if _, err := m.AddExisting(ctx, req); !errors.As(err, &ue) || !strings.Contains(ue.Msg, "add 192.168.1.10 to its trusted proxies") {
		t.Errorf("adding: %v", err)
	}
	x.check.RefusesProxy = false
	id, err := m.AddExisting(ctx, req)
	if err != nil {
		t.Fatal(err)
	}
	x.check.RefusesProxy = true
	req.Title = "House"
	if err := m.ChangeExisting(ctx, id, req); err != nil {
		t.Errorf("renaming: %v", err)
	}
	req.Address = "http://192.168.1.51"
	if err := m.ChangeExisting(ctx, id, req); !errors.As(err, &ue) {
		t.Errorf("a new address: %v", err)
	}
	m.Wait()
}

func TestChangeExisting(t *testing.T) {
	m, _, _ := setUpExisting(t)
	ctx := context.Background()
	req := ExistingRequest{Title: "NAS", Address: "http://192.168.1.20", Subdomain: "nas", Host: homeID, Public: true, AcceptSeenAsHome: true}
	id, err := m.AddExisting(ctx, req)
	if err != nil {
		t.Fatal(err)
	}
	port := func() int {
		in, _ := instance.Load(state.InstanceFile(m.Lab, id))
		return in.Routes["web"].Port
	}
	was := port()
	req.Title, req.Address, req.Subdomain, req.Public = "Files", "http://192.168.1.21:8080", "files", false
	if err := m.ChangeExisting(ctx, id, req); err != nil {
		t.Fatal(err)
	}
	info := m.ExistingService(id)
	if info.Title != "Files" || info.At.HostPort() != "192.168.1.21:8080" || info.Subdomain != "files" || !info.Public || port() != was {
		t.Errorf("changed to %+v, port %d (was %d); being public is changed on its own page", info, port(), was)
	}
	if err := m.ChangeExisting(ctx, "vaultwarden", req); !errors.Is(err, ErrNotFound) {
		t.Errorf("another kind of service: %v", err)
	}
	// Roostack Cloud is told it's the Owner's own, and never what it is.
	services, _ := state.LoadServices(m.Lab)
	lab := m.Lab
	lab.Public.Relay = true
	for _, h := range cloudHostsOf(lab, services, nil) {
		if h.service == id && (h.Kind != cloudapi.HostOwn || h.Package != "") {
			t.Errorf("told Cloud %+v", h)
		}
	}
	if err := m.Remove(ctx, id); err != nil {
		t.Fatal(err)
	}
	if m.ExistingService(id) != nil {
		t.Error("it's still there after removing it")
	}
}

// An existing service takes every visitor for a device at home, so letting
// the internet reach it without the lab's sign-in needs the Owner's tick,
// whichever way it comes about.
func TestExistingPublicNeedsTick(t *testing.T) {
	m, _, _ := setUpExisting(t)
	ctx := context.Background()
	refused := func(what string, err error) {
		t.Helper()
		if msg, ok := usererr.Message(err); !ok || !strings.Contains(msg, "checked what NAS lets people do") {
			t.Errorf("%s: %v", what, err)
		}
	}
	ok := func(what string, err error) {
		t.Helper()
		if err != nil {
			t.Fatalf("%s: %v", what, err)
		}
		m.Wait()
	}
	req := ExistingRequest{Title: "NAS", Address: "http://192.168.1.20", Subdomain: "nas", Host: homeID, Public: true}
	_, err := m.AddExisting(ctx, req)
	refused("added public", err)
	req.SSO = true
	id, err := m.AddExisting(ctx, req)
	ok("added public behind the sign-in", err)

	refused("the sign-in turned off while public", m.SetSSO(ctx, id, false, false))
	ok("the same, ticked", m.SetSSO(ctx, id, false, true))
	ok("made private", m.SetPublic(ctx, id, PublicRequest{Route: "web"}))
	refused("made public", m.SetPublic(ctx, id, PublicRequest{Route: "web", Public: true}))
	if m.ExistingService(id).Public {
		t.Error("it's public, though it was refused")
	}
	ok("the sign-in on again", m.SetSSO(ctx, id, true, false))
	ok("the sign-in turned off while private", m.SetSSO(ctx, id, false, false))
	ok("made public, ticked", m.SetPublic(ctx, id, PublicRequest{Route: "web", Public: true, AcceptSeenAsHome: true}))
}

func TestExistingID(t *testing.T) {
	none := func(string) bool { return false }
	if id := existingID("nas", none); id != "existing-nas" {
		t.Error(id)
	}
	if id := existingID("nas", func(s string) bool { return s == "existing-nas" }); id != "existing-nas-2" {
		t.Error(id)
	}
	for _, sub := range []string{strings.Repeat("a", 63), "a--b", strings.Repeat("ab-", 20) + "c", "9"} {
		for _, taken := range []func(string) bool{none, func(s string) bool { return !strings.HasSuffix(s, "-12") }} {
			if id := existingID(sub, taken); !instance.ValidName(id) {
				t.Errorf("%s: %q isn't a valid ID", sub, id)
			}
		}
	}
}

// Behind the lab's sign-in, monitoring asks the service itself too.
func TestBehindSignIn(t *testing.T) {
	m, _, _ := setUpExisting(t)
	svc := state.Service{Package: pkgspec.Existing(), Instance: &instance.Instance{Package: pkgspec.ExistingName, Name: "existing-nas",
		Host: homeID, Existing: &instance.Existing{Scheme: "https", Address: "192.168.1.20", Port: 5001},
		Routes: map[string]instance.RouteOverride{"web": {Subdomain: "nas", Port: 20007}}}}
	if got := m.behindSignIn(m.Lab, svc); got != "" {
		t.Errorf("without the sign-in: %q", got)
	}
	svc.Instance.SSO = true
	r, _ := m.remote(homeID)
	if got, want := m.behindSignIn(m.Lab, svc), "https://"+r.Address()+":20007/"; got != want {
		t.Errorf("got %q, want %q", got, want)
	}
	svc.Instance.Host = m.Lab.NodeID
	if got := m.behindSignIn(m.Lab, svc); got != "https://127.0.0.1:20007/" {
		t.Errorf("on the controller: %q", got)
	}
}
