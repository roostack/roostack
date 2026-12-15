package labnet

import (
	"context"
	"io"
	"log/slog"
	"net/netip"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"roostack.cloud/roostack/internal/agent"
	"roostack.cloud/roostack/internal/config"
	"roostack.cloud/roostack/internal/nodeid"
	"roostack.cloud/roostack/internal/store"
)

// A controller's certificate says it's the controller, and in which
// epoch; a node's says neither. One from before epochs counts as epoch 0.
func TestControllerEpoch(t *testing.T) {
	ca, err := LoadOrCreateCA(t.TempDir(), "home")
	if err != nil {
		t.Fatal(err)
	}
	id := Identity{Dir: t.TempDir()}
	csr, err := id.CSR("n-0000000003")
	if err != nil {
		t.Fatal(err)
	}
	_, c, err := ca.IssueController(csr, "n-0000000003", 3, netip.Addr{})
	if err != nil {
		t.Fatal(err)
	}
	if e, ok := ControllerEpoch(c); !ok || e != 3 {
		t.Errorf("controller certificate: epoch %d, %v; want 3", e, ok)
	}
	if len(c.IPAddresses) != 1 || !c.IPAddresses[0].Equal(ControllerAddr.AsSlice()) {
		t.Errorf("controller certificate addresses %v, want %s", c.IPAddresses, ControllerAddr)
	}
	_, c, _ = ca.Issue(csr, "n-0000000003", netip.MustParseAddr("100.96.0.3"))
	if e, ok := ControllerEpoch(c); ok {
		t.Errorf("a node's certificate counted as a controller's, epoch %d", e)
	}
	_, c, _ = ca.Issue(csr, "n-0000000001", ControllerAddr)
	if e, ok := ControllerEpoch(c); !ok || e != 0 {
		t.Errorf("a controller's certificate from before epochs: epoch %d, %v; want 0", e, ok)
	}

	// It still works for mutual TLS, by name.
	ctrl := Identity{Dir: t.TempDir()}
	csr, _ = ctrl.CSR("n-0000000001")
	cert, _, err := ca.IssueController(csr, "n-0000000001", 1, netip.Addr{})
	if err != nil {
		t.Fatal(err)
	}
	if err := ctrl.Save(cert, CertPEM(ca.Cert)); err != nil {
		t.Fatal(err)
	}
	node := newServer(t, ca, "n-0000000002", netip.MustParseAddr("100.96.0.2"))
	srv, _ := ctrl.ServerTLS()
	cli, _ := node.ClientTLS("n-0000000001")
	if peer, err := handshake(t, srv, cli); err != nil || peer != "n-0000000002" {
		t.Errorf("node → controller: peer %q, err %v", peer, err)
	}
}

// The controller renews its own certificate in the epoch it runs the lab
// in.
func TestRenewSelfKeepsEpoch(t *testing.T) {
	dir := t.TempDir()
	h := &Hub{StateDir: dir, LabName: func() string { return "home" }}
	h.Self.ID = "n-0000000001"
	if err := (Membership{Role: config.RoleController, Addr: ControllerAddr, PrefixBits: 24, Epoch: 4}).Save(dir); err != nil {
		t.Fatal(err)
	}
	id := Identity{Dir: IdentityDir(dir)}
	csr, _ := id.CSR("n-0000000001")
	pemBytes, err := h.RenewSelf(context.Background(), csr)
	if err != nil {
		t.Fatal(err)
	}
	c, err := parseCertPEM(pemBytes)
	if err != nil {
		t.Fatal(err)
	}
	if e, ok := ControllerEpoch(c); !ok || e != 4 {
		t.Errorf("renewed: epoch %d, %v; want 4", e, ok)
	}
}

const nextHubKey = "HIgo9xNzJMWLKASShiTqIybxZ0U3wGLiUeJ1PKf8ykw="

