// Package replace swaps one of the lab's servers for another (SPEC.md
// §10.1, "Replace this server"; mock-ups in docs/mockups/replace): the old
// server is backed up first, the media libraries Roostack copies follow,
// then other servers' backups kept on its disk, copied and switched over,
// and other labs' backups, copied and those labs told where they went,
// its services move to the new one at a time,
// smallest first, the lab controller's job follows if the old server had
// it, then the lab's DNS server, VPN, and way in for public services,
// and the new server takes over the old one's backups, carrying on in its folder at each place. The
// Owner takes the old server out afterwards.
//
// The plan is a lab setting, so it carries on after a restart, and after
// the hand-over on the new controller, which receives it in the hand-over's
// bundle. Each step is recorded once it's done, and a step that fails stops
// the plan there, for the Owner to try again or stop: nothing that has
// moved moves back.
package replace

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"time"

	"roostack.cloud/roostack/internal/words"
)

// Key is the lab setting holding the plan.
const Key = "replace"

// Phases of a plan.
const (
	// Joining: a join code was made for the new server, which hasn't
	// joined yet.
	Joining = "joining"
	// Moving: the Owner confirmed the plan, and it runs.
	Moving = "moving"
	// Done: everything has moved; the old server waits to be taken out.
	Done = "done"
)

// Ways a service goes.
const (
	Copy   = "copy"   // copied directly
	Backup = "backup" // through a backup
	Remove = "remove" // removed, its backups kept
)

// Settings keeps the plan (the controller's store).
type Settings interface {
	Setting(ctx context.Context, key string) (string, error)
	SetSetting(ctx context.Context, key, value string) error
}

// Plan is a replacement, as it's kept.
type Plan struct {
	Phase string `json:"phase"`
	// Old is the server being replaced; New the one replacing it (empty
	// while Joining).
	Old     string `json:"old"`
	OldName string `json:"old_name"`
	New     string `json:"new,omitempty"`
	NewName string `json:"new_name,omitempty"`
	// Known are the servers in the lab when the join code was made: the
	// first one that isn't is the new server (Joining).
	Known []string `json:"known,omitempty"`
	// Services are the old server's services, smallest first.
	Services []Item `json:"services,omitempty"`
	// Libraries are media libraries in folders on the old server's own
	// disk that Roostack copies to the same folders on the new one,
	// first, before any service moves.
	Libraries []Library `json:"libraries,omitempty"`
	// Stored are backups kept in the old server's backup store that
	// Roostack copies to the new server's: other servers', switched over
	// one at a time once copied, and the old server's own if the Owner
	// chose, which the new server carries on in at the take-over.
	Stored []Stored `json:"stored,omitempty"`
	// Guests are other labs storing backups on the old server: those to
	// Copy move to the new one, whose storage they'll reach at
	// GuestEndpoint; the others are removed, so they hear at once that
	// storage here has ended.
	Guests        []Guest `json:"guests,omitempty"`
	GuestEndpoint string  `json:"guest_endpoint,omitempty"`
	// Controller: the old server runs the lab, so the job moves too, with
	// the hand-over's answers.
	Controller bool     `json:"controller,omitempty"`
	Handover   Handover `json:"handover,omitzero"`
	// DriveMove: the Owner will move the old server's backup drive to the
	// new one (DriveID, DriveName), which the done page then offers.
	DriveMove bool   `json:"drive_move,omitempty"`
	DriveID   string `json:"drive_id,omitempty"`
	DriveName string `json:"drive_name,omitempty"`
	// Edge: the old server is the lab's edge, the way in for public
	// services (SPEC.md §10.5), which goes to EdgeTo (EdgeName) once
	// everything else has moved, or to port forwarding at home when
	// EdgeTo is "".
	Edge     bool   `json:"edge,omitempty"`
	EdgeTo   string `json:"edge_to,omitempty"`
	EdgeName string `json:"edge_name,omitempty"`
	// Reminders are what the Owner will need to have done before the old
	// server goes (the router), for the last page.
	Reminders []string `json:"reminders,omitempty"`
	// Done are the steps finished (StepBackups, ServiceStep(name), ...).
	Done []string `json:"done,omitempty"`
	// Now is the step running ("" when none), Err why the plan stopped.
	Now string `json:"now,omitempty"`
	Err string `json:"err,omitempty"`
	// Log is what happened, a line per step, for the moving page.
	Log []Line `json:"log,omitempty"`
	By  string `json:"by,omitempty"`
	// Started, Finished: when it was confirmed, and when everything had
	// moved.
	Started  time.Time `json:"started,omitzero"`
	Finished time.Time `json:"finished,omitzero"`
}

