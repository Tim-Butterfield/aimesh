package workspace

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// TestOverrides_Excluded pins the one exclusion predicate: an include lifts only a generic-name
// exclusion and only on its own path, protected names stay excluded at any depth, and an exclude
// narrows, winning over an include.
func TestOverrides_Excluded(t *testing.T) {
	ov := Overrides{
		Include: []string{"internal/build", "node_modules/pkg"},
		Exclude: []string{"docs", "internal/build/huge"},
	}
	cases := map[string]bool{
		// The default rules are unchanged for paths the overrides do not name.
		"main.go":            false,
		"build/out.go":       true, // a top-level generic directory stays excluded
		"pkg/vendor/x.go":    true,
		".git/config":        true,
		".vscode/mcp.json":   true,
		"sub/.mcp.json":      true,
		"internal/other.go":  false,
		"internal/dist/a.js": true, // a sibling generic directory is not re-included
		// The included subtree, and the directories on the way to an included path.
		"internal/build":                 false,
		"internal/build/gen.go":          false,
		"internal/build/sub/vendor/x.go": false,
		"node_modules":                   false, // traversed to reach node_modules/pkg
		"node_modules/pkg/index.js":      false,
		"node_modules/other/index.js":    true, // the rest of node_modules stays excluded
		// A protected name nested in an included subtree stays excluded.
		"internal/build/.git/config":        true,
		"internal/build/.claude/hooks.json": true,
		"internal/build/.mcp.json":          true,
		// Exclude narrows, including inside an included subtree.
		"docs/guide.md":            true,
		"docs":                     true,
		"internal/build/huge/a.go": true,
		"docsx/a.md":               false, // a prefix of a component is not a match
		// Components are compared case-folded and trimmed, like the default rules.
		"Internal/Build/gen.go": false,
		"DOCS/a.md":             true,
	}
	for rel, want := range cases {
		if got := ov.Excluded(rel); got != want {
			t.Errorf("Excluded(%q) = %v, want %v", rel, got, want)
		}
		if got := ov.Excluded(filepath.FromSlash(rel)); got != want {
			t.Errorf("Excluded(native %q) = %v, want %v", rel, got, want)
		}
	}
	// The zero value is the default rule set.
	for _, rel := range []string{"internal/build/gen.go", "node_modules/pkg/index.js"} {
		if !(Overrides{}).Excluded(rel) || !IsExcluded(rel) {
			t.Errorf("without overrides %q must be excluded", rel)
		}
	}
}

// Every generic name is a default exclusion, so lifting it is a change to the default set and not an
// addition to it.
func TestGenericExcludedDirs_AreDefaultExclusions(t *testing.T) {
	for name := range genericExcludedDirs {
		if _, ok := defaultExcludedDirs[name]; !ok {
			t.Errorf("generic name %q is not in defaultExcludedDirs", name)
		}
		if _, protected := protectedAncestorDirs[name]; protected {
			t.Errorf("generic name %q is a protected ancestor; it must never be re-includable", name)
		}
	}
}

// TestNormalizeOverrides_Refusals: each refused form carries its reason code, and an include that
// would reach a protected path is refused rather than silently ignored.
func TestNormalizeOverrides_Refusals(t *testing.T) {
	cases := []struct {
		name   string
		ov     Overrides
		reason string
	}{
		{"absolute include", Overrides{Include: []string{"/etc/build"}}, ReasonOverridePathInvalid},
		{"absolute exclude", Overrides{Exclude: []string{"/tmp/x"}}, ReasonOverridePathInvalid},
		{"escaping include", Overrides{Include: []string{"../build"}}, ReasonOverridePathInvalid},
		{"escaping exclude", Overrides{Exclude: []string{"a/../../b"}}, ReasonOverridePathInvalid},
		{"drive letter", Overrides{Include: []string{`C:\build`}}, ReasonOverridePathInvalid},
		{"empty entry", Overrides{Include: []string{" "}}, ReasonOverridePathInvalid},
		{"the root", Overrides{Exclude: []string{"."}}, ReasonOverridePathInvalid},
		{"the root, spelled long", Overrides{Include: []string{"a/.."}}, ReasonOverridePathInvalid},
		{"git", Overrides{Include: []string{".git"}}, ReasonIncludeProtected},
		{"inside git", Overrides{Include: []string{".git/hooks"}}, ReasonIncludeProtected},
		{"state dir", Overrides{Include: []string{".aimesh/review"}}, ReasonIncludeProtected},
		{"client config", Overrides{Include: []string{"sub/.vscode/build"}}, ReasonIncludeProtected},
		{"case-folded client config", Overrides{Include: []string{".Claude"}}, ReasonIncludeProtected},
		{"excluded file name", Overrides{Include: []string{"build/.mcp.json"}}, ReasonIncludeProtected},
		{"secret", Overrides{Include: []string{"build/.env"}}, ReasonIncludeProtected},
		{"secret directory", Overrides{Include: []string{".ssh"}}, ReasonIncludeProtected},
	}
	for _, c := range cases {
		_, err := NormalizeOverrides(c.ov)
		oe, ok := AsOverrideError(err)
		if !ok {
			t.Errorf("%s: want an *OverrideError, got %v", c.name, err)
			continue
		}
		if oe.Reason != c.reason {
			t.Errorf("%s: reason = %q, want %q (%v)", c.name, oe.Reason, c.reason, err)
		}
		if !strings.Contains(err.Error(), c.reason) {
			t.Errorf("%s: the message must carry the reason code: %v", c.name, err)
		}
	}
	// Excluding a protected path is allowed: it narrows nothing that was shown.
	if _, err := NormalizeOverrides(Overrides{Exclude: []string{".git", ".env"}}); err != nil {
		t.Errorf("an exclude naming a protected path must be accepted: %v", err)
	}
}

