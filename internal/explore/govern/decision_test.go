package govern

// Unit tests for the HOST-TALLIED DECISION. The end-to-end behavior is pinned in the pipeline's
// adjudicative tests; these pin the rules that are easiest to get quietly wrong in isolation — the criterion
// authorization event, the freeze's completeness, and the tally's refusal to run under an unfrozen framing.

import (
	"strings"
	"testing"

	"github.com/Tim-Butterfield/aimesh/internal/explore/canon"
	"github.com/Tim-Butterfield/aimesh/internal/explore/schema"
)

// userCriterion is a well-formed user criterion aggregated by ballot.
func userCriterion(name string) Criterion {
	return Criterion{Name: name, Origin: OriginUser, AggregationMethod: AggregationBallot}
}

// testPresentation is a 3-option presented order.
func testPresentation() canon.Presentation {
	return canon.Presentation{Order: []string{"c0", "c1", "c2"}, Seed: "seed", RuleVersion: "host-confirmation-rule@v1"}
}

// testPartition is a partition whose clusters match testPresentation.
func testPartition() canon.Result {
	return canon.Result{
		PartitionRevisionHash: "rev-1",
		Clusters: []canon.Cluster{
			{CanonicalID: "c0", Name: "Postgres"}, {CanonicalID: "c1", Name: "SQLite"}, {CanonicalID: "c2", Name: "MySQL"},
		},
	}
}

// testPanel is a frozen 3-member panel with everyone responding.
func testPanel(t *testing.T) Panel {
	t.Helper()
	p, err := Freeze([]schema.ExplorerIdentity{
		{Adapter: "a", Model: "m1"}, {Adapter: "b", Model: "m2"}, {Adapter: "c", Model: "m3"},
	}, DefaultCountingPolicy())
	if err != nil {
		t.Fatalf("freeze panel: %v", err)
	}
	return p.WithOutcome(Outcome{Dispatched: 3, Eligible: 3})
}

// TestCriterion_CollatorProposedRequiresAnAuthorizationEvent pins the rule: a criterion the COLLATOR proposed
// is only usable with an EXPLICIT PERSISTED authorization event (actor, timestamp, criterion version, scope).
// A missing one is an ERROR rather than a quiet downgrade to `explorer_proposed` — downgrading would launder
// exactly the provenance the field exists to record.
func TestCriterion_CollatorProposedRequiresAnAuthorizationEvent(t *testing.T) {
	bare := Criterion{Name: "operational cost", Origin: OriginCollatorProposedAuthorized, AggregationMethod: AggregationBallot}
	err := bare.Validate()
	if err == nil {
		t.Fatal("a collator-proposed criterion with no authorization event must be rejected")
	}
	if !strings.Contains(err.Error(), "authorization event") {
		t.Errorf("the error must name the missing authorization event: %v", err)
	}
	// An INCOMPLETE authorization is equally refused — a partial record looks like a commitment and is not one.
	partial := bare
	partial.Authorization = &Authorization{Actor: "owner"}
	if err := partial.Validate(); err == nil {
		t.Error("an incomplete authorization event must be rejected")
	}
	// A complete one is accepted.
	full := bare
	full.Authorization = &Authorization{Actor: "owner", Timestamp: "2026-07-24T00:00:00Z", CriterionVersion: "v1", Scope: "this exploration"}
	if err := full.Validate(); err != nil {
		t.Errorf("a fully-authorized criterion must be accepted: %v", err)
	}
	// An authorization event on a criterion that did NOT come from the collator is a category error.
	stray := userCriterion("latency")
	stray.Authorization = full.Authorization
	if err := stray.Validate(); err == nil {
		t.Error("an authorization event is only meaningful for a collator-proposed criterion")
	}
	// The closed vocabularies are closed.
	for _, bad := range []Criterion{
		{Name: "x", Origin: "invented", AggregationMethod: AggregationBallot},
		{Name: "x", Origin: OriginUser, AggregationMethod: "invented"},
		{Name: "", Origin: OriginUser, AggregationMethod: AggregationBallot},
	} {
		if err := bad.Validate(); err == nil {
			t.Errorf("an ill-formed criterion must be rejected: %+v", bad)
		}
	}
}

