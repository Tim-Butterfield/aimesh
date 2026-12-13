package mcp_test

import (
	"strings"
	"testing"

	"github.com/Tim-Butterfield/aimesh/internal/review"
	"github.com/Tim-Butterfield/aimesh/internal/review/manager/run"
	"github.com/Tim-Butterfield/aimesh/internal/review/surface/mcp"
)

// includeHostReview on review_report reaches the engine as the CLI's --include-host-review does, on
// a report run; absent, the run carries no host self-review.
func TestIncludeHostReview_ReportCarriesItToTheEngine(t *testing.T) {
	ws := workspaceFixture(t)
	for _, want := range []bool{true, false} {
		rv := &fakeReviewer{}
		c := serve(t, newServer(t, rv, func(s *mcp.Server) { s.Ceiling = []string{ws} }))
		args := map[string]any{"workspace": ws}
		if want {
			args["includeHostReview"] = true
		}
		res := c.tool(t, "review_report", args)
		if res.rpc != nil || res.isError {
			t.Fatalf("includeHostReview=%v: unexpected refusal: %+v %s", want, res.rpc, res.text)
		}
		rv.mu.Lock()
		got, mode := rv.lastRun.IncludeHostReview, rv.lastRun.Mode
		rv.mu.Unlock()
		if got != want {
			t.Fatalf("run.Request.IncludeHostReview = %v, want %v", got, want)
		}
		if mode != review.ModeReport {
			t.Fatalf("mode = %q, want report", mode)
		}
	}
}

// review_remediate always patches or applies, so includeHostReview is refused with the engine's reason
// before anything is written.
func TestIncludeHostReview_RemediateRefusesIt(t *testing.T) {
	ws := workspaceFixture(t)
	rv := &fakeReviewer{}
	c := serve(t, newServer(t, rv, func(s *mcp.Server) { s.Ceiling, s.AllowWrites = []string{ws}, true }))
	runID := reportRun(t, c, ws)
	runsBefore, _ := rv.counts()

	for _, output := range []string{"patch", "apply"} {
		t.Run(output, func(t *testing.T) {
			res := c.tool(t, "review_remediate", map[string]any{
				"fromRun": runID, "workspace": ws, "output": output, "allowWrite": true, "includeHostReview": true,
			})
			if res.rpc == nil {
				t.Fatalf("includeHostReview on output=%s must be refused, got %+v", output, res)
			}
			if !strings.Contains(res.rpc.Message, run.ReasonHostSelfReviewModeInvalid) || !strings.Contains(res.rpc.Message, "includeHostReview") {
				t.Fatalf("the refusal must name the parameter and reasonCode %s, got %q", run.ReasonHostSelfReviewModeInvalid, res.rpc.Message)
			}
			runs, rem := rv.counts()
			if runs != runsBefore || rem != 0 {
				t.Fatalf("a refused call started work: runs %d→%d, remediations %d", runsBefore, runs, rem)
			}
		})
	}
}
