package firewall

import (
	"fmt"
	"net/netip"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"roostack.cloud/roostack/internal/agent"
	"roostack.cloud/roostack/internal/config"
	"roostack.cloud/roostack/internal/generate"
	"roostack.cloud/roostack/internal/labdns"
	"roostack.cloud/roostack/internal/trust"
)

func TestDesired(t *testing.T) {
	lab := config.Default()
	if fw, ok := Desired(lab, nil, Roles{}); !ok || !fw.Unchosen || fw.SetupPort != 0 {
		t.Error("no firewall until the Owner has chosen SSH access")
	}
	lab.Firewall.SSH = config.SSHOff
	fw, ok := Desired(lab, []*generate.Output{{Service: "forgejo", HostPorts: []generate.HostPort{
		{Name: "ssh", Port: 2222, Protocol: "tcp", Exposure: "private"}}}}, Roles{})
	if !ok || fw.SSHFrom != agent.FromOff {
		t.Fatalf("fw = %+v", fw)
	}
	want := agent.Rule{Port: 2222, Proto: "tcp", For: trust.Home, Reason: "forgejo ssh"}
	if !slices.Contains(fw.Allow, want) || fw.Validate() != nil {
		t.Errorf("package port rule missing or invalid: %+v", fw.Allow)
	}
	if len(fw.Forward) != 0 {
		t.Error("forwarding only on the hub")
	}
	// The hub forwards backups to another server's store, nothing else.
	lab.OverlayAddr = "100.96.0.1"
	fw, _ = Desired(lab, nil, Roles{})
	if len(fw.Forward) != 1 || fw.Forward[0].Port != generate.StoragePort || fw.Validate() != nil {
		t.Errorf("hub forward = %+v", fw.Forward)
	}
	// The lab's own edge goes to Caddy's edge listener; a relay edge is
	// the agent's business (its interface).
	lab.EdgeAddrs = []string{"100.96.0.2/32", "100.81.0.9/32"}
	fw, _ = Desired(lab, nil, Roles{})
	if !slices.Equal(fw.Edges, []string{"100.96.0.2"}) || fw.Validate() != nil {
		t.Errorf("edges = %v", fw.Edges)
	}
}

// TestDesiredRoles: what a server does beyond its services opens a way in
// for the right class only (internal/trust).
func TestDesiredRoles(t *testing.T) {
	lab := config.Default()
	lab.Firewall.SSH = config.SSHFromLAN
	lab.OverlayAddr = "100.96.0.1"
	fw, _ := Desired(lab, nil, Roles{Hub: true, Members: []string{"100.96.0.2"}, Store: true, ProxyPorts: []int{8200},
		GuestAddr: "100.100.5.1", Guests: []generate.GuestStorage{{User: "g1", Addr: "100.100.5.2", Port: 8100}, {User: "old", Port: 8102}},
		LinksListen: true})
	if err := fw.Validate(); err != nil {
		t.Fatal(err)
	}
	if fw.JoinPort != 8471 || !slices.Equal(fw.Members, []string{"100.96.0.2"}) {
		t.Errorf("join port %d, members %v", fw.JoinPort, fw.Members)
	}
	for _, want := range []agent.Rule{
		{Port: generate.StoragePort, Proto: "tcp", For: trust.Servers, Reason: "backup store"},
		{Port: generate.StorageAdminPort, Proto: "tcp", For: trust.Servers, Reason: "backup store"},
		{Port: 8200, Proto: "tcp", For: trust.Servers, Reason: "backups to another lab"},
		{Port: agent.GuestsPort, Proto: "udp", For: trust.Anyone, Reason: "storage for other labs (wireguard)"},
		{Port: 8472, Proto: "tcp", For: trust.Guests, Reason: "storage for other labs"},
		{Port: 8100, Proto: "tcp", For: trust.Guests, Source: "100.100.5.2", Reason: "storage for g1"},
		{Port: 8101, Proto: "tcp", For: trust.Guests, Source: "100.100.5.2", Reason: "storage for g1"},
		{Port: agent.WireGuardPort, Proto: "udp", For: trust.Anyone, Reason: "roostack direct links between servers"},
	} {
		if !slices.Contains(fw.Allow, want) {
			t.Errorf("missing %+v in %+v", want, fw.Allow)
		}
	}
	// A guest without an address (an older controller) gets no store port.
	for _, r := range fw.Allow {
		if r.Port == 8102 {
			t.Errorf("a guest without an address: %+v", r)
		}
	}
	// A hub with no other servers yet: everyone there is joining.
	if fw, _ := Desired(lab, nil, Roles{Hub: true}); fw.JoinPort != 8471 || len(fw.Members) != 0 {
		t.Errorf("a hub alone: join port %d, members %v", fw.JoinPort, fw.Members)
	}
}

