package run

// governedWrite is the only code that turns adjudicated findings into bytes in a live workspace. The
// journal, content pins, cancel/commit gate, per-finding staging, receipt and edit-target
// authorization live here, so they hold on every surface: Manager.Remediate and handleMode's
// patch/apply branch both call it, and neither commits on its own.
//
// Callers differ only in inputs:
//
//   - Pins: a fromRun remediation carries base hashes from the report run and re-verifies them
//     against the live tree before copying; a full cycle records pins from the isolated copy its edits
//     derive from and requires each to match the digest the live tree held when the review cycle
//     started. Either way a destination whose content changed is never written.
//   - Trusted roots: a stored decision set is checked against the roots in force now; a full cycle is
//     not, because an agent surface may review a directory it materialized (see Request.TrustedRoots).

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"maps"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/Tim-Butterfield/aimesh/internal/audit"
	"github.com/Tim-Butterfield/aimesh/internal/fault"
	"github.com/Tim-Butterfield/aimesh/internal/review"
	"github.com/Tim-Butterfield/aimesh/internal/review/access/rootfile"
	"github.com/Tim-Butterfield/aimesh/internal/review/engine/remediation"
	"github.com/Tim-Butterfield/aimesh/internal/review/schema"
	"github.com/Tim-Butterfield/aimesh/internal/scope"
	"github.com/Tim-Butterfield/aimesh/internal/workspace"
)

// defaultWriteArtifacts is the run-relative directory a write window records itself in, as named in
// docs/mcp.md and docs/security.md. The first write window of any run uses it.
const defaultWriteArtifacts = "remediation"

// Reason codes for a finding that produced no write, recorded on the receipt.
const (
	// reasonTargetNotShownOrExcluded: the file is empty, excluded, or was never shown to a reviewer.
	reasonTargetNotShownOrExcluded = "target_not_shown_or_excluded"
	// reasonTargetAbsentFromCopy: the file is not in this window's isolated copy, so there is no
	// base to edit.
	reasonTargetAbsentFromCopy = "target_absent_from_copy"
	// reasonNoEditProposed: neither the model nor the deterministic engine produced an edit.
	reasonNoEditProposed = "no_edit_proposed"
	// reasonRemediationDeclined: the author_remediator answered and declined to fix the finding
	// (noEdit, or no edits). Nothing is written for it, not even the review marker.
	reasonRemediationDeclined = "remediation_declined"
	// reasonEditFailed: at least one hunk did not apply, so the whole finding was rolled back.
	reasonEditFailed = "edit_failed"
	// reasonAnchorDisturbed: an earlier finding's edit in this window overlapped one of this finding's
	// anchors or changed how often it occurs, so the anchor would no longer resolve to the text the
	// finding was planned against. Nothing of the finding was staged.
	reasonAnchorDisturbed = "anchor_disturbed_by_earlier_edit"
	// reasonEditNoChange: every hunk applied, but the file's bytes are unchanged, so nothing reaches
	// the diff or the commit.
	reasonEditNoChange = "edit_no_change"
)

// Edit origins, recorded per journaled hunk and per finding write.
const (
	// originModel is an author_remediator-authored anchored fix.
	originModel = "model"
	// originMarker is the deterministic review marker, written when there is no model remediator or
	// its call produced no usable answer. It flags the finding in the file; it does not fix it. A
	// remediator that answers and declines gets no marker (reasonRemediationDeclined).
	originMarker = "marker"
)

// patchesDir is the run-relative directory the first write window records its patch in, as named in
// docs/review.md. A later window of a converging apply records its own patch beside it, in
// patches/cycle-<n>/, so no window's undo patch is overwritten.
const patchesDir = "patches"

// ReasonApplyRefusedProtectedPath is the run-level reason code for a remediation that completed with
// at least one protected-path refusal (exit 7). Each refused receipt row carries the per-finding code
// review.ApplyRefusalProtectedPath.
const ReasonApplyRefusedProtectedPath = "apply_refused_protected_path"

// Reason codes for a selective apply that names no writable finding. Both refuse before the write
// window, so nothing is copied or written.
const (
	// ReasonSelectionEmpty: `select` was supplied and is empty; an empty filter never means
	// "apply everything".
	ReasonSelectionEmpty = "apply_selection_empty"
	// ReasonSelectionMatchedNothing: no fingerprint in `select` names a finding in the accepted set.
	// A partial match proceeds and reports the unmatched entries.
	ReasonSelectionMatchedNothing = "apply_selection_matched_nothing"
	// ReasonSelectWithoutWrite: a selection was supplied to a run whose effective mode writes
	// nothing, so it would be ignored. Refused before any run work.
	ReasonSelectWithoutWrite = "select_without_write"
)

// findingWrite is one accepted finding's write outcome, enough for the caller to finalize its
// decision state.
type findingWrite struct {
	FindingID string
	File      string
	// Applied is true when the finding's hunks are in the committed bytes (apply) or the produced
	// diff (patch).
	Applied bool
	// Skipped is true when the finding produced no write: its target was not shown, excluded or
	// empty, no edit was proposed, or the remediator declined to fix it.
	Skipped bool
	// Refused is true when the finding's target is a protected path. Unlike a skip, a refusal
	// declines a proposed write and marks the run as not cleanly successful.
	Refused bool
	// Reason is the stable machine code for a finding that was not applied.
	Reason string
	// Origin is originModel or originMarker for an applied finding: whether the write is a fix or
	// only the deterministic review marker.
	Origin string
}

// writeRequest is one governed write. Its fields supply facts to the write rules; none selects a
// different rule.
type writeRequest struct {
	// Workspace is the live root being written, and Identity its canonical identity as captured when
	// the write was decided. An unbound identity halts.
	Workspace string
	Identity  WorkspaceIdentity
	// Mode is ModePatch or ModeApply.
	Mode review.Mode
	// Plan is the resolved plan, used only to select the author_remediator lane.
	Plan review.RunPlan
	// SourceRunID names the run whose decision set this applies; empty for this run's own.
	SourceRunID string
	// Artifacts is the run-relative directory for this window's journal, commit-attempt marker and
	// receipt; empty means defaultWriteArtifacts.
	Artifacts string
	// Patches is the run-relative directory for this window's changes.patch and patch-summary.json;
	// empty means patchesDir.
	Patches string
	// CallIDPrefix is prepended to each remediator call id ("remediate-<n>"), so every write window
	// of a run records its model calls under distinct ids. A run with a single window may leave it
	// empty.
	CallIDPrefix string
	// Findings and Decisions are the adjudicated set. They are reconciled by finding id, never by
	// position.
	Findings  []review.Finding
	Decisions []review.Decision
	// Accept reports whether a reconciled decision authorizes a write.
	Accept func(review.Decision) bool
	// Select, when non-nil, narrows the accepted set to findings whose host-computed fingerprint it
	// names. Accept decides what may be written and Select what the caller asked for; the write is
	// their intersection, and a selection can only reduce it.
	Select []string
	// SelectPrimary marks the window whose selection outcome is reported and whose empty match is a
	// refusal. Later cycles of a converging apply are not measured, because a selected finding may
	// already have been applied.
	SelectPrimary bool
	// Shown is the set of workspace-relative files a reviewer was shown.
	Shown map[string]bool
	// Pins maps each path to the content digest this write was decided against. PinsFromCopy records
	// them from the isolated copy instead. A nil map means nothing may be written.
	Pins         map[string]string
	PinsFromCopy bool
	// CyclePins, with PinsFromCopy, are the digests of the cycle's reviewable files as the live tree
	// held them when the review cycle started (see cycleStartPins). Every target pinned from the copy
	// must match its cycle-start digest, so a file that changed while the reviewers and adjudicator
	// ran halts the window with ReasonStaleDecisionSet before anything is journaled or written. nil
	// skips the comparison; a fromRun write carries its own Pins instead.
	CyclePins map[string]string
	// TrustedRoots, when non-empty, must contain the workspace.
	TrustedRoots []string
	// OnJournal, when set, receives the journal once it is durable and before the first edit. It must
	// not block or panic.
	OnJournal func(Journal)
	// ProtectedWaivers are the operator's per-path waivers, applied to root admission and the write
	// denylist alike. See Request.ProtectedWaivers.
	ProtectedWaivers []string
	// Exclusions are the workspace overrides the reviewed files were selected under; the write copy,
	// its staging and its commit use the same ones, so a write reaches only what a review could show.
	Exclusions workspace.Overrides
	// VerifyCommands and VerifyTimeout carry the operator's build/test commands. See verify.go.
	VerifyCommands []string
	VerifyTimeout  time.Duration
}

