package web

import (
	"errors"
	"net/http"
	"strings"
	"time"

	"roostack.cloud/roostack/authkit"
	"roostack.cloud/roostack/internal/store"
)

// Checking passwords (SPEC.md §5): checkLogin for someone signing in, on
// either page, and checkPassword for someone signed in who's asked again.

// loginAt is what differs between the two pages that take a username and
// password.
type loginAt struct {
	failed string // a wrong one, in the server's log
	where  string // the page, in the audit log
	email  bool   // an email address does for the username
	device string // where its browsers are remembered (deviceHash)
}

var (
	atPages  = loginAt{failed: "failed login"}
	atSignIn = loginAt{failed: "failed sign-in", where: " on the sign-in page", email: true, device: store.SignInDevice}
)

// checkLogin checks the username typed and r's password. It returns whose
// they are, or the status and what to tell the person: to wait
// (passwordTries), to try again in a moment, or that one of them is wrong,
// without saying which. A wrong one is audited, counted and slowed down. err
// is the server's own problem.
func (s *Server) checkLogin(r *http.Request, at loginAt, name string) (u *store.User, status int, msg string, err error) {
	ctx, password := r.Context(), r.FormValue("password")
	u, err = s.Store.UserByUsername(ctx, name)
	if at.email && errors.Is(err, store.ErrNotFound) && strings.Contains(name, "@") {
		u, err = s.Store.UserByEmail(ctx, name)
	}
	known := err == nil
	if err != nil && !errors.Is(err, store.ErrNotFound) {
		return nil, 0, "", err
	}
	if wait := s.passwordTries.wait(name, time.Now()); wait > 0 && !(known && s.knownDevice(r, u, at.device)) {
		return nil, http.StatusTooManyRequests, slowedMessage(wait), nil
	}
	ok := false
	if known {
		ok, err = s.verifyPassword(u.PasswordHash, password)
	} else {
		err = authkit.VerifyNoAccount(password)
	}
	if errors.Is(err, authkit.ErrBusy) {
		return nil, http.StatusServiceUnavailable, busyMessage, nil
	}
	if err != nil && known {
		s.Log.Error("verify password", "user", u.Username, "err", err)
	}
	if !ok {
		// What was typed isn't logged or audited unless it's an account's
		// name: people type passwords into the wrong box.
		who := "an unknown username"
		if known {
			who = u.Username
		} else {
			u = nil
		}
		s.Log.Warn(at.failed, "user", who, "remote", visitorAddr(r))
		s.Store.Audit(ctx, nil, "failed sign-in", who+at.where+" from "+visitorAddr(r))
		s.wrongPassword(r, name, u)
		time.Sleep(s.failedLoginDelay)
		return nil, http.StatusUnauthorized, "Wrong username or password.", nil
	}
	s.passwordTries.clear(name)
	return u, http.StatusOK, "", nil
}

// passwordResult is the outcome of checking a signed-in person's password.
type passwordResult int

const (
	passwordOK passwordResult = iota
	passwordWrong
	// passwordBusy: too many were being checked at once (busyMessage), so
	// it isn't a wrong try.
	passwordBusy
)

// checkPassword checks the password of someone signed in, asked for it
// again, and slows a wrong one down. err says their hash can't be read,
// which is passwordWrong too.
func (s *Server) checkPassword(u *store.User, password string) (passwordResult, error) {
	ok, err := s.verifyPassword(u.PasswordHash, password)
	if errors.Is(err, authkit.ErrBusy) {
		return passwordBusy, nil
	}
	if err != nil {
		s.Log.Error("verify password", "user", u.Username, "err", err)
	}
	if err != nil || !ok {
		time.Sleep(s.failedLoginDelay)
		return passwordWrong, err
	}
	return passwordOK, nil
}
