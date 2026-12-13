package pipeline

// This file replaces a host-derived canonicalizer-b whose provider is unavailable.
//
// When the host derived the dual pair (slot a the collator, slot b the first explorer in preference order
// whose adapter or model differs from the collator's), slot b is a choice the host made, not one the
// operator made. If its provider is unavailable (it refuses the requested model, or reports an exhausted
// quota, credit or rate limit), the host takes the next eligible explorer in the same preference order,
// pre-flights it like any canonicalizer, and records the substitution. An explicit pair is never replaced,
// slot a is never replaced, and every other failure (a proven identity mismatch above all) halts as it
// would without a substitute.

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/Tim-Butterfield/aimesh/internal/fault"
	"github.com/Tim-Butterfield/aimesh/internal/identity"
	"github.com/Tim-Butterfield/modelcall"

	"github.com/Tim-Butterfield/aimesh/internal/explore/canon"
	"github.com/Tim-Butterfield/aimesh/internal/explore/roster"
	"github.com/Tim-Butterfield/aimesh/internal/explore/schema"
)

// Unavailability reasons: why a canonicalizer-b call was judged unavailable rather than failed.
const (
	// UnavailableModel means the executor refused the call before the prompt because it does not offer
	// the requested model (modelcall.ErrModelUnavailable).
	UnavailableModel = "model_unavailable"
	// UnavailableQuota means the call exited non-zero and modelcall classified the refusal as an exhausted
	// rate limit, usage window, credit or payment (modelcall.SignalQuotaExhausted).
	UnavailableQuota = string(modelcall.SignalQuotaExhausted)
	// UnavailableNotRegistered means a candidate's adapter is not in the run's registry, so it could not
	// be called at all.
	UnavailableNotRegistered = "adapter_not_registered"
)

// CanonicalizerAttempt is one canonicalizer-b identity that could not serve the seat: its identity, the
// phase that failed (pre-flight or canonicalize), the unavailability reason and the failure message.
type CanonicalizerAttempt struct {
	Identity schema.ExplorerIdentity `json:"identity"`
	Phase    string                  `json:"phase"`
	Reason   string                  `json:"reason"`
	Detail   string                  `json:"detail,omitempty"`
}

// CanonicalizerSubstitution records a host-derived canonicalizer-b replaced because its provider was
// unavailable. Original is the identity that failed, Reason and Detail say why, PassedOver lists any
// candidate that was also unavailable before one answered, and Substitute is the identity that took the
// seat. The substitute's proposal is attributed to the substitute's own identity.
type CanonicalizerSubstitution struct {
	Role       string                  `json:"role"`
	Phase      string                  `json:"phase"`
	Original   schema.ExplorerIdentity `json:"original"`
	Reason     string                  `json:"reason"`
	Detail     string                  `json:"detail,omitempty"`
	PassedOver []CanonicalizerAttempt  `json:"passedOver,omitempty"`
	Substitute schema.ExplorerIdentity `json:"substitute"`
}

// unavailabilityReason classifies a canonicalizer call's failure. It returns the reason and true when the
// provider was unavailable: the executor refused the requested model (reason model_unavailable), or the
// call exited non-zero with modelcall's quota_exhausted signal. Anything else, including a proven identity
// mismatch, a same-identity change, an unparseable proposal and an unclassified failure, returns false.
func unavailabilityReason(err error) (string, bool) {
	if err == nil || isIdentityHalt(err) {
		return "", false
	}
	switch {
	case fault.ReasonOf(err) == "model_unavailable":
		return UnavailableModel, true
	case fault.ReasonOf(err) == "adapter_exited_nonzero" && fault.SignalOf(err) == UnavailableQuota:
		return UnavailableQuota, true
	}
	return "", false
}

// substitutable reports whether err on canonicalizer-b's call allows a substitute: the pair was derived
// by the host, the run is live, and the provider was unavailable.
func (r *runner) substitutable(err error) bool {
	if r.res.CanonicalizerProvenance != ProvenanceDerived || len(r.canonicalizers) != 2 || r.cancelled() != nil {
		return false
	}
	_, ok := unavailabilityReason(err)
	return ok
}

