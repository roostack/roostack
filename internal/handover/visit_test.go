package handover

import (
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	"roostack.cloud/roostack/internal/store"
)

func TestVisitScan(t *testing.T) {
	log := filepath.Join(t.TempDir(), "access.log")
	at := time.Unix(1_800_000_000, 0)
	line := func(ts time.Time, ip, client, host string) string {
		return fmt.Sprintf(`{"level":"info","ts":%d.25,"logger":"http.log.access","msg":"handled request","request":{"remote_ip":%q,"client_ip":%q,"proto":"HTTP/2.0","method":"GET","host":%q,"uri":"/"},"status":200}`+"\n",
			ts.Unix(), ip, client, host)
	}
	write := func(s string) {
		f, err := os.OpenFile(log, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
		if err != nil {
			t.Fatal(err)
		}
		f.WriteString(s)
		f.Close()
	}
	scan := VisitScan{Log: log, Since: at}
	if seen, err := scan.Seen(); seen || err != nil {
		t.Fatalf("no log yet: %v %v", seen, err)
	}
	write(line(at.Add(-time.Minute), "203.0.113.9", "203.0.113.9", "photos.example.net") + // before the hand-over
		line(at.Add(time.Minute), "192.168.1.20", "192.168.1.20", "photos.example.net") + // at home
		line(at.Add(time.Minute), "100.96.0.2", "100.96.0.2", "photos.example.net") + // another server
		line(at.Add(time.Minute), "100.96.128.5", "100.96.128.5", "photos.example.net") + // a VPN device
		line(at.Add(time.Minute), "127.0.0.1", "127.0.0.1", "photos.example.net") +
		line(at.Add(time.Minute), "169.254.1.2", "169.254.1.2", "photos.example.net") + // this server, through rootless Podman
		line(at.Add(time.Minute), "198.51.100.7", "198.51.100.7", "203.0.113.1") + // a bot on the bare address
		"not json\n")
	if seen, err := scan.Seen(); seen || err != nil {
		t.Fatalf("nobody from outside: %v %v", seen, err)
	}
	read := scan.Offset
	write(`{"ts":`) // a line Caddy is still writing
	if seen, _ := scan.Seen(); seen || scan.Offset != read {
		t.Fatalf("half a line: %v, offset %d", seen, scan.Offset)
	}
	write(fmt.Sprintf(`%d,"request":{"remote_ip":"198.51.100.7","client_ip":"198.51.100.7","host":"photos.example.net:443"}}`+"\n", at.Add(2*time.Minute).Unix()))
	if seen, err := scan.Seen(); !seen || err != nil {
		t.Fatalf("a visitor from outside: %v %v", seen, err)
	}
	// Through an edge: the edge's address, the visitor's own as client_ip.
	os.Remove(log) // rolled over
	write(line(at.Add(3*time.Minute), "100.96.0.3", "198.51.100.8", "photos.example.net"))
	if seen, err := scan.Seen(); !seen || err != nil {
		t.Fatalf("through an edge, after a roll-over: %v %v", seen, err)
	}
}

func TestNoteReached(t *testing.T) {
	st, err := store.Open(filepath.Join(t.TempDir(), "roostack.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	n := Note{From: "nuc", To: "pi", At: time.Now(), Router: "192.168.1.30"}
	SaveNote(t.Context(), st, n)
	if _, ok := LoadNote(t.Context(), st); !ok {
		t.Fatal("the notice should show")
	}
	n.Reached = time.Now()
	SaveNote(t.Context(), st, n)
	if _, ok := LoadNote(t.Context(), st); ok {
		t.Error("a visitor from outside ends the notice")
	}
	n.TookBack, n.Why = true, "pi didn't answer"
	SaveNote(t.Context(), st, n)
	if _, ok := LoadNote(t.Context(), st); !ok {
		t.Error("a hand-over taken back isn't waiting for a visitor")
	}
}
