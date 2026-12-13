package pipeline

// This file holds the per-run state, the pre-flight identity probe, the explorer fan-out shared by every
// round, and the degraded-output builder.

import (
	"context"
	"errors"
	"fmt"
	"sync"

	"github.com/Tim-Butterfield/aimesh/internal/audit"
	"github.com/Tim-Butterfield/aimesh/internal/fault"
	"github.com/Tim-Butterfield/aimesh/internal/identity"
	"github.com/Tim-Butterfield/modelcall"

	"github.com/Tim-Butterfield/aimesh/internal/explore/mode"
	"github.com/Tim-Butterfield/aimesh/internal/explore/roster"
	"github.com/Tim-Butterfield/aimesh/internal/explore/schema"
)

// runner holds one run's inputs, its Result and its identity ledger across the pipeline stages.
type runner struct {
	ctx         context.Context
	reg         Registry
	plan        roster.Plan
	raw         schema.RawTask
	spec        mode.ModeSpec
	opts        Options
	onEvent     func(audit.EventLine)
	ids         *identityLedger
	collAdapter modelcall.Adapter
	res         *Result
	// canonicalizers are the canonicalizer identities resolved at pre-flight. Slot b of a derived pair is
	// replaced here when a substitute takes its place.
	canonicalizers []canonicalizerIdentity
	// slotBFallbacks are the untried candidates for a derived canonicalizer-b, in preference order; empty
	// for an explicit pair.
	slotBFallbacks []roster.Explorer
	// slotBTried are the canonicalizer-b identities that failed as unavailable, in the order tried.
	slotBTried []CanonicalizerAttempt
	// proven maps a canonicalizer's ledger key to the model proving evidence established at its pre-flight.
	proven map[string]string
}

// panelIdentities returns the plan's explorer identities in attribution order.
func panelIdentities(p roster.Plan) []schema.ExplorerIdentity {
	out := make([]schema.ExplorerIdentity, 0, len(p.Explorers))
	for _, e := range p.Explorers {
		out = append(out, e.Identity())
	}
	return out
}

// preflightRoles probes the collator and any canonicalizers before the fan-out, so an unusable role fails
// before the panel is paid for. It pins each role's resolved model in the identity ledger.
func (r *runner) preflightRoles() error {
	// slot is the role's index in r.canonicalizers, or -1 for the collator.
	type preflightRole struct {
		role    string
		adapter modelcall.Adapter
		id      schema.ExplorerIdentity
		slot    int
	}
	roles := []preflightRole{{"collator", r.collAdapter, r.plan.Collator.Identity(), -1}}

	if r.spec.Canonicalizing != nil {
		choice, err := canonicalizerIdentities(r.plan, r.spec.Canonicalization.Dual, r.spec.Name, r.opts)
		if err != nil {
			return err
		}
		cids := choice.ids
		r.canonicalizers = cids
		r.slotBFallbacks = choice.fallbacks
		r.res.CanonicalizerProvenance = choice.provenance
		// A dual pair sharing one model is allowed, but its agreement is weaker evidence, so it is warned
		// about and recorded.
		r.res.CanonicalizerIndependence = choice.independence
		if choice.independence == IndependenceSharedModel {
			emit(r.onEvent, "warn", "canonicalizer_shared_model", fmt.Sprintf(
				"both canonicalizers run model %q (%s and %s): a merge held by agreement between them is weaker evidence than one held across two different models — their errors are correlated, because the priors are the same",
				cids[0].explorer.Model, cids[0].explorer.Adapter, cids[1].explorer.Adapter), map[string]any{
				"independence": choice.independence, "model": cids[0].explorer.Model,
				"adapterA": cids[0].explorer.Adapter, "adapterB": cids[1].explorer.Adapter,
			})
		}
		if err := checkCanonicalizerAdapters(r.reg, cids); err != nil {
			return err
		}
		for i, c := range cids {
			roles = append(roles, preflightRole{c.role, r.reg[c.explorer.Adapter], c.explorer.Identity(), i})
		}
	}

	r.proven = map[string]string{}
	for _, role := range roles {
		rec, tier, err := preflight(r.ctx, role.adapter, role.role, role.id)
		r.res.Preflight = append(r.res.Preflight, rec)
		if err != nil {
			// A host-derived canonicalizer-b whose provider is unavailable is replaced by the next eligible
			// explorer, which is pre-flighted in its place; every other failure halts.
			if role.slot == 1 && r.substitutable(err) {
				if _, serr := r.substituteSlotB(schema.PhasePreflight, err); serr != nil {
					return r.cancelledOr(serr)
				}
				continue
			}
			return r.cancelledOr(err)
		}
		key := role.role
		if role.slot >= 0 {
			key = r.canonicalizers[role.slot].ledgerKey()
		}
		if ierr := observeIdentity(r.ids, r.res, key, rec.ResolvedModel, tier); ierr != nil {
			return ierr
		}
		if tier == identity.TierEnvelope && rec.ResolvedModel != "" {
			r.proven[key] = rec.ResolvedModel
		}
	}
	r.reconcileIndependence()
	emit(r.onEvent, "info", "preflight_done", fmt.Sprintf("pre-flight reached %d governed role(s) BEFORE the fan-out", len(roles)), map[string]any{
		"roles": len(roles),
	})
	return nil
}

