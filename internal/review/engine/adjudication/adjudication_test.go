package adjudication

import (
	"strings"
	"testing"

	"github.com/Tim-Butterfield/aimesh/internal/review"
)

// Two findings at the same file and location merge into one, and a differently titled one is
// carried into the kept finding's detail rather than dropped.
func TestJudge_CarriesADistinctFindingAtTheSameLocation(t *testing.T) {
	res := Judge([]review.Finding{
		{ID: "F1", Title: "Mean skips the first sample", Detail: "Loop starts at 1.", Suggestion: "Start at 0.",
			Kind: review.KindFail, Severity: review.SeverityHigh, File: "stats.go", Location: "Mean"},
		{ID: "F2", Title: "Mean does not return 0 for an empty slice", Detail: "Divides by zero.",
			Suggestion: "Return 0 when len(xs) == 0.", Kind: review.KindFail, Severity: review.SeverityMedium,
			File: "stats.go", Location: "Mean"},
		{ID: "F3", Title: "mean  SKIPS the first sample", Detail: "Same defect, re-cased.",
			Kind: review.KindFail, Severity: review.SeverityHigh, File: "stats.go", Location: "Mean"},
	}, nil)
	if len(res.Findings) != 1 {
		t.Fatalf("findings = %d, want 1 (one fingerprint)", len(res.Findings))
	}
	f := res.Findings[0]
	if f.Title != "Mean skips the first sample" || f.Severity != review.SeverityHigh {
		t.Errorf("kept finding = %q/%s, want the first high-severity one", f.Title, f.Severity)
	}
	want := "Also reported at this location: Mean does not return 0 for an empty slice. Divides by zero. Suggested fix: Return 0 when len(xs) == 0."
	if !strings.Contains(f.Detail, want) {
		t.Errorf("detail must carry the distinct finding; got %q", f.Detail)
	}
	if strings.Count(f.Detail, alsoReported) != 1 {
		t.Errorf("a re-cased duplicate title must not be carried; got %q", f.Detail)
	}
}

// A same-titled, higher-severity report that replaces the kept finding keeps what the replaced one
// had carried: A(low) carries B, then A(high) arrives.
func TestJudge_ReplacementKeepsCarriedNotes(t *testing.T) {
	res := Judge([]review.Finding{
		{ID: "a", Title: "A", Detail: "a detail", Kind: review.KindFail, Severity: review.SeverityLow, File: "x.go", Anchor: "L3"},
		{ID: "b", Title: "B", Detail: "b detail", Suggestion: "fix b", Kind: review.KindFail, Severity: review.SeverityLow, File: "x.go", Anchor: "L3"},
		{ID: "c", Title: "A", Detail: "a again", Kind: review.KindFail, Severity: review.SeverityHigh, File: "x.go", Anchor: "L3"},
	}, nil)
	if len(res.Findings) != 1 {
		t.Fatalf("findings = %+v", res.Findings)
	}
	f := res.Findings[0]
	// B's suggestion is already the kept finding's own (suggestions are unioned), so the note omits it.
	if !strings.Contains(f.Detail, alsoReported+"B. b detail") || f.Suggestion != "fix b" || len(f.AlsoReported) != 1 {
		t.Errorf("B's carried note must survive the replacement; detail %q, alsoReported %v", f.Detail, f.AlsoReported)
	}
}

// A defect and a pass at one place keep the defect, whatever the severities, so the place is judged.
func TestJudge_ADefectOutranksAPass(t *testing.T) {
	res := Judge([]review.Finding{
		{ID: "p", Title: "F is fine", Kind: review.KindPass, Severity: review.SeverityHigh, File: "x.go", Anchor: "L3"},
		{ID: "f", Title: "F leaks", Kind: review.KindFail, Severity: review.SeverityLow, File: "x.go", Anchor: "L3"},
	}, nil)
	if len(res.Findings) != 1 || res.Findings[0].Kind != review.KindFail || res.Decisions[0].State == review.StateSkipped {
		t.Errorf("the defect must be kept and actionable: %+v %+v", res.Findings, res.Decisions)
	}
}

// A title that is a prefix of one already carried is a different title and is carried too.
func TestJudge_ATitlePrefixIsNotAlreadyCarried(t *testing.T) {
	res := Judge([]review.Finding{
		{ID: "a", Title: "A", Kind: review.KindFail, Severity: review.SeverityHigh, File: "x.go", Anchor: "L3"},
		{ID: "b", Title: "Missing lock in cache", Detail: "cache", Kind: review.KindFail, Severity: review.SeverityLow, File: "x.go", Anchor: "L3"},
		{ID: "c", Title: "Missing lock", Detail: "other lock", Kind: review.KindFail, Severity: review.SeverityLow, File: "x.go", Anchor: "L3"},
	}, nil)
	f := res.Findings[0]
	if len(f.AlsoReported) != 2 || !strings.Contains(f.Detail, alsoReported+"Missing lock. other lock") {
		t.Errorf("both titles must be carried; alsoReported %v, detail %q", f.AlsoReported, f.Detail)
	}
}

// When the later finding has the higher severity it is kept, and the earlier one is carried.
func TestJudge_CarriesTheLowerSeverityFinding(t *testing.T) {
	res := Judge([]review.Finding{
		{ID: "a", Title: "Style nit", Kind: review.KindFail, Severity: review.SeverityLow, File: "x.go", Location: "3", Anchor: "L3"},
		{ID: "b", Title: "Nil dereference", Kind: review.KindFail, Severity: review.SeverityHigh, File: "x.go", Location: "2-5", Anchor: "L3"},
	}, nil)
	if len(res.Findings) != 1 || res.Findings[0].Title != "Nil dereference" {
		t.Fatalf("findings = %+v", res.Findings)
	}
	if !strings.Contains(res.Findings[0].Detail, alsoReported+"Style nit") {
		t.Errorf("detail = %q, want the low-severity finding carried", res.Findings[0].Detail)
	}
}
