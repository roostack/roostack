package manager

import (
	"context"
	"io"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"roostack.cloud/roostack/internal/activity"
	"roostack.cloud/roostack/internal/backup"
	"roostack.cloud/roostack/internal/backup/restictest"
	"roostack.cloud/roostack/internal/store"
	"roostack.cloud/roostack/internal/store/storetest"
)

// A service with a backup dated in the future, or one that turns up with a
// date from before the last look, keeps all its old backups until the
// Owner accepts the dates; other services' are removed as usual.
func TestWrongDatesKeepOldBackups(t *testing.T) {
	t.Parallel()
	bin := restictest.Bin(t)
	m, _ := newManager(t)
	m.Log = slog.New(slog.NewTextHandler(io.Discard, nil))
	m.Activity = activity.New()
	st := storetest.Open(t)
	m.BackupStore, m.Settings = st, st
	ctx := context.Background()
	dir := t.TempDir()
	key, file, url := filepath.Join(dir, "key"), filepath.Join(dir, "file"), filepath.Join(dir, "repo")
	os.WriteFile(key, []byte("a key"), 0o600)
	os.WriteFile(file, []byte("data"), 0o600)
	repo := &backup.Repo{Bin: bin, URL: url, PasswordFile: key, CacheDir: filepath.Join(dir, "cache")}
	m.OpenRepo = func(string, []string) *backup.Repo { return repo }
	if err := repo.Init(ctx); err != nil {
		t.Fatal(err)
	}
	if err := st.SetBackupTarget(ctx, store.BackupTarget{ServerID: m.Lab.NodeID, Provider: "local:" + url, Repository: url, Created: time.Now()}); err != nil {
		t.Fatal(err)
	}
	add := func(service string, at time.Time) {
		t.Helper()
		cmd := exec.Command(bin, "-r", url, "-p", key, "--cache-dir", repo.CacheDir, "backup", "-q", "--tag", "roostack,service="+service,
			"--time", at.Format("2006-01-02 15:04:05"), file)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("restic: %v %s", err, out)
		}
	}
	count := func(service string) int {
		t.Helper()
		snaps, err := repo.Snapshots(ctx, backup.ServiceTag(service))
		if err != nil {
			t.Fatal(err)
		}
		return len(snaps)
	}
	prune := func() {
		t.Helper()
		if err := m.PruneJob().Run(ctx, nil); err != nil {
			t.Fatal(err)
		}
	}
	// looked sets when the controller last looked, as if weeks had passed.
	looked := func(at time.Time) {
		t.Helper()
		if err := m.changeDates(ctx, url, func(d *repoDates) { d.Looked = at }); err != nil {
			t.Fatal(err)
		}
	}
	now := time.Now()
	noon := time.Date(now.Year(), now.Month(), now.Day(), 12, 0, 0, 0, time.Local).AddDate(0, 0, -40)

	// The first look has nothing to compare with: three of one day become two
	// (the newest that day, and the oldest of all).
	for _, s := range []string{"wiki", "photos"} {
		for h := range 3 {
			add(s, noon.Add(time.Duration(h)*time.Hour))
		}
	}
	prune()
	if count("wiki") != 2 || count("photos") != 2 || len(m.WrongDates(ctx)) != 0 {
		t.Fatalf("the first look: %d, %d, %+v", count("wiki"), count("photos"), m.WrongDates(ctx))
	}

	// Weeks later, the server is back after being off: its new backups are
	// dated later than the last look, however long ago that was.
	looked(noon.AddDate(0, 0, 3))
	for h := range 3 {
		add("wiki", noon.AddDate(0, 0, 30).Add(time.Duration(h)*time.Hour))
	}
	prune()
	if count("wiki") != 3 || len(m.WrongDates(ctx)) != 0 {
		t.Fatalf("after weeks off: %d, %+v", count("wiki"), m.WrongDates(ctx))
	}

	// One turns up dated before that look; another service's is in the
	// future; a third service's are fine.
	add("wiki", noon.Add(5*time.Hour))
	add("photos", now.AddDate(1, 0, 0))
	for h := range 3 {
		add("notes", now.Add(-time.Duration(h)*time.Second))
	}
	prune()
	found := m.WrongDates(ctx)
	if count("wiki") != 4 || count("photos") != 3 || count("notes") == 3 || len(found) != 1 || len(found[0].Backups) != 2 || found[0].Repository != url {
		t.Fatalf("wrong dates: %d, %d, %d, %+v", count("wiki"), count("photos"), count("notes"), found)
	}
	if l, _ := m.Activity.Latest(activity.Backup); !strings.Contains(strings.Join(l.Lines, "\n"), "2 backups have dates that don't make sense") {
		t.Errorf("the log: %q", l.Lines)
	}
	// The next look finds the same two, and no others.
	prune()
	if again := m.WrongDates(ctx); len(again) != 1 || len(again[0].Backups) != 2 {
		t.Errorf("the next look: %+v", again)
	}

	// Accepted: back to normal, for good.
	if err := m.AcceptDates(ctx, url); err != nil || len(m.WrongDates(ctx)) != 0 {
		t.Fatalf("accepting: %v, %+v", err, m.WrongDates(ctx))
	}
	prune()
	prune()
	if count("wiki") != 3 || len(m.WrongDates(ctx)) != 0 {
		t.Errorf("once accepted: %d, %+v", count("wiki"), m.WrongDates(ctx))
	}
	if err := m.AcceptDates(ctx, url); err != ErrNotFound {
		t.Errorf("nothing to accept: %v", err)
	}
}

func TestWrongDate(t *testing.T) {
	t.Parallel()
	now := time.Now()
	ago := func(d time.Duration) backup.Snapshot { return backup.Snapshot{ID: "x", Time: now.Add(-d)} }
	const day = 24 * time.Hour
	week := repoDates{Looked: now.Add(-7 * day)}
	for name, tt := range map[string]struct {
		d    repoDates
		s    backup.Snapshot
		want bool
	}{
		"nothing known yet":                 {repoDates{}, ago(400 * day), false},
		"since the last look":               {week, ago(6 * day), false},
		"a clock a few hours behind":        {week, ago(7*day + 5*time.Hour), false},
		"a clock a few hours ahead":         {week, ago(-5 * time.Hour), false},
		"long before the last look":         {week, ago(30 * day), true},
		"known":                             {repoDates{Looked: week.Looked, Known: []string{"x"}}, ago(30 * day), false},
		"in the future":                     {repoDates{}, ago(-3 * day), true},
		"was in the future":                 {repoDates{Looked: week.Looked, Wrong: &WrongDates{Backups: []WrongBackup{{ID: "x"}}}}, ago(day), true},
		"looked while this clock was ahead": {repoDates{Looked: now.Add(90 * day)}, ago(day), false},
	} {
		if got := tt.d.wrongDate(now)(tt.s); got != tt.want {
			t.Errorf("%s: %v", name, got)
		}
	}
}
