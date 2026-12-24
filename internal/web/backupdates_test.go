package web

import (
	"context"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"roostack.cloud/roostack/internal/auth"
	"roostack.cloud/roostack/internal/manager"
)

// Backups with dates that make no sense show under Needs attention and on
// their page until the Owner says the dates are fine.
func TestWrongDates(t *testing.T) {
	const repo = "rest:http://100.96.0.1:8000/n-2/lab-1"
	found := []manager.WrongDates{{Server: "pi", Where: "nuc's disk", Repository: repo, Backups: []manager.WrongBackup{
		{ID: strings.Repeat("ab", 32), Service: "immich", Time: time.Date(2031, 5, 4, 2, 0, 0, 0, time.Local)},
		{ID: strings.Repeat("cd", 32), Time: time.Date(2031, 5, 4, 2, 1, 0, 0, time.Local)}}}}
	h, fm := loggedIn(t, auth.RoleOwner)
	fm.wrongDates = found
	if _, body := h.get("/partials/home"); !strings.Contains(body, "2 of pi&#39;s backups on nuc&#39;s disk have dates that don&#39;t make sense") ||
		!strings.Contains(body, `href="/backups/dates"`) {
		t.Error("home page without it")
	}
	code, body := h.get("/backups/dates")
	for _, want := range []string{"4 May 2031 02:00: immich", "4 May 2031 02:01: the server itself", "<code>abababab</code>", "If pi's clock was wrong",
		`name="repository" value="` + repo + `"`} {
		if code != http.StatusOK || !strings.Contains(body, want) {
			t.Errorf("page (%d) without %q", code, want)
		}
	}
	if code, _ := h.post("/backups/dates/accept", url.Values{"repository": {"elsewhere"}}, h.srv.URL); code != http.StatusNotFound {
		t.Errorf("another repository: %d", code)
	}
	h.post("/backups/dates/accept", url.Values{"repository": {repo}}, h.srv.URL)
	if logs, _ := h.store.RecentAudit(context.Background(), 1); len(logs) != 1 || logs[0].Detail != "Said the dates of pi's backups on nuc's disk are fine" {
		t.Errorf("audit = %+v", logs)
	}
	if _, body := h.get("/partials/home"); strings.Contains(body, "/backups/dates") {
		t.Error("still shown once accepted")
	}

	// Only the Owner.
	a, afm := loggedIn(t, auth.RoleAdmin)
	afm.wrongDates = found
	if _, body := a.get("/partials/home"); strings.Contains(body, "/backups/dates") {
		t.Error("an Admin is told")
	}
	if code, _ := a.post("/backups/dates/accept", url.Values{"repository": {repo}}, a.srv.URL); code != http.StatusForbidden {
		t.Errorf("an Admin accepts: %d", code)
	}
}
