package run

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/Tim-Butterfield/aimesh/internal/calllabel"
	"github.com/Tim-Butterfield/aimesh/internal/fake"
	"github.com/Tim-Butterfield/aimesh/internal/fault"
	"github.com/Tim-Butterfield/aimesh/internal/review"
	"github.com/Tim-Butterfield/aimesh/internal/review/access/config"
	"github.com/Tim-Butterfield/aimesh/internal/review/engine/adjudication"
	"github.com/Tim-Butterfield/aimesh/internal/review/schema"
	"github.com/Tim-Butterfield/modelcall"
)

// seatFake is one panel seat's adapter. It reports one finding with its own title and file, so a union
// across seats is distinguishable from one seat's output; `evidence` gives a seat a weak identity
// (self-report).
type seatFake struct {
	name     string
	title    string
	file     string
	location string // "1" when empty
	evidence review.IdentityEvidence
	// actual overrides the echoed model (an identity mismatch when it differs from the request).
	actual string
	// signal is the classified hint the adapter attaches to its result.
	signal modelcall.Signal
	// unavailable refuses every call as an executor that does not offer the requested model.
	unavailable bool
	// quotaOnCall makes the seat's Nth call (1-based, counted in calls) fail with a quota signal.
	quotaOnCall map[int32]bool
	calls       *atomic.Int32
}

func (f seatFake) Name() string              { return f.name }
func (f seatFake) Available() (bool, string) { return true, "seat fake (test)" }
func (f seatFake) Evidence() review.IdentityEvidence {
	if f.evidence == "" {
		return review.EvidenceEnvelope
	}
	return f.evidence
}
func (f seatFake) Invoke(ctx context.Context, c modelcall.Call) (modelcall.Result, error) {
	if f.unavailable {
		err := fmt.Errorf("%s: model %q is not offered: %w", f.name, c.Model, modelcall.ErrModelUnavailable)
		return modelcall.Result{ExitCode: 2, Stderr: []byte(err.Error())}, err
	}
	if f.calls != nil && f.quotaOnCall[f.calls.Add(1)] {
		return modelcall.Result{ExitCode: 1, Stderr: []byte("quota exhausted (test)"), Signal: modelcall.SignalQuotaExhausted}, nil
	}
	actual := c.Model
	if f.actual != "" {
		actual = f.actual
	}
	loc := f.location
	if loc == "" {
		loc = "1"
	}
	js := fmt.Sprintf(`{"schemaVersion":1,"role":%q,"phase":%q,"summary":"s","verdict":"request_changes","findings":[{"id":"S1","kind":"fail","severity":"high","title":%q,"file":%q,"location":%q,"source":"reviewer"}]}`,
		calllabel.Role(ctx), calllabel.Phase(ctx), f.title, f.file, loc)
	return judged(c, modelcall.Result{ExitCode: 0, Stdout: []byte(js), Signal: f.signal}, f.Evidence(), actual)
}

// panelManager builds a manager whose `panel` profile has an ordered `reviewers` list of the given
// seat adapters (host stays the deterministic fake, so adjudication is deterministic).
func panelManager(t *testing.T, seats ...seatFake) *Manager {
	t.Helper()
	cfg := config.Default()
	adapters := map[string]modelcall.Adapter{"fake": fake.New(fake.Valid)}
	var reviewers []config.Lane
	for _, s := range seats {
		cfg.Adapters[s.name] = config.Adapter{ModelIdentity: "invocation_tag"}
		cfg.ModelCatalog[s.name+"-model"] = config.CatalogEntry{
			Provider: "x", CanonicalModel: "mm",
			Adapters: map[string]config.AdapterModel{s.name: {ModelArg: s.name + "-arg"}},
		}
		adapters[s.name] = s
		reviewers = append(reviewers, config.Lane{Execution: "adapter", Adapter: s.name, Model: s.name + "-model"})
	}
	cfg.Profiles["panel"] = config.Profile{
		Description:       "panel test",
		AdapterPreference: []string{"fake"},
		Lanes:             map[string]config.Lane{"author_remediator": {Execution: "host", Adapter: "fake", Model: "fake-model"}},
		Reviewers:         reviewers,
	}
	return &Manager{Cfg: cfg, Adapters: adapters, ArtifactDir: t.TempDir(), TempBase: t.TempDir()}
}

