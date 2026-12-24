package manager

import (
	"context"
	"crypto/x509"
	"net"
	"os"
	"strconv"
	"time"

	"roostack.cloud/roostack/internal/config"
	"roostack.cloud/roostack/internal/generate"
	"roostack.cloud/roostack/internal/labnet"
	"roostack.cloud/roostack/internal/monitor"
	"roostack.cloud/roostack/internal/node"
	"roostack.cloud/roostack/internal/state"
	"roostack.cloud/roostack/internal/usererr"
)

// CaddyLocal is where the controller reaches its own Caddy, which serves
// every service's address in the lab (SPEC.md §6.15): asked from this
// server, a private address is allowed in, and DNS and the router don't
// come into it.
const CaddyLocal = "127.0.0.1:443"

// MonitorChecks are the checks Roostack makes by itself (SPEC.md §6.15):
// each route of each service, through this server's Caddy, and each other
// server's lab API. A service that's stopped, starting, being set up,
// updated or restored, or whose server isn't answering, is paused; one
// someone has turned off has no checks (generate.Off).
func (m *Manager) MonitorChecks(ctx context.Context) []monitor.Check {
	var out []monitor.Check
	servers, _ := m.Servers()
	unreachable := map[string]bool{} // server names
	for _, s := range servers {
		if s.This {
			continue
		}
		if !s.Reachable {
			unreachable[s.Name] = true
		}
		if r, ok := m.remote(s.ID); ok && r.Address() != "" {
			out = append(out, monitor.Check{Key: "server:" + s.ID, Kind: monitor.KindServer, Name: s.Name,
				Address: "over the lab network", Server: s.Name, TCP: net.JoinHostPort(r.Address(), strconv.Itoa(labnet.Port)), Alert: true})
		}
	}
	if !m.Lab.HasAddress() {
		return out
	}
	services, err := state.LoadServices(m.Lab)
	if err != nil {
		m.Log.Error("listing services to monitor", "err", err)
		return out
	}
	states := m.ServiceStates(ctx)
	lab := m.labNow()
	roots := localRoots(lab)
	// Addresses servers serving directly serve themselves are checked at
	// those servers, as visitors reach them (SPEC.md §10.5).
	direct := m.DirectAddrs()
	for _, s := range services {
		name := s.Name()
		gen, err := state.Output(lab, s)
		if err != nil {
			continue
		}
		st := states[name]
		paused := m.monitorPaused(ctx, name, st, unreachable[st.Server])
		for _, rm := range gen.Monitors {
			dial := CaddyLocal
			if addr, ok := direct[rm.Host]; ok {
				dial = net.JoinHostPort(addr, "443")
			}
			out = append(out, monitor.Check{
				Key: "service:" + name + ":" + rm.Route, Kind: monitor.KindService, Name: s.Title(), Address: rm.Host,
				Service: name, Server: st.Server,
				URL: "https://" + rm.Host + rm.Path, Dial: dial, Statuses: rm.Statuses, Behind: m.behindSignIn(lab, s),
				BadRequestDown: s.Instance.Existing != nil,
				Paused:         paused, Alert: true, Public: rm.Public, Roots: roots,
				PublicPaused: rm.Public && generate.Paused(lab, s.Package, s.Instance),
			})
		}
	}
	return out
}

// localRoots, on a test address (SPEC.md §6.6), is Caddy's own certificate
// authority, which signs its certificates, so that the checks still verify
// each one's name and dates; nil otherwise, for the system's. Read each
// time, as Caddy makes it when it first starts: until then, nothing is
// trusted, and the checks say the certificate isn't valid.
func localRoots(lab config.Lab) *x509.CertPool {
	if !lab.TestAddress() {
		return nil
	}
	pool := x509.NewCertPool()
	if pem, err := os.ReadFile(lab.Paths.CaddyLocalRoot()); err == nil {
		pool.AppendCertsFromPEM(pem)
	}
	return pool
}

// monitorPaused says why a service isn't checked now, or "".
func (m *Manager) monitorPaused(ctx context.Context, name string, st ServiceState, serverDown bool) string {
	switch {
	case serverDown:
		return "its server isn't answering"
	case m.Updating(name) != nil:
		return "it's being updated"
	case m.Busy(name) != "":
		return "it's " + m.Busy(name)
	}
	if n := m.NodeFor(name); n != nil {
		if hs := n.InstallStatus(ctx, name); hs.Running || hs.Pending {
			return "it's being set up"
		}
	}
	switch st.Status {
	case "running", "failed":
		return ""
	case "starting":
		return "it's starting"
	case "stopped":
		return "it's stopped"
	}
	return "Roostack can't tell whether it's running"
}

// remote is another server by ID.
func (m *Manager) remote(id string) (RemoteServer, bool) {
	for _, r := range m.others() {
		if r.Identity().ID == id {
			return r, true
		}
	}
	return nil, false
}

// StatusPageOn says whether the public status page is on (SPEC.md §6.15).
func (m *Manager) StatusPageOn() bool { return m.labNow().Monitoring.StatusPage }

// SetStatusPage turns the public status page on or off: lab.yaml keeps
// it, and the apply serves it (Caddy) and makes its name public (DNS
// records, edges, Roostack Cloud's relay) or stops.
func (m *Manager) SetStatusPage(on bool) error {
	if on && !m.Lab.HasAddress() {
		return usererr.New("The status page needs your lab to have an address first.")
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if err := m.saveLab(func(l *config.Lab) { l.Monitoring.StatusPage = on }); err != nil {
		return err
	}
	m.startApplyLocked("Turning the public status page " + map[bool]string{true: "on", false: "off"}[on])
	return nil
}

// StatusPageProgress is how turning the status page on or off is going,
// for its card (SPEC.md §6.15, "While it's being turned on").
type StatusPageProgress struct {
	// Applying: the switch changed, and Caddy doesn't serve it that way
	// yet; Failed is the apply's error if one failed meanwhile.
	Applying bool
	Failed   string
	// Applied is when an apply last turned it on or off since Roostack
	// started, zero if none has.
	Applied time.Time
}

// StatusPageProgress is how turning the status page on or off is going,
// from this server's last successful apply (its Caddy serves the page).
func (m *Manager) StatusPageProgress() StatusPageProgress {
	l, ok := m.Node.(interface{ StatusPageApplied() node.StatusPageApplied })
	if !ok {
		return StatusPageProgress{}
	}
	a := l.StatusPageApplied()
	if a.Known && a.On != m.StatusPageOn() {
		p := StatusPageProgress{Applying: true}
		if !a.Running {
			p.Failed = a.LastErr
		}
		return p
	}
	return StatusPageProgress{Applied: a.At}
}

// withStatusPage is the lab's settings with the status page's switch and
// the domain itself as last set, and the services Roostack Cloud won't carry as the last
// assignment worked them out.
func (m *Manager) withStatusPage() config.Lab {
	lab := m.Lab
	lab.Monitoring.StatusPage = m.StatusPageOn()
	lab.DomainItself = m.labNow().DomainItself
	// The services Roostack Cloud won't carry have no public names
	// (cloudpublic.go).
	if r := m.refused.Load(); r != nil {
		lab.Public.Refused = *r
	}
	return lab
}
