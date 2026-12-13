package workspace

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

// m5After makes a read-only copy of a small tree, applies mutate to the copy, and returns what
// Discard reports.
func m5After(t *testing.T, mutate func(copyRoot string)) (string, *HaltClass) {
	t.Helper()
	live := t.TempDir()
	writeFile(t, filepath.Join(live, "a.txt"), "hello\n")
	writeFile(t, filepath.Join(live, "dir", "b.txt"), "b\n")
	if err := os.MkdirAll(filepath.Join(live, "empty"), 0o755); err != nil {
		t.Fatal(err)
	}
	ws := New(t.TempDir())
	h, err := ws.Copy(live, true, "m5")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ws.Cleanup(h) })
	mutate(h.Root)
	diff, m5, err := ws.Discard(h)
	if err != nil {
		t.Fatal(err)
	}
	return diff, m5
}

// Mutations that leave every file's bytes alone are still mutations of a read-only copy: a changed
// permission, and an added or removed directory.
func TestDiscard_MetadataAndDirectoryMutationsAreM5(t *testing.T) {
	cases := map[string]struct {
		mutate func(root string) error
		want   string
	}{
		"chmod file":         {func(r string) error { return os.Chmod(filepath.Join(r, "a.txt"), 0o755) }, "mode changed: a.txt"},
		"add empty dir":      {func(r string) error { return os.Mkdir(filepath.Join(r, "new"), 0o755) }, "added: new"},
		"remove empty dir":   {func(r string) error { return os.Remove(filepath.Join(r, "empty")) }, "removed: empty"},
		"chmod dir":          {func(r string) error { return os.Chmod(filepath.Join(r, "dir"), 0o700) }, "mode changed: dir"},
		"replace file bytes": {func(r string) error { return os.WriteFile(filepath.Join(r, "a.txt"), []byte("x"), 0o644) }, "modified: a.txt"},
	}
	for name, c := range cases {
		if runtime.GOOS == "windows" && strings.HasPrefix(name, "chmod") {
			continue // Windows keeps no POSIX permission bits to change
		}
		t.Run(name, func(t *testing.T) {
			diff, m5 := m5After(t, func(root string) {
				if err := c.mutate(root); err != nil {
					t.Fatal(err)
				}
			})
			if m5 == nil || string(*m5) != "M5" {
				t.Fatalf("mutation not reported as M5 (diff %q)", diff)
			}
			if !strings.Contains(diff, c.want) {
				t.Errorf("mutation diff = %q, want it to name %q", diff, c.want)
			}
		})
	}
}

// os.Root follows a symlink in an intermediate component when its target stays inside the root, so
// a read through "link/secret.txt" where link names an in-root directory must be refused rather
// than followed.
func TestReadUnder_RefusesAnIntermediateSymlink(t *testing.T) {
	root := t.TempDir()
	writeFixture(t, root, "private/secret.txt", "SECRET")
	if err := os.Symlink("private", filepath.Join(root, "link")); err != nil {
		t.Skipf("symlinks unsupported: %v", err)
	}
	b, err := ReadUnder(root, filepath.Join("link", "secret.txt"), 0)
	if err == nil {
		t.Fatalf("read through an intermediate symlink succeeded: %q", b)
	}
	if ReasonOf(err) != ReasonReparse {
		t.Errorf("reason = %q, want %q (err %v)", ReasonOf(err), ReasonReparse, err)
	}
	if _, err := StatUnder(root, filepath.Join("link", "secret.txt")); ReasonOf(err) != ReasonReparse {
		t.Errorf("StatUnder through an intermediate symlink: err %v, want %q", err, ReasonReparse)
	}
	// The same file through its real path is still readable.
	if b, err := ReadUnder(root, filepath.Join("private", "secret.txt"), 0); err != nil || string(b) != "SECRET" {
		t.Errorf("direct read = %q, %v", b, err)
	}
}

// A symlink in the workspace is withheld from the copy and from a collection, and both record it
// as a caveat so the omission is distinguishable from a missing file.
func TestCopyAndCollect_RecordWithheldSymlinks(t *testing.T) {
	live := t.TempDir()
	writeFile(t, filepath.Join(live, "main.go"), "package main\n")
	if err := os.Symlink("main.go", filepath.Join(live, "link.go")); err != nil {
		t.Skipf("symlinks unsupported: %v", err)
	}
	ws := New(t.TempDir())
	h, err := ws.Copy(live, true, "cav")
	if err != nil {
		t.Fatal(err)
	}
	defer ws.Cleanup(h)
	if !hasCaveat(h.Caveats, "link.go", ReasonReparse) {
		t.Errorf("copy caveats = %+v, want link.go / %s", h.Caveats, ReasonReparse)
	}
	p, err := PreviewPayloadWith(live, nil, Overrides{})
	if err != nil {
		t.Fatal(err)
	}
	if !hasCaveat(p.Withheld, "link.go", ReasonReparse) {
		t.Errorf("preview withheld = %+v, want link.go / %s", p.Withheld, ReasonReparse)
	}
}

func hasCaveat(cs []Caveat, path string, reason Reason) bool {
	for _, c := range cs {
		if c.Path == path && c.Reason == reason {
			return true
		}
	}
	return false
}
