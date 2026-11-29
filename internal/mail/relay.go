package mail

import (
	"bufio"
	"bytes"
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"mime"
	"mime/multipart"
	"mime/quotedprintable"
	"net/http"
	"net/mail"
	"net/textproto"
	"os"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"roostack.cloud/roostack/cloudapi"
	"roostack.cloud/roostack/internal/cloud"
	"roostack.cloud/roostack/internal/config"
	"roostack.cloud/roostack/internal/mailrelay"
)

// Services' email (SPEC.md §6.13): the lab's mail server (mailrelay)
// hands each service's email to the Service, which sends it the way
// Settings → Email says. Through Roostack Cloud, only to the lab's people
// who have confirmed, its text and HTML as the service wrote them. Through
// the Owner's own mail server, to anyone, as the service sent it, but
// from the lab's own address under the service's name, since most
// providers send only from their own customers' addresses.

// RelayStatus is what the relay needs from Roostack Cloud beside sending:
// how the lab's people stand (cloud.Service).
type RelayStatus interface {
	Status() cloud.Status
}

// Allow says whether a service's email may go to this address now
// (mailrelay.Deliverer).
func (s *Service) Allow(ctx context.Context, service, to string) error {
	m, _ := s.Settings()
	switch {
	case !m.Configured():
		return &mailrelay.Refusal{Reason: "Roostack can't send email yet: an Owner can set it up in Settings → Email."}
	case m.Via != config.MailViaCloud:
		return nil
	}
	st, ok := s.Cloud.(RelayStatus)
	if !ok {
		return &mailrelay.Refusal{Reason: "Email is set to go through Roostack Cloud, but this server can't reach it."}
	}
	addr, err := mail.ParseAddress(to)
	if err != nil {
		return &mailrelay.Refusal{Reason: fmt.Sprintf("%q isn't an email address.", to)}
	}
	for _, r := range st.Status().Recipients {
		if strings.EqualFold(r.Email, addr.Address) && r.State == cloudapi.RecipientConfirmed {
			return nil
		}
	}
	return &mailrelay.Refusal{Reason: addr.Address + " isn't one of this lab's people who have confirmed they want its email, " +
		"so Roostack Cloud won't send it to them. Email through your own mail server can go to anyone (Settings → Email)."}
}

// Deliver sends a service's email (mailrelay.Deliverer).
func (s *Service) Deliver(ctx context.Context, msg mailrelay.Message) error {
	m, _ := s.Settings()
	if !m.Configured() {
		return &mailrelay.Refusal{Reason: "Roostack can't send email yet: an Owner can set it up in Settings → Email."}
	}
	if m.Via == config.MailViaCloud {
		return s.deliverCloud(ctx, msg)
	}
	password, err := os.ReadFile(s.PasswordFile)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	from, err := mail.ParseAddress(m.From)
	if err != nil {
		return err
	}
	body, err := s.asLab(msg, from)
	if err != nil {
		return &mailrelay.Refusal{Reason: "The email couldn't be read: " + err.Error()}
	}
	var to []string
	for _, r := range msg.To {
		if a, err := mail.ParseAddress(r); err == nil {
			to = append(to, a.Address)
		}
	}
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	return s.deliver(ctx, m, strings.TrimSpace(string(password)), from.Address, to, body)
}

// serviceName is the name a service's email comes from: its title, at
// the lab.
func (s *Service) serviceName(service string) string {
	return s.serviceTitle(service) + " (" + config.NameAt(s.LabPath, config.Lab{})() + ")"
}