// TestPanel_EverySeatExecutesAndFindingsUnion checks that every seat of an N-seat panel runs, the host
// sees the union of their findings, and the executed roster has one entry per requested seat.
func TestPanel_EverySeatExecutesAndFindingsUnion(t *testing.T) {
	// Distinct files ⇒ distinct fingerprints, so the union is observable (findings are deduped by
	// kind|file|location, not by title).
	m := panelManager(t,
		seatFake{name: "seat-a", title: "issue A", file: "a.go"},
		seatFake{name: "seat-b", title: "issue B", file: "b.go"},
		seatFake{name: "seat-c", title: "issue C", file: "c.go"},
	)
	ws, _ := makeWorkspace(t)
	out, err := m.RunContext(context.Background(), Request{Workspace: ws, Mode: review.ModeReport, Surface: "cli", Profile: "panel"})
	if err != nil {
		t.Fatalf("run: %v", err)
	}
	if len(out.Panel) != 3 {
		t.Fatalf("executed roster = %d seats, want 3 (one per REQUESTED seat)", len(out.Panel))
	}
	wantIDs := []string{"reviewer", "reviewer-2", "reviewer-3"}
	for i, s := range out.Panel {
		if s.SeatID != wantIDs[i] || s.Index != i+1 {
			t.Errorf("roster[%d] = %q/#%d, want %q/#%d", i, s.SeatID, s.Index, wantIDs[i], i+1)
		}
		if s.Status != "completed" {
			t.Errorf("seat %q status = %q, want completed", s.SeatID, s.Status)
		}
		if s.Rounds < 1 {
			t.Errorf("seat %q ran %d rounds, want >= 1 (every requested seat executes)", s.SeatID, s.Rounds)
		}
	}
	titles := map[string]bool{}
	for _, f := range out.Findings {
		titles[f.Title] = true
	}
	for _, want := range []string{"issue A", "issue B", "issue C"} {
		if !titles[want] {
			t.Errorf("the union of seat findings is missing %q (have %v)", want, titles)
		}
	}
	// The roster is also a run artifact, so the audit record answers "what panel ran".
	b, rerr := os.ReadFile(filepath.Join(out.RunDir, "panel", "roster.json"))
	if rerr != nil {
		t.Fatalf("panel/roster.json: %v", rerr)
	}
	for _, id := range wantIDs {
		if !strings.Contains(string(b), id) {
			t.Errorf("panel/roster.json does not mention seat %q", id)
		}
	}
}

// TestPanel_SeatsAreBlindToEachOther checks that every seat's first-round prompt is identical and no
// seat's prompt contains another seat's finding. Structurally, runSeat passes nil decisions and a
// seat-local `reported` slice.
func TestPanel_SeatsAreBlindToEachOther(t *testing.T) {
	m := panelManager(t,
		seatFake{name: "seat-a", title: "issue A", file: "a.go"},
		seatFake{name: "seat-b", title: "issue B", file: "b.go"},
	)
	// Two rounds per seat and a budget for both, so each seat's second-round prompt exists.
	two, four := 2, 4
	m.Cfg.Review.MaxInnerIterations, m.Cfg.Review.MaxPanelRounds = &two, &four
	ws, _ := makeWorkspace(t)
	out, err := m.RunContext(context.Background(), Request{Workspace: ws, Mode: review.ModeReport, Surface: "cli", Profile: "panel"})
	if err != nil {
		t.Fatalf("run: %v", err)
	}
	read := func(callID string) string {
		b, rerr := os.ReadFile(filepath.Join(out.RunDir, "calls", callID, "prompt.md"))
		if rerr != nil {
			t.Fatalf("prompt for %s: %v", callID, rerr)
		}
		return string(b)
	}
	first, second := read("c-0001"), read("c-0001-s2")
	if first != second {
		t.Errorf("round-1 seat prompts differ; a blind seat may see only the workspace, so every seat's opening prompt must be identical")
	}
	if strings.Contains(first, "issue B") {
		t.Error("seat 1's prompt contains seat 2's finding — blindness violated")
	}
	if strings.Contains(second, "issue A") {
		t.Error("seat 2's prompt contains seat 1's finding — blindness violated")
	}
	// Later rounds carry only the seat's own prior finding.
	for _, tc := range []struct{ callID, own, other string }{
		{"c-0001-i2", "issue A", "issue B"},
		{"c-0001-s2-i2", "issue B", "issue A"},
	} {
		p := read(tc.callID)
		if !strings.Contains(p, tc.own) {
			t.Errorf("%s: the round-2 prompt must carry the seat's own prior finding %q", tc.callID, tc.own)
		}
		if strings.Contains(p, tc.other) {
			t.Errorf("%s: the round-2 prompt contains the other seat's finding %q — blindness violated between rounds", tc.callID, tc.other)
		}
	}
}

