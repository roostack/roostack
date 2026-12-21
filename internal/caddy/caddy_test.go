package caddy

import (
	"encoding/json"
	"fmt"
	"net/netip"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	"roostack.cloud/roostack/internal/trust"
)

func TestSiteRejectsInjection(t *testing.T) {
	for _, r := range []Route{
		{ID: "a", Host: "x.example.com } evil {", Upstream: "a:1"},
		{ID: "a", Host: "x.example.com", Upstream: "a:1\nabort"},
		{ID: "a", Host: "x.example.com", Upstream: "a:1", MaxBodySize: "1GB #"},
	} {
		if _, err := Site("svc", []Route{r}); err == nil {
			t.Errorf("expected an error for %+v", r)
		}
	}
}

// A public route keeps its private paths home-only, then checks CrowdSec
// and the rate limits, all inside one route block so they run in order
// (docs/ASSUMPTIONS.md P2).
func TestPublicRoute(t *testing.T) {
	// A title Caddy or a template would misread loses those characters.
	site, err := Site("vw", []Route{{ID: "vw-web", Title: `Vault "{warden}"`, Host: "vault.example.com", Upstream: "169.254.1.3:20001",
		PrivatePaths: []string{"/admin"}, LoginPaths: []string{"/identity/connect/token"}}})
	if err != nil {
		t.Fatal(err)
	}
	want := `
@vw-web host vault.example.com
handle @vw-web {
	vars {
		roostack_name vw
		roostack_title "Vault warden"
		roostack_private no
	}
	@vw-web-private-paths {
		not {
			remote_ip PRIVATE
			not vars roostack_edge yes
		}
		path /admin /admin/*
	}
	route {
		abort @vw-web-private-paths
		request_header -Remote-User
		request_header -Remote-Email
		request_header -Remote-Name
		request_header -Remote-Groups
		crowdsec
		rate_limit {
			zone vw-web-login {
				match {
					path /identity/connect/token /identity/connect/token/*
				}
				key {remote_host}
				events 10
				window 1m
			}
			zone vw-web {
				key {remote_host}
				events 1000
				window 10s
			}
		}
		reverse_proxy 169.254.1.3:20001
	}
}
`
	want = strings.Replace(want, "PRIVATE", PrivateRanges, 1)
	if _, body, _ := strings.Cut(site, "\n"); body != want {
		t.Errorf("public route:\n%s\nwant:\n%s", body, want)
	}
	for _, r := range []Route{
		{ID: "a", Host: "x", Upstream: "a:1", PrivatePaths: []string{"/a b"}},
		{ID: "a", Host: "x", Upstream: "a:1", LoginPaths: []string{"login"}},
		{ID: "a", Host: "x", Upstream: "a:1", PrivatePaths: []string{"/a}"}},
	} {
		if _, err := Site("svc", []Route{r}); err == nil {
			t.Errorf("expected an error for %+v", r)
		}
	}
}

// TestPublicRouteWAF: with the WAF on, AppSec checks outside visitors'
// requests after the bans and the rate limits, just before the service
// (SPEC.md §6.10 item 4); home devices, and private routes, skip it.
func TestPublicRouteWAF(t *testing.T) {
	site, err := Site("vw", []Route{{ID: "vw-web", Host: "vault.example.com", Upstream: "169.254.1.3:20001", WAF: true,
		PrivateExcept: []string{"100.96.0.2/32"}},
		{ID: "vw-home", Host: "home.example.com", Upstream: "169.254.1.3:20002", Private: true, WAF: true}})
	if err != nil {
		t.Fatal(err)
	}
	want := `	@vw-web-outside not {
		remote_ip PRIVATE
		not vars roostack_edge yes
		not remote_ip 100.96.0.2/32
	}
	route {
		request_header -Remote-User
		request_header -Remote-Email
		request_header -Remote-Name
		request_header -Remote-Groups
		crowdsec
		rate_limit {
			zone vw-web {
				key {remote_host}
				events 1000
				window 10s
			}
		}
		vars roostack_waf yes
		appsec @vw-web-outside
		reverse_proxy 169.254.1.3:20001
	}
`
	want = strings.Replace(want, "PRIVATE", PrivateRanges, 1)
	if !strings.Contains(site, want) {
		t.Errorf("public route with the WAF:\n%s\nwant:\n%s", site, want)
	}
	if strings.Count(site, "appsec") != 1 || strings.Count(site, WAFVar) != 1 {
		t.Errorf("only the public route is checked:\n%s", site)
	}
	// Off: no AppSec at all.
	site, _ = Site("vw", []Route{{ID: "vw-web", Host: "vault.example.com", Upstream: "169.254.1.3:20001"}})
	if strings.Contains(site, "appsec") || strings.Contains(site, "-outside") || strings.Contains(site, WAFVar) {
		t.Errorf("the WAF turned off:\n%s", site)
	}
}

// TestPublicRouteBlocked: a paused route (SPEC.md §6.16) answers outside
// visitors with the paused page first thing in its route block, before
// private paths, CrowdSec, AppSec, the check link and the service, and
// lets home visitors through as before. A private route has nothing to
// pause.
func TestPublicRouteBlocked(t *testing.T) {
	site, err := Site("vw", []Route{{ID: "vw-web", Host: "vault.example.com", Upstream: "169.254.1.3:20001",
		PrivatePaths: []string{"/admin"}, CheckUpstream: "169.254.1.3:8480", Blocked: true}})
	if err != nil {
		t.Fatal(err)
	}
	want := `	@vw-web-outside not {
		remote_ip PRIVATE
		not vars roostack_edge yes
	}
	route {
		vars @vw-web-outside roostack_blocked yes
		error @vw-web-outside 503
		abort @vw-web-private-paths
`
	want = strings.Replace(want, "PRIVATE", PrivateRanges, 1)
	if !strings.Contains(site, want) {
		t.Errorf("paused public route:\n%s\nwant:\n%s", site, want)
	}
	if strings.Contains(site, "appsec") || !strings.Contains(site, "reverse_proxy 169.254.1.3:20001") {
		t.Errorf("home visitors still reach the service, and the WAF stays as it was (off):\n%s", site)
	}
	site, _ = Site("vw", []Route{{ID: "vw-web", Host: "vault.example.com", Upstream: "169.254.1.3:20001", Private: true, Blocked: true}})
	if strings.Contains(site, BlockedVar) || strings.Contains(site, "error") {
		t.Errorf("a private route isn't paused:\n%s", site)
	}
}

