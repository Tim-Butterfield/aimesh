// Package run owns the review-and-remediate sequence: resolve, preflight, contain, invoke the
// reviewers, verify identity, adjudicate, report/patch/apply, and record the audit trail.
package run

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"path"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/Tim-Butterfield/aimesh/internal/audit"
	"github.com/Tim-Butterfield/aimesh/internal/calllabel"
	"github.com/Tim-Butterfield/aimesh/internal/calltimeout"
	"github.com/Tim-Butterfield/aimesh/internal/fault"
	"github.com/Tim-Butterfield/aimesh/internal/identity"
	"github.com/Tim-Butterfield/aimesh/internal/review"
	"github.com/Tim-Butterfield/aimesh/internal/review/access/config"
	"github.com/Tim-Butterfield/aimesh/internal/review/access/rootfile"
	"github.com/Tim-Butterfield/aimesh/internal/review/engine/adjudication"
	"github.com/Tim-Butterfield/aimesh/internal/review/engine/adjudicationprompt"
	"github.com/Tim-Butterfield/aimesh/internal/review/engine/authority"
	"github.com/Tim-Butterfield/aimesh/internal/review/engine/locate"
	"github.com/Tim-Butterfield/aimesh/internal/review/engine/remediationprompt"
	"github.com/Tim-Butterfield/aimesh/internal/review/engine/reviewprompt"
	"github.com/Tim-Butterfield/aimesh/internal/review/schema"
	"github.com/Tim-Butterfield/aimesh/internal/review/utility/doctor"
	"github.com/Tim-Butterfield/aimesh/internal/scope"
	"github.com/Tim-Butterfield/aimesh/internal/termtext"
	"github.com/Tim-Butterfield/aimesh/internal/workspace"
	"github.com/Tim-Butterfield/modelcall"
	"github.com/Tim-Butterfield/modelcall/shell"
)

// Manager orchestrates a review run.
type Manager struct {
	Cfg         config.Config
	Adapters    map[string]modelcall.Adapter
	ArtifactDir string // base for run directories when ArtifactDirFor is unset
	// ArtifactDirFor, when set, chooses the base for run directories per run from that run's workspace.
	// A server that serves many workspaces sets it so each run's record lands beside the workspace it
	// reviewed, never beside wherever the process started.
	ArtifactDirFor func(workspace string) string
	TempBase       string // base for isolated copies ("" = OS temp)
	Now            func() time.Time
	// BuildAdapters, when set, builds the adapter registry at a per-call limit. Adapters is the registry
	// at calltimeout.Default; a run that requests another limit builds its own registry from
	// BuildAdapters, because modelcall's adapters take the limit when they are built, and Adapters is
	// never mutated. When it is unset, every run uses Adapters as they are.
	BuildAdapters func(callTimeout time.Duration) map[string]modelcall.Adapter
	// callTimeout is the per-call limit this manager's Adapters were built with, set by forCall.
	callTimeout time.Duration
}

// forCall returns the manager a run uses: a copy whose registry is built at the requested per-call
// limit (0 means calltimeout.Default). A request outside the limit's bounds is refused as a usage error,
// never clamped; the surfaces refuse it first.
func (m *Manager) forCall(requested time.Duration) (*Manager, error) {
	if requested != 0 {
		if err := calltimeout.Check(requested); err != nil {
			return nil, fault.New(fault.Usage, "per-call time limit "+err.Error()).WithReason(ReasonCallTimeoutInvalid)
		}
	}
	limit := calltimeout.Effective(requested)
	c := *m
	c.callTimeout = limit
	if m.BuildAdapters != nil && limit != calltimeout.Default {
		c.Adapters = m.BuildAdapters(limit)
	}
	return &c, nil
}

// ReasonCallTimeoutInvalid refuses a run whose requested per-call limit is out of bounds.
const ReasonCallTimeoutInvalid = "call_timeout_invalid"

// callLimitAdvice is appended to the failure of a call that ran out the per-call limit: the limit, the
// options that raise it, and the seat's effort.
func callLimitAdvice(limit time.Duration, effort string) string {
	if effort == "" {
		effort = "default"
	}
	return fmt.Sprintf(" (per-call limit %s; %s, or lower this seat's effort, currently %q)", limit, calltimeout.Hint, effort)
}

// Request is one review invocation.
type Request struct {
	Workspace string
	Mode      review.Mode
	Surface   string
	// RunID, when set, names this run's directory. MCP supplies it so the run id it returns at
	// admission also names the on-disk record, which lets `review_remediate {fromRun}` read an evicted
	// run's decision set without disclosing a path. It is server-generated, never caller-supplied, and
	// validated as a single path element (see validateRunID). Empty generates an id from the start time.
	RunID           string
	Profile         string
	AdapterOverride map[review.Role]string // per-lane --set role.adapter=NAME
	ModelOverride   map[review.Role]string // per-lane --set role.model=NAME
	// ReviewerPanel is a blind primary panel composed by the invocation (CLI `--reviewer`, an MCP or
	// ACP call's panel). When present it replaces the profile's panel rather than merging with it. Each
	// seat must name an available adapter, and its model string is passed through verbatim.
	ReviewerPanel []review.SeatSpec
	// ComposedRoles are the single-slot role seats an MCP or ACP call composed. When non-nil the
	// run resolves against those seats and ReviewerPanel alone, never a saved profile — see
	// config.ResolveRequest.ComposedRoles.
	ComposedRoles map[review.Role]review.SeatSpec
	// MaxParallel bounds how many seats invoke their model CLI at once; 0 runs every seat in
	// parallel. It is per invocation because the right value depends on the caller's machine and
	// provider rate limits. It bounds parallelism only: every seat still runs.
	MaxParallel int
	// CallTimeout is the time limit for each single model call of the run; 0 means calltimeout.Default.
	// The run's adapters are built with it, the run records it, and a call that runs it out fails with
	// advice naming the limit and how to raise it.
	CallTimeout time.Duration
	// Authority are the documents this review is judged against, such as requirements and specs.
	// They are context, never targets: they are embedded in prompts and never placed in the
	// containment copy, so no write can reach them. internal/review/engine/authority applies the same
	// rules for every surface.
	Authority []review.AuthorityDoc
	// TrustedRoots are the directories an agent surface's request may read from. When set, every
	// request-supplied path this run reads (today, authority `path` documents) must resolve inside
	// them, so a request can narrow but never widen them. It is empty on the CLI, where the user who
	// typed the path is the consent. It need not contain the workspace, because an agent surface may
	// review a directory it materialized (ACP `inlineWorkspace`) and validates the workspace itself.
	TrustedRoots []string
	// WorkspaceEphemeral marks a workspace this process materialized for the turn and deletes
	// afterwards (ACP `inlineWorkspace`). It is recorded on the decision set so a later fromRun write
	// is refused by name rather than failing on a vanished path.
	WorkspaceEphemeral bool
	// Select, when non-nil, narrows the write set to accepted findings whose host-computed
	// fingerprint it names; nil applies everything the adjudication authorizes, and an empty non-nil
	// slice is a refusal. Surfaces refuse it on a report run. It filters this run's own adjudication:
	// a fingerprint from an earlier run matches only if this run raises the same finding again, and
	// lands in `unmatched` otherwise. Only `review_remediate {fromRun}` replays a stored decision set.
	Select []string
	// VerifyCommands are the project's own build/test commands, supplied by the operator and run on
	// the containment copy; empty runs nothing, and nothing model-authored is ever executed (see
	// verify.go). A write run runs them before and after its edits and reports the delta; a report
	// run runs them only when VerifyBaseline is set. The result never gates anything: it does not
	// invalidate a finding, stop a commit, or change an exit code.
	VerifyCommands []string
	// VerifyTimeout bounds one command (0 means DefaultVerifyTimeout).
	VerifyTimeout time.Duration
	// VerifyBaseline runs the commands once on a report run. A write run ignores it.
	VerifyBaseline bool
	// ProtectedWaivers are the operator's per-path protected-write waivers (scope.ParseWaivers): a
	// workspace root at or under one is admitted although it sits inside agent or IDE configuration
	// such as `.claude` or `.vscode`, and writes at or under one may touch that configuration. No
	// waiver reaches secrets, `.git` or this tool's state directory, and none widens root
	// confinement. It is an operator grant on every surface, never a request parameter, because
	// files such as `.vscode/mcp.json` execute code later.
	ProtectedWaivers []string
	// Scope narrows which files reviewers are shown (explicit paths, a time window, or a
	// version-control baseline); the zero value shows everything. See scope.go.
	Scope Scope
	// scopeFiles is Scope resolved once by RunContext against the live workspace, so every pass sees
	// the same set; nil means no narrowing.
	scopeFiles map[string]bool
	// WorkspaceOverrides are the invocation's workspace include/exclude overrides (CLI `--set
	// workspace.*`, MCP and ACP `workspaceOverrides`). A list it sets, including an empty one, replaces
	// the configured `workspace` list; nil keeps the configuration's.
	WorkspaceOverrides *workspace.Overrides
	// exclusions are the effective, validated overrides RunContext computes once; the prompt, the copy,
	// write-back and scope selection all use them, and a report run records them on its decision set.
	exclusions workspace.Overrides
	// anchors gives the current cycle's findings their location anchors (see engine/locate). The
	// outer-cycle loop sets it, seeded from the previous cycle; runCycle creates empty groups when it
	// is nil.
	anchors *locate.Groups
	// IncludeHostReview adds a report-only host self-review pass whose findings carry
	// source=author_self_review. It is rejected for patch and apply before any model call.
	IncludeHostReview bool
	// Trace is the caller's W3C trace context when the request carried one (a `2026-07-28` `_meta`
	// convention). It is recorded on the run and never interpreted; nil records nothing.
	Trace *review.Trace
	// DryRun resolves the plan, panel, authority documents and static preflight, writes the same
	// resolved-plan.json, config-effective.json and doctor.json, then stops before the first model call
	// and returns RunOutcome.Shape. The stop sits after the last configuration error knowable without
	// spending, so a dry run returns either the shape or the refusal the real run would hit. It is not
	// a mode: Mode still says what the run would do, so a dry run can price an apply.
	DryRun bool
	// VerifyReadiness asks every configured agent to answer a bounded one-token call in a throwaway
	// directory before the first seat is dispatched (see modelcall.DeepProber). Available only
	// proves a binary exists, while login, folder trust and model validity fail at invocation, so this
	// avoids paying for one seat's full prompt before another seat fails. It spends one call per
	// distinct adapter/model/effort, so it is opt-in; a dry run prices it without performing it.
	VerifyReadiness bool
	// OnEvent, if set, receives each audit event as it is logged, so a surface can stream progress.
	// It must not block or panic, and must be safe for concurrent calls: panel seats emit from
	// separate goroutines.
	OnEvent func(audit.EventLine)
}

// ReasonHostSelfReviewModeInvalid refuses includeHostReview on a run that would patch or apply; the
// host self-review is report-only. Every surface refuses with this reason before any model call.
const ReasonHostSelfReviewModeInvalid = "host_self_review_mode_invalid"

func (m *Manager) now() time.Time {
	if m.Now != nil {
		return m.Now()
	}
	return time.Now()
}

// adapterPreflight returns a check that refuses an adapter that is not registered or not available,
// checking each adapter name once. label names the slot in the refusal.
func (m *Manager) adapterPreflight() func(name, label string) error {
	checked := map[string]bool{}
	return func(name, label string) error {
		if checked[name] {
			return nil
		}
		checked[name] = true
		a, ok := m.Adapters[name]
		if !ok {
			return fault.New(fault.Adapter,
				fmt.Sprintf("adapter %q (%s) is not registered", name, label)).
				WithReason("adapter_not_registered")
		}
		if avail, detail := a.Available(); !avail {
			return fault.New(fault.Adapter,
				fmt.Sprintf("adapter %q (%s) is unavailable: %s", name, label, detail)).
				WithHalt("A").WithReason("adapter_unavailable")
		}
		return nil
	}
}

// Run executes the review with a background context (CLI default path).
func (m *Manager) Run(req Request) (review.RunOutcome, error) {
	return m.RunContext(context.Background(), req)
}

