package manager

import (
	"cmp"
	"context"
	"errors"
	"maps"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"

	"roostack.cloud/roostack/internal/activity"
	"roostack.cloud/roostack/internal/backup"
	"roostack.cloud/roostack/internal/destination"
	"roostack.cloud/roostack/internal/generate"
	"roostack.cloud/roostack/internal/labdns"
	"roostack.cloud/roostack/internal/labnet"
	"roostack.cloud/roostack/internal/node"
	"roostack.cloud/roostack/internal/sleep"
	"roostack.cloud/roostack/internal/state"
	"roostack.cloud/roostack/internal/store"
	"roostack.cloud/roostack/internal/usererr"
	"roostack.cloud/roostack/internal/words"
)

// A lab's servers (SPEC.md §10): this one, the controller, which keeps
// desired state, and any others, which run the services placed on them.
// Each gets its own Assignment.

// RemoteServer is another server (node.Remote).
type RemoteServer interface {
	node.Node
	// Address is where the controller's Caddy reaches its web services.
	Address() string
	// Leave asks it to leave the lab; Rename tells it its new name.
	Leave(ctx context.Context) error
	Rename(ctx context.Context, name string) error
}

// ServerRegistry is the controller's record of the other servers
// (labnet.Hub).
type ServerRegistry interface {
	Remove(ctx context.Context, id string) error
	Rename(ctx context.Context, id, name string) error
	// CertExpiries is when each server's lab certificate expires.
	CertExpiries(ctx context.Context) map[string]time.Time
}

// Server is one server in the lab, for the UI.
type Server struct {
	ID, Name string
	// Controller holds the lab's desired state and serves the UI.
	Controller bool
	// This is the server serving this request.
	This bool
	// Reachable: it answers (this one always does).
	Reachable bool
	// Services are the names of the services placed on it; Waiting
	// those that were, and wait to be restored (it's gone).
	Services, Waiting []string
	Status            ApplyStatus
	// CertExpires is when its certificate on Roostack's network expires
	// (renewed automatically well before); zero if unknown.
	CertExpires time.Time
	// UnreachableSince is when it was first seen not answering, kept
	// across restarts; zero while it answers.
	UnreachableSince time.Time
}

// Unreached reports whether the server's last change failed because
// Roostack couldn't reach it: Needs attention says so once, and what's
// asked of each server leaves it out.
func (s Server) Unreached() bool {
	return s.Status.LastErr != nil && strings.HasPrefix(s.Status.LastErr.Error(), "Roostack can't reach")
}

// unreachableKey + server ID is when it was first seen not answering.
const unreachableKey = "server-unreachable-since."

// unreachableSince records when a server stopped answering the first
// time it's seen so, forgets it once it answers again, and says since
// when.
func (m *Manager) unreachableSince(ctx context.Context, id string, reachable bool) time.Time {
	if m.Settings == nil {
		return time.Time{}
	}
	v := m.setting(ctx, unreachableKey+id)
	if reachable {
		if v != "" {
			m.Settings.SetSetting(ctx, unreachableKey+id, "")
		}
		return time.Time{}
	}
	if t, err := strconv.ParseInt(v, 10, 64); err == nil {
		return time.Unix(t, 0)
	}
	now := time.Now()
	m.Settings.SetSetting(ctx, unreachableKey+id, strconv.FormatInt(now.Unix(), 10))
	return now
}

func (m *Manager) others() []RemoteServer {
	if m.Others == nil {
		return nil
	}
	return m.Others()
}

// ServerSettings are the settings of this server and of each other one
// that answers, by server ID.
func (m *Manager) ServerSettings() map[string]node.Settings {
	out := map[string]node.Settings{}
	if s := m.Node.Settings(); s != nil {
		out[m.Lab.NodeID] = s
	}
	for _, r := range m.others() {
		if s := r.Settings(); s != nil {
			out[r.Identity().ID] = s
		}
	}
	return out
}

// node returns the server with a node ID, or nil.
func (m *Manager) node(id string) node.Node {
	if id == "" || id == m.Lab.NodeID {
		return m.Node
	}
	for _, r := range m.others() {
		if r.Identity().ID == id {
			return r
		}
	}
	return nil
}

// addressOf is a server's address on Roostack's network, or "".
func (m *Manager) addressOf(id string) string {
	if id == m.Lab.NodeID {
		if m.Lab.OverlayAddr != "" {
			return m.Lab.OverlayAddr
		}
		return labnet.ControllerAddr.String()
	}
	for _, r := range m.others() {
		if r.Identity().ID == id {
			return r.Address()
		}
	}
	return ""
}

