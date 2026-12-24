// Package watch is the service registry's watcher (docs/RED-BUTTON-PLAN.md
// §10.1; SPEC.md §6.16): run every 6 hours by the registry's CI as
// `roostack registry watch`, it reads free sources of security problems,
// matches them to the registry's packages, and drafts advisories for a
// maintainer to approve (rules.go says which). It never publishes
// anything: a draft is a file the CI opens a pull request for, and what
// only a person can judge waits in the digest.
package watch

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"regexp"
	"slices"
	"strings"
	"time"

	"roostack.cloud/roostack/internal/pkgspec"
	"roostack.cloud/roostack/internal/registry"
)

// Finding is a security problem the watcher found that may concern the
// registry.
type Finding struct {
	// ID is what it's tracked by (a GitHub advisory, OSV or CVE ID), and
	// Aliases its other IDs.
	ID      string   `json:"id"`
	Aliases []string `json:"aliases,omitempty"`
	// Source says where it came from, for people.
	Source string `json:"source"`
	Title  string `json:"title"`
	Link   string `json:"link"`
	// Problem is a library's problem as its record sums it up, for a
	// draft about several packages.
	Problem string `json:"problem,omitempty"`
	// Package is the registry's package it concerns ("" for Roostack's
	// own parts, or a match by name only), Affected the registry's
	// versions of it affected (none: not known exactly), and Fixed the
	// registry's first version that fixes it, if there's one yet;
	// FixedUpstream is the fixed version the source names.
	Package       string   `json:"package,omitempty"`
	Affected      []string `json:"affected,omitempty"`
	Fixed         string   `json:"fixed,omitempty"`
	FixedUpstream string   `json:"fixed_upstream,omitempty"`
	// Ranges are the app versions affected, as a GitHub advisory writes
	// them, and Purl the library version an image carries (from OSV): so
	// the digest can tell whether the registry's newest version is still
	// affected, even when it came after the problem was found.
	Ranges []string `json:"ranges,omitempty"`
	Purl   string   `json:"purl,omitempty"`
	// Part is the part visitors reach that it's in (parts.go), if it's in
	// one, and Published when it was published.
	Part      string    `json:"part,omitempty"`
	Published time.Time `json:"published,omitzero"`
	// Unclear: the source doesn't say which versions it affects.
	Unclear bool `json:"unclear,omitempty"`
	// Concerns says what it may concern when it isn't a package version
	// exactly (a built-with name, one of Roostack's parts).
	Concerns string `json:"concerns,omitempty"`
	Signals
	// Severity is the one the watcher suggests (Roostack's own), and Why
	// says why.
	Severity string `json:"severity"`
	Why      string `json:"why"`
	// Rule is the rule it's drafted by (rules.go), and RuleWhy why it
	// meets it. CanWait: it needn't be told before the weekly digest.
	Rule    string `json:"rule,omitempty"`
	RuleWhy string `json:"rule_why,omitempty"`
	CanWait bool   `json:"can_wait,omitempty"`
	// Weak says why it's in the digest rather than drafted.
	Weak string `json:"weak,omitempty"`
	// Found is when the watcher found it.
	Found time.Time `json:"found"`
}

// CVEs are its CVE IDs.
func (f Finding) CVEs() []string {
	var out []string
	for _, id := range append([]string{f.ID}, f.Aliases...) {
		if cveRe.MatchString(id) && !slices.Contains(out, id) {
			out = append(out, id)
		}
	}
	return out
}

// Urgent: critical and being used in attacks, so the maintainers' phones
// hear of it (docs/RED-BUTTON-PLAN.md §10.1.4).
func (f Finding) Urgent() bool { return f.Severity == registry.SeverityCritical && f.Exploited }

var cveRe = regexp.MustCompile(`^CVE-[0-9]{4}-[0-9]{4,}$`)

