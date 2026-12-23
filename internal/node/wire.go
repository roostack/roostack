package node

import (
	"errors"
	"fmt"
	"os"
	"strings"
	"time"

	"roostack.cloud/roostack/internal/agent"
	"roostack.cloud/roostack/internal/caddy"
	"roostack.cloud/roostack/internal/config"
	"roostack.cloud/roostack/internal/generate"
	"roostack.cloud/roostack/internal/instance"
	"roostack.cloud/roostack/internal/labdns"
	"roostack.cloud/roostack/internal/labnet"
	"roostack.cloud/roostack/internal/pkgspec"
	"roostack.cloud/roostack/internal/state"
	"roostack.cloud/roostack/internal/usererr"
)

// What crosses Roostack's network between the controller and a node (SPEC.md
// §10.3): plain data, the same operations the in-process Local offers.

// WireAssignment is an Assignment on the wire. Services travel as their
// instance and package files, so the node needs no catalog of its own.
type WireAssignment struct {
	// Version increases with every assignment; a node ignores older ones.
	Version  int64             `json:"version"`
	Lab      LabContext        `json:"lab"`
	Services []WireService     `json:"services"`
	Secrets  map[string][]byte `json:"secrets,omitempty"`
	SetUp    []string          `json:"set_up,omitempty"`
	Proxied  []WireProxied     `json:"proxied,omitempty"`
	Storage  *Storage          `json:"storage,omitempty"`
	// Guests are other labs' stores, when this server offers storage for
	// them, on its address GuestAddr on the guests' link.
	Guests    []generate.GuestStorage `json:"guests,omitempty"`
	GuestAddr string                  `json:"guest_addr,omitempty"`
	// Links are its direct links to other servers (nil: unchanged).
	Links *agent.Links `json:"links,omitempty"`
	// Successors are where it would look for a promoted controller.
	Successors []Successor `json:"successors,omitempty"`
	// Edge makes it the lab's edge (SPEC.md §10.5).
	Edge *caddy.EdgeConfig `json:"edge,omitempty"`
	// PortForwards are the public ports it sends on to another server
	// (SPEC.md §10.5).
	PortForwards []agent.PortForward `json:"port_forwards,omitempty"`
	// Tunnels are the servers it has a tunnel to (agent.Tunnel).
	Tunnels []string `json:"tunnels,omitempty"`
	// Libraries are its media libraries (SPEC.md §8.1).
	Libraries []agent.Library `json:"libraries,omitempty"`
	// People is the lab's VPN's interface, on the server devices connect
	// to (SPEC.md §10.11).
	People *agent.WireGuard `json:"people,omitempty"`
	// Relay is its own tunnel to Roostack Cloud's relay (SPEC.md §10.5).
	Relay *agent.WireGuard `json:"relay,omitempty"`
	// Glances, when set, has it run Glances listening there (SPEC.md
	// §6.15.1).
	Glances string `json:"glances,omitempty"`
	// Reason says why it was sent, for the apply's log.
	Reason string `json:"reason,omitempty"`
}

