package agent

import (
	"encoding/json"
	"net/netip"
	"strings"
	"testing"

	"roostack.cloud/roostack/internal/caddy"
	"roostack.cloud/roostack/internal/trust"
)

// TestRelayFirewall: from Roostack Cloud's relay only TCP 443 gets in,
// settled before the home-network rules its addresses would match.
func TestRelayFirewall(t *testing.T) {
	rs := DefaultFirewall().Ruleset()
	accept := strings.Index(rs, `iifname "roostack-relay" tcp dport 8474 accept`)
	drop := strings.Index(rs, `iifname "roostack-relay" drop`)
	lan := strings.Index(rs, "@lan4")
	if accept < 0 || drop < accept || lan < drop {
		t.Errorf("relay rules: accept %d, drop %d, first home-network rule %d\n%s", accept, drop, lan, rs)
	}
	if strings.Contains(rs, `iifname "roostack-relay" udp`) {
		t.Error("the relay reaches a UDP port on a server without the lab's VPN")
	}
	// The lab's VPN, which the relay carries to the server devices
	// connect to (SPEC.md §10.11).
	fw := DefaultFirewall()
	fw.People = &People{Port: PeoplePort}
	rs = fw.Ruleset()
	vpn := strings.Index(rs, `iifname "roostack-relay" udp dport 51822 accept`)
	if drop = strings.Index(rs, `iifname "roostack-relay" drop`); vpn < 0 || drop < vpn {
		t.Errorf("the relay doesn't reach the lab's VPN: accept %d, drop %d\n%s", vpn, drop, rs)
	}
}

func TestRelayInterface(t *testing.T) {
	ok := WireGuard{Interface: RelayInterface, Address: "100.81.1.5/16",
		Peers: []Peer{{PublicKey: "aG9tZWhvbWVob21laG9tZWhvbWVob21laG9tZWhvbWU=", AllowedIPs: []string{"100.81.0.1/32"},
			Endpoint: "198.51.100.10:51830", Keepalive: 25}}}
	if err := ok.Validate(); err != nil {
		t.Errorf("a relay interface: %v", err)
	}
	bad := ok
	bad.Address = "100.96.0.5/24"
	if bad.Validate() == nil {
		t.Error("the relay interface took an address outside the relay network")
	}
	bad = ok
	bad.Peers = []Peer{{PublicKey: ok.Peers[0].PublicKey, AllowedIPs: []string{"0.0.0.0/0"}}}
	if bad.Validate() == nil {
		t.Error("a relay peer may send from anywhere")
	}
}

// TestHomeNetworkSet: the nftables sets are trust.HomeRanges, with the
// CGNAT range cut up (review H3).
func TestHomeNetworkSet(t *testing.T) {
	rs := DefaultFirewall().Ruleset()
	if !strings.Contains(rs, "elements = { 10.0.0.0/8, 172.16.0.0/12, 192.168.0.0/16, 100.64.0.0/12, 100.80.0.0/16,") ||
		strings.Contains(rs, "100.64.0.0/10") {
		t.Errorf("home network set:\n%s", rs)
	}
}

// guestFirewall is a server offering storage to two other labs.
func guestFirewall() Firewall {
	fw := DefaultFirewall()
	fw.Allow = append(fw.Allow,
		Rule{Port: 8080, Proto: "tcp", For: trust.Home, Reason: "a home-only package port"},
		Rule{Port: GuestsPort, Proto: "udp", For: trust.Anyone, Reason: "storage for other labs (wireguard)"},
		Rule{Port: 8472, Proto: "tcp", For: trust.Guests, Reason: "storage for other labs"},
		Rule{Port: 8100, Proto: "tcp", For: trust.Guests, Source: "100.100.5.2", Reason: "storage for g1"},
		Rule{Port: 8101, Proto: "tcp", For: trust.Guests, Source: "100.100.5.2", Reason: "storage for g1"},
		Rule{Port: 8102, Proto: "tcp", For: trust.Guests, Source: "100.100.5.3", Reason: "storage for g2"},
		Rule{Port: 8103, Proto: "tcp", For: trust.Guests, Source: "100.100.5.3", Reason: "storage for g2"},
	)
	return fw
}

