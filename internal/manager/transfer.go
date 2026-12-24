package manager

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"slices"
	"strconv"
	"strings"
	"time"

	"roostack.cloud/roostack/internal/activity"
	"roostack.cloud/roostack/internal/backup"
	"roostack.cloud/roostack/internal/fsutil"
	"roostack.cloud/roostack/internal/instance"
	"roostack.cloud/roostack/internal/kept"
	"roostack.cloud/roostack/internal/node"
	"roostack.cloud/roostack/internal/parked"
)

// One service's data going to a server (SPEC.md §10.10): a move, copying
// its data directly or through a fresh backup (move.go), and a restore
// from any of the lab's backups, onto its own server or another
// (restore.go), which is also how a gone server's services come back
// (lost.go). Each stops the service where it runs, brings its data and
// secrets, puts them in place, switches where it runs and sets the old
// copy aside. A failure after it stopped starts it again where it ran;
// what happens when its databases don't load differs (hold.go).

// transferJob is one move or restore of a service, run by the controller.
type transferJob struct {
	m   *Manager
	act *activity.Log
	// title is the service's, for the log.
	name, title string
	// from is the server the service runs on now, to the one it goes to
	// (the same for a restore in place).
	from, to string
	// src is from's side (nil if from can't be reached: then a restore
	// goes ahead without stopping it there), dst to's.
	src, dst node.Mover
	// restore: from a backup the Owner chose, with the secrets saved in
	// it (else a move, with the secrets from's side has).
	restore bool
	// From a backup (a restore, or a move through a backup): its
	// repository and the service's snapshot, whose databases' dumps are
	// loaded once its files are in place. where says where it is, for the
	// log; backupID is a restore's backup, for restoring it again.
	repo            *backup.Repo
	snap            backup.Snapshot
	where, backupID string

	// stopped: the service is stopped on from, so a failure starts it
	// there again. parker keeps it stopped there (nil: that server's
	// Roostack is too old to, so an apply there may start it).
	stopped bool
	parker  node.Parker
	// kept is where the data to had before went (CommitData).
	kept []string
}

// startAgainIfFailed starts the service again where it ran if the job
// failed (err) after stopping it there, and notes a failed move for Needs
// attention. Deferred by each flow.
func (j *transferJob) startAgainIfFailed(ctx context.Context, err error) {
	if err == nil {
		return
	}
	ctx = context.WithoutCancel(ctx)
	if !j.stopped {
		j.noteFailedMove(ctx)
		return
	}
	j.act.Step("Starting %s again%s", j.title, j.m.onServer(j.from))
	if j.parker == nil {
		if serr := j.src.StartService(ctx, j.name); serr != nil {
			j.act.Printf("%v", serr)
			return
		}
		j.noteFailedMove(ctx)
		return
	}
	if serr := j.parker.Unpark(ctx, j.name, true); serr != nil {
		// WatchStopped notes it once it has (saveCutShort).
		j.act.Printf("%v", serr)
		j.act.Printf("Roostack will try again every minute until %s has started.", j.title)
		return
	}
	j.noteFailedMove(ctx)
}

// noteFailedMove remembers a move that failed with the service running
// where it was, as before.
func (j *transferJob) noteFailedMove(ctx context.Context) {
	if j.restore || j.m.Settings == nil {
		return
	}
	if _, in, err := j.m.installedService(j.name); err != nil || in.HostOr(j.m.Lab.NodeID) != j.from || in.Held != nil {
		return
	}
	j.m.Settings.SetSetting(ctx, failedMoveKey(j.name), j.to+" "+strconv.FormatInt(time.Now().Unix(), 10))
}

// holdAfterBackup is how long a move waits for the servers' other
// maintenance between its backup and stopping the service.
const holdAfterBackup = 2 * time.Minute

// holdMaintenance keeps maintenance waiting on the servers the job is
// between, and on the controller, from just before the service stops until
// the job ends (Manager.holdMaintenance).
func (j *transferJob) holdMaintenance(ctx context.Context, limit time.Duration) (release func()) {
	title := "Moving " + j.title
	if j.restore {
		title = "Restoring " + j.title
	}
	return j.m.holdMaintenance(ctx, j.act, title, limit, j.from, j.to)
}

// stop stops the service where it runs, and keeps it stopped, whatever
// else happens there, until the job has ended (internal/parked).
func (j *transferJob) stop(ctx context.Context) error {
	j.act.Step("Stopping %s%s", j.title, j.m.onServer(j.from))
	// Set first: after an error, it may be stopped all the same.
	j.stopped = true
	if j.parker = node.ParkerOf(j.src); j.parker == nil {
		return j.src.StopService(ctx, j.name)
	}
	p := parked.Service{Service: j.name, Kind: parked.Move, Backup: j.backup(), Taken: j.snap.Time}
	if j.restore {
		p.Kind = parked.Restore
	}
	return j.parker.Park(ctx, p)
}

// backup is the backup the data comes from, for restoring it again ("" for
// a direct move).
func (j *transferJob) backup() string {
	if j.backupID == "" && j.repo != nil {
		return "backup:" + j.from + "@" + j.snap.ID
	}
	return j.backupID
}

