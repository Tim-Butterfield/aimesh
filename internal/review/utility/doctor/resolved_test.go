package doctor

import (
	"strings"
	"testing"

	"github.com/Tim-Butterfield/aimesh/internal/fake"
	"github.com/Tim-Butterfield/aimesh/internal/review"
	"github.com/Tim-Butterfield/aimesh/internal/review/access/config"
	"github.com/Tim-Butterfield/modelcall"
)

// readinessOf returns the "profile: <name> ready" check, or a failure.
func readinessOf(t *testing.T, in Input, profile string) (ok bool, detail string) {
	t.Helper()
	r := Run(in)
	for _, c := range r.Checks {
		if strings.HasPrefix(c.Name, "profile: "+profile+" ready") {
			return c.OK, c.Detail
		}
	}
	t.Fatalf("no readiness check for profile %q in %+v", profile, r.Checks)
	return false, ""
}

// TestReadiness_JudgesTheCALLERSPlanWhenGivenOne.
//
// The static preflight judges the plan the run resolved, not the profile re-resolved from config, so
// it sees a `--set` role override or a composed `--reviewer` panel. "Is the PROFILE ready" and "is
// what I am about to run ready" diverge the moment an invocation overrides anything, and only the
// second may halt a run.
func TestReadiness_JudgesTheCallersPlanWhenGivenOne(t *testing.T) {
	c := config.Default()
	c.Adapters["fake"] = config.Adapter{ModelIdentity: "self_report"}
	// A profile whose lanes are declared but UNCONFIGURED — the shipped shape, and the one a bare
	// resolve cannot satisfy.
	c.Profiles["p"] = config.Profile{Lanes: map[string]config.Lane{
		"reviewer":          {},
		"author_remediator": {},
	}}
	adapters := map[string]modelcall.Adapter{"fake": fake.New(fake.Valid)}

	// WITHOUT the caller's plan: unchanged behaviour, and it correctly reports the profile as unready.
	ok, _ := readinessOf(t, Input{Config: c, Adapters: adapters, Profile: "p"}, "p")
	if ok {
		t.Error("a bare doctor must still report an unconfigured profile as unready — that IS the question it was asked")
	}

	// WITH it: the lanes the run will actually invoke, which resolved fine.
	resolved := review.RunPlan{Surface: "cli", Lanes: map[review.Role]review.LaneResolution{
		review.RoleReviewer:         {Execution: "adapter", Adapter: "fake", Model: "fake-model"},
		review.RoleAuthorRemediator: {Execution: "adapter", Adapter: "fake", Model: "fake-model"},
	}}
	ok, detail := readinessOf(t, Input{Config: c, Adapters: adapters, Profile: "p", Resolved: &resolved}, "p")
	if !ok {
		t.Fatalf("a resolved plan whose adapters are available must be READY, got: %s", detail)
	}
}

// TestReadiness_AReportPlanSkipsTheWorker: a report run never calls the remediation worker, so an
// unavailable worker adapter neither fails its readiness nor is required. A write plan still needs it.
func TestReadiness_AReportPlanSkipsTheWorker(t *testing.T) {
	c := config.Default()
	c.Adapters["ghost"] = config.Adapter{}
	c.Profiles["p"] = config.Profile{Lanes: map[string]config.Lane{"reviewer": {}}}
	adapters := map[string]modelcall.Adapter{"fake": fake.New(fake.Valid), "ghost": stubAdapter{"ghost", false}}
	plan := func(mode review.Mode) *review.RunPlan {
		return &review.RunPlan{Surface: "cli", Mode: mode, Lanes: map[review.Role]review.LaneResolution{
			review.RoleReviewer:          {Execution: "adapter", Adapter: "fake", Model: "fake-model"},
			review.RoleRemediationWorker: {Execution: "adapter", Adapter: "ghost", Model: "g"},
		}}
	}
	report := plan(review.ModeReport)
	in := Input{Config: c, Adapters: adapters, Profile: "p", Resolved: report}
	if ok, detail := readinessOf(t, in, "p"); !ok {
		t.Errorf("a report plan is unready on its skipped worker: %s", detail)
	}
	if requiredAdapter(t, Run(in), "ghost") {
		t.Error("a report plan requires the worker's adapter")
	}
	if _, ok := report.Lanes[review.RoleRemediationWorker]; !ok {
		t.Error("doctor mutated the caller's plan")
	}
	in.Resolved = plan(review.ModeApply)
	if ok, _ := readinessOf(t, in, "p"); ok {
		t.Error("an apply plan is ready though its worker's adapter is unavailable")
	}
}

