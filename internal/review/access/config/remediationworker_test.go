package config

import (
	"slices"
	"testing"

	"github.com/Tim-Butterfield/aimesh/internal/fault"
	"github.com/Tim-Butterfield/aimesh/internal/identity"
	"github.com/Tim-Butterfield/aimesh/internal/review"
)

// workerConfig has two catalog keys on claude-code and one on codex-cli, and a profile with an
// author_remediator and no remediation_worker.
func workerConfig() Config {
	c := passThroughConfig()
	c.ModelCatalog["claude-sonnet-5"] = CatalogEntry{Provider: "anthropic", Adapters: map[string]AdapterModel{"claude-code": {ModelArg: "sonnet"}}}
	c.ModelCatalog["gpt-mini"] = CatalogEntry{Provider: "openai", Adapters: map[string]AdapterModel{"codex-cli": {ModelArg: "gpt-mini", Effort: "low"}}}
	c.Profiles["p"] = Profile{
		Reviewers: []Lane{{Execution: "adapter", Adapter: "claude-code", Model: "claude-opus-5-high"}},
		Lanes: map[string]Lane{
			"author_remediator": {Execution: "host", Adapter: "claude-code", Model: "claude-opus-5-high"},
		},
	}
	return c
}

func cliRequest(adapters, models map[review.Role]string) ResolveRequest {
	return ResolveRequest{Profile: "p", Surface: "cli", Available: available(), AdapterOverride: adapters, ModelOverride: models}
}

// A saved profile names the worker as a lane, held to the catalog like every saved lane.
func TestRemediationWorker_SavedLaneResolves(t *testing.T) {
	c := workerConfig()
	c.Profiles["p"].Lanes["remediation_worker"] = Lane{Execution: "adapter", Adapter: "codex-cli", Model: "gpt-mini"}
	plan, err := c.Resolve(ResolveRequest{Profile: "p", Surface: "cli", Available: available()})
	if err != nil {
		t.Fatal(err)
	}
	w := plan.Lanes[review.RoleRemediationWorker]
	if w.Adapter != "codex-cli" || w.ModelArg != "gpt-mini" || w.Effort != "low" || w.Execution != "adapter" {
		t.Errorf("worker lane = %+v; its effort comes from the catalog, as the author_remediator's does", w)
	}
}

// `--set remediation_worker.adapter=… --set remediation_worker.model=…` names a worker the profile
// does not define; one half alone is refused rather than ignored.
func TestRemediationWorker_CLISetNamesAWorker(t *testing.T) {
	c := workerConfig()
	plan, err := c.Resolve(cliRequest(
		map[review.Role]string{review.RoleRemediationWorker: "codex-cli"},
		map[review.Role]string{review.RoleRemediationWorker: "gpt-mini"}))
	if err != nil {
		t.Fatal(err)
	}
	if w, ok := plan.Lanes[review.RoleRemediationWorker]; !ok || w.Adapter != "codex-cli" || w.ModelArg != "gpt-mini" {
		t.Fatalf("worker lane = %+v (named %v)", w, ok)
	}
	for name, req := range map[string]ResolveRequest{
		"adapter only": cliRequest(map[review.Role]string{review.RoleRemediationWorker: "codex-cli"}, nil),
		"model only":   cliRequest(nil, map[review.Role]string{review.RoleRemediationWorker: "gpt-mini"}),
	} {
		if _, err := c.Resolve(req); fault.ReasonOf(err) != ReasonRemediationWorkerIncomplete {
			t.Errorf("%s: err = %v, want %s", name, err, ReasonRemediationWorkerIncomplete)
		}
	}
	// A --set model is held to the catalog, as for every other role.
	if _, err := c.Resolve(cliRequest(
		map[review.Role]string{review.RoleRemediationWorker: "codex-cli"},
		map[review.Role]string{review.RoleRemediationWorker: "not-a-key"})); fault.ReasonOf(err) != "lane_model_unknown" {
		t.Errorf("err = %v, want lane_model_unknown", err)
	}
	if _, err := c.Resolve(cliRequest(
		map[review.Role]string{review.RoleRemediationWorker: "not-configured"},
		map[review.Role]string{review.RoleRemediationWorker: "gpt-mini"})); fault.ReasonOf(err) != "lane_adapter_unconfigured" {
		t.Errorf("err = %v, want lane_adapter_unconfigured", err)
	}
}

