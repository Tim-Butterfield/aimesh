package pipeline

// Tests for how halts, absences and identity evidence after the blind round reach the run record:
// cancellation, non-answers, the same-identity ledger, per-round participation and the ballot round.

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"

	"github.com/Tim-Butterfield/aimesh/internal/calllabel"
	"github.com/Tim-Butterfield/aimesh/internal/fault"
	"github.com/Tim-Butterfield/modelcall"

	"github.com/Tim-Butterfield/aimesh/internal/explore/mode"
	"github.com/Tim-Butterfield/aimesh/internal/explore/model/fake"
	"github.com/Tim-Butterfield/aimesh/internal/explore/roster"
	"github.com/Tim-Butterfield/aimesh/internal/explore/schema"
)

// phaseHook passes every call through, and in one phase replaces the result with hook's.
type phaseHook struct {
	inner modelcall.Adapter
	phase string
	hook  func(ctx context.Context, call modelcall.Call, r modelcall.Result, err error) (modelcall.Result, error)
}

func (p phaseHook) Name() string              { return p.inner.Name() }
func (p phaseHook) Available() (bool, string) { return p.inner.Available() }
func (p phaseHook) Invoke(ctx context.Context, call modelcall.Call) (modelcall.Result, error) {
	r, err := p.inner.Invoke(ctx, call)
	if calllabel.Phase(ctx) != p.phase {
		return r, err
	}
	return p.hook(ctx, call, r, err)
}

// exitNonZero keeps the body but reports a refused call: a non-zero exit with no error.
func exitNonZero(_ context.Context, _ modelcall.Call, r modelcall.Result, err error) (modelcall.Result, error) {
	r.ExitCode = 1
	r.Stderr = []byte("quota exhausted")
	return r, err
}

// failCall fails the call outright.
func failCall(_ context.Context, _ modelcall.Call, r modelcall.Result, _ error) (modelcall.Result, error) {
	return r, errors.New("connection reset")
}

// assertCancelled checks err is the cancellation halt and that no degraded artifact was built.
func assertCancelled(t *testing.T, res Result, err error) {
	t.Helper()
	if !isCancelled(err) {
		t.Fatalf("want the cancellation halt, got %v", err)
	}
	if f, ok := errors.AsType[*fault.Fault](err); !ok || f.Code != fault.Policy {
		t.Errorf("cancellation must be a policy fault, got %#v", err)
	}
	if res.Degraded != nil {
		t.Errorf("a cancelled run builds no degraded artifact: %+v", res.Degraded)
	}
}

// A run cancelled during the confirmation round halts as cancelled: the failed calls are not read as
// unanimous assent, and no confirmed revision is recorded.
func TestRunSpec_CancelledDuringConfirmation_HaltsAsCancelled(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	reg, plan := panelOf(t, []fake.Scenario{fake.Valid, fake.Valid}, fake.Valid)
	for _, name := range []string{"explorer-A", "explorer-B"} {
		reg[name] = phaseHook{inner: reg[name], phase: schema.PhaseConfirm,
			hook: func(context.Context, modelcall.Call, modelcall.Result, error) (modelcall.Result, error) {
				cancel()
				return modelcall.Result{}, context.Canceled
			}}
	}
	res, err := RunSpec(ctx, reg, plan, schema.RawTask{Purpose: "explore X", Criteria: []string{"c1"}},
		governedSpec(false, true, 1, nil), Options{}, nil)
	assertCancelled(t, res, err)
	if res.Confirmation != nil || res.Output != nil {
		t.Errorf("a cancelled confirmation must record no confirmation and no output: %+v / %v", res.Confirmation, res.Output)
	}
}

// A run cancelled during canonicalization halts as cancelled, not as a canonicalizer failure.
func TestRunSpec_CancelledDuringCanonicalization_HaltsAsCancelled(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	reg, plan := panelOf(t, []fake.Scenario{fake.Valid, fake.Valid}, fake.Valid)
	reg["collator"] = phaseHook{inner: reg["collator"], phase: schema.PhaseCanonicalize,
		hook: func(context.Context, modelcall.Call, modelcall.Result, error) (modelcall.Result, error) {
			cancel()
			return modelcall.Result{}, context.Canceled
		}}
	res, err := RunSpec(ctx, reg, plan, schema.RawTask{Purpose: "explore X", Criteria: []string{"c1"}},
		governedSpec(false, false, 1, nil), Options{}, nil)
	assertCancelled(t, res, err)
}

