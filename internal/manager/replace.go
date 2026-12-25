package manager

import (
	"cmp"
	"context"
	"fmt"

	"roostack.cloud/roostack/internal/activity"
	"roostack.cloud/roostack/internal/destination"
	"roostack.cloud/roostack/internal/node"
	"roostack.cloud/roostack/internal/state"
	"roostack.cloud/roostack/internal/store"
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
	// Libraries are the media libraries it reads (their names).
	Libraries []string
}

// ReplacePlace is one of the places the old server backs up to, and
// whether the new server can back up there too.
type ReplacePlace struct {
	Ref, Title string
	Main       bool
	// Usable: the new server can carry on there, in the old server's
	// folder. A drive or folder on the old server, the old server's own
	// disk, or the new server's, isn't.
	Usable bool
	// DriveID and DriveName name a drive plugged into the old server.
	DriveID, DriveName string
}

// ReplaceFacts is what replacing old with new depends on.
type ReplaceFacts struct {
	Services []ReplaceService
	// Free is the new server's free space for services (-1 if unknown),
	// Needed the services' data that will move, and LibraryBytes the
	// libraries Roostack could copy (replacelibs.go).
	Free, Needed, LibraryBytes int64
	// Libraries are the old server's media libraries.
	Libraries []ReplaceLibrary
	// Places are where the old server backs up, its main backup first.
	Places []ReplacePlace
	// Stored are the backups kept in the old server's backup store, and
	// StoredBytes other servers' that Roostack would copy.
	Stored      []ReplaceStored
	StoredBytes int64
	// Guests are the other labs storing on the old server, and GuestBytes
	// what they store.
	Guests     []ReplaceGuest
	GuestBytes int64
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
	f.Libraries = m.replaceLibraries(ctx, all, old, new)
	waiting := map[string]string{} // a library the service can't move without
	for _, l := range f.Libraries {
		if !l.OnNew && l.Kind != LibraryFolder {
			for _, r := range l.Readers {
				waiting[r] = cmp.Or(waiting[r], l.Title)
			}
		}
		if !l.OnNew && l.Kind == LibraryFolder && len(l.Readers) > 0 && l.Size > 0 {
			f.LibraryBytes += l.Size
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
		rs.Libraries = s.Instance.Libraries
		switch {
		case waiting[s.Name()] != "":
			rs.Problem = fmt.Sprintf("%s reads %s, which isn't on %s yet: see Media libraries below, or remove %s here.",
				s.Title(), waiting[s.Name()], m.nameOf(new), s.Title())
		case s.Instance.Existing != nil:
			if _, err := m.checkExisting(ctx, new, *s.Instance.Existing); err != nil {
				rs.Problem = err.Error()
			}
		case s.Instance.Machine != nil:
			rs.Problem = machineStays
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
		f.Places = append(f.Places, m.replacePlace(ctx, old, new, t.Provider, title, true))
	}
	for _, c := range m.BackupCopiesOf(ctx, old) {
		f.Places = append(f.Places, m.replacePlace(ctx, old, new, c.Ref, c.Title, false))
	}

	// Backups kept on its disk (replacestore.go): other servers' are
	// copied unless the Owner chooses otherwise, so they count.
	f.Stored = m.replaceStored(ctx, old, new)
	for _, st := range f.Stored {
		if !st.Own && st.Problem == "" && st.Size > 0 {
			f.StoredBytes += st.Size
		}
	}
	// Other labs' backups (replaceguests.go): copied unless the Owner
	// chooses otherwise, so they count.
	f.Guests = m.replaceGuests(ctx, old)
	for _, g := range f.Guests {
		if g.Used > 0 {
			f.GuestBytes += g.Used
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
func (m *Manager) replacePlace(ctx context.Context, old, new, ref, title string, main bool) ReplacePlace {
	p := ReplacePlace{Ref: ref, Title: title, Main: main}
	switch r := destination.Parse(ref); r.Kind {
	case destination.Cloud, destination.Provider:
		p.Usable = true
	case destination.Server:
		// Not the new server's own disk either: it can't back up to itself.
		p.Usable = r.ID != old && r.ID != new
	case destination.Drive:
		p.DriveID, p.DriveName = r.ID, m.driveTitle(ctx, old, ref)
	}
	return p
}

// Taking over the old server's backups, once everything has moved
// (SPEC.md §10.1, step 5; §6.9, "Carrying on in another server's
// folder"): the new server carries on in the old server's folder at each
// place both can use, with the moved services' history, and the old
// server stops backing up and loses its access there.

// BeginTakeOver makes new back up in old's folder from now on, forgets
// new's own backups so far (they hold only its own settings, and stay
// where they are), and stops old backing up. It does nothing the second
// time, once new's folder is old's.
func (m *Manager) BeginTakeOver(ctx context.Context, old, new string, say func(string)) error {
	folder := m.BackupFolder(ctx, old)
	if m.BackupFolder(ctx, new) == folder {
		return nil
	}
	if m.BackupStore != nil {
		if _, _, ok := m.BackupTargetOf(ctx, new); ok {
			say(fmt.Sprintf("%s's own backups so far, of its settings only, will stay where they are", m.nameOf(new)))
		}
		targets, _ := m.BackupStore.BackupTargets(ctx)
		copies, _ := m.BackupStore.BackupCopies(ctx)
		for _, t := range targets {
			if t.ServerID == new {
				m.deleteScopedKey(ctx, t)
				if err := m.BackupStore.RemoveBackupTarget(ctx, new); err != nil {
					return err
				}
			}
		}
		for _, t := range copies {
			if t.ServerID == new {
				m.deleteScopedKey(ctx, t)
				if err := m.BackupStore.RemoveBackupCopy(ctx, new, t.Provider); err != nil {
					return err
				}
			}
		}
	}
	if err := m.setBackupFolder(ctx, new, folder); err != nil {
		return err
	}
	if n := m.node(old); n != nil && n.Settings() != nil {
		if err := n.Settings().StopBackups(ctx); err != nil {
			say(fmt.Sprintf("Roostack couldn't tell %s to stop backing up (%v), but it won't be able to once %s has taken over",
				m.nameOf(old), words.FirstLine(err.Error()), m.nameOf(new)))
		} else {
			say(m.nameOf(old) + " stopped backing up")
		}
	}
	// Its users at other labs get new passwords as the new server takes
	// them over, so the old one can't reach them.
	m.forgetRemotePasswords(ctx, folder)
	return nil
}

// TakeOverPlace is one of the old server's places the new one will
// carry on at.
type TakeOverPlace struct {
	Ref, Title string
	Main       bool
	// From is the old server's place, if it isn't Ref: its own disk,
	// whose backups were copied to the new server's (replacestore.go).
	From string
}

// TakeOverPlaces are the old server's places that the new one can use
// too and hasn't finished taking over (the old server's record there
// goes last), its main backup first. own: the old server's backups on
// its own disk were copied to the new server's, so it carries on there.
func (m *Manager) TakeOverPlaces(ctx context.Context, old, new string, own bool) []TakeOverPlace {
	var out []TakeOverPlace
	oldDisk := destination.New(destination.Server, old)
	add := func(ref, title string, main bool) {
		if own && ref == oldDisk {
			out = append(out, TakeOverPlace{Ref: destination.New(destination.Server, new), Title: m.nameOf(new) + "'s own disk", Main: main, From: ref})
			return
		}
		if p := m.replacePlace(ctx, old, new, ref, title, main); p.Usable {
			out = append(out, TakeOverPlace{Ref: ref, Title: title, Main: main})
		}
	}
	if t, title, ok := m.BackupTargetOf(ctx, old); ok {
		add(t.Provider, title, true)
	}
	for _, c := range m.BackupCopiesOf(ctx, old) {
		add(c.Ref, c.Title, false)
	}
	return out
}

// TakeOver makes new carry on at one of old's places: its main backup if
// it has none yet, else a copy. The server restarts Roostack to use it,
// which, when it's the controller, may stop this halfway: done again, it
// carries on from there. The old server's record there goes once the new
// one has its own, with its key in the repository and its scoped key.
func (m *Manager) TakeOver(ctx context.Context, old, new string, p TakeOverPlace) error {
	n := m.node(new)
	if n == nil || n.Settings() == nil {
		return fmt.Errorf("Roostack can't reach %s", m.nameOf(new))
	}
	choice, err := m.choiceFor(ctx, new, p.Ref)
	if err != nil {
		return err
	}
	if choice == nil {
		return fmt.Errorf("%s can't back up to %s", m.nameOf(new), inSentence(p.Title))
	}
	before, _ := m.recordAt(ctx, old, cmp.Or(p.From, p.Ref))
	act := m.Activity.Start(activity.BackupSetupFor(new), fmt.Sprintf("%s taking over %s's backups at %s", m.nameOf(new), m.nameOf(old), inSentence(p.Title)))
	mine, main := m.recordAt(ctx, new, p.Ref)
	switch {
	case mine.ServerID != "":
		act.Step("%s already backs up there", capital(m.nameOf(new)))
	default:
		_, _, hasMain := m.BackupTargetOf(ctx, new)
		main = !hasMain
		if main {
			err = m.setUpRepository(ctx, act, new, n, *choice)
		} else {
			err = m.setUpCopy(ctx, act, new, n, *choice)
		}
	}
	if err == nil && p.From != "" {
		// Copied from the old server's disk: checked as other servers'
		// backups copied there are.
		act.Step("Checking the backups copied from %s", m.nameOf(old))
		now, _ := m.recordAt(ctx, new, p.Ref)
		if err = m.checkStored(ctx, now); err != nil {
			err = fmt.Errorf("checking the backups copied from %s: %w", m.nameOf(old), err)
		}
	}
	if err == nil && before.ServerID != "" {
		err = m.forgetTakenOver(ctx, act, old, new, before, p.Ref, main)
	}
	act.Finish(err)
	return err
}

// forgetTakenOver forgets the old server's record at a place the new one
// has taken over, keeping when its backups there started, and takes its
// key in the repository away.
func (m *Manager) forgetTakenOver(ctx context.Context, act *activity.Log, old, new string, before store.BackupTarget, ref string, main bool) error {
	now, _ := m.recordAt(ctx, new, ref)
	if repo, err := m.adminRepo(ctx, now); err == nil {
		if n, err := repo.RemoveKeysOf(ctx, old); err != nil {
			act.Printf("Couldn't take %s's key away there: %s", m.nameOf(old), words.FirstLine(err.Error()))
		} else if n > 0 {
			act.Printf("Took %s's key away there", m.nameOf(old))
		}
	}
	m.deleteScopedKey(ctx, before)
	var err error
	if _, oldMain := m.recordAt(ctx, old, before.Provider); oldMain {
		err = m.BackupStore.RemoveBackupTarget(ctx, old)
	} else {
		err = m.BackupStore.RemoveBackupCopy(ctx, old, before.Provider)
	}
	if err != nil {
		return err
	}
	// Only now, so that the two records never tie for a store's user
	// (storageFor): the new one's backups there started with the old one's.
	if now.ServerID != "" && !before.Created.IsZero() {
		now.Created = before.Created
		save := m.BackupStore.SetBackupCopy
		if main {
			save = m.BackupStore.SetBackupTarget
		}
		err = save(ctx, now)
	}
	m.Apply() // a store's users
	return err
}

// deleteScopedKey deletes a record's Backblaze key limited to its folder,
// if it has one.
func (m *Manager) deleteScopedKey(ctx context.Context, t store.BackupTarget) {
	if t.ScopedKey == "" {
		return
	}
	d, err := m.destinationOf(ctx, t.Provider)
	if err != nil || !d.isB2() {
		return
	}
	if err := m.b2(d.s3).DeleteKey(ctx, t.ScopedKey); err != nil {
		m.Log.Warn("deleting a Backblaze key", "server", m.nameOf(t.ServerID), "err", err)
	}
}

// TakeOverDrive takes the old server's key away from its repository on a
// drive the new server has carried on at (Replace's UseDrive).
func (m *Manager) TakeOverDrive(ctx context.Context, old, new, ref string) {
	t, _ := m.recordAt(ctx, new, ref)
	if t.ServerID == "" {
		return
	}
	if repo, err := m.adminRepo(ctx, t); err == nil {
		if _, err := repo.RemoveKeysOf(ctx, old); err != nil {
			m.Log.Warn("taking the old server's key away on its drive", "server", m.nameOf(old), "err", err)
		}
	}
}

// recordAt is a server's record at a place, and whether it's its main
// backup (rather than a copy); a zero record if it has none there.
func (m *Manager) recordAt(ctx context.Context, server, ref string) (store.BackupTarget, bool) {
	if t, _, ok := m.BackupTargetOf(ctx, server); ok && t.Provider == ref {
		return t, true
	}
	if m.BackupStore != nil {
		if cs, err := m.BackupStore.BackupCopies(ctx); err == nil {
			for _, c := range cs {
				if c.ServerID == server && c.Provider == ref {
					return c, false
				}
			}
		}
	}
	return store.BackupTarget{}, false
}

// BackUpNow backs a server up at once and waits for it: the backup's run,
// or why it didn't happen or finish.
func (m *Manager) BackUpNow(ctx context.Context, id string) (*store.BackupRun, error) {
	n := m.node(id)
	if n == nil || n.Backups() == nil {
		return nil, fmt.Errorf("Roostack can't reach %s", m.nameOf(id))
	}
	run, err := backUpAndWait(ctx, n.Backups())
	if err != nil {
		return nil, err
	}
	if !run.OK {
		return nil, fmt.Errorf("the backup didn't finish: %s", run.Error)
	}
	return run, nil
}
