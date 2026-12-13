package workspace

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
)

// --- typed refusals ---

// Reason is the stable machine code for a workspace refusal, suitable for branching and audit
// records.
type Reason string

// Workspace refusal reasons.
const (
	// ReasonRootDenied — the root given to a copy or collection is itself a secret path, such
	// as a `.env` directory, so its whole subtree is secret.
	ReasonRootDenied Reason = "workspace_root_denied"
	// ReasonHardlink — a regular file with more than one link; another of its names may be a
	// secret.
	ReasonHardlink Reason = "workspace_hardlink_denied"
	// ReasonReparse — a symlink/junction/mount point where a regular file was required.
	ReasonReparse Reason = "workspace_reparse_denied"
	// ReasonNotRegular — a device/socket/FIFO (or a directory) where a regular file was
	// required.
	ReasonNotRegular Reason = "workspace_not_regular_file"
	// ReasonStagedUnreadable — a staged file in an isolated copy could not be read; a commit
	// never skips it.
	ReasonStagedUnreadable Reason = "workspace_staged_unreadable"
	// ReasonUnlinkFailed — a required unlink failed: before a copy write, where writing anyway
	// could truncate whatever the existing entry links to, or in a rollback.
	ReasonUnlinkFailed Reason = "workspace_unlink_failed"
	// ReasonPathMismatch — the write guard's canonical path for a destination is not the
	// destination itself under the live root (an intermediate component resolves
	// elsewhere, e.g. a symlinked directory).
	ReasonPathMismatch Reason = "workspace_path_mismatch"
	// ReasonExcludedAncestor — the root given to a copy or collection is, or sits under, a
	// protected path such as `.git` or `.vscode`.
	ReasonExcludedAncestor Reason = "workspace_excluded_ancestor"
	// ReasonExcluded — a path inside the workspace dropped by the exclusion list. It is
	// recorded as a caveat, not a refusal; the run proceeds.
	ReasonExcluded Reason = "workspace_excluded"
	// ReasonRootChanged — the object opened as the os.Root boundary is not the object the
	// containment checks approved; the path was swapped in between.
	ReasonRootChanged Reason = "workspace_root_identity_changed"
	// ReasonDestinationChanged — a live destination is not the object the pre-write check
	// approved (it appeared, vanished, or was replaced in between). A commit fails rather
	// than clobbering something it never inspected.
	ReasonDestinationChanged Reason = "workspace_destination_changed"
	// ReasonStagedUnenumerable — a staged subtree in an isolated copy could not be listed, so
	// its files were never considered.
	ReasonStagedUnenumerable Reason = "workspace_staged_unenumerable"
	// ReasonDestinationContentChanged — a live destination's content no longer matches the
	// caller's pin although its identity is unchanged, as after an in-place save.
	ReasonDestinationContentChanged Reason = "workspace_destination_content_changed"
	// ReasonDestinationUnpinned — a commit with a pin set has a destination that is not in it.
	ReasonDestinationUnpinned Reason = "workspace_destination_unpinned"
	// ReasonStagedFileMissing — a file the copy held when it was made is no longer a file in the
	// copy. A commit never propagates a deletion, and never commits the rest as if nothing were
	// missing.
	ReasonStagedFileMissing Reason = "workspace_staged_file_missing"
	// ReasonStagedWithheld — a staged file the copy could not have shown: a read-denied path, or a
	// file absent from the copy whose live destination exists. Neither is diffed or committed.
	ReasonStagedWithheld Reason = "workspace_staged_withheld"
)

// --- content pins ---
//
// A pin records a live destination's content when the caller decided what to write to it. See
// CommitExpecting.

// ContentAbsent is the pin value for a destination that did not exist when the pin was taken, so
// a file created in between is a mismatch.
const ContentAbsent = "absent"

// ContentPin is the pin format for existing bytes: "sha256:" + lowercase hex.
func ContentPin(b []byte) string {
	sum := sha256.Sum256(b)
	return "sha256:" + hex.EncodeToString(sum[:])
}

// pinKey normalizes a workspace-relative path to the slash form pin maps are keyed by, so a
// caller that spelled its pins with slashes and a walker that produced native separators
// agree on Windows.
func pinKey(rel string) string { return filepath.ToSlash(rel) }

