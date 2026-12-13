package remediation

import (
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/Tim-Butterfield/aimesh/internal/review"
)

// propose returns the single marker ProposeIn gives a file with no leading directives, or "".
func propose(t *testing.T, f review.Finding, content string) string {
	t.Helper()
	edits := ProposeIn(f, content)
	switch len(edits) {
	case 0:
		return ""
	case 1:
		return edits[0].Replacement
	}
	t.Fatalf("%s: %d edits", f.File, len(edits))
	return ""
}

// A reviewer-authored title or id with line breaks or control characters must not add lines to the
// file the marker is prepended to.
func TestProposeIn_MarkerIsOneLine(t *testing.T) {
	got := propose(t, review.Finding{
		ID:    "F-1\nrm -rf /",
		Title: "real title\r\ninjected line\x1b[31m more\tend\u2028x",
		File:  "a.go",
	}, "package a\n")
	want := "// reviewmesh[F-1 rm -rf /]: real title injected line [31m more end x\n"
	if got != want {
		t.Errorf("marker = %q, want %q", got, want)
	}
}

// Marker fields are capped.
func TestProposeIn_MarkerFieldsAreCapped(t *testing.T) {
	got := propose(t, review.Finding{ID: "F-1", Title: strings.Repeat("x", 5000), File: "a.go"}, "")
	if n := utf8.RuneCountInString(got); n > maxMarkerField+40 {
		t.Errorf("marker is %d runes, want at most about %d", n, maxMarkerField)
	}
}

// The marker is a comment in the file's own syntax, and a file with none, or an unknown or ambiguous
// type, gets no marker rather than a line that breaks it.
func TestProposeIn_MarkerFollowsTheFileType(t *testing.T) {
	for file, want := range map[string]string{
		"a.go":               "// reviewmesh[F]: t\n",
		"cfg/app.yaml":       "# reviewmesh[F]: t\n",
		"Makefile":           "# reviewmesh[F]: t\n",
		"src/CMakeLists.txt": "# reviewmesh[F]: t\n",
		"q.sql":              "-- reviewmesh[F]: t\n",
		"README.md":          "<!-- reviewmesh[F]: t -->\n",
		"s.css":              "/* reviewmesh[F]: t */\n",
		"script.py":          "# reviewmesh[F]: t\n",
		"package.json":       "",
		"data.csv":           "",
		"no-extension":       "",
		"notes/plan.txt":     "",
		"requirements.txt":   "",
		"solve.m":            "",
	} {
		if got := propose(t, review.Finding{ID: "F", Title: "t", File: file}, "x\n"); got != want {
			t.Errorf("%s: marker = %q, want %q", file, got, want)
		}
	}
}

