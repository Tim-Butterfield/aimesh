// Package runview builds the protocol-neutral view of a finished exploration shared by the ACP and MCP
// surfaces: the governance summary, per-mode detail, identity caveats and halt breakdown. Keeping one
// implementation guarantees both surfaces report the same facts. Every function is pure over
// pipeline.Result.
package runview

import (
	"encoding/json"
	"errors"
	"maps"
	"slices"

	"github.com/Tim-Butterfield/aimesh/internal/fault"

	"github.com/Tim-Butterfield/aimesh/internal/explore/govern"
	"github.com/Tim-Butterfield/aimesh/internal/explore/mode"
	"github.com/Tim-Butterfield/aimesh/internal/explore/pipeline"
	"github.com/Tim-Butterfield/aimesh/internal/explore/schema"
)

// Governance returns the governance summary for a run that produced claims: counts by label, withheld and
// contested tallies, and the hashes the counts are pinned to. It returns nil when the run has no governance
// report.
func Governance(out pipeline.Result) map[string]any {
	if out.Governance == nil {
		return nil
	}
	g := out.Governance
	byLabel := map[string]int{}
	withheld, contested := 0, 0
	for _, c := range g.Claims {
		byLabel[string(c.Label)]++
		if !c.Label.Definitive() {
			withheld++
		}
		if c.Sensitivity != nil {
			contested++
		}
	}
	meta := map[string]any{
		"summary":            g.Summary(),
		"claims":             len(g.Claims),
		"claimsByLabel":      byLabel,
		"claimsWithheld":     withheld,
		"claimsContested":    contested,
		"claimsHash":         g.ClaimsHash,
		"rulesVersion":       g.RulesVersion,
		"countingPolicyHash": g.Panel.PolicyHash,
		"panelSize":          g.Panel.Selected,
		"respondents":        g.Panel.Respondents(),
		"quorumMet":          g.Panel.QuorumMet(),
		"collatorNarrative":  len(g.CollatorNarrative),
	}
	if out.Canonicalization != nil {
		meta["partitionRevisionHash"] = out.Canonicalization.PartitionRevisionHash
		meta["agreementRuleVersion"] = out.Canonicalization.AgreementRuleVersion
	} else if fixedSpace(g) {
		// Report that there is no partition rather than omitting the key.
		meta["partitionRevisionHash"] = govern.FixedSpaceNoPartition
		meta["entityResolution"] = "none — the space was declared before any explorer spoke"
	}
	if out.Confirmation != nil {
		meta["confirmationRule"] = out.Confirmation.RuleVersion
		meta["challenges"] = len(out.Confirmation.Challenges)
		meta["contestedMappings"] = len(out.Confirmation.Contested)
		meta["settled"] = out.Confirmation.Settled()
	}
	if out.Decision != nil {
		meta["decisionRule"] = out.Decision.RuleVersion
		meta["decisionInputsHash"] = out.Decision.Frozen.InputsHash
		meta["ballotsCast"] = out.Decision.Cast
	}
	return meta
}

// fixedSpace reports whether g contains fixed-space claims.
func fixedSpace(g *govern.Report) bool {
	for _, c := range g.Claims {
		if c.PartitionRevisionHash == govern.FixedSpaceNoPartition {
			return true
		}
	}
	return false
}

// Shape returns a dry run's shape as a map, or nil for a real run. It converts through pipeline.Shape's
// JSON tags so the fields are defined in one place.
func Shape(out pipeline.Result) map[string]any {
	if out.Shape == nil {
		return nil
	}
	b, err := json.Marshal(out.Shape)
	if err != nil {
		// Report the failure rather than return an empty map, which would read as a free run.
		return map[string]any{"error": "the run shape could not be projected: " + err.Error()}
	}
	var m map[string]any
	if uerr := json.Unmarshal(b, &m); uerr != nil {
		return map[string]any{"error": "the run shape could not be projected: " + uerr.Error()}
	}
	return m
}

