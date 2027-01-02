package pkgspec

import (
	"regexp"
	"slices"
	"strconv"
	"strings"
)

// CompareVersions orders two package versions (<upstream>-roostack.<n>,
// SPEC.md §8.3.5), returning -1, 0 or 1. Runs of digits compare as
// numbers and everything else as text, so 1.10.0 is newer than 1.9.0 and
// revision 10 newer than revision 9. It's for picking a catalog's newest
// version; updates (§7) read the upstream part as semantic versioning.
func CompareVersions(a, b string) int {
	for a != "" && b != "" {
		x, restA := nextRun(a)
		y, restB := nextRun(b)
		if c := compareRun(x, y); c != 0 {
			return c
		}
		a, b = restA, restB
	}
	switch {
	case a == b:
		return 0
	case a == "":
		return -1
	default:
		return 1
	}
}

// nextRun splits off s's first run of digits, or of anything else.
func nextRun(s string) (run, rest string) {
	digits := isDigit(s[0])
	i := 1
	for i < len(s) && isDigit(s[i]) == digits {
		i++
	}
	return s[:i], s[i:]
}

// compareRun compares two runs: numbers by value (without parsing them,
// so any length works), a number before text, and text as text.
func compareRun(x, y string) int {
	dx, dy := isDigit(x[0]), isDigit(y[0])
	switch {
	case dx && dy:
		x, y = strings.TrimLeft(x, "0"), strings.TrimLeft(y, "0")
		if len(x) != len(y) {
			if len(x) < len(y) {
				return -1
			}
			return 1
		}
	case dx:
		return -1
	case dy:
		return 1
	}
	return strings.Compare(x, y)
}

func isDigit(c byte) bool { return '0' <= c && c <= '9' }

// Kinds of update between two package versions (SPEC.md §7, §8.3.5).
const (
	// UpdateRevision is a new definition of the same app version.
	UpdateRevision = "revision"
	UpdatePatch    = "patch"
	UpdateMinor    = "minor"
	UpdateMajor    = "major"
	// UpdateOther is an app version that isn't numbers joined by dots (or
	// goes backwards), so no policy but "all" takes it.
	UpdateOther = "other"
)

// revisionSep separates a package version's upstream part from its
// revision (SPEC.md §8.1).
const revisionSep = "-roostack."

// Upstream is the app's own version in a package version: what comes
// before "-roostack.<revision>" (all of it if there's no revision).
func Upstream(version string) string {
	if i := strings.LastIndex(version, revisionSep); i >= 0 {
		return version[:i]
	}
	return version
}

// UpdateKind says what kind of update going from one package version to a
// newer one is, from the upstream parts: the same is a revision; one to
// four numbers (an optional leading v) compare as major.minor.patch, with
// missing ones as 0 and a fourth (Plex's 1.43.6.11212) as part of the
// patch; anything else is UpdateOther. A package whose versions are dates
// reads them its own way: Package.UpdateKind.
func UpdateKind(from, to string) string {
	a, b := Upstream(from), Upstream(to)
	if a == b {
		return UpdateRevision
	}
	x, ok1 := versionNumbers(a)
	y, ok2 := versionNumbers(b)
	if !ok1 || !ok2 {
		return UpdateOther
	}
	kinds := [4]string{UpdateMajor, UpdateMinor, UpdatePatch, UpdatePatch}
	for i := range x {
		if y[i] != x[i] {
			if y[i] < x[i] {
				return UpdateOther
			}
			return kinds[i]
		}
	}
	return UpdateOther // the same numbers, written another way
}

// versionNumbers reads one to four numbers joined by dots (optionally
// after a v). A leading zero is only how it's written: BookStack's 26.09.3
// is month 9.
func versionNumbers(v string) ([4]int, bool) {
	var out [4]int
	parts := strings.Split(strings.TrimPrefix(v, "v"), ".")
	if len(parts) > len(out) {
		return out, false
	}
	for i, p := range parts {
		n, err := strconv.ParseUint(p, 10, 31)
		if err != nil {
			return out, false
		}
		out[i] = int(n)
	}
	return out, true
}

// VersioningDate is the versioning of an app whose versions are dates
// (Package.Versioning).
const VersioningDate = "date"

// Versionings are the values of versioning:.
var Versionings = []string{VersioningDate}

// dateVersionRe is an app version that's a date: year.month, with up to two
// more numbers (26.12.0, 2026.09.1), or the whole date as one number
// (261223, 20261223).
var dateVersionRe = regexp.MustCompile(`^v?(?:[0-9]{6}|[0-9]{8}|(?:20)?[0-9]{2}\.(?:0?[1-9]|1[0-2])(?:\.[0-9]+){0,2})$`)

// UpdateKind is the kind of update between two versions of this package.
// With versioning: date, a new year or month is a feature release and not a
// major version, as it says when and not how much; a later number of the
// same month is a fix release. A whole date as one number can't say which
// it is, so it's a feature release. Versions that aren't both dates written
// the same way (Memos going from 0.31.0 to 26.10.0) are read as any others.
func (p *Package) UpdateKind(from, to string) string {
	kind := UpdateKind(from, to)
	a, b := Upstream(from), Upstream(to)
	if p.Versioning != VersioningDate || kind != UpdateMajor || !dateVersionRe.MatchString(a) || !dateVersionRe.MatchString(b) {
		return kind
	}
	x, _, _ := strings.Cut(strings.TrimPrefix(a, "v"), ".")
	y, _, _ := strings.Cut(strings.TrimPrefix(b, "v"), ".")
	if len(x) != len(y) {
		return kind
	}
	return UpdateMinor
}

// NotesSince are the package's upgrade notes for versions newer than
// from, oldest first: what to read before updating from it to this
// package's version (SPEC.md §8.3.5).
func (p *Package) NotesSince(from string) []UpgradeNote {
	var out []UpgradeNote
	for _, n := range p.UpgradeNotes {
		if CompareVersions(n.Version, from) > 0 && CompareVersions(n.Version, p.Version) <= 0 {
			out = append(out, n)
		}
	}
	slices.SortStableFunc(out, func(a, b UpgradeNote) int { return CompareVersions(a.Version, b.Version) })
	return out
}
