package run

import (
	"github.com/Tim-Butterfield/aimesh/internal/review"
	"github.com/Tim-Butterfield/modelcall"
)

// judged finishes a test fake's result the way a real adapter does: the fake's claim that served
// produced the output is judged by modelcall.Finish against the call. tier is the kind of claim in the
// wire vocabulary, mapped as identity.TierOf maps the other way: envelope (and the reserved trace) is
// proving evidence, cli_status a report, invocation_tag acceptance of the selector, self_report a
// self-report, none (or an empty served model) no evidence.
func judged(c modelcall.Call, res modelcall.Result, tier review.IdentityEvidence, served string) (modelcall.Result, error) {
	obs := modelcall.Observation{Source: "test fake"}
	switch tier {
	case review.EvidenceEnvelope, review.EvidenceTrace:
		obs.Evidence = modelcall.EvidenceProving
	case review.EvidenceCLIStatus:
		obs.Evidence = modelcall.EvidenceReported
	case review.EvidenceInvocationTag:
		obs.Evidence = modelcall.EvidenceAccepted
	case review.EvidenceSelfReport:
		obs.Evidence = modelcall.EvidenceSelfReport
	}
	if served != "" {
		obs.Candidates = []modelcall.Candidate{{Model: served}}
	}
	return modelcall.Finish(c, res, obs)
}
