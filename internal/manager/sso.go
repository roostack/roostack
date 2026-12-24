package manager

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"errors"
	"slices"
	"time"

	"roostack.cloud/roostack/internal/generate"
	"roostack.cloud/roostack/internal/pkgspec"
	"roostack.cloud/roostack/internal/sso"
	"roostack.cloud/roostack/internal/state"
	"roostack.cloud/roostack/internal/usererr"
)

// Single sign-on (SPEC.md §5.2): turning it on for a service, and the
// services the sign-in page knows.

// SSOAvailable says whether a service can have single sign-on, and if not,
// why, in a sentence for its page ("" if it can).
func (m *Manager) SSOAvailable(name string) (bool, string) {
	p, _, err := m.installedService(name)
	if err != nil {
		return false, ""
	}
	switch {
	case p.SSO == nil:
		return false, ""
	case !m.Lab.HasAddress():
		return false, "Single sign-on needs your lab's address first: the sign-in page is at my.<your address>."
	}
	return true, ""
}

// ssoAtInstall says whether a service of p installed on host could have
// single sign-on on from the start: SSOAvailable's rules, before there's
// a service to ask about.
func (m *Manager) ssoAtInstall(p *pkgspec.Package, host string) bool {
	return p.SSO != nil && m.Lab.HasAddress()
}

// ssoRequiredProblem says why a package requiring single sign-on can't run
// on host, in a sentence for the form or the move page ("" if it can, or
// if its package doesn't require it): nobody could sign in to it there.
func (m *Manager) ssoRequiredProblem(p *pkgspec.Package, host string) string {
	if !p.RequiresSSO() || m.ssoAtInstall(p, host) {
		return ""
	}
	return p.Title + " has no sign-in of its own, so it needs your lab's sign-in page, and that needs your lab's address first."
}

// SSOAtInstall says whether installing p on host (empty: this server) may
// turn single sign-on on from the start, for the install form's tick.
func (m *Manager) SSOAtInstall(p *pkgspec.Package, host string) bool {
	return m.ssoAtInstall(p, host)
}

