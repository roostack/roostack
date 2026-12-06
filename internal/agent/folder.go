package agent

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	"roostack.cloud/roostack/internal/fsutil"
)

// Backup folders: the setup wizard offers "a disk or folder on this
// server" (e.g. where a second disk is mounted), which usually belongs to
// root. The agent prepares it so Roostack needs no command line: inside
// the folder, which must exist already, it makes a folder named
// "roostack" that the roostack user owns. Nothing that already exists
// changes owner, except that "roostack" folder when it's empty.
//
// The roostack user can write inside some of these places (/srv/roostack),
// so it could plant a symlink there, even while the agent is working. So
// the agent makes only that one last folder (security review 2026-10-16:
// it used to make any missing folders on the way), inside a handle on the
// folder it was given, opened through an os.Root that never leaves the
// allowed place; it opens the new folder without following a symlink and
// changes its owner through that handle (fchown), never by path.
// Checking a path first isn't enough: a symlink can appear between the
// check and the change.

// FolderRoots are where a backup folder may be prepared, and where a
// library can be a folder already on the server (the agent can't see
// /home: its sandbox hides it).
var FolderRoots = []string{"/mnt", "/media", "/srv"}

// BackupFolderName is the folder Roostack keeps its backups in.
const BackupFolderName = "roostack"

// prepareFolder makes dir/roostack, owned by uid:gid, in dir (a folder
// that exists, under one of roots). It returns dir/roostack, with symlinks
// resolved.
func prepareFolder(dir string, roots []string, uid, gid int) (string, error) {
	return prepareIn(dir, BackupFolderName, roots, uid, gid, 0o750, false)
}

// prepareIn makes dir/name, owned by uid:gid with mode, in dir (a folder
// that exists, under one of roots), and returns it with symlinks
// resolved. An empty dir/name that exists becomes uid's too, unless
// fresh, when only one that's uid's already will do.
func prepareIn(dir, name string, roots []string, uid, gid int, mode uint32, fresh bool) (string, error) {
	dir = filepath.Clean(dir)
	if !filepath.IsAbs(dir) {
		return "", refuse("the folder must be a full path")
	}
	top := rootOf(dir, roots)
	if top == "" {
		return "", refuse("choose a folder under %s", strings.Join(roots, ", "))
	}
	// Symlinks are resolved first: that gives a clear message for one
	// leading elsewhere, and lets os.Root use one that stays inside (it
	// refuses absolute symlinks). A symlink swapped in after this is still
	// kept inside by the os.Root.
	real, err := filepath.EvalSymlinks(dir)
	if errors.Is(err, fs.ErrNotExist) {
		return "", refuse("%s doesn't exist: make it first (sudo mkdir -p %s)", dir, dir)
	}
	if err != nil {
		return "", err
	}
	if rootOf(real, []string{top}) == "" {
		return "", refuse("%s leads outside %s", dir, top)
	}
	rel, err := filepath.Rel(top, real)
	if err != nil {
		return "", err
	}
	root, err := os.OpenRoot(top)
	if err != nil {
		return "", err
	}
	defer root.Close()
	parent, err := root.Open(rel)
	if err != nil {
		return "", fmt.Errorf("%s leads outside %s (%w)", dir, top, err)
	}
	defer parent.Close()
	if fi, err := parent.Stat(); err != nil {
		return "", err
	} else if !fi.IsDir() {
		return "", refuse("%s isn't a folder", dir)
	}
	if err := ownedFolder(parent, name, uid, gid, mode, fresh); err != nil {
		return "", fmt.Errorf("%s: %w", filepath.Join(dir, name), err)
	}
	return filepath.Join(real, name), nil
}

// rootOf returns the root in roots that p is in (or is), or "".
func rootOf(p string, roots []string) string {
	for _, r := range roots {
		if fsutil.Within(p, r) {
			return r
		}
	}
	return ""
}

// systemBackupDir makes SystemBackupDir (if need be), the roostack user's,
// and the roostack folder inside it. Its parent, /srv/roostack, is the
// roostack user's already.
func systemBackupDir(uid, gid int) error {
	root, err := os.OpenRoot("/srv")
	if err != nil {
		return err
	}
	defer root.Close()
	parent, err := root.Open(filepath.Base(filepath.Dir(SystemBackupDir)))
	if err != nil {
		return err
	}
	defer parent.Close()
	if err := ownedFolder(parent, filepath.Base(SystemBackupDir), uid, gid, 0o750, false); err != nil {
		return fmt.Errorf("%s: %w", SystemBackupDir, err)
	}
	_, err = prepareFolder(SystemBackupDir, []string{"/srv"}, uid, gid)
	return err
}

// PrepareBackupFolder readies a backup folder for the roostack user.
func (h LinuxHost) PrepareBackupFolder(dir string) (string, error) {
	if h.UID == 0 {
		return "", errors.New("the roostack user isn't known")
	}
	return prepareFolder(dir, FolderRoots, h.UID, h.GID)
}

// Copying a media library from another server (SPEC.md §10.1, "Replace
// this server"): Roostack writes the files itself, as the roostack user,
// into a folder the agent makes for it at the library's path there. Like
// a backup folder, it's one new folder in one that exists under
// FolderRoots, made through a handle that never leaves it, but it never
// takes over a folder that's there already: only one the roostack user
// owns, from an earlier try. Nothing else is written as root.

// PrepareLibraryFolder makes path, a folder that doesn't exist yet under
// FolderRoots (or the roostack user's from an earlier try), for the
// roostack user to copy a library into, readable by everyone.
func (h LinuxHost) PrepareLibraryFolder(path string) (string, error) {
	if h.UID == 0 {
		return "", errors.New("the roostack user isn't known")
	}
	path = filepath.Clean(path)
	name := filepath.Base(path)
	if !filepath.IsAbs(path) || name == "/" || name == "." || name == ".." || rootOf(filepath.Dir(path), FolderRoots) == "" {
		return "", refuse("pick a folder under %s", strings.Join(FolderRoots, ", "))
	}
	if ownFolder(path) {
		return "", refuse("that's one of Roostack's own folders")
	}
	return prepareIn(filepath.Dir(path), name, FolderRoots, h.UID, h.GID, 0o755, true)
}