// State is what the watcher keeps between runs, in the registry
// repository (StateFile), so nothing is drafted twice.
type State struct {
	LastRun time.Time `json:"last_run"`
	// Seen are the problems handled already, by ID, each with what
	// became of it ("drafted 2026-0007", "digest", "doesn't affect it").
	Seen map[string]string `json:"seen"`
	// KEV and VPatches are CISA's list and CrowdSec's rules as last read,
	// to tell what's new.
	KEV      []string `json:"kev"`
	VPatches []string `json:"vpatches"`
	// Pending are the matches in the digest that nobody has decided yet.
	Pending []Finding `json:"pending"`
	// Drafted are the problems drafted, by each of their IDs, and Known the
	// OSV records read and not drafted.
	Drafted map[string]Drafted `json:"drafted,omitempty"`
	Known   map[string]Known   `json:"known,omitempty"`
}

// Drafted is a problem's draft and the packages it named, so that the
// same problem in a package added later is drafted for that one, and whether
// it said that it's being used in attacks.
type Drafted struct {
	Exploited bool     `json:"exploited,omitempty"`
	Advisory  string   `json:"advisory"`
	Packages  []string `json:"packages"`
}

// Known is an OSV record the watcher has read and didn't draft: enough to
// tell, without reading it again, when it should be looked at again
// (it's being used in attacks now, EPSS has risen, or another package has
// it).
type Known struct {
	CVEs     []string `json:"cves,omitempty"`
	Packages []string `json:"packages"`
	// Serious: anyone can use it to run code or read data, so a high EPSS
	// score may matter.
	Serious bool `json:"serious,omitempty"`
}

// StateFile is the watcher's state in the registry repository.
const StateFile = "watch/state.json"

// LoadState reads the state, or an empty one the first time.
func LoadState(path string) (*State, error) {
	st := &State{Seen: map[string]string{}, Drafted: map[string]Drafted{}, Known: map[string]Known{}}
	data, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return st, nil
	}
	if err != nil {
		return nil, err
	}
	if err := json.Unmarshal(data, st); err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	st.init()
	return st, nil
}

// init makes the maps a state from before they were kept lacks.
func (st *State) init() {
	if st.Seen == nil {
		st.Seen = map[string]string{}
	}
	if st.Drafted == nil {
		st.Drafted = map[string]Drafted{}
	}
	if st.Known == nil {
		st.Known = map[string]Known{}
	}
}

// Save writes the state.
func (st *State) Save(path string) error {
	data, err := json.MarshalIndent(st, "", "  ")
	if err != nil {
		return err
	}
	if err := os.MkdirAll(dirOf(path), 0o755); err != nil {
		return err
	}
	return os.WriteFile(path, append(data, '\n'), 0o644)
}

func dirOf(path string) string {
	if i := strings.LastIndex(path, "/"); i >= 0 {
		return path[:i]
	}
	return "."
}

// seen says whether any of ids was handled already.
func (st *State) seen(ids ...string) bool {
	for _, id := range ids {
		if _, ok := st.Seen[id]; ok && id != "" {
			return true
		}
	}
	return false
}

// OwnPart is one of Roostack's own parts, whose problems Roostack releases
// fix: an advisory about it names the affected Roostack releases
// (affects: roostack), the closed level's case (SPEC.md §6.16).
type OwnPart struct{ Repo, Title string }

// OwnParts are Roostack's own parts the watcher reads advisories of.
var OwnParts = []OwnPart{
	{"caddyserver/caddy", "Caddy"},
	{"crowdsecurity/crowdsec", "CrowdSec"},
	{"restic/restic", "restic"},
	{"roostack/roostack", "Roostack"},
}

// Watcher reads the sources and drafts advisories for one registry
// repository.
type Watcher struct {
	Repo  *Repo
	Feeds Feeds
	State *State
	// Since is how far back the first run looks (later runs look back to
	// the run before); a problem published before isn't drafted.
	Since time.Duration
	// MaxOSV caps how many OSV records one run reads.
	MaxOSV int
	Now    func() time.Time
	Log    *slog.Logger
}

// Draft is one problem's advisory, written into the repository, with
// what the registry's CI needs to open its pull request. Finding is its
// most serious match, and Matches are all of them: one for each package,
// and for each of the problems when several in one part came at once.
type Draft struct {
	Finding
	Matches  []Finding `json:"matches"`
	Advisory string    `json:"advisory"`
	File     string    `json:"file"`
	Branch   string    `json:"branch"`
	PRTitle  string    `json:"pr_title"`
	PRBody   string    `json:"pr_body"`
	Urgent   bool      `json:"urgent"`
}

