package config

import (
	"fmt"
	"sort"
	"strings"

	"github.com/Tim-Butterfield/aimesh/internal/fake"
	"github.com/Tim-Butterfield/aimesh/internal/fault"
	"github.com/Tim-Butterfield/aimesh/internal/identity"
	"github.com/Tim-Butterfield/aimesh/internal/review"
)

// ResolveRequest is the input to resolution (the parts a run/invocation supplies).
type ResolveRequest struct {
	Profile         string      // --profile (optional)
	Mode            review.Mode // requested mode (optional; "" lets the surface default apply)
	Surface         string      // "cli" | "ci" | ...
	AdapterOverride map[review.Role]string
	ModelOverride   map[review.Role]string
	// Available is the set of adapters runnable now. The adapter fallback skips any not in it;
	// nil means availability is not consulted.
	Available map[string]bool
	// ReviewerPanel is a panel composed by the invocation (CLI `--reviewer`, an MCP or ACP panel).
	// It replaces the profile's panel entirely. Each seat must name a configured adapter; its model
	// may be any string, which is passed to the adapter verbatim and recorded as pass-through.
	ReviewerPanel []review.SeatSpec
	// ComposedRoles are the single-role seats (author_remediator, cross_check, verifier,
	// remediation_worker) a call
	// composed on a surface that reads no saved configuration (MCP, ACP). When non-nil, resolution
	// uses only these seats and ReviewerPanel: author_remediator is required, an absent role is a
	// step the run skips, and every model passes through verbatim. The CLI's `--set` overrides use
	// AdapterOverride and ModelOverride instead and stay held to the catalog.
	ComposedRoles map[review.Role]review.SeatSpec
}

// Reason codes for a call-composed panel that cannot be resolved.
const (
	ReasonCallPanelMissingHost = "call_panel_missing_author_remediator"
	ReasonCallPanelRoleInvalid = "call_panel_role_invalid"
)

// ReasonRemediationWorkerSameAsLead refuses a remediation_worker that names the same adapter and model
// as the author_remediator it works for: the team would be one model checking itself at twice the cost.
const ReasonRemediationWorkerSameAsLead = "remediation_worker_same_as_lead"

// CheckRemediationWorker refuses a remediation worker whose adapter and model equal the lead's. Every
// surface calls it on the seats it was given (MCP and ACP before any spend, the resolver on the
// resolved lanes), so the refusal and its reason code are the same everywhere. devin-cli renders a
// display name plus effort into the same selector as the equivalent slug, so its seats are also
// compared on the selector the recipe sends.
func CheckRemediationWorker(lead, worker review.SeatSpec) error {
	adapter := strings.TrimSpace(lead.Adapter)
	same := strings.TrimSpace(worker.Adapter) == adapter &&
		strings.TrimSpace(worker.Model) == strings.TrimSpace(lead.Model)
	if !same && adapter == identity.DevinAdapter && strings.TrimSpace(worker.Adapter) == adapter {
		l, lok := identity.DevinSelector(lead.Model, lead.Effort)
		w, wok := identity.DevinSelector(worker.Model, worker.Effort)
		same = lok && wok && l == w
	}
	if same {
		return fault.New(fault.Config, fmt.Sprintf(
			"remediation_worker names the same adapter and model as author_remediator (adapter=%q model=%q): a worker is a different, usually cheaper, model whose drafts the author_remediator checks — name another adapter or model, or omit remediation_worker to remediate with the author_remediator alone",
			strings.TrimSpace(worker.Adapter), strings.TrimSpace(worker.Model))).
			WithReason(ReasonRemediationWorkerSameAsLead)
	}
	return nil
}

// ReasonRemediationWorkerIncomplete refuses a CLI override that names a remediation worker the profile
// does not define with only one of its adapter and model.
const ReasonRemediationWorkerIncomplete = "remediation_worker_incomplete"

