package run

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/Tim-Butterfield/aimesh/internal/calllabel"
	"github.com/Tim-Butterfield/aimesh/internal/fake"
	"github.com/Tim-Butterfield/aimesh/internal/fault"
	"github.com/Tim-Butterfield/aimesh/internal/jsonschema"
	"github.com/Tim-Butterfield/aimesh/internal/review"
	"github.com/Tim-Butterfield/aimesh/internal/review/access/config"
	"github.com/Tim-Butterfield/modelcall"
)

// The remediation-team tests run a real apply over the in-process fakes below: a reviewer that raises
// one finding on main.go, a lead (author_remediator) that adjudicates it as apply-worthy and answers
// its team calls from a script, and a worker (remediation_worker) that answers from its own script.

const (
	teamEdits     = `{"schemaVersion":1,"role":"author_remediator","phase":"semantic_remediate","edits":[{"file":"main.go","anchor":"func main() {}","replacement":"func main() { _ = 0 }","occurrence":0}]}`
	teamEditsAlt  = `{"schemaVersion":1,"role":"author_remediator","phase":"semantic_remediate","edits":[{"file":"main.go","anchor":"func main() {}","replacement":"func main() { _ = 1 }","occurrence":0}]}`
	teamEditsAlt2 = `{"schemaVersion":1,"role":"author_remediator","phase":"semantic_remediate","edits":[{"file":"main.go","anchor":"func main() {}","replacement":"func main() { _ = 2 }","occurrence":0}]}`
	teamDecline   = `{"schemaVersion":1,"role":"author_remediator","phase":"semantic_remediate","noEdit":true,"reason":"needs context not shown"}`
	teamAccept    = `{"accept": true, "feedback": ""}`
	teamReject    = `{"accept": false, "feedback": "the edit does not fix the finding"}`
)

// teamReply is one scripted answer.
type teamReply struct {
	stdout string
	served string // the model the evidence names; "" echoes the request
	mutate bool   // write a file into the call's copy
	usage  modelcall.Usage
}

// teamFake answers remediation-phase calls from its scripts: check calls (the lead's verdicts) from
// checks, every other remediation call from work. A script that runs out repeats its last reply. As a
// lead it also adjudicates the reviewer's finding as apply-worthy.
type teamFake struct {
	name string

	mu      sync.Mutex
	work    []teamReply
	checks  []teamReply
	prompts []string // every remediation-phase prompt, in order
	roles   []string // the role label each remediation-phase call carried
}

func (f *teamFake) Name() string              { return f.name }
func (f *teamFake) Available() (bool, string) { return true, "team fake (test)" }
func (f *teamFake) Invoke(ctx context.Context, c modelcall.Call) (modelcall.Result, error) {
	ok := func(js string) (modelcall.Result, error) {
		return judged(c, modelcall.Result{Stdout: []byte(js)}, review.EvidenceEnvelope, c.Model)
	}
	switch calllabel.Phase(ctx) {
	case string(review.PhaseAdjudicate):
		return ok(`{"schemaVersion":1,"role":"author_remediator","phase":"semantic_adjudicate","adjudications":[{"findingId":"f1","validity":"valid","decisionState":"applied","reasoning":"apply the fix"}]}`)
	case string(review.PhaseRemediate):
	default:
		return ok(`{"schemaVersion":1,"role":"author_remediator","phase":"semantic_author_review","verdict":"approve","findings":[]}`)
	}
	f.mu.Lock()
	f.prompts = append(f.prompts, c.Prompt)
	f.roles = append(f.roles, calllabel.Role(ctx))
	script := &f.work
	if strings.HasPrefix(c.Prompt, remediationCheckOpening) {
		script = &f.checks
	}
	var r teamReply
	if len(*script) > 0 {
		r = (*script)[0]
		if len(*script) > 1 {
			*script = (*script)[1:]
		}
	}
	f.mu.Unlock()
	if r.mutate {
		_ = os.WriteFile(filepath.Join(c.WorkDir, "planted.txt"), []byte("x"), 0o644)
	}
	served := r.served
	if served == "" {
		served = c.Model
	}
	return judged(c, modelcall.Result{Stdout: []byte(r.stdout), Usage: r.usage}, review.EvidenceEnvelope, served)
}

