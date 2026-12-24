package attention

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strconv"
	"strings"
	"time"

	"roostack.cloud/roostack/internal/auth"
	"roostack.cloud/roostack/internal/config"
	"roostack.cloud/roostack/internal/mail"
	"roostack.cloud/roostack/internal/manager"
	"roostack.cloud/roostack/internal/sleep"
	"roostack.cloud/roostack/internal/store"
	"roostack.cloud/roostack/internal/words"
	"roostack.cloud/roostack/mailkit"
)

// Email notifications (SPEC.md §6.13): what needs a person, or happened
// while nobody was looking. Problems and things waiting for someone come
// from "needs attention" (attention.go), as each person would see it on
// Home; security events come from the audit log. Each person chooses
// groups on their account page. One email per run of the notifier (every
// minute) gathers what's new for a person: a problem once it has lasted a
// few minutes, a daily reminder while it lasts, and "fixed" when it
// clears. Security emails go at once.

// Notification groups.
const (
	GroupProblems = "problems"
	GroupWaiting  = "waiting"
	GroupSecurity = "security"
	GroupWeekly   = "weekly"
)

// NotifyGroup is a group someone can choose, for the account page. Need is
// the permission it takes: Members can't act on the lab's problems, and
// lab security is the Owners'.
type NotifyGroup struct {
	ID, Title, Hint string
	Need            auth.Permission
}

// NotifyGroups are the groups, in the order the account page lists them.
var NotifyGroups = []NotifyGroup{
	{GroupProblems, "Problems", "Backups failing, a disk running low, a service or server that stopped working, or updates that failed. Roostack will email you once a problem has lasted a few minutes, then once a day while it lasts, and again when it's fixed.", auth.ManageServices},
	{GroupWaiting, "Waiting for you", "Something that has needed you for a day, such as a restart to finish updates.", auth.ManageServices},
	{GroupSecurity, "Security for the lab", "A new Owner or Admin, someone's password or two-factor reset, a server joining the lab or taking it over, or another lab starting to store backups here.", auth.ManageHost},
	{GroupWeekly, "Weekly summary", "On Monday mornings: backups, disk space, attacks blocked on your public addresses, and anything still needing attention.", auth.ManageServices},
}

// ProblemRecipients are the addresses the lab's problems are emailed to
// (SPEC.md §6.13): each person with an address who gets the Problems
// group. The lab reports them to Roostack Cloud, whose emails about the
// lab go to them too (SPEC.md §6.6).
func ProblemRecipients(ctx context.Context, st Store) ([]string, error) {
	users, err := st.ListUsers(ctx)
	if err != nil {
		return nil, err
	}
	out := []string{}
	for i := range users {
		u := &users[i]
		if e := strings.ToLower(u.Email); e != "" && UserGroups(u)[GroupProblems] && !slices.Contains(out, e) {
			out = append(out, e)
		}
	}
	return out, nil
}

// LabPeople are the addresses of everyone in the lab who has one, for
// Roostack Cloud when the lab's email goes through it (SPEC.md §6.13):
// those who get its problems first, so that they're kept if Cloud keeps
// fewer than the lab has.
func LabPeople(ctx context.Context, st Store) ([]string, error) {
	out, err := ProblemRecipients(ctx, st)
	if err != nil {
		return nil, err
	}
	users, err := st.ListUsers(ctx)
	if err != nil {
		return nil, err
	}
	for i := range users {
		if e := strings.ToLower(users[i].Email); e != "" && !slices.Contains(out, e) {
			out = append(out, e)
		}
	}
	return out, nil
}

// GroupsFor are the groups a role can choose.
func GroupsFor(role string) []NotifyGroup {
	var out []NotifyGroup
	for _, g := range NotifyGroups {
		if auth.Can(role, g.Need) {
			out = append(out, g)
		}
	}
	return out
}