// TestMainAppSec: the bouncer's settings (its refusals as Caddy errors,
// for the refused page; AppSec failing open, a body cap), and the UI
// checked by AppSec when it's public.
func TestMainAppSec(t *testing.T) {
	c := MainConfig{Domain: "lab.example.com", DNSDirective: "dns cloudflare {env.DNS_API_TOKEN}",
		AdminUpstream: "169.254.1.3:8480", CrowdSecAPI: "http://169.254.1.3:8473", AppSecURL: "http://169.254.1.3:8475/"}
	main, err := Main(c)
	if err != nil {
		t.Fatal(err)
	}
	want := "\tcrowdsec {\n\t\tapi_url http://169.254.1.3:8473\n\t\tapi_key {env.CROWDSEC_API_KEY}\n\t\tticker_interval 15s\n\t\tenable_caddy_error\n" +
		"\t\tappsec_url http://169.254.1.3:8475/\n\t\tappsec_max_body_bytes 1048576\n\t\tappsec_fail_open\n\t}\n"
	if !strings.Contains(main, want) {
		t.Errorf("crowdsec block:\n%s", main)
	}
	if strings.Contains(main, "appsec @") {
		t.Error("a private UI is checked by AppSec")
	}
	c.AdminPublic = true
	if main, _ = Main(c); !strings.Contains(main, "appsec @roostack-admin-outside") {
		t.Errorf("a public UI isn't checked by AppSec:\n%s", main)
	}
	c.AppSecURL = "http://x/ {"
	if _, err := Main(c); err == nil {
		t.Error("an AppSec address that breaks the Caddyfile")
	}
}

// TestMainLocalCA: a test address's certificates come from Caddy's own
// certificate authority (SPEC.md §6.6), with no DNS challenge to check, and
// Caddy doesn't try to trust its root inside its own container.
func TestMainLocalCA(t *testing.T) {
	main, err := Main(MainConfig{Domain: "lab.localhost", DNSDirective: "issuer internal", LocalCA: true, AdminUpstream: "169.254.1.3:8480"})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(main, "# Generated by Roostack. Do not edit: changes will be overwritten.\n{\n\tskip_install_trust\n") ||
		!strings.Contains(main, "*.lab.localhost {\n\ttls {\n\t\tissuer internal\n\t}\n") || strings.Contains(main, "resolvers") {
		t.Errorf("a test address:\n%s", main)
	}
	if main, _ := Main(MainConfig{Domain: "lab.example.com", DNSDirective: "dns cloudflare {env.DNS_API_TOKEN}"}); strings.Contains(main, "skip_install_trust") {
		t.Errorf("a real address:\n%s", main)
	}
}

func TestMainNeedsDNS(t *testing.T) {
	if _, err := Main(MainConfig{Domain: "example.com"}); err == nil {
		t.Error("expected an error without a DNS directive")
	}
}

