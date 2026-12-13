package localstate

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

// runsFixture builds a runs root holding named directories with given ages, plus one stray file.
func runsFixture(t *testing.T, ages map[string]time.Duration, now time.Time) string {
	t.Helper()
	root := filepath.Join(t.TempDir(), "runs")
	if err := os.MkdirAll(root, 0o755); err != nil {
		t.Fatal(err)
	}
	for name, age := range ages {
		dir := filepath.Join(root, name)
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		state := filepath.Join(dir, "run-state.json")
		if err := os.WriteFile(state, []byte(`{"x":1}`), 0o644); err != nil {
			t.Fatal(err)
		}
		when := now.Add(-age)
		for _, p := range []string{state, dir} {
			if err := os.Chtimes(p, when, when); err != nil {
				t.Fatal(err)
			}
		}
	}
	return root
}

// TestClean_NoSelectorRemovesNothing. Retention is a judgement about someone else's data: the run
// directory holds that run's findings, decisions, patch and — after an apply — its undo. A default
// policy would delete on a rule the user never stated.
func TestClean_NoSelectorRemovesNothing(t *testing.T) {
	now := time.Now()
	root := runsFixture(t, map[string]time.Duration{"a": 100 * time.Hour, "b": 200 * time.Hour}, now)
	loc, err := CleanRuns(root, "review", CleanSelector{}, false, now)
	if err != nil {
		t.Fatalf("CleanRuns: %v", err)
	}
	if n, _ := loc.Removed(); n != 0 {
		t.Errorf("removed %d run(s) with no selector — it must remove nothing", n)
	}
	for _, name := range []string{"a", "b"} {
		if _, err := os.Stat(filepath.Join(root, name)); err != nil {
			t.Errorf("run %q was deleted: %v", name, err)
		}
	}
}

// TestClean_SparesARunInProgress is the one that protects a concurrent review: a directory being
// written right now is indistinguishable from one that finished a second ago, so both are spared.
func TestClean_SparesARunInProgress(t *testing.T) {
	now := time.Now()
	root := runsFixture(t, map[string]time.Duration{
		"live": 5 * time.Second, // inside the grace period
		"old":  100 * time.Hour, // outside it
	}, now)
	loc, err := CleanRuns(root, "review", CleanSelector{All: true}, false, now)
	if err != nil {
		t.Fatalf("CleanRuns: %v", err)
	}
	if _, err := os.Stat(filepath.Join(root, "live")); err != nil {
		t.Error("a run modified seconds ago was deleted — it may have been mid-write")
	}
	if _, err := os.Stat(filepath.Join(root, "old")); !os.IsNotExist(err) {
		t.Error("--all did not remove a run well outside the grace period")
	}
	var sawSkip bool
	for _, r := range loc.Runs {
		if r.Name == "live" && r.Skipped == SkipInProgress {
			sawSkip = true
		}
	}
	if !sawSkip {
		t.Error("the spared run is not reported as possibly in progress — a silent skip is not a report")
	}
}

