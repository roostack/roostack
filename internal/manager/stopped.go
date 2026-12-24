package manager

import (
	"context"
	"slices"
	"time"

	"roostack.cloud/roostack/internal/instance"
	"roostack.cloud/roostack/internal/node"
	"roostack.cloud/roostack/internal/parked"
	"roostack.cloud/roostack/internal/sleep"
	"roostack.cloud/roostack/internal/state"
	"roostack.cloud/roostack/internal/store"
)

// Work on a service that was cut short (SPEC.md §6.9, "Stopped for a move
// or a restore"): each server keeps a service stopped while its data is
// moved, restored, or brought in (internal/parked), also after it, or the controller,
// has restarted. The controller finds the ones nobody is working on any
// more, and puts each right.

// settleEvery is how often the controller looks.
const settleEvery = time.Minute

// loadAgain is how often it asks the controller's own job to load
// databases that are still waiting.
const loadAgain = 10 * time.Minute

// WatchStopped puts right what a restart cut short, now and every minute,
// until ctx ends: a server may only answer later.
func (m *Manager) WatchStopped(ctx context.Context) {
	for {
		m.settleStopped(ctx)
		if !sleep.For(ctx, settleEvery) {
			return
		}
	}
}

// settleStopped looks once at every server that answers.
func (m *Manager) settleStopped(ctx context.Context) {
	services, err := state.LoadServices(m.Lab)
	if err != nil {
		m.Log.Error("looking for services left stopped", "err", err)
		return
	}
	on := map[string][]state.Service{}
	for _, s := range services {
		host := s.Instance.HostOr(m.Lab.NodeID)
		on[host] = append(on[host], s)
	}
	stuck := map[string]CutShort{}
	servers := []string{m.Lab.NodeID}
	if m.Others != nil {
		for _, r := range m.Others() {
			servers = append(servers, r.Identity().ID)
		}
	}
	for _, id := range servers {
		if !m.reachable(id) {
			continue
		}
		if p := node.ParkerOf(node.Capability(m.node(id), node.Node.Mover)); p != nil {
			m.settleServer(ctx, id, p, on[id], stuck)
		}
		m.loadLeftDumps(ctx, id, on[id])
	}
	m.stuck.Store(&stuck)
}

// settleServer puts right the services left stopped on one server, and
// adds those it can't to stuck.
func (m *Manager) settleServer(ctx context.Context, id string, server node.Parker, services []state.Service, stuck map[string]CutShort) {
	all, err := server.Parked(ctx)
	if err != nil {
		m.Log.Warn("asking which services are stopped", "server", m.nameOf(id), "err", err)
		return
	}
	for _, p := range all {
		i := slices.IndexFunc(services, func(s state.Service) bool { return s.Name() == p.Service })
		if i < 0 {
			continue // it doesn't run there: the server's next apply forgets it
		}
		done, err := m.begin(p.Service, services[i].Title(), "being put right after a restart")
		if err != nil {
			continue // it's being worked on, not left behind
		}
		// Its work may have ended since the server was asked.
		p, in, ok := m.stillStopped(ctx, server, id, p.Service)
		if !ok {
			done()
			continue
		}
		cut := CutShort{Kind: p.Kind, ServerName: m.nameOf(id), At: p.Since}
		if !p.Lab && p.Stage != parked.Undone && p.Kind != "" && p.Stage != parked.Stuck {
			// The server's own restore: it's still running, or the
			// controller hasn't heard how it ended.
			go func() {
				defer done()
				m.watchRestore(p.Service, id, "backup:"+id+"@"+p.Backup, p.Kind == parked.PutBack)
			}()
			continue
		}
		err = m.settle(ctx, server, in, p, cut)
		done()
		if p.Stage == parked.Stuck {
			cut.Problem = p.Error
		} else if err != nil {
			m.Log.Error("putting right a service left stopped", "service", p.Service, "server", cut.ServerName, "err", err)
			cut.Problem = err.Error()
		}
		if cut.Problem != "" {
			stuck[p.Service] = cut
		}
	}
}

// stillStopped is a service left stopped on a server, as it is now, if it
// still runs there.
func (m *Manager) stillStopped(ctx context.Context, server node.Parker, id, name string) (parked.Service, *instance.Instance, bool) {
	in, err := instance.Load(state.InstanceFile(m.Lab, name))
	if err != nil || in.HostOr(m.Lab.NodeID) != id {
		return parked.Service{}, nil, false
	}
	all, err := server.Parked(ctx)
	if err != nil {
		return parked.Service{}, nil, false
	}
	i := slices.IndexFunc(all, func(p parked.Service) bool { return p.Service == name })
	if i < 0 {
		return parked.Service{}, nil, false
	}
	return all[i], in, true
}

