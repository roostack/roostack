package manager

import (
	"context"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"
	"time"

	"roostack.cloud/roostack/internal/backup"
	"roostack.cloud/roostack/internal/destination"
	"roostack.cloud/roostack/internal/generate"
	"roostack.cloud/roostack/internal/labnet"
	"roostack.cloud/roostack/internal/node"
	"roostack.cloud/roostack/internal/sleep"
	"roostack.cloud/roostack/internal/store"
)

// Backups other servers keep in the old server's backup store, when
// replacing it (SPEC.md §10.1, "Replace this server"; §10.10): copied to
// the new server's store while they carry on backing up as usual, then,
// one server at a time, once it isn't backing up, copied again for what's
// arrived since, checked, and switched over. The old server's own backups
// there can be copied too, for the new server to carry on in at the
// take-over. A copy is file by file (node.StoreFiles), each file checked
// against its name as it arrives, so a second pass adds only what's new:
// restic never changes a file, and the controller's weekly removal of old
// backups waits while a replacement runs.

// ReplaceStored is one server's backups in the old server's backup store.
type ReplaceStored struct {
	ServerID, Name string
	// Folder is its folder in the store (its rest-server user).
	Folder string
	// Main: they're its main backup, not a copy. Own: the old server's.
	Main, Own bool
	// Size is their files in bytes (-1 if unknown); Last when it last
	// backed up there (zero if unknown).
	Size int64
	Last time.Time
	// Problem says why they can't be copied ("" if they can): then only
	// leaving them is offered.
	Problem string
}

// storeSizeWait is how long the plan's page waits for a list of files.
const storeSizeWait = 10 * time.Second

// replaceStored lists the backups in old's store: other servers' first,
// by name, then old's own. The new server's own there are left out: it
// will carry on in old's folder instead, and its own so far are forgotten
// (BeginTakeOver).
func (m *Manager) replaceStored(ctx context.Context, old, new string) []ReplaceStored {
	if m.BackupStore == nil {
		return nil
	}
	targets, _ := m.BackupStore.BackupTargets(ctx)
	copies, _ := m.BackupStore.BackupCopies(ctx)
	newRef := destination.New(destination.Server, new)
	var out []ReplaceStored
	for i, t := range append(targets, copies...) {
		if t.StoreHost != old || t.ServerID == new {
			continue
		}
		s := ReplaceStored{ServerID: t.ServerID, Name: m.nameOf(t.ServerID), Folder: m.BackupFolder(ctx, t.ServerID),
			Main: i < len(targets), Own: t.ServerID == old, Size: -1}
		if src := node.Capability(m.node(old), node.Node.Mover); src != nil {
			sctx, cancel := context.WithTimeout(ctx, storeSizeWait)
			if files, err := src.StoreFiles(sctx, s.Folder); err == nil {
				s.Size = 0
				for _, f := range files {
					s.Size += f.Size
				}
			}
			cancel()
		}
		if b := node.Capability(m.node(t.ServerID), node.Node.Backups); b != nil && !s.Own {
			sctx, cancel := context.WithTimeout(ctx, 5*time.Second)
			if st, err := b.Status(sctx); err == nil {
				if last, _, _ := st.For(t.Repository); last != nil {
					s.Last = last.Finished
				}
			}
			cancel()
		}
		if at, _ := m.recordAt(ctx, t.ServerID, newRef); at.ServerID != "" {
			s.Problem = fmt.Sprintf("%s backs up to %s already, so these can't be copied there too", s.Name, m.nameOf(new))
		}
		out = append(out, s)
	}
	slices.SortStableFunc(out, func(a, b ReplaceStored) int {
		switch {
		case a.Own != b.Own:
			if a.Own {
				return 1
			}
			return -1
		}
		return strings.Compare(a.Name, b.Name)
	})
	return out
}

// SyncStore copies what new hasn't got of a server's folder in old's
// backup store, and says how much that was.
func (m *Manager) SyncStore(ctx context.Context, old, new, folder string) (int64, error) {
	return m.syncStore(ctx, old, new, folder, false)
}

