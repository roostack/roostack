package web

import (
	"context"
	"fmt"
	"net"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"roostack.cloud/roostack/internal/agent"
	"roostack.cloud/roostack/internal/auth"
	"roostack.cloud/roostack/internal/labnet"
	"roostack.cloud/roostack/internal/manager"
	"roostack.cloud/roostack/internal/replace"
	"roostack.cloud/roostack/internal/usererr"
	"roostack.cloud/roostack/internal/words"
)

// Replacing one of the lab's servers with another (SPEC.md §10.1,
// internal/replace, mock-ups in docs/mockups/replace): add the new server
// (or choose one already in the lab that runs nothing), check and confirm
// the plan, follow it, then take the old server out.

// ReplaceRunner runs replacements on the controller (cmd/roostack).
type ReplaceRunner interface {
	// Replacement is the plan, if there's one.
	Replacement(ctx context.Context) (replace.Plan, bool)
	// StartJoin records a join code made to replace old: the first server
	// to join afterwards is the new one.
	StartJoin(ctx context.Context, old string) error
	// Joined is the server that joined since, if one has.
	Joined(ctx context.Context) (string, bool)
	// Candidates are the lab's servers that could replace old: those that
	// run no services.
	Candidates(ctx context.Context, old string) []HandoverServer
	// ReplaceCheck is the plan's page, with the Owner's answers to the
	// hand-over's questions when the old server runs the lab.
	ReplaceCheck(ctx context.Context, old, new string, a HandoverAnswers) (ReplaceCheck, error)
	// StartReplace confirms the plan and starts it.
	StartReplace(ctx context.Context, old, new string, s ReplaceStart) error
	// ReplaceAgain carries on after a failure; StopReplace gives up,
	// leaving what has moved where it is.
	ReplaceAgain(ctx context.Context) error
	StopReplace(ctx context.Context) error
	// ReplaceDone is the last page's facts, once everything has moved.
	ReplaceDone(ctx context.Context) ReplaceDone
	// UseDrive makes the old server's backup drive, now in the new one,
	// its main backup.
	UseDrive(ctx context.Context) error
	// TakeOut takes the old server out of the lab, and ends the plan.
	TakeOut(ctx context.Context) error
	// AddDriveLibrary adds old's library on a drive to new, once the
	// drive is plugged in there.
	AddDriveLibrary(ctx context.Context, old, new, name string) error
}

// ReplaceCheck is what the plan's page shows.
type ReplaceCheck struct {
	Old, OldName, New, NewName string
	Checks                     []HandoverCheckItem
	Services                   []manager.ReplaceService
	// Handover: the old server runs the lab, so the job moves too.
	Handover *HandoverCheck
	// Places are where the old server backs up; NewPlaces where the new
	// one will (titles), Drive the old server's backup drive, if any.
	Places    []manager.ReplacePlace
	NewPlaces []string
	Drive     *manager.ReplacePlace
	// Edge: the old server is the lab's edge, the way in for public
	// services, which has to go somewhere else.
	Edge *ReplaceEdge
	// Libraries are the old server's media libraries; LibraryBytes those
	// Roostack could copy. OldAddress is the old server's address at home
	// (for copying a library by hand), if known.
	Libraries    []manager.ReplaceLibrary
	LibraryBytes int64
	OldAddress   string
	// Stored are the backups kept in the old server's backup store:
	// other servers', which Roostack will copy unless the Owner leaves
	// them, and the old server's own, copied if the Owner chooses.
	Stored []manager.ReplaceStored
	// Free is the new server's free space (-1 if unknown), and Needed
	// what the plan will copy there before the old server's own backups.
	Free, Needed int64
	// Guests are other labs storing backups on the old server, which
	// Roostack will copy unless the Owner chooses not to. NewPublic is
	// the new server's public address, if it has one, for where they'll
	// reach it.
	Guests    []manager.ReplaceGuest
	NewPublic string
	// Todo is what the Owner will need to do, and Reminders the same for
	// the last page, once everything has moved.
	Todo      []HandoverStay
	Reminders []string
}

