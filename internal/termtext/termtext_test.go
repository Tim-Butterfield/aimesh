package termtext

import "testing"

func TestPlain_KeepsTheErrorBehindASpinner(t *testing.T) {
	in := "\x1b[?25l\x1b[?2026h⠙ \x1b[K\r⠹ \x1b[K\r⠸ \x1b[K\x1b[?25h\x1b[?2026l\r\x1b[K\x1b[31mError: model failed to load\x1b[0m\n"
	if got, want := Plain([]byte(in)), "Error: model failed to load"; got != want {
		t.Errorf("Plain = %q, want %q", got, want)
	}
}

func TestPlain_LeavesOrdinaryTextAlone(t *testing.T) {
	in := "line one\nline two  \n\n"
	if got, want := Plain([]byte(in)), "line one\nline two"; got != want {
		t.Errorf("Plain = %q, want %q", got, want)
	}
}