// syncStore is SyncStore; prune also deletes from new what old no longer
// has (another lab's folder, which its own Roostack prunes).
func (m *Manager) syncStore(ctx context.Context, old, new, folder string, prune bool) (int64, error) {
	src := node.Capability(m.node(old), node.Node.Mover)
	dst := node.Capability(m.node(new), node.Node.Mover)
	if src == nil || dst == nil {
		return 0, fmt.Errorf("Roostack can't reach %s and %s to copy backups", m.nameOf(old), m.nameOf(new))
	}
	have, err := src.StoreFiles(ctx, folder)
	if err != nil {
		return 0, err
	}
	got, err := dst.StoreFiles(ctx, folder)
	if err != nil {
		return 0, err
	}
	there := map[string]int64{}
	for _, f := range got {
		there[f.Path] = f.Size
	}
	if prune {
		here := map[string]bool{}
		for _, f := range have {
			here[f.Path] = true
		}
		var gone []string
		for _, f := range got {
			if !here[f.Path] {
				gone = append(gone, f.Path)
			}
		}
		if len(gone) > 0 {
			if err := dst.DeleteStoreFiles(ctx, folder, gone); err != nil {
				return 0, err
			}
		}
	}
	var paths []string
	var size int64
	for _, f := range have {
		if s, ok := there[f.Path]; ok && s == f.Size {
			continue
		}
		paths = append(paths, f.Path)
		size += f.Size
	}
	if len(paths) == 0 {
		return 0, nil
	}
	return size, pipe(ctx, func(w io.Writer) error { return src.ExportStore(ctx, folder, paths, w) },
		func(r io.Reader) error { return dst.ImportStore(ctx, folder, r) })
}

// idleWait is how often SwitchStored asks whether a server is still
// backing up, and idleLimit how long it waits at most.
var (
	idleWait  = 15 * time.Second
	idleLimit = 12 * time.Hour
)

// SwitchStored moves a server's backups in old's store over to new's:
// once it isn't backing up, it copies what's arrived since, gives the
// server access to new's store, checks the copy there, and tells the
// server, which restarts Roostack; then it copies anything that arrived
// in the meantime. Done again (after a failure, or when the server is
// the controller and restarted), it carries on from where it stopped.
func (m *Manager) SwitchStored(ctx context.Context, old, new, serverID string, say func(string)) error {
	oldRef, newRef := destination.New(destination.Server, old), destination.New(destination.Server, new)
	type record struct {
		store.BackupTarget
		main bool
	}
	var recs []record
	for _, ref := range []string{oldRef, newRef} {
		if t, main := m.recordAt(ctx, serverID, ref); t.ServerID != "" {
			recs = append(recs, record{t, main})
		}
	}
	if len(recs) == 0 {
		say(fmt.Sprintf("%s doesn't back up to %s any more", m.nameOf(serverID), m.nameOf(old)))
		return nil
	}
	n := m.node(serverID)
	if n == nil || n.Backups() == nil || n.Settings() == nil {
		return fmt.Errorf("Roostack can't reach %s", m.nameOf(serverID))
	}
	oldAddr, newAddr := m.addressOf(old), m.addressOf(new)
	if oldAddr == "" || newAddr == "" {
		return fmt.Errorf("no address for %s or %s on Roostack's network", m.nameOf(old), m.nameOf(new))
	}
	folder := m.BackupFolder(ctx, serverID)
	if err := m.waitIdle(ctx, n, serverID, say); err != nil {
		return err
	}
	if _, err := m.SyncStore(ctx, old, new, folder); err != nil {
		return fmt.Errorf("copying what's arrived since: %w", err)
	}
	st, err := n.Backups().Status(ctx)
	if err != nil {
		return fmt.Errorf("Roostack can't reach %s: %w", m.nameOf(serverID), err)
	}
	for _, rec := range recs {
		was, now := storeRepo(rec.Repository, oldAddr), storeRepo(rec.Repository, newAddr)
		if rec.Provider == newRef && (st.Repository == now || slices.ContainsFunc(st.Copies, func(c backup.CopyStatus) bool {
			return c.Repository == now
		})) {
			continue // told already
		}
		password, hash, err := labnet.NewPassword()
		if err != nil {
			return err
		}
		next := rec.BackupTarget
		next.Provider, next.Repository, next.StoreHost, next.StoreHash = newRef, now, new, hash
		if err := m.saveStored(ctx, rec.BackupTarget, next, rec.main); err != nil {
			return err
		}
		if _, err := m.storeAdmin(ctx, new); err != nil {
			return err
		}
		m.Apply() // the stores' users
		if err := m.checkStored(ctx, next); err != nil {
			if rec.Provider == oldRef {
				m.saveStored(ctx, next, rec.BackupTarget, rec.main)
				m.Apply()
			}
			return fmt.Errorf("checking %s's backups on %s: %w", m.nameOf(serverID), m.nameOf(new), err)
		}
		say(fmt.Sprintf("%s's backups on %s are whole", capital(m.nameOf(serverID)), m.nameOf(new)))
		env := []string{"RESTIC_REST_USERNAME=" + folder, "RESTIC_REST_PASSWORD=" + password}
		if rec.main {
			err = n.Settings().SetBackupDestination(ctx, node.BackupDestination{Repository: now, Env: env, PrunedByController: true, MovedFrom: was})
		} else {
			c := node.BackupCopy{Name: newRef, Repository: now, Env: env, RenamedFrom: oldRef}
			err = n.Settings().SetBackupCopies(ctx, m.copiesFor(ctx, serverID, &c))
		}
		if err != nil {
			return fmt.Errorf("Roostack couldn't tell %s: %w", m.nameOf(serverID), err)
		}
	}
	if _, err := m.SyncStore(ctx, old, new, folder); err != nil {
		return fmt.Errorf("copying what arrived while switching: %w", err)
	}
	return nil
}

