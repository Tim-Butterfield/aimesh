# Architecture

`aimesh` is one application with two domains — review and explore — built on aimesh's own internal
substrate and on two libraries: [modelcall](https://github.com/Tim-Butterfield/modelcall/blob/main/README.md), which invokes models and judges
which model answered, and [modelteam](https://github.com/Tim-Butterfield/modelteam), which sequences a
lead model and worker models over modelcall and which review uses only for its remediation team. This
document describes how they fit together, the boundary that keeps modelcall independent, and the
governance model the domains share.

## Components and dependency direction

```
        ┌──────────────────┐   ┌───────────────────┐
        │ internal/review  │   │ internal/explore  │   the two domains (own model, pipeline, surfaces)
        └────────┬─────────┘   └─────────┬─────────┘
                 │ imports                │ imports
                 └───────────┬────────────┘
                             ▼
          ┌──────────────────────────────────────────┐
          │ aimesh substrate (internal/…)            │   containment, scope, identity policy, MCP/ACP
          │ workspace, scope, identity, mcp, acp,    │   transports, halts, audit, config, doctor
          │ fault, audit, config, doctor, …          │
          └────────────────────┬─────────────────────┘
                               │ imports
                               ▼
                    ┌──────────────────────┐
                    │      modelteam       │       lead/worker sequencing over modelcall
                    └──────────┬───────────┘       (imported by review's remediation only)
                               │ imports
                               ▼
                    ┌──────────────────────┐
                    │      modelcall       │       model invocation + identity judgement
                    └──────────────────────┘       (separate module, standard library only)
```

Everything except the review remediation team imports modelcall directly; the diagram places
modelteam between the two because it is built only on modelcall and knows nothing of aimesh.

- **modelcall** — a standalone, zero-dependency Go library: the call contract, the shell, HTTP and
  ACP-client adapters, and the single identity judge. It knows nothing about reviews, explorations,
  containment or aimesh's configuration.
- **modelteam** — a standalone Go library that depends only on the standard library and modelcall. It
  runs one brief through a lead and tiers of workers: workers draft, the lead checks, and the lead takes
  over when the workers fail. Review uses it only when a run names a `remediation_worker`
  ([review.md → The remediation team](review.md#the-remediation-team)); every policy (containment,
  identity halts, recording) stays in aimesh, in the hooks modelteam calls around each model call.
- **aimesh substrate** — internal packages both domains use: containment copies, root confinement, the
  seat identity policy and wire vocabulary, the MCP and ACP server transports, the halt taxonomy, audit,
  configuration and readiness checks.
- **review** / **explore** — the two domains, under `internal/`. Each owns its domain model and its
  surfaces (CLI, ACP, MCP). `internal/cli` is the root CLI that dispatches to them, and `cmd/aimesh` is
  the single binary.

The repository has two Go modules joined by `go.work`, and depends on modelcall and modelteam as
published modules:

| Module | Location | Import path |
|---|---|---|
| aimesh | `.` | `github.com/Tim-Butterfield/aimesh` |
| scripts (tooling) | `scripts/` | `github.com/Tim-Butterfield/aimesh/scripts` |
| modelcall | [its own repository](https://github.com/Tim-Butterfield/modelcall) | `github.com/Tim-Butterfield/modelcall` |
| modelteam | [its own repository](https://github.com/Tim-Butterfield/modelteam) | `github.com/Tim-Butterfield/modelteam` |

The aimesh module requires released modelcall and modelteam versions, so a build inside or outside the
workspace (`GOWORK=off`) uses the same source. `make boundary-check` applies the rules below to
modelcall only.

aimesh takes the set of adapters from modelcall's registries (`shell.Recipes()`, `httpapi.Recipes()`)
at run time. The review adapter catalog, the MCP/ACP `--adapter` validation, doctor and both apps'
adapter labels (`internal/adapterinfo`) all derive from them, so a modelcall release that adds an
adapter needs no aimesh change.

## The modelcall boundary

The dependency direction is one-way and **enforced by `make boundary-check`** (`scripts/boundarycheck`,
run against the modelcall source the build resolves, and failing when it cannot locate it;
part of the standard gate, which CI runs on every push to `main` and every pull request). It fails the
build on:

1. any reverse import — modelcall importing any aimesh package;
2. any third-party dependency of modelcall, test dependencies included — the library depends on the
   standard library and its own packages only;
3. any `net/http` dependency inside modelcall, with one exception: `modelcall/httpapi`, the
   [hosted-API adapter](adapters.md#hosted-api-adapters), may depend on `net/http` as a **client**. Any
   other modelcall package that depends on it fails — including one that imports `httpapi`, so the
   dependency cannot spread — and `httpapi` itself fails if a non-test file uses a serving identifier
   (`ListenAndServe`, `Handler`, `ServeMux`, …). modelcall serves nothing;
4. any import between `internal/review` and `internal/explore`, test files included;
5. any app-domain vocabulary in a modelcall **exported** identifier — a denylist (`review`, `reviewer`,
   `finding`, `remediation`, `lane`, `roster`, `explorer`, `collator`, `synthesis`, `task`,
   `reviewmesh`, `exploremesh`) matched as whole camelCase or underscore-separated words: **exported
   identifiers** fail, comments in non-test files warn, and test files are skipped;
6. a `SUNSET-PATH` marker that does not cite its removal task id.

**Protocol exemptions to the denylist (rule 5).** A denylisted word is sometimes the word an *external
standard* uses for the thing the code implements. `scripts/boundarycheck/main.go` therefore carries
`protocolExemptions`, keyed by **(package-path prefix, term)** and never by term alone, so the same word
keeps failing everywhere else in modelcall. There are none. **Adding an entry is a boundary decision,
not a lint tweak**: it requires an external specification that names the term, and it must be scoped
to the narrowest package implementing that specification.

## modelcall packages

| Package | Responsibility |
|---|---|
| `modelcall` | The contract: `Call` (model, match constraint, effort, prompt, working directory), `Result`, the opaque judged `Identity`, the `Adapter` interface and its optional capabilities, the judge `Finish`, and the entry point `Invoke`. |
| `modelcall/shell` | The recipe-driven CLI adapter and the built-in CLI recipes (`shell.Recipes()`). |
| `modelcall/httpapi` | The hosted-API adapter: the built-in presets (`httpapi.Recipes()`) and `OpenAICompatible` for any compatible server. |
| `modelcall/acpagent` | The experimental generic ACP-client adapter. |
| `modelcall/modelcalltest` | A scripted fake adapter and an adapter conformance check. |

Failure classification (`login_required`, `folder_trust`, `model_invalid`, `update_prompt`,
`quota_exhausted`, `timeout`) happens inside the adapters and surfaces as `Result.Signal`; its
heuristics are internal to modelcall. See [adapters.md](adapters.md) and
[model-identity.md](model-identity.md).

## aimesh substrate packages

| Package | Responsibility |
|---|---|
| `internal/identity` | The seat policy (`Constraint`: which configured model names are exact and which are selectors) and the wire vocabulary (evidence tiers and verification statuses) recorded in run files and schemas. |
| `internal/workspace` | Containment: isolated copies, edit apply/diff/commit, mutation detection (M5). File I/O runs through `os.Root` handles bound to the approved directory. |
| `internal/scope` | Fail-closed **root confinement**: the one path resolver every surface funnels through — allowed roots, resolved-path canonicalization, the read/write denylist (secrets, `.git` and aimesh's state directory absolute; agent and IDE configuration waivable per path only by the operator's `--allow-protected-path <path>`), and the machine reason codes a refusal carries (M6). |
| `internal/config` | The governed config store (atomic write, patch apply, injected validator). |
| `internal/config/adapterlocations` | The **shared** adapter configuration both domains read: `adapters.<n>.path` binary-path overrides for code-owned recipes, plus user-defined `acpAdapters` ACP instances, under `~/.aimesh/adapters.yaml` (user + root-anchored project scope, compare-and-swap writes). |
| `internal/localstate` | VCS-root discovery and the local, VCS-excluded `.aimesh/` state directory (`aimesh init`). |
| `internal/doctor` | Readiness primitives (adapter probes, writable-dir checks). |
| `internal/launchflags` | The MCP/ACP launch configuration: `--adapter` / `AIMESH_ADAPTERS`, validated against the built-in recipes. |
| `internal/httpident` | How aimesh identifies itself to hosted APIs: its OpenRouter attribution and its User-Agent. |
| `internal/acp` | The ACP server transport (JSON-RPC framing, session store). |
| `internal/mcp` | The MCP (Model Context Protocol) stdio transport over the `internal/acp` framing. **These servers are DUAL-ERA.** A process serves one of two protocol families and commits to it with an atomic latch on the first request; `--protocol dual\|legacy` sets the launch posture (default `dual`). See [mcp.md § The two eras](mcp.md#the-two-eras-and-how-a-request-picks-one) and [§ Conformance](mcp.md#conformance). **LEGACY (`2025-06-18`, `2025-03-26`, `2024-11-05`) — session-based.** *Client → server:* lifecycle (`initialize` + `notifications/initialized`) with protocolVersion negotiation, `tools/list` with cursor paging, `tools/call`, progress (only with a caller-supplied token), cancellation by request id, `ping`, `logging/setLevel`, and `resources/list` + `resources/read` + `resources/templates/list` (declared only when an application supplies a `ResourceProvider`). *Server → client (**legacy only**):* outgoing requests with namespaced ids, a pending table, response routing in the read loop, a per-request deadline and cancellation safety — which is what makes `roots/list` (and its `list_changed` re-fetch) possible at all; the answer is handed to the application through `OnRoots` and the transport itself has no opinion about it. `2026-07-28` forbids a server to write a JSON-RPC *request* to stdout, so `Server.Request` refuses there with `ErrModernEra` and a modern client narrows the server through the `roots` **tool argument** instead. **MODERN (`2026-07-28`) — sessionless.** `server/discover` (mandatory); the per-request protocol context in `_meta` (`io.modelcontextprotocol/protocolVersion` and `clientCapabilities` required, `clientInfo` and `logLevel` optional, plus the unprefixed OpenTelemetry `traceparent`/`tracestate`/`baggage`, carried and never interpreted); the era latch; a result envelope carrying `resultType`, the `ttlMs`/`cacheScope` caching hints on the six cacheable operations, and `_meta.io.modelcontextprotocol/serverInfo`; content-addressed resource URIs; and the opt-in `io.modelcontextprotocol/tasks` extension. **What the modern era deliberately does NOT do:** `ping` and `logging/setLevel` are **removed** (both answer `-32601` with a message naming the replacement); the Logging *feature* is deprecated there and its named stdio migration is stderr, so this transport emits **no `notifications/message` at all** on that era and advertises no `logging` capability; and there are no server-initiated requests. Also an opt-in send-time check that a result's `structuredContent` satisfies its tool's declared `outputSchema`, and `RunStore` — an opaquely-addressed (`aimesh://run/<runId>/<artifact>`) publisher for run artifacts that resolves registrations, never caller-supplied paths. It knows no tools — each domain registers its own with JSON Schemas and handlers. |
| `internal/audit` | Run directories, event logs, per-call records. |
| `internal/fault` | The halt/fault taxonomy, exit codes and reason codes. |
| `internal/jsonschema` | A dependency-free draft-2020-12 **subset** validator, used to hold declared schemas (MCP `outputSchema`, `docs/schema/`) to what the code emits: in both domains' conformance tests and in `internal/mcp`'s opt-in send-time check. Nothing relies on it to decide whether untrusted input is acceptable. |

`internal/config/adapterlocations` + `internal/localstate` are the **shared adapter substrate**: where a
binary lives, and where local state goes, are the same questions in both domains, so they are answered
once and read identically by review and explore.

## The application pattern

Both domains follow the same layered shape (an IDesign volatility-based decomposition): **Clients**
(CLI / ACP / MCP surfaces) → **Managers** (the write/decision authority) → **Engines** (stateless
algorithms) → the substrate and modelcall (adapters, workspace, config, audit) → **Resources**.
Capability is added by *re-composing* the same components — a new adapter behind the existing
contract, a new surface, a new sequence — not by adding structural layers.

- **review** composes them into the review domain: an ordered **blind reviewer panel** (1..16 seats) plus the single-slot cross_check/verifier/author_remediator roles and the optional remediation_worker, a `Finding` schema, and a blind-panel → adjudicate → cross-check → verify → remediate pipeline. Reviewers work on a containment copy; the host is the only writer. Its surfaces are the CLI, an ACP agent (`aimesh review acp`), an MCP server (`aimesh review mcp` — `review_report` and `review_remediate`, which supplies the diff on every server and writes the workspace only when the operator launched with `--allow-writes`). See [review.md](review.md).
- **explore** composes them into the exploration domain: named **profiles** of ordered explorers + one collator, a byte-identical explorer payload, and an app-owned **mode** registry that selects what one run means — from the default `map` synthesis through `catalog`/`challenge`/`shortlist`/`ai-collab` (emergent space: the explorers author the entities, so any cross-explorer grouping goes through a recorded, append-only **canonicalization** ledger) to `compare`/`forecast` (fixed space: the user declares the universe up front, so no canonicalizer runs and the host computes the whole result). Counts, rankings and pooled numbers are computed by the **host**, never asserted by a model. Its surfaces are the CLI, an ACP agent (`aimesh explore acp`), an MCP server (`aimesh explore mcp` — job-shaped tools, per-call limits on panel size and arguments, and a governance block that the declared output schema makes `required`). It has no workspace and no patch/apply, so it never edits a file the user owns; the two things it does write are its own run artifacts (under `$EXPLOREMESH_ARTIFACT_DIR` — by default the project-local `.aimesh/explore/runs/` when one exists, else the OS temp dir) and, only on an explicit `aimesh explore export --sqlite <path>`, the derived evidence database — whose destination is scope-resolved, denylisted, no-clobber-gated behind `--force` and published by an atomic rename. See [explore.md](explore.md).

The three run-capable surfaces are held to a **surface-parity invariant**: every run-forming capability — mode and mode params, panel composition by identifier, prior context, run capture — is expressible on all of them with identical fail-closed semantics. Transport mechanics (flags vs `_meta` vs tool params; the MCP job shape) may differ, and so may the **configuration source**: the CLI reads saved configuration (profiles, the model catalog, adapter locations, write-authority ceilings), while the MCP and ACP servers read none and take their **launch configuration** — the adapters they may use, the `--allow-writes` grant, an optional `--root` ceiling — from the arguments in the host's server configuration, with each call composing its panel and declaring its scope. See [mcp.md](mcp.md).

## Governance model

The guarantees that hold for every model call, in both domains:

- **Judged identity, never silently substituted.** Every call is judged by modelcall from the evidence
  its adapter can produce, under aimesh's seat policy, and recorded with its evidence tier and status.
  A **proven mismatch** — proving evidence that another model served the call — fails the call and
  halts the run (review Class E, explore a model fault; exit 5). Anything weaker is recorded as a
  caveat and never drops, downgrades or reorders a response. See [model-identity.md](model-identity.md).
- **Containment.** Review models operate on isolated copies; only the host applies edits; any mutation
  of the isolated copy is detected (M5). modelcall itself does not sandbox: model CLIs run as the user,
  and their read-only modes are requested, not enforced.
- **One governed write path.** All config writes go through `internal/config`'s store; there is no
  bypass.

## Halt taxonomy

Every failure maps to a documented class with a deterministic process exit code.

**Both domains share this table.** review and explore map an error to an exit code the same way and at
the same place: the error carries its class (`internal/fault`), and the CLI's print boundary reads it.
Neither surface invents a code, and an unclassified error is reported honestly as `8` (internal) rather
than being folded into a neighbouring class. This is a *surface-parity invariant* — a script that
branches on explore's exit codes branches on review's the same way.

| Class | Meaning | Exit |
|---|---|---|
| — | success | 0 |
| (gating) | findings, with `--fail-on-findings`/`--ci` | 1 |
| (usage) | bad invocation | 2 |
| Class A | adapter/auth/binary problem (CLI not found, non-zero exit) | 4 |
| Class B/C | provider quota / capacity *(reserved)* | — |
| Class D | requested model unavailable: the executor does not offer it and refused before the prompt (`model_unavailable`) | 5 |
| Class E | proven model identity mismatch | 5 |
| Class F | adapter invocation failure (8) or cancellation (7, a policy halt). A blind reviewer seat whose call fails with the `timeout` or `quota_exhausted` signal is recorded with its class but does not halt: it is a [capacity loss](review.md#when-a-provider-runs-out-capacity-is-not-integrity) disclosed in `partialPanel` | 8 / 7 |
| Class G | output not parseable as schema-valid JSON (after one retry) | 8 |
| M5 | containment breach (isolated copy modified) | 6 |
| M6 | scope refusal: a read or write **outside the allowed roots**, or a denylisted path refused outright (e.g. `scope_read_denied` on an authority document, or an `explore export` destination). A remediation target on the write denylist is a [recorded refusal](#exit-7-without-a-halt-the-protected-path-refusal) (exit 7), not M6 | 6 |
| (config) | configuration error | 3 |
| (policy) | policy/capability cap exceeded, **or a completed apply that refused a protected-path finding** | 7 |
| (internal) | internal error | 8 |

(M1–M4 are reserved mechanical-hook codes for future cross-model verification phases.)

### Exit 7 without a halt: the protected-path refusal

One case exits 7 **without halting**, and it is stated here rather than discovered.

A finding whose target resolves to a **protected path** (`internal/scope`'s write denylist: secrets
such as `.env*` and key material, `.git/` and `.aimesh/`, which nothing unlocks, and agent and IDE
client config, which only an operator waiver naming the path, `--allow-protected-path`, unlocks) is a **recorded refusal**: nothing is
written to it, the finding is marked `applyable: false` with `applyRefusalReason: "protected_path"`, the
remaining findings are applied normally, and the refusal is surfaced as a first-class fact. Halting
the whole run instead would discard every *other* accepted finding in a paid run, and a caller who
did not already know which finding was protected would have to burn a run to find out.

Surfaced, because a *silent* skip letting a run report success would be a write outcome nobody could
see. Every surface therefore reports the run as **not cleanly successful**:

| Surface | Coarse "not clean" signal | Structured detail |
|---|---|---|
| CLI | **exit 7**, reason `apply_refused_protected_path` | `outcome`, `counts.applied`/`counts.refused` and `refusals[]` in the `--json` projection |
| MCP | `isError: true` on a `state: "complete"` result | `outcome: "partial_refusal"`, `counts.refused`, `refusals[]`; `review_run_status` repeats `outcome` + `refusedCount` |
| ACP | `stopReason: "refusal"` | `_meta.reviewmesh.{outcome, applied, refused, refusals}` |

Two consequences, both deliberate:

- **No halt record is written.** There was no halt; the run completed and the commit succeeded. A
  reader who expects "exit 7 ⇒ `halt-record.json`" will be surprised exactly once.
- **Exit 6 is wrong for this case and is not used.** Exit 6 means a containment *breach* (M5) or a
  scope refusal that halts the run (M6). Nothing was breached and nothing halted — the denylist held,
  which is precisely why the finding was refused.

The other two refusal reasons (`authority_only`, `no_workspace_evidence`)
continue to exit **0**: they describe findings that were never eligible to be applied, not a finding
the model targeted at a path we refuse to touch.

## Diagrams

`docs/diagrams/` holds the review domain's static architecture, activity and call-chain diagrams (`static-architecture.svg`, `activity-review.svg`, `call-chain.svg`). They depict the review domain's internal layering, which is the reference shape both domains follow.

## Further reading

- [modelcall README](https://github.com/Tim-Butterfield/modelcall/blob/main/README.md) — the library: identity, what each adapter can establish, authority boundaries
- [configuration.md](configuration.md) — config files, precedence, per-app profiles, surface ceilings
- [mcp.md](mcp.md) — the MCP surface in **both** domains: the two protocol eras, tools, schemas, the job shape and the tasks extension, error model, per-call limits
- [adapters.md](adapters.md) — the adapter contract and per-provider recipes
- [model-identity.md](model-identity.md) — the seat policy, evidence tiers and capture
- [security.md](security.md) — data flow, containment
- [glossary.md](glossary.md) — terminology
- [../CONTRIBUTING.md](../CONTRIBUTING.md) — build, gate, and the boundary in practice
