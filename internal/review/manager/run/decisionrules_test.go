package run

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/Tim-Butterfield/aimesh/internal/calllabel"
	"github.com/Tim-Butterfield/aimesh/internal/fake"
	"github.com/Tim-Butterfield/aimesh/internal/fault"
	"github.com/Tim-Butterfield/aimesh/internal/review"
	"github.com/Tim-Butterfield/aimesh/internal/review/access/config"
	"github.com/Tim-Butterfield/aimesh/internal/review/engine/adjudication"
	"github.com/Tim-Butterfield/aimesh/internal/workspace"
	"github.com/Tim-Butterfield/modelcall"
)

// laneScript answers every lane deterministically. The reviewer reports a finding on main.go and the
// verifier one on util.go, every adjudication is valid unless invalidFirst makes the first one reject
// everything, and a remediation is a real anchored fix.
type laneScript struct {
	invalidFirst  bool
	adjudications atomic.Int32
}

func (s *laneScript) Name() string              { return "lanes" }
func (s *laneScript) Available() (bool, string) { return true, "lane script (test)" }

func (s *laneScript) Invoke(ctx context.Context, c modelcall.Call) (modelcall.Result, error) {
	res := func(js string) (modelcall.Result, error) {
		return judged(c, modelcall.Result{ExitCode: 0, Stdout: []byte(js)}, review.EvidenceEnvelope, c.Model)
	}
	role, phase := calllabel.Role(ctx), calllabel.Phase(ctx)
	switch review.Phase(phase) {
	case review.PhaseAdjudicate:
		validity, state := "valid", "applied"
		if s.adjudications.Add(1) == 1 && s.invalidFirst {
			validity, state = "invalid", "invalid"
		}
		var adj []string
		for _, id := range findingIDsInPrompt(c.Prompt) {
			adj = append(adj, fmt.Sprintf(`{"findingId":%q,"validity":%q,"decisionState":%q,"reasoning":"scripted"}`, id, validity, state))
		}
		return res(`{"schemaVersion":1,"role":"author_remediator","phase":"semantic_adjudicate","adjudications":[` +
			strings.Join(adj, ",") + `]}`)
	case review.PhaseRemediate:
		return res(`{"schemaVersion":1,"role":"author_remediator","phase":"semantic_remediate","file":"main.go","edits":[{"file":"main.go","anchor":"func main() {}","replacement":"func main() { /* fixed */ }"}]}`)
	}
	title, file := "reviewer issue", "main.go"
	if role == string(review.RoleVerifier) {
		title, file = "verifier issue", "util.go"
	}
	return res(fmt.Sprintf(`{"schemaVersion":1,"role":%q,"phase":%q,"summary":"s","verdict":"request_changes","findings":[{"id":"X1","kind":"fail","severity":"high","title":%q,"file":%q,"location":"1","source":"reviewer"}]}`,
		role, phase, title, file))
}

// laneScriptManager wires the named lanes to one laneScript under the "lanes" profile, with the "ci"
// surface's ceiling raised to apply so a fromRun write can follow a report.
func laneScriptManager(t *testing.T, s *laneScript, roles ...string) *Manager {
	t.Helper()
	t.Setenv("AIMESH_HOME", t.TempDir())
	cfg := config.Default()
	cfg.Adapters["lanes"] = config.Adapter{ModelIdentity: "invocation_tag"}
	cfg.ModelCatalog["lanes-model"] = config.CatalogEntry{
		Provider: "x", CanonicalModel: "lm",
		Adapters: map[string]config.AdapterModel{"lanes": {ModelArg: "lm"}},
	}
	lanes := map[string]config.Lane{}
	for _, r := range roles {
		exec := "adapter"
		if r == string(review.RoleAuthorRemediator) {
			exec = "host"
		}
		lanes[r] = config.Lane{Execution: exec, Adapter: "lanes", Model: "lanes-model"}
	}
	cfg.Profiles["lanes"] = config.Profile{Description: "lane script", AdapterPreference: []string{"lanes"}, Lanes: lanes}
	cfg.Surfaces.DefaultModeBySurface["ci"] = string(review.ModeApply)
	return &Manager{
		Cfg: cfg, Adapters: map[string]modelcall.Adapter{"lanes": s},
		ArtifactDir: t.TempDir(), TempBase: t.TempDir(),
	}
}

