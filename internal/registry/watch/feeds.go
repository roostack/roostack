package watch

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
)

// Feeds are the free sources the watcher reads (docs/RED-BUTTON-PLAN.md
// §10.1.1), each at an address tests can replace.
type Feeds struct {
	HTTP *http.Client
	// GitHubToken, if set, is sent to GitHub's API (the registry's CI has
	// one): without it, GitHub allows 60 requests an hour.
	GitHubToken string
	GitHubAPI   string
	OSVAPI      string
	KEVURL      string
	EPSSAPI     string
	HubIndex    string
	// ForgeURL, in tests, stands in for every Forgejo host (forge.go).
	ForgeURL string
}

// DefaultFeeds are the real sources.
func DefaultFeeds() Feeds {
	return Feeds{
		HTTP:      &http.Client{Timeout: time.Minute},
		GitHubAPI: "https://api.github.com",
		OSVAPI:    "https://api.osv.dev",
		KEVURL:    "https://www.cisa.gov/sites/default/files/feeds/known_exploited_vulnerabilities.json",
		EPSSAPI:   "https://api.first.org/data/v1/epss",
		HubIndex:  "https://raw.githubusercontent.com/crowdsecurity/hub/master/.index.json",
	}
}

// get reads JSON from an address into out.
func (f Feeds) get(ctx context.Context, addr string, out any, header ...string) error {
	return f.do(ctx, http.MethodGet, addr, nil, out, header...)
}

func (f Feeds) do(ctx context.Context, method, addr string, body any, out any, header ...string) error {
	var rd io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			return err
		}
		rd = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, addr, rd)
	if err != nil {
		return err
	}
	req.Header.Set("User-Agent", "roostack-registry-watch")
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	for i := 0; i+1 < len(header); i += 2 {
		req.Header.Set(header[i], header[i+1])
	}
	resp, err := f.HTTP.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		msg, _ := io.ReadAll(io.LimitReader(resp.Body, 300))
		return fmt.Errorf("%s %s: %s: %s", method, addr, resp.Status, strings.TrimSpace(string(msg)))
	}
	return json.NewDecoder(resp.Body).Decode(out)
}

// GHSA is a GitHub security advisory, as a repository's advisories list it.
type GHSA struct {
	ID          string    `json:"ghsa_id"`
	CVE         string    `json:"cve_id"`
	Summary     string    `json:"summary"`
	Description string    `json:"description"`
	Severity    string    `json:"severity"`
	URL         string    `json:"html_url"`
	Published   time.Time `json:"published_at"`
	Updated     time.Time `json:"updated_at"`
	Withdrawn   time.Time `json:"withdrawn_at"`
	CVSSVector  string    `json:"-"`
	CVSSScore   float64   `json:"-"`
	Vulnerables []struct {
		Package struct {
			Name string `json:"name"`
		} `json:"package"`
		Range   string `json:"vulnerable_version_range"`
		Patched string `json:"patched_versions"`
	} `json:"vulnerabilities"`
}

// RepoAdvisories are a GitHub repository's published security
// advisories, most recently updated first.
func (f Feeds) RepoAdvisories(ctx context.Context, repo string) ([]GHSA, error) {
	var raw []struct {
		GHSA
		CVSS struct {
			Vector string  `json:"vector_string"`
			Score  float64 `json:"score"`
		} `json:"cvss"`
		Severities map[string]struct {
			Vector string  `json:"vector_string"`
			Score  float64 `json:"score"`
		} `json:"cvss_severities"`
	}
	header := []string{"Accept", "application/vnd.github+json", "X-GitHub-Api-Version", "2022-11-28"}
	if f.GitHubToken != "" {
		header = append(header, "Authorization", "Bearer "+f.GitHubToken)
	}
	addr := f.GitHubAPI + "/repos/" + repo + "/security-advisories?state=published&sort=updated&direction=desc&per_page=100"
	if err := f.get(ctx, addr, &raw, header...); err != nil {
		return nil, err
	}
	out := make([]GHSA, 0, len(raw))
	for _, r := range raw {
		a := r.GHSA
		a.CVSSVector, a.CVSSScore = r.CVSS.Vector, r.CVSS.Score
		for _, k := range []string{"cvss_v4", "cvss_v3"} {
			if s, ok := r.Severities[k]; ok && s.Vector != "" && a.CVSSVector == "" {
				a.CVSSVector, a.CVSSScore = s.Vector, s.Score
			}
		}
		out = append(out, a)
	}
	return out, nil
}

