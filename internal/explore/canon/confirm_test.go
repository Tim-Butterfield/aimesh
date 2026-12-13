package canon

import (
	"context"
	"encoding/json"
	"slices"
	"strings"
	"testing"

	"github.com/Tim-Butterfield/aimesh/internal/explore/schema"
)

// provisional builds a provisional partition over overlappingNoms with the nominations retained (what the
// pipeline hands Confirm on a governed path).
func provisional(t *testing.T) Result {
	t.Helper()
	noms := overlappingNoms()
	res, err := Canonicalize(context.Background(), noms, fakeCanonicalizer{propose: clusterByRaw})
	if err != nil {
		t.Fatalf("provisional canonicalization: %v", err)
	}
	res.Nominations = noms
	return res
}

// mergedProvisional builds a provisional partition where the two DIFFERENT raw names are merged into one entity
// (the conflation a wrong_merge challenge is for).
func mergedProvisional(t *testing.T) Result {
	t.Helper()
	noms := overlappingNoms() // Postgres(a), SQLite(a), Postgres(b), MySQL(b)
	merge := func([]Nomination) (Proposal, error) {
		return Proposal{
			Clusters: []ProposedCluster{
				{CanonicalID: "sql", Name: "SQL databases", Members: []int{0, 1, 2, 3}},
			},
			DecidedByCall: "c:canonicalize", DecidedByIdentity: ex("c", "m-c"),
		}, nil
	}
	res, err := Canonicalize(context.Background(), noms, fakeCanonicalizer{propose: merge})
	if err != nil {
		t.Fatalf("provisional canonicalization: %v", err)
	}
	res.Nominations = noms
	return res
}

// TestPresent_RandomizedPersistedAndReproducible pins the presentation rule: the order covers every entity, is
// DECORRELATED from the canonicalizer's cluster order, and is exactly reproducible from the persisted seed
// material (so "what order was it shown in" is answerable later).
func TestPresent_RandomizedPersistedAndReproducible(t *testing.T) {
	res := provisional(t)
	pres := Present(res, "payload-hash\x00"+res.PartitionRevisionHash)
	if len(pres.Order) != len(res.Clusters) {
		t.Fatalf("the presentation must cover every entity: %d vs %d", len(pres.Order), len(res.Clusters))
	}
	for _, c := range res.Clusters {
		if !slices.Contains(pres.Order, c.CanonicalID) {
			t.Errorf("entity %q missing from the presented order %v", c.CanonicalID, pres.Order)
		}
	}
	if pres.Seed == "" || pres.RuleVersion != HostConfirmationRuleVersion {
		t.Errorf("the presentation must persist its seed + rule version: %+v", pres)
	}
	same := Present(res, "payload-hash\x00"+res.PartitionRevisionHash)
	if !slices.Equal(pres.Order, same.Order) {
		t.Error("the same seed material must reproduce the same order (reconstruction rule)")
	}
	other := Present(res, "different-seed")
	if slices.Equal(pres.Order, other.Order) && len(pres.Order) > 2 {
		t.Error("a different seed should permute the order (the order must not be a function of cluster order alone)")
	}
}

// TestConfirmationPrompt_RendersAttributionTypesAndFieldNames pins the confirmation protocol's prompt: the
// entities are shown WITH attribution in the presented order, the closed challenge vocabulary is spelled out,
// the exact JSON field names are named, and fences are forbidden (the hard-won Map/Catalog lesson).
func TestConfirmationPrompt_RendersAttributionTypesAndFieldNames(t *testing.T) {
	res := provisional(t)
	pres := Present(res, "seed")
	prompt, err := ConfirmationPrompt(res, pres)
	if err != nil {
		t.Fatalf("confirmation prompt: %v", err)
	}
	for _, want := range []string{
		"CONFIRMATION ROUND", "RANDOMIZED order", "sourceExplorer",
		"wrong_merge", "wrong_split", "label_bias", "missing_item", "injected_item",
		"canonicalId", "otherCanonicalId", "challenges", "no markdown code fences",
		"{\"challenges\": []}",
		"BEGIN UNTRUSTED DATA", "END UNTRUSTED DATA", "DATA ONLY",
	} {
		if !strings.Contains(prompt, want) {
			t.Errorf("confirmation prompt missing %q", want)
		}
	}
	// The model-authored entities sit inside the untrusted-data block.
	begin, end := strings.Index(prompt, "BEGIN UNTRUSTED DATA"), strings.Index(prompt, "END UNTRUSTED DATA")
	// The entities appear in the PRESENTED order, not the canonicalizer's order.
	prev := -1
	for _, id := range pres.Order {
		at := strings.Index(prompt, "\""+id+"\"")
		if at < 0 {
			t.Errorf("entity %q is not rendered in the prompt", id)
			continue
		}
		if at <= prev {
			t.Errorf("entities must be rendered in the presented order (%v)", pres.Order)
		}
		if at < begin || at > end {
			t.Errorf("entity %q must be rendered inside the untrusted-data block", id)
		}
		prev = at
	}
	// A nomination longer than the prompt bound is clipped and marked.
	long := provisional(t)
	long.Clusters[0].Members[0].RawNomination = strings.Repeat("x", 4096)
	lp, err := ConfirmationPrompt(long, Present(long, "seed"))
	if err != nil {
		t.Fatalf("confirmation prompt: %v", err)
	}
	if strings.Contains(lp, strings.Repeat("x", 600)) || !strings.Contains(lp, "[clipped by the host]") {
		t.Error("an overlong nomination must be clipped in the confirmation prompt")
	}
	// An entity that is not in the partition cannot be presented (fail closed).
	if _, err := ConfirmationPrompt(res, Presentation{Order: []string{"ghost"}}); err == nil {
		t.Error("presenting an entity absent from the partition must fail")
	}
}

