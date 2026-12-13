package workspace

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Tim-Butterfield/aimesh/internal/scope"
)

// TestApplyEdit_GuardRefusesProtectedPath pins that the write guard is consulted on the
// LIVE destination (not the temp copy) and refuses a protected path even though the path
// is perfectly writable inside the copy.
func TestApplyEdit_GuardRefusesProtectedPath(t *testing.T) {
	live := t.TempDir()
	writeFile(t, filepath.Join(live, ".env"), "SECRET=1\n")
	writeFile(t, filepath.Join(live, "ok.txt"), "hello\n")

	res, err := scope.New(live)
	if err != nil {
		t.Fatal(err)
	}
	ws := New(t.TempDir())
	ws.Guard = res

	h, err := ws.Copy(live, false, "t")
	if err != nil {
		t.Fatal(err)
	}
	// `.env` was never copied (read-denied), so materialize it in the copy to prove the
	// guard — not the missing file — is what refuses.
	writeFile(t, h.Abs(".env"), "SECRET=1\n")

	err = ws.ApplyEdit(h, Edit{File: ".env", Replacement: "X\n"})
	if err == nil {
		t.Fatal("ApplyEdit to .env must be refused")
	}
	if got := scope.ReasonOf(err); got != scope.ReasonWriteDenied {
		t.Errorf("reason = %q, want %q (err: %v)", got, scope.ReasonWriteDenied, err)
	}
	// A normal path is unaffected.
	if err := ws.ApplyEdit(h, Edit{File: "ok.txt", Replacement: "X\n"}); err != nil {
		t.Errorf("ApplyEdit to an ordinary path = %v, want allowed", err)
	}
}

// refusingGuard is a write guard that refuses one workspace-relative destination.
type refusingGuard struct{ live, refused string }

func (g refusingGuard) ResolveWrite(path string) (string, error) {
	if filepath.Clean(path) == filepath.Join(g.live, g.refused) {
		return "", &scope.Denial{Op: scope.OpWrite, Path: path, Reason: scope.ReasonWriteDenied, Rule: "test"}
	}
	return "", nil
}

// TestCommit_GuardRefusesWholeCommit pins the all-or-nothing rule: when any changed path is
// refused by the write guard, NOTHING is written — a partially-applied remediation is worse than
// none. The workspace layer's own rules refuse every protected or secret path before the guard (see
// TestCommit_ReadDeniedPathRefusedWithoutAGuard), so a test guard refuses an ordinary path here.
func TestCommit_GuardRefusesWholeCommit(t *testing.T) {
	live := t.TempDir()
	writeFile(t, filepath.Join(live, "a.txt"), "a\n")
	writeFile(t, filepath.Join(live, "b.txt"), "b\n")

	ws := New(t.TempDir())
	ws.Guard = refusingGuard{live: live, refused: "b.txt"}

	h, err := ws.Copy(live, false, "t")
	if err != nil {
		t.Fatal(err)
	}
	writeFile(t, h.Abs("a.txt"), "changed\n")
	writeFile(t, h.Abs("b.txt"), "changed\n")

	committed, err := ws.Commit(h)
	if err == nil {
		t.Fatal("Commit touching .env must be refused")
	}
	if len(committed) != 0 {
		t.Errorf("committed = %v, want nothing written", committed)
	}
	if got, _ := os.ReadFile(filepath.Join(live, "a.txt")); string(got) != "a\n" {
		t.Errorf("the allowed file was written despite the refusal: %q", got)
	}
	if got, _ := os.ReadFile(filepath.Join(live, "b.txt")); string(got) != "b\n" {
		t.Errorf("the refused file was written: %q", got)
	}
	if got := scope.ReasonOf(err); got != scope.ReasonWriteDenied {
		t.Errorf("reason = %q, want %q", got, scope.ReasonWriteDenied)
	}
	// Diff refuses what Commit refuses, so a patch never names a destination the guard denies.
	if _, _, derr := ws.Diff(h); scope.ReasonOf(derr) != scope.ReasonWriteDenied {
		t.Errorf("Diff = %v, want the guard's refusal", derr)
	}
}

// TestCommit_ReadDeniedPathRefusedWithoutAGuard pins that a secret path a model creates in its copy
// is neither diffed nor committed, with or without a guard: Diff must not read the live secret into
// a patch, and Commit must not replace it.
func TestCommit_ReadDeniedPathRefusedWithoutAGuard(t *testing.T) {
	live := t.TempDir()
	writeFile(t, filepath.Join(live, "a.txt"), "a\n")
	writeFile(t, filepath.Join(live, ".env"), "SECRET=live\n")
	ws := New(t.TempDir())
	h, err := ws.Copy(live, false, "t")
	if err != nil {
		t.Fatal(err)
	}
	defer ws.Cleanup(h)
	writeFile(t, h.Abs("a.txt"), "changed\n")
	writeFile(t, h.Abs(".env"), "SECRET=model\n")

	diff, _, derr := ws.Diff(h)
	if ReasonOf(derr) != ReasonStagedWithheld {
		t.Fatalf("Diff = %v, want %s", derr, ReasonStagedWithheld)
	}
	if strings.Contains(diff, "SECRET") {
		t.Fatalf("the patch carries secret content: %q", diff)
	}
	if _, cerr := ws.Commit(h); ReasonOf(cerr) != ReasonStagedWithheld {
		t.Fatalf("Commit = %v, want %s", cerr, ReasonStagedWithheld)
	}
	if got, _ := os.ReadFile(filepath.Join(live, ".env")); string(got) != "SECRET=live\n" {
		t.Errorf("the live secret was replaced: %q", got)
	}
	if got, _ := os.ReadFile(filepath.Join(live, "a.txt")); string(got) != "a\n" {
		t.Errorf("a.txt was written despite the refusal: %q", got)
	}
}