// RunContext executes the review. Cancelling ctx halts an in-flight run. On a halt it returns a
// *fault.Fault, and the outcome still carries the run directory and any findings.
func (m *Manager) RunContext(ctx context.Context, req Request) (review.RunOutcome, error) {
	// RunID becomes a directory name, so validate it before anything else runs.
	if rerr := validateRunID(req.RunID); rerr != nil {
		return review.RunOutcome{}, rerr
	}
	// Surfaces check waivers against their roots when parsing them; this check cannot be bypassed, and
	// it canonicalizes the list every later check and the audit record use.
	waivers, werr := ValidateWaivers(req.ProtectedWaivers, nil)
	if werr != nil {
		return review.RunOutcome{}, werr
	}
	req.ProtectedWaivers = waivers
	m, cerr := m.forCall(req.CallTimeout)
	if cerr != nil {
		return review.RunOutcome{}, cerr
	}
	// Record each adapter's availability so resolution skips configured adapters whose binaries
	// are missing.
	available := make(map[string]bool, len(m.Adapters))
	for name, a := range m.Adapters {
		ok, _ := a.Available()
		available[name] = ok
	}
	resolveReq := config.ResolveRequest{
		Profile: req.Profile, Mode: req.Mode, Surface: req.Surface, Available: available,
		AdapterOverride: req.AdapterOverride, ModelOverride: req.ModelOverride,
		ReviewerPanel: req.ReviewerPanel, ComposedRoles: req.ComposedRoles,
	}
	plan, err := m.Cfg.Resolve(resolveReq)
	if err != nil {
		return review.RunOutcome{}, err
	}

	if _, ok := plan.Lanes[review.RoleReviewer]; !ok {
		return review.RunOutcome{}, fault.New(fault.Config, "resolved plan has no reviewer lane").
			WithReason("plan_missing_reviewer_lane")
	}
	// Resolve the blind primary panel before any spend. An unresolvable seat, an out-of-range size or
	// a duplicate identity is a config error; the panel is never trimmed (see config.ResolvePanel).
	seats, perr := m.Cfg.ResolvePanel(resolveReq)
	if perr != nil {
		return review.RunOutcome{}, perr
	}
	// includeHostReview is report-only. Surfaces check the requested mode; this check uses the
	// effective mode, which only resolution knows.
	if req.IncludeHostReview && plan.Mode != review.ModeReport {
		return review.RunOutcome{}, fault.New(fault.Config,
			fmt.Sprintf("includeHostReview is only valid in report mode (effective mode is %q)", plan.Mode)).
			WithReason(ReasonHostSelfReviewModeInvalid)
	}
	// A selection narrows a write, so on an effective report run it would be dropped silently.
	// Surfaces refuse it on the requested mode; this check uses the effective one.
	if req.Select != nil && plan.Mode == review.ModeReport {
		return review.RunOutcome{}, fault.New(fault.Config,
			fmt.Sprintf("select narrows a write and is not valid in report mode (effective mode is %q, requested %q)", plan.Mode, req.Mode)).
			WithReason(ReasonSelectWithoutWrite)
	}
	// Validate authority declarations on the effective mode (inline `content` is report-only).
	// Surfaces run the same check earlier; this one cannot be bypassed.
	if err := authority.Validate(req.Authority, plan.Mode); err != nil {
		return review.RunOutcome{}, err
	}
	// Preflight every lane's adapter, so a missing or unavailable binary fails before any run work.
	preflightAdapter := m.adapterPreflight()
	for _, role := range sortedRoles(plan.Lanes) {
		if aerr := preflightAdapter(plan.Lanes[role].Adapter, fmt.Sprintf("role %q", role)); aerr != nil {
			return review.RunOutcome{}, aerr
		}
	}
	// Preflight every seat's adapter too, so a later seat's missing binary fails before the first
	// seat is paid for.
	for i, s := range seats {
		if aerr := preflightAdapter(s.Adapter, fmt.Sprintf("reviewer seat %d of %d", i+1, len(seats))); aerr != nil {
			return review.RunOutcome{}, aerr
		}
	}

	// The workspace overrides are validated against the workspace once, before any spend, so a mistyped
	// or protected entry refuses for free and every later pass excludes the same paths.
	exclusions, xerr := ValidateWorkspaceOverrides(req.Workspace, m.effectiveWorkspaceOverrides(req))
	if xerr != nil {
		return review.RunOutcome{}, xerr
	}
	req.exclusions = exclusions

	// Resolve scope once, before any spend, so a selector that names nothing or a baseline in a tree
	// without version control refuses for free.
	var scopeSummary *ScopeSummary
	if !req.Scope.Empty() {
		selected, serr := req.Scope.ResolveAt(ctx, req.Workspace, m.now(), req.exclusions)
		if serr != nil {
			return review.RunOutcome{}, serr
		}
		if rerr := refuseScopeNothingShown(req.Workspace, req.ProtectedWaivers, req.exclusions, selected); rerr != nil {
			return review.RunOutcome{}, rerr
		}
		req.scopeFiles = selected
		available, _ := walkRelative(req.Workspace, req.exclusions)
		scopeSummary = summarizeScope(req.Scope, selected, len(available))
	}

	startedAt := m.now()
	// An apply into a tree without version control can only be undone with the run's patches
	// (patches/changes.patch, plus patches/cycle-<n>/changes.patch for each later write window), and
	// that tree's run directory would otherwise default to the OS temp
	// directory. EnsureDurableRunDir gives it a durable state directory; it is a no-op for other
	// trees, and on failure the run keeps its temp-directory artifacts. A dry run writes nothing, and a
	// workspace root admission or confinement would refuse is not written to, so neither creates it.
	artifactDir := m.artifactDirFor(req.Workspace)
	if !req.DryRun && rootAdmissible(req.Workspace, req.ProtectedWaivers) {
		if durable, ok := EnsureDurableRunDir(req.Workspace, string(plan.Mode), artifactDir); ok {
			artifactDir = durable
		}
	}
	run, err := audit.NewRun(artifactDir, req.RunID, startedAt)
	if err != nil {
		return review.RunOutcome{}, fault.Wrap(fault.Internal, "create run dir", err)
	}
	defer run.Finish()
	run.OnEvent = req.OnEvent
	// Trace and the scope disclosure ride the outcome from the start, so a halted run can still be
	// correlated and is not read as covering the whole tree.
	outcome := review.RunOutcome{Mode: plan.Mode, Plan: plan, RunDir: run.Dir, RunID: run.ID, Status: "running", Trace: req.Trace,
		CallTimeoutSeconds: int(m.callTimeout / time.Second)}
	if scopeSummary != nil {
		outcome.Scope = scopeSummary
		_ = run.WriteJSON("scope.json", scopeSummary)
		_ = run.Event(m.now(), "info", "scope_selected", fmt.Sprintf(
			"scope: %d of %d file(s) selected — reviewers see only these, and the result says nothing about the rest",
			scopeSummary.Selected, scopeSummary.Available),
			map[string]any{"selected": scopeSummary.Selected, "available": scopeSummary.Available})
	}

	_ = run.WriteJSON("resolved-plan.json", plan)
	_ = run.WriteJSON("config-effective.json", m.Cfg) // effective config — audit artifacts are JSON by design
	_ = run.Event(startedAt, "info", "run_started", "review run started", map[string]any{"mode": plan.Mode, "workspace": req.Workspace})
	recordWaivers(run, m.now(), req.ProtectedWaivers)
	recordWorkspaceOverrides(run, m.now(), req.exclusions)
	_ = run.Event(m.now(), "info", "resolved_plan", "resolved role→adapter→model", planData(plan))

	// Resolve authority documents before any model call: read each root-scoped path, verify any
	// expectedHash pin, and include each document whole (or its declared ranges). The inclusion manifest is
	// recorded and rides the outcome. When TrustedRoots are set, one resolver built from them governs
	// every request-supplied path.
	var trust *scope.Resolver
	if len(req.TrustedRoots) > 0 {
		t, terr := scope.New(req.TrustedRoots...)
		if terr != nil {
			return m.halt(run, &outcome, startedAt, "",
				fault.Wrap(fault.Config, "resolve trusted roots", terr).
					WithHalt(ScopeHaltClass).WithReason(string(scope.ReasonUnresolvable)))
		}
		trust = t
	}
	auth, aerr := authority.Resolve(authority.Input{Docs: req.Authority, Mode: plan.Mode, Workspace: req.Workspace, Trust: trust})
	if aerr != nil {
		return m.halt(run, &outcome, startedAt, "", aerr)
	}
	if !auth.Empty() {
		outcome.Authority = auth.Manifest()
		_ = run.WriteJSON("authority/inclusion-manifest.json",
			map[string]any{"schemaVersion": 1, "runId": run.ID, "documents": auth.Manifest()})
		_ = run.Event(m.now(), "info", "authority_resolved", "authority/context documents embedded as quoted evidence",
			map[string]any{"documents": auth.SortedNames(), "count": len(auth.All())})
	}

	// Static preflight judges the plan resolved above, so role overrides and composed panels are
	// checked as this run will invoke them.
	_ = run.Event(m.now(), "info", "doctor_started", "static preflight", nil)
	pre := doctor.Run(doctor.Input{
		Config: m.Cfg, Adapters: m.Adapters, ArtifactDir: m.ArtifactDir,
		Workspace: req.Workspace, Profile: req.Profile,
		Resolved: &plan, ResolvedSeats: seats,
	})
	_ = run.WriteJSON("doctor.json", preflightJSON(pre))
	_ = run.Event(m.now(), "info", "doctor_completed", "static preflight complete", map[string]any{"ok": pre.OK})
	if !pre.OK {
		return m.halt(run, &outcome, startedAt, "",
			fault.New(fault.Config, "preflight failed: "+firstFailure(pre)).WithHalt("A").WithReason("preflight_failed"))
	}

	// Outer convergence cycle: applied fingerprints are fed forward so they become already_addressed,
	// and apply mode iterates until no new edits are made or the outer-cycle cap halts the run.
	maxOuter := 1
	if m.Cfg.Review.MaxOuterCycles != nil && *m.Cfg.Review.MaxOuterCycles > 0 {
		maxOuter = *m.Cfg.Review.MaxOuterCycles
	}
	// The dry-run stop: everything above was free and nothing below is. See Request.DryRun.
	if req.DryRun {
		// Workspace admissibility is a free path check, so it runs here; otherwise a dry run could
		// price a root the real run refuses. It honours the protected-path waiver for the same reason.
		if ref := workspace.AdmitRootWith(req.Workspace, req.ProtectedWaivers); ref != nil {
			return m.halt(run, &outcome, startedAt, "",
				fault.Wrap(fault.Containment, "the workspace cannot be reviewed", ref).
					WithHalt(ScopeHaltClass).WithReason(string(ref.Reason)))
		}
		shape, serr := m.shapeOf(req, plan, seats, maxOuter)
		if serr != nil {
			return m.halt(run, &outcome, startedAt, "", serr)
		}
		outcome.Shape = &shape
		outcome.Status = "planned"
		_ = run.WriteJSON("run-shape.json", shape)
		_ = run.WriteJSON("run-state.json", runState(run, outcome, startedAt, m.now()))
		_ = run.Event(m.now(), "info", "run_planned", "dry run: plan resolved, nothing spent",
			map[string]any{"seats": len(shape.Seats), "minModelCalls": shape.MinModelCalls, "maxModelCalls": shape.MaxModelCalls})
		return outcome, nil
	}

	// Readiness probing spends, so it sits just past the dry-run stop (shapeOf prices it). It is the
	// cheapest way to learn an agent cannot work before any full prompt is sent.
	if req.VerifyReadiness {
		if rerr := m.verifyReadiness(ctx, run, probeTargets(plan, seats)); rerr != nil {
			return m.halt(run, &outcome, startedAt, "", rerr)
		}
	}

	ws := workspace.New(m.TempBase)
	// Both halves of the protected-path waiver travel together: root admission without the write
	// waiver would copy a tree nothing may edit.
	ws.ProtectedWaivers = req.ProtectedWaivers
	ws.Exclusions = req.exclusions
	// Root confinement: every live write must land inside the workspace and avoid protected paths.
	// req.Workspace is not canonicalized, so the run record quotes the path as given.
	confine, serr := scope.NewWith(scope.Options{Waivers: req.ProtectedWaivers}, req.Workspace)
	if serr != nil {
		return m.halt(run, &outcome, startedAt, "",
			fault.Wrap(fault.Config, "resolve workspace root", serr).WithHalt("M6").WithReason(string(scope.ReasonUnresolvable)))
	}
	ws.Guard = confine
	addressed := map[string]review.DecisionState{} // fingerprint → state (for Judge)
	addressedDesc := map[string]string{}           // fingerprint → readable line (for prompts)
	// The report-mode verification baseline runs before the cycles, so it describes the tree reviewers
	// are shown. A write run takes its baseline inside the write window instead.
	if plan.Mode == review.ModeReport {
		outcome.Verification = m.reportBaseline(ctx, run, ws, req)
	}
	var last adjudication.Result
	// reportShown holds files shown to the report-only lanes, for citation grounding only.
	reportShown := map[string]bool{}
	// appliedEarlier holds every finding a cycle applied, by fingerprint, so the final result lists
	// what outcome.Applied counts even when a later cycle does not raise it again.
	var appliedEarlier adjudication.Result
	// prevAnchors are the location groups the previous cycle formed (see locate.Groups.Seed).
	var prevAnchors *locate.Groups
	// reviewedPins and reviewedIdentity are the latest cycle's start digests of the files its reviewers
	// could be shown and the root's identity, both taken before any reviewer ran.
	var reviewedPins map[string]string
	var reviewedIdentity WorkspaceIdentity
	// keepCommitted puts the findings earlier cycles committed on a halted outcome, merged with any
	// decisions the halting cycle already recorded, so a halt never reports an applied count with no
	// findings behind it.
	keepCommitted := func() {
		if len(appliedEarlier.Findings) == 0 {
			return
		}
		cur := adjudication.Result{Findings: outcome.Findings, Decisions: outcome.Decisions}
		merged := carryApplied(cur, appliedEarlier)
		outcome.Findings, outcome.Decisions = merged.Findings, merged.Decisions
	}

	for cycle := 1; cycle <= maxOuter; cycle++ {
		callID := fmt.Sprintf("c-%04d", cycle)
		if err := ctx.Err(); err != nil { // cancelled before this cycle
			keepCommitted()
			return m.halt(run, &outcome, startedAt, callID,
				fault.Wrap(fault.Policy, "review cancelled", err).WithHalt("F").WithReason(ReasonRunCancelled))
		}
		// Earlier cycles' applied findings seed this cycle's location groups, with the spans their
		// groups had, so a finding that reports one of those places again gets the identity the
		// addressed map knows.
		anchors := locate.NewGroups()
		for _, f := range appliedEarlier.Findings {
			anchors.Seed(f, prevAnchors)
		}
		req.anchors, prevAnchors = anchors, anchors
		// Each cycle pins the content its reviewers can be shown before any of them runs: a write
		// cycle's window refuses a target that changed while the cycle judged it, and a report run's
		// decision set records the content as reviewed.
		// The reviewed root's identity is captured at the same point; the write path re-verifies it, so
		// accepted edits never land in a different tree swapped in under the same path. It is per cycle
		// because a converging apply legitimately rewrites targets between cycles.
		id, iderr := CaptureWorkspaceIdentity(req.Workspace)
		if iderr != nil {
			keepCommitted()
			return m.halt(run, &outcome, startedAt, callID, fault.Wrap(fault.Config,
				"capture the reviewed workspace root's identity", iderr).
				WithHalt(ScopeHaltClass).WithReason(string(scope.ReasonUnresolvable)))
		}
		reviewedIdentity = id
		reviewedPins = cycleStartPins(req.Workspace, req.ProtectedWaivers, req.exclusions, req.scopeFiles)
		adj, applied, herr := m.runCycle(ctx, run, ws, req, plan, seats, auth, addressed, addressedDesc, reportShown, reviewedIdentity, reviewedPins, callID, cycle, startedAt, &outcome)
		if herr != nil {
			keepCommitted()
			return outcome, herr
		}
		last = adj
		for i, d := range adj.Decisions {
			if d.State == review.StateApplied {
				appliedEarlier.Findings = append(appliedEarlier.Findings, adj.Findings[i])
				appliedEarlier.Decisions = append(appliedEarlier.Decisions, d)
			}
		}
		if plan.Mode == review.ModeReport || plan.Mode == review.ModePatch {
			break // single pass: nothing is committed, so there is nothing to converge
		}
		if applied == 0 {
			break // converged: no new edits this cycle
		}
		if cycle == maxOuter {
			// A one-shot config (cap == 1) intentionally does a single apply pass and
			// succeeds; the cap-halt only signals genuine non-convergence, which needs
			// at least two cycles to demonstrate (apply, then a non-empty re-apply).
			if maxOuter == 1 {
				break
			}
			outcome.Findings, outcome.Decisions = last.Findings, last.Decisions
			keepCommitted()
			return m.halt(run, &outcome, startedAt, callID,
				fault.New(fault.Policy, fmt.Sprintf("outer-cycle cap (%d) reached without convergence", maxOuter)).
					WithReason("outer_cycle_cap_reached"))
		}
	}
	last = carryApplied(last, appliedEarlier)

	// Final self-critique re-checks the host's own dismissals and surfaces overturned ones report-only.
	// A halt here still reports the completed cycles' findings and decisions, committed or not.
	critiqued, scErr := m.finalSelfCritique(ctx, run, ws, req, plan, auth, last, startedAt, &outcome)
	if scErr != nil {
		outcome.Findings, outcome.Decisions = last.Findings, last.Decisions
		return outcome, scErr
	}
	last = critiqued

	// The post-cycle passes run once over the final set, after merges and id renumbering, and write
	// only labels: panel composition (composition.go), the dissent tally (dissent.go) and citation
	// grounding (grounding.go). None drops, downgrades or reorders a finding. Grounding runs after any
	// write, so on an apply run it describes the tree as it now stands.
	if outcome.Composition = composeAgreement(seats, &last); outcome.Composition != nil && outcome.Composition.Independence == IndependenceSharedModel {
		_ = run.Event(m.now(), "warn", "panel_shares_a_model", fmt.Sprintf(
			"this panel's %d seat(s) run %d distinct model(s) (%s): where seats that share a model agree, their errors correlate, so the agreement is worth less than the count suggests. No count was adjusted",
			len(outcome.Composition.Seats), outcome.Composition.DistinctModels, strings.Join(SharedModels(outcome.Composition.Seats), ", ")),
			map[string]any{
				"seats": len(outcome.Composition.Seats), "distinctModels": outcome.Composition.DistinctModels,
				"sharedModels": SharedModels(outcome.Composition.Seats),
			})
	}
	if outcome.Dissent = DissentSummaryFor(&last); outcome.Dissent != nil && outcome.Dissent.Contested > 0 {
		_ = run.Event(m.now(), "info", "panel_dissent", fmt.Sprintf(
			"%d of %d panel finding(s) are contested: fewer of the seats that ran reported them than did not. A silent seat is not a seat that disagreed, and nothing was dropped, downgraded or reordered",
			outcome.Dissent.Contested, outcome.Dissent.Panelled),
			map[string]any{
				"panelled": outcome.Dissent.Panelled, "unanimous": outcome.Dissent.Unanimous,
				"majority": outcome.Dissent.Majority, "contested": outcome.Dissent.Contested,
			})
	}
	// Grounding reads a citation against every file the lane that raised it could have seen, so the
	// report-only lanes count here even though they never widen what may be written.
	shownSet := make(map[string]bool, len(outcome.ShownFiles)+len(reportShown))
	for _, f := range outcome.ShownFiles {
		shownSet[f] = true
	}
	mergeShown(shownSet, reportShown)
	if outcome.Grounding = groundFindings(req.Workspace, &last, shownSet); outcome.Grounding != nil {
		_ = run.Event(m.now(), "info", "citations_grounded", fmt.Sprintf(
			"citation grounding: %d of %d cited finding(s) point at something that exists; %d could not be resolved (%d finding(s) cite no file). Nothing was dropped or downgraded",
			outcome.Grounding.Grounded, outcome.Grounding.Checked, outcome.Grounding.Unresolved, outcome.Grounding.NoCitation),
			map[string]any{
				"checked": outcome.Grounding.Checked, "grounded": outcome.Grounding.Grounded,
				"unresolved": outcome.Grounding.Unresolved, "noCitation": outcome.Grounding.NoCitation,
				"byStatus": outcome.Grounding.ByStatus,
			})
	}

	_ = run.WriteJSON("decisions/host-adjudication.json", hostAdjudications(last))
	outcome.Findings = last.Findings
	// Decisions are index-aligned with Findings, so surface projections use the same adjudication
	// result as run-state and the summary.
	outcome.Decisions = last.Decisions
	outcome.Status = "stable"
	_ = run.WriteJSON("run-state.json", runState(run, outcome, startedAt, m.now()))
	partial, _ := outcome.PartialPanel.(*PartialPanel)
	_ = run.WriteText("review-summary.md", summaryMarkdown(plan, last, req, partial))
	// Record the durable decision set (report runs only) so a later call on any surface can apply
	// the set that was inspected. See decisionset.go.
	m.recordDecisionSet(run, req, plan, outcome, reviewedIdentity, reviewedPins)
	_ = run.Event(m.now(), "info", "run_completed", "review run completed", map[string]any{"status": outcome.Status})
	return outcome, nil
}

