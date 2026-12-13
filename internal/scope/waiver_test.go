package scope

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// A waiver's value is the line it draws. These tests pin both sides of it: what a named path
// reaches, and what no waiver reaches whatever it names.

// waiverRoot returns a canonical temp root and a resolver over it with the given root-relative
// waivers.
func waiverRoot(t *testing.T, rel ...string) (string, *Resolver) {
	t.Helper()
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	var paths []string
	for _, r := range rel {
		paths = append(paths, filepath.Join(root, filepath.FromSlash(r)))
	}
	waivers, err := ParseWaivers(paths, []string{root})
	if err != nil {
		t.Fatalf("ParseWaivers: %v", err)
	}
	r, err := NewWith(Options{Waivers: waivers}, root)
	if err != nil {
		t.Fatalf("NewWith: %v", err)
	}
	return root, r
}

func TestWaiver_ANamedPathIsWritable(t *testing.T) {
	for _, tc := range []struct{ waiver, target string }{
		{".claude/hooks", ".claude/hooks/pre.py"},        // a directory waives its subtree
		{".claude/hooks/pre.py", ".claude/hooks/pre.py"}, // a file waives itself
		{".vscode", ".vscode/mcp.json"},
		{"nested/deep/.idea", "nested/deep/.idea/workspace.xml"},
		{".mcp.json", ".mcp.json"},
	} {
		root, r := waiverRoot(t, tc.waiver)
		target := filepath.Join(root, filepath.FromSlash(tc.target))
		if _, err := r.ResolveWrite(target); err != nil {
			t.Errorf("waiver %q: write to %q refused: %v", tc.waiver, tc.target, err)
		}
		// Without the waiver it is refused, or the waiver would grant nothing.
		strict, _ := New(root)
		if _, err := strict.ResolveWrite(target); ReasonOf(err) != ReasonWriteDenied {
			t.Errorf("%q is writable WITHOUT a waiver (err %v) — then the waiver grants nothing", tc.target, err)
		}
	}
}

func TestWaiver_ASiblingOfAWaivedPathIsStillRefused(t *testing.T) {
	root, r := waiverRoot(t, ".claude/hooks")
	for _, rel := range []string{
		".claude/settings.json",    // sibling of the waived directory
		".claude/hooks-other/x.py", // shares the waived name as a string prefix only
		".vscode/mcp.json",         // another protected tree
		"sub/.claude/hooks/pre.py", // the same name elsewhere
		".mcp.json",                // a protected file elsewhere
	} {
		_, err := r.ResolveWrite(filepath.Join(root, filepath.FromSlash(rel)))
		if ReasonOf(err) != ReasonWriteDenied {
			t.Errorf("write to %q under a waiver for .claude/hooks: err = %v, want %s", rel, err, ReasonWriteDenied)
		}
	}
}

func TestWaiver_NeverReachesTheUnwaivableFamilies(t *testing.T) {
	// A waiver over a whole tree still leaves secrets, .git and the state directory refused inside it.
	root, r := waiverRoot(t, "proj")
	for _, rel := range []string{
		"proj/.env", "proj/.envrc", "proj/.ssh/id_ed25519", "proj/.aws/credentials", "proj/.netrc",
		"proj/certs/server.pem", "proj/deploy_key",
		"proj/.git/hooks/pre-commit", "proj/.git/config",
		"proj/.aimesh/config.yaml",
		"proj/.claude/.env",
	} {
		if _, err := r.ResolveWrite(filepath.Join(root, filepath.FromSlash(rel))); ReasonOf(err) != ReasonWriteDenied {
			t.Errorf("%q under a waiver for its tree: err = %v, want %s", rel, err, ReasonWriteDenied)
		}
	}
	// The waivable family inside the same tree is reachable.
	if _, err := r.ResolveWrite(filepath.Join(root, "proj", ".claude", "hooks", "x.py")); err != nil {
		t.Errorf("waivable path under a waived tree refused: %v", err)
	}
}

func TestParseWaivers_RefusesTheUnwaivableAtParse(t *testing.T) {
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	for _, rel := range []string{
		".git/hooks/x", ".git", "sub/.git/config",
		".aimesh/config.yaml", ".aimesh",
		".env", ".ssh", ".aws/credentials", "certs/server.pem", ".netrc",
		".GIT./hooks", // the Windows trailing-dot alias, case-folded
	} {
		_, err := ParseWaivers([]string{filepath.Join(root, filepath.FromSlash(rel))}, []string{root})
		d, ok := AsDenial(err)
		if !ok || d.Reason != ReasonWaiverUnwaivable || d.Op != OpWaive || d.Rule == "" {
			t.Errorf("ParseWaivers(%q) = %v, want a %s denial naming its rule", rel, err, ReasonWaiverUnwaivable)
			continue
		}
		if !strings.Contains(d.Error(), "no waiver can name them") {
			t.Errorf("refusal for %q does not say why: %s", rel, d.Error())
		}
	}
}