// verifyPinned checks a live destination's content against the caller's pin, immediately
// before the destination is replaced. `existed` and `data` are what the pre-write inspection
// just read (data is nil when the destination was absent).
func verifyPinned(op, rel string, existed bool, data []byte, pins map[string]string) error {
	want, ok := pins[pinKey(rel)]
	if !ok {
		return &Refusal{
			Op: op, Path: rel, Reason: ReasonDestinationUnpinned,
			Rule:   "every destination of a pinned commit must carry a recorded pre-write content digest",
			Detail: "no pin was recorded for this destination",
		}
	}
	got := ContentAbsent
	if existed {
		got = ContentPin(data)
	}
	if got == want {
		return nil
	}
	return &Refusal{
		Op: op, Path: rel, Reason: ReasonDestinationContentChanged,
		Rule:   "a destination's content must still be the content the caller pinned when it decided what to write",
		Detail: fmt.Sprintf("pinned %s, found %s", want, got),
	}
}

// Refusal is the typed containment refusal of this package. It names the rule that
// refused so the message teaches, and carries a machine Reason so a caller can classify
// it without parsing prose.
type Refusal struct {
	Op     string // "copy", "collect", "commit", "edit"
	Path   string // the path as the caller supplied / the workspace-relative path
	Reason Reason
	Rule   string // the rule that matched, when there is one
	Detail string
}

// Error renders the refusal with its reason, rule and detail.
func (r *Refusal) Error() string {
	var sb strings.Builder
	fmt.Fprintf(&sb, "%s refused for %q [%s]", r.Op, r.Path, r.Reason)
	if r.Rule != "" {
		fmt.Fprintf(&sb, ": rule %s", r.Rule)
	}
	if r.Detail != "" {
		sb.WriteString(": " + r.Detail)
	}
	return sb.String()
}

// AsRefusal extracts a *Refusal from an error chain.
func AsRefusal(err error) (*Refusal, bool) {
	if r, ok := errors.AsType[*Refusal](err); ok {
		return r, true
	}
	return nil, false
}

// ReasonOf returns the machine Reason for an error produced by this package, or "".
func ReasonOf(err error) Reason {
	if r, ok := AsRefusal(err); ok {
		return r.Reason
	}
	return ""
}

// --- root-relative filesystem access ---
//
// Every file operation in this package goes through an *os.Root opened once on a root, so a
// component swapped to a symlink between a check and its use cannot be followed out of the root.
//
// os.Root confines traversal inside a boundary but does not choose which boundary is opened: a
// directory swapped for a symlink between the checks and the open would become the boundary.
// openRootBound therefore compares, with os.SameFile, the identity captured before the open with a
// stat of the opened handle.

// The two hooks below are test seams for check-to-use windows that cannot be made atomic, so a test
// can enter each window deterministically. Both are nil outside tests.
//
// testHookBeforeOpenRoot runs between the root identity capture and the open.
var testHookBeforeOpenRoot func(dir string)

// testHookBeforeDestinationVerify runs between a commit destination's inspection/backup and
// the re-verification that precedes its replacement.
var testHookBeforeDestinationVerify func(rel string)

// openRootBound opens dir as an os.Root and requires the opened object to be `want` — the
// object the caller's containment checks approved. A nil want means "no prior check to bind
// to" and the identity is captured here instead (see openRootDir).
func openRootBound(op, dir string, want os.FileInfo) (*os.Root, error) {
	if want == nil {
		fi, err := os.Stat(dir)
		if err != nil {
			return nil, err
		}
		want = fi
	}
	if testHookBeforeOpenRoot != nil {
		testHookBeforeOpenRoot(dir)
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
		return nil, &Refusal{
			Op: op, Path: dir, Reason: ReasonRootChanged,
			Rule:   "the opened root must be the very object the containment checks approved",
			Detail: "the path was replaced between the check and the open",
		}
	}
	return r, nil
}

// openRootDir opens dir as an os.Root, binding the handle to the object the path named at
// capture time (see openRootBound). Callers that performed containment checks on a
// specific object pass it explicitly via openRootBound; this form is for the interior
// roots this package created itself (an isolated copy).
func openRootDir(dir string) (*os.Root, error) {
	return openRootBound("open", dir, nil)
}

// toRootPath converts an OS-native or slash-separated workspace-relative path into the
// form the os.Root methods take.
func toRootPath(rel string) string { return filepath.FromSlash(filepath.ToSlash(rel)) }

