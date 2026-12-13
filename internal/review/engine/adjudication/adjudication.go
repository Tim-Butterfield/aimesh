// Package adjudication is the deterministic adjudication engine: it deduplicates reviewer findings
// by fingerprint and turns them into provisional decisions. A configured host lane adjudicates with
// a model call instead; either way the host is the sole authority.
package adjudication

import (
	"slices"
	"strings"

	"github.com/Tim-Butterfield/aimesh/internal/review"
	"github.com/Tim-Butterfield/aimesh/internal/review/schema"
)

// Result is the adjudication outcome: deduped findings aligned with decisions.
type Result struct {
	Findings  []review.Finding
	Decisions []review.Decision
}

var sevRank = map[review.Severity]int{
	review.SeverityInfo: 0, review.SeverityLow: 1, review.SeverityMedium: 2,
	review.SeverityHigh: 3, review.SeverityCritical: 4,
}

// Judge dedups findings by fingerprint (keeping the highest severity, union of
// suggestions) and decides each one's validity. `addressed` is the addressed-context:
// fingerprints already applied/decided in prior outer cycles, which become
// already_addressed (not actionable) so the loop converges. Decision.State is
// provisional here; the Manager finalizes it per mode/apply result.
func Judge(findings []review.Finding, addressed map[string]review.DecisionState) Result {
	order := []string{}
	byFP := map[string]review.Finding{}
	for _, f := range findings {
		fp := schema.Fingerprint(f)
		if existing, ok := byFP[fp]; ok {
			// dedup: keep the higher severity, never drop a suggestion (union), and carry a
			// differently titled finding into the kept one so a distinct problem at the same place
			// is never dropped silently.
			merged, other := existing, f
			if Outranks(f, existing) {
				merged, other = f, existing
			}
			if merged.Suggestion == "" {
				merged.Suggestion = other.Suggestion
			}
			byFP[fp] = CarryMerged(merged, other)
			continue
		}
		byFP[fp] = f
		order = append(order, fp)
	}

	var res Result
	for _, fp := range order {
		f := byFP[fp]
		d := review.Decision{FindingID: f.ID, Valid: true, SeverityAdjusted: f.Severity}
		switch {
		case f.Kind == review.KindPass:
			d.State = review.StateSkipped // valid but not actionable
		case addressed[fp] != "":
			d.State = review.StateAlreadyAddr // already applied/decided in a prior cycle
			d.Reasoning = "already addressed in a prior outer cycle"
		}
		res.Findings = append(res.Findings, f)
		res.Decisions = append(res.Decisions, d)
	}
	return res
}

// Outranks reports whether a should be kept over b when the two merge: an actionable finding beats a
// pass (a pass kept over a defect would mark the whole place not actionable), then the higher
// severity wins.
func Outranks(a, b review.Finding) bool {
	if (a.Kind == review.KindPass) != (b.Kind == review.KindPass) {
		return b.Kind == review.KindPass
	}
	return sevRank[a.Severity] > sevRank[b.Severity]
}

// MoreSevere reports whether severity a ranks above b.
func MoreSevere(a, b review.Severity) bool { return sevRank[a] > sevRank[b] }

// alsoReported opens the paragraph that carries a merged-away finding in the kept finding's detail.
const alsoReported = "Also reported at this location: "

// CarryMerged folds a finding merged away by dedup into the kept one. Two findings share a
// fingerprint when they name the same place, which can be the same defect reworded or a different
// defect in the same place. A different title is carried into the kept finding's detail, with its
// own detail and suggestion, so the host judges it and the remediator sees it. A title the kept
// finding already has or already carries adds nothing. Notes the other finding had itself carried
// are kept too, even when its own title matches the kept one.
func CarryMerged(kept, other review.Finding) review.Finding {
	for _, a := range other.AlsoReported {
		kept = ListAlsoReported(kept, a)
	}
	for _, para := range strings.Split(other.Detail, "\n\n") {
		para = strings.TrimSpace(para)
		if strings.HasPrefix(para, alsoReported) && !strings.Contains(kept.Detail, para) {
			kept.Detail = joinDetail(kept.Detail, para)
		}
	}
	t := strings.TrimSpace(other.Title)
	if t == "" || normTitle(t) == normTitle(kept.Title) || hasAlsoReported(kept, t) {
		return kept
	}
	kept = ListAlsoReported(kept, t)
	note := alsoReported + t
	// The other finding's own detail, without the notes it carried (added above).
	var own []string
	for _, para := range strings.Split(other.Detail, "\n\n") {
		if p := strings.TrimSpace(para); p != "" && !strings.HasPrefix(p, alsoReported) {
			own = append(own, p)
		}
	}
	if d := strings.Join(own, " "); d != "" {
		note += ". " + d
	}
	if s := strings.TrimSpace(other.Suggestion); s != "" && s != strings.TrimSpace(kept.Suggestion) {
		note += " Suggested fix: " + s
	}
	kept.Detail = joinDetail(kept.Detail, note)
	return kept
}

func joinDetail(detail, para string) string {
	if strings.TrimSpace(detail) == "" {
		return para
	}
	return strings.TrimSpace(detail) + "\n\n" + para
}

// ListAlsoReported adds a merged title to the finding's AlsoReported list once, unless it is the
// finding's own title.
func ListAlsoReported(f review.Finding, title string) review.Finding {
	if normTitle(title) == normTitle(f.Title) || hasAlsoReported(f, title) {
		return f
	}
	f.AlsoReported = append(slices.Clone(f.AlsoReported), title)
	return f
}

// hasAlsoReported reports whether the finding already lists title (compared normalized, exactly).
func hasAlsoReported(f review.Finding, title string) bool {
	for _, a := range f.AlsoReported {
		if normTitle(a) == normTitle(title) {
			return true
		}
	}
	return false
}

func normTitle(s string) string { return schema.NormalizeTitle(s) }

// nonApplyStates are decision states that never produce an edit, even for a finding the host marked
// valid.
var nonApplyStates = map[review.DecisionState]bool{
	review.StateSkipped:          true,
	review.StateAlreadyAddr:      true,
	review.StateInvalid:          true,
	review.StateReportedValid:    true, // report-only: surfaced to the user, never auto-applied
	review.StateReportedInvalid:  true,
	review.StateUpstreamConflict: true,
	review.StateWithheldClassE:   true,
}

// Actionable reports whether a decision should produce an edit: it is valid and not in a non-apply
// state. A provisional decision's empty state is actionable when valid.
func Actionable(d review.Decision) bool {
	return d.Valid && !nonApplyStates[d.State]
}
