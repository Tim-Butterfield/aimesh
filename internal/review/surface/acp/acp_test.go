package acp

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"testing"
	"testing/iotest"
	"time"

	"github.com/Tim-Butterfield/aimesh/internal/fault"
	"github.com/Tim-Butterfield/aimesh/internal/launchflags"
	"github.com/Tim-Butterfield/aimesh/internal/review"
	"github.com/Tim-Butterfield/aimesh/internal/review/manager/run"
	"github.com/Tim-Butterfield/aimesh/internal/workspace"
)

// noRemediation is the fromRun half of Reviewer, stubbed to refuse. Fakes that never reach a
// write embed it; refusing rather than succeeding keeps a fromRun assertion from passing without
// a decision set being read.
type noRemediation struct{}

func (noRemediation) ReadDecisionSetFor(string, string) (*run.StoredDecisionSet, string, error) {
	return nil, "", fault.New(fault.Usage, "this fake resolves no run handles").
		WithReason(run.ReasonRunHandleUnknown)
}

func (noRemediation) Remediate(context.Context, run.RemediateRequest) (run.RemediateOutcome, error) {
	return run.RemediateOutcome{}, fault.New(fault.Internal, "this fake performs no remediation")
}

// stubDecisionSet returns a minimal remediable set whose workspace is ws, the directory the
// harness substituted for wsPlaceholder.
func stubDecisionSet(handle, ws string) *run.StoredDecisionSet {
	return &run.StoredDecisionSet{
		SchemaVersion: 1, RunID: filepath.Base(handle),
		Workspace: ws, WorkspaceCanonical: canonicalForTest(ws),
		Accepted:  1,
		Findings:  []review.Finding{{ID: "F-001", Kind: "bug", File: "a.go", Title: "boom"}},
		Decisions: []review.Decision{{FindingID: "F-001", Valid: true, State: review.StateReportedValid}},
		Shown:     []string{"a.go"}, BaseHashes: map[string]string{"a.go": "sha256:x"},
	}
}

// canonicalForTest resolves symlinks as the surface's workspace check does; on macOS t.TempDir()
// is under a symlinked /var.
func canonicalForTest(p string) string {
	if c, err := filepath.EvalSymlinks(p); err == nil {
		return c
	}
	return p
}

// workspaceAware lets runServer tell a fake which directory it substituted for wsPlaceholder.
type workspaceAware interface{ setWorkspace(string) }

// fakeReviewer is a deterministic Manager stand-in for the ACP harness. It reaches no write.
type fakeReviewer struct {
	noRemediation
	out   review.RunOutcome
	err   error
	block bool // if set, RunContext blocks until ctx is cancelled (cancellation test)
}

func (f fakeReviewer) RunContext(ctx context.Context, r run.Request) (review.RunOutcome, error) {
	o := f.out
	o.Mode = r.Mode
	if o.RunDir == "" {
		o.RunDir = "/tmp/run-x"
	}
	if f.block {
		<-ctx.Done()
		return o, ctx.Err()
	}
	return o, f.err
}

func serve(t *testing.T, mgr Reviewer, lines ...string) []map[string]any {
	t.Helper()
	return serveStore(t, mgr, nil, lines...)
}

// harnessAdapters is the launch set the harness servers use: the internal fake adapter, and
// claude-code launched at an executable the test owns, so its availability needs no CLI on the
// machine running the tests.
func harnessAdapters(t *testing.T) launchflags.Set {
	t.Helper()
	cc := filepath.Join(t.TempDir(), "claude")
	if runtime.GOOS == "windows" {
		cc += ".exe"
	}
	if err := os.WriteFile(cc, []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatalf("fixture: %v", err)
	}
	return launchflags.NewSet(
		launchflags.Adapter{Name: launchflags.FakeAdapter, Source: launchflags.SourceFlag},
		launchflags.Adapter{Name: "claude-code", Path: cc, Source: launchflags.SourceFlag},
	)
}

// defaultPanel returns the panel a review turn carries when a test does not name one.
func defaultPanel() map[string]any {
	seat := map[string]any{"adapter": "fake", "model": "m1"}
	return map[string]any{"reviewers": []any{seat}, "author_remediator": seat}
}

// withDefaultPanel adds the default panel to a `review` or `session/prompt` line that forms a run and
// names no panel. A line that carries `fromRun`, names `_meta.reviewmesh.panel` (even as null), or is
// not a JSON request is returned unchanged.
func withDefaultPanel(line string) string {
	var req map[string]any
	if json.Unmarshal([]byte(line), &req) != nil {
		return line
	}
	if m, _ := req["method"].(string); m != "review" && m != "session/prompt" {
		return line
	}
	params, ok := req["params"].(map[string]any)
	if !ok {
		return line
	}
	if fr, _ := params["fromRun"].(string); strings.TrimSpace(fr) != "" {
		return line
	}
	metaV, has := params["_meta"]
	if !has {
		metaV = map[string]any{}
	}
	meta, ok := metaV.(map[string]any)
	if !ok {
		return line
	}
	rmV, has := meta["reviewmesh"]
	if !has {
		rmV = map[string]any{}
	}
	rm, ok := rmV.(map[string]any)
	if !ok {
		return line
	}
	if _, named := rm["panel"]; named {
		return line
	}
	rm["panel"] = defaultPanel()
	meta["reviewmesh"] = rm
	params["_meta"] = meta
	b, err := json.Marshal(req)
	if err != nil {
		return line
	}
	return string(b)
}

// wsPlaceholder is the literal that tests write for "some workspace path". runServer swaps it
// for a real absolute directory, because a turn's workspace must exist and be absolute.
const wsPlaceholder = `"/ws"`

// fromRunHandle matches a slash-rooted literal fromRun handle in a test line.
var fromRunHandle = regexp.MustCompile(`"fromRun":"/([^"]*)"`)

// runServer feeds lines to srv and decodes the response frames, substituting wsPlaceholder with a real
// directory and adding the default panel to run-forming lines that name none.
func runServer(t *testing.T, srv *Server, lines ...string) []map[string]any {
	t.Helper()
	dir := t.TempDir()
	// Let a fromRun fake claim the substituted directory as the source run's workspace.
	if wa, ok := srv.Manager.(workspaceAware); ok {
		wa.setWorkspace(dir)
	}
	ws := strconv.Quote(dir)
	subst := make([]string, len(lines))
	for i, l := range lines {
		l = strings.ReplaceAll(l, wsPlaceholder, ws)
		// A literal handle such as "/runs/prior-report-run" is absolute only on Unix, so root it under
		// the test's temp directory.
		l = fromRunHandle.ReplaceAllStringFunc(l, func(m string) string {
			rel := fromRunHandle.FindStringSubmatch(m)[1]
			return `"fromRun":` + strconv.Quote(filepath.Join(dir, filepath.FromSlash(rel)))
		})
		subst[i] = withDefaultPanel(l)
	}
	var out bytes.Buffer
	if err := srv.Serve(strings.NewReader(strings.Join(subst, "\n")+"\n"), &out); err != nil {
		t.Fatalf("serve: %v", err)
	}
	var resps []map[string]any
	dec := json.NewDecoder(bytes.NewReader(out.Bytes()))
	for dec.More() {
		var m map[string]any
		if err := dec.Decode(&m); err != nil {
			t.Fatalf("decode response: %v", err)
		}
		resps = append(resps, m)
	}
	return resps
}

// serveStore runs a Server with a durable SessionStore (nil for none). A fresh Server sharing the
// store stands in for a restarted agent.
func serveStore(t *testing.T, mgr Reviewer, store SessionStore, lines ...string) []map[string]any {
	t.Helper()
	return runServer(t, &Server{Manager: mgr, Caps: review.SurfaceCaps{FileRead: true, FileWrite: true},
		Sessions: store, Adapters: harnessAdapters(t)}, lines...)
}

// serveCaps runs a server launched with --allow-writes, with explicit host capabilities and
// degrade policy.
func serveCaps(t *testing.T, mgr Reviewer, caps review.SurfaceCaps, degrade bool, lines ...string) []map[string]any {
	t.Helper()
	return serveWrites(t, mgr, caps, true, degrade, lines...)
}

// serveWrites is serveCaps with the --allow-writes grant stated explicitly.
func serveWrites(t *testing.T, mgr Reviewer, caps review.SurfaceCaps, allowWrites, degrade bool, lines ...string) []map[string]any {
	t.Helper()
	return runServer(t, &Server{Manager: mgr, Caps: caps, DegradeWhenModeUnavailable: degrade,
		AllowWrites: allowWrites, Adapters: harnessAdapters(t)}, lines...)
}