func TestSSHClients(t *testing.T) {
	dir := t.TempDir()
	ProcTCP, ProcTCP6 = filepath.Join(dir, "tcp"), filepath.Join(dir, "tcp6")
	t.Cleanup(func() { ProcTCP, ProcTCP6 = "/proc/net/tcp", "/proc/net/tcp6" })
	// Listening on :22, a session from 192.168.86.20, one from 10.0.2.2,
	// and an outgoing connection to someone else's port 22.
	os.WriteFile(ProcTCP, []byte(`  sl  local_address rem_address   st tx_queue rx_queue
   0: 00000000:0016 00000000:0000 0A 00000000:00000000 00:00000000 00000000     0
   1: 0F02000A:0016 1456A8C0:C350 01 00000000:00000000 02:000A3E2F 00000000     0
   2: 0F02000A:0016 0202000A:D431 01 00000000:00000000 02:000A3E2F 00000000     0
   3: 0F02000A:9C40 08080808:0016 01 00000000:00000000 02:000A3E2F 00000000  1000
`), 0o644)
	// An IPv4-mapped session from 203.0.113.9 over the IPv6 socket.
	os.WriteFile(ProcTCP6, []byte(`  sl  local_address                         remote_address                        st
   0: 0000000000000000FFFF00000F02000A:0016 0000000000000000FFFF0000097100CB:D000 01 00000000:00000000
`), 0o644)
	got, err := SSHClients()
	if err != nil {
		t.Fatal(err)
	}
	want := []netip.Addr{netip.MustParseAddr("10.0.2.2"), netip.MustParseAddr("192.168.86.20"), netip.MustParseAddr("203.0.113.9")}
	if !slices.Equal(got, want) {
		t.Errorf("got %v, want %v", got, want)
	}
	if cut := CutsOff(config.SSHFromLAN, got, netip.Addr{}); !slices.Equal(cut, want[2:]) {
		t.Errorf("home network only cuts off %v", cut)
	}
	if cut := CutsOff(config.SSHOff, got, netip.Addr{}); len(cut) != 3 {
		t.Errorf("off cuts off %v", cut)
	}
	if cut := CutsOff(config.SSHFromAny, got, netip.Addr{}); len(cut) != 0 {
		t.Errorf("anywhere cuts off %v", cut)
	}
}

// Of the lab's servers, only the controller reaches SSH over Roostack's
// network, whatever the choice but "Nobody" (SPEC.md §10.2); a device on
// the lab's VPN reaching SSH has its own rule, which only Nobody ends.
func TestCutsOffServers(t *testing.T) {
	ctrl, other, device := netip.MustParseAddr("100.96.0.1"), netip.MustParseAddr("100.96.0.4"), netip.MustParseAddr("100.96.128.9")
	clients := []netip.Addr{ctrl, other, device}
	for choice, want := range map[string][]netip.Addr{config.SSHFromLAN: {other}, config.SSHFromAny: {other},
		config.SSHOff: clients} {
		if cut := CutsOff(choice, clients, ctrl); !slices.Equal(cut, want) {
			t.Errorf("%s cuts off %v, want %v", choice, cut, want)
		}
	}
	// On the controller (no controller to keep), every server is cut off.
	if cut := CutsOff(config.SSHFromAny, clients, netip.Addr{}); !slices.Equal(cut, []netip.Addr{ctrl, other}) {
		t.Errorf("on the controller: %v", cut)
	}
	lab := config.Default()
	lab.OverlayAddr = "100.96.0.4"
	if Controller(lab).IsValid() {
		t.Error("the controller has no controller to let in")
	}
	lab.Role = config.RoleNode
	lab.Firewall.SSH = config.SSHFromLAN
	if Controller(lab) != ctrl {
		t.Errorf("a node's controller is %v", Controller(lab))
	}
	if fw, _ := Desired(lab, nil, Roles{}); fw.Controller != "100.96.0.1" || fw.Validate() != nil {
		t.Errorf("a node's firewall lets in %q", fw.Controller)
	}
	// A node's web services: from the controller only, not every server
	// in the lab.
	fw, _ := Desired(lab, []*generate.Output{{Service: "immich", Ports: []int{20001}}}, Roles{})
	rules := fw.Ruleset()
	if !strings.Contains(rules, `ip saddr 100.96.0.1 tcp dport 20001 accept`) || strings.Contains(rules, `100.96.0.0/17 tcp dport 20001`) {
		t.Errorf("a node's web port:\n%s", rules)
	}
}