// TestCaddyAdapt checks generated config with a real Caddy binary built with
// the Cloudflare DNS plugin. It only runs when ROOSTACK_CADDY_BIN is set.
func TestCaddyAdapt(t *testing.T) {
	bin := os.Getenv("ROOSTACK_CADDY_BIN")
	if bin == "" {
		t.Skip("set ROOSTACK_CADDY_BIN to a caddy binary with the cloudflare DNS module")
	}
	dir := t.TempDir()
	main, err := Main(MainConfig{
		Domain: "lab.example.com", Email: "a@example.com", DNSDirective: "dns cloudflare {env.DNS_API_TOKEN}",
		AdminUpstream: "host.containers.internal:8480",
		CrowdSecAPI:   "http://169.254.1.3:8473", AppSecURL: "http://169.254.1.3:8475/", AccessLog: "/var/log/caddy/access.log",
		DomainItself: &DomainSite{Page: true, Public: true},
	})
	if err != nil {
		t.Fatal(err)
	}
	site, err := Site("svc", []Route{
		{ID: "svc-web", Host: "web.lab.example.com", Upstream: "roostack-svc-web:80", Private: true, MaxBodySize: "10GB"},
		{ID: "svc-api", Host: "api.lab.example.com", Upstream: "roostack-svc-api:8080",
			PrivatePaths: []string{"/admin", "/-/admin"}, LoginPaths: []string{"/login"}, MaxBodySize: "1GB",
			CheckUpstream: "169.254.1.3:8480", WAF: true},
		{ID: "svc-paused", Host: "paused.lab.example.com", Upstream: "roostack-svc-api:8080", WAF: true, Blocked: true},
		{ID: "svc-files", Host: "files.lab.example.com", Upstream: "roostack-svc-api:8080", Private: true,
			UploadPaths: []string{"/file", "/api/shares/*/files"}},
		{ID: "svc-tls", Host: "tls.lab.example.com", Upstream: "169.254.1.3:20003", Private: true, SelfSigned: true},
		{ID: "svc-walled", Host: "walled.lab.example.com", Upstream: "169.254.1.3:20004", Private: true,
			Wall: &Wall{Upstream: "169.254.1.3:8482", Service: "svc"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	os.MkdirAll(filepath.Join(dir, "sites"), 0o755)
	os.WriteFile(filepath.Join(dir, "Caddyfile"), []byte(main), 0o644)
	os.WriteFile(filepath.Join(dir, "sites", "svc.caddy"), []byte(site), 0o644)

	cmd := exec.Command(bin, "adapt", "--config", "Caddyfile")
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), "DNS_API_TOKEN=test", CrowdSecAPIKeyEnv+"=test")
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("caddy adapt failed: %v\n%s", err, out)
	}
	for _, want := range []string{`"web.lab.example.com"`, `"api.lab.example.com"`, `"*.lab.example.com"`, `"cloudflare"`,
		`"handler":"crowdsec"`, `"handler":"rate_limit"`, `"insecure_skip_verify":true`, `"/-/admin/*"`, `"crowdsec":{`, `"filename":"/var/log/caddy/access.log"`, `"path_regexp"`,
		`"handler":"appsec"`, `"appsec_url":"http://169.254.1.3:8475/"`, `"appsec_fail_open":true`, `"appsec_max_body_bytes":1048576`,
		`"enable_caddy_error":true`, `"roostack_waf":"yes"`, `"roostack_blocked":"yes"`, `"status_code":503`,
		`"lab.example.com"`, `"root":"/etc/caddy/domain"`, `script-src 'none'`,
		`"handle_response":[`, `"handler":"copy_response"`, `"vars_regexp":{"{http.reverse_proxy.header.Content-Type}"`,
		`"search_regexp":"^[^;]*"`, `"Content-Disposition":null`, `"/api/shares/*/files/*"`} {
		if !strings.Contains(string(out), want) {
			t.Errorf("adapted config missing %s", want)
		}
	}
	// The walled private route drops outside visitors before the wall
	// (docs/ASSUMPTIONS.md P21): Caddy keeps a route block's order, so
	// in its handlers the abort comes before forward_auth's check.
	var config any
	if err := json.Unmarshal(out, &config); err != nil {
		t.Fatal(err)
	}
	handlers := hostHandlers(config, "walled.lab.example.com")
	if i, j := strings.Index(handlers, `"abort":true`), strings.Index(handlers, `/check?service=svc`); i < 0 || j < 0 || j < i {
		t.Errorf("the walled private route checks the wall before dropping outside visitors:\n%s", handlers)
	}
}

// hostHandlers finds the route in Caddy's JSON config that matches host
// and gives its handlers, in the order Caddy runs them, as JSON.
func hostHandlers(v any, host string) string {
	switch v := v.(type) {
	case map[string]any:
		if match, ok := v["match"].([]any); ok {
			for _, m := range match {
				if hosts, ok := m.(map[string]any)["host"].([]any); ok && slices.Contains(hosts, any(host)) {
					b, _ := json.Marshal(v["handle"])
					return string(b)
				}
			}
		}
		for _, w := range v {
			if h := hostHandlers(w, host); h != "" {
				return h
			}
		}
	case []any:
		for _, w := range v {
			if h := hostHandlers(w, host); h != "" {
				return h
			}
		}
	}
	return ""
}

// TestEdge: the edge passes its public names through to the controller
// with a PROXY header, redirects plain HTTP for them, and nothing else
// (the config itself checked with Caddy: docs/ASSUMPTIONS.md Q11).
func TestWayInPass(t *testing.T) {
	out, err := Main(MainConfig{Domain: "smith.family", Pass: &EdgeConfig{Hosts: []string{"photos.smith.family", "vault.smith.family"},
		Upstream: "100.96.0.1:443"}})
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		"\tservers :443 {\n\t\tlistener_wrappers {\n\t\t\tlayer4 {\n",
		"\t\t\t\t@passed tls sni photos.smith.family vault.smith.family\n",
		"\t\t\t\t\t\tproxy_protocol v2\n\t\t\t\t\t\tupstream 100.96.0.1:443\n",
		"\t\t\t}\n\t\t\ttls\n\t\t}\n",
		"http://photos.smith.family, http://vault.smith.family {\n\tredir https://{host}{uri} 308\n}\n",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %q in\n%s", want, out)
		}
	}
	// Nothing public yet: nothing passed on.
	if out, _ := Main(MainConfig{Domain: "smith.family", Pass: &EdgeConfig{Upstream: "100.96.0.1:443"}}); strings.Contains(out, "layer4") || strings.Contains(out, "redir") {
		t.Errorf("no names:\n%s", out)
	}
	for _, bad := range []EdgeConfig{{Hosts: []string{"a b"}, Upstream: "100.96.0.1:443"}, {Hosts: []string{"*.x"}, Upstream: "100.96.0.1:443"},
		{Hosts: []string{"a.x"}, Upstream: "nowhere"}} {
		if _, err := Main(MainConfig{Domain: "smith.family", Pass: &bad}); err == nil {
			t.Errorf("accepted %+v", bad)
		}
	}
}

