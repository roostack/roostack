package importer

import (
	"encoding/base64"
	"encoding/hex"
	"errors"
	"maps"
	"slices"
	"strings"

	"roostack.cloud/roostack/internal/pkgspec"
)

// The old app's keys (SPEC.md §8.4, "The old app's keys"): an app encrypts
// or signs some of what's in its data with a key from its settings, so its
// data comes with that key or part of it can't be read. Roostack makes
// such keys itself (a setting with generate: true), so the person may give
// the old one instead.

// Key is a key Roostack makes for the service, which the old app may have
// had a value of its own for.
type Key struct {
	// Setting is the package's setting, Title its title.
	Setting string `json:"setting"`
	Title   string `json:"title"`
	// Env is what the old app called it.
	Env string `json:"env"`
	// Old is the old container that had it, if the old setup says so.
	Old string `json:"old,omitempty"`
	// Encoding is how the old app wrote it (pkgspec.SettingImport).
	Encoding string `json:"encoding,omitempty"`
	// Without is what's lost without it, if the package says.
	Without string `json:"without,omitempty"`
	// Password: it's a password people type (the package shows it to
	// them), so nothing is lost without it.
	Password bool `json:"password,omitempty"`
}

// maxKey is the longest key taken, as an extra variable's value.
const maxKey = 4096

// matchKeys lists the keys the person may bring: those the package says
// how to (import:), and those the old setup had under the very name the
// package's container reads.
func matchKeys(p *pkgspec.Package, matched map[string]*Container) []Key {
	var out []Key
	for _, s := range p.Settings {
		if s.Type != pkgspec.SettingSecret || !s.Generate {
			continue
		}
		k := Key{Setting: s.Key, Title: s.Title, Password: s.Reveal}
		if k.Title == "" {
			k.Title = s.Key
		}
		if s.Import != nil {
			k.Env, k.Encoding, k.Without = s.Import.Env, s.Import.Encoding, s.Import.Without
		}
		for _, cn := range slices.Sorted(maps.Keys(p.Containers)) {
			for _, env := range slices.Sorted(maps.Keys(p.Containers[cn].Secrets)) {
				if p.Containers[cn].Secrets[env] != s.Key || matched[cn] == nil {
					continue
				}
				name := env
				if s.Import != nil {
					name = s.Import.Env
				}
				if v, had := matched[cn].Env[name]; had && v != "" && k.Old == "" {
					k.Env, k.Old = name, matched[cn].Name
				}
			}
		}
		if k.Env != "" {
			out = append(out, k)
		}
	}
	return out
}

// Value is the key as Roostack keeps it, from what the person pasted: the
// old value alone, or its line in a .env file.
func (k Key) Value(pasted string) (string, error) {
	v := strings.TrimSpace(pasted)
	if rest, ok := strings.CutPrefix(strings.TrimPrefix(v, "export "), k.Env+"="); ok {
		v = strings.TrimSpace(rest)
	}
	if n := len(v); n >= 2 && (v[0] == '"' || v[0] == '\'') && v[n-1] == v[0] {
		v = v[1 : n-1]
	}
	switch {
	case v == "" || v == Masked:
		return "", errors.New("it's empty")
	case strings.ContainsAny(v, "\n\r\x00"):
		return "", errors.New("it has a line break in it")
	case len(v) > maxKey:
		return "", errors.New("it's longer than 4 KB")
	}
	var raw []byte
	var err error
	switch k.Encoding {
	case "":
		return v, nil
	case pkgspec.EncodingHex:
		raw, err = hex.DecodeString(v)
	case pkgspec.EncodingBase64:
		raw, err = base64.StdEncoding.DecodeString(strings.TrimPrefix(v, "base64:"))
	default:
		return "", errors.New("Roostack doesn't know how it's written")
	}
	// Roostack's own are 32 bytes, which the package's container expects.
	if err != nil || len(raw) != 32 {
		return "", errors.New(map[string]string{
			pkgspec.EncodingHex:    "it should be 64 characters, each 0 to 9 or a to f",
			pkgspec.EncodingBase64: "it should be 44 characters ending in =, perhaps with base64: before them",
		}[k.Encoding])
	}
	return base64.RawURLEncoding.EncodeToString(raw), nil
}
