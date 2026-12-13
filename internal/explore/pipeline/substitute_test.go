package pipeline

// Tests for replacing a host-derived canonicalizer-b whose provider is unavailable.

import (
	"context"
	"errors"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/Tim-Butterfield/aimesh/internal/calllabel"
	"github.com/Tim-Butterfield/aimesh/internal/fault"
	"github.com/Tim-Butterfield/modelcall"

	"github.com/Tim-Butterfield/aimesh/internal/explore/model/fake"
	"github.com/Tim-Butterfield/aimesh/internal/explore/roster"
	"github.com/Tim-Butterfield/aimesh/internal/explore/schema"
)

// quotaExhausted reports a provider refusal classified as an exhausted quota or credit: a non-zero exit
// with modelcall's quota_exhausted signal, as an HTTP 402 or 429 produces.
func quotaExhausted(context.Context, modelcall.Call, modelcall.Result, error) (modelcall.Result, error) {
	return modelcall.Result{ExitCode: 1, Stderr: []byte("HTTP 402: insufficient credits"), Signal: modelcall.SignalQuotaExhausted}, nil
}

// modelUnavailable reports an executor that does not offer the requested model.
func modelUnavailable(context.Context, modelcall.Call, modelcall.Result, error) (modelcall.Result, error) {
	return modelcall.Result{}, modelcall.ErrModelUnavailable
}

// explorerID is panelOf's identity for the explorer tagged tag. With no explicit canonicalizers the host
// derives slot b as explorer-A, the first explorer by preference order.
func explorerID(tag string) schema.ExplorerIdentity {
	return schema.ExplorerIdentity{Adapter: "explorer-" + tag, Model: "model-" + tag, Effort: "high"}
}

// A derived canonicalizer-b whose provider runs out of credit at the proposal is replaced by the next
// explorer in preference order; the run completes, the substitution is recorded with both identities and
// the reason, and the partition's attribution names the substitute.
func TestRunSpec_DerivedSlotBUnavailable_SubstituteCompletesRun(t *testing.T) {
	reg, plan := panelOf(t, []fake.Scenario{fake.Valid, fake.Valid, fake.Valid}, fake.Valid)
	reg["explorer-A"] = phaseHook{inner: reg["explorer-A"], phase: schema.PhaseCanonicalize, hook: quotaExhausted}
	seen := &phaseLog{inner: reg["explorer-B"]}
	reg["explorer-B"] = seen
	res, err := runSpec(t, reg, plan, governedSpec(true, false, 1, nil), Options{})
	if err != nil {
		t.Fatalf("a substitute must complete the run: %v", err)
	}
	if len(res.CanonicalizerSubstitutions) != 1 {
		t.Fatalf("want one substitution, got %+v", res.CanonicalizerSubstitutions)
	}
	s := res.CanonicalizerSubstitutions[0]
	if s.Role != "canonicalizer-b" || s.Phase != schema.PhaseCanonicalize || s.Reason != UnavailableQuota ||
		s.Original != explorerID("A") || s.Substitute != explorerID("B") || !strings.Contains(s.Detail, "insufficient credits") {
		t.Errorf("substitution = %+v, want canonicalizer-b explorer-A -> explorer-B at canonicalize for quota_exhausted", s)
	}
	if res.CanonicalizerProvenance != ProvenanceDerived {
		t.Errorf("provenance = %q, want derived", res.CanonicalizerProvenance)
	}
	// Proposal B is attributed to the identity that produced it.
	if got := res.Canonicalization.Canonicalizers[1].Identity; got != explorerID("B") {
		t.Errorf("proposal b attributed to %+v, want the substitute", got)
	}
	for _, row := range res.Canonicalization.Ledger.Rows() {
		if len(row.AgreedBy) != 2 || row.AgreedBy[1].Identity != explorerID("B") {
			t.Fatalf("agreedBy must name the substitute: %+v", row.AgreedBy)
		}
	}
	// The failed call is recorded and marked replaced; the substitute's call is recorded and verified.
	var replaced, substitute bool
	for _, rec := range res.CanonicalizerCalls {
		if rec.Identity == explorerID("A") && rec.Replaced {
			replaced = true
		}
		if rec.Identity == explorerID("B") && !rec.Replaced && rec.Status == schema.IdentityVerified {
			substitute = true
		}
	}
	if !replaced || !substitute {
		t.Errorf("call records = %+v, want explorer-A replaced and explorer-B verified", res.CanonicalizerCalls)
	}
	// The substitute was pre-flighted, successfully, before it was given the nominations.
	var preflighted bool
	for _, p := range res.Preflight {
		if p.Role == "canonicalizer-b" && p.Requested == explorerID("B") && p.Status == schema.IdentityVerified {
			preflighted = true
		}
	}
	if !preflighted {
		t.Errorf("the substitute must pass a pre-flight: %+v", res.Preflight)
	}
	phases := seen.phases()
	pre, proposal := slices.Index(phases, schema.PhasePreflight), slices.Index(phases, schema.PhaseCanonicalize)
	if pre < 0 || proposal < 0 || pre > proposal {
		t.Errorf("the substitute's pre-flight must finish before its canonicalize call starts; calls in order: %v", phases)
	}
}