var modeRank = map[review.Mode]int{
	review.ModeReport: 0, review.ModePatch: 1, review.ModeApply: 2,
}

func minMode(a, b review.Mode) review.Mode {
	if modeRank[a] <= modeRank[b] {
		return a
	}
	return b
}

// Resolve turns the configuration and request into a RunPlan, or returns a Config fault when a
// profile, model or adapter cannot be resolved.
func (c Config) Resolve(req ResolveRequest) (review.RunPlan, error) {
	prof, profName, err := c.requestProfile(req)
	if err != nil {
		return review.RunPlan{}, err
	}
	if err := checkOverrides(prof, profName, req); err != nil {
		return review.RunPlan{}, err
	}
	composed := req.ComposedRoles != nil

	plan := review.RunPlan{Surface: req.Surface, Lanes: map[review.Role]review.LaneResolution{}}

	for _, roleName := range sortedLaneNames(prof.Lanes) {
		lane := prof.Lanes[roleName]
		role := review.Role(roleName)

		// A composed panel replaces the reviewer lane; the alias below is rebuilt from seat 1.
		if role == review.RoleReviewer && len(req.ReviewerPanel) > 0 {
			continue
		}

		adapter, model, effort := lane.Adapter, lane.Model, ""
		if composed {
			effort = req.ComposedRoles[role].Effort
		} else {
			// A saved lane and its `--set` override are held to the catalog.
			if ov := req.AdapterOverride[role]; ov != "" {
				adapter = ov
			}
			if ov := req.ModelOverride[role]; ov != "" {
				model = ov
			}
		}
		res, err := c.resolveSeat(prof, role, fmt.Sprintf("role %q", roleName), lane.Execution, adapter, model, effort, req.Available, composed, composed)
		if err != nil {
			return review.RunPlan{}, err
		}
		plan.Lanes[role] = res
	}

	// `--set remediation_worker.adapter=… --set remediation_worker.model=…` names a worker the profile
	// does not define (checkOverrides has required both). It is held to the catalog like every override.
	if _, defined := prof.Lanes[string(review.RoleRemediationWorker)]; !defined && !composed {
		adapter, model := req.AdapterOverride[review.RoleRemediationWorker], req.ModelOverride[review.RoleRemediationWorker]
		if adapter != "" && model != "" {
			res, err := c.resolveSeat(prof, review.RoleRemediationWorker, fmt.Sprintf("role %q", review.RoleRemediationWorker), "adapter", adapter, model, "", req.Available, false, false)
			if err != nil {
				return review.RunPlan{}, err
			}
			plan.Lanes[review.RoleRemediationWorker] = res
		}
	}
	if w, ok := plan.Lanes[review.RoleRemediationWorker]; ok {
		lead, hasLead := plan.Lanes[review.RoleAuthorRemediator]
		if !hasLead {
			return review.RunPlan{}, fault.New(fault.Config, "remediation_worker is named but there is no author_remediator for it to work for: the author_remediator leads the remediation team").
				WithReason("remediation_worker_without_author_remediator")
		}
		if err := CheckRemediationWorker(
			review.SeatSpec{Adapter: lead.Adapter, Model: string(lead.ModelArg), Effort: lead.Effort},
			review.SeatSpec{Adapter: w.Adapter, Model: string(w.ModelArg), Effort: w.Effort}); err != nil {
			return review.RunPlan{}, err
		}
	}

	// Lanes[reviewer] is the panel's first seat, for role-shaped consumers (preflight, doctor,
	// privacy, the ACP plan view). It is set here when the panel comes from `reviewers` or the
	// invocation; its SeatID stays empty because only ResolvePanel names seats.
	if len(req.ReviewerPanel) > 0 || prof.HasPanelSpelling() {
		seats, perr := c.ResolvePanel(req)
		if perr != nil {
			return review.RunPlan{}, perr
		}
		first := seats[0]
		first.SeatID = ""
		plan.Lanes[review.RoleReviewer] = first
	}

	// The effective mode is the requested mode capped at the surface ceiling. An unspecified mode
	// is `report` on every surface: asking for a review is not consent to edit files.
	cap := c.SurfaceCeiling(req.Surface)
	requested := req.Mode
	if requested == "" {
		requested = review.ModeReport
	}
	plan.Mode = minMode(requested, cap)
	return plan, nil
}

