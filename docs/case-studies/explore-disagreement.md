# Disagreement in an exploration

Recorded on 2026-12-10, against real models, with a development build: commit `c6b2340` plus
uncommitted changes, most of which were released in v0.3.0 (run manifest schema version 10).

Two models were asked to score the same ten options on the same five criteria, blind to each
other. They disagreed on most of the 50 scores. This study shows what aimesh did with that: it kept
both values, computed every number itself, marked which results depend on the disagreements, and
left the choice to the person who asked.

## The question

Name a new Go module that sits above [modelcall](https://github.com/Tim-Butterfield/modelcall) and
runs a lead model and cheaper worker models together. The task gave the module's job, asked that
each name be judged as Go code (`<name>.Run`, `<name>.Brief`, stutter such as `modelteam.Team`),
and listed availability facts checked beforehand: which names were free on GitHub and
pkg.go.dev, and which collided with existing projects.

It ran in `compare` mode: the options and criteria are declared up front, so there is nothing for
the models to merge or rename.

| Criterion | Direction | Weight |
|---|---|---|
| `job_fit` | higher is better | 3 |
| `go_readability` | higher is better | 2 |
| `pairs_with_modelcall` | higher is better | 2 |
| `clash_risk` | lower is better | 2 |
| `longevity` | higher is better | 1 |

Options: `modelteam`, `modelmix`, `modeldelegate`, `modelroute`, `modelengine`, `modelcrew`,
`modelrelay`, `modelhandoff`, `modelpair`, `modelduo`.

| Role | Adapter | Model requested | Identity |
|---|---|---|---|
| explorer | `claude-code` | Claude Opus 5.5, high effort | `verified` from the CLI's own report |
| explorer | `codex-cli` | GPT-6.2 Sol, high effort | `unknown`: Codex reports no model name |
| collator (writes the narrative) | `claude-code` | Claude Opus 5.5 | |

Below, each explorer is called by the model it requested. For the Codex seat that is the request,
not a proven identity.

The task declared no scoring scale; both explorers scored from 0.5 to 10.

## The disagreement

Of the 50 cells (10 options × 5 criteria), the two explorers gave the same value on 6 and
different values on 44. aimesh labels every one of those 44 `withheld_cell_disagreement`: it does
not report a single agreed score for them.

The widest split, 4.5 points, was `modelhandoff` on `longevity` (3 vs 7.5): a question about the
module's future scope, taken up below. The widest split about how the code reads:

| Explorer | `modeldelegate` on `go_readability` | Its reasoning |
|---|---:|---|
| Claude Opus 5.5 | 5 | "13 characters run together, with an awkward 'ldel' join. modeldelegate.Delegate(...) is a tempting stutter, and the name is long for frequent use at call sites." |
| GPT-6.2 Sol | 8.5 | "The qualifier is long but easy to parse. `modeldelegate.Run`, `modeldelegate.Brief`, and `modeldelegate.Escalation` all read without repetition." |

The host recorded both values and their reasons, and computed the cell's point as the median,
6.75, with a spread of 3.5. Other cells with a spread of 3.5 or more: `modelrelay` on
`longevity`, `modelhandoff` and `modelduo` on `go_readability`, and `modeldelegate` and
`modelduo` on `longevity`.

## What the host computed

All of the following were computed by aimesh from the two blind answers, under rules whose
versions the run records (`median-of-blind-round-1-values@v1`,
`host-pareto-over-declared-dimensions@v1`, `host-weighted-scalar@v1`).

**Pareto front.** 8 of the 10 names survive. Two are dominated: `modelroute` by `modelmix`, and
`modelcrew` by `modelteam`, each "at least as good on every scored dimension ... and strictly
better on at least one". Every surviving name is marked **conditional**, with the list of
disputed cells it depends on: a different reading of those cells could change the front.

**Weighted ranking.** Each criterion's medians are rescaled across the options so the best option
scores 1 and the worst 0 (flipped for `clash_risk`), then combined under the declared weights;
1.0 would mean best on every criterion. `modeldelegate` ranks first (0.713) and `modelteam`
second (0.638). The run presents this as a calculation under those weights, not as the panel's
verdict.

## What the collator did with it

The collator is a model, and everything it writes is labelled as model prose with no counting
value. Its job is to explain the numbers, not to change them. In this run it:

- **Separated calibration from conflict.** "Most splits are a calibration offset, not a real
  disagreement. The Codex evaluator scored nearly every higher-is-better cell above the Claude
  evaluator. Where the spread is small ... the 'split' label overstates the conflict."
- **Named what each real split is about**, and what would settle it. On `modeldelegate`
  readability: "The disagreement is about how much package-name length and stutter risk cost in
  idiomatic Go. Writing a realistic call-site sample, plus checking it against Go naming guidance
  on short package names, would settle it."
- **Pointed out that several longevity splits are one question.** Whether the module will ever
  do more than lead-to-worker delegation decides the `modeldelegate`, `modelhandoff`,
  `modelpair`, `modelduo` and `modelrelay` longevity cells, and only the requester can answer it.
- **Warned against reading the ranking as a winner.** "Both of its top names ... are on the
  frontier only conditionally. The order depends on the declared weights and on split cells where
  the Codex evaluator's consistently higher scores raise modeldelegate's medians."
- **Disclosed its own bias.** "This collator runs on the same model as one of the two evaluators,
  so the narrative may lean toward that evaluator's framing. The values themselves are recorded as
  given and were not changed."
- **Listed the evidence gaps:** two evaluators and one round means every split is one against one;
  nobody wrote the API in code; the clash check covered exact names only; the availability facts
  were a snapshot.

## The outcome

The person who asked chose `modelteam`, the runner-up, which is the module now published as
[modelteam](https://github.com/Tim-Butterfield/modelteam). The run does not record why, and it
was not meant to: aimesh reports the evidence and the uncertainty, and the choice stays with the
person.

## What this shows and what it does not

It shows a disagreement kept visible at every level: per-cell values with each model's reasoning,
host-computed medians and spreads, results marked conditional on disputed cells, and a narrative
that explains the splits without resolving them by fiat.

It does not show which model was right, and a two-model panel cannot: no cell can be settled by
majority. It is also one run, recorded with a development build; a current build's run record may
carry fields this one lacks.

The mode and its rules are described in [explore.md](../explore.md); the cell, Pareto and ranking
logic is in [`internal/explore/pipeline/fixedspace.go`](../../internal/explore/pipeline/fixedspace.go)
and [`internal/explore/govern/fixedspace.go`](../../internal/explore/govern/fixedspace.go), and
tested alongside them.