// phaseLog records the phase of every call its adapter receives, in the order the calls finish.
type phaseLog struct {
	inner modelcall.Adapter
	mu    sync.Mutex
	log   []string
}

func (p *phaseLog) Name() string              { return p.inner.Name() }
func (p *phaseLog) Available() (bool, string) { return p.inner.Available() }
func (p *phaseLog) Invoke(ctx context.Context, call modelcall.Call) (modelcall.Result, error) {
	r, err := p.inner.Invoke(ctx, call)
	p.mu.Lock()
	p.log = append(p.log, calllabel.Phase(ctx))
	p.mu.Unlock()
	return r, err
}
func (p *phaseLog) phases() []string {
	p.mu.Lock()
	defer p.mu.Unlock()
	return append([]string(nil), p.log...)
}

// The dry run of a host-derived dual pair states how many calls a slot-b substitution could add, and a run
// that substitutes stays within it.
func TestDryRun_PricesTheSubstitutionBound(t *testing.T) {
	spec := governedSpec(true, false, 1, nil)
	reg, plan := panelOf(t, []fake.Scenario{fake.Valid, fake.Valid, fake.Valid}, fake.Valid)
	dry, err := runSpec(t, reg, plan, spec, Options{DryRun: true})
	if err != nil {
		t.Fatalf("dry run: %v", err)
	}
	// Slot b is explorer-A; explorer-B and explorer-C are its fallbacks, each a pre-flight and a proposal.
	if dry.Shape.MaxSubstitutionCalls != 4 {
		t.Errorf("maxSubstitutionCalls = %d, want 4", dry.Shape.MaxSubstitutionCalls)
	}

	reg, plan, calls := countedPanel(t, []fake.Scenario{fake.Valid, fake.Valid, fake.Valid}, fake.Valid)
	reg["explorer-A"] = phaseHook{inner: reg["explorer-A"], phase: schema.PhaseCanonicalize, hook: quotaExhausted}
	if _, rerr := runSpec(t, reg, plan, spec, Options{}); rerr != nil {
		t.Fatalf("real run: %v", rerr)
	}
	if spent, most := calls(), dry.Shape.ModelCalls+dry.Shape.MaxSubstitutionCalls; spent <= dry.Shape.ModelCalls || spent > most {
		t.Errorf("a substituting run made %d call(s); want more than modelCalls %d and at most %d", spent, dry.Shape.ModelCalls, most)
	}

	// An explicit pair is never replaced, so nothing is added.
	reg, plan = panelOf(t, []fake.Scenario{fake.Valid, fake.Valid, fake.Valid}, fake.Valid)
	explicit, eerr := runSpec(t, reg, plan, spec, Options{DryRun: true, Canonicalizers: []roster.Explorer{
		{Adapter: "collator", Model: "collator-model"},
		{Adapter: "explorer-A", Model: "model-A", Effort: "high"},
	}})
	if eerr != nil {
		t.Fatalf("explicit dry run: %v", eerr)
	}
	if explicit.Shape.MaxSubstitutionCalls != 0 {
		t.Errorf("an explicit pair has no substitution bound, got %d", explicit.Shape.MaxSubstitutionCalls)
	}
}