func TestFollowHandover(t *testing.T) {
	ctx := context.Background()
	node := func(t *testing.T, m Membership) string {
		dir := t.TempDir()
		if err := m.Save(dir); err != nil {
			t.Fatal(err)
		}
		return dir
	}
	h := Handover{Epoch: 1, ControllerID: "n-0000000003", HubKey: nextHubKey, HubEndpoint: "192.168.1.30:51820",
		Addr: netip.MustParseAddr("100.96.0.2"), PrefixBits: 24}

	t.Run("a node", func(t *testing.T) {
		dir := node(t, Membership{Role: config.RoleNode, Addr: netip.MustParseAddr("100.96.0.2"), PrefixBits: 24,
			ControllerID: "n-0000000001", ControllerAddr: ControllerAddr, LabName: "home", UI: "https://roost.example.com"})
		ag := &fakeAgent{}
		// Nothing to follow yet.
		if ok, err := Follow(ctx, dir, ag); ok || err != nil {
			t.Fatalf("follow without a hand-over: %v, %v", ok, err)
		}
		if err := h.SavePending(dir); err != nil {
			t.Fatal(err)
		}
		ok, err := Follow(ctx, dir, ag)
		if !ok || err != nil {
			t.Fatalf("follow: %v, %v", ok, err)
		}
		want := agent.WireGuard{Address: "100.96.0.2/24", Peers: []agent.Peer{{PublicKey: nextHubKey, Endpoint: "192.168.1.30:51820",
			Keepalive: Keepalive, AllowedIPs: []string{"100.96.0.0/24"}}}}
		if !reflect.DeepEqual(ag.last, want) {
			t.Errorf("WireGuard %+v\nwant %+v", ag.last, want)
		}
		m, _, _ := LoadMembership(dir)
		wantM := Membership{Role: config.RoleNode, Addr: netip.MustParseAddr("100.96.0.2"), PrefixBits: 24,
			ControllerID: "n-0000000003", ControllerAddr: ControllerAddr, Epoch: 1, LabName: "home", UI: "https://roost.example.com"}
		if m != wantM {
			t.Errorf("membership %+v\nwant %+v", m, wantM)
		}
		if _, ok, _ := LoadPending(dir); ok {
			t.Error("the hand-over is still pending")
		}
		// The same hand-over again is refused: it's no newer.
		if err := h.SavePending(dir); err == nil || !strings.Contains(err.Error(), "epoch 1") {
			t.Errorf("an old hand-over: %v", err)
		}
	})

	t.Run("the old controller", func(t *testing.T) {
		// It takes the address the next controller leaves, and becomes a
		// node of it.
		dir := node(t, Membership{Role: config.RoleController, Addr: ControllerAddr, PrefixBits: 24})
		ag := &fakeAgent{}
		old := h
		old.Addr, old.LabName, old.UI = netip.MustParseAddr("100.96.0.3"), "home", "https://roost.example.com"
		if err := old.SavePending(dir); err != nil {
			t.Fatal(err)
		}
		if ok, err := Follow(ctx, dir, ag); !ok || err != nil {
			t.Fatalf("follow: %v, %v", ok, err)
		}
		m, _, _ := LoadMembership(dir)
		if m.Role != config.RoleNode || m.Addr != old.Addr || m.ControllerID != "n-0000000003" || m.Epoch != 1 || m.LabName != "home" {
			t.Errorf("membership %+v", m)
		}
		if ag.last.Address != "100.96.0.3/24" || ag.last.Forward || ag.last.ListenPort != 0 {
			t.Errorf("WireGuard %+v", ag.last)
		}
	})

	t.Run("the next controller dials", func(t *testing.T) {
		dir := node(t, Membership{Role: config.RoleNode, Addr: netip.MustParseAddr("100.96.0.2"), PrefixBits: 24,
			ControllerID: "n-0000000001", ControllerAddr: ControllerAddr})
		ag := &fakeAgent{}
		dials := h
		dials.HubEndpoint = ""
		if err := dials.SavePending(dir); err != nil {
			t.Fatal(err)
		}
		if ok, err := Follow(ctx, dir, ag); !ok || err != nil {
			t.Fatalf("follow: %v, %v", ok, err)
		}
		if ag.last.ListenPort != agent.WireGuardPort || ag.last.Peers[0].Endpoint != "" || ag.last.Peers[0].Keepalive != 0 {
			t.Errorf("WireGuard %+v", ag.last)
		}
	})

	t.Run("refused", func(t *testing.T) {
		dir := node(t, Membership{Role: config.RoleNode, Addr: netip.MustParseAddr("100.96.0.2"), PrefixBits: 24,
			ControllerID: "n-0000000001", ControllerAddr: ControllerAddr, Epoch: 2})
		for name, bad := range map[string]func(*Handover){
			"not newer":       func(h *Handover) { h.Epoch = 2 },
			"no epoch":        func(h *Handover) { h.Epoch = 0 },
			"bad key":         func(h *Handover) { h.HubKey = "x" },
			"bad endpoint":    func(h *Handover) { h.HubEndpoint = "192.168.1.30" },
			"bad controller":  func(h *Handover) { h.ControllerID = "../x" },
			"controller addr": func(h *Handover) { h.Addr = ControllerAddr },
			"outside":         func(h *Handover) { h.Addr = netip.MustParseAddr("10.0.0.2") },
		} {
			x := h
			x.Epoch = 3
			bad(&x)
			if err := x.SavePending(dir); err == nil {
				t.Errorf("%s: accepted", name)
			}
		}
		if _, ok, _ := LoadPending(dir); ok {
			t.Error("a refused hand-over was kept")
		}
	})
}

