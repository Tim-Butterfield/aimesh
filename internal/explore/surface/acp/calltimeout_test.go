package acp_test

import (
	"io"
	"strings"
	"testing"
	"time"

	"github.com/Tim-Butterfield/aimesh/internal/calltimeout"
	"github.com/Tim-Butterfield/aimesh/internal/explore/surface/acp"
	"github.com/Tim-Butterfield/aimesh/internal/explore/surface/acp/testhost"
)

// serveTurn is serve with an explicit turn budget.
func serveTurn(t *testing.T, exp acp.Explorer, turn time.Duration) (*testhost.Client, func()) {
	t.Helper()
	t.Setenv("AIMESH_HOME", t.TempDir())
	sr, cw := io.Pipe()
	cr, sw := io.Pipe()
	srv := &acp.Server{Explorer: exp, Adapters: launchSet(t, "fake"), Framing: acp.FramingNewline, TurnTimeout: turn}
	done := make(chan struct{})
	go func() { _ = srv.Serve(sr, sw); close(done) }()
	client := testhost.NewClient(acp.FramingNewline, cr, cw)
	return client, func() {
		_ = client.Notify("exit", nil)
		_ = cw.Close()
		<-done
		_ = sw.Close()
	}
}

// promptWithCallTimeout sends one prompt whose _meta.exploremesh carries callTimeoutSeconds (omitted when
// nil) and returns the JSON-RPC error, if any.
func promptWithCallTimeout(t *testing.T, client *testhost.Client, secs any) *testhost.RPCError {
	t.Helper()
	sid := newSession(t, client)
	em := map[string]any{"panel": testPanel(), "criteria": []string{"c1"}}
	if secs != nil {
		em["callTimeoutSeconds"] = secs
	}
	resp, err := client.Call("session/prompt", map[string]any{"sessionId": sid, "prompt": "explore", "_meta": map[string]any{"exploremesh": em}})
	if err != nil {
		t.Fatalf("call: %v", err)
	}
	return resp.Error
}

// callTimeoutSeconds reaches the pipeline as the turn's per-call limit; omitted, the turn keeps the default.
func TestServer_CallTimeoutSeconds_ReachesThePipeline(t *testing.T) {
	exp := &fakeExplorer{}
	client, stop := serveTurn(t, exp, 0)
	defer stop()
	client.Call("initialize", map[string]any{"protocolVersion": 1})
	if e := promptWithCallTimeout(t, client, nil); e != nil {
		t.Fatalf("prompt: %v", e)
	}
	if exp.gotOpts.CallTimeout != 0 {
		t.Errorf("omitted: CallTimeout = %v, want 0 (the default)", exp.gotOpts.CallTimeout)
	}
	if e := promptWithCallTimeout(t, client, 240); e != nil {
		t.Fatalf("prompt: %v", e)
	}
	if exp.gotOpts.CallTimeout != 4*time.Minute {
		t.Errorf("CallTimeout = %v, want 4m", exp.gotOpts.CallTimeout)
	}
}

// An out-of-range callTimeoutSeconds, or one above the turn budget, is invalid params and runs nothing.
func TestServer_CallTimeoutSeconds_InvalidParams(t *testing.T) {
	exp := &countingExplorer{}
	client, stop := serveTurn(t, exp, 30*time.Minute)
	defer stop()
	client.Call("initialize", map[string]any{"protocolVersion": 1})
	for _, tc := range []struct {
		secs int
		want string
	}{
		{0, "between 1 and 7200"},
		{-5, "between 1 and 7200"},
		{int(calltimeout.Max/time.Second) + 1, "between 1 and 7200"},
		{1801, "--turn-timeout"},
	} {
		e := promptWithCallTimeout(t, client, tc.secs)
		if e == nil || e.Code != -32602 {
			t.Fatalf("callTimeoutSeconds %d: want invalid params (-32602), got %v", tc.secs, e)
		}
		if !strings.Contains(e.Message, "callTimeoutSeconds") || !strings.Contains(e.Message, tc.want) {
			t.Errorf("callTimeoutSeconds %d: message %q must name the field and %q", tc.secs, e.Message, tc.want)
		}
	}
	if n := exp.runs.Load(); n != 0 {
		t.Errorf("refused prompts started %d run(s)", n)
	}
	if e := promptWithCallTimeout(t, client, 1800); e != nil {
		t.Errorf("a limit equal to the turn budget must run: %v", e)
	}
}
