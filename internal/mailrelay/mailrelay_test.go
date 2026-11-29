package mailrelay

import (
	"bufio"
	"context"
	"encoding/base64"
	"errors"
	"io"
	"log/slog"
	"net"
	"net/netip"
	"strings"
	"sync"
	"testing"

	"github.com/emersion/go-sasl"
	"github.com/emersion/go-smtp"
)

// fakeDeliverer refuses the addresses in refuse at RCPT, and fails or
// refuses whole emails as set; it keeps what it delivered.
type fakeDeliverer struct {
	mu        sync.Mutex
	refuse    map[string]string
	refuseAll string
	fail      bool
	sent      []Message
}

func (f *fakeDeliverer) Allow(_ context.Context, service, to string) error {
	if why := f.refuse[to]; why != "" {
		return &Refusal{Reason: why}
	}
	return nil
}

func (f *fakeDeliverer) Deliver(_ context.Context, m Message) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	switch {
	case f.refuseAll != "":
		return &Refusal{Reason: f.refuseAll}
	case f.fail:
		return errors.New("the mail server is down")
	}
	f.sent = append(f.sent, m)
	return nil
}

func start(t *testing.T, d Deliverer) (*Server, string) {
	t.Helper()
	reads := 0
	s := &Server{Deliver: d, Log: slog.New(slog.NewTextHandler(io.Discard, nil)),
		Password: func(_ context.Context, service string) ([]byte, error) {
			reads++
			if service == "forgejo" {
				return []byte("s3cret\n"), nil
			}
			return nil, errors.New("no such secret")
		}}
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	go s.Serve(ctx, l)
	return s, l.Addr().String()
}

func send(t *testing.T, addr string, auth sasl.Client, to []string, msg string) error {
	t.Helper()
	c, err := smtp.Dial(addr)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	if auth != nil {
		if err := c.Auth(auth); err != nil {
			return err
		}
	}
	return c.SendMail("forgejo@lab.example.com", to, strings.NewReader(msg))
}

const msg = "From: Forgejo <forgejo@lab.example.com>\r\nTo: sam@example.com\r\nSubject: A new issue\r\n\r\nSomeone opened an issue.\r\n"

// A service logs in with its own name and password (PLAIN or LOGIN),
// and its email is delivered as it sent it; a wrong password, no login,
// a refused recipient, a refused email and one that couldn't go now are
// each answered as SMTP says, and kept for the service's page.
func TestServer(t *testing.T) {
	d := &fakeDeliverer{refuse: map[string]string{"stranger@example.com": "stranger@example.com isn't one of this lab's people."}}
	s, addr := start(t, d)

	if err := send(t, addr, sasl.NewPlainClient("", "forgejo", "wrong"), []string{"sam@example.com"}, msg); err == nil || !strings.Contains(err.Error(), "535") {
		t.Errorf("a wrong password: %v", err)
	}
	if err := send(t, addr, sasl.NewPlainClient("", "nobody", "s3cret"), []string{"sam@example.com"}, msg); err == nil {
		t.Error("a service with no secret logged in")
	}
	if err := send(t, addr, nil, []string{"sam@example.com"}, msg); err == nil || !strings.Contains(err.Error(), "authenticate") {
		t.Errorf("without a login: %v", err)
	}
	if err := send(t, addr, sasl.NewPlainClient("", "forgejo", "s3cret"), []string{"sam@example.com"}, msg); err != nil {
		t.Fatalf("PLAIN: %v", err)
	}
	if err := send(t, addr, sasl.NewLoginClient("forgejo", "s3cret"), []string{"sam@example.com", "kim@example.com"}, msg); err != nil {
		t.Fatalf("LOGIN: %v", err)
	}
	if len(d.sent) != 2 || d.sent[0].Service != "forgejo" || d.sent[0].From != "forgejo@lab.example.com" ||
		!strings.Contains(string(d.sent[0].Data), "Subject: A new issue") || len(d.sent[1].To) != 2 {
		t.Fatalf("delivered %+v", d.sent)
	}

	err := send(t, addr, sasl.NewPlainClient("", "forgejo", "s3cret"), []string{"stranger@example.com"}, msg)
	if err == nil || !strings.Contains(err.Error(), "550") || !strings.Contains(err.Error(), "isn't one of this lab's people") {
		t.Errorf("a refused recipient: %v", err)
	}
	d.refuseAll = "Roostack can't send email yet."
	if err := send(t, addr, sasl.NewPlainClient("", "forgejo", "s3cret"), []string{"sam@example.com"}, msg); err == nil || !strings.Contains(err.Error(), "554") {
		t.Errorf("a refused email: %v", err)
	}
	d.refuseAll, d.fail = "", true
	if err := send(t, addr, sasl.NewPlainClient("", "forgejo", "s3cret"), []string{"sam@example.com"}, msg); err == nil || !strings.Contains(err.Error(), "451") {
		t.Errorf("an email that couldn't go now: %v", err)
	}

	ev := s.Recent().For("forgejo")
	if len(ev) != 5 || ev[0].Failed == "" || ev[1].Refused != "Roostack can't send email yet." || !strings.Contains(ev[2].Refused, "isn't one of") ||
		ev[3].Subject != "A new issue" || ev[3].Refused != "" {
		t.Errorf("recent: %+v", ev)
	}
}

