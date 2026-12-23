package web

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"net"
	"net/http"
	"strings"
	"time"

	"roostack.cloud/roostack/authkit"
	"roostack.cloud/roostack/internal/attention"
	"roostack.cloud/roostack/internal/sso"
	"roostack.cloud/roostack/internal/store"
	"roostack.cloud/roostack/internal/words"
)

// Logging in to Roostack's own pages: the password, then the two-factor
// code, the session they start, and logging out (SPEC.md §5).

const (
	sessionCookie   = "roostack_session"
	sessionDuration = 7 * 24 * time.Hour
	// pendingCookie links the password step of a login to the 2FA step.
	pendingCookie   = "roostack_pending"
	pendingDuration = 5 * time.Minute
	// failedLoginDelay slows down password guessing. Caddy rate limiting is
	// the main defence (SPEC.md §6.10).
	failedLoginDelay = 500 * time.Millisecond
)

type pendingLogin struct {
	userID   int64
	remember bool   // "keep me signed in" was ticked
	next     string // the page to go to afterwards (localNext)
	// pagesOnly: a sign-in at my.<domain> that the sign-in page itself
	// turns away (a temporary password, two-factor to turn on), going on to
	// Roostack's pages for that step alone (pagessignin.go).
	pagesOnly bool
}

// wrongPassword counts a wrong password for the username typed
// (passwordTries) and tells the lab's Owners when an account (u, nil for
// none) has had passwordWarnTries in a day.
func (s *Server) wrongPassword(r *http.Request, username string, u *store.User) {
	day, addrs := s.passwordTries.fail(username, visitorAddr(r), time.Now())
	if day > 0 && u != nil {
		s.Store.Audit(r.Context(), u, attention.AuditPasswordGuesses, fmt.Sprintf("%d times today, from %d %s", day, addrs,
			map[bool]string{true: "address", false: "addresses"}[addrs == 1]))
	}
}

// slowedMessage answers a try that must wait (passwordTries.wait).
func slowedMessage(wait time.Duration) string {
	secs := int((wait + time.Second - 1) / time.Second) // rounded up
	return fmt.Sprintf("Too many wrong passwords for this username, so Roostack is slowing tries down: try again in %s.",
		words.Count(int64(secs), "second", "seconds"))
}

// busyMessage answers a password that couldn't be checked because too many
// were being checked at once (authkit.ErrBusy): never "wrong password".
const busyMessage = "Too many people are signing in right now: try again in a moment."

func (s *Server) loginPage(w http.ResponseWriter, r *http.Request) {
	if s.needsSetup() {
		redirect(w, r, "/setup")
		return
	}
	// Roostack's own login page stays at /login?here, for when the sign-in
	// page can't be reached.
	if s.pagesSignIn(r) && !r.URL.Query().Has("here") {
		s.toSignInPage(w, r)
		return
	}
	s.renderLogin(w, r, map[string]any{"Next": nextOf(r)})
}

func (s *Server) loginSubmit(w http.ResponseWriter, r *http.Request) {
	username := strings.TrimSpace(r.FormValue("username"))
	u, err := s.Store.UserByUsername(r.Context(), username)
	ok, known := false, err == nil
	if wait := s.passwordTries.wait(username, time.Now()); wait > 0 && !(known && s.knownDevice(r, u, "")) {
		w.WriteHeader(http.StatusTooManyRequests)
		s.renderLogin(w, r, map[string]any{"Error": slowedMessage(wait), "Username": username, "Next": localNext(r.FormValue("next"))})
		return
	}
	switch {
	case err == nil:
		ok, err = authkit.VerifyPassword(u.PasswordHash, r.FormValue("password"))
	case errors.Is(err, store.ErrNotFound):
		err = authkit.VerifyNoAccount(r.FormValue("password"))
	default:
		s.serverError(w, err)
		return
	}
	if errors.Is(err, authkit.ErrBusy) {
		w.WriteHeader(http.StatusServiceUnavailable)
		s.renderLogin(w, r, map[string]any{"Error": busyMessage, "Username": username, "Next": localNext(r.FormValue("next"))})
		return
	}
	if err != nil && known {
		s.Log.Error("verify password", "user", username, "err", err)
	}
	if !ok {
		// What was typed isn't logged or audited unless it's an account's
		// name: people type passwords into the wrong box.
		who := "an unknown username"
		if known {
			who = u.Username
		}
		s.Log.Warn("failed login", "user", who, "remote", visitorAddr(r))
		s.Store.Audit(r.Context(), nil, "failed login", who+" from "+visitorAddr(r))
		s.wrongPassword(r, username, u)
		time.Sleep(s.failedLoginDelay)
		w.WriteHeader(http.StatusUnauthorized)
		s.renderLogin(w, r, map[string]any{"Error": "Wrong username or password.", "Username": username, "Next": localNext(r.FormValue("next"))})
		return
	}
	s.passwordTries.clear(username)
	if s.secondStep(u, s.twoFactorRequired(u)) {
		// Say so now rather than after a code that can't work.
		if until := authkit.TOTPLockedUntil(u.TOTPFailures, u.TOTPFailedAt); u.TOTPSecret != "" && u.Passkeys == 0 && time.Now().Before(until) {
			w.WriteHeader(http.StatusTooManyRequests)
			s.renderLogin(w, r, map[string]any{"Error": lockedMessage(until), "Username": username, "Next": localNext(r.FormValue("next"))})
			return
		}
		s.startPending(w, r, u)
		return
	}
	if err := s.startSession(w, r, u, r.FormValue("remember") == "on"); err != nil {
		s.serverError(w, err)
		return
	}
	s.Store.Audit(r.Context(), u, "login", "")
	s.noteDevice(w, r, u)
	redirect(w, r, localNext(r.FormValue("next")))
}

