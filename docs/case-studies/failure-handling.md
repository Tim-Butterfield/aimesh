# Failure handling

A multi-model run can fail in ways a single call cannot: one reviewer runs out of quota while the
other finishes, a provider quietly serves a different model, a tool edits files it was only meant
to read. aimesh's rule is that a run either reports what it can stand behind, with the gaps
named, or it stops with a typed reason and an exit code. It never reports a partial or doubtful
run as a clean one.

This page maps each failure to what aimesh does and the tests that hold it there. Three of them
can be triggered for free with the fake adapter; see
[examples.md → Make it fail](../examples.md#3-make-it-fail). The exit codes are in
[architecture.md → Halt taxonomy](../architecture.md#halt-taxonomy).

## Review

| Failure | What aimesh does | Exit | Tests |
|---|---|---:|---|
| One reviewer runs out of capacity (quota, rate limit, time limit) after others answered | Continues with the seats that answered. The result lists the lost seat per cycle in `partialPanel`, and its counts are over the seats that actually ran | 0 | `TestPanel_SeatLostAfterARoundKeepsItsFindings`, `TestPanel_PartialPanelAccumulatesAcrossCycles`, `TestPartialPanel_ReportsTheDenominatorItIsActuallyOver` |
| No reviewer answers a cycle | Halts with `panel_no_seat_answered` instead of reporting an empty review, naming every seat and its cause. The exit code is the lost seats' own: 8 for a timeout, 4 for exhausted quota | 8 or 4 | `TestPanel_NoSeatAnsweredHalts`, `TestPanel_LaterCycleNoSeatAnsweredHalts` |
| A provider serves a different model from the one requested, and its own report proves it | Halts (Class E). Weaker evidence, such as a CLI that reports no model, is a recorded caveat instead | 5 | `TestPanel_IdentityMismatchHaltsTheRun`, `TestPanel_IdentityMismatchOutranksAnEarlierSeatFailure` |
| A mismatch arrives together with a quota error | Still halts as a mismatch: a capacity signal cannot turn an integrity failure into a recoverable one | 5 | `TestPanel_MismatchWithQuotaSignalHalts`, `TestIsCapacityFailure_SplitsBudgetFromPremises` |
| The requested model is not offered at all | Halts (Class D). The refused call's prompt is never sent; other seats running at the same time may already have been prompted | 5 | `TestPanel_ModelUnavailableHaltsClassD` |
| A model edits the isolated copy it was given to read | Detected by comparing the copy before and after; halts as M5 and keeps each call's diff | 6 | `TestDiscard_ReadOnly_DetectsM5Mutation`, `TestDiscard_MetadataAndDirectoryMutationsAreM5`, `TestRecordMutation_KeepsEachCallsDiff` |
| Cancellation during a write | Nothing is written before the commit point; a cancel after a commit keeps the committed findings and says so | 7 | `TestApply_CancelAtPatchWritten_NoLiveWrite`, `TestRemediate_CancelledWindowAccountsForEveryFinding`, `TestApply_HaltAfterACommitKeepsTheCommittedFindings` |
| A live file is saved while a fix is being prepared | Halts with `stale_decision_set`. In patch mode no patch is published, because it would have reverted the save | 7 | `TestRemediate_PatchModeRefusesASaveMadeDuringTheWindow` |
| The adapter fails to start or exits with an error | Halts (Class A) with a suggested next step | 4 | `exit_error` scenario in [examples.md](../examples.md#3-make-it-fail) |

The tests are in [`internal/review/manager/run/`](../../internal/review/manager/run/) and
[`internal/workspace/`](../../internal/workspace/). Each halt writes a machine-readable record
that validates against [`halt-record.schema.json`](../schema/halt-record.schema.json)
(`TestHaltRecord_*`).

## Exploration

| Failure | What aimesh does | Tests |
|---|---|---|
| One explorer's call fails | The explorer is dropped with its reason, and the result says how many ran. Fewer than two responding explorers halts the run | `TestRun_ExplorerNonZeroExit_IsDropped` |
| A role's served model changes, without proof | Recorded as a caveat (the test changes the collator's reported model) | `TestRun_UnprovenIdentityChange_IsACaveat` |
| A role's served model changes, with proof | A model fault: the run halts with exit 5. This applies to every role, explorers included, and a mismatched explorer is never silently dropped instead (the test proves the change on the collator) | `TestRun_ProvenIdentityChange_IsAModelFault` |
| The collator's model is unavailable at synthesis | In `compare` and `forecast`, whose values are all computed before the narrative is asked for, the result completes and records `narrativeUnavailable` (a proven identity mismatch still halts); in the other modes the run halts with `model_unavailable` and keeps a degraded result that names the reason | `TestRun_CollatorRefusedAtSynthesis_DegradesAsModelUnavailable` |
| The second canonicalizer, when aimesh chose it, is unavailable | Replaced by the next eligible explorer, and the replacement is disclosed. A canonicalizer the user named, a proven mismatch, or no eligible replacement left halts instead | `TestRunSpec_DerivedSlotBUnavailable_SubstituteCompletesRun`, `TestRunSpec_ExplicitSlotBUnavailable_Halts`, `TestRunSpec_DerivedSlotBMismatch_HaltsWithoutSubstitution` |
| Cancellation at any stage | Halts as cancelled, naming the stage | `TestRunSpec_CancelledDuringConfirmation_HaltsAsCancelled`, `TestRunSpec_CancelledDuringCanonicalization_HaltsAsCancelled` |

These are in [`internal/explore/pipeline/`](../../internal/explore/pipeline/); the rules are in
[explore.md](../explore.md). The MCP server cancels and waits for both apps' in-flight runs when
its client disconnects (`TestServe_DisconnectCancelsAndWaitsForBothDomains` in
[`internal/mcpserve/`](../../internal/mcpserve/)).

Run any group with `go test`, for example:

```bash
go test ./internal/review/manager/run/ -run 'TestPanel_|TestPartialPanel_'
go test ./internal/explore/pipeline/ -run 'TestRun_|TestRunSpec_Cancelled'
```

`make gate` runs all of them, and CI runs it on every push to `main` and every pull request.

## Limits

- **Read-only is requested, not enforced.** aimesh asks each CLI for a read-only mode. A review
  runs each model in an isolated copy, so a write is detected (M5) rather than prevented; an
  exploration runs each model in an empty temporary folder and has no copy to compare. The CLIs
  run as you.
- **Identity is only as good as the evidence.** A CLI that reports no model name (Codex, in the
  runs recorded here) can only ever be `unknown`. aimesh records that; it cannot do better.
- **Platform differences.** Some containment checks are weaker on Windows, and Windows is not
  tested in CI. [security.md](../security.md#7-platform-matrix--where-each-guarantee-actually-holds)
  lists them per guarantee.

## Cost and time

aimesh counts model calls and records when every run starts and ends. It does not total cost:
each CLI reports usage its own way, some report none, and the bill depends on each provider's
plan. These are the figures a review's records support.

| What | Reliable figure | Source |
|---|---|---|
| Model calls a run can make | Printed before any call by `--dry-run` as a range. On an apply run it leaves out the per-finding fix calls, whose number depends on the findings | [review.md](../review.md) |
| Calls a run actually made | One `call-status.json` per call in the run directory; its `attempts` field counts retries of that call | the run directory |
| Time per run | `startedAt` and `completedAt` in `run-state.json` | the run directory |
| Cost | Only where a CLI reports it: Claude Code prints `total_cost_usd` per call, at list price. Codex reported no usage in these runs | each call's `stdout.txt` under `calls/` |

An exploration's `--dump-run` directory has its own layout: `manifest.json` indexes the panel,
every explorer answer and every artifact with its hash, and [explore.md](../explore.md) describes
the rest.

For one campaign's totals (144 calls, 76 minutes, about $301 reported for the Claude calls alone),
see [A 19-run review campaign → Cost and time](review-campaign.md#cost-and-time).