// writeResult is what the window did. It is populated on every path, including a halt.
type writeResult struct {
	Journal   Journal
	Receipt   Receipt
	Cancelled bool
	Withheld  []review.WithheldFile
	Findings  []findingWrite
	// Refusals are the protected-path refusals, keyed by host-computed fingerprint rather than the
	// model-authored finding id.
	Refusals []review.ApplyRefusal
	// Selection is what a narrowing selection did, set only on the primary window.
	Selection *review.ApplySelection
	// Accepted counts decisions that authorized a write after selection. Zero means the window
	// closed before any copy was made.
	Accepted int
	// Committed reports whether the live commit completed; always false in patch mode.
	Committed bool
	// Applied counts findings whose hunks reached the live tree.
	Applied int
	// Verification is what the operator's commands did before and after the edits; nil when none
	// were supplied. Nothing branches on it.
	Verification *review.VerificationReport
	// IdentityCaveats are the remediator calls whose edits were used and whose model identity is
	// short of verified, deduplicated.
	IdentityCaveats []review.IdentityCaveat
	// Team records the remediation team's calls, per finding; nil unless the plan names a
	// remediation_worker.
	Team *review.RemediationTeam
	// UndoPatch is the absolute path of the reverse-appliable patch, set only for an apply into a tree
	// without version control.
	UndoPatch string
}

// selectAccepted narrows a reconciled accepted set to the findings whose host-computed fingerprint a
// caller named, and reports what matched. It keys on schema.Fingerprint, never the model-authored
// Finding.ID, so a model cannot relabel findings to steer a selection. It is a pure filter: a
// fingerprint that names nothing in the set lands in Unmatched.
func selectAccepted(accepted []acceptedTarget, want []string) (review.ApplySelection, []acceptedTarget) {
	sel := review.ApplySelection{Requested: []string{}, Matched: []string{}, Unmatched: []string{}}
	// Trim and deduplicate the caller's list, preserving order.
	seen := map[string]bool{}
	for _, w := range want {
		w = strings.TrimSpace(w)
		if w == "" || seen[w] {
			continue
		}
		seen[w] = true
		sel.Requested = append(sel.Requested, w)
	}
	if len(sel.Requested) == 0 {
		return sel, nil
	}
	// Index by fingerprint; if two accepted findings share one, selecting it selects both.
	byFP := map[string][]acceptedTarget{}
	for _, t := range accepted {
		fp := schema.Fingerprint(t.finding)
		byFP[fp] = append(byFP[fp], t)
	}
	picked := map[int]bool{}
	for _, w := range sel.Requested {
		hits, ok := byFP[w]
		if !ok {
			sel.Unmatched = append(sel.Unmatched, w)
			continue
		}
		sel.Matched = append(sel.Matched, w)
		for _, t := range hits {
			picked[t.index] = true
		}
	}
	// Keep the accepted set's order; call ids and the journal follow it.
	var narrowed []acceptedTarget
	for _, t := range accepted {
		if picked[t.index] {
			narrowed = append(narrowed, t)
		}
	}
	return sel, narrowed
}

// artifact resolves a run-relative path inside this window's artifact directory.
func (w writeRequest) artifact(name string) string {
	dir := w.Artifacts
	if dir == "" {
		dir = defaultWriteArtifacts
	}
	return path.Join(dir, name)
}

// patch resolves a run-relative path inside this window's patch directory.
func (w writeRequest) patch(name string) string {
	dir := w.Patches
	if dir == "" {
		dir = patchesDir
	}
	return path.Join(dir, name)
}

