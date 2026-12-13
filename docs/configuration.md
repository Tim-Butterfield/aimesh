# Configuration

`aimesh` is two application domains — [reviewmesh](../internal/review/) (review) and [exploremesh](../internal/explore/) (exploration/research) — over aimesh's own internal substrate and the [modelcall](https://github.com/Tim-Butterfield/modelcall/blob/main/README.md) model-calling library. modelcall reads no configuration at all; everything below is aimesh's. Configuration is split by ownership even though most of it lands in one file per app:

- **`internal/config`** owns the domain-free config **store** — atomic writes, YAML/JSON parsing, and validated patch application. It never learns an app's schema; each app injects its own validator.
- **reviewmesh** owns its own typed schema and file layout (adapters, model catalog, profiles, lanes, surface defaults, the review loop's iteration caps) on top of that store.
- **exploremesh** owns a separate schema — named **profiles**, each an ordered explorer set + one collator + an optional default mode — persisted to `~/.aimesh/explore/profiles.yaml`. An explicit `--roster <file>` per invocation is still supported.
- **Adapter binary paths and user-defined ACP instances are SHARED** between the two apps in `~/.aimesh/adapters.yaml` — see [the shared `~/.aimesh` layout](#the-shared-aimesh-layout-shipped) below.

This page documents **current behavior**.

## Saved configuration is CLI-only

Everything below — the review `config.yaml` layers, explore `profiles.yaml`, and the shared
`adapters.yaml`, at user and project scope — is read by the **CLI** surfaces (`aimesh review …`,
`aimesh explore …`, `doctor`, `list`, `setup`). The **MCP and ACP servers read none of it**. They are
configured entirely by their launch arguments, which live in the host's own configuration (an IDE's or
agent's MCP server entry), plus what each call declares:

| Launch argument | Meaning |
|---|---|
| `--adapter <name>[=<path>]` (repeatable) or `AIMESH_ADAPTERS` | the only adapters a call may use; see [adapters.md → Which adapters are available where](adapters.md#which-adapters-are-available-where) |
| `--allow-writes` | review may apply accepted findings to a workspace; without it the diff is supplied and the agent applies it |
| `--root <dir>` (repeatable, optional) | a ceiling every path a call declares must lie inside |
| `--allow-broad-root`, `--allow-protected-path`, `--verify-cmd`, `--turn-timeout`, `--wait-seconds`, `--protocol`, `--framing`, `--no-capture` | operator waivers and budgets, as documented in [mcp.md](mcp.md) and [acp.md](acp.md) |

```json
{
  "mcpServers": {
    "aimesh": {
      "command": "aimesh",
      "args": ["mcp", "--adapter", "claude-code", "--adapter", "devin-cli=%LOCALAPPDATA%\\devin\\cli\\bin\\devin.exe"]
    }
  }
}
```

aimesh never edits a host's configuration file; the host's agent or the user does. A workspace's
`.aimesh/` directory may still hold run records for an MCP/ACP run, but it is never read as
configuration. Panels, models and scope are per call.

## reviewmesh: file locations & precedence

Resolution order, highest priority first:

1. **Invocation override** — values passed per run (CLI flags such as `--set`, or `--config <path>`).
2. **Project-local config** — `./.aimesh/review/config.yaml` in the working directory. Optional and override-only (a project-specific profile, a project default profile, per-project lane/model choices). Not required for normal use.
3. **User/global config** — `~/.aimesh/review/config.yaml` (Windows: `%USERPROFILE%\.aimesh\review\config.yaml`). This is the normal home for personal defaults — a preferred profile, personal model/role choices. (Adapter **binary paths** are not here: they live in the shared `~/.aimesh/adapters.yaml`, which overlays this file's `adapters` section — see [the shared layout](#the-shared-aimesh-layout-shipped).)
4. **Shipped defaults** — built into the binary.

`LoadLayered` composes exactly this order: shipped ← user/global ← project ← explicit `--config`. The user and project layers are each optional — a missing one is not an error. `aimesh review setup` defaults to `--scope user` (writes `~/.aimesh/review/config.yaml`); `--scope project` writes `./.aimesh/review/config.yaml`. `aimesh review doctor` reports which layers were loaded. `AIMESH_HOME` overrides the user/global base directory (used by tests and for hermetic runs, so tests never touch a real home directory).

Within `~/.aimesh/review/` (and `./.aimesh/review/`), the config file is looked up as `config.yaml`, then `config.yml`, then a legacy `config.json` — YAML is written by `setup`, but a hand-authored or older `config.json` is still read for compatibility.

Overrides apply at field granularity — override just the reviewer's model or just the cross-check's adapter, and inherit everything else.

## Config sections, by owner

The single `config.yaml` file contains sections owned by different layers of the codebase:

**Adapter and model sections** (adapters, models):

| Section | Contents |
|---|---|
| `adapters` | Per-adapter capabilities: `path` (binary location when not on `PATH` — sourced from the shared `.aimesh/adapters.yaml`, see below), `modelIdentity` (accepted and ignored: the identity capability `list` and the MCP inventory report is derived from the adapter's code — its recipe's declared evidence, or `invocation_tag` for an ACP instance), `enabled`. The probe command, argv, and identity extraction are **code-owned** (the modelcall shell recipe, the hosted-API recipe, or the generic ACP adapter), not configurable. |
| `modelCatalog` | Canonical model profiles: `provider`, `runtime` (only the literal `local` is read — it is what marks an entry as on-machine for the Privacy view; any other value, including `cloud`, is inert), `canonicalModel`, `effort`, `displayName`, `authoritative`, `adapterDefault` (this entry is an adapter's fallback default, not a saved model preset), and an `adapters:` map giving each adapter's `modelArg` (+ optional per-adapter `effort`). **`authoritative` does not gate the host role.** Despite the name, nothing in resolution consults it: it is read only by the setup housekeeping flows, where — together with `adapterDefault` — it marks an entry as shipped or hand-authored and therefore **protected** from saved-model overwrite and generated-key cleanup. Every seeded entry (including `ollama-local`) sets it `true`. Which model fills the host role is decided by the profile's `lanes.author_remediator`, and by nothing else. |

**reviewmesh-owned sections** (the review domain — lanes, roles, findings, the review loop):

| Section | Contents |
|---|---|
| `profiles` | Named, selectable bundles of the ordered `reviewers` panel (the blind primary stage) plus the single-slot `lanes` (role → adapter/model assignment) and an `adapterPreference`. `defaultProfile` names the one used when nothing is selected. See [Profiles and the reviewer panel](#profiles-and-the-reviewer-panel). |
| `review` | Iteration/convergence: `maxInnerIterations` (default **4** — stabilization rounds per reviewer seat per outer cycle), `maxOuterCycles` (default **3** — full outer cycles of panel → adjudicate → optional `cross_check`/`verifier` → remediate; see the [glossary](glossary.md)), and `maxPanelRounds` (optional — the ceiling on the TOTAL blind-primary rounds one outer cycle may spend across ALL seats). All are enforced by the review loop. |
| `surfaces` | Per-surface write-authority policy: `defaultModeBySurface` and `degradeWhenModeUnavailable`. See [Surface ceilings](#surface-ceilings). |
| `workspace` | Per-repository adjustments to what a review shows: `include` (re-include a path excluded only by a generic build or dependency directory name) and `exclude` (add exclusions). See [Workspace exclusions](#workspace-exclusions). |

### Workspace exclusions

```yaml
# .aimesh/review/config.yaml
workspace:
  include: [internal/build]
  exclude: [testdata/large]
```

Both lists hold workspace-relative paths, one directory (meaning its subtree) or file each.

- **`include`** lifts the generic directory names `tmp`, `node_modules`, `vendor`, `dist`, `build`,
  `coverage` and `.cache` on the named path only: `internal/build` is reviewed while a top-level
  `build/` stays excluded. It never lifts a protected name (`.git`, `.aimesh`, the agent and IDE
  configuration directories, `.mcp.json`, `claude_desktop_config.json`) or a secret, including one
  nested inside the included subtree.
- **`exclude`** keeps a path from every reviewer. It can only narrow.

A layer whose entry is absolute, escapes the root, names the root, or includes a protected or secret
path is refused when it loads (exit 3) with the entry's reason code (`workspace_override_path_invalid`
or `workspace_include_protected`). An entry that does not exist is refused when a run starts
(`workspace_override_path_missing`, exit 2). Each list merges on its own: a higher layer's `include`
replaces a lower layer's, an empty list clears it, and a list a layer omits is inherited. The CLI
replaces a list for one run with `--set workspace.include=PATH` / `--set workspace.exclude=PATH` (see
[`--set` grammar](#--set-grammar-cli-per-lane-overrides)). The MCP and ACP servers read no saved
configuration: a call states its own `workspaceOverrides`. What the rules mean for a review, and the
caveat a nested generic directory produces, is in [review.md → What a review leaves out](review.md#what-a-review-leaves-out-workspace-exclusions).

### Surface ceilings

A **surface** is where a run was driven from. The CLI surfaces `cli` and `ci` each have a
**write-authority ceiling** in config: a request may resolve narrower than its surface's ceiling, never
wider. The agent surfaces `acp` and `mcp` read no configuration; their writes are gated by the
`--allow-writes` launch grant, and a `surfaces` entry naming them has no effect.

```yaml
surfaces:
  defaultModeBySurface:      # shipped seed
    cli: apply
    ci: report
  degradeWhenModeUnavailable: true    # default true
```

- **`defaultModeBySurface`** is the **ceiling — not the default**, despite the name. A run that names
  **no mode gets `report`**; these entries bound what a surface may do when it *is* asked. So `cli: apply`
  means "`--apply` is permitted here", **not** "`aimesh review run .` writes" — an unadorned run reports and
  writes nothing. The ceiling is the most a surface may **ever** do; the default is what it does when not
  told. A surface with **no** entry resolves to a ceiling of `apply`, so a surface that must fail closed
  ships with an explicit `report` entry, as `ci` does. The ceiling is this entry and nothing else; no
  other key raises it.
- **`--ci` is report-only.** `--ci` combined with `--patch`, `--apply` or `--mode patch|apply` is a usage
  error (exit 2), refused before resolution rather than lowered, so a CI job that asked to write cannot
  pass having written nothing.
- **`degradeWhenModeUnavailable`** (default `true`) decides what happens when a request exceeds the
  effective ceiling: degrade it and say so (a `mode_degraded` warning plus `modeDegraded`/`requestedMode`/
  `modeReason` on the result), or refuse the request outright before anything is spent.

Effective mode is `min(requested, surface ceiling)`, with one refusal checked first: an ACP
`apply` turn on an agent launched without `--allow-writes` is refused (`writes_not_granted`), not
degraded — see [acp.md → Mode gating](acp.md#mode-gating-reviewmesh-only).

**There are no reserved-for-later sections.** Parsing is strict: a key the schema does not define is refused, never accepted and ignored. The few defined keys that parse without effect are each named in the tables above (`adapters.<name>.modelIdentity`, a `modelCatalog` `runtime` other than `local`, a `surfaces` entry for `acp` or `mcp`). Keys such as `policy`, `validation`, `containment`, `audit` and `timeouts` fail strict parsing with a configuration error (exit 3) instead of silently having no effect. The concepts those names suggest are live but not config-driven — reviewer containment and the run-directory base (default `.aimesh/review/runs/` when a `.aimesh/` state directory exists, else the OS temp directory; overridable only with `REVIEWMESH_ARTIFACT_DIR`) are hardcoded Go behavior, and provider diversity is an advisory note when you create a single-adapter profile, not an enforced policy. A `.aimesh` directory, or its component or `runs` directory, that is a symlink or reparse point is never used: runs go to the private temp run directory instead. A run directory holds a `run.active` marker only while its run is in progress.

The same rule refuses a top-level `defaults` section and `profiles.<name>.lanes.<role>.optional`. A
profile is selected by the invocation (`--profile`), else by `defaultProfile`, and by nothing else, so
there is no fallback table for a `defaults` section to hold; adapter detection is a `setup`/`doctor`
action a human runs, not a config-driven behavior. Whether a lane's phase runs is decided by the lane's
**presence**, so a boolean saying "this one may be missing" would add nothing to a map whose keys already
say which lanes exist. A test asserts both are refused — the rule is only worth stating if something
checks it.

### Profiles and the reviewer panel

A reviewmesh profile has two distinct parts, and the distinction is governance rather than
convenience:

| Key | Contents |
|---|---|
| `profiles.<name>.reviewers` | The **ordered blind primary panel**: 1..16 seats, each `{execution: adapter, adapter, model}`. Every seat reviews the workspace independently and in parallel, seeing only its own earlier rounds. The slice order is the panel's authored order and is recorded with every finding's provenance. **A seat here takes no `effort`** — a configured seat's effort comes from the model-catalog entry it names (`modelCatalog.<key>.effort`, or the per-adapter `adapters.<a>.effort` under it). A *per-seat* effort override exists only on an ad-hoc panel (`--reviewer …,effort=…`, ACP `_meta.reviewmesh.panel`, MCP `panel.reviewers[]`), so to run the same model at two depths from a profile, give the two seats two catalog entries. |
| `profiles.<name>.lanes` | The **single-slot roles**: `author_remediator` (the host — the only writer), `cross_check` (informed: it sees the *adjudicated* set, and its findings can be applied), `verifier` (report-only), and `remediation_worker` (optional, `execution: adapter`: it drafts each fix for the `author_remediator` to check, must differ from it in adapter or model, and is named on the CLI without a lane by `--set remediation_worker.adapter=… --set remediation_worker.model=…`; see [review.md → The remediation team](review.md#the-remediation-team)). These are not seats and never become a list, however large the panel grows: informed-vs-blind and applyable-vs-report-only are different information topologies, not different counts. |
| `profiles.<name>.adapterPreference` | Ordered adapter fallback used when a lane names no adapter. |

```yaml
profiles:
  three-seat-panel:
    description: Three independent vantages, adjudicated by one host.
    reviewers:
      - { execution: adapter, adapter: codex-cli,   model: codex-cli-default }
      - { execution: adapter, adapter: claude-code, model: claude-code-default }
      - { execution: adapter, adapter: agy-cli,     model: agy-cli-default }
    lanes:
      author_remediator: { execution: host, adapter: claude-code, model: claude-code-default }
      verifier:          { execution: adapter, adapter: agy-cli, model: agy-cli-default }
```

**`lanes.reviewer` is a panel of one.** The single-reviewer spelling is accepted verbatim and normalized on read to `reviewers[0]`; nothing about such a profile's behavior,
call ids, or artifacts changes. A config layer that names **both** `reviewers` and `lanes.reviewer`
for the same profile is a **configuration error** — there must never be a question of which one won.
Across layers there is no ambiguity to resolve: a layer supplying one spelling *replaces* the other
(and a panel is replaced wholesale, never element-merged — a seat list is an ordered composition, not
a bag of keyed settings), so the effective config always carries exactly one. Saving a panel through
`setup` writes the `reviewers` spelling and drops `lanes.reviewer` in the same atomic write.

**Fail-closed panel rules**, all checked before anything is spent:

| Refusal | Why |
|---|---|
| A panel with 0 seats, or more than 16 | The blind stage is what produces findings; each seat is a real model CLI, so an unbounded panel is a spend hazard. The count is never trimmed for you. |
| Two seats with the same `(adapter, model, effort)` | An identical seat adds no independent vantage and would double-count as agreement. (Configured seats carry no per-seat effort, so in a profile this reduces to a duplicate `(adapter, model)`.) |
| A seat naming an unknown/disabled adapter, an unknown model, or a model with no argument for that adapter | A seat that cannot run is not silently dropped. |
| `review.maxPanelRounds` below the seat count | Every requested seat must be able to run at least one round — a budget that quietly drops a seat is still silent degradation. |

At run time, an **integrity** failure on a seat (a proven identity mismatch, adapter failure, containment
breach, unparseable output after the corrective retry) **halts the run**. A **capacity** failure
(`quota_exhausted` or `timeout`) does not: that seat is recorded as lost, the run continues with the
seats that answered, and the loss is disclosed in `partialPanel` (see
[review.md → When a provider runs out](review.md#when-a-provider-runs-out-capacity-is-not-integrity)).
The run record's `panel/roster.json` and the `--json` projection's `panel[]` echo one entry per
*requested* seat either way.

**exploremesh-owned schema** — `profiles.yaml`, a separate file, not part of `~/.aimesh/review/config.yaml`:

| Key | Contents |
|---|---|
| `schemaVersion` | The profiles-file version this build writes and reads (currently **1**). An absent version is treated as current; a **newer** version is refused rather than partially understood. |
| `defaultProfile` | Names the profile a no-flag run binds to. Required, and must name a defined profile. Every app surface keeps it at `default` — there is no set-default feature (as in reviewmesh); a hand-written pointer is honored at load but never rewritten. |
| `profiles.<name>.explorers` | An **ordered** list of `{adapter, model, effort}` triples. Minimum 2, no duplicate triples (differing only in `effort` is fine and intentional). **The slice order is preference order** — what `--count N` takes the top-N from — and is deliberately *not* the attribution order (the executable plan sorts the selected subset canonically, so reordering the full list never changes an unchanged selection's envelope IDs). |
| `profiles.<name>.collator` | Exactly one `{adapter, model, effort}`. Performs the terminal collation; may reuse an explorer's model. There is no identity opt-in: a collator whose model identity cannot be verified runs anyway, with the classification recorded; only proving evidence that a different model served it halts the run (see [model-identity.md](model-identity.md)). |
| `profiles.<name>.canonicalizers` | Optional. **Exactly two** `{adapter, model, effort}` identities (one is refused, and so are two identical ones) that propose the canonicalization in a dual-canonicalizer mode; `catalog` uses the first. Omitted, the host derives them from the collator and the explorers. A run's `--canonicalizer` pair overrides it. See [explore.md → Choosing the canonicalizers](explore.md#commands). |
| `profiles.<name>.defaultMode` | Optional. The exploration mode a run uses when `--mode` is omitted (empty → the app default, `map`). A non-empty value must name a registered mode — an unknown one is a config error, caught before it can silently coerce at run time. |

```yaml
# ~/.aimesh/explore/profiles.yaml
schemaVersion: 1
defaultProfile: default
profiles:
  default:
    explorers:
      - { adapter: claude-code, model: sonnet, effort: high }
      # gpt-5-codex requires an API-key Codex account; a ChatGPT-account Codex rejects it with an
      # HTTP 400 at invocation. Pick a slug from `codex debug models --bundled` for your account.
      - { adapter: codex-cli,   model: gpt-5-codex }
    collator: { adapter: claude-code, model: sonnet }
  triage:
    defaultMode: challenge
    explorers: [ { adapter: agy-cli, model: gemini-3.1-pro-high }, { adapter: codex-cli, model: gpt-5-codex } ]
    collator: { adapter: agy-cli, model: gemini-3.1-pro-high }
```

The `adapter` named in an `explorers[]`/`collator` entry is resolved against the **same adapter registry reviewmesh uses** (modelcall's `shell.Recipes()` and `httpapi.Recipes()` plus the user-defined ACP instances from `~/.aimesh/adapters.yaml`): a real recipe name (`claude-code`, `codex-cli`, `grok-cli`, `copilot-cli`, `ollama`, `agy-cli`, `devin-cli`, `gemini-cli`) or a configured ACP instance runs that CLI, and a hosted API (`anthropic`, `openai`, `openrouter`) is called with the key in its environment variable (`ANTHROPIC_API_KEY`, `OPENAI_API_KEY`, `OPENROUTER_API_KEY`). Resolution is **fail-closed**: any other name is a config error reported before anything is spent — it is never silently substituted.

**explore config lives in two places**, both with user + root-anchored project scopes:
- `~/.aimesh/explore/profiles.yaml` — the named profiles. Discovery order: project `profiles.yaml` → user `profiles.yaml` → the built-in **unconfigured** `default` profile (empty — nothing runs until a panel is configured). Those are the only two locations searched: a `profiles.yaml` at the **root** of a `.aimesh/` directory (beside `adapters.yaml`, the plausible wrong guess) is an explicit **error** naming both valid paths, never a file silently ignored. Selected with `--profile <name>`; `--count N|all` runs the top-N by preference order (out of range, or `<2`, is a clear error — the count is never clamped). An explicit `--roster <path>` overrides discovery, and carries no `defaultMode`.
- `~/.aimesh/adapters.yaml` — the **shared** adapter binary paths + ACP instances (see below). Configured per-adapter paths apply to exploremesh exactly as they do to reviewmesh.

Profiles are editable with `aimesh explore setup` or by editing the file; adapter paths and ACP instances are editable with `aimesh explore setup` / `aimesh review setup`. `aimesh explore list [--json]` reports the configured adapters, the resolved roster, every profile, and the available modes.

## Merge rules (reviewmesh)

These rules are exact so behavior is deterministic. Each layer is validated against the typed schema; a structural failure is a **configuration error (exit 3)**.

- **Maps merge recursively** by key — a higher layer adds/overrides keys; unspecified keys are inherited.
- **Scalars replace** — a higher layer's value wins.
- **Lists replace wholesale** — a higher layer's list is used as-is, not concatenated. There is no implicit element merge. The only keyed-list-like merge is the `modelCatalog`/`profiles`/`adapters` **maps** (objects keyed by name, so they merge per key, not as lists).
- **Omission means inherit.** A key a layer does not mention keeps the lower layer's value. An explicit
  JSON/YAML `null` is currently treated the *same* as omission — it inherits. There is **no
  override-to-null / delete-this-key mechanism** today; to remove a value, edit the layer that sets it.
  (The one presence-aware exception is `adapters.<name>.path` in the shared `adapters.yaml`, where an
  explicit empty string `""` is a deliberate "use `PATH`" clear that overrides an inherited path.)
- **Unknown keys are rejected** under strict parsing (unknown struct fields fail to load); free map keys (profile names, adapter names, catalog keys, lane names) are always allowed where the schema expects a map.
- **No environment-variable expansion** — config is data, not a shell; `${VAR}` is a literal. Secrets never belong in config.
- **Paths are used as written.** There is **no `~` expansion and no relative-path rebasing** in the config
  loader: a path in config is passed through verbatim, so a relative `adapters.<name>.path` is resolved by
  the OS against the *process* working directory, not against the config file. Prefer an **absolute** path,
  or a bare `PATH`-resolvable binary name. (`~/.aimesh/review/…` in this document names a location the code
  computes from the home directory — it is not a literal string you can write into a config value.)

## The write path: the config store

Every governed config write — from any surface (CLI `setup`, `doctor --fix --interactive`) — goes through the same path: `internal/config`'s domain-free store, given an app-injected validator.

- **`config.LoadRawMap`** reads a file into a generic map after the injected validator accepts it.
- **`config.ApplyPatchToFile`** is the single mutation path: it validates the existing file (refusing to touch one that doesn't already validate), applies a `Patch`, ensures `schemaVersion`, re-validates the serialized result, and only then writes — atomically (a `.aimesh-config-*.tmp` temp file beside the target + fsync + rename), so a crash never leaves a partial config.
- **`config.Patch`** is an ordered list of `SetOp{Path, Value, Delete}` operations:
  - `set <path> <value>` — set/replace a scalar or object at a nested path. Creates intermediate maps as needed; errors rather than overwriting a non-map intermediate. A full-subtree `set` also expresses **profile copy** (`profiles.<target>` = the source profile's content).
  - `delete <path>` — removes the leaf key at a nested path (no intermediate maps created; deleting an absent path is a no-op).
  - `append <path> <value>` and `replaceList <path> <list>` are **not implemented** — future ops.
- No op ever writes a secret. Ops apply in order; unrelated content is always preserved.

reviewmesh's own config package builds its typed schema, layered loading, and resolution logic on top of this store; exploremesh's `profile` and `roster` packages do the same for `profiles.yaml` and a raw roster file (`Decode`/`Load`/`Save`, via `internal/config`'s strict decode, YAML/JSON conversion and atomic writer). The shared `adapters.yaml` has its own write path in `internal/config/adapterlocations` — a content-hash compare-and-swap read-modify-write, so a concurrent editor cannot clobber unrelated entries.

### `--set` grammar (CLI per-lane overrides)

`--set <role>.adapter=<name>` / `--set <role>.model=<name>` (repeatable) — a per-run **lane override**, addressing a lane of the resolved profile:

```sh
aimesh review run --set reviewer.adapter=codex-cli --set reviewer.model=openai-gpt-5.4-medium .
```

`--set reviewer.*` addresses the primary stage only when it is a **panel of one** — there is no
unambiguous way to point a per-ROLE override at one of N seats, and applying it to all of them would
collapse the panel's independence. On a panel of two or more seats, or combined with an ad-hoc
`--reviewer` panel, it is a usage error; put the value in the seat spec instead. An override that would
not be applied is always refused, never ignored: an unknown role, or a role the resolved profile has
no lane for, is a usage error (exit 2, `override_not_applied`). The one exception is
`remediation_worker`, an optional lane: on a profile without it, `--set remediation_worker.adapter=…` and
`--set remediation_worker.model=…` together create it, and one half alone is a usage error (exit 2,
`remediation_worker_incomplete`). The shipped `default` profile defines
the `author_remediator` and `reviewer` lanes with no adapter assigned, so on the CLI
`--set author_remediator.adapter=… --set author_remediator.model=…` beside an ad-hoc `--reviewer` panel
fills the host lane that profile already has. (Over MCP and ACP every override is refused: the panel
names every seat itself.)

`--set workspace.include=<path>` / `--set workspace.exclude=<path>` (repeatable, one path per value)
replace the configured [workspace](#workspace-exclusions) list for one run; a key given with no path
(`--set workspace.include=`) empties the list. Each entry is checked as a configured one is, and a
refused entry is a usage error (exit 2) with its reason code.

The grammar is deliberately narrow: **exactly two segments**, and the second must be `adapter` or `model` (or, after `workspace`, `include` or `exclude`). It is a lane-override shorthand, NOT a general config editor — anything else (a deeper path such as `adapters.codex-cli.path=…`, a list value, a bool/int) is a **usage error (exit 2)**. To change adapter binary paths, edit `~/.aimesh/adapters.yaml` (directly, via `aimesh review setup --adapter <n> --path <p>`); to change other config, use `setup`, which writes through the governed patch path. Effort is set through the model catalog's `effort` field — there is no `role.thinking` shorthand.

## CLI

**reviewmesh:**

```
aimesh review run  [--profile <name>]
                    [--reviewer adapter=<name>,model=<m>[,effort=<e>]]…   # ad-hoc blind panel

aimesh review setup   [--scope user|project] [--profile <name>]
                    [--adapter <name> --path <path>]
                    [--acp detect|add|remove [--path <p>] [--name <k>] [--title <t>] [--acp-arg <a> …]]
                    [--interactive]
                    [--from user [--yes] [--include-adapter-paths]]

aimesh review config clean-model-keys [--apply]

aimesh review acp     [--adapter <name>[=<path>] …] [--allow-writes]
                    [--framing newline|content-length] [--root <dir> …]
                    [--allow-broad-root] [--turn-timeout <dur>]
                    [--verify-cmd <cmd> …] [--verify-timeout <dur>] [--verify-baseline]
                    [--allow-protected-path <path> …]
aimesh review mcp     [--adapter <name>[=<path>] …] [--allow-writes]
                    [--protocol dual|legacy] [--framing newline|content-length]
                    [--root <dir> …] [--allow-broad-root]
                    [--wait-seconds <n>] [--turn-timeout <dur>] [--strict-schema]
                    [--verify-cmd <cmd> …] [--verify-timeout <dur>] [--verify-baseline]
                    [--allow-protected-path <path> …]
```

The authoritative flag lists are [review.md → Commands](review.md#commands) and
[mcp.md → At a glance](mcp.md#at-a-glance).

- `setup` writes/updates config; defaults to `--scope user` (`~/.aimesh/review/config.yaml`). `--adapter <name> --path <path>` records a validated binary path for an adapter not on `PATH`, patching only that field. `--interactive` runs a guided wizard (inspect config + detect adapters → choose profile → record adapter paths → per-lane and per-seat adapter/model selection → confirm before writing):
  - A lane or `reviewers` seat with **no adapter** (the shipped `default` profile's lanes) is first offered an adapter — one that is registered, enabled, not `fake`, and has at least one catalog model — and then that adapter's catalog models. A lane or seat that already has an adapter is offered a model when its adapter has two or more catalog entries (or one, and the seat names no model yet). A `fake` seat is never offered.
  - Each seat of a profile's `reviewers` panel is edited in turn, and the panel is written whole. Two seats that would end up with the same `(adapter, model)` are refused (`panel_duplicate_seat`, exit 2) **before** anything is written.
  - `defaultProfile` is never changed.
  - Where no config file exists yet, setup (the wizard and the non-interactive profile setups alike) writes an **overlay**: a new file holding only your choices plus `schemaVersion`, never a copy of the shipped seed, so the seed keeps supplying every default you did not choose. It is created exclusively, so a file another writer created meanwhile is never overwritten. An existing file is patched in place with unrelated settings preserved.

  `doctor`'s **`adapters: shadowed saved paths`** check is informational and always passes: it lists adapters whose saved binary path in a lower layer (user) is overridden by a higher one (project), naming the layer each effective path comes from, because the lower layer's path is not the one in use. `--from user [--yes] [--include-adapter-paths]` promotes selected keys (`defaultProfile` always; `adapters.<name>.path` only with `--include-adapter-paths`) from user scope into `--scope project` — it never bulk-copies the user config or any secret, and requires confirmation (`--interactive` prompt, or `--yes`).
- `review --reviewer adapter=<name>,model=<m>[,effort=<e>]` (repeatable, order-preserving) composes an **ad-hoc blind reviewer panel** for one run. The grammar is `key=value` — deliberately *not* the `adapter:model` colon shorthand, which is unsafe because model tags contain colons (`llama3:8b`). The adapter must be one aimesh knows (a shipped shell or hosted-API recipe, or a configured ACP instance); the model may be a `modelCatalog` key or any other string, which is handed to the adapter verbatim and reported as `modelSource: passthrough` (profile lanes and the host lane are still held to the catalog — see [review.md → Composing a panel](review.md#composing-a-panel-the-adapter-is-checked-the-model-is-yours)). It is mutually exclusive with `--profile`: a panel is composed *or* selected. Over MCP and ACP a panel is always composed per call (see [review.md → Driving it over MCP or ACP](review.md#driving-it-over-mcp-or-acp)).
- `mcp --protocol dual|legacy` (default `dual`, on **both** domains) is the **protocol-era posture**. `dual` serves whichever era the first client opens with and latches it for the process lifetime; `legacy` makes the process a pre-`2026-07-28` server in every observable respect, including answering `server/discover` as an unknown method. `legacy` is a compatibility fallback for a host that mis-probes, not a conformant `2026-07-28` deployment. See [mcp.md § The two eras](mcp.md#the-two-eras-and-how-a-request-picks-one).
- `acp`/`mcp` `--adapter`, `--allow-writes` and `--root` are the launch configuration described in [Saved configuration is CLI-only](#saved-configuration-is-cli-only).
- `config clean-model-keys` (preview by default; `--apply` to write) renames generated `modelCatalog` keys that an older UI build materialized with a redundant adapter-key prefix (e.g. `codex-cli-gpt-5.5-high`), in the user-layer config only, leaving hand-authored keys and keys defined in a higher layer for manual editing.

**exploremesh** — there is no interactive setup wizard (reviewmesh's `setup --interactive` has no
counterpart here); configuration happens through the **non-interactive** `aimesh explore setup`
subcommand, or by editing `profiles.yaml` / `adapters.yaml`
directly. The config-relevant commands are:

```
aimesh explore run [--profile <name>] [--count <N|all>] [--roster <path>] [--mode <name>] …
aimesh explore list    [--json]
aimesh explore doctor  [--profile <name> | --roster <path>] [--probe] [--json]
aimesh explore setup   --adapter <name> --path <p> | --remove-adapter <name>
aimesh explore setup   --acp detect|add|remove [--path <p>] [--name <k>] [--title <t>] [--acp-arg <a> …]
aimesh explore setup   --profile <name> --explorer adapter=<n>,model=<m>[,effort=<e>] …
                    --collator adapter=<n>,model=<m>
                    [--canonicalizer adapter=<n>,model=<m>[,effort=<e>] --canonicalizer …] [--default-mode <m>]
aimesh explore setup   --delete-profile <name> --yes
aimesh explore acp     [--adapter <name>[=<path>] …] [--framing newline|content-length] [--turn-timeout <dur>]
aimesh explore mcp     [--adapter <name>[=<path>] …] [--protocol dual|legacy] [--framing newline|content-length]
                    [--wait-seconds <n>] [--turn-timeout <dur>] [--strict-schema] [--no-capture]
aimesh explore export  --sqlite <out.db> --run <run-dir> [--verify] [--json]
aimesh init [--require-repo | --require-folder]
```

- **Panel selection precedence:** `--roster <path>` (a raw YAML/JSON file with `explorers[]` + `collator`, carrying no named profiles and no `defaultMode`) > `--profile <name>` > the `defaultProfile`. `--roster` and `--profile` are mutually exclusive. `--count N` then takes the top N by preference order. With nothing persisted, exploremesh falls back to the built-in **unconfigured** `default` profile — a fresh install runs nothing until a panel is configured.
- **Ad-hoc, no config at all:** two or more `--explorer adapter=…,model=…[,effort=…]` plus a `--collator` build a one-off roster by identifier, bypassing both `--roster` and `--profile`.
- `aimesh init` (with `--require-repo` / `--require-folder` to assert which kind of directory it is) creates the local, VCS-excluded `.aimesh/` state directory. It seeds **no** config — adapter locations are written by an explicit configuration step.
- Full command reference: [explore.md](explore.md).

## Environment variables

**Home / location overrides** — each is a *base* directory, and each is what tests set so a run never touches a real home:

| Variable | Effect |
|---|---|
| `AIMESH_HOME` | Overrides the base directory containing the user-scope `.aimesh/` — **one** variable for the whole tool. It covers the shared `adapters.yaml`, `review/config.yaml`, `explore/profiles.yaml`, and both ACP session stores. |
| `AIMESH_ADAPTERS` | The environment form of `--adapter` for the MCP and ACP servers: entries separated by the OS path-list separator. See [adapters.md](adapters.md#naming-an-adapter-at-launch). |
| `REVIEWMESH_ARTIFACT_DIR` | Where review writes run artifacts. It is the **only** way to relocate them — there is no `audit` config section. Unset, they follow the same rule as explore's below: `.aimesh/review/runs` when a state directory exists, else `<os temp>/aimesh-<uid>/review/runs` (`<os temp>/aimesh/review/runs` on Windows). The temp base is created owner-only (0700), and one that is a symlink or owned by another user is refused. |
| `EXPLOREMESH_ARTIFACT_DIR` | Where exploremesh writes captured run directories — for CLI `explore run --dump-run`, ACP `_meta.exploremesh.dumpRun`, and `aimesh explore mcp`, which captures **by default** (`--no-capture` disables it). Unset, the default is the **project-local `.aimesh/explore/runs`** when a `.aimesh/` state directory exists (root-anchored from the cwd, exactly like project-scope adapter config; `aimesh init` creates it and, inside a repository, adds it to the VCS exclude file), and otherwise `explore/runs` under the same owner-only temp base as review's. It is deliberately never a relative path inside your repository — a relative default resolved against the process cwd creates a tree inside whatever checkout you happened to run from, and run artifacts embed verbatim copies of everything the models were shown. The wire `runId` is the run directory's name; the absolute path is never put on the wire. |

**Model / adapter behavior:**

| Variable | Effect |
|---|---|
| `REVIEWMESH_OLLAMA_MODEL` | The Ollama model tag used by the local-Ollama example profile (`fully-local-ollama`); an empty/unset tag fails resolution with guidance. |

**Opt-in real-model test gates** (these spend tokens/credits; the default `go test ./...` sets none of them):

| Variable | Effect |
|---|---|
| `REVIEWMESH_RUN_REAL_OLLAMA_MANAGER_SMOKE` | Set to `1` (together with `REVIEWMESH_OLLAMA_MODEL=<tag>`) to un-skip the real-Ollama manager smoke tests. Without both, those tests skip. This is the **only** real-provider test gate the code actually reads. |
| `REVIEWMESH_SMOKE_CLAUDE` / `_CODEX` / `_AGY` / `_DEVIN` | **Naming conventions, read by nothing.** They mark intent to run an opt-in real-adapter smoke profile (`claude-code-smoke`, `codex-cli-smoke`, `agy-cli-smoke`, `devin-cli-smoke`); the actual opt-in is running the command with that profile. Setting them alone changes no behavior. |

The default `go test ./...` spends no tokens and calls no real model — the hermetic test suite runs against an internal, test-only fake harness and fake binaries (never user-configurable; see [CONTRIBUTING.md](../CONTRIBUTING.md)).

## The shared `~/.aimesh` layout (SHIPPED)

Config is split by ownership on disk, matching the code's boundary:

- **`~/.aimesh/adapters.yaml`** — **shared, owned by `internal/config/adapterlocations`, and the single source of truth for adapter
  binary paths.** Both apps read it; `config.yaml` carries no adapter paths. Two sections:
  - `adapters.<name>.path` — the machine-local "where is the binary" override for a CODE-OWNED recipe
    (claude-code, codex-cli, grok-cli, copilot-cli, agy-cli, devin-cli, gemini-cli, ollama). The hosted
    APIs (`anthropic`, `openai`, `openrouter`) have no binary and take no path; each needs its key
    (`ANTHROPIC_API_KEY`, `OPENAI_API_KEY`, `OPENROUTER_API_KEY`) in the environment. The value is
    **presence-aware**: an absent key inherits a lower layer; an explicit empty string is a deliberate
    "use `PATH`" clear that overrides an inherited path.
  - `acpAdapters.<name>` — **user-defined generic ACP adapter instances** (`{title, path, args, model}`).
    There is no fixed ACP catalog; see [adapters.md](adapters.md). An instance named like a shipped
    adapter is refused when the file loads (in both apps); `setup --acp remove` still removes it.
- **`~/.aimesh/explore/profiles.yaml`** — exploremesh-owned: named profiles, each an ORDERED explorer list
  (preference order, which `--count` selects the top-N from) + a collator + an optional `defaultMode`.
- **`~/.aimesh/review/config.yaml`** — reviewmesh-owned: `profiles`, lanes, `modelCatalog`, `review`, …
  referencing adapters by name.

```yaml
# ~/.aimesh/adapters.yaml
schemaVersion: 1
adapters:
  claude-code: { path: /Users/you/.local/bin/claude }
  codex-cli:   { path: /Users/you/.nvm/versions/node/v24.18.0/bin/codex }
  ollama:      { path: "" }        # explicit clear → resolve on PATH
acpAdapters:
  acp-gemini:
    title: "ACP: Gemini"
    path: /Users/you/.nvm/versions/node/v24.18.0/bin/gemini
    args: ["--acp"]
    model: gemini-3.5-flash        # the model the session reported when the instance was validated
```

**Scopes.** Each file resolves user-scope (under `$AIMESH_HOME`, else the OS home) overlaid by a
**root-anchored project scope** (`<repo-root>/.aimesh/…`), so a run from a
subdirectory sees the repo-wide file. Outside a repository, a directory `aimesh init` set up in folder mode
is its own project scope (`<dir>/.aimesh/…`) when the command runs in that directory. Writes go through a
content-hash compare-and-swap, so two processes (two concurrent CLI writers) cannot clobber each other's
unrelated edits. An update of `adapters.yaml` also holds a sibling `adapters.yaml.lock`, created
exclusively for one load and write; a writer waits up to 10 seconds for it, and a lock older than 30
seconds belongs to a writer that died and is taken over; a lock carries its owner's token, so taking one
over never removes a lock a new owner has since created, and a writer releases only its own. A hand edit
is not serialized by the lock.

A project-scope `adapters.yaml` may set adapter binary paths and ACP instances, as the user-scope file
does, and a CLI run launches what the merged result names. `aimesh init` keeps `.aimesh/` out of version
control, so the project file is local state; treat a `.aimesh/adapters.yaml` that arrived with a cloned
repository like any other command you are about to run. The MCP and ACP servers read no saved
configuration, so this applies to the CLI only.

**Inspect what is configured** with `aimesh review list [--json]` / `aimesh explore list [--json]` — adapters
(configured?, path, shell vs ACP, declared identity-evidence capability) plus profiles.

## See also

- [review.md](review.md) — commands, quick start, diagnostic codes
- [explore.md](explore.md) — the explorer/collator model, commands
- [adapters.md](adapters.md) — the adapter contract, per-provider recipes, adding an adapter
- [model-identity.md](model-identity.md) — evidence tiers and identity capture
- [architecture.md](architecture.md) — components, layering, the modelcall library boundary
- [security.md](security.md) — what leaves the machine, containment
