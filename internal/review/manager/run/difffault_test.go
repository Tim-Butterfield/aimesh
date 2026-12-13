package run

import (
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/Tim-Butterfield/aimesh/internal/fault"
	"github.com/Tim-Butterfield/aimesh/internal/scope"
	"github.com/Tim-Butterfield/aimesh/internal/workspace"
)

// TestDiffFault_ClassifiesEachRefusal pins how a failed diff of the remediation copy halts. The write
// guard cannot be reached end to end (every protected path is excluded from the copy or refused as
// withheld first), so its refusal is classified here, wrapped the way Diff wraps it.
func TestDiffFault_ClassifiesEachRefusal(t *testing.T) {
	cases := []struct {
		name   string
		err    error
		code   fault.Code
		reason string
		halt   string
		names  string
	}{
		{"missing", &workspace.Refusal{Op: "diff", Path: "gone.go", Reason: workspace.ReasonStagedFileMissing},
			fault.Policy, ReasonCopyFileMissing, "", "gone.go"},
		{"withheld", &workspace.Refusal{Op: "diff", Path: "late.go", Reason: workspace.ReasonStagedWithheld, Rule: "r"},
			fault.Policy, ReasonCopyFileWithheld, "", "late.go"},
		{"guard", fmt.Errorf("diff: %w", &scope.Denial{Op: scope.OpWrite, Path: "x/y.go", Reason: scope.ReasonWriteDenied}),
			fault.Containment, string(scope.ReasonWriteDenied), ScopeHaltClass, "x/y.go"},
		{"other refusal", &workspace.Refusal{Op: "diff", Path: "l.go", Reason: workspace.ReasonReparse},
			fault.Internal, ReasonDiffFailed, "", "l.go"},
		{"io", errors.New("diff: read staged \"a.go\": boom"), fault.Internal, ReasonDiffFailed, "", "a.go"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			f := diffFault(c.err)
			if f.Code != c.code || f.Reason() != c.reason || f.Halt != c.halt {
				t.Fatalf("diffFault = code %v reason %q halt %q, want %v %q %q", f.Code, f.Reason(), f.Halt, c.code, c.reason, c.halt)
			}
			if !strings.Contains(f.Error(), c.names) {
				t.Errorf("the halt must name %s: %v", c.names, f)
			}
		})
	}
}
