package machine

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"syscall"
	"time"

	"roostack.cloud/roostack/internal/agent"
	"roostack.cloud/roostack/units"
)

// ErrNotSetUp is a machine with no disk yet: Home Assistant OS is still
// downloading.
var ErrNotSetUp = errors.New("Home Assistant hasn't been set up yet, so there's nothing to back up")

// CopyDir is where Backup's copies go, in the machine's folder.
func CopyDir(dir string) string { return filepath.Join(dir, agent.MachineCopyDir) }

// spare is what has to stay free on the server while a copy is made.
const spare = 2 << 30

// Backup copies the machine's disk and firmware settings to CopyDir, for a
// backup, while Home Assistant carries on running. Home Assistant is asked
// to pause writing (its own databases and its apps' too) for the moment
// the copy starts at; QEMU then copies the disk as it was then, whatever
// changes meanwhile. logf says how it went, for the backup's log.
//
// The copy is a qcow2 like the disk itself, so a restore only moves it
// into place (Restore).
func Backup(ctx context.Context, dir string, logf func(format string, args ...any)) (err error) {
	disk := filepath.Join(dir, agent.MachineDisk)
	size := takes(disk)
	if size == 0 {
		return ErrNotSetUp
	}
	if err := DeleteCopy(dir); err != nil {
		return err
	}
	if have, err := free(dir); err != nil {
		return err
	} else if have < size+spare {
		return fmt.Errorf("a copy of Home Assistant's disk needs %s free on this server for a while, and there's %s",
			units.Bytes(size+spare), units.Bytes(have))
	}
	to := CopyDir(dir)
	if err := openDir(to); err != nil {
		return err
	}
	defer func() {
		if err != nil {
			DeleteCopy(dir)
		}
	}()
	release, stopped, err := lock(dir)
	if err != nil {
		return err
	}
	if stopped {
		defer release()
		logf("Home Assistant isn't running, so its disk is being copied as it is")
		if err := copySparse(ctx, disk, filepath.Join(to, agent.MachineDisk)); err != nil {
			return err
		}
	} else if err := liveCopy(ctx, dir, logf); err != nil {
		return err
	}
	return copySparse(ctx, filepath.Join(dir, agent.MachineVars), filepath.Join(to, agent.MachineVars))
}

// DeleteCopy deletes Backup's copies once they've been uploaded: they take
// as much space as the disk.
func DeleteCopy(dir string) error { return os.RemoveAll(CopyDir(dir)) }

// Restore puts a backup's copies in place of the machine's disk, which
// must not be running. With no copy of the disk there, the backup is from
// before Home Assistant was set up, and it's an error. The disk is last, so
// that one cut short can be run again.
func Restore(dir string) error {
	for _, name := range []string{agent.MachineDisk, agent.MachineVars} {
		from := filepath.Join(CopyDir(dir), name)
		fi, err := os.Lstat(from)
		if errors.Is(err, fs.ErrNotExist) && name == agent.MachineVars {
			// Put in place already, by a restore that was cut short.
			_, err = os.Lstat(filepath.Join(dir, name))
			if err == nil {
				continue
			}
		}
		if err != nil {
			return fmt.Errorf("the backup has no copy of Home Assistant's %s: %w", name, err)
		}
		if !fi.Mode().IsRegular() {
			return fmt.Errorf("the backup's %s isn't a file", name)
		}
	}
	for _, name := range []string{agent.MachineVars, agent.MachineDisk} {
		err := os.Rename(filepath.Join(CopyDir(dir), name), filepath.Join(dir, name))
		if err != nil && !(name == agent.MachineVars && errors.Is(err, fs.ErrNotExist)) {
			return err
		}
	}
	return DeleteCopy(dir)
}

// openDir makes a folder that QEMU, another user, can write in. Only the
// roostack user can get to it (agent.MachineRoot).
func openDir(dir string) error {
	if err := os.MkdirAll(dir, 0o750); err != nil {
		return err
	}
	return os.Chmod(dir, 0o777)
}

// Names of a backup's parts in QEMU.
const (
	backupJob  = "roostack-backup"
	backupFile = "roostack-copy-file"
	backupCopy = "roostack-copy"
)

