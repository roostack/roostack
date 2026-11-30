package config

import (
	"reflect"
	"slices"
	"strings"
	"testing"
)

// Every field of lab.yaml is either the lab's or each server's own. A new
// field fails here until it's put in one list or the other (ServerOwn in
// handover.go, or this test's list of the lab's), so a hand-over never
// moves a server's own setting to another server, or leaves the lab's
// behind.
func TestServerOwnFields(t *testing.T) {
	own := []string{"Paths", "UIPort", "UIBind", "Backup", "Firewall", "Maintenance"}
	lab := []string{"Name", "Domain", "Email", "DNS", "Public", "Mail", "Cloud", "Registry", "Monitoring", "VPN", "DomainItself",
		"Resolver", "OldAddress", "Network"}
	typ := reflect.TypeFor[Lab]()
	full := Lab{}
	v := reflect.ValueOf(&full).Elem()
	for i := range typ.NumField() {
		f := typ.Field(i)
		tag := f.Tag.Get("yaml")
		if tag == "-" || tag == "" {
			continue
		}
		switch {
		case slices.Contains(own, f.Name), slices.Contains(lab, f.Name):
		default:
			t.Errorf("lab.yaml's %s (%s) is neither the lab's nor each server's own: put it in ServerOwn if each server keeps its own, or in this test's list of the lab's",
				f.Name, strings.Split(tag, ",")[0])
		}
		// Set it, to see where it goes.
		fv := v.Field(i)
		switch fv.Kind() {
		case reflect.String:
			fv.SetString("x")
		case reflect.Int:
			fv.SetInt(1)
		case reflect.Pointer:
			fv.Set(reflect.New(fv.Type().Elem()))
		case reflect.Struct:
			for j := range fv.NumField() {
				if sf := fv.Field(j); sf.Kind() == reflect.String && sf.CanSet() {
					sf.SetString("x")
					break
				}
			}
		}
	}
	got := reflect.ValueOf(full.ServerOwn())
	merged := reflect.ValueOf(Lab{}.WithServerOwn(full))
	for _, name := range own {
		if got.FieldByName(name).IsZero() || merged.FieldByName(name).IsZero() {
			t.Errorf("%s isn't kept as the server's own", name)
		}
	}
	for _, name := range lab {
		if !got.FieldByName(name).IsZero() {
			t.Errorf("%s is the lab's, but ServerOwn keeps it", name)
		}
	}
}