// A run cancelled during the plain collation or the pre-flight halts as cancelled.
func TestRun_CancelledDuringCollationAndPreflight_HaltsAsCancelled(t *testing.T) {
	for _, phase := range []string{schema.PhaseSynthesize, schema.PhasePreflight} {
		t.Run(phase, func(t *testing.T) {
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			reg, plan := env(t, []fake.Scenario{fake.Valid, fake.Valid}, fake.Valid)
			reg["collator"] = phaseHook{inner: reg["collator"], phase: phase,
				hook: func(context.Context, modelcall.Call, modelcall.Result, error) (modelcall.Result, error) {
					cancel()
					return modelcall.Result{}, context.Canceled
				}}
			res, err := Run(ctx, reg, plan, schema.RawTask{Purpose: "explore X", Criteria: []string{"c1"}}, Options{}, nil)
			assertCancelled(t, res, err)
		})
	}
}

// A confirmation seat that gives no usable reply is recorded as absent with its reason, so the record
// tells its silence from assent. A non-zero exit is not a reply.
func TestRunSpec_ConfirmationAbsenceIsRecorded(t *testing.T) {
	reg, plan := panelOf(t, []fake.Scenario{fake.Valid, fake.Valid, fake.Valid}, fake.Valid)
	reg["explorer-B"] = phaseHook{inner: reg["explorer-B"], phase: schema.PhaseConfirm, hook: failCall}
	reg["explorer-C"] = phaseHook{inner: reg["explorer-C"], phase: schema.PhaseConfirm, hook: exitNonZero}
	res, err := runSpec(t, reg, plan, governedSpec(false, true, 1, nil), Options{})
	if err != nil {
		t.Fatalf("a silent confirmation seat does not halt: %v", err)
	}
	reasons := map[string]string{}
	for _, a := range res.Confirmation.Absent {
		reasons[a.Explorer.Model] = a.Reason
	}
	if len(reasons) != 2 || !strings.Contains(reasons["model-B"], "connection reset") || !strings.Contains(reasons["model-C"], "exited non-zero") {
		t.Errorf("absent seats and reasons = %v, want model-B (call failed) and model-C (non-zero exit)", reasons)
	}
}

// An explorer call that exits non-zero is dropped even when its body would validate: it is not an answer.
func TestRun_ExplorerNonZeroExit_IsDropped(t *testing.T) {
	reg, plan := env(t, []fake.Scenario{fake.Valid, fake.Valid, fake.Valid}, fake.Valid)
	reg["explorer-C"] = phaseHook{inner: reg["explorer-C"], phase: schema.PhaseExplore, hook: exitNonZero}
	res, err := run(t, reg, plan)
	if err != nil {
		t.Fatalf("two answering explorers remain: %v", err)
	}
	if len(res.Envelopes) != 2 || len(res.Dropped) != 1 || !strings.Contains(res.Dropped[0].Reason, "exited non-zero") {
		t.Fatalf("the non-zero exit must be dropped: envelopes=%d dropped=%+v", len(res.Envelopes), res.Dropped)
	}
	if res.Dropped[0].ExitCode != 1 {
		t.Errorf("the drop must record the exit code: %+v", res.Dropped[0])
	}
}

// A collator whose later call names a different model only through non-proving evidence is a recorded
// caveat, not a halt: no change of model is proven.
func TestRun_UnprovenIdentityChange_IsACaveat(t *testing.T) {
	reg, plan := env(t, []fake.Scenario{fake.Valid, fake.Valid}, fake.Valid)
	reg["collator"] = phaseHook{inner: reg["collator"], phase: schema.PhaseSynthesize,
		hook: func(_ context.Context, call modelcall.Call, r modelcall.Result, err error) (modelcall.Result, error) {
			if err != nil {
				return r, err
			}
			return modelcall.Finish(call, r, modelcall.Observation{
				Evidence: modelcall.EvidenceSelfReport, Source: "test", Candidates: []modelcall.Candidate{{Model: "some-other-model-9"}},
			})
		}}
	res, err := run(t, reg, plan)
	if err != nil {
		t.Fatalf("an unproven identity change must not halt: %v", err)
	}
	if len(res.IdentityCaveats) != 1 || !strings.Contains(res.IdentityCaveats[0], "some-other-model-9") {
		t.Errorf("the unproven change must be a recorded caveat: %v", res.IdentityCaveats)
	}
}

