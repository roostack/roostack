package manager

import (
	"bytes"
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"slices"
	"strconv"
	"strings"
	"time"

	"roostack.cloud/roostack/internal/activity"
	"roostack.cloud/roostack/internal/backup"
	"roostack.cloud/roostack/internal/destination"
	"roostack.cloud/roostack/internal/generate"
	"roostack.cloud/roostack/internal/instance"
	"roostack.cloud/roostack/internal/kept"
	"roostack.cloud/roostack/internal/node"
	"roostack.cloud/roostack/internal/sleep"
	"roostack.cloud/roostack/internal/state"
	"roostack.cloud/roostack/internal/store"
	"roostack.cloud/roostack/internal/usererr"
	"roostack.cloud/roostack/internal/words"
	"roostack.cloud/roostack/units"
)

// Moving a service to another server by copying its data directly
// (SPEC.md §10.10): copy while it runs, stop it, copy what differs, bring
// its secrets, then switch where it runs. The old server's copy is kept.

// dataDirs is how many data folders a service has on every server
// (node.Local.DataDirs: its services folder and its media folder).
const dataDirs = 2

// MoveInfo describes a possible move, for the move page.
type MoveInfo struct {
	From Server
	// Size is the service's data in bytes (-1 if unknown).
	Size int64
	// ViaBackup: moving through a backup is possible (the old server's
	// backups are set up through Roostack).
	ViaBackup bool
	// Suggested is the way the move page suggests.
	Suggested string
}

// largeData is the size above which moving through a backup is suggested:
// the backup is resumable and only uploads what changed since the last one.
const largeData = 10 * units.GB

// MoveInfo returns where a service runs and how much data it has.
func (m *Manager) MoveInfo(ctx context.Context, name string) (MoveInfo, error) {
	_, in, err := m.installedService(name)
	if err != nil {
		return MoveInfo{}, err
	}
	info := MoveInfo{Size: -1}
	servers, err := m.Servers()
	if err != nil {
		return info, err
	}
	host := in.HostOr(m.Lab.NodeID)
	for _, mc := range servers {
		if mc.ID == host {
			info.From = mc
		}
	}
	if mv := node.Capability(m.node(host), node.Node.Mover); mv != nil {
		if size, err := mv.DataSize(ctx, name); err == nil {
			info.Size = size
		}
	}
	if t, _, ok := m.BackupTargetOf(ctx, host); ok && t.Provider != destination.Setup {
		info.ViaBackup = true
	}
	info.Suggested = MoveCopy
	if info.ViaBackup && info.Size > largeData {
		info.Suggested = MoveBackup
	}
	return info, nil
}

// Ways to move a service.
const (
	MoveCopy   = "copy"   // copy its data directly
	MoveBackup = "backup" // through a fresh backup
)

// MoveService moves a service to another server in the background
// (activity.Move), one of the ways above.
func (m *Manager) MoveService(ctx context.Context, name, to, way string) error {
	if err := m.paused(ctx); err != nil {
		return err
	}
	run, err := m.prepareMove(ctx, name, to, way)
	if err != nil {
		return err
	}
	go run(context.Background())
	return nil
}

// MoveServiceWait moves a service as MoveService does, and waits for the
// move to end (replacing a server moves its services one at a time).
func (m *Manager) MoveServiceWait(ctx context.Context, name, to, way string) error {
	if err := m.paused(ctx); err != nil {
		return err
	}
	run, err := m.prepareMove(ctx, name, to, way)
	if err != nil {
		return err
	}
	return run(ctx)
}

