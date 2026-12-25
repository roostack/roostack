// Package caddy generates Caddy configuration (SPEC.md §6.5): a main
// Caddyfile with one wildcard site, and one snippet per service that routes
// its subdomains.
//
// Layout inside the Caddy container (see docs/ASSUMPTIONS.md D1):
//
//	/etc/caddy/Caddyfile        main config (Main)
//	/etc/caddy/sites/<svc>.caddy per-service handlers (Site)
package caddy

import (
	"cmp"
	"errors"
	"fmt"
	"maps"
	"net/netip"
	"slices"
	"strings"
	"unicode"

	"roostack.cloud/roostack/internal/trust"
)

// PrivateRanges are the client networks allowed to reach private routes
// in a lab at home: Caddy's private_ranges (RFC1918, loopback, ULA) plus
// the home network's part of the CGNAT range 100.64.0.0/10 (Tailscale),
// from trust.HomeRanges, the firewall's home network too (SPEC.md §6.10;
// docs/ASSUMPTIONS.md C4/C5).
var PrivateRanges = privateRanges()

func privateRanges() string {
	out := []string{"private_ranges"}
	for _, p := range trust.HomeRanges {
		if trust.CGNATRange.Overlaps(p) {
			out = append(out, p.String())
		}
	}
	return strings.Join(out, " ")
}

// EdgePort is where the lab's edges reach the controller's Caddy (SPEC.md
// §10.5): a listener of its own, which believes their PROXY headers and
// whose sites count every visitor as outside, so a header claiming a home
// address reaches nothing private (review H4). The firewall sends edges'
// connections to 443 here.
const EdgePort = trust.EdgePort

// EdgeVar is set on requests that came through an edge (the edge
// listener's sites), and every private check counts them as outside.
const EdgeVar = "roostack_edge"

// CertResolvers are the DNS resolvers Caddy checks a certificate's DNS
// challenge with before asking Let's Encrypt to look (the tls block's
// "resolvers"): public ones first, since the check is only of what the
// internet sees, then pasta's forwarder to the host's own resolver for a
// network that blocks outside DNS (Caddy tries them in turn). A home
// router's resolver had kept a domain's old name servers for hours after
// the domain moved to another DNS host, refreshing them from the old
// host, so the challenge's record was never seen (VM3, 2026-10-14;
// docs/ASSUMPTIONS.md D3).
const CertResolvers = "1.1.1.1 9.9.9.9 169.254.1.1"

// ThisServerOnly is who reaches private routes in a lab on the internet
// (SPEC.md §6.12): only connections made on the server itself, which is
// where an SSH tunnel ends. Caddy's pasta network shows a connection to
// the host's 127.0.0.1 as coming from hostIP, and one to the host's own
// address as coming from hostLoopback (docs/ASSUMPTIONS.md P9). A cloud
// provider's private network (shared with other customers) stays out.
func ThisServerOnly(hostIP, hostLoopback string) string {
	from := []string{"127.0.0.1/8", "::1"}
	for _, a := range []string{hostIP, hostLoopback} {
		if a != "" {
			from = append(from, a)
		}
	}
	return strings.Join(from, " ")
}

// Route is one subdomain handled by Caddy.
type Route struct {
	// ID must be unique across the lab; used to name Caddy matchers.
	ID string
	// Service and Title are the service's name and what people call it,
	// for its error pages (internal/errpage): set as Caddy variables.
	Service, Title string
	Host           string // full hostname, e.g. photos.lab.example.com
	// OldHost is its name at the lab's previous address, served too for a
	// while after switching (SPEC.md §6.6); "" when there's none.
	OldHost  string
	Upstream string // container:port on the roostack-proxy network
	Private  bool
	// PrivateFrom is who reaches it when private, and its private paths
	// when public: remote_ip ranges. Empty means PrivateRanges.
	PrivateFrom string
	// PrivateExcept are addresses inside PrivateFrom that still count as
	// outside: the lab's edges (SPEC.md §10.5), whose own WireGuard
	// address a connection without a PROXY header would show.
	PrivateExcept []string
	MaxBodySize   string // optional, e.g. "50GB"
	// ClientIPHeader, if set, is a header the service reads the visitor's
	// address from (e.g. X-Real-IP): set to {remote_host}, as the rate
	// limits use, replacing any the visitor sent.
	ClientIPHeader string
	// SelfSigned: the service answers HTTPS with a certificate it made
	// itself, which Caddy won't check (pkgspec.Route.SelfSigned).
	SelfSigned bool
	// KeepHost passes the address visitors used on to a SelfSigned
	// service, which Caddy otherwise replaces with the upstream's: an
	// existing service (SPEC.md §8.6) may build links and redirects from it.
	KeepHost bool
	// HideVisitors leaves visitors' addresses out of what the service is
	// told: Home Assistant refuses every request that has them until it
	// trusts Roostack (SPEC.md §8.7).
	HideVisitors bool
	// On a public route (SPEC.md §6.11): PrivatePaths (and everything
	// under them) stay home-only, LoginPaths get a strict rate limit, and
	// TokenPaths a moderate one (apps swapping codes for tokens, which
	// costs the server more than a page).
	PrivatePaths []string
	LoginPaths   []string
	TokenPaths   []string
	// UploadPaths (and everything under them) are where the service
	// serves uploaded files: anything there but InlineTypes becomes a
	// download (SPEC.md §8.1, "Uploaded files as downloads"). A "*" in
	// one stands for one part of the path.
	UploadPaths []string
	// CheckUpstream is the Roostack UI, which answers the outside check
	// link on a public route (internal/public). Empty leaves it out.
	CheckUpstream string
	// WAF has CrowdSec's AppSec component check each outside visitor's
	// request on a public route (SPEC.md §6.10 item 4): on unless the
	// Owner turned it off for the service. Needs MainConfig.AppSecURL.
	WAF bool
	// Blocked: the service's public access is paused (SPEC.md §6.16), so
	// on a public route outside visitors get the paused page, before
	// anything else runs, and home visitors go through as before.
	Blocked bool
	// Wall puts the route behind single sign-on's forward auth (SPEC.md
	// §5.2); nil: none.
	Wall *Wall
	// Off: someone turned the service off (SPEC.md §6.3.5): everyone who
	// may reach the route gets a page saying so (OffVar), and nothing is
	// passed on.
	Off bool
}

// Wall is forward auth in front of a route (SPEC.md §5.2): Caddy asks
// the sign-in listener (Upstream) about each request, except to Bypass
// paths, and passes it on only for someone signed in and allowed in,
// telling the service who with RemoteHeaders. The sign-in listener also
// answers WallCallbackPath on the route's address, where it sets the
// service's own cookie (WallCookie), which Caddy removes before a request
// reaches the service.
type Wall struct {
	Upstream string
	Service  string
	Bypass   []string
}

