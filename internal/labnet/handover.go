package labnet

import (
	"cmp"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"roostack.cloud/roostack/internal/agent"
	"roostack.cloud/roostack/internal/config"
	"roostack.cloud/roostack/internal/fsutil"
	"roostack.cloud/roostack/internal/nodeid"
	"roostack.cloud/roostack/internal/store"
)

// Handing the lab to another controller (docs/CONTROLLER-HANDOVER-PLAN.md):
// before the switch, the controller tells every server who the next
// controller is, in which epoch, and how to reach it (a Handover, kept as
// pending). At the switch it tells each to follow, and a server that
// misses that will follow by itself once its controller has been silent
// for a while (FollowSilence). Following changes only this server's link to the
// hub and its membership; Roostack then restarts so that every part of it
// takes the new controller.

// Handover is what a server needs to follow the next controller.
type Handover struct {
	// Epoch is the next controller's: one more than the current one.
	Epoch        int    `json:"epoch"`
	ControllerID string `json:"controller_id"`
	// HubKey is the next controller's WireGuard public key, and
	// HubEndpoint where this server reaches it (host:port), or "" when the
	// next controller connects to this server instead (it listens on
	// agent.WireGuardPort, as a cloud server whose controller is at home).
	HubKey      string `json:"hub_key"`
	HubEndpoint string `json:"hub_endpoint,omitempty"`
	// Addr is this server's own address on Roostack's network afterwards:
	// every server keeps its own (the maintainer, 2026-12-01: backup URLs
	// name them), and ControllerAddr goes beside the next controller's.
	// Only the lab's first controller, whose own address was
	// ControllerAddr, takes a free one (Moved).
	Addr       netip.Addr `json:"addr"`
	PrefixBits int        `json:"prefix_bits"`
	// LabName and UI are the lab's name and where its pages will be, for
	// this server's own page (Membership).
	LabName string `json:"lab_name,omitempty"`
	UI      string `json:"ui,omitempty"`
	// Moved is where the old controller's own address went, when it was
	// ControllerAddr (the lab's first controller): it takes a free one, and
	// each server's backups at its store, named by ControllerAddr, follow
	// it there (every other server keeps its address). Zero otherwise.
	Moved netip.Addr `json:"moved,omitzero"`
	// Become is set for the server taking the job over: it installs the
	// lab's state beforehand (package handover) and, at the switch, takes
	// ControllerAddr and gives itself a controller's certificate in Epoch,
	// rather than following anyone. HubKey and HubEndpoint aren't used.
	Become bool `json:"become,omitempty"`
}

// Validate checks a hand-over as a server receives it.
func (h Handover) Validate() error {
	var errs []error
	if h.Epoch < 1 {
		errs = append(errs, fmt.Errorf("epoch %d: a hand-over's epoch starts at 1", h.Epoch))
	}
	if !nodeid.ValidID(h.ControllerID) {
		errs = append(errs, fmt.Errorf("invalid controller ID %q", h.ControllerID))
	}
	p := netip.PrefixFrom(ControllerAddr, h.PrefixBits).Masked()
	if h.PrefixBits < 16 || h.PrefixBits > 30 || !p.Contains(h.Addr) || h.Addr == ControllerAddr || h.Addr == p.Addr() {
		errs = append(errs, fmt.Errorf("address %s/%d isn't one for a server on Roostack's network", h.Addr, h.PrefixBits))
	}
	if h.Moved.IsValid() && (!p.Contains(h.Moved) || h.Moved == ControllerAddr || h.Moved == p.Addr()) {
		errs = append(errs, fmt.Errorf("the old controller's new address %s isn't one for a server on Roostack's network", h.Moved))
	}
	if h.Become {
		return errors.Join(errs...)
	}
	if raw, err := base64.StdEncoding.DecodeString(h.HubKey); err != nil || len(raw) != 32 {
		errs = append(errs, errors.New("invalid WireGuard key for the next controller"))
	}
	if h.HubEndpoint != "" {
		host, port, err := net.SplitHostPort(h.HubEndpoint)
		if n, perr := strconv.Atoi(port); err != nil || host == "" || perr != nil || n < 1 || n > 65535 {
			errs = append(errs, fmt.Errorf("endpoint %q must be host:port", h.HubEndpoint))
		}
	}
	return errors.Join(errs...)
}

