package run

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Tim-Butterfield/aimesh/internal/audit"
	"github.com/Tim-Butterfield/aimesh/internal/calllabel"
	"github.com/Tim-Butterfield/aimesh/internal/fake"
	"github.com/Tim-Butterfield/aimesh/internal/fault"
	"github.com/Tim-Butterfield/aimesh/internal/review"
	"github.com/Tim-Butterfield/aimesh/internal/review/access/config"
	"github.com/Tim-Butterfield/aimesh/internal/review/engine/adjudication"
	"github.com/Tim-Butterfield/modelcall"
)

// matrixFake is a deterministic in-process stand-in for ANY adapter name. It returns
// schema-valid reviewer output for reviewer/cross_check/verifier phases and schema-valid
// host-adjudication output for semantic_adjudicate, and echoes the requested model so
// identity verifies — so every adapter/role combination can be exercised with NO real
// CLI, network, or auth. (It stands in for the shell adapters at the ReviewManager layer;
// real provider auth/identity is verify-on-provision and not exercised here.)
type matrixFake struct{ name string }

func (f matrixFake) Name() string              { return f.name }
func (f matrixFake) Available() (bool, string) { return true, "matrix fake (test)" }
func (f matrixFake) Invoke(ctx context.Context, c modelcall.Call) (modelcall.Result, error) {
	if calllabel.Phase(ctx) == string(review.PhaseAdjudicate) {
		js := `{"schemaVersion":1,"role":"author_remediator","phase":"semantic_adjudicate","adjudications":[{"findingId":"f1","validity":"valid","decisionState":"reported_valid","reasoning":"matrix host ok"}]}`
		return judged(c, modelcall.Result{ExitCode: 0, Stdout: []byte(js)}, review.EvidenceEnvelope, c.Model)
	}
	js := fmt.Sprintf(`{"schemaVersion":1,"role":%q,"phase":%q,"summary":"s","verdict":"request_changes","findings":[{"id":"M1","kind":"fail","severity":"high","title":"matrix finding","file":"main.go","location":"1","source":"reviewer"}]}`,
		calllabel.Role(ctx), calllabel.Phase(ctx))
	return judged(c, modelcall.Result{ExitCode: 0, Stdout: []byte(js)}, review.EvidenceEnvelope, c.Model)
}

// matrixWantActual is the model the matrixFake echoes back for adapter `name` — "mm", except
// devin-cli, whose lane carries the Devin display name (the real adapter renders it into the slug).
func matrixWantActual(name string) string {
	if name == "devin-cli" {
		return "Claude Opus 4.8"
	}
	return "mm"
}

// matrixManager pins exactly one role to adapter `name` (a matrixFake), keeping the
// other lanes on the deterministic `fake` adapter.
func matrixManager(t *testing.T, role review.Role, name string) *Manager {
	t.Helper()
	cfg := config.Default()
	// devin-cli is name-bound: its modelArg is a Devin display name that the resolver
	// renders into a slug, so use a valid brand-prefixed display name there.
	am := config.AdapterModel{ModelArg: "mm"}
	if name == "devin-cli" {
		am = config.AdapterModel{ModelArg: "Claude Opus 4.8", Effort: "medium"}
	}
	cfg.ModelCatalog["matrix-model"] = config.CatalogEntry{
		Provider: "x", CanonicalModel: "mm",
		Adapters: map[string]config.AdapterModel{name: am},
	}
	if _, ok := cfg.Adapters[name]; !ok {
		cfg.Adapters[name] = config.Adapter{ModelIdentity: "self_report"}
	}
	pin := func(r review.Role, exec string) config.Lane {
		if r == role {
			return config.Lane{Execution: exec, Adapter: name, Model: "matrix-model"}
		}
		return config.Lane{Execution: exec, Adapter: "fake", Model: "fake-model"}
	}
	lanes := map[string]config.Lane{
		"author_remediator": pin(review.RoleAuthorRemediator, "host"),
		"reviewer":          pin(review.RoleReviewer, "adapter"),
	}
	if role == review.RoleCrossCheck {
		lanes["cross_check"] = config.Lane{Execution: "adapter", Adapter: name, Model: "matrix-model"}
	}
	if role == review.RoleVerifier {
		lanes["verifier"] = config.Lane{Execution: "adapter", Adapter: name, Model: "matrix-model"}
	}
	cfg.Profiles["matrix"] = config.Profile{Description: "matrix", AdapterPreference: []string{name, "fake"}, Lanes: lanes}
	adapters := map[string]modelcall.Adapter{"fake": fake.New(fake.Valid)}
	if name != "fake" {
		adapters[name] = matrixFake{name: name}
	}
	return &Manager{Cfg: cfg, Adapters: adapters, ArtifactDir: t.TempDir(), TempBase: t.TempDir()}
}

// syntheticAdjManager pins reviewer to the deterministic `fake` (its scenario controls whether the
// reviewer yields findings) and author_remediator to a NON-fake in-process host (matrixFake) — the
// shape ACP validation exercises. cross_check/verifier are unconfigured.
func syntheticAdjManager(t *testing.T, reviewerScenario fake.Scenario) *Manager {
	t.Helper()
	cfg := config.Default()
	cfg.Adapters["host-cli"] = config.Adapter{ModelIdentity: "invocation_tag"}
	cfg.ModelCatalog["host-model"] = config.CatalogEntry{
		Provider: "x", CanonicalModel: "mm", Adapters: map[string]config.AdapterModel{"host-cli": {ModelArg: "mm"}},
	}
	cfg.Profiles["synth"] = config.Profile{
		Description: "synthetic adjudication test", AdapterPreference: []string{"host-cli", "fake"},
		Lanes: map[string]config.Lane{
			"author_remediator": {Execution: "host", Adapter: "host-cli", Model: "host-model"},
			"reviewer":          {Execution: "adapter", Adapter: "fake", Model: "fake-model"},
		},
	}
	return &Manager{
		Cfg:         cfg,
		Adapters:    map[string]modelcall.Adapter{"fake": fake.New(reviewerScenario), "host-cli": matrixFake{name: "host-cli"}},
		ArtifactDir: t.TempDir(), TempBase: t.TempDir(),
	}
}

// rejectThenBreakHost adjudicates every finding invalid on its first call and answers every later call
// (the final self-critique) with output that never parses.
type rejectThenBreakHost struct {
	mu    sync.Mutex
	calls int
}

func (h *rejectThenBreakHost) Name() string { return "host-cli" }
func (h *rejectThenBreakHost) Available() (bool, string) {
	return true, "reject-then-break host (test)"
}
func (h *rejectThenBreakHost) Invoke(ctx context.Context, c modelcall.Call) (modelcall.Result, error) {
	h.mu.Lock()
	h.calls++
	n := h.calls
	h.mu.Unlock()
	if n > 1 {
		return judged(c, modelcall.Result{Stdout: []byte("not json")}, review.EvidenceEnvelope, c.Model)
	}
	var adjs []string
	for _, m := range findingIDRe.FindAllStringSubmatch(c.Prompt, -1) {
		adjs = append(adjs, fmt.Sprintf(`{"findingId":%q,"validity":"invalid","decisionState":"invalid","reasoning":"rejected"}`, m[1]))
	}
	js := `{"schemaVersion":1,"role":"author_remediator","phase":"semantic_adjudicate","adjudications":[` + strings.Join(adjs, ",") + `]}`
	return judged(c, modelcall.Result{Stdout: []byte(js)}, review.EvidenceEnvelope, c.Model)
}

// TestSelfCritiqueHalt_KeepsTheCompletedReview: a halt in the final self-critique still returns the
// findings and decisions the completed cycle adjudicated, though nothing was committed.
func TestSelfCritiqueHalt_KeepsTheCompletedReview(t *testing.T) {
	m := syntheticAdjManager(t, fake.Valid)
	host := &rejectThenBreakHost{}
	m.Adapters["host-cli"] = host
	ws, _ := makeWorkspace(t)
	out, err := m.Run(Request{Workspace: ws, Mode: review.ModeReport, Surface: "cli", Profile: "synth"})
	if fault.CodeOf(err) != fault.Internal || fault.ReasonOf(err) != "host_adjudication_unparseable" {
		t.Fatalf("want the self-critique's Class G halt, got %v", err)
	}
	mustExist(t, filepath.Join(out.RunDir, "calls", "c-final-selfcritique", "prompt.md"))
	if len(out.Findings) == 0 || len(out.Decisions) != len(out.Findings) {
		t.Fatalf("the halted outcome must carry the completed review: findings=%d decisions=%d", len(out.Findings), len(out.Decisions))
	}
	for i, d := range out.Decisions {
		if d.Valid || d.State != review.StateInvalid {
			t.Errorf("decision %d = %+v, want the host's invalid verdict", i, d)
		}
	}
}

// TestDefault_NoSmokeEnvOrRealCLIRequired proves the default test path needs no
// REVIEWMESH_SMOKE_* gate and no real provider CLI — it runs entirely on in-process
// fakes even for a real adapter NAME like claude-code.
func TestDefault_NoSmokeEnvOrRealCLIRequired(t *testing.T) {
	for _, e := range []string{"REVIEWMESH_SMOKE_CLAUDE", "REVIEWMESH_SMOKE_CODEX", "REVIEWMESH_SMOKE_AGY", "REVIEWMESH_SMOKE_DEVIN"} {
		t.Setenv(e, "") // explicitly unset; the path must not depend on these
	}
	m := matrixManager(t, review.RoleReviewer, "claude-code")
	ws, _ := makeWorkspace(t)
	out, err := m.Run(Request{Workspace: ws, Mode: review.ModeReport, Surface: "cli", Profile: "matrix"})
	if err != nil {
		t.Fatalf("default path must run with no smoke env and no real CLI: %v", err)
	}
	// the "claude-code" lane resolved to the in-process matrixFake, not a real binary
	if cs := readCallStatus(t, out.RunDir, "c-0001"); cs.Adapter != "claude-code" || cs.ActualModel != matrixWantActual("claude-code") {
		t.Errorf("expected in-process matrix fake for claude-code, got adapter=%q model=%q", cs.Adapter, cs.ActualModel)
	}
}

// selfReportFake reports self_report evidence with a matching model — the weaker
// disposition that must be recorded as self_reported (not verified) and must proceed.
type selfReportFake struct{}

func (selfReportFake) Name() string              { return "selfreport" }
func (selfReportFake) Available() (bool, string) { return true, "self-report fake" }
func (selfReportFake) Invoke(ctx context.Context, c modelcall.Call) (modelcall.Result, error) {
	js := fmt.Sprintf(`{"schemaVersion":1,"role":%q,"phase":%q,"summary":"s","verdict":"approve","findings":[]}`, calllabel.Role(ctx), calllabel.Phase(ctx))
	return judged(c, modelcall.Result{ExitCode: 0, Stdout: []byte(js)}, review.EvidenceSelfReport, c.Model)
}