// TestFreezeDecision_SealsEveryInputAndReadsThePanelPolicy pins the freeze: it fixes every decision input,
// it takes the quorum / tie rule / missing-response policy from the panel govern.Freeze already froze (so
// they predate the ballot by an entire fan-out), and its hash covers all of it.
func TestFreezeDecision_SealsEveryInputAndReadsThePanelPolicy(t *testing.T) {
	pan := testPanel(t)
	frozen, err := FreezeDecision(pan, testPartition(), testPresentation(),
		[]Criterion{userCriterion("latency")}, MethodPositionalBallot, 2)
	if err != nil {
		t.Fatalf("freeze decision: %v", err)
	}
	in := frozen.Inputs
	if in.Quorum != pan.Policy.Quorum || in.TieRule != pan.Policy.TieRule || in.MissingResponse != pan.Policy.MissingResponse {
		t.Errorf("the decision must READ the already-frozen counting policy, not re-author it: %+v", in)
	}
	if in.PolicyHash != pan.PolicyHash {
		t.Errorf("the decision must pin the frozen counting-policy hash: %q vs %q", in.PolicyHash, pan.PolicyHash)
	}
	if in.UniverseRevisionHash != "rev-1" || len(in.Presentation.Order) != 3 || in.ShortlistSize != 2 {
		t.Errorf("the decision must fix the universe, the presented order and the cut: %+v", in)
	}
	if frozen.InputsHash == "" || frozen.InputsHash != in.Hash() {
		t.Error("the frozen inputs must be hashed")
	}
	// The hash COVERS every input: changing any one of them changes it.
	for name, mutate := range map[string]func(*DecisionInputs){
		"criteria":      func(d *DecisionInputs) { d.Criteria = append(d.Criteria, userCriterion("cost")) },
		"shortlistSize": func(d *DecisionInputs) { d.ShortlistSize = 1 },
		"universe":      func(d *DecisionInputs) { d.UniverseRevisionHash = "rev-2" },
		"order":         func(d *DecisionInputs) { d.Presentation.Order = []string{"c2", "c1", "c0"} },
		"quorum":        func(d *DecisionInputs) { d.Quorum = 3 },
	} {
		mutated := in
		mutated.Criteria = append([]Criterion(nil), in.Criteria...)
		mutate(&mutated)
		if mutated.Hash() == frozen.InputsHash {
			t.Errorf("the inputs hash must cover %s", name)
		}
	}
	// An incomplete freeze is refused: no criteria, an empty universe, an out-of-range cut.
	for name, args := range map[string]struct {
		criteria []Criterion
		size     int
		pres     canon.Presentation
	}{
		"no criteria":      {nil, 2, testPresentation()},
		"empty universe":   {[]Criterion{userCriterion("x")}, 1, canon.Presentation{}},
		"cut out of range": {[]Criterion{userCriterion("x")}, 9, testPresentation()},
	} {
		if _, err := FreezeDecision(pan, testPartition(), args.pres, args.criteria, MethodPositionalBallot, args.size); err == nil {
			t.Errorf("an incomplete freeze (%s) must be refused", name)
		}
	}
}

