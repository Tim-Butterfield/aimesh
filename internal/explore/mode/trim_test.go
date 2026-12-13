package mode

import (
	"testing"

	"github.com/Tim-Butterfield/aimesh/internal/explore/schema"
)

// A whitespace-only criterion is not a criterion: it is skipped, so the decision freeze never meets an
// empty name after the panel has been paid for.
func TestShortlistBallot_SkipsBlankCriteria(t *testing.T) {
	got := shortlistBallot{}.Criteria(schema.RawTask{Criteria: []string{"cost", " ", "\t", ""}})
	if len(got) != 1 || got[0].Name != "cost" {
		t.Fatalf("criteria = %+v, want only %q", got, "cost")
	}
	for _, c := range got {
		if err := c.Validate(); err != nil {
			t.Errorf("criterion %q does not validate: %v", c.Name, err)
		}
	}
}

// A canonical ID is stored trimmed, matching how it is validated and how a challenge names it.
func TestParseClusterProposal_TrimsCanonicalID(t *testing.T) {
	raw := []byte(`{"clusters":[{"canonicalId":"  canon-0 ","name":"x","memberIndices":[0]}]}`)
	p, err := parseClusterProposal(raw, "c:canonicalize", schema.ExplorerIdentity{})
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	if len(p.Clusters) != 1 || p.Clusters[0].CanonicalID != "canon-0" {
		t.Fatalf("clusters = %+v, want the canonical ID trimmed", p.Clusters)
	}
}
