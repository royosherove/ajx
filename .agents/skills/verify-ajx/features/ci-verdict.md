# Pipeline verdict

`ajx ci` runs a prepared trial without asking anything and decides `passed`,
`failed` or `inconclusive` from the trial's own success checks. It tells a pipeline
through its exit code and leaves `ci-result.json`, `junit.xml` and `ci-summary.md` behind.

## Sub-features

- `ci-pass` decides `passed` (exit code `0`) when every attempt's checks succeeded.
- `ci-fail` decides `failed` (exit code `1`) when a check failed, and says which rule.
- `ci-result` writes `ci-result.json` with the decision, reasons, runs and coverage.
- `ci-junit` writes `junit.xml` with a `<failure>` for a failed attempt.
- `ci-summary` writes `ci-summary.md`, a short page for a pipeline's summary view.
- `ci-fresh` refuses an output folder that already holds attempts (exit code `2`).
- `ci-keeps` refuses to replace a file that ajx did not write (exit code `2`).
- `ci-doctor` saves its readiness check in `ci-doctor.txt` before any worker starts.

## How to get to it (user POV)

- Run `ajx ci <trial.toml> --output <dir>` in a pipeline step or a terminal.
- Read the exit code, then `<dir>/ci-result.json`, `<dir>/junit.xml` and `<dir>/ci-summary.md`.
- Run `ajx status <dir>` on the output folder afterwards.

## Driving it with verify-ajx

Preconditions:

- The baseline in [the index](./README.md) holds and `$V doctor "$RUN"` ends with `DOCTOR OK`.
- `scratch/work` holds no folder named `ci-good`, `ci-bad`, `good-out`, `bad-out` or `shared-out`.

- **Make the trials.** Write a passing and a failing fake trial. Run `$V fake-trial "$RUN" ci-good` and `$V fake-trial "$RUN" ci-bad fail`.
- **Passing evaluation.** Run `$V ajx "$RUN" ci-good ci ci-good/trial.toml --output good-out`. Exit code `0`; stdout has `ci: decision passed` and `1 run(s) planned, 1 passed, 0 failed`.
- **Result file.** Read the decision in a second view. Run `grep -n '"decision"\|"exit_code"' "$RUN/scratch/work/good-out/ci-result.json" | head -4; ls "$RUN/scratch/work/good-out"`. `"decision": "passed"` and `"exit_code": 0`; the folder holds `ci-result.json`, `junit.xml`, `ci-summary.md`, `ci-doctor.txt`, `index.html`, `matrix-plan.json`, `matrix.json`, `matrix.md`, `task-prompt.md` and `runs/`.
- **Readiness was checked.** Run `tail -1 "$RUN/scratch/work/good-out/ci-doctor.txt"`. The line starts with `READY`.
- **Failing evaluation.** Run `$V ajx "$RUN" ci-bad ci ci-bad/trial.toml --output bad-out`. Exit code `1`; stdout has `ci: decision failed (success_rate_below_target)`.
- **Failure details.** Run `grep -o '"code": "[a-z_]*"' "$RUN/scratch/work/bad-out/ci-result.json"; grep -c '<failure' "$RUN/scratch/work/bad-out/junit.xml"`. The codes are `verification_failed` and `success_rate_below_target`; the count of `<failure` is at least `1`.
- **Summary page.** Run `head -3 "$RUN/scratch/work/good-out/ci-summary.md" "$RUN/scratch/work/bad-out/ci-summary.md"`. The first starts with `## AJX: ✅ passed`, the second with `## AJX: ❌ failed`, each followed by a line that counts the runs that passed.
- **Used folder.** Evaluate into the same folder again. Run `$V ajx "$RUN" ci-again ci ci-good/trial.toml --output good-out`. Exit code `2`; stdout names `output_not_fresh` and says the result was not written.
- **Another tool's file.** Run `mkdir "$RUN/scratch/work/shared-out"; echo mine > "$RUN/scratch/work/shared-out/junit.xml"`, then `$V ajx "$RUN" ci-keeps ci ci-good/trial.toml --output shared-out`. Exit code `2`; stdout has `ajx did not write` with the path of `junit.xml`, and `nothing was started`. `cat "$RUN/scratch/work/shared-out/junit.xml"; ls "$RUN/scratch/work/shared-out"` shows `mine` and no other file.
- **Status of an evaluation.** Run `$V ajx "$RUN" ci-status status good-out`. Exit code `0`; the `fake-r1` row reads `succeeded`.
- **Proof.** The recorded `.meta` files carry the exit codes. Run `$V keep "$RUN" good-out/ci-result.json good-out/junit.xml good-out/ci-summary.md bad-out/ci-result.json bad-out/junit.xml`, then `$V doctor "$RUN"` for `0 of them agent launches`, and finish as the index says.

## Gotchas

- Outside the helper, `ajx ci` on a fake trial can answer `inconclusive` (exit code `4`, reason `not_ready`) when the shell sets `CLAUDE_CODE_USE_BEDROCK` and `aws` cannot sign in. The helper's empty environment avoids it. If you see `not_ready`, read `ci-doctor.txt`.
- `--output` is relative to `scratch/work`, like the trial path.
- The helper returns the exit code of `ajx`. In a shell pipeline (`... | tail`) the code you see belongs to the last command, so read `evidence/<label>.meta` instead.
- A tolerant policy (`--min-success-rate` below 1, `--policy FILE`) changes the decision but JUnit still lists each failed attempt. Neither is driven here yet.
- `inconclusive` paths (no checks, a worker that cannot start, an interrupted run) are not driven here. Say so when your change touches them.