// RemoteHeaders are who someone is, for a walled service. Caddy removes
// any a visitor sends, on every route, so no request can claim to be from
// someone signed in.
var RemoteHeaders = []string{RemoteUser, RemoteEmail, RemoteName, RemoteGroups}

// The headers in RemoteHeaders, which the sign-in listener sets.
const (
	RemoteUser   = "Remote-User"
	RemoteEmail  = "Remote-Email"
	RemoteName   = "Remote-Name"
	RemoteGroups = "Remote-Groups"
)

// Single sign-on's paths and cookie on a walled service's address
// (internal/sso, which tests they match).
const (
	WallCallbackPath = "/.roostack/sign-in"
	WallCheckPath    = "/check"
	WallCookie       = "roostack_sso"
)

// SignInLoginPaths get the strict rate limit when the sign-in page is
// public: the password, then the code, and Your account's forms that ask
// for the password again (SPEC.md §5.3).
var SignInLoginPaths = []string{"/sign-in", "/account/password", "/account/two-factor"}

// SignInTokenPaths get the moderate rate limit when the sign-in page is
// public: an app's secret is checked there (sso.PathToken).
var SignInTokenPaths = []string{"/token"}

// CheckPattern is the only path on a public address that reaches
// Roostack: a check link with its token, nothing else (internal/public).
const CheckPattern = `^/\.well-known/roostack-check/[0-9a-f]{32}$`

// Rate limits per visitor address on public routes (SPEC.md §6.11): a
// generous one on everything, which only a flood reaches (a photo grid
// loads hundreds of thumbnails at once), and a strict one on login pages.
const (
	RateLimitEvents      = 1000
	RateLimitWindow      = "10s"
	LoginRateLimitEvents = 10
	LoginRateLimitWindow = "1m"
	TokenRateLimitEvents = 60
	TokenRateLimitWindow = "1m"
)

// CrowdSecAPIKeyEnv is the environment variable holding the bouncer's
// key to CrowdSec's local API, in the Caddy container.
const CrowdSecAPIKeyEnv = "CROWDSEC_API_KEY"

// WAFVar is set on a public route's request once it's past the bans and
// the rate limits, just before AppSec checks it. The bouncer refuses a
// banned address and a request AppSec matched with the same 403, so the
// refused page (internal/errpage) tells them apart by it.
const WAFVar = "roostack_waf"

// BlockedVar is set on a paused route's request (SPEC.md §6.16) when it's
// answered with the paused page: the error pages' 503.html shows that page
// rather than "Still hatching" by it.
const BlockedVar = "roostack_blocked"

// OffVar is set on a turned-off service's request (Route.Off): the error
// pages' 503.html shows the "turned off" page by it.
const OffVar = "roostack_off"

// InlineTypes matches the Content-Type of the only responses a route's
// UploadPaths may show as they are (SPEC.md §8.1, "Uploaded files as
// downloads"): plain images, audio and video, and plain text, in any
// letter case and with any parameters. Anything else (HTML, SVG, XML,
// PDF, an unknown type, none, or two Content-Type headers, which reach
// Caddy joined by a comma) becomes a download, so a type nobody thought
// of is safe. No "+": a type ending in "+xml" is an XML document to a
// browser, whatever comes before it.
const InlineTypes = `(?i)^[ \t]*(image/(png|jpeg|gif|webp|avif|bmp|x-icon|vnd\.microsoft\.icon)|(audio|video)/[a-z0-9.-]+|text/plain)[ \t]*(;[^,]*)?$`

// AppSecMaxBody is how much of a request's body the bouncer sends to
// AppSec (SPEC.md §6.10 item 4). The bouncer otherwise reads the whole
// body into memory first (a video upload), and CrowdSec refuses a body
// over 10 MB outright; the start of a body is where exploits are. The
// rest still reaches the service.
const AppSecMaxBody = 1 << 20

// Site renders the snippet for one service's routes. It is imported inside
// the wildcard site block, so it only contains handle blocks.
func Site(service string, routes []Route) (string, error) {
	var b strings.Builder
	fmt.Fprintf(&b, "# Generated by Roostack for service %q. Do not edit: changes will be overwritten.\n", service)
	for _, r := range routes {
		if err := r.validate(); err != nil {
			return "", err
		}
		hosts := r.Host
		if r.OldHost != "" {
			hosts += " " + r.OldHost
		}
		fmt.Fprintf(&b, "\n@%s host %s\n", r.ID, hosts)
		fmt.Fprintf(&b, "handle @%s {\n", r.ID)
		// What the error pages say about it (internal/errpage).
		private := map[bool]string{true: "yes", false: "no"}[r.Private]
		fmt.Fprintf(&b, "\tvars {\n\t\troostack_name %s\n\t\troostack_title %s\n\t\troostack_private %s\n\t}\n",
			cmp.Or(r.Service, service), quoteTitle(r.Title), private)
		if r.Off {
			// Turned off: who could reach it is told so, and nothing is
			// passed on. A private route still drops outsiders.
			if r.Private {
				fmt.Fprintf(&b, "\t@%s-external %s\n", r.ID, r.notPrivate("\t"))
				fmt.Fprintf(&b, "\tabort @%s-external\n", r.ID)
			}
			fmt.Fprintf(&b, "\tvars %s yes\n\terror 503\n}\n", OffVar)
			continue
		}
		if r.Private {
			// Everything in one route block, which runs in the order
			// written, with the abort first: Caddy would otherwise run a
			// route block before an abort next to it, letting outside
			// visitors through the wall to the service (docs/ASSUMPTIONS.md
			// P2, P21), and forward_auth before request_header, which
			// would remove what it set.
			fmt.Fprintf(&b, "\t@%s-external %s\n", r.ID, r.notPrivate("\t"))
			b.WriteString("\troute {\n")
			fmt.Fprintf(&b, "\t\tabort @%s-external\n", r.ID)
			if r.MaxBodySize != "" {
				fmt.Fprintf(&b, "\t\trequest_body {\n\t\t\tmax_size %s\n\t\t}\n", r.MaxBodySize)
			}
			b.WriteString(stripRemote("\t\t"))
			if r.Wall != nil {
				b.WriteString(r.wall("\t\t"))
			}
			b.WriteString(r.reverseProxy("\t\t"))
			b.WriteString("\t}\n")
		} else {
			publicRoute(&b, r)
		}
		b.WriteString("}\n")
	}
	return b.String(), nil
}

