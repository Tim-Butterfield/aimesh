// Package adjudicationprompt renders the host-adjudication prompt without I/O. Given the reviewer
// findings and workspace files, the prompt asks the author_remediator to judge each finding
// independently and return one HostAdjudicationResult JSON object whose enum values must match
// package schema's validators.
package adjudicationprompt

import (
	"encoding/json"
	"fmt"
	"strings"

	"github.com/Tim-Butterfield/aimesh/internal/review"
	"github.com/Tim-Butterfield/aimesh/internal/review/engine/quote"
)

// FileSnippet is one workspace file shown to the host, carried in full like the reviewers' files.
type FileSnippet struct {
	Path    string
	Content string
}

// Input is everything needed to render a host-adjudication prompt.
type Input struct {
	Mode        review.Mode
	Findings    []review.Finding
	Files       []FileSnippet
	Addressed   []string // prior dispositions as readable lines
	Corrective  bool
	ParserError string
	// RequestSelfReportIdentity asks the model to wrap its answer with a self-reported model and
	// effort, stripped before parsing. It is set only for self-report host adapters.
	RequestSelfReportIdentity bool
	// SelfCritique renders the dismissal-verification framing: every finding was already rejected,
	// and the host marks one valid only when its dismissal was clearly wrong. The prior-dispositions
	// block carries each original rejection reason.
	SelfCritique bool
	// Authority is the pre-rendered authority block for path documents only (Set.AdjudicatorBlock);
	// inline authority never reaches host adjudication.
	Authority string
}

// selfReportWrapperInstruction is appended for self-report host adapters (see reviewprompt).
const selfReportWrapperInstruction = "IDENTITY WRAPPER (this tool cannot report its model any other way):\n" +
	"- Instead of the bare object above, output ONE JSON object of this shape:\n" +
	"  { \"modelIdentity\": { \"model\": \"<the model you are ACTUALLY running>\", \"effort\": \"<actual effort>\", \"source\": \"self_report\" },\n" +
	"    \"result\": <the exact object described in the OUTPUT CONTRACT above> }\n" +
	"- Report ONLY the model/effort you are actually running — NEVER repeat the requested argument. If you do not know, OMIT \"modelIdentity\" and output just the bare object.\n" +
	"- \"result\" MUST be the unchanged schema object from the OUTPUT CONTRACT.\n\n"

const (
	allowedValidity = "valid | invalid"
	allowedState    = "applied | invalid | skipped | already_addressed | upstream_conflict_deferred | withheld_class_e | reported_valid | reported_invalid"
	allowedSeverity = "info | low | medium | high | critical"
)