// LabContext is the lab-wide settings a node's services need.
type LabContext struct {
	Domain string `json:"domain"`
	Email  string `json:"email,omitempty"`
	// Name is the lab's name (config.Lab), for an app's "Sign in with …"
	// button (single sign-on).
	Name string `json:"name,omitempty"`
	// ControllerName is the name of the server that runs the lab, for a
	// server's own page when it can't reach it.
	ControllerName string `json:"controller_name,omitempty"`
	// TestAddress: the domain is a test address (config.Lab), whose
	// certificates come from Caddy's own authority, for a server serving
	// directly.
	TestAddress bool `json:"test_address,omitempty"`
	// Direct are the servers serving their public routes themselves
	// (config.Lab).
	Direct []string `json:"direct,omitempty"`
	// DirectHome are the servers serving their private routes at home too
	// (config.Lab).
	DirectHome []string `json:"direct_home,omitempty"`
	// SignInServers: an app on another server reaches the sign-in page
	// (config.Lab), for the controller.
	SignInServers bool `json:"sign_in_servers,omitempty"`
	// MailServers: a service on another server reaches the controller's
	// mail server (config.Lab.MailServers).
	MailServers bool `json:"mail_servers,omitempty"`
	// MailReady: the lab can send email, so services get the mail
	// server's settings (config.Lab.MailReady).
	MailReady bool `json:"mail_ready,omitempty"`
	// NoSharing is the Owner's CrowdSec opt-out (config.Public), for the
	// server running Caddy.
	NoSharing bool `json:"no_sharing,omitempty"`
	// EdgeAddrs are the lab's edges' WireGuard addresses (config.Lab), for
	// the server running Caddy.
	EdgeAddrs []string `json:"edge_addrs,omitempty"`
	// RoutersOutside: this server serves its private routes at home with
	// the controller in the cloud, so its routers' home addresses count
	// as outside on them (config.Lab.HomeOutside).
	RoutersOutside bool `json:"routers_outside,omitempty"`
	// WallMemory: a server whose Caddy walls services itself lets people
	// the sign-in page said yes to in the last 24 hours in while it can't
	// reach the controller (node.WallMemory), the Owner's choice.
	WallMemory bool `json:"wall_memory,omitempty"`
	// StatusPage: the server running Caddy serves the public status page
	// (config.Monitoring, SPEC.md §6.15).
	StatusPage bool `json:"status_page,omitempty"`
	// Pause is the lab's pauses of public access (config.Public, SPEC.md
	// §6.16): the server running Caddy answers a paused service's
	// visitors from outside, and the server running it closes its public
	// ports to them.
	Pause config.PublicPause `json:"pause,omitzero"`
	// Refused are the services Roostack Cloud won't carry (config.Public):
	// the server running Caddy keeps their addresses private.
	Refused map[string]string `json:"refused,omitempty"`
	// DomainItself is what the bare domain shows (config.Lab, SPEC.md
	// §5.3), for the server running Caddy.
	DomainItself config.DomainItself `json:"domain_itself,omitzero"`
	// Devices are the lab's VPN devices (config.Lab, SPEC.md §10.11), for
	// Caddy and each server's firewall.
	Devices config.Devices `json:"devices,omitzero"`
	// GlancesSites are the servers' live views, for the server running
	// Caddy (SPEC.md §6.15.1).
	GlancesSites []config.GlancesSite `json:"glances_sites,omitempty"`
	// HomeAddress is where the lab's names point at home (config.Lab),
	// for a DNS server among the services (SPEC.md §6.5.2).
	HomeAddress string `json:"home_address,omitempty"`
	// HomeNames are the names servers at home serve themselves, with
	// their home addresses, on a lab whose controller is in the cloud
	// (config.Lab).
	HomeNames map[string]string `json:"home_names,omitempty"`
	// Resolver, on a server whose own lookups use the lab's DNS server,
	// is that server, as host:port (SPEC.md §6.5.2); "" elsewhere.
	Resolver string `json:"resolver,omitempty"`
	// DNS, on the server that runs Roostack's own DNS server (SPEC.md
	// §6.5.3), is what it answers; nil elsewhere, where it stops.
	DNS *labdns.Config `json:"dns,omitempty"`
}

// WireService is a service's instance and package files.
type WireService struct {
	Instance []byte `json:"instance"`
	Package  []byte `json:"package"`
	// Stop: the controller has stopped it (state.Service.Stop).
	Stop *state.Stop `json:"stop,omitempty"`
}

// WireProxied is a service whose routes the receiving server serves for
// another server.
type WireProxied struct {
	WireService
	Addr string `json:"addr"`
}

