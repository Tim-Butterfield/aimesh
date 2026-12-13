package pipeline

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Tim-Butterfield/aimesh/internal/audit"
	"github.com/Tim-Butterfield/aimesh/internal/calllabel"
	"github.com/Tim-Butterfield/aimesh/internal/fault"
	"github.com/Tim-Butterfield/aimesh/internal/identity"
	"github.com/Tim-Butterfield/modelcall"

	"github.com/Tim-Butterfield/aimesh/internal/explore/mode"
	"github.com/Tim-Butterfield/aimesh/internal/explore/model/fake"
	"github.com/Tim-Butterfield/aimesh/internal/explore/roster"
	"github.com/Tim-Butterfield/aimesh/internal/explore/schema"
)

// env builds a registry + roster.Plan from (explorerScenario, collatorScenario) specs. Each explorer
// gets its own uniquely-named fake adapter so the roster's uniqueness rule is satisfied.
func env(t *testing.T, explorers []fake.Scenario, collator fake.Scenario) (Registry, roster.Plan) {
	t.Helper()
	reg := Registry{}
	tags := []string{"A", "B", "C", "D"}
	var exs []roster.Explorer
	for i, sc := range explorers {
		name := "explorer-" + tags[i]
		reg[name] = fake.New(name, tags[i], sc)
		exs = append(exs, roster.Explorer{Adapter: name, Model: "model-" + tags[i], Effort: "high"})
	}
	reg["collator"] = fake.New("collator", "C", collator)
	r := roster.Roster{Explorers: exs, Collator: roster.Collator{Adapter: "collator", Model: "collator-model"}}
	plan, err := r.Plan()
	if err != nil {
		t.Fatalf("plan: %v", err)
	}
	return reg, plan
}

func run(t *testing.T, reg Registry, plan roster.Plan) (Result, error) {
	t.Helper()
	return Run(context.Background(), reg, plan, schema.RawTask{Purpose: "explore X", Criteria: []string{"c1"}}, Options{}, nil)
}

func TestRun_HappyPath_SynthesisAndDisagreement(t *testing.T) {
	reg, plan := env(t, []fake.Scenario{fake.Valid, fake.Valid}, fake.Valid)
	seenA, seenB := &promptLog{Adapter: reg["explorer-A"]}, &promptLog{Adapter: reg["explorer-B"]}
	reg["explorer-A"], reg["explorer-B"] = seenA, seenB
	res, err := run(t, reg, plan)
	if err != nil {
		t.Fatalf("expected success, got halt: %v", err)
	}
	// Map is FORMULATION-FREE: the collator's formulate step is skipped, so the payload is the
	// mode's app-owned prompt + fixed schema and the source records the formulation-free provenance.
	if res.Formulation.Source != schema.FormulationFreeSource {
		t.Errorf("expected formulation-free map source, got %q", res.Formulation.Source)
	}
	if res.Formulation.CollatorAttempted {
		t.Error("formulation-free map must NOT record a collator formulate attempt")
	}
	// The explorers were validated against the fixed app-owned (minimum) schema, and the deterministic
	// app-owned prompt preserves the task purpose verbatim.
	if err := schema.ExpandedSatisfiesMinimum(res.Formulation.Payload.ExpandedSchema); err != nil {
		t.Errorf("formulation-free payload schema is not the fixed app-owned schema: %v", err)
	}
	if !strings.Contains(res.Formulation.Payload.FinalPrompt, "explore X") {
		t.Errorf("app-owned prompt dropped the task purpose:\n%s", res.Formulation.Payload.FinalPrompt)
	}
	out := mapOutput(t, res)
	if out.SynthesisSummary == "" {
		t.Error("empty synthesis summary")
	}
	if len(out.DisagreementRegister) == 0 {
		t.Error("expected a disagreement register")
	}
	if len(res.Envelopes) != 2 {
		t.Errorf("expected 2 envelopes, got %d", len(res.Envelopes))
	}
	// Every explorer received the SAME payload hash (the byte-identity invariant).
	if res.Envelopes[0].PayloadHash == "" || res.Envelopes[0].PayloadHash != res.Envelopes[1].PayloadHash {
		t.Errorf("explorers did not share one payload hash: %q vs %q", res.Envelopes[0].PayloadHash, res.Envelopes[1].PayloadHash)
	}
	// And the bytes each explorer actually received are that payload's prompt.
	pa, pb := seenA.explore(), seenB.explore()
	if pa == "" || pa != pb || pa != res.Formulation.Payload.FinalPrompt {
		t.Errorf("explorers did not receive the byte-identical recorded prompt (%d vs %d bytes, recorded %d)",
			len(pa), len(pb), len(res.Formulation.Payload.FinalPrompt))
	}
}

// promptLog records the prompt of an adapter's explore call.
type promptLog struct {
	modelcall.Adapter
	mu     sync.Mutex
	prompt string
}

func (p *promptLog) Invoke(ctx context.Context, c modelcall.Call) (modelcall.Result, error) {
	if calllabel.Phase(ctx) == schema.PhaseExplore {
		p.mu.Lock()
		p.prompt = c.Prompt
		p.mu.Unlock()
	}
	return p.Adapter.Invoke(ctx, c)
}

func (p *promptLog) explore() string {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.prompt
}

func TestRun_ExplorerDropped_StillTwoVerified(t *testing.T) {
	reg, plan := env(t, []fake.Scenario{fake.Valid, fake.Valid, fake.SchemaInvalid}, fake.Valid)
	res, err := run(t, reg, plan)
	if err != nil {
		t.Fatalf("run should survive one dropped explorer: %v", err)
	}
	if len(res.Dropped) != 1 {
		t.Errorf("expected 1 dropped explorer, got %d", len(res.Dropped))
	}
	if len(res.Envelopes) != 2 {
		t.Errorf("expected 2 surviving envelopes, got %d", len(res.Envelopes))
	}
	if res.Output == nil {
		t.Error("expected synthesis to proceed with 2 verified")
	}
}