// A proven change of model across a role's calls halts as a model fault, the class a proven mismatch has.
func TestRun_ProvenIdentityChange_IsAModelFault(t *testing.T) {
	reg, _ := panelOf(t, []fake.Scenario{fake.Valid, fake.Valid}, fake.Valid)
	reg["claude-code"] = &driftingAdapter{inner: fake.New("claude-code", "C", fake.Valid)}
	plan, perr := roster.Roster{
		Explorers: []roster.Explorer{
			{Adapter: "explorer-A", Model: "model-A", Effort: "high"},
			{Adapter: "explorer-B", Model: "model-B", Effort: "high"},
		},
		Collator: roster.Collator{Adapter: "claude-code", Model: "opus"},
	}.Plan()
	if perr != nil {
		t.Fatalf("plan: %v", perr)
	}
	_, err := Run(context.Background(), reg, plan, schema.RawTask{Purpose: "explore X", Criteria: []string{"c1"}}, Options{}, nil)
	f, ok := errors.AsType[*fault.Fault](err)
	if !ok || f.Code != fault.Model || fault.ReasonOf(err) != "model_identity_changed" {
		t.Fatalf("want a model fault with reason model_identity_changed, got %#v", err)
	}
}

// A Ballot contract without a ranking-grade policy is refused before any spend: its tally would reach
// no governance record.
func TestRunSpec_BallotWithoutRankingGradePolicy_Refused(t *testing.T) {
	reg, plan, calls := countedPanel(t, []fake.Scenario{fake.Valid, fake.Valid}, fake.Valid)
	spec, ok := mode.Lookup(mode.Shortlist)
	if !ok {
		t.Fatal("shortlist mode not registered")
	}
	spec.Canonicalization = mode.CanonicalizationPolicy{}
	_, err := runSpec(t, reg, plan, spec, Options{})
	if err == nil || !strings.Contains(err.Error(), "Ballot contract") {
		t.Fatalf("a ballot mode without a ranking-grade policy must be refused, got %v", err)
	}
	if n := calls(); n != 0 {
		t.Errorf("the refusal must precede every model call, on every adapter: %d call(s)", n)
	}
}

// A ballot mode with more than two rounds runs only its final round as the ballot.
func TestRunSpec_OnlyTheFinalRoundIsTheBallot(t *testing.T) {
	reg, plan := panelOf(t, []fake.Scenario{fake.Valid, fake.Valid, fake.Valid}, fake.Valid)
	cA := counted(reg["explorer-A"])
	reg["explorer-A"] = cA
	spec, _ := mode.Lookup(mode.Shortlist)
	spec.Rounds = 3
	// Shortlist's later-round schema is its ballot's; an open schema lets the fake's round-2 depth reply
	// through, so the test sees all three rounds.
	spec.LaterRound = openSchemaLater{spec.LaterRound}
	res, err := runSpec(t, reg, plan, spec, Options{})
	if err != nil {
		t.Fatalf("3-round shortlist: %v", err)
	}
	if got, want := cA.count(schema.PhaseExplore), 2; got != want {
		t.Errorf("explore-phase calls = %d, want %d (round 1 and round 2)", got, want)
	}
	if got := cA.count(schema.PhaseBallot); got != 1 {
		t.Errorf("ballot-phase calls = %d, want 1 (round 3 only)", got)
	}
	if len(res.LaterRoundPrompts) != 2 || strings.Contains(res.LaterRoundPrompts[0], res.Decision.Frozen.InputsHash) ||
		!strings.Contains(res.LaterRoundPrompts[1], res.Decision.Frozen.InputsHash) {
		t.Error("only the final round's prompt carries the frozen decision header")
	}
	// Rounds 2 and 3 are both shown the blind round's confirmed partition, so both name round 1 as producer.
	for _, m := range res.Mediations {
		if m.Artifact.ProducerRoundID != "round-1" || m.Artifact.Discriminant.RoundIndex != 1 {
			t.Errorf("round %d artifact names producer %q (index %d), want round-1", m.RoundIndex, m.Artifact.ProducerRoundID, m.Artifact.Discriminant.RoundIndex)
		}
	}
}

