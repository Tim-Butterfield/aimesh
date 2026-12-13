package workspace

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"

	"github.com/Tim-Butterfield/aimesh/internal/scope"
)

// Overrides adjusts a workspace's exclusions for one run. Include re-includes paths excluded only
// because a component is a generic build or dependency directory name (genericExcludedDirs); Exclude
// adds exclusions. Both hold workspace-relative paths. The zero value applies the default exclusions.
//
// Overrides.Excluded is the one exclusion predicate: the prompt, the containment copy, write-back,
// scope selection and inline workspaces all consult it with the run's overrides.
type Overrides struct {
	Include []string `json:"include,omitempty"`
	Exclude []string `json:"exclude,omitempty"`
}

// Empty reports whether o changes nothing.
func (o Overrides) Empty() bool { return len(o.Include) == 0 && len(o.Exclude) == 0 }

// Equal reports whether o and p hold the same entries, ignoring order and spelling differences that
// normalization removes. Both should be normalized first.
func (o Overrides) Equal(p Overrides) bool {
	return slices.Equal(sortedKeys(o.Include), sortedKeys(p.Include)) &&
		slices.Equal(sortedKeys(o.Exclude), sortedKeys(p.Exclude))
}

func sortedKeys(entries []string) []string {
	out := make([]string, 0, len(entries))
	for _, e := range entries {
		out = append(out, strings.Join(relParts(e), "/"))
	}
	slices.Sort(out)
	return slices.Compact(out)
}

// genericExcludedDirs are the build and dependency directory names among defaultExcludedDirs. They
// protect nothing, so workspace.include may re-include a path excluded only by one of them; every
// other excluded name stays excluded.
var genericExcludedDirs = map[string]struct{}{
	"tmp":          {},
	"node_modules": {},
	"vendor":       {},
	"dist":         {},
	"build":        {},
	"coverage":     {},
	".cache":       {},
}

// exclusion is why a path is excluded.
type exclusion int

const (
	notExcluded exclusion = iota
	excludedProtected
	excludedByUser
	excludedGeneric
)

// Excluded reports whether a workspace-relative path is kept out of a review: a component names a
// protected directory or file (VCS, agent and IDE configuration, this tool's state), the path is at
// or under an Exclude entry, or a component is a generic build or dependency name and the path is
// neither at or under an Include entry nor an ancestor directory of one. File names are matched per
// component, so a directory named `.mcp.json` cannot expose its children.
func (o Overrides) Excluded(rel string) bool { return o.classify(relParts(rel)) != notExcluded }

// classify judges a path's normalized components. Protected names win over everything, and a user
// exclusion over a generic one.
func (o Overrides) classify(parts []string) exclusion {
	generic := false
	for _, p := range parts {
		if _, ok := genericExcludedDirs[p]; ok {
			generic = true
			continue
		}
		if _, ok := defaultExcludedDirs[p]; ok {
			return excludedProtected
		}
		if _, ok := defaultExcludedFiles[p]; ok {
			return excludedProtected
		}
	}
	for _, e := range o.Exclude {
		if hasPrefixParts(parts, relParts(e)) {
			return excludedByUser
		}
	}
	if generic && !o.reincludes(parts) {
		return excludedGeneric
	}
	return notExcluded
}

// reincludes reports whether an Include entry covers parts: parts is at or under the entry (its
// subtree), or is a directory on the way to it, which must be traversed to reach it.
func (o Overrides) reincludes(parts []string) bool {
	for _, in := range o.Include {
		ip := relParts(in)
		if hasPrefixParts(parts, ip) || hasPrefixParts(ip, parts) {
			return true
		}
	}
	return false
}

// relParts splits a workspace-relative path into normalized components (see normalizeName), dropping
// empty, "." and ".." components.
func relParts(rel string) []string {
	var out []string
	for part := range strings.SplitSeq(filepath.ToSlash(rel), "/") {
		if part == "" || part == "." || part == ".." {
			continue
		}
		out = append(out, normalizeName(part))
	}
	return out
}

func hasPrefixParts(parts, prefix []string) bool {
	return len(prefix) > 0 && len(parts) >= len(prefix) && slices.Equal(parts[:len(prefix)], prefix)
}

// exclusionCaveat returns the caveat recorded for an excluded entry, if it is one worth reporting:
// client configuration (see noteworthyExclusion), and a directory below the workspace root excluded
// only by its own generic name, which names the setting that brings it back. A top-level generic
// directory and a user exclusion are silent.
func (o Overrides) exclusionCaveat(rel string, isDir bool) (Caveat, bool) {
	if noteworthyExclusion(rel) {
		return Caveat{
			Path: filepath.ToSlash(rel), Reason: ReasonExcluded,
			Rule: excludedRule(rel), Detail: excludedDetail(isDir),
		}, true
	}
	parts := relParts(rel)
	if !isDir || len(parts) < 2 || o.classify(parts) != excludedGeneric {
		return Caveat{}, false
	}
	name := parts[len(parts)-1]
	if _, ok := genericExcludedDirs[name]; !ok {
		return Caveat{}, false
	}
	slashed := filepath.ToSlash(rel)
	return Caveat{
		Path: slashed, Reason: ReasonExcluded, Rule: name + "/**",
		Detail: fmt.Sprintf("excluded from review by its generic build or dependency directory name: this directory and everything under it was not shown to any reviewer. To review it, add %q to %s", slashed, IncludeSetting),
	}, true
}