// storeRepo is a repository in a backup store at another server's address.
func storeRepo(repository, addr string) string {
	rest, _ := strings.CutPrefix(repository, "rest:http://")
	path := ""
	if i := strings.Index(rest, "/"); i >= 0 {
		path = rest[i:]
	}
	return fmt.Sprintf("rest:http://%s:%d%s", addr, generate.StoragePort, path)
}

// saveStored replaces a server's record at one store with its record at
// another.
func (m *Manager) saveStored(ctx context.Context, from, to store.BackupTarget, main bool) error {
	if main {
		return m.BackupStore.SetBackupTarget(ctx, to)
	}
	if from.Provider != to.Provider {
		if err := m.BackupStore.RemoveBackupCopy(ctx, from.ServerID, from.Provider); err != nil {
			return err
		}
	}
	return m.BackupStore.SetBackupCopy(ctx, to)
}

// checkStored waits for the store holding a repository to answer, then
// checks the repository with `restic check`, as the controller.
func (m *Manager) checkStored(ctx context.Context, t store.BackupTarget) error {
	repo, err := m.adminRepo(ctx, t)
	if err != nil {
		return err
	}
	for deadline := time.Now().Add(storeReady); ; {
		kctx, cancel := context.WithTimeout(ctx, 2*time.Minute)
		_, err := repo.Keys(kctx)
		cancel()
		if err == nil {
			break
		}
		if errors.Is(err, backup.ErrNoRepository) || time.Now().After(deadline) {
			return err
		}
		if !sleep.For(ctx, 5*time.Second) {
			return ctx.Err()
		}
	}
	return repo.Check(ctx, "")
}

// waitIdle waits until a server isn't backing up, nor about to.
func (m *Manager) waitIdle(ctx context.Context, n node.Node, id string, say func(string)) error {
	said := false
	for deadline := time.Now().Add(idleLimit); ; {
		st, err := n.Backups().Status(ctx)
		if err != nil {
			return fmt.Errorf("Roostack can't reach %s: %w", m.nameOf(id), err)
		}
		if !st.Running && !st.Queued {
			return nil
		}
		if time.Now().After(deadline) {
			return fmt.Errorf("%s was still backing up after %d hours", m.nameOf(id), int(idleLimit.Hours()))
		}
		if !said {
			say(fmt.Sprintf("Waiting for %s to finish backing up", m.nameOf(id)))
			said = true
		}
		if !sleep.For(ctx, idleWait) {
			return ctx.Err()
		}
	}
}
