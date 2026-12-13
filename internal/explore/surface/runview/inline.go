package runview

import (
	"encoding/json"
	"fmt"

	"github.com/Tim-Butterfield/aimesh/internal/explore/mode"
	"github.com/Tim-Butterfield/aimesh/internal/explore/pipeline"
	"github.com/Tim-Butterfield/aimesh/internal/explore/schema"
)

// Bounds on a list projected inline into a surface's terminal result. A longer list is truncated and
// marked; the captured run's synthesis.json holds every item.
const (
	MaxInlineItems = 200
	MaxInlineBytes = 256 << 10
)

// inlineNote is the note on a truncated list.
const inlineNote = "truncated: the complete list is in synthesis.json of the captured run (written when the run is captured)"

// inlineList projects items through their JSON tags, the same encoding the captured run uses, as
//
//	{"items": [...], "total": N, "truncated": bool, "note": "..."}
//
// It keeps items in order until MaxInlineItems items or MaxInlineBytes of encoded items would be exceeded.
// When it stops early, truncated is true, total still counts every item and note says where the rest is;
// no item is dropped without that mark.
func inlineList[T any](items []T) map[string]any {
	out := make([]any, 0, min(len(items), MaxInlineItems))
	size, truncated, note := 0, false, ""
	for i, it := range items {
		if i >= MaxInlineItems {
			truncated, note = true, inlineNote
			break
		}
		b, err := json.Marshal(it)
		if err == nil && size+len(b) > MaxInlineBytes {
			truncated, note = true, inlineNote
			break
		}
		var v any
		if err == nil {
			err = json.Unmarshal(b, &v)
		}
		if err != nil {
			truncated, note = true, fmt.Sprintf("truncated at item %d, which could not be projected (%v): the complete list is in synthesis.json of the captured run (written when the run is captured)", i, err)
			break
		}
		out = append(out, v)
		size += len(b)
	}
	m := map[string]any{"items": out, "total": len(items), "truncated": truncated}
	if truncated {
		m["note"] = note
	}
	return m
}

// InlineResult returns the result lists and text a mode's terminal output carries, keyed for the surfaces'
// result block, so a surface without resources reports the same result the CLI prints:
//
//	map                        findingList, disagreementList
//	synthesize                 rationale, componentProvenanceList, minorityReportList
//	catalog                    clusters, proposedDimensions, coverageNotes
//	challenge (and ai-collab)  register, survivingStrengthList
//	shortlist                  ranking, rejectList
//	compare                    cells, paretoEntries, dominatedList, excludedByFilterList, incomparableList,
//	                           missingEvidenceList, and scalarOrder when weights licensed one
//	forecast                   individualEstimates, outlierList, rejectedEstimateList, assumptions
//	degraded run               degraded (true), degradedClass, degradedReason, degradedDetail, label,
//	                           envelopes, claimIndex, degradedRegister
//
// Each list is an inlineList, so a long one is truncated with an explicit mark. It returns nil when there
// is no output.
func InlineResult(out pipeline.Result) map[string]any {
	switch o := out.Output.(type) {
	case schema.CollatorOutput:
		return map[string]any{
			"findingList":      inlineList(o.Findings),
			"disagreementList": inlineList(o.DisagreementRegister),
		}
	case schema.SynthesizeOutput:
		return map[string]any{
			"rationale":               o.Rationale,
			"componentProvenanceList": inlineList(o.ComponentProvenance),
			"minorityReportList":      inlineList(o.MinorityReport),
		}
	case schema.CatalogOutput:
		return map[string]any{
			"clusters":           inlineList(o.Clusters),
			"proposedDimensions": append([]string{}, o.ProposedDimensions...), // never null: the schema says array
			"coverageNotes":      o.CoverageNotes,
		}
	case mode.ChallengeOutput:
		return map[string]any{
			"register":              inlineList(o.Register),
			"survivingStrengthList": inlineList(o.SurvivingStrengths),
		}
	case mode.ShortlistOutput:
		return map[string]any{
			"ranking":    inlineList(o.Ranked),
			"rejectList": inlineList(o.Rejects),
		}
	case mode.CompareOutput:
		m := map[string]any{
			"cells":                inlineList(o.Cells),
			"paretoEntries":        inlineList(o.Pareto),
			"dominatedList":        inlineList(o.Dominated),
			"excludedByFilterList": inlineList(o.ExcludedByFilter),
			"incomparableList":     inlineList(o.Incomparable),
			"missingEvidenceList":  inlineList(o.MissingEvidence),
		}
		if len(o.ScalarRanking) > 0 {
			m["scalarOrder"] = inlineList(o.ScalarRanking)
		}
		return m
	case mode.ForecastOutput:
		return map[string]any{
			"individualEstimates":  inlineList(o.IndividualEstimates),
			"outlierList":          inlineList(o.Outliers),
			"rejectedEstimateList": inlineList(o.Rejected),
			"assumptions":          inlineList(o.Assumptions),
		}
	case schema.DegradedOutput:
		return map[string]any{
			"degraded":         true,
			"degradedClass":    string(o.Class),
			"degradedReason":   string(o.Reason),
			"degradedDetail":   SanitizeDetail(o.Detail),
			"label":            o.Label,
			"envelopes":        inlineList(o.Envelopes),
			"claimIndex":       inlineList(o.ClaimIndex),
			"degradedRegister": inlineList(o.Register),
		}
	}
	return nil
}