func TestNormalizeOverrides_CleansSortsAndDedupes(t *testing.T) {
	got, err := NormalizeOverrides(Overrides{
		Include: []string{"internal/build/", "./cmd/dist", "internal/build"},
		Exclude: []string{},
	})
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{"cmd/dist", "internal/build"}; !slices.Equal(got.Include, want) {
		t.Errorf("include = %q, want %q", got.Include, want)
	}
	// A list given empty stays a given list, so it can still replace a configured one.
	if got.Exclude == nil || len(got.Exclude) != 0 {
		t.Errorf("exclude = %#v, want an empty non-nil list", got.Exclude)
	}
	if !got.Equal(Overrides{Include: []string{"internal/build", "cmd/dist"}}) {
		t.Error("Equal must ignore order")
	}
	if got.Equal(Overrides{Include: []string{"internal/build"}}) {
		t.Error("Equal must see a missing entry")
	}
}

func TestValidateOverrides_RefusesAMissingEntry(t *testing.T) {
	root := t.TempDir()
	mustWriteFile(t, filepath.Join(root, "internal", "build", "gen.go"), "package build\n")
	if _, err := ValidateOverrides(root, Overrides{Include: []string{"internal/build"}}); err != nil {
		t.Fatalf("an existing include must validate: %v", err)
	}
	for name, ov := range map[string]Overrides{
		"include": {Include: []string{"internal/biuld"}},
		"exclude": {Exclude: []string{"nope"}},
	} {
		_, err := ValidateOverrides(root, ov)
		if oe, ok := AsOverrideError(err); !ok || oe.Reason != ReasonOverridePathMissing || oe.Key != name {
			t.Errorf("%s: want %s on key %s, got %v", name, ReasonOverridePathMissing, name, err)
		}
	}
}

// overrideTree is a workspace with a nested generic directory, a top-level one, a user-excludable
// directory and an ordinary file.
func overrideTree(t *testing.T) string {
	t.Helper()
	live := t.TempDir()
	mustWriteFile(t, filepath.Join(live, "main.go"), "package main\n")
	mustWriteFile(t, filepath.Join(live, "internal", "build", "gen.go"), "package build\n\nfunc Gen() {}\n")
	mustWriteFile(t, filepath.Join(live, "internal", "build", ".git", "config"), "[core]\n")
	mustWriteFile(t, filepath.Join(live, "build", "out.go"), "package out\n")
	mustWriteFile(t, filepath.Join(live, "docs", "guide.md"), "# guide\n")
	return live
}

