package run

import (
	"fmt"
	"time"

	"github.com/Tim-Butterfield/aimesh/internal/audit"
	"github.com/Tim-Butterfield/aimesh/internal/fault"
	"github.com/Tim-Butterfield/aimesh/internal/workspace"
)

// ReasonWorkspaceOverridesConflict refuses a fromRun remediation whose per-call workspace overrides
// differ from the ones its source run recorded: a write must see the files the review was shown.
const ReasonWorkspaceOverridesConflict = "workspace_overrides_conflict"

// EventWorkspaceOverrides is the audit event that records the workspace overrides a run used.
const EventWorkspaceOverrides = "workspace_overrides"

// overrideFault turns a refused override into a usage fault carrying its reason code, so every surface
// refuses the same entry with the same code.
func overrideFault(err error) error {
	reason := workspace.ReasonOverridePathInvalid
	if oe, ok := workspace.AsOverrideError(err); ok {
		reason = oe.Reason
	}
	return fault.Wrap(fault.Usage, "workspace overrides", err).WithReason(reason)
}

// CheckWorkspaceOverrides normalizes overrides without consulting the filesystem (see
// workspace.NormalizeOverrides). A surface uses it before it knows the workspace, such as before
// materializing inline content.
func CheckWorkspaceOverrides(o workspace.Overrides) (workspace.Overrides, error) {
	n, err := workspace.NormalizeOverrides(o)
	if err != nil {
		return workspace.Overrides{}, overrideFault(err)
	}
	return n, nil
}

// ValidateWorkspaceOverrides normalizes overrides and requires every entry to exist under root (see
// workspace.ValidateOverrides).
func ValidateWorkspaceOverrides(root string, o workspace.Overrides) (workspace.Overrides, error) {
	n, err := workspace.ValidateOverrides(root, o)
	if err != nil {
		return workspace.Overrides{}, overrideFault(err)
	}
	return n, nil
}

// CheckRecordedWorkspaceOverrides reconciles a fromRun remediation's per-call overrides with the ones
// its source run recorded. The remediation always uses the recorded ones; a per-call value is accepted
// only when it is the same, and refused otherwise rather than silently ignored. nil means none was
// given.
func CheckRecordedWorkspaceOverrides(recorded workspace.Overrides, perCall *workspace.Overrides) error {
	if perCall == nil {
		return nil
	}
	n, err := CheckWorkspaceOverrides(*perCall)
	if err != nil {
		return err
	}
	if n.Equal(recorded) {
		return nil
	}
	return fault.New(fault.Usage, fmt.Sprintf(
		"workspace overrides %s differ from the ones the source run reviewed under (%s). A remediation writes only what that review was shown, so it always uses the source run's overrides; omit them, or run a fresh review with the overrides you want",
		describeOverrides(n), describeOverrides(recorded))).WithReason(ReasonWorkspaceOverridesConflict)
}

func describeOverrides(o workspace.Overrides) string {
	return fmt.Sprintf("include=%q exclude=%q", o.Include, o.Exclude)
}

// effectiveWorkspaceOverrides merges the configuration's workspace section with the invocation's: a
// list the invocation sets (including an empty one) replaces the configured list.
func (m *Manager) effectiveWorkspaceOverrides(req Request) workspace.Overrides {
	ov := m.Cfg.Workspace.Overrides()
	if req.WorkspaceOverrides != nil {
		if req.WorkspaceOverrides.Include != nil {
			ov.Include = req.WorkspaceOverrides.Include
		}
		if req.WorkspaceOverrides.Exclude != nil {
			ov.Exclude = req.WorkspaceOverrides.Exclude
		}
	}
	return ov
}

// recordWorkspaceOverrides records the overrides in force on the run's event log; with none it records
// nothing.
func recordWorkspaceOverrides(run *audit.Run, at time.Time, o workspace.Overrides) {
	if o.Empty() {
		return
	}
	_ = run.Event(at, "info", EventWorkspaceOverrides,
		"workspace overrides in force: include re-includes generic build and dependency directories, exclude narrows what reviewers are shown",
		map[string]any{"include": o.Include, "exclude": o.Exclude})
}
