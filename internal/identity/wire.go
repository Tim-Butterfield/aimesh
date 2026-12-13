// Package identity is aimesh's model-identity policy and wire vocabulary. It turns a seat's configured
// model into the modelcall match constraint a call is judged under, and maps the judged
// modelcall.Identity onto the evidence tiers and verification statuses aimesh records in its audit
// files, projections and published schemas.
//
// The policy (Constraint) is the application's default seat policy, not library taxonomy: modelcall
// itself only knows exact names and selectors with an optional Accept predicate.
package identity

import (
	"strings"

	"github.com/Tim-Butterfield/modelcall"
	"github.com/Tim-Butterfield/modelcall/httpapi"
	"github.com/Tim-Butterfield/modelcall/shell"
)

// Tier is the identity-evidence tier recorded per call (the `identityEvidence` wire field).
type Tier string

// Evidence tiers, as written to the audit record. trace is part of the published vocabulary but no
// built-in adapter produces it.
const (
	TierEnvelope      Tier = "envelope"       // proving evidence: a channel shown to reflect the producing model
	TierTrace         Tier = "trace"          // reserved: a deterministic trace line
	TierCLIStatus     Tier = "cli_status"     // a non-proving executor or service report
	TierInvocationTag Tier = "invocation_tag" // the executor accepted our selector and reported nothing else
	TierSelfReport    Tier = "self_report"    // the model named itself
	TierNone          Tier = "none"           // no usable evidence
)

// Verification statuses, as written to the audit record (the `verificationStatus` wire field). Only
// verified is a clean identity; every other status is shown as a caveat. mismatch is recorded on a
// call that halted with a proven mismatch; unverified is set by non-identity halts.
const (
	StatusVerified     = "verified"
	StatusSelfReported = "self_reported"
	StatusUnknown      = "unknown"
	StatusMismatch     = "mismatch"
	StatusUnverified   = "unverified"
	StatusObserved     = "observed"
	StatusAmbiguous    = "ambiguous"
	StatusAccepted     = "accepted"
	StatusReported     = "reported"
)

// TierOf maps a modelcall evidence kind onto the wire tier.
func TierOf(e modelcall.Evidence) Tier {
	switch e {
	case modelcall.EvidenceProving:
		return TierEnvelope
	case modelcall.EvidenceReported:
		return TierCLIStatus
	case modelcall.EvidenceAccepted:
		return TierInvocationTag
	case modelcall.EvidenceSelfReport:
		return TierSelfReport
	default:
		return TierNone
	}
}

// AdapterTier returns the evidence tier a built-in adapter's recipe declares, a shell recipe or a
// hosted-API recipe, as every surface reports it (identityEvidenceCapability). ok is false for any
// other name, such as a user-defined ACP instance (see TierACP).
func AdapterTier(name string) (Tier, bool) {
	if r, known := shell.Recipes()[name]; known {
		return TierOf(r.Evidence), true
	}
	if r, known := httpapi.Recipes()[name]; known {
		return TierOf(r.Evidence), true
	}
	return "", false
}

// TierACP is the tier an ACP-client adapter records when it selects the requested model: the agent
// accepted the selection.
const TierACP = TierInvocationTag

// StatusOf maps a judged identity onto the wire status. A self-report is labelled self_reported only
// when it agrees with what was requested (the call's constraint, or an exact comparison under the
// adapter's normalization against the requested or invoked name), and unknown otherwise, because a
// self-report naming another model is inherently uncertain. adapter selects the normalization.
func StatusOf(id modelcall.Identity, c modelcall.Call, adapter string) string {
	switch id.Status() {
	case modelcall.StatusVerified:
		return StatusVerified
	case modelcall.StatusObserved:
		return StatusObserved
	case modelcall.StatusAmbiguous:
		return StatusAmbiguous
	case modelcall.StatusAccepted:
		return StatusAccepted
	case modelcall.StatusReported:
		return StatusReported
	case modelcall.StatusMismatch:
		return StatusMismatch
	case modelcall.StatusSelfReported:
		if selfReportAgrees(id, c, adapter) {
			return StatusSelfReported
		}
		return StatusUnknown
	default:
		return StatusUnknown
	}
}

// selfReportAgrees reports whether a self-reported served model agrees with the request: the call's
// Accept takes it, or it equals the requested or invoked name under the adapter's normalization. A
// selector with no Accept agrees with nothing.
func selfReportAgrees(id modelcall.Identity, c modelcall.Call, adapter string) bool {
	served := id.Served()
	if strings.TrimSpace(served) == "" {
		return false
	}
	if c.Match == modelcall.MatchSelector {
		if c.Accept == nil {
			return false // nothing to agree with
		}
		if acceptSafe(c.Accept, served) {
			return true
		}
	}
	norm := Normalizer(adapter)
	s := norm(served)
	if s == "" {
		return false
	}
	return s == norm(id.Requested()) || s == norm(id.Invoked())
}

// acceptSafe runs accept, treating a panic as a refusal.
func acceptSafe(accept func(string) bool, served string) (ok bool) {
	defer func() {
		if recover() != nil {
			ok = false
		}
	}()
	return accept(served)
}

// Normalizer returns the comparison form for an adapter's model names: its recipe's normalization when
// it declares one, then trimmed and lower-cased.
func Normalizer(adapter string) func(string) string {
	var recipe func(string) string
	if r, ok := shell.Recipes()[adapter]; ok {
		recipe = r.Normalize
	}
	return func(s string) string {
		s = strings.TrimSpace(s)
		if recipe != nil {
			s = recipe(s)
		}
		return strings.ToLower(strings.TrimSpace(s))
	}
}

// Caveat reports whether a wire status is shown as a caveat: everything except verified.
func Caveat(status string) bool { return status != StatusVerified }
