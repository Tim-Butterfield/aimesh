package rootfile

import (
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/Tim-Butterfield/aimesh/internal/workspace"
)

// mkRoot builds a root directory containing docs/design.md and returns (root, absPath).
func mkRoot(t *testing.T) (string, string) {
	t.Helper()
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, "docs"), 0o755); err != nil {
		t.Fatal(err)
	}
	abs := filepath.Join(root, "docs", "design.md")
	if err := os.WriteFile(abs, []byte("INTENT\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	return root, abs
}

// The ordinary path still works: a real file under a real root reads its own bytes.
func TestRead_ReadsThroughRoot(t *testing.T) {
	root, abs := mkRoot(t)
	b, err := Read([]string{root}, abs)
	if err != nil {
		t.Fatalf("Read: %v", err)
	}
	if string(b) != "INTENT\n" {
		t.Errorf("content = %q, want %q", b, "INTENT\n")
	}
}

// A path under none of the roots is refused rather than read through its parent directory.
func TestRead_RefusesAPathUnderNoRoot(t *testing.T) {
	root, _ := mkRoot(t)
	_, outside := mkRoot(t)
	_, err := Read([]string{root}, outside)
	var ref *workspace.Refusal
	if !errors.As(err, &ref) || ref.Reason != ReasonEscapesRoot {
		t.Fatalf("err = %v, want a %s refusal", err, ReasonEscapesRoot)
	}
}

// A root that is the file itself is read through its parent directory.
func TestRead_RootThatIsTheFile(t *testing.T) {
	_, abs := mkRoot(t)
	b, err := Read([]string{abs}, abs)
	if err != nil || string(b) != "INTENT\n" {
		t.Fatalf("Read = %q, %v", b, err)
	}
}

// ReadUnderLimit refuses a file past its limit and reads one within it.
func TestReadUnderLimit(t *testing.T) {
	root, _ := mkRoot(t)
	if _, err := ReadUnderLimit(root, "docs/design.md", 3); err != ErrTooLarge {
		t.Errorf("err = %v, want ErrTooLarge", err)
	}
	if b, err := ReadUnderLimit(root, "docs/design.md", 7); err != nil || string(b) != "INTENT\n" {
		t.Errorf("ReadUnderLimit = %q, %v", b, err)
	}
}

// A FIFO is refused before the open, which would block until a writer appeared.
func TestReadUnder_RefusesAFIFOWithoutBlocking(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("no FIFOs on Windows")
	}
	root := t.TempDir()
	if err := mkfifo(filepath.Join(root, "pipe")); err != nil {
		t.Skipf("mkfifo: %v", err)
	}
	_, err := ReadUnder(root, "pipe")
	var ref *workspace.Refusal
	if !errors.As(err, &ref) || ref.Reason != workspace.ReasonNotRegular {
		t.Fatalf("err = %v, want a %s refusal", err, workspace.ReasonNotRegular)
	}
}

