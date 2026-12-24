package handover

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/netip"
	"os"
	"path/filepath"
	"strings"
	"time"

	"roostack.cloud/roostack/authkit"
	"roostack.cloud/roostack/internal/auth"
	"roostack.cloud/roostack/internal/labnet"
	"roostack.cloud/roostack/internal/store"
)

// Promotion (SPEC.md §10.1; docs/CONTROLLER-HANDOVER-PLAN.md, "Promotion,
// afterwards"; the maintainer's choices of 2026-12-06): the controller is
// gone for good, and the Owner runs the lab from another server, from its
// replica. The recovery key opens the replica (StageReplica), on the
// server's own page an Owner's username, password, and code are checked
// against the people in it (CheckOwner), the lab's state is changed as a hand-over's bundle would
// have been, with the dead controller as one of the lab's servers
// (PreparePromotion), and Install puts it in place. The caller then makes
// this server the controller in the next epoch (labnet.Promote) and
// restarts Roostack.

// StageReplica opens a sealed replica with the recovery key and unpacks
// it into dir (a new folder), giving the controller's record that it
// carries.
func StageReplica(sealed []byte, recoveryKey, dir string) (store.Server, error) {
	bundle, err := OpenReplica(sealed, recoveryKey)
	if err != nil {
		return store.Server{}, err
	}
	if err := Stage(bytes.NewReader(bundle), dir); err != nil {
		return store.Server{}, err
	}
	var old store.Server
	data, err := os.ReadFile(filepath.Join(dir, controllerEntry))
	if err != nil {
		return store.Server{}, fmt.Errorf("the copy of the lab doesn't say which server ran it: %w", err)
	}
	if err := json.Unmarshal(data, &old); err != nil || old.ID == "" {
		return store.Server{}, errors.New("the copy of the lab doesn't say which server ran it")
	}
	return old, nil
}

// ErrNotOwner: the username, password, or code isn't an Owner's in the
// replica.
var ErrNotOwner = errors.New("that isn't an Owner's username, password, and code in this lab")

// CheckOwner checks a username, password, and two-factor code against the
// people in a staged replica: they must be an Owner's, as signing in to
// the lab's pages would check them.
func CheckOwner(ctx context.Context, dir, username, password, code string, now time.Time) error {
	st, err := store.Open(filepath.Join(dir, dbEntry))
	if err != nil {
		return err
	}
	defer st.Close()
	u, err := st.UserByUsername(ctx, strings.TrimSpace(username))
	if err != nil || u == nil || u.Role != auth.RoleOwner {
		authkit.VerifyNoAccount(password) // the same time either way
		return ErrNotOwner
	}
	if ok, err := authkit.VerifyPassword(u.PasswordHash, password); err != nil || !ok {
		return ErrNotOwner
	}
	if u.TOTPSecret == "" {
		return nil // an Owner without two-factor: the lab let them
	}
	if _, ok := authkit.VerifyTOTP(u.TOTPSecret, strings.TrimSpace(code), now, 0); !ok {
		return ErrNotOwner
	}
	return nil
}

// PreparePromotion changes a staged replica for self taking over from
// old: self is no longer one of the lab's servers (it runs the lab), and
// old is, at an address of its own if it had the controller's (the lab's
// first controller), which backups at its store follow, as in a hand-over
// (labnet.MovedStore); the Servers page will say what happened (note).
// moved is that new address, for this server's own backups to follow
// (labnet.FollowStore), or zero.
func PreparePromotion(ctx context.Context, dir, self string, old store.Server, note Note) (moved netip.Addr, err error) {
	cp, err := store.Open(filepath.Join(dir, dbEntry))
	if err != nil {
		return netip.Addr{}, err
	}
	defer cp.Close()
	if a, err := netip.ParseAddr(old.Addr); err != nil || a == labnet.ControllerAddr {
		free, err := freeAddr(ctx, cp, self)
		if err != nil {
			return netip.Addr{}, err
		}
		old.Addr = free.String()
		if a == labnet.ControllerAddr {
			if err := cp.RewriteRepositories(ctx, func(repo string) string { return labnet.MovedStore(repo, free) }); err != nil {
				return netip.Addr{}, err
			}
			moved = free
		}
	}
	if err := cp.HandOverServers(ctx, self, old); err != nil {
		return netip.Addr{}, err
	}
	return moved, SaveNote(ctx, cp, note)
}

// freeAddr is an address on Roostack's network no server has, other than
// the controller's.
func freeAddr(ctx context.Context, st *store.Store, self string) (netip.Addr, error) {
	servers, err := st.Servers(ctx)
	if err != nil {
		return netip.Addr{}, err
	}
	used := map[netip.Addr]bool{labnet.ControllerAddr: true}
	for _, s := range servers {
		if a, err := netip.ParseAddr(s.Addr); err == nil {
			used[a] = true
		}
	}
	// Not the network's last address, its broadcast.
	for a := labnet.ControllerAddr.Next(); labnet.DefaultPrefix.Contains(a.Next()); a = a.Next() {
		if !used[a] {
			return a, nil
		}
	}
	return netip.Addr{}, errors.New("no free address on Roostack's network")
}