// TestRun_FencedExplorer_Recovered pins the extraction rule: an explorer that wraps VALID JSON in a ```json
// fence is recovered via extraction — kept in the panel with the
// applied repair recorded on its envelope — not dropped on "invalid character '`'".
func TestRun_FencedExplorer_Recovered(t *testing.T) {
	reg, plan := env(t, []fake.Scenario{fake.Valid, fake.FencedResponse}, fake.Valid)
	res, err := run(t, reg, plan)
	if err != nil {
		t.Fatalf("a fenced-but-valid explorer must be recovered, not halt: %v", err)
	}
	if len(res.Dropped) != 0 {
		t.Fatalf("fenced explorer was dropped: %+v", res.Dropped)
	}
	if len(res.Envelopes) != 2 {
		t.Fatalf("expected 2 envelopes, got %d", len(res.Envelopes))
	}
	var fenced *schema.Envelope
	for i := range res.Envelopes {
		if len(res.Envelopes[i].Repairs) > 0 {
			fenced = &res.Envelopes[i]
		}
	}
	if fenced == nil {
		t.Fatal("no envelope recorded an extraction repair for the fenced explorer")
	}
	if fenced.Repairs[0] != schema.RepairStrippedCodeFence {
		t.Errorf("expected %q repair, got %v", schema.RepairStrippedCodeFence, fenced.Repairs)
	}
}

func TestRun_BelowTwoVerified_Halts(t *testing.T) {
	reg, plan := env(t, []fake.Scenario{fake.Valid, fake.SchemaInvalid}, fake.Valid)
	res, err := run(t, reg, plan)
	if err == nil {
		t.Fatal("a one-verified panel must halt")
	}
	if res.Output != nil {
		t.Error("no synthesis should be produced on a sub-panel halt")
	}
}

// TestRun_MapMakesNoCollatorFormulateCall proves the formulation-free Map path never asks the collator
// to formulate: a collator whose formulate() output is malformed (fake.BadFormulate) is completely
// irrelevant, because the collator is only ever called to synthesize (there is no formulate leg at
// all). The run succeeds with the formulation-free source recorded.
func TestRun_MapMakesNoCollatorFormulateCall(t *testing.T) {
	reg, plan := env(t, []fake.Scenario{fake.Valid, fake.Valid}, fake.BadFormulate)
	coll := counted(reg["collator"])
	reg["collator"] = coll
	res, err := run(t, reg, plan)
	if err != nil {
		t.Fatalf("there is no formulate call — a bad formulate output must be irrelevant, got halt: %v", err)
	}
	// The collator is called for the pre-flight probe and the synthesis, and for nothing else.
	if pre, syn, total := coll.count(schema.PhasePreflight), coll.count(schema.PhaseSynthesize), coll.total(); pre != 1 || syn != 1 || total != 2 {
		t.Errorf("collator calls: preflight=%d synthesize=%d total=%d, want 1, 1 and 2", pre, syn, total)
	}
	if res.Formulation.Source != schema.FormulationFreeSource {
		t.Errorf("expected formulation-free map source, got %q", res.Formulation.Source)
	}
	if res.Formulation.CollatorAttempted {
		t.Error("no run may record a collator formulate attempt")
	}
	if res.Output == nil {
		t.Error("run should complete on the formulation-free map path")
	}
}

// TestRunSpec_NonFormulationFreeMode_Halts pins the fail-closed guard: there is NO collator-formulated
// round-1 leg, so a spec handed to RunSpec that does not declare FormulationFree is refused
// as a mode-contract config halt rather than silently running a path that does not exist.
func TestRunSpec_NonFormulationFreeMode_Halts(t *testing.T) {
	reg, plan := env(t, []fake.Scenario{fake.Valid, fake.Valid}, fake.Valid)
	spec, _ := mode.Lookup(mode.Map)
	spec.FormulationFree = false
	_, err := RunSpec(context.Background(), reg, plan,
		schema.RawTask{Purpose: "explore X", Criteria: []string{"c1"}},
		spec, Options{}, nil)
	if err == nil {
		t.Fatal("a non-formulation-free mode must halt")
	}
	if !strings.Contains(err.Error(), "formulation-free") {
		t.Errorf("halt message should name the formulation-free contract, got: %v", err)
	}
}

// TestRun_UnknownMode_Halts: an unknown task mode is a config halt whose message lists the known modes
// (defense in depth — the surfaces reject it first, but the pipeline must not run an unknown mode).
func TestRun_UnknownMode_Halts(t *testing.T) {
	reg, plan := env(t, []fake.Scenario{fake.Valid, fake.Valid}, fake.Valid)
	_, err := Run(context.Background(), reg, plan,
		schema.RawTask{Purpose: "explore X", Criteria: []string{"c1"}, Mode: "no-such-mode"},
		Options{}, nil)
	if err == nil {
		t.Fatal("an unknown mode must halt")
	}
	if !strings.Contains(err.Error(), "unknown mode") || !strings.Contains(err.Error(), "map") {
		t.Errorf("halt message should name the unknown mode + list known modes, got: %v", err)
	}
}

// TestRun_ExplicitMapMode_SameAsDefault: naming "map" explicitly is identical to omitting the mode.
func TestRun_ExplicitMapMode_SameAsDefault(t *testing.T) {
	reg, plan := env(t, []fake.Scenario{fake.Valid, fake.Valid}, fake.Valid)
	res, err := Run(context.Background(), reg, plan,
		schema.RawTask{Purpose: "explore X", Criteria: []string{"c1"}, Mode: "map"},
		Options{}, nil)
	if err != nil {
		t.Fatalf("explicit map mode should run: %v", err)
	}
	if res.Formulation.Source != schema.FormulationFreeSource {
		t.Errorf("explicit map must be formulation-free, got %q", res.Formulation.Source)
	}
}

