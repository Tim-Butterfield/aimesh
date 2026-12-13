package mode

import (
	"strings"
	"testing"

	"github.com/Tim-Butterfield/aimesh/internal/explore/canon"
	"github.com/Tim-Butterfield/aimesh/internal/explore/govern"
)

// A conditional ranking carries the condition into the output and its summary, and the output refuses a
// definitive label on any of its entries.
func TestShortlistOutput_ConditionalRanking(t *testing.T) {
	cond := &govern.ConditionalRanking{
		ContestedMappings:     []canon.ContestedMapping{{HeldCanonicalIDs: []string{"c2"}}},
		ContestedCanonicalIDs: []string{"c2"},
		Note:                  "CONDITIONAL RANKING",
	}
	entry := func(label govern.Label) ShortlistEntry {
		return ShortlistEntry{Rank: 1, CanonicalID: "c0", Claim: govern.Claim{Label: label}}
	}

	out := ShortlistOutput{Decision: "d", Conditional: cond, Ranked: []ShortlistEntry{entry(govern.LabelWithheldConditionalRanking)}}
	if err := out.Validate(); err != nil {
		t.Fatalf("a conditional ranking with withheld labels is valid: %v", err)
	}
	if s := out.Summary(); !strings.Contains(s, "CONDITIONALLY ranked (1 contested mapping(s))") || !strings.Contains(s, "0 definitive, 1 WITHHELD") {
		t.Errorf("the summary must state the ranking is conditional: %q", s)
	}

	out.Ranked = []ShortlistEntry{entry(govern.LabelRanked)}
	if err := out.Validate(); err == nil {
		t.Error("a definitive `ranked` label inside a conditional ranking must be refused")
	}

	out.Conditional = nil
	if err := out.Validate(); err != nil {
		t.Errorf("an uncontested ranking with a definitive label is valid: %v", err)
	}
	if s := out.Summary(); strings.Contains(s, "CONDITIONAL") {
		t.Errorf("an uncontested summary must not read as conditional: %q", s)
	}
}

// An empty shortlist is a valid result only when no ballot placed any candidate; with a placed
// candidate left out, or with no candidate at all, the output is refused.
func TestShortlistOutput_EmptyShortlistOnlyWithoutPlacement(t *testing.T) {
	out := ShortlistOutput{Decision: "d", Rejects: []ShortlistReject{{CanonicalID: "c0"}, {CanonicalID: "c1"}}}
	if err := out.Validate(); err != nil {
		t.Errorf("an empty shortlist over unplaced candidates is valid: %v", err)
	}
	out.Rejects[1].Support = 1
	if err := out.Validate(); err == nil {
		t.Error("an empty shortlist with a placed candidate rejected must be refused")
	}
	if err := (ShortlistOutput{Decision: "d"}).Validate(); err == nil {
		t.Error("an output with no candidate at all must be refused")
	}
}

// CollateGoverned passes the tally's condition through to the output.
func TestShortlistCollateGoverned_CarriesTheCondition(t *testing.T) {
	cond := &govern.ConditionalRanking{ContestedCanonicalIDs: []string{"c2"}, Note: "n"}
	claim := govern.Claim{Label: govern.LabelWithheldConditionalRanking}
	dec := &govern.Decision{
		Rendering:   "r",
		Conditional: cond,
		Entries:     []govern.DecisionEntry{{Rank: 1, CanonicalID: "c0", Shortlisted: true, Claim: &claim}},
	}
	got, err := shortlistCollator{}.CollateGoverned(CollateInput{Decision: dec})
	if err != nil {
		t.Fatalf("collate: %v", err)
	}
	if out := got.(ShortlistOutput); out.Conditional != cond {
		t.Errorf("the output must carry the decision's condition: %+v", out.Conditional)
	}
}
