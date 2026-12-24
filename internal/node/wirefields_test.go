package node

import (
	"encoding/json"
	"fmt"
	"reflect"
	"testing"
	"time"

	"roostack.cloud/roostack/internal/state"
)

// notSent are the fields of an Assignment that stay on the controller,
// each only for its own server (see their comments).
var notSent = map[string]bool{"ProxyPorts": true, "CaddyFirst": true}

// fill sets every exported field under v to a value of its own, never the
// zero value. A kind it doesn't know fails the test, so that a new one
// isn't skipped.
func fill(t *testing.T, v reflect.Value, path string, n *int) {
	t.Helper()
	*n++
	if v.Type() == reflect.TypeFor[time.Time]() {
		v.Set(reflect.ValueOf(time.Unix(1_700_000_000+int64(*n), 0).UTC()))
		return
	}
	switch v.Kind() {
	case reflect.Bool:
		v.SetBool(true)
	case reflect.String:
		v.SetString(fmt.Sprintf("value-%d", *n))
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64:
		v.SetInt(int64(*n%100 + 1))
	case reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64:
		v.SetUint(uint64(*n%100 + 1))
	case reflect.Float32, reflect.Float64:
		v.SetFloat(float64(*n) + 0.5)
	case reflect.Pointer:
		v.Set(reflect.New(v.Type().Elem()))
		fill(t, v.Elem(), path, n)
	case reflect.Slice:
		v.Set(reflect.MakeSlice(v.Type(), 1, 1))
		fill(t, v.Index(0), path+"[0]", n)
	case reflect.Array:
		for i := range v.Len() {
			fill(t, v.Index(i), fmt.Sprintf("%s[%d]", path, i), n)
		}
	case reflect.Map:
		key, val := reflect.New(v.Type().Key()).Elem(), reflect.New(v.Type().Elem()).Elem()
		fill(t, key, path+" key", n)
		fill(t, val, path+" value", n)
		v.Set(reflect.MakeMap(v.Type()))
		v.SetMapIndex(key, val)
	case reflect.Struct:
		for i := range v.NumField() {
			f := v.Type().Field(i)
			if !f.IsExported() {
				t.Fatalf("%s.%s isn't exported, so it can't be sent", path, f.Name)
			}
			fill(t, v.Field(i), path+"."+f.Name, n)
		}
	default:
		t.Fatalf("%s: this test can't fill a %s yet", path, v.Kind())
	}
}

func asJSON(t *testing.T, v any) string {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// Every field of an assignment, and of its lab-wide settings, reaches the
// other server: one added later and left out of Encode or Decode fails
// here.
func TestAssignmentFieldsSurviveTheWire(t *testing.T) {
	_, _, lab := servers(t)
	svcs := loadVaultwarden(t, lab)
	svcs[0].Stop = &state.Stop{LastBackup: true}
	// As reading an instance file leaves them.
	svcs[0].Instance.Settings, svcs[0].Instance.Updates = nil, "notify"
	for s, i := reflect.ValueOf(svcs[0]), 0; i < s.NumField(); i++ {
		if s.Field(i).IsZero() {
			t.Fatalf("set state.Service's %s here, so that this test covers it", s.Type().Field(i).Name)
		}
	}

	var want Assignment
	n := 0
	v := reflect.ValueOf(&want).Elem()
	for i := range v.NumField() {
		switch name := v.Type().Field(i).Name; name {
		case "Services": // real ones, which Decode checks
			want.Services = svcs
		case "Proxied":
			want.Proxied = []state.Proxied{{Service: svcs[0], Addr: "100.96.0.3"}}
		default:
			fill(t, v.Field(i), name, &n)
		}
	}

	w, err := Encode(lab, want, want.Version)
	if err != nil {
		t.Fatal(err)
	}
	data, err := json.Marshal(w)
	if err != nil {
		t.Fatal(err)
	}
	var back WireAssignment
	if err := json.Unmarshal(data, &back); err != nil {
		t.Fatal(err)
	}
	got, err := Decode(back)
	if err != nil {
		t.Fatal(err)
	}

	same := func(prefix string, want, got reflect.Value) {
		for i := range want.NumField() {
			name := want.Type().Field(i).Name
			if prefix == "" && (notSent[name] || name == "Lab") {
				continue
			}
			a, b := want.Field(i).Interface(), got.Field(i).Interface()
			if name == "Services" || name == "Proxied" {
				// They travel as files, so what's read back is equal in
				// content, not in how it's held.
				a, b = asJSON(t, a), asJSON(t, b)
			}
			if !reflect.DeepEqual(a, b) {
				t.Errorf("%s%s was lost or changed on the way:\nsent     %+v\nreceived %+v", prefix, name, a, b)
			}
		}
	}
	same("", reflect.ValueOf(want), reflect.ValueOf(got))
	same("Lab.", reflect.ValueOf(want.Lab), reflect.ValueOf(got.Lab))
}