// liveCopy has QEMU copy the disk of a machine that's running.
func liveCopy(ctx context.Context, dir string, logf func(string, ...any)) (err error) {
	q, err := dialQMP(ctx, filepath.Join(dir, agent.MachineBackupQMP))
	if err != nil {
		return fmt.Errorf("asking the virtual machine for a copy of its disk: %w", err)
	}
	defer q.Close()
	// What an earlier backup that was cut short left.
	forget := func(ctx context.Context) {
		q.call(ctx, "job-cancel", map[string]any{"id": backupJob}, nil)
		waitJob(ctx, q, nil)
		q.call(ctx, "blockdev-del", map[string]any{"node-name": backupCopy}, nil)
		q.call(ctx, "blockdev-del", map[string]any{"node-name": backupFile}, nil)
	}
	forget(ctx)
	defer func() {
		ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), time.Minute)
		defer cancel()
		forget(ctx)
	}()

	size, err := diskSize(ctx, q)
	if err != nil {
		return err
	}
	file := filepath.Join(CopyDir(dir), agent.MachineDisk)
	f, err := os.OpenFile(file, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o666)
	if err != nil {
		return err
	}
	f.Close()
	if err := os.Chmod(file, 0o666); err != nil {
		return err
	}
	for _, step := range []struct {
		command string
		args    any
	}{
		{"blockdev-add", map[string]any{"driver": "file", "node-name": backupFile, "filename": file}},
		{"blockdev-create", map[string]any{"job-id": backupJob, "options": map[string]any{"driver": "qcow2", "file": backupFile, "size": size}}},
		{"", nil},
		{"blockdev-add", map[string]any{"driver": "qcow2", "node-name": backupCopy, "file": backupFile, "discard": "unmap", "detect-zeroes": "unmap"}},
	} {
		if step.command == "" {
			err = waitJob(ctx, q, nil)
		} else {
			err = q.call(ctx, step.command, step.args, nil)
		}
		if err != nil {
			return fmt.Errorf("preparing a copy of the virtual machine's disk: %w", err)
		}
	}
	thaw := freeze(ctx, dir, logf)
	err = q.call(ctx, "blockdev-backup", map[string]any{"job-id": backupJob, "device": "disk", "target": backupCopy, "sync": "full",
		"auto-dismiss": false,
		// One piece at a time, so the copy is laid out in the disk's own
		// order every night, and restic finds what it has already. QEMU's
		// usual 64 at once land in any order, and each night's copy was all
		// new to restic (ASSUMPTIONS ES5).
		"x-perf": map[string]any{"max-workers": 1}}, nil)
	thaw()
	if err != nil {
		return fmt.Errorf("copying the virtual machine's disk: %w", err)
	}
	last := time.Now()
	if err := waitJob(ctx, q, func(percent int) {
		if time.Since(last) > 20*time.Second {
			last = time.Now()
			logf("%3d%% copied", percent)
		}
	}); err != nil {
		return fmt.Errorf("copying the virtual machine's disk: %w", err)
	}
	return nil
}

// How long Home Assistant is asked to pause, and how often. It refuses
// while it's starting, as after an update of its own. Replaced by tests.
var (
	freezeFor   = 2 * time.Minute
	freezeEvery = 5 * time.Second
)

// freeze has the system in the machine finish writing and pause, so the
// copy is of files that are whole. The function it returns has it write
// again, and must be called whatever happens. If it won't pause within
// freezeFor, it's asked only to save what it has written, and the copy is
// as after a power cut then, which its file system and databases are made
// for: without that, files written in the last seconds would be empty in
// the copy, and Home Assistant might not start from it (ASSUMPTIONS ES5).
// The log says so.
func freeze(ctx context.Context, dir string, logf func(string, ...any)) (thaw func()) {
	socket := filepath.Join(dir, agent.MachineGuest)
	var g *conn
	var err error
	for end, asked := time.Now().Add(freezeFor), false; ; asked = true {
		if g, err = dialGuest(ctx, socket); err == nil {
			if err = g.callFor(ctx, time.Minute, "guest-fsfreeze-freeze", nil, nil); err == nil {
				break
			}
		}
		if ctx.Err() != nil || time.Now().Add(freezeEvery).After(end) {
			break
		}
		if !asked {
			logf("Home Assistant isn't ready to pause writing, so it's being asked again for up to %v", freezeFor)
		}
		if g != nil {
			// It may have paused in part, and is asked afresh.
			g.callFor(ctx, time.Minute, "guest-fsfreeze-thaw", nil, nil)
			g.Close()
			g = nil
		}
		select {
		case <-ctx.Done():
		case <-time.After(freezeEvery):
		}
	}
	if err != nil {
		saved := false
		if g != nil {
			_, serr := guestRun(ctx, g, "/usr/bin/sync")
			saved = serr == nil
		}
		if saved {
			logf("Home Assistant couldn't be asked to pause writing, so it saved what it had written, and this copy is as if its power had been cut then: %v", err)
		} else {
			logf("Home Assistant couldn't be asked to pause writing, so this copy is as if its power had been cut: %v", err)
		}
	}
	if g == nil {
		return func() {}
	}
	return func() {
		// Even if the backup was cancelled, and more than once if need be:
		// Home Assistant can't save anything until it has worked.
		ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Minute)
		defer cancel()
		for {
			if g != nil {
				// It answers once Home Assistant's apps have started again,
				// which can take half a minute, though writing carries on at
				// once. An error doesn't mean it's still paused (the
				// prototype).
				err := g.callFor(ctx, 90*time.Second, "guest-fsfreeze-thaw", nil, nil)
				g.Close()
				if err == nil {
					return
				}
			}
			if g, _ = dialGuest(ctx, socket); g != nil {
				var st string
				if g.call(ctx, "guest-fsfreeze-status", nil, &st) == nil && st == "thawed" {
					g.Close()
					return
				}
			}
			select {
			case <-ctx.Done():
				logf("Home Assistant may still be paused: restart it if it isn't answering")
				return
			case <-time.After(time.Second):
			}
		}
	}
}