// runCycle performs one outer cycle: the blind primary panel (seats in parallel, each with its own
// bounded stabilization loop), host adjudication over the union of seat findings, the optional
// cross_check and verifier lanes, then mode handling. It returns the final adjudication and the
// number of edits applied. Host adjudication starts only after every seat has finished, which keeps
// the panel blind.
//
// reportShown accumulates the files shown to the report-only lanes (verifier, host self-review). It
// feeds citation grounding only; write eligibility stays limited to the panel and cross_check.
//
// identity and cyclePins are the reviewed root's identity and the digests of the files the cycle's
// reviewers can be shown, taken by the caller before any of them runs (see cycleStartPins).
func (m *Manager) runCycle(ctx context.Context, run *audit.Run, ws *workspace.Access, req Request, plan review.RunPlan, seats []review.LaneResolution, auth authority.Set, addressed map[string]review.DecisionState, addressedDesc map[string]string, reportShown map[string]bool, identity WorkspaceIdentity, cyclePins map[string]string, callID string, cycle int, startedAt time.Time, outcome *review.RunOutcome) (adjudication.Result, int, error) {
	maxInner := 1
	if m.Cfg.Review.MaxInnerIterations != nil && *m.Cfg.Review.MaxInnerIterations > 0 {
		maxInner = *m.Cfg.Review.MaxInnerIterations
	}
	// The round budget bounds the whole panel for this cycle, so N seats cannot multiply
	// maxInnerIterations into unbounded spend.
	budget, berr := newPanelBudget(m.Cfg.Review.MaxPanelRounds, maxInner, len(seats))
	if berr != nil {
		_, e := m.halt(run, outcome, startedAt, callID, berr)
		return adjudication.Result{}, 0, e
	}
	// The inner loop applies no edits between passes: later passes are told what was already reported
	// and asked for new issues, and findings are unioned, which raises recall even in report mode.
	// addressedLines are dispositions settled in earlier outer cycles, as readable lines.
	addressedLines := sortedValues(addressedDesc)
	// Every pass of the cycle reads the same tree, so one set of location groups spans its lanes.
	if req.anchors == nil { // the outer-cycle loop normally supplies them, seeded
		req.anchors = locate.NewGroups()
	}

	// shown is the union of files shown to any applyable lane (the panel and cross_check); only
	// those files may be edited.
	shown := map[string]bool{}

	// Optional report-only host self-review: the author_remediator contributes its own findings
	// before the reviewer lanes, under the same containment and identity checks. They are reported
	// and never applied.
	// Its findings are adjudicated (and so anchored) only after the applyable lanes and the verifier,
	// so a report-only finding never shapes the location groups the panel forms.
	var selfReviewAdj adjudication.Result
	var srFindings []review.Finding
	selfReviewed := false
	if req.IncludeHostReview {
		if hostLane, ok := plan.Lanes[review.RoleAuthorRemediator]; ok {
			hAdapter, aerr := m.laneAdapter(hostLane)
			if aerr != nil {
				_, e := m.halt(run, outcome, startedAt, callID+"-selfreview", aerr)
				return adjudication.Result{}, 0, e
			}
			_ = run.Event(m.now(), "info", "author_self_review_started", "host self-review lane", map[string]any{"adapter": hostLane.Adapter, "model": hostLane.Model})
			sr, srShown, herr := m.semanticPass(ctx, run, ws, req, hostLane, hAdapter, review.RoleAuthorRemediator, review.PhaseAuthorReview, auth, addressedLines, nil, nil, callID+"-selfreview", startedAt, outcome)
			if herr != nil {
				return adjudication.Result{}, 0, herr
			}
			mergeShown(reportShown, srShown)
			srFindings, selfReviewed = withSource(sr.Findings, "author_self_review"), true
			_ = run.Event(m.now(), "info", "author_self_review_completed", "host self-review complete (report-only)", map[string]any{"findings": len(sr.Findings)})
		} else {
			_ = run.Event(m.now(), "info", "lane_skipped", "no author_remediator lane configured for self-review", map[string]any{"lane": "author_remediator"})
		}
	}

	// Blind primary panel: every seat runs in parallel, blind to the others.
	panel, perr := m.runPanel(ctx, run, ws, req, seats, auth, addressedLines, callID, cycle, maxInner, budget, startedAt, outcome)
	if perr != nil {
		return adjudication.Result{}, 0, perr
	}
	reviewerFindings := panel.findings
	mergeShown(shown, panel.shown)

	// Host adjudication over the union of seat findings, after every seat has finished.
	finalAdj, herr := m.adjudicate(ctx, run, ws, req, plan, auth, reviewerFindings, addressed, addressedLines, callID+"-host", startedAt, outcome)
	if herr != nil {
		return adjudication.Result{}, 0, herr
	}
	// Host-computed provenance (supporting seats with their identity tiers, agreement, dissent) over the
	// deduplicated set. Identity is recorded here, never used to refuse a finding.
	attachPanelProvenance(&finalAdj, panel)

	// Optional cross_check lane: looks for missed or disputed issues.
	if ccLane, ok := plan.Lanes[review.RoleCrossCheck]; ok {
		ccAdapter, aerr := m.laneAdapter(ccLane)
		if aerr != nil {
			_, e := m.halt(run, outcome, startedAt, callID+"-cc", aerr)
			return adjudication.Result{}, 0, e
		}
		_ = run.Event(m.now(), "info", "cross_check_started", "cross-check lane", map[string]any{"adapter": ccLane.Adapter, "model": ccLane.Model})
		// The cross-check sees the bounded post-adjudication set, not each seat's raw output, so its
		// prompt does not scale with the panel. Truncation is stated in the prompt and recorded.
		ccFindings, ccTruncated := boundedDescriptors(finalAdj.Findings, maxInformedLaneInputs)
		ccDecisions := decisionLines(finalAdj)
		if len(ccDecisions) > maxInformedLaneInputs {
			ccDecisions, ccTruncated = ccDecisions[:maxInformedLaneInputs], true
		}
		if ccTruncated {
			ccFindings = append(ccFindings, truncationCaveat)
			_ = run.Event(m.now(), "warn", "cross_check_input_truncated",
				"the adjudicated set exceeded the cross-check input bound; the prompt states that it is partial",
				map[string]any{"bound": maxInformedLaneInputs, "findings": len(finalAdj.Findings)})
		}
		cc, ccShown, herr := m.semanticPass(ctx, run, ws, req, ccLane, ccAdapter, review.RoleCrossCheck, review.PhaseCrossCheck, auth, addressedLines, ccFindings, ccDecisions, callID+"-cc", startedAt, outcome)
		if herr != nil {
			return adjudication.Result{}, 0, herr
		}
		mergeShown(shown, ccShown)
		ccAdj, herr := m.adjudicate(ctx, run, ws, req, plan, auth, cc.Findings, addressed, addressedLines, callID+"-cc-host", startedAt, outcome)
		if herr != nil {
			return adjudication.Result{}, 0, herr
		}
		finalAdj = mergeAdjResults(finalAdj, ccAdj) // union by fingerprint; disagreements recorded
		_ = run.Event(m.now(), "info", "cross_check_completed", "cross-check complete", map[string]any{"findings": len(cc.Findings)})
	} else {
		_ = run.Event(m.now(), "info", "lane_skipped", "no cross_check lane configured", map[string]any{"lane": "cross_check"})
	}

	// Optional verifier lane: an independent report-only final check, not gated on cross_check. Its
	// findings are never applied, so an apply run cannot loop on them; regressions from applied edits
	// are caught by the next outer cycle.
	var verifierAdj adjudication.Result
	if vLane, ok := plan.Lanes[review.RoleVerifier]; ok {
		vAdapter, aerr := m.laneAdapter(vLane)
		if aerr != nil {
			_, e := m.halt(run, outcome, startedAt, callID+"-verify", aerr)
			return adjudication.Result{}, 0, e
		}
		_ = run.Event(m.now(), "info", "verifier_started", "verifier lane", map[string]any{"adapter": vLane.Adapter, "model": vLane.Model})
		// The verifier gets the same bounded post-adjudication view as the cross-check.
		vFindings, vTruncated := boundedDescriptors(finalAdj.Findings, maxInformedLaneInputs)
		vDecisions := decisionLines(finalAdj)
		if len(vDecisions) > maxInformedLaneInputs {
			vDecisions, vTruncated = vDecisions[:maxInformedLaneInputs], true
		}
		if vTruncated {
			vFindings = append(vFindings, truncationCaveat)
			_ = run.Event(m.now(), "warn", "verifier_input_truncated",
				"the adjudicated set exceeded the verifier input bound; the prompt states that it is partial",
				map[string]any{"bound": maxInformedLaneInputs, "findings": len(finalAdj.Findings)})
		}
		vres, vShown, herr := m.semanticPass(ctx, run, ws, req, vLane, vAdapter, review.RoleVerifier, review.PhaseVerify, auth, addressedLines, vFindings, vDecisions, callID+"-verify", startedAt, outcome)
		if herr != nil {
			return adjudication.Result{}, 0, herr
		}
		mergeShown(reportShown, vShown)
		verifierAdj, herr = m.adjudicate(ctx, run, ws, req, plan, auth, vres.Findings, addressed, addressedLines, callID+"-verify-host", startedAt, outcome)
		if herr != nil {
			return adjudication.Result{}, 0, herr
		}
		_ = run.Event(m.now(), "info", "verifier_completed", "verifier complete (report-only)", map[string]any{"findings": len(vres.Findings)})
	} else {
		_ = run.Event(m.now(), "info", "lane_skipped", "no verifier lane configured", map[string]any{"lane": "verifier"})
	}

	if selfReviewed {
		var herr error
		selfReviewAdj, herr = m.adjudicate(ctx, run, ws, req, plan, auth, srFindings, addressed, addressedLines, callID+"-selfreview-host", startedAt, outcome)
		if herr != nil {
			return adjudication.Result{}, 0, herr
		}
	}

	// Mode handling over reviewer and cross_check decisions; only the host writes.
	applied, markerOnly, merr := m.handleMode(ctx, run, req, plan, auth, &finalAdj, shown, identity, cyclePins, cycle, outcome)
	if merr != nil {
		// The write path may have committed before it failed (a receipt that could not be persisted),
		// so the halted outcome carries this cycle's decisions as handleMode finalized them.
		outcome.Findings, outcome.Decisions = finalAdj.Findings, finalAdj.Decisions
		outcome.ShownFiles = sortedSet(shown)
		_, e := m.halt(run, outcome, startedAt, callID, merr)
		return adjudication.Result{}, 0, e
	}
	// Feed applied fixes and rejections forward as settled context for the next outer cycle, so a
	// rejected finding does not crowd out new ones. Rejections go only into the prompt lines, never
	// the addressed map the Judge reads, so a reviewer that re-raises one gets a fresh adjudication.
	// A finding whose write was only the review marker is settled too, so the run does not mark it
	// again, but it is described as marked, not fixed.
	for i, d := range finalAdj.Decisions {
		fp := schema.Fingerprint(finalAdj.Findings[i])
		switch d.State {
		case review.StateApplied:
			addressed[fp] = review.StateApplied
			addressedDesc[fp] = "applied (fixed): " + findingDesc(finalAdj.Findings[i])
			if markerOnly[finalAdj.Findings[i].ID] {
				addressedDesc[fp] = "marked for follow-up (a review marker was inserted; NOT fixed): " + findingDesc(finalAdj.Findings[i])
			}
		case review.StateInvalid, review.StateReportedInvalid:
			// prompt context only; see above
			if _, isApplied := addressed[fp]; !isApplied {
				addressedDesc[fp] = "rejected as invalid: " + findingDesc(finalAdj.Findings[i]) + reasonSuffix(d.Reasoning)
			}
		}
	}

	// Verifier and host self-review findings are appended report-only after handleMode, then every
	// id is renumbered so lane-supplied ids cannot collide.
	finalAdj = appendReportOnly(finalAdj, verifierAdj)
	finalAdj = renumberIDs(appendReportOnly(finalAdj, selfReviewAdj))
	// Re-run the idempotent write-path marking so the findings appended above are marked too.
	markApplyRefusals(auth, &finalAdj, shown)
	// A later fromRun remediation gates on the files this run showed, not on what is on disk then.
	outcome.ShownFiles = sortedSet(shown)
	return finalAdj, applied, nil
}

// markApplyRefusals marks every decision whose finding cannot be traced to the workspace copy as not
// applyable, with a machine reason. It runs in every mode, so a report run already tells a caller
// which findings an apply would refuse. It is inert when no authority was declared.
func markApplyRefusals(auth authority.Set, adj *adjudication.Result, shown map[string]bool) {
	if auth.Empty() {
		return
	}
	for i := range adj.Decisions {
		if adj.Decisions[i].ApplyRefusalReason != "" {
			continue // already marked (idempotent)
		}
		if reason := auth.ApplyRefusal(adj.Findings[i].File, shown); reason != "" {
			no := false
			adj.Decisions[i].Applyable, adj.Decisions[i].ApplyRefusalReason = &no, reason
		}
	}
}

// laneAdapter returns the registered adapter for a resolved lane; preflight has already checked
// availability.
func (m *Manager) laneAdapter(lane review.LaneResolution) (modelcall.Adapter, error) {
	a, ok := m.Adapters[lane.Adapter]
	if !ok {
		return nil, fault.New(fault.Adapter, fmt.Sprintf("adapter %q is not registered", lane.Adapter)).
			WithHalt("A").WithReason("adapter_not_registered")
	}
	return a, nil
}

