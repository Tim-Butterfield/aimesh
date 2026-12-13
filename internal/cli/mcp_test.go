package cli

import (
	"flag"
	"strings"
	"testing"

	"github.com/Tim-Butterfield/aimesh/internal/fault"
	"github.com/Tim-Butterfield/aimesh/internal/mcpserve"
)

// --- aimesh mcp ---------------------------------------------------------------------------------

// The composed server is the entry a host config points at, so the root must dispatch it.
func TestMCP_IsAShippedRootCommand(t *testing.T) {
	_, out, _ := run(t, "--help")
	if !strings.Contains(out, "  mcp ") && !strings.Contains(out, "  mcp\n") {
		t.Error("usage does not list the mcp command")
	}
	if code, _, errb := run(t, "mcp", "--only", "sideways"); code == int(fault.OK) {
		t.Errorf("an unknown --only must fail; stderr=%q", errb)
	}
}

// An --only value that names no domain is refused rather than defaulted to both.
func TestMCP_OnlyIsValidatedNotDefaulted(t *testing.T) {
	for _, bad := range []string{"sideways", "reviews", "Review ", "both"} {
		code, _, errb := run(t, "mcp", "--only", bad)
		if code != int(fault.Usage) {
			t.Errorf("--only %q: exit = %d, want %d", bad, code, fault.Usage)
		}
		if !strings.Contains(errb, "not a domain") {
			t.Errorf("--only %q must say why: %q", bad, errb)
		}
	}
}

// An unknown --framing is refused rather than served as newline framing.
func TestMCP_FramingIsValidated(t *testing.T) {
	code, _, errb := run(t, "mcp", "--framing", "lsp")
	if code != int(fault.Usage) {
		t.Errorf("--framing lsp: exit = %d, want %d", code, fault.Usage)
	}
	if !strings.Contains(errb, "unknown --framing") {
		t.Errorf("--framing lsp must say why: %q", errb)
	}
}

// A domain-specific flag whose domain is not served is refused rather than ignored.
func TestMCP_AFlagWhoseDomainIsNotServedIsRefused(t *testing.T) {
	cases := []struct{ only, flag string }{
		{"explore", "--allow-writes"},
		// Boolean flags, so a missing value cannot fail the parse before the domain rule applies.
		{"explore", "--verify-baseline"},
		{"review", "--no-capture"},
	}
	for _, c := range cases {
		code, _, errb := run(t, "mcp", "--only", c.only, c.flag)
		if code != int(fault.Usage) {
			t.Errorf("--only %s %s: exit = %d, want %d — a flag that would do nothing must be refused", c.only, c.flag, code, fault.Usage)
		}
		if !strings.Contains(errb, c.flag) {
			t.Errorf("the refusal must NAME the flag it is refusing: %q", errb)
		}
		if !strings.Contains(errb, "would do nothing") {
			t.Errorf("the refusal must say why: %q", errb)
		}
	}
}

// A flag is accepted when its domain is served.
// The domain rule is driven directly, since a launch without --help would serve stdio.
func TestMCP_AFlagIsAcceptedWhenItsDomainIsServed(t *testing.T) {
	cases := []struct {
		flag   string
		domain mcpserve.Domain
		want   int
	}{
		{"allow-writes", mcpserve.DomainReview, int(fault.OK)},
		{"allow-writes", mcpserve.DomainAll, int(fault.OK)},
		{"no-capture", mcpserve.DomainExplore, int(fault.OK)},
		{"no-capture", mcpserve.DomainAll, int(fault.OK)},
		// Controls: the same flags are refused when their domain is not served.
		{"allow-writes", mcpserve.DomainExplore, int(fault.Usage)},
		{"no-capture", mcpserve.DomainReview, int(fault.Usage)},
	}
	for _, c := range cases {
		fs := flag.NewFlagSet("mcp", flag.ContinueOnError)
		fs.Bool("allow-writes", false, "")
		fs.Bool("no-capture", false, "")
		if err := fs.Parse([]string{"--" + c.flag}); err != nil {
			t.Fatal(err)
		}
		var errb strings.Builder
		if got := refuseForeignFlags(fs, c.domain, &errb); got != c.want {
			t.Errorf("--%s with domain %q: exit = %d, want %d (%s)", c.flag, c.domain, got, c.want, errb.String())
		}
	}
}

// Every flag in the refusal table must exist on the composed command, so a renamed flag cannot
// silently escape the rule.
func TestMCP_TheRefusalTableNamesRealFlags(t *testing.T) {
	_, out, _ := run(t, "mcp", "--help")
	help := out
	if help == "" {
		// --help on a FlagSet writes to the error writer; take whichever carried it.
		_, _, errb := run(t, "mcp", "--help")
		help = errb
	}
	for name := range domainFlags {
		if !strings.Contains(help, "-"+name) {
			t.Errorf("the refusal table names %q, which `aimesh mcp --help` does not declare", name)
		}
	}
}
