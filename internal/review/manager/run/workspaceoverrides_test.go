package run

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/Tim-Butterfield/aimesh/internal/calllabel"
	"github.com/Tim-Butterfield/aimesh/internal/fault"
	"github.com/Tim-Butterfield/aimesh/internal/review"
	"github.com/Tim-Butterfield/aimesh/internal/review/access/config"
	"github.com/Tim-Butterfield/aimesh/internal/workspace"
	"github.com/Tim-Butterfield/modelcall"
)

// genScript reports one finding on internal/build/gen.go, adjudicates every finding valid, and
// remediates with an anchored fix to that file. It records the reviewer prompts.
type genScript struct {
	mu      sync.Mutex
	prompts []string
}

func (s *genScript) Name() string              { return "gen" }
func (s *genScript) Available() (bool, string) { return true, "gen script (test)" }

func (s *genScript) Invoke(ctx context.Context, c modelcall.Call) (modelcall.Result, error) {
	res := func(js string) (modelcall.Result, error) {
		return judged(c, modelcall.Result{ExitCode: 0, Stdout: []byte(js)}, review.EvidenceEnvelope, c.Model)
	}
	role, phase := calllabel.Role(ctx), calllabel.Phase(ctx)
	switch review.Phase(phase) {
	case review.PhaseAdjudicate:
		var adj []string
		for _, id := range findingIDsInPrompt(c.Prompt) {
			adj = append(adj, fmt.Sprintf(`{"findingId":%q,"validity":"valid","decisionState":"applied","reasoning":"scripted"}`, id))
		}
		return res(`{"schemaVersion":1,"role":"author_remediator","phase":"semantic_adjudicate","adjudications":[` +
			strings.Join(adj, ",") + `]}`)
	case review.PhaseRemediate:
		return res(`{"schemaVersion":1,"role":"author_remediator","phase":"semantic_remediate","file":"internal/build/gen.go","edits":[{"file":"internal/build/gen.go","anchor":"func Gen() {}","replacement":"func Gen() { /* fixed */ }"}]}`)
	}
	s.mu.Lock()
	s.prompts = append(s.prompts, c.Prompt)
	s.mu.Unlock()
	return res(fmt.Sprintf(`{"schemaVersion":1,"role":%q,"phase":%q,"summary":"s","verdict":"request_changes","findings":[{"id":"G1","kind":"fail","severity":"high","title":"generated issue","file":"internal/build/gen.go","location":"3","source":"reviewer"}]}`,
		role, phase))
}

// genManager wires reviewer and author_remediator to one genScript under the "gen" profile, with the
// configured workspace section ws and the "ci" ceiling raised to apply.
func genManager(t *testing.T, s *genScript, ws *config.Workspace) *Manager {
	t.Helper()
	t.Setenv("AIMESH_HOME", t.TempDir())
	cfg := config.Default()
	cfg.Adapters["gen"] = config.Adapter{ModelIdentity: "invocation_tag"}
	cfg.ModelCatalog["gen-model"] = config.CatalogEntry{
		Provider: "x", CanonicalModel: "gm",
		Adapters: map[string]config.AdapterModel{"gen": {ModelArg: "gm"}},
	}
	cfg.Profiles["gen"] = config.Profile{Description: "gen script", AdapterPreference: []string{"gen"}, Lanes: map[string]config.Lane{
		"reviewer":          {Execution: "adapter", Adapter: "gen", Model: "gen-model"},
		"author_remediator": {Execution: "host", Adapter: "gen", Model: "gen-model"},
	}}
	cfg.Surfaces.DefaultModeBySurface["ci"] = string(review.ModeApply)
	cfg.Workspace = ws
	return &Manager{
		Cfg: cfg, Adapters: map[string]modelcall.Adapter{"gen": s},
		ArtifactDir: t.TempDir(), TempBase: t.TempDir(),
	}
}

// genWorkspace holds an ordinary file, a nested generic directory and a top-level one.
func genWorkspace(t *testing.T) string {
	t.Helper()
	ws := t.TempDir()
	mustWrite(t, filepath.Join(ws, "main.go"), "package main\n\nfunc main() {}\n")
	mustWrite(t, filepath.Join(ws, "internal", "build", "gen.go"), "package build\n\nfunc Gen() {}\n")
	mustWrite(t, filepath.Join(ws, "build", "out.go"), "package out\n")
	mustWrite(t, filepath.Join(ws, "docs", "guide.md"), "# guide\n")
	return ws
}

func withheldPath(out []review.WithheldFile, path string) (review.WithheldFile, bool) {
	for _, w := range out {
		if w.Path == path {
			return w, true
		}
	}
	return review.WithheldFile{}, false
}

