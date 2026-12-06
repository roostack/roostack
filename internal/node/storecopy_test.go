package node

import (
	"archive/tar"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"roostack.cloud/roostack/internal/config"
)

func storeNode(t *testing.T) *Local {
	root := t.TempDir()
	return &Local{Lab: config.Lab{Paths: config.Paths{MediaDir: filepath.Join(root, "roostack", "media")}}}
}

func hashed(content string) string {
	sum := sha256.Sum256([]byte(content))
	return hex.EncodeToString(sum[:])
}

func put(t *testing.T, dir, rel, content string) {
	t.Helper()
	p := filepath.Join(dir, rel)
	if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
}

// A server's folder in a backup store copied to another server's: the
// repository's files (not its locks, links, or anything else), each
// checked against its name, and a second pass adding only what's new.
func TestStoreCopy(t *testing.T) {
	ctx := context.Background()
	old, new := storeNode(t), storeNode(t)
	dir := filepath.Join(old.Lab.Paths.BackupStoreDir(), "s2")
	data, key, lock := "pack contents", "a key", "a lock"
	put(t, dir, "lab/config", "the config")
	put(t, dir, "lab/data/"+hashed(data)[:2]+"/"+hashed(data), data)
	put(t, dir, "lab/keys/"+hashed(key), key)
	put(t, dir, "lab/locks/"+hashed(lock), lock)
	put(t, dir, "lab/notes.txt", "not restic's")
	os.Symlink("/etc/passwd", filepath.Join(dir, "lab", "keys", hashed("link")))
	// Another server's folder isn't this one's.
	put(t, filepath.Join(old.Lab.Paths.BackupStoreDir(), "s3"), "lab/config", "s3's")

	files, err := old.StoreFiles(ctx, "s2")
	if err != nil {
		t.Fatal(err)
	}
	var paths []string
	for _, f := range files {
		paths = append(paths, f.Path)
	}
	slices.Sort(paths)
	want := []string{"lab/config", "lab/data/" + hashed(data)[:2] + "/" + hashed(data), "lab/keys/" + hashed(key)}
	if !slices.Equal(paths, want) {
		t.Fatalf("listed %q, want %q", paths, want)
	}
	if got, err := new.StoreFiles(ctx, "s2"); err != nil || len(got) != 0 {
		t.Errorf("a folder that isn't there: %v, %v", got, err)
	}

	var buf bytes.Buffer
	if err := old.ExportStore(ctx, "s2", paths, &buf); err != nil {
		t.Fatal(err)
	}
	if err := new.ImportStore(ctx, "s2", bytes.NewReader(buf.Bytes())); err != nil {
		t.Fatal(err)
	}
	got := filepath.Join(new.Lab.Paths.BackupStoreDir(), "s2")
	for _, p := range paths {
		a, _ := os.ReadFile(filepath.Join(dir, p))
		b, err := os.ReadFile(filepath.Join(got, p))
		if err != nil || !bytes.Equal(a, b) {
			t.Errorf("%s: %q, %v", p, b, err)
		}
		if info, err := os.Stat(filepath.Join(got, p)); err != nil || info.Mode().Perm() != 0o600 {
			t.Errorf("%s: mode %v", p, info.Mode())
		}
	}
	if _, err := os.Stat(filepath.Join(got, incoming)); !os.IsNotExist(err) {
		t.Errorf("the incoming folder stayed: %v", err)
	}
	if after, _ := new.StoreFiles(ctx, "s2"); len(after) != len(files) {
		t.Errorf("listed %d files on the new server, want %d", len(after), len(files))
	}

	// Asked for a lock, a path out of the folder, or another folder.
	for _, bad := range []string{"lab/locks/" + hashed(lock), "../s3/lab/config", "/etc/passwd", "lab/notes.txt"} {
		if err := old.ExportStore(ctx, "s2", []string{bad}, &bytes.Buffer{}); err == nil {
			t.Errorf("exported %s", bad)
		}
	}
	for _, bad := range []string{"guests", "../x", "S2", ""} {
		if _, err := old.StoreFiles(ctx, bad); err == nil {
			t.Errorf("listed the folder %q", bad)
		}
	}
}

func tarOf(t *testing.T, files map[string]string, kind byte) *bytes.Buffer {
	var buf bytes.Buffer
	tw := tar.NewWriter(&buf)
	for name, content := range files {
		if err := tw.WriteHeader(&tar.Header{Typeflag: kind, Name: name, Size: int64(len(content)), Mode: 0o600}); err != nil {
			t.Fatal(err)
		}
		tw.Write([]byte(content))
	}
	tw.Close()
	return &buf
}