// Audit actions that are security events (beside the existing ones).
const (
	AuditLocked    = "2fa locked"
	AuditNewDevice = "new device"
	// AuditPasswordGuesses: an account has had many wrong passwords in a
	// day (internal/web's passwordTries), with how many and from how many
	// addresses in the detail. Roostack slows the tries down but never
	// locks the account, so its person and the Owners hear at once.
	AuditPasswordGuesses = "password guesses"
	// AuditTwoFactorChanged: someone moved their two-factor to a new
	// authenticator app (Your account, SPEC.md §5.3).
	AuditTwoFactorChanged = "2fa changed"
	AuditServerJoined     = "server joined"
	// AuditTookOver: a server took the lab over from its controller, which
	// was gone ("pi from nuc"), on its own page or, with the recovery key
	// alone, on its command line (SPEC.md §10.1).
	AuditTookOver = "lab taken over"
	// AuditVPNDeviceAdded: someone added a device to the lab's VPN (SPEC.md
	// §10.11), with its name and what it reaches in the detail; changed
	// and removed devices are only logged.
	AuditVPNDeviceAdded   = "vpn device added"
	AuditVPNDeviceChanged = "vpn device changed"
	AuditVPNDeviceRemoved = "vpn device removed"
	AuditGuestJoined      = "storage guest joined"
	// Passkeys (SPEC.md §5, "Passkeys"): one added or removed by its
	// person, with its name in the detail, and one refused because its
	// counter went backwards, which means it may have been copied.
	AuditPasskeyAdded   = "passkey added"
	AuditPasskeyRemoved = "passkey removed"
	AuditPasskeyCopied  = "passkey refused"
	// Pausing public access and opening it again (SPEC.md §6.16), with
	// what in the detail ("everything", "services built with php",
	// "Lychee"): every Owner hears at once, so a pause nobody expected is
	// seen.
	AuditPublicPaused = "public access paused"
	AuditPublicOpened = "public access opened"
)

// A pause at Roostack Cloud's relay's edges (SPEC.md §6.16), in the audit
// log: what it covers, and how the detail ends when the lab heard of it
// from Cloud (placed or lifted on Cloud's website).
const (
	RelayPauseWhat = "everything coming through Roostack Cloud's relay"
	ViaCloud       = " via Roostack Cloud"
)

// Timing: a problem is emailed once it has lasted notifyDelay, something
// waiting once it has waited notifyWaitingDelay; reminders come every
// notifyRemind.
const (
	notifyDelay        = 10 * time.Minute
	notifyWaitingDelay = 24 * time.Hour
	notifyRemind       = 24 * time.Hour
	auditCursorKey     = "notify.audit"
	weeklyKey          = "notify.weekly."
)

// UserGroups are the groups someone gets: what they chose, or their
// role's defaults (everything but the weekly summary).
func UserGroups(u *store.User) map[string]bool {
	out := map[string]bool{}
	var chosen []string
	switch u.Notify {
	case "":
		chosen = []string{GroupProblems, GroupWaiting, GroupSecurity}
	case "none":
	default:
		chosen = strings.Split(u.Notify, ",")
	}
	for _, g := range GroupsFor(u.Role) {
		if slices.Contains(chosen, g.ID) {
			out[g.ID] = true
		}
	}
	return out
}

// Notifier emails each person what they chose to hear about (SPEC.md
// §6.13): security events from the audit log, problems and what waits for
// them from Needs attention as they'd see it, and the weekly summary.
type Notifier struct {
	Store Store
	Log   *slog.Logger
	// Mail sends the emails (nil: none can be sent).
	Mail Mailer
	// Lab is the lab as it is at each run.
	Lab func() *Lab

	// unsent are the lines of each person's emails that couldn't be sent,
	// by user ID, for their next one. Nothing else has them: the audit log
	// is read once for everybody, and a fixed problem's notice is deleted.
	// Problems aren't here, since they stay due until they've been sent. A
	// restart loses them.
	unsent map[int64][]unsentLine
}