// asLab is a service's email as sent through the Owner's own mail server:
// From the lab's address under the service's name, its own From kept as
// the Reply-To if it gave none and the From is an address someone chose
// (not the one Roostack gave the service, which takes no email);
// everything else, the body above all, as it sent it.
func (s *Service) asLab(msg mailrelay.Message, from *mail.Address) ([]byte, error) {
	head, body, err := splitMessage(msg.Data)
	if err != nil {
		return nil, err
	}
	h, err := textproto.NewReader(bufio.NewReader(bytes.NewReader(head))).ReadMIMEHeader()
	if err != nil && len(h) == 0 {
		return nil, err
	}
	own := h.Get("From")
	for _, k := range []string{"From", "Sender", "Return-Path"} {
		h.Del(k)
	}
	h.Set("From", (&mail.Address{Name: s.serviceName(msg.Service), Address: from.Address}).String())
	if h.Get("Reply-To") == "" && own != "" && !s.givenAddress(msg.Service, own) {
		h.Set("Reply-To", own)
	}
	if h.Get("Date") == "" {
		h.Set("Date", msg.Received.Format(time.RFC1123Z))
	}
	var b bytes.Buffer
	for _, k := range slices.Sorted(func(yield func(string) bool) {
		for k := range h {
			if !yield(k) {
				return
			}
		}
	}) {
		for _, v := range h[k] {
			fmt.Fprintf(&b, "%s: %s\r\n", k, v)
		}
	}
	b.WriteString("\r\n")
	b.Write(body)
	return b.Bytes(), nil
}

// givenAddress says whether from is the sender address Roostack gave the
// service (generate.MailContext.From): its name at the lab's domain, or at
// localhost.
func (s *Service) givenAddress(service, from string) bool {
	a, err := mail.ParseAddress(from)
	if err != nil {
		return false
	}
	local, domain, ok := strings.Cut(a.Address, "@")
	if !ok || !strings.EqualFold(local, service) {
		return false
	}
	if strings.EqualFold(domain, "localhost") {
		return true
	}
	lab, err := config.Load(s.LabPath)
	return err == nil && lab.Domain != "" && strings.EqualFold(domain, lab.Domain)
}

// deliverCloud sends a service's email through Roostack Cloud: one email
// to each recipient, with its subject, text and HTML as the service wrote
// them (attachments aren't carried).
func (s *Service) deliverCloud(ctx context.Context, msg mailrelay.Message) error {
	if s.Cloud == nil {
		return &mailrelay.Refusal{Reason: "Email is set to go through Roostack Cloud, but this server can't reach it."}
	}
	subject, text, html, err := readParts(msg.Data)
	if err != nil {
		return &mailrelay.Refusal{Reason: "The email couldn't be read: " + err.Error()}
	}
	if subject == "" {
		subject = "(no subject)"
	}
	if strings.TrimSpace(text) == "" && strings.TrimSpace(html) == "" {
		return &mailrelay.Refusal{Reason: "The email has no text or HTML that Roostack Cloud could send."}
	}
	var errs []error
	for _, to := range msg.To {
		err := s.Cloud.SendMail(ctx, cloudapi.LabMail{To: to, Subject: firstRunes(subject, cloudapi.MaxMailSubject),
			Text: text, HTML: html, Service: firstRunes(s.serviceTitle(msg.Service), cloudapi.MaxMailService)})
		var ce *cloud.Error
		switch {
		case err == nil:
		case errors.Is(err, cloud.ErrNotLinked):
			errs = append(errs, &mailrelay.Refusal{Reason: "Email is set to go through Roostack Cloud, but this lab isn't linked to it any more."})
		case errors.As(err, &ce) && ce.Code == cloudapi.MailNotConfirmed:
			errs = append(errs, &mailrelay.Refusal{Reason: to + " hasn't confirmed they want this lab's email, so Roostack Cloud didn't send it."})
		case errors.As(err, &ce) && ce.Status == http.StatusNotFound:
			errs = append(errs, &mailrelay.Refusal{Reason: "This Roostack Cloud doesn't send labs' email."})
		case errors.As(err, &ce) && ce.Status == http.StatusBadRequest:
			errs = append(errs, &mailrelay.Refusal{Reason: "Roostack Cloud didn't take it: " + ce.Message})
		default:
			errs = append(errs, err) // the day's limit, or Cloud unreachable: the service will try again
		}
	}
	return errors.Join(errs...)
}

