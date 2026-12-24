package watch

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"roostack.cloud/roostack/internal/registry"
)

const (
	anyoneVector = "CVSS:3.1/AV:N/AC:L/PR:N/UI:N/S:U/C:H/I:H/A:H"
	hardVector   = "CVSS:3.1/AV:N/AC:H/PR:N/UI:N/S:U/C:H/I:H/A:H"
	bypassVector = "CVSS:3.1/AV:N/AC:L/PR:N/UI:N/S:U/C:N/I:H/A:N"
	crashVector  = "CVSS:3.1/AV:N/AC:L/PR:N/UI:N/S:U/C:N/I:N/A:H"
	signedVector = "CVSS:3.1/AV:N/AC:L/PR:L/UI:N/S:U/C:H/I:H/A:H"
)

func TestRules(t *testing.T) {
	now := time.Date(2026, 11, 1, 9, 0, 0, 0, time.UTC)
	fresh, old := now.Add(-48*time.Hour), now.Add(-90*24*time.Hour)
	lib := func(part, vector string, published time.Time, epss float64) Finding {
		return Finding{ID: "X", Package: "lychee", Purl: "pkg:generic/php@8.5.6", Part: part, Affected: []string{"1"}, Published: published,
			Severity: registry.SeverityCritical, Signals: Signals{CVSS: ParseCVSS(vector, 0), EPSS: epss}}
	}
	with := func(f Finding, change func(*Finding)) Finding { change(&f); return f }
	own := Finding{ID: "X", Package: "lychee", Affected: []string{"1"}, Severity: registry.SeverityCritical}
	for _, c := range []struct {
		name string
		f    Finding
		want string
	}{
		{"the app's own, critical", own, RuleOwn},
		{"the app's own, high", with(own, func(f *Finding) { f.Severity = registry.SeverityHigh }), ""},
		{"the app's own, versions unknown", with(own, func(f *Finding) { f.Affected = nil }), ""},
		{"used in attacks, deep in an image", with(lib("", signedVector, old, 0), func(f *Finding) { f.Exploited = true }), RuleExploited},
		{"used in attacks, by name only", Finding{ID: "X", Signals: Signals{Exploited: true}}, ""},
		// PHP's of October 2026 on its first day: no EPSS score yet, and
		// an attack complexity of high.
		{"a part, on its first day", lib("PHP", hardVector, now, 0), RuleSoon},
		{"a part, a month on", lib("PHP", anyoneVector, old, 0.05), ""},
		{"a part, EPSS risen since", lib("PHP", anyoneVector, old, 0.36), RuleSoon},
		{"a part, an exploit public since", with(lib("PHP", anyoneVector, old, 0), func(f *Finding) { f.PublicExploit = true }), RuleSoon},
		{"a part, only a crash", lib("PHP", crashVector, fresh, 0.5), ""},
		{"a part, only a bypass", lib("nginx", bypassVector, fresh, 0), ""},
		{"a part, only signed in", lib("Django", signedVector, fresh, 0.5), ""},
		{"a library, new", lib("", anyoneVector, fresh, 0.01), ""},
		{"a library, new and likely", lib("", anyoneVector, fresh, 0.2), RuleSoon},
		{"a library, old and likely", lib("", anyoneVector, old, 0.2), ""},
	} {
		if got, why := ruleFor(c.f, now); got != c.want || (why == "") != (c.want == "") {
			t.Errorf("%s: %q (%s), want %q", c.name, got, why, c.want)
		}
	}
	if !ParseCVSS("CVSS:4.0/AV:N/AC:L/AT:N/PR:N/UI:N/VC:H/VI:H/VA:N/SC:N/SI:N/SA:N/E:P", 0).Exploit {
		t.Error("CVSS 4 says an exploit is public")
	}
}

// bomRepo is testRepo with a bill of materials for each package version
// ("vaultwarden 1.34.3-roostack.1") and the parts visitors reach.
func bomRepo(t *testing.T, boms map[string][]string) *Repo {
	t.Helper()
	repo, err := ReadRepo(testRepo(t))
	if err != nil {
		t.Fatal(err)
	}
	repo.BOMs = boms
	repo.Parts = []Part{
		{Name: "php", Title: "PHP", BuiltWith: true, Purls: []string{"pkg:generic/php-cli", "pkg:apk/alpine/php8*"}, OSV: "pkg:bitnami/php"},
		{Name: "django", Title: "Django", Purls: []string{"pkg:pypi/django"}},
	}
	return repo
}

