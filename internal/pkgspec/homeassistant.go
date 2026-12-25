package pkgspec

import (
	_ "embed"
	"sync"
)

// Home Assistant (SPEC.md §8.7): the one service Roostack runs in a virtual
// machine, from a package built into Roostack.

// HomeAssistantName is that package. No other can have the name.
const HomeAssistantName = "home-assistant"

// MachineStorage is its storage, which holds the machine.
const MachineStorage = "machine"

// HomeAssistantFile is the built-in package, as written.
//
//go:embed homeassistant.yaml
var HomeAssistantFile []byte

var homeAssistant = sync.OnceValue(func() *Package {
	p, err := Parse(HomeAssistantFile)
	if err != nil {
		panic("pkgspec: homeassistant.yaml: " + err.Error())
	}
	return p
})

// HomeAssistant is the built-in package behind Home Assistant.
func HomeAssistant() *Package { return homeAssistant().Clone() }

// IsMachine says whether this is the built-in package that runs in a
// virtual machine: it has no containers, and its route leads to the
// machine (generate's machine.go).
func (p *Package) IsMachine() bool { return p.Name == HomeAssistantName }

// BuiltIn is the file of a package that's part of Roostack, or nil.
func BuiltIn(name string) []byte {
	switch name {
	case ExistingName:
		return ExistingFile
	case HomeAssistantName:
		return HomeAssistantFile
	}
	return nil
}

// Contained says whether the package's app runs in containers, as all but
// the built-in packages' do.
func (p *Package) Contained() bool { return !p.IsExisting() && !p.IsMachine() }

// validateMachine holds a package with the built-in one's name to what
// that is.
func (p *Package) validateMachine(v *validator) {
	if len(p.Containers)+len(p.Databases)+len(p.Ports)+len(p.Hooks)+len(p.Settings)+len(p.ConfigFiles)+len(p.Shown) > 0 ||
		len(p.Routes) != 1 || len(p.Storage) != 1 || p.Storage[MachineStorage] == nil || p.SSO != nil || p.Mail != nil {
		v.addf("name: %q is Roostack's own package for Home Assistant, so give this one another name", HomeAssistantName)
	}
}
