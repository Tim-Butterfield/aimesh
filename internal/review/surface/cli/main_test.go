package cli

import (
	"os"
	"testing"

	"github.com/Tim-Butterfield/aimesh/internal/launchflags"
	"github.com/Tim-Butterfield/aimesh/internal/localstate"
)

// sharedHome is the package-wide AIMESH_HOME TestMain installs. run replaces it with a per-test home,
// so no test sees another's saved configuration.
var sharedHome string

// ambientEnv lists the variables the review app reads from the process environment. TestMain clears
// them so an operator's shell never changes a test's outcome; a test that needs one sets it itself.
var ambientEnv = []string{
	"REVIEWMESH_FAKE_SCENARIO",
	"REVIEWMESH_ARTIFACT_DIR",
	"REVIEWMESH_OLLAMA_MODEL",
	launchflags.EnvVar,
}

// TestMain pins AIMESH_HOME to an isolated empty temp dir so no test resolves the developer's real
// ~/.aimesh, and clears the ambient variables the app reads.
func TestMain(m *testing.M) {
	home, err := os.MkdirTemp("", "cli-aimesh-home")
	if err != nil {
		panic(err)
	}
	sharedHome = home
	_ = os.Setenv(localstate.HomeEnvVar, home)
	for _, k := range ambientEnv {
		_ = os.Unsetenv(k)
	}
	code := m.Run()
	_ = os.RemoveAll(home)
	os.Exit(code)
}