// TestGuestFirewall: another lab reaches the guest API and its own store,
// and nothing else: not SSH, home-only ports, or another guest's store;
// nothing is forwarded to or from it (review H3; SPEC.md §10.10).
func TestGuestFirewall(t *testing.T) {
	fw := guestFirewall()
	if err := fw.Validate(); err != nil {
		t.Fatal(err)
	}
	rs := fw.Ruleset()
	in, fwd, _ := strings.Cut(rs, "chain forward")
	drop := strings.Index(in, `iifname "roostack-guests" drop`)
	stDrop := strings.Index(in, `iifname "roostack-st*" drop`)
	lan := strings.Index(in, "@lan4")
	if drop < 0 || stDrop < 0 || lan < drop || lan < stDrop {
		t.Errorf("guest drops %d, %d before the first home-network rule %d:\n%s", drop, stDrop, lan, rs)
	}
	for _, want := range []string{
		`iifname "roostack-guests" tcp dport 8472 accept`,
		`iifname "roostack-guests" ip saddr 100.100.5.2 tcp dport 8100 accept`,
		`iifname "roostack-guests" ip saddr 100.100.5.3 tcp dport 8103 accept`,
	} {
		if i := strings.Index(in, want); i < 0 || i > drop {
			t.Errorf("missing %q before the guests' drop:\n%s", want, rs)
		}
	}
	// Every rule for the guests' interface comes before its drop.
	if strings.Count(in, `iifname "roostack-guests"`) != 6 {
		t.Errorf("guest rules:\n%s", in)
	}
	for _, want := range []string{`iifname "roostack-guests" drop`, `oifname "roostack-guests" drop`,
		`iifname "roostack-st*" drop`, `oifname "roostack-st*" drop`, `iifname "roostack-relay" drop`} {
		if !strings.Contains(fwd, want) {
			t.Errorf("forward chain lacks %q:\n%s", want, fwd)
		}
	}
	// A guest's source is outside every "lan" rule's set.
	if trust.IsHome(netip.MustParseAddr("100.100.5.2")) {
		t.Error("a guest is on the home network")
	}
}

func TestRuleSource(t *testing.T) {
	for _, r := range []Rule{
		{Port: 8100, Proto: "tcp", For: trust.Guests, Source: "192.168.1.5"},
		{Port: 8100, Proto: "tcp", For: trust.Anyone, Source: "100.100.5.2"},
		{Port: 8100, Proto: "tcp", For: trust.Guests, Source: "100.100.5.2/24"},
		{Port: 8100, Proto: "tcp", For: trust.Guests, Source: "100.100.5.2 accept"},
	} {
		if (Firewall{SSHFrom: FromLAN, Allow: []Rule{r}}).Validate() == nil {
			t.Errorf("accepted %+v", r)
		}
	}
}

// TestEdgeFirewall: edges' and the relay's connections to 443 reach Caddy's
// edge listener, where no visitor is private, and only they reach that
// listener (review H4).
func TestEdgeFirewall(t *testing.T) {
	if EdgePort != caddy.EdgePort {
		t.Fatalf("EdgePort %d, Caddy's %d", EdgePort, caddy.EdgePort)
	}
	fw := DefaultFirewall()
	fw.Edges = []string{"100.96.0.2", "100.96.0.7"}
	if err := fw.Validate(); err != nil {
		t.Fatal(err)
	}
	rs := fw.Ruleset()
	for _, want := range []string{
		"type nat hook prerouting priority dstnat; policy accept;",
		`iifname "roostack-relay" tcp dport 443 redirect to :8474`,
		`iifname "roostack" ip saddr { 100.96.0.2, 100.96.0.7 } tcp dport 443 redirect to :8474`,
		`iifname "roostack-relay" tcp dport 8474 accept`,
		`iifname "roostack" ip saddr { 100.96.0.2, 100.96.0.7 } tcp dport 8474 accept`,
	} {
		if !strings.Contains(rs, want) {
			t.Errorf("missing %q:\n%s", want, rs)
		}
	}
	if strings.Contains(rs, "dport 8474 accept\n") && strings.Count(rs, "dport 8474 accept") != 2 {
		t.Errorf("the edge port is open to others:\n%s", rs)
	}
	for _, bad := range [][]string{{"192.168.1.5"}, {"100.81.0.1"}, {"100.96.0.2 } accept {"}} {
		if (Firewall{SSHFrom: FromLAN, Edges: bad}).Validate() == nil {
			t.Errorf("accepted edges %v", bad)
		}
	}
	// Without edges of its own, only the relay's 443 is redirected.
	if rs := DefaultFirewall().Ruleset(); strings.Contains(rs, `iifname "roostack" ip saddr {`) {
		t.Errorf("edge rules without edges:\n%s", rs)
	}
}