// ModeDetail returns the terminal output's `summary` and per-mode detail, or nil when there is no output.
// Each result is reported with its qualifiers, such as a ballot's decision label, a comparison's disagreed
// cells and withheld ranking, and a forecast's pooling rule, and with the full result list InlineResult
// projects for the mode.
func ModeDetail(out pipeline.Result) map[string]any {
	if out.Output == nil {
		return nil
	}
	em := map[string]any{"summary": out.Output.Summary()}
	switch o := out.Output.(type) {
	case schema.CollatorOutput:
		em["findings"] = len(o.Findings)
		em["disagreements"] = len(o.DisagreementRegister)
		em["synthesisSummary"] = o.SynthesisSummary
	case schema.SynthesizeOutput:
		em["artifact"] = o.Artifact
		em["componentProvenance"] = len(o.ComponentProvenance)
		em["minorityReport"] = len(o.MinorityReport)
	case mode.ChallengeOutput:
		em["registerEntries"] = len(o.Register)
		em["survivingStrengths"] = len(o.SurvivingStrengths)
		em["artifactDigest"] = o.ArtifactDigest
	case mode.ShortlistOutput:
		em["ranked"] = len(o.Ranked)
		em["rejected"] = len(o.Rejects)
		em["ballotsCast"] = o.BallotsCast
		em["quorumMet"] = o.QuorumMet
		em["decision"] = o.Decision
		em["decisionInputsHash"] = o.DecisionInputsHash
		if o.TieOutcome != "" {
			em["tieOutcome"] = o.TieOutcome
		}
		if c := o.Conditional; c != nil {
			em["conditionalRanking"] = map[string]any{
				"contestedMappings":     len(c.ContestedMappings),
				"contestedCanonicalIds": c.ContestedCanonicalIDs,
				"note":                  c.Note,
			}
		}
	case mode.CompareOutput:
		em["options"] = len(o.Options)
		em["compareCriteria"] = len(o.Criteria)
		em["pareto"] = paretoOptions(o)
		em["dominated"] = len(o.Dominated)
		em["excludedByFilter"] = len(o.ExcludedByFilter)
		em["incomparable"] = len(o.Incomparable)
		em["disagreedCells"] = disagreedCells(o)
		em["missingEvidenceCells"] = len(o.MissingEvidence)
		em["scalarRanking"] = len(o.ScalarRanking)
		if o.RankingWithheld != "" {
			em["rankingWithheld"] = o.RankingWithheld
		}
		em["spaceNote"] = o.SpaceNote
	case mode.ForecastOutput:
		em["target"] = o.Target
		em["unit"] = o.Unit
		em["horizon"] = o.Horizon
		em["aggregate"] = o.Aggregate
		em["intervalLow"] = o.Interval.Low
		em["intervalHigh"] = o.Interval.High
		em["dispersionRange"] = o.Dispersion.Range
		em["dispersionIQR"] = o.Dispersion.IQR
		em["estimates"] = len(o.IndividualEstimates)
		em["outliers"] = len(o.Outliers)
		em["rejectedEstimates"] = len(o.Rejected)
		em["poolingRule"] = o.Method.Rule
		em["poolingRulesVersion"] = o.Method.RulesVersion
		em["computedBy"] = o.Method.ComputedBy
		em["spaceNote"] = o.SpaceNote
	}
	maps.Copy(em, InlineResult(out))
	return em
}

// paretoOptions returns the options on a comparison's frontier. The frontier is a set with no winner.
func paretoOptions(o mode.CompareOutput) []string {
	out := make([]string, 0, len(o.Pareto))
	for _, e := range o.Pareto {
		out = append(out, e.Option)
	}
	return out
}

// disagreedCells returns the number of split cells in a comparison.
func disagreedCells(o mode.CompareOutput) int {
	n := 0
	for _, c := range o.Cells {
		if c.Disagrees() {
			n++
		}
	}
	return n
}