// openParent returns a root handle on rel's parent directory and rel's final component. os.Root
// follows a symlink in an intermediate component when its target stays inside the root, so the
// parent is reached one component at a time: each directory is Lstat'ed, refused when it is a
// symlink or reparse point, opened, and bound to the inspected object (os.SameFile), so a component
// swapped for a link in between is refused rather than followed. done closes every handle it opened.
func openParent(r *os.Root, op, rel string) (parent *os.Root, base string, done func(), err error) {
	// The name is cleaned lexically, so a ".." never resolves through a component's link target.
	slash := filepath.ToSlash(filepath.Clean(toRootPath(rel)))
	dir, base := "", slash
	if i := strings.LastIndex(slash, "/"); i >= 0 {
		dir, base = slash[:i], slash[i+1:]
	}
	var opened []*os.Root
	done = func() {
		for _, o := range slices.Backward(opened) {
			o.Close()
		}
	}
	cur := r
	for part := range strings.SplitSeq(dir, "/") {
		if part == "" || part == "." {
			continue
		}
		fi, lerr := cur.Lstat(part)
		if lerr != nil {
			done()
			return nil, "", nil, lerr
		}
		next, oerr := openComponent(cur, op, rel, part, fi)
		if oerr != nil {
			done()
			return nil, "", nil, oerr
		}
		opened = append(opened, next)
		cur = next
	}
	return cur, filepath.FromSlash(base), done, nil
}

// openComponent opens the directory part through cur, refusing a symlink or reparse point and
// requiring the opened handle to be fi, the object that was inspected.
func openComponent(cur *os.Root, op, rel, part string, fi fs.FileInfo) (*os.Root, error) {
	if isReparse(fi) {
		return nil, &Refusal{Op: op, Path: rel, Reason: ReasonReparse,
			Rule: "a symlink/reparse point in a directory component is never followed"}
	}
	next, err := cur.OpenRoot(part)
	if err != nil {
		return nil, err
	}
	got, serr := next.Stat(".")
	if serr != nil || !os.SameFile(fi, got) {
		next.Close()
		return nil, &Refusal{Op: op, Path: rel, Reason: ReasonReparse,
			Rule:   "a directory component must be the object that was inspected",
			Detail: "a directory component was replaced between the check and the open"}
	}
	return next, nil
}

// openParentCreate is openParent for a write: a missing directory component is created, and the
// ones it created are returned as slash paths relative to r, outermost first, so a rolled-back
// commit can remove them. Each component, created or not, is inspected and bound as in openParent.
func openParentCreate(r *os.Root, op, rel string) (parent *os.Root, base string, created []string, done func(), err error) {
	slash := filepath.ToSlash(filepath.Clean(toRootPath(rel)))
	dir, base := "", slash
	if i := strings.LastIndex(slash, "/"); i >= 0 {
		dir, base = slash[:i], slash[i+1:]
	}
	var opened []*os.Root
	done = func() {
		for _, o := range slices.Backward(opened) {
			o.Close()
		}
	}
	cur, path := r, ""
	for part := range strings.SplitSeq(dir, "/") {
		if part == "" || part == "." {
			continue
		}
		if path == "" {
			path = part
		} else {
			path += "/" + part
		}
		fi, lerr := cur.Lstat(part)
		if errors.Is(lerr, fs.ErrNotExist) {
			switch merr := cur.Mkdir(part, 0o755); {
			case merr == nil:
				created = append(created, path)
			case !errors.Is(merr, fs.ErrExist): // created concurrently: not ours to undo
				done()
				return nil, "", created, nil, merr
			}
			fi, lerr = cur.Lstat(part)
		}
		if lerr != nil {
			done()
			return nil, "", created, nil, lerr
		}
		next, oerr := openComponent(cur, op, rel, part, fi)
		if oerr != nil {
			done()
			return nil, "", created, nil, oerr
		}
		opened = append(opened, next)
		cur = next
	}
	return cur, filepath.FromSlash(base), created, done, nil
}

// lstatNoFollow is Lstat of rel through r, with every directory component reached as openParent
// reaches it. A missing component reports fs.ErrNotExist; a linked one is a Refusal.
func lstatNoFollow(r *os.Root, op, rel string) (fs.FileInfo, error) {
	parent, base, done, err := openParent(r, op, rel)
	if err != nil {
		return nil, err
	}
	defer done()
	return parent.Lstat(base)
}

