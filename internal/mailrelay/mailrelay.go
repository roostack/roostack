// Package mailrelay is the lab's own small mail server for its services
// (SPEC.md §6.13, "Sending through Roostack Cloud, and services' email"):
// it runs on the controller, on port 2525 of its own addresses, where its
// containers reach it through pasta's host-gateway and the lab's other
// servers' containers over Roostack's network (docs/ASSUMPTIONS.md V29),
// and nothing outside does. Each service logs in with its own name and a
// password Roostack made for it (a Podman secret), and the server passes
// its email on as Settings → Email says (Deliverer): through Roostack
// Cloud, only to the lab's confirmed people, or through the Owner's own
// mail server, to anyone. The connection never leaves the lab, so it's
// plain SMTP with no TLS.
package mailrelay

import (
	"bytes"
	"context"
	"crypto/subtle"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/netip"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/emersion/go-sasl"
	"github.com/emersion/go-smtp"

	"roostack.cloud/roostack/internal/trust"
)

// Message is one email a service sent: its envelope (From, To) and the
// message as it sent it (Data: its header and body).
type Message struct {
	Service  string
	From     string
	To       []string
	Data     []byte
	Received time.Time
}

// Deliverer passes services' email on, as Settings → Email says.
type Deliverer interface {
	// Allow says whether the service's email may go to this address now,
	// or why not, in a sentence for the service's page (Refusal).
	Allow(ctx context.Context, service, to string) error
	// Deliver sends the email; a Refusal is final, anything else is
	// worth the service trying again later.
	Deliver(ctx context.Context, m Message) error
}

// Refusal is an email refused for good, saying why for people.
type Refusal struct{ Reason string }

func (r *Refusal) Error() string { return r.Reason }

// The limits of one email: a service's notification is small, and an
// email with attachments still fits.
const (
	MaxMessageBytes = 10 << 20
	MaxRecipients   = 50
)

// Server is the mail server. Password is a service's password (its
// Podman secret); Local says whether an address is one of this server's
// own (nil: its network interfaces'); Recent keeps what happened to
// each service's email lately, for its page.
type Server struct {
	Addr     string
	Password func(ctx context.Context, service string) ([]byte, error)
	Deliver  Deliverer
	Log      *slog.Logger
	Local    func(netip.Addr) bool

	passwords secretCache
	recent    Recent
	srv       *smtp.Server
}

// Run serves on Addr until ctx ends.
func (s *Server) Run(ctx context.Context) error {
	l, err := net.Listen("tcp", s.Addr)
	if err != nil {
		return err
	}
	return s.Serve(ctx, l)
}

// Serve serves on l until ctx ends.
func (s *Server) Serve(ctx context.Context, l net.Listener) error {
	srv := smtp.NewServer(backend{s})
	srv.Domain = "roostack-mail"
	srv.AllowInsecureAuth = true // never leaves the lab: see the package's comment
	srv.MaxMessageBytes = MaxMessageBytes
	srv.MaxRecipients = MaxRecipients
	srv.ReadTimeout, srv.WriteTimeout = 2*time.Minute, 2*time.Minute
	srv.ErrorLog = errorLog{s.Log}
	s.srv = srv
	go func() {
		<-ctx.Done()
		srv.Close()
	}()
	err := srv.Serve(crlfListener{l})
	if errors.Is(err, smtp.ErrServerClosed) || ctx.Err() != nil {
		return nil
	}
	return err
}

// Recent is what happened to each service's email lately.
func (s *Server) Recent() *Recent { return &s.recent }

// allowedPeer says a connection may talk to the server: from this server
// itself (its containers, through host-gateway, arrive from its own
// address) or the lab's servers (their containers, over Roostack's
// network). The firewall already keeps everyone else out; this keeps them
// out if it were ever off.
func (s *Server) allowedPeer(addr net.Addr) bool {
	ap, err := netip.ParseAddrPort(addr.String())
	if err != nil {
		return false
	}
	a := ap.Addr().Unmap()
	if trust.ServersRange.Contains(a) || a.IsLoopback() {
		return true
	}
	if s.Local != nil {
		return s.Local(a)
	}
	return localAddr(a)
}

// localAddr says a is one of this server's network interfaces' addresses.
func localAddr(a netip.Addr) bool {
	addrs, err := net.InterfaceAddrs()
	if err != nil {
		return false
	}
	return slices.ContainsFunc(addrs, func(x net.Addr) bool {
		p, err := netip.ParsePrefix(x.String())
		return err == nil && p.Addr().Unmap() == a
	})
}

type backend struct{ s *Server }

func (b backend) NewSession(c *smtp.Conn) (smtp.Session, error) {
	if !b.s.allowedPeer(c.Conn().RemoteAddr()) {
		b.s.Log.Warn("mail server: a connection from outside the lab, refused", "from", c.Conn().RemoteAddr().String())
		return nil, &smtp.SMTPError{Code: 554, EnhancedCode: smtp.EnhancedCode{5, 7, 1},
			Message: "This mail server is only for this lab's services"}
	}
	return &session{s: b.s}, nil
}