// Result is what a run found: the drafts, what's new for the digest
// (Weak), and which of those can't wait for Monday (Tell).
type Result struct {
	Drafts []Draft   `json:"drafts"`
	Weak   []Finding `json:"weak"`
	Tell   []Finding `json:"tell"`
	Notes  []string  `json:"notes"`
	Ran    time.Time `json:"ran"`
}

// Run reads every source once, drafts what meets a rule (rules.go) into
// the repository, one draft for each problem, adds what only a person can
// judge to the state for the digest, and updates the state (not saved: the
// caller saves it).
func (w *Watcher) Run(ctx context.Context) (*Result, error) {
	now := w.Now()
	w.State.init()
	res := &Result{Ran: now}
	cutoff := w.State.LastRun.Add(-time.Hour)
	if w.State.LastRun.IsZero() {
		cutoff = now.Add(-cmp.Or(w.Since, 30*24*time.Hour))
	}
	note := func(format string, args ...any) {
		res.Notes = append(res.Notes, fmt.Sprintf(format, args...))
	}
	if len(w.Repo.Parts) == 0 {
		note("No %s, so no problem is drafted for being in a part visitors reach", PartsFile)
	}

	kev, err := w.Feeds.KEV(ctx)
	if err != nil {
		note("CISA's list of exploited vulnerabilities couldn't be read: %v", err)
	}
	vpatches, err := w.Feeds.VPatches(ctx)
	if err != nil {
		note("CrowdSec's virtual-patch rules couldn't be read: %v", err)
	}
	exploited := map[string]string{} // CVE → who says it's being used
	for name, v := range vpatches {
		for _, c := range v.CVEs {
			exploited[c] = "CrowdSec has a virtual-patch rule for " + c + " (" + name + "), so an exploit is public."
		}
	}
	for c := range kev {
		exploited[c] = c + " is on CISA's list of exploited vulnerabilities."
	}

	var found []Finding
	// Each package's own advisories, on GitHub.
	for _, p := range w.Repo.Packages {
		if p.Repo == "" {
			if host, repo := ForgeRepo(p.Source); host != "" {
				found = append(found, w.fromForge(ctx, &p, host, repo, cutoff, note)...)
				continue
			}
			note("%s: its source (%s) isn't on GitHub or Codeberg, so its own advisories aren't read", p.Title, nonEmpty(p.Source, "none given"))
			continue
		}
		advs, err := w.Feeds.RepoAdvisories(ctx, p.Repo)
		if err != nil {
			note("%s: %s's advisories couldn't be read: %v", p.Title, p.Repo, err)
			continue
		}
		for _, a := range advs {
			if f, ok := w.fromGHSA(a, &p, cutoff); ok {
				found = append(found, f)
			}
		}
	}
	// Roostack's own parts: a person decides which releases they affect.
	for _, part := range OwnParts {
		advs, err := w.Feeds.RepoAdvisories(ctx, part.Repo)
		if err != nil {
			note("%s: %s's advisories couldn't be read: %v", part.Title, part.Repo, err)
			continue
		}
		for _, a := range advs {
			if f, ok := w.fromGHSA(a, nil, cutoff); ok {
				f.Concerns = part.Title + ", one of Roostack's own parts"
				f.Weak = "it's about " + part.Title + ": if a Roostack release is affected, write the advisory with affects: roostack"
				found = append(found, f)
			}
		}
	}
	// What waits in the digest and is being used in attacks now.
	w.State.Pending = slices.DeleteFunc(w.State.Pending, func(f Finding) bool {
		if f.Exploited || !slices.ContainsFunc(f.CVEs(), func(c string) bool { return exploited[c] != "" }) {
			return false
		}
		f.Why, f.Weak = "", nonEmpty(f.Weak, "it's being used in attacks now")
		found = append(found, f)
		return true
	})
	// Exact library versions in the images' bills of materials, from OSV.
	found = append(found, w.fromBOMs(ctx, exploited, note)...)
	// What's new on CISA's list and in CrowdSec's rules, by name.
	found = append(found, w.newOnLists(kev, vpatches, found)...)

	// Signals, then each match's rule.
	var cves []string
	for _, f := range found {
		cves = append(cves, f.CVEs()...)
	}
	slices.Sort(cves)
	epss, err := w.Feeds.EPSS(ctx, slices.Compact(cves))
	if err != nil {
		note("EPSS couldn't be read: %v", err)
	}
	for i := range found {
		f := &found[i]
		for _, c := range f.CVEs() {
			if says := exploited[c]; says != "" {
				f.Exploited = true
				f.Why = strings.TrimSpace(f.Why + " " + says)
			}
			f.EPSS = max(f.EPSS, epss[c])
		}
		sev, why := SuggestedSeverity(f.Signals)
		f.Severity, f.Why = sev, strings.TrimSpace(why+". "+f.Why)
	}
	slices.SortStableFunc(found, func(a, b Finding) int { return cmp.Compare(b.EPSS, a.EPSS) })

	var strong []Finding
	for _, f := range found {
		rule, why := ruleFor(f, now)
		switch {
		case rule != "" && w.handled(f):
		case rule != "":
			f.Rule, f.RuleWhy = rule, why
			strong = append(strong, f)
		case f.Purl != "":
			// A library's: remembered (fromBOMs), and nobody's told.
		case needsPerson(f):
			if f.Weak == "" {
				f.Weak = "it isn't critical, and nothing says it's being used in attacks"
			}
			res.Weak = append(res.Weak, f)
			w.State.Pending = append(w.State.Pending, f)
			w.mark(f, "digest")
			// Being used in attacks, or critical in one of Roostack's own
			// parts, which nothing drafts.
			if (f.Exploited || f.Package == "" && f.Severity == registry.SeverityCritical) && !f.CanWait {
				res.Tell = append(res.Tell, f)
			}
		default:
			w.mark(f, "low")
		}
	}

	taken := w.State.taken()
	for _, g := range groupFindings(strong) {
		d, err := w.draft(g, now, taken)
		if err != nil {
			return res, err
		}
		taken = append(taken, d.Advisory)
		res.Drafts = append(res.Drafts, d)
		for _, f := range g {
			w.markDrafted(f, d.Advisory)
		}
	}

	if kev != nil {
		w.State.KEV = slices.Sorted(mapKeys(kev))
	}
	if vpatches != nil {
		w.State.VPatches = slices.Sorted(mapKeys(vpatches))
	}
	w.State.LastRun = now
	return res, nil
}

