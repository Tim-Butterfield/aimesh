package run

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/Tim-Butterfield/aimesh/internal/fake"
	"github.com/Tim-Butterfield/aimesh/internal/fault"
	"github.com/Tim-Butterfield/aimesh/internal/review"
	"github.com/Tim-Butterfield/aimesh/internal/review/access/config"
	"github.com/Tim-Butterfield/modelcall"
	"github.com/Tim-Butterfield/modelcall/shell"
)

const validReviewerResult = `{"schemaVersion":1,"role":"reviewer","phase":"semantic_iterate","summary":"one issue","verdict":"request_changes","findings":[{"id":"F-1","kind":"fail","severity":"high","title":"Example","file":"main.go","location":"1","source":"reviewer"}]}`

// The Manager re-keys findings to unique host ids (f1..fN) before the host call, so
// host fixtures adjudicate "f1" (the single reviewer finding), not the reviewer's id.
const validHostAdjudication = `{"schemaVersion":1,"role":"author_remediator","phase":"semantic_adjudicate","adjudications":[{"findingId":"f1","validity":"valid","decisionState":"reported_valid","severityAdjusted":"high","reasoning":"supported by main.go"}]}`

const invalidHostAdjudication = `{"schemaVersion":1,"role":"author_remediator","phase":"semantic_adjudicate","adjudications":[{"findingId":"f1","validity":"invalid","decisionState":"invalid","reasoning":"not supported by the shown files"}]}`

