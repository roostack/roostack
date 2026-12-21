package node

import (
	"crypto/sha256"
	"encoding/hex"
	"log/slog"
	"net/http"
	"net/http/httputil"
	"sync"
	"time"

	"roostack.cloud/roostack/internal/caddy"
)

// WallMemoryFor is how long a server remembers the sign-in page's yes for
// a walled service's visitor, to let them in while it can't reach the
// controller (SPEC.md §5.2, §10.5, "Serving directly").
const WallMemoryFor = 24 * time.Hour

// wallMemoryMax is the most answers kept; the oldest go first.
const wallMemoryMax = 10000

// WallMemory remembers, in memory only, the sign-in page's yes for each
// visitor of a walled service this server's Caddy serves itself, and gives
// it again while the controller can't be reached at all, for up to
// WallMemoryFor after the sign-in page gave it, when On says so (the
// Owner's choice, Settings → Sign-in). It never remembers a refusal, and
// any answer from the controller replaces what it remembered, so a person
// signed out or removed is refused as soon as the controller answers
// again.
type WallMemory struct {
	// On says whether to let people in from memory now.
	On  func() bool
	Log *slog.Logger
	// now is the time (tests replace it).
	now func() time.Time

	mu      sync.Mutex
	yes     map[string]wallYes
	offline bool
}

type wallYes struct {
	header http.Header
	at     time.Time
}

// wallKey is what a check is remembered by: a hash of the visitor's
// sign-in cookie for the service, with the service and its address; ""
// without a cookie, which is never let in from memory.
func wallKey(r *http.Request) string {
	c, err := r.Cookie(caddy.WallCookie)
	if err != nil || c.Value == "" {
		return ""
	}
	sum := sha256.Sum256([]byte(c.Value + "\x00" + r.URL.Query().Get("service") + "\x00" + r.Header.Get("X-Forwarded-Host")))
	return hex.EncodeToString(sum[:])
}

func (w *WallMemory) clock() time.Time {
	if w.now != nil {
		return w.now()
	}
	return time.Now()
}

func (w *WallMemory) on() bool { return w.On != nil && w.On() }

// Wrap makes p, the wall relay's proxy for the checks, remember the
// sign-in page's answers and give them again while the controller can't be
// reached.
func (w *WallMemory) Wrap(p *httputil.ReverseProxy) {
	p.ModifyResponse = func(resp *http.Response) error {
		w.answered(resp.Request, resp)
		return nil
	}
	p.ErrorHandler = func(rw http.ResponseWriter, r *http.Request, err error) {
		if h, ok := w.recall(r, err); ok {
			for _, name := range caddy.RemoteHeaders {
				if v := h.Get(name); v != "" {
					rw.Header().Set(name, v)
				}
			}
			rw.WriteHeader(http.StatusOK)
			return
		}
		if w.Log != nil {
			w.Log.Warn("passing a walled service's sign-in check on", "err", err)
		}
		rw.WriteHeader(http.StatusBadGateway)
	}
}

// answered records the controller's answer to a check: its yes, while
// remembering is on, replacing any earlier one; anything else forgets it.
func (w *WallMemory) answered(r *http.Request, resp *http.Response) {
	key := wallKey(r)
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.offline {
		w.offline = false
		if w.Log != nil {
			w.Log.Info("the sign-in page answers again, so walled services are asking it again")
		}
	}
	if key == "" {
		return
	}
	if resp.StatusCode != http.StatusOK || !w.on() {
		delete(w.yes, key)
		return
	}
	if w.yes == nil {
		w.yes = map[string]wallYes{}
	}
	h := http.Header{}
	for _, name := range caddy.RemoteHeaders {
		if v := resp.Header.Get(name); v != "" {
			h.Set(name, v)
		}
	}
	w.yes[key] = wallYes{header: h, at: w.clock()}
	w.pruneLocked()
}

// recall gives the remembered yes for a check that couldn't reach the
// controller (err), if remembering is on and it's recent enough.
func (w *WallMemory) recall(r *http.Request, err error) (http.Header, bool) {
	key := wallKey(r)
	w.mu.Lock()
	defer w.mu.Unlock()
	if !w.offline {
		w.offline = true
		if w.Log != nil {
			msg := "can't reach the sign-in page, so walled services will refuse everyone until it answers again"
			if w.on() {
				msg = "can't reach the sign-in page, so walled services will let in only people it said yes to in the last 24 hours, until it answers again"
			}
			w.Log.Warn(msg, "err", err)
		}
	}
	if !w.on() {
		w.yes = nil
		return nil, false
	}
	y, ok := w.yes[key]
	if !ok || key == "" || w.clock().Sub(y.at) > WallMemoryFor {
		return nil, false
	}
	if w.Log != nil {
		w.Log.Info("letting someone in without the sign-in page, which can't be reached",
			"user", y.header.Get(caddy.RemoteUser), "service", r.URL.Query().Get("service"), "address", r.Header.Get("X-Forwarded-Host"),
			"answered", y.at.Format(time.RFC3339))
	}
	return y.header, true
}

// pruneLocked forgets answers too old to use, and the oldest past
// wallMemoryMax.
func (w *WallMemory) pruneLocked() {
	now := w.clock()
	for k, y := range w.yes {
		if now.Sub(y.at) > WallMemoryFor {
			delete(w.yes, k)
		}
	}
	for len(w.yes) > wallMemoryMax {
		var oldest string
		var at time.Time
		for k, y := range w.yes {
			if oldest == "" || y.at.Before(at) {
				oldest, at = k, y.at
			}
		}
		delete(w.yes, oldest)
	}
}