func (m *Manager) nameOf(id string) string {
	if n := m.node(id); n != nil {
		return n.Identity().Name
	}
	return id
}

// alone says whether the lab has one server. Its pages and logs don't name
// it: the name is the host's, which the Owner may never have chosen
// (found 2026-10-18).
func (m *Manager) alone() bool { return len(m.others()) == 0 }

// serverName is a server's name in a sentence, or "this server" in a lab
// of one.
func (m *Manager) serverName(id string) string {
	if id == m.Lab.NodeID && m.alone() {
		return "this server"
	}
	return m.nameOf(id)
}

// onServer is " on <server>" after a step that happens on one, or nothing
// in a lab of one.
func (m *Manager) onServer(id string) string {
	if id == m.Lab.NodeID && m.alone() {
		return ""
	}
	return " on " + m.nameOf(id)
}

// aboutServer starts a line about one server with its name ("nas:
// keeping …"), or, in a lab of one, is the line alone ("Keeping …").
func (m *Manager) aboutServer(id, line string) string {
	if id == m.Lab.NodeID && m.alone() {
		return words.Capitalise(line)
	}
	return m.nameOf(id) + ": " + line
}

// NodeByID returns a server by its node ID, or nil.
func (m *Manager) NodeByID(id string) node.Node { return m.node(id) }

// NodeFor returns the server a service runs on, or nil if it isn't
// installed (or its server has left the lab).
func (m *Manager) NodeFor(service string) node.Node {
	_, in, err := m.installedService(service)
	if err != nil {
		return nil
	}
	return m.node(in.Host)
}

// onNode returns the services placed on a server (not those waiting to
// be restored: they run nowhere).
func (m *Manager) onNode(services []state.Service, id string) []state.Service {
	var out []state.Service
	for _, s := range services {
		if s.Instance.Waiting {
			continue
		}
		// The controller also runs any with no host yet.
		if s.Instance.HostOr(m.Lab.NodeID) == id {
			out = append(out, s)
		}
	}
	return out
}

// waitingOn returns the services waiting to be restored that were on a
// server.
func waitingOn(services []state.Service, id string) []state.Service {
	var out []state.Service
	for _, s := range services {
		if s.Instance.Waiting && s.Instance.Host == id {
			out = append(out, s)
		}
	}
	return out
}

// proxied returns the services on other servers than id whose routes
// the controller's Caddy serves. Only the controller proxies.
func (m *Manager) proxied(services []state.Service, id string) []state.Proxied {
	var out []state.Proxied
	for _, r := range m.others() {
		if r.Identity().ID == id {
			continue
		}
		for _, s := range m.onNode(services, r.Identity().ID) {
			out = append(out, state.Proxied{Service: s, Addr: r.Address()})
		}
	}
	return out
}

// Apply hands every server its latest assignment (e.g. at startup).
func (m *Manager) Apply() { m.ApplyBecause("") }

// ApplyBecause starts an apply, saying why in the servers' logs ("" for
// a change to backups, storage or the lab network).
func (m *Manager) ApplyBecause(reason string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.startApplyLocked(reason)
}

// startApplyLocked builds each server's assignment and hands it over,
// saying why in the servers' logs ("" for a change to backups, storage or
// the lab's servers); servers apply in the background. Callers hold mu.
func (m *Manager) startApplyLocked(reason string) { m.startApply(reason, false) }

// startApplyNowLocked is startApplyLocked for a change to web addresses
// that mustn't wait behind an apply that's running (a pause of public
// access, SPEC.md §6.16): the controller's Caddy takes it at once
// (node.Assignment.CaddyFirst). Callers hold mu.
func (m *Manager) startApplyNowLocked(reason string) { m.startApply(reason, true) }

