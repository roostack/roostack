package web

import (
	"context"
	"errors"
	"net/http"
	netmail "net/mail"
	"slices"
	"strconv"
	"strings"
	"time"

	"roostack.cloud/roostack/cloudapi"
	"roostack.cloud/roostack/internal/attention"
	"roostack.cloud/roostack/internal/auth"
	"roostack.cloud/roostack/internal/cloud"
	"roostack.cloud/roostack/internal/config"
	"roostack.cloud/roostack/internal/mail"
	"roostack.cloud/roostack/internal/store"
	"roostack.cloud/roostack/internal/usererr"
)

// Email (SPEC.md §6.13): the SMTP server Roostack sends through (Settings
// → Email, Owners), and each person's address (their account page).

// MailSender is what the UI needs from internal/mail.
type MailSender interface {
	Settings() (config.Mail, bool)
	Save(m config.Mail, password string, clearPassword bool) error
	Send(ctx context.Context, msg mail.Message) error
}

// emailUnusedKey is "yes" once an Owner chose to go without email, until
// it's set up.
const emailUnusedKey = "email.unused"

// emailUnused reports whether an Owner chose to go without email.
func (s *Server) emailUnused(ctx context.Context) bool {
	v, _ := s.Store.Setting(ctx, emailUnusedKey)
	return v == "yes"
}

// emailMissing reports whether Roostack can't send email and no Owner has
// chosen that: Needs attention and the Email card say so.
func (s *Server) emailMissing(ctx context.Context) bool {
	if s.Mail == nil {
		return false
	}
	m, _ := s.Mail.Settings()
	return !m.Configured() && !s.emailUnused(ctx)
}

// emailUnusedSubmit is "Don't use email", while it isn't set up.
func (s *Server) emailUnusedSubmit(w http.ResponseWriter, r *http.Request) {
	if !s.emailMissing(r.Context()) {
		redirect(w, r, "/settings/email")
		return
	}
	if err := s.Store.SetSetting(r.Context(), emailUnusedKey, "yes"); err != nil {
		s.serverError(w, err)
		return
	}
	s.Store.Audit(r.Context(), currentUser(r), "email", "chose not to use email")
	redirect(w, r, "/settings/email")
}

func (s *Server) emailPage(w http.ResponseWriter, r *http.Request) {
	s.renderEmail(w, r, nil)
}

func (s *Server) renderEmail(w http.ResponseWriter, r *http.Request, extra map[string]any) {
	if s.Mail == nil {
		http.NotFound(w, r)
		return
	}
	data := s.pageData(r)
	m, hasPassword := s.Mail.Settings()
	if m.Port == 0 {
		m.Port, m.Security = 587, config.MailSTARTTLS
	}
	// Suggested sender: an address on the lab's own domain.
	if m.From == "" && s.Domain != "" && s.domainDone(r) {
		m.From = "no_reply@" + s.Domain
	}
	data["Mail"], data["HasPassword"] = m, hasPassword
	data["Missing"], data["Unused"] = s.emailMissing(r.Context()), !m.Configured() && s.emailUnused(r.Context())
	data["TestTo"], data["Saved"] = currentUser(r).Email, r.URL.Query().Get("saved")
	// Who gets what: each person's address and groups, and how those
	// getting problems stand with Roostack Cloud (SPEC.md §6.6).
	var cloudSt cloud.Status
	if s.Cloud != nil {
		cloudSt = s.Cloud.Status()
	}
	data["CloudLinked"] = cloudSt.Linked
	// The link on the wizard's last page: chosen here, but not saved until
	// they do.
	data["ChooseCloud"] = cloudSt.Linked && !m.Configured() && r.Method == http.MethodGet && r.URL.Query().Get("via") == config.MailViaCloud
	if users, err := s.Store.ListUsers(r.Context()); err == nil {
		type recipient struct {
			Name, Role, Email string
			Groups            []string
			// Cloud is how the address stands with Roostack Cloud;
			// CloudNext: Cloud hasn't been told it yet.
			Cloud     *cloudapi.RecipientStatus
			CloudNext bool
		}
		var list []recipient
		for i := range users {
			u := &users[i]
			chosen := attention.UserGroups(u)
			var groups []string
			for _, g := range attention.GroupsFor(u.Role) {
				if chosen[g.ID] {
					groups = append(groups, g.Title)
				}
			}
			rc := recipient{Name: u.Username, Role: u.Role, Email: u.Email, Groups: groups}
			// Cloud hears of everyone with an address when the lab's email
			// goes through it, otherwise of those who get its problems.
			if cloudSt.Linked && u.Email != "" && (m.Via == config.MailViaCloud || chosen[attention.GroupProblems]) {
				if j := slices.IndexFunc(cloudSt.Recipients, func(c cloudapi.RecipientStatus) bool { return strings.EqualFold(c.Email, u.Email) }); j >= 0 {
					rc.Cloud = &cloudSt.Recipients[j]
				} else {
					rc.CloudNext = true
				}
			}
			list = append(list, rc)
		}
		data["Recipients"] = list
	}
	for k, v := range extra {
		data[k] = v
	}
	if extra["Error"] != nil || extra["TestError"] != nil {
		w.WriteHeader(http.StatusBadRequest)
	}
	s.render(w, "settings-email", withArea(data, "email"))
}

