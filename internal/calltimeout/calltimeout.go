// Package calltimeout is the per-call time limit both apps share: its bounds, the validation every
// surface applies to a requested value, and the test for a call that ran the limit out.
//
// The limit bounds each single model call of a run. An app builds its adapter registry with it
// (modelcall's Call carries no per-call timeout), and every surface validates a requested value here:
// the CLI's `--call-timeout` with Check, and `callTimeoutSeconds` on MCP and ACP with CheckSeconds.
package calltimeout

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/Tim-Butterfield/modelcall"
)

const (
	// Default is the per-call limit when a run requests none.
	Default = 10 * time.Minute
	// Max is the largest per-call limit a run may request.
	Max = 2 * time.Hour
)

// Hint names the options that raise the limit, for the advice a timed-out call carries.
const Hint = "raise it with --call-timeout (CLI) or callTimeoutSeconds (MCP/ACP)"

// Check reports whether d is an acceptable requested per-call limit: a whole number of seconds from 1s
// to Max. An unacceptable value is refused, never clamped.
func Check(d time.Duration) error {
	if d < time.Second || d > Max {
		return fmt.Errorf("must be between 1s and %s (got %s)", Max, d)
	}
	if d%time.Second != 0 {
		return fmt.Errorf("must be a whole number of seconds (got %s)", d)
	}
	return nil
}

// CheckSeconds validates a per-call limit requested in whole seconds over MCP or ACP, where the wire
// field is named field, against the same bounds as Check and the server's whole-run budget. nil means
// none was requested and returns 0, the default. A limit above the run budget is refused: the run would
// be cut off by the budget before any call could use the longer limit.
func CheckSeconds(secs *int, turnBudget time.Duration, field string) (time.Duration, error) {
	if secs == nil {
		return 0, nil
	}
	maxSecs := int(Max / time.Second)
	// The bound is checked on the integer before converting, so a huge value cannot overflow into range.
	if *secs < 1 || *secs > maxSecs {
		return 0, fmt.Errorf("%s must be between 1 and %d (got %d) — it is the limit, in seconds, for each single model call; omit it for the default of %d",
			field, maxSecs, *secs, int(Default/time.Second))
	}
	d := time.Duration(*secs) * time.Second
	if d > turnBudget {
		return 0, fmt.Errorf("%s is %d, which exceeds this server's whole-run budget of %d seconds — the run would be cut off before a call could use the longer limit; the operator raises the budget with the server's --turn-timeout launch flag",
			field, *secs, int(turnBudget/time.Second))
	}
	return d, nil
}

// Effective returns the limit a run's adapters are built with: d, or Default when d is unset.
func Effective(d time.Duration) time.Duration {
	if d > 0 {
		return d
	}
	return Default
}

// Hit reports whether a failed call was ended by the adapter's own per-call deadline: the error is a
// deadline, the run's context is still live (so the deadline was not the caller's), the adapter reported
// its timeout exit code, and the call ran for the whole limit. The last condition separates the per-call
// limit from an adapter's shorter internal deadlines, such as an ACP agent's startup stall.
func Hit(ctx context.Context, err error, r modelcall.Result, elapsed, limit time.Duration) bool {
	return err != nil && errors.Is(err, context.DeadlineExceeded) && ctx.Err() == nil &&
		r.ExitCode == modelcall.ExitCodeTimeout && elapsed >= limit
}