func (f *teamFake) remediationPrompts() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.prompts)
}

// teamManager runs a profile whose author_remediator is lead and whose remediation_worker is worker;
// withWorker false leaves the worker out, which is remediation by the author_remediator alone.
func teamManager(t *testing.T, lead, worker *teamFake, withWorker bool) *Manager {
	t.Helper()
	cfg := config.Default()
	for _, name := range []string{"rev-cli", "lead-cli", "worker-cli"} {
		cfg.Adapters[name] = config.Adapter{ModelIdentity: "invocation_tag"}
	}
	cfg.ModelCatalog["rev-model"] = config.CatalogEntry{Provider: "x", CanonicalModel: "mm", Adapters: map[string]config.AdapterModel{"rev-cli": {ModelArg: "mm"}}}
	cfg.ModelCatalog["lead-model"] = config.CatalogEntry{Provider: "x", CanonicalModel: "lm", Adapters: map[string]config.AdapterModel{"lead-cli": {ModelArg: "lm"}}}
	cfg.ModelCatalog["worker-model"] = config.CatalogEntry{Provider: "x", CanonicalModel: "wm", Adapters: map[string]config.AdapterModel{"worker-cli": {ModelArg: "wm"}}}
	lanes := map[string]config.Lane{
		"author_remediator": {Execution: "host", Adapter: "lead-cli", Model: "lead-model"},
		"reviewer":          {Execution: "adapter", Adapter: "rev-cli", Model: "rev-model"},
	}
	if withWorker {
		lanes["remediation_worker"] = config.Lane{Execution: "adapter", Adapter: "worker-cli", Model: "worker-model"}
	}
	cfg.Profiles["team"] = config.Profile{Description: "remediation team", AdapterPreference: []string{"lead-cli", "rev-cli", "fake"}, Lanes: lanes}
	return &Manager{
		Cfg: cfg,
		Adapters: map[string]modelcall.Adapter{
			"fake": fake.New(fake.Valid), "rev-cli": matrixFake{name: "rev-cli"}, "lead-cli": lead, "worker-cli": worker,
		},
		ArtifactDir: t.TempDir(), TempBase: t.TempDir(),
	}
}

// runTeam applies with the team and returns the outcome, the run-state team record, the edited file's
// content and the run's error.
func runTeam(t *testing.T, lead, worker *teamFake) (review.RunOutcome, *review.RemediationTeam, string, error) {
	t.Helper()
	m := teamManager(t, lead, worker, true)
	ws, file := makeWorkspace(t)
	out, err := m.Run(Request{Workspace: ws, Mode: review.ModeApply, Surface: "cli", Profile: "team"})
	var st struct {
		SchemaVersion   int                     `json:"schemaVersion"`
		RemediationTeam *review.RemediationTeam `json:"remediationTeam"`
	}
	if out.RunDir != "" {
		if b, rerr := os.ReadFile(filepath.Join(out.RunDir, "run-state.json")); rerr == nil {
			if jerr := json.Unmarshal(b, &st); jerr != nil {
				t.Fatalf("decode run-state.json: %v", jerr)
			}
			if st.SchemaVersion != RunStateSchemaVersion {
				t.Errorf("run-state.json schemaVersion = %d, want %d", st.SchemaVersion, RunStateSchemaVersion)
			}
			validateRunState(t, b)
		}
	}
	return out, st.RemediationTeam, read(t, file), err
}

func validateRunState(t *testing.T, b []byte) {
	t.Helper()
	sch, cerr := jsonschema.CompileFile(filepath.Join(repoRootFromPackage(t), "docs", "schema", "run-state.schema.json"))
	if cerr != nil {
		t.Fatalf("compile run-state.schema.json: %v", cerr)
	}
	if verr := sch.ValidateJSON(b); verr != nil {
		t.Fatalf("run-state.json does not validate against its published schema: %v\n%s", verr, b)
	}
}

// oneFinding returns the team's only finding record.
func oneFinding(t *testing.T, team *review.RemediationTeam) review.TeamFinding {
	t.Helper()
	if team == nil {
		t.Fatal("run-state.json carries no remediationTeam, though the run named a remediation_worker")
	}
	if len(team.Findings) != 1 {
		t.Fatalf("remediationTeam has %d finding record(s), want 1: %+v", len(team.Findings), team.Findings)
	}
	return team.Findings[0]
}

