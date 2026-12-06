package labnet

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"math/big"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"golang.org/x/crypto/bcrypt"

	"roostack.cloud/roostack/authkit"
	"roostack.cloud/roostack/internal/agent"
	"roostack.cloud/roostack/internal/generate"
	"roostack.cloud/roostack/internal/sleep"
	"roostack.cloud/roostack/internal/store"
)

// Storage for other labs (SPEC.md §10.10): a lab offers space for another
// lab's backups over its own WireGuard interface (roostack-guests), which
// reaches only the guests' backup stores. The guest lab links to it with
// an invite, much like a server joins with a code.

// Guest link ports on the host's address on the guests' link.
const (
	// GuestAPIPort serves joining and usage to guests.
	GuestAPIPort = 8472
	// FirstGuestPort is the first guest's store; its admin access is the
	// next port, and each guest takes two.
	FirstGuestPort = 8100
)

// GuestAPI is the guest API's address at a host lab (its address on the
// guests' link); tests point it elsewhere.
var GuestAPI = func(hostAddr netip.Addr) string {
	return "http://" + net.JoinHostPort(hostAddr.String(), strconv.Itoa(GuestAPIPort))
}

// InviteLifetime is how long a storage invite works.
const InviteLifetime = 24 * time.Hour

const invitePrefix = "roostack-storage-"

// GuestStore is the host's record of guests.
type GuestStore interface {
	AddGuest(ctx context.Context, g store.Guest) (int64, error)
	Guests(ctx context.Context, now time.Time) ([]store.Guest, error)
	JoinGuest(ctx context.Context, tokenHash, publicKey string, now time.Time) (store.Guest, error)
	SetGuestUser(ctx context.Context, guestID int64, name, hash string) error
	RemoveGuestUser(ctx context.Context, guestID int64, name string) error
	Setting(ctx context.Context, key string) (string, error)
	SetSetting(ctx context.Context, key, value string) error
}

// GuestHub is the host's side: the guests' WireGuard interface and their
// invites.
type GuestHub struct {
	// LabName is the lab's name as it is now (the setup wizard names it
	// without a restart), as guests see it.
	LabName func() string
	Store   GuestStore
	Agent   WireGuardAgent
	Log     *slog.Logger
	Now     func() time.Time
	// Usage reports how much a guest stores, in bytes (optional).
	Usage func(ctx context.Context, g store.Guest) (int64, error)
	// Changed is called when guests change, so the host's stores follow
	// (optional).
	Changed func()
	// Joined is called when a guest lab first connects with its invite (to
	// audit it: a security email, SPEC.md §6.13). Optional.
	Joined func(ctx context.Context, name string)

	mu        sync.Mutex
	publicKey string
}

// StorageInvite is what another lab needs to store backups here.
type StorageInvite struct {
	// Endpoint is where the host's guests interface listens (host:port).
	Endpoint string `json:"e"`
	// HostKey is the host's WireGuard public key on the guests' link, and
	// HostAddr its address there.
	HostKey  string     `json:"k"`
	HostAddr netip.Addr `json:"h"`
	// Addr is the guest's address on the link.
	Addr netip.Addr `json:"a"`
	// JoinKey is a one-time WireGuard private key, replaced on joining.
	JoinKey string `json:"j"`
	Token   string `json:"t"`
	// HostName names the host lab to the guest.
	HostName string `json:"n"`
	// The guest's store: its user and admin password, and ports. Its
	// servers' own users are added later, over the guest API
	// (SetGuestUser). StorePassword is the password all of a guest lab's
	// servers shared before they had their own: only in invites made
	// before 2026-10-17.
	User          string `json:"u"`
	StorePassword string `json:"sp,omitempty"`
	AdminPassword string `json:"ap"`
	Port          int    `json:"p"`
	Quota         int64  `json:"q"`
}

// String encodes the invite for pasting.
func (c StorageInvite) String() string {
	data, _ := json.Marshal(c)
	return invitePrefix + base64.RawURLEncoding.EncodeToString(data)
}

