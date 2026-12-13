package run

import (
	"context"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/Tim-Butterfield/aimesh/internal/fault"
	"github.com/Tim-Butterfield/aimesh/internal/review"
	"github.com/Tim-Butterfield/modelcall"
)

// blockedAdapter is installed and Available() — the exact posture that makes this worth doing. It
// fails only when actually invoked, which is where login, folder-trust and model-validity failures
// really live.
type blockedAdapter struct {
	modelcall.Adapter
	name   string
	signal modelcall.Signal
	detail string
	probes *int32
}

func (b blockedAdapter) Name() string              { return b.name }
func (b blockedAdapter) Available() (bool, string) { return true, "installed" }
func (b blockedAdapter) ProbeDeep(context.Context, modelcall.DeepProbeSpec) modelcall.ProbeResult {
	atomic.AddInt32(b.probes, 1)
	return modelcall.ProbeResult{OK: false, Stage: "invoke", Signal: b.signal, Detail: b.detail}
}

// TestVerifyReadiness_RefusesBeforeDispatchingAnySeat checks that when the last seat is not ready, no
// seat runs. Without the probe a concurrent panel would pay for seat 1's full prompt before halting on
// a seat blocked on a folder-trust prompt, which `Available()` cannot detect.
func TestVerifyReadiness_RefusesBeforeDispatchingAnySeat(t *testing.T) {
	m, calls := countingPanel(t)
	ws, _ := makeWorkspace(t)
	var probes int32
	m.Adapters["seat-c"] = blockedAdapter{
		Adapter: m.Adapters["seat-c"], name: "seat-c", probes: &probes,
		signal: modelcall.SignalFolderTrust,
		detail: "deep probe FAILED in a throwaway directory: exited 55 with no output",
	}

	_, err := m.RunContext(context.Background(), Request{
		Workspace: ws, Mode: review.ModeReport, Surface: "cli", Profile: "panel",
		VerifyReadiness: true,
	})
	if err == nil {
		t.Fatal("the run proceeded with an agent that cannot do real work")
	}
	if !strings.Contains(err.Error(), "cannot do real work") {
		t.Errorf("refusal does not say what happened: %v", err)
	}
	if fault.ReasonOf(err) != "adapter_not_ready" || fault.SignalOf(err) != string(modelcall.SignalFolderTrust) {
		t.Errorf("reason/signal = %q/%q, want adapter_not_ready/%s", fault.ReasonOf(err), fault.SignalOf(err), modelcall.SignalFolderTrust)
	}
	// No seat was dispatched, including the ready ones.
	if n := atomic.LoadInt32(calls); n != 0 {
		t.Errorf("%d seat call(s) were paid for before the blocked agent was found, want 0", n)
	}
	if atomic.LoadInt32(&probes) == 0 {
		t.Error("the blocked adapter was never probed")
	}
}

// TestVerifyReadiness_ReportsEveryBlockedAgent: two agents blocked for two different reasons need
// two different fixes, and a report naming one of them sends the user round the loop twice. Same
// argument as the halted-panel seat causes (#50) — probes run concurrently, exactly like seats.
func TestVerifyReadiness_ReportsEveryBlockedAgent(t *testing.T) {
	m, _ := countingPanel(t)
	ws, _ := makeWorkspace(t)
	var probes int32
	m.Adapters["seat-b"] = blockedAdapter{
		Adapter: m.Adapters["seat-b"], name: "seat-b", probes: &probes,
		signal: modelcall.SignalLoginRequired, detail: "not authenticated",
	}
	m.Adapters["seat-c"] = blockedAdapter{
		Adapter: m.Adapters["seat-c"], name: "seat-c", probes: &probes,
		signal: modelcall.SignalModelInvalid, detail: "the CLI rejected the model argument",
	}

	_, err := m.RunContext(context.Background(), Request{
		Workspace: ws, Mode: review.ModeReport, Surface: "cli", Profile: "panel",
		VerifyReadiness: true,
	})
	if err == nil {
		t.Fatal("the run proceeded with two blocked agents")
	}
	for _, want := range []string{"not authenticated", "rejected the model argument"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("the refusal omits a blocked agent's cause %q:\n%v", want, err)
		}
	}
}