// secondStep says whether signing in with u's password asks for a second
// step: their code whenever they have an authenticator app, and their
// passkey when they have one and must use two-factor (required). Without
// that, a passkey is another way in, and the password alone still works.
func (s *Server) secondStep(u *store.User, required bool) bool {
	return u.TOTPSecret != "" || (u.Passkeys > 0 && required)
}

// startPending records a login that passed the password step and asks for
// the 2FA code.
func (s *Server) startPending(w http.ResponseWriter, r *http.Request, u *store.User) {
	token, err := authkit.NewToken()
	if err != nil {
		s.serverError(w, err)
		return
	}
	s.pending.put(originOf(r)+authkit.HashToken(token), &pendingLogin{userID: u.ID,
		remember: r.FormValue("remember") == "on", next: localNext(r.FormValue("next"))}, time.Now().Add(pendingDuration))
	http.SetCookie(w, &http.Cookie{
		Name: pendingCookie, Value: token, Path: "/login", MaxAge: int(pendingDuration.Seconds()),
		HttpOnly: true, SameSite: http.SameSiteStrictMode, Secure: isHTTPS(r),
	})
	s.render(w, "totp", s.secondStepView(r, u, ""))
}

// secondStepView is what the step after a password offers: the code, a
// passkey, or both.
func (s *Server) secondStepView(r *http.Request, u *store.User, msg string) map[string]any {
	v := map[string]any{"Code": u.TOTPSecret != "", "Passkey": u.Passkeys > 0 && s.passkeysWork(r),
		"NoPasskeyHere": u.Passkeys > 0 && !s.passkeysWork(r), "UIHost": s.UIHost}
	if msg != "" {
		v["Error"] = msg
	}
	return v
}

// loginPasskeyOptions starts the step after a password with a passkey.
func (s *Server) loginPasskeyOptions(w http.ResponseWriter, r *http.Request) {
	c, err := r.Cookie(pendingCookie)
	if err != nil {
		passkeyBeginError(w, http.StatusBadRequest, "That took too long. Please log in again.")
		return
	}
	p, ok := s.pending.get(originOf(r) + authkit.HashToken(c.Value))
	if !ok {
		passkeyBeginError(w, http.StatusBadRequest, "That took too long. Please log in again.")
		return
	}
	u, err := s.Store.UserByID(r.Context(), p.userID)
	if err != nil {
		s.serverError(w, err)
		return
	}
	s.passkeySecondBegin(w, r, u)
}

// loginPasskey signs in with a passkey alone, at Roostack's own address.
func (s *Server) loginPasskey(w http.ResponseWriter, r *http.Request) {
	next := localNext(r.FormValue("next"))
	u, ok := s.finishPasskeyLogin(w, r)
	if !ok {
		time.Sleep(s.failedLoginDelay)
		w.WriteHeader(http.StatusUnauthorized)
		s.renderLogin(w, r, map[string]any{"Error": passkeyFailed, "Next": next})
		return
	}
	if err := s.startSession(w, r, u, r.FormValue("remember") == "on"); err != nil {
		s.serverError(w, err)
		return
	}
	s.Store.Audit(r.Context(), u, "login", "with a passkey")
	s.noteDevice(w, r, u)
	redirect(w, r, next)
}