// diskSize is how big the machine takes its disk to be.
func diskSize(ctx context.Context, q *conn) (int64, error) {
	var blocks []struct {
		Device   string
		Inserted struct {
			Image struct {
				Size int64 `json:"virtual-size"`
			}
		}
	}
	if err := q.call(ctx, "query-block", nil, &blocks); err != nil {
		return 0, err
	}
	for _, b := range blocks {
		if b.Device == "disk" && b.Inserted.Image.Size > 0 {
			return b.Inserted.Image.Size, nil
		}
	}
	return 0, errors.New("the virtual machine has no disk")
}

// waitJob waits for QEMU's backup job, if there is one, and says how it
// ended.
func waitJob(ctx context.Context, q *conn, progress func(percent int)) error {
	for {
		var jobs []struct {
			ID, Status, Error string
			Current           int64 `json:"current-progress"`
			Total             int64 `json:"total-progress"`
		}
		if err := q.call(ctx, "query-jobs", nil, &jobs); err != nil {
			return err
		}
		running := false
		for _, j := range jobs {
			if j.ID != backupJob {
				continue
			}
			if j.Status == "concluded" {
				q.call(ctx, "job-dismiss", map[string]any{"id": backupJob}, nil)
				if j.Error != "" {
					return errors.New(j.Error)
				}
				return nil
			}
			running = true
			if progress != nil && j.Total > 0 {
				progress(int(j.Current * 100 / j.Total))
			}
		}
		if !running {
			return nil
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(300 * time.Millisecond):
		}
	}
}

// Where a file's next data and next hole are (lseek(2)), for copying it
// without filling its holes in.
const (
	seekData = 3
	seekHole = 4
)

// copySparse copies a file, leaving its holes as holes.
func copySparse(ctx context.Context, from, to string) error {
	in, err := os.OpenFile(from, os.O_RDONLY|syscall.O_NOFOLLOW, 0)
	if errors.Is(err, fs.ErrNotExist) {
		return ErrNotSetUp
	}
	if err != nil {
		return err
	}
	defer in.Close()
	fi, err := in.Stat()
	if err != nil {
		return err
	}
	if !fi.Mode().IsRegular() {
		return fmt.Errorf("%s isn't a file", from)
	}
	out, err := os.OpenFile(to, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o666)
	if err != nil {
		return err
	}
	defer out.Close()
	if err := out.Chmod(0o666); err != nil {
		return err
	}
	for at := int64(0); at < fi.Size(); {
		start, err := in.Seek(at, seekData)
		if errors.Is(err, syscall.ENXIO) {
			break // only a hole is left
		}
		if err != nil {
			return err
		}
		end, err := in.Seek(start, seekHole)
		if err != nil {
			return err
		}
		if _, err := in.Seek(start, io.SeekStart); err != nil {
			return err
		}
		if _, err := out.Seek(start, io.SeekStart); err != nil {
			return err
		}
		if _, err := io.Copy(out, &reader{ctx, io.LimitReader(in, end-start)}); err != nil {
			return err
		}
		at = end
	}
	if err := out.Truncate(fi.Size()); err != nil {
		return err
	}
	return out.Close()
}

// reader stops reading when its context ends.
type reader struct {
	ctx context.Context
	r   io.Reader
}

func (r *reader) Read(p []byte) (int, error) {
	if err := r.ctx.Err(); err != nil {
		return 0, err
	}
	return r.r.Read(p)
}
