package mcp

import (
	"encoding/json"
	"fmt"
	"time"

	"github.com/Tim-Butterfield/aimesh/internal/calltimeout"
	"github.com/Tim-Butterfield/aimesh/internal/review"
	"github.com/Tim-Butterfield/aimesh/internal/review/engine/authority"
)

// This file holds the declared contract of the reviewmesh MCP server: tool input and output schemas
// and the initialize instructions. Schemas are literal JSON, not reflection-derived, so strict oneOf,
// additionalProperties: false and exact required sets survive.
//
//   - Inputs are strict, and the server re-enforces every rule a schema states, since schemas are
//     advisory to clients.
//   - Outputs require the governance fields: per-seat provenance, identity caveats, the authority
//     manifest and the requested and executed panel.
//
// schemaconformance_test.go and a wire-level test in mcp_test.go validate every emitted payload
// against these schemas.

// Wait-budget bounds, matching exploremesh. The default is well inside the common 60-second MCP client
// request timeout.
const (
	DefaultWaitSeconds = 25
	MaxWaitSeconds     = 120
)

// MaxAuthorityDocs is the authority engine's document limit, taken from it so the schema's maxItems
// cannot drift. TestAuthoritySchemaBoundMatchesEngineCap checks the emitted schema.
const MaxAuthorityDocs = authority.MaxDocs

// seatAdapterModelProps are the properties every panel seat has, named by identifier only. There is no
// path, args or binary property: configuration is not accepted over MCP.
const seatAdapterModelProps = `
    "adapter": {"type": "string", "description": "An adapter this server was launched with, as reported by the list tool. Never a path or a binary name."},
    "model": {"type": "string", "description": "The exact model identifier this adapter's CLI accepts, passed to it VERBATIM and reported back with modelSource: 'passthrough'. Look the identifier up for your adapter and the license it runs under: this server does not validate it, so a name the provider does not recognise fails in the provider's words once the run starts. Ask verifyReadiness to check it before a full run."}`

// seatSchema is one reviewers[] seat. Effort is part of a reviewer seat's identity.
var seatSchema = fmt.Sprintf(`{
  "type": "object",
  "additionalProperties": false,
  "required": ["adapter", "model"],
  "properties": {%s,
    "effort": {"type": "string", "description": "Optional reasoning-effort label. A different effort is a genuinely different vantage, so it is part of a reviewer seat's identity."}
  }
}`, seatAdapterModelProps)

// roleSeatSchema is a single-role seat (cross_check, verifier, author_remediator). It has no effort
// property: the server refuses one there, and an effort-bearing model identifier goes in model.
var roleSeatSchema = fmt.Sprintf(`{
  "type": "object",
  "additionalProperties": false,
  "required": ["adapter", "model"],
  "description": "A single-role seat. It takes no separate effort (one is refused); name an effort-bearing model identifier in model instead.",
  "properties": {%s
  }
}`, seatAdapterModelProps)

// panelSchema is the panel every call composes. It must name author_remediator, the adjudicating seat
// whose judgment becomes the accepted set.
var panelSchema = fmt.Sprintf(`{
  "type": "object",
  "additionalProperties": false,
  "required": ["reviewers", "author_remediator"],
  "description": "The panel, composed per call from the adapters this server was launched with. reviewers and author_remediator are required; cross_check and verifier run only when named, and a run without them lists them in skippedSteps. remediation_worker is optional: when named, a patch or apply run remediates as a lead/worker team. Composing one persists nothing.",
  "properties": {
    "reviewers": {"type": "array", "minItems": 1, "maxItems": %d, "items": %s, "description": "The ORDERED blind primary seats. Every seat reviews blind and in parallel; agreement is computed BY THE HOST over which seats reported a finding. Two seats with an identical (adapter, model, effort) triple are refused — an identical seat adds no independent vantage and would double-count as agreement."},
    "cross_check": %s,
    "verifier": %s,
    "author_remediator": %s,
    "remediation_worker": %s
  }
}`, review.MaxReviewerSeats, seatSchema, roleSeatSchema, roleSeatSchema, roleSeatSchema, remediationWorkerSeatSchema)

// remediationWorkerSeatSchema is the optional remediation worker: a role seat that drafts each
// remediation for author_remediator to check.
var remediationWorkerSeatSchema = fmt.Sprintf(`{
  "type": "object",
  "additionalProperties": false,
  "required": ["adapter", "model"],
  "description": "Optional. A cheaper model that drafts each remediation of a patch or apply run; author_remediator checks every draft and does the fix itself when the worker cannot. It must differ from author_remediator in adapter or model (an identical seat is refused). A report run writes nothing, so it lists remediation_worker in skippedSteps. Like every role seat it takes no separate effort.",
  "properties": {%s
  }
}`, seatAdapterModelProps)

// authoritySchema is the authority manifest as a caller declares it: exactly one of path or content
// per document, the same declaration as --authority-manifest and ACP's _meta.reviewmesh.authority.
var authoritySchema = fmt.Sprintf(`{
  "type": "array",
  "maxItems": %d,
  "description": "The authority/context documents this review is judged AGAINST — requirements, a design doc, a spec. They are CONTEXT, never targets: never reviewed, never patched, never applied, and never placed in the containment copy. A document is embedded IN FULL or the run fails closed; it is never silently truncated.",
  "items": {
    "type": "object",
    "additionalProperties": false,
    "required": ["name"],
    "properties": {
      "name": {"type": "string", "minLength": 1, "description": "The stable label this document is referred to by, in the prompt and in the inclusion manifest. Unique within one request."},
      "path": {"type": "string", "description": "An ABSOLUTE filesystem path, read root-scoped (a .env or key file is refused, inside a trusted root or not). A relative path is refused (reasonCode scope_call_path_relative) before anything is read: this server shares no working directory with its caller. Exactly one of path/content. Allowed in every mode."},
      "content": {"type": "string", "description": "The document text supplied inline. Exactly one of path/content. REPORT MODE ONLY, and excluded from the host-adjudication prompt: otherwise a client model supplies the intent, its peers find deviations from it, and the host writes the result with no human artifact anywhere in the loop."},
      "mediaType": {"type": "string", "description": "Advisory type (e.g. text/markdown). Recorded in the manifest; never changes how bytes are handled."},
      "expectedHash": {"type": "string", "description": "Pins the document's FULL content (\"sha256:<hex>\"). A mismatch halts — this is what stops a path document changing between a report run and the remediation that acts on it."},
      "completeness": {"type": "string", "enum": ["requireFull", "ranges"], "default": "requireFull", "description": "requireFull: embed the whole document or refuse. ranges: embed exactly the declared byte ranges, recorded as an incomplete inclusion."},
      "ranges": {"type": "array", "items": {"type": "object", "additionalProperties": false, "required": ["start", "end"], "properties": {"start": {"type": "integer", "minimum": 0}, "end": {"type": "integer", "minimum": 0}}}, "description": "Half-open byte ranges [start, end). Required with completeness: ranges."}
    }
  }
}`, MaxAuthorityDocs)

// inlineWorkspaceSchema is content supplied over the wire and materialized into a directory this
// process owns. It needs no declared root, and an inline run can never be remediated.
var inlineWorkspaceSchema = fmt.Sprintf(`{
  "type": "object",
  "minProperties": 1,
  "maxProperties": %d,
  "additionalProperties": {"type": "string", "maxLength": %d},
  "description": "Workspace-relative path → file content, supplied inline. The server materializes it into a private temporary directory, reviews it, and deletes it. It is MODEL-AUTHORED input: results say which input mode was used, and an inline workspace can never be remediated (there is nothing real to write to).",
  "propertyNames": {"pattern": "^[^/\\\\][^\\u0000]*$"}
}`, maxInlineEntries, maxInlineEntryBytes)

