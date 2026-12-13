package mode

import (
	"testing"

	"github.com/Tim-Butterfield/aimesh/internal/explore/round"
	"github.com/Tim-Butterfield/aimesh/internal/explore/schema"
)

// TestBlindFindings_DuplicateStatementKeepsHighestSeverity: an envelope repeating a statement cannot lower
// its severity, whichever order the duplicates arrive in.
func TestBlindFindings_DuplicateStatementKeepsHighestSeverity(t *testing.T) {
	for _, order := range [][]string{{"critical", "low"}, {"low", "critical"}} {
		var findings []any
		for _, sev := range order {
			findings = append(findings, map[string]any{"statement": "race in flush", "severity": sev})
		}
		env := schema.Envelope{
			Identity: schema.ExplorerIdentity{Adapter: "a", Model: "m"}, Order: 0,
			IdentityStatus: schema.IdentityVerified, Response: map[string]any{"findings": findings},
		}
		got := blindFindings([]round.Round{round.NewRound(1, true, "ph", []schema.Envelope{env}, nil)})
		f, ok := got[findingKey{schema.EnvelopeRef(1, 0), "race in flush"}]
		if !ok || f.Severity != schema.SeverityCritical {
			t.Errorf("order %v: want critical, got %+v", order, f)
		}
	}
}