func (m *Manager) startApply(reason string, caddyFirst bool) {
	reason = cmp.Or(reason, "A change to backups, storage, or the lab's servers")
	services, err := state.LoadServices(m.Lab)
	if err == nil {
		err = m.allocateAndSave(services)
	}
	if err == nil {
		// Services the registry withdrew as dangerous (SPEC.md §8.3.4).
		m.stopsKey = m.markStops(context.Background(), services)
	}
	m.assignErr = err
	if err != nil {
		// Typed-in secrets and set-ups wait for the next assignment.
		m.Log.Error("applying changes", "err", err)
		m.Activity.Start(activity.Apply, "Applying changes").Finish(err)
		return
	}
	// CrowdSec shares nothing until the Owner has answered (SPEC.md §6.11):
	// on a lab on the internet it can start with the public UI, before
	// anything asks.
	// Closed completely for an advisory about Roostack that's been
	// dealt with: open again (SPEC.md §6.16).
	m.liftClosed(context.Background())
	m.relayClosed()
	pub := m.labNow().Public
	// Services the registry's security advisories pause (SPEC.md §6.16),
	// worked out now and sent with the lab's own pauses, never saved.
	pause := pub.Pause
	advised, key := m.markAdvisories(context.Background(), m.labNow(), services)
	m.advisedKey = key
	if len(advised) > 0 {
		pause.Advised = advised
	}
	// Services Roostack Cloud won't carry through the lab's roost.ac name
	// or its relay (cloudpublic.go), worked out now and kept private,
	// never saved; Cloud is told what's public now, and its answer applies
	// again if it changes them.
	refused := m.cloudRefused(services)
	m.refused.Store(&refused)
	m.sendCloudPublic()
	lab := node.LabContext{Domain: m.Lab.Domain, Email: m.Lab.Email, Name: m.labNow().Name, ControllerName: m.nameOf(m.Lab.NodeID), TestAddress: m.Lab.TestAddress(), NoSharing: pub.NoSharing || !pub.SharingAsked,
		StatusPage: m.StatusPageOn(), Pause: pause, Refused: refused, DomainItself: m.labNow().DomainItself,
		WallMemory: m.WallMemoryOn(context.Background())}
	devices, people := m.vpnDevices(context.Background(), services)
	lab.Devices = devices
	glancesSites, glancesBinds := m.glancesSites()
	lab.GlancesSites = glancesSites
	vpnServer := m.VPNServer()
	nodes := []node.Node{m.Node}
	for _, r := range m.others() {
		nodes = append(nodes, r)
	}
	infos := m.linkInfos(context.Background())
	// The servers serving their public routes themselves (direct.go).
	direct, directHome := m.directServers(context.Background(), infos)
	m.direct.Store(&direct)
	m.directHome.Store(&directHome)
	lab.Direct, lab.DirectHome = direct, slices.Sorted(maps.Keys(directHome))
	// Apps on other servers swapping codes for tokens at the sign-in page.
	lab.SignInServers = slices.ContainsFunc(services, func(s state.Service) bool {
		return s.Instance.HostOr(m.Lab.NodeID) != m.Lab.NodeID && generate.SSOReaches(m.Lab, s.Package, s.Instance)
	})
	// Services getting the mail server's settings once the lab can send
	// email, and those on other servers reaching the controller's.
	lab.MailReady = m.labNow().MailReady
	lab.MailServers = lab.MailReady && slices.ContainsFunc(services, func(s state.Service) bool {
		return s.Instance.HostOr(m.Lab.NodeID) != m.Lab.NodeID && s.Package.Mail != nil
	})
	// The edge passes public visitors on to the controller's Caddy, which
	// believes it alone about who they are (SPEC.md §10.5).
	// The lab's DNS server (SPEC.md §6.5.2): its names point at home for
	// a DNS server among the services, and servers that chose it look
	// names up with it.
	if !m.Lab.OnInternet() {
		lab.HomeAddress = m.vpnHomeAddress()
	} else {
		// With the controller in the cloud, only the names a home
		// server serves itself, each at its home address.
		lab.HomeNames = m.homeNames(m.labNow())
	}
	resolver := m.resolverOf(m.labNow().Resolver, services, infos)
	// Roostack's own DNS server, on the server running it (SPEC.md
	// §6.5.3).
	var labDNS *labdns.Config
	// Not before first-run setup has chosen the firewall, which then
	// keeps port 53 to the home network and the VPN.
	if resolver.Own && resolver.OwnServer != "" && m.labNow().Firewall.SSH != "" {
		names := m.withStatusPage()
		names.GlancesSites = glancesSites
		labDNS = labDNSConfig(names, services, lab.HomeAddress, m.homeNames(m.labNow()), resolver.Choice.Fallback)
	}
	edge, edgeAddrs := m.edgeFor(infos)
	lab.EdgeAddrs = append(edgeAddrs, m.relayFor(services)...)
	// It sends services' public ports on too.
	paused := m.labNow()
	paused.Public.Pause = pause
	paused.Direct = direct
	atEdge, atController := m.edgeForwards(paused, services, infos, edge)
	tunnels := m.forwardTunnels(infos, edge, atEdge, atController)
	for _, n := range nodes {
		id := n.Identity().ID
		if n == m.Node {
			id = m.Lab.NodeID
		}
		a := node.Assignment{Services: m.onNode(services, id), Lab: lab, Reason: reason, CaddyFirst: caddyFirst && n == m.Node}
		a.Lab.Resolver = resolverFor(resolver, id)
		// A home server serving at home with the controller in the cloud
		// counts its routers as outside (config.Lab.HomeOutside).
		if _, home := directHome[id]; home && m.Lab.OnInternet() {
			a.Lab.RoutersOutside = true
		}
		if id == resolver.OwnServer {
			a.Lab.DNS = labDNS
		}
		for _, s := range a.Services {
			name := s.Name()
			for k, v := range m.secrets[name] {
				if a.Secrets == nil {
					a.Secrets = map[string][]byte{}
				}
				a.Secrets[k] = v
			}
			// An OIDC app's client secret on another server: the
			// controller's, which the sign-in page checks (sso.go).
			if n != m.Node && s.Package.SSO != nil && s.Package.SSO.OIDC != nil && generate.SSOOn(m.Lab, s.Package, s.Instance) {
				if v, err := m.clientSecret(context.Background(), name); err != nil {
					m.Log.Error("single sign-on's client secret", "service", name, "err", err)
				} else {
					if a.Secrets == nil {
						a.Secrets = map[string][]byte{}
					}
					a.Secrets[generate.SSOSecretName(name)] = v
				}
			}
			// Its password for the controller's mail server, which checks
			// it (SPEC.md §6.13).
			if n != m.Node && s.Package.Mail != nil {
				if v, err := m.mailPassword(context.Background(), name); err != nil {
					m.Log.Error("a service's password for the mail server", "service", name, "err", err)
				} else {
					if a.Secrets == nil {
						a.Secrets = map[string][]byte{}
					}
					a.Secrets[generate.MailSecretName(name)] = v
				}
			}
			if slices.Contains(m.setUp, name) {
				a.SetUp = append(a.SetUp, name)
			}
		}
		if n == m.Node {
			a.Proxied = m.proxied(services, id)
			// The controller forwards its servers' backups to other labs
			// (SPEC.md §10.10).
			a.ProxyPorts = m.proxyPorts(context.Background())
		}
		// Other labs' stores live on the server offering storage.
		if n.Identity().ID == m.Guests().GuestServer(context.Background()) {
			a.Guests, a.GuestAddr = m.Guests().guestStores(context.Background())
		} else if mv, ok := m.GuestMove(context.Background()); ok && mv.From == id {
			// The server other labs' backups moved from keeps answering
			// them (their link and the guest API, without their stores)
			// until it leaves, so each hears where they went.
			_, a.GuestAddr = m.Guests().guestStores(context.Background())
		}
		a.Storage = m.storageFor(context.Background(), id)
		a.Libraries = m.librariesFor(context.Background(), id)
		a.Links = m.linksFor(context.Background(), infos, id)
		a.Successors = m.successorsFor(context.Background(), infos, id)
		if a.Links != nil {
			// The lab's VPN's traffic over the link to the controller.
			a.Links.ToController = m.vpnToController(devices, id, infos[id].Home)
			// The server devices connect to forwards the controller's
			// answers back to them.
			a.Links.PassesOn = devices.Elsewhere && id == m.VPNElsewhere()
		}
		if id == edge {
			names := m.withStatusPage()
			names.Direct, names.DirectHome, names.Public.Edge = lab.Direct, lab.DirectHome, edge
			a.Edge, a.PortForwards = edgeConfig(names, services, m.edgeDirect(names, services, infos), ownNames(names, services, edge)), atEdge
			if a.Links != nil && len(atEdge) > 0 {
				// Roostack's network's interface forwards the answers.
				a.Links.PassesOn = true
			}
		}
		if n == m.Node {
			a.PortForwards = atController
		}
		a.Tunnels = tunnels[id]
		if id == vpnServer {
			a.People = people
		}
		// Its own tunnel to Roostack Cloud's relay, serving directly
		// (relayservers.go).
		if n != m.Node && slices.Contains(relayTunnelServers(paused.Public.Relay && m.Relay.Tunnel != nil, direct), id) {
			wg := m.Relay.Tunnel(id)
			a.Relay = &wg
		}
		a.Glances = glancesBinds[id]
		n.Apply(a)
	}
	m.secrets, m.setUp = nil, nil
	if m.Applying != nil {
		go m.Applying()
	}
	// Every server has its packages now (Remote.Apply encodes them before
	// returning), so copies no service uses can go (SPEC.md §8.3.1).
	// A service updating keeps its previous version until it's done.
	var keep []string
	for name, version := range m.keptVersions() {
		if i := slices.IndexFunc(services, func(s state.Service) bool { return s.Name() == name }); i >= 0 {
			keep = append(keep, m.Lab.Paths.LabPackageFile(services[i].Instance.Package, version))
		}
	}
	if err := state.PrunePackages(m.Lab.Paths, services, keep...); err != nil {
		m.Log.Error("deleting unused package copies", "err", err)
	}
}

