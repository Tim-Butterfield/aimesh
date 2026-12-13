package workspace

import (
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
)

// patchCase is one live file content and the copy content a run left in its place. A nil old means
// the file is absent from the live tree.
type patchCase struct {
	name     string
	old, new *string
}

func ptr(s string) *string { return &s }

var patchCases = []patchCase{
	{"insert-between", ptr("a\nb\n"), ptr("a\nX\nb\n")},
	{"insert-first", ptr("a\nb\n"), ptr("X\na\nb\n")},
	{"append-last", ptr("a\nb\n"), ptr("a\nb\nc\n")},
	{"delete-middle", ptr("a\nb\nc\n"), ptr("a\nc\n")},
	{"delete-first", ptr("a\nb\nc\n"), ptr("b\nc\n")},
	{"replace-deep", ptr("1\n2\n3\n4\n5\n6\n7\n8\n9\n10\n"), ptr("1\n2\n3\n4\nFIVE\n6\n7\n8\n9\n10\n")},
	{"add-final-newline", ptr("a\nb"), ptr("a\nb\n")},
	{"remove-final-newline", ptr("a\nb\n"), ptr("a\nb")},
	{"edit-without-final-newline", ptr("a\nb"), ptr("a\nB")},
	{"empty-to-content", ptr(""), ptr("a\n")},
	{"content-to-empty", ptr("a\nb\n"), ptr("")},
	{"created", nil, ptr("new\nfile\n")},
	{"created-no-final-newline", nil, ptr("x")},
	{"created-empty", nil, ptr("")},
}

// diffFor makes a copy of a tree holding f.txt = old (or no f.txt), leaves new in the copy, and
// returns the copy's patch and change list.
func diffFor(t *testing.T, c patchCase) (string, []FileChange) {
	t.Helper()
	live := t.TempDir()
	writeFile(t, filepath.Join(live, "keep.txt"), "keep\n")
	if c.old != nil {
		writeFile(t, filepath.Join(live, "f.txt"), *c.old)
	}
	ws := New(t.TempDir())
	h, err := ws.Copy(live, false, "p")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ws.Cleanup(h) })
	if err := os.WriteFile(filepath.Join(h.Root, "f.txt"), []byte(*c.new), 0o644); err != nil {
		t.Fatal(err)
	}
	diff, changes, err := ws.Diff(h)
	if err != nil {
		t.Fatal(err)
	}
	return diff, changes
}

// applyIn writes a patch to a file outside dir and runs a patch tool on it inside dir.
func applyIn(t *testing.T, dir, patch string, tool ...string) {
	t.Helper()
	pf := filepath.Join(t.TempDir(), "p.patch")
	if err := os.WriteFile(pf, []byte(patch), 0o644); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(tool[0], append(tool[1:], pf)...)
	cmd.Dir = dir
	// Hermetic: no user or system git configuration takes part. The global config is an empty file,
	// not os.DevNull, which Git for Windows cannot open as NUL.
	empty := filepath.Join(t.TempDir(), "gitconfig")
	if err := os.WriteFile(empty, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	cmd.Env = append(os.Environ(), "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL="+empty, "HOME="+dir)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("%s failed: %v\n%s\npatch:\n%s", strings.Join(tool, " "), err, out, patch)
	}
}

// treeWith writes the case's live side into a fresh directory.
func treeWith(t *testing.T, content *string) string {
	t.Helper()
	dir := t.TempDir()
	writeFile(t, filepath.Join(dir, "keep.txt"), "keep\n")
	if content != nil {
		writeFile(t, filepath.Join(dir, "f.txt"), *content)
	}
	return dir
}

// expectTree checks f.txt holds want (nil: absent).
func expectTree(t *testing.T, dir string, want *string, how string) {
	t.Helper()
	got, err := os.ReadFile(filepath.Join(dir, "f.txt"))
	if want == nil {
		if !os.IsNotExist(err) {
			t.Errorf("%s: f.txt should be absent, got %q (err %v)", how, got, err)
		}
		return
	}
	if err != nil || string(got) != *want {
		t.Errorf("%s: f.txt = %q (err %v), want %q", how, got, err, *want)
	}
}