// The worker must differ from its lead in adapter or model, on every path into resolution.
func TestRemediationWorker_IdenticalToLeadRefused(t *testing.T) {
	c := workerConfig()
	_, err := c.Resolve(cliRequest(
		map[review.Role]string{review.RoleRemediationWorker: "claude-code"},
		map[review.Role]string{review.RoleRemediationWorker: "claude-opus-5-high"}))
	if fault.ReasonOf(err) != ReasonRemediationWorkerSameAsLead {
		t.Errorf("CLI: err = %v, want %s", err, ReasonRemediationWorkerSameAsLead)
	}
	// The same adapter with another model is a different worker.
	if _, err := c.Resolve(cliRequest(
		map[review.Role]string{review.RoleRemediationWorker: "claude-code"},
		map[review.Role]string{review.RoleRemediationWorker: "claude-sonnet-5"})); err != nil {
		t.Errorf("same adapter, other model must resolve: %v", err)
	}
	_, err = composedConfig().Resolve(composedRequest(map[review.Role]review.SeatSpec{
		review.RoleAuthorRemediator:  {Adapter: "claude-code", Model: "opus"},
		review.RoleRemediationWorker: {Adapter: "claude-code", Model: "opus"},
	}))
	if fault.ReasonOf(err) != ReasonRemediationWorkerSameAsLead {
		t.Errorf("composed: err = %v, want %s", err, ReasonRemediationWorkerSameAsLead)
	}
	if err := CheckRemediationWorker(review.SeatSpec{Adapter: "a", Model: "m"}, review.SeatSpec{Adapter: " a ", Model: "m "}); fault.ReasonOf(err) != ReasonRemediationWorkerSameAsLead {
		t.Errorf("surrounding whitespace must not make a seat different: %v", err)
	}
}

// devin-cli sends a display name plus effort as the same selector as the equivalent slug, so a
// worker that names the lead's model the other way is the same worker.
func TestCheckRemediationWorker_EquivalentDevinSelectors(t *testing.T) {
	lead := review.SeatSpec{Adapter: "devin-cli", Model: "Claude Opus 4.8", Effort: "medium"}
	sel, ok := identity.DevinSelector(lead.Model, lead.Effort)
	if !ok {
		t.Fatal("the lead's devin selector does not render")
	}
	if err := CheckRemediationWorker(lead, review.SeatSpec{Adapter: "devin-cli", Model: sel}); fault.ReasonOf(err) != ReasonRemediationWorkerSameAsLead {
		t.Errorf("worker %q selects the lead's model: err = %v, want %s", sel, err, ReasonRemediationWorkerSameAsLead)
	}
	if err := CheckRemediationWorker(lead, review.SeatSpec{Adapter: "devin-cli", Model: "Claude Opus 4.8", Effort: "low"}); fault.ReasonOf(err) != ReasonRemediationWorkerSameAsLead {
		t.Errorf("the same model at another effort is still the same model: err = %v", err)
	}
	if err := CheckRemediationWorker(lead, review.SeatSpec{Adapter: "devin-cli", Model: "claude-sonnet-5"}); err != nil {
		t.Errorf("another devin model is a different worker: %v", err)
	}
}

// A call-composed worker passes its model through and is an optional step: skipped on a report run.
func TestRemediationWorker_ComposedAndSkippedOnReport(t *testing.T) {
	plan, err := composedConfig().Resolve(composedRequest(map[review.Role]review.SeatSpec{
		review.RoleAuthorRemediator:  {Adapter: "claude-code", Model: "opus"},
		review.RoleRemediationWorker: {Adapter: "codex-cli", Model: "gpt-mini"},
	}))
	if err != nil {
		t.Fatal(err)
	}
	w := plan.Lanes[review.RoleRemediationWorker]
	if w.Execution != "adapter" || w.ModelArg != "gpt-mini" || !w.ModelPassThrough {
		t.Errorf("worker lane = %+v", w)
	}
	if got := review.SkippedOptionalSteps(plan); !slices.Contains(got, "remediation_worker") {
		t.Errorf("a report run must list the named worker as skipped, got %v", got)
	}
	plan.Mode = review.ModePatch
	if got := review.SkippedOptionalSteps(plan); slices.Contains(got, "remediation_worker") {
		t.Errorf("a patch run takes the worker step, got %v", got)
	}
	// Without a worker there is no worker step to skip.
	bare, _ := composedConfig().Resolve(composedRequest(map[review.Role]review.SeatSpec{
		review.RoleAuthorRemediator: {Adapter: "claude-code", Model: "opus"},
	}))
	if got := review.SkippedOptionalSteps(bare); slices.Contains(got, "remediation_worker") {
		t.Errorf("an unnamed worker is not a step, got %v", got)
	}
	_, err = composedConfig().Resolve(composedRequest(map[review.Role]review.SeatSpec{
		review.RoleAuthorRemediator:  {Adapter: "claude-code", Model: "opus"},
		review.RoleRemediationWorker: {Adapter: "not-configured", Model: "x"},
	}))
	if fault.ReasonOf(err) != "lane_adapter_unconfigured" {
		t.Errorf("err = %v, want lane_adapter_unconfigured", err)
	}
}
