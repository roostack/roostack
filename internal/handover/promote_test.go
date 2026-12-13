package handover

import (
	"context"
	"errors"
	"net/netip"
	"path/filepath"
	"testing"
	"time"

	"roostack.cloud/roostack/authkit"
	"roostack.cloud/roostack/internal/config"
	"roostack.cloud/roostack/internal/store"
)

// Taking over from a replica: it opens with the recovery key only, an
// Owner's username, password, and code are checked against the people in
// it, and the lab's servers then list the dead controller, at an address
// of its own when it had the controller's, with backups at its store
// following it, and not the server taking over.
func TestPromote(t *testing.T) {
	ctx := context.Background()
	now := time.Now()
	old := newServer(t, config.Default())
	hash, _ := authkit.HashPassword("a long password")
	owner, err := old.st.CreateUser(ctx, store.User{Username: "alice", PasswordHash: hash, Role: "owner"})
	if err != nil {
		t.Fatal(err)
	}
	secret, _ := authkit.NewTOTPSecret()
	old.st.SetTOTP(ctx, owner, secret, 0)
	if _, err := old.st.CreateUser(ctx, store.User{Username: "bob", PasswordHash: hash, Role: "admin"}); err != nil {
		t.Fatal(err)
	}
	for _, s := range []store.Server{{ID: "n-0000000002", Name: "pi", PublicKey: "kpi", Addr: "100.96.0.2"},
		{ID: "n-0000000003", Name: "vps", PublicKey: "kvps", Addr: "100.96.0.3"}} {
		old.st.AddJoinCode(ctx, store.JoinCode{TokenHash: s.ID, Addr: s.Addr, PublicKey: s.PublicKey, Expires: now.Add(time.Hour)})
		if _, err := old.st.Join(ctx, s.ID, s, now); err != nil {
			t.Fatal(err)
		}
	}
	old.st.SetBackupTarget(ctx, store.BackupTarget{ServerID: "n-0000000003", Provider: "server:n-0000000001",
		Repository: "rest:http://100.96.0.1:8000/n-0000000003/lab-1", StoreHost: "n-0000000001"})
	src := Source{Paths: old.paths, LabFile: old.lab, Store: old.st, Secrets: old.sec, Self: "n-0000000001",
		Old: store.Server{ID: "n-0000000001", Name: "nuc", Addr: "100.96.0.1", PublicKey: "knuc"}}
	sealed, _, err := MakeReplica(ctx, src, "the recovery key")
	if err != nil {
		t.Fatal(err)
	}

	dir := filepath.Join(t.TempDir(), "lab")
	if _, err := StageReplica(sealed, "not the key", dir); !errors.Is(err, ErrReplicaKey) {
		t.Fatalf("another key: %v", err)
	}
	got, err := StageReplica(sealed, "the recovery key", dir)
	if err != nil || got.ID != "n-0000000001" || got.Name != "nuc" || got.PublicKey != "knuc" {
		t.Fatalf("the controller's record: %+v %v", got, err)
	}
	code, _ := authkit.TOTPCode(secret, now)
	for _, bad := range [][3]string{{"alice", "wrong", code}, {"alice", "a long password", "000000"}, {"bob", "a long password", ""},
		{"nobody", "a long password", code}} {
		if err := CheckOwner(ctx, dir, bad[0], bad[1], bad[2], now); !errors.Is(err, ErrNotOwner) {
			t.Errorf("%v: %v", bad, err)
		}
	}
	if err := CheckOwner(ctx, dir, " alice ", "a long password", code, now); err != nil {
		t.Fatalf("the Owner: %v", err)
	}

	note := Note{From: "nuc", To: "pi", At: now, Promoted: now.Add(-time.Hour)}
	moved, err := PreparePromotion(ctx, dir, "n-0000000002", got, note)
	if err != nil {
		t.Fatal(err)
	}
	// So that pi's own backups at nuc's store follow it (labnet.FollowStore).
	if moved != netip.MustParseAddr("100.96.0.4") {
		t.Errorf("moved to %v", moved)
	}
	cp, err := store.Open(filepath.Join(dir, dbEntry))
	if err != nil {
		t.Fatal(err)
	}
	defer cp.Close()
	servers, _ := cp.Servers(ctx)
	byID := map[string]store.Server{}
	for _, s := range servers {
		byID[s.ID] = s
	}
	if _, ok := byID["n-0000000002"]; ok || byID["n-0000000001"].Addr != "100.96.0.4" || byID["n-0000000001"].PublicKey != "knuc" ||
		len(servers) != 2 {
		t.Errorf("servers: %+v", servers)
	}
	if tg, _ := cp.BackupTargets(ctx); len(tg) != 1 || tg[0].Repository != "rest:http://100.96.0.4:8000/n-0000000003/lab-1" {
		t.Errorf("vps's backups at nuc's store: %+v", tg)
	}
	if n, ok := LoadNote(ctx, cp); !ok || n.From != "nuc" || n.Promoted.IsZero() {
		t.Errorf("note: %+v %v", n, ok)
	}
}