// TestFreezeDecision_HashCoversOptionWording: the labels a ballot shows are canonicalizer-authored, so
// rewording an option after the freeze must change the frozen hash.
func TestFreezeDecision_HashCoversOptionWording(t *testing.T) {
	pan := testPanel(t)
	crit := []Criterion{userCriterion("latency")}
	frozen, err := FreezeDecision(pan, testPartition(), testPresentation(), crit, MethodPositionalBallot, 2)
	if err != nil {
		t.Fatalf("freeze: %v", err)
	}
	reworded := testPartition()
	reworded.Clusters[1].Name = "SQLite (the obvious choice)"
	other, err := FreezeDecision(pan, reworded, testPresentation(), crit, MethodPositionalBallot, 2)
	if err != nil {
		t.Fatalf("freeze: %v", err)
	}
	if other.Inputs.OptionsHash == frozen.Inputs.OptionsHash || other.InputsHash == frozen.InputsHash {
		t.Error("the frozen hash must commit to the option wording")
	}
	if !strings.Contains(frozen.Render(), short(frozen.Inputs.OptionsHash)) {
		t.Error("the ballot header must show the option-wording digest")
	}
	// An option the partition does not hold cannot be frozen.
	ghost := testPresentation()
	ghost.Order = append(ghost.Order, "ghost")
	if _, err := FreezeDecision(pan, testPartition(), ghost, crit, MethodPositionalBallot, 2); err == nil {
		t.Error("a presented option absent from the partition must be refused")
	}
}

// TestTally_RecordsBallotParticipation: the respondents denominator of a ballot claim is the ballot round's,
// which the caller supplies on the panel and the decision records.
func TestTally_RecordsBallotParticipation(t *testing.T) {
	pan := testPanel(t).WithOutcome(Outcome{Dispatched: 3, Eligible: 2, TechnicalAbsence: 1})
	frozen, err := FreezeDecision(pan, testPartition(), testPresentation(), []Criterion{userCriterion("latency")}, MethodPositionalBallot, 2)
	if err != nil {
		t.Fatalf("freeze: %v", err)
	}
	a := schema.ExplorerIdentity{Adapter: "a", Model: "m1"}
	b := schema.ExplorerIdentity{Adapter: "b", Model: "m2"}
	dec, err := Tally(TallyInput{
		Frozen: frozen, Partition: testPartition(), Panel: pan, BallotRoundID: "round-2",
		Ballots: []Ballot{
			{By: a, EnvelopeRef: "r2:envelope#0", Ranking: []string{"c0"}},
			{By: b, EnvelopeRef: "r2:envelope#1", Ranking: []string{"c0"}},
		},
	})
	if err != nil {
		t.Fatalf("tally: %v", err)
	}
	if dec.Participation != pan.Outcome {
		t.Errorf("the decision must record the ballot round's participation: %+v", dec.Participation)
	}
	top := dec.Entries[0]
	if top.Claim.Value != 2 || top.Claim.KOfRespondents.M != 2 || top.Claim.KOfPanel.M != 3 {
		t.Errorf("support must be counted against the ballot round's respondents: %+v", top.Claim)
	}
}

// TestBallotSensitivity_MixedMappingsKeepBothBounds: a candidate both joined by one contested mapping and
// separated by another keeps the pooled high end and the separated low end, whatever the mapping order.
func TestBallotSensitivity_MixedMappingsKeepBothBounds(t *testing.T) {
	a := schema.ExplorerIdentity{Adapter: "a", Model: "m1"}
	b := schema.ExplorerIdentity{Adapter: "b", Model: "m2"}
	c := schema.ExplorerIdentity{Adapter: "c", Model: "m3"}
	ballots := []Ballot{
		{By: a, Ranking: []string{"c0"}},
		{By: b, Ranking: []string{"c1"}},
		{By: c, Ranking: []string{"c1"}},
	}
	join := canon.ContestedMapping{HeldCanonicalIDs: []string{"c0", "c1"}, Direction: canon.DirectionAlternativeJoins, Reason: "join"}
	sep := canon.ContestedMapping{HeldCanonicalIDs: []string{"c0"}, Direction: canon.DirectionAlternativeSeparates, Reason: "separate"}
	e := DecisionEntry{CanonicalID: "c0", Support: 1}
	for name, contested := range map[string][]canon.ContestedMapping{
		"separate then join": {sep, join},
		"join then separate": {join, sep},
	} {
		s := ballotSensitivity(TallyInput{Ballots: ballots, Contested: contested}, e)
		if s == nil {
			t.Fatalf("%s: a contested candidate must carry a range", name)
		}
		if s.Low != 0 || s.High != 3 || s.HeldValue != 1 || s.Direction != DirectionMixed {
			t.Errorf("%s: want range 0..3 held 1 direction mixed, got %+v", name, s)
		}
	}
}

