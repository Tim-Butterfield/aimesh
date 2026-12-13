// Package fake is a deterministic model adapter used only as an internal test harness, never as a
// user-configurable adapter. A scenario string selects its behavior, so tests can drive every code path
// (valid, empty, malformed, schema-invalid, duplicate, identity mismatch, timeout) without a network or
// a real CLI. Applications resolve the `fake` name only when Enabled reports true, so for users it
// fails as an unknown name.
package fake

import (
	"context"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"sync/atomic"

	"github.com/Tim-Butterfield/aimesh/internal/calllabel"
	"github.com/Tim-Butterfield/modelcall"
)

// EnvVar is the internal gate for the fake harness. It is documented only in CONTRIBUTING.md, never
// in user documentation.
const EnvVar = "AIMESH_INTERNAL_FAKE"

// Enabled reports whether the internal fake harness is unlocked (AIMESH_INTERNAL_FAKE=1). Every
// application path that resolves the `fake` adapter checks it, and otherwise fails as for an unknown
// name.
func Enabled() bool { return os.Getenv(EnvVar) == "1" }

// Scenario selects the fake's behavior.
type Scenario string

// Scenarios.
const (
	Valid              Scenario = "valid"
	Empty              Scenario = "empty"
	Malformed          Scenario = "malformed"
	SchemaInvalid      Scenario = "schema_invalid"
	Duplicate          Scenario = "duplicate"
	IdentityMismatch   Scenario = "identity_mismatch"
	Timeout            Scenario = "timeout"
	Churn              Scenario = "churn"                // a different result each call, so a run never converges (drives the outer-cap halt)
	MalformedThenValid Scenario = "malformed_then_valid" // first call malformed, then valid (drives the schema-failure retry)
	UnshownFile        Scenario = "unshown_file"         // a result targeting a file not in the workspace (apply-safety gate)
	// ProtectedPath reports two issues, one against a workspace file and one against `.env`, which the
	// write denylist protects. It drives the partial-refusal contract: the first is applied, the second
	// is refused and recorded, and the run does not report a clean success.
	ProtectedPath Scenario = "protected_path"
	ExitError     Scenario = "exit_error" // exits 1 with diagnostic stderr and no Go error (a Class A adapter exit)
)

// Adapter is the fake ModelAccess.
type Adapter struct {
	Scenario Scenario
	n        atomic.Int64 // call counter (drives the churn scenario); atomic because parallel seats share one instance
}

// New returns a fake adapter for a scenario (defaults to Valid).
func New(s Scenario) *Adapter {
	if s == "" {
		s = Valid
	}
	return &Adapter{Scenario: s}
}

// Name returns the fixed registry key "fake".
func (a *Adapter) Name() string { return "fake" }

// Available always reports true: the fake adapter is built in and needs no binary.
func (a *Adapter) Available() (bool, string) { return true, "built-in deterministic fake adapter" }

// Invoke returns deterministic output for the configured scenario, judged through modelcall.Finish as
// proving evidence that the requested model served the call (or, for IdentityMismatch, that
// "fake-9-wrong" did). It honors ctx cancellation so cancellation tests are deterministic.
func (a *Adapter) Invoke(ctx context.Context, c modelcall.Call) (modelcall.Result, error) {
	if err := ctx.Err(); err != nil {
		return modelcall.Result{ExitCode: modelcall.ExitCodeCanceled, Stderr: []byte("fake: canceled")}, err
	}
	if err := c.Validate(); err != nil {
		return modelcall.Result{ExitCode: modelcall.ExitCodeRefused, Stderr: []byte(err.Error())}, err
	}
	n := int(a.n.Add(1))
	served := c.Model
	target := firstFile(c.WorkDir)
	ok := func(stdout []byte) (modelcall.Result, error) {
		return modelcall.Finish(c, modelcall.Result{ExitCode: 0, Stdout: stdout}, modelcall.Observation{
			Evidence: modelcall.EvidenceProving, Source: "fake", Candidates: []modelcall.Candidate{{Model: served}},
		})
	}

	// The author self-check phase gets a deterministic result in a different kind and location than
	// valid(), so fingerprints do not collide.
	if calllabel.Phase(ctx) == "semantic_author_review" { // opaque phase label
		return ok(selfReview(target))
	}

	switch a.Scenario {
	case Churn:
		return ok(churn(target, n))
	case MalformedThenValid:
		// first call: malformed (drives the schema-failure retry); then valid
		if n == 1 {
			return ok([]byte(`{"schemaVersion":1,"role":"reviewer","verdict":"request_changes","findings":[{"id":"F-001"`))
		}
		return ok(valid(target))
	case Timeout:
		return modelcall.Result{ExitCode: modelcall.ExitCodeTimeout, Stderr: []byte("fake: simulated timeout"), Signal: modelcall.SignalTimeout}, fmt.Errorf("fake: timeout: %w", context.DeadlineExceeded)
	case ExitError:
		// A non-zero exit with no Go error (a Class A adapter exit). The stderr contains a home path
		// and an API-key-shaped token so tests can prove the sanitizer redacts both. The signal is the
		// one a real adapter would classify from this output.
		// Like a real adapter, it records the requested identity through Finish, with no evidence.
		return modelcall.Finish(c, modelcall.Result{ExitCode: 1, Signal: modelcall.SignalLoginRequired, Stderr: []byte(
			"codex-cli: error: request failed (HTTP 401 Unauthorized)\n" +
				"  config: /Users/example/.codex/auth.json\n" +
				"  API_KEY=sk-fake-abcdef0123456789abcdef\n" +
				"  hint: run `codex login` and retry")}, modelcall.Observation{})
	case Malformed:
		return ok([]byte(`{"schemaVersion":1,"role":"reviewer","verdict":"request_changes","findings":[{"id":"F-001"`))
	case SchemaInvalid:
		return ok([]byte(`{"schemaVersion":1,"role":"reviewer","phase":"semantic_iterate","verdict":"request_changes","findings":[{"id":"F-001","kind":"bug","title":"bad enum"}]}`))
	case IdentityMismatch:
		// Proving evidence of another model: a proven mismatch, which halts the run (Class E).
		served = "fake-9-wrong"
		return ok(approve())
	case Empty:
		return ok(approve())
	case Duplicate:
		return ok(duplicate(target))
	case ProtectedPath:
		return ok(protectedPath(target))
	case UnshownFile:
		return ok([]byte(`{"schemaVersion":1,"role":"reviewer","phase":"semantic_iterate","summary":"phantom","verdict":"request_changes","findings":[{"id":"F-1","kind":"fail","severity":"high","title":"Phantom","file":"ghost-not-in-ws.go","location":"1","source":"reviewer"}]}`))
	default: // Valid
		return ok(valid(target))
	}
}