// A derived canonicalizer-b unavailable at its pre-flight is replaced there, and a candidate that is also
// unavailable is passed over and recorded.
func TestRunSpec_DerivedSlotBUnavailableAtPreflight_PassesOverUnavailableCandidates(t *testing.T) {
	reg, plan := panelOf(t, []fake.Scenario{fake.Valid, fake.Valid, fake.Valid}, fake.Valid)
	reg["explorer-A"] = phaseHook{inner: reg["explorer-A"], phase: schema.PhasePreflight, hook: modelUnavailable}
	reg["explorer-B"] = phaseHook{inner: reg["explorer-B"], phase: schema.PhasePreflight, hook: quotaExhausted}
	res, err := runSpec(t, reg, plan, governedSpec(true, false, 1, nil), Options{})
	if err != nil {
		t.Fatalf("a substitute must complete the run: %v", err)
	}
	if len(res.CanonicalizerSubstitutions) != 1 {
		t.Fatalf("want one substitution, got %+v", res.CanonicalizerSubstitutions)
	}
	s := res.CanonicalizerSubstitutions[0]
	if s.Phase != schema.PhasePreflight || s.Reason != UnavailableModel || s.Original != explorerID("A") || s.Substitute != explorerID("C") {
		t.Errorf("substitution = %+v, want explorer-A -> explorer-C at preflight for model_unavailable", s)
	}
	if len(s.PassedOver) != 1 || s.PassedOver[0].Identity != explorerID("B") || s.PassedOver[0].Reason != UnavailableQuota {
		t.Errorf("passedOver = %+v, want explorer-B for quota_exhausted", s.PassedOver)
	}
	if got := res.Canonicalization.Canonicalizers[1].Identity; got != explorerID("C") {
		t.Errorf("proposal b attributed to %+v, want explorer-C", got)
	}
}

// An explicit canonicalizer pair is never replaced: the same unavailability halts.
func TestRunSpec_ExplicitSlotBUnavailable_Halts(t *testing.T) {
	reg, plan := panelOf(t, []fake.Scenario{fake.Valid, fake.Valid, fake.Valid}, fake.Valid)
	reg["explorer-A"] = phaseHook{inner: reg["explorer-A"], phase: schema.PhaseCanonicalize, hook: quotaExhausted}
	opts := Options{Canonicalizers: []roster.Explorer{
		{Adapter: "collator", Model: "collator-model"},
		{Adapter: "explorer-A", Model: "model-A", Effort: "high"},
	}}
	res, err := runSpec(t, reg, plan, governedSpec(true, false, 1, nil), opts)
	if fault.ReasonOf(err) != "adapter_exited_nonzero" || fault.SignalOf(err) != UnavailableQuota {
		t.Fatalf("an explicit pair must halt on the unavailable slot b, got %v", err)
	}
	if strings.Contains(err.Error(), "fallback") || len(res.CanonicalizerSubstitutions) != 0 {
		t.Errorf("an explicit pair is never substituted: %v / %+v", err, res.CanonicalizerSubstitutions)
	}
}

// A proven mismatch on a derived slot b halts; it is never substituted past, at the proposal or at a
// candidate's pre-flight.
func TestRunSpec_DerivedSlotBMismatch_HaltsWithoutSubstitution(t *testing.T) {
	reg, plan := panelOf(t, []fake.Scenario{fake.Valid, fake.Valid, fake.Valid}, fake.Valid)
	reg["explorer-A"] = swapAtPhase{inner: reg["explorer-A"], phase: schema.PhaseCanonicalize}
	res, err := runSpec(t, reg, plan, governedSpec(true, false, 1, nil), Options{})
	assertMismatchHalt(t, err)
	if len(res.CanonicalizerSubstitutions) != 0 {
		t.Errorf("a mismatch must not be substituted past: %+v", res.CanonicalizerSubstitutions)
	}

	reg, plan = panelOf(t, []fake.Scenario{fake.Valid, fake.Valid, fake.Valid}, fake.Valid)
	reg["explorer-A"] = phaseHook{inner: reg["explorer-A"], phase: schema.PhaseCanonicalize, hook: quotaExhausted}
	reg["explorer-B"] = swapAtPhase{inner: reg["explorer-B"], phase: schema.PhasePreflight}
	res, err = runSpec(t, reg, plan, governedSpec(true, false, 1, nil), Options{})
	assertMismatchHalt(t, err)
	if len(res.CanonicalizerSubstitutions) != 0 {
		t.Errorf("a candidate proven mismatched at its pre-flight must halt, not be passed over: %+v", res.CanonicalizerSubstitutions)
	}
}

