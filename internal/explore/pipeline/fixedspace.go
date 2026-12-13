package pipeline

// This file runs the fixed-space terminal path used by compare and forecast:
//
//	blind round 1  →  host aggregation
//	               →  governance claims over the blind round-1 baseline
//	               →  collator call for narrative only
//	               →  the mode's output view
//
// The user declares the space, so there is no canonicalization, confirmation or mediation. Every number is
// computed before the collator is called, so a failed narrative leaves the result complete.

import (
	"errors"
	"fmt"

	"github.com/Tim-Butterfield/aimesh/internal/fault"
	"github.com/Tim-Butterfield/modelcall"

	"github.com/Tim-Butterfield/aimesh/internal/explore/govern"
	"github.com/Tim-Butterfield/aimesh/internal/explore/mode"
	"github.com/Tim-Butterfield/aimesh/internal/explore/schema"
)

// fixedSpacePath runs the terminal path for a mode that sets FixedSpace.
func (r *runner) fixedSpacePath(primary []schema.Envelope, payloadHash string) (Result, error) {
	res := r.res
	if len(res.Rounds) == 0 {
		return *res, fault.New(fault.Internal, "fixed-space aggregation: no recorded round-1 baseline")
	}
	baseline, berr := govern.NewBlindBaseline(res.Rounds[0])
	if berr != nil {
		herr := fault.Wrap(fault.Internal, "fixed-space baseline", berr)
		emit(r.onEvent, "error", "halt", herr.Error(), map[string]any{"haltClass": haltClassOf(herr)})
		return *res, herr
	}
	in := mode.FixedSpaceInput{
		Raw: r.raw, Baseline: baseline, Primary: primary, Rounds: res.Rounds,
		Panel: res.Panel, FormulationHash: payloadHash,
	}

	// An aggregation failure reflects the declared space or the responses, not the collator, so it halts
	// without a degraded artifact.
	emit(r.onEvent, "info", "aggregate_start", fmt.Sprintf("fixed space (%s): host-aggregating %d blind response(s) — no canonicalizer, no confirmation round, no partition", r.spec.Name, len(primary)), map[string]any{
		"mode": r.spec.Name, "primary": len(primary), "class": string(r.spec.ModeClass()),
	})
	view, aerr := r.spec.FixedSpace.Aggregate(in)
	if aerr != nil {
		herr := fault.Wrap(fault.Internal, "fixed-space host aggregation (raw explorer responses preserved)", aerr)
		emit(r.onEvent, "error", "halt", herr.Error(), map[string]any{"haltClass": haltClassOf(herr)})
		return *res, herr
	}

	ledger := &govern.ClaimLedger{}
	for _, c := range view.Claims {
		ledger.Emit(c)
	}
	report := govern.NewReport(res.Panel, ledger, nil)
	res.Governance = &report
	emit(r.onEvent, "info", "governance_claims", report.Summary(), map[string]any{
		"claims": len(report.Claims), "claimsHash": report.ClaimsHash, "rulesVersion": report.RulesVersion,
		"partition": govern.FixedSpaceNoPartition,
	})

	narrative, herr := r.fixedSpaceNarrative(in, view)
	if herr != nil {
		return *res, herr
	}
	folded := govern.NewReport(res.Panel, ledger, narrative)
	res.Governance = &folded

	out, oerr := r.spec.FixedSpace.Collate(in, view, narrative)
	if oerr != nil {
		herr := fault.Wrap(fault.Internal, "fixed-space terminal collation invalid (raw explorer responses preserved)", oerr)
		emit(r.onEvent, "error", "halt", herr.Error(), map[string]any{"haltClass": haltClassOf(herr)})
		res.Degraded = r.degrade(schema.DegradedCollatorUnavailable, "fixed-space collation invalid: "+oerr.Error())
		return *res, herr
	}
	res.Output = out
	emit(r.onEvent, "info", "synthesize_done", "fixed-space aggregation complete", map[string]any{
		"mode": r.spec.Name, "summary": out.Summary(),
	})
	return *res, nil
}