// TestDesiredSetupPort: the setup pages' port follows Roles.SetupPort,
// for the home network, whether or not the Owner has chosen the firewall;
// a node leaves it alone until then (SPEC.md §6.3.2).
func TestDesiredSetupPort(t *testing.T) {
	lab := config.Default()
	fw, ok := Desired(lab, nil, Roles{SetupPort: config.SetupPort})
	if !ok || !fw.Unchosen || fw.SetupPort != config.SetupPort || fw.Validate() != nil {
		t.Errorf("unchosen, during setup: %+v %v", fw, ok)
	}
	fw, ok = Desired(lab, nil, Roles{})
	if !ok || !fw.Unchosen || fw.SetupPort != 0 {
		t.Errorf("unchosen, after setup: %+v %v (the table goes)", fw, ok)
	}
	lab.Firewall.SSH = config.SSHFromLAN
	fw, ok = Desired(lab, nil, Roles{SetupPort: config.SetupPort})
	if !ok || fw.Unchosen || fw.SetupPort != config.SetupPort || fw.Validate() != nil {
		t.Errorf("chosen, during setup: %+v", fw)
	}
	if fw, _ := Desired(lab, nil, Roles{}); fw.SetupPort != 0 {
		t.Errorf("chosen, after setup: %+v", fw)
	}
	node := config.Default()
	node.Role = config.RoleNode
	// A server that joined has the whole firewall from the start, with
	// SSH from anywhere until its Remote access is chosen.
	if fw, ok := Desired(node, nil, Roles{}); !ok || fw.Unchosen || fw.SSHFrom != agent.FromAny || fw.Validate() != nil {
		t.Errorf("a node without a choice: %+v %v", fw, ok)
	}
}

// TestDesiredClosed: closing public access completely (SPEC.md §6.16)
// leaves Caddy's web ports to the home network, and opening it again
// gives them back to anyone; package ports are left as they were.
func TestDesiredClosed(t *testing.T) {
	lab := config.Default()
	lab.Firewall.SSH = config.SSHFromLAN
	lab.Public.Pause.Closed = &config.Closed{}
	pub := agent.Rule{Port: 2222, Proto: "tcp", For: trust.Anyone, Reason: "forgejo ssh"}
	fw, _ := Desired(lab, []*generate.Output{{Service: "forgejo", HostPorts: []generate.HostPort{
		{Name: "ssh", Port: 2222, Protocol: "tcp", Exposure: "public"}}}}, Roles{})
	if !fw.Closed || !slices.Contains(fw.Allow, pub) || fw.Validate() != nil {
		t.Fatalf("closed: %+v", fw)
	}
	for _, r := range fw.Allow {
		if (r.Port == 80 || r.Port == 443) && r.For != trust.Home {
			t.Errorf("%d/%s for %s while closed", r.Port, r.Proto, r.For)
		}
	}
	open := WithClosed(fw, false)
	if open.Closed || !slices.Equal(open.Allow, append(agent.DefaultFirewall().Allow, pub)) {
		t.Errorf("opened again: %+v", open.Allow)
	}
	if fw.Allow[0].For != trust.Home {
		t.Error("WithClosed changed the firewall it was given")
	}
	if u := WithClosed(agent.Firewall{Unchosen: true}, true); u.Closed || u.Validate() != nil {
		t.Error("an unchosen firewall stays as it is")
	}
}