func mergeShown(dst, src map[string]bool) {
	for k := range src {
		dst[k] = true
	}
}

// maxInformedLaneInputs bounds how many adjudicated findings or decisions an informed lane
// (cross_check, verifier) is shown, so its prompt does not grow with the panel.
const maxInformedLaneInputs = 200

// truncationCaveat is appended to an informed lane's context when the adjudicated set was bounded,
// so the model knows its view is partial.
const truncationCaveat = "(NOTE: this list was TRUNCATED to the input bound — it is a PARTIAL view of the adjudicated set; do not treat an absence here as evidence that nothing was reported.)"

// boundedDescriptors renders findings as context lines, capped at limit, reporting whether the
// cap dropped anything.
func boundedDescriptors(fs []review.Finding, limit int) ([]string, bool) {
	all := descriptors(fs)
	if len(all) <= limit {
		return all, false
	}
	return all[:limit], true
}

func descriptors(fs []review.Finding) []string {
	seen := map[string]bool{}
	var out []string
	for _, f := range fs {
		d := findingDesc(f)
		if !seen[d] {
			seen[d] = true
			out = append(out, d)
		}
	}
	return out
}

// decisionLines renders host decisions as readable context lines for a later lane.
func decisionLines(adj adjudication.Result) []string {
	out := make([]string, 0, len(adj.Decisions))
	for i, d := range adj.Decisions {
		verdict := "invalid"
		if d.Valid {
			verdict = "valid"
		}
		line := verdict + " (" + string(d.State) + "): " + findingDesc(adj.Findings[i])
		if d.Reasoning != "" {
			line += " — " + d.Reasoning
		}
		out = append(out, line)
	}
	sort.Strings(out)
	return out
}

// mergeAdjResults unions add into base by fingerprint. A finding new to base is appended with its
// decision. A finding base already decided is kept; if add agrees on validity, add's finding is
// carried into it (adjudication.CarryMerged), so a different problem at the same place still reaches
// the remediator; if add disagrees, a report-only disagreement finding is appended instead.
func mergeAdjResults(base, add adjudication.Result) adjudication.Result {
	idx := fingerprintIndex(base.Findings)
	for j := range add.Findings {
		fp := schema.Fingerprint(add.Findings[j])
		if i, ok := idx[fp]; ok {
			if add.Decisions[j].Valid == base.Decisions[i].Valid {
				if base.Findings[i].Kind == review.KindPass && add.Findings[j].Kind != review.KindPass {
					// A defect at a place an earlier lane only passed takes the place, with its decision.
					kept := adjudication.CarryMerged(add.Findings[j], base.Findings[i])
					kept.ID = base.Findings[i].ID
					d := add.Decisions[j]
					d.FindingID = kept.ID
					base.Findings[i], base.Decisions[i] = kept, d
					continue
				}
				base.Findings[i] = adjudication.CarryMerged(base.Findings[i], add.Findings[j])
				// The place keeps the most severe report, as within a lane.
				if adjudication.MoreSevere(add.Findings[j].Severity, base.Findings[i].Severity) {
					base.Findings[i].Severity = add.Findings[j].Severity
				}
				if adjudication.MoreSevere(add.Decisions[j].SeverityAdjusted, base.Decisions[i].SeverityAdjusted) {
					base.Decisions[i].SeverityAdjusted = add.Decisions[j].SeverityAdjusted
				}
			} else {
				f := add.Findings[j]
				f.Kind = review.Kind("inconsistency")
				f.Title = "cross-lane disagreement: " + f.Title
				f.Source = "evidence"
				base.Findings = append(base.Findings, f)
				base.Decisions = append(base.Decisions, review.Decision{
					FindingID: f.ID, Valid: false, State: review.StateReportedInvalid,
					Reasoning: "a later lane disagreed with the host's earlier decision on this finding",
				})
			}
			continue
		}
		base.Findings = append(base.Findings, add.Findings[j])
		base.Decisions = append(base.Decisions, add.Decisions[j])
		idx[fp] = len(base.Findings) - 1
	}
	return base
}

// runVerification combines a write window's verification into the run's. The run is measured from the
// first window's baseline to the latest window's after-pass, so a later window, whose baseline already
// carries an earlier window's edits, cannot hide a break that earlier window made. Each window's own
// report stays in its artifact directory.
func runVerification(run, window *review.VerificationReport) *review.VerificationReport {
	if run == nil || len(run.Before) == 0 {
		return window
	}
	return newVerificationReport(window.Root, window.Commands, run.Before, window.After)
}

// fingerprintIndex maps each fingerprint to its first finding. A disagreement record shares the
// fingerprint of the decision it disputes and is appended after it, so the first finding is always the
// decision itself.
func fingerprintIndex(fs []review.Finding) map[string]int {
	idx := make(map[string]int, len(fs))
	for i := range fs {
		fp := schema.Fingerprint(fs[i])
		if _, ok := idx[fp]; !ok {
			idx[fp] = i
		}
	}
	return idx
}

// withSource returns a copy of fs with each finding's Source set to src.
func withSource(fs []review.Finding, src string) []review.Finding {
	out := make([]review.Finding, len(fs))
	for i, f := range fs {
		f.Source = src
		out[i] = f
	}
	return out
}

// markReportOnly marks a decision as never applyable because a report-only pass produced it. The
// flag rides the decision into the persisted decision set, so AcceptedForApply refuses it on a later
// fromRun write as well as in this run.
func markReportOnly(d *review.Decision) {
	no := false
	d.Applyable, d.ApplyRefusalReason = &no, review.ApplyRefusalReportOnlyLane
}

// appendReportOnly appends add's findings to base as reported_valid or reported_invalid, states
// Actionable never applies, and marks each one not applyable (report_only_lane), so no later write
// can apply it either. A finding that re-raises a decided fingerprint with a different verdict is
// recorded as a report-only disagreement rather than dropped. One that agrees is listed in the
// decided finding's AlsoReported, marked report-only, and its detail is not carried, so a report-only
// pass never adds to what a remediator is asked to fix.
func appendReportOnly(base, add adjudication.Result) adjudication.Result {
	idx := fingerprintIndex(base.Findings)
	for j := range add.Findings {
		fp := schema.Fingerprint(add.Findings[j])
		if i, ok := idx[fp]; ok {
			if add.Decisions[j].Valid == base.Decisions[i].Valid {
				// The report-only finding's own title and the titles it had itself merged.
				titles := append([]string{add.Findings[j].Title}, add.Findings[j].AlsoReported...)
				for _, t := range titles {
					t = strings.TrimSpace(t)
					listed := strings.EqualFold(t, strings.TrimSpace(base.Findings[i].Title)) ||
						slices.ContainsFunc(base.Findings[i].AlsoReported, func(a string) bool { return strings.EqualFold(a, t) })
					if t != "" && !listed {
						base.Findings[i] = adjudication.ListAlsoReported(base.Findings[i], "(report-only) "+t)
					}
				}
			} else {
				f := add.Findings[j]
				f.Kind = review.Kind("inconsistency")
				f.Title = "verifier disagreement: " + f.Title
				f.Source = "evidence"
				base.Findings = append(base.Findings, f)
				dis := review.Decision{
					FindingID: f.ID, Valid: false, State: review.StateReportedInvalid,
					Reasoning: "the verifier disagreed with the host's earlier decision on this finding",
				}
				markReportOnly(&dis)
				base.Decisions = append(base.Decisions, dis)
			}
			continue
		}
		d := add.Decisions[j]
		if d.Valid {
			d.State = review.StateReportedValid
		} else {
			d.State = review.StateReportedInvalid
		}
		markReportOnly(&d)
		base.Findings = append(base.Findings, add.Findings[j])
		base.Decisions = append(base.Decisions, d)
		idx[fp] = len(base.Findings) - 1
	}
	return base
}

// carryApplied merges findings applied in earlier outer cycles into the final result by fingerprint,
// so the listed findings agree with the applied count. A finding the final cycle raised again (and
// Judge therefore marked already_addressed) is recorded as applied; one it did not raise is appended
// with the decision from the cycle that applied it.
func carryApplied(last, applied adjudication.Result) adjudication.Result {
	if len(applied.Findings) == 0 {
		return last
	}
	idx := fingerprintIndex(last.Findings)
	for j := range applied.Findings {
		fp := schema.Fingerprint(applied.Findings[j])
		if i, ok := idx[fp]; ok {
			// The earlier finding may have carried other findings merged at this place; keep them listed.
			last.Findings[i] = adjudication.CarryMerged(last.Findings[i], applied.Findings[j])
			if last.Decisions[i].State == review.StateAlreadyAddr {
				last.Decisions[i].State = review.StateApplied
				last.Decisions[i].Reasoning = applied.Decisions[j].Reasoning
				// What was written (a fix or only a marker) is the earlier cycle's.
				last.Decisions[i].Remediation = applied.Decisions[j].Remediation
			}
			continue
		}
		last.Findings = append(last.Findings, applied.Findings[j])
		last.Decisions = append(last.Decisions, applied.Decisions[j])
		idx[fp] = len(last.Findings) - 1
	}
	return renumberIDs(last)
}

// renumberIDs assigns final ids f1..fN to every finding and its decision, so ids repeated across
// lanes cannot collide. The fingerprint, not the id, is the stable identity.
func renumberIDs(adj adjudication.Result) adjudication.Result {
	for i := range adj.Findings {
		id := fmt.Sprintf("f%d", i+1)
		adj.Findings[i].ID = id
		if i < len(adj.Decisions) {
			adj.Decisions[i].FindingID = id
		}
	}
	return adj
}

func findingDesc(f review.Finding) string {
	loc := f.File
	if f.Location != "" {
		loc = f.File + ":" + f.Location
	}
	if loc == "" {
		return f.Title
	}
	return f.Title + " (" + loc + ")"
}

// reasonSuffix renders a host's rejection reasoning as a short single-line suffix, so a reviewer can
// judge whether to disagree. Empty reasoning yields no suffix.
func reasonSuffix(reasoning string) string {
	r := strings.TrimSpace(strings.ReplaceAll(reasoning, "\n", " "))
	if r == "" {
		return ""
	}
	if len(r) > 200 {
		r = r[:200] + "…"
	}
	return " — reason: " + r
}

func sortedValues(m map[string]string) []string {
	out := make([]string, 0, len(m))
	for _, v := range m {
		out = append(out, v)
	}
	sort.Strings(out)
	return out
}

// passOutcome is one semantic pass's result. Shared-state side effects (the identity caveat, the
// lane failure and the halt fault) are returned rather than applied, so the same pass can run in a
// panel seat goroutine or a single-threaded lane.
type passOutcome struct {
	result schema.ReviewerResult
	shown  map[string]bool
	caveat *review.IdentityCaveat
	// identity is the accepted attempt's identity tier (verified, self_reported or unknown).
	identity string
	// withheld lists files a containment rule kept out of this pass's reviewed set, including on
	// halt paths.
	withheld []review.WithheldFile
	failure  *review.LaneFailure
	err      error
}

// semanticPass runs runSemanticPass for a single-slot lane (cross_check, verifier or host
// self-review) and commits its side effects to the outcome, halting the run on failure. The panel
// calls runSemanticPass directly and commits in seat order.
func (m *Manager) semanticPass(ctx context.Context, run *audit.Run, ws *workspace.Access, req Request, reviewerLane review.LaneResolution, adapter modelcall.Adapter, role review.Role, phase review.Phase, auth authority.Set, addressedLines, reported, decisions []string, callID string, startedAt time.Time, outcome *review.RunOutcome) (schema.ReviewerResult, map[string]bool, error) {
	po := m.runSemanticPass(ctx, run, ws, req, reviewerLane, adapter, role, phase, auth, addressedLines, reported, decisions, callID)
	if po.failure != nil {
		outcome.Failure = po.failure
	}
	// Commit withheld files before the halt branch, so a halted run still records them.
	outcome.Withheld = appendWithheld(outcome.Withheld, po.withheld...)
	if po.err != nil {
		_, e := m.halt(run, outcome, startedAt, callID, po.err)
		return schema.ReviewerResult{}, nil, e
	}
	if po.caveat != nil {
		outcome.IdentityCaveats = appendIdentityCaveat(outcome.IdentityCaveats, *po.caveat)
	}
	return po.result, po.shown, nil
}

