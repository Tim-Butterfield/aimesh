package acp_test

import (
	"context"
	"encoding/json"
	"io"
	"testing"

	"github.com/Tim-Butterfield/aimesh/internal/audit"
	"github.com/Tim-Butterfield/aimesh/internal/fault"

	"github.com/Tim-Butterfield/aimesh/internal/explore/pipeline"
	"github.com/Tim-Butterfield/aimesh/internal/explore/roster"
	"github.com/Tim-Butterfield/aimesh/internal/explore/schema"
	"github.com/Tim-Butterfield/aimesh/internal/explore/surface/acp"
)

// faultOnCancel signals when it starts, waits for its context to end, then returns a proven identity
// mismatch: a model fault that raced a session cancel.
type faultOnCancel struct{ started chan struct{} }

func (f faultOnCancel) Run(ctx context.Context, _ roster.Plan, _ schema.RawTask, _ pipeline.Options, _ func(audit.EventLine)) (pipeline.Result, error) {
	close(f.started)
	<-ctx.Done()
	return pipeline.Result{}, fault.New(fault.Model, "model identity mismatch on the explorer").WithReason("model_identity_mismatch")
}

// A model fault the run returned is reported as the halt it is, even when the session was cancelled
// before the response was built: a cancel must not turn exit 5 into a successful "cancelled" turn.
func TestServer_ModelFaultIsNotMaskedByCancellation(t *testing.T) {
	t.Setenv("AIMESH_HOME", t.TempDir())
	exp := faultOnCancel{started: make(chan struct{})}
	sr, cw := io.Pipe()
	cr, sw := io.Pipe()
	srv := &acp.Server{Explorer: exp, Adapters: launchSet(t, "fake"), Framing: acp.FramingNewline}
	done := make(chan struct{})
	go func() { _ = srv.Serve(sr, sw); close(done) }()
	fr := acp.NewFramer(acp.FramingNewline, cr, cw)

	write := func(m map[string]any) {
		b, _ := json.Marshal(m)
		if err := fr.WriteMessage(b); err != nil {
			t.Fatalf("write: %v", err)
		}
	}
	send := func(id int, method string, params any) {
		write(map[string]any{"jsonrpc": "2.0", "id": id, "method": method, "params": params})
	}
	readID := func(id int) map[string]any {
		for {
			raw, err := fr.ReadMessage()
			if err != nil {
				t.Fatalf("read: %v", err)
			}
			var m map[string]any
			if json.Unmarshal(raw, &m) != nil {
				continue
			}
			if g, ok := m["id"].(float64); ok && int(g) == id {
				return m
			}
		}
	}

	send(1, "initialize", map[string]any{"protocolVersion": 1})
	readID(1)
	send(2, "session/new", map[string]any{})
	sid := readID(2)["result"].(map[string]any)["sessionId"].(string)
	send(3, "session/prompt", map[string]any{"sessionId": sid, "prompt": "explore", "_meta": metaCriteria("c1")})
	<-exp.started
	write(map[string]any{"jsonrpc": "2.0", "method": "session/cancel", "params": map[string]any{"sessionId": sid}})

	r3 := readID(3)
	e, ok := r3["error"].(map[string]any)
	if !ok {
		t.Fatalf("a model fault must be a halt error, not a cancelled turn: %v", r3)
	}
	data, _ := e["data"].(map[string]any)
	if code, _ := data["exitCode"].(float64); int(code) != int(fault.Model) {
		t.Errorf("exitCode = %v, want %d (model fault)", data["exitCode"], fault.Model)
	}

	send(9, "exit", nil)
	_ = cw.Close()
	<-done
	_ = sw.Close()
}
