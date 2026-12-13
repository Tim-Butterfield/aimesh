package cli

// These tests cover --allow-protected-path on every surface that takes it: the CLI run, and the
// `review acp` and `review mcp` launch flags. A waiver is parsed by one function, so a refused waiver
// must read the same, with the same reason and exit code, wherever it is given.

import (
	"bytes"
	"flag"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/Tim-Butterfield/aimesh/internal/fault"
	"github.com/Tim-Butterfield/aimesh/internal/launchflags"
	"github.com/Tim-Butterfield/aimesh/internal/mcpflags"
	runmgr "github.com/Tim-Butterfield/aimesh/internal/review/manager/run"
	"github.com/Tim-Butterfield/aimesh/internal/review/surface/mcp"
	"github.com/Tim-Butterfield/aimesh/internal/scope"
)

// waiverRoot returns a canonical directory holding one ordinary file, usable as a workspace and as a
// --root ceiling.
func waiverRoot(t *testing.T) string {
	t.Helper()
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "a.go"), []byte("package a\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	return root
}

// A refused waiver is refused at parse on the CLI run, the ACP launch and the MCP launch, with the
// same usage exit and the same refusal text.
func TestWaiver_RefusalParityAcrossSurfaces(t *testing.T) {
	root := waiverRoot(t)
	outside := filepath.Join(t.TempDir(), ".claude")
	cases := []struct {
		name, waiver string
		reason       scope.Reason
	}{
		{"git hook", filepath.Join(root, ".git", "hooks", "x"), scope.ReasonWaiverUnwaivable},
		{"state directory", filepath.Join(root, ".aimesh", "config.yaml"), scope.ReasonWaiverUnwaivable},
		{"secret", filepath.Join(root, ".env"), scope.ReasonWaiverUnwaivable},
		{"outside the roots", outside, scope.ReasonWaiverOutsideRoot},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, want := runmgr.ValidateWaivers([]string{tc.waiver}, []string{root})
			if fault.ReasonOf(want) != string(tc.reason) {
				t.Fatalf("ValidateWaivers reason = %q, want %q (%v)", fault.ReasonOf(want), tc.reason, want)
			}
			surfaces := map[string][]string{
				"cli": {"review", "--report", "--allow-protected-path", tc.waiver, root},
				"acp": {"acp", "--root", root, "--allow-protected-path", tc.waiver},
				"mcp": {"mcp", "--root", root, "--allow-protected-path", tc.waiver},
			}
			for surface, args := range surfaces {
				code, _, errs := run(t, args...)
				if code != int(fault.Usage) {
					t.Errorf("%s: exit = %d, want %d (usage); stderr=%s", surface, code, fault.Usage, errs)
				}
				if !strings.Contains(errs, want.Error()) {
					t.Errorf("%s: stderr does not carry the shared refusal\n got: %s\nwant: %s", surface, errs, want.Error())
				}
			}
		})
	}
}

// An unwaivable name is refused on a server with no --root ceiling too: only containment needs one.
func TestWaiver_ServersRefuseAnUnwaivableNameWithoutACeiling(t *testing.T) {
	bad := filepath.Join(waiverRoot(t), ".git", "hooks", "x")
	for _, surface := range []string{"acp", "mcp"} {
		code, _, errs := run(t, surface, "--allow-protected-path", bad)
		if code != int(fault.Usage) || !strings.Contains(errs, string(scope.ReasonWaiverUnwaivable)) {
			t.Errorf("%s: exit = %d, stderr = %s; want a usage refusal with %s", surface, code, errs, scope.ReasonWaiverUnwaivable)
		}
	}
}

// The launch resolver both agent surfaces share accepts a waiver inside the ceiling, canonicalizes it
// and announces it.
func TestWaiver_LaunchPolicyCarriesAndAnnouncesTheWaivers(t *testing.T) {
	root := waiverRoot(t)
	waiver := filepath.Join(root, ".claude", "hooks")
	for _, surface := range []string{"acp", "mcp"} {
		fs := flag.NewFlagSet(surface, flag.ContinueOnError)
		resolve := registerWritePolicyFlags(fs, surface)
		if err := fs.Parse([]string{"--allow-protected-path", waiver}); err != nil {
			t.Fatal(err)
		}
		var errw bytes.Buffer
		policy, ok := resolve(&errw, []string{root})
		if !ok {
			t.Fatalf("%s: a waiver inside the ceiling was refused: %s", surface, errw.String())
		}
		if !slices.Equal(policy.ProtectedWaivers, []string{waiver}) {
			t.Errorf("%s: ProtectedWaivers = %v, want [%s]", surface, policy.ProtectedWaivers, waiver)
		}
		if !strings.Contains(errw.String(), scope.WaiverFlag+" "+waiver) {
			t.Errorf("%s: the waiver in force was not announced: %q", surface, errw.String())
		}
	}
}

// The MCP server built from launch flags carries the waivers to every run it starts.
func TestWaiver_MCPServerCarriesTheWaivers(t *testing.T) {
	root := waiverRoot(t)
	waiver := filepath.Join(root, ".vscode")
	fs := flag.NewFlagSet("mcp", flag.ContinueOnError)
	sh := mcpflags.Register(fs, mcp.DefaultWaitSeconds)
	build := RegisterMCPFlags(fs, sh, launchflags.RegisterAdapters(fs), launchflags.RegisterWrites(fs))
	if err := fs.Parse([]string{"--root", root, "--allow-protected-path", waiver}); err != nil {
		t.Fatal(err)
	}
	var errw bytes.Buffer
	srv, code := build(&errw)
	if srv == nil {
		t.Fatalf("build refused (exit %d): %s", code, errw.String())
	}
	if !slices.Equal(srv.ProtectedWaivers, []string{waiver}) {
		t.Errorf("ProtectedWaivers = %v, want [%s]", srv.ProtectedWaivers, waiver)
	}
}

// A CLI dry run over a workspace inside agent configuration is refused without a waiver and admitted
// with one naming it; a waiver for a sibling does not admit it.
func TestWaiver_CLIDryRunAdmitsOnlyTheWaivedRoot(t *testing.T) {
	hermeticReview(t, "valid")
	base := waiverRoot(t)
	ws := filepath.Join(base, ".claude", "hooks")
	sibling := filepath.Join(base, ".claude", "agents")
	for _, d := range []string{ws, sibling} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(ws, "pre.py"), []byte("print('x')\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if code, _, errs := run(t, "review", "--report", "--dry-run", "--profile", "fake-smoke", ws); code == int(fault.OK) {
		t.Fatalf("a workspace inside .claude was admitted without a waiver: %s", errs)
	}
	// The sibling waiver lies outside this workspace, so it is refused at parse rather than ignored.
	if code, _, errs := run(t, "review", "--report", "--dry-run", "--profile", "fake-smoke", "--allow-protected-path", sibling, ws); code != int(fault.Usage) || !strings.Contains(errs, string(scope.ReasonWaiverOutsideRoot)) {
		t.Fatalf("a sibling waiver: exit = %d, stderr = %s; want a usage refusal with %s", code, errs, scope.ReasonWaiverOutsideRoot)
	}
	code, _, errs := run(t, "review", "--report", "--dry-run", "--profile", "fake-smoke", "--allow-protected-path", ws, ws)
	if code != int(fault.OK) {
		t.Fatalf("a waiver naming the workspace did not admit it: exit = %d, stderr = %s", code, errs)
	}
	if !strings.Contains(errs, scope.WaiverFlag+" "+ws) {
		t.Errorf("the waiver in force was not announced: %s", errs)
	}
}