// TestVerifyReadiness_IsOptInAndOffByDefault. The probe spends, so a run that did not ask for it
// must not make the call — the same discipline modelcall.DeepProber states for every caller.
func TestVerifyReadiness_IsOptInAndOffByDefault(t *testing.T) {
	m, _ := countingPanel(t)
	ws, _ := makeWorkspace(t)
	var probes int32
	m.Adapters["seat-c"] = blockedAdapter{
		Adapter: m.Adapters["seat-c"], name: "seat-c", probes: &probes,
		signal: modelcall.SignalFolderTrust, detail: "blocked",
	}

	if _, err := m.RunContext(context.Background(), Request{
		Workspace: ws, Mode: review.ModeReport, Surface: "cli", Profile: "panel",
	}); err != nil {
		t.Fatalf("a run without VerifyReadiness should not be gated by it: %v", err)
	}
	if n := atomic.LoadInt32(&probes); n != 0 {
		t.Errorf("%d probe(s) spent on a run that never asked for them", n)
	}
}

// TestVerifyReadiness_DryRunPricesThemAndSpendsNothing: probes are model calls, so a dry run must
// count them — and must not make them. A dry run that spent to prove it would not have to spend has
// answered a different question than the one asked.
func TestVerifyReadiness_DryRunPricesThemAndSpendsNothing(t *testing.T) {
	m, calls := countingPanel(t)
	ws, _ := makeWorkspace(t)
	var probes int32
	m.Adapters["seat-c"] = blockedAdapter{
		Adapter: m.Adapters["seat-c"], name: "seat-c", probes: &probes,
		signal: modelcall.SignalFolderTrust, detail: "blocked",
	}

	out, err := m.RunContext(context.Background(), Request{
		Workspace: ws, Mode: review.ModeReport, Surface: "cli", Profile: "panel",
		DryRun: true, VerifyReadiness: true,
	})
	if err != nil {
		t.Fatalf("dry run: %v", err)
	}
	if out.Shape == nil {
		t.Fatal("no shape")
	}
	if out.Shape.ReadinessProbes == 0 {
		t.Error("the shape prices no readiness probes for a run that would make them")
	}
	if out.Shape.MinModelCalls < out.Shape.ReadinessProbes {
		t.Errorf("minModelCalls=%d does not include the %d unavoidable probes",
			out.Shape.MinModelCalls, out.Shape.ReadinessProbes)
	}
	if n := atomic.LoadInt32(&probes) + atomic.LoadInt32(calls); n != 0 {
		t.Errorf("a dry run spent %d call(s) pricing a probe it was supposed to only price", n)
	}
}

// TestProbeTargets_ModelBackedHostIsProbed: a host lane on a real adapter is called for adjudication,
// so readiness must probe it before the panel is paid for; the fake host calls nothing.
func TestProbeTargets_ModelBackedHostIsProbed(t *testing.T) {
	plan := review.RunPlan{Lanes: map[review.Role]review.LaneResolution{
		review.RoleReviewer:         {Execution: "adapter", Adapter: "ollama", ModelArg: "m"},
		review.RoleAuthorRemediator: {Execution: "host", Adapter: "claude-code", ModelArg: "h"},
	}}
	found := false
	for _, pt := range probeTargets(plan, nil) {
		if pt.Adapter == "claude-code" {
			found = true
		}
	}
	if !found {
		t.Error("the model-backed host lane was not probed")
	}

	plan.Lanes[review.RoleAuthorRemediator] = review.LaneResolution{Execution: "host", Adapter: "fake", ModelArg: "fake-model"}
	for _, pt := range probeTargets(plan, nil) {
		if pt.Adapter == "fake" {
			t.Errorf("the fake host was probed: %v", pt)
		}
	}
}
