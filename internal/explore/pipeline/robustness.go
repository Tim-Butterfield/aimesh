package pipeline

// This file holds the checks that keep an exploration from discovering a governance problem only after
// the explorer fan-out has been paid for:
//
//   - Identity pre-flight: the collator and every canonicalizer are probed with a cheap call before any
//     explorer runs.
//   - Same identity: a role's resolved model is pinned at its first proven call, and a later call proven
//     to resolve to a different model halts the run, because artifacts from two models cannot be
//     combined. A difference shown only by weaker evidence is a recorded caveat.
//   - Frozen panel: membership and the counting policy are fixed and hashed before any judgment is
//     solicited (package govern owns the arithmetic; the pipeline owns the freezing moment).

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strings"
	"sync"

	"github.com/Tim-Butterfield/aimesh/internal/fault"
	"github.com/Tim-Butterfield/aimesh/internal/identity"
	"github.com/Tim-Butterfield/modelcall"

	"github.com/Tim-Butterfield/aimesh/internal/explore/mode"
	"github.com/Tim-Butterfield/aimesh/internal/explore/roster"
	"github.com/Tim-Butterfield/aimesh/internal/explore/schema"
)

// preflightPrompt is the reachability probe body. Its reply is never parsed; the call only has to succeed.
const preflightPrompt = "Pre-flight check. Reply with ONLY this JSON object and nothing else: {\"ok\":true}"

// PreflightRecord is one role's pre-flight verdict, persisted with the run. Status and Caveat describe
// the identity evidence; only a proven mismatch fails the pre-flight.
type PreflightRecord struct {
	Role          string                  `json:"role"`
	Requested     schema.ExplorerIdentity `json:"requested"`
	ResolvedModel string                  `json:"resolvedModel"`
	Status        schema.IdentityStatus   `json:"status"`
	// EvidenceTier is the evidence tier behind ResolvedModel, empty when the probe produced no evidence.
	EvidenceTier string `json:"evidenceTier,omitempty"`
	Caveat       string `json:"caveat,omitempty"`
}

// preflight probes one role's adapter. It returns an error when the adapter cannot be invoked or when
// proving evidence shows a different model served the probe (a model fault). Weaker or unknown identity
// evidence is recorded, never fatal. tier is the evidence tier behind rec.ResolvedModel.
func preflight(ctx context.Context, a modelcall.Adapter, role string, id schema.ExplorerIdentity) (rec PreflightRecord, tier identity.Tier, err error) {
	rec = PreflightRecord{Role: role, Requested: id}
	call, r, ierr := invoke(ctx, a, role, schema.PhasePreflight, id.Model, id.Effort, preflightPrompt)
	if errors.Is(ierr, modelcall.ErrMismatch) {
		rec.Status, tier = classify(call, r, id.Adapter)
		rec.ResolvedModel, rec.EvidenceTier = r.Identity.Served(), string(tier)
		return rec, tier, mismatchFault(role+" (identity pre-flight, before the fan-out; no explorer tokens were spent)", ierr)
	}
	if errors.Is(ierr, modelcall.ErrModelUnavailable) {
		return rec, "", unavailableFault(role+" (identity pre-flight, before the fan-out; no explorer tokens were spent)", ierr)
	}
	if ierr != nil {
		return rec, "", fault.Wrap(fault.Config, fmt.Sprintf("identity pre-flight for the %s failed before the fan-out (no explorer tokens were spent)", role), ierr)
	}
	status, tier := classify(call, r, id.Adapter)
	rec.ResolvedModel, rec.Status, rec.EvidenceTier = r.Identity.Served(), status, string(tier)
	rec.Caveat = collatorIdentityCaveat(status)
	if r.ExitCode != 0 {
		return rec, tier, exitFault(role+" (identity pre-flight, before the fan-out; no explorer tokens were spent)", r)
	}
	return rec, tier, nil
}