type session struct {
	s       *Server
	service string
	from    string
	to      []string
}

func (ss *session) AuthMechanisms() []string { return []string{sasl.Plain, sasl.Login} }

func (ss *session) Auth(mech string) (sasl.Server, error) {
	check := func(username, password string) error {
		if err := ss.s.checkLogin(context.Background(), username, password); err != nil {
			return err
		}
		ss.service = username
		return nil
	}
	switch mech {
	case sasl.Plain:
		return sasl.NewPlainServer(func(identity, username, password string) error {
			if identity != "" && identity != username {
				return errors.New("identity must be the username")
			}
			return check(username, password)
		}), nil
	case sasl.Login:
		return &loginServer{check: check}, nil
	}
	return nil, smtp.ErrAuthUnsupported
}

func (ss *session) Mail(from string, _ *smtp.MailOptions) error {
	if ss.service == "" {
		return smtp.ErrAuthRequired
	}
	ss.from = from
	return nil
}

func (ss *session) Rcpt(to string, _ *smtp.RcptOptions) error {
	if ss.service == "" {
		return smtp.ErrAuthRequired
	}
	if err := ss.s.Deliver.Allow(context.Background(), ss.service, to); err != nil {
		ss.s.recent.add(ss.service, Event{At: time.Now(), To: to, Refused: errText(err)})
		ss.s.Log.Info("mail server: refused a recipient", "service", ss.service, "to", to, "why", err)
		return &smtp.SMTPError{Code: 550, EnhancedCode: smtp.EnhancedCode{5, 7, 1}, Message: oneLine(errText(err))}
	}
	ss.to = append(ss.to, to)
	return nil
}

func (ss *session) Data(r io.Reader) error {
	if ss.service == "" {
		return smtp.ErrAuthRequired
	}
	data, err := io.ReadAll(r)
	if err != nil {
		return err
	}
	m := Message{Service: ss.service, From: ss.from, To: slices.Clone(ss.to), Data: data, Received: time.Now()}
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	err = ss.s.Deliver.Deliver(ctx, m)
	var refusal *Refusal
	switch {
	case err == nil:
		ss.s.recent.add(ss.service, Event{At: m.Received, To: strings.Join(m.To, ", "), Subject: subject(data)})
		ss.s.Log.Info("mail server: sent a service's email", "service", ss.service, "to", len(m.To))
		return nil
	case errors.As(err, &refusal):
		ss.s.recent.add(ss.service, Event{At: m.Received, To: strings.Join(m.To, ", "), Subject: subject(data), Refused: refusal.Reason})
		return &smtp.SMTPError{Code: 554, EnhancedCode: smtp.EnhancedCode{5, 7, 1}, Message: oneLine(refusal.Reason)}
	default:
		ss.s.recent.add(ss.service, Event{At: m.Received, To: strings.Join(m.To, ", "), Subject: subject(data), Failed: err.Error()})
		ss.s.Log.Warn("mail server: a service's email didn't go", "service", ss.service, "err", err)
		return &smtp.SMTPError{Code: 451, EnhancedCode: smtp.EnhancedCode{4, 4, 0}, Message: "Couldn't send it just now: try again later"}
	}
}

func (ss *session) Reset() { ss.from, ss.to = "", nil }

func (ss *session) Logout() error { return nil }

// checkLogin checks a service's username and password against its
// Podman secret, read again after a wrong one at most once a minute so
// wrong passwords sent over and over can't make Podman read it each time.
func (s *Server) checkLogin(ctx context.Context, service, password string) error {
	if service == "" || strings.ContainsAny(service, "/\x00") {
		return errBadLogin
	}
	want, err := s.passwords.get(ctx, service, false, s.Password)
	if err == nil && subtle.ConstantTimeCompare(want, []byte(password)) == 1 {
		return nil
	}
	if want, err = s.passwords.get(ctx, service, true, s.Password); err == nil && subtle.ConstantTimeCompare(want, []byte(password)) == 1 {
		return nil
	}
	s.Log.Warn("mail server: a wrong login", "service", service)
	return errBadLogin
}

var errBadLogin = &smtp.SMTPError{Code: 535, EnhancedCode: smtp.EnhancedCode{5, 7, 8}, Message: "Wrong username or password"}

// secretCache keeps services' passwords a while once read.
type secretCache struct {
	mu   sync.Mutex
	kept map[string]cachedSecret
}

type cachedSecret struct {
	value       []byte
	read, until time.Time
}

const (
	secretKeep   = 5 * time.Minute
	secretReread = time.Minute
)

