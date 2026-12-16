# Examples you can run without a model

Every example here uses aimesh's built-in **fake adapter**: an in-process test double that returns
fixed answers. No model CLI is started, nothing goes over the network, and nothing is spent. The
fake adapter tests the pipeline (panel, identity checks, agreement counts, adjudication, halts and
the run record), not what a real model would find. For runs against real models see the
[case studies](case-studies/README.md).

You need Go (the version in [`go.mod`](../go.mod)), `make`, a POSIX shell such as bash or zsh
(on Windows, WSL or Git Bash), and a clone of this repository. Start every block from the
repository root, in one shell session: section 2's blocks share the `$demo` folder.

## 1. The two golden runs

```bash
make golden-run               # one review
make golden-run-exploremesh   # two explorations: map and shortlist
```

Each prints one line when the output matches the stored baseline:

```
golden-run: OK (reviewmesh behavior unchanged)
golden-run-exploremesh: OK (exploremesh behavior unchanged)
```

Both give aimesh a throwaway home folder, so your saved configuration in `~/.aimesh` plays no
part. (The review script runs from the repository root, where aimesh would also read a project
`.aimesh/` folder; a fresh clone has none.) Before comparing, they replace run IDs, timestamps and
temporary paths with placeholders such as `<RUNID>` and `<WORK>`. The files listed below must then
match their baselines exactly: roles, adapters and models, identity status, phase names, findings,
hashes, the merge ledger and the tally. Other files the runs write are not compared.

The baselines are ordinary files you can read in [`testdata/`](../testdata/README.md).

**Review** ([`testdata/golden-run/`](../testdata/golden-run/)). The script reviews a one-file Go
workspace in report mode with one fake reviewer.

| File | What to look at |
|---|---|
| `summary.txt` | The exit code and the printed result: `review complete: mode=report, findings=1, status=stable` |
| `review-summary.md` | The human summary: one `fail/high` finding with disposition `reported_valid` |
| `resolved-plan.json` | The plan the run resolved before its first call: lanes, adapters, models, limits |
| `call-status.json` | One model call's record: requested and reported model, identity evidence and status |
| `run-state.json` | The run's final state (`stable`) and the time limit each call ran under |

**Exploration** ([`testdata/golden-run-exploremesh/`](../testdata/golden-run-exploremesh/)). The
script asks three fake explorers and a fake collator to "choose a datastore for the ingest
service" under the criteria `cost`, `latency` and `operability`, once in each mode. Files carry a
`map-` or `shortlist-` prefix.

A shortlist runs in steps. The explorers nominate candidates blind. Two models, the
**canonicalizers**, each propose independently which nominations name the same candidate; a merge
counts only when both agree, and the **merge ledger** records each one. The explorers then confirm
or challenge the merged list. aimesh freezes the **decision inputs** (the list and the counting
rules) by hashing them, and only then asks for ballots, which it tallies itself.
[explore.md](explore.md) describes each mode.

| File | What to look at |
|---|---|
| `map-stdout.txt` | The map result as printed. One finding cites its sources; another is printed `UNCITED`, with its outside reference marked `UNVERIFIED`. A disagreement is passed to the human rather than resolved |
| `map-calls-envelope-*.json` | Each explorer's blind answer, with the identity it was judged to have |
| `shortlist-stdout.txt` | The shortlist as printed: a host tally of 3 ballots over 4 candidates, labelled an informed preference, not consensus. Candidates below the cut are listed with the reason, never dropped |
| `shortlist-merge-ledger.jsonl` | One row per raw nomination: which candidate it was merged into, and which two canonicalizers agreed to the merge |
| `shortlist-decision.json` | The decision inputs, hashed before any ballot was asked for, then the ballots and the host's tally |
| `shortlist-governance-claims.json` | Each count the run reports, with the rule version and hashes it was computed under |
| `shortlist-manifest.json` | The index of the run: every artifact, its hash, and the panel |

In the shortlist, every count, tally and ranking is computed by aimesh, not stated by a model, and
the collator's prose is printed under "Collator narrative (MODEL PROSE — carries no governance
value)". A map is different: its synthesis, findings and confidence values are the collator's.
What aimesh adds there is the check on each citation, which is why one finding is marked `UNCITED`.

## 2. Keep a run to inspect