// TestTally_RefusesAnUnfrozenOrAlteredFraming is the structural half of "the freeze precedes the judgment":
// the tally will not run at all under inputs that were never frozen, or whose bytes no longer match the hash
// the panel voted under.
func TestTally_RefusesAnUnfrozenOrAlteredFraming(t *testing.T) {
	pan := testPanel(t)
	frozen, err := FreezeDecision(pan, testPartition(), testPresentation(), []Criterion{userCriterion("latency")}, MethodPositionalBallot, 2)
	if err != nil {
		t.Fatalf("freeze: %v", err)
	}
	if _, err := Tally(TallyInput{Panel: pan}); err == nil || !strings.Contains(err.Error(), "not frozen") {
		t.Errorf("an unfrozen decision must be refused: %v", err)
	}
	altered := frozen
	altered.Inputs.ShortlistSize = 3
	if _, err := Tally(TallyInput{Frozen: altered, Panel: pan}); err == nil || !strings.Contains(err.Error(), "do not match their hash") {
		t.Errorf("a framing altered after the freeze must be refused: %v", err)
	}
	// A ballot naming a candidate outside the frozen universe fails the tally rather than being repaired.
	stray := []Ballot{{By: schema.ExplorerIdentity{Adapter: "a", Model: "m1"}, Ranking: []string{"c0", "not-a-candidate"}}}
	if _, err := Tally(TallyInput{Frozen: frozen, Ballots: stray, Partition: testPartition(), Panel: pan}); err == nil {
		t.Error("a ballot naming a candidate outside the confirmed universe must fail the tally")
	}
}

