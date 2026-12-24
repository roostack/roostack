package store

import (
	"context"
	"testing"
	"time"
)

// Which run is a new one goes by its number: two in the same second are
// two, and a clock put back doesn't hide one.
func TestBackupRunNewSince(t *testing.T) {
	t.Parallel()
	s, ctx := open(t), context.Background()
	at := time.Unix(1_800_000_000, 0)
	last := func() *BackupRun {
		t.Helper()
		r, _, err := s.LastBackup(ctx, "/repo")
		if err != nil {
			t.Fatal(err)
		}
		return r
	}
	before := last()
	for _, finished := range []time.Time{at, at, at.Add(-time.Hour)} {
		if last().NewSince(before) {
			t.Fatal("new before there was another")
		}
		if err := s.RecordBackup(ctx, BackupRun{Started: finished, Finished: finished, Repository: "/repo"}); err != nil {
			t.Fatal(err)
		}
		if !last().NewSince(before) {
			t.Fatalf("a run at %s isn't new since %+v", finished, before)
		}
		before = last()
	}
	// An older Roostack on another server doesn't give the number.
	old := BackupRun{Started: at, Finished: at}
	if same := old; same.NewSince(&old) {
		t.Error("the same run is new, without numbers")
	}
	if later := (BackupRun{Started: at, Finished: at.Add(time.Second)}); !later.NewSince(&old) {
		t.Error("a later run isn't new, without numbers")
	}
}
