package manager

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"time"

	"roostack.cloud/roostack/internal/labnet"
	"roostack.cloud/roostack/internal/node"
	"roostack.cloud/roostack/internal/sleep"
)

// Other labs' backups on the server being replaced (SPEC.md §10.1,
// "Replace this server"; §10.10): copied to the new server as other
// servers' backups are (replacestore.go), each lab told first, through the
// hourly answer to its usage request, that its backups are moving
// (labnet.GuestMove), then given the new server's address and key once its
// backups are there. The new server makes a key of its own for the
// guests' link, so the old one, wherever it ends up, can't stand in for
// this lab's storage. A lab the Owner chose not to copy is removed as on
// Storage for others: it hears at once that storage here has ended.

// ReplaceGuest is another lab storing backups on the server being
// replaced.
type ReplaceGuest struct {
	ID         int64
	Name, User string
	// Used is what it stores (-1 if unknown), Quota its space.
	Used, Quota int64
	LastSeen    time.Time
	// Follows: its Roostack has said lately that it follows a move by
	// itself (labnet.FollowsHeader).
	Follows bool
}

// Folder is its folder in the backup store, for SyncStore.
func (g ReplaceGuest) Folder() string { return GuestFolder(g.User) }

// GuestFolder is a guest lab's folder in a backup store.
func GuestFolder(user string) string { return "guests/" + user }

// followsWithin is how recently a guest's Roostack must have said it
// follows moves to count.
const followsWithin = 48 * time.Hour

// replaceGuests lists the other labs storing on old, if it hosts them;
// labs already removed (whose backups are only kept for a while) and
// invites not used yet are left out.
func (m *Manager) replaceGuests(ctx context.Context, old string) []ReplaceGuest {
	x := m.Guests()
	if x == nil || x.Records == nil || x.GuestServer(ctx) != old {
		return nil
	}
	guests, err := x.StorageGuests(ctx)
	if err != nil {
		return nil
	}
	follows := labnet.Follows(ctx, x.Records)
	var out []ReplaceGuest
	for _, g := range guests {
		if !g.Joined || !g.Removed.IsZero() {
			continue
		}
		out = append(out, ReplaceGuest{ID: g.ID, Name: g.Name, User: g.User(), Used: g.Used, Quota: g.Quota, LastSeen: g.LastSeen,
			Follows: time.Since(follows[g.User()]) < followsWithin})
	}
	return out
}

// GuestMove is the move of other labs' backups under way, if any.
func (m *Manager) GuestMove(ctx context.Context) (labnet.GuestMoveState, bool) {
	x := m.Guests()
	if x == nil || x.Records == nil {
		return labnet.GuestMoveState{}, false
	}
	return labnet.LoadGuestMove(ctx, x.Records)
}

func (m *Manager) saveGuestMove(ctx context.Context, mv labnet.GuestMoveState) error {
	b, err := json.Marshal(mv)
	if err != nil {
		return err
	}
	return m.Guests().Records.SetSetting(ctx, labnet.GuestMoveKey, string(b))
}

// EndGuestMove forgets the move, once the old server has left the lab: it
// stops answering other labs then.
func (m *Manager) EndGuestMove(ctx context.Context) error {
	if x := m.Guests(); x != nil && x.Records != nil {
		return x.Records.SetSetting(ctx, labnet.GuestMoveKey, "")
	}
	return nil
}

// TellGuests starts moving other labs' backups from old to new: the labs
// in leave are removed, so they hear at once that storage here has ended,
// and those in move hear that their backups are moving.
func (m *Manager) TellGuests(ctx context.Context, old, new string, move []string, leave []int64) error {
	x := m.Guests()
	if x == nil || x.Records == nil {
		return ErrNotFound
	}
	for _, id := range leave {
		if err := x.RemoveGuest(ctx, id); err != nil && !errors.Is(err, ErrNotFound) {
			return err
		}
	}
	if mv, ok := m.GuestMove(ctx); ok && mv.From == old && mv.To == new {
		return nil
	}
	return m.saveGuestMove(ctx, labnet.GuestMoveState{From: old, To: new, Guests: move, Started: time.Now()})
}