// TestTally_PositionalScoreRanksAndLabelsHonestly pins the arithmetic and the labels: positional points from
// the rankings, approvals tallied separately, both denominators on every claim, and the honest rendering that
// a ballot is not consensus and not emergent salience.
func TestTally_PositionalScoreRanksAndLabelsHonestly(t *testing.T) {
	pan := testPanel(t)
	frozen, err := FreezeDecision(pan, testPartition(), testPresentation(), []Criterion{userCriterion("latency")}, MethodPositionalBallot, 2)
	if err != nil {
		t.Fatalf("freeze: %v", err)
	}
	a := schema.ExplorerIdentity{Adapter: "a", Model: "m1"}
	b := schema.ExplorerIdentity{Adapter: "b", Model: "m2"}
	c := schema.ExplorerIdentity{Adapter: "c", Model: "m3"}
	dec, err := Tally(TallyInput{
		Frozen: frozen, Partition: testPartition(), Panel: pan, BallotRoundID: "round-2", FormulationHash: "form",
		Ballots: []Ballot{
			// c0 first twice, c1 first once → c0 = 3+3+2 = 8, c1 = 2+2+3 = 7, c2 = 1+1+1 = 3.
			{By: a, EnvelopeRef: "r2:envelope#0", Ranking: []string{"c0", "c1", "c2"}, Approved: []string{"c0"}},
			{By: b, EnvelopeRef: "r2:envelope#1", Ranking: []string{"c0", "c1", "c2"}, Approved: []string{"c0", "c1"}},
			{By: c, EnvelopeRef: "r2:envelope#2", Ranking: []string{"c1", "c0", "c2"}, Approved: []string{"c1"}},
		},
	})
	if err != nil {
		t.Fatalf("tally: %v", err)
	}
	if len(dec.Entries) != 3 || dec.Cast != 3 || !dec.QuorumMet {
		t.Fatalf("tally shape wrong: %d entries, %d cast, quorum=%v", len(dec.Entries), dec.Cast, dec.QuorumMet)
	}
	if dec.Entries[0].CanonicalID != "c0" || dec.Entries[0].Score != 8 || dec.Entries[0].Rank != 1 {
		t.Errorf("positional tally wrong for the leader: %+v", dec.Entries[0])
	}
	if dec.Entries[1].CanonicalID != "c1" || dec.Entries[1].Score != 7 {
		t.Errorf("positional tally wrong for the runner-up: %+v", dec.Entries[1])
	}
	// Approvals are a SEPARATE question and are never folded into the score.
	if dec.Entries[0].Approvals != 2 || dec.Entries[1].Approvals != 2 {
		t.Errorf("approvals must be tallied separately: %+v / %+v", dec.Entries[0], dec.Entries[1])
	}
	// The frozen cut of 2, and the reject carried with a HOST reason.
	shortlisted, rejected := dec.Shortlisted(), dec.Rejected()
	if len(shortlisted) != 2 || len(rejected) != 1 {
		t.Fatalf("the frozen cut takes 2 of 3: %d ranked / %d rejected", len(shortlisted), len(rejected))
	}
	if rejected[0].CanonicalID != "c2" || rejected[0].Reason == "" || rejected[0].Claim != nil {
		t.Errorf("a reject carries a host reason and NO ranked claim: %+v", rejected[0])
	}
	for _, e := range shortlisted {
		if e.Claim == nil || e.Claim.Label != LabelRanked {
			t.Fatalf("a settled quorate entry is `ranked`: %+v", e.Claim)
		}
		if e.Claim.Query != BallotQuery || e.Claim.BaselineRoundID != "round-2" {
			t.Errorf("a ballot claim names the ballot query + the ballot round: %+v", e.Claim)
		}
		if e.Claim.KOfPanel.M != 3 || e.Claim.KOfRespondents.M != 3 || e.Claim.Value != 3 {
			t.Errorf("a ballot claim carries BOTH denominators over the frozen panel: %+v", e.Claim)
		}
		if len(e.Claim.ContributingSourceIDs) != 3 {
			t.Errorf("a ballot claim names the exact ballots behind it: %+v", e.Claim.ContributingSourceIDs)
		}
		r := e.Claim.Rendering()
		if !strings.Contains(r, "placed on their ballot") || !strings.Contains(r, "not consensus") {
			t.Errorf("a ballot rendering must say what it is and what it is not: %q", r)
		}
		if strings.Contains(strings.ToLower(r), "independent consensus") {
			t.Errorf("no claim may ever be rendered as independent consensus: %q", r)
		}
	}
	if !strings.Contains(dec.Rendering, "INFORMED PREFERENCE UNDER SHARED FRAMING") ||
		!strings.Contains(dec.Rendering, "NOT `emergent`") {
		t.Errorf("the decision rendering must state what a ballot is and distinguish it from emergent salience: %q", dec.Rendering)
	}
}

