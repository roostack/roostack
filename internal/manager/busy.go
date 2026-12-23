package manager

import (
	"sync"

	"roostack.cloud/roostack/internal/usererr"
)

// One piece of work on a service at a time (SPEC.md §3.2, "One thing at a
// time for a service"): each takes the service before it changes anything,
// and is refused, with what's going on, while something else has it.

// work is what's being done to each service, by its name.
type work struct {
	mu sync.Mutex
	on map[string]string
}

// begin takes a service for a piece of work, or says why it can't: doing
// is what's being done to it, after "is" ("being moved to nuc"). title is
// what people call it. done lets it go, and may be called more than once.
func (m *Manager) begin(name, title, doing string) (done func(), err error) {
	w := &m.work
	w.mu.Lock()
	defer w.mu.Unlock()
	if now, ok := w.on[name]; ok {
		return nil, usererr.New("%s is %s, so try again once that's done.", title, now)
	}
	if w.on == nil {
		w.on = map[string]string{}
	}
	w.on[name] = doing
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
	return m.work.on[name]
}

// restoringIt is what begin is told for a restore.
const restoringIt = "being restored"

// Restoring reports whether a service is being restored.
func (m *Manager) Restoring(name string) bool { return m.Busy(name) == restoringIt }

// BeginLoading takes a service to load the databases of (the controller's
// job after a lab restore), as begin does. ok is false while something else
// has it, which then loads them itself.
func (m *Manager) BeginLoading(name string) (done func(), ok bool) {
	done, err := m.begin(name, name, "having its databases loaded")
	return done, err == nil
}