// callShape renders a finding's calls as "role/step/attempt[/reask]" for comparison.
func callShape(f review.TeamFinding) []string {
	var out []string
	for _, c := range f.Calls {
		s := string(c.Role) + "/" + c.Step + "/" + string(rune('0'+c.Attempt))
		if c.Reask {
			s += "/reask"
		}
		out = append(out, s)
	}
	return out
}

func wantCalls(t *testing.T, f review.TeamFinding, want ...string) {
	t.Helper()
	if got := callShape(f); !slices.Equal(got, want) {
		t.Fatalf("team calls = %v, want %v", got, want)
	}
}

const editedMain = "func main() { _ = 0 }"

func TestTeam_WorkerAcceptedFirstTry(t *testing.T) {
	worker := &teamFake{name: "worker-cli", work: []teamReply{{stdout: teamEdits,
		usage: modelcall.Usage{InputTokens: 100, HasInputTokens: true, OutputTokens: 20, HasOutputTokens: true, CostUSD: 0.002, HasCost: true}}}}
	lead := &teamFake{name: "lead-cli", checks: []teamReply{{stdout: teamAccept}}}
	out, team, file, err := runTeam(t, lead, worker)
	if err != nil {
		t.Fatalf("run: %v", err)
	}
	if !strings.Contains(file, editedMain) || strings.Contains(file, "// reviewmesh[") {
		t.Fatalf("the worker's accepted edit must be applied; file=%q", file)
	}
	f := oneFinding(t, team)
	if f.By != "worker" || f.Outcome != review.TeamOutcomeEdits || len(f.Escalations) != 0 {
		t.Errorf("record = by %q outcome %q escalations %v, want worker/edits/none", f.By, f.Outcome, f.Escalations)
	}
	if !strings.HasPrefix(f.Fingerprint, "sha1:") {
		t.Errorf("record fingerprint = %q, want the host-computed sha1 fingerprint that matches the projection", f.Fingerprint)
	}
	wantCalls(t, f, "remediation_worker/work/1", "author_remediator/check/1")
	if team.Lead.Adapter != "lead-cli" || team.Lead.Model != "lm" || team.Worker.Adapter != "worker-cli" || team.Worker.Model != "wm" {
		t.Errorf("seats = lead %+v worker %+v", team.Lead, team.Worker)
	}
	// Reported usage is recorded; unreported usage is absent, never zero.
	w, l := f.Calls[0], f.Calls[1]
	if w.InputTokens == nil || *w.InputTokens != 100 || w.OutputTokens == nil || *w.OutputTokens != 20 || w.CostUSD == nil || *w.CostUSD != 0.002 {
		t.Errorf("worker call usage = %+v, want the reported figures", w)
	}
	if l.InputTokens != nil || l.OutputTokens != nil || l.CostUSD != nil {
		t.Errorf("lead call reported no usage, so none may be recorded: %+v", l)
	}
	if w.VerificationStatus != review.VerifVerified || w.ActualModel != "wm" || w.RequestedModel != "wm" {
		t.Errorf("worker identity = %+v", w)
	}
	want := review.TeamSpend{Calls: 2, CostUSD: 0.002, CostReported: 1, InputTokens: 100, InputReported: 1, OutputTokens: 20, OutputReported: 1}
	if team.Spend != want {
		t.Errorf("spend = %+v, want %+v", team.Spend, want)
	}
	// Each call has its own directory with its prompt, status and identity record.
	for _, c := range f.Calls {
		dir := filepath.Join(out.RunDir, "calls", filepath.FromSlash(c.CallID))
		for _, name := range []string{"prompt.md", "stdout.txt", "call-status.json", "model-verification.json"} {
			mustExist(t, filepath.Join(dir, name))
		}
	}
	if !strings.HasSuffix(f.Calls[0].CallID, "/1-worker-work-a1") || !strings.HasSuffix(f.Calls[1].CallID, "/2-lead-check-a1") {
		t.Errorf("call ids = %q, %q", f.Calls[0].CallID, f.Calls[1].CallID)
	}
	cs := readCallStatus(t, out.RunDir, f.Calls[0].CallID)
	if cs.Role != review.RoleRemediationWorker || cs.Phase != review.PhaseRemediate {
		t.Errorf("worker call-status role/phase = %s/%s", cs.Role, cs.Phase)
	}
	// Each call carries its own role label.
	if !slices.Equal(worker.roles, []string{"remediation_worker"}) || !slices.Equal(lead.roles, []string{"author_remediator"}) {
		t.Errorf("role labels: worker %v lead %v", worker.roles, lead.roles)
	}
}

