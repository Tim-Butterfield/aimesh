package identity

import (
	"errors"
	"testing"

	"github.com/Tim-Butterfield/modelcall"
)

func TestConstraint(t *testing.T) {
	cases := []struct {
		model    string
		match    modelcall.Match
		hasAccep bool
	}{
		{"gpt-5.6-sol", modelcall.MatchSelector, true},
		{"Gemini 3.1 Pro (High)", modelcall.MatchSelector, true},
		{"claude-opus-4-8", modelcall.MatchSelector, true},
		{"", modelcall.MatchExact, false},
		{"opus", modelcall.MatchSelector, true},
		{"opus[1m]", modelcall.MatchSelector, true},
		{"openrouter/free", modelcall.MatchSelector, false},
		{"openrouter/auto", modelcall.MatchSelector, false},
		{"openrouter/auto[x]", modelcall.MatchSelector, false},
	}
	for _, c := range cases {
		m, acc := Constraint("", c.model)
		if m != c.match || (acc != nil) != c.hasAccep {
			t.Errorf("Constraint(%q) = %s, accept %v; want %s, accept %v", c.model, m, acc != nil, c.match, c.hasAccep)
		}
	}
}

// A versioned name accepts itself (ignoring case and a trailing "[...]" suffix) and its dated
// snapshot, and nothing else; a name that already carries a date accepts only itself.
func TestConstraint_VersionedAccept(t *testing.T) {
	cases := []struct {
		model, served string
		want          bool
	}{
		{"claude-haiku-4-5", "claude-haiku-4-5", true},
		{"claude-haiku-4-5", "Claude-Haiku-4-5", true},
		{"claude-opus-4-8", "claude-opus-4-8[1m]", true},
		{"claude-opus-4-8[1m]", "claude-opus-4-8", true},
		{"claude-haiku-4-5", "claude-haiku-4-5-20251001", true},
		{"claude-haiku-4-5", "claude-haiku-4-5-2025100", false},  // seven digits
		{"claude-haiku-4-5", "claude-haiku-4-5-2025100a", false}, // not a date
		{"claude-haiku-4-5", "claude-haiku-4-5-20251001-x", false},
		{"claude-haiku-4-5", "claude-haiku-4-5-1", false},
		{"claude-haiku-4-5", "claude-haiku-4", false},
		{"claude-haiku-4-5", "claude-sonnet-5-5", false},
		{"claude-haiku-4-5-20251001", "claude-haiku-4-5-20251001", true},
		{"claude-haiku-4-5-20251001", "claude-haiku-4-5-20251001-20260101", false}, // dated request: equality only
		{"gpt-5.6-sol", "gpt-5.5", false},
		{"Gemini 3.1 Pro (High)", "Gemini 3.1 Pro (Low)", false},
	}
	for _, c := range cases {
		_, acc := Constraint("", c.model)
		if got := acc(c.served); got != c.want {
			t.Errorf("%q accepts %q = %v, want %v", c.model, c.served, got, c.want)
		}
	}
	// A bracket suffix on a bare word is ignored when classifying.
	if _, acc := Constraint("", "opus[1m]"); !acc("claude-opus-4-8[1m]") || acc("claude-sonnet-5") {
		t.Error("opus[1m] must be the family alias opus")
	}
}

func TestConstraint_FamilyAccept(t *testing.T) {
	cases := []struct {
		word, served string
		want         bool
	}{
		{"opus", "claude-opus-4-8[1m]", true},
		{"haiku", "claude-sonnet-5-5", false},
		{"sonnet", "claude-3-5-sonnet-20241022", true},
		{"opus", "notopus-1", false},
		{"Opus", "Claude Opus 4.8", true},
		{"fable", "claude-fable-5", true},
		{"gpt-oss", "openai/gpt-oss-120b", true},
		{"model-a", "model-a", true},
		{"model-a", "model-b", false},
		{"model-a", "a-model", false},
	}
	for _, c := range cases {
		_, acc := Constraint("", c.word)
		if got := acc(c.served); got != c.want {
			t.Errorf("%q accepts %q = %v, want %v", c.word, c.served, got, c.want)
		}
	}
}

