# The MCP surface

Both apps run as local **[Model Context Protocol](https://modelcontextprotocol.io/) servers over stdio**, so
an MCP-speaking agent can drive a governed, blind, multi-model run and get back the **host-computed**
result:

- **`aimesh explore mcp`** — exploration. It takes no filesystem paths and edits no file the caller owns; the
  only thing it writes is its own run directory under `$EXPLOREMESH_ARTIFACT_DIR` (on by default,
  `--no-capture` turns it off). The evidence export, which is the one exploremesh command that writes where
  a human points it, is **not** exposed over MCP at all.
- **`aimesh review mcp`** — review and **remediation**. It takes filesystem paths; its remediation tool
  always supplies the diff, and writes the workspace only when the operator launched it with
  `--allow-writes`. See [aimesh review mcp](#aimesh-review-mcp) below.

**Both servers read no aimesh configuration.** Their adapters, write grant and optional root ceiling come
from the arguments and environment the host starts them with, so they work on a fresh install with no
setup step. Saved configuration (`~/.aimesh`, a project `.aimesh/`, profiles, the model catalog) is for
the CLI only; a project `.aimesh/` may still hold run records, but it is never read as configuration.

The protocol transport is shared: `internal/mcp`, a hand-rolled, domain-free JSON-RPC 2.0 server over the
newline-delimited framing MCP stdio uses (itself shared with `internal/acp`). Everything from
[Protocol surface](#protocol-surface) to [Error model](#error-model) describes that shared transport and
applies to both servers; the tools, schemas, job registry and per-call limits are each app's own.

The sections up to [Security posture](#security-posture) use `aimesh explore mcp` as the worked example.

Related: **[acp.md](acp.md)** (the ACP surface), **[architecture.md](architecture.md)** (where the
surfaces sit), **[security.md](security.md)** (what leaves the machine).

## One server, both domains (`aimesh mcp`)

`aimesh mcp` serves **both** domains' tools over one stdio connection — the single entry a host
config needs. The adapters it may use are named in the entry itself:

```json
{ "mcpServers": { "aimesh": { "command": "aimesh", "args": ["mcp", "--adapter", "claude-code", "--adapter", "codex-cli"] } } }
```

`--only review` or `--only explore` narrows it to one domain's tools. Narrowing is worth having: a
tool list costs a model attention on every call, and a review-only user should not carry explore's
tools. Beyond `--only` it accepts **every flag of the domains it serves** — naming one whose domain
`--only` excluded is refused rather than ignored, because `--allow-writes` under `--only explore`
would otherwise read as a grant that silently did nothing. `--adapter` is shared by both domains.

**Every grant is launch-time, set once.** Which adapters may receive content (`--adapter`), whether
aimesh may write a workspace (`--allow-writes`) and the optional root ceiling (`--root`) cannot be
per-call: the caller is a model, and one that could grant itself an adapter, write access or a wider
filesystem reach would make the grant meaningless. Everything a caller legitimately varies per run —
the absolute workspace, extra `roots`, the panel and its model identifiers, `waitSeconds`,
`maxParallel`, `dryRun`, `verifyReadiness`, and the per-call limit `callTimeoutSeconds` — is a tool parameter, so **one server entry serves many
repos, folders and non-repos, and many simultaneous conversations, without editing a config or
restarting the host.**

### Fresh install

A host can start `aimesh mcp` before anything has been set up. It starts with no saved configuration at
all. Launched with no `--adapter`, it still serves: `review_doctor` and `explore_doctor` report a failing
`adapters` check, `writes` is `"agent"`, and every run-starting call is refused with a message naming
`--adapter <name>` (or `AIMESH_ADAPTERS`). A domain refuses to start only when its own launch arguments are
invalid (an unknown adapter name, an undefined variable in a path); `aimesh mcp` then serves the other
domain and says so on stderr, and with `--only` it exits.

`dryRun: true` is the one every calling model should know about. It resolves the plan and stops before
the first model call, raising every configuration error a real run would raise, for free. The two
domains answer in different shapes:

- **`review_report`** answers with `status: "planned"` and a `shape` object — the seats it would
  convene, the lanes it would call, the minimum and maximum model calls the run is bounded by, a
  `payload` naming every file those calls would carry with the byte total, and an `egress` list saying
  which destinations would receive that payload. A model deciding whether a five-seat panel on a large
  tree is worth it has no other way to find out cheaply, and `payload.bytes` is the figure that decides
  it: the workspace is sent whole, once per seat, per round. Its `findings` array is empty because it
  looked at nothing, never because the tree was clean — branch on `status`, not on the count.
- **`explore`** answers with `dryRun: true`, `state: "complete"` and a `shape` block — the panel, every
  stage that would be called, a single exact `modelCalls` total (not a range) and the exact round-1
  prompt. See [Common parameters](#common-parameters).

## At a glance

```bash
aimesh mcp         [--only review|explore] <flags of the domains served>
aimesh explore mcp [--adapter <name>[=<path>]]... [--no-capture] <shared flags>
aimesh review mcp  [--adapter <name>[=<path>]]... [--allow-writes] [--root <dir>]... [--allow-broad-root]
                   [--verify-cmd <cmd>]... [--verify-timeout <dur>] [--verify-baseline]
                   [--allow-protected-path <path>]... <shared flags>

shared flags: [--protocol dual|legacy] [--framing newline|content-length]
              [--wait-seconds <n>] [--turn-timeout <dur>] [--strict-schema]
```

The per-domain commands serve exactly one domain each.

| Flag | Domain | Meaning |
|---|---|---|
| `--adapter <name>` | both | An adapter calls may use; its CLI is found on `PATH`. Repeatable. Only named adapters are available: they are who may receive the content a call sends. |
| `--adapter <name>=<path>` | both | The same, at the CLI's full path. |
| `AIMESH_ADAPTERS` | both | The environment form, for hosts that can set environment but not arguments: entries separated by the path-list separator (`;` on Windows, `:` elsewhere). Give `--adapter` or `AIMESH_ADAPTERS`, not both. |
| `--allow-writes` | review | Lets `review_remediate` with `output: "apply"` write the workspace. Without it aimesh never changes project content; `output: "patch"` still supplies the diff. |
| `--root <dir>` | review | Optional **ceiling**, repeatable: every path a call declares must lie inside it. Without it a call may declare any absolute directory that is not the filesystem root, a home directory, a system tree or a protected directory. |
| `--allow-broad-root` | review | Permit a `--root` that is normally refused as over-broad. Never waives the read denylist. |
| `--allow-protected-path <path>` | review | Waive the protected-write rule for one path (a file, or a directory and everything under it) inside agent/IDE configuration such as `.claude` or `.vscode`. Repeatable. Must lie inside `--root` when one is set; `~` and environment variables are expanded as for `--root`. A waiver naming a secret, `.git` or `.aimesh` is refused at launch (exit 2, `scope_waiver_unwaivable`). No call can name one. See [security.md §2](security.md#2-what-is-refused-even-inside-an-allowed-root-the-denylist). |
| `--no-capture` | explore | Do not write a run directory per run. |

**Adapter names** are the built-in recipes: `claude-code`, `codex-cli`, `grok-cli`, `copilot-cli`,
`gemini-cli`, `agy-cli`, `devin-cli`, `ollama`, and the hosted APIs `anthropic`, `openai` and
`openrouter`, which have no CLI: name one bare, and put its key (`ANTHROPIC_API_KEY`, `OPENAI_API_KEY`,
`OPENROUTER_API_KEY`) in the server's environment. An unknown name, a duplicate, an empty entry, an
empty `name=` path or a path for a hosted API refuses startup (`adapter_unknown`, `adapter_duplicate`,
`adapter_empty_entry`, `adapter_empty_path`, `adapter_path_not_applicable`), as does setting both forms
(`adapter_flag_env_conflict`). User-defined ACP adapters from saved configuration
are not available here.

**Path expansion** follows the platform the path was written for, so a path copied from that platform's
documentation works unchanged:

| Platform | Expands | Literal | Refused |
|---|---|---|---|
| Windows | `%NAME%` | `%%` → `%`; `$` is always literal | an unmatched `%` |
| macOS / Linux | `$NAME`, `${NAME}` | `$$` → `$`; a `$` not followed by a name; `%` | an unterminated `${`, an invalid `${name}` |
| every platform | a leading `~` alone or followed by a separator | | `~name` (another user's home) |

An **undefined variable refuses startup** rather than expanding to nothing, and the expanded path must be
absolute.

**Host configuration.** Any MCP host that launches stdio servers from a config file works the same way.
A Windows Devin `config.json` entry where `devin.exe` is not on `PATH`:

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

The same on macOS, with one CLI on `PATH` and one at a per-user location:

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

aimesh never edits a host's configuration; the host's own agent or the user does. An agent adding this
entry for itself can locate its own CLI with `where <cli>` (Windows) or `command -v <cli>` (macOS/Linux).

## Protocol surface

| Method | Behavior |
|---|---|
| `initialize` | Negotiates and **echoes** the client's `protocolVersion`. Declares `tools` (`listChanged: false` — the tool set is bound at startup), `logging`, and `resources` (`subscribe: false`, `listChanged: false`). Reads the **client's** `capabilities.roots`. Returns `serverInfo` and the cross-tool `instructions`. |
| `notifications/initialized` | Required. Until it arrives, every request except `ping` is refused with `-32002`. It is also what starts the `roots/list` round trip, when the client declared the capability. |
| `resources/list` | Every artifact a finished run published, addressed by an **opaque run-scoped URI**. One page, no cursor. |
| `resources/read` | Fetches one published artifact. A URI this server did not publish is `-32002` (the spec's *Resource not found*). |
| `roots/list` **(server → client)** | Issued after `notifications/initialized` when the client declared `capabilities.roots`, and again on every `notifications/roots/list_changed`. The declared roots only **narrow**: every path a later call declares must also lie inside them. |
| `notifications/roots/list_changed` | Triggers a **re-fetch**. The notification carries no roots, so acknowledging it without re-asking would leave a withdrawn set in force. |
| `ping` | Always allowed, including before initialization (it is how a host proves liveness during a slow handshake). |
| `tools/list` | Accepts **and honors** `cursor`. With the shipped tool count everything comes back in one page with no `nextCursor`; an unrecognized cursor is `-32602`, never silently ignored. |
| `tools/call` | Runs a tool. Concurrent with other calls, so cancellation can reach an in-flight one. |
| `logging/setLevel` | Sets the minimum level for `notifications/message`. All eight RFC 5424 levels; an unknown level is refused. |
| `notifications/progress` | Emitted **only** when the caller supplied `_meta.progressToken`. |
| `notifications/cancelled` | Correlated by JSON-RPC request id. Cancels the call *and* the run it started. |

**The table above is the `2025-06-18` (LEGACY) method surface.** Both servers are **dual-era**: they
also implement `2026-07-28`, whose surface is different enough that it gets its own table below.

### The two eras, and how a request picks one

`2026-07-28` does not extend the legacy surface, it **deletes** most of it. There is no `initialize` and no
`notifications/initialized` — the session is gone, so there is no pre-initialization state and no `-32002`
either — no `ping`, and no `logging/setLevel`. Every request instead carries its own protocol context in
`params._meta`.

| Method | Modern (`2026-07-28`) behavior |
|---|---|
| `server/discover` | **MUST-implement, and the stdio backward-compatibility probe.** Returns every revision this server implements, **modern first** (`2026-07-28`, `2025-06-18`, `2025-03-26`, `2024-11-05`), the capabilities, `instructions`, `_meta.serverInfo`, and caching hints. It is **era-neutral: it never latches the process.** |
| `tools/list`, `tools/call`, `resources/*` | As on the legacy era, plus the modern result envelope: `resultType: "complete"`, `ttlMs` + `cacheScope` on the cacheable operations, and `_meta["io.modelcontextprotocol/serverInfo"]` on every result. |
| `initialize`, `notifications/initialized` | Not implemented. Once the process has latched modern, `initialize` gets a JSON-RPC error **naming our supported versions** — legacy clients have no fall-forward mechanism, so that message may be the only diagnostic a user ever sees. |
| `ping`, `logging/setLevel` | `-32601`, with a message naming the replacement. Both were **removed** in this revision. |
| `notifications/message` | **Never emitted.** See [No log notifications on `2026-07-28`](#no-log-notifications-on-2026-07-28). |
| `notifications/progress` | Unchanged, and still the live in-flight channel. Requires `_meta.progressToken`. |
| `roots/list` (server → client) | Not issued: the revision forbids a server to write a JSON-RPC *request* to stdout, and there is no MRTR implementation here. Legacy only. |

**Required `_meta` on every modern request** (`basic/index`): `io.modelcontextprotocol/protocolVersion` and
`io.modelcontextprotocol/clientCapabilities` are **required** — a request missing either is `-32602`;
`io.modelcontextprotocol/clientInfo` is optional and **advisory only** (nothing branches on it); and
`io.modelcontextprotocol/logLevel` is optional, **accepted and ignored**. A `protocolVersion` this server
does not implement modernly is `-32022` (`UnsupportedProtocolVersionError`) carrying `data.supported`.

**The era latch.** A process commits to ONE era and stays there:

- A valid `initialize` latches **legacy**; a fully valid modern request latches **modern**. An
  `initialize` whose params cannot be decoded (an array, `null`, a scalar, or wrongly typed fields) or
  whose client capabilities are `null` is `-32602` before any handshake state exists, and latches nothing.
- A request latches **only after it has passed every step that could reject it** — envelope, method,
  required `_meta`, supported version, and the method's own params — and the latch is a single atomic
  compare-and-set. So a malformed opener cannot strand the well-formed caller behind it, and **`-32022`
  never latches**: the client retries from our advertised list and *that* request chooses the era.
- A loser of the race does not error on the race; it re-reads. Two concurrent modern openers both succeed.
- Crossing eras afterwards is a **teaching refusal**, not a silent behavior change: a modern request on a
  legacy-latched process is `-32600` explaining that a new process is needed.

**`--protocol dual|legacy`** (default `dual`, on both servers). `legacy` makes the process a
pre-`2026-07-28` server *in every observable respect*: no modern `_meta` is parsed, no modern method is
reachable, and **`server/discover` answers `-32601` with no `result` member of any kind**. That last part
is the mode's whole point — per `basic/transports/stdio`, a `DiscoverResult` **of any content** identifies
a modern server, so a dual-era client receiving one would stop looking for `initialize`, find no modern
version it could use, and fail with this process's legacy surface sitting right there unreachable.
Answering the probe as an unknown method puts the process in the specification's own
"Dual-era client / Legacy server" row, whose outcome is *Works*. A legacy-pinned process is a documented
compatibility fallback, **not** a conformant `2026-07-28` deployment, and the `explore_doctor` tool reports it.
There is deliberately no `--protocol modern`: it would strand legacy hosts and buys nothing an operator
cannot get by not sending `initialize`.

Deprecated features carry the spec's **twelve-month floor**, so `roots`, `sampling` and `logging` stay in
the specification for at least that long. Our own legacy-era removal is gated on adoption, not on a date:
it is tracked as `MCP26-SUNSET`, the id every `SUNSET-PATH` marker in the code cites (see
[CONTRIBUTING.md](../CONTRIBUTING.md)).

### Version negotiation is a clean refusal, not a downgrade

On the legacy era the client's version is echoed back **verbatim** when this server implements it. When it
does not, the handshake is refused with `-32602` naming the supported versions. The specification also
permits answering with the server's own latest version and letting the client decide — this server does
not, because that hides a mismatch inside a *successful* handshake, which is the silent-degradation shape
the rest of the codebase refuses. `initialize` never echoes `2026-07-28`: that revision has no handshake,
so answering the handshake with it would name a contract the caller cannot reach through the call it made.

### No log notifications on `2026-07-28`

**A modern client that sets `_meta.io.modelcontextprotocol/logLevel` receives nothing, and that is a
decision rather than a defect.** The Logging feature is **Deprecated** as of `2026-07-28`; the deprecation
names two migrations, and one of them — "log to `stderr` for stdio transports" — is what these servers
already do through `Server.Diagnostics`, with a real-binary stdout-purity test proving the separation.
Building a per-request log channel now would be *new adoption of a deprecated feature*, which this design
refuses elsewhere (Roots) for the same reason.

So on the modern era: `Call.Log` is a no-op, **zero** `notifications/message` frames are written at any
point in a request's life, `server/discover` advertises **no** `logging` capability (declaring the
capability that gates a notification we will never send would be a false advertisement), and an
unrecognized `logLevel` value does **not** refuse the request — refusing a whole `tools/call` over the
spelling of a field this server never reads would be hostile, and would make the non-adoption more visible
than adoption would have been. That last point is a SHOULD on `server/utilities/logging` we deliberately do
not follow, and it is stated here rather than quietly dropped.

Nothing governance-relevant is lost, because no governance-relevant fact has ever been allowed to exist
only in a log notification. In-flight visibility survives on `notifications/progress` (not deprecated),
on `explore_run_status` / `explore_run_result` (which are *responses*), and on stderr.

**The legacy era is untouched**, including the post-response log lines a backgrounded run still emits
there. An unconditional change would have silently removed lines a legacy client still expects — an
observable change to the one surface this migration must leave alone.

### Trace context (`traceparent` / `tracestate` / `baggage`)

`basic/index` reserves three **unprefixed** `_meta` keys for OpenTelemetry trace-context propagation, as
an explicit exception to its own prefix rule: "the keys `traceparent`, `tracestate`, and `baggage` are
reserved for OpenTelemetry trace context propagation. When present, their values **MUST** follow W3C
Trace Context and W3C Baggage formats respectively."

A modern request that carries them has them **written into the run record**, verbatim — `run-state.json`'s
`trace` object for `aimesh review mcp`, `manifest.json`'s for `aimesh explore mcp`. That is the whole feature: a
run directory that can be correlated with whatever traced the caller. A request that carries none writes no
`trace` key at all.

**They are carried and never interpreted.** Nothing branches on a value, and a malformed `traceparent` is
recorded exactly as it arrived rather than refused. The format MUST above binds the **sender**, and the
same page says of every reserved `_meta` key that "implementations **MUST NOT** make assumptions about
values at these keys" — so validating one here would be this server asserting a meaning for a field it
does not own. On the legacy era the keys are not part of the revision's `_meta` contract; a legacy client
that sends them anyway is not refused, and nothing reaches the record.

**What this does NOT give you, said in the record itself.** The `trace` object carries
`"measures": "correlation_only"`: the trace field correlates and measures nothing, so a reader who finds a
trace id must not conclude the run was metered. Neither app keeps a normalized whole-run spend total — a
real and documented observability gap — with one exception: `remediationTeam.spend` in `run-state.json`
sums the token and cost figures of the remediation team's calls only, counting only what the services
reported. Some per-call artifacts do carry usage: a hosted-API adapter (`openrouter`, for example) writes
the token counts and cost the service reported to that call's `stderr.txt` in the audit, as a `served:`
line. Those are raw per-call figures, present only when the service reports them, and nothing else sums
them.

### Progress

Progress notifications require a caller-supplied token. Without one they are not merely unwanted, they are
**unroutable** — and inventing a token is worse than staying quiet. The token is echoed exactly as sent.

Progress is a **monotonic fraction of run phases complete** (`panel_frozen` → `formulate_*` →
`synthesize_*` → complete), not a per-item counter: a counter that resets when a phase is retried goes
backwards, and a client that sees progress go backwards cannot distinguish a retry from a bug. A
non-increasing value is dropped by the transport rather than sent.

The progress sink is live **only for the inline wait**. Both servers disarm it on every return path — when
the run finished in time, when it outlived the budget and came back `running`, and when the client
cancelled — so a run that keeps going after its starting call was answered stops emitting progress against
that request. On the **legacy** era its events continue to reach `notifications/message`, which is not
request-correlated; on **`2026-07-28`** they reach nothing, because that era emits no log notifications at
all. Both halves are asserted by test, with the legacy half as the control — an assertion that "no log
frames arrived" is worth nothing unless the same harness is shown to see them when they exist.

### Cancellation

`notifications/cancelled` cancels the handler's context and, for a run-starting tool, the **run** — the
pipeline aborts, the subprocess tree is torn down, and nothing further is spent. The cancelled request
receives **no response**: on `2025-06-18` the server **SHOULD NOT** send one and the client is told to ignore
a late one anyway, and under `2026-07-28` over stdio it **MUST NOT** send any further message for that
request at all. The outcome therefore lives elsewhere: the run itself, which stays reachable through its
`runId` and through the caller's `idempotencyKey` in state `cancelled` for as long as the server process
holds it in its run registry, and the run record on disk. Every review run writes that record; an
exploration writes it only when capture is on (the default), so a server launched with `--no-capture`
leaves nothing on disk to recover from after a restart. One case does not end `cancelled`: a review
remediation whose write had already entered the commit when the cancel arrived completes, and its receipt
says so (see [The write window](#the-write-window)); the run's record then carries that real outcome, not
`cancelled`. When the client disconnects, the server cancels every in-flight run and waits for each to
finish tearing down before it exits; this holds for `aimesh review mcp`, `aimesh explore mcp` and the
combined `aimesh mcp` alike (an explore teardown that outlasts 30 seconds is reported on the diagnostics
stream).

### Wire tolerance

JSON-RPC batching existed in the `2025-03-26` revision and was removed in `2025-06-18`. An **array** on the
wire is refused as one invalid request; it never crashes the reader, because the client that sent it is
still owed an answer it can act on. Unparseable input yields `-32700` and the session survives.

### Stdout purity

These servers spawn model CLIs, so the protocol stream is guarded in three places:

1. `internal/mcp` writes JSON-RPC frames and nothing else to its output stream, and exposes a separate
   `Diagnostics` sink so server-side logging has an explicit non-stdout home.
2. **Both** servers **repoint `os.Stdout` at stderr** before serving; the protocol stream is the writer
   captured beforehand. Any stray print — from this process, from a library, or from a child that
   inherited the descriptor — lands on stderr instead of corrupting a frame.
3. modelcall's adapters capture child stdio explicitly (`cmd.Stdout` is a buffer, never the parent's).

**Test coverage.** The real-binary stdout-purity test — driving the built binary over real stdio
through a full run with progress and log notifications interleaved, asserting that every stdout line
parses as JSON-RPC 2.0 — exists for **both** servers
(`internal/explore/surface/mcp/subprocess_test.go`,
`internal/review/surface/mcp/subprocess_test.go`). The review one launches with
`--allow-writes` on purpose: that launch prints a write notice *before* serving, so the test also
proves the notice lands on stderr rather than in a frame.

### Conformance

**Both** surfaces are exercised end to end by the **official MCP Go SDK client**
(`github.com/modelcontextprotocol/go-sdk`) as a **test-only** dependency: `initialize` →
`notifications/initialized` → `tools/list` (including paged, with a cursor) → `tools/call` success →
`tools/call` `isError` → protocol error → progress with **and** without a token → cancellation →
`logging/setLevel` → `ping`. `go build` pulls none of it: the `aimesh` binary's dependency set
(`GOWORK=off go list -deps ./cmd/...`) contains no `modelcontextprotocol` entry.

**Which revision this certifies, and by whose client.** There are **two** transcripts, and they are
not equally strong. State the difference rather than average it:

| Era | Client that walks it | Where |
|---|---|---|
| Legacy (`2025-06-18`, `2025-03-26`, `2024-11-05`) | the **official MCP Go SDK client**, `github.com/modelcontextprotocol/go-sdk v1.4.0` (test-only) | `internal/{review,explore}/surface/mcp/conformance_test.go`, `subprocess_test.go` |
| Modern (`2026-07-28`) | a **hand-written** client, over the real binary and real stdio | `internal/{review,explore}/surface/mcp/modernsubprocess_test.go` |

**The modern transcript is the weaker of the two, and it is weaker on purpose.** A hand-rolled server
checked only by a hand-rolled client proves that two pieces of the same author's understanding agree,
which is not the property anyone needs. An SDK release that speaks `2026-07-28` **does exist**
(`go-sdk v1.7.0` sets its latest protocol version to `2026-07-28`). It was not adopted here because Go
admits one version of a module per build: upgrading would have replaced the **legacy** conformance client
too, and that release's supported set is `{2026-07-28, 2025-11-25}` — neither of which this server's
`initialize` accepts. The upgrade would therefore have voided the byte-identical legacy transcript, which
during the sunset window covers the only clients there are, in order to strengthen a proof about the era
that has none yet. The trade is recorded, not hidden: **the SDK upgrade is owed at legacy removal**, and
until then the modern era's conformance claim rests on a client written alongside the server.

What the modern transcript does assert against the shipped binary: the probe's advertised versions and
absent `logging` capability, the result envelope on every method, `doctor.protocolMode` /
`doctor.protocolEra`, `-32601` for both removed methods, the `initialize`-after-modern refusal naming our
versions, and the two MUST NOTs below.

**The two MUST NOTs, asserted over every frame the real process wrote to stdout:**

1. **No frame carries both an `id` and a `method`.** A frame with both is a server-initiated *request*,
   and `basic/transports/stdio` says "The server **MUST NOT** write JSON-RPC *requests* to `stdout`."
   `Server.Request` refuses outright once the process has latched modern, at the write function rather
   than at its one caller — a mechanism that is safe only because today's single caller checks first is
   not safe, it is lucky.
2. **Zero `notifications/message` frames**, with `_meta.logLevel` absent, present-and-valid and
   present-and-malformed, before and after every response.

Both run against **both** binaries. The legacy transcript is re-run unchanged and must stay
byte-identical.

The shared transport (`internal/mcp`) is the same code both servers run, but each transcript is walked
against that server's own **tool layer** — so reviewmesh's tool list, its `destructiveHint` on the write
tool, and its cancellation settlement are read back through a client nobody here wrote. reviewmesh keeps
its in-repo client too: that one asserts the reviewmesh *contract* (which tools exist, what they refuse,
what a write may do), which is a different question from protocol conformance.

## Job-shaped execution

Common MCP client request timeouts are around **60 seconds**. A real panel run is minutes. A synchronous
call would be killed **mid-spend**, with the subprocesses still running and no handle to reach them.

So every run-starting tool is job-shaped:

- `waitSeconds` (default **25**, max **120**) is the **inline** budget. If the run finishes inside it, the
  full result comes back inline.
- Otherwise the call returns `{runId, state: "running", panel: {...}}` — and the panel echo is there so the
  caller can report honestly what it started before it has an answer.
- `explore_run_status` polls; `explore_run_result` fetches. Re-reading a finished run is free and never re-runs it.

`waitSeconds` is **not** the run's own timeout. The run's wall clock is `--turn-timeout` (default 10
minutes), set by the operator at launch, not by the caller. Inside that budget, each single model call of
a run — an exploration, or a review or remediation — is bounded by the caller's `callTimeoutSeconds`
(default 600, at most 7200). A
`callTimeoutSeconds` above the server's `--turn-timeout` is refused as invalid params naming
`--turn-timeout`, because the run would be cut off before any call could use the longer limit; a caller
that needs longer calls asks the operator to raise `--turn-timeout`.

### Run registry

Runs are held per server process. The registry has one bound, retention:

| Bound | Default | What it protects |
|---|---|---|
| retention | 50 finished runs / 1 hour | memory; a **running** run is never evicted (losing the handle would leave a live subprocess tree with nothing able to cancel it) |

**There is no admission bound.** The registry does not limit how many runs start or run at once, and
there is no lifetime run cap: a cumulative "this process may start N runs ever" bound is cleared by
stopping and starting the server, so it would not be the spend ceiling it reads as. Concurrency inside
one run is the caller's `maxParallel`. How much a client spends is governed by what it is instructed to
ask for, and by the panel it composes per call.

A `runId` that has been evicted comes back as an `isError` result with `reasonCode: "unknown_run_id"` — a
legitimate outcome of the retention bound, not a malformed request.

**The registry lives and dies with the server process.** It is in-memory: when the stdio transport reaches
EOF the server cancels every in-flight run and the records are gone. So `runId` polling survives a dropped
*request* (which is the case the job shape exists for) but **not** a dropped *connection* or a restarted
server — an MCP server is normally a subprocess of its client, so closing the client ends the runs. The
durable record of a run is the run directory on disk, not the registry.

**The `runId` itself is durable, even though polling it is not.** A `runId` **names the run's own
directory** under the artifact directory, so a completed `report` run's accepted set stays readable at that
id after the entry is evicted and after a restart. That is what `review_remediate {fromRun}` reads when the
registry no longer holds the handle — see [One form: `fromRun`](#one-form-fromrun). `explore_run_status` and
`explore_run_result` are *not* backed by disk and still answer `unknown_run_id` for an evicted run: they report a
run's live state, which is exactly the thing that does not outlive the process. The id is still opaque —
it is not a path and it discloses nothing about this host.

### The `io.modelcontextprotocol/tasks` extension (modern era, opt-in per client)

On `2026-07-28` this server implements the `io.modelcontextprotocol/tasks` extension as a **projection
over the run registry above**: `taskId == runId`, always. No second identifier is minted and no second
execution model exists.

**How it engages.** The server advertises `capabilities.extensions["io.modelcontextprotocol/tasks"] = {}`
in `server/discover`. A client opts in **per request**, by putting the same key in
`_meta["io.modelcontextprotocol/clientCapabilities"].extensions`. A client that does not opt in sees
exactly the job shape described above — the advertisement in `server/discover` is the **only** wire
difference the extension makes to it.

**What changes for a client that does opt in.** When a run outlives `waitSeconds`, the `tools/call`
answers with a `CreateTaskResult` (`resultType: "task"`) carrying the run id as `taskId`, instead of
`{runId, state: "running"}`. Poll it with `tasks/get`. A run that finishes **inside** `waitSeconds`
still returns its full result inline — the extension leaves that choice to the server per request, and
a finished result beats a handle to it.

| Run state | Task `status` | Notes |
|---|---|---|
| `running` | `working` | `ttlMs` is `null`: a running run is never evicted, so there is no lifetime bound to advertise |
| `complete` | `completed` | `result` is what `explore_run_result` returns |
| `complete` + `outcome: "partial_refusal"` | `completed`, with `isError: true` inside `result` | writes committed **and** at least one finding refused |
| `halted` | `completed`, with `isError: true` inside `result` | **not** `failed`. `failed` is for a JSON-RPC protocol fault; a governed halt is a completed request whose tool failed |
| `cancelled` | `cancelled` | no `result` field — the durable answer is the run directory's receipt |

**`ttlMs` is task lifetime, not a caching hint.** On a terminal task it carries the registry's real
remaining retention and decreases on each poll. Two caveats a client should know:

- Retention is bounded by **count as well as time** (50 finished runs, oldest first). A busy server can
  therefore discard a task *before* its advertised `ttlMs` elapses.
- A task past its advertised `ttlMs` is answered `-32602`, not served with `ttlMs: 0`.

**`taskId` is durable for the life of the server process, not across restarts of it.** The registry is
in memory. A `taskId` from a server that has since restarted is answered `-32602` — the honest answer,
not a silently-empty task. The extension's overview describes a task id as a durable handle that
survives a *client* restart. **Over stdio that does not hold here:** this server is a subprocess of its
client, so a client restart closes stdin, the server cancels every in-flight run at EOF, and the
registry — task handles and idempotency keys with it — is gone. A `taskId` survives only as long as the
connection and the server process that issued it.

**Cancellation.** Use `tasks/cancel`. `notifications/cancelled` **must not** be used for task
cancellation and cannot achieve it here: once the `CreateTaskResult` is returned, the originating
`tools/call` is complete and its request id is no longer in flight, so a cancellation naming it reaches
nothing. The acknowledgement to `tasks/cancel` means **the cancel signal has been delivered to the run's
context — nothing more.** It is not a promise about the terminal status. What this server does
guarantee is stronger where it matters and weaker where it does not:

> **Binding with respect to writes, cooperative with respect to terminal status.** The cutoff is the
> lock-protected entry into the commit (the commit gate), not the start of journaling or staging. A
> cancellation delivered *before* the commit gate — including one that arrives while hunks are being
> journaled or staged in the copy — guarantees that no byte is written to the live workspace by that
> run, and the task reaches `cancelled`. A cancellation that arrives *after* the commit was entered is
> acknowledged identically, the commit completes, and the task reaches `completed`. The extension
> explicitly permits the second.

**We decline `notifications/tasks`.** Task notifications ride `subscriptions/listen`; the extension
makes them optional and polling the default. We advertise `listChanged: false` everywhere and adding a
push channel for one extension would be the only subscription surface in either server. Use
`pollIntervalMs` (2000 ms).

**We never emit `input_required`.** This server issues no mid-flight request, so no task reaches that
status and `tasks/update` is an empty acknowledgement that ignores every `inputResponses` key.

#### One declared deviation: `-32021`, not `-32003`

A `tasks/*` request from a client that never declared the extension is answered
**`-32021` (`MissingRequiredClientCapabilityError`)** with
`data.requiredCapabilities: ["io.modelcontextprotocol/tasks"]` — **not** the `-32003` the extension
specifies. This is deliberate, and both texts were read before choosing:

- The extension MUSTs `-32003` for exactly this condition.
- Core `2026-07-28` `basic/index` MUSTs `-32021` for exactly this condition, and specifies the
  `data.requiredCapabilities` shape.
- Core `basic/index` §Error Codes additionally says receivers **MUST NOT** assume any specific meaning
  for codes in that sub-range apart from `-32002`. So emitting `-32003` to a conforming modern client
  would not merely break a SHOULD NOT — it would **fail to communicate** the thing the extension wants
  communicated.

Between two contradictory MUSTs we follow the stable, versioned core specification over an extension
whose own repository is labelled experimental. **The concrete cost: a client hard-coded to `-32003`
will not recognise our error.** That is on the record rather than hidden.

**Accepted risk.** The extension self-describes as experimental and "may change significantly or be
discontinued". We adopted it anyway, deliberately, because the blast radius is one adapter layer: the
projection is deleted and the job shape — which is not going away, since the extension is opt-in per
client — is already there and already tested.

## Tools

| Tool | Spends? | Purpose |
|---|---|---|
| `explore` | **yes** | every mode, selected by the required `mode` parameter |
| `explore_list` | no | the adapters this server was launched with and whether each can start, modes, and `limits` (panel size, wait and argument bounds, plus the runs in flight and started, which are reported, not limited) |
| `explore_doctor` | no | static readiness of the launched adapters |
| `explore_run_status` | no | poll a run |
| `explore_run_result` | no | fetch a run's full result |

### Annotations

| Tool | `readOnlyHint` | `openWorldHint` | `idempotentHint` | `destructiveHint` |
|---|---|---|---|---|
| `explore` | **false** | **true** | **false** | false |
| `explore_list`, `explore_doctor`, `explore_run_status`, `explore_run_result` | **true** | false | true | false |

The `explore` tool spawns processes and spends money, so it is **not** read-only. A host uses these hints
to decide whether to ask the human first; mis-marking a spending tool read-only is the single most
dangerous mistake an annotation can make. Annotations are advisory — nothing server-side keys off them.

### Common parameters

Every run-starting tool takes:

| Field | Required | Notes |
|---|---|---|
| `purpose` | ✓ | what the panel is asked to explore |
| `criteria[]` | ✓ | ≥1 non-blank entry. **Never invented** on the caller's behalf: a run without criteria is refused |
| `priorContext` | | free text |
| `panel` | ✓ | `{explorers[], collator}` — see below. There is no default panel |
| `canonicalizers[]` | | exactly two seats, or omitted (the host derives them) |
| `waitSeconds` | | 1..120, default 25 |
| `maxParallel` | | ≥0 (negative is refused). Bounds how many explorers invoke at once; omitted or 0 runs the whole panel. Wall clock only, never cost |
| `callTimeoutSeconds` | | 1..7200, default 600. The limit for each single model call; an explorer whose call runs past it is dropped, and the drop reason names the limit and how to raise it. Refused as invalid params when above the server's `--turn-timeout`. Echoed as `shape.callTimeoutSeconds` on a dry run and recorded in the run manifest |
| `dryRun` | | resolve everything, spend nothing — see below |
| `verifyReadiness` | | before the run, one bounded one-token call per distinct adapter/model/effort the panel names; any agent that cannot do real work halts the run before the panel is paid for. **Spends**; `dryRun` prices it |
| `idempotencyKey` | | ≤200 chars. A repeat returns the **existing** run |

**`dryRun: true`** answers with `dryRun: true` and a `shape` block instead of a result: the panel, the
resolved canonicalizers and their provenance, every stage in execution order with its call count, the
exact `modelCalls` total, and the exact round-1 prompt every explorer would receive. Every
configuration error a real run would raise is raised by it, for free — including a dual-canonicalizer
plan that cannot yield two independent identities, which is invisible until something tries to pick
them. It writes no run directory, because there is no exploration to record.

Two ways it differs from `aimesh review mcp`'s `dryRun`, both structural:

- **`modelCalls` is one number, not a min/max pair.** A review iterates until adjudication converges;
  an exploration's round count is fixed by its mode contract and every other multiplier is settled
  before the run starts. It is the planned count: a halt makes the real figure smaller, and replacing
  an unavailable host-derived canonicalizer `b` makes it larger, by at most `shape.maxSubstitutionCalls`
  (see [explore.md → When a derived slot `b` is unavailable](explore.md#commands)). Neither counts a
  retry after a schema-invalid response.
- **It proves nothing about reachability.** A review's static preflight is free and invokes nothing: it
  establishes that each adapter is available (its binary or key is present), not that any adapter
  answered. exploremesh's first stage is the identity **pre-flight**, which
  *invokes*; the stop sits in front of it. The claim is that nothing left is a configuration
  question, not that the collator replied. To find out whether the agents can do real work, pass
  `verifyReadiness: true`; with `dryRun` its calls appear as a `readiness` stage in `shape.calls` and
  none is made.

The call's `state` is still `complete` — the *call* finished — so branch on `dryRun`, not on `state`,
and never read the absent result as "the panel ran and found nothing".

**`mode` is required, and it decides which other parameters are.** This mirrors the CLI, where
`aimesh explore run --mode <name>` plus mode-specific flags is likewise one entry point.

| `mode` | additionally requires |
|---|---|
| `map`, `synthesize`, `catalog`, `shortlist`, `ai-collab` | — |
| `challenge` | `artifact` (inline — this server reads no files) |
| `compare` | `options[]` (≥2, unique) + `comparisonAxes[]` (each `{name, direction?, role?, weight?}`) |
| `forecast` | `target`, `unit`, `horizon` (+ optional `conditioningEvent`) |

A parameter belonging to a **different** mode is **refused, not ignored** — passing `artifact` to a
`map` run fails rather than quietly running a map that never saw it. The error names the mode that
*does* take the parameter.

The requirement is declared in four places on purpose — the input schema (as a `oneOf` discriminated
union stating both the requires and the forbids), this tool's description, the server's `initialize`
instructions, and the agent guide. Conditional subschemas are unevenly supported across clients, so a
rule expressed only in the schema can fail to reach the calling model; a test asserts the four agree.

`comparisonAxes` is deliberately **not** named `criteria`: `criteria` are the constraints the whole
exploration must satisfy, while the axes are what the option set is measured on. Two same-named arrays with
different meanings are a first-try error generator.

`mode` is required on `explore` rather than defaulted, because a server-side default would make the same
call mean different things on different installs — a difference a machine caller cannot see. The CLI
(profile `defaultMode`, else `map`) and ACP (`map`) accept an absent mode; a client that sends `mode`
explicitly gets identical behaviour on all three surfaces.

### `panel`: every call composes its own

```jsonc
{ "panel": {
    "explorers": [ {"adapter": "claude-code", "model": "sonnet"},
                   {"adapter": "codex-cli",   "model": "gpt-5", "effort": "high"} ],
    "collator":  {"adapter": "claude-code", "model": "opus"} } }
```

`panel` is **required**, with `additionalProperties: false`. A call without one is refused with `-32602`
naming the corrected shape; a `profile` or `count` key is an unknown field.

- **Adapters come from the launch set.** Every seat names an adapter the server was launched with, and that
  adapter's CLI must be startable now. The refusal names the launched set. A call can never introduce an
  adapter, a binary path or a launch argument.
- **Models are passed through verbatim.** `model` is the exact identifier that adapter's CLI accepts for
  the license it runs under. The calling agent looks it up — typically because the user told it which
  models to use for which work — and aimesh does not validate or translate it. `verifyReadiness` is how a
  caller checks an identifier before paying for a run.
- 2..16 explorers plus exactly one collator. The cap is a spend control and is **never clamped** — a
  request for 20 seats fails; it does not quietly run 16.
- Duplicate `(adapter, model, effort)` triples are rejected: an identical triple adds no independent
  vantage. A different `effort` *is* a different vantage, so it is part of the seat's identity.

Schemas are advisory to a client, so the server enforces all of this **itself**: arguments are decoded with
unknown fields rejected, which is what makes `additionalProperties: false` a real boundary rather than a
suggestion.

## Results

Every terminal result carries **both** channels: `structuredContent` (machine-readable, validating against
the tool's declared `outputSchema`) and a short human rendering in `content`. Some clients show the model
only the text; some pass only the structured payload to a validator. A result living in one channel would
be invisible to half of them.

There is **no** `summary` vs `full` detail parameter. The result is always complete.

> **Where that is enforced.** Neither server validates its own `structuredContent` at send time; **both**
> validate it in the build. Each has a matched pair of tests: one walks every result builder at every
> state it can produce and judges the payload against the literal declared schema, and a second re-reads
> each tool's `outputSchema` back off `tools/list` and validates real calls against it — so a payload
> that matches no branch fails the build rather than reaching a client. The pair exists because a result
> builder and its declared schema drift apart one rare state at a time (a cancelled call, a still-running
> run). Both servers are validated against the same subset validator — literally one package,
> [`internal/jsonschema`](../internal/jsonschema) — so neither can be held to a looser standard than
> the other.

#### `--strict-schema`: the same check, opt-in, at send time

Build-time validation cannot speak for a payload the tests do not construct — a field whose value depends
on a provider's output, a branch reached only by a rare halt. So both servers accept `--strict-schema`
(or `AIMESH_MCP_STRICT_SCHEMA=1`), which validates every `structuredContent` against its own tool's
declared `outputSchema` **immediately before the frame is written** — a `tools/call` result and the
result a `tasks/get` returns for a task alike.

- **On a violation the call fails loudly.** The result becomes an `isError` internal-error naming the
  offending tool and quoting the validator, and it carries **no** `structuredContent` — the only
  structured payload available is the one just judged invalid, and attaching it would ship exactly what
  the check refused. A violation is a *server bug*, and the message says so: the same call succeeds with
  the check off, returning a payload a strict client may reject.
- **It is OFF by default, because it is not free.** Each tool's schema is compiled once and cached, but
  every result is then re-marshalled through `encoding/json` and walked against the schema. The cost
  scales with the **payload**, not the schema: a review result carrying hundreds of findings with their
  per-seat provenance is the expensive case, and it is paid on every call rather than once in CI. On a
  surface whose calls take minutes and cost money it is negligible; on `explore_run_status` polling in a loop it
  is not nothing.
- **The env var is not a convenience alias.** An MCP server is normally launched by a *host* from a
  config file, and the common hosts let an operator set `env` for a server entry but not extra argv. A
  diagnostic switch the people who most need it cannot reach would be a switch in name only.

### Fetching what a run produced (`resources/*`)

Both servers publish their finished runs' artifacts as MCP **resources**. On `aimesh review mcp` that is what
makes `output: "patch"` an output mode at all rather than a receipt for something unobtainable: the run
directory is deliberately withheld from every payload, and stdout is the JSON-RPC transport, so a
run-record-relative file name alone could never be resolved by the caller.

**The URI is opaque and run-scoped:**

```
aimesh://run/<runId>/<artifact>
```

Two identifiers the server resolves internally against a table it built itself. `<runId>` is the same
opaque id the tool result returned; `<artifact>` is a **logical name** (`patch`, `manifest`, …), not a
file name and not a path. No host filesystem path appears in a URI, in a `resources/list` row, or in a
`resources/read` result — that was a deliberate decision and it is preserved rather than traded away for
retrievability.

**What each server publishes:**

| Server | Artifacts |
|---|---|
| `aimesh review mcp` | `patch` — the complete unified diff a `review_remediate` produced. Its digest is `receipt.patchSha256`. |
| `aimesh explore mcp` | `manifest` plus every artifact the run's own manifest indexes (envelopes, ledger, dropped-explorer raw bodies, …). Requires capture, which is on by default; `--no-capture` leaves nothing to publish. |

**How a patch is collected.** A patch-mode remediation returns three things that agree: a
`resource_link` content block, `receipt.patchResource` (the same URI, for a client reading the structured
payload), and `receipt.patchSha256`. Fetch with `resources/read`, verify against the digest:

```jsonc
{ "name": "review_remediate", "arguments": { "fromRun": "20260728T140311-0421-9f3c…", "workspace": "/abs/project", "output": "patch" } }
// ← content: [ {"type":"text", …}, {"type":"resource_link", "uri":"aimesh://run/20260728T141502-0187-4a1b…/patch", "mimeType":"text/x-diff"} ]
//   receipt: { patchArtifact: "patches/changes.patch", patchSha256: "sha256:…", patchResource: "aimesh://run/20260728T141502-0187-4a1b…/patch" }

{ "method": "resources/read", "params": { "uri": "aimesh://run/20260728T141502-0187-4a1b…/patch" } }
// ← contents: [ { "uri": "aimesh://run/20260728T141502-0187-4a1b…/patch", "mimeType": "text/x-diff", "text": "--- a/…" } ]
```

The patch is **linked, never inlined**, at any size. A truncated-but-syntactically-valid diff reads as
complete, which is worse than a reference.

**A patch larger than 4 MiB cannot be fetched over MCP.** `resources/read` refuses any artifact over its
4 MiB bound (below), and the patch has no other channel on this surface: the remediation still succeeds
and its receipt still names the resource and its digest, but the read is refused. Such a patch exists
only in the run directory on the server's machine. A caller that must receive every patch should treat
a refused read of `patch` as "patch not delivered" and narrow the remediation (fewer findings per apply)
or use the CLI.

**What a resource read enforces.** The store resolves a *registration*, never a caller-supplied path, so
there is no request shape that reaches a file the server did not itself publish — an unpublished URI is
unaddressable rather than merely refused. The read itself goes through the same identity-bound,
no-follow, regular-file-only path the containment layer uses (`workspace.ReadUnder`), it is bounded at
4 MiB and **refuses** an oversized artifact rather than truncating it, and when the artifact was
published with a recorded digest that digest is **re-verified on every read** — an artifact that no
longer matches what its receipt says is refused rather than served as though the receipt still described
it. A read that fails for any reason other than a containment refusal returns a fixed message with
`reasonCode: "artifact_unreadable"` and no path; the detail goes to the server's diagnostics stream, so
a failure never discloses the run directory.

**Retention follows the run.** A run's resources are dropped when the run is evicted from the registry, at
the same moment `explore_run_result` stops answering for it. See [Known gaps](#known-gaps).

### The governance invariant

`outputSchema` is a **four-branch** `oneOf` keyed on `state`, each `state` a `const` rather than an
`enum`, so exactly one branch can match any payload:

| `state` | Required fields |
|---|---|
| `running` | `runId`, `state`, `panel` |
| `complete` | `runId`, `state`, `mode`, `panel`, **`governance`**, **`identityCaveats`** |
| `halted` | `runId`, `state`, `exitCode`, `haltClass`, `reasonCode` |
| `cancelled` | `runId`, `state`, `haltClass`, `reasonCode`, `panel` |

`cancelled` is its own branch because a cancelled call is genuinely a fourth shape: nothing failed, there
is no result, and there may have been no time to compute an `exitCode` — but the panel echo and the
taxonomy are still owed, because a cancelled exploration still spent whatever it spent before the cancel.
It must not be emitted as the `running` shape with `state` overwritten — that payload matches no branch at
all. `aimesh review mcp`'s result schema has the identical four-branch shape.

Branches exist precisely so that `governance`, `identityCaveats` and `panel` can be **`required`** on the
`complete` branch, instead of being softened to optional so a "running" reply can validate. `panel` is
required on `running` and `cancelled` too: the requested-vs-executed echo exists from the moment a run is
admitted, so "which panel is this?" is answerable from the first reply rather than only from the last.
That is the invariant a summary must never drop, declared rather than merely promised — and validated
against every emitted payload in the build (see the note under [Results](#results)).

- **`governance`** — the host-computed record: claim tally by label, `claimsWithheld`, `claimsContested`,
  `claimsHash`, `countingPolicyHash` (hashed *before* any judgment was solicited), panel size, respondents,
  quorum. A mode that emits no counts sets `countsEmitted: false` with a note, rather than omitting the
  block: an absent key and an honest "this mode does not count" are different facts.
- **`identityCaveats`** — every seat whose model identity could not be verified, with the evidence tier and
  the caveat text. An explorer's entry also names which of its calls it was: `round` (the explorer round)
  or `phase: "confirm"` (the confirmation round). An **empty array is the positive statement** that every
  seat was verified — which is why it is required rather than omitted when empty. A synthesis from an
  unverifiable model must not read like one from a verified model.
- **`panel`** — `requested` **and** `executed`. A seat that dropped mid-run is visible by comparing the
  two halves, and `executed.droppedExplorers` names each dropped explorer with its reason. `requested.source` is always `"adhoc"`: every call composes its panel.
  `executed.canonicalizers` lists the identities whose calls actually proposed the canonicalization, in
  call order, with a substitute in place of the call it replaced; before canonicalization runs, or in a
  mode without it, it lists the requested identities (empty when the host derives them —
  `canonicalizerSource` says which).
- `result` — the mode's own terminal detail, with its honesty pairs intact: a ballot's `decision` label
  beside its counts, a comparison's `disagreedCells`/`rankingWithheld` beside its Pareto frontier, a
  forecast's `computedBy`/`poolingRule` beside its aggregate. It also carries the mode's **full result
  lists**:

  | Mode | Lists (and other result fields) |
  |---|---|
  | `map` | `findingList`, `disagreementList` |
  | `synthesize` | `componentProvenanceList`, `minorityReportList`, plus `rationale` |
  | `catalog` | `clusters`, plus `proposedDimensions` and `coverageNotes` |
  | `challenge`, `ai-collab` | `register`, `survivingStrengthList` |
  | `shortlist` | `ranking` (the ranked candidates with their tallies), `rejectList`, plus `conditionalRanking` when the candidate universe is contested |
  | `compare` | `cells`, `paretoEntries`, `dominatedList`, `excludedByFilterList`, `incomparableList`, `missingEvidenceList`, and `scalarOrder` only when every scored axis has a weight (otherwise there is none, and `rankingWithheld` says why) |
  | `forecast` | `individualEstimates` (the attributed estimates that were pooled), `outlierList`, `rejectedEstimateList`, `assumptions` |
  | a degraded run | `degraded: true`, `degradedClass`, `degradedReason`, `degradedDetail`, `label`, and the lists `envelopes`, `claimIndex`, `degradedRegister` |

  `conditionalRanking` (`contestedMappings` — a count — `contestedCanonicalIds`, `note`) marks a shortlist
  in which no entry is definitively ranked: every entry carries `withheld_conditional_ranking` or
  `withheld_contested_partition`. See [explore.md → Commands](explore.md#commands). A candidate no ballot
  placed is never in `ranking`, so the shortlist can be shorter than the cut (tally rule
  `host-ballot-tally@v2`); a candidate no ballot placed appears in `rejectList`.

  A halted exploration that still computed a degraded artifact returns it as `degraded` in the halt's
  structured content, with a text note; ACP returns it in the halt error's `data.degraded`.

  Each list is shaped `{items, total, truncated, note?}` and is capped at **200 items or 256 KiB** of
  encoded items. Past the cap it is cut in order and marked `truncated: true`, `total` still counts every
  item, and `note` points to `synthesis.json` in the captured run, which holds the whole list. No item is
  dropped without that mark.
- `narrativeUnavailable` — top level, present only when a fixed-space run (`compare`, `forecast`)
  completed without the collator's narrative: the reason. The host-computed result is complete; report
  both. See [explore.md → When a fixed-space narrative fails](explore.md#when-a-fixed-space-narrative-fails).

The governance and mode-detail projections are computed by `internal/explore/surface/runview`, shared
with the ACP surface, so the two surfaces cannot drift on what a run reported.

### `instructions`

The cross-tool contract the client model reads before choosing a tool: how the tools relate, that the job
shape exists and `idempotencyKey` is the retry mechanism, that **counts are host-computed and must never be
restated**, that the governance block and identity caveats must always be surfaced, that a shortlist is a
ballot and a Pareto frontier has no winner, that the explore tools spend money, that every call composes
its own panel from the launched adapters with model identifiers the caller looks up, and that the server
reads and changes no configuration. On reviewmesh it also states that `workspace` is an absolute directory
and the call's root, that `roots` adds directories, who performs writes (`review_doctor`'s `writes`), and
that `review_remediate` takes `fromRun` plus the workspace that run reviewed.

It is returned by `initialize` on the legacy era and by `server/discover` on the modern one, **byte for
byte the same string** — parity for free, and one place to change it. Its modern-era section says that
`resultType`, `state` and `task` are three different things and two of them are spelled "complete", and
that **this server emits no protocol log notifications on this revision**, naming where in-flight
visibility actually lives. Each sentence has a mechanism behind it that fails closed without it — the
sentence is a disclosure, never the enforcement.

## Error model

Two carriers, and the split is deliberate.

**Domain halts ride `CallToolResult` with `isError: true`** — a *successful* JSON-RPC response:

```jsonc
{
  "isError": true,
  "content": [{"type": "text", "text": "Exploration halted (run 20260728T…): … [haltClass=A reasonCode=adapter_exited_nonzero exitCode=4]"}],
  "structuredContent": {
    "runId": "20260728T140311-0421",
    "state": "halted",
    "exitCode": 4,
    "haltClass": "A",
    "reasonCode": "adapter_exited_nonzero",
    "failure": { "purpose": "…", "message": "…", "panelSize": 2, "dropped": [ … ] },
    "panel": { "requested": …, "executed": … },
    "identityCaveats": []
  }
}
```

JSON-RPC `error.data` is routinely flattened or dropped by clients — the halt taxonomy would be lost
exactly when the model needs it in order to react. Identity mismatch, adapter failure, quota and an
unknown `runId` all take this path. Branch on `reasonCode`, never on the message text.

`exitCode` and `haltClass` are always present on a halt. `failure` is present only when the halt has a
structured breakdown to give; not every halt has one. **`reasonCode` is never
empty, on either server**: an error nobody classified still yields a code-shaped reason from `internal/fault`'s
stable per-exit-code table (`internal_error`), never `""` and never a sentence. A cancelled run says
`run_cancelled` (with `haltClass: "cancelled"`) on this wire, on both servers. A cancelled review run
records the same `run_cancelled` in its on-disk `halt-record.json`. A write run (`review_remediate`, or a
`patch`/`apply` run) cancelled at a write-window boundary records `remediate_cancelled` on its halt
record and receipt instead, so a reader of the run record can tell a cancelled write from a cancelled
review. Branch on `reasonCode` directly — there is no empty case to special-case.

`exitCode` is the shared aimesh halt taxonomy (see [architecture.md](architecture.md#halt-taxonomy)): 3
config, 4 adapter, 5 model/identity, 6 containment, 7 policy/cap, 8 internal.

**JSON-RPC protocol errors are reserved** for malformed requests, unknown tools and pre-initialization
calls — cases where no run exists and nothing has been spent. Every message is a teaching error: it names
the field and the accepted values, so the corrected call is derivable rather than guessable.

| Situation | Carrier |
|---|---|
| Unknown tool, unknown method | `-32601` / `-32602` |
| Unknown field (including `profile` or `count`), wrong type, blank required field, out-of-range `waitSeconds` | `-32602` |
| Missing `panel`, a panel missing `author_remediator` (review) or `collator` (explore), over-cap panel, effort on a single-slot review role | `-32602`, naming the corrected shape (pre-spend) |
| A seat naming an adapter the server was not launched with, or one whose CLI cannot be started now, or any seat on a server launched with no adapter | `-32602`, naming the launched set or `--adapter` |
| A relative `workspace` or `roots` entry | `-32602` (`scope_call_path_relative`) |
| A declared path outside the `--root` ceiling, or one that is the filesystem root, a home directory, a system tree or a protected directory | `isError`, `haltClass: M6` (`scope_outside_root_ceiling`, `acp_degenerate_root`, `acp_root_denied`) |
| `review_remediate` with `output: "apply"` on a server launched without `--allow-writes` | `-32602`, naming `--allow-writes` and `output: "patch"` |
| `review_remediate` without `workspace` beside `fromRun`, or `apply` without `allowWrite: true` | `-32602`, with a corrected call |
| `review_remediate` naming a workspace the source run did not review | `isError`, `reasonCode: source_run_workspace_mismatch` |
| Request before `notifications/initialized` | `-32002` — **legacy era only.** `2026-07-28` has no pre-initialization state to be in, and forbids implementations of that revision to emit `-32002` at all (it meant *resource not found* in earlier revisions). It is deliberately not renumbered: doing so would change wire-visible behavior for the legacy clients that are, during the sunset window, the only clients there are, in order to tidy a path already scheduled for deletion. |
| `resources/read` for a URI this server does not publish (or a stale content digest) | `-32002` — **on BOTH eras**, and on the modern era that is a **declared deviation**, not conformance. `2026-07-28` forbids implementations of that revision to emit `-32002` at all and names `-32602` as the replacement. The code is shared with the pre-init refusal above by numeric accident: the spec assigned `-32002` to *resource not found* and this transport had already taken it for the handshake case. The two are unambiguous in practice (one occurs only before the handshake, the other only after) and each message names its own case, but the modern-era emission is a real gap — see [Known gaps](#known-gaps). |
| Modern request missing `_meta.protocolVersion` or `_meta.clientCapabilities` | `-32602`, naming both keys and our supported list |
| Modern request naming a version we do not implement modernly | `-32022` (`UnsupportedProtocolVersionError`) with `data.supported` + `data.requested` — the one **recognized modern error**, so a probing client stays modern and retries from the list rather than falling back to `initialize` |
| `ping` / `logging/setLevel` on the modern era | `-32601`, naming the replacement |
| Modern request on a legacy-latched process (or the reverse) | `-32600` / `-32601`, teaching: start a new process for the other era |
| Run halt (adapter, config, containment, unparseable output, a proven identity mismatch) | `isError`, the halt's own class. A proven mismatch is exit 5 with `reasonCode: model_identity_mismatch` (review `haltClass: E`; explore `haltClass: model`). **Any weaker identity status is never a halt** — it is reported in `identityCaveats` and the run completes normally. |
| Unknown / expired `runId` | `isError`, `reasonCode: unknown_run_id` |
| Remediation that COMMITTED but refused a protected-path finding | `isError`, `state: "complete"`, `outcome: "partial_refusal"`, `reasonCode: apply_refused_protected_path` — see [Partial refusal](#partial-refusal-a-protected-path-target-does-not-discard-the-run) |

Note the last row: `isError` here does **not** mean the run failed. It is the coarse "this is not a clean
success" signal, and the payload beside it says exactly what was and was not written.

Log notifications (`notifications/message`) are **best-effort by contract**: on the legacy era they are
dropped below the client's level, and on `2026-07-28` there are none at all. Either way no
governance-relevant fact exists only there — the result and the run record carry it. Declining the channel
turns that standing rule into a structural fact rather than a discipline.

## Admission and spend governor

Every run-starting tool spends money on someone else's account, so every refusal is a **teaching error that
names the limit and the current count**.

| Control | Default | Refusal |
|---|---|---|
| Panel size | explore: 2..16 explorers; review: 1..16 reviewers | `-32602`, naming the cap |
| Arguments per call | 1 MiB | `-32602`, naming the limit |
| `waitSeconds` | 1..120 | `-32602` |
| `idempotencyKey` | — | a duplicate sent to the **same server process** while the run is still in its registry returns the **existing** run, active or finished; it never re-spends. On `aimesh review mcp` the key is also bound to the tool and the run-forming arguments: a reuse with different ones is `-32602` |

The idempotency guard is checked **before** a run is admitted, so a retry of a dropped *request* on the
same connection returns the original run rather than a second panel billed to the same person for the
same question. **It does not survive a dropped connection.** The keys live in the in-memory
[run registry](#run-registry): when the stdio transport reaches EOF the server cancels every in-flight
run and the keys go with it, and an evicted finished run's key is gone too. Reissuing the call on a new
server process starts — and pays for — a new run. A caller that must not double-spend after a
reconnect should first look for the earlier run's result through its own records rather than retrying
blind.

Concurrency is set per call with `maxParallel` rather than at launch: the right bound depends on the
caller's machine (memory, local model weights) and on provider rate limits, neither of which the server
can see. It limits parallelism only; every seat or explorer still runs.

## Security posture

Both servers share the first, second and last of these. The bullets that name `explore` tools —
no filesystem reads, the sanitized `explore_list`/`explore_doctor`, static doctor, run capture —
describe `aimesh explore mcp` only: `aimesh review mcp` **does** read the files under the absolute
`workspace`, `roots` and authority paths a call declares. Its posture (per-call scope, the sanitized
`review_list`/`review_doctor`, and the write primitive) is in [aimesh review mcp](#aimesh-review-mcp).

- **No configuration, read or written.** The server reads no saved aimesh configuration, and there is no
  setup, repair, adapter-add or model-key tool, and no parameter that reaches configuration. Its adapters
  come from its launch arguments; a call composes from them.
- **Egress is bounded by the named adapters.** Content a call sends reaches only the adapters the operator
  named with `--adapter` (or `AIMESH_ADAPTERS`). Naming an adapter is the operator's decision about who may
  receive content; nothing on the wire adds one.
- **No filesystem reads (explore only).** The artifact under exploration is supplied inline. There is no
  path parameter on any explore tool.
- **`explore_list` and `explore_doctor` are sanitized.** They report adapter identifiers, their availability, modes
  and readiness booleans — and **no binary paths, launch arguments or environment detail**. A tool result
  is inference input for a third party: whatever these return is likely to end up in someone else's model
  provider's logs. The projection types carry no path field at all, so the rule cannot be forgotten by the
  next person to add a field; readiness details composed by the adapters and `internal/doctor` (which legitimately name where a
  binary was found) are redacted to `<path>` on the way out, and the redaction is **visible** rather than
  silent.
- **`explore_doctor` is static only.** No model call is made and nothing is spent, which is what lets it
  honestly carry `readOnlyHint`. A caller that wants to know whether the panel's agents can do real work
  asks on the run itself with `verifyReadiness: true`.
- **Run capture is on by default.** Every run writes a run directory under `$EXPLOREMESH_ARTIFACT_DIR`
  (unset: the project-local `.aimesh/explore/runs/` when a `.aimesh/` state directory exists, else a
  subdirectory of the OS temp directory — never a relative path inside the caller's repository), and the
  wire `runId` **is** that directory's name — a run id that did not
  name its own audit record would make the record unfindable from the only handle the caller has. The
  absolute path is never put on the wire. `--no-capture` turns it off.
- **The transport is not an authorization boundary.** Annotations and hints coordinate with the host's
  permission layer. What actually holds is the launch binding: the adapter set, the panel caps and the
  spend governor are all fixed before the first frame is read.

### `explore_list` and `explore_doctor` payloads

| Tool | Fields |
|---|---|
| `explore_list` | `adapters[]` (`name`, `kind` `shell`\|`http`\|`fake`, `available`, `reason` when not available, `source` `flag`\|`env`, `identityEvidenceCapability`), `modes[]`, `limits`, `note` |
| `explore_doctor` | `ok` (at least one launched adapter can start), `checks[]` (`adapters` when none was named, else one `adapter: <name>` row each), `protocolMode`, `protocolEra`, `note` |

## `aimesh review mcp`

```bash
aimesh review mcp [--adapter <name>[=<path>]]... [--allow-writes]
                  [--root <dir>]... [--allow-broad-root] [--allow-protected-path <path>]...
                  [--verify-cmd <cmd>]... [--verify-timeout <dur>] [--verify-baseline]
                  [--protocol dual|legacy] [--framing newline|content-length]
                  [--wait-seconds <n>] [--turn-timeout <dur>] [--strict-schema]
```

```json
{ "mcpServers": { "reviewmesh": { "command": "aimesh", "args": ["review", "mcp", "--adapter", "claude-code", "--adapter", "codex-cli"] } } }
```

Everything above about the transport, the job shape, the run registry, the error model and the per-call
limits applies unchanged. What follows is what is different — and all of it follows from one fact:
**this server takes filesystem paths, and one of its tools writes.**

### Scope is declared per call

`aimesh explore mcp` reads no files, so it needs no scope. This one does. A host can change folders after
starting its servers, and one server can serve several conversations at once, so there is no single launch
folder to trust and nothing is inferred from where the process started. Instead **each call declares the
directories it is about**, and that call is judged against exactly those:

- **`workspace`** is an **absolute** directory and is the call's root. A relative path is refused
  (`scope_call_path_relative`).
- **`roots[]`** adds other absolute directories the call reads — for example the project folder that holds
  authority documents while the workspace is a temporary copy. Each follows the same rules as the workspace.
- No declared path may be the filesystem root, a home directory or its parent, a system or shared tree, or a
  secret path; the read denylist, which nothing waives, still applies inside every declared path. A
  workspace that is, or sits inside, `.git` or agent/IDE configuration (`.claude`, `.cursor`, `.codex`,
  `.gemini`, `.vscode`, `.idea`, `.windsurf`, `.mcp.json`) is refused too — **unless the operator launched
  the server with `--allow-protected-path` naming that workspace or a directory above it** (inside the
  `--root` ceiling when one is set), which admits it and permits writes at or under the waived path. A root
  inside `.git` is refused whatever the launch flags; `.git`, `.aimesh` and secret paths are never
  writable, and root confinement still applies. With no ceiling, a waiver applies to a call only inside
  the paths that call declares. See
  [security.md §2](security.md#2-what-is-refused-even-inside-an-allowed-root-the-denylist).
- **`--root <dir>`** (repeatable) is an optional operator **ceiling**: every declared path must lie inside
  it (`scope_outside_root_ceiling`). `--allow-broad-root` is the explicit, recorded opt-in for a `--root`
  the degenerate rule would refuse; it never waives the denylist, and a path a call declares can never
  waive it.
- A legacy client that declares `capabilities.roots` answers `roots/list`; those roots only **narrow**:
  every declared path must also lie inside them. Only local `file://` roots count: a root list with no
  `file://` entry (empty, or only other URI schemes) narrows nothing, and the `--root` ceiling still
  bounds every call. A modern client has no `roots/list`, and declares its scope on the call.
- An `inlineWorkspace` consumes no scope: its content is materialized into a directory this process owns.
  A present `inlineWorkspace` is judged by presence, not size: `{}` alone is refused as empty, and `{}`
  beside `workspace` is refused as ambiguous.
  It is bounded at 200 entries, 256 KiB per file and 768 KiB in total, the same bounds as ACP.
- A blank `--root` value (or one that expands to blank) is refused at launch with `acp_root_unusable`,
  never read as "no ceiling".

The implementation is shared with the ACP surface (`internal/review/surface/acp/roots.go`), so the two
agent surfaces cannot diverge on what a call may read.

### Tools (`aimesh review mcp`)

| Tool | Spends? | Writes? | Purpose |
|---|---|---|---|
| `review_report` | **yes** | no | run the governed cycle; return the adjudicated findings with per-seat provenance |
| `review_remediate` | **yes** | with `output: "apply"` only | produce the diff for, or apply, an already-adjudicated accepted set — listed on every server |
| `review_list` | no | no | the launched adapters and their availability, the write modes (`report`/`patch`/`apply` — reviewmesh's sense of "mode", not exploremesh's exploration modes), who performs writes, the ceiling count, and `limits` (per-call bounds, plus run counts that are reported, not limited) |
| `review_doctor` | no | no | static readiness of the launched adapters, plus who performs writes |
| `review_run_status` | no | no | poll a run |
| `review_run_result` | no | no | fetch a run's full result (or a remediation's receipt) |

#### `review_list` and `review_doctor` payloads

| Tool | Fields |
|---|---|
| `review_list` | `adapters[]` (`name`, `displayName`, `kind` `shell`\|`http`\|`fake`, `available`, `reason`, `source` `flag`\|`env`, `identityEvidenceCapability`), `modes[]`, `limits`, `remediation` (`writes`, `diffAvailable`, `note`), `roots` (`ceiling`: the number of `--root` directories), `note` |
| `review_doctor` | `ok`, `checks[]`, `writes`, `diffAvailable`, `rootCeiling`, `verify` (`commands` count, `baseline`, `timeoutSeconds` — never the commands), `protocolMode`, `protocolEra`, `note` |

`writes` is `"aimesh"` when the server was launched with `--allow-writes` (so `output: "apply"` writes the
workspace) and `"agent"` otherwise (aimesh changes no project content; ask for `output: "patch"` and apply
the diff yourself). `diffAvailable` is always `true`. No path — adapter binary, ceiling directory or
workspace — appears in either payload.

#### Annotations

| Tool | `readOnlyHint` | `openWorldHint` | `idempotentHint` | `destructiveHint` |
|---|---|---|---|---|
| `review_report` | **false** | **true** | **false** | false |
| `review_remediate` | **false** | **true** | **false** | **true** |
| `review_list`, `review_doctor`, `review_run_status`, `review_run_result` | **true** | false | true | false |

The two review tools cross-reference each other in their descriptions ("makes **no** changes — to apply the
accepted fixes use `review_remediate`", and the mirror), because the client model chooses between them from
those descriptions alone. Annotations are advisory; nothing server-side keys off them.

An annotation's **title** is held to the same standard as its hints, and a test enforces it: a title may
not say "read-only" beside `readOnlyHint: false`, nor claim to write or spend beside `readOnlyHint: true`.
The title is what a human reads in a permission prompt while the host decides on the strength of the hint,
so a disagreement between them is exactly the mis-signal these annotations exist to prevent.
`review_report` is titled *"Review (reports findings; writes no workspace changes)"* — it spends and
writes a run directory, and it changes no workspace file.

### `review_report`

| Field | Required | Notes |
|---|---|---|
| `workspace` **XOR** `inlineWorkspace` | ✓ | strict top-level `oneOf`. `workspace` is an **absolute** directory — see [Scope](#scope-is-declared-per-call) |
| `panel` | ✓ | `{reviewers[], author_remediator, cross_check?, verifier?, remediation_worker?}` — see below |
| `roots[]` | | extra absolute directories the call reads |
| `authority[]` | | the authority manifest — see below |
| `paths[]` | | review only these **workspace-relative** paths or globs (the CLI's `--path`) — see [File scope](#file-scope-paths-changedsince-changedvs) |
| `changedSince` | | review only files modified within a window (the CLI's `--changed-since`): a duration or an RFC3339 stamp |
| `changedVs` | | review only files changed against `diff`, `staged` or a ref (the CLI's `--changed-vs`); needs a git repository |
| `workspaceOverrides` | | `{include[], exclude[]}`, the CLI's `workspace` configuration section: workspace-relative paths that re-include a directory excluded only by a generic build or dependency name, or that add exclusions — see [review.md → What a review leaves out](review.md#what-a-review-leaves-out-workspace-exclusions). Strictly decoded; an invalid entry is invalid params with its `reasonCode` (`workspace_override_path_invalid`, `workspace_include_protected`, `workspace_override_path_missing`) before any model call. Applies to inline workspaces too |
| `waitSeconds` | | 1..120, default 25 |
| `maxParallel` | | ≥0 (negative is refused). Bounds how many reviewer seats invoke at once; omitted or 0 runs the whole panel. Wall clock only |
| `callTimeoutSeconds` | | 1..7200, default 600. The limit for each single model call (the CLI's `--call-timeout`); a reviewer seat whose call runs past it is lost to the panel, any other lane's halts the run, and either message names the limit, how to raise it and the seat's effort. Refused as invalid params when above the server's `--turn-timeout`. Echoed as `shape.callTimeoutSeconds` on a dry run and recorded in `run-state.json` |
| `dryRun` | | resolve everything, spend nothing: `status: "planned"` and a `shape`. The text content renders the shape as a plan (seat and lane counts, the call range) and states that no model was contacted and no model identity was verified |
| `verifyReadiness` | | before dispatch, one bounded one-token call per distinct adapter/model; **spends**, and `dryRun` prices it |
| `includeHostReview` | | the CLI's `--include-host-review`: a report-only pass in which `author_remediator` reviews too; its findings carry `source: "author_self_review"` and are never written, including by a later `review_remediate`. **Spends**, and `dryRun` prices it. `review_remediate` refuses it as invalid params (`host_self_review_mode_invalid`) |
| `idempotencyKey` | | ≤200 chars. A repeat returns the **existing** run |

`panel` is **required**:

```jsonc
{ "panel": {
    "reviewers": [ {"adapter": "claude-code", "model": "sonnet"},
                   {"adapter": "codex-cli",   "model": "gpt-5", "effort": "high"} ],
    "author_remediator": {"adapter": "claude-code", "model": "opus"},
    "cross_check": {"adapter": "codex-cli", "model": "gpt-5"} } }
```

- **`reviewers[1..16]`** — the blind primary panel. A different `effort` is a different vantage, so it is
  part of a reviewer seat's identity.
- **`author_remediator`** — **required**. It is the host-adjudication seat whose judgment becomes the
  accepted set, and it is never defaulted: a hidden default would mean composing a panel whose judge the
  caller never saw.
- **`cross_check`** and **`verifier`** — optional. A run without them does not perform those steps and lists
  them in the result's `shape.skippedSteps`.
- **`remediation_worker`** — optional. When named, a run that writes drafts each finding's edits with
  this seat and the `author_remediator` checks them, taking over when the worker fails twice (see
  [review.md → The remediation team](review.md#the-remediation-team)). It must differ from
  `author_remediator` in adapter or model; an identical seat is invalid params with `reasonCode`
  `remediation_worker_same_as_lead`. `review_report` accepts it and writes nothing, so it lists
  `remediation_worker` in `shape.skippedSteps`.
- A single-slot role seat takes no `effort` (refused rather than silently dropped); put an effort-bearing
  identifier in its `model` instead.
- Every seat names an adapter the server was launched with whose CLI can start now, and the exact model
  identifier that adapter's CLI accepts. aimesh passes the identifier through verbatim; the calling agent
  looks it up for its adapter and license.

A `profile` key is an unknown field: the server reads no saved profiles.

`authority[]` entries are `{name, path XOR content, mediaType?, expectedHash?, completeness?, ranges?}` —
the same declaration the CLI takes via `--authority-manifest` and ACP via `_meta.reviewmesh.authority[]`,
enforced by the same engine and therefore with the identical fail-closed rules: root-scoped path reads,
hash pinning, **no silent truncation** (a `requireFull` document is embedded whole at any size; partial
inclusion happens only through declared `ranges`), and inline `content` is **report-mode only** and
excluded from the host-adjudication prompt. There is no byte budget; the one cap is the same everywhere:
**8 documents** (`authority_too_many_docs`) — and the tool schema's `maxItems` is *derived from* the
engine's constant rather than restated beside it, with a test asserting the two agree, so a caller learns
the bound from the declaration instead of from a refusal.
"Exactly one
of `path`/`content`" is enforced by the server rather than expressed as a schema `oneOf`. A `path` must be
**absolute** and inside the call's declared scope: a relative one is refused (`-32602`,
`scope_call_path_relative`) before anything is read, because this server shares no working directory with
its caller. (The CLI resolves a typed relative path against its own working directory.)

#### File scope: `paths`, `changedSince`, `changedVs`

These are the CLI's `--path`, `--changed-since` and `--changed-vs`, with the same semantics: the same run
code builds the selection, several selectors select the **union** of their files, and the result carries
the same `scope` block (see [review.md → Reviewing part of a tree](review.md#reviewing-part-of-a-tree-scope)).

- **`paths`** are **workspace-relative**, as on the CLI, and resolve against the call's absolute
  `workspace` (or the directory an `inlineWorkspace` is materialized into). An absolute path is refused
  (`scope_invalid`). Each path is then judged by the call's scope resolver — a plain path as written, a
  glob by the directory prefix before its first wildcard — so a path outside the declared roots
  (`scope_outside_root`) or on the read denylist (`scope_read_denied`) is a containment halt (M6), never
  a silently narrower review.
- **`changedSince`** takes a duration (`"2h"`) or an RFC3339 stamp and works in any directory.
- **`changedVs`** takes `diff`, `staged` or a ref, and needs a git repository; elsewhere it is refused
  (`scope_baseline_unavailable`).
- A selector that matches no file is refused (`scope_selected_nothing`) rather than falling back to the
  whole tree; a present but empty `paths` array is refused the same way. An unparseable window is
  `scope_invalid`.

All three are refused on `review_remediate` (`-32602`): a remediation acts on the files its source run
selected and cannot re-select them.

#### Result

A **four-branch** `oneOf` keyed on `state` — `running`, `complete`, `halted`, `cancelled` — each `state` a
`const` rather than an `enum`, so exactly one branch can match any payload. `cancelled` is its own branch
because a cancelled call is genuinely a fourth shape: nothing failed, there is no result, and the panel
echo and taxonomy are still owed. The panel echo is `required` on `running` and `cancelled` as well as on
`complete`, since it exists from the moment a run is admitted.

`review_run_result` declares the **union** of this schema and `review_remediate`'s, because it fetches any run
this server started and a remediation's result is a receipt, not a review; branch on `tool`.

On `complete`, **all** of these are `required` — the governance invariant made client-side checkable
rather than promised in prose:

| Field | Why it is required |
|---|---|
| `findings[]` | each with `supportingSeats[{seatId, adapter, model, identityTier}]`, host-computed `agreementCount`, `dissentingSeats[]`, the qualifiers that say what the count was worth (`distinctModels`, `agreementIndependence`) and what the seats that ran did with it (`consensus`), and `applyable: false` + `applyRefusalReason` (`authority_only`, `no_workspace_evidence`, `report_only_lane`, `protected_path`) when a write rule refused it; each also carries `grounding`, the host's check of its citation against the tree (see [review.md](review.md#does-the-finding-point-at-real-code-citation-grounding)) |
| `counts` | host-computed totals, including `accepted` (exactly what `review_remediate` would write) and `quarantined` |
| `identityCaveats[]` | an **empty array is the positive statement** that every lane was verified |
| `authority[]` | the inclusion manifest: per document the source, full/embedded hashes, byte counts, `complete` |
| `withheld[]` | files a containment rule kept out of the reviewed set — silence about a file nobody was shown is not approval |
| `panel` | `requested` **and** `executed`: one entry per requested seat, including one that halted |
| `status`, `mode`, `workspaceSource`, `remediable` | `remediable` is `false` for an inline review and for a run with zero accepted findings — there is nothing to apply |

When `remediable` is true, the text rendering ends with the exact `review_remediate` call for the diff, and
on a server launched with `--allow-writes` the exact apply call too. Halt, refusal and receipt text and the
server's log messages redact host paths; the `reasonCode` is the branchable signal.

`runId` has the shape `<UTC timestamp>-<sub-second>-<random>`, e.g. `20260728T140311-0421-9f8e7d6c5b4a3210`.
It carries **nothing about this host and is never a filesystem path** — the audit run directory is
deliberately absent from the payload. The id *is* that directory's own name, which is what makes it a
durable handle for `review_remediate {fromRun}` after the registry entry is gone; but a name is not a
location, and where this server keeps its runs is still never disclosed.

The timestamp is the run's start time, which discloses nothing to the caller that made the call. It is
there so run directories sort chronologically alongside the CLI's and ACP's, which share the same prefix.
The random component makes the name collision-free: two runs admitted in the same 0.1 ms would otherwise
be handed the same directory.

A finding with `applyable: false` is **reportable and never writable** — a write rule refused it,
for example because it traces only to authority text (`authority_only`), or because a report-only pass
raised or recovered it: the verifier, the host self-review, or a dismissal the final self-critique
overturned (`report_only_lane`). The flag is persisted with the decision set, so a `fromRun` replay refuses
the finding too. A seat's identity tier never makes a finding
unwritable; it is reported in `identityCaveats` and `supportingSeats`. That verdict is computed once, by the host, during
the run that produced it, and the remediation path re-reads it rather than re-deriving it.

### `review_remediate` — the diff always, the write on a double opt-in

`review_remediate` is listed on every server, because the **diff is always available**:
`output: "patch"` produces the complete unified diff of the accepted set (collected as a
[resource](#fetching-what-a-run-produced-resources)) and changes no project content. An agent that is
allowed to edit files can apply that diff with its own tools. It is a git-style diff with LF-normalized
lines, so a CRLF file needs the conversion described in [review.md → Applying into a tree you were already working in](review.md#applying-into-a-tree-you-were-already-working-in). Writing the workspace from aimesh itself —
`output: "apply"` — takes two gates.

**Gate 1 — the operator, at launch.** `output: "apply"` is refused with `-32602` unless the server was
launched with `--allow-writes`; the refusal names the flag and points at `output: "patch"`. The grant is
reported by `review_doctor` and `review_list` as `writes: "aimesh"` (granted) or `writes: "agent"` (not),
so a calling agent learns who performs writes before it asks, and a write-capable server also announces
itself on stderr at launch. The Manager applies no further configured ceiling to this surface: the launch
grant is the ceiling.

**Gate 2 — the caller, per call.** Every `apply` must pass `allowWrite: true`, literally. Omitted or `false`
is a field-addressed teaching error **before any spend**, carrying a corrected example call. `patch` needs
neither gate.

> **`allowWrite` is not human consent.** The value is supplied by the **calling model**, in the same call it
> authorizes — and the teaching error above even shows the corrected call with `"allowWrite": true` in it,
> because refusing to say what a well-formed call looks like would only make the model guess. What the field
> honestly provides is an **auditable declaration** that this request was a write request, and an **argument
> a host can show a human** before forwarding the call — a per-call human prompt lives in the MCP host, not
> here. The enforcement a model cannot supply is the operator's **launch flag** and the **scope
> confinement** every call is judged against. An out-of-band approval token
> (issued to a human, presented by the call, verified by the server) would be genuine per-call consent; it is
> a legitimate future design and is deliberately not built here.

#### One form: `fromRun`

`review_remediate` has one form: a completed `review_report` run's `runId` as `fromRun`, plus the
**absolute `workspace` that run reviewed**. There is no one-call review-and-write on MCP (the CLI keeps its
full cycle).

**Why two calls.** Under `2026-07-28` stdio a cancelled request may receive *no further message at all*. A
one-call review-and-write would be a write shape whose caller can be left holding **nothing**. `fromRun` is
not a key the caller invents — it is a value the caller **already received, in a completed response,
before the write request was ever sent**, and cancellation cannot retract a message already delivered. It
is the specification's own prescribed pattern: state spanning requests "**MUST** be referenced by an
explicit identifier the client passes on each request" (`basic/index`). The rule applies on both eras.

`review_remediate` also takes `waitSeconds`, `select[]`, `idempotencyKey` and `callTimeoutSeconds` (the
per-call limit for the remediation call, with the same range and `--turn-timeout` check as on
`review_report`). It also takes `workspaceOverrides`, but the write always uses the overrides the source
run recorded: an absent value or the same value restated is accepted, and any other value is invalid
params with `reasonCode: "workspace_overrides_conflict"` before anything is written.

```jsonc
// The diff, on any server
{ "fromRun": "20260728T140311-0421-9f3c…", "workspace": "/abs/project", "output": "patch" }
// The write, on a server launched with --allow-writes
{ "fromRun": "20260728T140311-0421-9f3c…", "workspace": "/abs/project", "output": "apply", "allowWrite": true }
```

Adjudication is paid **once**, and the accepted set is readable by a human *before* anything is written.
There is exactly **one** write path in this server.

**The workspace is required, and it is checked.** It locates the source run's record, and it must be the
tree that run judged: a workspace the run did not review is refused with
`reasonCode: "source_run_workspace_mismatch"` before anything is written. It is also the call's
[scope](#scope-is-declared-per-call), so the same absolute-path and ceiling rules apply, and `roots` may add
directories.

The accepted set, the panel and the authority manifest all come from the source run. `panel` and
`authority` are therefore meaningless there, and the schema forbids them — so the server **refuses** them,
naming the parameter, rather than parsing and dropping them. Each names a governance input (which panel
produced the accepted set, which intent it was judged against); accepting the call and ignoring the
parameter would tell the caller the opposite of what happened. Run a fresh `review_report` with the panel
and authority you want, then apply *that* run.

#### `select` — selective apply, keyed on the fingerprint

`select: ["sha1:…", …]` narrows the write to the accepted findings you name. Omit it and the whole
accepted set is applied.

**The selector is the HOST-COMPUTED `fingerprint`, never a finding's `id`.** Every finding in
`review_report`'s result carries both. The `id` is model-authored and is renumbered by the run; keying
a write set on one would let a model relabel findings until "apply only this one" selected something
else. A fingerprint is derived by us from the finding's own file and the host's anchor for its
location (see [review.md](review.md)), and a model cannot set the anchor, so the
only way a model changes what a fingerprint names is by proposing a **different finding, openly**.

```jsonc
// 1. read the accepted findings and their fingerprints
{ "workspace": "/abs/path", "panel": { … } }        // → review_report
// 2. write exactly two of them
{ "fromRun": "20260728T140311-0421-9f3c…", "workspace": "/abs/path", "output": "apply", "allowWrite": true,
  "select": ["sha1:1a2b…", "sha1:9f8e…"] }         // → review_remediate
```

The rules, all fail-closed:

- **A selection can only narrow.** A fingerprint that names no finding in the source run is **dropped**
  — never resolved against another run, never fetched from anywhere — and reported in
  `selection.unmatched`, so a mistyped selector is visible instead of silently shrinking your write.
- **An empty `select` is refused**, not treated as "apply everything". It names zero findings, and a
  call that read as a normal apply while writing nothing is the one outcome a caller can neither detect
  nor survive.
- **A selection that matches *nothing* is refused too**, with `reasonCode:
  "apply_selection_matched_nothing"` and the unmatched list. Nothing is written.
- **A selection on a run whose effective mode is `report` is refused** (`reasonCode:
  "select_without_write"`, exit 3 on the CLI), on every surface: a selection narrows a write, and a
  run degraded to `report` by its surface ceiling writes nothing to narrow.
- The result carries `selection: {requested, matched, unmatched}` — all three lists always present —
  and the receipt records it durably, so a caller whose response was lost can still answer "what did I
  ask to narrow to" from the run directory.

**One write per source run, selection or not.** On the same server process, the source-run guard decides
whether an earlier `review_remediate {fromRun: X}` answers a new one, and it does not distinguish
selections:

| Earlier remediation of `X` | A new request in the **same** `output` | A new request in the **other** `output` |
|---|---|---|
| still running | attaches to it | refused, `reasonCode: "source_run_remediation_in_flight"`; retry when it finishes |
| completed | returns its result | runs — a `patch` followed by an `apply` is the ordinary flow |
| an `apply` that committed | returns its receipt | returns its receipt |
| halted or cancelled with nothing committed | runs again | runs |

So **"apply 1–3, then 4–5" is not available from one report run**: a second `apply` with a *different*
`select` returns the first apply's receipt. Choose the selection in one call, or produce a fresh
`review_report` for the second tranche. Loosening this would trade a caller convenience for the one
guarantee this surface exists to keep. A retried remediation is still held to the base-hash pins, so it
can never write over files the first one changed.

The same capability is `--select <fingerprint>` (repeatable) on the CLI and `select: [...]` on ACP's
`session/prompt`. All three thread into the one governed write path, and all three guarantee the same
thing about the **write set**: nothing outside the named fingerprints is written.

**Both from-run forms also guarantee the *inspected* set.** `review_remediate {fromRun}` replays a
**stored** decision set — the exact findings adjudicated by the run you read — and re-verifies its base
hashes before writing. ACP's `session/prompt {mode: "apply", fromRun}` does the same
([acp.md](acp.md#a-write-turn-needs-a-run-handle-and-it-applies-that-run-the-two-turn-contract-reviewmesh-only)),
so `select` narrows the stored set on that surface too. On a full
cycle with no `fromRun` — the CLI's ordinary `--apply`, or an ACP `patch` turn deciding for itself —
`select` narrows *that run's own* adjudication, which is a different and weaker thing and is documented
as one.

**A `fromRun` handle outlives the registry.** The in-memory entry is the fast path, not the only one: on a
miss — an evicted run, or one from before a restart — the server resolves the handle from the source run's
**own directory** (`decisions/decision-set.json`), which is the same file, written by the same run, that
ACP reads. The handle is **verified, not trusted**: it is looked up only among the run-record locations of
the named `workspace` (its `.aimesh/` state directory when it has one, else the temp run directory); the
`runId` must name an immediate child of that location both as spelled and after symlink resolution, and
must carry a decision set whose recorded run id is that directory's own name. Every other outcome — a fabricated id, a
path, a traversal, a run that recorded no set (a remediation does not) — is the same
`reasonCode: "unknown_run_id"`, so a caller learns "not a run of mine" and nothing else.

**What the stored set carries.** Besides the accepted findings and their decisions, the set records the
source run's panel, its roles, and the `adapterOverride` and `modelOverride` it ran with, so the
remediation seats of a `fromRun` write are the source run's own; a seat whose adapter this server was not
launched with is a configuration fault (`reasonCode: "lane_adapter_unconfigured"`). Its base-hash pins are
the file contents as reviewed, taken when the source run's cycle started, not when it ended.

**What a second apply gets, and why it differs across a restart.** Neither answer writes twice; they
report differently, and a client must be able to tell them apart:

| When | Answer | Why |
|---|---|---|
| the same server process, while the first remediation is still in the registry | the **original result**, unchanged — its `isError` and `outcome` included, so a first apply that ended `partial_refusal` replays as `isError: true` with the same refusals; a first apply still running is attached to rather than restarted (a first apply that halted with nothing committed holds nothing, and the second runs) | the source-run guard is in memory and recognizes the replay |
| after a restart (or after the entry was evicted) | normally a **halt**, `reasonCode: "stale_decision_set"`, nothing written | the guard is gone with the registry, and the first apply changed the very files the stored set pins, so the durable base hashes no longer match |

**The base hashes are a staleness check, not an at-most-once guarantee.** Once the in-memory guard is
gone, all that stands between a stored decision set and a second apply is whether the pinned files still
hold the reviewed bytes. If they hold them again — the first apply was reversed with its undo patch, or
the files were otherwise restored — a replay passes the check and applies the set a second time. There is
no durable "already applied" record. This is deliberate and is exactly what ACP does: a durable record on
a write path is where a wrong record becomes a false success, and an honest halt costs a caller a round
trip, while a wrong receipt costs it the truth about its own files. A caller that reverses an apply and
does not want it re-applied should not replay the same `fromRun`.

`output: "apply"` needs `--allow-writes`; `output: "patch"` produces the diff artifact and changes
nothing. `inlineWorkspace` is refused on this tool — there is nothing real to write to — and a `fromRun`
naming an inline review halts with `inline_workspace_not_remediable`.

#### What the write is bound to

Before anything is written, four bindings are verified. Each answers a question the others cannot.

| Binding | Refusal | Why a pathname/position/hash alone is not enough |
|---|---|---|
| **Decisions ↔ findings, by ID** | `decision_set_unreconciled` | The wire form is two parallel arrays. Pairing by position silently authorizes a *different* finding for any record that was reordered, truncated or migrated — every individual value still well-formed. |
| **The reviewed root, by identity** | `remediation_workspace_identity_changed` | The decision set stores the workspace as a *string*. The root's device+inode and canonical path are captured when the report completes; point the string at a different checkout whose targeted files carry the same bytes and every content check still passes. |
| **Each edit target, by review record** | `remediation_edit_outside_finding`, `remediation_edit_target_unreviewed` | Scope answers *where* a write may land, never *what was reviewed*. A hunk must target its own finding's file, a file a reviewer was shown, and a file the review base-hashed. |
| **Each destination's content** | `stale_decision_set` | See below. |

#### Staleness, checked twice

The base hashes of every file the accepted findings target are captured **when the report run's cycle
starts**, before any reviewer runs, so an edit made while the reviewers ran is caught. They are
re-verified before the write window opens. (The reviewed root's device+inode identity is captured separately,
when the report completes.) One changed byte halts with
`reasonCode: "stale_decision_set"`, naming the files: the decisions describe a workspace that no longer
exists, and applying them anyway would be acting on a stale judgment. A file that did **not** exist at
review time is recorded as absent, so its later appearance is a mismatch too.

A full-cycle `patch` or `apply` run (CLI `--patch`/`--apply`, an ACP `patch` turn deciding for itself) is
held to the same rule within the run: it hashes the reviewable files when each cycle starts, and when that
cycle's write window opens every target must still match. A target that changed while the reviewers and
the adjudicator ran halts the run with the same `stale_decision_set` and nothing is written.

That first check is not the last word, because everything between it and the commit takes time — a model
call can take minutes. So each destination's **content** is digested again **inside the commit, immediately
before it is replaced**, and compared against the same pin. This is what catches a concurrent *in-place*
save: an editor rewriting a file keeps its device+inode, so the identity re-verification the commit already
performed is satisfied by a file whose every byte changed. A mismatch refuses and the whole commit rolls
back, with the same `stale_decision_set` code.

> **The residue, stated plainly.** There is no filesystem lock. The content check narrows the unprotected
> window to the few syscalls between reading a destination and creating its replacement; a writer inside
> *that* window is neither prevented nor detected. Closing it would need an exclusive lock or filesystem
> compare-and-swap, and this server does not pretend to have one.

#### The write window

**journal → apply → receipt.** This window is **not MCP's** — it is the one governed write path in the
product (`internal/review/manager/run/writepath.go`), and `aimesh review run --apply` and an ACP
`apply` prompt open exactly the same one, with the same artifacts, the same content pins and the same
cancel/commit lock. It is documented here because MCP is where a *model* asks for a write, but nothing
below is a property of this surface. (A structural test asserts there is exactly one commit call site, so
a second write path cannot appear beside a surface.)

1. Every intended hunk is computed and written to `remediation/journal.json` — **fsynced** — **before the
   first edit is applied**, and emitted as a log notification. A journal that cannot be made durable is a
   **halt**: the contract is "journal before write", so a full or read-only disk must make the *write*
   unreachable rather than make the *journal* optional. Each hunk records the digest of its replacement text
   (`replacementSha256`) alongside the byte count, and the journal carries an `intentSha256` over the whole
   ordered set — a byte count identifies no replacement, since every string of that length shares it.
2. Edits are applied to an **isolated copy**, and a finding is **all-applied or none-applied**: its hunks are
   staged, so a finding whose second hunk fails has its first hunk rolled back out of the copy rather than
   shipped by a commit while the receipt says "not applied". Only `apply` mode commits, and only through the
   same `scope.Resolver` guard and write denylist every other reviewmesh write passes.
3. The **receipt** is written to `remediation/receipt.json` — durably — on **every** path: success, halt,
   cancellation, nothing-to-do. Its `applied[]`, `files[]` and `committed` are derived **only from a commit
   that actually succeeded**; a commit that failed rolls back and is reported as `notApplied`. A receipt that
   cannot be persisted is a **terminal failure** of the run, not a logged inconvenience.

Cancellation is honored **only at the window's boundaries** (once the journal is durable and before the
first edit, and at the commit gate), and the commit gate is the cutoff: a cancellation that arrives while
hunks are being staged in the copy is honored there, and nothing reaches the live tree. The commit gate is
decided **once under a lock**: "cancelled" and "entered the commit" are mutually
exclusive answers. A cancelled call never commits; a call whose commit had already begun completes it and
does **not** report itself cancelled, because a receipt saying "cancelled" over a repository that changed is
the one outcome worse than either.

On `2026-07-28` over stdio the server **MUST NOT** send any further message — response, log, or progress —
for a cancelled request. On `2025-06-18` the server **SHOULD NOT** send a response, and a client is told to
ignore one that arrives anyway. In neither case may a cancelled call's outcome be delivered on the cancelled
request; it is reachable only by lookup. On the legacy era (`2025-06-18` and older) the receipt is
therefore *also* emitted as a `notifications/message`, which those revisions permit; on `2026-07-28` there
is no such channel, because that era emits no log notifications. So **"what did it actually write" is
always answerable** — from the response when there is one, the legacy-era notification, or the run record,
which is the one channel that exists on every era.

The receipt carries `{status, reasonCode?, baseHashesVerified, intended[], intentSha256, applied[],
notApplied[], files[], patchArtifact, patchSha256, commitAttempted, committed}`. Every `intended[]`,
`applied[]` and `notApplied[]` row carries the finding's host-computed `fingerprint`, the stable key that
joins it to the reported findings (finding ids are renumbered after the write window). On a halt, every
accepted finding that was not written appears in `notApplied[]` with the halt's reason (for example
`stale_decision_set`). `commitAttempted` is true once the commit-attempt marker was written, and
distinguishes the two ways `committed: false` happens — nothing was tried, or something was tried and rolled
back. The receipt is persisted before the after-edit verification pass, whose record follows in
`verification.json`; when the server was launched with `--verify-cmd`, the `review_remediate` result
carries that record as `verification`, with host paths in `commands`, `command`, `output` and `unstartable` replaced by `<path>`. `baseHashesVerified` starts at 0 and counts only comparisons against the **live tree** that
succeeded — a stored decision set's pins before the window opens, a patch's changed files before it is
published, or the destinations a commit replaced; a refusal leaves it at the count reached before the
refusing check, so it never reports a check that did not pass. `patchArtifact` is a **reference plus a
hash** to this window's patch in the run record (`patches/changes.patch` for a run's first write window,
`patches/cycle-<n>/changes.patch` for a later window of a converging apply; undoing the run means
reversing every window's patch, latest first) — the content is never inlined and never truncated, because
a syntactically valid truncated patch is worse than a link: it reads as complete.

Each `notApplied[]` row carries a `reason`. Besides `protected_path` and `stale_decision_set`, the codes
for a finding that produced no write are:

| `reason` | Meaning |
|---|---|
| `target_not_shown_or_excluded` | the target file is empty, excluded, or was never shown to a reviewer |
| `target_absent_from_copy` | the target is not in this window's isolated copy, so there is no base to edit |
| `remediation_declined` | the remediator model answered and declined to fix the finding (`noEdit`, or no edits); nothing is written for it — no fix and no review marker — and it is not counted as applied |
| `no_edit_proposed` | the remediator produced no usable answer (none configured or the fake host, an unreadable target, a failed remediation copy, a failed or non-zero call, or a reply unparseable after the retry) and the deterministic engine could not propose a review marker either |
| `edit_failed` | a hunk did not apply, so the whole finding was rolled back |
| `anchor_disturbed_by_earlier_edit` | an earlier finding's edit in the same window replaced text this finding's anchor overlaps, or changed how often the anchor occurs; nothing of the finding was staged |
| `edit_no_change` | every hunk applied but the file's bytes are unchanged; not counted as applied, and nothing reaches the diff or the commit |

**If the process dies mid-commit.** A crash between the commit and the receipt leaves the tree written and no
receipt, and no lock-free design can prevent that. The run directory is made **reconcilable** instead:
`remediation/journal.json` says what was intended (with its intent digest) and
`remediation/commit-attempt.json` — fsynced *before* the first live write — says a commit was entered. A run
directory holding an attempt and no receipt is the signature of an interrupted write window, not an
ambiguity.

#### Partial refusal: a protected-path target does not discard the run

**Nothing is ever written to a denylisted path.** The `internal/scope` write denylist has three families:
secrets (`.env*`, credential directories, key material), `.git/` and `.aimesh/` are absolute, and agent and
IDE client configuration is waived only at or under a path the operator named with `--allow-protected-path`
at launch — no call parameter can waive it. The question is what
happens to *the other findings* when a target is denied.

Halting the whole remediation would discard every other accepted finding with it, and because the refusal
happens at *authorization* time, a caller who did not already know which finding was protected would pay
for a run to discover it — inviting hand-edits to the patch that abandon containment, rollback and the
receipt in one step.

So a protected-path target is a **recorded refusal**: the finding is marked not-applied with
`applyRefusalReason: "protected_path"`, the remaining findings are applied, and the refusal is surfaced as a
first-class fact. That last clause is load-bearing: a *silent* skip would let a run report success — so this
refusal is not silent anywhere:

```jsonc
{
  "isError": true,                    // the coarse "not clean" signal
  "content": [{"type": "text", "text": "REFUSED: 1 finding(s) target a PROTECTED PATH … "}],
  "structuredContent": {
    "runId": "20260728T…",
    "state": "complete",              // the write DID commit — see below
    "outcome": "partial_refusal",
    "counts":   { "applied": 7, "refused": 1 },
    "refusals": [ { "fingerprint": "sha1:…", "file": ".env", "reason": "protected_path" } ],
    "receipt":  { "status": "complete", "committed": true,
                  "notApplied": [ { "findingId": "…", "file": ".env", "state": "reported_valid",
                                    "reason": "protected_path" } ] }
  }
}
```

- **`isError: true` on a `state: "complete"` result.** The two do not move together here, and that is the
  design. The commit succeeded, so `state` is honestly `complete`; three run-status vocabularies already
  exist in this tree and adding a fifth value to one of them would make every consumer's exhaustive switch
  wrong. `halted` would be unambiguous about "not clean" and false about the facts. So the not-clean signal
  goes where a consumer reads it without parsing anything — `isError`. It over-signals on purpose: a caller
  that looks and finds `applied: 7` has lost nothing, whereas a caller that believes eight findings were
  written when seven were has lost the thing this mechanism protects.
- **`outcome`** is `"applied" | "partial_refusal" | "nothing_applied"`, present on every write-producing
  result and absent elsewhere. A consumer that ignores it is less informed but never *wrong*, because the
  coarse signal is keyed on `counts.refused`, not on this field.
- **`refusals[]` is keyed on the host-computed fingerprint**, never the model-authored `findingId`. A model
  that could relabel findings could otherwise steer which one a caller's follow-up selection names — and the
  id is renumbered after the write window anyway.
- **`review_run_status` repeats `outcome` and `refusedCount`.** A poller that never fetches `review_run_result` sees only
  `state: "complete"`, so the two distinguishing facts are lifted into the status payload. `review_run_result`
  replays the full payload, `isError` included: the call that pays for a write is often not the call that
  collects it.
- **The `content` block leads with the refusal**, before the applied summary. Some clients show the model
  nothing else, and a refusal buried under seven successes is a refusal nobody reads.
- **It is not retryable.** Re-issuing `review_remediate {fromRun: X}` on the same server process attaches to
  the existing reservation and returns the *original* result — `isError: true`, `outcome: "partial_refusal"`
  and the refusals included. The refused finding would be refused identically;
  edit those paths by hand if they need changing.

The same outcome, in each surface's own vocabulary: CLI **exit 7** with reason
`apply_refused_protected_path` and **no halt record** (see
[architecture.md](architecture.md#exit-7-without-a-halt-the-protected-path-refusal)); ACP
`stopReason: "refusal"` with the numbers in `_meta.reviewmesh` (see [acp.md](acp.md)). One rule, three
spellings — the behavior itself is decided once, in the single governed write path, so the surfaces cannot
diverge.

#### Idempotency, in two independent forms

| Guard | Covers |
|---|---|
| `idempotencyKey` | an explicit retry. The key is bound to the tool and the run-forming arguments it was first sent with: reusing it on another tool or with different arguments is `-32602` invalid params, never another call's result |
| the source run | a retry that forgot the key, or invented a new one — a `fromRun` whose apply committed returns the **original receipt**; see the table under [`select`](#select--selective-apply-keyed-on-the-fingerprint) for every case |

Both return the original result — its `isError` and `outcome` included — without a second application,
for as long as the same server process holds the first remediation in its registry. On a write primitive
this is not a convenience: a second application is an unrequested write.

**Both guards are in memory; across a restart only a staleness check remains.** A replay that reaches a
server which no longer holds the reservation is resolved from disk and checked against the stored base-hash
pins. Normally the first apply changed the files those pins cover, so the replay **halts** with
`reasonCode: "stale_decision_set"` and writes nothing. The pins prove only that the files no longer match
the reviewed bytes; they do not record that the set was applied. If the touched files were restored to the
reviewed bytes — the first apply reversed with its undo patch, for example — the replay passes the check
and applies the set again. See [One form: `fromRun`](#one-form-fromrun).

Both are decided by **one atomic reservation** taken before any write window opens, keyed by the idempotency
key *and* by the source run. Checking "has this already been applied?" and then admitting a run are two acts,
and two calls arriving together can both pass the check before either admits. The reservation collapses them:
the first caller opens the window, every later caller **attaches to the winner** and receives the winner's
receipt rather than starting a second write.

### Honest limits

The double opt-in and the annotations are **hints that coordinate with the host's permission layer**. They
are *not* an authorization boundary against a confused or hostile client model, and `allowWrite` is supplied
by that model rather than by a human (see the note under Gate 2). What holds regardless:

- **the launch grant** — without `--allow-writes` no call can reach `output: "apply"`;
- **scope confinement** — a path outside what the call declared, or outside the `--root` ceiling, is refused
  before any spend;
- **the write denylist**, enforced at the write layer, inside a declared path or not — `.env*`, credential
  directories and key-material patterns, `.git/**` and `.aimesh/**` are never writable on any launch; agent
  and IDE config and MCP client config are writable only at or under a path the operator named with
  `--allow-protected-path` at launch, which no call can grant;
- **the write-path rule** — every applied hunk must trace to evidence in the workspace copy, so a finding
  supported by authority text alone is reportable and never applyable;
- **the shown-files gate, per hunk** — the host only edits files a reviewer was actually shown, a `fromRun`
  remediation inherits that set from the run that produced the decisions rather than re-deriving it, and each
  individual hunk must target its own finding's base-hashed file;
- **identity binding** — the reviewed root by device+inode, the decisions to their findings by ID;
- **`fromRun`'s inspectable decision set** — the accepted findings exist as an artifact before the write.

See [security.md](security.md#5-remediation-over-mcp-and-acp-what-the-write-grant-does-and-does-not-protect).

### Worked example — report, then apply

```jsonc
// 1. review — writes nothing
{ "name": "review_report", "arguments": {
    "workspace": "/path/to/project",
    "panel": { "reviewers": [ {"adapter": "claude-code", "model": "opus"},
                              {"adapter": "codex-cli", "model": "gpt-5", "effort": "high"} ],
               "author_remediator": {"adapter": "claude-code", "model": "opus"} },
    "authority": [ {"name": "spec.md", "path": "/path/to/project/docs/spec.md", "expectedHash": "sha256:…"} ],
    "idempotencyKey": "review-2026-07-28" } }
// ← { runId: "20260728T140311-0421-9f3c…", state: "complete", counts: {accepted: 3, quarantined: 1}, … }

// 2a. on any server: get the diff and apply it with your own tools
{ "name": "review_remediate", "arguments": {
    "fromRun": "20260728T140311-0421-9f3c…", "workspace": "/path/to/project", "output": "patch" } }
// ← resource_link aimesh://run/20260728T141502-0187-4a1b…/patch; receipt: { patchSha256: "sha256:…", committed: false }

// 2b. on a server launched with --allow-writes: let aimesh apply it
{ "name": "review_remediate", "arguments": {
    "fromRun": "20260728T140311-0421-9f3c…", "workspace": "/path/to/project", "output": "apply", "allowWrite": true } }
// ← receipt: { intended: […], applied: […], files: ["…"], committed: true, patchSha256: "sha256:…" }
```

`review_doctor`'s `writes` says which of 2a and 2b this server supports.

## Known gaps

Stated here rather than left for a reader to discover. Each is a real difference between what a reader
might assume and what a client will observe.

| Gap | What is true |
|---|---|
| The `2026-07-28` conformance client is our own | The legacy transcript is walked by the official Go SDK client; the modern one is not, because adopting an SDK release that speaks `2026-07-28` would replace the legacy client too and void the byte-identical legacy transcript. See [Conformance](#conformance). The upgrade is owed at legacy removal. |
| `2025-11-25` is not implemented | The version set skips it. It is a legacy-era revision published between the two we do implement; a client that only speaks it falls back through `initialize` and is refused with our supported list, which is the diagnostic that revision's clients can act on. |
| The probe answers a legacy-latched process | `server/discover` is deliberately era-neutral and never latches, so a process that has already answered `initialize` still returns a `DiscoverResult` — and then refuses the modern request that follows, with the `-32600` teaching refusal. **Fixing it would make the probe latch, which is the trap the era-neutral rule declines**: a probe that latched would let a mis-probing client lock a process into an era it cannot use. On stdio a process serves one client, so this needs a client that both handshakes and then switches eras mid-process. |
| `resources/read` emits `-32002` on the modern era | A **declared deviation**, recorded rather than hidden. `2026-07-28` says implementations of that revision "**MUST NOT** emit these codes: `-32002`" and names `-32602` as the replacement; `RunStore.ReadResource` is era-blind and returns `-32002` for an unpublished URI or a stale content digest on both eras. The message and `data.reasonCode` name the case, so a client is not misled about *what* happened — but the code is wrong for the era. Renumbering it is a wire-visible change to a live path and is deliberately not bundled into the legacy-sunset deletion, which touches a *different* `-32002` (the pre-initialization refusal). See [Error model](#error-model). |
| Run correlation is trace context only — there is no spend accounting | A modern request's `_meta.traceparent` / `tracestate` / `baggage` are carried verbatim into the run record (`run-state.json` `trace` for reviewmesh, `manifest.json` `trace` for exploremesh), which makes a run externally correlatable with whatever traced the caller. It does **not** make the run metered: neither app keeps a normalized whole-run token or cost total (the one exception is `remediationTeam.spend`, which covers only the remediation team's calls and only reported figures), and the record says so in its own `trace.measures: "correlation_only"` field rather than leaving a reader to assume. Raw per-call usage can still appear in the audit — a hosted-API adapter such as `openrouter` writes the token counts and cost the service reported to that call's `stderr.txt` — but nothing else sums it. Every spend figure in this repo's evaluation documents is an estimate and says so. The values are never validated — the W3C-format MUST binds the sender, and the spec forbids implementations from assuming anything about a reserved `_meta` key's value — so a malformed `traceparent` is recorded as it arrived rather than refused. |
| `resources/*` paging and change notifications | `resources/list` returns the whole set in one page with no cursor, `resources/templates/list` is declared-and-empty, and neither `subscribe` nor `listChanged` is offered (both are declared `false`). A client learns that a finished run published something by re-listing. The set is small by construction — a handful of artifacts per retained run — but this is a real difference from `tools/list`, which does honor a cursor. |
| Resource retention follows the run registry | A run's resources are dropped when the run is evicted (bounded by count and TTL, in memory), so a `resource_link` handed out earlier stops resolving at the same moment `review_run_result` stops answering. That is deliberate — a link the server can no longer explain is worse than no link — but it means a patch must be fetched within the retention window. |
| A patch over 4 MiB cannot be delivered | `resources/read` refuses any artifact over 4 MiB, and the patch has no other MCP channel, so a very large patch-mode remediation returns a receipt whose `patchResource` cannot be read. The patch exists only in the run directory on the server's machine. See [Fetching what a run produced](#fetching-what-a-run-produced-resources). |
| Surface-parity gaps | A from-run apply is not on the CLI. See [Surface parity](#surface-parity). |
| Send-time schema validation is opt-in | `--strict-schema` / `AIMESH_MCP_STRICT_SCHEMA=1` is **off by default**, because it costs a schema walk per call. With it off, a payload that matched no branch would fail the build rather than the call — still the right trade for a hot path, but still not a runtime guarantee unless the operator asks for one. |
| Windows | Every MCP path rule inherits the platform matrix in [security.md](security.md#7-platform-matrix--where-each-guarantee-actually-holds). The degenerate-root rule's Windows branch and the `%VAR%` path-expansion grammar are tested by substitution on any platform; separator handling in the per-call scope has run on a real NTFS volume only in a one-off run of the suite, not in CI. |
| JSON-RPC batches are refused on every negotiated version | `2025-03-26` allowed a client to send a JSON array of requests; `2025-06-18` removed it. This server refuses an array as one invalid request whatever version the session negotiated, so a client that latched `2025-03-26` and sends a batch is refused by a server that accepted that revision. Send each request on its own. See [Wire tolerance](#wire-tolerance). |
| `waitSeconds` schema `default` | Declared as a literal `25`; it does not track an operator's `--wait-seconds`. The *effective* default is the flag's value. |
| Run-level call budget | Only the wall-clock bound (`--turn-timeout`) exists. There is no "maximum total provider calls per run" — spend is bounded by panel size, the round and cycle caps, and the per-call and turn time limits. `maxParallel` changes wall clock only, never cost. |
| Registry durability, and what it costs `taskId` | In-memory only; runs do not survive the transport closing or the process restarting. See [Run registry](#run-registry). This is also the honest limit on the tasks extension: the extension requires that a server not return a `CreateTaskResult` until the task is durably created, and ours is durable **for the life of the process** and no longer. A `taskId` presented to a restarted server yields `-32602` (unknown task), not a silently-empty one — which is the right refusal, but it is a refusal, and a host that persists task handles across its own restarts will meet it. The durable record of a run is the run directory on disk, not the registry. |
| The `fromRun` **source-run guard** is in memory, so a second apply reports differently after a restart | `review_remediate {fromRun}` itself survives: the handle is resolved from the source run's own `decisions/decision-set.json` when the registry no longer holds it, so an evicted or pre-restart run applies exactly as it does on ACP. What does **not** survive is the guard that answers a *replay* with the original result. Across a restart the second call normally meets the durable base-hash pins instead, as a `stale_decision_set` halt with nothing written — a different report, and a client must branch on both. The pins are a staleness check, not a record of application: if the touched files were restored to the reviewed bytes (the first apply reversed with its undo patch, say), the replay passes them and the set is applied again. There is deliberately no on-disk "already applied" marker: a durable record on a write path is where a wrong record becomes a false success. See [One form: `fromRun`](#one-form-fromrun). |
| `-32021` for `tasks/*` without the extension, where the extension says `-32003` | A **declared deviation with a MUST on each side**, not an oversight. The tasks extension says servers "**MUST** return this error [`-32003`] for non-declaring clients issuing `tasks/get`, `tasks/update`, and `tasks/cancel` requests." The core base protocol says a server "**MUST** return a `MissingRequiredClientCapabilityError` (`-32021`) whose `data.requiredCapabilities` lists the missing capabilities" when a request needs an undeclared capability — and separately that, of the `-32000..-32019` range `-32003` belongs to, "receivers **MUST NOT** assume any specific meaning for these codes", which makes `-32003` semantically inert to a conforming client. We emit `-32021` with `data.requiredCapabilities`. This is our declared behavior, asserted as such at the test site, and it is not a conformance claim about the extension. |

## Surface parity

> For both apps, there is parity between ACP, MCP and CLI when performing reviews or explorations.

That is the rule ([AGENTS.md](../AGENTS.md), ground rule 4). The tables below record the current state
against it, and the rows marked **gap** are capabilities that are not yet expressible on every surface.

**reviewmesh:**

| Capability | CLI | ACP | MCP |
|---|---|---|---|
| Configuration source | saved configuration (`~/.aimesh`, project `.aimesh/`): profiles, catalog, adapter paths, policy | launch arguments only (`--adapter`, `--allow-writes`, `--root`) | launch arguments only (`--adapter`, `--allow-writes`, `--root`) |
| Adapters available | configured adapters | adapters named with `--adapter` / `AIMESH_ADAPTERS` | adapters named with `--adapter` / `AIMESH_ADAPTERS` |
| Panel | `--profile`, or `--reviewer` ×N | `_meta.reviewmesh.panel {reviewers[], author_remediator, cross_check?, verifier?, remediation_worker?}` (required) | `panel {reviewers[], author_remediator, cross_check?, verifier?, remediation_worker?}` (required) |
| Per-role lanes | `--set role.adapter=`/`role.model=` | `panel.{author_remediator, cross_check, verifier, remediation_worker}` | `panel.{author_remediator, cross_check, verifier, remediation_worker}` |
| Model identifiers | catalog keys or model arguments | passed verbatim to the adapter | passed verbatim to the adapter |
| Readiness before spend (run-bound: one bounded call per distinct adapter/model the run's panel names, before dispatch) | `run --verify-readiness` | `_meta.reviewmesh.verifyReadiness` | `verifyReadiness` |
| Parallelism bound | `run --max-parallel` | `_meta.reviewmesh.maxParallel` | `maxParallel` |
| Price it without running it | `run --dry-run` (with any mode) | `_meta.reviewmesh.dryRun` on a `report` or `patch` turn (refused on a `fromRun` turn, which every `apply` turn is) | `review_report` `dryRun` |
| Host self-review pass (report-only: refused before any spend when patch or apply is requested) | `run --include-host-review` | `_meta.reviewmesh.includeHostReview` on a `report` turn | `review_report` `includeHostReview` (refused on `review_remediate`) |
| File-level scope | `--path`, `--changed-since`, `--changed-vs` | `_meta.reviewmesh.{paths, changedSince, changedVs}` (workspace-relative paths; refused on a `fromRun` turn) | `review_report` `paths`, `changedSince`, `changedVs` (workspace-relative paths; refused on `review_remediate`) |
| Authority documents | `--authority`, `--authority-hash`, `--authority-manifest` | `_meta.reviewmesh.authority[]` | `authority[]` |
| Workspace include/exclude overrides (same validation and reason codes; a from-run write reuses the source run's overrides and refuses a different value with `workspace_overrides_conflict`) | `workspace` config section, `--set workspace.include=`/`workspace.exclude=` | `_meta.reviewmesh.workspaceOverrides {include[], exclude[]}` on any turn | `workspaceOverrides {include[], exclude[]}` on `review_report` and `review_remediate` |
| Output mode | `--report`/`--patch`/`--apply` | `mode` (apply needs `--allow-writes` and a writable host) | `review_report` (report) / `review_remediate` `output` (apply needs `--allow-writes`) |
| Apply the set you inspected (from-run write) | **gap** — no from-run form. `--apply` runs a fresh full cycle and applies *that* run's adjudication (`--select` narrows it); the decision set of an earlier report run cannot be applied from the CLI | `session/prompt {mode: "apply", fromRun, select}` — reads the source run's **on-disk** decision set | `review_remediate {fromRun, workspace, select}` — the in-memory registry entry, falling back to the same **on-disk** decision set when it is gone |
| Selective apply | `--select` ×N (narrows the run's own adjudication) | `select[]` (narrows the **stored** set on a `fromRun` turn; the turn's own adjudication otherwise) | `select[]` (narrows the **stored** set) |
| Workspace | positional path (the human typed it — that *is* the consent) | absolute `workspace` / session `cwd` / `inlineWorkspace`, plus `_meta.reviewmesh.roots[]`, inside the `--root` ceiling | absolute `workspace` / `inlineWorkspace`, plus `roots[]`, inside the `--root` ceiling |
| Turn budget | *(a foreground process the user can interrupt)* | `--turn-timeout` | `--turn-timeout` |
| Per-call time limit (default 10m, at most 2h; out of range is refused) | `run --call-timeout <dur>` | `_meta.reviewmesh.callTimeoutSeconds` on any turn, `fromRun` included (may not exceed `--turn-timeout`) | `callTimeoutSeconds` on `review_report` and `review_remediate` (may not exceed `--turn-timeout`) |
| Machine projection | `review --json` | the prompt response `_meta.reviewmesh` | `structuredContent` |

The **write authority** differs by surface on purpose: the CLI surfaces read `surfaces.defaultModeBySurface`
from saved configuration (`cli: apply`, `ci: report`; `--ci` with a write mode is a usage error), while ACP
and MCP write only when launched with `--allow-writes` — and always supply the diff.

**exploremesh:**

| Capability | CLI | ACP | MCP |
|---|---|---|---|
| Mode + mode params | `--mode` (absent: the profile's `defaultMode`, else `map`), `--artifact`, `--options`/`--criterion`, `--target`/`--unit`/`--horizon` | `_meta.exploremesh.{mode,artifact,options,compareCriteria,target,unit,horizon}` (absent or blank `mode`: `map`) | `explore` (`mode` is **required**, with its mode-specific params) |
| Configuration source | saved configuration: profiles, adapter locations, ACP instances | launch arguments only (`--adapter`) | launch arguments only (`--adapter`) |
| Panel | `--profile` + `--count`, or `--explorer` ×N + `--collator` | `_meta.exploremesh.panel {explorers[], collator}` (required) | `panel {explorers[], collator}` (required) |
| Readiness before spend (run-bound: one bounded call per distinct adapter/model/effort the run's panel names, before dispatch) | `run --verify-readiness` | `_meta.exploremesh.verifyReadiness` | `verifyReadiness` |
| Prior context | `--prior-context` | `_meta.exploremesh.priorContext` | `priorContext` |
| Parallelism bound | `--max-parallel` | `_meta.exploremesh.maxParallel` | `maxParallel` |
| Per-call time limit (default 10m, at most 2h; out of range is refused) | `--call-timeout <dur>` | `_meta.exploremesh.callTimeoutSeconds` (may not exceed `--turn-timeout`) | `callTimeoutSeconds` (may not exceed `--turn-timeout`) |
| Price it without running it | `--dry-run` | `_meta.exploremesh.dryRun` → `status: "planned"` + `shape` | `dryRun` → `dryRun: true` + `shape` |
| Run capture | `--dump-run` | `_meta.exploremesh.dumpRun` | on by default (`--no-capture` to disable) |

Only three kinds of per-surface difference are allowed, and all are explicit:

1. **Transport mechanics** — encodings (flags vs `_meta` vs tool params), the job shape and `waitSeconds`
   (MCP only), framing, and error carriers (exit codes / JSON-RPC `-32xxx` / `isError`). The same taxonomy
   payload rides all of them.
2. **Configuration source** — the CLI reads saved configuration; ACP and MCP read only their launch
   arguments, so a panel is always composed per call and model identifiers are passed through verbatim.
3. **Write authority** — the CLI's config-visible ceilings versus the agent surfaces' `--allow-writes`
   launch grant. exploremesh has no write surface at all, so this reduces to nothing there.

The **per-invocation vs launch** split for grants such as `--verify-cmd` is not a further kind of
difference; it is the first one applied consistently. `--verify-cmd` decides what this server EXECUTES. On the CLI the person typing the flag is the operator, so the consent arrives with the
request. On ACP and MCP the caller is a peer process or a model, so the consent has to **precede** the
request — otherwise the party the grant protects against is the party issuing it. Same capability, same
fail-closed semantics, different point in time at which a human agreed to it.

Configuration introspection (`review_list`/`review_doctor`) is CLI/MCP-only by nature: ACP is a host-driven agent
protocol for running a turn, not a configuration surface. The invariant governs **run execution**.

## Worked example — a progress-tracked compare

```jsonc
// → tools/call
{ "name": "explore",
  "_meta": { "progressToken": "t1" },
  "arguments": {
    "mode": "compare",
    "purpose": "choose a datastore for the ingest service",
    "criteria": ["operable by a 3-person team", "no per-row licensing"],
    "options": ["Postgres", "ClickHouse", "SQLite"],
    "comparisonAxes": [
      {"name": "write throughput", "direction": "higher_is_better", "weight": 2},
      {"name": "operational burden", "direction": "lower_is_better", "weight": 1},
      {"name": "runs on one box", "role": "filter"}
    ],
    "panel": {"explorers": [{"adapter": "claude-code", "model": "sonnet"},
                            {"adapter": "codex-cli", "model": "gpt-5"}],
              "collator": {"adapter": "claude-code", "model": "opus"}},
    "waitSeconds": 25,
    "idempotencyKey": "datastore-compare-2026-07-28"
  } }

// ← notifications/progress ×N (token "t1", monotonic)
// ← result (inline if it finished inside 25s, else {runId, state:"running"})
```

If it came back `running`, poll `explore_run_status` with the `runId`, then `explore_run_result`. If a *request* was lost
(a client-side timeout, a retry), re-issuing the **same** `idempotencyKey` returns that run rather than
starting a second one. If the *connection* drops the server exits and the run is cancelled with it — the
idempotency key then names nothing, and the surviving evidence is the run directory on disk.