// ReasonOverrideNotApplied is the reason code for a per-role override that resolution would not apply.
const ReasonOverrideNotApplied = "override_not_applied"

// checkOverrides refuses every per-role override (`--set role.adapter|model`) that resolution would not
// apply, so an override is never accepted and then ignored: an unknown role, a role the profile has no
// lane for, any override on a call-composed panel, and a reviewer override on a panel that is not one
// saved seat (an override for one role cannot address one of several seats).
func checkOverrides(prof Profile, profName string, req ResolveRequest) error {
	roles := map[review.Role]bool{}
	for r, v := range req.AdapterOverride {
		if v != "" {
			roles[r] = true
		}
	}
	for r, v := range req.ModelOverride {
		if v != "" {
			roles[r] = true
		}
	}
	names := make([]string, 0, len(roles))
	for r := range roles {
		names = append(names, string(r))
	}
	sort.Strings(names)
	for _, name := range names {
		role := review.Role(name)
		switch {
		case req.ComposedRoles != nil:
			return refuseOverride(fmt.Sprintf("override for role %q cannot apply to a call-composed panel: name the seat's adapter and model in the panel itself", name))
		case role == review.RoleReviewer:
			if err := reviewerOverrideRefusal(prof, profName, req); err != nil {
				return err
			}
		case role == review.RoleRemediationWorker:
			// A profile without the lane gets one from the override, which then needs both halves.
			if _, ok := prof.Lanes[name]; !ok && (req.AdapterOverride[role] == "" || req.ModelOverride[role] == "") {
				return fault.New(fault.Usage, fmt.Sprintf("profile %q has no %s lane, so naming one needs both %s.adapter and %s.model", profName, name, name, name)).
					WithReason(ReasonRemediationWorkerIncomplete)
			}
		case role == review.RoleAuthorRemediator || role == review.RoleCrossCheck || role == review.RoleVerifier:
			if _, ok := prof.Lanes[name]; !ok {
				return refuseOverride(fmt.Sprintf("profile %q has no %s lane, so an override for it would change nothing; an override changes a lane the profile defines", profName, name))
			}
		default:
			return refuseOverride(fmt.Sprintf("unknown role %q in override (roles: %s, %s, %s, %s, %s)", name,
				review.RoleAuthorRemediator, review.RoleReviewer, review.RoleCrossCheck, review.RoleVerifier, review.RoleRemediationWorker))
		}
	}
	return nil
}

// reviewerOverrideRefusal returns the refusal for a reviewer override that cannot apply, or nil when the
// panel is a single saved seat the override changes.
func reviewerOverrideRefusal(prof Profile, profName string, req ResolveRequest) error {
	if req.ComposedRoles != nil || len(req.ReviewerPanel) > 0 {
		return refuseOverride("a reviewer override cannot apply to a composed reviewer panel: an override for one role cannot address one of its seats; put the value in the seat spec instead")
	}
	switch n := len(prof.ReviewerSeats()); {
	case n == 0:
		return refuseOverride(fmt.Sprintf("profile %q has no reviewer seat for a reviewer override to change", profName))
	case n > 1:
		return refuseOverride(fmt.Sprintf("profile %q has a %d-seat reviewer panel, and a reviewer override cannot address one of its seats; compose the panel with --reviewer seat specs instead", profName, n))
	}
	return nil
}

func refuseOverride(msg string) error {
	return fault.New(fault.Usage, msg).WithReason(ReasonOverrideNotApplied)
}

