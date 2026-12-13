package cli

import (
	"bytes"
	"encoding/json"
	"errors"
	"flag"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Tim-Butterfield/aimesh/internal/fake"
	"github.com/Tim-Butterfield/aimesh/internal/fault"
	"github.com/Tim-Butterfield/aimesh/internal/localstate"
	"github.com/Tim-Butterfield/aimesh/internal/review"
)

// The review summary lists identity caveats, including the reported model for a weak signal, and
// prints nothing when there are none.
func TestPrintIdentityCaveats(t *testing.T) {
	var buf bytes.Buffer
	printIdentityCaveats(&buf, []review.IdentityCaveat{
		{Role: "reviewer", Adapter: "devin-cli", RequestedModel: "claude-opus-4-8-medium", Status: review.VerifUnknown, ReportedModel: ""},
		{Role: "verifier", Adapter: "agy-cli", RequestedModel: "gemini-3-1-pro-high", Status: review.VerifSelfReported, ReportedModel: "Gemini 3.1 Pro"},
	})
	out := buf.String()
	if !strings.Contains(out, "identity caveats (2)") {
		t.Errorf("summary must count caveats: %q", out)
	}
	if !strings.Contains(out, "reviewer lane") || !strings.Contains(out, "not verified") || !strings.Contains(out, "not reported") {
		t.Errorf("unknown caveat line missing detail: %q", out)
	}
	if !strings.Contains(out, "weak · self-reported") || !strings.Contains(out, "Gemini 3.1 Pro") {
		t.Errorf("self-report caveat must show weak state + the reported model: %q", out)
	}
	var empty bytes.Buffer
	printIdentityCaveats(&empty, nil)
	if empty.Len() != 0 {
		t.Errorf("no caveats must print nothing, got %q", empty.String())
	}
}

// The review summary shows each seat's identity status as modelcall judged it, so a reported Grok seat
// reads differently from a verified one; a seat with no recorded status is skipped.
func TestPrintSeatIdentity(t *testing.T) {
	var buf bytes.Buffer
	printSeatIdentity(&buf, []review.SeatStatus{
		{SeatID: "reviewer", Adapter: "claude-code", Model: "claude-opus-5-5", IdentityTier: review.VerifVerified},
		{SeatID: "reviewer-2", Adapter: "grok-cli", Model: "grok-4.7", Effort: "high", IdentityTier: review.VerifReported},
		{SeatID: "reviewer-3", Adapter: "codex-cli", Model: "gpt-6.2-sol", Status: "not_started"},
	})
	out := buf.String()
	for _, want := range []string{
		"model identity (per seat):",
		"reviewer       claude-code/claude-opus-5-5 — verified",
		"reviewer-2     grok-cli/grok-4.7 effort=high — reported",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %q in %q", want, out)
		}
	}
	if strings.Contains(out, "reviewer-3") {
		t.Errorf("a seat with no recorded status must be skipped: %q", out)
	}
	var empty bytes.Buffer
	printSeatIdentity(&empty, nil)
	if empty.Len() != 0 {
		t.Errorf("no seats must print nothing, got %q", empty.String())
	}
}

func TestHelp_IncludesSetupPathCapture(t *testing.T) {
	_, out, _ := run(t, "--help")
	if !strings.Contains(out, "setup --adapter") || !strings.Contains(out, "--path") {
		t.Errorf("help should document setup path capture:\n%s", out)
	}
}

func TestSetup_UserScopeWritesToInjectedHome(t *testing.T) {
	home := t.TempDir()
	t.Setenv("AIMESH_HOME", home) // never touch the real home
	code, _, errs := run(t, "setup", "--scope", "user")
	if code != 0 {
		t.Fatalf("setup --scope user exit = %d (%s)", code, errs)
	}
	if _, err := os.Stat(filepath.Join(home, ".aimesh", "review", "config.yaml")); err != nil {
		t.Errorf("user-scope config not written to injected home: %v", err)
	}
}