// mark keeps what became of a finding, by each of its IDs.
func (w *Watcher) mark(f Finding, what string) {
	for _, id := range f.ids() {
		w.State.Seen[id] = what
	}
}

// ids are all the IDs a finding is known by.
func (f Finding) ids() []string {
	out := f.CVEs()
	for _, id := range append([]string{f.ID}, f.Aliases...) {
		if id != "" && !slices.Contains(out, id) {
			out = append(out, id)
		}
	}
	return out
}

const draftedPrefix = "drafted "

// markDrafted keeps that a finding was drafted, for its package.
func (w *Watcher) markDrafted(f Finding, advisory string) {
	w.mark(f, draftedPrefix+advisory)
	for _, id := range f.ids() {
		d := w.State.Drafted[id]
		d.Advisory, d.Exploited = advisory, d.Exploited || f.Exploited
		if !slices.Contains(d.Packages, f.Package) {
			d.Packages = append(slices.Clone(d.Packages), f.Package)
		}
		w.State.Drafted[id] = d
		delete(w.State.Known, id)
	}
}

// handled says whether a problem has been drafted or published already for
// a finding's package. A draft from before the state kept its packages
// counts for all of them.
func (w *Watcher) handled(f Finding) bool {
	if w.Repo.PublishedFor(f.Package, f.ids()...) {
		return true
	}
	for _, id := range f.ids() {
		if d, ok := w.State.Drafted[id]; ok {
			if slices.Contains(d.Packages, f.Package) {
				return true
			}
		} else if strings.HasPrefix(w.State.Seen[id], draftedPrefix) {
			return true
		}
	}
	return false
}

