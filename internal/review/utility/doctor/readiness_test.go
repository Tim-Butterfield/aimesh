package doctor

import (
	"strings"
	"testing"

	"github.com/Tim-Butterfield/aimesh/internal/fake"
	"github.com/Tim-Butterfield/aimesh/internal/review/access/config"
	"github.com/Tim-Butterfield/modelcall"
)

// readinessDetail returns the detail of the "profile: <name> ready" check and whether it passed.
func readinessDetail(t *testing.T, rep Report, profile string) (string, bool) {
	t.Helper()
	for _, c := range rep.Checks {
		if c.Name == "profile: "+profile+" ready" {
			return c.Detail, c.OK
		}
	}
	t.Fatalf("no readiness check for %q:\n%s", profile, rep.String())
	return "", false
}

// A project adapters.yaml overriding a user path is the documented precedence, so it is reported
// without failing doctor, and points at a command that shows the effective path.
func TestDoctor_ShadowedAdapterPathIsInformational(t *testing.T) {
	t.Setenv(fake.EnvVar, "1")
	rep := Run(Input{
		Config: config.Default(), Adapters: registry(), ArtifactDir: t.TempDir(), Profile: config.FakeProfile,
		Layers: config.Layers{
			AdapterPathShadowed: []string{"claude-code"},
			AdapterPathSource:   map[string]string{"claude-code": "project (.aimesh/adapters.yaml)"},
		},
	})
	if !rep.OK {
		t.Errorf("a shadowed path failed doctor:\n%s", rep.String())
	}
	out := rep.String()
	if !strings.Contains(out, "aimesh review list") || !strings.Contains(out, "project (.aimesh/adapters.yaml)") {
		t.Errorf("the shadow report should name the effective layer and a command that shows it:\n%s", out)
	}
}

// A lane adapter that is configured but has no runnable registration is unavailable, and every
// unavailable adapter is named, not only the last.
func TestDoctor_UnregisteredAndEveryUnavailableAdapterNamed(t *testing.T) {
	cfg := config.Default()
	cfg.Profiles["two"] = config.Profile{Lanes: map[string]config.Lane{
		"author_remediator": {Execution: "host", Adapter: "claude-code", Model: "claude-code-default"},
		"reviewer":          {Execution: "adapter", Adapter: "codex-cli", Model: "codex-cli-default"},
	}}
	reg := map[string]modelcall.Adapter{"fake": fake.New(fake.Valid), "codex-cli": stubAdapter{"codex-cli", false}}
	rep := Run(Input{Config: cfg, Adapters: reg, ArtifactDir: t.TempDir(), Profile: "two"})
	detail, ok := readinessDetail(t, rep, "two")
	if ok {
		t.Fatalf("a profile on an unregistered adapter was reported ready: %s", detail)
	}
	if !strings.Contains(detail, "claude-code (not registered)") || !strings.Contains(detail, "codex-cli") {
		t.Errorf("detail = %q, want both adapters named", detail)
	}
}

// Doctor resolves a lane's adapterPreference fallback against current availability, as a run does, so
// an unavailable first preference falls through to the runnable one.
func TestDoctor_FallbackHonoursAvailability(t *testing.T) {
	t.Setenv(fake.EnvVar, "1")
	cfg := config.Default()
	cfg.Profiles["pref"] = config.Profile{
		AdapterPreference: []string{"ollama", "fake"},
		Lanes: map[string]config.Lane{
			"author_remediator": {Execution: "host", Model: "fake-model"},
			"reviewer":          {Execution: "adapter", Model: "fake-model"},
		},
	}
	reg := map[string]modelcall.Adapter{"fake": fake.New(fake.Valid), "ollama": stubAdapter{"ollama", false}}
	rep := Run(Input{Config: cfg, Adapters: reg, ArtifactDir: t.TempDir(), Profile: "pref"})
	if detail, ok := readinessDetail(t, rep, "pref"); !ok {
		t.Errorf("the profile should fall back to the available adapter: %s", detail)
	}
}
