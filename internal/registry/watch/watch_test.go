package watch

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"roostack.cloud/roostack/internal/pkgtest"
	"roostack.cloud/roostack/internal/registry"
)

func TestInRange(t *testing.T) {
	for _, c := range []struct {
		v, r string
		in   bool
	}{
		{"1.34.3", "< 1.34.4", true},
		{"1.34.4", "< 1.34.4", false},
		{"1.36.5", ">1.36.0, < 1.37.0", true},
		{"1.36.0", ">1.36.0, < 1.37.0", false},
		{"v2.31.1", ">= 2.0.0, <= 2.31.1", true},
		{"1.0.1", "= 1.0.1", true},
		{"1.0.1", "1.0.2", false},
		{"1.10.0", "< 1.9.0", false},
		{"1.0.0", "", false},
		{"1.0.0", ">= ", false},
	} {
		if got := InRange(c.v, c.r); got != c.in {
			t.Errorf("InRange(%q, %q) = %v", c.v, c.r, got)
		}
	}
}

func TestSuggestedSeverity(t *testing.T) {
	for _, c := range []struct {
		s    Signals
		want string
	}{
		{Signals{CVSS: ParseCVSS("CVSS:3.1/AV:N/AC:L/PR:N/UI:N/S:U/C:H/I:H/A:H", 9.8)}, registry.SeverityCritical},
		{Signals{CVSS: ParseCVSS("CVSS:4.0/AV:N/AC:L/AT:N/PR:N/UI:N/VC:H/VI:N/VA:N/SC:N/SI:N/SA:N", 0)}, registry.SeverityCritical},
		{Signals{CVSS: ParseCVSS("CVSS:3.1/AV:N/AC:L/PR:L/UI:N/S:U/C:H/I:H/A:H", 8.8), Severity: "high"}, registry.SeverityHigh},
		{Signals{CVSS: ParseCVSS("CVSS:3.1/AV:N/AC:L/PR:N/UI:N/S:U/C:L/I:N/A:N", 5.3), Severity: "medium"}, registry.SeverityLow},
		{Signals{Severity: "medium", Exploited: true}, registry.SeverityHigh},
	} {
		if got, why := SuggestedSeverity(c.s); got != c.want || why == "" {
			t.Errorf("%+v: %s (%s), want %s", c.s, got, why, c.want)
		}
	}
}

// fakeFeeds serves every source the watcher reads.
type fakeFeeds struct {
	advisories map[string]string // GitHub repository → its advisories (JSON)
	kev        []string
	vpatches   map[string]string // rule → its label
	osv        map[string][]string
	vulns      map[string]string
	// forge is what the Forgejo host answers, by path.
	forge map[string]string
	epss  string // every CVE's score; "0.25" when empty
	asked []string
}

func (f *fakeFeeds) score() string {
	if f.epss == "" {
		return "0.25"
	}
	return f.epss
}

