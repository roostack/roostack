package web

import (
	"context"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"roostack.cloud/roostack/authkit"
	"roostack.cloud/roostack/internal/auth"
	"roostack.cloud/roostack/internal/manager"
	"roostack.cloud/roostack/internal/replace"
)

// fakeReplace is a replacement runner that records what it's asked.
type fakeReplace struct {
	plan    *replace.Plan
	joined  string
	check   ReplaceCheck
	started []ReplaceStart
	took    bool
	done    ReplaceDone
}

func (f *fakeReplace) Replacement(context.Context) (replace.Plan, bool) {
	if f.plan == nil {
		return replace.Plan{}, false
	}
	return *f.plan, true
}
func (f *fakeReplace) StartJoin(_ context.Context, old string) error {
	f.plan = &replace.Plan{Phase: replace.Joining, Old: old, OldName: "nuc"}
	return nil
}
func (f *fakeReplace) Joined(context.Context) (string, bool) { return f.joined, f.joined != "" }
func (f *fakeReplace) Candidates(context.Context, string) []HandoverServer {
	return []HandoverServer{{ID: "n-3", Name: "spare"}}
}
func (f *fakeReplace) ReplaceCheck(context.Context, string, string, HandoverAnswers) (ReplaceCheck, error) {
	return f.check, nil
}
func (f *fakeReplace) StartReplace(_ context.Context, old, new string, s ReplaceStart) error {
	f.started = append(f.started, s)
	f.plan = &replace.Plan{Phase: replace.Moving, Old: old, OldName: "nuc", New: new, NewName: "nuc-2025", Now: replace.ServiceStep("mealie"),
		Services: []replace.Item{{Name: "mealie", Title: "Mealie", Way: replace.Copy}}, Started: time.Now()}
	return nil
}
func (f *fakeReplace) ReplaceAgain(context.Context) error      { return nil }
func (f *fakeReplace) StopReplace(context.Context) error       { f.plan = nil; return nil }
func (f *fakeReplace) ReplaceDone(context.Context) ReplaceDone { return f.done }
func (f *fakeReplace) UseDrive(context.Context) error          { return nil }
func (f *fakeReplace) TakeOut(context.Context) error           { f.took = true; f.plan = nil; return nil }

