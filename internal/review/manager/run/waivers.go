package run

import (
	"time"

	"github.com/Tim-Butterfield/aimesh/internal/audit"
	"github.com/Tim-Butterfield/aimesh/internal/fault"
	"github.com/Tim-Butterfield/aimesh/internal/scope"
)

// EventProtectedPathWaivers is the audit event that records the protected-path waivers in force for
// a run.
const EventProtectedPathWaivers = "protected_path_waivers"

// ValidateWaivers resolves operator-named protected-path waivers with scope.ParseWaivers and returns
// their canonical forms. A refusal is a usage fault carrying the scope reason, so every surface
// refuses the same waiver with the same code and message. roots are the roots the waivers must lie
// inside: the workspace for a CLI run, the --root ceiling for a server (none means no containment
// check; a run then applies only the waivers inside its own roots).
func ValidateWaivers(paths, roots []string) ([]string, error) {
	out, err := scope.ParseWaivers(paths, roots)
	if err != nil {
		reason := string(scope.ReasonUnresolvable)
		if d, ok := scope.AsDenial(err); ok {
			reason = string(d.Reason)
		}
		return nil, fault.Wrap(fault.Usage, scope.WaiverFlag, err).WithReason(reason)
	}
	return out, nil
}

// recordWaivers records the waivers in force on the run's event log; with none it records nothing.
func recordWaivers(run *audit.Run, at time.Time, waivers []string) {
	if len(waivers) == 0 {
		return
	}
	_ = run.Event(at, "warn", EventProtectedPathWaivers,
		"operator protected-path waivers in force: writes at or under these paths may change agent and IDE configuration; secrets, .git and aimesh's state directory stay refused",
		map[string]any{"paths": waivers})
}
