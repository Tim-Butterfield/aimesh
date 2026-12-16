# aimesh

**Governed, provider-diverse orchestration for multiple AI models — as a reusable library and two applications.**

`aimesh` is a Go repository: two applications and the substrate they share (workspace containment, path confinement, the MCP and ACP transports, configuration, audit, a halt taxonomy), built over **modelcall**, a separately published library that invokes models and judges which model actually answered. Every adapter a modelcall release ships is available in aimesh with no aimesh change.

| Component | What it is |
|---|---|
| **[modelcall](https://github.com/Tim-Butterfield/modelcall)** (dependency) | A zero-dependency library module (`github.com/Tim-Butterfield/modelcall`): one call contract over provider CLIs, OpenAI-compatible HTTP servers and ACP agents, with an identity judge that never claims more than the evidence shows. See [modelcall README](https://github.com/Tim-Butterfield/modelcall/blob/main/README.md). |
| **[modelteam](https://github.com/Tim-Butterfield/modelteam)** (dependency) | A library module (`github.com/Tim-Butterfield/modelteam`) built only on the standard library and modelcall: it runs one brief through a lead model and worker models. aimesh uses it for the optional review remediation team; every policy stays in aimesh's hooks. |
| **[`internal/review/`](internal/review/)** | A **provider-diverse, governed AI review orchestrator**. One or more reviewer models — through any adapter — review an artifact against its intent (code, a design or architecture doc, a spec, a README, a changeset); a single host authority adjudicates the findings; then it **reports**, **patches**, or **applies** the accepted changes. Reviewers stay read-only; only the host writes. |
| **[`internal/explore/`](internal/explore/)** | An **exploration / research orchestrator**. N independent *explorers* answer the same app-formulated task blind and in parallel; one *collator* synthesizes the responses under a mode-specific contract (findings + disagreement register, catalog, shortlist, comparison, forecast, …) — with any count or ranking computed by the host, never asserted by a model. |
| **[`cmd/aimesh/`](cmd/aimesh/)** | The single binary. Both domains are reached as subcommands of it (`aimesh review …`, `aimesh explore …`); there is no separate per-domain executable and no web UI. |

The two domains are deliberately separate — they share one governance substrate (`internal/…`) instead of forking it, but keep their own domain models (review lanes vs. explorer panels) and surfaces (CLI, ACP, MCP).

## Why it exists

Running one model and trusting the result is easy. Running *several* models — different providers, at different reasoning depths — and combining their output **without silently trusting the wrong model, leaking a workspace, or fabricating agreement** is the hard part. The shared substrate and modelcall make that safe and repeatable; reviewmesh and exploremesh are two products that need it.

Governance guarantees that hold across every component:

- **Honest model identity.** Every model call's identity is judged from the evidence its executor returns and recorded with its evidence tier and status (`verified`, `observed`, `ambiguous`, `accepted`, `reported`, `self_reported`, `unknown`, `mismatch`) on every surface, so an unverifiable seat never reads like a verified one. Only a **proven** mismatch — proving evidence that a model other than the requested one served the call — fails the call and halts the run; every weaker identity is a recorded caveat, and findings are judged on their content. See [docs/model-identity.md](docs/model-identity.md).
- **Containment.** Review runs each model in a writable, isolated copy of the workspace and halts (M5) if the model mutates it; explore runs models in an empty temporary directory. Read-only CLI modes are requested where a CLI offers them, not enforced. Only the host applies changes to your files.
- **A closed halt taxonomy.** Every failure maps to a documented class with a deterministic exit code — no ambiguous states.

See **[docs/architecture.md](docs/architecture.md)** for how these are enforced across the monorepo.

## See it work

- **[docs/examples.md](docs/examples.md)** — review and exploration runs you can reproduce with no
  model and no cost, including runs that fail on purpose.
- **[docs/case-studies/](docs/case-studies/README.md)** — records of real runs: one bug traced from
  two blind reviewers to a verified fix, two models disagreeing in an exploration, a 19-run review
  of this repository (what its 318 accepted findings do and do not mean), and how each kind of
  failure stops a run.

## Repository layout

```
aimesh/                      module: github.com/Tim-Butterfield/aimesh  (the application)
├── go.work                  # workspace tying the modules together
├── cmd/aimesh/              # the single aimesh binary
├── internal/
│   ├── review/              # the review domain
│   ├── explore/             # the explore domain
│   ├── cli/                 # the root CLI: shared commands, dispatch to the domains
│   └── …                    # the shared substrate: workspace, scope, mcp, acp, config, identity, fault, audit, …
├── scripts/                 # module: .../aimesh/scripts   (repo tooling: boundary check)
├── docs/                    # architecture, configuration, adapters, security, glossary, schemas
├── testdata/                # fixtures for the root module's tests
└── Makefile                 # build/test/gate targets
```

**modelcall is a separate Go module; the two domains are not.** A module is a unit of versioning and
distribution, not organization — modelcall is published on its own (the root module
requires a released version of it), while `review` and `explore` are never
released independently and have exactly one consumer. They are therefore internal packages of the one
application, which is also why refactoring across them costs nothing.

The dependency direction is one-way and enforced by `make boundary-check` (part of the standard gate,
which CI runs on every push to `main` and every pull request): **aimesh imports modelcall; modelcall imports nothing
from aimesh and nothing outside the standard library; the two domains never import each other.** Inside
one module the static check is the only thing holding that last rule, which is why it is not optional
(see [CONTRIBUTING.md](CONTRIBUTING.md#the-modelcall-boundary)).

## Quick start

Requires **Go 1.26+**.

Both domains run real model CLIs you have installed and authenticated yourself (Claude Code, Codex,
Ollama, …) or [hosted APIs](docs/adapters.md#hosted-api-adapters) reached with your own API key;
there is no demo adapter for real use (to see the pipeline without a model, use
[docs/examples.md](docs/examples.md)). A shell adapter finds its CLI on `PATH` by name and needs no
configuration to be used. **Most runs are composed in the call itself** — a person at a shell, or an
agent driving `aimesh` over MCP or ACP, names the panel per run and never touches a config file. On
the CLI a saved profile is the optional shortcut that lets a no-flag run mean something; a fresh
install ships the `default` profile **unconfigured**, and `doctor` says so honestly until you save
one. The MCP and ACP servers need no setup at all — see
[Pointing an MCP or ACP host at it](#pointing-an-mcp-or-acp-host-at-it).

**1. Install `aimesh`.** There is one binary; `review` and `explore` are subcommands of it. Prebuilt
archives for macOS and Linux (and an experimental Windows one) are on the
[Releases page](https://github.com/Tim-Butterfield/aimesh/releases); each carries a signed build-provenance
attestation you can check with `gh attestation verify <archive> --owner Tim-Butterfield`. Or build
from a clone, which needs nothing but Go:

```bash
git clone https://github.com/Tim-Butterfield/aimesh.git
cd aimesh
go install ./cmd/aimesh
```

`go install` requires no `make` and behaves identically on macOS, Linux and Windows. It installs into
`go env GOBIN`, falling back to `$(go env GOPATH)/bin` when `GOBIN` is unset — print the destination
with `go env GOBIN GOPATH`.

If you have `make`, `make install` runs that same `go install` and additionally removes stray
`reviewmesh` and `exploremesh` binaries from the install directory. That cleanup is its only extra
behaviour, so skip it freely on a fresh clone.

**Put the install directory on your `PATH`** if it is not already, then confirm with
`aimesh --version`:

```bash
# macOS / Linux (bash, zsh) — add to your shell profile to make it permanent.
# If you set GOBIN, use "$(go env GOBIN)" instead.
export PATH="$PATH:$(go env GOPATH)/bin"
```

```powershell
# Windows (PowerShell) — for the current session; use the Environment Variables UI to persist it.
# If you set GOBIN, use "$(go env GOBIN)" instead.
$env:Path += ";$(go env GOPATH)\bin"
```

**2. Compose a panel in the call and price it.** `--dry-run` resolves everything, reports every
configuration error a real run would hit, and spends nothing:

```bash
# review — an ordered blind reviewer panel. The host lane (author_remediator) is the one seat that
# must name a model-catalog key (`aimesh review list` shows them); it is never passed through.
aimesh review run --dry-run --report . \
  --reviewer adapter=claude-code,model=sonnet \
  --reviewer adapter=codex-cli,model=gpt-5.5 \
  --set author_remediator.adapter=claude-code --set author_remediator.model=claude-code-default

# explore — two or more explorers plus a collator. `model` is the slug the adapter's own CLI accepts.
aimesh explore run "evaluate approach X" --criteria "correctness,risk" --dry-run \
  --explorer adapter=claude-code,model=sonnet \
  --explorer adapter=codex-cli,model=gpt-5.5 \
  --collator adapter=claude-code,model=opus
```

The adapter must be one aimesh defines (a shell recipe, a hosted-API recipe, or an ACP instance you added); a model that is
not a catalog key is handed to the adapter verbatim and reported as `passthrough`. Over MCP the same
composition is the `panel` argument; over ACP it is `_meta.<domain>.panel` — see
[docs/mcp.md](docs/mcp.md) and [docs/acp.md](docs/acp.md). Drop `--dry-run` to run.

**Before your first run, launch each provider CLI once yourself** and answer whatever it asks (folder
trust, login, an update nag). An adapter deliberately never answers a first-run prompt on your behalf, so
a CLI still sitting on one will hang or exit empty — see
[docs/adapters.md → First-run preflight](docs/adapters.md#first-run-preflight--run-each-cli-once-yourself).
Each CLI is installed and authenticated by you — the apps detect and safely probe binaries but never log in for you. See **[docs/configuration.md](docs/configuration.md)** and **[docs/adapters.md](docs/adapters.md)**.

**3. Optionally, save a panel as a profile** so a no-flag run means something. Record a binary path
only for a CLI that is **not** on `PATH`; paths go to the shared `~/.aimesh/adapters.yaml` both
domains read, so recording one once serves both:

```bash
# review — guided: detect CLIs, record binary paths, assign the panel and lanes
aimesh review setup --interactive

# explore — non-interactive; ORDER is preference order, and a panel needs >= 2 explorers
aimesh explore setup --profile default \
  --explorer adapter=claude-code,model=sonnet \
  --explorer adapter=codex-cli,model=gpt-5.5 \
  --collator adapter=claude-code,model=opus

# a CLI that is not on PATH
aimesh review setup --adapter codex-cli --path /opt/tools/bin/codex
```

Then verify without spending anything. Both `doctor` commands exit `0` when the panel is ready and `3`
when they found something, and `--json` reports the same verdict as `ok`, so a script never has to
choose which to trust:

```bash
aimesh review doctor                   # adapter binaries, profiles, surfaces
aimesh review list --json              # adapters + modelCatalog + profiles: what a caller can compose from
aimesh explore doctor                  # explorer/collator readiness for the saved panel
aimesh explore doctor --probe          # + a bounded `<binary> --version` probe: no model call, no spend
```

**4. Run.** With a saved profile, a review or an exploration needs no panel flags — and both make
real model calls through the CLIs you configured:

```bash
aimesh review run --report .        # review the working tree, findings only

aimesh explore run --purpose "evaluate approach X" --criteria "correctness,risk"
```

`aimesh` is a single static binary. Each domain is reached by its own noun:

- **review** — `aimesh review run|list|doctor|setup|config|acp|mcp` — see **[docs/review.md](docs/review.md)**
- **explore** — `aimesh explore run|export|list|doctor|setup|acp|mcp` — see **[docs/explore.md](docs/explore.md)**
- **shared** — `aimesh init`, `aimesh doctor`, `aimesh agents-md`, `aimesh clean` (remove prior run artifacts; see [docs/security.md](docs/security.md#audit-artifact-sensitivity)), `aimesh mcp`

### CLI vs MCP/ACP configuration

- **CLI** — reads saved configuration: `aimesh review setup` and `aimesh explore setup` write profiles,
  the model catalog and recorded adapter paths. There is no web workbench.
- **MCP and ACP** — read **no** aimesh configuration. Their adapters, write grant and optional root
  ceiling come only from the arguments (or environment) the host starts them with, and every call
  composes its own panel and declares its own absolute paths. A workspace's `.aimesh/` still receives
  run records, but is never read as configuration.

**Driving it from an agent.** `aimesh agents-md` prints the guide an agent should read before its
first call — the same document the `agents_md` MCP tool returns, so an agent arriving by either route
gets identical guidance. It covers host setup, composing a panel per call, pricing it with a dry run,
and how to read agreement, identity and scope honestly.
[Pointing an MCP or ACP host at it](#pointing-an-mcp-or-acp-host-at-it) below shows the server entry.

## Development

The workspace spans two Go modules (the application and `scripts/`), so build/test go through workspace-aware `make` targets rather than a single root `go build ./...`:

```bash
make gate         # fmt + vet + staticcheck + build-all + test-all + race-all + boundary-check + both golden runs
```

Individual targets: `make build-all`, `make test-all`, `make boundary-check` (enforces the modelcall import boundary), `make golden-run` / `make golden-run-exploremesh` (assert each domain's behavior is unchanged against a golden fixture), `make windows-build` (cross-compile for `GOOS=windows`; not part of the gate). See **[CONTRIBUTING.md](CONTRIBUTING.md)**.

## Documentation

- **[docs/README.md](docs/README.md)** — the documentation index
- **[docs/architecture.md](docs/architecture.md)** — components, the modelcall boundary, layering, halt taxonomy, exit codes
- **[docs/configuration.md](docs/configuration.md)** — config files, precedence, adapters/models, per-app profiles, surface ceilings, environment variables
- **[docs/adapters.md](docs/adapters.md)** — the adapter contract, per-provider recipes, and how to add one
- **[docs/model-identity.md](docs/model-identity.md)** — evidence tiers and identity capture
- **[docs/acp.md](docs/acp.md)** — the ACP surface in both apps: method mapping, launch flags, per-turn scope, `_meta` contracts
- **[docs/mcp.md](docs/mcp.md)** — the MCP surface in both apps: tools, job shape, error model, surface parity
- **[docs/prompts.md](docs/prompts.md)** — reviewmesh's prompt and result contracts, and the authority/context block
- **[docs/security.md](docs/security.md)** — what leaves the machine, containment, remediation gating
- **[docs/glossary.md](docs/glossary.md)** — terminology
- **[CONTRIBUTING.md](CONTRIBUTING.md)** — build/gate workflow and the modelcall boundary in practice
- **[AGENTS.md](AGENTS.md)** — orientation + task runbooks for AI coding agents working *on* this repository (e.g. adding an adapter)
- **`aimesh agents-md`** ([source](internal/agentguide/AGENTS.md)) — the guide for an agent *driving* aimesh: composing panels per call, dry runs, reading results honestly
- **[modelcall README](https://github.com/Tim-Butterfield/modelcall/blob/main/README.md)** — the model-invocation library: identity statuses, what each built-in adapter can establish, authority boundaries
- Go API reference: `go doc ./...` in any module.

## Status

modelcall and modelteam are **separately published** modules: both are v0 with unstable APIs, and the root module requires each at a released version. Both apps ship three surfaces: a CLI, an **ACP server** (`aimesh review acp` / `aimesh explore acp`, so an ACP-capable IDE can drive runs over stdio), and an **MCP server** (`aimesh mcp`, or `aimesh review mcp` / `aimesh explore mcp`, so an MCP-speaking agent can drive runs as tools — see **[docs/mcp.md](docs/mcp.md)**). They are held to a **surface-parity invariant**: every run-forming capability is to be expressible on all of them with identical fail-closed semantics; the capabilities not yet on every surface are listed in [docs/mcp.md → Surface parity](docs/mcp.md#surface-parity). The deliberate differences are transport mechanics and the **configuration source** — saved configuration for the CLI, launch arguments for MCP/ACP. On the CLI, write authority is bounded by config-visible per-surface **ceilings** (`cli: apply`, `ci: report`; `--ci` with a write mode is a usage error); on MCP/ACP it is the `--allow-writes` launch grant. **A run that names no mode reports and writes nothing on every surface** — `cli: apply` means `--apply` is permitted there, not that a plain `aimesh review run .` writes.

### Pointing an MCP or ACP host at it

The MCP and ACP servers need no aimesh setup. Name the adapters they may use in the host's server
entry: `--adapter <name>` when the CLI is on `PATH`, or `--adapter <name>=<path>` with the host OS's
variable syntax (`%VAR%` on Windows, `$VAR`/`${VAR}` and a leading `~` elsewhere). The host's agent
or you edit that file; aimesh never does.

Windows (for example a `config.json` listing MCP servers), with a CLI that is not on `PATH`:

```json
{
  "mcpServers": {
    "aimesh": {
      "command": "aimesh",
      "args": ["mcp", "--adapter", "devin-cli=%LOCALAPPDATA%\\devin\\cli\\bin\\devin.exe"]
    }
  }
}
```

macOS:

```json
{
  "mcpServers": {
    "aimesh": {
      "command": "aimesh",
      "args": ["mcp", "--adapter", "claude-code", "--adapter", "devin-cli=~/.local/bin/devin"]
    }
  }
}
```

`AIMESH_ADAPTERS` is the environment form. Every call composes its own panel from those adapters and
declares its own absolute `workspace`; `--root <dir>` optionally bounds what a call may declare.
Without `--allow-writes` aimesh changes no project content: `review_remediate` with `output: "patch"`
supplies the diff for the agent to apply. An ACP host uses the same flags with `aimesh review acp` or
`aimesh explore acp`.

**`review_doctor` and `explore_doctor` report the posture** — which launched adapters can be started,
and who performs writes (`writes: "aimesh"` or `"agent"`). Prefer them over the launch banner: the MCP
stdio spec permits a host to discard a server's stderr, so a message printed at launch may reach nobody.

reviewmesh runs an ordered **blind reviewer panel** (1..16 seats, host-computed agreement), judges an artifact against declared **authority documents**, and confines every path to the roots a call declares or a person types. exploremesh has app-owned **exploration modes** selected with `--mode`, and on the CLI, named **profiles** (ordered explorers + a collator + a default mode, with `--profile` / `--count` subset selection). Adapter binary paths and user-defined ACP instances are shared between the apps through `~/.aimesh/adapters.yaml`.

**Stated limitations.** CI is minimal on purpose: one workflow runs `make gate` on every push to `main` and every pull request, and the release workflow runs it again before cutting artifacts — the same command contributors run locally, so the two cannot drift. Nothing runs on a Windows or macOS runner. Windows support is coded for (drive-letter-agnostic root rules, reparse-point detection, NTFS stream stripping) and there is a `make windows-build` cross-compile target, but **Windows is not tested continuously and is untested against real CLIs**: it is not part of the standard gate or CI, and no adapter has been exercised against a real CLI there. The full test suite was run once on a Windows machine (local NTFS disk) before the v0.3.0 release and passed. On every change, the Windows-conditional code paths are exercised only *as branches* on any platform (by substituting the variable that selects them), which tests the decision the code makes — not the answer the filesystem gives it. One guarantee is genuinely **weaker** there rather than merely untested: there is no `O_NOFOLLOW` equivalent, so no-follow rests on the reparse-point checks alone. [docs/security.md → Platform matrix](docs/security.md#7-platform-matrix--where-each-guarantee-actually-holds) gives the per-guarantee answer. The per-adapter status legend in [docs/adapters.md](docs/adapters.md#status-legend) says which adapters are confirmed against a real CLI and which are not; [docs/security.md](docs/security.md) states plainly what containment does and does not stop.

A generic, experimental **ACP adapter** (`modelcall/acpagent`) additionally drives any [ACP](https://agentclientprotocol.com/)-capable model CLI (`devin`, `gemini`, `copilot`, `opencode`, `qwen`, …) over one protocol. A requested model the agent does not offer is refused before the prompt is sent; a selection the agent confirms is recorded as `accepted` (it echoes our own choice, so it is never `verified`). There is **no fixed ACP catalog**: each ACP adapter is a user-defined instance under `acpAdapters` in `~/.aimesh/adapters.yaml`, added by hand or with `setup --acp add` (CLI only). See [modelcall README](https://github.com/Tim-Butterfield/modelcall/blob/main/README.md#what-each-built-in-adapter-can-establish) and [docs/adapters.md](docs/adapters.md).

## License

[MIT](LICENSE) © 2026 Tim Butterfield. Security policy: [SECURITY.md](SECURITY.md).
