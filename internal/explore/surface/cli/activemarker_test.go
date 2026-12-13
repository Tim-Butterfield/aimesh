package cli

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/Tim-Butterfield/aimesh/internal/localstate"
)

// `--dump-run` writes the run record once the exploration has ended, whatever its status, and leaves
// no active marker behind: a finished record is `aimesh clean`'s to remove.
// MUTATION: drop run.Finish() after capture.Dump and this fails.
func TestDumpRun_LeavesNoActiveMarker(t *testing.T) {
	runDir := exportableRun(t)
	if _, err := os.Stat(filepath.Join(runDir, "manifest.json")); err != nil {
		t.Fatalf("no run record: %v", err)
	}
	if _, err := os.Stat(filepath.Join(runDir, localstate.ActiveRunMarker)); !os.IsNotExist(err) {
		t.Errorf("the dumped run left its active marker (%v)", err)
	}
}
