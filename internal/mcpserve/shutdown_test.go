package mcpserve

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Tim-Butterfield/aimesh/internal/audit"
	"github.com/Tim-Butterfield/aimesh/internal/explore/pipeline"
	"github.com/Tim-Butterfield/aimesh/internal/explore/roster"
	"github.com/Tim-Butterfield/aimesh/internal/explore/schema"
	exploremcp "github.com/Tim-Butterfield/aimesh/internal/explore/surface/mcp"
	"github.com/Tim-Butterfield/aimesh/internal/fake"
	"github.com/Tim-Butterfield/aimesh/internal/launchflags"
	proto "github.com/Tim-Butterfield/aimesh/internal/mcp"
	"github.com/Tim-Butterfield/aimesh/internal/review"
	"github.com/Tim-Butterfield/aimesh/internal/review/manager/run"
	reviewmcp "github.com/Tim-Butterfield/aimesh/internal/review/surface/mcp"
)

// teardown is a run that blocks until cancelled, then holds its teardown open until released, as a real
// run does while it reaps its model CLIs and persists its record.
type teardown struct {
	entered, cancelled, finish chan struct{}
	done                       atomic.Bool
}

func newTeardown() *teardown {
	return &teardown{entered: make(chan struct{}), cancelled: make(chan struct{}), finish: make(chan struct{})}
}

func (d *teardown) run(ctx context.Context) {
	close(d.entered)
	<-ctx.Done()
	close(d.cancelled)
	<-d.finish
	d.done.Store(true)
}

type blockingReviewer struct{ *teardown }

func (r blockingReviewer) RunContext(ctx context.Context, req run.Request) (review.RunOutcome, error) {
	r.run(ctx)
	return review.RunOutcome{Status: "halted", Mode: req.Mode}, ctx.Err()
}

func (blockingReviewer) ReadDecisionSetByID(string, string) (*run.StoredDecisionSet, string, error) {
	return nil, "", errors.New("unused")
}

func (blockingReviewer) ReviewedBasis(string) (map[string]string, run.WorkspaceIdentity, error) {
	return nil, run.WorkspaceIdentity{}, errors.New("unused")
}

func (blockingReviewer) Remediate(context.Context, run.RemediateRequest) (run.RemediateOutcome, error) {
	return run.RemediateOutcome{}, errors.New("unused")
}

type blockingExplorer struct{ *teardown }

func (e blockingExplorer) Run(ctx context.Context, _ roster.Plan, _ schema.RawTask, _ pipeline.Options, _ func(audit.EventLine)) (pipeline.Result, error) {
	e.run(ctx)
	return pipeline.Result{}, ctx.Err()
}

type reviewConfig struct{}

func (reviewConfig) Adapters() []reviewmcp.AdapterFact {
	return []reviewmcp.AdapterFact{{Name: "fake", Kind: "fake", Available: true, Source: "flag"}}
}
func (reviewConfig) Readiness() (bool, []reviewmcp.ReadinessCheck) { return true, nil }

type exploreConfig struct{}

func (exploreConfig) Adapters() []exploremcp.AdapterFact {
	return []exploremcp.AdapterFact{{Name: "fake", Kind: "fake", Available: true, Source: "flag"}}
}
func (exploreConfig) Readiness() (bool, []exploremcp.ReadinessCheck) { return true, nil }

// rpc is a minimal newline-framed JSON-RPC client.
type rpc struct {
	f  proto.Framer
	id int
}

func (c *rpc) call(t *testing.T, method string, params any) map[string]any {
	t.Helper()
	c.id++
	raw, _ := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": c.id, "method": method, "params": params})
	if err := c.f.WriteMessage(raw); err != nil {
		t.Fatalf("%s: write: %v", method, err)
	}
	for {
		msg, err := c.f.ReadMessage()
		if err != nil {
			t.Fatalf("%s: read: %v", method, err)
		}
		var resp struct {
			ID     json.RawMessage `json:"id"`
			Result map[string]any  `json:"result"`
			Error  map[string]any  `json:"error"`
		}
		if json.Unmarshal(msg, &resp) != nil || string(resp.ID) != jsonInt(c.id) {
			continue
		}
		if resp.Error != nil {
			t.Fatalf("%s: %v", method, resp.Error)
		}
		return resp.Result
	}
}

