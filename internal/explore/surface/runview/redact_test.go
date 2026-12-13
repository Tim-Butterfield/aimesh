package runview

import (
	"errors"
	"strings"
	"testing"

	"github.com/Tim-Butterfield/aimesh/internal/explore/canon"
	"github.com/Tim-Butterfield/aimesh/internal/explore/pipeline"
	"github.com/Tim-Butterfield/aimesh/internal/explore/schema"
)

// The halt breakdown both servers return names no host path, in its message or in a drop reason.
func TestFailure_RedactsPaths(t *testing.T) {
	out := pipeline.Result{Dropped: []pipeline.Dropped{{Reason: `exec "/opt/tools/bin/cli" failed`}}}
	f := Failure(schema.RawTask{}, out, errors.New("open C:\\Users\\me\\run.json: denied"))
	msg := f["message"].(string)
	reason := f["dropped"].([]map[string]any)[0]["reason"].(string)
	for _, s := range []string{msg, reason} {
		if strings.Contains(s, "Users") || strings.Contains(s, "/opt") || !strings.Contains(s, "<path>") {
			t.Errorf("not redacted: %q", s)
		}
	}
}

// A path with a space in a directory name is redacted whole, a file URL is a path, and other URLs are kept.
func TestRedactPaths_SpacesAndURLs(t *testing.T) {
	for _, tc := range []struct{ in, want string }{
		{"exec /Users/me/My Project/bin failed", "exec <path> failed"},
		{`exec "/Users/me/My Project/bin" failed`, `exec "<path>" failed`},
		{`open 'C:\Program Files\tool\x.exe': denied`, `open '<path>': denied`},
		{"GET https://api.example.com/v1/chat failed", "GET https://api.example.com/v1/chat failed"},
		{"read file:///Users/me/secret.txt failed", "read <path> failed"},
		{"/usr/bin/tool and then more", "<path> and then more"},
	} {
		if got := RedactPaths(tc.in); got != tc.want {
			t.Errorf("RedactPaths(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
}

// Substitution details and a missing narrative's reason are error text, so both are path-redacted.
func TestSubstitutionsAndNarrative_RedactPaths(t *testing.T) {
	out := pipeline.Result{
		CanonicalizerSubstitutions: []pipeline.CanonicalizerSubstitution{{
			Role: "canonicalizer-b", Detail: "exec /opt/tools/cli: quota",
			PassedOver: []pipeline.CanonicalizerAttempt{{Detail: "open C:\\Users\\me\\x: denied"}},
		}},
		NarrativeUnavailable: "read /Users/me/narrative.json failed",
	}
	subs := CanonicalizerSubstitutions(out)
	detail := subs[0]["detail"].(string)
	passed := subs[0]["passedOver"].([]map[string]any)[0]["detail"].(string)
	for _, s := range []string{detail, passed, NarrativeUnavailable(out)} {
		if strings.Contains(s, "/opt") || strings.Contains(s, "Users") || !strings.Contains(s, "<path>") {
			t.Errorf("not redacted: %q", s)
		}
	}
}

// Caveats for one explorer in different rounds, and for its confirmation reply, stay distinguishable.
func TestCaveatMaps_KeepRoundAndPhase(t *testing.T) {
	id := schema.ExplorerIdentity{Adapter: "a", Model: "m"}
	out := pipeline.Result{
		Envelopes: []schema.Envelope{{Identity: id, IdentityStatus: schema.IdentityUnknown}},
		Confirmation: &canon.Confirmation{IdentityCaveats: []canon.ReplyIdentity{
			{Explorer: id, IdentityStatus: schema.IdentityUnknown},
		}},
	}
	got := CaveatMaps(out)
	if len(got) != 2 {
		t.Fatalf("caveats = %v, want the round-1 and the confirm caveat", got)
	}
	if got[0]["round"] != 1 || got[0]["phase"] != nil {
		t.Errorf("round-1 caveat = %v, want round 1 and no phase", got[0])
	}
	if got[1]["phase"] != schema.PhaseConfirm || got[1]["round"] != nil {
		t.Errorf("confirm caveat = %v, want phase confirm and no round", got[1])
	}
}
