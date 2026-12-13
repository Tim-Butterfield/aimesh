package run

// This file runs one finding's remediation as a lead/worker team (github.com/Tim-Butterfield/modelteam)
// when the plan names a remediation_worker. The worker drafts the edits; aimesh's own parse judges
// every draft first, and the author_remediator (the lead) checks the drafts that parse and takes over
// when the worker cannot produce an acceptable one. modelteam sequences the calls; every policy stays
// here, in the hooks: each call runs in its own disposable copy whose mutation halts the run (M5), a
// proven identity mismatch on any call halts it (Class E), and every call is recorded like any other
// lane's call.
//
// Each call gets its own directory under the finding's call id, named
// `<n>-<worker|lead>-<step>[-a<attempt>][-reask]`, where n counts the team's calls for that finding from
// 1, step is work, check or takeover, attempt is the worker attempt the call belongs to, and reask
// marks the lead's second try at a takeover.

import (
	"context"
	"errors"
	"fmt"
	"path"
	"path/filepath"

	"github.com/Tim-Butterfield/aimesh/internal/audit"
	"github.com/Tim-Butterfield/aimesh/internal/calllabel"
	"github.com/Tim-Butterfield/aimesh/internal/calltimeout"
	"github.com/Tim-Butterfield/aimesh/internal/fault"
	"github.com/Tim-Butterfield/aimesh/internal/identity"
	"github.com/Tim-Butterfield/aimesh/internal/review"
	"github.com/Tim-Butterfield/aimesh/internal/review/engine/remediationprompt"
	"github.com/Tim-Butterfield/aimesh/internal/review/schema"
	"github.com/Tim-Butterfield/aimesh/internal/workspace"
	"github.com/Tim-Butterfield/modelcall"
	"github.com/Tim-Butterfield/modelteam"
)

// remediationWorkerAttempts is how many drafts the worker makes before the work moves to the lead,
// matching the one corrective retry a remediation call makes without a team.
const remediationWorkerAttempts = 2

// remediationCriteria is what an acceptable remediation must satisfy. The lead checks every draft
// against it, and both seats see it.
const remediationCriteria = `1. The reply is ONE JSON object in the shape the OUTPUT CONTRACT gives: either edits, or noEdit with a reason.
2. The edits fix exactly the one finding described, correctly.
3. The change is minimal: nothing the finding does not require is changed or reformatted.
4. Every edit targets the finding's file, and every anchor is copied verbatim from the FILE CONTENT shown and occurs once (or names its occurrence).
5. noEdit is acceptable only when no safe, minimal, correct fix can be made from the content shown.`

// remediationCheckOpening replaces modelteam's opening for the lead's check, because the brief it
// quotes ends with the remediation OUTPUT CONTRACT, which describes the result being checked and not
// the lead's reply.
const remediationCheckOpening = "You are checking a proposed remediation. The RESULT below is another model's JSON reply to the " +
	"remediation brief that follows; the brief's OUTPUT CONTRACT describes that result, not your reply. " +
	"Your reply is the verdict object described next."

// teamRemediation is what a team did for one finding. Edits are set when the accepted result is a fix;
// declined when it is a parsed decline. Caveats are every answered call's identity short of verified,
// for the caller to commit when it uses the edits.
type teamRemediation struct {
	edits    []review.Edit
	caveats  []review.IdentityCaveat
	declined bool
	record   review.TeamFinding
	spend    review.TeamSpend
}

// labelledAdapter labels every call with its review role and the remediation phase, as a
// single-model remediation call is labelled, so a call's role is visible to the adapter's context.
type labelledAdapter struct {
	modelcall.Adapter
	role review.Role
}

func (a labelledAdapter) Invoke(ctx context.Context, c modelcall.Call) (modelcall.Result, error) {
	return a.Adapter.Invoke(calllabel.With(ctx, string(a.role), string(review.PhaseRemediate)), c)
}

// teamCallDir names one team call's directory under the finding's call id.
func teamCallDir(n int, info modelteam.CallInfo) string {
	name := fmt.Sprintf("%d-%s-%s", n, info.Role, info.Step)
	if info.Attempt > 0 {
		name += fmt.Sprintf("-a%d", info.Attempt)
	}
	if info.Reask {
		name += "-reask"
	}
	return name
}

// parseRemediation reads a remediation reply exactly as a single-model remediation call does.
func parseRemediation(body []byte, file string) (schema.RemediationResult, error) {
	normalized, _, err := schema.NormalizeReviewerOutput(body)
	if err != nil {
		return schema.RemediationResult{}, err
	}
	return schema.ParseRemediationResult(normalized, file)
}

