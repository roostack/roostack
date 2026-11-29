package mail

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"testing"
	"time"

	"roostack.cloud/roostack/cloudapi"
	"roostack.cloud/roostack/internal/cloud"
	"roostack.cloud/roostack/internal/config"
	"roostack.cloud/roostack/internal/mailrelay"
)

// relayCloud is fakeCloud with how the lab's people stand.
type relayCloud struct {
	fakeCloud
	people []cloudapi.RecipientStatus
}

func (r *relayCloud) Status() cloud.Status {
	var st cloud.Status
	st.Linked, st.Recipients = true, r.people
	return st
}

const serviceEmail = "From: Forgejo <forgejo@lab.example.com>\r\n" +
	"To: kim@example.com\r\n" +
	"Subject: =?utf-8?q?A_new_issue_on_n=C3=BCc?=\r\n" +
	"MIME-Version: 1.0\r\n" +
	"Content-Type: multipart/mixed; boundary=outer\r\n" +
	"\r\n" +
	"--outer\r\n" +
	"Content-Type: multipart/alternative; boundary=inner\r\n" +
	"\r\n" +
	"--inner\r\n" +
	"Content-Type: text/plain; charset=utf-8\r\n" +
	"Content-Transfer-Encoding: quoted-printable\r\n" +
	"\r\n" +
	"Someone opened an issue =E2=80=94 have a look.\r\n" +
	"--inner\r\n" +
	"Content-Type: text/html; charset=utf-8\r\n" +
	"Content-Transfer-Encoding: base64\r\n" +
	"\r\n" +
	"PHA+U29tZW9uZSBvcGVuZWQg\r\nYW4gaXNzdWUuPC9wPg==\r\n" +
	"--inner--\r\n" +
	"--outer\r\n" +
	"Content-Type: application/pdf\r\n" +
	"Content-Disposition: attachment; filename=x.pdf\r\n" +
	"\r\n" +
	"%PDF\r\n" +
	"--outer--\r\n"

