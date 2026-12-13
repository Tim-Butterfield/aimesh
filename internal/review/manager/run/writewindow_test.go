package run

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/Tim-Butterfield/aimesh/internal/audit"
	"github.com/Tim-Butterfield/aimesh/internal/fake"
	"github.com/Tim-Butterfield/aimesh/internal/fault"
	"github.com/Tim-Butterfield/aimesh/internal/review"
	"github.com/Tim-Butterfield/aimesh/internal/workspace"
	"github.com/Tim-Butterfield/modelcall"
)

// twoFindingRequest is scriptedRequest with two accepted findings about the same file, so the
// scripted remediator's one answer is planned for both.
func twoFindingRequest(t *testing.T, ws string, mode review.Mode) RemediateRequest {
	t.Helper()
	req := scriptedRequest(t, ws, mode)
	req.Findings = []review.Finding{
		{ID: "F1", Title: "first", Kind: review.KindRisk, Severity: review.SeverityMedium, File: "sample.go"},
		{ID: "F2", Title: "second", Kind: review.KindRisk, Severity: review.SeverityMedium, File: "sample.go", Location: "40"},
	}
	req.Decisions = []review.Decision{
		{FindingID: "F1", Valid: true, State: review.StateReportedValid},
		{FindingID: "F2", Valid: true, State: review.StateReportedValid},
	}
	return req
}

// TestRemediate_LaterFindingCannotReuseAnEarlierFindingsAnchor: both findings are planned against the
// same bytes and name the same anchor. Applying the second against the copy the first already edited
// would edit the first one's replacement, so the second is refused and only one edit lands.
func TestRemediate_LaterFindingCannotReuseAnEarlierFindingsAnchor(t *testing.T) {
	m, ws := scriptedFixture(t, remediationJSON(t,
		review.Edit{File: "sample.go", Anchor: "return 1", Replacement: "return 1 + 1"},
	))
	out, err := m.Remediate(context.Background(), twoFindingRequest(t, ws, review.ModeApply))
	if err != nil {
		t.Fatalf("remediate: %v", err)
	}
	r := readReceipt(t, out.RunDir)
	if len(r.Applied) != 1 || r.Applied[0].FindingID != "F1" {
		t.Fatalf("receipt.applied = %+v, want only F1", r.Applied)
	}
	if len(r.NotApplied) != 1 || r.NotApplied[0].FindingID != "F2" || r.NotApplied[0].Reason != reasonAnchorDisturbed {
		t.Fatalf("receipt.notApplied = %+v, want F2 refused as %s", r.NotApplied, reasonAnchorDisturbed)
	}
	if got := read(t, filepath.Join(ws, "sample.go")); got != "package sample\n\nfunc Sample() int { return 1 + 1 }\n" {
		t.Fatalf("the second finding's edit landed on the first one's replacement:\n%s", got)
	}
}

// TestAnchorsDisturbed_CountChange: an earlier edit that adds an occurrence of a later anchor elsewhere
// moves that anchor's occurrence index even though the spans do not overlap.
func TestAnchorsDisturbed_CountChange(t *testing.T) {
	root := t.TempDir()
	original := "a X b X c"
	if err := os.WriteFile(filepath.Join(root, "f.txt"), []byte("a X X b X c"), 0o644); err != nil {
		t.Fatal(err)
	}
	later := []review.Edit{{File: "f.txt", Anchor: "X", Occurrence: 2, Replacement: "Y"}}
	claimed := map[string][]byteRange{"f.txt": {{0, 1}}}
	touched := map[string]bool{"f.txt": true}
	if got := anchorsDisturbed(root, later, map[string]string{"f.txt": original}, claimed, touched); got != "f.txt" {
		t.Fatalf("a changed occurrence count must disturb the anchor, got %q", got)
	}
	if got := anchorsDisturbed(root, later, map[string]string{"f.txt": original}, claimed, map[string]bool{}); got != "" {
		t.Fatalf("an untouched file cannot disturb an anchor, got %q", got)
	}
}

