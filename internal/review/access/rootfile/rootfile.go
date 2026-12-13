// Package rootfile reads a file through a root handle bound to the directory that authorized it,
// rather than re-opening a path string an earlier check approved. Between a check and an
// os.ReadFile, the file or a parent directory can be replaced with a symlink; reading through the
// handle closes that window.
//
// Read picks the longest authorized root containing the path and opens it as an *os.Root. The open
// is bound by identity: the directory is stat'ed, opened, and the opened handle must be os.SameFile
// with it. Each directory below it is opened the same way, refusing a symlink in any component, and
// the file is opened relative to the last with no-follow and without blocking, and validated on the
// opened descriptor.
//
// Refusals are *workspace.Refusal values with internal/workspace reason codes, classified like containment
// copy refusals (halt class M6).
package rootfile

import (
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"strings"

	"github.com/Tim-Butterfield/aimesh/internal/workspace"
)

// op labels every refusal this package raises.
const op = "read"

// ReasonEscapesRoot means the path does not lie under the root it should be read through. The read
// is refused rather than falling back to a path-string read.
const ReasonEscapesRoot = workspace.Reason("read_path_escapes_root")

// testHookBeforeOpen, testHookBeforeDirOpen and testHookBeforeFileOpen let a test enter the window
// between a check and the open it guards: of a root, of a directory below it, and of the file. They
// are nil outside tests.
var (
	testHookBeforeOpen     func(dir string)
	testHookBeforeDirOpen  func(name string)
	testHookBeforeFileOpen func(name string)
)

// Read reads abs, a canonical absolute path returned by a scope.Resolver, through a handle on the
// longest of roots that contains it. The roots are canonical too, so a root that is itself a
// symlink or other reparse point was replaced after it was resolved, and is refused.
func Read(roots []string, abs string) ([]byte, error) {
	dir, rel, err := boundary(roots, abs)
	if err != nil {
		return nil, err
	}
	return readUnderLimit(dir, rel, 0, true)
}

// ReadUnder reads the root-relative path rel through an identity-bound handle on root.
func ReadUnder(root, rel string) ([]byte, error) {
	return ReadUnderLimit(root, rel, 0)
}

// boundary returns the longest root containing abs and abs's path relative to it.
func boundary(roots []string, abs string) (string, string, error) {
	abs = filepath.Clean(strings.TrimSpace(abs))
	if abs == "" || abs == "." {
		return "", "", &workspace.Refusal{
			Op: op, Path: abs, Reason: ReasonEscapesRoot,
			Rule: "a read target must be a resolved absolute path",
		}
	}
	best, isRoot := "", false
	for _, root := range roots {
		rc := filepath.Clean(strings.TrimSpace(root))
		if rc == "" || rc == "." {
			continue
		}
		if len(rc) == len(abs) && samePathPrefix(rc, abs) {
			isRoot = true
			continue
		}
		withSep := rc
		if !strings.HasSuffix(withSep, string(filepath.Separator)) {
			withSep += string(filepath.Separator)
		}
		if len(abs) <= len(withSep) || !samePathPrefix(abs[:len(withSep)], withSep) {
			continue
		}
		if len(rc) > len(best) {
			best = rc
		}
	}
	if best == "" {
		if !isRoot {
			return "", "", &workspace.Refusal{
				Op: op, Path: abs, Reason: ReasonEscapesRoot,
				Rule: "a read target must sit under one of the roots it is read through",
			}
		}
		// The root is the file itself (`--authority ./spec.md`), so bind to its parent directory.
		best = filepath.Dir(abs)
	}
	rel, err := filepath.Rel(best, abs)
	if err != nil {
		return "", "", &workspace.Refusal{
			Op: op, Path: abs, Reason: ReasonEscapesRoot,
			Rule: "a read target must sit under the root it is read through", Detail: err.Error(),
		}
	}
	return best, rel, nil
}