// TestWorkspaceOverrides_IncludeReachesThePromptAndFromRunUsesTheRecordedOverrides: a configured
// include shows the nested generic directory to reviewers (and leaves the top-level one out), the
// report run records the overrides on its decision set, and a fromRun write reaches the included file
// only under those recorded overrides.
func TestWorkspaceOverrides_IncludeReachesThePromptAndFromRunUsesTheRecordedOverrides(t *testing.T) {
	s := &genScript{}
	m := genManager(t, s, &config.Workspace{Include: []string{"internal/build"}})
	ws := genWorkspace(t)
	out, err := m.RunContext(context.Background(), Request{Workspace: ws, Mode: review.ModeReport, Surface: "ci", Profile: "gen"})
	if err != nil {
		t.Fatalf("report: %v", err)
	}
	if !slices.Contains(out.ShownFiles, "internal/build/gen.go") || slices.Contains(out.ShownFiles, "build/out.go") {
		t.Errorf("shown = %q, want internal/build/gen.go in and build/out.go out", out.ShownFiles)
	}
	if !strings.Contains(strings.Join(s.prompts, "\n"), "func Gen() {}") {
		t.Error("the included file's content never reached a reviewer prompt")
	}
	if w, ok := withheldPath(out.Withheld, "internal/build"); ok {
		t.Errorf("a re-included directory must produce no caveat: %+v", w)
	}

	set, _, rerr := m.ReadDecisionSet(out.RunDir)
	if rerr != nil {
		t.Fatalf("read decision set: %v", rerr)
	}
	if set.WorkspaceOverrides == nil || !slices.Equal(set.WorkspaceOverrides.Include, []string{"internal/build"}) {
		t.Fatalf("the decision set must record the effective overrides, got %+v", set.WorkspaceOverrides)
	}
	id, berr := set.BindWorkspace()
	if berr != nil {
		t.Fatalf("bind: %v", berr)
	}
	remediate := func(mode review.Mode, ov workspace.Overrides) RemediateOutcome {
		t.Helper()
		rem, merr := m.Remediate(context.Background(), RemediateRequest{
			Workspace: set.Workspace, WorkspaceIdentity: id, Mode: mode, Surface: "ci",
			Profile: set.Profile, SourceRunID: set.RunID, Findings: set.Findings, Decisions: set.Decisions,
			Shown: set.ShownSet(), BaseHashes: set.BaseHashes, WorkspaceOverrides: ov,
		})
		if merr != nil {
			t.Fatalf("remediate (%s): %v", mode, merr)
		}
		return rem
	}
	// Control: without the recorded overrides the write window cannot reach the file.
	if rem := remediate(review.ModePatch, workspace.Overrides{}); rem.Applied() != 0 {
		t.Errorf("without the recorded overrides nothing under internal/build may be written, applied=%d", rem.Applied())
	}
	rem := remediate(review.ModeApply, set.Exclusions())
	if rem.Applied() != 1 {
		t.Fatalf("applied = %d, want 1 under the recorded overrides (receipt %+v)", rem.Applied(), rem.Receipt.NotApplied)
	}
	if got := read(t, filepath.Join(ws, "internal", "build", "gen.go")); !strings.Contains(got, "/* fixed */") {
		t.Errorf("the included file was not written: %s", got)
	}
}

// TestWorkspaceOverrides_WithoutIncludeTheNestedDirectoryIsCaveated: the same tree with no overrides
// keeps internal/build from reviewers and names the setting that brings it back; the top-level build
// directory stays silent.
func TestWorkspaceOverrides_WithoutIncludeTheNestedDirectoryIsCaveated(t *testing.T) {
	m := genManager(t, &genScript{}, nil)
	out, err := m.RunContext(context.Background(), Request{Workspace: genWorkspace(t), Mode: review.ModeReport, Surface: "ci", Profile: "gen"})
	if err != nil {
		t.Fatalf("report: %v", err)
	}
	if slices.Contains(out.ShownFiles, "internal/build/gen.go") {
		t.Errorf("without an include internal/build must not be shown: %q", out.ShownFiles)
	}
	w, ok := withheldPath(out.Withheld, "internal/build")
	if !ok || !strings.Contains(w.Detail, "workspace.include") {
		t.Errorf("want a caveat on internal/build naming workspace.include, got %+v (all: %+v)", w, out.Withheld)
	}
	if w, ok := withheldPath(out.Withheld, "build"); ok {
		t.Errorf("a top-level generic directory is excluded silently: %+v", w)
	}
}