// A FIFO swapped in after the Lstat does not block the open: it is refused on the opened descriptor.
func TestReadUnder_RefusesAFIFOSwappedInAfterTheCheck(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("no FIFOs on Windows")
	}
	root := t.TempDir()
	p := filepath.Join(root, "f.txt")
	if err := os.WriteFile(p, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	testHookBeforeFileOpen = func(string) {
		if err := os.Remove(p); err != nil {
			t.Error(err)
		}
		if err := mkfifo(p); err != nil {
			t.Errorf("mkfifo: %v", err)
		}
	}
	t.Cleanup(func() { testHookBeforeFileOpen = nil })
	done := make(chan error, 1)
	go func() { _, err := ReadUnder(root, "f.txt"); done <- err }()
	select {
	case err := <-done:
		if got := workspace.ReasonOf(err); got != workspace.ReasonNotRegular {
			t.Errorf("reason = %q, want %q (err: %v)", got, workspace.ReasonNotRegular, err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("the read blocked on a FIFO")
	}
}

// A path approved by confinement is replaced with a symlink to a file outside the root before it is
// read. A path-string read would follow it; reading through the root handle refuses it.
func TestRead_RefusesFinalComponentSwappedToSymlink(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("symlink creation needs developer mode/elevation on Windows")
	}
	root, abs := mkRoot(t)
	outside := filepath.Join(t.TempDir(), "secret.txt")
	if err := os.WriteFile(outside, []byte("SECRET"), 0o600); err != nil {
		t.Fatal(err)
	}
	// The swap: the approved path now names a symlink pointing outside the root.
	if err := os.Remove(abs); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, abs); err != nil {
		t.Fatal(err)
	}
	// Precondition: a path-string read returns the outside content.
	if b, err := os.ReadFile(abs); err != nil || string(b) != "SECRET" {
		t.Fatalf("precondition: a path-string read should yield the outside content, got %q / %v", b, err)
	}
	b, err := Read([]string{root}, abs)
	if err == nil {
		t.Fatalf("a swapped-in symlink must be refused, got content %q", b)
	}
	if got := workspace.ReasonOf(err); got != workspace.ReasonReparse {
		t.Errorf("reason = %q, want %q (err: %v)", got, workspace.ReasonReparse, err)
	}
	if strings.Contains(string(b), "SECRET") {
		t.Error("outside content must never be returned")
	}
}

// An intermediate component swapped for a symlink that leaves the root is refused: os.Root resolves
// every component against the open boundary.
func TestRead_RefusesIntermediateComponentEscape(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("symlink creation needs developer mode/elevation on Windows")
	}
	root, abs := mkRoot(t)
	outsideDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(outsideDir, "design.md"), []byte("SECRET"), 0o600); err != nil {
		t.Fatal(err)
	}
	// The swap: `docs` is now a symlink to a directory outside the root.
	if err := os.RemoveAll(filepath.Join(root, "docs")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outsideDir, filepath.Join(root, "docs")); err != nil {
		t.Fatal(err)
	}
	if b, err := os.ReadFile(abs); err != nil || string(b) != "SECRET" {
		t.Fatalf("precondition: a path-string read should yield the outside content, got %q / %v", b, err)
	}
	b, err := Read([]string{root}, abs)
	if err == nil {
		t.Fatalf("an intermediate symlink out of the root must be refused, got %q", b)
	}
	if got := workspace.ReasonOf(err); got != workspace.ReasonReparse {
		t.Errorf("reason = %q, want %q (err: %v)", got, workspace.ReasonReparse, err)
	}
}

