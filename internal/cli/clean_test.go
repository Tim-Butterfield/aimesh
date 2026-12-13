package cli

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Tim-Butterfield/aimesh/internal/fault"
)

// TestParseCleanDuration_RejectsNonPositiveAndOverflow: a zero or overflowing threshold would
// silently become an inventory or a near-total sweep.
func TestParseCleanDuration_RejectsNonPositiveAndOverflow(t *testing.T) {
	for _, bad := range []string{"0d", "0s", "-3d", "-1h", "213504d", "x"} {
		if _, err := parseCleanDuration(bad); err == nil {
			t.Errorf("parseCleanDuration(%q) accepted", bad)
		}
	}
	for raw, want := range map[string]time.Duration{"7d": 7 * 24 * time.Hour, "168h": 168 * time.Hour} {
		if got, err := parseCleanDuration(raw); err != nil || got != want {
			t.Errorf("parseCleanDuration(%q) = %v, %v; want %v", raw, got, err, want)
		}
	}
}

// TestClean_RefusesAnOperandBeforeAnythingIsRemoved: Go's flag parser stops at the first operand,
// so `--all typo --dry-run` would drop --dry-run and delete. Any operand is a usage error.
func TestClean_RefusesAnOperandBeforeAnythingIsRemoved(t *testing.T) {
	t.Setenv("TMPDIR", t.TempDir())
	dir := t.TempDir()
	t.Chdir(dir)
	run1 := filepath.Join(dir, ".aimesh", "review", "runs", "r1")
	if err := os.MkdirAll(run1, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(run1, "summary.json"), []byte("{}"), 0o644); err != nil {
		t.Fatal(err)
	}
	old := time.Now().Add(-48 * time.Hour)
	for _, p := range []string{filepath.Join(run1, "summary.json"), run1} {
		if err := os.Chtimes(p, old, old); err != nil {
			t.Fatal(err)
		}
	}
	code, _, errb := run(t, "clean", "--all", "typo", "--dry-run")
	if code != int(fault.Usage) {
		t.Errorf("clean --all typo --dry-run exit = %d, want %d (stderr %q)", code, fault.Usage, errb)
	}
	if !strings.Contains(errb, "typo") {
		t.Errorf("the refusal must name the operand: %q", errb)
	}
	if _, err := os.Stat(run1); err != nil {
		t.Fatalf("a run was removed despite the refusal: %v", err)
	}
}

// TestClean_RejectsNonPositiveKeep: --keep 0 or a negative count is a usage error, not an inventory.
func TestClean_RejectsNonPositiveKeep(t *testing.T) {
	for _, v := range []string{"0", "-3"} {
		if code, _, _ := run(t, "clean", "--keep", v); code != int(fault.Usage) {
			t.Errorf("clean --keep %s exit = %d, want %d", v, code, fault.Usage)
		}
	}
}
