package workspace

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/Tim-Butterfield/aimesh/internal/scope"
)

// A protected-path waiver lifts the protected-ancestor rule only for a root it covers, and never for
// a root inside `.git`.
func TestAdmitRootWith_WaiverCoversOnlyItsOwnPath(t *testing.T) {
	base, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	hooks := filepath.Join(base, ".claude", "hooks")
	agents := filepath.Join(base, ".claude", "agents")
	gitHooks := filepath.Join(base, ".git", "hooks")
	for _, d := range []string{hooks, agents, gitHooks} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	waive := func(paths ...string) []string {
		w, err := scope.ParseWaivers(paths, nil)
		if err != nil {
			t.Fatalf("ParseWaivers(%v): %v", paths, err)
		}
		return w
	}

	if ref := AdmitRootWith(hooks, nil); ref == nil || ref.Reason != ReasonExcludedAncestor {
		t.Fatalf("a root inside .claude without a waiver: %v, want %s", ref, ReasonExcludedAncestor)
	}
	if ref := AdmitRootWith(hooks, waive(hooks)); ref != nil {
		t.Fatalf("a root its waiver names was refused: %v", ref)
	}
	if ref := AdmitRootWith(agents, waive(hooks)); ref == nil {
		t.Fatal("a sibling of the waived root was admitted")
	}
	// A waiver over the whole tree names no .git component, yet a root inside .git stays refused.
	if ref := AdmitRootWith(gitHooks, waive(base)); ref == nil || ref.Reason != ReasonExcludedAncestor {
		t.Fatalf("a root inside .git under a waiver for its parent: %v, want %s", ref, ReasonExcludedAncestor)
	}
}
