package acp_test

import (
	"context"
	"sync/atomic"
	"testing"

	"github.com/Tim-Butterfield/aimesh/internal/audit"

	"github.com/Tim-Butterfield/aimesh/internal/explore/pipeline"
	"github.com/Tim-Butterfield/aimesh/internal/explore/roster"
	"github.com/Tim-Butterfield/aimesh/internal/explore/schema"
)

// countingExplorer counts the runs it is asked for and delegates to fakeExplorer.
type countingExplorer struct {
	inner fakeExplorer
	runs  atomic.Int32
}

func (c *countingExplorer) Run(ctx context.Context, plan roster.Plan, raw schema.RawTask, opts pipeline.Options, onEvent func(audit.EventLine)) (pipeline.Result, error) {
	c.runs.Add(1)
	return c.inner.Run(ctx, plan, raw, opts, onEvent)
}

// A negative maxParallel is refused before any run, as the CLI and MCP refuse it.
func TestServer_NegativeMaxParallel_InvalidParams(t *testing.T) {
	exp := &countingExplorer{}
	client, stop := serve(t, exp)
	defer stop()
	client.Call("initialize", map[string]any{"protocolVersion": 1})
	sid := newSession(t, client)
	resp, err := client.Call("session/prompt", map[string]any{
		"sessionId": sid, "prompt": "explore",
		"_meta": map[string]any{"exploremesh": map[string]any{"panel": testPanel(), "criteria": []string{"c1"}, "maxParallel": -1}},
	})
	if err != nil {
		t.Fatalf("call: %v", err)
	}
	if resp.Error == nil || resp.Error.Code != -32602 {
		t.Fatalf("a negative maxParallel must be invalid-params (-32602), got %v", resp.Error)
	}
	if n := exp.runs.Load(); n != 0 {
		t.Errorf("the refused prompt started %d run(s)", n)
	}
}

// A session/prompt sent as a notification has no one to receive its result, so it runs nothing.
func TestServer_PromptNotification_RunsNothing(t *testing.T) {
	exp := &countingExplorer{}
	client, stop := serve(t, exp)
	defer stop()
	client.Call("initialize", map[string]any{"protocolVersion": 1})
	sid := newSession(t, client)
	params := map[string]any{"sessionId": sid, "prompt": "explore", "_meta": metaCriteria("c1")}
	if err := client.Notify("session/prompt", params); err != nil {
		t.Fatalf("notify: %v", err)
	}
	// A second session, so the single-flight guard of the first cannot refuse the request.
	params["sessionId"] = newSession(t, client)
	resp, err := client.Call("session/prompt", params)
	if err != nil || resp.Error != nil {
		t.Fatalf("prompt: err=%v rpc=%v", err, resp.Error)
	}
	if n := exp.runs.Load(); n != 1 {
		t.Errorf("runs = %d, want 1 (the request only, not the notification)", n)
	}
}
