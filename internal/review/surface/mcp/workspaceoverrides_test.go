package mcp_test

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/Tim-Butterfield/aimesh/internal/review/manager/run"
	"github.com/Tim-Butterfield/aimesh/internal/review/surface/mcp"
	"github.com/Tim-Butterfield/aimesh/internal/workspace"
)

// overridesFixture is a workspace holding a nested generic directory and a docs directory.
func overridesFixture(t *testing.T) string {
	t.Helper()
	ws := workspaceFixture(t)
	for _, d := range []string{filepath.Join("internal", "build"), "docs"} {
		if err := os.MkdirAll(filepath.Join(ws, d), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(ws, d, "x.go"), []byte("package x\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return ws
}

// workspaceOverrides on review_report reaches the engine normalized; an invalid value is refused as
// invalid params carrying the engine's reason code before any run starts.
func TestWorkspaceOverrides_ReportCarriesOrRefusesThem(t *testing.T) {
	ws := overridesFixture(t)
	rv := &fakeReviewer{}
	c := serve(t, newServer(t, rv, func(s *mcp.Server) { s.Ceiling = []string{ws} }))

	res := c.tool(t, "review_report", map[string]any{
		"workspace":          ws,
		"workspaceOverrides": map[string]any{"include": []string{"./internal/build/"}, "exclude": []string{"docs"}},
	})
	if res.rpc != nil || res.isError {
		t.Fatalf("valid overrides refused: %+v %s", res.rpc, res.text)
	}
	rv.mu.Lock()
	got := rv.lastRun.WorkspaceOverrides
	rv.mu.Unlock()
	if got == nil || !slices.Equal(got.Include, []string{"internal/build"}) || !slices.Equal(got.Exclude, []string{"docs"}) {
		t.Fatalf("run.Request.WorkspaceOverrides = %+v, want the normalized lists", got)
	}

	runsBefore, _ := rv.counts()
	for name, tc := range map[string]struct {
		value  any
		reason string
	}{
		"protected":   {map[string]any{"include": []string{".git"}}, workspace.ReasonIncludeProtected},
		"secret":      {map[string]any{"include": []string{"internal/build/.env"}}, workspace.ReasonIncludeProtected},
		"escaping":    {map[string]any{"exclude": []string{"../x"}}, workspace.ReasonOverridePathInvalid},
		"absolute":    {map[string]any{"include": []string{"/etc"}}, workspace.ReasonOverridePathInvalid},
		"missing":     {map[string]any{"include": []string{"internal/biuld"}}, workspace.ReasonOverridePathMissing},
		"unknown key": {map[string]any{"includes": []string{"internal/build"}}, ""},
	} {
		res := c.tool(t, "review_report", map[string]any{"workspace": ws, "workspaceOverrides": tc.value})
		if res.rpc == nil {
			t.Errorf("%s: must be refused as invalid params, got %+v", name, res)
			continue
		}
		if tc.reason != "" && (!strings.Contains(res.rpc.Message, tc.reason) || !strings.Contains(res.rpc.Message, "workspaceOverrides")) {
			t.Errorf("%s: the refusal must name the parameter and reasonCode %s, got %q", name, tc.reason, res.rpc.Message)
		}
	}
	if runs, _ := rv.counts(); runs != runsBefore {
		t.Fatalf("a refused call started a run: %d -> %d", runsBefore, runs)
	}
}

// A fromRun remediation reuses the report's overrides, accepts the same value restated, and refuses a
// different one with workspace_overrides_conflict before anything is written.
func TestWorkspaceOverrides_FromRunUsesTheRecordedOverrides(t *testing.T) {
	ws := overridesFixture(t)
	rv := &fakeReviewer{}
	c := serve(t, newServer(t, rv, func(s *mcp.Server) { s.Ceiling, s.AllowWrites = []string{ws}, true }))
	res := c.tool(t, "review_report", map[string]any{
		"workspace": ws, "workspaceOverrides": map[string]any{"include": []string{"internal/build"}},
	})
	runID, _ := res.structured["runId"].(string)
	if res.rpc != nil || res.isError || runID == "" {
		t.Fatalf("report failed: %+v %s", res.rpc, res.text)
	}

	conflict := c.tool(t, "review_remediate", map[string]any{
		"fromRun": runID, "workspace": ws, "output": "patch",
		"workspaceOverrides": map[string]any{"include": []string{"internal/build"}, "exclude": []string{"docs"}},
	})
	if conflict.rpc == nil || !strings.Contains(conflict.rpc.Message, run.ReasonWorkspaceOverridesConflict) {
		t.Fatalf("a differing value must be refused with %s, got %+v", run.ReasonWorkspaceOverridesConflict, conflict)
	}
	if _, rem := rv.counts(); rem != 0 {
		t.Fatalf("a refused remediation started: %d", rem)
	}

	for name, args := range map[string]map[string]any{
		"absent":   {"fromRun": runID, "workspace": ws, "output": "patch"},
		"restated": {"fromRun": runID, "workspace": ws, "output": "patch", "workspaceOverrides": map[string]any{"include": []string{"internal/build/"}}},
	} {
		res := c.tool(t, "review_remediate", args)
		if res.rpc != nil || res.isError {
			t.Fatalf("%s: remediate failed: %+v %s", name, res.rpc, res.text)
		}
		rv.mu.Lock()
		got := rv.lastRemediate.WorkspaceOverrides
		rv.mu.Unlock()
		if !slices.Equal(got.Include, []string{"internal/build"}) {
			t.Errorf("%s: the remediation must carry the recorded overrides, got %+v", name, got)
		}
	}
}