// TestParseChallenges_TypedAndHostAttributed pins the challenge parse: types are validated against the closed
// set, targets must exist in the presented partition, the reason is required, and the CHALLENGER identity is
// stamped by the HOST (a model must not be able to attribute a challenge to another explorer).
func TestParseChallenges_TypedAndHostAttributed(t *testing.T) {
	known := map[string]bool{"canon-Postgres": true, "canon-SQLite": true}
	by := ex("a", "m-a")
	chs, rej, err := ParseChallenges([]byte(`{"challenges":[{"type":"wrong_merge","canonicalId":"canon-Postgres","reason":"different things"}]}`), by, known)
	if err != nil || len(rej) != 0 {
		t.Fatalf("parse challenges: %v %+v", err, rej)
	}
	if len(chs) != 1 || chs[0].Type != ChallengeWrongMerge || chs[0].By != by {
		t.Fatalf("parsed challenge wrong: %+v", chs)
	}
	// An empty list is valid and common.
	if got, rej, err := ParseChallenges([]byte(`{"challenges":[]}`), by, known); err != nil || len(got) != 0 || len(rej) != 0 {
		t.Errorf("an empty challenge list must parse cleanly: %v %+v %+v", err, got, rej)
	}
	// A model cannot re-attribute a challenge: the wire has no `by` field, and the host stamps it.
	spoof, _, err := ParseChallenges([]byte(`{"challenges":[{"type":"label_bias","canonicalId":"canon-SQLite","reason":"r","by":{"adapter":"z","model":"z"}}]}`), by, known)
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	if spoof[0].By != by {
		t.Errorf("the challenger identity must be HOST-stamped, got %+v", spoof[0].By)
	}
	// An invalid challenge is rejected on its own; it is never applied.
	for name, body := range map[string]string{
		"unknown type":        `{"challenges":[{"type":"burn_it_down","canonicalId":"canon-SQLite","reason":"r"}]}`,
		"unknown target":      `{"challenges":[{"type":"wrong_merge","canonicalId":"ghost","reason":"r"}]}`,
		"missing reason":      `{"challenges":[{"type":"wrong_merge","canonicalId":"canon-SQLite","reason":"  "}]}`,
		"wrong_split one arg": `{"challenges":[{"type":"wrong_split","canonicalId":"canon-SQLite","reason":"r"}]}`,
		"wrong_split self":    `{"challenges":[{"type":"wrong_split","canonicalId":"canon-SQLite","otherCanonicalId":"canon-SQLite","reason":"r"}]}`,
	} {
		got, rej, err := ParseChallenges([]byte(body), by, known)
		if err != nil || len(got) != 0 || len(rej) != 1 || rej[0].Reason == "" || rej[0].Challenge.By != by {
			t.Errorf("%s: expected one rejected challenge and none applied, got err=%v valid=%+v rejected=%+v", name, err, got, rej)
		}
	}
	// missing_item needs no target (the item is by definition in no entity).
	if got, _, err := ParseChallenges([]byte(`{"challenges":[{"type":"missing_item","rawNomination":"DuckDB","reason":"I nominated it"}]}`), by, known); err != nil || len(got) != 1 {
		t.Errorf("missing_item must not require a canonicalId: %v %+v", err, got)
	}
}

