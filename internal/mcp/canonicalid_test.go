package mcp

import (
	"encoding/json"
	"testing"
)

// TestCanonicalID_NumbersByExactValue: equal numbers in different spellings share a key, distinct
// integers beyond float64's exact range do not, and a string id never matches a number.
func TestCanonicalID_NumbersByExactValue(t *testing.T) {
	same := [][2]string{{`1`, `1.0`}, {`1`, `1e0`}, {` 7 `, `7`}, {`"a"`, ` "a" `}}
	for _, p := range same {
		if a, b := canonicalID(json.RawMessage(p[0])), canonicalID(json.RawMessage(p[1])); a != b {
			t.Errorf("ids %s and %s should correlate: %q vs %q", p[0], p[1], a, b)
		}
	}
	distinct := [][2]string{{`9007199254740993`, `9007199254740992`}, {`1`, `"1"`}}
	for _, p := range distinct {
		if a, b := canonicalID(json.RawMessage(p[0])), canonicalID(json.RawMessage(p[1])); a == b {
			t.Errorf("ids %s and %s must not share a key %q", p[0], p[1], a)
		}
	}
}
