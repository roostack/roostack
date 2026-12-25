package manager

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"maps"
	"net"
	"os"
	"slices"
	"strconv"
	"strings"
	"time"

	"roostack.cloud/roostack/internal/activity"
	"roostack.cloud/roostack/internal/config"
	"roostack.cloud/roostack/internal/generate"
	"roostack.cloud/roostack/internal/instance"
	"roostack.cloud/roostack/internal/labnet"
	"roostack.cloud/roostack/internal/node"
	"roostack.cloud/roostack/internal/pkgspec"
	"roostack.cloud/roostack/internal/state"
	"roostack.cloud/roostack/internal/usererr"
)

// Existing services (SPEC.md §8.6): something already running on the home
// network that Roostack gives a web address but doesn't run. Each is a
// service like any other, from the built-in package (pkgspec.Existing), on
// the server whose home network it's on.

// ExistingRequest is what the form for an existing service collects.
type ExistingRequest struct {
	// Title is what people call it; Address, where it is on the home
	// network, as typed (http://192.168.1.20:8111).
	Title, Address string
	// Subdomain is the first part of its web address.
	Subdomain string
	// Host is the server on the same network, which passes visitors on.
	Host string
	// SSO asks for the lab's sign-in first. Public makes it public from
	// the start. ChangeExisting leaves both as they are: its page has them.
	SSO, Public bool
	// AcceptSeenAsHome is PublicRequest's, for one that's public from the
	// start.
	AcceptSeenAsHome bool
}

// seenAsHome refuses to let the internet reach an existing service without
// the lab's sign-in until the Owner confirms they've checked it: it sees
// every visitor at its server's home address, so what it lets devices at
// home do without a password, anyone could (SPEC.md §8.6).
func seenAsHome(title string) error {
	return usererr.New("Tick the box to confirm you've checked what %s lets people do without a password.", title)
}

// ExistingServer is a server an existing service could be reached through.
type ExistingServer struct {
	ID, Name string
	// This is the server serving the page.
	This bool
}

// ExistingServers are the lab's servers that may be on a home network
// with other things on it: all but those with a public address of their
// own, which are in the cloud.
func (m *Manager) ExistingServers(ctx context.Context) ([]ExistingServer, error) {
	servers, err := m.Servers()
	if err != nil {
		return nil, err
	}
	infos := m.linkInfos(ctx)
	var out []ExistingServer
	for _, s := range servers {
		cloud := infos[s.ID].PublicIPv4
		if s.Controller {
			cloud = cloud || hasPublicIPv4() || m.labNow().OnInternet()
		}
		if !cloud {
			out = append(out, ExistingServer{ID: s.ID, Name: s.Name, This: s.This})
		}
	}
	return out, nil
}

// hasPublicIPv4 says whether this server is in the cloud (tests replace it).
var hasPublicIPv4 = labnet.HasPublicIPv4

// CheckExisting checks an address as it's typed into the form: whether
// the server would pass visitors on to it (a usererr.Error says why not),
// and what answers there.
func (m *Manager) CheckExisting(ctx context.Context, host, address string) (node.ExistingCheck, error) {
	e, err := instance.ParseExisting(address)
	if err != nil {
		return node.ExistingCheck{}, usererr.New("%s", err)
	}
	return m.checkExisting(ctx, cmp.Or(host, m.Lab.NodeID), *e)
}

// checkExisting refuses an address that's one of the lab's own servers,
// then asks server host, which refuses any other it won't connect to.
func (m *Manager) checkExisting(ctx context.Context, host string, e instance.Existing) (node.ExistingCheck, error) {
	var none node.ExistingCheck
	n := m.node(host)
	if n == nil {
		return none, usererr.New("Choose the server that's on the same network.")
	}
	// A lab's servers have ports only Roostack should reach.
	for id, addrs := range m.homeAddrsOfServers(ctx) {
		if slices.Contains(addrs, e.Address) {
			return none, usererr.New("%s is %s, one of this lab's own servers, so Roostack won't pass visitors on to it.", e.Address, m.nameOf(id))
		}
	}
	x := node.Capability(n, node.Node.Existing)
	if x == nil {
		return none, usererr.New("%s can't reach services on your home network.", m.nameOf(host))
	}
	if !m.reachable(host) {
		return none, usererr.New("Roostack can't reach %s right now.", m.nameOf(host))
	}
	check, err := x.CheckExisting(ctx, e)
	if errors.Is(err, node.ErrNotFound) {
		return none, usererr.New("%s has an older Roostack that can't do this yet, so update it first.", m.nameOf(host))
	}
	return check, err
}

// homeAddrsOfServers are the addresses each of the lab's servers has on
// its own network.
func (m *Manager) homeAddrsOfServers(ctx context.Context) map[string][]string {
	own := homeAddrs()
	if ip := m.labNow().DNS.LANIP; ip != "" {
		own = append(own, ip)
	}
	out := map[string][]string{m.Lab.NodeID: own}
	for id, info := range m.linkInfos(ctx) {
		out[id] = append(out[id], info.Home...)
	}
	return out
}

