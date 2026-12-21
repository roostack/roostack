package node

import (
	"cmp"
	"context"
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

// wallProbeEvery is how often a server asks whether the controller
// answers again, while it can't be reached.
const wallProbeEvery = 5 * time.Second

// WallMemory remembers, in memory only, the sign-in page's yes for each
// visitor of a walled service this server's Caddy serves itself, and gives
// it again while the controller can't be reached at all, for up to
// WallMemoryFor after the sign-in page gave it, when On says so (the
// Owner's choice, Settings → Sign-in). It never remembers a refusal, and
// any answer from the controller replaces what it remembered, so a person
// signed out or removed is refused as soon as the controller answers
// again.
//
// Once a check can't reach the controller, the checks are answered at once
// from memory, without trying the controller, while Probe asks it every
// few seconds in the background; the first answer ends that, and the
// checks go to the controller again.
type WallMemory struct {
	// On says whether to let people in from memory now.
	On  func() bool
	Log *slog.Logger
	// Probe asks the controller for any answer at all: nil once it
	// answers. Without it, every check tries the controller first.
	Probe func(context.Context) error
	// every is how often Probe runs (tests shorten it).
	every time.Duration
	// now is the time (tests replace it).
	now func() time.Time

	mu      sync.Mutex
	yes     map[string]wallYes
	offline bool
	// logged are the visitors let in from memory since the controller was
	// last reached, so that the log says so once for each.
	logged map[string]bool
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
// reached, and returns the handler for the checks. ctx ends its probing.
func (w *WallMemory) Wrap(ctx context.Context, p *httputil.ReverseProxy) http.Handler {
	p.ModifyResponse = func(resp *http.Response) error {
		w.answered(resp.Request, resp)
		return nil
	}
	p.ErrorHandler = func(rw http.ResponseWriter, r *http.Request, err error) {
		w.lost(ctx, err)
		w.answer(rw, r)
	}
	return http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
		if w.Probe != nil && w.isOffline() {
			w.answer(rw, r)
			return
		}
		p.ServeHTTP(rw, r)
	})
}

// answer gives the remembered yes for a check, or refuses it (502).
func (w *WallMemory) answer(rw http.ResponseWriter, r *http.Request) {
	if h, ok := w.recall(r); ok {
		for _, name := range caddy.RemoteHeaders {
			if v := h.Get(name); v != "" {
				rw.Header().Set(name, v)
			}
		}
		rw.WriteHeader(http.StatusOK)
		return
	}
	rw.WriteHeader(http.StatusBadGateway)
}

func (w *WallMemory) isOffline() bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.offline
}

// lost notes that a check couldn't reach the controller (err), and starts
// asking it in the background until it answers.
func (w *WallMemory) lost(ctx context.Context, err error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.offline {
		return
	}
	w.offline, w.logged = true, nil
	if w.Log != nil {
		msg := "can't reach the sign-in page, so walled services will refuse everyone until it answers again"
		if w.on() {
			msg = "can't reach the sign-in page, so walled services will let in only people it said yes to in the last 24 hours, until it answers again"
		}
		w.Log.Warn(msg, "err", err)
	}
	if w.Probe != nil {
		go w.probe(ctx)
	}
}

// probe asks the controller every few seconds until it answers.
func (w *WallMemory) probe(ctx context.Context) {
	every := cmp.Or(w.every, wallProbeEvery)
	t := time.NewTicker(every)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
		if !w.isOffline() {
			return // a check reached it first
		}
		pctx, cancel := context.WithTimeout(ctx, 2*every)
		err := w.Probe(pctx)
		cancel()
		if err == nil {
			w.reached()
			return
		}
	}
}

// reached notes that the controller answers again.
func (w *WallMemory) reached() {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.reachedLocked()
}

func (w *WallMemory) reachedLocked() {
	if !w.offline {
		return
	}
	w.offline, w.logged = false, nil
	if w.Log != nil {
		w.Log.Info("the sign-in page answers again, so walled services are asking it again")
	}
}

// answered records the controller's answer to a check: its yes, while
// remembering is on, replacing any earlier one; anything else forgets it.
func (w *WallMemory) answered(r *http.Request, resp *http.Response) {
	key := wallKey(r)
	w.mu.Lock()
	defer w.mu.Unlock()
	w.reachedLocked()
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

// recall gives the remembered yes for a check while the controller can't
// be reached, if remembering is on and it's recent enough.
func (w *WallMemory) recall(r *http.Request) (http.Header, bool) {
	key := wallKey(r)
	w.mu.Lock()
	defer w.mu.Unlock()
	if !w.on() {
		w.yes = nil
		return nil, false
	}
	y, ok := w.yes[key]
	if !ok || key == "" || w.clock().Sub(y.at) > WallMemoryFor {
		return nil, false
	}
	if !w.logged[key] {
		if w.logged == nil {
			w.logged = map[string]bool{}
		}
		w.logged[key] = true
		if w.Log != nil {
			w.Log.Info("letting someone in without the sign-in page, which can't be reached",
				"user", y.header.Get(caddy.RemoteUser), "service", r.URL.Query().Get("service"), "address", r.Header.Get("X-Forwarded-Host"),
				"answered", y.at.Format(time.RFC3339))
		}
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