// recordReviewer records the mode and workspace the manager was called with, on both halves of
// Reviewer: a fromRun write turn reaches Remediate, never RunContext.
type recordReviewer struct {
	mode review.Mode
	ws   string
	// source is the substituted workspace, claimed as the source run's.
	source string
}

func (r *recordReviewer) setWorkspace(ws string) { r.source = ws }

func (r *recordReviewer) RunContext(ctx context.Context, req run.Request) (review.RunOutcome, error) {
	r.mode = req.Mode
	r.ws = req.Workspace
	return review.RunOutcome{Status: "stable", Mode: req.Mode, RunDir: "/tmp/run-x"}, nil
}

func (r *recordReviewer) ReadDecisionSetFor(_, handle string) (*run.StoredDecisionSet, string, error) {
	return stubDecisionSet(handle, r.source), "/artifacts/" + filepath.Base(handle), nil
}

func (r *recordReviewer) Remediate(_ context.Context, req run.RemediateRequest) (run.RemediateOutcome, error) {
	r.mode, r.ws = req.Mode, req.Workspace
	return run.RemediateOutcome{RunID: "run-remediate", RunDir: "/tmp/run-remediate", Mode: req.Mode}, nil
}

// fakeRemediator answers any handle with a remediable set and returns the outcome it was given.
type fakeRemediator struct {
	out    run.RemediateOutcome
	err    error
	source string
}

func (f *fakeRemediator) setWorkspace(ws string) { f.source = ws }

func (f *fakeRemediator) RunContext(_ context.Context, req run.Request) (review.RunOutcome, error) {
	return review.RunOutcome{Status: "stable", Mode: req.Mode, RunDir: "/tmp/run-x"}, nil
}

func (f *fakeRemediator) ReadDecisionSetFor(_, handle string) (*run.StoredDecisionSet, string, error) {
	return stubDecisionSet(handle, f.source), "/artifacts/" + filepath.Base(handle), nil
}

func (f *fakeRemediator) Remediate(_ context.Context, req run.RemediateRequest) (run.RemediateOutcome, error) {
	out := f.out
	out.Mode = req.Mode
	if out.RunDir == "" {
		out.RunDir = "/tmp/run-remediate"
	}
	return out, f.err
}

// A host without FileWrite requesting apply degrades to patch with a reason, and the manager
// runs with the capped mode.
func TestModeGating_ReadOnlyHost_ApplyDegradesToPatch(t *testing.T) {
	rec := &recordReviewer{}
	r := serveCaps(t, rec, review.SurfaceCaps{FileRead: true, DiffContext: true}, true,
		`{"jsonrpc":"2.0","id":1,"method":"review","params":{"workspace":"/ws","mode":"apply"}}`)
	res := result(t, r[0])
	if res["mode"] != "patch" {
		t.Errorf("effective mode = %v, want patch", res["mode"])
	}
	if res["modeDegraded"] != true || res["requestedMode"] != "apply" {
		t.Errorf("expected modeDegraded=true requestedMode=apply, got %v", res)
	}
	if rec.mode != review.ModePatch {
		t.Errorf("Manager received mode %q, want patch", rec.mode)
	}
}

// With degradation disabled, a too-high request fails with a usage error (before any run).
func TestModeGating_ReadOnlyHost_ApplyFailsWhenDegradeDisabled(t *testing.T) {
	rec := &recordReviewer{}
	r := serveCaps(t, rec, review.SurfaceCaps{FileRead: true, DiffContext: true}, false,
		`{"jsonrpc":"2.0","id":1,"method":"review","params":{"workspace":"/ws","mode":"apply"}}`)
	wantInvalidParams(t, r[0], "mode unavailable")
	if rec.mode != "" {
		t.Errorf("Manager must not run when the mode is rejected; got %q", rec.mode)
	}
}

// wantInvalidParams asserts resp is an invalid-params error whose message names the gate that refused
// it, so a refusal by some other gate does not pass.
func wantInvalidParams(t *testing.T, resp map[string]any, fragment string) {
	t.Helper()
	e := rpcErr(t, resp)
	if e["code"] != float64(codeInvalidParams) {
		t.Errorf("code = %v, want %d (invalid params): %v", e["code"], codeInvalidParams, e)
	}
	if msg, _ := e["message"].(string); !strings.Contains(msg, fragment) {
		t.Errorf("message %q does not name the refusing gate (%q)", msg, fragment)
	}
}

// An unknown mode is rejected before any run; the resolver does not validate modes.
func TestModeGating_UnknownModeRejected(t *testing.T) {
	rec := &recordReviewer{}
	r := serveCaps(t, rec, review.SurfaceCaps{FileRead: true, FileWrite: true, DiffContext: true}, true,
		`{"jsonrpc":"2.0","id":1,"method":"review","params":{"workspace":"/ws","mode":"bogus"}}`)
	wantInvalidParams(t, r[0], "invalid mode: bogus")
	if rec.mode != "" {
		t.Errorf("Manager must not run for an invalid mode; got %q", rec.mode)
	}
}

// A patch turn is always permitted: it changes no project content.
func TestModeGating_PatchIsAlwaysPermitted(t *testing.T) {
	rec := &recordReviewer{}
	r := serveWrites(t, rec, review.SurfaceCaps{FileRead: true}, false, true,
		`{"jsonrpc":"2.0","id":1,"method":"review","params":{"workspace":"/ws","mode":"patch"}}`)
	res := result(t, r[0])
	if res["mode"] != "patch" || res["modeDegraded"] != nil {
		t.Errorf("a patch turn must run as patch with no grant, got %v", res)
	}
	if rec.mode != review.ModePatch {
		t.Errorf("Manager received mode %q, want patch", rec.mode)
	}
}

// A write-capable host may request apply unchanged (no degrade).
func TestModeGating_WriteCapableHost_ApplyAllowed(t *testing.T) {
	rec := &recordReviewer{}
	r := serveCaps(t, rec, review.SurfaceCaps{FileRead: true, FileWrite: true, DiffContext: true}, true,
		`{"jsonrpc":"2.0","id":1,"method":"review","params":{"workspace":"/ws","fromRun":"/runs/prior-report-run","mode":"apply"}}`)
	res := result(t, r[0])
	if res["mode"] != "apply" {
		t.Errorf("effective mode = %v, want apply", res["mode"])
	}
	if res["modeDegraded"] != nil {
		t.Errorf("apply within capability must not degrade: %v", res)
	}
	if rec.mode != review.ModeApply {
		t.Errorf("Manager received mode %q, want apply", rec.mode)
	}
}

// initialize narrows capabilities from the host's clientCapabilities, which caps a later apply
// request.
func TestModeGating_InitializeNarrowsCapsFromHost(t *testing.T) {
	rec := &recordReviewer{}
	full := review.SurfaceCaps{WorkspaceRoot: true, FileRead: true, FileWrite: true, DiffContext: true, ArtifactDir: true}
	r := serveCaps(t, rec, full, true,
		`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":1,"clientCapabilities":{"fs":{"readTextFile":true,"writeTextFile":false}}}}`,
		`{"jsonrpc":"2.0","id":2,"method":"review","params":{"workspace":"/ws","mode":"apply"}}`)
	// The narrowing is not echoed in the result; the degraded apply below proves it.
	if result(t, r[0])["protocolVersion"] != float64(1) {
		t.Errorf("initialize should return protocolVersion 1, got %v", result(t, r[0])["protocolVersion"])
	}
	res := result(t, r[len(r)-1])
	if res["mode"] != "patch" || rec.mode != review.ModePatch {
		t.Errorf("apply should degrade to patch after host narrowed write cap; result=%v managerMode=%q", res, rec.mode)
	}
}

// session/load is not implemented and returns method-not-found.
func TestSessionLoad_MethodNotFound(t *testing.T) {
	r := serve(t, fakeReviewer{},
		`{"jsonrpc":"2.0","id":1,"method":"session/new"}`,
		`{"jsonrpc":"2.0","id":2,"method":"session/load","params":{"sessionId":"s-0001"}}`)
	if rpcErr(t, r[len(r)-1])["code"].(float64) != codeMethodNotFound {
		t.Errorf("session/load should be method-not-found (not implemented), got %v", r[len(r)-1])
	}
}

