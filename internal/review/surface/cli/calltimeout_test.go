package cli

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/Tim-Butterfield/aimesh/internal/calltimeout"
	"github.com/Tim-Butterfield/aimesh/internal/fault"
	"github.com/Tim-Butterfield/aimesh/internal/review"
	"github.com/Tim-Butterfield/aimesh/internal/review/engine/runview"
	runmgr "github.com/Tim-Butterfield/aimesh/internal/review/manager/run"
)

// --call-timeout is validated before anything runs: zero, negative, above the maximum and fractional
// seconds are usage errors, never clamped, and an unparseable value is a usage error too.
func TestReview_CallTimeout_RefusesOutOfRange(t *testing.T) {
	hermeticReview(t, "valid")
	for _, v := range []string{"0s", "-5m", "2h0m1s", "3h", "1500ms", "soon"} {
		code, _, errs := run(t, "review", "--report", "--dry-run", "--profile", "fake-smoke", "--call-timeout", v, jsonWorkspace(t))
		if code != int(fault.Usage) {
			t.Errorf("--call-timeout %s: exit %d, want usage %d (stderr %q)", v, code, fault.Usage, errs)
		}
		if !strings.Contains(errs, "--call-timeout") {
			t.Errorf("--call-timeout %s: the refusal must name the flag: %q", v, errs)
		}
	}
}

// A negative --max-parallel is refused before anything runs, as MCP and ACP refuse it.
func TestReview_MaxParallel_RefusesNegative(t *testing.T) {
	hermeticReview(t, "valid")
	code, _, errs := run(t, "review", "--report", "--dry-run", "--profile", "fake-smoke", "--max-parallel", "-1", jsonWorkspace(t))
	if code != int(fault.Usage) || !strings.Contains(errs, "--max-parallel") {
		t.Fatalf("--max-parallel -1: exit %d, stderr %q; want a usage refusal naming the flag", code, errs)
	}
}

// A valid --call-timeout is what the run is shaped with; omitted, the default applies.
func TestReview_CallTimeout_RecordedInShape(t *testing.T) {
	hermeticReview(t, "valid")
	for _, tc := range []struct {
		args []string
		want int
	}{
		{nil, 600},
		{[]string{"--call-timeout", "45m"}, 45 * 60},
		{[]string{"--call-timeout", "2h"}, 7200},
	} {
		args := append([]string{"review", "--report", "--dry-run", "--json", "--profile", "fake-smoke"}, tc.args...)
		code, out, errs := run(t, append(args, jsonWorkspace(t))...)
		if code != int(fault.OK) {
			t.Fatalf("%v: exit %d, stderr %s", tc.args, code, errs)
		}
		var view runview.View
		if err := json.Unmarshal([]byte(out), &view); err != nil || view.Shape == nil {
			t.Fatalf("%v: %v\n%s", tc.args, err, out)
		}
		if view.Shape.CallTimeoutSeconds != tc.want {
			t.Errorf("%v: shape callTimeoutSeconds %d, want %d", tc.args, view.Shape.CallTimeoutSeconds, tc.want)
		}
	}
}

// The human rendering of a lost seat that ran out its call limit carries the advice, and the timeout
// hint names the option that raises the limit.
func TestPrintPartialPanel_ShowsTheCallLimitAdvice(t *testing.T) {
	var b strings.Builder
	printPartialPanel(&b, &runmgr.PartialPanel{Configured: 2, Answered: 1, Lost: []runmgr.LostSeat{{
		SeatID: "reviewer-2", Adapter: "grok-cli", Model: "grok-4.7", Signal: "timeout", Cycle: 1,
		Detail: "adapter invocation failed: timed out (per-call limit 10m0s; " + calltimeout.Hint + `, or lower this seat's effort, currently "high")`,
	}}})
	for _, want := range []string{"per-call limit 10m0s", "--call-timeout", `currently "high"`} {
		if !strings.Contains(b.String(), want) {
			t.Errorf("rendering missing %q:\n%s", want, b.String())
		}
	}
	var h strings.Builder
	printFailureHint(&h, &review.LaneFailure{Signal: "timeout"})
	if !strings.Contains(h.String(), "--call-timeout") {
		t.Errorf("the timeout hint does not name --call-timeout: %s", h.String())
	}
}
