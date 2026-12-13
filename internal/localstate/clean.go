package localstate

// Removing prior run artifacts.
//
// Run directories hold prompts that embed verbatim copies of everything the models were shown, so
// cleaning is a privacy operation as well as a disk-space one.
//
// Both locations a run can write to are swept: the project `.aimesh/<component>/runs`, and the temp
// fallback `<os temp>/aimesh/<component>/runs` used when `init` has not been run.
//
// The sweep never touches:
//
//   - anything that is not a direct child of a resolved runs root (no recursion, no walking upward,
//     no globs);
//   - the runs root itself or its siblings, such as configuration and ledgers;
//   - a run modified within the grace period, since a run in progress may still be writing to it;
//   - a run marked active (ActiveRunMarker) whose newest write is within ActiveRunGrace, since a run
//     waiting on one model call writes nothing for as long as that call lasts.

import (
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"time"

	"github.com/Tim-Butterfield/aimesh/internal/calltimeout"
)

// CleanGrace is how recently a run directory may have been modified and still be spared, so a run that
// is still writing is not deleted.
const CleanGrace = 2 * time.Minute

// ActiveRunMarker is the file a run holds in its directory from creation until it exits.
const ActiveRunMarker = "run.active"

// ActiveRunGrace is how long a run marked active is spared after its newest write: the longest a single
// model call may last, during which the run writes nothing. A crashed run leaves its marker, which
// stops protecting it once this much time passes without a write.
const ActiveRunGrace = calltimeout.Max

// CleanSelector says which prior runs to remove. At most one field is set (see Validate; CleanRuns
// refuses any other selector); a zero selector removes nothing and requests an inventory. There is no default retention policy.
type CleanSelector struct {
	// All removes every run outside the grace period.
	All bool
	// Keep retains the N most recent runs and removes the rest; a run spared by the grace period still
	// counts as one of the N. 0 with All unset selects nothing.
	Keep int
	// OlderThan removes runs last modified longer ago than this. Zero means unset.
	OlderThan time.Duration
}

// Selective reports whether the caller actually asked for a removal.
func (s CleanSelector) Selective() bool { return s.All || s.Keep > 0 || s.OlderThan > 0 }

// Validate refuses a selector with more than one field set, or a negative one. Selectors do not
// combine, and silently preferring one would delete on a rule the caller did not write.
func (s CleanSelector) Validate() error {
	if s.Keep < 0 || s.OlderThan < 0 {
		return fmt.Errorf("invalid clean selector: Keep and OlderThan must not be negative")
	}
	n := 0
	for _, set := range []bool{s.All, s.Keep > 0, s.OlderThan > 0} {
		if set {
			n++
		}
	}
	if n > 1 {
		return fmt.Errorf("invalid clean selector: set at most one of All, Keep and OlderThan")
	}
	return nil
}

// RunDirInfo is one run directory as the sweep sees it.
type RunDirInfo struct {
	Path     string
	Name     string
	Modified time.Time
	Bytes    int64
	// Removed is true when this sweep deleted it; Skipped names why it was spared, and the two are
	// never both set. A dry run sets neither.
	Removed bool
	Skipped string
	// Error is the removal error when Skipped is SkipRemoveFailed.
	Error string

	// entry is the directory the inventory measured, so a removal can confirm it is still the same one.
	entry os.FileInfo
	// active is true when the directory holds ActiveRunMarker.
	active bool
}

// CleanLocation is one runs root and what happened in it. It is present even when empty, so a caller
// can report that the location was checked.
type CleanLocation struct {
	Root      string
	Component string
	// Exists is false when the location has no runs directory at all; Runs is then empty.
	Exists bool
	Runs   []RunDirInfo
}

// Removed counts this location's deletions and the bytes they freed.
func (l CleanLocation) Removed() (int, int64) {
	n, bytes := 0, int64(0)
	for _, r := range l.Runs {
		if r.Removed {
			n++
			bytes += r.Bytes
		}
	}
	return n, bytes
}

// Selected counts the runs the selector chose and the bytes they hold: the runs removed, plus in a
// dry run the runs that would have been.
func (l CleanLocation) Selected() (int, int64) {
	n, bytes := 0, int64(0)
	for _, r := range l.Runs {
		if r.Removed || r.Skipped == "" {
			n++
			bytes += r.Bytes
		}
	}
	return n, bytes
}

// Total counts every run directory present, removed or not. Entries that are not run directories
// are not counted.
func (l CleanLocation) Total() (int, int64) {
	n, bytes := 0, int64(0)
	for _, r := range l.Runs {
		if r.Skipped == SkipNotADirectory {
			continue
		}
		n++
		bytes += r.Bytes
	}
	return n, bytes
}