// governedWrite performs one write window (see the file comment). It owns the isolated copy, journal,
// staging, commit and receipt; the caller owns the run directory and the resulting decision states.
// On every return the receipt has been persisted, or the error says why it could not be.
func (m *Manager) governedWrite(ctx context.Context, run *audit.Run, req writeRequest) (writeResult, error) {
	var out writeResult
	out.Findings = []findingWrite{}
	out.Refusals = []review.ApplyRefusal{}
	out.Team = newRemediationTeam(req.Plan)

	pins := req.Pins
	if pins == nil {
		pins = map[string]string{}
	}

	receipt := Receipt{
		SchemaVersion: 1, RunID: run.ID, SourceRunID: req.SourceRunID,
		Mode: string(req.Mode), Status: "complete",
		// BaseHashesVerified is raised only by a comparison against the live tree that succeeded.
		Intended: []IntendedHunk{}, Applied: []AppliedFinding{},
		NotApplied: []AppliedFinding{}, Files: []string{},
	}
	// finish persists the receipt durably. It is the record of what happened, so failing to write it
	// fails the run.
	finish := func(status, reason string) error {
		receipt.Status, receipt.ReasonCode = status, reason
		receipt.IntentSHA256 = intentDigest(receipt.Intended)
		out.Receipt = receipt
		if perr := writeDurableJSON(run.Dir, req.artifact("receipt.json"), receipt); perr != nil {
			return fault.Wrap(fault.Internal, "persist remediation receipt", perr).
				WithReason(ReasonReceiptUnwritable)
		}
		return nil
	}
	// settle, once planning has begun, records every accepted finding that has no write outcome yet as
	// not applied with the halt's reason, so a halted window accounts for each finding it was given.
	var settle func(reason string)
	// halt records the outcome and returns the error to return. If the receipt cannot be persisted,
	// that failure replaces the original fault, so the caller never assumes a receipt exists. A proven
	// identity mismatch (Class E) keeps its class, exit code and reason, because that invariant
	// outranks the receipt; the receipt failure is carried in its message and error chain.
	halt := func(status, reason string, cause error) error {
		if settle != nil {
			settle(reason)
		}
		if perr := finish(status, reason); perr != nil {
			msg := fmt.Sprintf("the remediation %s (%s) could NOT be recorded — treat this run as unreconciled and inspect %s", status, reason, run.Dir)
			if cf, ok := errors.AsType[*fault.Fault](cause); ok && cf.Halt == "E" {
				return fault.Wrap(cf.Code, msg, errors.Join(cause, perr)).WithHalt(cf.Halt).WithReason(cf.Reason())
			}
			return fault.Wrap(fault.Internal, msg, errors.Join(perr, cause)).WithReason(ReasonReceiptUnwritable)
		}
		return cause
	}

	// Reconcile decisions to findings by id first; an unreconcilable set is refused whole.
	accepted, rcerr := reconcileDecisions(req.Findings, req.Decisions, req.Accept)
	if rcerr != nil {
		return out, halt("halted", ReasonDecisionSetUnreconciled, fault.New(fault.Policy, fmt.Sprintf(
			"remediation refused: the decision set does not reconcile with its findings — %v. Decisions are bound to findings by ID, never by position; re-run review_report and remediate from that run rather than from a set that has been reordered, truncated or hand-assembled.",
			rcerr)).WithReason(ReasonDecisionSetUnreconciled))
	}

	// Apply the selection after reconciliation, so it names only verified bindings, and before any
	// other check, so a selection of nothing is refused before any copy or model call.
	if req.Select != nil {
		sel, narrowed := selectAccepted(accepted, req.Select)
		if req.SelectPrimary {
			out.Selection = &sel
			// Record the selection on the receipt before anything can refuse.
			receipt.Selection = &sel
		}
		if len(sel.Requested) == 0 {
			return out, halt("halted", ReasonSelectionEmpty, fault.New(fault.Usage,
				"remediation refused: `select` was supplied and is empty. An empty narrowing filter does NOT mean \"apply everything\" — it names zero findings, so this call would write nothing while reading as a normal apply. Omit `select` to apply the whole accepted set, or name the host-computed fingerprints you want.").
				WithReason(ReasonSelectionEmpty))
		}
		// Only the primary window refuses an empty match; on a later cycle it means the findings
		// were already applied.
		if req.SelectPrimary && len(sel.Matched) == 0 {
			return out, halt("halted", ReasonSelectionMatchedNothing, fault.New(fault.Usage, fmt.Sprintf(
				"remediation refused: none of the %d fingerprint(s) in `select` names a finding in this run's accepted set (%s). Nothing was written. A selector is the HOST-COMPUTED `fingerprint` from the accepted findings of the run being applied — never a finding's `id`, which is model-authored and renumbered.",
				len(sel.Requested), strings.Join(sel.Unmatched, ", "))).
				WithReason(ReasonSelectionMatchedNothing))
		}
		accepted = narrowed
	}

	// A stored decision set can outlive the roots its run was launched with, so enforce the roots in
	// force now, before anything under the workspace is read. The protected-path waivers apply here
	// too, or they would refuse the root they admit.
	if len(req.TrustedRoots) > 0 {
		trust, terr := scope.NewWith(scope.Options{Waivers: req.ProtectedWaivers}, req.TrustedRoots...)
		if terr != nil {
			return out, halt("halted", string(scope.ReasonUnresolvable),
				fault.Wrap(fault.Config, "resolve trusted roots", terr).
					WithHalt(ScopeHaltClass).WithReason(string(scope.ReasonUnresolvable)))
		}
		if _, derr := trust.ResolveWrite(req.Workspace); derr != nil {
			if sf := scopeFault(derr); sf != nil {
				return out, halt("halted", sf.Reason(), sf)
			}
			return out, halt("halted", string(scope.ReasonUnresolvable),
				fault.Wrap(fault.Containment, "workspace outside the trusted roots", derr).
					WithHalt(ScopeHaltClass).WithReason(string(scope.ReasonUnresolvable)))
		}
	}

	// Bind the workspace by identity, not pathname, before checking pins: matching hashes in the wrong
	// tree is the failure this catches.
	if !req.Identity.Bound() {
		return out, halt("halted", ReasonWorkspaceUnbound, fault.New(fault.Policy, fmt.Sprintf(
			"remediation refused: this request carries no canonical identity for the reviewed workspace %q, so there is no way to verify that the path still names the tree that was reviewed. The run that produced the decision set must capture it (review.CaptureWorkspaceIdentity) and carry it on the request.",
			req.Workspace)).WithReason(ReasonWorkspaceUnbound))
	}
	if verr := req.Identity.verifyAgainst(req.Workspace); verr != nil {
		_ = run.Event(m.now(), "error", "run_halted", "workspace identity changed", map[string]any{"workspace": req.Workspace})
		return out, halt("halted", ReasonWorkspaceIdentityChanged, fault.Wrap(fault.Policy, fmt.Sprintf(
			"remediation refused: %v. The accepted set was adjudicated against a specific directory, not against a path string — re-run review_report against the tree you mean to change.",
			verr), verr).WithReason(ReasonWorkspaceIdentityChanged))
	}

	// First staleness check, for pins from an earlier run: refuse before any copy or model call. The
	// commit re-verifies every destination, which is the check that matters for pins taken from the copy.
	if !req.PinsFromCopy {
		if stale := StaleBaseHashes(req.Workspace, pins); len(stale) > 0 {
			_ = run.Event(m.now(), "error", "run_halted", "decision set is stale", map[string]any{"files": stale})
			return out, halt("halted", ReasonStaleDecisionSet, fault.New(fault.Policy, fmt.Sprintf(
				"remediation refused: %d file(s) changed since the review that produced these decisions (%s). The accepted set describes a workspace that no longer exists — re-run review_report and remediate from the new run.",
				len(stale), strings.Join(stale, ", "))).WithReason(ReasonStaleDecisionSet))
		}
		receipt.BaseHashesVerified = len(pins)
	}

	out.Accepted = len(accepted)
	if len(accepted) == 0 {
		if perr := finish("complete", ""); perr != nil {
			return out, perr
		}
		_ = run.Event(m.now(), "info", "remediation_completed", "no accepted findings to apply", nil)
		return out, nil
	}

	// A remediation lane names an adapter this manager must hold; writing markers in place of the
	// remediator, or dropping the worker, would be a silent substitution.
	for _, role := range []review.Role{review.RoleAuthorRemediator, review.RoleRemediationWorker} {
		lane, ok := req.Plan.Lanes[role]
		if !ok || lane.Adapter == "fake" {
			continue
		}
		if _, reg := m.Adapters[lane.Adapter]; !reg {
			return out, halt("halted", "adapter_not_registered", fault.New(fault.Adapter, fmt.Sprintf(
				"remediation refused: adapter %q (role %q) is not registered. Nothing was written.", lane.Adapter, role)).
				WithReason("adapter_not_registered"))
		}
	}

	ws := workspace.New(m.TempBase)
	ws.ProtectedWaivers = req.ProtectedWaivers
	ws.Exclusions = req.Exclusions
	// Root confinement is built here from the workspace, so no caller can supply a wider one.
	confine, serr := scope.NewWith(scope.Options{Waivers: req.ProtectedWaivers}, req.Workspace)
	if serr != nil {
		return out, halt("halted", string(scope.ReasonUnresolvable),
			fault.Wrap(fault.Config, "resolve workspace root", serr).
				WithHalt(ScopeHaltClass).WithReason(string(scope.ReasonUnresolvable)))
	}
	ws.Guard = confine

	// A dirty tree is recorded as an event, never refused: uncommitted work is normal, and
	// changes.patch reverse-applies exactly this run's edits.
	if req.Mode == review.ModeApply {
		if d := ProbeWorkspaceDirtiness(ctx, req.Workspace); d.Known && d.Dirty {
			_ = run.Event(m.now(), "warn", "workspace_dirty", d.Summary(), map[string]any{
				"vcs": d.VCS, "paths": d.Paths, "more": d.More,
			})
		}
	}

	rcopy, cerr := ws.Copy(req.Workspace, false, "remediation")
	if cerr != nil {
		return out, halt("halted", "remediation_copy_failed",
			fault.Wrap(fault.Internal, "provide remediation copy", cerr).WithReason("remediation_copy_failed"))
	}
	defer ws.Cleanup(rcopy)
	if rwh := withheldFrom(stageCopy, rcopy.Caveats); len(rwh) > 0 {
		m.eventWithheld(run, rwh)
		out.Withheld = appendWithheld(out.Withheld, rwh...)
	}

	// The verification baseline runs on a throwaway copy, not rcopy: the commit writes back every
	// file in rcopy that differs from live, so build output there would land in the user's tree.
	verifyBefore := m.baselineOnAThrowawayCopy(ctx, run, ws, req.Workspace, req.VerifyCommands, req.VerifyTimeout)

	// absentFromCopy holds targets this window's copy does not contain (withheld or deleted); they are
	// skipped, not halted.
	absentFromCopy := map[string]bool{}
	// canTarget reports whether a finding's file is non-excluded, was shown, and has a base in the copy.
	canTarget := func(f review.Finding) bool {
		return f.File != "" && !req.Exclusions.Excluded(f.File) && req.Shown[f.File] && !absentFromCopy[f.File]
	}

	// Record pins from the isolated copy, the base every edit derives from. Pinning the live tree
	// would adopt a save made after the copy as the base and then overwrite it.
	if req.PinsFromCopy {
		rels := make([]string, 0, len(accepted))
		for _, t := range accepted {
			if canTarget(t.finding) {
				rels = append(rels, t.finding.File)
			}
		}
		pins = BaseHashes(rcopy.Root, rels)
		// A target the copy lacks is skipped: the run has already recorded why it was not copied.
		// Dropping its pin keeps the commit's pin set exact.
		for rel, pin := range pins {
			if pin == BaseHashAbsent {
				absentFromCopy[rel] = true
				delete(pins, rel)
			}
		}
		// The findings were judged against the tree as it stood when the cycle started, so every
		// target must still hold those bytes. The commit (or, for a patch, the diff-base check) then
		// verifies the live destinations against these same pins.
		if req.CyclePins != nil {
			if stale := pinsDiffer(pins, req.CyclePins); len(stale) > 0 {
				_ = run.Event(m.now(), "error", "run_halted", "decision set is stale", map[string]any{"files": stale})
				return out, halt("halted", ReasonStaleDecisionSet, fault.New(fault.Policy, fmt.Sprintf(
					"remediation refused: %d file(s) changed since this review cycle started (%s), so the accepted findings were judged against content that no longer exists. Nothing was written — re-run the review.",
					len(stale), strings.Join(stale, ", "))).WithReason(ReasonStaleDecisionSet))
			}
		}
	}

	hostLane, hasHost := req.Plan.Lanes[review.RoleAuthorRemediator]
	hostAdapter := m.Adapters[hostLane.Adapter]
	modelRemediation := hasHost && hostLane.Adapter != "fake"
	// A named remediation_worker makes model remediation a lead/worker team (remediationteam.go).
	workerLane, hasWorker := req.Plan.Lanes[review.RoleRemediationWorker]
	workerAdapter := m.Adapters[workerLane.Adapter]
	useTeam := modelRemediation && hasWorker

	// findingResult is one staged finding's outcome in the copy (pass 2).
	type findingResult struct {
		finding review.Finding
		applied bool
		// skipped marks a finding whose hunks applied and changed nothing.
		skipped bool
		reason  string
		origin  string
	}
	var results []findingResult
	// notApplied records a result that did not reach the live tree or the diff, with the given reason
	// unless the result carries its own.
	notApplied := func(r findingResult, reason string) {
		if r.skipped {
			receipt.NotApplied = append(receipt.NotApplied, findingRow(r.finding, review.StateSkipped, r.reason))
			out.Findings = append(out.Findings, findingWrite{
				FindingID: r.finding.ID, File: r.finding.File, Skipped: true, Reason: r.reason,
			})
			return
		}
		if r.reason != "" {
			reason = r.reason
		}
		receipt.NotApplied = append(receipt.NotApplied, findingRow(r.finding, review.StateReportedValid, reason))
		out.Findings = append(out.Findings, findingWrite{
			FindingID: r.finding.ID, File: r.finding.File, Reason: reason,
		})
	}
	settle = func(reason string) {
		recorded := make(map[string]bool, len(out.Findings))
		for _, fw := range out.Findings {
			recorded[fw.FindingID] = true
		}
		for _, r := range results {
			if !recorded[r.finding.ID] {
				notApplied(r, reason)
				recorded[r.finding.ID] = true
			}
		}
		for _, t := range accepted {
			if !recorded[t.finding.ID] {
				notApplied(findingResult{finding: t.finding}, reason)
				recorded[t.finding.ID] = true
			}
		}
	}

	// Pass 1 computes every intended hunk without writing, so the journal is a complete statement of
	// intent.
	type plannedEdit struct {
		finding review.Finding
		edits   []review.Edit
		origin  string
	}
	var planned []plannedEdit
	// cancelBeforeWrite closes the window when ctx is cancelled before any edit is staged: nothing has
	// been written to the copy, so stopping is safe.
	cancelBeforeWrite := func() error {
		_, _, _ = ws.Discard(rcopy)
		out.Cancelled = true
		_ = run.Event(m.now(), "warn", "remediation_completed", "cancelled before the write window opened; nothing was written", nil)
		return halt("cancelled", ReasonRemediateCancelled,
			fault.Wrap(fault.Policy, "remediation cancelled before any write", ctx.Err()).
				WithHalt("F").WithReason(ReasonRemediateCancelled))
	}
	for _, t := range accepted {
		// A cancelled run makes no further remediator call or copy.
		if ctx.Err() != nil {
			return out, cancelBeforeWrite()
		}
		f := t.finding
		// Check confinement before the skip rules. A protected-path denial is a recorded refusal and
		// the other findings proceed; any other denial (outside the root, unresolvable) is an escape
		// and halts.
		if aerr := authorizeTarget(ws, rcopy, f.File); aerr != nil {
			d, isDenial := scope.AsDenial(aerr)
			if !isDenial || d.Reason != scope.ReasonWriteDenied {
				return out, halt("halted", fault.ReasonOf(aerr), aerr)
			}
			receipt.NotApplied = append(receipt.NotApplied, findingRow(f, review.StateReportedValid, review.ApplyRefusalProtectedPath))
			out.Findings = append(out.Findings, findingWrite{
				FindingID: f.ID, File: f.File, Refused: true,
				Reason: review.ApplyRefusalProtectedPath,
			})
			out.Refusals = append(out.Refusals, review.ApplyRefusal{
				// Key by the host-computed fingerprint, which survives renumbering and cannot be
				// relabelled by a model.
				Fingerprint: schema.Fingerprint(f),
				File:        f.File,
				Reason:      review.ApplyRefusalProtectedPath,
				FindingID:   f.ID,
			})
			_ = run.Event(m.now(), "warn", "apply_refused_protected_path",
				"finding targets a protected path; refused and NOT applied, the rest of the remediation proceeds",
				map[string]any{"finding": f.ID, "file": f.File, "rule": d.Rule})
			continue
		}
		if !canTarget(f) {
			reason, message := reasonTargetNotShownOrExcluded, "finding targets an excluded/unshown/empty path; not applied"
			if absentFromCopy[f.File] {
				reason, message = reasonTargetAbsentFromCopy, "finding targets a file this run holds no copy of; not applied"
			}
			receipt.NotApplied = append(receipt.NotApplied, findingRow(f, review.StateSkipped, reason))
			out.Findings = append(out.Findings, findingWrite{
				FindingID: f.ID, File: f.File, Skipped: true, Reason: reason,
			})
			_ = run.Event(m.now(), "warn", "remediation_completed", message,
				map[string]any{"finding": f.ID, "file": f.File})
			continue
		}
		var edits []review.Edit
		origin := originMarker
		if modelRemediation {
			// Every finding is planned against the copy as it stood before this window applied any
			// edit. Pass 2 refuses a finding whose anchors an earlier finding's edit disturbed.
			if content, truncated, readErr := readBounded(rcopy.Root, f.File); readErr == nil {
				callID := fmt.Sprintf("%sremediate-%d", req.CallIDPrefix, t.index)
				var e []review.Edit
				var caveats []review.IdentityCaveat
				var declined bool
				var herr error
				if useTeam {
					var tr teamRemediation
					tr, herr = m.teamRemediationCall(ctx, run, ws, rcopy.Root, hostLane, hostAdapter, workerLane, workerAdapter, f, content, truncated, callID)
					e, caveats, declined = tr.edits, tr.caveats, tr.declined
					out.Team.Findings = append(out.Team.Findings, tr.record)
					out.Team.Spend = out.Team.Spend.Add(tr.spend)
				} else {
					var caveat *review.IdentityCaveat
					e, caveat, declined, herr = m.hostRemediationCall(ctx, run, ws, rcopy.Root, hostLane, hostAdapter, f, content, truncated, callID)
					if caveat != nil {
						caveats = []review.IdentityCaveat{*caveat}
					}
				}
				if herr != nil {
					// A proven identity mismatch on the remediator halts; it is never a marker fallback.
					return out, halt("halted", fault.ReasonOf(herr), herr)
				}
				if declined {
					// The model looked at the finding and declined to fix it, so nothing is written:
					// no fix, and no review marker in its place.
					receipt.NotApplied = append(receipt.NotApplied, findingRow(f, review.StateSkipped, reasonRemediationDeclined))
					out.Findings = append(out.Findings, findingWrite{
						FindingID: f.ID, File: f.File, Skipped: true, Reason: reasonRemediationDeclined,
					})
					continue
				}
				if len(e) > 0 {
					edits, origin = e, originModel
					for _, c := range caveats {
						out.IdentityCaveats = appendIdentityCaveat(out.IdentityCaveats, c)
					}
				}
			}
		}
		if len(edits) == 0 {
			// The marker goes in the file's own comment syntax, after any line that must stay first
			// (a shebang, an XML declaration, an encoding line), so it needs the file's content.
			edits, origin = remediation.ProposeIn(f, readCopyFile(rcopy.Root, f.File)), originMarker
		}
		if len(edits) == 0 {
			receipt.NotApplied = append(receipt.NotApplied, findingRow(f, review.StateSkipped, reasonNoEditProposed))
			out.Findings = append(out.Findings, findingWrite{
				FindingID: f.ID, File: f.File, Skipped: true, Reason: reasonNoEditProposed,
			})
			continue
		}
		for _, e := range edits {
			// Every edit target must match what was reviewed, not merely lie inside the root.
			if terr := authorizeEditTarget(f, e, req.Shown, pins); terr != nil {
				return out, halt("halted", fault.ReasonOf(terr), terr)
			}
			// e.File equals f.File, which already passed the denylist, so any denial here is an
			// escape and halts.
			if aerr := authorizeTarget(ws, rcopy, e.File); aerr != nil {
				return out, halt("halted", fault.ReasonOf(aerr), aerr)
			}
			receipt.Intended = append(receipt.Intended, IntendedHunk{
				FindingID: f.ID, Fingerprint: schema.Fingerprint(f), File: e.File, Anchor: e.Anchor, Occurrence: e.Occurrence,
				Bytes: len(e.Replacement), Origin: origin,
				ReplacementSHA256: hunkDigest(e.Replacement),
			})
		}
		planned = append(planned, plannedEdit{finding: f, edits: edits, origin: origin})
	}

	// The journal must be durable before the first edit; if it cannot be written, nothing is written.
	journal := Journal{
		SchemaVersion: 1, RunID: run.ID, SourceRunID: req.SourceRunID, Mode: string(req.Mode),
		Hunks: receipt.Intended, IntentSHA256: intentDigest(receipt.Intended),
	}
	out.Journal = journal
	receipt.IntentSHA256 = journal.IntentSHA256
	if jerr := writeDurableJSON(run.Dir, req.artifact("journal.json"), journal); jerr != nil {
		return out, halt("halted", ReasonJournalUnwritable, fault.Wrap(fault.Internal, fmt.Sprintf(
			"the write journal could not be made durable in %s, so the write window was not opened and NOTHING was written",
			run.Dir), jerr).WithReason(ReasonJournalUnwritable))
	}
	_ = run.Event(m.now(), "info", "remediation_journaled", "intended hunks journaled before any write",
		map[string]any{"hunks": len(journal.Hunks), "files": journaledFiles(journal.Hunks)})
	if req.OnJournal != nil {
		req.OnJournal(journal)
	}

	// Cancellation is honored while planning, here and at the commit, never mid-hunk, where it would
	// leave an unjournaled copy.
	if ctx.Err() != nil {
		return out, cancelBeforeWrite()
	}

	// Pass 2 applies edits to the copy; only the commit reaches the live tree. Each finding is
	// all-or-nothing: its files are snapshotted and restored if any hunk fails, so the receipt matches
	// what ships. A failed rollback halts, because the copy then matches no recorded intent.
	// original holds each target's bytes before any finding of this window was staged: the content
	// every finding was planned against. claimed holds, per file, the original spans the findings
	// staged so far replaced, and touched the files they changed.
	original := map[string]string{}
	for _, p := range planned {
		for _, e := range p.edits {
			if _, ok := original[e.File]; !ok {
				original[e.File] = readCopyFile(rcopy.Root, e.File)
			}
		}
	}
	claimed := map[string][]byteRange{}
	touched := map[string]bool{}
	for _, p := range planned {
		targets := make([]string, 0, len(p.edits))
		for _, e := range p.edits {
			targets = append(targets, e.File)
		}
		// An anchor resolves against the copy as earlier findings left it. If one of them disturbed
		// this finding's anchor, the edit would land somewhere other than where the finding was
		// planned, so the finding is not staged.
		if moved := anchorsDisturbed(rcopy.Root, p.edits, original, claimed, touched); moved != "" {
			_ = run.Event(m.now(), "warn", "remediation_completed",
				"an earlier finding's edit disturbed this finding's anchor; not applied",
				map[string]any{"finding": p.finding.ID, "file": moved})
			results = append(results, findingResult{finding: p.finding, reason: reasonAnchorDisturbed})
			continue
		}
		before := readCopyFiles(rcopy.Root, targets)
		snap, serr := ws.SnapshotFiles(rcopy, targets)
		if serr != nil {
			return out, halt("halted", ReasonStageRollbackFailed, fault.Wrap(fault.Internal, fmt.Sprintf(
				"finding %s could not be staged for an all-or-nothing apply", p.finding.ID), serr).
				WithReason(ReasonStageRollbackFailed))
		}
		failed := 0
		for _, e := range p.edits {
			if aerr := ws.ApplyEdit(rcopy, e); aerr != nil {
				failed++
				_ = run.Event(m.now(), "warn", "remediation_completed", "edit not applied",
					map[string]any{"finding": p.finding.ID, "error": aerr.Error()})
			}
		}
		if failed > 0 {
			if rerr := ws.RestoreFiles(rcopy, snap); rerr != nil {
				return out, halt("halted", ReasonStageRollbackFailed, fault.Wrap(fault.Internal, fmt.Sprintf(
					"finding %s applied %d of %d hunk(s) and could not be rolled back out of the isolated copy; nothing was committed",
					p.finding.ID, len(p.edits)-failed, len(p.edits)), rerr).
					WithReason(ReasonStageRollbackFailed))
			}
			results = append(results, findingResult{finding: p.finding, reason: reasonEditFailed})
			continue
		}
		// A finding whose hunks leave its files byte-identical wrote nothing, so it is not counted
		// as applied: it would reach neither the diff nor the commit.
		if maps.Equal(before, readCopyFiles(rcopy.Root, targets)) {
			results = append(results, findingResult{finding: p.finding, skipped: true, reason: reasonEditNoChange})
			continue
		}
		for _, e := range p.edits {
			// A prepend claims no span but still changes the file, so later anchors in it are
			// re-counted.
			touched[e.File] = true
			claimed[e.File] = append(claimed[e.File], anchorRanges(original[e.File], e)...)
		}
		results = append(results, findingResult{finding: p.finding, applied: true, origin: p.origin})
	}
	// The commit is derived from the diff, so a diff failure halts.
	if testHookBeforeDiff != nil {
		testHookBeforeDiff(rcopy.Root)
	}
	diff, changes, derr := ws.Diff(rcopy)
	if derr != nil {
		_, _, _ = ws.Discard(rcopy)
		f := diffFault(derr)
		if wr, ok := workspace.AsRefusal(derr); ok && f.Code == fault.Policy {
			_ = run.Event(m.now(), "error", "run_halted", "the isolated copy does not describe a reviewable write",
				map[string]any{"file": wr.Path, "reason": string(wr.Reason), "rule": wr.Rule, "detail": wr.Detail})
		}
		return out, halt("halted", f.Reason(), f)
	}
	// Patch mode has no commit to verify the destinations, so the diff's base is verified here: the
	// diff was taken against the live tree, and a save made since the copy would otherwise become the
	// base of a patch that reverts it.
	if req.Mode != review.ModeApply && len(changes) > 0 {
		changedPins := make(map[string]string, len(changes))
		for _, c := range changes {
			changedPins[c.File] = pins[c.File]
		}
		if stale := StaleBaseHashes(req.Workspace, changedPins); len(stale) > 0 {
			_, _, _ = ws.Discard(rcopy)
			_ = run.Event(m.now(), "error", "run_halted", "a patched file changed during the write window", map[string]any{"files": stale})
			return out, halt("halted", ReasonStaleDecisionSet, fault.New(fault.Policy, fmt.Sprintf(
				"patch refused: %d file(s) changed in the live workspace while the patch was being made (%s), so the diff would be taken against content nobody reviewed and would revert those changes. No patch was published — re-run the review.",
				len(stale), strings.Join(stale, ", "))).WithReason(ReasonStaleDecisionSet))
		}
		receipt.BaseHashesVerified = max(receipt.BaseHashesVerified, len(changedPins))
	}
	if len(changes) > 0 {
		if diff != "" {
			if perr := writeDurable(run.Dir, req.patch("changes.patch"), []byte(diff)); perr != nil {
				return out, halt("halted", ReasonPatchUnwritable, fault.Wrap(fault.Internal,
					"the patch artifact could not be written, so the receipt cannot reference it; nothing was committed", perr).
					WithReason(ReasonPatchUnwritable))
			}
			sum := sha256.Sum256([]byte(diff))
			receipt.PatchArtifact, receipt.PatchSHA256 = req.patch("changes.patch"), "sha256:"+hex.EncodeToString(sum[:])
		}
		// Before the commit nothing is applied; an apply rewrites the summary once the commit lands.
		if perr := run.WriteJSON(req.patch("patch-summary.json"), patchSummary(req.Mode, receipt.PatchArtifact, changes, nil)); perr != nil {
			return out, halt("halted", ReasonPatchUnwritable, fault.Wrap(fault.Internal,
				"the patch summary could not be written; nothing was committed", perr).
				WithReason(ReasonPatchUnwritable))
		}
		_ = run.Event(m.now(), "info", "patch_written", "patch artifact written",
			map[string]any{"files": len(changes), "patch": receipt.PatchArtifact})
		// In a tree without version control, changes.patch is the only undo, so name it on the
		// record. EnsureDurableRunDir keeps it out of the OS temp directory. A later window of a
		// converging apply has its own patch, and the run is undone by reversing every window's
		// patch, the latest first.
		if req.Mode == review.ModeApply && receipt.PatchArtifact != "" {
			if !UnderVersionControl(req.Workspace) {
				out.UndoPatch = filepath.Join(run.Dir, receipt.PatchArtifact)
				msg := fmt.Sprintf(
					"this tree is under no version control, so reverse-applying %s is the ONLY way to undo what this run is about to write (`git apply -R <patch>`, or `patch -R -p1 < <patch>`)", out.UndoPatch)
				if req.Patches != "" {
					msg += "; this run wrote in more than one window, so reverse every window's changes.patch under " +
						filepath.Join(run.Dir, patchesDir) + ", this one first"
				}
				_ = run.Event(m.now(), "warn", "undo_is_this_patch", msg, map[string]any{"undoPatch": out.UndoPatch})
			}
		}
	}

	if req.Mode == review.ModeApply {
		// The second boundary is decided once under a lock: cancelled or committing, never both.
		var window writeWindow
		if !window.enter(ctx) {
			_, _, _ = ws.Discard(rcopy)
			out.Cancelled = true
			_ = run.Event(m.now(), "warn", "remediation_completed", "cancelled before commit; the live workspace is unchanged", nil)
			return out, halt("cancelled", ReasonRemediateCancelled,
				fault.Wrap(fault.Policy, "remediation cancelled before apply", ctx.Err()).
					WithHalt("F").WithReason(ReasonRemediateCancelled))
		}
		// The root may have been replaced while the remediator ran; content pins alone would pass a
		// replacement holding identical targets, so the identity is checked again at the commit.
		if verr := req.Identity.verifyAgainst(req.Workspace); verr != nil {
			_, _, _ = ws.Discard(rcopy)
			_ = run.Event(m.now(), "error", "run_halted", "workspace identity changed", map[string]any{"workspace": req.Workspace})
			return out, halt("halted", ReasonWorkspaceIdentityChanged, fault.Wrap(fault.Policy, fmt.Sprintf(
				"remediation refused at the commit boundary: %v. NOTHING was written — the directory at this path is not the one the review judged.",
				verr), verr).WithReason(ReasonWorkspaceIdentityChanged))
		}
		// The window is open and the context no longer decides the outcome (see writeWindow). The
		// durable marker records that a commit was entered, so a crash is visible; the receipt claims
		// an attempt only once the marker is durable.
		if merr := writeDurableJSON(run.Dir, req.artifact("commit-attempt.json"), map[string]any{
			"schemaVersion": 1, "runId": run.ID, "sourceRunId": req.SourceRunID,
			"mode": string(req.Mode), "intentSha256": journal.IntentSHA256,
			"files": changedFiles(changes), "at": m.now().UTC().Format(time.RFC3339Nano),
		}); merr != nil {
			_, _, _ = ws.Discard(rcopy)
			return out, halt("halted", ReasonJournalUnwritable, fault.Wrap(fault.Internal,
				"the commit-attempt marker could not be made durable, so an interrupted commit would be unreconcilable; nothing was committed", merr).
				WithReason(ReasonJournalUnwritable))
		}
		receipt.CommitAttempted = true
		if testHookInsideWriteWindow != nil {
			testHookInsideWriteWindow()
		}
		// Second staleness check: the commit verifies each destination against its pin immediately
		// before replacing it, catching in-place saves made during the model calls. This is the only
		// live-workspace commit.
		committed, commitErr := ws.CommitExpecting(rcopy, pins)
		if commitErr != nil {
			_, _, _ = ws.Discard(rcopy)
			// The commit rolled back, so every planned finding is recorded as not applied: halt settles
			// them with its reason.
			// A destination that drifted is the same event as a stale decision set, so it uses the
			// same reason code and is a policy refusal rather than an internal error.
			if wr, ok := workspace.AsRefusal(commitErr); ok && isDestinationDrift(wr.Reason) {
				return out, halt("halted", ReasonStaleDecisionSet, fault.Wrap(fault.Policy, fmt.Sprintf(
					"remediation refused at the commit boundary: %q is no longer what the review judged (%s). NOTHING was written — the commit rolled back. Re-run the review and remediate from the new run.",
					wr.Path, wr.Reason), commitErr).WithReason(ReasonStaleDecisionSet))
			}
			if wr, ok := workspace.AsRefusal(commitErr); ok && wr.Reason == workspace.ReasonStagedFileMissing {
				return out, halt("halted", ReasonCopyFileMissing, fault.Wrap(fault.Policy, fmt.Sprintf(
					"remediation refused at the commit boundary: %q is missing from the isolated copy (%s), and a deletion is never written to the live workspace. NOTHING was written.",
					wr.Path, wr.Detail), commitErr).WithReason(ReasonCopyFileMissing))
			}
			if wr, ok := workspace.AsRefusal(commitErr); ok && wr.Reason == workspace.ReasonStagedWithheld {
				return out, halt("halted", ReasonCopyFileWithheld, fault.Wrap(fault.Policy, fmt.Sprintf(
					"remediation refused at the commit boundary: %q is staged in the isolated copy but was withheld from it (%s), so its write was never reviewed. NOTHING was written.",
					wr.Path, wr.Rule), commitErr).WithReason(ReasonCopyFileWithheld))
			}
			if sf := scopeFault(commitErr); sf != nil {
				return out, halt("halted", sf.Reason(), sf)
			}
			return out, halt("halted", ReasonApplyCommitFailed,
				fault.Wrap(fault.Internal, "commit remediation to live workspace", commitErr).
					WithReason(ReasonApplyCommitFailed))
		}
		// The receipt is derived from the successful commit, not from the copy.
		receipt.Committed, out.Committed = true, true
		receipt.Files = append(receipt.Files, committed...)
		// The commit compared every destination it replaced against its pin.
		receipt.BaseHashesVerified = max(receipt.BaseHashesVerified, len(committed))
		if len(changes) > 0 {
			_ = run.WriteJSON(req.patch("patch-summary.json"), patchSummary(req.Mode, receipt.PatchArtifact, changes, committed))
		}
		for _, r := range results {
			if r.applied {
				receipt.Applied = append(receipt.Applied, findingRow(r.finding, review.StateApplied, ""))
				out.Findings = append(out.Findings, findingWrite{
					FindingID: r.finding.ID, File: r.finding.File, Applied: true, Origin: r.origin,
				})
				out.Applied++
				continue
			}
			notApplied(r, "")
		}
		_ = run.Event(m.now(), "info", "apply_committed", "applied edits to live workspace",
			map[string]any{"files": committed})
	} else {
		// Patch mode: "applied" means reached the diff, and the file list is the diff's.
		receipt.Files = append(receipt.Files, changedFiles(changes)...)
		for _, r := range results {
			if r.applied {
				receipt.Applied = append(receipt.Applied, findingRow(r.finding, review.StateReportedValid, ""))
				out.Findings = append(out.Findings, findingWrite{
					FindingID: r.finding.ID, File: r.finding.File, Applied: true, Origin: r.origin,
				})
				continue
			}
			notApplied(r, "")
		}
	}
	sort.Strings(receipt.Files)

	// The receipt is persisted before the after-edit verification, so the window between a live commit
	// and its durable record stays as short as the write allows. The receipt does not depend on the
	// verification, which is recorded beside it.
	if perr := finish("complete", ""); perr != nil {
		_, _, _ = ws.Discard(rcopy)
		return out, perr
	}

	// The after-edit verification runs on the same copy after the commit: the commit writes back every
	// differing file, so build output from an earlier run would land in the user's tree, and running
	// afterwards means a failing suite cannot block the commit.
	if len(req.VerifyCommands) > 0 {
		_ = run.Event(m.now(), "info", "verification_after_start",
			fmt.Sprintf("re-running %d project command(s) on the containment copy, now with the applied edits", len(req.VerifyCommands)),
			map[string]any{"commands": req.VerifyCommands})
		after := runVerifyPass(ctx, rcopy.Root, req.VerifyCommands, req.VerifyTimeout)
		m.eventVerification(run, "verification_after_done", "after", after)
		out.Verification = newVerificationReport(rcopy.Root, req.VerifyCommands, verifyBefore, after)
		_ = run.WriteJSON(req.artifact("verification.json"), out.Verification)
		_ = run.Event(m.now(), "info", "verification_delta",
			"verification delta: "+out.Verification.Delta+" — RECORDED, not enforced: nothing was dropped, downgraded or blocked by it",
			map[string]any{"delta": out.Verification.Delta})
	}

	_, _, _ = ws.Discard(rcopy)
	return out, nil
}

