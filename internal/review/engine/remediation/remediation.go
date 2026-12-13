// Package remediation is the deterministic remediation fallback: it turns an accepted finding into a
// review-marker edit without I/O. The Manager first attempts a model-driven fix (remediationprompt
// and schema.ParseRemediationResult) when a real author_remediator lane is configured, and uses the
// marker when there is none or its call yields no usable answer. A model that answers and declines
// gets no marker: nothing is written for that finding.
//
// The marker is a comment in the file's own syntax, placed after any leading lines that must stay
// first. A file type with no comment syntax (JSON), an unknown one, or a file whose header has no safe
// place for a marker gets none, so the fallback never breaks the file it marks.
package remediation

import (
	"fmt"
	"path"
	"path/filepath"
	"regexp"
	"strings"
	"unicode"

	"github.com/Tim-Butterfield/aimesh/internal/review"
)

// maxMarkerField bounds each reviewer-authored field in a marker, in runes.
const maxMarkerField = 200

// comment is a comment syntax: the text before and after the marker. frontMatter marks a type whose
// file can open with a front-matter block that must stay first.
type comment struct {
	open, close string
	frontMatter bool
}

var (
	slashes  = comment{open: "// "}
	hashes   = comment{open: "# "}
	dashes   = comment{open: "-- "}
	cblock   = comment{open: "/* ", close: " */"}
	markup   = comment{open: "<!-- ", close: " -->"}
	markdown = comment{open: "<!-- ", close: " -->", frontMatter: true}
)

// byExt maps a lowercased extension to its comment syntax. An extension shared by languages with
// different comment syntaxes (.m, .txt) is left out.
var byExt = map[string]comment{
	".go": slashes, ".c": slashes, ".h": slashes, ".cc": slashes, ".cpp": slashes, ".cxx": slashes,
	".hpp": slashes, ".hh": slashes, ".mm": slashes, ".java": slashes, ".js": slashes,
	".jsx": slashes, ".mjs": slashes, ".cjs": slashes, ".ts": slashes, ".tsx": slashes, ".cs": slashes,
	".swift": slashes, ".kt": slashes, ".kts": slashes, ".scala": slashes, ".rs": slashes,
	".dart": slashes, ".groovy": slashes, ".gradle": slashes, ".proto": slashes, ".zig": slashes,
	".sol":  slashes,
	".yaml": hashes, ".yml": hashes, ".toml": hashes, ".tf": hashes, ".hcl": hashes,
	".cmake": hashes, ".mk": hashes, ".r": hashes, ".ps1": hashes,
	".py": hashes, ".pyw": hashes, ".sh": hashes, ".bash": hashes, ".zsh": hashes, ".ksh": hashes,
	".rb": hashes, ".pl": hashes, ".pm": hashes,
	".sql": dashes, ".lua": dashes, ".hs": dashes,
	".css": cblock,
	".md":  markdown, ".markdown": markdown, ".html": markup, ".htm": markup,
	".xml": markup, ".svg": markup,
}

// byName maps a lowercased base name to its comment syntax. It is consulted before byExt.
var byName = map[string]comment{
	"makefile": hashes, "dockerfile": hashes, "gemfile": hashes, "rakefile": hashes, "cmakelists.txt": hashes,
}

// byInterpreter maps a shebang interpreter's name, without a version suffix, to its comment syntax.
// It names the syntax of an extensionless script; an interpreter not listed gets no marker.
var byInterpreter = map[string]comment{
	"sh": hashes, "bash": hashes, "zsh": hashes, "ksh": hashes, "mksh": hashes, "dash": hashes,
	"ash": hashes, "fish": hashes, "python": hashes, "pypy": hashes, "ruby": hashes, "perl": hashes,
	"rscript": hashes,
	"node":    slashes, "deno": slashes, "bun": slashes,
	"lua": dashes,
}

var (
	// pythonEncoding is a PEP 263 encoding declaration, honoured only on line 1 or 2.
	pythonEncoding = regexp.MustCompile(`^[ \t\f]*#.*?coding[:=]`)
	// commentOrBlank is a line that leaves a line-2 encoding declaration in force.
	commentOrBlank = regexp.MustCompile(`^[ \t\f]*(#.*)?\r?\n$`)
)