// nearestCatalogKey returns the catalog key model most plausibly meant, or "" when nothing is close.
//
// Catalog keys embed effort ("claude-opus-5-high") while callers often pass model and effort
// separately, so the match is a key that extends model by exactly one hyphen-separated segment:
//
//	"claude-opus-5"      → "claude-opus-5-high"
//	"gpt"                → ""  ("-5-codex" is two segments: a different model)
//	"claude-opus-5-high" → ""  (already a key)
//	"Claude-Opus-5-High" → "claude-opus-5-high"  (catalog lookup is case-sensitive)
//
// Matching is case-insensitive, and the shortest key wins.
func (c Config) nearestCatalogKey(model string) string {
	want := strings.ToLower(strings.TrimSpace(model))
	if want == "" {
		return ""
	}
	if _, ok := c.ModelCatalog[strings.TrimSpace(model)]; ok {
		return "" // already a key
	}
	// A key differing only in case is the nearest one: lookup is exact, so it was not matched. The
	// smallest such key wins, so the hint is deterministic.
	caseOnly := ""
	for key := range c.ModelCatalog {
		if strings.EqualFold(key, want) && (caseOnly == "" || key < caseOnly) {
			caseOnly = key
		}
	}
	if caseOnly != "" {
		return caseOnly
	}
	best := ""
	for key := range c.ModelCatalog {
		rest, ok := strings.CutPrefix(strings.ToLower(key), want)
		if !ok || len(rest) < 2 || rest[0] != '-' || strings.Contains(rest[1:], "-") {
			continue
		}
		if best == "" || len(key) < len(best) || (len(key) == len(best) && key < best) {
			best = key
		}
	}
	return best
}

