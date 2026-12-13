package config

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// CreateFromPatch writes only the patch's values, and never replaces a file that exists, including
// one another writer created after the caller checked.
func TestCreateFromPatch_WritesOnlyThePatchAndNeverReplaces(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "sub", "config.yaml")
	patch := Patch{Ops: []SetOp{{Path: []string{"profiles", "p", "description"}, Value: "x"}}}
	if err := CreateFromPatch(path, patch, okValidator); err != nil {
		t.Fatalf("create: %v", err)
	}
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if got := string(b); !strings.Contains(got, "schemaVersion: 1") || !strings.Contains(got, "description: x") {
		t.Errorf("created file:\n%s", got)
	}
	noTempLeftover(t, filepath.Dir(path))

	err = CreateFromPatch(path, Patch{Ops: []SetOp{{Path: []string{"defaultProfile"}, Value: "other"}}}, okValidator)
	if !errors.Is(err, fs.ErrExist) {
		t.Fatalf("second create = %v, want an fs.ErrExist refusal", err)
	}
	if after, _ := os.ReadFile(path); string(after) != string(b) {
		t.Errorf("an existing file was replaced:\n%s", after)
	}
	noTempLeftover(t, filepath.Dir(path))
}