// KEVEntry is one of CISA's known exploited vulnerabilities.
type KEVEntry struct {
	CVE         string `json:"cveID"`
	Vendor      string `json:"vendorProject"`
	Product     string `json:"product"`
	Name        string `json:"vulnerabilityName"`
	Added       string `json:"dateAdded"`
	Description string `json:"shortDescription"`
}

// KEV is CISA's list of known exploited vulnerabilities, by CVE.
func (f Feeds) KEV(ctx context.Context) (map[string]KEVEntry, error) {
	var list struct {
		Vulnerabilities []KEVEntry `json:"vulnerabilities"`
	}
	if err := f.get(ctx, f.KEVURL, &list); err != nil {
		return nil, err
	}
	out := make(map[string]KEVEntry, len(list.Vulnerabilities))
	for _, v := range list.Vulnerabilities {
		out[v.CVE] = v
	}
	return out, nil
}

// EPSS is each CVE's chance of being exploited in the next 30 days,
// asked a hundred at a time.
func (f Feeds) EPSS(ctx context.Context, cves []string) (map[string]float64, error) {
	out := map[string]float64{}
	for len(cves) > 0 {
		n := min(len(cves), 100)
		var resp struct {
			Data []struct {
				CVE  string `json:"cve"`
				EPSS string `json:"epss"`
			} `json:"data"`
		}
		if err := f.get(ctx, f.EPSSAPI+"?cve="+url.QueryEscape(strings.Join(cves[:n], ",")), &resp); err != nil {
			return out, err
		}
		for _, d := range resp.Data {
			if v, err := strconv.ParseFloat(d.EPSS, 64); err == nil {
				out[d.CVE] = v
			}
		}
		cves = cves[n:]
	}
	return out, nil
}

// VPatch is one of CrowdSec's virtual-patch rules: usually written once
// an exploit is public.
type VPatch struct {
	Name, Label, Description string
	CVEs                     []string
}

// VPatches are the CrowdSec Hub's virtual-patch rules (appsec-rules named
// vpatch-*), by name.
func (f Feeds) VPatches(ctx context.Context) (map[string]VPatch, error) {
	var index struct {
		Rules map[string]struct {
			Description string `json:"description"`
			Labels      struct {
				Label          string   `json:"label"`
				Classification []string `json:"classification"`
			} `json:"labels"`
		} `json:"appsec-rules"`
	}
	if err := f.get(ctx, f.HubIndex, &index); err != nil {
		return nil, err
	}
	out := map[string]VPatch{}
	for name, r := range index.Rules {
		if !strings.Contains(name, "/vpatch-") {
			continue
		}
		v := VPatch{Name: name, Label: r.Labels.Label, Description: r.Description}
		for _, c := range r.Labels.Classification {
			if cve, ok := strings.CutPrefix(c, "cve."); ok {
				v.CVEs = append(v.CVEs, cve)
			}
		}
		out[name] = v
	}
	return out, nil
}

// OSVQuery asks OSV which known vulnerabilities affect each package URL
// with its version (pkg:maven/org.apache.logging.log4j/log4j-core@2.14.1),
// a thousand at a time: their IDs, by package URL. An answer with more than
// OSV gives at once (an old Chromium has thousands) is asked for page by
// page.
func (f Feeds) OSVQuery(ctx context.Context, purls []string) (map[string][]string, error) {
	type query struct {
		Package struct {
			Purl string `json:"purl"`
		} `json:"package"`
		PageToken string `json:"page_token,omitempty"`
	}
	var ask []query
	for _, p := range purls {
		var q query
		q.Package.Purl = p
		ask = append(ask, q)
	}
	out := map[string][]string{}
	for len(ask) > 0 {
		n := min(len(ask), 1000)
		req := struct {
			Queries []query `json:"queries"`
		}{ask[:n]}
		var resp struct {
			Results []struct {
				Vulns []struct {
					ID string `json:"id"`
				} `json:"vulns"`
				NextPageToken string `json:"next_page_token"`
			} `json:"results"`
		}
		if err := f.do(ctx, http.MethodPost, f.OSVAPI+"/v1/querybatch", req, &resp); err != nil {
			return out, err
		}
		var more []query
		for i, r := range resp.Results {
			if i >= n {
				break
			}
			q := ask[i]
			for _, v := range r.Vulns {
				out[q.Package.Purl] = append(out[q.Package.Purl], v.ID)
			}
			if r.NextPageToken != "" && r.NextPageToken != q.PageToken {
				q.PageToken = r.NextPageToken
				more = append(more, q)
			}
		}
		ask = append(ask[n:], more...)
	}
	return out, nil
}

