# exploremesh

**Multi-model exploration and research.**

`exploremesh` answers an open question by putting it to **N independent explorers** — different models, or the same model at different reasoning depths — that respond blind and in parallel, then has a single **collator** turn their answers into a structured result. The point is not a vote; it is to surface where independent models agree, where they diverge, and what remains uncertain — without silently trusting a model that can't prove its identity, and without letting a model assert a number the **host** should compute.

What "structured result" means depends on the **mode** (`--mode`): a synthesis with a disagreement register, a composed best answer, a canonicalized catalog, a severity-triaged challenge register, a host-tallied shortlist, a comparison matrix with a Pareto frontier, or a pooled numeric forecast.

exploremesh is one of the two applications in the [aimesh](../README.md) monorepo. Its exploration domain lives in `internal/explore`; it invokes models through the [modelcall](https://github.com/Tim-Butterfield/modelcall/blob/main/README.md) library (adapters and model-identity judgement) and shares aimesh's own internal substrate (configuration, doctor, the ACP and MCP transports, the halt taxonomy). It has **no workspace, no patch/apply** — exploration never edits a file you own.

**What it does write.** Exactly two things, both governed and both stated up front rather than discovered later:

- **run artifacts** — the record `--dump-run` (CLI), `dumpRun` (ACP) and `aimesh explore mcp` (on by default) write under `$EXPLOREMESH_ARTIFACT_DIR`. Its default is the **project-local `.aimesh/explore/runs/`** state directory when one exists (what `aimesh init` creates, already VCS-excluded inside a repository), and otherwise a subdirectory of the **OS temp directory** — never a new directory inside your checkout.
- **the evidence export** — `aimesh explore export --sqlite <path>`, and only when you ask for it by naming the path. It is the one place exploremesh writes where you point it, so it is governed like every other write path in the repo: the destination goes through the `internal/scope` resolver, the **non-overridable denylist** (`~/.aimesh/**`, `.git/**`, `.env*`, key material, IDE/agent client config) refuses protected paths regardless of any flag, an existing destination needs `--force`, a directory/symlink/device destination is refused rather than followed, and the database is published by an **atomic rename** so an interrupted export cannot leave a truncated file where a valid one was. See [Evidence export](#evidence-export).

Code: `internal/explore` in the module `github.com/Tim-Butterfield/aimesh`.

## The model

- **explorer** — one `(adapter, model, effort)` triple, unique by the full triple. Two explorers may share a model at different efforts (Opus-high vs Opus-low are genuinely different response distributions). **Minimum 2.**
- **collator** — exactly one `(adapter, model, effort)`. It performs the terminal collation after the fan-out. It may reuse an explorer's model (a different function, a different prompt).
- **task** (`raw_task`) — the per-run input: `{ purpose, criteria[], priorContext?, mode?, artifact?, … }`. `priorContext` lets exploration *N+1* consume the result of exploration *N*. A purpose and at least one non-blank criterion are required; each mode declares any extra input it needs (`--artifact` for `challenge`, `--options`/`--criterion` for `compare`, `--target`/`--unit`/`--horizon` for `forecast`) and every surface rejects a missing one **before any spend**. Every surface also refuses a mode-specific input sent to a mode that does not use it (`--artifact` on any mode but `challenge`, `--options` outside `compare`, …) and a blank `--options` entry, rather than ignoring them. `--artifact` takes a regular file or `-` for stdin; a FIFO or device is refused.
- **profile** — a named, ordered explorer set + a collator + an optional default mode (see [Profiles](#profiles)). The slice order is **preference order**: what `--count N` selects the top-N from.
- **mode** — the app-owned, versioned contract for how one exploration runs (see [Modes](#modes)).

**The core invariant:** every explorer in a round receives a **byte-identical payload** (`{ finalPrompt, expandedSchema }`) — serialized canonically, SHA-256'd, and audited, so "identical" is verifiable rather than aspirational. The only variable across explorers is `(adapter, model, effort)`. Different models processing the *same* payload differently is the entire signal. Every mode registered today is **formulation-free**: the app owns both the explorer prompt and the explorer response schema, so the collator cannot dilute the task or contradict its own schema in round 1.

**Identity policy.** Every seat's call is judged by [modelcall](https://github.com/Tim-Butterfield/modelcall/blob/main/README.md#identity) under aimesh's seat policy, and its status is recorded — `verified`, `observed`, `ambiguous`, `accepted`, `reported`, `self_reported` or `unknown`. One outcome stops the run: a **proven mismatch**, where proving evidence (tier `envelope`) shows a model that violates the seat's request served the call. That halts the run with a model fault (halt class `model`, exit 5) on any governed role — an explorer, the collator, a canonicalizer or the identity pre-flight — and a mismatched explorer is never silently dropped instead. Every weaker status is a recorded caveat and changes nothing: such an explorer is a full member of the primary panel, its alias is citable, and it counts in both denominators; the same goes for the collator and the canonicalizers. Otherwise what stops a run is a lack of usable work: fewer than two responding explorers, unparseable output, a role that cannot be invoked. See [model-identity.md](model-identity.md).

## Modes

`--mode <name>` selects the exploration contract. Omitted, it falls back to the resolved profile's `defaultMode`, then to `map`. An unknown mode is a usage error listing the known ones.

Two families, and the difference is load-bearing:

- **Emergent-space** modes (`map`, `synthesize`, `catalog`, `challenge`, `shortlist`, `ai-collab`) — the explorers author the entities (claims, candidates, findings). Grouping those across explorers *is* entity resolution, so it may only happen through the recorded **canonicalization** step: a decoupled canonicalizer model proposes clusters, and the host keeps an **append-only, revision-hashed merge-ledger** under a **surjectivity gate** (every nomination lands in exactly one row; de-dup may cluster, never drop).
- **Fixed-space** modes (`compare`, `forecast`) — the *user* declares the option set / estimation target before any explorer speaks. There is nothing to resolve, so these run **one blind round with no canonicalizer at all**, and the host computes the entire result; the collator contributes narrative only. Their output says so explicitly (`partition revision: NONE — fixed space`).

| Mode | Rounds | Canonicalization | What the run produces |
|---|---|---|---|
| **`map`** (default) | 1 | none | The collate-only synthesis: a summary, evidence-weighted findings, a **disagreement register** (subject → resolution → residual risk), and a weak-response appendix. |
| **`synthesize`** | 1 | none | Each explorer gives its single best *complete* answer; the collator **selects and composes** one, grafting superior elements. Records component provenance + a minority report — never a tally. |
| **`catalog`** | 1 | single canonicalizer, **no** confirmation round | Explorers enumerate broadly; the raw nominations are canonicalized into clusters (single-source members tagged) plus **proposed dimensions**. Observe posture: it organizes, it does not rank. |
| **`challenge`** | 2 | dual canonicalizer + binding confirmation round | Explorers blindly attack a supplied `--artifact`; findings are canonicalized, confirmed, deepened or refuted in a collator-mediated cross-review, and returned as a severity-triaged register whose corroboration is **computed by the host** over the immutable blind round-1 responses. **Requires `--artifact`.** |
| **`shortlist`** | 2 | dual canonicalizer + binding confirmation round | Explorers blindly enumerate candidates; the confirmed universe goes to an explicit **ballot** under decision inputs the host froze and hashed beforehand. The ranking is **tallied by the host** (rule `host-ballot-tally@v2`), never asserted by a model, and rejects are carried with the host's reason. A candidate no ballot placed is never shortlisted, so the shortlist can be shorter than its frozen size. When any candidate mapping is contested the result is a **CONDITIONAL RANKING**: the tally is shown, but no entry is definitively `ranked`. |
| **`ai-collab`** | 2 | dual canonicalizer + binding confirmation round | Each agent shortlists its *own* findings blind, then the agents challenge each other's through the same cross-review. Reuses `challenge`'s schema and collator unchanged; needs no supplied artifact. |
| **`compare`** | 1 | **none** (fixed space) | Every explorer evaluates the *declared* `--options` (at least 2, no duplicates) against the *declared* `--criterion` set (at least one scored **dimension**, alongside any pass/fail **filter** gates) blind; the host computes the consolidated matrix, per-cell agreement, the filter gate and the **Pareto frontier**. A weight on every scored criterion is what licenses a scalar ranking — without weights the result is the trade-off view and says so. |
| **`forecast`** | 1 | **none** (fixed space) | Each explorer returns a machine-readable numeric estimate + interval for the declared `--target`/`--unit`/`--horizon`; the host pools them under a declared, versioned rule and reports dispersion and identified outliers. |

Anything a count or a ranking rides on carries its provenance: both denominators (`k of panel` / `k of respondents`), an honest **WITHHELD** label where quorum or agreement fails (a below-quorum claim reads `N respondent(s), below the frozen quorum (policy <hash>); the definitive label is WITHHELD`) or where the candidate universe is contested (a conditional ranking), the frozen counting-policy hash, and the partition revision hash. Collator prose is quarantined and printed as *model prose carrying no governance value*.

### When a fixed-space narrative fails

Every value in a `compare` or `forecast` result is computed by the host **before** the collator is asked
for its narrative, so a narrative failure does not halt the run. The narrative fails when its prompt
contract cannot be met, the call errors (including the collator's model being unavailable), the call exits
non-zero, or the reply cannot be parsed. The run then completes with:

- the full host-computed result;
- a host note in place of the narrative: `[host note] narrative unavailable: <reason>`;
- a `narrative_unavailable` warn event;
- the field `narrativeUnavailable` (the reason) in the captured `manifest.json`, at the top level of the
  MCP result, in ACP `_meta.exploremesh`, and as a `narrative unavailable: …` line in the CLI output.

Report the result together with `narrativeUnavailable`: the result is complete, and only its explanation
is missing. Two collator failures still halt: a proven identity mismatch, or an identity change from the
model pinned at pre-flight (exit 5). A cancelled run stays a cancellation. A turn that outlasts the
server's `--turn-timeout` is not a cancellation: it halts as a policy halt with reason `turn_timeout`,
and its degraded artifact carries the same `turn_timeout` reason.

## Commands

The purpose may be given as the **positional argument** or as `--purpose`; the two are the same
thing and giving both is refused. Flags may come before or after it:

```bash
aimesh explore run "how should we shard the write path?" --criteria correctness,ops-cost
```

`--criteria` is always required and is never chosen for you — the criteria are what every explorer
is judged against, so a run that let the tool pick them would be marking its own work.

```
aimesh explore run [question] --criteria <a,b,...> [--mode <name>] [--artifact <path|->]
                    [--prior-context <text>] [--profile <name>] [--count <N|all>] [--roster <path>]
                    [--canonicalizer adapter=<n>,model=<m>[,effort=<e>] --canonicalizer ...]
                    [--max-parallel <n>] [--call-timeout <dur>] [--verify-readiness]
                    [--dry-run] [--dump-run] [--debug] [--json]
aimesh explore run --purpose <text> --criteria <a,b,...>
                    --explorer adapter=<n>,model=<m>[,effort=<e>] --explorer ...
                    --collator adapter=<n>,model=<m>[,effort=<e>]
aimesh explore run --mode compare  --options <a,b,c>
                    --criterion name=<n>,direction=higher_is_better|lower_is_better[,role=dimension|filter][,weight=<w>] ...
aimesh explore run --mode forecast --target <what> --unit <unit> --horizon <when> [--conditioning <event>]
aimesh explore export  --sqlite <out.db> --run <run-dir> [--verify] [--json]
aimesh explore list    [--json]
aimesh explore doctor  [--profile <name> | --roster <path>] [--probe] [--probe-deep] [--json]
aimesh explore acp     [--adapter <name>[=<path>] ...] [--framing newline|content-length] [--turn-timeout <dur>]
aimesh explore mcp     [--adapter <name>[=<path>] ...] [--protocol dual|legacy] [--framing newline|content-length]
                    [--wait-seconds <n>] [--turn-timeout <dur>] [--strict-schema] [--no-capture]
aimesh explore setup   --adapter <name> --path <p>  |  --remove-adapter <name>
aimesh explore setup   --acp detect|add|remove [--path <p>] [--name <k>] [--title <t>] [--acp-arg <a> ...]
aimesh explore setup   --profile <name> --explorer adapter=<n>,model=<m>[,effort=<e>] ...
                    --collator adapter=<n>,model=<m>
                    [--canonicalizer ... --canonicalizer ...] [--default-mode <m>]
aimesh explore setup   --delete-profile <name> --yes
aimesh init            (repo if inside one, else plain folder)
aimesh init --require-repo       (require a Git/Mercurial repo; .aimesh is VCS-excluded)
aimesh init --require-folder     (require a non-repo directory)
aimesh --version [--json]
```

| Command | What it does |
|---|---|
| `run` | Runs the mode: blind fan-out over the selected explorers, then the terminal collation. Prints the **selected panel** to stderr before spending anything, and warns when `--count` left configured explorers out. |
| `list` | Reports the configured adapters (name, configured?/path, shell vs ACP, declared identity-evidence capability), the resolved roster, the configured profiles (ordered explorers + collator + default mode), and the available modes. `--json` for a machine-readable projection. |
| `doctor` | Explorer/collator adapter readiness for the **full** configured panel (never a `--count` subset), via the shared doctor checks (`internal/doctor`). An unrecognized adapter is a failing check — it is never silently substituted. `--probe` adds a safe, bounded, no-model readiness probe per required adapter; `--probe-deep` additionally runs one real, bounded model invocation per required adapter, explicitly named canonicalizers included (it spends tokens); `--json` emits the machine-readable projection. |
| `acp` | Runs exploremesh as a local ACP agent over stdio — see [Driving it over ACP](#driving-it-over-acp). |
| `mcp` | Runs exploremesh as a local **MCP server** over stdio, so an MCP agent can drive explorations as tools — see [Driving it over MCP](#driving-it-over-mcp). |
| `setup` | Non-interactive configuration: record an adapter's binary path, detect/add/remove a user-defined ACP instance, and create/default/delete named profiles. |
| `export` | Builds the derived SQLite evidence database from a captured run directory — see [Evidence export](#evidence-export). |
| `aimesh init` (shared; `--require-repo` / `--require-folder`) | Creates the local, VCS-excluded `.aimesh/` state directory (adapter locations, run artifacts). It seeds no config. |
| `--version` | Prints the build version; `--version --json` for the machine-readable form. |

**Selecting the panel.** `--profile <name>` picks a named profile and `--roster <path>` a raw single roster file; the two are **mutually exclusive**, and with neither, the profile `defaultProfile` names is used — **`default`**, unless the file was edited by hand to name another (no command changes it, as in reviewmesh). `--count N` then takes the top N **by preference order** (`all`, or omitted, runs every explorer). An out-of-range or `<2` count is a clear error — the count is **never clamped** (requested = executed).

**Ad-hoc runs.** Two or more `--explorer adapter=…,model=…[,effort=…]` plus a `--collator` build a one-off roster by identifier, bypassing both `--roster` and `--profile` (all three are mutually exclusive). Useful for a throwaway panel without touching persisted config.

**Choosing the canonicalizers.** A dual-canonicalizer mode (`challenge`, `shortlist`, `ai-collab`) runs **two canonicalizers** and holds only the merges both propose, so *which two identities* hold that rule decides which merges hold versus contest — and therefore every corroboration count. `--canonicalizer adapter=…,model=…[,effort=…]` names them: supply **exactly two, or none**. One is refused, because slot `a` defaults to the collator's identity and a single entry does not say which slot it fills; two *identical* identities are refused because the second names nothing the first did not. A profile can carry the same pair (`canonicalizers:` in `profiles.yaml`, or `setup --canonicalizer`), and the flag overrides it. Omitted, the host **derives** them: slot `a` from the collator, slot `b` from the first explorer **in preference order** whose adapter+model differs from the collator's. `catalog` runs a **single** canonicalizer: the first identity of a named pair, or the collator's adapter+model when none is named. `map`, `synthesize`, `compare` and `forecast` run no canonicalizer, so a named pair is not used and adds no calls.

The run records **two** facts about that choice, because they answer different questions and a count cannot be read honestly without both:

- `canonicalizerProvenance: explicit | derived` — who *chose* the identities.
- `canonicalizerIndependence: distinct_models | shared_model` — what the choice *bought*.

`shared_model` means both slots run the same model, reached through two different adapters. It is **allowed and reported, never refused**: a panel is configured deliberately, and a reader who wanted two different models would have named two. Nor are the two proposals identical — sampling makes two calls to one model differ, sometimes materially. What is weaker is that they are drawn from the same priors, so their errors correlate in a way two different models' do not, and a merge held by their agreement is correspondingly weaker evidence. `--dry-run` says so **before** the panel is paid for, which is the only moment changing the pair is still free; after that it rides the manifest and the ACP/MCP echoes.

The one case that still halts is a panel where *every* seat is the collator's own adapter **and** model: there is no distinct second identity to name at all, and the alternative to refusing is inventing one.

**When a derived slot `b` is unavailable.** A derived slot `b` is the host's choice, so when its provider cannot serve it the host makes the next choice in the same order. If slot `b`'s pre-flight or proposal call fails because the provider is *unavailable* — the executor refuses the requested model (`model_unavailable`), or the call exits non-zero with modelcall's `quota_exhausted` signal (a rate limit, usage window, or exhausted credit or payment, such as an HTTP 402 or 429) — the host takes the next explorer **in preference order** whose adapter+model differs from the collator's and from every identity already tried, pre-flights it exactly as it would a canonicalizer named up front, and asks it for proposal `b` instead. A candidate that is also unavailable is passed over and the next is tried, until one answers or the panel runs out; cancellation stops the search between attempts. The blind-round envelopes are kept either way. The rules that do not bend:

- **An explicit pair is never replaced.** Whoever named the two identities chose them; an unavailable one halts the run.
- **Slot `a` is never replaced.**
- **Only unavailability is substituted past.** A proven identity mismatch (at the proposal or at a candidate's pre-flight), a same-identity change, an unparseable proposal or any other failure halts exactly as it would with no candidate left.

Each replacement is recorded as `canonicalizerSubstitutions[]`: `role`, `phase` (`preflight` or `canonicalize`), `original` (the identity that failed), `reason` (`model_unavailable` or `quota_exhausted`), `detail` (the failure message), `passedOver[]` (each candidate also found unavailable, with its own phase and reason) and `substitute` (the identity that took the seat). It is in the `--json` result, the `--dump-run` manifest and the ACP/MCP panel echoes, and the human summary prints one line per substitution. Proposal `b`'s attribution — every ledger row's `agreedBy`, the partition's canonicalizers, the manifest's `canonicalizers` — names the substitute, the identity that actually produced it; the failed call stays in `canonicalizerCalls` marked `replaced`. `canonicalizerIndependence` is judged on the pair that actually proposed. When no candidate remains, the run halts with the last failure's class (exit 4 for `quota_exhausted`, exit 5 for `model_unavailable`) and a message that says no independent fallback was available and lists every identity tried.

**The per-call time limit.** Every single model call of a run — each explorer, the collator, the canonicalizers, the pre-flight — is bounded by one per-call limit, **10 minutes** by default. `--call-timeout <dur>` sets it for the run (a Go duration such as `30m` or `1h`; whole seconds from `1s` to `2h`). Zero, a negative value, a fractional second or anything above two hours is a usage error (exit 2), never clamped. An explorer whose call runs out the limit is dropped, and its drop reason names the limit, the option that raises it, and the explorer's effort — a slow model at a high effort is the usual cause, so the remedies are a longer limit or a lower effort. MCP and ACP take the same limit per call as `callTimeoutSeconds` (see [Driving it over ACP](#driving-it-over-acp) and [mcp.md](mcp.md)), where it may not exceed the server's `--turn-timeout`. The run records the limit it ran under as `callTimeoutSeconds`: in the `--dry-run` shape, in the `--json` result, and in the `--dump-run` manifest.

**Troubleshooting flags.** `--debug` prints a per-adapter-call diagnostic (resolved argv, exit code, identity, captured streams) to stderr. `--dump-run` records the whole run — envelopes, raw outputs, prompts, the declared task, a versioned manifest — under `$EXPLOREMESH_ARTIFACT_DIR` on **both** the success and halt paths, and prints `run: <dir>` to stderr. With that variable unset the default is the project-local `.aimesh/explore/runs/` when a `.aimesh/` state directory exists (run `aimesh init` once — inside a repository it also registers the directory with your VCS exclude file), and otherwise a subdirectory of the OS temp directory. It is deliberately never a relative path inside your repository.

**A halt that still produced a degraded artifact says so.** When a halted run has a degraded artifact
(the partial result the host could still compute), the CLI prints a summary of it to stderr and, with
`--json`, prints the partial result including `degraded` to stdout; the exit code stays the halt's. MCP
returns it in the halt's structured content, with a text note, and ACP carries it in the halt error's
`data.degraded`.

**Checking the agents before the run (`--verify-readiness`).** Before anything is dispatched, it asks
every distinct adapter/model/effort the panel names whether it can do real work: one bounded,
one-token call each, which **spends**. An agent blocked on login, folder trust or an identifier its
license cannot use halts the run before the panel is paid for. With `--dry-run` the calls are priced
and none is made. It is opt-in, and it is the CLI form of MCP's `verifyReadiness` and ACP's
`_meta.exploremesh.verifyReadiness`.

**What a captured run records.** Beside the envelopes, prompts, raw outputs, the declared task and the
manifest (written last), a run directory holds, each only when its stage ran:

- `merge-ledger.jsonl` (and `merge-ledger-provisional.jsonl` on a confirmed run) — the append-only
  merge ledger, one row per line, beside `merge-ledger.json` (and `merge-ledger-provisional.json`), the
  whole ledger as one document so its revision hash chain can be re-derived. A row a host rule decided names the canonicalizer calls that agreed on it in `agreedBy`;
  a row the confirmation rule **split out** carries no `agreedBy`, because that grouping is the host's
  and no canonicalizer proposed it. On a confirmed run the ledger's `agreementRuleVersion` still names
  the dual agreement rule that combined the proposals; the confirmation rule is
  `confirmation.ruleVersion`.
- `canonicalizer-calls.json` — every canonicalizer call in call order (`role`, `identity`, `status`,
  `caveat`, `replaced`, and the path of its raw body), including a call a substitute replaced or that
  failed; the raw bodies are `canonicalizer-calls/call-<i>-<role>.txt`. It is what lets the recorded
  agreement be checked against each proposal.
- `confirmation.json` — the confirmation round: presentation order, challenges, resolutions, the new
  revision, `contested`, `ruleVersion`, `absent` (members that gave no usable reply, whose silence
  counts as no objection), `rejected` (challenges in a usable reply that failed validation, recorded with
  the reason rather than discarding the reply; the valid challenges in the same reply were applied) and
  `identityCaveats` (members whose reply carried identity evidence weaker than verified). A reply with a
  missing or `null` `challenges` array is **not** assent: an empty array states no objection, a missing
  one states nothing, so the reply is an error.
- `halted-round.json` — the replies of a later round that halted, kept for the record and **not
  counted** in any result.
- `panel.json` — the frozen panel with its participation outcome (respondents, quorum policy hash),
  written for every run that froze a panel, including one that halted below quorum; `governance-claims.json`
  carries it only for modes that emit claims.
- `preflight.json` (each governed role's identity verdict and the `evidenceTier` its adapter can
  establish), `identity-caveats.json`, `rounds.json`, `mediations.json` and the later-round prompts.

The manifest is versioned (`schemaVersion`, currently 11). Besides the run's status, fault and panel
summary it records `collatorStatus` and, when one applies, `collatorCaveat`: the identity verdict on the
collator call, written to the run directory so a captured run states it without the live result.

The record of an explorer whose call halted the run on a proven identity mismatch also carries the
judged `identityStatus`, `servedModel` and `identityEvidence`; every other record omits them. A contested partition is never counted as
settled: a claim that rests on it is labelled **WITHHELD** with a sensitivity range instead of a
definitive count. That holds with or without a confirmation round — a dual-canonicalizer run that has
none withholds the claims resting on the merges its two canonicalizers did not both propose. The
sensitivity range spans every contested mapping that touches the value: a mapping whose alternative joins
raises the high bound, one whose alternative separates lowers the low bound, and when both kinds apply the
direction is `mixed` and the alternative value reported is the bound farther from the held value.

For `shortlist`, any contested mapping in the candidate universe could change the option set the ballot
was cast over, so it withholds `ranked` from **every** shortlisted entry: an entry a contested mapping
touches carries `withheld_contested_partition` with its range, and every other entry carries
`withheld_conditional_ranking`. `decision.json` then carries `conditional` (`contestedMappings`,
`contestedCanonicalIds`, `note`), its `rendering` and the human summary print a **CONDITIONAL RANKING**
heading naming each contested mapping in place of "Ranked", the captured `manifest.json` records
`conditionalRanking: true`, and the ACP/MCP result carries `conditionalRanking`.

The shortlist is cut at the frozen size, but only candidates at least one ballot placed (an approval alone does
not place one) can be shortlisted, and an unplaced candidate never creates a tie at the cut. When fewer
candidates were placed than the frozen size, the rendering says `SHORTLIST SHORTER THAN THE CUT`, giving
the placed and frozen counts. When no ballot placed any candidate the shortlist is empty, which is a valid
result, and every candidate appears among the rejects. `decision.json` records the rule as `ruleVersion:
host-ballot-tally@v2`, and the manifest's `decisionRule` repeats it.

`decision.json` also records `participation` — the ballot round's outcome, which is what the ballot
claims' respondents and denominators come from — and its frozen inputs include `optionsHash`, which
commits to the wording of every option (the rendering prints it as `option wording`). A ballot round that cannot
show every frozen candidate within the projection caps halts as a configuration fault (exit 3) before any
ballot is requested, rather than scoring an unseen candidate as unplaced.

### Pricing an exploration before you pay for it (`--dry-run`)

An exploration costs real model calls, and the count grows fast: a dual-canonicalizer mode
(`challenge`, `shortlist`, `ai-collab`) calls every explorer three times over — the blind round, the
binding confirmation round, and the mediated round (the ballot round for `shortlist`) — on top of two
canonicalizer proposals and the pre-flight. The [Modes](#modes) table's **Rounds** column counts the
explorer rounds (blind and mediated or ballot); the confirmation round is a separate stage it does not
count. `--dry-run` resolves everything and spends nothing:

```bash
aimesh explore run --purpose "should we adopt a queue?" --criteria "throughput,ops burden" --dry-run
aimesh explore run --mode challenge --artifact design.md ... --dry-run   # prices the mode you name
```

It runs every free check a real run runs — the task contract, the mode's own task requirement, the
round contract, the terminal-contract count, the collator's registration and the **canonicalizer
derivation** — and then stops. What it prints is the panel, the resolved canonicalizers with their
provenance, every stage in execution order with its call count, the exact total, and the exact
round-1 prompt every explorer would receive.

Four things worth knowing, and the first two are where it differs from
[a review's dry run](review.md#pricing-a-run-before-you-pay-for-it---dry-run):

- **The call count is one number, not a range.** A review iterates until adjudication converges, so
  its cost depends on model behaviour. An exploration's round count is **fixed by its mode
  contract** — there is deliberately no data-dependent termination rule, because one would be
  steerable by an aggressively-merging canonicalizer — and every other multiplier (panel size, dual
  canonicalization, the confirmation round) is settled before the run starts. `modelCalls` is exact
  for a run with no substitution. Only a halt makes the real figure smaller, and only a
  [substituted canonicalizer `b`](#commands) makes it larger — by at most `maxSubstitutionCalls`
  (2 × the eligible fallback explorers: a pre-flight and a proposal for each candidate tried), which the
  shape carries only for a host-derived dual pair. Neither figure counts a retry after a schema-invalid response.
- **Readiness probes are priced, not made.** With `--verify-readiness`, the shape lists a `readiness`
  stage with one call per distinct adapter/model/effort, counted in the total; the dry run makes none
  of them.
- **It does not prove any adapter is reachable.** A review's static preflight is free and invokes
  nothing, so its dry run establishes availability only (a binary or key is present). exploremesh's first stage is the identity
  **pre-flight**, and that stage *invokes* — one real call per governed role. So the stop sits in
  front of it, and the guarantee is the weaker, honest one: nothing left between here and the first
  call is a *configuration* question. Whether the collator answers is what the pre-flight is for.
- **The payload is the exact bytes.** Formulation is app-owned, so the prompt is deterministic and
  the dry run shows the one the run would send, with the same payload hash the run will record —
  not an estimate of it. Rounds 2+ carry the pooled confirmed-canonical uniques, which are derived
  from what the panel says in round 1; they cannot be shown, because they do not exist yet.

`--json` carries the whole disclosure as a `shape` object, including the full prompt. `--dry-run` is
refused with `--dump-run`: a run directory records an exploration — envelopes, raw outputs, prompts,
a manifest — and a dry run produces none of them.

The same capability is `dryRun` on [MCP](mcp.md) and `_meta.exploremesh.dryRun` on [ACP](acp.md).

### References to things exploremesh cannot see

A collator is asked to cite the `envelope#k` aliases of the panel it was shown, and the host checks
every one against the aliases this run actually produced. Sometimes it cites something else instead —
`src/foo.rs`, a URL, `RFC 9110 §8.3`.

exploremesh **reads no filesystem**, so it cannot tell you whether `src/foo.rs` exists. What it will
not do is let the pointer disappear. Three statements have to stay distinguishable, and each has its
own place in the result:

| | Where it lands | What it means |
|---|---|---|
| **Sourced** | `sources` | A ref that resolved to a response this panel produced. |
| **Checked and rejected** | dropped (counted in `refsDropped`) | A ref addressed to this run naming nothing in it — `envelope#9` on a three-seat panel. The host knows every alias it made, so this is a definite no. |
| **Not looked at** | `unverifiedReferences` | A reference to something outside the run entirely. Retained verbatim and labelled. |

An unverified reference is **never a citation**: a finding whose only source is one is still
`uncited`, because nothing was verified and so nothing was sourced. The list is bounded (eight
entries, each clipped to one line and marked when clipped) — a reference is a pointer, not a payload,
and `sources` is a model-authored array.

Grounding such a reference is the **caller's** job, and that is the posture rather than a missing
feature: a tool whose subject is the argument you handed it should not acquire filesystem access to
check that its footnotes resolve. reviewmesh, whose subject *is* a repository, checks its citations
against the tree — see [review.md](review.md#does-the-finding-point-at-real-code-citation-grounding).

### Exit codes

exploremesh and reviewmesh share **one** halt taxonomy and **one** exit-code table — the table in
[../docs/architecture.md](../docs/architecture.md#halt-taxonomy). Every failure exits on its own class:

| Exit | Meaning | exploremesh |
|---|---|---|
| 0 | success | ✓ |
| 1 | gated findings (`--fail-on-findings` / `--ci` in reviewmesh) | reserved — exploremesh has no gating flag |
| 2 | usage error (bad invocation, a malformed flag or flag value) | ✓ — asking for help is *not* one: `-h`/`--help`/`help` print to stdout and exit **0**, as in reviewmesh |
| 3 | configuration error (an unresolvable profile/roster/adapter, a failing `doctor`, a `--run` directory that is not one) | ✓ |
| 4 | adapter / auth / binary problem (Class A) | ✓ (`setup --acp detect` on a CLI that does not handshake) |
| 5 | model unavailable, or a proven identity mismatch (Class E in reviewmesh) | ✓ (a proven identity mismatch on any governed role, halt class `model`, reason `model_identity_mismatch`; or an executor that refuses because it does not offer the requested model, halt class `model`, reason `model_unavailable`) |
| 6 | containment breach / a refused path (M5, M6) | ✓ (`export --sqlite` naming a protected path, a directory, or a symlink — the destination is refused, never followed) |
| 7 | halted by policy or a cap | ✓ (`export --sqlite` naming a destination that already exists, without `--force`) |
| 8 | internal error, and model output that is still unparseable or schema-invalid after one retry (Class G) | ✓ (also the honest catch-all for an error no layer has classified). exploremesh drops a schema-invalid explorer response rather than halting on it, so Class G is reviewmesh's in practice |

The reserved row is reserved *in exploremesh*, not unused in the taxonomy: reviewmesh produces it, and
every code means the same thing in both apps of the one `aimesh` binary. Nothing else is ever assigned
to it.

One unavailability does not halt at first: a **host-derived** canonicalizer `b` whose provider refuses
the model (exit 5, `model_unavailable`) or reports an exhausted quota or credit (exit 4,
`adapter_exited_nonzero` with signal `quota_exhausted`) is replaced by the next eligible explorer (see
[When a derived slot `b` is unavailable](#commands)). The run halts with that code only when no
independent candidate remains, and the message then lists every identity tried. An explicit
canonicalizer pair, the collator and canonicalizer `a` halt on the first such failure — except the
collator's narrative call in a fixed-space mode, whose failure leaves the host-computed result complete
and is recorded as [`narrativeUnavailable`](#when-a-fixed-space-narrative-fails) instead.

> A script that tests only for a non-zero exit works unchanged; a script that branches on *which* failure
> occurred reads the table above.

`doctor` is the surface where this matters most day to day: `0` means the panel is ready, `3` means it
found something. `--json` reports the same verdict as `ok`, so a script never has to choose which to
trust:

```bash
aimesh explore doctor --json | jq -e '.ok'                    # ready?
aimesh explore doctor --probe --json | jq '.probes[] | select(.ok | not)'
```

`--probe` is opt-in because it is the only thing `doctor` does that starts a process: it runs a shell
recipe's `<binary> --version` (or an ACP instance's handshake), bounded, with **no model call, no token
spend and no authentication**. Each result reports the **stage** it reached and any classified blocker
signal — the difference between "the binary is missing" and "that CLI is sitting on a login prompt". A
probe proves the CLI starts and answers; it does *not* prove provider auth, model availability or model
identity. Only a real call does that.

## Quick start

An exploration runs the real model CLIs installed on this machine (see [Real adapters](#real-adapters)).
A shell adapter finds its CLI on `PATH` by name and needs **no configuration** to be composed into a
panel. Most explorations are composed in the call itself — by a person at a shell, or by an agent
driving `aimesh` over MCP or ACP — and never touch a config file.

```bash
# from a fresh clone, at the repo root: install the aimesh binary globally.
# No make required, and identical on macOS, Linux and Windows.
go install ./cmd/aimesh

# 1. See what can be composed — adapters, profiles, modes. No model call, no tokens spent:
aimesh explore list

# 2. Compose the panel in the call (>= 2 explorers + a collator) and price it for free:
aimesh explore run "evaluate architectures for a rate limiter" \
  --criteria "correctness,operational risk,cost" \
  --explorer adapter=claude-code,model=sonnet \
  --explorer adapter=codex-cli,model=gpt-5.5 \
  --collator adapter=claude-code,model=opus \
  --dry-run

# 3. Drop --dry-run to run it.
```

The adapter must be one aimesh defines (a shell recipe, a hosted-API recipe or a configured ACP instance); the model is the
slug the adapter's own CLI accepts and is handed to it verbatim. Over MCP the same composition is the
`panel` argument (`{explorers[], collator}`); over ACP it is `_meta.exploremesh.panel` — see
[Driving it over MCP](#driving-it-over-mcp) and [Driving it over ACP](#driving-it-over-acp).

**Saving a panel.** A run that names no panel binds to the profile `defaultProfile` names — **`default`**, which ships
deliberately **unconfigured** — nothing runs, and nothing is pre-selected, until you save one:

```bash
aimesh explore setup --profile default \
  --explorer adapter=claude-code,model=sonnet --explorer adapter=codex-cli,model=gpt-5.5 \
  --collator adapter=claude-code,model=opus
aimesh explore doctor               # readiness of the saved panel; no model call
```

There is no set-default (as in reviewmesh) — save the panel you want as `default`. Record a binary path
only for a CLI that is **not** on `PATH`: `aimesh explore setup --adapter codex-cli --path /opt/tools/bin/codex`
writes it to the shared `~/.aimesh/adapters.yaml` both domains read.

`go install` writes to `go env GOBIN`, or `$(go env GOPATH)/bin` when `GOBIN` is unset; that
directory has to be on your `PATH`. See the [README quick start](../README.md#quick-start) for the
`PATH` setup and the `make install` variant. Prebuilt, provenance-attested archives are on the
[Releases page](https://github.com/Tim-Butterfield/aimesh/releases).
`go install github.com/Tim-Butterfield/aimesh/cmd/aimesh@latest` installs the latest tagged release
without a checkout.

## Profiles

Named profiles live in `~/.aimesh/explore/profiles.yaml` (user scope) or `<repo-root>/.aimesh/explore/profiles.yaml` (project scope, preferred). Each profile is an **ordered** explorer list + one collator + an optional `defaultMode`. A no-flag run binds to the profile `defaultProfile` names, which is **`default`**: as in reviewmesh, no command changes the pointer (a hand-written one is honored at load), so edit `default`'s panel (or save the panel you want under that name) to change what runs.

```yaml
schemaVersion: 1
defaultProfile: default
profiles:
  default:
    explorers:                       # ORDER = preference order (what --count takes the top-N from)
      - { adapter: claude-code, model: sonnet, effort: high }
      - { adapter: codex-cli,   model: gpt-5-codex }   # API-key accounts; ChatGPT-account Codex rejects this slug — see ../docs/adapters.md
    collator: { adapter: claude-code, model: sonnet }
  triage:
    defaultMode: challenge
    explorers: [ ... ]
    collator: { adapter: agy-cli, model: gemini-3.1-pro-high }
    canonicalizers:                    # OPTIONAL: exactly two, or omit and the host derives them
      - { adapter: agy-cli,     model: gemini-3.1-pro-high }
      - { adapter: claude-code, model: sonnet }
```

Discovery order: project `profiles.yaml` → user `profiles.yaml` → the built-in **unconfigured** `default` (an empty profile that exists so it can be configured, but which nothing runs on until it is). `AIMESH_HOME` overrides the user-scope base directory. Those two paths are the only ones searched, and a `profiles.yaml` at the **root** of a `.aimesh/` directory — beside `adapters.yaml`, which is the natural wrong guess — is refused by name rather than ignored: a config file that is silently not read is worse than one that is rejected. An explicit `--roster <path>` remains a per-invocation input.

Preference order is decoupled from **attribution** order: the executable plan sorts the *selected* explorers canonically, so reordering the full list never changes the envelope IDs of an unchanged selection — but it can change *which* explorers a `--count` subset picks, which is why `explore` always prints the selected panel. The plan carries **both** orders under distinct Go types (`roster.AttributionOrdered` / `roster.PreferenceOrdered`), so a stage that selects cannot reach for the attribution order by accident: decoupling the two is not the same as discarding one, and a governance selection made from an alphabetical ordering is a real defect, not a cosmetic one.

Profiles are editable with `aimesh explore setup` or by editing the file. `setup` writes back to the profiles file it loaded (so editing a user-scope profile never creates a project file that would then shadow it); with no file yet, it writes project scope when the working directory has a project root, else user scope. `aimesh explore list` reports what is configured. `setup` still runs when the profiles file does not validate, so you can repair it (delete a profile, change an adapter); every save validates the whole set before it writes. `setup --acp add` with no `--name` picks a free `acp-<bin>[-N]` name atomically, so two concurrent adds never share one; saving again with no `--title` keeps the saved title, and a failed handshake on the same binary keeps the model and arguments already captured (`validated` is printed only when the handshake succeeded). Full configuration reference: **[../docs/configuration.md](../docs/configuration.md)**.

## Real adapters

Adapter support is **discovered from modelcall** — the same shell recipes reviewmesh uses (`claude-code`, `codex-cli`, `grok-cli`, `copilot-cli`, `ollama`, `agy-cli`, `devin-cli`, `gemini-cli`, from `shell.Recipes()`) and hosted-API recipes (`anthropic`, `openai`, `openrouter`, from `httpapi.Recipes()`) — so a recipe added to modelcall is automatically usable here with no exploremesh change. Generic **ACP adapters** are user-defined instances under `acpAdapters` in the shared `~/.aimesh/adapters.yaml`; there is no fixed ACP catalog.

Resolution is **fail-closed**: a name that is not a shell recipe, a hosted-API recipe or a configured ACP instance is a configuration error reported *before* anything is spent — it is never silently substituted. Binary paths for adapters not on `PATH` live in the same shared `~/.aimesh/adapters.yaml`, which both apps read.

Check what is installed **without spending tokens**:

```bash
aimesh explore list                             # what is configured, and where
aimesh explore doctor --profile triage          # readiness of a specific profile's panel
```

A profile of real explorers/collator makes real model calls and spends tokens. Install and authenticate each CLI yourself (as with reviewmesh); see [../docs/adapters.md](../docs/adapters.md).

**Run each adapter's CLI once interactively before your first exploration** — an adapter never answers a first-run folder-trust, login or update prompt on your behalf, and a CLI still waiting on one blocks or exits empty (`aimesh explore doctor --probe` surfaces it): see [First-run preflight](../docs/adapters.md#first-run-preflight--run-each-cli-once-yourself).

## Output

`explore` prints a human summary (or the full structured result with `--json`). Common to every mode: any collator/canonicalizer caveat, an `identity not verified` line for every explorer call whose identity was not verified (naming its round, or the confirmation phase), the panel size and every **dropped** explorer with its audited reason. (The formulation provenance is *recorded* — `formulation.json`, the evidence export, the ACP `_meta` echo — but not printed: every registered mode is formulation-free, so it could only ever report one value.) Then the mode's own rendering — the map synthesis, the composed answer, the catalog clusters, the challenge register, the shortlist tally, the comparison matrix, or the pooled forecast.

Adjudicative and fixed-space results also print a governance header: the partition revision hash and ledger size (or the explicit `NONE — fixed space` line), the frozen counting-policy hash, and an `UNSETTLED` warning when contested mappings survived the confirmation round.

Explorer and collator output is **untrusted data**: it is only ever parsed as JSON, never executed, and a prior round's artifact is framed as untrusted data when it flows into a later round's prompt. The canonicalizer and confirmation prompts frame the explorers' nominations the same way and clip each model-authored string to 512 bytes. The collator prompts (map, synthesize, compare, forecast) wrap the explorers' output in the same untrusted-data framing, unclipped, because the collator must see the full substance. Paths in progress messages, substitution and degraded details and narrative-unavailable reasons are redacted: absolute paths (including ones containing spaces and quoted ones) and `file://` URLs become `<path>`, while other URLs are kept.

## Evidence export

`--dump-run` writes an append-only run directory, and that directory stays the **system of record**. `aimesh explore export` builds a *derived*, rebuildable SQLite view over it:

```bash
aimesh explore run --purpose "..." --criteria "..." --mode shortlist --dump-run
# --dump-run prints `run: <dir>` to stderr — pass that directory to --run:
aimesh explore export --sqlite evidence.db --run <run-dir> --verify
```

`--verify` re-exports into a scratch database **in a temporary directory of its own** and compares — byte-for-byte — proving the database is derivable from the run directory alone. It leaves nothing beside the file it checked. Nothing else in exploremesh reads the evidence package: a run never writes a database implicitly, and the export is entirely optional.

The export is fail-closed: a ledger row, mention or pre-flight record that names an envelope, mention or participant the run directory does not record fails the export rather than writing a row with a dangling reference. Pre-flight calls are keyed `preflight:<role>`; when a substituted seat probed several candidates under one role, every probe after the first is numbered (`preflight:<role>#2`, …). Canonicalizer calls are keyed `call:canonicalize#<n>:<role>`, and the collate identity and the pre-flight evidence tier are exported too.

The database carries `user_version` 2. Beyond the run's rounds, ballots and governance claims it holds the confirmation round's other records — `rejected_challenges`, `confirmation_absences`, `confirmation_identity_caveats`, `contested_mapping_raisers` and `contested_alternative_contributions` — and `dropped_responses` records each dropped explorer's `identity_status`, `served_model` and `identity_evidence`. The panel comes from `panel.json`, so a run that halted below quorum, with no governance report, still exports its panel.

**The destination is governed.** This is the only command that writes where you point it, so `--sqlite` is checked before anything is read or written:

| Situation | What happens |
|---|---|
| a protected path — `~/.aimesh/**` or `./.aimesh/**`, `.git/**`, `.env*`, key material (`*.pem`, `id_*`…), `.mcp.json`, `.claude`/`.cursor`/`.codex`/`.gemini`/`.vscode`/`.idea` | **refused**, exit **6**, naming the rule. `--force` does **not** lift this — the denylist is what keeps configuration and credentials human-only |
| the destination already exists (or one of its `-journal`/`-wal`/`-shm` sidecars does) | **refused**, exit **7**, naming `--force`. The database is derived, so rebuilding it is safe by design — but the *file* is yours, and a typo must not be how you find that out. Without `--force` the finished file is published with a hard link, which cannot replace an existing file, so two exports racing for one path cannot overwrite each other: the loser is refused as already existing. With `--force` the file is renamed over the destination |
| the destination is a directory, a symlink, or a device | **refused**, exit **6** — refused rather than followed to whatever it names |
| anything else | exported. The database is built into a temporary file **in the destination's own directory**, fsynced, and then **renamed** into place, so an interrupted export can never replace a valid database with a truncated one |

The consent model is the CLI's own: you typed the path, so that path — and nothing wider — is the allowed root for the operation. What your consent cannot lift is the denylist.

The overwrite flag is `--force` rather than `--yes`: `--yes` confirms destructive configuration actions such as `setup --delete-profile`, while `--force` is the usual gate for overwriting an output file. The published database keeps mode `0600`, because it holds prompts and model output. A run directory that cannot be read is a configuration error (exit 3), since the directory is your input. The SQLite driver is confined to the evidence package, so nothing else in aimesh carries a database dependency.

## Driving it over ACP

`aimesh explore acp` runs exploremesh as a local [Agent Client Protocol](https://agentclientprotocol.com/) agent over stdio, so an ACP-capable IDE or host can drive one exploration as a session. The prompt text becomes the task **purpose**; the load-bearing **criteria** (and any mode-specific input) arrive under `_meta.exploremesh`, together with the panel the turn composes. Like `aimesh explore mcp`, it reads no aimesh configuration: its adapters are the ones named at launch with `--adapter <name>[=<path>]` (or `AIMESH_ADAPTERS`), so it works on a fresh install. Unlike reviewmesh's ACP surface there is no workspace and no write-mode gating, because an exploration edits no file you own — the only thing an ACP turn can write is its own run directory, and only when `dumpRun` asks for it.

`_meta.exploremesh` panel + capture fields:

| Field | Meaning |
|---|---|
| `panel: {explorers[], collator}` | **Required.** The panel this turn composes by identifier (2..16 explorers + one collator) — the ACP analogue of the CLI's `--explorer`/`--collator`. Each seat names an adapter the agent was launched with and the exact model identifier that adapter's CLI accepts. A prompt can never introduce an adapter, a binary path or a launch argument; an unknown key (such as `profile` or `count`) is refused. |
| `canonicalizers: [{adapter, model, effort}]` | Name the two identities that propose the canonicalization — the ACP analogue of the CLI's `--canonicalizer` and MCP's `canonicalizers`. **Exactly two, or omit it** (one is refused; two identical identities are refused). Each must name a launched adapter. It overrides the host's derived pair. The response echoes `canonicalizers` and `canonicalizerSource` (`explicit` / `derived`). |
| `verifyReadiness: true` | Before the turn, spend one bounded call per distinct adapter/model/effort the panel names to prove each can do real work; a blocked agent halts the turn before the panel runs. With `dryRun` the calls are priced in `shape` and none is made. |
| `callTimeoutSeconds: <n>` | The limit, in seconds, for each single model call of the turn — the ACP analogue of the CLI's `--call-timeout`. Absent: 600 (10 minutes). From 1 to 7200; a value outside that range, or above the agent's `--turn-timeout`, is invalid params (`-32602`), never clamped. |
| `dumpRun: true` | Record the run (envelopes, raw outputs, prompts, the declared task, a versioned manifest) under `$EXPLOREMESH_ARTIFACT_DIR` — the ACP analogue of `--dump-run`. The response echoes `runCaptured` and the `runId`; the record is at `$EXPLOREMESH_ARTIFACT_DIR/<runId>`. The host **path** is never put on the wire. |

Full protocol reference: **[../docs/acp.md](../docs/acp.md)**.

## Driving it over MCP

`aimesh explore mcp` (or the combined `aimesh mcp`) runs exploremesh as a local [Model Context Protocol](https://modelcontextprotocol.io/) server over stdio, so an MCP agent can drive explorations as **tools**: `explore` (which **spends** — it launches model CLIs, and takes a required `mode` that decides which other parameters are required), plus read-only `explore_list`, `explore_doctor`, `explore_run_status` and `explore_run_result`.

```json
{ "mcpServers": { "exploremesh": { "command": "aimesh", "args": ["explore", "mcp", "--adapter", "claude-code", "--adapter", "codex-cli"] } } }
```

The server reads no aimesh configuration. Its adapters are the ones named with `--adapter` (or
`AIMESH_ADAPTERS`), and every `explore` call composes its own required `panel` — at least two
`explorers` and a `collator`, each naming a launched adapter and the exact model identifier that adapter's
CLI accepts (the server passes it through verbatim). `dryRun` prices a run without a model call;
`verifyReadiness` spends one bounded call per distinct adapter/model/effort to prove each can do real work
before the panel runs. `explore_list` reports each launched adapter and whether its CLI can be started now.

Three more things are worth knowing before you point an agent at it:

- **Calls are job-shaped.** MCP clients commonly time out around 60 s and a real panel run is minutes, so a run that outlives `waitSeconds` (default 25) comes back as `{runId, state: "running"}` and is fetched with `explore_run_result`. Retrying with the same `idempotencyKey` returns the existing run instead of spending twice. On `2026-07-28`, a client that opts into the `io.modelcontextprotocol/tasks` extension gets a `CreateTaskResult` (`resultType: "task"`, `taskId == runId`) instead of `{runId, state: "running"}` and polls it with `tasks/get`; a client that does not opt in sees exactly the job shape above. See [../docs/mcp.md](../docs/mcp.md#the-iomodelcontextprotocoltasks-extension-modern-era-opt-in-per-client).
- **The governance block, the identity caveats and the requested-vs-executed panel echo are `required` in the declared output schema.** There is no `summary` mode that can drop them, and the declaration is not just prose: every payload this server can emit is validated against its own tool's `outputSchema` in the build, so one that matched no branch would fail CI rather than reach a client.
- **A call can never change configuration**, read a file, or introduce an adapter; `explore_list`/`explore_doctor` report logical identifiers only — no binary paths, launch arguments or environment detail.

Runs are captured to a run directory by default (`--no-capture` to disable), and the wire `runId` *is* that directory's name. The server limits each call (panel size, argument size) but not how many runs start or run at once; how many explorer CLIs one call runs at once is set per call with `maxParallel` (see [mcp.md](mcp.md#admission-and-spend-governor)), and the limit for each single model call with `callTimeoutSeconds` (default 600, at most 7200, and never above the server's `--turn-timeout`; a larger value is refused as invalid params).

Full protocol reference: **[../docs/mcp.md](../docs/mcp.md)**.

## Documentation

- [../docs/configuration.md](../docs/configuration.md) — full configuration reference (profiles, the shared adapter layout, environment variables)
- [../docs/acp.md](../docs/acp.md) — the ACP surface in both apps, including `aimesh explore acp`
- [../docs/mcp.md](../docs/mcp.md) — the MCP surface: tools, schemas, job shape, governance block, error model, per-call limits, security posture
- [../docs/adapters.md](../docs/adapters.md) — adapter contract, per-provider recipes, adding an adapter
- [../docs/model-identity.md](../docs/model-identity.md) — evidence tiers and identity capture
- [../docs/architecture.md](../docs/architecture.md) — where exploremesh sits in the monorepo
- [../docs/security.md](../docs/security.md) — what leaves the machine
