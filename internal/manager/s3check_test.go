package manager

import (
	"context"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"roostack.cloud/roostack/internal/activity"
	"roostack.cloud/roostack/internal/backup"
	"roostack.cloud/roostack/internal/s3api"
	"roostack.cloud/roostack/internal/s3api/s3fake"
	"roostack.cloud/roostack/internal/store"
	"roostack.cloud/roostack/internal/store/storetest"
)

// s3Lab is a manager with an online storage account (provider:1, not
// Backblaze) whose bucket is b, and a server n-0000000002 backing up
// there.
func s3Lab(t *testing.T, b *s3fake.Bucket) (*Manager, *store.Store) {
	t.Helper()
	m, _ := newManager(t)
	m.Lab.NodeID = "n-0000000001"
	m.Activity = activity.New()
	st := storetest.Open(t)
	m.BackupStore = st
	srv := httptest.NewServer(b)
	t.Cleanup(srv.Close)
	m.NewS3 = func(s3 S3Provider) *s3api.Client {
		return &s3api.Client{Endpoint: srv.URL, Bucket: b.Name, AccessKey: s3.AccessKey, SecretKey: s3.SecretKey}
	}
	ctx := context.Background()
	if err := m.AddS3Provider(ctx, "Wasabi", S3Provider{Endpoint: "https://s3.wasabisys.com", Bucket: b.Name,
		AccessKey: "wasabi-id", SecretKey: "wasabi-key"}); err != nil {
		t.Fatal(err)
	}
	st.SetBackupTarget(ctx, store.BackupTarget{ServerID: "n-0000000002", Provider: "provider:1",
		Repository: "s3:https://s3.wasabisys.com/" + b.Name + "/x", Created: time.Now().Add(-24 * time.Hour)})
	return m, st
}

// A bucket counts as safe from a taken-over server only when it keeps old
// versions, the key can't erase them (the probe shows it), and they're
// kept long enough (SPEC.md §10.10).
func TestS3BucketKeepsWhatsDeleted(t *testing.T) {
	b := &s3fake.Bucket{Name: "b"}
	m, _ := s3Lab(t, b)
	ctx := context.Background()
	access := func() Access {
		os.Remove(m.s3ChecksFile()) // check again
		return m.BackupAccess(ctx, "n-0000000002", "provider:1")
	}
	if a := access(); !a.CanDelete || a.Versioned || a.Safe() {
		t.Errorf("no versions: %+v", a)
	}
	if len(b.Calls) != 1 {
		t.Errorf("without versions, nothing is written: %v", b.Calls)
	}
	// Versions, but the key can erase them: not safe.
	b.Versioning = "Enabled"
	if a := access(); !a.CanDelete || !a.Versioned || a.Safe() {
		t.Errorf("a key that can erase: %+v", a)
	}
	// A key that can't erase them, and no rule: kept for good.
	b.NoErase = true
	if a := access(); a.CanDelete || !a.HidesOnly || a.KeepsHidden != 0 || !a.Safe() {
		t.Errorf("a key that can't erase: %+v", a)
	}
	labID, _ := m.labID(ctx)
	probe := "roostack/" + labID + "/roostack-check"
	if _, ok := b.Current(probe); ok || b.Versions(probe) < 2 {
		t.Errorf("the probe is hidden, its versions kept (%d)", b.Versions(probe))
	}
	// A rule that erases old versions too soon.
	b.Lifecycle = `<LifecycleConfiguration><Rule><Status>Enabled</Status><Filter><Prefix>roostack/</Prefix></Filter>
	  <NoncurrentVersionExpiration><NoncurrentDays>7</NoncurrentDays></NoncurrentVersionExpiration></Rule></LifecycleConfiguration>`
	if a := access(); !a.HidesOnly || a.KeepsHidden != 7 || a.Safe() {
		t.Errorf("seven days: %+v", a)
	}
	b.Lifecycle = strings.Replace(b.Lifecycle, ">7<", ">30<", 1)
	if a := access(); !a.Safe() {
		t.Errorf("thirty days: %+v", a)
	}
	// The check holds (no probe on every page), until the key changes.
	calls := len(b.Calls)
	m.BackupAccess(ctx, "n-0000000002", "provider:1")
	if len(b.Calls) != calls {
		t.Error("a saved check is used")
	}
	if choices, _ := m.BackupChoices(ctx); len(choices) == 0 || !strings.Contains(choices[len(choices)-1].Note, "keeps what's deleted") {
		t.Errorf("choices = %+v", choices)
	}
	// Can't be asked (no such bucket): not counted.
	s3 := m.NewS3
	m.NewS3 = func(p S3Provider) *s3api.Client { c := s3(p); c.Bucket = "elsewhere"; return c }
	if a := access(); !a.CanDelete || a.Versioned {
		t.Errorf("no answer: %+v", a)
	}

	// The weekly prune checks again, and says so.
	m.NewS3 = s3
	empty := filepath.Join(t.TempDir(), "restic") // a repository with no backups
	os.WriteFile(empty, []byte("#!/bin/sh\necho '[]'\n"), 0o755)
	m.OpenRepo = func(url string, env []string) *backup.Repo { return &backup.Repo{Bin: empty, URL: url} }
	if err := m.PruneJob().Run(ctx, nil); err != nil {
		t.Fatal(err)
	}
	l, _ := m.Activity.Latest(activity.Backup)
	if log := strings.Join(l.Lines, "\n"); !strings.Contains(log, "Checking whether Wasabi keeps what's deleted") ||
		!strings.Contains(log, "Old versions are kept for 30 days") {
		t.Errorf("prune log:\n%s", log)
	}
}