// A title cannot close a block comment early, put "--" in an XML/HTML comment, or end a line comment
// with a backslash that would continue it onto the next line.
func TestProposeIn_TitleCannotBreakTheComment(t *testing.T) {
	for _, c := range []struct{ file, title, want string }{
		{"a.md", "x --> <script>", "<!-- reviewmesh[F]: x - -> <script> -->\n"},
		{"a.svg", "handle --flag and ---", "<!-- reviewmesh[F]: handle - -flag and - - - -->\n"},
		{"a.css", "x */ y", "/* reviewmesh[F]: x * / y */\n"},
		{"a.c", `path ends C:\`, "// reviewmesh[F]: path ends C:\n"},
		{"Makefile", `trailing \\ \`, "# reviewmesh[F]: trailing\n"},
	} {
		got := propose(t, review.Finding{ID: "F", Title: c.title, File: c.file}, "")
		if got != c.want {
			t.Errorf("%s: marker = %q, want %q", c.file, got, c.want)
		}
		if strings.HasPrefix(got, "<!--") && strings.Contains(strings.TrimSuffix(strings.TrimPrefix(got, "<!--"), "-->\n"), "--") {
			t.Errorf("%s: XML comment body holds \"--\": %q", c.file, got)
		}
	}
}

// The marker goes after the lines that must stay first.
func TestProposeIn_KeepsDirectiveLinesFirst(t *testing.T) {
	cases := []struct{ file, content, anchor, replacement string }{
		{"run.sh", "#!/bin/sh\necho hi\n", "#!/bin/sh\n", "#!/bin/sh\n# reviewmesh[F]: t\n"},
		{"m.py", "#!/usr/bin/env python\n# -*- coding: latin-1 -*-\nx = 1\n",
			"#!/usr/bin/env python\n# -*- coding: latin-1 -*-\n", "#!/usr/bin/env python\n# -*- coding: latin-1 -*-\n# reviewmesh[F]: t\n"},
		{"m.py", "# coding=utf-8\nx = 1\n", "# coding=utf-8\n", "# coding=utf-8\n# reviewmesh[F]: t\n"},
		{"m.py", "# license\n# -*- coding: latin-1 -*-\nx = 1\n",
			"# license\n# -*- coding: latin-1 -*-\n", "# license\n# -*- coding: latin-1 -*-\n# reviewmesh[F]: t\n"},
		{"m.py", "\n# coding: latin-1\n", "\n# coding: latin-1\n", "\n# coding: latin-1\n# reviewmesh[F]: t\n"},
		{"a.xml", `<?xml version="1.0"?>` + "\n<a/>\n", `<?xml version="1.0"?>` + "\n", `<?xml version="1.0"?>` + "\n<!-- reviewmesh[F]: t -->\n"},
		{"bin/tool", "#!/bin/bash", "#!/bin/bash", "#!/bin/bash\n# reviewmesh[F]: t\n"},
		{"bin/tool", "#!/usr/bin/env -S python3.12 -u\n", "#!/usr/bin/env -S python3.12 -u\n", "#!/usr/bin/env -S python3.12 -u\n# reviewmesh[F]: t\n"},
		{"bin/cli", "#!/usr/bin/env node\n", "#!/usr/bin/env node\n", "#!/usr/bin/env node\n// reviewmesh[F]: t\n"},
		{"m.py", "x = 1\n", "", "# reviewmesh[F]: t\n"},
		{"main.js", "#!/usr/bin/env node\n", "#!/usr/bin/env node\n", "#!/usr/bin/env node\n// reviewmesh[F]: t\n"},
		{"s.css", "@charset \"utf-8\";\na{}\n", "@charset \"utf-8\";\n", "@charset \"utf-8\";\n/* reviewmesh[F]: t */\n"},
		{"post.md", "---\ntitle: x\n---\nbody\n", "---\ntitle: x\n---\n", "---\ntitle: x\n---\n<!-- reviewmesh[F]: t -->\n"},
		{"post.md", "+++\ntitle = 1\n+++", "+++\ntitle = 1\n+++", "+++\ntitle = 1\n+++\n<!-- reviewmesh[F]: t -->\n"},
	}
	for _, c := range cases {
		edits := ProposeIn(review.Finding{ID: "F", Title: "t", File: c.file}, c.content)
		if len(edits) != 1 || edits[0].Anchor != c.anchor || edits[0].Replacement != c.replacement || edits[0].Occurrence != 1 {
			t.Errorf("%s %q: edits = %+v, want anchor %q replacement %q", c.file, c.content, edits, c.anchor, c.replacement)
		}
	}
}

// No marker where none can go safely.
func TestProposeIn_NoSafePlaceNoMarker(t *testing.T) {
	for _, c := range []struct{ file, content string }{
		{"x.json", "{}"},
		{"notes", "plain\n"},
		{"bin/tool", "#!/usr/bin/env php\n<?php echo 1;\n"},
		{"bin/tool", "#!/usr/bin/env\n"},
		{"post.md", "---\ntitle: never closed\n"},
		{"", "x\n"},
	} {
		if edits := ProposeIn(review.Finding{ID: "F", Title: "t", File: c.file}, c.content); edits != nil {
			t.Errorf("%q %q got a marker: %+v", c.file, c.content, edits)
		}
	}
}