// The patch Diff emits is accepted by `git apply` and by `patch -p1`, forward and in reverse, and
// applying it forward reproduces exactly the bytes Commit writes. The undo story of a run without
// version control rests on reverse-applying it.
func TestDiff_PatchRoundTripsThroughGitApplyAndPatch(t *testing.T) {
	gitBin, gerr := exec.LookPath("git")
	patchBin, perr := exec.LookPath("patch")
	if gerr != nil && perr != nil {
		t.Skip("neither git nor patch is installed")
	}
	for _, c := range patchCases {
		t.Run(c.name, func(t *testing.T) {
			diff, changes := diffFor(t, c)
			if len(changes) != 1 || changes[0].File != "f.txt" {
				t.Fatalf("changes = %+v, want exactly f.txt", changes)
			}
			committed := commitFor(t, c)
			expectTree(t, committed, c.new, "Commit")
			if gerr == nil {
				fwd := treeWith(t, c.old)
				applyIn(t, fwd, diff, gitBin, "apply")
				expectTree(t, fwd, c.new, "git apply")
				expectSameFile(t, fwd, committed, "git apply")
				rev := treeWith(t, c.new)
				applyIn(t, rev, diff, gitBin, "apply", "-R")
				expectTree(t, rev, c.old, "git apply -R")
			}
			if perr == nil {
				// patch does not create an empty file from a header-only patch, so that case has
				// no forward leg.
				if !(c.old == nil && *c.new == "") {
					fwd := treeWith(t, c.old)
					applyIn(t, fwd, diff, patchBin, "-p1", "-s", "-i")
					expectTree(t, fwd, c.new, "patch -p1")
					expectSameFile(t, fwd, committed, "patch -p1")
				}
				// patch implementations differ on an empty file (BSD patch, the macOS default, refuses
				// to reverse a hunk onto one), so a case whose new side is empty has no reverse leg;
				// `git apply -R` covers it above.
				if *c.new == "" {
					return
				}
				// A created file reversed leaves an empty file or none, depending on the patch
				// implementation, so its reverse leg accepts either.
				rev := treeWith(t, c.new)
				applyIn(t, rev, diff, patchBin, "-p1", "-R", "-s", "-i")
				if c.old == nil {
					if got, err := os.ReadFile(filepath.Join(rev, "f.txt")); err == nil && len(got) != 0 {
						t.Errorf("patch -p1 -R: f.txt = %q, want it removed or empty", got)
					}
				} else {
					expectTree(t, rev, c.old, "patch -p1 -R")
				}
			}
		})
	}
}

// commitFor commits the case's copy content over its live side and returns the live tree.
func commitFor(t *testing.T, c patchCase) string {
	t.Helper()
	live := treeWith(t, c.old)
	ws := New(t.TempDir())
	h, err := ws.Copy(live, false, "p")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ws.Cleanup(h) })
	if err := os.WriteFile(filepath.Join(h.Root, "f.txt"), []byte(*c.new), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := ws.Commit(h); err != nil {
		t.Fatal(err)
	}
	return live
}

// expectSameFile checks f.txt holds the same bytes in both trees.
func expectSameFile(t *testing.T, dir, want, how string) {
	t.Helper()
	got, gerr := os.ReadFile(filepath.Join(dir, "f.txt"))
	exp, eerr := os.ReadFile(filepath.Join(want, "f.txt"))
	if gerr != nil || eerr != nil || string(got) != string(exp) {
		t.Errorf("%s: f.txt = %q (err %v), Commit wrote %q (err %v)", how, got, gerr, exp, eerr)
	}
}

