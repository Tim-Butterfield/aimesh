# Case studies

The first three studies are records of real runs against real models, with the numbers taken from
each run's own files. Each says when it was recorded, with which build, and what its numbers do
and do not show. The fourth is a reference: how each kind of failure is handled, the tests that
hold it there, and which cost and time figures the records support.

The run directories themselves are not published: they hold every prompt, which includes the
reviewed source, and the local paths of the machine they ran on. The excerpts quoted here are
copied from them with local paths, account details and session identifiers removed, and nothing
else changed.

| Study | What it shows |
|---|---|
| [Finding to fix](finding-to-fix.md) | One planted bug, traced from two blind reviewers through adjudication to a fix written to the file and recorded |
| [Disagreement in an exploration](explore-disagreement.md) | Two models scoring ten options apart, and how aimesh kept the split visible instead of averaging it away |
| [A 19-run review campaign](review-campaign.md) | What "318 valid findings" means, what it does not, and what became of them |
| [Failure handling](failure-handling.md) | How each kind of failure stops a run, the tests that cover it, and the cost and time figures that are reliable |

To run the pipeline yourself without a model, see [examples.md](../examples.md).
