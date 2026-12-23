package node

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"math"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"strconv"
	"strings"
)

// Making a copy of a service's data exact (SPEC.md §10.10). A direct move
// copies the data while the service runs, then stops it and brings only
// what differs. What differs comes from comparing lists, never from a
// time: a photo app gives a new file the date the photo was taken, and two
// servers' clocks differ.
//
//  1. The old server lists its files (ListFiles) and the new one keeps the
//     list (StartCopy); then everything is copied (ExportData, ImportData).
//  2. With the service stopped, the old server lists them again. The new
//     one compares that with the first list and with what it has
//     (CompareData), deletes what the old server no longer has, and
//     answers with what to send again (ExportFiles, ImportData).
//  3. Comparing once more has to find nothing.
//
// The first list is what catches a file written twice within a second,
// once on each side of its copy: its size and time look right on the new
// server, but its change time (ctime) on the old one isn't what it was.

// DataSyncer is a server that can compare a copy of a service's data with
// the original (SyncerOf). It's apart from Mover because a server from
// before 2026-12-24 can't.
type DataSyncer interface {
	// ListFiles writes a list of everything in a data folder (dir, an index
	// into DataDirs), the folder itself included.
	ListFiles(ctx context.Context, service string, dir int, w io.Writer) error
	// StartCopy empties the staging folder of what an earlier attempt left,
	// and keeps the original's list from before the first copy.
	StartCopy(ctx context.Context, service string, dir int, list io.Reader) error
	// CompareData compares the staging folder with the original's list,
	// deletes from it what the original doesn't have, and writes the names
	// of what to send again (nameList). The list replaces StartCopy's.
	CompareData(ctx context.Context, service string, dir int, list io.Reader, names io.Writer) error
	// ExportFiles writes the files and folders in names, and nothing inside
	// those folders that isn't named, as a tar stream.
	ExportFiles(ctx context.Context, service string, dir int, names io.Reader, w io.Writer) error
}

var (
	_ DataSyncer = (*Local)(nil)
	_ DataSyncer = remoteSync{}
)

// SyncerOf is a server's DataSyncer, or nil if it can't compare copies: its
// Roostack is from before 2026-12-24, or it can't be reached.
func SyncerOf(m Mover) DataSyncer {
	if r, ok := m.(*Remote); ok {
		if st, err := r.wireStatus(); err != nil || !st.Syncs {
			return nil
		}
		return remoteSync{r}
	}
	d, _ := m.(DataSyncer)
	return d
}

// A list has three strings for each file, each ending in a NUL, since a
// name can have anything else in it: what it is (fileAttrs), its path in
// the folder ("" for the folder itself), and where it points if it's a
// symbolic link. listEnd follows the last, so a list cut short is noticed.
const (
	listFormat = `%y %m %U %G %s %T@ %C@\0%P\0%l\0`
	listEnd    = "end"
)

// listFile is where StartCopy keeps the original's list, beside the
// staging folder.
const listFile = staging + "-list"

// dataFile is a file, folder or link in a list.
type dataFile struct {
	path, target string
	kind         byte // find's %y: f, d, l, p…
	mode         uint32
	uid, gid     uint32
	size, mtime  int64 // mtime in whole seconds, all that tar keeps
	// sum is of all the list says about it, its times in full included.
	sum [sha256.Size]byte
}

