package backup

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"roostack.cloud/roostack/cloudapi"
	"roostack.cloud/roostack/internal/activity"
	"roostack.cloud/roostack/internal/backup/restictest"
	"roostack.cloud/roostack/internal/config"
	"roostack.cloud/roostack/internal/testwait"
)

// These tests run the real restic binary (restictest.Bin), against a
// repository in a temporary directory. newRepo's repository isn't made
// yet; testRepo's is, as Init makes it.
func newRepo(t *testing.T) *Repo {
	t.Helper()
	bin := restictest.Bin(t)
	dir := t.TempDir()
	pw := filepath.Join(dir, "key")
	if err := os.WriteFile(pw, []byte(testKey), 0o600); err != nil {
		t.Fatal(err)
	}
	return &Repo{Bin: bin, URL: filepath.Join(dir, "repo"), PasswordFile: pw, CacheDir: filepath.Join(dir, "cache")}
}

// testKey is the test repositories' recovery key.
const testKey = "test recovery key\n"

func testRepo(t *testing.T) *Repo {
	t.Helper()
	r := newRepo(t)
	restictest.Init(t, r.URL, testKey)
	return r
}

func writeFile(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestBackupRestoreRoundTrip(t *testing.T) {
	t.Parallel()
	r := newRepo(t)
	ctx := context.Background()

	if _, err := r.Snapshots(ctx); !errors.Is(err, ErrNoRepository) {
		t.Fatalf("before init: %v, want ErrNoRepository", err)
	}
	if err := r.Init(ctx); err != nil {
		t.Fatal(err)
	}
	if err := r.Init(ctx); err != nil {
		t.Fatalf("Init must be idempotent: %v", err)
	}

	src := t.TempDir()
	writeFile(t, filepath.Join(src, "data", "photo.jpg"), strings.Repeat("jpeg", 1000))
	writeFile(t, filepath.Join(src, "data", "db.sqlite3"), "live database (excluded)")
	writeFile(t, filepath.Join(src, "db-dump", "main.sqlite3"), "consistent copy")

	var progress int
	sum, err := r.Backup(ctx, BackupOptions{
		Paths:      []string{src},
		Excludes:   []string{filepath.Join(src, "data", "db.sqlite3")},
		Tags:       []string{"roostack", "service:vaultwarden"},
		Host:       "roostack-test",
		OnProgress: func(Progress) { progress++ },
	})
	if err != nil {
		t.Fatal(err)
	}
	if sum.SnapshotID == "" || sum.FilesNew != 2 {
		t.Errorf("summary = %+v, want 2 new files", sum)
	}
	if stored, err := r.Stored(ctx); err != nil || stored == 0 || stored > 1<<20 {
		t.Errorf("stored = %d, %v", stored, err)
	}

	snaps, err := r.Snapshots(ctx, "service:vaultwarden")
	if err != nil || len(snaps) != 1 {
		t.Fatalf("snapshots: %v %v", snaps, err)
	}
	if other, _ := r.Snapshots(ctx, "service:immich"); len(other) != 0 {
		t.Error("tag filter not applied")
	}

	target := t.TempDir()
	if err := r.Restore(ctx, snaps[0].ID, target); err != nil {
		t.Fatal(err)
	}
	restored := filepath.Join(target, src)
	if got, err := os.ReadFile(filepath.Join(restored, "db-dump", "main.sqlite3")); err != nil || string(got) != "consistent copy" {
		t.Errorf("restored dump: %q %v", got, err)
	}
	if _, err := os.Stat(filepath.Join(restored, "data", "db.sqlite3")); !os.IsNotExist(err) {
		t.Error("excluded live database was backed up")
	}

	if err := r.Check(ctx, "100%"); err != nil {
		t.Errorf("check: %v", err)
	}
	if _, err := r.Forget(ctx, DefaultRetention); err != nil {
		t.Errorf("forget: %v", err)
	}
}

func TestBackupCancelled(t *testing.T) {
	t.Parallel()
	r := testRepo(t)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := r.Backup(ctx, BackupOptions{Paths: []string{t.TempDir()}}); !errors.Is(err, context.Canceled) {
		t.Errorf("err = %v, want context.Canceled", err)
	}
}

func TestParseBackupOutput(t *testing.T) {
	out := `{"message_type":"status","percent_done":0.5,"total_bytes":200,"bytes_done":100,"seconds_remaining":7}
warning: not json
{"message_type":"summary","snapshot_id":"abc","files_new":3,"data_added":42,"total_duration":1.5}
`
	var got []Progress
	sum, err := parseBackupOutput(strings.NewReader(out), func(p Progress) { got = append(got, p) })
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || got[0].PercentDone != 50 || got[0].SecondsRemaining != 7 {
		t.Errorf("progress = %+v", got)
	}
	if sum.SnapshotID != "abc" || sum.FilesNew != 3 || sum.DataAdded != 42 || sum.Duration.Seconds() != 1.5 {
		t.Errorf("summary = %+v", sum)
	}
}

func TestAddKey(t *testing.T) {
	t.Parallel()
	r := testRepo(t)
	ctx := context.Background()
	if _, err := r.AddKey(ctx, "server key", "n-0000000002"); err != nil {
		t.Fatal(err)
	}
	// The server opens the repository with its own key.
	other := *r
	other.PasswordFile = filepath.Join(t.TempDir(), "server")
	os.WriteFile(other.PasswordFile, []byte("server key\n"), 0o600)
	if _, err := other.Snapshots(ctx); err != nil {
		t.Errorf("server key: %v", err)
	}
}

// Replacing a key (a recovery key change, SPEC.md §6.9): add the new one,
// remove the old one with it; the old one no longer opens the repository.
func TestReplaceKey(t *testing.T) {
	t.Parallel()
	r := testRepo(t)
	ctx := context.Background()
	old, err := r.CurrentKey(ctx)
	if err != nil || old == "" {
		t.Fatalf("current key: %q %v", old, err)
	}
	if _, err := r.AddKey(ctx, "new recovery key", "recovery"); err != nil {
		t.Fatal(err)
	}
	next := *r
	next.PasswordFile = filepath.Join(t.TempDir(), "new")
	os.WriteFile(next.PasswordFile, []byte("new recovery key\n"), 0o600)
	if err := r.RemoveKey(ctx, old); err == nil {
		t.Error("restic should refuse to remove the key in use")
	}
	if err := next.RemoveKey(ctx, old); err != nil {
		t.Fatal(err)
	}
	keys, err := next.Keys(ctx)
	if err != nil || len(keys) != 1 || !keys[0].Current || keys[0].UserName != "recovery" {
		t.Errorf("keys: %+v %v", keys, err)
	}
	if _, err := r.Snapshots(ctx); err == nil {
		t.Error("the old key still opens the repository")
	}
}

// The new key's file is next to the key file, not in /tmp: restic for a
// drive runs outside Roostack's sandbox, which has a private /tmp (found
// on VM1: "…/tmp/roostack-key-… does not exist").
func TestAddKeyFileVisibleOutsideSandbox(t *testing.T) {
	t.Parallel()
	r := testRepo(t)
	ctx := context.Background()
	var keyArg string
	r.Launch = func(ctx context.Context, env []string, name string, args ...string) *exec.Cmd {
		for i, a := range args {
			if a == "--new-password-file" && i+1 < len(args) {
				keyArg = args[i+1]
			}
		}
		return DirectLaunch(ctx, env, name, args...)
	}
	if _, err := r.AddKey(ctx, "another key", "recovery"); err != nil {
		t.Fatal(err)
	}
	if filepath.Dir(keyArg) != filepath.Dir(r.PasswordFile) {
		t.Errorf("new key file %s, want it next to %s", keyArg, r.PasswordFile)
	}
	if _, err := os.Stat(keyArg); !os.IsNotExist(err) {
		t.Error("the new key's file should be removed afterwards")
	}
}

// TestCredentials: credentials that can't be had stop the command before
// it runs (restic never starts without its keys); those that can are in
// its environment.
func TestCredentials(t *testing.T) {
	r := &Repo{Bin: "/bin/sh", URL: "/nowhere", Credentials: func(context.Context) (cloudapi.StorageKeys, error) {
		return cloudapi.StorageKeys{}, errors.New("Cloud is out of reach")
	}}
	if _, err := r.run(context.Background(), "-c", "echo ran"); err == nil || !strings.Contains(err.Error(), "getting this backup's keys") {
		t.Errorf("without keys: %v", err)
	}
	r.Credentials = func(context.Context) (cloudapi.StorageKeys, error) {
		return cloudapi.StorageKeys{SessionToken: "tok", Expires: time.Now().Add(time.Hour)}, nil
	}
	out, err := r.run(context.Background(), "-c", "echo $AWS_SESSION_TOKEN")
	if err != nil || strings.TrimSpace(string(out)) != "tok" {
		t.Errorf("with keys: %q %v", out, err)
	}
}

// TestKeysRanOut: a command that fails once its keys have run out runs
// again at once with new ones, a backup saying so; one that fails while
// its keys are still good, or fails again, doesn't.
func TestKeysRanOut(t *testing.T) {
	// A pretend restic: refused with the old keys, a backup's summary with
	// new ones.
	bin := filepath.Join(t.TempDir(), "restic")
	os.WriteFile(bin, []byte("#!/bin/sh\n[ \"$AWS_SESSION_TOKEN\" = new ] || { echo 'Forbidden: 403' >&2; exit 1; }\n"+
		"echo '{\"message_type\":\"summary\",\"snapshot_id\":\"abc\",\"files_new\":2}'\n"), 0o755)
	// The keys fetched, in turn: first those given, then new ones.
	var fetched []string
	var source func() cloudapi.StorageKeys
	keys := func(token string, expires time.Time) {
		fetched = nil
		source = func() cloudapi.StorageKeys {
			if len(fetched) > 0 {
				token, expires = "new", time.Now().Add(12*time.Hour)
			}
			fetched = append(fetched, token)
			return cloudapi.StorageKeys{SessionToken: token, Expires: expires}
		}
	}
	repo := &Repo{Bin: bin, URL: "/nowhere", Credentials: func(context.Context) (cloudapi.StorageKeys, error) { return source(), nil }}
	ctx := context.Background()

	keys("old", time.Now().Add(-time.Second)) // ran out
	newKeys := 0
	sum, err := repo.Backup(ctx, BackupOptions{Paths: []string{"/x"}, OnNewKeys: func() { newKeys++ }})
	if err != nil || sum.SnapshotID != "abc" || newKeys != 1 || len(fetched) != 2 {
		t.Errorf("a backup whose keys ran out: %+v %v, told %d times, keys %v", sum, err, newKeys, fetched)
	}
	keys("old", time.Now().Add(30*time.Second)) // about to
	if _, err := repo.run(ctx, "snapshots"); err != nil || len(fetched) != 2 {
		t.Errorf("a command whose keys were about to run out: %v, keys %v", err, fetched)
	}
	keys("old", time.Now().Add(time.Hour)) // still good: a real refusal
	if _, err := repo.Backup(ctx, BackupOptions{Paths: []string{"/x"}}); err == nil || len(fetched) != 1 {
		t.Errorf("refused with good keys: %v, keys %v", err, fetched)
	}
	// New keys refused too: tried only once more.
	fetched = nil
	source = func() cloudapi.StorageKeys {
		fetched = append(fetched, "old")
		return cloudapi.StorageKeys{SessionToken: "old", Expires: time.Now().Add(-time.Second)}
	}
	if _, err := repo.run(ctx, "snapshots"); err == nil || len(fetched) != 2 {
		t.Errorf("new keys refused too: %v, keys %v", err, fetched)
	}
}

// A restic that's killed leaves its lock behind, which blocks a prune
// until Unlock clears it; a running restic's lock stays
// (docs/ASSUMPTIONS.md N1).
func TestUnlockClearsStaleLocks(t *testing.T) {
	t.Parallel()
	r := testRepo(t)
	ctx := context.Background()
	// A backup reading from stdin holds its lock until stdin closes.
	cmd := r.command(ctx, "backup", "--stdin", "--stdin-filename", "x")
	stdin, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	defer stdin.Close()
	locks := filepath.Join(r.URL, "locks")
	testwait.For(t, 10*time.Second, func() bool { // the backup has locked the repository
		entries, _ := os.ReadDir(locks)
		return len(entries) > 0
	})
	if n, err := r.Unlock(ctx); err != nil || n != 0 {
		t.Errorf("a running backup's lock must stay: removed %d, %v", n, err)
	}
	cmd.Process.Kill()
	cmd.Wait()
	if _, err := r.Forget(ctx, DefaultRetention); !errors.Is(err, ErrLocked) {
		t.Fatalf("a killed backup's lock blocks a prune: %v", err)
	}
	if n, err := r.Unlock(ctx); err != nil || n != 1 {
		t.Errorf("Unlock = %d, %v; want 1 removed", n, err)
	}
	if _, err := r.Forget(ctx, DefaultRetention); err != nil {
		t.Errorf("prune after Unlock: %v", err)
	}
}

// A key hint makes restic try only the server's own key, so a key someone
// added can't stop or slow an open (ASSUMPTIONS O5, O6).
func TestKeyHint(t *testing.T) {
	t.Parallel()
	r := testRepo(t)
	ctx := context.Background()
	// Made before hints were kept: the first command asks restic once.
	want, err := r.CurrentKey(ctx)
	if err != nil {
		t.Fatal(err)
	}
	r.Hints = &KeyHints{File: filepath.Join(t.TempDir(), "hints.json")}
	if _, err := r.Snapshots(ctx); err != nil {
		t.Fatal(err)
	}
	password, _ := os.ReadFile(r.PasswordFile)
	if got := r.Hints.Get(r.URL, password); got != want {
		t.Errorf("looked-up hint = %q, want %q", got, want)
	}

	// A new repository and a key added to it are noted as they're made.
	made := newRepo(t)
	made.Hints = r.Hints
	if err := made.Init(ctx); err != nil {
		t.Fatal(err)
	}
	mine, _ := os.ReadFile(made.PasswordFile)
	if id, _ := made.CurrentKey(ctx); id == "" || made.Hints.Get(made.URL, mine) != id {
		t.Errorf("Init's hint = %q, key %q", made.Hints.Get(made.URL, mine), id)
	}
	added, err := made.AddKey(ctx, "server key", "n-0000000002")
	if err != nil || added == "" || made.Hints.Get(made.URL, []byte("server key\n")) != added {
		t.Errorf("AddKey: %q %v, hint %q", added, err, made.Hints.Get(made.URL, []byte("server key")))
	}

	// A key restic refuses (scrypt needing 4 GiB), named to sort first:
	// without the hint restic may read it and give up; with it, never.
	junk := `{"created":"2026-10-17T00:00:00Z","username":"x","hostname":"x","kdf":"scrypt","N":4194304,"r":8,"p":1,` +
		`"salt":"AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA==","data":"AAAA"}`
	writeFile(t, filepath.Join(r.URL, "keys", strings.Repeat("0", 64)), junk)
	if _, err := r.Snapshots(ctx); err != nil {
		t.Errorf("with the hint: %v", err)
	}
	var env []string
	r.Launch = func(ctx context.Context, e []string, name string, args ...string) *exec.Cmd {
		env = e
		return DirectLaunch(ctx, e, name, args...)
	}
	r.Snapshots(ctx)
	if !slices.Contains(env, "RESTIC_KEY_HINT="+want) {
		t.Errorf("env = %v", env)
	}

	// Hints that aren't key IDs are refused.
	if err := r.Hints.Set(r.URL, password, "abc; rm -rf /"); err == nil {
		t.Error("a hint that isn't an ID was taken")
	}
}

// A full-lab restore learns each repository's key once (LearnKey) and
// keeps it (Add); a hint that's wrong only means restic tries every key.
func TestLearnKey(t *testing.T) {
	t.Parallel()
	r := testRepo(t)
	ctx := context.Background()
	if _, err := r.AddKey(ctx, "a server's key", "n-0000000002"); err != nil {
		t.Fatal(err)
	}
	want, err := r.CurrentKey(ctx)
	if err != nil {
		t.Fatal(err)
	}
	var commands [][]string
	r.Launch = func(ctx context.Context, env []string, name string, args ...string) *exec.Cmd {
		commands = append(commands, args)
		return DirectLaunch(ctx, env, name, args...)
	}
	r.Hints = &KeyHints{File: filepath.Join(t.TempDir(), "hints.json")}
	if err := r.LearnKey(ctx); err != nil {
		t.Fatal(err)
	}
	password, _ := os.ReadFile(r.PasswordFile)
	if got := r.Hints.Get(r.URL, password); got != want || len(commands) != 1 || commands[0][0] != "key" {
		t.Errorf("learned %q (want %q) with %v", got, want, commands)
	}
	if err := r.LearnKey(ctx); err != nil || len(commands) != 1 {
		t.Errorf("known already: %v, %v", err, commands)
	}

	// The open's own error, and nothing recorded.
	wrong := *r
	wrong.PasswordFile = filepath.Join(t.TempDir(), "wrong")
	writeFile(t, wrong.PasswordFile, "another lab's key\n")
	if err := wrong.LearnKey(ctx); !errors.Is(err, ErrWrongKey) {
		t.Errorf("wrong key: %v", err)
	}
	if r.Hints.Get(r.URL, []byte("another lab's key")) != "" {
		t.Error("a key that doesn't open it got a hint")
	}
	none := *r
	none.URL = filepath.Join(t.TempDir(), "nothing")
	if err := none.LearnKey(ctx); !errors.Is(err, ErrNoRepository) {
		t.Errorf("no repository: %v", err)
	}

	// A stale hint (no such key, or another key) still opens it.
	server, _ := r.Keys(ctx)
	for _, k := range server {
		if k.ID == want {
			continue
		}
		for _, stale := range []string{strings.Repeat("e", 64), k.ID} {
			r.Hints.Set(r.URL, password, stale)
			if _, err := r.Snapshots(ctx); err != nil {
				t.Errorf("with the stale hint %s: %v", stale[:8], err)
			}
		}
	}

	// Add keeps another file's hints over these, and skips what isn't an ID.
	learned := &KeyHints{File: filepath.Join(t.TempDir(), "learned.json")}
	learned.Set(r.URL, password, want)
	learned.Set("/elsewhere", password, "abcdef0123456789")
	if err := r.Hints.Add(learned); err != nil {
		t.Fatal(err)
	}
	if r.Hints.Get(r.URL, password) != want || r.Hints.Get("/elsewhere", password) != "abcdef0123456789" {
		t.Errorf("after Add: %q %q", r.Hints.Get(r.URL, password), r.Hints.Get("/elsewhere", password))
	}
	info, err := os.Stat(r.Hints.File)
	if err != nil || info.Mode().Perm() != 0o600 {
		t.Errorf("hints file: %v %v", info, err)
	}
}

// policyKeeps is what 7 daily, 4 weekly and 6 monthly keep of one group's
// times: the newest of each of the last days, weeks and months that have
// any, and the oldest of all while one of those isn't full (restic's
// rule).
func policyKeeps(times []time.Time) map[int64]bool {
	times = slices.SortedFunc(slices.Values(times), func(a, b time.Time) int { return b.Compare(a) })
	kept := map[int64]bool{}
	for _, b := range []struct {
		n   int
		key func(time.Time) string
	}{
		{7, func(t time.Time) string { return t.Format("2006-01-02") }},
		{4, func(t time.Time) string { y, w := t.ISOWeek(); return fmt.Sprint(y, w) }},
		{6, func(t time.Time) string { return t.Format("2006-01") }},
	} {
		last := ""
		for i, t := range times {
			if k := b.key(t); b.n > 0 && (k != last || i == len(times)-1) {
				kept[t.Unix()], last = true, k
				b.n--
			}
		}
	}
	return kept
}

// Forget keeps 7 daily, 4 weekly and 6 monthly of each service and of the
// server itself, tagged as the job tags them (each run differently), and
// removes nothing else.
func TestForgetKeepsThePolicyOfEachGroup(t *testing.T) {
	t.Parallel()
	r := testRepo(t)
	ctx := context.Background()
	src := filepath.Join(t.TempDir(), "file")
	writeFile(t, src, "data")
	paths := config.Paths{StateDir: t.TempDir()}

	type made struct {
		at   time.Time
		host string
		tags []string
	}
	var all []made
	// run adds a run's snapshots, tagged by the job's own code.
	run := func(at time.Time, host string, gen int, server bool, services ...string) {
		plan := Plan{}
		if server {
			plan.Paths = []string{src}
		}
		for _, s := range services {
			plan.Services = append(plan.Services, ServicePlan{Name: s, Paths: []string{src}})
		}
		snaps, err := JobDeps{Paths: paths}.snapshots(ctx, plan, RunTag(at), GenTag(gen))
		if err != nil {
			t.Fatal(err)
		}
		for _, s := range snaps {
			all = append(all, made{at, host, s.tags})
		}
	}
	day := func(d int) time.Time { return time.Date(2026, 3, 2+d, 2, 0, 0, 0, time.Local) }
	// A server's nights, until another replaced it (and the lab was
	// restored there, so its generation is newer).
	for d := range 12 {
		host, gen := "old", 0
		if d >= 8 {
			host, gen = "new", 1
		}
		run(day(d), host, gen, true, "photos")
	}
	// Two more the same day: before an update, and Back up now.
	run(day(5).Add(8*time.Hour), "old", 0, true, "photos")
	run(day(11).Add(9*time.Hour), "new", 1, true, "photos")
	// Services that are no longer backed up, one with a name that starts
	// with another's.
	run(day(-90), "old", 0, false, "photos-old", "wiki")
	run(day(-89), "old", 0, false, "photos-old", "wiki")
	run(day(-60), "gone", 0, false, "wiki")
	// Not Roostack's to remove: someone's own, two on one day, with and
	// without its tag.
	var others []made
	for _, tags := range [][]string{nil, {"mine"}, {TagRoostack}} {
		others = append(others, made{day(-200), "laptop", tags}, made{day(-200).Add(time.Hour), "laptop", tags})
	}

	var wg sync.WaitGroup
	limit := make(chan struct{}, 6)
	for _, m := range slices.Concat(all, others) {
		wg.Go(func() {
			limit <- struct{}{}
			defer func() { <-limit }()
			args := []string{"backup", "--quiet", "--time", m.at.Format("2006-01-02 15:04:05"), "--host", m.host}
			for _, tag := range m.tags {
				args = append(args, "--tag", tag)
			}
			if _, err := r.run(ctx, append(args, src)...); err != nil {
				t.Error(err)
			}
		})
	}
	wg.Wait()
	for range 2 { // the marks fences leave, more than one a day
		if err := r.MarkRemoved(ctx, "old"); err != nil {
			t.Fatal(err)
		}
		if err := r.MarkPromoted(ctx, "new"); err != nil {
			t.Fatal(err)
		}
	}

	group := func(tags []string) string {
		s := Snapshot{Tags: tags}
		if s.Service() == "" && !hasTag(s, TagServer) {
			return ""
		}
		return cmp.Or(s.Service(), TagServer)
	}
	times := map[string][]time.Time{}
	for _, m := range all {
		times[group(m.tags)] = append(times[group(m.tags)], m.at)
	}
	want := map[string]map[int64]bool{}
	keep := 0
	for name, ts := range times {
		want[name] = policyKeeps(ts)
		keep += len(want[name])
	}
	if len(want["wiki"]) != 3 || len(want["photos-old"]) != 2 || len(want["photos"]) >= len(times["photos"]) {
		t.Fatalf("the test's own policy: %v", want)
	}

	n, err := r.Forget(ctx, DefaultRetention)
	if err != nil {
		t.Fatal(err)
	}
	if n != len(all)-keep {
		t.Errorf("removed %d, want %d of %d", n, len(all)-keep, len(all))
	}
	snaps, err := r.Snapshots(ctx)
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]map[int64]bool{}
	left := 0
	for _, s := range snaps {
		g := group(s.Tags)
		if g == "" {
			left++
			continue
		}
		if got[g] == nil {
			got[g] = map[int64]bool{}
		}
		got[g][s.Time.Unix()] = true
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("kept %v\nwant %v", got, want)
	}
	if left != len(others)+4 {
		t.Errorf("%d snapshots of no service or server left, want all %d", left, len(others)+4)
	}
	if err := r.Check(ctx, "100%"); err != nil {
		t.Errorf("check: %v", err)
	}
	// Nothing more goes the next week if no new backups were made.
	if n, err := r.Forget(ctx, DefaultRetention); n != 0 || err != nil {
		t.Errorf("again: removed %d, %v", n, err)
	}
}

