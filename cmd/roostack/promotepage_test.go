package main

import (
	"bytes"
	"context"
	"fmt"
	"log/slog"
	"net/netip"
	"strings"
	"testing"
	"time"

	"roostack.cloud/roostack/authkit"
	"roostack.cloud/roostack/internal/attention"
	"roostack.cloud/roostack/internal/config"
	"roostack.cloud/roostack/internal/handover"
	"roostack.cloud/roostack/internal/labnet"
	"roostack.cloud/roostack/internal/node"
	"roostack.cloud/roostack/internal/nodeid"
	"roostack.cloud/roostack/internal/store"
	"roostack.cloud/roostack/internal/store/storetest"
	"roostack.cloud/roostack/internal/web"
)

// noSecrets is a Podman secrets store with nothing in it.
type noSecrets struct{}

func (noSecrets) List(context.Context) (map[string]bool, error) { return nil, nil }
func (noSecrets) Read(context.Context, string) ([]byte, error)  { return nil, nil }
func (noSecrets) Replace(context.Context, string, []byte) error { return nil }
func (noSecrets) Remove(context.Context, string) error          { return nil }

// lines passes each line of a log on.
type lines chan string

func (l lines) Write(b []byte) (int, error) { l <- string(b); return len(b), nil }

// newPromoter is the page's side of a server, pi, whose controller has been
// silent and which has a copy of the lab, sealed with "the recovery key",
// whose Owner is alice.
func newPromoter(t *testing.T) (*pagePromoter, lines) {
	t.Helper()
	ctx := context.Background()
	newLab := func() (config.Lab, string) {
		lab := config.Default()
		lab.Paths.StateDir = t.TempDir()
		if err := lab.Save(lab.Paths.LabFile()); err != nil {
			t.Fatal(err)
		}
		return lab, lab.Paths.LabFile()
	}
	old, oldFile := newLab()
	st := storetest.Open(t)
	hash, _ := authkit.HashPassword("a long password")
	if _, err := st.CreateUser(ctx, store.User{Username: "alice", PasswordHash: hash, Role: "owner"}); err != nil {
		t.Fatal(err)
	}
	if _, err := labnet.LoadOrCreateCA(labnet.CADir(old.Paths.StateDir), "Home"); err != nil {
		t.Fatal(err)
	}
	lab, labFile := newLab()
	self, err := nodeid.LoadOrCreate(lab.Paths.StateDir)
	if err != nil {
		t.Fatal(err)
	}
	pi := store.Server{ID: self.ID, Name: "pi", PublicKey: "kpi", Addr: "100.96.0.2"}
	st.AddJoinCode(ctx, store.JoinCode{TokenHash: "pi", Addr: pi.Addr, PublicKey: pi.PublicKey, Expires: time.Now().Add(time.Hour)})
	if _, err := st.Join(ctx, "pi", pi, time.Now()); err != nil {
		t.Fatal(err)
	}
	sealed, sum, err := handover.MakeReplica(ctx, handover.Source{Paths: old.Paths, LabFile: oldFile, Store: st, Secrets: noSecrets{},
		Self: "n-0000000001", Old: store.Server{ID: "n-0000000001", Name: "nuc", Addr: "100.96.0.1", PublicKey: "knuc"}}, "the recovery key")
	if err != nil {
		t.Fatal(err)
	}

	local := &node.Local{Lab: lab}
	if err := local.SaveReplica(ctx, node.ReplicaInfo{Made: time.Now(), Sum: sum, Controller: "n-0000000001"}, bytes.NewReader(sealed)); err != nil {
		t.Fatal(err)
	}
	m := labnet.Membership{Role: config.RoleNode, Addr: netip.MustParseAddr("100.96.0.2"), PrefixBits: 24, ControllerID: "n-0000000001",
		ControllerAddr: labnet.ControllerAddr}
	if err := m.Save(lab.Paths.StateDir); err != nil {
		t.Fatal(err)
	}
	log := make(lines, 1000)
	p := newPagePromoter(lab, labFile, storetest.Open(t), local, &controllerContact{api: &node.Server{}}, func() {},
		slog.New(slog.NewTextHandler(log, nil)))
	if p.pause != promotePause {
		t.Fatalf("a wrong try waits %v", p.pause)
	}
	p.pause = 0
	return p, log
}

