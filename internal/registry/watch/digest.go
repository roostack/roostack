package watch

import (
	"cmp"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"roostack.cloud/roostack/internal/pkgspec"
	"roostack.cloud/roostack/internal/registry"
)

// The digest lists only what needs a maintainer's decision and nothing can
// draft: an app's own advisory that isn't critical but is rated high, or
// doesn't say which versions it affects; one about Roostack's own parts;
// and a problem being used in attacks that's known by a product's name
// only (needsPerson). It's one issue, written again each week, so a match
// stays in it until it's decided: an advisory about it is published, the
// registry's newest version isn't affected any more, or a maintainer
// closes the issue.

// waits says whether a match in the state still belongs in the digest.
func waits(f Finding, repo *Repo, decided time.Time) bool {
	return needsPerson(f) && f.Found.After(decided) && !decidedByAdvisory(f, repo) && !fixedInNewest(f, repo)
}

// decidedByAdvisory says whether an advisory about a match is published,
// one that says it's being used in attacks if it is.
func decidedByAdvisory(f Finding, repo *Repo) bool {
	if repo == nil {
		return false
	}
	for adv, about := range repo.Advisories {
		if (repo.Exploited[adv] || !f.Exploited) && slices.ContainsFunc(f.ids(), func(id string) bool { return slices.Contains(about, id) }) {
			return true
		}
	}
	return false
}

// newestVersion is the registry's newest version of a match's package, or
// "" when it has none.
func newestVersion(f Finding, repo *Repo) string {
	if repo != nil {
		if p := repo.Package(f.Package); p != nil && len(p.Versions) > 0 {
			return p.Versions[len(p.Versions)-1]
		}
	}
	return ""
}

// fixedInNewest says whether the registry's newest version of a match's
// package isn't affected any more: labs that update have the fix.
func fixedInNewest(f Finding, repo *Repo) bool {
	newest := newestVersion(f, repo)
	if newest == "" || slices.Contains(f.Affected, newest) {
		return false
	}
	switch {
	case len(f.Ranges) > 0:
		return !slices.ContainsFunc(f.Ranges, func(r string) bool { return InRange(Upstream(newest), r) })
	case f.FixedUpstream != "":
		return InRange(Upstream(newest), f.FixedUpstream)
	}
	return false
}

// digestGroup is one problem in the digest, with a match for each package.
type digestGroup struct {
	matches []Finding
	newest  []string // the registry's newest version of each match's package
}

func (g *digestGroup) first() Finding { return g.matches[0] }

// rank sorts the most urgent first: being used in attacks, then critical,
// then the likeliest to be exploited.
func (g *digestGroup) rank() (bool, bool, float64) {
	var exploited, critical bool
	var epss float64
	for _, f := range g.matches {
		exploited = exploited || f.Exploited
		critical = critical || f.Severity == registry.SeverityCritical
		epss = max(epss, f.EPSS)
	}
	return exploited, critical, epss
}

// Digest is the digest's markdown, of the matches waiting (State.Pending)
// that still need a decision with the registry as it is now, and those
// matches, for the state to keep; "" when there are none. decided is when the
// digest a maintainer has closed was written (zero: it's open): what was
// found by then is decided.
func Digest(pending []Finding, repo *Repo, now, decided time.Time) (string, []Finding) {
	var keep []Finding
	var groups []*digestGroup
	byID := map[string]*digestGroup{}
	seen := map[string]int{} // problem and package → its match in its group
	for _, f := range pending {
		if !waits(f, repo, decided) {
			continue
		}
		keep = append(keep, f)
		g := byID[f.ID]
		if g == nil {
			g = &digestGroup{}
			byID[f.ID] = g
			groups = append(groups, g)
		}
		// The same problem and package found twice: one line, every version.
		if i, ok := seen[f.ID+" "+f.Package]; ok && f.Package != "" {
			m := &g.matches[i]
			m.Affected = slices.Clone(m.Affected)
			for _, v := range f.Affected {
				if !slices.Contains(m.Affected, v) {
					m.Affected = append(m.Affected, v)
				}
			}
			slices.SortFunc(m.Affected, pkgspec.CompareVersions)
			continue
		}
		seen[f.ID+" "+f.Package] = len(g.matches)
		g.matches = append(g.matches, f)
		g.newest = append(g.newest, newestVersion(f, repo))
	}
	if len(groups) == 0 {
		return "", nil
	}
	slices.SortStableFunc(groups, func(a, b *digestGroup) int {
		ae, ac, ap := a.rank()
		be, bc, bp := b.rank()
		if ae != be {
			return boolFirst(ae)
		}
		if ac != bc {
			return boolFirst(ac)
		}
		return cmp.Compare(bp, ap)
	})

	var b strings.Builder
	fmt.Fprintf(&b, "%s %s a decision, as of %s: write an advisory for any that matters (or ask for one to be drafted). "+
		"An entry will leave this list once an advisory about it is published or the registry's newest version has the fix. "+
		"Close this issue to say the rest need nothing: it will open again when something new does.\n",
		plural(len(groups), "problem", "problems"), map[bool]string{true: "needs", false: "need"}[len(groups) == 1], now.Format(time.DateOnly))
	for _, g := range groups {
		b.WriteString("\n")
		writeGroup(&b, g, repo)
	}
	return b.String(), keep
}

func boolFirst(a bool) int {
	if a {
		return -1
	}
	return 1
}

// writeGroup writes one problem: a line, then one for each package it
// concerns.
func writeGroup(b *strings.Builder, g *digestGroup, repo *Repo) {
	f := g.first()
	title := f.Title
	if len(g.matches) > 1 && repo != nil {
		// The same problem in several packages: the title without the
		// first package's name.
		if p := repo.Package(f.Package); p != nil {
			title = strings.TrimPrefix(title, p.Title+": ")
		}
	}
	fmt.Fprintf(b, "- **[%s](%s)** %s\n", f.ID, f.Link, title)
	for i, m := range g.matches {
		what := m.Concerns
		if m.Package != "" {
			what = "`" + m.Package + "` " + versionsLine(m.Affected, g.newest[i])
		}
		fmt.Fprintf(b, "  - %s, from %s. Suggested severity %s", nonEmpty(what, "unknown"), m.Source, m.Severity)
		if m.Exploited {
			b.WriteString(", being used in attacks")
		}
		if m.EPSS > 0 {
			fmt.Fprintf(b, ", EPSS %s%%", strconv.FormatFloat(m.EPSS*100, 'f', 1, 64))
		}
		fmt.Fprintf(b, ". Not drafted because %s.\n", m.Weak)
	}
}

// versionsLine says which of the registry's versions are affected,
// shortly: the newest affected, and how many older ones.
func versionsLine(affected []string, newest string) string {
	if len(affected) == 0 {
		return "(versions not known)"
	}
	last := affected[len(affected)-1]
	s := "`" + last + "`"
	if last == newest {
		s += " (the newest)"
	}
	if n := len(affected) - 1; n > 0 {
		s += " and " + plural(n, "older version", "older versions")
	}
	return s
}