func approve() []byte {
	return []byte(`{"schemaVersion":1,"role":"reviewer","phase":"semantic_iterate","summary":"No actionable issues.","verdict":"approve","findings":[]}`)
}

func valid(target string) []byte {
	return fmt.Appendf(nil, `{"schemaVersion":1,"role":"reviewer","phase":"semantic_iterate","summary":"One issue found.","verdict":"request_changes","findings":[{"id":"F-001","kind":"fail","severity":"high","title":"Example finding","detail":"A deterministic finding from the fake adapter.","suggestion":"Address it.","file":%q,"location":"1","source":"reviewer","primitive":"P1"}]}`, target)
}

func selfReview(target string) []byte {
	return fmt.Appendf(nil, `{"schemaVersion":1,"role":"author_remediator","phase":"semantic_author_review","summary":"Host self-review.","verdict":"request_changes","findings":[{"id":"H-001","kind":"risk","severity":"medium","title":"Host self-review note","detail":"A deterministic self-review finding from the fake host.","file":%q,"location":"90","source":"reviewer","primitive":"P1"}]}`, target)
}

func churn(target string, n int) []byte {
	// a new line location each call → a new fingerprint → never already_addressed
	loc := fmt.Sprintf("%d", n*100)
	return fmt.Appendf(nil, `{"schemaVersion":1,"role":"reviewer","phase":"semantic_iterate","summary":"churning","verdict":"request_changes","findings":[{"id":"F-%d","kind":"fail","severity":"high","title":"Churn %d","file":%q,"location":%q,"source":"reviewer"}]}`, n, n, target, loc)
}

// protectedPath returns one ordinary issue and one aimed at `.env`, with different kinds and locations
// so they cannot be deduplicated, and the ordinary one first so the refusal happens mid-set.
func protectedPath(target string) []byte {
	return fmt.Appendf(nil, `{"schemaVersion":1,"role":"reviewer","phase":"semantic_iterate","summary":"One ordinary issue and one in a protected file.","verdict":"request_changes","findings":[{"id":"F-001","kind":"fail","severity":"high","title":"Example finding","detail":"A deterministic finding from the fake adapter.","suggestion":"Address it.","file":%q,"location":"1","source":"reviewer","primitive":"P1"},{"id":"F-002","kind":"risk","severity":"high","title":"Secret in env file","detail":"A deterministic finding aimed at a protected path.","suggestion":"Rotate it.","file":".env","location":"3","source":"reviewer","primitive":"P1"}]}`, target)
}

func duplicate(target string) []byte {
	return fmt.Appendf(nil, `{"schemaVersion":1,"role":"reviewer","phase":"semantic_iterate","summary":"Same issue twice.","verdict":"request_changes","findings":[{"id":"F-001","kind":"fail","severity":"medium","title":"Dup A","file":%q,"location":"1","source":"reviewer"},{"id":"F-002","kind":"fail","severity":"high","title":"Dup B","file":%q,"location":"1","source":"reviewer"}]}`, target, target)
}

// firstFile returns the workspace-relative path of the first regular file under root (sorted), so
// synthesized results target a real file, or "main.go" when there is none.
func firstFile(root string) string {
	if root == "" {
		return "main.go"
	}
	var found []string
	_ = filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return nil
		}
		rel, rerr := filepath.Rel(root, p)
		if rerr == nil {
			found = append(found, rel)
		}
		return nil
	})
	if len(found) == 0 {
		return "main.go"
	}
	sort.Strings(found)
	return found[0]
}
