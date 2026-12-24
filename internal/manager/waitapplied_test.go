package manager

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"roostack.cloud/roostack/internal/node"
	"roostack.cloud/roostack/internal/store"
)

// oneDown is systemd with a service whose units don't start (down is what
// their names contain, "" for none).
type oneDown struct {
	fakeSystemd
	mu   sync.Mutex
	down string
}

func (f *oneDown) set(down string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.down = down
}

func (f *oneDown) Start(ctx context.Context, units ...string) error {
	f.fakeSystemd.Start(ctx, units...)
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, u := range units {
		if f.down != "" && strings.Contains(u, f.down) {
			return errors.New("Job for " + u + " failed")
		}
	}
	return nil
}

// One service that doesn't start doesn't stop the rest of its server's
// apply: another installs and is set up, the firewall is applied, and
// only the service that's down counts as failed for what waits on it.
func TestOneServiceDown(t *testing.T) {
	m, _, kv, ex := newHookManager(t)
	ctx := context.Background()
	sd, fw := &oneDown{down: "vaultwarden"}, &fakeFirewall{}
	n := local(m)
	n.Reconciler.Systemd, n.Firewall = sd, fw
	m.waits.applyWait = 5 * time.Second
	if err := m.Install(ctx, "vaultwarden", InstallRequest{}); err != nil {
		t.Fatal(err)
	}
	m.Wait()
	fw.applied = nil
	since := time.Now()
	if err := m.Install(ctx, "forgejo", forgejoRequest()); err != nil {
		t.Fatal(err)
	}
	if err := m.waitApplied(ctx, n, "forgejo", since); err != nil {
		t.Errorf("waiting for Forgejo, with only Vaultwarden down: %v", err)
	}
	if err := m.waitApplied(ctx, n, "vaultwarden", since); err == nil || !strings.Contains(err.Error(), "roostack-vaultwarden-app.service") {
		t.Errorf("waiting for Vaultwarden: %v", err)
	}
	m.Wait()
	n.WaitHooks()
	if len(fw.applied) == 0 {
		t.Error("the firewall wasn't applied")
	}
	if st := n.InstallStatus(ctx, "forgejo"); !st.Done || len(ex.calls) != 1 {
		t.Errorf("Forgejo's setup: %+v, %d calls", st, len(ex.calls))
	}
	installs, err := store.GetJSON[map[string]*node.InstallProgress](ctx, kv, "installs")
	if err != nil {
		t.Fatal(err)
	}
	if installs["forgejo"] != nil {
		t.Errorf("Forgejo's install isn't finished: %+v", installs["forgejo"])
	}
	if p := installs["vaultwarden"]; p == nil || p.Failed == "" {
		t.Errorf("Vaultwarden's install: %+v, want failed", p)
	}

	// The next apply tries it again, and it's up.
	sd.set("")
	m.Apply()
	m.Wait()
	if st := m.Status(); st.LastErr != nil || len(st.ServiceErrs) != 0 {
		t.Errorf("once it starts: %+v", st)
	}
}

// Setup waits for a service that didn't start, and runs once it has.
func TestSetupWaitsForStart(t *testing.T) {
	m, _, _, ex := newHookManager(t)
	ctx := context.Background()
	sd := &oneDown{down: "forgejo"}
	n := local(m)
	n.Reconciler.Systemd = sd
	if err := m.Install(ctx, "forgejo", forgejoRequest()); err != nil {
		t.Fatal(err)
	}
	m.Wait()
	n.WaitHooks()
	if st := n.InstallStatus(ctx, "forgejo"); !st.Pending || len(ex.calls) != 0 {
		t.Errorf("while it's down: %+v, %d calls", st, len(ex.calls))
	}
	sd.set("")
	m.Apply()
	m.Wait()
	n.WaitHooks()
	if st := n.InstallStatus(ctx, "forgejo"); !st.Done {
		t.Errorf("once it's up: %+v", st)
	}
}

// A server on an older Roostack doesn't say whose an error is, so it
// counts for every service, as before.
func TestWaitAppliedOlderServer(t *testing.T) {
	m, _ := newManager(t)
	m.waits.applyWait = 5 * time.Second
	b := newMoving("n-0000000002", "b")
	b.status = node.ApplyStatus{Finished: true, LastRun: time.Now(), LastErr: errors.New("restarting vaultwarden: exit status 1")}
	if err := m.waitApplied(context.Background(), b, "forgejo", time.Now().Add(-time.Minute)); err == nil {
		t.Error("an error that may be Forgejo's was left out")
	}
}

// Waiting goes by the assignment's version, whatever the server's clock
// says: slow, it's still seen to have applied the change, and fast, an
// apply from before the change doesn't count.
func TestWaitAppliedByVersion(t *testing.T) {
	m, _ := newManager(t)
	m.waits.applyWait = 100 * time.Millisecond
	ctx := context.Background()
	b := newMoving("n-0000000002", "b")
	b.status = node.ApplyStatus{Finished: true, LastRun: time.Now().Add(-time.Hour), Newest: 5, Applied: 5}
	if err := m.waitApplied(ctx, b, "forgejo", time.Now()); err != nil {
		t.Errorf("a slow clock: %v", err)
	}
	b.status = node.ApplyStatus{Finished: true, LastRun: time.Now().Add(time.Hour), Newest: 5, Applied: 4}
	if err := m.waitApplied(ctx, b, "forgejo", time.Now()); err == nil {
		t.Error("a fast clock: the apply before the change was taken for it")
	}
	// An older Roostack doesn't say, so its clock is all there is.
	b.status = node.ApplyStatus{Finished: true, LastRun: time.Now().Add(time.Second), Newest: 5}
	if err := m.waitApplied(ctx, b, "forgejo", time.Now()); err != nil {
		t.Errorf("an older Roostack: %v", err)
	}
}

// heldStart is systemd whose starts each wait to be let through.
type heldStart struct {
	fakeSystemd
	begun, release chan struct{}
}

func (f *heldStart) Start(context.Context, ...string) error {
	f.begun <- struct{}{}
	<-f.release
	return nil
}

// A change that arrives during an apply isn't applied when that one
// finishes, only when the next does.
func TestAppliedIsWhatTheApplyRead(t *testing.T) {
	m, _ := newManager(t)
	sd := &heldStart{begun: make(chan struct{}), release: make(chan struct{})}
	n := local(m)
	n.Reconciler.Systemd = sd
	m.Apply()
	<-sd.begun
	first := n.Status().Newest
	m.Apply()
	second := n.Status().Newest
	if first == 0 || second <= first {
		t.Fatalf("versions %d, then %d", first, second)
	}
	sd.release <- struct{}{}
	<-sd.begun
	if st := n.Status(); st.Applied != first || !st.Running {
		t.Errorf("after the first apply: %+v, want applied %d", st, first)
	}
	sd.release <- struct{}{}
	m.Wait()
	if st := n.Status(); st.Applied != second {
		t.Errorf("after both: applied %d, want %d", st.Applied, second)
	}
	// Applying it again is no new assignment.
	go func() { <-sd.begun; sd.release <- struct{}{} }()
	n.Reapply("testing")
	m.Wait()
	if st := n.Status(); st.Newest != second || st.Applied != second {
		t.Errorf("applied again: %+v, want version %d", st, second)
	}
}
