package web

import (
	"context"
	"errors"
	"net/http"

	"roostack.cloud/roostack/internal/manager"
)

// Backups whose dates make no sense (SPEC.md §10.10, "Backups' dates are
// checked"; internal/manager backupdates.go): old backups like them are
// kept until the Owner says here that the dates are fine.

// BackupDates is what the controller found, in internal/manager.
type BackupDates interface {
	WrongDates(ctx context.Context) []manager.WrongDates
	AcceptDates(ctx context.Context, repository string) error
}

func (s *Server) datesPage(w http.ResponseWriter, r *http.Request) {
	s.render(w, "backups-dates", map[string]any{"User": currentUser(r), "Wrong": s.Manager.WrongDates(r.Context())})
}

// datesAcceptSubmit records that the dates in one repository are fine.
func (s *Server) datesAcceptSubmit(w http.ResponseWriter, r *http.Request) {
	repository := r.FormValue("repository")
	var where string
	for _, d := range s.Manager.WrongDates(r.Context()) {
		if d.Repository == repository {
			where = d.Server + "'s backups on " + d.Where
		}
	}
	err := s.Manager.AcceptDates(r.Context(), repository)
	if errors.Is(err, manager.ErrNotFound) {
		http.NotFound(w, r)
		return
	}
	if err != nil {
		s.serverError(w, err)
		return
	}
	s.Store.Audit(r.Context(), currentUser(r), "backups", "Said the dates of "+where+" are fine")
	http.Redirect(w, r, "/backups/dates", http.StatusSeeOther)
}