// prepareMove checks a move, and returns what runs it.
func (m *Manager) prepareMove(ctx context.Context, name, to, way string) (func(context.Context) error, error) {
	p, in, err := m.installedService(name)
	if err != nil {
		return nil, err
	}
	from := in.HostOr(m.Lab.NodeID)
	if to == from {
		return nil, usererr.New("%s is already running there.", p.Title)
	}
	if in.Existing != nil {
		return m.prepareExistingMove(ctx, name, to)
	}
	if in.Machine != nil {
		return nil, usererr.New("%s", machineStays)
	}
	if why := m.ssoRequiredProblem(p, to); why != "" {
		return nil, usererr.New("%s", why)
	}
	if err := m.checkArch(ctx, p, cmp.Or(in.Title, p.Title), to); err != nil {
		return nil, err
	}
	src, dst := node.Capability(m.node(from), node.Node.Mover), node.Capability(m.node(to), node.Node.Mover)
	if src == nil || dst == nil {
		return nil, usererr.New("Choose a server in this lab.")
	}
	for _, id := range []string{from, to} {
		if r, ok := m.node(id).(RemoteServer); ok && r.Settings() == nil {
			return nil, usererr.New("Roostack can't reach %s right now.", r.Identity().Name)
		}
	}
	var target store.BackupTarget
	var sync [2]node.DataSyncer // from's and to's
	switch way {
	case MoveCopy:
		for i, id := range []string{from, to} {
			if sync[i] = node.SyncerOf(node.Capability(m.node(id), node.Node.Mover)); sync[i] == nil {
				return nil, usererr.New("%s has an older Roostack, which can't check that a direct copy is complete. "+
					"Update Roostack on it first, or move %s through a backup.", m.serverName(id), p.Title)
			}
		}
	case MoveBackup:
		t, _, ok := m.BackupTargetOf(ctx, from)
		if !ok || t.Provider == destination.Setup || m.node(from).Backups() == nil {
			return nil, usererr.New("%s's backups aren't set up through Roostack yet, so this way isn't available. Copy it directly instead.",
				m.nameOf(from))
		}
		target = t
	default:
		return nil, usererr.New("Choose how to move it.")
	}
	done, err := m.begin(name, p.Title, "being moved to "+m.nameOf(to))
	if err != nil {
		return nil, err
	}
	m.forgetFailedMove(ctx, name)
	m.forgetCutShort(ctx, name)
	act := m.Activity.Start(activity.Move, fmt.Sprintf("Moving %s to %s", p.Title, m.nameOf(to)))
	j := &transferJob{m: m, act: act, name: name, title: p.Title, from: from, to: to, src: src, dst: dst}
	return func(ctx context.Context) error {
		defer done()
		var err error
		if way == MoveBackup {
			err = j.moveViaBackup(ctx, target)
		} else {
			err = j.moveDirectly(ctx, sync[0], sync[1])
		}
		if err != nil {
			m.Log.Error("moving a service", "service", name, "err", err)
		}
		act.Finish(err)
		return err
	}, nil
}

// moveDirectly copies the service's data while it runs, stops it, brings
// what differs since, and finishes the move (node/datasync.go).
func (j *transferJob) moveDirectly(ctx context.Context, src, dst node.DataSyncer) (err error) {
	defer func() { j.startAgainIfFailed(ctx, err) }()
	j.act.Step("Copying %s's data to %s while it keeps running", j.title, j.m.nameOf(j.to))
	for dir := range dataDirs {
		err := pipe(ctx, func(w io.Writer) error { return src.ListFiles(ctx, j.name, dir, w) },
			func(r io.Reader) error { return dst.StartCopy(ctx, j.name, dir, r) })
		if err != nil {
			return err
		}
		err = pipe(ctx, func(w io.Writer) error { return j.src.ExportData(ctx, j.name, dir, time.Time{}, w) },
			func(r io.Reader) error { return j.dst.ImportData(ctx, j.name, dir, r, 0) })
		if err != nil {
			return err
		}
	}
	defer j.holdMaintenance(ctx, 0)()
	if err := j.stop(ctx); err != nil {
		return err
	}
	j.act.Step("Copying what changed since, and checking that nothing is missing")
	for dir := range dataDirs {
		if err := j.copyDifferences(ctx, src, dst, dir); err != nil {
			return err
		}
	}
	return j.finishMove(ctx)
}

