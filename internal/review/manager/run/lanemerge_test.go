package run

import (
	"slices"
	"testing"

	"github.com/Tim-Butterfield/aimesh/internal/review"
	"github.com/Tim-Butterfield/aimesh/internal/review/engine/adjudication"
)

func oneResult(f review.Finding, d review.Decision) adjudication.Result {
	return adjudication.Result{Findings: []review.Finding{f}, Decisions: []review.Decision{d}}
}

// An agreeing cross-check finding at a decided place carries its title and raises the place's
// severity to the higher of the two.
func TestMergeAdjResults_AgreementCarriesAndKeepsTheHigherSeverity(t *testing.T) {
	base := oneResult(
		review.Finding{ID: "a", Title: "A", Kind: review.KindFail, Severity: review.SeverityLow, File: "x.go", Anchor: "L3"},
		review.Decision{FindingID: "a", Valid: true, SeverityAdjusted: review.SeverityLow})
	add := oneResult(
		review.Finding{ID: "b", Title: "B", Kind: review.KindFail, Severity: review.SeverityHigh, File: "x.go", Anchor: "L3"},
		review.Decision{FindingID: "b", Valid: true, SeverityAdjusted: review.SeverityHigh})
	out := mergeAdjResults(base, add)
	if len(out.Findings) != 1 {
		t.Fatalf("findings = %+v", out.Findings)
	}
	if out.Findings[0].Severity != review.SeverityHigh || out.Decisions[0].SeverityAdjusted != review.SeverityHigh {
		t.Errorf("severity = %s / %s, want high", out.Findings[0].Severity, out.Decisions[0].SeverityAdjusted)
	}
	if !slices.Equal(out.Findings[0].AlsoReported, []string{"B"}) {
		t.Errorf("alsoReported = %v", out.Findings[0].AlsoReported)
	}
}

// A defect a later lane reports where an earlier lane only passed takes the place and its decision.
func TestMergeAdjResults_ADefectReplacesAPass(t *testing.T) {
	base := oneResult(
		review.Finding{ID: "a", Title: "fine", Kind: review.KindPass, Severity: review.SeverityInfo, File: "x.go", Anchor: "L3"},
		review.Decision{FindingID: "a", Valid: true, State: review.StateSkipped})
	add := oneResult(
		review.Finding{ID: "b", Title: "leak", Kind: review.KindFail, Severity: review.SeverityLow, File: "x.go", Anchor: "L3"},
		review.Decision{FindingID: "b", Valid: true})
	out := mergeAdjResults(base, add)
	if len(out.Findings) != 1 || out.Findings[0].Kind != review.KindFail || out.Decisions[0].State == review.StateSkipped {
		t.Errorf("the defect must take the place: %+v %+v", out.Findings, out.Decisions)
	}
	if out.Decisions[0].FindingID != out.Findings[0].ID {
		t.Errorf("decision %q must name the kept finding %q", out.Decisions[0].FindingID, out.Findings[0].ID)
	}
}

// A report-only finding that agrees lists its own title and the titles it had merged, prefixed.
func TestAppendReportOnly_ListsMergedTitles(t *testing.T) {
	base := oneResult(
		review.Finding{ID: "a", Title: "A", Kind: review.KindFail, Severity: review.SeverityLow, File: "x.go", Anchor: "L3"},
		review.Decision{FindingID: "a", Valid: true})
	add := oneResult(
		review.Finding{ID: "v", Title: "A", AlsoReported: []string{"B"}, Kind: review.KindFail, Severity: review.SeverityLow, File: "x.go", Anchor: "L3"},
		review.Decision{FindingID: "v", Valid: true})
	out := appendReportOnly(base, add)
	if len(out.Findings) != 1 || !slices.Equal(out.Findings[0].AlsoReported, []string{"(report-only) B"}) {
		t.Errorf("got %+v", out.Findings)
	}
}

// A disagreement record shares its fingerprint with the decision it disputes, so a later merge must
// still resolve the place to the decision: an agreeing lane raises its severity instead of being
// read as another disagreement.
func TestMergeAdjResults_ALaterLaneResolvesToTheDecisionNotTheDisagreement(t *testing.T) {
	place := func(id string, sev review.Severity) review.Finding {
		return review.Finding{ID: id, Title: id, Kind: review.KindFail, Severity: sev, File: "x.go", Anchor: "L3"}
	}
	base := oneResult(place("a", review.SeverityLow), review.Decision{FindingID: "a", Valid: true, SeverityAdjusted: review.SeverityLow})
	base = mergeAdjResults(base, oneResult(place("b", review.SeverityLow), review.Decision{FindingID: "b", Valid: false}))
	if len(base.Findings) != 2 {
		t.Fatalf("the disagreeing lane must add one disagreement record: %+v", base.Findings)
	}
	out := mergeAdjResults(base, oneResult(place("c", review.SeverityHigh), review.Decision{FindingID: "c", Valid: true, SeverityAdjusted: review.SeverityHigh}))
	if len(out.Findings) != 2 {
		t.Fatalf("an agreeing lane was read as a second disagreement: %+v", out.Findings)
	}
	if out.Findings[0].Severity != review.SeverityHigh || out.Decisions[0].SeverityAdjusted != review.SeverityHigh {
		t.Errorf("the decision's severity = %s / %s, want high", out.Findings[0].Severity, out.Decisions[0].SeverityAdjusted)
	}

	// carryApplied resolves the place to the decision too, so an already-addressed finding is promoted.
	last := oneResult(place("a", review.SeverityLow), review.Decision{FindingID: "a", Valid: true, State: review.StateAlreadyAddr})
	last = mergeAdjResults(last, oneResult(place("b", review.SeverityLow), review.Decision{FindingID: "b", Valid: false}))
	got := carryApplied(last, oneResult(place("p", review.SeverityLow), review.Decision{FindingID: "p", Valid: true, State: review.StateApplied}))
	if got.Decisions[0].State != review.StateApplied {
		t.Errorf("state = %s, want %s: the applied finding resolved to the disagreement record", got.Decisions[0].State, review.StateApplied)
	}
}
