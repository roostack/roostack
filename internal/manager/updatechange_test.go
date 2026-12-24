package manager

import (
	"context"
	"maps"
	"strings"
	"testing"

	"roostack.cloud/roostack/internal/instance"
	"roostack.cloud/roostack/internal/node"
	"roostack.cloud/roostack/internal/pkgspec"
	"roostack.cloud/roostack/internal/registry"
	"roostack.cloud/roostack/internal/state"
)

// duringUpdate is a healthNode that does something as an update starts
// downloading.
type duringUpdate struct {
	*healthNode
	download func()
}

func (d *duringUpdate) Updater() node.Updater { return d }
func (d *duringUpdate) StartUpdate(ctx context.Context, r node.UpdateRequest) (string, error) {
	d.download()
	return d.healthNode.StartUpdate(ctx, r)
}

// What a person changes while an update runs is kept, whether the update
// works or goes back.
func TestChangesDuringAnUpdate(t *testing.T) {
	for _, tt := range []struct {
		name    string
		fails   bool
		version string
	}{{"works", false, "1.99.0-roostack.1"}, {"goes back", true, ""}} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			m, _ := newManager(t)
			ctx := context.Background()
			_, bad := updateSetup(t, m)
			if err := m.Install(ctx, "vaultwarden", InstallRequest{Settings: map[string]string{}}); err != nil {
				t.Fatal(err)
			}
			m.Wait()
			path := state.InstanceFile(m.Lab, "vaultwarden")
			in, _ := instance.Load(path)
			want := in.Version
			offerVersion(t, m, "vaultwarden", in.Version, "1.99.0-roostack.1")
			ix := withdrawIndex(t, m, nil)
			m.RegistryIndex = func() (*registry.Index, error) { return ix, nil }
			if tt.fails {
				*bad = "1.99.0-roostack.1"
			} else {
				want = tt.version
			}
			change := func(f func(*instance.Instance)) {
				m.mu.Lock()
				defer m.mu.Unlock()
				in, err := instance.Load(path)
				if err != nil {
					t.Error(err)
					return
				}
				f(in)
				if err := in.Save(path); err != nil {
					t.Error(err)
				}
			}
			h := m.Node.(*healthNode)
			works, checked := h.healthy, false
			h.healthy = func(v string) bool {
				if !checked && v == "1.99.0-roostack.1" {
					checked = true
					change(func(in *instance.Instance) { in.MemoryLimit = "1.5 GB" })
				}
				return works(v)
			}
			m.Node = &duringUpdate{h, func() { change(func(in *instance.Instance) { in.Title = "Our passwords" }) }}
			if err := m.UpdateService(ctx, "vaultwarden", "1.99.0-roostack.1", "alice", false); err != nil {
				t.Fatal(err)
			}
			waitUpdated(t, m, "vaultwarden")
			in, _ = instance.Load(path)
			if in.Version != want || in.Title != "Our passwords" || in.MemoryLimit != "1.5 GB" {
				t.Errorf("version %s (want %s), title %q, memory %q: %+v", in.Version, want, in.Title, in.MemoryLimit, m.LastUpdate(ctx, "vaultwarden"))
			}
		})
	}
}

// A service moved to another server meanwhile isn't updated.
func TestUpdateOfAServiceMovedMeanwhile(t *testing.T) {
	t.Parallel()
	m, _ := newManager(t)
	ctx := context.Background()
	updateSetup(t, m)
	if err := m.Install(ctx, "vaultwarden", InstallRequest{Settings: map[string]string{}}); err != nil {
		t.Fatal(err)
	}
	m.Wait()
	path := state.InstanceFile(m.Lab, "vaultwarden")
	in, _ := instance.Load(path)
	from := in.Version
	offerVersion(t, m, "vaultwarden", from, "1.99.0-roostack.1")
	ix := withdrawIndex(t, m, nil)
	m.RegistryIndex = func() (*registry.Index, error) { return ix, nil }
	m.Node = &duringUpdate{m.Node.(*healthNode), func() {
		in, _ := instance.Load(path)
		in.Host = "n-0000000009"
		in.Save(path)
	}}
	if err := m.UpdateService(ctx, "vaultwarden", "1.99.0-roostack.1", "alice", false); err != nil {
		t.Fatal(err)
	}
	waitUpdated(t, m, "vaultwarden")
	in, _ = instance.Load(path)
	if rec := m.LastUpdate(ctx, "vaultwarden"); in.Host != "n-0000000009" || in.Version != from || !strings.Contains(rec.Error, "moved to n-0000000009") {
		t.Errorf("host %s, version %s, %+v", in.Host, in.Version, rec)
	}
}

func TestRevertedInstance(t *testing.T) {
	p := &pkgspec.Package{Name: "app", Version: "1-roostack.1",
		Routes:   map[string]*pkgspec.Route{"web": {}, "admin": {}},
		Ports:    map[string]*pkgspec.Port{"ssh": {}},
		Settings: []pkgspec.Setting{{Key: "size", Type: pkgspec.SettingString}, {Key: "old", Type: pkgspec.SettingBool}}}
	before := &instance.Instance{Package: "app", Version: p.Version, Updates: "notify", StartedAnyway: p.Version,
		Routes:   map[string]instance.RouteOverride{"web": {Exposure: "public"}, "admin": {Subdomain: "a"}},
		Ports:    map[string]instance.PortOverride{"ssh": {HostPort: 2222}},
		Settings: map[string]any{"size": "small", "old": true}}
	after := &instance.Instance{Package: "app", Version: "2-roostack.1", Updates: "notify",
		Routes:   map[string]instance.RouteOverride{"web": {Exposure: "public"}},
		Settings: map[string]any{"size": "small"}}
	now := func() *instance.Instance {
		cur := *after
		cur.Updates = "all"
		// Made private meanwhile, and a port given to a new address.
		cur.Routes = map[string]instance.RouteOverride{"web": {Exposure: "private"}, "new": {Port: 20001}}
		cur.Settings = map[string]any{"size": "large", "added": "x"}
		return &cur
	}
	got, lost := revertedInstance(now(), before, after, p)
	if lost != nil {
		t.Fatal(lost)
	}
	if got.Version != before.Version || got.Updates != "all" || got.StartedAnyway != p.Version || len(got.Routes) != 2 || got.Routes["web"].Exposure != "private" ||
		got.Routes["admin"].Subdomain != "a" || got.Ports["ssh"].HostPort != 2222 ||
		!maps.Equal(got.Settings, map[string]any{"size": "large", "old": true}) {
		t.Errorf("back: %+v", got)
	}

	// A setting that doesn't fit the older version: the settings from
	// before, and what else changed is kept.
	cur := now()
	cur.Settings["size"] = 5
	got, lost = revertedInstance(cur, before, after, p)
	if lost == nil || got.Settings["size"] != "small" || got.Routes["web"].Exposure != "private" {
		t.Errorf("a setting that doesn't fit: %v %+v", lost, got)
	}
	// Something else that doesn't fit: the service from before.
	cur = now()
	cur.Libraries = []string{"films"}
	if got, lost = revertedInstance(cur, before, after, p); lost == nil || got != before {
		t.Errorf("nothing fits: %v %+v", lost, got)
	}
}