// TestPanel_SeatLostAfterARoundKeepsItsFindings: a seat that completed a round and then ran out of
// capacity has answered. Its findings from the completed round are kept and supported by it, it counts
// in `answered`, and the partial-panel disclosure still names it with the rounds it completed.
func TestPanel_SeatLostAfterARoundKeepsItsFindings(t *testing.T) {
	m := panelManager(t,
		seatFake{name: "seat-a", title: "issue A", file: "a.go"},
		seatFake{name: "seat-b", title: "issue B", file: "b.go", quotaOnCall: map[int32]bool{2: true}, calls: &atomic.Int32{}},
	)
	two, four := 2, 4
	m.Cfg.Review.MaxInnerIterations, m.Cfg.Review.MaxPanelRounds = &two, &four
	ws, _ := makeWorkspace(t)
	out, err := m.RunContext(context.Background(), Request{Workspace: ws, Mode: review.ModeReport, Surface: "cli", Profile: "panel"})
	if err != nil {
		t.Fatalf("a capacity loss must not halt the run: %v", err)
	}
	var found bool
	for i, f := range out.Findings {
		if f.Title != "issue B" {
			continue
		}
		found = true
		d := out.Decisions[i]
		if d.AgreementCount != 1 || len(d.SupportingSeats) != 1 || d.SupportingSeats[0].SeatID != "reviewer-2" {
			t.Errorf("the kept finding must be supported by the seat that raised it, got %+v", d.SupportingSeats)
		}
	}
	if !found {
		t.Fatalf("the lost seat's round-1 finding was discarded: %+v", out.Findings)
	}
	partial, ok := out.PartialPanel.(*PartialPanel)
	if !ok || partial == nil {
		t.Fatalf("a seat lost to capacity must be disclosed, got %#v", out.PartialPanel)
	}
	if partial.Configured != 2 || partial.Answered != 2 || len(partial.Lost) != 1 || partial.Lost[0].RoundsCompleted != 1 {
		t.Errorf("partial panel = %+v, want 2 configured, 2 answered, one lost seat after 1 round", partial)
	}
	if s := out.Panel[1]; s.Status != "completed" || s.ReasonCode != ReasonPanelDegraded || s.Rounds != 1 {
		t.Errorf("roster seat 2 = %q/%q after %d round(s), want completed/%s after 1", s.Status, s.ReasonCode, s.Rounds, ReasonPanelDegraded)
	}
}