// --- Identity: weak evidence is recorded, a proven mismatch halts (docs/model-identity.md) ---
//
// A weak collator or a weak explorer completes the run with the response used and the identity recorded
// as a caveat: a label about which model produced a finding cannot make a real finding false. Proving
// evidence that a different model served a call is different — it is a model fault, and the run halts.

func TestRun_CollatorSelfReported_ProceedsWithCaveat(t *testing.T) {
	reg, plan := env(t, []fake.Scenario{fake.Valid, fake.Valid}, fake.SelfReported)
	res, err := run(t, reg, plan)
	if err != nil {
		t.Fatalf("a self_reported collator must not stop the run: %v", err)
	}
	if res.Output == nil {
		t.Fatal("expected a synthesis from the self_reported collator")
	}
	if res.CollatorStatus != schema.IdentitySelfReported {
		t.Errorf("collator status = %q, want self_reported RECORDED on the result", res.CollatorStatus)
	}
	if res.CollatorCaveat == "" {
		t.Error("a weak collator identity must be surfaced as a caveat")
	}
}

// A proven mismatch is the one identity outcome that stops a run: proving evidence that a different
// model served the call is a model fault, raised at the call that proved it.
func TestRun_CollatorMismatch_Halts(t *testing.T) {
	reg, plan := env(t, []fake.Scenario{fake.Valid, fake.Valid}, fake.IdentityMismatch)
	res, err := run(t, reg, plan)
	assertMismatchHalt(t, err)
	if res.Output != nil {
		t.Error("a proven collator mismatch must not produce a synthesis")
	}
	if len(res.Preflight) == 0 || res.Preflight[0].Status != schema.IdentityMismatch {
		t.Errorf("the collator's pre-flight must record the mismatch, got %+v", res.Preflight)
	}
	if len(res.Envelopes) != 0 {
		t.Error("the collator is probed before the fan-out, so no explorer may have been paid for")
	}
}

func TestRun_ExplorerMismatch_Halts(t *testing.T) {
	reg, plan := env(t, []fake.Scenario{fake.Valid, fake.IdentityMismatch}, fake.Valid)
	res, err := run(t, reg, plan)
	assertMismatchHalt(t, err)
	// The explorer halts the run (never a silent drop) and its judged identity is recorded.
	if len(res.Dropped) != 1 {
		t.Fatalf("the mismatching explorer's identity must be recorded once, got %+v", res.Dropped)
	}
	d := res.Dropped[0]
	if d.IdentityStatus != schema.IdentityMismatch || d.ServedModel == "" || d.IdentityEvidence != schema.IdentityEvidence(identity.TierEnvelope) {
		t.Errorf("mismatch record = status %q served %q evidence %q", d.IdentityStatus, d.ServedModel, d.IdentityEvidence)
	}
	if res.Output != nil {
		t.Error("a halted run must not produce a synthesis")
	}
}

// unavailableAdapter refuses every call as an executor that does not offer the requested model.
type unavailableAdapter struct{}

func (unavailableAdapter) Name() string              { return "unavailable" }
func (unavailableAdapter) Available() (bool, string) { return true, "" }
func (unavailableAdapter) Invoke(_ context.Context, c modelcall.Call) (modelcall.Result, error) {
	err := fmt.Errorf("model %q is not offered: %w", c.Model, modelcall.ErrModelUnavailable)
	return modelcall.Result{ExitCode: 2, Stderr: []byte(err.Error())}, err
}

// An executor that does not offer the requested model halts the run as a model fault with reason
// model_unavailable, for an explorer and for the collator alike; the panel never shrinks around it.
func TestRun_ModelUnavailable_Halts(t *testing.T) {
	assertUnavailable := func(t *testing.T, err error) {
		t.Helper()
		f, ok := errors.AsType[*fault.Fault](err)
		if !ok || f.Code != fault.Model || fault.ReasonOf(err) != "model_unavailable" || haltClassOf(err) != "model" {
			t.Fatalf("want a model fault with reason model_unavailable, got %#v", err)
		}
	}
	reg, plan := env(t, []fake.Scenario{fake.Valid, fake.Valid}, fake.Valid)
	reg[plan.Explorers[1].Adapter] = unavailableAdapter{}
	res, err := run(t, reg, plan)
	assertUnavailable(t, err)
	if res.Output != nil {
		t.Error("a halted run must not produce a synthesis")
	}
	// The degraded artifact names the refusal, not an identity halt.
	if res.Degraded == nil || res.Degraded.Reason != schema.DegradedModelUnavailable {
		t.Errorf("degraded reason = %+v, want model_unavailable", res.Degraded)
	}
	reg, plan = env(t, []fake.Scenario{fake.Valid, fake.Valid}, fake.Valid)
	reg["collator"] = unavailableAdapter{}
	_, err = run(t, reg, plan)
	assertUnavailable(t, err)
}

// assertMismatchHalt checks err is the model fault a proven mismatch raises.
func assertMismatchHalt(t *testing.T, err error) {
	t.Helper()
	if !errors.Is(err, modelcall.ErrMismatch) {
		t.Fatalf("want a proven-mismatch halt, got %v", err)
	}
	f, ok := errors.AsType[*fault.Fault](err)
	if !ok || f.Code != fault.Model || fault.ReasonOf(err) != "model_identity_mismatch" || haltClassOf(err) != "model" {
		t.Fatalf("a proven mismatch must be a model fault with reason model_identity_mismatch, got %#v", err)
	}
}