// TestTally_ContestedUniverseWithholdsEveryRank: a contested mapping anywhere in the candidate universe
// makes the option set conditional, so no shortlisted entry is definitively `ranked`, including the ones
// the mapping does not touch. The tally is still computed and reported as a conditional ranking that
// names the contested entities. Without a contested mapping the same ballots rank definitively.
func TestTally_ContestedUniverseWithholdsEveryRank(t *testing.T) {
	pan := testPanel(t)
	frozen, err := FreezeDecision(pan, testPartition(), testPresentation(), []Criterion{userCriterion("latency")}, MethodPositionalBallot, 2)
	if err != nil {
		t.Fatalf("freeze: %v", err)
	}
	a := schema.ExplorerIdentity{Adapter: "a", Model: "m1"}
	b := schema.ExplorerIdentity{Adapter: "b", Model: "m2"}
	c := schema.ExplorerIdentity{Adapter: "c", Model: "m3"}
	ballots := []Ballot{
		{By: a, EnvelopeRef: "r2:envelope#0", Ranking: []string{"c0", "c1", "c2"}},
		{By: b, EnvelopeRef: "r2:envelope#1", Ranking: []string{"c0", "c1", "c2"}},
		{By: c, EnvelopeRef: "r2:envelope#2", Ranking: []string{"c1", "c0", "c2"}},
	}
	// The mapping touches only c2, which falls below the cut; c0 and c1 are unaffected.
	contested := []canon.ContestedMapping{{HeldCanonicalIDs: []string{"c2"}, Direction: canon.DirectionAlternativeSeparates, Reason: "MySQL may be two options"}}

	tally := func(contested []canon.ContestedMapping) Decision {
		t.Helper()
		dec, err := Tally(TallyInput{
			Frozen: frozen, Partition: testPartition(), Panel: pan, BallotRoundID: "round-2",
			Ballots: ballots, Contested: contested,
		})
		if err != nil {
			t.Fatalf("tally: %v", err)
		}
		return dec
	}

	dec := tally(contested)
	if dec.Conditional == nil {
		t.Fatal("a contested universe must mark the decision conditional")
	}
	if got := strings.Join(dec.Conditional.ContestedCanonicalIDs, ","); got != "c2" || len(dec.Conditional.ContestedMappings) != 1 {
		t.Errorf("the condition must name the contested mapping: ids %q, %d mapping(s)", got, len(dec.Conditional.ContestedMappings))
	}
	if !strings.Contains(dec.Rendering, "CONDITIONAL RANKING") || !strings.Contains(dec.Rendering, "c2") {
		t.Errorf("the decision rendering must state the ranking is conditional and name the contested entity: %q", dec.Rendering)
	}
	shortlisted := dec.Shortlisted()
	if len(shortlisted) != 2 || shortlisted[0].CanonicalID != "c0" || shortlisted[0].Score != 8 || shortlisted[1].Score != 7 {
		t.Fatalf("the tally is still computed under a contested universe: %+v", shortlisted)
	}
	for _, e := range shortlisted {
		if e.Claim.Label.Definitive() || e.Claim.Label != LabelWithheldConditionalRanking {
			t.Errorf("%s: an unaffected entry of a conditional ranking must carry %q, got %q", e.CanonicalID, LabelWithheldConditionalRanking, e.Claim.Label)
		}
		if !strings.Contains(e.Claim.Rendering(), "CONDITIONAL RANKING") {
			t.Errorf("%s: the claim rendering must say the ranking is conditional: %q", e.CanonicalID, e.Claim.Rendering())
		}
	}

	// A shortlisted entry the mapping does affect keeps its sensitivity range and contested label.
	affecting := []canon.ContestedMapping{{HeldCanonicalIDs: []string{"c0", "c2"}, Direction: canon.DirectionAlternativeJoins, Reason: "join"}}
	for _, e := range tally(affecting).Shortlisted() {
		want := LabelWithheldConditionalRanking
		if e.CanonicalID == "c0" {
			want = LabelWithheldContested
		}
		if e.Claim.Label != want {
			t.Errorf("%s: label %q, want %q", e.CanonicalID, e.Claim.Label, want)
		}
	}

	// The uncontested universe ranks definitively and carries no condition.
	plain := tally(nil)
	if plain.Conditional != nil || strings.Contains(plain.Rendering, "CONDITIONAL") {
		t.Errorf("an uncontested tally must not be conditional: %+v / %q", plain.Conditional, plain.Rendering)
	}
	for _, e := range plain.Shortlisted() {
		if e.Claim.Label != LabelRanked {
			t.Errorf("%s: an uncontested quorate entry is `ranked`, got %q", e.CanonicalID, e.Claim.Label)
		}
	}
}