// allocateAndSave places services that have no host yet on this server
// and gives every server's routes their ports (per server: each has its
// own), saving what changed so ports never change. Callers hold m.mu.
func (m *Manager) allocateAndSave(services []state.Service) error {
	changed := state.AssignHosts(services, m.Lab.NodeID)
	hosts := map[string]bool{}
	for _, s := range services {
		hosts[s.Instance.Host] = true
	}
	for host := range hosts {
		ported, err := state.AllocatePorts(m.onNode(services, host))
		if err != nil {
			return err
		}
		for _, s := range ported {
			if !slices.ContainsFunc(changed, func(c state.Service) bool { return c.Name() == s.Name() }) {
				changed = append(changed, s)
			}
		}
	}
	for _, s := range changed {
		if err := s.Instance.Save(state.InstanceFile(m.Lab, s.Name())); err != nil {
			return err
		}
	}
	return nil
}

// Status reports this server's current or last apply.
func (m *Manager) Status() ApplyStatus {
	st := m.Node.Status()
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.assignErr != nil {
		st.LastErr, st.Finished = m.assignErr, true
	}
	return st
}

// Servers lists the lab's servers: this one (the controller) first.
func (m *Manager) Servers() ([]Server, error) {
	all, err := state.LoadServices(m.Lab)
	if err != nil {
		return nil, err
	}
	names := func(id string) []string {
		var out []string
		for _, s := range m.onNode(all, id) {
			out = append(out, s.Name())
		}
		slices.Sort(out)
		return out
	}
	id := m.Node.Identity()
	servers := []Server{{ID: id.ID, Name: id.Name, Controller: true, This: true, Reachable: true, Status: m.Status(),
		Services: names(m.Lab.NodeID)}}
	others := m.others()
	statuses := make([]ApplyStatus, len(others))
	reachable := make([]bool, len(others))
	// Ask every server at once: an unreachable one takes a few seconds.
	var wg sync.WaitGroup
	for i, r := range others {
		wg.Go(func() { statuses[i], reachable[i] = r.Status(), r.Settings() != nil })
	}
	wg.Wait()
	for i, r := range others {
		rid := r.Identity()
		var waiting []string
		for _, w := range waitingOn(all, rid.ID) {
			waiting = append(waiting, w.Name())
		}
		servers = append(servers, Server{ID: rid.ID, Name: rid.Name, Status: statuses[i], Reachable: reachable[i],
			Services: names(rid.ID), Waiting: waiting,
			UnreachableSince: m.unreachableSince(context.Background(), rid.ID, reachable[i])})
	}
	if m.Registry != nil {
		certs := m.Registry.CertExpiries(context.Background())
		for i := range servers {
			servers[i].CertExpires = certs[servers[i].ID]
		}
	}
	return servers, nil
}