// unsentLine is a security event or a fixed problem from an email that
// couldn't be sent.
type unsentLine struct {
	text  string
	fixed bool
	since time.Time
}

// unsentFor is how long a line waits for an email that can be sent: older
// than that, it's no longer news.
const unsentFor = 24 * time.Hour

// withUnsent puts what's still waiting for a person before what's new in
// m, and returns every line to keep if this email can't be sent either.
func (n *Notifier) withUnsent(userID int64, now time.Time, m *notifyMail) []unsentLine {
	keep := slices.DeleteFunc(n.unsent[userID], func(l unsentLine) bool { return now.Sub(l.since) >= unsentFor })
	var security, fixed []string
	for _, l := range keep {
		if l.fixed {
			fixed = append(fixed, l.text)
		} else {
			security = append(security, l.text)
		}
	}
	for _, s := range m.security {
		keep = append(keep, unsentLine{text: s, since: now})
	}
	for _, s := range m.fixed {
		keep = append(keep, unsentLine{text: s, fixed: true, since: now})
	}
	m.security, m.fixed = append(security, m.security...), append(fixed, m.fixed...)
	delete(n.unsent, userID)
	return keep
}

// Store is what the notifier reads and keeps (store.Store): the people,
// the audit log, what each was told, and its own settings.
type Store interface {
	ListUsers(ctx context.Context) ([]store.User, error)
	Setting(ctx context.Context, key string) (string, error)
	SetSetting(ctx context.Context, key, value string) error
	LastAuditID(ctx context.Context) (int64, error)
	AuditSince(ctx context.Context, id int64) ([]store.AuditEntry, error)
	Notices(ctx context.Context, userID int64) (map[string]store.Notice, error)
	SaveNotice(ctx context.Context, userID int64, n store.Notice) error
	DeleteNotice(ctx context.Context, userID int64, key string) error
}

// Mailer sends email through the lab's SMTP server (mail.Service).
type Mailer interface {
	Settings() (config.Mail, bool)
	Send(ctx context.Context, msg mail.Message) error
}

// Run sends notifications every minute until ctx ends.
func (n *Notifier) Run(ctx context.Context) {
	sleep.Every(ctx, time.Minute, func() {
		if err := n.Notify(ctx, time.Now()); err != nil {
			n.Log.Error("notifications", "err", err)
		}
	})
}

// notifyMail is what one person is told in one email. Fresh and still
// are notices with their links and tones, for the HTML (mailkit).
type notifyMail struct {
	security, fixed []string
	fresh, still    []mailkit.Item
	weekly          string
	keys            []string // the notices in fresh and still
}

func (m *notifyMail) empty() bool {
	return len(m.security)+len(m.fresh)+len(m.still)+len(m.fixed) == 0 && m.weekly == ""
}

