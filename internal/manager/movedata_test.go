package manager

import (
	"context"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
	"testing"
	"time"

	"roostack.cloud/roostack/internal/config"
	"roostack.cloud/roostack/internal/kept"
	"roostack.cloud/roostack/internal/node"
	"roostack.cloud/roostack/internal/usererr"
)

// diskServer is a movingServer whose data is on disk, moved by a real
// node.Local with the real tar and find.
type diskServer struct {
	*movingServer
	local *node.Local
	// afterCopy runs once everything has been copied here the first time,
	// while the service still runs on the other server.
	afterCopy func()
	imports   int
}

func newDisk(t *testing.T, s *movingServer) *diskServer {
	lab := config.Default()
	lab.Paths.ServicesDir, lab.Paths.MediaDir = filepath.Join(t.TempDir(), "services"), filepath.Join(t.TempDir(), "media")
	os.MkdirAll(filepath.Join(lab.Paths.ServicesDir, "forgejo"), 0o755)
	return &diskServer{movingServer: s, local: &node.Local{Lab: lab, Launch: func(ctx context.Context, _ []string, _ string, args ...string) *exec.Cmd {
		return exec.CommandContext(ctx, args[1], args[2:]...) // without podman unshare
	}}}
}

func (d *diskServer) dir(i int) string  { return d.local.DataDirs("forgejo")[i] }
func (d *diskServer) Mover() node.Mover { return d }
func (d *diskServer) ExportData(ctx context.Context, name string, dir int, since time.Time, w io.Writer) error {
	return d.local.ExportData(ctx, name, dir, since, w)
}
func (d *diskServer) ImportData(ctx context.Context, name string, dir int, r io.Reader, strip int) error {
	err := d.local.ImportData(ctx, name, dir, r, strip)
	if d.imports++; d.imports == dataDirs && d.afterCopy != nil {
		d.afterCopy()
	}
	return err
}
func (d *diskServer) CommitData(ctx context.Context, name string, why kept.Why) ([]string, error) {
	return d.local.CommitData(ctx, name, why)
}
func (d *diskServer) ListFiles(ctx context.Context, name string, dir int, w io.Writer) error {
	return d.local.ListFiles(ctx, name, dir, w)
}
func (d *diskServer) StartCopy(ctx context.Context, name string, dir int, r io.Reader) error {
	return d.local.StartCopy(ctx, name, dir, r)
}
func (d *diskServer) CompareData(ctx context.Context, name string, dir int, r io.Reader, w io.Writer) error {
	return d.local.CompareData(ctx, name, dir, r, w)
}
func (d *diskServer) ExportFiles(ctx context.Context, name string, dir int, r io.Reader, w io.Writer) error {
	return d.local.ExportFiles(ctx, name, dir, r, w)
}

// A direct move brings everything there is when the service stops, whatever
// the files' dates say (SPEC.md §10.10).
func TestMoveBringsEverything(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("uses GNU tar and find, as on the servers")
	}
	m, ma, mb := setUpMove(t)
	a, b := newDisk(t, ma), newDisk(t, mb)
	m.Others = func() []RemoteServer { return []RemoteServer{a, b} }
	src := a.dir(0)
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	write := func(p, data string, mod time.Time) {
		t.Helper()
		p = filepath.Join(src, p)
		must(os.MkdirAll(filepath.Dir(p), 0o755))
		must(os.WriteFile(p, []byte(data), 0o644))
		must(os.Chtimes(p, mod, mod))
	}
	old := time.Date(2019, 5, 1, 12, 0, 0, 500, time.UTC)
	write("same", "same", old)
	write("rename-me", "renamed", old)
	write("album/1.jpg", "one", old)
	write("album/deep/2.jpg", "two", old)
	write("gone/3.jpg", "three", old)
	write("a..b", "dots", old)
	write("becomes-folder", "x", old)
	write("becomes-file/x", "x", old)
	write("becomes-link/x", "x", old)
	write("control", "before", old)
	write("mode", "mode", old)
	must(os.Symlink("same", filepath.Join(src, "link")))
	must(os.Symlink("album", filepath.Join(src, "link-becomes-folder")))
	// Left in the staging folder by an earlier attempt.
	must(os.MkdirAll(filepath.Join(b.dir(0)+".incoming", "same"), 0o755))

	odd := "new\nline \\n -T \xff é"
	b.afterCopy = func() {
		write("arrived.jpg", "an old photo", old)
		write(odd, "odd", old)
		must(os.Rename(filepath.Join(src, "rename-me"), filepath.Join(src, "renamed")))
		must(os.Rename(filepath.Join(src, "album"), filepath.Join(src, "holiday")))
		must(os.RemoveAll(filepath.Join(src, "gone")))
		must(os.Remove(filepath.Join(src, "a..b")))
		must(os.Remove(filepath.Join(src, "becomes-folder")))
		write("becomes-folder/y", "y", old)
		must(os.RemoveAll(filepath.Join(src, "becomes-file")))
		write("becomes-file", "y", old)
		must(os.RemoveAll(filepath.Join(src, "becomes-link")))
		must(os.Symlink("same", filepath.Join(src, "becomes-link")))
		must(os.Remove(filepath.Join(src, "link-becomes-folder")))
		write("link-becomes-folder/z", "z", old)
		must(os.Remove(filepath.Join(src, "link")))
		must(os.Symlink("holiday", filepath.Join(src, "link")))
		// Written in place, with the same size and date.
		write("control", "after!", old)
		must(os.Chmod(filepath.Join(src, "mode"), 0o600))
		must(os.Chmod(filepath.Join(src, "holiday"), 0o700))
		must(os.Link(filepath.Join(src, "same"), filepath.Join(src, "hard")))
		must(os.MkdirAll(filepath.Join(src, "empty"), 0o711))
		must(syscall.Mkfifo(filepath.Join(src, "fifo"), 0o600))
		sparse, err := os.Create(filepath.Join(src, "sparse"))
		must(err)
		must(sparse.Truncate(1 << 20))
		sparse.Close()
	}
	must(m.MoveService(context.Background(), "forgejo", "n-0000000003", MoveCopy))
	if l := waitMove(t, m); l.Err != "" {
		t.Fatalf("move: %s\n%s", l.Err, strings.Join(l.Lines, "\n"))
	}
	want, got := tree(t, src), tree(t, b.dir(0))
	for p, w := range want {
		if got[p] != w {
			t.Errorf("%q is %q on the new server, want %q", p, got[p], w)
		}
	}
	for p := range got {
		if _, ok := want[p]; !ok {
			t.Errorf("%q came back", p)
		}
	}
	if got["holiday/deep/2.jpg"] == "" || got[odd] == "" {
		t.Errorf("the test's own files aren't there: %q", got)
	}
	one, _ := os.Stat(filepath.Join(b.dir(0), "same"))
	two, _ := os.Stat(filepath.Join(b.dir(0), "hard"))
	if !os.SameFile(one, two) {
		t.Error("a hard link became a second file")
	}
	if left, _ := filepath.Glob(b.dir(0) + ".*"); len(left) != 1 || !strings.Contains(left[0], ".before-move-") {
		t.Errorf("left beside the data: %v", left)
	}
}

