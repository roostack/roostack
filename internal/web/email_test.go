package web

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"

	"roostack.cloud/roostack/cloudapi"
	"roostack.cloud/roostack/internal/auth"
	"roostack.cloud/roostack/internal/backup"
	"roostack.cloud/roostack/internal/config"
	"roostack.cloud/roostack/internal/store"
	"roostack.cloud/roostack/internal/testwait"
)

// Owners set the SMTP server (the password is never shown again) and send
// a test email; everyone sets their own address. Once the lab can send,
// services that send email are given the mail server, and the page says
// so.
func TestEmailSettings(t *testing.T) {
	h, fmgr := loggedIn(t, auth.RoleOwner)
	fm := &fakeMail{}
	h.server.Mail = fm
	h.setSetup(&fakeSetup{p: allDone})
	if _, body := h.get("/settings"); !strings.Contains(body, "Not set up: Roostack can&#39;t send email") {
		t.Error("the overview says email isn't set up")
	}
	_, body := h.get("/settings/email")
	if !strings.Contains(body, `value="587"`) || !strings.Contains(body, `name="security" value="starttls" checked`) || !strings.Contains(body, `class="field-row wide-first"`) ||
		!strings.Contains(body, `name="from" value="no_reply@lab.example.com"`) {
		t.Errorf("defaults: %s", body)
	}
	form := url.Values{"host": {"smtp.example.com"}, "port": {"587"}, "security": {"starttls"}, "username": {"sam@example.com"},
		"password": {"app-password"}, "from": {"roostack@lab.example.com"}}
	_, body = h.post("/settings/email", form, h.srv.URL)
	if fm.m.Host != "smtp.example.com" || fm.password != "app-password" {
		t.Fatalf("saved %+v", fm.m)
	}
	if !strings.Contains(body, "Roostack will restart the services that send email") || !slices.Contains(fmgr.serverOps, "mail ready: true") {
		t.Errorf("services aren't given the mail server: %v", fmgr.serverOps)
	}
	if _, body = h.post("/settings/email", form, h.srv.URL); strings.Contains(body, "will restart the services") ||
		!strings.Contains(body, "Saved. Send a test email to check it works.") {
		t.Error("saved again, services restart again")
	}
	if _, body = h.get("/settings/email"); strings.Contains(body, "app-password") || !strings.Contains(body, "Saved: leave empty to keep it") {
		t.Error("the password is never shown again")
	}
	form.Set("from", "")
	if code, body := h.post("/settings/email", form, h.srv.URL); code != http.StatusBadRequest || !strings.Contains(body, "come from") {
		t.Errorf("a bad setting: %d", code)
	}

	h.post("/account", url.Values{"email": {"sam@example.com"}}, h.srv.URL)
	if _, body = h.get("/settings/email"); !strings.Contains(body, `name="to" type="email" value="sam@example.com"`) {
		t.Error("the test goes to your own address by default")
	}
	_, body = h.post("/settings/email/test", url.Values{"to": {"sam@example.com"}}, h.srv.URL)
	if len(fm.sent) != 1 || fm.sent[0].To[0] != "sam@example.com" || !strings.Contains(body, "Sent to sam@example.com") {
		t.Errorf("test email: %+v", fm.sent)
	}
	fm.fail = errors.New("couldn't reach smtp.example.com:587: connection refused")
	if code, body := h.post("/settings/email/test", url.Values{"to": {"sam@example.com"}}, h.srv.URL); code != http.StatusBadRequest ||
		!strings.Contains(body, "Couldn&#39;t send it: couldn&#39;t reach smtp.example.com:587") {
		t.Errorf("failure: %d", code)
	}
	if _, body = h.get("/settings"); !strings.Contains(body, "Sends from roostack@lab.example.com") {
		t.Error("the overview says where email comes from")
	}

	if code, _ := h.post("/account", url.Values{"email": {"not an address"}}, h.srv.URL); code != http.StatusBadRequest {
		t.Errorf("a bad address: %d", code)
	}
	ha, _ := loggedIn(t, auth.RoleAdmin)
	ha.server.Mail = fm
	if code, _ := ha.get("/settings/email"); code != http.StatusForbidden {
		t.Errorf("admins can't change the mail server: %d", code)
	}
}