// ProposeIn returns the marker edit for an accepted finding in a file with the given content, or nil:
// no file, no known comment syntax, or no safe place for the marker. Leading lines that must stay
// first (a shebang, an XML declaration, a CSS @charset, a Python encoding line, a Markdown front-matter
// block) keep their place and the marker follows them. A file with no extension takes its syntax from
// its shebang's interpreter.
func ProposeIn(f review.Finding, content string) []review.Edit {
	c, ok := syntaxOf(f.File)
	if !ok && f.File != "" && filepath.Ext(f.File) == "" {
		c, ok = shebangSyntax(content)
	}
	if !ok {
		return nil
	}
	head, ok := directiveLines(content, c)
	if !ok {
		return nil
	}
	if head == "" {
		return []review.Edit{{File: f.File, Anchor: "", Replacement: marker(f, c), Occurrence: 1}} // empty anchor = prepend
	}
	sep := ""
	if !strings.HasSuffix(head, "\n") {
		sep = "\n"
	}
	return []review.Edit{{File: f.File, Anchor: head, Replacement: head + sep + marker(f, c), Occurrence: 1}}
}

func syntaxOf(file string) (comment, bool) {
	if file == "" {
		return comment{}, false
	}
	base := strings.ToLower(filepath.Base(file))
	if c, ok := byName[base]; ok {
		return c, true
	}
	c, ok := byExt[filepath.Ext(base)]
	return c, ok
}

// shebangSyntax returns the comment syntax of the interpreter content's shebang names, looking through
// `env` and its options.
func shebangSyntax(content string) (comment, bool) {
	line, _, _ := strings.Cut(content, "\n")
	rest, ok := strings.CutPrefix(line, "#!")
	if !ok {
		return comment{}, false
	}
	fields := strings.Fields(rest)
	if len(fields) > 0 && path.Base(fields[0]) == "env" {
		fields = fields[1:]
		for len(fields) > 0 && (strings.HasPrefix(fields[0], "-") || strings.Contains(fields[0], "=")) {
			fields = fields[1:]
		}
	}
	if len(fields) == 0 {
		return comment{}, false
	}
	name := strings.ToLower(strings.TrimRight(path.Base(fields[0]), "0123456789."))
	c, ok := byInterpreter[name]
	return c, ok
}

// directiveLines returns the leading lines of content that must stay first, "" when there are none,
// and false when there is no safe place for a marker (an unclosed front-matter block).
func directiveLines(content string, c comment) (string, bool) {
	lines := strings.SplitAfter(content, "\n")
	first := strings.TrimRight(lines[0], "\r\n")
	if c.frontMatter && (first == "---" || first == "+++") {
		for i := 1; i < len(lines); i++ {
			if strings.TrimRight(lines[i], "\r\n") == first {
				return strings.Join(lines[:i+1], ""), true
			}
		}
		return "", false
	}
	n := 0
	if strings.HasPrefix(first, "#!") || strings.HasPrefix(first, "<?xml") || strings.HasPrefix(first, `@charset "`) {
		n = 1
	}
	if c == hashes && n < len(lines) {
		switch {
		case pythonEncoding.MatchString(lines[n]):
			n++
		case n == 0 && len(lines) > 1 && commentOrBlank.MatchString(lines[0]) && pythonEncoding.MatchString(lines[1]):
			n = 2
		}
	}
	return strings.Join(lines[:n], ""), true
}

// marker is the one-line review marker. The finding's id and title are reviewer-authored, so each is
// collapsed to one line of printable text and capped, and cannot end its comment early or extend it:
// a block comment cannot be closed, an XML/HTML comment holds no "--", and a line comment does not end
// in a backslash, which continues it onto the next line in C, C++ and make.
func marker(f review.Finding, c comment) string {
	text := fmt.Sprintf("reviewmesh[%s]: %s", markerField(f.ID), markerField(f.Title))
	switch c.close {
	case "":
		text = strings.TrimRight(text, `\ `)
	case cblock.close:
		text = strings.ReplaceAll(text, "*/", "* /")
	case markup.close:
		text = separateDashes(text)
	}
	return c.open + text + c.close + "\n"
}

// separateDashes puts a space between every two adjacent hyphens, so no "--" remains.
func separateDashes(s string) string {
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		if s[i] == '-' && i > 0 && s[i-1] == '-' {
			b.WriteByte(' ')
		}
		b.WriteByte(s[i])
	}
	return b.String()
}

// markerField collapses every run of whitespace and control characters to one space, trims the
// result and caps it at maxMarkerField runes.
func markerField(s string) string {
	var b strings.Builder
	space := false
	n := 0
	for _, r := range s {
		if unicode.IsSpace(r) || unicode.IsControl(r) || r == ' ' || r == ' ' {
			space = true
			continue
		}
		if !unicode.IsPrint(r) {
			continue
		}
		if space && b.Len() > 0 {
			if n >= maxMarkerField {
				break
			}
			b.WriteByte(' ')
			n++
		}
		space = false
		if n >= maxMarkerField {
			break
		}
		b.WriteRune(r)
		n++
	}
	return b.String()
}