// With no independent candidate left, the run halts with the unavailability's class and a message that
// says so and lists every identity tried.
func TestRunSpec_DerivedSlotBNoFallback_HaltsNamingTried(t *testing.T) {
	t.Run("every other explorer is the collator's identity", func(t *testing.T) {
		reg, _ := panelOf(t, []fake.Scenario{fake.Valid, fake.Valid}, fake.Valid)
		plan, perr := roster.Roster{
			Explorers: []roster.Explorer{
				{Adapter: "explorer-A", Model: "model-A", Effort: "high"},
				{Adapter: "collator", Model: "collator-model", Effort: "high"},
			},
			Collator: roster.Collator{Adapter: "collator", Model: "collator-model"},
		}.Plan()
		if perr != nil {
			t.Fatalf("plan: %v", perr)
		}
		reg["explorer-A"] = phaseHook{inner: reg["explorer-A"], phase: schema.PhaseCanonicalize, hook: quotaExhausted}
		res, err := runSpec(t, reg, plan, governedSpec(true, false, 1, nil), Options{})
		assertNoFallback(t, err, "model-A")
		if fault.ReasonOf(err) != "adapter_exited_nonzero" || res.Degraded == nil {
			t.Errorf("the halt keeps the unavailability's class and degrades: reason=%q degraded=%v", fault.ReasonOf(err), res.Degraded)
		}
	})
	t.Run("every candidate is unavailable", func(t *testing.T) {
		reg, plan := panelOf(t, []fake.Scenario{fake.Valid, fake.Valid, fake.Valid}, fake.Valid)
		reg["explorer-A"] = phaseHook{inner: reg["explorer-A"], phase: schema.PhaseCanonicalize, hook: quotaExhausted}
		reg["explorer-B"] = phaseHook{inner: reg["explorer-B"], phase: schema.PhasePreflight, hook: quotaExhausted}
		reg["explorer-C"] = phaseHook{inner: reg["explorer-C"], phase: schema.PhasePreflight, hook: modelUnavailable}
		res, err := runSpec(t, reg, plan, governedSpec(true, false, 1, nil), Options{})
		assertNoFallback(t, err, "model-A", "model-B", "model-C")
		if fault.ReasonOf(err) != "model_unavailable" || fault.CodeOf(err) != fault.Model {
			t.Errorf("the halt keeps the last unavailability's class: %#v", err)
		}
		if len(res.CanonicalizerSubstitutions) != 0 {
			t.Errorf("no candidate took the seat, so nothing was substituted: %+v", res.CanonicalizerSubstitutions)
		}
	})
}

func assertNoFallback(t *testing.T, err error, tried ...string) {
	t.Helper()
	if err == nil || !strings.Contains(err.Error(), "no independent fallback was available") {
		t.Fatalf("want the no-fallback halt, got %v", err)
	}
	for _, m := range tried {
		if !strings.Contains(err.Error(), m) {
			t.Errorf("the halt must list %s as tried: %v", m, err)
		}
	}
}

// Cancellation stops the fallback loop: no further candidate is called and the run halts as cancelled.
func TestRunSpec_DerivedSlotBFallback_StopsOnCancellation(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	reg, plan := panelOf(t, []fake.Scenario{fake.Valid, fake.Valid, fake.Valid}, fake.Valid)
	reg["explorer-A"] = phaseHook{inner: reg["explorer-A"], phase: schema.PhaseCanonicalize, hook: quotaExhausted}
	reg["explorer-B"] = phaseHook{inner: reg["explorer-B"], phase: schema.PhasePreflight,
		hook: func(c context.Context, call modelcall.Call, r modelcall.Result, err error) (modelcall.Result, error) {
			cancel()
			return quotaExhausted(c, call, r, err)
		}}
	cC := counted(reg["explorer-C"])
	reg["explorer-C"] = cC
	res, err := RunSpec(ctx, reg, plan, schema.RawTask{Purpose: "explore X", Criteria: []string{"c1"}},
		governedSpec(true, false, 1, nil), Options{}, nil)
	assertCancelled(t, res, err)
	if n := cC.count(schema.PhasePreflight); n != 0 {
		t.Errorf("no candidate may be tried after cancellation, explorer-C was pre-flighted %d time(s)", n)
	}
	if len(res.CanonicalizerSubstitutions) != 0 {
		t.Errorf("a cancelled fallback records no substitution: %+v", res.CanonicalizerSubstitutions)
	}
	if errors.Is(err, modelcall.ErrMismatch) {
		t.Error("cancellation is not a mismatch")
	}
}
