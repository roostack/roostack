package node

import (
	"slices"
	"testing"
)

// TestWithoutOwnNetworks: a server leaves its own home network, and the
// lab's address on it, out of its link to the controller, and keeps the
// rest (another home network, the VPN's devices' range).
func TestWithoutOwnNetworks(t *testing.T) {
	to := []string{"10.0.2.15/32", "10.0.2.0/24", "192.168.1.0/24", "100.100.0.0/16", "not a network"}
	keep, left := withoutOwnNetworks(to, []string{"10.0.2.15"})
	if want := []string{"192.168.1.0/24", "100.100.0.0/16", "not a network"}; !slices.Equal(keep, want) {
		t.Errorf("kept %v, want %v", keep, want)
	}
	if want := []string{"10.0.2.15/32", "10.0.2.0/24"}; !slices.Equal(left, want) {
		t.Errorf("left out %v, want %v", left, want)
	}
	if keep, left := withoutOwnNetworks(to, nil); !slices.Equal(keep, to) || left != nil {
		t.Errorf("with no home addresses: kept %v, left out %v", keep, left)
	}
}