func TestSetup_InteractiveRejectsConflictingFlags(t *testing.T) {
	code, _, errs := run(t, "setup", "--interactive", "--adapter", "claude-code", "--path", "/x")
	if code != int(fault.Usage) {
		t.Fatalf("code = %d, want %d", code, fault.Usage)
	}
	if !strings.Contains(errs, "--interactive") {
		t.Errorf("guidance should mention --interactive: %q", errs)
	}
}

func TestHelp_IncludesInteractiveSetup(t *testing.T) {
	_, out, _ := run(t, "--help")
	if !strings.Contains(out, "setup --interactive") {
		t.Errorf("help should document the interactive wizard:\n%s", out)
	}
}

func TestDoctor_InteractiveRequiresFix(t *testing.T) {
	code, _, errs := run(t, "doctor", "--interactive")
	if code != int(fault.Usage) {
		t.Fatalf("code = %d, want %d", code, fault.Usage)
	}
	if !strings.Contains(errs, "--interactive") {
		t.Errorf("guidance should mention --interactive: %q", errs)
	}
}

func TestSetup_PromoteRequiresProjectScope(t *testing.T) {
	code, _, errs := run(t, "setup", "--from", "user") // scope defaults to user
	if code != int(fault.Usage) {
		t.Fatalf("code = %d, want %d", code, fault.Usage)
	}
	if !strings.Contains(errs, "--scope project") {
		t.Errorf("guidance should require --scope project: %q", errs)
	}
}

func TestSetup_PromoteRejectsUnknownFrom(t *testing.T) {
	code, _, errs := run(t, "setup", "--scope", "project", "--from", "bogus")
	if code != int(fault.Usage) {
		t.Fatalf("code = %d, want %d", code, fault.Usage)
	}
	if !strings.Contains(errs, "--from") {
		t.Errorf("guidance should mention --from: %q", errs)
	}
}

func TestSetup_YesRequiresFrom(t *testing.T) {
	code, _, errs := run(t, "setup", "--yes")
	if code != int(fault.Usage) {
		t.Fatalf("code = %d, want %d", code, fault.Usage)
	}
	if !strings.Contains(errs, "--from") {
		t.Errorf("guidance should mention --from: %q", errs)
	}
}

// chdirTo enters dir and restores the original cwd on cleanup using its absolute path. t.Chdir
// restores relative to an fd, which fails on Windows when dir is a temp directory being removed.
func chdirTo(t *testing.T, dir string) {
	t.Helper()
	orig, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Chdir(dir); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chdir(orig) })
}

func TestSetup_DefaultScopeIsUserNotProject(t *testing.T) {
	home := t.TempDir()
	proj := t.TempDir()
	t.Setenv("AIMESH_HOME", home)    // never touch the real home
	chdirTo(t, proj)                 // project scope would resolve to cwd
	code, _, errs := run(t, "setup") // no --scope → defaults to user/global
	if code != 0 {
		t.Fatalf("default setup exit = %d (%s)", code, errs)
	}
	if _, err := os.Stat(filepath.Join(home, ".aimesh", "review", "config.yaml")); err != nil {
		t.Errorf("default setup must write user/global config: %v", err)
	}
	if _, err := os.Stat(filepath.Join(proj, ".aimesh", "review", "config.yaml")); !os.IsNotExist(err) {
		t.Error("default setup must NOT create a project config")
	}
}

func TestSetup_ProjectScopeExplicitOnly(t *testing.T) {
	home := t.TempDir()
	proj := t.TempDir()
	t.Setenv("AIMESH_HOME", home)
	chdirTo(t, proj)
	code, _, errs := run(t, "setup", "--scope", "project")
	if code != 0 {
		t.Fatalf("setup --scope project exit = %d (%s)", code, errs)
	}
	if _, err := os.Stat(filepath.Join(proj, ".aimesh", "review", "config.yaml")); err != nil {
		t.Errorf("project-scope config not written to cwd: %v", err)
	}
	if _, err := os.Stat(filepath.Join(home, ".aimesh", "review", "config.yaml")); !os.IsNotExist(err) {
		t.Error("project scope must NOT touch user/global config")
	}
}

