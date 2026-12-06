package manager

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http/httptest"
	"net/netip"
	"slices"
	"sync"
	"testing"
	"time"

	"roostack.cloud/roostack/authkit"
	"roostack.cloud/roostack/internal/activity"
	"roostack.cloud/roostack/internal/agent"
	"roostack.cloud/roostack/internal/labnet"
	"roostack.cloud/roostack/internal/nodeid"
	"roostack.cloud/roostack/internal/store/storetest"
)

// Other labs' backups on the server being replaced: listed, each lab told
// (a lab not copied removed, so it hears storage has ended), copied while
// they carry on, then their storage paused on the old server, the last
// pass deleting what they pruned, and opened on the new one, whose key and
// address they're told. The old server keeps answering them.
func TestSwitchGuests(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	m, _ := newManager(t)
	m.Lab.NodeID, m.Lab.OverlayAddr = "n-0000000001", "100.96.0.1"
	local(m).ID = nodeid.Identity{ID: "n-0000000001", Name: "nuc"}
	const oldID, newID = "n-0000000002", "n-0000000003"
	oldMv := &storeMover{files: map[string]map[string]string{}}
	newMv := &storeMover{files: map[string]map[string]string{}, from: oldMv}
	old := &storeRemote{&idRemote{&fakeRemote{settings: &fakeServerSettings{}}, nodeid.Identity{ID: oldID, Name: "old"}, "100.96.0.2"}, oldMv}
	nw := &storeRemote{&idRemote{&fakeRemote{settings: &fakeServerSettings{}}, nodeid.Identity{ID: newID, Name: "new"}, "100.96.0.3"}, newMv}
	m.Others = func() []RemoteServer { return []RemoteServer{old, nw} }
	m.Registry = &fakeRegistry{}
	m.Activity = activity.New()
	local(m).Activity = m.Activity
	st := storetest.Open(t)
	m.BackupStore, m.Settings = st, st
	x := m.Guests()
	x.Records = st
	x.Hub = &labnet.GuestHub{LabName: func() string { return "Smiths' lab" }, Store: st, Agent: x.GuestLinkAgent(),
		Log: slog.New(slog.NewTextHandler(io.Discard, nil)), Now: time.Now}
	st.SetSetting(ctx, guestServerKey, oldID)
	var invs []labnet.StorageInvite
	for _, name := range []string{"Mum's lab", "Jo's lab"} {
		inv, err := x.Hub.NewInvite(ctx, name, 50<<30, "203.0.113.7:51821")
		if err != nil {
			t.Fatal(err)
		}
		if _, err := st.JoinGuest(ctx, authkit.HashToken(inv.Token), "SGVsbG8sIFdpcmVHdWFyZCBndWVzdCBrZXkhISEhISE=", time.Now()); err != nil {
			t.Fatal(err)
		}
		invs = append(invs, inv)
	}
	mum, jo := invs[0].User, invs[1].User
	oldMv.files[GuestFolder(mum)] = map[string]string{"s1/lab/config": "c", "s1/lab/index/a": "old index"}

	guests := m.replaceGuests(ctx, oldID)
	if len(guests) != 2 || guests[0].Name != "Jo's lab" || guests[1].Name != "Mum's lab" || guests[1].Follows {
		t.Fatalf("guests: %+v", guests)
	}
	if m.replaceGuests(ctx, newID) != nil {
		t.Error("guests listed for a server that doesn't keep them")
	}
	var joID int64
	for _, g := range guests {
		if g.User == jo {
			joID = g.ID
		}
	}

	if err := m.TellGuests(ctx, oldID, newID, []string{mum}, []int64{joID}); err != nil {
		t.Fatal(err)
	}
	mv, ok := m.GuestMove(ctx)
	if !ok || mv.From != oldID || mv.To != newID || !slices.Equal(mv.Guests, []string{mum}) || mv.Done || mv.HostKey != "" {
		t.Fatalf("the move: %+v", mv)
	}
	all, _ := st.Guests(ctx, time.Now())
	for _, g := range all {
		if g.User() == jo && g.Removed.IsZero() || g.User() == mum && !g.Removed.IsZero() {
			t.Errorf("%s removed at %v", g.Name, g.Removed)
		}
	}

	if _, err := m.SyncStore(ctx, oldID, newID, GuestFolder(mum)); err != nil {
		t.Fatal(err)
	}
	// Mum's lab prunes and backs up meanwhile.
	delete(oldMv.files[GuestFolder(mum)], "s1/lab/index/a")
	oldMv.files[GuestFolder(mum)]["s1/lab/index/b"] = "new index"
	defer func(d time.Duration) { guestsStop = d }(guestsStop)
	guestsStop = 0
	var said []string
	if err := m.SwitchGuests(ctx, oldID, newID, "198.51.100.4:51821", func(s string) { said = append(said, s) }); err != nil {
		t.Fatal(err)
	}
	if got := newMv.files[GuestFolder(mum)]; len(got) != 2 || got["s1/lab/index/b"] != "new index" || got["s1/lab/index/a"] != "" {
		t.Errorf("mum's folder on new: %v", got)
	}
	if x.GuestServer(ctx) != newID || len(nw.guestLink) == 0 {
		t.Errorf("hosting on %s, new's link %v", x.GuestServer(ctx), nw.guestLink)
	}
	mv, _ = m.GuestMove(ctx)
	if !mv.Done || mv.Endpoint != "198.51.100.4:51821" || mv.HostKey == "" {
		t.Errorf("the move after: %+v", mv)
	}
	if v, _ := st.Setting(ctx, guestsEndpointSetting); v != "198.51.100.4:51821" {
		t.Errorf("the address other labs reach: %q", v)
	}
	// The old server keeps answering them, without their stores; the
	// new one runs those.
	m.Apply()
	if a := old.last; a.GuestAddr == "" || len(a.Guests) != 0 {
		t.Errorf("old's assignment: %q %+v", a.GuestAddr, a.Guests)
	}
	if a := nw.last; a.GuestAddr == "" || len(a.Guests) != 1 {
		t.Errorf("new's assignment: %q %+v", a.GuestAddr, a.Guests)
	}
	if err := m.SwitchGuests(ctx, oldID, newID, "198.51.100.4:51821", func(string) {}); err != nil {
		t.Errorf("again: %v", err)
	}
	if err := m.EndGuestMove(ctx); err != nil {
		t.Fatal(err)
	}
	m.Apply()
	if old.last.GuestAddr != "" {
		t.Error("old still answers other labs after the move ended")
	}
}