// A server whose public names come in through Roostack Cloud's relay
// over its own tunnel (SPEC.md §10.5): Caddy's web ports for the home
// network only, also after public access is closed and opened again; a
// public package port stays open, as the relay doesn't carry it. The
// controller's own firewall doesn't take it.
func TestDesiredRelayed(t *testing.T) {
	lab := config.Default()
	lab.Firewall.SSH = config.SSHFromLAN
	lab.Role = config.RoleNode
	pub := agent.Rule{Port: 2222, Proto: "tcp", For: trust.Anyone, Reason: "forgejo ssh"}
	services := []*generate.Output{{Service: "forgejo", HostPorts: []generate.HostPort{{Name: "ssh", Port: 2222, Protocol: "tcp", Exposure: "public"}}}}
	if !lab.IsNode() {
		t.Fatal("the lab isn't a server's")
	}
	fw, _ := Desired(lab, services, Roles{Relayed: true})
	web := func(fw agent.Firewall) []trust.Class {
		var out []trust.Class
		for _, r := range fw.Allow {
			if r.Port == 80 || r.Port == 443 {
				out = append(out, r.For)
			}
		}
		return out
	}
	if !fw.Relayed || fw.Closed || !slices.Contains(fw.Allow, pub) || len(web(fw)) == 0 || fw.Validate() != nil {
		t.Fatalf("relayed: %+v", fw)
	}
	for _, c := range web(WithClosed(WithClosed(fw, true), false)) {
		if c != trust.Home {
			t.Errorf("a web port for %s while relayed: %v", c, web(fw))
		}
	}
	lab.Role = config.Default().Role
	if fw, _ := Desired(lab, services, Roles{Relayed: true}); fw.Relayed || slices.Contains(web(fw), trust.Home) {
		t.Errorf("the controller: %+v", fw.Allow)
	}
}

// The lab's VPN (SPEC.md §10.11): a home-only port for the devices whose
// person may use its service, SSH for those ticked unless it's Nobody,
// and on the server they connect to, its port and where their traffic
// may go.
func TestDesiredPeople(t *testing.T) {
	lab := config.Default()
	lab.Firewall.SSH = config.SSHFromLAN
	services := []*generate.Output{{Service: "forgejo", HostPorts: []generate.HostPort{
		{Name: "ssh", Port: 2222, Protocol: "tcp", Exposure: "private"}, {Name: "git", Port: 9418, Protocol: "tcp", Exposure: "public"}}}}
	if fw, _ := Desired(lab, services, Roles{}); fw.People != nil {
		t.Errorf("no devices: %+v", fw.People)
	}
	lab.Devices = config.Devices{Services: map[string][]string{"forgejo": {"100.96.128.2"}}, SSH: []string{"100.96.128.3"},
		Home: []string{"100.96.128.2"}, Internet: []string{"100.96.128.3"}}
	fw, _ := Desired(lab, services, Roles{})
	p := fw.People
	if p == nil || p.Port != 0 || len(p.Home) != 0 || len(p.Rules) != 2 ||
		!slices.Equal(p.Rules[0].Devices, []string{"100.96.128.2"}) || p.Rules[0].Port != 2222 || p.Rules[1].Port != 22 {
		t.Fatalf("another server: %+v", p)
	}
	fw, _ = Desired(lab, services, Roles{VPN: true})
	if p := fw.People; p.Port != agent.PeoplePort || !slices.Equal(p.Internet, []string{"100.96.128.3"}) || fw.Validate() != nil {
		t.Errorf("the VPN's server: %+v", p)
	}
	lab.Firewall.SSH = config.SSHOff
	if fw, _ := Desired(lab, services, Roles{}); len(fw.People.Rules) != 1 {
		t.Errorf("SSH for nobody: %+v", fw.People.Rules)
	}
}

// A package port with a well-known outside port (DNS's 53) asks the agent
// to send it on, for those who may reach the port.
func TestOutsidePortRule(t *testing.T) {
	lab := config.Default()
	lab.Firewall.SSH = config.SSHFromLAN
	fw, _ := Desired(lab, []*generate.Output{{Service: "pihole", HostPorts: []generate.HostPort{
		{Name: "dns", Port: 20053, Protocol: "udp", Exposure: "private", Outside: 53}}}}, Roles{})
	i := slices.IndexFunc(fw.Allow, func(r agent.Rule) bool { return r.Reason == "pihole dns" })
	if i < 0 || fw.Allow[i].From != 53 || fw.Allow[i].For != trust.Home || fw.Validate() != nil {
		t.Errorf("rules: %+v %v", fw.Allow, fw.Validate())
	}
}