func record(t *testing.T, id string, more map[string]any) string {
	t.Helper()
	m := map[string]any{"id": id, "summary": "Runs code"}
	for k, v := range more {
		m[k] = v
	}
	b, err := json.Marshal(m)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func cvss(vector string) []map[string]string {
	return []map[string]string{{"type": "CVSS_V3", "score": vector}}
}

type watchRun struct {
	t    *testing.T
	repo *Repo
	ff   *fakeFeeds
	st   *State
}

func (r *watchRun) at(now time.Time) *Result {
	r.t.Helper()
	w := &Watcher{Repo: r.repo, Feeds: r.ff.serve(r.t), State: r.st, Now: func() time.Time { return now }}
	res, err := w.Run(context.Background())
	if err != nil {
		r.t.Fatal(err)
	}
	return res
}

const (
	oldVW = "vaultwarden 1.34.3-roostack.1"
	newVW = "vaultwarden 1.34.4-roostack.1"
	fjo   = "forgejo 15.0.9-roostack.1"
)

func quiet() map[string]string { return map[string]string{"dani-garcia/vaultwarden": "[]"} }

// A runtime OSV knows only under another package URL, in every package
// that's built with it, is one draft on the day it's published, without an
// EPSS score. A package that only carries it isn't in the draft.
func TestWatchPart(t *testing.T) {
	now := time.Date(2026, 10, 22, 9, 0, 0, 0, time.UTC)
	php := "pkg:generic/php-cli@8.5.6"
	repo := bomRepo(t, map[string][]string{oldVW: {php}, newVW: {"pkg:apk/alpine/php85@8.5.6-r0?arch=x86_64"}, fjo: {php}})
	repo.Package("vaultwarden").Names = map[string][]string{"1.34.3-roostack.1": {"php"}, "1.34.4-roostack.1": {"php"}}
	bit := record(t, "BIT-php-2026-109618", map[string]any{"aliases": []string{"CVE-2026-109618"}, "published": now.Add(-time.Hour),
		"affected": []map[string]any{{"severity": cvss(hardVector)}}})
	r := &watchRun{t, repo, &fakeFeeds{advisories: quiet(), epss: "0", osv: map[string][]string{"pkg:bitnami/php@8.5.6": {"BIT-php-2026-109618"}},
		vulns: map[string]string{"BIT-php-2026-109618": bit}}, &State{}}
	res := r.at(now)
	if len(res.Drafts) != 1 {
		t.Fatalf("drafts %+v, notes %v", res.Drafts, res.Notes)
	}
	d := res.Drafts[0]
	if d.Rule != RuleSoon || d.Part != "PHP" || strings.Join(groupPackages(d.Matches), " ") != "vaultwarden" || len(d.Affected) != 2 ||
		d.Branch != "watch/CVE-2026-109618" {
		t.Errorf("draft: %+v", d)
	}
	if res := r.at(now.Add(6 * time.Hour)); len(res.Drafts) != 0 {
		t.Errorf("drafted twice: %+v", res.Drafts)
	}
}

// A problem known and left alone is drafted once it's used in attacks,
// though it's a base system's package whose record names its CVE only in
// upstream; and once more, for that package alone, when another package has
// it later.
func TestWatchExploitedLater(t *testing.T) {
	now := time.Date(2026, 11, 8, 9, 0, 0, 0, time.UTC)
	chromium := "pkg:deb/debian/chromium@149.0.1"
	repo := bomRepo(t, map[string][]string{oldVW: {chromium}})
	rec := record(t, "DEBIAN-CVE-2026-33333", map[string]any{"upstream": []string{"CVE-2026-33333"}, "published": now.Add(-60 * 24 * time.Hour)})
	// The third of three, which OSV gives on a second page.
	r := &watchRun{t, repo, &fakeFeeds{advisories: quiet(), osv: map[string][]string{chromium: {"DEBIAN-CVE-2026-1111", "DEBIAN-CVE-2026-2222", "DEBIAN-CVE-2026-33333"}},
		vulns: map[string]string{"DEBIAN-CVE-2026-33333": rec}}, &State{}}
	if res := r.at(now); len(res.Drafts)+len(res.Weak) != 0 {
		t.Fatalf("a base system's package: %+v %+v", res.Drafts, res.Weak)
	}
	r.ff.kev = []string{"CVE-2026-33333"}
	res := r.at(now.Add(48 * time.Hour))
	if len(res.Drafts) != 1 || res.Drafts[0].Rule != RuleExploited || !slices.Equal(res.Drafts[0].CVEs(), []string{"CVE-2026-33333"}) {
		t.Fatalf("drafts %+v, notes %v", res.Drafts, res.Notes)
	}
	if res := r.at(now.Add(54 * time.Hour)); len(res.Drafts)+len(res.Tell) != 0 {
		t.Errorf("twice: %+v %+v", res.Drafts, res.Tell)
	}
	r.repo.BOMs[fjo] = []string{chromium}
	res = r.at(now.Add(72 * time.Hour))
	if len(res.Drafts) != 1 || strings.Join(groupPackages(res.Drafts[0].Matches), " ") != "forgejo" ||
		res.Drafts[0].Branch != "watch/CVE-2026-33333-forgejo" || res.Drafts[0].Advisory != "2026-0002" {
		t.Errorf("in another package: %+v", res.Drafts)
	}
}

// A problem in a part visitors reach that was old when it was found is
// drafted when its EPSS score rises, and problems found at once in one
// part are one draft.
func TestWatchEPSSRises(t *testing.T) {
	now := time.Date(2026, 11, 8, 9, 0, 0, 0, time.UTC)
	django := "pkg:pypi/django@5.2.1"
	repo := bomRepo(t, map[string][]string{oldVW: {django}, fjo: {django}})
	vulns := map[string]string{}
	for id, cve := range map[string]string{"GHSA-c7wh-aaaa-aaaa": "CVE-2026-10001", "GHSA-c7wh-bbbb-bbbb": "CVE-2026-10002"} {
		vulns[id] = record(t, id, map[string]any{"aliases": []string{cve}, "published": now.Add(-60 * 24 * time.Hour), "severity": cvss(anyoneVector)})
	}
	r := &watchRun{t, repo, &fakeFeeds{advisories: quiet(), epss: "0.01", osv: map[string][]string{django: {"GHSA-c7wh-aaaa-aaaa", "GHSA-c7wh-bbbb-bbbb"}}, vulns: vulns}, &State{}}
	if res := r.at(now); len(res.Drafts)+len(res.Weak) != 0 {
		t.Fatalf("an old one: %+v %+v", res.Drafts, res.Weak)
	}
	r.ff.epss = "0.4"
	res := r.at(now.Add(6 * time.Hour))
	if len(res.Drafts) != 1 || len(groupProblems(res.Drafts[0].Matches)) != 2 || len(groupPackages(res.Drafts[0].Matches)) != 2 ||
		!strings.HasSuffix(res.Drafts[0].Title, " (and 1 more)") {
		t.Fatalf("drafts: %+v", res.Drafts)
	}
	data, err := os.ReadFile(filepath.Join(r.repo.Dir, res.Drafts[0].File))
	if err != nil {
		data, err = os.ReadFile(res.Drafts[0].File)
	}
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"CVE-2026-10001", "CVE-2026-10002", "vaultwarden:", "forgejo:"} {
		if !strings.Contains(string(data), want) {
			t.Errorf("the advisory lacks %s:\n%s", want, data)
		}
	}
}