// OSVVuln is a vulnerability's record in OSV, as the watcher needs it.
type OSVVuln struct {
	ID      string   `json:"id"`
	Summary string   `json:"summary"`
	Details string   `json:"details"`
	Aliases []string `json:"aliases"`
	// Upstream are the problems a distribution's record is about (Debian's
	// and Ubuntu's name their CVE here, not in aliases).
	Upstream         []string      `json:"upstream"`
	Severity         []OSVSeverity `json:"severity"`
	DatabaseSpecific struct {
		Severity string `json:"severity"`
	} `json:"database_specific"`
	Affected []struct {
		Package struct {
			Name string `json:"name"`
			Purl string `json:"purl"`
		} `json:"package"`
		Ranges []struct {
			Events []map[string]string `json:"events"`
		} `json:"ranges"`
		// Some records (Bitnami's) give the severity here.
		Severity []OSVSeverity `json:"severity"`
	} `json:"affected"`
	References []struct {
		URL string `json:"url"`
	} `json:"references"`
	Published time.Time `json:"published"`
	Withdrawn time.Time `json:"withdrawn"`
}

// OSVSeverity is a CVSS vector in an OSV record.
type OSVSeverity struct {
	Type  string `json:"type"`
	Score string `json:"score"`
}

// CVSS is the record's vector: the one that says the most people could
// use it, when there are several.
func (v *OSVVuln) CVSS() CVSS {
	all := slices.Clone(v.Severity)
	for _, a := range v.Affected {
		all = append(all, a.Severity...)
	}
	var best CVSS
	for _, s := range all {
		if !strings.HasPrefix(s.Type, "CVSS") {
			continue
		}
		c := ParseCVSS(s.Score, 0)
		if best == (CVSS{}) || c.Serious() && !best.Serious() || c.Anyone() && !best.Anyone() {
			best = c
		}
		best.Exploit = best.Exploit || c.Exploit
	}
	return best
}

// CVEs are the CVE IDs a record is about.
func (v *OSVVuln) CVEs() []string {
	out := recordCVEs(v.ID)
	for _, id := range slices.Concat(v.Aliases, v.Upstream) {
		if cveRe.MatchString(id) && !slices.Contains(out, id) {
			out = append(out, id)
		}
	}
	return out
}

var (
	distroCVERe  = regexp.MustCompile(`^(?:[A-Z]+-)?(CVE-[0-9]{4}-[0-9]{4,})$`)
	bitnamiCVERe = regexp.MustCompile(`^BIT-.+-([0-9]{4}-[0-9]{4,})$`)
)

// recordCVEs is the CVE a record's own ID names, if it does
// (DEBIAN-CVE-2026-125350, BIT-php-2026-109618).
func recordCVEs(id string) []string {
	if m := distroCVERe.FindStringSubmatch(id); m != nil {
		return []string{m[1]}
	}
	if m := bitnamiCVERe.FindStringSubmatch(id); m != nil {
		return []string{"CVE-" + m[1]}
	}
	return nil
}

// exploitHosts are where ready-made exploits are published, as records'
// references link to them.
var exploitHosts = []string{"exploit-db.com/exploits", "github.com/rapid7/metasploit-framework", "packetstorm", "github.com/projectdiscovery/nuclei-templates"}

// PublicExploit says whether the record links to a ready-made exploit.
func (v *OSVVuln) PublicExploit() bool {
	return slices.ContainsFunc(v.References, func(r struct {
		URL string `json:"url"`
	}) bool {
		return slices.ContainsFunc(exploitHosts, func(h string) bool { return strings.Contains(r.URL, h) })
	})
}

// OSVVuln reads one vulnerability's record.
func (f Feeds) OSVVuln(ctx context.Context, id string) (*OSVVuln, error) {
	var v OSVVuln
	if err := f.get(ctx, f.OSVAPI+"/v1/vulns/"+url.PathEscape(id), &v); err != nil {
		return nil, err
	}
	return &v, nil
}