// Encode turns an assignment into wire form, reading each package file
// from the lab's own copy (SPEC.md §8.3.1).
func Encode(lab config.Lab, a Assignment, version int64) (WireAssignment, error) {
	w := WireAssignment{Version: version, Lab: a.Lab,
		Secrets: a.Secrets, SetUp: a.SetUp, Storage: a.Storage, Guests: a.Guests, GuestAddr: a.GuestAddr, Links: a.Links, Successors: a.Successors, Edge: a.Edge,
		PortForwards: a.PortForwards, Tunnels: a.Tunnels, Libraries: a.Libraries, People: a.People, Relay: a.Relay, Glances: a.Glances, Reason: a.Reason}
	enc := func(s state.Service) (WireService, error) {
		in, err := s.Instance.Marshal()
		if err != nil {
			return WireService{}, err
		}
		pkg, err := os.ReadFile(lab.Paths.LabPackageFile(s.Instance.Package, s.Instance.Version))
		if err != nil {
			return WireService{}, err
		}
		return WireService{Instance: in, Package: pkg, Stop: s.Stop}, nil
	}
	for _, s := range a.Services {
		ws, err := enc(s)
		if err != nil {
			return w, err
		}
		w.Services = append(w.Services, ws)
	}
	for _, p := range a.Proxied {
		ws, err := enc(p.Service)
		if err != nil {
			return w, err
		}
		w.Proxied = append(w.Proxied, WireProxied{WireService: ws, Addr: p.Addr})
	}
	return w, nil
}

// Decode turns a wire assignment back into one, checking every file.
func Decode(w WireAssignment) (Assignment, error) {
	a := Assignment{Lab: w.Lab, Secrets: w.Secrets, SetUp: w.SetUp, Storage: w.Storage, Guests: w.Guests, GuestAddr: w.GuestAddr,
		Links: w.Links, Successors: w.Successors, Edge: w.Edge, PortForwards: w.PortForwards, Tunnels: w.Tunnels, Libraries: w.Libraries, People: w.People, Relay: w.Relay, Glances: w.Glances, Reason: w.Reason, Version: w.Version}
	dec := func(ws WireService) (state.Service, error) {
		p, err := pkgspec.Parse(ws.Package)
		if err != nil {
			return state.Service{}, err
		}
		in, err := instance.Parse(ws.Instance)
		if err != nil {
			return state.Service{}, err
		}
		if in.Package != p.Name {
			return state.Service{}, fmt.Errorf("instance of %q with package %q", in.Package, p.Name)
		}
		if err := in.Validate(p); err != nil {
			return state.Service{}, err
		}
		// The controller checked the package policy before installing it;
		// a node checks again rather than trust that (SPEC.md §8.3.4).
		// Only a package the Owner added themselves may break it, once
		// they've accepted what it asks for.
		if risks := p.Risks(); len(risks) > 0 && !in.Local {
			return state.Service{}, fmt.Errorf("%s: package %s %s breaks the package policy, so this server won't run it: %s",
				in.ID(), p.Name, p.Version, strings.Join(risks, " "))
		}
		return state.Service{Instance: in, Package: p, Stop: ws.Stop}, nil
	}
	var errs []error
	for _, ws := range w.Services {
		s, err := dec(ws)
		if err != nil {
			errs = append(errs, err)
			continue
		}
		a.Services = append(a.Services, s)
	}
	for _, wp := range w.Proxied {
		s, err := dec(wp.WireService)
		if err != nil {
			errs = append(errs, err)
			continue
		}
		a.Proxied = append(a.Proxied, state.Proxied{Service: s, Addr: wp.Addr})
	}
	return a, errors.Join(errs...)
}