func decisionFor(t *testing.T, out review.RunOutcome, title string) review.Decision {
	t.Helper()
	for i, f := range out.Findings {
		if f.Title == title {
			return out.Decisions[i]
		}
	}
	t.Fatalf("no finding titled %q in %+v", title, out.Findings)
	return review.Decision{}
}

func wantReportOnly(t *testing.T, what string, d review.Decision) {
	t.Helper()
	if d.Applyable == nil || *d.Applyable {
		t.Errorf("%s: applyable = %v, want a non-nil false", what, d.Applyable)
	}
	if d.ApplyRefusalReason != review.ApplyRefusalReportOnlyLane {
		t.Errorf("%s: applyRefusalReason = %q, want %q", what, d.ApplyRefusalReason, review.ApplyRefusalReportOnlyLane)
	}
	if AcceptedForApply(d) {
		t.Errorf("%s: a report-only finding must never be in the accepted set: %+v", what, d)
	}
}

// TestAppendReportOnly_MarksEveryAppendedFindingNotApplyable: whatever a report-only lane appends,
// valid, invalid or a disagreement, carries Applyable=false and report_only_lane.
func TestAppendReportOnly_MarksEveryAppendedFindingNotApplyable(t *testing.T) {
	base := adjudication.Result{
		Findings:  []review.Finding{{ID: "f1", Title: "kept", File: "a.go", Location: "1", Kind: review.KindFail}},
		Decisions: []review.Decision{{FindingID: "f1", Valid: true, State: review.StateApplied}},
	}
	add := adjudication.Result{
		Findings: []review.Finding{
			{ID: "v1", Title: "kept", File: "a.go", Location: "1", Kind: review.KindFail}, // disagrees with base
			{ID: "v2", Title: "new valid", File: "b.go", Location: "1", Kind: review.KindFail},
			{ID: "v3", Title: "new invalid", File: "c.go", Location: "1", Kind: review.KindFail},
		},
		Decisions: []review.Decision{
			{FindingID: "v1", Valid: false, State: review.StateInvalid},
			{FindingID: "v2", Valid: true},
			{FindingID: "v3", Valid: false, State: review.StateInvalid},
		},
	}
	got := appendReportOnly(base, add)
	if len(got.Decisions) != 4 {
		t.Fatalf("decisions = %d, want 4: %+v", len(got.Decisions), got.Decisions)
	}
	if d := got.Decisions[0]; d.Applyable != nil || d.ApplyRefusalReason != "" {
		t.Errorf("the base finding must be left alone, got %+v", d)
	}
	for i, d := range got.Decisions[1:] {
		wantReportOnly(t, fmt.Sprintf("appended decision %d", i+1), d)
	}
	if got.Decisions[2].State != review.StateReportedValid {
		t.Errorf("a valid report-only finding stays reported_valid, got %q", got.Decisions[2].State)
	}
}