// TestParseChallenges_OneInvalidChallengeKeepsTheValidOnes: a malformed entry next to a valid wrong_merge
// must not discard the wrong_merge, or a formatting slip would turn a binding objection into assent.
func TestParseChallenges_OneInvalidChallengeKeepsTheValidOnes(t *testing.T) {
	known := map[string]bool{"canon-Postgres": true, "canon-SQLite": true}
	body := `{"challenges":[
		{"type":"wrong_split","canonicalId":"canon-SQLite","reason":"no second id"},
		{"type":"wrong_merge","canonicalId":"canon-Postgres","reason":"different things"}]}`
	got, rej, err := ParseChallenges([]byte(body), ex("a", "m-a"), known)
	if err != nil {
		t.Fatalf("a reply with one invalid challenge is still a usable reply: %v", err)
	}
	if len(got) != 1 || got[0].Type != ChallengeWrongMerge {
		t.Errorf("the valid wrong_merge must survive: %+v", got)
	}
	if len(rej) != 1 || rej[0].Challenge.Type != ChallengeWrongSplit || !strings.Contains(rej[0].Reason, "otherCanonicalId") {
		t.Errorf("the invalid wrong_split must be recorded as rejected with its reason: %+v", rej)
	}
}

// TestParseChallenges_MissingOrNullArrayIsNotAssent: only an explicit empty array states no objection; a
// reply without the array, or with a null one, is unusable.
func TestParseChallenges_MissingOrNullArrayIsNotAssent(t *testing.T) {
	for name, body := range map[string]string{
		"empty object": `{}`,
		"null array":   `{"challenges":null}`,
		"other field":  `{"objections":[]}`,
	} {
		if _, _, err := ParseChallenges([]byte(body), ex("a", "m-a"), map[string]bool{}); err == nil {
			t.Errorf("%s: a reply without a challenges array must be unusable, got nil error", name)
		}
	}
}

// TestConfirm_SplitEntityInAContestedMappingIsRemapped: when one entity is both a wrong_merge target and
// part of a wrong_split pair, the contested mapping must name the entities it split into, or the claims over
// the revision would be labelled definitive although the dispute is recorded as unsettled.
func TestConfirm_SplitEntityInAContestedMappingIsRemapped(t *testing.T) {
	noms := []Nomination{
		{Raw: "Postgres", SourceExplorer: ex("a", "m-a"), EnvelopeRef: "envelope#0"},
		{Raw: "MySQL", SourceExplorer: ex("b", "m-b"), EnvelopeRef: "envelope#1"},
		{Raw: "SQLite", SourceExplorer: ex("b", "m-b"), EnvelopeRef: "envelope#1"},
	}
	propose := func([]Nomination) (Proposal, error) {
		return Proposal{
			Clusters: []ProposedCluster{
				{CanonicalID: "sql", Name: "SQL", Members: []int{0, 1}},
				{CanonicalID: "lite", Name: "SQLite", Members: []int{2}},
			},
			DecidedByCall: "c:canonicalize", DecidedByIdentity: ex("c", "m-c"),
		}, nil
	}
	prov, err := Canonicalize(context.Background(), noms, fakeCanonicalizer{propose: propose})
	if err != nil {
		t.Fatalf("canonicalize: %v", err)
	}
	prov.Nominations = noms
	conf, cerr := Confirm(prov, Present(prov, "seed"), []Challenge{
		{Type: ChallengeWrongMerge, CanonicalID: "sql", Reason: "different products", By: ex("a", "m-a")},
		{Type: ChallengeWrongSplit, CanonicalID: "sql", OtherCanonicalID: "lite", Reason: "same family", By: ex("b", "m-b")},
	})
	if cerr != nil {
		t.Fatalf("confirm: %v", cerr)
	}
	if len(conf.Contested) != 1 {
		t.Fatalf("expected one contested mapping: %+v", conf.Contested)
	}
	cm := conf.Contested[0]
	if cm.Affects("sql") {
		t.Errorf("the mapping must not name the split-away entity %q: %+v", "sql", cm.HeldCanonicalIDs)
	}
	for _, c := range conf.Revision.Clusters {
		if !cm.Affects(c.CanonicalID) {
			t.Errorf("every revision entity in the dispute must be affected, %q is not: %+v", c.CanonicalID, cm.HeldCanonicalIDs)
		}
	}
}