// Replacing a server from Servers: the join code, the plan with its
// choices, the moving page and Servers' notice, then taking it out.
func TestReplacePages(t *testing.T) {
	h, fm := loggedIn(t, auth.RoleOwner)
	h.setSetup(&fakeSetup{p: allDone})
	fm.servers = []manager.Server{{ID: "n-1", Name: "nuc", Controller: true, This: true, Reachable: true, Services: []string{"mealie", "plex"}}}
	h.server.Network = &fakeNetwork{}
	fr := &fakeReplace{check: ReplaceCheck{Old: "n-1", OldName: "nuc", New: "n-2", NewName: "nuc-2025",
		Checks: []HandoverCheckItem{{OK: true, Text: "nuc-2025 has room"}},
		Services: []manager.ReplaceService{{Name: "mealie", Title: "Mealie", Size: 1 << 30, Way: manager.MoveCopy},
			{Name: "plex", Title: "Plex", Size: -1, Way: manager.MoveCopy, Problem: "Plex reads media libraries on nuc"}},
		NewPlaces: []string{"Roostack Cloud"}, Drive: &manager.ReplacePlace{Title: "USB drive BACKUP", DriveID: "uuid:1"},
		Todo: []HandoverStay{{What: "Your router's DNS server", Text: "Set it to nuc-2025's address"}}}}
	h.server.Replace = fr

	if _, body := h.get("/servers"); !strings.Contains(body, "Replace nuc with a new computer") {
		t.Fatalf("Servers doesn't offer to replace nuc:\n%s", body)
	}
	_, body := h.get("/servers/n-1/replace")
	for _, want := range []string{"Replace nuc with a new computer", "Make a join code", "Use spare"} {
		if !strings.Contains(body, want) {
			t.Errorf("the add page doesn't say %q", want)
		}
	}
	_, body = h.post("/servers/n-1/replace/join", url.Values{"address": {"192.168.1.20:51820"}}, h.srv.URL)
	if !strings.Contains(body, "roostack-join-") || !strings.Contains(body, "Waiting for the new") || fr.plan == nil {
		t.Fatalf("no join code:\n%s", body)
	}
	fr.joined = "n-2"
	req, _ := http.NewRequest("GET", h.srv.URL+"/servers/n-1/replace/joined", nil)
	req.Header.Set("HX-Request", "true")
	resp, err := h.client.Do(req)
	if err != nil || resp.Header.Get("HX-Redirect") != "/servers/n-1/replace/n-2" {
		t.Fatalf("joined: %v %v", err, resp.Header)
	}

	_, body = h.get("/servers/n-1/replace/n-2")
	for _, want := range []string{"Replace nuc with nuc-2025", "nuc-2025 has room", "Mealie", "Plex reads media libraries", "Roostack Cloud",
		"USB drive BACKUP", "Your router&#39;s DNS server", "Start moving to nuc-2025"} {
		if !strings.Contains(body, want) {
			t.Errorf("the plan doesn't say %q", want)
		}
	}
	u, _ := h.store.ListUsers(context.Background())
	totp := func(n int) string {
		full, _ := h.store.UserByUsername(context.Background(), u[0].Username)
		c, _ := authkit.TOTPCode(full.TOTPSecret, nowFunc().Add(time.Duration(n)*30*time.Second))
		return c
	}
	// Plex can't move: moving it isn't accepted.
	h.post("/servers/n-1/replace/n-2", url.Values{"remove": {"", ""}, "password": {"a long password"}, "code": {totp(1)}}, h.srv.URL)
	if len(fr.started) != 0 {
		t.Fatalf("started with Plex moving: %+v", fr.started)
	}
	_, body = h.post("/servers/n-1/replace/n-2", url.Values{"remove": {"", "plex"}, "drive": {"1"}, "password": {"a long password"},
		"code": {totp(1)}}, h.srv.URL)
	if len(fr.started) != 1 || !fr.started[0].DriveMove || len(fr.started[0].Remove) != 2 || fr.started[0].Remove[1] != "plex" {
		t.Fatalf("started: %+v\n%s", fr.started, body)
	}
	if !strings.Contains(body, "Replacing nuc with nuc-2025") || !strings.Contains(body, "Moving Mealie") {
		t.Errorf("not the moving page:\n%s", body)
	}
	if _, body := h.get("/servers"); !strings.Contains(body, "Roostack is replacing nuc with nuc-2025: moving Mealie") {
		t.Errorf("Servers has no notice:\n%s", body)
	}

	// Meanwhile the lab's other changes wait, and every page says so.
	if _, body := h.get("/services"); !strings.Contains(body, "so installs, updates, and other changes to the lab will wait") ||
		!strings.Contains(body, `href="/replace"`) {
		t.Errorf("no banner while replacing:\n%s", body)
	}
	if _, body := h.post("/settings/servers/join", url.Values{"address": {"192.168.1.20:51820"}}, h.srv.URL); strings.Contains(body, "roostack-join-") ||
		!strings.Contains(body, "won&#39;t make changes like this") {
		t.Errorf("a join code was made while replacing:\n%s", body)
	}

	// A failure: Try again or stop.
	fr.plan.Err, fr.plan.Now = "The replacement stopped while moving Mealie: nuc-2025 stopped answering", ""
	if _, body := h.get("/replace"); !strings.Contains(body, "nuc-2025 stopped answering") || !strings.Contains(body, "Try again") ||
		!strings.Contains(body, "Stop replacing") {
		t.Errorf("the failure isn't shown:\n%s", body)
	}

	// Done: the checks, then taking nuc out.
	fr.plan.Err, fr.plan.Phase = "", replace.Done
	fr.done = ReplaceDone{HasMain: true, Reminders: []string{"Your router's DNS server: set it to 192.168.1.31."}}
	_, body = h.get("/replace")
	for _, want := range []string{"nuc-2025 has replaced nuc", "hasn't backed up yet", "192.168.1.31", "Take nuc out of the lab"} {
		if !strings.Contains(body, want) {
			t.Errorf("the done page doesn't say %q\n%s", want, body)
		}
	}
	h.post("/replace/take-out", url.Values{}, h.srv.URL)
	if !fr.took {
		t.Error("nuc wasn't taken out")
	}
}
