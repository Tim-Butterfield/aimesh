package mcp

import (
	"context"
	"io"
	"strings"
	"testing"
	"unicode/utf8"
)

// A panicking handler is contained and reported, not allowed to end the process.
func TestInvokeHandler_ContainsAPanic(t *testing.T) {
	s := &Server{Diagnostics: io.Discard}
	res, panicked, err := s.invokeHandler(context.Background(), func(context.Context, *Call) (*CallToolResult, error) {
		panic("boom")
	}, &Call{Name: "t"})
	if !panicked || res != nil || err != nil {
		t.Errorf("invokeHandler = %v, %v, %v; want a contained panic", res, panicked, err)
	}
}

// A bare `notifications/initialized` without a handshake does not ready the session.
func TestMarkInitialized_RequiresAHandshake(t *testing.T) {
	s := &Server{}
	s.markInitialized()
	if s.initialized {
		t.Fatal("initialized without a handshake")
	}
	s.handshook = true
	s.markInitialized()
	if !s.initialized {
		t.Fatal("not initialized after a handshake")
	}
}

// A long status message is cut on a rune boundary.
func TestTaskFields_TruncatesOnARuneBoundary(t *testing.T) {
	msg := strings.Repeat("é", maxStatusMessage) // two bytes per rune
	got, _ := taskFields("id", TaskView{Status: "working", StatusMessage: msg})["statusMessage"].(string)
	if !utf8.ValidString(got) {
		t.Errorf("truncated status message is not valid UTF-8: %q", got)
	}
	if !strings.HasSuffix(got, "…") {
		t.Errorf("truncated status message lacks the ellipsis: %q", got)
	}
}
