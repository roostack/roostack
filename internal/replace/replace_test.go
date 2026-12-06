package replace

import (
	"context"
	"errors"
	"slices"
	"strings"
	"sync"
	"testing"
)

type memSettings struct {
	mu sync.Mutex
	m  map[string]string
}

func (s *memSettings) Setting(_ context.Context, k string) (string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.m[k], nil
}

func (s *memSettings) SetSetting(_ context.Context, k, v string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.m == nil {
		s.m = map[string]string{}
	}
	s.m[k] = v
	return nil
}

// fakeOps records what the steps did; fail makes one fail once.
type fakeOps struct {
	this    string
	did     []string
	fail    map[string]error
	dns     bool
	handErr error
	why     string
}

func (f *fakeOps) step(s string) error {
	f.did = append(f.did, s)
	if err := f.fail[s]; err != nil {
		delete(f.fail, s)
		return err
	}
	return nil
}

func (f *fakeOps) This() string                                  { return f.this }
func (f *fakeOps) BackUpOld(context.Context, Plan, func(string)) { f.step("backups") }
func (f *fakeOps) TakeOverBackups(context.Context, Plan, func(string)) error {
	return f.step("take-over")
}
func (f *fakeOps) MoveService(_ context.Context, name, to, way string) error {
	return f.step("move " + name + " " + way)
}
func (f *fakeOps) RemoveService(_ context.Context, name string) error {
	return f.step("remove " + name)
}
func (f *fakeOps) HandOver(context.Context, Plan) error {
	f.step("handover")
	return f.handErr
}
func (f *fakeOps) HandoverWhy(context.Context) string { return f.why }
func (f *fakeOps) ForgetOldDrive(context.Context, Plan) error {
	return f.step("old-drive")
}
func (f *fakeOps) MoveDNS(context.Context, Plan) (bool, error) {
	return f.dns, f.step("dns")
}
func (f *fakeOps) MoveVPN(context.Context, Plan) (bool, error) {
	return false, f.step("vpn")
}

func (f *fakeOps) CopyLibrary(_ context.Context, _ Plan, name string) error {
	return f.step("library " + name)
}

func (f *fakeOps) CopyStored(context.Context, Plan, func(string)) error {
	return f.step("copy stored")
}

func (f *fakeOps) SwitchStored(_ context.Context, _ Plan, server string, _ func(string)) error {
	return f.step("switch " + server)
}

func (f *fakeOps) TellGuests(context.Context, Plan, func(string)) error { return f.step("tell guests") }
func (f *fakeOps) CopyGuests(context.Context, Plan, func(string)) error { return f.step("copy guests") }
func (f *fakeOps) SwitchGuests(context.Context, Plan, func(string)) error {
	return f.step("switch guests")
}

func (f *fakeOps) MoveEdge(context.Context, Plan) (bool, error) {
	return true, f.step("edge")
}

func plan() Plan {
	items := []Item{{Name: "photos", Title: "Photos", Size: 280 << 30, Way: Backup}, {Name: "mealie", Title: "Mealie", Size: 1 << 30, Way: Copy},
		{Name: "plex", Title: "Plex", Size: -1, Way: Remove}, {Name: "vault", Title: "Vaultwarden", Size: 40 << 20, Way: Copy}}
	Order(items)
	return Plan{Phase: Moving, Old: "n-1", OldName: "nuc", New: "n-2", NewName: "nuc-2025", Services: items}
}

// A node is replaced: backups, the services smallest first (unknown sizes
// last), then the DNS server and VPN; no hand-over.
func TestRunNode(t *testing.T) {
	ctx := context.Background()
	s := &memSettings{}
	ops := &fakeOps{this: "n-0", dns: true}
	Save(ctx, s, plan())
	r := &Runner{Settings: s, Ops: ops}
	r.Run(ctx)
	want := []string{"backups", "move vault copy", "move mealie copy", "move photos backup", "remove plex", "dns", "vpn", "take-over"}
	if !slices.Equal(ops.did, want) {
		t.Fatalf("steps\n got %q\nwant %q", ops.did, want)
	}
	p, _, _ := Load(ctx, s)
	if p.Phase != Done || p.Finished.IsZero() || !strings.Contains(p.Log[len(p.Log)-1].Text, "Everything has moved") {
		t.Errorf("not done: %+v", p)
	}
	if !slices.ContainsFunc(p.Log, func(l Line) bool { return l.Text == "The lab's DNS server is on nuc-2025 now" }) {
		t.Errorf("the DNS server's move isn't in the log: %+v", p.Log)
	}
}

