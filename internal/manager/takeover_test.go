package manager

import (
	"context"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"roostack.cloud/roostack/internal/activity"
	"roostack.cloud/roostack/internal/backup"
	"roostack.cloud/roostack/internal/backup/restictest"
	"roostack.cloud/roostack/internal/destination"
	"roostack.cloud/roostack/internal/nodeid"
	"roostack.cloud/roostack/internal/store/storetest"
)

// idRemote is a fake server with an ID and address of its own.
type idRemote struct {
	*fakeRemote
	id   nodeid.Identity
	addr string
}

func (r *idRemote) Identity() nodeid.Identity { return r.id }
func (r *idRemote) Address() string           { return r.addr }

// A server that replaced another takes over its backups: at each place,
// it carries on in the old server's folder (the same repository, with the
// history), with credentials and a key of its own; the old server stops,
// and loses its key, its store user, and its Cloud keys there.
func TestTakeOverBackups(t *testing.T) {
	t.Parallel()
	bin := restictest.Bin(t)
	m, _ := newManager(t)
	m.Lab.NodeID, m.Lab.OverlayAddr = "n-0000000001", "100.96.0.1"
	local(m).ID = nodeid.Identity{ID: "n-0000000001", Name: "nuc"}
	m.Lab.Paths.StateDir = t.TempDir()
	old := &idRemote{&fakeRemote{settings: &fakeServerSettings{}}, nodeid.Identity{ID: "n-0000000002", Name: "old"}, "100.96.0.2"}
	nw := &idRemote{&fakeRemote{settings: &fakeServerSettings{}}, nodeid.Identity{ID: "n-0000000003", Name: "new"}, "100.96.0.3"}
	m.Others = func() []RemoteServer { return []RemoteServer{old, nw} }
	m.Registry = &fakeRegistry{}
	m.Activity = activity.New()
	local(m).Activity = m.Activity
	m.Settings = &memKV{m: map[string]string{}}
	st := storetest.Open(t)
	m.BackupStore = st
	cloud := &fakeCloudBackup{quota: 500_000_000_000}
	m.CloudBackup = cloud
	// Each repository lives in a folder named after its path, whichever
	// way it's reached (a store's own port or its admin one).
	dir := t.TempDir()
	recovery := filepath.Join(dir, "recovery")
	os.WriteFile(recovery, []byte("the recovery key\n"), 0o600)
	repoDir := func(u string) string {
		p, _ := url.Parse(strings.TrimPrefix(strings.TrimPrefix(u, "rest:"), "s3:"))
		return filepath.Join(dir, "repos", strings.ReplaceAll(strings.Trim(p.Path, "/"), "/", "_"))
	}
	m.OpenRepo = func(u string, env []string) *backup.Repo {
		return &backup.Repo{Bin: bin, URL: repoDir(u), PasswordFile: recovery, CacheDir: filepath.Join(dir, "cache")}
	}
	ctx := context.Background()
	const oldID, newID = "n-0000000002", "n-0000000003"

	// The old server backs up to nuc's disk, with a copy in Roostack Cloud.
	if err := m.SetBackupDestination(ctx, oldID, "server:n-0000000001"); err != nil {
		t.Fatal(err)
	}
	if l := waitDone(t, m, activity.BackupSetupFor(oldID)); l.Err != "" {
		t.Fatalf("setup: %s", l.Err)
	}
	if err := m.AddBackupCopy(ctx, oldID, destination.Cloud); err != nil {
		t.Fatal(err)
	}
	if l := waitDone(t, m, activity.BackupSetupFor(oldID)); l.Err != "" {
		t.Fatalf("copy: %s", l.Err)
	}
	before, _, _ := m.BackupTargetOf(ctx, oldID)

	var said []string
	say := func(s string) { said = append(said, s) }
	if err := m.BeginTakeOver(ctx, oldID, newID, say); err != nil {
		t.Fatal(err)
	}
	if m.BackupFolder(ctx, newID) != oldID || !old.settings.stopped {
		t.Fatalf("folder %q, the old server stopped: %v", m.BackupFolder(ctx, newID), old.settings.stopped)
	}
	places := m.TakeOverPlaces(ctx, oldID, newID, false)
	if len(places) != 2 || !places[0].Main || places[0].Ref != "server:n-0000000001" || places[1].Ref != destination.Cloud {
		t.Fatalf("places: %+v", places)
	}
	for _, p := range places {
		if err := m.TakeOver(ctx, oldID, newID, p); err != nil {
			t.Fatalf("taking over %s: %v", p.Title, err)
		}
	}

	// The new server carries on in the old one's repository on nuc's disk,
	// as the folder's user with a password and key of its own.
	main, _, ok := m.BackupTargetOf(ctx, newID)
	if !ok || main.Repository != before.Repository || !main.Created.Equal(before.Created) {
		t.Fatalf("new's main backup %+v, old's was %+v", main, before)
	}
	d := nw.settings.dest
	if d == nil || d.Repository != before.Repository || !slices.Contains(d.Env, "RESTIC_REST_USERNAME="+oldID) || d.Key == "" {
		t.Fatalf("new's destination: %+v", d)
	}
	stg := m.storageFor(ctx, "n-0000000001")
	if stg == nil || stg.Users[oldID] != main.StoreHash || stg.Users[newID] != "" || len(stg.Users) != 1 {
		t.Errorf("nuc's store users: %+v", stg)
	}
	// In Cloud, the old server's folder; the old server gets no keys.
	if last := cloud.asked[len(cloud.asked)-1]; last.Server != oldID {
		t.Errorf("Cloud asked for %+v", last)
	}
	if f, ok := m.CloudFolder(ctx, newID); !ok || f != oldID {
		t.Errorf("new's Cloud folder %q %v", f, ok)
	}
	if _, ok := m.CloudFolder(ctx, oldID); ok {
		t.Error("the old server still gets Cloud's keys")
	}
	// The old server's records and keys are gone; the new one's key opens it.
	if _, _, ok := m.BackupTargetOf(ctx, oldID); ok || len(m.BackupCopiesOf(ctx, oldID)) != 0 {
		t.Error("the old server's records are still there")
	}
	for _, p := range []string{before.Repository, "s3:https://s3.example/backups/labs/lab_x/" + oldID} {
		keys, err := m.OpenRepo(p, nil).Keys(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if slices.ContainsFunc(keys, func(k backup.Key) bool { return k.UserName == oldID }) ||
			!slices.ContainsFunc(keys, func(k backup.Key) bool { return k.UserName == newID }) {
			t.Errorf("keys at %s: %+v", p, keys)
		}
	}
	// Stopped halfway (the new server is the controller, and restarted to
	// use its backups): its record is there, the old one's too. Done
	// again, it forgets the old one's without setting up again, and the
	// store's user is the new one's all along.
	st.SetBackupTarget(ctx, before)
	if stg := m.storageFor(ctx, "n-0000000001"); stg.Users[oldID] != main.StoreHash {
		t.Errorf("the old server's password won while both records were there")
	}
	nw.settings.dest = nil
	if left := m.TakeOverPlaces(ctx, oldID, newID, false); len(left) != 1 || !left[0].Main {
		t.Fatalf("left halfway: %+v", left)
	}
	if err := m.TakeOver(ctx, oldID, newID, m.TakeOverPlaces(ctx, oldID, newID, false)[0]); err != nil {
		t.Fatal(err)
	}
	if _, _, ok := m.BackupTargetOf(ctx, oldID); ok || nw.settings.dest != nil {
		t.Errorf("done again: the old record is there %v, set up again %v", ok, nw.settings.dest != nil)
	}
	if again, _, _ := m.BackupTargetOf(ctx, newID); again.StoreHash != main.StoreHash || !again.Created.Equal(before.Created) {
		t.Errorf("new's record after doing it again: %+v", again)
	}

	// Done: nothing left to take over, and beginning again changes nothing.
	if left := m.TakeOverPlaces(ctx, oldID, newID, false); len(left) != 0 {
		t.Errorf("left: %+v", left)
	}
	old.settings.stopped = false
	if err := m.BeginTakeOver(ctx, oldID, newID, say); err != nil || old.settings.stopped {
		t.Errorf("beginning again: %v, stopped again %v", err, old.settings.stopped)
	}
	// Taking the old server out leaves the folder's users alone.
	if !m.folderShared(ctx, oldID) {
		t.Error("the old server's folder isn't shared")
	}
}