// TestAnchorsDisturbed_RemovedAndReinsertedOccurrence: an earlier finding replaced the first "foo"
// and END, and its replacement for END reintroduced a "foo". The count is unchanged, but occurrence 2
// now names the inserted text, so the later edit would land in the wrong place.
func TestAnchorsDisturbed_RemovedAndReinsertedOccurrence(t *testing.T) {
	root := t.TempDir()
	original := "foo\nfoo\nEND"
	// "foo" (0..3) became "bar", and "END" (8..11) became "foo\nEND".
	if err := os.WriteFile(filepath.Join(root, "f.txt"), []byte("bar\nfoo\nfoo\nEND"), 0o644); err != nil {
		t.Fatal(err)
	}
	later := []review.Edit{{File: "f.txt", Anchor: "foo", Occurrence: 2, Replacement: "baz"}}
	claimed := map[string][]byteRange{"f.txt": {{0, 3}, {8, 11}}}
	touched := map[string]bool{"f.txt": true}
	if got := anchorsDisturbed(root, later, map[string]string{"f.txt": original}, claimed, touched); got != "f.txt" {
		t.Fatalf("an occurrence removed and another inserted must disturb the anchor, got %q", got)
	}
	// An earlier edit away from every occurrence leaves the anchor alone.
	if err := os.WriteFile(filepath.Join(root, "f.txt"), []byte("foo\nfoo\nEOF"), 0o644); err != nil {
		t.Fatal(err)
	}
	if got := anchorsDisturbed(root, later, map[string]string{"f.txt": original}, map[string][]byteRange{"f.txt": {{8, 11}}}, touched); got != "" {
		t.Fatalf("an edit away from the anchor's occurrences must not disturb it, got %q", got)
	}
}

// TestRemediate_CancelledWindowAccountsForEveryFinding: a window cancelled after its journal is durable
// records each planned finding as not applied with the cancellation's reason, so the receipt accounts
// for every finding it was given; and since no commit-attempt marker was written, none is claimed.
func TestRemediate_CancelledWindowAccountsForEveryFinding(t *testing.T) {
	m, ws := remediateFixture(t, true)
	req := selectiveRequest(t, ws, review.ModeApply)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	req.OnJournal = func(Journal) { cancel() }
	out, err := m.Remediate(ctx, req)
	if fault.ReasonOf(err) != ReasonRemediateCancelled {
		t.Fatalf("reasonCode = %q, want %q (err=%v)", fault.ReasonOf(err), ReasonRemediateCancelled, err)
	}
	r := readReceipt(t, out.RunDir)
	if len(r.Intended) == 0 {
		t.Fatal("the journal planned nothing, so this proves nothing")
	}
	got := map[string]string{}
	for _, na := range r.NotApplied {
		got[na.FindingID] = na.Reason
	}
	for _, id := range []string{"F1", "F2"} {
		if got[id] != ReasonRemediateCancelled {
			t.Errorf("finding %s: notApplied reason = %q, want %q (notApplied %+v)", id, got[id], ReasonRemediateCancelled, r.NotApplied)
		}
	}
	if r.CommitAttempted || len(r.Applied) != 0 {
		t.Errorf("receipt = %+v, want no attempt and nothing applied", r)
	}
}

// TestRemediate_NoOpEditIsNotApplied: a finding whose hunks leave the file byte-identical wrote
// nothing, so it is recorded as skipped rather than counted as applied. (The parser refuses a single
// hunk whose replacement equals its anchor; two hunks that undo each other reach the write path.)
func TestRemediate_NoOpEditIsNotApplied(t *testing.T) {
	m, ws := scriptedFixture(t, remediationJSON(t,
		review.Edit{File: "sample.go", Anchor: "return 1", Replacement: "return 2"},
		review.Edit{File: "sample.go", Anchor: "return 2", Replacement: "return 1"},
	))
	before := read(t, filepath.Join(ws, "sample.go"))
	out, err := m.Remediate(context.Background(), scriptedRequest(t, ws, review.ModeApply))
	if err != nil {
		t.Fatalf("remediate: %v", err)
	}
	if out.Applied() != 0 {
		t.Fatalf("applied = %d, want 0 for an edit that changed nothing", out.Applied())
	}
	r := readReceipt(t, out.RunDir)
	if len(r.NotApplied) != 1 || r.NotApplied[0].Reason != reasonEditNoChange || r.NotApplied[0].State != string(review.StateSkipped) {
		t.Fatalf("receipt.notApplied = %+v, want F1 skipped as %s", r.NotApplied, reasonEditNoChange)
	}
	if len(r.Files) != 0 || read(t, filepath.Join(ws, "sample.go")) != before {
		t.Fatalf("nothing may be written, receipt files %v", r.Files)
	}
}