// Failed counts the runs whose removal was attempted and failed.
func (l CleanLocation) Failed() int {
	n := 0
	for _, r := range l.Runs {
		if r.Skipped == SkipRemoveFailed {
			n++
		}
	}
	return n
}

// Skip reasons, as stable machine codes.
const (
	// SkipInProgress — modified within CleanGrace, so possibly still being written.
	SkipInProgress = "possibly_in_progress"
	// SkipActive — marked active (ActiveRunMarker) and modified within ActiveRunGrace.
	SkipActive = "active_run"
	// SkipRetained — the selector kept it (a --keep slot, or newer than --older-than).
	SkipRetained = "retained_by_selector"
	// SkipNotADirectory — an entry in the runs root that is not a run directory; it is reported, not
	// removed.
	SkipNotADirectory = "not_a_run_directory"
	// SkipRemoveFailed — deletion was attempted and failed (permissions, a file held open).
	SkipRemoveFailed = "remove_failed"
)

// CleanRuns sweeps the run directories of one component in one location. at is the reference time for
// the grace period and OlderThan, so one sweep judges every location against one instant. dryRun
// computes the same result without deleting anything.
//
// The runs root and the two state directories above it (`<state home>/<component>/runs`) must be
// real directories: a symlink or other reparse point at any of them is refused, so a committed or
// pre-created link cannot redirect the sweep onto someone else's directories. The topmost of the three
// is opened by path once; the other two are reached through that handle, one name at a time, so no
// path is resolved twice. The inventory, the size and age walk, and every deletion go through the
// handle on the runs root.
func CleanRuns(root, component string, sel CleanSelector, dryRun bool, at time.Time) (CleanLocation, error) {
	loc := CleanLocation{Root: root, Component: component}
	if err := sel.Validate(); err != nil {
		return loc, err
	}
	rt, missing, err := openRunsRoot(root)
	if err != nil {
		return loc, err
	}
	if missing {
		return loc, nil // not an error: this location simply has no runs
	}
	defer rt.Close()
	entries, err := fs.ReadDir(rt.FS(), ".")
	if err != nil {
		return loc, fmt.Errorf("read %s: %w", root, err)
	}
	loc.Exists = true
	for _, e := range entries {
		p := filepath.Join(root, e.Name())
		if !e.IsDir() {
			loc.Runs = append(loc.Runs, RunDirInfo{Path: p, Name: e.Name(), Skipped: SkipNotADirectory})
			continue
		}
		entry, lerr := rt.Lstat(e.Name())
		bytes, mod, known := dirStats(rt.FS(), e.Name())
		ri := RunDirInfo{Path: p, Name: e.Name(), Modified: mod, Bytes: bytes, entry: entry, active: markedActive(rt, e.Name())}
		if !known || lerr != nil {
			// An age that cannot be read is treated as recent, never as oldest.
			ri.Skipped = SkipInProgress
		}
		loc.Runs = append(loc.Runs, ri)
	}
	// Newest first: the order --keep counts in.
	sort.SliceStable(loc.Runs, func(i, j int) bool { return loc.Runs[i].Modified.After(loc.Runs[j].Modified) })

	kept := 0
	for i := range loc.Runs {
		r := &loc.Runs[i]
		if r.Skipped != "" {
			continue
		}
		// The selector sees every dated run, including one spared by the grace period, so a recent
		// run still uses one of --keep's slots and "the N most recent" means exactly that.
		chosen := selected(*r, sel, &kept, at)
		if r.active && at.Sub(r.Modified) < ActiveRunGrace {
			r.Skipped = SkipActive
			continue
		}
		if at.Sub(r.Modified) < CleanGrace {
			r.Skipped = SkipInProgress
			continue
		}
		if !chosen {
			r.Skipped = SkipRetained
			continue
		}
		if dryRun {
			continue
		}
		// The inventory is a moment old. A run that was replaced or written to since then is spared,
		// so a removal never acts on an age measured from a different or since-active directory.
		if changedSinceInventory(rt, *r) {
			r.Skipped = SkipInProgress
			continue
		}
		if err := rt.RemoveAll(r.Name); err != nil {
			r.Skipped = SkipRemoveFailed
			r.Error = err.Error()
			continue
		}
		r.Removed = true
	}
	return loc, nil
}

