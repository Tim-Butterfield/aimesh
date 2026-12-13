package mcp

import (
	"sync"
	"testing"

	"github.com/Tim-Butterfield/aimesh/internal/fault"
)

// The registry's reservation is where applying an accepted set at most once is decided; these tests
// exercise it directly rather than through goroutine scheduling at the transport.

// Many goroutines reserve one source run; exactly one is admitted and the rest receive the winner.
func TestRegistry_ReserveIsAtomicPerSourceRun(t *testing.T) {
	const callers = 64
	rg := newRegistry()
	var start sync.WaitGroup
	var done sync.WaitGroup
	start.Add(1)
	var mu sync.Mutex
	var winners, attached int
	var winnerID string
	for i := range callers {
		done.Add(1)
		go func(i int) {
			defer done.Done()
			start.Wait()
			rec, prior, err := rg.reserve(runIDFor(i), toolRemediate, "apply", "", "", "source-run", func() {})
			mu.Lock()
			defer mu.Unlock()
			switch {
			case err != nil:
				t.Errorf("caller %d refused: %v", i, err)
			case rec != nil && prior != nil:
				t.Errorf("caller %d got BOTH a new run and a prior one", i)
			case rec != nil:
				winners++
				winnerID = rec.ID
			case prior != nil:
				attached++
			default:
				t.Errorf("caller %d got neither a run nor a prior", i)
			}
		}(i)
	}
	start.Done()
	done.Wait()
	if winners != 1 {
		t.Fatalf("%d write windows opened for one source run, want exactly 1", winners)
	}
	if attached != callers-1 {
		t.Fatalf("%d callers attached, want %d", attached, callers-1)
	}
	if got, _ := rg.existingForSource("source-run", "apply"); got == nil || got.ID != winnerID {
		t.Fatalf("the source run does not resolve to the winner (%v)", got)
	}
}

// The same property for the idempotency key.
func TestRegistry_ReserveIsAtomicPerKey(t *testing.T) {
	const callers = 32
	rg := newRegistry()
	var start sync.WaitGroup
	var done sync.WaitGroup
	start.Add(1)
	var mu sync.Mutex
	winners := 0
	for i := range callers {
		done.Add(1)
		go func(i int) {
			defer done.Done()
			start.Wait()
			rec, _, err := rg.reserve(runIDFor(i), toolRemediate, "apply", "same-key", "d", "", func() {})
			if err != nil {
				t.Errorf("caller %d refused: %v", i, err)
				return
			}
			if rec != nil {
				mu.Lock()
				winners++
				mu.Unlock()
			}
		}(i)
	}
	start.Done()
	done.Wait()
	if winners != 1 {
		t.Fatalf("%d runs started for one idempotency key, want exactly 1", winners)
	}
}

// finishedRemediation admits a remediation of source in mode and finishes it in state, with a receipt
// saying whether it committed.
func finishedRemediation(t *testing.T, rg *registry, id, mode, state string, committed bool) *record {
	t.Helper()
	rec, prior, err := rg.reserve(id, toolRemediate, mode, "", "", "source-run", func() {})
	if err != nil || prior != nil || rec == nil {
		t.Fatalf("reserve %s: rec=%v prior=%v err=%v", id, rec, prior, err)
	}
	rec.finish(state, map[string]any{"receipt": map[string]any{"committed": committed}}, "", state != StateComplete)
	return rec
}

// A finished patch does not hold the source run, so the documented patch-then-apply flow runs the apply.
func TestRegistry_APatchDoesNotBlockTheApplyAfterIt(t *testing.T) {
	rg := newRegistry()
	finishedRemediation(t, rg, "run-patch", "patch", StateComplete, false)
	rec, prior, err := rg.reserve("run-apply", toolRemediate, "apply", "", "", "source-run", func() {})
	if err != nil || prior != nil || rec == nil {
		t.Fatalf("the apply after a patch was not admitted: rec=%v prior=%v err=%v", rec, prior, err)
	}
	// A retry of the patch now attaches to nothing of its mode and runs again; it writes no project content.
	if got, _ := rg.existingForSource("source-run", "apply"); got == nil || got.ID != "run-apply" {
		t.Fatalf("the running apply does not hold the source run for an apply retry: %v", got)
	}
}

// A remediation that halted without committing does not hold the source run, so it can be retried.
func TestRegistry_AHaltedRemediationCanBeRetried(t *testing.T) {
	for _, state := range []string{StateHalted, StateCancelled} {
		rg := newRegistry()
		finishedRemediation(t, rg, "run-1", "apply", state, false)
		rec, prior, err := rg.reserve("run-2", toolRemediate, "apply", "", "", "source-run", func() {})
		if err != nil || prior != nil || rec == nil {
			t.Fatalf("%s: the retry was not admitted: rec=%v prior=%v err=%v", state, rec, prior, err)
		}
	}
}

// A committed apply still holds the source run: a retry gets the original receipt, never a second write.
func TestRegistry_ACommittedApplyHoldsTheSourceRun(t *testing.T) {
	rg := newRegistry()
	first := finishedRemediation(t, rg, "run-1", "apply", StateComplete, true)
	rec, prior, err := rg.reserve("run-2", toolRemediate, "apply", "", "", "source-run", func() {})
	if err != nil || rec != nil || prior != first {
		t.Fatalf("a retry after a committed apply was not attached to it: rec=%v prior=%v err=%v", rec, prior, err)
	}
}

// While a remediation of one mode runs, a request of the other mode is refused by reason code rather
// than answered with the running one's receipt.
func TestRegistry_AModeMismatchWhileRunningIsRefused(t *testing.T) {
	rg := newRegistry()
	if _, _, err := rg.reserve("run-1", toolRemediate, "patch", "", "", "source-run", func() {}); err != nil {
		t.Fatal(err)
	}
	rec, prior, err := rg.reserve("run-2", toolRemediate, "apply", "", "", "source-run", func() {})
	if rec != nil || prior != nil || fault.ReasonOf(err) != ReasonSourceRunBusy {
		t.Fatalf("rec=%v prior=%v err=%v, want a %s refusal", rec, prior, err, ReasonSourceRunBusy)
	}
}

// An idempotency key reused by another tool or with other arguments is refused, not answered with the
// first call's result.
func TestRegistry_AReusedKeyWithDifferentArgumentsIsRefused(t *testing.T) {
	rg := newRegistry()
	if _, _, err := rg.reserve("run-1", toolReport, "report", "k", "digest-a", "", func() {}); err != nil {
		t.Fatal(err)
	}
	if _, prior, err := rg.reserve("run-2", toolReport, "report", "k", "digest-a", "", func() {}); err != nil || prior == nil {
		t.Fatalf("an identical retry must attach: prior=%v err=%v", prior, err)
	}
	for _, tc := range []struct{ tool, digest string }{{toolRemediate, "digest-a"}, {toolReport, "digest-b"}} {
		rec, prior, err := rg.reserve("run-3", tc.tool, "report", "k", tc.digest, "", func() {})
		if rec != nil || prior != nil || err == nil {
			t.Errorf("%s/%s: rec=%v prior=%v err=%v, want a refusal", tc.tool, tc.digest, rec, prior, err)
		}
	}
}

func runIDFor(i int) string { return "run-" + string(rune('a'+i%26)) + string(rune('a'+i/26)) }