// ParseStorageInvite decodes and checks a pasted invite.
func ParseStorageInvite(s string) (StorageInvite, error) {
	var c StorageInvite
	raw, ok := strings.CutPrefix(strings.TrimSpace(s), invitePrefix)
	if !ok {
		return c, errors.New("that isn't a Roostack storage invite (it should start with " + invitePrefix + ")")
	}
	data, err := base64.RawURLEncoding.DecodeString(raw)
	if err != nil {
		return c, errors.New("the invite is incomplete; copy all of it")
	}
	if err := json.Unmarshal(data, &c); err != nil {
		return c, errors.New("the invite is damaged")
	}
	if err := c.link("roostack-st1", c.JoinKey).Validate(); err != nil {
		return c, fmt.Errorf("the invite is damaged: %w", err)
	}
	if c.Token == "" || c.User == "" || c.AdminPassword == "" || c.Port < 1024 || c.Port > 65000 {
		return c, errors.New("the invite is damaged")
	}
	return c, nil
}

// link is the guest's WireGuard interface for this invite.
func (c StorageInvite) link(iface, key string) agent.WireGuard {
	return agent.WireGuard{Interface: iface, Address: c.Addr.String() + "/32", JoinKey: key,
		Peers: []agent.Peer{{PublicKey: c.HostKey, AllowedIPs: []string{c.HostAddr.String() + "/32"},
			Endpoint: c.Endpoint, Keepalive: Keepalive}}}
}

// subnet is the host's /24 on the guests' link, picked at random in
// agent.GuestRange the first time, so a lab with links to several hosts
// can tell them apart.
func (h *GuestHub) subnet(ctx context.Context) (netip.Prefix, error) {
	v, err := h.Store.Setting(ctx, "guests.subnet")
	if err != nil {
		return netip.Prefix{}, err
	}
	if v != "" {
		return netip.ParsePrefix(v)
	}
	n, err := rand.Int(rand.Reader, big.NewInt(1<<(24-agent.GuestRange.Bits())))
	if err != nil {
		return netip.Prefix{}, err
	}
	base := agent.GuestRange.Addr().As4()
	third := int(base[2]) + int(n.Int64())
	base[1] += byte(third / 256)
	base[2] = byte(third % 256)
	p := netip.PrefixFrom(netip.AddrFrom4(base), 24)
	return p, h.Store.SetSetting(ctx, "guests.subnet", p.String())
}

// Enabled reports whether this lab offers storage to others yet.
func (h *GuestHub) Enabled(ctx context.Context) bool {
	v, err := h.Store.Setting(ctx, "guests.subnet")
	return err == nil && v != ""
}

// HostAddr is this lab's address on the guests' link.
func (h *GuestHub) HostAddr(ctx context.Context) (netip.Addr, error) {
	p, err := h.subnet(ctx)
	if err != nil {
		return netip.Addr{}, err
	}
	return p.Addr().Next(), nil
}

// SyncPeers configures the guests' interface: one peer per guest.
func (h *GuestHub) SyncPeers(ctx context.Context) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	p, err := h.subnet(ctx)
	if err != nil {
		return err
	}
	guests, err := h.Store.Guests(ctx, h.Now())
	if err != nil {
		return err
	}
	wg := agent.WireGuard{Interface: agent.GuestsInterface, Address: fmt.Sprintf("%s/24", p.Addr().Next()),
		ListenPort: agent.GuestsPort}
	for _, g := range guests {
		wg.Peers = append(wg.Peers, agent.Peer{PublicKey: g.PublicKey, AllowedIPs: []string{g.Addr + "/32"}})
	}
	pub, err := h.Agent.ApplyWireGuard(ctx, wg)
	if err != nil {
		return fmt.Errorf("setting up storage for others: %w", err)
	}
	h.publicKey = pub
	return nil
}

// Start brings up the guests' interface if storage is offered, and keeps
// it in sync (expired invites stop working).
func (h *GuestHub) Start(ctx context.Context) {
	go func() {
		for {
			wait := peerSync
			if h.Enabled(ctx) {
				if err := h.SyncPeers(ctx); err != nil {
					h.Log.Error("syncing storage for others", "err", err)
					wait = 10 * time.Second
				}
			}
			if !sleep.For(ctx, wait) {
				return
			}
		}
	}()
}

