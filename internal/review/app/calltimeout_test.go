package app

import (
	"testing"
	"time"

	"github.com/Tim-Butterfield/aimesh/internal/calltimeout"
	"github.com/Tim-Butterfield/aimesh/internal/launchflags"
	"github.com/Tim-Butterfield/aimesh/internal/localstate"
	"github.com/Tim-Butterfield/modelcall/shell"
)

// The shared registry is built at the default per-call limit, and a run's manager builds its own at the
// limit it requests from the same launch set, leaving the shared one untouched.
func TestManager_BuildsTheRegistryAtTheRequestedCallTimeout(t *testing.T) {
	t.Setenv(localstate.HomeEnvVar, t.TempDir())
	t.Setenv("REVIEWMESH_ARTIFACT_DIR", "")
	a, err := New(Options{Launch: &LaunchConfig{Adapters: launchflags.NewSet(
		launchflags.Adapter{Name: "codex-cli", Path: "/opt/codex", Source: launchflags.SourceFlag},
	)}})
	if err != nil {
		t.Fatal(err)
	}
	if sa, ok := a.Adapters["codex-cli"].(*shell.Adapter); !ok || sa.Timeout != calltimeout.Default {
		t.Fatalf("shared registry = %#v, want a shell adapter at the default limit", a.Adapters["codex-cli"])
	}
	m := a.Manager()
	if m.BuildAdapters == nil {
		t.Fatal("the manager cannot build a registry at a run's limit")
	}
	built := m.BuildAdapters(90 * time.Minute)
	if len(built) != 1 {
		t.Fatalf("built registry = %v, want exactly the launched adapter", keys(built))
	}
	if sa, ok := built["codex-cli"].(*shell.Adapter); !ok || sa.Timeout != 90*time.Minute || sa.Path != "/opt/codex" {
		t.Errorf("built = %#v, want the launched shell adapter at 90m", built["codex-cli"])
	}
	if sa := a.Adapters["codex-cli"].(*shell.Adapter); sa.Timeout != calltimeout.Default {
		t.Errorf("building a run's registry changed the shared one to %v", sa.Timeout)
	}
}
