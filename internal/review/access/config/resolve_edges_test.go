package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Tim-Butterfield/aimesh/internal/fault"
	"github.com/Tim-Butterfield/aimesh/internal/review"
)

// A catalog lane whose devin-cli slug takes a second effort carries the same reason code the composed
// paths give that condition, so a client branching on reasonCode sees one code for one failure.
func TestResolve_DevinCatalogRefusalCarriesTheReasonCode(t *testing.T) {
	cfg := WithExampleProfiles(Default())
	entry := cfg.ModelCatalog["devin-cli-default"]
	entry.Adapters = map[string]AdapterModel{"devin-cli": {ModelArg: "gpt-5.4-medium", Effort: "high"}}
	cfg.ModelCatalog["devin-cli-default"] = entry
	_, err := cfg.Resolve(ResolveRequest{Profile: "devin-cli-smoke", Surface: "cli"})
	if got := fault.ReasonOf(err); got != "lane_effort_not_separable" {
		t.Errorf("reason = %q (err %v), want lane_effort_not_separable", got, err)
	}
}

// devin-cli renders a display name plus an effort into the same selector as the equivalent slug, so
// the two spellings are one seat and would double-count as agreement.
func TestResolvePanel_EquivalentDevinSpellingsAreOneSeat(t *testing.T) {
	cfg := WithExampleProfiles(Default())
	_, err := cfg.ResolvePanel(ResolveRequest{Profile: "devin-cli-smoke", Surface: "cli", ReviewerPanel: []review.SeatSpec{
		{Adapter: "devin-cli", Model: "Claude Opus 4.8", Effort: "medium"},
		{Adapter: "devin-cli", Model: "claude-opus-4-8-medium"},
	}})
	if got := fault.ReasonOf(err); got != "panel_duplicate_seat" {
		t.Errorf("reason = %q (err %v), want panel_duplicate_seat", got, err)
	}
	// Different efforts render different selectors and stay distinct.
	if _, err := cfg.ResolvePanel(ResolveRequest{Profile: "devin-cli-smoke", Surface: "cli", ReviewerPanel: []review.SeatSpec{
		{Adapter: "devin-cli", Model: "Claude Opus 4.8", Effort: "medium"},
		{Adapter: "devin-cli", Model: "claude-opus-4-8-high"},
	}}); err != nil {
		t.Errorf("distinct devin selectors were refused: %v", err)
	}
}

// Catalog lookup is exact, so a model differing from a key only in case is not "already a key": the
// hint names the key it meant.
func TestNearestCatalogKey_CaseOnlyMismatchNamesTheKey(t *testing.T) {
	c := Config{ModelCatalog: map[string]CatalogEntry{"claude-opus-5-high": {}}}
	if got := c.nearestCatalogKey("Claude-Opus-5-High"); got != "claude-opus-5-high" {
		t.Errorf("nearest = %q, want the correctly cased key", got)
	}
}

// An explicit empty `reviewers` list is refused rather than read as omitted, which would run the
// lower layer's seats.
func TestParse_EmptyReviewersListIsRefused(t *testing.T) {
	p := filepath.Join(t.TempDir(), "config.yaml")
	body := "schemaVersion: 1\nprofiles:\n  default:\n    reviewers: []\n"
	if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := Load(p); err == nil || !strings.Contains(err.Error(), "empty `reviewers` list") {
		t.Errorf("err = %v, want the empty reviewers list refused", err)
	}
}
