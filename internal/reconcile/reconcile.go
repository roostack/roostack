// Package reconcile makes the host match desired state (Principle 2).
//
// It compares generated output with the files on disk, then plans and
// applies the changes: directories, secrets, Quadlet files, Caddy config and
// systemd units. Planning has no side effects, so a plan can be shown before
// it is applied (`roostack apply --dry-run`).
//
// Roostack only touches files it owns: roostack-*.container / roostack-*.network in
// the Quadlet directory, and *.caddy in the Caddy sites directory. Service
// data is never deleted here.
package reconcile

import (
	"cmp"
	"context"
	"crypto/rand"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"time"

	"roostack.cloud/roostack/internal/activity"
	"roostack.cloud/roostack/internal/config"
	"roostack.cloud/roostack/internal/fsutil"
	"roostack.cloud/roostack/internal/generate"
	"roostack.cloud/roostack/internal/pkgspec"
	"roostack.cloud/roostack/internal/podman"
	"roostack.cloud/roostack/internal/sleep"
	"roostack.cloud/roostack/internal/systemd"
)

// Desired is the complete desired state of the host.
type Desired struct {
	System   *generate.SystemOutput
	Services []*generate.Output
}

// Systemd is the subset of systemd control the reconciler needs.
type Systemd interface {
	DaemonReload(ctx context.Context) error
	Start(ctx context.Context, units ...string) error
	StartNoBlock(ctx context.Context, units ...string) error
	Restart(ctx context.Context, units ...string) error
	Stop(ctx context.Context, units ...string) error
	ReloadOrRestart(ctx context.Context, units ...string) error
	// SetProperty sets a unit's properties now, until the next boot.
	SetProperty(ctx context.Context, unit string, props ...string) error
}

// Secrets is the subset of Podman secret handling the reconciler needs.
type Secrets interface {
	List(ctx context.Context) (map[string]bool, error)
	Create(ctx context.Context, name string, value []byte) error
	// Read is for a secret made from another: a database URL from its
	// password, single sign-on's secret env from the client secret.
	Read(ctx context.Context, name string) ([]byte, error)
}

// Reconciler applies desired state.
type Reconciler struct {
	Paths   config.Paths
	Systemd Systemd
	Secrets Secrets
	// Networks removes a removed service's Podman network (optional).
	Networks Networks
	// Log shows an apply's steps live in the UI (optional, per apply).
	Log *activity.Log
	// UserSecret returns a user-provided secret value (e.g. the DNS token)
	// for secrets that are not generated. It may be nil.
	UserSecret func(name string) ([]byte, bool)
	// Pull downloads an image before a new container's first start, writing
	// its output to w, so a download is its own step with its own log
	// (optional: without it, starting the unit pulls the image). An image
	// with no build for this server's processor is a *podman.NoImageForArch.
	Pull func(ctx context.Context, image string, w io.Writer) error
	// Progress hears each step of starting new containers, for showing a
	// service's install step by step (optional).
	Progress func(Event)
	// Settle is how long a unit that failed to start gets to come up after
	// all, through systemd restarting it (0 means 30 s). Its state is read
	// every 2 s, or every Settle if that's shorter (tests).
	Settle time.Duration
	// Unfinished are units of new containers whose first start didn't
	// finish (a failed download, or Roostack restarted halfway): they're
	// started as new ones again, downloading first, though their Quadlet
	// files are written already (optional).
	Unfinished map[string]bool
	// AfterWrite runs once the plan's files are written, before anything
	// starts (optional): Local writes Caddy's files again if a pause of
	// public access was applied to them since this plan was made, so an
	// older plan can't undo it (SPEC.md §6.16).
	AfterWrite func(ctx context.Context) error
	// CheckCaddy has the running Caddy check a configuration staged in its
	// folder (rel is the Caddyfile's path in it), before any of Caddy's
	// files are replaced. It returns a *CaddyRefused when Caddy refuses
	// it, and any other error when Caddy couldn't be asked. Optional.
	CheckCaddy func(ctx context.Context, rel string) error

	// SlicesSet: an apply has set every slice's settings since Roostack
	// started (Plan.SliceProps). Until then, each plan sets them all, so
	// a slice whose file was written by an older Roostack, or whose
	// setting failed, gets them. A pointer, shared by the copies made for
	// each apply; nil sets them all every time.
	SlicesSet *atomic.Bool
}

// CaddyRefused is Caddy refusing a new configuration (CheckCaddy), with
// its reason.
type CaddyRefused struct{ Reason string }

func (e *CaddyRefused) Error() string {
	return "Caddy refused the new configuration for web addresses, so Roostack kept the one it has: " + e.Reason
}

// caddyCheckDir starts the name of the folder where a new configuration
// is staged in Caddy's folder for CheckCaddy, one for each check (an
// apply and ApplyCaddy can check at once).
const caddyCheckDir = ".check-"

// UnitStatuser reads units' states; a Systemd that implements it lets a
// failed start be retried by systemd (Reconciler.start).
type UnitStatuser interface {
	Status(ctx context.Context, units ...string) ([]systemd.UnitStatus, error)
}

// start starts units. If that fails, systemd restarts failed units
// (Restart=always), and one that failed only because it started too early,
// such as pasta binding a port at boot before the network was fully up,
// is running a few seconds later (docs/ASSUMPTIONS.md C11). So a failure
// counts only if the units aren't all active within Settle. It returns the
// units that didn't start, each with why.
func (r *Reconciler) start(ctx context.Context, log *activity.Log, units ...string) []UnitError {
	return r.settle(ctx, log, r.Systemd.Start(ctx, units...), units)
}

