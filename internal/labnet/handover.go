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
	// OldKey is the old controller's WireGuard key, and OldDials whether
	// it dialled this server: so this server can come back to it if the
	// next controller never answers (a fallback, TakeBackAfter).
	OldKey   string `json:"old_key,omitempty"`
	OldDials bool   `json:"old_dials,omitempty"`
	// Returned is set when coming back to the old controller: the address
	// it had taken (Moved), which backups at its store name, goes back to
	// ControllerAddr. Zero otherwise.
	Returned netip.Addr `json:"returned,omitzero"`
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
	// The way back to the controller it follows now, in case the next one
	// never answers (only a server that follows one: the old controller
	// takes the job back itself).
	if m.Role == config.RoleNode && !h.Returned.IsValid() {
		if fb, ok := fallbackFor(ctx, ag, m, h); ok {
			if err := saveFallback(stateDir, fallback{Handover: fb, Until: time.Now().Add(FallbackFor)}); err != nil {
				return false, err
			}
		}
	}
	if _, err := ag.ApplyWireGuard(ctx, h.WireGuard()); err != nil {
		return false, fmt.Errorf("connecting to the next controller: %w", err)
	}
	if h.HubEndpoint == "" {
		// The next controller connects to this server: its port opens now,
		// before Roostack restarts and its firewall keeps it so (Dialled).
		if o, ok := ag.(interface{ AllowWireGuardJoin(context.Context) error }); ok {
			if err := o.AllowWireGuardJoin(ctx); err != nil {
				return false, fmt.Errorf("opening WireGuard's port for the next controller: %w", err)
			}
		}
	}
	next := Membership{Role: config.RoleNode, Addr: h.Addr, PrefixBits: h.PrefixBits, ControllerID: h.ControllerID,
		ControllerAddr: ControllerAddr, Epoch: h.Epoch, LabName: cmp.Or(h.LabName, m.LabName), UI: cmp.Or(h.UI, m.UI),
		Dialled: h.HubEndpoint == ""}
	if err := next.Save(stateDir); err != nil {
		return false, err
	}
	if err := FollowStore(stateDir, h.Moved, h.Returned); err != nil {
		return false, err
	}
	return true, ClearPending(stateDir)
}

// FollowStore points this server's backups at the old controller's store
// at its new address, moved (zero: it didn't move): a URL naming
// ControllerAddr's store (rest:http://100.96.0.1:…) names it there.
func FollowStore(stateDir string, moved, returned netip.Addr) error {
	if !moved.IsValid() && !returned.IsValid() {
		return nil
	}
	rewrite := func(repo string) string { return MovedStore(repo, moved) }
	if returned.IsValid() {
		rewrite = func(repo string) string { return ReturnedStore(repo, returned) }
	}
	file := filepath.Join(stateDir, "lab.yaml")
	if _, err := os.Stat(file); errors.Is(err, os.ErrNotExist) {
		return nil
	}
	return config.Update(file, func(l *config.Lab) {
		l.Backup.Repository = rewrite(l.Backup.Repository)
		for i := range l.Backup.Copies {
			l.Backup.Copies[i].Repository = rewrite(l.Backup.Copies[i].Repository)
		}
	})
}

// MovedStore is a repository URL with ControllerAddr's store at moved
// instead, unchanged if it names another.
func MovedStore(repo string, moved netip.Addr) string {
	return strings.Replace(repo, "//"+ControllerAddr.String()+":", "//"+moved.String()+":", 1)
}

// ReturnedStore undoes MovedStore: the store at returned goes back to
// ControllerAddr.
func ReturnedStore(repo string, returned netip.Addr) string {
	return strings.Replace(repo, "//"+returned.String()+":", "//"+ControllerAddr.String()+":", 1)
}

