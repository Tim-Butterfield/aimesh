package run

import (
	"context"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Tim-Butterfield/aimesh/internal/audit"
	"github.com/Tim-Butterfield/aimesh/internal/fault"
	"github.com/Tim-Butterfield/aimesh/internal/review"
	"github.com/Tim-Butterfield/aimesh/internal/workspace"
	"github.com/Tim-Butterfield/modelcall"
)

// mutationDiffs lists the run-relative mutation diffs a run recorded.
func mutationDiffs(t *testing.T, runDir string) []string {
	t.Helper()
	var out []string
	root := filepath.Join(runDir, "containment")
	_ = filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err == nil && !d.IsDir() && d.Name() == "mutation-diff.patch" {
			rel, _ := filepath.Rel(runDir, p)
			out = append(out, filepath.ToSlash(rel))
		}
		return nil
	})
	return out
}

// TestRecordMutation_KeepsEachCallsDiff: concurrent panel seats can each mutate their copy, so each
// call's evidence is kept under its own call id and the event names the call.
func TestRecordMutation_KeepsEachCallsDiff(t *testing.T) {
	src := t.TempDir()
	if err := os.WriteFile(filepath.Join(src, "a.go"), []byte("package a\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	m := &Manager{}
	run, err := audit.NewRun(t.TempDir(), "", time.Now())
	if err != nil {
		t.Fatal(err)
	}
	var events []audit.EventLine
	run.OnEvent = func(ev audit.EventLine) { events = append(events, ev) }
	ws := workspace.New(t.TempDir())
	for _, id := range []string{"c-0001", "c-0001-s2"} {
		h, cerr := ws.Copy(src, true, "review")
		if cerr != nil {
			t.Fatal(cerr)
		}
		if werr := os.WriteFile(filepath.Join(h.Root, id+".txt"), []byte(id), 0o644); werr != nil {
			t.Fatal(werr)
		}
		if m.recordMutation(run, ws, h, id, nil) == nil {
			t.Fatalf("call %s: a mutated copy must return the M5 class", id)
		}
	}
	for _, id := range []string{"c-0001", "c-0001-s2"} {
		b, rerr := os.ReadFile(filepath.Join(run.Dir, filepath.FromSlash(mutationDiffPath(id))))
		if rerr != nil {
			t.Fatalf("call %s: no mutation diff: %v", id, rerr)
		}
		if !strings.Contains(string(b), id+".txt") {
			t.Errorf("call %s: the diff is not this call's own:\n%s", id, b)
		}
	}
	named := 0
	for _, ev := range events {
		if ev.EventType == "containment_mutation_detected" && ev.Data["callId"] != nil {
			named++
		}
	}
	if named != 2 {
		t.Errorf("mutation events naming their call = %d, want 2", named)
	}
}

// cancellingRemediator answers like scriptedRemediator, counting its calls and cancelling the run on
// the first one.
type cancellingRemediator struct {
	scriptedRemediator
	calls  *atomic.Int32
	cancel context.CancelFunc
}

func (s cancellingRemediator) Invoke(ctx context.Context, c modelcall.Call) (modelcall.Result, error) {
	s.calls.Add(1)
	s.cancel()
	return s.scriptedRemediator.Invoke(ctx, c)
}

// TestRemediate_CancelWhilePlanningMakesNoFurtherCalls: a run cancelled during one finding's remediator
// call makes no call for the next finding and journals no intent, and every finding is accounted for
// with the cancellation's reason.
func TestRemediate_CancelWhilePlanningMakesNoFurtherCalls(t *testing.T) {
	body := remediationJSON(t, review.Edit{File: "sample.go", Anchor: "return 1", Replacement: "return 2"})
	m, ws := scriptedFixture(t, body)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	var calls atomic.Int32
	m.Adapters["scripted"] = cancellingRemediator{scriptedRemediator{name: "scripted", body: body}, &calls, cancel}
	before := read(t, filepath.Join(ws, "sample.go"))

	out, err := m.Remediate(ctx, twoFindingRequest(t, ws, review.ModeApply))
	if got := fault.ReasonOf(err); got != ReasonRemediateCancelled {
		t.Fatalf("reasonCode = %q, want %q (err=%v)", got, ReasonRemediateCancelled, err)
	}
	if n := calls.Load(); n != 1 {
		t.Errorf("remediator calls = %d, want 1: a cancelled run must not call for the next finding", n)
	}
	if _, serr := os.Stat(filepath.Join(out.RunDir, "remediation", "journal.json")); serr == nil {
		t.Error("a window cancelled while planning journaled intents it never formed")
	}
	r := readReceipt(t, out.RunDir)
	got := map[string]string{}
	for _, na := range r.NotApplied {
		got[na.FindingID] = na.Reason
	}
	for _, id := range []string{"F1", "F2"} {
		if got[id] != ReasonRemediateCancelled {
			t.Errorf("finding %s: notApplied reason = %q, want %q", id, got[id], ReasonRemediateCancelled)
		}
	}
	if read(t, filepath.Join(ws, "sample.go")) != before {
		t.Fatal("a cancelled remediation wrote the live workspace")
	}
}

// TestRemediate_RootReplacedDuringTheWindowIsRefusedAtCommit: a root swapped for a directory holding
// byte-identical targets passes every content pin, so the identity is checked again at the commit.
func TestRemediate_RootReplacedDuringTheWindowIsRefusedAtCommit(t *testing.T) {
	m, ws := remediateFixture(t, true)
	req := baseRequest(t, ws, review.ModeApply)
	target := filepath.Join(ws, "sample.go")
	original := read(t, target)
	req.OnJournal = func(Journal) {
		if err := os.Rename(ws, ws+".reviewed"); err != nil {
			t.Errorf("move the reviewed root aside: %v", err)
			return
		}
		if err := os.Mkdir(ws, 0o755); err != nil {
			t.Errorf("recreate the root: %v", err)
			return
		}
		if err := os.WriteFile(target, []byte(original), 0o644); err != nil {
			t.Errorf("write the identical target: %v", err)
		}
	}
	out, err := m.Remediate(context.Background(), req)
	if got := fault.ReasonOf(err); got != ReasonWorkspaceIdentityChanged {
		t.Fatalf("reasonCode = %q, want %q (err=%v)", got, ReasonWorkspaceIdentityChanged, err)
	}
	if read(t, target) != original {
		t.Fatal("the commit wrote into a root the review never judged")
	}
	if r := readReceipt(t, out.RunDir); r.Committed || len(r.Applied) != 0 {
		t.Errorf("receipt = %+v, want nothing committed or applied", r)
	}
}

// TestRemediate_UnregisteredRemediatorIsRefused: a remediator lane naming an adapter the manager does
// not hold refuses before any run work, rather than writing review markers in place of a fix.
func TestRemediate_UnregisteredRemediatorIsRefused(t *testing.T) {
	m, ws := scriptedFixture(t, remediationJSON(t, review.Edit{File: "sample.go", Anchor: "return 1", Replacement: "return 2"}))
	delete(m.Adapters, "scripted")
	before := read(t, filepath.Join(ws, "sample.go"))
	_, err := m.Remediate(context.Background(), scriptedRequest(t, ws, review.ModeApply))
	if got := fault.ReasonOf(err); got != "adapter_not_registered" {
		t.Fatalf("reasonCode = %q, want adapter_not_registered (err=%v)", got, err)
	}
	if read(t, filepath.Join(ws, "sample.go")) != before {
		t.Fatal("a refused remediation wrote the live workspace")
	}
}

// TestGovernedWrite_UnregisteredWorkerHalts: the write path itself refuses a remediation lane whose
// adapter is not registered, so no caller can turn a team into a single remediator, or a remediator
// into markers, without saying so.
func TestGovernedWrite_UnregisteredWorkerHalts(t *testing.T) {
	body := remediationJSON(t, review.Edit{File: "sample.go", Anchor: "return 1", Replacement: "return 2"})
	m, ws := scriptedFixture(t, body)
	req := scriptedRequest(t, ws, review.ModeApply)
	plan := review.RunPlan{Mode: review.ModeApply, Lanes: map[review.Role]review.LaneResolution{
		review.RoleAuthorRemediator:  {Role: review.RoleAuthorRemediator, Adapter: "scripted", Model: "scripted-model", ModelArg: "scripted-1"},
		review.RoleRemediationWorker: {Role: review.RoleRemediationWorker, Adapter: "missing-worker", Model: "w", ModelArg: "w"},
	}}
	run, err := audit.NewRun(m.ArtifactDir, "", time.Now())
	if err != nil {
		t.Fatal(err)
	}
	before := read(t, filepath.Join(ws, "sample.go"))
	_, werr := m.governedWrite(context.Background(), run, writeRequest{
		Workspace: ws, Identity: req.WorkspaceIdentity, Mode: review.ModeApply, Plan: plan,
		Findings: req.Findings, Decisions: req.Decisions, Accept: AcceptedForApply,
		Shown: req.Shown, Pins: req.BaseHashes,
	})
	if got := fault.ReasonOf(werr); got != "adapter_not_registered" {
		t.Fatalf("reasonCode = %q, want adapter_not_registered (err=%v)", got, werr)
	}
	if read(t, filepath.Join(ws, "sample.go")) != before {
		t.Fatal("a halted write window wrote the live workspace")
	}
}
