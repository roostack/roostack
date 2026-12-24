package node

import (
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/netip"
	"slices"
	"strings"
	"time"

	"golang.org/x/net/html"

	"roostack.cloud/roostack/internal/generate"
	"roostack.cloud/roostack/internal/instance"
	"roostack.cloud/roostack/internal/labnet"
	"roostack.cloud/roostack/internal/reconcile"
	"roostack.cloud/roostack/internal/state"
	"roostack.cloud/roostack/internal/usererr"
)

// Existing services on this server's home network (SPEC.md §8.6): the
// check the form makes before one is added, and refusing to pass visitors
// on to an address that isn't on the home network, or is this server's
// own.

// Existing checks services already running on the server's home network.
type Existing interface {
	// CheckExisting says whether the server would pass visitors on to e (a
	// usererr.Error says why not), then connects and says what answered.
	CheckExisting(ctx context.Context, e instance.Existing) (ExistingCheck, error)
}

// ExistingCheck is what answered at an existing service's address.
type ExistingCheck struct {
	// Answered: something there spoke HTTP (or HTTPS, as asked).
	Answered bool `json:"answered"`
	// Title is its page's title ("" if it has none).
	Title string `json:"title,omitempty"`
	// OtherScheme: something answered, but it speaks the other of http
	// and https.
	OtherScheme bool `json:"other_scheme,omitempty"`
	// HomeAssistant: it's Home Assistant, which refuses visitors passed on
	// by a proxy it hasn't been told to trust.
	HomeAssistant bool `json:"home_assistant,omitempty"`
	// RefusesProxy: it's refusing them from this server, whose address it
	// sees as From (both only for Home Assistant).
	RefusesProxy bool   `json:"refuses_proxy,omitempty"`
	From         string `json:"from,omitempty"`
}

var _ Existing = (*Local)(nil)

// Existing is this server.
func (n *Local) Existing() Existing { return n }

// homeNets, publicIPv4, and ownAddrs are this server's home networks, whether
// it has a public address of its own (a cloud server), and every address
// it has (tests replace them).
var (
	homeNets   = labnet.HomeNetworks
	publicIPv4 = labnet.HasPublicIPv4
	ownAddrs   = func() []netip.Addr {
		addrs, _ := net.InterfaceAddrs()
		var out []netip.Addr
		for _, a := range addrs {
			if ipn, ok := a.(*net.IPNet); ok {
				if ip, ok := netip.AddrFromSlice(ipn.IP); ok {
					out = append(out, ip.Unmap())
				}
			}
		}
		return out
	}
)

// existingProblem says why this server won't pass visitors on to an
// address, in a sentence, or "". It must be on one of its home networks,
// and not be one of its own: its own ports include ones only it should
// reach. A cloud server has no home network: its provider's may be shared
// with other customers.
//
// starting is for a server applying what was checked before: as it boots,
// its network may not be up yet, and nothing can be reached until it is.
func existingProblem(e instance.Existing, starting bool) string {
	a, err := netip.ParseAddr(e.Address)
	if err != nil {
		return "Its address on the home network isn't one Roostack can read."
	}
	if slices.Contains(ownAddrs(), a) {
		return fmt.Sprintf("%s is this server's own address, so Roostack won't pass visitors on to it.", a)
	}
	nets := homeNets()
	if starting && len(nets) == 0 {
		return ""
	}
	if publicIPv4() {
		return "This server is in the cloud, so it isn't on your home network."
	}
	if !slices.ContainsFunc(nets, func(p netip.Prefix) bool { return p.Contains(a) }) {
		var names []string
		for _, p := range nets {
			names = append(names, p.String())
		}
		if len(names) == 0 {
			return "This server isn't on a home network that Roostack can see."
		}
		return fmt.Sprintf("%s isn't on this server's home network (%s).", a, strings.Join(names, ", "))
	}
	return ""
}

// existingRefused is why this server won't pass visitors on to an
// installed existing service, or "" (for every other service too).
func existingRefused(s state.Service) string {
	if s.Instance == nil || s.Instance.Existing == nil {
		return ""
	}
	return existingProblem(*s.Instance.Existing, true)
}

// checkForwarders takes the forwarders this server refuses out of what it
// will run, and says which, for the log. An address allowed when the
// service was added may not be any more: the home network's numbers have
// changed, or it's this server's own now.
func (n *Local) checkForwarders(services []state.Service, d *reconcile.Desired) []string {
	var out []string
	for _, s := range services {
		why := existingRefused(s)
		if why == "" || s.Instance.Off != nil {
			continue
		}
		for _, o := range d.Services {
			if o.Service == s.Name() {
				generate.Unforward(o)
				out = append(out, s.Title()+" can't be reached: "+why)
			}
		}
	}
	return out
}

// existingTimeout is how long the check waits for an answer.
const existingTimeout = 6 * time.Second

// CheckExisting connects from this server.
func (n *Local) CheckExisting(ctx context.Context, e instance.Existing) (ExistingCheck, error) {
	if err := e.Check(); err != nil {
		return ExistingCheck{}, usererr.New("%s", err)
	}
	if why := existingProblem(e, false); why != "" {
		return ExistingCheck{}, usererr.New("%s", why)
	}
	return probeExisting(ctx, e), nil
}

