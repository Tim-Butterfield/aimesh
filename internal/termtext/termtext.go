// Package termtext turns a CLI's terminal output into the plain text a person would have read on
// screen, so an error a model CLI printed is not buried under the escape codes and redrawn spinner
// frames that preceded it.
package termtext

import (
	"regexp"
	"strings"
	"unicode"
)

// escapes matches ANSI CSI sequences (colours, cursor moves, "hide cursor"), OSC sequences (window
// titles, links) and the remaining two-byte escapes.
var escapes = regexp.MustCompile(`\x1b(?:\[[0-?]*[ -/]*[@-~]|\][^\x07\x1b]*(?:\x07|\x1b\\)|[@-Z\\-_])`)

// Plain returns b as plain text: escape sequences are removed, a carriage return discards what came
// before it on its line (the terminal overwrote it), and lines left holding only spinner glyphs or
// whitespace are dropped.
func Plain(b []byte) string {
	s := escapes.ReplaceAllString(string(b), "")
	var out []string
	for line := range strings.SplitSeq(s, "\n") {
		line = strings.TrimRight(line, "\r")
		if i := strings.LastIndexByte(line, '\r'); i >= 0 {
			line = line[i+1:]
		}
		if !hasText(line) {
			continue
		}
		out = append(out, strings.TrimRightFunc(line, unicode.IsSpace))
	}
	return strings.Join(out, "\n")
}

// hasText reports whether a line holds anything but whitespace and spinner glyphs (Braille patterns
// and the box-drawing and block characters spinners cycle through).
func hasText(line string) bool {
	for _, r := range line {
		switch {
		case unicode.IsSpace(r), r >= 0x2800 && r <= 0x28FF, r >= 0x2500 && r <= 0x259F:
		default:
			return true
		}
	}
	return false
}