// openBound opens dir as an *os.Root and requires the opened directory to be the one dir named
// when its identity was captured. The second stat goes through the open handle, so it reports what
// was opened. A canonical dir is captured without following its last component and must not be a
// symlink or other reparse point; any other dir may be one, and is captured as what it names.
func openBound(dir string, canonical bool) (*os.Root, error) {
	stat := os.Stat
	if canonical {
		stat = os.Lstat
	}
	want, err := stat(dir)
	if err != nil {
		return nil, err
	}
	if canonical && isReparse(want) {
		return nil, &workspace.Refusal{
			Op: op, Path: dir, Reason: workspace.ReasonReparse,
			Rule:   "a resolved root is never a symlink/reparse point",
			Detail: "the root was replaced after it was resolved",
		}
	}
	if testHookBeforeOpen != nil {
		testHookBeforeOpen(dir)
	}
	r, err := os.OpenRoot(dir)
	if err != nil {
		return nil, err
	}
	got, err := r.Stat(".")
	if err != nil {
		r.Close()
		return nil, err
	}
	if !os.SameFile(want, got) {
		r.Close()
		return nil, &workspace.Refusal{
			Op: op, Path: dir, Reason: workspace.ReasonRootChanged,
			Rule:   "the opened root must be the very object the containment checks approved",
			Detail: "the path was replaced between the check and the open",
		}
	}
	return r, nil
}

// ErrTooLarge is returned by ReadUnderLimit for a file longer than its limit.
var ErrTooLarge = errors.New("file is larger than the read limit")

// ReadUnderLimit is ReadUnder for a file of at most limit bytes: a longer file returns ErrTooLarge
// having read no more than limit+1 bytes. A limit of 0 or less reads the whole file.
func ReadUnderLimit(root, rel string, limit int64) ([]byte, error) {
	return readUnderLimit(root, rel, limit, false)
}

// readUnderLimit is ReadUnderLimit; canonical says root is a resolved path (see openBound).
func readUnderLimit(root, rel string, limit int64, canonical bool) ([]byte, error) {
	if !workspace.SafeRel(rel) {
		return nil, &workspace.Refusal{
			Op: op, Path: rel, Reason: ReasonEscapesRoot,
			Rule: "a read target must be a relative path that stays inside its root",
		}
	}
	r, err := openBound(root, canonical)
	if err != nil {
		return nil, err
	}
	defer r.Close()
	return readThroughLimit(r, rel, limit)
}

// readThroughLimit reads rel through r, validating the opened file; a positive limit bounds the read.
// Each directory component is opened as its own identity-bound root, so a component that is, or is
// swapped for, a symlink is refused rather than followed to another directory inside r.
func readThroughLimit(r *os.Root, rel string, limit int64) ([]byte, error) {
	var parts []string
	for _, p := range strings.Split(filepath.ToSlash(rel), "/") {
		if p != "" && p != "." {
			parts = append(parts, p)
		}
	}
	if len(parts) == 0 {
		return nil, &workspace.Refusal{Op: op, Path: rel, Reason: workspace.ReasonNotRegular, Rule: "only regular files are read"}
	}
	dir := r
	for _, c := range parts[:len(parts)-1] {
		sub, err := openDirBound(dir, c, rel)
		if dir != r {
			dir.Close()
		}
		if err != nil {
			return nil, err
		}
		dir = sub
	}
	if dir != r {
		defer dir.Close()
	}
	return readFileLimit(dir, parts[len(parts)-1], rel, limit)
}

// openDirBound opens the directory entry name of dir as a root. A symlink or other reparse point is
// refused, and the opened directory must be the one Lstat saw, so a swap between the two is refused
// too.
func openDirBound(dir *os.Root, name, rel string) (*os.Root, error) {
	want, err := dir.Lstat(name)
	if err != nil {
		return nil, err
	}
	if isReparse(want) {
		return nil, &workspace.Refusal{
			Op: op, Path: rel, Reason: workspace.ReasonReparse,
			Rule: "symlinks/reparse points are never followed, in any path component",
		}
	}
	if testHookBeforeDirOpen != nil {
		testHookBeforeDirOpen(name)
	}
	sub, err := dir.OpenRoot(name)
	if err != nil {
		return nil, err
	}
	got, err := sub.Stat(".")
	if err != nil {
		sub.Close()
		return nil, err
	}
	if !os.SameFile(want, got) {
		sub.Close()
		return nil, &workspace.Refusal{
			Op: op, Path: rel, Reason: workspace.ReasonRootChanged,
			Rule:   "every directory on the path must be the very object the containment checks approved",
			Detail: "a directory was replaced between the check and the open",
		}
	}
	return sub, nil
}