// What a store won't take: a file that doesn't match its name, a path
// out of the folder, a lock, or anything but a plain file.
func TestImportStoreRefuses(t *testing.T) {
	ctx := context.Background()
	n := storeNode(t)
	dir := filepath.Join(n.Lab.Paths.BackupStoreDir(), "s2")
	damaged := "lab/index/" + hashed("the real index")
	if err := n.ImportStore(ctx, "s2", tarOf(t, map[string]string{damaged: "something else"}, tar.TypeReg)); err == nil ||
		!strings.Contains(err.Error(), "arrived damaged") {
		t.Errorf("a damaged file: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dir, damaged)); !os.IsNotExist(err) {
		t.Errorf("the damaged file was kept: %v", err)
	}
	for name, kind := range map[string]byte{
		"../s3/lab/config":            tar.TypeReg,
		"lab/locks/" + hashed("lock"): tar.TypeReg,
		"lab/keys/" + hashed("x"):     tar.TypeSymlink,
		"lab/notes.txt":               tar.TypeReg,
	} {
		if err := n.ImportStore(ctx, "s2", tarOf(t, map[string]string{name: "x"}, kind)); err == nil {
			t.Errorf("took %s", name)
		}
	}
	if err := n.ImportStore(ctx, "guests", tarOf(t, nil, tar.TypeReg)); err == nil {
		t.Error("wrote into other labs' folder")
	}
	// A file already there with the same size is left alone.
	key := "a key"
	put(t, dir, "lab/keys/"+hashed(key), key)
	if err := n.ImportStore(ctx, "s2", tarOf(t, map[string]string{"lab/keys/" + hashed(key): "12345"}, tar.TypeReg)); err != nil {
		t.Errorf("a file already there: %v", err)
	}
}

// What a copy carries, in a server's folder (<lab>/…) and another lab's
// (<server>/<lab>/…), and what it never does.
func TestStoreFilePath(t *testing.T) {
	h := hashed("x")
	for p, want := range map[string]bool{
		"lab/config":                     true,
		"s1/lab/config":                  true,
		"lab/keys/" + h:                  true,
		"s1/lab/snapshots/" + h:          true,
		"lab/data/" + h[:2] + "/" + h:    true,
		"s1/lab/data/" + h[:2] + "/" + h: true,
		"lab/data/zz/" + h:               false, // not its hash's folder
		"lab/locks/" + h:                 false,
		"s1/lab/locks/" + h:              false,
		"lab/notes.txt":                  false,
		"config":                         false,
		"a/b/c/config":                   false,
		"../lab/config":                  false,
		"lab/" + incoming + "/" + h:      false,
		"lab/keys/" + h + "/x":           false,
		"lab/other/" + h:                 false,
	} {
		if got := storeFilePath(p); got != want {
			t.Errorf("%s: %v, want %v", p, got, want)
		}
	}
}

// Another lab's folder: copied the same way, and what its Roostack pruned
// at the source since is deleted from the copy.
func TestGuestStoreCopy(t *testing.T) {
	ctx := context.Background()
	old, new := storeNode(t), storeNode(t)
	dir := filepath.Join(old.Lab.Paths.BackupStoreDir(), "guests", "g3")
	idx, pack := "an index", "a pack"
	put(t, dir, "s1/lab/config", "config")
	put(t, dir, "s1/lab/index/"+hashed(idx), idx)
	put(t, dir, "s1/lab/data/"+hashed(pack)[:2]+"/"+hashed(pack), pack)
	files, err := old.StoreFiles(ctx, "guests/g3")
	if err != nil || len(files) != 3 {
		t.Fatalf("listed %v, %v", files, err)
	}
	var paths []string
	for _, f := range files {
		paths = append(paths, f.Path)
	}
	var buf bytes.Buffer
	if err := old.ExportStore(ctx, "guests/g3", paths, &buf); err != nil {
		t.Fatal(err)
	}
	if err := new.ImportStore(ctx, "guests/g3", &buf); err != nil {
		t.Fatal(err)
	}
	if err := new.DeleteStoreFiles(ctx, "guests/g3", []string{"s1/lab/index/" + hashed(idx)}); err != nil {
		t.Fatal(err)
	}
	if got, _ := new.StoreFiles(ctx, "guests/g3"); len(got) != 2 {
		t.Errorf("after deleting: %v", got)
	}
	for _, bad := range [][]string{{"../g4/s1/lab/config"}, {"s1/lab/locks/" + hashed("l")}} {
		if err := new.DeleteStoreFiles(ctx, "guests/g3", bad); err == nil {
			t.Errorf("deleted %v", bad)
		}
	}
	for _, bad := range []string{"guests", "guests/../s2", "guests/x"} {
		if err := new.DeleteStoreFiles(ctx, bad, nil); err == nil {
			t.Errorf("used the folder %q", bad)
		}
	}
}
