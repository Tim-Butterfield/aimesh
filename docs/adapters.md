# Adapters

An **adapter** turns "run this model" into a concrete CLI invocation or API request, and turns the raw
output back into a result whose identity has been judged. Adapters come from the
[modelcall](https://github.com/Tim-Butterfield/modelcall/blob/main/README.md) library, not from either app: `review` and `explore` both select
adapters **by name** and never construct argv or requests themselves. Both apps build their adapter
set from the same sources (`shell.Registry` over `shell.Recipes()` for the code-owned CLI recipes,
`httpapi.Registry` over `httpapi.Recipes()` for the code-owned hosted-API recipes, plus
`acpagent.Registry` over the user-defined ACP **instances** resolved from the shared
`~/.aimesh/adapters.yaml`), so a recipe added to modelcall — or an ACP instance added to that file — is
usable by both with no per-app change.

The families are: real-CLI adapters driven by one recipe-parameterized shell adapter
(`modelcall/shell`), [hosted-API adapters](#hosted-api-adapters) that call a chat-completions API over
HTTPS (`modelcall/httpapi`), and a generic, experimental [ACP-client adapter](#acp-client-adapters) that
drives any CLI exposing an ACP server over stdio (`modelcall/acpagent`). A deterministic `fake` adapter
(`internal/fake`) is an **internal test harness**: it resolves only when `AIMESH_INTERNAL_FAKE=1` is
set, and otherwise fails as an unknown name. The shipped `default` profile in each app is deliberately
**unconfigured**: nothing runs until you point it at a real provider CLI.

## Which adapters are available where

Availability depends on the surface, because the MCP and ACP servers read no aimesh configuration.

| Surface | Available adapters | Where the binary is found |
|---|---|---|
| CLI (`aimesh review run`, `aimesh explore run`, `doctor`, `list`) | every code-owned recipe, plus the user-defined `acpAdapters` instances in the shared `adapters.yaml` (user scope, overlaid by project scope) | `adapters.<name>.path` in the shared `adapters.yaml` (project scope over user scope), else `PATH`; a hosted API needs only its key in the environment |
| MCP / ACP (`aimesh mcp`, `aimesh review mcp|acp`, `aimesh explore mcp|acp`) | **only** the adapters named at launch with `--adapter` or `AIMESH_ADAPTERS` | the path given at launch, else `PATH`; a hosted API needs only its key in the server's environment |

On MCP and ACP the named adapters are also the egress bound: a call's panel may name only them, so the
host configuration that starts the server is where an operator decides which provider CLIs may receive
content. User-defined `acpAdapters` instances and saved adapter paths are not read there.

### Naming an adapter at launch

```text
--adapter <name>            find <name>'s CLI on PATH
--adapter <name>=<path>     use the CLI at <path>
```

`--adapter` is repeatable. The environment form lists the same entries separated by the OS path-list
separator (`;` on Windows, `:` elsewhere): `AIMESH_ADAPTERS=claude-code;devin-cli=%LOCALAPPDATA%\devin\cli\bin\devin.exe`.
Give one form or the other; both together refuse startup. `<name>` must be a code-owned recipe
(`claude-code`, `codex-cli`, `grok-cli`, `copilot-cli`, `agy-cli`, `ollama`, `devin-cli`, `gemini-cli`, or a
hosted API: `anthropic`, `openai`, `openrouter`); an unknown name, a duplicate, an empty entry or an empty
path refuses startup, and so does a path given for a hosted API (`openrouter=<path>`), which has no CLI. `fake` is an internal test harness and is not
accepted outside tests. A named adapter whose CLI cannot be started, or whose API key is not set, is still
listed, with `available: false` and the reason, by `review_list`/`explore_list`, and checked again on
every call, so a CLI installed after launch becomes usable without a restart.

### Path expansion

A `<path>` is expanded with the running OS's own syntax, so one host configuration works for every user:

| | Windows | macOS / Linux |
|---|---|---|
| variable | `%VAR%` (e.g. `%LOCALAPPDATA%`, `%APPDATA%`, `%USERPROFILE%`) | `$VAR` or `${VAR}` (e.g. `$HOME`) |
| literal | `%%` is a literal `%`; `$` is always literal | `$$` is a literal `$` |
| home | a leading `~` is the current user's home | a leading `~` is the current user's home |

An undefined variable, an unmatched `%`, an unterminated `${`, an invalid variable name, `~otheruser`, or a
result that is not an absolute path refuses startup with a configuration error naming the entry.

## The adapter contract

modelcall's `Adapter` interface is deliberately small:

```go
type Adapter interface {
    Name() string
    Available() (ok bool, detail string)
    Invoke(ctx context.Context, c modelcall.Call) (modelcall.Result, error)
}
```

aimesh calls every adapter through `modelcall.Invoke`, with a `Call` built from the seat by
`identity.Call`: the model as configured, the match constraint from aimesh's
[seat policy](model-identity.md#the-seat-policy), the effort, the prompt, and the working directory —
the review containment copy, or empty for explore (a fresh private temporary directory per call). An
adapter ends every completed call with `modelcall.Finish`, which judges the identity; a proven mismatch
comes back as a `*modelcall.MismatchError` and halts the run.

Real CLI adapters don't each implement the interface from scratch — they are **one shell `Adapter`
parameterized by a `Recipe`** (`modelcall/shell`). An adapter may optionally also implement `Lister`
(on-demand model discovery), `ArgPreviewer` (render the effective argv for a pending choice, no model
call, no spend), `Prober` (a no-spend readiness probe) and `DeepProber` (one real, bounded call). The
invariant throughout: **the adapter is the only thing in the system that knows a provider's CLI
flags** — nothing above it constructs argv or special-cases a provider.

A `Recipe` captures these concerns:

1. **Model invocation** — `Select` (optional) renders the CLI's selector from the call's model and
   effort; `BuildArgs(c, selector)` constructs the argv (excluding the binary) from the selector,
   `c.Effort`, `c.Prompt` and `c.WorkDir`; `PromptOnStdin` delivers the prompt on standard input.
2. **Read-only vs. write.** Every recipe's argv is the same for every role, and requests the CLI's own
   read-only or plan mode where one exists. That is a request the CLI honors, not something modelcall
   enforces. Review safety rests on the **containment copy** (models operate on a disposable workspace
   copy; any mutation is caught as M5). The live workspace is only ever written by the app's host
   manager, which commits accepted edits itself — never by a model.
3. **Thinking / reasoning effort.** Maps to the CLI's native control in one of two families: *separable*
   (its own flag — Codex `-c model_reasoning_effort`, Claude `--effort`, Grok `--reasoning-effort`) or
   *name-bound* (the tier is encoded in the model argument itself — Devin's combined slug, Antigravity's
   `(High)` suffix). Some CLIs (Ollama) have no effort knob at all; the recipe emits no flag and refuses a non-empty effort rather than dropping it. Effort is
   never verified. A separable adapter takes the base model id: Grok is requested as `grok-4.7` with
   `effort: high`, and modelcall refuses `grok-4.7-high` before anything is sent.
4. **Model identity.** `ParseIdentity` returns every served-model claim in the output as weighted
   candidates; `Evidence` declares what kind of evidence those claims are, `Source` names the channel,
   and `Normalize` is an optional lossless syntax normalization for exact comparison. A parser never
   returns the requested model. `ParsePayload` optionally unwraps the answer from a provider envelope.
5. **Execution discipline** — shared by every adapter (below).

## Common execution discipline

- **stdout/stderr** are both captured (up to 32 MiB each); the result is parsed from the documented
  channel.
- **Working directory:** the call's `WorkDir`, or a fresh private temporary directory created for the
  call and removed after it — never the process's own working directory.
- **Environment:** a spawned CLI **inherits** the host process environment (so its own credentials,
  credential helpers, `HOME` and `PATH` keep working) with non-interactive hints **appended last** —
  `os/exec` resolves a duplicate key to the last value, so a hint overrides an inherited one without
  disturbing authentication. Only `NO_UPDATE_NOTIFIER=1` is applied universally. Anything stronger is
  **per recipe** (`Recipe.Env`), because "non-interactive" hints are not universally safe — `CI=1` in
  particular reshapes some CLIs' output. `CI=1` is set only for `gemini-cli`, whose recipe reads no
  identity from the CLI's output. It is not set for `claude-code` (its envelope under `CI=1` is
  unexercised), `grok-cli` and `copilot-cli` (their envelopes are parsed from stdout), `agy-cli` or
  `devin-cli` (their self-report is parsed from stdout), `ollama` (no defined effect) or `codex-cli`
  (unverified under CI mode). An adapter never builds its environment from scratch, and it does
  not sandbox the CLI: the CLI runs as your user with your environment.
- **Prompt delivery:** no built-in recipe puts the prompt in argv, because the OS bounds argv (1 MiB in
  total on macOS; about 128 KiB for a single argument on Linux), an oversized argv fails at exec time with
  empty stderr, and an argv element is visible to other users in the process list. Every CLI but
  `devin-cli` reads the prompt from standard input (`agy-cli` as one stream-json message); `devin-cli`,
  whose print mode does not read stdin, reads it from a private temporary file passed as `--prompt-file`
  and removed when the call returns.
- **Timeout/cancellation:** each call runs under a context bounded by the per-call timeout. On timeout
  or host cancellation the adapter signals the CLI's process group and force-kills the CLI after a grace
  period; the app records a Class F result.
- **Malformed output:** non-JSON or schema-invalid output on a zero exit is Class G (retry once, then
  halt per policy); partial output is preserved.
- **Identity:** a proven mismatch is Class E (no silent substitution); anything weaker is a caveat. See
  [model-identity.md](model-identity.md) and [architecture.md → Halt taxonomy](architecture.md#halt-taxonomy).

## First-run preflight — run each CLI once, yourself

**Before your first governed run, run every adapter's CLI once interactively, in a terminal, and answer
whatever it asks.** This is a real prerequisite, not a nicety: a provider CLI's first launch is
interactive by design, and an adapter deliberately **never answers a prompt on your behalf**.

Three prompt families block a first run, and all three look the same from the outside — a call that
hangs until it times out, or exits non-zero having produced no output:

| Family | What you see when you run the CLI yourself | Typical trigger |
|---|---|---|
| **Folder / workspace trust** | "Do you trust the files in this folder?" | the CLI has never been run in this directory (or in *any* directory, for a global trust store) |
| **Login / authentication** | a browser handoff, a device code, an API-key prompt | no credentials cached yet, or an expired session |
| **Update / onboarding nag** | "A new version is available — update now?", a theme/telemetry picker | first launch after install or upgrade |

**Non-interactive mode suppresses these prompts only *after* the first interactive run.** The flags and
hints the recipes pass — `--skip-trust` (gemini), `--skip-git-repo-check` (codex),
`NO_UPDATE_NOTIFIER=1`, `CI=1` where it is safe — suppress the *asking*. They do not create the state
being asked about: they cannot mint credentials, accept an onboarding flow, or record a trust decision.
A CLI that has never been run by you can therefore still block or refuse under those flags. Installing
the binary is *not* the same as provisioning it.

**`doctor --probe` surfaces this without spending anything.** Both apps' `doctor` reports binary
availability by default; `--probe` adds a safe, bounded, no-model readiness probe per required adapter
(a `<bin> --version` for shell recipes, an `initialize` → `session/new` handshake for ACP instances). It
never authenticates and never answers a prompt — so a probe that **times out**, or whose captured output
matches a known trust/login signature, is reported as exactly that. Note the converse honestly: a
version probe cannot exercise auth, trust or the model, so a **passing probe does not prove a real call
will not block**. It catches the common case early; running the CLI yourself is what settles it.

```bash
aimesh review doctor --probe          # or --probe --json
aimesh explore doctor --probe         # the same shared checks
```

**`doctor --probe-deep` settles it, and it spends.** `--version` runs with no working directory, while
every real call runs in a **fresh isolated directory the CLI has never seen**, so a CLI can pass the
version probe and fail every real call: `gemini-cli` without `--skip-trust` exits 55 with no output in
an untrusted directory.

`--probe-deep` therefore performs **one bounded REAL invocation per required adapter**, in a throwaway,
git-initialized directory holding a file — the shape a run actually gets — through the same `Invoke`
path a run takes, with the model argument the roster resolves. The outcome is classified by modelcall's
failure classifier and reported as a `probe-deep:` check (`deep: true` in `--json`).

Three rules hold it honest:

- **It spends.** It is a separate flag, never a stronger `--probe`: a flag documented as free must not
  start costing money because a better probe was invented. `--probe-deep` implies `--probe`, so an
  unresolvable binary is still named before anything is spent finding that out the expensive way.
- **It never auto-answers a prompt.** The child gets no stdin and no flag the recipe does not already
  carry. A CLI blocked on trust or login is *detected, classified and reported with the fix you
  perform*. Answering on your behalf would grant exactly the consent the prompt exists to collect.
- **Exit 0 is not an answer.** A CLI that exits clean having written nothing is reported as failing.

```bash
aimesh review doctor --probe-deep           # SPENDS: one real call per required adapter
aimesh explore doctor --probe-deep --json   # `probes[].deep: true` marks the rows that spent
```

On the **MCP and ACP** surfaces the same one-token check is a **per-call** option, `verifyReadiness`
(an MCP tool argument; `_meta.reviewmesh.verifyReadiness` / `_meta.exploremesh.verifyReadiness` over
ACP). It probes each distinct adapter/model/effort the call's panel names, before anything else is
invoked, and halts the run if one cannot do real work; `dryRun` prices those calls without making them.
The readiness tools (`review_doctor` / `explore_doctor`) stay free: they carry `readOnlyHint`, start no
model call and report only whether each launched adapter's CLI can be started.

If a governed run does hit one of these, the failure is reported as a Class A adapter fault (or Class F
on a timeout) with the classified signal, and the CLI hint says the same thing this section does: run
the provider's CLI directly once to finish its setup, then re-run.

### How a blocker is classified — three channels, and what each is worth

A provider's *wording* is the weakest evidence there is: it gets reworded, and our own prompt echo can
contain it (the classifier removes the prompt before matching — see
[`modelcall/internal/clihint`](https://github.com/Tim-Butterfield/modelcall/blob/main/internal/clihint/clihint.go)). So classification reads three
channels, strongest first:

1. **The status the provider itself reported.** claude-code carries `api_error_status` in its
   `--output-format json` envelope; codex prints `ERROR: {"type":"error","status":<n>,…}`; gemini
   surfaces `code: <n>` from its own error object. All three were captured by forcing a bad model slug.
   A `429` here is [RFC 6585](https://www.rfc-editor.org/rfc/rfc6585), not marketing copy, and reviewed
   source cannot plant it the way it can plant a phrase.
2. **The process exit status** — but only where one was *measured* to mean something.
3. **Prose**, as the fallback. Every pattern requires a refusal verb, an API error type, or a status.

**The exit-status table has exactly one row, and that is the measurement result.** Measured against
claude 2.1.227, codex-cli 0.147.0 and gemini 0.54.4 on darwin/arm64:

| CLI | untrusted directory | bogus model | unknown flag |
|---|---|---|---|
| `claude` | **0** — it has no folder-trust wall in `-p` | 1 (`api_error_status: 404`) | 1 |
| `codex` | 1 (`Not inside a trusted directory…`) | 1 (`"status":400`) | 2 |
| `gemini` | **55** | 1 (`code: 404`) | 1 |

Only gemini's `55` names a cause on its own. Everything else exits `1`, which each CLI also uses for a
mistyped flag — a status meaning "something went wrong" classifies nothing, and mapping it would
manufacture confidence. So `55 → folder_trust` is the whole table, and a row is added only from a
measurement recorded with its CLI version. Login was not measured (it would mean logging the user out)
and quota is not forceable on demand.

`/tmp` is untrusted for **both** codex and gemini, so anything measured there measures the trust wall
rather than the blocker you meant to force.

## Status legend

Each recipe below is tagged with how confidently its fields were captured:

| Tag | Meaning |
|---|---|
| **verified-local** | confirmed against the installed CLI in a real environment |
| **spec-derived** | taken from documented CLI behavior; plausible, not freshly captured |
| **needs-authenticated-capture** | must still be confirmed by running the authenticated CLI once; the adapter ships buildable and fake-binary-tested regardless |

A field marked `needs-authenticated-capture` never blocks building or shipping the adapter — only its
real-CLI confirmation. See [model-identity.md](model-identity.md#manual-identity-capture-workflow).

> Each recipe below lists its **evidence tier** — the identity signal it produces, as recorded in
> aimesh's wire vocabulary (see [model-identity.md](model-identity.md#evidence-tiers)). Only `envelope`
> can verify a call or fail it with a proven mismatch; every other tier is recorded as a caveat. Run the
> **echo test** before declaring any channel as proving evidence.

## Per-adapter recipes

The sections below add aimesh-specific setup notes for some recipes. They are not the full list: every
recipe modelcall ships is available, and the authoritative per-recipe facts (argv, evidence, what each
can establish) are in the
[modelcall README](https://github.com/Tim-Butterfield/modelcall/blob/main/README.md#what-each-built-in-adapter-can-establish).
An adapter without a section here works the same way: record its binary path with `setup --adapter`
(or name it with `--adapter` on MCP/ACP) and select it in a lane or roster.

### claude-code — verified-local

- **Binary:** `claude`, detected on `PATH` or a configured path.
- **Invoke argv:**
  ```
  claude -p --permission-mode plan --disallowedTools "Edit Write NotebookEdit" --output-format json [--model <model>] [--effort <effort>] [--add-dir <workDir>]   < prompt on stdin
  ```
  `-p` takes no prompt argument; claude reads the piped prompt. `--model`, `--effort`, and `--add-dir`
  are appended only when set (`--add-dir` only for a working directory the caller chose). Pinning
  `--model` makes claude-code use the requested model rather than the user's externally-configured
  default.
- **Authentication:** whatever the `claude` CLI is logged in with. The adapter passes the environment
  through unchanged, so an `ANTHROPIC_API_KEY` set for the aimesh command makes the CLI bill that API
  key in place of a subscription login. That is a login choice only: the argv, the read-only posture
  and the identity evidence are the same. Set it for the one command
  (`ANTHROPIC_API_KEY=… aimesh explore run …`) to leave other Claude Code use on the subscription; an
  MCP/ACP server needs it in its launch environment. The hosted-API `anthropic` adapter is a different
  executor (direct API calls, no CLI), not a way to log in.
- **Artifact delivery:** `reads_from_dir`, via `--add-dir <workDir>` (the containment copy in a review).
- **Evidence tier:** `envelope`. `--output-format json` emits a `modelUsage` object keyed by every model
  that produced output, with its output tokens; every key becomes a weighted candidate. The channel
  passes the echo test: a request for a bare alias came back naming the model that served it, from
  another family. The `[1m]`-style context suffix is normalized away before an exact comparison. A
  versioned model (`claude-opus-4-8`) is judged exactly; a bare alias (`opus`) is a selector accepting
  any served model containing that word. A real review envelope can list a small auxiliary model beside
  the answering one: the heaviest producer decides, and when the weights cannot settle it the call is
  `ambiguous`, never `verified` or failed.
- **Thinking:** separable — `--effort`. The CLI may silently downgrade to the highest level it supports
  and does not report the effective level, so effort is recorded as **requested/unverified**.
- **Status:** binary, argv and identity verified-local (a real review confirmed the full path, payload
  unwrapped). Auth-state checking and the exact effort behavior remain needs-authenticated-capture.

### codex-cli — verified-local

- **Binary:** `codex`, detected on `PATH` or a configured path.
- **Invoke argv:**
  ```
  codex exec -s read-only --skip-git-repo-check -m <model> [-c model_reasoning_effort=<low|medium|high>]   < prompt on stdin
  ```
  With no prompt argument `codex exec` reads its instructions from stdin. The effort override is emitted
  only when effort is set. `--skip-git-repo-check` is required: Codex refuses to run in a non-git
  directory, and calls legitimately run in one (explore runs each call in a fresh empty temporary
  directory). Harmless inside a repo, so unconditional.
- **Model availability is account-dependent.** The same slug can work on one auth type and be rejected
  on another — e.g. `gpt-5-codex` is accepted with an API-key account but a **ChatGPT-account** Codex
  rejects it at invocation with HTTP 400 ("not supported when using Codex with a ChatGPT account").
  Pick a slug your account accepts from `codex debug models --bundled`; a wrong one fails at run time,
  not at configuration time.
- **Artifact delivery:** `reads_from_dir` (Codex's own sandbox reads the working directory).
- **Evidence tier:** `none` — **measured, not assumed.** `codex exec` prints a startup banner to stderr
  with a `model: <slug>` line, but an echo test shows it printing `--model totally-not-a-real-model-9x`
  back verbatim *before* the API rejects it. The line echoes our argument, so it can never detect a
  substitution. The recipe declares `EvidenceNone` with no parser, and every Codex call records an
  unknown identity. **Do not add a parser without an echo test showing the banner reflects the SERVED
  model.**
- **Thinking:** separable — `-c model_reasoning_effort=<effort>`.
- **Discovery:** `codex debug models --bundled` (the offline bundled catalog).
- **Status:** binary + argv verified-local by real reviews; identity measured as an echo (above). The
  exact auth-status subcommand remains needs-authenticated-capture.

### agy-cli (Antigravity) — verified-local

- **Binary:** `agy`, detected on `PATH` or a configured path.
- **Invoke argv:** `agy --model <model> --input-format stream-json --output-format stream-json`, with
  the prompt on stdin as one stream-json user message (`--print` takes the prompt only as an argument).
  The answer is the `response` of the final `result` event, counted only when its status is `SUCCESS`.
  There is **no `--approval-mode` flag** on this CLI (it offers `--sandbox` /
  `--dangerously-skip-permissions`) — do not pass one.
- **Read-only:** no read-only-tools mode exists, so review safety relies on the containment copy.
- **Thinking:** name-bound — the tier is encoded in the model argument, e.g. `"Gemini 3.1 Pro (High)"`.
- **Evidence tier:** `self_report` — the inline [self-report wrapper](#the-self-report-wrapper). A report
  that agrees with the request (compared on canonical display-name form) is `self_reported`, never
  `verified`; a disagreeing, missing or refused one is `unknown`. Neither ever halts.
- **Discovery:** `agy models` (best-effort — the display names `--model` accepts).
- **Status:** binary, argv, and self-report identity verified-local; auth-status remains
  needs-authenticated-capture.

### ollama — verified-local (the real local-only path)

- **Binary:** `ollama`, detected on `PATH`.
- **Invoke argv:** `ollama run --nowordwrap <model>`, with the prompt on stdin. `--nowordwrap` is
  required: without it `ollama run` injects terminal cursor-control escapes into its piped stdout
  (word-wrapping), which corrupts the JSON we parse.
- **Artifact delivery:** `inline_content` — Ollama does not read workspace files, so the adapter inlines
  the target into the prompt.
- **Read-only:** Ollama only emits text, so it cannot modify files (it can still be the *adjudicating*
  host, since adjudication is reasoning, not writing).
- **Thinking:** unsupported — no effort knob.
- **Evidence tier:** `invocation_tag` (`accepted`) — `ollama run <tag>` runs the local tag it was given
  and reports nothing else, so the call records that the tag was accepted and no served model. Nothing
  leaves the machine.
- **Discovery:** `ollama list` (locally installed model tags).
- **Status:** verified-local, including a full local run.

### devin-cli (Devin gateway) — needs-authenticated-capture

Devin is treated strictly as an **adapter/gateway profile**: one CLI fans out to several providers behind
name-bound, tier-encoded model slugs.

- **Binary:** `devin` (`devin.exe` on Windows), detected on `PATH` or a configured path.
- **Invoke argv:** `devin --model <slug> --respect-workspace-trust false -p --prompt-file <file>`. Print
  mode does not read stdin, so the prompt goes in a private temporary file, removed when the call returns.
  Print mode cannot answer the CLI's workspace-trust prompt and every call runs in a fresh, never-trusted
  directory, so the trust check is skipped for that invocation only; the user's own
  `respect_workspace_trust` setting is left unchanged.
- **Model rendering:** configure `model` as the **full display name** from Devin's model selector (e.g.
  `Claude Opus 4.8`) with the reasoning tier in a separate `effort` field. The recipe's `Select` renders
  the `--model` slug with `shell.RenderDevinModel` (lowercase; spaces/periods → hyphens; collapse/trim;
  append normalized effort). A partial name without a known brand prefix is refused before anything is
  spawned. A model with no space and no effort is already a CLI slug and is passed verbatim, with no
  brand check; a slug combined with a separate effort is refused before any call, on every surface and in
  both apps, because the slug already encodes its tier. This holds for every seat, an exploration's
  canonicalizer seats (`--canonicalizer` and a per-call `canonicalizers`) included. Examples:
  - `Claude Opus 4.8` + `Medium` → `claude-opus-4-8-medium`
  - `Gemini 3.1 Pro` + `High Thinking` → `gemini-3-1-pro-high`
  - `gpt-5.4-medium` (no effort) → `gpt-5.4-medium`; `composer-2` → `composer-2`
- **Read-only:** Devin's read-only mode is **unconfirmed**, so review safety relies on the containment
  copy (any mutation halts M5).
- **Thinking:** name-bound, in the rendered slug — no separate effort flag.
- **Evidence tier:** `self_report` — the inline [self-report wrapper](#the-self-report-wrapper), rendered
  into the same slug form for comparison. A match is `self_reported`, never `verified`;
  missing/refused/non-matching is `unknown`. Neither ever halts.
- **Status:** binary detection verified-local; argv, auth status, and artifact delivery remain
  needs-authenticated-capture.

### gemini-cli — verified-local (identity not captured)

- **Binary:** `gemini`, detected on `PATH` or a configured path.
- **Invoke argv:** `gemini --model <model> --approval-mode plan --skip-trust`, with the prompt on stdin.
- **`--skip-trust` is REQUIRED, not optional.** Without it Gemini refuses to answer in any directory it
  has not been told to trust, exiting **55** with no output. Calls legitimately run in untrusted
  directories — explore runs each call in a fresh empty temporary directory, which is never trusted — so
  without it the adapter could not succeed at all. `--approval-mode plan` requests read-only behavior.
  (`GEMINI_CLI_TRUST_WORKSPACE=true` is the env equivalent.)
- **Evidence tier:** `none` — gemini does not report which model answered, so there is nothing to
  extract; a gemini call records an unknown identity. It emits **no effort flag** and refuses a seat that sets an effort.
- **Status:** verified running against gemini 0.52.0 — a real exploration call exited 0 with a
  schema-valid response. Its identity stays uncaptured, which is a caveat rather than a blocker.

## Hosted-API adapters

Another adapter family reaches a chat-completions API directly over HTTPS, with no CLI in between
(`modelcall/httpapi`). Each service is one `httpapi.Recipe`: a base URL, the environment variable holding
the key, the evidence kind, the egress, any fixed request fields, and an optional app attribution.
`httpapi.Recipes()` ships the hosted-API presets; both apps register `httpapi.Registry` next to
`shell.Registry`, so a recipe there is usable everywhere, and `--adapter <name>` accepts it on MCP and
ACP. aimesh builds every HTTP adapter with `internal/httpident`'s options, so requests carry aimesh's own
identity (below), not the library's default.

What differs from a CLI adapter:

- **No binary, no path.** Availability is "the key variable is set". `--adapter <name>=<path>` is refused
  (`adapter_path_not_applicable`), and `setup` does not offer to record a path. The key is read on every call
  from the environment aimesh runs in; for an MCP/ACP server that is its launch environment, so set the
  key before the host starts the server, and restart the server after changing it. It never appears in a result, an error, debug output or the audit.
- **Nothing to contain.** There is no process and no workspace: the model sees the prompt and nothing
  else, and can read or write nothing. Review and exploration prompts already carry their content inline.
- **Probe without spend.** `doctor` probes by asking the service about the key (`GET /key`); no prompt is
  sent and nothing is spent. Discovery lists the service's models (`GET /models`, kind `remote`).
- **Failures map to exit codes** the way a CLI's would: `2` a call refused before sending (no model
  argument — the service would otherwise pick one itself), `127` no key, `1` an HTTP or service error or
  a reply with no answer text, `124` timeout, `125` cancellation. The raw response body is kept as stdout
  for the audit; the answer text is the payload.
- **The HTTP boundary.** `modelcall/httpapi` is the only modelcall package allowed to depend on
  `net/http`, and only as a client: `make boundary-check` fails any other modelcall package that depends
  on it (including one that imports `httpapi`), and fails `httpapi` if a non-test file uses a serving
  identifier (`ListenAndServe`, `Handler`, `ServeMux`, …).

### openrouter (OpenRouter) — verified-local

[OpenRouter](https://openrouter.ai) is a gateway to several hundred models from many providers through one
key and one OpenAI-compatible API.

- **Key:** `OPENROUTER_API_KEY`.
- **Request:** `POST https://openrouter.ai/api/v1/chat/completions` with `model` = the seat's model, the
  prompt as one user message, `reasoning.effort` only when an effort is set, and
  `provider.data_collection: "deny"`.
- **Attribution:** aimesh identifies itself to OpenRouter as Title `aimesh`, Referer
  `https://github.com/Tim-Butterfield/aimesh` (the `HTTP-Referer`, `X-OpenRouter-Title` and `X-Title`
  headers, on chat-completions requests only), and every request carries the User-Agent
  `aimesh/<version>`.
- **Model:** an OpenRouter model id such as `anthropic/claude-sonnet-5.5`, `openai/gpt-6.1-sol` or
  `qwen/qwen3.8-max-0902`; list them with discovery or at <https://openrouter.ai/models>. No catalog
  default ships, so every seat names its model:
  `aimesh review run --reviewer adapter=openrouter,model=anthropic/claude-sonnet-5.5 …`.
- **Evidence tier:** `envelope`. The response's `model` field names the model that answered, and is not
  an echo: a request for the `openrouter/free` router came back naming the free model it routed to. A
  versioned id is judged exactly, with no normalization (a dated slug or a `:variant` suffix is a
  different name). A router path with no digit (`openrouter/free`, `openrouter/auto`) is a selector with
  no constraint: each routed model is recorded as provenance, with an `observed` caveat, and nothing is
  enforced. An alias id comes back as the alias, so it cannot reveal which snapshot behind it served the
  call. The response also names the upstream `provider`; the adapter records it, never compares it, and
  writes it with token counts and cost to the call's stderr.
- **Egress:** OpenRouter, which forwards the content to the upstream provider hosting the model.
  `data_collection: "deny"` restricts routing to providers that do not retain or train on prompts; many
  free (`:free`) models are refused under it ("No endpoints found matching your data policy").
- **Thinking:** separable — `reasoning.effort`; the service ignores it for models without reasoning.
- **Cost:** OpenRouter bills per token, against the key's credit. Set a credit limit on the key in the
  OpenRouter dashboard; aimesh does not cap spend.
- **Host lane:** a `--reviewer` seat passes any model id through, but `--set author_remediator.model=`
  takes a model-catalog key and no OpenRouter catalog entry ships, so add one
  (`modelCatalog.<key>.adapters.openrouter.modelArg`) to drive the host lane through OpenRouter.
- **Status:** verified against the live API (key probe, model listing, completions, the router test
  above, error shapes) and end to end through a report review and a two-explorer exploration. `go test`
  uses a local fake server only.

## ACP-client adapters

Another adapter family drives any CLI that exposes an **[ACP](https://agentclientprotocol.com/) (Agent
Client Protocol)** server over stdio, as a *client* (`modelcall/acpagent`, **experimental**). One generic
code path backs every ACP CLI (no per-CLI parser).

**There is no fixed ACP catalog — and no `acpagent.Recipes()`.** ACP standardizes the *protocol*, not
how you start the server (each CLI picks its own flag: `--acp`, `acp`, `--acp --stdio`), and the set of
ACP-capable CLIs is open-ended. So an ACP adapter is **user configuration, not code**: each instance is
an entry under `acpAdapters` in the shared `~/.aimesh/adapters.yaml`, e.g.

```yaml
acpAdapters:
  acp-gemini:
    title: "ACP: Gemini"
    path: /path/to/gemini
    args: ["--acp"]
    model: gemini-3.5-flash   # the model the session reported at validation; the instance's default model
```

Add one from the **CLI** — `aimesh explore setup --acp add --path <bin> [--acp-arg <a>] [--title <t>]` or
`aimesh review setup --acp add --path <bin> [--acp-arg <a>]` (both also support `--acp detect` to probe
first and `--acp remove --name <k>`) — or by editing that file directly. Detection probes `--help`, then
confirms with a real `initialize` + `session/new` handshake, filling in the launch args, a suggested
title, and the model the session reports. Both apps resolve `acpAdapters` like a shell recipe — the
generic driver is parameterized per instance, so any ACP-capable CLI works with no code change.

**An instance may not take a shipped adapter's name** (or `fake`, the internal test adapter's): it would
replace that adapter, and its identity evidence, for every profile, roster and panel that names it.
`setup --acp add` refuses such a name, and both apps refuse a hand-edited file holding one at load with a configuration error (exit 3) naming the file, each clashing entry
and the adapter it clashes with. Rename the entry by editing the file, or remove it with
`aimesh review setup --acp remove --name <k>` or `aimesh explore setup --acp remove --name <k>` (user
file), or `aimesh review setup --acp remove --scope project --name <k>` (project file); the removal
command loads the file without refusing the entry it is removing.

An instance launches from the path saved with it, so `aimesh review setup --adapter <instance> --path
<bin>` is refused (exit 2); re-save it with `--acp add --name <instance> --path <bin>` instead.

**Per-call flow.** Spawn `<bin> <acp-args>`; `initialize` (advertising *no* filesystem or terminal
capability); `session/new` with the call's working directory (the containment copy in a review, a fresh
empty temporary directory in an exploration); request a **read-only** session mode (`ask` preferred over
`plan` — a Q&A responder rather than a codebase-searching agent) when the agent offers one; select the
requested model; `session/prompt`; aggregate the streamed `agent_message_chunk`s. The task content is
always **inline in the prompt**. Any permission request the agent sends is cancelled. The read-only mode
is a request the agent honors, not something the adapter enforces.

**Model selection and evidence.** The adapter selects the requested model through the session's model
config option (`session/set_config_option`, reading the selection back) or the legacy
`session/set_model`. The requested model must match an offered value exactly, ignoring case and a
trailing `[...]` parameter suffix; when the agent offers no match, the call is refused **before the
prompt is sent** (`ErrModelUnavailable`). A confirmed selection is recorded as `invocation_tag` /
`accepted` — the agent echoing our own choice proves nothing about what served the prompt. With no model
requested, the session's current model is recorded as `cli_status` / `reported`, and an unsolicited model
change during the turn is also `reported`. No ACP channel is proving evidence, so an ACP call never
verifies and never fails on identity.

**Payload.** Agentic CLIs narrate around their answer ("Searching the codebase…") and may fence it; the
adapter surfaces the embedded JSON object as `Result.Payload` (fence/prose-tolerant) while keeping the
full turn in `Stdout` for audit. Consumers parse `Payload` when present, else `Stdout`.

**Fit.** Best where a CLI speaks ACP and you want its session-based model selection and read-only
modes. Because ask mode makes the CLI a chat responder over inline content, it suits review (analyze an
artifact) and explore (answer a task) alike — though a strict multi-field consumer (explore's
explorer/collator schema) still depends on the underlying model conforming, which agentic models do
inconsistently; a non-conforming response is dropped, never silently accepted.

- **Status:** verified-local — `cursor-acp` completed a real review run with `composer-2.5` and a real
  exploration (two blind explorers → synthesis); `devin-acp` completed a review. `gemini-acp`'s
  `session/new` is account-gated (Gemini Code Assist individual → Antigravity) on the capture machine;
  `copilot-acp`/`opencode-acp`/`qwen-acp` are spec-derived (their CLIs were not installed to capture).

### The self-report wrapper

`agy-cli` and `devin-cli` obtain identity through a **self-report wrapper**: the review, adjudication and
remediation prompts ask the model to wrap its schema-valid answer as

```json
{ "modelIdentity": {"model": "...", "effort": "...", "source": "self_report"}, "result": <the app's own result schema> }
```

The recipe's `ParsePayload` strips the wrapper so the app's strict, unknown-fields-rejecting parser only
ever sees `result`; `ParseIdentity` reads the reported model (a bare object whose only keys are
`model`, `effort` and `source` is also accepted; an answer that merely has a `model` field is not). This is **one call per lane — no hidden probe or extra spend**. A self-report is evidence of
kind `self_report`, so it can never be classified `verified` and never fails a call.

## Adding an adapter

Supporting a new provider CLI or hosted API is a **recipe in
[modelcall](https://github.com/Tim-Butterfield/modelcall)**, not an aimesh change — its README covers
the recipe fields, the evidence kinds, the echo test and the required tests. Everything aimesh knows
about adapters is derived from modelcall's registries (`shell.Recipes()`, `httpapi.Recipes()`): the
review adapter catalog, the MCP/ACP `--adapter` validation, doctor, and both apps' labels
(`internal/adapterinfo`). So a modelcall release that adds an adapter makes it selectable in review
profiles and explore rosters with no aimesh code.

1. **Take the release:** `go get github.com/Tim-Butterfield/modelcall@<version>` and `go mod tidy`.
2. **Fix any API change** the release made to identifiers aimesh uses.
3. **(Optional) labels and catalog entries.** `internal/adapterinfo` labels an adapter from its key
   (title-cased, a trailing `-cli` dropped), a hosted API's title, and the recipe's egress destination as
   its provider; add an override there only if that reads wrong. Adding `modelCatalog` entries that map
   a canonical model profile to the adapter's model argument makes it nicer to select in the setup
   wizard — see [configuration.md](configuration.md).
4. **Verify:** `make gate` (build/test/boundary/golden-run) stays green, and `aimesh review doctor` /
   `aimesh explore doctor --roster <names it>` both list the new adapter's availability once its binary
   path is recorded (`aimesh review setup --adapter <name> --path <bin>`).

**Adding an ACP CLI instead.** If the CLI exposes an ACP server over stdio, don't write a shell recipe —
and don't write any code at all. Add an **instance** under `acpAdapters` in the shared
`~/.aimesh/adapters.yaml` (`{title, path, args, model}`) — via `aimesh explore setup --acp add` /
`aimesh review setup --acp add`, or by hand. The generic driver handles the handshake, read-only mode
request, model selection, streaming, identity, and payload extraction — so there is no per-CLI parser.
Both apps discover it like a shell recipe; add `adapters`/`modelCatalog` seed entries the same way (see
[configuration.md](configuration.md)). Tests use the in-package fake ACP server (a re-exec helper
process) — no real CLI or spend.

For a precise, do-this-then-that runbook (including for an AI coding agent), see
**[AGENTS.md → Adding a model adapter](../AGENTS.md#task-adding-a-model-adapter)**.

See [modelcall README](https://github.com/Tim-Butterfield/modelcall/blob/main/README.md) for the library contract, and
[model-identity.md](model-identity.md) for how a new adapter's identity signal is judged and recorded.