// fakeOllamaBin writes an executable /bin/sh that ignores its args and prints body.
func fakeOllamaBin(t *testing.T, body string) string {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("fake POSIX ollama binary; the real adapter path is verify-on-windows")
	}
	p := filepath.Join(t.TempDir(), "ollama")
	if err := os.WriteFile(p, []byte("#!/bin/sh\ncat <<'JSON'\n"+body+"\nJSON\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	return p
}

// fakeOllamaTwoCall writes a /bin/sh that returns hostJSON for an adjudication prompt
// (the prompt contains "HOST ADJUDICATOR") and reviewerJSON otherwise — so one binary
// serves both the reviewer and host-adjudication calls of the local two-call path. The
// ollama recipe delivers the prompt on stdin, so the script reads it from there.
func fakeOllamaTwoCall(t *testing.T, reviewerJSON, hostJSON string) string {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("fake POSIX ollama binary; the real adapter path is verify-on-windows")
	}
	p := filepath.Join(t.TempDir(), "ollama")
	script := "#!/bin/sh\nprompt=$(cat)\ncase \"$prompt\" in\n  *'HOST ADJUDICATOR'*) cat <<'HOSTJSON'\n" + hostJSON + "\nHOSTJSON\n  ;;\n  *) cat <<'REVJSON'\n" + reviewerJSON + "\nREVJSON\n  ;;\nesac\n"
	if err := os.WriteFile(p, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	return p
}

func ollamaManager(t *testing.T, recipe shell.Recipe, binPath, tag string) *Manager {
	t.Helper()
	return &Manager{
		Cfg: config.WithOllamaModel(config.WithExampleProfiles(config.Default()), tag),
		Adapters: map[string]modelcall.Adapter{
			"fake":   fake.New(fake.Valid),
			"ollama": shell.New(recipe, binPath, time.Minute),
		},
		ArtifactDir: t.TempDir(),
		TempBase:    t.TempDir(),
	}
}

func TestOllamaManagerPath_FakeBinaryReportSucceeds(t *testing.T) {
	bin := fakeOllamaTwoCall(t, validReviewerResult, validHostAdjudication)
	m := ollamaManager(t, shell.Recipes()["ollama"], bin, "stub-model:tag")
	ws, _ := makeWorkspace(t)
	out, err := m.Run(Request{Workspace: ws, Mode: review.ModeReport, Surface: "cli", Profile: "fully-local-ollama"})
	if err != nil {
		t.Fatalf("ollama Manager-path report failed: %v", err)
	}
	if out.Status != "stable" {
		t.Errorf("status = %q, want stable", out.Status)
	}
	if len(out.Findings) != 1 {
		t.Errorf("findings = %d, want 1", len(out.Findings))
	}
	// audit artifacts are written, including the separate host-adjudication call
	for _, p := range []string{
		"resolved-plan.json",
		filepath.Join("calls", "c-0001-host", "call-status.json"),
		filepath.Join("decisions", "host-adjudication.json"),
	} {
		if _, err := os.Stat(filepath.Join(out.RunDir, p)); err != nil {
			t.Errorf("expected audit artifact %s: %v", p, err)
		}
	}
}

// TestHostAdjudication_SeesOnlyTheSelectedFiles: a scoped run shows the host adjudicator the same
// files the reviewers saw, not the whole workspace copy. Unselected content never leaves the machine,
// and the adjudication prompt stays the size of the reviewed set.
func TestHostAdjudication_SeesOnlyTheSelectedFiles(t *testing.T) {
	bin := fakeOllamaTwoCall(t, validReviewerResult, validHostAdjudication)
	m := ollamaManager(t, shell.Recipes()["ollama"], bin, "stub-model:tag")
	ws, _ := makeWorkspace(t)
	mustWrite(t, filepath.Join(ws, "notes", "private.md"), "out-of-scope-marker\n")

	out, err := m.Run(Request{Workspace: ws, Mode: review.ModeReport, Surface: "cli",
		Profile: "fully-local-ollama", Scope: Scope{Paths: []string{"main.go"}}})
	if err != nil {
		t.Fatalf("scoped report failed: %v", err)
	}
	prompt := readFileT(t, filepath.Join(out.RunDir, "calls", "c-0001-host", "prompt.md"))
	if !strings.Contains(prompt, `"main.go" ===`+"\npackage main\n\nfunc main() {}\n") {
		t.Error("the host adjudication prompt omits the selected file")
	}
	if strings.Contains(prompt, "out-of-scope-marker") {
		t.Error("the host adjudication prompt carries a file the scope did not select")
	}
}

// TestHostAdjudication_CannotRaiseSeverityOrClaimApplied: the host model's answer is checked, not
// copied. It may lower a reviewer's severity but never raise it, and a finding it judged invalid is
// invalid whatever state it named.
func TestHostAdjudication_CannotRaiseSeverityOrClaimApplied(t *testing.T) {
	cases := []struct {
		name, host string
		check      func(t *testing.T, d review.Decision)
	}{
		{"a raise is ignored",
			`{"schemaVersion":1,"role":"author_remediator","phase":"semantic_adjudicate","adjudications":[{"findingId":"f1","validity":"valid","decisionState":"reported_valid","severityAdjusted":"critical","reasoning":"r"}]}`,
			func(t *testing.T, d review.Decision) {
				if d.SeverityAdjusted != review.SeverityHigh {
					t.Errorf("severityAdjusted = %q, want the reviewer's high to stand", d.SeverityAdjusted)
				}
			}},
		{"a lowering is kept",
			`{"schemaVersion":1,"role":"author_remediator","phase":"semantic_adjudicate","adjudications":[{"findingId":"f1","validity":"valid","decisionState":"reported_valid","severityAdjusted":"low","reasoning":"r"}]}`,
			func(t *testing.T, d review.Decision) {
				if d.SeverityAdjusted != review.SeverityLow {
					t.Errorf("severityAdjusted = %q, want low", d.SeverityAdjusted)
				}
			}},
		{"invalid but applied is invalid",
			`{"schemaVersion":1,"role":"author_remediator","phase":"semantic_adjudicate","adjudications":[{"findingId":"f1","validity":"invalid","decisionState":"applied","reasoning":"r"}]}`,
			func(t *testing.T, d review.Decision) {
				if d.Valid || d.State == review.StateApplied {
					t.Errorf("decision = valid %v, state %q; an invalid finding must not be recorded as applied", d.Valid, d.State)
				}
			}},
		// A report run writes nothing, so a valid finding the host calls applied is reported, not
		// recorded as an edit.
		{"valid but applied is reported",
			`{"schemaVersion":1,"role":"author_remediator","phase":"semantic_adjudicate","adjudications":[{"findingId":"f1","validity":"valid","decisionState":"applied","reasoning":"r"}]}`,
			func(t *testing.T, d review.Decision) {
				if !d.Valid || d.State != review.StateReportedValid {
					t.Errorf("decision = valid %v, state %q; want valid reported_valid", d.Valid, d.State)
				}
			}},
		// already_addressed is the run's own record of earlier cycles, never the host's to claim.
		{"valid but already addressed is reported",
			`{"schemaVersion":1,"role":"author_remediator","phase":"semantic_adjudicate","adjudications":[{"findingId":"f1","validity":"valid","decisionState":"already_addressed","reasoning":"r"}]}`,
			func(t *testing.T, d review.Decision) {
				if !d.Valid || d.State != review.StateReportedValid {
					t.Errorf("decision = valid %v, state %q; want valid reported_valid", d.Valid, d.State)
				}
			}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			bin := fakeOllamaTwoCall(t, validReviewerResult, tc.host)
			m := ollamaManager(t, shell.Recipes()["ollama"], bin, "stub-model:tag")
			ws, file := makeWorkspace(t)
			before := read(t, file)
			out, err := m.Run(Request{Workspace: ws, Mode: review.ModeReport, Surface: "cli", Profile: "fully-local-ollama"})
			if err != nil {
				t.Fatalf("report failed: %v", err)
			}
			if len(out.Decisions) != 1 {
				t.Fatalf("decisions = %d, want 1", len(out.Decisions))
			}
			if out.Applied != 0 || read(t, file) != before {
				t.Errorf("a report run recorded or made an edit: applied %d", out.Applied)
			}
			tc.check(t, out.Decisions[0])
		})
	}
}

