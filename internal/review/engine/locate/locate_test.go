package locate

import (
	"strings"
	"testing"

	"github.com/Tim-Butterfield/aimesh/internal/review"
	"github.com/Tim-Butterfield/aimesh/internal/review/schema"
)

const stats = `package stats

// Mean returns the average.
func Mean(xs []float64) float64 {
	var sum float64
	for i := 1; i < len(xs); i++ {
		sum += xs[i]
	}
	return sum / float64(len(xs))
}

func (s *Stats) Max() float64 {
	m := 0.0
	return m
}
`

func TestResolve(t *testing.T) {
	cases := []struct {
		loc  string
		want Span
		ok   bool
	}{
		{"7-9", Span{7, 9}, true},
		{"lines 7–9", Span{7, 9}, true},
		{"L7-L9", Span{7, 9}, true},
		{"7", Span{7, 7}, true},
		{"7:12", Span{7, 7}, true},
		{"Mean (lines 6-8)", Span{6, 8}, true},
		{"Mean", Span{4, 10}, true},
		{"func Mean", Span{4, 10}, true},
		{"Stats.Max", Span{12, 15}, true},
		{"Median", Span{}, false},
		{"", Span{}, false},
		{"1-200", Span{}, false}, // longer than MaxSpan
		{"Mean()", Span{4, 10}, true},
		{"Mean call in Max", Span{}, false}, // prose: may name a call site, not a declaration
		{"L2Cache", Span{}, false},          // a name, not line 2 (and not declared here)
		{"line 12, column 3", Span{12, 12}, true},
	}
	for _, c := range cases {
		got, ok := Resolve(c.loc, stats)
		if ok != c.ok || got != c.want {
			t.Errorf("Resolve(%q) = %v, %v; want %v, %v", c.loc, got, ok, c.want, c.ok)
		}
	}
}

func TestResolve_AmbiguousNameDoesNotResolve(t *testing.T) {
	twice := "func Mean() {}\n\nfunc (s S) Mean() {}\n"
	if s, ok := Resolve("Mean", twice); ok {
		t.Fatalf("a name declared twice must not resolve, got %v", s)
	}
}

func TestAssign_OverlappingLocationsShareAnAnchor(t *testing.T) {
	g := NewGroups()
	g.AddContent("stats.go", stats)
	fs := []review.Finding{
		{File: "stats.go", Location: "Mean"},
		{File: "stats.go", Location: "7-9"},
		{File: "stats.go", Location: "Max"},
		{File: "stats.go", Location: "somewhere odd"},
		{File: "other.go", Location: "7-9"},
	}
	g.AssignAll(fs)
	if fs[0].Anchor != "L4" || fs[1].Anchor != "L4" {
		t.Errorf("Mean and 7-9 overlap and must share the group's first line: %q, %q", fs[0].Anchor, fs[1].Anchor)
	}
	if fs[2].Anchor != "L12" {
		t.Errorf("Max is its own group, got %q", fs[2].Anchor)
	}
	if fs[3].Anchor != "" {
		t.Errorf("an unresolved location keeps no anchor, got %q", fs[3].Anchor)
	}
	if fs[4].Anchor != "L7" {
		t.Errorf("another file's lines form their own group, got %q", fs[4].Anchor)
	}
}

// These pairs were measured on one real run: the same place, restated with different ranges.
func TestAssign_ReconcilesMeasuredRestatements(t *testing.T) {
	for _, pair := range [][2]string{
		{"StoredDecisionSet.BindWorkspace (lines 177-181, 210-216)", "StoredDecisionSet.BindWorkspace (lines 177-217)"},
		{"runPanel halt aggregation (lines 231-245)", "runPanel halt aggregation (lines 208-245)"},
	} {
		fs := []review.Finding{{File: "f", Location: pair[0]}, {File: "f", Location: pair[1]}}
		NewGroups().AssignAll(fs)
		if fs[0].Anchor == "" || fs[0].Anchor != fs[1].Anchor {
			t.Errorf("%q and %q anchored %q and %q, want one anchor", pair[0], pair[1], fs[0].Anchor, fs[1].Anchor)
		}
	}
}

func TestAssign_OrderDoesNotMatterAndLaterBatchesJoin(t *testing.T) {
	a := []review.Finding{{File: "f", Location: "11-20"}, {File: "f", Location: "7-12"}}
	g := NewGroups()
	g.AssignAll(a)
	if a[0].Anchor != "L7" || a[1].Anchor != "L7" {
		t.Fatalf("overlapping spans group under the first line whatever the order: %q, %q", a[0].Anchor, a[1].Anchor)
	}
	later := []review.Finding{{File: "f", Location: "19"}, {File: "f", Location: "30"}}
	g.AssignAll(later)
	if later[0].Anchor != "L7" || later[1].Anchor != "L30" {
		t.Errorf("a later finding joins the group it overlaps, or starts its own: %q, %q", later[0].Anchor, later[1].Anchor)
	}
}

