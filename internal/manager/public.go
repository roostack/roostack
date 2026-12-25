package manager

import (
	"context"
	"errors"
	"maps"
	"slices"

	"roostack.cloud/roostack/internal/config"
	"roostack.cloud/roostack/internal/generate"
	"roostack.cloud/roostack/internal/instance"
	"roostack.cloud/roostack/internal/pkgspec"
	"roostack.cloud/roostack/internal/state"
	"roostack.cloud/roostack/internal/usererr"
)

// Making services public (SPEC.md §6.11). The Owner makes one of a
// service's addresses public; packages mark what isn't safe, which the
// Owner can still open after a warning.

// RouteAccess is who can reach one of a service's addresses.
type RouteAccess struct {
	Route string // the package's route name
	Host  string // e.g. photos.lab.example.com
	// Public: it's chosen public. AfterSetup: it will be once the
	// service's install hooks have succeeded, and is private until then
	// (SPEC.md §8.1, "Public addresses wait for setup").
	Public, AfterSetup bool
	// Unsafe is the package's reason the whole address shouldn't be
	// public, if it gave one.
	Unsafe string
	// PrivatePaths stay home-only when it's public, unless opened.
	PrivatePaths []PathAccess
	// WAF: CrowdSec's AppSec checks requests to the service's public
	// addresses (SPEC.md §6.10 item 4), unless the Owner turned it off.
	// The same for each of a service's addresses.
	WAF bool
}

// PathAccess is a path the package keeps home-only on a public address.
type PathAccess struct {
	Path   string
	Reason string
	// Open: the Owner made it public anyway.
	Open bool
}

// Access lists who can reach each of a service's addresses.
func (m *Manager) Access(name string) ([]RouteAccess, error) {
	p, in, err := m.installedService(name)
	if err != nil {
		return nil, err
	}
	_, routes := generate.Values(m.Lab, p, in)
	var out []RouteAccess
	for _, rn := range slices.Sorted(maps.Keys(p.Routes)) {
		r, rc := p.Routes[rn], routes[rn]
		ra := RouteAccess{Route: rn, Host: rc.Host, Public: rc.Exposure == pkgspec.ExposurePublic || rc.AfterSetup,
			AfterSetup: rc.AfterSetup, Unsafe: r.Public.Unsafe, WAF: !in.NoWAF}
		for _, pp := range r.Public.PrivatePaths {
			ra.PrivatePaths = append(ra.PrivatePaths, PathAccess{Path: pp.Path, Reason: pp.Reason,
				Open: slices.Contains(in.Routes[rn].PublicPaths, pp.Path)})
		}
		out = append(out, ra)
	}
	return out, nil
}

// PublicRequest makes one of a service's addresses public or private.
type PublicRequest struct {
	Route  string
	Public bool
	// AcceptUnsafe confirms the Owner read why the package says the
	// address isn't safe to make public.
	AcceptUnsafe bool
	// AcceptSeenAsHome confirms the Owner checked what an existing service
	// lets devices at home do, since it takes every visitor for one
	// (seenAsHome).
	AcceptSeenAsHome bool
	// OpenPaths are private paths to make public too (each after its
	// warning); the rest stay home-only.
	OpenPaths []string
}