// TestEdgeFrom: with an edge, the controller believes PROXY headers from
// it alone, on its own listener (EdgePort), whose sites count every
// visitor as outside whatever address the header claims; port 443
// believes no header, and counts the edge's own address as outside
// (review H4).
func TestEdgeFrom(t *testing.T) {
	main, err := Main(MainConfig{Domain: "smith.family", DNSDirective: "dns cloudflare {env.X}", AdminUpstream: "169.254.1.3:8480",
		EdgeFrom: []string{"100.96.0.2/32"}, OldDomain: "old.family", OldDNSDirective: "dns cloudflare {env.X}"})
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		"\tservers :8474 {\n\t\tlistener_wrappers {\n\t\t\tproxy_protocol {\n\t\t\t\tallow 100.96.0.2/32\n\t\t\t\tfallback_policy reject\n\t\t\t}\n\t\t\ttls\n",
		"@roostack-admin-external not {\n\t\t\tremote_ip " + PrivateRanges + "\n\t\t\tnot vars roostack_edge yes\n\t\t\tnot remote_ip 100.96.0.2/32\n\t\t}",
		"\n*.smith.family {\n", "\n*.old.family {\n",
		"\n*.smith.family:8474 {\n\tvars roostack_edge yes\n", "\n*.old.family:8474 {\n\tvars roostack_edge yes\n",
	} {
		if !strings.Contains(main, want) {
			t.Errorf("missing %q in\n%s", want, main)
		}
	}
	if strings.Contains(main, "servers :443") || strings.Count(main, "proxy_protocol") != 1 {
		t.Errorf("port 443 believes PROXY headers:\n%s", main)
	}
	// The edge sites have no Roostack pages, and import the services.
	_, edgeSites, _ := strings.Cut(main, "*.smith.family:8474 {")
	if strings.Contains(edgeSites, "roostack-admin") || strings.Count(edgeSites, "import sites/*.caddy") != 2 {
		t.Errorf("edge sites:\n%s", edgeSites)
	}
	site, err := Site("photos", []Route{{ID: "photos", Host: "photos.smith.family", Upstream: "169.254.1.3:20000",
		PrivatePaths: []string{"/admin"}, PrivateExcept: []string{"100.96.0.2/32"}}})
	if err != nil {
		t.Fatal(err)
	}
	if want := "@photos-private-paths {\n\t\tnot {\n\t\t\tremote_ip " + PrivateRanges +
		"\n\t\t\tnot vars roostack_edge yes\n\t\t\tnot remote_ip 100.96.0.2/32\n\t\t}\n\t\tpath /admin /admin/*\n\t}"; !strings.Contains(site, want) {
		t.Errorf("private paths:\n%s", site)
	}
	if _, err := Main(MainConfig{Domain: "smith.family", DNSDirective: "dns x", EdgeFrom: []string{"nonsense"}}); err == nil {
		t.Error("accepted a bad edge address")
	}
	// Without an edge, there's no edge listener.
	plain, _ := Main(MainConfig{Domain: "smith.family", DNSDirective: "dns x", AdminUpstream: "169.254.1.3:8480"})
	if strings.Contains(plain, "proxy_protocol") || strings.Contains(plain, ":8474") ||
		!strings.Contains(plain, "@roostack-admin-external not {\n\t\t\tremote_ip "+PrivateRanges) {
		t.Errorf("without an edge:\n%s", plain)
	}
}

// TestPrivateRanges: Caddy's private list is the firewall's home network
// (internal/trust): an address is private to Caddy if and only if it's
// home, apart from loopback (Caddy's own, private_ranges), and IPv6
// link-local and fc00::/8, which only the firewall's set has (Caddy never
// lets in more than the firewall counts as home).
func TestPrivateRanges(t *testing.T) {
	want := "private_ranges 100.64.0.0/12 100.80.0.0/16 100.82.0.0/15 100.84.0.0/14 100.88.0.0/13 " +
		"100.97.0.0/16 100.98.0.0/15 100.104.0.0/13 100.112.0.0/12"
	if PrivateRanges != want {
		t.Errorf("PrivateRanges = %q, want %q", PrivateRanges, want)
	}
	// Caddy's private_ranges shorthand.
	var caddy []netip.Prefix
	for _, r := range strings.Fields(strings.Replace(PrivateRanges, "private_ranges",
		"192.168.0.0/16 172.16.0.0/12 10.0.0.0/8 127.0.0.1/8 fd00::/8 ::1/128", 1)) {
		caddy = append(caddy, netip.MustParsePrefix(r).Masked())
	}
	private := func(a netip.Addr) bool {
		for _, p := range caddy {
			if p.Contains(a) {
				return true
			}
		}
		return false
	}
	var samples []netip.Addr
	for _, p := range append(slices.Clone(trust.HomeRanges), trust.CGNATRange, trust.GuestRange, trust.RelayRange,
		trust.OverlayRange, trust.ServersRange, trust.DevicesRange, netip.MustParsePrefix("100.0.0.0/8"), netip.MustParsePrefix("2001:db8::/32")) {
		// Each range's first and last address, and the ones either side.
		first, last := p.Masked().Addr(), lastAddr(p)
		samples = append(samples, first, first.Prev(), last, last.Next())
	}
	for _, a := range samples {
		if !a.IsValid() || a.IsLoopback() || a.IsLinkLocalUnicast() || netip.MustParsePrefix("fc00::/8").Contains(a) {
			continue
		}
		if private(a) != trust.IsHome(a) {
			t.Errorf("%s: private to Caddy %v, home to the firewall %v", a, private(a), trust.IsHome(a))
		}
	}
}

// lastAddr is p's last address.
func lastAddr(p netip.Prefix) netip.Addr {
	b := p.Masked().Addr().AsSlice()
	for i := p.Bits(); i < len(b)*8; i++ {
		b[i/8] |= 0x80 >> (i % 8)
	}
	a, _ := netip.AddrFromSlice(b)
	return a
}

// A route naming the header its service reads the visitor's address from
// sets it from the connection, private or public.
func TestSelfSigned(t *testing.T) {
	site, err := Site("frigate", []Route{{ID: "frigate-web", Host: "frigate.example.com", Upstream: "169.254.1.3:20003",
		Private: true, SelfSigned: true}})
	if err != nil {
		t.Fatal(err)
	}
	want := "reverse_proxy https://169.254.1.3:20003 {\n\t\t\ttransport http {\n\t\t\t\ttls_insecure_skip_verify\n\t\t\t}\n"
	if !strings.Contains(site, want) {
		t.Errorf("no HTTPS upstream:\n%s", site)
	}
}