// probeExisting asks for e's front page. It follows redirects only to the
// same address and port, so it can't be led anywhere else. Home Assistant
// is then asked as Caddy will ask it, since it answers that differently.
func probeExisting(ctx context.Context, e instance.Existing) ExistingCheck {
	ctx, cancel := context.WithTimeout(ctx, existingTimeout)
	defer cancel()
	from := "" // this server's address, as the service sees it
	get := func(e instance.Existing, path, forwardedFor string) (*http.Response, error) {
		c := http.Client{
			Transport: &http.Transport{DisableKeepAlives: true, Proxy: nil,
				DialContext: func(ctx context.Context, network, addr string) (net.Conn, error) {
					conn, err := (&net.Dialer{}).DialContext(ctx, network, addr)
					if err == nil {
						from, _, _ = net.SplitHostPort(conn.LocalAddr().String())
					}
					return conn, err
				},
				// As Caddy will connect: the certificate isn't checked.
				TLSClientConfig: &tls.Config{InsecureSkipVerify: true, MinVersion: tls.VersionTLS10}},
			CheckRedirect: func(r *http.Request, via []*http.Request) error {
				if len(via) > 5 || r.URL.Scheme != e.Scheme || r.URL.Host != e.HostPort() {
					return http.ErrUseLastResponse
				}
				return nil
			},
		}
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, e.URL()+path, nil)
		if err != nil {
			return nil, err
		}
		if forwardedFor != "" {
			req.Header.Set("X-Forwarded-For", forwardedFor)
		}
		return c.Do(req)
	}
	res, err := get(e, "/", "")
	if err != nil {
		var refused *net.OpError
		if ctx.Err() != nil || errors.As(err, &refused) && refused.Op == "dial" {
			return ExistingCheck{} // nothing there
		}
		// Something is there, but not what was asked for.
		other := e
		other.Scheme = map[string]string{"http": "https", "https": "http"}[e.Scheme]
		if res, err := get(other, "/", ""); err == nil {
			res.Body.Close()
			return ExistingCheck{OtherScheme: true}
		}
		return ExistingCheck{}
	}
	defer res.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(res.Body, 256<<10))
	// Servers told to speak HTTPS often answer plain HTTP with a 400 that
	// says so (nginx, Go).
	if text := strings.ToLower(string(body)); e.Scheme == "http" && res.StatusCode == http.StatusBadRequest &&
		(strings.Contains(text, "https port") || strings.Contains(text, "to an https server")) {
		return ExistingCheck{OtherScheme: true}
	}
	out := ExistingCheck{Answered: true, Title: pageTitle(string(body))}
	if out.Title != homeAssistant {
		return out
	}
	// A page can be called anything, so its manifest has to agree.
	manifest, err := get(e, "/manifest.json", "")
	if err != nil {
		return out
	}
	defer manifest.Body.Close()
	var app struct{ Name string }
	if json.NewDecoder(io.LimitReader(manifest.Body, 256<<10)).Decode(&app) != nil || app.Name != homeAssistant {
		return out
	}
	out.HomeAssistant, out.From = true, from
	// As a visitor at this server's own address, which is on the home
	// network, so nothing in Home Assistant counts it as a stranger.
	if passed, err := get(e, "/", from); err == nil {
		passed.Body.Close()
		out.RefusesProxy = passed.StatusCode == http.StatusBadRequest
	}
	return out
}

// homeAssistant is what Home Assistant calls its pages and itself.
const homeAssistant = "Home Assistant"

// pageTitle is an HTML page's title, on one line and at most 60
// characters.
func pageTitle(page string) string {
	z := html.NewTokenizer(strings.NewReader(page))
	for {
		switch z.Next() {
		case html.ErrorToken:
			return ""
		case html.StartTagToken:
			if name, _ := z.TagName(); string(name) != "title" || z.Next() != html.TextToken {
				continue
			}
			t := []rune(strings.Join(strings.Fields(string(z.Text())), " "))
			if len(t) > 60 {
				t = append(t[:59], '…')
			}
			return string(t)
		}
	}
}

// existingPath is the check on the lab API.
const existingPath = "/v1/existing/check"

// Existing asks the server.
func (r *Remote) Existing() Existing { return r }

// CheckExisting asks the server. One from before existing services answers
// 404 (ErrNotFound).
func (r *Remote) CheckExisting(ctx context.Context, e instance.Existing) (ExistingCheck, error) {
	var out ExistingCheck
	err := r.call(ctx, http.MethodPost, existingPath, e, &out)
	if re := (*labnet.RemoteError)(nil); errors.As(err, &re) && re.Status == http.StatusNotFound {
		return out, ErrNotFound
	}
	return out, err
}

// existingRoutes serves Existing on the lab API.
func (s *Server) existingRoutes(handle handleFunc) {
	existing := capRoute(handle, offered(s.Node.Existing))
	existing("POST "+existingPath, func(x Existing, r *http.Request) (any, error) {
		e, err := body[instance.Existing](r)
		if err != nil {
			return nil, err
		}
		return x.CheckExisting(r.Context(), e)
	})
}