func TestIdentity_SelfReportedProceedsAndIsRecorded(t *testing.T) {
	cfg := config.Default()
	cfg.ModelCatalog["sr-model"] = config.CatalogEntry{Provider: "x", CanonicalModel: "sr", Adapters: map[string]config.AdapterModel{"selfreport": {ModelArg: "sr"}}}
	cfg.Adapters["selfreport"] = config.Adapter{ModelIdentity: "self_report"}
	cfg.Profiles["sr"] = config.Profile{AdapterPreference: []string{"selfreport"}, Lanes: map[string]config.Lane{
		"author_remediator": {Execution: "host", Adapter: "fake", Model: "fake-model"},
		"reviewer":          {Execution: "adapter", Adapter: "selfreport", Model: "sr-model"},
	}}
	m := &Manager{
		Cfg:         cfg,
		Adapters:    map[string]modelcall.Adapter{"fake": fake.New(fake.Valid), "selfreport": selfReportFake{}},
		ArtifactDir: t.TempDir(), TempBase: t.TempDir(),
	}
	ws, _ := makeWorkspace(t)
	out, err := m.Run(Request{Workspace: ws, Mode: review.ModeReport, Surface: "cli", Profile: "sr"})
	if err != nil {
		t.Fatalf("a self-reported (matching) identity must proceed, not halt: %v", err)
	}
	cs := readCallStatus(t, out.RunDir, "c-0001")
	if cs.VerificationStatus != review.VerifSelfReported {
		t.Errorf("verificationStatus = %q, want self_reported", cs.VerificationStatus)
	}
	if cs.IdentityEvidence != review.EvidenceSelfReport {
		t.Errorf("identityEvidence = %q, want self_report", cs.IdentityEvidence)
	}
}

// namedFake is an adapter that is nothing but its registry name.
type namedFake string

func (n namedFake) Name() string              { return string(n) }
func (n namedFake) Available() (bool, string) { return true, "" }
func (n namedFake) Invoke(context.Context, modelcall.Call) (modelcall.Result, error) {
	return modelcall.Result{}, nil
}

// TestWantsSelfReport proves the prompt gating: ONLY an adapter whose built-in recipe's evidence is a
// self-report is asked for the inline identity wrapper — proving-evidence recipes, recipes with no
// evidence and adapters that are not built-in recipes are not.
func TestWantsSelfReport(t *testing.T) {
	for name, want := range map[string]bool{
		"agy-cli": true, "devin-cli": true,
		"claude-code": false, "codex-cli": false, "ollama": false, "selfreport": false, "fake": false,
	} {
		if got := wantsSelfReport(namedFake(name)); got != want {
			t.Errorf("wantsSelfReport(%s) = %v, want %v", name, got, want)
		}
	}
}

// selfReportMalformedFake carries a VALID self-reported identity but a MALFORMED inner result on every
// attempt — proving identity metadata can NEVER rescue a schema-invalid result.
type selfReportMalformedFake struct{}

func (selfReportMalformedFake) Name() string              { return "selfreport" }
func (selfReportMalformedFake) Available() (bool, string) { return true, "self-report malformed fake" }
func (selfReportMalformedFake) Invoke(ctx context.Context, c modelcall.Call) (modelcall.Result, error) {
	return judged(c, modelcall.Result{ExitCode: 0, Payload: []byte("this is not a valid result object")}, review.EvidenceSelfReport, c.Model)
}

// TestIdentity_SelfReportDoesNotRescueMalformedResult proves a self-report (even a matching one) does
// NOT make a schema-invalid result acceptable: it still corrective-retries and halts Class G, with no
// caveat committed.
func TestIdentity_SelfReportDoesNotRescueMalformedResult(t *testing.T) {
	cfg := config.Default()
	cfg.ModelCatalog["sr-model"] = config.CatalogEntry{Provider: "x", CanonicalModel: "sr", Adapters: map[string]config.AdapterModel{"selfreport": {ModelArg: "sr"}}}
	cfg.Adapters["selfreport"] = config.Adapter{ModelIdentity: "self_report"}
	cfg.Profiles["sr"] = config.Profile{AdapterPreference: []string{"selfreport"}, Lanes: map[string]config.Lane{
		"author_remediator": {Execution: "host", Adapter: "fake", Model: "fake-model"},
		"reviewer":          {Execution: "adapter", Adapter: "selfreport", Model: "sr-model"},
	}}
	m := &Manager{Cfg: cfg, Adapters: map[string]modelcall.Adapter{"fake": fake.New(fake.Valid), "selfreport": selfReportMalformedFake{}}, ArtifactDir: t.TempDir(), TempBase: t.TempDir()}
	ws, _ := makeWorkspace(t)
	out, err := m.Run(Request{Workspace: ws, Mode: review.ModeReport, Surface: "cli", Profile: "sr"})
	assertClassGAfterRetry(t, out, err)
	if len(out.IdentityCaveats) != 0 {
		t.Errorf("no caveat may be committed when the result never parses: %+v", out.IdentityCaveats)
	}
}

// assertClassGAfterRetry checks that a run halted Class G on an unparseable reviewer result after the
// corrective retry ran, rather than on any other halt.
func assertClassGAfterRetry(t *testing.T, out review.RunOutcome, err error) {
	t.Helper()
	if fault.CodeOf(err) != fault.Internal || fault.ReasonOf(err) != "reviewer_result_unparseable" {
		t.Fatalf("want a Class G reviewer_result_unparseable halt, got code=%d err=%v", fault.CodeOf(err), err)
	}
	if out.Halt == nil || *out.Halt != "G" {
		t.Fatalf("halt class = %v, want G", out.Halt)
	}
	mustExist(t, filepath.Join(out.RunDir, "calls", "c-0001", "retry-1", "prompt.md"))
}

// unknownIdentityFake runs fine and returns schema-valid output but reports NO model (EvidenceNone) —
// exactly like Devin/Antigravity. Its identity is UNKNOWN, which is NOT a mismatch.
type unknownIdentityFake struct{}

func (unknownIdentityFake) Name() string              { return "unknownid" }
func (unknownIdentityFake) Available() (bool, string) { return true, "unknown-identity fake" }
func (unknownIdentityFake) Invoke(ctx context.Context, c modelcall.Call) (modelcall.Result, error) {
	js := fmt.Sprintf(`{"schemaVersion":1,"role":%q,"phase":%q,"summary":"s","verdict":"approve","findings":[]}`, calllabel.Role(ctx), calllabel.Phase(ctx))
	return judged(c, modelcall.Result{ExitCode: 0, Stdout: []byte(js)}, review.EvidenceNone, "")
}

// mismatchFake returns schema-valid output but reports a DIFFERENT model than requested — a proven
// mismatch that must ALWAYS halt (even under the ACP caveat policy).
type mismatchFake struct{}

func (mismatchFake) Name() string              { return "mismatchid" }
func (mismatchFake) Available() (bool, string) { return true, "mismatch fake" }
func (mismatchFake) Invoke(ctx context.Context, c modelcall.Call) (modelcall.Result, error) {
	js := fmt.Sprintf(`{"schemaVersion":1,"role":%q,"phase":%q,"summary":"s","verdict":"approve","findings":[]}`, calllabel.Role(ctx), calllabel.Phase(ctx))
	return judged(c, modelcall.Result{ExitCode: 0, Stdout: []byte(js)}, review.EvidenceEnvelope, "totally-different-model")
}

// mutatingMismatchFake is mismatchFake that also changes the copy it runs in.
type mutatingMismatchFake struct{ mismatchFake }

func (f mutatingMismatchFake) Invoke(ctx context.Context, c modelcall.Call) (modelcall.Result, error) {
	if err := os.WriteFile(filepath.Join(c.WorkDir, "planted.go"), []byte("package x\n"), 0o644); err != nil {
		return modelcall.Result{}, err
	}
	return f.mismatchFake.Invoke(ctx, c)
}

// unknownThenValidFake returns unknown identity + MALFORMED output on attempt 1, then unknown identity
// + schema-valid output on attempt 2 — so the pending caveat must be committed only for the ACCEPTED
// (parsed) attempt, never the discarded malformed one.
type unknownThenValidFake struct{ n int }

func (f *unknownThenValidFake) Name() string              { return "unknownid" }
func (f *unknownThenValidFake) Available() (bool, string) { return true, "unknown-then-valid fake" }
func (f *unknownThenValidFake) Invoke(ctx context.Context, c modelcall.Call) (modelcall.Result, error) {
	f.n++
	if f.n == 1 {
		return judged(c, modelcall.Result{ExitCode: 0, Stdout: []byte("not json at all")}, review.EvidenceNone, "")
	}
	js := fmt.Sprintf(`{"schemaVersion":1,"role":%q,"phase":%q,"summary":"s","verdict":"approve","findings":[]}`, calllabel.Role(ctx), calllabel.Phase(ctx))
	return judged(c, modelcall.Result{ExitCode: 0, Stdout: []byte(js)}, review.EvidenceNone, "")
}

// unknownAlwaysMalformedFake returns unknown identity + malformed output on EVERY attempt → the review
// halts Class G (unparseable) after retry exhaustion, and NO caveat may be committed.
type unknownAlwaysMalformedFake struct{}

func (unknownAlwaysMalformedFake) Name() string              { return "unknownid" }
func (unknownAlwaysMalformedFake) Available() (bool, string) { return true, "always-malformed fake" }
func (unknownAlwaysMalformedFake) Invoke(ctx context.Context, c modelcall.Call) (modelcall.Result, error) {
	return judged(c, modelcall.Result{ExitCode: 0, Stdout: []byte("still not json")}, review.EvidenceNone, "")
}

// unknownThenVerifiedFake returns unknown identity + MALFORMED output on attempt 1, then a STRONG
// (invocation_tag) match + schema-valid output on attempt 2. The ACCEPTED attempt must be audited as
// `verified` with NO stale unknown reasonCode/caveat from the rejected first attempt.
type unknownThenVerifiedFake struct{ n int }

func (f *unknownThenVerifiedFake) Name() string { return "unknownid" }
func (f *unknownThenVerifiedFake) Available() (bool, string) {
	return true, "unknown-then-verified fake"
}
func (f *unknownThenVerifiedFake) Invoke(ctx context.Context, c modelcall.Call) (modelcall.Result, error) {
	f.n++
	if f.n == 1 {
		return judged(c, modelcall.Result{ExitCode: 0, Stdout: []byte("not json at all")}, review.EvidenceNone, "")
	}
	js := fmt.Sprintf(`{"schemaVersion":1,"role":%q,"phase":%q,"summary":"s","verdict":"approve","findings":[]}`, calllabel.Role(ctx), calllabel.Phase(ctx))
	return judged(c, modelcall.Result{ExitCode: 0, Stdout: []byte(js)}, review.EvidenceEnvelope, c.Model)
}

