package run

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/Tim-Butterfield/aimesh/internal/audit"
	"github.com/Tim-Butterfield/aimesh/internal/fake"
	"github.com/Tim-Butterfield/aimesh/internal/localstate"
	"github.com/Tim-Butterfield/aimesh/internal/review"
)

// A run directory is marked active while the run works, so `aimesh clean` spares it during a long
// model call, and the marker is gone on every exit: a completed, a halted and a cancelled run.
// MUTATION: drop `defer run.Finish()` in RunContext and every case fails.
func TestRunContext_ActiveMarkerLivesOnlyWhileTheRunWorks(t *testing.T) {
	cases := []struct {
		name     string
		behavior fake.Scenario
		cancelAt string // the event at which the context is cancelled; "" never cancels
		halted   bool
	}{
		{name: "completed", behavior: fake.Valid},
		{name: "halted", behavior: fake.IdentityMismatch, halted: true},
		{name: "cancelled", behavior: fake.Valid, cancelAt: "resolved_plan", halted: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			m := newManager(t, tc.behavior)
			ws, _ := makeWorkspace(t)
			markedWhileWorking := false
			req := Request{Workspace: ws, Mode: review.ModeReport, Surface: "cli"}
			req.OnEvent = func(ev audit.EventLine) {
				if ev.EventType == "run_started" {
					dir := filepath.Join(m.artifactDirFor(ws), ev.RunID)
					_, err := os.Stat(filepath.Join(dir, localstate.ActiveRunMarker))
					markedWhileWorking = err == nil
				}
				if tc.cancelAt != "" && ev.EventType == tc.cancelAt {
					cancel()
				}
			}
			out, err := m.RunContext(ctx, req)
			if tc.halted != (err != nil) {
				t.Fatalf("status %q, err %v; want halted=%t", out.Status, err, tc.halted)
			}
			if out.RunDir == "" {
				t.Fatal("no run directory")
			}
			if !markedWhileWorking {
				t.Error("the run directory was not marked active while the run worked")
			}
			if _, serr := os.Stat(filepath.Join(out.RunDir, localstate.ActiveRunMarker)); !os.IsNotExist(serr) {
				t.Errorf("the %s run left its active marker (%v)", tc.name, serr)
			}
		})
	}
}

// A from-run remediation's run directory carries no active marker once the call returns.
func TestRemediate_LeavesNoActiveMarker(t *testing.T) {
	m, ws := remediateFixture(t, true)
	out, err := m.Remediate(context.Background(), baseRequest(t, ws, review.ModeApply))
	if err != nil {
		t.Fatalf("remediate: %v", err)
	}
	if _, serr := os.Stat(filepath.Join(out.RunDir, localstate.ActiveRunMarker)); !os.IsNotExist(serr) {
		t.Errorf("the remediation left its active marker (%v)", serr)
	}
}