// TestClean_ActiveMarkerSparesARunWaitingOnACall: a run blocked in one model call writes nothing for
// up to calltimeout.Max, so a marked run is spared for that long after its newest write. Past it, the
// marker is a crashed run's and protects nothing; an unmarked run keeps the short grace.
func TestClean_ActiveMarkerSparesARunWaitingOnACall(t *testing.T) {
	now := time.Now()
	ages := map[string]time.Duration{
		"active":   time.Hour,                       // marked, mid-call
		"crashed":  ActiveRunGrace + 10*time.Minute, // marked, silent past the longest call
		"finished": time.Hour,                       // unmarked, as old as "active"
	}
	root := runsFixture(t, ages, now)
	for _, name := range []string{"active", "crashed"} {
		marker := filepath.Join(root, name, ActiveRunMarker)
		if err := os.WriteFile(marker, nil, 0o644); err != nil {
			t.Fatal(err)
		}
		when := now.Add(-ages[name])
		for _, p := range []string{marker, filepath.Join(root, name)} {
			if err := os.Chtimes(p, when, when); err != nil {
				t.Fatal(err)
			}
		}
	}
	loc, err := CleanRuns(root, "review", CleanSelector{All: true}, false, now)
	if err != nil {
		t.Fatalf("CleanRuns: %v", err)
	}
	if _, err := os.Stat(filepath.Join(root, "active")); err != nil {
		t.Error("a marked run written to an hour ago was deleted — it may be waiting on a model call")
	}
	for _, gone := range []string{"crashed", "finished"} {
		if _, err := os.Stat(filepath.Join(root, gone)); !os.IsNotExist(err) {
			t.Errorf("--all did not remove %q", gone)
		}
	}
	for _, r := range loc.Runs {
		if r.Name == "active" && r.Skipped != SkipActive {
			t.Errorf("the marked run is reported as %q, want %q", r.Skipped, SkipActive)
		}
	}
}

// TestClean_KeepCountsNewestFirst: --keep 1 retains the most recent, not an arbitrary one.
func TestClean_KeepCountsNewestFirst(t *testing.T) {
	now := time.Now()
	root := runsFixture(t, map[string]time.Duration{
		"newest": 10 * time.Minute,
		"middle": 50 * time.Hour,
		"oldest": 500 * time.Hour,
	}, now)
	if _, err := CleanRuns(root, "review", CleanSelector{Keep: 1}, false, now); err != nil {
		t.Fatalf("CleanRuns: %v", err)
	}
	if _, err := os.Stat(filepath.Join(root, "newest")); err != nil {
		t.Error("--keep 1 removed the most recent run")
	}
	for _, gone := range []string{"middle", "oldest"} {
		if _, err := os.Stat(filepath.Join(root, gone)); !os.IsNotExist(err) {
			t.Errorf("--keep 1 retained %q", gone)
		}
	}
}

// TestClean_KeepCountsARunInTheGracePeriod: a run spared because it may still be writing is the
// most recent run, so it uses --keep's slot; --keep 1 must not also retain the next one.
func TestClean_KeepCountsARunInTheGracePeriod(t *testing.T) {
	now := time.Now()
	root := runsFixture(t, map[string]time.Duration{
		"live":   5 * time.Second,
		"middle": 50 * time.Hour,
		"oldest": 500 * time.Hour,
	}, now)
	if _, err := CleanRuns(root, "review", CleanSelector{Keep: 1}, false, now); err != nil {
		t.Fatalf("CleanRuns: %v", err)
	}
	if _, err := os.Stat(filepath.Join(root, "live")); err != nil {
		t.Error("the run in the grace period was removed")
	}
	for _, gone := range []string{"middle", "oldest"} {
		if _, err := os.Stat(filepath.Join(root, gone)); !os.IsNotExist(err) {
			t.Errorf("--keep 1 retained %q beside the run in the grace period", gone)
		}
	}
}

// TestClean_OlderThanIsAThreshold, and the boundary is strictly greater — a run exactly at the
// threshold is kept, so a repeated command is not quietly age-dependent at the edge.
func TestClean_OlderThanIsAThreshold(t *testing.T) {
	// Whole seconds survive any filesystem's timestamp precision, so "exactly at the threshold" stays
	// exact on disk.
	now := time.Now().Truncate(time.Second)
	root := runsFixture(t, map[string]time.Duration{
		"young":    10 * time.Hour,
		"boundary": 48 * time.Hour,
		"old":      100 * time.Hour,
	}, now)
	if _, err := CleanRuns(root, "review", CleanSelector{OlderThan: 48 * time.Hour}, false, now); err != nil {
		t.Fatalf("CleanRuns: %v", err)
	}
	if _, err := os.Stat(filepath.Join(root, "young")); err != nil {
		t.Error("a run younger than the threshold was removed")
	}
	if _, err := os.Stat(filepath.Join(root, "boundary")); err != nil {
		t.Error("a run exactly at the threshold was removed; the boundary is strictly greater")
	}
	if _, err := os.Stat(filepath.Join(root, "old")); !os.IsNotExist(err) {
		t.Error("a run older than the threshold survived")
	}
}