// An intermediate component swapped for a symlink to another directory INSIDE the root is refused
// too: the denylist judged the original path, not the directory the symlink names.
func TestRead_RefusesIntermediateSymlinkInsideTheRoot(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("symlink creation needs developer mode/elevation on Windows")
	}
	root, abs := mkRoot(t)
	private := filepath.Join(root, "private")
	if err := os.MkdirAll(private, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(private, "design.md"), []byte("SECRET"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.RemoveAll(filepath.Join(root, "docs")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(private, filepath.Join(root, "docs")); err != nil {
		t.Fatal(err)
	}
	b, err := Read([]string{root}, abs)
	if err == nil {
		t.Fatalf("an intermediate symlink inside the root must be refused, got %q", b)
	}
	if got := workspace.ReasonOf(err); got != workspace.ReasonReparse {
		t.Errorf("reason = %q, want %q (err: %v)", got, workspace.ReasonReparse, err)
	}
}

// A directory swapped for another between its Lstat and its open is refused by identity.
func TestRead_RefusesIntermediateDirectorySwappedAfterCheck(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("symlink creation needs developer mode/elevation on Windows")
	}
	root, abs := mkRoot(t)
	other := filepath.Join(root, "other")
	if err := os.MkdirAll(other, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(other, "design.md"), []byte("SECRET"), 0o600); err != nil {
		t.Fatal(err)
	}
	testHookBeforeDirOpen = func(name string) {
		if name != "docs" {
			return
		}
		docs := filepath.Join(root, "docs")
		if err := os.RemoveAll(docs); err != nil {
			t.Error(err)
		}
		if err := os.Symlink("other", docs); err != nil { // relative, so it stays inside the root
			t.Error(err)
		}
	}
	t.Cleanup(func() { testHookBeforeDirOpen = nil })
	b, err := Read([]string{root}, abs)
	if err == nil {
		t.Fatalf("a directory swapped after its check must be refused, got %q", b)
	}
	if got := workspace.ReasonOf(err); got != workspace.ReasonRootChanged {
		t.Errorf("reason = %q, want %q (err: %v)", got, workspace.ReasonRootChanged, err)
	}
}

// The boundary itself is swapped between identity capture and open. The identity binding
// (os.SameFile on the opened handle) refuses it; the test hook enters that window deterministically.
func TestReadUnder_RefusesSwappedBoundary(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("symlink creation needs developer mode/elevation on Windows")
	}
	base := t.TempDir()
	real := filepath.Join(base, "real")
	evil := filepath.Join(base, "evil")
	for _, d := range []string{real, evil} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(real, "f.md"), []byte("INTENT"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(evil, "f.md"), []byte("SECRET"), 0o644); err != nil {
		t.Fatal(err)
	}
	boundary := filepath.Join(base, "root")
	if err := os.Symlink(real, boundary); err != nil {
		t.Fatal(err)
	}

	swapped := false
	testHookBeforeOpen = func(string) {
		if swapped {
			return
		}
		swapped = true
		if err := os.Remove(boundary); err != nil {
			t.Error(err)
			return
		}
		if err := os.Symlink(evil, boundary); err != nil {
			t.Error(err)
		}
	}
	t.Cleanup(func() { testHookBeforeOpen = nil })

	b, err := ReadUnder(boundary, "f.md")
	if err == nil {
		t.Fatalf("a boundary replaced between the check and the open must be refused, got %q", b)
	}
	if got := workspace.ReasonOf(err); got != workspace.ReasonRootChanged {
		t.Errorf("reason = %q, want %q (err: %v)", got, workspace.ReasonRootChanged, err)
	}
}

// A file replaced between its Lstat and its open is refused by identity. This is what refuses a final
// symlink swapped in where the open cannot (no O_NOFOLLOW on Windows); a regular-file swap stands in
// for it here so the test runs everywhere.
func TestRead_RefusesFileReplacedAfterTheCheck(t *testing.T) {
	root, abs := mkRoot(t)
	testHookBeforeFileOpen = func(string) {
		repl := abs + ".new"
		if err := os.WriteFile(repl, []byte("SECRET"), 0o600); err != nil {
			t.Error(err)
		}
		if err := os.Rename(repl, abs); err != nil {
			t.Error(err)
		}
	}
	t.Cleanup(func() { testHookBeforeFileOpen = nil })
	b, err := Read([]string{root}, abs)
	if err == nil {
		t.Fatalf("a file replaced after its check must be refused, got %q", b)
	}
	if got := workspace.ReasonOf(err); got != workspace.ReasonRootChanged {
		t.Errorf("reason = %q, want %q (err: %v)", got, workspace.ReasonRootChanged, err)
	}
}

// Read's roots are canonical, so a root that is a symlink was swapped in after it was resolved and
// is refused. ReadUnder takes a root as given and reads through what it names.
func TestRead_RefusesARootThatIsASymlink(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("symlink creation needs developer mode/elevation on Windows")
	}
	real, _ := mkRoot(t)
	link := filepath.Join(t.TempDir(), "root")
	if err := os.Symlink(real, link); err != nil {
		t.Fatal(err)
	}
	b, err := Read([]string{link}, filepath.Join(link, "docs", "design.md"))
	if err == nil {
		t.Fatalf("a symlinked root must be refused, got %q", b)
	}
	if got := workspace.ReasonOf(err); got != workspace.ReasonReparse {
		t.Errorf("reason = %q, want %q (err: %v)", got, workspace.ReasonReparse, err)
	}
	if b, err := ReadUnder(link, "docs/design.md"); err != nil || string(b) != "INTENT\n" {
		t.Errorf("ReadUnder through a symlinked root = %q, %v", b, err)
	}
}