func TestTeam_WorkerUnparseableThenAccepted(t *testing.T) {
	worker := &teamFake{name: "worker-cli", work: []teamReply{{stdout: "not json"}, {stdout: teamEdits}}}
	lead := &teamFake{name: "lead-cli", checks: []teamReply{{stdout: teamAccept}}}
	_, team, file, err := runTeam(t, lead, worker)
	if err != nil {
		t.Fatalf("run: %v", err)
	}
	if !strings.Contains(file, editedMain) {
		t.Fatalf("file=%q", file)
	}
	f := oneFinding(t, team)
	// The unparseable draft is rejected by aimesh's own parse, so the lead never sees it.
	wantCalls(t, f, "remediation_worker/work/1", "remediation_worker/work/2", "author_remediator/check/2")
	if f.By != "worker" {
		t.Errorf("by = %q, want worker", f.By)
	}
	if p := worker.remediationPrompts(); len(p) != 2 || !strings.Contains(p[1], "The reply could not be used") {
		t.Errorf("the retry must carry the parse error as feedback; prompts=%d", len(p))
	}
}

func TestTeam_LeadRejectsTwiceThenTakesOver(t *testing.T) {
	worker := &teamFake{name: "worker-cli", work: []teamReply{{stdout: teamEditsAlt}, {stdout: teamEditsAlt2}}}
	lead := &teamFake{name: "lead-cli", checks: []teamReply{{stdout: teamReject}}, work: []teamReply{{stdout: teamEdits}}}
	_, team, file, err := runTeam(t, lead, worker)
	if err != nil {
		t.Fatalf("run: %v", err)
	}
	if !strings.Contains(file, editedMain) {
		t.Fatalf("the lead's takeover must be applied; file=%q", file)
	}
	f := oneFinding(t, team)
	if f.By != "lead" || f.Outcome != review.TeamOutcomeEdits {
		t.Errorf("by %q outcome %q, want lead/edits", f.By, f.Outcome)
	}
	if len(f.Escalations) != 1 || f.Escalations[0].Attempts != 2 || f.Escalations[0].Tier != 1 || f.Escalations[0].Reason != "rejected" {
		t.Errorf("escalations = %+v, want one rejection after 2 attempts", f.Escalations)
	}
	wantCalls(t, f, "remediation_worker/work/1", "author_remediator/check/1",
		"remediation_worker/work/2", "author_remediator/check/2", "author_remediator/takeover/2")
	if p := worker.remediationPrompts(); len(p) != 2 || !strings.Contains(p[1], "the edit does not fix the finding") {
		t.Error("the worker's second attempt must carry the lead's feedback")
	}
}

func TestTeam_TakeoverUnparseableThenReaskSucceeds(t *testing.T) {
	worker := &teamFake{name: "worker-cli", work: []teamReply{{stdout: "nope one"}, {stdout: "nope two"}}}
	lead := &teamFake{name: "lead-cli", work: []teamReply{{stdout: "still not json"}, {stdout: teamEdits}}}
	_, team, file, err := runTeam(t, lead, worker)
	if err != nil {
		t.Fatalf("run: %v", err)
	}
	if !strings.Contains(file, editedMain) {
		t.Fatalf("file=%q", file)
	}
	f := oneFinding(t, team)
	wantCalls(t, f, "remediation_worker/work/1", "remediation_worker/work/2",
		"author_remediator/takeover/2", "author_remediator/takeover/2/reask")
	if f.By != "lead" || !strings.HasSuffix(f.Calls[3].CallID, "/4-lead-takeover-a2-reask") {
		t.Errorf("by %q, last call id %q", f.By, f.Calls[3].CallID)
	}
}

