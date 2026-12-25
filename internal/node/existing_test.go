package node

import (
	"context"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"net/url"
	"strconv"
	"strings"
	"testing"

	"roostack.cloud/roostack/internal/generate"
	"roostack.cloud/roostack/internal/instance"
	"roostack.cloud/roostack/internal/pkgspec"
	"roostack.cloud/roostack/internal/reconcile"
	"roostack.cloud/roostack/internal/state"
)

// atHome gives the server a home network of its own for a test.
func atHome(t *testing.T, public bool, own string, nets ...string) {
	t.Helper()
	n, o, p := homeNets, ownAddrs, publicIPv4
	t.Cleanup(func() { homeNets, ownAddrs, publicIPv4 = n, o, p })
	homeNets = func() []netip.Prefix {
		var out []netip.Prefix
		for _, s := range nets {
			out = append(out, netip.MustParsePrefix(s))
		}
		return out
	}
	ownAddrs = func() []netip.Addr { return []netip.Addr{netip.MustParseAddr(own)} }
	publicIPv4 = func() bool { return public }
}

func TestExistingProblem(t *testing.T) {
	const home = "192.168.1.0/24"
	for _, tt := range []struct {
		name, addr string
		public     bool
		nets       []string
		starting   bool
		want       string // part of the sentence, or "" for allowed
	}{
		{name: "on the home network", addr: "192.168.1.20", nets: []string{home}},
		{name: "this server itself", addr: "192.168.1.2", nets: []string{home}, want: "own address"},
		{name: "another network", addr: "10.0.0.9", nets: []string{home}, want: "isn't on this server's home network (192.168.1.0/24)"},
		{name: "a cloud server's shared network", addr: "192.168.1.20", public: true, nets: []string{home}, want: "in the cloud"},
		{name: "no home network", addr: "192.168.1.20", want: "isn't on a home network"},
		{name: "no network yet at boot", addr: "192.168.1.20", starting: true},
		{name: "itself, at boot", addr: "192.168.1.2", starting: true, want: "own address"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			atHome(t, tt.public, "192.168.1.2", tt.nets...)
			got := existingProblem(instance.Existing{Scheme: "http", Address: tt.addr, Port: 80}, tt.starting)
			if (got == "") != (tt.want == "") || !strings.Contains(got, tt.want) {
				t.Errorf("got %q, want %q", got, tt.want)
			}
		})
	}
}

// What's applied leaves out a forwarder to an address the server refuses,
// even though the controller asked for it, and keeps the rest.
func TestCheckForwarders(t *testing.T) {
	atHome(t, false, "192.168.1.2", "192.168.1.0/24")
	svc := func(name, addr string) state.Service {
		return state.Service{Package: pkgspec.Existing(), Instance: &instance.Instance{Package: pkgspec.ExistingName, Name: name,
			Existing: &instance.Existing{Scheme: "http", Address: addr, Port: 80}}}
	}
	units := []generate.File{{Name: "x.socket"}}
	good := &generate.Output{Service: "existing-nas", UserUnits: units, Units: []string{"x.socket"}}
	bad := &generate.Output{Service: "existing-self", UserUnits: units, Units: []string{"x.socket"}}
	why := (&Local{}).checkForwarders([]state.Service{svc("existing-nas", "192.168.1.20"), svc("existing-self", "192.168.1.2")},
		&reconcile.Desired{Services: []*generate.Output{good, bad}})
	if len(why) != 1 || !strings.Contains(why[0], "own address") {
		t.Errorf("why = %q", why)
	}
	if len(good.UserUnits) != 1 || len(bad.UserUnits)+len(bad.Units) != 0 {
		t.Errorf("good %v, bad %v", good.UserUnits, bad.UserUnits)
	}
}

func TestProbeExisting(t *testing.T) {
	at := func(raw, scheme string) instance.Existing {
		u, _ := url.Parse(raw)
		port, _ := strconv.Atoi(u.Port())
		return instance.Existing{Scheme: scheme, Address: u.Hostname(), Port: port}
	}
	page := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/":
			http.Redirect(w, r, "/login", http.StatusFound)
		default:
			fmt.Fprint(w, "<html><head><title>\n My  NAS &amp; files</title></head><body>hi</body></html>")
		}
	})
	plain, secure := httptest.NewServer(page), httptest.NewTLSServer(page)
	defer plain.Close()
	defer secure.Close()
	elsewhere := httptest.NewServer(http.RedirectHandler(plain.URL+"/login", http.StatusFound))
	defer elsewhere.Close()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	closed := "http://" + l.Addr().String()
	l.Close()

	// Home Assistant, refusing proxies as it does until it's told to trust
	// one, and something else that only has its page's title.
	ha := func(trusts, manifest bool) string {
		s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch {
			case r.Header.Get("X-Forwarded-For") != "" && !trusts:
				http.Error(w, "400: Bad Request", http.StatusBadRequest)
			case r.URL.Path == "/manifest.json" && manifest:
				fmt.Fprint(w, `{"name": "Home Assistant", "short_name": "Home Assistant"}`)
			default:
				fmt.Fprint(w, "<title>Home Assistant</title>")
			}
		}))
		t.Cleanup(s.Close)
		return s.URL
	}

	for _, tt := range []struct {
		name string
		e    instance.Existing
		want ExistingCheck
	}{
		{"http", at(plain.URL, "http"), ExistingCheck{Answered: true, Title: "My NAS & files"}},
		{"https with its own certificate", at(secure.URL, "https"), ExistingCheck{Answered: true, Title: "My NAS & files"}},
		{"http, but it's https", at(secure.URL, "http"), ExistingCheck{OtherScheme: true}},
		{"https, but it's http", at(plain.URL, "https"), ExistingCheck{OtherScheme: true}},
		// It answers, but its redirect elsewhere isn't followed.
		{"redirects elsewhere", at(elsewhere.URL, "http"), ExistingCheck{Answered: true}},
		{"Home Assistant, not trusting this server", at(ha(false, true), "http"),
			ExistingCheck{Answered: true, Title: "Home Assistant", HomeAssistant: true, RefusesProxy: true, From: "127.0.0.1"}},
		{"Home Assistant, trusting it", at(ha(true, true), "http"),
			ExistingCheck{Answered: true, Title: "Home Assistant", HomeAssistant: true, From: "127.0.0.1"}},
		{"only called Home Assistant", at(ha(false, false), "http"), ExistingCheck{Answered: true, Title: "Home Assistant"}},
		{"nothing there", at(closed, "http"), ExistingCheck{}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			if got := probeExisting(context.Background(), tt.e); got != tt.want {
				t.Errorf("got %+v, want %+v", got, tt.want)
			}
		})
	}
}
