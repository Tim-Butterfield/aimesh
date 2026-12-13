package canon

import (
	"context"
	"encoding/json"
	"testing"
)

// twoMergeProvisional groups overlappingNoms into two entities, each of two different raw names, so both
// are splittable by a wrong_merge.
func twoMergeProvisional(t *testing.T) Result {
	t.Helper()
	noms := overlappingNoms() // Postgres(a), SQLite(a), Postgres(b), MySQL(b)
	propose := func([]Nomination) (Proposal, error) {
		return Proposal{
			Clusters: []ProposedCluster{
				{CanonicalID: "x", Name: "x", Members: []int{0, 1}},
				{CanonicalID: "y", Name: "y", Members: []int{2, 3}},
			},
			DecidedByCall: "c:canonicalize", DecidedByIdentity: ex("c", "m-c"),
		}, nil
	}
	res, err := Canonicalize(context.Background(), noms, fakeCanonicalizer{propose: propose})
	if err != nil {
		t.Fatalf("provisional canonicalization: %v", err)
	}
	res.Nominations = noms
	return res
}

// Several wrong_merge targets are resolved in the order they were first challenged, so identical inputs
// give a byte-identical confirmation record.
func TestConfirm_MultipleWrongMerges_DeterministicOrder(t *testing.T) {
	prov := twoMergeProvisional(t)
	chs := []Challenge{
		{Type: ChallengeWrongMerge, CanonicalID: "y", Reason: "different", By: ex("a", "m-a")},
		{Type: ChallengeWrongMerge, CanonicalID: "x", Reason: "different", By: ex("b", "m-b")},
	}
	var first []byte
	for i := range 30 {
		conf, err := Confirm(prov, Present(prov, "seed"), chs)
		if err != nil {
			t.Fatalf("confirm: %v", err)
		}
		if len(conf.Resolutions) != 2 || conf.Resolutions[0].Challenge.CanonicalID != "y" || conf.Resolutions[1].Challenge.CanonicalID != "x" {
			t.Fatalf("resolutions must follow first-challenge order (y, x): %+v", conf.Resolutions)
		}
		b, err := json.Marshal(conf)
		if err != nil {
			t.Fatalf("marshal: %v", err)
		}
		if i == 0 {
			first = b
		} else if string(b) != string(first) {
			t.Fatal("the confirmation record differs between identical runs")
		}
	}
}

// A provisional result without a ledger is treated as revision 1 rather than dereferenced.
func TestConfirm_NilLedger_NoPanic(t *testing.T) {
	prov := twoMergeProvisional(t)
	prov.Ledger = nil
	conf, err := Confirm(prov, Present(prov, "seed"), nil)
	if err != nil {
		t.Fatalf("confirm: %v", err)
	}
	if conf.Revision.Ledger == nil || conf.Revision.Ledger.Revision() != 2 {
		t.Fatalf("the confirmed revision must be 2, got %+v", conf.Revision.Ledger)
	}
}