// fixedSpaceNarrative asks the collator for the narrative over the computed view. Every value is computed
// before this call, so a failure of the narrative alone (the prompt contract, the call, a non-zero exit,
// or output the contract cannot read) does not halt: it returns a host note in place of the narrative
// and records the reason in Result.NarrativeUnavailable. A non-nil error is a halt: a proven identity
// mismatch or change on the collator, or a cancelled run.
func (r *runner) fixedSpaceNarrative(in mode.FixedSpaceInput, view mode.FixedSpaceView) ([]govern.Narrative, error) {
	res := r.res
	prompt, perr := r.spec.FixedSpace.CollatorPrompt(in, view)
	if perr != nil {
		return r.narrativeUnavailable("the collator prompt could not be built: " + perr.Error())
	}
	res.SynthesizePrompt = prompt
	scall, sres, serr := invoke(r.ctx, r.collAdapter, "collator", schema.PhaseSynthesize, r.plan.Collator.Model, r.plan.Collator.Effort, prompt)
	res.RawSynthesis = append([]byte(nil), responseBody(sres)...) // captured even on serr / parse failure
	if errors.Is(serr, modelcall.ErrMismatch) {
		res.CollatorStatus, _ = classify(scall, sres, r.plan.Collator.Adapter)
		herr := mismatchFault("collator", serr)
		emit(r.onEvent, "error", "halt", herr.Error(), map[string]any{"haltClass": haltClassOf(herr)})
		res.Degraded = r.degrade(schema.DegradedIdentityHalt, herr.Error())
		return nil, herr
	}
	if serr != nil {
		reason := "the collator call failed: " + serr.Error()
		if errors.Is(serr, modelcall.ErrModelUnavailable) {
			reason = unavailableFault("collator", serr).Error()
		}
		return r.narrativeUnavailable(reason)
	}
	if sres.ExitCode != 0 {
		return r.narrativeUnavailable(exitFault("collator", sres).Error())
	}
	// A proven mismatch halted above; a weaker identity status is recorded but does not gate the run.
	status, tier := classify(scall, sres, r.plan.Collator.Adapter)
	res.CollatorStatus = status
	res.CollatorCaveat = collatorIdentityCaveat(status)
	// The collator must resolve to the model pinned at pre-flight.
	if ierr := observeIdentity(r.ids, res, "collator", sres.Identity.Served(), tier); ierr != nil {
		emit(r.onEvent, "error", "halt", ierr.Error(), map[string]any{"haltClass": haltClassOf(ierr)})
		res.Degraded = r.degrade(schema.DegradedIdentityHalt, ierr.Error())
		return nil, ierr
	}
	narrative, nerr := r.spec.FixedSpace.ParseNarrative(responseBody(sres), r.plan.Collator.Identity())
	if nerr != nil {
		return r.narrativeUnavailable("the collator's narrative was unusable: " + nerr.Error())
	}
	return narrative, nil
}

// narrativeUnavailable records that a fixed-space run has no collator narrative and returns the host note
// that takes its place. A run whose context has ended halts as cancelled instead.
func (r *runner) narrativeUnavailable(reason string) ([]govern.Narrative, error) {
	if c := r.cancelled(); c != nil {
		return nil, r.haltAfterFanout("", c, "")
	}
	r.res.NarrativeUnavailable = reason
	emit(r.onEvent, "warn", "narrative_unavailable", "narrative unavailable: "+reason+" — the host-computed result is complete", map[string]any{
		"mode": r.spec.Name, "reason": reason,
	})
	return []govern.Narrative{{
		Source: r.plan.Collator.Identity(), Phase: schema.PhaseSynthesize,
		Prose: "[host note] narrative unavailable: " + reason + ". Every value in this result was computed by the host before the collator was called, so the RESULT is unaffected — only its explanation is missing.",
	}}, nil
}
