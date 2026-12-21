package node

import (
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"sync/atomic"
	"testing"
	"time"

	"roostack.cloud/roostack/internal/caddy"
)

// TestWallMemory: the wall relay remembers the sign-in page's yes and gives
// it again only while the controller can't be reached, for 24 hours, while
// it's on; a refusal or the setting off forgets it.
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
	target, _ := url.Parse(controller.URL)
	p := &httputil.ReverseProxy{Rewrite: func(pr *httputil.ProxyRequest) {
		pr.SetURL(target)
		pr.Out.Header.Set("X-Forwarded-Host", pr.In.Header.Get("X-Forwarded-Host"))
	}}
	var on atomic.Bool
	on.Store(true)
	now := time.Date(2026, 12, 21, 9, 0, 0, 0, time.UTC)
	mem := &WallMemory{On: on.Load, now: func() time.Time { return now }}
	mem.Wrap(p)
	check := func(cookie string) *httptest.ResponseRecorder {
		r := httptest.NewRequest(http.MethodGet, "/check?service=frigate", nil)
		r.Header.Set("X-Forwarded-Host", "cams.smith.family")
		if cookie != "" {
			r.AddCookie(&http.Cookie{Name: caddy.WallCookie, Value: cookie})
		}
		w := httptest.NewRecorder()
		p.ServeHTTP(w, r)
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
	controller.Close()

	now = now.Add(23 * time.Hour)
	if w := check("mum-cookie"); w.Code != http.StatusOK || w.Header().Get(caddy.RemoteUser) != "mum" || w.Header().Get(caddy.RemoteGroups) != "family" {
		t.Errorf("offline, remembered: %d %v", w.Code, w.Header())
	}
	for name, cookie := range map[string]string{"refused before": "someone-else", "never seen": "stranger", "no cookie": ""} {
		if w := check(cookie); w.Code != http.StatusBadGateway {
			t.Errorf("offline, %s: %d", name, w.Code)
		}
	}
	now = now.Add(2 * time.Hour)
	if w := check("mum-cookie"); w.Code != http.StatusBadGateway {
		t.Errorf("offline, after 25 hours: %d", w.Code)
	}
	now = now.Add(-2 * time.Hour)
	on.Store(false)
	if w := check("mum-cookie"); w.Code != http.StatusBadGateway {
		t.Errorf("offline, turned off: %d", w.Code)
	}
	on.Store(true)
	if w := check("mum-cookie"); w.Code != http.StatusBadGateway {
		t.Errorf("turning it off forgot nothing: %d", w.Code)
	}
}