// runSemanticPass runs one analysis call for a review lane or panel seat, with one corrective schema
// retry, and returns the parsed result and the files shown. A non-retriable failure or a final schema
// failure is returned as a halt fault. It writes only its own call directory, never the run-level
// halt record or the outcome, so seats can run it concurrently. The lane never writes to the workspace.
func (m *Manager) runSemanticPass(ctx context.Context, run *audit.Run, ws *workspace.Access, req Request, reviewerLane review.LaneResolution, adapter modelcall.Adapter, role review.Role, phase review.Phase, auth authority.Set, addressedLines, reported, decisions []string, callID string) passOutcome {
	callDir := run.CallDir(callID)
	status := review.CallStatus{
		SchemaVersion: 1, CallID: callID, RunID: run.ID, Role: role,
		Phase: phase, Adapter: reviewerLane.Adapter,
		RequestedModel: string(reviewerLane.ModelArg),
	}
	const maxAttempts = callAttempts // one corrective retry on a schema-parse failure (only)
	var rr schema.ReviewerResult
	var lastParseErr error
	parsed := false
	shown := map[string]bool{}
	// pendingCaveat is the latest attempt's identity caveat; it is returned only once that attempt
	// parses, so a malformed attempt followed by a verified retry leaves no stale caveat.
	var pendingCaveat *review.IdentityCaveat
	// withheld accumulates every attempt's containment caveats, deduplicated.
	var withheld []review.WithheldFile
	var lastCopy *workspace.Handle
	defer func() { ws.Cleanup(lastCopy) }()

	for attempt := 1; attempt <= maxAttempts && !parsed; attempt++ {
		attDir := callDir
		if attempt > 1 {
			attDir = filepath.Join(callDir, fmt.Sprintf("retry-%d", attempt-1))
		}
		copyH, err := ws.Copy(req.Workspace, true, "review")
		if err != nil {
			return passOutcome{withheld: withheld, err: fault.Wrap(fault.Config, "provide isolated copy", err).WithReason("containment_copy_failed")}
		}
		lastCopy = copyH
		_ = run.Event(m.now(), "info", "containment_copy_created", "isolated reviewer copy created", map[string]any{"root": copyH.Root, "attempt": attempt})
		// Files the copy withheld (for example, hardlinked files).
		wh := withheldFrom(stageCopy, copyH.Caveats)

		snippets, snipCaveats, cerr := workspace.CollectSnippetsWithCaveats(copyH.Root, copyH.Exclusions())
		if cerr != nil {
			// A containment refusal while assembling the prompt halts, so it is recorded rather
			// than looking like an empty workspace.
			m.eventWithheld(run, wh)
			return passOutcome{withheld: appendWithheld(withheld, wh...), err: collectFault(cerr)}
		}
		// Files the collector withheld. Both lists are returned for the caller to commit, because
		// this may run in a panel seat goroutine.
		wh = appendWithheld(wh, withheldFrom(stageSnippets, snipCaveats)...)
		m.eventWithheld(run, wh)
		withheld = appendWithheld(withheld, wh...)
		snippets = scopedSnippets(snippets, req.scopeFiles)
		shown = make(map[string]bool, len(snippets))
		files := make([]reviewprompt.FileSnippet, len(snippets))
		for i, s := range snippets {
			files[i] = reviewprompt.FileSnippet{Path: s.Path, Content: s.Content}
			shown[s.Path] = true
			// A location given as a name resolves against the text the model was shown.
			req.anchors.AddContent(s.Path, s.Content)
		}
		// Analysis lanes see all authority; only host adjudication applies the provenance split.
		pin := reviewprompt.Input{Role: role, Phase: phase, Files: files, Addressed: addressedLines, Reported: reported, Decisions: decisions, RequestSelfReportIdentity: wantsSelfReport(adapter), Authority: auth.ReviewerBlock()}
		if attempt > 1 {
			pin.Corrective = true
			if lastParseErr != nil {
				pin.ParserError = lastParseErr.Error()
			}
		}
		prompt := reviewprompt.Render(pin)
		// The lane's CLI runs in the isolated copy, because agentic CLIs read relative paths from
		// their working directory. See docs/security.md for what this does not stop.
		call := identity.Call(adapter.Name(), string(reviewerLane.ModelArg), reviewerLane.Effort, copyH.Root, prompt)
		_ = run.WriteText(filepath.Join(attDir, "prompt.md"), prompt+"\n")
		_ = run.Event(m.now(), "info", "adapter_call_started", "invoking "+string(role), map[string]any{"adapter": reviewerLane.Adapter, "model": reviewerLane.Model, "phase": string(phase), "attempt": attempt})

		began := time.Now()
		res, invErr := modelcall.Invoke(calllabel.With(ctx, string(role), string(phase)), adapter, call)
		elapsed := time.Since(began)
		_ = run.WriteText(filepath.Join(attDir, "stdout.txt"), string(res.Stdout)) // raw, always preserved
		_ = run.WriteText(filepath.Join(attDir, "stderr.txt"), string(res.Stderr))
		// body is the unwrapped envelope payload when the adapter provides one, else raw stdout.
		body := res.Stdout
		if len(res.Payload) > 0 {
			body = res.Payload
		}
		if len(body) > 0 {
			_ = run.WriteText(filepath.Join(attDir, "reviewer-result.json"), string(body))
		}
		status.Attempts, status.ActualModel, status.ExitCode, status.CompletedAt = attempt, res.Identity.Served(), res.ExitCode, m.now().UTC()

		pc, lf, e, ok := m.classifyAndVerify(ctx, run, ws, copyH, reviewerLane, call, res, prompt, invErr, elapsed, callID, callDir, attDir, &status)
		if !ok {
			return passOutcome{withheld: withheld, failure: lf, err: e}
		}
		pendingCaveat = pc

		normalized, changed, nerr := schema.NormalizeReviewerOutput(body)
		status.OutputNormalized = changed
		var perr error
		if nerr != nil {
			perr = nerr
		} else {
			if changed {
				_ = run.WriteText(filepath.Join(attDir, "reviewer-result.normalized.json"), string(normalized))
			}
			rr, perr = schema.ParseReviewerResult(normalized)
		}
		if perr == nil {
			parsed = true
			break
		}
		lastParseErr = perr
		if attempt < maxAttempts {
			_ = run.Event(m.now(), "warn", "reviewer_result_invalid", "schema parse failed; retrying once with a corrective prompt", map[string]any{"attempt": attempt, "error": perr.Error()})
			continue
		}
		cls := review.HaltClass("G")
		status.HaltClass, status.ReasonCode = &cls, "reviewer_result_unparseable"
		_ = run.WriteJSON(filepath.Join(callDir, "call-status.json"), status)
		return passOutcome{withheld: withheld, err: fault.Wrap(fault.Internal, "reviewer result invalid", perr).
			WithHalt("G").WithReason(status.ReasonCode)}
	}

	// call-status attributes the call to this lane, so an echoed role or phase that does not match
	// is only a warning.
	if rr.Role != string(role) || rr.Phase != string(phase) {
		_ = run.Event(m.now(), "warn", "lane_output_role_mismatch", "lane output did not echo the requested role/phase (call-status is authoritative)",
			map[string]any{"requestedRole": string(role), "requestedPhase": string(phase), "gotRole": rr.Role, "gotPhase": rr.Phase})
	}
	status.Verdict, status.Summary, status.Findings = review.Verdict(rr.Verdict), rr.Summary, rr.Findings
	_ = run.WriteJSON(filepath.Join(callDir, "call-status.json"), status)
	_ = run.Event(m.now(), "info", "reviewer_result_parsed", "parsed reviewer result", map[string]any{"role": string(role), "phase": string(phase), "findings": len(rr.Findings), "attempts": status.Attempts})
	// The accepted attempt parsed, so its caveat and identity tier are returned for the caller to commit.
	return passOutcome{result: rr, shown: shown, caveat: pendingCaveat, identity: status.VerificationStatus, withheld: withheld}
}

// wantsSelfReport reports whether an adapter's only identity evidence is a self-report — its built-in
// recipe declares modelcall.EvidenceSelfReport — the only case in which prompts ask for the inline
// identity wrapper.
func wantsSelfReport(a modelcall.Adapter) bool {
	r, ok := shell.Recipes()[a.Name()]
	return ok && r.Evidence == modelcall.EvidenceSelfReport
}

// appendIdentityCaveat appends c unless an identical caveat is already present.
func appendIdentityCaveat(caveats []review.IdentityCaveat, c review.IdentityCaveat) []review.IdentityCaveat {
	if slices.Contains(caveats, c) {
		return caveats
	}
	return append(caveats, c)
}

// adjudicate turns reviewer findings into decisions, deterministically or through a model-backed
// host-adjudication call when the author_remediator lane uses a non-fake adapter and findings remain.
func (m *Manager) adjudicate(ctx context.Context, run *audit.Run, ws *workspace.Access, req Request, plan review.RunPlan, auth authority.Set, findings []review.Finding, addressed map[string]review.DecisionState, addressedLines []string, hostCallID string, startedAt time.Time, outcome *review.RunOutcome) (adjudication.Result, error) {
	// Anchor the findings no earlier step anchored (a lane outside the panel, an evidence hook), so
	// one overlapping the panel's findings shares their identity.
	req.anchors.AssignAll(findings)
	base := adjudication.Judge(findings, addressed)
	hostLane, hasHost := plan.Lanes[review.RoleAuthorRemediator]

	// Only findings not already terminal (already_addressed or skipped) go to the host, each with a
	// unique id. Terminal states are preserved, so outer convergence holds.
	var live []review.Finding
	liveIdxByID := map[string]int{}
	for i := range base.Decisions {
		if st := base.Decisions[i].State; st == review.StateAlreadyAddr || st == review.StateSkipped {
			continue
		}
		id := fmt.Sprintf("f%d", i+1)
		f := base.Findings[i]
		f.ID = id
		live = append(live, f)
		liveIdxByID[id] = i
	}

	if !hasHost || hostLane.Adapter == "fake" || len(live) == 0 {
		_ = run.Event(m.now(), "info", "host_adjudication_completed", "deterministic adjudication", map[string]any{"decisions": len(base.Decisions)})
		return base, nil
	}
	hostAdapter, ok := m.Adapters[hostLane.Adapter]
	if !ok {
		return adjudication.Result{}, fault.New(fault.Adapter,
			fmt.Sprintf("host adapter %q is not registered", hostLane.Adapter)).
			WithHalt("A").WithReason("adapter_not_registered")
	}
	hr, herr := m.hostAdjudicationCall(ctx, run, ws, req, plan, hostLane, hostAdapter, auth, live, addressedLines, hostCallID, review.PhaseAdjudicate, false, startedAt, outcome)
	if herr != nil {
		return adjudication.Result{}, herr
	}
	for _, a := range hr.Adjudications {
		i, ok := liveIdxByID[a.FindingID]
		if !ok {
			continue
		}
		// State, not validity, drives Actionable, so a deferred or withheld verdict is never
		// applied even when valid.
		base.Decisions[i].Valid = a.Validity == "valid"
		st, overridden := hostDecisionState(base.Decisions[i].Valid, a.DecisionState)
		base.Decisions[i].State = st
		if overridden {
			_ = run.Event(m.now(), "warn", "host_decision_state_overridden",
				"the host adjudicator named a state only the host's own bookkeeping establishes; the host's verdict stands and the state is set by the run",
				map[string]any{"finding": a.FindingID, "validity": a.Validity, "host": string(a.DecisionState), "recorded": string(st)})
		}
		// The host may lower a reviewer's severity, never raise it. An unrecognized severity ranks 0
		// and is ignored rather than read as a lowering.
		if a.SeverityAdjusted != "" {
			if r := severityRank(a.SeverityAdjusted); r > 0 && r <= severityRank(base.Findings[i].Severity) {
				base.Decisions[i].SeverityAdjusted = a.SeverityAdjusted
			} else if r == 0 {
				_ = run.Event(m.now(), "warn", "host_severity_unrecognized_ignored",
					"the host adjudicator returned a severity this run does not recognize; the reviewer's severity stands",
					map[string]any{"finding": a.FindingID, "reviewer": base.Findings[i].Severity, "host": a.SeverityAdjusted})
			} else {
				_ = run.Event(m.now(), "warn", "host_severity_raise_ignored",
					"the host adjudicator tried to raise a finding's severity; the reviewer's severity stands",
					map[string]any{"finding": a.FindingID, "reviewer": base.Findings[i].Severity, "host": a.SeverityAdjusted})
			}
		}
		base.Decisions[i].Reasoning = a.Reasoning
	}
	_ = run.Event(m.now(), "info", "host_adjudication_completed", "model-backed host adjudication", map[string]any{"decisions": len(base.Decisions)})
	return base, nil
}

// hostSettableStates are the states a host model may choose for a finding it judged valid: each one
// withholds or defers a write. `applied` and `skipped` are facts only the write path establishes, and
// `already_addressed` only the run's own record of earlier cycles (Judge), so a host may not name them.
// The invalid states contradict a valid verdict, so hostDecisionState replaces them.
var hostSettableStates = map[review.DecisionState]bool{
	review.StateReportedValid:    true,
	review.StateUpstreamConflict: true,
	review.StateWithheldClassE:   true,
}

// hostDecisionState reconciles the state a host model returned with its own validity verdict, and
// reports whether it replaced the model's state. A finding the model judged invalid is invalid whatever
// state it named. A valid finding keeps a host-settable state. A valid finding given an invalid state
// is a contradiction resolved toward no write: it becomes reported_valid, so the verdict stands and the
// write the state withheld stays withheld. Any other state is replaced by the empty provisional state,
// which is actionable, so the write path (or report mode) decides what happened to it. `applied` is how
// the prompt asks the host to request a fix, so that replacement is expected and not reported as an
// override.
func hostDecisionState(valid bool, s review.DecisionState) (review.DecisionState, bool) {
	if !valid {
		if s == review.StateReportedInvalid || s == review.StateInvalid {
			return s, false
		}
		return review.StateInvalid, true
	}
	if hostSettableStates[s] {
		return s, false
	}
	if s == review.StateReportedInvalid || s == review.StateInvalid {
		return review.StateReportedValid, true
	}
	if s == review.StateApplied {
		return "", false
	}
	return "", true
}

// severityRank orders severities from info (1) to critical (5); an unknown value ranks 0.
func severityRank(s review.Severity) int {
	switch s {
	case review.SeverityInfo:
		return 1
	case review.SeverityLow:
		return 2
	case review.SeverityMedium:
		return 3
	case review.SeverityHigh:
		return 4
	case review.SeverityCritical:
		return 5
	}
	return 0
}

// finalSelfCritique asks the host to re-check each finding it rejected and overturns rejections that
// were wrong. Overturned findings become reported_valid, marked report_only_lane, and are never
// applied, so the pass can only recover findings. It is a no-op for a fake or absent host or when nothing was rejected; a host halt
// propagates.
func (m *Manager) finalSelfCritique(ctx context.Context, run *audit.Run, ws *workspace.Access, req Request, plan review.RunPlan, auth authority.Set, last adjudication.Result, startedAt time.Time, outcome *review.RunOutcome) (adjudication.Result, error) {
	hostLane, ok := plan.Lanes[review.RoleAuthorRemediator]
	if !ok || hostLane.Adapter == "fake" {
		return last, nil // deterministic/absent host: no model to re-verify a dismissal
	}
	hostAdapter, ok := m.Adapters[hostLane.Adapter]
	if !ok {
		return last, nil
	}
	rejected, reasons, origIdxByID := selfCritiqueInputs(last)
	if len(rejected) == 0 {
		return last, nil // nothing was rejected — no dismissal to verify
	}
	hr, herr := m.hostAdjudicationCall(ctx, run, ws, req, plan, hostLane, hostAdapter, auth, rejected, reasons, "c-final-selfcritique", review.PhaseAdjudicate, true, startedAt, outcome)
	if herr != nil {
		return adjudication.Result{}, herr
	}
	overturned := 0
	for _, a := range hr.Adjudications {
		i, ok := origIdxByID[a.FindingID]
		if !ok || a.Validity != "valid" {
			continue
		}
		// Overturn as reported_valid, which Actionable excludes, so an apply run cannot loop on it, and
		// mark it report-only, so a fromRun write of this run's decision set cannot apply it either.
		last.Decisions[i].Valid = true
		last.Decisions[i].State = review.StateReportedValid
		last.Decisions[i].Reasoning = "overturned on final self-critique: " + a.Reasoning
		markReportOnly(&last.Decisions[i])
		overturned++
	}
	_ = run.Event(m.now(), "info", "final_self_critique_completed", "dismissal-verification of rejected findings",
		map[string]any{"rejected": len(rejected), "overturned": overturned})
	return last, nil
}

// selfCritiqueInputs collects the rejected findings the self-critique re-checks, the prior-disposition
// lines it is shown, and a map from the id the host sees to the finding's index in last.
//
// A rejected finding keeps its original id when that id is unique in the run, because a rejection
// reason may cite ids ("duplicate of f1") and renumbering would make it point somewhere else. A
// repeated or empty id gets a fresh d-id that no finding uses. The findings that were kept are listed
// under their ids, so a duplicate rejection can be checked against the finding it names.
func selfCritiqueInputs(last adjudication.Result) ([]review.Finding, []string, map[string]int) {
	idCount := map[string]int{}
	for _, f := range last.Findings {
		idCount[f.ID]++
	}
	var rejected []review.Finding
	var reasons, kept []string
	origIdxByID := map[string]int{}
	next := 0
	for i, d := range last.Decisions {
		orig := last.Findings[i]
		if d.State != review.StateInvalid && d.State != review.StateReportedInvalid {
			if d.Valid {
				kept = append(kept, fmt.Sprintf("%s %s: kept as valid", orig.ID, findingDesc(orig)))
			}
			continue
		}
		id, label := orig.ID, orig.ID
		if id == "" || idCount[id] > 1 {
			for {
				next++
				id = fmt.Sprintf("d%d", next)
				if idCount[id] == 0 {
					break
				}
			}
			label = fmt.Sprintf("%s (originally %q)", id, orig.ID)
		}
		f := orig
		f.ID = id
		rejected = append(rejected, f)
		origIdxByID[id] = i
		reasons = append(reasons, fmt.Sprintf("%s %s: rejected — %s", label, findingDesc(orig), oneLineReason(d.Reasoning)))
	}
	return rejected, append(reasons, kept...), origIdxByID
}

