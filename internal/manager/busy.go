package manager

import (
	"cmp"
	"context"
	"slices"
	"sync"
	"time"

	"roostack.cloud/roostack/internal/activity"
	"roostack.cloud/roostack/internal/node"
	"roostack.cloud/roostack/internal/sleep"
	"roostack.cloud/roostack/internal/usererr"
)

// One piece of work on a service at a time (SPEC.md §3.2, "One thing at a
// time for a service"): an update, a move, a restore, a put back, or a
// removal takes the service before it changes anything, and is refused,
// with what's going on, while something else has it. A restart of
// Roostack for its settings waits until nothing is being done (CloseWork).

// work is what's being done to each service.
type work struct {
	mu sync.Mutex
	// on is by the service's name.
	on map[string]doing
	// closed: Roostack is about to restart, so nothing new begins.
	closed bool
}

// doing is a piece of work on a service: what people call the service,
// and what's being done to it, after "is" ("being moved to nuc").
type doing struct{ title, what string }

// begin takes a service for a piece of work (doing's fields), or says why
// it can't. done lets it go, and may be called more than once.
func (m *Manager) begin(name, title, what string) (done func(), err error) {
	w := &m.work
	w.mu.Lock()
	defer w.mu.Unlock()
	now, busy := w.on[name]
	switch {
	case busy:
		return nil, usererr.New("%s is %s, so try again once that's done.", title, now.what)
	case m.Switching(name):
		return nil, usererr.New("%s is being switched to the data you brought, so try again once that's done.", title)
	case w.closed:
		return nil, usererr.New("Roostack is about to restart, so try again in a minute.")
	}
	if w.on == nil {
		w.on = map[string]doing{}
	}
	w.on[name] = doing{title, what}
	return sync.OnceFunc(func() {
		w.mu.Lock()
		defer w.mu.Unlock()
		delete(w.on, name)
	}), nil
}

// Busy is what's being done to a service, as begin has it ("" if nothing).
func (m *Manager) Busy(name string) string {
	m.work.mu.Lock()
	defer m.work.mu.Unlock()
	return m.work.on[name].what
}

// Working is one of the pieces of work going on, for people ("Immich is
// being moved to nuc"; "" if there are none).
func (m *Manager) Working() string {
	m.work.mu.Lock()
	defer m.work.mu.Unlock()
	return m.workingLocked()
}

// workingLocked is Working. Callers hold work.mu.
func (m *Manager) workingLocked() string {
	var all []string
	for _, d := range m.work.on {
		all = append(all, d.title+" is "+d.what)
	}
	// Bringing data in has a list of its own (import.go).
	m.switching.Lock()
	for name := range m.switching.m {
		all = append(all, name+" is being switched to the data you brought")
	}
	m.switching.Unlock()
	if len(all) == 0 {
		return ""
	}
	return slices.Min(all)
}

// CloseWork keeps anything new from beginning if nothing is being done,
// for a restart. Otherwise it changes nothing, and returns what is
// (Working).
func (m *Manager) CloseWork() (working string) {
	m.work.mu.Lock()
	defer m.work.mu.Unlock()
	working = m.workingLocked()
	if working == "" {
		m.work.closed = true
	}
	return working
}

// OpenWork undoes CloseWork: the restart didn't happen.
func (m *Manager) OpenWork() {
	m.work.mu.Lock()
	defer m.work.mu.Unlock()
	m.work.closed = false
}

// What begin is told for a restore, an update, and a put back.
const (
	restoringIt = "being restored"
	updatingIt  = "being updated"
	puttingBack = "having a kept copy of its data put back"
)

// Restoring reports whether a service is being restored.
func (m *Manager) Restoring(name string) bool { return m.Busy(name) == restoringIt }

// BeginLoading takes a service to load the databases of (the controller's
// job after a lab restore), as begin does. ok is false while something else
// has it: they're loaded once that's done (loadLeftDumps).
func (m *Manager) BeginLoading(name string) (done func(), ok bool) {
	done, err := m.begin(name, name, "having its databases loaded")
	return done, err == nil
}

// holdMaintenance has servers, and the controller, keep their own
// maintenance (backups, OS updates, and restarts) waiting while a service
// is stopped for a move or a restore, as an update does on its one server
// (node.Updater). title is the work's, for each server's queue. It waits
// for what they're doing now, for at most limit if that isn't 0. A server
// that can't hold it is said, and doesn't stop the work: a restart in the
// middle is put right afterwards (stopped.go).
//
// The servers are taken in the order of their IDs, so two moves can't each
// wait for what the other holds.
func (m *Manager) holdMaintenance(ctx context.Context, act *activity.Log, title string, limit time.Duration, ids ...string) (release func()) {
	ids = append(slices.Clone(ids), m.Lab.NodeID)
	slices.Sort(ids)
	if limit > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, limit)
		defer cancel()
	}
	var releases []func()
	for _, id := range slices.Compact(ids) {
		up := node.Capability(m.node(id), node.Node.Updater)
		if up == nil || !m.reachable(id) {
			continue
		}
		r, err := m.holdServer(ctx, act, title, id, up)
		if err != nil {
			m.Log.Warn("a server's maintenance isn't waiting for a move or restore", "server", m.nameOf(id), "err", err)
			act.Printf("Continuing without keeping maintenance on %s waiting: %v", m.nameOf(id), err)
			continue
		}
		releases = append(releases, r)
	}
	return func() {
		for _, r := range releases {
			r()
		}
	}
}

// holdServer is holdMaintenance for one server.
func (m *Manager) holdServer(ctx context.Context, act *activity.Log, title, id string, up node.Updater) (release func(), err error) {
	hold, err := up.StartUpdate(ctx, node.UpdateRequest{Title: title})
	if err != nil {
		return nil, err
	}
	every := cmp.Or(m.waits.statusEvery, statusEvery)
	kept, stop := context.WithCancel(context.WithoutCancel(ctx))
	release = func() {
		stop()
		if err := up.FinishUpdate(context.WithoutCancel(ctx), hold); err != nil {
			m.Log.Warn("ending a hold on maintenance", "server", m.nameOf(id), "err", err)
		}
	}
	var failing time.Time
	for said := false; ; {
		st, err := up.UpdateStatus(ctx, hold)
		switch {
		case err != nil && failing.IsZero():
			failing = time.Now()
		case err != nil && time.Since(failing) > time.Minute:
			release()
			return nil, err
		case err == nil:
			failing = time.Time{}
		}
		if err == nil && st.Stage == node.UpdateHeld {
			break
		}
		if !sleep.For(ctx, every) {
			release()
			return nil, ctx.Err()
		}
		if !said && st.Stage == node.UpdateWaiting {
			said = true
			act.Step("Waiting for other maintenance on %s to finish", m.nameOf(id))
		}
	}
	go func() { // a hold nobody asks about ends (node.HoldIdle)
		for sleep.For(kept, time.Minute) {
			up.UpdateStatus(kept, hold)
		}
	}()
	return release, nil
}