// From a subdirectory of a repository, project scope writes the repository root's config, the one runs
// from anywhere in the repository load.
func TestSetup_ProjectScopeIsTheRepositoryRoot(t *testing.T) {
	t.Setenv("AIMESH_HOME", t.TempDir())
	root := t.TempDir()
	if err := os.Mkdir(filepath.Join(root, ".git"), 0o755); err != nil {
		t.Fatal(err)
	}
	sub := filepath.Join(root, "pkg", "x")
	if err := os.MkdirAll(sub, 0o755); err != nil {
		t.Fatal(err)
	}
	chdirTo(t, sub)
	if code, _, errs := run(t, "setup", "--scope", "project"); code != 0 {
		t.Fatalf("setup --scope project exit = %d (%s)", code, errs)
	}
	if _, err := os.Stat(filepath.Join(root, ".aimesh", "review", "config.yaml")); err != nil {
		t.Errorf("project-scope config not written at the repository root: %v", err)
	}
	if _, err := os.Stat(filepath.Join(sub, ".aimesh")); !os.IsNotExist(err) {
		t.Error("project scope wrote a stray config under the subdirectory")
	}
}

// --profile names the one profile setup can add; any other value is refused rather than ignored.
func TestSetup_RefusesAnUnsupportedProfile(t *testing.T) {
	home := t.TempDir()
	t.Setenv("AIMESH_HOME", home)
	code, _, errs := run(t, "setup", "--profile", "native-three-provider")
	if code != int(fault.Usage) || !strings.Contains(errs, "fully-local-ollama") {
		t.Errorf("exit = %d, want %d naming the supported profile; stderr=%s", code, fault.Usage, errs)
	}
	if _, err := os.Stat(filepath.Join(home, ".aimesh")); !os.IsNotExist(err) {
		t.Error("a refused setup wrote configuration")
	}
}

// With a config already present, `setup --profile fully-local-ollama` adds the profile to it.
func TestSetup_LocalOllamaAddsToAnExistingConfig(t *testing.T) {
	home := t.TempDir()
	t.Setenv("AIMESH_HOME", home)
	t.Setenv("REVIEWMESH_OLLAMA_MODEL", "qwen2.5-coder:14b")
	if code, _, errs := run(t, "setup"); code != 0 {
		t.Fatalf("setup exit = %d (%s)", code, errs)
	}
	if code, _, errs := run(t, "setup", "--profile", "fully-local-ollama"); code != 0 {
		t.Fatalf("setup --profile fully-local-ollama exit = %d (%s)", code, errs)
	}
	b, err := os.ReadFile(filepath.Join(home, ".aimesh", "review", "config.yaml"))
	if err != nil || !strings.Contains(string(b), "fully-local-ollama") {
		t.Errorf("the profile was not added to the existing config (err=%v):\n%s", err, b)
	}
	// A second add is refused, not reported as success.
	if code, _, _ := run(t, "setup", "--profile", "fully-local-ollama"); code == 0 {
		t.Error("adding a profile the config already has exited 0")
	}
}

func TestSetup_RejectsUnknownScope(t *testing.T) {
	code, _, errs := run(t, "setup", "--scope", "bogus")
	if code != int(fault.Usage) {
		t.Errorf("unknown scope exit = %d, want %d", code, fault.Usage)
	}
	if !strings.Contains(errs, "--scope") {
		t.Errorf("guidance should mention --scope: %q", errs)
	}
}