func TestRun_WeakExplorer_IsPrimaryLikeAnyOther(t *testing.T) {
	reg, plan := env(t, []fake.Scenario{fake.Valid, fake.Valid, fake.SelfReported}, fake.Valid)
	res, err := run(t, reg, plan)
	if err != nil {
		t.Fatalf("run should proceed with 2 verified + 1 weak: %v", err)
	}
	if len(res.Envelopes) != 3 {
		t.Fatalf("expected 3 envelopes, got %d", len(res.Envelopes))
	}
	if got := res.Panel.Outcome.Eligible; got != 3 {
		t.Errorf("eligible = %d, want 3 — a weak seat is a full member of the primary panel", got)
	}
	// The synthesis prompt is built over the primary panel; the weak seat's alias must be in it.
	if !strings.Contains(res.SynthesizePrompt, "envelope#2") {
		t.Error("the weak-identity seat was withheld from the collator prompt")
	}
}

// TestRun_MaxParallel_BoundsParallelismWithoutDroppingWork exercises the concurrency semaphore. The
// property that matters is that maxParallel is a THROTTLE and not a filter: a panel larger than the
// limit must still come back with every explorer's envelope, because bounding how many CLIs run at
// once must never change who answered.
//
// It runs the same panel twice — throttled and unthrottled — and measures how many explore calls are in
// flight at once: each call holds its slot until the expected number has entered (or a short wait
// passes), so a dispatcher that ignored the limit would show more, and one that serialized the
// unthrottled panel would show fewer.
func TestRun_MaxParallel_BoundsParallelismWithoutDroppingWork(t *testing.T) {
	const n = 12
	build := func(g *inflightGate) (Registry, roster.Plan) {
		reg := Registry{}
		var exs []roster.Explorer
		for i := range n {
			name := fmt.Sprintf("explorer-%d", i)
			reg[name] = gatedAdapter{Adapter: fake.New(name, fmt.Sprintf("t%d", i), fake.Valid), g: g}
			exs = append(exs, roster.Explorer{Adapter: name, Model: fmt.Sprintf("model-%d", i), Effort: "high"})
		}
		reg["collator"] = fake.New("collator", "C", fake.Valid)
		plan, err := roster.Roster{Explorers: exs, Collator: roster.Collator{Adapter: "collator", Model: "collator-model"}}.Plan()
		if err != nil {
			t.Fatalf("plan: %v", err)
		}
		return reg, plan
	}

	for _, tc := range []struct {
		name        string
		maxParallel int
		want        int // the most explore calls that may be, and must be, in flight at once
	}{
		{"throttled to 3 at a time", 3, 3},
		{"unset runs the whole panel at once", 0, n},
	} {
		t.Run(tc.name, func(t *testing.T) {
			g := &inflightGate{want: tc.want}
			reg, plan := build(g)
			ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
			defer cancel()
			res, err := Run(ctx, reg, plan,
				schema.RawTask{Purpose: "explore X", Criteria: []string{"c1"}},
				Options{MaxParallel: tc.maxParallel}, nil)
			if err != nil {
				t.Fatalf("run: %v", err)
			}
			if got := g.peak(); got != tc.want {
				t.Errorf("peak concurrent explore calls = %d, want %d", got, tc.want)
			}
			if len(res.Envelopes) != n {
				t.Errorf("maxParallel dropped work: expected %d envelopes, got %d", n, len(res.Envelopes))
			}
			if res.Output == nil {
				t.Error("expected synthesis over the whole panel")
			}
		})
	}
}

// inflightGate measures concurrent explore calls. Each call waits until want calls have been in flight at
// once, then holds briefly so any call the dispatcher let through beyond the limit is counted.
type inflightGate struct {
	mu             sync.Mutex
	inflight, high int
	want           int
}

func (g *inflightGate) enter() {
	g.mu.Lock()
	g.inflight++
	g.high = max(g.high, g.inflight)
	g.mu.Unlock()
}

func (g *inflightGate) leave() {
	g.mu.Lock()
	g.inflight--
	g.mu.Unlock()
}

func (g *inflightGate) peak() int {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.high
}

// gatedAdapter runs its explore calls through an inflightGate.
type gatedAdapter struct {
	modelcall.Adapter
	g *inflightGate
}

func (a gatedAdapter) Invoke(ctx context.Context, c modelcall.Call) (modelcall.Result, error) {
	if calllabel.Phase(ctx) != schema.PhaseExplore {
		return a.Adapter.Invoke(ctx, c)
	}
	a.g.enter()
	defer a.g.leave()
	// A barrier, not a deadline: no call leaves until want calls have been in flight together, so a slow
	// scheduler cannot lower the peak. A dispatcher that never admits want calls is caught by the run's
	// context timeout instead of hanging the test.
	for a.g.peak() < a.g.want && ctx.Err() == nil {
		time.Sleep(time.Millisecond)
	}
	time.Sleep(20 * time.Millisecond)
	return a.Adapter.Invoke(ctx, c)
}

// A proven mismatch decides a round's halt even when an earlier seat in panel order was refused its model.
func TestStrongestHalt_ProvenMismatchOutranksUnavailability(t *testing.T) {
	unavailable := unavailableFault("explorer a", modelcall.ErrModelUnavailable)
	mismatch := mismatchFault("explorer b", modelcall.ErrMismatch)
	if got := strongestHalt([]error{nil, unavailable, mismatch}); got != mismatch {
		t.Errorf("strongestHalt = %v, want the proven mismatch", got)
	}
	if got := strongestHalt([]error{nil, unavailable}); got != unavailable {
		t.Errorf("strongestHalt = %v, want the only halt", got)
	}
	if got := strongestHalt([]error{nil, nil}); got != nil {
		t.Errorf("strongestHalt = %v, want nil", got)
	}
}

