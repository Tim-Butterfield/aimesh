package identity

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/Tim-Butterfield/modelcall"
	"github.com/Tim-Butterfield/modelcall/shell"
)

// grokFixtures returns modelcall's recorded grok replies for the modelcall source this build resolves
// (go.mod, or a GOWORK pointing at a local checkout). modelcall owns grok's rules; these tests check that
// aimesh records what modelcall judges from those replies.
func grokFixtures(t *testing.T) string {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("replays through a POSIX stub binary")
	}
	out, err := exec.Command("go", "list", "-m", "-f", "{{.Dir}}", "github.com/Tim-Butterfield/modelcall").Output()
	if err != nil {
		t.Fatalf("locate modelcall source: %v", err)
	}
	dir := filepath.Join(strings.TrimSpace(string(out)), "shell", "testdata", "grok")
	if _, err := os.Stat(filepath.Join(dir, "real-cursor-envelope-4-7")); err != nil {
		t.Skipf("the resolved modelcall has no cursor.com sign-in recording (%v)", err)
	}
	return dir
}

// replayGrok runs modelcall's grok-cli adapter against a stub binary that prints a recorded reply's
// stdout and exit code, the way a review seat calls it. spawned reports whether the stub ran.
func replayGrok(t *testing.T, fixture, model, effort string) (res modelcall.Result, spawned bool, err error) {
	t.Helper()
	tmp := t.TempDir()
	marker := filepath.Join(tmp, "spawned")
	code := "0"
	if b, rerr := os.ReadFile(filepath.Join(fixture, "exit-code.txt")); rerr == nil {
		code = strings.TrimSpace(string(b))
	}
	bin := filepath.Join(tmp, "grok")
	script := "#!/bin/sh\ncat >/dev/null\n: > '" + marker + "'\ncat '" + filepath.Join(fixture, "stdout.txt") + "'\nexit " + code + "\n"
	if werr := os.WriteFile(bin, []byte(script), 0o755); werr != nil {
		t.Fatal(werr)
	}
	a := shell.New(shell.Recipes()["grok-cli"], bin, time.Minute)
	res, err = modelcall.Invoke(context.Background(), a, Call("grok-cli", model, effort, "", "reply PONG"))
	_, serr := os.Stat(marker)
	return res, serr == nil, err
}

// A grok.com sign-in reports xAI's "-build" serving name, which is proving: the seat verifies.
func TestGrokReplay_BuildNameVerifies(t *testing.T) {
	dir := grokFixtures(t)
	res, _, err := replayGrok(t, filepath.Join(dir, "real-envelope-4-7-build"), "grok-4.7", "low")
	if err != nil {
		t.Fatalf("invoke: %v", err)
	}
	if got := StatusOf(res.Identity, Call("grok-cli", "grok-4.7", "low", "", "p"), "grok-cli"); got != StatusVerified {
		t.Errorf("status = %q, want %q", got, StatusVerified)
	}
	if got := TierOf(res.Identity.Evidence()); got != TierEnvelope {
		t.Errorf("tier = %q, want %q", got, TierEnvelope)
	}
}

// A cursor.com sign-in reports the requested id unchanged, which may be the request repeated back: the
// seat is reported, a caveat that neither verifies nor halts.
func TestGrokReplay_CursorNameIsReported(t *testing.T) {
	dir := grokFixtures(t)
	res, _, err := replayGrok(t, filepath.Join(dir, "real-cursor-envelope-4-7"), "grok-4.7", "low")
	if err != nil {
		t.Fatalf("a reported name must not fail the call: %v", err)
	}
	got := StatusOf(res.Identity, Call("grok-cli", "grok-4.7", "low", "", "p"), "grok-cli")
	if got != StatusReported {
		t.Errorf("status = %q, want %q", got, StatusReported)
	}
	if !Caveat(got) {
		t.Errorf("a reported seat must be a caveat")
	}
	if tier := TierOf(res.Identity.Evidence()); tier != TierCLIStatus {
		t.Errorf("tier = %q, want %q", tier, TierCLIStatus)
	}
}

// An effort-suffixed grok id is refused before the CLI is started, with the separate effort named.
func TestGrokReplay_EffortSuffixRefusedBeforeSpawn(t *testing.T) {
	dir := grokFixtures(t)
	_, spawned, err := replayGrok(t, filepath.Join(dir, "real-cursor-envelope-4-7-high"), "grok-4.7-high", "")
	if err == nil {
		t.Fatal("grok-4.7-high must be refused")
	}
	if spawned {
		t.Error("the refusal must come before the CLI is started")
	}
	if !strings.Contains(err.Error(), `"grok-4.7"`) || !strings.Contains(err.Error(), `"high"`) {
		t.Errorf("refusal must name the base id and the effort: %v", err)
	}
}