// checkCanonicalizerAdapters returns the configuration halt for the first canonicalizer whose adapter is
// not in reg. A dry run and a live run both check it before any model call.
func checkCanonicalizerAdapters(reg Registry, cids []canonicalizerIdentity) error {
	for _, c := range cids {
		if _, ok := reg[c.explorer.Adapter]; !ok {
			return fault.New(fault.Config, fmt.Sprintf("canonicalizer adapter %q not registered", c.explorer.Adapter))
		}
	}
	return nil
}

// reconcileIndependence lowers a dual pair recorded as distinct_models to shared_model when the
// pre-flight proved both canonicalizers resolve to the same model: two selectors can name one model, and
// the record must not claim more independence than the evidence shows. It reads r.proven, the model
// proving evidence established for each canonicalizer at its pre-flight.
func (r *runner) reconcileIndependence() {
	if r.res.CanonicalizerIndependence != IndependenceDistinct || len(r.canonicalizers) != 2 {
		return
	}
	a, b := r.proven[r.canonicalizers[0].ledgerKey()], r.proven[r.canonicalizers[1].ledgerKey()]
	if a == "" || a != b {
		return
	}
	r.res.CanonicalizerIndependence = IndependenceSharedModel
	emit(r.onEvent, "warn", "canonicalizer_shared_model", fmt.Sprintf(
		"both canonicalizers were requested as different models (%q and %q) but the pre-flight proved both resolve to %q: a merge held by agreement between them is weaker evidence than one held across two different models",
		r.canonicalizers[0].explorer.Model, r.canonicalizers[1].explorer.Model, a), map[string]any{
		"independence": IndependenceSharedModel, "model": a,
		"requestedA": r.canonicalizers[0].explorer.Model, "requestedB": r.canonicalizers[1].explorer.Model,
	})
}

// fanout sends payload to every explorer with bounded concurrency and sorts each outcome into an envelope, a
// drop or a halt. Every round uses it. phase labels the call for the adapter (for example PhaseExplore or
// PhaseBallot), and roundIndex prefixes drop reasons after round 1.
//
// sent reports, per plan explorer, whether the call established that the prompt reached the executor.
//
// A non-nil error means the run must stop because of an identity mismatch or model change. Envelopes and
// drops gathered so far are still returned.
func (r *runner) fanout(roundIndex int, phase string, payload schema.ExplorerTaskPayload, payloadHash string) (envs []schema.Envelope, drops []Dropped, sent []bool, halt error) {
	outs := make([]explorerOutcome, len(r.plan.Explorers))
	var wg sync.WaitGroup
	// Concurrency follows Options.MaxParallel; unset runs the whole panel at once.
	sem := make(chan struct{}, explorerFanout(len(r.plan.Explorers), r.opts.MaxParallel))
	for i, ex := range r.plan.Explorers {
		wg.Add(1)
		go func(i int, ex roster.Explorer) {
			defer wg.Done()
			sem <- struct{}{}
			defer func() { <-sem }()
			emit(r.onEvent, "info", "explorer_dispatch", "dispatching explorer "+identityString(ex.Identity()), map[string]any{
				"adapter": ex.Adapter, "model": ex.Model, "effort": ex.Effort, "order": i,
				"round": roundIndex, "phase": phase,
			})
			outs[i] = runExplorer(r.ctx, r.reg, ex, phase, payload, payloadHash, i, r.opts.EffectiveCallTimeout())
			if d := outs[i].drop; d != nil && outs[i].halt == nil {
				emit(r.onEvent, "warn", "explorer_drop", "dropped explorer "+identityString(d.Explorer)+": "+d.Reason, map[string]any{
					"adapter": d.Explorer.Adapter, "model": d.Explorer.Model, "reason": d.Reason,
				})
			} else if outs[i].halt == nil {
				emit(r.onEvent, "info", "explorer_verify", "verified explorer "+identityString(ex.Identity())+" ("+string(outs[i].env.IdentityStatus)+")", map[string]any{
					"adapter": ex.Adapter, "model": ex.Model, "identityStatus": string(outs[i].env.IdentityStatus),
				})
			}
		}(i, ex)
	}
	wg.Wait()

	// An explorer's own halt (a proven mismatch, or a model the executor refused) is the stronger
	// evidence, so it decides the halt before any cross-round identity change is considered.
	seatHalts := make([]error, len(outs))
	for i, o := range outs {
		seatHalts[i] = o.halt
	}
	halt = strongestHalt(seatHalts)
	sent = make([]bool, len(outs))
	for i, o := range outs {
		sent[i] = o.sent
		// Each explorer must resolve to the same model in every round. Only a completed call is evidence.
		if o.halt == nil {
			if ierr := observeIdentity(r.ids, r.res, "explorer["+identityString(r.plan.Explorers[i].Identity())+"]", o.resolvedModel, o.tier); ierr != nil && halt == nil {
				halt = ierr
			}
		}
		if o.drop != nil {
			d := *o.drop
			if roundIndex > 1 {
				d.Reason = fmt.Sprintf("round %d: %s", roundIndex, d.Reason)
			}
			drops = append(drops, d)
		}
		if o.halt == nil && o.drop == nil {
			envs = append(envs, o.env)
		}
	}
	// A run whose context ended is cancelled, not short of explorers: its failed calls stay recorded as
	// drops, and the halt names the cancellation unless an explorer's own halt was found.
	if halt == nil {
		halt = r.cancelled()
	}
	return envs, drops, sent, halt
}

