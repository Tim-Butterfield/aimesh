# Finding to fix

Recorded on 2026-12-13, against real models, with a development build: commit `c6b2340` plus
uncommitted changes, most of which were released in v0.3.0 (`a99c492`).

This is the smallest complete path through a review: a bug is planted, two models look for it
without seeing each other's answers, a third call judges what they found, and the fix is written,
checked against the file it was written for, and recorded. Every quotation below is from the run's own files.

## The setup

A throwaway Git repository with one Go file and one generated-looking package:

```go
// main.go
package main

import "fmt"

// sum returns the total of xs.
func sum(xs []int) int {
	total := 0
	for i := 1; i < len(xs); i++ {
		total += xs[i]
	}
	return total
}

func main() {
	fmt.Println(sum([]int{1, 2, 3}))
}
```

`internal/build/gen.go` held a one-line constant. The loop starting at `1` is the planted bug:
`sum([]int{1, 2, 3})` returns 5, not 6.

The panel:

| Lane | Adapter | Model |
|---|---|---|
| reviewer | `claude-code` | Claude Sonnet 5.5 |
| reviewer-2 | `codex-cli` | GPT-6.1 Sol, medium effort |
| author_remediator (judges findings, writes fixes) | `claude-code` | Claude Sonnet 5.5 |

## Run 1: report

```bash
aimesh review run --report --json <panel flags> .
```

Both reviewers reported the bug. The finding, from the `--json` projection:

```json
{
  "severity": "high",
  "kind": "fail",
  "file": "main.go",
  "location": "sum, line 8 (for i := 1; ...)",
  "summary": "Off-by-one in sum loop skips first element",
  "disposition": "reported_valid",
  "supportingSeats": [
    {"seatId": "reviewer",   "adapter": "claude-code", "identityTier": "verified"},
    {"seatId": "reviewer-2", "adapter": "codex-cli",   "identityTier": "unknown"}
  ],
  "agreementCount": 2,
  "distinctModels": 2,
  "agreementIndependence": "distinct_models",
  "consensus": "unanimous",
  "grounding": {"status": "grounded", "lineCount": 16},
  "alsoReported": ["Include the first element in the sum"]
}
```

What each part means:

- **`agreementCount` and `supportingSeats` are counted by aimesh**, not claimed by a model. The
  two reviewers wrote different titles for the same place; aimesh matched them by location and
  kept the second wording under `alsoReported`. `distinctModels: 2` counts the two models the
  seats were configured to run, not two proven identities.
- **`identityTier`.** Claude Code reports which model served the call, so that seat is
  `verified`. Codex reports no model name, so its seat is `unknown`, and the run listed one
  identity caveat: requested `gpt-6.1-sol`, reported nothing. That is a caveat, not a halt; only
  proof of a *different* model halts a run.
- **`grounding`** checks the cited file exists and is long enough to hold the cited line. It is
  not a check that the finding is right.
- **`disposition: reported_valid`** is the judging model's verdict. In report mode nothing is
  written.

The run also listed one file it did **not** show the reviewers:

```
withheld from review (1): these files were NOT shown to the reviewers — their absence from the findings means nothing
  - internal/build [workspace_excluded]: build/** (excluded from review by its generic build or
    dependency directory name ... To review it, add "internal/build" to workspace.include)
```

`build` is excluded by default as a generated-output folder. Re-running with
`--set workspace.include=internal/build` showed it to the reviewers, and the caveat was gone.

## Run 2: apply

```bash
aimesh review run --apply --json <panel flags> --path main.go .
```

`--path main.go` narrows what the reviewers are shown. The run recorded that in `scope.json`:
"reviewers were shown only the files selected here ... a finding's absence elsewhere means nobody
looked".

This time only the Claude reviewer reported the bug, so the finding was marked `contested`
(1 of 2 seats). The review summary explains what that label does and does not mean:

> A silent seat is not a seat that disagreed. Seats are blind and each reports what IT found, so a
> seat that did not report a finding may have disagreed with it, may never have reached that file,
> or may have stopped when its own set stabilized — indistinguishable from here, and not guessed at.

The judging model's decision, from `decisions/host-adjudication.json`:

> Confirmed in main.go: the loop is `for i := 1; i < len(xs); i++`, so xs[0] is skipped.
> sum([]int{1,2,3}) returns 5, not 6. This is a concrete correctness bug that breaks the documented
> behavior (`sum returns the total of xs`). Fix by starting at index 0 or using `for _, x := range xs`.

The fix was written into an isolated copy of the workspace first, then copied over the real file
("committed" below means that write, not a Git commit). `patches/changes.patch` in the run
directory:

```diff
--- a/main.go
+++ b/main.go
@@ -5,7 +5,7 @@
 // sum returns the total of xs.
 func sum(xs []int) int {
 	total := 0
-	for i := 1; i < len(xs); i++ {
+	for i := 0; i < len(xs); i++ {
 		total += xs[i]
 	}
 	return total
```

`remediation/receipt.json` records what was intended and what happened:

```json
{
  "mode": "apply",
  "status": "complete",
  "baseHashesVerified": 1,
  "intended": [{"findingId": "F1", "file": "main.go", "anchor": "for i := 1; i < len(xs); i++ {", "origin": "model"}],
  "applied":  [{"findingId": "F1", "file": "main.go", "state": "applied"}],
  "notApplied": [],
  "patchArtifact": "patches/changes.patch",
  "commitAttempted": true,
  "committed": true
}
```

`baseHashesVerified: 1` means the live file still matched the version the fix was written against,
checked immediately before the write. A change before that check refuses the write; there is no
file lock, so a save in the few system calls between the check and the write would not be caught.
The run then reviewed the fixed file again; the second cycle's receipt records no further edit.
Nothing in the run executed the program, so "fixed" here means the judging model and the second
review accepted the change, not that a test ran.

Reversing the run is `git apply -R <run-dir>/patches/changes.patch`, where `<run-dir>` is the
directory the run printed.

## What this shows and what it does not

It shows the whole chain on a real panel: blind reviewers, a host-computed agreement count, an
honest identity caveat, a scope note, a recorded exclusion, a judged finding, a fix checked against
the file it was written for, and a receipt.

It does not show that the panel finds bugs reliably. The bug is planted and obvious, the file is
16 lines, and the two runs disagreed about which reviewers found it. Measuring what a panel misses
needs a benchmark with known defects, which these records are not.

The run's other files, not quoted here: every prompt and raw answer under `calls/`, the resolved
plan, the panel roster, the write journal and the commit attempt. Schemas for the run state, call
status, panel roster and adjudication are in [`docs/schema/`](../schema/README.md).
