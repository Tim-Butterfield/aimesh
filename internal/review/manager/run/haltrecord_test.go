package run

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Tim-Butterfield/aimesh/internal/fake"
	"github.com/Tim-Butterfield/aimesh/internal/jsonschema"
	"github.com/Tim-Butterfield/aimesh/internal/review"
)

// haltRecordSchemaPath is the published schema every halt-record.json must satisfy.
func haltRecordSchemaPath(t *testing.T) string {
	t.Helper()
	return filepath.Join(repoRootFromPackage(t), "docs", "schema", "halt-record.schema.json")
}

// validHaltRecord validates the halt record at p against the published schema and returns it decoded.
func validHaltRecord(t *testing.T, p string) map[string]any {
	t.Helper()
	b, err := os.ReadFile(p)
	if err != nil {
		t.Fatalf("a halted run must write %s: %v", p, err)
	}
	schema, cerr := jsonschema.CompileFile(haltRecordSchemaPath(t))
	if cerr != nil {
		t.Fatalf("compile halt-record.schema.json: %v", cerr)
	}
	if verr := schema.ValidateJSON(b); verr != nil {
		t.Fatalf("%s does not validate against docs/schema/halt-record.schema.json: %v\n%s", p, verr, b)
	}
	var rec map[string]any
	if err := json.Unmarshal(b, &rec); err != nil {
		t.Fatal(err)
	}
	return rec
}

// A halt a call caused writes its record in that call's directory, naming the call and the class.
func TestHaltRecord_CallHaltValidatesAgainstItsSchema(t *testing.T) {
	m := newManager(t, fake.IdentityMismatch)
	ws, _ := makeWorkspace(t)
	out, err := m.Run(Request{Workspace: ws, Mode: review.ModeReport, Surface: "cli"})
	if err == nil || out.Status != "halted" {
		t.Fatalf("want a Class E halt, got status %q err %v", out.Status, err)
	}
	rec := validHaltRecord(t, filepath.Join(out.RunDir, "calls", "c-0001", "halt-record.json"))
	if rec["callId"] != "c-0001" || rec["haltClass"] != "E" || rec["reasonCode"] != "model_identity_mismatch" {
		t.Errorf("record = %v, want callId c-0001, haltClass E, reasonCode model_identity_mismatch", rec)
	}
}

// A halt that belongs to no call writes its record at the run root, without a callId.
func TestHaltRecord_RunHaltValidatesAgainstItsSchema(t *testing.T) {
	m := newManager(t, fake.Valid)
	ws, _ := makeWorkspace(t)
	spec := filepath.Join(ws, "spec.md")
	if err := os.WriteFile(spec, []byte("the current spec\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	out, err := m.Run(Request{Workspace: ws, Mode: review.ModeReport, Surface: "cli",
		Authority: []review.AuthorityDoc{{Name: "spec", Path: spec, ExpectedHash: strings.Repeat("0", 64)}}})
	if err == nil || out.Status != "halted" {
		t.Fatalf("want an authority halt, got status %q err %v", out.Status, err)
	}
	rec := validHaltRecord(t, filepath.Join(out.RunDir, "halt-record.json"))
	if _, has := rec["callId"]; has {
		t.Errorf("a run-level halt record names a call: %v", rec)
	}
}

// A halt with a classified signal records it within the schema's enum.
func TestHaltRecord_SignalValidatesAgainstItsSchema(t *testing.T) {
	m := newManager(t, fake.ExitError) // a non-zero exit whose stderr carries a login hint
	ws, _ := makeWorkspace(t)
	out, err := m.Run(Request{Workspace: ws, Mode: review.ModeReport, Surface: "cli"})
	if err == nil {
		t.Fatal("a non-zero adapter exit must halt the run")
	}
	records, _ := filepath.Glob(filepath.Join(out.RunDir, "calls", "*", "halt-record.json"))
	if len(records) != 1 {
		t.Fatalf("want the halting call's halt-record.json, got %v", records)
	}
	if rec := validHaltRecord(t, records[0]); rec["signal"] != "login_required" {
		t.Errorf("signal = %v, want login_required", rec["signal"])
	}
}

// The validation above is not vacuous: the same schema refuses a record that breaks it.
func TestHaltRecord_SchemaRefusesABrokenRecord(t *testing.T) {
	schema, err := jsonschema.CompileFile(haltRecordSchemaPath(t))
	if err != nil {
		t.Fatalf("compile halt-record.schema.json: %v", err)
	}
	good := `{"schemaVersion":1,"runId":"r","reasonCode":"model_identity_mismatch","exitCode":5,"detail":"d","occurredAt":"2026-01-01T00:00:00Z"}`
	if verr := schema.ValidateJSON([]byte(good)); verr != nil {
		t.Fatalf("a well-formed record was refused: %v", verr)
	}
	for name, bad := range map[string]string{
		"prose reasonCode": `{"schemaVersion":1,"runId":"r","reasonCode":"The model was wrong","exitCode":5,"detail":"d","occurredAt":"2026-01-01T00:00:00Z"}`,
		"unknown field":    `{"schemaVersion":1,"runId":"r","reasonCode":"x","exitCode":5,"detail":"d","occurredAt":"2026-01-01T00:00:00Z","extra":1}`,
		"missing detail":   `{"schemaVersion":1,"runId":"r","reasonCode":"x","exitCode":5,"occurredAt":"2026-01-01T00:00:00Z"}`,
		"unknown class":    `{"schemaVersion":1,"runId":"r","reasonCode":"x","exitCode":5,"detail":"d","occurredAt":"2026-01-01T00:00:00Z","haltClass":"Z"}`,
	} {
		if schema.ValidateJSON([]byte(bad)) == nil {
			t.Errorf("%s: the schema accepted a broken record", name)
		}
	}
}
