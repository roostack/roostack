package cloud

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/netip"
	"slices"
	"time"

	"roostack.cloud/roostack/cloudapi"
	"roostack.cloud/roostack/internal/agent"
	"roostack.cloud/roostack/internal/config"
	"roostack.cloud/roostack/internal/sleep"
)

// WireGuardAgent is roostack-agent's WireGuard, for the relay's interface
// (its private key stays with the agent).
type WireGuardAgent interface {
	ApplyWireGuard(ctx context.Context, wg agent.WireGuard) (string, error)
	RemoveWireGuard(ctx context.Context, iface string) error
}

// relayState is the relay as Cloud last answered, kept in link.json.
type relayState struct {
	// Hosts are the names asked to be relayed, Countries who the edges let
	// in, and Relay Cloud's answer.
	Hosts     []string                `json:"hosts"`
	Countries cloudapi.RelayCountries `json:"countries,omitzero"`
	TimeZone  string                  `json:"time_zone,omitempty"`
	// Domain is the lab's own domain whose names are relayed ("": none).
	Domain string         `json:"domain,omitempty"`
	Relay  cloudapi.Relay `json:"relay"`
	// Closed: the lab's public access is closed completely, so every
	// request asks the edges to close too (RelayRequest.Pause, PauseRelay).
	Closed bool `json:"closed,omitempty"`
	// Servers are the lab's other servers' tunnels as last asked for
	// (RelayRequest.Servers); Cloud's answer has their addresses.
	Servers []cloudapi.RelayServer `json:"servers,omitempty"`
	// VPN: the request asked the edges to carry the lab's VPN
	// (RelayRequest.VPN); Cloud's answer has its port.
	VPN bool `json:"vpn,omitempty"`
}

// sameServers says whether the servers' tunnels asked for are those
// last asked for.
func (st *relayState) sameServers(servers []cloudapi.RelayServer) bool {
	return st != nil && slices.EqualFunc(st.Servers, servers, func(a, b cloudapi.RelayServer) bool {
		return a.ID == b.ID && a.PublicKey == b.PublicKey && slices.Equal(a.Hosts, b.Hosts)
	})
}

// relayServers are the servers' tunnels to ask for now (RelayServers).
func (s *Service) relayServers(ctx context.Context) []cloudapi.RelayServer {
	if s.RelayServers == nil {
		return nil
	}
	return s.RelayServers(ctx)
}

// relayVPN says whether to ask the edges to carry the lab's VPN now
// (VPNRelayed).
func (s *Service) relayVPN() bool { return s.VPNRelayed != nil && s.VPNRelayed() }

// VPNThroughRelay is where devices reach the lab's VPN through the relay:
// Cloud's name for it (IPv4 only; the relay name from a Cloud before it)
// and its port on every edge, as Cloud last answered. 0: the edges don't carry it (not asked, not relayed, or a
// Cloud from before it).
func (s *Service) VPNThroughRelay() (host string, port int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	st := s.st.Relay
	if !s.st.Linked || st == nil || !st.VPN || st.Relay.VPNPort == 0 {
		return "", 0
	}
	if host = cmp.Or(st.Relay.VPNHost, st.Relay.Name); host == "" {
		return "", 0
	}
	return host, st.Relay.VPNPort
}

// same says whether a relay asked for is the one there is.
// A domain not proven yet is never the same: asking again looks for its
// proof.
func (st *relayState) same(hosts []string, c cloudapi.RelayCountries, tz, domain string) bool {
	return st != nil && slices.Equal(st.Hosts, hosts) && slices.Equal(st.Countries.Allow, c.Allow) &&
		slices.Equal(st.Countries.Block, c.Block) && st.Countries.OpenUntil.Equal(c.OpenUntil) && st.TimeZone == tz &&
		st.Domain == domain && (domain == "" || st.Relay.Domain != nil && st.Relay.Domain.Verified && !st.Relay.Domain.Missing)
}

// placeholderAddr is the relay interface's address before Cloud has given
// it one: the interface exists only to have its key made (no peers).
const placeholderAddr = "100.81.255.254/32"

