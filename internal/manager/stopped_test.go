package manager

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"roostack.cloud/roostack/internal/backup/restictest"
	"roostack.cloud/roostack/internal/instance"
	"roostack.cloud/roostack/internal/node"
	"roostack.cloud/roostack/internal/parked"
	"roostack.cloud/roostack/internal/state"
	"roostack.cloud/roostack/internal/testwait"
	"roostack.cloud/roostack/internal/usererr"
)

// parkingServer is a movingServer that can keep a service stopped.
type parkingServer struct {
	*movingServer
	stopped map[string]parked.Service
	// unparkErr makes letting a service start fail, as when the server
	// can't be reached.
	unparkErr error
	// onPark runs as the service stops.
	onPark func()
}

func newParking(m *movingServer) *parkingServer {
	return &parkingServer{movingServer: m, stopped: map[string]parked.Service{}}
}

func (p *parkingServer) Mover() node.Mover { return p }
func (p *parkingServer) Park(_ context.Context, s parked.Service) error {
	p.mu.Lock()
	s.Lab, s.Since = true, time.Now()
	if s.Stage == "" {
		s.Stage = parked.Copying
	}
	p.stopped[s.Service] = s
	p.mu.Unlock()
	if p.onPark != nil {
		p.onPark()
	}
	return p.did("park")
}
func (p *parkingServer) ParkStage(_ context.Context, name string, stage parked.Stage) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	s := p.stopped[name]
	s.Stage = stage
	p.stopped[name] = s
	return nil
}
func (p *parkingServer) Unpark(_ context.Context, name string, start bool) error {
	p.mu.Lock()
	err := p.unparkErr
	if err == nil {
		delete(p.stopped, name)
	}
	p.mu.Unlock()
	if err != nil {
		return err
	}
	if start {
		return p.did("unpark and start")
	}
	return p.did("unpark")
}
func (p *parkingServer) Parked(context.Context) ([]parked.Service, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	var out []parked.Service
	for _, s := range p.stopped {
		out = append(out, s)
	}
	return out, nil
}

func (p *parkingServer) logged() []string {
	p.mu.Lock()
	defer p.mu.Unlock()
	return slices.Clone(p.log)
}

func setUpParking(t *testing.T) (*Manager, *parkingServer, *parkingServer) {
	t.Helper()
	m, a, b := setUpMove(t)
	m.Settings = &memKV{m: map[string]string{}}
	m.waits.applyWait = 5 * time.Second
	home, vps := newParking(a), newParking(b)
	m.Others = func() []RemoteServer { return []RemoteServer{home, vps} }
	return m, home, vps
}

func forgejoNow(t *testing.T, m *Manager) *instance.Instance {
	t.Helper()
	in, err := instance.Load(state.InstanceFile(m.Lab, "forgejo"))
	if err != nil {
		t.Fatal(err)
	}
	return in
}

// A move whose controller or server restarted halfway: the service starts
// again where it was, and Needs attention says so.
func TestMoveCutShort(t *testing.T) {
	m, home, _ := setUpParking(t)
	ctx := context.Background()
	home.stopped["forgejo"] = parked.Service{Service: "forgejo", Kind: parked.Move, Stage: parked.Copying, Lab: true, Since: time.Now()}

	// The server doesn't let it start yet: said, and tried again.
	home.unparkErr = errors.New("disk full")
	m.settleStopped(ctx)
	if c := m.CutShorts(ctx)["forgejo"]; c.Problem != "disk full" || c.ServerName != "home" {
		t.Errorf("while it can't start: %+v", c)
	}
	home.unparkErr = nil

	// Not while a move is under way.
	done, err := m.begin("forgejo", "Forgejo", "being moved to vps")
	if err != nil {
		t.Fatal(err)
	}
	m.settleStopped(ctx)
	if len(home.stopped) != 1 {
		t.Fatal("started in the middle of a move")
	}
	done()

	m.settleStopped(ctx)
	if len(home.stopped) != 0 || !slices.Contains(home.logged(), "unpark and start") {
		t.Errorf("home did %v", home.logged())
	}
	if c, ok := m.CutShorts(ctx)["forgejo"]; !ok || c.Problem != "" || c.Kind != parked.Move {
		t.Errorf("afterwards: %+v", c)
	}
	// Moving it again forgets it.
	if err := m.MoveService(ctx, "forgejo", "n-0000000003", MoveCopy); err != nil {
		t.Fatal(err)
	}
	if l := waitMove(t, m); l.Err != "" {
		t.Fatal(l.Err)
	}
	if len(m.CutShorts(ctx)) != 0 {
		t.Errorf("still said: %+v", m.CutShorts(ctx))
	}
	// home keeps it stopped until it has heard that it moved away.
	if _, ok := home.stopped["forgejo"]; !ok {
		t.Error("the old server could start it before it knows it's gone")
	}
}

