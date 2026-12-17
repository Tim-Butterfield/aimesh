# A 19-run review campaign

Recorded on 2026-12-12, against real models, reviewing aimesh's own code with a development build:
commit `c6b2340` plus uncommitted changes. The fixes that followed are in v0.3.0 (`a99c492`).

aimesh reviewed its own source, tests and docs in report mode, split into 19 batches. The
campaign ended with **318 findings the judging model accepted as valid**. This study says what that
number is, what it is not, and what happened to the findings afterwards. Most of the fixes are in
v0.3.0.

## The setup

The tree was split into 19 batches by area: docs, the exploration app, the review app's run
manager, the rest of the review app, the shared substrate, the MCP/ACP/CLI surfaces, and the tests
for each. Each batch was one `aimesh review run --report` over its files. Three runs went at a
time, in seven waves.

| Lane | Adapter | Model | Identity |
|---|---|---|---|
| reviewer | `codex-cli` | GPT-6.1 Sol, high effort | `unknown`: Codex reports no model name |
| reviewer-2 | `claude-code` | Claude Fable 5.2 | `verified` from the CLI's own report |
| author_remediator (judges findings) | `claude-code` | Claude Fable 5.2 | `verified` on all 33 judging calls |

Both reviewers completed in all 19 runs, so no run reported a partial panel. Every run ended
`stable`.

## The numbers

| Measure | Count |
|---|---:|
| Findings after aimesh merged duplicates | 352 |
| Judged valid (`reported_valid`) | **318** |
| Judged invalid | 34 |

The 318, broken down:

| Severity | Count | | Kind | Count | | Reported by | Count |
|---|---:|---|---|---:|---|---|---:|
| high | 5 | | gap | 108 | | Claude reviewer only | 273 |
| medium | 94 | | inconsistency | 96 | | Codex reviewer only | 28 |
| low | 217 | | fail | 55 | | both | 17 |
| info | 2 | | risk | 53 | | | |
| | | | ambiguity | 6 | | | |

The five high-severity findings:

- `aimesh clean` ignored `--dry-run` when given a stray positional argument, so a typo could
  delete runs.
- A project-scope `adapters.yaml` from the working tree could choose which executables a run
  launches. This one was kept as designed: the file lives in the project's `.aimesh/` folder,
  which `aimesh init` keeps out of version control, so it is the operator's own configuration.
- `Diff` and `Commit` could reach live files that had been withheld from the review copy.
- MCP shutdown did not wait for background runs to finish.
- A `--root` that was blank, or expanded to nothing, started the ACP server with no root
  ceiling.

## What "318 valid" means

- **Valid means a model said so.** The judging lane is Claude Fable 5.2, the same model as one of
  the two reviewers. Its verdicts are recorded with reasons, but no person checked all 318.
- **It is not 318 bugs.** Two thirds are low severity, and the largest kinds are `gap` and
  `inconsistency`: missing tests, docs that disagree with the code, wording. 55 are `fail`.
- **Most were seen by one reviewer.** 301 of 318 had one supporting seat. That is not evidence
  of disagreement: a reviewer that did not report something may have missed it, never reached the
  file, or stopped when its own list stopped changing. aimesh labels these `contested` and says
  exactly that.
- **The two reviewers were not equally productive.** The Claude reviewer ran up to four rounds per
  batch (69 calls) and contributed 290 of the 318; the Codex reviewer ran 42 calls and contributed
  45. Neither number says which reviewer is better: the batches, rounds and stopping points
  differed.
- **Duplicates are merged by location, not meaning.** Two reports at the same place become one
  finding with two supporting seats. Two reports of one cause at different places stay separate,
  so 318 is not a count of independent root causes.

## What happened next

Report mode writes nothing, so all 19 runs applied zero changes. The follow-up worked through
**103** of the 318: every high and medium finding, plus the low ones both reviewers reported.
The counts below were tallied from the notes kept during that follow-up, not from aimesh's run
records, which end at the report.

| Outcome for the 103 | Count |
|---|---:|
| Fixed in code, tests or docs | 96 |
| Rejected on a closer look | 3 |
| Kept as designed, with the reason recorded (the `adapters.yaml` finding above) | 1 |
| Partly fixed, with the remaining limit recorded | 2 |
| A documented difference kept: MCP `explore` requires `mode`, which the CLI and ACP default to `map` | 1 |

The 3 rejections are the point of a judging step that can be wrong: findings the model accepted
that did not hold up. The remaining **215** accepted findings (213 low, 2 info) were not worked
through one by one, and this study does not claim they were fixed.

The fixes were tested on macOS, Windows and Linux before v0.3.0 was released. Running the tests
on Windows found four Windows-only bugs that the review had not reported, among them a hardlink
check that never ran on Windows and a lock that could wait forever there.

## Cost and time

| Measure | Value | Limit |
|---|---:|---|
| Model calls recorded | 144 | 111 reviewer calls (69 Claude, 42 Codex) and 33 judging calls |
| One run, start to finish | 2.3 to 13.5 minutes | From each run's recorded start and completion times |
| Whole campaign, first start to last finish | 76 minutes | Three runs at a time |
| Claude calls' reported cost | about $301 | The `total_cost_usd` Claude Code prints for each of its 102 calls, at list price. Not an invoice, and it does not include Codex |

aimesh does not total cost itself. Each CLI reports what it reports, and Codex reported no usage
in these runs. A real bill depends on the plan each CLI runs under.

## What this shows and what it does not

It shows a review panel run at scale over a real codebase, with every count computed by aimesh,
an identity caveat where the evidence was weak, judged findings with recorded reasons, and an
honest accounting of what was followed up.

It does not show recall: nothing here says how many real defects the panel missed. The Windows
bugs found by running the tests elsewhere are a reminder that reading code finds one kind of
problem. Measuring what a panel misses needs a set of known, planted defects.