// substituteSlotB replaces canonicalizer-b after cause, an unavailability failure in phase. It tries the
// remaining fallbacks in preference order, skipping any whose adapter and model match an identity already
// tried, and pre-flights each one like any canonicalizer. The first that passes takes the seat: it is
// pinned in the identity ledger under its own key, recorded as a substitution, and returned. A candidate
// that is also unavailable is passed over; any other failure, a proven mismatch above all, halts. The run
// halts when no candidate remains, naming every identity tried.
func (r *runner) substituteSlotB(phase string, cause error) (canonicalizerIdentity, error) {
	failed := r.canonicalizers[1]
	reason, _ := unavailabilityReason(cause)
	r.slotBTried = append(r.slotBTried, CanonicalizerAttempt{Identity: failed.explorer.Identity(), Phase: phase, Reason: reason, Detail: cause.Error()})
	emit(r.onEvent, "warn", "canonicalizer_unavailable", fmt.Sprintf(
		"canonicalizer-b %s is unavailable (%s) at %s; it was derived by the host, so the next eligible explorer is tried",
		identityString(failed.explorer.Identity()), reason, phase), map[string]any{
		"adapter": failed.explorer.Adapter, "model": failed.explorer.Model, "reason": reason, "phase": phase,
	})

	var passedOver []CanonicalizerAttempt
	last := cause
	for len(r.slotBFallbacks) > 0 {
		if c := r.cancelled(); c != nil {
			return canonicalizerIdentity{}, c
		}
		cand := r.slotBFallbacks[0]
		r.slotBFallbacks = r.slotBFallbacks[1:]
		if r.triedModel(cand) {
			continue
		}
		a, ok := r.reg[cand.Adapter]
		if !ok {
			att := CanonicalizerAttempt{Identity: cand.Identity(), Phase: schema.PhasePreflight, Reason: UnavailableNotRegistered,
				Detail: fmt.Sprintf("adapter %q not registered", cand.Adapter)}
			r.slotBTried = append(r.slotBTried, att)
			passedOver = append(passedOver, att)
			continue
		}
		next := canonicalizerIdentity{role: failed.role, explorer: cand, ledgerRole: failed.role + " substitute " + identityString(cand.Identity())}
		// The substitute is checked exactly like a canonicalizer named up front, before it is given the
		// nominations.
		rec, tier, err := preflight(r.ctx, a, next.role, cand.Identity())
		r.res.Preflight = append(r.res.Preflight, rec)
		if err != nil {
			rsn, unavailable := unavailabilityReason(err)
			if !unavailable || r.cancelled() != nil {
				return canonicalizerIdentity{}, r.cancelledOr(err)
			}
			att := CanonicalizerAttempt{Identity: cand.Identity(), Phase: schema.PhasePreflight, Reason: rsn, Detail: err.Error()}
			r.slotBTried = append(r.slotBTried, att)
			passedOver = append(passedOver, att)
			last = err
			continue
		}
		if ierr := observeIdentity(r.ids, r.res, next.ledgerKey(), rec.ResolvedModel, tier); ierr != nil {
			return canonicalizerIdentity{}, ierr
		}
		if tier == identity.TierEnvelope && rec.ResolvedModel != "" {
			r.proven[next.ledgerKey()] = rec.ResolvedModel
		}
		r.res.CanonicalizerSubstitutions = append(r.res.CanonicalizerSubstitutions, CanonicalizerSubstitution{
			Role: failed.role, Phase: phase, Original: failed.explorer.Identity(), Reason: reason, Detail: cause.Error(),
			PassedOver: passedOver, Substitute: cand.Identity(),
		})
		r.canonicalizers[1] = next
		emit(r.onEvent, "warn", "canonicalizer_substituted", fmt.Sprintf(
			"canonicalizer-b %s replaced by %s (the next explorer in preference order whose adapter or model differs from the collator's); its proposal is attributed to %s",
			identityString(failed.explorer.Identity()), identityString(cand.Identity()), identityString(cand.Identity())), map[string]any{
			"original": failed.explorer.Identity(), "substitute": cand.Identity(), "reason": reason, "phase": phase,
			"passedOver": len(passedOver),
		})
		r.setIndependence()
		return next, nil
	}
	return canonicalizerIdentity{}, r.fallbackExhausted(last)
}

