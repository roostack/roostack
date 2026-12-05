package manager

import (
	"context"

	"roostack.cloud/roostack/internal/replace"
	"roostack.cloud/roostack/internal/usererr"
)

// paused refuses a change to the lab while a replacement holds them
// (replace.Plan.Pausing): installs, removals, moves, restores, updates,
// servers, backups' places, and the network's settings. The replacement's
// own steps carry replace.Within and go through.
func (m *Manager) paused(ctx context.Context) error {
	if m.Settings == nil {
		return nil
	}
	if p, ok := replace.Paused(ctx, m.Settings); ok {
		return usererr.New("%s", p.PausedWhy())
	}
	return nil
}

// Replacing reports whether a replacement holds the lab's changes, for
// jobs that skip their turn rather than fail.
func (m *Manager) Replacing(ctx context.Context) bool { return m.paused(ctx) != nil }
