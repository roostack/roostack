package manager

import (
	"cmp"
	"context"
	"io"
	"slices"
	"time"

	"roostack.cloud/roostack/internal/node"
	"roostack.cloud/roostack/internal/state"
	"roostack.cloud/roostack/internal/store"
	"roostack.cloud/roostack/internal/usererr"
)

// The old server's media libraries, when replacing it (SPEC.md §10.1,
// "Replace this server"; mock-up docs/mockups/replace/libraries.html).
// Services name the libraries they read, so a service finds its libraries
// on the new server once there's a library of the same name there. A
// folder on the old server's own disk can be copied by Roostack, as a
// step of the plan; a drive moves to the new server, which then adds it
// in one click; a share is added there again, with its password, which
// only the old server has.

// Kinds of library.
const (
	LibraryFolder = "folder" // a folder on the server's own disk
	LibraryDrive  = "drive"  // a USB drive or second disk
	LibraryShare  = "share"  // a network share
)

// librarySizeWait is how long the plan's page waits for a library's size.
const librarySizeWait = 5 * time.Second

// ReplaceLibrary is one of the old server's media libraries.
type ReplaceLibrary struct {
	store.MediaLibrary
	// Kind is LibraryFolder, LibraryDrive or LibraryShare; Where says
	// where it is, in words.
	Kind, Where string
	// Readers are the services that read it (their names), ReadBy their
	// titles.
	Readers, ReadBy []string
	// Size is its files in bytes, for a folder Roostack could copy (-1
	// otherwise, or if unknown).
	Size int64
	// OnNew: the new server has a library of the same name. DriveSeen:
	// its drive is plugged into the new server, so it can be added there.
	OnNew, DriveSeen bool
}

// replaceLibraries lists old's media libraries (not services' own folders,
// which move with them), and what new has of them.
func (m *Manager) replaceLibraries(ctx context.Context, services []state.Service, old, new string) []ReplaceLibrary {
	if m.Libraries == nil {
		return nil
	}
	stored, err := m.Libraries.MediaLibraries(ctx)
	if err != nil {
		m.Log.Error("reading media libraries", "err", err)
		return nil
	}
	onNew := map[string]bool{}
	for _, l := range append(stored, m.sharedLibraries(services, new)...) {
		if l.ServerID == new {
			onNew[l.Name] = true
		}
	}
	mover := node.Capability(m.node(old), node.Node.Mover)
	drives := map[string]bool{}
	if ds, err := m.LibraryDrives(ctx, new); err == nil {
		for _, d := range ds {
			drives[d.UUID] = true
		}
	}
	var out []ReplaceLibrary
	for _, l := range stored {
		if l.ServerID != old {
			continue
		}
		rl := ReplaceLibrary{MediaLibrary: l, Where: libraryWhere(l), Size: -1, OnNew: onNew[l.Name]}
		switch {
		case l.ShareType != "":
			rl.Kind = LibraryShare
		case l.Drive != "":
			rl.Kind, rl.DriveSeen = LibraryDrive, drives[l.Drive]
		default:
			rl.Kind = LibraryFolder
		}
		if rl.Kind == LibraryFolder && mover != nil {
			// Only a folder Roostack would copy is measured, and not for
			// long: a huge library is an unknown amount.
			sctx, cancel := context.WithTimeout(ctx, librarySizeWait)
			if size, err := mover.LibrarySize(sctx, l.Name); err == nil {
				rl.Size = size
			}
			cancel()
		}
		for _, s := range services {
			if s.Instance.Host == old && slices.Contains(s.Instance.Libraries, l.Name) {
				rl.Readers, rl.ReadBy = append(rl.Readers, s.Name()), append(rl.ReadBy, s.Title())
			}
		}
		out = append(out, rl)
	}
	slices.SortStableFunc(out, func(a, b ReplaceLibrary) int { return cmp.Compare(len(b.Readers), len(a.Readers)) })
	return out
}

// oldLibrary is old's library called name.
func (m *Manager) oldLibrary(ctx context.Context, old, name string) (store.MediaLibrary, bool, error) {
	if m.Libraries == nil {
		return store.MediaLibrary{}, false, nil
	}
	stored, err := m.Libraries.MediaLibraries(ctx)
	if err != nil {
		return store.MediaLibrary{}, false, err
	}
	i := slices.IndexFunc(stored, func(l store.MediaLibrary) bool { return l.ServerID == old && l.Name == name })
	if i < 0 {
		return store.MediaLibrary{}, false, nil
	}
	return stored[i], true, nil
}

// hasLibrary reports whether server has a library called name.
func (m *Manager) hasLibrary(ctx context.Context, server, name string) bool {
	stored, _ := m.Libraries.MediaLibraries(ctx)
	return slices.ContainsFunc(stored, func(l store.MediaLibrary) bool { return l.ServerID == server && l.Name == name })
}

// AddDriveLibrary adds old's library on a drive to new, now that the
// drive is plugged in there: the same name, folder, and owner to read
// files as.
func (m *Manager) AddDriveLibrary(ctx context.Context, old, new, name string) error {
	l, ok, err := m.oldLibrary(ctx, old, name)
	if err != nil {
		return err
	}
	if !ok || l.Drive == "" {
		return usererr.New("That library isn't on a drive plugged into %s.", m.nameOf(old))
	}
	return m.AddLibrary(ctx, LibraryRequest{Server: new, Title: l.Title, Drive: l.Drive, DriveName: l.DriveName, Sub: l.Sub,
		AsOwner: l.OwnerUID != 0, PhotosFor: l.PhotosFor})
}

// CopyLibrary copies old's library in a folder on its own disk to the
// same folder on new, and adds it there with the same name. The files are
// read as the roostack user, so only those the services reading it could
// see go, and they're the roostack user's on new. It does nothing once new
// has the library, so the plan can try it again.
func (m *Manager) CopyLibrary(ctx context.Context, old, new, name string) error {
	if m.hasLibrary(ctx, new, name) {
		return nil
	}
	l, ok, err := m.oldLibrary(ctx, old, name)
	if err != nil {
		return err
	}
	if !ok || l.Folder == "" {
		return usererr.New("%s has no library called %s in a folder on its own disk.", m.nameOf(old), name)
	}
	src := node.Capability(m.node(old), node.Node.Mover)
	dst := node.Capability(m.node(new), node.Node.Mover)
	if src == nil || dst == nil {
		return usererr.New("Roostack can't reach %s and %s to copy %s.", m.nameOf(old), m.nameOf(new), l.Title)
	}
	if err := pipe(ctx, func(w io.Writer) error { return src.ExportLibrary(ctx, name, w) },
		func(r io.Reader) error { return dst.ImportLibrary(ctx, l.Folder, r) }); err != nil {
		return err
	}
	return m.AddLibrary(ctx, LibraryRequest{Server: new, Title: l.Title, Folder: l.Folder, PhotosFor: l.PhotosFor})
}
