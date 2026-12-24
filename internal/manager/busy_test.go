package manager

import (
	"context"
	"errors"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"roostack.cloud/roostack/internal/activity"
	"roostack.cloud/roostack/internal/instance"
	"roostack.cloud/roostack/internal/node"
	"roostack.cloud/roostack/internal/state"
	"roostack.cloud/roostack/internal/testwait"
	"roostack.cloud/roostack/internal/usererr"
)

// While something is being done to a service, nothing else begins on it,
// whichever way it's asked for, and each says what's going on.
func TestOneThingAtATime(t *testing.T) {
	m, a, b := setUpMove(t)
	ctx := context.Background()
	home := &restoringServer{movingServer: a, restores: &ownRestores{}}
	m.Others = func() []RemoteServer { return []RemoteServer{home, b} }
	change := func(f func(in *instance.Instance)) {
		path := state.InstanceFile(m.Lab, "forgejo")
		in, err := instance.Load(path)
		if err != nil {
			t.Fatal(err)
		}
		f(in)
		if err := in.Save(path); err != nil {
			t.Fatal(err)
		}
	}
	up := &Update{Service: "forgejo", Title: "Forgejo"}
	held := func(in *instance.Instance) {
		in.Held = &instance.Hold{Kept: "/srv/forgejo.before-restore-20261224-030000", KeptByRestore: true}
	}
	works := map[string]struct {
		as func(in *instance.Instance)
		do func() error
	}{
		"update":        {do: func() error { return m.startUpdate(up, updateRun{}) }},
		"move":          {do: func() error { return m.MoveService(ctx, "forgejo", "n-0000000003", MoveCopy) }},
		"move and wait": {do: func() error { return m.MoveServiceWait(ctx, "forgejo", "n-0000000003", MoveCopy) }},
		"restore":       {do: func() error { return m.RestoreService(ctx, "forgejo", "backup:n-0000000002@9a6817f7aaaa", "") }},
		"remove":        {do: func() error { return m.Remove(ctx, "forgejo") }},
		"turn off":      {do: func() error { return m.SetOff(ctx, "forgejo", true, "sam") }},
		"start held":    {as: held, do: func() error { return m.StartHeld(ctx, "forgejo") }},
		"put back held": {as: held, do: func() error { return m.PutBackHeld(ctx, "forgejo") }},
		"remove waiting": {as: func(in *instance.Instance) { in.Waiting = true },
			do: func() error { return m.RemoveWaiting(ctx, "forgejo") }},
	}
	for name, w := range works {
		if w.as != nil {
			change(w.as)
		}
		done, err := m.begin("forgejo", "Forgejo", "being moved to nuc")
		if err != nil {
			t.Fatal(err)
		}
		err = w.do()
		if msg, ok := usererr.Message(err); !ok || !strings.HasSuffix(msg, " is being moved to nuc, so try again once that's done.") {
			t.Errorf("%s: %v", name, err)
		}
		if m.Busy("forgejo") != "being moved to nuc" || m.Updating("forgejo") != nil {
			t.Errorf("%s took it over: %q", name, m.Busy("forgejo"))
		}
		done()
		done() // again changes nothing
		if m.Busy("forgejo") != "" {
			t.Fatalf("%s: still %q", name, m.Busy("forgejo"))
		}
		change(func(in *instance.Instance) { in.Held, in.Waiting = nil, false })
	}
	if len(a.log) != 0 || len(home.restores.restored) != 0 {
		t.Errorf("home did %v and restored %v", a.log, home.restores.restored)
	}

	// One that's refused for another reason lets it go again.
	home.restores.pending = true
	if err := m.RestoreService(ctx, "forgejo", "copy:n-0000000002:nowhere@9a6817f7aaaa", ""); err == nil {
		t.Error("restored from nowhere")
	}
	if m.Busy("forgejo") != "" {
		t.Errorf("a refused restore keeps it: %q", m.Busy("forgejo"))
	}

	// For a restart, nothing new begins once nothing is going on.
	done, _ := m.begin("forgejo", "Forgejo", "being moved to nuc")
	if got := m.CloseWork(); got != "Forgejo is being moved to nuc" {
		t.Errorf("closing: %q", got)
	}
	done()
	if got := m.CloseWork(); got != "" {
		t.Errorf("closing: %q", got)
	}
	var fe *usererr.Error
	if err := m.Remove(ctx, "forgejo"); !errors.As(err, &fe) || fe.Msg != "Roostack is about to restart, so try again in a minute." {
		t.Errorf("about to restart: %v", err)
	}
	m.OpenWork()
	if err := m.Remove(ctx, "forgejo"); err != nil {
		t.Error(err)
	}
}