// TestHostAdjudication_ValidButAppliedIsNotFedForward: in an apply run, a valid finding the host
// calls `applied` goes through the write path like any accepted finding; the host's word alone never
// records it as applied or carries it forward as fixed. Narrowing the write to another fingerprint
// leaves it unwritten, and it must not then be recorded as applied.
func TestHostAdjudication_ValidButAppliedIsNotFedForward(t *testing.T) {
	host := `{"schemaVersion":1,"role":"author_remediator","phase":"semantic_adjudicate","adjudications":[{"findingId":"f1","validity":"valid","decisionState":"applied","reasoning":"r"}]}`
	bin := fakeOllamaTwoCall(t, validReviewerResult, host)
	m := ollamaManager(t, shell.Recipes()["ollama"], bin, "stub-model:tag")
	one := 1
	m.Cfg.Review.MaxOuterCycles = &one
	ws, file := makeWorkspace(t)
	before := read(t, file)
	out, err := m.Run(Request{Workspace: ws, Mode: review.ModeApply, Surface: "cli", Profile: "fully-local-ollama",
		Select: []string{"sha256:does-not-name-the-finding"}})
	// The selection names nothing, so the write window refuses it, after adjudication.
	if got := fault.ReasonOf(err); got != ReasonSelectionMatchedNothing {
		t.Fatalf("reasonCode = %q, want %q (err=%v)", got, ReasonSelectionMatchedNothing, err)
	}
	mustExist(t, filepath.Join(out.RunDir, "calls", "c-0001-host", "call-status.json"))
	if len(out.Decisions) != 1 || !out.Decisions[0].Valid {
		t.Fatalf("the host's valid adjudication of the fixture finding must be on the outcome, got %+v", out.Decisions)
	}
	for i, d := range out.Decisions {
		if d.State == review.StateApplied {
			t.Errorf("finding %s recorded as applied though nothing wrote it", out.Findings[i].ID)
		}
	}
	if read(t, file) != before {
		t.Error("an unselected finding was written")
	}
}

// hostModelManager wires reviewer→fake and author_remediator→ollama(shell) so the
// host-adjudication model call is exercised deterministically via a fake binary.
func hostModelManager(t *testing.T, hostRecipe shell.Recipe, hostBin string, reviewerScenario fake.Scenario) *Manager {
	t.Helper()
	cfg := config.WithOllamaModel(config.WithExampleProfiles(config.Default()), "stub:tag")
	cfg.Profiles["host-test"] = config.Profile{
		Lanes: map[string]config.Lane{
			"reviewer":          {Execution: "adapter", Adapter: "fake", Model: "fake-model"},
			"author_remediator": {Execution: "host", Adapter: "ollama", Model: "ollama-local"},
		},
	}
	return &Manager{
		Cfg: cfg,
		Adapters: map[string]modelcall.Adapter{
			"fake":   fake.New(reviewerScenario),
			"ollama": shell.New(hostRecipe, hostBin, time.Minute),
		},
		ArtifactDir: t.TempDir(),
		TempBase:    t.TempDir(),
	}
}