// openRegular opens rel through r for reading and returns the file with the opened descriptor's
// FileInfo, so validation applies to what was opened. It refuses a symlink or reparse point in any
// component (see openParent and O_NOFOLLOW), non-regular files and, when checkLinks is set,
// hardlinked files. checkLinks is off only for the commit backup read, whose bytes go back to the
// same path and are never shown to a model.
//
// A non-regular file is refused before the open, and the open is non-blocking where the platform
// allows it, so a FIFO (present at the check or swapped in after it) cannot block the read.
func openRegular(r *os.Root, op, rel string, checkLinks bool) (*os.File, fs.FileInfo, error) {
	parent, name, done, err := openParent(r, op, rel)
	if err != nil {
		return nil, nil, err
	}
	defer done()
	pre, err := parent.Lstat(name)
	if err != nil {
		return nil, nil, err
	}
	// The Lstat result is refused here with a typed reason rather than the platform's ELOOP, and a
	// FIFO or device is never opened.
	if isReparse(pre) {
		return nil, nil, &Refusal{Op: op, Path: rel, Reason: ReasonReparse, Rule: "symlinks/reparse points are never followed"}
	}
	if !pre.Mode().IsRegular() {
		return nil, nil, &Refusal{Op: op, Path: rel, Reason: ReasonNotRegular, Rule: "only regular files are read"}
	}
	f, err := parent.OpenFile(name, os.O_RDONLY|noFollowFlag|nonBlockFlag, 0)
	if err != nil {
		return nil, nil, err
	}
	fi, err := f.Stat()
	if err != nil {
		f.Close()
		return nil, nil, err
	}
	if isReparse(fi) || !fi.Mode().IsRegular() {
		f.Close()
		reason := ReasonNotRegular
		rule := "only regular files are read"
		if isReparse(fi) {
			reason, rule = ReasonReparse, "symlinks/reparse points are never followed"
		}
		return nil, nil, &Refusal{Op: op, Path: rel, Reason: reason, Rule: rule}
	}
	if checkLinks {
		if n, ok := linkCount(f, fi); ok && n > 1 {
			f.Close()
			return nil, nil, &Refusal{
				Op: op, Path: rel, Reason: ReasonHardlink,
				Rule:   "a regular file with more than one link may name a protected file under another path",
				Detail: fmt.Sprintf("link count %d", n),
			}
		}
	}
	return f, fi, nil
}

// readRegular reads rel through r, applying the openRegular rules.
func readRegular(r *os.Root, op, rel string) ([]byte, error) {
	f, _, err := openRegular(r, op, rel, true)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	return io.ReadAll(f)
}

// readBackup reads rel through r for a rollback snapshot: same no-follow/regular-file
// rules, but the hardlink rule does not apply (the bytes go back to the same path).
func readBackup(r *os.Root, op, rel string) ([]byte, fs.FileMode, error) {
	f, fi, err := openRegular(r, op, rel, false)
	if err != nil {
		return nil, 0, err
	}
	defer f.Close()
	b, err := io.ReadAll(f)
	return b, fi.Mode().Perm(), err
}

// createExclusive creates rel through r for writing, refusing to write through anything
// that already exists (O_EXCL) or through a symlink (O_NOFOLLOW). Callers unlink first.
func createExclusive(r *os.Root, rel string, perm fs.FileMode) (*os.File, error) {
	return r.OpenFile(toRootPath(rel), os.O_WRONLY|os.O_CREATE|os.O_EXCL|noFollowFlag, perm)
}

// mkdirParents creates rel's parent directories through r.
func mkdirParents(r *os.Root, rel string) error {
	dir := filepath.Dir(toRootPath(rel))
	if dir == "." || dir == "" || dir == string(filepath.Separator) {
		return nil
	}
	return r.MkdirAll(dir, 0o755)
}

// removeCreatedDirs undoes the directory creation of openParentCreate, deepest first. It is best
// effort: a directory that is no longer empty holds a file this commit did not create.
func removeCreatedDirs(r *os.Root, created []string) {
	for _, c := range slices.Backward(created) {
		parent, base, done, err := openParent(r, "rollback", c)
		if err != nil {
			continue
		}
		_ = parent.Remove(base)
		done()
	}
}

