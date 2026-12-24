// Package parked keeps a service stopped on a server while its data is
// being moved, restored, or brought in (SPEC.md §6.9, "Stopped for a move or a
// restore"): whatever else starts services meanwhile (an apply, a reboot,
// a script of the package's), nothing of it starts, since its folders may
// be half copied or half swapped.
//
// A file for each stopped service in Roostack's state folder,
// parked/<service>.json, says so and why. While it's there, each of the
// service's systemd units has a drop-in with a condition that the file
// isn't, so systemd itself leaves the unit out, before Roostack has even
// started after a reboot. Deleting the file is what lets the service start
// again: the drop-ins without it change nothing.
//
// The units of a service that isn't being moved or restored have no such
// condition, so nothing had to restart when this came in.
package parked

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"time"

	"roostack.cloud/roostack/internal/config"
	"roostack.cloud/roostack/internal/fsutil"
	"roostack.cloud/roostack/internal/instance"
	"roostack.cloud/roostack/internal/usererr"
)

// Kind is what a service is stopped for.
type Kind string

const (
	Move    Kind = "move"
	Restore Kind = "restore"
	PutBack Kind = "put-back" // a kept copy going back in place
	Import  Kind = "import"   // a switch to the data brought in
)

// Stage is how far the work is, for putting things right if it's cut
// short.
type Stage string

const (
	// Copying: the service's folders on this server are as it left them.
	Copying Stage = "copying"
	// Placing: they're being swapped for the backup's.
	Placing Stage = "placing"
	// NotLoaded: they're the backup's, but its databases didn't load. The
	// service stays stopped until the controller holds it
	// (instance.Hold).
	NotLoaded Stage = "not-loaded"
	// Stuck: its data from before couldn't be put back (Error says why).
	Stuck Stage = "stuck"
	// Undone: the work was cut short, and its data from before is back in
	// place. The service is no longer stopped: the controller only has to
	// be told.
	Undone Stage = "undone"
)

// Service is a service stopped for a piece of work.
type Service struct {
	Service string    `json:"service"`
	Kind    Kind      `json:"kind"`
	Stage   Stage     `json:"stage"`
	Since   time.Time `json:"since"`
	// Lab: the lab's controller is doing the work, and puts things right
	// if it's cut short. Otherwise this server is (its own restores).
	Lab bool `json:"lab,omitempty"`
	// PID is the process that's restoring, which names the units its
	// commands run in (systemd.TransientUnit).
	PID int `json:"pid,omitempty"`
	// Units are the systemd units kept from starting.
	Units []string `json:"units,omitempty"`
	// Behind: an apply left the service out meanwhile, so it needs another.
	Behind bool `json:"behind,omitempty"`
	// Backup is the backup being restored, as the controller names it (for
	// the server's own restores, its snapshot), and Taken when it was made.
	Backup string    `json:"backup,omitempty"`
	Taken  time.Time `json:"taken,omitzero"`
	// Kept is where the data from before went, once it's set aside.
	Kept []string `json:"kept,omitempty"`
	// Swaps are the folders the server's own restore swaps.
	Swaps []Swap `json:"swaps,omitempty"`
	// Keys are the secrets swapped with them, by name, never their values.
	Keys  []Swap `json:"keys,omitempty"`
	Error string `json:"error,omitempty"`
}

// Swap is one folder of a service that's swapped for another.
type Swap struct {
	Dir string `json:"dir"`
	// Aside is where what's in it goes, if it was there (Had).
	Aside string `json:"aside"`
	Had   bool   `json:"had"`
	// From is the kept copy that takes its place ("" for a restore, which
	// writes the folder afresh).
	From string `json:"from,omitempty"`
	// Partial is where a half-restored folder goes if the work is undone.
	Partial string `json:"partial,omitempty"`
}

// Store is a server's stopped services.
type Store struct {
	// Dir holds a file for each, and UnitDir is the roostack user's own
	// systemd units'.
	Dir, UnitDir string
	// Reload makes systemd read the drop-ins (daemon-reload).
	Reload func(context.Context) error
}

// New is the store of the server with these folders.
func New(p config.Paths, reload func(context.Context) error) Store {
	return Store{Dir: Dir(p), UnitDir: p.UserUnitDir(), Reload: reload}
}

