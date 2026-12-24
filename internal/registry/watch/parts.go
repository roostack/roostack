package watch

import (
	"bytes"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"go.yaml.in/yaml/v3"
)

// PartsFile is the registry's list of the parts of apps that visitors'
// requests reach before anyone has signed in: languages' runtimes, web
// servers, web frameworks, and sign-in libraries. A fresh problem in one
// is drafted before anyone is known to use it (rules.go). It's kept by the
// registry, beside built-with.yaml, so a new part needs no Roostack
// release. Without it, nothing is taken for such a part.
const PartsFile = "watch/parts.yaml"

// Part is one of them.
type Part struct {
	// Name is its name in built-with.yaml, when BuiltWith is set.
	Name  string `yaml:"name"`
	Title string `yaml:"title"`
	// BuiltWith: it only counts in packages whose built_with names it. An
	// image can hold a second Node.js or Go program that no visitor reaches.
	BuiltWith bool `yaml:"built_with"`
	// Purls are the package URLs that show it (as built-with.yaml's: one
	// ending in / or * is a prefix).
	Purls []string `yaml:"purls"`
	// OSV is the package URL to ask OSV about, with the version found:
	// OSV knows nothing by the URL Syft gives a program built from source
	// (pkg:generic/php-cli) or Alpine's packages, but has the same
	// problems under Bitnami's (pkg:bitnami/php).
	OSV string `yaml:"osv"`
}

// readParts reads the registry's list, or nil without one.
func readParts(repo string) ([]Part, error) {
	data, err := os.ReadFile(filepath.Join(repo, PartsFile))
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var list []Part
	dec := yaml.NewDecoder(bytes.NewReader(data))
	dec.KnownFields(true)
	if err := dec.Decode(&list); err != nil {
		return nil, fmt.Errorf("%s: %w", PartsFile, err)
	}
	seen := map[string]bool{}
	for _, p := range list {
		switch {
		case p.Name == "" || p.Title == "" || len(p.Purls) == 0:
			return nil, fmt.Errorf("%s: %q needs a name, a title, and purls", PartsFile, p.Name)
		case seen[p.Name]:
			return nil, fmt.Errorf("%s: %s is listed twice", PartsFile, p.Name)
		}
		seen[p.Name] = true
		for _, u := range slices.Concat(p.Purls, []string{p.OSV}) {
			if u != "" && !strings.HasPrefix(u, "pkg:") {
				return nil, fmt.Errorf("%s: %s: %q isn't a package URL", PartsFile, p.Name, u)
			}
		}
	}
	return list, nil
}

// part is the part a package URL in a package version's image is, or nil.
func (r *Repo) part(pkg, version, purl string) *Part {
	for i := range r.Parts {
		p := &r.Parts[i]
		if !slices.ContainsFunc(p.Purls, func(want string) bool { return purlMatches(want, purl) }) {
			continue
		}
		if !p.BuiltWith {
			return p
		}
		if pk := r.Package(pkg); pk != nil && slices.Contains(pk.Names[version], p.Name) {
			return p
		}
	}
	return nil
}

// ask is the package URL OSV is asked about for one found in an image:
// itself, or the part's own with the version upstream gave it.
func (p *Part) ask(purl string) string {
	if p == nil || p.OSV == "" {
		return purl
	}
	_, version, _ := strings.Cut(purl, "@")
	return p.OSV + "@" + upstreamVersion(version)
}

// upstreamVersion is a version in a package URL without what a
// distribution or a build adds: 1.30.6 for 1.30.6-r0, 1.31.10 for
// 1.31.10-1~trixie, 7.1.5 for 7%3A7.1.5-0%2Bdeb13u1.
func upstreamVersion(v string) string {
	v, _, _ = strings.Cut(v, "?")
	if u, err := url.PathUnescape(v); err == nil {
		v = u
	}
	if _, rest, ok := strings.Cut(v, ":"); ok {
		v = rest
	}
	if i := strings.IndexAny(v, "-+~"); i > 0 {
		v = v[:i]
	}
	return strings.TrimPrefix(v, "v")
}

// distro says whether a package URL is a distribution's package: part of
// an image's base system.
func distro(purl string) bool {
	return strings.HasPrefix(purl, "pkg:deb/") || strings.HasPrefix(purl, "pkg:apk/") || strings.HasPrefix(purl, "pkg:rpm/")
}