// TestJoiningFirewall: on the hub, a server still joining (a join code's
// one-time key) reaches the lab API and nothing else, and nothing from it
// is forwarded; the lab's servers are unaffected (review M23).
func TestJoiningFirewall(t *testing.T) {
	fw := DefaultFirewall()
	fw.Allow = append(fw.Allow, Rule{Port: 8471, Proto: "tcp", For: trust.Servers, Reason: "roostack servers"})
	fw.Forward = []Rule{{Port: 8000, Proto: "tcp", For: trust.Servers, Reason: "backups"}}
	fw.JoinPort, fw.Members = 8471, []string{"100.96.0.2", "100.96.0.3"}
	if err := fw.Validate(); err != nil {
		t.Fatal(err)
	}
	rs := fw.Ruleset()
	in, fwd, _ := strings.Cut(rs, "chain forward")
	accept := strings.Index(in, `iifname "roostack" ip saddr 100.96.0.0/17 ip saddr != { 100.96.0.2, 100.96.0.3 } tcp dport 8471 accept`)
	drop := strings.Index(in, `iifname "roostack" ip saddr 100.96.0.0/17 ip saddr != { 100.96.0.2, 100.96.0.3 } drop`)
	lan := strings.Index(in, "@lan4")
	if accept < 0 || drop < accept || lan < drop {
		t.Errorf("joining rules: accept %d, drop %d, first home-network rule %d\n%s", accept, drop, lan, rs)
	}
	fdrop := strings.Index(fwd, `iifname "roostack" ip saddr 100.96.0.0/17 ip saddr != { 100.96.0.2, 100.96.0.3 } drop`)
	if fdrop < 0 || fdrop > strings.Index(fwd, "tcp dport 8000 accept") {
		t.Errorf("forward chain:\n%s", fwd)
	}
	// A hub with no other servers yet: everyone there is joining.
	fw.Members = nil
	if rs := fw.Ruleset(); !strings.Contains(rs, "\t\tiifname \"roostack\" ip saddr 100.96.0.0/17 tcp dport 8471 accept\n"+
		"\t\tiifname \"roostack\" ip saddr 100.96.0.0/17 drop\n") {
		t.Errorf("no members:\n%s", rs)
	}
	for _, bad := range []Firewall{{SSHFrom: FromLAN, Members: []string{"100.96.0.2"}},
		{SSHFrom: FromLAN, JoinPort: 8471, Members: []string{"192.168.1.5"}},
		{SSHFrom: FromLAN, JoinPort: 8471, Members: []string{"100.96.128.5"}}, // a person's device
		{SSHFrom: FromLAN, Controller: "100.96.128.1"}, {SSHFrom: FromLAN, Controller: "100.96.0.1 accept"},
		{SSHFrom: FromLAN, Edges: []string{"100.96.200.1"}}} {
		if bad.Validate() == nil {
			t.Errorf("accepted %+v", bad)
		}
	}
}

// TestSetupPortFirewall: the first-run setup pages' port is open to the
// home network only while setup lasts, before and after the Owner has
// chosen the firewall, and goes when setup is done (SPEC.md §6.3.2).
func TestSetupPortFirewall(t *testing.T) {
	const home4, home6 = "ip saddr @lan4 tcp dport 8443 accept", "ip6 saddr @lan6 tcp dport 8443 accept"
	// Chosen: one more rule for the home network; the policy drops the rest.
	fw := DefaultFirewall()
	fw.SetupPort = 8443
	rs := fw.Ruleset()
	if err := fw.Validate(); err != nil || !strings.Contains(rs, home4) || !strings.Contains(rs, home6) ||
		!strings.Contains(rs, "policy drop;") || strings.Contains(rs, "\ttcp dport 8443 accept") {
		t.Errorf("chosen, during setup (%v):\n%s", err, rs)
	}
	fw.SetupPort = 0
	if rs := fw.Ruleset(); strings.Contains(rs, "8443") {
		t.Errorf("chosen, after setup:\n%s", rs)
	}

	// Not chosen yet: only the setup port is touched, everything else is
	// accepted as without Roostack's table.
	fw = Firewall{Unchosen: true, SetupPort: 8443}
	rs = fw.Ruleset()
	lan, drop := strings.Index(rs, home4), strings.Index(rs, "\t\ttcp dport 8443 drop")
	if err := fw.Validate(); err != nil || lan < 0 || drop < lan || !strings.Contains(rs, "policy accept;") ||
		strings.Contains(rs, "policy drop") || strings.Contains(rs, "dport 22") || strings.Contains(rs, "dport 443") {
		t.Errorf("unchosen, during setup (%v):\n%s", err, rs)
	}
	// After setup, still unchosen: Roostack's table goes.
	fw.SetupPort = 0
	rs = fw.Ruleset()
	if err := fw.Validate(); err != nil || strings.Contains(rs, "table inet roostack {") ||
		!strings.Contains(rs, "delete table inet roostack") {
		t.Errorf("unchosen, after setup (%v):\n%s", err, rs)
	}

	// Unchosen means nothing else may be asked for.
	for _, bad := range []Firewall{
		{Unchosen: true, SSHFrom: FromAny},
		{Unchosen: true, Allow: []Rule{{Port: 22, Proto: "tcp", For: trust.Anyone, Reason: "ssh"}}},
		{Unchosen: true, JoinPort: 8471},
		{SSHFrom: FromLAN, SetupPort: 70000},
	} {
		if bad.Validate() == nil {
			t.Errorf("accepted %+v", bad)
		}
	}
}

