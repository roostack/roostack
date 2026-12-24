package web

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"slices"

	"roostack.cloud/roostack/internal/instance"
	"roostack.cloud/roostack/internal/manager"
	"roostack.cloud/roostack/internal/monitor"
	"roostack.cloud/roostack/internal/node"
	"roostack.cloud/roostack/internal/pkgspec"
	"roostack.cloud/roostack/internal/registry"
	"roostack.cloud/roostack/internal/usererr"
)

// Existing services (SPEC.md §8.6): the form that gives something already
// running on the home network a web address, and what's different about
// its page. Owners only: it says what on the home network can be reached.

// ExistingServices is what the pages need of the manager for them.
type ExistingServices interface {
	ExistingServers(ctx context.Context) ([]manager.ExistingServer, error)
	CheckExisting(ctx context.Context, host, address string) (node.ExistingCheck, error)
	AddExisting(ctx context.Context, req manager.ExistingRequest) (string, error)
	ChangeExisting(ctx context.Context, name string, req manager.ExistingRequest) error
	ExistingService(name string) *manager.ExistingInfo
}

// Statuses of an existing service that isn't turned off: whether it
// answers, as monitoring last found (its server only knows that its own
// forwarder is there).
const (
	StatusAnswering    = "answering"
	StatusNotAnswering = "not-answering"
	StatusNotChecked   = "not-checked"
)

// withExisting says how each existing service is from monitoring.
func (s *Server) withExisting(ctx context.Context, services []ServiceView) {
	on := false
	for i := range services {
		sv := &services[i]
		if !sv.Existing || sv.Status != "running" {
			continue
		}
		on = on || s.Monitor != nil && s.Monitor.On(ctx)
		sv.Status = StatusNotChecked
		if !on {
			continue
		}
		switch st, _ := s.Monitor.ServiceStatus(sv.Name); st.State {
		case monitor.StateUp:
			sv.Status = StatusAnswering
		case monitor.StateDown:
			sv.Status = StatusNotAnswering
		}
	}
}

// existingForm is the form's values.
type existingForm struct {
	Title, Address, Subdomain, Host string
	SSO, Public, AcceptSeenAsHome   bool
	// HomeAssistant is the form for one of those: it says what it needs.
	HomeAssistant bool
}

// homeAssistant is Home Assistant's name in the catalog, and what the
// form's "for" says for it.
const homeAssistant = "home-assistant"

// withHomeAssistant offers Home Assistant beside the packages, though
// Roostack doesn't run it (docs/HOME-ASSISTANT-PLAN.md), unless there's a
// package with its name. It says whether it did.
func withHomeAssistant(items []manager.CatalogItem, listing map[string]registry.Listed) ([]manager.CatalogItem, bool) {
	if _, ok := listing[homeAssistant]; ok || slices.ContainsFunc(items, func(it manager.CatalogItem) bool { return it.Name == homeAssistant }) {
		return items, false
	}
	return append(slices.Clone(items), manager.CatalogItem{Name: homeAssistant, Title: "Home Assistant",
		Description: "Control lights, heating, sensors, and more, without each maker's cloud",
		Categories:  []string{"home"}, Keywords: []string{"zigbee", "z-wave", "matter", "thread", "homekit", "automation", "hass"}}), true
}

// homeAssistantPage says how to have Home Assistant in the lab.
func (s *Server) homeAssistantPage(w http.ResponseWriter, r *http.Request) {
	s.render(w, homeAssistant, s.pageData(r))
}

func (s *Server) existingAddPage(w http.ResponseWriter, r *http.Request) {
	f := existingForm{Host: r.URL.Query().Get("host")}
	if r.URL.Query().Get("for") == homeAssistant {
		f.HomeAssistant, f.Title, f.Subdomain = true, "Home Assistant", "home"
	}
	s.renderExisting(w, r, f, http.StatusOK, "")
}

func (s *Server) existingChangePage(w http.ResponseWriter, r *http.Request) {
	info := s.Manager.ExistingService(r.PathValue("name"))
	if info == nil {
		http.NotFound(w, r)
		return
	}
	s.renderExisting(w, r, existingForm{Title: info.Title, Address: info.At.URL(), Subdomain: info.Subdomain, Host: info.Host}, http.StatusOK, "")
}

