package setup

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/Tim-Butterfield/aimesh/internal/review/access/config"
	"github.com/Tim-Butterfield/aimesh/internal/review/utility/prompt"
	"gopkg.in/yaml.v3"
)

// rawKeys returns the top-level keys of a written config file.
func rawKeys(t *testing.T, path string) map[string]any {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var doc map[string]any
	if err := yaml.Unmarshal(b, &doc); err != nil {
		t.Fatal(err)
	}
	return doc
}

// Setup writes an overlay, not a copy of the seed: a copied seed would mask every default a later
// release changes, and would put the hidden test profile into a user-visible file.
func TestSetup_WritesAMinimalOverlay(t *testing.T) {
	base := t.TempDir()
	if _, err := mgr().Setup(base, nil); err != nil {
		t.Fatalf("setup: %v", err)
	}
	path := config.ProjectConfigPath(base)
	for key := range rawKeys(t, path) {
		if key != "schemaVersion" {
			t.Errorf("setup wrote %q; the seed supplies it from the layer below", key)
		}
	}
	if cfg := loadCfgT(t, path); cfg.DefaultProfile != "default" {
		t.Errorf("defaultProfile = %q, want the seed's default", cfg.DefaultProfile)
	}
}

// The local-Ollama setup on a fresh config writes only the profile and its model tag.
func TestSetupLocalOllama_NewConfigIsAnOverlay(t *testing.T) {
	base := t.TempDir()
	if _, err := mgr().SetupLocalOllama(base, "qwen2.5-coder:14b", nil); err != nil {
		t.Fatalf("setup: %v", err)
	}
	path := config.ProjectConfigPath(base)
	doc := rawKeys(t, path)
	profiles, _ := doc["profiles"].(map[string]any)
	if len(profiles) != 1 || profiles[LocalOllamaProfile] == nil {
		t.Errorf("profiles written = %v, want only %s", profiles, LocalOllamaProfile)
	}
	cfg := loadCfgT(t, path)
	plan, err := cfg.Resolve(config.ResolveRequest{Profile: LocalOllamaProfile, Surface: "cli"})
	if err != nil {
		t.Fatalf("the written profile does not resolve: %v", err)
	}
	if plan.Lanes["reviewer"].ModelArg != "qwen2.5-coder:14b" {
		t.Errorf("reviewer modelArg = %q", plan.Lanes["reviewer"].ModelArg)
	}
}

// The shipped `default` profile's lanes name no adapter; the wizard offers one, then that adapter's
// catalog model, so it can configure the profile it selects by default.
func TestSetupWizard_ConfiguresTheDefaultProfilesUnsetLanes(t *testing.T) {
	isolatedShared(t)
	base := t.TempDir()
	// Adapter candidates (sorted): claude-code, codex-cli. Each has one catalog model.
	ask := &prompt.Scripted{
		Choices:  []int{profileIndex(t, "default"), 0, 0, 1, 0},
		Confirms: []bool{false, true, true, true}, // no path; offer author_remediator; offer reviewer; write
	}
	res, err := mgrWithAdapters().SetupWizard(base, ask)
	if err != nil {
		t.Fatalf("wizard: %v", err)
	}
	if !res.ConfigWritten {
		t.Fatal("expected the configuration to be written")
	}
	path := config.ProjectConfigPath(base)
	cfg := loadCfgT(t, path)
	lanes := cfg.Profiles["default"].Lanes
	if l := lanes["author_remediator"]; l.Adapter != "claude-code" || l.Model != "claude-code-default" || l.Execution != "host" {
		t.Errorf("author_remediator = %+v", l)
	}
	if l := lanes["reviewer"]; l.Adapter != "codex-cli" || l.Model != "codex-cli-default" || l.Execution != "adapter" {
		t.Errorf("reviewer = %+v", l)
	}
	if _, err := cfg.Resolve(config.ResolveRequest{Profile: "default", Surface: "cli"}); err != nil {
		t.Errorf("the configured default profile does not resolve: %v", err)
	}
	for key := range rawKeys(t, path) {
		if key != "schemaVersion" && key != "profiles" {
			t.Errorf("the new config carries %q; it should hold only the choices", key)
		}
	}
}

// A profile using the `reviewers` spelling has its panel seats offered, and the edited panel is
// written whole.
func TestSetupWizard_EditsReviewerPanelSeats(t *testing.T) {
	isolatedShared(t)
	base := t.TempDir()
	path := config.ProjectConfigPath(base)
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	body := `schemaVersion: 1
modelCatalog:
  claude-code-opus:
    provider: anthropic
    canonicalModel: claude-opus
    adapters:
      claude-code:
        modelArg: opus
profiles:
  panel:
    lanes:
      author_remediator: {execution: host, adapter: fake, model: fake-model}
    reviewers:
      - {execution: adapter, adapter: claude-code, model: claude-code-default}
      - {execution: adapter, adapter: codex-cli, model: codex-cli-default}
`
	if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	// Profiles offered (sorted, hidden one excluded): default, panel. Seat 1's adapter has two catalog
	// models (claude-code-default, claude-code-opus); seat 2's has one and is already set, so it is not
	// offered.
	ask := &prompt.Scripted{
		Choices:  []int{1, 1},
		Confirms: []bool{false, true, true}, // no path; choose seat 1's model; write
	}
	if _, err := mgrWithAdapters().SetupWizard(base, ask); err != nil {
		t.Fatalf("wizard: %v", err)
	}
	seats := loadCfgT(t, path).Profiles["panel"].Reviewers
	if len(seats) != 2 {
		t.Fatalf("panel has %d seats, want 2", len(seats))
	}
	if seats[0].Adapter != "claude-code" || seats[0].Model != "claude-code-opus" {
		t.Errorf("seat 1 = %+v, want claude-code / claude-code-opus", seats[0])
	}
	if seats[1].Adapter != "codex-cli" || seats[1].Model != "codex-cli-default" {
		t.Errorf("seat 2 = %+v, want it unchanged", seats[1])
	}
}

// Promoting only adapter paths reports the adapters file it wrote, not the config it did not.
func TestPromote_PathsOnlyReportsTheAdaptersFile(t *testing.T) {
	writeUserConfig(t, "schemaVersion: 1\n")
	if err := config.SetSharedAdapterPath(userSharedPath(t), "claude-code", "/personal/claude"); err != nil {
		t.Fatal(err)
	}
	proj := t.TempDir()
	if err := os.Mkdir(filepath.Join(proj, ".git"), 0o755); err != nil {
		t.Fatal(err)
	}
	res, err := mgr().PromoteUserToProject(proj, true, true, nil)
	if err != nil {
		t.Fatalf("promote: %v", err)
	}
	projShared, _ := config.SharedProjectLocationsPath(proj)
	if !res.ConfigWritten || res.Path != projShared || res.AdaptersPath != projShared {
		t.Errorf("result = %+v, want the project adapters file %s as the write", res, projShared)
	}
	if _, err := os.Stat(config.ProjectConfigPath(proj)); !os.IsNotExist(err) {
		t.Error("a paths-only promotion wrote the project config.yaml")
	}
}