func (f *fakeFeeds) serve(t *testing.T) Feeds {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.asked = append(f.asked, r.Method+" "+r.URL.Path)
		switch {
		case strings.HasPrefix(r.URL.Path, "/repos/"):
			repo := strings.TrimSuffix(strings.TrimPrefix(r.URL.Path, "/repos/"), "/security-advisories")
			body, ok := f.advisories[repo]
			if !ok {
				http.NotFound(w, r)
				return
			}
			io.WriteString(w, body)
		case r.URL.Path == "/kev":
			var list struct {
				Vulnerabilities []KEVEntry `json:"vulnerabilities"`
			}
			for _, c := range f.kev {
				list.Vulnerabilities = append(list.Vulnerabilities, KEVEntry{CVE: c, Vendor: "Vaultwarden", Product: "Vaultwarden", Name: "Vaultwarden " + c})
			}
			json.NewEncoder(w).Encode(list)
		case r.URL.Path == "/epss":
			var data []map[string]string
			for _, c := range strings.Split(r.URL.Query().Get("cve"), ",") {
				data = append(data, map[string]string{"cve": c, "epss": f.score()})
			}
			json.NewEncoder(w).Encode(map[string]any{"data": data})
		case r.URL.Path == "/hub":
			rules := map[string]any{}
			for name, label := range f.vpatches {
				rules[name] = map[string]any{"description": "Detects it.", "labels": map[string]any{"label": label,
					"classification": []string{"cve." + strings.TrimPrefix(name, "crowdsecurity/vpatch-")}}}
			}
			json.NewEncoder(w).Encode(map[string]any{"appsec-rules": rules})
		case r.URL.Path == "/v1/querybatch":
			var req struct {
				Queries []struct {
					Package struct {
						Purl string `json:"purl"`
					} `json:"package"`
					PageToken string `json:"page_token"`
				} `json:"queries"`
			}
			json.NewDecoder(r.Body).Decode(&req)
			var results []map[string]any
			for _, q := range req.Queries {
				// Two at a time, the token being where to go on from.
				ids := f.osv[q.Package.Purl]
				from, _ := strconv.Atoi(q.PageToken)
				res := map[string]any{}
				var vulns []map[string]string
				for _, id := range ids[from:min(from+2, len(ids))] {
					vulns = append(vulns, map[string]string{"id": id})
				}
				if res["vulns"] = vulns; from+2 < len(ids) {
					res["next_page_token"] = strconv.Itoa(from + 2)
				}
				results = append(results, res)
			}
			json.NewEncoder(w).Encode(map[string]any{"results": results})
		case strings.HasPrefix(r.URL.Path, "/v1/vulns/"):
			io.WriteString(w, f.vulns[strings.TrimPrefix(r.URL.Path, "/v1/vulns/")])
		case f.forge[r.URL.Path] != "":
			io.WriteString(w, f.forge[r.URL.Path])
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)
	return Feeds{HTTP: srv.Client(), GitHubAPI: srv.URL, OSVAPI: srv.URL, KEVURL: srv.URL + "/kev", EPSSAPI: srv.URL + "/epss", HubIndex: srv.URL + "/hub",
		ForgeURL: srv.URL}
}

// testRepo is a registry checkout with Vaultwarden at 1.34.3 and 1.34.4,
// and Forgejo (whose source isn't on GitHub).
func testRepo(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	for _, name := range []string{"vaultwarden", "forgejo"} {
		if err := os.CopyFS(filepath.Join(dir, "packages", name), os.DirFS(filepath.Join(pkgtest.Dir(), name))); err != nil {
			t.Fatal(err)
		}
	}
	data, _ := os.ReadFile(filepath.Join(dir, "packages", "vaultwarden", "1.34.3-roostack.1.yaml"))
	newer := strings.Replace(string(data), "version: 1.34.3-roostack.1", "version: 1.34.4-roostack.1", 1)
	os.WriteFile(filepath.Join(dir, "packages", "vaultwarden", "1.34.4-roostack.1.yaml"), []byte(newer), 0o644)
	return dir
}

// ghsa is a GitHub advisory as its API lists it.
func ghsa(id, cve, severity, vector, rng, patched string, updated time.Time) map[string]any {
	a := map[string]any{"ghsa_id": id, "summary": "lets anyone read every vault", "severity": severity,
		"html_url":     "https://github.com/dani-garcia/vaultwarden/security/advisories/" + id,
		"published_at": updated, "updated_at": updated, "cvss": map[string]any{"vector_string": vector, "score": 9.8},
		"vulnerabilities": []map[string]any{{"package": map[string]string{"name": "vaultwarden"}, "vulnerable_version_range": rng, "patched_versions": patched}}}
	if cve != "" {
		a["cve_id"] = cve
	}
	return a
}