// TestPanel_PartialPanelAccumulatesAcrossCycles: a seat lost to capacity in one outer cycle and
// answering in the next stays disclosed, naming the cycle that lost it, because the panel that decided
// cycle 1's write was short a seat. Answered describes the latest cycle, which ran in full. A finding
// applied in the first cycle stays on the final result, so the list agrees with the count.
func TestPanel_PartialPanelAccumulatesAcrossCycles(t *testing.T) {
	m := panelManager(t,
		seatFake{name: "seat-a", title: "issue A", file: "main.go"},
		seatFake{name: "seat-b", title: "issue B", file: "absent.go", quotaOnCall: map[int32]bool{1: true}, calls: &atomic.Int32{}},
	)
	three := 3
	m.Cfg.Review.MaxOuterCycles = &three
	ws, _ := makeWorkspace(t)
	out, err := m.RunContext(context.Background(), Request{Workspace: ws, Mode: review.ModeApply, Surface: "cli", Profile: "panel"})
	if err != nil {
		t.Fatalf("apply: %v", err)
	}
	p, _ := out.PartialPanel.(*PartialPanel)
	if p == nil {
		t.Fatalf("a seat lost in cycle 1 must stay disclosed after a full later cycle, got %#v", out.PartialPanel)
	}
	if p.Configured != 2 || p.Answered != 2 {
		t.Errorf("partial panel = %d of %d answered, want 2 of 2 (the latest cycle ran in full)", p.Answered, p.Configured)
	}
	if len(p.Lost) != 1 || p.Lost[0].SeatID != "reviewer-2" || p.Lost[0].Cycle != 1 {
		t.Errorf("lost = %+v, want reviewer-2 lost in cycle 1 only", p.Lost)
	}
	if s := p.Summary(); !strings.Contains(s, "cycle 1") || !strings.Contains(s, "latest cycle") {
		t.Errorf("the summary must name the cycle that lost the seat: %s", s)
	}
	if out.Applied != 1 {
		t.Fatalf("applied = %d, want 1", out.Applied)
	}
	applied := 0
	for i, f := range out.Findings {
		if f.Title == "issue A" && out.Decisions[i].State == review.StateApplied {
			applied++
		}
	}
	if applied != 1 {
		t.Errorf("the finding applied in cycle 1 must be listed as applied on the final result, got %+v / %+v", out.Findings, out.Decisions)
	}
}

// TestPanel_SeatLostInEveryCycleIsListedPerCycle: a seat lost in two cycles appears once per cycle,
// and Answered is the latest cycle's count.
func TestPanel_SeatLostInEveryCycleIsListedPerCycle(t *testing.T) {
	m := panelManager(t,
		seatFake{name: "seat-a", title: "issue A", file: "main.go"},
		seatFake{name: "seat-b", title: "issue B", file: "absent.go", quotaOnCall: map[int32]bool{1: true, 2: true}, calls: &atomic.Int32{}},
	)
	three := 3
	m.Cfg.Review.MaxOuterCycles = &three
	ws, _ := makeWorkspace(t)
	out, err := m.RunContext(context.Background(), Request{Workspace: ws, Mode: review.ModeApply, Surface: "cli", Profile: "panel"})
	if err != nil {
		t.Fatalf("apply: %v", err)
	}
	p, _ := out.PartialPanel.(*PartialPanel)
	if p == nil {
		t.Fatalf("lost seats must be disclosed, got %#v", out.PartialPanel)
	}
	if len(p.Lost) != 2 || p.Lost[0].Cycle != 1 || p.Lost[1].Cycle != 2 {
		t.Errorf("lost = %+v, want reviewer-2 in cycle 1 and in cycle 2", p.Lost)
	}
	if p.Answered != 1 || p.Configured != 2 {
		t.Errorf("partial panel = %d of %d answered, want 1 of 2", p.Answered, p.Configured)
	}
}

// TestPanel_NoSeatAnsweredHalts: a cycle in which every seat was lost to capacity before answering
// reviewed nothing, so it halts (panel_no_seat_answered) rather than completing as a clean review. The
// halt takes the lowest-index lost seat's exit code and signal, and names every seat with its cause.
// MUTATION: remove the zero-answered check in runPanel and the run completes.
func TestPanel_NoSeatAnsweredHalts(t *testing.T) {
	m := panelManager(t,
		seatFake{name: "seat-a", title: "issue A", file: "a.go", quotaOnCall: map[int32]bool{1: true}, calls: &atomic.Int32{}},
		seatFake{name: "seat-b", title: "issue B", file: "b.go", quotaOnCall: map[int32]bool{1: true}, calls: &atomic.Int32{}},
	)
	ws, _ := makeWorkspace(t)
	out, err := m.RunContext(context.Background(), Request{Workspace: ws, Mode: review.ModeReport, Surface: "cli", Profile: "panel"})
	if err == nil || out.Status != "halted" {
		t.Fatalf("a panel no seat answered must halt, got status %q err %v", out.Status, err)
	}
	if got := fault.ReasonOf(err); got != ReasonPanelNoSeatAnswered {
		t.Errorf("reasonCode = %q, want %q", got, ReasonPanelNoSeatAnswered)
	}
	if got := fault.CodeOf(err); got != fault.Adapter {
		t.Errorf("exit code = %d, want %d (the lost seat's own: a quota failure exits non-zero)", got, fault.Adapter)
	}
	if got := fault.SignalOf(err); got != string(modelcall.SignalQuotaExhausted) {
		t.Errorf("signal = %q, want %q", got, modelcall.SignalQuotaExhausted)
	}
	for _, want := range []string{"reviewer (seat-a/", "reviewer-2 (seat-b/", "quota_exhausted"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("the halt must name every seat and its cause; missing %q in %q", want, err.Error())
		}
	}
	if len(out.Panel) != 2 {
		t.Errorf("roster = %+v, want both seats", out.Panel)
	}
	if len(out.Decisions) != 0 {
		t.Errorf("a cycle no seat answered must adjudicate nothing, got %d decision(s)", len(out.Decisions))
	}
}