// A restore whose controller restarted while its files were being swapped
// is held for the Owner to choose, never started.
func TestRestoreCutShortWhilePlacing(t *testing.T) {
	m, home, _ := setUpParking(t)
	taken := time.Now().Add(-time.Hour).Truncate(time.Second)
	home.stopped["forgejo"] = parked.Service{Service: "forgejo", Kind: parked.Restore, Stage: parked.Placing, Lab: true, Since: time.Now(),
		Backup: "copy:n-0000000002:usb@abc", Taken: taken, Kept: []string{"/srv/forgejo.before-restore-1"}}
	m.settleStopped(context.Background())
	in := forgejoNow(t, m)
	if in.Held == nil || in.Held.Backup != "copy:n-0000000002:usb@abc" || in.Held.Kept != "/srv/forgejo.before-restore-1" || !in.Held.Taken.Equal(taken) {
		t.Fatalf("held: %+v", in.Held)
	}
	if len(home.stopped) != 0 || slices.Contains(home.logged(), "unpark and start") {
		t.Errorf("home did %v", home.logged())
	}
}

// A controller that restarted once the service was placed, with its
// databases still to load, loads them, and holds it if they don't load.
func TestDumpsLeftFromAMove(t *testing.T) {
	for _, fails := range []bool{false, true} {
		m, home, _ := setUpParking(t)
		home.status = node.ApplyStatus{Finished: true, LastRun: time.Now().Add(time.Hour)}
		if fails {
			home.failOn = "load dumps"
		}
		err := m.placeOn("forgejo", "n-0000000002", func(in *instance.Instance) {
			in.DumpsPending = &instance.Restored{Backup: "backup:n-0000000003@abc", Taken: time.Now()}
		})
		if err != nil {
			t.Fatal(err)
		}
		m.settleStopped(context.Background())
		testwait.For(t, 10*time.Second, func() bool { return m.Busy("forgejo") == "" })
		if in := forgejoNow(t, m); in.DumpsPending != nil || (in.Held != nil) != fails {
			t.Errorf("fails %v: waiting %+v, held %+v", fails, in.DumpsPending, in.Held)
		}
		if !slices.Contains(home.logged(), "load dumps") {
			t.Errorf("home did %v", home.logged())
		}
	}
}

// A move that fails after the service stopped lets it start again, and a
// second one can't begin meanwhile.
func TestMoveKeepsStoppedMeanwhile(t *testing.T) {
	m, home, vps := setUpParking(t)
	ctx := context.Background()
	vps.failOn = "commit"
	var busy error
	home.onPark = func() { busy = m.MoveService(ctx, "forgejo", "n-0000000003", MoveCopy) }
	if err := m.MoveService(ctx, "forgejo", "n-0000000003", MoveCopy); err != nil {
		t.Fatal(err)
	}
	if l := waitMove(t, m); l.Err == "" {
		t.Fatal("the move should have failed")
	}
	var fe *usererr.Error
	if !errors.As(busy, &fe) || fe.Msg != "Forgejo is being moved to vps, so try again once that's done." {
		t.Errorf("a second move: %v", busy)
	}
	if len(home.stopped) != 0 || !slices.Contains(home.logged(), "unpark and start") {
		t.Errorf("home did %v", home.logged())
	}
}