// openRunsRoot opens root after verifying that it and its two parent state directories are real
// directories. The topmost is checked and opened by path; each level below is checked and opened
// through the handle above it, and each opened handle must be the very directory its check saw.
// missing is true when any level does not exist; a symlink, reparse point, non-directory or a swap
// between check and open is an error.
func openRunsRoot(root string) (rt *os.Root, missing bool, err error) {
	p := filepath.Clean(root)
	top := filepath.Dir(filepath.Dir(p))
	refuse := func(q string) error {
		return fmt.Errorf("refusing to clean %s: %s is not a real directory (a symlink or reparse point would redirect the sweep)", root, q)
	}
	realDir := func(fi os.FileInfo) bool {
		return fi.Mode()&(os.ModeSymlink|os.ModeIrregular) == 0 && fi.IsDir()
	}

	checked, lerr := os.Lstat(top)
	if lerr != nil {
		if os.IsNotExist(lerr) {
			return nil, true, nil
		}
		return nil, false, fmt.Errorf("inspect %s: %w", top, lerr)
	}
	if !realDir(checked) {
		return nil, false, refuse(top)
	}
	cur, oerr := os.OpenRoot(top)
	if oerr != nil {
		if os.IsNotExist(oerr) {
			return nil, true, nil
		}
		return nil, false, fmt.Errorf("open %s: %w", top, oerr)
	}
	if opened, serr := cur.Stat("."); serr != nil || !os.SameFile(checked, opened) {
		cur.Close()
		return nil, false, fmt.Errorf("refusing to clean %s: %s changed while being checked", root, top)
	}

	q := top
	for _, name := range []string{filepath.Base(filepath.Dir(p)), filepath.Base(p)} {
		q = filepath.Join(q, name)
		fi, lerr := cur.Lstat(name)
		if lerr != nil {
			cur.Close()
			if os.IsNotExist(lerr) {
				return nil, true, nil
			}
			return nil, false, fmt.Errorf("inspect %s: %w", q, lerr)
		}
		if !realDir(fi) {
			cur.Close()
			return nil, false, refuse(q)
		}
		next, oerr := cur.OpenRoot(name)
		cur.Close()
		if oerr != nil {
			if os.IsNotExist(oerr) {
				return nil, true, nil
			}
			return nil, false, fmt.Errorf("open %s: %w", q, oerr)
		}
		if opened, serr := next.Stat("."); serr != nil || !os.SameFile(fi, opened) {
			next.Close()
			return nil, false, fmt.Errorf("refusing to clean %s: %s changed while being checked", root, q)
		}
		cur = next
	}
	return cur, false, nil
}

// markedActive reports whether a run directory holds ActiveRunMarker. A marker that cannot be checked
// counts as present, so a run is never judged by the shorter grace for want of a readable entry.
func markedActive(rt *os.Root, name string) bool {
	_, err := rt.Lstat(filepath.Join(name, ActiveRunMarker))
	return err == nil || !os.IsNotExist(err)
}

// changedSinceInventory reports whether a run directory is no longer the one the inventory measured,
// or has been modified since: either makes the inventory's age unusable for a removal.
func changedSinceInventory(rt *os.Root, r RunDirInfo) bool {
	fi, err := rt.Lstat(r.Name)
	if err != nil || r.entry == nil || !fi.IsDir() || !os.SameFile(r.entry, fi) {
		return true
	}
	_, mod, known := dirStats(rt.FS(), r.Name)
	return !known || mod.After(r.Modified)
}

// selected applies the selector to one run. kept is threaded so --keep counts across the whole
// (newest-first) listing rather than per call.
func selected(r RunDirInfo, sel CleanSelector, kept *int, at time.Time) bool {
	switch {
	case sel.All:
		return true
	case sel.Keep > 0:
		if *kept < sel.Keep {
			*kept++
			return false
		}
		return true
	case sel.OlderThan > 0:
		return at.Sub(r.Modified) > sel.OlderThan
	default:
		return false // no selector: an inventory, never a deletion
	}
}

// dirStats sums a run directory's file sizes and finds the newest modification time anywhere in its
// tree, since a run in progress writes below its top level without touching the directory's own
// mtime. Unreadable entries count as 0 bytes, since the size is only informational. known is false
// when any entry's age could not be read, so the caller cannot rule out recent activity.
func dirStats(fsys fs.FS, dir string) (total int64, newest time.Time, known bool) {
	known = true
	_ = fs.WalkDir(fsys, dir, func(_ string, d fs.DirEntry, err error) error {
		if err != nil {
			known = false
			return nil //nolint:nilerr // an unreadable entry is skipped, never fatal
		}
		info, ierr := d.Info()
		if ierr != nil {
			known = false
			return nil
		}
		if info.ModTime().After(newest) {
			newest = info.ModTime()
		}
		if !d.IsDir() {
			total += info.Size()
		}
		return nil
	})
	return total, newest, known
}

// CleanTargets returns every runs root a component can write to: the project location first, then the
// temp fallback. Both are always returned, so a caller can report each.
func CleanTargets(component string) []string {
	var out []string
	if dir, ok := ComponentDir(component); ok {
		out = append(out, filepath.Join(dir, RunsSubdir))
	}
	out = append(out, TempRunDir(component))
	return out
}