// quoteTitle makes a service's title safe as one Caddyfile token: quoted,
// without the characters Caddy (or a template) would treat specially.
func quoteTitle(t string) string {
	t = strings.Map(func(r rune) rune {
		if r < ' ' || strings.ContainsRune("\"{}\\`", r) {
			return -1
		}
		return r
	}, t)
	if t == "" {
		t = "This service"
	}
	return `"` + t + `"`
}

// publicRoute writes a public route's handler (SPEC.md §6.11). Everything
// is inside one route block, which runs in the order written: Caddy would
// otherwise run a route block before an abort next to it, letting outside
// visitors into private paths (docs/ASSUMPTIONS.md P2). Then CrowdSec's
// bouncer turns away banned addresses, rate limits apply, and AppSec
// refuses requests that try known exploits (SPEC.md §6.10 item 4), before
// the service sees the request. AppSec checks only outside visitors:
// whoever can reach the service's private routes is trusted with them
// anyway, and a rule that wrongly matches a request of the household's
// doesn't lock it out. It comes after the limits, so a flood doesn't reach
// it. Their refusals go to the error pages (handle_errors), and WAFVar
// says which of them refused. A paused route (Blocked) answers outside
// visitors with a 503 before any of that, which BlockedVar makes the
// paused page.
func publicRoute(b *strings.Builder, r Route) {
	if len(r.PrivatePaths) > 0 {
		fmt.Fprintf(b, "\t@%s-private-paths {\n\t\t%s\n\t\tpath %s\n\t}\n",
			r.ID, r.notPrivate("\t\t"), pathPatterns(r.PrivatePaths))
	}
	if r.WAF || r.Blocked {
		fmt.Fprintf(b, "\t@%s-outside %s\n", r.ID, r.notPrivate("\t"))
	}
	b.WriteString("\troute {\n")
	if r.Blocked {
		fmt.Fprintf(b, "\t\tvars @%s-outside %s yes\n", r.ID, BlockedVar)
		fmt.Fprintf(b, "\t\terror @%s-outside 503\n", r.ID)
	}
	if len(r.PrivatePaths) > 0 {
		fmt.Fprintf(b, "\t\tabort @%s-private-paths\n", r.ID)
	}
	b.WriteString(stripRemote("\t\t"))
	b.WriteString("\t\tcrowdsec\n")
	b.WriteString("\t\trate_limit {\n")
	if len(r.LoginPaths) > 0 {
		fmt.Fprintf(b, "\t\t\tzone %s-login {\n\t\t\t\tmatch {\n\t\t\t\t\tpath %s\n\t\t\t\t}\n", r.ID, pathPatterns(r.LoginPaths))
		fmt.Fprintf(b, "\t\t\t\tkey {remote_host}\n\t\t\t\tevents %d\n\t\t\t\twindow %s\n\t\t\t}\n", LoginRateLimitEvents, LoginRateLimitWindow)
	}
	if len(r.TokenPaths) > 0 {
		fmt.Fprintf(b, "\t\t\tzone %s-token {\n\t\t\t\tmatch {\n\t\t\t\t\tpath %s\n\t\t\t\t}\n", r.ID, pathPatterns(r.TokenPaths))
		fmt.Fprintf(b, "\t\t\t\tkey {remote_host}\n\t\t\t\tevents %d\n\t\t\t\twindow %s\n\t\t\t}\n", TokenRateLimitEvents, TokenRateLimitWindow)
	}
	fmt.Fprintf(b, "\t\t\tzone %s {\n\t\t\t\tkey {remote_host}\n\t\t\t\tevents %d\n\t\t\t\twindow %s\n\t\t\t}\n", r.ID, RateLimitEvents, RateLimitWindow)
	b.WriteString("\t\t}\n")
	if r.WAF {
		fmt.Fprintf(b, "\t\tvars %s yes\n", WAFVar)
		fmt.Fprintf(b, "\t\tappsec @%s-outside\n", r.ID)
	}
	if r.CheckUpstream != "" {
		fmt.Fprintf(b, "\t\t@%s-check path_regexp %s\n", r.ID, CheckPattern)
		fmt.Fprintf(b, "\t\treverse_proxy @%s-check %s\n", r.ID, r.CheckUpstream)
	}
	if r.MaxBodySize != "" {
		fmt.Fprintf(b, "\t\trequest_body {\n\t\t\tmax_size %s\n\t\t}\n", r.MaxBodySize)
	}
	if r.Wall != nil {
		b.WriteString(r.wall("\t\t"))
	}
	b.WriteString(r.reverseProxy("\t\t"))
	b.WriteString("\t}\n")
}

// stripRemote removes the headers a walled service reads who someone is
// from, at indent: only Caddy's forward auth sets them.
func stripRemote(indent string) string {
	var b strings.Builder
	for _, h := range RemoteHeaders {
		fmt.Fprintf(&b, "%srequest_header -%s\n", indent, h)
	}
	return b.String()
}

// wall is a walled route's forward auth, at indent, inside its route
// block: the sign-in listener's callback on the service's address, then
// the check for every other request but the bypass paths (SPEC.md §5.2).
func (r Route) wall(indent string) string {
	w := r.Wall
	var b strings.Builder
	fmt.Fprintf(&b, "%shandle %s/* {\n%s\treverse_proxy %s\n%s}\n", indent, WallCallbackPath, indent, w.Upstream, indent)
	matcher := ""
	if len(w.Bypass) > 0 {
		matcher = "@" + r.ID + "-walled "
		fmt.Fprintf(&b, "%s@%s-walled not path %s\n", indent, r.ID, pathPatterns(w.Bypass))
	}
	fmt.Fprintf(&b, "%sforward_auth %s%s {\n%s\turi %s?service=%s\n%s\tcopy_headers %s\n%s}\n",
		indent, matcher, w.Upstream, indent, WallCheckPath, w.Service, indent, strings.Join(RemoteHeaders, " "), indent)
	return b.String()
}

// reverseProxy passes a request to the service, at indent: with the
// visitor's address in the service's own header, if it names one. With
// UploadPaths, it's a route block of two: the first for requests to
// them, whose answers become downloads unless they're InlineTypes, and
// the second for the rest. Inside a route block, which runs in the order
// written, the first answers its requests, so the second never sees
// them.
func (r Route) reverseProxy(indent string) string {
	if len(r.UploadPaths) == 0 {
		return r.proxyTo(indent, "", "")
	}
	in := indent + "\t"
	var b strings.Builder
	fmt.Fprintf(&b, "%sroute {\n", indent)
	fmt.Fprintf(&b, "%s@%s-uploads path %s\n", in, r.ID, pathPatterns(r.UploadPaths))
	b.WriteString(r.proxyTo(in, "@"+r.ID+"-uploads ", downloads(in+"\t", r.ID)))
	b.WriteString(r.proxyTo(in, "", ""))
	fmt.Fprintf(&b, "%s}\n", indent)
	return b.String()
}