func jsonInt(n int) string { b, _ := json.Marshal(n); return string(b) }

func (c *rpc) notify(t *testing.T, method string) {
	t.Helper()
	raw, _ := json.Marshal(map[string]any{"jsonrpc": "2.0", "method": method})
	if err := c.f.WriteMessage(raw); err != nil {
		t.Fatalf("%s: write: %v", method, err)
	}
}

// A client that disconnects from `aimesh mcp` while a review and an exploration are backgrounded must
// get both cancelled, and Serve must not return until both have finished their teardown: the process
// exits on that return.
func TestServe_DisconnectCancelsAndWaitsForBothDomains(t *testing.T) {
	t.Setenv("AIMESH_HOME", t.TempDir())
	t.Setenv(fake.EnvVar, "1")
	ws := t.TempDir()
	if err := os.WriteFile(filepath.Join(ws, "sample.go"), []byte("package sample\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	adapters := launchflags.NewSet(launchflags.Adapter{Name: "fake", Source: launchflags.SourceFlag})
	rd, ed := newTeardown(), newTeardown()
	s := &Server{
		Review: &reviewmcp.Server{Manager: blockingReviewer{rd}, Config: reviewConfig{}, Adapters: adapters,
			Ceiling: []string{ws}, Diagnostics: io.Discard},
		Explore: &exploremcp.Server{Explorer: blockingExplorer{ed}, Config: exploreConfig{}, Adapters: adapters,
			DisableCapture: true, Diagnostics: io.Discard},
		Framing:     proto.FramingNewline,
		Diagnostics: io.Discard,
	}

	sr, cw := io.Pipe()
	cr, sw := io.Pipe()
	served := make(chan struct{})
	go func() { _ = s.Serve(sr, sw); close(served) }()
	released := false
	t.Cleanup(func() {
		if !released {
			close(rd.finish)
			close(ed.finish)
		}
		_ = cw.Close()
		_ = cr.Close()
		<-served
	})
	c := &rpc{f: proto.NewFramer(proto.FramingNewline, cr, cw)}
	c.call(t, "initialize", map[string]any{
		"protocolVersion": proto.LatestProtocolVersion,
		"clientInfo":      map[string]any{"name": "test-client", "version": "1"},
	})
	c.notify(t, "notifications/initialized")

	seat := map[string]any{"adapter": "fake", "model": "m1"}
	for _, call := range []map[string]any{
		{"name": "review_report", "arguments": map[string]any{"workspace": ws, "waitSeconds": 1,
			"panel": map[string]any{"reviewers": []any{seat}, "author_remediator": seat}}},
		{"name": "explore", "arguments": map[string]any{"purpose": "choose a datastore", "criteria": []string{"cost"},
			"mode": "map", "waitSeconds": 1, "panel": map[string]any{
				"explorers": []any{seat, map[string]any{"adapter": "fake", "model": "m2"}},
				"collator":  map[string]any{"adapter": "fake", "model": "mc"}}}},
	} {
		res := c.call(t, "tools/call", call)
		sc, _ := res["structuredContent"].(map[string]any)
		if sc["state"] != "running" {
			t.Fatalf("%s must outlive its inline wait for this test to mean anything: %v", call["name"], res)
		}
	}
	<-rd.entered
	<-ed.entered

	// Disconnect. Both backgrounded runs are cancelled, then held in their teardown.
	_ = cw.Close()
	for name, d := range map[string]*teardown{"review": rd, "exploration": ed} {
		select {
		case <-d.cancelled:
		case <-time.After(10 * time.Second):
			t.Fatalf("the disconnect never cancelled the backgrounded %s", name)
		}
	}
	go func() { _, _ = io.Copy(io.Discard, cr) }()
	select {
	case <-served:
		t.Fatal("Serve returned while cancelled runs were still tearing down")
	case <-time.After(200 * time.Millisecond):
	}
	released = true
	close(rd.finish)
	close(ed.finish)
	select {
	case <-served:
	case <-time.After(10 * time.Second):
		t.Fatal("Serve never returned after the runs finished their teardown")
	}
	if !rd.done.Load() || !ed.done.Load() {
		t.Fatalf("Serve returned before every teardown completed (review %v, exploration %v)", rd.done.Load(), ed.done.Load())
	}
}