// TestClean_DryRunDeletesNothingAndAnswersTheSame is what makes a preview trustworthy: the same code
// path decides, so what it lists is what the real command removes.
func TestClean_DryRunDeletesNothingAndAnswersTheSame(t *testing.T) {
	now := time.Now()
	ages := map[string]time.Duration{"a": 100 * time.Hour, "b": 200 * time.Hour, "c": 10 * time.Second}
	root := runsFixture(t, ages, now)

	preview, err := CleanRuns(root, "review", CleanSelector{All: true}, true, now)
	if err != nil {
		t.Fatalf("dry run: %v", err)
	}
	for name := range ages {
		if _, err := os.Stat(filepath.Join(root, name)); err != nil {
			t.Fatalf("a dry run deleted %q", name)
		}
	}
	// The dry run marks candidates by leaving them unremoved AND unskipped.
	candidates := map[string]bool{}
	for _, r := range preview.Runs {
		if !r.Removed && r.Skipped == "" {
			candidates[r.Name] = true
		}
	}
	real, err := CleanRuns(root, "review", CleanSelector{All: true}, false, now)
	if err != nil {
		t.Fatalf("real run: %v", err)
	}
	removed := map[string]bool{}
	for _, r := range real.Runs {
		if r.Removed {
			removed[r.Name] = true
		}
	}
	if len(candidates) != len(removed) {
		t.Fatalf("preview listed %v, the real run removed %v", candidates, removed)
	}
	for name := range candidates {
		if !removed[name] {
			t.Errorf("preview said %q would go; the real run kept it", name)
		}
	}
}