// While a service is stopped for a move, applies leave it out, and it
// starts with what changed meanwhile once it may.
func TestApplyLeavesAStoppedServiceOut(t *testing.T) {
	m, _ := newManager(t)
	ctx := context.Background()
	if err := m.Install(ctx, "vaultwarden", InstallRequest{Settings: map[string]string{}}); err != nil {
		t.Fatal(err)
	}
	m.Wait()
	local := m.Node.(*node.Local)
	sd := local.Reconciler.Systemd.(*fakeSystemd)
	const unit = "roostack-vaultwarden-app.service"
	did := func(verb string) bool {
		sd.mu.Lock()
		defer sd.mu.Unlock()
		return slices.ContainsFunc(sd.calls, func(c string) bool { return strings.HasPrefix(c, verb+" ") && strings.Contains(c, unit) })
	}
	forget := func() {
		sd.mu.Lock()
		defer sd.mu.Unlock()
		sd.calls = nil
	}
	forget()
	if err := local.Park(ctx, parked.Service{Service: "vaultwarden", Kind: parked.Move}); err != nil {
		t.Fatal(err)
	}
	marker := filepath.Join(m.Lab.Paths.StateDir, "parked", "vaultwarden.json")
	conf, err := os.ReadFile(filepath.Join(m.Lab.Paths.UserUnitDir(), unit+".d", "roostack-parked.conf"))
	if err != nil || !strings.Contains(string(conf), "ConditionPathExists=!"+marker+"\n") || !did("stop") {
		t.Fatalf("drop-in %q, %v; stopped %v", conf, err, did("stop"))
	}
	forget()
	quadlet := filepath.Join(m.Lab.Paths.QuadletDir(), "roostack-vaultwarden-app.container")
	was, _ := os.ReadFile(quadlet)
	path := state.InstanceFile(m.Lab, "vaultwarden")
	in, _ := instance.Load(path)
	in.Env = []instance.EnvVar{{Container: "app", Name: "EXTRA", Value: "1"}}
	in.Save(path)
	// Its folder is away, as in the middle of a restore.
	dir := filepath.Join(m.Lab.Paths.ServicesDir, "vaultwarden")
	os.Rename(dir, dir+".aside")
	m.ApplyBecause("something else changed")
	m.Wait()
	if st := local.Status(); st.LastErr != nil {
		t.Fatal(st.LastErr)
	}
	if now, _ := os.ReadFile(quadlet); did("start") || did("restart") || string(now) != string(was) {
		t.Errorf("an apply started it: %v", sd.calls)
	}
	if _, err := os.Stat(dir); err == nil {
		t.Error("an apply made its folder again")
	}
	os.Rename(dir+".aside", dir)
	if err := local.Unpark(ctx, "vaultwarden", true); err != nil {
		t.Fatal(err)
	}
	m.Wait()
	if now, _ := os.ReadFile(quadlet); !did("start") || !did("restart") || !strings.Contains(string(now), "EXTRA") {
		t.Errorf("it isn't running as it should now: %v\n%s", sd.calls, now)
	}
	if _, err := os.Stat(marker); err == nil {
		t.Error("still kept stopped")
	}

	// Moved away, or removed: forgotten.
	if err := local.Park(ctx, parked.Service{Service: "vaultwarden", Kind: parked.Move}); err != nil {
		t.Fatal(err)
	}
	if err := m.Remove(ctx, "vaultwarden"); err != nil {
		t.Fatal(err)
	}
	m.Wait()
	if all, _ := local.Parked(ctx); len(all) != 0 {
		t.Errorf("still kept: %+v", all)
	}
}

// A restore in place keeps the service stopped until its files are the
// backup's, then hands that over to its instance: its databases load
// before its app may start, and if they don't, it's held.
func TestRestoreInPlaceHandsOver(t *testing.T) {
	bin := restictest.Bin(t)
	m, home, _ := setUpParking(t)
	ctx := context.Background()
	st := backedUpForgejo(t, m, bin)
	defer st.Close()
	home.status = node.ApplyStatus{Finished: true, LastRun: time.Now().Add(time.Hour)}
	backups, _, err := m.ServiceBackups(ctx, "forgejo")
	if err != nil || len(backups) == 0 {
		t.Fatal(backups, err)
	}
	for _, fails := range []bool{false, true} {
		home.log, home.failOn = nil, ""
		if fails {
			home.failOn = "load dumps"
		}
		if err := m.RestoreService(ctx, "forgejo", backups[0].ID(), "n-0000000002"); err != nil {
			t.Fatal(err)
		}
		if l := waitRestore(t, m); (l.Err != "") != fails {
			t.Fatalf("fails %v: %q\n%s", fails, l.Err, strings.Join(l.Lines, "\n"))
		}
		var steps []string
		for _, s := range home.logged() {
			if s == "park" || s == "commit" || s == "load dumps" || strings.HasPrefix(s, "unpark") || s == "start" {
				steps = append(steps, s)
			}
		}
		want := []string{"park", "commit", "unpark", "load dumps"}
		if fails {
			want = append(want, "unpark") // again, in case it hadn't been
		}
		if !slices.Equal(steps, want) {
			t.Errorf("fails %v: home did %v, want %v", fails, steps, want)
		}
		if in := forgejoNow(t, m); in.DumpsPending != nil || (in.Held != nil) != fails {
			t.Errorf("fails %v: waiting %+v, held %+v", fails, in.DumpsPending, in.Held)
		}
	}

	// Its files can't be put in place, and nothing was swapped: it starts
	// again as it was.
	if err := m.StartHeld(ctx, "forgejo"); err != nil {
		t.Fatal(err)
	}
	home.log, home.failOn = nil, "commit"
	if err := m.RestoreService(ctx, "forgejo", backups[0].ID(), "n-0000000002"); err != nil {
		t.Fatal(err)
	}
	if l := waitRestore(t, m); l.Err != "commit failed" || !slices.Contains(home.logged(), "unpark and start") {
		t.Errorf("%q; home did %v", l.Err, home.logged())
	}
	if in := forgejoNow(t, m); in.Held != nil {
		t.Errorf("held though its data is as it was: %+v", in.Held)
	}
}
