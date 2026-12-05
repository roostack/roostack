package manager

import (
	"context"
	"encoding/json"
	"slices"

	"roostack.cloud/roostack/internal/destination"
	"roostack.cloud/roostack/internal/store"
)

// Each server's backup folder (SPEC.md §6.9, "Carrying on in another
// server's folder"). A server backs up in a folder named after it at each
// place, except one that replaced another: it carries on in the old
// server's folder, so the moved services' history stays in one
// repository and nothing is stored twice. Its folder is then the old
// server's ID (or the folder that one carried on in). Kept as a lab
// setting, so it travels with the lab in a hand-over.

// foldersKey holds the servers whose folder isn't their own ID, as JSON:
// server ID → folder.
const foldersKey = "backup-folders"

// backupFolders reads the servers whose folder isn't their own.
func (m *Manager) backupFolders(ctx context.Context) map[string]string {
	out := map[string]string{}
	if m.Settings == nil {
		return out
	}
	if v, err := m.Settings.Setting(ctx, foldersKey); err == nil && v != "" {
		json.Unmarshal([]byte(v), &out)
	}
	return out
}

// BackupFolder is the folder a server backs up in at each place: its own
// ID unless it carries on in another server's.
func (m *Manager) BackupFolder(ctx context.Context, id string) string {
	if f := m.backupFolders(ctx)[id]; f != "" {
		return f
	}
	return id
}

// setBackupFolder makes a server back up in folder from now on, and
// keeps the controller's seal for it when it's this server.
func (m *Manager) setBackupFolder(ctx context.Context, id, folder string) error {
	folders := m.backupFolders(ctx)
	if folder == id {
		delete(folders, id)
	} else {
		folders[id] = folder
	}
	data, err := json.Marshal(folders)
	if err != nil {
		return err
	}
	if err := m.Settings.SetSetting(ctx, foldersKey, string(data)); err != nil {
		return err
	}
	if id == m.Lab.NodeID && m.SealFolder != nil {
		return m.SealFolder(folder)
	}
	return nil
}

// folderShared reports whether another server backs up in id's folder,
// so taking id out mustn't take that folder's access away.
func (m *Manager) folderShared(ctx context.Context, id string) bool {
	folders := m.backupFolders(ctx)
	mine := id
	if f := folders[id]; f != "" {
		mine = f
	}
	for other, f := range folders {
		if other != id && f == mine {
			return true
		}
	}
	return false
}

// CloudFolder is the folder a server may have Roostack Cloud backup's
// keys for, while its main backup or a copy is there: none once a server
// that replaced it carries on in its folder.
func (m *Manager) CloudFolder(ctx context.Context, id string) (string, bool) {
	if m.BackupStore == nil {
		return "", false
	}
	cloud := func(t store.BackupTarget) bool {
		return t.ServerID == id && destination.Parse(t.Provider).Kind == destination.Cloud
	}
	targets, _ := m.BackupStore.BackupTargets(ctx)
	copies, _ := m.BackupStore.BackupCopies(ctx)
	if !slices.ContainsFunc(targets, cloud) && !slices.ContainsFunc(copies, cloud) {
		return "", false
	}
	return m.BackupFolder(ctx, id), true
}
