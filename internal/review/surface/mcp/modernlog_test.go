package mcp_test

import (
	"context"
	"encoding/json"
	"io"
	"sync"
	"testing"
	"time"

	"github.com/Tim-Butterfield/aimesh/internal/audit"
	proto "github.com/Tim-Butterfield/aimesh/internal/mcp"
	"github.com/Tim-Butterfield/aimesh/internal/review"
	"github.com/Tim-Butterfield/aimesh/internal/review/manager/run"
	"github.com/Tim-Butterfield/aimesh/internal/review/surface/mcp"
)

// A run that outlives waitSeconds is answered with {runId, state: "running"} and keeps running (see
// docs/mcp.md). On the legacy era its later events still reach the client as notifications/message;
// on 2026-07-28 the server sends none. The two tests run the same scenario on each era: the legacy one
// proves the harness can see a post-response log frame, and the modern one that none is sent.

// slowEventingReviewer emits events before and after the inline wait expires; the later ones arrive
// after the response.
type slowEventingReviewer struct {
	fakeReviewer
	afterResponse chan struct{} // closed once the post-response events have been emitted
	// release, when set, holds the run until the test closes it, so the run outlives its inline wait by
	// construction. Unset, the run outlives a one-second wait by a margin.
	release chan struct{}
}

func (s *slowEventingReviewer) RunContext(ctx context.Context, r run.Request) (review.RunOutcome, error) {
	s.mu.Lock()
	s.runs++
	s.lastRun = r
	s.mu.Unlock()
	emit := func(kind string) {
		if r.OnEvent == nil {
			return
		}
		r.OnEvent(audit.EventLine{
			Timestamp: "2026-01-01T00:00:00Z", Level: "error", EventType: kind, Message: kind + " happened",
		})
	}
	emit("run_started")
	// Outlive the inline wait, then keep emitting.
	var margin <-chan time.Time // nil, so never ready, when the test releases the run itself
	if s.release == nil {
		margin = time.After(1500 * time.Millisecond)
	}
	select {
	case <-s.release:
	case <-margin:
	case <-ctx.Done():
		return review.RunOutcome{Status: "halted", Mode: r.Mode}, ctx.Err()
	}
	for range 5 {
		emit("panel_completed")
	}
	close(s.afterResponse)
	return cannedOutcome(r.Mode), nil
}

// tap keeps reading frames for as long as the test runs, capturing anything written after a response.
type tap struct {
	mu    sync.Mutex
	notes []string
}

func (tp *tap) start(f proto.Framer) {
	go func() {
		for {
			raw, err := f.ReadMessage()
			if err != nil {
				return
			}
			tp.mu.Lock()
			tp.notes = append(tp.notes, string(raw))
			tp.mu.Unlock()
		}
	}()
}

func (tp *tap) count(method string) int {
	tp.mu.Lock()
	defer tp.mu.Unlock()
	n := 0
	for _, line := range tp.notes {
		var fr struct {
			Method string `json:"method"`
		}
		if json.Unmarshal([]byte(line), &fr) == nil && fr.Method == method {
			n++
		}
	}
	return n
}

// afterResponse returns the state the response to request id reported and how many method frames
// were written after that response. found is false when no response to id was seen.
func (tp *tap) afterResponse(id int, method string) (state string, n int, found bool) {
	tp.mu.Lock()
	defer tp.mu.Unlock()
	for _, line := range tp.notes {
		var fr struct {
			ID     *int   `json:"id"`
			Method string `json:"method"`
			Result struct {
				StructuredContent struct {
					State string `json:"state"`
				} `json:"structuredContent"`
			} `json:"result"`
		}
		if json.Unmarshal([]byte(line), &fr) != nil {
			continue
		}
		if !found {
			if fr.ID != nil && *fr.ID == id && fr.Method == "" {
				state, found = fr.Result.StructuredContent.State, true
			}
			continue
		}
		if fr.Method == method {
			n++
		}
	}
	return state, n, found
}