// copyDifferences makes the copy of a data folder of the stopped service
// the same as the original, and fails if it still isn't after that.
func (j *transferJob) copyDifferences(ctx context.Context, src, dst node.DataSyncer, dir int) error {
	for try := 0; ; try++ {
		var names bytes.Buffer
		err := pipe(ctx, func(w io.Writer) error { return src.ListFiles(ctx, j.name, dir, w) },
			func(r io.Reader) error { return dst.CompareData(ctx, j.name, dir, r, &names) })
		if err != nil {
			return err
		}
		differ := 0
		var first []string
		err = node.ReadNames(bytes.NewReader(names.Bytes()), func(name string) error {
			if differ++; differ <= 3 {
				first = append(first, strconv.Quote(strings.TrimPrefix(name, "./")))
			}
			return nil
		})
		if err != nil {
			return err
		}
		if differ == 0 {
			return nil
		}
		if try > 0 {
			return fmt.Errorf("%d of %s's files on %s still differ from the ones on %s after copying them again, such as %s",
				differ, j.title, j.m.nameOf(j.to), j.m.nameOf(j.from), words.And(first))
		}
		j.act.Printf("%d files and folders changed", differ)
		err = pipe(ctx, func(w io.Writer) error { return src.ExportFiles(ctx, j.name, dir, &names, w) },
			func(r io.Reader) error { return j.dst.ImportData(ctx, j.name, dir, r, 0) })
		if err != nil {
			return err
		}
	}
}

// ownSecrets keeps only the secrets the service's generated files use. The
// names come from the server it ran on, or from that server's backup, so
// a compromised server could otherwise plant another service's password,
// or one of Roostack's own, wherever the service lands (security review
// of 2026-10-16, M20). Anything else is left out, and said.
func (m *Manager) ownSecrets(act *activity.Log, name string, secrets map[string][]byte) (map[string][]byte, error) {
	p, in, err := m.installedService(name)
	if err != nil {
		return nil, err
	}
	out, err := generate.Service(m.Lab, p, in)
	if err != nil {
		return nil, err
	}
	own := map[string]bool{}
	for _, s := range out.Secrets {
		own[s.Name] = true
	}
	kept := map[string][]byte{}
	for n, v := range secrets {
		if !own[n] {
			m.Log.Warn("left out a secret that isn't the service's own", "service", name, "secret", n)
			act.Printf("Left out the secret %q: it isn't %s's", n, p.Title)
			continue
		}
		kept[n] = v
	}
	return kept, nil
}

// finishMove brings the service's secrets, puts the copied data in place,
// switches where it runs and sets the old copy aside. After a backup, it
// loads its databases from their dumps on the new server, and goes back
// if they don't load.
func (j *transferJob) finishMove(ctx context.Context) error {
	if err := j.bringSecrets(ctx); err != nil {
		return err
	}
	if err := j.commit(ctx); err != nil {
		return err
	}
	j.act.Step("Starting %s on %s", j.title, j.m.nameOf(j.to))
	switched, err := j.switchTo(ctx)
	if err != nil {
		return err
	}
	// It runs on the new server now; its old copy stays put.
	if j.repo != nil {
		j.act.Step("Loading its databases from the backup")
		wait, err := j.loadDumps(ctx, switched)
		if err != nil {
			// Its old copy is still whole: it goes back there (SPEC.md
			// §10.10), or is held stopped here if it can't.
			return j.moveBack(ctx, err)
		}
		if !wait {
			started := time.Now()
			if _, err := j.m.endDumps(j.name, "Starting "+j.title+" on "+j.m.nameOf(j.to)+": its databases are loaded", false); err != nil {
				return err
			}
			if err := j.m.waitApplied(ctx, j.m.node(j.to), j.name, started); err != nil {
				return err
			}
		}
	}
	// Moved again after a move that couldn't go back: no longer held.
	if _, in, err := j.m.installedService(j.name); err == nil && in.Held != nil && in.Held.MovedFrom != "" {
		if _, err := j.m.releaseHold(j.name, "Starting "+j.title+" on "+j.m.nameOf(j.to)+": it's moved"); err != nil {
			j.act.Printf("%v", err)
		}
	}
	j.setAsideOld(ctx)
	j.act.Step("%s is now running on %s", j.title, j.m.nameOf(j.to))
	return nil
}

// waitApplied waits until a server has applied the newest assignment it was
// given, for a change to a service made just before, and returns what went
// wrong for that service: another one that doesn't start there isn't its
// failure. t is when the change was made, for a server on an older Roostack,
// which doesn't say which assignment it applied: its last apply has to have
// finished after t by its own clock.
func (m *Manager) waitApplied(ctx context.Context, n node.Node, service string, t time.Time) error {
	m.mu.Lock()
	unsent := m.assignErr
	m.mu.Unlock()
	if unsent != nil {
		return unsent // no server was given the change
	}
	want := n.Status().Newest
	deadline := time.Now().Add(cmp.Or(m.waits.applyWait, applyWait))
	for time.Now().Before(deadline) {
		st := n.Status()
		applied := !st.Running && st.LastRun.After(t)
		if want > 0 && st.Applied > 0 {
			applied = st.Applied >= want
		}
		if applied {
			return st.ErrFor(service)
		}
		if !sleep.For(ctx, 2*time.Second) {
			return ctx.Err()
		}
	}
	return fmt.Errorf("%s didn't finish applying in time", n.Identity().Name)
}