func TestResolve_AVariableOrConstantEndsASpan(t *testing.T) {
	src := "package x\nfunc F() {}\nconst limit = 0\nfunc G() {}\n"
	if s, ok := Resolve("F", src); !ok || s != (Span{2, 2}) {
		t.Errorf("Resolve(F) = %v, %v; want 2-2", s, ok)
	}
}

func TestResolve_DigitsInsideANameAreNotALine(t *testing.T) {
	src := "package x\n\nfunc L2Cache() {\n\treturn\n}\n"
	if s, ok := Resolve("L2Cache", src); !ok || s != (Span{3, 5}) {
		t.Errorf("Resolve(L2Cache) = %v, %v; want its declaration 3-5", s, ok)
	}
}

// A later finding that overlaps two existing groups joins the first; existing anchors are
// identities already in use and are never rewritten.
func TestAssign_ABridgingFindingDoesNotRewriteExistingAnchors(t *testing.T) {
	g := NewGroups()
	panel := []review.Finding{{File: "f", Location: "7-9"}, {File: "f", Location: "20-22"}}
	g.AssignAll(panel)
	later := []review.Finding{{File: "f", Location: "8-21"}}
	g.AssignAll(later)
	if panel[0].Anchor != "L7" || panel[1].Anchor != "L20" || later[0].Anchor != "L7" {
		t.Errorf("anchors = %q %q %q, want L7 L20 L7", panel[0].Anchor, panel[1].Anchor, later[0].Anchor)
	}
}

// An earlier cycle's anchor carries into the next cycle, so the same place keeps its identity even
// when the reports that formed the group are not repeated.
func TestSeed_KeepsAnEarlierCyclesAnchor(t *testing.T) {
	g := NewGroups()
	g.AddContent("stats.go", stats)
	g.Seed(review.Finding{File: "stats.go", Location: "Mean", Anchor: "L4"}, nil)
	fs := []review.Finding{{File: "stats.go", Location: "7-9"}, {File: "stats.go", Location: "4"}}
	g.AssignAll(fs)
	if fs[0].Anchor != "L4" {
		t.Errorf("a finding inside the seeded span takes the seed's anchor, got %q", fs[0].Anchor)
	}
	if fs[1].Anchor != "L4" {
		t.Errorf("line 4 is inside the seeded span too, got %q", fs[1].Anchor)
	}
	// A seed whose old anchor names a line it no longer covers does not let a new group reuse it.
	h := NewGroups()
	h.Seed(review.Finding{File: "f", Location: "30-32", Anchor: "L4"}, nil)
	other := []review.Finding{{File: "f", Location: "4"}}
	h.AssignAll(other)
	if other[0].Anchor == "L4" {
		t.Errorf("a new group must not take a seeded group's anchor, got %q", other[0].Anchor)
	}
}

// A seed spans the earlier cycle's whole group, not only the kept finding's lines: 7-9, 8-12 and
// 11-20 formed L7, the kept finding was the one at 11-20, and a repeat of 7-9 still gets L7.
func TestSeed_SpansTheEarlierGroup(t *testing.T) {
	cycle1 := NewGroups()
	fs := []review.Finding{{File: "f", Location: "7-9"}, {File: "f", Location: "8-12"}, {File: "f", Location: "11-20"}}
	cycle1.AssignAll(fs)
	if fs[2].Anchor != "L7" {
		t.Fatalf("11-20 chains into L7, got %q", fs[2].Anchor)
	}
	cycle2 := NewGroups()
	cycle2.Seed(fs[2], cycle1)
	repeat := []review.Finding{{File: "f", Location: "7-9"}}
	cycle2.AssignAll(repeat)
	if repeat[0].Anchor != "L7" {
		t.Errorf("a repeat of a merged member keeps the group's anchor, got %q", repeat[0].Anchor)
	}
}

// These pairs were measured on real runs: one defect restated (by a seat in a later round, or by
// another seat) with a reworded location that does not resolve and the identical title.
func TestAssign_UnresolvedRestatementWithTheSameTitleIsOneFinding(t *testing.T) {
	for _, c := range []struct{ file, title, a, b string }{
		{"remediate.go", "Remediate with nothing accepted writes no run-state.json or completion event",
			"Remediate (res.Accepted == 0 early return)", "Remediate (res.Accepted == 0 early return; also the werr return)"},
		{"writepath.go", "Halted or cancelled write windows leave planned findings on neither Applied nor NotApplied",
			"governedWrite (cancel after journal, diff failure, patch/marker unwritable, window.enter refusal, stage-rollback halt)",
			"governedWrite (cancel after journal, diff failure, patch/marker unwritable, window.enter refusal, commit-attempt marker failure, stage-rollback halt)"},
		{"docs/mcp.md", `"Nothing sums spend" contradicts the recorded remediation-team spend total`,
			`Trace context section ("What this does NOT give you") and Known gaps row "Run correlation is trace context only"`,
			`Trace context ("What this does NOT give you") and Known gaps row "Run correlation is trace context only"`},
	} {
		g := NewGroups()
		first := []review.Finding{{File: c.file, Location: c.a, Title: c.title}}
		g.AssignAll(first)
		// A later batch, and a re-cased title, still join.
		later := []review.Finding{{File: c.file, Location: c.b, Title: strings.ToUpper(c.title)}}
		g.AssignAll(later)
		if schema.Fingerprint(first[0]) != schema.Fingerprint(later[0]) {
			t.Errorf("%q: restatement at %q is a second finding (anchors %q, %q)", c.title, c.b, first[0].Anchor, later[0].Anchor)
		}
		if first[0].Anchor != "" {
			t.Errorf("the first unresolved finding keeps its own text as identity, got anchor %q", first[0].Anchor)
		}
		// The same title in another file is another finding.
		elsewhere := []review.Finding{{File: "other/" + c.file, Location: c.b, Title: c.title}}
		g.AssignAll(elsewhere)
		if elsewhere[0].Anchor != "" {
			t.Errorf("a title is matched only within its own file, got anchor %q", elsewhere[0].Anchor)
		}
	}
}