// Libraries are copied first, after the backup and before any service.
func TestRunCopiesLibraries(t *testing.T) {
	ctx := context.Background()
	s := &memSettings{}
	ops := &fakeOps{this: "n-0", fail: map[string]error{"library films": errors.New("nuc-2025: /srv doesn't exist")}}
	p := plan()
	p.Libraries = []Library{{Name: "music", Title: "Music", Size: 48 << 30}, {Name: "films", Title: "Films", Size: -1}}
	Save(ctx, s, p)
	r := &Runner{Settings: s, Ops: ops}
	r.Run(ctx)
	if p, _, _ = Load(ctx, s); p.Err != "The replacement stopped while copying the media library Films: nuc-2025: /srv doesn't exist" {
		t.Fatalf("after the failure: %+v", p)
	}
	p.Err, ops.did = "", nil
	Save(ctx, s, p)
	r.Run(ctx)
	if want := []string{"library films", "move vault copy", "move mealie copy", "move photos backup", "remove plex", "dns", "vpn", "take-over"}; !slices.Equal(ops.did, want) {
		t.Fatalf("trying again\n got %q\nwant %q", ops.did, want)
	}
	if p.Now = LibraryStep("music"); p.Status() != "copying the media library Music" {
		t.Errorf("status: %q", p.Status())
	}
}

// Backups kept on the old server's disk: copied after the libraries,
// then each other server switched over before any service moves; the old
// server's own are copied but not switched (the take-over carries on in
// them). A failed switch stops the plan, and Try again carries on there.
func TestRunCopiesStored(t *testing.T) {
	ctx := context.Background()
	s := &memSettings{}
	ops := &fakeOps{this: "n-0", fail: map[string]error{"switch n-5": errors.New("Roostack can't reach nas-box")}}
	p := plan()
	p.Libraries = []Library{{Name: "music", Title: "Music", Size: 1}}
	p.Stored = []Stored{{Server: "n-4", Name: "pi", Folder: "n-4", Size: 190 << 30}, {Server: "n-5", Name: "nas-box", Folder: "n-5", Size: -1},
		{Server: "n-0", Name: "nuc", Folder: "n-0", Size: 85 << 30, Own: true}}
	Save(ctx, s, p)
	r := &Runner{Settings: s, Ops: ops}
	r.Run(ctx)
	if p, _, _ = Load(ctx, s); p.Err != "The replacement stopped while switching nas-box's backups to nuc-2025: Roostack can't reach nas-box" {
		t.Fatalf("after the failure: %+v", p)
	}
	if want := []string{"backups", "library music", "copy stored", "switch n-4", "switch n-5"}; !slices.Equal(ops.did, want) {
		t.Fatalf("first\n got %q\nwant %q", ops.did, want)
	}
	p.Err, ops.did = "", nil
	Save(ctx, s, p)
	r.Run(ctx)
	if want := []string{"switch n-5", "move vault copy", "move mealie copy", "move photos backup", "remove plex", "dns", "vpn", "take-over"}; !slices.Equal(ops.did, want) {
		t.Fatalf("trying again\n got %q\nwant %q", ops.did, want)
	}
	p, _, _ = Load(ctx, s)
	if !slices.ContainsFunc(p.Log, func(l Line) bool { return l.Text == "pi backs up to nuc-2025 now" }) {
		t.Errorf("the switch isn't in the log: %+v", p.Log)
	}
	if own, ok := p.OwnStore(); !ok || own.Server != "n-0" {
		t.Errorf("own store: %+v %v", own, ok)
	}
	if p.Now = StoredStep("n-4"); p.Status() != "switching pi's backups to nuc-2025" {
		t.Errorf("status: %q", p.Status())
	}
}