// rootsArgSchema is the per-call extra roots argument: directories a call reads beside its workspace,
// the tool-parameter form the MCP roots specification recommends.
const rootsArgSchema = `{
      "type": "array", "minItems": 1, "maxItems": 32,
      "items": {"type": "string", "minLength": 1},
      "description": "Extra ABSOLUTE directories this call reads beside its workspace — for example the project folder holding authority documents while the workspace is a temporary directory. Each follows the same rules as the workspace: absolute, not the filesystem root, a home directory, a system tree or a protected directory, and inside the operator's --root ceiling when one is set."
    }`

// commonReportProps are the run-forming parameters both review tools share.
var commonReportProps = fmt.Sprintf(`
    "roots": %s,
    "panel": %s,
    "authority": %s,
    "waitSeconds": {"type": "integer", "minimum": 1, "maximum": %d, "default": %d, "description": "How long to wait inline for the run. If it finishes in time you get the full result; otherwise you get {runId, state:\"running\"} and poll review_run_status / fetch review_run_result."},
    "maxParallel": {"type": "integer", "minimum": 0, "description": "How many reviewer seats may invoke their model CLI AT ONCE. Omitted or 0: the whole panel runs in parallel. Lower it when the machine cannot host that many provider CLIs at once (each is a real subprocess; a local model also loads weights) or to stay under a provider rate limit. It bounds PARALLELISM only — every seat still reviews, so the findings are unchanged and only the wall clock moves."},
    "callTimeoutSeconds": %s,
    "verifyReadiness": {"type": "boolean", "description": "Before dispatching anything, ask EVERY configured agent whether it can do real work: one bounded, one-token invocation per distinct adapter/model in a throwaway directory, all at once. It catches what a binary check cannot — a CLI that is installed but not logged in, blocked on folder trust, or handed a model the account cannot use — so a panel does not pay for its first seat's full prompt and then halt on its second. It SPENDS one call per agent, which is why it is opt-in; dryRun prices those calls and performs none of them. It cannot establish quota: a usage window can empty between the probe and the call, so quota is reported when it happens (signal 'quota_exhausted') rather than predicted."},
    "dryRun": {"type": "boolean", "description": "Resolve the plan and spend NOTHING. The run convenes no reviewer: it resolves the panel, the authority documents and the static preflight, then stops before the first model call and answers with status 'planned' and a 'shape' object — the seats it would convene, the lanes it would call, and the minimum/maximum model calls it is bounded by. Every configuration error a real run would raise (an unresolvable seat, a duplicate panel identity, a missing binary, more authority documents than the limit) is raised here too, for free. Use it to price a large panel before committing to it. It finds nothing because it looks at nothing: 'findings' is empty for that reason, not because the code is clean."},
    "includeHostReview": {"type": "boolean", "description": "Add a REPORT-ONLY host self-review pass: the author_remediator seat reviews the artifact too, and its findings carry source 'author_self_review'. They are reported and never written (applyable: false), including by a later review_remediate on this run. It spends at least one more model call; dryRun prices it. review_remediate refuses it (reasonCode host_self_review_mode_invalid)."},
    "paths": {"type": "array", "minItems": 1, "items": {"type": "string"}, "description": "Review only these WORKSPACE-RELATIVE paths or globs (the CLI's --path). A directory selects everything under it. An absolute path is refused (reasonCode scope_invalid); each path is judged against this call's roots and the read denylist. A selector that matches NO file is refused (reasonCode scope_selected_nothing) rather than falling back to the whole tree, and an empty array is refused the same way. Several selectors (paths, changedSince, changedVs) select the union of their files."},
    "changedSince": {"type": "string", "description": "Review only files modified within this window (the CLI's --changed-since): a duration (\"2h\", \"90m\") or an RFC3339 timestamp. Works in any directory, including one under no version control. A touched but unchanged file is selected."},
    "changedVs": {"type": "string", "description": "Review only files changed against a version-control baseline (the CLI's --changed-vs): diff (working tree vs HEAD, plus untracked files git does not ignore), staged (the index vs HEAD), or any ref or commit (plus untracked files). Requires a git repository; elsewhere it is refused (reasonCode scope_baseline_unavailable)."},
    "workspaceOverrides": %s,
    "idempotencyKey": {"type": "string", "maxLength": 200, "description": "Optional caller-supplied key. Repeating a call with the same key returns the EXISTING run instead of spending again — use it when retrying after a dropped connection."}`,
	rootsArgSchema, panelSchema, authoritySchema, MaxWaitSeconds, DefaultWaitSeconds, callTimeoutArgSchema, workspaceOverridesArgSchema)

// workspaceOverridesArgSchema is the per-call form of the CLI's `workspace` configuration section.
const workspaceOverridesArgSchema = `{
      "type": "object",
      "additionalProperties": false,
      "properties": {
        "include": {"type": "array", "items": {"type": "string", "minLength": 1}, "description": "WORKSPACE-RELATIVE paths to re-include. Only a path excluded because a component is a generic build or dependency directory name (tmp, node_modules, vendor, dist, build, coverage, .cache) can be re-included, and only that path's subtree: 'internal/build' brings back that directory while a top-level 'build/' stays excluded. An entry naming or inside .git, .aimesh, agent or IDE configuration, an excluded file name or a read-denied path is refused (reasonCode workspace_include_protected)."},
        "exclude": {"type": "array", "items": {"type": "string", "minLength": 1}, "description": "WORKSPACE-RELATIVE paths (directories or files) to exclude as well. It only narrows what reviewers are shown."}
      },
      "description": "Adjust which workspace paths this run excludes, as the CLI's 'workspace' configuration section does. An absolute or escaping entry, or the root itself, is refused (reasonCode workspace_override_path_invalid), and an entry that names nothing under the workspace is refused (reasonCode workspace_override_path_missing), all before any model call. A directory excluded below the workspace root by a generic name is reported in 'withheld' with the setting that brings it back. On review_remediate the source run's overrides always apply: omit this, or pass the same value (anything else is refused, reasonCode workspace_overrides_conflict)."
    }`

// callTimeoutArgSchema is the per-call time limit both review tools take.
var callTimeoutArgSchema = fmt.Sprintf(`{"type": "integer", "minimum": 1, "maximum": %d, "default": %d, "description": "The time limit, in seconds, for EACH single model call of the run. A reviewer seat whose call runs past it is lost to the panel, and any other lane's halts the run; either way the message names this limit and the seat's effort. Raise it for a slow model at high effort. It must not exceed this server's whole-run budget (its --turn-timeout launch flag): a larger value is refused, because the run would be cut off by that budget first. Out-of-range values are refused, never clamped."}`,
	int(calltimeout.Max/time.Second), int(calltimeout.Default/time.Second))

// reportInputSchema is review_report's input. The top-level oneOf chooses workspace or inlineWorkspace,
// re-enforced by the server; panel is required in both.
var reportInputSchema = fmt.Sprintf(`{
  "oneOf": [
    {
      "type": "object",
      "additionalProperties": false,
      "required": ["workspace", "panel"],
      "properties": {
        "workspace": {"type": "string", "minLength": 1, "description": "The ABSOLUTE directory to review. It is this call's root: files outside it (and outside any extra roots) are refused. It may not be the filesystem root, a home directory, a system tree or a protected directory, and it must lie inside the operator's --root ceiling when one is set."},%s
      }
    },
    {
      "type": "object",
      "additionalProperties": false,
      "required": ["inlineWorkspace", "panel"],
      "properties": {
        "inlineWorkspace": %s,%s
      }
    }
  ]
}`, commonReportProps, inlineWorkspaceSchema, commonReportProps)