// TestClosedFirewall: with public access closed completely (SPEC.md
// §6.16), Caddy's web ports take the home network only, and everyone
// else, the relay and the lab's edges included, is refused at once.
func TestClosedFirewall(t *testing.T) {
	fw := DefaultFirewall()
	fw.Edges = []string{"100.96.0.2"}
	fw.Closed = true
	for i := range fw.Allow {
		fw.Allow[i].For = trust.Home
	}
	if err := fw.Validate(); err != nil {
		t.Fatal(err)
	}
	rs := fw.Ruleset()
	for _, want := range []string{
		"\t\tip saddr @lan4 tcp dport 443 accept\n",
		"\t\tip6 saddr @lan6 tcp dport 80 accept\n",
		"\t\ttcp dport { 80, 443 } reject with tcp reset\n\t\tudp dport 443 reject\n\t}",
		`iifname "roostack-relay" tcp dport 8474 reject with tcp reset`,
		`iifname "roostack" ip saddr { 100.96.0.2 } tcp dport 8474 reject with tcp reset`,
	} {
		if !strings.Contains(rs, want) {
			t.Errorf("missing %q:\n%s", want, rs)
		}
	}
	if strings.Contains(rs, "dport 8474 accept") || strings.Contains(rs, "\t\ttcp dport 443 accept") {
		t.Errorf("open to outside while closed:\n%s", rs)
	}
	if rs := DefaultFirewall().Ruleset(); strings.Contains(rs, "reject") {
		t.Errorf("refusing while open:\n%s", rs)
	}
}

// The lab's VPN on the server devices connect to (SPEC.md §10.11): its
// port, with the handshake limit; devices whose traffic goes on reach the
// home network or anywhere, given this server's address; nothing else
// passes to or from their interface; only device addresses are accepted.
func TestRulesetPeople(t *testing.T) {
	fw := DefaultFirewall()
	got := fw.Ruleset()
	if !strings.Contains(got, `iifname "roostack-people" drop`) || strings.Contains(got, "masquerade") || strings.Contains(got, "51822") {
		t.Errorf("without the VPN:\n%s", got)
	}
	fw.People = &People{Port: PeoplePort, Home: []string{"100.96.128.5"}, Internet: []string{"100.96.128.6"}}
	if err := fw.Validate(); err != nil {
		t.Fatal(err)
	}
	got = fw.Ruleset()
	for _, want := range []string{
		"udp dport 51822 @th,64,8 1 add @wg_handshakes4",
		`iifname "roostack-people" ip saddr != 100.96.128.0/17 drop`,
		// Everything is the internet: not this server's private networks,
		// nor a cloud provider's metadata service.
		`iifname "roostack-people" ip daddr 169.254.0.0/16 drop`,
		`iifname "roostack-people" oifname != { "roostack-people", "roostack" } ip saddr { 100.96.128.6 } ip daddr != @lan4 accept`,
		`iifname "roostack-people" oifname != { "roostack-people", "roostack" } ip saddr { 100.96.128.5 } ip daddr @lan4 accept`,
		`oifname "roostack-people" ct state established,related accept`,
		"type nat hook postrouting priority srcnat",
		`iifname "roostack-people" oifname != { "roostack-people", "roostack" } ip saddr 100.96.128.0/17 masquerade`,
	} {
		if !strings.Contains(got, want) {
			t.Errorf("missing %q:\n%s", want, got)
		}
	}
	if strings.Index(got, "ip saddr { 100.96.128.6 } ip daddr != @lan4 accept") > strings.Index(got, `iifname "roostack-people" drop`) ||
		strings.Index(got, "ip daddr 169.254.0.0/16 drop") > strings.Index(got, "ip daddr != @lan4 accept") {
		t.Error("the devices' forwarding comes after the drop, or before the link-local one")
	}
	for _, bad := range []People{
		{Port: PeoplePort, Home: []string{"192.168.1.5"}},
		{Home: []string{"100.96.128.5"}},
		{Rules: []DeviceRule{{Port: 22, Proto: "tcp", Devices: []string{"100.96.0.2"}}}},
		{Rules: []DeviceRule{{Port: 22, Proto: "tcp"}}},
		{Rules: []DeviceRule{{Port: 22, Proto: "tcp", Devices: []string{"100.96.128.5"}, Reason: "x\"}"}}},
	} {
		fw.People = &bad
		if fw.Validate() == nil {
			t.Errorf("%+v was accepted", bad)
		}
	}
}

