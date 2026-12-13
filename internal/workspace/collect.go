package workspace

import (
	"bytes"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sort"

	"github.com/Tim-Butterfield/aimesh/internal/scope"
)

// Snippet is one whole workspace file gathered for a prompt. Files are never clipped and collection
// has no file-count cap, because a truncated set still looks complete; only containment rules
// exclude files.
type Snippet struct {
	Path    string // workspace-relative (slash-normalized by the caller as needed)
	Content string
}

// CollectSnippetsWithCaveats gathers every file from root (an isolated copy), sorted by
// workspace-relative path. It refuses a root that is or sits inside a protected path, and skips
// excluded and read-denied paths, symlinks, reparse points and binary files. No file is clipped.
// The caveats list paths withheld for a containment reason other than a read denial: noteworthy
// exclusions, symlinks and reparse points, non-regular files and hardlinked files. o is the run's
// workspace overrides; collection from a copy passes the copy's (Handle.Exclusions).
//
// Every read goes through an os.Root bound by identity to the checked root, so neither a swapped
// component nor a swapped root can redirect a read (see openRootBound).
func CollectSnippetsWithCaveats(root string, o Overrides) ([]Snippet, []Caveat, error) {
	var out []Snippet
	caveats, err := collectUnder("collect", root, nil, o, func(rel string, b []byte) {
		out = append(out, Snippet{Path: filepath.ToSlash(rel), Content: string(b)})
	})
	if err != nil {
		return nil, nil, err
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Path < out[j].Path })
	return out, caveats, nil
}

// collectUnder applies every rule about what a workspace may contribute to a prompt and passes each
// admitted file's bytes to keep, in walk order. CollectSnippetsWithCaveats keeps the content and
// PreviewPayloadWith keeps only the length, so both share one implementation of the rules.
//
// waivers are the operator's protected-path waivers, which may lift only the protected-ancestor rule
// for the root (see rootRefusal). Collection from a copy passes none; PreviewPayloadWith passes the
// run's because it walks the live tree. o decides what is excluded (Overrides.Excluded).
func collectUnder(op, root string, waivers []string, o Overrides, keep func(rel string, b []byte)) ([]Caveat, error) {
	// The root is judged first: a secret directory given as the root is itself the secret, and a
	// root inside a protected directory would bypass the component rules.
	if ref := rootRefusal(op, root, waivers); ref != nil {
		return nil, ref
	}
	// Lstat, not Stat: a collection root that is a symlink is refused rather than followed.
	wantRoot, err := os.Lstat(root)
	if err != nil {
		return nil, err
	}
	if isReparse(wantRoot) {
		return nil, &Refusal{
			Op: op, Path: root, Reason: ReasonReparse,
			Rule: "a collection root that is a symlink/reparse point is never followed",
		}
	}
	r, err := openRootBound(op, root, wantRoot)
	if err != nil {
		return nil, err
	}
	defer r.Close()

	var caveats []Caveat
	walkErr := fs.WalkDir(r.FS(), ".", func(p string, d fs.DirEntry, err error) error {
		// An unlistable directory is an error, as it is for the copy: silently dropping its
		// subtree would describe a run that cannot happen.
		if err != nil {
			return fmt.Errorf("enumerate %q: %w", filepath.FromSlash(p), err)
		}
		if p == "." {
			return nil
		}
		rel := filepath.FromSlash(p)
		if o.Excluded(rel) {
			// A reportable exclusion is recorded once and its subtree skipped.
			if c, ok := o.exclusionCaveat(rel, d.IsDir()); ok {
				caveats = append(caveats, c)
			}
			if d.IsDir() {
				return fs.SkipDir
			}
			return nil
		}
		// Read-denied files never reach a prompt. The copy already skips them; this also covers a
		// caller collecting from a directory it assembled. They are not recorded as caveats,
		// because the caller may be a model and the list would reveal where credentials live.
		if scope.DeniedRead(rel) != "" {
			if d.IsDir() {
				return fs.SkipDir
			}
			return nil
		}
		// The reparse check precedes the directory check so a junction, which reports
		// IsDir, is never descended into.
		fi, lerr := r.Lstat(toRootPath(rel))
		if lerr != nil {
			return nil
		}
		// A symlink, reparse point or non-regular file is withheld and recorded, as the copy
		// records it.
		if isReparse(fi) {
			caveats = append(caveats, withheldCaveat(rel, fi))
			if d.IsDir() {
				return fs.SkipDir
			}
			return nil // never follow symlinks/reparse points
		}
		if fi.IsDir() {
			return nil
		}
		if !fi.Mode().IsRegular() {
			caveats = append(caveats, withheldCaveat(rel, fi))
			return nil
		}
		b, rerr := readRegular(r, op, rel)
		if rerr != nil {
			// A hardlinked file may be a second name for a secret, so it is withheld and
			// recorded rather than collected; failing the whole collection would be an
			// availability hole.
			if ReasonOf(rerr) == ReasonHardlink {
				caveats = append(caveats, caveatFor(rel, rerr))
				return nil
			}
			// Any other refusal is a containment fact the caller must see, and any other read
			// error fails the collection as it fails the copy.
			if _, isRefusal := AsRefusal(rerr); isRefusal {
				return rerr
			}
			if errors.Is(rerr, fs.ErrNotExist) {
				return nil // vanished between listing and read: nothing to collect
			}
			return fmt.Errorf("read %q: %w", rel, rerr)
		}
		if bytes.IndexByte(b, 0) >= 0 {
			return nil // binary files are skipped
		}
		keep(rel, b)
		return nil
	})
	if walkErr != nil {
		return nil, walkErr
	}
	sort.Slice(caveats, func(i, j int) bool { return caveats[i].Path < caveats[j].Path })
	return caveats, nil
}