// A zero-length side of a hunk names the line after which it applies, and a final line without a
// newline is marked rather than given one.
func TestDiff_HunkHeadersAndNoNewlineMarker(t *testing.T) {
	cases := map[string]struct {
		c    patchCase
		want []string
	}{
		"insert": {patchCase{old: ptr("a\nb\n"), new: ptr("a\nX\nb\n")},
			[]string{"@@ -1,2 +1,3 @@\n a\n+X\n b\n"}},
		"insert-into-empty": {patchCase{old: ptr(""), new: ptr("a\n")},
			[]string{"@@ -0,0 +1,1 @@\n+a\n"}},
		"delete-all": {patchCase{old: ptr("a\n"), new: ptr("")},
			[]string{"@@ -1,1 +0,0 @@\n-a\n"}},
		"no-final-newline": {patchCase{old: ptr("a\nb"), new: ptr("a\nb\n")},
			[]string{"-b\n\\ No newline at end of file\n+b\n"}},
		"created": {patchCase{new: ptr("x\n")},
			[]string{"new file mode 100644\n--- /dev/null\n+++ b/f.txt\n@@ -0,0 +1,1 @@\n+x\n"}},
	}
	for name, tc := range cases {
		diff, _ := diffFor(t, tc.c)
		for _, w := range tc.want {
			if !strings.Contains(diff, w) {
				t.Errorf("%s: patch lacks %q:\n%s", name, w, diff)
			}
		}
		if strings.Contains(diff, "--- a/f.txt") && tc.c.old == nil {
			t.Errorf("%s: a created file must be diffed against /dev/null:\n%s", name, diff)
		}
	}
}

// A trailing newline does not leave an empty element behind it, so a diff against an empty side
// carries no phantom line.
func TestSplitLines_NoElementAfterTheFinalNewline(t *testing.T) {
	cases := map[string][]string{
		"":         nil,
		"x\n":      {"x\n"},
		"x":        {"x"},
		"a\nb\n":   {"a\n", "b\n"},
		"a\r\nb":   {"a\n", "b"},
		"a\r\nb\r": {"a\n", "b"},
	}
	for in, want := range cases {
		if got := splitLines(in); !slices.Equal(got, want) {
			t.Errorf("splitLines(%q) = %q, want %q", in, got, want)
		}
	}
}

// Diff and Commit agree on the set of files: a created empty file is in both, and a pure LF/CRLF
// rewrite is in neither.
func TestDiff_ListsExactlyWhatCommitWrites(t *testing.T) {
	live := t.TempDir()
	writeFile(t, filepath.Join(live, "crlf.txt"), "a\r\nb\r\n")
	ws := New(t.TempDir())
	h, err := ws.Copy(live, false, "agree")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(h.Root, "crlf.txt"), []byte("a\nb\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(h.Root, "empty.txt"), nil, 0o644); err != nil {
		t.Fatal(err)
	}
	_, changes, err := ws.Diff(h)
	if err != nil {
		t.Fatal(err)
	}
	var listed []string
	for _, c := range changes {
		listed = append(listed, filepath.ToSlash(c.File))
	}
	committed, err := ws.Commit(h)
	if err != nil {
		t.Fatal(err)
	}
	for i := range committed {
		committed[i] = filepath.ToSlash(committed[i])
	}
	if !slices.Equal(listed, committed) || !slices.Equal(committed, []string{"empty.txt"}) {
		t.Errorf("Diff listed %v, Commit wrote %v; want both [empty.txt]", listed, committed)
	}
	if got, _ := os.ReadFile(filepath.Join(live, "crlf.txt")); string(got) != "a\r\nb\r\n" {
		t.Errorf("a pure line-ending rewrite was committed: %q", got)
	}
}