// findingRow is one finding's receipt row. It carries the host-computed fingerprint beside the id,
// because a full cycle renumbers its findings after the write window, and the fingerprint is what
// joins the row to the finding the run reports.
func findingRow(f review.Finding, state review.DecisionState, reason string) AppliedFinding {
	return AppliedFinding{
		FindingID: f.ID, Fingerprint: schema.Fingerprint(f), File: f.File,
		State: string(state), Reason: reason,
	}
}

// diffFault classifies a failed diff of the remediation copy. A copy that lacks a file its snapshot
// holds, or stages a file it could not have shown, is a policy refusal naming the file; a write-guard
// refusal is a containment halt with the resolver's reason; anything else is an internal failure.
func diffFault(derr error) *fault.Fault {
	if wr, ok := workspace.AsRefusal(derr); ok {
		switch wr.Reason {
		case workspace.ReasonStagedFileMissing:
			return fault.Wrap(fault.Policy, fmt.Sprintf(
				"remediation refused: %q is missing from the isolated copy (%s), and a deletion is never written to the live workspace. No patch was published and nothing was committed.",
				wr.Path, wr.Detail), derr).WithReason(ReasonCopyFileMissing)
		case workspace.ReasonStagedWithheld:
			return fault.Wrap(fault.Policy, fmt.Sprintf(
				"remediation refused: %q is staged in the isolated copy but was withheld from it (%s), so its write was never reviewed. No patch was published and nothing was committed.",
				wr.Path, wr.Rule), derr).WithReason(ReasonCopyFileWithheld)
		}
	}
	if sf := scopeFault(derr); sf != nil {
		return sf
	}
	return fault.Wrap(fault.Internal,
		"the isolated copy could not be diffed against the live workspace, so what a commit would write is not knowable; nothing was committed", derr).
		WithReason(ReasonDiffFailed)
}

