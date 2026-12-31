# Run an already briefed trial without interaction

The current CLI can execute a prepared trial without a coordinator interview.
An unattended job needs a complete trial file, task prompt, supported harnesses,
and credentials configured before it starts. A pipeline can invoke the CLI
directly; loading the AJX skill in a coordinator is optional.

If a coordinator is present, reuse the supplied task, matrix, environment and
skill profiles, permissions, approved task identity, limits, verification,
cleanup, and output destination. Ask no questions when these are already
established. If required information or authorization is missing, report it and
stop before launching. Do not open a browser login or wait for a human in CI.

## Run and gate a trial with the native CLI

Install a [pinned AJX release](../../../docs/INSTALL.md) and the selected worker and reporter CLIs. Supply
their model credentials and the task's separate credentials through the job's
configuration. For container profiles, preload the pinned image and make the
local Docker daemon available; remote provisioning is not implemented.

With a completed `usability/trial.toml`:

```sh
set -eu
ajx validate usability/trial.toml --json </dev/null
ajx doctor usability/trial.toml --json </dev/null || [ $? -eq 4 ]
ajx ci usability/trial.toml --output "$AJX_RESULTS_DIR" \
  --policy usability/acceptance.toml --timeout-grace 60 </dev/null
```

No `--headless` or `--yes` flag is needed by AJX. The selected harness, auth
profile, setup commands and plugins must themselves support unattended use.
Closing stdin does not qualify an interactive login flow for CI. Configure
timeouts and reserve time for evidence collection and cleanup before the job's
hard deadline.

`ajx doctor <trial.toml> --offline` checks the configuration only, for a machine
that has no sign-in yet. It runs no sign-in, identity, preflight or container
check, lists each one as `SKIPPED (--offline)` (`skipped[]` with `--json`) and,
when the configuration is sound, ends with `CONFIG OK, SIGN-IN NOT CHECKED` and
exits 0. Run plain `ajx doctor` before a run.