// ServiceState is a service's state and where it runs.
type ServiceState struct {
	Status string
	// Server is the name of the server it runs on.
	Server string
}

// ServiceStates reports every service's state, asking each server.
func (m *Manager) ServiceStates(ctx context.Context) map[string]ServiceState {
	nodes := []node.Node{m.Node}
	for _, r := range m.others() {
		nodes = append(nodes, r)
	}
	results := make([]map[string]string, len(nodes))
	var wg sync.WaitGroup
	for i, n := range nodes {
		wg.Go(func() {
			states, err := n.ServiceStates(ctx)
			if err != nil {
				m.Log.Warn("reading service states", "server", n.Identity().Name, "err", err)
			}
			results[i] = states
		})
	}
	wg.Wait()
	out := map[string]ServiceState{}
	for i, n := range nodes {
		for name, st := range results[i] {
			out[name] = ServiceState{Status: st, Server: n.Identity().Name}
		}
	}
	return out
}

// pullGap is the least time between two assignment fetches by one server
// (M26 of the 2026-10-16 review). A server fetches when it starts, every
// 15 minutes, and every 30 seconds while fetching fails.
const pullGap = 10 * time.Second

// ErrPullTooSoon refuses a server fetching its assignment again within
// pullGap.
var ErrPullTooSoon = errors.New("this server fetched its assignment moments ago; try again shortly")

