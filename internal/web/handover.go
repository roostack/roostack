package web

import (
	"context"
	"net/http"
	"slices"
	"strings"
	"time"

	"roostack.cloud/roostack/internal/handover"
	"roostack.cloud/roostack/internal/usererr"
)

// Making another server the lab controller (SPEC.md §10.1,
// docs/CONTROLLER-HANDOVER-PLAN.md, mock-ups in docs/mockups/handover/):
// a getting-ready page with its checks, the Owner's confirmation, then a
// page that follows the hand-over while every other page waits.

// HandoverRunner runs hand-overs on the controller (cmd/roostack).
type HandoverRunner interface {
	// HandoverCheck is the getting-ready page's facts for making server
	// the lab controller, with the Owner's answers so far (zero values to
	// work them out).
	HandoverCheck(ctx context.Context, server string, a HandoverAnswers) (HandoverCheck, error)
	// StartHandover starts it in the background, with the checks passed.
	StartHandover(server string, start HandoverStart) error
	// HandoverProgress is how it's going (Running false when none is).
	HandoverProgress() HandoverProgress
}

// HandoverAnswers are what the Owner chose on the getting-ready page:
// where the new controller is (config.NetworkHome or NetworkInternet),
// and when that isn't where the lab is now, the questions it brings (on
// the internet, UI "tunnel" keeps Roostack's own pages to SSH tunnels; at
// home, WayIn is "router", "edge:<server ID>", or "relay"); where the
// others reach it (Endpoint), and where it reaches this server (Dial).
type HandoverAnswers struct {
	Network, UI, WayIn, Endpoint, Dial string
}

// answersOf reads them from a request.
func answersOf(r *http.Request) HandoverAnswers {
	return HandoverAnswers{Network: r.FormValue("network"), UI: r.FormValue("ui"), WayIn: r.FormValue("wayin"),
		Endpoint: strings.TrimSpace(r.FormValue("endpoint")), Dial: strings.TrimSpace(r.FormValue("dial"))}
}

// HandoverServer is a server the page offers (the lab's edge).
type HandoverServer struct {
	ID, Name string
}

// HandoverCheck is what the getting-ready page shows.
type HandoverCheck struct {
	// Answers are the Owner's, with the gaps worked out.
	Answers HandoverAnswers
	// Here is where the lab is now; Crossing is set when the new
	// controller is in the other kind of place.
	Here     string
	Crossing bool
	// Public: the lab has public services, so at home they need a way in.
	Public bool
	// Edges are the servers that can be the lab's edge (on the internet),
	// and CanRelay whether Roostack Cloud's relay can be.
	Edges    []HandoverServer
	CanRelay bool
	// To and ToName are the server taking over, From this one's name.
	To, ToName, From string
	Checks           []HandoverCheckItem
	// Router is the port forward to change, nil when nothing comes in
	// through the router.
	Router *HandoverRouter
	// Stays are what will stay on this server.
	Stays []HandoverStay
	// Endpoint is where the other servers will reach the new one
	// (host:port), "" when Roostack doesn't know: the page asks.
	Endpoint string
	// Command is the same on the command line, for Technical details.
	Command string
	// Epoch is the lab's now; the hand-over makes NextEpoch.
	Epoch, NextEpoch int
}

// HandoverCheckItem is one check: what was found, and whether it passed.
type HandoverCheckItem struct {
	OK   bool
	Text string
}

// HandoverRouter is the router change a hand-over needs: the public names
// that come in through it, and the address to forward to now.
type HandoverRouter struct {
	Hosts    []string
	From, To string
}

// HandoverStay is something that will stay on this server, and why.
type HandoverStay struct {
	What, Text string
}

// Ready reports whether every check passed and Roostack knows where the
// others will reach the new controller.
func (c HandoverCheck) Ready() bool {
	return c.Endpoint != "" && (!c.Crossing || c.Answers.Network != "home" || c.Answers.Dial != "") &&
		!slices.ContainsFunc(c.Checks, func(i HandoverCheckItem) bool { return !i.OK })
}

// ChecksPass reports whether every check passed (the addresses the page
// asks for are the form's to require).
func (c HandoverCheck) ChecksPass() bool {
	return !slices.ContainsFunc(c.Checks, func(i HandoverCheckItem) bool { return !i.OK })
}

// HandoverStart is the Owner's go-ahead, with their answers.
type HandoverStart struct {
	HandoverAnswers
	RouterOK bool
	By       string
}

// HandoverProgress is a hand-over as it goes: its steps so far, and how it
// ended (Err, Switched: the switch happened, so Roostack restarts here).
type HandoverProgress struct {
	Running, Switched bool
	To                string
	Steps             []string
	Err               string
	Started, Finished time.Time
}