// Notify does one run: security events since the last run, then each
// person's problems.
func (n *Notifier) Notify(ctx context.Context, now time.Time) error {
	users, err := n.Store.ListUsers(ctx)
	if err != nil {
		return err
	}
	byName := map[string]*store.User{}
	for i := range users {
		byName[strings.ToLower(users[i].Username)] = &users[i]
	}
	mails := map[int64]*notifyMail{}
	mailFor := func(u *store.User) *notifyMail {
		if mails[u.ID] == nil {
			mails[u.ID] = &notifyMail{}
		}
		return mails[u.ID]
	}
	configured := false
	if n.Mail != nil {
		m, _ := n.Mail.Settings()
		configured = m.Configured()
	}
	lab := n.Lab()

	// Security: audit rows since the last run (the first run starts from
	// now: the history isn't emailed).
	cursor, _ := n.Store.Setting(ctx, auditCursorKey)
	last, _ := strconv.ParseInt(cursor, 10, 64)
	if cursor == "" {
		last, _ = n.Store.LastAuditID(ctx)
	} else {
		entries, err := n.Store.AuditSince(ctx, last)
		if err != nil {
			return err
		}
		for _, e := range entries {
			last = e.ID
			own, labWide, subject := securityEvent(e, lab.onInternet())
			if own != "" {
				if u := byName[strings.ToLower(subject)]; u != nil {
					mailFor(u).security = append(mailFor(u).security, own)
				}
			}
			if labWide != "" {
				for i := range users {
					u := &users[i]
					if auth.Can(u.Role, auth.ManageHost) && UserGroups(u)[GroupSecurity] && !strings.EqualFold(u.Username, subject) {
						mailFor(u).security = append(mailFor(u).security, labWide)
					}
				}
			}
		}
	}
	n.Store.SetSetting(ctx, auditCursorKey, strconv.FormatInt(last, 10))
	if !configured {
		return nil // nothing can be sent; problems are followed once it can
	}

	for i := range users {
		u := &users[i]
		groups := UserGroups(u)
		if u.Email == "" {
			continue
		}
		m := mailFor(u)
		if groups[GroupProblems] || groups[GroupWaiting] {
			if err := n.followProblems(ctx, lab, u, groups, now, m); err != nil {
				n.Log.Error("notifications: following problems", "user", u.Username, "err", err)
			}
		}
		if groups[GroupWeekly] {
			m.weekly = n.weeklySummary(ctx, lab, u, now)
		}
		unsent := n.withUnsent(u.ID, now, m)
		if m.empty() {
			continue
		}
		subject, e := composeNotification(lab, u, m)
		if err := n.Mail.Send(ctx, mail.Message{To: []string{u.Email}, Subject: subject, Body: e.Text(), HTML: &e}); errors.Is(err, mail.ErrNotConfirmed) {
			// Through Roostack Cloud, to someone who hasn't confirmed: they
			// won't get it, so it isn't tried again every round.
			n.Log.Info("notifications: not sent, as they haven't confirmed Roostack Cloud's email", "user", u.Username)
		} else if err != nil {
			n.Log.Error("notifications: sending", "user", u.Username, "err", err)
			if len(unsent) > 0 {
				if n.unsent == nil {
					n.unsent = map[int64][]unsentLine{}
				}
				n.unsent[u.ID] = unsent
			}
			continue
		}
		n.markSent(ctx, u, now, m)
	}
	return nil
}