// verifyDestination re-checks, immediately before a replacement, that the destination is still the
// inspected object (by identity) or, when want is nil, still absent. Identity does not prove the
// bytes are unchanged, so CommitExpecting also compares content with the backup.
func verifyDestination(r *os.Root, op, rel string, want fs.FileInfo) error {
	got, err := lstatNoFollow(r, op, rel)
	if ref, ok := AsRefusal(err); ok {
		return ref
	}
	switch {
	case want == nil && err == nil:
		return &Refusal{
			Op: op, Path: rel, Reason: ReasonDestinationChanged,
			Rule:   "a destination that did not exist at check time must still be absent when it is written",
			Detail: "the destination was created concurrently",
		}
	case want == nil:
		if errors.Is(err, fs.ErrNotExist) {
			return nil
		}
		return &Refusal{
			Op: op, Path: rel, Reason: ReasonDestinationChanged,
			Rule:   "a destination that did not exist at check time must still be absent when it is written",
			Detail: err.Error(),
		}
	case err != nil:
		return &Refusal{
			Op: op, Path: rel, Reason: ReasonDestinationChanged,
			Rule:   "the destination must still be the object that was inspected and backed up",
			Detail: "the destination vanished: " + err.Error(),
		}
	case !os.SameFile(want, got):
		return &Refusal{
			Op: op, Path: rel, Reason: ReasonDestinationChanged,
			Rule:   "the destination must still be the object that was inspected and backed up",
			Detail: "the destination was replaced between the check and the write",
		}
	}
	return nil
}

// removeExisting unlinks rel through r. Any failure other than not-exist is a refusal: if the entry
// survives, the following write could truncate whatever it links to.
func removeExisting(r *os.Root, op, rel string) error {
	err := r.Remove(toRootPath(rel))
	if err == nil || errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	return &Refusal{
		Op: op, Path: rel, Reason: ReasonUnlinkFailed,
		Rule:   "the existing destination must be unlinked before a write",
		Detail: err.Error(),
	}
}

// rollbackRemove undoes the creation of a destination that did not exist before a commit.
// It is more forgiving than removeExisting: the write being undone may have failed before creating
// anything, so nothing at the path is success.
func rollbackRemove(r *os.Root, rel string) error {
	parent, base, done, perr := openParent(r, "rollback", rel)
	if errors.Is(perr, fs.ErrNotExist) {
		return nil // a parent is gone, so nothing is at the path
	}
	if perr != nil {
		return perr
	}
	defer done()
	err := parent.Remove(base)
	if err == nil || errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if _, lerr := parent.Lstat(base); lerr != nil {
		return nil // nothing reachable at that path: the undo is already true
	}
	return &Refusal{
		Op: "rollback", Path: rel, Reason: ReasonUnlinkFailed,
		Rule:   "a rolled-back commit must leave no file it created",
		Detail: err.Error(),
	}
}

// writeThroughRootTracked replaces rel with data. The parent is reached one component at a time
// (openParentCreate), so no intermediate symlink is followed, and the bytes are written to a synced
// temporary file in that parent and renamed over the destination, so a crash leaves the old or the
// new content and an existing entry is replaced, never written through. It returns the parent
// directories it created, outermost first, even on failure, so a rollback can remove them.
func writeThroughRootTracked(r *os.Root, op, rel string, data []byte, perm fs.FileMode) ([]string, error) {
	parent, base, created, done, err := openParentCreate(r, op, rel)
	if err != nil {
		return created, err
	}
	defer done()
	return created, replaceFile(parent, base, data, perm)
}

// tempPrefix starts the name of the temporary file a replacement writes before its rename.
const tempPrefix = ".aimesh-write-"

// replaceFile writes data to a new temporary file in parent, syncs it, and renames it over base.
// The temporary file is removed on any failure.
func replaceFile(parent *os.Root, base string, data []byte, perm fs.FileMode) error {
	var (
		tmp string
		f   *os.File
		err error
	)
	for range 100 {
		var rnd [8]byte
		if _, err = rand.Read(rnd[:]); err != nil {
			return err
		}
		tmp = tempPrefix + hex.EncodeToString(rnd[:])
		f, err = parent.OpenFile(tmp, os.O_WRONLY|os.O_CREATE|os.O_EXCL|noFollowFlag, perm)
		if !errors.Is(err, fs.ErrExist) {
			break
		}
	}
	if err != nil {
		return err
	}
	_, err = f.Write(data)
	if err == nil {
		err = f.Sync()
	}
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err == nil {
		err = parent.Rename(tmp, base)
	}
	if err != nil {
		_ = parent.Remove(tmp)
	}
	return err
}

// writeThroughRoot is writeThroughRootTracked for callers with nothing to roll back.
func writeThroughRoot(r *os.Root, op, rel string, data []byte, perm fs.FileMode) error {
	_, err := writeThroughRootTracked(r, op, rel, data, perm)
	return err
}