// explorerFanout is the rule itself: never above the panel, never below 1, and the caller's limit
// only when they set one. A ceiling that applied when unset is what this replaced.
func TestExplorerFanout(t *testing.T) {
	for _, tc := range []struct{ n, maxParallel, want int }{
		{n: 5, maxParallel: 0, want: 5},  // unset: the whole panel at once
		{n: 5, maxParallel: 2, want: 2},  // the caller's limit
		{n: 2, maxParallel: 9, want: 2},  // never more than the panel has
		{n: 0, maxParallel: 0, want: 1},  // degenerate
		{n: 5, maxParallel: -1, want: 5}, // a negative is not a throttle
	} {
		if got := explorerFanout(tc.n, tc.maxParallel); got != tc.want {
			t.Errorf("explorerFanout(%d, %d) = %d, want %d", tc.n, tc.maxParallel, got, tc.want)
		}
	}
}

// TestRun_FlatPath_Deterministic pins the current flat (non-graph) synthesis path: given the
// deterministic fakes, the pipeline output must be byte-identical across runs. It is the regression
// sentinel that later capture/envelope surgery (W3) must not silently perturb.
func TestRun_FlatPath_Deterministic(t *testing.T) {
	marshal := func() []byte {
		reg, plan := env(t, []fake.Scenario{fake.Valid, fake.Valid}, fake.Valid)
		r, err := run(t, reg, plan)
		if err != nil {
			t.Fatalf("run: %v", err)
		}
		b, err := json.Marshal(r.Output)
		if err != nil {
			t.Fatalf("marshal output: %v", err)
		}
		return b
	}
	if a, b := marshal(), marshal(); string(a) != string(b) {
		t.Errorf("flat pipeline output is not deterministic across runs:\n%s\nvs\n%s", a, b)
	}
}

func TestEnvelopeID_DeterministicUnique(t *testing.T) {
	id := schema.ExplorerIdentity{Adapter: "a", Model: "m", Effort: "high"}
	base := envelopeID("ph1", id, 0)
	if base != envelopeID("ph1", id, 0) {
		t.Error("same inputs must yield the same ID (determinism)")
	}
	if base == envelopeID("ph1", id, 1) {
		t.Error("different order must yield a different ID")
	}
	if base == envelopeID("ph2", id, 0) {
		t.Error("different payloadHash must yield a different ID")
	}
	if base == envelopeID("ph1", schema.ExplorerIdentity{Adapter: "b", Model: "m", Effort: "high"}, 0) {
		t.Error("different adapter must yield a different ID")
	}
}

// refusingAdapter mimics a real CLI that REFUSES the request: it exits non-zero and writes the decisive
// error to STDERR after a banner, while producing NO stdout — and it returns no Go error (exactly how the
// shell adapter reports a non-zero exit that is not a spawn failure). This is how a real codex CLI refuses
// an unsupported model: `{"status":400,"message":"The 'gpt-5-codex' model is not supported …"}`.
type refusingAdapter struct{}

func (refusingAdapter) Name() string              { return "refuser" }
func (refusingAdapter) Available() (bool, string) { return true, "found" }
func (refusingAdapter) Invoke(context.Context, modelcall.Call) (modelcall.Result, error) {
	return modelcall.Result{
		ExitCode: 1,
		Stderr: []byte("OpenAI Codex v0.145.0\n--------\nmodel: gpt-5-codex\n--------\n" +
			`ERROR: {"status":400,"error":{"message":"The 'gpt-5-codex' model is not supported when using Codex with a ChatGPT account."}}` + "\n"),
	}, nil
}

// TestRun_RefusedExplorer_DropReasonNamesExitCodeAndStderr: when a CLI refuses the request there is no
// stdout, so the PARSE reason alone ("no JSON object found (empty response)") is honest but useless — it
// hides the cause. The drop must therefore carry the process failure signal: the exit code AND a bounded
// stderr excerpt (tail-weighted, since a CLI prints its banner first and its error last). The panel still
// completes on the two healthy explorers, so this is a diagnosability guarantee, not a halt.
func TestRun_RefusedExplorer_DropReasonNamesExitCodeAndStderr(t *testing.T) {
	reg := Registry{
		"explorer-A": fake.New("explorer-A", "A", fake.Valid),
		"explorer-B": fake.New("explorer-B", "B", fake.Valid),
		"refuser":    refusingAdapter{},
		"collator":   fake.New("collator", "C", fake.Valid),
	}
	r := roster.Roster{
		Explorers: []roster.Explorer{
			{Adapter: "explorer-A", Model: "model-A", Effort: "high"},
			{Adapter: "explorer-B", Model: "model-B", Effort: "high"},
			{Adapter: "refuser", Model: "gpt-5-codex", Effort: "high"},
		},
		Collator: roster.Collator{Adapter: "collator", Model: "collator-model"},
	}
	plan, perr := r.Plan()
	if perr != nil {
		t.Fatalf("plan: %v", perr)
	}
	res, err := run(t, reg, plan)
	if err != nil {
		t.Fatalf("a refused explorer must be a DROP, not a halt (2 healthy explorers remain): %v", err)
	}
	if len(res.Dropped) != 1 {
		t.Fatalf("want exactly the refused explorer dropped, got %d", len(res.Dropped))
	}
	d := res.Dropped[0]
	if d.ExitCode != 1 {
		t.Errorf("drop must record the adapter exit code, got %d", d.ExitCode)
	}
	if !strings.Contains(d.StderrExcerpt, "not supported when using Codex") {
		t.Errorf("drop must record the decisive stderr excerpt, got %q", d.StderrExcerpt)
	}
	// The one-line REASON must name the cause on its own (it is what a halt message / manifest shows).
	if !strings.Contains(d.Reason, "exit code 1") || !strings.Contains(d.Reason, "not supported when using Codex") {
		t.Errorf("drop reason must name the exit code + stderr cause, got %q", d.Reason)
	}
}