// Other labs' backups: told, copied, and switched after other servers'
// backups and before any service moves; with none copied, only told.
func TestRunMovesGuests(t *testing.T) {
	ctx := context.Background()
	s := &memSettings{}
	ops := &fakeOps{this: "n-0", fail: map[string]error{"switch guests": errors.New("nuc-2025 can't be reached")}}
	p := plan()
	p.Stored = []Stored{{Server: "n-4", Name: "pi", Folder: "n-4"}}
	p.Guests = []Guest{{ID: 1, Name: "Mum's lab", User: "g1", Size: 38 << 30, Copy: true}, {ID: 2, Name: "Jo's lab", User: "g2"}}
	Save(ctx, s, p)
	r := &Runner{Settings: s, Ops: ops}
	r.Run(ctx)
	if p, _, _ = Load(ctx, s); p.Err != "The replacement stopped while switching other labs to nuc-2025: nuc-2025 can't be reached" {
		t.Fatalf("after the failure: %+v", p)
	}
	if want := []string{"backups", "copy stored", "switch n-4", "tell guests", "copy guests", "switch guests"}; !slices.Equal(ops.did, want) {
		t.Fatalf("first\n got %q\nwant %q", ops.did, want)
	}
	p.Err, ops.did = "", nil
	Save(ctx, s, p)
	r.Run(ctx)
	if want := []string{"switch guests", "move vault copy", "move mealie copy", "move photos backup", "remove plex", "dns", "vpn", "take-over"}; !slices.Equal(ops.did, want) {
		t.Fatalf("trying again\n got %q\nwant %q", ops.did, want)
	}
	if p.Now = StepGuestsCopy; p.Status() != "copying other labs' backups to nuc-2025" {
		t.Errorf("status: %q", p.Status())
	}

	// None copied: told only.
	s, ops = &memSettings{}, &fakeOps{this: "n-0"}
	p = plan()
	p.Guests = []Guest{{ID: 2, Name: "Jo's lab", User: "g2"}}
	Save(ctx, s, p)
	(&Runner{Settings: s, Ops: ops}).Run(ctx)
	if slices.Contains(ops.did, "copy guests") || slices.Contains(ops.did, "switch guests") || !slices.Contains(ops.did, "tell guests") {
		t.Errorf("none copied: %q", ops.did)
	}
}

// The old server is the lab's edge: the way in moves after the VPN, and a
// failure there stops the plan until Try again.
func TestRunMovesEdge(t *testing.T) {
	ctx := context.Background()
	s := &memSettings{}
	ops := &fakeOps{this: "n-0", fail: map[string]error{"edge": errors.New("That server can't be the way in")}}
	p := plan()
	p.Edge, p.EdgeTo, p.EdgeName = true, "n-2", "nuc-2025"
	Save(ctx, s, p)
	r := &Runner{Settings: s, Ops: ops}
	r.Run(ctx)
	if p, _, _ = Load(ctx, s); p.Err != "The replacement stopped while moving the way in for public services: That server can't be the way in" {
		t.Fatalf("after the failure: %+v", p)
	}
	p.Err, ops.did = "", nil
	Save(ctx, s, p)
	r.Run(ctx)
	if want := []string{"edge", "take-over"}; !slices.Equal(ops.did, want) {
		t.Fatalf("trying again\n got %q\nwant %q", ops.did, want)
	}
	p, _, _ = Load(ctx, s)
	if !slices.ContainsFunc(p.Log, func(l Line) bool { return l.Text == "Visitors to public services are coming in through nuc-2025 now" }) {
		t.Errorf("the way in's move isn't in the log: %+v", p.Log)
	}
	if p.EdgeTo = ""; p.EdgeWay() != "through port forwarding at home" {
		t.Errorf("EdgeWay: %q", p.EdgeWay())
	}
}