// A draft someone closed keeps its number: the next draft gets another.
func TestWatchNumbers(t *testing.T) {
	st := &State{Seen: map[string]string{"GHSA-x": "drafted 2026-0007", "CVE-2026-1": "drafted 2026-0007", "GHSA-y": "low"}}
	repo := bomRepo(t, nil)
	if got := repo.NextID(2026, st.taken()); got != "2026-0008" {
		t.Errorf("next: %s", got)
	}
}

// A problem left alone in one package, which only carries the part, is
// drafted for another that's built with it.
func TestWatchAnotherPackage(t *testing.T) {
	now := time.Date(2026, 11, 8, 9, 0, 0, 0, time.UTC)
	stdlib := "pkg:golang/stdlib@1.27.1"
	repo := bomRepo(t, map[string][]string{oldVW: {stdlib}})
	repo.Parts = append(repo.Parts, Part{Name: "go", Title: "Go", BuiltWith: true, Purls: []string{"pkg:golang/stdlib"}})
	repo.Package("vaultwarden").Names = nil
	repo.Package("forgejo").Names = map[string][]string{"15.0.9-roostack.1": {"go"}}
	r := &watchRun{t, repo, &fakeFeeds{advisories: quiet(), epss: "0", osv: map[string][]string{stdlib: {"GO-2026-1"}},
		vulns: map[string]string{"GO-2026-1": record(t, "GO-2026-1", map[string]any{"aliases": []string{"CVE-2026-20001"}, "published": now, "severity": cvss(anyoneVector)})}}, &State{}}
	if res := r.at(now); len(res.Drafts) != 0 {
		t.Fatalf("only carried: %+v", res.Drafts)
	}
	repo.BOMs[fjo] = []string{stdlib}
	if res := r.at(now.Add(6 * time.Hour)); len(res.Drafts) != 1 || !slices.Contains(groupPackages(res.Drafts[0].Matches), "forgejo") {
		t.Errorf("built with it: %+v", res.Drafts)
	}
}

