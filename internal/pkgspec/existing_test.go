package pkgspec

import (
	"slices"
	"strings"
	"testing"
)

// The built-in package is valid and asks for nothing risky, and no other
// package can take its name.
func TestExisting(t *testing.T) {
	p := Existing()
	if p.Name != ExistingName || len(p.Risks()) != 0 || p.SSO == nil || p.SSO.ForwardAuth == nil {
		t.Errorf("%+v, risks %q", p, p.Risks())
	}
	named := strings.Replace(policyBase, "name: app", "name: "+ExistingName, 1)
	if _, err := Parse([]byte(named)); err == nil || !strings.Contains(err.Error(), "Roostack's own package") {
		t.Errorf("a package with containers took the name: %v", err)
	}
	if !slices.ContainsFunc(p.Policy(), func(s string) bool { return strings.Contains(s, "Roostack's own package") }) {
		t.Error("the registry would take a package of that name")
	}
}