// hostAdjudicationCall runs one host-adjudication model call, with one corrective schema retry, and
// returns the parsed result. phase sets only the recorded CallStatus.Phase; the prompt and output
// schema always use PhaseAdjudicate.
func (m *Manager) hostAdjudicationCall(ctx context.Context, run *audit.Run, ws *workspace.Access, req Request, plan review.RunPlan, hostLane review.LaneResolution, hostAdapter modelcall.Adapter, auth authority.Set, findings []review.Finding, addressedLines []string, callID string, phase review.Phase, selfCritique bool, startedAt time.Time, outcome *review.RunOutcome) (schema.HostAdjudicationResult, error) {
	callDir := run.CallDir(callID)
	status := review.CallStatus{
		SchemaVersion: 1, CallID: callID, RunID: run.ID, Role: review.RoleAuthorRemediator,
		Phase: phase, Adapter: hostLane.Adapter,
		RequestedModel: string(hostLane.ModelArg),
	}
	findingIDs := make([]string, len(findings))
	for i, f := range findings {
		findingIDs[i] = f.ID
	}
	const maxAttempts = callAttempts
	var hr schema.HostAdjudicationResult
	var lastParseErr error
	parsed := false
	var pendingCaveat *review.IdentityCaveat // committed only after the accepted attempt parses
	var lastCopy *workspace.Handle
	defer func() { ws.Cleanup(lastCopy) }()

	for attempt := 1; attempt <= maxAttempts && !parsed; attempt++ {
		attDir := callDir
		if attempt > 1 {
			attDir = filepath.Join(callDir, fmt.Sprintf("retry-%d", attempt-1))
		}
		copyH, err := ws.Copy(req.Workspace, true, "adjudicate")
		if err != nil {
			_, e := m.halt(run, outcome, startedAt, callID,
				fault.Wrap(fault.Config, "provide isolated copy", err).WithReason("containment_copy_failed"))
			return schema.HostAdjudicationResult{}, e
		}
		lastCopy = copyH
		wh := withheldFrom(stageCopy, copyH.Caveats)
		snippets, snipCaveats, cerr := workspace.CollectSnippetsWithCaveats(copyH.Root, copyH.Exclusions())
		wh = appendWithheld(wh, withheldFrom(stageSnippets, snipCaveats)...)
		// This runs single-threaded, so withheld files are committed here, before the halt branch.
		m.eventWithheld(run, wh)
		outcome.Withheld = appendWithheld(outcome.Withheld, wh...)
		if cerr != nil {
			_, e := m.halt(run, outcome, startedAt, callID, collectFault(cerr))
			return schema.HostAdjudicationResult{}, e
		}
		// The adjudicator judges findings against the files the reviewers were shown, so it gets the
		// same scoped set: never content the run's scope (and its egress preview) left out.
		snippets = scopedSnippets(snippets, req.scopeFiles)
		files := make([]adjudicationprompt.FileSnippet, len(snippets))
		for i, s := range snippets {
			files[i] = adjudicationprompt.FileSnippet{Path: s.Path, Content: s.Content}
		}
		// Provenance split: the adjudicator sees path authority only, so a client model cannot
		// supply the intent the host then judges findings against.
		pin := adjudicationprompt.Input{Mode: plan.Mode, Findings: findings, Files: files, Addressed: addressedLines, RequestSelfReportIdentity: wantsSelfReport(hostAdapter), SelfCritique: selfCritique, Authority: auth.AdjudicatorBlock()}
		if attempt > 1 {
			pin.Corrective = true
			if lastParseErr != nil {
				pin.ParserError = lastParseErr.Error()
			}
		}
		prompt := adjudicationprompt.Render(pin)
		// The adjudicator CLI runs in the isolated copy.
		call := identity.Call(hostAdapter.Name(), string(hostLane.ModelArg), hostLane.Effort, copyH.Root, prompt)
		_ = run.WriteText(filepath.Join(attDir, "prompt.md"), prompt+"\n")
		_ = run.Event(m.now(), "info", "adapter_call_started", "invoking host adjudicator", map[string]any{"adapter": hostLane.Adapter, "model": hostLane.Model, "attempt": attempt})

		began := time.Now()
		res, invErr := modelcall.Invoke(calllabel.With(ctx, string(review.RoleAuthorRemediator), string(review.PhaseAdjudicate)), hostAdapter, call)
		elapsed := time.Since(began)
		_ = run.WriteText(filepath.Join(attDir, "stdout.txt"), string(res.Stdout)) // raw, always preserved
		_ = run.WriteText(filepath.Join(attDir, "stderr.txt"), string(res.Stderr))
		body := res.Stdout
		if len(res.Payload) > 0 {
			body = res.Payload // unwrapped envelope payload (e.g. claude-code)
		}
		if len(body) > 0 {
			_ = run.WriteText(filepath.Join(attDir, "host-adjudication-result.json"), string(body))
		}
		status.Attempts, status.ActualModel, status.ExitCode, status.CompletedAt = attempt, res.Identity.Served(), res.ExitCode, m.now().UTC()

		pc, lf, e, ok := m.classifyAndVerify(ctx, run, ws, copyH, hostLane, call, res, prompt, invErr, elapsed, callID, callDir, attDir, &status)
		if !ok {
			if lf != nil {
				outcome.Failure = lf
			}
			_, he := m.halt(run, outcome, startedAt, callID, e)
			return schema.HostAdjudicationResult{}, he
		}
		pendingCaveat = pc

		normalized, changed, nerr := schema.NormalizeReviewerOutput(body)
		status.OutputNormalized = changed
		var perr error
		if nerr != nil {
			perr = nerr
		} else {
			if changed {
				_ = run.WriteText(filepath.Join(attDir, "host-adjudication-result.normalized.json"), string(normalized))
			}
			hr, perr = schema.ParseHostAdjudication(normalized, findingIDs)
		}
		if perr == nil {
			parsed = true
			break
		}
		lastParseErr = perr
		if attempt < maxAttempts {
			_ = run.Event(m.now(), "warn", "host_adjudication_invalid", "schema parse failed; retrying once with a corrective prompt", map[string]any{"attempt": attempt, "error": perr.Error()})
			continue
		}
		cls := review.HaltClass("G")
		status.HaltClass, status.ReasonCode = &cls, "host_adjudication_unparseable"
		_ = run.WriteJSON(filepath.Join(callDir, "call-status.json"), status)
		_, e = m.halt(run, outcome, startedAt, callID,
			fault.Wrap(fault.Internal, "host adjudication invalid", perr).WithHalt("G").WithReason(status.ReasonCode))
		return schema.HostAdjudicationResult{}, e
	}

	status.HostAdjudications = hr.Adjudications
	_ = run.WriteJSON(filepath.Join(callDir, "call-status.json"), status)
	_ = run.Event(m.now(), "info", "host_adjudication_parsed", "parsed host adjudication", map[string]any{"adjudications": len(hr.Adjudications), "attempts": status.Attempts})
	if pendingCaveat != nil {
		outcome.IdentityCaveats = appendIdentityCaveat(outcome.IdentityCaveats, *pendingCaveat)
	}
	return hr, nil
}

// classifyAndVerify runs one model call's non-retriable halt checks (copy mutation, a proven identity
// mismatch, cancellation, invocation failure, non-zero exit) and classifies the model identity. On
// a halt it writes the call-status and returns the fault with ok false. A proven mismatch halts with
// Class E (fault.Model); any other identity short of verified yields a pending caveat for the caller
// to commit once the attempt parses.
//
// It never touches the outcome or the run-level halt record, because it runs in panel seat goroutines;
// the caller commits results in seat order. call is the request that was judged; prompt is the text
// sent.
func (m *Manager) classifyAndVerify(ctx context.Context, run *audit.Run, ws *workspace.Access, copyH *workspace.Handle, lane review.LaneResolution, call modelcall.Call, res modelcall.Result, prompt string, invErr error, elapsed time.Duration, callID, callDir, attDir string, status *review.CallStatus) (*review.IdentityCaveat, *review.LaneFailure, error, bool) {
	// status is reused across attempts, so reset per-attempt fields before classifying.
	status.HaltClass, status.ReasonCode, status.Signal = nil, "", ""
	mutated := m.recordMutation(run, ws, copyH, callID, nil)
	// A proven mismatch outranks every other failure, a copy mutation included, so the substitution is
	// recorded and halts Class E; the mutation is still on the record. It is classified before
	// cancellation too: one returned as the context expires is still Class E, never a cancellation.
	if errors.Is(invErr, modelcall.ErrMismatch) {
		f, e := m.mismatchHalt(run, lane, res, prompt, invErr, callDir, attDir, status)
		return nil, f, e, false
	}
	if mutated != nil {
		status.HaltClass, status.ReasonCode, status.VerificationStatus = mutated, "containment_mutation_detected", "unverified"
		_ = run.WriteJSON(filepath.Join(callDir, "call-status.json"), *status)
		return nil, nil, mutationFault(), false
	}
	if ctx.Err() != nil || errors.Is(invErr, context.Canceled) {
		cls := review.HaltClass("F")
		status.HaltClass, status.ReasonCode, status.VerificationStatus = &cls, ReasonRunCancelled, "unverified"
		_ = run.WriteJSON(filepath.Join(callDir, "call-status.json"), *status)
		// Wrap the context's own cause, so a surface can tell a deadline (the turn budget) from a
		// caller's cancellation.
		cause, msg := ctx.Err(), "review cancelled"
		if cause == nil {
			cause = context.Canceled
		}
		if errors.Is(cause, context.DeadlineExceeded) {
			msg = "review stopped: the time budget expired"
		}
		return nil, nil, fault.Wrap(fault.Policy, msg, cause).
			WithHalt("F").WithReason(ReasonRunCancelled), false
	}
	if errors.Is(invErr, modelcall.ErrModelUnavailable) {
		// The executor does not offer the requested model and refused before the prompt was sent.
		cls := review.HaltClass("D")
		f := laneFailure(lane, res, "D", "model_unavailable")
		f.Signal = ""
		status.HaltClass, status.ReasonCode, status.VerificationStatus = &cls, "model_unavailable", "unverified"
		_ = run.WriteJSON(filepath.Join(callDir, "call-status.json"), *status)
		return nil, f, fault.Wrap(fault.Model, "requested model unavailable", invErr).
			WithHalt("D").WithReason("model_unavailable"), false
	}
	if invErr != nil {
		cls := review.HaltClass("F")
		f := laneFailure(lane, res, "F", "adapter_invocation_failed")
		status.HaltClass, status.ReasonCode, status.VerificationStatus = &cls, "adapter_invocation_failed", "unverified"
		status.Signal = f.Signal
		_ = run.WriteJSON(filepath.Join(callDir, "call-status.json"), *status)
		// A call that ran out the per-call limit says how to raise it. The advice rides the error, so the
		// halt record, a lost seat's detail and every surface's message carry it alike.
		if m.callTimeout > 0 && calltimeout.Hit(ctx, invErr, res, elapsed, m.callTimeout) {
			invErr = fmt.Errorf("%w%s", invErr, callLimitAdvice(m.callTimeout, lane.Effort))
		}
		return nil, f, fault.Wrap(fault.Internal, "adapter invocation failed", invErr).
			WithHalt("F").WithReason("adapter_invocation_failed").WithSignal(f.Signal), false
	}
	if res.ExitCode != 0 {
		cls := review.HaltClass("A")
		f := laneFailure(lane, res, "A", "adapter_exited_nonzero")
		status.HaltClass, status.ReasonCode, status.VerificationStatus = &cls, "adapter_exited_nonzero", "unverified"
		status.Signal = f.Signal
		_ = run.WriteJSON(filepath.Join(callDir, "call-status.json"), *status)
		return nil, f, fault.New(fault.Adapter, fmt.Sprintf("adapter %q exited %d", lane.Adapter, res.ExitCode)).
			WithHalt("A").WithReason("adapter_exited_nonzero").WithSignal(f.Signal), false
	}
	// The judged identity is mapped onto aimesh's wire vocabulary. A proven mismatch arrived above as an
	// error; everything else is recorded, and anything short of verified is a caveat that keeps the
	// reported model. Identity never gates a finding otherwise: a lane's valid output is used whatever
	// a weaker identity says. See docs/model-identity.md.
	produced := identity.TierOf(res.Identity.Evidence())
	vstatus := identity.StatusOf(res.Identity, call, lane.Adapter)
	served := res.Identity.Served()
	status.VerificationStatus, status.IdentityEvidence = vstatus, produced
	_ = m.writeModelVerification(run, attDir, lane, served, produced, vstatus)
	_ = run.Event(m.now(), "info", "model_verification_completed", "classified model identity",
		map[string]any{"verificationStatus": vstatus, "evidence": string(produced)})
	var caveat *review.IdentityCaveat
	if identity.Caveat(vstatus) {
		caveat = &review.IdentityCaveat{
			Role: string(lane.Role), Adapter: lane.Adapter, RequestedModel: string(lane.ModelArg),
			Evidence: produced, Status: vstatus, ReportedModel: served,
		}
	}
	if identity.Caveat(vstatus) && vstatus != review.VerifSelfReported {
		status.ReasonCode = "model_identity_" + vstatus
		_ = run.WriteJSON(filepath.Join(callDir, "call-status.json"), *status)
		_ = run.Event(m.now(), "info", "model_identity_caveat",
			"adapter ran and returned output; model identity recorded as "+vstatus+" (the output is used regardless)",
			map[string]any{"role": string(lane.Role), "adapter": lane.Adapter, "reported": served, "status": vstatus})
	}
	return caveat, nil, nil, true
}

// recordMutation discards a read-only call's copy and, when the model changed it, records the
// mutation diff and event and returns the M5 halt class; it returns nil for an untouched copy. The
// caller decides the halt, because a proven identity mismatch on the same call outranks it. Each call's
// diff is kept under its own call id, because panel seats run concurrently and more than one may mutate.
func (m *Manager) recordMutation(run *audit.Run, ws *workspace.Access, copyH *workspace.Handle, callID string, data map[string]any) *review.HaltClass {
	mutDiff, m5, _ := ws.Discard(copyH)
	if m5 == nil {
		return nil
	}
	rel := mutationDiffPath(callID)
	_ = run.WriteText(rel, mutDiff)
	ev := map[string]any{"callId": callID, "diff": rel}
	maps.Copy(ev, data)
	_ = run.Event(m.now(), "error", "containment_mutation_detected", "model mutated the isolated copy", ev)
	return m5
}

// mutationDiffPath is the run-relative path of one call's mutation evidence.
func mutationDiffPath(callID string) string {
	return path.Join("containment", callID, "mutation-diff.patch")
}

// mutationFault is the M5 halt for a model call that changed its isolated copy.
func mutationFault() error {
	return fault.New(fault.Containment, "containment breach: model mutated the isolated copy").
		WithHalt("M5").WithReason("containment_mutation_detected")
}

// mismatchHalt records a proven identity mismatch on the call and returns the Class E model fault.
// It never touches the outcome, so a panel seat goroutine may call it.
func (m *Manager) mismatchHalt(run *audit.Run, lane review.LaneResolution, res modelcall.Result, prompt string, invErr error, callDir, attDir string, status *review.CallStatus) (*review.LaneFailure, error) {
	produced := identity.TierOf(res.Identity.Evidence())
	served := res.Identity.Served()
	cls := review.HaltClass("E")
	status.HaltClass, status.ReasonCode = &cls, "model_identity_mismatch"
	status.VerificationStatus, status.IdentityEvidence = review.VerifMismatch, produced
	_ = m.writeModelVerification(run, attDir, lane, served, produced, review.VerifMismatch)
	_ = run.WriteJSON(filepath.Join(callDir, "call-status.json"), *status)
	_ = run.Event(m.now(), "error", "model_identity_mismatch",
		"the evidence proves a different model served the call",
		map[string]any{"role": string(lane.Role), "adapter": lane.Adapter, "requested": string(lane.ModelArg),
			"reported": served, "source": res.Identity.Source()})
	f := laneFailure(lane, res, "E", "model_identity_mismatch")
	// A proven mismatch is an integrity failure whatever else the output said, so it carries no
	// capacity signal.
	f.Signal = ""
	return f, fault.Wrap(fault.Model, "model identity mismatch", invErr).
		WithHalt("E").WithReason("model_identity_mismatch")
}