// TestDesiredEdgePorts: a public port the lab's edge sends on is taken
// from the edge on the controller, and from the controller on another
// server at home; the edge's own services need nothing more (SPEC.md
// §10.5).
func TestDesiredEdgePorts(t *testing.T) {
	services := []*generate.Output{{Service: "rustdesk", HostPorts: []generate.HostPort{
		{Name: "id", Port: 31116, Protocol: "tcp", Exposure: "public"},
		{Name: "web", Port: 31118, Protocol: "tcp", Exposure: "private"}}}}
	forwards := []agent.PortForward{{Port: 31116, Proto: "tcp", To: "100.96.0.2", FromEdge: true, Reason: "rustdesk id"}}
	lab := config.Default()
	lab.Firewall.SSH = config.SSHFromLAN
	lab.OverlayAddr = "100.96.0.1"
	lab.EdgeAddrs = []string{"100.96.0.3/32"}
	for _, c := range []struct {
		name, role, addr string
		roles            Roles
		want             []trust.Class
	}{
		{"controller", "", "100.96.0.1", Roles{PortForwards: forwards}, []trust.Class{trust.Edge}},
		// From the controller, or straight from the edge when it serves
		// directly over a link of its own with it.
		{"server at home", config.RoleNode, "100.96.0.2", Roles{}, []trust.Class{trust.Controller, trust.Edge}},
		{"the edge", config.RoleNode, "100.96.0.3", Roles{}, nil},
	} {
		lab.Role, lab.OverlayAddr = c.role, c.addr
		fw, _ := Desired(lab, services, c.roles)
		if err := fw.Validate(); err != nil {
			t.Fatalf("%s: %v", c.name, err)
		}
		var from []trust.Class
		for _, r := range fw.Allow {
			if r.Port == 31116 && r.For != trust.Anyone {
				from = append(from, r.For)
			}
			if r.Port == 31118 && (r.For == trust.Edge || r.For == trust.Controller) {
				t.Errorf("%s: a home-only port is sent on: %+v", c.name, r)
			}
		}
		if !slices.Equal(from, c.want) {
			t.Errorf("%s: 31116 for %v, want %v", c.name, from, c.want)
		}
		if !slices.Equal(fw.PortForwards, c.roles.PortForwards) {
			t.Errorf("%s: forwards %v", c.name, fw.PortForwards)
		}
	}
}

// TestDesiredKeptPorts: a public port whose container sees clients' own
// addresses comes through a tunnel from where it's sent, where this server
// has one; others stay over Roostack's network (SPEC.md §10.5).
func TestDesiredKeptPorts(t *testing.T) {
	services := []*generate.Output{{Service: "rustdesk", HostPorts: []generate.HostPort{
		{Name: "id", Port: 31116, Protocol: "udp", Exposure: "public", Keeps: true},
		{Name: "ssh", Port: 2222, Protocol: "tcp", Exposure: "public"}}}}
	lab := config.Default()
	lab.Firewall.SSH = config.SSHFromLAN
	lab.EdgeAddrs = []string{"100.96.0.3/32"}
	lab.Role, lab.OverlayAddr = config.RoleNode, "100.96.0.2"
	fw, _ := Desired(lab, services, Roles{Tunnels: []string{"100.96.0.1"}})
	if err := fw.Validate(); err != nil {
		t.Fatal(err)
	}
	if want := []agent.Tunnel{{Local: "100.96.0.2", Remote: "100.96.0.1"}}; !slices.Equal(fw.Tunnels, want) {
		t.Errorf("tunnels: %v", fw.Tunnels)
	}
	var kept []string
	for _, r := range fw.Allow {
		if r.Kept {
			kept = append(kept, fmt.Sprintf("%d/%s %s", r.Port, r.Proto, r.For))
		}
	}
	// From the controller, through its tunnel; from the edge (no tunnel
	// to it here) and the port whose container doesn't keep addresses,
	// over Roostack's network.
	if want := []string{"31116/udp controller"}; !slices.Equal(kept, want) {
		t.Errorf("kept: %v", kept)
	}
	// A port that keeps addresses with no tunnel to where it goes leaves
	// with this server's address, rather than the firewall being refused.
	fwds := []agent.PortForward{{Port: 31116, Proto: "udp", To: "100.96.0.1", FromEdge: true, Keep: true, Reason: "rustdesk id-udp"}}
	if fw, _ := Desired(lab, services, Roles{Tunnels: []string{"100.96.0.1"}, PortForwards: fwds}); fw.PortForwards[0].Keep || fw.Validate() != nil {
		t.Errorf("kept from the edge with no tunnel from it: %+v %v", fw.PortForwards, fw.Validate())
	}
	if !fwds[0].Keep {
		t.Error("the roles' forwards were changed")
	}
	// Before the lab has a network: no tunnels.
	lab.OverlayAddr = ""
	if fw, _ := Desired(lab, services, Roles{Tunnels: []string{"100.96.0.1"}, PortForwards: fwds}); len(fw.Tunnels) != 0 ||
		fw.PortForwards[0].Keep || fw.Validate() != nil {
		t.Errorf("without an address: %v %+v", fw.Tunnels, fw.PortForwards)
	}
}