// TestTally_BelowQuorumWithholdsTheRankedLabel: the FROZEN quorum is a precondition for a definitive label, so
// a panel that produced too few ballots still gets a real tally — and no `ranked` verdict.
func TestTally_BelowQuorumWithholdsTheRankedLabel(t *testing.T) {
	pan := testPanel(t)
	frozen, err := FreezeDecision(pan, testPartition(), testPresentation(), []Criterion{userCriterion("latency")}, MethodPositionalBallot, 2)
	if err != nil {
		t.Fatalf("freeze: %v", err)
	}
	dec, err := Tally(TallyInput{
		Frozen: frozen, Partition: testPartition(), Panel: pan, BallotRoundID: "round-2",
		Ballots: []Ballot{{By: schema.ExplorerIdentity{Adapter: "a", Model: "m1"}, EnvelopeRef: "r2:envelope#0", Ranking: []string{"c0", "c1"}}},
	})
	if err != nil {
		t.Fatalf("tally: %v", err)
	}
	if dec.QuorumMet {
		t.Error("one ballot cannot meet a quorum of 2")
	}
	for _, e := range dec.Shortlisted() {
		if e.Claim.Label != LabelWithheldBelowQuorum {
			t.Errorf("below the frozen quorum the definitive label is WITHHELD, got %q", e.Claim.Label)
		}
		if e.Claim.Label.Definitive() {
			t.Errorf("a withheld label is not definitive: %q", e.Claim.Label)
		}
	}
}

// TestTally_UnplacedCandidateIsNeverShortlisted: a candidate no ballot placed has no support, so the host
// never shortlists it, even when the cut would reach it; the shortlist is then shorter than the cut and
// the rendering says so and why. An approval alone is not a placement. With every candidate placed, the
// cut is filled and nothing is said.
// MUTATION: drop `&& entries[i].Support > 0` in Tally and c1 is shortlisted as `ranked`.
func TestTally_UnplacedCandidateIsNeverShortlisted(t *testing.T) {
	pan := testPanel(t)
	frozen, err := FreezeDecision(pan, testPartition(), testPresentation(), []Criterion{userCriterion("latency")}, MethodPositionalBallot, 2)
	if err != nil {
		t.Fatalf("freeze: %v", err)
	}
	a := schema.ExplorerIdentity{Adapter: "a", Model: "m1"}
	b := schema.ExplorerIdentity{Adapter: "b", Model: "m2"}
	tally := func(ballots []Ballot, contested []canon.ContestedMapping) Decision {
		t.Helper()
		dec, err := Tally(TallyInput{Frozen: frozen, Partition: testPartition(), Panel: pan, BallotRoundID: "round-2", Ballots: ballots, Contested: contested})
		if err != nil {
			t.Fatalf("tally: %v", err)
		}
		return dec
	}
	// Only c0 is placed; c1 is approved but never ranked, c2 is ignored.
	onlyC0 := []Ballot{
		{By: a, EnvelopeRef: "r2:envelope#0", Ranking: []string{"c0"}, Approved: []string{"c1"}},
		{By: b, EnvelopeRef: "r2:envelope#1", Ranking: []string{"c0"}},
	}
	dec := tally(onlyC0, nil)
	if dec.RuleVersion != "host-ballot-tally@v2" {
		t.Errorf("rule version = %q, want host-ballot-tally@v2", dec.RuleVersion)
	}
	shortlisted := dec.Shortlisted()
	if len(shortlisted) != 1 || shortlisted[0].CanonicalID != "c0" || shortlisted[0].Claim.Label != LabelRanked {
		t.Fatalf("only the placed candidate may be shortlisted, got %+v", shortlisted)
	}
	if dec.TieOutcome != "" {
		t.Errorf("unplaced candidates are not a tie at the cut: %q", dec.TieOutcome)
	}
	for _, e := range dec.Rejected() {
		if e.Claim != nil || !strings.Contains(e.Reason, "never shortlisted") {
			t.Errorf("%s: an unplaced reject carries no claim and says why it is out: %+v", e.CanonicalID, e)
		}
	}
	if !strings.Contains(dec.Rendering, "SHORTLIST SHORTER THAN THE CUT: 1 candidate(s) against a frozen shortlist size of 2") {
		t.Errorf("the rendering must state the shortlist is shorter than the cut and why: %q", dec.Rendering)
	}

	// Under a conditional ranking the unplaced candidate stays out, and the placed one keeps the
	// conditional label.
	cond := tally(onlyC0, []canon.ContestedMapping{{HeldCanonicalIDs: []string{"c2"}, Direction: canon.DirectionAlternativeSeparates, Reason: "split"}})
	if got := cond.Shortlisted(); len(got) != 1 || got[0].Claim.Label != LabelWithheldConditionalRanking {
		t.Errorf("a conditional ranking keeps unplaced candidates out and withholds `ranked`: %+v", got)
	}

	// Every ballot placing nothing (approvals only) yields an empty shortlist, stated as such.
	none := tally([]Ballot{
		{By: a, EnvelopeRef: "r2:envelope#0", Approved: []string{"c0"}},
		{By: b, EnvelopeRef: "r2:envelope#1", Approved: []string{"c1"}},
	}, nil)
	if len(none.Shortlisted()) != 0 || !strings.Contains(none.Rendering, "only 0 candidate(s) were placed") {
		t.Errorf("no placement means no shortlist, stated in the rendering: %d shortlisted, %q", len(none.Shortlisted()), none.Rendering)
	}

	// A full placement fills the cut and adds no shortfall note.
	full := tally([]Ballot{
		{By: a, EnvelopeRef: "r2:envelope#0", Ranking: []string{"c0", "c1"}},
		{By: b, EnvelopeRef: "r2:envelope#1", Ranking: []string{"c1", "c0"}},
	}, nil)
	if len(full.Shortlisted()) != 2 || strings.Contains(full.Rendering, "SHORTER THAN THE CUT") {
		t.Errorf("a filled cut has no shortfall: %d shortlisted, %q", len(full.Shortlisted()), full.Rendering)
	}
}

