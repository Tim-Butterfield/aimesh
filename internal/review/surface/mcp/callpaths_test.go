package mcp_test

// File-scope selectors (paths, changedSince, changedVs) and authority paths on review_report: each is
// judged at the request layer before any spend, and what passes reaches the run layer as the CLI's
// --path, --changed-since and --changed-vs do.

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/Tim-Butterfield/aimesh/internal/review/manager/run"
	"github.com/Tim-Butterfield/aimesh/internal/review/surface/acp"
	"github.com/Tim-Butterfield/aimesh/internal/review/surface/mcp"
)

func containsAll(s string, subs ...string) bool {
	for _, sub := range subs {
		if !strings.Contains(s, sub) {
			return false
		}
	}
	return true
}

func TestReport_FileScopeReachesTheRunLayer(t *testing.T) {
	ws := workspaceFixture(t)
	rv := &fakeReviewer{}
	c := serve(t, newServer(t, rv, func(s *mcp.Server) { s.Ceiling = []string{ws} }))
	res := c.tool(t, "review_report", map[string]any{
		"workspace": ws, "paths": []any{"sample.go", "pkg/*.go"}, "changedSince": " 2h ", "changedVs": "diff",
	})
	if res.isError || res.rpc != nil {
		t.Fatalf("a valid file scope must run: %+v %+v", res.structured, res.rpc)
	}
	got := rv.lastRun.Scope
	if !slices.Equal(got.Paths, []string{"sample.go", "pkg/*.go"}) || got.ChangedSince != "2h" || got.VCSRef != "diff" {
		t.Fatalf("run.Request.Scope = %+v, want the call's selectors", got)
	}
}

func TestReport_FileScopeRefusals(t *testing.T) {
	ws := workspaceFixture(t)
	if err := os.WriteFile(filepath.Join(ws, ".env"), []byte("SECRET=1\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	cases := []struct {
		name   string
		paths  []any
		reason string
		domain bool // a containment refusal (isError) rather than invalid params
	}{
		{"absolute path", []any{filepath.Join(ws, "sample.go")}, run.ReasonScopeInvalid, false},
		{"empty list", []any{}, run.ReasonScopeEmpty, false},
		{"escape", []any{"../elsewhere"}, "scope_outside_root", true},
		{"secret", []any{".env"}, "scope_read_denied", true},
		{"glob under a secret", []any{".env/*"}, "scope_read_denied", true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			rv := &fakeReviewer{}
			c := serve(t, newServer(t, rv, func(s *mcp.Server) { s.Ceiling = []string{ws} }))
			res := c.tool(t, "review_report", map[string]any{"workspace": ws, "paths": tc.paths})
			switch {
			case tc.domain:
				if !res.isError {
					t.Fatalf("want an isError containment refusal, got %+v", res)
				}
				if got, _ := res.structured["reasonCode"].(string); got != tc.reason {
					t.Fatalf("reasonCode = %q, want %q", got, tc.reason)
				}
				if hc, _ := res.structured["haltClass"].(string); hc != "M6" {
					t.Fatalf("haltClass = %q, want M6", hc)
				}
			default:
				if res.rpc == nil || !containsAll(res.rpc.Message, tc.reason) {
					t.Fatalf("want invalid params naming %q, got %+v", tc.reason, res)
				}
			}
			if runs, _ := rv.counts(); runs != 0 {
				t.Fatalf("the refusal must happen BEFORE any spend, got %d run(s)", runs)
			}
		})
	}
}

// Against the real run layer, a selector that matches nothing and a VCS baseline outside a repository
// are refused exactly as the CLI refuses them.
func TestReport_FileScopeSharesTheCLIRunLayerRefusals(t *testing.T) {
	f := newFromRunFixture(t)
	c := f.server(t)
	cases := []struct {
		name   string
		args   map[string]any
		reason string
	}{
		{"no match", map[string]any{"paths": []any{"absent.go"}}, run.ReasonScopeEmpty},
		{"bad window", map[string]any{"changedSince": "yesterday"}, run.ReasonScopeInvalid},
		{"no repository", map[string]any{"changedVs": "diff"}, run.ReasonScopeUnavailable},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			args := map[string]any{"workspace": f.ws, "panel": fromRunPanel()}
			for k, v := range tc.args {
				args[k] = v
			}
			res := c.tool(t, "review_report", args)
			if !res.isError {
				t.Fatalf("want a refusal, got %+v %+v", res.structured, res.rpc)
			}
			if got, _ := res.structured["reasonCode"].(string); got != tc.reason {
				t.Fatalf("reasonCode = %q, want %q", got, tc.reason)
			}
		})
	}
	res := c.tool(t, "review_report", map[string]any{"workspace": f.ws, "panel": fromRunPanel(), "paths": []any{"main.go"}})
	if res.isError || res.rpc != nil {
		t.Fatalf("a path that matches must run: %+v %+v", res.structured, res.rpc)
	}
}

func TestReport_RelativeAuthorityPathIsRefusedBeforeAnyRead(t *testing.T) {
	ws := workspaceFixture(t)
	rv := &fakeReviewer{}
	c := serve(t, newServer(t, rv, func(s *mcp.Server) { s.Ceiling = []string{ws} }))
	res := c.tool(t, "review_report", map[string]any{
		"workspace": ws, "authority": []any{map[string]any{"name": "spec", "path": "spec.md"}},
	})
	if res.rpc == nil || !containsAll(res.rpc.Message, acp.ReasonCallPathRelative, "spec.md") {
		t.Fatalf("want invalid params with %s, got %+v", acp.ReasonCallPathRelative, res)
	}
	if runs, _ := rv.counts(); runs != 0 {
		t.Fatalf("the refusal must happen BEFORE any spend, got %d run(s)", runs)
	}
	// The same document named absolutely is read.
	spec := filepath.Join(ws, "spec.md")
	if err := os.WriteFile(spec, []byte("the intent\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	ok := c.tool(t, "review_report", map[string]any{
		"workspace": ws, "authority": []any{map[string]any{"name": "spec", "path": spec}},
	})
	if ok.isError || ok.rpc != nil {
		t.Fatalf("an absolute authority path must be accepted: %+v %+v", ok.structured, ok.rpc)
	}
}