// renderExisting shows the form, for a new one or (with a name in the
// path) one that's there.
func (s *Server) renderExisting(w http.ResponseWriter, r *http.Request, f existingForm, status int, errMsg string) {
	servers, err := s.Manager.ExistingServers(r.Context())
	if err != nil {
		s.serverError(w, err)
		return
	}
	data := s.pageData(r)
	data["Form"], data["Servers"], data["Error"], data["Domain"] = f, servers, errMsg, s.Domain
	if name := r.PathValue("name"); name != "" {
		info := s.Manager.ExistingService(name)
		if info == nil {
			http.NotFound(w, r)
			return
		}
		data["Name"], data["Now"] = name, info
	}
	data["SSOOffered"] = s.Manager.SSOAtInstall(pkgspec.Existing(), f.Host)
	asked, share := s.Manager.SignalSharing()
	data["SharingAsked"], data["Share"] = asked, share
	w.WriteHeader(status)
	s.render(w, "existing", data)
}

// existingFormOf reads the form.
func existingFormOf(r *http.Request) existingForm {
	return existingForm{Title: r.FormValue("title"), Address: r.FormValue("address"), Subdomain: r.FormValue("subdomain"), Host: r.FormValue("host"),
		SSO: r.FormValue("sso") == "on", Public: r.FormValue("public") == "on", AcceptSeenAsHome: r.FormValue("accept_seen_as_home") == "on",
		HomeAssistant: r.FormValue("for") == homeAssistant}
}

func (f existingForm) request() manager.ExistingRequest {
	return manager.ExistingRequest{Title: f.Title, Address: f.Address, Subdomain: f.Subdomain, Host: f.Host, SSO: f.SSO, Public: f.Public, AcceptSeenAsHome: f.AcceptSeenAsHome}
}

func (s *Server) existingAddSubmit(w http.ResponseWriter, r *http.Request) {
	f := existingFormOf(r)
	// CrowdSec's sharing question comes with the lab's first public
	// address (SPEC.md §6.11), as when installing.
	if f.Public {
		if asked, _ := s.Manager.SignalSharing(); !asked {
			share := r.FormValue("share")
			if share != "yes" && share != "no" {
				s.renderExisting(w, r, f, http.StatusBadRequest, "Choose whether CrowdSec shares attack reports.")
				return
			}
			if err := s.Manager.SetSignalSharing(share == "yes"); err != nil {
				s.serverError(w, err)
				return
			}
			s.Store.Audit(r.Context(), currentUser(r), "public access", "CrowdSec sharing: "+share)
		}
	}
	name, err := s.Manager.AddExisting(r.Context(), f.request())
	if msg, ok := usererr.Message(err); ok {
		s.renderExisting(w, r, f, http.StatusBadRequest, msg)
		return
	}
	if err != nil {
		s.serverError(w, err)
		return
	}
	s.Store.Audit(r.Context(), currentUser(r), "install", name+": an existing service at "+f.Address)
	redirect(w, r, "/services/"+url.PathEscape(name))
}

func (s *Server) existingChangeSubmit(w http.ResponseWriter, r *http.Request) {
	name, f := r.PathValue("name"), existingFormOf(r)
	err := s.Manager.ChangeExisting(r.Context(), name, f.request())
	if errors.Is(err, manager.ErrNotFound) {
		http.NotFound(w, r)
		return
	}
	if msg, ok := usererr.Message(err); ok {
		s.renderExisting(w, r, f, http.StatusBadRequest, msg)
		return
	}
	if err != nil {
		s.serverError(w, err)
		return
	}
	s.Store.Audit(r.Context(), currentUser(r), "services", name+": changed to "+f.Address)
	redirect(w, r, "/services/"+url.PathEscape(name))
}

// existingCheckView is what Check found, for its notice.
type existingCheckView struct {
	Server string
	At     *instance.Existing
	node.ExistingCheck
	// Refused is why it can't be used.
	Refused string
	// WantHomeAssistant: it should be Home Assistant.
	WantHomeAssistant bool
}

// existingCheckSubmit is the form's Check: the server chosen connects, and
// a notice says what answered.
func (s *Server) existingCheckSubmit(w http.ResponseWriter, r *http.Request) {
	v := existingCheckView{WantHomeAssistant: r.FormValue("for") == homeAssistant}
	host := r.FormValue("host")
	if servers, err := s.Manager.ExistingServers(r.Context()); err == nil {
		for _, sv := range servers {
			if sv.ID == host || host == "" && sv.This {
				v.Server = sv.Name
			}
		}
	}
	check, err := s.Manager.CheckExisting(r.Context(), host, r.FormValue("address"))
	if msg, ok := usererr.Message(err); ok {
		v.Refused = msg
	} else if err != nil {
		s.Log.Warn("checking an existing service", "err", err)
		v.Refused = "Roostack couldn't check it just now. Try again in a moment."
	} else {
		v.ExistingCheck = check
		v.At, _ = instance.ParseExisting(r.FormValue("address"))
	}
	w.Header().Set("Cache-Control", "no-store")
	s.renderPart(w, "existing", "existing-check", v)
}