// TestStderrExcerpt_TailWeightedAndBounded pins the excerpt policy: keep the LAST non-blank lines (the
// failure), drop blanks, collapse to one line, and clip a runaway stream.
func TestStderrExcerpt_TailWeightedAndBounded(t *testing.T) {
	if got := stderrExcerpt(nil); got != "" {
		t.Errorf("no stderr → empty excerpt, got %q", got)
	}
	got := stderrExcerpt([]byte("banner\n\nline1\n\nline2\nline3\nTHE ERROR\n"))
	if strings.Contains(got, "banner") {
		t.Errorf("excerpt must be tail-weighted (banner dropped), got %q", got)
	}
	if !strings.Contains(got, "THE ERROR") {
		t.Errorf("excerpt must keep the final error line, got %q", got)
	}
	if strings.Contains(got, "\n") {
		t.Errorf("excerpt must be a single line, got %q", got)
	}
	const marker = "…(clipped)"
	long := stderrExcerpt([]byte(strings.Repeat("x", maxStderrExcerpt*2)))
	if !strings.HasSuffix(long, marker) {
		t.Errorf("a runaway stream must be marked as clipped, got %q…", long[:min(len(long), 40)])
	}
	if want := maxStderrExcerpt + len(marker); len(long) != want {
		t.Errorf("a runaway stream must be clipped to %d bytes of stderr plus the marker (%d), got %d", maxStderrExcerpt, want, len(long))
	}
}

// TestClassify_ReadsTheJudgedIdentity: the recorded status and tier come from the identity
// modelcall.Finish judged, so a self-report is never recorded as verified however it is labelled.
func TestClassify_ReadsTheJudgedIdentity(t *testing.T) {
	c := identity.Call("", "m-1", "", "", "p")
	judge := func(ev modelcall.Evidence, served string) modelcall.Result {
		r, _ := modelcall.Finish(c, modelcall.Result{}, modelcall.Observation{Evidence: ev, Candidates: []modelcall.Candidate{{Model: served}}})
		return r
	}
	for _, tc := range []struct {
		ev     modelcall.Evidence
		served string
		status schema.IdentityStatus
		tier   identity.Tier
	}{
		{modelcall.EvidenceSelfReport, "m-1", schema.IdentitySelfReported, identity.TierSelfReport},
		{modelcall.EvidenceProving, "m-1", schema.IdentityVerified, identity.TierEnvelope},
		{modelcall.EvidenceAccepted, "", schema.IdentityAccepted, identity.TierInvocationTag},
		{modelcall.EvidenceReported, "x", schema.IdentityReported, identity.TierCLIStatus},
		{modelcall.EvidenceNone, "m-1", schema.IdentityUnknown, identity.TierNone},
	} {
		status, tier := classify(c, judge(tc.ev, tc.served), "cap")
		if status != tc.status || tier != tc.tier {
			t.Errorf("%s/%q: classify = %s/%s, want %s/%s", tc.ev, tc.served, status, tier, tc.status, tc.tier)
		}
	}
}

// TestRun_OnEvent_FiresProgress asserts the optional progress hook fires for the phase bookends and
// per-explorer events on a happy run, and that a nil hook (the CLI default) leaves the run working.
func TestRun_OnEvent_FiresProgress(t *testing.T) {
	reg, plan := env(t, []fake.Scenario{fake.Valid, fake.Valid}, fake.Valid)
	var mu sync.Mutex
	var events []audit.EventLine
	onEvent := func(ev audit.EventLine) {
		mu.Lock()
		defer mu.Unlock()
		events = append(events, ev)
	}
	res, err := Run(context.Background(), reg, plan,
		schema.RawTask{Purpose: "explore X", Criteria: []string{"c1"}}, Options{}, onEvent)
	if err != nil {
		t.Fatalf("run: %v", err)
	}
	if res.Output == nil {
		t.Fatal("no synthesis output")
	}
	seen := map[string]int{}
	for _, ev := range events {
		if ev.Timestamp == "" || ev.EventType == "" {
			t.Errorf("event missing timestamp/type: %+v", ev)
		}
		seen[ev.EventType]++
	}
	for _, want := range []string{"formulate_start", "formulate_done", "explorer_dispatch", "explorer_verify", "synthesize_start", "synthesize_done"} {
		if seen[want] == 0 {
			t.Errorf("expected an OnEvent of type %q, got events %v", want, seen)
		}
	}
	if seen["explorer_dispatch"] != 2 || seen["explorer_verify"] != 2 {
		t.Errorf("expected 2 dispatch + 2 verify events for a 2-explorer panel, got dispatch=%d verify=%d", seen["explorer_dispatch"], seen["explorer_verify"])
	}
}

// TestRun_OnEvent_HaltEmitsEvent asserts a halt (sub-panel) emits a halt event carrying the class.
func TestRun_OnEvent_HaltEmitsEvent(t *testing.T) {
	reg, plan := env(t, []fake.Scenario{fake.Valid, fake.SchemaInvalid}, fake.Valid)
	var halts int
	onEvent := func(ev audit.EventLine) {
		if ev.EventType == "halt" {
			halts++
		}
	}
	if _, err := Run(context.Background(), reg, plan,
		schema.RawTask{Purpose: "explore X", Criteria: []string{"c1"}}, Options{}, onEvent); err == nil {
		t.Fatal("a one-verified panel must halt")
	}
	if halts == 0 {
		t.Error("expected a halt OnEvent")
	}
}

// mapOutput type-asserts a Result's terminal output to the Map mode's CollatorOutput (Result.Output is the
// mode.ModeOutput interface). It fails the test when the output is absent or a different mode's type —
// pinning that a Map run yields a CollatorOutput.
func mapOutput(t *testing.T, res Result) schema.CollatorOutput {
	t.Helper()
	if res.Output == nil {
		t.Fatal("no collator output")
	}
	out, ok := res.Output.(schema.CollatorOutput)
	if !ok {
		t.Fatalf("expected a Map CollatorOutput, got %T", res.Output)
	}
	return out
}

