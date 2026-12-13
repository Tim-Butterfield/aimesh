package mcp

import (
	"context"
	"testing"

	proto "github.com/Tim-Butterfield/aimesh/internal/mcp"
)

// A cancel can lose to a write window already entered, and that write commits. The cancelled call must
// then report what the run did, never a cancellation that did not happen.
func TestAwaitRun_ACancelThatLosesToTheCommitReportsTheCommit(t *testing.T) {
	s := &Server{runs: newRegistry()}
	var rec *record
	// The run ignores the cancel and finishes its commit, as a run inside its write window does.
	lateCommit := func() {
		go rec.finish(StateComplete, map[string]any{
			"runId": rec.ID, "state": StateComplete, "receipt": map[string]any{"committed": true},
		}, "applied", false)
	}
	rec, err := s.runs.admit("run-commit", toolRemediate, "apply", "", "", "", lateCommit)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	res := s.awaitRun(ctx, &proto.Call{}, rec, panelPick{}, lateCommit, 60, nil)
	got, _ := res.StructuredContent.(map[string]any)
	if got["state"] != StateComplete {
		t.Fatalf("state = %v, want complete: the write committed, so the call must not report it cancelled", got["state"])
	}
}