// existingID is the ID of a new existing service, from its subdomain:
// existing-nas, or existing-nas-2 if that's taken.
func existingID(subdomain string, taken func(string) bool) string {
	base := pkgspec.ExistingName + "-" + subdomain
	for strings.Contains(base, "--") {
		base = strings.ReplaceAll(base, "--", "-")
	}
	for n := 1; ; n++ {
		end := ""
		if n > 1 {
			end = "-" + strconv.Itoa(n)
		}
		id := strings.TrimSuffix(base[:min(len(base), instance.MaxName-len(end))], "-") + end
		if !taken(id) {
			return id
		}
	}
}

// existingTitle checks what an existing service will be called.
func existingTitle(title string) (string, error) {
	if strings.TrimSpace(title) == "" {
		return "", usererr.New("Give it a name, such as NAS.")
	}
	return checkTitle(title, pkgspec.Existing())
}

// existingFrom checks a request's name and address, asking its server.
// What's there needn't answer now: it may be turned off.
func (m *Manager) existingFrom(ctx context.Context, req ExistingRequest) (title, sub, host string, e *instance.Existing, check node.ExistingCheck, err error) {
	if title, err = existingTitle(req.Title); err != nil {
		return
	}
	if e, err = instance.ParseExisting(req.Address); err != nil {
		err = usererr.New("%s", err)
		return
	}
	if sub = strings.ToLower(strings.TrimSpace(req.Subdomain)); sub == "" {
		err = usererr.New("Choose its web address, such as nas.")
		return
	}
	host = cmp.Or(req.Host, m.Lab.NodeID)
	check, err = m.checkExisting(ctx, host, *e)
	return
}

// refusesProxy is why a Home Assistant that would refuse every visitor
// can't be used yet, or nil.
func refusesProxy(check node.ExistingCheck) error {
	if !check.RefusesProxy {
		return nil
	}
	return usererr.New("Home Assistant is refusing visitors from your lab. In its settings, add %s to its trusted proxies, then try again. Check shows each step.", check.From)
}

// AddExisting gives an existing service a web address, and starts applying
// it. It returns the service's ID.
func (m *Manager) AddExisting(ctx context.Context, req ExistingRequest) (string, error) {
	if err := m.paused(ctx); err != nil {
		return "", err
	}
	title, sub, host, e, check, err := m.existingFrom(ctx, req)
	if err != nil {
		return "", err
	}
	if err := refusesProxy(check); err != nil {
		return "", err
	}
	p := pkgspec.Existing()
	in := &instance.Instance{Package: p.Name, Title: title, Host: host, Version: p.Version, Updates: instance.UpdatesNotify,
		Existing: e, SSO: req.SSO && m.ssoAtInstall(p, host), Routes: map[string]instance.RouteOverride{}}
	route := instance.RouteOverride{Subdomain: sub}
	if req.Public && !in.SSO && !req.AcceptSeenAsHome {
		return "", seenAsHome(title)
	}
	if req.Public {
		route.Exposure = pkgspec.ExposurePublic
	}
	in.Routes[MainRoute(p)] = route

	m.mu.Lock()
	defer m.mu.Unlock()
	services, err := state.LoadServices(m.Lab)
	if err != nil {
		return "", err
	}
	in.Name = existingID(sub, func(id string) bool {
		return slices.ContainsFunc(services, func(s state.Service) bool { return s.Name() == id })
	})
	if err := m.allocateAndSave(services); err != nil {
		return "", err
	}
	if err := m.saveBuiltIn(append(services, state.Service{Instance: in, Package: p}), in, p); err != nil {
		return "", err
	}
	m.startApplyLocked("Adding " + title)
	return in.Name, nil
}