// taken are the advisory IDs of every draft so far: one that's still open,
// or was closed, has its number too.
func (st *State) taken() []string {
	var out []string
	for _, what := range st.Seen {
		if id, ok := strings.CutPrefix(what, draftedPrefix); ok && !slices.Contains(out, id) {
			out = append(out, id)
		}
	}
	return out
}

// fromGHSA is a GitHub advisory as a finding, for a package of the
// registry (p) or one of Roostack's parts (nil); ok is false when it's
// old, withdrawn, handled already, or affects none of the registry's
// versions.
func (w *Watcher) fromGHSA(a GHSA, p *Package, cutoff time.Time) (Finding, bool) {
	ids := []string{a.ID, a.CVE}
	if !a.Withdrawn.IsZero() || a.Updated.Before(cutoff) || w.State.seen(ids...) || w.Repo.Published(ids...) {
		return Finding{}, false
	}
	f := Finding{ID: a.ID, Link: a.URL, Found: w.Now(), Published: a.Published,
		Signals: Signals{CVSS: ParseCVSS(a.CVSSVector, a.CVSSScore), Severity: a.Severity}}
	// Its CVE, and any its text names (an advisory written before its
	// CVE was given, or about others'), for CISA's list and CrowdSec's
	// rules.
	for _, c := range append([]string{a.CVE}, CVEsIn(a.Summary+" "+a.Description)...) {
		if c != "" && !slices.Contains(f.Aliases, c) {
			f.Aliases = append(f.Aliases, c)
		}
	}
	if w.State.seen(f.Aliases...) || w.Repo.Published(f.Aliases...) {
		return Finding{}, false
	}
	title := strings.TrimSpace(a.Summary)
	if p == nil {
		f.Source, f.Title = "GitHub's advisories", title
		return f, true
	}
	f.Source, f.Package = "GitHub's advisories for "+p.Repo, p.Name
	if !strings.Contains(strings.ToLower(title), strings.ToLower(p.Title)) {
		title = p.Title + ": " + title
	}
	f.Title = title
	ranged := false
	for _, v := range a.Vulnerables {
		if v.Range == "" {
			continue
		}
		ranged = true
		f.Ranges = append(f.Ranges, v.Range)
		for _, ver := range p.Versions {
			if InRange(Upstream(ver), v.Range) && !slices.Contains(f.Affected, ver) {
				f.Affected = append(f.Affected, ver)
			}
		}
		if v.Patched != "" {
			f.FixedUpstream = PatchedRange(v.Patched)
		}
	}
	switch {
	case !ranged:
		f.Concerns, f.Weak, f.Unclear = p.Title, "the advisory names no versions", true
	case len(f.Affected) == 0:
		w.State.Seen[a.ID] = "doesn't affect the registry's versions"
		return Finding{}, false
	}
	slices.SortFunc(f.Affected, pkgspec.CompareVersions)
	if f.FixedUpstream != "" {
		for _, ver := range p.Versions {
			if !slices.Contains(f.Affected, ver) && InRange(Upstream(ver), f.FixedUpstream) {
				f.Fixed = ver
				break
			}
		}
	}
	return f, true
}