// downloads is the handle_response block, at indent inside a
// reverse_proxy, that makes an answer a download unless it's one of
// InlineTypes: Content-Disposition's type becomes "attachment", keeping
// the service's filename, or is set to it when there's none. Each answer
// gets nosniff, so a browser shows what's shown only as its type says.
// The headers are set as the answer is written (">" and "?" defer them),
// once copy_response has copied the service's. The matcher reads the
// service's Content-Type from the proxy's placeholder: Caddy's response
// matchers compare headers case-sensitively, so "Image/SVG+XML" would
// pass them. Checked with Caddy 2.11.4, docs/ASSUMPTIONS.md D4.
func downloads(indent, id string) string {
	var b strings.Builder
	fmt.Fprintf(&b, "%shandle_response {\n", indent)
	in := indent + "\t"
	fmt.Fprintf(&b, "%s@%s-download not vars_regexp {http.reverse_proxy.header.Content-Type} `%s`\n", in, id, InlineTypes)
	fmt.Fprintf(&b, "%sheader @%s-download >Content-Disposition \"^[^;]*\" \"attachment\"\n", in, id)
	fmt.Fprintf(&b, "%sheader @%s-download ?Content-Disposition \"attachment\"\n", in, id)
	fmt.Fprintf(&b, "%sheader >X-Content-Type-Options \"nosniff\"\n", in)
	fmt.Fprintf(&b, "%scopy_response\n", in)
	fmt.Fprintf(&b, "%s}\n", indent)
	return b.String()
}

// proxyTo is a reverse_proxy directive to the service, at indent, for
// requests matching matcher ("" for all, or "@name "), with extra lines
// (already indented) in its block.
func (r Route) proxyTo(indent, matcher, extra string) string {
	var ups []string
	if r.ClientIPHeader != "" {
		ups = append(ups, fmt.Sprintf("header_up %s {remote_host}", r.ClientIPHeader))
	}
	if r.HideVisitors {
		ups = append(ups, "header_up -X-Forwarded-For")
	}
	if r.Wall != nil {
		// The service's single sign-on cookie stays between the browser
		// and Roostack: the service never sees it (SPEC.md §5.2).
		ups = append(ups, fmt.Sprintf(`header_up Cookie "%s=[^;]*;?[ ]*" ""`, WallCookie))
	}
	upstream := r.Upstream
	if r.SelfSigned {
		upstream = "https://" + upstream
		if r.KeepHost {
			ups = append(ups, "header_up Host {host}")
		}
		ups = append(ups, "transport http {", "\ttls_insecure_skip_verify", "}")
	}
	if len(ups) == 0 && extra == "" {
		return fmt.Sprintf("%sreverse_proxy %s%s\n", indent, matcher, upstream)
	}
	var b strings.Builder
	fmt.Fprintf(&b, "%sreverse_proxy %s%s {\n", indent, matcher, upstream)
	for _, u := range ups {
		fmt.Fprintf(&b, "%s\t%s\n", indent, u)
	}
	b.WriteString(extra)
	fmt.Fprintf(&b, "%s}\n", indent)
	return b.String()
}

func (r Route) privateFrom() string {
	if r.PrivateFrom == "" {
		return PrivateRanges
	}
	return r.PrivateFrom
}

// notPrivate is the matcher for a connection from outside, at indent:
// "not (private, not through an edge, and not from an edge)": not from
// PrivateFrom, through the edge listener (EdgeVar), whatever address its
// PROXY header claims, or from one of PrivateExcept (an edge's own
// address, which a connection without a header shows). Checked with
// Caddy, docs/ASSUMPTIONS.md Q11, Q12.
func (r Route) notPrivate(indent string) string {
	lines := []string{"remote_ip " + r.privateFrom(), "not vars " + EdgeVar + " yes"}
	if len(r.PrivateExcept) > 0 {
		lines = append(lines, "not remote_ip "+strings.Join(r.PrivateExcept, " "))
	}
	return "not {\n" + indent + "\t" + strings.Join(lines, "\n"+indent+"\t") + "\n" + indent + "}"
}

// pathPatterns matches each path and everything under it.
func pathPatterns(paths []string) string {
	var ps []string
	for _, p := range paths {
		ps = append(ps, p, p+"/*")
	}
	return strings.Join(ps, " ")
}

// unsafe reports whether a value could break out of where it's written in
// the Caddyfile: any white space or control character (Caddy splits words
// at every kind of space, not only the ones on a keyboard), a brace, a
// quote of either kind, a backslash, "#", or one of also.
func unsafe(s, also string) bool {
	return strings.ContainsFunc(s, func(r rune) bool {
		return unicode.IsSpace(r) || unicode.IsControl(r) || strings.ContainsRune("{}\"#`\\"+also, r)
	})
}

func (r Route) validate() error {
	if unsafe(strings.ReplaceAll(r.PrivateFrom, " ", ""), "") {
		return fmt.Errorf("caddy route %s: invalid private addresses %q", r.ID, r.PrivateFrom)
	}
	if err := checkPrefixes(r.PrivateExcept); err != nil {
		return fmt.Errorf("caddy route %s: %w", r.ID, err)
	}
	for _, f := range []struct{ name, val string }{
		{"id", r.ID}, {"host", r.Host}, {"old host", r.OldHost}, {"upstream", r.Upstream}, {"max body size", r.MaxBodySize},
		{"check upstream", r.CheckUpstream}, {"client IP header", r.ClientIPHeader},
	} {
		// Guard against anything that could break out of the Caddyfile syntax.
		if unsafe(f.val, "") {
			return fmt.Errorf("caddy route %s: invalid characters in %q", f.name, f.val)
		}
	}
	for _, p := range slices.Concat(r.PrivatePaths, r.LoginPaths, r.TokenPaths) {
		if !strings.HasPrefix(p, "/") || unsafe(p, "*") {
			return fmt.Errorf("caddy route %s: invalid path %q", r.ID, p)
		}
	}
	for _, p := range r.UploadPaths {
		// A "*" stands for one part of the path (pkgspec.ValidUploadPath).
		if !strings.HasPrefix(p, "/") || unsafe(p, "") {
			return fmt.Errorf("caddy route %s: invalid upload path %q", r.ID, p)
		}
	}
	if r.ID == "" || r.Host == "" || r.Upstream == "" {
		return errors.New("caddy route: id, host and upstream are required")
	}
	if w := r.Wall; w != nil {
		if w.Upstream == "" || w.Service == "" || unsafe(w.Upstream+w.Service, "&?") {
			return fmt.Errorf("caddy route %s: invalid wall", r.ID)
		}
		for _, p := range w.Bypass {
			if !strings.HasPrefix(p, "/") || unsafe(p, "*") {
				return fmt.Errorf("caddy route %s: invalid bypass path %q", r.ID, p)
			}
		}
	}
	return nil
}

