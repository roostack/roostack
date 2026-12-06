package node

import (
	"context"
	"os"
	"strings"
	"testing"
	"time"

	"roostack.cloud/roostack/internal/config"
)

// A server keeps the latest replica the controller sent, readable only by
// the roostack user, and says what it has.
func TestReplicaKeeper(t *testing.T) {
	ctx := context.Background()
	n := &Local{Lab: config.Lab{Paths: config.Paths{StateDir: t.TempDir()}}}
	if _, has, err := n.ReplicaInfo(ctx); has || err != nil {
		t.Fatalf("before any: %v %v", has, err)
	}
	made := time.Unix(1700000000, 0)
	for _, sealed := range []string{"first", "second copy"} {
		if err := n.SaveReplica(ctx, ReplicaInfo{Made: made, Sum: "abc", Controller: "n-1", Epoch: 2}, strings.NewReader(sealed)); err != nil {
			t.Fatal(err)
		}
	}
	info, has, err := n.ReplicaInfo(ctx)
	if err != nil || !has || !info.Made.Equal(made) || info.Size != int64(len("second copy")) || info.Epoch != 2 {
		t.Fatalf("info %+v %v %v", info, has, err)
	}
	file, _ := ReplicaFiles(n.Lab.Paths.StateDir)
	data, _ := os.ReadFile(file)
	st, _ := os.Stat(file)
	if string(data) != "second copy" || st.Mode().Perm() != 0o600 {
		t.Errorf("kept %q, mode %v", data, st.Mode())
	}
}
