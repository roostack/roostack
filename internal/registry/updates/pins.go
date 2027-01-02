package updates

import (
	"fmt"
	"regexp"
	"slices"

	"roostack.cloud/roostack/internal/imagecheck"
	"roostack.cloud/roostack/internal/pkgspec"
)

// Pin is an image Roostack itself pins: a default database's or a system
// part's (internal/generate).
type Pin struct {
	Name string // the Go constant
	Ref  string // name:tag@sha256:…
	// Track is how far a newer tag is looked for, as Rule.Track is: the
	// same major ("minor") or the same major and minor ("patch"). Empty:
	// only for rebuilds of the pinned tag. A pin never moves to another
	// major version by itself.
	Track string
}

// PinUpdate is what a pin could move to.
type PinUpdate struct {
	Name string
	From string
	To   string
}

// pinVersion is the version a tag carries: 4.5.9, v1.8.1, 17-alpine.
var pinVersion = regexp.MustCompile(`\d+(\.\d+)*`)

// CheckPins finds the newer build of each pin, if there is one, and says
// which pins it couldn't decide about.
func CheckPins(pins []Pin, regs Registries) (found []PinUpdate, skipped []Skipped) {
	for _, p := range pins {
		to, err := checkPin(p, regs)
		switch {
		case err != nil:
			skipped = append(skipped, Skipped{p.Name, err.Error()})
		case to != "":
			found = append(found, PinUpdate{p.Name, p.Ref, to})
		}
	}
	return found, skipped
}

func checkPin(p Pin, regs Registries) (string, error) {
	if !slices.Contains([]string{"", "minor", "patch"}, p.Track) {
		return "", fmt.Errorf("%s isn't a track", p.Track)
	}
	ref, err := imagecheck.ParseRef(p.Ref)
	if err != nil {
		return "", err
	}
	img := image{p.Name, ref, p.Ref}
	if p.Track != "" {
		_, changes, err := newVersion([]image{img}, appVersion{version: pinVersion.FindString(ref.Tag), kind: pkgspec.UpdateKind}, Rule{Track: p.Track}, regs)
		if err != nil {
			return "", err
		}
		if len(changes) > 0 {
			return changes[0].To, nil
		}
	}
	d, err := regs.TagDigest(ref.Registry, ref.Repo, ref.Tag)
	if err != nil || d == ref.Digest {
		return "", err
	}
	if err := samePlatforms(regs, img, d); err != nil {
		return "", err
	}
	ref.Digest = d
	return ref.String(), nil
}