// Item is one of the old server's services, and how it goes.
type Item struct {
	Name  string `json:"name"`
	Title string `json:"title"`
	// Size is its data in bytes (-1 if unknown).
	Size int64  `json:"size"`
	Way  string `json:"way"`
}

// Library is a media library to copy.
type Library struct {
	Name  string `json:"name"`
	Title string `json:"title"`
	// Size is its files in bytes (-1 if unknown).
	Size int64 `json:"size"`
}

// Stored is one server's backups in the old server's backup store.
type Stored struct {
	Server string `json:"server"`
	Name   string `json:"name"`
	// Folder is its folder in the store; Size its files in bytes (-1 if
	// unknown). Own: the old server's.
	Folder string `json:"folder"`
	Size   int64  `json:"size"`
	Own    bool   `json:"own,omitempty"`
}

// Guest is another lab storing backups on the old server.
type Guest struct {
	ID   int64  `json:"id"`
	Name string `json:"name"`
	User string `json:"user"`
	// Size is what it stores in bytes (-1 if unknown).
	Size int64 `json:"size"`
	Copy bool  `json:"copy,omitempty"`
}

// CopiedGuests are the other labs whose backups move.
func (p Plan) CopiedGuests() []Guest {
	var out []Guest
	for _, g := range p.Guests {
		if g.Copy {
			out = append(out, g)
		}
	}
	return out
}

// OwnStore is the old server's own backups on its disk, if Roostack
// copies them.
func (p Plan) OwnStore() (Stored, bool) {
	i := slices.IndexFunc(p.Stored, func(s Stored) bool { return s.Own })
	if i < 0 {
		return Stored{}, false
	}
	return p.Stored[i], true
}

// Handover is what the hand-over needs from the Owner (web.HandoverAnswers
// with RouterOK).
type Handover struct {
	Network  string `json:"network,omitempty"`
	UI       string `json:"ui,omitempty"`
	WayIn    string `json:"way_in,omitempty"`
	Endpoint string `json:"endpoint,omitempty"`
	Dial     string `json:"dial,omitempty"`
	RouterOK bool   `json:"router_ok,omitempty"`
}

// Line is one line of the plan's log.
type Line struct {
	At   time.Time `json:"at"`
	Text string    `json:"text"`
}

// Steps other than services'.
const (
	StepBackups = "backups" // backing the old server up first
	StepStore   = "store"   // copying backups kept on its disk
	// Other labs' backups: telling them, copying, then switching them.
	StepGuestsTell   = "guests-tell"
	StepGuestsCopy   = "guests-copy"
	StepGuestsSwitch = "guests-switch"
	StepHandover     = "handover"
	StepOldDrive     = "old-drive"
	StepDNS          = "dns"
	StepVPN          = "vpn"
	StepEdge         = "edge"      // the way in for public services
	StepTakeOver     = "take-over" // the new server taking the backups over
)

// LibraryStep is the step copying a media library.
func LibraryStep(name string) string { return "library:" + name }

// StoredStep is the step switching a server's backups kept on the old
// server's disk over to the new one.
func StoredStep(server string) string { return "stored:" + server }

// ServiceStep is the step moving (or removing) a service.
func ServiceStep(name string) string { return "service:" + name }

// Did reports whether a step is done.
func (p Plan) Did(step string) bool { return slices.Contains(p.Done, step) }

// Running reports whether the plan is moving things now (rather than
// stopped by a failure, or not started).
func (p Plan) Running() bool { return p.Phase == Moving && p.Err == "" }