// TestProfileAdapters_IncludesReviewerSeats: standalone doctor requires every adapter a profile's
// `reviewers` seats name, not only its lanes.
func TestProfileAdapters_IncludesReviewerSeats(t *testing.T) {
	c := config.Default()
	c.Profiles["p"] = config.Profile{
		Lanes:     map[string]config.Lane{"author_remediator": {Adapter: "fake"}},
		Reviewers: []config.Lane{{Adapter: "fake"}, {Adapter: "ghost"}},
	}
	if got := profileAdapters(c, "p"); !got["ghost"] || !got["fake"] {
		t.Errorf("profileAdapters = %v, want fake and the seat-2 adapter ghost", got)
	}
}

// requiredAdapter reports whether doctor marked adapter name as required.
func requiredAdapter(t *testing.T, r Report, name string) bool {
	t.Helper()
	for _, c := range r.Checks {
		if c.Name == "adapter: "+name {
			return strings.HasPrefix(c.Detail, "required")
		}
	}
	return false
}

// TestRequired_FollowsTheResolvedPlan: with a resolved plan, the adapters doctor requires are the ones
// the run will call. A profile lane an override replaced is not required, so preflight never fails on an
// adapter the run never calls, and every seat's adapter is.
func TestRequired_FollowsTheResolvedPlan(t *testing.T) {
	c := config.Default()
	c.Adapters["ghost"] = config.Adapter{}
	c.Adapters["seat2"] = config.Adapter{}
	c.Profiles["p"] = config.Profile{Lanes: map[string]config.Lane{
		"author_remediator": {Execution: "host", Adapter: "ghost", Model: "m"},
		"reviewer":          {Execution: "adapter", Adapter: "fake", Model: "fake-model"},
	}}
	adapters := map[string]modelcall.Adapter{
		"fake":  fake.New(fake.Valid),
		"ghost": stubAdapter{"ghost", false},
		"seat2": stubAdapter{"seat2", false},
	}
	// The run overrode author_remediator onto fake; seat 2 uses an unavailable adapter.
	resolved := review.RunPlan{Surface: "cli", Lanes: map[review.Role]review.LaneResolution{
		review.RoleAuthorRemediator: {Execution: "host", Adapter: "fake", Model: "fake-model"},
		review.RoleReviewer:         {Execution: "adapter", Adapter: "fake", Model: "fake-model"},
	}}
	seats := []review.LaneResolution{
		{Execution: "adapter", Adapter: "fake", Model: "fake-model"},
		{Execution: "adapter", Adapter: "seat2", Model: "s"},
	}
	in := Input{Config: c, Adapters: adapters, Profile: "p", Resolved: &resolved, ResolvedSeats: seats}
	required := map[string]bool{}
	for a := range resolvedAdapters(*in.Resolved, in.ResolvedSeats) {
		required[a] = true
	}
	if required["ghost"] {
		t.Error("the overridden profile lane's adapter is required, though the run never calls it")
	}
	if !required["seat2"] || !required["fake"] {
		t.Errorf("required = %v, want fake and seat2", required)
	}
	r := Run(in)
	if requiredAdapter(t, r, "ghost") {
		t.Errorf("doctor requires ghost, which the resolved plan never calls: %+v", r.Checks)
	}
	if !requiredAdapter(t, r, "seat2") {
		t.Errorf("doctor does not require seat 2's adapter: %+v", r.Checks)
	}
}

// TestReadiness_ChecksEverySeatOfAComposedPanel. `Lanes[reviewer]` is only seat 1, so a panel whose
// seats sit on different adapters would otherwise have the rest go unchecked — and an unavailable
// adapter would be discovered at dispatch instead of at preflight, which is the whole point of
// having a preflight.
func TestReadiness_ChecksEverySeatOfAComposedPanel(t *testing.T) {
	c := config.Default()
	c.Adapters["fake"] = config.Adapter{ModelIdentity: "self_report"}
	c.Adapters["ghost"] = config.Adapter{ModelIdentity: "self_report"}
	c.Profiles["p"] = config.Profile{Lanes: map[string]config.Lane{"reviewer": {}}}
	// REGISTERED but reporting unavailable — the state this check exists to catch. An adapter that
	// is not registered at all is skipped here by design; resolution refuses it earlier.
	adapters := map[string]modelcall.Adapter{
		"fake":  fake.New(fake.Valid),
		"ghost": stubAdapter{"ghost", false},
	}

	resolved := review.RunPlan{Surface: "cli", Lanes: map[review.Role]review.LaneResolution{
		review.RoleReviewer: {Execution: "adapter", Adapter: "fake", Model: "fake-model"},
	}}
	// Seat 1 is fine; seat 2 names an adapter this process cannot run.
	seats := []review.LaneResolution{
		{Execution: "adapter", Adapter: "fake", Model: "fake-model"},
		{Execution: "adapter", Adapter: "ghost", Model: "ghost-model"},
	}
	ok, detail := readinessOf(t, Input{
		Config: c, Adapters: adapters, Profile: "p",
		Resolved: &resolved, ResolvedSeats: seats,
	}, "p")
	if ok {
		t.Errorf("seat 2's unavailable adapter was not checked — only the reviewer ALIAS was (detail: %s)", detail)
	}
}