// WireGuard is this server's link to the next controller: its address,
// and the hub as its one peer, carrying the whole network.
func (h Handover) WireGuard() agent.WireGuard {
	wg := agent.WireGuard{Address: fmt.Sprintf("%s/%d", h.Addr, h.PrefixBits),
		Peers: []agent.Peer{{PublicKey: h.HubKey, Endpoint: h.HubEndpoint, Keepalive: Keepalive,
			AllowedIPs: []string{netip.PrefixFrom(h.Addr, h.PrefixBits).Masked().String()}}}}
	if h.HubEndpoint == "" {
		// The next controller dials, and keeps the link open.
		wg.ListenPort, wg.Peers[0].Keepalive = agent.WireGuardPort, 0
	}
	return wg
}

// FollowSilence is how long a server with a pending hand-over waits
// without hearing from its controller before it follows the next one by
// itself: the switch has happened without it (it was unreachable at that
// moment).
const FollowSilence = 10 * time.Minute

// pendingFile is where a server keeps a hand-over it was told about.
func pendingFile(stateDir string) string {
	return filepath.Join(IdentityDir(stateDir), "handover.json")
}

// SavePending keeps a hand-over until the switch. It's refused unless its
// epoch is higher than the one this server is in.
func (h Handover) SavePending(stateDir string) error {
	if err := h.Validate(); err != nil {
		return err
	}
	m, ok, err := LoadMembership(stateDir)
	if err != nil {
		return err
	}
	if !ok {
		return errors.New("this server isn't in a lab")
	}
	if h.Epoch <= m.Epoch {
		return fmt.Errorf("this server already follows a controller in epoch %d, so it won't take a hand-over to epoch %d", m.Epoch, h.Epoch)
	}
	data, err := json.Marshal(h)
	if err != nil {
		return err
	}
	return fsutil.WritePrivate(pendingFile(stateDir), data)
}

// LoadPending is the hand-over this server was told about, if any.
func LoadPending(stateDir string) (h Handover, ok bool, err error) {
	data, err := os.ReadFile(pendingFile(stateDir))
	if errors.Is(err, os.ErrNotExist) {
		return h, false, nil
	}
	if err != nil {
		return h, false, err
	}
	if err := json.Unmarshal(data, &h); err != nil {
		return h, false, fmt.Errorf("%s: %w", pendingFile(stateDir), err)
	}
	return h, true, nil
}

// ClearPending forgets a hand-over that won't happen.
func ClearPending(stateDir string) error {
	err := os.Remove(pendingFile(stateDir))
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	return err
}

// Follow makes this server a node of the controller its pending hand-over
// names: its link to the hub changes first, then its membership, and the
// pending hand-over is cleared. The caller restarts Roostack afterwards.
// It does nothing (ok false) without a pending hand-over.
func Follow(ctx context.Context, stateDir string, ag WireGuardAgent) (ok bool, err error) {
	h, ok, err := LoadPending(stateDir)
	if err != nil || !ok {
		return false, err
	}
	m, inLab, err := LoadMembership(stateDir)
	if err != nil {
		return false, err
	}
	if !inLab || h.Epoch <= m.Epoch {
		// Already following it, or something newer.
		return false, ClearPending(stateDir)
	}
	if h.Become {
		return false, errors.New("this server is taking the job over, so it has no one to follow")
	}
	if _, err := ag.ApplyWireGuard(ctx, h.WireGuard()); err != nil {
		return false, fmt.Errorf("connecting to the next controller: %w", err)
	}
	next := Membership{Role: config.RoleNode, Addr: h.Addr, PrefixBits: h.PrefixBits, ControllerID: h.ControllerID,
		ControllerAddr: ControllerAddr, Epoch: h.Epoch, LabName: cmp.Or(h.LabName, m.LabName), UI: cmp.Or(h.UI, m.UI)}
	if err := next.Save(stateDir); err != nil {
		return false, err
	}
	if err := followStore(stateDir, h.Moved); err != nil {
		return false, err
	}
	return true, ClearPending(stateDir)
}

// followStore points this server's backups at the old controller's store
// at its new address, moved (zero: it didn't move): a URL naming
// ControllerAddr's store (rest:http://100.96.0.1:…) names it there.
func followStore(stateDir string, moved netip.Addr) error {
	if !moved.IsValid() {
		return nil
	}
	file := filepath.Join(stateDir, "lab.yaml")
	if _, err := os.Stat(file); errors.Is(err, os.ErrNotExist) {
		return nil
	}
	return config.Update(file, func(l *config.Lab) {
		l.Backup.Repository = MovedStore(l.Backup.Repository, moved)
		for i := range l.Backup.Copies {
			l.Backup.Copies[i].Repository = MovedStore(l.Backup.Copies[i].Repository, moved)
		}
	})
}