// TestReportOnly_VerifierFindingIsNeverAppliedFromRun: a verifier finding is reported_valid but
// marked report_only_lane, the flag survives decision-set.json, and a fromRun apply of that set
// writes only the panel's finding.
func TestReportOnly_VerifierFindingIsNeverAppliedFromRun(t *testing.T) {
	s := &laneScript{}
	m := laneScriptManager(t, s, "reviewer", "verifier", "author_remediator")
	ws, file := makeWorkspace(t)
	util := filepath.Join(ws, "util.go")
	mustWrite(t, util, "package main\n\nfunc util() {}\n")
	out, err := m.RunContext(context.Background(), Request{Workspace: ws, Mode: review.ModeReport, Surface: "ci", Profile: "lanes"})
	if err != nil {
		t.Fatalf("report: %v", err)
	}
	if d := decisionFor(t, out, "reviewer issue"); !AcceptedForApply(d) {
		t.Fatalf("control: the panel's finding must be in the accepted set, got %+v", d)
	}
	vd := decisionFor(t, out, "verifier issue")
	if vd.State != review.StateReportedValid || !vd.Valid {
		t.Errorf("the verifier finding is reported valid, got %+v", vd)
	}
	wantReportOnly(t, "verifier finding", vd)

	set, _, rerr := m.ReadDecisionSet(out.RunDir)
	if rerr != nil {
		t.Fatalf("read decision set: %v", rerr)
	}
	if set.Accepted != 1 {
		t.Errorf("decision set accepted = %d, want 1 (the verifier finding is not accepted)", set.Accepted)
	}
	for i, f := range set.Findings {
		if f.Title == "verifier issue" {
			wantReportOnly(t, "persisted verifier finding", set.Decisions[i])
		}
	}
	// The raw JSON carries the flag, so a reader that is not this package sees it too.
	raw, _ := os.ReadFile(filepath.Join(out.RunDir, filepath.FromSlash(DecisionSetArtifact)))
	if !strings.Contains(string(raw), `"applyRefusalReason": "report_only_lane"`) {
		t.Errorf("decision-set.json does not record report_only_lane:\n%s", raw)
	}

	id, berr := set.BindWorkspace()
	if berr != nil {
		t.Fatalf("bind: %v", berr)
	}
	rem, merr := m.Remediate(context.Background(), RemediateRequest{
		Workspace: set.Workspace, WorkspaceIdentity: id, Mode: review.ModeApply, Surface: "ci",
		Profile: set.Profile, SourceRunID: set.RunID, Findings: set.Findings, Decisions: set.Decisions,
		Shown: set.ShownSet(), BaseHashes: set.BaseHashes,
	})
	if merr != nil {
		t.Fatalf("fromRun apply: %v", merr)
	}
	verifierIDs := map[string]bool{}
	for i, f := range set.Findings {
		if f.Title == "verifier issue" {
			verifierIDs[set.Decisions[i].FindingID] = true
		}
	}
	for _, h := range rem.Receipt.Intended {
		if verifierIDs[h.FindingID] {
			t.Errorf("the fromRun write planned a hunk for the verifier finding: %+v", h)
		}
	}
	if got := read(t, util); got != "package main\n\nfunc util() {}\n" {
		t.Errorf("the verifier finding's file was written:\n%s", got)
	}
	if rem.Applied() != 1 || !strings.Contains(read(t, file), "/* fixed */") {
		t.Errorf("control: the panel finding must be applied (applied=%d): %s", rem.Applied(), read(t, file))
	}
}

// TestReportOnly_SelfCritiqueOverturnIsNeverApplied: a dismissal the final self-critique overturns
// is reported_valid and marked report_only_lane, so the run's decision set does not accept it.
func TestReportOnly_SelfCritiqueOverturnIsNeverApplied(t *testing.T) {
	s := &laneScript{invalidFirst: true}
	m := laneScriptManager(t, s, "reviewer", "author_remediator")
	ws, _ := makeWorkspace(t)
	out, err := m.RunContext(context.Background(), Request{Workspace: ws, Mode: review.ModeReport, Surface: "ci", Profile: "lanes"})
	if err != nil {
		t.Fatalf("report: %v", err)
	}
	d := decisionFor(t, out, "reviewer issue")
	if !d.Valid || d.State != review.StateReportedValid || !strings.HasPrefix(d.Reasoning, "overturned on final self-critique") {
		t.Fatalf("the dismissal must be overturned to reported_valid, got %+v", d)
	}
	wantReportOnly(t, "overturned finding", d)
	set, _, rerr := m.ReadDecisionSet(out.RunDir)
	if rerr != nil {
		t.Fatalf("read decision set: %v", rerr)
	}
	if set.Accepted != 0 {
		t.Errorf("decision set accepted = %d, want 0", set.Accepted)
	}
	if rerr := set.Remediable(); fault.ReasonOf(rerr) != ReasonNoAcceptedFindings {
		t.Errorf("an overturned-only set must not be remediable, got %v", rerr)
	}
}

// editsLiveOnFirstCall changes a live workspace file during the first model call, after the cycle
// started and the reviewer's copy was taken: a save landing while the cycle is judging the tree.
type editsLiveOnFirstCall struct {
	modelcall.Adapter
	once          *sync.Once
	path, content string
}