// settle finds which units are down after starting or restarting them
// together failed with err: systemctl runs the job of each unit whatever
// happens to the others, and one error stands for them all.
func (r *Reconciler) settle(ctx context.Context, log *activity.Log, err error, units []string) []UnitError {
	if err == nil || len(units) == 0 {
		return nil
	}
	st, ok := r.Systemd.(UnitStatuser)
	if !ok {
		if len(units) == 1 {
			return []UnitError{{Unit: units[0], Err: err}}
		}
		var down []UnitError
		for _, u := range units { // a no-op for the ones running
			if err := r.Systemd.Start(ctx, u); err != nil {
				down = append(down, UnitError{Unit: u, Err: err})
			}
		}
		return down
	}
	log.Printf("Starting failed; waiting for systemd to try again: %v", err)
	settle := cmp.Or(r.Settle, 30*time.Second)
	deadline := time.Now().Add(settle)
	var states []systemd.UnitStatus // the last read
	for time.Now().Before(deadline) && sleep.For(ctx, min(2*time.Second, settle)) {
		now, serr := st.Status(ctx, units...)
		if serr != nil || len(now) != len(units) {
			continue
		}
		states = now
		if !slices.ContainsFunc(states, func(s systemd.UnitStatus) bool { return s.ActiveState != "active" }) {
			log.Printf("They're running now.")
			return nil
		}
	}
	var down []UnitError
	for i, u := range units {
		switch {
		case states == nil || len(units) == 1:
			down = append(down, UnitError{Unit: u, Err: err})
		case states[i].ActiveState != "active":
			down = append(down, UnitError{Unit: u, Err: fmt.Errorf("%s didn't start: systemd says it's %s (%s)",
				u, states[i].ActiveState, cmp.Or(states[i].Result, states[i].SubState))})
		}
	}
	return down
}

// UnitError is why a unit didn't start.
type UnitError struct {
	Unit string
	// Service is the service it belongs to, "" for one of Roostack's own.
	Service string
	Err     error
}

// NotStarted is Apply's error when some units didn't download or start,
// and the rest of the plan was carried out.
type NotStarted []UnitError

func (e NotStarted) Error() string { return errors.Join(e.Unwrap()...).Error() }

// Unwrap returns each unit's error.
func (e NotStarted) Unwrap() []error {
	errs := make([]error, len(e))
	for i, u := range e {
		errs[i] = u.Err
	}
	return errs
}

// Event is a step of an apply that people wait for: downloading or starting
// a new container, or waiting for Caddy to serve new web addresses. Done
// is false when the step begins and true when it ends; Err is set if it
// failed.
type Event struct {
	Stage string // StageDownload, StageStart or StageProxy
	Unit  string // the container's unit (none for StageProxy)
	Done  bool
	Err   error
}

// Event stages.
const (
	StageDownload = "download"
	StageStart    = "start"
	StageProxy    = "proxy"
)

func (r *Reconciler) progress(stage, unit string, done bool, err error) {
	if r.Progress != nil {
		r.Progress(Event{Stage: stage, Unit: unit, Done: done, Err: err})
	}
}

// FileChange is a file to write or remove.
type FileChange struct {
	Path    string
	Content string // empty for removals
}

// Plan is the set of changes needed. The zero Plan means nothing to do.
type Plan struct {
	Dirs    []string
	Secrets []generate.Secret
	Write   []FileChange
	Remove  []FileChange
	// StopUnits are units whose Quadlet file is being removed.
	StopUnits []string
	// RemoveNetworks are the Podman networks of removed .network files.
	// Stopping a network's unit doesn't delete the network (ASSUMPTIONS
	// C9), so they're removed once their containers have stopped.
	RemoveNetworks []string
	// RestartUnits have a changed Quadlet file.
	RestartUnits []string
	// StartUnits are all desired units; starting a running unit is a no-op.
	StartUnits []string
	// ServiceOf is the service each unit belongs to; Roostack's own units
	// aren't in it.
	ServiceOf    map[string]string
	DaemonReload bool
	ReloadCaddy  bool
	// SliceProps are the settings of slices whose files changed, set on
	// them once systemd has reloaded: a reload alone leaves a slice
	// that's already running with its old memory limit (checked on a VM,
	// systemd 257, 2026-11-21).
	SliceProps map[string][]string
	// Waiting are Quadlet files left as they are because a secret they
	// need hasn't been given yet (generate.Secret.Holds).
	Waiting []string
	// ImageUnits download images (Quadlet .image files) whose file is new
	// or changed. They start in the background as soon as they're
	// written, so Caddy's image downloads while nothing needs it yet, e.g.
	// during the setup wizard, whose domain step the Caddy container waits
	// for.
	ImageUnits []string
	// Pulls are the registry images of new containers, by unit, downloaded
	// before they start (Reconciler.Pull).
	Pulls map[string]string
	// RestartPulls are the registry images that changed units will move
	// to, by unit, downloaded before anything is restarted.
	RestartPulls map[string]string
	// StartNotes say what a new container's first start involves (a
	// download, or waiting for Caddy's image), for the log: starting them
	// can take minutes, and people should know why.
	StartNotes map[string]string
	// Configs are config files to write (SPEC.md §8.1), with their secrets
	// filled in as they're written: the plan never holds a secret.
	Configs []generate.ConfigFile
	// ConfigsWaiting are blocks for files their app hasn't made yet
	// (generate.ConfigFile.Block): written by the apply after it has.
	ConfigsWaiting []generate.ConfigFile
	// ConfigsLeft are config files Roostack leaves as they are, each with
	// why: one it can't read inside its storage (a symlink out of it), or
	// whose block has lost its last line, where Roostack won't guess
	// where its lines end.
	ConfigsLeft []string
}

