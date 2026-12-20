# AJX verification map

This folder is the maintained source for verifying what a user of AJX can see and
do. Read this index before driving the app, then use the matching feature file as
the recipe. [The skill](../SKILL.md) explains the helper the recipes call.

## Baseline preconditions

- Work from the repository root with `V=.agents/skills/verify-ajx/scripts/verify-ajx`.
- `$V build` has run since the last source change.
- `RUN=$($V new <label>)` made a run folder for this verification.
- `$V doctor "$RUN"` ends with `DOCTOR OK`.
- Recipes with a browser step need `$V tools` once, or `AJX_VERIFY_BROWSER_PY`.
- Never drive a console or a trial folder that this run did not create.

## Driving conventions

- Start every recipe in a fresh run folder unless its preconditions say otherwise.
- Treat every command as literal. Keep names, flags and quoted text unchanged.
- Run terminal actions through `$V ajx "$RUN" <label> <ajx arguments>`.
- Run page actions through `$V browser "$RUN" <label> <target> <steps>`.
- Trial folders are short relative names; they live in the run's `scratch/work`.
- Prefer roles and accessible names, and `--json` fields, over layout and wording.
- A step `snap=NAME` under label `L` writes `evidence/L-NAME.aria.txt`; check a quoted text with `grep -F 'text' "$RUN/evidence/L-NAME.aria.txt"`. A snapshot puts one element per line, so text that sits on two lines of the page can be one line there.
- Only `ajx example`, the console demo and `$V fake-trial` trials are ever run.
- End every recipe the same way: `$V keep` for the files that matter, `$V doctor "$RUN"` once more, then `$V cleanup "$RUN"` and `ls "$RUN/evidence"`.

## Proof and skip reporting

- Capture the user action and the resulting state, not only the final screen.
- CLI proof is the recorded command, stdout, stderr and exit code in `evidence/`.
- Page proof is an accessibility snapshot and a screenshot that you opened and read.
- A change of state is proved in a second view: a file, `ajx status`, or `ajx console since`.
- `evidence/tripwire.log` must hold no agent launch; `$V doctor` says so.
- Name the feature ID and the entry point with every result you report.
- Report a path you could not reach with the command you tried and what was missing.
- Do not report an entry point as verified because a different one worked.

## Feature entry contract

Each feature file starts with an H1 title and one paragraph describing what the
user sees. It then uses exactly four H2 sections in this order.

1. `Sub-features` lists short IDs with one line for each behavior.
2. `How to get to it (user POV)` lists every user entry point.
3. `Driving it with verify-ajx` starts with `Preconditions:` and uses labeled bullets
   that pair each user action with an exact command and an observable result.
4. `Gotchas` lists traps that can waste or invalidate a verification run.

Keep implementation details out of the map. Name only user paths, stable handles,
required state, commands and observable proof.

## Features

- [Example reports](./example-reports.md) covers `ajx example` and the three report pages it writes.
- [Trial setup](./trial-setup.md) covers `ajx init`, `validate`, `doctor --offline` and `run --dry-run`.
- [Run a trial](./fake-harness-run.md) covers `ajx run`, `status`, resuming, `report` and `export` with a fake worker.
- [Pipeline verdict](./ci-verdict.md) covers `ajx ci`: passed, failed, refused, and its result files.
- [Console demo](./console-demo.md) covers the local web console and the agent's view of the same trial.

Not mapped yet: the interactive `ajx init` wizard, `ajx docs`, `ajx plugins`,
shell completion, `ajx update`, the release installer, and container environments.
