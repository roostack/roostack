package manager

import (
	"maps"
	"slices"
	"testing"

	"roostack.cloud/roostack/internal/importer"
	"roostack.cloud/roostack/internal/instance"
	"roostack.cloud/roostack/internal/node"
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
