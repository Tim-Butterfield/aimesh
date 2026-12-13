package cli

import (
	"bytes"
	"strings"
	"testing"

	"github.com/Tim-Butterfield/aimesh/internal/explore/canon"
	"github.com/Tim-Butterfield/aimesh/internal/explore/govern"
	"github.com/Tim-Butterfield/aimesh/internal/explore/mode"
	"github.com/Tim-Butterfield/aimesh/internal/explore/pipeline"
)

// A conditional ranking is printed under a CONDITIONAL RANKING heading that names each contested mapping,
// never under the definitive "Ranked" heading; an uncontested one keeps that heading.
func TestPrintShortlistOutput_ConditionalRanking(t *testing.T) {
	out := mode.ShortlistOutput{
		Decision: "d", QuorumMet: true,
		Ranked: []mode.ShortlistEntry{{Rank: 1, Name: "Postgres", Claim: govern.Claim{Label: govern.LabelWithheldConditionalRanking}}},
		Conditional: &govern.ConditionalRanking{
			ContestedMappings: []canon.ContestedMapping{{
				HeldCanonicalIDs: []string{"c2"}, Direction: canon.DirectionAlternativeSeparates, Reason: "MySQL may be two options",
			}},
			ContestedCanonicalIDs: []string{"c2"},
			Note:                  "CONDITIONAL RANKING: 1 contested mapping(s) in the candidate universe (c2)",
		},
	}
	var b bytes.Buffer
	printShortlistOutput(&b, pipeline.Result{}, out)
	got := b.String()
	for _, want := range []string{"CONDITIONAL RANKING (host tally", "contested: c2", "MySQL may be two options", "WITHHELD (withheld_conditional_ranking)"} {
		if !strings.Contains(got, want) {
			t.Errorf("output lacks %q:\n%s", want, got)
		}
	}
	if strings.Contains(got, "\nRanked (host tally") {
		t.Errorf("a conditional ranking must not print the definitive heading:\n%s", got)
	}

	out.Conditional = nil
	out.Ranked[0].Claim.Label = govern.LabelRanked
	b.Reset()
	printShortlistOutput(&b, pipeline.Result{}, out)
	if got := b.String(); !strings.Contains(got, "\nRanked (host tally") || strings.Contains(got, "CONDITIONAL") {
		t.Errorf("an uncontested ranking keeps the definitive heading:\n%s", got)
	}
}