// materializeInline writes safe inline content to a temp workspace and rejects unsafe, excluded
// or empty maps without writing outside it.
func TestMaterializeInline(t *testing.T) {
	dir, err := materializeInline(map[string]string{"main.go": "package main\n", "sub/x.go": "package sub\n"}, workspace.Overrides{})
	if err != nil {
		t.Fatalf("materialize: %v", err)
	}
	defer os.RemoveAll(dir)
	if b, _ := os.ReadFile(filepath.Join(dir, "main.go")); string(b) != "package main\n" {
		t.Error("main.go not materialized")
	}
	if b, _ := os.ReadFile(filepath.Join(dir, "sub", "x.go")); string(b) != "package sub\n" {
		t.Error("sub/x.go not materialized")
	}
	// Rejected on every platform: traversal, POSIX-rooted, backslash-rooted, UNC, drive-letter,
	// excluded, empty-key and empty-map inputs.
	for name, files := range map[string]map[string]string{
		"empty-map":   {},
		"traversal":   {"../escape.go": "x"},
		"posix-root":  {"/etc/passwd": "x"},
		"posix-root2": {"/abs/x": "x"},
		"backslash":   {`\abs\x`: "x"},
		"unc":         {`\\server\share\x`: "x"},
		"drive":       {`C:\abs\x`: "x"},
		"excluded":    {".git/config": "x"},
		"empty-key":   {"": "x"},
	} {
		if _, err := materializeInline(files, workspace.Overrides{}); err == nil {
			t.Errorf("%s: expected an error", name)
		}
	}
	// Workspace overrides decide what an inline entry may be: an include re-admits a nested generic
	// directory, a top-level one and a protected name stay refused, and an exclude refuses an entry.
	ov := workspace.Overrides{Include: []string{"internal/build"}, Exclude: []string{"docs"}}
	included, err := materializeInline(map[string]string{"internal/build/gen.go": "package build\n"}, ov)
	if err != nil {
		t.Fatalf("an included nested generic directory must materialize: %v", err)
	}
	os.RemoveAll(included)
	for name, files := range map[string]map[string]string{
		"top-level generic": {"build/x.go": "x"},
		"nested protected":  {"internal/build/.git/config": "x"},
		"excluded by user":  {"docs/a.md": "x"},
	} {
		if dir, err := materializeInline(files, ov); err == nil {
			os.RemoveAll(dir)
			t.Errorf("%s: expected an error under the overrides", name)
		}
	}
}

// session/prompt rejects a request with both workspace and inlineWorkspace, and an unsafe inline
// path, before the manager runs.
func TestInlineWorkspace_RejectsAmbiguousAndUnsafe(t *testing.T) {
	rec := &recordReviewer{}
	r := serveCaps(t, rec, review.SurfaceCaps{FileRead: true, FileWrite: true, DiffContext: true}, true,
		`{"jsonrpc":"2.0","id":1,"method":"session/new"}`,
		`{"jsonrpc":"2.0","id":2,"method":"session/prompt","params":{"sessionId":"s-0001","workspace":"/ws","mode":"report","inlineWorkspace":{"main.go":"package main\n"}}}`)
	wantInvalidParams(t, r[len(r)-1], "either workspace or inlineWorkspace")
	if rec.mode != "" {
		t.Error("Manager must not run on an ambiguous prompt")
	}
	rec2 := &recordReviewer{}
	r2 := serveCaps(t, rec2, review.SurfaceCaps{FileRead: true}, true,
		`{"jsonrpc":"2.0","id":1,"method":"session/new"}`,
		`{"jsonrpc":"2.0","id":2,"method":"session/prompt","params":{"sessionId":"s-0001","mode":"report","inlineWorkspace":{"../escape.go":"x"}}}`)
	wantInvalidParams(t, r2[1], "invalid inlineWorkspace: unsafe path")
	if rec2.mode != "" {
		t.Error("Manager must not run on a rejected inline prompt")
	}
}

// An explicit empty inlineWorkspace is refused, never treated as absent: absent would fall back to the
// session cwd and review a tree the host did not send.
func TestInlineWorkspace_ExplicitEmptyIsRefused(t *testing.T) {
	cwd := t.TempDir()
	newSession := `{"jsonrpc":"2.0","id":1,"method":"session/new","params":{"cwd":` + strconv.Quote(cwd) + `}}`
	rec := &recordReviewer{}
	r := serveCaps(t, rec, review.SurfaceCaps{FileRead: true}, true, newSession,
		`{"jsonrpc":"2.0","id":2,"method":"session/prompt","params":{"sessionId":"s-0001","mode":"report","inlineWorkspace":{}}}`)
	wantInvalidParams(t, r[len(r)-1], "inlineWorkspace is empty")
	if rec.mode != "" {
		t.Error("an empty inlineWorkspace must not review the session cwd")
	}
	rec2 := &recordReviewer{}
	r2 := serveCaps(t, rec2, review.SurfaceCaps{FileRead: true}, true, newSession,
		`{"jsonrpc":"2.0","id":2,"method":"session/prompt","params":{"sessionId":"s-0001","workspace":`+strconv.Quote(cwd)+`,"mode":"report","inlineWorkspace":{}}}`)
	wantInvalidParams(t, r2[len(r2)-1], "either workspace or inlineWorkspace")
	if rec2.mode != "" {
		t.Error("workspace beside an empty inlineWorkspace must be refused as ambiguous")
	}
}

// A negative maxParallel is refused before the manager runs, as MCP and the CLI refuse it.
func TestMaxParallel_NegativeIsRefused(t *testing.T) {
	rec := &recordReviewer{}
	r := serveCaps(t, rec, review.SurfaceCaps{FileRead: true}, true,
		`{"jsonrpc":"2.0","id":1,"method":"session/new"}`,
		`{"jsonrpc":"2.0","id":2,"method":"session/prompt","params":{"sessionId":"s-0001","mode":"report","inlineWorkspace":{"main.go":"package main\n"},"_meta":{"reviewmesh":{"maxParallel":-1}}}}`)
	wantInvalidParams(t, r[len(r)-1], "maxParallel must not be negative")
	if rec.mode != "" {
		t.Error("the manager ran on a negative maxParallel")
	}
}

// A host that denies write permission for this prompt degrades apply to patch with a reason; the
// manager receives the capped mode.
func TestPermissionGate_DenyWriteDegradesApply(t *testing.T) {
	rec := &recordReviewer{}
	r := serveCaps(t, rec, review.SurfaceCaps{FileRead: true, FileWrite: true, DiffContext: true}, true,
		`{"jsonrpc":"2.0","id":1,"method":"session/new"}`,
		`{"jsonrpc":"2.0","id":2,"method":"session/prompt","params":{"sessionId":"s-0001","workspace":"/ws","mode":"apply","permissions":{"allowWrite":false}}}`)
	if sr := stopReasonOf(t, r[len(r)-1]); sr != "end_turn" {
		t.Errorf("session/prompt stopReason = %q, want end_turn", sr)
	}
	rm := promptMeta(t, r[len(r)-1])
	if rm["mode"] != "patch" {
		t.Errorf("effective mode = %v, want patch", rm["mode"])
	}
	if rm["modeDegraded"] != true {
		t.Errorf("expected modeDegraded=true, got %v", rm)
	}
	if rec.mode != review.ModePatch {
		t.Errorf("Manager received mode %q, want patch", rec.mode)
	}
}

// Denying patch permission caps to report.
func TestPermissionGate_DenyPatchDegradesToReport(t *testing.T) {
	rec := &recordReviewer{}
	r := serveCaps(t, rec, review.SurfaceCaps{FileRead: true, FileWrite: true, DiffContext: true}, true,
		`{"jsonrpc":"2.0","id":1,"method":"session/new"}`,
		`{"jsonrpc":"2.0","id":2,"method":"session/prompt","params":{"sessionId":"s-0001","workspace":"/ws","mode":"patch","permissions":{"allowPatch":false}}}`)
	if rm := promptMeta(t, r[len(r)-1]); rm["mode"] != "report" {
		t.Errorf("effective mode = %v, want report", rm["mode"])
	}
	if rec.mode != review.ModeReport {
		t.Errorf("Manager received mode %q, want report", rec.mode)
	}
}

