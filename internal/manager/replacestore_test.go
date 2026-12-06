package manager

import (
	"bufio"
	"context"
	"fmt"
	"io"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"

	"roostack.cloud/roostack/internal/activity"
	"roostack.cloud/roostack/internal/backup"
	"roostack.cloud/roostack/internal/backup/restictest"
	"roostack.cloud/roostack/internal/node"
	"roostack.cloud/roostack/internal/nodeid"
	"roostack.cloud/roostack/internal/store"
	"roostack.cloud/roostack/internal/store/storetest"
)

// storeMover is a server's backup store as the controller copies it:
// folders of files, a path to its contents.
type storeMover struct {
	node.Mover
	mu    sync.Mutex
	files map[string]map[string]string
	from  *storeMover // where an import's paths are read from
}

func (s *storeMover) StoreFiles(_ context.Context, folder string) ([]node.StoreFile, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []node.StoreFile
	for p, c := range s.files[folder] {
		out = append(out, node.StoreFile{Path: p, Size: int64(len(c))})
	}
	return out, nil
}

func (s *storeMover) ExportStore(_ context.Context, folder string, paths []string, w io.Writer) error {
	for _, p := range paths {
		if _, err := fmt.Fprintln(w, folder+"\t"+p); err != nil {
			return err
		}
	}
	return nil
}

func (s *storeMover) ImportStore(_ context.Context, folder string, r io.Reader) error {
	sc := bufio.NewScanner(r)
	for sc.Scan() {
		from, p, _ := strings.Cut(sc.Text(), "\t")
		s.from.mu.Lock()
		c := s.from.files[from][p]
		s.from.mu.Unlock()
		s.mu.Lock()
		if s.files[folder] == nil {
			s.files[folder] = map[string]string{}
		}
		s.files[folder][p] = c
		s.mu.Unlock()
	}
	return sc.Err()
}

func (s *storeMover) DeleteStoreFiles(_ context.Context, folder string, paths []string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, p := range paths {
		delete(s.files[folder], p)
	}
	return nil
}

type storeRemote struct {
	*idRemote
	mv *storeMover
}

func (r *storeRemote) Mover() node.Mover { return r.mv }

