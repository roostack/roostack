package manager

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"roostack.cloud/roostack/internal/activity"
	"roostack.cloud/roostack/internal/config"
	"roostack.cloud/roostack/internal/nodeid"
	"roostack.cloud/roostack/internal/store"
	"roostack.cloud/roostack/internal/store/storetest"
)

// A backup set-up that Roostack's restart cut short (found on two VMs,
// docs/ASSUMPTIONS.md CH16) is undone at the next start: the main backup
// before it put back, or none; a copy forgotten; and its box says so. One
// of the controller's own backups whose lab.yaml has the new repository
// had finished.
func TestUndoInterruptedBackupSetUps(t *testing.T) {
	t.Parallel()
	m, _ := newManager(t)
	m.Lab.NodeID = "n-0000000001"
	local(m).ID = nodeid.Identity{ID: "n-0000000001", Name: "nuc"}
	vps := &fakeRemote{settings: &fakeServerSettings{}}
	m.Others = func() []RemoteServer { return []RemoteServer{vps} }
	m.Activity = activity.New()
	st := storetest.Open(t)
	m.BackupStore, m.Settings = st, st
	ctx := context.Background()
	at := time.Now().Truncate(time.Second)

	// vps: a main backup on nuc's disk before, a new one at B2 cut short,
	// and a copy cut short.
	before := store.BackupTarget{ServerID: "n-0000000002", Provider: "server:n-0000000001",
		Repository: "rest:http://100.96.0.1:8000/n-0000000002/lab-1", StoreHost: "n-0000000001", StoreHash: "h", Created: at}
	st.SetBackupTarget(ctx, store.BackupTarget{ServerID: "n-0000000002", Provider: "provider:1", Repository: "s3:b2/vps", Created: at})
	st.SetSetting(ctx, setUpNoteKey(setUpMain, "n-0000000002"), `{"ref":"provider:1","title":"Backblaze B2","prev":`+mustJSON(t, before)+`}`)
	st.SetBackupCopy(ctx, store.BackupTarget{ServerID: "n-0000000002", Provider: "provider:2", Repository: "s3:other/vps", Created: at})
	st.SetSetting(ctx, setUpNoteKey(setUpCopy, "n-0000000002"), `{"ref":"provider:2","title":"Wasabi"}`)
	// nuc: its first backup, finished (lab.yaml has it) but the note
	// left behind by the restart that finishing makes.
	st.SetBackupTarget(ctx, store.BackupTarget{ServerID: "n-0000000001", Provider: "server:n-0000000002",
		Repository: "rest:http://100.96.0.2:8000/n-0000000001/lab-1", StoreHost: "n-0000000002", Created: at})
	m.Lab.Backup = config.Backup{Repository: "rest:http://100.96.0.2:8000/n-0000000001/lab-1"}
	st.SetSetting(ctx, setUpNoteKey(setUpMain, "n-0000000001"), `{"ref":"server:n-0000000002","title":"vps's disk"}`)

	m.UndoInterruptedBackupSetUps(ctx)

	if got, _, ok := m.BackupTargetOf(ctx, "n-0000000002"); !ok || got.Repository != before.Repository || got.StoreHash != "h" {
		t.Errorf("vps's main backup = %+v %v, want the one before", got, ok)
	}
	if copies, _ := st.BackupCopies(ctx); len(copies) != 0 {
		t.Errorf("copies = %+v, want the one cut short forgotten", copies)
	}
	if got, _, ok := m.BackupTargetOf(ctx, "n-0000000001"); !ok || got.Repository != m.Lab.Backup.Repository {
		t.Errorf("nuc's finished set-up was undone: %+v %v", got, ok)
	}
	for _, k := range []string{setUpNoteKey(setUpMain, "n-0000000002"), setUpNoteKey(setUpCopy, "n-0000000002"), setUpNoteKey(setUpMain, "n-0000000001")} {
		if v, _ := st.Setting(ctx, k); v != "" {
			t.Errorf("%s is still noted: %s", k, v)
		}
	}
	l, ok := m.Activity.Latest(activity.BackupSetupFor("n-0000000002"))
	if !ok || l.Running() || !strings.Contains(l.Err, "isn't copying its backups there") || !strings.Contains(l.Err, "Add the copy again") {
		t.Errorf("vps's box: %+v", l)
	}
	if _, ok := m.Activity.Latest(activity.BackupSetupFor("n-0000000001")); ok {
		t.Error("nuc's finished set-up said something")
	}

	// A server's first backup, cut short, leaves none.
	st.SetSetting(ctx, setUpNoteKey(setUpMain, "n-0000000002"), `{"ref":"provider:1","title":"Backblaze B2"}`)
	st.SetBackupTarget(ctx, store.BackupTarget{ServerID: "n-0000000002", Provider: "provider:1", Repository: "s3:b2/vps", Created: at})
	m.UndoInterruptedBackupSetUps(ctx)
	if got, _, ok := m.BackupTargetOf(ctx, "n-0000000002"); ok {
		t.Errorf("vps's main backup = %+v, want none", got)
	}
}

// A set-up's note is there while it runs and gone once it has finished
// or failed.
func TestNoteSetUp(t *testing.T) {
	t.Parallel()
	m, _ := newManager(t)
	st := storetest.Open(t)
	m.Settings = st
	ctx := context.Background()
	done := m.noteSetUp(ctx, setUpCopy, "n-0000000002", setUpNote{Ref: "provider:2", Title: "Wasabi"})
	if n, _ := store.GetJSON[*setUpNote](ctx, st, setUpNoteKey(setUpCopy, "n-0000000002")); n == nil || n.Ref != "provider:2" {
		t.Fatalf("note = %+v", n)
	}
	done()
	if v, _ := st.Setting(ctx, setUpNoteKey(setUpCopy, "n-0000000002")); v != "" {
		t.Errorf("note left: %s", v)
	}
}

func mustJSON(t *testing.T, v any) string {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}