// NewInvite makes an invite for another lab to store up to quota bytes
// here. endpoint is this server's address and guests port as the other
// lab sees it.
func (h *GuestHub) NewInvite(ctx context.Context, name string, quota int64, endpoint string) (StorageInvite, error) {
	p, err := h.subnet(ctx)
	if err != nil {
		return StorageInvite{}, err
	}
	guests, err := h.Store.Guests(ctx, h.Now())
	if err != nil {
		return StorageInvite{}, err
	}
	usedAddr, usedPort := map[string]bool{}, map[int]bool{}
	for _, g := range guests {
		usedAddr[g.Addr], usedPort[g.Port] = true, true
	}
	addr := netip.Addr{}
	for a := p.Addr().Next().Next(); p.Contains(a); a = a.Next() {
		if !usedAddr[a.String()] && a.As4()[3] != 255 {
			addr = a
			break
		}
	}
	port := FirstGuestPort
	for usedPort[port] {
		port += 2
	}
	if !addr.IsValid() {
		return StorageInvite{}, errors.New("no room for more guests")
	}
	key, err := agent.NewWireGuardKey()
	if err != nil {
		return StorageInvite{}, err
	}
	pub, _ := agent.WireGuardPublicKey(key)
	token, tokenHash := NewToken()
	adminPW, adminHash, err := NewPassword()
	if err != nil {
		return StorageInvite{}, err
	}
	id, err := h.Store.AddGuest(ctx, store.Guest{Name: name, Quota: quota, Addr: addr.String(), PublicKey: pub,
		TokenHash: tokenHash, Expires: h.Now().Add(InviteLifetime), Port: port, AdminHash: adminHash})
	if err != nil {
		return StorageInvite{}, err
	}
	if err := h.SyncPeers(ctx); err != nil {
		return StorageInvite{}, err
	}
	if h.Changed != nil {
		h.Changed()
	}
	h.mu.Lock()
	hostKey := h.publicKey
	h.mu.Unlock()
	inv := StorageInvite{Endpoint: endpoint, HostKey: hostKey, HostAddr: p.Addr().Next(), Addr: addr, JoinKey: key,
		Token: token, HostName: h.LabName(), User: store.Guest{ID: id}.User(), AdminPassword: adminPW, Port: port, Quota: quota}
	if _, err := ParseStorageInvite(inv.String()); err != nil {
		return StorageInvite{}, err
	}
	return inv, nil
}

// GuestUsage is what a guest stores at the host.
type GuestUsage struct {
	Used  int64 `json:"used"`
	Quota int64 `json:"quota"`
	// Host is the host lab's name now (it may have been renamed).
	Host string `json:"host,omitempty"`
	// DeleteOn is set once the host has stopped storing the guest's
	// backups: what's there is deleted then.
	DeleteOn time.Time `json:"delete_on,omitzero"`
	// Move is set while the host is moving the guest's backups to another
	// of its servers (replacing the one keeping them).
	Move *GuestMove `json:"move,omitempty"`
}

// GuestMove is where a guest's backups are moving: once the new server's
// link is up, its address and key, which the guest switches its link to
// when Done, or when the old server stops answering.
type GuestMove struct {
	Endpoint string `json:"endpoint,omitempty"`
	HostKey  string `json:"host_key,omitempty"`
	Done     bool   `json:"done,omitempty"`
}

// GuestMoveKey is the host's setting for a move of its guests' backups
// (GuestMoveState, JSON).
const GuestMoveKey = "guests.move"

// GuestMoveState is a move of the guests' backups from one of the host's
// servers to another, as the host keeps it.
type GuestMoveState struct {
	From, To string
	// Guests are the users of the guests whose backups move (the others
	// were removed).
	Guests []string
	GuestMove
	Started time.Time
}

// LoadGuestMove reads the move under way, if any.
func LoadGuestMove(ctx context.Context, st interface {
	Setting(ctx context.Context, key string) (string, error)
}) (GuestMoveState, bool) {
	v, err := st.Setting(ctx, GuestMoveKey)
	if err != nil || v == "" {
		return GuestMoveState{}, false
	}
	var m GuestMoveState
	if json.Unmarshal([]byte(v), &m) != nil {
		return GuestMoveState{}, false
	}
	return m, true
}

// FollowsHeader is what a guest lab sends with its usage request when its
// Roostack follows a move (GuestUsage.Move); FollowsKey keeps when each
// guest last said so, by user (JSON, Unix times).
const (
	FollowsHeader = "Roostack-Follows-Moves"
	FollowsKey    = "guests.follows"
)

// GuestGrace is how long a removed guest lab's backups stay, so it hears
// about it (its link stays up to say so) and can move them elsewhere.
const GuestGrace = 30 * 24 * time.Hour

