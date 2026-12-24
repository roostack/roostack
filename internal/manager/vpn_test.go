package manager

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"roostack.cloud/roostack/internal/agent"
	"roostack.cloud/roostack/internal/auth"
	"roostack.cloud/roostack/internal/config"
	"roostack.cloud/roostack/internal/store"
)

// fakePeople is the store's VPN devices and who may use what.
type fakePeople struct {
	devices []store.VPNDevice
	cannot  map[string]int64 // service → the person who may not use it
}

func (f *fakePeople) VPNDevices(context.Context) ([]store.VPNDevice, error) { return f.devices, nil }

func (f *fakePeople) CanUse(_ context.Context, service string, userID int64) (bool, error) {
	return f.cannot[service] != userID, nil
}

// fakeVPNLinks is the agent's WireGuard, keeping the VPN's interface.
type fakeVPNLinks struct {
	mu  sync.Mutex
	wg  *agent.WireGuard
	off int
}

func (f *fakeVPNLinks) ApplyWireGuard(_ context.Context, wg agent.WireGuard) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.wg = &wg
	return "c2VydmVyLWtleS1zZXJ2ZXIta2V5LXNlcnZlci1rZXk=", nil
}

func (f *fakeVPNLinks) WireGuardStatus(context.Context, string) (agent.WireGuardStatus, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return agent.WireGuardStatus{Configured: f.wg != nil}, nil
}

func (f *fakeVPNLinks) RemoveWireGuard(context.Context, string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.wg = nil
	f.off++
	return nil
}

func (f *fakeVPNLinks) ApplyLinks(context.Context, agent.Links) error { return nil }

// The lab's VPN (SPEC.md §10.11): turned on, the controller runs its
// interface with every device as a peer; each device reaches the services
// its person may use, Roostack's pages and SSH only as its person's role
// allows, and its traffic goes on only as the Owner allows; turned off,
// the interface stops.
func TestVPN(t *testing.T) {
	m, _ := newManager(t)
	ctx := context.Background()
	m.Lab.Firewall.SSH = config.SSHFromLAN
	local(m).Lab = m.Lab
	fw, links := &fakeFirewall{}, &fakeVPNLinks{}
	local(m).Firewall, local(m).Links = fw, links
	people := &fakePeople{cannot: map[string]int64{"forgejo": 2}, devices: []store.VPNDevice{
		{UserID: 1, Role: auth.RoleOwner, PublicKey: "a2V5LWEta2V5LWEta2V5LWEta2V5LWEta2V5LWEta2U=", Address: "100.96.128.2",
			Pages: true, SSH: true, Internet: true},
		{UserID: 2, Role: auth.RoleMember, PublicKey: "a2V5LWIta2V5LWIta2V5LWIta2V5LWIta2V5LWIta2U=", Address: "100.96.128.3",
			Pages: true, SSH: true, Home: true, Internet: true},
	}}
	m.People = people
	addForgejo(t, m)
	m.Install(ctx, "forgejo", forgejoRequest())
	m.Wait()
	if links.wg != nil {
		t.Fatal("the VPN's interface while it's off")
	}

	if err := m.SetVPN(config.VPN{On: true, HomeNetwork: true}); err != nil {
		t.Fatal(err)
	}
	m.Wait()
	if links.wg == nil || links.wg.Iface() != agent.PeopleInterface || links.wg.ListenPort != agent.PeoplePort || len(links.wg.Peers) != 2 ||
		!links.wg.Forward || links.wg.Peers[1].AllowedIPs[0] != "100.96.128.3/32" {
		t.Fatalf("the interface: %+v", links.wg)
	}
	last := fw.applied[len(fw.applied)-1].People
	if last == nil || last.Port != agent.PeoplePort || !slices.Equal(last.Home, []string{"100.96.128.3"}) || len(last.Internet) != 0 {
		t.Errorf("the firewall: %+v", last)
	}
	// Both at once, once the Owner allows the internet too.
	if err := m.SetVPN(config.VPN{On: true, HomeNetwork: true, Internet: true}); err != nil {
		t.Fatal(err)
	}
	m.Wait()
	if both := fw.applied[len(fw.applied)-1].People; !slices.Equal(both.Home, []string{"100.96.128.3"}) ||
		!slices.Equal(both.Internet, []string{"100.96.128.2", "100.96.128.3"}) {
		t.Errorf("the home network and the internet: %+v", both)
	}
	if err := m.SetVPN(config.VPN{On: true, HomeNetwork: true}); err != nil {
		t.Fatal(err)
	}
	m.Wait()
	ssh := slices.IndexFunc(last.Rules, func(r agent.DeviceRule) bool { return r.Port == 22 })
	if ssh < 0 || !slices.Equal(last.Rules[ssh].Devices, []string{"100.96.128.2"}) {
		t.Errorf("SSH for the Owner's device only: %+v", last.Rules)
	}
	main, _ := os.ReadFile(filepath.Join(m.Lab.Paths.CaddyDir(), "Caddyfile"))
	site, _ := os.ReadFile(filepath.Join(m.Lab.Paths.CaddySitesDir(), "forgejo.caddy"))
	// Forgejo has no single sign-on here, so who may use it isn't chosen:
	// every device reaches it.
	if !strings.Contains(string(main), "100.112.0.0/12 100.96.128.2\n") || !strings.Contains(string(site), "100.96.128.2 100.96.128.3") {
		t.Errorf("Caddy: pages for the Owner's device, Forgejo for every device:\n%s\n%s", main, site)
	}

	// With single sign-on on, Forgejo is for whoever may use it.
	if err := m.SetSSO(ctx, "forgejo", true, false); err != nil {
		t.Fatal(err)
	}
	m.Wait()
	site, _ = os.ReadFile(filepath.Join(m.Lab.Paths.CaddySitesDir(), "forgejo.caddy"))
	if strings.Contains(string(site), "100.96.128.3") || !strings.Contains(string(site), "100.96.128.2") {
		t.Errorf("Forgejo with single sign-on, for the Owner only:\n%s", site)
	}

	if err := m.SetVPN(config.VPN{}); err != nil {
		t.Fatal(err)
	}
	m.Wait()
	// Stopped, its key kept for when it's turned on again.
	if links.wg == nil || !links.wg.Down || len(links.wg.Peers) != 0 || links.off != 0 || fw.applied[len(fw.applied)-1].People != nil {
		t.Errorf("turned off: %+v %+v", links.wg, fw.applied[len(fw.applied)-1].People)
	}
}

