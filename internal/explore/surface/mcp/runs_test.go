package mcp

import (
	"sync/atomic"
	"testing"
	"time"
)

// cancelAll waits for a cancelled run to finish, so shutdown does not return while the run is still
// stopping its model CLIs or writing its record; a run that outlives the bound is reported, not waited on.
func TestRegistry_CancelAllWaitsForRunsToStop(t *testing.T) {
	rg := newRegistry()
	var stopped atomic.Bool
	cancelled := make(chan struct{})
	rec, _, _ := rg.admit("r1", "explore", "map", "", func() { close(cancelled) })
	go func() {
		<-cancelled
		time.Sleep(50 * time.Millisecond) // the run takes a moment to wind down
		stopped.Store(true)
		rec.finish(StateCancelled, nil, "", true)
	}()
	if !rg.cancelAll(5 * time.Second) {
		t.Fatal("a run that stops within the bound must be reported as stopped")
	}
	if !stopped.Load() {
		t.Fatal("cancelAll returned before the cancelled run finished")
	}

	stuck := newRegistry()
	stuck.admit("r2", "explore", "map", "", func() {})
	if stuck.cancelAll(20 * time.Millisecond) {
		t.Error("a run that never stops must be reported once the bound passes")
	}
}