// teamSeat records a lane as a team seat.
func teamSeat(l review.LaneResolution) review.TeamSeat {
	return review.TeamSeat{Adapter: l.Adapter, Model: string(l.ModelArg), Effort: l.Effort}
}

// newRemediationTeam starts the run record of a plan's remediation team, or returns nil when the plan
// names no remediation_worker.
func newRemediationTeam(plan review.RunPlan) *review.RemediationTeam {
	w, ok := plan.Lanes[review.RoleRemediationWorker]
	if !ok {
		return nil
	}
	return &review.RemediationTeam{
		Lead: teamSeat(plan.Lanes[review.RoleAuthorRemediator]), Worker: teamSeat(w),
		Findings: []review.TeamFinding{},
	}
}

// teamRemediationCall asks the remediation team for anchored edits that fix one finding in
// fileContent. It keeps hostRemediationCall's contract: a parsed decline the lead accepted returns
// declined; a copy mutation (M5) or a proven identity mismatch (Class E) on any call returns the fault
// to halt on; every other failure (an unparseable takeover after its re-ask, a lead that fails or
// whose verdict cannot be read, a call that errors, a cancelled context) returns no edits, and the
// caller falls back to the deterministic marker.
func (m *Manager) teamRemediationCall(ctx context.Context, run *audit.Run, ws *workspace.Access, sourceRoot string, lead review.LaneResolution, leadAdapter modelcall.Adapter, worker review.LaneResolution, workerAdapter modelcall.Adapter, f review.Finding, fileContent string, truncated bool, callID string) (teamRemediation, error) {
	tr := teamRemediation{record: review.TeamFinding{
		FindingID: f.ID, Fingerprint: schema.Fingerprint(f), By: "none", Escalations: []review.TeamEscalation{}, Calls: []review.TeamCall{},
	}}

	// One call is in flight at a time: Run makes its calls in order and Parallel is unused.
	type inflight struct {
		lane    review.LaneResolution
		call    modelcall.Call
		dir     string
		copyH   *workspace.Handle
		recordN int
	}
	var cur *inflight
	var haltErr error
	n := 0

	before := func(_ context.Context, info modelteam.CallInfo, c *modelcall.Call) error {
		lane, a := lead, leadAdapter
		if info.Role == modelteam.RoleWorker {
			lane, a = worker, workerAdapter
		}
		h, err := ws.Copy(sourceRoot, true, "remediate")
		if err != nil {
			return fmt.Errorf("remediation copy: %w", err)
		}
		c.WorkDir = h.Root
		if wantsSelfReport(a) {
			if info.Step == modelteam.StepCheck {
				c.Prompt += "\n" + remediationprompt.SelfReportVerdictWrapper
			} else {
				c.Prompt += "\n" + remediationprompt.SelfReportWrapper
			}
		}
		n++
		name := teamCallDir(n, info)
		dir := filepath.Join(run.CallDir(callID), name)
		_ = run.WriteText(filepath.Join(dir, "prompt.md"), c.Prompt+"\n")
		_ = run.Event(m.now(), "info", "adapter_call_started", "invoking remediation team "+info.Role.String(), map[string]any{
			"adapter": lane.Adapter, "model": lane.Model, "finding": f.ID, "role": string(lane.Role),
			"step": info.Step.String(), "attempt": info.Attempt, "reask": info.Reask,
		})
		tr.record.Calls = append(tr.record.Calls, review.TeamCall{
			CallID: path.Join(callID, name), Role: lane.Role, Step: info.Step.String(),
			Attempt: info.Attempt, Reask: info.Reask, Adapter: lane.Adapter,
			RequestedModel: string(lane.ModelArg), Effort: c.Effort,
		})
		cur = &inflight{lane: lane, call: *c, dir: dir, copyH: h, recordN: len(tr.record.Calls) - 1}
		return nil
	}

	after := func(_ context.Context, info modelteam.CallInfo, res modelcall.Result, invErr error) error {
		p := cur
		cur = nil
		if p == nil {
			return nil
		}
		tc := &tr.record.Calls[p.recordN]
		tc.ActualModel = res.Identity.Served()
		status := review.CallStatus{
			SchemaVersion: 1, CallID: tc.CallID, RunID: run.ID, Role: p.lane.Role, Phase: review.PhaseRemediate,
			Adapter: p.lane.Adapter, RequestedModel: string(p.lane.ModelArg),
			Attempts: 1, ActualModel: res.Identity.Served(), ExitCode: res.ExitCode, CompletedAt: m.now().UTC(),
		}
		writeStatus := func() { _ = run.WriteJSON(filepath.Join(p.dir, "call-status.json"), status) }
		_ = run.WriteText(filepath.Join(p.dir, "stdout.txt"), string(res.Stdout))
		_ = run.WriteText(filepath.Join(p.dir, "stderr.txt"), string(res.Stderr))
		// A read-only call: the copy is discarded, and a model that changed it halts the run (M5) before
		// anything it returned is considered.
		mutated := m.recordMutation(run, ws, p.copyH, tc.CallID, map[string]any{"finding": f.ID})
		// A proven mismatch on any call, worker or lead, halts the run; modelteam never escalates it. It
		// outranks a mutation of the same call's copy, so the substitution is what the run reports.
		if errors.Is(invErr, modelcall.ErrMismatch) {
			_, haltErr = m.mismatchHalt(run, p.lane, res, p.call.Prompt, invErr, p.dir, p.dir, &status)
			tc.VerificationStatus = review.VerifMismatch
			return nil
		}
		if mutated != nil {
			status.HaltClass, status.ReasonCode, status.VerificationStatus = mutated, "containment_mutation_detected", "unverified"
			tc.VerificationStatus = "unverified"
			writeStatus()
			haltErr = mutationFault()
			return haltErr
		}
		if invErr != nil || res.ExitCode != 0 {
			status.VerificationStatus, status.ReasonCode, status.Signal = "unverified", "remediation_call_failed", string(res.Signal)
			tc.VerificationStatus = "unverified"
			writeStatus()
			return nil
		}
		// The call answered, so its identity is classified and recorded like every other lane's.
		produced := identity.TierOf(res.Identity.Evidence())
		vstatus := identity.StatusOf(res.Identity, p.call, p.lane.Adapter)
		status.VerificationStatus, status.IdentityEvidence = vstatus, produced
		tc.VerificationStatus = vstatus
		_ = m.writeModelVerification(run, p.dir, p.lane, res.Identity.Served(), produced, vstatus)
		if identity.Caveat(vstatus) {
			tr.caveats = appendIdentityCaveat(tr.caveats, review.IdentityCaveat{
				Role: string(p.lane.Role), Adapter: p.lane.Adapter, RequestedModel: string(p.lane.ModelArg),
				Evidence: produced, Status: vstatus, ReportedModel: res.Identity.Served(),
			})
			if vstatus != review.VerifSelfReported {
				status.ReasonCode = "model_identity_" + vstatus
			}
		}
		writeStatus()
		body := res.Stdout
		if len(res.Payload) > 0 {
			body = res.Payload // the unwrapped envelope or self-report payload
		}
		if len(body) > 0 {
			name := "remediation-result.json"
			if info.Step == modelteam.StepCheck {
				name = "verdict.json"
			}
			_ = run.WriteText(filepath.Join(p.dir, name), string(body))
		}
		return nil
	}

	onEscalate := func(_ context.Context, e modelteam.Escalation) error {
		_ = run.Event(m.now(), "info", "remediation_escalated", "the remediation worker could not produce an acceptable fix; the author_remediator takes over", map[string]any{
			"finding": f.ID, "reason": e.Reason.String(), "tier": e.Tier, "attempts": e.Attempts,
		})
		return nil
	}

	// aimesh's own parse judges every result before the lead does: a draft that does not parse is
	// rejected with the parse error as feedback, which replaces the single-model corrective retry. A
	// parsed decline passes, and the lead judges whether declining is right.
	preCheck := func(_ context.Context, _ modelteam.Brief, out []byte) (modelteam.Verdict, error) {
		if _, err := parseRemediation(out, f.File); err != nil {
			return modelteam.Verdict{Feedback: "The reply could not be used: " + err.Error() +
				". Reply with exactly ONE valid JSON object in the OUTPUT CONTRACT's shape and nothing else."}, nil
		}
		return modelteam.Verdict{Accept: true}, nil
	}

	leadMatch, leadAccept := identity.Constraint(leadAdapter.Name(), string(lead.ModelArg))
	workerMatch, workerAccept := identity.Constraint(workerAdapter.Name(), string(worker.ModelArg))
	team := modelteam.Team{
		Lead: modelteam.Lead{
			Adapter: labelledAdapter{leadAdapter, review.RoleAuthorRemediator},
			Model:   string(lead.ModelArg), Match: leadMatch, Accept: leadAccept, Effort: lead.Effort,
		},
		Workers: []modelteam.Worker{{
			Adapter: labelledAdapter{workerAdapter, review.RoleRemediationWorker},
			Model:   string(worker.ModelArg), Match: workerMatch, Accept: workerAccept, Effort: worker.Effort,
			Attempts: remediationWorkerAttempts,
		}},
		PreCheck:      preCheck,
		CheckTakeover: true,
		Hooks:         modelteam.Hooks{Before: before, After: after, OnEscalate: onEscalate},
		Prompts:       modelteam.Prompts{Check: remediationCheckOpening},
	}
	brief := modelteam.Brief{
		Instructions: remediationprompt.Render(remediationprompt.Input{
			Finding: f, FilePath: f.File, FileContent: fileContent, Truncated: truncated,
		}),
		Criteria: remediationCriteria,
	}
	out, runErr := team.Run(ctx, brief)
	// A Before hook that fails leaves no in-flight call; one that succeeded always reaches After.
	if cur != nil {
		_, _, _ = ws.Discard(cur.copyH)
	}

	// The calls modelteam recorded align one to one with the calls the hooks recorded.
	for i, cr := range out.Calls {
		if i >= len(tr.record.Calls) {
			break
		}
		tc := &tr.record.Calls[i]
		tc.DurationMs = cr.Duration.Milliseconds()
		u := cr.Result.Usage
		if u.HasInputTokens {
			v := u.InputTokens
			tc.InputTokens = &v
		}
		if u.HasOutputTokens {
			v := u.OutputTokens
			tc.OutputTokens = &v
		}
		if u.HasCost {
			v := u.CostUSD
			tc.CostUSD = &v
		}
	}
	s := out.Spend()
	tr.spend = review.TeamSpend{
		Calls: s.Calls, CostUSD: s.CostUSD, CostReported: s.CostReported,
		InputTokens: s.InputTokens, InputReported: s.InputReported,
		OutputTokens: s.OutputTokens, OutputReported: s.OutputReported,
	}
	for _, e := range out.Escalations {
		te := review.TeamEscalation{Reason: e.Reason.String(), Tier: e.Tier, Attempts: e.Attempts, Signal: string(e.Signal)}
		if e.Reason == modelteam.ReasonExit || e.Reason == modelteam.ReasonTimeout {
			code := e.ExitCode
			te.ExitCode = &code
		}
		tr.record.Escalations = append(tr.record.Escalations, te)
	}

	if haltErr == nil && errors.Is(runErr, modelcall.ErrMismatch) {
		// Defensive: every mismatch reaches After, which records it; this keeps the halt if one did not.
		haltErr = fault.Wrap(fault.Model, "model identity mismatch", runErr).WithHalt("E").WithReason("model_identity_mismatch")
	}
	if haltErr != nil {
		tr.record.Outcome, tr.record.Error = review.TeamOutcomeHalted, haltErr.Error()
		tr.caveats = nil
		return tr, haltErr
	}
	if runErr != nil {
		tr.record.Outcome, tr.record.Error = review.TeamOutcomeMarkerFallback, runErr.Error()
		tr.caveats = nil
		msg := "remediation team failed; marker fallback"
		if k := len(out.Calls); k > 0 && m.callTimeout > 0 {
			last := out.Calls[k-1]
			if calltimeout.Hit(ctx, last.Err, last.Result, last.Duration, m.callTimeout) {
				effort := lead.Effort
				if last.Info.Role == modelteam.RoleWorker {
					effort = worker.Effort
				}
				msg += callLimitAdvice(m.callTimeout, effort)
			}
		}
		_ = run.Event(m.now(), "warn", "remediation_completed", msg, map[string]any{"finding": f.ID, "error": runErr.Error()})
		return tr, nil
	}

	tr.record.By = out.By.String()
	rr, perr := parseRemediation(out.Output, f.File)
	if perr != nil {
		// PreCheck accepted this output, so it parses; a failure here falls back like any other.
		tr.record.By, tr.record.Outcome, tr.record.Error = "none", review.TeamOutcomeMarkerFallback, perr.Error()
		tr.caveats = nil
		_ = run.Event(m.now(), "warn", "remediation_completed", "remediation team result unparseable; marker fallback", map[string]any{"finding": f.ID, "error": perr.Error()})
		return tr, nil
	}
	if rr.NoEdit || len(rr.Edits) == 0 {
		tr.record.Outcome, tr.declined, tr.caveats = review.TeamOutcomeDeclined, true, nil
		_ = run.Event(m.now(), "info", "remediation_completed", "remediation team declined a safe fix; nothing is written for this finding", map[string]any{"finding": f.ID, "by": tr.record.By, "reason": oneLineReason(rr.Reason)})
		return tr, nil
	}
	tr.record.Outcome, tr.edits = review.TeamOutcomeEdits, rr.Edits
	_ = run.Event(m.now(), "info", "remediation_completed", "remediation team produced edits", map[string]any{"finding": f.ID, "by": tr.record.By, "edits": len(rr.Edits)})
	return tr, nil
}