// listed runs find on a folder and passes its output on. The folder may be
// a symbolic link to where the data is (-H); links in it aren't followed.
func (n *Local) listed(ctx context.Context, d string, w io.Writer) error {
	if _, err := os.Stat(d); err == nil {
		cmd := n.unshare(ctx, "find", "-H", d, "-ignore_readdir_race", "-printf", listFormat)
		var stderr bytes.Buffer
		cmd.Stdout, cmd.Stderr = w, &stderr
		if err := cmd.Run(); err != nil {
			return fmt.Errorf("listing %s: %w: %s", d, err, strings.TrimSpace(stderr.String()))
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	_, err := io.WriteString(w, listEnd+"\x00")
	return err
}

func (n *Local) ListFiles(ctx context.Context, service string, dir int, w io.Writer) error {
	d, err := n.dataDir(service, dir)
	if err != nil {
		return err
	}
	return n.listed(ctx, d, w)
}

// readList reads a list to its end, calling each for every file but
// sockets, which tar leaves out: the app makes its own again.
func readList(r io.Reader, each func(dataFile) error) error {
	br := bufio.NewReaderSize(r, 1<<16)
	next := func() (string, error) {
		s, err := br.ReadString(0)
		if errors.Is(err, io.EOF) {
			return "", errors.New("the list of files was cut short")
		}
		return strings.TrimSuffix(s, "\x00"), err
	}
	for {
		attrs, err := next()
		if err != nil {
			return err
		}
		if attrs == listEnd {
			if _, err := br.ReadByte(); !errors.Is(err, io.EOF) {
				return errors.New("the list of files goes on after its end")
			}
			return nil
		}
		f, err := parseAttrs(attrs)
		if err != nil {
			return err
		}
		if f.path, err = next(); err != nil {
			return err
		}
		if f.target, err = next(); err != nil {
			return err
		}
		if !insideName(f.path) {
			return fmt.Errorf("the list has a file named %q, which would be outside the folder", f.path)
		}
		f.sum = sha256.Sum256([]byte(attrs + "\x00" + f.target))
		if f.kind == 's' {
			continue
		}
		if err := each(f); err != nil {
			return err
		}
	}
}

// parseAttrs reads what a list says a file is.
func parseAttrs(s string) (dataFile, error) {
	bad := fmt.Errorf("the list of files has %q, which Roostack can't read", s)
	p := strings.Fields(s)
	if len(p) != 7 || len(p[0]) != 1 {
		return dataFile{}, bad
	}
	mode, err1 := strconv.ParseUint(p[1], 8, 32)
	uid, err2 := strconv.ParseUint(p[2], 10, 32)
	gid, err3 := strconv.ParseUint(p[3], 10, 32)
	size, err4 := strconv.ParseInt(p[4], 10, 64)
	mtime, err5 := wholeSeconds(p[5])
	if errors.Join(err1, err2, err3, err4, err5) != nil {
		return dataFile{}, bad
	}
	return dataFile{kind: p[0][0], mode: uint32(mode), uid: uint32(uid), gid: uint32(gid), size: size, mtime: mtime}, nil
}

// wholeSeconds is a time from find (seconds, with a fraction) rounded down,
// as tar rounds it.
func wholeSeconds(s string) (int64, error) {
	whole, frac, _ := strings.Cut(s, ".")
	v, err := strconv.ParseInt(whole, 10, 64)
	if err != nil {
		return 0, err
	}
	if strings.HasPrefix(whole, "-") && strings.Trim(frac, "0") != "" {
		if v == math.MinInt64 {
			return 0, errors.New("out of range")
		}
		v--
	}
	return v, nil
}

// insideName reports whether a path from another server stays inside the
// folder it's relative to ("" is the folder itself).
func insideName(p string) bool {
	return p == "" || (path.Clean("/"+p) == "/"+p && !strings.Contains(p, "\x00"))
}

// sameData reports whether the copy c of f needs nothing sent again, as far
// as a copy shows. A folder's size and time say nothing about what's in it.
func sameData(f, c dataFile) bool {
	if f.kind != c.kind || f.uid != c.uid || f.gid != c.gid {
		return false
	}
	switch f.kind {
	case 'l':
		return f.target == c.target
	case 'd':
		return f.mode == c.mode
	}
	return f.mode == c.mode && f.size == c.size && f.mtime == c.mtime
}

func (n *Local) StartCopy(ctx context.Context, service string, dir int, list io.Reader) error {
	d, err := n.dataDir(service, dir)
	if err != nil {
		return err
	}
	if err := n.PruneData(ctx, service, dir, nil); err != nil {
		return err
	}
	return keepList(d+listFile, list, func(dataFile) error { return nil })
}

// keepList reads a list as readList does, and keeps it at path once it has
// been read to its end.
func keepList(path string, list io.Reader, each func(dataFile) error) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o750); err != nil {
		return err
	}
	tmp, err := os.OpenFile(path+".new", os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name()) // renamed, once it's whole
	w := bufio.NewWriterSize(tmp, 1<<16)
	if err = readList(io.TeeReader(list, w), each); err == nil {
		err = w.Flush()
	}
	if err := errors.Join(err, tmp.Close()); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), path)
}

func (n *Local) CompareData(ctx context.Context, service string, dir int, list io.Reader, names io.Writer) error {
	d, err := n.dataDir(service, dir)
	if err != nil {
		return err
	}
	// Each file as it was listed before the first copy.
	before := map[string][sha256.Size]byte{}
	kept, err := os.Open(d + listFile)
	if err != nil {
		return fmt.Errorf("the list from before the first copy: %w", err)
	}
	err = readList(kept, func(f dataFile) error { before[f.path] = f.sum; return nil })
	kept.Close()
	if err != nil {
		return err
	}
	// The original now, in find's order: a folder before what's in it.
	type wanted struct {
		dataFile
		have, send bool
	}
	var files []wanted
	index := map[string]int{}
	err = keepList(d+listFile, list, func(f dataFile) error {
		if _, twice := index[f.path]; twice {
			return fmt.Errorf("the list has %q twice", f.path)
		}
		index[f.path] = len(files)
		files = append(files, wanted{dataFile: f, send: before[f.path] != f.sum})
		return nil
	})
	if err != nil {
		return err
	}
	clear(before)
	// touched marks the folder above a path to be sent again: changing what's
	// in it changed its time on this server.
	touched := func(p string) {
		if p == "" {
			return
		}
		if i, ok := index[strings.TrimPrefix(path.Dir("/"+p), "/")]; ok {
			files[i].send = true
		}
	}
	var extra []string
	err = n.eachFile(ctx, d+staging, func(c dataFile) error {
		i, ok := index[c.path]
		switch {
		case ok && files[i].kind == c.kind:
			files[i].have = true
			files[i].send = files[i].send || !sameData(files[i].dataFile, c)
		case c.path == "" && len(files) == 0: // no such folder there: it stays empty
		case c.path == "":
			return fmt.Errorf("%s isn't a folder where it's copied from", d)
		default: // gone, or a folder where there was a file
			extra = append(extra, c.path)
			touched(c.path)
		}
		return nil
	})
	if err != nil {
		return err
	}
	if err := n.removeStaged(ctx, d+staging, extra); err != nil {
		return err
	}
	for i := range files {
		if !files[i].have {
			files[i].send = true
		}
		if files[i].send && files[i].kind != 'd' || !files[i].have {
			touched(files[i].path)
		}
	}
	w := bufio.NewWriterSize(names, 1<<16)
	for _, f := range files {
		if f.send {
			w.WriteString("./" + f.path + "\x00") // Flush says if it failed
		}
	}
	w.WriteString("\x00")
	return w.Flush()
}