// guestsStop is how long the switch waits for the old server's guest
// stores to stop before the last pass.
var guestsStop = 20 * time.Second

// SwitchGuests moves other labs' storage over to new: the guests' stores
// stop on old and start on new, which gets a link of its own, the last
// pass copies what changed since (deleting what those labs pruned), and
// the labs are told the new address and key. old keeps answering them
// (the guest API) until it leaves the lab.
func (m *Manager) SwitchGuests(ctx context.Context, old, new, endpoint string, say func(string)) error {
	x := m.Guests()
	mv, ok := m.GuestMove(ctx)
	if x == nil || x.Hub == nil || !ok {
		return errors.New("no move of other labs' backups was started")
	}
	if mv.Done {
		return nil
	}
	if x.GuestServer(ctx) != new {
		if n := m.node(new); n == nil || n.GuestHost() == nil {
			return fmt.Errorf("Roostack can't reach %s", m.nameOf(new))
		}
		if err := x.Records.SetSetting(ctx, guestServerKey, new); err != nil {
			return err
		}
		say(fmt.Sprintf("Other labs' storage on %s is paused", m.nameOf(old)))
		m.Apply() // their stores stop on old and start on new
	}
	if err := x.Hub.SyncPeers(ctx); err != nil {
		return fmt.Errorf("setting up the link to other labs on %s: %w", m.nameOf(new), err)
	}
	key := x.Hub.PublicKey()
	if key == "" {
		return fmt.Errorf("%s's link to other labs has no key", m.nameOf(new))
	}
	// Known from now, so a lab that can't reach old any more (a router's
	// port forward moved) switches by itself.
	mv.Endpoint, mv.HostKey = endpoint, key
	if err := m.saveGuestMove(ctx, mv); err != nil {
		return err
	}
	if !sleep.For(ctx, guestsStop) {
		return ctx.Err()
	}
	for _, user := range mv.Guests {
		if _, err := m.syncStore(ctx, old, new, GuestFolder(user), true); err != nil {
			return fmt.Errorf("copying what's changed since: %w", err)
		}
	}
	mv.Done = true
	if err := m.saveGuestMove(ctx, mv); err != nil {
		return err
	}
	if err := x.Records.SetSetting(ctx, guestsEndpointSetting, endpoint); err != nil {
		m.Log.Warn("saving the address other labs reach this one at", "err", err)
	}
	say(fmt.Sprintf("Other labs' storage is open on %s, and Roostack is telling them where to find it", m.nameOf(new)))
	return nil
}

// guestsEndpointSetting is the address other labs reach this lab's
// storage at, as Storage for others remembers it.
const guestsEndpointSetting = "guests.endpoint"

// GuestSwitch is how far a lab whose backups moved has got.
type GuestSwitch struct {
	Name string
	// Switched: its link to the new server has connected since the move
	// started; Follows: its Roostack follows a move by itself.
	Switched, Follows bool
}

// GuestSwitches says, for each lab whose backups moved, whether it has
// switched to the new server yet.
func (m *Manager) GuestSwitches(ctx context.Context) []GuestSwitch {
	x := m.Guests()
	mv, ok := m.GuestMove(ctx)
	if x == nil || !ok || !mv.Done {
		return nil
	}
	var hs map[string]int64
	if h := node.Capability(m.node(mv.To), node.Node.GuestHost); h != nil {
		if st, err := h.GuestLinkStatus(ctx); err == nil {
			hs = st.Handshakes
		}
	}
	guests, err := x.Records.Guests(ctx, time.Now())
	if err != nil {
		return nil
	}
	follows := labnet.Follows(ctx, x.Records)
	var out []GuestSwitch
	for _, g := range guests {
		if !slices.Contains(mv.Guests, g.User()) || !g.Removed.IsZero() {
			continue
		}
		out = append(out, GuestSwitch{Name: g.Name, Switched: hs[g.PublicKey] >= mv.Started.Unix(),
			Follows: time.Since(follows[g.User()]) < followsWithin})
	}
	return out
}
