package store

import (
	"context"
	"path/filepath"
	"reflect"
	"slices"
	"testing"
	"time"
)

// Every table is either the lab's or each server's own. A new table fails
// here until it's put in one list or the other (ownTables in handover.go,
// or this test's list of the lab's), so a hand-over never moves a server's
// own records to another server, or leaves the lab's behind.
func TestHandoverTables(t *testing.T) {
	s, err := Open(filepath.Join(t.TempDir(), "x.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	lab := []string{"audit_log", "backup_copies", "backup_providers", "backup_targets", "devices", "join_codes", "lost_backups",
		"media_libraries", "monitor_checks", "monitor_hours", "monitor_outages", "monitor_results", "notices", "passkeys",
		"removed_services", "server_hours", "server_readings", "servers", "service_access", "service_readings", "sessions",
		"settings", "sso_tokens", "storage_guest_users", "storage_guests", "store_admins", "user_group_members", "user_groups",
		"users", "vpn_devices"}
	got, err := labTables(context.Background(), s.db, "main")
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(got, lab) {
		t.Errorf("the lab's tables are %v\nthe test expects %v: put a new table in ownTables if each server keeps its own, or in this list if it's the lab's", got, lab)
	}
}

func TestOwnSetting(t *testing.T) {
	for key, own := range map[string]bool{
		"hooks.immich.install": true, "hooks.immich.scheduled.clean": true, "images.seen": true, "installs": true,
		"os.updates.last": true, "roostack.series.accepted": true, "backup.fence": true, "media.libraries": true,
		"lab.id": false, "signin.logo": false, "monitor.off": false, "server-location.n-0000000002": false, "guests.subnet": false,
	} {
		if OwnSetting(key) != own {
			t.Errorf("OwnSetting(%q) = %v, want %v", key, !own, own)
		}
	}
}

// The new controller takes the lab's data from a copy of the old one's
// database and keeps its own; the old one then drops the lab's.
func TestTakeAndDropLab(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	open := func(name string) *Store {
		s, err := Open(filepath.Join(dir, name))
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { s.Close() })
		return s
	}
	old, next := open("old.db"), open("next.db")
	now := time.Now()

	// The old controller: the lab's people, a session, its servers, its
	// settings and some of its own.
	uid, err := old.CreateUser(ctx, User{Username: "alice", PasswordHash: "hash", Role: "owner"})
	if err != nil {
		t.Fatal(err)
	}
	if err := old.CreateSessionAt(ctx, "", "tok", uid, now.Add(time.Hour), false); err != nil {
		t.Fatal(err)
	}
	for i, id := range []string{"n-0000000002", "n-0000000003"} {
		if err := old.AddJoinCode(ctx, JoinCode{TokenHash: id, Addr: []string{"100.96.0.2", "100.96.0.3"}[i], PublicKey: "k" + id, Expires: now.Add(time.Hour)}); err != nil {
			t.Fatal(err)
		}
		if _, err := old.Join(ctx, id, Server{ID: id, Name: id, PublicKey: "k" + id}, now); err != nil {
			t.Fatal(err)
		}
	}
	for k, v := range map[string]string{"lab.id": "lab-1", "signin.logo": "x", "hooks.immich.install": "done", "images.seen": "old"} {
		old.SetSetting(ctx, k, v)
	}
	old.AddEvent(ctx, Event{Started: now, Finished: now, Kind: "apply", Title: "old's own"})
	old.RecordBackup(ctx, BackupRun{Started: now, Finished: now, OK: true, Repository: "old-repo"})

	// The next one, a node: its own history and settings, and nothing of
	// the lab's.
	for k, v := range map[string]string{"hooks.photos.install": "done", "images.seen": "next", "lab.id": "stale"} {
		next.SetSetting(ctx, k, v)
	}
	next.AddEvent(ctx, Event{Started: now, Finished: now, Kind: "apply", Title: "next's own"})

	// The copy the hand-over sends: n-0000000003 takes over, the old
	// controller (n-0000000001) becomes a node at its address.
	cp := filepath.Join(dir, "copy.db")
	if err := old.Backup(ctx, cp); err != nil {
		t.Fatal(err)
	}
	c := open("copy.db")
	if err := c.HandOverServers(ctx, "n-0000000003", Server{ID: "n-0000000001", Name: "nuc", Addr: "100.96.0.3", PublicKey: "kold"}); err != nil {
		t.Fatal(err)
	}
	if err := c.HandOverServers(ctx, "n-0000000009", Server{ID: "n-0000000008", Addr: "100.96.0.8", PublicKey: "x"}); err == nil {
		t.Error("handing over to a server that isn't in the lab")
	}
	c.Close()

	if err := next.TakeLab(ctx, cp); err != nil {
		t.Fatal(err)
	}
	if us, _ := next.ListUsers(ctx); len(us) != 1 || us[0].Username != "alice" {
		t.Errorf("people on the new controller: %+v", us)
	}
	if u, _, _, err := next.SessionInfoAt(ctx, "", "tok"); err != nil || u == nil || u.Username != "alice" {
		t.Errorf("a session on the new controller: %v, %v", u, err)
	}
	var ids []string
	srv, _ := next.Servers(ctx)
	for _, s := range srv {
		ids = append(ids, s.ID+"@"+s.Addr)
	}
	if !reflect.DeepEqual(ids, []string{"n-0000000002@100.96.0.2", "n-0000000001@100.96.0.3"}) {
		t.Errorf("servers on the new controller: %v", ids)
	}
	if codes, _ := next.JoinCodes(ctx, now); len(codes) != 0 {
		t.Errorf("join codes survived: %+v", codes)
	}
	for k, want := range map[string]string{"lab.id": "lab-1", "signin.logo": "x", "hooks.photos.install": "done", "images.seen": "next", "hooks.immich.install": ""} {
		if v, _ := next.Setting(ctx, k); v != want {
			t.Errorf("new controller's %s = %q, want %q", k, v, want)
		}
	}
	if ev, _ := next.Events(ctx, time.Time{}, "", 10); len(ev) != 1 || ev[0].Title != "next's own" {
		t.Errorf("new controller's history: %+v", ev)
	}
	if last, _, _ := next.LastBackup(ctx, "old-repo"); last != nil {
		t.Error("the old controller's backup runs moved")
	}

	if err := old.DropLab(ctx); err != nil {
		t.Fatal(err)
	}
	if us, _ := old.ListUsers(ctx); len(us) != 0 {
		t.Errorf("people left on the old controller: %+v", us)
	}
	if srv, _ := old.Servers(ctx); len(srv) != 0 {
		t.Errorf("servers left on the old controller: %+v", srv)
	}
	for k, want := range map[string]string{"lab.id": "", "signin.logo": "", "hooks.immich.install": "done", "images.seen": "old"} {
		if v, _ := old.Setting(ctx, k); v != want {
			t.Errorf("old controller's %s = %q, want %q", k, v, want)
		}
	}
	if ev, _ := old.Events(ctx, time.Time{}, "", 10); len(ev) != 1 {
		t.Errorf("old controller's history: %+v", ev)
	}
	if last, _, _ := old.LastBackup(ctx, "old-repo"); last == nil {
		t.Error("the old controller lost its backup runs")
	}
	// Foreign keys are on again.
	if _, err := old.db.ExecContext(ctx, `INSERT INTO sessions (token_hash, user_id, expires_at) VALUES ('x', 999, 0)`); err == nil {
		t.Error("foreign keys are off after a hand-over")
	}
}