// MainConfig is the input for the main Caddyfile.
type MainConfig struct {
	Domain string
	Email  string
	// Hosts, on a server serving directly (SPEC.md §10.5), are the names
	// it serves: its site names them rather than the wildcard, each with
	// its own certificate from Let's Encrypt's own challenges (no DNS
	// login on the server), and has none of Roostack's own pages.
	// DNSDirective is then empty, or Caddy's own authority on a test
	// address.
	Hosts []string
	// HomeHosts, on a server serving directly at home, are the names of
	// its private routes, which nobody outside reaches: each gets its own
	// site, with a certificate from a DNS challenge that the server's
	// Roostack passes on to the controller at HomeDNS, as an acme-dns
	// server (or Caddy's own authority on a test address).
	HomeHosts []string
	HomeDNS   string
	// Pass, on a server that's one of the lab's ways in, is what it
	// passes on to other servers (SPEC.md §10.5, "Ways in").
	Pass *EdgeConfig
	// DNSDirective (with CertResolvers) is the tls "dns ..." directive for the DNS-01 challenge
	// (from internal/dns); it may span several lines.
	DNSDirective string
	// LocalCA: the certificates come from Caddy's own certificate
	// authority (a test address, SPEC.md §6.6), so Caddy is told not to
	// add its root to the trust store of the container it runs in, which
	// only fills its log with failures.
	LocalCA bool
	// AdminUpstream is where the Roostack web UI listens, as seen from the
	// Caddy container. Empty disables the admin route.
	AdminUpstream string
	// AdminPublic serves the UI to anyone, like a public service (CrowdSec,
	// rate limits, a strict one on logging in): on a lab on the internet
	// (SPEC.md §6.3.2). Otherwise it's private.
	AdminPublic bool
	// PrivateFrom is who reaches private routes (Route.PrivateFrom).
	PrivateFrom string
	// CrowdSecAPI is the address of CrowdSec's local API, as seen from the
	// Caddy container, set while anything is public (SPEC.md §6.11). The
	// bouncer's key is in the CrowdSecAPIKeyEnv environment variable.
	CrowdSecAPI string
	// AppSecURL is CrowdSec's AppSec component, as seen from the Caddy
	// container (SPEC.md §6.10 item 4): set with CrowdSecAPI. The UI, when
	// it's public, is checked by it too.
	AppSecURL string
	// AccessLog is the file Caddy logs requests to, for CrowdSec. Empty
	// logs none.
	AccessLog string
	// OldDomain is the lab's previous address, served as well while it
	// still works (SPEC.md §6.6), with its own certificate through
	// OldDNSDirective.
	OldDomain       string
	OldDNSDirective string
	// EdgeFrom are the lab's edges' WireGuard addresses (SPEC.md §10.5):
	// the only sources whose PROXY header (the visitor's address) Caddy
	// believes, on EdgePort only, and outside for the private check.
	EdgeFrom []string
	// StatusPage serves the lab's public status page at
	// status.<domain>, from StatusPageDir (SPEC.md §6.15).
	StatusPage bool
	// SignIn serves the sign-in page for services (single sign-on, SPEC.md
	// §5.2) while any service has it on; nil: none.
	SignIn *SignInSite
	// DomainItself is what the bare domain shows (SPEC.md §5.3); nil:
	// Caddy doesn't serve it.
	DomainItself *DomainSite
	// Glances are the servers' live views (SPEC.md §6.15.1): each at its
	// own address, behind single sign-on, reached as Roostack's pages are.
	Glances []GlancesSite
	// PagesDevices are the lab's VPN devices that reach Roostack's pages,
	// and AllDevices every device, which reaches the sign-in page and the
	// domain itself (SPEC.md §10.11). They're never home.
	PagesDevices, AllDevices []string
}

// DomainSite is the bare domain: a redirect to Redirect, or the simple
// page's files in DomainPageDir (Page), or neither (a service it went to
// that isn't there now): the "nobody roosts here" page. Public: anyone
// reaches it; otherwise the home network, like a private route.
type DomainSite struct {
	Redirect     string
	Page, Public bool
}

// DomainPageDir is where the bare domain's simple page is inside Caddy's
// container: Roostack writes it (SPEC.md §5.3).
const DomainPageDir = "/etc/caddy/domain"

// SignInSite is the sign-in page for services at Host (my.<domain>),
// answered by the sign-in listener at Upstream. Public once a service
// with single sign-on is: people outside couldn't sign in to it otherwise.
type SignInSite struct {
	Host, Upstream string
	Public         bool
	// Containers are where apps' containers come from, as Caddy sees them:
	// this server's (generate.ContainerHostGateway), and the lab's other
	// servers' when apps run there. OIDC apps swap codes for tokens here
	// themselves, so a private sign-in page lets them in too.
	Containers []string
}

// GlancesSite is a server's live view at Host, served from Upstream
// behind a wall (Wall.Service names its single sign-on client).
type GlancesSite struct {
	Host     string
	Upstream string
	Wall     Wall
}

// StatusPageDir is where the public status page's files are inside
// Caddy's container: Roostack writes them every minute.
const StatusPageDir = "/etc/caddy/status"

// ErrorPagesDir is where the error pages are inside Caddy's container
// (config.Paths.CaddyDir()/errors, written by internal/generate).
const ErrorPagesDir = "/etc/caddy/errors"

// AdminSubdomain is where the Roostack UI is served: roost.<domain>
// (renamed from roostack. on 2026-10-01: shorter to type and say).
const AdminSubdomain = "roost"

// LinkSubdomain names this lab for other servers and labs connecting to it
// over WireGuard (joining, storage for others): link.<domain>, pointing at
// the home's public address once someone chooses it (SPEC.md §10.2). Not
// a web address: no service may use it.
const LinkSubdomain = "link"

// StatusSubdomain is the lab's public status page, status.<domain>
// (SPEC.md §6.15): a static file Roostack writes, served once the Owner
// turns it on. No service may use it.
const StatusSubdomain = "status"