// TestWatch: a run drafts a strong match (an exact registry version,
// critical) as an advisory the registry's build accepts, with what its
// pull request says, puts weaker ones in the state for the digest, skips
// what doesn't affect the registry and what's old, notes what it can't
// read, and never drafts the same problem twice. New entries on CISA's
// list and CrowdSec's rules that name a package are weak matches, after
// the first run has learnt the lists.
func TestWatch(t *testing.T) {
	now := time.Date(2026, 10, 23, 9, 0, 0, 0, time.UTC)
	critical := "CVSS:3.1/AV:N/AC:L/PR:N/UI:N/S:U/C:H/I:H/A:H"
	advs, _ := json.Marshal([]map[string]any{
		ghsa("GHSA-aaaa-bbbb-cccc", "CVE-2026-11111", "critical", critical, "< 1.34.4", "1.34.4", now.Add(-time.Hour)),
		ghsa("GHSA-dddd-eeee-ffff", "", "high", "CVSS:3.1/AV:N/AC:L/PR:L/UI:N/S:U/C:H/I:H/A:N", "<= 1.34.4", "", now.Add(-time.Hour)),
		ghsa("GHSA-llll-oooo-wwww", "", "medium", "CVSS:3.1/AV:N/AC:L/PR:L/UI:R/S:U/C:L/I:N/A:N", "<= 1.34.4", "", now.Add(-time.Hour)),
		ghsa("GHSA-gggg-hhhh-jjjj", "", "critical", critical, "< 1.0.0", "1.0.0", now.Add(-time.Hour)),
		ghsa("GHSA-mmmm-pppp-qqqq", "", "critical", critical, "< 1.34.4", "1.34.4", now.Add(-90*24*time.Hour)),
	})
	ff := &fakeFeeds{advisories: map[string]string{"dani-garcia/vaultwarden": string(advs), "caddyserver/caddy": "[]",
		"crowdsecurity/crowdsec": "[]", "restic/restic": "[]"},
		kev: []string{"CVE-2026-11111"}, vpatches: map[string]string{"crowdsecurity/vpatch-CVE-2020-1": "Old thing - RCE"}}
	dir := testRepo(t)
	repo, err := ReadRepo(dir)
	if err != nil {
		t.Fatal(err)
	}
	st := &State{Seen: map[string]string{}}
	w := &Watcher{Repo: repo, Feeds: ff.serve(t), State: st, Now: func() time.Time { return now }}
	res, err := w.Run(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Drafts) != 1 {
		t.Fatalf("drafts: %+v", res.Drafts)
	}
	d := res.Drafts[0]
	if d.Advisory != "2026-0001" || d.Package != "vaultwarden" || strings.Join(d.Affected, " ") != "1.34.3-roostack.1" ||
		d.Fixed != "1.34.4-roostack.1" || d.Severity != registry.SeverityCritical || !d.Exploited || !d.Urgent || d.EPSS != 0.25 ||
		d.Title != "Vaultwarden: lets anyone read every vault" || d.Branch != "watch/CVE-2026-11111" || d.Rule != RuleExploited {
		t.Errorf("draft: %+v", d)
	}
	for _, want := range []string{"**Urgent: critical, and being used in attacks.**", "**Why now:** it's being used in attacks.", "`vaultwarden`: `1.34.3-roostack.1`. Fixed in `1.34.4-roostack.1`",
		"CVE-2026-11111 is on CISA's list", "25.0% chance", "Before merging, check"} {
		if !strings.Contains(d.PRBody, want) {
			t.Errorf("the pull request lacks %q:\n%s", want, d.PRBody)
		}
	}
	// The draft is an advisory the registry's build accepts.
	ix, err := registry.Build(registry.BuildOptions{Repo: dir, Out: t.TempDir(), Now: now})
	if err != nil {
		t.Fatalf("the registry's build refused the draft: %v", err)
	}
	if got := ix.Advisories; len(got) != 1 || got[0].Severity != registry.SeverityCritical || !got[0].Exploited ||
		got[0].Affects["vaultwarden"].Fixed != "1.34.4-roostack.1" || len(got[0].CVEs) != 1 {
		t.Errorf("built: %+v", got)
	}
	if len(res.Weak) != 1 || res.Weak[0].ID != "GHSA-dddd-eeee-ffff" || res.Weak[0].Weak == "" || len(st.Pending) != 1 {
		t.Errorf("weak: %+v", res.Weak)
	}
	if st.Seen["GHSA-gggg-hhhh-jjjj"] != "doesn't affect the registry's versions" || st.Seen["CVE-2026-11111"] != "drafted 2026-0001" {
		t.Errorf("seen: %v", st.Seen)
	}
	if _, ok := st.Seen["GHSA-mmmm-pppp-qqqq"]; ok {
		t.Error("an old advisory was looked at")
	}
	notes := strings.Join(res.Notes, "\n")
	for _, want := range []string{"Forgejo: its releases on codeberg.org couldn't be read", "Roostack: roostack/roostack's advisories couldn't be read",
		"No bills of materials yet"} {
		if !strings.Contains(notes, want) {
			t.Errorf("notes lack %q:\n%s", want, notes)
		}
	}
	if st.Seen["GHSA-llll-oooo-wwww"] != "low" {
		t.Errorf("a low one should be nobody's work: %v", st.Seen)
	}
	if len(st.KEV) != 1 || len(st.VPatches) != 1 || !st.LastRun.Equal(now) {
		t.Errorf("state: %+v", st)
	}

	// The next run: nothing twice; a new CISA entry and a new CrowdSec rule
	// naming Vaultwarden are weak matches.
	repo, _ = ReadRepo(dir)
	ff.kev = append(ff.kev, "CVE-2026-22222")
	ff.vpatches["crowdsecurity/vpatch-CVE-2026-33333"] = "Vaultwarden - Account takeover"
	w = &Watcher{Repo: repo, Feeds: ff.serve(t), State: st, Now: func() time.Time { return now.Add(time.Hour) }}
	res, err = w.Run(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Drafts) != 0 || len(res.Weak) != 2 {
		t.Fatalf("second run: %+v %+v", res.Drafts, res.Weak)
	}
	for _, f := range res.Weak {
		if f.Concerns != "the Vaultwarden package" {
			t.Errorf("by name: %+v", f)
		}
	}
	if len(res.Tell) != 2 {
		t.Errorf("being used in attacks can't wait for Monday: %+v", res.Tell)
	}
	md, keep := Digest(st.Pending, repo, now, time.Time{})
	if len(keep) != 3 {
		t.Errorf("kept: %+v", keep)
	}
	for _, want := range []string{"[GHSA-dddd-eeee-ffff]", "[CVE-2026-22222]", "[crowdsecurity/vpatch-CVE-2026-33333]", "being used in attacks", "Not drafted because"} {
		if !strings.Contains(md, want) {
			t.Errorf("the digest lacks %q:\n%s", want, md)
		}
	}
	if md, _ := Digest(nil, repo, now, time.Time{}); md != "" {
		t.Error("an empty digest")
	}
}

