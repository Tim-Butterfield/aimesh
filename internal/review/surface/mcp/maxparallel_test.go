package mcp_test

import (
	"strings"
	"testing"
)

// maxParallel 0 means the whole panel, as on the CLI and ACP; a positive value reaches the manager
// as given.
func TestReport_MaxParallelReachesTheManager(t *testing.T) {
	ws := workspaceFixture(t)
	rv := &fakeReviewer{}
	c := serve(t, newServer(t, rv))
	for _, tc := range []struct {
		args map[string]any
		want int
	}{
		{map[string]any{"workspace": ws}, 0},
		{map[string]any{"workspace": ws, "maxParallel": 0}, 0},
		{map[string]any{"workspace": ws, "maxParallel": 2}, 2},
	} {
		if res := c.tool(t, "review_report", tc.args); res.isError || res.rpc != nil {
			t.Fatalf("report %v: %+v", tc.args, res)
		}
		rv.mu.Lock()
		got := rv.lastRun.MaxParallel
		rv.mu.Unlock()
		if got != tc.want {
			t.Errorf("%v: MaxParallel = %d, want %d", tc.args, got, tc.want)
		}
	}
}

// A negative maxParallel is invalid params, never clamped, and nothing runs.
func TestReport_NegativeMaxParallelIsRefused(t *testing.T) {
	ws := workspaceFixture(t)
	rv := &fakeReviewer{}
	c := serve(t, newServer(t, rv))
	res := c.tool(t, "review_report", map[string]any{"workspace": ws, "maxParallel": -1})
	if res.rpc == nil || res.rpc.Code != -32602 || !strings.Contains(res.rpc.Message, "maxParallel") {
		t.Fatalf("want invalid params naming maxParallel, got %+v", res)
	}
	if runs, _ := rv.counts(); runs != 0 {
		t.Errorf("a refused value spent %d run(s)", runs)
	}
}

// review_report declares maxParallel with a minimum of 0.
func TestToolsList_DeclaresMaxParallelMinimumZero(t *testing.T) {
	c := serve(t, newServer(t, &fakeReviewer{}))
	schema, _ := toolNames(t, c)["review_report"]["inputSchema"].(map[string]any)
	raw := strings.Join(collectProps(schema, "maxParallel"), "")
	if !strings.Contains(raw, `"minimum":0`) {
		t.Errorf("maxParallel schema %s, want minimum 0", raw)
	}
}