// eventVerification records one pass's per-command outcome. Command output stays in
// verification.json to keep event lines small.
func (m *Manager) eventVerification(run *audit.Run, eventType, pass string, results []review.VerificationResult) {
	rows := make([]map[string]any, 0, len(results))
	failed := 0
	for _, r := range results {
		if !r.OK {
			failed++
		}
		rows = append(rows, map[string]any{
			"command": r.Command, "ok": r.OK, "exitCode": r.ExitCode,
			"timedOut": r.TimedOut, "durationMs": r.DurationMs,
		})
	}
	_ = run.Event(m.now(), "info", eventType,
		fmt.Sprintf("%s pass: %d of %d project command(s) passed", pass, len(results)-failed, len(results)),
		map[string]any{"pass": pass, "commands": rows})
}

// readCopyFile returns one file of the isolated copy, read through rootfile like every other read of
// the copy, or "" when it cannot be read (the edit that needs it then fails on its own).
func readCopyFile(copyRoot, rel string) string {
	b, err := rootfile.ReadUnder(copyRoot, rel)
	if err != nil {
		return ""
	}
	return string(b)
}

// readCopyFiles returns the current content of each distinct rel in the copy.
func readCopyFiles(copyRoot string, rels []string) map[string]string {
	out := make(map[string]string, len(rels))
	for _, rel := range rels {
		if _, done := out[rel]; !done {
			out[rel] = readCopyFile(copyRoot, rel)
		}
	}
	return out
}