func (s *Server) loginTOTP(w http.ResponseWriter, r *http.Request) {
	c, err := r.Cookie(pendingCookie)
	if err != nil {
		redirect(w, r, "/login")
		return
	}
	key := originOf(r) + authkit.HashToken(c.Value)
	p, ok := s.pending.get(key)
	if !ok {
		s.renderLogin(w, r, map[string]any{"Error": "That took too long. Please log in again."})
		return
	}

	u, err := s.Store.UserByID(r.Context(), p.userID)
	if err != nil {
		s.serverError(w, err)
		return
	}
	how := "with two-factor code"
	if hasPasskeyAnswer(r) {
		if !s.checkPasskeyOf(w, r, u, ceremonySecond) {
			time.Sleep(s.failedLoginDelay)
			w.WriteHeader(http.StatusUnauthorized)
			s.render(w, "totp", s.secondStepView(r, u, passkeyFailed))
			return
		}
		how = "with a passkey"
	} else {
		res, until, err := s.checkCode(r.Context(), u.ID, r.FormValue("code"))
		if err != nil {
			s.serverError(w, err)
			return
		}
		if res != codeOK {
			s.Log.Warn("failed 2FA code", "user", u.Username, "remote", visitorAddr(r))
			time.Sleep(s.failedLoginDelay)
			if res == codeLocked {
				s.Store.Audit(r.Context(), u, attention.AuditLocked, "at login")
				s.pending.delete(key)
				w.WriteHeader(http.StatusTooManyRequests)
				s.renderLogin(w, r, map[string]any{"Error": lockedMessage(until)})
				return
			}
			w.WriteHeader(http.StatusUnauthorized)
			s.render(w, "totp", s.secondStepView(r, u, codeMessage(res, until)))
			return
		}
	}

	s.pending.delete(key)
	http.SetCookie(w, &http.Cookie{Name: pendingCookie, Value: "", Path: "/login", MaxAge: -1, HttpOnly: true})
	if err := s.startSession(w, r, u, p.remember); err != nil {
		s.serverError(w, err)
		return
	}
	s.Store.Audit(r.Context(), u, "login", how)
	s.noteDevice(w, r, u)
	redirect(w, r, p.next)
}

func (s *Server) logout(w http.ResponseWriter, r *http.Request) {
	if s.endSession(w, r) {
		// Signed out of the sign-in page too: it says so.
		redirect(w, r, "https://"+s.SignInHost+sso.PathSignOut)
		return
	}
	redirect(w, r, "/login")
}

// endSession logs this browser out, and out of the sign-in at
// my.<domain> its session came from, if any (one sign-in, one
// sign-out: SPEC.md §5.2). It reports whether there was one.
func (s *Server) endSession(w http.ResponseWriter, r *http.Request) bool {
	signedIn := false
	if c, err := r.Cookie(sessionCookie); err == nil {
		hash := authkit.HashToken(c.Value)
		if signIn, err := s.Store.SessionSignIn(r.Context(), hash); err == nil && signIn != "" {
			s.Store.DeleteSession(r.Context(), signIn) // and this session with it
			signedIn = true
			if u := currentUser(r); u != nil {
				s.Store.Audit(r.Context(), u, "signed out", "of Roostack's pages and the sign-in page")
			}
		}
		s.Store.DeleteSession(r.Context(), hash)
	}
	http.SetCookie(w, &http.Cookie{Name: sessionCookie, Value: "", Path: "/", MaxAge: -1, HttpOnly: true})
	return signedIn
}

// startSession signs u in. remember ("keep me signed in", if offered)
// makes it last rememberDuration on this browser without the idle limit;
// otherwise the cookie ends with the browser (session.go).
func (s *Server) startSession(w http.ResponseWriter, r *http.Request, u *store.User, remember bool) error {
	token, err := authkit.NewToken()
	if err != nil {
		return err
	}
	// Not on the setup pages: their sessions end when they close.
	remember = remember && s.offerRemember(r.Context()) && !fromSetupListener(r)
	expires := time.Now().Add(sessionDuration)
	if remember {
		expires = time.Now().Add(rememberDuration)
	}
	if err := s.Store.CreateSessionAt(r.Context(), sessionOrigin(r), authkit.HashToken(token), u.ID, expires, remember); err != nil {
		return err
	}
	s.noteSessionDevice(r, authkit.HashToken(token))
	c := &http.Cookie{Name: sessionCookie, Value: token, Path: "/", HttpOnly: true, SameSite: http.SameSiteLaxMode, Secure: isHTTPS(r)}
	if remember {
		c.Expires = expires
	}
	http.SetCookie(w, c)
	return nil
}

// isHTTPS reports whether the browser connection is HTTPS. Behind Caddy the
// request arrives over plain HTTP with X-Forwarded-Proto set.
func isHTTPS(r *http.Request) bool {
	return r.TLS != nil || r.Header.Get("X-Forwarded-Proto") == "https"
}