// A live file that changes after the copy is made, but that the run never touched, is neither
// diffed nor committed: the run's commit must not revert a save, or recreate a deletion, it never
// saw.
func TestCommit_LeavesLiveChangesToUntouchedFilesAlone(t *testing.T) {
	live := t.TempDir()
	writeFile(t, filepath.Join(live, "edited.txt"), "one\n")
	writeFile(t, filepath.Join(live, "saved.txt"), "before\n")
	writeFile(t, filepath.Join(live, "deleted.txt"), "doomed\n")
	ws := New(t.TempDir())
	h, err := ws.Copy(live, false, "drift")
	if err != nil {
		t.Fatal(err)
	}
	if err := ws.ApplyEdit(h, Edit{File: "edited.txt", Anchor: "one", Replacement: "ONE"}); err != nil {
		t.Fatal(err)
	}
	// The user keeps working while the run is in flight.
	writeFile(t, filepath.Join(live, "saved.txt"), "after\n")
	if err := os.Remove(filepath.Join(live, "deleted.txt")); err != nil {
		t.Fatal(err)
	}

	diff, changes, err := ws.Diff(h)
	if err != nil {
		t.Fatal(err)
	}
	if len(changes) != 1 || changes[0].File != "edited.txt" {
		t.Errorf("changes = %+v, want only edited.txt", changes)
	}
	if strings.Contains(diff, "saved.txt") || strings.Contains(diff, "deleted.txt") {
		t.Errorf("the patch reverts live changes the run never made:\n%s", diff)
	}
	committed, err := ws.Commit(h)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(committed, []string{"edited.txt"}) {
		t.Errorf("committed = %v, want [edited.txt]", committed)
	}
	if got, _ := os.ReadFile(filepath.Join(live, "saved.txt")); string(got) != "after\n" {
		t.Errorf("a save the run never saw was overwritten: %q", got)
	}
	if _, err := os.Stat(filepath.Join(live, "deleted.txt")); !os.IsNotExist(err) {
		t.Errorf("a deletion the run never saw was undone (err %v)", err)
	}
	if got, _ := os.ReadFile(filepath.Join(live, "edited.txt")); string(got) != "ONE\n" {
		t.Errorf("edited.txt = %q, want the run's edit", got)
	}
}

// A file deleted from the copy after an edit refuses both Diff and Commit with a named reason that
// names the file, and the live tree is left exactly as it was: neither the deletion nor the edit
// reaches it.
func TestCommit_FileMissingFromCopyRefuses(t *testing.T) {
	live := t.TempDir()
	writeFile(t, filepath.Join(live, "edited.txt"), "one\n")
	writeFile(t, filepath.Join(live, "gone.txt"), "keep\n")
	ws := New(t.TempDir())
	h, err := ws.Copy(live, false, "missing")
	if err != nil {
		t.Fatal(err)
	}
	defer ws.Cleanup(h)
	if err := ws.ApplyEdit(h, Edit{File: "edited.txt", Anchor: "one", Replacement: "ONE"}); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(filepath.Join(h.Root, "gone.txt")); err != nil {
		t.Fatal(err)
	}

	for name, call := range map[string]func() error{
		"diff":   func() error { _, _, err := ws.Diff(h); return err },
		"commit": func() error { _, err := ws.Commit(h); return err },
	} {
		err := call()
		ref, ok := AsRefusal(err)
		if !ok || ref.Reason != ReasonStagedFileMissing {
			t.Fatalf("%s: err = %v, want a %s refusal", name, err, ReasonStagedFileMissing)
		}
		if ref.Path != "gone.txt" || !strings.Contains(err.Error(), "gone.txt") {
			t.Errorf("%s: the refusal must name the missing file: %v", name, err)
		}
	}
	if got, _ := os.ReadFile(filepath.Join(live, "edited.txt")); string(got) != "one\n" {
		t.Errorf("edited.txt = %q, want the live content untouched", got)
	}
	if got, _ := os.ReadFile(filepath.Join(live, "gone.txt")); string(got) != "keep\n" {
		t.Errorf("gone.txt = %q, want the live file untouched", got)
	}
}

// A path that cannot be inspected for a reason other than its absence is an error, not "absent":
// recording it as absent would make the group's undo a removal that restores nothing.
func TestSnapshotFiles_AnUninspectablePathIsAnError(t *testing.T) {
	live := t.TempDir()
	writeFile(t, filepath.Join(live, "a.txt"), "x\n")
	ws := New(t.TempDir())
	h, err := ws.Copy(live, false, "snap")
	if err != nil {
		t.Fatal(err)
	}
	defer ws.Cleanup(h)
	// a.txt is a file, so a path beneath it fails with "not a directory", not "does not exist". Windows
	// reports that case as "path not found", which is an absence.
	if runtime.GOOS != "windows" {
		if _, err := ws.SnapshotFiles(h, []string{"a.txt/x"}); err == nil {
			t.Error("SnapshotFiles recorded an uninspectable path as absent")
		}
	}
	snap, err := ws.SnapshotFiles(h, []string{"missing.txt"})
	if err != nil || snap.Len() != 1 {
		t.Errorf("an absent path must still be recorded as absent: len %d, err %v", snap.Len(), err)
	}
}