// securityEvent turns an audit row into what to tell the person it's
// about (own) and the lab's Owners (labWide), and whose account it is.
// internet says the lab is on the internet.
func securityEvent(e store.AuditEntry, internet bool) (own, labWide, subject string) {
	when := e.At.Local().Format("2 January at 15:04")
	by := "by " + e.Username
	if e.Username == "system" || strings.HasSuffix(e.Detail, "via command line") {
		by = "from the server's command line"
	}
	if strings.HasSuffix(e.Detail, ViaCloud) {
		by = "from Roostack Cloud's website"
	}
	// What a pause covers.
	paused := strings.TrimSuffix(strings.TrimSuffix(e.Detail, " via command line"), ViaCloud)
	first := func() string { // the account an action was on: "sam (admin)" → sam
		f := strings.FieldsFunc(e.Detail, func(r rune) bool { return r == ' ' || r == ':' })
		if len(f) == 0 {
			return ""
		}
		return f[0]
	}
	switch e.Action {
	case "password changed":
		return "Your password was changed (" + when + ").", "", e.Username
	case "2fa enabled":
		return "Two-factor authentication was turned on for your account (" + when + ").", "", e.Username
	case AuditTwoFactorChanged:
		return "Two-factor authentication for your account was moved to a new authenticator app (" + when + "). If it wasn't you, tell your lab's Owner.", "", e.Username
	case AuditNewDevice:
		return "Someone signed in to your account from a new browser or device (" + when + ", " + e.Detail + "). If it wasn't you, change your password.", "", e.Username
	case AuditPasswordGuesses:
		return "Someone has entered a wrong password for your account " + e.Detail + " (the last on " + when +
				"). Roostack is slowing their tries down and won't lock you out, but make sure your password is long and used nowhere else, " +
				"and turn on two-factor authentication if it isn't on.",
			"Someone has entered a wrong password for " + e.Username + "'s account " + e.Detail + " (the last on " + when +
				"). Roostack is slowing their tries down and won't lock the account.", e.Username
	case AuditLocked:
		return "Several wrong two-factor codes were entered for your account, so codes are locked for a while (" + when + ", " + e.Detail + ").",
			e.Username + "'s two-factor codes were locked after several wrong codes (" + when + ").", e.Username
	case "password reset":
		n := first()
		return "Your password was reset " + by + " (" + when + "). If you didn't ask for this, tell your lab's Owner.",
			n + "'s password was reset " + by + " (" + when + ").", n
	case "2FA reset":
		n := first()
		return "Two-factor authentication was reset for your account " + by + " (" + when + "). Set it up again when you next sign in.",
			"Two-factor authentication was reset for " + n + " " + by + " (" + when + ").", n
	case "user add":
		if strings.Contains(e.Detail, "(owner)") || strings.Contains(e.Detail, "(admin)") {
			return "", "A new account: " + e.Detail + ", added " + by + " (" + when + ").", ""
		}
	case "user role":
		if strings.HasSuffix(e.Detail, "owner") || strings.HasSuffix(e.Detail, "admin") {
			return "", "An account's role changed: " + e.Detail + ", " + by + " (" + when + ").", ""
		}
	case AuditServerJoined:
		return "", "A server joined the lab: " + e.Detail + " (" + when + ").", ""
	case AuditTookOver:
		to, from, _ := strings.Cut(strings.TrimSuffix(e.Detail, " via command line"), " from ")
		return "", to + " took over running the lab from " + from + ". This was done " + by + " (" + when + ").", ""
	case AuditVPNDeviceAdded:
		return "A device was added to your account on the lab's VPN: " + e.Detail + " (" + when + "). If it wasn't you, remove it on " +
				"Your account and change your password.",
			e.Username + " added a device to the lab's VPN: " + e.Detail + " (" + when + ").", e.Username
	case AuditPasskeyAdded:
		return "A passkey was added to your account: " + e.Detail + " (" + when + "). If it wasn't you, remove it on Your account → Security " +
			"and change your password.", "", e.Username
	case AuditPasskeyCopied:
		return "Roostack refused your passkey " + e.Detail + " (" + when + "): its counter went backwards, which means a copy of it may be " +
				"in use. Remove it on Your account → Security and add a new one.",
			e.Username + "'s passkey " + e.Detail + " was refused, as a copy of it may be in use (" + when + ").", e.Username
	case AuditGuestJoined:
		return "", "Another lab started storing its backups here: " + e.Detail + " (" + when + ").", ""
	case AuditPublicPaused:
		if paused == manager.ClosedWhat {
			return "", "Public access was closed completely " + by + " (" + when + "). Visitors from the internet can't connect at all." +
				stillAtHome("Everything", internet), ""
		}
		if paused == RelayPauseWhat {
			return "", "Public access to " + paused + " was paused " + by + " (" + when + "). Visitors from the internet are getting a connection error." +
				stillAtHome("Everything", internet), ""
		}
		return "", "Public access to " + paused + " was paused " + by + " (" + when + "). Visitors from the internet are seeing a page " +
			"saying it's closed." + stillAtHome("It", internet), ""
	case manager.AuditAdvisoryPaused:
		svc, what, _ := strings.Cut(e.Detail, ": ")
		return "", "Roostack paused public access to " + svc + " (" + when + ") because the service registry published a security problem in it: " +
			what + ". Visitors from the internet are seeing a page saying it's closed." + stillAtHome("It", internet) +
			" Updating it will fix it.", ""
	case manager.AuditAdvisoryOpened:
		svc, why, _ := strings.Cut(e.Detail, ": ")
		if svc == manager.ClosedWhat {
			return "", "Roostack opened public access again after it was closed completely (" + when + "): " + why + ".", ""
		}
		return "", "Roostack opened public access to " + svc + " again (" + when + "): " + why + ".", ""
	case manager.AuditAdvisory:
		svc, what, _ := strings.Cut(e.Detail, ": ")
		if strings.HasPrefix(svc, "Roostack ") {
			return "", "The service registry warns of a security problem in " + svc + " itself (" + when + "): " + what + ". Pausing public " +
				"access can't keep visitors from it, so close public access completely from Home until Roostack is updated.", ""
		}
		return "", "The service registry warns of a security problem in " + svc + " (" + when + "): " + what + ".", ""
	case AuditPublicOpened:
		if paused == manager.ClosedWhat {
			return "", "Public access was opened again " + by + " (" + when + ") after it was closed completely.", ""
		}
		return "", "Public access to " + paused + " was opened again " + by + " (" + when + ").", ""
	}
	return "", "", ""
}

