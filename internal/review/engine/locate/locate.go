// Package locate gives findings a host-computed location anchor, so reports of one place agree on an
// identity even when the models labelled it differently.
//
// A model's location is free text: "7-9", "lines 7-9", "Mean", "Stats.Mean (lines 7-9)". Resolve
// turns it into a line span: a line number or range is read directly, and a declared name is found
// in the file content the run showed the models. Groups then puts every resolved finding of one file
// into the group of any span it overlaps, and the group's first line becomes the anchor of each
// member. A location that cannot be resolved keeps its own text as its identity, unless an earlier
// finding in the same file has the same location text or the same title, whose identity it takes.
package locate

import (
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"

	"github.com/Tim-Butterfield/aimesh/internal/review"
	"github.com/Tim-Butterfield/aimesh/internal/review/schema"
)

// MaxSpan is the longest span that takes part in grouping. A longer one (a whole file, a large type)
// would overlap and merge every finding inside it, so it is treated as unresolved.
const MaxSpan = 80

// Span is an inclusive, 1-based line range.
type Span struct{ Start, End int }

func (s Span) overlaps(o Span) bool { return s.Start <= o.End && o.Start <= s.End }

// A line reference must end at a delimiter, so the digits of a name such as "L2Cache" are not read
// as line 2.
const lineEnd = `(?:$|[^a-z0-9_])`

var (
	leadingRange = regexp.MustCompile(`^(?:lines?\s*|l)?(\d+)(?:\s*(?:-|–|—|\.\.|to)\s*(?:lines?\s*|l)?(\d+))?` + lineEnd)
	innerRange   = regexp.MustCompile(`\b(?:lines?\s*|l)(\d+)(?:\s*(?:-|–|—|\.\.|to)\s*(?:l)?(\d+))?` + lineEnd)
	// symbolOnly is a location that is just a name: an optional declaration keyword, one identifier
	// (dotted for a member), and an optional "()". Prose ("Mean call in Max") is not, because it may
	// describe a place other than the declaration of a name it mentions.
	symbolOnly   = regexp.MustCompile(`^(?:(?:func|function|def|method|class|type|struct|fn)\s+)?([A-Za-z_][A-Za-z0-9_]*(?:\.[A-Za-z_][A-Za-z0-9_]*)*)\s*(?:\(\s*\))?$`)
	declKeywords = `(?:func|def|class|function|fn|sub|struct|interface|enum|trait|type|impl|module|procedure)`
	declModifier = `(?:(?:export|pub(?:\([^)]*\))?|public|private|protected|internal|static|async|final|abstract|override|virtual|default)\s+)*`
	// anyDecl ends a declared span. Variable and constant declarations end one too, though a name is
	// never looked up through them.
	anyDecl = regexp.MustCompile(`^(\s*)` + declModifier + `(?:` + declKeywords + `|var|const|let)\s`)
)

// Resolve turns a model-authored location into a line span. content is the file's text as the run
// showed it; it is needed only for a location given as a name. ok is false when the location names
// no line, is prose rather than a name, names something that is not declared exactly once, or spans
// more than MaxSpan lines.
func Resolve(location, content string) (Span, bool) {
	loc := strings.TrimSpace(location)
	if loc == "" {
		return Span{}, false
	}
	lower := strings.ToLower(loc)
	if m := leadingRange.FindStringSubmatch(lower); m != nil {
		return spanOf(m[1], m[2])
	}
	if m := innerRange.FindStringSubmatch(lower); m != nil {
		return spanOf(m[1], m[2])
	}
	m := symbolOnly.FindStringSubmatch(loc)
	if m == nil || content == "" {
		return Span{}, false
	}
	name := m[1][strings.LastIndexByte(m[1], '.')+1:]
	if s, ok := declaredSpan(strings.Split(content, "\n"), name); ok {
		return bounded(s)
	}
	return Span{}, false
}

func spanOf(a, b string) (Span, bool) {
	start, err := strconv.Atoi(a)
	if err != nil || start < 1 {
		return Span{}, false
	}
	end := start
	if b != "" {
		if e, err := strconv.Atoi(b); err == nil && e >= start {
			end = e
		}
	}
	return bounded(Span{start, end})
}

func bounded(s Span) (Span, bool) {
	if s.End-s.Start+1 > MaxSpan {
		return Span{}, false
	}
	return s, true
}