// A hardlinked file may be a second name for a protected file the denylist cannot see, so it is
// refused with the link count.
func TestRead_RefusesHardlinkedFile(t *testing.T) {
	probe, err := os.Open(mkFile(t))
	if err != nil {
		t.Fatal(err)
	}
	_, ok := linkCount(probe, mustStat(t, probe.Name()))
	probe.Close()
	if !ok {
		t.Skip("link count is not knowable on this platform")
	}
	root, abs := mkRoot(t)
	if err := os.Link(abs, filepath.Join(root, "docs", "other-name.md")); err != nil {
		t.Skipf("hardlinks unsupported here: %v", err)
	}
	if _, err := Read([]string{root}, abs); err == nil {
		t.Fatal("a hardlinked file must not be read into a prompt")
	} else if got := workspace.ReasonOf(err); got != workspace.ReasonHardlink {
		t.Errorf("reason = %q, want %q (err: %v)", got, workspace.ReasonHardlink, err)
	}
}

// A directory (or any non-regular entry) where a document was expected is refused rather than
// producing a confusing platform error.
func TestRead_RefusesNonRegular(t *testing.T) {
	root := t.TempDir()
	dir := filepath.Join(root, "notafile")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	_, err := Read([]string{root}, dir)
	if err == nil {
		t.Fatal("a directory must not be read as a document")
	}
	if got := workspace.ReasonOf(err); got != workspace.ReasonNotRegular {
		t.Errorf("reason = %q, want %q (err: %v)", got, workspace.ReasonNotRegular, err)
	}
}

// The longest containing root wins: given a tree and a subtree inside it, the read is confined to
// the subtree.
func TestBoundary_PrefersLongestContainingRoot(t *testing.T) {
	root, abs := mkRoot(t)
	narrow := filepath.Join(root, "docs")
	dir, rel, err := boundary([]string{root, narrow}, abs)
	if err != nil {
		t.Fatal(err)
	}
	if dir != narrow || rel != "design.md" {
		t.Errorf("boundary = (%q, %q), want (%q, %q)", dir, rel, narrow, "design.md")
	}
}

// When the only root is the file itself, the boundary is the file's parent directory, so the read is
// still handle-based.
func TestBoundary_FallsBackToParentForSingleFileConsent(t *testing.T) {
	_, abs := mkRoot(t)
	dir, rel, err := boundary([]string{abs}, abs)
	if err != nil {
		t.Fatal(err)
	}
	if dir != filepath.Dir(abs) || rel != "design.md" {
		t.Errorf("boundary = (%q, %q), want (%q, %q)", dir, rel, filepath.Dir(abs), "design.md")
	}
	b, err := Read([]string{abs}, abs)
	if err != nil || string(b) != "INTENT\n" {
		t.Errorf("single-file consent must still read: %q / %v", b, err)
	}
}

// A relative path that climbs out of its root is refused before any open — the fail-closed
// answer, never a fallback to reading it by string.
func TestReadUnder_RefusesEscapingRelativePath(t *testing.T) {
	root, _ := mkRoot(t)
	for _, rel := range []string{"../outside.md", "/etc/passwd", ""} {
		_, err := ReadUnder(root, rel)
		if err == nil {
			t.Errorf("rel %q must be refused", rel)
		} else if got := workspace.ReasonOf(err); got != ReasonEscapesRoot {
			t.Errorf("rel %q: reason = %q, want %q (err: %v)", rel, got, ReasonEscapesRoot, err)
		}
	}
}

func mkFile(t *testing.T) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "probe")
	if err := os.WriteFile(p, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	return p
}

func mustStat(t *testing.T, p string) os.FileInfo {
	t.Helper()
	fi, err := os.Stat(p)
	if err != nil {
		t.Fatal(err)
	}
	return fi
}