// followProblems compares what needs attention for u now with what was
// seen before: new ones once they've lasted long enough, reminders, and
// the ones that cleared.
func (n *Notifier) followProblems(ctx context.Context, lab *Lab, u *store.User, groups map[string]bool, now time.Time, m *notifyMail) error {
	known, err := n.Store.Notices(ctx, u.ID)
	if err != nil {
		return err
	}
	seen := map[string]bool{}
	for _, it := range lab.For(ctx, u) {
		if it.Level != Problem && it.Level != Warning || !groups[it.Group] {
			continue
		}
		waiting := it.Group == GroupWaiting
		key := it.Key
		seen[key] = true
		nt, ok := known[key]
		if !ok {
			nt = store.Notice{Key: key, FirstSeen: now}
		}
		nt.GoneSince = time.Time{} // back (or never gone): not fixed
		nt.Text = it.Text + lab.linkLine(it.Link)
		item := mailkit.Item{Text: it.Text, LinkText: it.LinkText, Tone: mailkit.Warn}
		if it.Level == Problem {
			item.Tone = mailkit.Bad
		}
		if lab.linkLine(it.Link) != "" {
			item.URL = lab.uiURL(it.Link)
		}
		delay := notifyDelay
		if waiting {
			delay = notifyWaitingDelay
		}
		switch {
		case nt.SentAt.IsZero() && now.Sub(nt.FirstSeen) >= delay:
			m.fresh, m.keys = append(m.fresh, item), append(m.keys, key)
		case !nt.SentAt.IsZero() && now.Sub(nt.SentAt) >= notifyRemind:
			item.Detail = "(since " + nt.FirstSeen.Local().Format("2 January at 15:04") + ")"
			m.still = append(m.still, item)
			m.keys = append(m.keys, key)
		}
		if err := n.Store.SaveNotice(ctx, u.ID, nt); err != nil {
			return err
		}
	}
	// Gone: "Fixed" once it has stayed gone as long as a problem must last
	// to be emailed, so a moment's gap (a server between retries) isn't
	// news. Never emailed: forgotten at once.
	for key, nt := range known {
		if seen[key] {
			continue
		}
		if !nt.SentAt.IsZero() {
			if nt.GoneSince.IsZero() {
				nt.GoneSince = now
				if err := n.Store.SaveNotice(ctx, u.ID, nt); err != nil {
					return err
				}
				continue
			}
			if now.Sub(nt.GoneSince) < notifyDelay {
				continue
			}
			m.fixed = append(m.fixed, words.FirstLine(nt.Text))
		}
		if err := n.Store.DeleteNotice(ctx, u.ID, key); err != nil {
			return err
		}
	}
	return nil
}

