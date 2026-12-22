package pkgspec

import (
	_ "embed"
	"sync"
)

// Existing services (SPEC.md §8.6): something already running on the home
// network, such as a NAS's pages or an app on another computer, that
// Roostack gives a web address but doesn't run.

// ExistingName is the built-in package behind every existing service. No
// other package can have the name.
const ExistingName = "existing"

// ExistingFile is the built-in package, as written.
//
//go:embed existing.yaml
var ExistingFile []byte

var existing = sync.OnceValue(func() *Package {
	p, err := Parse(ExistingFile)
	if err != nil {
		panic("pkgspec: existing.yaml: " + err.Error())
	}
	return p
})

// Existing is the built-in package behind every existing service.
func Existing() *Package { return existing().Clone() }

// IsExisting says whether this is the built-in package for existing
// services: it has no containers, and its route leads to a forwarder
// (generate's existing.go).
func (p *Package) IsExisting() bool { return p.Name == ExistingName }

// validateExisting holds a package with the built-in one's name to what
// that is: one route with an optional wall, and nothing that runs.
func (p *Package) validateExisting(v *validator) {
	if len(p.Containers)+len(p.Storage)+len(p.Databases)+len(p.Ports)+len(p.Hooks)+len(p.Settings)+len(p.ConfigFiles)+len(p.Shown) > 0 ||
		len(p.Routes) != 1 || p.Mail != nil {
		v.addf("name: %q is Roostack's own package for existing services, so give this one another name", ExistingName)
	}
}