// Every Owner has an email address (SPEC.md §6.13): one without (made on
// the People page or the command line, or given the role later) is asked
// for it before anything else, and an Owner can't clear theirs. Others
// can have none.
func TestOwnerNeedsEmail(t *testing.T) {
	h, _ := loggedIn(t, auth.RoleOwner)
	ctx := context.Background()
	u, _ := h.store.UserByUsername(ctx, "u")
	h.store.SetEmail(ctx, u.ID, "")
	landsOn := func(h *harness, path string) (string, string) {
		t.Helper()
		resp, err := h.client.Get(h.srv.URL + path)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		body, _ := io.ReadAll(resp.Body)
		return resp.Request.URL.Path, string(body)
	}
	for _, path := range []string{"/", "/services", "/settings/people"} {
		if at, body := landsOn(h, path); at != "/account" || !strings.Contains(body, "Add yours below to continue") {
			t.Errorf("%s for an Owner without an address: ended at %s", path, at)
		}
	}
	if code, body := h.post("/account", url.Values{"email": {""}}, h.srv.URL); code != http.StatusBadRequest ||
		!strings.Contains(body, "As the Owner, you need an email address") {
		t.Errorf("an Owner giving none: %d", code)
	}
	if _, body := h.post("/account?next=%2F", url.Values{"email": {"u@example.com"}}, h.srv.URL); !strings.Contains(body, "<title>Home · Roostack</title>") {
		t.Error("with an address, the Owner continues to Home")
	}
	// Clearing it later is refused too.
	if code, _ := h.post("/account", url.Values{"email": {""}}, h.srv.URL); code != http.StatusBadRequest {
		t.Errorf("an Owner clearing their address: %d, want 400", code)
	}
	if u, _ := h.store.UserByUsername(ctx, "u"); u.Email != "u@example.com" {
		t.Errorf("the Owner's address is now %q", u.Email)
	}

	// An Admin may have none.
	ha, _ := loggedIn(t, auth.RoleAdmin)
	if at, _ := landsOn(ha, "/"); at != "/" {
		t.Errorf("an Admin without an address: ended at %s", at)
	}
	if code, _ := ha.post("/account", url.Values{"email": {""}}, ha.srv.URL); code != http.StatusOK {
		t.Errorf("an Admin with no address: %d", code)
	}
}