// TestWorkspaceOverrides_ApplyRunWritesAnIncludedFile: a full apply cycle commits an edit under the
// included directory.
func TestWorkspaceOverrides_ApplyRunWritesAnIncludedFile(t *testing.T) {
	m := genManager(t, &genScript{}, nil)
	ws := genWorkspace(t)
	out, err := m.RunContext(context.Background(), Request{
		Workspace: ws, Mode: review.ModeApply, Surface: "ci", Profile: "gen",
		WorkspaceOverrides: &workspace.Overrides{Include: []string{"internal/build"}},
	})
	if err != nil {
		t.Fatalf("apply: %v", err)
	}
	if out.Applied == 0 {
		t.Fatalf("nothing applied: %+v", out.Decisions)
	}
	if got := read(t, filepath.Join(ws, "internal", "build", "gen.go")); !strings.Contains(got, "/* fixed */") {
		t.Errorf("the included file was not written: %s", got)
	}
}

// TestWorkspaceOverrides_ScopeSelectsAnIncludedPath: --path naming an included directory selects its
// files; without the include it selects nothing and is refused.
func TestWorkspaceOverrides_ScopeSelectsAnIncludedPath(t *testing.T) {
	ws := genWorkspace(t)
	sc := Scope{Paths: []string{"internal/build"}}
	got, err := sc.Resolve(context.Background(), ws, workspace.Overrides{Include: []string{"internal/build"}})
	if err != nil || !got["internal/build/gen.go"] {
		t.Fatalf("with the include the selector must select internal/build/gen.go, got %v, %v", got, err)
	}
	if _, err := sc.Resolve(context.Background(), ws, workspace.Overrides{}); fault.ReasonOf(err) != ReasonScopeEmpty {
		t.Errorf("without the include the selector must select nothing, got %v", err)
	}
	// An exclude removes a path from every selector.
	if _, err := (Scope{Paths: []string{"docs"}}).Resolve(context.Background(), ws, workspace.Overrides{Exclude: []string{"docs"}}); fault.ReasonOf(err) != ReasonScopeEmpty {
		t.Errorf("an excluded path must not be selectable, got %v", err)
	}

	m := genManager(t, &genScript{}, &config.Workspace{Include: []string{"internal/build"}})
	out, err := m.RunContext(context.Background(), Request{Workspace: ws, Mode: review.ModeReport, Surface: "ci", Profile: "gen", Scope: sc})
	if err != nil {
		t.Fatalf("scoped report: %v", err)
	}
	if !slices.Equal(out.ShownFiles, []string{"internal/build/gen.go"}) {
		t.Errorf("shown = %q, want only internal/build/gen.go", out.ShownFiles)
	}
}

// TestWorkspaceOverrides_ExcludeNarrowsWithoutCaveat: an exclude keeps the path from reviewers and is
// not reported, because the user asked for it.
func TestWorkspaceOverrides_ExcludeNarrowsWithoutCaveat(t *testing.T) {
	m := genManager(t, &genScript{}, &config.Workspace{Exclude: []string{"docs"}})
	out, err := m.RunContext(context.Background(), Request{Workspace: genWorkspace(t), Mode: review.ModeReport, Surface: "ci", Profile: "gen"})
	if err != nil {
		t.Fatalf("report: %v", err)
	}
	if slices.Contains(out.ShownFiles, "docs/guide.md") || !slices.Contains(out.ShownFiles, "main.go") {
		t.Errorf("shown = %q, want docs excluded and main.go kept", out.ShownFiles)
	}
	if w, ok := withheldPath(out.Withheld, "docs"); ok {
		t.Errorf("a user exclusion is not a caveat: %+v", w)
	}
}