// TestRemediate_PatchModeRefusesASaveMadeDuringTheWindow: patch mode has no commit to check the live
// destinations, so a save made after the copy would become the diff's base and the published patch
// would revert it. The patch is refused instead.
func TestRemediate_PatchModeRefusesASaveMadeDuringTheWindow(t *testing.T) {
	m, ws := remediateFixture(t, true)
	target := filepath.Join(ws, "sample.go")
	const saved = "package sample\n\nfunc Sample() int { return 9 }\n"
	req := baseRequest(t, ws, review.ModePatch)
	req.OnJournal = func(Journal) {
		if err := os.WriteFile(target, []byte(saved), 0o644); err != nil {
			t.Errorf("save: %v", err)
		}
	}
	out, err := m.Remediate(context.Background(), req)
	if got := fault.ReasonOf(err); got != ReasonStaleDecisionSet {
		t.Fatalf("reasonCode = %q, want %q (err=%v)", got, ReasonStaleDecisionSet, err)
	}
	if _, serr := os.Stat(filepath.Join(out.RunDir, "patches", "changes.patch")); serr == nil {
		t.Fatal("a patch taken against an unreviewed base was published")
	}
	r := readReceipt(t, out.RunDir)
	if r.Status != "halted" || len(r.Applied) != 0 || r.BaseHashesVerified != 1 {
		t.Fatalf("receipt = %+v, want halted, nothing applied, the one pre-window verification counted", r)
	}
	if read(t, target) != saved {
		t.Fatal("patch mode must never write the live workspace")
	}
}