// strongUnconfirmedFake returns schema-valid output under a STRONG evidence ceiling but reports NO
// model (empty actual) — the no-silent-fallback case: a strong-evidence adapter that cannot confirm
// its model must HALT Class E, not pass with a caveat.
type strongUnconfirmedFake struct{}

func (strongUnconfirmedFake) Name() string              { return "strongunconfirmed" }
func (strongUnconfirmedFake) Available() (bool, string) { return true, "strong-unconfirmed fake" }
func (strongUnconfirmedFake) Invoke(ctx context.Context, c modelcall.Call) (modelcall.Result, error) {
	js := fmt.Sprintf(`{"schemaVersion":1,"role":%q,"phase":%q,"summary":"s","verdict":"approve","findings":[]}`, calllabel.Role(ctx), calllabel.Phase(ctx))
	return judged(c, modelcall.Result{ExitCode: 0, Stdout: []byte(js)}, review.EvidenceEnvelope, "")
}

// TestIdentity_SharedCaveatPolicy is the crux of the SHARED identity policy: an adapter that RAN and
// returned schema-valid output but did not verify its exact model passes with a caveat on EVERY
// surface (CLI and ACP alike — no ACP escape hatch); a weak matching self-report passes as
// self_reported (never verified); only a STRONG-evidence MISMATCH halts Class E. The caveat is
// committed only after a schema-valid parse. Fully deterministic (fake binaries; no real provider calls).
func TestIdentity_SharedCaveatPolicy(t *testing.T) {
	build := func(reviewerAdapter string, adapters map[string]modelcall.Adapter) *Manager {
		cfg := config.Default()
		cfg.ModelCatalog["u-model"] = config.CatalogEntry{Provider: "x", CanonicalModel: "u", Adapters: map[string]config.AdapterModel{reviewerAdapter: {ModelArg: "opus"}}}
		cfg.Adapters[reviewerAdapter] = config.Adapter{ModelIdentity: "trace"}
		cfg.Profiles["u"] = config.Profile{AdapterPreference: []string{reviewerAdapter}, Lanes: map[string]config.Lane{
			"author_remediator": {Execution: "host", Adapter: "fake", Model: "fake-model"},
			"reviewer":          {Execution: "adapter", Adapter: reviewerAdapter, Model: "u-model"},
		}}
		adapters["fake"] = fake.New(fake.Valid)
		return &Manager{Cfg: cfg, Adapters: adapters, ArtifactDir: t.TempDir(), TempBase: t.TempDir()}
	}
	unknownCaveatRun := func(t *testing.T, surface string) {
		m := build("unknownid", map[string]modelcall.Adapter{"unknownid": unknownIdentityFake{}})
		ws, _ := makeWorkspace(t)
		out, err := m.Run(Request{Workspace: ws, Mode: review.ModeReport, Surface: surface, Profile: "u"})
		if err != nil {
			t.Fatalf("%s unknown identity must pass with caveat, not halt: %v", surface, err)
		}
		found := false
		for _, c := range out.IdentityCaveats {
			if c.Role == "reviewer" && c.Status == review.VerifUnknown {
				found = true
			}
		}
		if !found {
			t.Errorf("expected a reviewer unknown-identity caveat on %s, got %+v", surface, out.IdentityCaveats)
		}
		cs := readCallStatus(t, out.RunDir, "c-0001")
		if cs.VerificationStatus != review.VerifUnknown {
			t.Errorf("verificationStatus = %q, want unknown", cs.VerificationStatus)
		}
	}

	// The Devin-only-CLI fix: unknown identity is a pass-with-caveat on CLI, not only ACP.
	t.Run("cli unknown → pass with caveat", func(t *testing.T) { unknownCaveatRun(t, "cli") })
	t.Run("acp unknown → pass with caveat", func(t *testing.T) { unknownCaveatRun(t, "acp") })

	// A WEAK matching self-report passes as self_reported (never verified), on ordinary CLI review.
	t.Run("cli self-report match → self_reported caveat (not verified)", func(t *testing.T) {
		m := build("selfreport", map[string]modelcall.Adapter{"selfreport": selfReportFake{}})
		ws, _ := makeWorkspace(t)
		out, err := m.Run(Request{Workspace: ws, Mode: review.ModeReport, Surface: "cli", Profile: "u"})
		if err != nil {
			t.Fatalf("CLI self-reported (matching) identity must pass with a weak caveat: %v", err)
		}
		cs := readCallStatus(t, out.RunDir, "c-0001")
		if cs.VerificationStatus != review.VerifSelfReported {
			t.Fatalf("verificationStatus = %q, want self_reported (weak, not verified)", cs.VerificationStatus)
		}
		found := false
		for _, c := range out.IdentityCaveats {
			if c.Role == "reviewer" && c.Status == review.VerifSelfReported && c.ReportedModel == "opus" {
				found = true
			}
		}
		if !found {
			t.Errorf("expected a weak self_reported caveat carrying the reported model, got %+v", out.IdentityCaveats)
		}
	})

	// A PROVEN mismatch — proving evidence (a provider envelope) naming a model we did not ask for — is
	// the one identity outcome that halts: Class E, a model fault (exit 5), on EVERY surface alike.
	for _, surface := range []string{"cli", "acp"} {
		t.Run(surface+" proven mismatch → Class E halt", func(t *testing.T) {
			m := build("mismatchid", map[string]modelcall.Adapter{"mismatchid": mismatchFake{}})
			ws, _ := makeWorkspace(t)
			out, err := m.Run(Request{Workspace: ws, Mode: review.ModeReport, Surface: surface, Profile: "u"})
			if fault.CodeOf(err) != fault.Model || fault.ReasonOf(err) != "model_identity_mismatch" {
				t.Fatalf("a proven model mismatch must halt as a model fault on %s, got %v", surface, err)
			}
			if out.Halt == nil || *out.Halt != "E" {
				t.Errorf("halt class = %v, want E", out.Halt)
			}
			cs := readCallStatus(t, out.RunDir, "c-0001")
			if cs.VerificationStatus != review.VerifMismatch || cs.ActualModel != "totally-different-model" {
				t.Errorf("call-status = %q / %q, want the mismatch and the served model recorded", cs.VerificationStatus, cs.ActualModel)
			}
			if cs.HaltClass == nil || *cs.HaltClass != "E" || cs.ReasonCode != "model_identity_mismatch" {
				t.Errorf("call-status halt = %v %q, want E model_identity_mismatch", cs.HaltClass, cs.ReasonCode)
			}
		})
	}

	// A proven mismatch outranks a mutation of the same call's copy: the run halts Class E and records
	// the substitution, and the mutation diff is still kept.
	t.Run("proven mismatch + copy mutation → Class E halt", func(t *testing.T) {
		m := build("mismatchid", map[string]modelcall.Adapter{"mismatchid": mutatingMismatchFake{}})
		ws, _ := makeWorkspace(t)
		out, err := m.Run(Request{Workspace: ws, Mode: review.ModeReport, Surface: "cli", Profile: "u"})
		if fault.CodeOf(err) != fault.Model || fault.ReasonOf(err) != "model_identity_mismatch" {
			t.Fatalf("want the Class E mismatch halt, got %v", err)
		}
		if out.Halt == nil || *out.Halt != "E" {
			t.Errorf("halt class = %v, want E", out.Halt)
		}
		cs := readCallStatus(t, out.RunDir, "c-0001")
		if cs.VerificationStatus != review.VerifMismatch || cs.HaltClass == nil || *cs.HaltClass != "E" {
			t.Errorf("call-status = %q / %v, want the mismatch recorded with class E", cs.VerificationStatus, cs.HaltClass)
		}
		mustExist(t, filepath.Join(out.RunDir, filepath.FromSlash(mutationDiffPath("c-0001"))))
	})

	// A STRONG-evidence adapter that returns output but reports NO model is likewise a caveat. This was
	// the "no-silent-fallback" Class-E halt, and the codex echo test is why it is gone: the declared tier
	// is our own assertion about a CLI, and we were wrong about one. Failing a run on the strength of a
	// tier we cannot audit discards real work for a guarantee we never actually had.
	for _, surface := range []string{"cli", "acp"} {
		t.Run(surface+" strong evidence + no model → caveat, findings kept", func(t *testing.T) {
			m := build("strongunconfirmed", map[string]modelcall.Adapter{"strongunconfirmed": strongUnconfirmedFake{}})
			ws, _ := makeWorkspace(t)
			out, err := m.Run(Request{Workspace: ws, Mode: review.ModeReport, Surface: surface, Profile: "u"})
			if err != nil {
				t.Fatalf("a strong-evidence adapter reporting no model must not halt on %s: %v", surface, err)
			}
			if len(out.IdentityCaveats) == 0 {
				t.Errorf("an unconfirmed STRONG identity must be recorded as a caveat on %s", surface)
			}
			cs := readCallStatus(t, out.RunDir, "c-0001")
			if cs.ReasonCode != "model_identity_unknown" {
				t.Errorf("reasonCode = %q, want model_identity_unknown", cs.ReasonCode)
			}
		})
	}

	// The caveat is committed only for the ACCEPTED attempt: a malformed attempt 1 (which never parses)
	// then a valid attempt 2 must leave exactly ONE caveat (from attempt 2), never a stale duplicate.
	t.Run("unknown: malformed attempt then valid retry → one caveat from the accepted attempt", func(t *testing.T) {
		m := build("unknownid", map[string]modelcall.Adapter{"unknownid": &unknownThenValidFake{}})
		ws, _ := makeWorkspace(t)
		out, err := m.Run(Request{Workspace: ws, Mode: review.ModeReport, Surface: "cli", Profile: "u"})
		if err != nil {
			t.Fatalf("must pass with caveat after the valid retry: %v", err)
		}
		if len(out.IdentityCaveats) != 1 {
			t.Errorf("exactly one caveat (from the accepted attempt), got %+v", out.IdentityCaveats)
		}
	})

	// Parse exhaustion: unknown identity + malformed output on every attempt halts Class G — and NO
	// caveat may be committed, because no attempt returned schema-valid output.
	t.Run("unknown: parse exhaustion → Class-G halt, no committed caveat", func(t *testing.T) {
		m := build("unknownid", map[string]modelcall.Adapter{"unknownid": unknownAlwaysMalformedFake{}})
		ws, _ := makeWorkspace(t)
		out, err := m.Run(Request{Workspace: ws, Mode: review.ModeReport, Surface: "cli", Profile: "u"})
		assertClassGAfterRetry(t, out, err)
		if len(out.IdentityCaveats) != 0 {
			t.Errorf("no caveat may be committed when the run halts unparsed: %+v", out.IdentityCaveats)
		}
	})

	// Stale-state guard: attempt 1 (unknown + malformed) then attempt 2 (STRONG match, valid) must
	// audit the ACCEPTED attempt as verified — no committed caveat, and no stale unknown reasonCode
	// carried over from the rejected first attempt (a single CallStatus is reused across attempts).
	t.Run("unknown malformed then verified retry → verified, no caveat, no stale reasonCode", func(t *testing.T) {
		m := build("unknownid", map[string]modelcall.Adapter{"unknownid": &unknownThenVerifiedFake{}})
		ws, _ := makeWorkspace(t)
		out, err := m.Run(Request{Workspace: ws, Mode: review.ModeReport, Surface: "cli", Profile: "u"})
		if err != nil {
			t.Fatalf("verified retry must pass: %v", err)
		}
		if len(out.IdentityCaveats) != 0 {
			t.Errorf("a verified accepted attempt must leave NO caveat, got %+v", out.IdentityCaveats)
		}
		cs := readCallStatus(t, out.RunDir, "c-0001")
		if cs.VerificationStatus != review.VerifVerified {
			t.Errorf("verificationStatus = %q, want verified", cs.VerificationStatus)
		}
		if cs.ReasonCode != "" {
			t.Errorf("stale reasonCode from the rejected attempt must be cleared, got %q", cs.ReasonCode)
		}
	})
}