// One service whose old backups can't be removed doesn't keep the
// others', and is reported.
func TestForgetContinuesPastAFailedGroup(t *testing.T) {
	t.Parallel()
	r := testRepo(t)
	ctx := context.Background()
	src := filepath.Join(t.TempDir(), "file")
	writeFile(t, src, "data")
	for _, name := range []string{"a", "b"} {
		for range 3 { // on one day: the policy keeps the newest and the oldest
			if _, err := r.Backup(ctx, BackupOptions{Paths: []string{src}, Tags: []string{TagRoostack, ServiceTag(name), RunTag(time.Now())}}); err != nil {
				t.Fatal(err)
			}
		}
	}
	real := r.Bin
	r.Bin = filepath.Join(t.TempDir(), "restic")
	script := "#!/bin/sh\ncase \"$*\" in forget*service=a*) echo broken >&2; exit 1;; esac\nexec '" + real + "' \"$@\"\n"
	if err := os.WriteFile(r.Bin, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	n, err := r.Forget(ctx, DefaultRetention)
	if n != 1 || err == nil || !strings.Contains(err.Error(), "removing old backups of a: ") || strings.Contains(err.Error(), "of b") {
		t.Errorf("removed %d, %v; want b's one, and a's error", n, err)
	}
	for name, want := range map[string]int{"a": 3, "b": 2} {
		if snaps, _ := r.Snapshots(ctx, ServiceTag(name)); len(snaps) != want {
			t.Errorf("%s has %d backups, want %d", name, len(snaps), want)
		}
	}
}

// killedCheck leaves the lock of a check that was killed: an exclusive
// one, as a prune's is.
func killedCheck(t *testing.T, r *Repo) {
	t.Helper()
	big := filepath.Join(t.TempDir(), "big")
	if err := os.WriteFile(big, random(300_000)(), 0o644); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	if _, err := r.Backup(ctx, BackupOptions{Paths: []string{big}}); err != nil {
		t.Fatal(err)
	}
	// Slow enough to be killed while it reads the data back.
	cmd := r.command(ctx, "check", "--read-data", "--limit-download", "2")
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	testwait.For(t, 30*time.Second, func() bool {
		// restic writes a lock as <name>-tmp-<number>, then renames it.
		entries, _ := os.ReadDir(filepath.Join(r.URL, "locks"))
		return slices.ContainsFunc(entries, func(e os.DirEntry) bool { return !strings.Contains(e.Name(), "-tmp-") })
	})
	cmd.Process.Kill()
	cmd.Wait()
	if _, err := r.Snapshots(ctx); !errors.Is(err, ErrLocked) {
		t.Fatalf("a killed check's lock blocks everything: %v", err)
	}
}

// A backup clears the lock of a check or prune that was killed, and goes
// ahead; a lock still in use stays, and the backup says it's locked.
func TestBackupClearsStaleLock(t *testing.T) {
	t.Parallel()
	r := testRepo(t)
	killedCheck(t, r)
	paths := config.Paths{StateDir: t.TempDir()}
	writeFile(t, filepath.Join(paths.StateDir, "lab.yaml"), "domain: x")
	d := JobDeps{Repo: r, Preparer: &Preparer{}, Paths: paths, Host: "test",
		DumpState: func(_ context.Context, path string) error { writeFile(t, path, "db copy"); return nil },
		Plan:      func() (Plan, error) { return LabPlan(paths, nil), nil }}
	if _, err := Run(context.Background(), d, nopReporter{}); err != nil {
		t.Errorf("the backup after a killed check: %v", err)
	}

	// Locked whatever unlock does: one unlock, one more try.
	log := filepath.Join(t.TempDir(), "log")
	busy := *r
	busy.Bin = filepath.Join(t.TempDir(), "restic")
	script := "#!/bin/sh\necho $1 >>'" + log + "'\n[ $1 = unlock ] || exit 11\n"
	if err := os.WriteFile(busy.Bin, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	d.Repo = &busy
	if _, err := Run(context.Background(), d, nopReporter{}); !errors.Is(err, ErrLocked) {
		t.Errorf("a repository in use: %v", err)
	}
	if got, _ := os.ReadFile(log); string(got) != "cat\nunlock\ncat\n" {
		t.Errorf("ran %q", got)
	}
}

// The weekly maintenance clears stale locks first, here and at the
// copies, also where the controller does the pruning.
func TestMaintenanceClearsStaleLocks(t *testing.T) {
	t.Parallel()
	for _, elsewhere := range []bool{false, true} {
		main, extra := testRepo(t), testRepo(t)
		killedCheck(t, main)
		killedCheck(t, extra)
		s := &Service{PrunedElsewhere: elsewhere, Activity: activity.New(),
			Deps: &JobDeps{Repo: main, Copies: []Copy{{Name: "c", Title: "a copy", Repo: extra}}}}
		if err := s.maintain(context.Background(), nopReporter{}); err != nil {
			t.Errorf("pruned elsewhere %v: %v", elsewhere, err)
		}
	}
}
