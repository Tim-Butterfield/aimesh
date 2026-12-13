package run

// Scope selection narrows which files reviewers are shown. The primitive is a set of files, produced
// by any combination of baselines:
//
//	explicit paths / globs      any tree
//	changed since a timestamp   any tree          (modification time)
//	changed since a VCS ref     a git repository only
//
// Plain folders therefore get the same capability as repositories. Scope never narrows containment or
// reaches outside the workspace root, and a selector that matches nothing is refused rather than
// falling back to the whole tree.

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/Tim-Butterfield/aimesh/internal/fault"
	"github.com/Tim-Butterfield/aimesh/internal/localstate"
	"github.com/Tim-Butterfield/aimesh/internal/workspace"

	"github.com/Tim-Butterfield/aimesh/internal/gitenv"
)

// Reason codes for scope selection.
const (
	// ReasonScopeEmpty — the selector matched no file. It is refused: falling back to the whole tree
	// would review everything at full cost.
	ReasonScopeEmpty = "scope_selected_nothing"
	// ReasonScopeUnavailable — a baseline this tree cannot answer, such as a VCS ref in a plain folder.
	ReasonScopeUnavailable = "scope_baseline_unavailable"
	// ReasonScopeInvalid — the selector itself is malformed (an unparseable duration, a path that
	// escapes the root).
	ReasonScopeInvalid = "scope_invalid"
)

// vcsScopeTimeout bounds the diff call. A status that hangs must not hang the review.
const vcsScopeTimeout = 30 * time.Second

// Scope is how a run narrows what it reviews. The zero value reviews everything.
type Scope struct {
	// Paths are workspace-relative paths or globs, as the operator gave them. A directory selects
	// everything under it; `**` is not special beyond what path.Match does, so a glob that means to
	// cross directories should name the directory.
	Paths []string
	// ChangedSince selects files modified since a time: a Go duration ("2h") or an RFC3339 stamp. It
	// works in any tree.
	ChangedSince string
	// VCSRef selects files changed against a version-control baseline: "diff" (working tree vs HEAD),
	// "staged" (index vs HEAD), or any ref or commit (working tree vs that ref). "diff" and a ref also
	// select untracked files that are not ignored, since a new file is a change to the working tree;
	// "staged" does not, because an untracked file is not in the index. It is refused outside a
	// repository.
	VCSRef string
}

// Empty reports whether this scope narrows anything.
func (s Scope) Empty() bool {
	return len(s.Paths) == 0 && strings.TrimSpace(s.ChangedSince) == "" && strings.TrimSpace(s.VCSRef) == ""
}

// Resolve returns the workspace-relative paths this run may show a reviewer: the union of every
// baseline given, leaving out what the workspace overrides exclude. It returns nil for an empty scope
// and refuses a selector that matches nothing.
func (s Scope) Resolve(ctx context.Context, root string, exclusions workspace.Overrides) (map[string]bool, error) {
	return s.ResolveAt(ctx, root, time.Now(), exclusions)
}

// ResolveAt is Resolve with a duration window measured back from now, so a run resolves its scope on
// the same clock it records.
func (s Scope) ResolveAt(ctx context.Context, root string, now time.Time, exclusions workspace.Overrides) (map[string]bool, error) {
	if s.Empty() {
		return nil, nil // nil means no narrowing; an empty map would mean show nothing
	}
	out := map[string]bool{}
	if len(s.Paths) > 0 {
		matched, err := matchPaths(root, s.Paths, exclusions)
		if err != nil {
			return nil, err
		}
		for p := range matched {
			out[p] = true
		}
	}
	if since := strings.TrimSpace(s.ChangedSince); since != "" {
		cutoff, err := parseSince(since, now)
		if err != nil {
			return nil, err
		}
		matched, err := modifiedSince(root, cutoff, exclusions)
		if err != nil {
			return nil, err
		}
		for p := range matched {
			out[p] = true
		}
	}
	if ref := strings.TrimSpace(s.VCSRef); ref != "" {
		matched, err := changedAgainstVCS(ctx, root, ref, exclusions)
		if err != nil {
			return nil, err
		}
		for p := range matched {
			out[p] = true
		}
	}
	if len(out) == 0 {
		return nil, fault.New(fault.Usage, fmt.Sprintf(
			"the scope you asked for selected NO files in %s. Nothing was reviewed and nothing was spent — a run that fell back to the whole tree here would review everything at full cost while you believed you had narrowed it. Check the paths, the time window, or the ref",
			root)).WithHalt("A").WithReason(ReasonScopeEmpty)
	}
	return out, nil
}