// envelopeFake mimics claude-code: stdout is an envelope, Payload is the unwrapped
// reviewer JSON (as the shell adapter would set it). The Manager must parse Payload.
type envelopeFake struct{}

func (envelopeFake) Name() string              { return "envfake" }
func (envelopeFake) Available() (bool, string) { return true, "envelope fake" }
func (envelopeFake) Invoke(ctx context.Context, c modelcall.Call) (modelcall.Result, error) {
	reviewerJSON := fmt.Sprintf(`{"schemaVersion":1,"role":%q,"phase":%q,"summary":"s","verdict":"request_changes","findings":[{"id":"E1","kind":"fail","severity":"high","title":"envelope finding","file":"main.go","location":"1","source":"reviewer"}]}`, calllabel.Role(ctx), calllabel.Phase(ctx))
	env := fmt.Sprintf(`{"type":"result","result":%q,"modelUsage":{%q:{"inputTokens":1}}}`, reviewerJSON, c.Model)
	return judged(c, modelcall.Result{ExitCode: 0, Stdout: []byte(env), Payload: []byte(reviewerJSON)}, review.EvidenceEnvelope, c.Model)
}

func TestClaude_EnvelopePayloadParsedByManager(t *testing.T) {
	cfg := config.Default()
	cfg.ModelCatalog["env-model"] = config.CatalogEntry{Provider: "anthropic", CanonicalModel: "opus", Adapters: map[string]config.AdapterModel{"envfake": {ModelArg: "opus"}}}
	cfg.Adapters["envfake"] = config.Adapter{ModelIdentity: "envelope"}
	cfg.Profiles["env"] = config.Profile{AdapterPreference: []string{"envfake"}, Lanes: map[string]config.Lane{
		"author_remediator": {Execution: "host", Adapter: "fake", Model: "fake-model"},
		"reviewer":          {Execution: "adapter", Adapter: "envfake", Model: "env-model"},
	}}
	m := &Manager{
		Cfg:         cfg,
		Adapters:    map[string]modelcall.Adapter{"fake": fake.New(fake.Valid), "envfake": envelopeFake{}},
		ArtifactDir: t.TempDir(), TempBase: t.TempDir(),
	}
	ws, _ := makeWorkspace(t)
	out, err := m.Run(Request{Workspace: ws, Mode: review.ModeReport, Surface: "cli", Profile: "env"})
	if err != nil {
		t.Fatalf("envelope review should parse the unwrapped payload: %v", err)
	}
	var found bool
	for _, f := range out.Findings {
		if f.Title == "envelope finding" {
			found = true
		}
	}
	if !found {
		t.Errorf("the unwrapped reviewer finding was not parsed; got %+v", out.Findings)
	}
	// raw envelope kept in stdout.txt; unwrapped JSON in reviewer-result.json
	raw := read(t, filepath.Join(out.RunDir, "calls", "c-0001", "stdout.txt"))
	if !strings.Contains(raw, "modelUsage") {
		t.Error("stdout.txt should preserve the raw envelope")
	}
	rr := read(t, filepath.Join(out.RunDir, "calls", "c-0001", "reviewer-result.json"))
	if strings.Contains(rr, "modelUsage") || !strings.Contains(rr, "envelope finding") {
		t.Errorf("reviewer-result.json should be the unwrapped reviewer JSON, got: %s", rr)
	}
}

func readCallStatus(t *testing.T, runDir, callID string) review.CallStatus {
	t.Helper()
	var cs review.CallStatus
	if err := json.Unmarshal([]byte(read(t, filepath.Join(runDir, "calls", callID, "call-status.json"))), &cs); err != nil {
		t.Fatalf("parse call-status %s: %v", callID, err)
	}
	return cs
}

// TestAdapterRoleMatrix proves every initial adapter can be selected for every review
// role at the ReviewManager layer, deterministically, with NO real CLI invoked.
func TestAdapterRoleMatrix(t *testing.T) {
	adapters := []string{"fake", "ollama", "devin-cli", "claude-code", "codex-cli", "agy-cli", "gemini-cli"}
	type roleCase struct {
		role   review.Role
		callID string
		phase  review.Phase
		prompt string // lane-specific phrase expected in prompt.md (reviewer lanes)
	}
	cases := []roleCase{
		{review.RoleReviewer, "c-0001", review.PhaseIterate, "You are a reviewer"},
		{review.RoleCrossCheck, "c-0001-cc", review.PhaseCrossCheck, "CROSS-CHECK"},
		{review.RoleVerifier, "c-0001-verify", review.PhaseVerify, "VERIFIER"},
		{review.RoleAuthorRemediator, "c-0001-host", review.PhaseAdjudicate, ""},
	}
	for _, ad := range adapters {
		for _, rc := range cases {
			t.Run(ad+"/"+string(rc.role), func(t *testing.T) {
				m := matrixManager(t, rc.role, ad)
				ws, _ := makeWorkspace(t)
				out, err := m.Run(Request{Workspace: ws, Mode: review.ModeReport, Surface: "cli", Profile: "matrix"})
				if err != nil {
					t.Fatalf("run: %v", err)
				}
				// fake host adjudication is deterministic — no model host call is made.
				if rc.role == review.RoleAuthorRemediator && ad == "fake" {
					if _, e := os.Stat(filepath.Join(out.RunDir, "calls", "c-0001-host")); !os.IsNotExist(e) {
						t.Error("fake host adjudication must be deterministic (no host model call dir)")
					}
					if !strings.Contains(read(t, filepath.Join(out.RunDir, "logs", "events.jsonl")), "deterministic adjudication") {
						t.Error("expected a deterministic adjudication event for the fake host")
					}
					return
				}
				cs := readCallStatus(t, out.RunDir, rc.callID)
				if cs.Adapter != ad {
					t.Errorf("adapter = %q, want %q", cs.Adapter, ad)
				}
				// ActualModel is echoed by the adapter only when actually invoked, so this
				// proves the selected adapter genuinely executed (not just configured).
				if want := matrixWantActual(ad); cs.ActualModel != want {
					t.Errorf("actualModel = %q, want %q (adapter did not actually run)", cs.ActualModel, want)
				}
				if cs.Role != rc.role {
					t.Errorf("role = %q, want %q", cs.Role, rc.role)
				}
				if cs.Phase != rc.phase {
					t.Errorf("phase = %q, want %q", cs.Phase, rc.phase)
				}
				if rc.prompt != "" {
					prompt := read(t, filepath.Join(out.RunDir, "calls", rc.callID, "prompt.md"))
					if !strings.Contains(prompt, rc.prompt) {
						t.Errorf("prompt.md for %s should contain %q", rc.role, rc.prompt)
					}
				}
			})
		}
	}
}

func TestMergeAdjResults_RecordsDisagreement(t *testing.T) {
	f := review.Finding{ID: "a", Kind: "fail", File: "x.go", Location: "1", Title: "X"}
	base := adjudication.Result{Findings: []review.Finding{f}, Decisions: []review.Decision{{FindingID: "a", Valid: true, State: review.StateReportedValid}}}
	add := adjudication.Result{Findings: []review.Finding{f}, Decisions: []review.Decision{{FindingID: "a", Valid: false, State: review.StateInvalid}}}
	out := mergeAdjResults(base, add)
	if len(out.Findings) != 2 {
		t.Fatalf("disagreement on same fingerprint should append a finding; got %d", len(out.Findings))
	}
	if !strings.Contains(out.Findings[1].Title, "disagreement") {
		t.Errorf("expected a recorded disagreement, got %q", out.Findings[1].Title)
	}
	if adjudication.Actionable(out.Decisions[1]) {
		t.Error("a disagreement finding must not be actionable")
	}
}

func TestAppendReportOnly_VerifierDisagreementAndNewFinding(t *testing.T) {
	prior := review.Finding{ID: "a", Kind: "fail", File: "x.go", Location: "1", Title: "X"}
	base := adjudication.Result{Findings: []review.Finding{prior}, Decisions: []review.Decision{{FindingID: "a", Valid: true, State: review.StateApplied}}}
	// verifier disputes the prior (now invalid) + raises a new finding
	vDisagree := review.Finding{ID: "a", Kind: "fail", File: "x.go", Location: "1", Title: "X"}
	vNew := review.Finding{ID: "b", Kind: "risk", File: "y.go", Location: "5", Title: "Y"}
	add := adjudication.Result{
		Findings:  []review.Finding{vDisagree, vNew},
		Decisions: []review.Decision{{FindingID: "a", Valid: false, State: review.StateInvalid}, {FindingID: "b", Valid: true, State: review.StateReportedValid}},
	}
	out := appendReportOnly(base, add)
	if len(out.Findings) != 3 {
		t.Fatalf("want prior + disagreement + new = 3, got %d", len(out.Findings))
	}
	for _, d := range out.Decisions[1:] {
		if adjudication.Actionable(d) {
			t.Error("verifier (report-only) findings must never be actionable")
		}
	}
}

func TestRenumberIDs_NoCollision(t *testing.T) {
	adj := adjudication.Result{
		Findings:  []review.Finding{{ID: "F1", Kind: "fail", File: "a.go", Location: "1"}, {ID: "F1", Kind: "fail", File: "b.go", Location: "1"}},
		Decisions: []review.Decision{{FindingID: "F1"}, {FindingID: "F1"}},
	}
	out := renumberIDs(adj)
	if out.Findings[0].ID == out.Findings[1].ID {
		t.Error("merged finding ids must be unique")
	}
	if out.Findings[0].ID != out.Decisions[0].FindingID || out.Findings[1].ID != out.Decisions[1].FindingID {
		t.Error("finding/decision ids must stay aligned")
	}
}

// laneFake is a phase-aware test adapter: it returns a DISTINCT finding per lane
// phase (so reviewer/cross_check/verifier produce different fingerprints), all on the
// shown file main.go. ActualModel echoes the requested model so identity verifies.
type laneFake struct{}