// get is the service's password: kept, or read again when it's too old,
// or when fresh is asked for and the last read was over a minute ago.
func (c *secretCache) get(ctx context.Context, service string, fresh bool, read func(context.Context, string) ([]byte, error)) ([]byte, error) {
	c.mu.Lock()
	k, ok := c.kept[service]
	c.mu.Unlock()
	now := time.Now()
	if ok && now.Before(k.until) && (!fresh || now.Sub(k.read) < secretReread) {
		if fresh {
			return nil, errBadLogin // read again lately: no need to ask Podman
		}
		return k.value, nil
	}
	v, err := read(ctx, service)
	if err != nil {
		return nil, err
	}
	v = bytes.TrimSpace(v)
	c.mu.Lock()
	if c.kept == nil {
		c.kept = map[string]cachedSecret{}
	}
	c.kept[service] = cachedSecret{value: v, read: now, until: now.Add(secretKeep)}
	c.mu.Unlock()
	return v, nil
}

// loginServer is SASL's LOGIN mechanism, which many apps use (go-sasl has
// only its client): the username, then the password, each base64'd by
// the SMTP layer.
type loginServer struct {
	check    func(username, password string) error
	username string
	step     int
}

func (l *loginServer) Next(response []byte) ([]byte, bool, error) {
	switch l.step {
	case 0:
		l.step = 1
		if len(response) > 0 { // an initial response is the username
			l.username, l.step = string(response), 2
			return []byte("Password:"), false, nil
		}
		return []byte("Username:"), false, nil
	case 1:
		l.username, l.step = string(response), 2
		return []byte("Password:"), false, nil
	default:
		return nil, true, l.check(l.username, string(response))
	}
}

// Event is what happened to one of a service's emails: sent, refused for
// good (Refused, why), or not sent this time (Failed).
type Event struct {
	At              time.Time
	To, Subject     string
	Refused, Failed string
}

// Recent keeps each service's last few email events.
type Recent struct {
	mu     sync.Mutex
	events map[string][]Event
}

const keepEvents = 10

func (r *Recent) add(service string, e Event) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.events == nil {
		r.events = map[string][]Event{}
	}
	ev := append(r.events[service], e)
	if len(ev) > keepEvents {
		ev = ev[len(ev)-keepEvents:]
	}
	r.events[service] = ev
}

// For is a service's recent events, the latest first.
func (r *Recent) For(service string) []Event {
	r.mu.Lock()
	defer r.mu.Unlock()
	ev := slices.Clone(r.events[service])
	slices.Reverse(ev)
	return ev
}

// subject is a message's Subject line, for its event.
func subject(data []byte) string {
	head, _, _ := bytes.Cut(data, []byte("\r\n\r\n"))
	for line := range strings.Lines(string(head)) {
		if v, ok := strings.CutPrefix(line, "Subject:"); ok {
			return strings.TrimSpace(v)
		}
	}
	return ""
}

func errText(err error) string {
	var r *Refusal
	if errors.As(err, &r) {
		return r.Reason
	}
	return err.Error()
}

// oneLine is a reason fit for an SMTP reply's single line.
func oneLine(s string) string {
	return strings.Join(strings.Fields(s), " ")
}

// errorLog sends go-smtp's own errors to the log.
type errorLog struct{ log *slog.Logger }

func (e errorLog) Printf(format string, v ...any) {
	e.log.Warn("mail server: " + fmt.Sprintf(format, v...))
}
func (e errorLog) Println(v ...any) { e.log.Warn("mail server: " + fmt.Sprint(v...)) }

// Add records an event, as the server does (for other packages' tests).
func (r *Recent) Add(service string, e Event) { r.add(service, e) }

// crlfListener's connections turn a bare LF into CRLF as they're read.
// go-smtp ends an email only at CRLF "." CRLF, as RFC 5321 says, but some
// apps end their lines with LF alone (BusyBox's sendmail, found on a VM,
// 2026-11-29), and their email would never end. Normalising, as Postfix
// does by default since the SMTP smuggling fix of 2023, means this server
// and the one it passes the email on to read the same message the same
// way: the email Roostack sends on always has CRLF.
type crlfListener struct{ net.Listener }

func (l crlfListener) Accept() (net.Conn, error) {
	c, err := l.Listener.Accept()
	if err != nil {
		return nil, err
	}
	return &crlfConn{Conn: c}, nil
}

// crlfConn reads its connection with each bare LF turned into CRLF.
type crlfConn struct {
	net.Conn
	cr      bool // the last byte read was CR
	pending bool // an LF is still to be given, after a CR given alone
}

func (c *crlfConn) Read(p []byte) (int, error) {
	if len(p) == 0 {
		return 0, nil
	}
	if c.pending {
		p[0], c.pending, c.cr = '\n', false, false
		return 1, nil
	}
	buf := make([]byte, max(len(p)/2, 1))
	n, err := c.Conn.Read(buf)
	out := 0
	for _, b := range buf[:n] {
		if b == '\n' && !c.cr {
			if out+1 >= len(p) {
				p[out], c.pending, c.cr = '\r', true, true
				out++
				break
			}
			p[out] = '\r'
			out++
		}
		p[out] = b
		out++
		c.cr = b == '\r'
	}
	return out, err
}
