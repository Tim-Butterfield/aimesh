package mcp_test

import (
	"strings"
	"testing"

	"github.com/Tim-Butterfield/aimesh/internal/review"
	"github.com/Tim-Butterfield/aimesh/internal/review/access/config"
	"github.com/Tim-Butterfield/aimesh/internal/review/surface/mcp"
)

// panel.remediation_worker reaches the manager as a composed role and is echoed as requested.
func TestPanel_RemediationWorkerReachesTheManager(t *testing.T) {
	ws := workspaceFixture(t)
	rv := &fakeReviewer{}
	c := serve(t, newServer(t, rv, func(s *mcp.Server) { s.Ceiling = []string{ws} }))
	res := c.tool(t, "review_report", map[string]any{"workspace": ws, "panel": map[string]any{
		"reviewers":          []any{map[string]any{"adapter": "fake", "model": "m1"}},
		"author_remediator":  map[string]any{"adapter": "claude-code", "model": "opus"},
		"remediation_worker": map[string]any{"adapter": "claude-code", "model": "sonnet"},
	}})
	if res.isError || res.rpc != nil {
		t.Fatalf("a panel naming a remediation worker failed: %+v %+v", res.structured, res.rpc)
	}
	rv.mu.Lock()
	got := rv.lastRun
	rv.mu.Unlock()
	if seat := got.ComposedRoles[review.RoleRemediationWorker]; seat.Adapter != "claude-code" || seat.Model != "sonnet" {
		t.Fatalf("the remediation_worker seat did not reach the manager: %+v", got.ComposedRoles)
	}
	panel, _ := res.structured["panel"].(map[string]any)
	req, _ := panel["requested"].(map[string]any)
	if _, ok := req["remediation_worker"]; !ok {
		t.Fatalf("the requested echo must name the worker: %+v", req)
	}
}

// A worker identical to its lead, one on an adapter the server was not launched with, and one with a
// separate effort are refused before any spend, as the CLI and ACP refuse them.
func TestPanel_RemediationWorkerRefusals(t *testing.T) {
	ws := workspaceFixture(t)
	rv := &fakeReviewer{}
	c := serve(t, newServer(t, rv, func(s *mcp.Server) { s.Ceiling = []string{ws} }))
	panel := func(worker map[string]any) map[string]any {
		return map[string]any{"workspace": ws, "panel": map[string]any{
			"reviewers":          []any{map[string]any{"adapter": "fake", "model": "m1"}},
			"author_remediator":  map[string]any{"adapter": "claude-code", "model": "opus"},
			"remediation_worker": worker,
		}}
	}
	for _, tc := range []struct {
		name   string
		worker map[string]any
		want   string
	}{
		{"identical to the lead", map[string]any{"adapter": "claude-code", "model": " opus "}, config.ReasonRemediationWorkerSameAsLead},
		{"adapter not launched", map[string]any{"adapter": "codex-cli", "model": "gpt"}, "was not launched with"},
		{"separate effort", map[string]any{"adapter": "claude-code", "model": "sonnet", "effort": "high"}, "effort is not accepted"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			res := c.tool(t, "review_report", panel(tc.worker))
			if res.rpc == nil {
				t.Fatalf("expected invalid params, got %+v", res.structured)
			}
			if !strings.Contains(res.rpc.Message, tc.want) {
				t.Fatalf("message %q does not contain %q", res.rpc.Message, tc.want)
			}
		})
	}
	if runs, _ := rv.counts(); runs != 0 {
		t.Fatalf("a refused panel must never spend: %d run(s)", runs)
	}
}