// A concrete name is judged under the adapter's own modelcall naming rules as well as the policy's: a
// shell recipe's Normalize and a hosted API's Resolves. A different model is still a mismatch, and
// the rules apply only on the adapter that ships them.
func TestConstraint_AdapterNaming(t *testing.T) {
	judge := func(adapter, model, served string) error {
		_, err := modelcall.Finish(Call(adapter, model, "", "", "p"), modelcall.Result{}, modelcall.Observation{
			Evidence: modelcall.EvidenceProving, Candidates: []modelcall.Candidate{{Model: served}},
		})
		return err
	}
	cases := []struct {
		adapter, model, served string
		ok                     bool
	}{
		{"grok-cli", "grok-4.7", "grok-4.7-build", true},
		{"grok-cli", "grok-4.7", "grok-4.7-build-fast", false},
		{"grok-cli", "grok-4.7", "grok-4.6-build", false},
		{"openai", "gpt-5.4-nano", "gpt-5.4-nano-2026-03-17", true},
		{"openai", "gpt-5.4-nano", "gpt-5.4-mini-2026-03-17", false},
		{"openrouter", "anthropic/claude-haiku-5-5", "anthropic/claude-haiku-5.5", true},
		{"openrouter", "anthropic/claude-haiku-5-5", "anthropic/claude-sonnet-5.5", false},
		{"claude-code", "claude-opus-4-8", "claude-opus-4-8[1m]", true},
		{"claude-code", "claude-haiku-4-5", "claude-haiku-4-5-20251001", true},
		{"claude-code", "claude-haiku-4-5[1m]", "claude-haiku-4-5-20251001", true},
		{"claude-code", "claude-haiku-4-5", "claude-sonnet-4-5-20251001", false},
		{"", "grok-4.7", "grok-4.7-build", false}, // no adapter: the policy alone
		{"codex-cli", "grok-4.7", "grok-4.7-build", false},
	}
	for _, c := range cases {
		err := judge(c.adapter, c.model, c.served)
		if c.ok && err != nil {
			t.Errorf("%s: %q served as %q must verify, got %v", c.adapter, c.model, c.served, err)
		}
		if !c.ok && !errors.Is(err, modelcall.ErrMismatch) {
			t.Errorf("%s: %q served as %q must be a mismatch, got %v", c.adapter, c.model, c.served, err)
		}
	}
}

// The policy drives the judge end to end: the measured haiku→sonnet substitution is a proven mismatch,
// while a router records whatever it routed to.
func TestConstraint_Judged(t *testing.T) {
	judge := func(model, served string) (modelcall.Identity, error) {
		res, err := modelcall.Finish(Call("", model, "", "", "p"), modelcall.Result{}, modelcall.Observation{
			Evidence: modelcall.EvidenceProving, Candidates: []modelcall.Candidate{{Model: served}},
		})
		return res.Identity, err
	}
	if id, err := judge("opus", "claude-opus-4-8[1m]"); err != nil || !id.Verified() {
		t.Errorf("opus vs claude-opus-4-8[1m]: %v %s", err, id.Status())
	}
	if _, err := judge("haiku", "claude-sonnet-5-5"); !errors.Is(err, modelcall.ErrMismatch) {
		t.Errorf("haiku vs claude-sonnet-5-5 must be a mismatch, got %v", err)
	}
	if id, err := judge("sonnet", "claude-3-5-sonnet-20241022"); err != nil || !id.Verified() {
		t.Errorf("sonnet vs claude-3-5-sonnet-20241022: %v %s", err, id.Status())
	}
	if id, err := judge("openrouter/free", "vendor/anything:free"); err != nil || id.Status() != modelcall.StatusObserved {
		t.Errorf("openrouter/free: %v %s", err, id.Status())
	}
	if _, err := judge("gpt-5.6-sol", "gpt-5.5"); !errors.Is(err, modelcall.ErrMismatch) {
		t.Errorf("an exact versioned name must not accept another model, got %v", err)
	}
	if id, err := judge("claude-haiku-4-5", "claude-haiku-4-5-20251001"); err != nil || !id.Verified() {
		t.Errorf("the dated snapshot of an undated versioned name: %v %s", err, id.Status())
	}
	// An alias whose word never appears in served ids is enforced as a family and fails.
	if _, err := judge("default", "claude-opus-4-8"); !errors.Is(err, modelcall.ErrMismatch) {
		t.Errorf("default vs claude-opus-4-8 must be a mismatch, got %v", err)
	}
}