// TestPanel_LaterCycleNoSeatAnsweredHalts: the rule is per cycle. Cycle 1 answered and applied; cycle 2
// lost every seat, so the run halts there instead of declaring the review stable.
func TestPanel_LaterCycleNoSeatAnsweredHalts(t *testing.T) {
	m := panelManager(t,
		seatFake{name: "seat-a", title: "issue A", file: "main.go", quotaOnCall: map[int32]bool{2: true}, calls: &atomic.Int32{}},
		seatFake{name: "seat-b", title: "issue B", file: "absent.go", quotaOnCall: map[int32]bool{1: true, 2: true}, calls: &atomic.Int32{}},
	)
	one, three := 1, 3
	m.Cfg.Review.MaxInnerIterations, m.Cfg.Review.MaxOuterCycles = &one, &three
	ws, _ := makeWorkspace(t)
	out, err := m.RunContext(context.Background(), Request{Workspace: ws, Mode: review.ModeApply, Surface: "cli", Profile: "panel"})
	if err == nil || fault.ReasonOf(err) != ReasonPanelNoSeatAnswered {
		t.Fatalf("want a %s halt in cycle 2, got status %q err %v", ReasonPanelNoSeatAnswered, out.Status, err)
	}
	if !strings.Contains(err.Error(), "cycle 2") {
		t.Errorf("the halt must name the cycle no seat answered: %v", err)
	}
}

// TestPanel_OneSeatKeepsHistoricalCallIDs pins the compatibility that the golden run depends on: a
// panel of one writes exactly the call directories the pre-panel single reviewer wrote.
func TestPanel_OneSeatKeepsHistoricalCallIDs(t *testing.T) {
	for _, tc := range []struct {
		seat, round int
		want        string
	}{
		{0, 1, "c-0001"},
		{0, 2, "c-0001-i2"},
		{1, 1, "c-0001-s2"},
		{1, 3, "c-0001-s2-i3"},
	} {
		if got := seatCallID("c-0001", tc.seat, tc.round); got != tc.want {
			t.Errorf("seatCallID(seat %d, round %d) = %q, want %q", tc.seat, tc.round, got, tc.want)
		}
	}
}

// TestPanel_IdentityMismatchHaltsTheRun: proof that a different model served one seat of a blind panel
// halts the run (Class E, a model fault). The seat is never silently dropped: dropping it would shrink
// the panel the agreement counts are computed over, and keeping it would count a model nobody chose.
func TestPanel_IdentityMismatchHaltsTheRun(t *testing.T) {
	m := panelManager(t,
		seatFake{name: "seat-a", title: "issue A", file: "a.go"},
		seatFake{name: "seat-b", title: "issue B", file: "b.go", actual: "some-other-model"},
	)
	ws, _ := makeWorkspace(t)
	out, err := m.RunContext(context.Background(), Request{Workspace: ws, Mode: review.ModeReport, Surface: "cli", Profile: "panel"})
	if fault.CodeOf(err) != fault.Model || fault.ReasonOf(err) != "model_identity_mismatch" {
		t.Fatalf("a seat identity mismatch must halt as a model fault, got %v", err)
	}
	if out.Halt == nil || *out.Halt != "E" {
		t.Errorf("halt class = %v, want E", out.Halt)
	}
	if len(out.Panel) != 2 {
		t.Fatalf("roster = %d seats, want 2 — the mismatching seat must stay on the record", len(out.Panel))
	}
	if s := out.Panel[1]; s.Status != "halted" || s.ReasonCode != "model_identity_mismatch" {
		t.Errorf("seat %s = %q (%q), want halted for model_identity_mismatch", s.SeatID, s.Status, s.ReasonCode)
	}
}