// quadletImage is a Quadlet file's Image= value.
func quadletImage(quadlet string) string {
	for _, line := range strings.Split(quadlet, "\n") {
		if image, ok := strings.CutPrefix(line, "Image="); ok {
			return image
		}
	}
	return ""
}

// quadletNetworkName is the Podman network a .network file makes: its
// NetworkName=, or else Quadlet's default, systemd-<file's name>.
func quadletNetworkName(file, quadlet string) string {
	for _, line := range strings.Split(quadlet, "\n") {
		if name, ok := strings.CutPrefix(line, "NetworkName="); ok {
			return strings.TrimSpace(name)
		}
	}
	return "systemd-" + strings.TrimSuffix(file, ".network")
}

// removeNetworks deletes removed services' networks, whose containers have
// stopped by now. A failure is only logged: the service is gone either way,
// and a network left behind is harmless (removed by hand with podman
// network rm).
func (r *Reconciler) removeNetworks(ctx context.Context, log *activity.Log, names []string) {
	if len(names) == 0 || r.Networks == nil {
		return
	}
	log.Step("Removing networks")
	for _, n := range names {
		log.Printf("podman network rm %s", n)
		if err := r.Networks.Remove(ctx, n); err != nil {
			log.Printf("Couldn't remove %s, so it's left as it is: %v", n, err)
		}
	}
}

// startNote is what starting a new container's unit involves.
func startNote(quadlet string) string {
	for _, line := range strings.Split(quadlet, "\n") {
		image, ok := strings.CutPrefix(line, "Image=")
		if !ok {
			continue
		}
		if strings.HasSuffix(image, ".image") {
			return "once its image has downloaded"
		}
		name, _, _ := strings.Cut(image, "@") // without the digest
		return "downloading " + name + " if it isn't here yet"
	}
	return ""
}

// Empty reports whether the plan changes nothing (StartUnits is always
// populated, and starting running units is harmless). Starting a new
// container again (Reconciler.Unfinished) is a change.
func (p *Plan) Empty() bool {
	return len(p.Dirs) == 0 && len(p.Secrets) == 0 && len(p.Write) == 0 &&
		len(p.Remove) == 0 && !p.ReloadCaddy && len(p.StartNotes) == 0 && len(p.Configs) == 0
}

// String describes the plan for people.
func (p *Plan) String() string {
	var b strings.Builder
	list := func(title string, items []string) {
		if len(items) == 0 {
			return
		}
		fmt.Fprintf(&b, "%s:\n", title)
		for _, it := range items {
			fmt.Fprintf(&b, "  %s\n", it)
		}
	}
	list("Create directories", p.Dirs)
	var secrets []string
	for _, s := range p.Secrets {
		how := "user-provided"
		switch {
		case s.Generate:
			how = "generated"
		case s.DBURL != nil:
			how = "made from " + s.DBURL.PasswordSecret
		case s.Template != nil:
			how = "made from " + s.Template.From
		}
		secrets = append(secrets, fmt.Sprintf("%s (%s)", s.Name, how))
	}
	list("Create secrets", secrets)
	list("Stop units", p.StopUnits)
	list("Write files", paths(p.Write))
	list("Remove files", paths(p.Remove))
	var configs, waiting []string
	for _, f := range p.Configs {
		configs = append(configs, f.HostPath())
	}
	for _, f := range p.ConfigsWaiting {
		waiting = append(waiting, f.HostPath())
	}
	list("Write config files", configs)
	list("Waiting for the app to make its file", waiting)
	list("Config files left as they are", p.ConfigsLeft)
	if p.DaemonReload {
		b.WriteString("Reload systemd\n")
	}
	list("Remove networks", p.RemoveNetworks)
	list("Restart units", p.RestartUnits)
	list("Start units", p.StartUnits)
	list("Waiting for a secret", p.Waiting)
	for _, name := range slices.Sorted(maps.Keys(p.SliceProps)) {
		fmt.Fprintf(&b, "Set %s: %s\n", name, strings.Join(p.SliceProps[name], " "))
	}
	if p.ReloadCaddy {
		b.WriteString("Reload Caddy\n")
	}
	if b.Len() == 0 {
		return "Nothing to do.\n"
	}
	return b.String()
}

func paths(fs []FileChange) []string {
	out := make([]string, len(fs))
	for i, f := range fs {
		out[i] = f.Path
	}
	return out
}