// Through another server (SPEC.md §10.11): the server devices connect to
// passes them on to the controller over Roostack's network, keeping their
// addresses; the controller lets those allowed the home network on to it,
// masqueraded, and those allowed SSH on to the other servers' SSH.
func TestRulesetPeopleElsewhere(t *testing.T) {
	fw := DefaultFirewall()
	fw.People = &People{Port: PeoplePort, PassOn: []string{"192.168.1.20/32", "192.168.1.0/24"}, Internet: []string{"100.96.128.6"},
		Servers: []string{"100.96.128.7"}}
	if err := fw.Validate(); err != nil {
		t.Fatal(err)
	}
	got := fw.Ruleset()
	for _, want := range []string{
		`iifname "roostack-people" oifname "roostack" ip saddr 100.96.128.0/17 ip daddr { 192.168.1.20/32, 192.168.1.0/24 } accept`,
		// The lab's servers aren't passed on to: only SSH, for those allowed it.
		`iifname "roostack-people" oifname "roostack" ip saddr { 100.96.128.7 } ip daddr 100.96.0.0/17 tcp dport 22 accept`,
		`iifname "roostack" oifname "roostack-people" ip daddr 100.96.128.0/17 ct state established,related accept`,
		`iifname "roostack-people" oifname != { "roostack-people", "roostack" } ip saddr 100.96.128.0/17 masquerade`,
	} {
		if !strings.Contains(got, want) {
			t.Errorf("the VPN's server: missing %q:\n%s", want, got)
		}
	}
	fw.People = &People{Forwarded: true, Home: []string{"100.96.128.5"}, Servers: []string{"100.96.128.7"}}
	if err := fw.Validate(); err != nil {
		t.Fatal(err)
	}
	got = fw.Ruleset()
	for _, want := range []string{
		`iifname "roostack" oifname != { "roostack-people", "roostack" } ip saddr { 100.96.128.5 } ip daddr @lan4 accept`,
		`oifname "roostack" ip daddr 100.96.128.0/17 ct state established,related accept`,
		`iifname "roostack" oifname "roostack" ip saddr { 100.96.128.7 } ip daddr 100.96.0.0/17 tcp dport 22 accept`,
		`iifname "roostack" oifname != { "roostack-people", "roostack" } ip saddr 100.96.128.0/17 masquerade`,
	} {
		if !strings.Contains(got, want) {
			t.Errorf("the controller: missing %q:\n%s", want, got)
		}
	}
	if strings.Index(got, "tcp dport 22 accept") > strings.Index(got, `iifname "roostack" drop`) {
		t.Error("the SSH forward comes after the drop")
	}
	if !fw.People.ForwardsTraffic() || (&People{Port: PeoplePort}).ForwardsTraffic() {
		t.Error("ForwardsTraffic")
	}
	for _, bad := range []People{
		{Forwarded: true, Port: PeoplePort},
		{PassOn: []string{"192.168.1.20/32"}},
		{Port: PeoplePort, PassOn: []string{"0.0.0.0/0"}},
		{Port: PeoplePort, PassOn: []string{"100.96.0.0/17"}},
		{Port: PeoplePort, PassOn: []string{"100.96.0.3/32"}},
		{Servers: []string{"100.96.128.7"}},
	} {
		fw.People = &bad
		if fw.Validate() == nil {
			t.Errorf("%+v was accepted", bad)
		}
	}
}

// Where the agent turns forwarding on itself for the lab's VPN, only
// answers are forwarded from there (docs/ASSUMPTIONS.md C15); a request
// can't name those interfaces.
func TestRulesetForwardOwned(t *testing.T) {
	fw := DefaultFirewall()
	fw.People = &People{Port: PeoplePort, Home: []string{"100.96.128.5"}}
	fw.ForwardOwned = []string{"enp0s2", "lan2", "bad/name"}
	got := fw.Ruleset()
	accept := `iifname { "enp0s2", "lan2" } ct state established,related accept`
	drop := `iifname { "enp0s2", "lan2" } drop`
	// Other software's forwarding there (a container's published port) passes.
	dnat := `iifname { "enp0s2", "lan2" } ct status dnat accept`
	if !strings.Contains(got, accept) || !strings.Contains(got, drop) || strings.Contains(got, "bad/name") ||
		strings.Index(got, "ip daddr @lan4 accept") > strings.Index(got, drop) || !strings.Contains(got, dnat) ||
		strings.Index(got, dnat) > strings.Index(got, drop) {
		t.Errorf("forwarding kept to answers:\n%s", got)
	}
	// A server with nothing for the VPN's devices lets none in from
	// Roostack's network.
	if none := DefaultFirewall().Ruleset(); !strings.Contains(none, "icmp accept\n\t\t# nothing else from the lab's servers\n\t\tiifname \"roostack\" drop\n") {
		t.Errorf("without the VPN, devices' addresses on Roostack's network:\n%s", none)
	}
	var in Firewall
	if err := json.Unmarshal([]byte(`{"ssh_from":"lan","ForwardOwned":["eth0"],"forward_owned":["eth0"]}`), &in); err != nil || in.ForwardOwned != nil {
		t.Errorf("set from a request: %+v %v", in.ForwardOwned, err)
	}
	if strings.Contains(DefaultFirewall().Ruleset(), "answers only") {
		t.Error("without the VPN")
	}
}

