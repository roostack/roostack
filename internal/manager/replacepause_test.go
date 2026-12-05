package manager

import (
	"context"
	"strings"
	"testing"

	"roostack.cloud/roostack/internal/replace"
	"roostack.cloud/roostack/internal/usererr"
)

// While a replacement runs, or waits after a failure, the lab's changes
// are refused with a sentence saying why, and the replacement's own go
// through; once it's done, they're allowed again.
func TestReplacementPausesChanges(t *testing.T) {
	m, _ := newManager(t)
	m.Settings = &memKV{m: map[string]string{}}
	ctx := context.Background()
	p := replace.Plan{Phase: replace.Moving, Old: "n-1", OldName: "nuc", New: "n-2", NewName: "nuc-2025"}
	replace.Save(ctx, m.Settings, p)

	err := m.Install(ctx, "vaultwarden", InstallRequest{Settings: map[string]string{}})
	if msg, ok := usererr.Message(err); !ok || msg != "Roostack is replacing nuc with nuc-2025, so it won't make changes like this "+
		"until the replacement has finished." {
		t.Fatalf("install while replacing: %v", err)
	}
	if err := m.RemoveServer(ctx, "n-1"); err == nil {
		t.Error("a server was removed while replacing")
	}
	if !m.Replacing(ctx) || m.Replacing(replace.Within(ctx)) {
		t.Error("Replacing doesn't follow the plan and its own steps")
	}

	p.Err = "The replacement stopped while moving Photos: it failed"
	replace.Save(ctx, m.Settings, p)
	if msg, _ := usererr.Message(m.SetWAF(ctx, "vaultwarden", true)); msg == "" || !strings.Contains(msg, "Try again or Stop replacing") {
		t.Errorf("after a failure: %q", msg)
	}

	// The replacement's own steps.
	if err := m.Install(replace.Within(ctx), "vaultwarden", InstallRequest{Settings: map[string]string{}}); err != nil {
		t.Fatalf("the replacement's own install: %v", err)
	}
	m.Wait()

	p.Phase, p.Err = replace.Done, ""
	replace.Save(ctx, m.Settings, p)
	if m.Replacing(ctx) {
		t.Error("still paused once done")
	}
}