// Relay has Roostack Cloud's relay bring visitors for hosts to the lab
// (Roostack Cloud's DESIGN §5, SPEC.md §10.5): the agent makes the relay's
// WireGuard interface (and its key), Cloud is told the key and the names
// and answers with the edges, then the interface dials every edge. Asking
// again with the same names and countries changes nothing; with others,
// Cloud is told. Countries are who the edges let in (Cloud checks them),
// tz the lab's time zone (its statistics' days), and domain the lab's own
// domain whose names in hosts are relayed once proven ("": none; Cloud's
// DESIGN §5, "Custom domains through the relay").
func (s *Service) Relay(ctx context.Context, hosts []string, countries config.Countries, tz, domain string) error {
	if s.WireGuard == nil {
		return errors.New("nothing here can set up the relay's network")
	}
	hosts = slices.Sorted(slices.Values(hosts))
	c := cloudapi.RelayCountries{Allow: countries.Allow, Block: countries.Block, OpenUntil: countries.OpenUntil}
	s.relayMu.Lock()
	defer s.relayMu.Unlock()
	s.mu.Lock()
	linked, cur := s.st.Linked, s.st.Relay
	s.mu.Unlock()
	if !linked {
		return errors.New("the lab isn't linked to Roostack Cloud")
	}
	servers, vpn := s.relayServers(ctx), s.relayVPN()
	if cur.same(hosts, c, tz, domain) && cur.sameServers(servers) && cur.VPN == vpn {
		return nil
	}
	addr := placeholderAddr
	if cur != nil {
		addr = fmt.Sprintf("%s/%d", cur.Relay.Addr, cur.Relay.Prefix)
	}
	pub, err := s.WireGuard.ApplyWireGuard(ctx, s.relayInterface(addr, cur))
	if err != nil {
		return fmt.Errorf("setting up the relay's network: %w", err)
	}
	closed := cur != nil && cur.Closed
	var relay cloudapi.Relay
	if err := s.client.do(ctx, true, http.MethodPut, cloudapi.PathLabRelay, cloudapi.RelayRequest{PublicKey: pub, Hosts: hosts, Countries: c, TimeZone: tz, Domain: domain,
		Pause: closed, Servers: servers, VPN: vpn}, &relay); err != nil {
		return err
	}
	a, err := netip.ParseAddr(relay.Addr)
	if err != nil || !agent.RelayRange.Contains(a) || len(relay.Edges) == 0 {
		return errors.New("Roostack Cloud's answer had no relay address or edges")
	}
	st := &relayState{Hosts: hosts, Countries: c, TimeZone: tz, Domain: domain, Relay: relay, Closed: closed, Servers: servers, VPN: vpn}
	if _, err := s.WireGuard.ApplyWireGuard(ctx, s.relayInterface(fmt.Sprintf("%s/%d", relay.Addr, relay.Prefix), st)); err != nil {
		return fmt.Errorf("connecting to Roostack Cloud's edges: %w", err)
	}
	s.mu.Lock()
	s.st.Relay = st
	publicChanged := s.setNames(relay.Names)
	err = s.save()
	s.mu.Unlock()
	s.publicChanged(publicChanged)
	var before []cloudapi.RelayServerAddr
	if cur != nil {
		before = cur.Relay.Servers
	}
	if cur != nil && !slices.Equal(cur.Relay.Edges, relay.Edges) || !slices.Equal(before, relay.Servers) {
		s.edgesChanged()
	}
	var paused time.Time
	if cur != nil {
		paused = cur.Relay.Paused
	}
	s.pausedChanged(paused, relay.Paused)
	return err
}

// edgesChanged says the relay's edges changed, and has the lab apply
// them (EdgesChanged), in the background: the apply asks for the relay
// again, which waits for relayMu.
func (s *Service) edgesChanged() {
	s.log.Info("Roostack Cloud: the relay's edges changed; the lab now dials the new ones")
	if s.EdgesChanged != nil {
		go s.EdgesChanged()
	}
}

// TurnRelayOn turns the relay on again after the lab's account turned it
// off at Cloud (Relay.TurnedOff): the same names and countries as last
// asked, with TurnOn. Only the Owner asks this: the lab's own updates
// leave it off (Roostack Cloud's DESIGN §3f).
func (s *Service) TurnRelayOn(ctx context.Context) error {
	return s.askRelayAgain(ctx, "turned on again", func(r *cloudapi.RelayRequest) { r.TurnOn = true }, func(r cloudapi.Relay) string {
		if !r.TurnedOff.IsZero() {
			return "Roostack Cloud kept the relay off"
		}
		return ""
	})
}