// ReplaceEdge is where the lab's way in for public services can go when
// the old server is the lab's edge (SPEC.md §10.5).
type ReplaceEdge struct {
	// New: the new server has a public address (Address), so the way in
	// will go to it; otherwise the Owner chooses one of Others, the lab's
	// other cloud servers, or port forwarding at home.
	New     bool
	Address string
	Others  []manager.EdgeServer
	// Router is the server the router will forward ports 80 and 443 to
	// for port forwarding at home (with its address at home, if known).
	Router string
	// Manual: Roostack doesn't manage the lab's public DNS records, so
	// the Owner will point them at the new way in.
	Manual bool
}

// Ready reports whether the plan can start.
func (c ReplaceCheck) Ready() bool {
	if slices.ContainsFunc(c.Checks, func(i HandoverCheckItem) bool { return !i.OK }) {
		return false
	}
	return c.Handover == nil || c.Handover.Ready()
}

// GuestNames are the other labs storing on the old server.
func (c ReplaceCheck) GuestNames() []string {
	var out []string
	for _, g := range c.Guests {
		out = append(out, g.Name)
	}
	return out
}

// GuestSize is what other labs store on the old server (0 if unknown).
func (c ReplaceCheck) GuestSize() int64 {
	var n int64
	for _, g := range c.Guests {
		n += max(g.Used, 0)
	}
	return n
}

// StoredSize is the size of the backups kept on the old server that
// Roostack will copy unless the Owner leaves them (0 if unknown).
func (c ReplaceCheck) StoredSize() int64 {
	var n int64
	for _, st := range c.Stored {
		if !st.Own && st.Problem == "" && st.Size > 0 {
			n += st.Size
		}
	}
	return n
}

// StoredOthers are the other servers backing up to the old server's disk.
func (c ReplaceCheck) StoredOthers() []string {
	var out []string
	for _, st := range c.Stored {
		if !st.Own {
			out = append(out, st.Name)
		}
	}
	return out
}

// OwnStored reports whether the old server backs up to its own disk.
func (c ReplaceCheck) OwnStored() bool {
	return slices.ContainsFunc(c.Stored, func(st manager.ReplaceStored) bool { return st.Own })
}

// ChecksPass reports whether every check passed (the hand-over's
// addresses are the form's to require).
func (c ReplaceCheck) ChecksPass() bool {
	return !slices.ContainsFunc(c.Checks, func(i HandoverCheckItem) bool { return !i.OK }) &&
		(c.Handover == nil || c.Handover.ChecksPass())
}

// ReplaceStart is the Owner's go-ahead: the hand-over's answers, the
// router's tick, the services to remove rather than move, whether
// they'll move the old server's backup drive, and where the way in for
// public services will go when the old server is the lab's edge (Edge:
// a server's ID, or "router" for port forwarding at home).
type ReplaceStart struct {
	HandoverAnswers
	RouterOK, DriveMove bool
	Remove              []string
	Edge                string
	// Copy are the libraries in folders on the old server's disk that
	// Roostack will copy (their names).
	Copy []string
	// Leave are the servers whose backups on the old server's disk
	// Roostack won't copy; OwnStore: it will copy the old server's own.
	Leave    []string
	OwnStore bool
	// LeaveGuests are the other labs whose backups Roostack won't copy,
	// and GuestEndpoint where the others will reach the new server.
	LeaveGuests   []int64
	GuestEndpoint string
	By            string
}

// ReplaceDone is what the last page says before the old server goes.
type ReplaceDone struct {
	// Backup is when the new server last backed up (zero: not since the
	// move started); HasMain whether it has a main backup at all.
	Backup  time.Time
	HasMain bool
	// DriveSeen: the old server's backup drive is in the new server now,
	// and can become its main backup; DriveUsed: it is already.
	DriveSeen, DriveUsed bool
	// Reminders are what the Owner should have done (the router).
	Reminders []string
	// Guests are the other labs whose backups moved, and whether each has
	// switched to the new server.
	Guests []manager.GuestSwitch
}