// Explicit write permission lets apply proceed (no degrade).
func TestPermissionGate_AllowWriteApplyProceeds(t *testing.T) {
	rec := &recordReviewer{}
	r := serveCaps(t, rec, review.SurfaceCaps{FileRead: true, FileWrite: true, DiffContext: true}, true,
		`{"jsonrpc":"2.0","id":1,"method":"session/new"}`,
		`{"jsonrpc":"2.0","id":2,"method":"session/prompt","params":{"sessionId":"s-0001","workspace":"/ws","fromRun":"/runs/prior-report-run","mode":"apply","permissions":{"allowWrite":true}}}`)
	rm := promptMeta(t, r[len(r)-1])
	if rm["mode"] != "apply" || rm["modeDegraded"] != nil {
		t.Errorf("apply with write permission should proceed unchanged, got %v", rm)
	}
	if rec.mode != review.ModeApply {
		t.Errorf("Manager received mode %q, want apply", rec.mode)
	}
}

// With degradation disabled, a write-denied apply fails before the Manager runs.
func TestPermissionGate_DenyWriteFailsWhenDegradeDisabled(t *testing.T) {
	rec := &recordReviewer{}
	r := serveCaps(t, rec, review.SurfaceCaps{FileRead: true, FileWrite: true, DiffContext: true}, false,
		`{"jsonrpc":"2.0","id":1,"method":"session/new"}`,
		`{"jsonrpc":"2.0","id":2,"method":"session/prompt","params":{"sessionId":"s-0001","workspace":"/ws","mode":"apply","permissions":{"allowWrite":false}}}`)
	wantInvalidParams(t, r[len(r)-1], "mode unavailable")
	if rec.mode != "" {
		t.Error("Manager must not run when a permission-denied mode is rejected")
	}
}

// Without --allow-writes, an apply turn is refused before any run, with a message naming the grant
// and the patch turn that supplies the diff.
func TestWriteGrant_ApplyWithoutGrantIsRefused(t *testing.T) {
	rec := &recordReviewer{}
	r := serveWrites(t, rec, review.SurfaceCaps{FileRead: true, FileWrite: true, DiffContext: true},
		false, true,
		`{"jsonrpc":"2.0","id":1,"method":"session/new"}`,
		`{"jsonrpc":"2.0","id":2,"method":"session/prompt","params":{"sessionId":"s-0001","workspace":"/ws","mode":"apply"}}`)
	e := rpcErr(t, r[len(r)-1])
	if e["code"] != float64(codeInvalidParams) {
		t.Fatalf("code = %v, want %d — an apply without --allow-writes is refused, never degraded", e["code"], codeInvalidParams)
	}
	if data, _ := e["data"].(map[string]any); data["reasonCode"] != ReasonWritesNotGranted {
		t.Errorf("reasonCode = %v, want %s", data["reasonCode"], ReasonWritesNotGranted)
	}
	if msg, _ := e["message"].(string); !strings.Contains(msg, "--allow-writes") || !strings.Contains(msg, "patch") {
		t.Errorf("the refusal must name --allow-writes and the patch turn: %q", msg)
	}
	if rec.mode != "" {
		t.Errorf("the Manager must not run on a refused apply, got mode %q", rec.mode)
	}
}

// An omitted mode is report on the compatibility `review` method too, even when writes are granted.
func TestWriteGrant_OmittedModeIsReport(t *testing.T) {
	rec := &recordReviewer{}
	serveWrites(t, rec, review.SurfaceCaps{FileRead: true, FileWrite: true, DiffContext: true},
		true, true,
		`{"jsonrpc":"2.0","id":1,"method":"review","params":{"workspace":"/ws"}}`)
	if rec.mode != review.ModeReport {
		t.Errorf("Manager received mode %q, want report for an omitted mode", rec.mode)
	}
}

// With degradation disabled, the same apply is refused with a usage error naming the grant, before
// any run.
func TestWriteGrant_ApplyWithoutGrantFailsWhenDegradeDisabled(t *testing.T) {
	rec := &recordReviewer{}
	r := serveWrites(t, rec, review.SurfaceCaps{FileRead: true, FileWrite: true, DiffContext: true},
		false, false,
		`{"jsonrpc":"2.0","id":1,"method":"session/new"}`,
		`{"jsonrpc":"2.0","id":2,"method":"session/prompt","params":{"sessionId":"s-0001","workspace":"/ws","mode":"apply"}}`)
	e := rpcErr(t, r[len(r)-1])
	if e["code"].(float64) != codeInvalidParams {
		t.Errorf("error code = %v, want %d (invalid params)", e["code"], codeInvalidParams)
	}
	if msg, _ := e["message"].(string); !strings.Contains(msg, "--allow-writes") {
		t.Errorf("message = %q, want it to name --allow-writes", msg)
	}
	if rec.mode != "" {
		t.Errorf("Manager must not run when the capped mode is rejected; got %q", rec.mode)
	}
}

// With --allow-writes, an apply turn carrying a run handle is honored unchanged, and the turn
// discloses that aimesh performs the write.
func TestWriteGrant_GrantHonorsApply(t *testing.T) {
	rec := &recordReviewer{}
	r := serveWrites(t, rec, review.SurfaceCaps{FileRead: true, FileWrite: true, DiffContext: true},
		true, true,
		`{"jsonrpc":"2.0","id":1,"method":"session/new"}`,
		`{"jsonrpc":"2.0","id":2,"method":"session/prompt","params":{"sessionId":"s-0001","workspace":"/ws","fromRun":"/runs/prior-report-run","mode":"apply"}}`)
	rm := promptMeta(t, r[len(r)-1])
	if rm["mode"] != "apply" || rm["modeDegraded"] != nil {
		t.Errorf("a granted apply must run unchanged, got %v", rm)
	}
	if rm["writes"] != "aimesh" || rm["diffAvailable"] != true {
		t.Errorf("the turn must disclose writes=aimesh and diffAvailable=true, got %v", rm)
	}
	if rec.mode != review.ModeApply {
		t.Errorf("Manager received mode %q, want apply", rec.mode)
	}
}

// The grant never widens past the host: the narrowest of grant, capability and permission wins.
func TestWriteGrant_NeverWidensBeyondHostCapability(t *testing.T) {
	rec := &recordReviewer{}
	r := serveWrites(t, rec, review.SurfaceCaps{FileRead: true, DiffContext: true},
		true, true,
		`{"jsonrpc":"2.0","id":1,"method":"review","params":{"workspace":"/ws","mode":"apply"}}`)
	if res := result(t, r[0]); res["mode"] != "patch" {
		t.Errorf("effective mode = %v, want patch (a read-only host beats the write grant)", res["mode"])
	}
	if rec.mode != review.ModePatch {
		t.Errorf("Manager received mode %q, want patch", rec.mode)
	}
}

func result(t *testing.T, resp map[string]any) map[string]any {
	t.Helper()
	r, ok := resp["result"].(map[string]any)
	if !ok {
		t.Fatalf("expected a result, got %v", resp)
	}
	return r
}

func rpcErr(t *testing.T, resp map[string]any) map[string]any {
	t.Helper()
	e, ok := resp["error"].(map[string]any)
	if !ok {
		t.Fatalf("expected an error, got %v", resp)
	}
	return e
}

// promptMeta returns a PromptResponse's _meta.reviewmesh block.
func promptMeta(t *testing.T, resp map[string]any) map[string]any {
	t.Helper()
	meta, ok := result(t, resp)["_meta"].(map[string]any)
	if !ok {
		t.Fatalf("PromptResponse missing _meta, got %v", resp)
	}
	rm, ok := meta["reviewmesh"].(map[string]any)
	if !ok {
		t.Fatalf("PromptResponse missing _meta.reviewmesh, got %v", meta)
	}
	return rm
}

// stopReasonOf returns the ACP v1 stopReason of a PromptResponse result.
func stopReasonOf(t *testing.T, resp map[string]any) string {
	t.Helper()
	sr, _ := result(t, resp)["stopReason"].(string)
	return sr
}

// initialize returns an ACP v1 result: integer protocolVersion 1, agentCapabilities, authMethods
// and agentInfo, with no reviewmesh-internal capabilities.
func TestInitialize(t *testing.T) {
	r := serve(t, fakeReviewer{}, `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":1}}`)
	res := result(t, r[0])
	if res["protocolVersion"] != float64(1) {
		t.Errorf("protocolVersion must be numeric 1, got %#v", res["protocolVersion"])
	}
	if _, ok := res["agentCapabilities"].(map[string]any); !ok {
		t.Errorf("initialize must include agentCapabilities, got %v", res)
	}
	if _, ok := res["authMethods"]; !ok {
		t.Errorf("initialize must include authMethods, got %v", res)
	}
	if ai, ok := res["agentInfo"].(map[string]any); !ok || ai["name"] != "reviewmesh" {
		t.Errorf("initialize agentInfo.name should be reviewmesh, got %v", res["agentInfo"])
	}
	if res["capabilities"] != nil || res["serverInfo"] != nil {
		t.Errorf("ACP v1 initialize must not carry top-level capabilities/serverInfo, got %v", res)
	}
}