// AdminLoginPaths get the strict rate limit when the UI is public: logging
// in (password, then code), the recovery key's password-and-code check,
// and Your account's forms that ask for the password again (SPEC.md
// §5.3). Not /setup: the setup code is too long to guess, and the
// wizard's pages are under it.
var AdminLoginPaths = []string{"/login", "/backups/recovery-key", "/account/password", "/account/two-factor"}

// Main renders the main Caddyfile.
func Main(c MainConfig) (string, error) {
	direct := len(c.Hosts)+len(c.HomeHosts) > 0 || c.Pass != nil
	if c.Pass != nil {
		if err := c.Pass.check(); err != nil {
			return "", err
		}
	}
	if strings.TrimSpace(c.DNSDirective) == "" && !direct {
		return "", errors.New("caddy: no DNS provider configured")
	}
	if len(c.HomeHosts) > 0 && strings.TrimSpace(c.DNSDirective) == "" && (c.HomeDNS == "" || unsafe(c.HomeDNS, "")) {
		return "", errors.New("caddy: no DNS challenge for the private names")
	}
	if direct && (c.AdminUpstream != "" || c.SignIn != nil || c.DomainItself != nil || len(c.Glances) > 0 ||
		c.StatusPage || c.OldDomain != "") {
		return "", errors.New("caddy: a server serving directly serves its services alone")
	}
	for _, h := range append(slices.Clone(c.Hosts), c.HomeHosts...) {
		if h == "" || unsafe(h, "") || !strings.HasSuffix(h, "."+c.Domain) {
			return "", fmt.Errorf("caddy: invalid host %q", h)
		}
	}
	if c.Domain == "" || unsafe(c.Domain+c.Email+c.CrowdSecAPI+c.AppSecURL+c.AccessLog, "") {
		return "", fmt.Errorf("caddy: invalid domain, email, CrowdSec address or log file")
	}

	var b strings.Builder
	b.WriteString("# Generated by Roostack. Do not edit: changes will be overwritten.\n")
	b.WriteString("{\n")
	if c.LocalCA {
		b.WriteString("\tskip_install_trust\n")
	}
	if c.Email != "" {
		fmt.Fprintf(&b, "\temail %s\n", c.Email)
	}
	if len(c.EdgeFrom) > 0 {
		if err := checkPrefixes(c.EdgeFrom); err != nil {
			return "", fmt.Errorf("caddy: edges: %w", err)
		}
		// Visitors through an edge arrive on EdgePort from its WireGuard
		// address with a PROXY header saying who they are. Anyone else
		// sending one is refused. Port 443 believes no header at all
		// (checked with Caddy, docs/ASSUMPTIONS.md Q3, Q11, Q12).
		fmt.Fprintf(&b, "\tservers :%d {\n\t\tlistener_wrappers {\n\t\t\tproxy_protocol {\n\t\t\t\tallow %s\n"+
			"\t\t\t\tfallback_policy reject\n\t\t\t}\n\t\t\ttls\n\t\t}\n\t}\n", EdgePort, strings.Join(c.EdgeFrom, " "))
	}
	if c.Pass != nil {
		c.Pass.passWrapper(&b)
	}
	if c.CrowdSecAPI != "" {
		// Caddy keeps serving while CrowdSec's API is unreachable, and
		// retries (docs/ASSUMPTIONS.md P5).
		// Its refusals are Caddy errors, so the visitor gets the refused
		// page (handle_errors) rather than a bare "403 Forbidden".
		fmt.Fprintf(&b, "\tcrowdsec {\n\t\tapi_url %s\n\t\tapi_key {env.%s}\n\t\tticker_interval 15s\n\t\tenable_caddy_error\n",
			c.CrowdSecAPI, CrowdSecAPIKeyEnv)
		if c.AppSecURL != "" {
			// AppSec failing (CrowdSec restarting or slow past the
			// bouncer's 2 seconds) lets requests through: fail open, like
			// the bans (SPEC.md §6.10 item 4).
			fmt.Fprintf(&b, "\t\tappsec_url %s\n\t\tappsec_max_body_bytes %d\n\t\tappsec_fail_open\n", c.AppSecURL, AppSecMaxBody)
		}
		b.WriteString("\t}\n")
	}
	b.WriteString("}\n")
	if err := checkPrefixes(append(slices.Clone(c.PagesDevices), c.AllDevices...)); err != nil {
		return "", fmt.Errorf("caddy: the VPN's devices: %w", err)
	}
	if d := c.DomainItself; d != nil && unsafe(d.Redirect, "") {
		return "", fmt.Errorf("caddy: invalid address for the domain itself %q", d.Redirect)
	}
	if c.OldDomain != "" && (unsafe(c.OldDomain, "") || strings.TrimSpace(c.OldDNSDirective) == "") {
		return "", fmt.Errorf("caddy: invalid old address %q", c.OldDomain)
	}
	if direct {
		// A server serving directly: its public names in one site, with
		// certificates from Let's Encrypt's own challenges, and each of
		// its private names in one of its own.
		if len(c.Hosts) > 0 {
			if err := site(&b, c, c.Domain, c.DNSDirective, "", false); err != nil {
				return "", err
			}
			// The lab's edge passes its public names straight to it.
			if len(c.EdgeFrom) > 0 {
				if err := site(&b, c, c.Domain, c.DNSDirective, "", true); err != nil {
					return "", err
				}
			}
		}
		for _, h := range c.HomeHosts {
			one := c
			one.Hosts = []string{h}
			directive := c.DNSDirective
			if strings.TrimSpace(directive) == "" {
				directive = homeChallenge(h, c.HomeDNS)
			}
			if err := site(&b, one, c.Domain, directive, "", false); err != nil {
				return "", err
			}
		}
		if c.Pass != nil {
			c.Pass.passRedirects(&b)
		}
		return b.String(), nil
	}
	// The sites again on the edge listener, if there are edges.
	for _, edge := range []bool{false, true} {
		if edge && len(c.EdgeFrom) == 0 {
			break
		}
		if err := site(&b, c, c.Domain, c.DNSDirective, "", edge); err != nil {
			return "", err
		}
		// The previous address (SPEC.md §6.6): the same services, through
		// the same snippets (their matchers name both hosts).
		if c.OldDomain == "" {
			continue
		}
		if err := site(&b, c, c.OldDomain, c.OldDNSDirective, c.Domain, edge); err != nil {
			return "", err
		}
	}
	return b.String(), nil
}

// homeChallenge is the DNS challenge for a private name a server at home
// serves: acme-dns's, at server, which takes the name as its subdomain.
// Only the server's own Caddy reaches server, so the login is a fixed one.
func homeChallenge(host, server string) string {
	return fmt.Sprintf("dns acmedns {\n\tusername \"roostack\"\n\tpassword \"roostack\"\n\tsubdomain %q\n\tserver_url %q\n}", host, server)
}