// copyFromBackup streams the service's folders from the snapshot into
// to's staging folders, each emptied first of anything an earlier attempt
// left. A folder the snapshot doesn't have (e.g. no media folder) is
// skipped.
func (j *transferJob) copyFromBackup(ctx context.Context) error {
	for dir, path := range j.m.Lab.Paths.ServiceDataDirs(j.name) {
		if !slices.ContainsFunc(j.snap.Paths, func(p string) bool { return fsutil.Within(p, path) }) {
			continue
		}
		if err := j.dst.PruneData(ctx, j.name, dir, nil); err != nil {
			return err
		}
		strip := len(strings.Split(strings.Trim(path, "/"), "/"))
		err := pipe(ctx, func(w io.Writer) error { return j.repo.Dump(ctx, j.snap.ID, path, w) },
			func(r io.Reader) error { return j.dst.ImportData(ctx, j.name, dir, r, strip) })
		if err != nil && !errors.Is(err, backup.ErrNotInSnapshot) {
			return err
		}
	}
	return nil
}

// bringSecrets puts the service's own secrets on to: a restore's from the
// backup (or, if it has none, those from has), a move's from from.
func (j *transferJob) bringSecrets(ctx context.Context) error {
	var secrets map[string][]byte
	var err error
	if j.restore {
		j.act.Step("Putting its secrets in place (e.g. database passwords)")
		secrets, err = j.backedUpSecrets(ctx)
		if err != nil && j.src != nil {
			j.act.Printf("%v; using the ones %s has", err, j.m.serverName(j.from))
			secrets, err = j.src.ExportSecrets(ctx, j.name)
		}
	} else {
		j.act.Step("Copying its secrets (e.g. database passwords)")
		secrets, err = j.src.ExportSecrets(ctx, j.name)
	}
	if err != nil {
		return err
	}
	if secrets, err = j.m.ownSecrets(j.act, j.name, secrets); err != nil {
		return err
	}
	return j.dst.ImportSecrets(ctx, secrets)
}

// backedUpSecrets reads the secrets saved with the service's backup.
func (j *transferJob) backedUpSecrets(ctx context.Context) (map[string][]byte, error) {
	data, err := j.repo.DumpFile(ctx, j.snap.ID, backup.SecretsFile(j.m.Lab.Paths, j.name))
	if err != nil {
		return nil, fmt.Errorf("the backup has no secrets for %s", j.title)
	}
	var secrets map[string][]byte
	if err := json.Unmarshal(data, &secrets); err != nil {
		return nil, fmt.Errorf("reading the backup's secrets for %s: %w", j.title, err)
	}
	return secrets, nil
}

// commit puts the copied data in place on to; what was there is kept,
// from before a restore or a move.
func (j *transferJob) commit(ctx context.Context) error {
	j.act.Step("Putting the data in place%s", j.m.onServer(j.to))
	why := kept.BeforeMove
	if j.restore {
		why = kept.BeforeRestore
	}
	aside, err := j.dst.CommitData(ctx, j.name, why)
	j.kept = aside
	for _, k := range aside {
		j.act.Printf("The data that was there is kept at %s until you delete it", k)
	}
	return err
}

// switchTo places the service on to, and returns when, for waitApplied.
// It no longer runs on from, so a failure from here on doesn't start it
// there again. From a backup, only its databases run on to until they're
// loaded (endDumps).
func (j *transferJob) switchTo(ctx context.Context) (time.Time, error) {
	if j.to != j.from {
		// Left there by an earlier move away that it didn't hear the end of.
		if p := node.ParkerOf(j.dst); p != nil {
			if err := p.Unpark(ctx, j.name, false); err != nil {
				return time.Time{}, err
			}
		}
	}
	switched := time.Now()
	err := j.m.placeOn(j.name, j.to, func(in *instance.Instance) {
		if j.repo != nil {
			in.DumpsPending = &instance.Restored{Backup: j.backup(), Taken: j.snap.Time}
		}
	})
	if err != nil {
		return switched, err
	}
	j.stopped = false
	return switched, nil
}

// loadDumps loads the service's databases on to from the dumps in its data
// once to has applied that it runs there (switched). One that's turned off
// has them loaded when it's turned on (loadLeftDumps): wait is true.
func (j *transferJob) loadDumps(ctx context.Context, switched time.Time) (wait bool, err error) {
	if err := j.m.waitApplied(ctx, j.m.node(j.to), j.name, switched); err != nil {
		return false, err
	}
	if j.to == j.from && j.parker != nil {
		// Its instance keeps its app stopped from here on.
		if err := j.parker.Unpark(ctx, j.name, false); err != nil {
			return false, err
		}
	}
	if _, in, err := j.m.installedService(j.name); err == nil && in.Off != nil {
		j.act.Printf("%s is turned off, so Roostack will load its databases when it's turned on", j.title)
		return true, nil
	}
	return false, j.dst.LoadDumps(ctx, j.name)
}

// setAsideOld renames the old copy on from, which it moved away from.
func (j *transferJob) setAsideOld(ctx context.Context) {
	aside, err := j.src.SetAsideData(ctx, j.name, "to-"+j.m.nameOf(j.to))
	if err != nil {
		j.act.Printf("Couldn't set the old copy aside on %s: %v", j.m.nameOf(j.from), err)
	}
	for _, a := range aside {
		j.act.Printf("The old copy will stay on %s at %s until you delete it", j.m.nameOf(j.from), a)
	}
}