// byteRange is a half-open span of a file's original bytes.
type byteRange struct{ start, end int }

// anchorRanges returns the spans of original an edit's anchor resolves to: every occurrence for
// occurrence 0 (the edit replaces them all), else the Nth. A prepend (empty anchor) claims no span.
func anchorRanges(original string, e review.Edit) []byteRange {
	if e.Anchor == "" {
		return nil
	}
	var out []byteRange
	n, from := 0, 0
	for {
		i := strings.Index(original[from:], e.Anchor)
		if i < 0 {
			return out
		}
		start := from + i
		n++
		if e.Occurrence <= 0 || n == e.Occurrence {
			out = append(out, byteRange{start, start + len(e.Anchor)})
			if e.Occurrence > 0 {
				return out
			}
		}
		from = start + len(e.Anchor)
	}
}

// anchorsDisturbed returns the first file in which an earlier finding of this window disturbed one of
// these edits' anchors, or "" when none did. Anchors resolve against the copy as earlier findings left
// it, so the occurrence an edit names must still be the original one. That holds when no original
// occurrence of the anchor overlaps a span an earlier finding replaced, so every original occurrence
// survives intact and in order, and the anchor occurs as often as it did, so no new occurrence was
// added. Checking every occurrence, not only the targeted one, matters: an earlier edit can remove
// one occurrence and insert another, which keeps the count and moves the index.
func anchorsDisturbed(copyRoot string, edits []review.Edit, original map[string]string, claimed map[string][]byteRange, touched map[string]bool) string {
	current := map[string]string{}
	for _, e := range edits {
		if e.Anchor == "" || !touched[e.File] {
			continue
		}
		every := e
		every.Occurrence = 0
		for _, r := range anchorRanges(original[e.File], every) {
			for _, c := range claimed[e.File] {
				if r.start < c.end && c.start < r.end {
					return e.File
				}
			}
		}
		cur, ok := current[e.File]
		if !ok {
			cur = readCopyFile(copyRoot, e.File)
			current[e.File] = cur
		}
		if strings.Count(cur, e.Anchor) != strings.Count(original[e.File], e.Anchor) {
			return e.File
		}
	}
	return ""
}

