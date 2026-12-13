package acp

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Tim-Butterfield/aimesh/internal/fault"
	"github.com/Tim-Butterfield/aimesh/internal/review"
	"github.com/Tim-Butterfield/aimesh/internal/review/manager/run"
	"github.com/Tim-Butterfield/aimesh/internal/workspace"
)

// A mistyped field is refused before any spend rather than dropped: a dropped `select` would widen a
// write to every accepted finding, and a dropped `permissions` would discard a host denial.
func TestParams_AnUnknownFieldIsRefusedNotDropped(t *testing.T) {
	for name, line := range map[string]string{
		"review select":         `{"jsonrpc":"2.0","id":1,"method":"review","params":{"workspace":"/ws","fromRun":"/runs/prior","mode":"apply","selct":["sha1:a"]}}`,
		"prompt select":         `{"jsonrpc":"2.0","id":2,"method":"session/prompt","params":{"sessionId":"s-0001","workspace":"/ws","fromRun":"/runs/prior","mode":"apply","selct":["sha1:a"]}}`,
		"prompt permissions":    `{"jsonrpc":"2.0","id":2,"method":"session/prompt","params":{"sessionId":"s-0001","workspace":"/ws","mode":"apply","permission":{"allowWrite":false}}}`,
		"nested permissions":    `{"jsonrpc":"2.0","id":2,"method":"session/prompt","params":{"sessionId":"s-0001","workspace":"/ws","mode":"apply","permissions":{"allowWrites":false}}}`,
		"prompt inlineWorkspce": `{"jsonrpc":"2.0","id":2,"method":"session/prompt","params":{"sessionId":"s-0001","mode":"report","inlineWorkspce":{"main.go":"package main\n"}}}`,
	} {
		t.Run(name, func(t *testing.T) {
			rec := &recordReviewer{}
			r := serveCaps(t, rec, review.SurfaceCaps{FileRead: true, FileWrite: true}, true,
				`{"jsonrpc":"2.0","id":1,"method":"session/new"}`, line)
			wantInvalidParams(t, r[len(r)-1], "unknown field")
			if rec.mode != "" {
				t.Errorf("the manager ran (mode %q) on a request with a mistyped field", rec.mode)
			}
		})
	}
	// The ACP v1 request fields and the _meta extension point are accepted.
	rec := &recordReviewer{}
	r := serveCaps(t, rec, review.SurfaceCaps{FileRead: true}, true,
		`{"jsonrpc":"2.0","id":1,"method":"session/new"}`,
		`{"jsonrpc":"2.0","id":2,"method":"session/prompt","params":{"sessionId":"s-0001","workspace":"/ws","mode":"report","prompt":[{"type":"text","text":"review"}],"_meta":{"other.host":{"x":1}}}}`)
	if rm := promptMeta(t, r[len(r)-1]); rm["mode"] != "report" {
		t.Errorf("a standard prompt was not run: %v", rm)
	}
}

// A run-forming turn sent as a notification is never run, in any mode: the host would hold no runDir,
// receipt or halt for it. The control sends the same turn with an id and requires it to run.
func TestNotification_ARunFormingTurnIsNotRun(t *testing.T) {
	for _, mode := range []review.Mode{review.ModeReport, review.ModePatch, review.ModeApply} {
		fromRun := ""
		if mode != review.ModeReport {
			fromRun = `"fromRun":"/runs/prior-report-run",`
		}
		reviewParams := fmt.Sprintf(`{"workspace":"/ws",%s"mode":%q}`, fromRun, mode)
		promptParams := fmt.Sprintf(`{"sessionId":"s-0001","workspace":"/ws",%s"mode":%q}`, fromRun, mode)
		for method, params := range map[string]string{"review": reviewParams, "session/prompt": promptParams} {
			t.Run(string(mode)+"/"+method, func(t *testing.T) {
				rec := &recordReviewer{}
				r := serveCaps(t, rec, review.SurfaceCaps{FileRead: true, FileWrite: true}, true,
					`{"jsonrpc":"2.0","id":1,"method":"session/new"}`,
					fmt.Sprintf(`{"jsonrpc":"2.0","method":%q,"params":%s}`, method, params))
				if rec.mode != "" {
					t.Fatalf("a notification-form %s turn reached the manager (mode %q)", mode, rec.mode)
				}
				if len(r) != 1 {
					t.Fatalf("the notification was answered: %v", r)
				}
				rec = &recordReviewer{}
				serveCaps(t, rec, review.SurfaceCaps{FileRead: true, FileWrite: true}, true,
					`{"jsonrpc":"2.0","id":1,"method":"session/new"}`,
					fmt.Sprintf(`{"jsonrpc":"2.0","id":5,"method":%q,"params":%s}`, method, params))
				if rec.mode != mode {
					t.Fatalf("the control %s turn did not run (mode %q)", mode, rec.mode)
				}
			})
		}
	}
}

