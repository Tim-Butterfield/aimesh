package mcp_test

import (
	"io"
	"testing"
	"time"

	proto "github.com/Tim-Butterfield/aimesh/internal/mcp"
	"github.com/Tim-Butterfield/aimesh/internal/review/surface/mcp"
)

// A modern-era client that declared the tasks extension gets a task handle for a run that outlives
// its inline wait, and the finished payload, never a handle, for the same run once it has finished.
// The second half fails if taskHandOff stops checking the run's state.
func TestTaskHandOff_ARunningRunIsAHandleAndAFinishedOneIsNot(t *testing.T) {
	ws := workspaceFixture(t)
	rv := &slowEventingReviewer{afterResponse: make(chan struct{})}
	s := newServer(t, rv, func(s *mcp.Server) { s.Ceiling = []string{ws} })

	sr, cw := io.Pipe()
	cr, sw := io.Pipe()
	done := make(chan struct{})
	go func() { _ = s.Serve(sr, sw); close(done) }()
	t.Cleanup(func() {
		_ = cw.Close()
		_ = cr.Close() // a disconnected client reads nothing more
		<-done
		_ = sw.Close()
	})
	c := &client{f: proto.NewFramer(proto.FramingNewline, cr, cw)}
	meta := map[string]any{
		proto.MetaKeyProtocolVersion: proto.ProtocolVersion20260728,
		proto.MetaKeyClientCapabilities: map[string]any{
			"extensions": map[string]any{proto.ExtensionTasks: map[string]any{}},
		},
	}
	report := func() *response {
		resp, _ := c.call(t, "tools/call", map[string]any{
			"name": "review_report",
			"arguments": map[string]any{
				"workspace": ws, "waitSeconds": 1, "panel": defaultPanel(), "idempotencyKey": "handoff",
			},
			"_meta": meta,
		})
		if resp.Error != nil {
			t.Fatalf("review_report: %+v", resp.Error)
		}
		return resp
	}

	// The run outlives its one-second wait, so the answer is a task handle for it.
	first := report()
	taskID, _ := first.Result["taskId"].(string)
	if taskID == "" || first.Result["status"] != proto.TaskWorking {
		t.Fatalf("a running run was not handed off as a working task: %v", first.Result)
	}

	// Wait for the run to finish, by polling its status rather than sleeping.
	deadline := time.Now().Add(20 * time.Second)
	for {
		resp, _ := c.call(t, "tools/call", map[string]any{
			"name": "review_run_status", "arguments": map[string]any{"runId": taskID}, "_meta": meta,
		})
		sc, _ := resp.Result["structuredContent"].(map[string]any)
		if sc["state"] == "complete" {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("the run never completed: %v", resp.Result)
		}
		time.Sleep(50 * time.Millisecond)
	}

	// The same request again attaches to the finished run: its payload, not a handle.
	second := report()
	if _, isTask := second.Result["taskId"]; isTask {
		t.Fatalf("a finished run was handed off as a task: %v", second.Result)
	}
	sc, _ := second.Result["structuredContent"].(map[string]any)
	if sc["state"] != "complete" || sc["runId"] != taskID {
		t.Fatalf("the retry did not return the finished run's payload: %v", second.Result)
	}
}