// Handler is the API guests reach over the guests' link.
func (h *GuestHub) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("POST /v1/guest/join", func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Token     string `json:"token"`
			PublicKey string `json:"public_key"`
		}
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4<<10)).Decode(&req); err != nil {
			WriteError(w, http.StatusBadRequest, err)
			return
		}
		if raw, err := base64.StdEncoding.DecodeString(req.PublicKey); err != nil || len(raw) != 32 {
			WriteError(w, http.StatusBadRequest, errors.New("invalid WireGuard key"))
			return
		}
		g, err := h.Store.JoinGuest(r.Context(), authkit.HashToken(req.Token), req.PublicKey, h.Now())
		if err != nil {
			WriteError(w, http.StatusForbidden, err)
			return
		}
		// The reply goes over the one-time key; switch keys after it.
		go func() {
			time.Sleep(2 * time.Second)
			if err := h.SyncPeers(context.Background()); err != nil {
				h.Log.Error("adding a guest", "guest", g.Name, "err", err)
			}
		}()
		h.Log.Info("guest joined", "guest", g.Name)
		if h.Joined != nil {
			h.Joined(r.Context(), g.Name)
		}
		WriteJSON(w, http.StatusOK, map[string]string{"host": h.LabName()})
	})
	mux.HandleFunc("GET /v1/guest/usage", func(w http.ResponseWriter, r *http.Request) {
		g, ok := h.guest(r)
		if !ok {
			WriteError(w, http.StatusForbidden, errors.New("not a guest here"))
			return
		}
		u := GuestUsage{Used: -1, Quota: g.Quota, Host: h.LabName()}
		if !g.Removed.IsZero() {
			u.DeleteOn = g.Removed.Add(GuestGrace)
		}
		if mv, ok := LoadGuestMove(r.Context(), h.Store); ok && g.Removed.IsZero() && slices.Contains(mv.Guests, g.User()) {
			move := mv.GuestMove
			u.Move = &move
		}
		if r.Header.Get(FollowsHeader) != "" {
			h.follows(r.Context(), g.User())
		}
		if h.Usage != nil {
			if used, err := h.Usage(r.Context(), g); err == nil {
				u.Used = used
			}
		}
		WriteJSON(w, http.StatusOK, u)
	})
	// A guest lab's servers each have their own store user (SPEC.md
	// §10.10, review M21), so one taken over can't add to another's
	// backups or read them: the guest's controller sets each one's
	// password hash, and removes the user when the server leaves.
	mux.HandleFunc("PUT /v1/guest/users/{name}", func(w http.ResponseWriter, r *http.Request) {
		g, ok := h.guest(r)
		if !ok || !g.Removed.IsZero() {
			WriteError(w, http.StatusForbidden, errors.New("not a guest here"))
			return
		}
		var req struct {
			Hash string `json:"hash"`
		}
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4<<10)).Decode(&req); err != nil {
			WriteError(w, http.StatusBadRequest, err)
			return
		}
		name := r.PathValue("name")
		if _, ok := generate.StoreLine(name, req.Hash); !ok || name == g.User() {
			WriteError(w, http.StatusBadRequest, errors.New("invalid user name or password hash"))
			return
		}
		if _, exists := g.Users[name]; !exists && len(g.Users) >= MaxGuestUsers {
			WriteError(w, http.StatusConflict, fmt.Errorf("a lab can have at most %d servers storing here", MaxGuestUsers))
			return
		}
		if err := h.Store.SetGuestUser(r.Context(), g.ID, name, req.Hash); err != nil {
			WriteError(w, http.StatusInternalServerError, err)
			return
		}
		h.Log.Info("guest server's store user set", "guest", g.Name, "user", name)
		if h.Changed != nil {
			h.Changed()
		}
		WriteJSON(w, http.StatusOK, map[string]string{})
	})
	mux.HandleFunc("DELETE /v1/guest/users/{name}", func(w http.ResponseWriter, r *http.Request) {
		g, ok := h.guest(r)
		if !ok {
			WriteError(w, http.StatusForbidden, errors.New("not a guest here"))
			return
		}
		if err := h.Store.RemoveGuestUser(r.Context(), g.ID, r.PathValue("name")); err != nil {
			WriteError(w, http.StatusInternalServerError, err)
			return
		}
		h.Log.Info("guest server's store user removed", "guest", g.Name, "user", r.PathValue("name"))
		if h.Changed != nil {
			h.Changed()
		}
		WriteJSON(w, http.StatusOK, map[string]string{})
	})
	return mux
}

