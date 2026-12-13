package setup

import (
	"testing"
)

// TestAdapterDisplayName checks the product names review shows for a sample of shipped adapters and
// the fake adapter. Coverage of every shipped recipe is adapterinfo's test, so a recipe added to
// modelcall needs no change here.
func TestAdapterDisplayName(t *testing.T) {
	for key, display := range map[string]string{
		"codex-cli":   "Codex",
		"claude-code": "Claude Code",
		"agy-cli":     "Antigravity",
		"devin-cli":   "Devin",
		"gemini-cli":  "Gemini",
		"grok-cli":    "Grok",
		"ollama":      "Ollama",
		"openrouter":  "OpenRouter",
		"fake":        "Fake",
	} {
		if got := AdapterDisplayName(key); got != display {
			t.Errorf("AdapterDisplayName(%q) = %q, want %q", key, got, display)
		}
	}
}

// TestAdapterDisplayName_Fallback proves an unknown key gets a deterministic Title-Cased fallback
// (never a blind "text before the hyphen" rule, which would drop meaningful words).
func TestAdapterDisplayName_Fallback(t *testing.T) {
	cases := map[string]string{
		// A trailing `-cli` is an INTERNAL disambiguator (terminal binary vs the vendor's desktop app),
		// never part of the product name — it must not reach a user-visible label.
		"new-vendor-cli": "New Vendor",
		"opencode-cli":   "Opencode",
		"single":         "Single",
		"under_score":    "Under Score",
		"":               "",
		// `code` IS a real product word (Claude Code), so only `cli` is dropped.
		"some-code": "Some Code",
		// Never strip the only segment.
		"cli": "Cli",
	}
	for key, display := range cases {
		if got := AdapterDisplayName(key); got != display {
			t.Errorf("AdapterDisplayName(%q) = %q, want %q", key, got, display)
		}
	}
	// The naive "before the hyphen" rule would yield "Claude" for claude-code — the projection
	// must not do that.
	if got := AdapterDisplayName("claude-code"); got == "Claude" {
		t.Errorf("display name must not be a naive prefix split, got %q", got)
	}
}