// Other servers' backups on the old server's disk, when replacing it:
// listed with their sizes; copied; then each server switched over, once
// it isn't backing up, with a new store password, its history and key
// hint following it, after `restic check` passed on the copy. Done again,
// a switch that was told doesn't start over; a copy that fails its check
// leaves the server where it was.
func TestSwitchStored(t *testing.T) {
	t.Parallel()
	bin := restictest.Bin(t)
	m, _ := newManager(t)
	m.Lab.NodeID, m.Lab.OverlayAddr = "n-0000000001", "100.96.0.1"
	local(m).ID = nodeid.Identity{ID: "n-0000000001", Name: "nuc"}
	m.Lab.Paths.StateDir = t.TempDir()
	server := func(id, name, addr string) *idRemote {
		return &idRemote{&fakeRemote{settings: &fakeServerSettings{}, backups: fakeBackups{}}, nodeid.Identity{ID: id, Name: name}, addr}
	}
	const oldID, newID, piID, nasID = "n-0000000002", "n-0000000003", "n-0000000004", "n-0000000005"
	oldMv := &storeMover{files: map[string]map[string]string{}}
	newMv := &storeMover{files: map[string]map[string]string{}, from: oldMv}
	old := &storeRemote{server(oldID, "old", "100.96.0.2"), oldMv}
	nw := &storeRemote{server(newID, "new", "100.96.0.3"), newMv}
	pi, nas := server(piID, "pi", "100.96.0.4"), server(nasID, "nas", "100.96.0.5")
	m.Others = func() []RemoteServer { return []RemoteServer{old, nw, pi, nas} }
	m.Registry = &fakeRegistry{}
	m.Activity = activity.New()
	local(m).Activity = m.Activity
	m.Settings = &memKV{m: map[string]string{}}
	st := storetest.Open(t)
	m.BackupStore = st
	// A repository is a folder named after its path, whichever server's
	// address reaches it: the copy is the fake movers' files.
	dir := t.TempDir()
	recovery := filepath.Join(dir, "recovery")
	os.WriteFile(recovery, []byte("the recovery key\n"), 0o600)
	m.OpenRepo = func(u string, env []string) *backup.Repo {
		p, _ := url.Parse(strings.TrimPrefix(u, "rest:"))
		return &backup.Repo{Bin: bin, URL: filepath.Join(dir, "repos", strings.ReplaceAll(strings.Trim(p.Path, "/"), "/", "_")),
			PasswordFile: recovery, CacheDir: filepath.Join(dir, "cache")}
	}
	ctx := context.Background()

	// pi backs up to old's disk; nas to nuc's, with a copy on old's.
	for _, s := range []struct{ id, ref string }{{piID, "server:" + oldID}, {nasID, "server:n-0000000001"}} {
		if err := m.SetBackupDestination(ctx, s.id, s.ref); err != nil {
			t.Fatal(err)
		}
		if l := waitDone(t, m, activity.BackupSetupFor(s.id)); l.Err != "" {
			t.Fatalf("setup: %s", l.Err)
		}
	}
	if err := m.AddBackupCopy(ctx, nasID, "server:"+oldID); err != nil {
		t.Fatal(err)
	}
	if l := waitDone(t, m, activity.BackupSetupFor(nasID)); l.Err != "" {
		t.Fatalf("copy: %s", l.Err)
	}
	oldMv.files[piID] = map[string]string{"lab/config": "pi's config", "lab/data/ab/abc": "a pack"}
	oldMv.files[nasID] = map[string]string{"lab/config": "nas's config"}
	piBefore, _, _ := m.BackupTargetOf(ctx, piID)

	stored := m.replaceStored(ctx, oldID, newID)
	if len(stored) != 2 || stored[0].Name != "nas" || stored[0].Main || stored[1].Name != "pi" || !stored[1].Main ||
		stored[1].Size != int64(len("pi's config")+len("a pack")) || stored[0].Problem != "" {
		t.Fatalf("stored: %+v", stored)
	}

	// The first pass, then pi's switch, with a file arriving in between.
	if n, err := m.SyncStore(ctx, oldID, newID, piID); err != nil || n != stored[1].Size {
		t.Fatalf("copied %d, %v", n, err)
	}
	oldMv.files[piID]["lab/snapshots/def"] = "last night's"
	var said []string
	say := func(s string) { said = append(said, s) }
	if err := m.SwitchStored(ctx, oldID, newID, piID, say); err != nil {
		t.Fatalf("switching pi: %v (%q)", err, said)
	}
	if newMv.files[piID]["lab/snapshots/def"] != "last night's" {
		t.Errorf("what arrived since wasn't copied: %v", newMv.files[piID])
	}
	main, _, _ := m.BackupTargetOf(ctx, piID)
	wantRepo := strings.Replace(piBefore.Repository, "100.96.0.2", "100.96.0.3", 1)
	if main.Provider != "server:"+newID || main.StoreHost != newID || main.Repository != wantRepo || main.StoreHash == piBefore.StoreHash ||
		!main.Created.Equal(piBefore.Created) {
		t.Fatalf("pi's record: %+v (was %+v)", main, piBefore)
	}
	d := pi.settings.dest
	if d == nil || d.Repository != wantRepo || d.MovedFrom != piBefore.Repository || d.Key != "" ||
		!slices.Contains(d.Env, "RESTIC_REST_USERNAME="+piID) || !d.PrunedByController {
		t.Fatalf("pi was told %+v", d)
	}
	if s := m.storageFor(ctx, newID); s == nil || s.Users[piID] != main.StoreHash {
		t.Errorf("new's store users: %+v", s)
	}
	if s := m.storageFor(ctx, oldID); s != nil && s.Users[piID] != "" {
		t.Errorf("old's store still lets pi in: %+v", s)
	}

	// Done again once pi was told: nothing changes.
	pi.backups = fakeBackups{st: backup.Status{Repository: wantRepo}}
	pi.settings.dest = nil
	if err := m.SwitchStored(ctx, oldID, newID, piID, say); err != nil || pi.settings.dest != nil {
		t.Errorf("again: %v, told %+v", err, pi.settings.dest)
	}
	if again, _, _ := m.BackupTargetOf(ctx, piID); again.StoreHash != main.StoreHash {
		t.Error("a new password the second time")
	}

	// nas's copy: renamed, with its key file carried over by name.
	if _, err := m.SyncStore(ctx, oldID, newID, nasID); err != nil {
		t.Fatal(err)
	}
	if err := m.SwitchStored(ctx, oldID, newID, nasID, say); err != nil {
		t.Fatalf("switching nas: %v", err)
	}
	copies := nas.settings.copies
	if len(copies) != 1 || copies[0].Name != "server:"+newID || copies[0].RenamedFrom != "server:"+oldID ||
		!strings.Contains(copies[0].Repository, "100.96.0.3") {
		t.Fatalf("nas's copies: %+v", copies)
	}
	if cs := m.BackupCopiesOf(ctx, nasID); len(cs) != 1 || cs[0].Ref != "server:"+newID {
		t.Errorf("nas's copy records: %+v", cs)
	}

	// old's own backups on its disk, copied: at the take-over, new
	// carries on in them on its own disk, checked, and old's record goes.
	if err := m.SetBackupDestination(ctx, oldID, "server:"+oldID); err != nil {
		t.Fatal(err)
	}
	if l := waitDone(t, m, activity.BackupSetupFor(oldID)); l.Err != "" {
		t.Fatalf("old's own setup: %s", l.Err)
	}
	if places := m.TakeOverPlaces(ctx, oldID, newID, false); len(places) != 0 {
		t.Errorf("without the copy: %+v", places)
	}
	if err := m.BeginTakeOver(ctx, oldID, newID, say); err != nil {
		t.Fatal(err)
	}
	places := m.TakeOverPlaces(ctx, oldID, newID, true)
	if len(places) != 1 || places[0].Ref != "server:"+newID || places[0].From != "server:"+oldID || !places[0].Main ||
		places[0].Title != "new's own disk" {
		t.Fatalf("places: %+v", places)
	}
	if err := m.TakeOver(ctx, oldID, newID, places[0]); err != nil {
		t.Fatalf("taking over old's own: %v", err)
	}
	if nm, _, ok := m.BackupTargetOf(ctx, newID); !ok || nm.Provider != "server:"+newID || !strings.Contains(nm.Repository, "100.96.0.3:8000/"+oldID+"/") {
		t.Errorf("new's main backup: %+v", nm)
	}
	if _, _, ok := m.BackupTargetOf(ctx, oldID); ok {
		t.Error("old's own record is still there")
	}

	// A copy that fails its check: the server stays on old.
	bad := store.BackupTarget{ServerID: "n-0000000006", Provider: "server:" + oldID, StoreHost: oldID, StoreHash: piBefore.StoreHash,
		Repository: "rest:http://100.96.0.2:8000/n-0000000006/lab"}
	st.SetBackupTarget(ctx, bad)
	six := server("n-0000000006", "six", "100.96.0.6")
	m.Others = func() []RemoteServer { return []RemoteServer{old, nw, pi, nas, six} }
	if err := m.SwitchStored(ctx, oldID, newID, "n-0000000006", say); err == nil || !strings.Contains(err.Error(), "checking six's backups on new") {
		t.Fatalf("a bad copy: %v", err)
	}
	if t6, _, _ := m.BackupTargetOf(ctx, "n-0000000006"); t6.StoreHost != oldID || six.settings.dest != nil {
		t.Errorf("after a failed check: %+v, told %+v", t6, six.settings.dest)
	}

	// A server backing up to the new server already can't have its
	// backups on old copied there too.
	if err := m.AddBackupCopy(ctx, "n-0000000006", "server:"+newID); err == nil {
		waitDone(t, m, activity.BackupSetupFor("n-0000000006"))
	}
	for _, s := range m.replaceStored(ctx, oldID, newID) {
		if s.ServerID == "n-0000000006" && s.Problem == "" {
			t.Errorf("six: %+v", s)
		}
	}
}
