package manager

import (
	"context"
	"fmt"
	"slices"

	"roostack.cloud/roostack/internal/destination"
	"roostack.cloud/roostack/internal/node"
	"roostack.cloud/roostack/internal/state"
	"roostack.cloud/roostack/internal/words"
)

// Replacing one of the lab's servers with another (internal/replace,
// SPEC.md §10.1): what the plan's page needs to know about the lab.

// ReplaceService is one of the old server's services.
type ReplaceService struct {
	Name, Title string
	// Size is its data in bytes (-1 if unknown).
	Size int64
	// Way is how it would move (MoveCopy or MoveBackup).
	Way string
	// Problem says why it can't move to the new server ("" if it can):
	// then only removing it is offered.
	Problem string
}

// ReplacePlace is one of the places the old server backs up to, and
// whether the new server can back up there too.
type ReplacePlace struct {
	Ref, Title string
	Main       bool
	// Usable: the new server can use it, in a folder of its own. A drive
	// or folder on the old server, or the old server's own disk, isn't.
	Usable bool
	// DriveID and DriveName name a drive plugged into the old server.
	DriveID, DriveName string
}

// ReplaceFacts is what replacing old with new depends on.
type ReplaceFacts struct {
	Services []ReplaceService
	// Free is the new server's free space for services (-1 if unknown),
	// Needed the services' data that will move.
	Free, Needed int64
	// Places are where the old server backs up, its main backup first.
	Places []ReplacePlace
	// Blockers are jobs the old server does for others that the
	// replacement can't move yet.
	Blockers []string
}

// ReplaceFacts works out what replacing a server with another depends on.
func (m *Manager) ReplaceFacts(ctx context.Context, old, new string) (ReplaceFacts, error) {
	var f ReplaceFacts
	all, err := state.LoadServices(m.Lab)
	if err != nil {
		return f, err
	}
	_, viaBackup := m.backupMovable(ctx, old)
	readers := map[string]bool{}
	if rs, err := m.LibraryReaders(ctx, old); err == nil {
		for _, r := range rs {
			if len(r.Libraries) > 0 {
				readers[r.Name] = true
			}
		}
	}
	for _, s := range m.onNode(all, old) {
		rs := ReplaceService{Name: s.Name(), Title: s.Title(), Size: -1, Way: MoveCopy}
		if mv := node.Capability(m.node(old), node.Node.Mover); mv != nil {
			if size, err := mv.DataSize(ctx, s.Name()); err == nil {
				rs.Size = size
			}
		}
		if viaBackup && rs.Size > largeData {
			rs.Way = MoveBackup
		}
		switch {
		case readers[s.Name()]:
			rs.Problem = fmt.Sprintf("%s reads media libraries on %s, which Roostack can't move to %s yet. Remove it here, or move it yourself "+
				"first once its libraries are on %s.", s.Title(), m.nameOf(old), m.nameOf(new), m.nameOf(new))
		case s.Package != nil:
			if err := m.checkArch(ctx, s.Package, s.Title(), new); err != nil {
				rs.Problem = err.Error()
			}
		}
		if rs.Size > 0 && rs.Problem == "" {
			f.Needed += rs.Size
		}
		f.Services = append(f.Services, rs)
	}
	f.Free = m.freeForServices(ctx, new)

	// Where the old server backs up.
	if t, title, ok := m.BackupTargetOf(ctx, old); ok {
		f.Places = append(f.Places, m.replacePlace(ctx, old, t.Provider, title, true))
	}
	for _, c := range m.BackupCopiesOf(ctx, old) {
		f.Places = append(f.Places, m.replacePlace(ctx, old, c.Ref, c.Title, false))
	}

	// Jobs it does for others.
	if m.BackupStore != nil {
		targets, _ := m.BackupStore.BackupTargets(ctx)
		copies, _ := m.BackupStore.BackupCopies(ctx)
		var others []string
		for _, t := range append(targets, copies...) {
			if t.StoreHost == old && t.ServerID != old && !slices.Contains(others, m.nameOf(t.ServerID)) {
				others = append(others, m.nameOf(t.ServerID))
			}
		}
		if len(others) > 0 {
			f.Blockers = append(f.Blockers, fmt.Sprintf("%s back up to %s's disk, which Roostack can't move yet: choose another place on "+
				"their Backups pages first", words.And(others), m.nameOf(old)))
		}
	}
	if m.Lab.Public.Edge == old {
		f.Blockers = append(f.Blockers, fmt.Sprintf("%s is the lab's edge, which Roostack can't move yet: choose another way in for "+
			"public services in Settings → Network first", m.nameOf(old)))
	}
	if g := m.Guests(); g != nil && g.GuestServer(ctx) == old {
		if guests, err := g.StorageGuests(ctx); err == nil && len(guests) > 0 {
			f.Blockers = append(f.Blockers, fmt.Sprintf("%s keeps other labs' backups, which Roostack can't move yet", m.nameOf(old)))
		}
	}
	return f, nil
}

// backupMovable says whether a server's backups are set up through
// Roostack, so its services can move through a backup.
func (m *Manager) backupMovable(ctx context.Context, id string) (string, bool) {
	t, _, ok := m.BackupTargetOf(ctx, id)
	if !ok || t.Provider == destination.Setup || m.node(id) == nil || m.node(id).Backups() == nil {
		return "", false
	}
	return t.Provider, true
}

// replacePlace describes one of the old server's backup places.
func (m *Manager) replacePlace(ctx context.Context, old, ref, title string, main bool) ReplacePlace {
	p := ReplacePlace{Ref: ref, Title: title, Main: main}
	switch r := destination.Parse(ref); r.Kind {
	case destination.Cloud, destination.Provider:
		p.Usable = true
	case destination.Server:
		p.Usable = r.ID != old
	case destination.Drive:
		p.DriveID, p.DriveName = r.ID, m.driveTitle(ctx, old, ref)
	}
	return p
}