// Through Roostack Cloud's relay (SPEC.md §10.11): while public visitors
// come in through it and devices connect to the controller at home, the
// relay carries the VPN, and devices connect at Cloud's port once Cloud
// has given one; never for a VPN that's off.
func TestVPNThroughRelay(t *testing.T) {
	m, _ := newManager(t)
	ctx := context.Background()
	local(m).Firewall, local(m).Links = &fakeFirewall{}, &fakeVPNLinks{}
	m.People = &fakePeople{}
	port := 0
	m.Relay.VPN = func() (string, int) { return "r-test.relay.roost.test", port }
	if err := m.SetVPN(config.VPN{On: true}); err != nil {
		t.Fatal(err)
	}
	m.Wait()
	if m.VPNRelayed() {
		t.Error("relayed without the relay")
	}
	if w := m.VPNWay(ctx); !w.AtHome || w.Relayed || w.RelayOn {
		t.Errorf("at home: %+v", w)
	}
	if err := m.saveLab(func(l *config.Lab) { l.Public.Relay = true }); err != nil {
		t.Fatal(err)
	}
	if !m.VPNRelayed() {
		t.Error("not relayed with the relay on")
	}
	// Until Cloud has said which port, devices are given the home's way.
	if w := m.VPNWay(ctx); !w.AtHome || w.Relayed || !w.RelayOn || !strings.HasSuffix(w.Endpoint, ":51822") {
		t.Errorf("before Cloud's port: %+v", w)
	}
	port = 40123
	if w := m.VPNWay(ctx); w.AtHome || !w.Relayed || w.Endpoint != "r-test.relay.roost.test:40123" {
		t.Errorf("through the relay: %+v", w)
	}
	if err := m.SetVPN(config.VPN{}); err != nil {
		t.Fatal(err)
	}
	m.Wait()
	if m.VPNRelayed() {
		t.Error("a VPN that's off is relayed")
	}
}

