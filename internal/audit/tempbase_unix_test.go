//go:build unix

package audit

import (
	"os"
	"strings"
	"testing"
	"time"

	"github.com/Tim-Butterfield/aimesh/internal/localstate"
)

// A run in the temp fallback lands under a base only its owner can enter, and a planted base is
// refused rather than written through.
func TestNewRun_TempFallbackIsPrivateToItsOwner(t *testing.T) {
	tmp := t.TempDir()
	t.Setenv("TMPDIR", tmp)
	r, err := NewRun(localstate.TempRunDir("review"), "", time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(r.Dir, localstate.TempBase()) {
		t.Fatalf("run dir %q is not under the temp base %q", r.Dir, localstate.TempBase())
	}
	fi, err := os.Lstat(localstate.TempBase())
	if err != nil {
		t.Fatalf("inspect temp base: %v", err)
	}
	if fi.Mode().Perm() != 0o700 {
		t.Errorf("temp base mode = %v, want 0700", fi.Mode().Perm())
	}

	t.Setenv("TMPDIR", t.TempDir())
	if err := os.Symlink(tmp, localstate.TempBase()); err != nil {
		t.Skipf("symlinks unsupported: %v", err)
	}
	if _, err := NewRun(localstate.TempRunDir("review"), "", time.Now()); err == nil {
		t.Error("a run was created through a symlinked temp base")
	}
}