// IncludeSetting names the configuration key that re-includes a generic-name exclusion, as the
// caveat for one names it. MCP and ACP take the same list as workspaceOverrides.include.
const IncludeSetting = "workspace.include (workspaceOverrides.include on MCP and ACP)"

// Reason codes for a refused workspace override. Every surface refuses with the same code.
const (
	// ReasonOverridePathInvalid — an entry is empty, the workspace root itself, absolute, or escapes
	// the workspace.
	ReasonOverridePathInvalid = "workspace_override_path_invalid"
	// ReasonIncludeProtected — an include entry names or lies inside a path that is never re-included:
	// `.git`, this tool's state directory, agent or IDE configuration, an excluded file name, or a
	// read-denied (secret) path.
	ReasonIncludeProtected = "workspace_include_protected"
	// ReasonOverridePathMissing — an entry names nothing under the workspace.
	ReasonOverridePathMissing = "workspace_override_path_missing"
)

// OverrideError is a refused override entry.
type OverrideError struct {
	Key    string // "include" or "exclude"
	Path   string // the entry as given
	Reason string // one of the Reason* override codes
	Rule   string // the rule it broke
}

func (e *OverrideError) Error() string {
	return fmt.Sprintf("workspace.%s entry %q is refused (%s): %s", e.Key, e.Path, e.Reason, e.Rule)
}

// AsOverrideError returns the *OverrideError in err's chain, if any.
func AsOverrideError(err error) (*OverrideError, bool) {
	return errors.AsType[*OverrideError](err)
}

// NormalizeOverrides checks every entry's form and returns the overrides cleaned, slash-separated,
// sorted and without duplicates. It does not consult the filesystem; ValidateOverrides also requires
// each entry to exist under the workspace. An include entry is refused when any of its components is
// a protected name or the path is read-denied, because only generic build and dependency exclusions
// can be lifted.
func NormalizeOverrides(o Overrides) (Overrides, error) {
	include, err := normalizeEntries("include", o.Include, true)
	if err != nil {
		return Overrides{}, err
	}
	exclude, err := normalizeEntries("exclude", o.Exclude, false)
	if err != nil {
		return Overrides{}, err
	}
	return Overrides{Include: include, Exclude: exclude}, nil
}

func normalizeEntries(key string, entries []string, include bool) ([]string, error) {
	if entries == nil {
		return nil, nil
	}
	out := make([]string, 0, len(entries))
	seen := map[string]bool{}
	for _, raw := range entries {
		refuse := func(reason, rule string) error {
			return &OverrideError{Key: key, Path: raw, Reason: reason, Rule: rule}
		}
		p := strings.TrimSpace(raw)
		if p == "" || !safeRel(p) {
			return nil, refuse(ReasonOverridePathInvalid,
				"an entry must be a non-empty path relative to the workspace root that stays inside it")
		}
		clean := path.Clean(filepath.ToSlash(p))
		if clean == "." {
			return nil, refuse(ReasonOverridePathInvalid,
				"an entry must name a file or directory below the workspace root, not the root itself")
		}
		if include {
			if rule := protectedIncludeRule(clean); rule != "" {
				return nil, refuse(ReasonIncludeProtected, rule)
			}
		}
		k := strings.Join(relParts(clean), "/")
		if seen[k] {
			continue
		}
		seen[k] = true
		out = append(out, clean)
	}
	slices.Sort(out)
	return out, nil
}

// protectedIncludeRule returns why an include entry may not be re-included, or "".
func protectedIncludeRule(rel string) string {
	for _, p := range relParts(rel) {
		if _, ok := genericExcludedDirs[p]; ok {
			continue
		}
		if _, ok := defaultExcludedDirs[p]; ok {
			return fmt.Sprintf("only generic build and dependency directories (%s) can be re-included; %q is never re-included", genericNames(), p)
		}
		if _, ok := defaultExcludedFiles[p]; ok {
			return fmt.Sprintf("only generic build and dependency directories (%s) can be re-included; the file name %q is never re-included", genericNames(), p)
		}
	}
	if rule := scope.DeniedRead(rel); rule != "" {
		return "a read-denied path is never shown to a reviewer (rule " + rule + ")"
	}
	return ""
}

func genericNames() string {
	names := make([]string, 0, len(genericExcludedDirs))
	for n := range genericExcludedDirs {
		names = append(names, n)
	}
	slices.Sort(names)
	return strings.Join(names, ", ")
}

// ValidateOverrides is NormalizeOverrides plus the requirement that every entry exist under root, the
// workspace being reviewed, so a mistyped path is refused rather than silently matching nothing.
func ValidateOverrides(root string, o Overrides) (Overrides, error) {
	n, err := NormalizeOverrides(o)
	if err != nil {
		return Overrides{}, err
	}
	check := func(key string, entries []string) error {
		for _, e := range entries {
			_, serr := os.Lstat(filepath.Join(root, filepath.FromSlash(e)))
			if serr == nil {
				continue
			}
			rule := "the entry names nothing under the workspace " + root
			if !errors.Is(serr, fs.ErrNotExist) {
				rule += " (" + serr.Error() + ")"
			}
			return &OverrideError{Key: key, Path: e, Reason: ReasonOverridePathMissing, Rule: rule}
		}
		return nil
	}
	if err := check("include", n.Include); err != nil {
		return Overrides{}, err
	}
	if err := check("exclude", n.Exclude); err != nil {
		return Overrides{}, err
	}
	return n, nil
}