// fromBOMs asks OSV about every library version in the images' bills of
// materials, and gives a finding for each package with a problem that may
// need drafting: one it hasn't read before, or one that's being used in
// attacks, has a high EPSS score, or is in another package since. The
// rest are kept as known (State.Known).
func (w *Watcher) fromBOMs(ctx context.Context, exploited map[string]string, note func(string, ...any)) []Finding {
	if len(w.Repo.BOMs) == 0 {
		note("No bills of materials yet (%s/), so library versions inside the images aren't checked", BOMDir)
		return nil
	}
	// What OSV is asked about, and where each is: a part visitors reach may
	// be asked about by another URL as well as its own.
	type carrier struct {
		pkg, version, purl string
		part               *Part
	}
	carriers := map[string][]carrier{}
	for _, key := range slices.Sorted(mapKeys(w.Repo.BOMs)) {
		pkg, ver, _ := strings.Cut(key, " ")
		for _, purl := range w.Repo.BOMs[key] {
			c := carrier{pkg, ver, purl, w.Repo.part(pkg, ver, purl)}
			for _, ask := range slices.Compact([]string{purl, c.part.ask(purl)}) {
				carriers[ask] = append(carriers[ask], c)
			}
		}
	}
	hits, err := w.Feeds.OSVQuery(ctx, slices.Sorted(mapKeys(carriers)))
	if err != nil {
		note("OSV couldn't be asked: %v", err)
		return nil
	}
	affects := map[string][]carrier{} // problem → where it is
	for _, ask := range slices.Sorted(mapKeys(hits)) {
		for _, id := range hits[ask] {
			affects[id] = append(affects[id], carriers[ask]...)
		}
	}
	packages := func(cs []carrier) []string {
		var out []string
		for _, c := range cs {
			out = append(out, c.pkg)
		}
		slices.Sort(out)
		return slices.Compact(out)
	}
	attacked := func(cves []string) bool {
		return slices.ContainsFunc(cves, func(c string) bool { return exploited[c] != "" })
	}
	// EPSS for the serious ones already known: a score that has risen is a
	// sign of attacks to come.
	var serious []string
	for id, k := range w.State.Known {
		if affects[id] == nil {
			delete(w.State.Known, id) // no image has it any more
		} else if k.Serious {
			serious = append(serious, k.CVEs...)
		}
	}
	slices.Sort(serious)
	epss, err := w.Feeds.EPSS(ctx, slices.Compact(serious))
	if err != nil {
		note("EPSS couldn't be read for the problems known already: %v", err)
	}

	// Which records to read: new ones first, then those from before the
	// watcher kept what it knew.
	var read, later []string
	for _, id := range slices.Sorted(mapKeys(affects)) {
		cs := affects[id]
		cves := recordCVEs(id)
		k, known := w.State.Known[id]
		visitors := slices.ContainsFunc(cs, func(c carrier) bool { return c.part != nil })
		base := !slices.ContainsFunc(cs, func(c carrier) bool { return !distro(c.purl) })
		switch {
		case attacked(cves) || attacked(k.CVEs):
			if slices.ContainsFunc(packages(cs), func(p string) bool {
				return !w.handled(Finding{ID: id, Aliases: slices.Concat(cves, k.CVEs), Package: p})
			}) {
				read = append(read, id)
			}
		case base && !visitors:
			// A base system's package matters only when it's being used in
			// attacks, and its record's ID says which CVE it is.
		case known:
			if slices.ContainsFunc(k.CVEs, func(c string) bool { return epss[c] >= epssLikely }) ||
				slices.ContainsFunc(packages(cs), func(p string) bool { return !slices.Contains(k.Packages, p) }) {
				read = append(read, id)
			}
		case w.State.Seen[id] != "":
			later = append(later, id)
		default:
			read = append(read, id)
		}
	}
	read = append(read, later...)

	var out []Finding
	most := cmp.Or(w.MaxOSV, 1000)
	if len(read) > most {
		note("More OSV records than one run reads (%d of %d): the rest wait for the next run", most, len(read))
		read = read[:most]
	}
	for _, id := range read {
		v, err := w.Feeds.OSVVuln(ctx, id)
		if err != nil {
			note("OSV's %s couldn't be read: %v", id, err)
			continue
		}
		cs, cves := affects[id], v.CVEs()
		if !v.Withdrawn.IsZero() {
			w.State.Known[id] = Known{CVEs: cves, Packages: packages(cs)}
			continue
		}
		sig := Signals{Severity: strings.ToLower(v.DatabaseSpecific.Severity), CVSS: v.CVSS(), PublicExploit: v.PublicExploit()}
		if sig.CVSS == (CVSS{}) && slices.ContainsFunc(cs, func(c carrier) bool { return c.part != nil }) {
			// Go's and the distributions' records often have no severity:
			// the CVE's own may.
			for _, c := range cves {
				if u, err := w.Feeds.OSVVuln(ctx, c); err == nil {
					sig.CVSS, sig.PublicExploit = u.CVSS(), sig.PublicExploit || u.PublicExploit()
					break
				}
			}
		}
		w.State.Known[id] = Known{CVEs: cves, Packages: packages(cs), Serious: sig.CVSS.Serious()}
		if s := w.State.Seen[id]; s == "digest" || s == "" {
			delete(w.State.Seen, id)
		}
		for _, pkg := range packages(cs) {
			title := pkg
			if p := w.Repo.Package(pkg); p != nil {
				title = p.Title
			}
			f := Finding{ID: id, Aliases: slices.Concat(v.Aliases, v.Upstream), Package: pkg, Link: "https://osv.dev/vulnerability/" + id,
				Signals: sig, Found: w.Now(), Published: v.Published}
			for _, c := range cs {
				if c.pkg != pkg {
					continue
				}
				if !slices.Contains(f.Affected, c.version) {
					f.Affected = append(f.Affected, c.version)
				}
				if f.Purl == "" || c.part != nil {
					f.Purl = c.purl
				}
				if c.part != nil {
					f.Part = c.part.Title
				}
			}
			slices.SortFunc(f.Affected, pkgspec.CompareVersions)
			f.Source = "OSV, for " + f.Purl + " in its image"
			// Distributions' and Bitnami's records have only details.
			f.Problem = nonEmpty(strings.TrimSpace(v.Summary), nonEmpty(oneLine(v.Details, 160), id))
			f.Title = title + ": " + f.Problem + " (in " + libName(f.Purl) + ")"
			lib, _, _ := strings.Cut(libName(f.Purl), " ")
			for _, aff := range v.Affected {
				for _, r := range aff.Ranges {
					for _, e := range r.Events {
						if fx := e["fixed"]; fx != "" {
							f.FixedUpstream = lib + " " + fx
						}
					}
				}
			}
			out = append(out, f)
		}
	}
	return out
}

