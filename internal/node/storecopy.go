package node

import (
	"archive/tar"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
)

// Copying a server's folder in this server's backup store (rest-server,
// SPEC.md §10.10) to another server's, when replacing this one (SPEC.md
// §10.1, "Replace this server"). Both stores belong to the roostack user
// (rest-server runs in its rootless Podman, as root there), so nothing
// here needs root, and the files are read and written in Go, through an
// os.Root, so no path can lead out of the folder.
//
// Restic names every file but a repository's config after the SHA-256 of
// its contents, and never changes one once written, so a copy can run
// while the server backs up, a second pass only adds what's new, and each
// file is checked against its name as it arrives.

// StoreFile is a file in a server's folder in a backup store.
type StoreFile struct {
	Path string `json:"path"` // e.g. <lab id>/data/ab/ab12…
	Size int64  `json:"size"`
}

// storeFolder is a server's folder in a backup store, its rest-server
// user (generate.StoreLine), or another lab's, guests/<user>
// (generate.GuestStoreDir); never the other labs' folder itself.
var (
	storeFolder = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,62}$`)
	guestFolder = regexp.MustCompile(`^guests/g[0-9]{1,9}$`)
)

func validStoreFolder(folder string) bool {
	return storeFolder.MatchString(folder) && folder != "guests" || guestFolder.MatchString(folder)
}

// incoming is where files arriving in a folder are written before they're
// checked, outside every repository in it (a repository is
// <folder>/<lab id>).
const incoming = ".roostack-incoming"

var (
	hashName  = regexp.MustCompile(`^[0-9a-f]{64}$`)
	storePart = regexp.MustCompile(`^[0-9a-zA-Z_-][0-9a-zA-Z._-]*$`)
)

// storeFilePath says whether p is a file a copy carries, in a repository
// at <lab id>/ (or <server id>/<lab id>/ in another lab's folder): its
// config, or a key, index, snapshot, or pack named after its hash; never
// a lock (a backup or check running now, which a copy mustn't bring).
func storeFilePath(p string) bool {
	if p != path.Clean(p) || !filepath.IsLocal(p) {
		return false
	}
	parts := strings.Split(p, "/")
	if len(parts) < 2 || len(parts) > 6 {
		return false
	}
	for _, part := range parts {
		if !storePart.MatchString(part) || part == incoming || part == "locks" {
			return false
		}
	}
	n, last := len(parts), parts[len(parts)-1]
	switch {
	case last == "config":
		return n <= 3
	case !hashName.MatchString(last):
		return false
	case n >= 4 && parts[n-3] == "data":
		return parts[n-2] == last[:2] && n <= 6
	}
	return n >= 3 && n <= 5 && slices.Contains([]string{"keys", "index", "snapshots"}, parts[n-2])
}

func (n *Local) storeFolderDir(folder string) (string, error) {
	if !validStoreFolder(folder) {
		return "", fmt.Errorf("%q isn't a server's folder in a backup store", folder)
	}
	return filepath.Join(n.Lab.Paths.BackupStoreDir(), folder), nil
}

// StoreFiles lists the files of a server's folder in this server's backup
// store that a copy carries (none if there's no such folder).
func (n *Local) StoreFiles(ctx context.Context, folder string) ([]StoreFile, error) {
	dir, err := n.storeFolderDir(folder)
	if err != nil {
		return nil, err
	}
	out := []StoreFile{}
	err = filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			if p == dir && errors.Is(err, fs.ErrNotExist) {
				return fs.SkipAll
			}
			return err
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		if d.IsDir() && d.Name() == incoming {
			return fs.SkipDir
		}
		if !d.Type().IsRegular() {
			return nil // folders, and links WalkDir doesn't follow
		}
		rel, _ := filepath.Rel(dir, p)
		rel = filepath.ToSlash(rel)
		if !storeFilePath(rel) {
			return nil
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		out = append(out, StoreFile{Path: rel, Size: info.Size()})
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("listing %s: %w", dir, err)
	}
	return out, nil
}

// ExportStore writes the files at paths in a server's folder in this
// server's backup store as a tar stream.
func (n *Local) ExportStore(ctx context.Context, folder string, paths []string, w io.Writer) error {
	dir, err := n.storeFolderDir(folder)
	if err != nil {
		return err
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		return err
	}
	defer root.Close()
	tw := tar.NewWriter(w)
	for _, p := range paths {
		if err := ctx.Err(); err != nil {
			return err
		}
		if !storeFilePath(p) {
			return fmt.Errorf("%q isn't a file of a backup repository", p)
		}
		if err := exportStoreFile(root, tw, p); err != nil {
			return err
		}
	}
	return tw.Close()
}

func exportStoreFile(root *os.Root, tw *tar.Writer, p string) error {
	f, err := root.OpenFile(p, os.O_RDONLY, 0)
	if err != nil {
		return err
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return err
	}
	if !info.Mode().IsRegular() {
		return fmt.Errorf("%s isn't a plain file", p)
	}
	if err := tw.WriteHeader(&tar.Header{Typeflag: tar.TypeReg, Name: p, Size: info.Size(), Mode: 0o600, ModTime: info.ModTime()}); err != nil {
		return err
	}
	if _, err := io.CopyN(tw, f, info.Size()); err != nil {
		return fmt.Errorf("reading %s: %w", p, err)
	}
	return nil
}

// DeleteStoreFiles deletes files of a server's (or another lab's) folder
// in this server's backup store: what that lab's own Roostack deleted from
// the copy's source since (it prunes its backups itself).
func (n *Local) DeleteStoreFiles(ctx context.Context, folder string, paths []string) error {
	dir, err := n.storeFolderDir(folder)
	if err != nil {
		return err
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		return err
	}
	defer root.Close()
	for _, p := range paths {
		if !storeFilePath(p) {
			return fmt.Errorf("%q isn't a file of a backup repository", p)
		}
		if err := root.Remove(p); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return err
		}
	}
	return nil
}

// ImportStore writes a tar stream of a server's folder's files
// (ExportStore) into that folder in this server's backup store. Each file
// named after a hash must match it, or the copy stops; a file already
// there with the same size is left as it is (restic never changes one).
func (n *Local) ImportStore(ctx context.Context, folder string, r io.Reader) error {
	if _, err := n.storeFolderDir(folder); err != nil {
		return err
	}
	base := n.Lab.Paths.BackupStoreDir()
	if err := os.MkdirAll(base, 0o750); err != nil {
		return err
	}
	store, err := os.OpenRoot(base)
	if err != nil {
		return err
	}
	defer store.Close()
	if err := store.MkdirAll(folder, 0o700); err != nil {
		return err
	}
	root, err := store.OpenRoot(folder)
	if err != nil {
		return err
	}
	defer root.Close()
	// What an earlier try left half-written.
	if err := root.RemoveAll(incoming); err != nil {
		return err
	}
	if err := root.Mkdir(incoming, 0o700); err != nil {
		return err
	}
	defer root.RemoveAll(incoming)
	tr := tar.NewReader(r)
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		h, err := tr.Next()
		if errors.Is(err, io.EOF) {
			return nil
		}
		if err != nil {
			return err
		}
		if h.Typeflag != tar.TypeReg || !storeFilePath(h.Name) {
			return fmt.Errorf("%q isn't a file of a backup repository", h.Name)
		}
		if err := importStoreFile(root, h, tr); err != nil {
			return err
		}
	}
}

func importStoreFile(root *os.Root, h *tar.Header, r io.Reader) error {
	if info, err := root.Lstat(h.Name); err == nil {
		if info.Mode().IsRegular() && info.Size() == h.Size {
			_, err := io.Copy(io.Discard, r)
			return err
		}
		if !info.Mode().IsRegular() {
			return fmt.Errorf("%s is there already and isn't a plain file", h.Name)
		}
	}
	var random [8]byte
	rand.Read(random[:])
	part := path.Join(incoming, hex.EncodeToString(random[:]))
	f, err := root.OpenFile(part, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return err
	}
	sum := sha256.New()
	_, err = io.Copy(io.MultiWriter(f, sum), r)
	if err == nil {
		err = f.Sync()
	}
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err == nil {
		if name := path.Base(h.Name); hashName.MatchString(name) && hex.EncodeToString(sum.Sum(nil)) != name {
			err = fmt.Errorf("%s arrived damaged: its contents don't match its name", h.Name)
		}
	}
	if err == nil {
		err = root.MkdirAll(path.Dir(h.Name), 0o700)
	}
	if err == nil {
		err = root.Rename(part, h.Name)
	}
	if err != nil {
		root.Remove(part)
	}
	return err
}