// matchPaths resolves explicit paths and globs against the root; a directory selects everything
// beneath it.
func matchPaths(root string, patterns []string, exclusions workspace.Overrides) (map[string]bool, error) {
	all, err := walkRelative(root, exclusions)
	if err != nil {
		return nil, err
	}
	out := map[string]bool{}
	for _, raw := range patterns {
		pat := strings.TrimSpace(filepath.ToSlash(raw))
		if pat == "" {
			continue
		}
		if !workspace.SafeRel(strings.TrimSuffix(pat, "/")) && !strings.ContainsAny(pat, "*?[") {
			return nil, fault.New(fault.Usage, fmt.Sprintf(
				"scope path %q is not a relative path inside the workspace", raw)).
				WithHalt("A").WithReason(ReasonScopeInvalid)
		}
		// A malformed glob is refused: dropping it would review less than was asked while the other
		// selectors keep the scope non-empty.
		if strings.ContainsAny(pat, "*?[") {
			if _, merr := path.Match(pat, ""); merr != nil {
				return nil, fault.New(fault.Usage, fmt.Sprintf(
					"scope glob %q is malformed (%v)", raw, merr)).
					WithHalt("A").WithReason(ReasonScopeInvalid)
			}
		}
		hit := false
		for _, rel := range all {
			if rel == pat || strings.HasPrefix(rel, strings.TrimSuffix(pat, "/")+"/") {
				out[rel], hit = true, true
				continue
			}
			if ok, _ := path.Match(pat, rel); ok {
				out[rel], hit = true, true
			}
		}
		// A path or glob that matches nothing is refused for the same reason: another selector keeping
		// the scope non-empty would hide that this one reviewed nothing.
		if !hit {
			return nil, fault.New(fault.Usage, fmt.Sprintf(
				"scope path %q selected NO files in %s. Nothing was reviewed and nothing was spent — check the path",
				raw, root)).WithHalt("A").WithReason(ReasonScopeEmpty)
		}
	}
	return out, nil
}

// walkRelative lists every regular file under root as a slash-separated relative path, skipping the
// paths the run's workspace overrides keep out of a review.
func walkRelative(root string, exclusions workspace.Overrides) ([]string, error) {
	var out []string
	err := filepath.WalkDir(root, func(p string, d os.DirEntry, err error) error {
		if err != nil {
			return nil // an unreadable subtree is the collector's caveat to report, not scope's
		}
		if d.IsDir() {
			return nil
		}
		rel, rerr := filepath.Rel(root, p)
		if rerr != nil {
			return nil
		}
		rel = filepath.ToSlash(rel)
		if exclusions.Excluded(rel) {
			return nil
		}
		out = append(out, rel)
		return nil
	})
	sort.Strings(out)
	return out, err
}

// parseSince accepts a Go duration ("2h", "90m"), measured back from now, or an RFC3339 timestamp.
func parseSince(s string, now time.Time) (time.Time, error) {
	if d, err := time.ParseDuration(s); err == nil {
		if d <= 0 {
			return time.Time{}, fault.New(fault.Usage,
				"a scope window must be positive — \""+s+"\" selects nothing").
				WithHalt("A").WithReason(ReasonScopeInvalid)
		}
		return now.Add(-d), nil
	}
	if t, err := time.Parse(time.RFC3339, s); err == nil {
		return t, nil
	}
	return time.Time{}, fault.New(fault.Usage, fmt.Sprintf(
		"scope window %q is neither a duration (\"2h\", \"90m\") nor an RFC3339 timestamp", s)).
		WithHalt("A").WithReason(ReasonScopeInvalid)
}