// TestClean_TouchesOnlyDirectChildren: a file sitting in the runs root is reported, never removed —
// this command deletes run directories, and something else being there is a fact for the user.
func TestClean_TouchesOnlyDirectChildren(t *testing.T) {
	now := time.Now()
	root := runsFixture(t, map[string]time.Duration{"a": 100 * time.Hour}, now)
	stray := filepath.Join(root, "NOTES.txt")
	if err := os.WriteFile(stray, []byte("mine\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	loc, err := CleanRuns(root, "review", CleanSelector{All: true}, false, now)
	if err != nil {
		t.Fatalf("CleanRuns: %v", err)
	}
	if _, err := os.Stat(stray); err != nil {
		t.Error("a non-run file in the runs root was deleted")
	}
	if _, err := os.Stat(root); err != nil {
		t.Error("the runs root itself was deleted")
	}
	var reported bool
	for _, r := range loc.Runs {
		if r.Name == "NOTES.txt" && r.Skipped == SkipNotADirectory {
			reported = true
		}
	}
	if !reported {
		t.Error("the stray entry was neither removed nor reported")
	}
}

// TestClean_NestedWriteKeepsARunInProgress: a run writing below its top level leaves the run
// directory's own mtime old, so age is judged by the newest entry in the tree.
func TestClean_NestedWriteKeepsARunInProgress(t *testing.T) {
	now := time.Now()
	root := runsFixture(t, map[string]time.Duration{"live": 100 * time.Hour}, now)
	calls := filepath.Join(root, "live", "calls")
	if err := os.MkdirAll(calls, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(calls, "out.json"), []byte("{}"), 0o644); err != nil {
		t.Fatal(err)
	}
	// Age every directory, the run root and its `calls` child alike, so only the nested file is recent:
	// a cleaner that looked at direct children only would then see an old run and remove it.
	old := now.Add(-100 * time.Hour)
	for _, dir := range []string{calls, filepath.Join(root, "live")} {
		if err := os.Chtimes(dir, old, old); err != nil {
			t.Fatal(err)
		}
	}
	loc, err := CleanRuns(root, "review", CleanSelector{All: true}, false, now)
	if err != nil {
		t.Fatalf("CleanRuns: %v", err)
	}
	if _, err := os.Stat(filepath.Join(root, "live")); err != nil {
		t.Fatal("a run with a nested write inside the grace period was deleted")
	}
	if loc.Runs[0].Skipped != SkipInProgress {
		t.Errorf("Skipped = %q, want %q", loc.Runs[0].Skipped, SkipInProgress)
	}
}

// TestClean_RefusesACombinedSelector: selectors do not combine, so a selector naming two is refused
// before anything is inventoried or removed, rather than one silently winning.
func TestClean_RefusesACombinedSelector(t *testing.T) {
	now := time.Now()
	root := runsFixture(t, map[string]time.Duration{"a": 100 * time.Hour}, now)
	for _, sel := range []CleanSelector{
		{All: true, Keep: 1},
		{Keep: 1, OlderThan: time.Hour},
		{All: true, OlderThan: time.Hour},
		{Keep: -1},
		{OlderThan: -time.Hour},
	} {
		if _, err := CleanRuns(root, "review", sel, false, now); err == nil {
			t.Errorf("selector %+v was accepted", sel)
		}
	}
	if _, err := os.Stat(filepath.Join(root, "a")); err != nil {
		t.Error("a refused selector still removed a run")
	}
}

// TestClean_ChangedSinceInventorySparesTheRun: removal re-checks that the directory is the one the
// inventory measured and that nothing has been written to it since.
func TestClean_ChangedSinceInventorySparesTheRun(t *testing.T) {
	now := time.Now()
	root := runsFixture(t, map[string]time.Duration{"a": 100 * time.Hour, "b": 100 * time.Hour}, now)
	rt, err := os.OpenRoot(root)
	if err != nil {
		t.Fatal(err)
	}
	defer rt.Close()
	inventory := func(name string) RunDirInfo {
		entry, lerr := rt.Lstat(name)
		if lerr != nil {
			t.Fatal(lerr)
		}
		_, mod, _ := dirStats(rt.FS(), name)
		return RunDirInfo{Name: name, Modified: mod, entry: entry}
	}

	if changedSinceInventory(rt, inventory("a")) {
		t.Error("an unchanged run was reported as changed")
	}

	// Written to after the inventory.
	written := inventory("a")
	if err := os.WriteFile(filepath.Join(root, "a", "late.json"), []byte("{}"), 0o644); err != nil {
		t.Fatal(err)
	}
	later := time.Now().Add(time.Minute)
	if err := os.Chtimes(filepath.Join(root, "a", "late.json"), later, later); err != nil {
		t.Fatal(err)
	}
	if !changedSinceInventory(rt, written) {
		t.Error("a run written to after the inventory was not reported as changed")
	}

	// Replaced by a different directory under the same name.
	replaced := inventory("b")
	// Moved aside rather than deleted, so the new directory cannot reuse its inode.
	if err := os.Rename(filepath.Join(root, "b"), filepath.Join(t.TempDir(), "b-old")); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(root, "b"), 0o755); err != nil {
		t.Fatal(err)
	}
	old := now.Add(-100 * time.Hour)
	if err := os.Chtimes(filepath.Join(root, "b"), old, old); err != nil {
		t.Fatal(err)
	}
	if !changedSinceInventory(rt, replaced) {
		t.Error("a run directory replaced after the inventory was not reported as changed")
	}
}

// TestClean_RefusesASymlinkedRunsRoot: a runs root or state directory that is a symlink would
// redirect the sweep onto its target's directories.
func TestClean_RefusesASymlinkedRunsRoot(t *testing.T) {
	now := time.Now()
	victim := runsFixture(t, map[string]time.Duration{"precious": 100 * time.Hour}, now)
	home := filepath.Join(t.TempDir(), ".aimesh")
	if err := os.MkdirAll(filepath.Join(home, "review"), 0o755); err != nil {
		t.Fatal(err)
	}
	root := filepath.Join(home, "review", "runs")
	if err := os.Symlink(victim, root); err != nil {
		t.Skipf("symlink unsupported: %v", err)
	}
	if _, err := CleanRuns(root, "review", CleanSelector{All: true}, false, now); err == nil {
		t.Error("a symlinked runs root was swept")
	}
	linkedHome := filepath.Join(t.TempDir(), ".aimesh")
	if err := os.Symlink(filepath.Dir(filepath.Dir(victim)), linkedHome); err != nil {
		t.Fatal(err)
	}
	via := filepath.Join(linkedHome, filepath.Base(filepath.Dir(victim)), "runs")
	if _, err := CleanRuns(via, "review", CleanSelector{All: true}, false, now); err == nil {
		t.Error("a runs root under a symlinked state directory was swept")
	}
	if _, err := os.Stat(filepath.Join(victim, "precious")); err != nil {
		t.Error("the symlink target's directory was deleted")
	}
}

// TestClean_DryRunCountsWhatWouldGo: a dry run's Selected count matches what the real run removes.
func TestClean_DryRunCountsWhatWouldGo(t *testing.T) {
	now := time.Now()
	root := runsFixture(t, map[string]time.Duration{"a": 100 * time.Hour, "b": 200 * time.Hour, "c": 10 * time.Second}, now)
	if err := os.WriteFile(filepath.Join(root, "stray"), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	preview, err := CleanRuns(root, "review", CleanSelector{All: true}, true, now)
	if err != nil {
		t.Fatal(err)
	}
	if n, _ := preview.Selected(); n != 2 {
		t.Errorf("dry-run Selected = %d, want 2", n)
	}
	if n, _ := preview.Total(); n != 3 {
		t.Errorf("Total = %d, want 3 (the stray file is not a run)", n)
	}
	real, err := CleanRuns(root, "review", CleanSelector{All: true}, false, now)
	if err != nil {
		t.Fatal(err)
	}
	if n, _ := real.Selected(); n != 2 {
		t.Errorf("Selected after removal = %d, want 2", n)
	}
}

// TestClean_MissingLocationIsNotAnError: the temp fallback frequently does not exist, and a command
// that failed on it would be unusable on exactly the machines it matters most for.
func TestClean_MissingLocationIsNotAnError(t *testing.T) {
	loc, err := CleanRuns(filepath.Join(t.TempDir(), "nope", "runs"), "review", CleanSelector{All: true}, false, time.Now())
	if err != nil {
		t.Fatalf("a missing runs directory must not be an error: %v", err)
	}
	if loc.Exists {
		t.Error("a missing location reported Exists = true")
	}
}

// TestCleanTargets_AlwaysIncludesTheTempFallback. Output goes to the project directory when init has
// been run and to temp when it has not, so a clean that knew only the first would leave every
// artifact of every uninitialized run in place — the case where the user can least easily find them.
func TestCleanTargets_AlwaysIncludesTheTempFallback(t *testing.T) {
	targets := CleanTargets("review")
	if len(targets) == 0 {
		t.Fatal("no targets resolved")
	}
	last := targets[len(targets)-1]
	if !filepath.IsAbs(last) {
		t.Errorf("target %q is not absolute", last)
	}
	if filepath.Base(last) != RunsSubdir {
		t.Errorf("target %q does not end in the runs subdirectory", last)
	}
	if !contains(last, os.TempDir()) {
		t.Errorf("the last target %q is not under the OS temp directory — the fallback would go unswept", last)
	}
}

func contains(path, prefix string) bool {
	rel, err := filepath.Rel(prefix, path)
	return err == nil && !filepath.IsAbs(rel) && rel != ".." && !hasDotDotPrefix(rel)
}

func hasDotDotPrefix(rel string) bool {
	return len(rel) >= 3 && rel[:3] == ".."+string(filepath.Separator)
}