// serviceTitle is a service's title (its name if unknown).
func (s *Service) serviceTitle(service string) string {
	if s.ServiceTitle != nil {
		if t := s.ServiceTitle(service); t != "" {
			return t
		}
	}
	return service
}

// readParts is an email's subject and its first plain text and HTML
// parts, decoded to UTF-8 as well as Go's standard library can (anything
// it can't is replaced), leaving out attachments.
func readParts(data []byte) (subject, text, html string, err error) {
	m, err := mail.ReadMessage(bytes.NewReader(data))
	if err != nil {
		return "", "", "", err
	}
	dec := new(mime.WordDecoder)
	subject, err = dec.DecodeHeader(m.Header.Get("Subject"))
	if err != nil {
		subject = m.Header.Get("Subject")
	}
	subject = strings.Join(strings.Fields(strings.ToValidUTF8(subject, "?")), " ")
	err = walkPart(textproto.MIMEHeader(m.Header), m.Body, 0, func(kind, value string) {
		switch {
		case kind == "text/plain" && text == "":
			text = value
		case kind == "text/html" && html == "":
			html = value
		}
	})
	return subject, text, html, err
}

// walkPart visits a part's text and HTML, and those of the parts inside
// it, at most a few levels deep.
func walkPart(h textproto.MIMEHeader, body io.Reader, depth int, visit func(kind, value string)) error {
	kind, params, err := mime.ParseMediaType(h.Get("Content-Type"))
	if err != nil {
		kind = "text/plain" // RFC 2045: no Content-Type is plain text
	}
	if d, _, _ := mime.ParseMediaType(h.Get("Content-Disposition")); d == "attachment" {
		return nil
	}
	if strings.HasPrefix(kind, "multipart/") {
		if depth > 5 {
			return nil
		}
		r := multipart.NewReader(body, params["boundary"])
		for {
			p, err := r.NextRawPart()
			if errors.Is(err, io.EOF) {
				return nil
			}
			if err != nil {
				return err
			}
			if err := walkPart(p.Header, p, depth+1, visit); err != nil {
				return err
			}
		}
	}
	if kind != "text/plain" && kind != "text/html" {
		return nil
	}
	var r io.Reader = body
	switch strings.ToLower(h.Get("Content-Transfer-Encoding")) {
	case "quoted-printable":
		r = quotedprintable.NewReader(body)
	case "base64":
		r = base64.NewDecoder(base64.StdEncoding, newlineStripper{body})
	}
	b, err := io.ReadAll(io.LimitReader(r, mailrelay.MaxMessageBytes))
	if err != nil {
		return err
	}
	cs := strings.ToLower(params["charset"])
	value := string(b)
	if cs == "iso-8859-1" || cs == "latin1" {
		value = latin1(b)
	}
	visit(kind, strings.ToValidUTF8(value, "�"))
	return nil
}

// latin1 is ISO-8859-1 as UTF-8: each byte is its own code point.
func latin1(b []byte) string {
	var s strings.Builder
	for _, c := range b {
		s.WriteRune(rune(c))
	}
	return s.String()
}

// newlineStripper drops line breaks from base64, which encoding/base64
// doesn't take.
type newlineStripper struct{ r io.Reader }

func (n newlineStripper) Read(p []byte) (int, error) {
	k, err := n.r.Read(p)
	j := 0
	for _, c := range p[:k] {
		if c != '\r' && c != '\n' {
			p[j] = c
			j++
		}
	}
	return j, err
}

// splitMessage is a message's header (with its final line break) and
// body.
func splitMessage(data []byte) (head, body []byte, err error) {
	for _, sep := range []string{"\r\n\r\n", "\n\n"} {
		if i := bytes.Index(data, []byte(sep)); i >= 0 {
			return data[:i+len(sep)/2], data[i+len(sep):], nil
		}
	}
	return nil, nil, errors.New("it has no body")
}

// firstRunes is s cut to at most n characters.
func firstRunes(s string, n int) string {
	if utf8.RuneCountInString(s) <= n {
		return s
	}
	return string([]rune(s)[:n])
}
