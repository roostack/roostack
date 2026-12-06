package handover

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"roostack.cloud/roostack/internal/config"
	"roostack.cloud/roostack/internal/store"
)

// A server's replica of the lab's state: the lab as it is, sealed with the
// recovery key, the same checksum while nothing changes, and opened only
// with that key; no sessions and no history in it.
func TestReplica(t *testing.T) {
	ctx := context.Background()
	lab := config.Default()
	lab.Name = "Smith family"
	lab.VPN.On = true
	old := newServer(t, lab)
	u, err := old.st.CreateUser(ctx, store.User{Username: "alice", PasswordHash: "hash", Role: "owner"})
	if err != nil {
		t.Fatal(err)
	}
	if err := old.st.CreateSessionRemember(ctx, "a session", u, time.Now().Add(time.Hour), false); err != nil {
		t.Fatal(err)
	}
	write(t, filepath.Join(old.paths.StateDir, "labca", "ca.key"), "the CA's key")
	write(t, filepath.Join(old.paths.StateDir, "backup-key"), "the recovery key")
	write(t, filepath.Join(old.paths.InstancesDir(), "immich.yaml"), "package: immich\nversion: \"2.0\"\n")
	old.sec.m = map[string][]byte{"roostack-caddy-dns-api_token": []byte("dns")}
	src := Source{Paths: old.paths, LabFile: old.lab, Store: old.st, Secrets: old.sec, Self: "n-0000000001",
		Old: store.Server{ID: "n-0000000001", Name: "nuc", Addr: "100.96.0.1", PublicKey: "knuc"}}
	const key = "  the recovery key \n"

	sealed, sum, err := MakeReplica(ctx, src, key)
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(sealed, []byte("the CA's key")) || bytes.Contains(sealed, []byte("Smith family")) {
		t.Fatal("the replica isn't sealed")
	}
	again, sum2, err := MakeReplica(ctx, src, key)
	if err != nil || sum2 != sum || bytes.Equal(again, sealed) {
		t.Errorf("unchanged: sum %s then %s (%v); sealed the same twice: %v", sum, sum2, err, bytes.Equal(again, sealed))
	}

	if _, err := OpenReplica(sealed, "another key"); !errors.Is(err, ErrReplicaKey) {
		t.Errorf("another key: %v", err)
	}
	tampered := bytes.Clone(sealed)
	tampered[len(tampered)-1] ^= 1
	if _, err := OpenReplica(tampered, key); !errors.Is(err, ErrReplicaKey) {
		t.Errorf("tampered: %v", err)
	}
	if _, err := OpenReplica([]byte("not a replica"), key); err == nil {
		t.Error("opened something that isn't a replica")
	}
	bundle, err := OpenReplica(sealed, "the recovery key")
	if err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(t.TempDir(), "staged")
	if err := Stage(bytes.NewReader(bundle), dir); err != nil {
		t.Fatal(err)
	}
	if data, _ := os.ReadFile(filepath.Join(dir, "labca", "ca.key")); string(data) != "the CA's key" {
		t.Errorf("the CA in the replica: %q", data)
	}
	if data, _ := os.ReadFile(filepath.Join(dir, controllerEntry)); !bytes.Contains(data, []byte(`"knuc"`)) {
		t.Errorf("the controller's record: %s", data)
	}
	got, err := config.Load(filepath.Join(dir, labEntry))
	if err != nil || got.VPN.Server != "" {
		t.Errorf("lab.yaml pinned as for a hand-over: %+v %v", got.VPN, err)
	}
	cp, err := store.Open(filepath.Join(dir, dbEntry))
	if err != nil {
		t.Fatal(err)
	}
	defer cp.Close()
	if users, _ := cp.ListUsers(ctx); len(users) != 1 {
		t.Errorf("users: %+v", users)
	}
	if s, _ := cp.UserSessions(ctx, u); len(s) != 0 {
		t.Error("a session in the replica")
	}

	// Something changes: a new checksum.
	if _, err := old.st.CreateUser(ctx, store.User{Username: "bob", PasswordHash: "hash", Role: "member"}); err != nil {
		t.Fatal(err)
	}
	if _, sum3, _ := MakeReplica(ctx, src, key); sum3 == sum {
		t.Error("the same checksum after a change")
	}
}