// resolveSeat resolves one (adapter, model, effort) assignment, a role lane or a panel seat, into a
// LaneResolution. label names the slot in error messages (a role, or "reviewer seat 2 of 3"), and a
// non-empty effortOverride wins over catalog defaults.
//
// composed means the caller supplied the seat, so a model that is not a catalog key passes through
// instead of being refused. verbatim (MCP, ACP) passes the model through even when it matches a
// catalog key.
func (c Config) resolveSeat(prof Profile, role review.Role, label, execution, adapter, model, effortOverride string, available map[string]bool, composed, verbatim bool) (review.LaneResolution, error) {
	if adapter == "" {
		adapter = firstAvailableAdapter(c, prof.AdapterPreference, available)
	}
	if adapter == "" {
		return review.LaneResolution{}, fault.New(fault.Config, fmt.Sprintf("no adapter resolvable for %s", label)).
			WithReason("lane_adapter_unresolvable")
	}
	if a, ok := c.Adapters[adapter]; !ok || !a.IsEnabled() {
		return review.LaneResolution{}, fault.New(fault.Config, fmt.Sprintf("adapter %q (%s) is not configured/enabled", adapter, label)).
			WithReason("lane_adapter_unconfigured")
	}
	if composed && verbatim {
		// devin-cli's slug encodes its effort, so a slug given a separate effort is refused rather than
		// given a second one; a display name takes its effort separately. Every surface checks it alike.
		if adapter == identity.DevinAdapter {
			if derr := identity.CheckDevinSeat(model, effortOverride); derr != nil {
				return review.LaneResolution{}, fault.Wrap(fault.Config, fmt.Sprintf("model %q (%s)", model, label), derr).
					WithReason("lane_effort_not_separable")
			}
		}
		return review.LaneResolution{
			Role: role, Execution: execution, Adapter: adapter,
			Model: model, ModelArg: review.ModelArg(model), Effort: effortOverride,
			ModelPassThrough: true,
		}, nil
	}
	entry, ok := c.ModelCatalog[model]
	if !ok {
		if composed {
			// A composed devin-cli seat is checked as MCP and ACP check theirs: a slug that already
			// encodes its effort is refused with a separate effort rather than given a second one.
			if adapter == identity.DevinAdapter {
				if derr := identity.CheckDevinSeat(model, effortOverride); derr != nil {
					return review.LaneResolution{}, fault.Wrap(fault.Config, fmt.Sprintf("model %q (%s)", model, label), derr).
						WithReason("lane_effort_not_separable")
				}
			}
			return review.LaneResolution{
				Role: role, Execution: execution, Adapter: adapter,
				Model: model, ModelArg: review.ModelArg(model), Effort: effortOverride,
				ModelPassThrough: true, PassThroughHint: c.nearestCatalogKey(model),
			}, nil
		}
		hint := ""
		if near := c.nearestCatalogKey(model); near != "" {
			hint = fmt.Sprintf(" — did you mean %q?", near)
		}
		return review.LaneResolution{}, fault.New(fault.Config, fmt.Sprintf("model %q (%s) not in modelCatalog%s", model, label, hint)).
			WithReason("lane_model_unknown")
	}
	am, ok := entry.Adapters[adapter]
	if !ok {
		return review.LaneResolution{}, fault.New(fault.Config, fmt.Sprintf("model %q has no modelArg for adapter %q (%s)", model, adapter, label)).
			WithReason("lane_model_adapter_unmapped")
	}
	if am.ModelArg == "" {
		return review.LaneResolution{}, fault.New(fault.Config, fmt.Sprintf("model %q has an empty modelArg for adapter %q (%s); configure the model tag (e.g. set REVIEWMESH_OLLAMA_MODEL for the ollama adapter)", model, adapter, label)).
			WithReason("lane_model_arg_empty")
	}

	// Effort precedence: the seat's own, then the per-adapter setting, then the catalog default.
	effort := effortOverride
	if effort == "" {
		effort = am.Effort
	}
	if effort == "" {
		effort = entry.Effort
	}

	// devin-cli's adapter renders a display name and effort into the CLI's slug on every call, and passes
	// a slug through verbatim. The model is checked here only to validate, so a bad name, or a slug given
	// a second effort, fails at configuration time; the lane keeps the configured model argument.
	if adapter == identity.DevinAdapter {
		if rerr := identity.CheckDevinSeat(am.ModelArg, effort); rerr != nil {
			// The library returns a plain error; classify it as a configuration fault here, with the reason
			// code the composed paths give the same condition.
			return review.LaneResolution{}, fault.Wrap(fault.Config, fmt.Sprintf("model %q (%s)", model, label), rerr).
				WithReason("lane_effort_not_separable")
		}
	}
	return review.LaneResolution{
		Role:      role,
		Execution: execution,
		Adapter:   adapter,
		Model:     model,
		ModelArg:  review.ModelArg(am.ModelArg),
		Effort:    effort,
	}, nil
}