// runBackgroundedReport runs one review_report on era that outlives its inline wait and returns what
// the server wrote afterwards.
func runBackgroundedReport(t *testing.T, era proto.Era) *tap {
	t.Helper()
	ws := workspaceFixture(t)
	rv := &slowEventingReviewer{afterResponse: make(chan struct{}), release: make(chan struct{})}
	s := newServer(t, rv, func(s *mcp.Server) { s.Ceiling = []string{ws} })

	sr, cw := io.Pipe()
	cr, sw := io.Pipe()
	done := make(chan struct{})
	go func() { _ = s.Serve(sr, sw); close(done) }()
	t.Cleanup(func() {
		_ = cw.Close()
		_ = cr.Close() // a disconnected client reads nothing more
		<-done
		_ = sw.Close()
	})
	f := proto.NewFramer(proto.FramingNewline, cr, cw)
	tp := &tap{}

	send := func(id int, method string, params map[string]any) {
		b, err := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": id, "method": method, "params": params})
		if err != nil {
			t.Fatalf("marshal: %v", err)
		}
		if err := f.WriteMessage(b); err != nil {
			t.Fatalf("write: %v", err)
		}
	}

	args := map[string]any{"workspace": ws, "waitSeconds": 1, "panel": defaultPanel()}
	params := map[string]any{"name": "review_report", "arguments": args}
	// sentinel is a request answered after every frame the run has already written, so its response
	// orders the stream: once the tap holds it, it holds everything before it.
	var callID int
	var sentinel func()
	switch era {
	case proto.EraModern:
		// Send a stray notifications/initialized first. The legacy log sink will not emit before it, so
		// without it the modern transcript would show no log frames even if the era check were removed.
		nb, _ := json.Marshal(map[string]any{"jsonrpc": "2.0", "method": "notifications/initialized"})
		if err := f.WriteMessage(nb); err != nil {
			t.Fatalf("write: %v", err)
		}
		params["_meta"] = map[string]any{
			proto.MetaKeyProtocolVersion:    proto.ProtocolVersion20260728,
			proto.MetaKeyClientCapabilities: map[string]any{},
			// The client requests debug logs; on this era the request is accepted and ignored.
			proto.MetaKeyLogLevel: "debug",
			// A progress token, so the notification channel is shown to be live on this era.
			"progressToken": "modern-progress",
		}
		tp.start(f)
		callID = 1
		send(callID, "tools/call", params)
		sentinel = func() {
			send(sentinelID, "tools/list", map[string]any{"_meta": map[string]any{
				proto.MetaKeyProtocolVersion:    proto.ProtocolVersion20260728,
				proto.MetaKeyClientCapabilities: map[string]any{},
			}})
		}
	default:
		// The legacy handshake, with logging set to debug so nothing is filtered.
		send(1, "initialize", map[string]any{
			"protocolVersion": proto.LatestProtocolVersion,
			"clientInfo":      map[string]any{"name": "log-test", "version": "1"},
		})
		if _, err := f.ReadMessage(); err != nil {
			t.Fatalf("initialize: %v", err)
		}
		nb, _ := json.Marshal(map[string]any{"jsonrpc": "2.0", "method": "notifications/initialized"})
		if err := f.WriteMessage(nb); err != nil {
			t.Fatalf("write: %v", err)
		}
		send(2, "logging/setLevel", map[string]any{"level": "debug"})
		if _, err := f.ReadMessage(); err != nil {
			t.Fatalf("logging/setLevel: %v", err)
		}
		tp.start(f)
		callID = 3
		send(callID, "tools/call", params)
		sentinel = func() { send(sentinelID, "ping", map[string]any{}) }
	}

	// Release the run only once its response is on the wire, so every later event is post-response.
	tp.await(t, callID, "the tools/call response")
	close(rv.release)
	select {
	case <-rv.afterResponse:
	case <-time.After(20 * time.Second):
		t.Fatal("the backgrounded run never reached its post-response events")
	}
	sentinel()
	tp.await(t, sentinelID, "the sentinel response")
	return tp
}

// sentinelID numbers the request runBackgroundedReport sends to order the stream.
const sentinelID = 99

// await waits, bounded, until the tap holds the response to request id.
func (tp *tap) await(t *testing.T, id int, what string) {
	t.Helper()
	deadline := time.Now().Add(20 * time.Second)
	for !tp.answered(id) {
		if time.Now().After(deadline) {
			t.Fatalf("%s never reached the wire", what)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// answered reports whether the tap holds a response to request id.
func (tp *tap) answered(id int) bool {
	tp.mu.Lock()
	defer tp.mu.Unlock()
	for _, line := range tp.notes {
		var fr struct {
			ID     *int   `json:"id"`
			Method string `json:"method"`
		}
		if json.Unmarshal([]byte(line), &fr) == nil && fr.ID != nil && *fr.ID == id && fr.Method == "" {
			return true
		}
	}
	return false
}

func TestBackgroundedRun_LegacyStillLogsAfterTheResponse(t *testing.T) {
	// The control: the harness can see a post-response log frame, and legacy clients still receive them.
	// Only frames after the running response count; run_started is logged before it.
	tp := runBackgroundedReport(t, proto.EraLegacy)
	state, got, found := tp.afterResponse(3, "notifications/message")
	if !found {
		t.Fatal("the tools/call response never reached the wire")
	}
	if state != "running" {
		t.Fatalf("the response reported state %q, want running — the scenario must outlive its inline wait", state)
	}
	if got == 0 {
		t.Fatal("the legacy era stopped emitting notifications/message for a backgrounded run — that is a wire-visible change to the surface this migration must leave byte-identical, and it would also mean the modern assertion below is blind")
	}
}

func TestBackgroundedRun_ModernEmitsNoLogNotificationsBeforeOrAfterTheResponse(t *testing.T) {
	tp := runBackgroundedReport(t, proto.EraModern)
	state, _, found := tp.afterResponse(1, "notifications/message")
	if !found || state != "running" {
		t.Fatalf("the response reported state %q (seen %v), want running — the scenario must outlive its inline wait", state, found)
	}
	if got := tp.count("notifications/message"); got != 0 {
		t.Fatalf("%d notifications/message frame(s) on the modern era, for a request that had already been answered. `server/utilities/logging`: the notification is request-scoped and the server \"MUST NOT deliver it … on any stream other than the one carrying the response to the request that set the log level\" — and this server emits none at all on this revision", got)
	}
	// Progress reaches the caller's token on this era, so the absence of logs is not a broken sink.
	if got := tp.count("notifications/progress"); got == 0 {
		t.Fatal("no progress notification for the caller's token: the notification channel is not shown to be live, so the zero log frames above prove nothing")
	}
}
