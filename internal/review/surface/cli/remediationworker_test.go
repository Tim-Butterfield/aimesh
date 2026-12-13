package cli

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/Tim-Butterfield/aimesh/internal/fault"
	"github.com/Tim-Butterfield/aimesh/internal/review"
	"github.com/Tim-Butterfield/aimesh/internal/review/engine/runview"
)

// workerCatalog saves a second catalog key on the fake adapter, so a worker can differ from the
// fake-smoke profile's author_remediator.
func workerCatalog(t *testing.T) {
	t.Helper()
	dir := filepath.Join(os.Getenv("AIMESH_HOME"), ".aimesh", "review")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	cfg := "modelCatalog:\n  fake-worker:\n    provider: fake\n    canonicalModel: fake-2\n    adapters:\n      fake:\n        modelArg: fake-2\n"
	if err := os.WriteFile(filepath.Join(dir, "config.yaml"), []byte(cfg), 0o644); err != nil {
		t.Fatal(err)
	}
}

// --set remediation_worker.adapter/model names a worker the profile does not define; the dry run shows
// its lane, and on a report run lists it as skipped.
func TestReview_SetNamesARemediationWorker(t *testing.T) {
	hermeticReview(t, "valid")
	workerCatalog(t)
	for _, mode := range []string{"--report", "--patch"} {
		code, out, errs := run(t, "review", mode, "--dry-run", "--json", "--profile", "fake-smoke",
			"--set", "remediation_worker.adapter=fake", "--set", "remediation_worker.model=fake-worker", jsonWorkspace(t))
		if code != int(fault.OK) {
			t.Fatalf("%s: exit=%d stderr=%s", mode, code, errs)
		}
		var view runview.View
		if err := json.Unmarshal([]byte(out), &view); err != nil || view.Shape == nil {
			t.Fatalf("%s: no shape in the projection: %v", mode, err)
		}
		if !slices.ContainsFunc(view.Shape.Lanes, func(l review.ShapeLane) bool {
			return l.Role == review.RoleRemediationWorker && l.Adapter == "fake" && l.Model == "fake-worker"
		}) {
			t.Errorf("%s: the shape does not list the worker lane: %+v", mode, view.Shape.Lanes)
		}
		skipped := slices.Contains(view.Shape.SkippedSteps, "remediation_worker")
		if skipped != (mode == "--report") {
			t.Errorf("%s: skippedSteps = %v", mode, view.Shape.SkippedSteps)
		}
	}
}

// The CLI refuses what MCP and ACP refuse: a worker identical to its lead, and an adapter it does not
// have; and it refuses half a worker rather than ignoring it.
func TestReview_SetRemediationWorkerRefusals(t *testing.T) {
	for _, tc := range []struct {
		name string
		sets []string
		want string
	}{
		{"identical to the lead", []string{"remediation_worker.adapter=fake", "remediation_worker.model=fake-model"}, "same adapter and model as author_remediator"},
		{"unknown adapter", []string{"remediation_worker.adapter=no-such-adapter", "remediation_worker.model=fake-worker"}, `"no-such-adapter" (role "remediation_worker") is not configured`},
		{"adapter only", []string{"remediation_worker.adapter=fake"}, "needs both remediation_worker.adapter and remediation_worker.model"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			hermeticReview(t, "valid")
			workerCatalog(t)
			args := []string{"review", "--patch", "--dry-run", "--profile", "fake-smoke"}
			for _, s := range tc.sets {
				args = append(args, "--set", s)
			}
			code, _, errs := run(t, append(args, jsonWorkspace(t))...)
			if code == int(fault.OK) {
				t.Fatal("the run must be refused")
			}
			if !strings.Contains(errs, tc.want) {
				t.Errorf("stderr does not name %q:\n%s", tc.want, errs)
			}
		})
	}
}
