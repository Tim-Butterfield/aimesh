package runview

import (
	"regexp"
	"strings"

	"github.com/Tim-Butterfield/aimesh/internal/fault"

	"github.com/Tim-Butterfield/aimesh/internal/explore/pipeline"
)

// Surface results are likely to reach a model provider's logs, so the strings ACP and MCP compose from
// errors and adapter reasons pass through RedactPaths, and the per-seat views below are shared so both
// surfaces report the same facts.

var (
	// pathRE matches an absolute or home-relative path (POSIX or Windows) as a token. A following word
	// that continues with a separator ("My Project/bin") is taken as part of the path, so a space in a
	// directory name does not leak the tail.
	pathRE = regexp.MustCompile(`(^|[\s"'(\[=:,])((?:[A-Za-z]:[\\/]|~[\\/]|[\\/])[^\s"'\)\],;]{2,}(?: [^\s"'\)\],;\\/]+[\\/][^\s"'\)\],;]*)*)`)
	// quotedPathRE matches a quoted path, which may contain spaces.
	quotedPathRE = regexp.MustCompile(`"(?:[A-Za-z]:[\\/]|~[\\/]|[\\/])[^"\n]*"|'(?:[A-Za-z]:[\\/]|~[\\/]|[\\/])[^'\n]*'`)
	// urlRE matches a URL, which is not a path except under the file scheme.
	urlRE = regexp.MustCompile(`[A-Za-z][A-Za-z0-9+.\-]*://[^\s"'<>]*`)
)

// RedactPaths replaces every filesystem path in s, including a file:// URL, with <path>. Other URLs are
// kept.
func RedactPaths(s string) string {
	var b strings.Builder
	last := 0
	for _, loc := range urlRE.FindAllStringIndex(s, -1) {
		b.WriteString(redactGap(s[last:loc[0]]))
		if u := s[loc[0]:loc[1]]; strings.HasPrefix(strings.ToLower(u), "file://") {
			b.WriteString("<path>")
		} else {
			b.WriteString(u)
		}
		last = loc[1]
	}
	b.WriteString(redactGap(s[last:]))
	return b.String()
}

// redactGap redacts the paths in a span of s that holds no URL.
func redactGap(s string) string {
	s = quotedPathRE.ReplaceAllStringFunc(s, func(q string) string { return q[:1] + "<path>" + q[len(q)-1:] })
	return pathRE.ReplaceAllString(s, "$1<path>")
}

// MaxDetailBytes bounds one detail string after SanitizeDetail.
const MaxDetailBytes = 400

// SanitizeDetail redacts the paths in a detail string and bounds its length.
func SanitizeDetail(s string) string {
	s = RedactPaths(s)
	if len(s) > MaxDetailBytes {
		s = s[:MaxDetailBytes] + "…"
	}
	return s
}

// ReasonCode returns err's reason code, or "unclassified" when there is none, so a surface always has a
// non-empty code to branch on.
func ReasonCode(err error) string {
	if r := fault.ReasonOf(err); r != "" {
		return r
	}
	return "unclassified"
}

// CaveatMaps returns IdentityCaveats as maps, with round and phase when set. The slice is never nil; empty
// means every seat was verified.
func CaveatMaps(out pipeline.Result) []map[string]any {
	caveats := IdentityCaveats(out)
	res := make([]map[string]any, 0, len(caveats))
	for _, c := range caveats {
		m := map[string]any{"role": c.Role, "identityStatus": c.Status}
		for k, v := range map[string]string{
			"adapter": c.Adapter, "model": c.Model, "effort": c.Effort, "phase": c.Phase,
			"identityEvidence": c.Evidence, "caveat": c.Caveat,
		} {
			if v != "" {
				m[k] = v
			}
		}
		if c.Round != 0 {
			m["round"] = c.Round
		}
		res = append(res, m)
	}
	return res
}

// DroppedSeats returns the explorers the run dropped, each with its path-redacted reason. The slice is
// never nil.
func DroppedSeats(out pipeline.Result) []map[string]any {
	dropped := make([]map[string]any, 0, len(out.Dropped))
	for _, d := range out.Dropped {
		dropped = append(dropped, map[string]any{
			"adapter": d.Explorer.Adapter, "model": d.Explorer.Model, "effort": d.Explorer.Effort,
			"reason": RedactPaths(d.Reason),
		})
	}
	return dropped
}
