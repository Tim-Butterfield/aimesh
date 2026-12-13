package pipeline

import (
	"fmt"
	"time"

	"github.com/Tim-Butterfield/aimesh/internal/calltimeout"
)

// The per-call time limit bounds each single model call of an exploration. Its bounds, validation and
// timeout test are internal/calltimeout's, shared with review; this file holds what is explore's own.

// EffectiveCallTimeout returns the per-call limit the run's adapters were built with: o.CallTimeout, or
// calltimeout.Default when it is unset.
func (o Options) EffectiveCallTimeout() time.Duration {
	return calltimeout.Effective(o.CallTimeout)
}

// callLimitAdvice is appended to the drop reason of an explorer whose call ran out the per-call limit.
func callLimitAdvice(limit time.Duration, effort string) string {
	if effort == "" {
		effort = "default"
	}
	return fmt.Sprintf(" (per-call limit %s; %s, or lower this explorer's effort, currently %q)", limit, calltimeout.Hint, effort)
}