// TestWorkspaceOverrides_RefusedBeforeAnySpend: an entry that is missing, protected or escaping halts
// the run with its reason code before a run directory or a model call exists.
func TestWorkspaceOverrides_RefusedBeforeAnySpend(t *testing.T) {
	cases := map[string]struct {
		cfg    *config.Workspace
		req    *workspace.Overrides
		reason string
	}{
		"missing configured include": {cfg: &config.Workspace{Include: []string{"internal/biuld"}}, reason: workspace.ReasonOverridePathMissing},
		"missing invocation exclude": {req: &workspace.Overrides{Exclude: []string{"nope"}}, reason: workspace.ReasonOverridePathMissing},
		"protected include":          {req: &workspace.Overrides{Include: []string{".git"}}, reason: workspace.ReasonIncludeProtected},
		"secret include":             {req: &workspace.Overrides{Include: []string{".env"}}, reason: workspace.ReasonIncludeProtected},
		"escaping include":           {req: &workspace.Overrides{Include: []string{"../x"}}, reason: workspace.ReasonOverridePathInvalid},
	}
	for name, c := range cases {
		s := &genScript{}
		m := genManager(t, s, c.cfg)
		ws := genWorkspace(t)
		out, err := m.RunContext(context.Background(), Request{Workspace: ws, Mode: review.ModeReport, Surface: "ci", Profile: "gen", WorkspaceOverrides: c.req})
		if fault.ReasonOf(err) != c.reason || fault.CodeOf(err) != fault.Usage {
			t.Errorf("%s: got %v (%s), want usage/%s", name, err, fault.ReasonOf(err), c.reason)
		}
		if out.RunDir != "" || len(s.prompts) != 0 {
			t.Errorf("%s: refused after spending (runDir %q, %d prompts)", name, out.RunDir, len(s.prompts))
		}
	}
	// A dry run is refused the same way.
	m := genManager(t, &genScript{}, &config.Workspace{Include: []string{"nope"}})
	if _, err := m.RunContext(context.Background(), Request{Workspace: genWorkspace(t), Mode: review.ModeReport, Surface: "ci", Profile: "gen", DryRun: true}); fault.ReasonOf(err) != workspace.ReasonOverridePathMissing {
		t.Errorf("dry run: got %v", err)
	}
}

// TestWorkspaceOverrides_InvocationReplacesConfiguredLists: a list the invocation sets replaces the
// configured one; a list it leaves nil is inherited.
func TestWorkspaceOverrides_InvocationReplacesConfiguredLists(t *testing.T) {
	m := &Manager{Cfg: config.Config{Workspace: &config.Workspace{Include: []string{"a"}, Exclude: []string{"b"}}}}
	got := m.effectiveWorkspaceOverrides(Request{WorkspaceOverrides: &workspace.Overrides{Exclude: []string{}}})
	if !slices.Equal(got.Include, []string{"a"}) || got.Exclude == nil || len(got.Exclude) != 0 {
		t.Errorf("effective = %#v, want include inherited and exclude cleared", got)
	}
	if got := m.effectiveWorkspaceOverrides(Request{}); !slices.Equal(got.Exclude, []string{"b"}) {
		t.Errorf("no invocation value must keep the configured lists, got %#v", got)
	}
}

// TestCheckRecordedWorkspaceOverrides: a fromRun write accepts no value or the recorded one in any
// order, and refuses anything else with workspace_overrides_conflict.
func TestCheckRecordedWorkspaceOverrides(t *testing.T) {
	recorded := workspace.Overrides{Include: []string{"cmd/dist", "internal/build"}}
	for name, per := range map[string]*workspace.Overrides{
		"absent":     nil,
		"same":       {Include: []string{"internal/build", "cmd/dist"}},
		"same, long": {Include: []string{"./internal/build/", "cmd/dist"}},
	} {
		if err := CheckRecordedWorkspaceOverrides(recorded, per); err != nil {
			t.Errorf("%s: %v", name, err)
		}
	}
	for name, per := range map[string]*workspace.Overrides{
		"narrower": {Include: []string{"internal/build"}},
		"wider":    {Include: []string{"internal/build", "cmd/dist"}, Exclude: []string{"docs"}},
		"empty":    {},
	} {
		if err := CheckRecordedWorkspaceOverrides(recorded, per); fault.ReasonOf(err) != ReasonWorkspaceOverridesConflict {
			t.Errorf("%s: got %v, want %s", name, err, ReasonWorkspaceOverridesConflict)
		}
	}
	if err := CheckRecordedWorkspaceOverrides(recorded, &workspace.Overrides{Include: []string{".git"}}); fault.ReasonOf(err) != workspace.ReasonIncludeProtected {
		t.Errorf("a malformed per-call value keeps its own reason, got %v", err)
	}
}

// TestRemediate_RefusesARecordedIncludeThatNoLongerExists: the recorded overrides are validated
// against the workspace again before anything is written.
func TestRemediate_RefusesARecordedIncludeThatNoLongerExists(t *testing.T) {
	m := genManager(t, &genScript{}, nil)
	ws := genWorkspace(t)
	if err := os.RemoveAll(filepath.Join(ws, "internal")); err != nil {
		t.Fatal(err)
	}
	_, err := m.Remediate(context.Background(), RemediateRequest{
		Workspace: ws, Mode: review.ModePatch, Surface: "ci", Profile: "gen",
		WorkspaceOverrides: workspace.Overrides{Include: []string{"internal/build"}},
	})
	if fault.ReasonOf(err) != workspace.ReasonOverridePathMissing {
		t.Errorf("got %v, want %s", err, workspace.ReasonOverridePathMissing)
	}
}