// TestCaddyOnly: what another server opens to the controller alone is for
// the controller's Caddy alone; nodes keep nothing from their services.
func TestCaddyOnly(t *testing.T) {
	lab := config.Default()
	lab.Firewall.SSH = config.SSHFromLAN
	lab.OverlayAddr = "100.96.0.1"
	fw, _ := Desired(lab, nil, Roles{})
	if !slices.Equal(fw.CaddyOnly, CaddyOnly) || fw.Validate() != nil {
		t.Errorf("the controller's caddy_only = %v", fw.CaddyOnly)
	}
	// Every port a node opens to the controller alone is in it.
	node := lab
	node.Role, node.OverlayAddr, node.GlancesHere = config.RoleNode, "100.96.0.2", true
	nfw, _ := Desired(node, []*generate.Output{{Service: "immich", Ports: []int{config.DefaultRoutePortMin, config.DefaultRoutePortMax}}}, Roles{})
	if len(nfw.CaddyOnly) != 0 {
		t.Errorf("a node's caddy_only = %v", nfw.CaddyOnly)
	}
	ports := []int{22}
	for _, r := range nfw.Allow {
		if r.For == trust.Controller {
			ports = append(ports, r.Port)
		}
	}
	for _, p := range ports {
		if !slices.ContainsFunc(CaddyOnly, func(r agent.PortRange) bool { return r.From <= p && p <= r.To }) {
			t.Errorf("port %d is the controller's alone on a node, but not Caddy's alone on the controller", p)
		}
	}
	// A single server has no other servers to keep.
	lab.OverlayAddr = ""
	if fw, _ := Desired(lab, nil, Roles{}); len(fw.CaddyOnly) != 0 {
		t.Errorf("a single server's caddy_only = %v", fw.CaddyOnly)
	}
}

// TestCaddyUnit: the agent knows Caddy's cgroup by the unit's name.
func TestCaddyUnit(t *testing.T) {
	want := "user.slice/user-999.slice/user@999.service/" + generate.RoostackSlice + "/" + generate.CoreSlice + "/" + generate.CaddyUnit + ".service"
	if agent.CaddyCgroup(999) != want {
		t.Errorf("Caddy's cgroup %q, want %q", agent.CaddyCgroup(999), want)
	}
}

// TestDirectPorts: a route its own Caddy serves, serving directly, stays
// open to the controller, which passes it on too (SPEC.md §10.5).
func TestDirectPorts(t *testing.T) {
	lab := config.Default()
	lab.Firewall.SSH = config.SSHFromLAN
	lab.Role, lab.OverlayAddr, lab.Direct = config.RoleNode, "100.96.0.2", []string{"n-4a3b2faab3"}
	fw, _ := Desired(lab, []*generate.Output{{Service: "immich", Ports: []int{20001, 20002}, DirectHosts: []string{"photos.smith.family"}}}, Roles{})
	for _, p := range []int{20001, 20002} {
		if !slices.ContainsFunc(fw.Allow, func(r agent.Rule) bool { return r.Port == p && r.For == trust.Controller }) {
			t.Errorf("port %d for the controller: %+v", p, fw.Allow)
		}
	}
}

