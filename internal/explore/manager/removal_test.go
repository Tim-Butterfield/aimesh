package manager

import (
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/Tim-Butterfield/aimesh/internal/explore/roster"
)

// fakeBinary writes an executable stand-in for a CLI and returns its path.
func fakeBinary(t *testing.T, name string) string {
	t.Helper()
	bin := filepath.Join(t.TempDir(), name)
	if err := os.WriteFile(bin, []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatalf("write fake bin: %v", err)
	}
	return bin
}

// An adapter named by a profile other than the default one is still in use, so its removal is blocked.
func TestRemoveAdapter_BlockedWhenAnotherProfileUsesIt(t *testing.T) {
	m := newTestManager(t, fakeRoster())
	if _, err := m.ConfigureAdapterPath("codex-cli", fakeBinary(t, "codexbin")); err != nil {
		t.Fatalf("ConfigureAdapterPath: %v", err)
	}
	other := defaultProfileDraft(m, t)
	other.Explorers[0] = roster.Explorer{Adapter: "codex-cli", Model: "gpt-x", Effort: "high"}
	if _, err := m.SaveProfile("other", other); err != nil {
		t.Fatalf("SaveProfile other: %v", err)
	}
	_, err := m.RemoveAdapter("codex-cli")
	var be *BlockedError
	if !errors.As(err, &be) {
		t.Fatalf("error = %v (%T), want *BlockedError", err, err)
	}
	if len(be.UsedBy) != 1 || be.UsedBy[0].Ref != "profile-other" {
		t.Fatalf("blocked usedBy = %+v, want the profile-other entry", be.UsedBy)
	}
}

// A binary path is recorded only for a shell adapter; a typo or a hosted-API name is refused.
func TestConfigureAdapterPath_RefusesNonShellName(t *testing.T) {
	m := newTestManager(t, fakeRoster())
	if _, err := m.ConfigureAdapterPath("codex-clii", fakeBinary(t, "codexbin")); err == nil {
		t.Fatal("an unknown adapter name must be refused")
	}
}

// A user ACP instance may not take a built-in adapter's name, which it would otherwise replace.
func TestSaveACP_RefusesBuiltInName(t *testing.T) {
	m := newTestManager(t, fakeRoster())
	for _, name := range []string{"claude-code", "fake"} {
		if _, err := m.SaveACP(name, "", fakeBinary(t, "agent"), nil); err == nil {
			t.Errorf("SaveACP(%q) must be refused", name)
		}
	}
}
