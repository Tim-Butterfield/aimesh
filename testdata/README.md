# aimesh — Test fixtures

> Golden files for the end-to-end comparisons described in [../CONTRIBUTING.md → Tests](../CONTRIBUTING.md#tests). They are **data, not code**: each golden run executes a fixed, fake-adapter run and compares what it writes against these files. JSON fixtures validate against the schemas in [docs/schema/](../docs/schema/). Adapter fixtures (captured CLI output and the identity each should judge to) live with the adapters, in the [modelcall](https://github.com/Tim-Butterfield/modelcall) repository.

```
testdata/
  golden-run/              expected review run artifacts (`make golden-run`)
    call-status.json
    resolved-plan.json
    review-summary.md
    run-state.json
    summary.txt
  golden-run-exploremesh/  expected exploration run artifacts (`make golden-run-exploremesh`)
```

## What each fixture exercises

- **golden-run/** — the review run directory: the resolved plan, a call's `call-status.json`, `run-state.json`, the review summary and the printed summary. See the run-directory layout in [docs/security.md](../docs/security.md) (the `audit` run-directory paragraph) and the schemas in [docs/schema/](../docs/schema/).
- **golden-run-exploremesh/** — the exploration run directory for the `map` and `shortlist` modes: task, formulation, rounds, call envelopes, synthesis, manifest, and for `shortlist` the merge ledgers, mediations, confirmation and decision.

## Updating

An intentional change to a run's output means regenerating that app's golden files deliberately (`GOLDEN_UPDATE=1 make golden-run` or `GOLDEN_UPDATE=1 make golden-run-exploremesh`) and reviewing the diff, never loosening the comparison.