// site writes one wildcard site block for domain, with Roostack's pages
// at roost.<domain>, and the domain itself when it's served (added to the
// block, since the wildcard doesn't cover it). now is the lab's current
// address when domain is its previous one. An edge site is the same on
// EdgePort, for visitors through an edge: it sets EdgeVar, so every
// private check counts them as outside, and has no Roostack pages (the
// UI is never reached through an edge).
func site(b *strings.Builder, c MainConfig, domain, directive, now string, edge bool) error {
	adminHost := AdminSubdomain + "." + domain
	bare := c.DomainItself
	if bare != nil && edge && !bare.Public {
		bare = nil
	}
	b.WriteString("\n")
	if now != "" {
		fmt.Fprintf(b, "# The lab's previous address, until it stops working; it's now %s.\n", now)
	}
	port := ""
	if edge {
		port = fmt.Sprintf(":%d", EdgePort)
		fmt.Fprintf(b, "# Visitors through the lab's edges: never private (SPEC.md §10.5).\n")
	}
	switch {
	case len(c.Hosts) > 0:
		hosts := slices.Clone(c.Hosts)
		for i := range hosts {
			hosts[i] += port
		}
		fmt.Fprintf(b, "# This server's own services (SPEC.md §10.5, \"Serving directly\").\n%s {\n", strings.Join(hosts, ", "))
	case bare != nil:
		fmt.Fprintf(b, "*.%s%s, %s%s {\n", domain, port, domain, port)
	default:
		fmt.Fprintf(b, "*.%s%s {\n", domain, port)
	}
	if edge {
		fmt.Fprintf(b, "\tvars %s yes\n", EdgeVar)
	}
	if strings.TrimSpace(directive) != "" {
		b.WriteString("\ttls {\n")
		for _, line := range strings.Split(strings.TrimSpace(directive), "\n") {
			fmt.Fprintf(b, "\t\t%s\n", line)
		}
		// Resolvers are for checking a DNS challenge: a directive without
		// one (lab.yaml's dns.directive, e.g. "issuer internal" on a test
		// lab) can't have them.
		if strings.Contains(directive, "dns ") {
			fmt.Fprintf(b, "\t\tresolvers %s\n", CertResolvers)
		}
		b.WriteString("\t}\n")
	}
	if c.AccessLog != "" {
		fmt.Fprintf(b, "\tlog {\n\t\toutput file %s {\n\t\t\troll_size 20MiB\n\t\t\troll_keep 5\n\t\t}\n\t\tformat json\n\t}\n", c.AccessLog)
	}
	if c.AdminUpstream != "" && !edge {
		route := Route{ID: "roostack-admin", Title: "Roostack", Host: adminHost,
			Upstream: c.AdminUpstream, Private: !c.AdminPublic, PrivateFrom: WithDevices(c.PrivateFrom, c.PagesDevices),
			PrivateExcept: c.EdgeFrom}
		if c.AdminPublic {
			route.LoginPaths = AdminLoginPaths
			route.WAF = c.AppSecURL != ""
		}
		admin, err := Site("roostack", []Route{route})
		if err != nil {
			return err
		}
		// Indent the admin handler into the site block, skipping its header.
		_, body, _ := strings.Cut(admin, "\n")
		for _, line := range strings.Split(strings.TrimSpace(body), "\n") {
			fmt.Fprintf(b, "\t%s\n", line)
		}
	}
	if s := c.SignIn; s != nil && now == "" && (!edge || s.Public) {
		// The sign-in page for services (SPEC.md §5.2): reached through
		// an edge only when it's public, like a service.
		from := WithDevices(cmp.Or(c.PrivateFrom, PrivateRanges), c.AllDevices)
		if len(s.Containers) > 0 {
			if err := checkPrefixes(s.Containers); err != nil {
				return fmt.Errorf("caddy: sign-in page: %w", err)
			}
			from += " " + strings.Join(s.Containers, " ")
		}
		route := Route{ID: "roostack-sign-in", Title: "Sign-in", Host: s.Host, Upstream: s.Upstream,
			Private: !s.Public, PrivateFrom: from, PrivateExcept: c.EdgeFrom}
		if s.Public {
			route.LoginPaths, route.TokenPaths = SignInLoginPaths, SignInTokenPaths
			route.WAF = c.AppSecURL != ""
		}
		signIn, err := Site("roostack-sign-in", []Route{route})
		if err != nil {
			return err
		}
		_, body, _ := strings.Cut(signIn, "\n")
		b.WriteString("\n")
		for _, line := range strings.Split(strings.TrimSpace(body), "\n") {
			fmt.Fprintf(b, "\t%s\n", line)
		}
	}
	if bare != nil {
		domainSite(b, c, bare, domain)
	}
	if now == "" && !edge {
		// The servers' live views (SPEC.md §6.15.1): their own addresses
		// (so Glances' own page never runs on Roostack's), private as
		// Roostack's pages are, and only Owners and Admins get past the
		// wall.
		var routes []Route
		for i, g := range c.Glances {
			w := g.Wall
			routes = append(routes, Route{ID: fmt.Sprintf("roostack-glances-%d", i+1), Title: "Live view", Host: g.Host,
				Upstream: g.Upstream, Private: !c.AdminPublic, PrivateFrom: WithDevices(c.PrivateFrom, c.PagesDevices),
				PrivateExcept: c.EdgeFrom, Wall: &w})
		}
		if len(routes) > 0 {
			gl, err := Site("roostack-glances", routes)
			if err != nil {
				return err
			}
			_, body, _ := strings.Cut(gl, "\n")
			b.WriteString("\n")
			for _, line := range strings.Split(strings.TrimSpace(body), "\n") {
				fmt.Fprintf(b, "\t%s\n", line)
			}
		}
	}
	if c.StatusPage && now == "" {
		// The public status page (SPEC.md §6.15): plain files, for anyone.
		fmt.Fprintf(b, "\n\t@status host %s.%s\n\thandle @status {\n\t\theader Cache-Control \"max-age=30\"\n\t\troot * %s\n\t\tfile_server\n\t}\n",
			StatusSubdomain, domain, StatusPageDir)
	}
	b.WriteString("\n\timport sites/*.caddy\n\n")
	// An unknown subdomain gets the "nobody roosts here" page, which names
	// no lab (anyone can see the wildcard certificate's domain anyway).
	b.WriteString("\thandle {\n\t\terror 404\n\t}\n\n")
	// Errors (a service not answering, a blocked visitor, the 404 above)
	// get Roostack's pages (internal/errpage), with the error's status.
	fmt.Fprintf(b, "\thandle_errors {\n\t\troot * %s\n\t\ttry_files /{err.status_code}.html /error.html\n\t\ttemplates\n"+
		"\t\tfile_server {\n\t\t\tstatus {err.status_code}\n\t\t}\n\t}\n", ErrorPagesDir)
	b.WriteString("}\n")
	return nil
}