func mustWriteFile(t *testing.T, p, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

func snippetPaths(s []Snippet) []string {
	out := make([]string, 0, len(s))
	for _, x := range s {
		out = append(out, x.Path)
	}
	return out
}

func findCaveat(cs []Caveat, path string) (Caveat, bool) {
	for _, c := range cs {
		if c.Path == path {
			return c, true
		}
	}
	return Caveat{}, false
}

// TestOverrides_CopyCollectAndPreviewAgree: the copy, the collector over it and the live preview all
// apply the same overrides, and the nested generic caveat appears exactly when the directory is
// excluded.
func TestOverrides_CopyCollectAndPreviewAgree(t *testing.T) {
	live := overrideTree(t)
	ov, err := ValidateOverrides(live, Overrides{Include: []string{"internal/build"}, Exclude: []string{"docs"}})
	if err != nil {
		t.Fatal(err)
	}

	a := New(t.TempDir())
	a.Exclusions = ov
	h, err := a.Copy(live, true, "t")
	if err != nil {
		t.Fatal(err)
	}
	defer a.Cleanup(h)
	snips, cav, err := CollectSnippetsWithCaveats(h.Root, h.Exclusions())
	if err != nil {
		t.Fatal(err)
	}
	if got, want := snippetPaths(snips), []string{"internal/build/gen.go", "main.go"}; !slices.Equal(got, want) {
		t.Errorf("collected %q, want %q (the included directory in, top-level build, nested .git and docs out)", got, want)
	}
	for _, c := range append(slices.Clone(h.Caveats), cav...) {
		if c.Path == "internal/build" || c.Path == "docs" || c.Path == "build" {
			t.Errorf("no caveat is due for a re-included, user-excluded or top-level directory: %v", c)
		}
	}
	p, err := PreviewPayloadWith(live, nil, ov)
	if err != nil {
		t.Fatal(err)
	}
	var previewed []string
	for _, f := range p.SortedFiles() {
		previewed = append(previewed, f.Path)
	}
	if !slices.Equal(previewed, snippetPaths(snips)) {
		t.Errorf("preview %q != collected %q", previewed, snippetPaths(snips))
	}

	// Without the overrides the nested directory is excluded with a caveat naming the setting, the
	// top-level one silently.
	plain, err := New(t.TempDir()).Copy(live, true, "t")
	if err != nil {
		t.Fatal(err)
	}
	defer New("").Cleanup(plain)
	c, ok := findCaveat(plain.Caveats, "internal/build")
	if !ok {
		t.Fatalf("a nested generic directory must be reported: %v", plain.Caveats)
	}
	if c.Reason != ReasonExcluded || c.Rule != "build/**" || !strings.Contains(c.Detail, "workspace.include") || !strings.Contains(c.Detail, `"internal/build"`) {
		t.Errorf("caveat = %+v, want ReasonExcluded, rule build/** and a detail naming workspace.include and the path", c)
	}
	if _, ok := findCaveat(plain.Caveats, "build"); ok {
		t.Errorf("a top-level generic directory is excluded silently: %v", plain.Caveats)
	}
	pp, err := PreviewPayloadWith(live, nil, Overrides{})
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := findCaveat(pp.Withheld, "internal/build"); !ok {
		t.Errorf("the preview must report the same caveat as the copy: %v", pp.Withheld)
	}
}

// TestOverrides_WriteBackReachesAnIncludedFile: an edit to a file under an included directory is
// staged, diffed and committed under the copy's overrides; without them the edit is refused.
func TestOverrides_WriteBackReachesAnIncludedFile(t *testing.T) {
	live := overrideTree(t)
	edit := Edit{File: "internal/build/gen.go", Anchor: "func Gen() {}", Replacement: "func Gen() { /* fixed */ }"}

	plain := New(t.TempDir())
	ph, err := plain.Copy(live, false, "t")
	if err != nil {
		t.Fatal(err)
	}
	defer plain.Cleanup(ph)
	if err := plain.ApplyEdit(ph, edit); err == nil {
		t.Fatal("without an include, an edit to an excluded generic directory must be refused")
	}

	a := New(t.TempDir())
	a.Exclusions = Overrides{Include: []string{"internal/build"}}
	h, err := a.Copy(live, false, "t")
	if err != nil {
		t.Fatal(err)
	}
	defer a.Cleanup(h)
	if err := a.ApplyEdit(h, edit); err != nil {
		t.Fatalf("apply: %v", err)
	}
	patch, changes, err := a.Diff(h)
	if err != nil {
		t.Fatalf("diff: %v", err)
	}
	if len(changes) != 1 || changes[0].File != "internal/build/gen.go" || !strings.Contains(patch, "/* fixed */") {
		t.Fatalf("diff = %q %+v, want one change to internal/build/gen.go", patch, changes)
	}
	files, err := a.Commit(h)
	if err != nil {
		t.Fatalf("commit: %v", err)
	}
	if !slices.Equal(files, []string{"internal/build/gen.go"}) {
		t.Errorf("committed %q", files)
	}
	b, _ := os.ReadFile(filepath.Join(live, "internal", "build", "gen.go"))
	if !strings.Contains(string(b), "/* fixed */") {
		t.Errorf("the live file was not written: %s", b)
	}
}