// Plan works out what must change. It reads the filesystem and the list of
// existing secrets, but changes nothing.
func (r *Reconciler) Plan(ctx context.Context, d Desired) (*Plan, error) {
	if d.System == nil {
		return nil, errors.New("reconcile: desired state has no system output")
	}
	plan := &Plan{ServiceOf: map[string]string{}}
	quadletDir := r.Paths.QuadletDir()
	sitesDir := r.Paths.CaddySitesDir()

	// Collect desired files, units, dirs and secrets.
	wantQuadlets := map[string]string{}
	wantSites := map[string]string{}
	var units, dirs []string
	var secrets []generate.Secret
	for _, f := range d.System.Quadlets {
		wantQuadlets[f.Name] = f.Content
	}
	caddyfile := filepath.Join(r.Paths.CaddyDir(), d.System.Caddyfile.Name)
	units = append(units, d.System.Units...)
	dirs = append(dirs, d.System.Dirs...)
	secrets = append(secrets, d.System.Secrets...)
	for _, s := range d.Services {
		for _, f := range s.Quadlets {
			if _, dup := wantQuadlets[f.Name]; dup {
				return nil, fmt.Errorf("reconcile: %s is generated twice", f.Name)
			}
			wantQuadlets[f.Name] = f.Content
			plan.ServiceOf[UnitFor(f.Name)] = s.Service
		}
		for _, u := range s.Units {
			plan.ServiceOf[u] = s.Service
		}
		if s.CaddySite != nil {
			wantSites[s.CaddySite.Name] = s.CaddySite.Content
		}
		units = append(units, s.Units...)
		dirs = append(dirs, s.Dirs...)
		secrets = append(secrets, s.Secrets...)
	}

	// Directories.
	for _, dir := range dirs {
		if _, err := os.Stat(dir); errors.Is(err, os.ErrNotExist) {
			plan.Dirs = append(plan.Dirs, dir)
		} else if err != nil {
			return nil, err
		}
	}

	// Secrets.
	existing, err := r.Secrets.List(ctx)
	if err != nil {
		return nil, err
	}
	held := map[string]bool{}
	for _, s := range secrets {
		if s.InstallOnly && !r.hasUserSecret(s.Name) {
			continue // already used and deleted, or never given
		}
		if s.FromHook {
			continue // the app makes it, and a hook saves it
		}
		if s.Holds != "" && !existing[s.Name] && !s.Generate && !r.hasUserSecret(s.Name) {
			held[s.Holds] = true
			continue
		}
		if !existing[s.Name] {
			plan.Secrets = append(plan.Secrets, s)
			existing[s.Name] = true // shared secrets are listed once
		}
	}
	// Database URLs and single sign-on's secret env last: each is made
	// from another secret, which may be new in this plan.
	slices.SortStableFunc(plan.Secrets, func(a, b generate.Secret) int {
		return cmp.Compare(boolInt(a.Derived()), boolInt(b.Derived()))
	})

	// Quadlet files. One waiting for a secret is neither written nor
	// removed, and its unit isn't started.
	haveQuadlets, err := readOwned(quadletDir, isOwnedQuadlet)
	if err != nil {
		return nil, err
	}
	for name := range held {
		plan.Waiting = append(plan.Waiting, name)
		delete(wantQuadlets, name)
		delete(haveQuadlets, name)
		units = slices.DeleteFunc(units, func(u string) bool { return u == UnitFor(name) })
	}
	slices.Sort(plan.Waiting)
	// startNew starts a container as a new one: saying what its first
	// start involves, and downloading its image first.
	startNew := func(name, content string) {
		note := startNote(content)
		if note == "" {
			return
		}
		if plan.StartNotes == nil {
			plan.StartNotes = map[string]string{}
		}
		plan.StartNotes[UnitFor(name)] = note
		if image := quadletImage(content); image != "" && !strings.HasSuffix(image, ".image") {
			if plan.Pulls == nil {
				plan.Pulls = map[string]string{}
			}
			plan.Pulls[UnitFor(name)] = image
		}
	}
	for _, name := range slices.Sorted(maps.Keys(wantQuadlets)) {
		content := wantQuadlets[name]
		old, exists := haveQuadlets[name]
		if exists && old == content {
			if r.Unfinished[UnitFor(name)] {
				startNew(name, content)
			}
			continue
		}
		plan.Write = append(plan.Write, FileChange{filepath.Join(quadletDir, name), content})
		plan.DaemonReload = true
		if strings.HasSuffix(name, ".image") {
			plan.ImageUnits = append(plan.ImageUnits, UnitFor(name))
		}
		if exists {
			plan.RestartUnits = append(plan.RestartUnits, UnitFor(name))
			plan.pullBeforeRestart(name, old, content)
		} else {
			startNew(name, content)
		}
	}
	for _, name := range slices.Sorted(maps.Keys(haveQuadlets)) {
		if _, ok := wantQuadlets[name]; !ok {
			plan.Remove = append(plan.Remove, FileChange{Path: filepath.Join(quadletDir, name)})
			plan.StopUnits = append(plan.StopUnits, UnitFor(name))
			plan.DaemonReload = true
			if strings.HasSuffix(name, ".network") {
				plan.RemoveNetworks = append(plan.RemoveNetworks, quadletNetworkName(name, haveQuadlets[name]))
			}
		}
	}

	// Slices (generate/slices.go): written before any unit starts, so a
	// container starts in its slice with its memory limit. A change takes
	// effect with the reload, without restarting anything.
	wantSlices := map[string]string{}
	for _, f := range d.System.Slices {
		wantSlices[f.Name] = f.Content
	}
	for _, s := range d.Services {
		if s.Slice != nil {
			wantSlices[s.Slice.Name] = s.Slice.Content
		}
	}
	sliceDir := r.Paths.UserUnitDir()
	haveSlices, err := readOwned(sliceDir, isOwnedSlice)
	if err != nil {
		return nil, err
	}
	for _, name := range slices.Sorted(maps.Keys(wantSlices)) {
		changed := false
		if old, ok := haveSlices[name]; !ok || old != wantSlices[name] {
			plan.Write = append(plan.Write, FileChange{filepath.Join(sliceDir, name), wantSlices[name]})
			plan.DaemonReload = true
			changed = true
		}
		if changed || r.SlicesSet == nil || !r.SlicesSet.Load() {
			if plan.SliceProps == nil {
				plan.SliceProps = map[string][]string{}
			}
			plan.SliceProps[name] = sliceProps(wantSlices[name])
		}
	}
	for _, name := range slices.Sorted(maps.Keys(haveSlices)) {
		if _, ok := wantSlices[name]; !ok {
			plan.Remove = append(plan.Remove, FileChange{Path: filepath.Join(sliceDir, name)})
			plan.DaemonReload = true
		}
	}

	// Existing services' forwarders (generate/existing.go), and Home
	// Assistant's virtual machine (generate/machine.go). A changed one
	// is stopped before its files are written and started again after: a
	// socket can't listen again while the service it started still runs.
	wantUnits := map[string]string{}
	for _, s := range d.Services {
		for _, f := range s.UserUnits {
			wantUnits[f.Name] = f.Content
		}
	}
	haveUnits, err := readOwned(sliceDir, isOwnedForwarder)
	if err != nil {
		return nil, err
	}
	for _, folder := range []string{generate.SocketsDropIns, generate.BootDropIns} {
		haveBoot, err := readOwned(filepath.Join(sliceDir, folder), isOwnedForwarder)
		if err != nil {
			return nil, err
		}
		for name, content := range haveBoot {
			haveUnits[folder+"/"+name] = content
		}
	}
	stopUnit := func(name string) {
		if base, ok := strings.CutSuffix(strings.TrimSuffix(name, ".service"), ".socket"); ok || strings.HasSuffix(name, ".service") {
			for _, u := range []string{base + ".socket", base + ".service"} {
				if _, there := haveUnits[u]; there && !slices.Contains(plan.StopUnits, u) {
					plan.StopUnits = append(plan.StopUnits, u)
				}
			}
		}
	}
	for _, name := range slices.Sorted(maps.Keys(wantUnits)) {
		old, exists := haveUnits[name]
		if exists && old == wantUnits[name] {
			continue
		}
		plan.Write = append(plan.Write, FileChange{filepath.Join(sliceDir, name), wantUnits[name]})
		plan.DaemonReload = true
		if exists {
			stopUnit(name)
		}
	}
	for _, name := range slices.Sorted(maps.Keys(haveUnits)) {
		if _, ok := wantUnits[name]; !ok {
			plan.Remove = append(plan.Remove, FileChange{Path: filepath.Join(sliceDir, name)})
			plan.DaemonReload = true
			stopUnit(name)
		}
	}

	// Caddy config. A node has none: the controller's Caddy serves its
	// routes (SPEC.md §10.5).
	if d.System.Caddyfile.Name != "" {
		haveSites, err := readOwned(sitesDir, func(n string) bool { return strings.HasSuffix(n, ".caddy") })
		if err != nil {
			return nil, err
		}
		for _, name := range slices.Sorted(maps.Keys(wantSites)) {
			if haveSites[name] != wantSites[name] {
				plan.Write = append(plan.Write, FileChange{filepath.Join(sitesDir, name), wantSites[name]})
				plan.ReloadCaddy = true
			}
		}
		for _, name := range slices.Sorted(maps.Keys(haveSites)) {
			if _, ok := wantSites[name]; !ok {
				plan.Remove = append(plan.Remove, FileChange{Path: filepath.Join(sitesDir, name)})
				plan.ReloadCaddy = true
			}
		}
		if old, err := os.ReadFile(caddyfile); err != nil || string(old) != d.System.Caddyfile.Content {
			if err != nil && !errors.Is(err, os.ErrNotExist) {
				return nil, err
			}
			plan.Write = append(plan.Write, FileChange{caddyfile, d.System.Caddyfile.Content})
			plan.ReloadCaddy = true
		}
	}

	// Other system files (e.g. CrowdSec's acquisition file), written when
	// they change, restarting the container that reads them if it was
	// already there and isn't restarting anyway. Removing the unit that
	// uses one leaves it, like data.
	for _, f := range d.System.Files {
		if old, err := os.ReadFile(f.Name); err != nil || string(old) != f.Content {
			if err != nil && !errors.Is(err, os.ErrNotExist) {
				return nil, err
			}
			plan.Write = append(plan.Write, FileChange{f.Name, f.Content})
			if _, ok := haveQuadlets[f.Restarts]; ok && !slices.Contains(plan.RestartUnits, UnitFor(f.Restarts)) {
				plan.RestartUnits = append(plan.RestartUnits, UnitFor(f.Restarts))
			}
		}
	}

	// Config files (SPEC.md §8.1), each restarting the containers that
	// read it if they were already there.
	newSecrets := map[string]bool{}
	for _, s := range plan.Secrets {
		newSecrets[s.Name] = true
	}
	for _, s := range d.Services {
		for _, f := range s.ConfigFiles {
			if err := r.planConfig(ctx, plan, f, newSecrets, haveQuadlets); err != nil {
				return nil, err
			}
		}
	}

	if held[generate.CaddyUnit+".container"] {
		plan.ReloadCaddy = false // its files are written for when it starts
	}
	plan.StartUnits = units
	return plan, nil
}