// Status says what the plan is doing, for the middle of a sentence
// ("moving Photos"), "" between steps.
func (p Plan) Status() string {
	switch {
	case p.Now == StepBackups:
		return "backing " + p.OldName + " up first"
	case p.Now == StepTakeOver:
		return "handing " + p.OldName + "'s backups to " + p.NewName
	case p.Now == StepHandover:
		return "making " + p.NewName + " the lab controller"
	case p.Now == StepStore:
		return "copying backups kept on " + p.OldName + " to " + p.NewName
	case p.Now == StepGuestsTell:
		return "telling other labs about the move"
	case p.Now == StepGuestsCopy:
		return "copying other labs' backups to " + p.NewName
	case p.Now == StepGuestsSwitch:
		return "switching other labs to " + p.NewName
	}
	for _, st := range p.Stored {
		if p.Now == StoredStep(st.Server) {
			return "switching " + st.Name + "'s backups to " + p.NewName
		}
	}
	for _, l := range p.Libraries {
		if p.Now == LibraryStep(l.Name) {
			return "copying the media library " + l.Title
		}
	}
	for _, it := range p.Services {
		if p.Now == ServiceStep(it.Name) {
			if it.Way == Remove {
				return "removing " + it.Title
			}
			return "moving " + it.Title
		}
	}
	return ""
}

// EdgeWay is how visitors to public services will come in once the old
// server, the lab's edge, has gone, for the middle of a sentence.
func (p Plan) EdgeWay() string {
	if p.EdgeTo == "" {
		return "through port forwarding at home"
	}
	return "through " + p.EdgeName
}

// Pausing reports whether the plan holds the lab's other changes: from
// the first step until the last, a failure included (Try again or Stop
// replacing ends it).
func (p Plan) Pausing() bool { return p.Phase == Moving }

// PausedWhy is the sentence a refused change shows while the plan holds
// the lab's changes.
func (p Plan) PausedWhy() string {
	if p.Err != "" {
		return fmt.Sprintf("Roostack's replacement of %s with %s stopped partway, so it won't make changes like this until you "+
			"choose Try again or Stop replacing on the replacement's page.", p.OldName, p.NewName)
	}
	return fmt.Sprintf("Roostack is replacing %s with %s, so it won't make changes like this until the replacement has finished.",
		p.OldName, p.NewName)
}

type withinKey struct{}

// Within marks ctx as the replacement's own, which the pause lets through.
func Within(ctx context.Context) context.Context { return context.WithValue(ctx, withinKey{}, true) }

// IsWithin reports whether ctx is the replacement's own.
func IsWithin(ctx context.Context) bool { v, _ := ctx.Value(withinKey{}).(bool); return v }

// Paused is the plan, when it holds the lab's changes and ctx isn't the
// replacement's own.
func Paused(ctx context.Context, s Settings) (Plan, bool) {
	if s == nil || IsWithin(ctx) {
		return Plan{}, false
	}
	p, ok, err := Load(ctx, s)
	if err != nil || !ok || !p.Pausing() {
		return Plan{}, false
	}
	return p, true
}

// Moved are the services moved or removed so far, and Left those to go.
func (p Plan) Moved() (moved, left []Item) {
	for _, it := range p.Services {
		if p.Did(ServiceStep(it.Name)) {
			moved = append(moved, it)
		} else {
			left = append(left, it)
		}
	}
	return moved, left
}

// Load reads the plan; ok is false when there's none.
func Load(ctx context.Context, s Settings) (Plan, bool, error) {
	v, err := s.Setting(ctx, Key)
	if err != nil || v == "" {
		return Plan{}, false, err
	}
	var p Plan
	if err := json.Unmarshal([]byte(v), &p); err != nil {
		return Plan{}, false, fmt.Errorf("reading the replacement's plan: %w", err)
	}
	return p, true, nil
}

// Save keeps the plan.
func Save(ctx context.Context, s Settings, p Plan) error {
	data, err := json.Marshal(p)
	if err != nil {
		return err
	}
	return s.SetSetting(ctx, Key, string(data))
}

// Forget drops the plan (the old server is out, or the Owner stopped).
func Forget(ctx context.Context, s Settings) error { return s.SetSetting(ctx, Key, "") }