// holdingServer is a server whose maintenance queue can be held once what
// it's doing (busy) has finished.
type holdingServer struct {
	*movingServer
	order *holdOrder
	busy  bool
}

type holdOrder struct {
	mu   sync.Mutex
	what []string
}

func (o *holdOrder) add(s string) {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.what = append(o.what, s)
}

func (h *holdingServer) Updater() node.Updater { return h }
func (h *holdingServer) Mover() node.Mover     { return h }
func (h *holdingServer) StartUpdate(_ context.Context, req node.UpdateRequest) (string, error) {
	if req.Backup || len(req.Images) > 0 {
		return "", errors.New("only a hold")
	}
	h.order.add("ask " + h.id.Name + ": " + req.Title)
	return h.id.Name, nil
}
func (h *holdingServer) UpdateStatus(context.Context, string) (node.UpdateStatus, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.busy {
		return node.UpdateStatus{Stage: node.UpdateWaiting}, nil
	}
	return node.UpdateStatus{Stage: node.UpdateHeld}, nil
}
func (h *holdingServer) FinishUpdate(context.Context, string) error {
	h.order.add("release " + h.id.Name)
	return nil
}
func (h *holdingServer) CheckHealth(context.Context, string) (node.Health, error) {
	return node.Health{Healthy: true}, nil
}
func (h *holdingServer) StopService(ctx context.Context, name string) error {
	h.order.add("stop on " + h.id.Name)
	return h.movingServer.StopService(ctx, name)
}
func (h *holdingServer) SetAsideData(ctx context.Context, name, why string) ([]string, error) {
	h.order.add("set aside on " + h.id.Name)
	return h.movingServer.SetAsideData(ctx, name, why)
}

// A service is only stopped for a move once both servers' own maintenance
// is waiting, and that goes on once the move has ended.
func TestMoveHoldsMaintenance(t *testing.T) {
	m, a, b := setUpMove(t)
	ctx := context.Background()
	m.waits.statusEvery = time.Millisecond
	m.waits.applyWait = 5 * time.Second
	order := &holdOrder{}
	home, vps := &holdingServer{movingServer: a, order: order}, &holdingServer{movingServer: b, order: order, busy: true}
	m.Others = func() []RemoteServer { return []RemoteServer{vps, home} }
	if err := m.MoveService(ctx, "forgejo", "n-0000000003", MoveCopy); err != nil {
		t.Fatal(err)
	}
	testwait.For(t, 5*time.Second, func() bool {
		l, ok := m.Activity.Latest(activity.Move)
		return ok && strings.Contains(strings.Join(l.Lines, "\n"), "Waiting for other maintenance on vps to finish")
	})
	a.mu.Lock()
	if slices.Contains(a.log, "stop") {
		t.Error("stopped while vps was still busy")
	}
	a.mu.Unlock()
	b.mu.Lock()
	vps.busy = false
	b.mu.Unlock()
	if l := waitMove(t, m); l.Err != "" {
		t.Fatal(l.Err)
	}
	testwait.For(t, 5*time.Second, func() bool { return m.Busy("forgejo") == "" })
	want := []string{"ask home: Moving Forgejo", "ask vps: Moving Forgejo", "stop on home", "set aside on home", "release home", "release vps"}
	if !slices.Equal(order.what, want) {
		t.Errorf("order %q\nwant %q", order.what, want)
	}

	// With a limit, a server that stays busy doesn't keep the service from
	// moving.
	vps.busy = true
	order.what = nil
	release := m.holdMaintenance(ctx, m.Activity.Start(activity.Move, "Moving"), "Moving Forgejo", 50*time.Millisecond, "n-0000000003")
	release()
	if want := []string{"ask vps: Moving Forgejo", "release vps"}; !slices.Equal(order.what, want) {
		t.Errorf("busy too long: %q", order.what)
	}
}