// initialize discloses who performs writes: agent without --allow-writes, aimesh with it. The diff
// is available either way.
func TestInitialize_DisclosesWhoWrites(t *testing.T) {
	line := `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":1}}`
	for _, tc := range []struct {
		allow bool
		want  string
	}{{false, "agent"}, {true, "aimesh"}} {
		r := serveWrites(t, fakeReviewer{}, review.SurfaceCaps{FileRead: true, FileWrite: true}, tc.allow, true, line)
		meta, _ := result(t, r[0])["_meta"].(map[string]any)
		rm, _ := meta["reviewmesh"].(map[string]any)
		if rm["writes"] != tc.want || rm["diffAvailable"] != true {
			t.Errorf("allowWrites=%v: initialize _meta.reviewmesh = %v, want writes=%s diffAvailable=true", tc.allow, rm, tc.want)
		}
	}
}

// agentCapabilities advertises only what is implemented: no session/load, text-only prompts, no MCP.
func TestInitialize_AgentCapabilitiesHonest(t *testing.T) {
	r := serve(t, fakeReviewer{}, `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":1}}`)
	ac := result(t, r[0])["agentCapabilities"].(map[string]any)
	if ac["loadSession"] != false {
		t.Errorf("loadSession should be false (durable cross-process load unsupported), got %v", ac["loadSession"])
	}
	pc, ok := ac["promptCapabilities"].(map[string]any)
	if !ok || pc["image"] != false || pc["audio"] != false || pc["embeddedContext"] != false {
		t.Errorf("promptCapabilities should be all-false (text-only), got %v", ac["promptCapabilities"])
	}
}

// A missing, non-numeric, non-integer or too-low protocolVersion is an error.
func TestInitialize_RejectsBadProtocolVersion(t *testing.T) {
	for _, params := range []string{`{}`, `{"protocolVersion":"0.1"}`, `{"protocolVersion":0.1}`, `{"protocolVersion":0}`} {
		r := serve(t, fakeReviewer{}, `{"jsonrpc":"2.0","id":1,"method":"initialize","params":`+params+`}`)
		wantInvalidParams(t, r[0], "unsupported or missing protocolVersion")
	}
}

// A higher client protocol version negotiates down to 1.
func TestInitialize_HigherVersionNegotiatesDown(t *testing.T) {
	r := serve(t, fakeReviewer{}, `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":2}}`)
	if result(t, r[0])["protocolVersion"] != float64(1) {
		t.Errorf("a higher client version should negotiate down to 1, got %v", result(t, r[0])["protocolVersion"])
	}
}

// A request shaped like Zed's initialize yields a valid ACP v1 result.
func TestInitialize_ZedSampleRequest(t *testing.T) {
	r := serve(t, fakeReviewer{}, `{"jsonrpc":"2.0","id":"zed-1","method":"initialize","params":{"protocolVersion":1,"clientCapabilities":{"fs":{"readTextFile":true,"writeTextFile":true},"terminal":true},"clientInfo":{"name":"zed","title":"Zed","version":"x.y.z"}}}`)
	res := result(t, r[0])
	if res["protocolVersion"] != float64(1) || res["agentCapabilities"] == nil {
		t.Errorf("Zed-shaped initialize should yield an ACP v1 result, got %v", res)
	}
}

func TestACP_SessionNewAndPrompt(t *testing.T) {
	mgr := fakeReviewer{out: review.RunOutcome{Status: "stable", Findings: []review.Finding{{ID: "F1"}}}}
	r := serve(t, mgr,
		`{"jsonrpc":"2.0","id":1,"method":"session/new"}`,
		`{"jsonrpc":"2.0","id":2,"method":"session/prompt","params":{"sessionId":"s-0001","workspace":"/ws","mode":"report"}}`)
	if sid, _ := result(t, r[0])["sessionId"].(string); sid == "" {
		t.Errorf("session/new should return a sessionId, got %v", r[0])
	}
	// ACP v1 PromptResponse: top-level stopReason; reviewmesh details under _meta.reviewmesh.
	if sr := stopReasonOf(t, r[len(r)-1]); sr != "end_turn" {
		t.Errorf("session/prompt stopReason = %q, want end_turn", sr)
	}
	rm := promptMeta(t, r[len(r)-1])
	if rm["status"] != "stable" || rm["findings"].(float64) != 1 {
		t.Errorf("session/prompt _meta.reviewmesh = %v", rm)
	}
}

// session/update notifications carry params {sessionId, update}, with the sessionUpdate
// discriminator and a text content block; reviewmesh details appear only under
// update._meta.reviewmesh.
func TestSessionUpdate_ACPv1Shape(t *testing.T) {
	// A write-denied apply degrades and emits mode_degraded synchronously, before the run, so the
	// notification is deterministic.
	r := serveCaps(t, &recordReviewer{}, review.SurfaceCaps{FileRead: true, FileWrite: true, DiffContext: true}, true,
		`{"jsonrpc":"2.0","id":1,"method":"session/new"}`,
		`{"jsonrpc":"2.0","id":2,"method":"session/prompt","params":{"sessionId":"s-0001","workspace":"/ws","mode":"apply","permissions":{"allowWrite":false}}}`)
	var found bool
	for _, resp := range r {
		if resp["method"] != "session/update" {
			continue
		}
		found = true
		p, _ := resp["params"].(map[string]any)
		if p["sessionId"] != "s-0001" {
			t.Errorf("session/update missing top-level params.sessionId, got %v", p)
		}
		for _, leaked := range []string{"eventType", "level", "message", "timestamp"} {
			if _, ok := p[leaked]; ok {
				t.Errorf("session/update must not carry top-level params.%s (ACP v1), got %v", leaked, p)
			}
		}
		upd, ok := p["update"].(map[string]any)
		if !ok {
			t.Fatalf("session/update missing params.update, got %v", p)
		}
		if upd["sessionUpdate"] != "agent_message_chunk" {
			t.Errorf("update.sessionUpdate = %v, want agent_message_chunk", upd["sessionUpdate"])
		}
		if c, ok := upd["content"].(map[string]any); !ok || c["type"] != "text" || c["text"] == nil {
			t.Errorf("update.content should be a text ContentBlock, got %v", upd["content"])
		}
		meta, _ := upd["_meta"].(map[string]any)
		rm, _ := meta["reviewmesh"].(map[string]any)
		if rm == nil || rm["eventType"] == nil {
			t.Errorf("reviewmesh event details should be under update._meta.reviewmesh, got %v", upd["_meta"])
		}
	}
	if !found {
		t.Error("expected at least one session/update notification")
	}
}

// Zed-shaped flow: initialize, session/new with cwd, then session/prompt without workspace yields
// ACP v1 notifications and a PromptResponse, run against the session cwd.
func TestACP_ZedFlow_SchemaShaped(t *testing.T) {
	rec := &recordReviewer{}
	cwd := t.TempDir()
	r := serve(t, rec,
		`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":1}}`,
		`{"jsonrpc":"2.0","id":2,"method":"session/new","params":{"cwd":`+strconv.Quote(cwd)+`,"mcpServers":[]}}`,
		`{"jsonrpc":"2.0","id":3,"method":"session/prompt","params":{"sessionId":"s-0001","prompt":[{"type":"text","text":"Use ReviewMesh to run a report-only review of README.md."}]}}`)
	last := r[len(r)-1]
	if sr := stopReasonOf(t, last); sr != "end_turn" {
		t.Errorf("Zed flow prompt stopReason = %q, want end_turn", sr)
	}
	if rec.ws != cwd {
		t.Errorf("Zed flow should run against the session cwd %q, got %q (prompt text must NOT be parsed for scope)", cwd, rec.ws)
	}
	// Any session/update emitted must carry params.update. Update ordering is covered by
	// TestACP_SessionPromptProgress; this in-process harness races EOF cancellation.
	for _, resp := range r {
		if resp["method"] == "session/update" {
			if _, ok := resp["params"].(map[string]any)["update"].(map[string]any); !ok {
				t.Errorf("Zed flow session/update must carry params.update, got %v", resp["params"])
			}
		}
	}
}

