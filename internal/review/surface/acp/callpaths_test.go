package acp

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/Tim-Butterfield/aimesh/internal/fake"
	"github.com/Tim-Butterfield/aimesh/internal/fault"
	"github.com/Tim-Butterfield/aimesh/internal/review"
	"github.com/Tim-Butterfield/aimesh/internal/review/manager/run"
	"github.com/Tim-Butterfield/aimesh/internal/scope"
	"github.com/Tim-Butterfield/modelcall"
)

// scopeRecorder records the file scope and authority the manager received.
type scopeRecorder struct {
	noRemediation
	called bool
	scope  run.Scope
}

func (r *scopeRecorder) RunContext(ctx context.Context, req run.Request) (review.RunOutcome, error) {
	r.called = true
	r.scope = req.Scope
	return review.RunOutcome{Status: "stable", Mode: req.Mode, RunDir: "/tmp/run-x"}, nil
}

func promptWithMeta(t *testing.T, ws, meta string) []string {
	t.Helper()
	return []string{
		`{"jsonrpc":"2.0","id":1,"method":"session/new","params":{"cwd":` + jsonStr(t, ws) + `}}`,
		`{"jsonrpc":"2.0","id":2,"method":"session/prompt","params":{"sessionId":"s-0001","mode":"report","_meta":{"reviewmesh":` + meta + `}}}`,
	}
}

func TestFileScope_Unit(t *testing.T) {
	ws := projectDir(t, "project")
	if err := os.WriteFile(filepath.Join(ws, ".env"), []byte("S=1\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	trust, err := scope.New(ws)
	if err != nil {
		t.Fatal(err)
	}
	sc, err := FileScope([]string{"main.go", "src/*.go", "*.md"}, " 2h ", " diff ", ws, trust, false)
	if err != nil {
		t.Fatalf("valid selectors refused: %v", err)
	}
	if !slices.Equal(sc.Paths, []string{"main.go", "src/*.go", "*.md"}) || sc.ChangedSince != "2h" || sc.VCSRef != "diff" {
		t.Fatalf("scope = %+v", sc)
	}
	if sc, err := FileScope(nil, "", "", ws, trust, false); err != nil || !sc.Empty() {
		t.Fatalf("no selector must be an empty scope: %+v %v", sc, err)
	}
	cases := []struct {
		name   string
		paths  []string
		reason string
	}{
		{"absolute", []string{filepath.Join(ws, "main.go")}, run.ReasonScopeInvalid},
		{"empty list", []string{}, run.ReasonScopeEmpty},
		{"escape", []string{"../other"}, string(scope.ReasonOutsideRoot)},
		{"secret", []string{".env"}, string(scope.ReasonReadDenied)},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := FileScope(tc.paths, "", "", ws, trust, false)
			if got := fault.ReasonOf(err); got != tc.reason {
				t.Fatalf("reason = %q, want %q (err %v)", got, tc.reason, err)
			}
		})
	}
	// An inline workspace this process owns is judged against itself, not the (empty) turn scope.
	if _, err := FileScope([]string{"main.go"}, "", "", ws, &scope.Resolver{}, true); err != nil {
		t.Fatalf("an owned workspace's paths must be judged against it: %v", err)
	}
}

func TestCheckAuthorityPaths(t *testing.T) {
	abs := filepath.Join(t.TempDir(), "spec.md")
	if err := CheckAuthorityPaths([]review.AuthorityDoc{{Name: "a", Path: abs}, {Name: "b", Content: "x"}}); err != nil {
		t.Fatalf("absolute and inline documents must pass: %v", err)
	}
	for _, p := range []string{"spec.md", "./spec.md", "../spec.md", " " + abs} {
		err := CheckAuthorityPaths([]review.AuthorityDoc{{Name: "a", Path: p}})
		if fault.ReasonOf(err) != ReasonCallPathRelative {
			t.Errorf("path %q: reason = %q, want %q", p, fault.ReasonOf(err), ReasonCallPathRelative)
		}
	}
}

func TestACPFileScope_ReachesTheManager(t *testing.T) {
	ws := projectDir(t, "project")
	rec := &scopeRecorder{}
	r := serveCeiling(t, rec, nil, promptWithMeta(t, ws, `{"paths":["main.go"],"changedSince":"2h","changedVs":"diff"}`)...)
	if e, ok := r[len(r)-1]["error"]; ok {
		t.Fatalf("valid selectors must run, got %v", e)
	}
	if !rec.called || !slices.Equal(rec.scope.Paths, []string{"main.go"}) || rec.scope.ChangedSince != "2h" || rec.scope.VCSRef != "diff" {
		t.Fatalf("the Manager received scope %+v", rec.scope)
	}
}