// handoverRoutes adds the pages (the Owner's).
func (s *Server) handoverRoutes(mux *http.ServeMux) {
	mux.Handle("GET /servers/{server}/controller", s.requireOwner(s.handoverPage))
	mux.Handle("POST /servers/{server}/controller", s.requireOwner(s.handoverSubmit))
	mux.Handle("GET /handover", s.requireOwner(s.handoverMovingPage))
}

func (s *Server) handoverPage(w http.ResponseWriter, r *http.Request) {
	s.renderHandover(w, r, http.StatusOK, "")
}

func (s *Server) renderHandover(w http.ResponseWriter, r *http.Request, status int, problem string) {
	if s.Handover == nil {
		http.NotFound(w, r)
		return
	}
	c, err := s.Handover.HandoverCheck(r.Context(), r.PathValue("server"), answersOf(r))
	if msg, ok := usererr.Message(err); ok {
		http.Error(w, msg, http.StatusBadRequest)
		return
	}
	if err != nil {
		s.serverError(w, err)
		return
	}
	data := s.pageData(r)
	data["Check"] = c
	data["Error"] = problem
	data["StepUp"] = stepUpView{Ask: true, Code: currentUser(r) != nil && currentUser(r).TOTPSecret != ""}
	if status != http.StatusOK {
		w.WriteHeader(status)
	}
	s.render(w, "handover", withArea(data, "servers"))
}

func (s *Server) handoverSubmit(w http.ResponseWriter, r *http.Request) {
	if s.Handover == nil {
		http.NotFound(w, r)
		return
	}
	again := func(status int, msg string) { s.renderHandover(w, r, status, msg) }
	c, err := s.Handover.HandoverCheck(r.Context(), r.PathValue("server"), answersOf(r))
	if err != nil {
		again(http.StatusBadRequest, err.Error())
		return
	}
	if !c.Ready() {
		again(http.StatusBadRequest, "Roostack can't make "+c.ToName+" the lab controller yet: see the checks.")
		return
	}
	if c.Router != nil && r.FormValue("router") == "" {
		again(http.StatusBadRequest, "Tick that you'll change your router's port forward first.")
		return
	}
	if why, ok := s.replacePaused(r.Context()); ok {
		again(http.StatusConflict, why)
		return
	}
	if !s.stepUp(w, r, "making "+c.ToName+" the lab controller", again) {
		return
	}
	u := currentUser(r)
	s.Store.Audit(r.Context(), u, "lab controller", "handed to "+c.ToName)
	if err := s.Handover.StartHandover(c.To, HandoverStart{HandoverAnswers: c.Answers, RouterOK: c.Router != nil, By: u.Username}); err != nil {
		again(http.StatusConflict, err.Error())
		return
	}
	redirect(w, r, "/handover")
}

// handoverMovingPage follows a hand-over: steps so far, polled.
func (s *Server) handoverMovingPage(w http.ResponseWriter, r *http.Request) {
	if s.Handover == nil {
		http.NotFound(w, r)
		return
	}
	p := s.Handover.HandoverProgress()
	if !p.Running && p.Started.IsZero() {
		redirect(w, r, "/servers")
		return
	}
	s.renderMoving(w, r, p)
}

// movingStep is a step on the moving page: the last one is running while
// the hand-over is.
type movingStep struct {
	Text string
	Now  bool
}

func (s *Server) renderMoving(w http.ResponseWriter, r *http.Request, p HandoverProgress) {
	var steps []movingStep
	for i, t := range p.Steps {
		steps = append(steps, movingStep{Text: t, Now: p.Running && i == len(p.Steps)-1})
	}
	data := map[string]any{"Progress": p, "Steps": steps}
	if r.Header.Get("HX-Request") != "" {
		// Ended without the switch: Servers says why. With it, the page
		// carries on polling until it's served by the new controller.
		if !p.Running && !p.Switched {
			w.Header().Set("HX-Redirect", "/servers")
		}
		s.renderPart(w, "handover-moving", "handover-steps", data)
		return
	}
	s.render(w, "handover-moving", data)
}

// handoverFrozen serves the moving page while a hand-over runs, in place
// of every other page: nothing may change on this server meanwhile, since
// its state is being copied to the next controller.
func (s *Server) handoverFrozen(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if s.Handover == nil || strings.HasPrefix(r.URL.Path, "/static/") || strings.HasPrefix(r.URL.Path, "/help/") {
			next.ServeHTTP(w, r)
			return
		}
		p := s.Handover.HandoverProgress()
		if !p.Running && !p.Switched {
			next.ServeHTTP(w, r)
			return
		}
		if r.Method != http.MethodGet {
			w.WriteHeader(http.StatusServiceUnavailable)
		}
		s.renderMoving(w, r, p)
	})
}

// handoverNote is Servers' notice after a hand-over: what happened, while
// it shows (handover.NoteFor).
func (s *Server) handoverNote(ctx context.Context) *handover.Note {
	if s.Store == nil {
		return nil
	}
	if n, ok := handover.LoadNote(ctx, s.Store); ok {
		return &n
	}
	return nil
}