func TestHostAdjudication_InvalidPreventsApply(t *testing.T) {
	bin := fakeOllamaTwoCall(t, validReviewerResult, invalidHostAdjudication)
	m := ollamaManager(t, shell.Recipes()["ollama"], bin, "stub:tag")
	ws, file := makeWorkspace(t)
	out, err := m.Run(Request{Workspace: ws, Mode: review.ModeApply, Surface: "cli", Profile: "fully-local-ollama"})
	if err != nil {
		t.Fatalf("apply: %v", err)
	}
	if out.Status != "stable" {
		t.Errorf("status = %q, want stable", out.Status)
	}
	if strings.Contains(read(t, file), "// reviewmesh[") {
		t.Error("a host-invalidated finding must not be applied")
	}
}

func TestHostAdjudication_DeferredNotApplied(t *testing.T) {
	// validity "valid" but a non-apply decisionState (deferred) must NOT be applied.
	deferred := `{"schemaVersion":1,"role":"author_remediator","phase":"semantic_adjudicate","adjudications":[{"findingId":"f1","validity":"valid","decisionState":"upstream_conflict_deferred","reasoning":"conflicts with upstream authority"}]}`
	bin := fakeOllamaTwoCall(t, validReviewerResult, deferred)
	m := ollamaManager(t, shell.Recipes()["ollama"], bin, "stub:tag")
	ws, file := makeWorkspace(t)
	out, err := m.Run(Request{Workspace: ws, Mode: review.ModeApply, Surface: "cli", Profile: "fully-local-ollama"})
	if err != nil {
		t.Fatalf("apply: %v", err)
	}
	if out.Status != "stable" {
		t.Errorf("status = %q, want stable", out.Status)
	}
	if strings.Contains(read(t, file), "// reviewmesh[") {
		t.Error("a deferred (valid but non-apply) host verdict must not be applied")
	}
}

func TestHostAdjudication_MissingHaltsClassG(t *testing.T) {
	missing := `{"schemaVersion":1,"role":"author_remediator","phase":"semantic_adjudicate","adjudications":[]}`
	bin := fakeOllamaTwoCall(t, validReviewerResult, missing)
	m := ollamaManager(t, shell.Recipes()["ollama"], bin, "stub:tag")
	ws, _ := makeWorkspace(t)
	out, err := m.Run(Request{Workspace: ws, Mode: review.ModeReport, Surface: "cli", Profile: "fully-local-ollama"})
	if fault.CodeOf(err) != fault.Internal {
		t.Fatalf("exit code = %d, want %d (Class G)", fault.CodeOf(err), fault.Internal)
	}
	mustExist(t, filepath.Join(out.RunDir, "calls", "c-0001-host", "retry-1", "prompt.md")) // host retried
}

// provingOther is the ollama recipe changed to report proving evidence that another model served
// every call: a real substitution, as a CLI with a usage envelope would show it.
func provingOther(served string) shell.Recipe {
	recipe := shell.Recipes()["ollama"]
	recipe.Evidence = modelcall.EvidenceProving
	recipe.ParseIdentity = func(_, _ []byte, _ modelcall.Call) []modelcall.Candidate {
		return []modelcall.Candidate{{Model: served}}
	}
	return recipe
}

// assertMismatchHaltE checks a run halted on a proven identity mismatch: a model fault (exit 5), Class
// E, with the mismatch recorded on the call.
func assertMismatchHaltE(t *testing.T, out review.RunOutcome, err error, callID, served string) {
	t.Helper()
	if fault.CodeOf(err) != fault.Model || fault.ReasonOf(err) != "model_identity_mismatch" {
		t.Fatalf("a proven mismatch must halt as a model fault, got code %d reason %q: %v", fault.CodeOf(err), fault.ReasonOf(err), err)
	}
	if out.Halt == nil || *out.Halt != "E" || out.Status != "halted" {
		t.Fatalf("the run must halt with Class E, got status %q halt %v", out.Status, out.Halt)
	}
	cs := readCallStatus(t, out.RunDir, callID)
	if cs.VerificationStatus != review.VerifMismatch || cs.ActualModel != served || cs.HaltClass == nil || *cs.HaltClass != "E" {
		t.Errorf("call-status must record the mismatch: status %q actual %q halt %v", cs.VerificationStatus, cs.ActualModel, cs.HaltClass)
	}
}

