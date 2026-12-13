package workspace

import (
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

// TestWindows_FilesystemSafety exercises the Windows-specific reparse/junction and
// path-safety behavior. It compiles on every OS but runs only on Windows (skips
// elsewhere). From the repository root on a Windows machine:
//
//	go test ./internal/workspace -run Windows -v
//
// This is the ONLY way the Windows path is ever executed: `make windows-build`
// cross-compiles it but runs nothing, and the gate does not include either. So the
// Windows behavior is coded-for and unverified until someone runs the line above —
// which is why the root README states that as a limitation rather than implying
// Windows support is tested. Junction creation (`mklink /J`) does not require
// administrator rights; symlink creation may, so those sub-tests skip cleanly when
// not permitted.
func TestWindows_FilesystemSafety(t *testing.T) {
	if runtime.GOOS != "windows" {
		t.Skip("Windows-only: run `go test ./internal/workspace -run Windows -v` from the repository root on a Windows machine")
	}

	mklinkJunction := func(t *testing.T, link, target string) bool {
		t.Helper()
		if err := exec.Command("cmd", "/c", "mklink", "/J", link, target).Run(); err != nil {
			t.Logf("mklink /J unavailable: %v", err)
			return false
		}
		return true
	}

	t.Run("junction direct target refused", func(t *testing.T) {
		base := t.TempDir()
		real := filepath.Join(base, "real")
		writeFile(t, filepath.Join(real, "a.txt"), "x\n")
		junction := filepath.Join(base, "jx")
		if !mklinkJunction(t, junction, real) {
			t.Skip("could not create a junction")
		}
		if _, err := New(t.TempDir()).Copy(junction, true, "t"); err == nil {
			t.Error("Copy must refuse a junction/reparse-point target")
		}
	})

	t.Run("junction skipped during copy", func(t *testing.T) {
		base := t.TempDir()
		live := filepath.Join(base, "repo")
		writeFile(t, filepath.Join(live, "main.go"), "package main\n")
		outside := filepath.Join(base, "outside")
		writeFile(t, filepath.Join(outside, "secret.txt"), "SECRET\n")
		if !mklinkJunction(t, filepath.Join(live, "linkdir"), outside) {
			t.Skip("could not create a junction")
		}
		h, err := New(t.TempDir()).Copy(live, true, "t")
		if err != nil {
			t.Fatal(err)
		}
		if _, err := os.Stat(filepath.Join(h.Root, "linkdir")); !os.IsNotExist(err) {
			t.Error("a junction must not be copied into the isolated copy")
		}
	})

	t.Run("junction in a directory component read refused", func(t *testing.T) {
		base := t.TempDir()
		dir := filepath.Join(base, "run")
		writeFile(t, filepath.Join(dir, "keep.txt"), "x\n")
		outside := filepath.Join(base, "outside")
		writeFile(t, filepath.Join(outside, "a.patch"), "OUTSIDE\n")
		if !mklinkJunction(t, filepath.Join(dir, "patches"), outside) {
			t.Skip("could not create a junction")
		}
		if _, err := ReadUnder(dir, `patches\a.patch`, 0); ReasonOf(err) != ReasonReparse {
			t.Errorf("ReadUnder through a junction = %v, want %s", err, ReasonReparse)
		}
	})

	t.Run("hardlinked file withheld from copy", func(t *testing.T) {
		base := t.TempDir()
		live := filepath.Join(base, "repo")
		writeFile(t, filepath.Join(live, "main.go"), "package main\n")
		secret := filepath.Join(base, "secret.txt")
		writeFile(t, secret, "SECRET\n")
		if err := os.Link(secret, filepath.Join(live, "notes.txt")); err != nil {
			t.Skipf("hardlinks unsupported: %v", err)
		}
		ws := New(t.TempDir())
		h, err := ws.Copy(live, true, "t")
		if err != nil {
			t.Fatal(err)
		}
		defer ws.Cleanup(h)
		if _, err := os.Stat(filepath.Join(h.Root, "notes.txt")); !os.IsNotExist(err) {
			t.Error("a hardlinked file must not be copied into the isolated copy")
		}
		found := false
		for _, c := range h.Caveats {
			found = found || (c.Path == "notes.txt" && c.Reason == ReasonHardlink)
		}
		if !found {
			t.Errorf("caveats = %v, want a %s caveat for notes.txt", h.Caveats, ReasonHardlink)
		}
	})

	t.Run("commit through a junctioned live directory refused", func(t *testing.T) {
		base := t.TempDir()
		live := filepath.Join(base, "repo")
		writeFile(t, filepath.Join(live, "main.go"), "package main\n")
		outside := filepath.Join(base, "outside")
		if err := os.MkdirAll(outside, 0o755); err != nil {
			t.Fatal(err)
		}
		if !mklinkJunction(t, filepath.Join(live, "sub"), outside) {
			t.Skip("could not create a junction")
		}
		copyDir := t.TempDir()
		writeFile(t, filepath.Join(copyDir, "sub", "x.txt"), "PWNED\n")
		if _, err := New(t.TempDir()).Commit(&Handle{Root: copyDir, Live: live}); err == nil {
			t.Error("Commit through a junctioned live directory must be refused")
		}
		if _, err := os.Stat(filepath.Join(outside, "x.txt")); err == nil {
			t.Error("the commit wrote through the junction")
		}
	})

	t.Run("drive-letter and UNC edits refused", func(t *testing.T) {
		ws := New(t.TempDir())
		live := t.TempDir()
		writeFile(t, filepath.Join(live, "ok.txt"), "x\n")
		h, err := ws.Copy(live, false, "t")
		if err != nil {
			t.Fatal(err)
		}
		defer ws.Cleanup(h)
		for _, p := range []string{`C:..\escape.txt`, `\\server\share\x.txt`, `C:\abs.txt`} {
			err := ws.ApplyEdit(h, Edit{File: p, Replacement: "y"})
			if err == nil || !strings.Contains(err.Error(), "refusing excluded/escaping path") {
				t.Errorf("ApplyEdit(%q) = %v, want the excluded/escaping refusal", p, err)
			}
		}
		// Control: an ordinary relative edit is applied.
		if err := ws.ApplyEdit(h, Edit{File: "ok.txt", Replacement: "y"}); err != nil {
			t.Errorf("ApplyEdit(ok.txt) = %v, want it applied", err)
		}
	})

	t.Run("case-insensitive excluded matching", func(t *testing.T) {
		if !IsExcluded(`Pkg\NODE_MODULES\m.js`) || !IsExcluded(`.GIT\config`) {
			t.Error("excluded matching must be case-insensitive on Windows")
		}
	})
}
