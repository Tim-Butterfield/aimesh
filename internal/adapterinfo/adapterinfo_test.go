package adapterinfo

import (
	"strings"
	"testing"
)

// TestEveryShippedAdapterIsLabeled holds for any recipe modelcall adds: each gets a readable product
// name that is not its raw key and carries no `cli` suffix.
func TestEveryShippedAdapterIsLabeled(t *testing.T) {
	names := Shipped()
	if len(names) == 0 {
		t.Fatal("modelcall ships no recipes")
	}
	for _, key := range names {
		d := Display(key)
		if d == "" || d == key {
			t.Errorf("Display(%q) = %q, want a product name distinct from the key", key, d)
		}
		if strings.HasSuffix(strings.ToLower(d), " cli") {
			t.Errorf("Display(%q) = %q keeps the internal cli suffix", key, d)
		}
	}
}

func TestDisplay(t *testing.T) {
	for key, want := range map[string]string{
		"claude-code": "Claude Code",
		"codex-cli":   "Codex",
		"agy-cli":     "Antigravity",
		"openrouter":  "OpenRouter",
		"ollama":      "Ollama",
		// Unknown keys fall back deterministically.
		"new-vendor-cli": "New Vendor",
		"under_score":    "Under Score",
		"cli":            "Cli",
		"":               "",
	} {
		if got := Display(key); got != want {
			t.Errorf("Display(%q) = %q, want %q", key, got, want)
		}
	}
}

func TestProvider(t *testing.T) {
	for key, want := range map[string]string{
		"claude-code": "Anthropic",
		"codex-cli":   "OpenAI",
		"agy-cli":     "Google",
		"devin-cli":   "Cognition",
		"openrouter":  "OpenRouter",
		"ollama":      "", // local
		"unknown":     "",
	} {
		if got := Provider(key); got != want {
			t.Errorf("Provider(%q) = %q, want %q", key, got, want)
		}
	}
}