func TestClientIPHeader(t *testing.T) {
	for _, private := range []bool{true, false} {
		site, err := Site("vw", []Route{{ID: "vw-web", Host: "vault.example.com", Upstream: "169.254.1.3:20001",
			Private: private, ClientIPHeader: "X-Real-IP"}})
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(site, "reverse_proxy 169.254.1.3:20001 {\n") || !strings.Contains(site, "\theader_up X-Real-IP {remote_host}\n") {
			t.Errorf("private %v: no X-Real-IP header:\n%s", private, site)
		}
	}
	if _, err := Site("vw", []Route{{ID: "vw-web", Host: "h", Upstream: "u:1", Private: true, ClientIPHeader: "X-Real-IP {x}"}}); err == nil {
		t.Error("a header name with spaces or braces must be refused")
	}
}

// Upload paths (SPEC.md §8.1, "Uploaded files as downloads"): their
// requests go to a reverse_proxy of their own, first in a route block,
// whose answers become downloads unless they're InlineTypes; the rest go
// to the service as before. Private, public and walled routes alike.
func TestUploadPaths(t *testing.T) {
	site, err := Site("memos", []Route{{ID: "memos-web", Host: "memos.example.com", Upstream: "169.254.1.3:20004", Private: true,
		UploadPaths: []string{"/file/attachments", "/api/shares/*/files"}, ClientIPHeader: "X-Real-IP"}})
	if err != nil {
		t.Fatal(err)
	}
	want := `		request_header -Remote-Groups
		route {
			@memos-web-uploads path /file/attachments /file/attachments/* /api/shares/*/files /api/shares/*/files/*
			reverse_proxy @memos-web-uploads 169.254.1.3:20004 {
				header_up X-Real-IP {remote_host}
				handle_response {
					@memos-web-download not vars_regexp {http.reverse_proxy.header.Content-Type} ` + "`" + InlineTypes + "`" + `
					header @memos-web-download >Content-Disposition "^[^;]*" "attachment"
					header @memos-web-download ?Content-Disposition "attachment"
					header >X-Content-Type-Options "nosniff"
					copy_response
				}
			}
			reverse_proxy 169.254.1.3:20004 {
				header_up X-Real-IP {remote_host}
			}
		}
	}
}
`
	if !strings.HasSuffix(site, want) {
		t.Errorf("private route with upload paths:\n%s\nwant the end:\n%s", site, want)
	}
	wall := &Wall{Upstream: "169.254.1.3:8482", Service: "memos"}
	for _, r := range []Route{
		{ID: "memos-web", Host: "memos.example.com", Upstream: "169.254.1.3:20004", WAF: true, UploadPaths: []string{"/file"}},
		{ID: "memos-web", Host: "memos.example.com", Upstream: "169.254.1.3:20004", Private: true, Wall: wall, UploadPaths: []string{"/file"}},
	} {
		site, err := Site("memos", []Route{r})
		if err != nil {
			t.Fatal(err)
		}
		// After the bans, limits, AppSec and the wall, and the rest
		// passed on after them.
		i, j := strings.Index(site, "reverse_proxy @memos-web-uploads"), strings.LastIndex(site, "reverse_proxy 169.254.1.3:20004")
		if k := max(strings.Index(site, "appsec"), strings.Index(site, "forward_auth")); i < 0 || j < i || k < 0 || i < k {
			t.Errorf("route %+v:\n%s", r, site)
		}
	}
	if _, err := Site("x", []Route{{ID: "x", Host: "x", Upstream: "a:1", UploadPaths: []string{"/a`b"}}}); err == nil {
		t.Error("an upload path that could break out of the Caddyfile must be refused")
	}
}

// InlineTypes shows only plain images, audio, video and text, whatever
// their letter case and parameters; everything else is a download.
func TestInlineTypes(t *testing.T) {
	re := regexp.MustCompile(InlineTypes)
	for _, ct := range []string{"image/png", "IMAGE/PNG", "image/jpeg; charset=binary", " image/webp", "video/mp4", "audio/ogg; codecs=opus",
		"text/plain", "text/plain; charset=utf-8", "image/vnd.microsoft.icon"} {
		if !re.MatchString(ct) {
			t.Errorf("%q should be shown", ct)
		}
	}
	for _, ct := range []string{"text/html", "TEXT/HTML; charset=utf-8", "image/svg+xml", "Image/SVG+XML", "application/xhtml+xml",
		"text/xml", "application/xml", "video/x+xml", "application/pdf", "text/plain,text/html", "image/png, text/html", "",
		"<nil>", "application/octet-stream", "text/javascript", "image/png-x", "multipart/x-mixed-replace"} {
		if re.MatchString(ct) {
			t.Errorf("%q should be a download", ct)
		}
	}
}

// The status page is served at status.<domain> from its folder, at the
// current address only (SPEC.md §6.15), and not at all while it's off.
func TestStatusPage(t *testing.T) {
	c := MainConfig{Domain: "smith.family", DNSDirective: "dns cloudflare {env.X}", AdminUpstream: "169.254.1.3:8480",
		OldDomain: "old.family", OldDNSDirective: "dns cloudflare {env.X}", StatusPage: true}
	main, err := Main(c)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Count(main, "@status host status.smith.family") != 1 || strings.Contains(main, "status.old.family") ||
		!strings.Contains(main, "root * "+StatusPageDir) {
		t.Errorf("status page:\n%s", main)
	}
	c.StatusPage = false
	if main, _ = Main(c); strings.Contains(main, "@status") {
		t.Errorf("served while off:\n%s", main)
	}
}

