package pipeline

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/Tim-Butterfield/aimesh/internal/calllabel"
	"github.com/Tim-Butterfield/modelcall"

	"github.com/Tim-Butterfield/aimesh/internal/explore/canon"
	"github.com/Tim-Butterfield/aimesh/internal/explore/mode"
	"github.com/Tim-Butterfield/aimesh/internal/explore/model/fake"
	"github.com/Tim-Butterfield/aimesh/internal/explore/round"
	"github.com/Tim-Butterfield/aimesh/internal/explore/schema"
)

// failBlindRound fails the blind round's call and answers every later phase normally.
type failBlindRound struct{ modelcall.Adapter }

func (f failBlindRound) Invoke(ctx context.Context, c modelcall.Call) (modelcall.Result, error) {
	if calllabel.Phase(ctx) == schema.PhaseExplore {
		return modelcall.Result{}, errors.New("blind round unavailable")
	}
	return f.Adapter.Invoke(ctx, c)
}

// TestShortlist_BallotClaimsCountBallotRoundParticipation: a seat dropped in the blind round still votes, so
// the ballot claims' respondents are the ballot round's, and support never exceeds its denominator.
func TestShortlist_BallotClaimsCountBallotRoundParticipation(t *testing.T) {
	reg, plan := panelOf(t, []fake.Scenario{fake.Valid, fake.Valid, fake.Valid}, fake.Valid)
	reg["explorer-C"] = failBlindRound{reg["explorer-C"]}
	res, err := runAdjudicative(t, reg, plan, mode.Shortlist, "", Options{}, nil)
	if err != nil {
		t.Fatalf("shortlist run: %v", err)
	}
	if got := res.Panel.Respondents(); got != 2 {
		t.Fatalf("the blind round has 2 respondents, got %d", got)
	}
	if res.Decision == nil || res.Decision.Cast != 3 {
		t.Fatalf("all three seats vote in the ballot round: %+v", res.Decision)
	}
	for _, e := range res.Decision.Shortlisted() {
		c := e.Claim
		if c.KOfRespondents.M != 3 || c.KOfPanel.M != 3 {
			t.Errorf("a ballot claim counts the ballot round's respondents (3), got %s / %s", c.KOfPanel, c.KOfRespondents)
		}
		if c.Value > c.KOfRespondents.M {
			t.Errorf("support %d exceeds its respondents denominator %d", c.Value, c.KOfRespondents.M)
		}
	}
	out := res.Output.(mode.ShortlistOutput)
	if out.Respondents != 3 || out.BallotsCast != 3 {
		t.Errorf("the output reports ballot-round participation: %+v", out)
	}
}

// TestMissingOptions_NamesFrozenCandidatesTheArtifactOmits: a ballot artifact that the projection caps cut
// short is detected before the ballot is requested.
func TestMissingOptions_NamesFrozenCandidatesTheArtifactOmits(t *testing.T) {
	confirmed := canon.Result{Clusters: []canon.Cluster{
		{CanonicalID: "a", Name: strings.Repeat("x", 64)},
		{CanonicalID: "b", Name: strings.Repeat("y", 64)},
		{CanonicalID: "c", Name: strings.Repeat("z", 64)},
	}}
	order := []string{"a", "b", "c"}
	items, refs := pooledUniques(confirmed, order)
	art, err := round.NewArtifact(round.Discriminant{Mode: mode.Shortlist, RoundIndex: 1, Kind: round.KindCanonicalUniques},
		"round-1", round.TrustHostDerived, refs, items, round.Caps{MaxItems: 2, MaxItemBytes: 512, MaxTotalBytes: 1 << 16})
	if err != nil {
		t.Fatalf("artifact: %v", err)
	}
	if got := missingOptions(art, order); len(got) != 1 || got[0] != "c" {
		t.Errorf("the omitted candidate must be reported, got %v", got)
	}
	full, _ := round.NewArtifact(art.Discriminant, "round-1", round.TrustHostDerived, refs, items, round.DefaultCaps())
	if got := missingOptions(full, order); len(got) != 0 {
		t.Errorf("an artifact carrying every candidate has none missing, got %v", got)
	}
}