// strongestHalt returns the halt that decides a round from the seats' own halts, nil entries ignored: a
// proven identity mismatch outranks any other halt, such as a refused model, and panel order breaks ties.
func strongestHalt(halts []error) error {
	var first error
	for _, h := range halts {
		if h == nil {
			continue
		}
		if isIdentityHalt(h) {
			return h
		}
		if first == nil {
			first = h
		}
	}
	return first
}

// ReasonTurnTimeout is the reason code of a run halted because its turn budget ran out, as distinct from
// a caller's cancellation.
const ReasonTurnTimeout = "turn_timeout"

// cancelled returns the halt for a run whose context has ended, or nil while it is live. A context whose
// deadline passed is a turn timeout, not a cancellation.
func (r *runner) cancelled() error {
	err := r.ctx.Err()
	switch {
	case err == nil:
		return nil
	case errors.Is(err, context.DeadlineExceeded):
		return fault.Wrap(fault.Policy, "exploration ran out of its turn budget", err).WithReason(ReasonTurnTimeout)
	default:
		return fault.Wrap(fault.Policy, "exploration cancelled", err).WithReason("cancelled")
	}
}

// cancelledOr returns err, or the cancellation halt in its place when the run's context has ended. A
// model fault (a proven mismatch or a refused model) is the stronger record and is kept.
func (r *runner) cancelledOr(err error) error {
	if err == nil {
		return nil
	}
	if f, ok := errors.AsType[*fault.Fault](err); ok && f.Code == fault.Model {
		return err
	}
	if c := r.cancelled(); c != nil {
		return c
	}
	return err
}

// haltAfterFanout records a halt reached after the blind round: the halt event and, from the round-1
// envelopes, the degraded artifact. A cancelled run gets the event only, as no stage failed. stage
// prefixes a failure's event message, and detail, when set, replaces the halt text in the degraded
// artifact.
func (r *runner) haltAfterFanout(stage string, err error, detail string) error {
	if isCancelled(err) {
		emit(r.onEvent, "error", "halt", err.Error(), map[string]any{"haltClass": haltClassOf(err)})
		return err
	}
	msg := err.Error()
	if stage != "" {
		msg = stage + ": " + msg
	}
	emit(r.onEvent, "error", "halt", msg, map[string]any{"haltClass": haltClassOf(err)})
	if detail == "" {
		detail = err.Error()
	}
	r.res.Degraded = r.degrade(degradedReasonFor(err), detail)
	return err
}

// isCancelled reports whether err is the halt returned by cancelled.
func isCancelled(err error) bool {
	return fault.ReasonOf(err) == "cancelled"
}

// degrade builds the degraded output for the mode's class from the blind round-1 envelopes: raw envelopes
// with an uncollated claim index for emergent-space modes, or a register keyed on FixedSpaceKeyField for
// fixed-space modes. It returns nil when there are no envelopes.
func (r *runner) degrade(reason schema.DegradedReason, detail string) *schema.DegradedOutput {
	envs := r.res.Envelopes
	if len(r.res.Rounds) > 0 {
		envs = r.res.Rounds[0].Envelopes()
	}
	if len(envs) == 0 {
		return nil
	}
	out := schema.Degrade(r.spec.ModeClass(), r.spec.Name, reason, detail, envs, r.spec.FixedSpaceKeyField)
	emit(r.onEvent, "warn", "degraded", out.Summary(), map[string]any{
		"class": string(out.Class), "reason": string(reason), "envelopes": len(envs),
	})
	return &out
}