// openSchemaLater is a later-round contract whose explorer schema requires nothing.
type openSchemaLater struct{ mode.LaterRoundContract }

func (openSchemaLater) ExplorerSchema() schema.Schema { return schema.Schema{} }

// Each later round records its participation, and a later round with fewer than two answering explorers
// halts like the blind round does.
func TestRunSpec_LaterRoundParticipation(t *testing.T) {
	reg, plan := panelOf(t, []fake.Scenario{fake.Valid, fake.Valid}, fake.Valid)
	res, err := runSpec(t, reg, plan, governedSpec(false, true, 2, exampleLaterRound{}), Options{})
	if err != nil {
		t.Fatalf("2-round run: %v", err)
	}
	if p := res.Mediations[0].Participation; p == nil || p.Dispatched != 2 || p.Eligible != 2 || p.TechnicalAbsence != 0 {
		t.Errorf("round 2 participation = %+v, want 2 dispatched and 2 eligible", p)
	}

	reg, plan = panelOf(t, []fake.Scenario{fake.Valid, fake.Valid, fake.Valid}, fake.Valid)
	for _, name := range []string{"explorer-B", "explorer-C"} {
		reg[name] = &laterRoundFail{inner: reg[name]}
	}
	res, err = runSpec(t, reg, plan, governedSpec(false, true, 2, exampleLaterRound{}), Options{})
	if err == nil || !strings.Contains(err.Error(), "round 2 requires >=2 responding explorers") {
		t.Fatalf("a later round with one answer must halt, got %v", err)
	}
	if p := res.Mediations[0].Participation; p == nil || p.Eligible != 1 || p.TechnicalAbsence != 2 {
		t.Errorf("round 2 participation = %+v, want 1 eligible and 2 absent", p)
	}
	if res.Degraded == nil {
		t.Error("a later-round halt still builds the degraded artifact from the blind round")
	}
	// The halted round keeps the one reply it collected, outside the counted rounds.
	if len(res.Rounds) != 1 {
		t.Errorf("a halted round must not join the counted rounds: %d round(s)", len(res.Rounds))
	}
	if hr := res.HaltedRound; hr == nil || hr.Index() != 2 || len(hr.Envelopes()) != 1 || hr.Envelopes()[0].Identity.Adapter != "explorer-A" {
		t.Errorf("the halted round must keep its collected reply: %+v", hr)
	}
}

// laterRoundFail answers the blind round and fails every later explore call.
type laterRoundFail struct {
	inner modelcall.Adapter
	mu    sync.Mutex
	calls int
}

func (l *laterRoundFail) Name() string              { return l.inner.Name() }
func (l *laterRoundFail) Available() (bool, string) { return l.inner.Available() }
func (l *laterRoundFail) Invoke(ctx context.Context, call modelcall.Call) (modelcall.Result, error) {
	if calllabel.Phase(ctx) != schema.PhaseExplore {
		return l.inner.Invoke(ctx, call)
	}
	l.mu.Lock()
	l.calls++
	n := l.calls
	l.mu.Unlock()
	if n == 1 {
		return l.inner.Invoke(ctx, call)
	}
	return modelcall.Result{}, errors.New("connection reset")
}