// Order sorts services smallest first, unknown sizes last, so most of the
// lab has moved early.
func Order(items []Item) {
	slices.SortStableFunc(items, func(a, b Item) int {
		switch {
		case a.Size < 0 && b.Size < 0:
			return 0
		case a.Size < 0:
			return 1
		case b.Size < 0:
			return -1
		}
		return cmp.Compare(a.Size, b.Size)
	})
}

// Ops are what the plan's steps do (cmd/roostack, on the controller).
type Ops interface {
	// This is the server running the plan (the lab's controller).
	This() string
	// BackUpOld backs the old server up before anything moves, so every
	// service has a recent backup, and waits: the new server backs up
	// only once it has taken the old one's backups over. It says what
	// happened; a backup that fails doesn't stop the plan.
	BackUpOld(ctx context.Context, p Plan, say func(string))
	// CopyLibrary copies a media library in a folder on the old server's
	// disk to the same folder on the new one, and adds it there.
	CopyLibrary(ctx context.Context, p Plan, name string) error
	// CopyStored copies the backups in p.Stored to the new server's
	// backup store, all but what's arrived since an earlier try, and says
	// how much it copied.
	CopyStored(ctx context.Context, p Plan, say func(string)) error
	// SwitchStored switches a server's backups in the old server's store
	// over to the new one's (manager.SwitchStored).
	SwitchStored(ctx context.Context, p Plan, server string, say func(string)) error
	// TellGuests removes the other labs whose backups don't move and
	// tells the others theirs are moving; CopyGuests copies those, while
	// they carry on; SwitchGuests pauses them on the old server, copies
	// what changed since, and opens their storage on the new one, which
	// they're told (manager.SwitchGuests).
	TellGuests(ctx context.Context, p Plan, say func(string)) error
	CopyGuests(ctx context.Context, p Plan, say func(string)) error
	SwitchGuests(ctx context.Context, p Plan, say func(string)) error
	// MoveService moves a service to the new server, and waits.
	MoveService(ctx context.Context, name, to, way string) error
	// RemoveService takes a service out of the lab, its backups kept.
	RemoveService(ctx context.Context, name string) error
	// HandOver makes the new server the lab controller, as Make … the
	// lab controller does, and returns only if it didn't happen: when it
	// did, Roostack restarts here as one of the lab's servers.
	HandOver(ctx context.Context, p Plan) error
	// HandoverWhy says why the last hand-over didn't happen, if it ended
	// with this server taking the job back.
	HandoverWhy(ctx context.Context) string
	// ForgetOldDrive forgets the old server's backups on a drive or
	// folder on it, which only the server running the lab can use.
	ForgetOldDrive(ctx context.Context, p Plan) error
	// MoveDNS and MoveVPN move the lab's DNS server and VPN to the new
	// server if the old one runs them, and say whether they did.
	MoveDNS(ctx context.Context, p Plan) (bool, error)
	MoveVPN(ctx context.Context, p Plan) (bool, error)
	// MoveEdge makes p.EdgeTo the lab's way in for public services
	// instead of the old server, and says whether it did: not when the
	// way in has changed since.
	MoveEdge(ctx context.Context, p Plan) (bool, error)
	// TakeOverBackups makes the new server carry on in the old one's
	// backups at each place both can use, with the moved services'
	// history, stops the old server backing up and takes its access away,
	// then starts the new server's first backup there.
	TakeOverBackups(ctx context.Context, p Plan, say func(string)) error
}

// Runner runs the plan on the lab's controller.
type Runner struct {
	Settings Settings
	Ops      Ops
	Now      func() time.Time

	mu      sync.Mutex
	running bool
}

// ErrRunning: the plan is running already.
var ErrRunning = errors.New("the replacement is running already")

// Start runs the plan in the background, unless it's running already,
// finished, or stopped by a failure. Roostack calls it when it starts, so
// a plan carries on after a restart and after the hand-over.
func (r *Runner) Start(ctx context.Context) {
	p, ok, err := Load(ctx, r.Settings)
	if err != nil || !ok || !p.Running() {
		return
	}
	r.mu.Lock()
	if r.running {
		r.mu.Unlock()
		return
	}
	r.running = true
	r.mu.Unlock()
	go func() {
		defer func() {
			r.mu.Lock()
			r.running = false
			r.mu.Unlock()
		}()
		r.Run(context.WithoutCancel(ctx))
	}()
}