// exitFault is the halt for a governed role whose call returned without an error but with a non-zero
// exit: modelcall reports a refused or failed call (not logged in, quota, an HTTP error status, an
// incomplete ACP turn) that way, so the output is not an answer. It carries the exit code, the stderr
// excerpt and modelcall's classified signal.
func exitFault(role string, r modelcall.Result) *fault.Fault {
	f := fault.New(fault.Adapter, fmt.Sprintf("the %s's adapter call exited non-zero%s", role, failureContext(r))).
		WithHalt("A").WithReason("adapter_exited_nonzero")
	if r.Signal != "" {
		f = f.WithSignal(string(r.Signal))
	}
	return f
}

// identityLedger pins each role's resolved model across that role's calls in one exploration. Only
// proving evidence pins a role and only proving evidence of a different model halts; weaker evidence is
// compared too, and a difference it shows is a recorded caveat. Explorer calls run concurrently, so it is
// guarded by a mutex.
type identityLedger struct {
	mu sync.Mutex
	// proven is each role's first model established by proving evidence.
	proven map[string]string
	// reported is each role's first model named by weaker evidence.
	reported map[string]string
}

// newIdentityLedger returns an empty ledger.
func newIdentityLedger() *identityLedger {
	return &identityLedger{proven: map[string]string{}, reported: map[string]string{}}
}