func (laneFake) Name() string              { return "lanefake" }
func (laneFake) Available() (bool, string) { return true, "lane fake (test)" }
func (laneFake) Invoke(ctx context.Context, c modelcall.Call) (modelcall.Result, error) {
	// locations in distinct 10-line buckets so fingerprints (kind|file|bucketedLoc)
	// differ across lanes (NormalizeLocation buckets to the nearest 10).
	id, title, loc := "R1", "reviewer issue", "1"
	switch calllabel.Phase(ctx) {
	case string(review.PhaseCrossCheck):
		id, title, loc = "C1", "crosscheck issue", "20"
	case string(review.PhaseVerify):
		id, title, loc = "V1", "verifier issue", "30"
	}
	js := fmt.Sprintf(`{"schemaVersion":1,"role":%q,"phase":%q,"summary":"s","verdict":"request_changes","findings":[{"id":%q,"kind":"fail","severity":"high","title":%q,"file":"main.go","location":%q,"source":"reviewer"}]}`,
		calllabel.Role(ctx), calllabel.Phase(ctx), id, title, loc)
	return judged(c, modelcall.Result{ExitCode: 0, Stdout: []byte(js)}, review.EvidenceEnvelope, c.Model)
}

// unavailFake is registered but reports unavailable (drives preflight halts).
type unavailFake struct{}

func (unavailFake) Name() string              { return "unavail" }
func (unavailFake) Available() (bool, string) { return false, "binary not found (test)" }
func (unavailFake) Invoke(ctx context.Context, c modelcall.Call) (modelcall.Result, error) {
	return modelcall.Result{}, fmt.Errorf("unavail should never be invoked")
}

// multiLaneManager builds a Manager whose "multi" profile has reviewer (+ optional
// cross_check/verifier) on a phase-aware test adapter and a deterministic fake host.
func multiLaneManager(t *testing.T, withCross, withVerify bool, ccAdapter string) *Manager {
	t.Helper()
	cfg := config.Default()
	cfg.ModelCatalog["lanefake-model"] = config.CatalogEntry{
		Provider: "x", CanonicalModel: "lm",
		Adapters: map[string]config.AdapterModel{"lanefake": {ModelArg: "lm"}, "unavail": {ModelArg: "um"}},
	}
	cfg.Adapters["lanefake"] = config.Adapter{ModelIdentity: "self_report"}
	cfg.Adapters["unavail"] = config.Adapter{ModelIdentity: "self_report"}
	lanes := map[string]config.Lane{
		"author_remediator": {Execution: "host", Adapter: "fake", Model: "fake-model"},
		"reviewer":          {Execution: "adapter", Adapter: "lanefake", Model: "lanefake-model"},
	}
	if withCross {
		lanes["cross_check"] = config.Lane{Execution: "adapter", Adapter: ccAdapter, Model: "lanefake-model"}
	}
	if withVerify {
		lanes["verifier"] = config.Lane{Execution: "adapter", Adapter: "lanefake", Model: "lanefake-model"}
	}
	cfg.Profiles["multi"] = config.Profile{Description: "test", AdapterPreference: []string{"lanefake"}, Lanes: lanes}
	return &Manager{
		Cfg: cfg,
		Adapters: map[string]modelcall.Adapter{
			"fake": fake.New(fake.Valid), "lanefake": laneFake{}, "unavail": unavailFake{},
		},
		ArtifactDir: t.TempDir(), TempBase: t.TempDir(),
	}
}

func TestLanes_CrossCheckAndVerifierExecute(t *testing.T) {
	m := multiLaneManager(t, true, true, "lanefake")
	ws, _ := makeWorkspace(t)
	out, err := m.Run(Request{Workspace: ws, Mode: review.ModeReport, Surface: "cli", Profile: "multi"})
	if err != nil {
		t.Fatalf("multi-lane report: %v", err)
	}
	// reviewer + cross_check + verifier findings all present, none lost
	titles := map[string]bool{}
	for _, f := range out.Findings {
		titles[f.Title] = true
	}
	for _, want := range []string{"reviewer issue", "crosscheck issue", "verifier issue"} {
		if !titles[want] {
			t.Errorf("missing %q finding; got %+v", want, titles)
		}
	}
	// final finding ids are unique across lanes (no collision)
	ids := map[string]bool{}
	for _, f := range out.Findings {
		if ids[f.ID] {
			t.Errorf("duplicate finding id %q across lanes", f.ID)
		}
		ids[f.ID] = true
	}
	// distinct per-lane call artifacts (no ID collision)
	mustExist(t, filepath.Join(out.RunDir, "calls", "c-0001", "call-status.json"))
	mustExist(t, filepath.Join(out.RunDir, "calls", "c-0001-cc", "call-status.json"))
	mustExist(t, filepath.Join(out.RunDir, "calls", "c-0001-verify", "call-status.json"))
	// lane events
	events := read(t, filepath.Join(out.RunDir, "logs", "events.jsonl"))
	for _, ev := range []string{"cross_check_started", "cross_check_completed", "verifier_started", "verifier_completed"} {
		if !strings.Contains(events, ev) {
			t.Errorf("missing event %q", ev)
		}
	}
}

// includeHostReview (report mode): the author_remediator contributes its own findings
// (source=author_self_review), combined + adjudicated alongside reviewer findings, surfaced
// report-only, no workspace mutation.
func TestHostSelfReview_ReportIncludesAuthorSelfReview(t *testing.T) {
	m := multiLaneManager(t, true, true, "lanefake")
	ws, file := makeWorkspace(t)
	before := read(t, file)
	out, err := m.Run(Request{Workspace: ws, Mode: review.ModeReport, Surface: "cli", Profile: "multi", IncludeHostReview: true})
	if err != nil {
		t.Fatalf("self-review report: %v", err)
	}
	selfFound := false
	titles := map[string]bool{}
	for _, f := range out.Findings {
		titles[f.Title] = true
		if f.Source == "author_self_review" {
			selfFound = true
			if f.Title != "Host self-review note" {
				t.Errorf("author_self_review title = %q", f.Title)
			}
		}
	}
	if !selfFound {
		t.Errorf("no author_self_review finding in report; got %+v", out.Findings)
	}
	if !titles["reviewer issue"] {
		t.Error("reviewer finding lost when self-review was added")
	}
	mustExist(t, filepath.Join(out.RunDir, "calls", "c-0001-selfreview", "call-status.json"))
	events := read(t, filepath.Join(out.RunDir, "logs", "events.jsonl"))
	for _, ev := range []string{"author_self_review_started", "author_self_review_completed"} {
		if !strings.Contains(events, ev) {
			t.Errorf("missing event %q", ev)
		}
	}
	if read(t, file) != before {
		t.Error("report mode must not mutate the workspace")
	}
}

// Default report mode (no flag) is unchanged: no self-review pass, no author_self_review.
func TestHostSelfReview_DefaultReportUnchanged(t *testing.T) {
	m := multiLaneManager(t, true, true, "lanefake")
	ws, _ := makeWorkspace(t)
	out, err := m.Run(Request{Workspace: ws, Mode: review.ModeReport, Surface: "cli", Profile: "multi"})
	if err != nil {
		t.Fatalf("report: %v", err)
	}
	for _, f := range out.Findings {
		if f.Source == "author_self_review" {
			t.Errorf("self-review ran without the flag: %+v", f)
		}
	}
	if _, err := os.Stat(filepath.Join(out.RunDir, "calls", "c-0001-selfreview", "call-status.json")); !os.IsNotExist(err) {
		t.Error("self-review call artifact present without the flag")
	}
}

// includeHostReview is report-only: rejected for patch/apply on the effective mode,
// before any audit/model work (no run dir created).
func TestHostSelfReview_RejectedForPatchApply(t *testing.T) {
	for _, mode := range []review.Mode{review.ModeApply, review.ModePatch} {
		m := multiLaneManager(t, false, false, "lanefake")
		ws, _ := makeWorkspace(t)
		out, err := m.Run(Request{Workspace: ws, Mode: mode, Surface: "cli", Profile: "multi", IncludeHostReview: true})
		if err == nil {
			t.Fatalf("mode %s: expected includeHostReview to be rejected", mode)
		}
		if !strings.Contains(err.Error(), "report mode") {
			t.Errorf("mode %s: error = %v, want a report-mode usage error", mode, err)
		}
		if out.RunDir != "" {
			t.Errorf("mode %s: rejection must happen before any run/audit work (got RunDir %q)", mode, out.RunDir)
		}
	}
}

func TestLanes_ApplySafe_VerifierReportOnly(t *testing.T) {
	m := multiLaneManager(t, true, true, "lanefake")
	ws, file := makeWorkspace(t)
	before := read(t, file)
	out, err := m.Run(Request{Workspace: ws, Mode: review.ModeApply, Surface: "cli", Profile: "multi"})
	if err != nil {
		t.Fatalf("multi-lane apply: %v", err)
	}
	// reviewer + cross_check edits were applied (host wrote), each as its own marker line
	after := read(t, file)
	if after == before {
		t.Error("expected reviewer/cross_check findings to be applied")
	}
	for _, title := range []string{"reviewer issue", "crosscheck issue"} {
		if !strings.Contains(after, title) {
			t.Errorf("the %q finding must be applied; file:\n%s", title, after)
		}
	}
	if strings.Contains(after, "verifier issue") {
		t.Errorf("the verifier finding is report-only and must never be written; file:\n%s", after)
	}
	// verifier finding is still REPORTED (not lost) even though it is never applied
	var sawVerifier bool
	for i, f := range out.Findings {
		if f.Title == "verifier issue" {
			sawVerifier = true
			if s := out.Decisions[i].State; s != review.StateReportedValid && s != review.StateReportedInvalid {
				t.Errorf("verifier finding state = %q, want a report-only state", s)
			}
		}
	}
	if !sawVerifier {
		t.Error("verifier finding should be reported (report-only), not dropped")
	}
}

func TestLanes_FakeProfileSkipsExtraLanes(t *testing.T) {
	m := newManager(t, fake.Valid)
	ws, _ := makeWorkspace(t)
	out, err := m.Run(Request{Workspace: ws, Mode: review.ModeReport, Surface: "cli"})
	if err != nil {
		t.Fatalf("fake report: %v", err)
	}
	events := read(t, filepath.Join(out.RunDir, "logs", "events.jsonl"))
	if !strings.Contains(events, "lane_skipped") {
		t.Error("fake profile should emit lane_skipped for cross_check/verifier")
	}
	// no cross_check/verifier call dirs
	if _, err := os.Stat(filepath.Join(out.RunDir, "calls", "c-0001-cc")); !os.IsNotExist(err) {
		t.Error("fake profile must not create a cross_check call dir")
	}
}