// A well-known port sent on to a service's (SPEC.md §8.1, "Well-known
// ports"): DNS's 53 redirected to the service's port for the home network
// only, in prerouting, and the service's port open to the same; only the
// listed ports, to a high port, for home or anyone.
func TestOutsidePort(t *testing.T) {
	fw := DefaultFirewall()
	fw.Allow = append(fw.Allow, Rule{Port: 20053, Proto: "udp", For: trust.Home, Reason: "pihole dns", From: 53},
		Rule{Port: 20053, Proto: "tcp", For: trust.Home, Reason: "pihole dns-tcp", From: 53})
	fw.People = &People{Port: PeoplePort, Rules: []DeviceRule{{Port: 20053, Proto: "udp", Devices: []string{"100.96.128.2"},
		Reason: "pihole dns", From: 53}}}
	if err := fw.Validate(); err != nil {
		t.Fatal(err)
	}
	rs := fw.Ruleset()
	pre := rs[strings.Index(rs, "chain prerouting"):strings.Index(rs, "chain input")]
	if !strings.Contains(pre, `iifname { "roostack-people", "roostack" } ip saddr { 100.96.128.2 } udp dport 53 redirect to :20053`) {
		t.Errorf("devices' redirect missing:\n%s", pre)
	}
	for _, want := range []string{"ip saddr @lan4 udp dport 53 redirect to :20053\n", "ip6 saddr @lan6 tcp dport 53 redirect to :20053\n"} {
		if !strings.Contains(pre, want) {
			t.Errorf("prerouting missing %q:\n%s", want, pre)
		}
	}
	if !strings.Contains(rs, "ip saddr @lan4 udp dport 20053 accept") || strings.Contains(pre, "\t\tudp dport 53 redirect") {
		t.Errorf("ruleset:\n%s", rs)
	}
	for _, bad := range []Rule{{Port: 20025, Proto: "tcp", For: trust.Home, Reason: "x", From: 25},
		{Port: 80, Proto: "udp", For: trust.Home, Reason: "x", From: 53},
		{Port: 20053, Proto: "udp", For: trust.Servers, Reason: "x", From: 53}} {
		f := DefaultFirewall()
		f.Allow = append(f.Allow, bad)
		if f.Validate() == nil {
			t.Errorf("%+v let through", bad)
		}
	}
}

// TestPortForwards: the lab's edge sends a public port on to the
// controller, and the controller on to the server at home that runs the
// service, each with its own address there so the answers come back
// through it (SPEC.md §10.5).
func TestPortForwards(t *testing.T) {
	edge := DefaultFirewall()
	edge.PortForwards = []PortForward{{Port: 31116, Proto: "udp", To: "100.96.0.1", Reason: "rustdesk id-udp"}}
	if err := edge.Validate(); err != nil {
		t.Fatal(err)
	}
	if !edge.forwardsFromOutside() {
		t.Error("the edge's uplink doesn't forward")
	}
	rs := edge.Ruleset()
	for _, want := range []string{
		`iifname != "roostack*" fib daddr type local udp dport 31116 dnat ip to 100.96.0.1`,
		`oifname "roostack" ip daddr 100.96.0.1 udp dport 31116 ct status dnat accept`,
		`iifname "roostack" ip saddr 100.96.0.1 udp sport 31116 ct status dnat accept`,
		"type nat hook postrouting priority srcnat; policy accept;",
		`oifname "roostack" ip daddr 100.96.0.1 udp dport 31116 ct status dnat masquerade`,
	} {
		if !strings.Contains(rs, want) {
			t.Errorf("missing %q:\n%s", want, rs)
		}
	}
	// Accepted before Roostack's network's interface drops what isn't
	// listed.
	if strings.Index(rs, "udp dport 31116 ct status dnat accept") > strings.Index(rs, "\t\toifname \"roostack\" drop") {
		t.Errorf("the forward is dropped first:\n%s", rs)
	}

	controller := DefaultFirewall()
	controller.Edges = []string{"100.96.0.3"}
	controller.PortForwards = []PortForward{{Port: 31116, Proto: "tcp", To: "100.96.0.2", FromEdge: true, Reason: "rustdesk id"}}
	controller.Allow = append(controller.Allow, Rule{Port: 31117, Proto: "tcp", For: trust.Edge, Reason: "rustdesk relay"})
	if err := controller.Validate(); err != nil {
		t.Fatal(err)
	}
	if controller.forwardsFromOutside() {
		t.Error("the controller forwards from its uplink")
	}
	rs = controller.Ruleset()
	for _, want := range []string{
		`iifname "roostack" ip saddr { 100.96.0.3 } tcp dport 31116 dnat ip to 100.96.0.2`,
		`oifname "roostack" ip daddr 100.96.0.2 tcp dport 31116 ct status dnat masquerade`,
		`iifname "roostack" ip saddr { 100.96.0.3 } tcp dport 31117 accept`,
	} {
		if !strings.Contains(rs, want) {
			t.Errorf("missing %q:\n%s", want, rs)
		}
	}
	if strings.Contains(rs, "fib daddr type local") {
		t.Errorf("the controller sends on connections from the internet:\n%s", rs)
	}

	for _, bad := range []Firewall{
		{SSHFrom: FromLAN, PortForwards: []PortForward{{Port: 22, Proto: "tcp", To: "100.96.0.1"}}},
		{SSHFrom: FromLAN, PortForwards: []PortForward{{Port: EdgePort, Proto: "tcp", To: "100.96.0.1"}}},
		{SSHFrom: FromLAN, PortForwards: []PortForward{{Port: 31116, Proto: "tcp", To: "192.168.1.5"}}},
		{SSHFrom: FromLAN, PortForwards: []PortForward{{Port: 31116, Proto: "tcp", To: "100.96.0.1 accept"}}},
		{SSHFrom: FromLAN, PortForwards: []PortForward{{Port: 31116, Proto: "tcp", To: "100.96.0.2", FromEdge: true}}},
		{SSHFrom: FromLAN, Allow: []Rule{{Port: 31116, Proto: "tcp", For: trust.Edge}}},
	} {
		if bad.Validate() == nil {
			t.Errorf("accepted %+v", bad)
		}
	}
}