// remediateInputSchema is review_remediate's input: fromRun plus the workspace that run reviewed. The
// oneOf requires allowWrite: true exactly when output is apply.
var remediateInputSchema = fmt.Sprintf(`{
  "type": "object",
  "additionalProperties": false,
  "required": ["fromRun", "workspace", "output"],
  "description": "Produce or apply the already-adjudicated accepted findings of a prior review_report run. Nothing is re-reviewed and nothing is re-judged. output=patch returns the complete diff and changes no project content; it is available on every server, so an agent can apply the change itself. output=apply writes the live workspace and is available only when the operator launched this server with --allow-writes.",
  "properties": {
    "fromRun": {"type": "string", "minLength": 1, "description": "The runId of a completed review_report run. Its accepted findings are the exact set that is patched or applied, and it is your durable handle: it survives cancellation of this call."},
    "workspace": {"type": "string", "minLength": 1, "description": "The ABSOLUTE workspace the source run reviewed. It locates that run's record, and it must be the same tree the run judged: a different workspace is refused."},
    "output": {"type": "string", "enum": ["patch", "apply"], "description": "patch: produce the complete diff and change no project content. apply: write the changes to the live workspace (requires --allow-writes at launch and allowWrite: true)."},
    "allowWrite": {"type": "boolean", "description": "Required, and literally true, for output=apply: a per-call confirmation that this call writes. Not needed for output=patch."},
    "select": {
      "type": "array",
      "minItems": 1,
      "items": {"type": "string", "minLength": 1},
      "description": "SELECTIVE APPLY. Write only the accepted findings whose HOST-COMPUTED fingerprint is listed. Take the values from review_report's accepted findings — the 'fingerprint' field, NEVER a finding's 'id' (an id is model-authored and is renumbered by the run, so keying a write set on one would let the model steer which finding you selected). Omit this to apply the whole accepted set. An empty array is REFUSED, not treated as 'apply everything'. A fingerprint that names no finding in the source run is dropped and reported in 'selection.unmatched' — nothing is ever fetched from another run. A selection can only NARROW."
    },
    "roots": %s,
    "waitSeconds": {"type": "integer", "minimum": 1, "maximum": %d, "default": %d},
    "callTimeoutSeconds": %s,
    "workspaceOverrides": %s,
    "idempotencyKey": {"type": "string", "maxLength": 200, "description": "Repeating a call with the same key returns the ORIGINAL receipt. A remediation is never applied twice for the same key, and never twice for the same fromRun."}
  },
  "oneOf": [
    {"properties": {"output": {"const": "patch"}}},
    {"required": ["allowWrite"], "properties": {"output": {"const": "apply"}, "allowWrite": {"const": true}}}
  ]
}`, rootsArgSchema, MaxWaitSeconds, DefaultWaitSeconds, callTimeoutArgSchema, workspaceOverridesArgSchema)

const runIDInputSchema = `{
  "type": "object",
  "additionalProperties": false,
  "required": ["runId"],
  "properties": {"runId": {"type": "string", "minLength": 1, "description": "A runId returned by review_report or review_remediate."}}
}`

const emptyInputSchema = `{"type": "object", "additionalProperties": false, "properties": {}}`

// --- output schemas ---

// findingSchema is one adjudicated finding with per-seat provenance. supportingSeats, agreementCount
// and dissentingSeats are computed by the host, not asserted by models. applyable: false marks a
// finding the write-path rule refused (for example one that traces only to authority text), which is
// never written. A seat's identity tier is recorded and never makes a finding unwritable.
const findingSchema = `{
    "type": "array",
    "description": "The adjudicated findings. 'disposition' is the host's DECISION — never infer \"this was fixed\" from a finding's presence.",
    "items": {
      "type": "object",
      "required": ["id", "fingerprint", "severity", "kind", "summary", "disposition"],
      "properties": {
        "id": {"type": "string", "description": "The finding's label. It is MODEL-AUTHORED and is renumbered by the run — never use it as a selector for review_remediate's 'select'. Use 'fingerprint'."},
        "fingerprint": {"type": "string", "description": "The HOST-COMPUTED identity of this finding (the file and a location anchor, hashed; kind is EXCLUDED because it is model-authored and a model relabelling its own finding would otherwise split it in two). The host resolves each location to lines, a name through its one declaration in the file the seats were shown, and findings of one file whose lines overlap share the anchor, so seats that labelled one place differently support one finding. This is the value review_remediate's 'select' takes: a model can change what a fingerprint names only by proposing a different finding, in the open."},
        "alsoReported": {"type": "array", "items": {"type": "string"}, "description": "Titles of other findings merged into this one because they share its fingerprint. Each may be a DIFFERENT problem at the same place: report them alongside the summary, never drop them."},
        "remediation": {"type": "string", "enum": ["fix", "marker", "none"], "description": "What the write path produced for this finding on a patch or apply run: fix = a fix is in the written tree (or in the patch, on a patch run); marker = only a review marker comment, NOT a fix; none = nothing was written. Absent when the finding was not offered a write, as on a report run."},
        "severity": {"type": "string"},
        "kind": {"type": "string"},
        "file": {"type": "string"},
        "location": {"type": "string"},
        "summary": {"type": "string"},
        "disposition": {"type": "string"},
        "sources": {"type": "array", "items": {"type": "string"}},
        "applyable": {"type": "boolean", "description": "Present, and false, ONLY when the write-path rule refused this finding. Its absence does not mean anything was written."},
        "applyRefusalReason": {"type": "string", "enum": ["authority_only", "no_workspace_evidence", "report_only_lane", "protected_path"], "description": "Why the host will not write this finding. The first three describe a finding that was never eligible to be applied; report_only_lane marks one raised or recovered by a report-only pass (the verifier lane, the host self-review, or the final self-critique), which is reported and never written, by this run or a later remediation of it. protected_path is different in kind: the finding targets a path the write denylist protects — either secrets (.env*, .ssh/, key material), .git/ or aimesh's state directory .aimesh/, which nothing unlocks, or agent and IDE client config such as .claude/ and .vscode/, which only an operator --allow-protected-path launch waiver naming that path unlocks and no call parameter can — so it is recorded as refused, every other accepted finding is still applied, and the run reports itself as NOT cleanly successful."},
        "supportingSeats": {
          "type": "array",
          "description": "Which blind seats reported this finding, with the identity tier the HOST verified for each.",
          "items": {"type": "object", "required": ["seatId", "adapter", "model", "identityTier"], "properties": {
            "seatId": {"type": "string"}, "adapter": {"type": "string"}, "model": {"type": "string"}, "identityTier": {"type": "string"}
          }}
        },
        "agreementCount": {"type": "integer", "description": "HOST-computed. Report it as given; never recount the array and never restate it in your own words."},
        "dissentingSeats": {"type": "array", "items": {"type": "string"}, "description": "Seats that RAN successfully and did not report this finding."},
        "distinctModels": {"type": "integer", "description": "How many different MODELS the supporting seats ran. NOT an adjusted agreement figure — agreementCount is unchanged and means what it always meant. This is a count of a different thing: '3 seats, 2 distinct models' states the situation without anyone interpreting a weighting."},
        "agreementIndependence": {"type": "string", "enum": ["distinct_models", "shared_model"], "description": "What those seats were WORTH. shared_model: at least two ran the same model, so their errors correlate and the extra agreement is worth less than the count suggests — it does NOT mean the finding is wrong. Report it alongside agreementCount whenever you surface the count. Only the model STRING is asserted; vendor, base family and weight lineage are not observable here and are deliberately not claimed."},
        "consensus": {"type": "string", "enum": ["unanimous", "majority", "contested"], "description": "What the seats that RAN did with this finding. contested: a minority reported it, or the seats split evenly. A SILENT SEAT IS NOT A SEAT THAT DISAGREED — seats are blind and each reports what IT found, so a seat missing from supportingSeats may have disagreed, may never have reached that file, or may have stopped when its own set stabilized. So contested is NOT evidence against the finding and does NOT make it less likely to be real: it marks the finding a human should read rather than skim. Do NOT drop, deprioritise or soften a contested finding, and do not describe it as disputed. Absent when no panel stood behind the finding, or when fewer than two seats completed."},
        "grounding": {
          "type": "object",
          "required": ["status"],
          "description": "HOST-COMPUTED, by reading files and executing nothing: whether this finding's CITATION points at something that exists. It is NOT a disposition and NOT a verification of the finding. 'grounded' means the file/line/symbol is there; it says nothing about whether the code there does what the finding claims. 'file_missing' means the pointer did not resolve — the finding was still raised, adjudicated and reported, because a reviewer that named the wrong file may have found a real defect one file over. Never drop, reorder or discount a finding on this field.",
          "properties": {
            "file": {"type": "string", "description": "The citation as the finding gave it."},
            "location": {"type": "string", "description": "The location as the finding gave it: a line, a range, a symbol, or free text."},
            "status": {"type": "string", "enum": ["grounded", "no_citation", "file_missing", "line_out_of_range", "symbol_absent", "location_unchecked", "unreadable"], "description": "no_citation: the finding names no file, which is ordinary and not a failure. location_unchecked: the file exists and the location was not in a shape this pass would check — it says nothing either way, and must not be reported as a problem. unreadable: the host could not look, which is a fact about the host, not the finding."},
            "detail": {"type": "string", "description": "What was checked and what happened, in a sentence."},
            "lineCount": {"type": "integer", "description": "The cited file's length when it was read, so a line-range result is checkable rather than asserted."}
          }
        }
      }
    }
  }`

