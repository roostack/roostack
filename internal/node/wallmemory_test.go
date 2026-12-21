package node

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"roostack.cloud/roostack/internal/caddy"
)

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

type syncBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (s *syncBuffer) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.Write(p)
}

func (s *syncBuffer) String() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.String()
}

// TestWallMemory: the wall relay remembers the sign-in page's yes and gives
// it again only while the controller can't be reached, for 24 hours, while
// it's on; a refusal or the setting off forgets it. Once the controller
// can't be reached, checks are answered from memory without trying it,
// until the probe reaches it again.
func TestWallMemory(t *testing.T) {
	var refuse atomic.Bool
	controller := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if refuse.Load() {
			http.Redirect(w, r, "https://my.example/start", http.StatusFound)
			return
		}
		w.Header().Set(caddy.RemoteUser, "mum")
		w.Header().Set(caddy.RemoteGroups, "family")
		w.WriteHeader(http.StatusOK)
	}))
	defer controller.Close()
	var down, probeOK atomic.Bool
	var tries atomic.Int32
	target, _ := url.Parse(controller.URL)
	p := &httputil.ReverseProxy{
		Rewrite: func(pr *httputil.ProxyRequest) {
			pr.SetURL(target)
			pr.Out.Header.Set("X-Forwarded-Host", pr.In.Header.Get("X-Forwarded-Host"))
		},
		Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
			tries.Add(1)
			if down.Load() {
				return nil, errors.New("connect: connection timed out")
			}
			return http.DefaultTransport.RoundTrip(r)
		}),
	}
	var on atomic.Bool
	on.Store(true)
	var mu sync.Mutex
	now := time.Date(2026, 12, 21, 9, 0, 0, 0, time.UTC)
	advance := func(d time.Duration) { mu.Lock(); now = now.Add(d); mu.Unlock() }
	var logs syncBuffer
	mem := &WallMemory{
		On:  on.Load,
		Log: slog.New(slog.NewTextHandler(&logs, nil)),
		Probe: func(context.Context) error {
			if probeOK.Load() {
				return nil
			}
			return errors.New("still down")
		},
		every: 5 * time.Millisecond,
		now:   func() time.Time { mu.Lock(); defer mu.Unlock(); return now },
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	h := mem.Wrap(ctx, p)
	check := func(cookie string) *httptest.ResponseRecorder {
		r := httptest.NewRequest(http.MethodGet, "/check?service=frigate", nil)
		r.Header.Set("X-Forwarded-Host", "cams.smith.family")
		if cookie != "" {
			r.AddCookie(&http.Cookie{Name: caddy.WallCookie, Value: cookie})
		}
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		return w
	}
	if w := check("mum-cookie"); w.Code != http.StatusOK || w.Header().Get(caddy.RemoteUser) != "mum" {
		t.Fatalf("online: %d %v", w.Code, w.Header())
	}
	check("someone-else")
	refuse.Store(true)
	if w := check("someone-else"); w.Code != http.StatusFound {
		t.Fatalf("refused online: %d", w.Code)
	}
	refuse.Store(false)
	down.Store(true)

	advance(23 * time.Hour)
	if w := check("mum-cookie"); w.Code != http.StatusOK || w.Header().Get(caddy.RemoteUser) != "mum" || w.Header().Get(caddy.RemoteGroups) != "family" {
		t.Errorf("offline, remembered: %d %v", w.Code, w.Header())
	}
	before := tries.Load()
	if w := check("mum-cookie"); w.Code != http.StatusOK {
		t.Errorf("offline, remembered again: %d", w.Code)
	}
	for name, cookie := range map[string]string{"refused before": "someone-else", "never seen": "stranger", "no cookie": ""} {
		if w := check(cookie); w.Code != http.StatusBadGateway {
			t.Errorf("offline, %s: %d", name, w.Code)
		}
	}
	if n := tries.Load() - before; n != 0 {
		t.Errorf("offline, %d checks tried the controller rather than answering from memory", n)
	}
	if n := strings.Count(logs.String(), "letting someone in"); n != 1 {
		t.Errorf("logged letting mum in %d times, want once:\n%s", n, logs.String())
	}
	advance(2 * time.Hour)
	if w := check("mum-cookie"); w.Code != http.StatusBadGateway {
		t.Errorf("offline, after 25 hours: %d", w.Code)
	}
	advance(-2 * time.Hour)

	// The controller answers again, but checks wait for the probe.
	down.Store(false)
	time.Sleep(20 * time.Millisecond)
	if n := tries.Load() - before; n != 0 {
		t.Errorf("before the probe reached it, %d checks tried the controller", n)
	}
	probeOK.Store(true)
	deadline := time.Now().Add(2 * time.Second)
	for mem.isOffline() && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	if mem.isOffline() {
		t.Fatal("the probe reached the controller, but checks still don't ask it")
	}
	refuse.Store(true)
	if w := check("mum-cookie"); w.Code != http.StatusFound {
		t.Errorf("back online, signed out: %d", w.Code)
	}
	if !strings.Contains(logs.String(), "answers again") {
		t.Errorf("no log of the sign-in page answering again:\n%s", logs.String())
	}

	// Turned off, while the controller can't be reached.
	refuse.Store(false)
	check("mum-cookie")
	down.Store(true)
	probeOK.Store(false)
	on.Store(false)
	if w := check("mum-cookie"); w.Code != http.StatusBadGateway {
		t.Errorf("offline, turned off: %d", w.Code)
	}
	on.Store(true)
	if w := check("mum-cookie"); w.Code != http.StatusBadGateway {
		t.Errorf("turning it off forgot nothing: %d", w.Code)
	}
}