func TestSetup_PathRequiresAdapter(t *testing.T) {
	code, _, errs := run(t, "setup", "--path", "/bin/claude")
	if code != int(fault.Usage) {
		t.Errorf("--path without --adapter exit = %d, want %d", code, fault.Usage)
	}
	if !strings.Contains(errs, "--adapter") {
		t.Errorf("guidance should mention --adapter: %q", errs)
	}
}

func TestSetup_AdapterRequiresPath(t *testing.T) {
	code, _, _ := run(t, "setup", "--adapter", "claude-code")
	if code != int(fault.Usage) {
		t.Errorf("--adapter without --path exit = %d, want %d", code, fault.Usage)
	}
}

func TestGitignore_NoAikitOrAnalysis(t *testing.T) {
	// Walk up to go.work; the workspace holds several go.mod files.
	dir, _ := os.Getwd()
	for {
		if _, err := os.Stat(filepath.Join(dir, "go.work")); err == nil {
			break
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			t.Skip("repo root (go.work) not found from test cwd")
		}
		dir = parent
	}
	b, err := os.ReadFile(filepath.Join(dir, ".gitignore"))
	if err != nil {
		t.Fatalf("read .gitignore: %v", err)
	}
	s := string(b)
	if strings.Contains(s, ".aikit") {
		t.Error(".gitignore must not contain .aikit/ (managed via .git/info/exclude)")
	}
	if strings.Contains(s, "Analysis.md") {
		t.Error(".gitignore must not contain Analysis.md (it is deleted, not ignored)")
	}
}

func TestDiagSuffix(t *testing.T) {
	if got := diagSuffix(fault.New(fault.Model, "x").WithHalt("E")); got != " (Class E)" {
		t.Errorf("Class suffix = %q", got)
	}
	if got := diagSuffix(fault.New(fault.Containment, "x").WithHalt("M5")); got != " (M5)" {
		t.Errorf("mechanical suffix = %q", got)
	}
	if got := diagSuffix(errors.New("plain")); got != "" {
		t.Errorf("non-fault suffix = %q", got)
	}
}

// A proven identity mismatch fails the run with the model exit code (5) and says why.
func TestCLI_IdentityMismatchFailsWithExit5AndTellsTheUser(t *testing.T) {
	t.Setenv("AIMESH_HOME", t.TempDir()) // hermetic: never read the real home config
	t.Setenv("REVIEWMESH_ARTIFACT_DIR", t.TempDir())
	t.Setenv("REVIEWMESH_FAKE_SCENARIO", "identity_mismatch")
	// The default profile is unconfigured, so use the hidden fake profile.
	code, out, errs := run(t, "review", "--report", "--profile", "fake-smoke", ciWorkspace(t))
	if code != int(fault.Model) {
		t.Errorf("exit = %d, want 5 — a proven identity mismatch is a model failure; stderr=%q", code, errs)
	}
	if !strings.Contains(out+errs, "identity mismatch") || !strings.Contains(errs, "Class E") {
		t.Errorf("the mismatch must be surfaced to the user as Class E, got stdout=%q stderr=%q", out, errs)
	}
}

// fake-smoke is hidden: without AIMESH_INTERNAL_FAKE=1 it fails as an unknown profile, and with it the
// run completes.
func TestReview_FakeSmokeProfileIsEnvGated(t *testing.T) {
	t.Setenv("AIMESH_HOME", t.TempDir()) // hermetic: never read the real home config
	t.Setenv("REVIEWMESH_ARTIFACT_DIR", t.TempDir())
	t.Setenv("REVIEWMESH_FAKE_SCENARIO", "empty")
	ws := ciWorkspace(t)

	// Without the gate (Run called directly): unknown profile.
	t.Setenv(fake.EnvVar, "") // explicitly NOT set: a user never configures the internal gate
	var o, e bytes.Buffer
	if code := Run([]string{"review", "--report", "--profile", "fake-smoke", ws}, &o, &e); code != int(fault.Config) {
		t.Fatalf("ungated fake-smoke exit = %d, want %d (config), stderr=%s", code, fault.Config, e.String())
	}
	if !strings.Contains(e.String(), `profile "fake-smoke" not found in config`) {
		t.Errorf("ungated fake-smoke must fail with the plain unknown-profile error, got: %q", e.String())
	}

	// With the gate the profile resolves and the run completes.
	code, _, errs := run(t, "review", "--report", "--profile", "fake-smoke", ws)
	if code != 0 {
		t.Errorf("gated fake-smoke exit = %d, want 0 (stderr=%s)", code, errs)
	}
}

