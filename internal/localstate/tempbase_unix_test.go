//go:build unix

package localstate

import (
	"os"
	"path/filepath"
	"strconv"
	"testing"
)

// withTempDir points os.TempDir at a fresh directory for one test.
func withTempDir(t *testing.T) string {
	t.Helper()
	tmp := t.TempDir()
	t.Setenv("TMPDIR", tmp)
	return tmp
}

// The temp run directory sits under a base named for the user, created private to its owner, so on a
// shared temp directory another user can neither read run artifacts nor plant the tree first.
func TestSecureTempBase_CreatesAPerUserOwnerOnlyBase(t *testing.T) {
	tmp := withTempDir(t)
	if want := filepath.Join(tmp, "aimesh-"+strconv.Itoa(os.Getuid())); TempBase() != want {
		t.Fatalf("TempBase = %q, want %q", TempBase(), want)
	}
	if err := SecureTempBase(TempRunDir("review")); err != nil {
		t.Fatal(err)
	}
	fi, err := os.Lstat(TempBase())
	if err != nil {
		t.Fatal(err)
	}
	if !fi.IsDir() || fi.Mode().Perm() != 0o700 {
		t.Errorf("base mode = %v, want a 0700 directory", fi.Mode())
	}
}

// An existing base the user owns but left open to others is tightened before it is used.
func TestSecureTempBase_TightensALooseBase(t *testing.T) {
	withTempDir(t)
	if err := os.Mkdir(TempBase(), 0o777); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(TempBase(), 0o777); err != nil {
		t.Fatal(err)
	}
	if err := SecureTempBase(TempRunDir("explore")); err != nil {
		t.Fatal(err)
	}
	if fi, _ := os.Lstat(TempBase()); fi.Mode().Perm() != 0o700 {
		t.Errorf("base mode = %v, want 0700", fi.Mode().Perm())
	}
}

// A base that is a symlink (planted, or pointing anywhere) is refused rather than written through.
func TestSecureTempBase_RefusesASymlinkedBase(t *testing.T) {
	withTempDir(t)
	elsewhere := t.TempDir()
	if err := os.Symlink(elsewhere, TempBase()); err != nil {
		t.Skipf("symlinks unsupported: %v", err)
	}
	if err := SecureTempBase(TempRunDir("review")); err == nil {
		t.Error("a symlinked temp base was accepted")
	}
}

// A directory outside the temp base (a project run directory or an explicit override) is not touched.
func TestSecureTempBase_LeavesOtherDirectoriesAlone(t *testing.T) {
	withTempDir(t)
	if err := SecureTempBase(filepath.Join(t.TempDir(), "runs")); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Lstat(TempBase()); !os.IsNotExist(err) {
		t.Errorf("the temp base was created for a directory outside it (err %v)", err)
	}
}
