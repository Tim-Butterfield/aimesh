# Contributing to aimesh

Thanks for your interest. `aimesh` is a Go application — [`internal/review/`](internal/review/) and [`internal/explore/`](internal/explore/) behind the single [`cmd/aimesh/`](cmd/aimesh/) binary — built on the [modelcall](https://github.com/Tim-Butterfield/modelcall) library, a separate published module. Read [docs/architecture.md](docs/architecture.md) first; it explains the boundary that most of these rules protect.

## Prerequisites

- **Go 1.26+** — and nothing else. `make` is a convenience, not a requirement: every target wraps
  ordinary `go` commands, and `go install ./cmd/aimesh` installs the binary on its own.

## Build & test

Because the workspace spans two modules, a root `go build ./...` does **not** cover the nested `scripts/` module. Use the workspace-aware `make` targets:

```bash
make gate         # gofmt + vet + staticcheck + build + test + race + boundary-check + both golden runs
                  #   ← run this before every PR
```

Individual targets:

| Target | What it does |
|---|---|
| `make build-all` | build every workspace module |
| `make install` | install the `aimesh` binary into `GOBIN`, and remove any `reviewmesh` / `exploremesh` binary found there. Plain `go install ./cmd/aimesh` does the install part without `make`. |
| `make test-all` | test every workspace module (`-count=1`: the gate never trusts the test cache) |
| `make race-all` | every package under the race detector — the gate's check |
| `make race` | the fast subset (transports, stdio pumps, the run registry) for a quick local loop |
| `make staticcheck-all` | run the pinned staticcheck across every module (no install needed) |
| `make fmt-check` | fail on gofmt drift (`gofmt -l` alone exits 0, so its output is what is tested) |
| `make boundary-check` | enforce the modelcall import boundary (see below) |
| `make golden-run` | assert reviewmesh's behavior is unchanged against a golden fixture |
| `make golden-run-exploremesh` | the same behavior-unchanged assertion for exploremesh |
| `make fmt` / `make vet` | `gofmt -w .` / `go vet` across every module |
| `make windows-build` | cross-compile every module for `GOOS=windows` (**not** part of `make gate`) |
| `make dist` / `make smoke-dist` | build the release archives, and smoke the host archive from outside the repo — what the release workflow runs |

### Releases

A release is cut by pushing a tag: `git tag v0.2.0 && git push origin v0.2.0`. The
[release workflow](.github/workflows/release.yml) re-runs `make gate` on that commit, builds the
archives with `make dist` (version, commit and dirty flag stamped from the tag), smokes the host
archive, attests build provenance for every artifact, and publishes the GitHub Release. Nothing is
built on a laptop. A consumer verifies an archive with
`gh attestation verify <archive> --owner Tim-Butterfield`. Only a repository admin can create or move
a `v*` tag (a tag ruleset enforces it).

CI ([`.github/workflows/ci.yml`](.github/workflows/ci.yml)) runs `make gate` on every push to `main`
and every pull request and nothing else, so the Makefile stays the single definition of green; run it locally too, so
a red push never happens. The standard gate (`make gate`) must be green before a change lands. Both golden runs are part of it, so an intentional output change in either app means regenerating that app's baseline deliberately (`GOLDEN_UPDATE=1`), never loosening the comparison.

## The modelcall boundary

modelcall is a library meant to be published on its own, and its independence is mechanically enforced by `make boundary-check` (`scripts/boundarycheck`). It fails on:

1. **reverse imports** — modelcall importing any aimesh package;
2. **third-party dependencies** — modelcall depending, transitively, on anything but the standard library and its own packages;
3. **app ↔ app imports** — `internal/review` and `internal/explore` importing each other, test files included;
4. **`net/http` (or any `net/http/*`) dependency** inside modelcall — except `modelcall/httpapi`, the HTTP adapter, which may use `net/http` as a client only (no serving identifiers, and no other modelcall package may import it);
5. **app-domain vocabulary in a modelcall exported identifier** — the denylist `review`, `reviewer`, `finding`, `remediation`, `lane`, `roster`, `explorer`, `collator`, `synthesis`, `task`, `reviewmesh`, `exploremesh` (strict on exported identifiers; warn-only in comments of non-test files; test files skipped). A narrow, per-package **protocol exemption** may permit a word an external standard owns; there are none today. See `protocolExemptions` in `scripts/boundarycheck/main.go`;
6. **an uncited sunset marker** — see [Sunset-path code](#sunset-path-code-is-marked-where-it-is-written).

Practical rules of thumb:

- Model invocation and identity judgement (adapters, recipes, the `Call`/`Result` contract) go in **modelcall**, named in neutral vocabulary, with no aimesh names or policy.
- aimesh's substrate (containment, path confinement, the MCP and ACP servers, configuration, doctor, the halt taxonomy, audit, its identity seat policy) lives in the root module's `internal/` packages.
- Domain logic (review lanes/roles/`Finding`/adjudication; explorers/collator/task) stays in its **app**.

## Repository layout

```
cmd/aimesh/        the single binary (root module)
internal/review/   review domain (root module)  — imports modelcall and internal/*
internal/explore/  explore domain (root module) — imports modelcall and internal/*
internal/…         shared substrate + root CLI (root module)
scripts/           repo tooling (own go.mod)    — boundarycheck; stdlib only
docs/              cross-cutting docs, schemas, diagrams
testdata/          fixtures for the root module's tests
```

Add a new workspace module by creating its `go.mod` and adding a `use ./<dir>` line to `go.work`.

### Module dependencies (`go.work` is not enough)

`go.work` joins the modules for *building*, but **`go mod tidy` ignores it** — tidy resolves a single
module's imports as if the workspace did not exist. Two consequences to respect:

- **Every module declares its own dependencies.** A module that imports a package must `require` it
  even when a sibling already does; the workspace will happily build without the declaration, hiding
  the gap until someone consumes the module on its own.
- **modelcall and modelteam are published modules.** The root module requires released versions of
  `github.com/Tim-Butterfield/modelcall` and `github.com/Tim-Butterfield/modelteam`; there is no
  `replace`. To try aimesh against an unreleased checkout of either, point a workspace file outside version control at it (see
  [AGENTS.md → Adding a model adapter](AGENTS.md#task-adding-a-model-adapter)) rather than editing
  `go.mod`.

Together these keep each module independently buildable. Verify with the workspace turned off:

```bash
GOWORK=off go vet ./... && GOWORK=off go test ./...   # and likewise per module
```

## Tests

- Unit and integration tests run under `make test-all` and must be hermetic — no network, no real model CLIs. The deterministic **Fake** adapter (and reviewmesh's hidden `fake-smoke` profile wired to it) exists for exactly this reason, and it is a strictly **internal test harness**: both are env-gated behind `AIMESH_INTERNAL_FAKE=1` (documented here only — for contributors and tests, never a user knob). Without the gate, `fake` / `fake-smoke` fail resolution with the same fail-closed unknown-name error as any typo; tests set it per-test with `t.Setenv("AIMESH_INTERNAL_FAKE", "1")` (or in a package's shared helper/child env), and the golden-run scripts export it themselves. The user-facing `default` profile ships unconfigured, so tests select `fake-smoke` by name.
- `REVIEWMESH_FAKE_SCENARIO` selects the fake adapter's behavior (`valid`, `empty`, `malformed`, `churn`, `malformed_then_valid`, …) so a test can drive the retry, non-convergence and parse-failure paths. Like `AIMESH_INTERNAL_FAKE`, it is a **contributor/test knob only** and is deliberately absent from the user-facing docs; it does nothing unless the fake gate is also set.
- Tests that need a real provider are opt-in and never run in the standard gate. The genuinely-enforced gate is `REVIEWMESH_RUN_REAL_OLLAMA_MANAGER_SMOKE=1` (with `REVIEWMESH_OLLAMA_MODEL=<tag>`), which un-skips the real-Ollama manager smoke tests. `REVIEWMESH_SMOKE_*` and `REVIEWMESH_RUN_REAL_PROVIDER_TESTS` are **naming conventions only** — no test reads them for a value; the opt-in is running the command against the corresponding real-adapter smoke profile.
- The **golden run** captures reviewmesh's resolved plan, `call-status`, `run-state`, and `review-summary` against a fake-profile fixture. Regenerate it deliberately with `GOLDEN_UPDATE=1 make golden-run` when a change *intentionally* alters that output.

## Adding an adapter

The most common contribution is support for a new model CLI. Adapters live in the [modelcall](https://github.com/Tim-Butterfield/modelcall) repository: for a straightforward CLI that is one `Recipe` in its `shell/recipes.go`; every adapter implements the `modelcall.Adapter` contract and ends each call with `modelcall.Finish` (CLI flags never leak past the adapter). See [modelcall README → Custom adapters](https://github.com/Tim-Butterfield/modelcall/blob/main/README.md#custom-adapters). aimesh then picks the adapter up from a modelcall release with no code change — see [AGENTS.md → Adding a model adapter](AGENTS.md#task-adding-a-model-adapter) and **[docs/adapters.md](docs/adapters.md)** for taking the release and making the adapter selectable in reviewmesh lanes and exploremesh rosters.

## Coding conventions

- Match the surrounding code's style, naming, and comment density.
- Keep modelcall's exported API minimal and documented — it is treated as a contract.
- `gofmt` (`make fmt`) and `go vet` (`make vet`) should be clean.

### Sunset-path code is marked where it is written

Some code exists only to serve a protocol revision we intend to delete. **Mark it at the moment you
write it**, in the same commit — a comment naming it sunset-path and citing the removal task id:

```go
// SUNSET-PATH (MCP26-SUNSET): legacy `2025-06-18` only. `2026-07-28` has no pre-initialize state,
// so this branch is deleted — not renumbered, not generalized — when the legacy era is removed.
```

The reason is not tidiness. Transitional scaffolding that is never labelled becomes indistinguishable
from architecture within one reading, and the next person maintains it as though it were load-bearing.
Retrofitting the labels later means re-deriving *which* code was transitional, which is exactly the
knowledge that has already been lost by then.

**The task id is not decoration, and `make boundary-check` fails the build without it.** A
`SUNSET-PATH` comment that does not cite `MCP26-SUNSET` is a failure, in any `.go` file in the repo,
test files included. The reason is specific: the removal is performed by grepping for the id, so a
marker the grep does not find is a marker that does not exist. A marker that names only the concept
("legacy removal task") follows the convention in spirit and breaks it in letter, invisibly.

The live example is the MCP legacy era. Its removal task is tracked under the id **MCP26-SUNSET**;
its yes/no trigger (adoption of the modern era by the hosts we support, not a date) and the complete
site-by-site checklist are the `SUNSET-PATH` markers that cite it. The task is re-evaluated whenever an
MCP-related change is made, so it cannot silently become permanent.

## Pull requests

- Keep changes small and self-contained; each PR should leave `make gate` green.
- Describe what changed and why; note any intentional golden-run or schema changes.
- Security-sensitive changes: see [SECURITY.md](SECURITY.md).
