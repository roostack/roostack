package node

import (
	"bytes"
	"context"
	"io"
	"log/slog"
	"net/http/httptest"
	"net/netip"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"roostack.cloud/roostack/internal/config"
	"roostack.cloud/roostack/internal/nodeid"
)

// diskNode is a server with its folders on disk, which runs tar and find
// itself rather than in podman unshare.
func diskNode(t *testing.T) *Local {
	if runtime.GOOS != "linux" {
		t.Skip("uses GNU tar and find, as on the servers")
	}
	lab := config.Default()
	lab.Paths.ServicesDir, lab.Paths.MediaDir = filepath.Join(t.TempDir(), "services"), filepath.Join(t.TempDir(), "media")
	return &Local{Lab: lab, Launch: func(ctx context.Context, _ []string, _ string, args ...string) *exec.Cmd {
		return exec.CommandContext(ctx, args[1], args[2:]...)
	}}
}

type diskMover struct {
	*fakeNode
	l *Local
}

func (d diskMover) Mover() Mover { return d.l }

func putFile(t *testing.T, p, data string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(data), 0o644); err != nil {
		t.Fatal(err)
	}
}

// The lab API carries lists, comparisons, and named files.
func TestSyncDataRemote(t *testing.T) {
	ctrl, nodeID, lab := servers(t)
	src, dst := diskNode(t), diskNode(t)
	remote := func(l *Local) DataSyncer {
		api := &Server{Node: diskMover{&fakeNode{}, l}, ControllerID: "n-0000000001"}
		srv := httptest.NewUnstartedServer(api.Handler())
		srv.TLS, _ = nodeID.ServerTLS()
		srv.StartTLS()
		t.Cleanup(srv.Close)
		r, err := NewRemote(ctrl, nodeid.Identity{ID: "n-0000000002", Name: "vps"}, netip.MustParseAddr("100.96.0.2"), lab,
			slog.New(slog.NewTextHandler(io.Discard, nil)))
		if err != nil {
			t.Fatal(err)
		}
		r.URL = srv.URL
		d := SyncerOf(r)
		if d == nil {
			t.Fatal("the server's status doesn't say it can compare copies")
		}
		return d
	}
	ctx := context.Background()
	from, to := remote(src), remote(dst)
	d := src.DataDirs("immich")[0]
	putFile(t, filepath.Join(d, "a"), "one")
	putFile(t, filepath.Join(d, "in/b"), "two")
	var list bytes.Buffer
	if err := from.ListFiles(ctx, "immich", 0, &list); err != nil {
		t.Fatal(err)
	}
	if err := to.StartCopy(ctx, "immich", 0, bytes.NewReader(list.Bytes())); err != nil {
		t.Fatal(err)
	}
	compare := func() (names bytes.Buffer) {
		t.Helper()
		if err := to.CompareData(ctx, "immich", 0, bytes.NewReader(list.Bytes()), &names); err != nil {
			t.Fatal(err)
		}
		return names
	}
	names := compare()
	var data bytes.Buffer
	if err := from.ExportFiles(ctx, "immich", 0, &names, &data); err != nil {
		t.Fatal(err)
	}
	if err := dst.ImportData(ctx, "immich", 0, &data, 0); err != nil {
		t.Fatal(err)
	}
	if names := compare(); names.String() != "\x00" {
		t.Errorf("still differ: %q", names.String())
	}
	if b, _ := os.ReadFile(dst.DataDirs("immich")[0] + ".incoming/in/b"); string(b) != "two" {
		t.Errorf("in/b = %q", b)
	}

	// A list cut short deletes nothing, and says so.
	err := to.CompareData(ctx, "immich", 0, bytes.NewReader(list.Bytes()[:list.Len()-3]), io.Discard)
	if err == nil || !strings.Contains(err.Error(), "cut short") {
		t.Errorf("a list cut short: %v", err)
	}
	if names := compare(); names.String() != "\x00" {
		t.Errorf("after a list cut short: %q", names.String())
	}
}

// A server sends only what's in the folder.
func TestExportFilesStaysInside(t *testing.T) {
	n := diskNode(t)
	d := n.DataDirs("immich")[0]
	putFile(t, filepath.Join(d, "a"), "one")
	putFile(t, filepath.Join(filepath.Dir(d), "other", "secret"), "x")
	if err := os.Symlink("../other", filepath.Join(d, "link")); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"./link/secret", "./../other/secret", "/etc/passwd", "--checkpoint-action=exec=true", "a"} {
		var out bytes.Buffer
		if err := n.ExportFiles(context.Background(), "immich", 0, strings.NewReader(name+"\x00\x00"), &out); err == nil || out.Len() > 0 {
			t.Errorf("%s: sent %d bytes, err %v", name, out.Len(), err)
		}
	}
}

func TestReadListRefuses(t *testing.T) {
	entry := func(name string) string { return "f 644 1 1 3 1.5 1.5\x00" + name + "\x00\x00" }
	for name, list := range map[string]string{
		"no end":       entry("a"),
		"outside":      entry("../a") + "end\x00",
		"absolute":     entry("/a") + "end\x00",
		"not cleaned":  entry("a/../b") + "end\x00",
		"after end":    "end\x00" + entry("a"),
		"not a list":   "tar: error\x00end\x00",
		"empty answer": "",
	} {
		if err := readList(strings.NewReader(list), func(dataFile) error { return nil }); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	for in, want := range map[string]int64{"5.9": 5, "-5.5000000000": -6, "-5.0000000000": -5, "-0.5": -1, "7": 7} {
		if got, err := wholeSeconds(in); err != nil || got != want {
			t.Errorf("wholeSeconds(%s) = %d, %v", in, got, err)
		}
	}
}

// An older controller's way of finding what changed also sees a file that
// arrived with an old date, and deletes names with dots in them.
func TestOlderControllersCopy(t *testing.T) {
	n := diskNode(t)
	d := n.DataDirs("immich")[0]
	since := time.Now().Add(-time.Minute)
	putFile(t, filepath.Join(d, "old.jpg"), "photo")
	then := time.Now().AddDate(-5, 0, 0)
	os.Chtimes(filepath.Join(d, "old.jpg"), then, then)
	var data bytes.Buffer
	if err := n.ExportData(context.Background(), "immich", 0, since, &data); err != nil {
		t.Fatal(err)
	}
	if err := n.ImportData(context.Background(), "immich", 0, &data, 0); err != nil {
		t.Fatal(err)
	}
	putFile(t, d+".incoming/a..b", "x")
	if err := n.PruneData(context.Background(), "immich", 0, []string{"old.jpg"}); err != nil {
		t.Fatal(err)
	}
	if got, _ := n.list(context.Background(), d+".incoming"); !slices.Equal(got, []string{"old.jpg"}) {
		t.Errorf("copied %q", got)
	}
}