const panelEchoSchema = `{
    "type": "object",
    "required": ["requested", "executed"],
    "description": "The panel as REQUESTED and as EXECUTED. ALWAYS present, and always both halves: a seat that halted is visible only by comparing them.",
    "properties": {
      "requested": {
        "type": "object",
        "required": ["source"],
        "properties": {
          "source": {"type": "string", "enum": ["adhoc"]},
          "reviewers": {"type": "array", "items": {"type": "object"}},
          "cross_check": {"type": "object"},
          "verifier": {"type": "object"},
          "author_remediator": {"type": "object"},
          "remediation_worker": {"type": "object"}
        }
      },
      "executed": {
        "type": "array",
        "description": "One entry per REQUESTED seat, in requested order — including a seat that halted or never started. N seats requested is N seats accounted for.",
        "items": {"type": "object", "required": ["seatId", "adapter", "model", "status"], "properties": {
          "seatId": {"type": "string"}, "index": {"type": "integer"}, "adapter": {"type": "string"},
          "model": {"type": "string"}, "effort": {"type": "string"}, "status": {"type": "string"},
          "rounds": {"type": "integer"}, "findings": {"type": "integer"},
          "identityTier": {"type": "string"}, "reasonCode": {"type": "string"}
        }}
      }
    }
  }`

const identityCaveatsSchema = `{
    "type": "array",
    "description": "Every lane that ran and returned valid output but whose model identity was NOT strongly verified. ALWAYS present; an empty array is the positive statement that every lane was verified. A weak-identity lane is not a peer of a verified one and must not be presented as one.",
    "items": {
      "type": "object",
      "required": ["role", "status"],
      "properties": {
        "role": {"type": "string"}, "adapter": {"type": "string"},
        "requestedModel": {"type": "string"}, "reportedModel": {"type": "string"},
        "evidence": {"type": "string"}, "status": {"type": "string"}
      }
    }
  }`

const authorityManifestSchema = `{
    "type": "array",
    "description": "The INCLUSION MANIFEST: per authority document, the source, the full-content and embedded-content hashes, the byte counts, and whether the inclusion was complete. ALWAYS present (empty when none was declared) — \"which intent was this judged against\" is a governance fact, never an inference from an absent key.",
    "items": {
      "type": "object",
      "required": ["name", "source", "fullHash", "embeddedHash", "complete"],
      "properties": {
        "name": {"type": "string"}, "source": {"type": "string", "enum": ["path", "inline"]},
        "mediaType": {"type": "string"}, "fullHash": {"type": "string"}, "embeddedHash": {"type": "string"},
        "bytesEmbedded": {"type": "integer"}, "bytesTotal": {"type": "integer"}, "complete": {"type": "boolean"},
        "ranges": {"type": "array", "items": {"type": "object"}}
      }
    }
  }`

const withheldSchema = `{
    "type": "array",
    "description": "Files a CONTAINMENT rule kept OUT of the reviewed set. ALWAYS present. A reviewer cannot object to a file it was never shown, so silence about a withheld file is not approval.",
    "items": {"type": "object", "required": ["path", "reason"], "properties": {
      "path": {"type": "string"}, "reason": {"type": "string"}, "rule": {"type": "string"},
      "detail": {"type": "string"}, "stage": {"type": "string", "enum": ["copy", "snippets"]}
    }}
  }`

// groundingSchema is the run-level tally of the non-executing citation check, which is always on. Its
// note is required: the tally says findings point at files, lines or symbols that exist, not that the
// findings are verified.
const groundingSchema = `{
    "type": "object",
    "required": ["checked", "grounded", "unresolved", "note"],
    "description": "What the host could verify about the findings' CITATIONS without executing anything: the cited file exists, the cited lines exist, the named symbol appears. It DROPS AND DOWNGRADES NOTHING — an unresolved citation is a label on a finding that was raised, adjudicated and reported exactly as any other, because a reviewer that named the wrong file may still have found a real defect one file over.",
    "properties": {
      "checked": {"type": "integer", "description": "Findings that carried a citation this pass examined."},
      "grounded": {"type": "integer", "description": "Of those, how many pointed at something that is there."},
      "unresolved": {"type": "integer", "description": "Of those, how many did not. Report this number WITH the note — it is a statement about the pointer, never about whether the finding is correct."},
      "noCitation": {"type": "integer", "description": "Findings naming no file at all. Deliberately not part of 'checked': a finding about the change as a whole has nothing to resolve."},
      "byStatus": {"type": "object", "description": "The breakdown by stable status code: grounded | no_citation | file_missing | line_out_of_range | symbol_absent | location_unchecked | unreadable."},
      "note": {"type": "string", "description": "The fixed sentence stating what grounding does NOT establish. Pass it on whenever you surface the counts."}
    }
  }`

// verificationSchema is the bounded-execution record, present only when the operator supplied commands
// at launch. delta and note are required, because neither a pass nor a failure is a verdict on the
// change or the findings.
//
// The per-command result is inlined at both positions rather than referenced: this object is embedded
// in larger published schemas, where a "#/$defs/..." reference would resolve against their root.
var verificationSchema = fmt.Sprintf(`{
    "type": "object",
    "required": ["commands", "delta", "note"],
    "description": "What the PROJECT'S OWN build/test commands did, on the containment copy, before and after the accepted findings were applied to it. The commands are the operator's own, but the second pass runs them on the edited copy, so they can execute model-authored code there (a remediated test, for example); your working tree is never touched by them. IT GATES NOTHING: the second pass runs after the commit, so a failure structurally cannot have blocked anything, and no finding was dropped, downgraded or reordered by any of this.",
    "properties": {
      "commands": {"type": "array", "items": {"type": "string"}, "description": "The operator's command list, as given, with host paths replaced by <path>."},
      "before": {"type": "array", "items": %s, "description": "The baseline pass, taken on the copy before any edit reached it."},
      "after": {"type": "array", "items": %s, "description": "The second pass, with the edits applied. EMPTY on a report run, which writes nothing and so has no 'after'."},
      "delta": {"type": "string", "enum": ["unchanged_pass", "unchanged_fail", "fixed", "broken", "baseline_only", "not_comparable"], "description": "READ THIS FIRST. Absolute green is not the signal: real repositories routinely have a red suite, so 'unchanged_fail' is an ORDINARY outcome meaning the change did not make things worse. 'broken' is the one worth surfacing — and it still is not a verdict on any finding. 'not_comparable' means a command timed out or could not start, which is a fact about the budget or the host, not about the code."},
      "note": {"type": "string", "description": "The fixed sentence stating both limits. Pass it on whenever you surface the delta."}
    }
  }`, verificationResultSchema, verificationResultSchema)