// SetSSO turns single sign-on on or off for a service, then applies the
// change: the app's settings and secret, or its wall, and the sign-in
// page (SPEC.md §5.2).
func (m *Manager) SetSSO(ctx context.Context, name string, on, acceptSeenAsHome bool) error {
	if err := m.paused(ctx); err != nil {
		return err
	}
	if !on {
		if p, _, err := m.installedService(name); err == nil && p.RequiresSSO() {
			return usererr.New("%s has no sign-in of its own, so single sign-on stays on: nobody could sign in without it.", p.Title)
		}
	}
	if on {
		if ok, why := m.SSOAvailable(name); !ok {
			if why == "" {
				return usererr.New("This service can't use single sign-on: its package doesn't say how.")
			}
			return usererr.New("%s", why)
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
	if in.SSO == on {
		return nil
	}
	if !on && !acceptSeenAsHome && in.Existing != nil {
		if info := m.ExistingService(name); info != nil && info.Public {
			return seenAsHome(info.Title)
		}
	}
	in.SSO = on
	if err := in.Save(state.InstanceFile(m.Lab, name)); err != nil {
		return err
	}
	m.ssoMu.Lock()
	m.ssoClients = nil // read again
	m.ssoMu.Unlock()
	if on {
		m.startApplyLocked("Turning on single sign-on for " + name)
	} else {
		m.startApplyLocked("Turning off single sign-on for " + name)
	}
	return nil
}

// SSOOff is the title of an installed service on this server whose
// package takes single sign-on and which has it off, "" for anything else.
func (m *Manager) SSOOff(name string) string {
	p, in, err := m.installedService(name)
	if err != nil || p.SSO == nil || generate.SSOOn(m.Lab, p, in) {
		return ""
	}
	return titleOf(p, in.Title)
}

// ssoCache is how long the services the sign-in page knows are kept: it
// asks on every request to a walled service.
const ssoCache = 5 * time.Second

// SSOClients are the services with single sign-on on, for the sign-in
// page: an OIDC app's exact redirect addresses, or a walled service's
// address.
func (m *Manager) SSOClients() []sso.Client {
	m.ssoMu.Lock()
	defer m.ssoMu.Unlock()
	if m.ssoClients != nil && time.Since(m.ssoAt) < ssoCache {
		return m.ssoClients
	}
	services, err := state.LoadServices(m.Lab)
	if err != nil && len(services) == 0 {
		m.Log.Error("listing services for single sign-on", "err", err)
		return nil
	}
	clients := []sso.Client{}
	for _, s := range services {
		p, in := s.Package, s.Instance
		if !generate.SSOOn(m.Lab, p, in) || in.Waiting {
			continue
		}
		route := p.SSORoute()
		r := p.Routes[route]
		if r == nil {
			continue
		}
		sub := r.Subdomain
		if o, ok := in.Routes[route]; ok && o.Subdomain != "" {
			sub = o.Subdomain
		}
		exposure := r.Exposure
		if o, ok := in.Routes[route]; ok && o.Exposure != "" {
			exposure = o.Exposure
		}
		host := sub + "." + m.Lab.Domain
		// Not public while it waits for its setup (SPEC.md §8.1).
		c := sso.Client{ID: in.ID(), Title: titleOf(p, in.Title), Public: exposure == pkgspec.ExposurePublic && !in.SettingUp}
		if p.SSO.OIDC != nil {
			uris, err := generate.SSORedirects(m.Lab, p, in)
			if err != nil {
				m.Log.Error("single sign-on's redirect addresses", "service", in.ID(), "err", err)
				continue
			}
			c.RedirectURIs = uris
			if c.StartURL, err = generate.SSOStart(m.Lab, p, in); err != nil {
				m.Log.Error("single sign-on's start address", "service", in.ID(), "err", err)
			}
			if g := p.SSO.OIDC.Groups; g != nil {
				c.UserGroup, c.AdminGroup = g.Users, g.Admins
			}
		} else {
			c.Host = host
		}
		clients = append(clients, c)
	}
	// The servers' live views (glances.go).
	clients = append(clients, m.glancesClients()...)
	m.ssoClients, m.ssoAt = clients, time.Now()
	return clients
}

func titleOf(p *pkgspec.Package, title string) string {
	if title != "" {
		return title
	}
	return p.Title
}

// SecretKeeper reads and makes the controller's own Podman secrets.
type SecretKeeper interface {
	Read(ctx context.Context, name string) ([]byte, error)
	Replace(ctx context.Context, name string, value []byte) error
}

// mailPassword is a service's password for the controller's mail server,
// when it runs on another server (SPEC.md §6.13): made the first time and
// kept here as a Podman secret of the same name, which the mail server
// checks the service's login against, as for its own services.
func (m *Manager) mailPassword(ctx context.Context, service string) ([]byte, error) {
	return m.keptSecret(ctx, generate.MailSecretName(service))
}

// clientSecret is an OIDC app's client secret for its server, when it
// runs on another one (SPEC.md §5.2): the controller makes it the first
// time and keeps it as a Podman secret of the same name, which the
// sign-in page checks the app's requests against, as for its own apps.
func (m *Manager) clientSecret(ctx context.Context, service string) ([]byte, error) {
	return m.keptSecret(ctx, generate.SSOSecretName(service))
}

// keptSecret is a random secret the controller keeps as a Podman secret
// of that name, made the first time it's asked for.
func (m *Manager) keptSecret(ctx context.Context, name string) ([]byte, error) {
	if m.ClientSecrets == nil {
		return nil, errors.New("no secrets on the controller")
	}
	if v, err := m.ClientSecrets.Read(ctx, name); err == nil && len(v) > 0 {
		return v, nil
	}
	buf := make([]byte, 32)
	rand.Read(buf) // never fails (Go 1.24)
	v := []byte(base64.RawURLEncoding.EncodeToString(buf))
	if err := m.ClientSecrets.Replace(ctx, name, v); err != nil {
		return nil, err
	}
	return v, nil
}
