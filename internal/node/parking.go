package node

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"strings"
	"time"

	"roostack.cloud/roostack/internal/parked"
	"roostack.cloud/roostack/internal/reconcile"
	"roostack.cloud/roostack/internal/state"
)

// Keeping a service stopped while the controller moves or restores its
// data (SPEC.md §6.9, "Stopped for a move or a restore"; internal/parked),
// and the applies of this server that happen meanwhile.

// Parker is a server that can keep a service stopped until it's told
// otherwise, whatever else starts services (ParkerOf). StopService only
// stops it: the next apply or a reboot starts it again.
type Parker interface {
	// Park keeps a service from starting, then stops it. It may be both
	// even if this returns an error, so Unpark follows either way.
	Park(ctx context.Context, p parked.Service) error
	// ParkStage says how far the work on a stopped service is.
	ParkStage(ctx context.Context, service string, stage parked.Stage) error
	// Unpark lets a service start again, and starts it if start is set.
	Unpark(ctx context.Context, service string, start bool) error
	// Parked lists the services kept from starting, and those whose work
	// was undone (parked.Undone), which Unpark forgets.
	Parked(ctx context.Context) ([]parked.Service, error)
}

var (
	_ Parker = (*Local)(nil)
	_ Parker = remotePark{}
)

// ParkerOf is a server's Parker, or nil if it can't keep a service
// stopped: its Roostack is from before 2026-12-24, or it can't be reached.
func ParkerOf(m Mover) Parker {
	if r, ok := m.(*Remote); ok {
		if st, err := r.wireStatus(); err != nil || !st.Parks {
			return nil
		}
		return remotePark{r}
	}
	p, _ := m.(Parker)
	return p
}

// parkedStore is this server's stopped services.
func (n *Local) parkedStore() parked.Store {
	return parked.New(n.Lab.Paths, func(ctx context.Context) error { return n.Reconciler.Systemd.DaemonReload(ctx) })
}

// parkApplyWait bounds waiting for an apply that was already running when
// a service was stopped: a download for another service can take long.
const parkApplyWait = 2 * time.Minute

func (n *Local) Park(ctx context.Context, p parked.Service) error {
	out, err := n.output(p.Service)
	if err != nil {
		return err
	}
	p.Lab, p.Units, p.Since = true, out.Units, time.Now()
	if p.Stage == "" {
		p.Stage = parked.Copying
	}
	if err := n.parkedStore().Park(ctx, p); err != nil {
		return err
	}
	return n.stopParked(ctx, p.Service)
}