// TestSignInServers: apps on the lab's other servers reach the
// controller's 443 for the sign-in page, only while there are any.
func TestSignInServers(t *testing.T) {
	lab := config.Default()
	lab.Firewall.SSH = config.SSHFromLAN
	lab.OverlayAddr = "100.96.0.1"
	rule := func(r agent.Rule) bool { return r.Port == 443 && r.For == trust.Servers }
	if fw, _ := Desired(lab, nil, Roles{}); slices.ContainsFunc(fw.Allow, rule) {
		t.Error("443 open to the lab's servers with no app there")
	}
	lab.SignInServers = true
	fw, _ := Desired(lab, nil, Roles{})
	if !slices.ContainsFunc(fw.Allow, rule) || fw.Validate() != nil {
		t.Errorf("443 for the sign-in page: %+v", fw.Allow)
	}
	if !strings.Contains(fw.Ruleset(), `iifname "roostack" ip saddr 100.96.0.0/17 tcp dport 443 accept`) {
		t.Errorf("ruleset:\n%s", fw.Ruleset())
	}
}

// TestMailServers: services on the lab's other servers reach the
// controller's mail server (SPEC.md §6.13), only while there are any; on
// the controller alone its own containers reach it, through loopback,
// with nothing to open (docs/ASSUMPTIONS.md V29).
func TestMailServers(t *testing.T) {
	lab := config.Default()
	lab.Firewall.SSH = config.SSHFromLAN
	lab.OverlayAddr = "100.96.0.1"
	rule := func(r agent.Rule) bool { return r.Port == generate.MailPort }
	if fw, _ := Desired(lab, nil, Roles{}); slices.ContainsFunc(fw.Allow, rule) {
		t.Error("the mail server open with no service on another server")
	}
	lab.MailServers = true
	fw, _ := Desired(lab, nil, Roles{})
	if !slices.ContainsFunc(fw.Allow, func(r agent.Rule) bool { return rule(r) && r.For == trust.Servers }) || fw.Validate() != nil ||
		!strings.Contains(fw.Ruleset(), `iifname "roostack" ip saddr 100.96.0.0/17 tcp dport 2525 accept`) {
		t.Errorf("the mail server for the lab's servers: %+v", fw.Allow)
	}
}

// TestDesiredLabDNS: where Roostack's own DNS server runs, port 53 is sent
// on to it for the home network and every VPN device, and nowhere else
// (SPEC.md §6.5.3).
func TestDesiredLabDNS(t *testing.T) {
	lab := config.Default()
	lab.Firewall.SSH = config.SSHFromLAN
	lab.Devices.All = []string{"100.96.128.2", "100.96.128.3"}
	fw, _ := Desired(lab, nil, Roles{})
	if slices.ContainsFunc(fw.Allow, func(r agent.Rule) bool { return r.From == 53 }) {
		t.Errorf("port 53 without the DNS server here: %+v", fw.Allow)
	}
	lab.LabDNSHere = true
	fw, _ = Desired(lab, nil, Roles{})
	for _, proto := range []string{"udp", "tcp"} {
		want := agent.Rule{Port: labdns.Port, Proto: proto, For: trust.Home, Reason: "roostack dns", From: 53}
		if !slices.Contains(fw.Allow, want) {
			t.Errorf("%s rule missing: %+v", proto, fw.Allow)
		}
		if fw.People == nil || !slices.ContainsFunc(fw.People.Rules, func(r agent.DeviceRule) bool {
			return r.Port == labdns.Port && r.Proto == proto && r.From == 53 && slices.Equal(r.Devices, lab.Devices.All)
		}) {
			t.Errorf("%s rule for devices missing: %+v", proto, fw.People)
		}
	}
	if err := fw.Validate(); err != nil {
		t.Error(err)
	}
}

// A node's own page, for taking the lab over, is open from anywhere; the
// controller has no such page.
func TestDesiredServerPage(t *testing.T) {
	node := config.Default()
	node.Role = config.RoleNode
	page := func(fw agent.Firewall) bool {
		return slices.ContainsFunc(fw.Allow, func(r agent.Rule) bool {
			return r.Port == config.SetupPort && r.Proto == "tcp" && r.For == trust.Anyone
		})
	}
	fw, _ := Desired(node, nil, Roles{ServerPage: config.SetupPort})
	if !page(fw) || fw.Validate() != nil {
		t.Errorf("a node's page: %+v %v", fw.Allow, fw.Validate())
	}
	ctl := config.Default()
	ctl.Firewall.SSH = config.SSHFromLAN
	if fw, _ := Desired(ctl, nil, Roles{ServerPage: config.SetupPort}); page(fw) {
		t.Error("the controller opened a server page")
	}
}