// ResolvePanel resolves the ordered blind-primary panel: the invocation's panel when it supplied
// one, else the selected profile's ReviewerSeats.
//
// It refuses, before any spend, an empty panel, one above review.MaxReviewerSeats, a duplicate seat
// identity (which would inflate agreement), and any seat that does not resolve. Seats are never
// dropped or clamped.
func (c Config) ResolvePanel(req ResolveRequest) ([]review.LaneResolution, error) {
	prof, profName, perr := c.requestProfile(req)
	if perr != nil {
		// A composed panel needs no saved profile, unless the call's composed roles are invalid.
		if req.ComposedRoles != nil || len(req.ReviewerPanel) == 0 {
			return nil, perr
		}
		prof = Profile{}
	}

	type seatIn struct {
		adapter, model, effort, execution string
		composed                          bool // written by the caller, so an unknown model passes through
	}
	var seats []seatIn
	if len(req.ReviewerPanel) > 0 {
		for _, s := range req.ReviewerPanel {
			seats = append(seats, seatIn{adapter: s.Adapter, model: s.Model, effort: s.Effort, execution: "adapter", composed: true})
		}
	} else {
		for _, l := range prof.ReviewerSeats() {
			seats = append(seats, seatIn{adapter: l.Adapter, model: l.Model, execution: l.Execution})
		}
	}
	if len(seats) == 0 {
		return nil, fault.New(fault.Config, fmt.Sprintf("profile %q configures no blind primary reviewer: add a `reviewers` panel (1..%d seats) or a `lanes.reviewer`", profName, review.MaxReviewerSeats)).
			WithReason("panel_empty")
	}
	if len(seats) > review.MaxReviewerSeats {
		return nil, fault.New(fault.Config, fmt.Sprintf("reviewer panel has %d seats, exceeding the cap of %d — each seat is a real model CLI, so an unbounded panel is a spend hazard; remove seats rather than expecting the panel to be trimmed (the count is never clamped)", len(seats), review.MaxReviewerSeats)).
			WithReason("panel_too_large")
	}

	// A reviewer override applies only to a one-seat saved panel; anywhere else it is refused, never
	// dropped (see checkOverrides).
	if req.AdapterOverride[review.RoleReviewer] != "" || req.ModelOverride[review.RoleReviewer] != "" {
		if err := reviewerOverrideRefusal(prof, profName, req); err != nil {
			return nil, err
		}
	}

	// Every unresolvable seat is reported in one refusal; resolution spends nothing.
	out := make([]review.LaneResolution, 0, len(seats))
	var failures []error
	for i, s := range seats {
		label := fmt.Sprintf("reviewer seat %d of %d", i+1, len(seats))
		exec := s.execution
		if exec == "" {
			exec = "adapter"
		}
		// `--set reviewer.*` overrides apply only to a one-seat profile panel; applying them to every
		// seat would collapse the panel's independence.
		adapter, model := s.adapter, s.model
		if len(seats) == 1 && len(req.ReviewerPanel) == 0 {
			if ov := req.AdapterOverride[review.RoleReviewer]; ov != "" {
				adapter = ov
			}
			if ov := req.ModelOverride[review.RoleReviewer]; ov != "" {
				model = ov
			}
		}
		res, err := c.resolveSeat(prof, review.RoleReviewer, label, exec, adapter, model, s.effort, req.Available, s.composed, req.ComposedRoles != nil)
		if err != nil {
			failures = append(failures, err)
			continue
		}
		res.SeatID = SeatID(i)
		out = append(out, res)
	}
	if len(failures) > 0 {
		return nil, unresolvableSeats(failures, len(seats))
	}

	// Duplicates are checked after resolution, on what each seat actually sends: the adapter, the model
	// argument and the effort. Two catalog keys, or a key and a pass-through string, that send the same
	// model argument are the same seat.
	// devin-cli renders a display name plus effort into the same selector as the equivalent slug, so its
	// seats are compared on the selector the recipe sends.
	seen := map[string]int{}
	for i, res := range out {
		seat := review.SeatSpec{Adapter: res.Adapter, Model: string(res.ModelArg), Effort: res.Effort}
		if res.Adapter == identity.DevinAdapter {
			if sel, ok := identity.DevinSelector(string(res.ModelArg), res.Effort); ok {
				seat.Model, seat.Effort = sel, ""
			}
		}
		key := seat.Identity()
		if prev, dup := seen[key]; dup {
			p := out[prev]
			return nil, fault.New(fault.Config, fmt.Sprintf(
				"reviewer seats %d and %d are the same identity (adapter=%q modelArg=%q effort=%q; models %q and %q) — an identical seat adds no independent vantage and would double-count as agreement; vary the adapter, model, or effort",
				prev+1, i+1, res.Adapter, res.ModelArg, res.Effort, p.Model, res.Model)).WithReason("panel_duplicate_seat")
		}
		seen[key] = i
	}
	return out, nil
}