// WireStatus is a node's apply status and what it offers.
type WireStatus struct {
	Running  bool      `json:"running"`
	LastRun  time.Time `json:"last_run"`
	LastErr  string    `json:"last_err,omitempty"`
	Finished bool      `json:"finished"`
	// ServiceErrs and ServerErr are LastErr by whose it is (ApplyStatus),
	// from 2026-12-23.
	ServiceErrs map[string]string `json:"service_errs,omitempty"`
	ServerErr   string            `json:"server_err,omitempty"`
	// Doing and Waiting are the changes it's applying, and the ones
	// waiting for that to finish (ApplyStatus).
	Doing   []Change `json:"doing,omitempty"`
	Waiting []Change `json:"waiting,omitempty"`
	// Version is the assignment the node has, and Applied the one its last
	// apply read as it began (ApplyStatus), from 2026-12-24.
	Version int64 `json:"version"`
	Applied int64 `json:"applied,omitempty"`
	// Which maintenance jobs and settings the node has.
	Backups  bool `json:"backups"`
	Restores bool `json:"restores"`
	Updates  bool `json:"updates"`
	Settings bool `json:"settings"`
	// Imports: data can be brought into its services (SPEC.md §8.4).
	Imports bool `json:"imports,omitempty"`
	// Kept: it has the kept-copies routes (keptwire.go), from 2026-10-23.
	Kept bool `json:"kept,omitempty"`
	// Syncs: it can compare a copy of a service's data with the original
	// (DataSyncer), from 2026-12-24.
	Syncs bool `json:"syncs,omitempty"`
	// Parks: it can keep a service stopped for a move or a restore
	// (Parker), from 2026-12-24.
	Parks bool `json:"parks,omitempty"`
	// Addrs are its home-network addresses, and Links when each of its
	// direct links last connected (Unix time, 0 never), by the other
	// server's public key (SPEC.md §10.10).
	Addrs []string         `json:"addrs,omitempty"`
	Links map[string]int64 `json:"links,omitempty"`
	// PublicIPv4: one of its own network interfaces has a public IPv4
	// address (labnet.HasPublicIPv4), so it's a cloud server and never
	// serves its private routes at home (SPEC.md §10.5).
	PublicIPv4 bool `json:"public_ipv4,omitempty"`
	// Arch is its processor (GOARCH), for placing services (Processor).
	Arch string `json:"arch,omitempty"`
	// Roostack is its Roostack release, so the controller can check that
	// every server runs the same one (a hand-over needs it).
	Roostack string `json:"roostack,omitempty"`
	// VPN is the lab's VPN's interface there, when devices connect to it
	// (SPEC.md §10.11): its key, and when each device last connected.
	VPN *agent.WireGuardStatus `json:"vpn,omitempty"`
	// Relay is its own tunnel to Roostack Cloud's relay, when it has one
	// (SPEC.md §10.5): its key, which the controller tells Cloud, and when
	// each edge last connected.
	Relay *agent.WireGuardStatus `json:"relay,omitempty"`
	// Vitals is its latest reading of how it's doing (SPEC.md §6.15.1).
	Vitals *Vitals `json:"vitals,omitempty"`
}

func (w WireStatus) apply() ApplyStatus {
	st := ApplyStatus{Running: w.Running, LastRun: w.LastRun, Finished: w.Finished, Doing: w.Doing, Waiting: w.Waiting, ServiceErrs: w.ServiceErrs, Applied: w.Applied}
	if w.LastErr != "" {
		st.LastErr = errors.New(w.LastErr)
	}
	if w.ServerErr != "" {
		st.ServerErr = errors.New(w.ServerErr)
	}
	return st
}

// Error kinds, so the other side can rebuild typed errors.
const (
	kindNotFound = "not_found"
	kindForm     = "form"
	kindAction   = "action"
)

// wireError rebuilds a typed error from a remote one.
func wireError(err error) error {
	var re *labnet.RemoteError
	if !errors.As(err, &re) {
		return err
	}
	switch re.Kind {
	case kindNotFound:
		return ErrNotFound
	case kindForm:
		return &usererr.Error{Msg: re.Msg}
	case kindAction:
		return &ActionError{Title: re.Title, Output: re.Output, Err: errors.New(re.Msg)}
	}
	return err
}