// ChangeExisting changes an existing service's name, web address, where it
// is, or the server that passes visitors on to it, and applies the change.
// One whose server is gone gets its new server this way too.
func (m *Manager) ChangeExisting(ctx context.Context, name string, req ExistingRequest) error {
	if err := m.paused(ctx); err != nil {
		return err
	}
	if _, _, err := m.existing(name); err != nil {
		return err
	}
	title, sub, host, e, check, err := m.existingFrom(ctx, req)
	if err != nil {
		return err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	services, err := state.LoadServices(m.Lab)
	if err != nil {
		return err
	}
	i := slices.IndexFunc(services, func(s state.Service) bool { return s.Name() == name })
	if i < 0 {
		return ErrNotFound
	}
	in, p := services[i].Instance, services[i].Package
	// Only a new place needs it: its name can change whatever it answers.
	if in.HostOr(m.Lab.NodeID) != host || *in.Existing != *e {
		if err := refusesProxy(check); err != nil {
			return err
		}
	}
	in.Title, in.Existing = title, e
	route := in.Routes[MainRoute(p)]
	route.Subdomain = sub
	if in.HostOr(m.Lab.NodeID) != host {
		in.Host, route.Port = host, 0 // ports are per server
	}
	in.Waiting = false
	if in.Routes == nil {
		in.Routes = map[string]instance.RouteOverride{}
	}
	in.Routes[MainRoute(p)] = route
	if err := m.saveBuiltIn(services, in, p); err != nil {
		return err
	}
	m.startApplyLocked("Changing " + title)
	return nil
}

// saveBuiltIn gives in, one of services and of a package built into
// Roostack, its port, checks that its server
// would still generate, and saves it. Callers hold mu.
func (m *Manager) saveBuiltIn(services []state.Service, in *instance.Instance, p *pkgspec.Package) error {
	if err := in.Validate(p); err != nil {
		return usererr.New("%s", err)
	}
	onNode := m.onNode(services, in.Host)
	if _, err := state.AllocatePorts(onNode); err != nil {
		return err
	}
	if _, err := state.Desired(m.Lab, onNode, m.proxied(services, in.Host)...); err != nil {
		return clashError(err)
	}
	if _, err := os.Stat(m.Lab.Paths.LabPackageFile(p.Name, p.Version)); err != nil {
		if err := state.KeepPackage(m.Lab.Paths, p.Name, p.Version); err != nil {
			return err
		}
	}
	if err := in.Save(state.InstanceFile(m.Lab, in.ID())); err != nil {
		return err
	}
	if in.SSO {
		m.ssoMu.Lock()
		m.ssoClients = nil // read again: its address is new
		m.ssoMu.Unlock()
	}
	return nil
}

// ExistingInfo is an existing service, for its page and its form.
type ExistingInfo struct {
	Title, Subdomain string
	At               instance.Existing
	// Host is the server that passes visitors on to it, and HostName its
	// name.
	Host, HostName string
	Public         bool
	// Unit is what the names of its units on that server start with.
	Unit string
}

// ExistingService describes an existing service, or nil if the service
// isn't one.
func (m *Manager) ExistingService(name string) *ExistingInfo {
	p, in, err := m.existing(name)
	if err != nil {
		return nil
	}
	host := in.HostOr(m.Lab.NodeID)
	_, routes := generate.Values(m.Lab, p, in)
	rc := routes[MainRoute(p)]
	return &ExistingInfo{Title: p.Title, Subdomain: rc.Subdomain, At: *in.Existing, Host: host, HostName: m.nameOf(host),
		Public: rc.Exposure == pkgspec.ExposurePublic, Unit: "roostack-" + in.ID() + "-" + MainRoute(p)}
}

// existing loads an existing service. ErrNotFound for any other.
func (m *Manager) existing(name string) (*pkgspec.Package, *instance.Instance, error) {
	p, in, err := m.installedService(name)
	if err != nil {
		return nil, nil, err
	}
	if in.Existing == nil {
		return nil, nil, ErrNotFound
	}
	return p, in, nil
}

// prepareExistingMove has another server pass visitors on to an existing
// service (replacing its server, or restoring a lost one's services):
// there's nothing to copy.
func (m *Manager) prepareExistingMove(ctx context.Context, name, to string) (func(context.Context) error, error) {
	p, in, err := m.existing(name)
	if err != nil {
		return nil, err
	}
	check, err := m.checkExisting(ctx, to, *in.Existing)
	if err != nil {
		return nil, err
	}
	done, err := m.begin(name, p.Title, "being moved to "+m.nameOf(to))
	if err != nil {
		return nil, err
	}
	return func(ctx context.Context) (err error) {
		defer done()
		act := m.Activity.Start(activity.Move, fmt.Sprintf("Moving %s to %s", p.Title, m.nameOf(to)))
		defer func() { act.Finish(err) }()
		act.Step("Having %s pass visitors on to %s", m.nameOf(to), in.Existing.HostPort())
		if check.RefusesProxy {
			act.Step("Home Assistant will refuse visitors until %s, %s's address, is added to its trusted proxies", check.From, m.nameOf(to))
		}
		since := time.Now()
		if err := m.switchHost(name, to); err != nil {
			return err
		}
		return m.waitApplied(ctx, m.node(to), name, since)
	}, nil
}

// behindSignIn is where monitoring asks an existing service itself, past
// the lab's sign-in, which answers whether or not the service does: its
// forwarder, on its server. "" for any other service, or without the
// sign-in.
func (m *Manager) behindSignIn(lab config.Lab, s state.Service) string {
	in := s.Instance
	if in.Existing == nil || !generate.SSOOn(lab, s.Package, in) {
		return ""
	}
	addr := "127.0.0.1"
	if r, ok := m.remote(in.HostOr(m.Lab.NodeID)); ok {
		addr = r.Address()
	}
	_, routes := generate.Values(lab, s.Package, in)
	for _, name := range slices.Sorted(maps.Keys(routes)) {
		if port := routes[name].Port; port != 0 && addr != "" {
			return in.Existing.Scheme + "://" + net.JoinHostPort(addr, strconv.Itoa(port)) + "/"
		}
	}
	return ""
}
