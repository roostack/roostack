package labnet

import (
	"context"
	"errors"
	"net/netip"
	"testing"
	"time"

	"roostack.cloud/roostack/internal/agent"
	"roostack.cloud/roostack/internal/config"
)

// seekAgent is a server's WireGuard as Seek sees it.
type seekAgent struct {
	applied []agent.WireGuard
	status  agent.WireGuardStatus
}

func (a *seekAgent) ApplyWireGuard(_ context.Context, wg agent.WireGuard) (string, error) {
	a.applied = append(a.applied, wg)
	return "", nil
}
func (a *seekAgent) WireGuardStatus(context.Context, string) (agent.WireGuardStatus, error) {
	return a.status, nil
}

// A server whose controller is gone tries the lab's other servers, and
// follows the first whose certificate says it runs the lab in a higher
// epoch; with none, its link goes back to its controller.
func TestSeek(t *testing.T) {
	defer func(d time.Duration) { seekWait = d }(seekWait)
	seekWait = 50 * time.Millisecond
	ctx := context.Background()
	dir := t.TempDir()
	m := Membership{Role: config.RoleNode, Addr: netip.MustParseAddr("100.96.0.3"), PrefixBits: 24, ControllerID: "n-0000000001",
		ControllerAddr: ControllerAddr, Epoch: 2, LabName: "Smiths' lab"}
	if err := m.Save(dir); err != nil {
		t.Fatal(err)
	}
	ag := &seekAgent{status: agent.WireGuardStatus{Handshakes: map[string]int64{"hubkey": 1, "linkkey": 2},
		Endpoints: map[string]string{"hubkey": "203.0.113.7:51820", "linkkey": "192.168.1.5:51820"}}}
	candidates := []Candidate{
		{ID: "n-0000000001", Key: "hubkey", Endpoint: "203.0.113.7:51820"}, // the controller itself
		{ID: "n-0000000002", Key: "k2", Endpoint: "192.168.1.5:51820"},     // a server, not the controller
		{ID: "n-0000000004", Key: "k4", Endpoint: "198.51.100.9:51820"},    // promoted
	}
	epochs := map[string]int{"n-0000000002": 2, "n-0000000004": 3}
	dial := func(_ context.Context, id string) (int, error) {
		if e, ok := epochs[id]; ok {
			return e, nil
		}
		return 0, errors.New("no answer")
	}
	ok, err := Seek(ctx, dir, ag, candidates, []string{"linkkey"}, dial)
	if err != nil || !ok {
		t.Fatalf("seek: %v %v", ok, err)
	}
	if len(ag.applied) != 2 || ag.applied[1].Peers[0].PublicKey != "k4" || ag.applied[1].Peers[0].Endpoint != "198.51.100.9:51820" ||
		ag.applied[1].Address != "100.96.0.3/24" {
		t.Fatalf("links: %+v", ag.applied)
	}
	got, _, _ := LoadMembership(dir)
	if got.ControllerID != "n-0000000004" || got.Epoch != 3 || got.Addr != m.Addr || got.LabName != "Smiths' lab" {
		t.Errorf("membership: %+v", got)
	}

	// None promoted: the link goes back to the controller.
	m.Save(dir)
	ag.applied = nil
	delete(epochs, "n-0000000004")
	if ok, err := Seek(ctx, dir, ag, candidates, []string{"linkkey"}, dial); ok || err != nil {
		t.Fatalf("none: %v %v", ok, err)
	}
	last := ag.applied[len(ag.applied)-1]
	if last.Peers[0].PublicKey != "hubkey" || last.Peers[0].Endpoint != "203.0.113.7:51820" {
		t.Errorf("put back: %+v", last)
	}
	if got, _, _ := LoadMembership(dir); got.ControllerID != "n-0000000001" {
		t.Errorf("membership changed: %+v", got)
	}
}
