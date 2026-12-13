package run

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/Tim-Butterfield/aimesh/internal/audit"
	"github.com/Tim-Butterfield/aimesh/internal/fault"
	"github.com/Tim-Butterfield/aimesh/internal/review"
	"github.com/Tim-Butterfield/aimesh/internal/scope"
)

// protectedWorkspace returns a workspace directory inside a `.vscode` tree.
func protectedWorkspace(t *testing.T) string {
	t.Helper()
	base, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	ws := filepath.Join(base, ".vscode", "sub")
	if err := os.MkdirAll(ws, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(ws, "a.go"), []byte("package a\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	return ws
}

// TestDryRun_TheProtectedPathWaiverAppliesToTheDryRunToo checks that a dry run does not refuse a root
// the real run would accept: the dry-run admissibility check honours a waiver naming the root exactly
// as the run does, and the run records the waiver in force.
func TestDryRun_TheProtectedPathWaiverAppliesToTheDryRunToo(t *testing.T) {
	m, _ := countingPanel(t)
	ws := protectedWorkspace(t)
	base := Request{Workspace: ws, Mode: review.ModeReport, Surface: "cli", Profile: "panel", DryRun: true}

	// Without a waiver the root is refused.
	if _, err := m.RunContext(context.Background(), base); err == nil {
		t.Fatal("a protected root must still be refused without a waiver")
	}

	// A waiver for a sibling path does not admit it.
	sibling := base
	sibling.ProtectedWaivers = []string{filepath.Join(filepath.Dir(ws), "other")}
	if _, err := m.RunContext(context.Background(), sibling); err == nil {
		t.Fatal("a waiver for a sibling admitted the root")
	}

	// A waiver naming the root admits it, and the run records it.
	withWaiver := base
	withWaiver.ProtectedWaivers = []string{ws}
	var events []audit.EventLine
	withWaiver.OnEvent = func(e audit.EventLine) { events = append(events, e) }
	out, err := m.RunContext(context.Background(), withWaiver)
	if err != nil {
		t.Fatalf("the waiver must admit the root on a dry run too: %v", err)
	}
	if out.Shape == nil {
		t.Fatal("no shape — the dry run refused a root the run would have accepted")
	}
	if out.Status != "planned" {
		t.Errorf("status = %q, want planned", out.Status)
	}
	recorded := false
	for _, e := range events {
		if e.EventType != EventProtectedPathWaivers {
			continue
		}
		paths, _ := e.Data["paths"].([]string)
		recorded = slices.Contains(paths, ws)
	}
	if !recorded {
		t.Errorf("the run did not record the waiver in force (%s naming %s)", EventProtectedPathWaivers, ws)
	}
}

// TestRun_RefusesAnUnwaivableWaiver checks that the run itself refuses a waiver naming a secret, a
// `.git` component or the state directory, whatever surface sent it.
func TestRun_RefusesAnUnwaivableWaiver(t *testing.T) {
	m, _ := countingPanel(t)
	root := t.TempDir()
	for _, rel := range []string{".ssh", ".git/hooks/x", ".aimesh/config.yaml"} {
		_, err := m.RunContext(context.Background(), Request{
			Workspace: root, Mode: review.ModeReport, Surface: "cli", Profile: "panel", DryRun: true,
			ProtectedWaivers: []string{filepath.Join(root, filepath.FromSlash(rel))},
		})
		if fault.CodeOf(err) != fault.Usage || fault.ReasonOf(err) != string(scope.ReasonWaiverUnwaivable) {
			t.Errorf("waiver %q: err = %v (code %d, reason %q), want a usage fault with %s",
				rel, err, fault.CodeOf(err), fault.ReasonOf(err), scope.ReasonWaiverUnwaivable)
		}
	}
}

// TestDryRun_NoWaiverAdmitsASecretRoot checks that a `.ssh` root is refused with or without a waiver:
// a waiver naming it is refused, and one naming its parent does not lift the read denylist.
func TestDryRun_NoWaiverAdmitsASecretRoot(t *testing.T) {
	m, _ := countingPanel(t)
	parent := t.TempDir()
	ws := filepath.Join(parent, ".ssh")
	if err := os.MkdirAll(ws, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(ws, "config"), []byte("Host x\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	for _, waiver := range []string{ws, parent} {
		_, err := m.RunContext(context.Background(), Request{
			Workspace: ws, Mode: review.ModeReport, Surface: "cli", Profile: "panel",
			DryRun: true, ProtectedWaivers: []string{waiver},
		})
		if err == nil {
			t.Fatalf("waiver %q admitted a SECRET root", waiver)
		}
		if !strings.Contains(strings.ToLower(err.Error()), "ssh") {
			t.Errorf("the refusal does not name what it refused: %v", err)
		}
	}
}