func TestWireMapping(t *testing.T) {
	for e, want := range map[modelcall.Evidence]Tier{
		modelcall.EvidenceProving: TierEnvelope, modelcall.EvidenceReported: TierCLIStatus,
		modelcall.EvidenceAccepted: TierInvocationTag, modelcall.EvidenceSelfReport: TierSelfReport,
		modelcall.EvidenceNone: TierNone,
	} {
		if got := TierOf(e); got != want {
			t.Errorf("TierOf(%s) = %s, want %s", e, got, want)
		}
	}
	judged := func(c modelcall.Call, ev modelcall.Evidence, served string) string {
		res, _ := modelcall.Finish(c, modelcall.Result{}, modelcall.Observation{
			Evidence: ev, Invoked: "claude-opus-4-8-medium", Candidates: []modelcall.Candidate{{Model: served}},
		})
		return StatusOf(res.Identity, c, "devin-cli")
	}
	exact := Call("", "Claude Opus 4.8", "medium", "", "p")
	if got := judged(exact, modelcall.EvidenceSelfReport, "claude-opus-4-8-medium"); got != StatusSelfReported {
		t.Errorf("a self-report agreeing with the invoked slug = %q, want self_reported", got)
	}
	if got := judged(exact, modelcall.EvidenceSelfReport, "gpt-5-4-medium"); got != StatusUnknown {
		t.Errorf("a disagreeing self-report = %q, want unknown", got)
	}
	// agy's recipe declares no normalization, so a self-reported display name agrees only when it
	// equals the request after trimming and lower-casing.
	agy := Call("", "Gemini 3.1 Pro (High)", "", "", "p")
	res, _ := modelcall.Finish(agy, modelcall.Result{}, modelcall.Observation{Evidence: modelcall.EvidenceSelfReport, Candidates: []modelcall.Candidate{{Model: "Gemini 3.1 Pro High Thinking"}}})
	if got := StatusOf(res.Identity, agy, "agy-cli"); got != StatusUnknown {
		t.Errorf("agy self-report in another spelling = %q, want unknown", got)
	}
	res, _ = modelcall.Finish(agy, modelcall.Result{}, modelcall.Observation{Evidence: modelcall.EvidenceSelfReport, Candidates: []modelcall.Candidate{{Model: "gemini 3.1 pro (high)"}}})
	if got := StatusOf(res.Identity, agy, "agy-cli"); got != StatusSelfReported {
		t.Errorf("agy self-report naming the request = %q, want self_reported", got)
	}
	if got := judged(Call("", "m-1", "", "", "p"), modelcall.EvidenceProving, "m-1"); got != StatusVerified {
		t.Errorf("verified = %q", got)
	}
	if got := judged(Call("", "m-1", "", "", "p"), modelcall.EvidenceAccepted, ""); got != StatusAccepted {
		t.Errorf("accepted = %q", got)
	}
	if got := StatusOf(modelcall.Identity{}, Call("", "m", "", "", "p"), "x"); got != StatusUnknown {
		t.Errorf("zero = %q", got)
	}
}