// Become makes this server the lab's controller, at the switch of a
// hand-over whose lab state it has installed: a controller's certificate
// in the new epoch from the lab's certificate authority (now here), and
// the controller's membership. The caller restarts Roostack, which then
// runs the hub (Hub.Start).
func Become(ctx context.Context, stateDir, selfID string, ag WireGuardAgent) error {
	h, ok, err := LoadPending(stateDir)
	if err != nil {
		return err
	}
	if !ok || !h.Become {
		return errors.New("this server isn't taking the lab's controller's job over")
	}
	m, _, err := LoadMembership(stateDir)
	if err != nil {
		return err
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
	// Its certificate as a node stays aside until the old controller
	// confirms this one: standing down puts it back (FollowBack), since
	// the old controller accepts only the certificate it recorded.
	if old, err := os.ReadFile(id.certFile()); err == nil {
		if err := fsutil.WritePrivate(nodeCertAside(stateDir), old); err != nil {
			return err
		}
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
	// Its own backups at the old controller's store follow it too, as
	// the other servers' do (Follow): this server has ControllerAddr now.
	if err := FollowStore(stateDir, h.Moved, h.Returned); err != nil {
		return err
	}
	// Unless the old controller confirms it within TakeBackAfter, it will
	// stand down and follow the old one again, which will have taken the
	// job back: never two controllers.
	if fb, ok := fallbackFor(ctx, ag, m, h); ok {
		if err := saveFallback(stateDir, fallback{Handover: fb, StandDownAt: time.Now().Add(TakeBackAfter)}); err != nil {
			return err
		}
	}
	return ClearPending(stateDir)
}

// Promote makes this server the lab's controller from a replica whose
// state it has installed (SPEC.md §10.1, "Promotion"): a controller's
// certificate in epoch from the lab's certificate authority (now here),
// and the controller's membership, keeping its own address. The caller
// restarts Roostack, which then runs the hub, with the controller's
// address beside its own (Hub.SyncPeers).
func Promote(stateDir, selfID, labName string, epoch int) error {
	m, inLab, err := LoadMembership(stateDir)
	if err != nil {
		return err
	}
	if !inLab || m.Role != config.RoleNode {
		return errors.New("only one of the lab's servers can take over from the controller")
	}
	if epoch <= m.Epoch {
		return fmt.Errorf("the lab is in epoch %d already", m.Epoch)
	}
	if _, err := os.Stat(filepath.Join(CADir(stateDir), "ca.key")); err != nil {
		return fmt.Errorf("the lab's certificate authority isn't here: %w", err)
	}
	ca, err := LoadOrCreateCA(CADir(stateDir), labName)
	if err != nil {
		return err
	}
	id := Identity{Dir: IdentityDir(stateDir)}
	csr, err := id.CSR(selfID)
	if err != nil {
		return err
	}
	cert, _, err := ca.IssueController(csr, selfID, epoch, m.Addr)
	if err != nil {
		return err
	}
	if err := id.Save(cert, CertPEM(ca.Cert)); err != nil {
		return err
	}
	next := Membership{Role: config.RoleController, Addr: m.Addr, PrefixBits: m.PrefixBits, Epoch: epoch}
	if err := next.Save(stateDir); err != nil {
		return err
	}
	os.Remove(filepath.Join(IdentityDir(stateDir), "assignment.json"))
	ClearPending(stateDir)
	return ClearFallback(stateDir)
}

// PlanOptions are how a hand-over reaches the next controller.
type PlanOptions struct {
	// Endpoint is where the servers that dial the hub will reach next
	// (host:port): "" means where this controller dials it now, for a
	// server it dials (a cloud server).
	Endpoint string
	// OldDial is where next will dial this controller once it's a node,
	// "" when it will dial next instead.
	OldDial string
	// OldKey is this controller's WireGuard key, so the others can come
	// back to it if next never answers.
	OldKey string
	// Dials are other servers next will dial, by ID, at host:port: a
	// server at home taking over from one on the internet can't be
	// reached, so it connects to each server that isn't at home (as this
	// controller dials those it dials already, which carry on).
	Dials map[string]string
}

// PlanHandover works out what each server needs to follow next, the
// server taking the job over, by ID; this controller's own is under its
// ID. The servers this controller dials will be dialled by next in its
// place, at the same address, as will those in opts.Dials; the others
// dial next at opts.Endpoint.
func (h *Hub) PlanHandover(ctx context.Context, next string, opts PlanOptions) (map[string]Handover, error) {
	endpoint, oldDial, oldKey := opts.Endpoint, opts.OldDial, opts.OldKey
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
	dialsAll := true
	for _, s := range servers {
		if s.ID != next && s.Dial == "" && opts.Dials[s.ID] == "" {
			dialsAll = false
		}
	}
	if endpoint == "" && !(dialsAll && oldDial != "") {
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
		LabName: h.LabName(), UI: h.UI, Moved: moved, OldKey: oldKey}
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
		if s.Dial == "" && opts.Dials[s.ID] == "" {
			x.HubEndpoint = endpoint
		}
		x.OldDials = s.Dial != ""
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

// Taking the job back when the next controller never answers
// (docs/CONTROLLER-HANDOVER-PLAN.md, decision 4): the old controller
// waits TakeBackAfter, then runs the lab again in the next epoch; each
// other server, which the old one can no longer reach, comes back to it
// once the next one has been silent for FollowSilence (its fallback); and
// the next one, unless the old one confirmed it in time, stands down at
// TakeBackAfter and follows the old one too.
const (
	TakeBackAfter = 5 * time.Minute
	// FallbackFor is how long a server keeps its way back: past it, the
	// next controller has run the lab for a while, and its silence is
	// just a server down.
	FallbackFor = 20 * time.Minute
)

// PathConfirm is where the old controller confirms the new one, on the new
// one's lab API: it then keeps the job (ClearFallback).
const PathConfirm = "/v1/handover/confirm"

// fallback is a server's way back to the old controller.
type fallback struct {
	Handover
	// Until is when a following server's way back expires; StandDownAt is
	// when the server that took over stands down if not confirmed.
	Until       time.Time `json:"until,omitzero"`
	StandDownAt time.Time `json:"stand_down_at,omitzero"`
}

func fallbackFile(stateDir string) string {
	return filepath.Join(IdentityDir(stateDir), "fallback.json")
}

func saveFallback(stateDir string, fb fallback) error {
	data, err := json.Marshal(fb)
	if err != nil {
		return err
	}
	return fsutil.WritePrivate(fallbackFile(stateDir), data)
}

// LoadFallback is this server's way back to the old controller, if it has
// one: a following server's, until it expires, or the new controller's,
// with when it stands down (zero for a following server).
func LoadFallback(stateDir string) (h Handover, standDownAt time.Time, ok bool) {
	data, err := os.ReadFile(fallbackFile(stateDir))
	if err != nil {
		return h, time.Time{}, false
	}
	var fb fallback
	if json.Unmarshal(data, &fb) != nil {
		return h, time.Time{}, false
	}
	if fb.StandDownAt.IsZero() && time.Now().After(fb.Until) {
		os.Remove(fallbackFile(stateDir))
		return h, time.Time{}, false
	}
	return fb.Handover, fb.StandDownAt, true
}

// ClearFallback forgets the way back: the new controller was confirmed.
func ClearFallback(stateDir string) error {
	os.Remove(nodeCertAside(stateDir))
	err := os.Remove(fallbackFile(stateDir))
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	return err
}

// nodeCertAside is a server's certificate as a node while it runs the lab
// unconfirmed (Become), so that it can stand down.
func nodeCertAside(stateDir string) string {
	return filepath.Join(IdentityDir(stateDir), "node.crt.before-handover")
}

// FollowBack follows the old controller again by this server's way back
// (ok false without one), as Follow does; the caller restarts Roostack.
func FollowBack(ctx context.Context, stateDir string, ag WireGuardAgent) (ok bool, err error) {
	fb, _, ok := LoadFallback(stateDir)
	if !ok {
		return false, nil
	}
	data, err := json.Marshal(fb)
	if err != nil {
		return false, err
	}
	if err := fsutil.WritePrivate(pendingFile(stateDir), data); err != nil {
		return false, err
	}
	// Its certificate as a node, from before it took the job over (Become).
	if old, err := os.ReadFile(nodeCertAside(stateDir)); err == nil {
		id := Identity{Dir: IdentityDir(stateDir)}
		if err := writeFile(id.certFile(), old); err != nil {
			return false, err
		}
	}
	if ok, err = Follow(ctx, stateDir, ag); err != nil || !ok {
		return ok, err
	}
	return true, ClearFallback(stateDir)
}

// fallbackFor is the way back to the controller m follows, from a
// hand-over h away from it: the next epoch after h's, its key, and where
// this server reaches it (where it last did, or nowhere when it dials
// this server).
func fallbackFor(ctx context.Context, ag WireGuardAgent, m Membership, h Handover) (Handover, bool) {
	if h.OldKey == "" || m.ControllerID == "" {
		return Handover{}, false
	}
	fb := Handover{Epoch: h.Epoch + 1, ControllerID: m.ControllerID, HubKey: h.OldKey, Addr: m.Addr, PrefixBits: m.PrefixBits,
		LabName: m.LabName, UI: m.UI, Returned: h.Moved}
	if !h.OldDials {
		st, ok := ag.(interface {
			WireGuardStatus(ctx context.Context, iface string) (agent.WireGuardStatus, error)
		})
		if !ok {
			return Handover{}, false
		}
		ws, err := st.WireGuardStatus(ctx, agent.WireGuardInterface)
		if err != nil || ws.Endpoints[h.OldKey] == "" {
			return Handover{}, false
		}
		fb.HubEndpoint = ws.Endpoints[h.OldKey]
	}
	return fb, fb.Validate() == nil
}
