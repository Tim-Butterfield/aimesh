package pipeline

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/Tim-Butterfield/aimesh/internal/calllabel"
	"github.com/Tim-Butterfield/aimesh/internal/fault"
	"github.com/Tim-Butterfield/modelcall"

	"github.com/Tim-Butterfield/aimesh/internal/explore/model/fake"
	"github.com/Tim-Butterfield/aimesh/internal/explore/schema"
)

// A collator whose pre-flight call exits non-zero (modelcall reports that with a nil error) halts as an
// adapter fault before any explorer is paid for, carrying modelcall's signal.
func TestPreflight_NonZeroExit_HaltsBeforeFanout(t *testing.T) {
	reg, plan := panelOf(t, []fake.Scenario{fake.Valid, fake.Valid}, fake.Valid)
	a := counted(reg["explorer-A"])
	reg["explorer-A"] = a
	reg["collator"] = exitingAdapter{signal: modelcall.SignalLoginRequired}
	_, err := Run(context.Background(), reg, plan, schema.RawTask{Purpose: "explore X", Criteria: []string{"c1"}}, Options{}, nil)
	if fault.CodeOf(err) != fault.Adapter || fault.ReasonOf(err) != "adapter_exited_nonzero" {
		t.Fatalf("want an adapter fault with reason adapter_exited_nonzero, got %v (code %d, reason %q)", err, fault.CodeOf(err), fault.ReasonOf(err))
	}
	if fault.SignalOf(err) != string(modelcall.SignalLoginRequired) {
		t.Errorf("signal = %q, want %q", fault.SignalOf(err), modelcall.SignalLoginRequired)
	}
	if n := a.count(schema.PhaseExplore); n != 0 {
		t.Errorf("an explorer was called %d time(s) — the pre-flight halt must precede the fan-out", n)
	}
}

// exitingAdapter exits non-zero with a nil error on every call, as a logged-out CLI does.
type exitingAdapter struct{ signal modelcall.Signal }

func (exitingAdapter) Name() string              { return "collator" }
func (exitingAdapter) Available() (bool, string) { return true, "found" }
func (e exitingAdapter) Invoke(context.Context, modelcall.Call) (modelcall.Result, error) {
	return modelcall.Result{ExitCode: 1, Stderr: []byte("not logged in"), Signal: e.signal}, nil
}

// exitAfterPreflight passes the pre-flight and then exits non-zero with a nil error.
type exitAfterPreflight struct{ inner modelcall.Adapter }

func (e exitAfterPreflight) Name() string              { return e.inner.Name() }
func (e exitAfterPreflight) Available() (bool, string) { return e.inner.Available() }
func (e exitAfterPreflight) Invoke(ctx context.Context, call modelcall.Call) (modelcall.Result, error) {
	if calllabel.Phase(ctx) == schema.PhasePreflight {
		return e.inner.Invoke(ctx, call)
	}
	return modelcall.Result{ExitCode: 1, Stderr: []byte("HTTP 429: quota exhausted"), Signal: modelcall.SignalQuotaExhausted}, nil
}

// A collator whose synthesis call exits non-zero halts as an adapter fault, with the degraded artifact.
func TestCollator_NonZeroExit_HaltsAsAdapterFault(t *testing.T) {
	reg, plan := panelOf(t, []fake.Scenario{fake.Valid, fake.Valid}, fake.Valid)
	reg["collator"] = exitAfterPreflight{fake.New("collator", "C", fake.Valid)}
	res, err := Run(context.Background(), reg, plan, schema.RawTask{Purpose: "explore X", Criteria: []string{"c1"}}, Options{}, nil)
	if fault.CodeOf(err) != fault.Adapter || fault.ReasonOf(err) != "adapter_exited_nonzero" {
		t.Fatalf("want an adapter fault with reason adapter_exited_nonzero, got %v", err)
	}
	if res.Degraded == nil || res.Degraded.Reason != schema.DegradedCollatorUnavailable {
		t.Errorf("the degraded artifact must be emitted as collator-unavailable: %+v", res.Degraded)
	}
}

// bareAbstainer answers every explore call with only {"abstain": true}, as the prompt invites.
type bareAbstainer struct{ inner modelcall.Adapter }