// laneFailure captures a failing lane's detail (role, adapter, model, exit code, raw output) for
// RunOutcome.Failure; surfaces sanitize and cap the output. The signal is the one the adapter
// classified (with the prompt echo removed), so the audit record and the user-facing hint agree.
func laneFailure(lane review.LaneResolution, res modelcall.Result, halt, reason string) *review.LaneFailure {
	return &review.LaneFailure{
		Role: string(lane.Role), Adapter: lane.Adapter, Model: lane.Model,
		ModelArg: string(lane.ModelArg), ExitCode: res.ExitCode,
		HaltClass: halt, ReasonCode: reason,
		Signal: string(res.Signal),
		// Terminal escape codes and spinner frames are removed, so the CLI's error is what remains.
		StderrExcerpt: termtext.Plain(res.Stderr), StdoutExcerpt: string(res.Stdout),
	}
}

func evidenceOrNone(e review.IdentityEvidence) review.IdentityEvidence {
	if e == "" {
		return review.EvidenceNone
	}
	return e
}

// handleMode performs the report, patch or apply behavior, finalizes decision states, and returns how
// many findings were committed to the live workspace and the ids of those whose write was only the
// deterministic review marker. Patch and apply delegate every write to governedWrite (writepath.go), so
// there is one write path; this function owns only the decision states before and after that write.
//
// cyclePins are the digests of the cycle's reviewable files taken when the cycle started; the write
// window halts with ReasonStaleDecisionSet if any target no longer matches them.
func (m *Manager) handleMode(ctx context.Context, run *audit.Run, req Request, plan review.RunPlan, auth authority.Set, adj *adjudication.Result, shown map[string]bool, identity WorkspaceIdentity, cyclePins map[string]string, cycle int, outcome *review.RunOutcome) (int, map[string]bool, error) {
	// Mark write-path refusals before branching, so report mode records them too.
	markApplyRefusals(auth, adj, shown)
	if plan.Mode == review.ModeReport {
		for i := range adj.Decisions {
			if adjudication.Actionable(adj.Decisions[i]) {
				adj.Decisions[i].State = review.StateReportedValid
			}
		}
		return 0, nil, nil
	}

	// The write path binds decisions to findings by id, and lane-supplied ids can repeat, so make
	// them unique; ids that already are keep their value.
	uniqueFindingIDs(adj.Findings, adj.Decisions)

	// A finding supported only by authority text is reported, never applied. Naming a declared
	// document is not an escape attempt, so it degrades to report-only rather than halting.
	for i := range adj.Decisions {
		if !adjudication.Actionable(adj.Decisions[i]) {
			continue
		}
		if reason := adj.Decisions[i].ApplyRefusalReason; reason != "" {
			f := adj.Findings[i]
			adj.Decisions[i].State = review.StateReportedValid
			_ = run.Event(m.now(), "warn", "apply_refused_untraceable",
				"finding cannot be traced to the workspace copy; reported but not applied",
				map[string]any{"finding": f.ID, "file": f.File, "reason": reason})
		}
	}

	// Each outer cycle's write window gets its own artifact directory so no journal is overwritten;
	// the first keeps the documented remediation/ path.
	artifacts, patches := "", ""
	if cycle > 1 {
		artifacts = defaultWriteArtifacts + "/" + fmt.Sprintf("cycle-%d", cycle)
		patches = patchesDir + "/" + fmt.Sprintf("cycle-%d", cycle)
	}
	_ = run.Event(m.now(), "info", "remediation_started", "remediation started", map[string]any{
		"mode": string(plan.Mode), "findings": len(adj.Findings),
	})

	res, werr := m.governedWrite(ctx, run, writeRequest{
		Workspace: req.Workspace, Identity: identity,
		Mode: plan.Mode, Plan: plan, Artifacts: artifacts, Patches: patches,
		// Remediator calls carry the cycle like seat calls, so a later cycle never overwrites an
		// earlier cycle's call record.
		CallIDPrefix: fmt.Sprintf("c-%04d-", cycle),
		Findings:     adj.Findings, Decisions: adj.Decisions,
		Accept: func(d review.Decision) bool {
			return adjudication.Actionable(d) && d.ApplyRefusalReason == ""
		},
		// The selection narrows every cycle, but only the first is measured against the caller's
		// list: by a later cycle a selected finding may be absent because it was already applied.
		Select: req.Select, SelectPrimary: cycle <= 1,
		Shown: shown,
		// A full cycle records pins from the copy it just took and checks them against the
		// cycle-start digests. See writepath.go.
		PinsFromCopy: true, CyclePins: cyclePins,
		// On a converging apply the run's verification spans every window (see runVerification).
		VerifyCommands: req.VerifyCommands, VerifyTimeout: req.VerifyTimeout,
		ProtectedWaivers: req.ProtectedWaivers,
		Exclusions:       req.exclusions,
	})
	if res.Selection != nil {
		outcome.Selection = res.Selection
	}
	if res.Verification != nil {
		outcome.Verification = runVerification(outcome.Verification, res.Verification)
	}
	outcome.Withheld = appendWithheld(outcome.Withheld, res.Withheld...)
	// Protected-path refusals accumulate across cycles on the outcome, deduplicated (see appendRefusals).
	outcome.Refusals = appendRefusals(outcome.Refusals, res.Refusals...)
	for _, c := range res.IdentityCaveats {
		outcome.IdentityCaveats = appendIdentityCaveat(outcome.IdentityCaveats, c)
	}
	// The team record accumulates across write windows, on the error path too.
	if res.Team != nil {
		if outcome.RemediationTeam == nil {
			outcome.RemediationTeam = res.Team
		} else {
			outcome.RemediationTeam.Merge(res.Team)
		}
	}

	// Derive terminal states only from what the write path reported, on the error path too: a write
	// that committed and then failed to persist its receipt still changed the live tree, so its
	// applied rows must reach the halted outcome. applied, the convergence signal, counts only
	// findings that reached the live tree.
	byID := make(map[string]findingWrite, len(res.Findings))
	for _, fw := range res.Findings {
		byID[fw.FindingID] = fw
	}
	applied := 0
	markerOnly := map[string]bool{}
	for i := range adj.Decisions {
		fw, ok := byID[adj.Findings[i].ID]
		if !ok {
			// Not offered to the write path (not actionable, or refused above), or offered and left
			// unwritten without a row: a selection left it out, or the window closed first. The latter
			// is reported with nothing written rather than left in the provisional state.
			if adjudication.Actionable(adj.Decisions[i]) {
				adj.Decisions[i].State = review.StateReportedValid
				adj.Decisions[i].Remediation = review.RemediationNone
			}
			continue
		}
		if fw.Applied && fw.Origin == originMarker {
			markerOnly[fw.FindingID] = true
		}
		// What landed is recorded in every mode, so a patch run says which findings its patch fixes.
		switch {
		case fw.Applied && fw.Origin == originMarker:
			adj.Decisions[i].Remediation = review.RemediationMarker
		case fw.Applied:
			adj.Decisions[i].Remediation = review.RemediationFix
		default:
			adj.Decisions[i].Remediation = review.RemediationNone
		}
		switch {
		case fw.Refused:
			// Record the refusal with the same fields as other write-path refusals; the finding
			// stays reported_valid because only the write was refused.
			no := false
			adj.Decisions[i].State = review.StateReportedValid
			adj.Decisions[i].Applyable, adj.Decisions[i].ApplyRefusalReason = &no, fw.Reason
		case fw.Skipped:
			adj.Decisions[i].State = review.StateSkipped
		case fw.Applied && plan.Mode == review.ModeApply:
			adj.Decisions[i].State = review.StateApplied
			applied++
		default:
			// patch mode, or apply with a failed edit → not "applied"
			adj.Decisions[i].State = review.StateReportedValid
		}
	}
	// outcome.Applied is the reported total and includes patch mode, unlike the convergence signal.
	outcome.Applied += len(res.Receipt.Applied)
	if res.Receipt.PatchArtifact != "" {
		outcome.PatchArtifacts = append(outcome.PatchArtifacts, res.Receipt.PatchArtifact)
	}
	if werr != nil {
		return applied, markerOnly, werr
	}
	return applied, markerOnly, nil
}

// ScopeHaltClass is the halt class for a path-confinement refusal, a mechanical containment check
// that maps to the containment exit code.
const ScopeHaltClass = "M6"

// ReasonRunCancelled is the reason code a review run halts with when its context ends (a caller's
// cancellation or an expired time budget), on the halt record, the halted call's call-status and the
// outcome. It is the code the MCP servers report on the wire for a cancelled run. A cancellation at a
// write-window boundary halts with ReasonRemediateCancelled instead.
const ReasonRunCancelled = "run_cancelled"

// authorizeTarget checks one workspace-relative target against the run's write guard and turns a
// refusal into a halt fault wrapping the *scope.Denial, so callers can tell which rule refused. It is
// a no-op without a guard or for an empty path.
//
// A non-Denial error is returned as is, because scopeFault's typed nil would be a non-nil error.
func authorizeTarget(ws *workspace.Access, h *workspace.Handle, rel string) error {
	if ws == nil || ws.Guard == nil || h == nil || rel == "" {
		return nil
	}
	if _, err := ws.Guard.ResolveWrite(filepath.Join(h.Live, rel)); err != nil {
		if sf := scopeFault(err); sf != nil {
			return sf
		}
		return err
	}
	return nil
}

// scopeFault maps a path-confinement refusal to a containment halt (class M6) carrying the
// resolver's reason code. It returns nil for any other error.
func scopeFault(err error) *fault.Fault {
	d, ok := scope.AsDenial(err)
	if !ok {
		return nil
	}
	return fault.Wrap(fault.Containment, "refused by workspace scope policy", err).
		WithHalt(ScopeHaltClass).WithReason(string(d.Reason))
}

// collectFault classifies a failure to collect workspace snippets. A containment refusal from
// internal/workspace becomes an M6 containment halt with its reason code; anything else is an
// internal failure.
func collectFault(err error) *fault.Fault {
	if r, ok := workspace.AsRefusal(err); ok {
		return fault.Wrap(fault.Containment, "workspace snippets refused by containment policy", err).
			WithHalt(ScopeHaltClass).WithReason(string(r.Reason))
	}
	return fault.Wrap(fault.Internal, "collect workspace snippets", err).
		WithReason("workspace_collect_failed")
}

// Withheld files: internal/workspace withholds some files (such as hardlinked files) rather than halting.
// That is safe only if the omission is recorded, so these helpers carry the caveats onto the outcome,
// the audit log and the projection.

// stageCopy and stageSnippets name where a file was withheld: from the isolated copy, or from the
// prompt.
const (
	stageCopy     = "copy"
	stageSnippets = "snippets"
)

// withheldFrom converts internal/workspace's typed caveats into the outcome's shape.
func withheldFrom(stage string, cs []workspace.Caveat) []review.WithheldFile {
	if len(cs) == 0 {
		return nil
	}
	out := make([]review.WithheldFile, 0, len(cs))
	for _, c := range cs {
		out = append(out, review.WithheldFile{
			Path: c.Path, Reason: string(c.Reason), Rule: c.Rule, Detail: c.Detail, Stage: stage,
		})
	}
	return out
}

// appendWithheld merges withheld records, deduplicated by stage, path and reason, since the same file
// is withheld again on every retry, seat and cycle.
func appendWithheld(dst []review.WithheldFile, add ...review.WithheldFile) []review.WithheldFile {
	for _, w := range add {
		dup := false
		for _, e := range dst {
			if e.Stage == w.Stage && e.Path == w.Path && e.Reason == w.Reason {
				dup = true
				break
			}
		}
		if !dup {
			dst = append(dst, w)
		}
	}
	return dst
}

// appendRefusals accumulates protected-path refusals across outer cycles, deduplicated by fingerprint.
// A refused finding is re-raised every cycle, so without deduplication one finding would be counted
// once per cycle. Each cycle's receipt still records its own window.
func appendRefusals(dst []review.ApplyRefusal, add ...review.ApplyRefusal) []review.ApplyRefusal {
	for _, r := range add {
		dup := false
		for _, e := range dst {
			if e.Fingerprint == r.Fingerprint {
				dup = true
				break
			}
		}
		if !dup {
			dst = append(dst, r)
		}
	}
	return dst
}

// eventWithheld logs a warning for each withheld file, naming the path and the rule.
func (m *Manager) eventWithheld(run *audit.Run, w []review.WithheldFile) {
	for _, e := range w {
		_ = run.Event(m.now(), "warn", "workspace_file_withheld",
			"a containment rule withheld this file from the reviewed set; it was NOT shown to any reviewer",
			map[string]any{"file": e.Path, "reasonCode": e.Reason, "rule": e.Rule, "detail": e.Detail, "stage": e.Stage})
	}
}

// remediationMaxBytes bounds the file content shown to the remediator; the model is told to decline
// when a fix needs the omitted part.
const remediationMaxBytes = 60000

// readBounded reads one file of the remediation copy, capped at remediationMaxBytes, and reports
// whether it was truncated. It reads through rootfile rather than a joined path, so a symlink swapped
// into the copy cannot redirect the read outside it.
func readBounded(copyRoot, rel string) (content string, truncated bool, err error) {
	b, err := rootfile.ReadUnder(copyRoot, rel)
	if err != nil {
		return "", false, err
	}
	if len(b) > remediationMaxBytes {
		// Cut on a rune boundary, so the prompt carries no split character an anchor could copy.
		n := remediationMaxBytes
		for n > 0 && !utf8.RuneStart(b[n]) {
			n--
		}
		return string(b[:n]), true, nil
	}
	return string(b), false, nil
}

