package run

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Tim-Butterfield/aimesh/internal/fault"
	"github.com/Tim-Butterfield/aimesh/internal/review"
	"github.com/Tim-Butterfield/aimesh/internal/workspace"

	"github.com/Tim-Butterfield/aimesh/internal/gitenv"
)

// scopeTree writes a small tree and returns its root.
func scopeTree(t *testing.T) string {
	t.Helper()
	root := t.TempDir()
	for _, rel := range []string{"a.go", "b.go", "sub/c.go", "sub/deep/d.go", "notes.md"} {
		p := filepath.Join(root, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte("package x\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return root
}

func resolved(t *testing.T, root string, s Scope) map[string]bool {
	t.Helper()
	got, err := s.Resolve(context.Background(), root, workspace.Overrides{})
	if err != nil {
		t.Fatalf("resolve %+v: %v", s, err)
	}
	return got
}

// TestScope_ExplicitPathsAndGlobs — the primitive. Every baseline below produces a file list; this is
// where a file list becomes a scope, so it works in ANY directory by construction.
func TestScope_ExplicitPathsAndGlobs(t *testing.T) {
	root := scopeTree(t)
	cases := map[string]struct {
		patterns []string
		want     []string
	}{
		"one file":                      {[]string{"a.go"}, []string{"a.go"}},
		"two files":                     {[]string{"a.go", "b.go"}, []string{"a.go", "b.go"}},
		"a directory takes its subtree": {[]string{"sub"}, []string{"sub/c.go", "sub/deep/d.go"}},
		"a glob":                        {[]string{"*.go"}, []string{"a.go", "b.go"}},
		"a nested glob":                 {[]string{"sub/*.go"}, []string{"sub/c.go"}},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			got := resolved(t, root, Scope{Paths: tc.patterns})
			if len(got) != len(tc.want) {
				t.Fatalf("selected %v, want %v", keysOf(got), tc.want)
			}
			for _, w := range tc.want {
				if !got[w] {
					t.Errorf("%q was not selected; got %v", w, keysOf(got))
				}
			}
		})
	}
}

// TestScope_SelectingNothingIsARefusal is the rule that keeps a mistyped selector from being
// expensive. Falling back to the whole tree would review everything at full cost while the operator
// believed they had narrowed it; proceeding with nothing would report "no findings" about nothing.
func TestScope_SelectingNothingIsARefusal(t *testing.T) {
	_, err := Scope{Paths: []string{"nothing-matches-this-*.xyz"}}.Resolve(context.Background(), scopeTree(t), workspace.Overrides{})
	if err == nil {
		t.Fatal("a selector matching no file must be refused")
	}
	if fault.ReasonOf(err) != ReasonScopeEmpty {
		t.Errorf("reason = %q, want %q", fault.ReasonOf(err), ReasonScopeEmpty)
	}
}

// TestScope_APathThatMatchesNothingIsRefusedBesideOneThatMatches: another selector keeping the scope
// non-empty must not hide a mistyped path, which would review less than was asked.
func TestScope_APathThatMatchesNothingIsRefusedBesideOneThatMatches(t *testing.T) {
	for _, patterns := range [][]string{{"a.go", "typo.go"}, {"sub", "nothing-*.xyz"}} {
		_, err := Scope{Paths: patterns}.Resolve(context.Background(), scopeTree(t), workspace.Overrides{})
		if fault.ReasonOf(err) != ReasonScopeEmpty {
			t.Fatalf("%v: reason = %q, want %q (err=%v)", patterns, fault.ReasonOf(err), ReasonScopeEmpty, err)
		}
		if !strings.Contains(err.Error(), patterns[1]) {
			t.Errorf("%v: the refusal must name the selector that matched nothing: %v", patterns, err)
		}
	}
}

// TestScope_ASelectionOfOnlyWithheldFilesIsRefused: a scope that selects only files containment would
// withhold would invoke every seat with nothing to review, so it is refused before any spend.
func TestScope_ASelectionOfOnlyWithheldFilesIsRefused(t *testing.T) {
	ws := t.TempDir()
	mustWrite(t, filepath.Join(ws, "main.go"), "package main\n")
	mustWrite(t, filepath.Join(ws, "linked.go"), "package main // linked\n")
	// The collector withholds a hardlinked file.
	if err := os.Link(filepath.Join(ws, "linked.go"), filepath.Join(ws, "linked-too.go")); err != nil {
		t.Skipf("hardlinks unavailable: %v", err)
	}
	m := targetManager(t, "main.go")
	out, err := m.Run(Request{Workspace: ws, Mode: review.ModeReport, Surface: "cli", Scope: Scope{Paths: []string{"linked.go"}}})
	if fault.ReasonOf(err) != ReasonScopeEmpty {
		t.Fatalf("reason = %q, want %q (err=%v)", fault.ReasonOf(err), ReasonScopeEmpty, err)
	}
	if out.RunDir != "" {
		t.Errorf("a refused scope must spend nothing, but a run was started at %s", out.RunDir)
	}
	// A selection that includes a file a reviewer can be shown proceeds.
	if _, rerr := m.Run(Request{Workspace: ws, Mode: review.ModeReport, Surface: "cli", Scope: Scope{Paths: []string{"linked.go", "main.go"}}}); rerr != nil {
		t.Fatalf("a scope with a showable file must run: %v", rerr)
	}
}

// TestScope_EmptySelectorMeansNoNarrowing. nil is "show everything"; an EMPTY map would mean "show
// nothing", and confusing the two would silently review either the whole tree or none of it.
func TestScope_EmptySelectorMeansNoNarrowing(t *testing.T) {
	got, err := Scope{}.Resolve(context.Background(), scopeTree(t), workspace.Overrides{})
	if err != nil {
		t.Fatalf("an empty scope is not an error: %v", err)
	}
	if got != nil {
		t.Fatalf("an empty scope must resolve to nil (no narrowing), got %v", keysOf(got))
	}
}

// TestScope_ChangedSinceWorksWithNoVersionControl is the baseline the user's correction is about.
// Not all usage is repo-focused: `folder init` is a peer of `repo init`, and a plain folder needs a
// real "what did I just change" rather than a documented gap.
func TestScope_ChangedSinceWorksWithNoVersionControl(t *testing.T) {
	root := scopeTree(t)
	// Age everything, then touch one file.
	old := time.Now().Add(-24 * time.Hour)
	for _, rel := range []string{"a.go", "b.go", "sub/c.go", "sub/deep/d.go", "notes.md"} {
		if err := os.Chtimes(filepath.Join(root, filepath.FromSlash(rel)), old, old); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(root, "b.go"), []byte("package x // edited\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	got := resolved(t, root, Scope{ChangedSince: "1h"})
	if len(got) != 1 || !got["b.go"] {
		t.Fatalf("only the recently modified file must be selected, got %v", keysOf(got))
	}
	// And an RFC3339 stamp is accepted as well as a duration.
	if g := resolved(t, root, Scope{ChangedSince: time.Now().Add(-time.Hour).Format(time.RFC3339)}); !g["b.go"] {
		t.Errorf("an RFC3339 window must work too, got %v", keysOf(g))
	}
}

// TestScope_DurationWindowUsesTheGivenClock: a duration window is measured back from the clock the
// run records, not the wall clock, so an injected Manager clock pins it.
func TestScope_DurationWindowUsesTheGivenClock(t *testing.T) {
	root := scopeTree(t)
	stamp := time.Date(2020, 1, 1, 12, 0, 0, 0, time.UTC)
	for _, rel := range []string{"a.go", "b.go", "sub/c.go", "sub/deep/d.go", "notes.md"} {
		at := stamp.Add(-48 * time.Hour)
		if rel == "b.go" {
			at = stamp.Add(-30 * time.Minute)
		}
		if err := os.Chtimes(filepath.Join(root, filepath.FromSlash(rel)), at, at); err != nil {
			t.Fatal(err)
		}
	}
	got, err := Scope{ChangedSince: "1h"}.ResolveAt(context.Background(), root, stamp, workspace.Overrides{})
	if err != nil {
		t.Fatalf("resolve: %v", err)
	}
	if len(got) != 1 || !got["b.go"] {
		t.Fatalf("the window must be measured from the given clock, got %v", keysOf(got))
	}
}

// TestScope_MalformedGlobIsRefused: a malformed glob next to a valid path is refused rather than
// silently matching nothing while the valid path keeps the scope non-empty.
func TestScope_MalformedGlobIsRefused(t *testing.T) {
	_, err := Scope{Paths: []string{"a.go", "sub/[c.go"}}.Resolve(context.Background(), scopeTree(t), workspace.Overrides{})
	if fault.ReasonOf(err) != ReasonScopeInvalid {
		t.Fatalf("a malformed glob must be refused as %s, got %v", ReasonScopeInvalid, err)
	}
}

// TestScope_AVCSBaselineInAMercurialRepositoryIsRefusedByName: the baseline is resolved with git, so
// a Mercurial repository gets a refusal that says so, not git's own failure.
func TestScope_AVCSBaselineInAMercurialRepositoryIsRefusedByName(t *testing.T) {
	root := scopeTree(t)
	if err := os.Mkdir(filepath.Join(root, ".hg"), 0o755); err != nil {
		t.Fatal(err)
	}
	_, err := Scope{VCSRef: "diff"}.Resolve(context.Background(), root, workspace.Overrides{})
	if err == nil || fault.ReasonOf(err) != ReasonScopeUnavailable {
		t.Fatalf("want a scope_unavailable refusal, got %v", err)
	}
	// "Mercurial" appears only in aimesh's own refusal; git's stock failure never says it.
	for _, want := range []string{"Mercurial", "needs git", "--changed-since", "--path"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("the refusal must name the repository kind and the baselines that work (%q): %v", want, err)
		}
	}
}

// TestScope_AVCSBaselineInAPlainFolderIsRefused, never ignored. Ignoring it would review the WHOLE
// tree — the opposite of what was asked, at full cost — and the refusal names the baselines that DO
// work there, so it is a redirection rather than a dead end.
func TestScope_AVCSBaselineInAPlainFolderIsRefused(t *testing.T) {
	_, err := Scope{VCSRef: "diff"}.Resolve(context.Background(), scopeTree(t), workspace.Overrides{})
	if err == nil {
		t.Fatal("a VCS baseline in a non-repository must be refused")
	}
	if fault.ReasonOf(err) != ReasonScopeUnavailable {
		t.Errorf("reason = %q, want %q", fault.ReasonOf(err), ReasonScopeUnavailable)
	}
	for _, want := range []string{"--changed-since", "--path"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("the refusal must point at a baseline that works here (%s): %v", want, err)
		}
	}
}

// TestScope_VCSBaselineInARepository — the repo half of the same capability.
func TestScope_VCSBaselineInARepository(t *testing.T) {
	root := scopeTree(t)
	gitRepo(t, root)
	if err := os.WriteFile(filepath.Join(root, "b.go"), []byte("package x // edited\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	c := exec.Command("git", "add", "-A")
	c.Dir, c.Env = root, gitenv.Clean()
	if out, err := c.CombinedOutput(); err != nil {
		t.Fatalf("git add: %v\n%s", err, out)
	}

	got := resolved(t, root, Scope{VCSRef: "diff"})
	if !got["b.go"] {
		t.Fatalf("the edited file must be selected, got %v", keysOf(got))
	}
	if got["a.go"] {
		t.Errorf("an unchanged file must not be selected, got %v", keysOf(got))
	}
}

// TestScope_VCSBaselineSelectsNewFiles: git diff never lists an untracked file, but a file just
// written is a change to the working tree, often the most important one. "diff" and a ref select it
// (unless it is ignored); "staged" does not, because it is not in the index.
func TestScope_VCSBaselineSelectsNewFiles(t *testing.T) {
	root := scopeTree(t)
	gitRepo(t, root)
	mustWrite(t, filepath.Join(root, "sub", "new.go"), "package x // new\n")
	mustWrite(t, filepath.Join(root, ".gitignore"), "ignored.go\n")
	mustWrite(t, filepath.Join(root, "ignored.go"), "package x // ignored\n")

	for _, ref := range []string{"diff", "HEAD"} {
		got := resolved(t, root, Scope{VCSRef: ref})
		if !got["sub/new.go"] {
			t.Errorf("%s: an untracked new file must be selected, got %v", ref, keysOf(got))
		}
		if got["ignored.go"] {
			t.Errorf("%s: an ignored file must not be selected, got %v", ref, keysOf(got))
		}
		if got["a.go"] {
			t.Errorf("%s: an unchanged file must not be selected, got %v", ref, keysOf(got))
		}
	}
	// In a subdirectory workspace the new file is listed relative to the workspace.
	if got := resolved(t, filepath.Join(root, "sub"), Scope{VCSRef: "diff"}); !got["new.go"] || got["c.go"] {
		t.Errorf("a subdirectory workspace selected %v, want new.go and not c.go", keysOf(got))
	}
	// "staged" compares the index, which holds no untracked file.
	if _, err := (Scope{VCSRef: "staged"}).Resolve(context.Background(), root, workspace.Overrides{}); fault.ReasonOf(err) != ReasonScopeEmpty {
		t.Errorf("staged with only untracked changes: err %v, want %q", err, ReasonScopeEmpty)
	}
}

// TestScope_VCSRefThatNamesAFileIsRefused: a ref that is not a revision but names a file must not be
// read by git as a pathspec, which would quietly select a different set.
func TestScope_VCSRefThatNamesAFileIsRefused(t *testing.T) {
	root := scopeTree(t)
	gitRepo(t, root)
	mustWrite(t, filepath.Join(root, "a.go"), "package x // edited\n")
	_, err := Scope{VCSRef: "a.go"}.Resolve(context.Background(), root, workspace.Overrides{})
	if fault.ReasonOf(err) != ReasonScopeUnavailable {
		t.Fatalf("reason = %q (err %v), want %q", fault.ReasonOf(err), err, ReasonScopeUnavailable)
	}
}

// TestScope_VCSBaselineInASubdirectoryWorkspace: git prints paths from the repository top, so a
// workspace below it must ask for paths relative to itself and see only its own changes.
func TestScope_VCSBaselineInASubdirectoryWorkspace(t *testing.T) {
	root := scopeTree(t)
	gitRepo(t, root)
	for _, rel := range []string{"a.go", "sub/c.go"} {
		if err := os.WriteFile(filepath.Join(root, filepath.FromSlash(rel)), []byte("package x // edited\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	got := resolved(t, filepath.Join(root, "sub"), Scope{VCSRef: "diff"})
	if len(got) != 1 || !got["c.go"] {
		t.Errorf("a subdirectory workspace selected %v, want only c.go", keysOf(got))
	}
}

// TestScope_VCSRefThatLooksLikeAnOptionIsRefused: a ref beginning with "-" would be read by git as an
// option, so it is refused before git runs.
func TestScope_VCSRefThatLooksLikeAnOptionIsRefused(t *testing.T) {
	root := scopeTree(t)
	gitRepo(t, root)
	_, err := Scope{VCSRef: "--output=" + filepath.Join(root, "x")}.Resolve(context.Background(), root, workspace.Overrides{})
	if fault.ReasonOf(err) != ReasonScopeInvalid {
		t.Fatalf("reason = %q (err %v), want %q", fault.ReasonOf(err), err, ReasonScopeInvalid)
	}
	if _, serr := os.Stat(filepath.Join(root, "x")); serr == nil {
		t.Error("git ran with the ref as an option")
	}
}

// TestScope_ReviewersSeeOnlyTheSelectedFiles: the scope record says reviewers saw only the selected
// files, so the prompt and the dry-run payload must hold exactly those.
func TestScope_ReviewersSeeOnlyTheSelectedFiles(t *testing.T) {
	ws := t.TempDir()
	mustWrite(t, filepath.Join(ws, "main.go"), "package main // in-scope-marker\n")
	mustWrite(t, filepath.Join(ws, "other.go"), "package main // out-of-scope-marker\n")
	m := targetManager(t, "main.go")
	sc := Scope{Paths: []string{"main.go"}}

	out, err := m.Run(Request{Workspace: ws, Mode: review.ModeReport, Surface: "cli", Scope: sc})
	if err != nil {
		t.Fatal(err)
	}
	prompts, _ := filepath.Glob(filepath.Join(out.RunDir, "calls", "*", "prompt.md"))
	if len(prompts) == 0 {
		t.Fatal("no reviewer prompt was recorded")
	}
	for _, p := range prompts {
		b, rerr := os.ReadFile(p)
		if rerr != nil {
			t.Fatal(rerr)
		}
		if strings.Contains(string(b), "out-of-scope-marker") {
			t.Errorf("%s carries a file the scope did not select", p)
		}
		if !strings.Contains(string(b), "in-scope-marker") {
			t.Errorf("%s omits the selected file", p)
		}
	}

	dry, err := m.Run(Request{Workspace: ws, Mode: review.ModeReport, Surface: "cli", Scope: sc, DryRun: true})
	if err != nil {
		t.Fatal(err)
	}
	if p := dry.Shape.Payload; p.Files != 1 || len(p.Paths) != 1 || p.Paths[0] != "main.go" {
		t.Errorf("dry-run payload = %+v, want only main.go", p)
	}
}

// TestScope_BaselinesUnion. Naming two means "review what either selects" — the reading that matches
// how a person says it ("the files I touched, plus this one I am worried about"). The intersection
// reading has no natural phrasing at all.
func TestScope_BaselinesUnion(t *testing.T) {
	root := scopeTree(t)
	old := time.Now().Add(-24 * time.Hour)
	for _, rel := range []string{"a.go", "b.go", "sub/c.go", "sub/deep/d.go", "notes.md"} {
		_ = os.Chtimes(filepath.Join(root, filepath.FromSlash(rel)), old, old)
	}
	if err := os.WriteFile(filepath.Join(root, "b.go"), []byte("edited\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	got := resolved(t, root, Scope{Paths: []string{"notes.md"}, ChangedSince: "1h"})
	if !got["notes.md"] || !got["b.go"] {
		t.Fatalf("both baselines must contribute, got %v", keysOf(got))
	}
	if len(got) != 2 {
		t.Errorf("nothing else may be selected, got %v", keysOf(got))
	}
}

// TestScopeSummary_SaysWhatItWasSilentAbout. A narrowed review says nothing about the rest of the
// tree, and that silence must not read as approval — which is the same rule the withheld list exists
// to enforce one layer down.
func TestScopeSummary_SaysWhatItWasSilentAbout(t *testing.T) {
	s := Scope{Paths: []string{"a.go"}}
	got := summarizeScope(s, map[string]bool{"a.go": true}, 5)
	if got.Selected != 1 || got.Available != 5 {
		t.Errorf("summary = %+v", got)
	}
	if got.Note != ScopeNote {
		t.Error("the summary must carry the fixed note")
	}
	for _, phrase := range []string{"NARROWED", "nobody looked", "Containment is unchanged"} {
		if !strings.Contains(got.Note, phrase) {
			t.Errorf("the note must state %q:\n%s", phrase, got.Note)
		}
	}
	// An unnarrowed run gets no summary at all — it needs no disclaimer about what it did not see.
	if summarizeScope(Scope{}, nil, 5) != nil {
		t.Error("a full-tree run must produce no scope summary")
	}
}

func keysOf(m map[string]bool) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	return out
}