func TestRecordCVEs(t *testing.T) {
	for _, c := range []struct {
		v    OSVVuln
		want string
	}{
		{OSVVuln{ID: "DEBIAN-CVE-2026-125350", Upstream: []string{"CVE-2026-125350"}}, "CVE-2026-125350"},
		{OSVVuln{ID: "BIT-php-2026-109618"}, "CVE-2026-109618"},
		{OSVVuln{ID: "DSA-6001-1", Upstream: []string{"CVE-2026-30001"}}, "CVE-2026-30001"},
		{OSVVuln{ID: "GHSA-c7wh-aaaa-aaaa"}, ""},
	} {
		if got := strings.Join(c.v.CVEs(), " "); got != c.want {
			t.Errorf("%s: %q", c.v.ID, got)
		}
	}
}

// A problem drafted before it was used in attacks is told of once it is,
// and not when its draft said so already.
func TestWatchDraftedThenExploited(t *testing.T) {
	now := time.Date(2026, 11, 8, 9, 0, 0, 0, time.UTC)
	django := "pkg:pypi/django@5.2.1"
	for _, known := range []bool{false, true} {
		id, cve := "GHSA-c7wh-aaaa-aaaa", "CVE-2026-10001"
		r := &watchRun{t, bomRepo(t, map[string][]string{oldVW: {django}}), &fakeFeeds{advisories: quiet(), osv: map[string][]string{django: {id}}, kev: []string{"CVE-2020-1"},
			vulns:    map[string]string{id: record(t, id, map[string]any{"aliases": []string{cve}, "published": now, "severity": cvss(anyoneVector)})},
			vpatches: map[string]string{"crowdsecurity/vpatch-CVE-2020-1": "Old - RCE"}}, &State{}}
		if known {
			r.ff.kev = append(r.ff.kev, cve)
		}
		if res := r.at(now); len(res.Drafts) != 1 || res.Drafts[0].Exploited != known {
			t.Fatalf("drafts: %+v", res.Drafts)
		}
		r.ff.kev = []string{"CVE-2020-1", cve}
		r.ff.vpatches["crowdsecurity/vpatch-"+cve] = "Django - SQLi"
		if res := r.at(now.Add(6 * time.Hour)); len(res.Drafts) != 0 || (len(res.Tell) == 0) != known {
			t.Errorf("said so already %v: %+v", known, res.Tell)
		}
	}
}

// An app's problem that a maintainer has dismissed from the digest, or that
// was rated low, is told of once it's used in attacks, even when the list
// names its product as the registry doesn't.
func TestWatchDismissedThenExploited(t *testing.T) {
	now := time.Date(2026, 11, 8, 9, 0, 0, 0, time.UTC)
	for severity, waits := range map[string]int{"high": 1, "low": 0} {
		adv := quiet()
		body, _ := json.Marshal([]any{ghsa("GHSA-aaaa-bbbb-cccc", "CVE-2026-10002", severity, signedVector, "<= 1.34.3", "1.34.4", now)})
		adv["dani-garcia/vaultwarden"] = string(body)
		r := &watchRun{t, bomRepo(t, nil), &fakeFeeds{advisories: adv, kev: []string{"CVE-2020-1"},
			vpatches: map[string]string{"crowdsecurity/vpatch-CVE-2020-1": "Old - RCE"}}, &State{}}
		if res := r.at(now); len(res.Drafts) != 0 || len(res.Tell) != 0 || len(r.st.Pending) != waits {
			t.Fatalf("%s: drafts %+v, told %+v, waiting %d", severity, res.Drafts, res.Tell, len(r.st.Pending))
		}
		r.st.Pending = nil // the maintainer closed the digest
		r.ff.vpatches["crowdsecurity/vpatch-CVE-2026-10002"] = "Password server - RCE"
		if res := r.at(now.Add(6 * time.Hour)); len(res.Tell) != 1 {
			t.Errorf("%s: not told of attacks on it: %+v", severity, res.Tell)
		}
		if res := r.at(now.Add(12 * time.Hour)); len(res.Tell) != 0 {
			t.Errorf("%s: told twice: %+v", severity, res.Tell)
		}
	}
}
