package updates

import (
	"slices"
	"testing"
)

// A pin moves to the newest tag its track allows, or to its tag's new
// digest, and never to another major version.
func TestCheckPins(t *testing.T) {
	const (
		pg = "docker.io/library/postgres"
		my = "docker.io/library/mysql"
		cs = "docker.io/crowdsecurity/crowdsec"
		gl = "docker.io/nicolargo/glances"
	)
	ref := func(repo, tag, d string) string { return repo + ":" + tag + "@" + digest(d) }
	regs := fakeRegs{
		tags: map[string][]string{
			my: {"8.4.11", "8.4.12", "8.5.0", "9.1.0"},
			cs: {"v1.8.1", "v1.9.0", "v2.0.0", "v1.10.0-rc1"},
			gl: {"4.5.9", "5.0.0"},
		},
		digests: map[string]string{
			pg + ":17-alpine": digest("b"), pg + ":18-alpine": digest("c"),
			my + ":8.4.12": digest("b"), cs + ":v1.9.0": digest("b"), gl + ":4.5.9": digest("a"),
		},
	}
	found, skipped := CheckPins([]Pin{
		{"Postgres", ref(pg, "17-alpine", "a"), ""},
		{"MySQL", ref(my, "8.4.11", "a"), "patch"},
		{"CrowdSec", ref(cs, "v1.8.1", "a"), "minor"},
		{"Glances", ref(gl, "4.5.9", "a"), "minor"},
		{"Gone", ref("docker.io/library/gone", "1", "a"), ""},
	}, regs)
	want := []PinUpdate{
		{"Postgres", ref(pg, "17-alpine", "a"), ref(pg, "17-alpine", "b")},
		{"MySQL", ref(my, "8.4.11", "a"), ref(my, "8.4.12", "b")},
		{"CrowdSec", ref(cs, "v1.8.1", "a"), ref(cs, "v1.9.0", "b")},
	}
	if !slices.Equal(found, want) {
		t.Errorf("found %+v", found)
	}
	if len(skipped) != 1 || skipped[0].Package != "Gone" {
		t.Errorf("skipped %+v", skipped)
	}
}