// settle puts one service right: what was cut short before it changed the
// service's folders is as if it hadn't begun, so the service starts again;
// one that was swapping them leaves it held for the Owner to choose.
func (m *Manager) settle(ctx context.Context, server node.Parker, in *instance.Instance, p parked.Service, cut CutShort) error {
	switch {
	case p.Stage == parked.Undone:
		if err := m.saveCutShort(ctx, p.Service, cut); err != nil {
			return err
		}
		return server.Unpark(ctx, p.Service, false)
	case !p.Lab:
		return nil // the server puts it right itself, or says why it can't
	case p.Stage == parked.Copying:
		if err := server.Unpark(ctx, p.Service, true); err != nil {
			return err
		}
		return m.saveCutShort(ctx, p.Service, cut)
	case p.Kind == parked.Import:
		// The server knows what it replaced, and lets the service start.
		x, err := m.ImportsOf(p.Service)
		if err != nil {
			return err
		}
		for _, step := range []string{node.SwitchUndo, node.SwitchStart} {
			if _, err := m.runSwitchStep(ctx, x, p.Service, step); err != nil {
				return err
			}
		}
		return m.saveCutShort(ctx, p.Service, cut)
	case in.Held == nil && in.DumpsPending == nil && p.Kind == parked.Restore:
		h := instance.Hold{Backup: p.Backup, Taken: p.Taken, Error: "Roostack restarted while the backup's files were being put in place"}
		if len(p.Kept) > 0 {
			h.Kept = p.Kept[0]
		}
		if err := m.holdService(p.Service, h); err != nil {
			return err
		}
	}
	// The instance keeps the app stopped now, so its databases may start.
	return server.Unpark(ctx, p.Service, false)
}

// loadLeftDumps loads the databases of services put on a server by a move
// or a restore that was cut short before that, or that were turned off
// then (instance.DumpsPending). The controller's own are loaded by a job
// of its own (LoadDumps, cmd/roostack's finishLabRestore), if it has one.
func (m *Manager) loadLeftDumps(ctx context.Context, id string, services []state.Service) {
	if id == m.Lab.NodeID && m.LoadDumps != nil {
		// It loads them at start and as they're turned on, but not one
		// that something else had then.
		if time.Since(m.askedLoad) > loadAgain && slices.ContainsFunc(services, func(s state.Service) bool {
			return s.Instance.DumpsPending != nil && s.Instance.Off == nil && !s.Instance.Waiting && m.Busy(s.Name()) == ""
		}) {
			m.askedLoad = time.Now()
			m.LoadDumps()
		}
		return
	}
	for _, s := range services {
		if s.Instance.DumpsPending == nil || s.Instance.Off != nil || s.Instance.Waiting {
			continue
		}
		done, err := m.begin(s.Name(), s.Title(), "having its databases loaded")
		if err != nil {
			continue
		}
		go func() {
			defer done()
			n := m.node(id)
			if err := m.waitApplied(ctx, n, s.Name(), time.Time{}); err != nil {
				m.Log.Warn("waiting to load databases left from a restore", "service", s.Name(), "err", err)
				return // the next look tries again
			}
			err := n.Mover().LoadDumps(ctx, s.Name())
			if err != nil && !m.reachable(id) {
				return // it says nothing about the databases
			}
			if err := m.DumpsLoaded(s.Name(), err); err != nil {
				m.Log.Error("recording that databases were loaded", "service", s.Name(), "err", err)
			}
		}()
	}
}

// CutShort is a move, restore, or switch to data brought in that a restart cut short, for
// Needs attention.
type CutShort struct {
	Kind       parked.Kind
	ServerName string
	// At is when it began.
	At time.Time
	// Problem is why the service is still stopped; "" once it's as it was
	// before.
	Problem string
}

// cutShortKey is the controller setting that remembers one, until the
// service is moved or restored again or a week has passed (cutShortFor).
func cutShortKey(name string) string { return "cut-short:" + name }

const cutShortFor = 7 * 24 * time.Hour

func (m *Manager) saveCutShort(ctx context.Context, name string, c CutShort) error {
	m.Log.Warn("a restart cut work on a service short, so it's back as it was", "service", name, "work", c.Kind, "server", c.ServerName)
	if m.Settings == nil {
		return nil
	}
	return store.PutJSON(ctx, m.Settings, cutShortKey(name), c)
}

func (m *Manager) forgetCutShort(ctx context.Context, name string) {
	if m.Settings != nil {
		if v, _ := m.Settings.Setting(ctx, cutShortKey(name)); v != "" {
			m.Settings.SetSetting(ctx, cutShortKey(name), "")
		}
	}
}

// CutShorts are the moves and restores a restart cut short, by service.
func (m *Manager) CutShorts(ctx context.Context) map[string]CutShort {
	services, err := state.LoadServices(m.Lab)
	if err != nil {
		return nil
	}
	out := map[string]CutShort{}
	for _, s := range services {
		if stuck := m.stuck.Load(); stuck != nil {
			if c, ok := (*stuck)[s.Name()]; ok && m.Busy(s.Name()) == "" {
				out[s.Name()] = c
				continue
			}
		}
		if m.Settings == nil {
			continue
		}
		c, err := store.GetJSON[*CutShort](ctx, m.Settings, cutShortKey(s.Name()))
		if err == nil && c != nil && time.Since(c.At) < cutShortFor {
			out[s.Name()] = *c
		}
	}
	return out
}
