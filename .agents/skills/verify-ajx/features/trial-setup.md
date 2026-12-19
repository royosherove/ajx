# Trial setup

Trial setup lets a user scaffold a trial for their agent CLI, check that the file
loads, see what would run, and learn what is still missing, all before anything is
launched or signed in.

## Sub-features

- `setup-init` writes `trial.toml` and `task-prompt.md` from flags, with no questions.
- `setup-usage` refuses a call without a folder and a product (exit code `2`).
- `setup-validate` loads the trial, prints the run plan and the **Best result** advice.
- `setup-placeholder` warns while the task prompt still holds the scaffold's placeholder.
- `setup-doctor-offline` checks configuration only and never claims readiness.
- `setup-dry-run` prints the plan without starting a worker.

## How to get to it (user POV)

- Run `ajx init <dir> --product NAME --harness NAME --no-input` with the task and check flags.
- Run `ajx init` in a terminal and answer the wizard (not driven here; see Gotchas).
- Run `ajx validate <dir>`, `ajx doctor --offline <dir>` and `ajx run --dry-run <dir>`.
- Add `--json` to any of them for one JSON document.

## Driving it with verify-ajx

Preconditions:

- The baseline in [the index](./README.md) holds and `$V doctor "$RUN"` ends with `DOCTOR OK`.
- `scratch/work` holds no folder named `first` or `bare`.

- **Scaffold.** Create a complete trial in one call. Run `$V ajx "$RUN" init init first --product orders-cli --harness codex --no-input --task "Convert orders.json to out.csv." --check "test -s out.csv" --check-name "nonempty CSV" --timeout 120 --json`. Exit code `0`; the JSON has `"valid": true`, `"harness": "codex"`, `"missing": []` and four `next` commands (validate, doctor, run, console).
- **Check the files.** Read what was written. Run `cat "$RUN/scratch/work/first/task-prompt.md"; grep -n 'nonempty CSV\|timeout_seconds' "$RUN/scratch/work/first/trial.toml"`. The prompt is exactly `Convert orders.json to out.csv.` and the trial names the check and `timeout_seconds = 120`.
- **Usage error.** Leave out the folder and product. Run `$V ajx "$RUN" init-usage init --no-input`. Exit code `2`; stderr ends with `the following arguments are required: dir, --product`.
- **Validate.** Load the trial. Run `$V ajx "$RUN" validate validate first --json`. Exit code `0`; `"ok": true`, one entry in `runs[]` with `run_id` `codex-default-r1`, and `advice[]` has ten items, each `done` or `todo`.
- **Placeholder warning.** Scaffold without a task, then validate. Run `$V ajx "$RUN" init-bare init bare --product orders-cli --harness codex --no-input` and `$V ajx "$RUN" validate-bare validate bare`. Both exit `0`; the second prints a `WARNING task prompt still holds the placeholder text` line and an `ADVICE` block with `TODO checks`.
- **Offline doctor.** Check configuration without sign-in. Run `$V ajx "$RUN" doctor-offline doctor --offline first`. Exit code `0`; the output has `SKIPPED (--offline)` lines and ends with `CONFIG OK, SIGN-IN NOT CHECKED`, never `READY`.
- **Dry run.** Print the plan. Run `$V ajx "$RUN" dry run --dry-run first`. Exit code `0`; stdout is the plan JSON, whose `order` lists `codex-default-r1`.
- **Nothing was launched.** Confirm in a second view. Run `ls "$RUN/scratch/work/first/ajx-reports/orders-cli/first"; cat "$RUN/evidence/tripwire.log"; $V doctor "$RUN"`. The output folder holds `matrix-plan.json` and `task-prompt.md` and no `runs/`; the tripwire log holds only `--version` probes; doctor reports `0 of them agent launches`.
- **Proof.** The recorded `.meta`, `.out` and `.err` files of the steps above, plus `$V keep "$RUN" first/trial.toml first/task-prompt.md`. Finish as the index says.

## Gotchas

- This trial names a real agent CLI. Never run it, start it in the console, or run plain `ajx doctor` on it: plain doctor checks sign-in, and a run is a paid model call.
- `run --dry-run` is not write-free. It creates the output folder with `matrix-plan.json` and a copy of the prompt.
- `doctor --offline` still starts `<harness> --version`. In a run folder that is the helper's stand-in, so the harness reads as installed whatever the machine has.
- The wizard starts only on a real terminal. Under the helper there is none, so `ajx init` without `--no-input` behaves like the flag form. Driving the wizard needs a terminal harness (`tmux` or a PTY) and `ACCESSIBLE=1`; it is not mapped yet.
- `--task` is written byte for byte with no final newline. Compare the prompt file exactly, not a trimmed copy.
- The Python twin prints no `ADVICE` block from `validate`. Under `AJX_VERIFY_IMPL=python` skip that assertion and say so.