// triedModel reports whether cand's adapter and model match an identity already tried for slot b. Effort
// does not make a second call to an unavailable provider and model any likelier to succeed.
func (r *runner) triedModel(cand roster.Explorer) bool {
	for _, t := range r.slotBTried {
		if t.Identity.Adapter == cand.Adapter && t.Identity.Model == cand.Model {
			return true
		}
	}
	return false
}

// fallbackExhausted is the halt when no independent substitute for canonicalizer-b remains. It keeps the
// last failure's class, reason and signal, so the exit code and degraded reason are those of the
// unavailability, and names every identity tried.
func (r *runner) fallbackExhausted(last error) error {
	tried := make([]string, 0, len(r.slotBTried))
	for _, t := range r.slotBTried {
		tried = append(tried, fmt.Sprintf("%s at %s (%s)", identityString(t.Identity), t.Phase, t.Reason))
	}
	msg := fmt.Sprintf(
		"canonicalizer-b was derived by the host and no independent fallback was available: tried %s; every other explorer shares the collator's adapter and model (%s / %s) or one already tried",
		strings.Join(tried, ", "), r.plan.Collator.Adapter, r.plan.Collator.Model)
	f, ok := errors.AsType[*fault.Fault](last)
	if !ok {
		return fault.Wrap(fault.Internal, msg, last)
	}
	return &fault.Fault{Code: f.Code, Halt: f.Halt, Rsn: f.Rsn, Signal: f.Signal, Msg: msg, Cause: last}
}

// setIndependence reclassifies the pair after slot b changed: by model, then lowered to shared_model when
// the pre-flights proved both resolve to one model.
func (r *runner) setIndependence() {
	a, b := r.canonicalizers[0].explorer, r.canonicalizers[1].explorer
	if a.Model == b.Model {
		r.res.CanonicalizerIndependence = IndependenceSharedModel
		emit(r.onEvent, "warn", "canonicalizer_shared_model", fmt.Sprintf(
			"both canonicalizers run model %q (%s and %s) after the substitution: a merge held by agreement between them is weaker evidence than one held across two different models",
			a.Model, a.Adapter, b.Adapter), map[string]any{
			"independence": IndependenceSharedModel, "model": a.Model, "adapterA": a.Adapter, "adapterB": b.Adapter,
		})
		return
	}
	r.res.CanonicalizerIndependence = IndependenceDistinct
	r.reconcileIndependence()
}

// newCanonicalizerCall builds the proposal call for canonicalizer c. primary marks slot a.
func (r *runner) newCanonicalizerCall(c canonicalizerIdentity, primary bool) (*canonicalizerCall, error) {
	a, ok := r.reg[c.explorer.Adapter]
	if !ok {
		return nil, fault.New(fault.Config, fmt.Sprintf("canonicalizer adapter %q not registered", c.explorer.Adapter))
	}
	return &canonicalizerCall{
		contract: r.spec.Canonicalizing, adapter: a, role: c.role, identity: c.explorer, ledgerRole: c.ledgerKey(),
		ids: r.ids, res: r.res, primary: primary,
	}, nil
}

// substitutingCall is canonicalizer-b of a host-derived pair. When the proposal call fails because the
// provider is unavailable, it replaces the seat through substituteSlotB and asks the substitute instead.
type substitutingCall struct {
	r    *runner
	call *canonicalizerCall
}

// Propose returns the current seat's proposal, substituting on unavailability until a seat answers or no
// candidate remains.
func (s *substitutingCall) Propose(ctx context.Context, noms []canon.Nomination) (canon.Proposal, error) {
	for {
		p, err := s.call.Propose(ctx, noms)
		if err == nil || !s.r.substitutable(err) {
			return p, err
		}
		next, serr := s.r.substituteSlotB(schema.PhaseCanonicalize, err)
		if serr != nil {
			return canon.Proposal{}, serr
		}
		s.markReplaced()
		call, cerr := s.r.newCanonicalizerCall(next, false)
		if cerr != nil {
			return canon.Proposal{}, cerr
		}
		s.call = call
	}
}

// markReplaced flags the current seat's latest call record as replaced, so the run's list of
// canonicalizers names only the identities that produced a proposal.
func (s *substitutingCall) markReplaced() {
	calls := s.r.res.CanonicalizerCalls
	for i := len(calls) - 1; i >= 0; i-- {
		if calls[i].Role == s.call.role && calls[i].Identity == s.call.identity.Identity() {
			calls[i].Replaced = true
			return
		}
	}
}