// MovedStore is a repository URL with ControllerAddr's store at moved
// instead, unchanged if it names another.
func MovedStore(repo string, moved netip.Addr) string {
	return strings.Replace(repo, "//"+ControllerAddr.String()+":", "//"+moved.String()+":", 1)
}

// Become makes this server the lab's controller, at the switch of a
// hand-over whose lab state it has installed: a controller's certificate
// in the new epoch from the lab's certificate authority (now here), and
// the controller's membership. The caller restarts Roostack, which then
// runs the hub (Hub.Start).
func Become(stateDir, selfID string) error {
	h, ok, err := LoadPending(stateDir)
	if err != nil {
		return err
	}
	if !ok || !h.Become {
		return errors.New("this server isn't taking the lab's controller's job over")
	}
	if _, err := os.Stat(filepath.Join(CADir(stateDir), "ca.key")); err != nil {
		return fmt.Errorf("the lab's certificate authority isn't here yet: %w", err)
	}
	ca, err := LoadOrCreateCA(CADir(stateDir), h.LabName)
	if err != nil {
		return err
	}
	id := Identity{Dir: IdentityDir(stateDir)}
	csr, err := id.CSR(selfID)
	if err != nil {
		return err
	}
	cert, _, err := ca.IssueController(csr, selfID, h.Epoch, h.Addr)
	if err != nil {
		return err
	}
	if err := id.Save(cert, CertPEM(ca.Cert)); err != nil {
		return err
	}
	next := Membership{Role: config.RoleController, Addr: h.Addr, PrefixBits: h.PrefixBits, Epoch: h.Epoch}
	if err := next.Save(stateDir); err != nil {
		return err
	}
	// Its assignment as a node isn't needed any more.
	os.Remove(filepath.Join(IdentityDir(stateDir), "assignment.json"))
	return ClearPending(stateDir)
}

// PlanHandover works out what each server needs to follow next, the
// server taking the job over, by ID; this controller's own is under its
// ID. endpoint is where the servers that dial the hub will reach next
// (host:port): "" means where this controller dials it now, for a server
// it dials (a cloud server). The servers this controller dials will be
// dialled by next in its place, at the same address. oldDial is where
// next will dial this controller once it's a node, "" when it will dial
// next instead.
func (h *Hub) PlanHandover(ctx context.Context, next, endpoint, oldDial string) (map[string]Handover, error) {
	m, ok, err := LoadMembership(h.StateDir)
	if err != nil {
		return nil, err
	}
	if !ok || m.Role != config.RoleController {
		return nil, errors.New("only the lab's controller can hand it over")
	}
	servers, err := h.Store.Servers(ctx)
	if err != nil {
		return nil, err
	}
	i := slices.IndexFunc(servers, func(s store.Server) bool { return s.ID == next })
	if i < 0 {
		return nil, fmt.Errorf("%s isn't one of this lab's servers", next)
	}
	n := servers[i]
	endpoint = cmp.Or(endpoint, n.Dial)
	if endpoint == "" {
		return nil, fmt.Errorf("say where the lab's other servers will reach %s (its address and WireGuard's port, %d)", n.Name, agent.WireGuardPort)
	}
	if _, err := netip.ParseAddr(n.Addr); err != nil {
		return nil, fmt.Errorf("%s's address: %w", n.Name, err)
	}
	// The old controller keeps its own address, unless that's
	// ControllerAddr (the lab's first controller): then a free one.
	ownAddr, moved := m.Addr, netip.Addr{}
	if ownAddr == ControllerAddr {
		if moved, err = h.freeAddr(ctx); err != nil {
			return nil, err
		}
		ownAddr = moved
	}
	base := Handover{Epoch: m.Epoch + 1, ControllerID: next, HubKey: n.PublicKey, PrefixBits: m.PrefixBits,
		LabName: h.LabName(), UI: h.UI, Moved: moved}
	out := map[string]Handover{}
	for _, s := range servers {
		if s.ID == next {
			continue
		}
		x := base
		x.Addr, err = netip.ParseAddr(s.Addr)
		if err != nil {
			return nil, fmt.Errorf("%s's address: %w", s.Name, err)
		}
		if s.Dial == "" {
			x.HubEndpoint = endpoint
		}
		out[s.ID] = x
	}
	own := base
	own.Addr = ownAddr
	if oldDial == "" {
		own.HubEndpoint = endpoint
	}
	out[h.Self.ID] = own
	for id, x := range out {
		if err := x.Validate(); err != nil {
			return nil, fmt.Errorf("the hand-over for %s: %w", id, err)
		}
	}
	return out, nil
}
