package runview

import (
	"fmt"
	"strings"
	"testing"

	"github.com/Tim-Butterfield/aimesh/internal/explore/govern"
	"github.com/Tim-Butterfield/aimesh/internal/explore/mode"
	"github.com/Tim-Butterfield/aimesh/internal/explore/pipeline"
	"github.com/Tim-Butterfield/aimesh/internal/explore/pool"
	"github.com/Tim-Butterfield/aimesh/internal/explore/schema"
)

// Each list-bearing mode carries its full result inline, in order, with the host's values.
func TestInlineResult_CarriesEachModesList(t *testing.T) {
	id := schema.ExplorerIdentity{Adapter: "a", Model: "m"}
	for _, tc := range []struct {
		name  string
		out   mode.ModeOutput
		key   string
		first map[string]any
	}{
		{"challenge", mode.ChallengeOutput{Register: []mode.ChallengeEntry{
			{CanonicalID: "c1", Statement: "race on shutdown", Severity: "high"}, {CanonicalID: "c2", Statement: "s2"},
		}}, "register", map[string]any{"canonicalId": "c1", "statement": "race on shutdown"}},
		{"shortlist", mode.ShortlistOutput{Ranked: []mode.ShortlistEntry{
			{Rank: 1, Name: "postgres", Score: 7, Approvals: 3, Support: 3}, {Rank: 2, Name: "sqlite", Score: 4},
		}}, "ranking", map[string]any{"rank": float64(1), "name": "postgres", "score": float64(7), "approvals": float64(3)}},
		{"compare", mode.CompareOutput{ScalarRanking: []govern.ScalarEntry{
			{Rank: 1, Option: "alpha", Score: 0.75}, {Rank: 2, Option: "beta", Score: 0.5},
		}}, "scalarOrder", map[string]any{"rank": float64(1), "option": "alpha", "score": 0.75}},
		{"forecast", mode.ForecastOutput{IndividualEstimates: []pool.Estimate{
			{Explorer: id, Value: 110}, {Explorer: id, Value: 300},
		}}, "individualEstimates", map[string]any{"value": float64(110)}},
		{"map findings", schema.CollatorOutput{Findings: []schema.Finding{
			{Statement: "Postgres scales"}, {Statement: "SQLite is embedded"},
		}}, "findingList", map[string]any{"statement": "Postgres scales"}},
		{"map disagreements", schema.CollatorOutput{DisagreementRegister: []schema.DisagreementEntry{
			{Subject: "cost"}, {Subject: "latency"},
		}}, "disagreementList", map[string]any{"subject": "cost"}},
		{"synthesize provenance", schema.SynthesizeOutput{ComponentProvenance: []schema.ProvenanceEntry{
			{Component: "intro", FromExplorer: id}, {Component: "outro", FromExplorer: id},
		}}, "componentProvenanceList", map[string]any{"component": "intro"}},
		{"synthesize minority", schema.SynthesizeOutput{MinorityReport: []schema.MinorityEntry{
			{Alternative: "alt", WhyRejected: "weaker"}, {Alternative: "alt2"},
		}}, "minorityReportList", map[string]any{"alternative": "alt", "whyRejected": "weaker"}},
		{"catalog", schema.CatalogOutput{Clusters: []schema.CatalogCluster{
			{Name: "Postgres"}, {Name: "SQLite"},
		}}, "clusters", map[string]any{"name": "Postgres"}},
		{"challenge strengths", mode.ChallengeOutput{SurvivingStrengths: []mode.ChallengeStrength{
			{CanonicalID: "c1", Statement: "s1"}, {CanonicalID: "c2", Statement: "s2"},
		}}, "survivingStrengthList", map[string]any{"canonicalId": "c1"}},
		{"shortlist rejects", mode.ShortlistOutput{Rejects: []mode.ShortlistReject{
			{Rank: 3, Name: "mysql", Reason: "below the cut"}, {Rank: 4, Name: "x"},
		}}, "rejectList", map[string]any{"name": "mysql", "reason": "below the cut"}},
		{"compare frontier", mode.CompareOutput{Pareto: []govern.ParetoEntry{
			{Option: "alpha"}, {Option: "beta"},
		}}, "paretoEntries", map[string]any{"option": "alpha"}},
		{"forecast outliers", mode.ForecastOutput{Outliers: []pool.Outlier{
			{Estimate: pool.Estimate{Explorer: id, Value: 900}, Reason: "far from the median"}, {Reason: "r"},
		}}, "outlierList", map[string]any{"reason": "far from the median"}},
		{"degraded", schema.DegradedOutput{Mode: "map", Envelopes: []schema.Envelope{
			{Identity: id, Order: 0}, {Identity: id, Order: 1},
		}}, "envelopes", map[string]any{"order": float64(0)}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			detail := ModeDetail(pipeline.Result{Output: tc.out})
			list, ok := detail[tc.key].(map[string]any)
			if !ok {
				t.Fatalf("detail has no %q list: %+v", tc.key, detail)
			}
			items, _ := list["items"].([]any)
			if len(items) != 2 || list["total"] != 2 || list["truncated"] != false || list["note"] != nil {
				t.Fatalf("%s = %+v, want both items, untruncated", tc.key, list)
			}
			first, _ := items[0].(map[string]any)
			for k, want := range tc.first {
				if first[k] != want {
					t.Errorf("%s[0].%s = %v, want %v", tc.key, k, first[k], want)
				}
			}
		})
	}
}