// The adjudicating host decides which findings are valid, so proof that another model is adjudicating
// halts the run.
func TestHostAdjudication_IdentityMismatchHalts(t *testing.T) {
	bin := fakeOllamaBin(t, validHostAdjudication)
	m := hostModelManager(t, provingOther("wrong-host-model"), bin, fake.Valid)
	ws, _ := makeWorkspace(t)
	out, err := m.Run(Request{Workspace: ws, Mode: review.ModeReport, Surface: "cli", Profile: "host-test"})
	assertMismatchHaltE(t, out, err, "c-0001-host", "wrong-host-model")
}

func TestHostAdjudication_NoFindingsSkipsHostCall(t *testing.T) {
	bin := fakeOllamaBin(t, validHostAdjudication)
	m := hostModelManager(t, shell.Recipes()["ollama"], bin, fake.Empty)
	ws, _ := makeWorkspace(t)
	out, err := m.Run(Request{Workspace: ws, Mode: review.ModeReport, Surface: "cli", Profile: "host-test"})
	if err != nil {
		t.Fatalf("report: %v", err)
	}
	if _, statErr := os.Stat(filepath.Join(out.RunDir, "calls", "c-0001-host")); !os.IsNotExist(statErr) {
		t.Error("no findings ⇒ host-adjudication model call must be skipped")
	}
}

// TestOllamaTwoCall_RealHostSmoke runs the local two-call path with a real Ollama host adjudicator over
// a fake reviewer's finding. It is gated on REVIEWMESH_RUN_REAL_OLLAMA_MANAGER_SMOKE=1 and
// REVIEWMESH_OLLAMA_MODEL=<tag>; the fake-binary tests are the deterministic coverage.
func TestOllamaTwoCall_RealHostSmoke(t *testing.T) {
	if os.Getenv("REVIEWMESH_RUN_REAL_OLLAMA_MANAGER_SMOKE") == "" || os.Getenv("REVIEWMESH_OLLAMA_MODEL") == "" {
		t.Skip("gated: set REVIEWMESH_RUN_REAL_OLLAMA_MANAGER_SMOKE=1 and REVIEWMESH_OLLAMA_MODEL=<tag>")
	}
	tag := os.Getenv("REVIEWMESH_OLLAMA_MODEL")
	cfg := config.WithOllamaModel(config.WithExampleProfiles(config.Default()), tag)
	cfg.Profiles["host-test"] = config.Profile{
		Lanes: map[string]config.Lane{
			"reviewer":          {Execution: "adapter", Adapter: "fake", Model: "fake-model"},
			"author_remediator": {Execution: "host", Adapter: "ollama", Model: "ollama-local"},
		},
	}
	m := &Manager{
		Cfg: cfg,
		Adapters: map[string]modelcall.Adapter{
			"fake":   fake.New(fake.Valid),
			"ollama": shell.New(shell.Recipes()["ollama"], "", 3*time.Minute), // real ollama on PATH
		},
		ArtifactDir: t.TempDir(),
		TempBase:    t.TempDir(),
	}
	ws, _ := makeWorkspace(t)
	out, err := m.Run(Request{Workspace: ws, Mode: review.ModeReport, Surface: "cli", Profile: "host-test"})
	t.Logf("real two-call: status=%q err=%v runDir=%s", out.Status, err, out.RunDir)
}

func TestOllamaProfile_UnavailableFailsPreflight(t *testing.T) {
	m := ollamaManager(t, shell.Recipes()["ollama"], "/no/such/ollama-binary", "stub:tag")
	ws, _ := makeWorkspace(t)
	_, err := m.Run(Request{Workspace: ws, Mode: review.ModeReport, Surface: "cli", Profile: "fully-local-ollama"})
	if err == nil {
		t.Fatal("an unavailable ollama binary must fail preflight")
	}
	if fault.CodeOf(err) != fault.Adapter {
		t.Errorf("exit code = %d, want %d (adapter)", fault.CodeOf(err), fault.Adapter)
	}
}