// Without a durable store, resume is not advertised and session/resume returns method-not-found.
// loadSession stays false either way.
func TestSessionResume_NotAdvertisedWithoutStore(t *testing.T) {
	r := serve(t, fakeReviewer{}, `{"jsonrpc":"2.0","id":1,"method":"session/resume","params":{"sessionId":"s-0001","cwd":"/ws"}}`)
	if rpcErr(t, r[0])["code"].(float64) != codeMethodNotFound {
		t.Errorf("session/resume without a store should be method-not-found, got %v", r[0])
	}
	ir := serve(t, fakeReviewer{}, `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":1}}`)
	ac := result(t, ir[0])["agentCapabilities"].(map[string]any)
	if _, ok := ac["sessionCapabilities"]; ok {
		t.Errorf("must not advertise sessionCapabilities without a store, got %v", ac)
	}
	if ac["loadSession"] != false {
		t.Errorf("loadSession must stay false (session/load mandates history replay), got %v", ac["loadSession"])
	}
}

// With a durable store, initialize advertises resume, and a new Server sharing the store resumes a
// persisted session and runs a prompt against its cwd. Resume returns an empty response.
func TestSessionResume_CrossInstanceDurable(t *testing.T) {
	store := NewFileSessionStore(t.TempDir())
	cwd := t.TempDir()

	rA := serveStore(t, &recordReviewer{}, store,
		`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":1}}`,
		`{"jsonrpc":"2.0","id":2,"method":"session/new","params":{"cwd":`+strconv.Quote(cwd)+`,"mcpServers":[]}}`)
	ac := result(t, rA[0])["agentCapabilities"].(map[string]any)
	sc, ok := ac["sessionCapabilities"].(map[string]any)
	if !ok {
		t.Fatalf("initialize with a store must advertise sessionCapabilities, got %v", ac)
	}
	if _, ok := sc["resume"].(map[string]any); !ok {
		t.Errorf("sessionCapabilities.resume should be an (empty) object, got %v", sc["resume"])
	}
	sid, _ := result(t, rA[1])["sessionId"].(string)
	if sid == "" {
		t.Fatal("session/new returned no sessionId")
	}

	recB := &recordReviewer{}
	rB := serveStore(t, recB, store,
		`{"jsonrpc":"2.0","id":1,"method":"session/resume","params":{"sessionId":"`+sid+`"}}`,
		`{"jsonrpc":"2.0","id":2,"method":"session/prompt","params":{"sessionId":"`+sid+`","prompt":[{"type":"text","text":"review"}]}}`)
	if _, isErr := rB[0]["error"]; isErr {
		t.Fatalf("session/resume should succeed, got %v", rB[0])
	}
	if res := result(t, rB[0]); len(res) != 0 { // ResumeSessionResponse: empty object, no history
		t.Errorf("ResumeSessionResponse should be an empty object, got %v", res)
	}
	if recB.ws != cwd {
		t.Errorf("resumed prompt should run against the restored cwd %q, got %q", cwd, recB.ws)
	}
}

// Resuming an unknown or malformed record is an error.
func TestSessionResume_UnknownAndMalformedError(t *testing.T) {
	r := serveStore(t, &recordReviewer{}, NewFileSessionStore(t.TempDir()),
		`{"jsonrpc":"2.0","id":1,"method":"session/resume","params":{"sessionId":"s-9999"}}`)
	if rpcErr(t, r[0])["code"].(float64) != codeInvalidParams {
		t.Errorf("resuming an unknown session should be invalid params, got %v", r[0])
	}
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "s-0001.json"), []byte("{not json"), 0o644); err != nil {
		t.Fatal(err)
	}
	r2 := serveStore(t, &recordReviewer{}, NewFileSessionStore(dir),
		`{"jsonrpc":"2.0","id":1,"method":"session/resume","params":{"sessionId":"s-0001"}}`)
	wantInvalidParams(t, r2[0], "cannot resume session")
}

// session/new persists only safe metadata: no prompt, model, file content or secrets.
func TestSessionNew_PersistsOnlySafeMetadata(t *testing.T) {
	dir, cwd := t.TempDir(), t.TempDir()
	r := serveStore(t, &recordReviewer{}, NewFileSessionStore(dir),
		`{"jsonrpc":"2.0","id":1,"method":"session/new","params":{"cwd":`+strconv.Quote(cwd)+`}}`)
	sid, _ := result(t, r[0])["sessionId"].(string)
	if sid == "" {
		t.Fatal("session/new returned no sessionId")
	}
	b, err := os.ReadFile(filepath.Join(dir, sid+".json"))
	if err != nil {
		t.Fatalf("session record not persisted: %v", err)
	}
	var rec map[string]any
	if err := json.Unmarshal(b, &rec); err != nil {
		t.Fatalf("persisted record not valid JSON: %v", err)
	}
	allowed := map[string]bool{"schemaVersion": true, "sessionId": true, "cwd": true, "createdAt": true, "updatedAt": true}
	for k := range rec {
		if !allowed[k] {
			t.Errorf("persisted record leaks non-metadata field %q", k)
		}
	}
	if rec["cwd"] != cwd {
		t.Errorf("persisted cwd = %v, want %q", rec["cwd"], cwd)
	}
}

// Progress display text ends in a newline while _meta.reviewmesh.message stays clean.
func TestProgressUpdate_DisplayNewlineCleanMeta(t *testing.T) {
	upd := acpProgressUpdate("run_started", "info", "review run started", "<TS>")
	if got := upd["content"].(map[string]any)["text"]; got != "review run started\n" {
		t.Errorf("display text should end with a newline, got %q", got)
	}
	rm := upd["_meta"].(map[string]any)["reviewmesh"].(map[string]any)
	if rm["message"] != "review run started" {
		t.Errorf("_meta.reviewmesh.message should stay clean (no newline), got %q", rm["message"])
	}
}

func TestACP_SessionPromptUnknownSession(t *testing.T) {
	// session/prompt with an id not created by session/new is rejected.
	r := serve(t, fakeReviewer{}, `{"jsonrpc":"2.0","id":1,"method":"session/prompt","params":{"sessionId":"never-created","workspace":"/ws","mode":"report"}}`)
	if rpcErr(t, r[0])["code"].(float64) != codeInvalidParams {
		t.Errorf("session/prompt with an unknown sessionId should be invalid params, got %v", r[0])
	}
}

// A session/prompt that omits workspace and mode runs against the session cwd in report mode.
func TestACP_SessionPrompt_UsesCwdFallback(t *testing.T) {
	rec := &recordReviewer{}
	cwd := t.TempDir()
	serve(t, rec,
		`{"jsonrpc":"2.0","id":1,"method":"session/new","params":{"cwd":`+strconv.Quote(cwd)+`,"mcpServers":[]}}`,
		`{"jsonrpc":"2.0","id":2,"method":"session/prompt","params":{"sessionId":"s-0001","prompt":[{"type":"text","text":"run a report-only review"}]}}`)
	if rec.ws != cwd {
		t.Errorf("session/prompt without workspace should use session cwd %q, got %q", cwd, rec.ws)
	}
	if rec.mode != review.ModeReport {
		t.Errorf("omitted session/prompt mode should default to report, got %q", rec.mode)
	}
}

// An explicit `workspace` on session/prompt overrides the stored session cwd.
func TestACP_SessionPrompt_ExplicitWorkspaceOverridesCwd(t *testing.T) {
	rec := &recordReviewer{}
	cwd, explicit := t.TempDir(), t.TempDir()
	serve(t, rec,
		`{"jsonrpc":"2.0","id":1,"method":"session/new","params":{"cwd":`+strconv.Quote(cwd)+`}}`,
		`{"jsonrpc":"2.0","id":2,"method":"session/prompt","params":{"sessionId":"s-0001","workspace":`+strconv.Quote(explicit)+`,"mode":"report"}}`)
	if rec.ws != explicit {
		t.Errorf("explicit workspace should override session cwd; got %q want %q", rec.ws, explicit)
	}
}

// With no cwd stored, a prompt that omits `workspace` is refused: nothing is inferred from where
// the agent process started.
func TestACP_SessionPrompt_NoWorkspaceAndNoCwdIsRefused(t *testing.T) {
	rec := &recordReviewer{}
	r := serve(t, rec,
		`{"jsonrpc":"2.0","id":1,"method":"session/new"}`,
		`{"jsonrpc":"2.0","id":2,"method":"session/prompt","params":{"sessionId":"s-0001","mode":"report"}}`)
	e := rpcErr(t, r[len(r)-1])
	if e["code"].(float64) != codeInvalidParams {
		t.Errorf("code = %v, want %d", e["code"], codeInvalidParams)
	}
	if msg, _ := e["message"].(string); !strings.Contains(msg, "workspace is required") {
		t.Errorf("message = %q, want \"workspace is required\"", msg)
	}
	if rec.ws != "" {
		t.Errorf("the Manager ran with %q; a turn with no declared workspace must not run", rec.ws)
	}
}