// runMode runs the default fake panel under an explicit mode (the collate step is per-mode).
func runMode(t *testing.T, reg Registry, plan roster.Plan, modeName string) (Result, error) {
	t.Helper()
	return Run(context.Background(), reg, plan,
		schema.RawTask{Purpose: "explore X", Criteria: []string{"c1"}, Mode: modeName},
		Options{}, nil)
}

// TestRun_MapMode_ProducesCollatorOutput is the regression sentinel for Map against the per-mode collate
// contract: a Map run must yield a schema.CollatorOutput — formulation-free source, non-empty summary,
// disagreement register, and the weak-appendix behavior.
func TestRun_MapMode_ProducesCollatorOutput(t *testing.T) {
	reg, plan := env(t, []fake.Scenario{fake.Valid, fake.Valid}, fake.Valid)
	res, err := runMode(t, reg, plan, "map")
	if err != nil {
		t.Fatalf("map run: %v", err)
	}
	if res.Formulation.Source != schema.FormulationFreeSource {
		t.Errorf("map must stay formulation-free, got %q", res.Formulation.Source)
	}
	out := mapOutput(t, res) // must be a CollatorOutput, not any other mode's type
	if out.SynthesisSummary == "" || len(out.DisagreementRegister) == 0 {
		t.Errorf("map CollatorOutput regressed: summary=%q disagreements=%d", out.SynthesisSummary, len(out.DisagreementRegister))
	}
}

// TestRun_SynthesizeMode_ProducesSynthesizeOutput exercises the new Synthesize mode end-to-end on fakes:
// the collate step selects/composes over the panel and yields a valid SynthesizeOutput (non-empty
// artifact; provenance + minority populated by fakes that return distinct answers). It also pins that
// Synthesize is formulation-free (no collator formulate call) — the app owns the round-1 contract.
func TestRun_SynthesizeMode_ProducesSynthesizeOutput(t *testing.T) {
	reg, plan := env(t, []fake.Scenario{fake.Valid, fake.Valid}, fake.Valid)
	res, err := runMode(t, reg, plan, "synthesize")
	if err != nil {
		t.Fatalf("synthesize run: %v", err)
	}
	if res.Formulation.Source != schema.FormulationFreeSource {
		// FormulationFreeSource is the one formulation-free source label; synthesize uses the
		// formulation-free path, so no collator formulate call was made.
		t.Errorf("synthesize must be formulation-free, got %q", res.Formulation.Source)
	}
	if res.Formulation.CollatorAttempted {
		t.Error("synthesize must make NO collator formulate call")
	}
	// The explorers were validated against the app-owned synthesize schema (answer/rationale/…), NOT the
	// Map minimum schema — the payload carries the synthesize explorer schema.
	fields := res.Formulation.Payload.ExpandedSchema.Fields
	if len(fields) == 0 || fields[0].Name != "answer" {
		t.Errorf("synthesize explorer schema is not the app-owned synthesize schema: %+v", fields)
	}
	out, ok := res.Output.(schema.SynthesizeOutput)
	if !ok {
		t.Fatalf("expected a SynthesizeOutput, got %T", res.Output)
	}
	if strings.TrimSpace(out.Artifact) == "" {
		t.Error("synthesize artifact must be non-empty")
	}
	if len(out.ComponentProvenance) == 0 {
		t.Error("expected component provenance populated")
	}
	if len(out.MinorityReport) == 0 {
		t.Error("expected a minority report populated")
	}
	if err := out.Validate(); err != nil {
		t.Errorf("SynthesizeOutput failed its own validation: %v", err)
	}
}

// TestRun_CatalogMode_ProducesCatalogOutput exercises the Catalog mode end-to-end on fakes: the
// formulation-free fan-out enumerates candidates, the DECOUPLED canonicalizer clusters them, the host
// records the append-only ledger + enforces surjectivity, and the collate assembles a CatalogOutput. It
// pins the headline canonicalization behavior: duplicates MERGE (multi-source) and a singleton is CARRIED
// (singleSource:true), surjectivity holds, and a partition revision hash is recorded.
func TestRun_CatalogMode_ProducesCatalogOutput(t *testing.T) {
	// fake explorer A → {Postgres, SQLite}; B → {Postgres, MySQL}. Postgres merges; SQLite/MySQL carry.
	reg, plan := env(t, []fake.Scenario{fake.Valid, fake.Valid}, fake.Valid)
	res, err := runMode(t, reg, plan, "catalog")
	if err != nil {
		t.Fatalf("catalog run: %v", err)
	}
	if res.Formulation.Source != schema.FormulationFreeSource {
		t.Errorf("catalog must be formulation-free, got %q", res.Formulation.Source)
	}
	if res.Formulation.CollatorAttempted {
		t.Error("catalog must make NO collator formulate call")
	}
	// The explorers were validated against the app-owned catalog schema (candidates[]).
	if _, ok := fieldNamed(res.Formulation.Payload.ExpandedSchema, "candidates"); !ok {
		t.Errorf("catalog explorer schema is not the app-owned candidates[] schema: %+v", res.Formulation.Payload.ExpandedSchema.Fields)
	}
	// The canonicalization result + append-only ledger are recorded (surjectivity held → non-nil).
	if res.Canonicalization == nil {
		t.Fatal("a catalog run must record the canonicalization result")
	}
	if res.Canonicalization.PartitionRevisionHash == "" {
		t.Error("a partition revision hash must be recorded")
	}
	// One ledger row per raw nomination: 2 explorers × 2 candidates = 4 nominations.
	if got := res.Canonicalization.Ledger.Len(); got != 4 {
		t.Errorf("expected 4 append-only ledger rows (one per nomination), got %d", got)
	}
	if res.CanonicalizerStatus != schema.IdentityVerified {
		t.Errorf("the fake canonicalizer must verify, got %q", res.CanonicalizerStatus)
	}

	out, ok := res.Output.(schema.CatalogOutput)
	if !ok {
		t.Fatalf("expected a CatalogOutput, got %T", res.Output)
	}
	if err := out.Validate(); err != nil {
		t.Errorf("CatalogOutput failed its own validation: %v", err)
	}
	// Every raw nomination lands in exactly one cluster member (surjectivity, via the output view).
	byName := map[string]schema.CatalogCluster{}
	totalMembers := 0
	for _, c := range out.Clusters {
		byName[c.Name] = c
		totalMembers += len(c.Members)
	}
	if totalMembers != 4 {
		t.Errorf("expected 4 total cluster members (one per nomination), got %d", totalMembers)
	}
	// Postgres merged both explorers → 2 members, NOT single-source.
	pg, ok := byName["Postgres"]
	if !ok {
		t.Fatal("Postgres cluster missing (duplicates did not merge)")
	}
	if len(pg.Members) != 2 {
		t.Errorf("Postgres must merge both nominations: got %d members", len(pg.Members))
	}
	for _, m := range pg.Members {
		if m.SingleSource {
			t.Error("a merged (multi-source) member must not be tagged single-source")
		}
	}
	// A carried singleton exists, tagged single-source (minority carry-through).
	carried := false
	for _, name := range []string{"SQLite", "MySQL"} {
		c, ok := byName[name]
		if !ok {
			t.Errorf("singleton %q was DROPPED (minority carry-through violated)", name)
			continue
		}
		if len(c.Members) == 1 && c.Members[0].SingleSource {
			carried = true
		}
	}
	if !carried {
		t.Error("expected at least one carried singleton tagged single-source")
	}
	if len(out.ProposedDimensions) == 0 {
		t.Error("expected proposed dimensions extracted by the canonicalizer")
	}
}