func (a editsLiveOnFirstCall) Invoke(ctx context.Context, c modelcall.Call) (modelcall.Result, error) {
	a.once.Do(func() { _ = os.WriteFile(a.path, []byte(a.content), 0o644) })
	return a.Adapter.Invoke(ctx, c)
}

// TestCyclePins_ATargetChangedDuringTheCycleHaltsAndWritesNothing: a target saved after the cycle
// started is not what the reviewers judged. The write window compares every target against the
// cycle-start digests and halts with stale_decision_set before anything is journaled or written,
// in patch and in apply mode.
func TestCyclePins_ATargetChangedDuringTheCycleHaltsAndWritesNothing(t *testing.T) {
	for _, mode := range []review.Mode{review.ModeApply, review.ModePatch} {
		t.Run(string(mode), func(t *testing.T) {
			ws, file := makeWorkspace(t)
			const saved = "package main\n\nfunc main() { /* saved mid-cycle */ }\n"
			m := managerWith(t, editsLiveOnFirstCall{Adapter: fake.New(fake.Valid), once: &sync.Once{}, path: file, content: saved})
			out, err := m.RunContext(context.Background(), Request{Workspace: ws, Mode: mode, Surface: "cli"})
			if err == nil {
				t.Fatal("a target that changed during the cycle must halt the run")
			}
			if fault.ReasonOf(err) != ReasonStaleDecisionSet {
				t.Fatalf("reason = %q, want %q (err=%v)", fault.ReasonOf(err), ReasonStaleDecisionSet, err)
			}
			if got := read(t, file); got != saved {
				t.Errorf("the live file must keep the mid-cycle save untouched, got:\n%s", got)
			}
			if out.Applied != 0 {
				t.Errorf("applied = %d, want 0", out.Applied)
			}
			if _, serr := os.Stat(filepath.Join(out.RunDir, "remediation", "journal.json")); serr == nil {
				t.Error("a journal was written: the window must halt before the journal")
			}
			if _, serr := os.Stat(filepath.Join(out.RunDir, "patches", "changes.patch")); serr == nil {
				t.Error("a patch was published for content nobody reviewed")
			}
			r := readReceipt(t, out.RunDir)
			if r.Status != "halted" || r.ReasonCode != ReasonStaleDecisionSet || r.Committed {
				t.Errorf("receipt = %s/%s committed=%v, want halted/%s uncommitted", r.Status, r.ReasonCode, r.Committed, ReasonStaleDecisionSet)
			}
			rec := haltRecordOf(t, out.RunDir)
			if rec["reasonCode"] != ReasonStaleDecisionSet {
				t.Errorf("halt record reasonCode = %v, want %q", rec["reasonCode"], ReasonStaleDecisionSet)
			}
		})
	}
}

// TestCycleStartPins_HashOnlyTheReviewableScope: the cycle-start digests cover exactly what the
// reviewers can be shown, narrowed by a scope, and nothing else.
func TestCycleStartPins_HashOnlyTheReviewableScope(t *testing.T) {
	ws := t.TempDir()
	mustWrite(t, filepath.Join(ws, "a.go"), "package a\n")
	mustWrite(t, filepath.Join(ws, "b.go"), "package b\n")
	mustWrite(t, filepath.Join(ws, "bin.dat"), "x\x00y")
	all := cycleStartPins(ws, nil, workspace.Overrides{}, nil)
	if _, ok := all["a.go"]; !ok {
		t.Errorf("a reviewable file must be pinned: %v", all)
	}
	if _, ok := all["bin.dat"]; ok {
		t.Errorf("a binary file is never shown, so it is never hashed: %v", all)
	}
	scoped := cycleStartPins(ws, nil, workspace.Overrides{}, map[string]bool{"b.go": true})
	if len(scoped) != 1 || scoped["b.go"] != BaseHashes(ws, []string{"b.go"})["b.go"] {
		t.Errorf("a scoped cycle pins only its scope, got %v", scoped)
	}
	if got := pinsDiffer(map[string]string{"a.go": all["a.go"], "new.go": "sha256:x"}, all); len(got) != 1 || got[0] != "new.go" {
		t.Errorf("a target the cycle did not pin is stale, got %v", got)
	}
}