// verificationResultSchema is one command's outcome in a verification pass.
const verificationResultSchema = `{
        "type": "object",
        "required": ["command", "ok", "exitCode"],
        "properties": {
          "command": {"type": "string"},
          "ok": {"type": "boolean"},
          "exitCode": {"type": "integer"},
          "timedOut": {"type": "boolean", "description": "Present and true only when the command hit its budget. Separate from a failure on purpose — a wall clock is not a defect in the code."},
          "unstartable": {"type": "string", "description": "Present only when the command could not be launched at all. A fact about this host."},
          "durationMs": {"type": "integer"},
          "output": {"type": "string", "description": "The TAIL of the combined streams, bounded. The tail is kept because build tools print their banner first and their error last."}
        }
      }`

// compositionSchema records what the panel was; it is present for any run with a blind panel. Its note
// is required: shared models do not void agreement and distinct models do not prove it.
const compositionSchema = `{
    "type": "object",
    "required": ["seats", "distinctModels", "independence", "note"],
    "description": "What the blind panel WAS: each seat as the operator configured it, and how many distinct models they ran between them. It qualifies every agreementCount in this result WITHOUT changing any of them.",
    "properties": {
      "seats": {"type": "array", "items": {"type": "object"}, "description": "The panel in requested order: seatId, index, adapter, model, effort, and modelSource. modelSource is 'catalog' (a configured model key) or 'passthrough' (the caller composed a seat naming a model the configuration does not define, handed to the adapter verbatim). The ADAPTER is validated fail-closed either way and nothing about a pass-through seat's findings differs — but the configuration cannot describe that model, and whether it exists at all was the provider's answer. A passThroughHint, when present, names the configured key the model most plausibly meant."},
      "distinctModels": {"type": "integer", "description": "How many different models the panel ran between them."},
      "independence": {"type": "string", "enum": ["distinct_models", "shared_model"], "description": "shared_model means at least two seats ran the same model. Agreement between them is real but correlated."},
      "note": {"type": "string", "description": "The fixed sentence stating the limit in both directions. Pass it on whenever you surface an agreement count."}
    }
  }`

// reviewShapeSchema is a dry run's disclosure of what the review would do. It is present exactly when
// status is planned; an empty findings array then means nothing was looked at.
//
// Call counts are a range: a review iterates until adjudication converges, so the floor is unavoidable
// and the ceiling multiplies out every cap.
const reviewShapeSchema = `{
    "type": "object",
    "required": ["mode", "seats", "lanes", "minModelCalls", "maxModelCalls", "payload"],
    "description": "What this run WOULD do. Present only when status is 'planned' (a dryRun call). Every identity here RESOLVED and no adapter was contacted.",
    "properties": {
      "mode": {"type": "string", "description": "The mode that was PRICED — a dry run of an apply run prices an apply run and still writes nothing."},
      "surface": {"type": "string"},
      "seats": {"type": "array", "items": {"type": "object"}, "description": "The blind panel in REQUESTED order: seatId, adapter, model, effort. Every seat runs; maxParallel bounds only how many at once, so shortening this list is the only thing that removes a call."},
      "lanes": {"type": "array", "items": {"type": "object"}, "description": "Every other resolved role. A role ABSENT here is a call this run will not make. An 'execution: host' lane costs no model call only on the fake adapter; on any other adapter it calls that adapter to adjudicate and remediate."},
      "skippedSteps": {"type": "array", "items": {"type": "string", "enum": ["cross_check", "verifier", "remediation_worker"]}, "description": "The optional steps this run will not take: cross_check and verifier because no seat was assigned to them, remediation_worker because it was named on a run that writes nothing. Report them with the result so a thinner review is not mistaken for a full one."},
      "maxParallel": {"type": "integer", "description": "Bounds wall clock, never cost."},
      "callTimeoutSeconds": {"type": "integer", "description": "The per-call limit, in seconds, each model call would run under."},
      "outerCycles": {"type": "integer"},
      "panelRounds": {"type": "integer", "description": "The budget the panel SHARES for one cycle — never a per-seat figure."},
      "minModelCalls": {"type": "integer", "description": "The floor: a run that converges on its first cycle with nothing contested."},
      "maxModelCalls": {"type": "integer", "description": "The ceiling: every configured cap multiplied out. Report the RANGE, not one end of it. Neither bound counts remediation, which adds one call per accepted finding (more with a remediation team)."},
      "readinessProbes": {"type": "integer", "description": "One-token readiness invocations before dispatch, counted in BOTH bounds because a run that enables them cannot make fewer. 0 unless asked for."},
      "writes": {"type": "boolean"},
      "deterministicHost": {"type": "boolean", "description": "The adjudication costs no model call."},
      "payload": {"type": "object", "description": "What every reviewer would be shown: the file count, the total bytes (sent once per seat per round), the full path list, and anything containment withheld."},
      "egress": {"type": "array", "items": {"type": "object"}, "description": "WHERE THE CONTENT WOULD GO, grouped by destination, each with the seats and roles that reach it. 'local: true' means nothing leaves the machine; 'known: false' is a user-defined adapter whose destination this tool cannot state — treat it as leaving. Surface this whenever you report what a run would cost: who receives the code is the other half of that question."}
    }
  }`

// dissentSchema tallies the per-finding consensus labels. Its note is required: a blind seat's silence
// is not a vote against a finding.
const dissentSchema = `{
    "type": "object",
    "required": ["panelled", "unanimous", "majority", "contested", "note"],
    "description": "How much of this result the blind panel agreed on. It qualifies NOTHING away: a contested finding is reported, adjudicated, applyable and counted exactly as a unanimous one is.",
    "properties": {
      "panelled": {"type": "integer", "description": "Findings with a describable panel behind them — the denominator. unanimous + majority + contested equals it."},
      "unanimous": {"type": "integer", "description": "Every seat that completed reported it."},
      "majority": {"type": "integer", "description": "More of the completed seats reported it than did not."},
      "contested": {"type": "integer", "description": "A minority reported it, or the seats split evenly. NOT a count of doubtful findings."},
      "note": {"type": "string", "description": "The fixed sentence stating what a silent seat does and does not mean. Pass it on whenever you surface the contested count."}
    }
  }`

// partialPanelSchema is present only when a capacity failure, such as exhausted quota or a timeout,
// removed a seat and the run continued. Its presence is the signal.
const partialPanelSchema = `{
    "type": "object",
    "required": ["configured", "answered", "lost", "note"],
    "description": "This review ran with FEWER SEATS than were configured. A provider ran out of capacity and the run continued instead of discarding the seats that had already answered — that is a fact about a billing relationship or a clock, never about whether the surviving findings are sound. Read every agreementCount against 'answered', NOT against the panel that was requested.",
    "properties": {
      "configured": {"type": "integer", "description": "Seats the panel was configured with."},
      "answered": {"type": "integer", "description": "Seats that actually produced a result. THIS is the denominator every agreement count in the result is over."},
      "lost": {"type": "array", "items": {"type": "object"}, "description": "Each seat the run continued without: seatId, adapter, model, signal (quota_exhausted | timeout) and its own actionable detail."},
      "note": {"type": "string", "description": "The fixed sentence stating what must not be concluded in either direction — neither that the result is untrustworthy, nor that it is as strong as a full panel's."}
    }
  }`