// TestWatchBOMs: a library version in an image's bill of materials that
// OSV knows a critical problem in is an exact match for that package
// version, drafted.
func TestWatchBOMs(t *testing.T) {
	now := time.Date(2026, 10, 23, 9, 0, 0, 0, time.UTC)
	dir := testRepo(t)
	log4j := "pkg:maven/org.apache.logging.log4j/log4j-core@2.14.1"
	bom := filepath.Join(dir, BOMFile("vaultwarden", "1.34.3-roostack.1", "docker.io/vaultwarden/server:1.34.3@sha256:aa"))
	os.MkdirAll(filepath.Dir(bom), 0o755)
	os.WriteFile(bom, []byte(`{"image":"docker.io/vaultwarden/server:1.34.3@sha256:aa","artifacts":[{"purl":"`+log4j+`"},{"purl":"pkg:golang/example.com/x@1.0.0"}]}`), 0o644)
	vuln, _ := json.Marshal(map[string]any{"id": "GHSA-jfh8-c2jp-5v3q", "summary": "Remote code injection in Log4j",
		"aliases": []string{"CVE-2021-44228"}, "published": now.Add(-time.Hour),
		"severity": []map[string]string{{"type": "CVSS_V3", "score": "CVSS:3.1/AV:N/AC:L/PR:N/UI:N/S:C/C:H/I:H/A:H"}},
		"affected": []map[string]any{{"ranges": []map[string]any{{"events": []map[string]string{{"introduced": "2.0"}, {"fixed": "2.15.0"}}}}}}})
	ff := &fakeFeeds{advisories: map[string]string{"dani-garcia/vaultwarden": "[]"},
		osv: map[string][]string{log4j: {"GHSA-jfh8-c2jp-5v3q"}}, vulns: map[string]string{"GHSA-jfh8-c2jp-5v3q": string(vuln)}}
	repo, err := ReadRepo(dir)
	if err != nil {
		t.Fatal(err)
	}
	w := &Watcher{Repo: repo, Feeds: ff.serve(t), State: &State{Seen: map[string]string{}}, Now: func() time.Time { return now }}
	res, err := w.Run(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Drafts) != 1 {
		t.Fatalf("drafts: %+v, weak %+v, notes %v", res.Drafts, res.Weak, res.Notes)
	}
	d := res.Drafts[0]
	if d.Title != "Vaultwarden: Remote code injection in Log4j (in log4j-core 2.14.1)" || strings.Join(d.Affected, " ") != "1.34.3-roostack.1" ||
		d.FixedUpstream != "log4j-core 2.15.0" || d.Fixed != "" || d.Link != "https://osv.dev/vulnerability/GHSA-jfh8-c2jp-5v3q" {
		t.Errorf("draft: %+v", d)
	}
	if _, err := registry.Build(registry.BuildOptions{Repo: dir, Out: t.TempDir(), Now: now}); err != nil {
		t.Errorf("the registry's build refused the draft: %v", err)
	}
}