// The domain itself (SPEC.md §5.3): in the site block only when it's
// served; home-only unless public, when CrowdSec's bans apply; a
// redirect, the simple page with no scripts, or a 404; through an edge
// only when public; at the old address too.
func TestDomainItself(t *testing.T) {
	c := MainConfig{Domain: "smith.family", DNSDirective: "dns cloudflare {env.X}", AdminUpstream: "169.254.1.3:8480",
		OldDomain: "old.family", OldDNSDirective: "dns cloudflare {env.X}", EdgeFrom: []string{"100.96.0.2/32"}}
	main, err := Main(c)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(main, "*.smith.family, smith.family") || strings.Contains(main, "@domain-itself") {
		t.Errorf("served while left alone:\n%s", main)
	}

	c.DomainItself = &DomainSite{Redirect: "https://my.smith.family/"}
	main, _ = Main(c)
	edge := main[strings.Index(main, fmt.Sprintf("*.smith.family:%d", EdgePort)):]
	if !strings.Contains(main, "*.smith.family, smith.family {") || !strings.Contains(main, "*.old.family, old.family {") ||
		!strings.Contains(main, "@domain-itself host smith.family\n") || !strings.Contains(main, "abort @domain-itself-external") ||
		!strings.Contains(main, "redir https://my.smith.family/ 302") || strings.Contains(main, "crowdsec") ||
		strings.Contains(edge, "@domain-itself") || strings.Contains(edge, fmt.Sprintf("smith.family:%d, smith.family:%d", EdgePort, EdgePort)) {
		t.Errorf("home-only redirect:\n%s", main)
	}

	c.DomainItself, c.CrowdSecAPI = &DomainSite{Page: true, Public: true}, "http://169.254.1.3:8473"
	main, _ = Main(c)
	edge = main[strings.Index(main, fmt.Sprintf("*.smith.family:%d", EdgePort)):]
	if strings.Contains(main, "abort @domain-itself-external") || !strings.Contains(main, "route {\n\t\t\tcrowdsec\n\t\t\theader Content-Security-Policy") ||
		!strings.Contains(main, "root * "+DomainPageDir) || !strings.Contains(edge, "@domain-itself host smith.family") {
		t.Errorf("public page:\n%s", main)
	}

	c.DomainItself = &DomainSite{}
	if main, _ = Main(c); !strings.Contains(main, "route {\n\t\t\tabort @domain-itself-external\n\t\t\terror 404") {
		t.Errorf("a service that isn't there:\n%s", main)
	}
	c.DomainItself = &DomainSite{Redirect: "https://x.example/{http.request.uri}"}
	if _, err := Main(c); err == nil {
		t.Error("a placeholder was let through")
	}
}

// A walled route (SPEC.md §5.2): in one route block, visitors' Remote-*
// headers removed, the sign-in callback, forward auth outside the bypass
// paths, and the cookie kept from the service.
func TestWall(t *testing.T) {
	wall := &Wall{Upstream: "169.254.1.3:8482", Service: "pdf", Bypass: []string{"/api"}}
	site, err := Site("pdf", []Route{{ID: "pdf-web", Host: "pdf.example.com", Upstream: "169.254.1.3:20003", Private: true, Wall: wall}})
	if err != nil {
		t.Fatal(err)
	}
	want := `	route {
		abort @pdf-web-external
		request_header -Remote-User
		request_header -Remote-Email
		request_header -Remote-Name
		request_header -Remote-Groups
		handle /.roostack/sign-in/* {
			reverse_proxy 169.254.1.3:8482
		}
		@pdf-web-walled not path /api /api/*
		forward_auth @pdf-web-walled 169.254.1.3:8482 {
			uri /check?service=pdf
			copy_headers Remote-User Remote-Email Remote-Name Remote-Groups
		}
		reverse_proxy 169.254.1.3:20003 {
			header_up Cookie "roostack_sso=[^;]*;?[ ]*" ""
		}
	}
}
`
	if !strings.HasSuffix(site, want) {
		t.Errorf("walled route:\n%s\nwant the end:\n%s", site, want)
	}
	// Public: the same, after the bans, limits and AppSec.
	site, err = Site("pdf", []Route{{ID: "pdf-web", Host: "pdf.example.com", Upstream: "169.254.1.3:20003", WAF: true, Wall: wall}})
	if err != nil {
		t.Fatal(err)
	}
	if i, j := strings.Index(site, "appsec"), strings.Index(site, "forward_auth"); i < 0 || j < i {
		t.Errorf("public walled route:\n%s", site)
	}
	for _, w := range []*Wall{{Upstream: "a:1"}, {Upstream: "a:1", Service: "x&y"}, {Upstream: "a:1", Service: "x", Bypass: []string{"/a*"}}} {
		if _, err := Site("x", []Route{{ID: "x", Host: "x", Upstream: "a:1", Wall: w}}); err == nil {
			t.Errorf("expected an error for %+v", w)
		}
	}
}

// The sign-in page's site: private, or public with the login limit.
func TestSignInSite(t *testing.T) {
	for _, public := range []bool{false, true} {
		main, err := Main(MainConfig{Domain: "lab.example", DNSDirective: "dns cloudflare {env.CF}", AdminUpstream: "169.254.1.3:8480",
			SignIn: &SignInSite{Host: "my.lab.example", Upstream: "169.254.1.3:8482", Public: public, Containers: []string{"169.254.1.2"}}})
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(main, "@roostack-sign-in host my.lab.example") || !strings.Contains(main, "reverse_proxy 169.254.1.3:8482") {
			t.Errorf("public %v:\n%s", public, main)
		}
		if got := strings.Contains(main, "zone roostack-sign-in-login"); got != public {
			t.Errorf("public %v: login limit %v", public, got)
		}
		// Apps' secrets are checked at /token: a limit of its own (the
		// security review of 2026-11-19, M2).
		_, token, _ := strings.Cut(main, "zone roostack-sign-in-token {")
		token, _, _ = strings.Cut(token, "}\n\t\t\t}")
		if got := strings.Contains(token, "path /token /token/*") && strings.Contains(token, "events 60"); got != public {
			t.Errorf("public %v: token limit %v", public, got)
		}
		if got := strings.Contains(main, "abort @roostack-sign-in-external"); got == public {
			t.Errorf("public %v: kept to home %v", public, got)
		}
		if got := strings.Contains(main, "remote_ip "+PrivateRanges+" 169.254.1.2\n"); got == public {
			t.Errorf("public %v: this server's containers let in %v", public, got)
		}
	}
}

