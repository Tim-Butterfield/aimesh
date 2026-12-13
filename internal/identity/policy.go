package identity

import (
	"strings"

	"github.com/Tim-Butterfield/modelcall"
	"github.com/Tim-Butterfield/modelcall/httpapi"
	"github.com/Tim-Butterfield/modelcall/shell"
)

// Constraint is aimesh's default seat policy: how the model a seat names constrains the model that
// may serve it. It is adapter-agnostic and carries no model catalog. A trailing parameter suffix,
// "[...]" or "(...)", is ignored when classifying the name, so "opus[1m]" is the bare word "opus".
//
//   - An empty name asks for the executor's default: MatchExact, which the judge treats as
//     unconstrained.
//   - A name containing a digit ("gpt-5.6-sol", "claude-opus-4-8", "Gemini 3.1 Pro (High)") names one
//     concrete model: MatchSelector whose Accept takes the same name (trimmed, lower-cased, a trailing
//     "[...]" suffix ignored on both sides) and, for a name that does not itself end in an 8-digit
//     date, also the dated snapshot "<name>-YYYYMMDD" a provider serves for an undated versioned name.
//     Nothing else is accepted.
//   - A bare word with no digit and no "/" ("opus", "sonnet", "haiku") is a family alias the executor
//     resolves: MatchSelector, accepting a served model whose name contains the word as a whole token
//     (tokens split on space, "-", "_", "/", ".", ":", "[", "]", "(" and ")", compared lower-case). A
//     name that itself splits into several tokens ("gpt-oss") must appear as the same contiguous run.
//   - A path with no digit ("openrouter/auto", "openrouter/free") is a router selector: MatchSelector
//     with no Accept, so whatever it routes to is recorded as provenance and nothing is enforced.
//
// A concrete name is also accepted under the adapter's own naming rules from modelcall: the shell
// recipe's Normalize (grok-cli's "-build" serving name) and the hosted API's Resolves (a provider's
// dated or re-spelled id). A selector call bypasses those rules in modelcall's judge, so the policy
// applies them itself; an adapter modelcall adds brings its rules with it.
//
// Every bare word is enforced as a family. An alias whose word never appears in the served model's
// name, such as claude-code's "default" or "opusplan", therefore fails against proving evidence and
// halts the run; a seat that wants such a model names it concretely ("claude-opus-4-8") instead.
func Constraint(adapter, model string) (modelcall.Match, func(string) bool) {
	m := strings.TrimSpace(model)
	base := stripSuffix(m)
	switch {
	case base == "":
		return modelcall.MatchExact, nil
	case strings.ContainsAny(base, "0123456789"):
		want := exactForm(m)
		dated := !endsInDate(want)
		same := adapterNaming(adapter)
		return modelcall.MatchSelector, func(served string) bool {
			s := exactForm(served)
			return s == want || (dated && isDatedSnapshot(s, want)) || (same != nil && same(m, served))
		}
	case strings.Contains(base, "/"):
		return modelcall.MatchSelector, nil
	default:
		want := tokens(base)
		if len(want) == 0 {
			return modelcall.MatchExact, nil // nothing but separators: compare exactly
		}
		return modelcall.MatchSelector, func(served string) bool { return containsRun(tokens(served), want) }
	}
}

// adapterNaming returns the shipped adapter's own rule for "served is the requested model under the
// executor's naming", or nil when the adapter has none. It combines the shell recipe's Normalize
// (both names normalized, trimmed and lower-cased, compared equal) and the recipe's Resolves (a shell
// recipe's or a hosted API's), exactly as modelcall's judge applies them to an exact request.
func adapterNaming(adapter string) func(requested, served string) bool {
	sh := shell.Recipes()[adapter]
	normalize, resolves := sh.Normalize, sh.Resolves
	if resolves == nil {
		resolves = httpapi.Recipes()[adapter].Resolves
	}
	if normalize == nil && resolves == nil {
		return nil
	}
	return func(requested, served string) bool {
		requested, served = strings.TrimSpace(requested), strings.TrimSpace(served)
		if normalize != nil && strings.EqualFold(strings.TrimSpace(normalize(requested)), strings.TrimSpace(normalize(served))) {
			return true
		}
		return resolves != nil && resolves(requested, served)
	}
}

// stripSuffix drops one trailing parameter suffix, "[...]" or "(...)", and surrounding space.
func stripSuffix(s string) string {
	s = strings.TrimSpace(s)
	for _, p := range [][2]string{{"[", "]"}, {"(", ")"}} {
		if strings.HasSuffix(s, p[1]) {
			if i := strings.LastIndex(s, p[0]); i > 0 {
				return strings.TrimSpace(s[:i])
			}
		}
	}
	return s
}

// exactForm is the comparison form of a concrete name: trimmed, lower-cased, with a trailing "[...]"
// parameter suffix (such as a context-window marker) removed. A "(...)" suffix is kept, because it
// can name a distinct variant.
func exactForm(s string) string {
	s = strings.TrimSpace(s)
	if strings.HasSuffix(s, "]") {
		if i := strings.LastIndex(s, "["); i > 0 {
			s = s[:i]
		}
	}
	return strings.ToLower(strings.TrimSpace(s))
}

// endsInDate reports whether s ends in "-" followed by exactly eight digits.
func endsInDate(s string) bool {
	i := strings.LastIndexByte(s, '-')
	return i >= 0 && isEightDigits(s[i+1:])
}

// isDatedSnapshot reports whether served is want followed by "-YYYYMMDD".
func isDatedSnapshot(served, want string) bool {
	rest, ok := strings.CutPrefix(served, want+"-")
	return ok && isEightDigits(rest)
}

func isEightDigits(s string) bool {
	if len(s) != 8 {
		return false
	}
	for _, r := range s {
		if r < '0' || r > '9' {
			return false
		}
	}
	return true
}

// containsRun reports whether want appears as a contiguous run of whole tokens in have. For a single
// word that is "has the word as a token"; a hyphenated alias ("gpt-oss") must appear as the same run.
func containsRun(have, want []string) bool {
	for i := 0; i+len(want) <= len(have); i++ {
		match := true
		for j, w := range want {
			if have[i+j] != w {
				match = false
				break
			}
		}
		if match {
			return true
		}
	}
	return false
}

// tokens splits a model name into lower-case tokens on the policy's separators.
func tokens(s string) []string {
	return strings.FieldsFunc(strings.ToLower(s), func(r rune) bool {
		return strings.ContainsRune(" -_/.:[]()", r)
	})
}

// Call builds the modelcall.Call for a seat on the named adapter: the model is sent as named, judged
// under Constraint.
func Call(adapter, model, effort, workDir, prompt string) modelcall.Call {
	match, accept := Constraint(adapter, model)
	return modelcall.Call{Model: model, Match: match, Accept: accept, Effort: effort, WorkDir: workDir, Prompt: prompt}
}