// A degraded result says so in a machine-readable flag, not only in its summary.
func TestInlineResult_DegradedIsFlagged(t *testing.T) {
	detail := ModeDetail(pipeline.Result{Output: schema.DegradedOutput{Mode: "map", Reason: "collator_failed"}})
	if detail["degraded"] != true || detail["degradedReason"] != "collator_failed" {
		t.Errorf("a degraded result must carry degraded=true and its reason: %+v", detail)
	}
	if ModeDetail(pipeline.Result{Output: schema.CollatorOutput{}})["degraded"] != nil {
		t.Error("a collated result must not be flagged degraded")
	}
}

// A comparison with no scalar ranking carries no scalarOrder: rankingWithheld says why.
func TestInlineResult_CompareWithoutWeightsHasNoScalarOrder(t *testing.T) {
	detail := ModeDetail(pipeline.Result{Output: mode.CompareOutput{RankingWithheld: "NO SCALAR RANKING"}})
	if _, ok := detail["scalarOrder"]; ok {
		t.Errorf("a withheld ranking must not be projected as an order: %+v", detail["scalarOrder"])
	}
}

// A conditional shortlist ranking is reported with its contested entities on every surface; an
// uncontested one carries no such key.
func TestModeDetail_ShortlistConditionalRanking(t *testing.T) {
	cond := &govern.ConditionalRanking{ContestedCanonicalIDs: []string{"c2"}, Note: "CONDITIONAL RANKING"}
	detail := ModeDetail(pipeline.Result{Output: mode.ShortlistOutput{Conditional: cond}})
	c, ok := detail["conditionalRanking"].(map[string]any)
	if !ok || c["note"] != "CONDITIONAL RANKING" || fmt.Sprint(c["contestedCanonicalIds"]) != "[c2]" {
		t.Errorf("conditionalRanking = %+v", detail["conditionalRanking"])
	}
	if _, ok := ModeDetail(pipeline.Result{Output: mode.ShortlistOutput{}})["conditionalRanking"]; ok {
		t.Error("an uncontested shortlist must carry no conditionalRanking")
	}
}

// A list past either bound is truncated with an explicit mark and the true total; nothing is dropped
// silently.
func TestInlineList_TruncatesExplicitly(t *testing.T) {
	many := make([]govern.ScalarEntry, MaxInlineItems+5)
	for i := range many {
		many[i] = govern.ScalarEntry{Rank: i + 1, Option: fmt.Sprintf("o%d", i)}
	}
	byCount := inlineList(many)
	if items, _ := byCount["items"].([]any); len(items) != MaxInlineItems {
		t.Errorf("count bound: %d item(s) inline, want %d", len(items), MaxInlineItems)
	}
	if byCount["truncated"] != true || byCount["total"] != MaxInlineItems+5 || !strings.Contains(byCount["note"].(string), "captured run") {
		t.Errorf("count bound must be marked: %+v", map[string]any{"truncated": byCount["truncated"], "total": byCount["total"], "note": byCount["note"]})
	}

	big := strings.Repeat("x", 100<<10)
	large := []pool.Estimate{{Reasoning: big}, {Reasoning: big}, {Reasoning: big}}
	bySize := inlineList(large)
	if items, _ := bySize["items"].([]any); len(items) != 2 {
		t.Errorf("byte bound: %d item(s) inline, want 2", len(items))
	}
	if bySize["truncated"] != true || bySize["total"] != 3 || bySize["note"] == nil {
		t.Errorf("byte bound must be marked: truncated %v, total %v", bySize["truncated"], bySize["total"])
	}
}