func TestTeam_TakeoverUnparseableTwiceFallsBackToTheMarker(t *testing.T) {
	worker := &teamFake{name: "worker-cli", work: []teamReply{{stdout: "nope one"}, {stdout: "nope two"}}}
	lead := &teamFake{name: "lead-cli", work: []teamReply{{stdout: "still not json"}, {stdout: "and again"}}}
	_, team, file, err := runTeam(t, lead, worker)
	if err != nil {
		t.Fatalf("a failed team falls back to the marker, never halts: %v", err)
	}
	if !strings.Contains(file, "// reviewmesh[") {
		t.Fatalf("the deterministic marker must be written; file=%q", file)
	}
	f := oneFinding(t, team)
	if f.By != "none" || f.Outcome != review.TeamOutcomeMarkerFallback || !strings.Contains(f.Error, "rejected") {
		t.Errorf("record = %+v, want by none, marker_fallback and the rejection error", f)
	}
}

func TestTeam_WorkerMismatchHaltsClassEWithoutEscalating(t *testing.T) {
	worker := &teamFake{name: "worker-cli", work: []teamReply{{stdout: teamEdits, served: "other"}}}
	lead := &teamFake{name: "lead-cli", checks: []teamReply{{stdout: teamAccept}}, work: []teamReply{{stdout: teamEdits}}}
	out, team, file, err := runTeam(t, lead, worker)
	if err == nil {
		t.Fatal("a proven mismatch on the worker must halt the run")
	}
	if fault.CodeOf(err) != fault.Model || out.Halt == nil || *out.Halt != "E" {
		t.Fatalf("err = %v (code %v, halt %v), want a Class E model halt", err, fault.CodeOf(err), out.Halt)
	}
	if strings.Contains(file, editedMain) {
		t.Error("nothing may be written after a mismatch")
	}
	f := oneFinding(t, team)
	if f.Outcome != review.TeamOutcomeHalted || len(f.Escalations) != 0 {
		t.Errorf("record = %+v, want halted with no escalation", f)
	}
	wantCalls(t, f, "remediation_worker/work/1")
	if f.Calls[0].VerificationStatus != review.VerifMismatch {
		t.Errorf("worker call verification = %q, want mismatch", f.Calls[0].VerificationStatus)
	}
	if len(lead.remediationPrompts()) != 0 {
		t.Error("the lead must never be called after a worker mismatch")
	}
}

func TestTeam_WorkerMutatingItsCopyHaltsM5(t *testing.T) {
	worker := &teamFake{name: "worker-cli", work: []teamReply{{stdout: teamEdits, mutate: true}}}
	lead := &teamFake{name: "lead-cli", checks: []teamReply{{stdout: teamAccept}}}
	out, team, file, err := runTeam(t, lead, worker)
	if err == nil || out.Halt == nil || *out.Halt != "M5" {
		t.Fatalf("err = %v halt %v, want an M5 containment halt", err, out.Halt)
	}
	if strings.Contains(file, editedMain) {
		t.Error("nothing may be written after a containment breach")
	}
	if got := mutationDiffs(t, out.RunDir); len(got) != 1 {
		t.Errorf("mutation diffs = %v, want the worker call's", got)
	}
	if f := oneFinding(t, team); f.Outcome != review.TeamOutcomeHalted {
		t.Errorf("outcome = %q, want halted", f.Outcome)
	}
}

func TestTeam_AcceptedDeclineWritesNothing(t *testing.T) {
	worker := &teamFake{name: "worker-cli", work: []teamReply{{stdout: teamDecline}}}
	lead := &teamFake{name: "lead-cli", checks: []teamReply{{stdout: teamAccept}}}
	_, team, file, err := runTeam(t, lead, worker)
	if err != nil {
		t.Fatalf("run: %v", err)
	}
	if file != "package main\n\nfunc main() {}\n" {
		t.Fatalf("a declined finding writes nothing, not even the marker; file=%q", file)
	}
	if f := oneFinding(t, team); f.Outcome != review.TeamOutcomeDeclined || f.By != "worker" {
		t.Errorf("record = %+v, want declined by the worker", f)
	}
}

