package mcp_test

import (
	"context"
	"io"
	"sync/atomic"
	"testing"
	"time"

	proto "github.com/Tim-Butterfield/aimesh/internal/mcp"
	"github.com/Tim-Butterfield/aimesh/internal/review"
	"github.com/Tim-Butterfield/aimesh/internal/review/manager/run"
	"github.com/Tim-Butterfield/aimesh/internal/review/surface/mcp"
)

// teardownReviewer runs until cancelled, then holds its teardown open until the test releases it, as a
// real run does while it reaps its model CLIs and persists its record.
type teardownReviewer struct {
	fakeReviewer
	entered   chan struct{}
	cancelled chan struct{}
	finish    chan struct{}
	tornDown  atomic.Bool
}

func (r *teardownReviewer) RunContext(ctx context.Context, req run.Request) (review.RunOutcome, error) {
	close(r.entered)
	<-ctx.Done()
	close(r.cancelled)
	<-r.finish
	r.tornDown.Store(true)
	return review.RunOutcome{Status: "halted", Mode: req.Mode}, ctx.Err()
}

// A client that disconnects while a run is backgrounded must not get a Serve that returns before the
// run has finished its teardown: the process exits on that return, killing the teardown midway.
func TestServe_DisconnectWaitsForBackgroundedRuns(t *testing.T) {
	ws := workspaceFixture(t)
	rv := &teardownReviewer{entered: make(chan struct{}), cancelled: make(chan struct{}), finish: make(chan struct{})}
	s := newServer(t, rv, func(s *mcp.Server) { s.Ceiling = []string{ws} })

	sr, cw := io.Pipe()
	cr, sw := io.Pipe()
	served := make(chan struct{})
	go func() { _ = s.Serve(sr, sw); close(served) }()
	released := false
	t.Cleanup(func() {
		if !released {
			close(rv.finish)
		}
		_ = cw.Close()
		<-served
		_ = sw.Close()
	})
	c := &client{f: proto.NewFramer(proto.FramingNewline, cr, cw)}
	resp, _ := c.call(t, "initialize", map[string]any{
		"protocolVersion": proto.LatestProtocolVersion,
		"clientInfo":      map[string]any{"name": "test-client", "version": "1"},
	})
	if resp.Error != nil {
		t.Fatalf("initialize: %+v", resp.Error)
	}
	c.notify("notifications/initialized", nil)

	res := c.tool(t, "review_report", map[string]any{"workspace": ws, "waitSeconds": 1})
	if res.structured["state"] != "running" {
		t.Fatalf("the run must outlive its inline wait for this test to mean anything: %v", res.structured)
	}
	<-rv.entered

	// Disconnect. The backgrounded run is cancelled, then held in its teardown.
	_ = cw.Close()
	select {
	case <-rv.cancelled:
	case <-time.After(10 * time.Second):
		t.Fatal("the disconnect never cancelled the backgrounded run")
	}
	// Drain anything the server writes while it shuts down, so a write cannot hold it.
	go func() { _, _ = io.Copy(io.Discard, cr) }()
	select {
	case <-served:
		t.Fatal("Serve returned while a cancelled run was still tearing down")
	case <-time.After(200 * time.Millisecond):
	}
	released = true
	close(rv.finish)
	select {
	case <-served:
	case <-time.After(10 * time.Second):
		t.Fatal("Serve never returned after the run finished its teardown")
	}
	if !rv.tornDown.Load() {
		t.Fatal("Serve returned before the run's teardown completed")
	}
}