// A prompt workspace must be absolute: this agent shares no working directory with its host.
func TestACP_SessionPrompt_RelativeWorkspaceIsRefused(t *testing.T) {
	rec := &recordReviewer{}
	r := serve(t, rec,
		`{"jsonrpc":"2.0","id":1,"method":"session/new"}`,
		`{"jsonrpc":"2.0","id":2,"method":"session/prompt","params":{"sessionId":"s-0001","workspace":"project","mode":"report"}}`)
	e := rpcErr(t, r[len(r)-1])
	data, _ := e["data"].(map[string]any)
	if data["reasonCode"] != ReasonCallPathRelative {
		t.Errorf("data = %v, want reasonCode %q", e["data"], ReasonCallPathRelative)
	}
	if rec.ws != "" {
		t.Errorf("the Manager ran with %q; a relative workspace must be refused", rec.ws)
	}
}

// A relative session cwd is refused when the session is created, so no session can fall back to it.
func TestACP_SessionNew_RelativeCwdIsRefused(t *testing.T) {
	rec := &recordReviewer{}
	r := serve(t, rec,
		`{"jsonrpc":"2.0","id":1,"method":"session/new","params":{"cwd":"project"}}`)
	e := rpcErr(t, r[len(r)-1])
	data, _ := e["data"].(map[string]any)
	if data["reasonCode"] != ReasonCallPathRelative {
		t.Errorf("data = %v, want reasonCode %q", e["data"], ReasonCallPathRelative)
	}
	if rec.ws != "" {
		t.Errorf("the Manager ran with %q; a relative session cwd must be refused", rec.ws)
	}
}

// The Zed prompt-array shape is accepted (not rejected); its content is not parsed for scope.
func TestACP_SessionPrompt_AcceptsPromptArray(t *testing.T) {
	rec := &recordReviewer{}
	cwd := t.TempDir()
	r := serve(t, rec,
		`{"jsonrpc":"2.0","id":1,"method":"session/new","params":{"cwd":`+strconv.Quote(cwd)+`}}`,
		`{"jsonrpc":"2.0","id":2,"method":"session/prompt","params":{"sessionId":"s-0001","prompt":[{"type":"text","text":"Use ReviewMesh to run a report-only review of README.md. Do not modify files."}]}}`)
	if r[1]["error"] != nil {
		t.Errorf("a Zed prompt array must be accepted, got error %v", r[1]["error"])
	}
}

func TestACP_SessionCancelInFlight(t *testing.T) {
	mgr := fakeReviewer{block: true, out: review.RunOutcome{Status: "stable"}}
	r := serve(t, mgr,
		`{"jsonrpc":"2.0","id":0,"method":"session/new"}`,
		`{"jsonrpc":"2.0","id":1,"method":"session/prompt","params":{"sessionId":"s-0001","workspace":"/ws","mode":"report"}}`,
		`{"jsonrpc":"2.0","id":2,"method":"session/cancel","params":{"sessionId":"s-0001"}}`)
	var sawCancelled, sawAck bool
	for _, resp := range r {
		if res, ok := resp["result"].(map[string]any); ok {
			// The cancelled prompt's response has stopReason "cancelled".
			if res["stopReason"] == "cancelled" {
				sawCancelled = true
			}
			if res["cancelled"] == true { // session/cancel ack
				sawAck = true
			}
		}
	}
	if !sawCancelled || !sawAck {
		t.Errorf("session/cancel should make the in-flight prompt respond stopReason=cancelled + ack; cancelled=%v ack=%v", sawCancelled, sawAck)
	}
}

func TestACP_SessionBusyRejectsConcurrentPrompt(t *testing.T) {
	// A second prompt for a session with a run in flight is rejected.
	mgr := fakeReviewer{block: true, out: review.RunOutcome{Status: "stable"}}
	r := serve(t, mgr,
		`{"jsonrpc":"2.0","id":0,"method":"session/new"}`,
		`{"jsonrpc":"2.0","id":1,"method":"session/prompt","params":{"sessionId":"s-0001","workspace":"/ws","mode":"report"}}`,
		`{"jsonrpc":"2.0","id":2,"method":"session/prompt","params":{"sessionId":"s-0001","workspace":"/ws","mode":"report"}}`,
		`{"jsonrpc":"2.0","id":3,"method":"session/cancel","params":{"sessionId":"s-0001"}}`)
	var sawBusy bool
	for _, resp := range r {
		if e, ok := resp["error"].(map[string]any); ok && e["code"].(float64) == codeInvalidRequest {
			sawBusy = true
		}
	}
	if !sawBusy {
		t.Errorf("a concurrent prompt for a busy session should be rejected with invalid-request; got %v", r)
	}
}

func TestReviewReport(t *testing.T) {
	mgr := fakeReviewer{out: review.RunOutcome{Status: "stable", Findings: []review.Finding{{ID: "F1"}}}}
	r := serve(t, mgr, `{"jsonrpc":"2.0","id":2,"method":"review","params":{"workspace":"/ws","mode":"report"}}`)
	res := result(t, r[0])
	if res["status"] != "stable" || res["findings"].(float64) != 1 {
		t.Errorf("review report result = %v", res)
	}
}

func TestReviewPatchHasArtifact(t *testing.T) {
	// Every write window's receipt path is projected, in write order, resolved against the run directory.
	mgr := fakeReviewer{out: review.RunOutcome{Status: "stable", RunDir: "/runs/r1",
		PatchArtifacts: []string{"patches/changes.patch", "patches/cycle-2/changes.patch"}}}
	r := serve(t, mgr, `{"jsonrpc":"2.0","id":3,"method":"review","params":{"workspace":"/ws","mode":"patch"}}`)
	res := result(t, r[0])
	got, _ := res["patchArtifacts"].([]any)
	want := []string{
		filepath.Join("/runs/r1", "patches", "changes.patch"),
		filepath.Join("/runs/r1", "patches", "cycle-2", "changes.patch"),
	}
	if len(got) != len(want) || got[0] != want[0] || got[1] != want[1] {
		t.Errorf("patchArtifacts = %v, want %v", res["patchArtifacts"], want)
	}
}

func TestReviewPatchWithoutChangesNamesNoArtifact(t *testing.T) {
	// A write run that changed nothing recorded no patch, so it names none.
	mgr := fakeReviewer{out: review.RunOutcome{Status: "stable", RunDir: "/runs/r1"}}
	r := serve(t, mgr, `{"jsonrpc":"2.0","id":3,"method":"review","params":{"workspace":"/ws","mode":"patch"}}`)
	res := result(t, r[0])
	if v, ok := res["patchArtifacts"]; ok {
		t.Errorf("a run with no patch should name none, got %v", v)
	}
}

func TestReviewHaltMapsToError(t *testing.T) {
	mgr := fakeReviewer{err: fault.New(fault.Model, "identity unverified").WithHalt("E")}
	r := serve(t, mgr, `{"jsonrpc":"2.0","id":4,"method":"review","params":{"workspace":"/ws","mode":"report"}}`)
	e := rpcErr(t, r[0])
	if e["code"].(float64) != codeReviewHalt {
		t.Errorf("error code = %v, want %d", e["code"], codeReviewHalt)
	}
	data := e["data"].(map[string]any)
	if data["exitCode"].(float64) != float64(fault.Model) {
		t.Errorf("error data exitCode = %v, want %d", data["exitCode"], fault.Model)
	}
}

func TestParseError(t *testing.T) {
	r := serve(t, fakeReviewer{}, `this is not json`)
	if rpcErr(t, r[0])["code"].(float64) != codeParse {
		t.Errorf("expected parse error %d", codeParse)
	}
}

func TestMethodNotFound(t *testing.T) {
	r := serve(t, fakeReviewer{}, `{"jsonrpc":"2.0","id":5,"method":"frobnicate"}`)
	if rpcErr(t, r[0])["code"].(float64) != codeMethodNotFound {
		t.Errorf("expected method-not-found %d", codeMethodNotFound)
	}
}