func ciWorkspace(t *testing.T) string {
	t.Helper()
	ws := t.TempDir()
	if err := os.WriteFile(filepath.Join(ws, "main.go"), []byte("package main\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	return ws
}

func TestCI_NoFindingsExit0(t *testing.T) {
	t.Setenv("AIMESH_HOME", t.TempDir()) // hermetic: never read the real home config
	t.Setenv("REVIEWMESH_ARTIFACT_DIR", t.TempDir())
	t.Setenv("REVIEWMESH_FAKE_SCENARIO", "empty")
	code, _, _ := run(t, "review", "--ci", "--profile", "fake-smoke", ciWorkspace(t))
	if code != 0 {
		t.Errorf("ci with no findings should exit 0, got %d", code)
	}
}

// --ci is report-only: a write mode named alongside it is a usage error, never silently lowered to a
// report, and nothing is written.
func TestCI_RefusesWriteModes(t *testing.T) {
	t.Setenv("AIMESH_HOME", t.TempDir()) // hermetic: never read the real home config
	t.Setenv("REVIEWMESH_ARTIFACT_DIR", t.TempDir())
	t.Setenv("REVIEWMESH_FAKE_SCENARIO", "valid")
	for _, flags := range [][]string{{"--apply"}, {"--patch"}, {"--mode", "apply"}, {"--mode", "patch"}} {
		t.Run(strings.Join(flags, " "), func(t *testing.T) {
			ws := ciWorkspace(t)
			args := append([]string{"review", "--ci"}, flags...)
			args = append(args, "--profile", "fake-smoke", ws)
			code, _, errs := run(t, args...)
			if code != int(fault.Usage) || !strings.Contains(errs, "--ci is report-only") {
				t.Errorf("exit = %d, want %d refusing --ci with a write mode; stderr=%s", code, fault.Usage, errs)
			}
			b, _ := os.ReadFile(filepath.Join(ws, "main.go"))
			if string(b) != "package main\n" {
				t.Error("a refused --ci run must not touch the workspace")
			}
		})
	}
}

// --select narrows what a run writes, and a --ci run writes nothing, so it is refused.
func TestCI_SelectIsRefused(t *testing.T) {
	t.Setenv("AIMESH_HOME", t.TempDir())
	t.Setenv("REVIEWMESH_ARTIFACT_DIR", t.TempDir())
	code, _, errs := run(t, "review", "--ci", "--select", "sha256:abc", "--profile", "fake-smoke", ciWorkspace(t))
	if code != int(fault.Usage) || !strings.Contains(errs, "--select") {
		t.Errorf("exit = %d, want %d refusing --select; stderr=%s", code, fault.Usage, errs)
	}
}

func TestCI_BlockingFindingsExit1(t *testing.T) {
	t.Setenv("AIMESH_HOME", t.TempDir()) // hermetic: never read the real home config
	t.Setenv("REVIEWMESH_ARTIFACT_DIR", t.TempDir())
	t.Setenv("REVIEWMESH_FAKE_SCENARIO", "valid")
	code, _, _ := run(t, "review", "--ci", "--profile", "fake-smoke", ciWorkspace(t))
	if code != int(fault.Findings) {
		t.Errorf("ci with findings should exit %d, got %d", fault.Findings, code)
	}
}

func TestParseSets(t *testing.T) {
	a, m, err := parseSets([]string{"reviewer.adapter=codex-cli", "author_remediator.model=local"})
	if err != nil {
		t.Fatalf("parseSets: %v", err)
	}
	if a[review.Role("reviewer")] != "codex-cli" {
		t.Errorf("adapter override = %v", a)
	}
	if m[review.Role("author_remediator")] != "local" {
		t.Errorf("model override = %v", m)
	}
	for _, bad := range []string{"nope", "reviewer.adapter=", "reviewer.frob=x", "=x"} {
		if _, _, e := parseSets([]string{bad}); e == nil {
			t.Errorf("parseSets(%q) should error", bad)
		}
	}
}

func run(t *testing.T, args ...string) (code int, out, errs string) {
	t.Helper()
	// Unlock the env-gated fake adapter and fake-smoke profile for hermetic tests.
	t.Setenv(fake.EnvVar, "1")
	// A test that did not pin its own home gets a fresh one, kept for the rest of the test.
	if os.Getenv(localstate.HomeEnvVar) == sharedHome {
		t.Setenv(localstate.HomeEnvVar, t.TempDir())
	}
	// Run records go to a per-test directory, never a project state directory under the cwd.
	if os.Getenv("REVIEWMESH_ARTIFACT_DIR") == "" {
		t.Setenv("REVIEWMESH_ARTIFACT_DIR", t.TempDir())
	}
	var o, e bytes.Buffer
	code = Run(args, &o, &e)
	return code, o.String(), e.String()
}

// list --json emits adapters and profiles; adapters carry their declared identityEvidenceCapability
// and profiles carry their seats.
func TestList_JSON(t *testing.T) {
	code, out, errs := run(t, "list", "--json")
	if code != int(fault.OK) {
		t.Fatalf("list --json exit=%d, stderr=%s", code, errs)
	}
	var view struct {
		Adapters []struct {
			Name                       string `json:"name"`
			IdentityEvidenceCapability string `json:"identityEvidenceCapability"`
		} `json:"adapters"`
		Profiles []struct {
			Name      string `json:"name"`
			IsDefault bool   `json:"isDefault"`
			Lanes     []struct {
				Role    string `json:"role"`
				Adapter string `json:"adapter"`
				Model   string `json:"model"`
			} `json:"lanes"`
		} `json:"profiles"`
	}
	if err := json.Unmarshal([]byte(out), &view); err != nil {
		t.Fatalf("list --json is not valid JSON: %v\n%s", err, out)
	}
	if len(view.Adapters) == 0 {
		t.Fatal("list --json must report adapters")
	}
	var sawIdentity bool
	for _, a := range view.Adapters {
		if a.IdentityEvidenceCapability == "verified" {
			t.Errorf("adapter %q reports a live 'verified' — list must report only a DECLARED capability", a.Name)
		}
		if a.Name == "claude-code" && a.IdentityEvidenceCapability != "" {
			sawIdentity = true
		}
	}
	if !sawIdentity {
		t.Error("a shell recipe (claude-code) must carry a declared identityEvidenceCapability")
	}
	if len(view.Profiles) == 0 {
		t.Fatal("list --json must report profiles")
	}
}

// The human summary has Adapters and Profiles sections.
func TestList_Human(t *testing.T) {
	code, out, errs := run(t, "list")
	if code != int(fault.OK) {
		t.Fatalf("list exit=%d, stderr=%s", code, errs)
	}
	for _, want := range []string{"Adapters:", "Profiles:"} {
		if !strings.Contains(out, want) {
			t.Errorf("list human output missing %q:\n%s", want, out)
		}
	}
}

// Help is not a usage error: --help, -h and help print to stdout and exit 0, as in exploremesh. A bad
// invocation still exits 2, writes to stderr, and names the unrecognized command.
func TestHelp_ExitsZero_AndABadInvocationExitsUsage(t *testing.T) {
	for _, spelling := range []string{"-h", "--help", "help"} {
		code, out, errs := run(t, spelling)
		if code != int(fault.OK) {
			t.Errorf("%q exit %d, want 0 — asking for help is not a usage error", spelling, code)
		}
		// Help names the runnable command, not the domain.
		if !strings.Contains(out, "aimesh review") {
			t.Errorf("%q must print the help text on STDOUT (a pipeable answer), got %q", spelling, out)
		}
		if errs != "" {
			t.Errorf("%q wrote to stderr: %q", spelling, errs)
		}
	}
	for _, args := range [][]string{nil, {"frobnicate"}, {"--not-a-flag"}} {
		code, out, errs := run(t, args...)
		if code != int(fault.Usage) {
			t.Errorf("%v exit %d, want %d — a bad invocation is still a usage error", args, code, fault.Usage)
		}
		if !strings.Contains(errs, "Usage:") {
			t.Errorf("%v must explain itself on STDERR, got %q", args, errs)
		}
		if out != "" {
			t.Errorf("%v wrote to stdout: %q", args, out)
		}
		if len(args) > 0 && !strings.Contains(errs, "unknown command") {
			t.Errorf("%v must name the token it did not recognize, got %q", args, errs)
		}
	}
}

func TestVersion(t *testing.T) {
	code, out, _ := run(t, "--version")
	if code != 0 {
		t.Fatalf("version: code=%d", code)
	}
	got := strings.TrimRight(out, "\n")
	if !strings.HasPrefix(got, "reviewmesh ") || strings.Contains(got, "\n") {
		t.Errorf("--version must be a single \"reviewmesh <version>\" line, got %q", out)
	}
	for _, leaked := range []string{"commit", "os/arch", "go:", "(dirty)", "date"} {
		if strings.Contains(got, leaked) {
			t.Errorf("--version must not expose %q by default: %q", leaked, got)
		}
	}
}

func TestVersionJSON(t *testing.T) {
	code, out, _ := run(t, "--version", "--json")
	if code != 0 || !strings.Contains(out, `"version"`) {
		t.Errorf("version --json: code=%d out=%q", code, out)
	}
}

func TestReviewNoPath_Exit2(t *testing.T) {
	code, _, _ := run(t, "review", "--report")
	if code != int(fault.Usage) {
		t.Errorf("code = %d, want %d", code, fault.Usage)
	}
}

func TestReviewConflictingModes_Exit2(t *testing.T) {
	code, _, _ := run(t, "review", "--report", "--apply", "x")
	if code != int(fault.Usage) {
		t.Errorf("code = %d, want %d", code, fault.Usage)
	}
}

func TestReview_IncludeHostReview_RejectedForApplyPatch(t *testing.T) {
	// Explicit apply or patch is rejected, including with --ci.
	cases := [][]string{
		{"review", "--apply", "--include-host-review", "x"},
		{"review", "--patch", "--include-host-review", "x"},
		{"review", "--ci", "--apply", "--include-host-review", "x"},
		{"review", "--ci", "--patch", "--include-host-review", "x"},
	}
	for _, args := range cases {
		code, _, errs := run(t, args...)
		if code != int(fault.Usage) {
			t.Errorf("%v: code = %d, want %d (usage)", args, code, fault.Usage)
		}
		if !strings.Contains(errs, "report mode") {
			t.Errorf("%v: stderr = %q, want a report-mode usage error", args, errs)
		}
	}
}

func TestReview_IncludeHostReview_AcceptedForReport(t *testing.T) {
	t.Setenv("AIMESH_HOME", t.TempDir()) // hermetic: never read the real home config
	t.Setenv("REVIEWMESH_ARTIFACT_DIR", t.TempDir())
	t.Setenv("REVIEWMESH_FAKE_SCENARIO", "valid")
	code, out, errs := run(t, "review", "--report", "--include-host-review", "--profile", "fake-smoke", ciWorkspace(t))
	if code != 0 {
		t.Fatalf("code = %d, want 0; stderr=%q", code, errs)
	}
	if !strings.Contains(out, "review complete") {
		t.Errorf("stdout = %q", out)
	}
}

// splitArgsFixture builds a flag set shaped like the review run command's value-taking flags.
func splitArgsFixture(t *testing.T) *flag.FlagSet {
	t.Helper()
	fs := flag.NewFlagSet("run", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	fs.Bool("report", false, "")
	fs.Bool("apply", false, "")
	fs.String("mode", "", "")
	fs.String("changed-since", "", "")
	fs.String("changed-vs", "", "")
	fs.Int("max-parallel", 0, "")
	fs.Duration("verify-timeout", 0, "")
	var paths, cmds setFlags
	fs.Var(&paths, "path", "")
	fs.Var(&cmds, "verify-cmd", "")
	return fs
}

func TestSplitArgs_BothFlagForms(t *testing.T) {
	fs := splitArgsFixture(t)
	// Flags after the positional.
	f, p := splitArgs(fs, []string{"path", "--report"})
	if len(p) != 1 || p[0] != "path" || len(f) != 1 || f[0] != "--report" {
		t.Errorf("flags-after-positional: flags=%v positionals=%v", f, p)
	}
	// A value-taking flag keeps its value; positional after.
	f2, p2 := splitArgs(fs, []string{"--mode", "patch", "path"})
	if len(p2) != 1 || p2[0] != "path" || len(f2) != 2 || f2[0] != "--mode" || f2[1] != "patch" {
		t.Errorf("value-flag split: flags=%v positionals=%v", f2, p2)
	}
}

// Each value-taking flag keeps its value. A value misread as a positional loses the workspace path.
// The flag set decides, so every non-bool flag is covered.
func TestSplitArgs_EveryValueFlagKeepsItsValue(t *testing.T) {
	fs := splitArgsFixture(t)
	for _, tc := range []struct{ flag, value string }{
		{"--path", "src"},
		{"--changed-since", "2h"},
		{"--changed-vs", "diff"},
		{"--max-parallel", "3"},
		{"--verify-cmd", "go test ./..."},
		{"--verify-timeout", "30s"},
	} {
		t.Run(tc.flag, func(t *testing.T) {
			f, p := splitArgs(fs, []string{tc.flag, tc.value, "workspace-path"})
			if len(p) != 1 || p[0] != "workspace-path" {
				t.Fatalf("the workspace path was lost: positionals=%v (flags=%v)", p, f)
			}
			if len(f) != 2 || f[0] != tc.flag || f[1] != tc.value {
				t.Errorf("flags=%v, want [%s %s]", f, tc.flag, tc.value)
			}
		})
	}
}

// A bool flag must not consume the next token.
func TestSplitArgs_ABoolFlagDoesNotEatThePath(t *testing.T) {
	fs := splitArgsFixture(t)
	f, p := splitArgs(fs, []string{"--report", "."})
	if len(p) != 1 || p[0] != "." {
		t.Errorf("a bool flag swallowed the positional: flags=%v positionals=%v", f, p)
	}
	// --flag=value carries its own value and must not consume the next token.
	f2, p2 := splitArgs(fs, []string{"--mode=patch", "."})
	if len(p2) != 1 || p2[0] != "." {
		t.Errorf("--flag=value swallowed the positional: flags=%v positionals=%v", f2, p2)
	}
}

func TestGatingCode(t *testing.T) {
	if gatingCode(false, 3) != 0 {
		t.Error("findings without gating should exit 0")
	}
	if gatingCode(true, 0) != 0 {
		t.Error("no findings with gating should exit 0")
	}
	if gatingCode(true, 2) != int(fault.Findings) {
		t.Error("findings with gating should exit 1")
	}
}