// declaredSpan finds the one line that declares name and returns the span from it to the line before
// the next declaration at the same or a shallower indent, without trailing blank lines. A name declared
// more than once (an overloaded or repeated name) is ambiguous and resolves to nothing.
func declaredSpan(lines []string, name string) (Span, bool) {
	decl := regexp.MustCompile(`^(\s*)` + declModifier + declKeywords + `\s+(?:\([^)]*\)\s*)?` + regexp.QuoteMeta(name) + `\b`)
	at, indent := -1, 0
	for i, l := range lines {
		if m := decl.FindStringSubmatch(l); m != nil {
			if at >= 0 {
				return Span{}, false
			}
			at, indent = i, len(m[1])
		}
	}
	if at < 0 {
		return Span{}, false
	}
	end := len(lines) - 1
	for i := at + 1; i < len(lines); i++ {
		if m := anyDecl.FindStringSubmatch(lines[i]); m != nil && len(m[1]) <= indent {
			end = i - 1
			break
		}
	}
	for end > at && strings.TrimSpace(lines[end]) == "" {
		end--
	}
	return Span{at + 1, end + 1}, true
}

type group struct {
	anchor string
	span   Span
}

// Groups assigns anchors for one review cycle, in which every pass reads the same tree. It holds the
// content of each file the cycle showed a model and the groups formed so far, so a later lane's
// finding joins the group of the panel finding it overlaps. Content may be added concurrently;
// Assign must be called from one goroutine at a time.
type Groups struct {
	content *contentStore
	byFile  map[string][]*group
	// seeds are groups carried from an earlier cycle, added at the next Assign; see Seed.
	seeds []seed
	// known maps a file's normalized titles ("t:" keys) and unresolved location keys ("l:" keys) to
	// the identity the first finding with that title or location took, so a finding whose location
	// does not resolve still joins the finding it restates.
	known map[string]map[string]string
}

type seed struct {
	file, anchor, location string
	span                   Span // the earlier group's span; zero when unknown
}

type contentStore struct {
	mu sync.Mutex
	m  map[string]string
}

// NewGroups returns an empty set of groups.
func NewGroups() *Groups {
	return &Groups{content: &contentStore{m: map[string]string{}}, byFile: map[string][]*group{}, known: map[string]map[string]string{}}
}

// learn records the identity that key (a "t:" title or "l:" location key) maps to in file, unless the
// key is already mapped. An empty key (a finding with no title) is never recorded.
func (g *Groups) learn(file, key, id string) {
	if key == "" {
		return
	}
	m := g.known[file]
	if m == nil {
		m = map[string]string{}
		g.known[file] = m
	}
	if _, ok := m[key]; !ok {
		m[key] = id
	}
}

func (g *Groups) lookup(file, key string) (string, bool) {
	if key == "" {
		return "", false
	}
	id, ok := g.known[file][key]
	return id, ok
}

func titleKey(f *review.Finding) string {
	if t := schema.NormalizeTitle(f.Title); t != "" {
		return "t:" + t
	}
	return ""
}

// locKey is the key of the finding's own location text, ignoring any anchor.
func locKey(f review.Finding) string {
	f.Anchor = ""
	return "l:" + schema.LocationKey(f)
}

// AddContent records a file's text as a model was shown it. The first text recorded for a path wins.
func (g *Groups) AddContent(path, text string) {
	if g == nil {
		return
	}
	g.content.mu.Lock()
	defer g.content.mu.Unlock()
	if _, ok := g.content.m[path]; !ok {
		g.content.m[path] = text
	}
}

func (g *Groups) text(path string) string {
	g.content.mu.Lock()
	defer g.content.mu.Unlock()
	return g.content.m[path]
}

// Seat returns new, empty groups that share g's file content: a seat uses them to tell a new finding
// from a restated one across its own rounds, without touching the cycle's groups. A nil Groups,
// which anchors nothing, has nil seat groups.
func (g *Groups) Seat() *Groups {
	if g == nil {
		return nil
	}
	return &Groups{content: g.content, byFile: map[string][]*group{}, known: map[string]map[string]string{}}
}

// Seed carries an anchored finding from an earlier cycle into this one, so a finding that reports
// the same place again gets the same identity and the run still knows it was addressed. At the next
// Assign a group forms under the finding's anchor, spanning the earlier cycle's whole group (prev,
// the groups that anchor came from, so every merged member's lines count, not only the kept
// finding's) joined with the finding's location resolved against this cycle's content. The finding's
// title and location text keep its identity too, so a restatement whose location does not resolve
// still matches it.
func (g *Groups) Seed(f review.Finding, prev *Groups) {
	if g == nil || f.File == "" {
		return
	}
	id := schema.LocationKey(f)
	g.learn(f.File, locKey(f), id)
	g.learn(f.File, titleKey(&f), id)
	if f.Anchor == "" {
		return
	}
	s := seed{file: f.File, anchor: f.Anchor, location: f.Location}
	if prev != nil {
		for _, gr := range prev.byFile[f.File] {
			if gr.anchor == f.Anchor {
				s.span = gr.span
			}
		}
	}
	g.seeds = append(g.seeds, s)
}

