package mail

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"testing"

	"roostack.cloud/roostack/cloudapi"
	"roostack.cloud/roostack/internal/cloud"
	"roostack.cloud/roostack/internal/config"
	"roostack.cloud/roostack/internal/usererr"
)

// fakeCloud takes the lab's email as Roostack Cloud would: refuse, if
// set, says how it answers each address.
type fakeCloud struct {
	sent   []cloudapi.LabMail
	refuse func(to string) error
}

func (f *fakeCloud) SendMail(_ context.Context, m cloudapi.LabMail) error {
	if f.refuse != nil {
		if err := f.refuse(m.To); err != nil {
			return err
		}
	}
	f.sent = append(f.sent, m)
	return nil
}

// Through Roostack Cloud (SPEC.md §6.13), each address gets its own
// email, the plain text only, and no SMTP server is needed; whatever
// Cloud refuses is said in words, and an address that hasn't confirmed
// is ErrNotConfirmed, which the notifier carries on past. Saving with
// Cloud chosen keeps the SMTP server's settings for going back.
func TestSendThroughCloud(t *testing.T) {
	s := newService(t, config.Mail{Via: config.MailViaCloud}, nil)
	ctx := context.Background()
	msg := Message{To: []string{"sam@example.com", "kim@example.com"}, Subject: "Backups failed", Body: "Last night's backup didn't finish.\n"}
	if err := s.Send(ctx, msg); err == nil || !strings.Contains(err.Error(), "can't reach it") {
		t.Errorf("without a link on this server: %v", err)
	}
	f := &fakeCloud{}
	s.Cloud = f
	if err := s.Send(ctx, msg); err != nil {
		t.Fatal(err)
	}
	if len(f.sent) != 2 || f.sent[0] != (cloudapi.LabMail{To: "sam@example.com", Subject: "Backups failed", Text: msg.Body}) ||
		f.sent[1].To != "kim@example.com" {
		t.Errorf("sent %+v", f.sent)
	}

	f.sent = nil
	f.refuse = func(to string) error {
		if to == "kim@example.com" {
			return &cloud.Error{Status: http.StatusForbidden, Code: cloudapi.MailNotConfirmed, Message: "not confirmed"}
		}
		return nil
	}
	err := s.Send(ctx, msg)
	if msg, ok := usererr.Message(err); !errors.Is(err, ErrNotConfirmed) || !ok || msg != "kim@example.com hasn't confirmed they want this lab's email yet: Roostack Cloud emailed them a link to confirm." {
		t.Errorf("an address that hasn't confirmed: %v", err)
	}
	if len(f.sent) != 1 || f.sent[0].To != "sam@example.com" {
		t.Errorf("the others still go: %+v", f.sent)
	}
	for refusal, want := range map[error]string{
		&cloud.Error{Status: http.StatusTooManyRequests, Code: cloudapi.MailLimit}:    "as many emails through Roostack Cloud today as it can",
		&cloud.Error{Status: http.StatusNotFound}:                                     "doesn't send labs' email",
		&cloud.Error{Status: http.StatusLocked, Message: "The account is suspended."}: "Roostack Cloud didn't send it: The account is suspended.",
		cloud.ErrNotLinked: "isn't linked to it any more",
	} {
		f.refuse = func(string) error { return refusal }
		err := s.Send(ctx, Message{To: []string{"sam@example.com"}, Subject: "x", Body: "x"})
		if msg, _ := usererr.Message(err); !strings.Contains(msg, want) || errors.Is(err, ErrNotConfirmed) {
			t.Errorf("%v: %v", refusal, err)
		}
	}

	// Chosen with an SMTP server set up before: it's kept, and it's used
	// again once the Owner goes back to it.
	smtp := config.Mail{Host: "smtp.example.com", Port: 587, Security: config.MailSTARTTLS, From: "roostack@lab.example.com"}
	cloudToo := smtp
	cloudToo.Via = config.MailViaCloud
	if err := s.Save(cloudToo, "", false); err != nil {
		t.Fatal(err)
	}
	if m, _ := s.Settings(); m != cloudToo || !m.Configured() {
		t.Errorf("saved %+v", m)
	}
	if err := s.Save(config.Mail{Via: config.MailViaCloud}, "", false); err != nil {
		t.Errorf("through Cloud with no SMTP server: %v", err)
	}
}