func (s *Server) replaceRoutes(mux *http.ServeMux) {
	mux.Handle("GET /servers/{server}/replace", s.requireOwner(s.replaceAddPage))
	mux.Handle("POST /servers/{server}/replace/join", s.requireOwner(s.replaceJoinSubmit))
	mux.Handle("GET /servers/{server}/replace/joined", s.requireOwner(s.replaceJoined))
	mux.Handle("GET /servers/{server}/replace/{new}", s.requireOwner(s.replacePlanPage))
	mux.Handle("POST /servers/{server}/replace/{new}", s.requireOwner(s.replacePlanSubmit))
	mux.Handle("POST /servers/{server}/replace/{new}/library/{name}", s.requireOwner(s.replaceLibrarySubmit))
	mux.Handle("GET /replace", s.requireOwner(s.replaceProgressPage))
	mux.Handle("POST /replace/again", s.requireOwner(s.replaceAgain))
	mux.Handle("POST /replace/stop", s.requireOwner(s.replaceStop))
	mux.Handle("POST /replace/drive", s.requireOwner(s.replaceDrive))
	mux.Handle("POST /replace/take-out", s.requireOwner(s.replaceTakeOut))
}

// replaceServer is the server a request names, if it's one of the lab's.
func (s *Server) replaceServer(r *http.Request, key string) (manager.Server, bool) {
	servers, err := s.Manager.Servers()
	if err != nil {
		return manager.Server{}, false
	}
	for _, sv := range servers {
		if sv.ID == r.PathValue(key) {
			return sv, true
		}
	}
	return manager.Server{}, false
}

// replaceAddPage is the first step: a join code for the new server, or a
// server already in the lab. A plan under way opens its own page.
func (s *Server) replaceAddPage(w http.ResponseWriter, r *http.Request) {
	s.renderReplaceAdd(w, r, http.StatusOK, nil)
}

func (s *Server) renderReplaceAdd(w http.ResponseWriter, r *http.Request, status int, extra map[string]any) {
	if s.Replace == nil || s.Network == nil {
		http.NotFound(w, r)
		return
	}
	old, ok := s.replaceServer(r, "server")
	if !ok {
		http.NotFound(w, r)
		return
	}
	if p, ok := s.Replace.Replacement(r.Context()); ok && p.Phase != replace.Joining {
		redirect(w, r, "/replace")
		return
	}
	data := s.pageData(r)
	data["Old"] = old
	data["Candidates"] = s.Replace.Candidates(r.Context(), old.ID)
	endpoint, _ := s.Store.Setting(r.Context(), endpointKey)
	choice := s.addressChoices(r, "Where the new computer will reach this server", agent.WireGuardPort, true, true, endpoint)
	if !s.onInternet() {
		choice.Dial = true
	}
	data["AddressChoice"] = choice
	for k, v := range extra {
		data[k] = v
	}
	if status != http.StatusOK {
		w.WriteHeader(status)
	}
	s.render(w, "replace-add", withArea(data, "servers"))
}

// replaceJoinSubmit makes the join code, as Add a server does.
func (s *Server) replaceJoinSubmit(w http.ResponseWriter, r *http.Request) {
	if s.Replace == nil || s.Network == nil {
		http.NotFound(w, r)
		return
	}
	old, ok := s.replaceServer(r, "server")
	if !ok {
		http.NotFound(w, r)
		return
	}
	var code labnet.JoinCode
	var err error
	if r.FormValue("address") == "dial" {
		var dial string
		if dial, err = dialAddress(strings.TrimSpace(r.FormValue("address_dial"))); err != nil {
			s.renderReplaceAdd(w, r, http.StatusBadRequest, map[string]any{"Error": err.Error()})
			return
		}
		code, err = s.Network.NewJoinCode(r.Context(), "", dial)
	} else {
		endpoint := addressFromForm(r)
		if host, port, err := net.SplitHostPort(endpoint); err != nil || host == "" || port == "" {
			s.renderReplaceAdd(w, r, http.StatusBadRequest, map[string]any{
				"Error": "Choose where the new computer will reach this server, or enter an address with its port, such as 192.168.1.20:51820."})
			return
		}
		if code, err = s.Network.NewJoinCode(r.Context(), endpoint, ""); err == nil {
			s.Store.SetSetting(r.Context(), endpointKey, endpoint)
			s.useAddress(r.Context(), endpoint)
		}
	}
	if err != nil {
		s.renderReplaceAdd(w, r, http.StatusBadRequest, map[string]any{"Error": "Roostack couldn't make a join code: " + err.Error()})
		return
	}
	if err := s.Replace.StartJoin(r.Context(), old.ID); err != nil {
		s.serverError(w, err)
		return
	}
	s.Store.Audit(r.Context(), currentUser(r), "servers", "join code made to replace "+old.Name)
	w.Header().Set("Cache-Control", "no-store") // the join code
	s.renderReplaceAdd(w, r, http.StatusOK, map[string]any{"JoinCode": code.String()})
}