// Email through Roostack Cloud (SPEC.md §6.13): offered once the lab is
// linked, it keeps the SMTP server's settings for going back, checks in
// with Cloud at once (so the lab's people are asked to confirm now), and
// the page shows how each person stands with Cloud, everyone with an
// address rather than only those who get problems.
func TestEmailViaCloud(t *testing.T) {
	h, _ := loggedIn(t, auth.RoleOwner)
	fm := &fakeMail{m: config.Mail{Host: "smtp.example.com", Port: 587, Security: config.MailSTARTTLS, From: "roostack@lab.example.com"}}
	h.server.Mail = fm
	h.setSetup(&fakeSetup{p: allDone})
	ctx := context.Background()
	u, _ := h.store.UserByUsername(ctx, "u")
	h.store.SetEmail(ctx, u.ID, "sam@example.com")

	// Not linked: offered, but it can't be chosen.
	if _, body := h.get("/settings/email"); !strings.Contains(body, `name="via" value="cloud" x-model="via" disabled`) ||
		!strings.Contains(body, `Link the lab to <a href="/settings/cloud">Roostack Cloud</a> first`) {
		t.Errorf("not linked: %s", body)
	}
	if code, body := h.post("/settings/email", url.Values{"via": {"cloud"}}, h.srv.URL); code != http.StatusBadRequest ||
		!strings.Contains(body, "Link the lab to Roostack Cloud first") || fm.m.Via != "" {
		t.Errorf("chosen while not linked: %d, %+v", code, fm.m)
	}

	// Chosen, then unlinked: the page says email can't go out.
	fm.m.Via = config.MailViaCloud
	if _, body := h.get("/settings/email"); !strings.Contains(body, "until you link it again or choose your own mail server") {
		t.Error("chosen but not linked: no warning")
	}
	fm.m.Via = ""

	link, f := newCloudWith(t)
	h.server.Cloud = link
	link.Report = func(context.Context) (cloudapi.LabReport, error) {
		return cloudapi.LabReport{Emails: []string{"sam@example.com"}}, nil
	}
	if _, err := link.Start(ctx, "", ""); err != nil {
		t.Fatal(err)
	}
	f.Confirm(link.Status().Waiting.Code)
	testwait.For(t, 10*time.Second, func() bool { return link.Status().Linked })
	if _, body := h.get("/settings/email"); strings.Contains(body, `value="cloud" x-model="via" disabled`) {
		t.Error("linked, it can be chosen")
	}

	// The wizard's last page offers it while email isn't set up, as a link
	// that chooses it here without saving it.
	const offer = `/settings/email?via=cloud">Email me through Roostack Cloud`
	last := func() string {
		w := httptest.NewRecorder()
		r := httptest.NewRequest("GET", "/", nil)
		r.Host = "192.168.1.20:8443"
		h.server.setupFinished(w, r)
		return w.Body.String()
	}
	if strings.Contains(last(), offer) {
		t.Error("offered with a mail server set up")
	}
	smtp := fm.m
	fm.m = config.Mail{}
	if body := last(); !strings.Contains(body, offer) || !strings.Contains(body, "will tell Cloud everyone&#39;s address") && !strings.Contains(body, "will tell Cloud everyone's address") {
		t.Errorf("not offered: %s", body)
	}
	if _, body := h.get("/settings/email"); !strings.Contains(body, `data-via="own"`) {
		t.Error("chosen without being asked for")
	}
	if _, body := h.get("/settings/email?via=cloud"); !strings.Contains(body, `data-via="cloud"`) || fm.m.Via != "" {
		t.Errorf("following the link: saved %+v", fm.m)
	}
	h.server.Cloud = nil
	if strings.Contains(last(), offer) {
		t.Error("offered while not linked")
	}
	if _, body := h.get("/settings/email?via=cloud"); !strings.Contains(body, `data-via="own"`) {
		t.Error("the link chose it while not linked")
	}
	h.server.Cloud, fm.m = link, smtp
	h.post("/settings/email", url.Values{"via": {"cloud"}}, h.srv.URL)
	if fm.m.Via != config.MailViaCloud || fm.m.Host != "smtp.example.com" {
		t.Errorf("saved %+v", fm.m)
	}
	// It checked in at once, reporting the lab's people.
	testwait.For(t, 10*time.Second, func() bool { return len(f.Reported(link.Status().LabID)) > 0 })
	_, body := h.get("/settings/email")
	for _, want := range []string{`data-via="cloud"`, "each person gets the lab's email, and Cloud's own about the lab",
		"one a service sends to anyone else won't be sent",
		`x-bind:disabled="via !== 'own'" x-cloak`} {
		if !strings.Contains(body, want) {
			t.Errorf("the page through Cloud has no %q", want)
		}
	}
	if _, body := h.get("/settings"); !strings.Contains(body, "Sends through Roostack Cloud") {
		t.Error("the overview says email goes through Roostack Cloud")
	}
	if entries, _ := h.store.RecentAudit(ctx, 5); len(entries) == 0 || entries[0].Detail != "email set to go through Roostack Cloud" {
		t.Errorf("the history: %+v", entries)
	}

	// Back to the SMTP server.
	form := url.Values{"via": {"own"}, "host": {"smtp.example.com"}, "port": {"587"}, "security": {"starttls"}, "from": {"roostack@lab.example.com"}}
	h.post("/settings/email", form, h.srv.URL)
	if fm.m.Via != "" || fm.m.Host != "smtp.example.com" {
		t.Errorf("back to the SMTP server: %+v", fm.m)
	}
}