// scopeSchema is present only when the review was narrowed to part of the tree. Its note is required,
// so a clean result is not read as covering the whole tree.
const scopeSchema = `{
    "type": "object",
    "required": ["selected", "available", "files", "note"],
    "description": "This review was NARROWED: reviewers were shown only the files selected here (any later withheld are listed as withheld). It says NOTHING about the rest of the tree — the absence of a finding elsewhere means nobody looked, not that there is nothing there. Containment is unchanged; scope only decides what was shown.",
    "properties": {
      "selected": {"type": "integer", "description": "Files the scope admitted — what was actually reviewed."},
      "available": {"type": "integer", "description": "Files the tree holds, so the ratio is visible rather than inferred."},
      "paths": {"type": "array", "items": {"type": "string"}, "description": "The explicit paths or globs, as given. Works in any directory."},
      "changedSince": {"type": "string", "description": "The time window, as given (a duration or an RFC3339 stamp). Works in ANY directory, including one under no version control."},
      "vcsRef": {"type": "string", "description": "The version-control baseline, as given (diff | staged | a ref). Available in a repository only — one baseline among several, not the organising idea."},
      "files": {"type": "array", "items": {"type": "string"}, "description": "The selected set, sorted. A selected file that was then withheld (binary, oversized, hardlinked) is on the withheld list, not shown."},
      "note": {"type": "string", "description": "The fixed sentence stating what this review is silent about. Pass it on whenever you report the result."}
    }
  }`

const countsSchema = `{
    "type": "object",
    "required": ["findings", "panelSeats", "panelSeatsCompleted"],
    "description": "HOST-computed totals. A consumer must never recount the arrays and reach a different number.",
    "properties": {
      "findings": {"type": "integer"},
      "bySeverity": {"type": "object"}, "byDisposition": {"type": "object"},
      "identityCaveats": {"type": "integer"}, "withheld": {"type": "integer"},
      "panelSeats": {"type": "integer"}, "panelSeatsCompleted": {"type": "integer"},
      "accepted": {"type": "integer", "description": "Findings in the ACCEPTED set — the exact set review_remediate would write."},
      "quarantined": {"type": "integer", "description": "Findings the write-path rule refused: reportable, never applyable."}
    }
  }`

// haltProps is the taxonomy a domain halt carries in structuredContent with isError: true, never as a
// JSON-RPC error.
const haltProps = `
      "exitCode": {"type": "integer", "description": "The shared aimesh halt taxonomy exit code (2 usage, 3 config, 4 adapter, 5 model/identity, 6 containment, 7 policy/cap, 8 internal)."},
      "haltClass": {"type": "string"},
      "reasonCode": {"type": "string", "description": "The stable machine reason code. Branch on this, never on the message text."},
      "failure": {"type": "object", "description": "The sanitized, capped identification of the failing lane."}`

// reportResultSchema is review_report's outputSchema: a oneOf keyed on state, so governance fields can
// be required where a result exists.
//
// The branches are running, complete, halted and cancelled, each with a const state so exactly one
// matches. cancelled has no result but carries the panel echo and taxonomy. panel is required on
// running, complete and cancelled, since it is known from admission.
var reportResultSchema = fmt.Sprintf(`{
  "oneOf": [
    {
      "type": "object",
      "required": ["runId", "state", "tool", "panel"],
      "description": "The run outlived the inline wait budget. Poll review_run_status, then fetch review_run_result.",
      "properties": {
        "runId": {"type": "string", "description": "Opaque. It names this server's run record; it is never a filesystem path."},
        "state": {"const": "running"},
        "tool": {"const": "review_report"}, "mode": {"type": "string"},
        "waitedSeconds": {"type": "integer"},
        "panel": %s
      }
    },
    {
      "type": "object",
      "required": ["runId", "state", "mode", "status", "findings", "counts", "identityCaveats", "authority", "panel", "withheld"],
      "properties": {
        "runId": {"type": "string"},
        "state": {"const": "complete"},
        "tool": {"type": "string"},
        "mode": {"type": "string", "description": "The EFFECTIVE output mode. review_report is always 'report': it writes nothing."},
        "requestedMode": {"type": "string", "description": "Present only when a policy ceiling narrowed the mode — its presence IS the signal."},
        "status": {"type": "string"},
        "workspaceSource": {"type": "string", "enum": ["path", "inline"], "description": "Whether the reviewed content came from a trusted-root path or was supplied inline by the caller. Findings about model-authored inline content are not findings about the user's files."},
        "remediable": {"type": "boolean", "description": "Whether this run's accepted set can be handed to review_remediate --fromRun."},
        "findings": %s,
        "counts": %s,
        "identityCaveats": %s,
        "authority": %s,
        "withheld": %s,
        "panel": %s,
        "grounding": %s,
        "verification": %s,
        "composition": %s,
        "dissent": %s,
        "partialPanel": %s,
        "scope": %s,
        "shape": %s
      }
    },
    {
      "type": "object",
      "required": ["runId", "state", "exitCode", "haltClass", "reasonCode"],
      "description": "The run FAILED, or was refused before it started. Branch on reasonCode. A refusal that happened before any spend carries the taxonomy and nothing else — there was no panel to echo.",
      "properties": {
        "runId": {"type": "string"},
        "state": {"const": "halted"},
        "tool": {"type": "string"}, "mode": {"type": "string"},
        "panel": %s,
        "identityCaveats": %s,%s
      }
    },
    {
      "type": "object",
      "required": ["runId", "state", "haltClass", "reasonCode", "panel"],
      "description": "The CALLER cancelled (or the session went away) and the run was killed. Nothing failed, and there is no result — but the panel echo and the taxonomy are still owed, because a cancelled review still spent whatever it spent before the cancel.",
      "properties": {
        "runId": {"type": "string"},
        "state": {"const": "cancelled"},
        "tool": {"type": "string"}, "mode": {"type": "string"},
        "waitedSeconds": {"type": "integer"},
        "panel": %s,
        "identityCaveats": %s,%s
      }
    }
  ]
}`, panelEchoSchema, findingSchema, countsSchema, identityCaveatsSchema, authorityManifestSchema,
	withheldSchema, panelEchoSchema, groundingSchema, verificationSchema, compositionSchema, dissentSchema, partialPanelSchema, scopeSchema, reviewShapeSchema,
	panelEchoSchema, identityCaveatsSchema, haltProps,
	panelEchoSchema, identityCaveatsSchema, haltProps)

// The partial-refusal fields, shared by every branch that can carry them. A finding targeting a
// protected path is refused without halting the run.
const (
	applyOutcomeSchema = `{
      "type": "string",
      "enum": ["applied", "partial_refusal", "nothing_applied"],
      "description": "What this write actually did. \"partial_refusal\" means the write COMMITTED and at least one accepted finding was refused because its target is a protected path — the run is not a clean success, and isError is true. \"nothing_applied\" means the write committed and applied nothing (check counts.refused to tell \"nothing to do\" from \"everything refused\"). Absent on results that are not writes."
    }`
	applyCountsSchema = `{
      "type": "object",
      "required": ["applied", "refused"],
      "description": "Host-computed totals for this write. Never recount the arrays and reach a different number.",
      "properties": {
        "applied": {"type": "integer", "description": "Findings whose hunks reached the live tree (apply) or the produced diff (patch)."},
        "refused": {"type": "integer", "description": "Findings refused because their target is a PROTECTED PATH. Greater than zero means this run did not apply everything it was asked to, and isError is true."}
      }
    }`
	refusalsSchema = `{
      "type": "array",
      "description": "The findings refused for a protected path. NOTHING was written to any of these — no call parameter can override the denylist — and every other accepted finding was applied normally. Re-running the same remediation refuses them identically; it is not a retryable failure.",
      "items": {
        "type": "object",
        "required": ["fingerprint", "file", "reason"],
        "properties": {
          "fingerprint": {"type": "string", "description": "The HOST-COMPUTED identity of the finding. It is deliberately not the finding's id: an id is model-authored, and a model that could relabel findings could steer which one a follow-up selection names."},
          "file": {"type": "string"},
          "reason": {"type": "string", "enum": ["protected_path"]}
        }
      }
    }`

	// selectionSchema records a selective apply. All three lists are always present.
	selectionSchema = `{
      "type": "object",
      "description": "What the narrowing 'select' argument did. Present only when 'select' was supplied.",
      "required": ["requested", "matched", "unmatched"],
      "properties": {
        "requested": {"type": "array", "items": {"type": "string"}, "description": "The host-computed fingerprints this call asked to narrow the write set to, trimmed and deduped."},
        "matched": {"type": "array", "items": {"type": "string"}, "description": "Those that named a finding in the source run's accepted set. Only these were considered for writing."},
        "unmatched": {"type": "array", "items": {"type": "string"}, "description": "Those that named NOTHING. They wrote nothing and nothing was fetched for them — a selection can only narrow. If every selector is unmatched the call is REFUSED rather than writing nothing silently."}
      }
    }`
)