// Through a cloud server (SPEC.md §10.11): the Owner chooses it; it runs
// the VPN's interface and passes devices on to the controller over its
// link, which carries the lab's address; the other servers' links carry
// the devices' range; the controller's network is told; the controller
// doesn't run the interface.
func TestVPNElsewhere(t *testing.T) {
	m, home, vps, _ := setUpLinks(t)
	ctx := context.Background()
	m.UpdateLab = func(change func(*config.Lab)) error { change(&m.Lab); return nil }
	m.Lab.DNS.LANIP = "192.168.1.20"
	var mu sync.Mutex
	synced := 0
	m.SyncNetwork = func(context.Context) error { mu.Lock(); synced++; mu.Unlock(); return nil }
	syncs := func() int {
		deadline := time.Now().Add(5 * time.Second)
		for {
			mu.Lock()
			n := synced
			mu.Unlock()
			if n > 0 || time.Now().After(deadline) {
				return n
			}
			time.Sleep(10 * time.Millisecond)
		}
	}
	m.People = &fakePeople{devices: []store.VPNDevice{{UserID: 1, Role: auth.RoleOwner, PublicKey: "a2V5LWEta2V5LWEta2V5LWEta2V5LWEta2V5LWEta2U=",
		Address: "100.96.128.2", SSH: true}}}
	if err := m.SetVPN(config.VPN{On: true, Server: "n-0000000002"}); err == nil {
		t.Error("a server the internet can't reach")
	}
	if err := m.SetVPN(config.VPN{On: true, Server: "n-0000000003"}); err != nil {
		t.Fatal(err)
	}
	m.Wait()
	if n := syncs(); n != 1 || m.VPNElsewhere() != "n-0000000003" {
		t.Errorf("synced %d, elsewhere %q", n, m.VPNElsewhere())
	}
	vps.mu.Lock()
	va := vps.last
	vps.mu.Unlock()
	home.mu.Lock()
	ha := home.last
	home.mu.Unlock()
	if va.People == nil || va.People.ListenPort != agent.PeoplePort || len(va.People.Peers) != 1 || ha.People != nil {
		t.Fatalf("the interface: vps %+v, home %+v", va.People, ha.People)
	}
	if va.Links == nil || !slices.Contains(va.Links.ToController, "192.168.1.20/32") || slices.Contains(va.Links.ToController, "100.96.128.0/17") {
		t.Errorf("vps's link: %+v", va.Links)
	}
	if ha.Links == nil || !slices.Equal(ha.Links.ToController, []string{"100.96.128.0/17"}) {
		t.Errorf("home's link: %+v", ha.Links)
	}
	// The lab's servers aren't passed on to: SSH there is a rule of its own.
	if d := va.Lab.Devices; !d.Elsewhere || !slices.Contains(d.PassOn, "192.168.1.20/32") || slices.Contains(d.PassOn, "100.96.0.0/17") {
		t.Errorf("devices: %+v", d)
	}
	if !va.Links.PassesOn || ha.Links.PassesOn {
		t.Errorf("who forwards the answers back: vps %v, home %v", va.Links.PassesOn, ha.Links.PassesOn)
	}
	if w := m.VPNWay(ctx); w.Endpoint != "203.0.113.7:51822" || w.AtHome || w.Chosen != "n-0000000003" || len(w.Servers) != 2 {
		t.Errorf("the way in: %+v", w)
	}

	// Back to the controller: the network is told again.
	if err := m.SetVPN(config.VPN{On: true}); err != nil {
		t.Fatal(err)
	}
	m.Wait()
	for deadline := time.Now().Add(5 * time.Second); syncs() < 2 && time.Now().Before(deadline); {
		time.Sleep(10 * time.Millisecond)
	}
	if n := syncs(); n != 2 || m.VPNElsewhere() != "" {
		t.Errorf("back: synced %d", n)
	}
	// Turning it off works whatever the server it was on has become
	// (here one the internet can't reach).
	if err := m.SetVPN(config.VPN{Server: "n-0000000002"}); err != nil {
		t.Errorf("turning it off: %v", err)
	}
	m.Wait()
}

// Moving the VPN off the controller, Roostack's network is updated as
// soon as the controller's own VPN interface has stopped: until then the
// agent refuses the devices' range on the other server's link.
func TestSyncNetworkRetries(t *testing.T) {
	m, _ := newManager(t)
	wait := syncNetworkWait
	syncNetworkWait = time.Millisecond
	t.Cleanup(func() { syncNetworkWait = wait })
	tries := 0
	m.SyncNetwork = func(context.Context) error {
		if tries++; tries < 3 {
			return errors.New("100.96.128.0/17 is already routed elsewhere on this server")
		}
		return nil
	}
	m.syncNetwork()
	if tries != 3 {
		t.Errorf("tried %d times", tries)
	}
}

// A lab on the internet that allowed its devices the home network while it
// was at home doesn't send them into its provider's network.
func TestVPNHomeNetworkOnInternet(t *testing.T) {
	m, _ := newManager(t)
	m.People = &fakePeople{devices: []store.VPNDevice{
		{UserID: 1, Role: auth.RoleOwner, PublicKey: "a2V5LWEta2V5LWEta2V5LWEta2V5LWEta2V5LWEta2U=", Address: "100.96.128.2", Home: true}}}
	for _, network := range []string{config.NetworkHome, config.NetworkInternet} {
		m.Lab.Network, m.Lab.VPN = network, config.VPN{On: true, HomeNetwork: true}
		home := network == config.NetworkHome
		d, wg := m.vpnReach(context.Background(), m.VPN(), nil)
		if (len(d.Home) == 1) != home || wg.Forward != home {
			t.Errorf("%s: devices reaching the home network %v, forwarding %v", network, d.Home, wg.Forward)
		}
		if way := m.VPNWay(context.Background()); !home && len(way.HomeNetworks) > 0 {
			t.Errorf("%s: a device's settings name %v", network, way.HomeNetworks)
		}
	}
}