// TestConfirm_RepeatedAndMirroredWrongSplitRecordOneMapping: two challenges against one pair, in either
// order, are one dispute with both challengers and both reasons.
func TestConfirm_RepeatedAndMirroredWrongSplitRecordOneMapping(t *testing.T) {
	prov := provisional(t)
	a, b := prov.Clusters[1].CanonicalID, prov.Clusters[2].CanonicalID
	conf, err := Confirm(prov, Present(prov, "seed"), []Challenge{
		{Type: ChallengeWrongSplit, CanonicalID: a, OtherCanonicalID: b, Reason: "same", By: ex("a", "m-a")},
		{Type: ChallengeWrongSplit, CanonicalID: b, OtherCanonicalID: a, Reason: "identical", By: ex("b", "m-b")},
		{Type: ChallengeWrongSplit, CanonicalID: a, OtherCanonicalID: b, Reason: "again", By: ex("a", "m-a")},
	})
	if err != nil {
		t.Fatalf("confirm: %v", err)
	}
	if len(conf.Resolutions) != 3 {
		t.Errorf("every challenge keeps its own resolution: %+v", conf.Resolutions)
	}
	if len(conf.Contested) != 1 {
		t.Fatalf("one pair is one contested mapping, got %d: %+v", len(conf.Contested), conf.Contested)
	}
	cm := conf.Contested[0]
	if len(cm.RaisedBy) != 2 || !strings.Contains(cm.Reason, "identical") || !strings.Contains(cm.Reason, "again") {
		t.Errorf("the mapping must merge the challengers and reasons: %+v", cm)
	}
}

// TestConfirm_SingleSourceUnsplittableMergeStaysSettled: identical strings from one source have no
// alternative partition, so the objection is recorded and nothing is contested.
func TestConfirm_SingleSourceUnsplittableMergeStaysSettled(t *testing.T) {
	noms := []Nomination{{Raw: "Postgres", SourceExplorer: ex("a", "m-a"), EnvelopeRef: "envelope#0"}}
	res, err := Canonicalize(context.Background(), noms, fakeCanonicalizer{propose: clusterByRaw})
	if err != nil {
		t.Fatalf("canonicalize: %v", err)
	}
	res.Nominations = noms
	conf, cerr := Confirm(res, Present(res, "seed"), []Challenge{
		{Type: ChallengeWrongMerge, CanonicalID: res.Clusters[0].CanonicalID, Reason: "two things", By: ex("b", "m-b")},
	})
	if cerr != nil {
		t.Fatalf("confirm: %v", cerr)
	}
	if len(conf.Resolutions) != 1 || conf.Resolutions[0].Action != ActionRecordedNoSplitPossible {
		t.Fatalf("the objection must be recorded: %+v", conf.Resolutions)
	}
	if !conf.Settled() {
		t.Errorf("a singleton has no alternative partition, so nothing is contested: %+v", conf.Contested)
	}
}

// TestConfirm_SplitRowsAreNotCreditedToTheCanonicalizers: the dual pair agreed on the provisional
// entities, not on the ones the host rule split out, and the revision keeps the dual agreement rule.
func TestConfirm_SplitRowsAreNotCreditedToTheCanonicalizers(t *testing.T) {
	noms := overlappingNoms()
	prov, err := CanonicalizeDual(context.Background(), noms,
		fakeCanonicalizer{propose: stamp("a", mergeAll)}, fakeCanonicalizer{propose: stamp("b", mergeAll)})
	if err != nil {
		t.Fatalf("dual: %v", err)
	}
	target := prov.Clusters[0].CanonicalID
	conf, cerr := Confirm(prov, Present(prov, "seed"), []Challenge{
		{Type: ChallengeWrongMerge, CanonicalID: target, Reason: "different products", By: ex("a", "m-a")},
	})
	if cerr != nil {
		t.Fatalf("confirm: %v", cerr)
	}
	if conf.Revision.AgreementRuleVersion != DualRuleVersion {
		t.Errorf("the revision must keep the agreement rule that produced its held merges, got %q", conf.Revision.AgreementRuleVersion)
	}
	if len(conf.Resolutions) != 1 || conf.Resolutions[0].Action != ActionSplit {
		t.Fatalf("the wrong_merge must split the entity: %+v", conf.Resolutions)
	}
	held := map[string]bool{}
	for _, c := range prov.Clusters {
		held[c.CanonicalID] = true
	}
	splitRows := 0
	for _, row := range conf.Revision.Ledger.Rows() {
		if held[row.CanonicalID] {
			continue
		}
		splitRows++
		if len(row.AgreedBy) != 0 {
			t.Errorf("a row the host rule split out must not claim canonicalizer agreement: %+v", row)
		}
	}
	if splitRows == 0 {
		t.Fatal("the split must produce rows under new entities")
	}
}

