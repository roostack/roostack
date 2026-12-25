package pkgspec

import (
	"slices"
	"strings"
	"testing"
)

// The built-in package is valid, and no other package can take its name.
func TestHomeAssistant(t *testing.T) {
	p, err := Parse(HomeAssistantFile)
	if err != nil {
		t.Fatal(err)
	}
	if p.Name != HomeAssistantName || p.Contained() || p.IsExisting() || len(p.Risks()) != 0 {
		t.Errorf("%+v, risks %q", p, p.Risks())
	}
	named := strings.Replace(policyBase, "name: app", "name: "+HomeAssistantName, 1)
	if _, err := Parse([]byte(named)); err == nil || !strings.Contains(err.Error(), "Roostack's own package") {
		t.Errorf("a package with containers took the name: %v", err)
	}
	if !slices.ContainsFunc(p.Policy(), func(s string) bool { return strings.Contains(s, "Roostack's own package") }) {
		t.Error("the registry would take a package of that name")
	}
}
