package instance

import (
	"errors"
	"fmt"
	"net/netip"
	"net/url"
	"strconv"
	"strings"
)

// Existing is where an existing service is on the home network (SPEC.md
// §8.6): something Roostack gives a web address but doesn't run.
type Existing struct {
	// Scheme is http or https. An https one's certificate isn't checked:
	// it's nearly always one it made itself.
	Scheme string `yaml:"scheme" json:"scheme"`
	// Address is its IPv4 address, never a name: a name could lead
	// somewhere else after the check that it's on the home network.
	Address string `yaml:"address" json:"address"`
	Port    int    `yaml:"port" json:"port"`
}

// ParseExisting reads an existing service's address as people type it
// into a browser (http://192.168.1.20:8111). The error says what to
// change, for people.
func ParseExisting(raw string) (*Existing, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return nil, errors.New("Give its address on your home network, such as http://192.168.1.20:8111.")
	}
	scheme, _, ok := strings.Cut(raw, "://")
	if !ok {
		return nil, errors.New("Start its address with http:// or https://, as it is in your browser.")
	}
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" {
		return nil, errors.New("Roostack can't read that address. It should look like http://192.168.1.20:8111.")
	}
	e := &Existing{Scheme: strings.ToLower(scheme), Address: u.Hostname(), Port: 80}
	switch e.Scheme {
	case "http":
	case "https":
		e.Port = 443
	default:
		return nil, errors.New("Start its address with http:// or https://, as it is in your browser.")
	}
	if u.User != nil || u.Path != "" && u.Path != "/" || u.RawQuery != "" || u.Fragment != "" {
		return nil, errors.New("Give only the start of its address, up to the port, such as http://192.168.1.20:8111, without what comes after it.")
	}
	if p := u.Port(); p != "" {
		if e.Port, err = strconv.Atoi(p); err != nil {
			return nil, errors.New("Its port must be a number from 1 to 65535.")
		}
	}
	if _, err := netip.ParseAddr(e.Address); err != nil {
		return nil, errors.New("Give its address as a number, such as 192.168.1.20, rather than a name. Your router can show you which number it has.")
	}
	return e, e.Check()
}

// Check says why e can't be where an existing service is, for people, or
// nil. Its server checks more: that the address is on a network of its
// own (node's existing.go).
func (e *Existing) Check() error {
	a, err := netip.ParseAddr(e.Address)
	switch {
	case e.Scheme != "http" && e.Scheme != "https":
		return errors.New("Start its address with http:// or https://, as it is in your browser.")
	case err != nil || !a.Is4() || a.String() != e.Address:
		return errors.New("Give its address as an IPv4 number, such as 192.168.1.20.")
	case !a.IsPrivate():
		return fmt.Errorf("%s isn't an address on a home network: those start with 192.168, 10, or 172.16 to 172.31.", a)
	case e.Port < 1 || e.Port > 65535:
		return errors.New("Its port must be a number from 1 to 65535.")
	}
	return nil
}

// HostPort is its address and port, as in 192.168.1.20:8111.
func (e *Existing) HostPort() string {
	return e.Address + ":" + strconv.Itoa(e.Port)
}

// URL is its address as people type it into a browser.
func (e *Existing) URL() string { return e.Scheme + "://" + e.HostPort() }

// HTTPS says whether it answers HTTPS.
func (e *Existing) HTTPS() bool { return e.Scheme == "https" }