// emailSubmit saves how Roostack sends email: through Roostack Cloud, or
// the SMTP server's settings.
func (s *Server) emailSubmit(w http.ResponseWriter, r *http.Request) {
	if s.Mail == nil {
		http.NotFound(w, r)
		return
	}
	if r.FormValue("via") == config.MailViaCloud {
		s.emailViaCloud(w, r)
		return
	}
	before, _ := s.Mail.Settings()
	port, _ := strconv.Atoi(strings.TrimSpace(r.FormValue("port")))
	m := config.Mail{Host: strings.TrimSpace(r.FormValue("host")), Port: port, Security: r.FormValue("security"),
		Username: strings.TrimSpace(r.FormValue("username")), From: strings.TrimSpace(r.FormValue("from"))}
	err := s.Mail.Save(m, r.FormValue("password"), r.FormValue("clear_password") == "on")
	if msg, ok := usererr.Message(err); ok {
		s.renderEmail(w, r, map[string]any{"Error": msg, "Mail": m})
		return
	}
	if err != nil {
		s.serverError(w, err)
		return
	}
	s.Store.Audit(r.Context(), currentUser(r), "email", "SMTP server set to "+m.Host)
	s.emailSaved(w, r, before, m)
}

// emailViaCloud sends the lab's email through Roostack Cloud from now on
// (SPEC.md §6.13), keeping the SMTP server's settings for going back. It
// checks in with Cloud at once, so that the lab's people are asked to
// confirm now rather than at the next daily check-in.
func (s *Server) emailViaCloud(w http.ResponseWriter, r *http.Request) {
	m, _ := s.Mail.Settings()
	before := m
	if s.Cloud == nil || !s.Cloud.Status().Linked {
		s.renderEmail(w, r, map[string]any{"Error": "Link the lab to Roostack Cloud first, in Settings → Roostack Cloud."})
		return
	}
	m.Via = config.MailViaCloud
	if err := s.Mail.Save(m, "", false); err != nil {
		s.serverError(w, err)
		return
	}
	s.Store.Audit(r.Context(), currentUser(r), "email", "email set to go through Roostack Cloud")
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
		defer cancel()
		if err := s.Cloud.Check(ctx); err != nil {
			s.Log.Warn("checking in with Roostack Cloud after choosing it for email", "err", err)
		}
	}()
	s.emailSaved(w, r, before, m)
}

// emailSaved tells the manager whether the lab can send email now, so
// that services get the mail server's settings once it can (SPEC.md
// §6.13), and says so when that's new.
func (s *Server) emailSaved(w http.ResponseWriter, r *http.Request, before, after config.Mail) {
	if s.Manager != nil {
		s.Manager.SetMailReady(after.Configured())
	}
	if after.Configured() {
		s.Store.SetSetting(r.Context(), emailUnusedKey, "")
	}
	if !before.Configured() && after.Configured() {
		redirect(w, r, "/settings/email?saved=ready")
		return
	}
	redirect(w, r, "/settings/email?saved=1")
}

// emailTestSubmit sends a test email, so the Owner knows it works.
func (s *Server) emailTestSubmit(w http.ResponseWriter, r *http.Request) {
	if s.Mail == nil {
		http.NotFound(w, r)
		return
	}
	to := strings.TrimSpace(r.FormValue("to"))
	name := s.labName()
	if name == "" {
		name = "your lab"
	}
	err := s.Mail.Send(r.Context(), mail.Message{To: []string{to}, Subject: "Roostack test email",
		Body: "This is a test email from Roostack for " + name + ".\n\n" +
			"If you're reading it, email is working.\n"})
	if err != nil {
		msg := "Couldn't send it: " + err.Error()
		if m, ok := usererr.Message(err); ok {
			msg = m
		} else if errors.Is(err, mail.ErrNotConfigured) {
			msg = "Save the SMTP server's settings first."
		}
		s.renderEmail(w, r, map[string]any{"TestError": msg, "TestTo": to})
		return
	}
	s.Store.Audit(r.Context(), currentUser(r), "email", "test email sent to "+to)
	s.renderEmail(w, r, map[string]any{"TestSent": to, "TestTo": to})
}

// appearancePage is each Owner's and Admin's colours for Roostack's pages
// (Your account takes the lab's look: SPEC.md §5.3).
func (s *Server) appearancePage(w http.ResponseWriter, r *http.Request) {
	s.render(w, "account-appearance", map[string]any{"User": currentUser(r)})
}

// emailProblem says what's wrong with an email address someone typed, or
// "" if nothing is.
func emailProblem(email string) string {
	if a, err := netmail.ParseAddress(email); err != nil || a.Address != email {
		return "Enter an email address, such as sam@example.com."
	}
	return ""
}

// ownerNeedsEmail reports whether u must give an email address before
// anything else: every Owner has one, so the lab can reach them when it
// needs them (SPEC.md §6.13).
func ownerNeedsEmail(u *store.User) bool {
	return u.Role == auth.RoleOwner && u.Email == ""
}

// askLinkFor is how long Cloud's question to one of the lab's people
// works: past it unanswered, it's Didn't answer, and they may ask for it
// again themselves.
const askLinkFor = 14 * 24 * time.Hour

// unanswered says Cloud's question to r ran out unanswered.
func unanswered(r cloudapi.RecipientStatus) bool {
	return r.State == cloudapi.RecipientWaiting && !r.Asked.IsZero() && time.Since(r.Asked) > askLinkFor
}