func TestACPFileScope_RefusedBeforeAnySpend(t *testing.T) {
	ws := projectDir(t, "project")
	if err := os.WriteFile(filepath.Join(ws, ".env"), []byte("S=1\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	cases := []struct{ name, meta, reason string }{
		{"absolute", `{"paths":[` + jsonStr(t, filepath.Join(ws, "main.go")) + `]}`, run.ReasonScopeInvalid},
		{"empty list", `{"paths":[]}`, run.ReasonScopeEmpty},
		{"escape", `{"paths":["../elsewhere"]}`, string(scope.ReasonOutsideRoot)},
		{"secret", `{"paths":[".env"]}`, string(scope.ReasonReadDenied)},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			rec := &scopeRecorder{}
			r := serveCeiling(t, rec, nil, promptWithMeta(t, ws, tc.meta)...)
			if e := rpcErr(t, r[len(r)-1]); e["code"] != float64(codeInvalidParams) {
				t.Fatalf("code = %v, want invalid params", e["code"])
			}
			if got := reasonOf(t, r[len(r)-1]); got != tc.reason {
				t.Fatalf("reasonCode = %v, want %q", got, tc.reason)
			}
			if rec.called {
				t.Fatal("the Manager ran; a refused selector must cost nothing")
			}
		})
	}
}

// Against the real run layer, the refusals the CLI gives come back on ACP with the same reason codes.
func TestACPFileScope_SharesTheCLIRunLayerRefusals(t *testing.T) {
	t.Setenv(fake.EnvVar, "1")
	ws := projectDir(t, "project")
	mgr := &run.Manager{
		Cfg:         launchConfig(),
		Adapters:    map[string]modelcall.Adapter{"fake": fake.New(fake.Valid)},
		ArtifactDir: t.TempDir(), TempBase: t.TempDir(),
	}
	cases := []struct{ name, meta, reason string }{
		{"no match", `{"paths":["absent.go"]}`, run.ReasonScopeEmpty},
		{"bad window", `{"changedSince":"yesterday"}`, run.ReasonScopeInvalid},
		{"no repository", `{"changedVs":"diff"}`, run.ReasonScopeUnavailable},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			r := serveCeiling(t, mgr, nil, promptWithMeta(t, ws, tc.meta)...)
			if got := reasonOf(t, r[len(r)-1]); got != tc.reason {
				t.Fatalf("reasonCode = %v, want %q (%v)", got, tc.reason, r[len(r)-1])
			}
		})
	}
}

func TestACPAuthority_RelativePathRefusedBeforeAnyRead(t *testing.T) {
	ws, _ := specWorkspace(t)
	rec := &authorityRecorder{}
	r := serve(t, rec, promptWithMeta(t, ws, `{"authority":[{"name":"spec","path":"spec.md"}]}`)...)
	if e := rpcErr(t, r[len(r)-1]); e["code"] != float64(codeInvalidParams) {
		t.Fatalf("code = %v, want invalid params", e["code"])
	}
	if got := reasonOf(t, r[len(r)-1]); got != ReasonCallPathRelative {
		t.Fatalf("reasonCode = %v, want %q", got, ReasonCallPathRelative)
	}
	if rec.called {
		t.Fatal("the Manager ran; a relative authority path must be refused before any spend")
	}
}

// A fromRun write turn applies a set an earlier run selected, so a file-scope selector on it is refused
// by name rather than ignored.
func TestACPFileScope_RefusedOnAFromRunTurn(t *testing.T) {
	rec := &recordReviewer{}
	r := serveCaps(t, rec, review.SurfaceCaps{FileRead: true, FileWrite: true}, true,
		`{"jsonrpc":"2.0","id":1,"method":"review","params":{"workspace":"/ws","mode":"patch","fromRun":"/runs/prior","_meta":{"reviewmesh":{"paths":["main.go"]}}}}`)
	if got := reasonOf(t, r[len(r)-1]); got != reasonFromRunArgsRefused {
		t.Fatalf("reasonCode = %v, want %q", got, reasonFromRunArgsRefused)
	}
	if rec.mode != "" {
		t.Fatalf("the Manager ran in mode %q; nothing may run", rec.mode)
	}
}