// A mediation lists only the seats its prompt reached: a seat whose executor refused the model before
// the prompt was sent is not recorded as shown.
func TestRunSpec_MediationShownToOnlySeatsReached(t *testing.T) {
	reg, plan := panelOf(t, []fake.Scenario{fake.Valid, fake.Valid}, fake.Valid)
	reg["explorer-B"] = phaseHook{inner: reg["explorer-B"], phase: schema.PhaseExplore,
		hook: func(_ context.Context, c modelcall.Call, r modelcall.Result, err error) (modelcall.Result, error) {
			if strings.Contains(c.Prompt, "BEGIN UNTRUSTED DATA") {
				return modelcall.Result{}, modelcall.ErrModelUnavailable
			}
			return r, err
		}}
	res, err := runSpec(t, reg, plan, governedSpec(false, true, 2, exampleLaterRound{}), Options{})
	if fault.ReasonOf(err) != "model_unavailable" {
		t.Fatalf("want the model_unavailable halt, got %v", err)
	}
	if len(res.Mediations) != 1 {
		t.Fatalf("the halted round's mediation must still be recorded: %d", len(res.Mediations))
	}
	for _, s := range res.Mediations[0].ShownTo {
		if s.Explorer.Model == "model-B" {
			t.Errorf("a seat refused before the prompt must not be recorded as shown: %+v", res.Mediations[0].ShownTo)
		}
	}
	if len(res.Mediations[0].ShownTo) != 1 {
		t.Errorf("the seat the prompt reached must be recorded as shown: %+v", res.Mediations[0].ShownTo)
	}
}

// Every confirmation seat that proves a mismatch keeps its record; the first decides the halt.
func TestRunSpec_EveryConfirmMismatchIsRecorded(t *testing.T) {
	reg, plan := panelOf(t, []fake.Scenario{fake.Valid, fake.Valid}, fake.Valid)
	for _, name := range []string{"explorer-A", "explorer-B"} {
		reg[name] = swapAtPhase{inner: reg[name], phase: schema.PhaseConfirm}
	}
	res, err := runSpec(t, reg, plan, governedSpec(false, true, 1, nil), Options{})
	assertMismatchHalt(t, err)
	n := 0
	for _, d := range res.Dropped {
		if d.IdentityStatus == schema.IdentityMismatch {
			n++
		}
	}
	if n != 2 {
		t.Errorf("both halting seats' mismatch records must be kept, got %d: %+v", n, res.Dropped)
	}
}

// A collator refused the model at synthesis degrades with the model_unavailable reason.
func TestRun_CollatorRefusedAtSynthesis_DegradesAsModelUnavailable(t *testing.T) {
	reg, plan := env(t, []fake.Scenario{fake.Valid, fake.Valid}, fake.Valid)
	reg["collator"] = phaseHook{inner: reg["collator"], phase: schema.PhaseSynthesize,
		hook: func(context.Context, modelcall.Call, modelcall.Result, error) (modelcall.Result, error) {
			return modelcall.Result{}, modelcall.ErrModelUnavailable
		}}
	res, err := run(t, reg, plan)
	if fault.ReasonOf(err) != "model_unavailable" {
		t.Fatalf("want the model_unavailable halt, got %v", err)
	}
	if res.Degraded == nil || res.Degraded.Reason != schema.DegradedModelUnavailable {
		t.Errorf("degraded = %+v, want reason model_unavailable", res.Degraded)
	}
}

// servesModel reports one served model with proving evidence on every call.
type servesModel struct {
	inner modelcall.Adapter
	model string
}

func (s servesModel) Name() string              { return s.inner.Name() }
func (s servesModel) Available() (bool, string) { return s.inner.Available() }
func (s servesModel) Invoke(ctx context.Context, call modelcall.Call) (modelcall.Result, error) {
	r, err := s.inner.Invoke(ctx, call)
	return served(call, r, err, s.model)
}

// Two canonicalizers requested through different selectors that the pre-flight proves resolve to one
// model are recorded as sharing a model, not as distinct models.
func TestRunSpec_DualIndependenceFollowsProvenModels(t *testing.T) {
	reg, plan := panelOf(t, []fake.Scenario{fake.Valid, fake.Valid}, fake.Valid)
	reg["canon-x"] = servesModel{inner: fake.New("canon-x", "X", fake.Valid), model: "claude-opus-4-5"}
	reg["canon-y"] = servesModel{inner: fake.New("canon-y", "Y", fake.Valid), model: "claude-opus-4-5"}
	opts := Options{Canonicalizers: []roster.Explorer{
		{Adapter: "canon-x", Model: "opus"},
		{Adapter: "canon-y", Model: "claude-opus"},
	}}
	res, err := runSpec(t, reg, plan, governedSpec(true, false, 1, nil), opts)
	if err != nil {
		t.Fatalf("dual run: %v", err)
	}
	if res.CanonicalizerIndependence != IndependenceSharedModel {
		t.Errorf("independence = %q, want %q: both selectors were proven to resolve to one model", res.CanonicalizerIndependence, IndependenceSharedModel)
	}
}