// pullTimes are when each server last fetched its assignment.
type pullTimes struct {
	mu   sync.Mutex
	last map[string]time.Time
}

// PendingFor returns the assignment a server fetches when it starts and
// every so often (SPEC.md §10.3: nodes pull): the latest one built for
// it. Only when there's none yet (the controller restarted since) does it
// build them, which applies on every server, so a taken-over server
// asking again and again can't keep the controller reloading its
// firewall; and a server asking within pullGap of its last fetch is
// refused (ErrPullTooSoon). ErrNotFound for a server not in the lab.
func (m *Manager) PendingFor(id string) (node.WireAssignment, error) {
	m.pulls.mu.Lock()
	if last, ok := m.pulls.last[id]; ok && time.Since(last) < cmp.Or(m.waits.pullGap, pullGap) {
		m.pulls.mu.Unlock()
		return node.WireAssignment{}, ErrPullTooSoon
	}
	if m.pulls.last == nil {
		m.pulls.last = map[string]time.Time{}
	}
	m.pulls.last[id] = time.Now()
	m.pulls.mu.Unlock()
	type pending interface {
		Pending() (node.WireAssignment, bool)
	}
	var p pending
	for _, r := range m.others() {
		if r.Identity().ID == id {
			p, _ = r.(pending)
		}
	}
	if p == nil {
		return node.WireAssignment{}, ErrNotFound
	}
	if w, ok := p.Pending(); ok {
		return w, nil
	}
	m.Apply()
	if w, ok := p.Pending(); ok {
		return w, nil
	}
	return node.WireAssignment{}, ErrNotFound
}

// RemoveServer takes another server out of the lab. Its services must be
// moved or removed first. It is asked to leave (it may be switched off);
// either way, it loses its access to the lab's network.
func (m *Manager) RemoveServer(ctx context.Context, id string) error {
	if err := m.paused(ctx); err != nil {
		return err
	}
	if m.Registry == nil || id == m.Lab.NodeID {
		return ErrNotFound
	}
	var r RemoteServer
	for _, o := range m.others() {
		if o.Identity().ID == id {
			r = o
		}
	}
	if r == nil {
		return ErrNotFound
	}
	all, err := state.LoadServices(m.Lab)
	if err != nil {
		return err
	}
	if on := m.onNode(all, id); len(on) > 0 {
		return usererr.New("%s is still running %s. Remove it first or move it to another server.",
			r.Identity().Name, on[0].Title())
	}
	if w := waitingOn(all, id); len(w) > 0 {
		// Its backups are how they come back: keep it until they have.
		return usererr.New("%s is waiting to be restored from %s's backups. Restore it or remove it first.",
			w[0].Title(), r.Identity().Name)
	}
	reachable := r.Settings() != nil
	if err := r.Leave(ctx); err != nil || !reachable {
		if err != nil {
			m.Log.Warn("server didn't answer; removing it anyway", "server", r.Identity().Name, "err", err)
		}
		// If it comes back, it finds this in its backups and stands down
		// rather than backing up stale copies (backup/fence.go).
		m.markRemoved(ctx, id)
	}
	m.forgetServerBackups(ctx, id)
	if err := m.Registry.Remove(ctx, id); err != nil {
		return err
	}
	if m.Settings != nil {
		m.Settings.SetSetting(ctx, unreachableKey+id, "")
	}
	// It's out of the lab: stop retrying anything to it.
	if c, ok := r.(interface{ Close() }); ok {
		c.Close()
	}
	return nil
}