// ResumeRelay lifts a pause the lab's account placed at the relay's edges
// from Cloud's website (Relay.Paused; SPEC.md §6.16), with Resume: only
// when the lab's Owner asks.
func (s *Service) ResumeRelay(ctx context.Context) error {
	return s.askRelayAgain(ctx, "opened again", func(r *cloudapi.RelayRequest) { r.Resume = true }, func(r cloudapi.Relay) string {
		if !r.Paused.IsZero() {
			return "Roostack Cloud kept public access paused at the relay"
		}
		return ""
	})
}

// PauseRelay asks the relay's edges to close for the lab's names while
// its public access is closed completely, or to open again (SPEC.md
// §6.16): every request says so from then on (RelayRequest.Pause). Not
// relayed, or already so: nothing to ask.
func (s *Service) PauseRelay(ctx context.Context, closed bool) error {
	s.mu.Lock()
	cur := s.st.Relay
	same := cur == nil || cur.Closed == closed
	s.mu.Unlock()
	if same {
		return nil
	}
	return s.askRelayAgain(ctx, map[bool]string{true: "asked to close its edges", false: "asked to open its edges again"}[closed],
		func(r *cloudapi.RelayRequest) { r.Pause = closed }, func(cloudapi.Relay) string { return "" })
}

// askRelayAgain asks for the relay as last asked, changed by ask (TurnOn,
// Resume, Pause), and keeps Cloud's answer unless refused says why it didn't
// take ("": it did); done is what the log says happened.
func (s *Service) askRelayAgain(ctx context.Context, done string, ask func(*cloudapi.RelayRequest), refused func(cloudapi.Relay) string) error {
	s.relayMu.Lock()
	defer s.relayMu.Unlock()
	s.mu.Lock()
	cur := s.st.Relay
	s.mu.Unlock()
	if cur == nil || s.WireGuard == nil {
		return errors.New("public visitors don't come in through Roostack Cloud's relay")
	}
	// The interface as it is: this asks for its key.
	pub, err := s.WireGuard.ApplyWireGuard(ctx, s.relayInterface(fmt.Sprintf("%s/%d", cur.Relay.Addr, cur.Relay.Prefix), cur))
	if err != nil {
		return fmt.Errorf("setting up the relay's network: %w", err)
	}
	req := cloudapi.RelayRequest{PublicKey: pub, Hosts: cur.Hosts, Countries: cur.Countries, TimeZone: cur.TimeZone, Domain: cur.Domain,
		Pause: cur.Closed, Servers: cur.Servers, VPN: cur.VPN}
	ask(&req)
	var relay cloudapi.Relay
	if err := s.client.do(ctx, true, http.MethodPut, cloudapi.PathLabRelay, req, &relay); err != nil {
		return err
	}
	if why := refused(relay); why != "" {
		return errors.New(why)
	}
	if relay.Addr != cur.Relay.Addr {
		return errors.New("the relay changed meanwhile: try again")
	}
	// Edges changed meanwhile (one rebuilt) are dialled before they're
	// kept; otherwise the next refresh would see nothing to change.
	changed := len(relay.Edges) > 0 && !slices.Equal(cur.Relay.Edges, relay.Edges)
	if !changed {
		relay.Edges = cur.Relay.Edges
	} else {
		next := *cur
		next.Relay.Edges = relay.Edges
		if _, err := s.WireGuard.ApplyWireGuard(ctx, s.relayInterface(fmt.Sprintf("%s/%d", relay.Addr, relay.Prefix), &next)); err != nil {
			return fmt.Errorf("connecting to Roostack Cloud's changed edges: %w", err)
		}
	}
	s.mu.Lock()
	if s.st.Relay == nil {
		s.mu.Unlock()
		return errors.New("the relay changed meanwhile: try again")
	}
	s.st.Relay.Relay = relay
	publicChanged := s.setNames(relay.Names)
	s.st.Relay.Closed = req.Pause
	s.log.Info("Roostack Cloud: the relay was " + done)
	err = s.save()
	s.mu.Unlock()
	s.publicChanged(publicChanged)
	if changed {
		s.edgesChanged()
	}
	return err
}

// RelayPaused is when the lab's account paused public access at the
// relay's edges from Cloud's website, as Cloud last said (zero: it isn't,
// or the lab isn't relayed).
func (s *Service) RelayPaused() time.Time {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.st.Relay == nil {
		return time.Time{}
	}
	return s.st.Relay.Relay.Paused
}