// The controller works out what each server will follow: the next
// controller's key everywhere, the servers it dials dialled by the next
// one, and its own address for itself.
func TestPlanHandover(t *testing.T) {
	dir := t.TempDir()
	st, err := store.Open(filepath.Join(dir, "roostack.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	h := &Hub{StateDir: dir, LabName: func() string { return "home" }, Self: nodeid.Identity{ID: "n-0000000001", Name: "nuc"}, Store: st,
		Agent: &fakeAgent{}, Log: slog.New(slog.NewTextHandler(io.Discard, nil)), Now: time.Now, SwitchDelay: time.Millisecond,
		UI: "https://roost.example.com"}
	ctx := context.Background()
	join := func(id, endpoint, dial string) string {
		t.Helper()
		code, err := h.NewJoinCode(ctx, endpoint, dial)
		if err != nil {
			t.Fatal(err)
		}
		key, _ := agent.NewWireGuardKey()
		pub, _ := agent.WireGuardPublicKey(key)
		csr, _ := Identity{Dir: t.TempDir()}.CSR(id)
		if _, err := h.Join(ctx, JoinRequest{Token: code.Token, NodeID: id, Name: id, PublicKey: pub, CSR: csr}); err != nil {
			t.Fatal(err)
		}
		return pub
	}
	join("n-0000000002", "", "203.0.113.5:51820")             // a cloud server the controller dials: 100.96.0.2
	nextKey := join("n-0000000003", "192.168.1.10:51820", "") // at home: 100.96.0.3

	if _, err := h.PlanHandover(ctx, "n-0000000003", PlanOptions{Endpoint: ""}); err == nil {
		t.Error("a hand-over to a server the controller doesn't dial needs its address")
	}
	if _, err := h.PlanHandover(ctx, "n-0000000009", PlanOptions{Endpoint: "192.168.1.30:51820"}); err == nil {
		t.Error("a hand-over to a server not in the lab")
	}
	plan, err := h.PlanHandover(ctx, "n-0000000003", PlanOptions{Endpoint: "192.168.1.30:51820"})
	if err != nil {
		t.Fatal(err)
	}
	// The lab's first controller had ControllerAddr, so it takes a free
	// address (100.96.0.4), and backups at its store follow it there;
	// every other server keeps its own.
	base := Handover{Epoch: 1, ControllerID: "n-0000000003", HubKey: nextKey, PrefixBits: 24, LabName: "home", UI: "https://roost.example.com",
		Moved: netip.MustParseAddr("100.96.0.4")}
	cloud, own := base, base
	cloud.Addr, cloud.OldDials = netip.MustParseAddr("100.96.0.2"), true // dialled by the next controller, as by the old
	own.Addr, own.HubEndpoint = netip.MustParseAddr("100.96.0.4"), "192.168.1.30:51820"
	want := map[string]Handover{"n-0000000002": cloud, "n-0000000001": own}
	if !reflect.DeepEqual(plan, want) {
		t.Errorf("plan %+v\nwant %+v", plan, want)
	}

	// To the cloud server: the others dial it where the controller does.
	plan, err = h.PlanHandover(ctx, "n-0000000002", PlanOptions{Endpoint: ""})
	if err != nil {
		t.Fatal(err)
	}
	if plan["n-0000000003"].HubEndpoint != "203.0.113.5:51820" || plan["n-0000000001"].HubEndpoint != "203.0.113.5:51820" ||
		plan["n-0000000001"].Addr != netip.MustParseAddr("100.96.0.4") {
		t.Errorf("plan %+v", plan)
	}
}

// The server taking over gives itself a controller's certificate in the
// new epoch, from the lab's certificate authority it now has, and the
// controller's membership.
func TestBecome(t *testing.T) {
	dir := t.TempDir()
	if err := (Membership{Role: config.RoleNode, Addr: netip.MustParseAddr("100.96.0.3"), PrefixBits: 24, ControllerID: "n-0000000001",
		ControllerAddr: ControllerAddr}).Save(dir); err != nil {
		t.Fatal(err)
	}
	// Its backups are at the first controller's store, which moves to
	// 100.96.0.4 (found on two VMs, 2026-12-13: it backed up to itself).
	h := Handover{Epoch: 1, ControllerID: "n-0000000003", Addr: netip.MustParseAddr("100.96.0.3"), PrefixBits: 24, LabName: "home", Become: true,
		Moved: netip.MustParseAddr("100.96.0.4")}
	if err := h.SavePending(dir); err != nil {
		t.Fatal(err)
	}
	lab := config.Default()
	lab.Backup.Repository = "rest:http://100.96.0.1:8000/n-0000000003/lab-1"
	lab.Backup.Copies = []config.BackupCopy{{Repository: "rest:http://100.96.0.2:8000/n-0000000003/lab-2"}}
	if err := lab.Save(filepath.Join(dir, "lab.yaml")); err != nil {
		t.Fatal(err)
	}
	if _, err := Follow(context.Background(), dir, &fakeAgent{}); err == nil {
		t.Error("the server taking over followed someone")
	}
	if err := Become(context.Background(), dir, "n-0000000003", &fakeAgent{}); err == nil {
		t.Error("became the controller without the lab's certificate authority")
	}
	if _, err := LoadOrCreateCA(CADir(dir), "home"); err != nil {
		t.Fatal(err)
	}
	if err := Become(context.Background(), dir, "n-0000000003", &fakeAgent{}); err != nil {
		t.Fatal(err)
	}
	m, _, _ := LoadMembership(dir)
	// It keeps its own address; the hub adds the controller's beside it.
	if m.Role != config.RoleController || m.Addr != netip.MustParseAddr("100.96.0.3") || m.Epoch != 1 || m.ControllerID != "" {
		t.Errorf("membership %+v", m)
	}
	c, err := Identity{Dir: IdentityDir(dir)}.Cert()
	if err != nil {
		t.Fatal(err)
	}
	if e, ok := ControllerEpoch(c); !ok || e != 1 || c.Subject.CommonName != "n-0000000003" || len(c.IPAddresses) != 2 {
		t.Errorf("certificate: %s, epoch %d, %v, addresses %v", c.Subject.CommonName, e, ok, c.IPAddresses)
	}
	if _, ok, _ := LoadPending(dir); ok {
		t.Error("the hand-over is still pending")
	}
	got, _ := config.Load(filepath.Join(dir, "lab.yaml"))
	if got.Backup.Repository != "rest:http://100.96.0.4:8000/n-0000000003/lab-1" ||
		got.Backup.Copies[0].Repository != "rest:http://100.96.0.2:8000/n-0000000003/lab-2" {
		t.Errorf("backups after taking over: %s, copy %s", got.Backup.Repository, got.Backup.Copies[0].Repository)
	}
	// Its own address can't be the controller's.
	bad := h
	bad.Addr = ControllerAddr
	if err := bad.Validate(); err == nil {
		t.Error("a server taking over keeps an address of its own")
	}
}

// A controller that took the job over keeps its own address beside the
// controller's: the hub has both, it hands over keeping its own, and a
// new server never gets it.
func TestHubOwnAddress(t *testing.T) {
	dir := t.TempDir()
	st, err := store.Open(filepath.Join(dir, "roostack.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	if err := (Membership{Role: config.RoleController, Addr: netip.MustParseAddr("100.96.0.2"), PrefixBits: 24, Epoch: 1}).Save(dir); err != nil {
		t.Fatal(err)
	}
	ag := &fakeAgent{}
	h := &Hub{StateDir: dir, LabName: func() string { return "home" }, Self: nodeid.Identity{ID: "n-0000000003", Name: "nuc-2025"}, Store: st,
		Agent: ag, Log: slog.New(slog.NewTextHandler(io.Discard, nil)), Now: time.Now, SwitchDelay: time.Millisecond}
	ctx := context.Background()
	if err := h.SyncPeers(ctx); err != nil {
		t.Fatal(err)
	}
	if ag.last.Address != "100.96.0.2/24" || ag.last.Extra != "100.96.0.1/24" {
		t.Errorf("hub addresses %q and %q", ag.last.Address, ag.last.Extra)
	}
	if a, err := h.freeAddr(ctx); err != nil || a != netip.MustParseAddr("100.96.0.3") {
		t.Errorf("free address %s, %v: its own must be skipped", a, err)
	}
	// Handing over again, it keeps its own: nothing moves.
	key, _ := agent.NewWireGuardKey()
	pub, _ := agent.WireGuardPublicKey(key)
	if err := st.AddJoinCode(ctx, store.JoinCode{TokenHash: "t", Addr: "100.96.0.3", PublicKey: pub, Expires: time.Now().Add(time.Hour)}); err != nil {
		t.Fatal(err)
	}
	if _, err := st.Join(ctx, "t", store.Server{ID: "n-0000000001", Name: "nuc", PublicKey: pub}, time.Now()); err != nil {
		t.Fatal(err)
	}
	plan, err := h.PlanHandover(ctx, "n-0000000001", PlanOptions{Endpoint: "192.168.1.20:51820"})
	if err != nil {
		t.Fatal(err)
	}
	if own := plan["n-0000000003"]; own.Addr != netip.MustParseAddr("100.96.0.2") || own.Moved.IsValid() || own.Epoch != 2 {
		t.Errorf("its own hand-over: %+v", own)
	}
}

// Backups at the old controller's store follow it to its new address;
// others don't change.
func TestMovedStore(t *testing.T) {
	to := netip.MustParseAddr("100.96.0.4")
	for in, want := range map[string]string{
		"rest:http://100.96.0.1:8000/n-0000000002/lab-1": "rest:http://100.96.0.4:8000/n-0000000002/lab-1",
		"rest:http://100.96.0.2:8000/n-0000000002/lab-1": "rest:http://100.96.0.2:8000/n-0000000002/lab-1",
		"rest:http://100.96.0.10:8000/x":                 "rest:http://100.96.0.10:8000/x",
		"/srv/roostack/backups/roostack/lab-1/n-1":       "/srv/roostack/backups/roostack/lab-1/n-1",
		"s3:https://s3.example.com/bucket/lab-1":         "s3:https://s3.example.com/bucket/lab-1",
	} {
		if got := MovedStore(in, to); got != want {
			t.Errorf("MovedStore(%q) = %q, want %q", in, got, want)
		}
	}
}

// endpointsAgent is a fakeAgent that says where it last reached each peer.
type endpointsAgent struct {
	fakeAgent
	endpoints map[string]string
}

func (a *endpointsAgent) WireGuardStatus(context.Context, string) (agent.WireGuardStatus, error) {
	return agent.WireGuardStatus{Configured: true, Endpoints: a.endpoints}, nil
}

const oldHubKey = "b2xkb2xkb2xkb2xkb2xkb2xkb2xkb2xkb2xkb2xkb2w="

// A server that follows the next controller keeps its way back to the old
// one: if the next one never answers, it follows the old one again in the
// next epoch, at the address it reached it before, and backups at the old
// one's store go back to ControllerAddr.
func TestFollowBack(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	if err := (Membership{Role: config.RoleNode, Addr: netip.MustParseAddr("100.96.0.2"), PrefixBits: 24, ControllerID: "n-0000000001",
		ControllerAddr: ControllerAddr, LabName: "home"}).Save(dir); err != nil {
		t.Fatal(err)
	}
	lab := config.Default()
	lab.Paths.StateDir = dir
	lab.Backup.Repository = "rest:http://100.96.0.1:8000/n-0000000002/lab-1"
	if err := lab.Save(filepath.Join(dir, "lab.yaml")); err != nil {
		t.Fatal(err)
	}
	ag := &endpointsAgent{endpoints: map[string]string{oldHubKey: "192.168.1.20:51820"}}
	h := Handover{Epoch: 1, ControllerID: "n-0000000003", HubKey: nextHubKey, HubEndpoint: "192.168.1.30:51820",
		Addr: netip.MustParseAddr("100.96.0.2"), PrefixBits: 24, Moved: netip.MustParseAddr("100.96.0.4"), OldKey: oldHubKey}
	if err := h.SavePending(dir); err != nil {
		t.Fatal(err)
	}
	if ok, err := Follow(ctx, dir, ag); !ok || err != nil {
		t.Fatalf("follow: %v, %v", ok, err)
	}
	if got, _ := config.Load(filepath.Join(dir, "lab.yaml")); got.Backup.Repository != "rest:http://100.96.0.4:8000/n-0000000002/lab-1" {
		t.Errorf("backups after following: %s", got.Backup.Repository)
	}
	fb, standDown, ok := LoadFallback(dir)
	if !ok || !standDown.IsZero() || fb.Epoch != 2 || fb.ControllerID != "n-0000000001" || fb.HubKey != oldHubKey ||
		fb.HubEndpoint != "192.168.1.20:51820" || fb.Returned != h.Moved {
		t.Fatalf("the way back: %+v, %v, %v", fb, standDown, ok)
	}
	// A server that took the job over and stands down: its certificate as
	// a node, kept aside by Become, is back.
	id := Identity{Dir: IdentityDir(dir)}
	os.WriteFile(id.certFile(), []byte("controller certificate"), 0o644)
	os.WriteFile(nodeCertAside(dir), []byte("node certificate"), 0o600)
	if ok, err := FollowBack(ctx, dir, ag); !ok || err != nil {
		t.Fatalf("follow back: %v, %v", ok, err)
	}
	if got, _ := os.ReadFile(id.certFile()); string(got) != "node certificate" {
		t.Errorf("its certificate after coming back: %q", got)
	}
	if _, err := os.Stat(nodeCertAside(dir)); err == nil {
		t.Error("its node certificate is still kept aside")
	}
	m, _, _ := LoadMembership(dir)
	if m.ControllerID != "n-0000000001" || m.Epoch != 2 || m.Addr != netip.MustParseAddr("100.96.0.2") {
		t.Errorf("membership after coming back: %+v", m)
	}
	if ag.last.Peers[0].PublicKey != oldHubKey || ag.last.Peers[0].Endpoint != "192.168.1.20:51820" {
		t.Errorf("WireGuard after coming back: %+v", ag.last)
	}
	if got, _ := config.Load(filepath.Join(dir, "lab.yaml")); got.Backup.Repository != "rest:http://100.96.0.1:8000/n-0000000002/lab-1" {
		t.Errorf("backups after coming back: %s", got.Backup.Repository)
	}
	if _, _, ok := LoadFallback(dir); ok {
		t.Error("the way back is still kept after using it")
	}
	// It expires.
	saveFallback(dir, fallback{Handover: fb, Until: time.Now().Add(-time.Minute)})
	if _, _, ok := LoadFallback(dir); ok {
		t.Error("an expired way back")
	}
}

// The server taking over keeps its way back too, with when it stands down
// unless the old controller confirms it.
func TestBecomeStandDown(t *testing.T) {
	dir := t.TempDir()
	if err := (Membership{Role: config.RoleNode, Addr: netip.MustParseAddr("100.96.0.3"), PrefixBits: 24, ControllerID: "n-0000000001",
		ControllerAddr: ControllerAddr}).Save(dir); err != nil {
		t.Fatal(err)
	}
	h := Handover{Epoch: 1, ControllerID: "n-0000000003", Addr: netip.MustParseAddr("100.96.0.3"), PrefixBits: 24, LabName: "home",
		OldKey: oldHubKey, OldDials: true, Become: true}
	if err := h.SavePending(dir); err != nil {
		t.Fatal(err)
	}
	if _, err := LoadOrCreateCA(CADir(dir), "home"); err != nil {
		t.Fatal(err)
	}
	// Its certificate as a node, which the old controller recorded.
	id := Identity{Dir: IdentityDir(dir)}
	if err := os.MkdirAll(id.Dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(id.certFile(), []byte("node certificate"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := Become(context.Background(), dir, "n-0000000003", &fakeAgent{}); err != nil {
		t.Fatal(err)
	}
	if aside, _ := os.ReadFile(nodeCertAside(dir)); string(aside) != "node certificate" {
		t.Errorf("its node certificate wasn't kept aside: %q", aside)
	}
	fb, at, ok := LoadFallback(dir)
	if !ok || at.IsZero() || time.Until(at) > TakeBackAfter || fb.ControllerID != "n-0000000001" || fb.HubEndpoint != "" || fb.Epoch != 2 {
		t.Errorf("its way back: %+v, stands down at %v, %v", fb, at, ok)
	}
	if err := ClearFallback(dir); err != nil {
		t.Fatal(err)
	}
	if _, _, ok := LoadFallback(dir); ok {
		t.Error("confirmed, but still standing down")
	}
	if _, err := os.Stat(nodeCertAside(dir)); err == nil {
		t.Error("confirmed, but its node certificate is still kept")
	}
}

// From a cloud controller to a server at home: the new one dials every
// server, so none needs an address for it, and each is told to listen and
// remembers it (Membership.Dialled), its port opened at once.
func TestPlanDialsAll(t *testing.T) {
	dir := t.TempDir()
	st, err := store.Open(filepath.Join(dir, "roostack.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	h := &Hub{StateDir: dir, LabName: func() string { return "home" }, Self: nodeid.Identity{ID: "n-0000000001", Name: "vps"}, Store: st,
		Agent: &fakeAgent{}, Log: slog.New(slog.NewTextHandler(io.Discard, nil)), Now: time.Now, SwitchDelay: time.Millisecond}
	ctx := context.Background()
	for _, id := range []string{"n-0000000002", "n-0000000003"} {
		code, err := h.NewJoinCode(ctx, "203.0.113.5:51820", "")
		if err != nil {
			t.Fatal(err)
		}
		key, _ := agent.NewWireGuardKey()
		pub, _ := agent.WireGuardPublicKey(key)
		csr, _ := Identity{Dir: t.TempDir()}.CSR(id)
		if _, err := h.Join(ctx, JoinRequest{Token: code.Token, NodeID: id, Name: id, PublicKey: pub, CSR: csr}); err != nil {
			t.Fatal(err)
		}
	}
	// n-0000000003 is at home and takes over; n-0000000002 is another cloud
	// server, which it will dial.
	opts := PlanOptions{OldDial: "203.0.113.5:51820", Dials: map[string]string{"n-0000000002": "203.0.113.6:51820"}, OldKey: oldHubKey}
	plan, err := h.PlanHandover(ctx, "n-0000000003", opts)
	if err != nil {
		t.Fatalf("no address needed when it dials every server: %v", err)
	}
	if x := plan["n-0000000002"]; x.HubEndpoint != "" || x.WireGuard().ListenPort != agent.WireGuardPort {
		t.Errorf("the other cloud server: %+v", x)
	}
	if x := plan["n-0000000001"]; x.HubEndpoint != "" {
		t.Errorf("the old controller: %+v", x)
	}
	// Without the old controller's address, an endpoint is needed again.
	opts.OldDial = ""
	if _, err := h.PlanHandover(ctx, "n-0000000003", opts); err == nil {
		t.Error("nowhere to reach the new controller, and it doesn't dial the old one")
	}

	// A server told to listen opens its port at once, and remembers.
	node := t.TempDir()
	if err := (Membership{Role: config.RoleNode, Addr: netip.MustParseAddr("100.96.0.2"), PrefixBits: 24, ControllerID: "n-0000000001",
		ControllerAddr: ControllerAddr}).Save(node); err != nil {
		t.Fatal(err)
	}
	if err := plan["n-0000000002"].SavePending(node); err != nil {
		t.Fatal(err)
	}
	ag := &openingAgent{}
	if ok, err := Follow(ctx, node, ag); !ok || err != nil {
		t.Fatalf("follow: %v, %v", ok, err)
	}
	if m, _, _ := LoadMembership(node); !m.Dialled || !ag.opened {
		t.Errorf("dialled %v, port opened %v", m.Dialled, ag.opened)
	}
}

// openingAgent is a fakeAgent that can open WireGuard's port.
type openingAgent struct {
	fakeAgent
	opened bool
}

func (a *openingAgent) AllowWireGuardJoin(context.Context) error {
	a.opened = true
	return nil
}
