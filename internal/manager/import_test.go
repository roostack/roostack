package manager

import (
	"context"
	"maps"
	"slices"
	"testing"
	"time"

	"roostack.cloud/roostack/internal/importer"
	"roostack.cloud/roostack/internal/instance"
	"roostack.cloud/roostack/internal/node"
	"roostack.cloud/roostack/internal/parked"
	"roostack.cloud/roostack/internal/state"
)

// Switching a service to its data can take hours, and someone may change
// its settings meanwhile: the switch, and going back from it, change only
// what's theirs (SPEC.md §8.4).
func TestSwitchKeepsChangesMadeMeanwhile(t *testing.T) {
	m, _ := newManager(t)
	if err := m.Install(t.Context(), "vaultwarden", InstallRequest{Subdomain: "vw"}); err != nil {
		t.Fatal(err)
	}
	m.Wait()
	file := state.InstanceFile(m.Lab, "vaultwarden")
	load := func() *instance.Instance {
		t.Helper()
		in, err := instance.Load(file)
		if err != nil {
			t.Fatal(err)
		}
		return in
	}
	edit := func(change func(in *instance.Instance)) {
		t.Helper()
		in := load()
		change(in)
		if err := in.Save(file); err != nil {
			t.Fatal(err)
		}
	}
	edit(func(in *instance.Instance) { in.AwaitingData = true })
	read := load() // as the switch reads it, before the copy
	edit(func(in *instance.Instance) { in.Title = "Family passwords" })

	v := node.ImportView{}
	v.Plan.Libraries = []importer.Library{{Library: "films", OldTarget: "/movies"}}
	var before, after *instance.Instance
	err := m.changeInstance(read, "switching", func(cur *instance.Instance) *instance.Instance {
		before, after = cur, importedInstance(cur, v)
		return after
	})
	m.Wait()
	if err != nil {
		t.Fatal(err)
	}
	if in := load(); in.AwaitingData || in.Title != "Family passwords" || !slices.Equal(in.Libraries, []string{"films"}) || in.LibraryPaths["films"] != "/movies" {
		t.Errorf("switched: %+v", in)
	}

	// It doesn't answer, and by now its updates and libraries changed too.
	edit(func(in *instance.Instance) {
		in.Updates = "patch"
		in.Libraries = append(in.Libraries, "music")
		in.LibraryPaths["music"] = "/music"
	})
	err = m.changeInstance(after, "going back", func(cur *instance.Instance) *instance.Instance {
		return unimportedInstance(cur, before, after)
	})
	m.Wait()
	if err != nil {
		t.Fatal(err)
	}
	if in := load(); !in.AwaitingData || in.Title != "Family passwords" || in.Updates != "patch" || !slices.Equal(in.Libraries, []string{"music"}) ||
		!maps.Equal(in.LibraryPaths, map[string]string{"music": "/music"}) {
		t.Errorf("gone back: %+v", in)
	}

	// Moved, updated, or removed meanwhile: refused, and left as it is.
	for _, change := range []func(in *instance.Instance){
		func(in *instance.Instance) { in.Host = "nuc" },
		func(in *instance.Instance) { in.Version = "9.9.9" },
	} {
		old := *after
		change(&old)
		if err := m.changeInstance(&old, "switching", func(cur *instance.Instance) *instance.Instance { t.Error("changed"); return cur }); err == nil {
			t.Error("a service changed meanwhile")
		}
	}
}

// switchSteps does a server's steps of a switch, letting the service start
// as node.Local does.
type switchSteps struct {
	node.Imports
	on     *parkingServer
	step   string
	failOn string
}

func (s *switchSteps) SwitchImport(ctx context.Context, service, step string) error {
	s.step = step
	switch step {
	case node.SwitchUndo, node.SwitchStart:
		s.on.Unpark(ctx, service, false)
	}
	return s.on.did("switch: " + step)
}

func (s *switchSteps) Import(context.Context, string) (node.ImportView, error) {
	var v node.ImportView
	v.Step = &node.SwitchStep{Name: s.step}
	if s.step == s.failOn {
		v.Step.Err = "disk full"
	}
	return v, nil
}

type importingServer struct {
	*parkingServer
	x *switchSteps
}

func (s importingServer) Imports() node.Imports { return s.x }

// A switch to the data brought that a restart cut short is undone, unless
// something is being done to the service, and Needs attention says so.
func TestSwitchCutShort(t *testing.T) {
	m, home, vps := setUpParking(t)
	x := &switchSteps{on: home, failOn: node.SwitchUndo}
	m.Others = func() []RemoteServer { return []RemoteServer{importingServer{home, x}, vps} }
	ctx := t.Context()
	home.stopped["forgejo"] = parked.Service{Service: "forgejo", Kind: parked.Import, Stage: parked.Placing, Lab: true, Since: time.Now()}

	done, err := m.begin("forgejo", "Forgejo", switchingIt)
	if err != nil || !m.Switching("forgejo") {
		t.Fatalf("taking it: %v", err)
	}
	m.settleStopped(ctx)
	if len(home.stopped) != 1 {
		t.Fatal("undone in the middle of the switch")
	}
	wantFormError(t, m.MoveService(ctx, "forgejo", "n-0000000003", MoveCopy), "being switched to the data you brought")
	done()

	m.settleStopped(ctx)
	if c := m.CutShorts(ctx)["forgejo"]; c.Problem != "disk full" {
		t.Errorf("while it can't be undone: %+v", c)
	}
	home.stopped["forgejo"] = parked.Service{Service: "forgejo", Kind: parked.Import, Stage: parked.Placing, Lab: true, Since: time.Now()}
	x.failOn = ""
	m.settleStopped(ctx)
	if c, ok := m.CutShorts(ctx)["forgejo"]; !ok || c.Problem != "" || c.Kind != parked.Import {
		t.Errorf("afterwards: %+v", c)
	}
	if log := home.logged(); len(home.stopped) != 0 || !slices.Contains(log, "switch: start") {
		t.Errorf("home did %v", log)
	}
}
