package web

import (
	"context"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"roostack.cloud/roostack/authkit"
	"roostack.cloud/roostack/internal/auth"
	"roostack.cloud/roostack/internal/handover"
)

// fakeHandover is a hand-over runner that records what it's asked.
type fakeHandover struct {
	mu      sync.Mutex
	check   HandoverCheck
	started []HandoverStart
	prog    HandoverProgress
}

func (f *fakeHandover) HandoverCheck(_ context.Context, server string, a HandoverAnswers) (HandoverCheck, error) {
	c := f.check
	if a.Endpoint != "" {
		c.Endpoint = a.Endpoint
	}
	c.Answers.Endpoint = c.Endpoint
	if a.Network != "" {
		c.Answers.Network = a.Network
		c.Crossing = a.Network != c.Here
	}
	if a.WayIn != "" {
		c.Answers.WayIn = a.WayIn
	}
	if a.Dial != "" {
		c.Answers.Dial = a.Dial
	}
	return c, nil
}

func (f *fakeHandover) StartHandover(server string, s HandoverStart) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.started = append(f.started, s)
	f.prog = HandoverProgress{Running: true, To: f.check.ToName, Steps: []string{"Told nuc-2025"}, Started: time.Now()}
	return nil
}

func (f *fakeHandover) HandoverProgress() HandoverProgress {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.prog
}

// The Owner makes another server the lab controller: the checks, the
// router's tick and the password and code, then every page waits on the
// moving page while it runs.
func TestHandoverPages(t *testing.T) {
	h, _ := loggedIn(t, auth.RoleOwner)
	fh := &fakeHandover{check: HandoverCheck{To: "n-0000000002", ToName: "nuc-2025", From: "nuc", Epoch: 0, NextEpoch: 1, Here: "home",
		Answers:  HandoverAnswers{Network: "home"},
		Checks:   []HandoverCheckItem{{OK: true, Text: "nuc-2025 and every other server can be reached (1)"}},
		Router:   &HandoverRouter{Hosts: []string{"photos.lab.example.com"}, To: "192.168.1.31"},
		Stays:    []HandoverStay{{What: "Your lab's DNS server", Text: "Home devices ask it at nuc's address, so it will stay there."}},
		Endpoint: "192.168.1.31:51820", Command: "sudo roostack controller hand-over nuc-2025 -endpoint 192.168.1.31:51820 -router-ok"}}
	h.server.Handover = fh

	code, body := h.get("/servers/n-0000000002/controller")
	if code != http.StatusOK {
		t.Fatalf("getting ready: %d", code)
	}
	for _, want := range []string{"Make nuc-2025 the lab controller", "every other server can be reached", "photos.lab.example.com",
		"192.168.1.31", "Your lab&#39;s DNS server", "-router-ok"} {
		if !strings.Contains(body, want) {
			t.Errorf("getting ready doesn't say %q", want)
		}
	}

	u, _ := h.store.ListUsers(context.Background())
	totp := func() string {
		full, _ := h.store.UserByUsername(context.Background(), u[0].Username)
		c, _ := authkit.TOTPCode(full.TOTPSecret, nowFunc().Add(time.Duration(len(fh.started)+1)*30*time.Second))
		return c
	}
	// Without the router's tick, or with a wrong password: not started.
	h.post("/servers/n-0000000002/controller", url.Values{"endpoint": {"192.168.1.31:51820"}, "password": {"a long password"},
		"code": {totp()}}, h.srv.URL)
	h.post("/servers/n-0000000002/controller", url.Values{"endpoint": {"192.168.1.31:51820"}, "router": {"1"}, "password": {"wrong"},
		"code": {"000000"}}, h.srv.URL)
	if len(fh.started) != 0 {
		t.Fatalf("started without the tick or the password: %+v", fh.started)
	}
	_, body = h.post("/servers/n-0000000002/controller", url.Values{"endpoint": {"192.168.1.31:51820"}, "router": {"1"},
		"password": {"a long password"}, "code": {totp()}}, h.srv.URL)
	if len(fh.started) != 1 || !fh.started[0].RouterOK || fh.started[0].Endpoint != "192.168.1.31:51820" {
		t.Fatalf("started: %+v\n%s", fh.started, body)
	}
	if !strings.Contains(body, "nuc-2025 is taking over the lab") || !strings.Contains(body, "Told nuc-2025") {
		t.Errorf("after starting, not the moving page:\n%s", body)
	}
	// Every page waits meanwhile, and changes are refused.
	if _, body := h.get("/services"); !strings.Contains(body, "nuc-2025 is taking over the lab") {
		t.Error("another page was served during the hand-over")
	}
	if code, _ := h.post("/settings/servers/n-0000000002/rename", url.Values{"name": {"x"}}, h.srv.URL); code != http.StatusServiceUnavailable {
		t.Errorf("a change during the hand-over: %d", code)
	}
	// Ended without the switch: pages are back, and Servers says why.
	fh.mu.Lock()
	fh.prog = HandoverProgress{Started: time.Now(), Finished: time.Now(), To: "nuc-2025", Err: "Nothing has changed: telling nuc-2025: unreachable"}
	fh.mu.Unlock()
	if _, body := h.get("/services"); strings.Contains(body, "is taking over the lab") {
		t.Error("pages still wait after the hand-over ended")
	}
}