// TestWatchBOMsPerPackage: one OSV problem in two packages' images, each
// carrying its own version of the library, is a match for each that names
// its own library version. The digests of 2026-11-09 and 2026-11-16 named
// whichever image was read last for all of them (46 of the 154 OSV
// entries in the first named a version their package didn't carry).
func TestWatchBOMsPerPackage(t *testing.T) {
	now := time.Date(2026, 10, 23, 9, 0, 0, 0, time.UTC)
	dir := testRepo(t)
	vw, fj := "pkg:npm/node-forge@1.3.0", "pkg:npm/node-forge@1.4.0"
	for _, b := range []struct{ pkg, ver, image, purl string }{
		{"vaultwarden", "1.34.3-roostack.1", "docker.io/vaultwarden/server:1.34.3@sha256:aa", vw},
		{"forgejo", "15.0.9-roostack.1", "codeberg.org/forgejo/forgejo:15.0.9-rootless@sha256:bb", fj},
	} {
		path := filepath.Join(dir, BOMFile(b.pkg, b.ver, b.image))
		os.MkdirAll(filepath.Dir(path), 0o755)
		os.WriteFile(path, []byte(`{"image":"`+b.image+`","artifacts":[{"purl":"`+b.purl+`"}]}`), 0o644)
	}
	vuln, _ := json.Marshal(map[string]any{"id": "GHSA-rhr8-3pm8-cq29", "summary": "ASN.1 resource exhaustion", "aliases": []string{"CVE-2026-44444"}, "published": now.Add(-time.Hour),
		"affected": []map[string]any{{"ranges": []map[string]any{{"events": []map[string]string{{"introduced": "0"}, {"fixed": "1.4.1"}}}}}}})
	ff := &fakeFeeds{advisories: map[string]string{"dani-garcia/vaultwarden": "[]"}, kev: []string{"CVE-2026-44444"},
		osv: map[string][]string{vw: {"GHSA-rhr8-3pm8-cq29"}, fj: {"GHSA-rhr8-3pm8-cq29"}}, vulns: map[string]string{"GHSA-rhr8-3pm8-cq29": string(vuln)}}
	repo, err := ReadRepo(dir)
	if err != nil {
		t.Fatal(err)
	}
	w := &Watcher{Repo: repo, Feeds: ff.serve(t), State: &State{Seen: map[string]string{}}, Now: func() time.Time { return now }}
	res, err := w.Run(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]Finding{}
	if len(res.Drafts) != 1 {
		t.Fatalf("one problem in two packages is one draft: %+v", res.Drafts)
	}
	for _, f := range res.Drafts[0].Matches {
		got[f.Package] = f
	}
	for pkg, purl := range map[string]string{"vaultwarden": vw, "forgejo": fj} {
		f := got[pkg]
		lib := strings.Replace(strings.TrimPrefix(purl, "pkg:npm/"), "@", " ", 1)
		if f.Purl != purl || !strings.Contains(f.Source, purl) || !strings.HasSuffix(f.Title, "(in "+lib+")") {
			t.Errorf("%s: %+v", pkg, f)
		}
	}
}

// A GitHub advisory's patched versions read as a range, and the CVEs its
// text names are found.
func TestPatchedAndCVEs(t *testing.T) {
	for patched, want := range map[string]string{"1.37.0": ">= 1.37.0", "> 7.11.1": "> 7.11.1", ">= 2.0": ">= 2.0", "": ""} {
		if got := PatchedRange(patched); got != want {
			t.Errorf("PatchedRange(%q) = %q", patched, got)
		}
	}
	if InRange("7.11.1", PatchedRange("> 7.11.1")) || !InRange("7.12.0", PatchedRange("> 7.11.1")) {
		t.Error("> 7.11.1")
	}
	if got := CVEsIn("prior to 7.12 is vulnerable to CVE-2026-109618 & CVE-2026-109619 (CVE-2026-109618)."); strings.Join(got, " ") != "CVE-2026-109618 CVE-2026-109619" {
		t.Errorf("CVEsIn = %v", got)
	}
}

