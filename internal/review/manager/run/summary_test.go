package run

import (
	"strings"
	"testing"

	"github.com/Tim-Butterfield/aimesh/internal/review"
	"github.com/Tim-Butterfield/aimesh/internal/review/engine/adjudication"
	"github.com/Tim-Butterfield/modelcall"
)

// TestSummary_DisclosesLostSeatsBeforeNoFindings: a panel whose seats were lost to capacity must not
// read as a clean review, so the summary names the lost seats ahead of "No findings.".
func TestSummary_DisclosesLostSeatsBeforeNoFindings(t *testing.T) {
	partial := &PartialPanel{
		Configured: 2, Answered: 0, Note: PartialPanelNote,
		Lost: []LostSeat{
			{SeatID: "reviewer", Signal: string(modelcall.SignalQuotaExhausted)},
			{SeatID: "reviewer-2", Signal: string(modelcall.SignalTimeout)},
		},
	}
	got := summaryMarkdown(review.RunPlan{Mode: review.ModeReport}, adjudication.Result{}, Request{}, partial)
	i, j := strings.Index(got, "partial panel: 0 of 2"), strings.Index(got, "No findings.")
	if i < 0 || j < 0 || i > j {
		t.Fatalf("the lost seats must be disclosed before \"No findings.\":\n%s", got)
	}
	if full := summaryMarkdown(review.RunPlan{Mode: review.ModeReport}, adjudication.Result{}, Request{}, nil); strings.Contains(full, "partial panel") {
		t.Errorf("a full panel must carry no disclosure:\n%s", full)
	}
}

// TestSummary_PrintsTheHostAdjustedSeverity: the summary reports the severity the host settled on, as
// the projection and host-adjudication.json do, and the reviewer's where the host set none.
// MUTATION: print f.Severity.
func TestSummary_PrintsTheHostAdjustedSeverity(t *testing.T) {
	adj := adjudication.Result{
		Findings: []review.Finding{
			{ID: "f1", Kind: "fail", Severity: review.SeverityHigh, Title: "lowered", File: "a.go"},
			{ID: "f2", Kind: "fail", Severity: review.SeverityMedium, Title: "unadjusted", File: "b.go"},
		},
		Decisions: []review.Decision{
			{FindingID: "f1", Valid: true, State: review.StateReportedValid, SeverityAdjusted: review.SeverityLow},
			{FindingID: "f2", Valid: true, State: review.StateReportedValid},
		},
	}
	got := summaryMarkdown(review.RunPlan{Mode: review.ModeReport}, adj, Request{}, nil)
	if !strings.Contains(got, "**f1** [fail/low] lowered") {
		t.Errorf("the host-adjusted severity is not printed:\n%s", got)
	}
	if !strings.Contains(got, "**f2** [fail/medium] unadjusted") {
		t.Errorf("a finding the host did not adjust must keep the reviewer's severity:\n%s", got)
	}
}