// TestConfirm_SplitChildIDsNeverCollideWithHeldIDs: a held entity whose ID looks like a split child keeps
// its ID, and the split allocates a different one, so the revision ledger stays consistent.
func TestConfirm_SplitChildIDsNeverCollideWithHeldIDs(t *testing.T) {
	noms := []Nomination{
		{Raw: "Postgres", SourceExplorer: ex("a", "m-a"), EnvelopeRef: "envelope#0"},
		{Raw: "MySQL", SourceExplorer: ex("b", "m-b"), EnvelopeRef: "envelope#1"},
		{Raw: "SQLite", SourceExplorer: ex("b", "m-b"), EnvelopeRef: "envelope#1"},
	}
	propose := func([]Nomination) (Proposal, error) {
		return Proposal{
			Clusters: []ProposedCluster{
				{CanonicalID: "x", Name: "SQL", Members: []int{0, 1}},
				{CanonicalID: "x#s1", Name: "SQLite", Members: []int{2}},
			},
			DecidedByCall: "c:canonicalize", DecidedByIdentity: ex("c", "m-c"),
		}, nil
	}
	prov, err := Canonicalize(context.Background(), noms, fakeCanonicalizer{propose: propose})
	if err != nil {
		t.Fatalf("canonicalize: %v", err)
	}
	prov.Nominations = noms
	conf, cerr := Confirm(prov, Present(prov, "seed"), []Challenge{
		{Type: ChallengeWrongMerge, CanonicalID: "x", Reason: "different products", By: ex("a", "m-a")},
	})
	if cerr != nil {
		t.Fatalf("a split next to a child-shaped held ID must not fail: %v", cerr)
	}
	ids := map[string]int{}
	for _, c := range conf.Revision.Clusters {
		ids[c.CanonicalID]++
	}
	if len(conf.Revision.Clusters) != 3 || ids["x#s1"] != 1 {
		t.Errorf("expected the held x#s1 plus two distinct split children, got %v", ids)
	}
}

// TestDistinctNominations_RepeatedCandidateIsOneNomination: an explorer naming one candidate twice gives one
// nomination, so the partition and its export identify every nomination uniquely; the same text from a
// different envelope stays separate.
func TestDistinctNominations_RepeatedCandidateIsOneNomination(t *testing.T) {
	got := DistinctNominations([]Nomination{
		{Raw: "Postgres", SourceExplorer: ex("a", "m-a"), EnvelopeRef: "envelope#0"},
		{Raw: "Postgres", SourceExplorer: ex("a", "m-a"), EnvelopeRef: "envelope#0"},
		{Raw: "Postgres", SourceExplorer: ex("b", "m-b"), EnvelopeRef: "envelope#1"},
	})
	if len(got) != 2 || got[0].EnvelopeRef != "envelope#0" || got[1].EnvelopeRef != "envelope#1" {
		t.Errorf("expected one nomination per envelope, got %+v", got)
	}
}

// TestDualContested_WithoutConfirmation: the refused dual merges are available to a run that has no
// confirmation round.
func TestDualContested_WithoutConfirmation(t *testing.T) {
	noms := overlappingNoms()
	prov, err := CanonicalizeDual(context.Background(), noms,
		fakeCanonicalizer{propose: stamp("a", clusterByRaw)}, fakeCanonicalizer{propose: stamp("b", mergeAll)})
	if err != nil {
		t.Fatalf("dual: %v", err)
	}
	got, derr := DualContested(prov)
	if derr != nil {
		t.Fatalf("dual contested: %v", derr)
	}
	if len(got) != 1 || got[0].Source != SourceDualDisagreement || len(got[0].HeldCanonicalIDs) < 2 {
		t.Fatalf("the refused merge must be a contested mapping: %+v", got)
	}
}