// A dry run refuses a canonicalizer whose adapter is not registered, as a live run would.
func TestRunSpec_DryRunRefusesUnregisteredCanonicalizer(t *testing.T) {
	reg, plan := panelOf(t, []fake.Scenario{fake.Valid, fake.Valid}, fake.Valid)
	opts := Options{DryRun: true, Canonicalizers: []roster.Explorer{
		{Adapter: "collator", Model: "collator-model"},
		{Adapter: "nowhere", Model: "nowhere-model"},
	}}
	_, err := runSpec(t, reg, plan, governedSpec(true, false, 1, nil), opts)
	if err == nil || !strings.Contains(err.Error(), `canonicalizer adapter "nowhere" not registered`) {
		t.Fatalf("a dry run must refuse an unregistered canonicalizer adapter, got %v", err)
	}
}

// A live run with readiness checking refuses an underivable dual pair before any paid probe, as its dry
// run does for free.
func TestRunSpec_ReadinessComesAfterTheFreeCanonicalizerChecks(t *testing.T) {
	reg := Registry{"solo": fake.New("solo", "A", fake.Valid)}
	plan, perr := roster.Roster{Explorers: []roster.Explorer{
		{Adapter: "solo", Model: "one-model", Effort: "low"},
		{Adapter: "solo", Model: "one-model", Effort: "high"},
	}, Collator: roster.Collator{Adapter: "solo", Model: "one-model"}}.Plan()
	if perr != nil {
		t.Fatalf("plan: %v", perr)
	}
	var mu sync.Mutex
	var probed []string
	c := counted(probingAdapter{Adapter: reg["solo"], mu: &mu, probed: &probed})
	reg["solo"] = probingCounted{c}
	_, err := runSpec(t, reg, plan, governedSpec(true, false, 1, nil), Options{VerifyReadiness: true})
	if err == nil || !strings.Contains(err.Error(), "SECOND canonicalizer identity") {
		t.Fatalf("an underivable dual pair must be refused, got %v", err)
	}
	if len(probed) != 0 || c.total() != 0 {
		t.Errorf("the refusal must precede every paid call: %d probe(s) %v, %d model call(s)", len(probed), probed, c.total())
	}
}

// probingCounted is a counted probing adapter that still answers deep readiness probes.
type probingCounted struct{ *countingAdapter }

func (p probingCounted) ProbeDeep(ctx context.Context, s modelcall.DeepProbeSpec) modelcall.ProbeResult {
	return p.inner.(modelcall.DeepProber).ProbeDeep(ctx, s)
}

// probingAdapter answers deep readiness probes and records each probed model.
type probingAdapter struct {
	modelcall.Adapter
	mu     *sync.Mutex
	probed *[]string
}

func (p probingAdapter) ProbeDeep(_ context.Context, s modelcall.DeepProbeSpec) modelcall.ProbeResult {
	p.mu.Lock()
	*p.probed = append(*p.probed, p.Name()+"/"+s.Model)
	p.mu.Unlock()
	return modelcall.ProbeResult{OK: true}
}

// Readiness probes a canonicalizer named only in Options, which the pre-flight will call.
func TestRunSpec_ReadinessProbesOptionCanonicalizers(t *testing.T) {
	reg, plan := panelOf(t, []fake.Scenario{fake.Valid, fake.Valid}, fake.Valid)
	reg["merger"] = fake.New("merger", "M", fake.Valid)
	var mu sync.Mutex
	var probed []string
	for name, a := range reg {
		reg[name] = probingAdapter{Adapter: a, mu: &mu, probed: &probed}
	}
	opts := Options{VerifyReadiness: true, Canonicalizers: []roster.Explorer{
		{Adapter: "collator", Model: "collator-model"},
		{Adapter: "merger", Model: "merger-model"},
	}}
	if _, err := runSpec(t, reg, plan, governedSpec(true, false, 1, nil), opts); err != nil {
		t.Fatalf("run: %v", err)
	}
	found := false
	for _, p := range probed {
		if p == "merger/merger-model" {
			found = true
		}
	}
	if !found {
		t.Errorf("the option canonicalizer was not probed: %v", probed)
	}
}
