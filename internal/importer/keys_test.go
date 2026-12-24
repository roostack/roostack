package importer

import (
	"encoding/base64"
	"strings"
	"testing"

	"roostack.cloud/roostack/internal/pkgspec"
)

func TestKeyValue(t *testing.T) {
	hexKey := strings.Repeat("0f", 32)
	raw := []byte(strings.Repeat("\x0f", 32))
	want := base64.RawURLEncoding.EncodeToString(raw)
	std := base64.StdEncoding.EncodeToString(raw)
	plain, hexed, b64 := Key{Env: "K"}, Key{Env: "K", Encoding: pkgspec.EncodingHex}, Key{Env: "K", Encoding: pkgspec.EncodingBase64}
	for _, c := range []struct {
		k        Key
		in, want string
	}{
		{plain, "  as it is= ", "as it is="}, {plain, `K="quoted"`, "quoted"}, {plain, "export K=x", "x"}, {plain, "KK=x", "KK=x"},
		{hexed, hexKey, want}, {hexed, "K=" + hexKey, want}, {b64, std, want}, {b64, "base64:" + std, want},
		{plain, "", ""}, {plain, Masked, ""}, {plain, "a\nb", ""}, {plain, strings.Repeat("x", 4097), ""},
		{hexed, hexKey[:62], ""}, {hexed, "not hex", ""}, {b64, "AAAA", ""},
	} {
		got, err := c.k.Value(c.in)
		if got != c.want || (err == nil) != (c.want != "") {
			t.Errorf("%q (%s): %q %v, want %q", c.in, c.k.Encoding, got, err, c.want)
		}
	}
}

// Which keys are offered: one the package names, always; one the old
// container had under the name the package's reads; no others.
func TestMatchKeys(t *testing.T) {
	gen := func(key string, im *pkgspec.SettingImport) pkgspec.Setting {
		return pkgspec.Setting{Key: key, Type: pkgspec.SettingSecret, Generate: true, Import: im}
	}
	p := &pkgspec.Package{Settings: []pkgspec.Setting{
		gen("named", &pkgspec.SettingImport{Env: "SECRET_KEY", Encoding: "hex", Without: "w"}), gen("same", nil), gen("neither", nil),
		{Key: "typed", Type: pkgspec.SettingSecret}},
		Containers: map[string]*pkgspec.Container{"app": {Secrets: map[string]string{"GENERATED": "named", "AUTH": "same", "NOT": "neither", "T": "typed"}}}}
	if got := matchKeys(p, nil); len(got) != 1 || got[0] != (Key{Setting: "named", Title: "named", Env: "SECRET_KEY", Encoding: "hex", Without: "w"}) {
		t.Errorf("without a setup: %+v", got)
	}
	got := matchKeys(p, map[string]*Container{"app": {Name: "old", Env: map[string]string{"SECRET_KEY": Masked, "AUTH": Masked, "GENERATED": "x", "T": "x"}}})
	if len(got) != 2 || got[0].Old != "old" || got[1].Setting != "same" || got[1].Env != "AUTH" || got[1].Old != "old" {
		t.Errorf("with one: %+v", got)
	}
}
