# AGENTS.md — instructions for AI coding agents working in `aimesh`

This file orients an AI agent (Claude Code, Codex, etc.) working in this repository. Humans: see
[README.md](README.md) and [CONTRIBUTING.md](CONTRIBUTING.md).

## What this repo is

A Go workspace (`go.work`) of two modules, plus one published library dependency:

- **`.`** (`github.com/Tim-Butterfield/aimesh`) — the application:
  - **`internal/review/`** — a governed AI **review** orchestrator (any artifact, not just code).
  - **`internal/explore/`** — a multi-model **exploration** orchestrator.
  - **`internal/cli/`** — the root CLI: shared commands, and dispatch to the two domains.
  - aimesh's own substrate, shared by both domains: `internal/workspace` (containment copies),
    `internal/scope` (root confinement), `internal/identity` (seat identity policy and wire vocabulary),
    `internal/mcp` and `internal/acp` (the MCP and ACP server transports), `internal/fault` (halt
    taxonomy and exit codes), `internal/audit`, `internal/config`, `internal/doctor`,
    `internal/localstate`, `internal/launchflags`, `internal/httpident`, `internal/adapterinfo`
    (shipped adapter names and labels, derived from modelcall) and others.
  - **`cmd/aimesh/`** — the single binary.
- **`scripts/`** — repo tooling (the boundary check).
- **[modelcall](https://github.com/Tim-Butterfield/modelcall)** (`github.com/Tim-Butterfield/modelcall`,
  a separate repository required in `go.mod`) — the model-invocation library: the call and identity
  contract, the shell, HTTP and ACP-client adapters, and a test adapter. It has no third-party
  dependencies. See its [README](https://github.com/Tim-Butterfield/modelcall/blob/main/README.md).
- **[modelteam](https://github.com/Tim-Butterfield/modelteam)** (`github.com/Tim-Butterfield/modelteam`,
  a separate repository required in `go.mod`) — the lead/worker library: it runs one brief through a
  lead model and worker models over modelcall, and depends on nothing but the standard library and
  modelcall. aimesh uses it only for the review remediation team (`remediation_worker`), and keeps every
  policy in its own hooks around each call.

## Ground rules (do not violate)

1. **The library boundary is mechanically checked and mandatory** (`make boundary-check`, part of
   `make gate`, which CI runs on every push to `main` and every pull request; run it locally before pushing).
   The check runs against the modelcall source the build resolves (`go list -m`), and fails if it
   cannot locate it:
   - modelcall imports nothing from aimesh, and depends on nothing but the standard library and its
     own packages.
   - Only `modelcall/httpapi` may depend on `net/http`, and only as a **client** (no serving
     identifiers); no other modelcall package may import it.
   - `internal/review` and `internal/explore` must not import each other, test files included.
   - No app-domain vocabulary in a modelcall **exported** identifier (`review`, `lane`, `finding`,
     `explorer`, `collator`, `roster`, …). Invocation and identity logic goes in modelcall with
     neutral names; policy and domain logic stay in aimesh.
2. **Discover, don't hardcode.** Both apps build their adapter set from `shell.Registry`,
   `httpapi.Registry` and `acpagent.Registry`, and take shipped names and labels from
   `internal/adapterinfo`. Never hardcode a per-app list of adapter names: an adapter modelcall adds
   must work in aimesh with no aimesh change.
3. **Governance invariants** (never weaken): no silent model substitution — a **proven** identity
   mismatch (proving evidence that violates the seat's constraint) fails the call and halts the run
   (review: Class E; explore: a model fault; both exit 5), and anything weaker is a recorded caveat;
   review runs models in a writable isolated workspace copy whose mutation is detected and halts (M5),
   explore runs them in an empty temporary directory, and CLI read-only modes are requested, not
   enforced; the host is the only writer to your files; every path is
   judged by the one `internal/scope` resolver against roots declared per call (MCP/ACP: absolute
   paths, inside the operator's optional `--root` ceiling) or typed (CLI), with a denylist inside them that
   no caller can override — secrets, `.git` and `.aimesh` never waivable, agent/IDE configuration
   waivable only by the operator, one path at a time (a refusal is M6, never a silently shortened prompt); counts and rankings are
   computed by the host, never asserted by a model; all config writes go through `internal/config`'s
   store.
4. **Surface parity.** A run-forming capability must be expressible on the CLI, over ACP **and** over MCP
   with identical fail-closed semantics. Adding one to a single surface is a parity break, not a
   feature — see [docs/mcp.md → Surface parity](docs/mcp.md#surface-parity). The stated per-surface
   difference is the **configuration source**: the CLI reads saved configuration; the MCP and ACP
   servers read none and take their adapters and write grant from launch arguments
   (`--adapter`/`AIMESH_ADAPTERS`, `--allow-writes`), with every panel composed per call.
5. **Keep the gate green.** Every change must leave `make gate` passing. Both golden runs are part of
   it (`golden-run` for review, `golden-run-exploremesh` for explore) — an intentional output change
   means regenerating that app's baseline deliberately (`GOLDEN_UPDATE=1`), never loosening it.

## Build / test / verify (run from the repo root)

```bash
make gate        # fmt-check + vet + staticcheck + build-all + test-all + race-all + boundary-check + both golden runs   ← the required gate
make build       # build every workspace module (alias for build-all)
make test        # test every workspace module (alias for test-all)
make vet         # go vet across all modules
make install     # install the aimesh binary into GOBIN (plain: go install ./cmd/aimesh)
```

Tests are hermetic: no network, no real model CLIs. Real-provider tests are opt-in behind env vars and
never run in the gate.

## Task: Adding a model adapter

A model adapter is a recipe in the [modelcall](https://github.com/Tim-Butterfield/modelcall)
repository, not in aimesh; its README covers recipes, evidence kinds and the required tests. aimesh
picks up every adapter a modelcall release ships with no code change: the review adapter catalog, the
MCP/ACP `--adapter` validation, doctor and both apps' labels all derive from modelcall's registries.

**Taking a new modelcall release:**

1. Update the requirement:
   ```bash
   go get github.com/Tim-Butterfield/modelcall@<version>
   go mod tidy
   ```
2. If the release renamed or removed an identifier aimesh uses, fix the call sites. If a derived label
   reads wrong (`internal/adapterinfo` title-cases the key and takes a hosted API's title and a recipe's
   egress destination), add an override there.
3. **Verify:**
   ```bash
   make gate                                      # must stay green (incl. boundary-check + both golden runs)
   go run ./cmd/aimesh review doctor              # new adapter listed once its path is recorded
   go run ./cmd/aimesh explore doctor --profile P # or --roster R; P/R names the adapter
   ```
   `doctor` reports the adapter's binary availability without spending tokens. A real invocation (a
   review or exploration whose panel selects the adapter) is what exercises identity extraction — that
   spends tokens and is opt-in.

To build aimesh against a local modelcall checkout before a release, use a workspace file outside
version control rather than editing `go.mod`. Setting `GOWORK` makes `go work init` write that file
instead of the checked-in `go.work`:

```bash
GOWORK=<scratch>/go.work go work init <abs-path-to-aimesh> <abs-path-to-aimesh>/scripts <abs-path-to-modelcall>
GOWORK=<scratch>/go.work make gate
```

**Taking a new modelteam release** is the same: `go get github.com/Tim-Butterfield/modelteam@<version>`,
`go mod tidy`, fix any call sites in `internal/review/manager/run/remediationteam.go`, then `make gate`.
modelteam requires modelcall, so a modelteam release can raise aimesh's modelcall version too; check
`go.mod` afterwards. A local modelteam checkout goes in the scratch workspace file the same way as
modelcall's.

**Availability on MCP/ACP.** The MCP and ACP servers read no saved configuration: a shell-recipe
adapter is available to them only when the host starts them with `--adapter <name>` or
`--adapter <name>=<path>` (or `AIMESH_ADAPTERS`), validated against `shell.Recipes()` and
`httpapi.Recipes()` by `internal/launchflags`. A new recipe is therefore nameable there the moment it
exists. User-defined ACP-client instances (below) live in saved configuration and are CLI-only.

> **HTTP APIs.** A service reached over HTTPS with no CLI is one `httpapi.Recipe` — base URL, key
> variable, evidence kind, egress, fixed request fields, attribution. `httpapi.Recipes()` ships the
> hosted-API presets, and both apps pick them up from there; `httpapi.OpenAICompatible` builds a recipe
> for any OpenAI-compatible server. It has no binary path; it is available when its key variable is set
> (or, keyless, only on a loopback address). aimesh applies `internal/httpident`'s options to every
> HTTP adapter it builds, so OpenRouter sees aimesh's own attribution and User-Agent. Tests use
> `httptest` servers, never the network. See
> [docs/adapters.md → Hosted-API adapters](docs/adapters.md#hosted-api-adapters).

> **The ACP-client adapter.** Besides shell recipes, modelcall ships an **experimental generic
> ACP-client adapter** (`modelcall/acpagent`) that drives any CLI exposing an ACP (Agent Client
> Protocol) server over stdio. There is **no fixed ACP catalog and no `acpagent.Recipes()`** — an ACP
> adapter is **user config, not code**: each instance is an entry under `acpAdapters` in the shared
> `~/.aimesh/adapters.yaml` (`{title, path, args, model}`), added via
> `aimesh explore setup --acp add --path <bin>` / `aimesh review setup --acp add --path <bin>` (both also
> offer `--acp remove`), or by editing that file by hand. `--acp detect --path <bin>` launches the CLI,
> probes `--help` and a real ACP handshake, and reports the launch args and the model the session
> reports without saving anything; `--acp add` runs the same probe and records the instance. Both apps
> then discover it like a shell recipe. The adapter selects the requested model through the session and
> refuses before prompting when the agent does not offer it; the confirmed selection is recorded as
> `accepted` (it is our own choice echoed back), never as proof. It requests a read-only `ask`/`plan`
> session mode, advertises no filesystem or terminal capability, cancels the agent's permission
> requests, and surfaces the JSON answer as `Result.Payload`. (Do not confuse it with the apps' own
> `acp` COMMANDS — `aimesh review acp` and `aimesh explore acp`, each app acting as an ACP *server* so
> another tool can drive it.)

Reference: [modelcall README](https://github.com/Tim-Butterfield/modelcall/blob/main/README.md) (the library contract and what each adapter can
establish), [docs/adapters.md](docs/adapters.md) (aimesh's adapter configuration) and
[docs/model-identity.md](docs/model-identity.md) (aimesh's identity policy and wire vocabulary).

## Where to put things (quick map)

- Model invocation and identity judgement (adapters, recipes, the call contract) → the
  [modelcall](https://github.com/Tim-Butterfield/modelcall) repository, neutral names, no aimesh imports.
- aimesh substrate (containment, path confinement, identity policy, config store, doctor, the ACP and
  MCP transports, halts, audit) → the matching `internal/` package.
- Review domain (the reviewer panel/seats, roles/lanes, `Finding`, adjudication, authority documents,
  prompts) → `internal/review/`.
- Exploration domain (explorers/collator/task, modes, canonicalization, synthesis) → `internal/explore/`.
- Anything both domains reach through one command (`init`, `doctor`, `agents-md`, `--version`, and the
  composed `mcp` server) → `internal/cli/`, which must stay a thin dispatcher.