// pinsDiffer returns, sorted, the paths in got whose digest differs from want's or that want does not
// hold at all: a target the cycle could not have shown its reviewers is not one they judged.
func pinsDiffer(got, want map[string]string) []string {
	var out []string
	for rel, pin := range got {
		if w, ok := want[rel]; !ok || w != pin {
			out = append(out, rel)
		}
	}
	sort.Strings(out)
	return out
}

// cycleStartPins digests, from the live tree, every file a review cycle's reviewers can be shown:
// the files the collector admits under the run's containment rules (workspace.PreviewPayloadWith,
// which applies the same rules to the live tree that a run applies to its copy), narrowed to the
// run's scope when one was selected. Hashing is bounded by that set, which is no larger than what
// every reviewer pass reads. A workspace that is a single file is read through its parent, as the copy
// holds it. When the tree cannot be previewed the result is empty rather than nil, so the write
// window treats every target as unpinned and refuses it; the reviewer pass reports the cause.
func cycleStartPins(workspaceRoot string, waivers []string, exclusions workspace.Overrides, scopeFiles map[string]bool) map[string]string {
	p, err := workspace.PreviewPayloadWith(workspaceRoot, waivers, exclusions)
	if err != nil {
		return map[string]string{}
	}
	root := workspaceRoot
	if fi, serr := os.Lstat(workspaceRoot); serr == nil && !fi.IsDir() {
		root = filepath.Dir(workspaceRoot)
	}
	rels := make([]string, 0, len(p.Files))
	for _, f := range p.Files {
		if scopeFiles != nil && !scopeFiles[f.Path] {
			continue
		}
		rels = append(rels, f.Path)
	}
	return BaseHashes(root, rels)
}

// journaledFiles counts the distinct files the journaled hunks touch; one file can carry several.
func journaledFiles(hunks []IntendedHunk) int {
	files := make(map[string]bool, len(hunks))
	for _, h := range hunks {
		files[h.File] = true
	}
	return len(files)
}