// remediateResultSchema is review_remediate's outputSchema. The complete branch is the receipt: what
// was intended, what was written, and whether anything reached the live tree.
var remediateResultSchema = fmt.Sprintf(`{
  "oneOf": [
    {
      "type": "object",
      "required": ["runId", "state", "tool"],
      "properties": {
        "runId": {"type": "string"}, "state": {"const": "running"},
        "tool": {"const": "review_remediate"}, "mode": {"type": "string"}, "waitedSeconds": {"type": "integer"}
      }
    },
    {
      "type": "object",
      "required": ["runId", "state", "mode", "receipt"],
      "properties": {
        "runId": {"type": "string"},
        "state": {"const": "complete"},
        "tool": {"type": "string"},
        "mode": {"type": "string", "enum": ["patch", "apply"]},
        "sourceRunId": {"type": "string", "description": "The review_report run whose accepted set was applied."},
        "outcome": %s,
        "counts": %s,
        "refusals": %s,
        "selection": %s,
        "receipt": {
          "type": "object",
          "required": ["runId", "mode", "status", "intended", "applied", "files", "committed"],
          "description": "The durable answer to \"what did this call actually write\". It is persisted to the run record on every path, including a cancelled call, and is the same object recorded there.",
          "properties": {
            "runId": {"type": "string"}, "sourceRunId": {"type": "string"},
            "mode": {"type": "string"}, "status": {"type": "string", "enum": ["complete", "halted", "cancelled"]},
            "reasonCode": {"type": "string"},
            "baseHashesVerified": {"type": "integer", "description": "How many targeted files were re-verified byte-for-byte against the review that judged them, before the write window opened."},
            "intended": {"type": "array", "description": "The journal: every hunk this call intended to write, recorded BEFORE the first edit was applied. Each carries replacementSha256 — the digest of the text it was about to write, since a byte count identifies nothing.", "items": {"type": "object"}},
            "intentSha256": {"type": "string", "description": "A canonical digest over the WHOLE ordered intent, so this receipt and the run record's journal are tied by value rather than by proximity."},
            "applied": {"type": "array", "items": {"type": "object"}},
            "notApplied": {"type": "array", "items": {"type": "object"}},
            "files": {"type": "array", "items": {"type": "string"}},
            "commitAttempted": {"type": "boolean", "description": "Whether the LIVE commit was entered. With committed:false it distinguishes \"nothing was tried\" from \"something was tried and rolled back\"."},
            "patchArtifact": {"type": "string", "description": "The run-record-relative name of the COMPLETE patch. The content is never inlined: a syntactically valid truncated patch is worse than a reference."},
            "patchSha256": {"type": "string"},
            "patchResource": {"type": "string", "description": "The MCP resource URI of the complete patch — fetch it with resources/read. It is opaque and run-scoped (aimesh://run/<runId>/patch): it names WHAT to fetch, never where it lives, because this surface reports no host paths. The same URI also rides the result as a resource_link content block."},
            "committed": {"type": "boolean", "description": "Whether anything reached the LIVE workspace. Always false in patch mode, and always false for a cancelled call."}
          }
        },
        "verification": %s,
        "withheld": %s
      }
    },
    {
      "type": "object",
      "required": ["runId", "state", "exitCode", "haltClass", "reasonCode"],
      "properties": {
        "runId": {"type": "string"},
        "state": {"const": "halted"},
        "tool": {"type": "string"}, "mode": {"type": "string"},
        "sourceRunId": {"type": "string"},
        "outcome": %s,
        "counts": %s,
        "refusals": %s,
        "selection": %s,
        "verification": %s,
        "receipt": {"type": "object", "description": "Present whenever the write window was reached."},%s
      }
    },
    {
      "type": "object",
      "required": ["runId", "state", "haltClass", "reasonCode"],
      "description": "The CALLER cancelled. 'committed: false' on the receipt is the fact that matters: a cancelled write window never reaches the live workspace.",
      "properties": {
        "runId": {"type": "string"},
        "state": {"const": "cancelled"},
        "tool": {"type": "string"}, "mode": {"type": "string"},
        "waitedSeconds": {"type": "integer"},
        "sourceRunId": {"type": "string"},
        "panel": %s,
        "identityCaveats": %s,
        "receipt": {"type": "object", "description": "Present whenever the write window was reached — including a cancelled call, which is the case a response cannot otherwise report."},%s
      }
    }
  ]
}`,
	applyOutcomeSchema, applyCountsSchema, refusalsSchema, selectionSchema, verificationSchema, withheldSchema,
	applyOutcomeSchema, applyCountsSchema, refusalsSchema, selectionSchema, verificationSchema, haltProps,
	panelEchoSchema, identityCaveatsSchema, haltProps)

// runResultSchema is review_run_result's outputSchema. It is not reportResultSchema, because
// review_run_result returns any run, and a remediation's result is a receipt.
//
// The union is anyOf: the two schemas overlap on shared shapes such as a pre-spend refusal, so oneOf
// would reject valid payloads. Each arm is still an exclusive oneOf over state.
var runResultSchema = fmt.Sprintf(`{
  "description": "The full result of a run: a REVIEW result when the run was started by review_report, or a remediation RECEIPT when it was started by review_remediate. Branch on 'tool' to know which, and on 'state' within it.",
  "anyOf": [%s, %s]
}`, reportResultSchema, remediateResultSchema)

var runStatusSchema = fmt.Sprintf(`{
  "type": "object",
  "required": ["runId", "state"],
  "properties": {
    "runId": {"type": "string"},
    "state": {"type": "string", "enum": ["running", "complete", "halted", "cancelled"]},
    "tool": {"type": "string"}, "mode": {"type": "string"},
    "elapsedSeconds": {"type": "number"},
    "remediable": {"type": "boolean"},
    "outcome": %s,
    "refusedCount": {"type": "integer", "description": "How many findings this write refused for a protected path. A run with state \"complete\" and refusedCount > 0 is NOT a clean success — do not report it as one without fetching review_run_result."}
  }
}`, applyOutcomeSchema)

// listOutputSchema is the sanitized configuration projection, with no binary paths, launch arguments or
// environment.
const listOutputSchema = `{
  "type": "object",
  "required": ["adapters", "modes", "limits", "remediation"],
  "properties": {
    "adapters": {
      "type": "array",
      "description": "The adapters this server was launched with. A panel seat may name only these. An adapter with available: false cannot be used until its CLI can be started; 'reason' says why.",
      "items": {
        "type": "object",
        "required": ["name", "kind", "available"],
        "properties": {
          "name": {"type": "string"}, "displayName": {"type": "string"},
          "kind": {"type": "string", "enum": ["shell", "http", "fake"]},
          "available": {"type": "boolean"},
          "reason": {"type": "string"},
          "source": {"type": "string", "enum": ["flag", "env"], "description": "Where the operator named the adapter."},
          "identityEvidenceCapability": {"type": "string", "description": "The adapter's DECLARED evidence tier — not a live verdict. Proving a model's identity still takes a real call."}
        }
      }
    },
    "modes": {"type": "array", "items": {"type": "string"}},
    "limits": {"type": "object", "description": "Run counters (runsInFlight, runsStarted; informational, since the server bounds no number of runs) and the per-call bounds it enforces: reviewer seats, authority documents, wait time, argument size and the per-turn timeout."},
    "remediation": {
      "type": "object",
      "required": ["writes", "diffAvailable"],
      "description": "Who performs writes on this server.",
      "properties": {
        "writes": {"type": "string", "enum": ["aimesh", "agent"], "description": "aimesh: the operator launched this server with --allow-writes, so review_remediate output=apply writes the workspace. agent: aimesh never changes project content here; apply the diff yourself."},
        "diffAvailable": {"type": "boolean", "description": "Always true: review_remediate output=patch supplies the complete diff on every server."},
        "note": {"type": "string"}
      }
    },
    "roots": {"type": "object", "required": ["ceiling"], "description": "How many --root ceiling directories bound the paths a call may declare (0 = no ceiling). The paths are NOT reported.", "properties": {"ceiling": {"type": "integer"}}}
  }
}`

