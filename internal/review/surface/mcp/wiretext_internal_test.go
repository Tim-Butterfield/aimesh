package mcp

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/Tim-Butterfield/aimesh/internal/fault"
	"github.com/Tim-Butterfield/aimesh/internal/review"
	"github.com/Tim-Butterfield/aimesh/internal/review/engine/runview"
	"github.com/Tim-Butterfield/aimesh/internal/review/manager/run"
)

// Error text composed by the run or the scope resolver names host paths; none reaches the wire.
// MUTATION: return err.Error() from errText, or drop redactPaths from renderReceipt.
func TestWireText_HostPathsAreRedacted(t *testing.T) {
	const host = "/Users/someone/private/project/main.go"
	err := fault.New(fault.Containment, "cannot read "+host+": permission denied")
	rec := &record{ID: "run-1", Tool: toolReport, Mode: "report"}

	_, halt := haltResult(rec, panelPick{}, runview.View{Mode: "report"}, err, false)
	_, refusal := refusalResult("run-1", err)
	receipt := renderReceipt(run.RemediateOutcome{}, errors.New("stale pin at "+host), nil)
	for name, text := range map[string]string{"halt": halt, "refusal": refusal, "receipt": receipt} {
		if strings.Contains(text, "/Users/") || strings.Contains(text, "private/project") {
			t.Errorf("%s text carries a host path: %q", name, text)
		}
		if !strings.Contains(text, "<path>") {
			t.Errorf("%s text lost the redaction marker: %q", name, text)
		}
	}
}

// A directory name with a space does not end the redaction early, on either platform's spelling, and
// prose after a path survives.
func TestRedactPaths_PathsWithSpaces(t *testing.T) {
	cases := map[string]string{
		"cannot read /Users/jo/My Projects/app/bin denied":          "cannot read <path> denied",
		`found at C:\Program Files (x86)\Tool\tool.exe (version 2)`: "found at <path> (version 2)",
		"found at /usr/local/bin/claude (version 1.2.3)":            "found at <path> (version 1.2.3)",
		"~/My Docs/spec.md is missing":                              "<path> is missing",
	}
	for in, want := range cases {
		if got := redactPaths(in); got != want {
			t.Errorf("redactPaths(%q) = %q, want %q", in, got, want)
		}
		if got := sanitizeDetail(in); got != want {
			t.Errorf("sanitizeDetail(%q) = %q, want %q", in, got, want)
		}
	}
}

// Verification commands and output ran on the containment copy and can name its path; none of it
// reaches the wire unredacted.
func TestVerificationMap_RedactsHostPaths(t *testing.T) {
	const copyRoot = "/private/var/folders/xy/aimesh-copy 1/ws"
	v := &review.VerificationReport{
		Root:     copyRoot,
		Commands: []string{"go test " + copyRoot + "/..."},
		Before: []review.VerificationResult{{
			Command: "go test " + copyRoot + "/...", ExitCode: 1,
			Output:      "FAIL " + copyRoot + "/pkg/x_test.go:3: boom",
			Unstartable: "exec: " + copyRoot + "/bin/tool: not found",
		}},
	}
	b, err := json.Marshal(verificationMap(v))
	if err != nil {
		t.Fatal(err)
	}
	if s := string(b); strings.Contains(s, "/private/var") || strings.Contains(s, "aimesh-copy") {
		t.Fatalf("the verification record carries a host path: %s", s)
	}
}

// A run is remediable only when it reviewed a path and accepted at least one finding, and the text
// offers the apply call only to a server launched with --allow-writes.
// MUTATION: drop the accepted check from remediable, or print the apply call unconditionally.
func TestCompleteResult_RemediableAndTheOfferedCalls(t *testing.T) {
	rec := &record{ID: "run-1", Tool: toolReport, Mode: "report"}
	view := runview.View{Mode: "report", Status: "stable"}

	for _, c := range []struct {
		name     string
		inline   bool
		accepted int
		want     bool
	}{
		{"path with accepted findings", false, 2, true},
		{"path with none accepted", false, 0, false},
		{"inline", true, 2, false},
	} {
		structured, text := completeResult(rec, panelPick{}, view, c.inline, c.accepted, true)
		if structured["remediable"] != c.want {
			t.Errorf("%s: remediable = %v, want %v", c.name, structured["remediable"], c.want)
		}
		if got := strings.Contains(text, "review_remediate"); got != c.want {
			t.Errorf("%s: text offers review_remediate = %v, want %v: %q", c.name, got, c.want, text)
		}
	}

	_, readOnly := completeResult(rec, panelPick{}, view, false, 1, false)
	if !strings.Contains(readOnly, `"output": "patch"`) || strings.Contains(readOnly, `"output": "apply"`) {
		t.Errorf("a server without --allow-writes must offer the patch call and not the apply call: %q", readOnly)
	}
	_, writable := completeResult(rec, panelPick{}, view, false, 1, true)
	if !strings.Contains(writable, `"output": "apply", "allowWrite": true`) {
		t.Errorf("a server with --allow-writes must offer the exact apply call: %q", writable)
	}
}