// Dir is where a server's stopped services are.
func Dir(p config.Paths) string { return filepath.Join(p.StateDir, "parked") }

const (
	ext       = ".json"
	undoneExt = ".undone"
	dropIn    = "roostack-parked.conf"
)

func (s Store) file(service string) string { return filepath.Join(s.Dir, service+ext) }

func (s Store) dropIn(unit string) string { return filepath.Join(s.UnitDir, unit+".d", dropIn) }

// Park keeps a service's units from starting from now on. The caller stops
// them afterwards. If it fails, nothing keeps them.
func (s Store) Park(ctx context.Context, p Service) (err error) {
	if !instance.ValidName(p.Service) {
		return fmt.Errorf("%q isn't a service's name", p.Service)
	}
	if old, ok, err := s.Get(p.Service); err != nil {
		return err
	} else if ok && old.Stage != Copying {
		// Its folders may be half swapped, so nothing else may begin on
		// them, and this mustn't end with the service starting.
		return usererr.New("%s is still stopped after an earlier restore or move that didn't finish%s. Roostack will put it right within a few minutes if it can.",
			p.Service, why(old.Error))
	} else if ok {
		s.Allow(ctx, p.Service, old.Units...)
	}
	defer func() {
		if err != nil {
			s.Clear(context.WithoutCancel(ctx), p.Service)
		}
	}()
	if err := fsutil.RemoveIfThere(filepath.Join(s.Dir, p.Service+undoneExt)); err != nil {
		return err
	}
	for _, u := range p.Units {
		d := s.dropIn(u)
		if err := os.MkdirAll(filepath.Dir(d), 0o755); err != nil {
			return err
		}
		conf := "# Written by Roostack while it moves or restores " + p.Service + ".\n[Unit]\nConditionPathExists=!" + s.file(p.Service) + "\n"
		if err := fsutil.WriteFile(d, []byte(conf), 0o644); err != nil {
			return err
		}
	}
	if err := s.Save(p); err != nil {
		return err
	}
	if err := s.Reload(ctx); err != nil {
		return fmt.Errorf("reloading systemd: %w", err)
	}
	return nil
}

// why is an error for the middle of a sentence.
func why(err string) string {
	if err == "" {
		return ""
	}
	return " (" + err + ")"
}

// Save writes what a stopped service's file says.
func (s Store) Save(p Service) error {
	if err := os.MkdirAll(s.Dir, 0o755); err != nil {
		return err
	}
	return s.write(s.file(p.Service), p)
}

func (s Store) write(path string, p Service) error {
	data, err := json.MarshalIndent(p, "", "  ")
	if err != nil {
		return err
	}
	if err := fsutil.WriteFile(path, append(data, '\n'), 0o644); err != nil {
		return err
	}
	return s.sync()
}

// sync makes sure a power cut can't undo what was just written or deleted:
// a file that came back would undo a restore that had finished.
func (s Store) sync() error {
	d, err := os.Open(s.Dir)
	if err != nil {
		return err
	}
	defer d.Close()
	return d.Sync()
}

// Update changes what a stopped service's file says, if there is one.
func (s Store) Update(service string, change func(*Service)) error {
	p, ok, err := s.Get(service)
	if err != nil || !ok {
		return err
	}
	change(&p)
	return s.Save(p)
}

// Get is a stopped service, and whether it is one. A file that can't be
// read still keeps the service stopped: then Stage is Stuck.
func (s Store) Get(service string) (Service, bool, error) {
	if !instance.ValidName(service) {
		return Service{}, false, nil
	}
	return s.read(s.file(service), service)
}

func (s Store) read(path, service string) (Service, bool, error) {
	data, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return Service{}, false, nil
	}
	if err != nil {
		return Service{}, false, err
	}
	var p Service
	if err := json.Unmarshal(data, &p); err != nil {
		p = Service{Stage: Stuck, Error: fmt.Sprintf("%s can't be read: %v", path, err)}
	}
	p.Service = service
	return p, true, nil
}