// markSent records what was emailed, after it went.
func (n *Notifier) markSent(ctx context.Context, u *store.User, now time.Time, m *notifyMail) {
	if len(m.keys) > 0 {
		known, err := n.Store.Notices(ctx, u.ID)
		if err != nil {
			return
		}
		for _, key := range m.keys {
			if nt, ok := known[key]; ok {
				nt.SentAt = now
				n.Store.SaveNotice(ctx, u.ID, nt)
			}
		}
	}
	if m.weekly != "" {
		n.Store.SetSetting(ctx, weeklyKey+strconv.FormatInt(u.ID, 10), strconv.FormatInt(now.Unix(), 10))
	}
}

// uiURL is Roostack's own address, for links in emails: UIHost, or
// roost.<domain> when it isn't set.
func (lab *Lab) uiURL(path string) string {
	if lab.Domain == "" {
		return ""
	}
	host := lab.UIHost
	if host == "" {
		host = "roost." + lab.Domain
	}
	return "https://" + host + path
}

func (lab *Lab) linkLine(path string) string {
	if u := lab.uiURL(path); u != "" && path != "" {
		return "\n  " + u
	}
	return ""
}

// composeNotification writes one person's email: its subject, and what
// it says, as plain text (Text) and HTML, a section per kind of notice
// in its status colour.
func composeNotification(l *Lab, u *store.User, m *notifyMail) (subject string, e mailkit.Email) {
	lab := l.LabName
	if lab == "" {
		lab = "Your lab"
	}
	e = mailkit.Email{Brand: mailkit.Roostack, Heading: lab, Blocks: []mailkit.Block{mailkit.Paragraph("Hello " + u.Username + ",")}}
	plain := func(lines []string, tone mailkit.Tone) []mailkit.Item {
		var out []mailkit.Item
		for _, l := range lines {
			out = append(out, mailkit.Item{Text: l, Tone: tone})
		}
		return out
	}
	section := func(title string, tone mailkit.Tone, items []mailkit.Item) {
		if len(items) > 0 {
			e.Blocks = append(e.Blocks, mailkit.Section{Title: title, Tone: tone, Items: items})
		}
	}
	section("Security", mailkit.Highlight, plain(m.security, mailkit.Highlight))
	section("Needs attention", mailkit.Bad, m.fresh)
	section("Still needs attention", mailkit.Warn, m.still)
	section("Fixed", mailkit.OK, plain(m.fixed, mailkit.OK))
	if m.weekly != "" {
		e.Blocks = append(e.Blocks, mailkit.Section{Title: "This week"})
		e.Blocks = append(e.Blocks, mailkit.FromText(m.weekly)...)
	}
	e.Footer = []mailkit.Block{mailkit.Paragraph("Roostack, for " + lab + ".")}
	if link := l.uiURL("/account/notifications"); link != "" {
		e.Footer = append(e.Footer, mailkit.Link{Label: "Choose which emails you get", URL: link})
	}

	texts := func(items []mailkit.Item) []string {
		var out []string
		for _, it := range items {
			out = append(out, it.Text)
		}
		return out
	}
	headline := func(prefix string, lines []string) string {
		t := words.FirstLine(lines[0])
		if len(t) > 80 {
			t = t[:77] + "…"
		}
		if len(lines) > 1 {
			t += fmt.Sprintf(" (and %d more)", len(lines)-1)
		}
		return prefix + t
	}
	switch {
	case len(m.security) > 0:
		subject = headline("Security: ", m.security)
	case len(m.fresh) > 0:
		subject = headline("Needs attention: ", texts(m.fresh))
	case len(m.still) > 0:
		subject = headline("Still needs attention: ", texts(m.still))
	case len(m.fixed) > 0:
		subject = headline("Fixed: ", m.fixed)
	default:
		subject = "This week"
	}
	return "[" + lab + "] " + subject, e
}
