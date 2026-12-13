package acp

// This file judges the paths an agent-surface call names beside its workspace and roots: authority
// documents and file-scope selectors. The MCP server uses the same functions, so both agent surfaces
// refuse the same paths with the same reason codes.

import (
	"fmt"
	"path/filepath"
	"strings"

	"github.com/Tim-Butterfield/aimesh/internal/fault"
	"github.com/Tim-Butterfield/aimesh/internal/review"
	"github.com/Tim-Butterfield/aimesh/internal/review/manager/run"
	"github.com/Tim-Butterfield/aimesh/internal/scope"
)

// CheckAuthorityPaths refuses an authority document whose path is not absolute, before anything is read.
// An agent surface shares no working directory with its caller, so a relative path would resolve against
// the server's own directory. The path is judged as sent, untrimmed, because that is the string the read
// would use. The CLI resolves typed paths against its working directory and does not call this.
func CheckAuthorityPaths(docs []review.AuthorityDoc) error {
	for _, d := range docs {
		if d.Path == "" || filepath.IsAbs(d.Path) {
			continue
		}
		return fault.New(fault.Usage, fmt.Sprintf(
			"authority document %q has the relative path %q; every path a call declares must be absolute, because this server does not share a working directory with its caller",
			d.Name, d.Path)).WithReason(ReasonCallPathRelative)
	}
	return nil
}

// FileScope builds the run.Scope for a call's file-scope selectors: paths, changedSince and changedVs, the
// agent-surface spellings of the CLI's --path, --changed-since and --changed-vs.
//
// Paths are workspace-relative, as on the CLI, and resolve against the call's absolute workspace. An
// absolute path is refused with run.ReasonScopeInvalid. Each path is then judged by trust, the call's
// resolver: a plain path as written, a glob by the directory prefix before its first wildcard. A path
// outside the declared roots or on the read denylist is a containment refusal (M6) carrying the
// resolver's reason. owned marks a workspace this process materialized from inline content, which lies
// in no declared root, so its paths are judged against that directory alone.
//
// Everything else (window and ref syntax, a repository for changedVs, untracked files, a selector that
// matches nothing) is the run layer's run.Scope, the same code the CLI reaches.
func FileScope(paths []string, changedSince, changedVs, workspace string, trust *scope.Resolver, owned bool) (run.Scope, error) {
	sc := run.Scope{Paths: paths, ChangedSince: strings.TrimSpace(changedSince), VCSRef: strings.TrimSpace(changedVs)}
	if paths != nil && len(paths) == 0 {
		// The CLI cannot send an empty list. On the wire it would narrow nothing and review the whole tree,
		// so it is refused as a selector that selects nothing.
		return run.Scope{}, fault.New(fault.Usage,
			"`paths` is present and empty; an empty selector selects no file, it does not mean the whole workspace. Omit `paths` to review everything, or name workspace-relative paths").
			WithReason(run.ReasonScopeEmpty)
	}
	if len(paths) == 0 {
		return sc, nil
	}
	judge := trust
	if owned {
		r, err := scope.New(workspace)
		if err != nil || r == nil {
			return run.Scope{}, fault.Wrap(fault.Containment, "the materialized workspace cannot be resolved", err).
				WithHalt("M6").WithReason(string(scope.ReasonUnresolvable))
		}
		judge = r
	}
	for _, raw := range paths {
		p := strings.TrimSpace(raw)
		if p == "" {
			continue
		}
		if filepath.IsAbs(p) || filepath.VolumeName(p) != "" {
			return run.Scope{}, fault.New(fault.Usage, fmt.Sprintf(
				"scope path %q is absolute; scope paths are relative to the call's workspace, as the CLI's --path is", raw)).
				WithReason(run.ReasonScopeInvalid)
		}
		fixed := fixedPrefix(p)
		if fixed == "" {
			continue // a glob from the workspace top: the run layer matches only files inside the workspace
		}
		if _, err := judge.ResolveRead(filepath.Join(workspace, filepath.FromSlash(fixed))); err != nil {
			return run.Scope{}, fault.Wrap(fault.Containment, fmt.Sprintf("scope path %q is refused", raw), err).
				WithHalt("M6").WithReason(string(scope.ReasonOf(err)))
		}
	}
	return sc, nil
}

// fixedPrefix returns the components of a slash-separated path before the first one holding a glob
// wildcard: the whole path when it has none.
func fixedPrefix(p string) string {
	parts := strings.Split(filepath.ToSlash(p), "/")
	for i, part := range parts {
		if strings.ContainsAny(part, "*?[") {
			return strings.Join(parts[:i], "/")
		}
	}
	return strings.Join(parts, "/")
}