// A server's live view (SPEC.md §6.15.1): at its own address, behind the
// wall, from home only unless Roostack's own pages are public, and never
// through an edge.
func TestGlancesSite(t *testing.T) {
	c := MainConfig{Domain: "lab.example", DNSDirective: "dns cloudflare {env.CF}", AdminUpstream: "169.254.1.3:8480",
		EdgeFrom: []string{"100.96.0.2/32"},
		Glances: []GlancesSite{{Host: "glances-vps.lab.example", Upstream: "100.96.0.3:61208",
			Wall: Wall{Upstream: "169.254.1.3:8482", Service: "roostack-glances-n-3"}}}}
	main, err := Main(c)
	if err != nil {
		t.Fatal(err)
	}
	edge := main[strings.Index(main, fmt.Sprintf("*.lab.example:%d", EdgePort)):]
	if !strings.Contains(main, "@roostack-glances-1 host glances-vps.lab.example") || !strings.Contains(main, "abort @roostack-glances-1-external") ||
		!strings.Contains(main, "uri /check?service=roostack-glances-n-3") || !strings.Contains(main, "reverse_proxy 100.96.0.3:61208") ||
		strings.Contains(edge, "glances") {
		t.Errorf("live view:\n%s", main)
	}
	c.AdminPublic = true
	if main, _ = Main(c); strings.Contains(main, "abort @roostack-glances-1-external") || !strings.Contains(main, "forward_auth") {
		t.Errorf("public:\n%s", main)
	}
}

// A value with any kind of space, a control character, a quote of either
// kind or a backslash is refused: Caddy splits words at every kind of
// space, so a no-break space would add a word to a line.
func TestRouteRejectsOddSpaces(t *testing.T) {
	for _, bad := range []string{"a b", "a b", "a\rb", "a\vb", "a`b", `a\b`, "a\x00b"} {
		for _, r := range []Route{
			{ID: "x", Host: bad, Upstream: "a:1"},
			{ID: "x", Host: "x", Upstream: "a:1", MaxBodySize: bad},
			{ID: "x", Host: "x", Upstream: "a:1", LoginPaths: []string{"/" + bad}},
			{ID: "x", Host: "x", Upstream: "a:1", Wall: &Wall{Upstream: "a:1", Service: bad}},
		} {
			if _, err := Site("x", []Route{r}); err == nil {
				t.Errorf("%q was let through: %+v", bad, r)
			}
		}
	}
}

// A server serving directly: its public names share a site with Let's
// Encrypt's own challenges, and each private name served at home has its
// own with a DNS challenge through its Roostack (SPEC.md §10.5).
func TestMainServedDirectly(t *testing.T) {
	c := MainConfig{Domain: "smith.family", Hosts: []string{"git.smith.family"}, HomeHosts: []string{"wiki.smith.family"},
		HomeDNS: "http://169.254.1.3:8483"}
	out, err := Main(c)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"\ngit.smith.family {\n", "\nwiki.smith.family {\n", "dns acmedns {", `subdomain "wiki.smith.family"`,
		`server_url "http://169.254.1.3:8483"`, "resolvers "} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %q:\n%s", want, out)
		}
	}
	if strings.Count(out, "dns acmedns") != 1 || strings.Contains(out, "*.smith.family") {
		t.Errorf("only the private name has a DNS challenge, and no wildcard:\n%s", out)
	}
	for _, bad := range []MainConfig{
		{Domain: "smith.family", HomeHosts: []string{"wiki.smith.family"}},
		{Domain: "smith.family", Hosts: []string{"git.other.family"}},
		{Domain: "smith.family", Hosts: []string{"git.smith.family"}, AdminUpstream: "169.254.1.3:8480"},
	} {
		if _, err := Main(bad); err == nil {
			t.Errorf("accepted %+v", bad)
		}
	}
	// On a test address, Caddy's own authority signs them all.
	c.DNSDirective = "issuer internal"
	if out, _ := Main(c); strings.Contains(out, "acmedns") || strings.Count(out, "issuer internal") != 2 {
		t.Errorf("a test address:\n%s", out)
	}
}

// A way in serves its own names, passes the names another server serves
// itself straight to it, and the rest to the controller (SPEC.md §10.5).
func TestEdgeDirect(t *testing.T) {
	out, err := Main(MainConfig{Domain: "smith.family", Hosts: []string{"wiki.smith.family"}, Pass: &EdgeConfig{
		Hosts: []string{"git.smith.family", "photos.smith.family"}, Upstream: "100.96.0.1:443",
		Direct: map[string][]string{"100.96.0.2:443": {"photos.smith.family"}}}})
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"@direct1 tls sni photos.smith.family", "upstream 100.96.0.2:443", "@passed tls sni git.smith.family",
		"upstream 100.96.0.1:443", "\nwiki.smith.family {\n"} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %q:\n%s", want, out)
		}
	}
	if strings.Index(out, "@direct1") > strings.Index(out, "@passed") || strings.Contains(out, "sni wiki") {
		t.Errorf("a server's own names come first, and the way in's own aren't passed on:\n%s", out)
	}
	if _, err := Main(MainConfig{Domain: "smith.family", Pass: &EdgeConfig{Hosts: []string{"git.smith.family"}, Upstream: "100.96.0.1:443",
		Direct: map[string][]string{"100.96.0.2:443": {"other.smith.family"}}}}); err == nil {
		t.Error("a direct name that isn't public")
	}
}