// Caveat is one call's identity verdict: its role and identity, the evidence tier, and the caveat text when
// the evidence is weak. An explorer caveat names the round, or the confirm phase, its call belonged to.
type Caveat struct {
	Role     string `json:"role"` // "explorer" | "collator" | "canonicalizer"
	Adapter  string `json:"adapter"`
	Model    string `json:"model"`
	Effort   string `json:"effort,omitempty"`
	Round    int    `json:"round,omitempty"`
	Phase    string `json:"phase,omitempty"`
	Status   string `json:"identityStatus"`
	Evidence string `json:"identityEvidence,omitempty"`
	Caveat   string `json:"caveat,omitempty"`
}

// ProposingCanonicalizers returns the canonicalizers whose call produced a proposal, in call order, as
// adapter, model and effort maps. A call a substitute replaced is left out and its substitute is
// listed. It returns nil when no canonicalizer was called.
func ProposingCanonicalizers(out pipeline.Result) []map[string]any {
	var seats []map[string]any
	for _, cc := range out.CanonicalizerCalls {
		if cc.Replaced {
			continue
		}
		seats = append(seats, map[string]any{"adapter": cc.Identity.Adapter, "model": cc.Identity.Model, "effort": cc.Identity.Effort})
	}
	return seats
}

// IdentityCaveats returns every explorer, collator or canonicalizer call whose identity was not verified:
// the blind round, the confirmation round and every later round, each named. The slice is never nil:
// empty means every call was verified. Seats with no status never ran and are skipped.
func IdentityCaveats(out pipeline.Result) []Caveat {
	caveats := make([]Caveat, 0, 2)
	explorer := func(env schema.Envelope, round int) {
		if env.IdentityStatus == "" || !env.IdentityStatus.IsWeak() {
			return
		}
		caveats = append(caveats, Caveat{
			Role: "explorer", Adapter: env.Identity.Adapter, Model: env.Identity.Model, Effort: env.Identity.Effort,
			Round: round, Status: string(env.IdentityStatus), Evidence: string(env.IdentityEvidence), Caveat: env.IdentityCaveat,
		})
	}
	for _, env := range out.Envelopes {
		explorer(env, 1)
	}
	if out.Confirmation != nil {
		for _, w := range out.Confirmation.IdentityCaveats {
			caveats = append(caveats, Caveat{
				Role: "explorer", Adapter: w.Explorer.Adapter, Model: w.Explorer.Model, Effort: w.Explorer.Effort,
				Phase: schema.PhaseConfirm, Status: string(w.IdentityStatus), Evidence: string(w.IdentityEvidence), Caveat: w.Caveat,
			})
		}
	}
	// Rounds[0] is the blind round, whose envelopes are out.Envelopes.
	later := out.Rounds
	if out.HaltedRound != nil {
		later = append(slices.Clip(later), *out.HaltedRound)
	}
	for _, r := range later {
		if r.Index() <= 1 {
			continue
		}
		for _, env := range r.Envelopes() {
			explorer(env, r.Index())
		}
	}
	if out.CollatorStatus != "" && out.CollatorStatus.IsWeak() {
		caveats = append(caveats, Caveat{Role: "collator", Status: string(out.CollatorStatus), Caveat: out.CollatorCaveat})
	}
	// Every canonicalizer call is listed, so the second canonicalizer of a dual pair is not omitted. A
	// result without call records falls back to the first canonicalizer's verdict.
	if len(out.CanonicalizerCalls) > 0 {
		for _, rec := range out.CanonicalizerCalls {
			if rec.Status == "" || !rec.Status.IsWeak() {
				continue
			}
			caveats = append(caveats, Caveat{
				Role: "canonicalizer", Adapter: rec.Identity.Adapter, Model: rec.Identity.Model, Effort: rec.Identity.Effort,
				Status: string(rec.Status), Caveat: rec.Caveat,
			})
		}
	} else if out.CanonicalizerStatus != "" && out.CanonicalizerStatus.IsWeak() {
		caveats = append(caveats, Caveat{Role: "canonicalizer", Status: string(out.CanonicalizerStatus), Caveat: out.CanonicalizerCaveat})
	}
	return caveats
}