// A service's email (SPEC.md §6.13): with no way to send set up, it's
// refused saying so. Through the Owner's own mail server it goes to
// anyone, as the service sent it but from the lab's address under the
// service's name, its own address kept as the Reply-To unless it's the one
// Roostack gave it, which takes no email. Through Roostack
// Cloud, only to the lab's confirmed people, with its subject, text and
// HTML (not its attachments) and the service's title; Cloud's refusals
// are final, the day's limit worth trying again.
func TestRelay(t *testing.T) {
	ctx := context.Background()
	msg := mailrelay.Message{Service: "forgejo", From: "forgejo@lab.example.com", To: []string{"kim@example.com"},
		Data: []byte(serviceEmail), Received: time.Now()}
	var refusal *mailrelay.Refusal

	none := newService(t, config.Mail{}, nil)
	if err := none.Allow(ctx, "forgejo", "kim@example.com"); !errors.As(err, &refusal) || !strings.Contains(refusal.Reason, "Settings → Email") {
		t.Errorf("not set up: %v", err)
	}

	// The Owner's own mail server.
	f, trust := newFakeSMTP(t, false)
	own := newService(t, config.Mail{}, trust)
	if err := own.Save(config.Mail{Host: "localhost", Port: f.port(), Security: config.MailSTARTTLS, Username: "sam@example.com",
		From: "Roostack <roostack@lab.example.com>"}, "secret", false); err != nil {
		t.Fatal(err)
	}
	own.ServiceTitle = func(string) string { return "Forgejo" }
	if err := own.Allow(ctx, "forgejo", "stranger@example.com"); err != nil {
		t.Errorf("anyone, through the Owner's server: %v", err)
	}
	if err := own.Deliver(ctx, msg); err != nil {
		t.Fatal(err)
	}
	f.mu.Lock()
	data, from := f.data, f.from
	f.mu.Unlock()
	for _, want := range []string{`From: "Forgejo (lab.example.com)" <roostack@lab.example.com>`,
		"Content-Type: multipart/mixed; boundary=outer", "Someone opened an issue =E2=80=94 have a look.", "%PDF"} {
		if !strings.Contains(data, want) {
			t.Errorf("through the Owner's server, no %q:\n%s", want, data)
		}
	}
	if from != "<roostack@lab.example.com>" || strings.Contains(data, "From: Forgejo <forgejo@") {
		t.Errorf("sent from %q", from)
	}
	if strings.Contains(data, "Reply-To:") {
		t.Errorf("a Reply-To to the address Roostack gave the service:\n%s", data)
	}
	chosen := msg
	chosen.Data = []byte(strings.Replace(serviceEmail, "forgejo@lab.example.com", "git@smith.example", 1))
	if err := own.Deliver(ctx, chosen); err != nil {
		t.Fatal(err)
	}
	f.mu.Lock()
	data = f.data
	f.mu.Unlock()
	if !strings.Contains(data, "Reply-To: Forgejo <git@smith.example>") {
		t.Errorf("an address the app's admin chose isn't the Reply-To:\n%s", data)
	}
	for addr, given := range map[string]bool{"forgejo@localhost": true, "Forgejo <FORGEJO@lab.example.com>": true,
		"gitea@lab.example.com": false, "forgejo@smith.example": false, "not an address": false} {
		if own.givenAddress("forgejo", addr) != given {
			t.Errorf("givenAddress(%q) = %v", addr, !given)
		}
	}

	// Roostack Cloud.
	c := &relayCloud{people: []cloudapi.RecipientStatus{{Email: "kim@example.com", State: cloudapi.RecipientConfirmed},
		{Email: "lee@example.com", State: cloudapi.RecipientDeclined}}}
	viaCloud := newService(t, config.Mail{Via: config.MailViaCloud}, nil)
	viaCloud.Cloud, viaCloud.ServiceTitle = c, func(string) string { return "Forgejo" }
	if err := viaCloud.Allow(ctx, "forgejo", "Kim <kim@example.com>"); err != nil {
		t.Errorf("a confirmed person: %v", err)
	}
	for _, to := range []string{"lee@example.com", "stranger@example.com"} {
		if err := viaCloud.Allow(ctx, "forgejo", to); !errors.As(err, &refusal) || !strings.Contains(refusal.Reason, "isn't one of this lab's people who have confirmed") {
			t.Errorf("%s: %v", to, err)
		}
	}
	if err := viaCloud.Deliver(ctx, msg); err != nil {
		t.Fatal(err)
	}
	if len(c.sent) != 1 || c.sent[0] != (cloudapi.LabMail{To: "kim@example.com", Subject: "A new issue on nüc",
		Text: "Someone opened an issue — have a look.", HTML: "<p>Someone opened an issue.</p>", Service: "Forgejo"}) {
		t.Errorf("sent through Cloud %+v", c.sent)
	}
	c.refuse = func(string) error { return &cloud.Error{Status: http.StatusForbidden, Code: cloudapi.MailNotConfirmed} }
	if err := viaCloud.Deliver(ctx, msg); !errors.As(err, &refusal) {
		t.Errorf("not confirmed at Cloud: %v", err)
	}
	c.refuse = func(string) error { return &cloud.Error{Status: http.StatusTooManyRequests, Code: cloudapi.MailLimit} }
	if err := viaCloud.Deliver(ctx, msg); err == nil || errors.As(err, &refusal) {
		t.Errorf("the day's limit should be tried again: %v", err)
	}
	plain := msg
	plain.Data = []byte("Subject: Hi\r\n\r\nJust text, and no Content-Type.\r\n")
	c.refuse, c.sent = nil, nil
	if err := viaCloud.Deliver(ctx, plain); err != nil || len(c.sent) != 1 || c.sent[0].Text != "Just text, and no Content-Type.\r\n" || c.sent[0].HTML != "" {
		t.Errorf("plain text: %v %+v", err, c.sent)
	}
}