// Without a remediation_worker, remediation is the author_remediator's alone and the run record has no
// team section.
func TestTeam_NotNamedLeavesRemediationUnchanged(t *testing.T) {
	lead := &teamFake{name: "lead-cli", work: []teamReply{{stdout: teamEdits}}}
	worker := &teamFake{name: "worker-cli"}
	m := teamManager(t, lead, worker, false)
	ws, file := makeWorkspace(t)
	out, err := m.Run(Request{Workspace: ws, Mode: review.ModeApply, Surface: "cli", Profile: "team"})
	if err != nil {
		t.Fatalf("run: %v", err)
	}
	if !strings.Contains(read(t, file), editedMain) {
		t.Fatal("the author_remediator's own edit must be applied")
	}
	if p := lead.remediationPrompts(); len(p) != 1 || strings.HasPrefix(p[0], remediationCheckOpening) {
		t.Errorf("one plain remediation call expected, got %d", len(p))
	}
	if out.RemediationTeam != nil || strings.Contains(read(t, filepath.Join(out.RunDir, "run-state.json")), "remediationTeam") {
		t.Error("a run without a remediation_worker must record no remediationTeam")
	}
	// The single call keeps its flat directory: prompt.md beside call-status.json, no team subdirectories.
	prompts, _ := filepath.Glob(filepath.Join(out.RunDir, "calls", "c-0001-remediate-*", "prompt.md"))
	nested, _ := filepath.Glob(filepath.Join(out.RunDir, "calls", "c-0001-remediate-*", "*", "prompt.md"))
	if len(prompts) != 1 || len(nested) != 0 {
		t.Errorf("remediation call layout: %d flat prompt(s), %d nested", len(prompts), len(nested))
	}
}

// A report run writes nothing, so a named worker is a skipped step and no team record is written.
func TestTeam_ReportRunSkipsTheWorker(t *testing.T) {
	lead := &teamFake{name: "lead-cli"}
	worker := &teamFake{name: "worker-cli"}
	m := teamManager(t, lead, worker, true)
	ws, _ := makeWorkspace(t)
	out, err := m.Run(Request{Workspace: ws, Mode: review.ModeReport, Surface: "cli", Profile: "team", DryRun: true})
	if err != nil {
		t.Fatalf("dry run: %v", err)
	}
	if out.Shape == nil || !slices.Contains(out.Shape.SkippedSteps, "remediation_worker") {
		t.Fatalf("a report run must list the named worker as skipped: %+v", out.Shape)
	}
	if !slices.ContainsFunc(out.Shape.Lanes, func(l review.ShapeLane) bool { return l.Role == review.RoleRemediationWorker }) {
		t.Error("the shape must still list the resolved worker lane")
	}
	apply, err := m.Run(Request{Workspace: ws, Mode: review.ModeApply, Surface: "cli", Profile: "team", DryRun: true})
	if err != nil {
		t.Fatalf("apply dry run: %v", err)
	}
	if slices.Contains(apply.Shape.SkippedSteps, "remediation_worker") {
		t.Error("an apply run takes the worker step")
	}
	rep, err := m.Run(Request{Workspace: ws, Mode: review.ModeReport, Surface: "cli", Profile: "team"})
	if err != nil {
		t.Fatalf("report run: %v", err)
	}
	if rep.RemediationTeam != nil || len(worker.remediationPrompts()) != 0 {
		t.Error("a report run must not call the worker or record a team")
	}
}

// A worker identical to its lead is refused before any spend.
func TestTeam_IdenticalWorkerRefused(t *testing.T) {
	lead := &teamFake{name: "lead-cli"}
	m := teamManager(t, lead, &teamFake{name: "worker-cli"}, false)
	p := m.Cfg.Profiles["team"]
	p.Lanes["remediation_worker"] = config.Lane{Execution: "adapter", Adapter: "lead-cli", Model: "lead-model"}
	ws, _ := makeWorkspace(t)
	_, err := m.Run(Request{Workspace: ws, Mode: review.ModeApply, Surface: "cli", Profile: "team"})
	if fault.ReasonOf(err) != config.ReasonRemediationWorkerSameAsLead {
		t.Fatalf("err = %v, want reason %s", err, config.ReasonRemediationWorkerSameAsLead)
	}
	if len(lead.remediationPrompts()) != 0 {
		t.Error("nothing may be spent")
	}
}