// TestRemediate_DeclineWritesNothing: a remediator that answers and declines gets no review marker.
// The finding is recorded as skipped with remediation_declined and is not counted as applied.
func TestRemediate_DeclineWritesNothing(t *testing.T) {
	m, ws := scriptedFixture(t, `{"schemaVersion":1,"role":"author_remediator","phase":"remediate","noEdit":true,"reason":"no safe fix"}`)
	before := read(t, filepath.Join(ws, "sample.go"))
	out, err := m.Remediate(context.Background(), scriptedRequest(t, ws, review.ModeApply))
	if err != nil {
		t.Fatalf("remediate: %v", err)
	}
	if got := read(t, filepath.Join(ws, "sample.go")); got != before {
		t.Fatalf("a declined finding must write nothing, got:\n%s", got)
	}
	if out.Applied() != 0 || len(out.Receipt.Intended) != 0 {
		t.Errorf("applied = %d, intended = %+v; a decline is not applied", out.Applied(), out.Receipt.Intended)
	}
	if len(out.Receipt.NotApplied) != 1 || out.Receipt.NotApplied[0].Reason != reasonRemediationDeclined ||
		out.Receipt.NotApplied[0].State != string(review.StateSkipped) {
		t.Errorf("notApplied = %+v, want one skipped row with %q", out.Receipt.NotApplied, reasonRemediationDeclined)
	}
}

// TestApply_DeclinedFindingIsSkippedNotMarked: in a full apply cycle a decline leaves the finding
// skipped, writes nothing, and does not count toward the applied total.
func TestApply_DeclinedFindingIsSkippedNotMarked(t *testing.T) {
	p := newProbe("docs/other.md")
	m := probeManager(t, p, "reviewer", "author_remediator")
	ws := t.TempDir()
	mustWrite(t, filepath.Join(ws, "docs", "other.md"), "some text\n")
	out, err := m.Run(Request{Workspace: ws, Mode: review.ModeApply, Surface: "cli"})
	if err != nil {
		t.Fatalf("apply: %v", err)
	}
	if got := readFileT(t, filepath.Join(ws, "docs", "other.md")); got != "some text\n" {
		t.Errorf("a declined finding must write nothing, got:\n%s", got)
	}
	if out.Applied != 0 {
		t.Errorf("applied = %d, want 0", out.Applied)
	}
	if got := p.promptsFor(string(review.RoleAuthorRemediator), string(review.PhaseRemediate)); len(got) == 0 {
		t.Fatal("the remediator was never asked, so nothing here shows what a decline does")
	}
	matched := 0
	for i, d := range out.Decisions {
		if out.Findings[i].File != "docs/other.md" {
			continue
		}
		matched++
		if d.State != review.StateSkipped {
			t.Errorf("a declined finding is skipped, got %q", d.State)
		}
	}
	if matched == 0 {
		t.Fatalf("no finding about docs/other.md reached the outcome: %+v", out.Findings)
	}
}

// TestRemediate_UnusableAnswerStillFallsBackToTheMarker: an answer that never parses is not a
// decline, so the deterministic marker still flags the finding.
func TestRemediate_UnusableAnswerStillFallsBackToTheMarker(t *testing.T) {
	m, ws := scriptedFixture(t, `not json at all`)
	out, err := m.Remediate(context.Background(), scriptedRequest(t, ws, review.ModeApply))
	if err != nil {
		t.Fatalf("remediate: %v", err)
	}
	if !strings.Contains(read(t, filepath.Join(ws, "sample.go")), "reviewmesh[F1]") || out.Applied() != 1 {
		t.Errorf("an unparseable answer falls back to the marker (applied=%d)", out.Applied())
	}
}