func TestParseWaivers_RefusesASymlinkToAnUnwaivablePath(t *testing.T) {
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(root, ".git", "hooks"), 0o755); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(root, "hooks")
	if err := os.Symlink(filepath.Join(root, ".git", "hooks"), link); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}
	if _, err := ParseWaivers([]string{link}, []string{root}); ReasonOf(err) != ReasonWaiverUnwaivable {
		t.Fatalf("a waiver spelled through a symlink into .git: err = %v, want %s", err, ReasonWaiverUnwaivable)
	}
}

func TestParseWaivers_RefusesAPathOutsideTheRoots(t *testing.T) {
	root := t.TempDir()
	outside := filepath.Join(t.TempDir(), ".claude")
	_, err := ParseWaivers([]string{outside}, []string{root})
	if ReasonOf(err) != ReasonWaiverOutsideRoot {
		t.Fatalf("a waiver outside the roots: err = %v, want %s", err, ReasonWaiverOutsideRoot)
	}
	// A waiver above the root is outside it too: it names more than the run declared.
	if _, err := ParseWaivers([]string{filepath.Dir(root)}, []string{root}); ReasonOf(err) != ReasonWaiverOutsideRoot {
		t.Fatalf("a waiver above the root: err = %v, want %s", err, ReasonWaiverOutsideRoot)
	}
	// Without roots only the name is judged.
	if _, err := ParseWaivers([]string{outside}, nil); err != nil {
		t.Fatalf("a waiver with no roots to check against: %v", err)
	}
}

func TestParseWaivers_RefusesAnEmptyPath(t *testing.T) {
	if _, err := ParseWaivers([]string{"  "}, nil); ReasonOf(err) != ReasonUnresolvable {
		t.Fatalf("an empty waiver: err = %v, want %s", err, ReasonUnresolvable)
	}
}

func TestNewWith_RefusesAnUnwaivableWaiver(t *testing.T) {
	root := t.TempDir()
	if _, err := NewWith(Options{Waivers: []string{filepath.Join(root, ".git")}}, root); ReasonOf(err) != ReasonWaiverUnwaivable {
		t.Fatalf("NewWith accepted a waiver for .git: err = %v", err)
	}
}

func TestWaiver_DoesNotWidenRootConfinement(t *testing.T) {
	// A waiver changes which names are allowed inside a root, never which roots exist.
	root := t.TempDir()
	elsewhere := t.TempDir()
	r, err := NewWith(Options{Waivers: []string{elsewhere}}, root)
	if err != nil {
		t.Fatalf("NewWith: %v", err)
	}
	if _, err := r.ResolveWrite(filepath.Join(elsewhere, "x.txt")); ReasonOf(err) != ReasonOutsideRoot {
		t.Fatalf("a waived path outside every root: err = %v, want %s", err, ReasonOutsideRoot)
	}
}

func TestWriteDenied_NamesTheWaiverOnlyForTheWaivableFamily(t *testing.T) {
	root, r := waiverRoot(t)
	_, err := r.ResolveWrite(filepath.Join(root, ".vscode", "mcp.json"))
	if err == nil || !strings.Contains(err.Error(), WaiverFlag) {
		t.Errorf("a waivable refusal must name %s: %v", WaiverFlag, err)
	}
	for _, rel := range []string{".git/config", ".aimesh/x", ".env"} {
		_, err := r.ResolveWrite(filepath.Join(root, filepath.FromSlash(rel)))
		if err == nil || strings.Contains(err.Error(), WaiverFlag) {
			t.Errorf("an unwaivable refusal for %q must not offer a waiver: %v", rel, err)
		}
	}
}

func TestNew_IsStrict_TheZeroOptionsAreTheSafeOnes(t *testing.T) {
	root := t.TempDir()
	r, err := New(root)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	for _, rel := range []string{".git/config", ".claude/x", ".mcp.json", ".aimesh/config.yaml"} {
		if _, err := r.ResolveWrite(filepath.Join(root, filepath.FromSlash(rel))); err == nil {
			t.Errorf("scope.New admitted a protected write to %q — the strict constructor is not strict", rel)
		}
	}
}
