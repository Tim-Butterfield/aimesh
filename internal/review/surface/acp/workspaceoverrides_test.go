package acp

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/Tim-Butterfield/aimesh/internal/review"
	"github.com/Tim-Butterfield/aimesh/internal/review/manager/run"
	"github.com/Tim-Butterfield/aimesh/internal/workspace"
)

// overridesRecorder records what reached the manager. Its workspace holds internal/build, and its
// source run recorded an include of it.
type overridesRecorder struct {
	runs, remediations int
	last               run.Request
	lastRemediate      run.RemediateRequest
	source             string
}

func (r *overridesRecorder) setWorkspace(ws string) {
	r.source = ws
	_ = os.MkdirAll(filepath.Join(ws, "internal", "build"), 0o755)
}

func (r *overridesRecorder) RunContext(_ context.Context, req run.Request) (review.RunOutcome, error) {
	r.runs++
	r.last = req
	return review.RunOutcome{Status: "stable", Mode: req.Mode, RunDir: "/tmp/run-x"}, nil
}

func (r *overridesRecorder) ReadDecisionSetFor(_, handle string) (*run.StoredDecisionSet, string, error) {
	set := stubDecisionSet(handle, r.source)
	set.WorkspaceOverrides = &workspace.Overrides{Include: []string{"internal/build"}}
	return set, "/artifacts/run", nil
}

func (r *overridesRecorder) Remediate(_ context.Context, req run.RemediateRequest) (run.RemediateOutcome, error) {
	r.remediations++
	r.lastRemediate = req
	return run.RemediateOutcome{RunID: "run-remediate", RunDir: "/tmp/run-remediate", Mode: req.Mode}, nil
}

func overridesLine(method, mode, overrides string) string {
	params := `"workspace":"/ws","mode":"` + mode + `"`
	if method == "session/prompt" {
		params = `"sessionId":"s-0001",` + params
	}
	return `{"jsonrpc":"2.0","id":2,"method":"` + method + `","params":{` + params +
		`,"_meta":{"reviewmesh":{"workspaceOverrides":` + overrides + `}}}}`
}

// _meta.reviewmesh.workspaceOverrides reaches the engine normalized on review and session/prompt.
func TestWorkspaceOverrides_TurnCarriesThemToTheEngine(t *testing.T) {
	for _, method := range []string{"review", "session/prompt"} {
		rec := &overridesRecorder{}
		r := serve(t, rec, `{"jsonrpc":"2.0","id":1,"method":"session/new"}`,
			overridesLine(method, "report", `{"include":["./internal/build/"],"exclude":[]}`))
		if rpcErrOrNil(r[len(r)-1]) != nil {
			t.Fatalf("%s: valid overrides refused: %v", method, r[len(r)-1])
		}
		got := rec.last.WorkspaceOverrides
		if rec.runs != 1 || got == nil || !slices.Equal(got.Include, []string{"internal/build"}) || got.Exclude == nil {
			t.Fatalf("%s: runs %d, run.Request.WorkspaceOverrides = %#v", method, rec.runs, got)
		}
	}
}

// An invalid value is refused as invalid params with the same reason codes the CLI and MCP use, before
// the manager runs.
func TestWorkspaceOverrides_InvalidValuesAreRefused(t *testing.T) {
	cases := map[string]struct{ overrides, reason string }{
		"protected":   {`{"include":[".git/hooks"]}`, workspace.ReasonIncludeProtected},
		"secret":      {`{"include":["id_rsa"]}`, workspace.ReasonIncludeProtected},
		"escaping":    {`{"exclude":["../x"]}`, workspace.ReasonOverridePathInvalid},
		"missing":     {`{"include":["internal/biuld"]}`, workspace.ReasonOverridePathMissing},
		"unknown key": {`{"include":["internal/build"],"exlude":["docs"]}`, ""},
	}
	for _, method := range []string{"review", "session/prompt"} {
		for name, tc := range cases {
			rec := &overridesRecorder{}
			r := serve(t, rec, `{"jsonrpc":"2.0","id":1,"method":"session/new"}`, overridesLine(method, "report", tc.overrides))
			last := r[len(r)-1]
			fragment := "workspaceOverrides"
			if tc.reason == "" {
				fragment = `unknown field "exlude"`
			}
			wantInvalidParams(t, last, fragment)
			if tc.reason != "" {
				data, _ := rpcErr(t, last)["data"].(map[string]any)
				if data["reasonCode"] != tc.reason {
					t.Errorf("%s %s: reasonCode = %v, want %s", method, name, data["reasonCode"], tc.reason)
				}
			}
			if rec.runs != 0 {
				t.Errorf("%s %s: a refused turn reached the manager", method, name)
			}
		}
	}
}

// A fromRun turn reuses the source run's overrides, accepts them restated, and refuses a different
// value with workspace_overrides_conflict.
func TestWorkspaceOverrides_FromRunUsesTheRecordedOverrides(t *testing.T) {
	line := func(overrides string) string {
		meta := ""
		if overrides != "" {
			meta = `,"_meta":{"reviewmesh":{"workspaceOverrides":` + overrides + `}}`
		}
		return `{"jsonrpc":"2.0","id":1,"method":"review","params":{"workspace":"/ws","mode":"patch","fromRun":"/runs/prior"` + meta + `}}`
	}
	for name, overrides := range map[string]string{"absent": "", "restated": `{"include":["internal/build/"]}`} {
		rec := &overridesRecorder{}
		r := serveCaps(t, rec, review.SurfaceCaps{FileRead: true, FileWrite: true}, true, line(overrides))
		if rpcErrOrNil(r[0]) != nil {
			t.Fatalf("%s: refused: %v", name, r[0])
		}
		if rec.remediations != 1 || !slices.Equal(rec.lastRemediate.WorkspaceOverrides.Include, []string{"internal/build"}) {
			t.Fatalf("%s: remediations %d, overrides %+v", name, rec.remediations, rec.lastRemediate.WorkspaceOverrides)
		}
	}

	rec := &overridesRecorder{}
	r := serveCaps(t, rec, review.SurfaceCaps{FileRead: true, FileWrite: true}, true, line(`{"include":["internal/build"],"exclude":["internal"]}`))
	wantInvalidParams(t, r[0], "workspaceOverrides")
	data, _ := rpcErr(t, r[0])["data"].(map[string]any)
	if data["reasonCode"] != run.ReasonWorkspaceOverridesConflict {
		t.Fatalf("reasonCode = %v, want %s", data["reasonCode"], run.ReasonWorkspaceOverridesConflict)
	}
	if rec.remediations != 0 {
		t.Fatal("a refused fromRun turn reached the manager")
	}
}

// rpcErrOrNil is the frame's error object, or nil for a result.
func rpcErrOrNil(frame map[string]any) map[string]any {
	e, _ := frame["error"].(map[string]any)
	return e
}
