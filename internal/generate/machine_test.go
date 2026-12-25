package generate

import (
	"strings"
	"testing"

	"roostack.cloud/roostack/internal/instance"
	"roostack.cloud/roostack/internal/pkgspec"
)

// Home Assistant refuses every visitor whose address it's told by a server
// it doesn't trust, so Caddy leaves the addresses out until it does, and
// passes them on from then: what it lets people do at home is only for home.
func TestMachineVisitors(t *testing.T) {
	for _, trusts := range []bool{false, true} {
		out, err := Service(testLab(), pkgspec.HomeAssistant(), &instance.Instance{Package: pkgspec.HomeAssistantName,
			Version: pkgspec.HomeAssistant().Version, Updates: "notify", Machine: &instance.Machine{MemoryMB: 4096, TrustsProxy: trusts},
			Routes: map[string]instance.RouteOverride{"web": {Subdomain: "home", Port: 20001}}})
		if err != nil {
			t.Fatal(err)
		}
		if hidden := strings.Contains(out.CaddySite.Content, "header_up -X-Forwarded-For"); hidden == trusts {
			t.Errorf("trusted %v: visitors' addresses are left out: %v", trusts, hidden)
		}
	}
}