// Assign sets the Anchor of each finding that has none and whose location resolves. Findings are
// taken in file and line order, so overlapping spans in one batch form one group whatever order the
// models reported them in. A span that overlaps a group from an earlier batch (or a seed) joins the
// first such group. Groups that already exist are never merged, even when a later span overlaps
// two of them: their anchors are identities already in use, so a bridging finding joins one group
// and the other keeps its own.
//
// A finding whose location does not resolve takes the identity of an earlier finding in the same
// file with the same location text, else with the same title: one defect restated with a reworded
// location stays one finding. The first such finding keeps an empty Anchor, its identity being its
// own text. A new group whose title matches an unresolved finding's takes that finding's identity
// as its anchor. A nil Groups anchors nothing.
func (g *Groups) Assign(fs []*review.Finding) {
	if g == nil {
		return
	}
	for _, s := range g.seeds {
		span := s.span
		if r, ok := Resolve(s.location, g.text(s.file)); ok {
			if span == (Span{}) {
				span = r
			} else {
				span = Span{min(span.Start, r.Start), max(span.End, r.End)}
			}
		}
		if span != (Span{}) && !g.taken(s.file, s.anchor) {
			g.byFile[s.file] = append(g.byFile[s.file], &group{anchor: s.anchor, span: span})
		}
	}
	g.seeds = nil
	type item struct {
		f    *review.Finding
		span Span
	}
	var items []item
	var unresolved []*review.Finding
	for _, f := range fs {
		if f.File == "" {
			continue
		}
		if f.Anchor != "" {
			g.learn(f.File, titleKey(f), f.Anchor)
			continue
		}
		if s, ok := Resolve(f.Location, g.text(f.File)); ok {
			items = append(items, item{f, s})
		} else {
			unresolved = append(unresolved, f)
		}
	}
	sort.SliceStable(items, func(i, j int) bool {
		if items[i].f.File != items[j].f.File {
			return items[i].f.File < items[j].f.File
		}
		return items[i].span.Start < items[j].span.Start
	})
	for _, it := range items {
		var joined *group
		for _, gr := range g.byFile[it.f.File] {
			if gr.span.overlaps(it.span) {
				joined = gr
				break
			}
		}
		if joined == nil {
			// A title already known from a finding with no group names the same defect; a title
			// known from another group is a different place.
			anchor, ok := g.lookup(it.f.File, titleKey(it.f))
			if !ok || g.taken(it.f.File, anchor) {
				// A seed's anchor can name a line its group no longer starts on, so a new group whose
				// first line matches it takes a distinct anchor rather than another group's identity.
				anchor = "L" + strconv.Itoa(it.span.Start)
				for g.taken(it.f.File, anchor) {
					anchor += "'"
				}
			}
			joined = &group{anchor: anchor, span: it.span}
			g.byFile[it.f.File] = append(g.byFile[it.f.File], joined)
		}
		joined.span.Start = min(joined.span.Start, it.span.Start)
		joined.span.End = max(joined.span.End, it.span.End)
		it.f.Anchor = joined.anchor
		g.learn(it.f.File, titleKey(it.f), joined.anchor)
	}
	for _, f := range unresolved {
		own := schema.LocationKey(*f)
		id, ok := g.lookup(f.File, locKey(*f))
		if !ok {
			id, ok = g.lookup(f.File, titleKey(f))
		}
		if !ok {
			id = own
		}
		if id != own {
			f.Anchor = id
		}
		g.learn(f.File, locKey(*f), id)
		g.learn(f.File, titleKey(f), id)
	}
}

func (g *Groups) taken(file, anchor string) bool {
	for _, gr := range g.byFile[file] {
		if gr.anchor == anchor {
			return true
		}
	}
	return false
}

// AssignAll anchors every finding in fs in place.
func (g *Groups) AssignAll(fs []review.Finding) {
	ptrs := make([]*review.Finding, len(fs))
	for i := range fs {
		ptrs[i] = &fs[i]
	}
	g.Assign(ptrs)
}