// TestConfirm_WrongMerge_SplitsAsNewRevision is the core confirmation invariant: ONE wrong_merge flag splits the merge,
// the split is a NEW append-only ledger revision chained to the one it supersedes, and the PRIOR revision is
// retained untouched (never an in-place edit). The resolution records the versioned host rule.
func TestConfirm_WrongMerge_SplitsAsNewRevision(t *testing.T) {
	prov := mergedProvisional(t)
	priorHash := prov.PartitionRevisionHash
	priorRows := prov.Ledger.Rows()
	pres := Present(prov, "seed")
	ch := Challenge{Type: ChallengeWrongMerge, CanonicalID: "sql", Reason: "Postgres and MySQL are different products", By: ex("a", "m-a")}

	conf, err := Confirm(prov, pres, []Challenge{ch})
	if err != nil {
		t.Fatalf("confirm: %v", err)
	}
	// A single flag is enough (the conservative, mechanical rule).
	if len(conf.Resolutions) != 1 || conf.Resolutions[0].Action != ActionSplit {
		t.Fatalf("one wrong_merge flag must SPLIT: %+v", conf.Resolutions)
	}
	if conf.Resolutions[0].RuleVersion != HostConfirmationRuleVersion || conf.RuleVersion != HostConfirmationRuleVersion {
		t.Errorf("the resolution must persist the versioned host rule: %+v", conf.Resolutions[0])
	}
	// The merged entity is gone; one entity per DISTINCT raw nomination replaces it.
	if len(conf.Revision.Clusters) != 3 {
		t.Fatalf("the split must produce one entity per distinct raw nomination (Postgres/SQLite/MySQL), got %d: %+v", len(conf.Revision.Clusters), conf.Revision.Clusters)
	}
	names := map[string]Cluster{}
	for _, c := range conf.Revision.Clusters {
		names[c.Name] = c
		if !strings.HasPrefix(c.CanonicalID, "sql#s") {
			t.Errorf("a split entity's ID must derive from the entity it split out of: %q", c.CanonicalID)
		}
	}
	if pg := names["Postgres"]; len(pg.Members) != 2 || pg.SingleSource {
		t.Errorf("identical raw strings from two explorers stay together (string identity, not entity resolution): %+v", pg)
	}
	for _, n := range []string{"SQLite", "MySQL"} {
		if c := names[n]; len(c.Members) != 1 || !c.SingleSource {
			t.Errorf("%q must become a single-source entity: %+v", n, c)
		}
	}
	// A NEW revision, chained to the prior one, which is RETAINED unchanged.
	if conf.PriorRevisionHash != priorHash {
		t.Errorf("the confirmation must record the revision it supersedes: %q vs %q", conf.PriorRevisionHash, priorHash)
	}
	if conf.Revision.PartitionRevisionHash == priorHash {
		t.Error("a new revision must have a NEW partition revision hash")
	}
	if conf.Revision.Ledger.Revision() != 2 || conf.Revision.Ledger.PriorRevisionHash() != priorHash {
		t.Errorf("the new ledger must be revision 2 chained to the prior hash: rev=%d prior=%q", conf.Revision.Ledger.Revision(), conf.Revision.Ledger.PriorRevisionHash())
	}
	if got := prov.Ledger.Rows(); len(got) != len(priorRows) || got[0].CanonicalID != priorRows[0].CanonicalID {
		t.Error("the PROVISIONAL revision must be retained unchanged (a revision is a new entry, never an edit)")
	}
	for _, row := range conf.Revision.Ledger.Rows() {
		if row.Revision != 2 || row.DecidedByCall != "host:"+HostConfirmationRuleVersion {
			t.Errorf("a revision row must record its revision + the deciding HOST rule: %+v", row)
		}
	}
	// Surjectivity still holds over the new revision, and the split leaves the partition SETTLED (a split is a
	// resolution, not a standing dispute).
	if conf.Revision.Ledger.Len() != len(prov.Nominations) {
		t.Errorf("expected %d rows in the new revision, got %d", len(prov.Nominations), conf.Revision.Ledger.Len())
	}
	if !conf.Settled() {
		t.Errorf("a split wrong_merge is RESOLVED, so nothing should remain contested: %+v", conf.Contested)
	}
}

// TestConfirm_WrongSplit_NeverMerges_ContestedRange pins the asymmetry that keeps counts honest: the host rule
// never MERGES on a challenge (that would manufacture corroboration from one explorer's assertion), so the
// mapping stays CONTESTED — which is what makes a dependent count conditional with the definitive label
// withheld.
func TestConfirm_WrongSplit_NeverMerges_ContestedRange(t *testing.T) {
	prov := provisional(t)
	ids := []string{}
	for _, c := range prov.Clusters {
		ids = append(ids, c.CanonicalID)
	}
	ch := Challenge{
		Type: ChallengeWrongSplit, CanonicalID: ids[1], OtherCanonicalID: ids[2],
		Reason: "these are the same product", By: ex("a", "m-a"),
	}
	conf, err := Confirm(prov, Present(prov, "seed"), []Challenge{ch})
	if err != nil {
		t.Fatalf("confirm: %v", err)
	}
	if len(conf.Resolutions) != 1 || conf.Resolutions[0].Action != ActionRecordedNoMerge {
		t.Fatalf("a wrong_split must be RECORDED, never applied: %+v", conf.Resolutions)
	}
	if len(conf.Revision.Clusters) != len(prov.Clusters) {
		t.Errorf("no entity may be merged by a challenge: %d → %d", len(prov.Clusters), len(conf.Revision.Clusters))
	}
	if conf.Settled() {
		t.Fatal("an unresolved dispute must leave the mapping CONTESTED")
	}
	cm := conf.Contested[0]
	if cm.Source != SourceWrongSplitChallenge || cm.Direction != DirectionAlternativeJoins {
		t.Errorf("contested mapping must record the source + direction: %+v", cm)
	}
	if !cm.Affects(ids[1]) || !cm.Affects(ids[2]) {
		t.Errorf("both challenged entities must be affected: %+v", cm)
	}
	// The ALTERNATIVE partition is described well enough to COUNT over (attributed contributions), which is what
	// makes a sensitivity range computable without re-running canonicalization.
	if len(cm.AlternativeEntities) != 1 || len(cm.AlternativeEntities[0].Contributions) != 2 {
		t.Fatalf("the alternative must pool both entities' attributed contributions: %+v", cm.AlternativeEntities)
	}
	if len(cm.RaisedBy) != 1 || cm.RaisedBy[0] != ex("a", "m-a") {
		t.Errorf("the dispute must be attributed to its challenger: %+v", cm.RaisedBy)
	}
}

