package fake

import (
	"context"
	"errors"
	"sync"
	"testing"

	"github.com/Tim-Butterfield/modelcall"
)

// A non-zero exit records the requested identity, as a real adapter's does.
func TestExitError_RecordsTheRequestedIdentity(t *testing.T) {
	res, err := New(ExitError).Invoke(context.Background(), modelcall.Call{Model: "m", Prompt: "p"})
	if err != nil {
		t.Fatalf("ExitError returned a Go error: %v", err)
	}
	if res.ExitCode != 1 || res.Identity.Requested() != "m" {
		t.Errorf("exit = %d, requested = %q; want 1 and %q", res.ExitCode, res.Identity.Requested(), "m")
	}
}

// A timeout wraps context.DeadlineExceeded, as the adapter contract states.
func TestTimeout_WrapsDeadlineExceeded(t *testing.T) {
	res, err := New(Timeout).Invoke(context.Background(), modelcall.Call{Model: "m", Prompt: "p"})
	if !errors.Is(err, context.DeadlineExceeded) || res.ExitCode != modelcall.ExitCodeTimeout {
		t.Errorf("timeout = %d, %v; want %d wrapping context.DeadlineExceeded", res.ExitCode, err, modelcall.ExitCodeTimeout)
	}
}

// One instance may serve parallel seats; run under -race.
func TestInvoke_ConcurrentCallsAreSafe(t *testing.T) {
	a := New(Churn)
	var wg sync.WaitGroup
	for range 8 {
		wg.Go(func() {
			_, _ = a.Invoke(context.Background(), modelcall.Call{Model: "m", Prompt: "p"})
		})
	}
	wg.Wait()
	if got := a.n.Load(); got != 8 {
		t.Errorf("call count = %d, want 8", got)
	}
}