// TestPanel_MismatchWithQuotaSignalHalts: a seat whose identity mismatches halts the run as Class E
// even when its output also carried a capacity signal; it is never recorded as a lost seat.
func TestPanel_MismatchWithQuotaSignalHalts(t *testing.T) {
	m := panelManager(t,
		seatFake{name: "seat-a", title: "issue A", file: "a.go"},
		seatFake{name: "seat-b", title: "issue B", file: "b.go", actual: "some-other-model", signal: modelcall.SignalQuotaExhausted},
	)
	ws, _ := makeWorkspace(t)
	out, err := m.RunContext(context.Background(), Request{Workspace: ws, Mode: review.ModeReport, Surface: "cli", Profile: "panel"})
	if fault.CodeOf(err) != fault.Model || fault.ReasonOf(err) != "model_identity_mismatch" {
		t.Fatalf("a mismatch must halt as a model fault even with a quota signal, got %v", err)
	}
	if out.Halt == nil || *out.Halt != "E" {
		t.Errorf("halt class = %v, want E", out.Halt)
	}
}

// TestPanel_ModelUnavailableHaltsClassD: an executor that refuses because it does not offer the
// requested model halts the run as a model fault, Class D, reason model_unavailable.
func TestPanel_ModelUnavailableHaltsClassD(t *testing.T) {
	m := panelManager(t,
		seatFake{name: "seat-a", title: "issue A", file: "a.go"},
		seatFake{name: "seat-b", unavailable: true},
	)
	ws, _ := makeWorkspace(t)
	out, err := m.RunContext(context.Background(), Request{Workspace: ws, Mode: review.ModeReport, Surface: "cli", Profile: "panel"})
	if fault.CodeOf(err) != fault.Model || fault.ReasonOf(err) != "model_unavailable" {
		t.Fatalf("an unavailable model must halt as a model fault with reason model_unavailable, got %v", err)
	}
	if out.Halt == nil || *out.Halt != "D" {
		t.Errorf("halt class = %v, want D", out.Halt)
	}
}

// TestPanel_IdentityMismatchOutranksAnEarlierSeatFailure: when an earlier seat fails for an ordinary
// reason and a later seat proves a substitution, the run halts as Class E. Seat order must not let
// the unrelated failure hide the mismatch.
func TestPanel_IdentityMismatchOutranksAnEarlierSeatFailure(t *testing.T) {
	m := panelManager(t,
		seatFake{name: "seat-a", unavailable: true},
		seatFake{name: "seat-b", title: "issue B", file: "b.go", actual: "some-other-model"},
	)
	ws, _ := makeWorkspace(t)
	out, err := m.RunContext(context.Background(), Request{Workspace: ws, Mode: review.ModeReport, Surface: "cli", Profile: "panel"})
	if fault.ReasonOf(err) != "model_identity_mismatch" {
		t.Fatalf("the proven mismatch must decide the halt, got %v", err)
	}
	if out.Halt == nil || *out.Halt != "E" {
		t.Errorf("halt class = %v, want E", out.Halt)
	}
}

func TestWeakestTier(t *testing.T) {
	order := []string{review.VerifVerified, review.VerifObserved, review.VerifReported, review.VerifAmbiguous, review.VerifUnknown, review.VerifMismatch}
	for i := range order {
		for j := i + 1; j < len(order); j++ {
			if got := weakestTier(order[i], order[j]); got != order[j] {
				t.Errorf("weakestTier(%s, %s) = %s, want %s", order[i], order[j], got, order[j])
			}
			if got := weakestTier(order[j], order[i]); got != order[j] {
				t.Errorf("weakestTier(%s, %s) = %s, want %s", order[j], order[i], got, order[j])
			}
		}
	}
	for _, peer := range []string{review.VerifAccepted, review.VerifSelfReported} {
		if got := weakestTier(review.VerifReported, peer); got != review.VerifReported {
			t.Errorf("equal ranks keep the earlier tier: got %s", got)
		}
	}
	if got := weakestTier("", review.VerifObserved); got != review.VerifObserved {
		t.Errorf("an empty tier yields the other: %s", got)
	}
}