// applyWait bounds waiting for a server to start a moved service (its
// first start may download images).
const applyWait = 20 * time.Minute

// moveViaBackup moves a service through a fresh backup: the old server
// backs up, the service stops, and the controller streams its folders
// from that snapshot to the new server, which loads its databases from
// their dumps. For large data or slow links: the backup is incremental,
// and the controller reads the repository itself (with the recovery key),
// so no keys are shared between servers.
func (j *transferJob) moveViaBackup(ctx context.Context, target store.BackupTarget) (err error) {
	defer func() { j.startAgainIfFailed(ctx, err) }()
	b := j.m.node(j.from).Backups()
	started := time.Now()
	j.act.Step("Backing up %s on %s (only what changed since the last backup is uploaded)", j.title, j.m.nameOf(j.from))
	run, err := backUpAndWait(ctx, b)
	if err != nil {
		return err
	}
	// Another service's failure doesn't matter here.
	if !run.Covers(j.name) {
		return fmt.Errorf("the backup didn't include all of %s: %s", j.title, run.Error)
	}
	if j.repo, err = j.m.adminRepo(ctx, target); err != nil {
		return err
	}
	// The service's own snapshot from that backup.
	snap, err := j.repo.ServiceSnapshot(ctx, j.name, "")
	if err != nil {
		return err
	}
	if snap.Time.Before(started.Add(-time.Minute)) {
		return fmt.Errorf("the backup at %s didn't include %s", run.Finished.Format(time.Kitchen), j.title)
	}
	j.snap = *snap
	j.act.Printf("Backup %s", snap.Short)
	// Not for long: what changes in the service from the backup until it
	// stops isn't moved.
	defer j.holdMaintenance(ctx, holdAfterBackup)()
	if err := j.stop(ctx); err != nil {
		return err
	}
	j.act.Step("Copying %s's data from the backup to %s", j.title, j.m.nameOf(j.to))
	if err := j.copyFromBackup(ctx); err != nil {
		return err
	}
	return j.finishMove(ctx)
}

// backUpAndWait backs a server up, or takes the backup that's running or
// queued there already, and returns it once it has finished, whether or not
// it worked.
func backUpAndWait(ctx context.Context, b node.Backups) (*store.BackupRun, error) {
	st, err := b.Status(ctx)
	if err != nil {
		return nil, err
	}
	before := st.Last
	if err := b.RunNow(ctx); err != nil && !errors.Is(err, backup.ErrAlreadyQueued) {
		return nil, err
	}
	return waitRun(ctx, b, func(last *store.BackupRun) bool { return last.NewSince(before) })
}

// waitRun waits until no backup is running or queued on a server and its
// last one is the one wanted, and returns that.
func waitRun(ctx context.Context, b node.Backups, wanted func(*store.BackupRun) bool) (*store.BackupRun, error) {
	for {
		st, err := b.Status(ctx)
		if err != nil {
			return nil, err
		}
		if !st.Running && !st.Queued && st.Last != nil && wanted(st.Last) {
			return st.Last, nil
		}
		if !sleep.For(ctx, 5*time.Second) {
			return nil, ctx.Err()
		}
	}
}

// pipe connects a writer function to a reader function. It succeeds only
// if both do, and read took everything write wrote.
func pipe(ctx context.Context, write func(io.Writer) error, read func(io.Reader) error) error {
	pr, pw := io.Pipe()
	sent := make(chan error, 1)
	go func() {
		err := write(pw)
		pw.CloseWithError(err)
		sent <- err
	}()
	err := read(pr)
	// Closed even when read succeeded: one that stopped before the end
	// would otherwise leave write waiting for ever. write then fails, and
	// so does the copy, as some of the data wasn't taken.
	pr.CloseWithError(err)
	werr := <-sent
	if errors.Is(werr, backup.ErrNotInSnapshot) {
		return werr
	}
	if err == nil && errors.Is(werr, io.ErrClosedPipe) {
		werr = fmt.Errorf("the receiving side stopped before the end of the data: %w", werr)
	}
	return errors.Join(werr, err)
}

