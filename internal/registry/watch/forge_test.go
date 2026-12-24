package watch

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"
)

// forgejoNotes is the start of Forgejo 15.0.12's notes, as published.
const forgejoNotes = `

<!--start release-notes-assistant-->

## Release notes
<!--URL:https://codeberg.org/forgejo/forgejo-->
- Security bug fixes
  - [PR](https://codeberg.org/forgejo/forgejo/pulls/15299): <!--number 15299 --><!--line 0 --><!--description c2VhcmNo-->search for authorized SSH public keys by exact check.  When Forgejo's internal SSH server is in-use, the content of public SSH keys was checked with a SQL ` + "`LIKE`" + ` operation.<!--description-->
  - [PR](https://codeberg.org/forgejo/forgejo/pulls/15299): <!--number 15299 --><!--line 1 --><!--description Y2hlY2s=-->check email activation in MakeEmailAddressPrimary.<!--description-->
- Bug fixes
  - [PR](https://codeberg.org/forgejo/forgejo/pulls/15099) ([backported](https://codeberg.org/forgejo/forgejo/pulls/15110)): <!--number 15110 -->fix: populate 'access' table<!--description-->
- Security changes without a feature or bug label
  - [PR](https://codeberg.org/forgejo/forgejo/pulls/15242) ([backported](https://codeberg.org/forgejo/forgejo/pulls/15304)): <!--number 15304 -->packages(debian): use pault.ag/go/debian/deb to parse .deb files<!--description-->
- Included for completeness but not user-facing (chores, etc.)
  - [PR](https://codeberg.org/forgejo/forgejo/pulls/15063): Update module golang.org/x/net to v0.62.0 [SECURITY] (v15.0/forgejo)
<!--end release-notes-assistant-->
`

func TestSecurityFixes(t *testing.T) {
	got := SecurityFixes(forgejoNotes)
	if len(got) != 3 || !strings.HasPrefix(got[0], "search for authorized SSH public keys by exact check.") ||
		got[1] != "check email activation in MakeEmailAddressPrimary." || !strings.HasPrefix(got[2], "packages(debian):") {
		t.Errorf("fixes: %q", got)
	}
	if got := SecurityFixes("## 1.2.0\n\n- Faster pages\n- A new theme\n"); len(got) != 0 {
		t.Errorf("notes without security fixes: %q", got)
	}
	if got := SecurityFixes("## Security\n\n- Escape titles (CVE-2026-1)\n\n## Features\n\n- Dark mode\n"); len(got) != 1 || got[0] != "Escape titles (CVE-2026-1)" {
		t.Errorf("a heading: %q", got)
	}
	for source, want := range map[string]string{"https://codeberg.org/forgejo/forgejo": "codeberg.org forgejo/forgejo",
		"https://codeberg.org/forgejo/forgejo.git": "codeberg.org forgejo/forgejo", "https://github.com/a/b": " ", "https://gitlab.com/a/b": " "} {
		if host, repo := ForgeRepo(source); host+" "+repo != want {
			t.Errorf("ForgeRepo(%q) = %q %q", source, host, repo)
		}
	}
}

// forgejoReleases is Codeberg answering for Forgejo's releases: 15.0.12
// with security fixes in the file its notes point to, 17.0.2 (another
// line) with some in its own text, 15.0.11 without, and a pre-release.
func forgejoReleases(now time.Time) map[string]string {
	rel, _ := json.Marshal([]map[string]any{
		{"tag_name": "v17.0.2", "body": "- Security bug fixes\n  - escape the wiki's titles\n", "html_url": "https://codeberg.org/forgejo/forgejo/releases/tag/v17.0.2", "published_at": now.Add(-time.Hour)},
		{"tag_name": "v15.0.13-rc1", "body": "- Security bug fixes\n  - something\n", "prerelease": true, "published_at": now.Add(-time.Hour)},
		{"tag_name": "v15.0.12", "body": "See https://codeberg.org/forgejo/forgejo/src/branch/forgejo/release-notes-published/15.0.12.md",
			"html_url": "https://codeberg.org/forgejo/forgejo/releases/tag/v15.0.12", "published_at": now.Add(-2 * time.Hour)},
		{"tag_name": "v15.0.11", "body": "- Bug fixes\n  - faster\n", "html_url": "https://codeberg.org/forgejo/forgejo/releases/tag/v15.0.11", "published_at": now.Add(-48 * time.Hour)},
	})
	return map[string]string{
		"/api/v1/repos/forgejo/forgejo/releases":                                 string(rel),
		"/forgejo/forgejo/raw/branch/forgejo/release-notes-published/15.0.12.md": forgejoNotes,
	}
}