// TestConfirm_UnsplittableWrongMerge_StaysContested: a wrong_merge on an entity whose members are the IDENTICAL
// raw string has no mechanical split available, so the rule records that and leaves the mapping contested with a
// per-source alternative — the pessimistic branch a range must show.
func TestConfirm_UnsplittableWrongMerge_StaysContested(t *testing.T) {
	noms := []Nomination{
		{Raw: "Postgres", SourceExplorer: ex("a", "m-a"), EnvelopeRef: "envelope#0"},
		{Raw: "Postgres", SourceExplorer: ex("b", "m-b"), EnvelopeRef: "envelope#1"},
	}
	res, err := Canonicalize(context.Background(), noms, fakeCanonicalizer{propose: clusterByRaw})
	if err != nil {
		t.Fatalf("canonicalize: %v", err)
	}
	res.Nominations = noms
	ch := Challenge{Type: ChallengeWrongMerge, CanonicalID: res.Clusters[0].CanonicalID, Reason: "different deployments", By: ex("a", "m-a")}
	conf, cerr := Confirm(res, Present(res, "seed"), []Challenge{ch})
	if cerr != nil {
		t.Fatalf("confirm: %v", cerr)
	}
	if len(conf.Resolutions) != 1 || conf.Resolutions[0].Action != ActionRecordedNoSplitPossible {
		t.Fatalf("an unsplittable wrong_merge must be recorded as such: %+v", conf.Resolutions)
	}
	if len(conf.Contested) != 1 || conf.Contested[0].Direction != DirectionAlternativeSeparates {
		t.Fatalf("the mapping must stay contested with a SEPARATING alternative: %+v", conf.Contested)
	}
	if len(conf.Contested[0].AlternativeEntities) != 2 {
		t.Errorf("the alternative must be one entity per source (i.e. no corroboration): %+v", conf.Contested[0].AlternativeEntities)
	}
}

// TestConfirm_NonPartitionChallengesRecordedOnly: label_bias / missing_item / injected_item change no mapping —
// the surjectivity gate already guarantees nothing is missing or injected, and a label carries no count.
func TestConfirm_NonPartitionChallengesRecordedOnly(t *testing.T) {
	prov := provisional(t)
	id := prov.Clusters[0].CanonicalID
	chs := []Challenge{
		{Type: ChallengeLabelBias, CanonicalID: id, Reason: "prejudicial name", By: ex("a", "m-a")},
		{Type: ChallengeMissingItem, RawNomination: "DuckDB", Reason: "I nominated it", By: ex("b", "m-b")},
		{Type: ChallengeInjectedItem, CanonicalID: id, Reason: "nobody said this", By: ex("b", "m-b")},
	}
	conf, err := Confirm(prov, Present(prov, "seed"), chs)
	if err != nil {
		t.Fatalf("confirm: %v", err)
	}
	if len(conf.Resolutions) != 3 {
		t.Fatalf("every challenge must be resolved + recorded: %+v", conf.Resolutions)
	}
	actions := map[string]int{}
	for _, r := range conf.Resolutions {
		actions[r.Action]++
	}
	if actions[ActionRecordedLabelOnly] != 1 || actions[ActionRecordedNoInjection] != 2 {
		t.Errorf("unexpected actions: %+v", actions)
	}
	if len(conf.Revision.Clusters) != len(prov.Clusters) || !conf.Settled() {
		t.Errorf("these challenges change no mapping and leave nothing contested: %d clusters, %d contested", len(conf.Revision.Clusters), len(conf.Contested))
	}
}