// unresolvableSeats folds every seat failure into one refusal whose message lists them all and
// whose reason code is the first failure's.
func unresolvableSeats(failures []error, total int) error {
	var b strings.Builder
	fmt.Fprintf(&b, "%d of %d reviewer seat(s) cannot be resolved. Every blocker is listed so one pass fixes them all:", len(failures), total)
	for _, err := range failures {
		fmt.Fprintf(&b, "\n  - %s", err.Error())
	}
	out := fault.New(fault.Config, b.String())
	if r := fault.ReasonOf(failures[0]); r != "" {
		out = out.WithReason(r)
	}
	return out
}

// SeatID returns the identifier of the i-th (0-based) panel seat: "reviewer" for the first, then
// "reviewer-2", "reviewer-3", ….
func SeatID(i int) string {
	if i == 0 {
		return string(review.RoleReviewer)
	}
	return fmt.Sprintf("%s-%d", review.RoleReviewer, i+1)
}

// requestProfile returns the profile a request resolves against, and its name.
//
// A call-composed request (ComposedRoles non-nil) gets a profile built from its own seats and no
// name: author_remediator runs as the host lane, cross_check, verifier and remediation_worker run only
// when named, and
// nothing is taken from any saved or shipped profile. Every other request selects a saved profile.
func (c Config) requestProfile(req ResolveRequest) (Profile, string, error) {
	if req.ComposedRoles != nil {
		if _, ok := req.ComposedRoles[review.RoleAuthorRemediator]; !ok {
			return Profile{}, "", fault.New(fault.Config, "a composed panel must name author_remediator: it is the host-adjudication seat whose judgment becomes the accepted set, and it is never defaulted").
				WithReason(ReasonCallPanelMissingHost)
		}
		p := Profile{Lanes: map[string]Lane{}}
		for role, seat := range req.ComposedRoles {
			execution := "adapter"
			switch role {
			case review.RoleAuthorRemediator:
				execution = "host"
			case review.RoleCrossCheck, review.RoleVerifier, review.RoleRemediationWorker:
			default:
				return Profile{}, "", fault.New(fault.Config, fmt.Sprintf("a composed panel cannot name role %q as a single seat; reviewers are the panel itself, and the single seats are author_remediator, cross_check, verifier and remediation_worker", role)).
					WithReason(ReasonCallPanelRoleInvalid)
			}
			p.Lanes[string(role)] = Lane{Execution: execution, Adapter: seat.Adapter, Model: seat.Model}
		}
		return p, "", nil
	}
	name := c.selectProfile(req.Profile)
	prof, ok := c.Profiles[name]
	// The hidden fake profile resolves only under the internal test gate; otherwise it is unknown.
	if ok && IsHiddenProfile(name) && !fake.Enabled() {
		ok = false
	}
	if !ok {
		return Profile{}, name, fault.New(fault.Config, fmt.Sprintf("profile %q not found in config%s", name, ProfileNotFoundGuidance(name))).
			WithReason("profile_not_found")
	}
	return prof, name, nil
}

// selectProfile returns the invocation's profile, else `defaultProfile`. A layer cannot clear
// `defaultProfile` (an empty value does not override a lower layer's), so the seed's `default` holds
// when no layer names another.
func (c Config) selectProfile(invocation string) string {
	if invocation != "" {
		return invocation
	}
	return c.DefaultProfile
}

// firstAvailableAdapter returns the first adapter in pref that is configured, enabled and, when
// available is non-nil, runnable. It is used only when a lane names no adapter.
func firstAvailableAdapter(c Config, pref []string, available map[string]bool) string {
	for _, name := range pref {
		a, ok := c.Adapters[name]
		if !ok || !a.IsEnabled() {
			continue
		}
		if available != nil && !available[name] {
			continue
		}
		return name
	}
	return ""
}

func sortedLaneNames(lanes map[string]Lane) []string {
	names := make([]string, 0, len(lanes))
	for n := range lanes {
		names = append(names, n)
	}
	sort.Strings(names)
	return names
}