// deviceCookie marks a browser someone has logged in from, so a login
// from a new one can be a security email, and wrong passwords from
// elsewhere don't hold this one up (passwordTries). The sign-in page has
// one of its own, as its address is another.
const deviceCookie = "roostack_device"

// deviceHash is how a browser's mark is stored: at is "" on Roostack's own
// pages, or store.SignInDevice on the sign-in page.
func deviceHash(at, token string) string {
	sum := sha256.Sum256([]byte(token))
	return at + hex.EncodeToString(sum[:])
}

// deviceToken is the mark r's browser has, or "".
func deviceToken(r *http.Request) string {
	if c, err := r.Cookie(deviceCookie); err == nil && len(c.Value) == 32 {
		return c.Value
	}
	return ""
}

// knownDevice says whether u has logged in from r's browser before, there
// (at, as for deviceHash).
func (s *Server) knownDevice(r *http.Request, u *store.User, at string) bool {
	token := deviceToken(r)
	if token == "" {
		return false
	}
	known, err := s.Store.HasDevice(r.Context(), u.ID, deviceHash(at, token))
	if err != nil {
		s.Log.Error("looking for a known device", "err", err)
	}
	return known
}

// rememberDevice marks the browser u just logged in from. It reports
// whether that's another browser for someone who has logged in before.
func (s *Server) rememberDevice(w http.ResponseWriter, r *http.Request, u *store.User, at string) bool {
	token := deviceToken(r)
	if token == "" {
		b := make([]byte, 16)
		rand.Read(b)
		token = hex.EncodeToString(b)
	}
	isNew, hadOthers, err := s.Store.KnownDevice(r.Context(), u.ID, deviceHash(at, token), time.Now())
	if err != nil {
		s.Log.Error("remembering a device", "err", err)
		return false
	}
	http.SetCookie(w, &http.Cookie{Name: deviceCookie, Value: token, Path: "/", MaxAge: 400 * 24 * 3600,
		HttpOnly: true, SameSite: http.SameSiteLaxMode, Secure: isHTTPS(r)})
	return isNew && hadOthers
}

// noteDevice remembers the browser u just logged in to Roostack's pages
// from; a new one, for someone who has logged in before, is audited (and so
// emailed).
func (s *Server) noteDevice(w http.ResponseWriter, r *http.Request, u *store.User) {
	if fromSetupListener(r) {
		return // no cookie that outlives the setup pages (SPEC.md §6.3.2)
	}
	if s.rememberDevice(w, r, u, "") {
		s.Store.Audit(r.Context(), u, attention.AuditNewDevice, deviceDescription(r))
	}
}

// visitorAddr is the address a request came from. Caddy passes requests on
// from this server's own address and puts the visitor's last in
// X-Forwarded-For (it trusts no proxies in front of it), so the header
// counts only on a request from this server.
func visitorAddr(r *http.Request) string {
	if fromLoopback(r) {
		fwd := strings.Split(r.Header.Get("X-Forwarded-For"), ",")
		if ip := strings.TrimSpace(fwd[len(fwd)-1]); ip != "" {
			return ip
		}
	}
	ip, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		return r.RemoteAddr
	}
	return ip
}

// deviceDescription says where a login came from: the address, and the
// browser and system as the browser names them.
func deviceDescription(r *http.Request) string {
	return "from " + visitorAddr(r) + ", " + deviceName(r.UserAgent())
}

// deviceName is the browser and system as a browser names them, shortened:
// "Firefox on Linux", or "an unknown browser".
func deviceName(ua string) string {
	browser := "an unknown browser"
	for _, b := range []string{"Firefox", "Edg", "Chrome", "Safari"} {
		if strings.Contains(ua, b+"/") {
			browser = map[string]string{"Edg": "Edge"}[b]
			if browser == "" {
				browser = b
			}
			break
		}
	}
	system := ""
	for _, o := range []string{"Android", "iPhone", "iPad", "Windows", "Mac OS X", "Linux"} {
		if strings.Contains(ua, o) {
			system = " on " + map[string]string{"Mac OS X": "a Mac"}[o]
			if system == " on " {
				system = " on " + o
			}
			break
		}
	}
	return browser + system
}

// noteSessionDevice records the browser a session was just signed in from,
// for Your account (SPEC.md §5.3).
func (s *Server) noteSessionDevice(r *http.Request, hash string) {
	if err := s.Store.SetSessionDevice(r.Context(), hash, deviceName(r.UserAgent())); err != nil {
		s.Log.Error("recording a session's device", "err", err)
	}
}
