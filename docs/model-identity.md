# Model identity

Requesting a model through an adapter and getting a zero exit code is **not proof** that the model
you asked for is the one that answered. aimesh records, for every model call, what was requested,
what the evidence says served it, and how strong that evidence is — and it stops a run only when the
evidence **proves** that a different model answered.

The judgement itself belongs to the [modelcall](https://github.com/Tim-Butterfield/modelcall/blob/main/README.md#identity) library: each adapter
hands its evidence to one judge, which classifies it. aimesh adds two things on top, both in
`internal/identity`: the **seat policy** that turns a configured model name into the constraint a call
is judged under, and the **wire vocabulary** recorded in run files, projections and the published
schemas.

## The governing rule

**Only a proven mismatch fails a call. Everything weaker is a caveat.**

- **Proven mismatch** — proving evidence (wire tier `envelope`) shows that no model satisfying the
  seat's constraint produced the output. The call fails and the run halts:
  - **review**: halt Class **E**, reason `model_identity_mismatch`, exit code **5**. The call-status
    records `verificationStatus: "mismatch"`.
  - **explore**: a model fault with reason `model_identity_mismatch` (halt class `model`), exit code
    **5**, on any governed role — an explorer, the collator, a canonicalizer, or the identity
    pre-flight. An explorer is never silently dropped instead.
- **Anything else** — `verified`, `observed`, `ambiguous`, `accepted`, `reported`, `self_reported`,
  `unknown` — is recorded and surfaced to the reader. Anything other than `verified` is shown as a
  caveat. None of them drops, downgrades, refuses or reorders a response.

A call an executor refuses before the prompt because it does not offer the requested model (an error
wrapping modelcall's `ErrModelUnavailable`, such as an ACP agent with no matching selection) also halts
rather than running another model: review halt Class **D**, explore halt class `model`, both with
reason `model_unavailable` and exit code **5**.

The content of a finding determines whether it is valid; a recorded identity never does. A halt on a
proven mismatch is not a judgement of the answer's quality: it refuses to present one model's work
under another model's name.

This is a claim about what is *knowable*. We can **ask** a CLI to use a model; we can rarely make it
**prove** it did. Every signal available is one of:

- a **provider-sourced** record the executor passes through (Claude Code's `modelUsage`, OpenRouter's
  response `model`) — evidence, because it comes back from the provider rather than from our own
  argument;
- an **executor report** not shown to reflect substitution (a local server's response `model`);
- the executor **accepting our selector** and saying nothing else (`ollama run <tag>`, an ACP agent
  confirming the model we selected);
- the model's **own claim** about itself, worth what any unverifiable self-report is worth; or
- **an echo of the argument we passed in**, which is no evidence at all.

That last category is why only proving evidence may fail a call. Codex's startup banner prints a
`model:` line — and an echo test (`--model totally-not-a-real-model-9x`) shows it printing that name
back verbatim. A channel that can never disagree with the request can never detect a substitution, so
`codex-cli` declares no evidence.

## The seat policy

Each seat names a model. `identity.Constraint` turns that name into a modelcall match constraint, with
no model catalog. A trailing parameter suffix, `[...]` or `(...)`, is ignored when classifying the
name, so `opus[1m]` is the bare word `opus`.

| Seat model | Example | Constraint |
|---|---|---|
| contains a digit | `claude-opus-4-8`, `gpt-5.6-sol`, `anthropic/claude-sonnet-5.5`, `Gemini 3.1 Pro (High)` | **Exact**: the served name must equal it, trimmed and lower-cased with a trailing `[...]` suffix ignored on both sides — or, for a name that does not itself end in an 8-digit date, be its dated snapshot `<name>-YYYYMMDD` (`claude-haiku-4-5` accepts `claude-haiku-4-5-20251001`) — or be the same model under the adapter's own naming rule from modelcall (a shell recipe's `Normalize`, or a shell recipe's or hosted API's `Resolves`: `grok-cli` serves `grok-4.7` as `grok-4.7-build`, `openai` serves `gpt-5.4-nano` as `gpt-5.4-nano-2026-03-17`). Nothing else is accepted. |
| empty | — | The executor's default; unconstrained. |
| a bare word with no digit and no `/` | `opus`, `sonnet`, `gpt-oss` | **Family**: any served model whose name contains the word as a whole token (tokens split on space, `-`, `_`, `/`, `.`, `:`, `[`, `]`, `(`, `)`, compared lower-case; a hyphenated alias must appear as the same run of tokens). |
| a path with no digit | `openrouter/auto`, `openrouter/free` | **Selector with no constraint**: whatever the router picks is recorded as provenance; nothing is enforced. |

**Known limitation: a `vendor/model` path with no digit is never enforced, on any adapter.** A router
selector (`openrouter/auto`) and a concrete model id (`deepseek/deepseek-chat`) look the same, and
modelcall does not yet say which names an adapter treats as selectors, so every such name is passed
through and its served model recorded as provenance only. Enforcing concrete ids depends on a future
modelcall release. To have a seat's model checked today, name it with a digit-bearing id.

Every bare word is enforced as a family. An alias whose word never appears in the served model's name
— claude-code's `default` or `opusplan` — therefore fails against proving evidence and halts the run;
name a concrete model (`claude-opus-4-8`) instead.

The model is always sent to the executor as configured; the constraint only decides how the evidence
is judged. Effort is requested and never verified.

The naming rules for an adapter are modelcall's alone; no aimesh setting widens what a served name
may be. For `grok-cli` that means: request the base model id (`grok-4.7`) and set `effort` separately
(`low`, `medium`, `high` or `xhigh`). modelcall refuses an effort-suffixed id such as `grok-4.7-high`
before anything is sent. A `-build` serving name for a different model is a mismatch; a name without
`-build` is `reported`, because it may be the request repeated back, and so can neither verify nor
fail the call.

## Statuses

The judged identity is recorded per call as `verificationStatus`:

| Status | Meaning | Effect |
|---|---|---|
| `verified` | Proving evidence: the sole or dominant producing model satisfies the constraint. | none |
| `observed` | Proving evidence, nothing to judge against (an unconstrained selector or an empty model). | caveat |
| `ambiguous` | Proving evidence lists several producing models and the constraint can be neither confirmed nor ruled out. | caveat |
| `accepted` | The executor accepted the selector and reported nothing else; no served model is recorded. | caveat |
| `reported` | The executor named a model through a channel not shown to reflect substitution. | caveat |
| `self_reported` | The model named itself, and the name agrees with the request. | caveat |
| `unknown` | No usable evidence, or a self-report naming a different model (inherently uncertain). | caveat |
| `mismatch` | Proving evidence: no producing model satisfies the constraint. | **halts the run** |
| `unverified` | Set by a non-identity halt (containment breach, cancellation, invocation failure, non-zero exit). | — |

A self-report is never labelled `verified`, and a self-report that disagrees with the request is
`unknown`, never `mismatch`.

## Evidence tiers

Alongside the status, each call records `identityEvidence`, the kind of signal behind it:

| Tier | modelcall evidence | Meaning |
|---|---|---|
| `envelope` | proving | A channel shown to reflect the model that produced the output. The only tier that can verify or fail a call. |
| `trace` | — | Reserved in the published vocabulary; no adapter produces it. |
| `cli_status` | reported | The executor or service reported a model. |
| `invocation_tag` | accepted | The executor accepted our selector and reported nothing else. |
| `self_report` | self-report | The model named itself. |
| `none` | none | No usable evidence. |

What each built-in adapter produces:

| Adapter | Tier | Source |
|---|---|---|
| `claude-code` | `envelope` | the `modelUsage` object, keyed by every model that produced output (an auxiliary model listed beside the answering one can make a call `ambiguous`) |
| `grok-cli` | `envelope` when the name carries grok's `-build` serving name; `cli_status` (status `reported`) otherwise | the `modelUsage` object of grok's JSON envelope. The `-build` rename is what shows the name came from xAI rather than from our own argument; a report of exactly the requested id, as under a cursor.com sign-in, could be that argument echoed back |
| `anthropic`, `openai` | `envelope` | the response's `model` field |
| `openrouter` | `envelope` | the response's `model` field; the upstream provider is recorded, never compared |
| `copilot-cli` | `cli_status` | the model named on copilot's `assistant.message` event |
| an OpenAI-compatible server | `cli_status` | the response's `model` field |
| ACP-client instances | `invocation_tag` with a model requested; `cli_status` with none | the session's model selection; a requested model the agent does not offer is refused before the prompt |
| `ollama` | `invocation_tag` | the local tag passed to `ollama run` |
| `agy-cli`, `devin-cli` | `self_report` | the `modelIdentity` object the model is asked to emit |
| `codex-cli`, `gemini-cli` | `none` | — |

The modelcall README lists the limits of each source:
[What each built-in adapter can establish](https://github.com/Tim-Butterfield/modelcall/blob/main/README.md#what-each-built-in-adapter-can-establish).

## Self-report wrapper

Adapters whose only evidence is a self-report are judged on an object the model is asked to emit. The
review prompts ask for a wrapper around the result:

```json
{ "modelIdentity": { "model": "<the model actually running>", "effort": "<actual effort>", "source": "self_report" },
  "result": { ... } }
```

A bare object whose only keys are `model`, `effort` and `source` is also read; an answer that merely
carries a `model` field among others is not a self-report. Every field is model-generated and never
authoritative; the prompts tell the model to omit `modelIdentity` rather than repeat the requested
name.

## Where identity is reported

Every surface reports it. The review call-status (`verificationStatus`, `identityEvidence`), the
model-verification record, the run outcome's identity caveats, the explore envelopes
(`identityStatus`, `identityEvidence`, `identityCaveat`) and the CLI, ACP and MCP projections all
carry the per-seat classification. An empty caveat list is the positive statement that every seat
verified — a different fact from a surface that simply didn't say.

## Manual identity-capture workflow

> **Opt-in and manual.** This workflow invokes real, authenticated CLIs and **may spend
> tokens/credits**. Nothing here runs as part of `go test ./...` — it's something you run
> deliberately, once, to confirm an adapter's evidence.

aimesh never authenticates a CLI, opens a browser/device login, stores secrets, or refreshes a
session — native auth, model access, and folder trust stay with each provider's own CLI. Capture is
purely about confirming *what identity signal that CLI exposes once you're already logged in*.

### Step 1 — the echo test (do this FIRST)

Before declaring any channel as evidence, establish that it can disagree with you. Ask for a model
that cannot exist, and for an alias or router that resolves to something else, and watch what the
channel says:

```sh
cd "$(mktemp -d)"
<cli> --model totally-not-a-real-model-9x -p 'reply with the single word: ok'
```

| What it does | What that means |
|---|---|
| errors / refuses the model | the channel validates against something real — proceed |
| reports a *different* model than the alias or router you asked for | the value came from the provider — a candidate for proving evidence |
| **reports `totally-not-a-real-model-9x` back** | **it is an ECHO of your argument. Declare `EvidenceNone` and stop.** |

Only a channel that names the model that actually served the call may be declared
`EvidenceProving`. Claude Code's `modelUsage` passes: a request for a bare alias came back naming the
model of another family that served it.

### Step 2 — capture commands

```sh
# envelope — modelUsage keys are the models that produced output
claude -p 'Output only your model identifier/name' --output-format json

# self_report — no structured signal, so ask the model directly
agy --model <model> -p 'Output only your model identifier/name'

# invocation_tag — the run tag is all there is
ollama run <tag> 'Output only your model identifier/name'
```

For a gateway CLI like Devin, run each model slug you use from an **empty directory** (so no
repository code is in scope) and confirm the exact `--model` value your version accepts before
capturing:

```sh
cd "$(mktemp -d)"
devin -p 'Output only your model identifier/name' --model <slug>
```

### Fixture directory shape

Save a sanitized capture as a directory of files:

```
argv.txt               # the exact command line run
stdout.txt             # raw stdout
stderr.txt             # raw stderr
exit-code.txt          # process exit code
expected-identity.json # the evidence and identity the fixture should judge to
notes.md               # what was captured and any caveats
```

Captures the test suite parses live with the recipe's tests, under
`shell/testdata/<cli>/<case>/` in the [modelcall](https://github.com/Tim-Butterfield/modelcall) repository (the Claude Code envelopes are read by `shell_test.go`).
No real CLI is ever invoked by the test suite.

### Sanitize before saving a fixture

Real CLI output can carry sensitive data. Before committing a capture as a fixture, **remove**:
account IDs, access tokens, machine paths, usernames, project/private filenames, organization IDs,
and any sensitive request IDs. Keep only the identity-relevant text a parser actually needs, and
note in `notes.md` whether the fixture is a real capture or a synthetic one built to exercise a
specific case (mismatch, timeout, malformed output, etc.).

### After capture

Once a CLI's identity signal has **passed the echo test** and been captured, wire its extraction into
that adapter's recipe (`ParseIdentity`, returning every served-model candidate) and set the recipe's
`Evidence` accordingly, backed by the new fixture. Until then, an adapter ships with the evidence it
can honestly claim (often `none` or `self_report`). Under-claiming costs nothing — a weaker tier only
changes the label on the record — while over-claiming could fail calls on evidence that proves nothing.
See [adapters.md](adapters.md) for each adapter's recipe.