// Wrong recovery keys don't use up the hour's tries, which are for wrong
// sign-ins with the right key.
func TestPromoteTries(t *testing.T) {
	p, _ := newPromoter(t)
	try := func(key string) string {
		t.Helper()
		err := p.Promote(context.Background(), web.PromoteRequest{RecoveryKey: key, Username: "alice", Password: "wrong"})
		if err == nil {
			t.Fatal("took over with a wrong password")
		}
		return err.Error()
	}
	for i := range promoteTries + 2 {
		if msg := try("nonsense"); !strings.Contains(msg, "isn't this lab's recovery key") {
			t.Fatalf("wrong key %d: %s", i+1, msg)
		}
	}
	for i := range promoteTries {
		if msg := try("the recovery key"); !strings.Contains(msg, "isn't an Owner's username") {
			t.Fatalf("wrong sign-in %d: %s", i+1, msg)
		}
	}
	if msg := try("the recovery key"); !strings.Contains(msg, "Too many wrong tries") {
		t.Errorf("after %d wrong sign-ins: %s", promoteTries, msg)
	}
}

// A try waits its turn rather than being refused, and a wrong one's pause
// doesn't hold up the next.
func TestPromoteTurns(t *testing.T) {
	p, log := newPromoter(t)
	bad := web.PromoteRequest{RecoveryKey: "nonsense"}
	p.turn <- struct{}{} // another try is being checked
	done := make(chan error, 1)
	go func() { done <- p.Promote(context.Background(), bad) }()
	select {
	case err := <-done:
		t.Fatalf("didn't wait its turn: %v", err)
	case <-time.After(50 * time.Millisecond):
	}
	<-p.turn
	if err := <-done; err == nil || !strings.Contains(err.Error(), "isn't this lab's recovery key") {
		t.Errorf("once it's its turn: %v", err)
	}

	// Someone who has gone gives up their place.
	p.turn <- struct{}{}
	gone, cancel := context.WithCancel(context.Background())
	cancel()
	if err := p.Promote(gone, bad); err != context.Canceled {
		t.Errorf("gone: %v", err)
	}
	<-p.turn

	p.pause = time.Hour
	for len(log) > 0 {
		<-log
	}
	go p.Promote(context.Background(), bad)
	for !strings.Contains(<-log, "was refused") {
	}
	select {
	case p.turn <- struct{}{}:
	case <-time.After(5 * time.Second):
		t.Error("a wrong try's pause holds up the next")
	}
}

// On the command line the recovery key alone is enough, and the lab's
// History says that's where it was done. The page still needs an Owner's
// sign-in, whatever is left out.
func TestPromoteFromCommandLine(t *testing.T) {
	ctx := context.Background()
	p, _ := newPromoter(t)
	if err := p.Promote(ctx, web.PromoteRequest{RecoveryKey: "the recovery key"}); err == nil {
		t.Fatal("the page took over with no sign-in")
	}
	var said []string
	say := func(format string, args ...any) { said = append(said, fmt.Sprintf(format, args...)) }
	if err := promoteWith(ctx, p.lab, p.labPath, p.st, promoteAnswers{RecoveryKey: "nonsense"}, say); err == nil {
		t.Fatal("took over with the wrong recovery key")
	}
	if err := promoteWith(ctx, p.lab, p.labPath, p.st, promoteAnswers{RecoveryKey: "the recovery key"}, say); err != nil {
		t.Fatal(err)
	}
	if m, _, err := labnet.LoadMembership(p.lab.Paths.StateDir); err != nil || m.Role == config.RoleNode {
		t.Errorf("still a node: %+v %v", m, err)
	}
	entries, err := p.st.RecentAudit(ctx, 1)
	if err != nil || len(entries) != 1 || entries[0].Action != attention.AuditTookOver || entries[0].Username != "system" ||
		!strings.HasSuffix(entries[0].Detail, " from nuc via command line") {
		t.Errorf("History: %+v %v", entries, err)
	}
}

// From the page, History names the Owner who signed in.
func TestPromoteFromPage(t *testing.T) {
	ctx := context.Background()
	p, _ := newPromoter(t)
	if err := p.Promote(ctx, web.PromoteRequest{RecoveryKey: "the recovery key", Username: "alice", Password: "a long password"}); err != nil {
		t.Fatal(err)
	}
	if entries, _ := p.st.RecentAudit(ctx, 1); len(entries) != 1 || entries[0].Username != "alice" || !strings.HasSuffix(entries[0].Detail, " from nuc") {
		t.Errorf("History: %+v", entries)
	}
}