// linkRecorder is this lab's WireGuard, as a guest of another lab.
type linkRecorder struct {
	mu   sync.Mutex
	last agent.WireGuard
	n    int
}

func (l *linkRecorder) ApplyWireGuard(_ context.Context, wg agent.WireGuard) (string, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.last, l.n = wg, l.n+1
	return "HIgo9xNzJMWLKASShiTqIybxZ0U3wGLiUeJ1PKf8ykw=", nil
}
func (l *linkRecorder) WireGuardStatus(context.Context, string) (agent.WireGuardStatus, error) {
	return agent.WireGuardStatus{Address: "10.250.7.2/32"}, nil
}
func (l *linkRecorder) RemoveWireGuard(context.Context, string) error { return nil }
func (l *linkRecorder) ApplyLinks(context.Context, agent.Links) error { return nil }

// A lab storing at another follows it to its new server: it hears the
// move (a notice), switches its link once the backups are there (keeping
// its own key), or once the old server has stopped answering for a while
// after saying where they're going.
// Not parallel: it points labnet.GuestAPI, which TestRemoteStorageServerUsers
// also does, at its own host.
func TestFollowGuestMove(t *testing.T) {
	ctx := context.Background()
	hst := storetest.Open(t)
	hub := &labnet.GuestHub{LabName: func() string { return "Mum's lab" }, Store: hst, Agent: hostAgent{},
		Log: slog.New(slog.NewTextHandler(io.Discard, nil)), Now: time.Now}
	inv, err := hub.NewInvite(ctx, "Sam's lab", 10<<30, "203.0.113.7:51821")
	if err != nil {
		t.Fatal(err)
	}
	api := httptest.NewServer(hub.Handler())
	defer api.Close()
	url := api.URL
	defer func(f func(netip.Addr) string) { labnet.GuestAPI = f }(labnet.GuestAPI)
	labnet.GuestAPI = func(netip.Addr) string { return url }

	m, _ := newManager(t)
	m.Lab.NodeID = "n-0000000001"
	m.Registry = &fakeRegistry{}
	m.Activity = activity.New()
	links := &linkRecorder{}
	m.LinkAgent = links
	st := storetest.Open(t)
	m.BackupStore, m.Settings = st, st
	if err := m.AddRemoteStorage(ctx, inv.String()); err != nil {
		t.Fatal(err)
	}
	r := m.RemoteStorages(ctx)[0]
	setMove := func(mv labnet.GuestMoveState) {
		b, _ := json.Marshal(mv)
		hst.SetSetting(ctx, labnet.GuestMoveKey, string(b))
	}
	applies := links.n

	setMove(labnet.GuestMoveState{From: "a", To: "b", Guests: []string{inv.User}})
	if _, err := m.RemoteUsage(ctx, r); err != nil {
		t.Fatal(err)
	}
	if ms := m.MovingStorages(ctx); len(ms) != 1 || ms[0].HostName != "Mum's lab" || !ms[0].Moved.IsZero() {
		t.Fatalf("moving: %+v", ms)
	}
	// Where they're going, before they're there: no switch yet.
	setMove(labnet.GuestMoveState{From: "a", To: "b", Guests: []string{inv.User},
		GuestMove: labnet.GuestMove{Endpoint: "198.51.100.4:51821", HostKey: "TmV3IGhvc3Qga2V5IG9uIHRoZSBuZXcgc2VydmVyISE="}})
	m.RemoteUsage(ctx, m.RemoteStorages(ctx)[0])
	if links.n != applies {
		t.Fatal("switched before the backups were there")
	}
	setMove(labnet.GuestMoveState{From: "a", To: "b", Guests: []string{inv.User},
		GuestMove: labnet.GuestMove{Endpoint: "198.51.100.4:51821", HostKey: "TmV3IGhvc3Qga2V5IG9uIHRoZSBuZXcgc2VydmVyISE=", Done: true}})
	m.RemoteUsage(ctx, m.RemoteStorages(ctx)[0])
	wg := links.last
	if links.n != applies+1 || wg.Interface != r.Iface || wg.JoinKey != "" || wg.NewKey || wg.Address != "10.250.7.2/32" ||
		len(wg.Peers) != 1 || wg.Peers[0].PublicKey != "TmV3IGhvc3Qga2V5IG9uIHRoZSBuZXcgc2VydmVyISE=" ||
		wg.Peers[0].Endpoint != "198.51.100.4:51821" || !slices.Equal(wg.Peers[0].AllowedIPs, []string{inv.HostAddr.String() + "/32"}) {
		t.Fatalf("the link: %+v", wg)
	}
	if ms := m.MovingStorages(ctx); len(ms) != 1 || ms[0].Moved.IsZero() || ms[0].Endpoint != "198.51.100.4:51821" {
		t.Errorf("after switching: %+v", ms)
	}
	m.RemoteUsage(ctx, m.RemoteStorages(ctx)[0])
	if links.n != applies+1 {
		t.Error("switched twice")
	}

	// A second move whose old server stops answering before it's done.
	setMove(labnet.GuestMoveState{From: "b", To: "c", Guests: []string{inv.User},
		GuestMove: labnet.GuestMove{Endpoint: "192.0.2.9:51821", HostKey: "VGhpcmQgaG9zdCBrZXksIGZvciB0aGUgc2Vjb25kISE="}})
	m.RemoteUsage(ctx, m.RemoteStorages(ctx)[0])
	url = "http://127.0.0.1:1" // nothing answers
	r = m.RemoteStorages(ctx)[0]
	m.RemoteUsage(ctx, r)
	if links.n != applies+1 {
		t.Fatal("switched at the first silence")
	}
	m.remoteMu.Lock()
	m.remoteSilent[r.Ref] = time.Now().Add(-remoteSilence - time.Minute)
	m.remoteMu.Unlock()
	m.RemoteUsage(ctx, r)
	if links.n != applies+2 || links.last.Peers[0].Endpoint != "192.0.2.9:51821" {
		t.Errorf("after a long silence: %+v", links.last)
	}
}
