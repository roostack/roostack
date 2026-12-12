package web

import (
	"context"
	"net/http"
	"net/url"
	"slices"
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
	added   []string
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
func (f *fakeReplace) AddDriveLibrary(_ context.Context, old, new, name string) error {
	f.added = append(f.added, old+">"+new+":"+name)
	return nil
}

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

// The old server is the lab's edge and the new one has no public address:
// the plan asks where the way in will go, and the moving page lists it.
func TestReplacePlanEdge(t *testing.T) {
	h, fm := loggedIn(t, auth.RoleOwner)
	h.setSetup(&fakeSetup{p: allDone})
	fm.servers = []manager.Server{{ID: "n-1", Name: "nuc", Controller: true, This: true, Reachable: true},
		{ID: "n-4", Name: "vps", Reachable: true, Services: []string{"mealie"}}}
	h.server.Network = &fakeNetwork{}
	fr := &fakeReplace{check: ReplaceCheck{Old: "n-4", OldName: "vps", New: "n-2", NewName: "nuc-2025",
		Checks:   []HandoverCheckItem{{OK: true, Text: "nuc-2025 has room"}},
		Services: []manager.ReplaceService{{Name: "mealie", Title: "Mealie", Size: 1 << 30, Way: manager.MoveCopy}},
		Edge: &ReplaceEdge{Others: []manager.EdgeServer{{ID: "n-5", Name: "vps-2", Address: "203.0.113.5"}},
			Router: "nuc (192.168.1.10)", Manual: true}}}
	h.server.Replace = fr

	_, body := h.get("/servers/n-4/replace/n-2")
	for _, want := range []string{"The way in for public services", "so it can't take that over", "Through vps-2",
		"203.0.113.5", "Port forwarding at home", "nuc (192.168.1.10)", "which you'll set at your DNS provider"} {
		if !strings.Contains(body, want) {
			t.Errorf("the plan doesn't say %q", want)
		}
	}
	u, _ := h.store.ListUsers(context.Background())
	full, _ := h.store.UserByUsername(context.Background(), u[0].Username)
	code, _ := authkit.TOTPCode(full.TOTPSecret, nowFunc().Add(30*time.Second))
	h.post("/servers/n-4/replace/n-2", url.Values{"remove": {""}, "edge": {"n-5"}, "password": {"a long password"}, "code": {code}}, h.srv.URL)
	if len(fr.started) != 1 || fr.started[0].Edge != "n-5" {
		t.Fatalf("started: %+v", fr.started)
	}

	// The new server has a public address: no question, it takes over.
	fr.check.Edge = &ReplaceEdge{New: true, Address: "198.51.100.7"}
	fr.plan = nil
	if _, body := h.get("/servers/n-4/replace/n-2"); !strings.Contains(body, "(<code>198.51.100.7</code>) instead, and Roostack will point") ||
		strings.Contains(body, `name="edge"`) {
		t.Errorf("the plan with nuc-2025 as the way in:\n%s", body)
	}

	steps := replaceSteps(replace.Plan{OldName: "vps", NewName: "nuc-2025", Edge: true, EdgeTo: "n-5", EdgeName: "vps-2",
		Done: []string{replace.StepEdge}})
	if !slices.ContainsFunc(steps, func(s replaceStep) bool {
		return s.State == "done" && s.Text == "Visitors to public services come in through vps-2"
	}) {
		t.Errorf("steps: %+v", steps)
	}
	steps = replaceSteps(replace.Plan{OldName: "vps", NewName: "nuc-2025", Edge: true})
	if !slices.ContainsFunc(steps, func(s replaceStep) bool { return s.Text == "Switching public services to port forwarding at home" }) {
		t.Errorf("steps: %+v", steps)
	}
}

// The old server's media libraries: a folder Roostack will copy unless
// the Owner puts it there, a drive added in one click once it's plugged
// in, a share added again, and one no service reads.
func TestReplacePlanLibraries(t *testing.T) {
	h, fm := loggedIn(t, auth.RoleOwner)
	h.setSetup(&fakeSetup{p: allDone})
	fm.servers = []manager.Server{{ID: "n-1", Name: "nuc", Controller: true, This: true, Reachable: true, Services: []string{"navidrome"}}}
	h.server.Network = &fakeNetwork{}
	lib := func(name, title string, l manager.ReplaceLibrary) manager.ReplaceLibrary {
		l.Name, l.Title = name, title
		return l
	}
	fr := &fakeReplace{check: ReplaceCheck{Old: "n-1", OldName: "nuc", New: "n-2", NewName: "nuc-2025", OldAddress: "192.168.1.20",
		Checks:   []HandoverCheckItem{{OK: true, Text: "nuc-2025 has room"}},
		Services: []manager.ReplaceService{{Name: "navidrome", Title: "Navidrome", Size: 1 << 20, Way: manager.MoveCopy, Libraries: []string{"music"}}},
		Libraries: []manager.ReplaceLibrary{
			lib("music", "Music", manager.ReplaceLibrary{Kind: manager.LibraryFolder, Where: "/srv/music", Size: 48 << 30,
				Readers: []string{"navidrome"}, ReadBy: []string{"Navidrome"}}),
			lib("films", "Films", manager.ReplaceLibrary{Kind: manager.LibraryDrive, Where: "The drive MEDIA › Films", DriveSeen: true,
				Readers: []string{"plex"}, ReadBy: []string{"Plex"}}),
			lib("recordings", "Recordings", manager.ReplaceLibrary{Kind: manager.LibraryShare, Where: "The SMB share recordings on nas",
				Readers: []string{"jellyfin"}, ReadBy: []string{"Jellyfin"}}),
			lib("old-photos", "Old photos", manager.ReplaceLibrary{Kind: manager.LibraryDrive, Where: "The drive ARCHIVE"}),
		}}}
	fr.check.Libraries[0].Folder = "/srv/music"
	fr.check.Libraries[2].ShareType, fr.check.Libraries[2].ShareServer, fr.check.Libraries[2].SharePath = "smb", "nas", "recordings"
	h.server.Replace = fr

	_, body := h.get("/servers/n-1/replace/n-2")
	for _, want := range []string{"Media libraries", "Copy it to nuc-2025", "you@192.168.1.20:/srv/music/ /srv/music/",
		"where=folder&amp;folder=%2fsrv%2fmusic&amp;title=Music", `formaction="/servers/n-1/replace/n-2/library/films"`,
		"share_server=nas&amp;share_path=recordings", "No service reads it", `action="/servers/n-1/replace/n-2"`} {
		if !strings.Contains(body, want) {
			t.Errorf("the plan doesn't say %q", want)
		}
	}
	h.post("/servers/n-1/replace/n-2/library/films", url.Values{}, h.srv.URL)
	if len(fr.added) != 1 || fr.added[0] != "n-1>n-2:films" {
		t.Errorf("added: %v", fr.added)
	}

	u, _ := h.store.ListUsers(context.Background())
	full, _ := h.store.UserByUsername(context.Background(), u[0].Username)
	code := func(n int) string {
		c, _ := authkit.TOTPCode(full.TOTPSecret, nowFunc().Add(time.Duration(n)*30*time.Second))
		return c
	}
	// Left to the Owner and not there yet: Navidrome can't move.
	_, body = h.post("/servers/n-1/replace/n-2", url.Values{"remove": {""}, "lib-music": {"self"}, "password": {"a long password"},
		"code": {code(1)}}, h.srv.URL)
	if len(fr.started) != 0 || !strings.Contains(body, "Music isn&#39;t on nuc-2025 yet") {
		t.Fatalf("started without Music: %+v", fr.started)
	}
	h.post("/servers/n-1/replace/n-2", url.Values{"remove": {""}, "lib-music": {"copy"}, "password": {"a long password"},
		"code": {code(1)}}, h.srv.URL)
	if len(fr.started) != 1 || len(fr.started[0].Copy) != 1 || fr.started[0].Copy[0] != "music" {
		t.Fatalf("started: %+v", fr.started)
	}
	steps := replaceSteps(replace.Plan{OldName: "nuc", NewName: "nuc-2025", Libraries: []replace.Library{{Name: "music", Title: "Music"}},
		Done: []string{replace.StepBackups, replace.LibraryStep("music")}})
	if len(steps) < 2 || steps[1].Text != "Music copied" || steps[1].State != "done" {
		t.Errorf("steps: %+v", steps)
	}
}

// Backups other servers keep on the old server's disk: copied unless the
// Owner chooses Don't copy (the only choice when they can't be), and the
// old server's own only if ticked.
func TestReplacePlanStored(t *testing.T) {
	h, fm := loggedIn(t, auth.RoleOwner)
	h.setSetup(&fakeSetup{p: allDone})
	fm.servers = []manager.Server{{ID: "n-1", Name: "nuc", Controller: true, This: true, Reachable: true}}
	h.server.Network = &fakeNetwork{}
	fr := &fakeReplace{check: ReplaceCheck{Old: "n-1", OldName: "nuc", New: "n-2", NewName: "nuc-2025",
		Checks: []HandoverCheckItem{{OK: true, Text: "nuc-2025 has room"}},
		Stored: []manager.ReplaceStored{
			{ServerID: "n-4", Name: "pi", Folder: "n-4", Main: true, Size: 190 << 30, Last: time.Now()},
			{ServerID: "n-5", Name: "nas-box", Folder: "n-5", Size: 120 << 30, Problem: "nas-box backs up to nuc-2025 already, so these can't be copied there too"},
			{ServerID: "n-1", Name: "nuc", Folder: "n-1", Own: true, Size: 85 << 30},
		}}}
	h.server.Replace = fr

	_, body := h.get("/servers/n-1/replace/n-2")
	for _, want := range []string{"Backups kept on nuc", "pi and nas-box back up to nuc's disk", "204.0 GB", "Last backup", "Copy them to nuc-2025",
		`name="store-n-4" value="copy" checked`, "nas-box backs up to nuc-2025 already", `name="store-n-5" value="leave" checked`,
		"nuc's own backups", `name="own-store" value="1" >`, "pi's backups will stay on nuc's disk, where the lab can't reach them",
		"won't have a main backup until you choose", "Its main backup\n", "will also keep adding to them on its own disk"} {
		if !strings.Contains(body, want) {
			t.Errorf("the plan doesn't say %q", want)
		}
	}
	if strings.Contains(body, `name="store-n-5" value="copy"`) {
		t.Error("offered to copy what can't be")
	}

	u, _ := h.store.ListUsers(context.Background())
	full, _ := h.store.UserByUsername(context.Background(), u[0].Username)
	code := func(n int) string {
		c, _ := authkit.TOTPCode(full.TOTPSecret, nowFunc().Add(time.Duration(n)*30*time.Second))
		return c
	}
	_, body = h.post("/servers/n-1/replace/n-2", url.Values{"store-n-5": {"copy"}, "password": {"a long password"}, "code": {code(1)}}, h.srv.URL)
	if len(fr.started) != 0 || !strings.Contains(body, "choose Don&#39;t copy them") {
		t.Fatalf("started copying what can't be: %+v", fr.started)
	}
	h.post("/servers/n-1/replace/n-2", url.Values{"store-n-5": {"leave"}, "own-store": {"1"}, "password": {"a long password"},
		"code": {code(1)}}, h.srv.URL)
	if len(fr.started) != 1 || !slices.Equal(fr.started[0].Leave, []string{"n-5"}) || !fr.started[0].OwnStore {
		t.Fatalf("started: %+v", fr.started)
	}
	steps := replaceSteps(replace.Plan{OldName: "nuc", NewName: "nuc-2025",
		Stored: []replace.Stored{{Server: "n-4", Name: "pi"}, {Server: "n-1", Name: "nuc", Own: true}},
		Done:   []string{replace.StepBackups, replace.StepStore}, Now: replace.StoredStep("n-4")})
	if len(steps) < 3 || steps[1].Text != "Backups kept on nuc copied" || steps[2].Text != "Switching pi&#39;s backups to nuc-2025" && steps[2].Text != "Switching pi's backups to nuc-2025" ||
		steps[2].State != "now" {
		t.Errorf("steps: %+v", steps)
	}
	if len(steps) > 3 && strings.Contains(steps[3].Text, "nuc's backups to") {
		t.Errorf("the old server's own backups got a switch step: %+v", steps)
	}
}

// Other labs' backups on the old server: copied and told by default; not
// copied only with the tick that they'll lose them; copied only once the
// Owner says they've told their owners, and with an address.
func TestReplacePlanGuests(t *testing.T) {
	h, fm := loggedIn(t, auth.RoleOwner)
	h.setSetup(&fakeSetup{p: allDone})
	fm.servers = []manager.Server{{ID: "n-1", Name: "nuc", Controller: true, This: true, Reachable: true}}
	h.server.Network = &fakeNetwork{}
	fr := &fakeReplace{check: ReplaceCheck{Old: "n-1", OldName: "nuc", New: "n-2", NewName: "nuc-2025", NewPublic: "198.51.100.4",
		Checks: []HandoverCheckItem{{OK: true, Text: "nuc-2025 has room"}},
		Guests: []manager.ReplaceGuest{
			{ID: 1, Name: "Mum's lab", User: "g1", Used: 38 << 30, Quota: 100 << 30, LastSeen: time.Now(), Follows: true},
			{ID: 2, Name: "Jo's lab", User: "g2", Used: -1, Quota: 50 << 30},
		}}}
	h.server.Replace = fr

	_, body := h.get("/servers/n-1/replace/n-2")
	for _, want := range []string{"Other labs' backups on nuc", "keeps backups for Mum&#39;s lab and Jo&#39;s lab", "Where other labs will reach nuc-2025",
		`value="198.51.100.4:51821"`, "Copy them to nuc-2025 and tell Mum&#39;s lab", `name="guest-1" value="copy"`, "I understand that Jo&#39;s lab will lose",
		"Older than this release", "I've told the owners", "Other labs' backups</td>"} {
		if !strings.Contains(body, want) {
			t.Errorf("the plan doesn't say %q", want)
		}
	}
	if strings.Count(body, "Older than this release") != 1 {
		t.Error("Mum's lab, which follows moves, is marked as older")
	}

	u, _ := h.store.ListUsers(context.Background())
	full, _ := h.store.UserByUsername(context.Background(), u[0].Username)
	code := func(n int) string {
		c, _ := authkit.TOTPCode(full.TOTPSecret, nowFunc().Add(time.Duration(n)*30*time.Second))
		return c
	}
	post := func(v url.Values) string {
		v.Set("password", "a long password")
		v.Set("code", code(1))
		_, body := h.post("/servers/n-1/replace/n-2", v, h.srv.URL)
		return body
	}
	addr := url.Values{"address": {"198.51.100.4:51821"}}
	if body := post(url.Values{"guest-2": {"leave"}, "guests-told": {"1"}, "address": addr["address"]}); len(fr.started) != 0 ||
		!strings.Contains(body, "Tick that you understand Jo&#39;s lab will lose its backups here") {
		t.Fatalf("left behind without the tick: %+v", fr.started)
	}
	if body := post(url.Values{"guest-2": {"leave"}, "guest-lose-2": {"1"}, "address": addr["address"]}); len(fr.started) != 0 ||
		!strings.Contains(body, "Tick that you&#39;ve told the owners of Mum&#39;s lab") {
		t.Fatalf("copied without telling them: %+v", fr.started)
	}
	post(url.Values{"guest-2": {"leave"}, "guest-lose-2": {"1"}, "guests-told": {"1"}, "address": addr["address"]})
	if len(fr.started) != 1 || !slices.Equal(fr.started[0].LeaveGuests, []int64{2}) || fr.started[0].GuestEndpoint != "198.51.100.4:51821" {
		t.Fatalf("started: %+v", fr.started)
	}
	steps := replaceSteps(replace.Plan{OldName: "nuc", NewName: "nuc-2025", Guests: []replace.Guest{{ID: 1, Name: "Mum's lab", Copy: true}, {ID: 2, Name: "Jo's lab"}},
		Done: []string{replace.StepBackups, replace.StepGuestsTell}})
	var texts []string
	for _, s := range steps {
		texts = append(texts, s.Text)
	}
	if !slices.Contains(texts, "Other labs told") || !slices.Contains(texts, "Copying other labs' backups to nuc-2025") ||
		!slices.Contains(texts, "Switching other labs to nuc-2025") {
		t.Errorf("steps: %q", texts)
	}
}
