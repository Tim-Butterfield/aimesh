package govern

import "testing"

// An approval counted twice would raise a candidate's approvals from one ballot, so a ballot that repeats
// an approval is invalid, as one that repeats a ranking is.
func TestBallotValidate_RefusesDuplicateApproval(t *testing.T) {
	universe := map[string]bool{"a": true, "b": true}
	if err := (Ballot{Ranking: []string{"a", "b"}, Approved: []string{"a", "a"}}).Validate(universe); err == nil {
		t.Fatal("a duplicate approval must be refused")
	}
	if err := (Ballot{Ranking: []string{"a", "b"}, Approved: []string{"a"}}).Validate(universe); err != nil {
		t.Fatalf("a valid ballot was refused: %v", err)
	}
}