// follows records that a guest's Roostack follows a move, at most hourly.
func (h *GuestHub) follows(ctx context.Context, user string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	seen := map[string]int64{}
	if v, err := h.Store.Setting(ctx, FollowsKey); err == nil && v != "" {
		json.Unmarshal([]byte(v), &seen)
	}
	now := h.Now()
	if now.Unix()-seen[user] < 3600 {
		return
	}
	seen[user] = now.Unix()
	b, _ := json.Marshal(seen)
	if err := h.Store.SetSetting(ctx, FollowsKey, string(b)); err != nil {
		h.Log.Warn("recording that a guest follows moves", "user", user, "err", err)
	}
}

// Follows reports when each guest last said its Roostack follows a move,
// by user.
func Follows(ctx context.Context, st interface {
	Setting(ctx context.Context, key string) (string, error)
}) map[string]time.Time {
	out := map[string]time.Time{}
	seen := map[string]int64{}
	if v, err := st.Setting(ctx, FollowsKey); err == nil && v != "" {
		json.Unmarshal([]byte(v), &seen)
	}
	for u, t := range seen {
		out[u] = time.Unix(t, 0)
	}
	return out
}

// PublicKey is the host's key on the guests' link, as last configured
// (SyncPeers).
func (h *GuestHub) PublicKey() string {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.publicKey
}

// MaxGuestUsers is how many servers of one guest lab can have a store
// user.
const MaxGuestUsers = 64

// guest authenticates a guest by its admin password.
func (h *GuestHub) guest(r *http.Request) (store.Guest, bool) {
	user, pw, ok := r.BasicAuth()
	if !ok {
		return store.Guest{}, false
	}
	guests, err := h.Store.Guests(r.Context(), h.Now())
	if err != nil {
		return store.Guest{}, false
	}
	for _, g := range guests {
		if g.User() == user && g.Joined && bcrypt.CompareHashAndPassword([]byte(g.AdminHash), []byte(pw)) == nil {
			return g, true
		}
	}
	return store.Guest{}, false
}

// ServeGuests runs the guest API on this lab's address on the guests'
// link until ctx ends (it waits for the interface to come up).
func (h *GuestHub) ServeGuests(ctx context.Context) {
	var ln net.Listener
	for {
		if h.Enabled(ctx) {
			if addr, err := h.HostAddr(ctx); err == nil {
				if ln, err = net.Listen("tcp", net.JoinHostPort(addr.String(), strconv.Itoa(GuestAPIPort))); err == nil {
					break
				}
			}
		}
		if !sleep.For(ctx, 10*time.Second) {
			return
		}
	}
	srv := &http.Server{Handler: h.Handler(), ReadHeaderTimeout: 10 * time.Second}
	go func() {
		<-ctx.Done()
		srv.Close()
	}()
	h.Log.Info("guest API listening", "addr", ln.Addr())
	if err := srv.Serve(ln); !errors.Is(err, http.ErrServerClosed) {
		h.Log.Error("guest API", "err", err)
	}
}

// Joining waits up to handshakeTimeout for the WireGuard link to come up,
// and joinTimeout in all for the host to answer.
var (
	handshakeTimeout = 20 * time.Second
	joinTimeout      = 45 * time.Second
)

// linkUp reports whether iface has had a WireGuard handshake with peer,
// if the agent can say (true if it can't, so joining waits as before).
func linkUp(ctx context.Context, ag WireGuardAgent, iface, peer string) bool {
	sa, ok := ag.(interface {
		WireGuardStatus(ctx context.Context, iface string) (agent.WireGuardStatus, error)
	})
	if !ok {
		return true
	}
	st, err := sa.WireGuardStatus(ctx, iface)
	return err != nil || st.Handshakes[peer] > 0
}