// Each person turns the lab's email through Roostack Cloud on and off
// themselves, on their own Notifications page (SPEC.md §6.13; the
// maintainer: freely, once signed in as themselves): off at once; on at
// once for an address that confirmed before, otherwise Cloud's question
// is sent; never for one that asked never to be asked. The Owner's Email
// page has no button of its own for it.
func TestCloudMailSwitch(t *testing.T) {
	h, _ := loggedIn(t, auth.RoleOwner)
	fm := &fakeMail{m: config.Mail{Via: config.MailViaCloud}}
	h.server.Mail = fm
	h.setSetup(&fakeSetup{p: allDone})
	ctx := context.Background()
	u, _ := h.store.UserByUsername(ctx, "u")
	h.store.SetEmail(ctx, u.ID, "sam@example.com")

	link, f := newCloudWith(t)
	h.server.Cloud = link
	link.Report = func(context.Context) (cloudapi.LabReport, error) {
		return cloudapi.LabReport{Emails: []string{"sam@example.com"}}, nil
	}
	f.Confirmed = map[string]string{"sam@example.com": cloudapi.RecipientConfirmed}
	f.EverConfirmed = map[string]bool{"sam@example.com": true}
	if _, err := link.Start(ctx, "", ""); err != nil {
		t.Fatal(err)
	}
	f.Confirm(link.Status().Waiting.Code)
	testwait.For(t, 10*time.Second, func() bool { return link.Status().Linked })
	if err := link.Check(ctx); err != nil {
		t.Fatal(err)
	}
	if _, body := h.get("/account/notifications"); !strings.Contains(body, "The lab's email comes to you through Roostack Cloud.") ||
		!strings.Contains(body, "Turn it off</button>") {
		t.Fatalf("confirmed: %s", body)
	}
	if _, body := h.get("/settings/email"); strings.Contains(body, "/account/notifications/cloud") || !strings.Contains(body, "on their own Notifications page") {
		t.Error("the Owner's Email page has no switch of its own")
	}

	// Off, then on again: at once, as Sam confirmed before.
	_, body := h.post("/account/notifications/cloud", url.Values{"on": {"0"}}, h.srv.URL)
	if f.Confirmed["sam@example.com"] != cloudapi.RecipientDeclined || !strings.Contains(body, "won&#39;t send you the lab&#39;s email") ||
		!strings.Contains(body, "Turn it on</button>") {
		t.Errorf("off: %v", f.Confirmed)
	}
	_, body = h.post("/account/notifications/cloud", url.Values{"on": {"1"}}, h.srv.URL)
	if f.Confirmed["sam@example.com"] != cloudapi.RecipientConfirmed || len(f.AskedAgain) != 0 || !strings.Contains(body, "through Roostack Cloud again") {
		t.Errorf("on again: %v, asked %v", f.Confirmed, f.AskedAgain)
	}
	if entries, _ := h.store.RecentAudit(ctx, 5); len(entries) == 0 || entries[0].Detail != "turned on the lab's email through Roostack Cloud" {
		t.Errorf("the history: %+v", entries)
	}

	// Never confirmed: on sends Cloud's question.
	f.EverConfirmed, f.Confirmed["sam@example.com"], f.AskedAt = nil, cloudapi.RecipientDeclined, time.Now()
	_, body = h.post("/account/notifications/cloud", url.Values{"on": {"1"}}, h.srv.URL)
	if len(f.AskedAgain) != 1 || !strings.Contains(body, "a link to confirm") || !strings.Contains(body, "Send the link again</button>") {
		t.Errorf("never confirmed: asked %v", f.AskedAgain)
	}

	// Never ask me again holds.
	f.Never = map[string]bool{"sam@example.com": true}
	if code, body := h.post("/account/notifications/cloud", url.Values{"on": {"1"}}, h.srv.URL); code != http.StatusBadRequest ||
		!strings.Contains(body, "never to ask you again") {
		t.Errorf("never: %d", code)
	}

	// A question that ran out shows as unanswered.
	if !unanswered(cloudapi.RecipientStatus{State: cloudapi.RecipientWaiting, Asked: time.Now().Add(-15 * 24 * time.Hour)}) ||
		unanswered(cloudapi.RecipientStatus{State: cloudapi.RecipientWaiting, Asked: time.Now().Add(-time.Hour)}) ||
		unanswered(cloudapi.RecipientStatus{State: cloudapi.RecipientWaiting}) {
		t.Error("unanswered")
	}
}

// Home asks Owners to set email up once a backup has finished, and
// Settings warns, until it's set up or an Owner chooses to go without.
func TestEmailUnused(t *testing.T) {
	h, _ := loggedIn(t, auth.RoleOwner)
	fm := &fakeMail{}
	h.server.Mail = fm
	h.setSetup(&fakeSetup{p: allDone})
	ok := &store.BackupRun{OK: true, Finished: time.Now()}
	h.node().backups = &fakeBackups{status: backup.Status{Configured: true, Last: ok, LastOK: ok, Progress: -1}}
	const asks, choice = "Email isn't set up, so you'll only hear about a failed backup", `action="/settings/email/unused"`
	_, home := h.get("/partials/home")
	wantAll(t, "Home", home, asks)
	_, page := h.get("/settings/email")
	wantAll(t, "the Email page", page, choice)

	h.post("/settings/email/unused", nil, h.srv.URL)
	_, home = h.get("/partials/home")
	wantNone(t, "Home, once chosen", home, asks)
	_, page = h.get("/settings/email")
	wantNone(t, "the Email page, once chosen", page, choice)
	wantAll(t, "the Email page, once chosen", page, "This lab doesn't use email")
	_, overview := h.get("/settings")
	wantAll(t, "Settings", overview, "Not used, as an Owner chose")

	// Setting it up ends the choice, so losing the settings asks again.
	h.post("/settings/email", url.Values{"host": {"smtp.example.com"}, "port": {"587"}, "security": {"starttls"}, "from": {"roostack@lab.example.com"}}, h.srv.URL)
	if h.server.emailUnused(context.Background()) || h.server.emailMissing(context.Background()) {
		t.Error("the choice outlived setting email up")
	}
}
