package manager

import (
	"cmp"
	"context"
	"slices"
	"time"

	"roostack.cloud/roostack/internal/backup"
	"roostack.cloud/roostack/internal/store"
)

// Checking that backups' dates make sense (SPEC.md §10.10, "Backups' dates
// are checked"). Which old backups are removed goes by their dates, so
// before removing any, the controller looks for dates in the future, and
// for backups that weren't there the last time it looked but are dated
// before it. Where it finds some, it leaves the old backups of that
// service (or of the server itself) alone until the Owner says the dates
// are fine.

// datesKey is the controller's setting holding what it knows of each
// repository's dates (map of repository to repoDates, as JSON).
const datesKey = "backups.dates"

// dateSlack is how far out a date may be: clocks differ a little.
const dateSlack = 24 * time.Hour

// repoDates is what the controller knows of one repository's dates.
type repoDates struct {
	// Looked is when it last removed old backups there. That needs the
	// repository to itself, so no backup was being made then: a real one
	// that appears later is dated later.
	Looked time.Time `json:"looked,omitzero"`
	// Known are the IDs of the backups there then, and those the Owner
	// accepted.
	Known []string `json:"known,omitempty"`
	// Wrong is what the Owner hasn't looked at yet (nil: nothing).
	Wrong *WrongDates `json:"wrong,omitempty"`
}

// WrongDates are backups in one repository whose dates don't make sense.
type WrongDates struct {
	// Server is whose backups they are and Where names their place.
	Server     string        `json:"server"`
	Where      string        `json:"where"`
	Repository string        `json:"repository"`
	Backups    []WrongBackup `json:"backups"`
}

// WrongBackup is one of them. Service is empty for the server's own.
type WrongBackup struct {
	ID      string    `json:"id"`
	Service string    `json:"service,omitempty"`
	Time    time.Time `json:"time"`
}

// wrongDate returns whether a backup's date makes no sense at now. One
// found wrong before stays so until the Owner accepts it, though a date in
// the future passes.
func (d repoDates) wrongDate(now time.Time) func(backup.Snapshot) bool {
	return func(s backup.Snapshot) bool {
		switch {
		case slices.Contains(d.Known, s.ID):
			return false
		case d.Wrong != nil && slices.ContainsFunc(d.Wrong.Backups, func(w WrongBackup) bool { return w.ID == s.ID }):
			return true
		case s.Time.After(now.Add(dateSlack)):
			return true
		}
		// A last time in the future is from when this clock was wrong.
		return !d.Looked.IsZero() && d.Looked.Before(now) && s.Time.Before(d.Looked.Add(-dateSlack))
	}
}

func (m *Manager) loadDates(ctx context.Context) map[string]repoDates {
	if m.Settings == nil {
		return nil
	}
	all, err := store.GetJSON[map[string]repoDates](ctx, m.Settings, datesKey)
	if err != nil {
		m.Log.Warn("reading what's known of backups' dates", "err", err)
	}
	return all
}

// changeDates changes what's known of one repository.
func (m *Manager) changeDates(ctx context.Context, repository string, f func(d *repoDates)) error {
	if m.Settings == nil {
		return nil
	}
	m.datesMu.Lock()
	defer m.datesMu.Unlock()
	all := m.loadDates(ctx)
	if all == nil {
		all = map[string]repoDates{}
	}
	d := all[repository]
	f(&d)
	all[repository] = d
	return store.PutJSON(ctx, m.Settings, datesKey, all)
}

// forgetOld removes the old backups in a server's repository, except of a
// service (or the server itself) with dates that make no sense, and
// records those for the Owner.
func (m *Manager) forgetOld(ctx context.Context, repo *backup.Repo, t store.BackupTarget) (backup.Forgotten, error) {
	now := time.Now()
	f, err := repo.ForgetChecked(ctx, backup.DefaultRetention, m.loadDates(ctx)[t.Repository].wrongDate(now))
	if err != nil && len(f.Wrong) == 0 {
		return f, err
	}
	var wrong *WrongDates
	if len(f.Wrong) > 0 {
		wrong = &WrongDates{Server: m.nameOf(t.ServerID), Where: m.junkWhere(ctx, t), Repository: t.Repository}
		for _, s := range f.Wrong {
			wrong.Backups = append(wrong.Backups, WrongBackup{ID: s.ID, Service: s.Service(), Time: s.Time})
		}
	}
	if serr := m.changeDates(ctx, t.Repository, func(d *repoDates) {
		d.Wrong = wrong
		if err != nil {
			return // not all of it was looked at
		}
		d.Looked, d.Known = now, nil
		for _, s := range f.Kept {
			d.Known = append(d.Known, s.ID)
		}
	}); serr != nil {
		m.Log.Error("recording backups' dates", "err", serr)
	}
	return f, err
}

// WrongDates are the backups whose dates make no sense, by repository,
// until the Owner accepts them.
func (m *Manager) WrongDates(ctx context.Context) []WrongDates {
	var out []WrongDates
	for _, d := range m.loadDates(ctx) {
		if d.Wrong != nil {
			out = append(out, *d.Wrong)
		}
	}
	slices.SortFunc(out, func(a, b WrongDates) int { return cmp.Compare(a.Repository, b.Repository) })
	return out
}

// AcceptDates records that the Owner says the dates found in a repository
// are fine: old backups there will be removed as usual again.
func (m *Manager) AcceptDates(ctx context.Context, repository string) error {
	if m.loadDates(ctx)[repository].Wrong == nil {
		return ErrNotFound
	}
	return m.changeDates(ctx, repository, func(d *repoDates) {
		if d.Wrong == nil {
			return
		}
		for _, w := range d.Wrong.Backups {
			d.Known = append(d.Known, w.ID)
		}
		d.Wrong = nil
	})
}