// stopParked stops a service that's just been kept from starting. An apply
// that was running already may have planned to write its config files, so
// that ends first.
func (n *Local) stopParked(ctx context.Context, service string) error {
	n.mu.Lock()
	running, done := n.status.Running, n.done
	n.mu.Unlock()
	if running {
		select {
		case <-done:
		case <-time.After(parkApplyWait):
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	return n.StopService(ctx, service)
}

func (n *Local) ParkStage(_ context.Context, service string, stage parked.Stage) error {
	return n.parkedStore().Update(service, func(p *parked.Service) { p.Stage = stage })
}

func (n *Local) Unpark(ctx context.Context, service string, start bool) error {
	store := n.parkedStore()
	p, _, err := store.Get(service)
	if err != nil {
		return err
	}
	if err := store.Clear(ctx, service); err != nil {
		return err
	}
	if p.Behind {
		defer n.Reapply(service + " can start again")
	}
	if !start {
		return nil
	}
	if err := n.StartService(ctx, service); err != nil && !errors.Is(err, ErrNotFound) {
		return err
	}
	return nil
}

func (n *Local) Parked(context.Context) ([]parked.Service, error) { return n.parkedStore().List() }

// leaveParked takes the services that are stopped for a move or a restore
// out of what an apply is about to do: their folders and config files here,
// and their units in the plan (leaveOut). It returns those left out.
//
// One whose databases didn't load is the assignment's to keep stopped once
// that says so (instance.Hold), so then it's no longer left out.
func (n *Local) leaveParked(ctx context.Context, services []state.Service, desired *reconcile.Desired) (map[string]bool, error) {
	store := n.parkedStore()
	all, err := store.List()
	if err != nil {
		return nil, err
	}
	out := map[string]bool{}
	for _, p := range all {
		i := slices.IndexFunc(services, func(s state.Service) bool { return s.Name() == p.Service })
		if i < 0 || p.Stage == parked.Undone {
			continue
		}
		if in := services[i].Instance; p.Stage == parked.NotLoaded && in != nil && in.Held != nil {
			if err := store.Clear(ctx, p.Service); err != nil {
				return nil, err
			}
			continue
		}
		if !p.Behind {
			if err := store.Update(p.Service, func(p *parked.Service) { p.Behind = true }); err != nil {
				return nil, err
			}
		}
		out[p.Service] = true
	}
	desired.Services = slices.Clone(desired.Services)
	for i, s := range desired.Services {
		if out[s.Service] {
			c := *s
			c.Dirs, c.ConfigFiles = nil, nil
			desired.Services[i] = &c
		}
	}
	return out, nil
}

// leaveOut takes the services in out from a plan: their units aren't
// started or restarted, and their changed files wait, so the apply that
// follows (Unpark) sees that they changed.
func leaveOut(plan *reconcile.Plan, quadletDir string, out map[string]bool) {
	if len(out) == 0 {
		return
	}
	theirs := func(unit string) bool { return out[plan.ServiceOf[unit]] }
	plan.StartUnits = slices.DeleteFunc(plan.StartUnits, theirs)
	plan.RestartUnits = slices.DeleteFunc(plan.RestartUnits, theirs)
	plan.Write = slices.DeleteFunc(plan.Write, func(f reconcile.FileChange) bool {
		name, ok := strings.CutPrefix(f.Path, quadletDir+"/")
		return ok && theirs(reconcile.UnitFor(name))
	})
	for u := range plan.RestartPulls {
		if theirs(u) {
			delete(plan.RestartPulls, u)
		}
	}
}

// forgetParked forgets the services stopped here for a move or a restore
// that this server no longer runs: they moved away, or were removed.
func (n *Local) forgetParked(ctx context.Context, services []state.Service) error {
	store := n.parkedStore()
	all, err := store.List()
	if err != nil {
		return err
	}
	for _, p := range all {
		if slices.ContainsFunc(services, func(s state.Service) bool { return s.Name() == p.Service }) {
			continue
		}
		if err := store.Clear(ctx, p.Service); err != nil {
			return err
		}
	}
	return nil
}

// Parker on the lab API.

// remotePark is another server's Parker.
type remotePark struct{ r *Remote }

// parkTimeout bounds stopping or starting a service on another server:
// longer than a unit may take to stop.
const parkTimeout = 10 * time.Minute

// stageRequest and unparkRequest are ParkStage's and Unpark's.
type (
	stageRequest  struct{ Stage parked.Stage }
	unparkRequest struct{ Start bool }
)

func (p remotePark) post(ctx context.Context, service, rest string, body any) error {
	data, err := json.Marshal(body)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(ctx, parkTimeout)
	defer cancel()
	return p.r.stream(ctx, http.MethodPost, servicePath(service, rest), bytes.NewReader(data), nil)
}

func (p remotePark) Park(ctx context.Context, s parked.Service) error {
	return p.post(ctx, s.Service, "/park", s)
}

func (p remotePark) ParkStage(ctx context.Context, service string, stage parked.Stage) error {
	return p.post(ctx, service, "/park-stage", stageRequest{stage})
}

func (p remotePark) Unpark(ctx context.Context, service string, start bool) error {
	return p.post(ctx, service, "/unpark", unparkRequest{start})
}

func (p remotePark) Parked(ctx context.Context) ([]parked.Service, error) {
	ctx, cancel := context.WithTimeout(ctx, statusTimeout)
	defer cancel()
	var out []parked.Service
	err := p.r.call(ctx, http.MethodGet, "/v1/parked", nil, &out)
	return out, err
}

// parkRoutes serves Parker on the lab API.
func (s *Server) parkRoutes(handle handleFunc) {
	park := func(pattern string, fn func(r *http.Request, p Parker) (any, error)) {
		handle(pattern, func(r *http.Request) (any, error) {
			p, ok := s.Node.Mover().(Parker)
			if !ok {
				return nil, ErrNotFound
			}
			return fn(r, p)
		})
	}
	park("GET /v1/parked", func(r *http.Request, p Parker) (any, error) { return p.Parked(r.Context()) })
	park("POST /v1/services/{service}/park", func(r *http.Request, p Parker) (any, error) {
		req, err := body[parked.Service](r)
		if err != nil {
			return nil, err
		}
		req.Service = svcOf(r)
		// Finished even if the controller has gone: half stopped is worse.
		return nil, p.Park(context.WithoutCancel(r.Context()), req)
	})
	park("POST /v1/services/{service}/park-stage", func(r *http.Request, p Parker) (any, error) {
		req, err := body[stageRequest](r)
		if err != nil {
			return nil, err
		}
		return nil, p.ParkStage(r.Context(), svcOf(r), req.Stage)
	})
	park("POST /v1/services/{service}/unpark", func(r *http.Request, p Parker) (any, error) {
		req, err := body[unparkRequest](r)
		if err != nil {
			return nil, err
		}
		return nil, p.Unpark(context.WithoutCancel(r.Context()), svcOf(r), req.Start)
	})
}