// TestRemediate_TrustedRootsAreEnforcedBeforeAnyRead: a stored set whose workspace is outside the
// roots in force is refused as a scope refusal before its pinned files are read, so a changed file
// there is never reported as stale.
func TestRemediate_TrustedRootsAreEnforcedBeforeAnyRead(t *testing.T) {
	m, ws := remediateFixture(t, true)
	req := baseRequest(t, ws, review.ModeApply)
	req.TrustedRoots = []string{t.TempDir()}
	if err := os.WriteFile(filepath.Join(ws, "sample.go"), []byte("package sample\n// changed\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	out, err := m.Remediate(context.Background(), req)
	if fault.CodeOf(err) != fault.Containment || fault.ReasonOf(err) == ReasonStaleDecisionSet {
		t.Fatalf("want a containment refusal ahead of the staleness check, got %s (err=%v)", fault.ReasonOf(err), err)
	}
	if r := readReceipt(t, out.RunDir); r.BaseHashesVerified != 0 {
		t.Fatalf("baseHashesVerified = %d, want 0: nothing was compared", r.BaseHashesVerified)
	}
}

// TestRemediate_RefusalReceiptsCountNoUnverifiedPins: a receipt counts only the pins a comparison
// with the live tree confirmed, so an identity refusal and a stale refusal count none.
func TestRemediate_RefusalReceiptsCountNoUnverifiedPins(t *testing.T) {
	m, ws := remediateFixture(t, true)
	req := baseRequest(t, ws, review.ModeApply)
	req.WorkspaceIdentity = WorkspaceIdentity{}
	out, err := m.Remediate(context.Background(), req)
	if got := fault.ReasonOf(err); got != ReasonWorkspaceUnbound {
		t.Fatalf("unbound request: reasonCode = %q, want %q (err=%v)", got, ReasonWorkspaceUnbound, err)
	}
	if r := readReceipt(t, out.RunDir); r.ReasonCode != ReasonWorkspaceUnbound || r.BaseHashesVerified != 0 {
		t.Errorf("unbound refusal receipt: reasonCode = %q, baseHashesVerified = %d, want %q and 0",
			r.ReasonCode, r.BaseHashesVerified, ReasonWorkspaceUnbound)
	}
	req = baseRequest(t, ws, review.ModeApply)
	if werr := os.WriteFile(filepath.Join(ws, "sample.go"), []byte("package sample\n// changed\n"), 0o644); werr != nil {
		t.Fatal(werr)
	}
	out, err = m.Remediate(context.Background(), req)
	if got := fault.ReasonOf(err); got != ReasonStaleDecisionSet {
		t.Fatalf("stale request: reasonCode = %q, want %q (err=%v)", got, ReasonStaleDecisionSet, err)
	}
	if r := readReceipt(t, out.RunDir); r.ReasonCode != ReasonStaleDecisionSet || r.BaseHashesVerified != 0 {
		t.Errorf("stale refusal: baseHashesVerified = %d, want 0", r.BaseHashesVerified)
	}
}

// TestRemediate_ClassEKeepsItsClassWhenTheReceiptCannotBeWritten: a proven identity mismatch exits as
// a model fault even when the receipt for the halted window cannot be persisted.
func TestRemediate_ClassEKeepsItsClassWhenTheReceiptCannotBeWritten(t *testing.T) {
	body := remediationJSON(t, review.Edit{File: "sample.go", Anchor: "return 1", Replacement: "return 2"})
	m, ws := scriptedFixture(t, body)
	m.Adapters["scripted"] = mismatchRemediator{scriptedRemediator{name: "scripted", body: body}}
	req := scriptedRequest(t, ws, review.ModeApply)
	req.OnEvent = func(ev audit.EventLine) {
		if ev.EventType != "remediation_started" {
			return
		}
		if err := os.MkdirAll(filepath.Join(m.ArtifactDir, ev.RunID, "remediation", "receipt.json"), 0o755); err != nil {
			t.Errorf("plant obstruction: %v", err)
		}
	}
	_, err := m.Remediate(context.Background(), req)
	f, ok := errors.AsType[*fault.Fault](err)
	if !ok || f.Code != fault.Model || f.Halt != "E" || f.Reason() != "model_identity_mismatch" {
		t.Fatalf("want the Class E model fault to survive, got %v", err)
	}
	if !strings.Contains(err.Error(), "could NOT be recorded") {
		t.Errorf("the unwritable receipt must still be stated: %v", err)
	}
}

// TestGovernedWrite_EachWindowKeepsItsOwnPatch: a converging apply writes in more than one window, and
// each window's patch is the undo for that window, so no window overwrites another's patch and each
// receipt's digest matches the file it names.
func TestGovernedWrite_EachWindowKeepsItsOwnPatch(t *testing.T) {
	m, ws := remediateFixture(t, true)
	run, err := audit.NewRun(m.ArtifactDir, "", time.Now())
	if err != nil {
		t.Fatal(err)
	}
	id, err := CaptureWorkspaceIdentity(ws)
	if err != nil {
		t.Fatal(err)
	}
	window := func(n int, artifacts, patches string) Receipt {
		t.Helper()
		f := review.Finding{ID: fmt.Sprintf("F%d", n), Title: fmt.Sprintf("issue %d", n), Kind: review.KindRisk, Severity: review.SeverityMedium, File: "sample.go"}
		res, werr := m.governedWrite(context.Background(), run, writeRequest{
			Workspace: ws, Identity: id, Mode: review.ModeApply, Artifacts: artifacts, Patches: patches,
			Findings: []review.Finding{f}, Decisions: []review.Decision{{FindingID: f.ID, Valid: true, State: review.StateReportedValid}},
			Accept: AcceptedForApply, Shown: map[string]bool{"sample.go": true}, PinsFromCopy: true,
		})
		if werr != nil || !res.Committed {
			t.Fatalf("window %d: committed=%v err=%v", n, res.Committed, werr)
		}
		return res.Receipt
	}
	r1 := window(1, "", "")
	r2 := window(2, "remediation/cycle-2", "patches/cycle-2")
	if r1.PatchArtifact != "patches/changes.patch" || r2.PatchArtifact != "patches/cycle-2/changes.patch" {
		t.Fatalf("patch artifacts = %q, %q", r1.PatchArtifact, r2.PatchArtifact)
	}
	for _, r := range []Receipt{r1, r2} {
		b, rerr := os.ReadFile(filepath.Join(run.Dir, filepath.FromSlash(r.PatchArtifact)))
		if rerr != nil {
			t.Fatalf("read %s: %v", r.PatchArtifact, rerr)
		}
		sum := sha256.Sum256(b)
		if got := "sha256:" + hex.EncodeToString(sum[:]); got != r.PatchSHA256 {
			t.Errorf("%s digest %s does not match its receipt's %s", r.PatchArtifact, got, r.PatchSHA256)
		}
		if r.BaseHashesVerified != 1 {
			t.Errorf("%s: baseHashesVerified = %d, want the one committed destination", r.PatchArtifact, r.BaseHashesVerified)
		}
	}
	mustExist(t, filepath.Join(run.Dir, "patches", "cycle-2", "patch-summary.json"))
}

// TestPatchSummary_AppliedOnlyForCommittedFiles: before a commit nothing is applied, and after it only
// the files the commit wrote are.
func TestPatchSummary_AppliedOnlyForCommittedFiles(t *testing.T) {
	changes := []workspace.FileChange{{File: "a.go"}, {File: "b.go"}}
	applied := func(sum map[string]any) map[string]bool {
		out := map[string]bool{}
		for _, f := range sum["files"].([]map[string]any) {
			out[f["file"].(string)] = f["applied"].(bool)
		}
		return out
	}
	if got := applied(patchSummary(review.ModeApply, "patches/changes.patch", changes, nil)); got["a.go"] || got["b.go"] {
		t.Errorf("before the commit no file is applied, got %v", got)
	}
	if got := applied(patchSummary(review.ModeApply, "patches/changes.patch", changes, []string{"a.go"})); !got["a.go"] || got["b.go"] {
		t.Errorf("only committed files are applied, got %v", got)
	}
}

// cancellingMismatch serves a reviewer call whose evidence proves another model, cancelling the run's
// context as it returns.
type cancellingMismatch struct {
	modelcall.Adapter
	cancel func()
}

func (a cancellingMismatch) Invoke(ctx context.Context, c modelcall.Call) (modelcall.Result, error) {
	res, _ := a.Adapter.Invoke(ctx, c)
	a.cancel()
	return judged(c, res, review.EvidenceEnvelope, "some-other-model-9")
}

// TestReview_MismatchIsNotMaskedByCancellation: a proven mismatch returned as the context is cancelled
// is still a Class E model fault, never a cancellation.
func TestReview_MismatchIsNotMaskedByCancellation(t *testing.T) {
	m := newManager(t, fake.Valid)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	m.Adapters["fake"] = cancellingMismatch{Adapter: m.Adapters["fake"], cancel: cancel}
	ws, _ := makeWorkspace(t)
	out, err := m.RunContext(ctx, Request{Workspace: ws, Mode: review.ModeReport, Surface: "cli"})
	if fault.CodeOf(err) != fault.Model || fault.ReasonOf(err) != "model_identity_mismatch" {
		t.Fatalf("want the model identity mismatch, got %s (err=%v)", fault.ReasonOf(err), err)
	}
	if out.Halt == nil || *out.Halt != "E" {
		t.Fatalf("halt class = %v, want E", out.Halt)
	}
}

// TestApply_HaltAfterACommitKeepsTheCommittedFindings: a cycle commits, and the run is then cancelled
// before the next cycle. The halted outcome counts the applied finding and lists it.
func TestApply_HaltAfterACommitKeepsTheCommittedFindings(t *testing.T) {
	m := newManager(t, fake.Valid)
	three := 3
	m.Cfg.Review.MaxOuterCycles = &three
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	ws, _ := makeWorkspace(t)
	req := Request{Workspace: ws, Mode: review.ModeApply, Surface: "cli"}
	req.OnEvent = func(ev audit.EventLine) {
		if ev.EventType == "apply_committed" {
			cancel()
		}
	}
	out, err := m.RunContext(ctx, req)
	if err == nil || out.Status != "halted" {
		t.Fatalf("want a halted run, got status %q err %v", out.Status, err)
	}
	if out.Applied != 1 {
		t.Fatalf("applied = %d, want 1", out.Applied)
	}
	listed := 0
	for i := range out.Findings {
		if out.Decisions[i].State == review.StateApplied {
			listed++
		}
	}
	if listed != 1 {
		t.Fatalf("the committed finding must be listed as applied on the halted outcome, got %+v / %+v", out.Findings, out.Decisions)
	}
}

// TestApply_MarkerIsFedForwardAsMarkedNotFixed: the deterministic marker flags a finding without
// fixing it, so the next cycle's reviewers are told it was marked, not fixed.
func TestApply_MarkerIsFedForwardAsMarkedNotFixed(t *testing.T) {
	m := newManager(t, fake.Valid)
	three := 3
	m.Cfg.Review.MaxOuterCycles = &three
	ws, _ := makeWorkspace(t)
	out, err := m.Run(Request{Workspace: ws, Mode: review.ModeApply, Surface: "cli"})
	if err != nil {
		t.Fatalf("apply: %v", err)
	}
	prompt := read(t, filepath.Join(out.RunDir, "calls", "c-0002", "prompt.md"))
	if !strings.Contains(prompt, "marked for follow-up") || strings.Contains(prompt, "applied (fixed)") {
		t.Fatalf("the second cycle must describe the marker as marked, not fixed:\n%s", prompt)
	}
}

// TestWriteDurable_CreatesNestedDirectories: the helper creates every missing ancestor and writes the
// file; a filesystem that cannot sync a directory is not a failure.
func TestWriteDurable_CreatesNestedDirectories(t *testing.T) {
	dir := t.TempDir()
	if err := writeDurable(dir, "remediation/cycle-3/receipt.json", []byte("{}\n")); err != nil {
		t.Fatalf("writeDurable: %v", err)
	}
	if got := read(t, filepath.Join(dir, "remediation", "cycle-3", "receipt.json")); got != "{}\n" {
		t.Fatalf("content = %q", got)
	}
	if !dirSyncUnsupported(syscall.EINVAL) || !dirSyncUnsupported(errors.ErrUnsupported) {
		t.Error("EINVAL and ErrUnsupported mean the directory cannot be synced, not that the sync failed")
	}
	if dirSyncUnsupported(os.ErrPermission) {
		t.Error("a permission error is a real failure")
	}
}
