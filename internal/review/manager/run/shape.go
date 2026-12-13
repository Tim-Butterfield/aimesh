package run

import (
	"time"

	"github.com/Tim-Butterfield/aimesh/internal/review"
	"github.com/Tim-Butterfield/aimesh/internal/workspace"
)

// callAttempts is how many times one analysis or adjudication call can be made: the call and its one
// corrective retry on a result that does not parse (runSemanticPass, hostAdjudicationCall).
const callAttempts = 2

// shapeOf computes what this run would do, for a dry run to disclose (see review.RunShape). It uses
// the already-resolved plan and panel. It fails on the same round-budget error and containment refusal
// the real run would hit.
func (m *Manager) shapeOf(req Request, plan review.RunPlan, seats []review.LaneResolution, maxOuter int) (review.RunShape, error) {
	maxInner := 1
	if m.Cfg.Review.MaxInnerIterations != nil && *m.Cfg.Review.MaxInnerIterations > 0 {
		maxInner = *m.Cfg.Review.MaxInnerIterations
	}
	// The same round budget the real cycle builds.
	budget, berr := newPanelBudget(m.Cfg.Review.MaxPanelRounds, maxInner, len(seats))
	if berr != nil {
		return review.RunShape{}, berr
	}

	shape := review.RunShape{
		Mode:        plan.Mode,
		Surface:     plan.Surface,
		MaxParallel: req.MaxParallel,
		// The limit this manager's registry was built with (see forCall).
		CallTimeoutSeconds: int(m.callTimeout / time.Second),
		PanelRounds:        budget.total,
		Writes:             plan.Mode == review.ModePatch || plan.Mode == review.ModeApply,
	}
	for _, s := range seats {
		shape.Seats = append(shape.Seats, review.ShapeSeat{
			SeatID: s.SeatID, Adapter: s.Adapter, Model: s.Model, Effort: s.Effort,
		})
	}
	// RoleReviewer aliases the panel's first seat in the role map (see review.RunPlan), so skip it to
	// avoid listing seat 1 twice.
	for _, role := range sortedRoles(plan.Lanes) {
		if role == review.RoleReviewer {
			continue
		}
		l := plan.Lanes[role]
		shape.Lanes = append(shape.Lanes, review.ShapeLane{
			Role: role, Execution: l.Execution, Adapter: l.Adapter, Model: l.Model, Effort: l.Effort,
		})
	}

	shape.SkippedSteps = review.SkippedOptionalSteps(plan)
	shape.Egress = shapeEgress(shape.Seats, shape.Lanes)

	// Host adjudication costs a call only with a non-fake host lane; otherwise adjudicate decides in
	// process.
	hostLane, hasHost := plan.Lanes[review.RoleAuthorRemediator]
	hostCall := 0
	if hasHost && hostLane.Adapter != "fake" {
		hostCall = 1
	}
	shape.DeterministicHost = hostCall == 0
	_, hasCC := plan.Lanes[review.RoleCrossCheck]
	_, hasVerifier := plan.Lanes[review.RoleVerifier]

	// Floor: every seat runs one round, every informed lane runs once, and no adjudication call is
	// needed.
	cycleMin := len(seats)
	// Ceiling: the panel spends its whole round budget, every lane's output needs a host
	// adjudication, and every one of those calls takes its corrective retry (callAttempts).
	adjMax := callAttempts * hostCall
	cycleMax := callAttempts*budget.total + adjMax
	if req.IncludeHostReview && hasHost {
		cycleMin++
		cycleMax += callAttempts + adjMax
	}
	if hasCC {
		cycleMin++
		cycleMax += callAttempts + adjMax
	}
	if hasVerifier {
		cycleMin++
		cycleMax += callAttempts + adjMax
	}

	// Report and patch commit nothing, so the outer cycle breaks after one pass whatever
	// maxOuterCycles says. Only apply can iterate.
	shape.OuterCycles = 1
	if plan.Mode == review.ModeApply {
		shape.OuterCycles = maxOuter
	}

	// Run-level calls outside the cycle: the final self-critique, only when something was dismissed.
	runLevelMax := adjMax
	// Per-finding remediation calls on a write run are not counted: their number follows the accepted
	// findings, which only the run itself learns.

	// Readiness probes always run when enabled, so they count in both bounds.
	if req.VerifyReadiness {
		shape.ReadinessProbes = len(probeTargets(plan, seats))
	}
	shape.MinModelCalls = cycleMin + shape.ReadinessProbes
	shape.MaxModelCalls = shape.OuterCycles*cycleMax + runLevelMax + shape.ReadinessProbes

	// Preview the payload the calls would carry by walking the live tree under the collector's rules,
	// copying nothing. The protected-path waiver and the workspace overrides are passed so the preview
	// matches the real run.
	pay, perr := workspace.PreviewPayloadWith(req.Workspace, req.ProtectedWaivers, req.exclusions)
	if perr != nil {
		return review.RunShape{}, collectFault(perr)
	}
	shape.Payload = payloadOf(scopedPayload(pay, req.scopeFiles))
	return shape, nil
}

// payloadOf projects the workspace preview into the shape, with paths sorted so dry runs are
// comparable.
func payloadOf(p workspace.Payload) review.ShapePayload {
	out := review.ShapePayload{Files: len(p.Files), Bytes: p.TotalBytes, Paths: []string{}}
	for _, f := range p.SortedFiles() {
		out.Paths = append(out.Paths, f.Path)
	}
	for _, c := range p.Withheld {
		out.Withheld = append(out.Withheld, c.String())
	}
	return out
}