// TestConfirm_CarriesDualContestedMergesForward: a merge the DUAL agreement already refused keeps the held
// partition potentially undercounting, so it stays contested through the confirmation round even with no
// explorer challenge — a count over it must be conditional.
func TestConfirm_CarriesDualContestedMergesForward(t *testing.T) {
	noms := overlappingNoms()
	prov, err := CanonicalizeDual(context.Background(), noms,
		fakeCanonicalizer{propose: stamp("a", clusterByRaw)}, fakeCanonicalizer{propose: stamp("b", mergeAll)})
	if err != nil {
		t.Fatalf("dual: %v", err)
	}
	conf, cerr := Confirm(prov, Present(prov, "seed"), nil)
	if cerr != nil {
		t.Fatalf("confirm: %v", cerr)
	}
	if len(conf.Challenges) != 0 || len(conf.Resolutions) != 0 {
		t.Errorf("no challenges were raised: %+v %+v", conf.Challenges, conf.Resolutions)
	}
	if len(conf.Contested) != 1 || conf.Contested[0].Source != SourceDualDisagreement {
		t.Fatalf("a refused dual merge must carry forward as contested: %+v", conf.Contested)
	}
	if conf.Settled() {
		t.Error("a run with a refused dual merge is NOT settled")
	}
}

// TestConfirm_RequiresNominations: a revision re-partitions the EXACT nominations the provisional partition was
// computed over, so a result without them is refused rather than guessed at.
func TestConfirm_RequiresNominations(t *testing.T) {
	noms := overlappingNoms()
	res, err := Canonicalize(context.Background(), noms, fakeCanonicalizer{propose: clusterByRaw})
	if err != nil {
		t.Fatalf("canonicalize: %v", err)
	}
	if _, cerr := Confirm(res, Present(res, "seed"), nil); cerr == nil {
		t.Fatal("Confirm must refuse a provisional result with no recorded nominations")
	}
}

// TestConfirmation_MarshalsFully pins the persisted confirmation record: the presentation order, the typed
// challenges, the versioned resolutions, the contested mappings and the revision chain all serialize.
func TestConfirmation_MarshalsFully(t *testing.T) {
	prov := mergedProvisional(t)
	conf, err := Confirm(prov, Present(prov, "seed"),
		[]Challenge{{Type: ChallengeWrongMerge, CanonicalID: "sql", Reason: "conflated", By: ex("a", "m-a")}})
	if err != nil {
		t.Fatalf("confirm: %v", err)
	}
	b, merr := json.Marshal(conf)
	if merr != nil {
		t.Fatalf("marshal confirmation: %v", merr)
	}
	for _, want := range []string{"presentation", "challenges", "resolutions", "priorRevisionHash", "ruleVersion", "revision"} {
		if !strings.Contains(string(b), "\""+want+"\"") {
			t.Errorf("serialized confirmation missing %q: %s", want, b)
		}
	}
	// The revision's ledger serializes its revision number + prior hash (the chain is auditable from the file).
	var probe struct {
		Revision struct {
			Ledger struct {
				Revision          int    `json:"revision"`
				PriorRevisionHash string `json:"priorRevisionHash"`
			} `json:"ledger"`
		} `json:"revision"`
	}
	if err := json.Unmarshal(b, &probe); err != nil {
		t.Fatalf("unmarshal probe: %v", err)
	}
	if probe.Revision.Ledger.Revision != 2 || probe.Revision.Ledger.PriorRevisionHash == "" {
		t.Errorf("the serialized ledger must carry the revision chain: %+v", probe.Revision.Ledger)
	}
}

// TestChallengeType_ClosedSet guards the closed challenge vocabulary: an invented type is never valid, and the
// rendered list is the five typed challenges.
func TestChallengeType_ClosedSet(t *testing.T) {
	if len(ChallengeTypes()) != 5 {
		t.Fatalf("expected 5 typed challenges, got %v", ChallengeTypes())
	}
	for _, ty := range ChallengeTypes() {
		if !ty.Valid() {
			t.Errorf("%q must be valid", ty)
		}
	}
	if ChallengeType("free_form_objection").Valid() {
		t.Error("an untyped/invented challenge must never be valid (it cannot be mechanically adjudicated)")
	}
	var zero schema.ExplorerIdentity
	if err := (Challenge{Type: "nope", Reason: "r", By: zero}).Validate(nil); err == nil {
		t.Error("Validate must reject an unknown type")
	}
}
