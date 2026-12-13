package localstate

import (
	"os"
	"path/filepath"
	"testing"
)

func TestRunDirFor_UsesAnExistingProjectStateDirectory(t *testing.T) {
	ws := t.TempDir()
	if err := os.Mkdir(filepath.Join(ws, HomeDirName), 0o755); err != nil {
		t.Fatal(err)
	}
	got := RunDirFor(ws, "review", "")
	home, ok := ProjectHomeFor(ws)
	if !ok {
		t.Fatalf("ProjectHomeFor(%q) found no state directory", ws)
	}
	if want := filepath.Join(home, "review", RunsSubdir); got != want {
		t.Fatalf("RunDirFor = %q, want %q", got, want)
	}
}

func TestRunDirFor_FallsBackToTempAndCreatesNothing(t *testing.T) {
	ws := t.TempDir()
	got := RunDirFor(ws, "review", "")
	if got != TempRunDir("review") {
		t.Fatalf("RunDirFor without a state directory = %q, want the temp run dir %q", got, TempRunDir("review"))
	}
	if _, err := os.Stat(filepath.Join(ws, HomeDirName)); !os.IsNotExist(err) {
		t.Fatalf("RunDirFor must never create %s in the workspace (stat err %v)", HomeDirName, err)
	}
}

// A linked state directory, or a linked component or runs directory under it, would redirect run
// artifacts wherever the link points, so the temp run directory is used instead.
func TestRunDir_ALinkedStateDirectoryIsNotUsed(t *testing.T) {
	elsewhere := t.TempDir()
	if err := os.MkdirAll(filepath.Join(elsewhere, "review", RunsSubdir), 0o755); err != nil {
		t.Fatal(err)
	}
	cases := map[string]func(ws string) error{
		".aimesh": func(ws string) error { return os.Symlink(elsewhere, filepath.Join(ws, HomeDirName)) },
		"component": func(ws string) error {
			if err := os.Mkdir(filepath.Join(ws, HomeDirName), 0o755); err != nil {
				return err
			}
			return os.Symlink(filepath.Join(elsewhere, "review"), filepath.Join(ws, HomeDirName, "review"))
		},
		"runs": func(ws string) error {
			if err := os.MkdirAll(filepath.Join(ws, HomeDirName, "review"), 0o755); err != nil {
				return err
			}
			return os.Symlink(filepath.Join(elsewhere, "review", RunsSubdir), filepath.Join(ws, HomeDirName, "review", RunsSubdir))
		},
	}
	for name, plant := range cases {
		t.Run(name, func(t *testing.T) {
			ws := t.TempDir()
			if err := plant(ws); err != nil {
				t.Skipf("symlinks unsupported: %v", err)
			}
			if got := RunDirIn(ws, "review", ""); got != TempRunDir("review") {
				t.Errorf("RunDirIn = %q, want the temp run dir", got)
			}
			if got := RunDirFor(ws, "review", ""); got != TempRunDir("review") {
				t.Errorf("RunDirFor = %q, want the temp run dir", got)
			}
		})
	}
}

func TestRunDirFor_OverrideWins(t *testing.T) {
	if got := RunDirFor(t.TempDir(), "review", "/explicit/runs"); got != "/explicit/runs" {
		t.Fatalf("RunDirFor with override = %q", got)
	}
}

// RunDirIn never reaches a parent directory's state directory: a workspace below a repository root that
// holds `.aimesh` resolves to the temp run dir unless the workspace itself holds one.
func TestRunDirIn_DoesNotWalkToAParentStateDirectory(t *testing.T) {
	root := t.TempDir()
	for _, d := range []string{".git", HomeDirName, "sub"} {
		if err := os.Mkdir(filepath.Join(root, d), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	sub := filepath.Join(root, "sub")
	if got := RunDirIn(sub, "review", ""); got != TempRunDir("review") {
		t.Fatalf("RunDirIn(sub) = %q, want the temp run dir — the parent's .aimesh is outside the declared directory", got)
	}
	if err := os.Mkdir(filepath.Join(sub, HomeDirName), 0o755); err != nil {
		t.Fatal(err)
	}
	if want := filepath.Join(sub, HomeDirName, "review", RunsSubdir); RunDirIn(sub, "review", "") != want {
		t.Fatalf("RunDirIn(sub) = %q, want %q", RunDirIn(sub, "review", ""), want)
	}
	if got := RunDirIn(sub, "review", "/explicit"); got != "/explicit" {
		t.Fatalf("override must win, got %q", got)
	}
}

func TestRunDirFor_WorkspacesResolveIndependently(t *testing.T) {
	withState := t.TempDir()
	if err := os.Mkdir(filepath.Join(withState, HomeDirName), 0o755); err != nil {
		t.Fatal(err)
	}
	without := t.TempDir()
	a, b := RunDirFor(withState, "review", ""), RunDirFor(without, "review", "")
	if a == b {
		t.Fatalf("two workspaces with different state resolved to the same run dir %q", a)
	}
}
