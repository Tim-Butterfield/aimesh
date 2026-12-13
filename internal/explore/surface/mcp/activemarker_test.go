package mcp_test

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/Tim-Butterfield/aimesh/internal/fault"
	"github.com/Tim-Butterfield/aimesh/internal/localstate"

	"github.com/Tim-Butterfield/aimesh/internal/explore/surface/mcp"
)

// onlyRunDir returns the single run directory capture created under dir.
func onlyRunDir(t *testing.T, dir string) string {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil || len(entries) != 1 {
		t.Fatalf("want one run directory under the artifact dir, got %d (%v)", len(entries), err)
	}
	return filepath.Join(dir, entries[0].Name())
}

func hasActiveMarker(runDir string) bool {
	_, err := os.Stat(filepath.Join(runDir, localstate.ActiveRunMarker))
	return err == nil
}

// An MCP run's directory exists from admission, and the run writes nothing to it until the end, so it
// is marked active while the run works (sparing it from `aimesh clean` during a long call) and the
// marker is gone once the run is complete, halted or cancelled.
// MUTATION: drop the auditRun.Finish calls in startRun and every case fails.
func TestCapture_ActiveMarkerLivesOnlyWhileTheRunWorks(t *testing.T) {
	halt := fault.New(fault.Adapter, "adapter exited non-zero").WithHalt("A").WithReason("adapter_exited_nonzero")
	cases := []struct {
		name   string
		err    error
		cancel bool
		state  string
	}{
		{name: "completed", state: "complete"},
		{name: "halted", err: halt, state: "halted"},
		{name: "cancelled", cancel: true, state: "cancelled"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			t.Setenv("EXPLOREMESH_ARTIFACT_DIR", dir)
			block := make(chan struct{})
			exp := &fakeExplorer{block: block, err: tc.err}
			session := connect(t, newServer(t, exp, func(s *mcp.Server) { s.DisableCapture = false }))

			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			key := "marker-" + tc.name
			done := make(chan struct{})
			go func() {
				_, _ = session.CallTool(ctx, &sdk.CallToolParams{Name: "explore",
					Arguments: exploreArgs(map[string]any{"idempotencyKey": key, "waitSeconds": 60})})
				close(done)
			}()
			waitFor(t, "the run to start", func() bool { return exp.callCount() == 1 })
			runDir := onlyRunDir(t, dir)
			if !hasActiveMarker(runDir) {
				t.Fatal("a run in progress is not marked active")
			}
			if tc.cancel {
				cancel()
			} else {
				close(block)
			}
			select {
			case <-done:
			case <-time.After(10 * time.Second):
				t.Fatal("the explore call never returned")
			}
			waitFor(t, "the run to settle", func() bool {
				res, err := session.CallTool(context.Background(), &sdk.CallToolParams{Name: "explore",
					Arguments: exploreArgs(map[string]any{"idempotencyKey": key, "waitSeconds": 1})})
				return err == nil && structured(t, res)["state"] == tc.state
			})
			if hasActiveMarker(runDir) {
				t.Errorf("the %s run left its active marker", tc.name)
			}
			if tc.cancel {
				close(block)
			}
		})
	}
}