// CanonicalizerSubstitutions returns each host-derived canonicalizer-b that was replaced because its
// provider was unavailable, as maps: role, phase, original, reason, detail, passedOver and substitute.
// It returns nil when no substitution happened.
func CanonicalizerSubstitutions(out pipeline.Result) []map[string]any {
	if len(out.CanonicalizerSubstitutions) == 0 {
		return nil
	}
	res := make([]map[string]any, 0, len(out.CanonicalizerSubstitutions))
	for _, s := range out.CanonicalizerSubstitutions {
		m := map[string]any{
			"role": s.Role, "phase": s.Phase, "reason": s.Reason,
			"original": identityMap(s.Original), "substitute": identityMap(s.Substitute),
		}
		if s.Detail != "" {
			m["detail"] = SanitizeDetail(s.Detail)
		}
		if len(s.PassedOver) > 0 {
			po := make([]map[string]any, 0, len(s.PassedOver))
			for _, a := range s.PassedOver {
				pm := map[string]any{"identity": identityMap(a.Identity), "phase": a.Phase, "reason": a.Reason}
				if a.Detail != "" {
					pm["detail"] = SanitizeDetail(a.Detail)
				}
				po = append(po, pm)
			}
			m["passedOver"] = po
		}
		res = append(res, m)
	}
	return res
}

// Degraded returns the degraded artifact a halt left, projected like a degraded terminal output, or nil
// when the halt left none.
func Degraded(out pipeline.Result) map[string]any {
	if out.Degraded == nil {
		return nil
	}
	m := InlineResult(pipeline.Result{Output: *out.Degraded})
	m["summary"] = out.Degraded.Summary()
	return m
}

// NarrativeUnavailable returns the sanitized reason a fixed-space run completed without the collator's
// narrative, or "" when the narrative is present.
func NarrativeUnavailable(out pipeline.Result) string {
	if out.NarrativeUnavailable == "" {
		return ""
	}
	return SanitizeDetail(out.NarrativeUnavailable)
}

// identityMap renders an identity as an adapter, model and effort map.
func identityMap(id schema.ExplorerIdentity) map[string]any {
	return map[string]any{"adapter": id.Adapter, "model": id.Model, "effort": id.Effort}
}

// Failure returns the structured breakdown of a halt: the purpose, halt class, formulation and collator
// state, and dropped explorers with their reasons. The message and reasons are path-redacted.
func Failure(raw schema.RawTask, out pipeline.Result, err error) map[string]any {
	return map[string]any{
		"purpose":           raw.Purpose,
		"message":           RedactPaths(err.Error()),
		"haltClass":         HaltClass(err),
		"formulationSource": string(out.Formulation.Source),
		"collatorStatus":    string(out.CollatorStatus),
		"panelSize":         len(out.Envelopes),
		"dropped":           DroppedSeats(out),
	}
}

// HaltClass returns a short halt-class label for err: the fault's halt class if set, else its code's name,
// else "internal".
func HaltClass(err error) string {
	if f, ok := errors.AsType[*fault.Fault](err); ok {
		if f.Halt != "" {
			return f.Halt
		}
		switch f.Code {
		case fault.Config:
			return "config"
		case fault.Usage:
			return "usage"
		case fault.Adapter:
			return "adapter"
		case fault.Model:
			return "model"
		case fault.Policy:
			return "policy"
		default:
			return "internal"
		}
	}
	return "internal"
}

// EffectiveMode returns m, or mode.DefaultName when m is empty.
func EffectiveMode(m string) string {
	if m == "" {
		return mode.DefaultName
	}
	return m
}
