package acp

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/Tim-Butterfield/aimesh/internal/review"
	"github.com/Tim-Butterfield/aimesh/internal/review/manager/run"
)

// fullCaps is a host that offers every capability, so no turn here is degraded.
var fullCaps = review.SurfaceCaps{FileRead: true, FileWrite: true, DiffContext: true}

// limitRecorder records the per-call limit each half of Reviewer was called with.
type limitRecorder struct {
	recordReviewer
	runLimit, remediateLimit time.Duration
	runs, remediations       int
}

func (l *limitRecorder) RunContext(ctx context.Context, req run.Request) (review.RunOutcome, error) {
	l.runs++
	l.runLimit = req.CallTimeout
	return l.recordReviewer.RunContext(ctx, req)
}

func (l *limitRecorder) Remediate(ctx context.Context, req run.RemediateRequest) (run.RemediateOutcome, error) {
	l.remediations++
	l.remediateLimit = req.CallTimeout
	return l.recordReviewer.Remediate(ctx, req)
}

// reviewLine is a review turn whose _meta.reviewmesh carries callTimeoutSeconds, or omits it when secs is
// nil.
func reviewLine(mode string, secs any, fromRun string) string {
	meta := ""
	if secs != nil {
		meta = fmt.Sprintf(`,"_meta":{"reviewmesh":{"callTimeoutSeconds":%v}}`, secs)
	}
	from := ""
	if fromRun != "" {
		from = `,"fromRun":"` + fromRun + `"`
	}
	return `{"jsonrpc":"2.0","id":1,"method":"review","params":{"workspace":"/ws","mode":"` + mode + `"` + from + meta + `}}`
}

// callTimeoutSeconds reaches the manager as the turn's per-call limit, on a report turn and on a fromRun
// write turn; omitted, the turn keeps the default.
func TestCallTimeoutSeconds_ReachesTheManager(t *testing.T) {
	rec := &limitRecorder{}
	r := serveCaps(t, rec, fullCaps, false, reviewLine("report", nil, ""))
	_ = result(t, r[0])
	if rec.runs != 1 || rec.runLimit != 0 {
		t.Errorf("omitted: %d run(s), CallTimeout %v; want one run at 0 (the default)", rec.runs, rec.runLimit)
	}
	r = serveCaps(t, rec, fullCaps, false, reviewLine("report", 240, ""))
	_ = result(t, r[0])
	if rec.runLimit != 4*time.Minute {
		t.Errorf("report turn: CallTimeout = %v, want 4m", rec.runLimit)
	}
	r = serveCaps(t, rec, fullCaps, false, reviewLine("patch", 120, "/runs/prior-report-run"))
	_ = result(t, r[0])
	if rec.remediations != 1 || rec.remediateLimit != 2*time.Minute {
		t.Errorf("fromRun turn: %d remediation(s), CallTimeout %v; want one at 2m", rec.remediations, rec.remediateLimit)
	}
}

// An out-of-range callTimeoutSeconds, or one above the turn budget, is invalid params on every turn kind
// and runs nothing.
func TestCallTimeoutSeconds_InvalidParams(t *testing.T) {
	for _, tc := range []struct {
		secs any
		want string
	}{
		{0, "between 1 and 7200"},
		{-3, "between 1 and 7200"},
		{7201, "between 1 and 7200"},
		{601, "--turn-timeout"}, // the default turn budget is 600 seconds
	} {
		for _, line := range []string{reviewLine("report", tc.secs, ""), reviewLine("patch", tc.secs, "/runs/prior-report-run")} {
			rec := &limitRecorder{}
			r := serveCaps(t, rec, fullCaps, false, line)
			e := rpcErr(t, r[0])
			msg, _ := e["message"].(string)
			if code, _ := e["code"].(float64); code != codeInvalidParams || !strings.Contains(msg, "_meta.reviewmesh.callTimeoutSeconds") || !strings.Contains(msg, tc.want) {
				t.Errorf("%v: want invalid params naming _meta.reviewmesh.callTimeoutSeconds and %q, got %v", tc.secs, tc.want, e)
			}
			if rec.runs != 0 || rec.remediations != 0 {
				t.Errorf("%v: a refused limit spent", tc.secs)
			}
		}
	}
	// A limit equal to a raised turn budget is accepted.
	rec := &limitRecorder{}
	r := runServer(t, &Server{Manager: rec, Caps: review.SurfaceCaps{FileRead: true}, Adapters: harnessAdapters(t), TurnTimeout: time.Hour},
		reviewLine("report", 3600, ""))
	_ = result(t, r[0])
	if rec.runLimit != time.Hour {
		t.Errorf("CallTimeout = %v, want 1h under a 1h turn budget", rec.runLimit)
	}
}
