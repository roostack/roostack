package web

import (
	"strings"
	"testing"
	"time"

	"roostack.cloud/roostack/internal/auth"
	"roostack.cloud/roostack/internal/config"
	"roostack.cloud/roostack/internal/mailrelay"
	"roostack.cloud/roostack/internal/pkgspec"
	"roostack.cloud/roostack/internal/pkgtest"
)

// mailPackages gives the fake manager's Vaultwarden a mail part.
type mailPackages struct{ *fakeManager }

func (m mailPackages) Package(name string) (*pkgspec.Package, error) {
	if name != "vaultwarden" {
		return m.fakeManager.Package(name)
	}
	p, err := pkgspec.Load(pkgtest.File("vaultwarden"))
	if err == nil {
		p.Mail = &pkgspec.Mail{Env: map[string]map[string]string{}, Note: "It emails sign-up links and two-factor codes."}
	}
	return p, err
}
func (m mailPackages) ServicePackage(name string) (*pkgspec.Package, error) { return m.Package(name) }

// A service taking its email settings from Roostack (SPEC.md §6.13) has
// an Email card for those who manage it: how the lab sends its email, or
// that it has no settings until the lab can send, and its last emails,
// sent or refused with why.
func TestServiceMailCard(t *testing.T) {
	h, fm := loggedIn(t, auth.RoleOwner)
	h.server.Manager = mailPackages{fm}
	fmail := &fakeMail{}
	h.server.Mail = fmail
	if _, body := h.get("/services/vaultwarden"); !strings.Contains(body, `id="email"`) || !strings.Contains(body, "has no email settings yet, because the lab can't send email") ||
		!strings.Contains(body, "It emails sign-up links and two-factor codes.") || strings.Contains(body, "hasn't sent any email") {
		t.Fatalf("not set up: %s", body)
	}

	// Through Roostack Cloud, with its last emails.
	fmail.m = config.Mail{Via: config.MailViaCloud}
	s := &mailrelay.Server{}
	h.server.MailRecent = s.Recent()
	s.Recent().Add("vaultwarden", mailrelay.Event{At: time.Now(), To: "kim@example.com", Subject: "Your sign-up link"})
	s.Recent().Add("vaultwarden", mailrelay.Event{At: time.Now(), To: "stranger@example.com",
		Refused: "stranger@example.com isn't one of this lab's people who have confirmed they want its email."})
	_, body := h.get("/services/vaultwarden")
	for _, want := range []string{"only to the lab's people who have confirmed", "email to anyone else won't be sent", "Your sign-up link", "Sent", "Refused: stranger@example.com isn"} {
		if !strings.Contains(body, want) {
			t.Errorf("through Cloud, no %q", want)
		}
	}
	// A Member doesn't see it.
	hm, fmm := loggedIn(t, auth.RoleMember)
	hm.server.Manager, hm.server.Mail = mailPackages{fmm}, fmail
	if _, body := hm.get("/services/vaultwarden"); strings.Contains(body, `id="email"`) {
		t.Error("a Member sees the Email card")
	}
}
