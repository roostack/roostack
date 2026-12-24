package watch

import (
	"cmp"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"go.yaml.in/yaml/v3"

	"roostack.cloud/roostack/internal/pkgspec"
	"roostack.cloud/roostack/internal/registry"
)

// maxTitle is the longest title an advisory may have (registry's check).
const maxTitle = 120

// groupFindings puts strong matches together that are one problem, to be
// drafted once: those that share an ID (one library in many packages, or
// one CVE in OSV's, Debian's and Bitnami's records), and those in one part
// visitors reach, or in one library and being used in attacks, found in the
// same run, since its project fixes them in one release (what's being used
// in attacks apart from what isn't). Each group has its most serious match
// first.
func groupFindings(fs []Finding) [][]Finding {
	var groups [][]Finding
	keys := map[string]int{} // an ID, or a part → its group
	for _, f := range fs {
		ks := f.ids()
		if f.Part != "" {
			ks = append(ks, "part "+f.Part+" "+strconv.FormatBool(f.Exploited))
		} else if f.Purl != "" && f.Exploited {
			lib, _, _ := strings.Cut(f.Purl, "@")
			ks = append(ks, "library "+lib)
		}
		at := -1
		for _, k := range ks {
			i, ok := keys[k]
			switch {
			case !ok || i == at:
			case at < 0:
				at = i
			default: // it joins two groups
				groups[at] = append(groups[at], groups[i]...)
				groups[i] = nil
				for other, g := range keys {
					if g == i {
						keys[other] = at
					}
				}
			}
		}
		if at < 0 {
			at = len(groups)
			groups = append(groups, nil)
		}
		groups[at] = append(groups[at], f)
		for _, k := range ks {
			keys[k] = at
		}
	}
	groups = slices.DeleteFunc(groups, func(g []Finding) bool { return g == nil })
	for _, g := range groups {
		slices.SortStableFunc(g, func(a, b Finding) int {
			if (a.Severity == b.Severity) || (a.Severity != registry.SeverityCritical && b.Severity != registry.SeverityCritical) {
				return cmp.Compare(b.EPSS, a.EPSS)
			}
			return map[bool]int{true: -1, false: 1}[a.Severity == registry.SeverityCritical]
		})
	}
	return groups
}

// draft writes a problem's advisory into the repository and says what its
// pull request will say. The branch is named after the problem, not the
// advisory's number, so a state that was lost doesn't bring back a draft
// someone closed.
func (w *Watcher) draft(g []Finding, now time.Time, taken []string) (Draft, error) {
	id := w.Repo.NextID(now.Year(), taken)
	data, err := AdvisoryFile(g, now)
	if err != nil {
		return Draft{}, err
	}
	path, err := w.Repo.WriteAdvisory(id, data)
	if err != nil {
		return Draft{}, err
	}
	f := g[0]
	d := Draft{Finding: f, Matches: g, Advisory: id, File: path, Branch: "watch/" + f.problemID(), Urgent: slices.ContainsFunc(g, Finding.Urgent)}
	for _, m := range g {
		if _, again := w.State.Drafted[m.ID]; again {
			// Another package has a problem that was drafted before.
			d.Branch += "-" + f.Package
			break
		}
	}
	d.Title = groupTitle(g)
	d.PRTitle = "Advisory " + id + ": " + d.Title
	d.PRBody = prBody(d)
	return d, nil
}

// problemID is the ID a problem is best known by, whichever source it came
// from: its CVE, or the source's own.
func (f Finding) problemID() string {
	if cves := f.CVEs(); len(cves) > 0 {
		return slices.Min(cves)
	}
	return f.ID
}

// groupTitle is a draft's title: its first match's, without a package's
// name when there are several, and how many other problems it's about.
func groupTitle(g []Finding) string {
	f := g[0]
	title := f.Title
	if len(groupPackages(g)) > 1 && f.Problem != "" {
		lib, _, _ := strings.Cut(libName(f.Purl), " ")
		title = nonEmpty(f.Part, lib) + ": " + f.Problem
	}
	if n := len(groupProblems(g)) - 1; n > 0 {
		more := " (and " + strconv.Itoa(n) + " more)"
		title = oneLine(title, maxTitle-len(more)) + more
	}
	return title
}

// groupPackages are a draft's packages, each once, in order.
func groupPackages(g []Finding) []string {
	var out []string
	for _, f := range g {
		out = append(out, f.Package)
	}
	slices.Sort(out)
	return slices.Compact(out)
}

// groupProblems are a draft's problems, each once, as their first match.
func groupProblems(g []Finding) []Finding {
	var out []Finding
	for _, f := range g {
		if !slices.ContainsFunc(out, func(o Finding) bool { return o.problemID() == f.problemID() }) {
			out = append(out, f)
		}
	}
	return out
}

