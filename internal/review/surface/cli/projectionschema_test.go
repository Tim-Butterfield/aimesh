package cli

import (
	"encoding/json"
	"path/filepath"
	"testing"

	"github.com/Tim-Butterfield/aimesh/internal/fault"
	"github.com/Tim-Butterfield/aimesh/internal/jsonschema"
	"github.com/Tim-Butterfield/aimesh/internal/review"
	"github.com/Tim-Butterfield/aimesh/internal/review/engine/runview"
	runmgr "github.com/Tim-Butterfield/aimesh/internal/review/manager/run"
)

// A real review's JSON projection validates against docs/schema/review-projection.schema.json. A dry
// run's projection lacks findings and qualifiers, so it would exercise little of a schema that forbids
// additional properties.
func TestCLIJSON_ARealRunValidatesAgainstItsPublishedSchema(t *testing.T) {
	hermeticReview(t, "valid")
	root := repoRootFromPackage(t)
	sch, cerr := jsonschema.CompileFile(filepath.Join(root, "docs", "schema", "review-projection.schema.json"))
	if cerr != nil {
		t.Fatalf("compile review-projection.schema.json: %v", cerr)
	}
	code, out, errs := run(t, "review", "--report", "--json", "--profile", "fake-smoke", jsonWorkspace(t))
	if code != int(fault.OK) {
		t.Fatalf("exit=%d stderr=%s", code, errs)
	}
	if verr := sch.ValidateJSON([]byte(out)); verr != nil {
		t.Fatalf("a REAL run's projection does not validate against docs/schema/review-projection.schema.json: %v\n%s", verr, out)
	}
	// The run must produce findings, or the test would pass over an empty result.
	var view runview.View
	if err := json.Unmarshal([]byte(out), &view); err != nil {
		t.Fatalf("stdout is not the projection: %v", err)
	}
	if len(view.Findings) == 0 {
		t.Fatal("the run projected no findings, so this validated almost none of the schema")
	}
}

// A projection assembled with every optional block validates. A single-seat fake run cannot produce
// dissent, shared models, capacity loss, narrowed scope or verification.
func TestProjectionSchema_CoversEveryOptionalBlock(t *testing.T) {
	root := repoRootFromPackage(t)
	sch, cerr := jsonschema.CompileFile(filepath.Join(root, "docs", "schema", "review-projection.schema.json"))
	if cerr != nil {
		t.Fatalf("compile review-projection.schema.json: %v", cerr)
	}
	applyable := false
	view := runview.View{
		SchemaVersion: runview.SchemaVersion,
		Status:        "stable",
		Mode:          "apply",
		RequestedMode: "apply",
		RunID:         "20260101T000000-1",
		Outcome:       string(review.OutcomePartialRefusal),
		Refusals:      []runview.Refusal{{Fingerprint: "sha1:deadbeef", File: ".env", Reason: "protected_path"}},
		Findings: []runview.Finding{{
			ID: "f1", Fingerprint: "sha1:abc", Severity: "high", Kind: "fail",
			File: "a.go", Location: "12", Summary: "a finding carrying every qualifier",
			Disposition: string(review.StateReportedValid), Sources: []string{"reviewer"},
			Applyable: &applyable, ApplyRefusalReason: "authority_only",
			SupportingSeats:       []review.SeatRef{{SeatID: "reviewer", Adapter: "a", Model: "m1", IdentityTier: "verified"}},
			AgreementCount:        1,
			DistinctModels:        1,
			AgreementIndependence: runmgr.IndependenceSharedModel,
			DissentingSeats:       []string{"reviewer-2", "reviewer-3"},
			Consensus:             runmgr.ConsensusContested,
			Grounding: &review.CitationGrounding{
				File: "a.go", Location: "12", Status: runmgr.GroundedLineOutOfRange,
				Detail: "the cited line is past the end of the file", LineCount: 4,
			},
		}},
		IdentityCaveats: []runview.IdentityCaveat{},
		Withheld:        []runview.Withheld{},
		Authority:       []review.AuthorityInclusion{},
		Panel:           []runview.PanelSeat{{SeatID: "reviewer", Index: 1, Adapter: "a", Model: "m1", Status: "completed", Rounds: 1, Findings: 1}},
		Selection:       &review.ApplySelection{Requested: []string{"sha1:abc"}, Matched: []string{"sha1:abc"}, Unmatched: []string{}},
		Grounding: &review.GroundingSummary{
			Root: "/w", Checked: 1, Grounded: 0, Unresolved: 1, NoCitation: 0,
			ByStatus: map[string]int{runmgr.GroundedLineOutOfRange: 1}, Note: runmgr.GroundingNote,
		},
		Composition: &review.PanelComposition{
			Seats:          []review.SeatComposition{{SeatID: "reviewer", Index: 1, Adapter: "a", Model: "m1", Effort: "high"}},
			DistinctModels: 1, Independence: runmgr.IndependenceSharedModel, Note: runmgr.CompositionNote,
		},
		Dissent: &review.DissentSummary{Panelled: 1, Unanimous: 0, Majority: 0, Contested: 1, Note: runmgr.DissentNote},
		PartialPanel: &runmgr.PartialPanel{
			Configured: 3, Answered: 2,
			Lost: []runmgr.LostSeat{{SeatID: "reviewer-3", Adapter: "b", Model: "m2", Signal: "quota_exhausted", Detail: "out of quota", Cycle: 1}},
			Note: runmgr.PartialPanelNote,
		},
		Scope: &runmgr.ScopeSummary{
			Selected: 1, Available: 9, Paths: []string{"a.go"}, ChangedSince: "2h", VCSRef: "HEAD",
			Files: []string{"a.go"}, Note: runmgr.ScopeNote,
		},
		Verification: &review.VerificationReport{
			Root: "/copy", Commands: []string{"go test ./..."},
			Before: []review.VerificationResult{{Command: "go test ./...", OK: false, ExitCode: 1, DurationMs: 10, Output: "FAIL"}},
			After:  []review.VerificationResult{{Command: "go test ./...", OK: false, ExitCode: 1, TimedOut: true, Unstartable: "", DurationMs: 20, Output: "FAIL"}},
			Delta:  runmgr.DeltaNotComparable, Note: runmgr.VerificationNote,
		},
		Counts: runview.Counts{
			Findings: 1, BySeverity: map[string]int{"high": 1}, ByDisposition: map[string]int{"reported_valid": 1},
			IdentityCaveats: 0, Withheld: 0, PanelSeats: 3, PanelSeatsCompleted: 2, Applied: 0, Refused: 1,
		},
	}
	payload, err := json.Marshal(view)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	if verr := sch.ValidateJSON(payload); verr != nil {
		t.Fatalf("a projection carrying every optional block does not validate: %v\n%s", verr, payload)
	}
}
