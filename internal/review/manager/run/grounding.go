package run

// Citation grounding checks, without executing anything, whether each finding points at something
// real: the cited file exists under the reviewed root, the cited lines exist, and a named identifier
// appears in the file (a plain substring match, so it is language-agnostic). It never checks that the
// code does what the finding says.
//
// Grounding is only a label. It never invalidates, drops or reorders a finding or changes its
// severity or state, because a reviewer that cited the wrong file may still have found a real defect.
// It reads only files the run showed its reviewers, so it always runs; a citation of any other file is
// labelled without reading it.

import (
	"errors"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"

	"github.com/Tim-Butterfield/aimesh/internal/review"
	"github.com/Tim-Butterfield/aimesh/internal/review/access/rootfile"
	"github.com/Tim-Butterfield/aimesh/internal/review/engine/adjudication"
)

// maxGroundedFileBytes bounds a file this pass reads; a larger file is reported unreadable.
const maxGroundedFileBytes = 4 << 20

// symbolPattern matches a single identifier-shaped token. Wordier locations are left unchecked rather
// than risking a false symbol_absent on a correct finding.
var symbolPattern = regexp.MustCompile(`^[\p{L}_$][\p{L}\p{N}_$.:<>\-]{0,127}$`)

// lineRefPattern extracts the integers from a location, so forms such as 42, 42-58, L42 and 42:10 all
// yield line numbers.
var lineRefPattern = regexp.MustCompile(`\d+`)

// lineLocationPattern matches a location that is only a line reference (42, L42, L42-L58, 42:10,
// line 42), which is checked as lines even where it is also identifier-shaped.
var lineLocationPattern = regexp.MustCompile(`^(?:(?i:l|line)\s*)?\d+(?:\s*[-–:,]\s*(?:(?i:l|line)\s*)?\d+)*$`)

// lineFragmentPattern matches an explicit line reference inside wordier text (`line 42`, `lines
// 10-20`, `L42`), which is checked as lines. Other digits in prose (`HTTP 404`) are not line numbers.
var lineFragmentPattern = regexp.MustCompile(`(?:^|[^\p{L}\p{N}_$])(?:(?i:lines?)\s*|L)(\d+)(?:\s*[-–]\s*(?:(?i:lines?)\s*|L)?(\d+))?(?:[^\p{L}\p{N}_$]|$)`)

// columnPattern matches the column of a line:column reference (the `:10` of `42:10`), which is not a
// line number.
var columnPattern = regexp.MustCompile(`(\d)\s*:\s*\d+`)

// symbolLinePattern matches `symbol:42` (optionally `symbol:42:10`): a named identifier and the line
// it is on, each checked on its own.
var symbolLinePattern = regexp.MustCompile(`^([\p{L}_$][\p{L}\p{N}_$.<>\-]{0,127}):(\d+)(?::\d+)?$`)

// Grounding statuses.
const (
	// GroundedOK — the cited file exists and the location, if checked, resolved.
	GroundedOK = "grounded"
	// GroundedNoCitation — the finding names no file, which is not a failure.
	GroundedNoCitation = "no_citation"
	// GroundedFileMissing — the cited path is not under the reviewed root.
	GroundedFileMissing = "file_missing"
	// GroundedLineOutOfRange — the file exists and is shorter than the line the finding cites.
	GroundedLineOutOfRange = "line_out_of_range"
	// GroundedSymbolAbsent — the file exists and the named identifier does not appear anywhere in it.
	GroundedSymbolAbsent = "symbol_absent"
	// GroundedLocationUnchecked — the file exists, but the location is not a line reference or a
	// single symbol, so it was not checked.
	GroundedLocationUnchecked = "location_unchecked"
	// GroundedUnreadable — the path could not be read (a directory, a permission error, or past the
	// size bound); distinct from file_missing.
	GroundedUnreadable = "unreadable"
)

// GroundingNote is the fixed sentence carried on every summary.
const GroundingNote = "Grounding checks only that a finding points at something real: the file exists, the cited lines exist, the named symbol appears. It does NOT check that the code there does what the finding says. A grounded finding may still be wrong, and an ungrounded one may still be right — nothing here drops, downgrades or reorders a finding."

// groundFindings labels each finding in the final adjudication with its citation grounding and returns
// the run-level tally. It writes only Decision.Grounding, and stops at the shorter of Findings and
// Decisions rather than panicking on a mismatch. A non-nil shown limits reading to the files the run
// showed its reviewers; nil reads any cited file under the root.
func groundFindings(workspaceRoot string, adj *adjudication.Result, shown map[string]bool) *review.GroundingSummary {
	root := strings.TrimSpace(workspaceRoot)
	if root == "" {
		// With no workspace there is nothing to check against.
		return nil
	}
	rep := &review.GroundingSummary{Root: root, ByStatus: map[string]int{}, Note: GroundingNote}
	// Each distinct file is read once.
	files := map[string]*groundedFile{}
	for i := range adj.Findings {
		if i >= len(adj.Decisions) {
			break
		}
		g := groundOne(root, adj.Findings[i], files, shown)
		adj.Decisions[i].Grounding = &g
		rep.ByStatus[g.Status]++
		switch g.Status {
		case GroundedNoCitation:
			rep.NoCitation++
		case GroundedOK, GroundedLocationUnchecked:
			rep.Checked++
			rep.Grounded++
		default:
			rep.Checked++
			rep.Unresolved++
		}
	}
	return rep
}

// groundedFile is one file read once: its contents' line count and whether it could be read at all.
type groundedFile struct {
	lines int
	body  string
	err   bool
}

