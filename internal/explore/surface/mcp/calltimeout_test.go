package mcp_test

import (
	"strings"
	"testing"
	"time"

	"github.com/Tim-Butterfield/aimesh/internal/calltimeout"
	"github.com/Tim-Butterfield/aimesh/internal/explore/surface/mcp"
)

// callTimeoutSeconds reaches the pipeline as the run's per-call limit; omitted, the run keeps the default.
func TestExplore_CallTimeoutSecondsReachesThePipeline(t *testing.T) {
	exp := &fakeExplorer{}
	s := connect(t, newServer(t, exp))
	if res := call(t, s, "explore", exploreArgs(nil)); res.IsError {
		t.Fatalf("unexpected isError: %s", textOf(res))
	}
	if got := exp.opts().CallTimeout; got != 0 {
		t.Errorf("omitted callTimeoutSeconds: CallTimeout = %v, want 0 (the default)", got)
	}
	if res := call(t, s, "explore", exploreArgs(map[string]any{"callTimeoutSeconds": 300})); res.IsError {
		t.Fatalf("unexpected isError: %s", textOf(res))
	}
	if got := exp.opts().CallTimeout; got != 5*time.Minute {
		t.Errorf("CallTimeout = %v, want 5m", got)
	}
}

// An out-of-range callTimeoutSeconds is invalid params, never clamped, and nothing runs.
func TestExplore_CallTimeoutSecondsOutOfRangeIsRefused(t *testing.T) {
	exp := &fakeExplorer{}
	s := connect(t, newServer(t, exp, func(s *mcp.Server) { s.TurnTimeout = 3 * calltimeout.Max }))
	for _, v := range []int{0, -10, int(calltimeout.Max/time.Second) + 1} {
		if msg := refusal(t, s, exploreArgs(map[string]any{"callTimeoutSeconds": v})); !strings.Contains(msg, "callTimeoutSeconds") {
			t.Errorf("%d: the refusal must name callTimeoutSeconds; got %q", v, msg)
		}
	}
	if exp.callCount() != 0 {
		t.Errorf("explorer ran %d times; an invalid limit must be refused before any spend", exp.callCount())
	}
}

// A per-call limit the server's turn budget would cut off is refused, naming --turn-timeout.
func TestExplore_CallTimeoutAboveTheTurnBudgetIsRefused(t *testing.T) {
	exp := &fakeExplorer{}
	s := connect(t, newServer(t, exp, func(s *mcp.Server) { s.TurnTimeout = 20 * time.Minute }))
	msg := refusal(t, s, exploreArgs(map[string]any{"callTimeoutSeconds": 1800}))
	for _, want := range []string{"callTimeoutSeconds", "--turn-timeout", "1200"} {
		if !strings.Contains(msg, want) {
			t.Errorf("refusal must contain %q; got %q", want, msg)
		}
	}
	// The default budget (10 minutes) admits the default limit and refuses anything longer.
	d := connect(t, newServer(t, exp))
	if msg := refusal(t, d, exploreArgs(map[string]any{"callTimeoutSeconds": 601})); !strings.Contains(msg, "--turn-timeout") {
		t.Errorf("the default budget must refuse 601s naming --turn-timeout; got %q", msg)
	}
	if res := call(t, d, "explore", exploreArgs(map[string]any{"callTimeoutSeconds": 600})); res.IsError {
		t.Fatalf("a limit equal to the budget must run: %s", textOf(res))
	}
}