// switchHost places the service on another server: its routes get ports
// there, and the servers apply the change.
func (m *Manager) switchHost(name, to string) error {
	return m.placeOn(name, to, func(*instance.Instance) {})
}

// placeOn is switchHost, with another change to the instance made at the
// same time. A service that stays on its server keeps its ports.
func (m *Manager) placeOn(name, to string, change func(*instance.Instance)) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	file := state.InstanceFile(m.Lab, name)
	in, err := instance.Load(file)
	if err != nil {
		return err
	}
	reason := "Moving " + name + " to another server"
	if in.HostOr(m.Lab.NodeID) == to && !in.Waiting {
		reason = "Loading " + name + "'s databases from a backup"
	} else {
		// Ports are per server; the new one gives them again.
		for route, r := range in.Routes {
			r.Port = 0
			in.Routes[route] = r
		}
	}
	in.Host = to
	in.Waiting = false // restored, it runs there
	change(in)
	if err := in.Save(file); err != nil {
		return err
	}
	m.startApplyLocked(reason)
	return m.assignErr
}

// KeptCopy is data set aside on one of the lab's servers (SPEC.md §8.4).
type KeptCopy struct {
	kept.Copy
	// Server is where it is, Host where its service runs ("" if it isn't
	// installed any more).
	Server, Host string
	// CanPutBack: it can go back in place of its service's data, there.
	CanPutBack bool
}

// KeptCopies lists the data set aside on a server, newest first.
func (m *Manager) KeptCopies(ctx context.Context, serverID string) ([]KeptCopy, error) {
	mv := node.Capability(m.node(serverID), node.Node.Mover)
	if mv == nil {
		return nil, ErrNotFound
	}
	copies, err := mv.KeptCopies(ctx)
	if err != nil {
		return nil, err
	}
	out := make([]KeptCopy, len(copies))
	for i, c := range copies {
		out[i] = KeptCopy{Copy: c, Server: serverID}
		if _, in, err := m.installedService(c.Service); err == nil {
			out[i].Host = in.HostOr(m.Lab.NodeID)
		}
		out[i].CanPutBack = out[i].Host == serverID && c.Why.CanGoBack()
	}
	return out, nil
}

// PutBackKept puts a copy kept on a server (named by one of its folders)
// back in place of its service's data (node.Local.PutBackKept).
func (m *Manager) PutBackKept(ctx context.Context, serverID, path string) error {
	mv := node.Capability(m.node(serverID), node.Node.Mover)
	if mv == nil {
		return ErrNotFound
	}
	copies, err := mv.KeptCopies(ctx)
	if err != nil {
		return err
	}
	i := slices.IndexFunc(copies, func(c kept.Copy) bool { return slices.Contains(c.Paths, path) })
	if i < 0 {
		return mv.PutBackKept(ctx, path) // which says what's wrong with it
	}
	name := copies[i].Service
	title := name
	if p, _, err := m.installedService(name); err == nil {
		title = p.Title
	}
	done, err := m.begin(name, title, puttingBack)
	if err != nil {
		return err
	}
	if err := mv.PutBackKept(ctx, path); err != nil {
		done()
		return err
	}
	if m.node(serverID).Restores() == nil {
		done()
		return nil
	}
	// One whose databases have to be loaded goes back in the background.
	go func() {
		defer done()
		m.awaitRestore(context.Background(), serverID)
	}()
	return nil
}

// RemoveKept deletes a copy kept on a server, named by one of its
// folders, for good.
func (m *Manager) RemoveKept(ctx context.Context, serverID, path string) error {
	mv := node.Capability(m.node(serverID), node.Node.Mover)
	if mv == nil {
		return ErrNotFound
	}
	if err := mv.RemoveKept(ctx, path); err != nil {
		return err
	}
	// What a failed move copied is gone: so is its note.
	if f, ok := kept.Parse(path); ok && f.Why == kept.FailedMove {
		m.forgetFailedMove(ctx, f.Service)
	}
	return nil
}