// TestCommit_FileOutsideTheCopyIsNotWrittenOverALiveFile pins that a file absent from the copy when
// it was made is never diffed or committed over an existing live file: a sibling of a single-file
// target was never reviewed.
func TestCommit_FileOutsideTheCopyIsNotWrittenOverALiveFile(t *testing.T) {
	live := t.TempDir()
	writeFile(t, filepath.Join(live, "target.txt"), "t\n")
	writeFile(t, filepath.Join(live, "sibling.txt"), "unreviewed\n")
	ws := New(t.TempDir())
	h, err := ws.Copy(filepath.Join(live, "target.txt"), false, "t")
	if err != nil {
		t.Fatal(err)
	}
	defer ws.Cleanup(h)
	writeFile(t, h.Abs("sibling.txt"), "overwritten\n")

	if _, _, derr := ws.Diff(h); ReasonOf(derr) != ReasonStagedWithheld {
		t.Fatalf("Diff = %v, want %s", derr, ReasonStagedWithheld)
	}
	if _, cerr := ws.Commit(h); ReasonOf(cerr) != ReasonStagedWithheld {
		t.Fatalf("Commit = %v, want %s", cerr, ReasonStagedWithheld)
	}
	if got, _ := os.ReadFile(filepath.Join(live, "sibling.txt")); string(got) != "unreviewed\n" {
		t.Errorf("the sibling was overwritten: %q", got)
	}
	// A new file with no live counterpart is still created.
	if err := os.Remove(h.Abs("sibling.txt")); err != nil {
		t.Fatal(err)
	}
	writeFile(t, h.Abs("new.txt"), "new\n")
	if committed, cerr := ws.Commit(h); cerr != nil || len(committed) != 1 {
		t.Fatalf("Commit of a new file = %v, %v; want it created", committed, cerr)
	}
}

// TestCommit_NoGuard_Unchanged pins that an Access without a guard behaves exactly as
// before (the guard is opt-in; existing callers are untouched).
func TestCommit_NoGuard_Unchanged(t *testing.T) {
	live := t.TempDir()
	writeFile(t, filepath.Join(live, "a.txt"), "a\n")
	ws := New(t.TempDir())
	h, err := ws.Copy(live, false, "t")
	if err != nil {
		t.Fatal(err)
	}
	writeFile(t, h.Abs("a.txt"), "changed\n")
	committed, err := ws.Commit(h)
	if err != nil || len(committed) != 1 {
		t.Fatalf("Commit = %v, %v; want one committed file", committed, err)
	}
}

// TestCopy_SkipsReadDeniedSecrets pins that secrets never enter the isolated copy — the
// copy is what a model is pointed at, so exclusion by construction beats prompt filtering.
func TestCopy_SkipsReadDeniedSecrets(t *testing.T) {
	live := t.TempDir()
	writeFile(t, filepath.Join(live, "main.go"), "package main\n")
	writeFile(t, filepath.Join(live, ".env"), "SECRET=1\n")
	writeFile(t, filepath.Join(live, ".env.production"), "SECRET=2\n")
	writeFile(t, filepath.Join(live, "keys", "id_rsa"), "PRIVATE\n")
	writeFile(t, filepath.Join(live, "certs", "tls.pem"), "PEM\n")
	writeFile(t, filepath.Join(live, "environment.go"), "package main\n") // near-miss: kept

	ws := New(t.TempDir())
	h, err := ws.Copy(live, true, "t")
	if err != nil {
		t.Fatal(err)
	}
	defer ws.Cleanup(h)

	for _, rel := range []string{".env", ".env.production", "keys/id_rsa", "certs/tls.pem"} {
		if _, err := os.Stat(h.Abs(filepath.FromSlash(rel))); err == nil {
			t.Errorf("%s was copied into the isolated copy; it must never be", rel)
		}
	}
	for _, rel := range []string{"main.go", "environment.go"} {
		if _, err := os.Stat(h.Abs(rel)); err != nil {
			t.Errorf("%s must still be copied: %v", rel, err)
		}
	}
}

// TestCollectSnippets_SkipsReadDeniedSecrets pins the same rule at the prompt-assembly
// layer, for a caller that collects from a directory it assembled itself.
func TestCollectSnippets_SkipsReadDeniedSecrets(t *testing.T) {
	root := t.TempDir()
	writeFile(t, filepath.Join(root, "main.go"), "package main\n")
	writeFile(t, filepath.Join(root, ".env"), "SECRET=abc123\n")
	writeFile(t, filepath.Join(root, "deploy", ".env.staging"), "SECRET=def\n")
	writeFile(t, filepath.Join(root, "id_ed25519"), "PRIVATE\n")

	snips, _, err := CollectSnippetsWithCaveats(root, Overrides{})
	if err != nil {
		t.Fatalf("collect: %v", err)
	}
	for _, s := range snips {
		if strings.Contains(s.Content, "SECRET=") || strings.Contains(s.Content, "PRIVATE") {
			t.Errorf("secret content reached a snippet via %q", s.Path)
		}
		if scope.DeniedRead(s.Path) != "" {
			t.Errorf("read-denied path %q was collected", s.Path)
		}
	}
}