// Bills of materials are kept per image, listed by what still needs one,
// and compared with built_with by the registry's list's package URLs:
// what the images have that built_with doesn't name, and the other way
// round; names without package URLs aren't compared.
func TestBOMs(t *testing.T) {
	dir := testRepo(t)
	os.WriteFile(filepath.Join(dir, registry.BuiltWithFile), []byte(`
- { name: rust, title: Rust }
- { name: go, title: Go, purls: ["pkg:golang/stdlib"] }
- { name: ffmpeg, title: FFmpeg, purls: ["pkg:deb/debian/ffmpeg", "pkg:deb/debian/libavcodec*"] }
- { name: java, title: Java, purls: ["pkg:maven/"] }
- { name: postgres, title: PostgreSQL }
- { name: sqlite, title: SQLite }
`), 0o644)
	repo, err := ReadRepo(dir)
	if err != nil {
		t.Fatal(err)
	}
	all := repo.Images(false, false)
	newest := repo.Images(true, true)
	if len(newest) == 0 || len(all) <= len(newest) {
		t.Fatalf("images: all %v, newest %v", all, newest)
	}
	var vw Image
	for _, img := range newest {
		if img.Package == "vaultwarden" {
			vw = img
		}
	}
	if vw.Version != "1.34.4-roostack.1" || !strings.HasPrefix(vw.Image, "docker.io/vaultwarden/server:") {
		t.Fatalf("Vaultwarden's newest image: %+v", vw)
	}
	write := func(img Image, purls ...string) {
		var arts []Artifact
		for _, p := range purls {
			arts = append(arts, Artifact{Purl: p})
		}
		data, _ := json.Marshal(BOM{Image: img.Image, Artifacts: arts})
		path := filepath.Join(dir, BOMFile(img.Package, img.Version, img.Image))
		os.MkdirAll(filepath.Dir(path), 0o755)
		os.WriteFile(path, data, 0o644)
	}
	write(vw, "pkg:golang/stdlib@1.27.1", "pkg:deb/debian/libavcodec61@7.1.5?arch=amd64", "pkg:deb/debian/libsqlite3-0@3.46")
	repo, _ = ReadRepo(dir)
	for _, img := range repo.Images(true, true) {
		if img.Package == "vaultwarden" {
			t.Error("Vaultwarden's image is listed though it has a bill of materials")
		}
	}
	got := repo.CheckBOMs()
	var lines []string
	for _, m := range got {
		lines = append(lines, m.Package+" "+m.Name+" "+m.Found)
	}
	// Vaultwarden says rust (no package URLs: not compared); its image
	// has Go and FFmpeg, which it doesn't name; SQLite isn't compared.
	if strings.Join(lines, "|") != "vaultwarden go pkg:golang/stdlib@1.27.1|vaultwarden ffmpeg pkg:deb/debian/libavcodec61@7.1.5?arch=amd64" {
		t.Errorf("mismatches: %q", lines)
	}
	report := MismatchReport(got)
	if !strings.Contains(report, "**vaultwarden 1.34.4-roostack.1**: its images have `pkg:golang/stdlib@1.27.1`, but `built_with:` doesn't name `go` (Go)") {
		t.Errorf("report:\n%s", report)
	}
	if MismatchReport(nil) != "" {
		t.Error("a report with nothing in it")
	}
	for want, cases := range map[bool][][2]string{
		true:  {{"pkg:npm/sharp", "pkg:npm/sharp@0.35.5"}, {"pkg:maven/", "pkg:maven/org.x/y@1"}, {"pkg:deb/debian/libavcodec*", "pkg:deb/debian/libavcodec61@7"}},
		false: {{"pkg:npm/sharp", "pkg:npm/sharpie@1"}, {"pkg:deb/debian/git", "pkg:deb/debian/gitk@1"}},
	} {
		for _, c := range cases {
			if purlMatches(c[0], c[1]) != want {
				t.Errorf("purlMatches(%q, %q) != %v", c[0], c[1], want)
			}
		}
	}
}