func TestAssign_UnresolvedSameLocationTextFollowsATitleJoin(t *testing.T) {
	g := NewGroups()
	fs := []review.Finding{
		{File: "f", Location: "handler setup", Title: "Leak"},
		{File: "f", Location: "handler teardown", Title: "Leak"},
		{File: "f", Location: "handler teardown", Title: "Other problem"},
	}
	g.AssignAll(fs)
	if schema.Fingerprint(fs[1]) != schema.Fingerprint(fs[0]) || schema.Fingerprint(fs[2]) != schema.Fingerprint(fs[1]) {
		t.Errorf("one location text is one identity, and a title join carries it: anchors %q %q %q", fs[0].Anchor, fs[1].Anchor, fs[2].Anchor)
	}
}

func TestAssign_TitleJoinsAResolvedGroupButNotAnotherPlace(t *testing.T) {
	g := NewGroups()
	g.AddContent("stats.go", stats)
	fs := []review.Finding{
		{File: "stats.go", Location: "Mean", Title: "Off by one"},
		{File: "stats.go", Location: "the summing loop in Mean", Title: "Off by one"},
		{File: "stats.go", Location: "Max", Title: "Off by one"},
	}
	g.AssignAll(fs)
	if fs[0].Anchor != "L4" || fs[1].Anchor != "L4" {
		t.Errorf("an unresolved restatement joins the group with its title: %q, %q", fs[0].Anchor, fs[1].Anchor)
	}
	if fs[2].Anchor != "L12" {
		t.Errorf("the same title at another resolved place is another finding, got %q", fs[2].Anchor)
	}
}

func TestAssign_ANewGroupTakesAnUnresolvedFindingsIdentity(t *testing.T) {
	g := NewGroups()
	g.AddContent("stats.go", stats)
	first := []review.Finding{{File: "stats.go", Location: "the summing loop", Title: "Off by one"}}
	g.AssignAll(first)
	later := []review.Finding{
		{File: "stats.go", Location: "6-7", Title: "Off by one"},
		{File: "stats.go", Location: "7", Title: "Another defect"},
	}
	g.AssignAll(later)
	if schema.Fingerprint(later[0]) != schema.Fingerprint(first[0]) {
		t.Errorf("a resolved restatement takes the unresolved finding's identity, got anchor %q", later[0].Anchor)
	}
	if later[1].Anchor != later[0].Anchor {
		t.Errorf("an overlapping finding joins that group, got %q and %q", later[1].Anchor, later[0].Anchor)
	}
}

// A finding an earlier cycle addressed keeps its identity when the next cycle restates it with a
// location that does not resolve, whether it was anchored or not.
func TestSeed_CarriesAnUnresolvedFindingsIdentity(t *testing.T) {
	cycle1 := NewGroups()
	fs := []review.Finding{
		{File: "r.go", Location: "Remediate (early return)", Title: "Nothing accepted writes no state"},
		{File: "r.go", Location: "Remediate (early return; also the error return)", Title: "Nothing accepted writes no state"},
	}
	cycle1.AssignAll(fs)
	addressed := schema.Fingerprint(fs[1])
	cycle2 := NewGroups()
	cycle2.Seed(fs[1], cycle1)
	repeat := []review.Finding{{File: "r.go", Location: "Remediate, the early return path", Title: "Nothing accepted writes no state"}}
	cycle2.AssignAll(repeat)
	if schema.Fingerprint(repeat[0]) != addressed {
		t.Errorf("a restatement in the next cycle lost the addressed identity (anchor %q)", repeat[0].Anchor)
	}
}

func TestAssign_KeepsAnExistingAnchorAndNilIsInert(t *testing.T) {
	fs := []review.Finding{{File: "f", Location: "7", Anchor: "L3"}}
	NewGroups().AssignAll(fs)
	if fs[0].Anchor != "L3" {
		t.Errorf("an anchored finding keeps its anchor, got %q", fs[0].Anchor)
	}
	var none *Groups
	none.AssignAll([]review.Finding{{File: "f", Location: "7"}})
	none.AddContent("f", "x")
	if none.Seat() != nil {
		t.Error("nil groups have nil seat groups")
	}
}