// RenameServer changes a server's name. Renaming this server restarts
// Roostack (RenameSelf), which reads its name at startup.
func (m *Manager) RenameServer(ctx context.Context, id, name string) error {
	name = strings.TrimSpace(name)
	if name == "" || len([]rune(name)) > 40 || strings.ContainsFunc(name, unicode.IsControl) {
		return usererr.New("Choose a name of up to 40 characters.")
	}
	if id == m.Lab.NodeID {
		if m.RenameSelf == nil {
			return ErrNotFound
		}
		return m.RenameSelf(name)
	}
	for _, o := range m.others() {
		if o.Identity().ID != id {
			continue
		}
		if err := m.Registry.Rename(ctx, id, name); err != nil {
			return err
		}
		if err := o.Rename(ctx, name); err != nil {
			m.Log.Warn("server didn't take its new name", "server", name, "err", err)
		}
		return nil
	}
	return ErrNotFound
}

// ServiceInfo is everything the UI shows about a service: where it runs
// and what its server reports about it.
type ServiceInfo struct {
	node.ServiceDetail
	// Server names the server it runs on; ServerID is its ID.
	Server, ServerID string
	// LastBackup is when its server last finished a backup with it in
	// (zero: never, it was installed since, or backups aren't set up
	// there).
	LastBackup time.Time
}

// ServiceInfos describes every service, asking each server.
func (m *Manager) ServiceInfos(ctx context.Context) map[string]ServiceInfo {
	nodes := m.allNodes()
	type result struct {
		details map[string]node.ServiceDetail
		backup  *store.BackupRun
	}
	results := make([]result, len(nodes))
	var wg sync.WaitGroup
	for i, n := range nodes {
		wg.Go(func() {
			d, err := n.ServiceDetails(ctx)
			if err != nil {
				m.Log.Warn("reading service details", "server", n.Identity().Name, "err", err)
			}
			results[i].details = d
			if b := n.Backups(); b != nil {
				if st, err := b.Status(ctx); err == nil {
					results[i].backup = st.LastOK
				}
			}
		})
	}
	wg.Wait()
	out := map[string]ServiceInfo{}
	for i, n := range nodes {
		for name, d := range results[i].details {
			info := ServiceInfo{ServiceDetail: d, Server: n.Identity().Name, ServerID: n.Identity().ID}
			// A backup from before runs listed their services counts.
			if b := results[i].backup; b != nil && (b.Services == nil || slices.Contains(b.Services, name)) {
				info.LastBackup = b.Finished
			}
			out[name] = info
		}
	}
	return out
}

// ServerBuiltIns is Roostack's own parts on one server.
type ServerBuiltIns struct {
	Server string
	Items  []node.BuiltIn
	// Err is why the server couldn't say (e.g. unreachable).
	Err error
}

// AllBuiltIns lists Roostack's own parts on every server.
func (m *Manager) AllBuiltIns(ctx context.Context) []ServerBuiltIns {
	nodes := m.allNodes()
	out := make([]ServerBuiltIns, len(nodes))
	var wg sync.WaitGroup
	for i, n := range nodes {
		wg.Go(func() {
			items, err := n.BuiltIns(ctx)
			out[i] = ServerBuiltIns{Server: n.Identity().Name, Items: items, Err: err}
		})
	}
	wg.Wait()
	return out
}

// allNodes is this server, then the others.
func (m *Manager) allNodes() []node.Node {
	nodes := []node.Node{m.Node}
	for _, r := range m.others() {
		nodes = append(nodes, r)
	}
	return nodes
}

// joinedWait is how long the controller waits for a server that just
// joined to answer (it restarts as part of the lab first).
var joinedWait = 10 * time.Minute

// MatchTimezone gives a server that just joined the controller's time
// zone, so the lab's schedules (backups, updates) and logs line up. It
// waits for the server to answer; the Owner can change it afterwards.
func (m *Manager) MatchTimezone(ctx context.Context, id string) {
	if m.Node == nil || m.Node.Settings() == nil {
		return
	}
	zone, _, err := m.Node.Settings().Timezones(ctx)
	if err != nil || zone == "" {
		return
	}
	deadline := time.Now().Add(joinedWait)
	for time.Now().Before(deadline) {
		if n := m.node(id); n != nil {
			if set := n.Settings(); set != nil {
				changed, err := set.SetTimezone(ctx, zone)
				switch {
				case err != nil:
					m.Log.Warn("giving a new server the lab's time zone", "server", m.nameOf(id), "err", err)
				case changed:
					m.Log.Info("gave a new server the lab's time zone", "server", m.nameOf(id), "zone", zone)
				}
				return
			}
		}
		if !sleep.For(ctx, 5*time.Second) {
			return
		}
	}
	m.Log.Warn("a new server didn't answer, so it keeps its own time zone", "server", m.nameOf(id))
}