// haltRecordOf reads the one halt-record.json a halted run wrote, wherever its call put it.
func haltRecordOf(t *testing.T, runDir string) map[string]any {
	t.Helper()
	matches, _ := filepath.Glob(filepath.Join(runDir, "calls", "*", "halt-record.json"))
	if top := filepath.Join(runDir, "halt-record.json"); fileExists(top) {
		matches = append(matches, top)
	}
	if len(matches) != 1 {
		t.Fatalf("want exactly one halt record, got %v", matches)
	}
	b, err := os.ReadFile(matches[0])
	if err != nil {
		t.Fatal(err)
	}
	var rec map[string]any
	if err := json.Unmarshal(b, &rec); err != nil {
		t.Fatal(err)
	}
	return rec
}

func fileExists(p string) bool {
	_, err := os.Stat(p)
	return err == nil
}

// The self-critique keeps a rejected finding's unique id, so a reason citing "duplicate of f1" still
// names the kept f1, which it is shown; a repeated id gets a d-id no finding uses.
func TestSelfCritiqueInputs_KeepsIDsAndShowsKeptFindings(t *testing.T) {
	last := adjudication.Result{
		Findings: []review.Finding{
			{ID: "f1", Title: "Mean skips the first sample", File: "stats.go", Location: "Mean"},
			{ID: "f3", Title: "Mean skips the first sample", File: "stats.go", Location: "7-10"},
			{ID: "x", Title: "a", File: "a.go"},
			{ID: "x", Title: "b", File: "b.go"},
			{ID: "d1", Title: "c", File: "c.go"},
		},
		Decisions: []review.Decision{
			{FindingID: "f1", Valid: true, State: review.StateReportedValid},
			{FindingID: "f3", Valid: false, State: review.StateInvalid, Reasoning: "duplicate of f1"},
			{FindingID: "x", Valid: false, State: review.StateInvalid, Reasoning: "r"},
			{FindingID: "x", Valid: false, State: review.StateInvalid, Reasoning: "r"},
			{FindingID: "d1", Valid: true, State: review.StateReportedValid},
		},
	}
	rejected, reasons, idx := selfCritiqueInputs(last)
	var ids []string
	for _, f := range rejected {
		ids = append(ids, f.ID)
	}
	if got := strings.Join(ids, ","); got != "f3,d2,d3" {
		t.Fatalf("rejected ids = %s, want f3,d2,d3 (unique id kept; repeats renumbered past the existing d1)", got)
	}
	if idx["f3"] != 1 || idx["d2"] != 2 || idx["d3"] != 3 {
		t.Errorf("index map = %v", idx)
	}
	all := strings.Join(reasons, "\n")
	for _, want := range []string{
		"f3 Mean skips the first sample (stats.go:7-10): rejected — duplicate of f1",
		`d2 (originally "x")`,
		"f1 Mean skips the first sample (stats.go:Mean): kept as valid",
	} {
		if !strings.Contains(all, want) {
			t.Errorf("reasons missing %q:\n%s", want, all)
		}
	}
}

// A host's `applied` on a valid finding is its request for a fix: it becomes the actionable
// provisional state without an override warning, while `reported_valid` stays report-only.
func TestHostDecisionState_AppliedRequestsAFix(t *testing.T) {
	cases := []struct {
		name       string
		valid      bool
		in         review.DecisionState
		want       review.DecisionState
		overridden bool
		actionable bool
	}{
		{"valid applied", true, review.StateApplied, "", false, true},
		{"valid reported_valid", true, review.StateReportedValid, review.StateReportedValid, false, false},
		{"valid skipped", true, review.StateSkipped, "", true, true},
		{"invalid applied", false, review.StateApplied, review.StateInvalid, true, false},
		// A valid verdict with an invalid state contradicts itself: the verdict stands, the write stays
		// withheld, and the override is reported.
		{"valid invalid", true, review.StateInvalid, review.StateReportedValid, true, false},
		{"valid reported_invalid", true, review.StateReportedInvalid, review.StateReportedValid, true, false},
	}
	for _, c := range cases {
		got, over := hostDecisionState(c.valid, c.in)
		if got != c.want || over != c.overridden {
			t.Errorf("%s: got (%q, %v), want (%q, %v)", c.name, got, over, c.want, c.overridden)
		}
		if a := adjudication.Actionable(review.Decision{Valid: c.valid, State: got}); a != c.actionable {
			t.Errorf("%s: actionable = %v, want %v", c.name, a, c.actionable)
		}
	}
}
