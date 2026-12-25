# Run a trial

`ajx run` takes one trial through its whole life: prepare a fresh workspace, let the
worker do the task, check the actual result, clean up, then write the journey, the
asks and the reports. `ajx status` shows each stage, a second `ajx run` resumes
instead of repeating the task, and `ajx report` and `ajx export` rebuild and share
the reports. Here the worker is a shell one-liner, so nothing is paid for.

## Sub-features

- `run-stages` takes a trial through every stage and writes the reports.
- `run-verified` records the success check's result, apart from what the worker said.
- `run-failed-check` reports a failed check without hiding it behind exit code `0`.
- `run-status` shows the stage table and the verified outcome, as text and as JSON.
- `run-resume` does not execute a finished task again.
- `run-report` rebuilds the reports without model calls.
- `run-export` writes a shareable copy of one run.

## How to get to it (user POV)

- Run `ajx run <trial>` in a terminal.
- Run `ajx status <trial>`, with `--json` for agents.
- Run `ajx report <trial> --no-synthesis` and `ajx export <trial> --run ID --dest DIR`.
- Open `index.html` and `runs/<id>/report.html` in the trial's output folder.
- Press **Check and start** in the console, which launches the same `ajx run` (see [Console demo](./console-demo.md)).

## Driving it with verify-ajx

Preconditions:

- The baseline in [the index](./README.md) holds and `$V doctor "$RUN"` ends with `DOCTOR OK`.
- `scratch/work` holds no folder named `fake`, `fake-bad` or `exported`.
- Browser tools are installed for the last two steps.

- **Make the trials.** Write a passing and a failing fake trial. Run `$V fake-trial "$RUN" fake` and `$V fake-trial "$RUN" fake-bad fail`. Each prints the folder it wrote.
- **Check the plan first.** Confirm the worker and reporter are the fake ones. Run `$V ajx "$RUN" validate validate fake --json`. Exit code `0`; `runs[0].harness` is `fake`. Run `grep -A1 '^\[reporter\]' "$RUN/scratch/work/fake/trial.toml"`; it says `harness = "console-demo"`.
- **Run.** Run the trial. Run `$V ajx "$RUN" run run fake`. Exit code `0`; the last lines are a table whose `fake-r1` row reads `ok` for all eleven stages and `succeeded` under `verified`.
- **Status.** Read the outcome in a second view. Run `$V ajx "$RUN" status status fake --json`. Exit code `0`; `runs[0].verified` is `succeeded`, `runs[0].cleanup_confirmed` is `true`, and `runner.state` is `unlocked`.
- **Side effects.** Look at what the worker left. Run `R="$RUN/scratch/work/fake/ajx-reports/orders-cli/verify-fake/runs/fake-r1"; cat "$R/workspace/out.csv"; head -2 "$R/journey.md"; ls "$RUN/scratch/work/workspaces" 2>/dev/null`. `out.csv` holds the header and three orders; `journey.md` starts with a `provenance: self-narrated` comment; `workspaces/` lists nothing, because the workspace was moved into the run.
- **Resume.** Run it again. Run `S="$RUN/scratch/work/fake/ajx-reports/orders-cli/verify-fake/runs/fake-r1/state.json"; grep -o '"started_at": "[^"]*"' "$S" | head -1; $V ajx "$RUN" rerun run fake; grep -o '"started_at": "[^"]*"' "$S" | head -1`. Exit code `0` and both timestamps are the same: the task was not executed again.
- **Failed check.** Run the failing trial. Run `$V ajx "$RUN" bad-run run fake-bad` and `$V ajx "$RUN" bad-status status fake-bad --json`. Both exit `0`; the table and `runs[0].verified` read `failed`.
- **Rebuild reports.** Run `$V ajx "$RUN" report report fake --no-synthesis`. Exit code `0`; stdout ends with the path of `index.html`.
- **Export.** Run `$V ajx "$RUN" export export fake --run fake-r1 --dest exported`. Exit code `0`; `scratch/work/exported` holds `report.html`, `journey.html` and `asks.md`, and stdout ends with a `Review before sharing` line.
- **Read the report.** Open the run's report. Run `$V browser "$RUN" report fake/ajx-reports/orders-cli/verify-fake/runs/fake-r1/report.html snap=report shot=report`. The snapshot has a heading that ends with `product asks` and `Verified success`.
- **Proof.** Open `report-report.png` and look. Run `$V keep "$RUN" fake/ajx-reports exported`, then `$V doctor "$RUN"` for `0 of them agent launches`, and finish as the index says.

## Gotchas

- `ajx run` exits `0` when the success check failed. Read `verified`, never the exit code. [Pipeline verdict](./ci-verdict.md) is the command that turns it into an exit code.
- A trial with no `[reporter]` table reports with the first real agent CLI on the machine. Only run trials made by `$V fake-trial` or the console demo.
- A fake worker without the `resume` line ends with `narrate ERR` and exit code `1`, because the simulated reporter cannot reconstruct a journey. The fixture has the line; keep it.
- The asks page of a fake run says `No asks extracted`. That is the simulated reporter's canned answer, not a defect.
- The fake trial's workspaces appear in `/tmp` while a run is in progress: the run folder lies in this repository, and `ajx` starts no new attempt whose workspace would lie in a repository.
- Changing a trial after a run and running again is refused: a changed configuration needs a new output folder. Make a new fake trial instead.
- Interrupting a run (SIGINT, exit code `130`, cleanup first) is covered by the repository's parity tests, not by this recipe.