// TestFrozenDecision_RenderMustNotOpenWithADash pins a property that is invisible inside this package and
// expensive in the field: Render() is prepended to the ballot prompt, so its first byte is the first byte
// of the prompt. A recipe that hands the prompt to its CLI as a POSITIONAL ARGUMENT would have a leading
// `-` parsed as an option, and modelcall refuses such a prompt before spawning.
//
// No built-in recipe passes the prompt in argv today, but a recipe that does would fail every ballot
// seat on a `-----` header, so quorum could fail and every ranked row come back withheld: a full panel
// spent for no usable ranking, biased toward whichever providers read their prompt from stdin.
func TestFrozenDecision_RenderMustNotOpenWithADash(t *testing.T) {
	pan := testPanel(t)
	frozen, err := FreezeDecision(pan, testPartition(), testPresentation(),
		[]Criterion{userCriterion("latency")}, MethodPositionalBallot, 2)
	if err != nil {
		t.Fatalf("freeze: %v", err)
	}
	rendered := frozen.Render()
	if rendered == "" {
		t.Fatal("Render produced nothing")
	}
	if strings.HasPrefix(rendered, "-") {
		t.Errorf("the ballot header must not begin with '-': an argv-passing adapter parses it as an "+
			"option and casts no ballot. Got: %.80q", rendered)
	}
	// It must still be identifiable: the pipeline's adjudicative tests and the fake model both match on
	// this substring, and a voter has to see the framing it is voting under.
	if !strings.Contains(rendered, "FROZEN DECISION INPUTS") {
		t.Error("the rendered header must still name the frozen decision inputs")
	}
}
