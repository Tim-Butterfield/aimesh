package mcp_test

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/Tim-Butterfield/aimesh/internal/calltimeout"
	"github.com/Tim-Butterfield/aimesh/internal/review/surface/mcp"
)

// callTimeoutSeconds reaches the manager as the run's per-call limit on review_report; omitted, the run
// keeps the default.
func TestReport_CallTimeoutSecondsReachesTheManager(t *testing.T) {
	ws := workspaceFixture(t)
	rv := &fakeReviewer{}
	c := serve(t, newServer(t, rv, func(s *mcp.Server) { s.TurnTimeout = time.Hour }))
	if res := c.tool(t, "review_report", map[string]any{"workspace": ws}); res.isError || res.rpc != nil {
		t.Fatalf("report: %+v", res)
	}
	rv.mu.Lock()
	got := rv.lastRun.CallTimeout
	rv.mu.Unlock()
	if got != 0 {
		t.Errorf("omitted: CallTimeout = %v, want 0 (the default)", got)
	}
	if res := c.tool(t, "review_report", map[string]any{"workspace": ws, "callTimeoutSeconds": 1800}); res.isError || res.rpc != nil {
		t.Fatalf("report: %+v", res)
	}
	rv.mu.Lock()
	got = rv.lastRun.CallTimeout
	rv.mu.Unlock()
	if got != 30*time.Minute {
		t.Errorf("CallTimeout = %v, want 30m", got)
	}
}

// An out-of-range callTimeoutSeconds, or one above the server's run budget, is invalid params on both
// tools, never clamped, and nothing runs.
func TestCallTimeoutSeconds_RefusedOnBothTools(t *testing.T) {
	ws := workspaceFixture(t)
	rv := &fakeReviewer{}
	c := serve(t, newServer(t, rv, func(s *mcp.Server) { s.Ceiling, s.AllowWrites = []string{ws}, true }))
	maxSecs := int(calltimeout.Max / time.Second)
	for _, tc := range []struct {
		secs int
		want string
	}{
		{0, "between 1 and 7200"},
		{-5, "between 1 and 7200"},
		{maxSecs + 1, "between 1 and 7200"},
		{601, "--turn-timeout"}, // the default run budget is 600 seconds
	} {
		res := c.tool(t, "review_report", map[string]any{"workspace": ws, "callTimeoutSeconds": tc.secs})
		if res.rpc == nil || res.rpc.Code != -32602 || !strings.Contains(res.rpc.Message, "callTimeoutSeconds") || !strings.Contains(res.rpc.Message, tc.want) {
			t.Errorf("review_report %d: want invalid params naming callTimeoutSeconds and %q, got %+v", tc.secs, tc.want, res)
		}
		res = c.tool(t, "review_remediate", map[string]any{"fromRun": "run-x", "workspace": ws, "output": "patch", "callTimeoutSeconds": tc.secs})
		if res.rpc == nil || res.rpc.Code != -32602 || !strings.Contains(res.rpc.Message, tc.want) {
			t.Errorf("review_remediate %d: want invalid params naming %q, got %+v", tc.secs, tc.want, res)
		}
	}
	if runs, rems := rv.counts(); runs != 0 || rems != 0 {
		t.Errorf("a refused limit spent: %d run(s), %d remediation(s)", runs, rems)
	}
	// Equal to the run budget is allowed.
	if res := c.tool(t, "review_report", map[string]any{"workspace": ws, "callTimeoutSeconds": 600}); res.isError || res.rpc != nil {
		t.Errorf("a limit equal to the run budget is allowed: %+v", res)
	}
}

// review_remediate carries the limit to the remediation.
func TestRemediate_CallTimeoutSecondsReachesTheManager(t *testing.T) {
	ws := workspaceFixture(t)
	rv := &fakeReviewer{}
	c := serve(t, newServer(t, rv, func(s *mcp.Server) { s.Ceiling, s.AllowWrites = []string{ws}, true }))
	runID := reportRun(t, c, ws)
	res := c.tool(t, "review_remediate", map[string]any{"fromRun": runID, "workspace": ws, "output": "patch", "callTimeoutSeconds": 300})
	if res.isError || res.rpc != nil {
		t.Fatalf("remediate: %+v", res)
	}
	rv.mu.Lock()
	got := rv.lastRemediate.CallTimeout
	rv.mu.Unlock()
	if got != 5*time.Minute {
		t.Errorf("CallTimeout = %v, want 5m", got)
	}
}

// Both tools declare callTimeoutSeconds with its bounds and default.
func TestToolsList_DeclaresCallTimeoutSeconds(t *testing.T) {
	c := serve(t, newServer(t, &fakeReviewer{}))
	tools := toolNames(t, c)
	for _, name := range []string{"review_report", "review_remediate"} {
		schema, _ := tools[name]["inputSchema"].(map[string]any)
		raw := strings.Join(collectProps(schema, "callTimeoutSeconds"), "")
		for _, want := range []string{`"maximum":7200`, `"default":600`, `"minimum":1`} {
			if !strings.Contains(raw, want) {
				t.Errorf("%s: callTimeoutSeconds schema %s missing %s", name, raw, want)
			}
		}
	}
}

// collectProps returns, as JSON, every declaration of the property key anywhere in a schema, so a
// property declared under each branch of a oneOf is found.
func collectProps(node any, key string) []string {
	var out []string
	switch v := node.(type) {
	case map[string]any:
		if props, ok := v["properties"].(map[string]any); ok {
			if p, ok := props[key]; ok {
				b, _ := json.Marshal(p)
				out = append(out, string(b))
			}
		}
		for _, child := range v {
			out = append(out, collectProps(child, key)...)
		}
	case []any:
		for _, child := range v {
			out = append(out, collectProps(child, key)...)
		}
	}
	return out
}