// pausedChanged tells RelayPausedChanged when Cloud's answer paused the
// relay's edges or lifted their pause (not when the lab asked to resume:
// the Owner's page records that).
func (s *Service) pausedChanged(was, now time.Time) {
	if was.IsZero() == now.IsZero() || s.RelayPausedChanged == nil {
		return
	}
	s.RelayPausedChanged(!now.IsZero())
}

// RelayStanding is when the lab's account turned the relay off at Cloud
// (zero: it's on) and why Cloud suspended it ("": it isn't), as Cloud
// last said; both zero when not relayed.
func (s *Service) RelayStanding() (turnedOff time.Time, suspended string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.st.Relay == nil {
		return time.Time{}, ""
	}
	return s.st.Relay.Relay.TurnedOff, s.st.Relay.Relay.Suspended
}

// relayInterface is the relay's WireGuard: an address on the relay
// network, and every edge, each allowed to send from its own address only,
// dialled with a keepalive (the lab is behind NAT; the edges aren't).
func (s *Service) relayInterface(addr string, st *relayState) agent.WireGuard {
	wg := agent.WireGuard{Interface: agent.RelayInterface, Address: addr}
	if st != nil {
		for _, e := range st.Relay.Edges {
			wg.Peers = append(wg.Peers, agent.Peer{PublicKey: e.PublicKey, AllowedIPs: []string{e.Addr + "/32"},
				Endpoint: e.Endpoint, Keepalive: 25})
		}
	}
	return wg
}

// StopRelay stops the relay: Cloud gives the names their own records
// back, and the interface goes. Cloud being unreachable doesn't stop the
// lab dropping its side.
func (s *Service) StopRelay(ctx context.Context) error {
	s.relayMu.Lock()
	defer s.relayMu.Unlock()
	var err error
	if s.Status().Linked {
		err = s.client.do(ctx, true, http.MethodDelete, cloudapi.PathLabRelay, nil, nil)
	}
	if s.WireGuard != nil {
		if rerr := s.WireGuard.RemoveWireGuard(ctx, agent.RelayInterface); rerr != nil {
			err = errors.Join(err, rerr)
		}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.st.Relay = nil
	if serr := s.save(); serr != nil {
		err = errors.Join(err, serr)
	}
	return err
}

// ErrNoCrowdSec is what SendBans's bans returns while CrowdSec isn't
// meant to run (nothing is public, SPEC.md §6.11): nothing to send, and
// nothing wrong.
var ErrNoCrowdSec = errors.New("CrowdSec isn't running: nothing is public")

// SendBans sends the lab's CrowdSec bans to Cloud every so often while
// the lab is relayed, until ctx ends, so the edges refuse those visitors
// for this lab (Roostack Cloud's DESIGN §5, "Collective defence"). Every
// time, not only on a change: Cloud drops bans an hour after the last
// word. Nothing is sent while bans fails: ErrNoCrowdSec is said once in
// the log, anything else (CrowdSec should be there) each time.
func (s *Service) SendBans(ctx context.Context, every time.Duration, bans func(context.Context) ([]string, error)) {
	quiet := false
	for {
		s.mu.Lock()
		relayed := s.st.Linked && s.st.Relay != nil
		s.mu.Unlock()
		if relayed {
			err := s.sendBans(ctx, bans)
			switch {
			case errors.Is(err, ErrNoCrowdSec):
				if !quiet {
					s.log.Info("Roostack Cloud: no CrowdSec bans to send to the relay while nothing is public")
				}
			case err != nil:
				s.log.Warn("Roostack Cloud: sending CrowdSec's bans to the relay", "err", err)
			}
			quiet = errors.Is(err, ErrNoCrowdSec)
		}
		if !sleep.For(ctx, every) {
			return
		}
	}
}

func (s *Service) sendBans(ctx context.Context, bans func(context.Context) ([]string, error)) error {
	list, err := bans(ctx)
	if err != nil {
		return err
	}
	if len(list) > cloudapi.MaxRelayBans {
		list = list[:cloudapi.MaxRelayBans]
	}
	return s.client.do(ctx, true, http.MethodPut, cloudapi.PathLabRelayBans, cloudapi.RelayBans{Bans: list}, nil)
}

// RelayStats are the lab's statistics through the relay for the last days
// (by the hour, or by the day in its time zone). Not relayed: none.
func (s *Service) RelayStats(ctx context.Context, days int, byDay bool) (cloudapi.RelayStats, error) {
	var st cloudapi.RelayStats
	s.mu.Lock()
	relayed := s.st.Linked && s.st.Relay != nil
	s.mu.Unlock()
	if !relayed {
		return st, nil
	}
	path := fmt.Sprintf("%s?days=%d", cloudapi.PathLabRelayStats, days)
	if byDay {
		path += "&by=day"
	}
	err := s.client.do(ctx, true, http.MethodGet, path, nil, &st)
	return st, err
}

// RelayName is the lab's relay name (its own domain's names point at it
// with a CNAME), and RelayDomain how that domain's proof stands (nil:
// none), as Cloud last said.
func (s *Service) RelayName() (string, *cloudapi.RelayDomain) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.st.Relay == nil {
		return "", nil
	}
	d := s.st.Relay.Relay.Domain
	if d != nil {
		c := *d
		d = &c
	}
	return s.st.Relay.Relay.Name, d
}