// libName is a package URL's library, without its type or version
// (log4j-core 2.14.1 → "log4j-core 2.14.1").
func libName(purl string) string {
	s := strings.TrimPrefix(purl, "pkg:")
	if i := strings.Index(s, "/"); i >= 0 {
		s = s[i+1:]
	}
	if i := strings.IndexAny(s, "?#"); i >= 0 {
		s = s[:i]
	}
	if i := strings.LastIndex(s, "/"); i >= 0 {
		s = s[i+1:]
	}
	return strings.Replace(s, "@", " ", 1)
}

// newOnLists are what's new on CISA's list and among CrowdSec's
// virtual-patch rules that nothing exact covers: a problem whose advisory
// doesn't say it's being used in attacks, and one whose product is
// something the registry has, by name. A person checks them. The first run
// only learns the lists. found is what the run has found already.
func (w *Watcher) newOnLists(kev map[string]KEVEntry, vpatches map[string]VPatch, found []Finding) []Finding {
	names := w.names()
	exact := map[string]bool{}
	for _, f := range found {
		if len(f.Affected) > 0 {
			for _, c := range f.CVEs() {
				exact[c] = true
			}
		}
	}
	var out []Finding
	// about adds a finding about newly listed CVEs, unless it's covered.
	about := func(f Finding, cves []string, vendor, product string) {
		f.Found, f.Exploited = w.Now(), true
		for _, c := range cves {
			for _, adv := range slices.Sorted(mapKeys(w.Repo.Advisories)) {
				if !slices.Contains(w.Repo.Advisories[adv], c) {
					continue
				}
				if !w.Repo.Exploited[adv] {
					f.Concerns = "advisory " + adv
					f.Weak = "its advisory says it isn't being used in attacks: set exploited: true, so that labs pause what it affects"
					out = append(out, f)
				}
				return
			}
			if w.State.Drafted[c].Exploited {
				return
			}
			if adv, ok := strings.CutPrefix(w.State.Seen[c], draftedPrefix); ok {
				f.Concerns = "the draft of advisory " + adv
				f.Weak = "it was drafted before this was known: if you closed the draft, look at it again, and if it's open, set exploited: true"
				out = append(out, f)
				return
			}
			if exact[c] {
				return
			}
			// It was in the digest, or rated low, so it concerns something
			// here whatever the list calls its product.
			if was := w.State.Seen[c]; was == "digest" || was == "low" {
				f.Concerns = "a problem the watcher found before"
				f.Weak = "nothing said it was being used in attacks when it was found: decide on it again"
				out = append(out, f)
				return
			}
		}
		if f.Concerns = names.match(vendor, product); f.Concerns == "" {
			return
		}
		if w.exactlyKnown(product) {
			f.Weak, f.CanWait = "it's matched by name only, and OSV, which knows the versions in every image here, lists none as affected", true
		}
		out = append(out, f)
	}
	if len(w.State.KEV) > 0 {
		for _, c := range slices.Sorted(mapKeys(kev)) {
			if e := kev[c]; !slices.Contains(w.State.KEV, c) {
				about(Finding{ID: c, Source: "CISA's list of exploited vulnerabilities", Title: e.Name, Link: "https://nvd.nist.gov/vuln/detail/" + c,
					Weak: "it's matched by name only (" + e.Vendor + " " + e.Product + "): check which packages carry it"}, []string{c}, e.Vendor, e.Product)
			}
		}
	}
	if len(w.State.VPatches) > 0 {
		for _, name := range slices.Sorted(mapKeys(vpatches)) {
			if v := vpatches[name]; !slices.Contains(w.State.VPatches, name) {
				product, _, _ := strings.Cut(v.Label, " - ")
				about(Finding{ID: name, Aliases: v.CVEs, Source: "CrowdSec's virtual-patch rules", Title: nonEmpty(v.Label, name) + ": " + v.Description,
					Link: "https://app.crowdsec.net/hub/author/crowdsecurity/appsec-rules/" + strings.TrimPrefix(name, "crowdsecurity/"),
					Weak: "CrowdSec wrote a rule for it, so an exploit is likely public: check which packages it affects"}, v.CVEs, "", product)
			}
		}
	}
	return out
}