func TestReviewMissingWorkspace(t *testing.T) {
	r := serve(t, fakeReviewer{}, `{"jsonrpc":"2.0","id":6,"method":"review","params":{"mode":"report"}}`)
	if rpcErr(t, r[0])["code"].(float64) != codeInvalidParams {
		t.Errorf("expected invalid-params %d", codeInvalidParams)
	}
}

func TestCancelNoActiveReturnsAck(t *testing.T) {
	r := serve(t, fakeReviewer{}, `{"jsonrpc":"2.0","id":7,"method":"cancel","params":{"id":1}}`)
	res := result(t, r[0])
	if res["cancelled"] != false {
		t.Errorf("cancel with no matching in-flight id should ack cancelled:false, got %v", res)
	}
}

func TestNotificationsGetNoResponse(t *testing.T) {
	// Requests without an id member are notifications and get no response.
	r := serve(t, fakeReviewer{out: review.RunOutcome{Status: "stable"}},
		`{"jsonrpc":"2.0","method":"initialize"}`,
		`{"jsonrpc":"2.0","method":"review","params":{"workspace":"/ws","mode":"report"}}`,
		`{"jsonrpc":"2.0","method":"frobnicate"}`)
	if len(r) != 0 {
		t.Errorf("notifications must not produce responses, got %v", r)
	}
}

func TestIDNullGetsResponse(t *testing.T) {
	// `id: null` is an identifier, not a notification, so it gets a response.
	r := serve(t, fakeReviewer{}, `{"jsonrpc":"2.0","id":null,"method":"initialize","params":{"protocolVersion":1}}`)
	if len(r) != 1 {
		t.Fatalf("id:null should get exactly one response, got %v", r)
	}
	if _, ok := r[0]["result"]; !ok {
		t.Errorf("id:null initialize should return a result: %v", r[0])
	}
}

func TestBatchRequestRejected(t *testing.T) {
	r := serve(t, fakeReviewer{}, `[{"jsonrpc":"2.0","id":1,"method":"initialize"}]`)
	if rpcErr(t, r[0])["code"].(float64) != codeInvalidRequest {
		t.Errorf("batch array should be invalid-request %d", codeInvalidRequest)
	}
}

func TestContentLengthFramingRoundTrip(t *testing.T) {
	body := `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":1}}`
	in := "Content-Length: " + itoa(len(body)) + "\r\n\r\n" + body
	srv := &Server{Manager: fakeReviewer{}, Framing: FramingContentLength}
	var out bytes.Buffer
	if err := srv.Serve(strings.NewReader(in), &out); err != nil {
		t.Fatalf("serve: %v", err)
	}
	// The response must be Content-Length framed and parse back to a result.
	got := out.String()
	if !strings.HasPrefix(got, "Content-Length: ") {
		t.Fatalf("response not Content-Length framed: %q", got)
	}
	_, after, ok := strings.Cut(got, "\r\n\r\n")
	if !ok {
		t.Fatal("no header terminator in response")
	}
	var resp map[string]any
	if err := json.Unmarshal([]byte(after), &resp); err != nil {
		t.Fatalf("decode body: %v", err)
	}
	if _, ok := resp["result"]; !ok {
		t.Errorf("expected a result, got %v", resp)
	}
}

func TestContentLengthFramer_MalformedHeader(t *testing.T) {
	f := NewFramer(FramingContentLength, strings.NewReader("NotAHeader\r\n\r\n"), &bytes.Buffer{})
	if _, err := f.ReadMessage(); err == nil {
		t.Error("a malformed header must return a transport error")
	}
}

func TestNewlineFramer_PartialThenComplete(t *testing.T) {
	// Two messages split oddly across the stream still read as two messages.
	in := "{\"a\":1}\n{\"b\":2}\n"
	// One byte per read, so each message arrives in pieces.
	f := NewFramer(FramingNewline, iotest.OneByteReader(strings.NewReader(in)), &bytes.Buffer{})
	m1, err := f.ReadMessage()
	if err != nil || string(m1) != `{"a":1}` {
		t.Fatalf("msg1 = %q err=%v", m1, err)
	}
	m2, _ := f.ReadMessage()
	if string(m2) != `{"b":2}` {
		t.Fatalf("msg2 = %q", m2)
	}
}

func TestCancelInFlightReview(t *testing.T) {
	mgr := fakeReviewer{block: true, out: review.RunOutcome{Status: "stable"}}
	r := serve(t, mgr,
		`{"jsonrpc":"2.0","id":1,"method":"review","params":{"workspace":"/ws","mode":"report"}}`,
		`{"jsonrpc":"2.0","id":99,"method":"cancel","params":{"id":1}}`)
	var sawCancelled, sawAck bool
	for _, resp := range r {
		if res, ok := resp["result"].(map[string]any); ok {
			if res["status"] == "cancelled" {
				sawCancelled = true
			}
			if res["cancelled"] == true {
				sawAck = true
			}
		}
	}
	if !sawCancelled {
		t.Error("the in-flight review should return a cancelled result")
	}
	if !sawAck {
		t.Error("cancel should acknowledge cancelled:true")
	}
}

func itoa(n int) string { return strconv.Itoa(n) }

// enteringReviewer signals when a review is in flight, then blocks until it is cancelled.
type enteringReviewer struct {
	noRemediation
	entered chan struct{}
}

func (e *enteringReviewer) RunContext(ctx context.Context, r run.Request) (review.RunOutcome, error) {
	close(e.entered)
	<-ctx.Done()
	return review.RunOutcome{Mode: r.Mode, RunDir: "/tmp/run-x"}, ctx.Err()
}

func TestServe_EOFWithBlockedReviewDoesNotHang(t *testing.T) {
	// A real workspace and a launched adapter, so the review actually starts and blocks; a request
	// refused before spend would never be in flight, and the test requires that it was.
	ws := t.TempDir()
	rv := &enteringReviewer{entered: make(chan struct{})}
	srv := &Server{Manager: rv, Adapters: harnessAdapters(t)}
	line := withDefaultPanel(`{"jsonrpc":"2.0","id":1,"method":"review","params":{"workspace":` + strconv.Quote(ws) + `}}`)
	done := make(chan error, 1)
	go func() {
		done <- srv.Serve(strings.NewReader(line+"\n"), &bytes.Buffer{})
	}()
	select {
	case <-done: // cancelAll on return unblocked the in-flight review
	case <-time.After(5 * time.Second):
		t.Fatal("Serve hung on EOF with a blocked in-flight review")
	}
	select {
	case <-rv.entered:
	default:
		t.Fatal("Serve returned without the review ever being in flight, so the test exercised no cancellation")
	}
}

// bodyGuard serves a header, then fails the test if anything reads past it: a framer that honours its
// length limit refuses before reading the body.
type bodyGuard struct {
	t      *testing.T
	header *strings.Reader
}

func (g *bodyGuard) Read(p []byte) (int, error) {
	if g.header.Len() > 0 {
		return g.header.Read(p)
	}
	g.t.Error("the framer read the body of a message whose Content-Length exceeds the limit")
	return 0, io.EOF
}

func TestContentLengthFramer_RejectsHugeLength(t *testing.T) {
	in := &bodyGuard{t: t, header: strings.NewReader("Content-Length: 999999999\r\n\r\n")}
	f := NewFramer(FramingContentLength, in, &bytes.Buffer{})
	_, err := f.ReadMessage()
	if err == nil || !strings.Contains(err.Error(), "exceeds") {
		t.Errorf("an oversized Content-Length must be refused by the limit before allocation, got %v", err)
	}
}

// endlessReader never ends a line and never reaches EOF, so only a bounded header read can return.
type endlessReader struct{}

func (endlessReader) Read(p []byte) (int, error) {
	for i := range p {
		p[i] = 'A'
	}
	return len(p), nil
}

func TestContentLengthFramer_RejectsHugeHeader(t *testing.T) {
	f := NewFramer(FramingContentLength, endlessReader{}, &bytes.Buffer{})
	done := make(chan error, 1)
	go func() {
		_, err := f.ReadMessage()
		done <- err
	}()
	select {
	case err := <-done:
		if err == nil || !strings.Contains(err.Error(), "header line exceeds") {
			t.Errorf("an oversized header line must be refused by the limit, got %v", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("the header read is unbounded: an endless header line never returned")
	}
}

func TestExitStopsCleanly(t *testing.T) {
	r := serve(t, fakeReviewer{}, `{"jsonrpc":"2.0","method":"exit"}`)
	if len(r) != 0 {
		t.Errorf("exit should produce no response, got %v", r)
	}
}
