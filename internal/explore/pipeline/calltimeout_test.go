package pipeline

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/Tim-Butterfield/aimesh/internal/calllabel"
	"github.com/Tim-Butterfield/aimesh/internal/calltimeout"
	"github.com/Tim-Butterfield/modelcall"

	"github.com/Tim-Butterfield/aimesh/internal/explore/model/fake"
	"github.com/Tim-Butterfield/aimesh/internal/explore/schema"
)

// timingOut stands in for an adapter whose explore call runs for its whole per-call limit and is killed by
// its own watchdog, reporting it the way modelcall's adapters do. after is how long the call runs.
type timingOut struct {
	inner modelcall.Adapter
	after time.Duration
}

func (a timingOut) Name() string              { return a.inner.Name() }
func (a timingOut) Available() (bool, string) { return a.inner.Available() }
func (a timingOut) Invoke(ctx context.Context, c modelcall.Call) (modelcall.Result, error) {
	if calllabel.Phase(ctx) != schema.PhaseExplore {
		return a.inner.Invoke(ctx, c)
	}
	time.Sleep(a.after)
	return modelcall.Result{ExitCode: modelcall.ExitCodeTimeout, Signal: modelcall.SignalTimeout},
		fmt.Errorf("%s: timed out after %s: %w", a.inner.Name(), a.after, context.DeadlineExceeded)
}

// An explorer whose call runs out the per-call limit is dropped with a reason that names the limit, the
// options that raise it, and the explorer's effort.
func TestRun_CallTimeoutDrop_NamesTheLimitAndHowToRaiseIt(t *testing.T) {
	const limit = 30 * time.Millisecond
	reg, plan := panelOf(t, []fake.Scenario{fake.Valid, fake.Valid, fake.Valid}, fake.Valid)
	reg["explorer-A"] = timingOut{inner: reg["explorer-A"], after: limit}
	res, err := Run(context.Background(), reg, plan, schema.RawTask{Purpose: "explore X", Criteria: []string{"c1"}}, Options{CallTimeout: limit}, nil)
	if err != nil {
		t.Fatalf("run: %v", err)
	}
	if len(res.Dropped) != 1 {
		t.Fatalf("want one drop, got %+v", res.Dropped)
	}
	reason := res.Dropped[0].Reason
	for _, want := range []string{"timed out after", "per-call limit " + limit.String(), "--call-timeout", "callTimeoutSeconds", `effort, currently "high"`} {
		if !strings.Contains(reason, want) {
			t.Errorf("drop reason missing %q: %s", want, reason)
		}
	}
	if res.CallTimeoutSeconds != 0 {
		t.Errorf("a sub-second limit records %d whole seconds, want 0", res.CallTimeoutSeconds)
	}
}

// A deadline that fired before the per-call limit (an adapter's own shorter deadline, such as an ACP
// agent's startup stall) is not attributed to the limit.
func TestRun_ShorterDeadline_IsNotBlamedOnTheCallLimit(t *testing.T) {
	reg, plan := panelOf(t, []fake.Scenario{fake.Valid, fake.Valid, fake.Valid}, fake.Valid)
	reg["explorer-A"] = timingOut{inner: reg["explorer-A"], after: 0}
	res, err := Run(context.Background(), reg, plan, schema.RawTask{Purpose: "explore X", Criteria: []string{"c1"}}, Options{}, nil)
	if err != nil {
		t.Fatalf("run: %v", err)
	}
	if len(res.Dropped) != 1 || strings.Contains(res.Dropped[0].Reason, "per-call limit") {
		t.Errorf("drop reason must not cite the per-call limit: %+v", res.Dropped)
	}
	if res.CallTimeoutSeconds != int(calltimeout.Default/time.Second) {
		t.Errorf("CallTimeoutSeconds = %d, want the default %d", res.CallTimeoutSeconds, int(calltimeout.Default/time.Second))
	}
}

func TestCallLimitAdvice_NamesDefaultEffort(t *testing.T) {
	if got := callLimitAdvice(calltimeout.Default, ""); !strings.Contains(got, `currently "default"`) || !strings.Contains(got, "10m0s") {
		t.Errorf("advice = %q", got)
	}
}