// modifiedSince selects files modified at or after the cutoff. It works without version control; a
// touched but unchanged file is also selected, which errs toward reviewing more.
func modifiedSince(root string, cutoff time.Time, exclusions workspace.Overrides) (map[string]bool, error) {
	all, err := walkRelative(root, exclusions)
	if err != nil {
		return nil, err
	}
	out := map[string]bool{}
	for _, rel := range all {
		fi, serr := os.Stat(filepath.Join(root, filepath.FromSlash(rel)))
		if serr != nil {
			continue
		}
		if !fi.ModTime().Before(cutoff) {
			out[rel] = true
		}
	}
	return out, nil
}

// changedAgainstVCS selects files changed against a version-control baseline. A tree without version
// control is refused, with a message naming the baselines that do work there.
func changedAgainstVCS(ctx context.Context, root, ref string, exclusions workspace.Overrides) (map[string]bool, error) {
	repo, ok := localstate.FindRoot(root)
	if !ok {
		return nil, fault.New(fault.Usage, fmt.Sprintf(
			"a version-control baseline (%q) was requested for %s, which is not inside a repository. Use --path or --changed-since instead — both work in any directory, which is the point: not all usage is repo-focused",
			ref, root)).WithHalt("A").WithReason(ReasonScopeUnavailable)
	}
	// The baseline is resolved with git; a Mercurial repository (the only other root FindRoot
	// recognizes) is refused by name rather than with git's own failure.
	if _, err := os.Stat(filepath.Join(repo, ".git")); err != nil {
		return nil, fault.New(fault.Usage, fmt.Sprintf(
			"a version-control baseline (%q) was requested for %s, whose repository at %s is a Mercurial repository; this baseline needs git. Use --path or --changed-since instead",
			ref, root, repo)).WithHalt("A").WithReason(ReasonScopeUnavailable)
	}
	// A ref that begins with "-" would be parsed by git as an option.
	if strings.HasPrefix(ref, "-") {
		return nil, fault.New(fault.Usage, fmt.Sprintf(
			"the version-control baseline %q is not a ref: it begins with \"-\"", ref)).
			WithHalt("A").WithReason(ReasonScopeInvalid)
	}
	cctx, cancel := context.WithTimeout(ctx, vcsScopeTimeout)
	defer cancel()

	// --relative limits the diff to root and prints paths relative to it, so a workspace below the
	// repository top matches its own files; -z keeps unusual names unquoted.
	// The trailing "--" ends the revisions, so a ref that is not a revision but names a file is an
	// error rather than a pathspec that would quietly diff something else.
	args := []string{"diff", "--name-only", "--relative", "-z"}
	untracked := true
	switch ref {
	case "diff":
		args = append(args, "HEAD")
	case "staged":
		args = append(args, "--cached")
		untracked = false
	default:
		args = append(args, ref)
	}
	args = append(args, "--")
	git := func(args ...string) ([]byte, error) {
		c := exec.CommandContext(cctx, "git", args...)
		c.Dir, c.Env = root, gitenv.Clean()
		return c.Output()
	}
	unresolved := func(err error) error {
		return fault.Wrap(fault.Usage, fmt.Sprintf(
			"the version-control baseline %q could not be resolved in %s", ref, root), err).
			WithHalt("A").WithReason(ReasonScopeUnavailable)
	}
	body, err := git(args...)
	if err != nil {
		return nil, unresolved(err)
	}
	// A new file is a change to the working tree that git diff never lists. ls-files prints paths
	// relative to, and limited to, the directory it runs in, like --relative above.
	if untracked {
		others, oerr := git("ls-files", "--others", "--exclude-standard", "-z", "--")
		if oerr != nil {
			return nil, unresolved(oerr)
		}
		body = append(append(body, 0), others...)
	}
	out := map[string]bool{}
	for name := range strings.SplitSeq(string(body), "\x00") {
		rel := filepath.ToSlash(name)
		if rel == "" || exclusions.Excluded(rel) {
			continue
		}
		// A file the diff names but the tree no longer has (a deletion) is not reviewable, and
		// selecting it would make the scope look larger than what a reviewer was shown.
		if _, serr := os.Stat(filepath.Join(root, filepath.FromSlash(rel))); serr != nil {
			continue
		}
		out[rel] = true
	}
	return out, nil
}