The golden scripts delete their working folder. To keep a run, build the binary and point aimesh
at folders you choose. `AIMESH_INTERNAL_FAKE=1` unlocks the fake adapter, which is hidden
otherwise. (Run the built binary rather than `go run`: `go run` turns every failing exit code into
1, which hides the codes in [section 3](#3-make-it-fail).)

**A review.** This uses the built-in `fake-smoke` profile and a one-file workspace.

```bash
demo=$(mktemp -d)
go build -o "$demo/aimesh" ./cmd/aimesh
mkdir -p "$demo/ws" "$demo/home" "$demo/runs"
printf 'package sample\n\nfunc Sample() int { return 1 }\n' > "$demo/ws/sample.go"

AIMESH_INTERNAL_FAKE=1 AIMESH_HOME="$demo/home" REVIEWMESH_ARTIFACT_DIR="$demo/runs" \
REVIEWMESH_FAKE_SCENARIO=valid \
  "$demo/aimesh" review run --report --profile fake-smoke "$demo/ws"
```

It prints the run directory, `review complete: mode=report, findings=1, status=stable`, and the
identity of each seat. The run directory holds the plan, the panel, every call's prompt and
answer under `calls/`, the adjudication under `decisions/`, and `review-summary.md`.

**An exploration.** In the same shell, write a profile with three fake explorers and a fake
collator, then run a shortlist. The block changes into an empty folder for the run and returns
to the repository root at the end.

```bash
mkdir -p "$demo/xhome/.aimesh/explore" "$demo/xruns" "$demo/xwd"
cat > "$demo/xhome/.aimesh/explore/profiles.yaml" <<'YAML'
schemaVersion: 1
defaultProfile: demo
profiles:
  demo:
    explorers:
      - {adapter: fake, model: fake-a, effort: high}
      - {adapter: fake, model: fake-b, effort: medium}
      - {adapter: fake, model: fake-c, effort: low}
    collator: {adapter: fake, model: fake-collator, effort: high}
YAML
cd "$demo/xwd"
AIMESH_INTERNAL_FAKE=1 AIMESH_HOME="$demo/xhome" EXPLOREMESH_ARTIFACT_DIR="$demo/xruns" \
  "$demo/aimesh" explore run "choose a datastore for the ingest service" \
  --criteria "cost,latency,operability" --mode shortlist --dump-run
cd -
```

The run directory under `$demo/xruns` holds the task, both canonicalizers' calls, the merge
ledger, the confirmation round, the frozen decision inputs, the ballots and the manifest. The
exploration runs from an empty folder because aimesh reads a project's `.aimesh/` configuration
from the folder it runs in.

## 3. Make it fail

The review command from section 2 shows aimesh's failure handling when you change
`REVIEWMESH_FAKE_SCENARIO`; `echo $?` afterwards prints the exit code. Each run stops before
reporting anything it cannot stand behind, with an exit code a script can branch on.

| `REVIEWMESH_FAKE_SCENARIO` | Exit | What happens |
|---|---|---|
| `valid` | 0 | One finding, adjudicated and reported |
| `identity_mismatch` | 5 | The fake reports a different model from the one requested. The run halts (Class E, `model_identity_mismatch`) and reports no findings |
| `timeout` | 8 | The only seat times out, so no seat answered the cycle. The run halts (`panel_no_seat_answered`) instead of reporting an empty review as a clean one, and says how to raise the time limit. The exit code is the lost seat's own, so a seat that ran out of quota would exit 4 |
| `exit_error` | 4 | The adapter exits with an error (Class A). The message suggests the likely cause: an adapter that is not logged in |

A halted run still writes its run directory; `run-state.json` records the halt class and reason
code. The full exit-code table is in [architecture.md → Halt taxonomy](architecture.md#halt-taxonomy),
and [case-studies/failure-handling.md](case-studies/failure-handling.md) maps each failure to the
tests that cover it.

## 4. Against real models

The same commands work with real adapters once you compose a panel. For example, two blind
reviewers on different vendors' CLIs, with a Claude model judging the findings:

```bash
aimesh review run --report --dry-run . \
  --reviewer adapter=claude-code,model=sonnet \
  --reviewer adapter=codex-cli,model=gpt-5.5 \
  --set author_remediator.adapter=claude-code --set author_remediator.model=claude-code-default
```

Reviewer models are passed to the CLI as written. The judging lane (`author_remediator`) names a
model-catalog key instead; `aimesh review list --json` shows the catalog. `--dry-run` resolves the
panel and prints the range of model calls the run can make, without making any (on an apply run
the range leaves out the per-finding fix calls). Remove it to
run. Real calls run under your own CLI logins or API keys and cost what your
providers charge. [review.md](review.md) and [explore.md](explore.md) cover the options.