Exit code 4 (`NOT FULLY CHECKED`) means that a check is left which `doctor` cannot
settle, for example a sign-in inside a container, and that no other failed: read its
`WARNING NOT CHECKED` lines. The script above goes on with it, by `|| [ $? -eq 4 ]`;
without that it ends a `set -e` job. A `[[preflight]]` that uses `$AJX_RUN_TOKEN` always
gets it ([why](environments.md#what-doctor-checks)). `ajx ci` goes on by itself and
records the warning `doctor_unchecked`. A sign-in that was asked and failed stops both
(`NOT READY`), unless a `[[setup]]` or `[[preflight]]` that makes that sign-in names it
in `signs_in` ([the rule](environments.md#what-doctor-checks)).
A check that throws away the error output of a command
that signs in gets the warning `check_errors_hidden`; one that can pass although a part
of it failed (two lines without `set -e`, `pytest | tail`) gets `check_failure_passed_over`.

For [environment profiles](environments.md#what-doctor-checks), `doctor` checks
prerequisites and what can be asked on this machine; `prepare` checks the actual
runtime and the preflight commands inside a container.
A successful `doctor` is not proof that the worker can complete its task.

Use a fresh `trial.output_dir` for each new evaluation or product revision.
It must not be the trial's own folder, and must not hold the task prompt as
`task-prompt.md`: a run saves its own copy of the prompt under that name. Both are
refused with exit code 2 before a run writes anything; `ajx ci --output` is held
to the same rule. A run, a report and `ajx ci` also refuse to replace a file that
AJX did not write, such as another tool's `index.html` or `junit.xml` in a shared
`reports/` folder: name another folder or file, or move that file away. AJX knows
its own files by their content, and `index.html`, `matrix.md` and the saved `task-prompt.md` also when you, an editor or a formatter changed them. A new report replaces its pages; one that you
changed, such as `asks.md` or `matrix.md` with your notes, is kept beside the new
one as `asks.earlier.md` (the next one as `asks.earlier-2.md`), and standard error says so, with what the new page is made from: what you took out of the old one can be in the new one again
([how to take a secret out](artifacts.md#what-an-attempt-changed-in-your-own-folder)). So is a page of an older AJX
when the new one differs. That holds for `digest.md`, `digest.narrator.md`, `journey.md`, the two `*.prompt.md` and `final-message.txt` of an attempt too,
and for `ci-summary.md` and `ci-doctor.txt` of `ajx ci`.
Not for `junit.xml`, the JSON files and what the programs printed: each is written anew, so keep your notes elsewhere. `ajx doctor` says this before a start, for the trial's own output
folder; `ajx ci` checks its `--output` and its result files itself.
Reusing a directory resumes its saved attempt and does not rerun completed work.
Keep the complete output directory as a CI artifact even when execution fails (it holds no file that git
ignores, but all that the agent printed);
it contains the matrix, per-run reports, traces and cleanup results, and what the agent said and its tools printed, as it came (`execute.raw.jsonl`, `execute.stderr.txt`, and joined words in `runner.printed.execute.json`): secrets can be in it. If a task
requires unavailable human input, retain the blocked outcome and describe the
interaction as a gate in its report.

An agent can create the trial with `ajx init --no-input --json`, supplying the
folder, `--product`, `--task` or `--task-file`, worker/reporter choices and repeatable `--check`
flags. Without a task text, `--template` with `cli-quickstart`, `sdk-first-call` or
`api-first-request` writes a first-task shape and one `[[verify]]` check to make
stricter; it does not change an existing trial unless `--force` is given, and
excludes `--task` and `--task-file`.
The answer lists what is still `missing[]` and four commands in `next[]`
(`next_argv[]` has the same as argument lists). `next_when[]` has one entry per
command: `always`, `always`, `unattended`, `person_present`. Run validate, then
doctor, then only one of the last two: `ajx run` when unattended, or the console
when a person is present; `next_note` says the same in words. Then inspect
validation and readiness: `ajx validate --json` carries `warnings[]` (one while
the task prompt still holds the scaffold's `<...>` placeholder) and `advice[]`,
the Best result checklist with a `state` per item (`todo` or `done`) and a `fix` for each item to do.
Missing prerequisites return errors; do not retry them as if the product failed.
`ajx ci` also validates and checks readiness itself, so a pipeline with a
prepared trial can invoke that command directly.

An explicit `--task` is the complete worker prompt and is written verbatim.
`--material` records supplied materials in the trial metadata; include access
instructions in the task text when the worker needs them. Shell command
substitution removes trailing newlines before AJX sees its argument. Use
`--task-file task.md` to copy a nonempty UTF-8 prompt without changing its bytes;
do not also supply `--task`. The output reports the saved `task-prompt.md` hash
as `prompt_sha256` in native JSON output. Existing files are kept unless
`--force` is supplied, and the hash describes the file actually kept or written.

The scaffold writes `timeout_seconds = 900` for the worker; `--timeout` changes it.
When the worker harness enforces a spend cap (today `claude-code`), it also
writes `max_budget_usd = 5` without being asked; for other harnesses the line is
a comment. Supply `--max-budget-usd` to write another positive worker budget.
Enforcement depends on the harness. This does not include reporting costs or
separately launched inner trials; inspect the full plan before approval.

### Check syntax when scaffolding

The native `ajx init` accepts repeatable `--check` arguments:

| Argument | Generated check |
|---|---|
| `--check 'test -s result.json'` | Shell command; exit zero passes |
| `--check 'shell:test -s result.json'` | Explicit shell form |
| `--check 'file:result.json'` | File exists beneath the worker workspace |
| `--check 'http:https://example.com/health'` | HTTP endpoint check |

These are syntax examples, not sufficient verification for every task. If a
task requires correct JSON values, compare the values, not just file existence.
Shell quoting is applied by the calling shell before AJX receives the command.
The annotated [trial configuration](../examples/trial.toml) shows `[[verify]]`
fields for checks authored directly in TOML.

## Interpret the result

`ajx ci` exits 0 only when every cell meets the policy's verified-success target
(default: every attempt). A failed target exits 1; missing, interrupted or
untrustworthy evidence, a worker that did not end well (error exit, signal, time limit) although the checks pass, a doctor problem or a trial without checks exits 4
(inconclusive); configuration errors exit 2, a locked output folder 3, and
cancellation 130 after cleanup. It writes `ci-result.json`, `junit.xml` and
`ci-summary.md` (Markdown: verdict, checks, top asks) in the output folder. When
`GITHUB_STEP_SUMMARY` is set, as in GitHub Actions, it appends the same text to
that file, so the job page shows it. An output reuse or concurrency refusal preserves the existing
result. Result and JUnit write failures return nonzero, and a failed provisional
write prevents execution; a summary that cannot be written is only reported.

Use `ajx results "$AJX_RESULTS_DIR" --json` for what to deliver (per run the
verified outcome, cleanup, report state and top asks) and
`ajx status "$AJX_RESULTS_DIR" --json` to inspect a pipeline's stages.
For a trial using its configured output folder, `ajx console since <trial>` or
`wait <trial>` exposes progress without opening a browser. Honor `trial_error`
and `process.stale_lock`; neither indicates readiness to start.

Resume an interrupted evaluation with the same inputs and `--allow-reuse`.
AJX checks its recorded worker ownership before recovery. If ownership cannot
be established, it preserves the workspace and reports unconfirmed cleanup.
Do not remove state files or change checks to force reuse. Choose a fresh output
folder for a changed product, prompt, check or lifecycle command.

`ajx run` performs an investigation without an acceptance policy. Its exit code
reflects stage and cleanup status; failed task verification can still exit 0.
Use `ajx ci` for an automated product gate, and inspect the evidence and asks
when deciding what to improve.

See [Read AJX results programmatically](artifacts.md) for artifact field paths,
raw transcript decoding, and examples of checking what a passing result proves.

`ajx improve`, baseline regression gates, cost and time limits in the policy, and
bounded automatic improvement loops remain proposals. A before and after is not
one of them: `ajx compare <before> <after>` (native CLI) lists which asks are
gone, still there or new and the measured change. It gates nothing. The Python CLI has no
`ajx ci`, `ajx results`, `ajx compare` or `ADVICE` lines, no `--json` on `init`, `validate`, `doctor` or
`status`, and its `ajx init` has no
`--no-input`, `--check`, `--timeout` or `--template`. For Python plugins, use the Python launcher's `validate`, `doctor` and
`run`, then evaluate planned coverage, verification and cleanup explicitly.