// tree is what's in a folder: each path's kind, mode, time in whole
// seconds, and contents.
func tree(t *testing.T, root string) map[string]string {
	t.Helper()
	out := map[string]string{}
	err := filepath.WalkDir(root, func(p string, _ os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		fi, err := os.Lstat(p)
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(root, p)
		s := fi.Mode().String()
		switch {
		case fi.Mode().IsRegular():
			data, _ := os.ReadFile(p)
			s += " " + string(data)
		case fi.Mode()&os.ModeSymlink != 0:
			to, _ := os.Readlink(p)
			out[rel] = "link to " + to
			return nil
		}
		out[rel] = s + " " + fi.ModTime().UTC().Format(time.DateTime)
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return out
}

// Files that still differ after a second copy stop the move, and the
// service starts again where it was.
func TestMoveStopsWhenIncomplete(t *testing.T) {
	m, a, b := setUpMove(t)
	a.data[0]["photo.jpg"] = file{"jpeg", time.Now()}
	lossy := &lossyServer{movingServer: b}
	m.Others = func() []RemoteServer { return []RemoteServer{a, lossy} }
	if err := m.MoveService(context.Background(), "forgejo", "n-0000000003", MoveCopy); err != nil {
		t.Fatal(err)
	}
	if l := waitMove(t, m); !strings.Contains(l.Err, `still differ from the ones on home after copying them again, such as "photo.jpg"`) {
		t.Errorf("err = %q", l.Err)
	}
	if got := a.log[len(a.log)-1]; got != "start" {
		t.Errorf("home did %v", a.log)
	}
}

// lossyServer drops what it's sent.
type lossyServer struct{ *movingServer }

func (l *lossyServer) Mover() node.Mover { return l }
func (l *lossyServer) ImportData(_ context.Context, _ string, _ int, r io.Reader, _ int) error {
	_, err := io.Copy(io.Discard, r)
	return err
}

// A server on an older Roostack can't compare a copy, so a direct move is
// refused before anything is copied.
func TestMoveNeedsNewerServers(t *testing.T) {
	m, a, b := setUpMove(t)
	m.Others = func() []RemoteServer { return []RemoteServer{a, &olderServer{b}} }
	err := m.MoveService(context.Background(), "forgejo", "n-0000000003", MoveCopy)
	var fe *usererr.Error
	if !errors.As(err, &fe) || !strings.Contains(fe.Msg, "vps has an older Roostack") {
		t.Errorf("err = %v", err)
	}
	if len(a.log) > 0 {
		t.Errorf("home did %v", a.log)
	}
}

type olderServer struct{ *movingServer }

func (o *olderServer) Mover() node.Mover { return olderMover{o.movingServer} }

// olderMover has a Mover's methods and no more.
type olderMover struct{ node.Mover }