// RefreshRelay asks Cloud how the relay stands (its own domain's proof,
// the edges), keeping its answer, every so often until ctx ends. Changed
// edges (one rebuilt with a new address and key, Cloud's `cloud
// edge-update`) are dialled at once, and the lab applies them.
func (s *Service) RefreshRelay(ctx context.Context, every time.Duration) {
	if err := s.relayHere(ctx); err != nil {
		s.log.Warn("Roostack Cloud: setting the relay's tunnel up on this server", "err", err)
	}
	for {
		if !sleep.For(ctx, every) {
			return
		}
		if err := s.relayHere(ctx); err != nil {
			s.log.Warn("Roostack Cloud: setting the relay's tunnel up on this server", "err", err)
		}
		if err := s.refreshRelay(ctx); err != nil {
			s.log.Warn("Roostack Cloud: asking how the relay stands", "err", err)
		}
	}
}

// relayHere sets the relay's tunnel up on this server when the lab is
// relayed but the tunnel isn't here: the controller's job was handed to
// this server, or its state came back from a backup onto a new one. The
// tunnel's key is made here, and asking for the relay again tells Cloud
// it, so the edges come to this server.
func (s *Service) relayHere(ctx context.Context) error {
	st, ok := s.WireGuard.(interface {
		WireGuardStatus(ctx context.Context, iface string) (agent.WireGuardStatus, error)
	})
	s.mu.Lock()
	relayed := s.st.Linked && s.st.Relay != nil
	s.mu.Unlock()
	if !ok || !relayed {
		return nil
	}
	if cur, err := st.WireGuardStatus(ctx, agent.RelayInterface); err != nil || cur.Configured {
		return err
	}
	s.log.Info("Roostack Cloud: the relay's tunnel isn't on this server, so it's being set up here")
	return s.askRelayAgain(ctx, "set up on this server", func(*cloudapi.RelayRequest) {}, func(cloudapi.Relay) string { return "" })
}

// refreshRelay asks Cloud how the relay stands once. When the servers'
// tunnels to ask for have changed (a server's key is known, or its tunnel
// has connected), it asks for the relay again with them instead, as last
// asked for otherwise.
func (s *Service) refreshRelay(ctx context.Context) error {
	s.mu.Lock()
	cur := s.st.Relay
	var again bool
	var hosts []string
	var countries config.Countries
	var tz, domain string
	if s.st.Linked && cur != nil {
		hosts, tz, domain = cur.Hosts, cur.TimeZone, cur.Domain
		countries = config.Countries{Allow: cur.Countries.Allow, Block: cur.Countries.Block, OpenUntil: cur.Countries.OpenUntil}
	}
	s.mu.Unlock()
	if cur != nil && s.RelayServers != nil {
		again = !cur.sameServers(s.relayServers(ctx))
	}
	// The lab's VPN turned on or off, or moved, since the relay was asked
	// for.
	again = again || cur != nil && cur.VPN != s.relayVPN()
	if again {
		return s.Relay(ctx, hosts, countries, tz, domain)
	}
	return s.refreshRelayOnce(ctx)
}