// Apply carries out a plan. It stops at the first error until everything
// is written and systemd has reloaded. From then on, a unit that doesn't
// download or start holds back only the new containers of its own service:
// Apply carries on with the rest and returns a NotStarted at the end.
// Running Plan and Apply again tries again. Caddy reloads last, once new
// services are running, so their web addresses don't go live before they
// do; if a step after writing stops the apply, Caddy still reloads with
// the files already written, so changes to web addresses (a pause of
// public access, SPEC.md §6.16) don't wait for the next apply that works.
func (r *Reconciler) Apply(ctx context.Context, p *Plan) (err error) {
	log := r.Log
	caddy := generate.CaddyUnit + ".service"
	_, newCaddy := p.StartNotes[caddy]
	written, reloaded := false, false
	defer func() {
		if err == nil || !written || reloaded || !p.ReloadCaddy || newCaddy {
			return
		}
		log.Step("Reloading Caddy anyway, so that changes to web addresses apply")
		if rerr := r.Systemd.ReloadOrRestart(ctx, caddy); rerr != nil {
			log.Printf("Reloading Caddy didn't work either: %v", rerr)
		}
	}()
	// A configuration Caddy refuses would stop later changes to web
	// addresses applying, and Caddy starting after a reboot: nothing is
	// changed, and the old one stays.
	if p.ReloadCaddy && !newCaddy {
		log.Step("Checking Caddy's new configuration")
		if err := r.checkCaddy(ctx, p, log.Printf); err != nil {
			return err
		}
	}
	var down NotStarted
	fail := func(errs ...UnitError) {
		for _, e := range errs {
			e.Service = p.ServiceOf[e.Unit]
			log.Printf("%v", e.Err)
			down = append(down, e)
		}
	}
	fail(r.pullChanged(ctx, p)...)
	if len(p.Dirs) > 0 {
		log.Step("Creating folders")
	}
	for _, dir := range p.Dirs {
		log.Printf("%s", dir)
		if err := os.MkdirAll(dir, 0o750); err != nil {
			return err
		}
	}
	if len(p.Secrets) > 0 {
		log.Step("Creating secrets")
	}
	created := map[string][]byte{}
	for _, s := range p.Secrets {
		log.Printf("%s", s.Name) // never the value
		value, err := r.secretValue(s)
		if s.DBURL != nil {
			value, err = r.dbURL(ctx, *s.DBURL, created)
		}
		if s.Template != nil {
			value, err = r.fromTemplate(ctx, *s.Template, created)
		}
		if err != nil {
			return err
		}
		if err := r.Secrets.Create(ctx, s.Name, value); err != nil {
			return err
		}
		created[s.Name] = value
	}
	if len(p.StopUnits) > 0 {
		log.Step("Stopping removed services")
		log.Printf("%s", strings.Join(p.StopUnits, " "))
	}
	if err := r.Systemd.Stop(ctx, p.StopUnits...); err != nil {
		return err
	}
	if len(p.Write)+len(p.Remove) > 0 {
		log.Step("Writing configuration")
	}
	for _, f := range p.Write {
		log.Printf("write  %s", f.Path)
		if err := writeAtomic(f.Path, f.Content); err != nil {
			return err
		}
	}
	for _, f := range p.Remove {
		log.Printf("remove %s", f.Path)
		if err := os.Remove(f.Path); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
	}
	if len(p.Configs) > 0 {
		log.Step("Writing config files")
	}
	for _, f := range p.Configs {
		log.Printf("write  %s", f.HostPath()) // never its secrets
		if err := r.writeConfig(ctx, f, created); err != nil {
			return fmt.Errorf("writing %s: %w", f.HostPath(), err)
		}
	}
	written = true
	if r.AfterWrite != nil {
		if err := r.AfterWrite(ctx); err != nil {
			return err
		}
	}
	if p.DaemonReload {
		log.Step("Reloading systemd")
		if err := r.Systemd.DaemonReload(ctx); err != nil {
			return err
		}
	}
	if len(p.SliceProps) > 0 {
		log.Step("Setting memory limits")
	}
	for _, name := range slices.Sorted(maps.Keys(p.SliceProps)) {
		log.Printf("%s: %s", name, strings.Join(p.SliceProps[name], " "))
		if err := r.Systemd.SetProperty(ctx, name, p.SliceProps[name]...); err != nil {
			return err
		}
	}
	if len(p.SliceProps) > 0 && r.SlicesSet != nil {
		r.SlicesSet.Store(true)
	}
	r.removeNetworks(ctx, log, p.RemoveNetworks)
	if len(p.RestartUnits) > 0 {
		log.Step("Restarting changed services")
		log.Printf("%s", strings.Join(p.RestartUnits, " "))
	}
	notRestarted := r.settle(ctx, log, r.Systemd.Restart(ctx, p.RestartUnits...), p.RestartUnits)
	fail(notRestarted...)
	if len(p.ImageUnits) > 0 {
		log.Step("Downloading images in the background")
		log.Printf("%s", strings.Join(p.ImageUnits, " "))
		if err := r.Systemd.StartNoBlock(ctx, p.ImageUnits...); err != nil {
			for _, u := range p.ImageUnits {
				fail(UnitError{Unit: u, Err: err})
			}
		}
	}
	// Running services (a no-op for those already running) first, then new
	// ones one at a time: download, then start, saying what each involves.
	// A new Caddy comes last: its first start waits for its image's
	// download, which new services don't need.
	var running, fresh []string
	for _, u := range p.StartUnits {
		switch _, ok := p.StartNotes[u]; {
		case slices.ContainsFunc(notRestarted, func(e UnitError) bool { return e.Unit == u }):
			// It has had its time to start, above.
		case ok && u == caddy:
		case ok:
			fresh = append(fresh, u)
		default:
			running = append(running, u)
		}
	}
	log.Step("Starting services")
	log.Printf("%s", strings.Join(running, " "))
	fail(r.start(ctx, log, running...)...)
	for _, u := range fresh {
		name := strings.TrimSuffix(u, ".service")
		if s := p.ServiceOf[u]; s != "" && slices.ContainsFunc(down, func(e UnitError) bool { return e.Service == s }) {
			log.Printf("Not starting %s, because another part of %s didn't start", name, s)
			continue
		}
		if image := p.Pulls[u]; image != "" && r.Pull != nil {
			log.Step("Downloading %s's image", name)
			log.Printf("%s", image)
			r.progress(StageDownload, u, false, nil)
			err := r.Pull(ctx, image, log)
			r.progress(StageDownload, u, true, err)
			if err != nil {
				// Already a sentence for the Owner.
				var noArch *podman.NoImageForArch
				if !errors.As(err, &noArch) {
					err = fmt.Errorf("downloading %s: %w", image, err)
				}
				fail(UnitError{Unit: u, Err: err})
				continue
			}
			log.Step("Starting %s", name)
		} else {
			log.Step("Starting %s: %s", name, p.StartNotes[u])
		}
		r.progress(StageStart, u, false, nil)
		var err error
		if errs := r.start(ctx, log, u); len(errs) > 0 {
			err = errs[0].Err
			fail(errs...)
		}
		r.progress(StageStart, u, true, err)
	}
	// reload-or-restart also starts Caddy if it isn't running
	// (docs/ASSUMPTIONS.md L2).
	if newCaddy || p.ReloadCaddy {
		if newCaddy {
			log.Step("Starting Caddy: %s", p.StartNotes[caddy])
		} else {
			log.Step("Reloading Caddy (web addresses and certificates)")
		}
		r.progress(StageProxy, "", false, nil)
		reloaded = true
		// This says how Caddy is now, whatever its restart above said.
		down = slices.DeleteFunc(down, func(e UnitError) bool { return e.Unit == caddy })
		err := r.Systemd.ReloadOrRestart(ctx, caddy)
		r.progress(StageProxy, "", true, err)
		if err != nil {
			fail(UnitError{Unit: caddy, Err: err})
		}
	}
	if len(down) > 0 {
		return down
	}
	return nil
}