// List is every stopped service, and every one whose work was undone
// (Undone), by name.
func (s Store) List() ([]Service, error) {
	entries, err := os.ReadDir(s.Dir)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var out []Service
	for _, e := range entries {
		name, ok := strings.CutSuffix(e.Name(), ext)
		if !ok {
			name, ok = strings.CutSuffix(e.Name(), undoneExt)
		}
		if !ok || !instance.ValidName(name) {
			continue
		}
		p, ok, err := s.read(filepath.Join(s.Dir, e.Name()), name)
		if err != nil {
			return nil, err
		}
		if ok {
			out = append(out, p)
		}
	}
	return out, nil
}

// Allow lets some of a stopped service's units start: its databases, for
// loading them.
func (s Store) Allow(ctx context.Context, service string, units ...string) error {
	for _, u := range units {
		if err := s.removeDropIn(u); err != nil {
			return err
		}
	}
	err := s.Update(service, func(p *Service) {
		p.Units = slices.DeleteFunc(p.Units, func(u string) bool { return slices.Contains(units, u) })
	})
	if err != nil {
		return err
	}
	return s.Reload(ctx)
}

func (s Store) removeDropIn(unit string) error {
	d := s.dropIn(unit)
	err := fsutil.RemoveIfThere(d)
	os.Remove(filepath.Dir(d)) // if nothing else is in it
	return err
}

// Clear lets a service start again, and forgets one whose work was undone.
func (s Store) Clear(ctx context.Context, service string) error {
	p, ok, _ := s.Get(service)
	if err := errors.Join(fsutil.RemoveIfThere(s.file(service)), fsutil.RemoveIfThere(filepath.Join(s.Dir, service+undoneExt))); err != nil {
		return err
	}
	if err := s.sync(); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	if !ok {
		return nil
	}
	// The service can start now, so what's left is only tidying: a drop-in
	// that stays changes nothing, and the next Park replaces it.
	for _, u := range p.Units {
		s.removeDropIn(u)
	}
	s.Reload(ctx)
	return nil
}

// Undo lets a service start again after its work was cut short and undone,
// and leaves that for the controller to be told.
func (s Store) Undo(ctx context.Context, p Service) error {
	p.Stage = Undone
	if err := s.write(filepath.Join(s.Dir, p.Service+undoneExt), p); err != nil {
		return err
	}
	if err := os.Remove(s.file(p.Service)); err != nil {
		return err
	}
	if err := s.sync(); err != nil {
		return err
	}
	for _, u := range p.Units {
		s.removeDropIn(u)
	}
	s.Reload(ctx)
	return nil
}

// Lock says this process is doing the work on a service, until release or
// the process ends, whichever way. It fails if another process is.
func (s Store) Lock(service string) (release func(), err error) {
	if err := os.MkdirAll(s.Dir, 0o755); err != nil {
		return nil, err
	}
	f, err := os.OpenFile(filepath.Join(s.Dir, service+".lock"), os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, err
	}
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		f.Close()
		return nil, fmt.Errorf("another Roostack command is working on %s", service)
	}
	return func() {
		// Closing it isn't enough: a program that's just being started
		// holds it open too, until it runs.
		syscall.Flock(int(f.Fd()), syscall.LOCK_UN)
		f.Close()
	}, nil
}

// SwapBack puts the folders of a swap that was cut short back as they
// were. It can be run again after being cut short itself. The error says
// where what couldn't go back is.
func SwapBack(swaps []Swap) error {
	there := func(p string) bool { _, err := os.Lstat(p); return err == nil }
	var errs []error
	for _, w := range swaps {
		// What took its place, if anything did yet.
		if there(w.Dir) && (there(w.Aside) || !w.Had && w.From != "" && !there(w.From)) {
			to := w.From
			if to == "" {
				to = w.Partial
			}
			if err := os.Rename(w.Dir, to); err != nil {
				errs = append(errs, fmt.Errorf("the previous data is still at %s (moving what replaced it out of the way: %w)", w.Aside, err))
				continue
			}
		}
		if !there(w.Aside) {
			if w.Had && !there(w.Dir) {
				errs = append(errs, fmt.Errorf("the previous data isn't at %s, nor at %s", w.Aside, w.Dir))
			}
			continue // not swapped yet, or back already
		}
		if err := os.Rename(w.Aside, w.Dir); err != nil {
			errs = append(errs, fmt.Errorf("the previous data is still at %s (%w)", w.Aside, err))
		}
	}
	return errors.Join(errs...)
}