func TestLanes_RequiredLaneMissingHaltsPreflight(t *testing.T) {
	m := multiLaneManager(t, true, false, "unavail") // cross_check → unavailable adapter
	ws, _ := makeWorkspace(t)
	out, err := m.Run(Request{Workspace: ws, Mode: review.ModeReport, Surface: "cli", Profile: "multi"})
	if err == nil {
		t.Fatal("expected preflight halt when a required lane adapter is unavailable")
	}
	if fault.CodeOf(err) != fault.Adapter {
		t.Errorf("exit = %d, want %d (adapter)", fault.CodeOf(err), fault.Adapter)
	}
	// review work never began (no call artifacts)
	if out.RunDir != "" {
		if _, e := os.Stat(filepath.Join(out.RunDir, "calls", "c-0001")); e == nil {
			t.Error("no reviewer call should run when preflight halts")
		}
	}
}

func newManager(t *testing.T, scenario fake.Scenario) *Manager {
	t.Helper()
	// The shipped `default` profile now ships UNCONFIGURED; point the default at the shipped-but-
	// hidden fake profile so these deterministic-fake tests resolve without passing a Profile.
	// The hidden profile resolves only under the internal test-harness gate.
	t.Setenv(fake.EnvVar, "1")
	cfg := config.Default()
	cfg.DefaultProfile = config.FakeProfile
	return &Manager{
		Cfg:         cfg,
		Adapters:    map[string]modelcall.Adapter{"fake": fake.New(scenario)},
		ArtifactDir: t.TempDir(),
		TempBase:    t.TempDir(),
	}
}

// A context cancelled at the `patch_written` event — emitted immediately BEFORE the
// apply-mode ctx re-check that gates WorkspaceAccess.Commit (review.go) — must produce NO
// live workspace write. Cancelling exactly here (via the in-process OnEvent sink, which
// runs synchronously) targets that specific guard: baseline TestApply_ModifiesOnlyExpectedFile
// shows the same fake.Valid+apply DOES write the marker when not cancelled, and removing the
// guard would let this commit happen — so the test is non-vacuous. Complements the Devin
// host's manually-verified "no write after cancel".
func TestApply_CancelAtPatchWritten_NoLiveWrite(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	m := newManager(t, fake.Valid)
	ws, file := makeWorkspace(t)
	req := Request{Workspace: ws, Mode: review.ModeApply, Surface: "cli"}
	req.OnEvent = func(ev audit.EventLine) {
		if ev.EventType == "patch_written" { // fired right before the apply-commit guard
			cancel()
		}
	}
	out, err := m.RunContext(ctx, req)
	if strings.Contains(read(t, file), "// reviewmesh[") {
		t.Errorf("a cancel at patch_written must not write to the live workspace; file=%q", read(t, file))
	}
	if err == nil || out.Status != "halted" {
		t.Fatalf("a cancelled apply run must halt, got status %q, err %v", out.Status, err)
	}
	if !errors.Is(err, context.Canceled) || fault.ReasonOf(err) != ReasonRemediateCancelled {
		t.Errorf("the halt must be the write window's cancellation, got reason %q (err=%v)", fault.ReasonOf(err), err)
	}
	// The patch summary was written before the commit and nothing committed, so no file is applied.
	var sum struct {
		Files []struct {
			File    string `json:"file"`
			Applied bool   `json:"applied"`
		} `json:"files"`
	}
	b, rerr := os.ReadFile(filepath.Join(out.RunDir, "patches", "patch-summary.json"))
	if rerr != nil || json.Unmarshal(b, &sum) != nil || len(sum.Files) == 0 {
		t.Fatalf("patch summary = %s (%v), want one listing the changed file", b, rerr)
	}
	for _, f := range sum.Files {
		if f.Applied {
			t.Errorf("patch summary marks %s applied, but the commit never ran", f.File)
		}
	}
}