// ApplyCaddy carries out only a plan's changes to Caddy's files, and
// reloads Caddy if it's running (SPEC.md §6.16): a pause of public access
// mustn't wait for an apply's downloads. It says whether anything changed.
// A Caddy that hasn't started yet, or waits for a secret, is left for the
// apply.
func (r *Reconciler) ApplyCaddy(ctx context.Context, p *Plan) (bool, error) {
	dir := r.Paths.CaddyDir() + string(filepath.Separator)
	changed := false
	if _, isNew := p.StartNotes[generate.CaddyUnit+".service"]; p.ReloadCaddy && !isNew {
		if err := r.checkCaddy(ctx, p, func(string, ...any) {}); err != nil {
			return false, err
		}
	}
	for _, f := range p.Write {
		if strings.HasPrefix(f.Path, dir) {
			if err := writeAtomic(f.Path, f.Content); err != nil {
				return changed, err
			}
			changed = true
		}
	}
	for _, f := range p.Remove {
		if strings.HasPrefix(f.Path, dir) {
			if err := os.Remove(f.Path); err != nil && !errors.Is(err, os.ErrNotExist) {
				return changed, err
			}
			changed = true
		}
	}
	caddy := generate.CaddyUnit + ".service"
	if _, isNew := p.StartNotes[caddy]; !changed || !p.ReloadCaddy || isNew {
		return changed, nil
	}
	return true, r.Systemd.ReloadOrRestart(ctx, caddy)
}

