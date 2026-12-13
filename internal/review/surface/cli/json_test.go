package cli

import (
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Tim-Butterfield/aimesh/internal/fault"
	"github.com/Tim-Butterfield/aimesh/internal/review/engine/runview"
)

// jsonWorkspace is a deterministic single-file workspace for the projection tests.
func jsonWorkspace(t *testing.T) string {
	t.Helper()
	ws := t.TempDir()
	if err := os.WriteFile(filepath.Join(ws, "main.go"), []byte("package main\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	return ws
}

func hermeticReview(t *testing.T, scenario string) {
	t.Helper()
	t.Setenv("AIMESH_HOME", t.TempDir())
	t.Setenv("REVIEWMESH_ARTIFACT_DIR", t.TempDir())
	t.Setenv("REVIEWMESH_FAKE_SCENARIO", scenario)
}

// The success projection is exactly one JSON object on stdout; the run line and identity caveats go
// to stderr.
func TestReview_JSON_Success(t *testing.T) {
	hermeticReview(t, "valid")
	code, out, errs := run(t, "review", "--report", "--json", "--profile", "fake-smoke", jsonWorkspace(t))
	if code != int(fault.OK) {
		t.Fatalf("exit=%d stderr=%s", code, errs)
	}
	var view runview.View
	dec := json.NewDecoder(strings.NewReader(out))
	if err := dec.Decode(&view); err != nil {
		t.Fatalf("stdout is not a single JSON object: %v\nstdout:\n%s", err, out)
	}
	// A second decode must reach the end: Decoder.More alone would accept a stray closing bracket.
	var extra json.RawMessage
	if err := dec.Decode(&extra); err != io.EOF {
		t.Errorf("stdout carries more than the projection (%v) — it must be the ONLY thing on stdout", err)
	}
	if strings.Contains(out, "run: ") || strings.Contains(out, "review complete") {
		t.Errorf("progress text leaked onto stdout:\n%s", out)
	}
	if !strings.Contains(errs, "run: ") {
		t.Errorf("the run: line must still be reported, on stderr; stderr:\n%s", errs)
	}

	if view.SchemaVersion != runview.SchemaVersion {
		t.Errorf("schemaVersion = %d, want %d", view.SchemaVersion, runview.SchemaVersion)
	}
	if view.Status != "stable" {
		t.Errorf("status = %q, want stable", view.Status)
	}
	if view.Mode != "report" {
		t.Errorf("mode = %q, want report", view.Mode)
	}
	if view.RunID == "" || view.RunDir == "" {
		t.Errorf("runId/runDir missing: %+v", view)
	}
	if view.HaltRecord != nil {
		t.Errorf("a successful run must carry no haltRecord: %+v", view.HaltRecord)
	}
	if len(view.Findings) == 0 {
		t.Fatal("the `valid` scenario produces one finding; projection has none")
	}
	f := view.Findings[0]
	if f.ID == "" || f.Summary == "" || f.Severity == "" || f.Disposition == "" {
		t.Errorf("finding is missing required projection fields: %+v", f)
	}
	if f.File == "" {
		t.Errorf("finding has no file: %+v", f)
	}
	// Counts are host-computed and must agree with the arrays they summarize.
	if view.Counts.Findings != len(view.Findings) {
		t.Errorf("counts.findings = %d, want %d", view.Counts.Findings, len(view.Findings))
	}
	if view.Counts.BySeverity[f.Severity] == 0 {
		t.Errorf("counts.bySeverity missing %q: %+v", f.Severity, view.Counts.BySeverity)
	}
	if view.Counts.ByDisposition[f.Disposition] == 0 {
		t.Errorf("counts.byDisposition missing %q: %+v", f.Disposition, view.Counts.ByDisposition)
	}
}

// A halted run still emits the projection with the halt record, and the exit code is unchanged by
// --json. The halt here is unusable output (Class G).
func TestReview_JSON_Halted(t *testing.T) {
	hermeticReview(t, "malformed")
	code, out, errs := run(t, "review", "--report", "--json", "--profile", "fake-smoke", jsonWorkspace(t))
	if code != int(fault.Internal) {
		t.Fatalf("exit = %d, want %d (malformed output); stderr=%s", code, fault.Internal, errs)
	}
	var view runview.View
	if err := json.Unmarshal([]byte(out), &view); err != nil {
		t.Fatalf("a halted run must still emit the projection: %v\nstdout:\n%s", err, out)
	}
	if view.Status != "halted" {
		t.Errorf("status = %q, want halted", view.Status)
	}
	if view.HaltRecord == nil {
		t.Fatal("halted run has no haltRecord")
	}
	h := view.HaltRecord
	if h.HaltClass != "G" {
		t.Errorf("haltClass = %q, want G", h.HaltClass)
	}
	if h.ExitCode != int(fault.Internal) {
		t.Errorf("haltRecord.exitCode = %d, want %d", h.ExitCode, fault.Internal)
	}
	if h.Message == "" {
		t.Error("haltRecord carries no human message")
	}
	// The fixture's malformed output is classified with a specific code; an empty one would also pass a
	// shape check, so the value is pinned.
	if h.ReasonCode != "reviewer_result_unparseable" {
		t.Errorf("reasonCode = %q, want reviewer_result_unparseable", h.ReasonCode)
	}
	// The human error line still goes to stderr.
	if !strings.Contains(errs, "aimesh review:") {
		t.Errorf("the human error line must stay on stderr; stderr:\n%s", errs)
	}
}

// A proven model-identity mismatch halts with the model exit code (5) and projects a Class E halt
// record with the machine reason code.
func TestReview_JSON_IdentityMismatchHaltsClassE(t *testing.T) {
	hermeticReview(t, "identity_mismatch")
	code, out, errs := run(t, "review", "--report", "--json", "--profile", "fake-smoke", jsonWorkspace(t))
	if code != int(fault.Model) {
		t.Fatalf("exit = %d, want %d (model); stderr=%s", code, fault.Model, errs)
	}
	var view runview.View
	if err := json.Unmarshal([]byte(out), &view); err != nil {
		t.Fatalf("projection: %v\nstdout:\n%s", err, out)
	}
	if view.Status != "halted" || view.HaltRecord == nil {
		t.Fatalf("a proven identity mismatch must halt: status=%q haltRecord=%+v", view.Status, view.HaltRecord)
	}
	if h := view.HaltRecord; h.HaltClass != "E" || h.ReasonCode != "model_identity_mismatch" || h.ExitCode != int(fault.Model) {
		t.Errorf("haltRecord = %+v, want Class E model_identity_mismatch exit 5", h)
	}
}

// The default rendering is unchanged; --json is opt-in.
func TestReview_NoJSON_Unchanged(t *testing.T) {
	hermeticReview(t, "valid")
	code, out, errs := run(t, "review", "--report", "--profile", "fake-smoke", jsonWorkspace(t))
	if code != int(fault.OK) {
		t.Fatalf("exit=%d stderr=%s", code, errs)
	}
	if !strings.Contains(out, "run: ") || !strings.Contains(out, "review complete: mode=report") {
		t.Errorf("default stdout changed:\n%s", out)
	}
	if strings.Contains(out, "\"schemaVersion\"") {
		t.Error("the projection must not appear without --json")
	}
}

// A review of a read-denied path is refused before any run as a containment halt (M6, exit 6), with
// the machine reason code.
func TestReview_JSON_RefusesSecretWorkspace(t *testing.T) {
	hermeticReview(t, "valid")
	ws := t.TempDir()
	secret := filepath.Join(ws, ".env")
	if err := os.WriteFile(secret, []byte("SECRET=1\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	code, out, errs := run(t, "review", "--report", "--json", "--profile", "fake-smoke", secret)
	if code != int(fault.Containment) {
		t.Errorf("exit = %d, want %d", code, fault.Containment)
	}
	if !strings.Contains(errs, "scope_read_denied") || !strings.Contains(errs, "(M6)") {
		t.Errorf("the refusal must name the machine reason code and the M6 halt; stderr:\n%s", errs)
	}
	// The refusal precedes any run, so there is no projection: stdout stays empty rather than carrying
	// prose a JSON consumer would fail to parse.
	if strings.TrimSpace(out) != "" {
		t.Errorf("a pre-run refusal wrote to stdout under --json:\n%s", out)
	}
}

// A denylisted authority manifest is a containment refusal (M6, exit 6), as the workspace path is,
// not a usage error.
func TestReview_DeniedAuthorityManifestIsContainment(t *testing.T) {
	hermeticReview(t, "valid")
	dir := t.TempDir()
	manifest := filepath.Join(dir, ".env.json")
	if err := os.WriteFile(manifest, []byte(`[]`), 0o644); err != nil {
		t.Fatal(err)
	}
	code, _, errs := run(t, "review", "--report", "--authority-manifest", manifest, "--profile", "fake-smoke", jsonWorkspace(t))
	if code != int(fault.Containment) {
		t.Errorf("exit = %d, want %d; stderr=%s", code, fault.Containment, errs)
	}
	if !strings.Contains(errs, "scope_read_denied") || !strings.Contains(errs, "(M6)") {
		t.Errorf("the refusal must name the machine reason code and the M6 halt; stderr:\n%s", errs)
	}
}

// A manifest that declares no `authority` array is refused rather than becoming a run with no
// authority; an explicit empty array is a deliberate declaration and is accepted.
func TestReadAuthorityManifest_RequiresAnAuthorityArray(t *testing.T) {
	dir := t.TempDir()
	for _, body := range []string{`{}`, `null`, `{"authority": null}`, `"x"`} {
		p := filepath.Join(dir, "m.json")
		if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
		if _, err := readAuthorityManifest(p); err == nil {
			t.Errorf("manifest %s was accepted", body)
		}
	}
	for _, body := range []string{`[]`, `{"authority": []}`} {
		p := filepath.Join(dir, "m.json")
		if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
		if _, err := readAuthorityManifest(p); err != nil {
			t.Errorf("manifest %s was refused: %v", body, err)
		}
	}
}

// One run reviews one workspace: extra operands are refused, not dropped.
func TestReview_ExtraPathsAreRefused(t *testing.T) {
	hermeticReview(t, "valid")
	code, _, errs := run(t, "review", "--ci", "--profile", "fake-smoke", jsonWorkspace(t), jsonWorkspace(t))
	if code != int(fault.Usage) || !strings.Contains(errs, "exactly one <path>") {
		t.Errorf("exit = %d, want %d refusing the second path; stderr=%s", code, fault.Usage, errs)
	}
}

// With no mode named, --select's refusal names the mode the run would have.
func TestParseSelection_NamesReportWhenNoModeGiven(t *testing.T) {
	_, err := parseSelection(setFlags{"sha256:abc"}, "")
	if err == nil || !strings.Contains(err.Error(), "report mode writes nothing") {
		t.Errorf("err = %v, want it to name report mode", err)
	}
}

// The doctor projection leaves exit semantics unchanged.
func TestDoctor_JSON(t *testing.T) {
	t.Setenv("AIMESH_HOME", t.TempDir())
	t.Setenv("REVIEWMESH_ARTIFACT_DIR", t.TempDir())
	code, out, errs := run(t, "doctor", "--json")
	var view struct {
		SchemaVersion int  `json:"schemaVersion"`
		OK            bool `json:"ok"`
		Checks        []struct {
			Name   string `json:"name"`
			OK     bool   `json:"ok"`
			Detail string `json:"detail"`
			Probe  bool   `json:"probe"`
		} `json:"checks"`
	}
	if err := json.Unmarshal([]byte(out), &view); err != nil {
		t.Fatalf("doctor --json is not parseable: %v\nstdout:\n%s\nstderr:%s", err, out, errs)
	}
	if view.SchemaVersion != 1 {
		t.Errorf("schemaVersion = %d, want 1", view.SchemaVersion)
	}
	if len(view.Checks) == 0 {
		t.Fatal("no checks in the projection")
	}
	for _, c := range view.Checks {
		if c.Name == "" {
			t.Errorf("check with no name: %+v", c)
		}
	}
	// ok exits 0, not ok exits 3.
	wantCode := int(fault.OK)
	if !view.OK {
		wantCode = int(fault.Config)
	}
	if code != wantCode {
		t.Errorf("exit = %d, want %d for ok=%v", code, wantCode, view.OK)
	}
	if strings.Contains(out, "doctor: all static checks") || strings.Contains(out, "[ok  ]") {
		t.Error("the human report must not be mixed into the JSON stream")
	}
}

// --json cannot be combined with an interactive repair.
func TestDoctor_JSON_RejectsFix(t *testing.T) {
	code, _, errs := run(t, "doctor", "--json", "--fix")
	if code != int(fault.Usage) {
		t.Errorf("exit = %d, want %d", code, fault.Usage)
	}
	if !strings.Contains(errs, "--json cannot be combined with --fix") {
		t.Errorf("stderr should explain the conflict:\n%s", errs)
	}
}