// SetPublic changes who can reach an address, then applies the change:
// making something public starts CrowdSec, and its record is set once
// CrowdSec is up (internal/dnsrecords).
func (m *Manager) SetPublic(ctx context.Context, name string, req PublicRequest) error {
	if err := m.paused(ctx); err != nil {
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
	p, in := services[i].Package, services[i].Instance
	r := p.Routes[req.Route]
	if r == nil {
		return ErrNotFound
	}
	if req.Public && r.Public.Unsafe != "" && !req.AcceptUnsafe {
		return usererr.New("Tick the box to confirm you understand why this address isn't safe to make public.")
	}
	if req.Public && in.Existing != nil && !generate.SSOOn(m.Lab, p, in) && !req.AcceptSeenAsHome {
		return seenAsHome(in.Title)
	}
	if req.Public && in.Machine != nil && !in.Machine.TrustsProxy {
		return machineNotTrusting()
	}
	if in.Routes == nil {
		in.Routes = map[string]instance.RouteOverride{}
	}
	o := in.Routes[req.Route]
	o.Exposure, o.PublicPaths = pkgspec.ExposurePrivate, nil
	if req.Public {
		o.Exposure = pkgspec.ExposurePublic
		for _, pp := range r.Public.PrivatePaths {
			if slices.Contains(req.OpenPaths, pp.Path) {
				o.PublicPaths = append(o.PublicPaths, pp.Path)
			}
		}
	}
	in.Routes[req.Route] = o
	if err := in.Validate(p); err != nil {
		return usererr.New("%s", err)
	}
	if err := in.Save(state.InstanceFile(m.Lab, name)); err != nil {
		return err
	}
	m.startApplyLocked("Changing who can reach " + name)
	return nil
}

// SetWAF turns CrowdSec's AppSec on or off for a service's public
// addresses (SPEC.md §6.10 item 4), then applies the change (Caddy
// reloads).
func (m *Manager) SetWAF(ctx context.Context, name string, on bool) error {
	if err := m.paused(ctx); err != nil {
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
	in := services[i].Instance
	if in.NoWAF == !on {
		return nil
	}
	in.NoWAF = !on
	if err := in.Save(state.InstanceFile(m.Lab, name)); err != nil {
		return err
	}
	m.startApplyLocked("Changing whether known exploits are blocked for " + name)
	return nil
}

// SetMemoryLimit records the Owner's choice of how much memory a service
// may use before the kernel slows it down (instance.MemoryLimit: a size,
// instance.MemoryNoLimit, or "" for Roostack to choose), then applies it:
// only its slice changes, so nothing restarts (SPEC.md §6.1, "Memory").
func (m *Manager) SetMemoryLimit(ctx context.Context, name, limit string) error {
	if err := m.paused(ctx); err != nil {
		return err
	}
	if limit != "" && limit != instance.MemoryNoLimit {
		b, err := pkgspec.ParseMemory(limit)
		if err != nil || b < MinMemoryLimit {
			return usererr.New("Enter a size of at least 100 MB, such as 800 MB or 1.5 GB.")
		}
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
	in := services[i].Instance
	if in.MemoryLimit == limit {
		return nil
	}
	in.MemoryLimit = limit
	if err := in.Save(state.InstanceFile(m.Lab, name)); err != nil {
		return err
	}
	m.startApplyLocked("Changing how much memory " + name + " may use")
	return nil
}

// MinMemoryLimit is the least memory limit the Owner may choose: below it,
// almost any app would only crawl.
const MinMemoryLimit = 100_000_000

// PublicHosts lists the lab's public addresses, for their DNS records.
func (m *Manager) PublicHosts() []string {
	services, err := state.LoadServices(m.Lab)
	if err != nil && len(services) == 0 {
		m.Log.Error("listing public addresses", "err", err)
		return nil
	}
	hosts := append(publicHostsOf(m.withStatusPage(), services, false), m.portHostsOf(services)...)
	slices.Sort(hosts)
	return slices.Compact(hosts)
}

// portHostsOf are the names of services whose ports take connections
// from anywhere (generate.PortHost), for their DNS records: the way in
// carries them, except Roostack Cloud's relay, which doesn't carry ports
// yet (Cloud's DESIGN).
func (m *Manager) portHostsOf(services []state.Service) []string {
	m.mu.Lock()
	lab := m.labNow()
	m.mu.Unlock()
	if lab.Public.Relay {
		return nil
	}
	var hosts []string
	for _, s := range services {
		if s.Stop != nil || s.Instance.Off != nil || !generate.PublicPorts(lab, s.Package, s.Instance) {
			continue
		}
		if h := generate.PortHost(lab, s.Package, s.Instance); h != "" && !slices.Contains(hosts, h) {
			hosts = append(hosts, h)
		}
	}
	return hosts
}

// SignalSharing says whether the Owner has been asked about CrowdSec
// sharing attack reports, and the answer (SPEC.md §6.10).
func (m *Manager) SignalSharing() (asked, share bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	p := m.labNow().Public
	return p.SharingAsked, !p.NoSharing
}

// SetSignalSharing saves the Owner's answer and applies it (CrowdSec
// restarts with or without its online API while anything is public).
func (m *Manager) SetSignalSharing(share bool) error {
	if m.UpdateLab == nil {
		return errors.New("manager: UpdateLab is not set")
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if err := m.saveLab(func(l *config.Lab) { l.Public.SharingAsked, l.Public.NoSharing = true, !share }); err != nil {
		return err
	}
	m.startApplyLocked("Changing whether CrowdSec shares attack reports")
	return nil
}