// TestPanel_ProvenanceIsHostComputed checks that the host records agreement counts and supporting seats
// on the decision, a finding two seats reported carries both, and seats that ran without reporting it
// are recorded as dissent.
func TestPanel_ProvenanceIsHostComputed(t *testing.T) {
	m := panelManager(t,
		seatFake{name: "seat-a", title: "shared issue", file: "shared.go"},
		seatFake{name: "seat-b", title: "shared issue", file: "shared.go"}, // same fingerprint → agreement 2
		seatFake{name: "seat-c", title: "lone issue", file: "lone.go"},
	)
	ws, _ := makeWorkspace(t)
	out, err := m.RunContext(context.Background(), Request{Workspace: ws, Mode: review.ModeReport, Surface: "cli", Profile: "panel"})
	if err != nil {
		t.Fatalf("run: %v", err)
	}
	byTitle := map[string]review.Decision{}
	for i, f := range out.Findings {
		if i < len(out.Decisions) {
			byTitle[f.Title] = out.Decisions[i]
		}
	}
	shared, ok := byTitle["shared issue"]
	if !ok {
		t.Fatalf("no decision for the corroborated finding (findings: %+v)", out.Findings)
	}
	if shared.AgreementCount != 2 || len(shared.SupportingSeats) != 2 {
		t.Errorf("corroborated finding: agreement %d / %d supporting seats, want 2/2 — the count is host arithmetic over which seats reported it",
			shared.AgreementCount, len(shared.SupportingSeats))
	}
	if len(shared.DissentingSeats) != 1 || shared.DissentingSeats[0] != "reviewer-3" {
		t.Errorf("dissent = %v, want [reviewer-3] (the seat that ran and did not report it)", shared.DissentingSeats)
	}
	lone := byTitle["lone issue"]
	if lone.AgreementCount != 1 {
		t.Errorf("single-source finding: agreement %d, want 1", lone.AgreementCount)
	}
}

// TestPanel_DifferentLabelsForOnePlaceAgree: one seat names the function, another gives its lines.
// Both resolve to overlapping spans of the file the seats were shown, so they are one finding that two
// seats support, not two findings each "contested".
func TestPanel_DifferentLabelsForOnePlaceAgree(t *testing.T) {
	m := panelManager(t,
		seatFake{name: "seat-a", title: "main ignores errors", file: "main.go", location: "main"},
		seatFake{name: "seat-b", title: "unchecked error in main", file: "main.go", location: "3"},
		seatFake{name: "seat-c", title: "elsewhere", file: "main.go", location: "Unknown thing"},
	)
	ws, _ := makeWorkspace(t)
	out, err := m.RunContext(context.Background(), Request{Workspace: ws, Mode: review.ModeReport, Surface: "cli", Profile: "panel"})
	if err != nil {
		t.Fatalf("run: %v", err)
	}
	if len(out.Findings) != 2 {
		t.Fatalf("findings = %+v, want the two labels of main merged and the unresolved one apart", out.Findings)
	}
	for i, f := range out.Findings {
		d := out.Decisions[i]
		switch f.Location {
		case "main", "3":
			if d.AgreementCount != 2 || !strings.Contains(f.Detail, "Also reported at this location") {
				t.Errorf("merged finding: agreement %d, detail %q; want 2 seats and the other title carried", d.AgreementCount, f.Detail)
			}
		default:
			if d.AgreementCount != 1 {
				t.Errorf("unresolved finding: agreement %d, want 1", d.AgreementCount)
			}
		}
	}
}