// markRemoved leaves the removed mark in each of a removed server's
// repositories the controller can write to.
func (m *Manager) markRemoved(ctx context.Context, id string) {
	m.markRepos(ctx, id, func(ctx context.Context, repo *backup.Repo) error { return repo.MarkRemoved(ctx, m.nameOf(id)) })
}

// MarkPromoted leaves the promoted mark in each of the old controller's
// repositories this one can write to, once it was promoted from a replica
// (SPEC.md §10.1, "Promotion"), so the old one stands down if it comes
// back (backup.TagPromoted). by is this server's name.
func (m *Manager) MarkPromoted(ctx context.Context, old, by string) {
	m.markRepos(ctx, old, func(ctx context.Context, repo *backup.Repo) error { return repo.MarkPromoted(ctx, by) })
}

// markRepos leaves a mark in each of a server's repositories the
// controller can write to, but not one another server carries on in.
func (m *Manager) markRepos(ctx context.Context, id string, mark func(context.Context, *backup.Repo) error) {
	if m.BackupStore == nil {
		return
	}
	targets, _ := m.BackupStore.BackupTargets(ctx)
	copies, _ := m.BackupStore.BackupCopies(ctx)
	all := append(targets, copies...)
	for _, t := range all {
		if t.ServerID != id || destination.Parse(t.Provider).Kind == destination.Setup {
			continue
		}
		// A server that replaced it carries on in this repository.
		if slices.ContainsFunc(all, func(o store.BackupTarget) bool { return o.ServerID != id && o.Repository == t.Repository }) {
			continue
		}
		repo, err := m.adminRepo(ctx, t)
		if err == nil {
			err = mark(ctx, repo)
		}
		if err != nil {
			m.Log.Warn("marking a server's backups", "server", m.nameOf(id), "err", err)
		}
	}
}

// ServiceFiles are the files Roostack writes for a service, for its page's
// technical side: its Quadlet units and config files (on the server it
// runs on) and its Caddy site (on the controller, which forwards to the
// service's server when it's another one). Generation is pure, so these
// are what the servers have, made again here rather than read from them;
// config files with their secrets as placeholders, which only the server
// fills in (SPEC.md §8.1).
type ServiceFiles struct {
	QuadletDir, CaddySitesDir string
	Quadlets                  []generate.File
	CaddySite                 *generate.File
	ConfigFiles               []generate.ConfigFile
}

// ServiceFiles makes a service's files as its servers write them.
func (m *Manager) ServiceFiles(name string) (*ServiceFiles, error) {
	p, in, err := m.installedService(name)
	if err != nil {
		return nil, err
	}
	// As written now: only its network and databases while it waits for
	// its data (SPEC.md §8.4).
	out, err := state.Output(m.Lab, state.Service{Package: p, Instance: in})
	if err != nil {
		return nil, err
	}
	f := &ServiceFiles{QuadletDir: m.Lab.Paths.QuadletDir(), CaddySitesDir: m.Lab.Paths.CaddySitesDir(),
		Quadlets: out.Quadlets, CaddySite: out.CaddySite, ConfigFiles: out.ConfigFiles}
	if in.HostOr(m.Lab.NodeID) != m.Lab.NodeID {
		f.CaddySite = nil
		for _, r := range m.others() {
			if r.Identity().ID == in.Host {
				if proxy, err := generate.ProxySite(m.labDirect(), p, in, r.Address()); err == nil {
					f.CaddySite = proxy.CaddySite
				}
			}
		}
	}
	return f, nil
}

// ServerRelease is a server's Roostack release, as it last said ("" if
// unknown).
func (m *Manager) ServerRelease(id string) string {
	if v, ok := m.node(id).(interface{ RoostackRelease() string }); ok {
		return v.RoostackRelease()
	}
	return ""
}

// ServerHomeAddresses are a server's addresses on its home network, as it
// last said (none known: nil).
func (m *Manager) ServerHomeAddresses(ctx context.Context, id string) []string {
	if l := node.Capability(m.node(id), node.Node.Linked); l != nil {
		addrs, _ := l.LinkStatus(ctx)
		return addrs
	}
	return nil
}