// keptLab is a lab whose edge (100.96.0.3) sends public ports that keep
// visitors' addresses to the controller (100.96.0.1), which takes one and
// sends another on to a server at home (100.96.0.2), through tunnels.
func keptLab() (edge, controller, node Firewall) {
	edge = DefaultFirewall()
	edge.Tunnels = []Tunnel{{Local: "100.96.0.3", Remote: "100.96.0.1"}}
	edge.PortForwards = []PortForward{
		{Port: 31116, Proto: "udp", To: "100.96.0.1", Keep: true, Reason: "rustdesk id-udp"},
		{Port: 31117, Proto: "tcp", To: "100.96.0.1", Keep: true, Reason: "rustdesk relay"},
		{Port: 2222, Proto: "tcp", To: "100.96.0.1", Reason: "forgejo ssh"},
	}
	controller = DefaultFirewall()
	controller.Edges = []string{"100.96.0.3"}
	controller.Tunnels = []Tunnel{{Local: "100.96.0.1", Remote: "100.96.0.3"}, {Local: "100.96.0.1", Remote: "100.96.0.2"}}
	controller.PortForwards = []PortForward{{Port: 31117, Proto: "tcp", To: "100.96.0.2", FromEdge: true, Keep: true, Reason: "rustdesk relay"}}
	controller.Allow = append(controller.Allow,
		Rule{Port: 31116, Proto: "udp", For: trust.Edge, Kept: true, Reason: "rustdesk id-udp"},
		Rule{Port: 2222, Proto: "tcp", For: trust.Edge, Reason: "forgejo ssh"})
	node = DefaultFirewall()
	node.Edges = []string{"100.96.0.3"}
	node.Controller = "100.96.0.1"
	node.Tunnels = []Tunnel{{Local: "100.96.0.2", Remote: "100.96.0.1"}}
	node.Allow = append(node.Allow, Rule{Port: 31117, Proto: "tcp", For: trust.Controller, Kept: true, Reason: "rustdesk relay"})
	return edge, controller, node
}