// TestPanel_WeakIdentitySupportIsAppliableAndLabeled checks that a finding supported only by
// weak-identity seats is applyable, with each supporting seat's tier recorded. Identity is recorded,
// never acted on (../../../../docs/model-identity.md), because a proven model cannot reliably be told
// from a claimed one.
func TestPanel_WeakIdentitySupportIsAppliableAndLabeled(t *testing.T) {
	finding := func(title, file string) review.Finding {
		return review.Finding{ID: "x", Title: title, Kind: review.KindFail, Severity: review.SeverityHigh, File: file, Location: "1"}
	}
	weakOnly := finding("weak only", "weak.go")
	mixed := finding("mixed support", "mixed.go")
	adj := adjudication.Judge([]review.Finding{weakOnly, weakOnly, mixed}, nil) // duplicates dedup

	weak1 := review.SeatRef{SeatID: "reviewer", IdentityTier: review.SeatIdentitySelfReported}
	weak2 := review.SeatRef{SeatID: "reviewer-2", IdentityTier: review.SeatIdentityUnknown}
	strong := review.SeatRef{SeatID: "reviewer-3", IdentityTier: review.SeatIdentityVerified}
	p := panelResult{
		completed: []review.SeatRef{weak1, weak2, strong},
		support: map[string][]review.SeatRef{
			schema.Fingerprint(weakOnly): {weak1, weak2},
			schema.Fingerprint(mixed):    {weak2, strong},
		},
	}
	attachPanelProvenance(&adj, p)

	for i, f := range adj.Findings {
		d := adj.Decisions[i]
		switch f.Title {
		case "weak only":
			if d.AgreementCount != 2 {
				t.Errorf("finding lost its provenance through dedup: agreement %d, want 2", d.AgreementCount)
			}
			if d.ApplyRefusalReason != "" || d.Applyable != nil {
				t.Errorf("weak-identity support must NOT refuse a finding for apply, got applyable=%v reason=%q",
					d.Applyable, d.ApplyRefusalReason)
			}
			// The tiers are still on the record — that is the whole remaining job of identity here.
			for _, s := range d.SupportingSeats {
				if s.IdentityTier == "" {
					t.Errorf("supporting seat %s lost its identity tier: %+v", s.SeatID, s)
				}
			}
		case "mixed support":
			if d.ApplyRefusalReason != "" {
				t.Errorf("mixed support must not be refused either, got refusal %q", d.ApplyRefusalReason)
			}
		}
	}
}

// TestPanelBudget_RefusesBudgetBelowSeatCount checks that a run budget that cannot give every seat one
// round is a configuration error rather than a silently smaller panel.
func TestPanelBudget_RefusesBudgetBelowSeatCount(t *testing.T) {
	two := 2
	if _, err := newPanelBudget(&two, 4, 3); err == nil {
		t.Fatal("a budget of 2 with 3 seats must be refused")
	}
	b, err := newPanelBudget(nil, 4, 1)
	if err != nil {
		t.Fatalf("default budget: %v", err)
	}
	if b.total != 4 {
		t.Errorf("a panel of one gets %d rounds, want maxInnerIterations (4) — today's inner loop unchanged", b.total)
	}
	if b, err = newPanelBudget(nil, 8, review.MaxReviewerSeats); err != nil || b.total != defaultPanelRoundCeiling {
		t.Errorf("a full panel's default budget = %v (err %v), want the ceiling %d", b.total, err, defaultPanelRoundCeiling)
	}
}

// TestPanel_BudgetCapsRoundsNotSeats checks that an exhausted budget stops seats stabilizing, as the
// roster records, and never removes a seat.
func TestPanel_BudgetCapsRoundsNotSeats(t *testing.T) {
	m := panelManager(t,
		seatFake{name: "seat-a", title: "issue A", file: "a.go"},
		seatFake{name: "seat-b", title: "issue B", file: "b.go"},
	)
	two := 2 // exactly one round per seat: enough to run every seat, not enough to stabilize
	m.Cfg.Review.MaxPanelRounds = &two
	ws, _ := makeWorkspace(t)
	out, err := m.RunContext(context.Background(), Request{Workspace: ws, Mode: review.ModeReport, Surface: "cli", Profile: "panel"})
	if err != nil {
		t.Fatalf("run: %v", err)
	}
	if len(out.Panel) != 2 {
		t.Fatalf("roster = %d seats, want 2 — the budget bounds ROUNDS, never the seat count", len(out.Panel))
	}
	for _, s := range out.Panel {
		if s.Rounds != 1 {
			t.Errorf("seat %q ran %d rounds under a 2-round budget, want exactly its guaranteed first round", s.SeatID, s.Rounds)
		}
	}
}
