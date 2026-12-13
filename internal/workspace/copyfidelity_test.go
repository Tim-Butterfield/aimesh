package workspace

import (
	"os"
	"path/filepath"
	"runtime"
	"testing"
)

// The isolated copy keeps a script's executable bit.
func TestCopy_KeepsTheExecutableBit(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX permission bits")
	}
	live := t.TempDir()
	script := filepath.Join(live, "run.sh")
	writeFile(t, script, "#!/bin/sh\n")
	if err := os.Chmod(script, 0o755); err != nil {
		t.Fatal(err)
	}
	writeFile(t, filepath.Join(live, "a.go"), "package a\n")
	ws := New(t.TempDir())
	h, err := ws.Copy(live, false, "t")
	if err != nil {
		t.Fatalf("copy: %v", err)
	}
	defer ws.Cleanup(h)
	fi, err := os.Stat(filepath.Join(h.Root, "run.sh"))
	if err != nil {
		t.Fatal(err)
	}
	if fi.Mode().Perm()&0o100 == 0 {
		t.Errorf("copied script mode = %v, want the owner executable bit kept", fi.Mode().Perm())
	}
	fi, err = os.Stat(filepath.Join(h.Root, "a.go"))
	if err != nil {
		t.Fatal(err)
	}
	if fi.Mode().Perm()&0o111 != 0 {
		t.Errorf("copied source mode = %v, want no executable bit", fi.Mode().Perm())
	}
}

// A subdirectory that cannot be listed fails the preview, as it fails the copy, rather than
// vanishing from the described payload.
func TestPreview_UnlistableDirectoryIsAnError(t *testing.T) {
	if runtime.GOOS == "windows" || os.Geteuid() == 0 {
		t.Skip("needs POSIX permissions enforced for the current user")
	}
	live := t.TempDir()
	writeFile(t, filepath.Join(live, "a.go"), "package a\n")
	locked := filepath.Join(live, "locked")
	writeFile(t, filepath.Join(locked, "b.go"), "package b\n")
	if err := os.Chmod(locked, 0o000); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(locked, 0o755) })
	if _, err := PreviewPayloadWith(live, nil, Overrides{}); err == nil {
		t.Error("preview silently dropped an unlistable directory")
	}
}
