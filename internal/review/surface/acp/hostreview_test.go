package acp

import (
	"context"
	"testing"

	"github.com/Tim-Butterfield/aimesh/internal/review"
	"github.com/Tim-Butterfield/aimesh/internal/review/manager/run"
)

// hostReviewRecorder records whether a turn reached the manager, and with what.
type hostReviewRecorder struct {
	runs, remediations int
	last               run.Request
	source             string
}

func (r *hostReviewRecorder) setWorkspace(ws string) { r.source = ws }

func (r *hostReviewRecorder) RunContext(_ context.Context, req run.Request) (review.RunOutcome, error) {
	r.runs++
	r.last = req
	return review.RunOutcome{Status: "stable", Mode: req.Mode, RunDir: "/tmp/run-x"}, nil
}

func (r *hostReviewRecorder) ReadDecisionSetFor(_, handle string) (*run.StoredDecisionSet, string, error) {
	return stubDecisionSet(handle, r.source), "/artifacts/run", nil
}

func (r *hostReviewRecorder) Remediate(_ context.Context, req run.RemediateRequest) (run.RemediateOutcome, error) {
	r.remediations++
	return run.RemediateOutcome{RunID: "run-remediate", RunDir: "/tmp/run-remediate", Mode: req.Mode}, nil
}

// _meta.reviewmesh.includeHostReview on a report turn reaches the engine, as the CLI's
// --include-host-review does; absent, the run carries no host self-review.
func TestIncludeHostReview_ReportTurnCarriesItToTheEngine(t *testing.T) {
	for _, tc := range []struct {
		name string
		line string
		want bool
	}{
		{"set", `{"jsonrpc":"2.0","id":1,"method":"review","params":{"workspace":"/ws","mode":"report","_meta":{"reviewmesh":{"includeHostReview":true}}}}`, true},
		{"absent", `{"jsonrpc":"2.0","id":1,"method":"review","params":{"workspace":"/ws","mode":"report"}}`, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rec := &hostReviewRecorder{}
			r := serve(t, rec, tc.line)
			if res := result(t, r[0]); res["mode"] != "report" {
				t.Fatalf("mode = %v, want report", res["mode"])
			}
			if rec.runs != 1 {
				t.Fatalf("runs = %d, want 1", rec.runs)
			}
			if rec.last.IncludeHostReview != tc.want {
				t.Fatalf("run.Request.IncludeHostReview = %v, want %v", rec.last.IncludeHostReview, tc.want)
			}
		})
	}
}

// A turn that requests patch or apply is refused with the engine's reason before any work, including
// a fromRun turn and an apply turn the host's capability degrades; the refusal is keyed on the requested
// mode, as the CLI's is.
func TestIncludeHostReview_WriteTurnsAreRefused(t *testing.T) {
	meta := `"_meta":{"reviewmesh":{"includeHostReview":true}}`
	cases := []struct {
		name    string
		caps    review.SurfaceCaps
		degrade bool
		line    string
	}{
		{"patch", review.SurfaceCaps{FileRead: true, FileWrite: true}, true,
			`{"jsonrpc":"2.0","id":1,"method":"review","params":{"workspace":"/ws","mode":"patch",` + meta + `}}`},
		{"patch fromRun", review.SurfaceCaps{FileRead: true, FileWrite: true}, true,
			`{"jsonrpc":"2.0","id":1,"method":"review","params":{"workspace":"/ws","mode":"patch","fromRun":"/runs/prior",` + meta + `}}`},
		{"apply fromRun", review.SurfaceCaps{FileRead: true, FileWrite: true}, true,
			`{"jsonrpc":"2.0","id":1,"method":"review","params":{"workspace":"/ws","mode":"apply","fromRun":"/runs/prior",` + meta + `}}`},
		{"apply degraded to patch", review.SurfaceCaps{FileRead: true}, true,
			`{"jsonrpc":"2.0","id":1,"method":"review","params":{"workspace":"/ws","mode":"apply",` + meta + `}}`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			rec := &hostReviewRecorder{}
			r := serveCaps(t, rec, tc.caps, tc.degrade, tc.line)
			wantInvalidParams(t, r[0], "includeHostReview")
			data, _ := rpcErr(t, r[0])["data"].(map[string]any)
			if data["reasonCode"] != run.ReasonHostSelfReviewModeInvalid {
				t.Fatalf("reasonCode = %v, want %s", data["reasonCode"], run.ReasonHostSelfReviewModeInvalid)
			}
			if rec.runs != 0 || rec.remediations != 0 {
				t.Fatalf("a refused turn reached the manager: runs %d, remediations %d", rec.runs, rec.remediations)
			}
		})
	}
}

// session/prompt follows the same rule: a report turn carries the pass, a patch turn is refused.
func TestIncludeHostReview_SessionPrompt(t *testing.T) {
	prompt := func(id int, mode string) string {
		return `{"jsonrpc":"2.0","id":` + itoa(id) + `,"method":"session/prompt","params":{"sessionId":"s-0001","workspace":"/ws","mode":"` + mode +
			`","_meta":{"reviewmesh":{"includeHostReview":true}}}}`
	}
	rec := &hostReviewRecorder{}
	r := serve(t, rec, `{"jsonrpc":"2.0","id":1,"method":"session/new"}`, prompt(2, "report"))
	if sr := stopReasonOf(t, r[len(r)-1]); sr != "end_turn" {
		t.Fatalf("report turn stopReason = %q, want end_turn", sr)
	}
	if rec.runs != 1 || !rec.last.IncludeHostReview {
		t.Fatalf("report turn: runs %d, IncludeHostReview %v", rec.runs, rec.last.IncludeHostReview)
	}

	rec = &hostReviewRecorder{}
	r = serve(t, rec, `{"jsonrpc":"2.0","id":1,"method":"session/new"}`, prompt(2, "patch"))
	wantInvalidParams(t, r[len(r)-1], "includeHostReview")
	if rec.runs != 0 {
		t.Fatalf("a refused patch turn reached the manager: runs %d", rec.runs)
	}
}