// TestWatchForge: a package whose source is on Codeberg has its releases'
// notes read, and a release on its line listing security fixes is a weak
// match for the registry's older versions on that line.
func TestWatchForge(t *testing.T) {
	now := time.Date(2026, 11, 19, 9, 0, 0, 0, time.UTC)
	ff := &fakeFeeds{advisories: map[string]string{"dani-garcia/vaultwarden": "[]"}, forge: forgejoReleases(now)}
	repo, err := ReadRepo(testRepo(t))
	if err != nil {
		t.Fatal(err)
	}
	st := &State{Seen: map[string]string{}}
	w := &Watcher{Repo: repo, Feeds: ff.serve(t), State: st, Now: func() time.Time { return now }}
	res, err := w.Run(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	var forgejo []Finding
	for _, f := range res.Weak {
		if f.Package == "forgejo" {
			forgejo = append(forgejo, f)
		}
	}
	if len(forgejo) != 1 {
		t.Fatalf("Forgejo's matches: %+v (notes %v)", forgejo, res.Notes)
	}
	f := forgejo[0]
	if f.ID != "codeberg.org/forgejo/forgejo@v15.0.12" || strings.Join(f.Affected, " ") != "15.0.9-roostack.1" || f.FixedUpstream != ">= 15.0.12" ||
		!strings.HasPrefix(f.Title, "Forgejo 15.0.12 fixes 3 security problems: search for authorized SSH public keys") || f.Weak == "" ||
		f.Link != "https://codeberg.org/forgejo/forgejo/releases/tag/v15.0.12" {
		t.Errorf("match: %+v", f)
	}
	// 17.0.2 fixes another line, so nothing of the registry's.
	if st.Seen["codeberg.org/forgejo/forgejo@v17.0.2"] != "doesn't affect the registry's versions" {
		t.Errorf("seen: %v", st.Seen)
	}
	if strings.Contains(strings.Join(res.Notes, "\n"), "Forgejo") {
		t.Errorf("notes: %v", res.Notes)
	}
}

// TestFixes: what a new version fixes, from GitHub's advisories (affecting
// the old version and not the new) or Forgejo's release notes (the
// releases after the old version, up to the new).
func TestFixes(t *testing.T) {
	now := time.Date(2026, 11, 19, 9, 0, 0, 0, time.UTC)
	critical := "CVSS:3.1/AV:N/AC:L/PR:N/UI:N/S:U/C:H/I:H/A:H"
	withdrawn := ghsa("GHSA-wwww-wwww-wwww", "", "high", critical, "< 1.35.0", "1.35.0", now)
	withdrawn["withdrawn_at"] = now
	advs, _ := json.Marshal([]map[string]any{
		ghsa("GHSA-aaaa-bbbb-cccc", "", "critical", critical, "< 1.35.0", "1.35.0", now),
		ghsa("GHSA-dddd-eeee-ffff", "", "high", critical, "<= 1.35.0", "", now),
		ghsa("GHSA-gggg-hhhh-jjjj", "", "low", critical, "< 1.30.0", "1.30.0", now),
		withdrawn,
	})
	ff := &fakeFeeds{advisories: map[string]string{"dani-garcia/vaultwarden": string(advs)}, forge: forgejoReleases(now)}
	feeds := ff.serve(t)
	got, err := feeds.Fixes(context.Background(), "https://github.com/dani-garcia/vaultwarden", "1.34.3", "1.35.0")
	if err != nil || len(got) != 1 || got[0].ID != "GHSA-aaaa-bbbb-cccc" || got[0].Severity != "critical" || got[0].Title != "lets anyone read every vault" {
		t.Errorf("GitHub: %+v %v", got, err)
	}
	got, err = feeds.Fixes(context.Background(), "https://codeberg.org/forgejo/forgejo", "15.0.11", "15.0.12")
	if err != nil || len(got) != 1 || got[0].ID != "codeberg.org/forgejo/forgejo@v15.0.12" ||
		!strings.HasPrefix(got[0].Title, "3 security fixes in 15.0.12: search for") {
		t.Errorf("Codeberg: %+v %v", got, err)
	}
	if got, err := feeds.Fixes(context.Background(), "https://codeberg.org/forgejo/forgejo", "15.0.12", "15.0.12"); err != nil || len(got) != 0 {
		t.Errorf("no newer release: %+v %v", got, err)
	}
	if got, err := feeds.Fixes(context.Background(), "https://gitlab.com/a/b", "1", "2"); err != nil || got != nil {
		t.Errorf("elsewhere: %+v %v", got, err)
	}
}

// TestDigest: the digest lists only what needs a decision, one entry per
// problem with a line for each package, the most urgent first, and gives
// back what's still waiting. What the registry's newest version has fixed,
// what an advisory covers, a library's or a base system's problem, and what
// was found before a maintainer closed the issue have left it.
func TestDigest(t *testing.T) {
	now := time.Date(2026, 11, 23, 8, 0, 0, 0, time.UTC)
	repo, err := ReadRepo(testRepo(t)) // Vaultwarden 1.34.3 and 1.34.4, Forgejo 15.0.9
	if err != nil {
		t.Fatal(err)
	}
	repo.Advisories = map[string][]string{"2026-0001": {"GHSA-publ-publ-publ", "CVE-2026-55555"}}
	repo.Exploited = map[string]bool{}
	old, newest := "1.34.3-roostack.1", "1.34.4-roostack.1"
	own := func(id, title, severity string, affected ...string) Finding {
		return Finding{ID: id, Package: "vaultwarden", Title: "Vaultwarden: " + title, Source: "GitHub", Ranges: []string{"<= 1.34.4"}, Affected: affected,
			Severity: severity, Weak: "it isn't critical", Found: now}
	}
	fixed := own("GHSA-fixd-fixd-fixd", "fixed since", "high", old)
	fixed.Ranges = []string{"< 1.34.4"}
	open := own("GHSA-open-open-open", "still there", "high", old, newest)
	open.EPSS = 0.01
	critical := own("GHSA-crit-crit-crit", "versions unknown", "critical")
	critical.Ranges, critical.Unclear = nil, true
	attacked := own("GHSA-474x-hrwr-fgx4", "being used", "high", newest)
	attacked.Exploited = true
	attackedToo := attacked
	attackedToo.Package, attackedToo.Affected, attackedToo.Ranges = "forgejo", []string{"15.0.9-roostack.1"}, nil
	base := own("UBUNTU-CVE-2026-2", "python, badly", "critical", newest)
	base.Purl = "pkg:deb/ubuntu/python3.12@3.12.3"
	// From a state before the package URL was kept.
	library := own("GHSA-libr-libr-libr", "a library", "critical", newest)
	library.Source = "OSV, for pkg:npm/node-forge@1.4.0 in its image"
	pending := []Finding{fixed, open, critical, attacked, attackedToo, base, library,
		own("GHSA-publ-publ-publ", "published", "high", newest), own("GHSA-smal-smal-smal", "small", "low", newest)}

	md, keep := Digest(pending, repo, now, time.Time{})
	if len(keep) != 4 || !strings.Contains(md, "3 problems need a decision") || strings.Count(md, "- **[") != 3 {
		t.Errorf("listed %d:\n%s", len(keep), md)
	}
	if i, j, k := strings.Index(md, "GHSA-474x"), strings.Index(md, "GHSA-crit"), strings.Index(md, "GHSA-open"); !(0 <= i && i < j && j < k) {
		t.Errorf("order:\n%s", md)
	}
	for _, want := range []string{
		"**[GHSA-474x-hrwr-fgx4]()** being used\n  - `vaultwarden` `1.34.4-roostack.1` (the newest), from GitHub.",
		"  - `forgejo` `15.0.9-roostack.1` (the newest), from GitHub",
		"`vaultwarden` `1.34.4-roostack.1` (the newest) and 1 older version",
	} {
		if !strings.Contains(md, want) {
			t.Errorf("the digest lacks %q:\n%s", want, md)
		}
	}

	// An advisory that says it isn't being used in attacks doesn't decide
	// one that is.
	now5 := own("GHSA-publ-publ-publ", "published", "high", newest)
	now5.Exploited = true
	if _, keep := Digest([]Finding{now5}, repo, now, time.Time{}); len(keep) != 1 {
		t.Error("its advisory doesn't say it's being used in attacks")
	}
	repo.Exploited["2026-0001"] = true
	if _, keep := Digest([]Finding{now5}, repo, now, time.Time{}); len(keep) != 0 {
		t.Error("its advisory says it's being used in attacks")
	}

	// The issue closed: what it listed is decided, and what's found later
	// isn't.
	later := own("GHSA-late-late-late", "found later", "high", newest)
	later.Found = now.Add(2 * time.Hour)
	if _, keep := Digest([]Finding{open, later}, repo, now, now.Add(time.Hour)); len(keep) != 1 || keep[0].ID != later.ID {
		t.Errorf("after the issue was closed: %+v", keep)
	}
	if md, keep := Digest([]Finding{fixed, base}, repo, now, time.Time{}); md != "" || len(keep) != 0 {
		t.Errorf("nothing to decide:\n%s", md)
	}
}
