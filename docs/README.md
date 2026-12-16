# aimesh documentation

A map of the docs for the [`aimesh`](../README.md) monorepo: the two applications, **reviewmesh** and **exploremesh**, their shared substrate, and the **modelcall** library they invoke models through.

## Start here

1. [`../README.md`](../README.md) — what the monorepo is, the three components, quick start, repository layout.
2. [`architecture.md`](architecture.md) — components, the modelcall import boundary, layering, the halt taxonomy, and exit codes.
3. [`examples.md`](examples.md) — runs you can reproduce with no model and no cost, and [`case-studies/`](case-studies/README.md) — records of real runs, with what their numbers do and do not show.
4. `aimesh agents-md` ([source](../internal/agentguide/AGENTS.md)) — the guide for an agent *driving* aimesh, also served by the `agents_md` MCP tool: composing a panel per call, pricing it with a dry run, reading results honestly. Most usage arrives this way.

## Cross-cutting (all components)

| Doc | Covers |
|---|---|
| [`architecture.md`](architecture.md) | How modelcall, the shared substrate, reviewmesh, and exploremesh fit together; the one-way import boundary; halt classes and exit codes. |
| [`configuration.md`](configuration.md) | Saved (CLI-only) configuration vs MCP/ACP launch configuration, config file locations, resolution precedence, adapters/models, per-app **profiles** (reviewmesh's reviewer panel + lanes; exploremesh's explorers + collator), CLI surface ceilings and capabilities, environment variables. |
| [`security.md`](security.md) | What leaves the machine, containment guarantees, per-call scope, the write grant and supplied diff. |
| [`acp.md`](acp.md) | The ACP surface in **both** apps (`aimesh review acp` / `aimesh explore acp`): launch flags, method mapping, per-turn scope, `_meta` contracts, host-verification procedure. |
| [`mcp.md`](mcp.md) | The MCP surface in **both** apps (`aimesh review mcp` / `aimesh explore mcp`): tools and schemas, the job shape, the error model, the run counters and per-call bounds, the remediation write window, and the CLI/ACP/MCP surface-parity tables. |
| [`glossary.md`](glossary.md) | Terminology across all three components, labeled by owner. |

## modelcall and the shared substrate

modelcall is a separate, zero-dependency library module (`github.com/Tim-Butterfield/modelcall`), consumed by the root module as a published dependency at a released version (no `replace`). So is [modelteam](https://github.com/Tim-Butterfield/modelteam) (`github.com/Tim-Butterfield/modelteam`), which runs a brief through lead and worker models over modelcall; aimesh uses it only for the review remediation team. The substrate both apps share — containment (`internal/workspace`), path confinement (`internal/scope`), the MCP and ACP transports, configuration, doctor, the halt taxonomy (`internal/fault`), audit, and aimesh's identity policy (`internal/identity`) — lives in the root module's `internal/` packages.

| Doc | Covers |
|---|---|
| [`modelcall README`](https://github.com/Tim-Butterfield/modelcall/blob/main/README.md) | The library: the call contract, identity statuses, what each built-in adapter can establish, authority boundaries, HTTP attribution, custom adapters. |
| [`adapters.md`](adapters.md) | Which adapters are available on each surface, naming adapters at launch and path expansion, the adapter contract, per-provider recipes, and how to add a new adapter. |
| [`model-identity.md`](model-identity.md) | Evidence tiers, aimesh's seat policy, and how model identity is judged and recorded. |

**Substrate schemas** (see [`schema/README.md`](schema/README.md) for the full index): `call-status`, `model-verification`, `halt-record`, `doctor-report`, `config`, `effective-config`, `event-log-line`, `edit`.

## reviewmesh — the review app

Package path: `github.com/Tim-Butterfield/aimesh/internal/review` (part of the root module, reached as `aimesh review …`).

| Doc | Covers |
|---|---|
| [`review.md`](review.md) | Commands, quick start, configuration, diagnostic codes, surfaces (CLI, ACP, MCP). |
| [`prompts.md`](prompts.md) | Reviewer/adjudication prompt templates and their JSON result contracts. |
| [`acp.md`](acp.md) | `aimesh review acp` — per-turn scope, mode gating and the write grant, `_meta.reviewmesh` (authority, panel), withheld files. |
| [`mcp.md`](mcp.md) | `aimesh review mcp` — `review_report`, `review_remediate` (supplied diff, `--allow-writes`), staleness, the journal → apply → receipt write window. |

**Review schemas** (see [`schema/README.md`](schema/README.md)): `reviewer-result`, `host-adjudication`, `patch-summary`, `run-state`, `session-update`.

## exploremesh — the exploration app

Package path: `github.com/Tim-Butterfield/aimesh/internal/explore` (part of the root module, reached as `aimesh explore …`).

| Doc | Covers |
|---|---|
| [`explore.md`](explore.md) | The explorer/collator model, the eight exploration **modes**, profiles, commands, quick start, output shape, and evidence export. |
| [`acp.md`](acp.md) | `aimesh explore acp` — the criteria-via-`_meta` contract, panel selection and run capture, the response echo, and the budget caps. |
| [`mcp.md`](mcp.md) | `aimesh explore mcp` — the `explore` tool and its modes, the job shape and run registry, the required governance block, and the per-call bounds. |

exploremesh has no other dedicated docs; it shares `configuration.md`, `architecture.md`, `adapters.md` and `security.md` with the rest of the monorepo. Its payload shapes are defined only in Go — there are no exploremesh files under [`schema/`](schema/).

## Diagrams and schemas

- [`schema/`](schema/) — JSON Schema (Draft 2020-12) definitions for every payload and artifact; see [`schema/README.md`](schema/README.md) for the grouped index.
- [`diagrams/`](diagrams/) — architecture and sequence diagrams (SVG/PlantUML) referenced from the docs above.

## Go API reference

For exported types and function signatures, use `go doc` — it is always in sync with the code:

```bash
go doc -all github.com/Tim-Butterfield/modelcall   # the library contract; likewise …/shell, …/httpapi, …/acpagent
go doc -all ./internal/identity          # from the repo root, one application package at a time
```
