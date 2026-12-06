package labnet

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"net"
	"slices"
	"strconv"
	"time"

	"roostack.cloud/roostack/internal/agent"
	"roostack.cloud/roostack/internal/config"
)

// Finding a controller promoted from a replica (SPEC.md §10.1,
// "Promotion"; the maintainer's choice of 2026-12-06): the controller this
// server followed is gone, and the server the Owner promoted can't tell
// this one, since this server's only way to the others was through the
// old controller. So once its controller has been silent for SeekSilence,
// this server tries each of the lab's other servers it knows (Candidate,
// from its assignment): it points its link to the hub at that server and
// asks for the lab API at the controller's address there. It follows only
// a server whose certificate the lab's certificate authority signed for
// the controller in an epoch above the one it knows, which only a server
// that opened a replica with the recovery key can have. If none is, its
// link goes back to the controller it follows, for when it comes back.

// SeekSilence is how long a server waits without hearing from its
// controller before it looks for a promoted one.
const SeekSilence = 10 * time.Minute

// seekWait is how long Seek waits for each candidate to answer.
var seekWait = 30 * time.Second

// Candidate is one of the lab's other servers, as Seek tries it: its ID,
// its key on Roostack's network, and where this server reaches it.
type Candidate struct {
	ID, Key, Endpoint string
}

// Seek looks for a promoted controller among candidates and follows the
// first it finds (ok true; the caller restarts Roostack). links are this
// server's direct links' keys, which aren't the hub. dial checks a
// candidate (nil: the lab API at ControllerAddr); tests replace it.
func Seek(ctx context.Context, stateDir string, ag WireGuardAgent, candidates []Candidate, links []string,
	dial func(ctx context.Context, id string) (epoch int, err error)) (ok bool, err error) {
	m, inLab, err := LoadMembership(stateDir)
	if err != nil || !inLab || m.Role != config.RoleNode {
		return false, err
	}
	st, sok := ag.(interface {
		WireGuardStatus(ctx context.Context, iface string) (agent.WireGuardStatus, error)
	})
	if !sok {
		return false, errors.New("can't read this server's link")
	}
	ws, err := st.WireGuardStatus(ctx, agent.WireGuardInterface)
	if err != nil {
		return false, err
	}
	// The way back: the hub is the one peer that isn't a direct link.
	back := Handover{ControllerID: m.ControllerID, Addr: m.Addr, PrefixBits: m.PrefixBits}
	for key := range ws.Handshakes {
		if !slices.Contains(links, key) {
			back.HubKey, back.HubEndpoint = key, ws.Endpoints[key]
		}
	}
	if dial == nil {
		dial = func(ctx context.Context, id string) (int, error) { return controllerEpochAt(ctx, stateDir, id) }
	}
	for _, c := range candidates {
		if c.ID == m.ControllerID || c.Key == "" || c.Endpoint == "" {
			continue
		}
		h := Handover{ControllerID: c.ID, HubKey: c.Key, HubEndpoint: c.Endpoint, Addr: m.Addr, PrefixBits: m.PrefixBits}
		if _, err := ag.ApplyWireGuard(ctx, h.WireGuard()); err != nil {
			continue
		}
		epoch, found := 0, false
		for deadline := time.Now().Add(seekWait); time.Now().Before(deadline) && ctx.Err() == nil; {
			e, err := dial(ctx, c.ID)
			if err == nil {
				epoch, found = e, e > m.Epoch
				break
			}
			time.Sleep(2 * time.Second)
		}
		if !found {
			continue
		}
		next := Membership{Role: config.RoleNode, Addr: m.Addr, PrefixBits: m.PrefixBits, ControllerID: c.ID,
			ControllerAddr: ControllerAddr, Epoch: epoch, LabName: m.LabName, UI: m.UI}
		return true, next.Save(stateDir)
	}
	if back.HubKey != "" {
		if _, err := ag.ApplyWireGuard(ctx, back.WireGuard()); err != nil {
			return false, fmt.Errorf("putting the link to the controller back: %w", err)
		}
	}
	return false, nil
}

// controllerEpochAt asks for the lab API at the controller's address,
// expecting server id there, and gives the epoch its certificate is the
// controller's for: an error unless the lab's certificate authority signed
// it for the controller.
func controllerEpochAt(ctx context.Context, stateDir, id string) (int, error) {
	conf, err := Identity{Dir: IdentityDir(stateDir)}.ClientTLS(id)
	if err != nil {
		return 0, err
	}
	d := tls.Dialer{Config: conf, NetDialer: &net.Dialer{Timeout: 5 * time.Second}}
	conn, err := d.DialContext(ctx, "tcp", net.JoinHostPort(ControllerAddr.String(), strconv.Itoa(Port)))
	if err != nil {
		return 0, err
	}
	defer conn.Close()
	certs := conn.(*tls.Conn).ConnectionState().PeerCertificates
	if len(certs) == 0 {
		return 0, errors.New("no certificate")
	}
	epoch, ok := ControllerEpoch(certs[0])
	if !ok {
		return 0, fmt.Errorf("%s isn't the lab's controller", id)
	}
	return epoch, nil
}