// readFileLimit reads the entry name of r, which must be a regular file.
func readFileLimit(r *os.Root, name, rel string, limit int64) ([]byte, error) {
	// Lstat first so a symlink yields a reparse refusal rather than the platform's raw ELOOP, and so a
	// FIFO or device is refused before the open. The open does not block either way (nonBlockFlag),
	// so one swapped in after the Lstat is refused on the opened descriptor.
	want, err := r.Lstat(name)
	if err != nil {
		return nil, err
	}
	if isReparse(want) {
		return nil, &workspace.Refusal{
			Op: op, Path: rel, Reason: workspace.ReasonReparse,
			Rule: "symlinks/reparse points are never followed",
		}
	}
	if !want.Mode().IsRegular() {
		return nil, &workspace.Refusal{Op: op, Path: rel, Reason: workspace.ReasonNotRegular, Rule: "only regular files are read"}
	}
	if testHookBeforeFileOpen != nil {
		testHookBeforeFileOpen(name)
	}
	f, err := r.OpenFile(name, os.O_RDONLY|noFollowFlag|nonBlockFlag, 0)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	fi, err := f.Stat()
	if err != nil {
		return nil, err
	}
	if isReparse(fi) || !fi.Mode().IsRegular() {
		reason, rule := workspace.ReasonNotRegular, "only regular files are read"
		if isReparse(fi) {
			reason, rule = workspace.ReasonReparse, "symlinks/reparse points are never followed"
		}
		return nil, &workspace.Refusal{Op: op, Path: rel, Reason: reason, Rule: rule}
	}
	// Where the open cannot refuse a final symlink (noFollowFlag is 0), it follows one swapped in after
	// the Lstat, and the descriptor then describes the target. Binding the descriptor to the entry the
	// Lstat approved refuses that on every platform.
	if !os.SameFile(want, fi) {
		return nil, &workspace.Refusal{
			Op: op, Path: rel, Reason: workspace.ReasonRootChanged,
			Rule:   "the opened file must be the very entry the checks approved",
			Detail: "the file was replaced between the check and the open",
		}
	}
	// A file with more than one link may also be named by a protected path the denylist cannot
	// see (e.g. `~/.ssh/id_rsa`), so it is refused.
	if n, ok := linkCount(f, fi); ok && n > 1 {
		return nil, &workspace.Refusal{
			Op: op, Path: rel, Reason: workspace.ReasonHardlink,
			Rule:   "a regular file with more than one link may name a protected file under another path",
			Detail: fmt.Sprintf("link count %d", n),
		}
	}
	if limit <= 0 {
		return io.ReadAll(f)
	}
	if fi.Size() > limit {
		return nil, ErrTooLarge
	}
	b, err := io.ReadAll(io.LimitReader(f, limit+1))
	if err != nil {
		return nil, err
	}
	if int64(len(b)) > limit {
		return nil, ErrTooLarge
	}
	return b, nil
}

// isReparse reports whether an entry is a symlink or any other reparse point (on Windows:
// junctions and mount points, which os.ModeSymlink alone can miss).
func isReparse(fi fs.FileInfo) bool {
	if fi == nil {
		return false
	}
	if fi.Mode()&(fs.ModeSymlink|fs.ModeIrregular) != 0 {
		return true
	}
	return hasReparseAttr(fi)
}

// foldPaths is true on Windows, whose filesystem is case-insensitive. It is a variable so tests can
// exercise the Windows branch on any platform.
var foldPaths = runtime.GOOS == "windows"

// samePathPrefix compares two path prefixes, folding case only on Windows.
func samePathPrefix(a, b string) bool {
	if foldPaths {
		return strings.EqualFold(a, b)
	}
	return a == b
}