// TestKeptPortForwards: public ports that keep visitors' addresses go
// through tunnels without masquerading, their connections are marked by
// the tunnel they came through, and nothing else passes a tunnel (SPEC.md
// §10.5, docs/ASSUMPTIONS.md Q15).
func TestKeptPortForwards(t *testing.T) {
	edge, controller, node := keptLab()
	for name, fw := range map[string]Firewall{"edge": edge, "controller": controller, "node": node} {
		if err := fw.Validate(); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
	}
	if got := (Tunnel{Local: "100.96.0.3", Remote: "100.96.0.1"}); got.Name() != "roostack-t1" || got.Mark() != 0x52000001 {
		t.Errorf("tunnel to 100.96.0.1: %s %#x", got.Name(), got.Mark())
	}
	if got := (Tunnel{Local: "100.96.0.1", Remote: "100.96.127.254"}); got.Name() != "roostack-t7ffe" || len(got.Name()) > 15 {
		t.Errorf("the last server's tunnel: %s", got.Name())
	}

	check := func(name, rs string, want, not []string) {
		t.Helper()
		for _, w := range want {
			if !strings.Contains(rs, w) {
				t.Errorf("%s: missing %q:\n%s", name, w, rs)
			}
		}
		for _, n := range not {
			if strings.Contains(rs, n) {
				t.Errorf("%s: has %q:\n%s", name, n, rs)
			}
		}
	}
	rs := edge.Ruleset()
	check("edge", rs, []string{
		`iifname != "roostack*" fib daddr type local udp dport 31116 dnat ip to 100.96.0.1`,
		`iifname "roostack" ip saddr 100.96.0.1 ip protocol 4 accept`,
		`oifname "roostack-t1" ip daddr 100.96.0.1 udp dport 31116 ct status dnat accept`,
		`iifname "roostack-t1" ip saddr 100.96.0.1 tcp sport 31117 ct status dnat accept`,
		`ct direction original ct status dnat meta mark set ip daddr . meta l4proto . th dport map { 100.96.0.1 . udp . 31116 : 0x52000001, 100.96.0.1 . tcp . 31117 : 0x52000001 }`,
		`ct direction reply ct mark and 0xffff8000 == 0x52000000 meta mark set ct mark`,
		"type route hook output priority mangle;",
		// The port that doesn't keep addresses is as it was.
		`oifname "roostack" ip daddr 100.96.0.1 tcp dport 2222 ct status dnat masquerade`,
	}, []string{"udp dport 31116 ct status dnat masquerade", "tcp dport 31117 ct status dnat masquerade"})
	// Accepted before tunnels' traffic is dropped.
	if strings.Index(rs, `oifname "roostack-t1" ip daddr`) > strings.Index(rs, `oifname "roostack-t*" drop`) {
		t.Errorf("edge: the forward is dropped first:\n%s", rs)
	}

	rs = controller.Ruleset()
	check("controller", rs, []string{
		`iifname { "roostack-t3" } tcp dport 31117 dnat ip to 100.96.0.2`,
		`iifname { "roostack-t3" } udp dport 31116 accept`,
		`oifname "roostack-t2" ip daddr 100.96.0.2 tcp dport 31117 ct status dnat accept`,
		`iifname "roostack-t*" ct state new ct mark set iifname map { "roostack-t3" : 0x52000003, "roostack-t2" : 0x52000002 }`,
		`map { 100.96.0.2 . tcp . 31117 : 0x52000002 }`,
		`iifname "roostack" ip saddr { 100.96.0.3 } tcp dport 2222 accept`,
	}, []string{"masquerade", `ip saddr { 100.96.0.3 } udp dport 31116 accept`})
	// A tunnel's traffic is never home, whatever its source says: it's
	// settled before the home network's rules.
	in := rs[strings.Index(rs, "chain input"):]
	if strings.Index(in, `iifname "roostack-t*" drop`) > strings.Index(in, "@lan4") {
		t.Errorf("controller: a tunnel's traffic reaches the home network's rules:\n%s", rs)
	}

	rs = node.Ruleset()
	check("node", rs, []string{
		`iifname { "roostack-t1" } tcp dport 31117 accept`,
		`iifname "roostack-t*" ct state new ct mark set iifname map { "roostack-t1" : 0x52000001 }`,
	}, []string{"dnat", `ip saddr 100.96.0.1 tcp dport 31117 accept`})

	edge.Tunnels = nil
	controller.Tunnels = controller.Tunnels[1:]
	node.Allow[len(node.Allow)-1].For = trust.Anyone
	for _, bad := range []Firewall{
		edge,       // a kept port with no tunnel to where it goes
		controller, // nor from the edge
		node,       // kept, for anyone
		{SSHFrom: FromLAN, Tunnels: []Tunnel{{Local: "100.96.0.1", Remote: "203.0.113.1"}}},
		{SSHFrom: FromLAN, Tunnels: []Tunnel{{Local: "100.96.0.1", Remote: "100.96.0.1"}}},
		{SSHFrom: FromLAN, Tunnels: []Tunnel{{Local: "100.96.0.1", Remote: "100.96.0.2"}, {Local: "100.96.0.3", Remote: "100.96.0.4"}}},
		{SSHFrom: FromLAN, Tunnels: []Tunnel{{Local: "100.96.0.1", Remote: "100.96.0.2"}, {Local: "100.96.0.1", Remote: "100.96.0.2"}}},
		{Unchosen: true, Tunnels: []Tunnel{{Local: "100.96.0.1", Remote: "100.96.0.2"}}},
	} {
		if bad.Validate() == nil {
			t.Errorf("accepted %+v", bad)
		}
	}
}

// TestCaddyOnlyFirewall: on the controller, the roostack user's services
// other than Caddy are refused the lab's other servers' web ports, live
// views and SSH; Roostack itself and other users aren't affected.
func TestCaddyOnlyFirewall(t *testing.T) {
	fw := DefaultFirewall()
	fw.CaddyOnly = []PortRange{{22, 22}, {20000, 29999}, {61208, 61208}}
	fw.RoostackUID = 999
	if err := fw.Validate(); err != nil {
		t.Fatal(err)
	}
	rs := fw.Ruleset()
	for _, want := range []string{
		"\tset caddy {\n\t\ttypeof socket cgroupv2 level 6\n\t}\n",
		"type filter hook output priority filter; policy accept;",
		`ip daddr 100.96.0.0/17 tcp dport { 22, 20000-29999, 61208 } meta skuid 999 socket cgroupv2 level 6 @caddy accept
		ip daddr 100.96.0.0/17 tcp dport { 22, 20000-29999, 61208 } meta skuid 999 socket cgroupv2 level 1 != "system.slice" reject with tcp reset`,
	} {
		if !strings.Contains(rs, want) {
			t.Errorf("missing %q:\n%s", want, rs)
		}
	}
	// The path is never in the ruleset: a missing cgroup would stop it
	// loading.
	if strings.Contains(rs, "user.slice") {
		t.Errorf("a cgroup's path in the ruleset:\n%s", rs)
	}
	if rs := DefaultFirewall().Ruleset(); strings.Contains(rs, "chain output") || strings.Contains(rs, "set caddy") {
		t.Errorf("an output chain without caddy_only:\n%s", rs)
	}
	for _, bad := range []PortRange{{0, 22}, {30, 20}, {20000, 70000}} {
		if (Firewall{SSHFrom: FromLAN, CaddyOnly: []PortRange{bad}}).Validate() == nil {
			t.Errorf("accepted caddy_only %v", bad)
		}
	}
	if (Firewall{Unchosen: true, CaddyOnly: fw.CaddyOnly}).Validate() == nil {
		t.Error("accepted caddy_only in an unchosen firewall")
	}
}