// refuseScopeNothingShown refuses a selection made only of files the collector would withhold or
// omit, because every seat would then be invoked with no file to review. A tree that cannot be
// previewed is left to the reviewer pass, which reports the cause.
func refuseScopeNothingShown(root string, waivers []string, exclusions workspace.Overrides, selected map[string]bool) error {
	if selected == nil {
		return nil
	}
	p, err := workspace.PreviewPayloadWith(root, waivers, exclusions)
	if err != nil {
		return nil
	}
	for _, f := range p.Files {
		if selected[f.Path] {
			return nil
		}
	}
	return fault.New(fault.Usage, fmt.Sprintf(
		"the scope you asked for selected %d file(s) in %s, and containment would show a reviewer NONE of them (each is withheld or not collected). Nothing was reviewed and nothing was spent. Check the run's withheld list with a dry run, or select files a reviewer can be shown",
		len(selected), root)).WithHalt("A").WithReason(ReasonScopeEmpty)
}

// scopedSnippets keeps only the snippets a resolved scope selected; a nil selection keeps all.
func scopedSnippets(snippets []workspace.Snippet, selected map[string]bool) []workspace.Snippet {
	if selected == nil {
		return snippets
	}
	out := make([]workspace.Snippet, 0, len(selected))
	for _, s := range snippets {
		if selected[s.Path] {
			out = append(out, s)
		}
	}
	return out
}

// scopedPayload narrows a payload preview to the files a resolved scope selected, so a dry run prices
// what reviewers would be shown; a nil selection keeps everything.
func scopedPayload(p workspace.Payload, selected map[string]bool) workspace.Payload {
	if selected == nil {
		return p
	}
	out := workspace.Payload{Withheld: p.Withheld}
	for _, f := range p.Files {
		if selected[f.Path] {
			out.Files = append(out.Files, f)
			out.TotalBytes += f.Bytes
		}
	}
	return out
}

// ScopeSummary describes what a selector did, for the run record and every surface.
type ScopeSummary struct {
	// Selected is how many files the scope admitted.
	Selected int `json:"selected"`
	// Available is how many the tree holds, so the ratio is visible rather than inferred.
	Available int `json:"available"`
	// Paths, ChangedSince and VCSRef echo the selector as given.
	Paths        []string `json:"paths,omitempty"`
	ChangedSince string   `json:"changedSince,omitempty"`
	VCSRef       string   `json:"vcsRef,omitempty"`
	// Files is the selected set, sorted. It is what the selector admitted from the live tree, so a file
	// that containment later withheld from the copy or the prompt is still listed here; those are
	// recorded on the run's withheld list.
	Files []string `json:"files"`
	// Note states that the review covers only the selected files.
	Note string `json:"note"`
}

// ScopeNote is the fixed Note sentence.
const ScopeNote = "This review was NARROWED: reviewers were shown only the files selected here (any later withheld are listed as withheld). It says nothing whatever about the rest of the tree — a finding's absence elsewhere means nobody looked, not that there is nothing there. Containment is unchanged: the copy still holds what it always did, and scope only decides what was shown."

// summarizeScope builds the record, or returns nil when nothing narrowed the run.
func summarizeScope(s Scope, selected map[string]bool, available int) *ScopeSummary {
	if selected == nil {
		return nil
	}
	files := make([]string, 0, len(selected))
	for f := range selected {
		files = append(files, f)
	}
	sort.Strings(files)
	return &ScopeSummary{
		Selected: len(files), Available: available,
		Paths: s.Paths, ChangedSince: s.ChangedSince, VCSRef: s.VCSRef,
		Files: files, Note: ScopeNote,
	}
}