// JoinStorage links this lab to another lab's storage with an invite,
// over WireGuard interface iface (roostack-st1…9): up with the invite's
// one-time key, register this lab's own key, then switch to it.
func JoinStorage(ctx context.Context, inv StorageInvite, iface string, ag WireGuardAgent) error {
	ownKey, err := agent.NewWireGuardKey()
	if err != nil {
		return err
	}
	ownPub, _ := agent.WireGuardPublicKey(ownKey)
	if _, err := ag.ApplyWireGuard(ctx, inv.link(iface, inv.JoinKey)); err != nil {
		return err
	}
	body, _ := json.Marshal(map[string]string{"token": inv.Token, "public_key": ownPub})
	url := GuestAPI(inv.HostAddr) + "/v1/guest/join"
	client := &http.Client{Timeout: 10 * time.Second}
	start := time.Now()
	handshake := false
	for {
		err = post(ctx, client, url, body, nil)
		var refused *RemoteError
		if err == nil || errors.As(err, &refused) || time.Since(start) > joinTimeout {
			break
		}
		// No WireGuard handshake at all after a while: the other lab's
		// UDP port can't be reached, and waiting longer won't help.
		if !handshake {
			handshake = linkUp(ctx, ag, iface, inv.HostKey)
			if !handshake && time.Since(start) > handshakeTimeout {
				break
			}
		}
		time.Sleep(2 * time.Second)
	}
	var refused *RemoteError
	if err != nil && !errors.As(err, &refused) {
		_, port, _ := net.SplitHostPort(inv.Endpoint)
		if !handshake && !linkUp(ctx, ag, iface, inv.HostKey) {
			return fmt.Errorf("%s didn't answer at %s. Its UDP port %s has to let other labs in: on a cloud server, in the provider's "+
				"firewall (such as Linode's Cloud Firewall); at home, by forwarding the port on the router. Their Storage for others "+
				"page explains how. (Details: no WireGuard handshake in %d seconds.)",
				inv.HostName, inv.Endpoint, port, int(time.Since(start).Seconds()))
		}
		return fmt.Errorf("the link to %s at %s works, but Roostack there didn't answer: it may be restarting, so try again in a minute. "+
			"(Details: %v)", inv.HostName, inv.Endpoint, err)
	}
	if err != nil {
		return fmt.Errorf("%s refused the invite: %w", inv.HostName, err)
	}
	_, err = ag.ApplyWireGuard(ctx, inv.link(iface, ownKey))
	return err
}

// Usage asks the host how much this lab stores there.
func Usage(ctx context.Context, hostAddr netip.Addr, user, adminPassword string) (GuestUsage, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet,
		GuestAPI(hostAddr)+"/v1/guest/usage", nil)
	if err != nil {
		return GuestUsage{}, err
	}
	req.SetBasicAuth(user, adminPassword)
	req.Header.Set(FollowsHeader, "1")
	resp, err := (&http.Client{Timeout: 5 * time.Second}).Do(req)
	if err != nil {
		return GuestUsage{}, err
	}
	defer resp.Body.Close()
	var u GuestUsage
	return u, DecodeResponse(resp, &u)
}

// SetGuestUser gives one of this lab's servers its own user at the
// host's store, with a password's bcrypt hash (NewPassword).
func SetGuestUser(ctx context.Context, hostAddr netip.Addr, user, adminPassword, name, hash string) error {
	body, _ := json.Marshal(map[string]string{"hash": hash})
	return guestCall(ctx, http.MethodPut, hostAddr, user, adminPassword, "/v1/guest/users/"+url.PathEscape(name), body)
}

// RemoveGuestUser removes one of this lab's servers' users at the host.
func RemoveGuestUser(ctx context.Context, hostAddr netip.Addr, user, adminPassword, name string) error {
	return guestCall(ctx, http.MethodDelete, hostAddr, user, adminPassword, "/v1/guest/users/"+url.PathEscape(name), nil)
}

// guestCall calls the host's guest API as this lab (its admin password).
func guestCall(ctx context.Context, method string, hostAddr netip.Addr, user, adminPassword, path string, body []byte) error {
	req, err := http.NewRequestWithContext(ctx, method,
		GuestAPI(hostAddr)+path, bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.SetBasicAuth(user, adminPassword)
	req.Header.Set("Content-Type", "application/json")
	resp, err := (&http.Client{Timeout: 10 * time.Second}).Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	return DecodeResponse(resp, nil)
}

// HashPassword is a password's bcrypt hash, for a store user.
func HashPassword(pw string) (string, error) {
	hash, err := bcrypt.GenerateFromPassword([]byte(pw), bcrypt.DefaultCost)
	return string(hash), err
}

// NewPassword returns a random password and its bcrypt hash.
func NewPassword() (string, string, error) {
	b := make([]byte, 24)
	rand.Read(b) // never fails (Go 1.24)
	pw := hex.EncodeToString(b)
	hash, err := bcrypt.GenerateFromPassword([]byte(pw), bcrypt.DefaultCost)
	return pw, string(hash), err
}