// replaceJoined is polled while waiting: once the new server has joined,
// the page moves on to the plan.
func (s *Server) replaceJoined(w http.ResponseWriter, r *http.Request) {
	if s.Replace == nil {
		http.NotFound(w, r)
		return
	}
	if id, ok := s.Replace.Joined(r.Context()); ok {
		w.Header().Set("HX-Redirect", "/servers/"+r.PathValue("server")+"/replace/"+id)
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) replacePlanPage(w http.ResponseWriter, r *http.Request) {
	s.renderReplacePlan(w, r, http.StatusOK, "")
}

func (s *Server) renderReplacePlan(w http.ResponseWriter, r *http.Request, status int, problem string) {
	if s.Replace == nil {
		http.NotFound(w, r)
		return
	}
	if p, ok := s.Replace.Replacement(r.Context()); ok && p.Phase != replace.Joining {
		redirect(w, r, "/replace")
		return
	}
	c, err := s.Replace.ReplaceCheck(r.Context(), r.PathValue("server"), r.PathValue("new"), answersOf(r))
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
	data["Removing"] = r.Form["remove"]
	data["EdgeChoice"] = r.FormValue("edge")
	data["LibraryChoice"] = func(name string) string { return r.FormValue("lib-" + name) }
	data["StoreChoice"] = func(server string) string { return r.FormValue("store-" + server) }
	data["OwnStoreChoice"] = r.FormValue("own-store") != ""
	data["GuestChoice"] = func(id int64) string { return r.FormValue("guest-" + strconv.FormatInt(id, 10)) }
	data["GuestLoseOK"] = func(id int64) bool { return r.FormValue("guest-lose-"+strconv.FormatInt(id, 10)) != "" }
	data["GuestsTold"] = r.FormValue("guests-told") != ""
	if len(c.Guests) > 0 {
		saved, _ := s.Store.Setting(r.Context(), guestsEndpointKey)
		if r.FormValue("address") != "" {
			saved = addressFromForm(r)
		}
		choice := s.addressChoices(r, "Where other labs will reach "+c.NewName, agent.GuestsPort, false, false, saved)
		if c.NewPublic != "" {
			v := net.JoinHostPort(c.NewPublic, strconv.Itoa(agent.GuestsPort))
			if !choice.has(v) {
				choice.Options = append([]addressOption{{Value: v, Title: c.NewName + "'s public address",
					Hint: "Its address on the internet: open UDP port " + strconv.Itoa(agent.GuestsPort) + " at its provider."}}, choice.Options...)
			}
			if saved == "" || r.FormValue("address") == "" {
				choice.Selected, choice.Other = v, ""
			}
		}
		data["GuestAddress"] = choice
	}
	data["StepUp"] = stepUpView{Ask: true, Code: currentUser(r) != nil && currentUser(r).TOTPSecret != ""}
	if status != http.StatusOK {
		w.WriteHeader(status)
	}
	s.render(w, "replace-plan", withArea(data, "servers"))
}

func (s *Server) replacePlanSubmit(w http.ResponseWriter, r *http.Request) {
	if s.Replace == nil {
		http.NotFound(w, r)
		return
	}
	again := func(status int, msg string) { s.renderReplacePlan(w, r, status, msg) }
	c, err := s.Replace.ReplaceCheck(r.Context(), r.PathValue("server"), r.PathValue("new"), answersOf(r))
	if err != nil {
		again(http.StatusBadRequest, err.Error())
		return
	}
	remove := r.Form["remove"]
	for _, sv := range c.Services {
		if sv.Problem != "" && !slices.Contains(remove, sv.Name) {
			again(http.StatusBadRequest, sv.Problem)
			return
		}
	}
	copyLibs, problem := libraryChoices(c, r, remove)
	if problem != "" {
		again(http.StatusBadRequest, problem)
		return
	}
	leaveGuests, guestEndpoint, problem := guestChoices(c, r)
	if problem != "" {
		again(http.StatusBadRequest, problem)
		return
	}
	var leave []string
	for _, st := range c.Stored {
		switch {
		case st.Own:
		case r.FormValue("store-"+st.ServerID) == "leave":
			leave = append(leave, st.ServerID)
		case st.Problem != "":
			again(http.StatusBadRequest, words.Capitalise(st.Problem)+": choose Don't copy them.")
			return
		}
	}
	if !c.Ready() {
		again(http.StatusBadRequest, "Roostack can't replace "+c.OldName+" yet: see the checks.")
		return
	}
	routerOK := c.Handover != nil && c.Handover.Router != nil
	if routerOK && r.FormValue("router") == "" {
		again(http.StatusBadRequest, "Tick that you'll change your router's port forward first.")
		return
	}
	if !s.stepUp(w, r, "replacing "+c.OldName, again) {
		return
	}
	u := currentUser(r)
	start := ReplaceStart{RouterOK: routerOK, DriveMove: r.FormValue("drive") != "", Remove: remove, Edge: r.FormValue("edge"), Copy: copyLibs,
		Leave: leave, OwnStore: r.FormValue("own-store") != "", LeaveGuests: leaveGuests, GuestEndpoint: guestEndpoint, By: u.Username}
	if c.Handover != nil {
		start.HandoverAnswers = c.Handover.Answers
	}
	if err := s.Replace.StartReplace(r.Context(), c.Old, c.New, start); err != nil {
		again(http.StatusConflict, err.Error())
		return
	}
	s.Store.Audit(r.Context(), u, "servers", "replacing "+c.OldName+" with "+c.NewName)
	redirect(w, r, "/replace")
}

// libraryChoices are the libraries Roostack will copy, as the form chose
// for each one in a folder on the old server's disk that a service reads
// and the new server hasn't got (copied unless "self"), or why the plan
// can't start: a library left to the Owner that isn't there yet while a
// service reading it would move.
func libraryChoices(c ReplaceCheck, r *http.Request, remove []string) (copyLibs []string, problem string) {
	for _, l := range c.Libraries {
		if l.OnNew || l.Kind != manager.LibraryFolder || len(l.Readers) == 0 {
			continue
		}
		if r.FormValue("lib-"+l.Name) != "self" {
			copyLibs = append(copyLibs, l.Name)
			continue
		}
		if slices.ContainsFunc(l.Readers, func(name string) bool { return !slices.Contains(remove, name) }) {
			return nil, fmt.Sprintf("%s isn't on %s yet: add it there, or choose Copy it to %s.", l.Title, c.NewName, c.NewName)
		}
	}
	return copyLibs, ""
}

// guestChoices are the other labs whose backups Roostack won't copy and
// where the others will reach the new server, as the form chose, or why
// the plan can't start: a lab left behind without the Owner saying they
// understand it will lose its backups, copied ones without the Owner
// saying they've told their owners, or no address.
func guestChoices(c ReplaceCheck, r *http.Request) (leave []int64, endpoint, problem string) {
	var copied []string
	for _, g := range c.Guests {
		id := strconv.FormatInt(g.ID, 10)
		if r.FormValue("guest-"+id) != "leave" {
			copied = append(copied, g.Name)
			continue
		}
		if r.FormValue("guest-lose-"+id) == "" {
			return nil, "", fmt.Sprintf("Tick that you understand %s will lose its backups here when %s leaves the lab, or copy them.", g.Name, c.OldName)
		}
		leave = append(leave, g.ID)
	}
	if len(copied) == 0 {
		return leave, "", ""
	}
	if r.FormValue("guests-told") == "" {
		return nil, "", fmt.Sprintf("Tick that you've told the owners of %s that their backups here are moving to a new server.", words.And(copied))
	}
	endpoint = addressFromForm(r)
	if host, port, err := net.SplitHostPort(endpoint); err != nil || host == "" || port == "" {
		return nil, "", "Enter the address and port other labs will reach " + c.NewName + " at, such as 203.0.113.7:51821."
	}
	return leave, endpoint, ""
}

// replaceLibrarySubmit adds one of the old server's libraries on a drive
// to the new server, now that the drive is plugged in there.
func (s *Server) replaceLibrarySubmit(w http.ResponseWriter, r *http.Request) {
	if s.Replace == nil {
		http.NotFound(w, r)
		return
	}
	old, new, name := r.PathValue("server"), r.PathValue("new"), r.PathValue("name")
	if err := s.Replace.AddDriveLibrary(r.Context(), old, new, name); err != nil {
		if msg, ok := usererr.Message(err); ok {
			s.renderReplacePlan(w, r, http.StatusBadRequest, msg)
			return
		}
		s.serverError(w, err)
		return
	}
	s.Store.Audit(r.Context(), currentUser(r), "media libraries", "added "+name+" on server "+new+", from "+old)
	redirect(w, r, "/servers/"+old+"/replace/"+new+"#libraries")
}

// replaceProgressPage follows the plan, then says what to check before
// the old server goes.
func (s *Server) replaceProgressPage(w http.ResponseWriter, r *http.Request) {
	if s.Replace == nil {
		http.NotFound(w, r)
		return
	}
	p, ok := s.Replace.Replacement(r.Context())
	if !ok || p.Phase == replace.Joining {
		redirect(w, r, "/servers")
		return
	}
	data := s.pageData(r)
	data["Plan"] = p
	data["Steps"] = replaceSteps(p)
	if p.Phase == replace.Done {
		data["Done"] = s.Replace.ReplaceDone(r.Context())
	}
	if r.Header.Get("HX-Request") != "" {
		if p.Phase == replace.Done {
			w.Header().Set("HX-Refresh", "true")
		}
		s.renderPart(w, "replace-progress", "replace-steps", data)
		return
	}
	s.render(w, "replace-progress", withArea(data, "servers"))
}

// replaceStep is a line of the moving page.
type replaceStep struct {
	Text  string
	State string // "done", "now", "todo" or "bad"
}

// replaceSteps lists the plan's steps, done or not.
func replaceSteps(p replace.Plan) []replaceStep {
	var out []replaceStep
	add := func(step, todo, did string) {
		st := replaceStep{Text: todo, State: "todo"}
		switch {
		case p.Did(step):
			st = replaceStep{Text: did, State: "done"}
		case p.Now == step && p.Err == "":
			st.State = "now"
		case p.Now == step || p.Err != "" && !slices.ContainsFunc(out, func(s replaceStep) bool { return s.State == "bad" }):
			st.State = "bad"
		}
		out = append(out, st)
	}
	add(replace.StepBackups, "Backing "+p.OldName+" up first", p.OldName+"'s backup before the move (the log below says how it went)")
	for _, l := range p.Libraries {
		add(replace.LibraryStep(l.Name), "Copying the media library "+l.Title, l.Title+" copied")
	}
	if len(p.Stored) > 0 {
		add(replace.StepStore, "Copying backups kept on "+p.OldName+" to "+p.NewName, "Backups kept on "+p.OldName+" copied")
	}
	for _, st := range p.Stored {
		if !st.Own {
			add(replace.StoredStep(st.Server), "Switching "+st.Name+"'s backups to "+p.NewName, st.Name+" backs up to "+p.NewName)
		}
	}
	if len(p.Guests) > 0 {
		add(replace.StepGuestsTell, "Telling other labs about the move", "Other labs told")
	}
	if len(p.CopiedGuests()) > 0 {
		add(replace.StepGuestsCopy, "Copying other labs' backups to "+p.NewName, "Other labs' backups copied")
		add(replace.StepGuestsSwitch, "Switching other labs to "+p.NewName, "Other labs' storage is on "+p.NewName)
	}
	for _, it := range p.Services {
		if it.Way == replace.Remove {
			add(replace.ServiceStep(it.Name), "Removing "+it.Title, it.Title+" removed, with its backups kept")
		} else {
			add(replace.ServiceStep(it.Name), "Moving "+it.Title, it.Title+" moved")
		}
	}
	if p.Controller {
		add(replace.StepHandover, "Making "+p.NewName+" the lab controller", p.NewName+" is the lab controller")
	}
	add(replace.StepDNS, "Moving the lab's DNS server, if "+p.OldName+" runs it", "The lab's DNS server is ready")
	add(replace.StepVPN, "Moving the lab's VPN, if "+p.OldName+" runs it", "The lab's VPN is ready")
	if p.Edge {
		todo := "Moving the way in for public services to " + p.EdgeName
		if p.EdgeTo == "" {
			todo = "Switching public services to port forwarding at home"
		}
		add(replace.StepEdge, todo, "Visitors to public services come in "+p.EdgeWay())
	}
	add(replace.StepTakeOver, "Handing "+p.OldName+"'s backups to "+p.NewName, p.NewName+" has taken over "+p.OldName+"'s backups")
	return out
}

func (s *Server) replaceAgain(w http.ResponseWriter, r *http.Request) {
	s.replaceAction(w, r, "/replace", s.Replace.ReplaceAgain)
}

func (s *Server) replaceStop(w http.ResponseWriter, r *http.Request) {
	s.replaceAction(w, r, "/servers", s.Replace.StopReplace)
}

func (s *Server) replaceDrive(w http.ResponseWriter, r *http.Request) {
	s.replaceAction(w, r, "/replace", s.Replace.UseDrive)
}

func (s *Server) replaceTakeOut(w http.ResponseWriter, r *http.Request) {
	p, ok := s.Replace.Replacement(r.Context())
	if !ok || p.Phase != replace.Done {
		redirect(w, r, "/servers")
		return
	}
	s.replaceAction(w, r, "/servers", s.Replace.TakeOut)
	s.Store.Audit(r.Context(), currentUser(r), "servers", "took "+p.OldName+" out of the lab, replaced by "+p.NewName)
}

// replaceAction runs one of the plan's buttons, then opens a page.
func (s *Server) replaceAction(w http.ResponseWriter, r *http.Request, then string, act func(context.Context) error) {
	if s.Replace == nil {
		http.NotFound(w, r)
		return
	}
	if err := act(r.Context()); err != nil {
		if msg, ok := usererr.Message(err); ok {
			http.Error(w, msg, http.StatusBadRequest)
			return
		}
		s.serverError(w, err)
		return
	}
	redirect(w, r, then)
}

// replacement is the plan, for Servers' notice.
func (s *Server) replacement(ctx context.Context) *replace.Plan {
	if s.Replace == nil {
		return nil
	}
	if p, ok := s.Replace.Replacement(ctx); ok && p.Phase != replace.Joining {
		return &p
	}
	return nil
}

// replacePaused is why the lab's changes wait, while a replacement holds
// them (replace.Plan.Pausing); the manager refuses its own the same way.
func (s *Server) replacePaused(ctx context.Context) (string, bool) {
	if s.Replace == nil {
		return "", false
	}
	p, ok := s.Replace.Replacement(ctx)
	if !ok || !p.Pausing() {
		return "", false
	}
	return p.PausedWhy(), true
}

// replacingBanner is the sentence every page shows those who manage
// services while a replacement holds the lab's changes, except the
// replacement's own pages; nil otherwise.
func (s *Server) replacingBanner(r *http.Request) *string {
	if s.Replace == nil || !auth.Can(currentUser(r).Role, auth.ManageServices) || strings.HasPrefix(r.URL.Path, "/replace") ||
		strings.Contains(r.URL.Path, "/replace/") {
		return nil
	}
	p, ok := s.Replace.Replacement(r.Context())
	if !ok || !p.Pausing() {
		return nil
	}
	text := fmt.Sprintf("Roostack is replacing %s with %s, so installs, updates, and other changes to the lab will wait until it has finished.",
		p.OldName, p.NewName)
	if p.Err != "" {
		text = fmt.Sprintf("Roostack's replacement of %s with %s stopped partway, so changes to the lab will wait until the Owner chooses "+
			"Try again or Stop replacing.", p.OldName, p.NewName)
	}
	return &text
}