// TestRun_CatalogMode_SurjectivityGate_Halts pins that a canonicalizer that DROPS a nomination halts the
// run at the surjectivity gate — never a silent partial catalog. It swaps in a dropping fake canonicalizer
// via a custom adapter so the pipeline's canon.Canonicalize sees a partition missing a nomination.
func TestRun_CatalogMode_SurjectivityGate_Halts(t *testing.T) {
	reg := Registry{}
	tags := []string{"A", "B"}
	var exs []roster.Explorer
	for _, tag := range tags {
		name := "explorer-" + tag
		reg[name] = fake.New(name, tag, fake.Valid)
		exs = append(exs, roster.Explorer{Adapter: name, Model: "model-" + tag, Effort: "high"})
	}
	// The collator adapter is a DROPPING canonicalizer: for the canonicalize phase it omits the last
	// nomination from every cluster; for other phases it behaves like a valid fake.
	reg["collator"] = droppingCanonicalizer{fake.New("collator", "C", fake.Valid)}
	plan, err := roster.Roster{Explorers: exs, Collator: roster.Collator{Adapter: "collator", Model: "collator-model"}}.Plan()
	if err != nil {
		t.Fatalf("plan: %v", err)
	}
	_, rerr := runMode(t, reg, plan, "catalog")
	if rerr == nil {
		t.Fatal("a canonicalizer that drops a nomination must halt at the surjectivity gate")
	}
	if !strings.Contains(rerr.Error(), "surjectivity gate") {
		t.Errorf("halt should name the surjectivity gate, got: %v", rerr)
	}
}

// droppingCanonicalizer wraps a fake adapter but, for the canonicalize phase, returns a proposal that
// DROPS the last nomination (removes the highest index from every cluster) — to exercise the pipeline's
// surjectivity-gate halt. All other phases delegate to the wrapped fake.
type droppingCanonicalizer struct{ *fake.Adapter }

func (d droppingCanonicalizer) Invoke(ctx context.Context, c modelcall.Call) (modelcall.Result, error) {
	r, err := d.Adapter.Invoke(ctx, c)
	if err != nil || calllabel.Phase(ctx) != schema.PhaseCanonicalize {
		return r, err
	}
	// Parse the fake's own valid proposal, then drop the highest member index across all clusters.
	var prop struct {
		Clusters []struct {
			CanonicalID   string `json:"canonicalId"`
			Name          string `json:"name"`
			MemberIndices []int  `json:"memberIndices"`
		} `json:"clusters"`
		ProposedDimensions []string `json:"proposedDimensions"`
		CoverageNotes      string   `json:"coverageNotes"`
	}
	// A proposal this wrapper cannot read would drop every nomination and still trip the gate, so the test
	// would pass without exercising a single drop: fail the call instead, which fails the test.
	if uerr := json.Unmarshal(r.Stdout, &prop); uerr != nil {
		return modelcall.Result{}, fmt.Errorf("droppingCanonicalizer: the fake's proposal no longer parses: %w", uerr)
	}
	maxIdx := -1
	for _, cl := range prop.Clusters {
		for _, idx := range cl.MemberIndices {
			if idx > maxIdx {
				maxIdx = idx
			}
		}
	}
	if len(prop.Clusters) == 0 || maxIdx < 0 {
		return modelcall.Result{}, fmt.Errorf("droppingCanonicalizer: the fake's proposal has no member to drop (%d cluster(s))", len(prop.Clusters))
	}
	for i := range prop.Clusters {
		var kept []int
		for _, idx := range prop.Clusters[i].MemberIndices {
			if idx != maxIdx {
				kept = append(kept, idx)
			}
		}
		prop.Clusters[i].MemberIndices = kept
	}
	b, _ := json.Marshal(prop)
	r.Stdout = b
	return r, nil
}

// fieldNamed reports whether schema s has a field named name (a local test helper).
func fieldNamed(s schema.Schema, name string) (schema.Field, bool) {
	for _, f := range s.Fields {
		if f.Name == name {
			return f, true
		}
	}
	return schema.Field{}, false
}

// guard: the fake satisfies the modelcall.Adapter interface.
var _ modelcall.Adapter = (*fake.Adapter)(nil)