// hostRemediationCall asks the author_remediator for anchored edits that fix one finding in
// fileContent. A parsed answer that declines (noEdit, or no edits) returns true, and the
// caller writes nothing for the finding. Any other failure (no copy, a failed call, output still
// unparseable after the retry) returns no edits and false, and the caller falls back to the
// deterministic marker. The exceptions are a copy mutation (M5) and a proven identity mismatch (Class
// E), returned as faults for the caller to halt on. Every answered call's identity is classified and
// recorded (model-verification.json, call-status.json) as for any other lane; when edits are returned,
// a caveat for an identity short of verified is returned with them for the caller to commit. The call
// runs in a disposable copy of sourceRoot, and every returned edit is re-validated and applied to the
// copy before diffing. It makes one corrective retry.
func (m *Manager) hostRemediationCall(ctx context.Context, run *audit.Run, ws *workspace.Access, sourceRoot string, hostLane review.LaneResolution, hostAdapter modelcall.Adapter, f review.Finding, fileContent string, truncated bool, callID string) ([]review.Edit, *review.IdentityCaveat, bool, error) {
	callDir := run.CallDir(callID)
	const maxAttempts = 2
	var lastParseErr error
	status := review.CallStatus{
		SchemaVersion: 1, CallID: callID, RunID: run.ID, Role: review.RoleAuthorRemediator,
		Phase: review.PhaseRemediate, Adapter: hostLane.Adapter, RequestedModel: string(hostLane.ModelArg),
	}
	writeStatus := func() { _ = run.WriteJSON(filepath.Join(callDir, "call-status.json"), status) }
	for attempt := 1; attempt <= maxAttempts; attempt++ {
		attDir := callDir
		if attempt > 1 {
			attDir = filepath.Join(callDir, fmt.Sprintf("retry-%d", attempt-1))
		}
		copyH, err := ws.Copy(sourceRoot, true, "remediate")
		if err != nil {
			_ = run.Event(m.now(), "warn", "remediation_completed", "remediation copy failed; marker fallback", map[string]any{"finding": f.ID, "error": err.Error()})
			return nil, nil, false, nil
		}
		pin := remediationprompt.Input{
			Finding: f, FilePath: f.File, FileContent: fileContent, Truncated: truncated,
			RequestSelfReportIdentity: wantsSelfReport(hostAdapter),
		}
		if attempt > 1 {
			pin.Corrective = true
			if lastParseErr != nil {
				pin.ParserError = lastParseErr.Error()
			}
		}
		prompt := remediationprompt.Render(pin)
		// The remediator CLI runs in the isolated copy.
		call := identity.Call(hostAdapter.Name(), string(hostLane.ModelArg), hostLane.Effort, copyH.Root, prompt)
		_ = run.WriteText(filepath.Join(attDir, "prompt.md"), prompt+"\n")
		_ = run.Event(m.now(), "info", "adapter_call_started", "invoking remediator", map[string]any{"adapter": hostLane.Adapter, "model": hostLane.Model, "finding": f.ID, "attempt": attempt})
		began := time.Now()
		res, invErr := modelcall.Invoke(calllabel.With(ctx, string(review.RoleAuthorRemediator), string(review.PhaseRemediate)), hostAdapter, call)
		elapsed := time.Since(began)
		_ = run.WriteText(filepath.Join(attDir, "stdout.txt"), string(res.Stdout))
		_ = run.WriteText(filepath.Join(attDir, "stderr.txt"), string(res.Stderr))
		status.Attempts, status.ActualModel, status.ExitCode, status.CompletedAt = attempt, res.Identity.Served(), res.ExitCode, m.now().UTC()
		status.HaltClass, status.ReasonCode, status.Signal = nil, "", ""
		// A read-only call: the copy is discarded, and a remediator that changed it halts the run like
		// every other model call (M5), before any edit it returned is considered. A proven mismatch on
		// the same call outranks the mutation and halts Class E.
		mutated := m.recordMutation(run, ws, copyH, callID, map[string]any{"finding": f.ID})
		if errors.Is(invErr, modelcall.ErrMismatch) {
			_, e := m.mismatchHalt(run, hostLane, res, prompt, invErr, callDir, attDir, &status)
			return nil, nil, false, e
		}
		if mutated != nil {
			status.HaltClass, status.ReasonCode, status.VerificationStatus = mutated, "containment_mutation_detected", "unverified"
			writeStatus()
			return nil, nil, false, mutationFault()
		}
		if invErr != nil || res.ExitCode != 0 {
			status.VerificationStatus, status.ReasonCode = "unverified", "remediation_call_failed"
			writeStatus()
			msg := "remediation call failed; marker fallback"
			if m.callTimeout > 0 && calltimeout.Hit(ctx, invErr, res, elapsed, m.callTimeout) {
				msg += callLimitAdvice(m.callTimeout, hostLane.Effort)
			}
			_ = run.Event(m.now(), "warn", "remediation_completed", msg, map[string]any{"finding": f.ID, "exit": res.ExitCode})
			return nil, nil, false, nil
		}
		// The call answered, so its identity is classified and recorded like every other lane's;
		// anything short of verified becomes a caveat if its edits are used.
		produced := identity.TierOf(res.Identity.Evidence())
		vstatus := identity.StatusOf(res.Identity, call, hostLane.Adapter)
		status.VerificationStatus, status.IdentityEvidence = vstatus, produced
		_ = m.writeModelVerification(run, attDir, hostLane, res.Identity.Served(), produced, vstatus)
		var caveat *review.IdentityCaveat
		if identity.Caveat(vstatus) {
			caveat = &review.IdentityCaveat{
				Role: string(hostLane.Role), Adapter: hostLane.Adapter, RequestedModel: string(hostLane.ModelArg),
				Evidence: produced, Status: vstatus, ReportedModel: res.Identity.Served(),
			}
			if vstatus != review.VerifSelfReported {
				status.ReasonCode = "model_identity_" + vstatus
			}
		}
		writeStatus()
		body := res.Stdout
		if len(res.Payload) > 0 {
			body = res.Payload // unwrapped envelope payload (e.g. claude-code)
		}
		if len(body) > 0 {
			_ = run.WriteText(filepath.Join(attDir, "remediation-result.json"), string(body))
		}
		normalized, _, nerr := schema.NormalizeReviewerOutput(body)
		if nerr == nil {
			var rr schema.RemediationResult
			rr, lastParseErr = schema.ParseRemediationResult(normalized, f.File)
			if lastParseErr == nil {
				if rr.NoEdit || len(rr.Edits) == 0 {
					_ = run.Event(m.now(), "info", "remediation_completed", "remediator declined a safe fix; nothing is written for this finding", map[string]any{"finding": f.ID, "reason": oneLineReason(rr.Reason)})
					return nil, nil, true, nil
				}
				_ = run.Event(m.now(), "info", "remediation_completed", "model-driven remediation produced edits", map[string]any{"finding": f.ID, "edits": len(rr.Edits)})
				return rr.Edits, caveat, false, nil
			}
		} else {
			lastParseErr = nerr
		}
		if attempt < maxAttempts {
			_ = run.Event(m.now(), "warn", "remediation_invalid", "remediation output unparseable; retrying once", map[string]any{"finding": f.ID, "error": lastParseErr.Error()})
		}
	}
	_ = run.Event(m.now(), "warn", "remediation_completed", "remediation unparseable after retry; marker fallback", map[string]any{"finding": f.ID})
	return nil, nil, false, nil
}

// oneLineReason flattens a short decline reason for a log field.
func oneLineReason(s string) string {
	s = strings.TrimSpace(strings.ReplaceAll(s, "\n", " "))
	if len(s) > 200 {
		return s[:200] + "…"
	}
	return s
}

func (m *Manager) halt(run *audit.Run, outcome *review.RunOutcome, startedAt time.Time, callID string, f error) (review.RunOutcome, error) {
	outcome.Status = "halted"
	cls := ""
	if fp, ok := f.(*fault.Fault); ok {
		cls = fp.Halt
		if cls != "" {
			hc := review.HaltClass(cls)
			outcome.Halt = &hc
		}
	}
	// The reason and signal ride the outcome, so surfaces need not re-read the run directory.
	outcome.HaltReason, outcome.HaltSignal = fault.ReasonOf(f), fault.SignalOf(f)
	rel := "halt-record.json"
	if callID != "" {
		rel = filepath.Join(run.CallDir(callID), "halt-record.json")
	}
	_ = run.WriteJSON(rel, haltRecord(run, cls, callID, f, m.now()))
	_ = run.WriteJSON("run-state.json", runState(run, *outcome, startedAt, m.now()))
	_ = run.Event(m.now(), "error", "run_halted", "review run halted",
		map[string]any{"halt": cls, "reasonCode": fault.ReasonOf(f)})
	return *outcome, f
}

func (m *Manager) writeModelVerification(run *audit.Run, callDir string, lane review.LaneResolution, actual string, evidence review.IdentityEvidence, status string) error {
	return run.WriteJSON(filepath.Join(callDir, "model-verification.json"), map[string]any{
		"schemaVersion": 1, "role": string(lane.Role), "adapter": lane.Adapter,
		"requestedModel": string(lane.ModelArg), "actualModel": actual,
		"identityEvidence": string(evidenceOrNone(evidence)), "verificationStatus": status,
		// success means strongly verified; self_reported, unknown and mismatch are all false, and
		// verificationStatus carries the precise disposition.
		"success":         status == review.VerifVerified,
		"rawIdentityText": actual, // sanitized: only the model string, never secrets
		"verifiedAt":      m.now().UTC().Format(time.RFC3339),
	})
}

func sortedRoles(lanes map[review.Role]review.LaneResolution) []review.Role {
	roles := make([]review.Role, 0, len(lanes))
	for r := range lanes {
		roles = append(roles, r)
	}
	slices.Sort(roles)
	return roles
}

func planData(plan review.RunPlan) map[string]any {
	lanes := map[string]any{}
	for role, l := range plan.Lanes {
		lanes[string(role)] = map[string]string{"adapter": l.Adapter, "model": l.Model}
	}
	return map[string]any{"mode": string(plan.Mode), "surface": plan.Surface, "lanes": lanes}
}

// RunStateSchemaVersion is the schemaVersion of run-state.json (docs/schema/run-state.schema.json).
const RunStateSchemaVersion = 2

func runState(run *audit.Run, o review.RunOutcome, startedAt, completedAt time.Time) map[string]any {
	roles := map[string]any{}
	for role, l := range o.Plan.Lanes {
		roles[string(role)] = map[string]string{"adapter": l.Adapter, "requestedModel": string(l.ModelArg)}
	}
	st := map[string]any{
		"schemaVersion": RunStateSchemaVersion,
		"runId":         run.ID,
		"outputMode":    string(o.Mode),
		"surface":       o.Plan.Surface,
		"status":        o.Status,
		"roles":         roles,
		"startedAt":     startedAt.UTC().Format(time.RFC3339),
		"completedAt":   completedAt.UTC().Format(time.RFC3339),
	}
	if o.CallTimeoutSeconds > 0 {
		st["callTimeoutSeconds"] = o.CallTimeoutSeconds
	}
	// Optional blocks are omitted when empty: the authority inclusion manifest, withheld files, the
	// caller's trace context and the halt summary.
	if len(o.Authority) > 0 {
		st["authority"] = o.Authority
	}
	if len(o.Withheld) > 0 {
		withheld := make([]map[string]any, 0, len(o.Withheld))
		for _, w := range o.Withheld {
			e := map[string]any{"path": w.Path, "reasonCode": w.Reason, "stage": w.Stage}
			if w.Rule != "" {
				e["rule"] = w.Rule
			}
			if w.Detail != "" {
				e["detail"] = w.Detail
			}
			withheld = append(withheld, e)
		}
		st["withheld"] = withheld
	}
	if o.Trace != nil {
		st["trace"] = o.Trace
	}
	if o.RemediationTeam != nil {
		st["remediationTeam"] = o.RemediationTeam
	}
	if o.Halt != nil {
		// A halt summary; the full record is halt-record.json.
		h := map[string]any{"haltClass": string(*o.Halt)}
		if o.HaltReason != "" {
			h["reasonCode"] = o.HaltReason
		}
		if o.HaltSignal != "" {
			h["signal"] = o.HaltSignal
		}
		st["halt"] = h
	}
	return st
}

// haltRecord builds the machine-readable halt record. reasonCode is a stable lower_snake code, never a
// sentence; detail carries the human message, and signal carries any classified hint such as
// login_required or model_invalid.
func haltRecord(run *audit.Run, class, callID string, err error, now time.Time) map[string]any {
	rec := map[string]any{
		"schemaVersion": 1, "runId": run.ID, "occurredAt": now.UTC().Format(time.RFC3339),
	}
	if callID != "" {
		rec["callId"] = callID
	}
	if class != "" {
		rec["haltClass"] = class
	}
	if err != nil {
		// ReasonOf yields a code-shaped reason even for an untyped error.
		rec["reasonCode"] = fault.ReasonOf(err)
		rec["exitCode"] = int(fault.CodeOf(err))
		rec["detail"] = err.Error() // the human rendering
		if sig := fault.SignalOf(err); sig != "" {
			rec["signal"] = sig
		}
	}
	return rec
}

func hostAdjudications(adj adjudication.Result) []review.HostAdjudication {
	out := make([]review.HostAdjudication, 0, len(adj.Decisions))
	for _, d := range adj.Decisions {
		validity := "valid"
		if !d.Valid {
			validity = "invalid"
		}
		reason := d.Reasoning
		if reason == "" {
			reason = "host adjudication (deterministic, Batch 1)"
		}
		out = append(out, review.HostAdjudication{
			FindingID: d.FindingID, Validity: validity, DecisionState: d.State,
			SeverityAdjusted: d.SeverityAdjusted, Reasoning: reason,
		})
	}
	return out
}

func preflightJSON(rep doctor.Report) map[string]any {
	checks := make([]map[string]any, 0, len(rep.Checks))
	for _, c := range rep.Checks {
		checks = append(checks, map[string]any{"name": c.Name, "ok": c.OK, "detail": c.Detail})
	}
	return map[string]any{"ok": rep.OK, "checks": checks}
}

func firstFailure(rep doctor.Report) string {
	for _, c := range rep.Checks {
		if !c.OK {
			return c.Name + " (" + c.Detail + ")"
		}
	}
	return "unknown"
}

// patchSummary describes one write window's patch. A file is applied only when it is among the
// paths a successful commit wrote; committed is nil before the commit and in patch mode.
func patchSummary(mode review.Mode, patchArtifact string, changes []workspace.FileChange, committed []string) map[string]any {
	wrote := make(map[string]bool, len(committed))
	for _, c := range committed {
		wrote[c] = true
	}
	files := make([]map[string]any, 0, len(changes))
	for _, c := range changes {
		files = append(files, map[string]any{"file": c.File, "applied": wrote[c.File]})
	}
	sum := map[string]any{"schemaVersion": 1, "mode": string(mode), "files": files}
	if patchArtifact != "" {
		sum["patchArtifact"] = patchArtifact
	}
	return sum
}

func summaryMarkdown(plan review.RunPlan, adj adjudication.Result, req Request, partial *PartialPanel) string {
	var sb strings.Builder
	fmt.Fprintf(&sb, "# reviewmesh review summary\n\n")
	fmt.Fprintf(&sb, "- Mode: `%s`\n- Surface: `%s`\n- Workspace: `%s`\n- Findings: %d\n\n", plan.Mode, plan.Surface, req.Workspace, len(adj.Findings))
	// Lost seats come first: "No findings." from a panel that lost seats is not a clean review.
	if partial != nil {
		fmt.Fprintf(&sb, "> %s. %s\n\n", partial.Summary(), partial.Note)
	}
	if len(adj.Findings) == 0 {
		sb.WriteString("No findings.\n")
		return sb.String()
	}
	sb.WriteString("## Findings\n\n")
	panelled := false
	for i, f := range adj.Findings {
		// The host-adjusted severity, as the projection and host-adjudication.json report it.
		severity := f.Severity
		if s := adj.Decisions[i].SeverityAdjusted; s != "" {
			severity = s
		}
		fmt.Fprintf(&sb, "- **%s** [%s/%s] %s (`%s`) — %s", f.ID, f.Kind, severity, f.Title, f.File, adj.Decisions[i].State)
		// Show the panel's consensus on the finding's own line.
		if phrase := ConsensusPhrase(len(adj.Decisions[i].SupportingSeats), len(adj.Decisions[i].DissentingSeats), adj.Decisions[i].Consensus); phrase != "" {
			fmt.Fprintf(&sb, " · %s", phrase)
			panelled = true
		}
		switch adj.Decisions[i].Remediation {
		case review.RemediationFix:
			sb.WriteString(" · fixed")
			if plan.Mode == review.ModePatch {
				sb.WriteString(" in the patch")
			}
		case review.RemediationMarker:
			sb.WriteString(" · review marker only, not fixed")
		case review.RemediationNone:
			sb.WriteString(" · nothing written")
		}
		sb.WriteString("\n")
		// Findings merged into this one are listed, so a second problem at the same place is visible.
		for _, a := range f.AlsoReported {
			fmt.Fprintf(&sb, "  - also reported here: %s\n", a)
		}
	}
	if panelled {
		// The note explains that "contested" does not mean the other seats disagreed.
		fmt.Fprintf(&sb, "\n> %s\n", DissentNote)
	}
	return sb.String()
}