// A server serving directly behind the lab's edge serves its public
// names on the edge listener too, believing only the edge's PROXY header.
func TestMainDirectThroughEdge(t *testing.T) {
	out, err := Main(MainConfig{Domain: "smith.family", Hosts: []string{"photos.smith.family"}, EdgeFrom: []string{"100.96.0.3/32"}})
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"servers :8474", "allow 100.96.0.3/32", "\nphotos.smith.family {\n", "\nphotos.smith.family:8474 {\n",
		"vars " + EdgeVar + " yes"} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %q:\n%s", want, out)
		}
	}
}

// TestAbortRunsFirst: wherever an abort drops outside visitors, nothing
// can answer them before it (docs/ASSUMPTIONS.md P2, P21). Caddy sorts
// the directives in a block by its own order, not as written, and runs
// route, handle and redir before abort, so an abort can only sit next to
// directives Caddy runs after it, or first in a route block, which runs
// in the order written. Checked on every private and public route Site
// and Main write.
func TestAbortRunsFirst(t *testing.T) {
	// The layout that let outsiders through the wall (seen 2026-12-21)
	// is caught.
	if err := abortsFirst("handle @a {\n\t@a-external not {\n\t\tremote_ip 10.0.0.0/8\n\t}\n\tabort @a-external\n" +
		"\troute {\n\t\tforward_auth a:1 {\n\t\t\turi /check\n\t\t}\n\t\treverse_proxy b:1\n\t}\n}\n"); err == nil {
		t.Error("an abort beside a route block wasn't caught")
	}
	if err := abortsFirst("route {\n\treverse_proxy @x a:1\n\tabort @y\n}\n"); err == nil {
		t.Error("an abort after a handler in a route block wasn't caught")
	}

	wall := Wall{Upstream: "169.254.1.3:8482", Service: "svc", Bypass: []string{"/api"}}
	var routes []Route
	for i, r := range []Route{
		{Private: true},
		{Private: true, Off: true},
		{Private: true, Wall: &wall},
		{Private: true, Wall: &wall, UploadPaths: []string{"/file"}, MaxBodySize: "1GB", ClientIPHeader: "X-Real-IP"},
		{Private: true, MaxBodySize: "1GB", SelfSigned: true, PrivateExcept: []string{"100.96.0.2/32"}},
		{Off: true},
		{PrivatePaths: []string{"/admin"}, WAF: true, Blocked: true, Wall: &wall},
		{PrivatePaths: []string{"/admin"}, LoginPaths: []string{"/login"}, CheckUpstream: "169.254.1.3:8480"},
	} {
		r.ID, r.Host, r.Upstream = fmt.Sprintf("svc-%d", i), fmt.Sprintf("s%d.example.com", i), "169.254.1.3:20001"
		routes = append(routes, r)
	}
	site, err := Site("svc", routes)
	if err != nil {
		t.Fatal(err)
	}
	if err := abortsFirst(site); err != nil {
		t.Errorf("%v in\n%s", err, site)
	}

	for _, public := range []bool{false, true} {
		c := MainConfig{Domain: "smith.family", DNSDirective: "dns cloudflare {env.X}", AdminUpstream: "169.254.1.3:8480",
			OldDomain: "old.family", OldDNSDirective: "dns cloudflare {env.X}", EdgeFrom: []string{"100.96.0.2/32"},
			CrowdSecAPI: "http://169.254.1.3:8473", AdminPublic: public,
			SignIn:       &SignInSite{Host: "my.smith.family", Upstream: "169.254.1.3:8482", Public: public},
			Glances:      []GlancesSite{{Host: "live-1.smith.family", Upstream: "169.254.1.3:61208", Wall: wall}},
			DomainItself: &DomainSite{Page: true, Public: public}}
		main, err := Main(c)
		if err != nil {
			t.Fatal(err)
		}
		if !public && strings.Count(main, "abort @") < 4 { // the UI, sign-in, live view and domain
			t.Fatalf("too few aborts to check in\n%s", main)
		}
		if err := abortsFirst(main); err != nil {
			t.Errorf("public %v: %v in\n%s", public, err, main)
		}
	}
}

// besideAbort are the directives Caddy runs after abort, or that don't
// answer a request, so they may share a block with one.
var besideAbort = []string{"vars", "abort", "error", "respond", "reverse_proxy", "file_server", "request_header", "request_body"}

// abortsFirst reads a generated Caddyfile's blocks from its lines and
// says where an abort could be skipped: beside a directive Caddy runs
// before it, or in a route block after anything but a matcher or another
// refusal.
func abortsFirst(caddyfile string) error {
	type block struct {
		head  string
		lines []string // each directive's first word
	}
	stack := []*block{{head: "top"}}
	for n, line := range strings.Split(caddyfile, "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		top := stack[len(stack)-1]
		if line == "}" {
			if err := checkAbort(top.head, top.lines); err != nil {
				return fmt.Errorf("line %d: %w", n+1, err)
			}
			stack = stack[:len(stack)-1]
			continue
		}
		top.lines = append(top.lines, strings.Fields(line)[0])
		if strings.HasSuffix(line, "{") {
			stack = append(stack, &block{head: line})
		}
	}
	return nil
}

func checkAbort(head string, words []string) error {
	if !slices.Contains(words, "abort") {
		return nil
	}
	inRoute := head == "route {"
	for _, w := range words {
		if strings.HasPrefix(w, "@") {
			continue // a matcher, not a directive
		}
		if inRoute {
			switch w {
			case "abort":
				return nil
			case "vars", "error": // a paused route's 503, which refuses too
				continue
			}
			return fmt.Errorf("%q comes before abort in a route block", w)
		}
		if !slices.Contains(besideAbort, w) {
			return fmt.Errorf("%q is beside an abort in %q: Caddy would run it first", w, head)
		}
	}
	return nil
}
