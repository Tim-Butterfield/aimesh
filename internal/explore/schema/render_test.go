package schema

import (
	"strings"
	"testing"
)

// A scalar string field must tell the model it is one string. A bare "string" beside "array of
// strings" fields led explorers to return evidence as a list, which drops the explorer.
func TestRenderSchema_ScalarStringSaysNotAList(t *testing.T) {
	out := RenderSchema(MinimumSchema())
	for _, want := range []string{
		`- "evidence": one string, not a list (required)`,
		`- "claims": array of strings (required)`,
		`- "confidence": number (required)`,
	} {
		if !strings.Contains(out, want) {
			t.Errorf("rendered schema lacks %q:\n%s", want, out)
		}
	}
}

func TestDefaultPrompt_EvidenceIsOneString(t *testing.T) {
	p := DefaultPrompt(RawTask{Purpose: "p", Criteria: []string{"c"}})
	if !strings.Contains(p, `"evidence" is ALL of your supporting reasoning as ONE string`) {
		t.Errorf("prompt does not describe evidence as one string:\n%s", p)
	}
}