func makeWorkspace(t *testing.T) (dir, file string) {
	t.Helper()
	dir = t.TempDir()
	file = filepath.Join(dir, "main.go")
	if err := os.WriteFile(file, []byte("package main\n\nfunc main() {}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	return dir, file
}

func read(t *testing.T, p string) string {
	t.Helper()
	b, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func mustExist(t *testing.T, p string) {
	t.Helper()
	if _, err := os.Stat(p); err != nil {
		t.Errorf("expected artifact %s: %v", p, err)
	}
}

func TestReport_Success_NoMutation_WritesArtifacts(t *testing.T) {
	m := newManager(t, fake.Valid)
	ws, file := makeWorkspace(t)
	before := read(t, file)

	out, err := m.Run(Request{Workspace: ws, Mode: review.ModeReport, Surface: "cli"})
	if err != nil {
		t.Fatalf("report run failed: %v", err)
	}
	if out.Status != "stable" {
		t.Errorf("status = %q, want stable", out.Status)
	}
	if len(out.Findings) != 1 {
		t.Errorf("findings = %d, want 1", len(out.Findings))
	}
	if read(t, file) != before {
		t.Error("report mode mutated the workspace")
	}
	mustExist(t, filepath.Join(out.RunDir, "run-state.json"))
	mustExist(t, filepath.Join(out.RunDir, "review-summary.md"))
	mustExist(t, filepath.Join(out.RunDir, "calls", "c-0001", "call-status.json"))
	mustExist(t, filepath.Join(out.RunDir, "decisions", "host-adjudication.json"))
	events := read(t, filepath.Join(out.RunDir, "logs", "events.jsonl"))
	if !strings.Contains(events, "run_started") || !strings.Contains(events, "run_completed") {
		t.Error("events.jsonl missing run_started/run_completed")
	}
}

func TestPatch_CreatesPatchArtifact_NoMutation(t *testing.T) {
	m := newManager(t, fake.Valid)
	ws, file := makeWorkspace(t)
	before := read(t, file)

	out, err := m.Run(Request{Workspace: ws, Mode: review.ModePatch, Surface: "cli"})
	if err != nil {
		t.Fatalf("patch run failed: %v", err)
	}
	mustExist(t, filepath.Join(out.RunDir, "patches", "changes.patch"))
	mustExist(t, filepath.Join(out.RunDir, "patches", "patch-summary.json"))
	if read(t, file) != before {
		t.Error("patch mode mutated the live workspace")
	}
}

func TestApply_ModifiesOnlyExpectedFile(t *testing.T) {
	m := newManager(t, fake.Valid)
	ws, file := makeWorkspace(t)

	out, err := m.Run(Request{Workspace: ws, Mode: review.ModeApply, Surface: "cli"})
	if err != nil {
		t.Fatalf("apply run failed: %v", err)
	}
	got := read(t, file)
	if !strings.Contains(got, "// reviewmesh[F-001]") {
		t.Errorf("apply mode did not insert the marker; file=%q", got)
	}
	mustExist(t, filepath.Join(out.RunDir, "patches", "changes.patch"))
}

// remediationHostFake is a NON-fake host lane: it adjudicates the reviewer's finding as
// apply-worthy and, on the remediation phase, returns an anchored edit that FIXES real code.
type remediationHostFake struct{}

func (remediationHostFake) Name() string              { return "host-cli" }
func (remediationHostFake) Available() (bool, string) { return true, "ok" }
func (remediationHostFake) Invoke(ctx context.Context, c modelcall.Call) (modelcall.Result, error) {
	ok := func(js string) (modelcall.Result, error) {
		return judged(c, modelcall.Result{ExitCode: 0, Stdout: []byte(js)}, review.EvidenceEnvelope, c.Model)
	}
	switch calllabel.Phase(ctx) {
	case string(review.PhaseAdjudicate):
		return ok(`{"schemaVersion":1,"role":"author_remediator","phase":"semantic_adjudicate","adjudications":[{"findingId":"f1","validity":"valid","decisionState":"applied","reasoning":"apply the fix"}]}`)
	case string(review.PhaseRemediate):
		return ok(`{"schemaVersion":1,"role":"author_remediator","phase":"semantic_remediate","edits":[{"file":"main.go","anchor":"func main() {}","replacement":"func main() { _ = 0 }","occurrence":0}]}`)
	default:
		return ok(`{"schemaVersion":1,"role":"author_remediator","phase":"semantic_author_review","verdict":"approve","findings":[]}`)
	}
}

// selfCritiqueHostFake REJECTS the finding during natural adjudication, then OVERTURNS that rejection
// during the dismissal-verification pass (detected by the "DISMISSAL VERIFICATION" prompt framing).
type selfCritiqueHostFake struct{}

func (selfCritiqueHostFake) Name() string              { return "sc-host" }
func (selfCritiqueHostFake) Available() (bool, string) { return true, "ok" }
func (selfCritiqueHostFake) Invoke(ctx context.Context, c modelcall.Call) (modelcall.Result, error) {
	mk := func(js string) (modelcall.Result, error) {
		return judged(c, modelcall.Result{ExitCode: 0, Stdout: []byte(js)}, review.EvidenceEnvelope, c.Model)
	}
	if calllabel.Phase(ctx) == string(review.PhaseAdjudicate) {
		validity, state := "invalid", "reported_invalid"
		if strings.Contains(c.Prompt, "DISMISSAL VERIFICATION") {
			validity, state = "valid", "reported_valid" // the rejection was wrong — overturn it
		}
		return mk(fmt.Sprintf(`{"schemaVersion":1,"role":"author_remediator","phase":"semantic_adjudicate","adjudications":[{"findingId":"f1","validity":%q,"decisionState":%q,"reasoning":"r"}]}`, validity, state))
	}
	return mk(`{"schemaVersion":1,"role":"author_remediator","phase":"semantic_author_review","verdict":"approve","findings":[]}`)
}

// TestFinalSelfCritique_OverturnsWrongRejection pins M5: a finding the host rejected as invalid is
// re-checked in the dismissal-verification pass and overturned (surfaced report-only), so a wrong
// rejection does not silently drop a real finding.
func TestFinalSelfCritique_OverturnsWrongRejection(t *testing.T) {
	cfg := config.Default()
	cfg.Adapters["rev-cli"] = config.Adapter{ModelIdentity: "invocation_tag"}
	cfg.Adapters["sc-host"] = config.Adapter{ModelIdentity: "invocation_tag"}
	cfg.ModelCatalog["rev-model"] = config.CatalogEntry{Provider: "x", CanonicalModel: "mm", Adapters: map[string]config.AdapterModel{"rev-cli": {ModelArg: "mm"}}}
	cfg.ModelCatalog["sc-model"] = config.CatalogEntry{Provider: "x", CanonicalModel: "mm", Adapters: map[string]config.AdapterModel{"sc-host": {ModelArg: "mm"}}}
	cfg.Profiles["sc"] = config.Profile{
		Description: "self-critique", AdapterPreference: []string{"sc-host", "rev-cli", "fake"},
		Lanes: map[string]config.Lane{
			"author_remediator": {Execution: "host", Adapter: "sc-host", Model: "sc-model"},
			"reviewer":          {Execution: "adapter", Adapter: "rev-cli", Model: "rev-model"},
		},
	}
	m := &Manager{
		Cfg:         cfg,
		Adapters:    map[string]modelcall.Adapter{"fake": fake.New(fake.Valid), "rev-cli": matrixFake{name: "rev-cli"}, "sc-host": selfCritiqueHostFake{}},
		ArtifactDir: t.TempDir(), TempBase: t.TempDir(),
	}
	ws, _ := makeWorkspace(t)
	out, err := m.Run(Request{Workspace: ws, Mode: review.ModeReport, Surface: "cli", Profile: "sc"})
	if err != nil {
		t.Fatalf("run: %v", err)
	}
	prompt := read(t, filepath.Join(out.RunDir, "calls", "c-final-selfcritique", "prompt.md"))
	// A dismissed finding with a unique id keeps it, so the id a rejection reason cites still names
	// the same finding, and its reason line is labelled with that id.
	if !strings.Contains(prompt, `"id": "f1"`) || !strings.Contains(prompt, "f1 ") || !strings.Contains(prompt, ": rejected — ") {
		t.Errorf("self-critique prompt must keep the dismissed finding's unique id; prompt=%s", prompt)
	}
	decisions := read(t, filepath.Join(out.RunDir, "decisions", "host-adjudication.json"))
	if !strings.Contains(decisions, "overturned on final self-critique") {
		t.Errorf("a wrongly-rejected finding must be overturned by the final self-critique; decisions=%s", decisions)
	}
}

// TestApply_ModelDrivenRemediation_EditsRealCode pins H4: with a real (non-fake) host lane, apply
// mode produces an ACTUAL code fix from the model — not the comment marker.
func TestApply_ModelDrivenRemediation_EditsRealCode(t *testing.T) {
	cfg := config.Default()
	cfg.Adapters["rev-cli"] = config.Adapter{ModelIdentity: "invocation_tag"}
	cfg.Adapters["host-cli"] = config.Adapter{ModelIdentity: "invocation_tag"}
	cfg.ModelCatalog["rev-model"] = config.CatalogEntry{Provider: "x", CanonicalModel: "mm", Adapters: map[string]config.AdapterModel{"rev-cli": {ModelArg: "mm"}}}
	cfg.ModelCatalog["host-model"] = config.CatalogEntry{Provider: "x", CanonicalModel: "mm", Adapters: map[string]config.AdapterModel{"host-cli": {ModelArg: "mm"}}}
	cfg.Profiles["remed"] = config.Profile{
		Description: "model-driven remediation", AdapterPreference: []string{"host-cli", "rev-cli", "fake"},
		Lanes: map[string]config.Lane{
			"author_remediator": {Execution: "host", Adapter: "host-cli", Model: "host-model"},
			"reviewer":          {Execution: "adapter", Adapter: "rev-cli", Model: "rev-model"},
		},
	}
	m := &Manager{
		Cfg:         cfg,
		Adapters:    map[string]modelcall.Adapter{"fake": fake.New(fake.Valid), "rev-cli": matrixFake{name: "rev-cli"}, "host-cli": remediationHostFake{}},
		ArtifactDir: t.TempDir(), TempBase: t.TempDir(),
	}
	ws, file := makeWorkspace(t)
	if _, err := m.Run(Request{Workspace: ws, Mode: review.ModeApply, Surface: "cli", Profile: "remed"}); err != nil {
		t.Fatalf("apply run failed: %v", err)
	}
	got := read(t, file)
	if !strings.Contains(got, "func main() { _ = 0 }") {
		t.Errorf("model-driven remediation must apply a REAL edit; file=%q", got)
	}
	if strings.Contains(got, "// reviewmesh[") {
		t.Errorf("a real edit was expected, not the marker fallback; file=%q", got)
	}
}

func TestMalformed_HaltsClassG_Exit8(t *testing.T) {
	m := newManager(t, fake.Malformed)
	ws, _ := makeWorkspace(t)
	out, err := m.Run(Request{Workspace: ws, Mode: review.ModeReport, Surface: "cli"})
	if err == nil {
		t.Fatal("expected a halt for malformed reviewer output")
	}
	if fault.CodeOf(err) != fault.Internal {
		t.Errorf("exit code = %d, want %d (internal/Class G)", fault.CodeOf(err), fault.Internal)
	}
	if out.Status != "halted" {
		t.Errorf("status = %q, want halted", out.Status)
	}
	mustExist(t, filepath.Join(out.RunDir, "calls", "c-0001", "halt-record.json"))
}

// A proven identity mismatch (the fake's identity_mismatch scenario reports proving evidence of
// another model) halts the review: Class E, a model fault (exit 5), with the mismatch recorded on the
// call and in its halt record.
func TestIdentityMismatch_HaltsClassE_Exit5(t *testing.T) {
	m := newManager(t, fake.IdentityMismatch)
	ws, _ := makeWorkspace(t)
	out, err := m.Run(Request{Workspace: ws, Mode: review.ModeReport, Surface: "cli"})
	if fault.CodeOf(err) != fault.Model || int(fault.CodeOf(err)) != 5 {
		t.Fatalf("exit code = %d, want %d (model fault)", fault.CodeOf(err), fault.Model)
	}
	if fault.ReasonOf(err) != "model_identity_mismatch" {
		t.Errorf("reason = %q, want model_identity_mismatch", fault.ReasonOf(err))
	}
	if out.Status != "halted" || out.Halt == nil || *out.Halt != "E" {
		t.Errorf("status = %q halt = %v, want halted / E", out.Status, out.Halt)
	}
	cs := readCallStatus(t, out.RunDir, "c-0001")
	if cs.VerificationStatus != review.VerifMismatch || cs.ActualModel != "fake-9-wrong" || cs.IdentityEvidence != review.EvidenceEnvelope {
		t.Errorf("call-status = %q/%q/%q, want mismatch / fake-9-wrong / envelope", cs.VerificationStatus, cs.ActualModel, cs.IdentityEvidence)
	}
	mustExist(t, filepath.Join(out.RunDir, "calls", "c-0001", "halt-record.json"))
	mustExist(t, filepath.Join(out.RunDir, "calls", "c-0001", "model-verification.json"))
}

func TestDuplicate_DedupedToOne(t *testing.T) {
	m := newManager(t, fake.Duplicate)
	ws, _ := makeWorkspace(t)
	out, err := m.Run(Request{Workspace: ws, Mode: review.ModeReport, Surface: "cli"})
	if err != nil {
		t.Fatalf("run failed: %v", err)
	}
	if len(out.Findings) != 1 {
		t.Errorf("findings after dedup = %d, want 1", len(out.Findings))
	}
	if out.Findings[0].Severity != review.SeverityHigh {
		t.Errorf("dedup kept severity %q, want high", out.Findings[0].Severity)
	}
}

func TestApply_SingleFileTarget(t *testing.T) {
	m := newManager(t, fake.Valid)
	_, file := makeWorkspace(t)

	// the workspace target is a single file, not a directory
	_, err := m.Run(Request{Workspace: file, Mode: review.ModeApply, Surface: "cli"})
	if err != nil {
		t.Fatalf("single-file apply failed: %v", err)
	}
	if !strings.Contains(read(t, file), "// reviewmesh[") {
		t.Error("single-file apply did not modify the target file")
	}
}

func TestApply_RepoLike_DoesNotTouchInternalPaths(t *testing.T) {
	m := newManager(t, fake.Valid)
	ws := t.TempDir()
	if err := os.WriteFile(filepath.Join(ws, "main.go"), []byte("package main\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	mkFile(t, filepath.Join(ws, ".git", "config"), "ORIG-GIT")
	mkFile(t, filepath.Join(ws, "tmp", "x"), "ORIG-TMP")

	_, err := m.Run(Request{Workspace: ws, Mode: review.ModeApply, Surface: "cli"})
	if err != nil {
		t.Fatalf("apply on repo-like workspace failed: %v", err)
	}
	if got := read(t, filepath.Join(ws, ".git", "config")); got != "ORIG-GIT" {
		t.Errorf(".git/config was modified: %q", got)
	}
	if got := read(t, filepath.Join(ws, "tmp", "x")); got != "ORIG-TMP" {
		t.Errorf("tmp/x was modified: %q", got)
	}
	if !strings.Contains(read(t, filepath.Join(ws, "main.go")), "// reviewmesh[") {
		t.Error("expected the allowed file main.go to be edited")
	}
}

func TestRunContext_PreCancelledHalts(t *testing.T) {
	m := newManager(t, fake.Valid)
	ws, _ := makeWorkspace(t)
	ctx, cancel := context.WithCancel(context.Background())
	cancel() // cancelled before the run starts
	out, err := m.RunContext(ctx, Request{Workspace: ws, Mode: review.ModeReport, Surface: "cli"})
	if err == nil {
		t.Fatal("a cancelled context should halt the run")
	}
	if out.Status != "halted" {
		t.Errorf("status = %q, want halted", out.Status)
	}
	// The on-disk halt record uses the same code the MCP servers report for a cancelled run.
	if fault.ReasonOf(err) != ReasonRunCancelled || out.HaltReason != ReasonRunCancelled {
		t.Errorf("reason = %q / %q, want %q", fault.ReasonOf(err), out.HaltReason, ReasonRunCancelled)
	}
	if rec := haltRecordOf(t, out.RunDir); rec["reasonCode"] != ReasonRunCancelled {
		t.Errorf("halt record reasonCode = %v, want %q", rec["reasonCode"], ReasonRunCancelled)
	}
}

// blockingFake is a reviewer that runs until its context ends.
type blockingFake struct{}

func (blockingFake) Name() string              { return "fake" }
func (blockingFake) Available() (bool, string) { return true, "blocking fake (test)" }
func (blockingFake) Invoke(ctx context.Context, _ modelcall.Call) (modelcall.Result, error) {
	<-ctx.Done()
	return modelcall.Result{ExitCode: -1}, ctx.Err()
}

// TestRunContext_DeadlineIsNotACancellation: a call stopped by a deadline (a surface's turn budget)
// halts with the deadline as its cause, so a surface does not report it as the caller cancelling.
func TestRunContext_DeadlineIsNotACancellation(t *testing.T) {
	m := managerWith(t, blockingFake{})
	ws, _ := makeWorkspace(t)
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	_, err := m.RunContext(ctx, Request{Workspace: ws, Mode: review.ModeReport, Surface: "cli"})
	if err == nil {
		t.Fatal("a run past its deadline should halt")
	}
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("err = %v, want it to wrap context.DeadlineExceeded", err)
	}
	if errors.Is(err, context.Canceled) {
		t.Errorf("err = %v reads as a caller cancellation", err)
	}
}

func TestApply_UnshownFileNotEdited(t *testing.T) {
	m := newManager(t, fake.UnshownFile)
	ws, file := makeWorkspace(t)
	out, err := m.Run(Request{Workspace: ws, Mode: review.ModeApply, Surface: "cli"})
	if err != nil {
		t.Fatalf("apply: %v", err)
	}
	if out.Status != "stable" {
		t.Errorf("status = %q, want stable", out.Status)
	}
	// the finding targeted a file never shown to the reviewer → no edit to any real file
	if strings.Contains(read(t, file), "// reviewmesh[") {
		t.Error("a finding for an unshown file must not edit a real workspace file")
	}
}

func TestCI_SurfaceCapsToReportNoWrite(t *testing.T) {
	m := newManager(t, fake.Valid)
	ws, file := makeWorkspace(t)
	// even if apply is requested, the ci surface caps the effective mode to report
	out, err := m.Run(Request{Workspace: ws, Mode: review.ModeApply, Surface: "ci"})
	if err != nil {
		t.Fatalf("ci review: %v", err)
	}
	if out.Mode != review.ModeReport {
		t.Errorf("ci surface should cap mode to report, got %q", out.Mode)
	}
	if strings.Contains(read(t, file), "// reviewmesh[") {
		t.Error("ci mode must not write to the workspace")
	}
}

func TestInnerLoop_ApproveStopsAfterOnePass(t *testing.T) {
	m := newManager(t, fake.Empty) // verdict approve, no findings
	ws, _ := makeWorkspace(t)
	out, err := m.Run(Request{Workspace: ws, Mode: review.ModeReport, Surface: "cli"})
	if err != nil {
		t.Fatalf("report: %v", err)
	}
	if _, statErr := os.Stat(filepath.Join(out.RunDir, "calls", "c-0001-i2")); !os.IsNotExist(statErr) {
		t.Error("approve should stop the inner loop after one pass (no -i2)")
	}
}

func TestInnerLoop_StableStopsBeforeCap(t *testing.T) {
	m := newManager(t, fake.Valid) // same finding every pass → stable after two passes
	ws, _ := makeWorkspace(t)
	out, err := m.Run(Request{Workspace: ws, Mode: review.ModeReport, Surface: "cli"})
	if err != nil {
		t.Fatalf("report: %v", err)
	}
	mustExist(t, filepath.Join(out.RunDir, "calls", "c-0001-i2", "prompt.md")) // a 2nd pass ran
	if _, statErr := os.Stat(filepath.Join(out.RunDir, "calls", "c-0001-i3")); !os.IsNotExist(statErr) {
		t.Error("a stable finding set should stop before maxInner (no -i3)")
	}
}

func TestInnerLoop_AddressedContextInLaterPass(t *testing.T) {
	m := newManager(t, fake.Valid)
	ws, _ := makeWorkspace(t)
	out, err := m.Run(Request{Workspace: ws, Mode: review.ModeReport, Surface: "cli"})
	if err != nil {
		t.Fatalf("report: %v", err)
	}
	p2 := read(t, filepath.Join(out.RunDir, "calls", "c-0001-i2", "prompt.md"))
	if !strings.Contains(p2, "PREVIOUSLY REPORTED THIS CYCLE") {
		t.Error("the second reviewer pass prompt should carry the in-cycle reported-context")
	}
}

func TestRetry_FirstMalformedThenValidSucceeds(t *testing.T) {
	m := newManager(t, fake.MalformedThenValid)
	ws, _ := makeWorkspace(t)
	out, err := m.Run(Request{Workspace: ws, Mode: review.ModeReport, Surface: "cli"})
	if err != nil {
		t.Fatalf("retry should recover: %v", err)
	}
	if out.Status != "stable" {
		t.Errorf("status = %q, want stable", out.Status)
	}
	// a retry attempt directory must exist (proof the second attempt ran)
	mustExist(t, filepath.Join(out.RunDir, "calls", "c-0001", "retry-1", "prompt.md"))
}

func TestRetry_BothMalformedHaltsClassG(t *testing.T) {
	m := newManager(t, fake.Malformed)
	ws, _ := makeWorkspace(t)
	out, err := m.Run(Request{Workspace: ws, Mode: review.ModeReport, Surface: "cli"})
	if fault.CodeOf(err) != fault.Internal {
		t.Fatalf("exit code = %d, want %d (Class G)", fault.CodeOf(err), fault.Internal)
	}
	mustExist(t, filepath.Join(out.RunDir, "calls", "c-0001", "retry-1", "prompt.md")) // retry was attempted
	mustExist(t, filepath.Join(out.RunDir, "calls", "c-0001", "halt-record.json"))
}

// A proven identity mismatch does not retry: a retry would ask the same executor again and could only
// paper over a substitution that already happened.
func TestNoRetry_IdentityMismatch(t *testing.T) {
	m := newManager(t, fake.IdentityMismatch)
	ws, _ := makeWorkspace(t)
	out, err := m.Run(Request{Workspace: ws, Mode: review.ModeReport, Surface: "cli"})
	if fault.CodeOf(err) != fault.Model {
		t.Fatalf("a proven identity mismatch must halt as a model fault: %v", err)
	}
	if _, statErr := os.Stat(filepath.Join(out.RunDir, "calls", "c-0001", "retry-1")); !os.IsNotExist(statErr) {
		t.Error("identity mismatch must NOT retry — the first answer was already schema-valid")
	}
}

func TestNoRetry_Timeout(t *testing.T) {
	m := newManager(t, fake.Timeout)
	ws, _ := makeWorkspace(t)
	out, err := m.Run(Request{Workspace: ws, Mode: review.ModeReport, Surface: "cli"})
	// The timed-out seat is lost to capacity; as the only seat, no seat answered, so the run halts.
	if fault.ReasonOf(err) != ReasonPanelNoSeatAnswered {
		t.Fatalf("a panel whose only seat timed out halts as %s, got %v", ReasonPanelNoSeatAnswered, err)
	}
	if out.RunDir == "" {
		t.Fatal("the run recorded no run directory")
	}
	// The timeout is what took the seat out: it is recorded as a lost seat with the timeout signal.
	partial, _ := out.PartialPanel.(*PartialPanel)
	if partial == nil || len(partial.Lost) != 1 || partial.Lost[0].Signal != string(modelcall.SignalTimeout) {
		t.Fatalf("want one seat lost to the timeout, got %+v", out.PartialPanel)
	}
	// The call was attempted once, and only once.
	mustExist(t, filepath.Join(out.RunDir, "calls", "c-0001", "prompt.md"))
	if _, statErr := os.Stat(filepath.Join(out.RunDir, "calls", "c-0001", "retry-1")); !os.IsNotExist(statErr) {
		t.Error("adapter timeout/failure must NOT retry")
	}
}

func TestConverge_NoFindings_Stable(t *testing.T) {
	m := newManager(t, fake.Empty)
	ws, _ := makeWorkspace(t)
	out, err := m.Run(Request{Workspace: ws, Mode: review.ModeApply, Surface: "cli"})
	if err != nil {
		t.Fatalf("run failed: %v", err)
	}
	if out.Status != "stable" || len(out.Findings) != 0 {
		t.Errorf("status=%q findings=%d, want stable/0", out.Status, len(out.Findings))
	}
}

func TestApply_SingleCycleConfigSucceeds(t *testing.T) {
	m := newManager(t, fake.Valid)
	one := 1
	m.Cfg.Review.MaxOuterCycles = &one // one-shot apply must succeed, not cap-halt
	ws, _ := makeWorkspace(t)
	out, err := m.Run(Request{Workspace: ws, Mode: review.ModeApply, Surface: "cli"})
	if err != nil {
		t.Fatalf("a single-cycle apply should succeed: %v", err)
	}
	if out.Status != "stable" {
		t.Errorf("status = %q, want stable", out.Status)
	}
}

func TestConverge_CapHalt_Exit7(t *testing.T) {
	m := newManager(t, fake.Churn)
	two := 2
	m.Cfg.Review.MaxOuterCycles = &two // make the cap quick + deterministic
	ws, _ := makeWorkspace(t)
	out, err := m.Run(Request{Workspace: ws, Mode: review.ModeApply, Surface: "cli"})
	if err == nil {
		t.Fatal("expected a cap halt for a non-converging (churn) review")
	}
	if fault.CodeOf(err) != fault.Policy {
		t.Errorf("exit code = %d, want %d (policy/cap)", fault.CodeOf(err), fault.Policy)
	}
	if out.Status != "halted" {
		t.Errorf("status = %q, want halted", out.Status)
	}
}

// fixedOnceFake reports one finding on main.go until a prompt carries an applied fix forward, then
// reports nothing: the reviewer of a converging apply that does not raise a fixed finding again.
type fixedOnceFake struct{}

func (fixedOnceFake) Name() string              { return "fake" }
func (fixedOnceFake) Available() (bool, string) { return true, "fixed-once fake (test)" }
func (fixedOnceFake) Invoke(ctx context.Context, c modelcall.Call) (modelcall.Result, error) {
	findings := `[{"id":"F-1","kind":"fail","severity":"high","title":"fixed once","file":"main.go","location":"1","source":"reviewer"}]`
	verdict := "request_changes"
	if strings.Contains(c.Prompt, "applied (fixed)") {
		findings, verdict = `[]`, "approve"
	}
	js := fmt.Sprintf(`{"schemaVersion":1,"role":%q,"phase":%q,"summary":"s","verdict":%q,"findings":%s}`,
		calllabel.Role(ctx), calllabel.Phase(ctx), verdict, findings)
	return judged(c, modelcall.Result{ExitCode: 0, Stdout: []byte(js)}, review.EvidenceEnvelope, c.Model)
}

// TestConverge_AppliedFindingStaysOnTheResult: a finding applied in an earlier outer cycle and not
// raised again is still listed, as applied, on the final result, so the list agrees with the count.
func TestConverge_AppliedFindingStaysOnTheResult(t *testing.T) {
	m := managerWith(t, fixedOnceFake{})
	three := 3
	m.Cfg.Review.MaxOuterCycles = &three
	ws, _ := makeWorkspace(t)
	out, err := m.Run(Request{Workspace: ws, Mode: review.ModeApply, Surface: "cli"})
	if err != nil {
		t.Fatalf("apply: %v", err)
	}
	if out.Applied != 1 {
		t.Fatalf("applied = %d, want 1", out.Applied)
	}
	listed := 0
	for i := range out.Findings {
		if out.Decisions[i].State == review.StateApplied {
			listed++
		}
	}
	if listed != out.Applied {
		t.Errorf("%d finding(s) listed as applied, but the count is %d: %+v", listed, out.Applied, out.Decisions)
	}
}

func mkFile(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestEmptyApprove_NoFindings(t *testing.T) {
	m := newManager(t, fake.Empty)
	ws, _ := makeWorkspace(t)
	out, err := m.Run(Request{Workspace: ws, Mode: review.ModeReport, Surface: "cli"})
	if err != nil {
		t.Fatalf("run failed: %v", err)
	}
	if len(out.Findings) != 0 {
		t.Errorf("findings = %d, want 0", len(out.Findings))
	}
}