// TryAgain clears the failure and runs the plan again from where it
// stopped.
func (r *Runner) TryAgain(ctx context.Context) error {
	r.mu.Lock()
	busy := r.running
	r.mu.Unlock()
	if busy {
		return ErrRunning
	}
	p, ok, err := Load(ctx, r.Settings)
	if err != nil {
		return err
	}
	if !ok || p.Phase != Moving {
		return errors.New("there's no replacement to continue with")
	}
	p.Err = ""
	p.Log = append(p.Log, Line{At: r.now(), Text: "Trying again"})
	if err := Save(ctx, r.Settings, p); err != nil {
		return err
	}
	r.Start(ctx)
	return nil
}

// Busy reports whether the plan is running in this process.
func (r *Runner) Busy() bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.running
}

func (r *Runner) now() time.Time {
	if r.Now != nil {
		return r.Now()
	}
	return time.Now()
}

// Run works through the plan's steps until it's done, a step fails, or
// the hand-over moves it to the new controller.
func (r *Runner) Run(ctx context.Context) {
	ctx = Within(ctx)
	p, ok, err := Load(ctx, r.Settings)
	if err != nil || !ok || !p.Running() {
		return
	}
	save := func() { Save(ctx, r.Settings, p) }
	say := func(text string) {
		p.Log = append(p.Log, Line{At: r.now(), Text: text})
		save()
	}
	fail := func(step string, err error) {
		p.Now, p.Err = "", fmt.Sprintf("The replacement stopped while %s: %s", step, words.FirstLine(strings.TrimSpace(err.Error())))
		say(p.Err)
	}
	done := func(step, text string) {
		p.Done, p.Now = append(p.Done, step), ""
		say(text)
	}
	start := func(step, text string) {
		p.Now = step
		say(text)
	}

	// After the hand-over: the new controller carries on, and the old one,
	// if it took the job back, says why.
	if p.Now == StepHandover {
		if r.Ops.This() == p.New {
			done(StepHandover, p.NewName+" is the lab controller now")
		} else {
			fail("making "+p.NewName+" the lab controller", errors.New(cmp.Or(r.Ops.HandoverWhy(ctx),
				p.NewName+" didn't take over the lab, so "+p.OldName+" runs it again")))
			return
		}
	}
	if !p.Did(StepBackups) {
		start(StepBackups, "Backing "+p.OldName+" up first, so that every service has a recent backup")
		r.Ops.BackUpOld(ctx, p, say)
		// BackUpOld said what happened.
		p.Done, p.Now = append(p.Done, StepBackups), ""
		save()
	}
	for _, l := range p.Libraries {
		step := LibraryStep(l.Name)
		if p.Did(step) {
			continue
		}
		start(step, fmt.Sprintf("Copying the media library %s to %s", l.Title, p.NewName))
		if err := r.Ops.CopyLibrary(ctx, p, l.Name); err != nil {
			fail("copying the media library "+l.Title, err)
			return
		}
		done(step, l.Title+" copied")
	}
	if len(p.Stored) > 0 && !p.Did(StepStore) {
		start(StepStore, fmt.Sprintf("Copying backups kept on %s to %s while they continue backing up as usual", p.OldName, p.NewName))
		if err := r.Ops.CopyStored(ctx, p, say); err != nil {
			fail("copying backups kept on "+p.OldName, err)
			return
		}
		done(StepStore, "Backups kept on "+p.OldName+" copied")
	}
	for _, st := range p.Stored {
		step := StoredStep(st.Server)
		if st.Own || p.Did(step) {
			continue
		}
		start(step, fmt.Sprintf("Switching %s's backups to %s", st.Name, p.NewName))
		if err := r.Ops.SwitchStored(ctx, p, st.Server, say); err != nil {
			fail("switching "+st.Name+"'s backups to "+p.NewName, err)
			return
		}
		done(step, fmt.Sprintf("%s backs up to %s now", st.Name, p.NewName))
	}
	if len(p.Guests) > 0 && !p.Did(StepGuestsTell) {
		start(StepGuestsTell, "Telling other labs about the move")
		if err := r.Ops.TellGuests(ctx, p, say); err != nil {
			fail("telling other labs about the move", err)
			return
		}
		done(StepGuestsTell, "Other labs told")
	}
	if len(p.CopiedGuests()) > 0 && !p.Did(StepGuestsCopy) {
		start(StepGuestsCopy, fmt.Sprintf("Copying other labs' backups to %s while they carry on as usual", p.NewName))
		if err := r.Ops.CopyGuests(ctx, p, say); err != nil {
			fail("copying other labs' backups", err)
			return
		}
		done(StepGuestsCopy, "Other labs' backups copied")
	}
	if len(p.CopiedGuests()) > 0 && !p.Did(StepGuestsSwitch) {
		start(StepGuestsSwitch, "Switching other labs to "+p.NewName)
		if err := r.Ops.SwitchGuests(ctx, p, say); err != nil {
			fail("switching other labs to "+p.NewName, err)
			return
		}
		done(StepGuestsSwitch, "Other labs' storage is on "+p.NewName)
	}
	for _, it := range p.Services {
		step := ServiceStep(it.Name)
		if p.Did(step) {
			continue
		}
		if it.Way == Remove {
			start(step, "Removing "+it.Title)
			if err := r.Ops.RemoveService(ctx, it.Name); err != nil {
				fail("removing "+it.Title, err)
				return
			}
			done(step, it.Title+" removed, with its backups kept")
			continue
		}
		start(step, fmt.Sprintf("Moving %s to %s", it.Title, p.NewName))
		if err := r.Ops.MoveService(ctx, it.Name, p.New, it.Way); err != nil {
			fail("moving "+it.Title, err)
			return
		}
		done(step, it.Title+" moved")
	}
	if p.Controller && !p.Did(StepHandover) {
		start(StepHandover, "Making "+p.NewName+" the lab controller")
		if err := r.Ops.HandOver(ctx, p); err != nil {
			// It didn't start, or this server took the job back.
			if q, ok, _ := Load(ctx, r.Settings); ok {
				p = q
			}
			fail("making "+p.NewName+" the lab controller", err)
			return
		}
		// Switched: Roostack restarts here, and the new controller
		// carries on.
		return
	}
	if p.Controller && !p.Did(StepOldDrive) {
		if err := r.Ops.ForgetOldDrive(ctx, p); err != nil {
			fail("forgetting "+p.OldName+"'s backups on its own drive", err)
			return
		}
		p.Done = append(p.Done, StepOldDrive)
		save()
	}
	if !p.Did(StepDNS) {
		moved, err := r.Ops.MoveDNS(ctx, p)
		if err != nil {
			fail("moving the lab's DNS server", err)
			return
		}
		text := ""
		if moved {
			text = "The lab's DNS server is on " + p.NewName + " now"
		}
		p.Done = append(p.Done, StepDNS)
		if text != "" {
			say(text)
		} else {
			save()
		}
	}
	if !p.Did(StepVPN) {
		moved, err := r.Ops.MoveVPN(ctx, p)
		if err != nil {
			fail("moving the lab's VPN", err)
			return
		}
		p.Done = append(p.Done, StepVPN)
		if moved {
			say("The lab's VPN is on " + p.NewName + " now")
		} else {
			save()
		}
	}
	if p.Edge && !p.Did(StepEdge) {
		moved, err := r.Ops.MoveEdge(ctx, p)
		if err != nil {
			fail("moving the way in for public services", err)
			return
		}
		p.Done = append(p.Done, StepEdge)
		if moved {
			say("Visitors to public services are coming in " + p.EdgeWay() + " now")
		} else {
			save()
		}
	}
	if !p.Did(StepTakeOver) {
		start(StepTakeOver, p.NewName+" is taking over "+p.OldName+"'s backups")
		if err := r.Ops.TakeOverBackups(ctx, p, say); err != nil {
			fail("handing "+p.OldName+"'s backups to "+p.NewName, err)
			return
		}
		p.Done, p.Now = append(p.Done, StepTakeOver), ""
		save()
	}
	p.Phase, p.Finished = Done, r.now()
	say("Everything has moved to " + p.NewName)
}