// checkCaddy stages Caddy's files as the plan leaves them and has Caddy
// check them. Only Caddy refusing them is an error: when it can't be
// asked, the apply goes on as before and says so.
func (r *Reconciler) checkCaddy(ctx context.Context, p *Plan, logf func(string, ...any)) error {
	if r.CheckCaddy == nil {
		return nil
	}
	// Caddy's own unit changing (its secrets, such as CrowdSec's key when
	// the first service goes public): the running Caddy can't judge files
	// written for the one that will start.
	for _, f := range p.Write {
		if filepath.Base(f.Path) == generate.CaddyUnit+".container" {
			logf("Caddy will start again with its new settings, so Roostack will apply its files without asking the running one to check them")
			return nil
		}
	}
	dir := r.Paths.CaddyDir()
	sites := r.Paths.CaddySitesDir()
	files, err := readOwned(sites, func(n string) bool { return strings.HasSuffix(n, ".caddy") })
	if err != nil {
		return err
	}
	staged := map[string]string{}
	for name, content := range files {
		staged[filepath.Join("sites", name)] = content
	}
	if old, err := os.ReadFile(filepath.Join(dir, "Caddyfile")); err == nil {
		staged["Caddyfile"] = string(old)
	}
	for _, f := range p.Write {
		if rel, ok := under(dir, f.Path); ok && (rel == "Caddyfile" || filepath.Dir(rel) == "sites") {
			staged[rel] = f.Content
		}
	}
	for _, f := range p.Remove {
		if rel, ok := under(dir, f.Path); ok {
			delete(staged, rel)
		}
	}
	if _, ok := staged["Caddyfile"]; !ok {
		return nil
	}
	stage, err := os.MkdirTemp(dir, caddyCheckDir)
	if err != nil {
		return err
	}
	defer os.RemoveAll(stage)
	os.Chmod(stage, 0o750) // Caddy reads it as the roostack user's
	for rel, content := range staged {
		if err := writeAtomic(filepath.Join(stage, rel), content); err != nil {
			return err
		}
	}
	err = r.CheckCaddy(ctx, filepath.Join(filepath.Base(stage), "Caddyfile"))
	if refused := (*CaddyRefused)(nil); errors.As(err, &refused) {
		return err
	} else if err != nil {
		logf("Caddy couldn't check it (%v), so Roostack will apply it without the check", err)
	}
	return nil
}

// under is path relative to dir, if it's inside it.
func under(dir, path string) (string, bool) {
	rel, err := filepath.Rel(dir, path)
	if err != nil || rel == "." || strings.HasPrefix(rel, "..") {
		return "", false
	}
	return rel, true
}