// refreshRelayOnce asks Cloud how the relay stands, keeping its answer.
func (s *Service) refreshRelayOnce(ctx context.Context) error {
	s.relayMu.Lock()
	defer s.relayMu.Unlock()
	s.mu.Lock()
	relayed := s.st.Linked && s.st.Relay != nil
	s.mu.Unlock()
	if !relayed {
		return nil
	}
	var relay cloudapi.Relay
	if err := s.client.do(ctx, true, http.MethodGet, cloudapi.PathLabRelay, nil, &relay); err != nil {
		return err
	}
	s.mu.Lock()
	cur := s.st.Relay
	if cur == nil || relay.Addr != cur.Relay.Addr {
		// Unlinked meanwhile, or a new address: the next Relay takes it.
		s.mu.Unlock()
		return nil
	}
	cur.Relay.Domain, cur.Relay.Name, cur.Relay.Servers = relay.Domain, relay.Name, relay.Servers
	cur.Relay.VPNPort, cur.Relay.VPNHost = relay.VPNPort, relay.VPNHost
	paused := cur.Relay.Paused
	cur.Relay.TurnedOff, cur.Relay.Suspended, cur.Relay.Paused = relay.TurnedOff, relay.Suspended, relay.Paused
	publicChanged := s.setNames(relay.Names)
	changed := len(relay.Edges) > 0 && !slices.Equal(cur.Relay.Edges, relay.Edges) && s.WireGuard != nil
	next := *cur
	next.Relay.Edges = relay.Edges
	err := s.save()
	s.mu.Unlock()
	s.publicChanged(publicChanged)
	if err != nil {
		return fmt.Errorf("saving how the relay stands: %w", err)
	}
	s.heardRegistry(relay.Registry)
	s.pausedChanged(paused, relay.Paused)
	if !changed {
		return nil
	}
	// The interface dials the new edges first, and only then are they
	// kept: a failure leaves the old ones, and the next refresh tries
	// again.
	if _, err := s.WireGuard.ApplyWireGuard(ctx, s.relayInterface(fmt.Sprintf("%s/%d", next.Relay.Addr, next.Relay.Prefix), &next)); err != nil {
		return fmt.Errorf("connecting to Roostack Cloud's changed edges: %w", err)
	}
	s.mu.Lock()
	if s.st.Relay == nil {
		// Unlinked meanwhile: the interface goes after this.
		s.mu.Unlock()
		return nil
	}
	s.st.Relay.Relay.Edges = relay.Edges
	err = s.save()
	s.mu.Unlock()
	if err != nil {
		return fmt.Errorf("saving the relay's edges: %w", err)
	}
	s.edgesChanged()
	return nil
}

// RelayEdges are the relay's edges as Cloud last said (nil when not
// relayed): where public names point, and the addresses the lab's Caddy
// believes PROXY headers from.
func (s *Service) RelayEdges() []cloudapi.RelayEdge {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.st.Relay == nil {
		return nil
	}
	return slices.Clone(s.st.Relay.Relay.Edges)
}

// RelayServerAddrs are the relay addresses Cloud gave the lab's other
// servers' tunnels, by server ID, with the relay network's prefix length
// (none when not relayed).
func (s *Service) RelayServerAddrs() map[string]string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.serverAddrs()
}

// serverAddrs is RelayServerAddrs; callers hold s.mu.
func (s *Service) serverAddrs() map[string]string {
	out := map[string]string{}
	if s.st.Relay == nil {
		return out
	}
	for _, sv := range s.st.Relay.Relay.Servers {
		if a, err := netip.ParseAddr(sv.Addr); err == nil && agent.RelayRange.Contains(a) {
			out[sv.ID] = fmt.Sprintf("%s/%d", sv.Addr, s.st.Relay.Relay.Prefix)
		}
	}
	return out
}

// ServerTunnel is server id's own tunnel to the relay (SPEC.md §10.5):
// the address Cloud gave it and every edge as a peer, as the controller's
// own; before Cloud has given it one, a placeholder address and no peers,
// so the server makes its key, which the next relay request carries.
func (s *Service) ServerTunnel(id string) agent.WireGuard {
	s.mu.Lock()
	defer s.mu.Unlock()
	addr, ok := s.serverAddrs()[id]
	if !ok {
		return agent.WireGuard{Interface: agent.RelayInterface, Address: placeholderAddr}
	}
	return s.relayInterface(addr, s.st.Relay)
}