// A step that fails stops the plan there; trying again carries on from it,
// without repeating what was done.
func TestRunFailsAndTriesAgain(t *testing.T) {
	ctx := context.Background()
	s := &memSettings{}
	ops := &fakeOps{this: "n-0", fail: map[string]error{"move mealie copy": errors.New("nuc-2025 stopped answering")}}
	Save(ctx, s, plan())
	r := &Runner{Settings: s, Ops: ops}
	r.Run(ctx)
	p, _, _ := Load(ctx, s)
	if p.Err != "The replacement stopped while moving Mealie: nuc-2025 stopped answering" || p.Running() || !p.Did(ServiceStep("vault")) || p.Did(ServiceStep("mealie")) {
		t.Fatalf("after the failure: %+v", p)
	}
	ops.did = nil
	p.Err = ""
	Save(ctx, s, p)
	r.Run(ctx)
	if want := []string{"move mealie copy", "move photos backup", "remove plex", "dns", "vpn", "take-over"}; !slices.Equal(ops.did, want) {
		t.Fatalf("trying again\n got %q\nwant %q", ops.did, want)
	}
	// Taking the backups over fails: trying again does only that.
	p, _, _ = Load(ctx, s)
	p.Phase, p.Done = Moving, slices.DeleteFunc(p.Done, func(d string) bool { return d == StepTakeOver })
	Save(ctx, s, p)
	ops.did, ops.fail = nil, map[string]error{"take-over": errors.New("Roostack Cloud didn't answer")}
	r.Run(ctx)
	if p, _, _ = Load(ctx, s); p.Err != "The replacement stopped while handing nuc's backups to nuc-2025: Roostack Cloud didn't answer" {
		t.Fatalf("after the take-over failed: %+v", p)
	}
	p.Err = ""
	Save(ctx, s, p)
	ops.did = nil
	r.Run(ctx)
	if want := []string{"take-over"}; !slices.Equal(ops.did, want) {
		t.Fatalf("trying the take-over again\n got %q\nwant %q", ops.did, want)
	}
}

// Replacing the controller: the hand-over comes after the services, and
// the new controller carries on from it; if the old one took the job back,
// it stops there and says why.
func TestRunController(t *testing.T) {
	ctx := context.Background()
	s := &memSettings{}
	p := plan()
	p.Controller = true
	Save(ctx, s, p)
	old := &fakeOps{this: "n-1"}
	(&Runner{Settings: s, Ops: old}).Run(ctx)
	if want := []string{"backups", "move vault copy", "move mealie copy", "move photos backup", "remove plex", "handover"}; !slices.Equal(old.did, want) {
		t.Fatalf("on the old controller\n got %q\nwant %q", old.did, want)
	}
	saved := s.m[Key]
	// The new controller, which received the plan in the bundle.
	nw := &fakeOps{this: "n-2"}
	(&Runner{Settings: s, Ops: nw}).Run(ctx)
	if want := []string{"old-drive", "dns", "vpn", "take-over"}; !slices.Equal(nw.did, want) {
		t.Fatalf("on the new controller\n got %q\nwant %q", nw.did, want)
	}
	if p, _, _ := Load(ctx, s); p.Phase != Done || !p.Did(StepHandover) {
		t.Errorf("not done: %+v", p)
	}
	// The old controller took the job back instead.
	s.m[Key] = saved
	back := &fakeOps{this: "n-1", why: "nuc-2025 didn't answer as the lab controller within 4 minutes"}
	(&Runner{Settings: s, Ops: back}).Run(ctx)
	if p, _, _ := Load(ctx, s); p.Err != "The replacement stopped while making nuc-2025 the lab controller: nuc-2025 didn't answer as the lab controller within 4 minutes" || len(back.did) != 0 {
		t.Errorf("after taking the job back: %+v, %q", p, back.did)
	}
}

func TestOrder(t *testing.T) {
	items := []Item{{Name: "a", Size: -1}, {Name: "b", Size: 5}, {Name: "c", Size: 1}, {Name: "d", Size: -1}}
	Order(items)
	var got []string
	for _, it := range items {
		got = append(got, it.Name)
	}
	if want := []string{"c", "b", "a", "d"}; !slices.Equal(got, want) {
		t.Errorf("order %q, want %q", got, want)
	}
}

// The plan holds the lab's changes from its first step to its last,
// failures included, except for its own steps.
func TestPaused(t *testing.T) {
	ctx := context.Background()
	s := &memSettings{}
	if _, ok := Paused(ctx, s); ok {
		t.Fatal("paused without a plan")
	}
	for _, c := range []struct {
		phase, err string
		paused     bool
	}{{Joining, "", false}, {Moving, "", true}, {Moving, "it failed", true}, {Done, "", false}} {
		Save(ctx, s, Plan{Phase: c.phase, Err: c.err, OldName: "nuc", NewName: "nuc-2025"})
		if _, ok := Paused(ctx, s); ok != c.paused {
			t.Errorf("%s %q: paused %v", c.phase, c.err, ok)
		}
		if _, ok := Paused(Within(ctx), s); ok {
			t.Errorf("%s: the replacement's own step is paused", c.phase)
		}
	}
}
