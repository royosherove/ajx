# Your first console trial: the commands in order

For the coordinating agent. `ajx` is `<skill-dir>/bin/ajx`. Run each command from one
folder. Nothing here calls a model until the user starts the run. Do not research the
product's docs or defects first: what you learn could leak into the task.

## 0. See a finished trial first (simulated, free)

```sh
ajx console demo trials/demo-finished --finished --no-open
ajx console since trials/demo-finished --cursor 0
ajx console stop trials/demo-finished
```

`since` prints a `headline` and, per run, `verified`, `cleanup`, `review_status`, `asks` and
the report `files`. Your own trial ends the same way. Each demo needs a new folder.

## 1. Scaffold the trial

```sh
ajx init trials/my-cli --product my-cli --harness claude-code --task "Use my-cli to export the orders to out.csv."
```

This writes `trials/my-cli/trial.toml` and `task-prompt.md`. `ajx plugins` lists the
harness names.

## 2. Fill the task and one outcome check

- `task-prompt.md`: what a real user would ask, and the materials they would get. No hints,
  no expected problems, no AJX words.
- One check of the outcome the user asked for. Add it to `trial.toml`, above `[reporter]`:

```toml
[[verify]]
name = "out.csv is not empty"
type = "shell"
run = "test -s out.csv"
```

Where the check runs: on your machine (the one that runs `ajx`), after the worker stops, with
that run's fresh workspace as the current folder. So `out.csv` is the file the worker left in
its workspace. `$AJX_TRIAL_DIR` is the folder that holds `trial.toml`. A check runs inside a
container only when it says `location = "environment"`.

## 3. Validate, then check readiness

```sh
ajx validate trials/my-cli/trial.toml
ajx doctor trials/my-cli/trial.toml
```

`validate` must exit 0 and print `verify checks=1`. `doctor` should end with `READY`. Do not
go on while it says `NOT READY`; tell the user what is missing, and show them any `WARNING`
and what the last line says was not checked.

## 4. Hand off to the user in the console

```sh
ajx console trials/my-cli --no-open
```

Give the user the printed link. They review the plan and press **Check and start**. You
cannot see the page. Never start, stop or approve a run for them. `ajx console stop
trials/my-cli` closes the page, never a run. If they approve in chat:

```sh
ajx console start trials/my-cli --plan <plan.sha from since> --quote "<their words>"
```

## 5. Read the results

```sh
ajx console since trials/my-cli --cursor 0
```

Run it before each reply about the trial, with the `cursor` it returned last time. Answer
`messages_for_agent`. The trial is done when `headline` starts with `1 of 1 attempts
finished`; a run's `error` says why it stopped early. Then tell the user, in this order,
from `runs[]`: was the outcome verified (`verified`), did cleanup and reporting finish
(`cleanup`, `review_status`), and the top asks from the file `files.asks`. Point to
`files.report`.

## More

A real small trial to copy: `<skill-dir>/examples/jq-smoke` (two live workers and a reporter: it
calls models). The full guide: `ajx docs guide`.
Planning: `ajx docs briefing`. The console: `ajx docs console`.