func (r *Reconciler) hasUserSecret(name string) bool {
	if r.UserSecret == nil {
		return false
	}
	_, ok := r.UserSecret(name)
	return ok
}

func (r *Reconciler) secretValue(s generate.Secret) ([]byte, error) {
	if s.Generate {
		buf := make([]byte, 32)
		rand.Read(buf) // never fails (Go 1.24)
		return []byte(base64.RawURLEncoding.EncodeToString(buf)), nil
	}
	if r.UserSecret != nil {
		if v, ok := r.UserSecret(s.Name); ok {
			return v, nil
		}
	}
	return nil, fmt.Errorf("reconcile: secret %s must be provided by the user", s.Name)
}

// dbURL makes a database URL secret's value from its password: one made
// earlier in this apply, or the one Podman already has.
func (r *Reconciler) dbURL(ctx context.Context, d generate.DBURL, created map[string][]byte) ([]byte, error) {
	pw, ok := created[d.PasswordSecret]
	if !ok {
		var err error
		if pw, err = r.Secrets.Read(ctx, d.PasswordSecret); err != nil {
			return nil, fmt.Errorf("reconcile: reading %s for its database URL: %w", d.PasswordSecret, err)
		}
	}
	return []byte(d.URL(strings.TrimSpace(string(pw)))), nil
}

// Networks is the subset of Podman network handling the reconciler needs.
type Networks interface {
	// Remove deletes a network no container uses any more; a missing
	// network is not an error.
	Remove(ctx context.Context, name string) error
}

// fromTemplate makes a secret_env value from the client secret: one made
// earlier in this apply, or the one Podman already has.
func (r *Reconciler) fromTemplate(ctx context.Context, t generate.SecretTemplate, created map[string][]byte) ([]byte, error) {
	v, ok := created[t.From]
	if !ok {
		var err error
		if v, err = r.Secrets.Read(ctx, t.From); err != nil {
			return nil, fmt.Errorf("reconcile: reading %s: %w", t.From, err)
		}
	}
	return []byte(t.Value(strings.TrimSpace(string(v)))), nil
}

func boolInt(b bool) int {
	if b {
		return 1
	}
	return 0
}

// isOwnedQuadlet reports whether Roostack manages a file in the Quadlet dir.
// A .build file is Caddy's image build from before Caddy's image was
// published (SPEC.md §6.5): Roostack writes none now, so an upgraded lab's
// is removed.
func isOwnedQuadlet(name string) bool {
	return strings.HasPrefix(name, "roostack-") &&
		(strings.HasSuffix(name, ".container") || strings.HasSuffix(name, ".network") || strings.HasSuffix(name, ".image") ||
			strings.HasSuffix(name, ".build"))
}

// sliceProps are the settings in a slice's [Slice] section, with
// MemoryHigh=infinity when it has none, so that a limit taken away goes.
func sliceProps(content string) []string {
	var props []string
	in, high := false, false
	for _, line := range strings.Split(content, "\n") {
		line = strings.TrimSpace(line)
		switch {
		case strings.HasPrefix(line, "["):
			in = line == "[Slice]"
		case in && strings.Contains(line, "="):
			props = append(props, line)
			high = high || strings.HasPrefix(line, "MemoryHigh=")
		}
	}
	if !high {
		props = append(props, "MemoryHigh=infinity")
	}
	return props
}

// isOwnedSlice is a slice Roostack writes (generate/slices.go).
func isOwnedSlice(name string) bool {
	return name == generate.RoostackSlice || strings.HasPrefix(name, "roostack-") && strings.HasSuffix(name, ".slice")
}

// isOwnedForwarder is an existing service's or Home Assistant's own unit
// or its drop-in (generate/existing.go, machine.go): each is named after a
// service, and theirs are all named after the built-in packages.
func isOwnedForwarder(name string) bool {
	return (strings.HasPrefix(name, "roostack-"+pkgspec.ExistingName+"-") || strings.HasPrefix(name, "roostack-"+pkgspec.HomeAssistantName+"-")) &&
		(strings.HasSuffix(name, ".socket") || strings.HasSuffix(name, ".service") || strings.HasSuffix(name, ".conf"))
}

// UnitFor maps a Quadlet file name to its systemd service (ASSUMPTIONS A4).
func UnitFor(file string) string {
	if base, ok := strings.CutSuffix(file, ".network"); ok {
		return base + "-network.service"
	}
	if base, ok := strings.CutSuffix(file, ".image"); ok {
		return base + "-image.service"
	}
	if base, ok := strings.CutSuffix(file, ".build"); ok {
		return base + "-build.service"
	}
	return strings.TrimSuffix(file, ".container") + ".service"
}

// readOwned reads the files in dir accepted by owned. A missing dir is empty.
func readOwned(dir string, owned func(string) bool) (map[string]string, error) {
	entries, err := os.ReadDir(dir)
	if errors.Is(err, os.ErrNotExist) {
		return map[string]string{}, nil
	}
	if err != nil {
		return nil, err
	}
	files := map[string]string{}
	for _, e := range entries {
		if e.IsDir() || !owned(e.Name()) {
			continue
		}
		data, err := os.ReadFile(filepath.Join(dir, e.Name()))
		if err != nil {
			return nil, err
		}
		files[e.Name()] = string(data)
	}
	return files, nil
}

// writeAtomic writes a generated file atomically, so readers never see a
// partial file.
func writeAtomic(path, content string) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o750); err != nil {
		return err
	}
	return fsutil.WriteFile(path, []byte(content), 0o644)
}