func TestPreflight_AllLanesChecked(t *testing.T) {
	// reviewer on fake (available), author_remediator on ollama (unavailable):
	// preflight must fail because some lane selects an unavailable adapter.
	cfg := config.WithOllamaModel(config.WithExampleProfiles(config.Default()), "x:tag")
	cfg.Profiles["mixed-test"] = config.Profile{
		Lanes: map[string]config.Lane{
			"reviewer":          {Execution: "adapter", Adapter: "fake", Model: "fake-model"},
			"author_remediator": {Execution: "host", Adapter: "ollama", Model: "ollama-local"},
		},
	}
	m := &Manager{
		Cfg: cfg,
		Adapters: map[string]modelcall.Adapter{
			"fake":   fake.New(fake.Valid),
			"ollama": shell.New(shell.Recipes()["ollama"], "/no/such/ollama", time.Minute),
		},
		ArtifactDir: t.TempDir(),
		TempBase:    t.TempDir(),
	}
	ws, _ := makeWorkspace(t)
	_, err := m.Run(Request{Workspace: ws, Mode: review.ModeReport, Surface: "cli", Profile: "mixed-test"})
	if err == nil {
		t.Fatal("a non-reviewer lane on an unavailable adapter must fail preflight")
	}
	if fault.CodeOf(err) != fault.Adapter {
		t.Errorf("exit code = %d, want %d (adapter)", fault.CodeOf(err), fault.Adapter)
	}
}

func TestOllamaShell_IdentityMismatchHalts(t *testing.T) {
	bin := fakeOllamaTwoCall(t, validReviewerResult, validHostAdjudication)
	m := ollamaManager(t, provingOther("some-other-model"), bin, "stub-model:tag")
	ws, _ := makeWorkspace(t)
	out, err := m.Run(Request{Workspace: ws, Mode: review.ModeReport, Surface: "cli", Profile: "fully-local-ollama"})
	assertMismatchHaltE(t, out, err, "c-0001", "some-other-model")
}

// The ollama recipe records that the CLI accepted our tag and nothing more, so its calls carry an
// "accepted" caveat and are never verified by our own argument.
func TestOllamaShell_AcceptedIsACaveat(t *testing.T) {
	bin := fakeOllamaTwoCall(t, validReviewerResult, validHostAdjudication)
	m := ollamaManager(t, shell.Recipes()["ollama"], bin, "stub-model:tag")
	ws, _ := makeWorkspace(t)
	out, err := m.Run(Request{Workspace: ws, Mode: review.ModeReport, Surface: "cli", Profile: "fully-local-ollama"})
	if err != nil {
		t.Fatalf("report: %v", err)
	}
	found := false
	for _, c := range out.IdentityCaveats {
		if c.Status == review.VerifAccepted && c.ReportedModel == "" && c.Evidence == review.EvidenceInvocationTag {
			found = true
		}
	}
	if !found {
		t.Errorf("an accepted ollama tag must be an accepted caveat with no reported model, got %+v", out.IdentityCaveats)
	}
}

// TestOllamaManagerPath_RealSmoke runs the full Manager path against a real local
// Ollama. It is gated (skips unless both env vars are set) because a general model
// will not reliably emit schema-valid ReviewerResult JSON without the full prompt
// template (deferred). Run with:
//
//	REVIEWMESH_OLLAMA_MODEL=<tag> REVIEWMESH_RUN_REAL_OLLAMA_MANAGER_SMOKE=1 \
//	  go test ./internal/review/manager/run -run OllamaManagerPath_RealSmoke -v
func TestOllamaManagerPath_RealSmoke(t *testing.T) {
	if os.Getenv("REVIEWMESH_RUN_REAL_OLLAMA_MANAGER_SMOKE") == "" || os.Getenv("REVIEWMESH_OLLAMA_MODEL") == "" {
		t.Skip("gated: set REVIEWMESH_RUN_REAL_OLLAMA_MANAGER_SMOKE=1 and REVIEWMESH_OLLAMA_MODEL=<tag>")
	}
	tag := os.Getenv("REVIEWMESH_OLLAMA_MODEL")
	m := ollamaManager(t, shell.Recipes()["ollama"], "", tag) // "" → resolve `ollama` on PATH
	ws, _ := makeWorkspace(t)
	out, err := m.Run(Request{Workspace: ws, Mode: review.ModeReport, Surface: "cli", Profile: "fully-local-ollama"})
	t.Logf("real ollama Manager-path: status=%q err=%v runDir=%s", out.Status, err, out.RunDir)
	// We do not assert success: a general model may not emit schema-valid JSON
	// (→ Class G). The full prompt template that makes this reliable is deferred.
}
