package config

import (
	"testing"

	"github.com/Tim-Butterfield/aimesh/internal/fault"
	"github.com/Tim-Butterfield/aimesh/internal/review"
	"github.com/Tim-Butterfield/modelcall/shell"
)

// The devin-cli adapter renders the CLI slug from the display name and effort on every call
// (shell.RenderDevinModel). Resolution keeps the display name as the lane's model argument and only
// validates that it renders, so a bad name still fails at configuration time.

func TestResolve_DevinKeepsDisplayNameAndEffort(t *testing.T) {
	cfg := WithExampleProfiles(Default())
	plan, err := cfg.Resolve(ResolveRequest{Profile: "devin-cli-smoke", Surface: "cli"})
	if err != nil {
		t.Fatalf("resolve devin-cli-smoke: %v", err)
	}
	lane, ok := plan.Lanes[review.Role("reviewer")]
	if !ok {
		t.Fatal("no reviewer lane resolved")
	}
	if string(lane.ModelArg) != "Claude Opus 4.8" || lane.Effort != "medium" {
		t.Errorf("resolved devin lane = %q effort %q, want the display name with a separate effort", lane.ModelArg, lane.Effort)
	}
	// What the adapter will send is still the CLI's slug.
	if slug, err := shell.RenderDevinModel(string(lane.ModelArg), lane.Effort); err != nil || slug != "claude-opus-4-8-medium" {
		t.Errorf("the adapter would render %q, %v; want claude-opus-4-8-medium", slug, err)
	}
}

// A devin-cli slug already encodes its effort, so a separate effort is refused, from the catalog and
// from a CLI-composed seat alike, as MCP and ACP refuse it; a slug alone and a display name with an
// effort resolve.
func TestResolve_DevinSlugWithEffortRefused(t *testing.T) {
	cfg := WithExampleProfiles(Default())
	entry := cfg.ModelCatalog["devin-cli-default"]
	entry.Adapters = map[string]AdapterModel{"devin-cli": {ModelArg: "gpt-5.4-medium", Effort: "high"}}
	cfg.ModelCatalog["devin-cli-default"] = entry
	if _, err := cfg.Resolve(ResolveRequest{Profile: "devin-cli-smoke", Surface: "cli"}); err == nil {
		t.Error("a catalog slug with a separate effort must fail resolution")
	}

	cfg = WithExampleProfiles(Default())
	seat := func(model, effort string) ResolveRequest {
		return ResolveRequest{Profile: "devin-cli-smoke", Surface: "cli",
			ReviewerPanel: []review.SeatSpec{{Adapter: "devin-cli", Model: model, Effort: effort}}}
	}
	if _, err := cfg.Resolve(seat("gpt-5.4-medium", "high")); err == nil {
		t.Error("a composed devin slug with a separate effort must be refused")
	}
	if _, err := cfg.Resolve(seat("gpt-5.4-medium", "")); err != nil {
		t.Errorf("a composed devin slug alone must resolve: %v", err)
	}
	if _, err := cfg.Resolve(seat("Claude Opus 4.8", "medium")); err != nil {
		t.Errorf("a composed devin display name with an effort must resolve: %v", err)
	}
}

func TestResolve_DevinAmbiguousModelErrors(t *testing.T) {
	// The smoke profile is not in the shipped seed, so it is added first; the unmutated profile resolves,
	// so the refusal below can only come from the mutated name.
	cfg := WithExampleProfiles(Default())
	if _, err := cfg.Resolve(ResolveRequest{Profile: "devin-cli-smoke", Surface: "cli"}); err != nil {
		t.Fatalf("precondition: devin-cli-smoke resolves: %v", err)
	}
	entry := cfg.ModelCatalog["devin-cli-default"]
	entry.Adapters = map[string]AdapterModel{"devin-cli": {ModelArg: "Opus 4.8", Effort: "medium"}}
	cfg.ModelCatalog["devin-cli-default"] = entry
	_, err := cfg.Resolve(ResolveRequest{Profile: "devin-cli-smoke", Surface: "cli"})
	if got := fault.ReasonOf(err); got != "lane_effort_not_separable" {
		t.Errorf("an ambiguous Devin display name (\"Opus 4.8\"): reason = %q (err %v), want lane_effort_not_separable", got, err)
	}
}