// After a hand-over, Servers says what happened, for a day.
func TestHandoverNote(t *testing.T) {
	h, _ := loggedIn(t, auth.RoleOwner)
	h.server.Handover = &fakeHandover{}
	ctx := context.Background()
	handover.SaveNote(ctx, h.store, handover.Note{From: "nuc", To: "nuc-2025", At: time.Now(), Router: "192.168.1.31"})
	if _, body := h.get("/servers"); !strings.Contains(body, "nuc-2025 runs the lab now") || !strings.Contains(body, "192.168.1.31") {
		t.Errorf("no notice after a hand-over:\n%s", body)
	}
	handover.SaveNote(ctx, h.store, handover.Note{From: "nuc", To: "nuc-2025", At: time.Now(), TookBack: true, Why: "nuc-2025 didn't answer as the lab controller within 4 minutes", Detail: "dial tcp: i/o timeout"})
	if _, body := h.get("/servers"); !strings.Contains(body, "didn't take over the lab, so nuc runs it again") {
		t.Errorf("no notice after taking the job back:\n%s", body)
	}
	handover.SaveNote(ctx, h.store, handover.Note{From: "nuc", To: "nuc-2025", At: time.Now().Add(-25 * time.Hour)})
	if _, body := h.get("/servers"); strings.Contains(body, "runs the lab now") {
		t.Error("the notice shows after a day")
	}
}

// Moving the lab between home and the internet: the questions it brings,
// and the answers reach the runner.
func TestHandoverCrossing(t *testing.T) {
	h, _ := loggedIn(t, auth.RoleOwner)
	fh := &fakeHandover{check: HandoverCheck{To: "n-0000000002", ToName: "vps", From: "nuc", Here: "home", Public: true,
		Answers:  HandoverAnswers{Network: "home"},
		Checks:   []HandoverCheckItem{{OK: true, Text: "vps and every other server can be reached (1)"}},
		Endpoint: "203.0.113.7:51820"}}
	h.server.Handover = fh
	_, body := h.get("/servers/n-0000000002/controller?network=internet")
	for _, want := range []string{"Where is vps?", "Roostack's own pages", "Only through an SSH tunnel", "turned off"} {
		if !strings.Contains(body, want) {
			t.Errorf("to the internet, the page doesn't say %q", want)
		}
	}
	// From the internet to home: the ways in, and where it reaches nuc.
	fh.check.Here, fh.check.Edges, fh.check.CanRelay = "internet", []HandoverServer{{ID: "n-0000000001", Name: "nuc"}}, true
	_, body = h.get("/servers/n-0000000002/controller?network=home")
	for _, want := range []string{"How visitors from outside will reach your public services", "Through your router", "Through nuc, as the lab's edge",
		"Roostack Cloud's relay", "Where vps will reach nuc"} {
		if !strings.Contains(body, want) {
			t.Errorf("to home, the page doesn't say %q", want)
		}
	}
	u, _ := h.store.ListUsers(context.Background())
	full, _ := h.store.UserByUsername(context.Background(), u[0].Username)
	code, _ := authkit.TOTPCode(full.TOTPSecret, nowFunc().Add(30*time.Second))
	h.post("/servers/n-0000000002/controller", url.Values{"network": {"home"}, "wayin": {"edge:n-0000000001"}, "dial": {"203.0.113.5:51820"},
		"endpoint": {"192.168.1.31:51820"}, "password": {"a long password"}, "code": {code}}, h.srv.URL)
	if len(fh.started) != 1 {
		t.Fatalf("not started")
	}
	if a := fh.started[0].HandoverAnswers; a.Network != "home" || a.WayIn != "edge:n-0000000001" || a.Dial != "203.0.113.5:51820" {
		t.Errorf("answers %+v", a)
	}
}