// exactlyKnown says whether OSV can tell which packages a product's
// problems affect: it's a part in the registry's list, and the bill of
// materials of every package built with it (its newest version's) shows it.
func (w *Watcher) exactlyKnown(product string) bool {
	i := slices.IndexFunc(w.Repo.Parts, func(p Part) bool { return norm(p.Name) == norm(product) || norm(p.Title) == norm(product) })
	if i < 0 {
		return false
	}
	any := false
	for _, p := range w.Repo.Packages {
		if len(p.Versions) == 0 || !slices.Contains(p.BuiltWith, w.Repo.Parts[i].Name) {
			continue
		}
		newest := p.Versions[len(p.Versions)-1]
		if !slices.ContainsFunc(w.Repo.BOMs[p.Name+" "+newest], func(u string) bool {
			part := w.Repo.part(p.Name, newest, u)
			return part != nil && part.Name == w.Repo.Parts[i].Name
		}) {
			return false
		}
		any = true
	}
	return any
}

// names are what the registry has, as products are named: its packages
// and built-with names (titles too), and the vendor and product of each
// built-with CPE.
type names map[string]string // normalised name → what it concerns

func (w *Watcher) names() names {
	n := names{}
	for _, p := range w.Repo.Packages {
		n[norm(p.Title)], n[norm(p.Name)] = "the "+p.Title+" package", "the "+p.Title+" package"
	}
	for _, b := range w.Repo.BuiltWith {
		what := "packages built with " + b.Title
		n[norm(b.Name)], n[norm(b.Title)] = what, what
		for _, cpe := range b.CPEs {
			parts := strings.Split(cpe, ":")
			if len(parts) > 4 {
				n[norm(parts[3])+"|"+norm(parts[4])] = what
			}
		}
	}
	for _, part := range OwnParts {
		n[norm(part.Title)] = part.Title + ", one of Roostack's own parts"
	}
	return n
}

// match is what a vendor's product concerns, or "".
func (n names) match(vendor, product string) string {
	if what := n[norm(vendor)+"|"+norm(product)]; what != "" {
		return what
	}
	if what := n[norm(product)]; what != "" {
		return what
	}
	// A product named by its maker alone (Plex's is "Media Server").
	if what := n[norm(vendor)]; strings.HasSuffix(what, " package") {
		return what
	}
	return ""
}

func norm(s string) string {
	var b strings.Builder
	for _, r := range strings.ToLower(s) {
		if r >= 'a' && r <= 'z' || r >= '0' && r <= '9' {
			b.WriteRune(r)
		}
	}
	return b.String()
}