// groundOne evaluates a single finding's citation.
func groundOne(root string, f review.Finding, cache map[string]*groundedFile, shown map[string]bool) review.CitationGrounding {
	file := strings.TrimSpace(f.File)
	loc := strings.TrimSpace(f.Location)
	if file == "" {
		return review.CitationGrounding{
			Status: GroundedNoCitation,
			Detail: "the finding names no file, so there is no citation to resolve",
		}
	}
	g := review.CitationGrounding{File: file, Location: loc}
	// A file the reviewers were not shown is not read: its contents, size or existence would otherwise
	// be disclosed through the label.
	if shown != nil && !shown[filepath.ToSlash(file)] {
		g.Status = GroundedUnreadable
		g.Detail = "the cited file was not among the files shown to the reviewers, so it was not read"
		return g
	}
	gf, ok := cache[file]
	if !ok {
		gf = readForGrounding(root, file)
		cache[file] = gf
	}
	switch {
	case gf.err:
		g.Status = GroundedUnreadable
		g.Detail = "the path could not be read in the reviewed tree — it may be a directory, unreadable, or past the size this check will load"
		return g
	case gf.lines < 0:
		g.Status = GroundedFileMissing
		g.Detail = "no such file under the reviewed root"
		return g
	}
	g.LineCount = gf.lines
	if loc == "" {
		g.Status = GroundedOK
		g.Detail = "the cited file exists; the finding names no location within it"
		return g
	}
	// `symbol:42` names an identifier and its line; both must hold. A prefix that is the cited file's
	// own name (`main.go:42`) is not a symbol, so only the line is checked.
	if m := symbolLinePattern.FindStringSubmatch(loc); m != nil && !lineLocationPattern.MatchString(loc) {
		sym := m[1]
		line, _ := strconv.Atoi(m[2])
		if line > gf.lines {
			g.Status = GroundedLineOutOfRange
			g.Detail = "the cited line " + m[2] + " is past the end of the file, which has " + strconv.Itoa(gf.lines) + " line(s)"
			return g
		}
		if sym != filepath.Base(filepath.FromSlash(file)) && !strings.Contains(gf.body, sym) {
			g.Status = GroundedSymbolAbsent
			g.Detail = "the named symbol does not appear anywhere in the cited file"
			return g
		}
		g.Status = GroundedOK
		g.Detail = "the cited file exists, contains the named symbol and is long enough to contain the cited line"
		return g
	}
	// A location that is only a line reference (`L42`, `42-58`) is checked as lines, and so is an
	// explicit `line 42` fragment inside prose; any other digit is not a line number.
	if lines := lineReference(loc); len(lines) > 0 {
		high := lines[len(lines)-1]
		if high > gf.lines {
			g.Status = GroundedLineOutOfRange
			g.Detail = "the cited line " + strconv.Itoa(high) + " is past the end of the file, which has " + strconv.Itoa(gf.lines) + " line(s)"
			return g
		}
		g.Status = GroundedOK
		g.Detail = "the cited file exists and is long enough to contain the cited line(s)"
		return g
	}
	if looksLikeSymbol(loc) {
		if !strings.Contains(gf.body, loc) {
			g.Status = GroundedSymbolAbsent
			g.Detail = "the named symbol does not appear anywhere in the cited file"
			return g
		}
		g.Status = GroundedOK
		g.Detail = "the cited file exists and contains the named symbol"
		return g
	}
	g.Status = GroundedLocationUnchecked
	g.Detail = "the cited file exists; the location is not a line reference or a single symbol, so it was not checked"
	return g
}

// readForGrounding reads one file through rootfile. A missing or escaping path yields lines -1, which
// is distinct from an unreadable file.
func readForGrounding(root, rel string) *groundedFile {
	b, err := rootfile.ReadUnderLimit(root, rel, maxGroundedFileBytes)
	if errors.Is(err, rootfile.ErrTooLarge) {
		return &groundedFile{err: true}
	}
	if err != nil {
		// Missing and escaping paths both mean the citation names no file in this tree.
		return &groundedFile{lines: -1}
	}
	body := string(b)
	// A trailing newline ends the last line rather than starting another; an empty file is one line.
	lines := strings.Count(body, "\n")
	if body == "" || !strings.HasSuffix(body, "\n") {
		lines++
	}
	return &groundedFile{lines: lines, body: body}
}

// lineReference returns the line numbers a location cites, in order: every number of a location that
// is only a line reference, or the numbers of the first explicit line fragment in a wordier one. It
// returns nil when the location cites no line.
func lineReference(loc string) []int {
	if lineLocationPattern.MatchString(loc) {
		return lineNumbers(loc)
	}
	if looksLikeSymbol(loc) {
		return nil
	}
	m := lineFragmentPattern.FindStringSubmatch(loc)
	if m == nil {
		return nil
	}
	return lineNumbers(m[1] + " " + m[2])
}

// lineNumbers pulls the line numbers out of a location, in order; the column of a line:column
// reference is dropped.
func lineNumbers(loc string) []int {
	var out []int
	for _, m := range lineRefPattern.FindAllString(columnPattern.ReplaceAllString(loc, "$1"), 8) {
		n, err := strconv.Atoi(m)
		if err == nil && n > 0 {
			out = append(out, n)
		}
	}
	sort.Ints(out)
	return out
}

// looksLikeSymbol reports whether the location is one identifier-shaped token (see symbolPattern).
func looksLikeSymbol(loc string) bool {
	return symbolPattern.MatchString(loc)
}

// GroundingRows returns a run's grounding labels in finding order. Every surface builds from it, so
// they describe a run identically.
func GroundingRows(out review.RunOutcome) []review.CitationGrounding {
	var rows []review.CitationGrounding
	for _, d := range out.Decisions {
		if d.Grounding != nil {
			rows = append(rows, *d.Grounding)
		}
	}
	return rows
}