// Render produces the host-adjudication prompt.
func Render(in Input) string {
	var b strings.Builder

	if in.Corrective {
		b.WriteString("Your previous reply was REJECTED: ")
		b.WriteString(oneLine(in.ParserError))
		b.WriteString("\nReply again with exactly ONE valid JSON object and nothing else.\n")
		if in.RequestSelfReportIdentity {
			b.WriteString("That one object is the identity WRAPPER described below (modelIdentity + result) — keep wrapping; do not drop it.\n")
		}
		b.WriteString("\n")
	}

	if in.SelfCritique {
		b.WriteString("You are the HOST ADJUDICATOR performing DISMISSAL VERIFICATION (a final self-critique). Every finding below was already REJECTED as invalid — its original rejection reason is in PRIOR DISPOSITIONS. Re-check EACH one against the shown files. Mark a finding `valid` ONLY if its rejection was clearly WRONG (the finding is real and supported by the shown files); otherwise keep it `invalid`. Cite file content, not the earlier reasoning. Do not be contrarian — most rejections are correct; overturn only a genuine mistake. A rejection as a DUPLICATE of a finding listed in PRIOR DISPOSITIONS as kept is correct when both describe the same problem, even at a different location label.\n")
		fmt.Fprintf(&b, "Review mode: %s.\n\n", modeOrReport(in.Mode))
	} else {
		b.WriteString("You are the HOST ADJUDICATOR for a review. Judge each reviewer finding INDEPENDENTLY against the shown files — do not rubber-stamp.\n")
		fmt.Fprintf(&b, "Review mode: %s.\n\n", modeOrReport(in.Mode))
	}

	b.WriteString("OUTPUT CONTRACT — follow exactly:\n")
	b.WriteString("- Output ONE JSON object and NOTHING else. No Markdown code fences, no prose before or after.\n")
	b.WriteString("- The JSON object MUST match this shape:\n")
	b.WriteString(`  {
    "schemaVersion": 1,
    "role": "author_remediator",
    "phase": "semantic_adjudicate",
    "adjudications": [
      {
        "findingId": "<one of the finding ids below>",
        "validity": "` + allowedValidity + `",
        "decisionState": "` + allowedState + `",
        "severityAdjusted": "` + allowedSeverity + `",
        "reasoning": "<concise, fed forward to later passes>"
      }
    ]
  }` + "\n")
	b.WriteString("- Provide EXACTLY ONE adjudication per finding id below — no more, no fewer, no unknown ids, no duplicates.\n")
	b.WriteString("- `validity` and `decisionState` and a non-empty `reasoning` are REQUIRED for every adjudication.\n")
	b.WriteString("- `decisionState` for a `valid` finding: `applied` when it should be fixed (the run records what actually happened); `reported_valid` to report it WITHOUT an automatic fix, only when no safe fix exists; `upstream_conflict_deferred` or `withheld_class_e` to defer or withhold it. For an `invalid` finding: `invalid` or `reported_invalid`.\n")
	b.WriteString("- Do NOT invent new findings. Adjudicate ONLY the findings listed below.\n\n")

	// Validity rubric: a finding is valid only when factually correct, in scope, actionable, and not
	// contradicted by conventions.
	b.WriteString("VALIDITY — mark a finding `invalid` if ANY of these apply (else `valid`):\n")
	b.WriteString("- Unsupported: the shown files do not substantiate it, or it relies on a file not shown.\n")
	b.WriteString("- Out-of-scope: it concerns code/files outside the review set, or an excluded/internal path.\n")
	b.WriteString("- Misread: it misunderstands the current state of the shown code.\n")
	b.WriteString("- Style preference that disagrees with the project's established conventions.\n")
	b.WriteString("- Speculative: a \"could break someday\" with no concrete, demonstrated impact.\n")
	b.WriteString("- Duplicate: already covered by another finding here or by a prior disposition.\n")
	b.WriteString("- Conflicts with an explicit user instruction or a higher-confidence prior finding.\n\n")

	// Severity baseline: downgrade suggestion-tier findings, never raise.
	b.WriteString("SEVERITY — set `severityAdjusted` per this baseline:\n")
	b.WriteString("- ALWAYS suggestions — CANNOT be high/critical, cap at `low`: formatting/whitespace/markdown structure; wording or clarity preference; terminology harmonization that doesn't change meaning; speculative edge-case hardening for scenarios not evidenced; redundant checks for already-covered conditions; regex/command expansion for hypothetical names not in the evidence.\n")
	b.WriteString("- May be high/critical ONLY when: it violates stated governance/contracts/invariants; breaks executability or determinism; or demonstrates a concrete failure scenario.\n")
	b.WriteString("- If the reviewer marked a suggestion-tier finding high/critical, DOWNGRADE it to `low` (keep it `valid`) and say why in `reasoning`. NEVER raise severity above what the reviewer set.\n\n")

	if in.RequestSelfReportIdentity {
		b.WriteString(selfReportWrapperInstruction)
	}

	b.WriteString("REVIEWER FINDINGS (adjudicate each by id):\n")
	b.WriteString(findingsJSON(in.Findings))
	b.WriteString("\n\n")

	if len(in.Addressed) > 0 {
		b.WriteString("PRIOR DISPOSITIONS (already decided — keep consistent):\n")
		for _, line := range in.Addressed {
			fmt.Fprintf(&b, "- %s\n", line)
		}
		b.WriteString("\n")
	}

	if in.Authority != "" {
		b.WriteString(in.Authority)
	}

	b.WriteString("WORKSPACE FILES (" + quote.FileRule + "):\n")
	if len(in.Files) == 0 {
		b.WriteString("(no reviewable files were found)\n")
	}
	for _, f := range in.Files {
		b.WriteString(quote.File(f.Path, f.Content))
	}
	return b.String()
}

func modeOrReport(m review.Mode) review.Mode {
	if m == "" {
		return review.ModeReport
	}
	return m
}

func findingsJSON(findings []review.Finding) string {
	if len(findings) == 0 {
		return "[]"
	}
	b, err := json.MarshalIndent(findings, "", "  ")
	if err != nil {
		return "[]"
	}
	return string(b)
}

func oneLine(s string) string {
	s = strings.ReplaceAll(s, "\n", " ")
	s = strings.ReplaceAll(s, "\r", " ")
	if len(s) > 300 {
		s = s[:300] + "…"
	}
	return strings.TrimSpace(s)
}