// doctorOutputSchema is the readiness projection. Every field is a count, enum or boolean, never a
// path.
const doctorOutputSchema = `{
  "type": "object",
  "required": ["ok", "checks", "writes", "diffAvailable", "rootCeiling", "protocolMode", "protocolEra"],
  "properties": {
    "ok": {"type": "boolean", "description": "True when at least one adapter this server was launched with can be started."},
    "checks": {
      "type": "array",
      "items": {"type": "object", "required": ["name", "ok"], "properties": {
        "name": {"type": "string"}, "ok": {"type": "boolean"}, "detail": {"type": "string"}
      }}
    },
    "writes": {"type": "string", "enum": ["aimesh", "agent"], "description": "Who performs writes. aimesh: launched with --allow-writes, so review_remediate output=apply writes the workspace. agent: aimesh never changes project content here; ask for output=patch and apply the diff yourself."},
    "diffAvailable": {"type": "boolean", "description": "Always true: review_remediate output=patch supplies the complete diff on every server."},
    "verify": {"type": "object", "description": "The operator's --verify-cmd grant: how many project build/test commands run on each review's containment copy (0 = none), whether they also run on report runs, and the per-command timeout. The commands themselves are never reported, and their result gates nothing.", "properties": {"commands": {"type": "integer", "minimum": 0}, "baseline": {"type": "boolean"}, "timeoutSeconds": {"type": "integer", "minimum": 0}}},
    "rootCeiling": {"type": "integer", "minimum": 0, "description": "How many --root ceiling directories bound the paths a call may declare. 0 means no ceiling. The paths are never reported."},
    "protocolMode": {
      "type": "string",
      "enum": ["dual", "legacy"],
      "description": "The era posture the OPERATOR launched this process with. dual: it serves whichever MCP era the client opens with — the sessionless 2026-07-28 revision (per-request _meta) or a legacy initialize handshake — and commits to that one era for the life of the process. legacy: it is a pre-2026-07-28 server in every observable respect, server/discover included, which answers with method-not-found. A legacy-mode process is a documented compatibility fallback and is NOT a conformant 2026-07-28 deployment."
    },
    "protocolEra": {
      "type": "string",
      "enum": ["legacy", "modern"],
      "description": "Which revision family is serving THIS request. modern (2026-07-28 and later): stateless, no handshake, and this server emits NO notifications/message at all — the Logging feature is deprecated in that revision and this server writes diagnostics to stderr instead, which is the migration the specification names; use _meta.progressToken for in-flight progress. legacy (2025-06-18 and earlier): the initialize handshake, logging/setLevel and log notifications all behave as they always did."
    },
    "note": {"type": "string"}
  }
}`

// raw compacts a schema literal and panics at startup if it is not valid JSON.
func raw(s string) json.RawMessage {
	if err := json.Unmarshal([]byte(s), new(any)); err != nil {
		panic("mcp: invalid schema literal: " + err.Error())
	}
	return json.RawMessage(s)
}

// instructions is the cross-tool contract sent in initialize.instructions. A client model reads it
// before choosing a tool, so it states the rules no single tool description can, including that this
// server can write.
const instructions = `reviewmesh runs a governed, blind panel of independent models over an artifact and returns a HOST-ADJUDICATED result.

How the tools relate:
- review_report STARTS A REVIEW. It spawns model CLIs and SPENDS MONEY, and it changes no project content. Confirm with the user before repeating one.
- review_remediate acts on a completed review_report run's accepted findings. Pass fromRun (that run's runId) and the absolute workspace it reviewed. output=patch returns the complete diff on every server; output=apply writes the workspace, needs allowWrite: true, and works only when the operator launched this server with --allow-writes. review_doctor reports "writes": "aimesh" when aimesh can apply, or "agent" when you apply the diff yourself.
- Runs are JOB-SHAPED. If a run does not finish within waitSeconds you get {runId, state:"running"} — poll review_run_status, then fetch review_run_result. Do not re-issue the call: pass the same idempotencyKey and you get the existing run back rather than paying twice (and, for remediation, rather than writing twice).
- list and doctor are read-only reporting. Call list FIRST to see which adapters this server was launched with.

Composing a panel:
- Every review composes its own "panel": reviewers[] and author_remediator are required; cross_check and verifier run only when named, and a run without them lists them in skippedSteps. author_remediator is the seat whose adjudication becomes the accepted set, so it is never defaulted.
- remediation_worker is optional: on a patch or apply run it drafts each fix and author_remediator checks it, doing the fix itself when the worker cannot. It must differ from author_remediator, and review_remediate uses the seats of the run it remediates.
- Each seat names an adapter from list and the exact model identifier that adapter's CLI accepts. Look the identifier up for your adapter and the license it runs under; this server passes it through verbatim and does not validate it. Use verifyReadiness to check a model before a full run, and dryRun to price one.

Scope:
- workspace is an ABSOLUTE directory, and it is the call's root. Use roots to add other absolute directories the call reads, such as a project folder holding authority documents. No path may be the filesystem root, a home directory, a system tree or a protected directory, and every path must lie inside the operator's --root ceiling when one is set. Use inlineWorkspace to review content you supply in the call itself.

Rules that matter for how you report a result:
- AGREEMENT COUNTS ARE COMPUTED BY THE HOST over the blind seats. Report them as given. Never recount supportingSeats, and never restate a count in your own words.
- ALWAYS surface the governance block: the per-finding supportingSeats/agreementCount, the identityCaveats, the authority inclusion manifest, the withheld files, and the requested-vs-executed panel. A finding from an unverifiable model must not read like one from a verified model, and a file nobody was shown is not a file nobody objected to.
- A finding with applyable: false is REPORTABLE AND NEVER WRITABLE — the write-path rule refused it (for example, it traces only to authority text). Do not present it as a pending fix. A seat's weak identity never makes a finding unwritable; it is reported in identityCaveats and supportingSeats.
- The authority manifest is what the artifact was judged AGAINST. If an inclusion is incomplete, say so.

Reading a result on MCP 2026-07-28 and later:
- resultType, state and task are THREE DIFFERENT THINGS and two of them are called "complete". resultType describes the REQUEST (the protocol's own field: "complete" means the response carries its final content); state describes the RUN (running / complete / halted / cancelled, inside structuredContent); a task, where one is offered, is a HANDLE to a run and not a state of one. A tool result carrying isError: true is still resultType "complete" — the request completed, the tool failed.
- THIS SERVER EMITS NO PROTOCOL LOG NOTIFICATIONS on this revision. The Logging feature is deprecated as of 2026-07-28 and its named migration for stdio servers is stderr, which is where this server's diagnostics go; setting _meta.io.modelcontextprotocol/logLevel is accepted and ignored rather than rejected. In-flight visibility lives on _meta.progressToken (notifications/progress) and on review_run_status / review_run_result, which are responses. No governance-relevant fact has ever existed only in a log line.

What this server will not do:
- It never changes configuration, and it reads none: its adapters and grants come from its launch arguments, and a call can never introduce an adapter, a binary path or a launch argument.
- It reads only inside the paths a call declares, and never the filesystem root, a home directory, a system tree or a protected path.
- A failed run comes back as a tool result with isError set and a machine-readable {exitCode, haltClass, reasonCode} payload. Branch on reasonCode, not on the message text.`