// eachFile lists a folder on this server.
func (n *Local) eachFile(ctx context.Context, d string, each func(dataFile) error) error {
	pr, pw := io.Pipe()
	done := make(chan error, 1)
	go func() {
		err := n.listed(ctx, d, pw)
		pw.CloseWithError(err)
		done <- err
	}()
	err := readList(pr, each)
	pr.CloseWithError(err)
	if lerr := <-done; lerr != nil && !errors.Is(lerr, io.ErrClosedPipe) && err == nil {
		return lerr
	}
	return err
}

// removeStaged deletes paths, from a listing of the folder in, inside it.
func (n *Local) removeStaged(ctx context.Context, in string, paths []string) error {
	if len(paths) == 0 {
		return nil
	}
	cmd := n.unshare(ctx, "sh", "-c", `cd "$1" && xargs -0 rm -rf --`, "sh", in)
	cmd.Stdin = strings.NewReader(strings.Join(paths, "\x00"))
	if out, err := cmd.CombinedOutput(); err != nil {
		return fmt.Errorf("removing deleted files: %w: %s", err, out)
	}
	return nil
}

// ReadNames reads CompareData's answer: each name ends in a NUL, and an
// empty one ends them all, so an answer cut short is noticed.
func ReadNames(r io.Reader, each func(name string) error) error {
	br := bufio.NewReaderSize(r, 1<<16)
	for {
		s, err := br.ReadString(0)
		if errors.Is(err, io.EOF) {
			return errors.New("the names of the files to send were cut short")
		}
		if err != nil {
			return err
		}
		if s == "\x00" {
			if _, err := br.ReadByte(); !errors.Is(err, io.EOF) {
				return errors.New("the names of the files to send go on after their end")
			}
			return nil
		}
		if err := each(strings.TrimSuffix(s, "\x00")); err != nil {
			return err
		}
	}
}

// ExportFiles sends only names this server's own listing has, so that the
// other server can't ask for something outside the folder, or behind a
// symbolic link in it.
func (n *Local) ExportFiles(ctx context.Context, service string, dir int, names io.Reader, w io.Writer) error {
	d, err := n.dataDir(service, dir)
	if err != nil {
		return err
	}
	have := map[string]bool{}
	if err := n.eachFile(ctx, d, func(f dataFile) error { have["./"+f.path] = true; return nil }); err != nil {
		return err
	}
	var send bytes.Buffer
	err = ReadNames(names, func(name string) error {
		if !have[name] {
			return fmt.Errorf("%s has no %q to send", d, name)
		}
		send.WriteString(name + "\x00")
		return nil
	})
	if err != nil {
		return err
	}
	if send.Len() == 0 {
		return writeEmptyTar(w)
	}
	return n.tar(ctx, d, w, &send, false, "--no-recursion", "--null", "--no-unquote", "-T", "-")
}

// tar writes a tar stream of what's in the folder d, as args say. live:
// the service is running, so its files may change or go while they're read,
// which GNU tar counts as a small failure (exit status 1).
func (n *Local) tar(ctx context.Context, d string, w io.Writer, stdin io.Reader, live bool, args ...string) error {
	cmd := n.unshare(ctx, append([]string{"tar", "-C", d, "-cf", "-", "--numeric-owner"}, args...)...)
	var stderr bytes.Buffer
	cmd.Stdin, cmd.Stdout, cmd.Stderr = stdin, w, &stderr
	err := cmd.Run()
	var exit *exec.ExitError
	if live && errors.As(err, &exit) && exit.ExitCode() == 1 && strings.Contains(stderr.String(), "tar: ") {
		return nil // CompareData finds what changed
	}
	if err != nil {
		return fmt.Errorf("reading %s: %w: %s", d, err, strings.TrimSpace(stderr.String()))
	}
	return nil
}