// AdvisoryFile is a problem's matches as an advisory file
// (registry.AdvisoriesDir), headed by a comment saying it's a draft to
// check.
func AdvisoryFile(g []Finding, now time.Time) ([]byte, error) {
	type affected struct {
		Versions []string `yaml:"versions,flow"`
		Fixed    string   `yaml:"fixed,omitempty"`
	}
	f := g[0]
	a := struct {
		Title     string              `yaml:"title"`
		CVEs      []string            `yaml:"cves,omitempty,flow"`
		Severity  string              `yaml:"severity"`
		Exploited bool                `yaml:"exploited"`
		Published string              `yaml:"published"`
		Link      string              `yaml:"link,omitempty"`
		Affects   map[string]affected `yaml:"affects"`
	}{Title: oneLine(groupTitle(g), maxTitle), Severity: f.Severity, Published: now.Format(time.DateOnly), Affects: map[string]affected{}}
	for _, m := range g {
		a.Exploited = a.Exploited || m.Exploited
		for _, c := range m.CVEs() {
			if !slices.Contains(a.CVEs, c) {
				a.CVEs = append(a.CVEs, c)
			}
		}
		aff := a.Affects[m.Package]
		for _, v := range m.Affected {
			if !slices.Contains(aff.Versions, v) {
				aff.Versions = append(aff.Versions, v)
			}
		}
		slices.SortFunc(aff.Versions, pkgspec.CompareVersions)
		aff.Fixed = nonEmpty(m.Fixed, aff.Fixed)
		a.Affects[m.Package] = aff
	}
	if isHTTPS(f.Link) {
		a.Link = f.Link
	}
	body, err := yaml.Marshal(a)
	if err != nil {
		return nil, err
	}
	head := "# Drafted by roostack registry watch on " + now.Format(time.DateOnly) + " from " + f.Source + ".\n" +
		"# Check every line before merging: the title (what it lets someone do), the\n" +
		"# severity in Roostack's meaning, and the versions (docs/RED-BUTTON-PLAN.md §10.1.3).\n"
	return append([]byte(head), body...), nil
}

// oneLine is s on one line, cut to at most n bytes with an ellipsis.
func oneLine(s string, n int) string {
	s = strings.Join(strings.Fields(strings.NewReplacer("<", "‹", ">", "›").Replace(s)), " ")
	if len(s) <= n {
		return s
	}
	cut := n - len("…")
	for cut > 0 && !utf8.RuneStart(s[cut]) {
		cut--
	}
	return strings.TrimSpace(s[:cut]) + "…"
}

// prBody is a draft's pull request: what it is, the evidence, and what to
// check.
func prBody(d Draft) string {
	var b strings.Builder
	fmt.Fprintf(&b, "Drafted by `roostack registry watch` from %s: [%s](%s).\n\n", d.Source, d.ID, d.Link)
	fmt.Fprintf(&b, "**Why now:** %s.\n\n", d.RuleWhy)
	if d.Urgent {
		b.WriteString("**Urgent: critical, and being used in attacks.** Labs that pause for exploited problems (the default) will pause it as soon as this is merged and published.\n\n")
	}
	if problems := groupProblems(d.Matches); len(problems) > 1 {
		b.WriteString("- **Problems:**\n")
		for _, m := range problems {
			fmt.Fprintf(&b, "  - [%s](%s): %s\n", m.problemID(), m.Link, oneLine(nonEmpty(m.Problem, m.Title), 200))
		}
	}
	b.WriteString("- **Packages, with the registry's versions affected:**\n")
	for _, pkg := range groupPackages(d.Matches) {
		var affected, has []string
		fixed, upstream := "", ""
		for _, m := range d.Matches {
			if m.Package != pkg {
				continue
			}
			for _, v := range m.Affected {
				if !slices.Contains(affected, v) {
					affected = append(affected, v)
				}
			}
			if lib := libName(m.Purl); m.Purl != "" && !slices.Contains(has, lib) {
				has = append(has, lib)
			}
			fixed, upstream = nonEmpty(m.Fixed, fixed), nonEmpty(m.FixedUpstream, upstream)
		}
		slices.SortFunc(affected, pkgspec.CompareVersions)
		fmt.Fprintf(&b, "  - `%s`: %s", pkg, code(affected))
		if len(has) > 0 {
			fmt.Fprintf(&b, ", with %s", strings.Join(has, " and "))
		}
		switch {
		case fixed != "":
			fmt.Fprintf(&b, ". Fixed in `%s` (upstream: %s), which the registry has\n", fixed, upstream)
		case upstream != "":
			fmt.Fprintf(&b, ". Fixed upstream in %s: add `fixed:` once the registry has a version with it\n", upstream)
		default:
			b.WriteString(". Nothing fixes it yet\n")
		}
	}
	fmt.Fprintf(&b, "- **Suggested severity:** %s, because %s\n", d.Severity, d.Why)
	if d.Exploited {
		b.WriteString("- **Being used in attacks:** yes\n")
	} else {
		b.WriteString("- **Being used in attacks:** nothing says so yet\n")
	}
	if d.EPSS > 0 {
		fmt.Fprintf(&b, "- **EPSS:** %s%% chance of being exploited in the next 30 days\n", strconv.FormatFloat(d.EPSS*100, 'f', 1, 64))
	}
	var cves []string
	for _, m := range d.Matches {
		cves = append(cves, m.CVEs()...)
	}
	slices.Sort(cves)
	if cves = slices.Compact(cves); len(cves) > 0 {
		fmt.Fprintf(&b, "- **CVEs:** %s\n", strings.Join(cves, ", "))
	}
	b.WriteString("\nBefore merging, check:\n\n" +
		"1. The title says what the problem lets someone do, in plain words.\n" +
		"2. The severity in Roostack's meaning: critical only if anyone on the internet can use it without signing in, " +
		"to run code or read or change data, as Roostack runs the app (its private paths stay private).\n" +
		"3. The versions: every affected registry version, and `fixed` only when the registry has it.\n")
	return b.String()
}

func code(vs []string) string {
	var out []string
	for _, v := range vs {
		out = append(out, "`"+v+"`")
	}
	return strings.Join(out, ", ")
}