// domainSite writes the bare domain's handler (SPEC.md §5.3): home-only
// unless it's public, when CrowdSec's bans apply as on any public route;
// then the redirect, or the simple page as plain files that allow no
// scripts.
func domainSite(b *strings.Builder, c MainConfig, d *DomainSite, domain string) {
	fmt.Fprintf(b, "\n\t@domain-itself host %s\n\thandle @domain-itself {\n", domain)
	if !d.Public {
		r := Route{PrivateFrom: WithDevices(cmp.Or(c.PrivateFrom, PrivateRanges), c.AllDevices), PrivateExcept: c.EdgeFrom}
		fmt.Fprintf(b, "\t\t@domain-itself-external %s\n", r.notPrivate("\t\t"))
	}
	// In a route block, which runs in the order written, so outside
	// visitors are dropped and the bans apply first: Caddy would otherwise
	// run the route block before an abort next to it (docs/ASSUMPTIONS.md
	// P2, P21).
	b.WriteString("\t\troute {\n")
	if !d.Public {
		b.WriteString("\t\t\tabort @domain-itself-external\n")
	}
	if d.Public && c.CrowdSecAPI != "" {
		b.WriteString("\t\t\tcrowdsec\n")
	}
	switch {
	case d.Redirect != "":
		fmt.Fprintf(b, "\t\t\tredir %s 302\n", d.Redirect)
	case d.Page:
		fmt.Fprintf(b, "\t\t\theader Content-Security-Policy \"default-src 'self'; script-src 'none'\"\n"+
			"\t\t\theader Cache-Control \"max-age=300\"\n\t\t\troot * %s\n\t\t\tfile_server\n", DomainPageDir)
	default:
		b.WriteString("\t\t\terror 404\n")
	}
	b.WriteString("\t\t}\n\t}\n")
}

// withDevices adds VPN devices to who reaches a private address.
func WithDevices(from string, devices []string) string {
	if len(devices) == 0 {
		return from
	}
	return cmp.Or(from, PrivateRanges) + " " + strings.Join(devices, " ")
}

// checkPrefixes checks addresses or ranges (100.96.0.2/32) for Caddy.
func checkPrefixes(list []string) error {
	for _, p := range list {
		if _, err := netip.ParsePrefix(p); err != nil {
			if _, err := netip.ParseAddr(p); err != nil {
				return fmt.Errorf("invalid address %q", p)
			}
		}
	}
	return nil
}

// EdgeConfig is what a way in passes on (SPEC.md §10.5, "Ways in"): a
// server visitors reach from the internet passes their connections for the
// lab's public names it doesn't serve itself to the server whose Caddy
// does, by the name in the TLS handshake, without decrypting them.
type EdgeConfig struct {
	// Hosts are the public names it passes on.
	Hosts []string
	// Upstream is where (host:port on Roostack's network): the
	// controller's Caddy.
	Upstream string
	// Direct are the names other servers serve themselves, by the
	// upstream each goes to instead (their Caddy, over a link of their
	// own with this server; SPEC.md §10.5, "Serving directly"). Each is
	// in Hosts too.
	Direct map[string][]string
}

// check validates c.
func (c EdgeConfig) check() error {
	if _, err := netip.ParseAddrPort(c.Upstream); err != nil {
		return fmt.Errorf("caddy: way in upstream %q: %w", c.Upstream, err)
	}
	for _, h := range c.Hosts {
		if h == "" || unsafe(h, ",*/:") {
			return fmt.Errorf("caddy: invalid public name %q", h)
		}
	}
	for _, up := range slices.Sorted(maps.Keys(c.Direct)) {
		if _, err := netip.ParseAddrPort(up); err != nil {
			return fmt.Errorf("caddy: way in upstream %q: %w", up, err)
		}
		for _, h := range c.Direct[up] {
			if !slices.Contains(c.Hosts, h) {
				return fmt.Errorf("caddy: %q isn't one of the public names", h)
			}
		}
	}
	return nil
}

// passWrapper writes the global options' server on 443 for a way in:
// Caddy's layer-4 plugin, in front of its own TLS, passes connections for
// c's names on with a PROXY header carrying the visitor's address, names
// another server serves itself straight to it; every other connection
// goes on to this server's own TLS and sites.
func (c EdgeConfig) passWrapper(b *strings.Builder) {
	if len(c.Hosts) == 0 {
		return
	}
	direct := map[string]bool{}
	for _, hosts := range c.Direct {
		for _, h := range hosts {
			direct[h] = true
		}
	}
	route := func(name string, hosts []string, upstream string) {
		fmt.Fprintf(b, "\t\t\t\t@%s tls sni %s\n", name, strings.Join(hosts, " "))
		fmt.Fprintf(b, "\t\t\t\troute @%s {\n\t\t\t\t\tproxy {\n\t\t\t\t\t\tproxy_protocol v2\n\t\t\t\t\t\tupstream %s\n"+
			"\t\t\t\t\t}\n\t\t\t\t}\n", name, upstream)
	}
	b.WriteString("\tservers :443 {\n\t\tlistener_wrappers {\n\t\t\tlayer4 {\n")
	for i, up := range slices.Sorted(maps.Keys(c.Direct)) {
		if len(c.Direct[up]) > 0 {
			route(fmt.Sprintf("direct%d", i+1), c.Direct[up], up)
		}
	}
	var rest []string
	for _, h := range c.Hosts {
		if !direct[h] {
			rest = append(rest, h)
		}
	}
	if len(rest) > 0 {
		route("passed", rest, c.Upstream)
	}
	b.WriteString("\t\t\t}\n\t\t\ttls\n\t\t}\n\t}\n")
}

// passRedirects sends plain HTTP for c's names to HTTPS, which comes back
// to this server and is passed on.
func (c EdgeConfig) passRedirects(b *strings.Builder) {
	if len(c.Hosts) == 0 {
		return
	}
	var hs []string
	for _, h := range c.Hosts {
		hs = append(hs, "http://"+h)
	}
	fmt.Fprintf(b, "\n# Names passed on to the servers that serve them: to HTTPS first.\n%s {\n\tredir https://{host}{uri} 308\n}\n", strings.Join(hs, ", "))
}