// Inline content is bounded on ACP exactly as on MCP.
func TestMaterializeInline_IsBounded(t *testing.T) {
	big := strings.Repeat("x", MaxInlineEntryBytes+1)
	if _, err := materializeInline(map[string]string{"big.go": big}, workspace.Overrides{}); err == nil || !strings.Contains(err.Error(), "per-file limit") {
		t.Errorf("an oversized entry was admitted: %v", err)
	}
	many := map[string]string{}
	for i := range MaxInlineEntries + 1 {
		many[fmt.Sprintf("f%d.go", i)] = "x"
	}
	if _, err := materializeInline(many, workspace.Overrides{}); err == nil || !strings.Contains(err.Error(), "entries") {
		t.Errorf("too many entries were admitted: %v", err)
	}
	total := map[string]string{}
	for i := range MaxInlineTotalBytes/MaxInlineEntryBytes + 1 {
		total[string(rune('a'+i))+".go"] = strings.Repeat("x", MaxInlineEntryBytes)
	}
	if _, err := materializeInline(total, workspace.Overrides{}); err == nil || !strings.Contains(err.Error(), "in total") {
		t.Errorf("content over the total limit was admitted: %v", err)
	}
}

// A fromRun write turn reports the operator's verification record, as a full-cycle turn does.
func TestFromRun_VerificationRidesTheResponse(t *testing.T) {
	fr := &fakeRemediator{out: run.RemediateOutcome{
		RunID:   "run-remediate",
		Receipt: run.Receipt{Applied: []run.AppliedFinding{{FindingID: "F1", File: "a.go", State: "applied"}}},
		Verification: &review.VerificationReport{
			Commands: []string{"go test ./..."}, Delta: "broken", Note: "a record, not a verdict",
		},
	}}
	r := serveCaps(t, fr, review.SurfaceCaps{FileRead: true, FileWrite: true}, true,
		`{"jsonrpc":"2.0","id":1,"method":"review","params":{"workspace":"/ws","fromRun":"/runs/prior-report-run","mode":"apply"}}`)
	v, ok := result(t, r[0])["verification"].(map[string]any)
	if !ok || v["delta"] != "broken" {
		t.Fatalf("the fromRun response carries no verification record: %v", result(t, r[0]))
	}
}

// A root spelled through a symbolic link and `..` names one directory as written and another as
// opened, so it is refused.
func TestValidateRoot_RefusesDotDotAfterASymlink(t *testing.T) {
	base := t.TempDir()
	real := filepath.Join(base, "real", "sub")
	if err := os.MkdirAll(real, 0o755); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(base, "link")
	if err := os.Symlink(real, link); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}
	// As written: <base>. As opened: <base>/real.
	_, _, err := ValidateRoot(link+string(filepath.Separator)+"..", ValidateOptions{Label: "workspace"})
	if fault.ReasonOf(err) != ReasonRootUnusable || !strings.Contains(fmt.Sprint(err), "symbolic link") {
		t.Fatalf("err = %v, want a %s refusal naming the symbolic link", err, ReasonRootUnusable)
	}
	// The same directory named directly is accepted.
	if _, _, err := ValidateRoot(filepath.Join(base, "real"), ValidateOptions{Label: "workspace"}); err != nil {
		t.Fatalf("the directory named directly was refused: %v", err)
	}
}

// On a case-insensitive volume a differently cased home directory is still the home directory.
func TestValidateRoot_ADifferentlyCasedHomeIsStillDegenerate(t *testing.T) {
	if windowsPaths {
		t.Skip("the Windows branch folds case by spelling")
	}
	base := t.TempDir()
	home := filepath.Join(base, "Home")
	if err := os.Mkdir(home, 0o755); err != nil {
		t.Fatal(err)
	}
	shouted := filepath.Join(base, "HOME")
	if _, err := os.Stat(shouted); err != nil {
		t.Skip("this volume is case-sensitive, so the spelling names a different (absent) directory")
	}
	_, _, err := ValidateRoot(shouted, ValidateOptions{Label: "workspace", Home: home})
	if fault.ReasonOf(err) != ReasonDegenerateRoot {
		t.Fatalf("err = %v, want %s for the home directory spelled %q", err, ReasonDegenerateRoot, shouted)
	}
}