func (b bareAbstainer) Name() string              { return b.inner.Name() }
func (b bareAbstainer) Available() (bool, string) { return b.inner.Available() }
func (b bareAbstainer) Invoke(ctx context.Context, call modelcall.Call) (modelcall.Result, error) {
	r, err := b.inner.Invoke(ctx, call)
	if err == nil && calllabel.Phase(ctx) == schema.PhaseExplore {
		r.Stdout, r.Payload = []byte(`{"abstain": true}`), nil
	}
	return r, err
}

// A bare abstention is a deliberate abstention, not a schema-invalid drop.
func TestRun_BareAbstention_IsNotADrop(t *testing.T) {
	reg, plan := panelOf(t, []fake.Scenario{fake.Valid, fake.Valid, fake.Valid}, fake.Valid)
	reg["explorer-C"] = bareAbstainer{reg["explorer-C"]}
	res, err := Run(context.Background(), reg, plan, schema.RawTask{Purpose: "explore X", Criteria: []string{"c1"}}, Options{}, nil)
	if err != nil {
		t.Fatalf("run: %v", err)
	}
	if len(res.Dropped) != 0 {
		t.Errorf("a bare abstention must not be dropped: %+v", res.Dropped)
	}
	if res.Panel.Outcome.DeliberateAbstention != 1 || res.Panel.Outcome.TechnicalAbsence != 0 {
		t.Errorf("outcome = %+v, want one deliberate abstention and no technical absence", res.Panel.Outcome)
	}
}

// cancellingAdapter cancels the run while its explore call is in flight.
type cancellingAdapter struct {
	inner  modelcall.Adapter
	cancel context.CancelFunc
}

func (c cancellingAdapter) Name() string              { return c.inner.Name() }
func (c cancellingAdapter) Available() (bool, string) { return c.inner.Available() }
func (c cancellingAdapter) Invoke(ctx context.Context, call modelcall.Call) (modelcall.Result, error) {
	if calllabel.Phase(ctx) == schema.PhaseExplore {
		c.cancel()
		return modelcall.Result{}, ctx.Err()
	}
	return c.inner.Invoke(ctx, call)
}

// stallingAdapter blocks its synthesize call until the run's context ends.
type stallingAdapter struct{ inner modelcall.Adapter }

func (s stallingAdapter) Name() string              { return s.inner.Name() }
func (s stallingAdapter) Available() (bool, string) { return s.inner.Available() }
func (s stallingAdapter) Invoke(ctx context.Context, call modelcall.Call) (modelcall.Result, error) {
	if calllabel.Phase(ctx) == schema.PhaseSynthesize {
		<-ctx.Done()
		return modelcall.Result{}, ctx.Err()
	}
	return s.inner.Invoke(ctx, call)
}

// A run whose turn budget runs out after the fan-out halts as a turn timeout, not as a cancellation, and
// keeps the degraded artifact of what the fan-out gathered.
func TestRun_TurnTimeoutAfterFanout_IsNotACancellation(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	reg, plan := panelOf(t, []fake.Scenario{fake.Valid, fake.Valid}, fake.Valid)
	reg[plan.Collator.Adapter] = stallingAdapter{inner: reg[plan.Collator.Adapter]}
	res, err := Run(ctx, reg, plan, schema.RawTask{Purpose: "explore X", Criteria: []string{"c1"}}, Options{}, nil)
	if isCancelled(err) || fault.ReasonOf(err) != ReasonTurnTimeout {
		t.Fatalf("want a turn-timeout halt, got reason %q: %v", fault.ReasonOf(err), err)
	}
	if res.Degraded == nil || res.Degraded.Reason != schema.DegradedTurnTimeout {
		t.Errorf("a turn timeout after the fan-out must keep a degraded artifact, got %+v", res.Degraded)
	}
}

// A run cancelled during the fan-out halts as cancelled, not as a panel short of explorers, and no
// identity-halt artifact is built.
func TestRun_CancelledDuringFanout_HaltsAsCancelled(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	reg, plan := panelOf(t, []fake.Scenario{fake.Valid, fake.Valid}, fake.Valid)
	reg["explorer-A"] = cancellingAdapter{inner: reg["explorer-A"], cancel: cancel}
	res, err := Run(ctx, reg, plan, schema.RawTask{Purpose: "explore X", Criteria: []string{"c1"}}, Options{MaxParallel: 1}, nil)
	if !errors.Is(err, context.Canceled) || !isCancelled(err) {
		t.Fatalf("want a cancellation halt, got %v", err)
	}
	if res.Degraded != nil {
		t.Errorf("a cancelled run is not an identity halt: %+v", res.Degraded)
	}
}