// Only this server's own addresses and the lab's servers may connect.
func TestAllowedPeer(t *testing.T) {
	s := &Server{Local: func(a netip.Addr) bool { return a == netip.MustParseAddr("10.0.2.15") }}
	for addr, want := range map[string]bool{"10.0.2.15:4000": true, "100.96.0.5:4000": true, "127.0.0.1:4000": true,
		"192.168.1.20:4000": false, "203.0.113.9:4000": false, "100.96.128.2:4000": false} {
		a, _ := net.ResolveTCPAddr("tcp", addr)
		if got := s.allowedPeer(a); got != want {
			t.Errorf("%s: %v", addr, got)
		}
	}
}

// An app that ends its lines with LF alone (BusyBox's sendmail) still
// gets its email through, with CRLF passed on.
func TestBareLF(t *testing.T) {
	d := &fakeDeliverer{}
	_, addr := start(t, d)
	c, err := net.Dial("tcp", addr)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	r := bufio.NewReader(c)
	expect := func(code string) {
		t.Helper()
		for {
			line, err := r.ReadString('\n')
			if err != nil {
				t.Fatalf("waiting for %s: %v", code, err)
			}
			if !strings.HasPrefix(line, code) {
				t.Fatalf("wanted %s, got %q", code, line)
			}
			if len(line) < 4 || line[3] != '-' {
				return
			}
		}
	}
	say := func(s, code string) {
		t.Helper()
		io.WriteString(c, s)
		expect(code)
	}
	expect("220")
	say("EHLO app\n", "250")
	say("AUTH PLAIN "+base64.StdEncoding.EncodeToString([]byte("\x00forgejo\x00s3cret"))+"\n", "235")
	say("MAIL FROM:<forgejo@lab.example.com>\n", "250")
	say("RCPT TO:<sam@example.com>\n", "250")
	say("DATA\n", "354")
	say("Subject: Bare\n\nLine one\nLine two\n.\n", "250")
	if len(d.sent) != 1 || string(d.sent[0].Data) != "Subject: Bare\r\n\r\nLine one\r\nLine two\r\n" {
		t.Fatalf("delivered %q", d.sent)
	}
}

// crlfConn turns bare LFs into CRLF however small the reads, and leaves
// CRLF as it is.
func TestCRLFConn(t *testing.T) {
	a, b := net.Pipe()
	go func() { io.WriteString(a, "a\nb\r\nc\n\n"); a.Close() }()
	c := &crlfConn{Conn: b}
	var got []byte
	p := make([]byte, 1)
	for {
		n, err := c.Read(p)
		got = append(got, p[:n]...)
		if err != nil {
			break
		}
	}
	if string(got) != "a\r\nb\r\nc\r\n\r\n" {
		t.Errorf("got %q", got)
	}
}
