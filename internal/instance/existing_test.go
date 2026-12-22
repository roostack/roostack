package instance

import (
	"strings"
	"testing"

	"roostack.cloud/roostack/internal/pkgspec"
)

func TestParseExisting(t *testing.T) {
	for _, tt := range []struct{ in, want, err string }{
		{in: "http://192.168.1.20:8111", want: "http://192.168.1.20:8111"},
		{in: " HTTPS://192.168.1.20/ ", want: "https://192.168.1.20:443"},
		{in: "http://10.0.0.5", want: "http://10.0.0.5:80"},
		{in: "", err: "Give its address"},
		{in: "192.168.1.20:8111", err: "http:// or https://"},
		{in: "ftp://192.168.1.20", err: "http:// or https://"},
		{in: "http://nas.local:5000", err: "rather than a name"},
		{in: "http://192.168.1.20/files/", err: "only the start"},
		{in: "http://me:pw@192.168.1.20", err: "only the start"},
		{in: "http://8.8.8.8", err: "isn't an address on a home network"},
		{in: "http://127.0.0.1", err: "isn't an address on a home network"},
		{in: "http://169.254.169.254", err: "isn't an address on a home network"},
		{in: "http://100.96.0.1", err: "isn't an address on a home network"},
		{in: "http://[fd00::1]:80", err: "IPv4"},
		{in: "http://192.168.1.20:70000", err: "1 to 65535"},
		{in: "http://192.168.1.20:0", err: "1 to 65535"},
	} {
		e, err := ParseExisting(tt.in)
		switch {
		case tt.err != "":
			if err == nil || !strings.Contains(err.Error(), tt.err) {
				t.Errorf("%q: err %v, want %q", tt.in, err, tt.err)
			}
		case err != nil:
			t.Errorf("%q: %v", tt.in, err)
		case e.URL() != tt.want:
			t.Errorf("%q: %s, want %s", tt.in, e.URL(), tt.want)
		}
	}
}

// An existing service must say where it is, and nothing else may.
func TestValidateExisting(t *testing.T) {
	at := &Existing{Scheme: "http", Address: "192.168.1.20", Port: 80}
	in := &Instance{Package: pkgspec.ExistingName, Name: "existing-nas", Version: pkgspec.Existing().Version, Updates: "notify", Existing: at}
	if err := in.Validate(pkgspec.Existing()); err != nil {
		t.Error(err)
	}
	in.Existing = nil
	if err := in.Validate(pkgspec.Existing()); err == nil {
		t.Error("no address was allowed")
	}
	other := &Instance{Package: "app", Version: "1", Updates: "notify", Existing: at}
	if err := other.Validate(&pkgspec.Package{Name: "app", Version: "1"}); err == nil || !strings.Contains(err.Error(), "only for an existing service") {
		t.Errorf("another package's: %v", err)
	}
}
