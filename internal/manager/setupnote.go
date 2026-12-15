package manager

import (
	"context"
	"encoding/json"
	"slices"

	"roostack.cloud/roostack/internal/activity"
	"roostack.cloud/roostack/internal/config"
	"roostack.cloud/roostack/internal/store"
	"roostack.cloud/roostack/internal/usererr"
)

// A backup set-up records its repository before the server has been told
// about it (a backup store learns its new user from the record), and runs
// in the background. If Roostack restarts on the controller meanwhile
// (saving another server's backups restarts it when that server is the
// controller), the set-up stops half-way: recorded, but the server never
// told, so it never backs up while its page says the first backup will
// run tonight (found on two VMs, docs/ASSUMPTIONS.md CH16). So each set-up
// notes itself in the settings while it runs, and the controller undoes
// the ones it finds when it starts (UndoInterruptedBackupSetUps). It can't
// finish them: the server's store password is made for the set-up and
// only its hash is kept.

// setUpNote is a backup set-up in progress, by server and kind
// (setUpMain, setUpCopy).
type setUpNote struct {
	Ref   string `json:"ref"`
	Title string `json:"title"`
	// Prev is the main backup before (none: there wasn't one).
	Prev *store.BackupTarget `json:"prev,omitempty"`
}

const (
	setUpMain = "main"
	setUpCopy = "copy"
	// setUpKey is the settings key of a server's set-up of a kind.
	setUpKey = "backup.setting-up."
)

func setUpNoteKey(kind, serverID string) string { return setUpKey + kind + "." + serverID }

// noteSetUp notes a set-up starting, and returns what clears the note
// once it has finished or been undone.
func (m *Manager) noteSetUp(ctx context.Context, kind, serverID string, n setUpNote) func() {
	if m.Settings == nil {
		return func() {}
	}
	b, err := json.Marshal(n)
	if err == nil {
		err = m.Settings.SetSetting(ctx, setUpNoteKey(kind, serverID), string(b))
	}
	if err != nil {
		m.Log.Warn("noting a backup set-up", "server", serverID, "err", err)
	}
	return func() {
		if err := m.Settings.SetSetting(context.WithoutCancel(ctx), setUpNoteKey(kind, serverID), ""); err != nil {
			m.Log.Warn("clearing a backup set-up's note", "server", serverID, "err", err)
		}
	}
}

// UndoInterruptedBackupSetUps undoes the backup set-ups that Roostack's
// restart cut short, as a set-up that fails is undone, and says so in
// each one's box on the Backups page. A set-up of the controller's own
// backups whose lab.yaml has the new repository had finished: Roostack
// restarts to use it.
func (m *Manager) UndoInterruptedBackupSetUps(ctx context.Context) {
	if m.Settings == nil || m.BackupStore == nil {
		return
	}
	undone := false
	for _, n := range m.allNodes() {
		id := n.Identity().ID
		for _, kind := range []string{setUpMain, setUpCopy} {
			note, err := store.GetJSON[*setUpNote](ctx, m.Settings, setUpNoteKey(kind, id))
			if err != nil {
				m.Log.Warn("reading a backup set-up's note", "server", id, "err", err)
			}
			if note == nil {
				continue
			}
			if m.finishedHere(ctx, kind, id, note.Ref) {
				m.Settings.SetSetting(ctx, setUpNoteKey(kind, id), "")
				continue
			}
			if err := m.undoSetUp(ctx, kind, id, note); err != nil {
				m.Log.Error("undoing a backup set-up that Roostack's restart cut short", "server", n.Identity().Name, "err", err)
				continue
			}
			m.Settings.SetSetting(ctx, setUpNoteKey(kind, id), "")
			undone = true
			m.Log.Warn("a backup set-up was cut short when Roostack restarted, so it was undone", "server", n.Identity().Name, "to", note.Ref)
			name, where := n.Identity().Name, inSentence(note.Title)
			title := "Setting up backups for " + name
			msg := usererr.New("Roostack restarted before it had finished setting up %s's backups on %s, so %s isn't backing up there. Choose a place for its backups again.",
				name, where, name)
			if kind == setUpCopy {
				title = "Adding a copy of " + m.backupsOf(id) + " backups"
				msg = usererr.New("Roostack restarted before it had finished adding a copy of %s's backups on %s, so %s isn't copying its backups there. Add the copy again.",
					name, where, name)
			}
			act := m.Activity.Start(activity.BackupSetupFor(id), title)
			act.Finish(msg)
		}
	}
	if undone {
		m.Apply()
	}
}

// finishedHere says whether a set-up of the controller's own backups had
// finished: its lab.yaml (read at this start) names the repository.
func (m *Manager) finishedHere(ctx context.Context, kind, serverID, ref string) bool {
	if serverID != m.Lab.NodeID {
		return false
	}
	if kind == setUpMain {
		t, _, ok := m.BackupTargetOf(ctx, serverID)
		return ok && t.Provider == ref && t.Repository != "" && t.Repository == m.Lab.Backup.Repository
	}
	copies, err := m.BackupStore.BackupCopies(ctx)
	if err != nil {
		return false
	}
	i := slices.IndexFunc(copies, func(c store.BackupTarget) bool { return c.ServerID == serverID && c.Provider == ref })
	return i >= 0 && slices.ContainsFunc(m.Lab.Backup.Copies, func(c config.BackupCopy) bool { return c.Repository == copies[i].Repository })
}

// undoSetUp puts back what a set-up changed in the lab's records.
func (m *Manager) undoSetUp(ctx context.Context, kind, serverID string, note *setUpNote) error {
	if kind == setUpCopy {
		return m.BackupStore.RemoveBackupCopy(ctx, serverID, note.Ref)
	}
	if note.Prev != nil {
		return m.BackupStore.SetBackupTarget(ctx, *note.Prev)
	}
	return m.BackupStore.RemoveBackupTarget(ctx, serverID)
}