// observe records the model a role's call resolved to and the tier of the evidence naming it. When this
// observation and the role's pinned one are both proving and differ, it returns the halt: a model fault,
// like a proven mismatch. Any other difference returns a caveat for the run record and no error. An empty
// resolved model is not evidence of a change, so it neither pins nor differs.
func (l *identityLedger) observe(role, resolved string, tier identity.Tier) (caveat string, err error) {
	if resolved == "" {
		return "", nil
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	proving := tier == identity.TierEnvelope
	if proving {
		if prev, seen := l.proven[role]; seen {
			if prev != resolved {
				return "", identityChange{fault.New(fault.Model, fmt.Sprintf(
					"same-identity invariant: proving evidence shows role %q resolved to model %q earlier in this exploration but to %q now — a mid-exploration fallback to a DIFFERENT model halts (artifacts from two different models cannot be honestly combined)",
					role, prev, resolved)).WithReason("model_identity_changed")}
			}
			return "", nil
		}
		l.proven[role] = resolved
		if prev, seen := l.reported[role]; seen && prev != resolved {
			return identityDriftCaveat(role, prev, resolved, tier), nil
		}
		return "", nil
	}
	prev, seen := l.proven[role]
	if !seen {
		prev, seen = l.reported[role]
	}
	if !seen {
		l.reported[role] = resolved
		return "", nil
	}
	if prev != resolved {
		return identityDriftCaveat(role, prev, resolved, tier), nil
	}
	return "", nil
}

// observeIdentity runs the same-identity check for one completed call and records any caveat it returns
// on res. Callers run it outside the concurrent fan-out, so res is not shared.
func observeIdentity(ids *identityLedger, res *Result, role, resolved string, tier identity.Tier) error {
	caveat, err := ids.observe(role, resolved, tier)
	if caveat != "" {
		res.IdentityCaveats = append(res.IdentityCaveats, caveat)
	}
	return err
}

// identityDriftCaveat is the recorded note for a role whose calls named different models when at least
// one of them was not proving evidence, so no change of model is proven.
func identityDriftCaveat(role, prev, now string, tier identity.Tier) string {
	return fmt.Sprintf("role %q named model %q earlier in this exploration and %q now (latest evidence tier %q); no change of model is proven, so the run continues",
		role, prev, now, tier)
}

// identityChange is the same-identity halt. It unwraps to its fault, so every surface sees the fault's
// code and message unchanged, while the pipeline can tell an identity halt from other failures.
type identityChange struct{ *fault.Fault }

// Unwrap returns the fault.
func (e identityChange) Unwrap() error { return e.Fault }

// isIdentityHalt reports whether err is a proven identity mismatch or a same-identity halt.
func isIdentityHalt(err error) bool {
	if errors.Is(err, modelcall.ErrMismatch) {
		return true
	}
	_, ok := errors.AsType[identityChange](err)
	return ok
}

// degradedReasonFor returns the degraded reason for a halt after the fan-out: model-unavailable for a
// seat whose executor refused the requested model, an identity halt for a proven mismatch or a
// same-identity change, otherwise the collator-unavailable reason.
func degradedReasonFor(err error) schema.DegradedReason {
	switch fault.ReasonOf(err) {
	case "model_unavailable":
		return schema.DegradedModelUnavailable
	case ReasonTurnTimeout:
		return schema.DegradedTurnTimeout
	}
	if isIdentityHalt(err) {
		return schema.DegradedIdentityHalt
	}
	return schema.DegradedCollatorUnavailable
}

// canonicalizerIdentity names one canonicalizer's role label and identity. Labels are distinct per
// canonicalizer (`canonicalizer-a`, `canonicalizer-b`) so the same-identity check applies to each one
// separately; the pair is expected to differ.
type canonicalizerIdentity struct {
	role     string
	explorer roster.Explorer
	// ledgerRole keys the same-identity check when it must differ from role: a substitute for a derived
	// canonicalizer-b keeps the role label but is a different seat, so its model is pinned separately.
	ledgerRole string
}

// ledgerKey returns the key the same-identity check pins this canonicalizer's model under.
func (c canonicalizerIdentity) ledgerKey() string {
	if c.ledgerRole != "" {
		return c.ledgerRole
	}
	return c.role
}

// Canonicalizer provenance records who chose the identities that produced a partition. It is recorded on
// the Result and in the run manifest so a poor choice is visible from the run record.
const (
	// ProvenanceExplicit means the request or the profile named the identities.
	ProvenanceExplicit = "explicit"
	// ProvenanceDerived means the host derived them: slot a from the collator, slot b from the panel in
	// preference order.
	ProvenanceDerived = "derived"
)

// Canonicalizer independence records how different the two canonicalizers are, which bounds what their
// agreement is worth. It is separate from provenance: an explicit choice can also share a model.
const (
	// IndependenceDistinct means the two canonicalizers run different models.
	IndependenceDistinct = "distinct_models"
	// IndependenceSharedModel means both run the same model through different adapters or efforts. Their
	// errors are correlated, so agreement is weaker. It is recorded and warned about, never refused.
	IndependenceSharedModel = "shared_model"
)

// explicitCanonicalizers returns the canonicalizers named for a run: opts.Canonicalizers if set, else
// the plan's. The shape rule is re-checked here so a directly constructed Options cannot bypass it.
func explicitCanonicalizers(plan roster.Plan, opts Options) ([]roster.Explorer, error) {
	cs := opts.Canonicalizers
	if len(cs) == 0 {
		cs = plan.Canonicalizers
	}
	if err := roster.ValidateCanonicalizers(cs); err != nil {
		return nil, err
	}
	return cs, nil
}

// canonicalizerChoice is the resolved canonicalizer roles for one run, with their provenance and
// independence.
type canonicalizerChoice struct {
	ids          []canonicalizerIdentity
	provenance   string // ProvenanceExplicit | ProvenanceDerived
	independence string // IndependenceDistinct | IndependenceSharedModel; "" on the single-canonicalizer path
	// fallbacks are, for a derived dual pair only, the explorers after slot b in preference order whose
	// adapter or model differs from the collator's: the candidates that may replace slot b when its
	// provider is unavailable (see substituteSlotB). Empty for an explicit pair, which is never replaced.
	fallbacks []roster.Explorer
}

// canonicalizerIdentities resolves the canonicalizer identities for a run.
//
// Explicit identities are used as named: the dual path takes both, the single path takes the first.
// Otherwise the host derives them. The single path uses the collator's adapter and model in a separate
// call. The dual path takes slot a from the collator and slot b from the first panel member, in the
// author's preference order, whose adapter or model differs from the collator's.
//
// Slot b is read from plan.Preferred, not plan.Explorers: Explorers is sorted for attribution, and
// choosing from it would pick a canonicalizer alphabetically. If no panel member differs from the
// collator, the dual path halts rather than invent a second identity. The later eligible members, in the
// same order, are the derived pair's fallbacks for slot b.
func canonicalizerIdentities(plan roster.Plan, dual bool, modeName string, opts Options) (canonicalizerChoice, error) {
	explicit, err := explicitCanonicalizers(plan, opts)
	if err != nil {
		return canonicalizerChoice{}, err
	}
	if len(explicit) == 2 {
		if !dual {
			return canonicalizerChoice{
				ids:        []canonicalizerIdentity{{role: "canonicalizer", explorer: explicit[0]}},
				provenance: ProvenanceExplicit,
			}, nil
		}
		return dualChoice(explicit[0], explicit[1], ProvenanceExplicit), nil
	}

	primary := canonicalizerIdentity{role: "canonicalizer", explorer: roster.Explorer(plan.Collator)}
	if !dual {
		return canonicalizerChoice{ids: []canonicalizerIdentity{primary}, provenance: ProvenanceDerived}, nil
	}
	// A plan without a preference order cannot be derived from; falling back to attribution order would
	// choose alphabetically. Every executable plan comes from Roster.SelectTopN, which records both.
	if !plan.SameSet() {
		return canonicalizerChoice{}, fault.New(fault.Internal, fmt.Sprintf(
			"canonicalizer derivation needs the panel in PREFERENCE order, but this plan carries %d explorer(s) in attribution order and %d in preference order — a plan not built by roster.SelectTopN cannot be derived from (using the attribution order would select canonicalizer-b alphabetically)",
			len(plan.Explorers), len(plan.Preferred)))
	}
	var eligible []roster.Explorer
	for _, ex := range plan.Preferred {
		if ex.Adapter == plan.Collator.Adapter && ex.Model == plan.Collator.Model {
			continue
		}
		eligible = append(eligible, ex)
	}
	if len(eligible) > 0 {
		choice := dualChoice(primary.explorer, eligible[0], ProvenanceDerived)
		choice.fallbacks = eligible[1:]
		return choice, nil
	}
	return canonicalizerChoice{}, fault.New(fault.Config, fmt.Sprintf(
		"mode %q needs a SECOND canonicalizer identity for its dual merge-agreement rule, but every panel member is the collator's own adapter and model (%s / %s) — there is no distinct identity left to name, and inventing one would manufacture exactly the corroboration the dual rule exists to test. A same-model pair reached through DIFFERENT adapters is allowed and recorded as %s; this is not that case. THE ROSTER IS NOT WRONG ON ITS OWN — it is this roster WITH THIS MODE, and the same roster runs these modes unchanged: %s. Otherwise name a distinct canonicalizer (--canonicalizer adapter=…,model=… twice) or add an explorer whose adapter or model differs from the collator's",
		modeName, plan.Collator.Adapter, plan.Collator.Model, IndependenceSharedModel,
		strings.Join(singleCanonicalizerModes(), ", ")))
}

// singleCanonicalizerModes returns the sorted names of the modes that canonicalize with one identity. It
// reads the mode registry so the refusal above stays accurate when a mode is added.
func singleCanonicalizerModes() []string {
	var out []string
	for _, name := range mode.Names() {
		spec, ok := mode.Lookup(name)
		if !ok || spec.Canonicalization.Dual {
			continue
		}
		out = append(out, name)
	}
	sort.Strings(out)
	return out
}

// dualChoice builds the two-slot choice and classifies its independence by model: two adapters reaching
// one model share that model's priors.
func dualChoice(a, b roster.Explorer, provenance string) canonicalizerChoice {
	independence := IndependenceDistinct
	if a.Model == b.Model {
		independence = IndependenceSharedModel
	}
	return canonicalizerChoice{
		ids: []canonicalizerIdentity{
			{role: "canonicalizer-a", explorer: a},
			{role: "canonicalizer-b", explorer: b},
		},
		provenance:   provenance,
		independence: independence,
	}
}
