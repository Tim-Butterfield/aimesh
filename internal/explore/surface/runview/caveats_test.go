package runview

import (
	"testing"

	"github.com/Tim-Butterfield/aimesh/internal/explore/canon"
	"github.com/Tim-Butterfield/aimesh/internal/explore/pipeline"
	"github.com/Tim-Butterfield/aimesh/internal/explore/round"
	"github.com/Tim-Butterfield/aimesh/internal/explore/schema"
)

// Both canonicalizers of a dual pair are judged: an unverified second canonicalizer is listed even when
// the first is verified.
func TestIdentityCaveats_ListsEveryCanonicalizer(t *testing.T) {
	out := pipeline.Result{
		CanonicalizerStatus: schema.IdentityVerified,
		CanonicalizerCalls: []pipeline.CanonicalizerRecord{
			{Role: "canonicalizer-a", Identity: schema.ExplorerIdentity{Adapter: "a", Model: "m-a"}, Status: schema.IdentityVerified},
			{Role: "canonicalizer-b", Identity: schema.ExplorerIdentity{Adapter: "b", Model: "m-b"}, Status: schema.IdentitySelfReported, Caveat: "self-reported"},
		},
	}
	got := IdentityCaveats(out)
	if len(got) != 1 {
		t.Fatalf("caveats = %+v, want exactly the second canonicalizer", got)
	}
	if c := got[0]; c.Role != "canonicalizer" || c.Adapter != "b" || c.Model != "m-b" || c.Status != string(schema.IdentitySelfReported) {
		t.Errorf("caveat = %+v", c)
	}
}

// A seat verified in the blind round but weak in its confirmation reply or a later round is listed for
// those calls, each named, so the protocol view never reports every seat verified when one call was not.
func TestIdentityCaveats_ListsConfirmationAndLaterRounds(t *testing.T) {
	id := schema.ExplorerIdentity{Adapter: "x", Model: "m-x", Effort: "high"}
	blind := schema.Envelope{Identity: id, IdentityStatus: schema.IdentityVerified}
	later := schema.Envelope{Identity: id, IdentityStatus: schema.IdentityUnknown, IdentityCaveat: "identity unknown"}
	out := pipeline.Result{
		Envelopes: []schema.Envelope{blind},
		Rounds: []round.Round{
			round.NewRound(1, true, "h1", []schema.Envelope{blind}, nil),
			round.NewRound(2, false, "h2", []schema.Envelope{later}, nil),
		},
		Confirmation: &canon.Confirmation{IdentityCaveats: []canon.ReplyIdentity{
			{Explorer: id, IdentityStatus: schema.IdentitySelfReported, Caveat: "self-reported"},
		}},
	}
	got := IdentityCaveats(out)
	if len(got) != 2 {
		t.Fatalf("caveats = %+v, want the confirmation reply and round 2", got)
	}
	var confirm, round2 bool
	for _, c := range got {
		confirm = confirm || (c.Phase == schema.PhaseConfirm && c.Status == string(schema.IdentitySelfReported))
		round2 = round2 || (c.Round == 2 && c.Status == string(schema.IdentityUnknown))
	}
	if !confirm || !round2 {
		t.Errorf("caveats = %+v, want one for the confirm phase and one for round 2", got)
	}
}

// The executed canonicalizers are the calls that proposed: a replaced call gives way to its substitute.
func TestProposingCanonicalizers(t *testing.T) {
	if got := ProposingCanonicalizers(pipeline.Result{}); got != nil {
		t.Errorf("a run without canonicalization names none: %+v", got)
	}
	out := pipeline.Result{CanonicalizerCalls: []pipeline.CanonicalizerRecord{
		{Role: "canonicalizer-a", Identity: schema.ExplorerIdentity{Adapter: "a", Model: "m-a"}},
		{Role: "canonicalizer-b", Identity: schema.ExplorerIdentity{Adapter: "b", Model: "m-b"}, Replaced: true},
		{Role: "canonicalizer-b", Identity: schema.ExplorerIdentity{Adapter: "c", Model: "m-c"}},
	}}
	got := ProposingCanonicalizers(out)
	if len(got) != 2 || got[0]["model"] != "m-a" || got[1]["model"] != "m-c" {
		t.Errorf("proposing canonicalizers = %+v, want m-a then the substitute m-c", got)
	}
}

// A substituted canonicalizer-b is reported with the original identity, the reason, every candidate passed
// over and the substitute; a run without one reports nothing.
func TestCanonicalizerSubstitutions(t *testing.T) {
	if got := CanonicalizerSubstitutions(pipeline.Result{}); got != nil {
		t.Errorf("a run without a substitution reports none: %+v", got)
	}
	out := pipeline.Result{CanonicalizerSubstitutions: []pipeline.CanonicalizerSubstitution{{
		Role: "canonicalizer-b", Phase: schema.PhaseCanonicalize, Reason: pipeline.UnavailableQuota, Detail: "HTTP 402",
		Original:   schema.ExplorerIdentity{Adapter: "a", Model: "m-a"},
		PassedOver: []pipeline.CanonicalizerAttempt{{Identity: schema.ExplorerIdentity{Adapter: "b", Model: "m-b"}, Phase: schema.PhasePreflight, Reason: pipeline.UnavailableModel}},
		Substitute: schema.ExplorerIdentity{Adapter: "c", Model: "m-c"},
	}}}
	got := CanonicalizerSubstitutions(out)
	if len(got) != 1 {
		t.Fatalf("substitutions = %+v, want one", got)
	}
	s := got[0]
	if s["reason"] != pipeline.UnavailableQuota || s["original"].(map[string]any)["model"] != "m-a" ||
		s["substitute"].(map[string]any)["model"] != "m-c" || len(s["passedOver"].([]map[string]any)) != 1 {
		t.Errorf("substitution = %+v", s)
	}
}
