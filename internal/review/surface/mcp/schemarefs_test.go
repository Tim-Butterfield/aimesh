package mcp

import (
	"encoding/json"
	"strings"
	"testing"
)

// Every local "$ref" in a published schema resolves against that schema's own root: a client resolves
// "#/..." from the document it was given, not from the fragment the reference sits in.
func TestPublishedSchemas_LocalRefsResolveFromTheRoot(t *testing.T) {
	for name, literal := range map[string]string{
		"reportInput":     reportInputSchema,
		"remediateInput":  remediateInputSchema,
		"reportResult":    reportResultSchema,
		"remediateResult": remediateResultSchema,
		"runResult":       runResultSchema,
		"runStatus":       runStatusSchema,
	} {
		var root any
		if err := json.Unmarshal([]byte(literal), &root); err != nil {
			t.Fatalf("%s: schema is not JSON: %v", name, err)
		}
		walkRefs(root, func(ref string) {
			if !strings.HasPrefix(ref, "#/") {
				return
			}
			if !resolvePointer(root, strings.Split(strings.TrimPrefix(ref, "#/"), "/")) {
				t.Errorf("%s: $ref %q does not resolve from the schema root", name, ref)
			}
		})
	}
}

// The verification record's per-command items are described in place, so both passes carry the
// required command/ok/exitCode shape.
func TestVerificationSchema_ItemsAreDescribedInPlace(t *testing.T) {
	var v struct {
		Properties map[string]struct {
			Items struct {
				Required []string `json:"required"`
			} `json:"items"`
		} `json:"properties"`
	}
	if err := json.Unmarshal([]byte(verificationSchema), &v); err != nil {
		t.Fatal(err)
	}
	for _, pass := range []string{"before", "after"} {
		if got := strings.Join(v.Properties[pass].Items.Required, ","); got != "command,ok,exitCode" {
			t.Errorf("verification.%s items require %q, want command,ok,exitCode", pass, got)
		}
	}
}

// Effort is a reviewer-seat property; the single-role seats do not declare it, because the server
// refuses it there.
func TestPanelSchema_EffortOnlyOnReviewerSeats(t *testing.T) {
	var p struct {
		Properties map[string]json.RawMessage `json:"properties"`
	}
	if err := json.Unmarshal([]byte(panelSchema), &p); err != nil {
		t.Fatal(err)
	}
	var reviewers struct {
		Items struct {
			Properties map[string]any `json:"properties"`
		} `json:"items"`
	}
	if err := json.Unmarshal(p.Properties["reviewers"], &reviewers); err != nil {
		t.Fatal(err)
	}
	if _, ok := reviewers.Items.Properties["effort"]; !ok {
		t.Error("reviewers[] seats must declare effort")
	}
	for _, role := range []string{"cross_check", "verifier", "author_remediator"} {
		var seat struct {
			AdditionalProperties *bool          `json:"additionalProperties"`
			Properties           map[string]any `json:"properties"`
		}
		if err := json.Unmarshal(p.Properties[role], &seat); err != nil {
			t.Fatalf("%s: %v", role, err)
		}
		if _, ok := seat.Properties["effort"]; ok {
			t.Errorf("%s must not declare effort (the server refuses it)", role)
		}
		if seat.AdditionalProperties == nil || *seat.AdditionalProperties {
			t.Errorf("%s must be strict (additionalProperties: false)", role)
		}
	}
}

func walkRefs(node any, visit func(string)) {
	switch n := node.(type) {
	case map[string]any:
		for k, v := range n {
			if s, ok := v.(string); ok && k == "$ref" {
				visit(s)
				continue
			}
			walkRefs(v, visit)
		}
	case []any:
		for _, v := range n {
			walkRefs(v, visit)
		}
	}
}

func resolvePointer(node any, parts []string) bool {
	for _, p := range parts {
		m, ok := node.(map[string]any)
		if !ok {
			return false
		}
		if node, ok = m[p]; !ok {
			return false
		}
	}
	return true
}
