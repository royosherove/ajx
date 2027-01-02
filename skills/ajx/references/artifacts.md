# Read AJX results programmatically

Use `ajx validate trial.toml` to find the configured output directory. After a
run starts, `ajx status trial.toml` reads its live state. The native CLI also
supports `ajx status trial.toml --json`; its `output_dir` and `runs` fields locate
the results. Each run's files are under `<output_dir>/runs/<run_id>/`.

To deliver a finished trial, start with one call: `ajx results trial.toml --json`
(native CLI). It gives, per run, where it stands (`state`), the verified outcome
(`verified`), cleanup (`cleanup`, `cleanup_confirmed`), report completeness as
saved in `run.json` (`review_status`), the first three asks (`id`, `title`,
`status`, `evidence`, `recheck`) and `problems`: what needs attention, such as
a stage still running or an unreadable `asks.json`. It also gives `output_dir`,
`index` and `run_files`: the report file names under `runs/<run_id>/`. It reads
saved files only, makes no model call, and is about 4 KB for three runs.
Without `--json` it prints a short table. Before any run it says `No runs yet`.
Read the files below for everything else: declared outcome, time, tool calls,
tokens and gates are not in it.

Do not infer task success from a process exit code. `ajx run` can complete
successfully while task checks fail. For an unattended acceptance decision, use
the native CLI's `ajx ci` and inspect `ci-result.json` and `junit.xml`;
`ci-summary.md` beside them is the same result as Markdown for a job page or a
pull request comment. `pages` in `ci-result.json` has the digests of `ci-summary.md` and `ci-doctor.txt` as ajx wrote them
last: with another one there, ajx keeps that version as `<name>.earlier.*` before it writes.

## Files and field paths

JSON artifacts carry their own `schema_version` where available. Handle
additional keys, and distinguish a missing field or `null` from zero or false.
An older artifact may lack fields introduced by a later AJX version.

| File | Field path | Meaning |
|---|---|---|
| `run.json` | `run_id`, `ajx_version` | Run identity and producer version |
| `run.json` | `task_prompt.sha256` | Hash of the task prompt actually supplied |
| `run.json` | `agent.harness_name`, `agent.model_id` | Recorded worker harness and model; model can be unknown |
| `run.json` | `task_outcome_declared` | The worker's own result statement, not independent verification. Of a text over 6,000 characters or 200 lines: its beginning and its end, with a line between them that says how much is left out |
| `run.json` | `final_message` | Present when `task_outcome_declared` is not all the worker said: `characters` in the whole text, `file` that holds it (`final-message.txt`), and `earlier_lines` that a worker with plain-text output printed before it (they are in `execute.raw.jsonl`) |
| `run.json` | `digest_checks`, `final_message_sha256` | Digests of the checks part of `digest.md` and of `final-message.txt` as ajx wrote them last: with another one there, ajx keeps that version as `<name>.earlier.*` before it writes |
| `run.json` | `task_outcome_verified`, `verification_scope` | Outcome and scope of the configured checks |
| `run.json` | `checks_with_auth_errors` | When present, checks that hit credential errors: they measured AJX's access, so the outcome beside them proves nothing |
| `run.json` | `review_status` | Reporting completeness; `ready` does not mean the task succeeded |
| `run.json` | `journey_provenance` | Whether the journey was self-narrated or reconstructed |
| `run.json` | `narration_failure` | When present, the fallback's `category`, `message`, and any recorded `stop_reason` |
| `run.json` | `stages` | Stage status strings in the rendered result |
| `run.json` | `artifacts`, `limitations` | Related artifact paths and known evidence limits |
| `run.json` | `reported_extension_inventory` | Available harness inventory fields; these do not prove activation, ownership, or use |
| `run.json` | `report_instructions_visible_during_task` | Unknown (`null`) when instruction visibility was not established |
| `run.json` | `constraints.spending_limit` | Requested task-worker budget in USD; not total trial cost |
| `state.json` | `stages.<stage>.status` | Live stage state, such as `running`, `done`, or `error` |
| `state.json` | `execute.requested` | Requested harness, model, effort, configuration, and auth profile |
| `state.json` | `execute.attempts_at_once` | The most attempts of that call that were at work, with any stage, while this one did its task. The upper limit, `parallel`, when the task was cut off. Missing: an older ajx made the attempt |
| `state.json` | `compose_project` | The name that docker compose gets for the project of this attempt, [see below](#each-attempt-has-its-own-docker-compose-project) |
| `state.json` | `own_compose_worker` | The worker had that name too. Missing beside `execute`: an older ajx started it, and the checks look where it worked |
| `state.json` | `command_values` | Keyed digests of the `[env]` and `[auth]` values that the attempt's commands got, never the values: an owed cleanup is refused with others |
| `state.json` | `execute.error_text` | How a worker that ended with an error began to say why: its last message, else the first line of its error output, with known values hidden or `not kept: ...`. The console shows it. "" when it said nothing |
| `state.json` | `given` | A keyed mark of each secret value that the attempt was given, with its variable's name, never the value or its length. While one is not found in a later terminal, the output of this attempt's checks and cleanup, and of each later attempt's commands (also in `doctor`), reads `not kept: ...`. `given_before`: the same of a try whose `[[preflight]]` failed, with its token. Missing: an older ajx made the attempt |
| `state.json` | `shell_values` | A keyed digest of each variable of the shell that began the attempt, by its name (`values`), never the value, and when (`at`). Owed checks and cleanups wait while one differs that no terminal sets anew. Without `.ajx-console/settings.key` there is no digest (`key` is empty, each value `unknown`), and they wait in every later call |
| `state.json` | `teardown.left_behind` | What docker still had of the attempt after a cleanup that was owed, that docker did not answer, or that the cleanup of an older ajx's attempt cannot be judged. The cleanup is not confirmed |
| `state.json` | `teardown.not_run` | The `[[teardown]]` commands that had not ended well when a person confirmed the cleanup (`--cleaned-by-hand`): they were not run again. In `run.json` their number |
| `state.json` | `teardown.ended_well`, `teardown.each_ended_well` | The `[[teardown]]` commands that ended well at some run of a cleanup that is not confirmed yet, and whether each one did: a removal that is repeated can fail because it had worked |
| `state.json` | `teardown.of_earlier` | The confirmed cleanup is from before the attempt was prepared again, and says nothing about what was made since |
| `state.json` | `preflight_made` | A `[[preflight]]` that uses `$AJX_RUN_TOKEN` was started, and no `[[setup]]`: once its cleanup is confirmed the attempt can be prepared again |
| `state.json` | `docker_seen` | Which containers and volumes were not this attempt's (`theirs`), which its commands made (`ours`), what it met in the stack of another attempt (`met`), and of which trial it is (`trial`): digests, no names; `notes`: why the folder for its notes could not be used |
| `state.json` | `earlier_workspaces` | Folders of this attempt whose `[[preflight]]` failed: docker compose may have named a project after each |
| `state.json` | `shell_led` | This ajx prepared the attempt: variables of your shell with a path into the starting files led to the workspace |
| `state.json` | `older_shell` | Names of such variables, for an attempt that an older ajx began and whose cleanup was still owed. Its cleanup is not confirmed until `--cleaned-by-hand` |
| `state.json` | `starting_files` | How the starting files that this attempt got differ from the record in `input-files.json`: file to digest, `null` for one that was gone, `{}` for no difference. Not there: not known (an older ajx, more files than AJX compares, or one that changed while it was copied) |
| `state.json` | `trial_files` | The same of the files in the trial folder, which the trial's commands can read, at three moments: `before_setup` (only with a `[[setup]]`), `before_checks` and `after_checks`. File to `[digest or null, "changed" or "unsure"]`; `unsure`: a command of the trial may have written it. A moment that is not there: not known |
| `state.json`, `run.json` | `project_folder` | What was added, changed or gone in the folder of the starting files while the attempt's commands ran: `count`, `files[]` (100 at most), `since`, `until`, `quiet` (caches, what an editor leaves and new hard links, not named), `paused` (ajx was stopped in between), `not_looked` (why ajx cannot say), `kept[]` (folders outside the reports that hold what was there before), `no_copy` (`count`, `files[]`: changed or gone, and ajx has no earlier copy; with `in`, ajx did not look: its copies went into that folder, and it worked with another store at the end, as with another `HOME`), `stays` (`why` ajx removed none of its copies, `in` which folder they lie). It changes no verdict. Missing: no starting files, or an older ajx |
| `state.json` | `pages` | Digests of `digest.md`, `digest.narrator.md`, `journey.md` and the two `*.prompt.md` as ajx wrote them: another one means that you wrote in the page. And of `execute.raw.jsonl` as ajx wrote it, or as it was at the worker's end when a plugin writes it |
| `runner.printed.execute.json` | three lines, each with `bytes` and `sha256`; then plain text | How much ajx wrote so far into `execute.raw.jsonl`, into `execute.stderr.txt` and below these lines, and the digest of it. When a file does not begin with that, somebody changed it (or the disk was full). Below: the words that Kiro CLI and Gemini CLI send in small pieces, joined, each text after a line `[ajx: ...]` with its time or its tool, and a line `[ajx: end]` when it was over. As a whole the file is no JSON. `runner.printed.narrate.json` is the same for the journey |
| `state.json` | `execute.output_note` | `true`: the agent sends its words in pieces, so they are joined in that file. When it is missing later, somebody deleted it |
| `telemetry.execute.json` | `left_out` | Texts in the agent's own log that `execute.raw.jsonl` does not have (any more), so the report does not have them. Only when that file is not as ajx left it |
| `state.json` | `output_gone` | `true`: `execute.raw.jsonl` was deleted while `ajx run` worked, and ajx has no copy |
| `project-files` | | The first look at that folder: names, sizes, times and modes, no content. It is there only until the second look |
| `state.json` | `workspace_mode` | The mode of the workspace folder before it was closed for the reports. Owed checks, and a cleanup that starts a container, find it again |
| `state.json` | `image_user_problem` | Docker runner on Linux: who the user of the container is when that one cannot write in the workspace, and the cure; empty when it can. It stands beside a failed or partial verdict |
| `state.json` | `run_dir_mode` | Only while checks of the attempt are owed after a stop, or owed commands run in the saved workspace: the mode of the run folder, which is closed to other users meanwhile |
| `state.json` | `worker_left` | What the worker left running for the checks (`pid (name)`), so that a later `ajx run` can tell whether it was ended |
| `state.json` | `container_began`, `container_left` | When the attempt's container started, and whether something of the worker or a setup still ran in it, for the same question |
| `state.json` | `cell_contract` | The settings of the cell this attempt was made with: `ajx run` compares them with the trial file |
| `state.json` | `execute.argv` | Recorded worker launch arguments, when supplied by the adapter |
| `state.json` | `paths`, `archived` | Original per-run directories and their saved destinations; see below |
| `run.json` | `changed_since_this_run` | When present, files or settings that changed after the run (the verdict is not about today's), or that this is not known because an older ajx made the attempt |
| `verify.json` | `outcome`, `passed`, `total` | Verification outcome (`succeeded`, `partial`, `failed`, `not_run` or `worker_failed`; read as `check_cut` when the `verify` stage in `state.json` is not `done`, because a later check did not finish) and number of passing/total checks. `worker_failed`: every check passed, but the worker did not end well, so they do not show that it did the task |
| `verify.json` | `worker_problem` | Why the worker did not end well (error exit, signal, time limit, interruption); `null` when it exited 0. A file from an older AJX lacks it and can say `succeeded` for such a run: read `ajx status`, or `state.execute` |
| `verify.json` | `check_notes` | What makes a check's answer say something else than it seems to: another attempt's server answered (the check then fails), it can have answered, ajx cannot tell whose server it was, a program that was there before the attempt began can have answered, a server of yours in the starting files' folder listened and a test can have asked it, git could not read the repository (the check then fails), a filter of the repository was switched off, files that belong to the container's user. Each place that shows the verdict then says "N check(s) in doubt" beside it; the verdict stands. The same words stand in the check's `note` and `detail`; how many checks have one stands beside the verdict |
| `verify.json` | `checks`, `checks_with_auth_errors` | Individual check evidence and credential-related problems |
| `verify.json` | `checks_without_program` | Checks that did not find a program they need. Their verdict stands, and may say nothing about the work; `check_notes` has the shell's words |
| `verify.json` | `checks_not_made` | Checks inside an environment that could not be made, or were cut by the end of the container, and checks asked after the cleanup whose answer the cleanup may have caused. They are not failures; `outcome` is `not_run` when no other check failed |
| `measurements.json` | `task_summary.elapsed_seconds` | Task process start-to-stop duration; not total trial duration |
| `measurements.json` | `task_summary.tool_calls`, `task_summary.tool_status` | Observed tool-call count and coverage |
| `measurements.json` | `task_summary.failed_tool_calls`, `task_summary.retries_after_error` | Failures and subsequent same-tool calls according to normalized error signals |
| `measurements.json` | `task_summary.failure_metric_basis`, `task_summary.tool_error_status` | Definition and coverage of those error signals |
| `measurements.json` | `task_summary.tool_results_without_error_status` | Tool events for which an explicit error status was unavailable |
| `measurements.json` | `task_summary.output_tokens`, `task_summary.usage_status` | Observed output-token usage and coverage |
| `measurements.json` | `task_summary.harness_reported` | Adapter-specific facts; fields and availability vary |
| `measurements.json` | `phase_measurements` | Separate task, verification, narration, and reporting windows |
| `matrix.json` | `runs[].check_side` | Where the checks of an attempt in a container ran: in it, or on the machine that ran ajx (`""`: no container, or no verdict) |
| `matrix.json` | `runs[].cleanup_not_confirmed` | Why the cleanup of an attempt is not confirmed, also of one that was stopped or killed before its report (`null`: nothing is open; of a container, `environment_cleanup.confirmed` says it). `index.html` and `matrix.md` say the same; `ajx status` says what is left now |
| `events.jsonl` | `eid`, `kind`, `at` | Normalized evidence identity, event kind, and timestamp |
| `events.jsonl` | `input` | Compact tool-input display summary |
| `telemetry.execute.json` | `events[].input_raw` | Original structured tool input where the adapter captured it |

For example, set the directory to a real run found above:

```sh
AJX_RUN_DIR="ajx-reports/runs/example-r1"
jq '{run_id, task_outcome_verified, verification_scope,
     review_status, journey_provenance, stages}' "$AJX_RUN_DIR/run.json"
jq '{outcome, passed, total, checks_with_auth_errors}' "$AJX_RUN_DIR/verify.json"
jq '.task_summary | {elapsed_seconds, tool_calls, tool_status,
     failed_tool_calls, retries_after_error, output_tokens, usage_status}' \
  "$AJX_RUN_DIR/measurements.json"
```

Inspect `checks` before treating the outcome as proof of a particular claim. A
passing file-existence check proves that the file exists. It does not prove that
the file's contents or a prose explanation are accurate. For factual summaries,
request a structured result and check its relevant values against independent
artifacts or expected output. Preserve the scope of the actual checks when
reporting success.

Stage completion, task verification, report completeness, and confirmed cleanup
are separate decisions. Use live status while a run is active. For saved runs,
inspect the final stage states and any cleanup limitations as well as the task
outcome.

The native status JSON includes `runs[].active_stages` with each running stage's
name, `started_at`, and `elapsed_seconds` when timestamps are available. These
measure elapsed time; they do not predict remaining work or prove that a
long-running model call is making progress.

`ajx run` also prints timestamped stage transitions as state is saved, including
reporting stages. The native CLI sends these progress lines to stderr with
`--json`, leaving stdout as the final JSON result. A stage that remains
`running` needs a later completion or error transition; elapsed time alone
does not establish either.

## Environment and process records

`environment.json` describes preparation and any later environment updates.
It does not contain the worker launch arguments; look in `state.json` at
`execute.argv`. A failed preparation can leave a partial environment record.

| Field in `environment.json` | Meaning |
|---|---|
| `taken_at`, `probes` | Snapshot time and observed platform/tool versions |
| `harness` | Worker name, version and adapter capabilities |
| `product_version_before`, `product_version_after` | Product version probe results, when configured |
| `product_version_outside` | The same command asked in a scratch copy of the starting files when the attempt began: a later run compares its own answer with this one |
| `runner`, `config`, `cache_state` | Runner description and selected configuration/cache behavior |
| `auth`, `task_identity`, `default_aws_identity` | Recorded authentication route and identity probe results; these can contain private output |
| `worker_env_names`, `caller_env_names` | Selected environment variable names, not their values |
| `env_checks` | Configuration checks, observed overrides, collisions, and identity warnings |
| `execution_environment` | Actual explicit-environment report, including backend capabilities; `null` is normal for legacy local runs |
| `agent_configuration` | Explicit agent-profile manifest, when selected; otherwise it can be `null` |
| `environment_cleanup` | Explicit environment release result, when attempted; separate from task teardown |

An absent explicit environment report does not mean the worker did not run.
Likewise, `config = "clean"` describes a requested mode, not proof of a fresh
home directory or restricted filesystem. Check `state.execute.config_isolated`
for the adapter's recorded configuration-isolation result.

Within `env_checks`, `configuration` explains the requested mode and whether
the selected auth route permits config isolation. `shell_startup` records
prepared controls through `configured_env_names` and `unset_env_names`;
`evidence_scope` distinguishes a doctor probe from worker preparation.
`startup_files_read = null` means file reads were not traced. These fields do
not establish which startup files the worker actually opened.
`aws_settings_sources` lists source paths and variable names for effective
AWS-related harness settings, without their values. See
[the briefing reference](briefing.md) for interpreting inherited configuration.

`execute.process.json` has a different purpose: safely identifying and
stopping the worker and every process it started, also during recovery.

| Field in `execute.process.json` | Meaning |
|---|---|
| `version` | Process-control record format version |
| `pid` | Owned process-group leader, which can differ from the worker PID |
| `host` | Host where the process was launched |
| `token`, `socket` | Private control authentication token and endpoint |
| `stopped` | Whether the launcher recorded that the owned process group stopped |
| `descendants` | `none`: the system itself said that no process of the worker is left; `unproven`: AJX cannot say that |
| `left` | Processes of the worker that AJX saw still running and does not end itself (macOS) |

Keep this file private and unchanged; it is not a command trace or a public
report. It may be absent for older runs, or a harness that
never launched a tracked process. Use `state.execute.worker_pid` when available
for the task process, and `state.execute` for its timing, exit and stop reason.
Do not signal a process based only on a copied or old PID; use AJX's recovery
commands.

With the legacy `[runner] type = "docker"`, `runner.image.json` names the image
of the worker and the id it had (`null` when docker did not say it): a later run
compares it with the image behind that name. `runner.container.json` holds the
id of the container AJX created for the worker, and the `DOCKER_HOST` or
`DOCKER_CONTEXT` it was created with (`env`). It exists only while that
container does: AJX removes the container by this id when the worker ends, at
the time limit and on a cancel, then deletes the file. A file that is still
there after `ajx run` ended means the removal was not confirmed; running the
same command again retries it. `state.execute.runner_stop` records the last
result (`confirmed`, the container id, and `status` or `reason`).

Most images run as root. On Linux what the worker makes then belongs to root,
and your checks, which run as you, cannot write there. AJX never changes who
owns the files. It warns in `doctor` and names the cause beside the verdict;
`"--user", "<uid>:<gid>"` in the runner's `args` prevents it when the agent in
the image can work as that user.

`state.execute.runner_problem` says why a worker in a container has no end of its
own: it never started there, its container is gone, or Docker gives no answer.
Its checks are then not made. `state.execute.docker_note` says that the
connection to Docker was lost and ajx waited for the worker's own end; what the
worker printed after the loss is not in `execute.raw.jsonl`.

## Locate files and interpret cleanup

`state.json` records original paths under `paths`. A path's role is determined
by its key, not by its random directory name:

| Key | Role | Usual destination recorded in `archived` |
|---|---|---|
| `workspace` | Task working files | `<run-dir>/workspace`, without what your git ignores (`left_out` in `state.json`), closed to other users of the machine. No command of the trial runs there: for an owed check or cleanup AJX names the command that puts the files back at `paths.workspace` (`first_place` in `state.json` once it was used), and leaves that folder to you: no later command takes or removes it. (`workspace_left` in `state.json` names an original that AJX could not remove; `first_place_mode` is the mode that your folder gets back when the commands in it ended) |
| `workspace_parent` | The folder around `workspace` that lets no other user of the machine in and keeps what a worker makes beside its workspace from other attempts. Missing where nobody else can get to `workspace_root` and you keep files in it, with an environment profile, and when an older AJX made the attempt | No archive entry; AJX removes it when it is empty |
| `config_dir` | Per-run harness configuration directory; actual use depends on adapter and auth | `<run-dir>/harness-config`, holding only the transcript a report is made from; no entry when there is none |
| `cache_dir` | Package-cache directory used when isolated caches are selected | No archive entry; AJX attempts to remove it |
| `home_dir` | Agent home for an explicit environment | No archive entry; AJX removes it (`<run-dir>/agent-home` only when a plugin names a transcript in it) |

Legacy local runs normally have no `home_dir`. Their `cache_dir` is not an
agent home, and creating a `config_dir` does not prove the harness used it.

What is kept of the agent's home and configuration folder: for Claude Code with
`config = "clean"`, the session transcripts of the task and of the narration
(`harness-config/projects/<folder>/<session-id>.jsonl`), which hold what the
agent read, ran and was told. For every other built-in agent, nothing: their
reports are made from the recorded output stream. All else is removed at the
archive stage: sign-ins that `[[setup]]` or the agent made there (`gh`, `docker`,
`npm`, cloud tools, git, kube), other sessions, command history, shell
snapshots, settings, installed tools and caches. To look at those folders, run
with `--keep-workspace`: they then stay under `workspace_root`, sign-ins
included, until you delete them. A check that needs a file from the agent's home
can copy it into the workspace. A Python harness plugin keeps the files that its
`transcripts(ctx)` names, and the `transcript_path` its `normalize` returned.
Folders made by an older AJX keep what they hold, and reports go on reading it.

After archiving, prefer the matching `archived` destination when present;
original `paths` entries can point to moved or removed directories.

```sh
jq '{paths, archived, worker_cleanup, teardown, environment_cleanup,
     archive: .stages.archive}' "$AJX_RUN_DIR/state.json"
```

The cleanup records answer different questions:

- `worker_cleanup.confirmed` is `true` only when the system itself says that
  no process of the worker is left. `status: "stopped_unproven"` means that the
  worker's own process group has ended and nothing more can be proven (always so
  on macOS); `reason` names the processes AJX knows to be still running, with the
  time and, just after the run, the command that ends them; the attempt goes on. `status: "unconfirmed"` means one may still run.
- `teardown.status` summarizes the configured commands that clean up task
  resources; details are in `teardown.json`.
- `environment_cleanup.confirmed` records explicit backend release
  confirmation, when applicable.
- `stages.archive.status` and `archived` describe saving owned directories
  after cleanup, without the rest of the agent's home and configuration folder.
- An archive `error` that says "could not remove the rest" names an agent
  folder that stayed under `workspace_root`. It is not in the reports, and it can
  hold a sign-in: yours, when the message says so. Take that back first.
- An archive `error` that says "the original could not be removed" means the
  copy under the run directory is complete and `archived` points at it; only
  the named original is left (for example root-owned files from a container
  worker when `workspace_root` is on another filesystem, or directories the
  worker made read-only). Make that original removable (`chmod -R u+w`, or
  as the user who owns the files) and run
  `ajx run trial.toml --runs ATTEMPT --stages archive`: AJX
  compares it with the copy and removes it only when the copy holds all of
  it. A recorded copy is never replaced by what is left of the original.
- An archive `error` that says "the original differs from its copy in the
  run folder" means something wrote to the original, or changed the copy,
  during or after the copy (a child process the worker left running, for
  one): a name is missing in the copy, or a file's size, time or link target
  differs. A file dated outside what the report's filesystem can store
  gives the same message. AJX removes neither. Compare the two before removing anything.
- A folder named `workspace.previous-N` (or `harness-config.previous-N`,
  `agent-home.previous-N`) is an earlier copy that held files the newer one
  lacked; AJX keeps it, does not delete it, and lists it in `archive_kept`
  in `state.json`.

An archive marked `done` is not independent proof that every cache, remote
resource, or arbitrary secret was removed. Missing cleanup fields mean no such
record is available. Inspect the relevant results and verify task-specific
resources when that is part of the requested outcome. Archived files and
identity output can still contain private data.

## What is not kept of the workspace

The starting files are copied whole, so a worker finds your `.env` or
`node_modules` in its workspace, and so do the checks and the teardown. At the
archive stage AJX leaves out of the kept copy:

- what git ignores at the place it was copied from, also when the agent or a command
  made it there (a new `.env`, a built `dist/`), and what a `.gitignore` in the
  workspace itself names. A file that git tracks is kept.
- a file of up to 1 MB with the same content as such a file of yours, under any
  name, for example after the agent copied `.env` or renamed its folder; not when a
  file that git tracks has that content too. Ignored
  folders with more than 200 files, such as `node_modules`, are not compared.
- every `.git` folder: its settings can hold a sign-in, and its history an ignored
  file that the agent committed.
- `gha-creds-*.json`, which Google's sign-in step for GitHub writes.

When git ignores the folder of the starting files itself (a trial in an ignored
`trials/`), that rule does not count; the rules for names in it do.

One line of the run names what was left out, and `left_out` in `state.json` holds
the whole list. To keep everything, outside the reports, use `--keep-workspace`.
Such a workspace, and one of which an older AJX did not note whether you asked for it, stays where it is
in every later run of that attempt, which names it. Only an archive without a cleanup,
`ajx run trial.toml --runs ATTEMPT --stages archive,render`, moves it into the reports; what is listed above is then deleted, but for what you changed (see below).

- `--stages verify` is then refused for that attempt: without those files a check could
  give another answer. A teardown that is confirmed is not repeated either.
- While a check or the teardown has not finished well, the workspace stays under
  `workspace_root`, because they may need those files. The archive stage says so
  as an error; `--stages teardown,render` (or `verify,render`) then finishes the archive too.
- What you change or add in a workspace that waits, among the files listed above (a mended
  `.env`, a commit in `.git`), is not deleted then. AJX moves it to `<workspace>-changed`, closed
  to others, and `status` names that folder until you delete it (`workspace_changed_in` in `state.json`). When something of that
  name is there that is not a folder of your own closed to others, the folder is `<workspace>-changed-1`, and so on. It gets a `.gitignore` that
  has git leave all of it out, unless one of yours is there or git tracks a file of the folder. An ignored folder goes there
  whole when one file in it changed. AJX compares names, sizes and times (`workspace_seen` in
  `state.json`), which it noted when its last command ended, so what the teardown itself
  writes does not count, nor does what you change while a command of AJX runs. A program that still runs there between two commands does. Of a workspace that an older AJX or a killed one left,
  at whatever moment, all of these files are moved: AJX cannot tell.
- An attempt that was killed in its preparation can be prepared again in a new folder. The old folder stays where it is, and the
  next run names it once. The same holds for a copy of the starting files that was not finished. You delete such a folder.
- When the container of an environment profile is gone before its teardown ended well, a retry
  fails and the workspace stays. `status` prints the command for after you cleaned up by
  hand; `--stages release,render,archive` gives the teardown up.
- When git cannot be asked, for example because it is not installed, the whole
  workspace stays there, and a line says so.

What the agent printed, or wrote into a file of its own, is not found this way.

## What an attempt changed in your own folder

A tool in the workspace can still find your project by its full path and write there. ajx
keeps your files as they were before the first command of an attempt. When one is changed or
gone afterwards, `run`, `status` and the report name it and say what to do:

| What happened | What ajx says |
|---|---|
| it is gone, and nothing stands in its place | `ajx put-back <folder>`, with the folder written out. It makes again what is gone and never writes over anything, also when you type it twice or later |
| it is changed, or something else stands there now | where its earlier version lies. You decide which one to keep |
| it is a database (SQLite, DuckDB, LevelDB), or a new file that it keeps beside itself, such as `app.db-wal`, came | which files to move away and which to copy back, before anything opens it. They belong together |
| a branch, a tag or a stash was deleted, and no branch or tag leads to its commits now | its name, its commit, and the one `git` command that names it again; also when there is a new branch of that name. A popped stash is told too, for its work then stands only in your files, and an earlier version that you copy back takes it out again. A stash is not told when its work stands in a commit, or in files that were written after ajx told of it and of which ajx names no earlier version, of this or another attempt; the same of its staged part, which only `git stash pop --index` brings back. When you deleted it yourself: delete the folder that ajx names, and it says no more of it. When the repository lies elsewhere (your project is a worktree, or a part of a repository), only what was made or checked out in your project's folder counts, for others can work there too |
| a version of a file that was only staged was dropped, as by `git reset`, and stands in no file and no commit | the file, and the `git tag` command that keeps this version under a name such as `staged-1a2b3c4`. It never touches what is staged now, whenever you type it. `git show staged-1a2b3c4` prints the version; `git tag -d staged-1a2b3c4` removes the name. When a newer version was staged or committed in its place, ajx says nothing, unless something else is gone too |
| two attempts wrote to the same file or database | one set of steps for both: all copies, the newest first. The last one is from before the first loss. Take a file from one place only |
| the copy is not in the store any more | the name, and `ajx put-back` ends with exit code 1. ajx keeps a list beside the copies; for a folder without one, from an older ajx, it says that it cannot tell |
| it is gone and ajx never had a copy: an installed `node_modules`, a tool's cache, a file that is written all the time, what is too large | the name, and how many files. `ajx put-back` does not say "All that ajx named is back" until something stands there again |
| the repository of a lost branch, stash or staged version is not there now | that ajx cannot look. The record stays, and `ajx status` prints the command once the repository is back |

A repository (`.git`, `.hg`, `.svn`, `.jj`) is one thing: it comes back whole when it is gone, else you decide.
So is a repository inside `.git`: the clone of a submodule, or what git knows of a worktree. Any other file that is gone from `.git` is
told and comes back too, but for what git removes by itself. When your project is a worktree or a submodule, its repository lies elsewhere:
ajx keeps no copy of that, and says when it is gone.
ajx does nothing of this by itself: you may have changed the file yourself.

The console shows it first in the attempt's card on Live and Results and at the top of Plan. A run in a fresh output
folder gets your project as it is then, so `run`, `status`, `results` and the console go on saying it there,
until all is back or you delete the folder with the copies that they name.
When the project's folder is not where it was, for example after a rename, `ajx put-back` makes no folder there, brings back nothing and says what to do.
A folder that the attempt itself deleted is made again.
The copies belong to the very folder that they came from. When another one stands at its path, such as a clone or another project, ajx puts nothing into it, and says where the copies lie, in a folder that is closed to other users and that git leaves out. From there you take what you miss yourself. ajx prints no command for that: beside newer files a database or a repository of two times does not work, and in another folder git can take a file that it ignored in the project. This is also so when you cloned or restored the project anew.
`ajx put-back` leaves the copies there and says so: delete them before you go on with your work, else it counts as a change.
When ajx is killed before it could look, the next `ajx run` of a trial on that project looks first, also when the reports are gone or
the trial has a new output folder. In a new one ajx also names each cleanup that the killed run still owes, with its command.

### Your own files among the reports

An `output_dir` or `workspace_root` can be a folder that you had before, and you can put notes into `ajx-reports/`. ajx looks at each file
there that it did not write itself, and keeps it like any other file of your project. New files there are not named.
A folder in `runs/` counts as an attempt when ajx's `state.json` is in it, whatever its name is: your own `runs/exp-r1` is yours.
`run`, `status`, `results`, the reports and the console leave your folders in `runs/` out. An attempt that lost its `state.json` is no folder of
yours: when the trial plans it, or when a file or folder in `NAME-r1` has a name that ajx gives (`report.html`, `workspace`), ajx says so and starts no worker.
A folder without any file but a `.gitignore` or what a desktop leaves (`.DS_Store`), as after `rm -rf runs/NAME-r1/*` or after `git checkout` of a branch without it, is an attempt that has not started: the next `ajx run` makes it. After a kill ajx asks first (below).
Of one that the trial does not plan it says which folder to move out of `runs/`; the finished attempts stay as they are.
What another `ajx run` at work takes away or writes anew itself is not named.
What the workspace gets of them is in the skill, under "What the fixture copy leaves out".
What it wrote for other trials, or for earlier runs in another output folder, it keeps too, and names only what is gone: a clone or a
second name costs no room. Of the workspaces that lie with those reports it keeps the first 5,000 files; it names the rest when it is gone, and has no copy.
A page (`.md`, `.html`) of another trial in which you wrote is named when another version stands there after the attempt, but not `task-prompt.md`, `digest.md`, `digest.narrator.md` and the two `*.prompt.md`. A change that you made in another report of it is not.

### Reports that a later attempt deletes

The reports of an attempt are paid for and cannot be made again, and a command of a later attempt can delete them, as `git clean -fdx` does
when the trial lies in your project. So ajx keeps copies of them, by one rule:

1. **While `ajx run` or `ajx ci` works**, what it wrote holds: what something else deletes or replaces in the output folder is put back, the other version goes to `replaced/`, and your own words in a page are kept or named. There is no copy of what you write in a page while the run works.
2. **When it has ended**, by itself or by a stop, its copies go, but for an owed cleanup, and the folder is yours: every command tells what lies there and nothing else.
3. **After a kill**, or when something could not be put back, the copies stay until the next run. While something of them is missing in the folder, or another attempt or an older record stands there, ajx asks: no command starts, counts or hands out anything until you chose.
4. **An attempt that owes its cleanup** leaves a copy apart. When the folder does not hold that attempt any more, `run`, `ci`, `status`, `results` and the console name the cleanup and the command that does it from that copy.
5. **A copy apart** gives no verdict, no report and no count, and never comes back into the folder. Before a start that pays for that attempt again, a NOTE says where the copy lies. Only the very trial folder that the attempt was made in hears it, at whatever path it is now. One that was copied anew hears nothing: it looks like any other copy.

A command that only looks (`status`, `results`, `report`, `compare`, `export`, `doctor`, `validate`, the console's page and `since`) deletes and moves nothing in these copies, whatever folder you give it. Only these drop one:

| Who | What goes |
|---|---|
| `ajx run`, `ajx ci`, at the start and at the end | the copies for work, by 1 to 3. What still owes its cleanup, or is of another trial, goes apart |
| `ajx run` or `ajx ci` that confirmed the cleanup of an attempt | the copy apart of that attempt, no other one |
| the next `ajx run` or `ajx ci` after 90 days | copies apart, and copies whose output folder is gone |
| you | the folder that a line names |

| You see | What to do |
|---|---|
| `reports of it are gone`, `another attempt stands in its place`, `it is gone from ..., or an older one stands there`; exit code 2, of `status` 1 | nobody knows whether you or a command did that, so choose. `ajx put-back <copy>` brings back all that ajx has and moves what stands in the place to `replaced/`. For what you do not need: the printed `rm -r <copy>`. While its cleanup is owed the question names the cleanup first, and waits with the `rm` |
| `The attempt NAME-r1 of ..., which is not in ... any more: its cleanup is not confirmed` | type the command that stands there. It works in the copy, never in your output folder, and the copy goes when the cleanup is confirmed, or after 90 days. Or remove yourself what the attempt made, and add `--cleaned-by-hand`. When you changed `trial.id` or `trial.product` since, put them back for that command |
| `ajx keeps its reports in ... for 90 days` | plain `ajx ci` ordered new attempts in an empty folder, or another trial began there, after an ajx was killed. Nothing to do: no command deletes it before. Delete that folder when you do not need it |
| `NOTE the reports of NAME-r1 are gone ... ajx has no copy` | said once, by the run in which it happened. Later the attempt counts as one that never ran |
| `ajx cannot tell from which files these attempts were made` | they began before `input-files.json` was made, so git, a copy or a move put them there. They count. To be sure, delete them and run again |

Good to know:

- **What ajx keeps belongs to the very folder that holds the trial file**, not to its path. ajx knows that folder by its number on the disk and the time it was made. So after a rename or a move on the same disk nothing changes: the same question, the same `ajx put-back`, and the reports come back where the folder is now. Only a cleanup that needs the old path says which folder to move back first. The copies of the folder that had this path before stay untouched, and no command here brings them in, deletes them or ends their worker.
- A clone, a copy or a folder that git made anew at the same path looks the same to ajx. When ajx was killed in the first one and this folder lacks those attempts, `ajx run` starts nothing and says what there is and where. In a clone set a new `output_dir`. When the folder is the one that the reports are of, only made anew, type the printed line: `echo <this folder> > ~/.local/state/ajx/kept/<id>/here`. It means "this folder is the one that stood there", and holds for this folder only. Said in the wrong folder, that one gets the reports and the cleanup of the other, which hears of them no more; nothing is deleted, and deleting the file `here` before the next command takes the word back.
- **Before each start ajx looks through all its copies.** When one is an attempt of this trial that this run would pay for a second time, or a cleanup that is still owed, and this folder can be the one that it came from, a NOTE says so before the start: what ajx has and where, a worker that still runs, and the way back. `run`, `run --dry-run`, `status`, `results` and `doctor` print it. ajx starts all the same. So it is after a new `output_dir`, or a move to another disk that kept the change time of the trial file or the prompt.
- Two trial files with one `id` and one `output_dir`, as in a clone with a full path in it, share the results. When one was stopped and its results are gone, the other starts nothing: the line names the first trial. Set a new `output_dir`.
- No word comes for a copy, a clone or a worktree while the first folder stands, for a fresh checkout at another path, for another trial, or for a changed prompt or cell. So ajx cannot see an attempt again when its folder was deleted and you go on in a copy or a clone of it at another path: finish it before you delete the folder.
- `git checkout .`, `git stash`, `git pull` and `rm` after `ajx run` has ended are your own acts. When git brings old attempts with their old `input-files.json`, the commands say CHANGED SINCE if a file is another one today.
- ajx tells another attempt by the times and the `run_token` in `state.json`, and while it works or after a kill also by the times and the outcome in `verify.json` and the task window in `report.html`. When only other files are changed, such as `asks.json`, it does not see it.
- **For the `workspace` and the raw output a copy helps against a deletion only.** It is a hard link there and has the same bytes: when a command empties or rewrites such a file, both change. The other files have copies of their own, up to 10 MB each. When the store is on another disk, ajx copies up to 100 MB; the rest has no copy.
- An attempt that comes in while ajx works on others (`--cells`, `--runs`) goes to `replaced/<attempt>-<random>`: it was not made from the files that this run has on record.
- Of an attempt whose archive stage is not done, as with `--keep-workspace`, only the files that ajx itself writes have copies, for a sign-in can lie in its folder. Put your notes beside the attempts, not in such a folder. The folders of ajx's own report calls (`*.reporter`) and `host-environment` never have copies.
- **To take a secret out of a finished attempt's reports**, take it out of every file that has it, best while no `ajx run` works. The pages are made from the other files of the attempt
  (`execute.raw.jsonl`, `events.jsonl`, `telemetry.*.json`, `asks.json`, `journey.md`, `digest.md`, `run.json`, `state.json`, `verify.json`), so a page that you cleaned alone has it again when you have it made anew.
  This names the files that have it, the agent's own log and the console's journal (`.ajx-console/actions.jsonl` in the trial folder) too. Search for its first signs and for its last ones, about eight of each:
  of a long output only the beginning or only the end is kept, and the cut can go through the secret. Type parts in plain letters and digits, as a shell remembers what you type, and as other signs are written in another way in the JSON files (`ü` as `\u00fc`, a quote as `\"` or `\\\"`):
  `grep -rlF -e 'first-signs' -e 'last-signs' '<output folder>/' '<output folder>/runs/' '<trial folder>/.ajx-console/' ~/.claude/projects/ ~/.codex/ ~/.kiro/ ~/.local/share/kiro-cli/ ~/.gemini/ ~/.local/state/ajx/`.
  Type each folder in quotes with its full path: without quotes a folder with a blank in its name is not searched, and in quotes `~` does not count. When one of these variables is set for `ajx`, search its folder too: `"$CLAUDE_CONFIG_DIR/projects/"`, `"$CODEX_HOME/"`, `"$XDG_STATE_HOME/ajx/"`. And add each folder that you gave to `ajx export --dest`.
  Type each `/` at the end: without it `grep` can pass by a folder that is a link, as `runs/` can be. So it can name a file twice.
  A folder that is not there gives a line `No such file or directory`; that is no fault when the line has the whole name of a folder that you do not have. Where the secret was cut, a piece of it stands without the rest: look at the place in each file, and take out all that is left of it.
  Of a long secret a piece of the middle can stand alone. For a key file, search for each of its lines: `-f <key file>` in the place of the two `-e` (a copy of it without empty lines, for an empty line finds every file, and without Windows line ends: `(umask 077; tr -d '\r' < <key file> | grep -a . > lines.txt)`; delete that copy at the end). For a long one on one line, add an `-e` with eight signs for every 200 of it.
  Kiro CLI and Gemini CLI send what the agent says in small pieces, so in `execute.raw.jsonl` a word can stand in parts that no search finds. ajx keeps the joined words in `runner.printed.execute.json`, from the first piece on. Take the secret out there: a report made later has these words as they stand there, and does not join the pieces again. The pieces stay in `execute.raw.jsonl`, and in the same way in the raw files of ajx's own calls: `narrate.raw.jsonl`, and `reconstruct.raw.jsonl`, `extract.raw.jsonl` and `synthesize.raw.jsonl` when such an agent is the reporter. So do not hand any `*.raw.jsonl` on. When you change them in place while the agent speaks, what was not over at that moment is left out of the report: the text that it is saying, and the output of tools that had not ended, as more of it can end the word that you took out. The same when your editor was opened in the middle of a text and saves later. Finished texts and later ones stay. In a changed file a text without its line `[ajx: end]`, as after a kill or of a tool that never said it was over, does not count. ajx sees the change by the size and the time of the file, so not one with a text of the same length within about 10 milliseconds of its own writing: then a word that the agent was just saying can be there. The same with a change in the few milliseconds in which ajx writes the whole text of a tool that is over. So search once more after the run. And do not save an older copy of the file over your change: it looks untouched, so when `kill -9` stops ajx before the agent says more, a report joins the pieces again.
  When you take a word out of `execute.raw.jsonl` alone while the journey or the report is being made, the events and what was made from them still have it: a line before the pages are made says so, with the `grep`.
  An attempt that an older ajx began has no joined words: search again after the next `ajx run`, and take the secret out of what is named then. A harness plugin that joins pieces by itself has none either, and one that is built on ajx's Kiro CLI or Gemini CLI adapter but writes `execute.raw.jsonl` itself sets `says_in_pieces = False`.
- **The agent keeps a log of its own outside of ajx**, and ajx never cleans it: Claude Code in `~/.claude/projects` (but with `config = "clean"` in `harness-config` of the attempt), Codex in `~/.codex/sessions`, Kiro CLI
  below `~/.kiro` or `~/.local/share/kiro-cli`. Where it lies can change with the agent's version; for other agents see their own documentation. With Claude Code ajx makes the report from that log. When you changed or deleted `execute.raw.jsonl`,
  a report takes from the log only what that file still has, and a line names the log with the command that deletes it. When you changed that file, `execute.stderr.txt` or the joined words, the agent is not asked for its journey, as its session can still have what you took out: the reporter tells it from the digest.
  The stage `normalize` makes only `telemetry.execute.json`, `events.jsonl` and the digests anew, and without that log not whole: keep them when you delete it. The journey, the asks and the pages of before stay, with what you took out: the line names them, a `grep` that finds what still has it, and the stage `render`, which makes the pages anew without a model call.
  ajx notes in `runner.printed.execute.json` how much it wrote into these files and the digest of it, with each line, so it also sees a change made in the file while the worker works, and after a kill. When your editor makes a new file (`sed -i`), or you delete the file, while ajx works, ajx puts its own one back: do it again then. A harness plugin that rewrites the file after the agent's call looks like such a change. What the worker prints later goes to its old place in the file: after a shorter text the next line is lost for the report.
  An attempt that an older ajx began and a kill ended has no such note. There the time of the file tells: a change within a second after the last line, one before a later line, one that keeps the old time, or a file emptied within 5 seconds after the start is not seen,
  and a copy (`cp -r`) looks changed too: its report is whole when nothing was taken out, but the reporter tells the journey.
  ajx cannot keep a secret away that the agent reads again by itself in a new attempt.
- **When ajx put its own file back over your change, it goes on saying so.** The names of these files (no word of what was in them) stand in `cut-again.json` in the output folder. `ajx run`, `status`, `report`, `export`, `results`, `ci` and the console name them until you delete that file. ajx does not know what you took out, and pages that were made meanwhile can have it too:
  so take it out again with the `grep` above, until it names no file. Then delete `cut-again.json`, and also when nothing was to be taken out, as after a `git checkout`. Do it when no `ajx run` works: one that works puts that file back.
  `git clean -fd` between two runs deletes it too when it is not in git, also when the reports are and stay: then nothing says it any more. So commit it with them.
  When a command deletes the whole `runs/` folder during a run, as `git clean` does, ajx puts back the reports as it had them before, also without what you took out until then. The NOTE of that run says it, and later only `ajx export`, as nobody may have taken anything out. The same after `ajx put-back`.
- **What you took out of one page only:** `ajx run` and `ajx ci` leave a page of a finished attempt as it is, unless its verdict changed. `ajx report`, or a stage that you name, makes it anew from the files above: yours is kept as `<name>.earlier.*`, and the line says so.
  `ajx export` copies the page that is there, and says so (when the checks have another verdict now than such a page, it writes nothing and names the command that makes the pages of this attempt anew); `export --ask ... --format issue` is made from `asks.json` and `events.jsonl`, never from `asks.md`.
- When you change them during a run, what you wrote stays; when git also puts another verdict there in that run, ajx's reports come back as they were, with the secret, and the line that says so tells you to do it again. A copy apart has the reports as they were, and so has the store after a kill until the next run: `~/.local/state/ajx/kept/<id>/apart` and `.../reports`. Delete them when the secret has to go at once, after the cleanup that is named there.
- `runs/` in the output folder can be a link, for example to a larger disk. ajx puts reports back through it when it was there before the run began. It never goes through a link that came later.
- `index.html` and `matrix.md` are written at the end only, so while ajx works they can show what git put there. There is no copy of your notes in them.
- It takes time when many attempts lie there: beside 40 finished ones about 1 second for each `ajx run` with the Go `ajx`, 2 to 5 with the Python one.
- An `output_dir` outside your project is safe from a tool that cleans the project.

### Where the copies lie

- The copies lie in `~/.local/state/ajx/kept` (`$XDG_STATE_HOME/ajx/kept` when that is set to a
  full path), never in the reports. Only you can read them. They can hold secrets, such as `.env`.
- Without a loss they are gone when `ajx run` ends. Else only what was changed or removed stays:
  until the same bytes stand in your folder again when a new `ajx run` starts, or until the reports are gone and 90 days have passed. When an ajx was killed and nobody was told of the copies, a run says so then, and they stay 90 days more. After a rename ajx knows the project's folder by its number on the disk: after a kill the next `ajx run` finds the copies and they come back into the renamed project, and of an earlier loss it names the place of the copies until the files are back or you delete them. The 90 days are the same.
  When ajx could not look to the end, all copies stay, and it says where they lie. To remove them at once,
  delete that folder while no `ajx run` is at work.
- On APFS, xfs and btrfs they take almost no room. Elsewhere ajx copies up to 2 GB, small files
  first. What it can keep no copy of, it says before the first command.
- It takes time once for each `ajx run`: for 10,000 small files 3 to 5 seconds on an Intel Mac, under
  a second on Linux. Files written a moment before can take longer.
- Not kept: caches, what editors leave (`.DS_Store`, `a~`, Vim's `4913`), an installed
  `node_modules`, the packages of a virtual environment, folders with a `CACHEDIR.TAG`, files outside the project that no link in it leads to.

## Git and the output folder

A run can keep secrets in its output folder, such as what the agent printed. So AJX
puts a `.gitignore` into the folders it makes itself, and `git add .` takes
nothing out of them: the output folder and the console's `.ajx-console`. When the
output folder was there before AJX, AJX adds none to it. The attempts
(`runs/<run_id>`), `synthesis` and `share` in it get one each, which comes back first when a command of the trial deletes the reports; the pages beside
them (`index.html`, `matrix.md`, `matrix.json` and the like) stay open to git,
and they can quote what the agent said: read them before you commit them. An
`ajx-reports` folder counts as made by AJX.

To commit reports, delete the last line (`*`) of that `.gitignore` and keep the
file; look for secrets first. AJX never changes a `.gitignore` that is there. It
also adds none when git already tracks attempts in the output folder or in one
beside it (`state.json` and `run.json` of a `runs/<run_id>`): new ones stay
open to git as before. A file of your own that git tracks there, or a page such as
`index.html`, opens nothing: git keeps what it tracks, and new attempts stay out.
To commit one file more, use `git add -f`.

Many of your own test tools do not read that `.gitignore`. `pytest`, `node --test`, `vitest`, `jest`, `mypy .`, `eslint .`, `tsc` or a formatter such as `prettier`, started without
a path, can also take the files of the workspaces that AJX saved under the reports, and go red for them. Leave the report folder (`ajx-reports`) out in
the tool's own settings, or set `output_dir` to a folder outside your project.

Where git takes new attempts, `validate`, `doctor` and `run` say so before the
start, with the command that keeps new ones out. It changes nothing that git
tracks already.

The same holds for a `workspace_root` that AJX makes inside a repository: git
leaves out the agent's home and configuration folders there. It does not leave
out the workspaces, because the agent's own git commands would then see nothing.
No new attempt starts there (see below); this is for attempts that are there already.

## Keep the workspaces outside your project

The worker, the checks and the cleanup start in a folder below
`trial.workspace_root`. Many tools look for their project in the folders above:
`docker compose down -v`, `npm run` or `cargo clean` in a workspace inside your
project would find your own containers, scripts and files. So AJX starts no new
attempt when `workspace_root`, with links followed, lies in one of these, or in any
folder below:

- the folder of the starting files (`task.fixture_dir`);
- a git repository, also one that has nothing to do with the trial;
- a folder with a compose file (`compose.yaml`, `compose.yml`, `docker-compose.yml`,
  `docker-compose.yaml`), `/tmp` and your home folder included, unless the starting
  files have a compose file of their own;
- a folder that holds the trial or its starting files and a project file
  (`package.json`, `node_modules`, `pnpm-workspace.yaml`, `Cargo.toml`, `go.work`,
  `go.mod`, `pyproject.toml`, `pytest.ini`, `justfile`, `Taskfile.yml`, `Rakefile`,
  `Vagrantfile`, `Pulumi.yaml`).

`ajx run`, `ajx ci` and `ajx validate` then end with exit code 2 before anything
runs, and `ajx doctor` says NOT READY. All of them name the file or the folder that is
the reason, and a place that will do when one of the usual ones does. When a container engine shares only your home
folder, take a folder there that is in no project, such as `~/ajx-workspaces`.

- A project file gets only a warning when nothing of the trial is in its folder, when
  the starting files have a file of that name, and in your home folder, `/tmp` and other
  shared folders: `npm install` in a workspace without a `package.json` lands in the
  folder of the one above. Any other file (a PDF, an archive, a script) means nothing.
- Your home folder, a temporary folder and `/` may be git repositories.
- With a container profile (`backend = "container"`) and no command with
  `location = "host"`, nothing starts in the workspace on this machine, so any
  `workspace_root` will do.
- When a compose file appears above a workspace later, no check and no cleanup starts
  there, and no new attempt, unless the workspace has a compose file of its own at its
  top. AJX names the file: move it away and run the same command again. When the files
  are in the reports by then, that names the command which puts them back first.
- Attempts that an older AJX made in such a place keep their folder. `ajx run` ends a
  worker that was left and finishes the report, but starts no worker, check or cleanup
  there any more. When a cleanup is owed, it says so: remove yourself what the task made,
  then type the command it names (`--cleaned-by-hand`). A verdict needs a new
  `output_dir`. After you change `workspace_root`, new attempts start in the new place.
- `ajx doctor` and `ajx ci` try each `[[preflight]]` in a temporary folder. When `TMPDIR`
  lies in such a place, they take `/tmp` or `/var/tmp`.
- AJX does not see a project that has none of these files and no git repository.

## Each attempt has its own docker compose project

`docker compose` works on the project of one name, and `docker compose down -v` removes all of it.
In a workspace that would be your own project when something fixes the name: a
`COMPOSE_PROJECT_NAME` in your shell, in a `.env` file or in the file of `COMPOSE_ENV_FILES`, a `name:` in the compose file, or
a compose file in a subfolder (`docker/compose.yml` is the project `docker` everywhere). So AJX sets
`COMPOSE_PROJECT_NAME` for every command of an attempt that runs on this machine, to the name of
the attempt's first workspace folder: the name that compose takes there when nothing is fixed. It is in `state.json` as
`compose_project`.

`ajx doctor`, also the one in `ajx ci`, runs each `[[preflight]]` under a name of its own (`ajx-doctor-...`, another one each time).
After them it removes the containers, networks, volumes and images of that project, so that the run finds its ports free.
It does the same when a preflight failed, and after Ctrl-C. When docker still has a container of it, doctor is `NOT READY`. It prints the command that
removes what is left. A volume with a `name:` of its own in the compose file stays, for your data can be in it. A stack under a name that the trial sets, and what `docker run` starts, stay as they are.
A docker that does not answer costs doctor 10 seconds once, then one second for each further group of cells, and it says so. Docker is not asked when every `[[preflight]]` is only `test`, `[` or `command -v`.

A container that runs as root can write files into doctor's temporary folder that only root can remove (`./pgdata` of a database). They do not change the answer:
doctor names the folder, which can hold copies of your starting files, and prints the command that removes it.

- A name that the trial sets (`[env]`, a cell's `env`, `[auth]`) stays. Attempts then share that project, with your own of that name too.
- Containers are named after the project. A check that asks for `shop-db-1` finds yours, or none:
  write `docker compose exec db ...` in place of `docker exec shop-db-1 ...`.
- Compose files in two folders are one project under one name. When both have a service of the same name, the second `up`
  replaces the container of the first. AJX says so before the start for the top folder of the starting files and the folders
  right in it; it does not see a compose file deeper down, or one that the worker makes. Set
  `COMPOSE_PROJECT_NAME = ""` in `[env]`, and compose takes the name from each folder or file again: a project of yours with
  that same name is then in reach of a cleanup.
- A command that asks a stack of yours that runs already, such as a check with `docker compose exec db ...`, does not find it.
  To use that one, set its name in `[env]`: `COMPOSE_PROJECT_NAME = "shop"`. Then the whole trial works on your stack, a cleanup
  `down -v` too.
- A command can still drop the name: `sudo docker compose` (write `sudo -E`), `-p`, and a script or Makefile that sets its
  own. Where no name is fixed, compose then takes that of the workspace folder, and nothing of yours is in reach. Where one is
  fixed, `down -v` deletes the data of your own stack of that name. So `ajx validate`, `ajx doctor` and `ajx run` say before a
  start where a name is fixed: a `name:` in a compose file, a value of `COMPOSE_PROJECT_NAME` in a file of settings, script or
  Makefile, `-p`, and a compose file in a subfolder, which has the name of its folder. They look three folders down, in files up
  to 256 KB. Text in source code (`tasks.py`, `reset.js`, a Rakefile, and any file four to six folders down) tells too little: there
  ajx takes a name that looks like one of docker compose (after `-p`, `--project-name` or `COMPOSE_PROJECT_NAME`), and asks docker whether it has containers or
  volumes of that project now. If so, a console asks before it starts. Docker is only asked. Without an answer in two
  seconds AJX says that it cannot tell and which files to look at, and a console asks too. It prints such a name only when docker has that project: what stands after `-p` can also be the password of another program. When docker does not run, nothing is said. What an attempt made does not count: a container by its folder, a volume by the time in which a command or the worker of an attempt ran. A name in a variable is not found. A path in a command to a compose project outside the starting files is not looked at.
  Where such a name is there and a script, a Makefile or any other file works with docker, AJX cannot tell which name docker gets.
  The line then says where to look, and the console starts nothing before you accept it. For
  a compose file in a subfolder that holds only where `sudo docker compose` is used.
  A `container_name:` is not changed either.
- While the commands of a trial run on this machine, a small script of ajx stands before `docker` and `docker-compose` in their `PATH`. In a `[[teardown]]` it does not
  run what would remove or stop a container, volume or network that is not of the attempt, however the command came to its name: a constant, a Makefile, `npm run`, `xargs`. In a
  `[[setup]]`, a `[[preflight]]` and a check it does so for `docker compose down`, `rm`, `kill` and `stop`. The command fails with one line that names the things, and
  the cleanup is not confirmed. All else goes to docker as it was typed. `docker compose` itself says what it would do (`--dry-run`, 0.1 seconds).
  Yours is what docker had before the first command of the attempt, also when a check starts it anew, and what came while no ajx worked on the attempt: after a try that stopped in a `[[preflight]]`, between `--stages` in parts, after a kill or a cleanup that failed. That holds also when the cleanup does not name it (`docker network prune`, `docker ps --filter ... | xargs docker rm`), and when docker was off for a moment. It holds too for what you make while a `[[preflight]]` waits that then fails. What the trial's own commands had made by the end of the ajx before, and what its worker made while it worked, still goes, also when ajx was killed and the worker went on to its own end. Held and named are: what `ajx doctor` made since, what a command that was left in the background made after the end of ajx, what a setup, a preflight or a check had just made under a fixed name when ajx was killed (`kill -9`) in that same command, what a setup made by `sudo docker` or a full path when ajx was killed later, and what a worker made under a fixed name when ajx was killed and the worker had not ended by itself before the next `ajx run` (it still worked, or the whole machine went down): you can have made it since. What docker had before the attempt is yours also in each later attempt, whatever trial it is of and whatever became of
  the reports: each attempt that works with docker notes what was there before it, as digests without names, in `~/.local/state/ajx/docker` (`$XDG_STATE_HOME/ajx/docker`). What an attempt
  made by its setup or check commands and left is removed by the next one as before. What its *worker* made and left under a fixed name (after a kill, or a cleanup that failed) is held by each later attempt, of the same trial and of another one, also while its stack stands, for nobody can tell it from yours: the line says so, says how to look, and has one `docker` command that removes it. After that, and the `ajx run` command behind it in the line, the next attempt is clean. Two things that *another trial* left are held too: a volume without a container, and a container of plain `docker run`. You can have used them since: look, and remove them yourself as the line says when you did not. The same trial is the same `trial.toml` in the same place with the same `id` and `product`, also with a new `output_dir` beside the old one: what its commands left goes. A volume or network that a *worker* made by plain `docker` words or under a compose name of its own, and another attempt met when it began, is removed only when its name holds the attempt's `$AJX_RUN_TOKEN` (`${AJX_RUN_TOKEN:+$AJX_RUN_TOKEN-}shop_data`) or the name of its workspace (`docker compose -p shop-$(basename "$PWD") up -d`). Under any other name it is held, also when the trial is healthy (but for what is in a compose stack that this attempt's worker has up), for nobody can tell it from yours: remove it as the line says when it is the attempt's. To avoid that with `parallel` or two trials at once, let the worker's stack keep the name that ajx gives, put the run token or the workspace's name into it, or make it in a `[[setup]]`. So a volume that you make while a worker works, and name after its workspace or token, counts as the worker's. So does a volume or network that you put into the compose stack of an attempt while it works, and a network that you put there later. Each other attempt that begins then, and each later one of the same trial, holds it. And so does a container that you start by plain `docker run` while a worker works, under any name: docker does not tell who started it, and a cleanup that names it removes it. Where no note says whose a thing is (made by an older ajx, by another user or on another machine, the notes were deleted, the attempt was killed while
  its setup, preflight or check made it, or 30 days have passed), the cleanup is held and names it: look, and remove it with the one `docker` command in the line when it is an attempt's. After that, and the `ajx run` command behind it, the next attempt is clean. Yours is also what came later from a compose folder outside the
  workspace, unless a setup or check brought it. So a stack that the *worker* starts with a compose file outside the workspace counts as yours too, and what you start yourself while the same
  setup command or check, or what it left in the background, brings something up counts as the attempt's. What you start while a cleanup or a check runs is not on the list yet. When docker gave no answer before the cleanup and gives one in it, only what has the attempt's own project name is removed. With an environment profile, and outside an attempt, what is older than the first command is held then.
  The script stands there also with an environment profile whose commands run here (`backend = "local"`, `location = "host"`) and with `agent_configuration`. It lies in the attempt's
  report folder until the run ends, and a second time in a folder `guard-<random>` in `~/.local/state/ajx/docker`, or in `TMPDIR` where the home cannot be written, so it still stands when the reports are deleted while a cleanup works. That second folder goes when the attempt ends too; after a kill of ajx one in the home stays for a week or more, for a command of that attempt can still work. It holds the script, the names of your containers, volumes and networks, and `DOCKER_HOST` as you set it, and only you can read it. When it can be written nowhere, no `[[teardown]]` command starts while docker has what the attempt did not make, until you have looked. The first one lies in a folder of its own in `TMPDIR` when no program can be started from the reports (a `:` in the path, a disk mounted with `noexec`). Where it can stand in
  neither, ajx says so before the first command, and no `[[teardown]]` command starts while docker has what the attempt did not make, until you have looked.
  It stands also before the commands that start outside an attempt: a `[[preflight]]` and the `identity_cmd` in `ajx doctor` (so also in `ajx ci`), and the `product_version_cmd`. There all that
  docker had before the first of them is yours.
  The attempt also keeps *which* docker it was: the server id that `docker info` tells, asked only where the trial or its project works with docker. After `docker context use other` the same words
  reach another server. Then no docker command of a `[[teardown]]` runs, and an owed cleanup, check or start waits: it names both servers, `docker context use <the first one>` and then the same command go on, and a
  `touch .ajx-console/right-docker-<id>` says that today's one is right (what the attempt made on the first stays there then). The id stays the same after a restart of docker or of the
  machine and for each address that leads there. It is another one after Docker Desktop was reset to its factory settings or a VM was made anew. A command that names its docker itself (`-H`, `--context`, a variable, `docker context use` in a check or a cleanup) removes there nothing that is older than the attempt. It, a trial whose `[[setup]]`
  types `docker context use` (what it leads to is its docker then), a docker that needs more than two seconds to answer or gives another id each time (podman behind docker's client), and a trial with an environment profile are not asked.
  When both of its folders are deleted or closed while one command works, nothing stands before docker for the rest of that command; when only its lists are gone, or the disk is full, it removes nothing. When the folder for the notes cannot be written (a home that only can be read, a file in its place, a full disk, `HOME` not set) or a note in it cannot be read, nobody can tell the attempt that a thing is yours. Then it holds all but this: what has its run token or its workspace's name in the name, what has its own compose project, what one of its setup or check commands brought while it looked before and after, and what the reports beside these say that this same trial left. The line names the folder. A thing that the worker made under a fixed name is held then too: look, and remove it as the line says when it is the attempt's. When docker answers then, a line says it before the attempt's worker starts, with the folder. Make it a folder that you can write in for the next run, or delete the note that cannot be read. A volume that only such a run met is not protected later: no note says that it was there. A docker that does not tell its networks gets none held.
  It cannot see a full path (`/usr/bin/docker`), a command that sets `PATH` anew (a login shell on Debian and macOS, `sudo` on most machines), a program that talks to docker itself, a command
  that goes on in the background after the attempt, a
  container with docker's socket, a docker on another machine, podman (one line says so when the trial speaks of docker), and commands that run in the container of a profile. A compose before 2.16 tells only its containers. For these the rules above and below stay.
- A cleanup that was owed (after a kill, or a `teardown` that you ask for later) looks once more, for you can have started your own stack since. No `[[teardown]]`
  command starts while docker has a compose project, a container, a volume or a network that came after the attempt began, that no attempt made, and whose name stands anywhere in
  what the cleanup reads: its commands, `[env]`, and, unless these are plain `docker` commands, the setup commands and the scripts, settings and code of the workspace. So a name in a variable
  counts too, and at times ajx asks for nothing. A project that a script or code names with `-p` counts also when it was there before. One line names it, and the two
  ways on: leave it there, remove yourself what the attempt made, and add `--cleaned-by-hand`; or, only when nothing in it is yours, remove it and repeat. A docker that is on and gives no whole answer in
  10 seconds, or answers only to root while something here uses `sudo`, holds the cleanup back as well. It asks too about an attempt's stack whose compose file lies in your project, not in a trial folder below it (`-f $AJX_TRIAL_DIR/../compose.yaml`). Not seen: a docker that is off and that the cleanup starts itself; podman's own; a folder of yours whose name has ten digits; a name that is put together from parts (`shop` and `-db`); what you started while an attempt ran, under a name that ajx cannot
  tell from its own; a volume with a `name:` in a compose file when the cleanup is a plain `docker compose down -v`; a docker that only `[env]` of the trial leads to; and that you used the
  attempt's own stack after a kill, or made something in docker while its worker still worked: that can count as the worker's, and `ajx status` and the next `ajx run` say so before the cleanup when the trial or its project speaks of docker. `ajx status` also says that the cleanup deletes what is in it, and which file names it, when a script or code does so with `-p`. What an attempt was making at the moment of the kill can count as yours.
- A volume with a `name:` of its own, or with `external: true`, is one volume for every project: what an attempt writes there it
  writes into your own data, also while your stack is down. `ajx validate`, `ajx doctor` and `ajx run` say so before a start. Put
  `${AJX_RUN_TOKEN:+${COMPOSE_PROJECT_NAME}_}` in front of its name, as in `name: "${AJX_RUN_TOKEN:+${COMPOSE_PROJECT_NAME}_}shop_pgdata"`.
  Only AJX sets `AJX_RUN_TOKEN`: your own stack keeps `shop_pgdata`, and each attempt gets another, empty volume. A volume with
  `external: true` stays external for you, so that your own `down -v` spares it as before: write `external: "${OWN_VOLUME:-true}"` in place of
  `external: true`, and set `OWN_VOLUME = "false"` under `[env]` of `trial.toml`. Not in your `.env`: compose reads that for your own stack too, and
  your `down -v` could then delete the volume. A volume without a `name:` has its key as name: write that. When the line in `[env]` is missing, compose finds no such volume for an attempt
  and stops; yours is not touched. `sudo` without `-E` drops these variables: the attempt then works on your volume.
- `docker run` knows no project: a container or a volume that a script starts by a name of its own is the same one in every folder, and so is
  the local stack of a Supabase project, whose name is the `project_id` in `supabase/config.toml` (or `.jsonc`, `.json`). A `make db` with
  `docker rm -f shop-db` replaces your container, a `supabase db reset` empties your local database. `ajx validate`, `ajx doctor` and
  `ajx run` say so before a start, in one line. The cures:

  | What | Write |
  |---|---|
  | Supabase | in `trial.toml`: a first `[[setup]]` of its own with `run = 'sed -i.bak "/project_id/s/\"shop\"/\"ajx-$AJX_RUN_TOKEN\"/" supabase/config.toml'`, and `[[teardown]]` with `run = 'supabase stop --no-backup --project-id ajx-$AJX_RUN_TOKEN'`. Git counts that change and the `.bak` as work, so a check that asks git what changed must leave the file out: `git diff --exit-code -- . ':!/supabase/config.toml*'`, `git status --porcelain -- . ':!/supabase/config.toml*'` (without it right work can fail and no work can pass; `validate`, `doctor` and `run` say so). Test what the worker changes in that file by its text. The new name holds only until something takes the file back from git (`git checkout`, `git restore`, `git stash`, `git reset --hard`, another branch): a `supabase db reset` after that empties your own local database. To be sure, take as `task.fixture_dir` a copy of the project without any `.git` in it and with another `project_id`, or copy the docker volume `supabase_db_<project_id>` first. `SUPABASE_PROJECT_ID` in `[env]` is no cure: older versions of the Supabase CLI ignore it |
  | `docker run` in a script | `${AJX_RUN_TOKEN:+$AJX_RUN_TOKEN-}shop-db` in place of `shop-db`, at each place in every file, never in single quotes (`$${AJX_RUN_TOKEN:+$$AJX_RUN_TOKEN-}shop-db` in a Makefile), and `[[teardown]]` with `run = 'docker rm -f $AJX_RUN_TOKEN-shop-db; docker volume rm $AJX_RUN_TOKEN-shop_data'` |

  Your `[[teardown]]` works on whatever the workspace points at, and a `prisma migrate reset` or `dropdb` there can empty your own database. ajx does not look for addresses: no list of them is ever whole. It looks at what your `[[setup]]` commands did, and starts no `[[teardown]]` command before you say so when:

  | When | What asks |
  |---|---|
  | not every `[[setup]]` ended well (one failed, you pressed Ctrl-C, a `[[preflight]]` failed) | each time: the workspace may not be set apart yet |
  | every `[[setup]]` ended well | a file that one of them made or changed is gone or as it was before, the run token or a line that it had put there is out, a line or a word that it had taken out is back, or a name has another value below the trial's line (`git checkout`, `git stash`, `git clean`, `rm .env`, your address again below the trial's) |
  | the same, or no `[[setup]]` | a new file repeats lines of its sample: `.env` from `.env.example`, also from another folder. Not when it holds no address and no path |

  A teardown that can only reach the attempt's own things never asks: `supabase stop --project-id ajx-$AJX_RUN_TOKEN`, `docker compose down` under ajx's project name (with `-v` only when no volume has a `name:` of its own), `docker rm` and `dropdb` with the run token in each name, `rm -rf` of names in the folder. Nor does one that runs inside a container of ajx with `network = "none"`, the default: nothing of yours can be reached from there. With `network = "bridge"` it asks like any other. So name what you remove by the run token where you can.

  Compared are files up to 1 MB; a folder that git ignores (`dist/`) counts only for a file with the run token in it. In source code only texts in quotes count, for a worker often writes a solution again: it asks when a line in which a `[[setup]]` had changed only such a text is back as it was, also beside other work in that file. When that line itself was changed too, or the `[[setup]]` had also taken out other lines (a stub in place of a function), only the run token tells. ajx cannot tell a fault that a `[[setup]]` put into a quoted text or a settings file, and that the worker mends, from your own address that is back: then it asks once more than it has to. Not seen: your own address that the worker types by hand into a new file, one that stands only in your shell or outside the workspace, and a trial whose `[[setup]]` never led the workspace away from your own things. Put the run token into what a `[[setup]]` writes: then ajx sees each loss of it.

  `ajx status`, `results`, the end of the run and the page say which `[[setup]]` failed or which file differs, never a value, and what to do. When the cleanup may use the workspace as it is, give its folder the date `touch -t 0102030405 <workspace>`: the line has it ready to type. That holds for this attempt only, and ends when its worker or a `[[setup]]` runs again. The notes are short marks in the attempt's own `setup-left.json`, made with the key in `.ajx-console/settings.key` beside the trial, so an edit of the trial or of your project after a stop changes nothing. An attempt of an older ajx has none, and without the key they cannot be read: then its cleanup asks.

  What no `[[setup]]` sets apart is not held back: a `prisma migrate reset` in `[[teardown]]` then works on what your project's own `.env` leads to, as you wrote it. When no `[[setup]]` has the run token, it is told before the first command, by the names of the files: "runs with your project's own .env, unless a [[setup]] changes it". `validate`, `doctor`, `run` and the page say so, and `console start` waits for your yes. Meant are a `.env`, a file that git leaves out by its name, one with an address that is no web page's (`jdbc:postgresql://`), when it holds an address, `localhost` or a full path, a sample that a `[[setup]]` copies, and a file that gives a name of `[env]` another value: a command that reads the file itself (`source .env`, `include .env`, `load_dotenv(override=True)`) goes where the file says, whatever `[env]` has.

  The line prints no command that would cure it: none is right for all that read such a file (`source` and `include` of a Makefile want other quotes, a later copy or a script can win). It names what a `[[setup]]` must lead elsewhere. A sample that a script or a `make` target copies is not seen.

  Names that are the same in each attempt are the weak place: when the worker types `cp .env .env.local` or `git clean -fdx`, a file of the trial can be gone or another one, and ajx does not see each of these. Write `$AJX_RUN_TOKEN` into the name in a `[[setup]]` (`[env]` does not fill it in): then each loss of it is seen, and this line is not said. When the setups use the token and no file that they wrote has it (`createdb shop_$AJX_RUN_TOKEN` alone), `run` looks after the last `[[setup]]`, before the worker, and names your own files then, unless one of them led away.

  Whatever ajx finds, one NOTE before the start names the commands themselves: see [What the trial's commands can reach](#what-the-trials-commands-can-reach).

  You stop the run before its worker started (Ctrl-C, Stop on the page): when ajx sees no `[[setup]]` that leads away from your project's own settings, no `[[teardown]]` command is started, for it can only work on what is yours. Leading away is the run token in a file, a changed text in source code, another value for a name of a file that was there (a number alone does not count), or a new `.env` that is no copy of yours or of a sample. The way on is the same `touch`, or `--cleaned-by-hand`.

  A check can empty your database too (`prisma migrate reset --force && vitest run`). So when every `[[setup]]` ended well and the workspace is not as they left it, a shell check that can do more than read waits as well: "could not check: since the last [[setup]], .env is as it was before". That is no verdict, and never "failed". Checks that only read (`test`, `grep`, `cat`, `diff` and the like, without `>`), other check types, those that name only the attempt's own by the run token, and those in a container of ajx with no network are made as ever. ajx looks once, before the first such check. The cleanup waits too then, also one that never asks else, for it would take away what the check needs. Look at the change first: when it is the worker's right work and leads to nothing of yours, type the `touch`; else put the file right. Then `ajx run <trial> --runs <attempt> --stages verify,teardown,render` makes the waiting checks and cleans up; the worker does not start again. `--stages teardown,render` alone gives the verdict up. A server that the worker had left running is ended meanwhile, so a check that needs it and fails gets no verdict. In `ajx ci` such an attempt stays without a verdict. An attempt of an older ajx has no such notes: its checks are made as ever.

  In CI nobody can type that. Give the workflow a last step that always runs (`if: always()`) and removes what carries the run's token; each attempt's is `run_token` in its `state.json` in the output folder.

  Stop your own before the run (`supabase stop`, `docker stop shop-db`: both keep the data). Else it keeps its port: the attempt's cannot start, and a command that asks the port reaches yours.

  They find a Supabase config at any depth, and look three folders down in shell scripts, Makefiles, justfiles, Taskfiles and `package.json`. These are read together: the line names each file that has the name, and stays while one of them still has it without the text in front. Not told: a container that no other docker command
  of these files works on (while yours is there, the second `docker run` only fails), one with `--rm` and no named volume, a volume that is a cache, a name
  that comes from an argument or another file (`lib.sh`, `.env`), one that `docker ps | grep` picks, and a `docker run` in a command of the trial.
- While your own stack runs, a stack of the attempt cannot take the same port of this machine.
- A full path in the `COMPOSE_FILE` of your shell that leads out of the starting files gets a warning: compose
  takes that file, and the folders that it names, in the attempt's project.
- An attempt that an older AJX began had no such name. Its cleanup runs with it now, so it cannot take
  your project, and says that things can be left under the other name; its checks look where its worker worked. So a check that stops
  its project can reach yours: `ajx validate`, `ajx doctor` and `ajx run` say so first.

## What the trial's commands can reach

`[[setup]]`, `[[preflight]]`, `[[verify]]` and `[[teardown]]` commands run as you. An `npm test` that resets the database first, a
`rails db:drop` or a `prisma migrate reset` works on whatever its settings lead to. When the trial does not lead it to a database of its own, that is yours,
and it is emptied: the run still ends well. ajx cannot see which database, server or account a command uses. So it says before each start, in one line:

```text
NOTE These commands run as you: [[teardown]] `npm run db:drop`; [[verify]] `npm test`. Which database, server or account they use, ajx cannot see. Give each its own with $AJX_RUN_TOKEN in the name, or use a container without a network.
```

- `validate`, `doctor`, `run`, its dry run, `ci`, the page's Start card and its Restart box say it. It asks nothing and stops nothing. `run` says it once for each call, not for each attempt, and names what that call can still run: also a check that was cut and a cleanup that was held back, with the text that they have today, whatever stages you type.
- When the trial or a file of its project speaks of docker, the line ends with: "If they use docker, ajx holds back only some plain `docker` commands that would remove what is yours. Do not count on it for `sudo docker`, docker by its full path, podman, or a program that talks to docker itself, also in a script." Which ones it holds back stands [above](#each-attempt-has-its-own-docker-compose-project). It is not said when all these commands run in a container of ajx. ajx looks for the word in the commands, in the scripts that they name, and in the project's files as they are at the start, not in each: not in a big file, a folder far down, a script that another script starts, or what the worker writes. So a line without this sentence does not say that nothing uses docker, and a project that only looks like docker (`compose` in its code) gets it too.
- Not named are commands that only read (`test -f out.csv`, `grep`), that only change files in the workspace (`git init`, `mkdir`, `cp a b`, `rm -rf out`), that can only reach the
  attempt's own things (`dropdb shop_$AJX_RUN_TOKEN`), and those in a container of ajx with `network = "none"`. A trial with nothing else gets no line.
  Only a few plain programs count so. `find`, `awk`, a script and `git commit` (it runs the project's hooks) are named: ajx cannot tell what they do.
- With `$AJX_RUN_TOKEN` somewhere in the trial the end is another one: "ajx cannot see whether each command uses it". One command, one file or one address with
  the token says nothing of the others, and a worker that copies a settings sample can lead all of them back to yours.
- An `http` check is named with its address, the values in its query as `***` (``[[verify]] `GET http://localhost:3000/test/reset` ``): some servers reset their data on such a request. Not named is
  one that only asks whether a server is up: the bare address, or `/health`, `/healthz`, `/healthcheck`, `/ready`, `/readyz`, `/live`, `/livez`, `/ping`, `/status` or `/up`, also under `/api/`, with no `?`. A plugin's check is named by its type; `file_exists` never.
- Of a long command the line shows the start, `[...]`, and the last command in it whose program ajx knows (`npx prisma migrate reset --force`). There it shows scripts and common words; every other word is `***`, for it could be a password. A `[...]` behind it says that more follows. The trial file has the whole. A password that ajx knows by its place (`--password x`, `://me:x@host`) is shown as `***`. Better: no password in a trial file.

A pattern that keeps yours apart, for a project whose `.env` has `DATABASE_URL=postgres://localhost/shop_dev`:

```toml
[[setup]]
run = 'sed -i.bak "s/shop_dev/shop_$AJX_RUN_TOKEN/" .env && createdb shop_$AJX_RUN_TOKEN && npm run db:migrate'

[[teardown]]
run = 'dropdb --if-exists shop_$AJX_RUN_TOKEN'
```

Do it for each address (`DIRECT_URL` too), in each file that a command reads (`.env.local`, the `.env` of each app). A value in front of one command
(`DATABASE_URL=... npm run db:migrate`) holds for that command only. Look once by hand which database a check and a cleanup really use.

## Decode captured process output

AJX's captured process streams, such as `execute.raw.jsonl` and
`narrate.raw.jsonl`, use an outer JSONL envelope:

```json
{"at":"2026-01-01T12:00:00Z","line":"{\"type\":\"result\",\"result\":\"done\"}"}
```

`at` is the capture timestamp. `line` is one output line from the process, stored
as a string. It can contain a harness JSON event or ordinary text. Parsing the
outer record does not parse the inner line. These files differ from
`events.jsonl`, which already contains normalized AJX events.

The recording can have a hole when the disk was full: `execute.output_lost` in
`state.json` then holds how many lines were lost and why, and counts made from
the recording can be too low.

To inspect original lines without assuming they are JSON:

```sh
jq -r '.line' "$AJX_RUN_DIR/execute.raw.jsonl"
```

To keep both structured events and non-JSON output, use an explicit fallback.
`fromjson?` alone silently drops lines it cannot parse:

```sh
jq '{at, event: (.line | try fromjson catch null),
     raw_line: .line}' "$AJX_RUN_DIR/execute.raw.jsonl"
```

The inner event schema belongs to the harness. For a Claude Code stream, for
example, inspect the initialization event with:

```sh
jq '.line | fromjson? |
    select(.type == "system" and .subtype == "init") |
    {model, skills, slash_commands}' "$AJX_RUN_DIR/execute.raw.jsonl"
```

Skills and slash commands are different lists. Presence in an initialization
event is not evidence of ownership, activation, or use. Do not call a listed
extension a user extension unless the source identifies its origin.
For Claude Code, `task_summary.harness_reported` keeps `skills_visible` and
`slash_commands_visible` separate; a missing inventory remains unknown.
Its `skills_inventory` entries preserve each reported `name` and explicit
`source`, with `source_status` set to `reported` or `unknown`. A string-only
skill listing has `source: null`; do not infer its origin from its name.
The same inventory is exposed in `run.json` at
`reported_extension_inventory.skills_inventory`. A missing list remains `null`,
while an empty list means the harness reported no entries.

## Interpret counts and limits

Tool failures depend on the adapter's recorded error signals. A shell tool can
return success after an earlier command in the same script failed. Conversely,
a nonzero exit can be an expected result, such as a difference reported by
`diff`. Zero failed tool calls does not establish that every command succeeded.
Do not classify failures solely because output contains the word “error.”

The compact `events.jsonl` file omits `input_raw`. Check
`telemetry.execute.json` at `events[].input_raw` or the captured process stream
before concluding that evidence was never recorded. The reporter digest also
has size bounds; respect its explicit truncation and omission notices.

Per-ask spans run from the first referenced event to the last; they are not
causal delay or automatically recoverable time. Several asks can share events
and tokens. Do not add overlapping ask totals. See the
[measurement protocol](measurement.md) for accounting rules.

A task process can launch other processes, including another AJX trial. Its
wall time includes waiting for them, but its model budget and usage figures are
not an aggregate bill for those processes. Nested workers and reporters have
their own usage and limits. Keep those scopes explicit.

For budget evidence, `run.json` records the requested `trial.max_budget_usd` as
`constraints.spending_limit`. Inspect `state.execute.argv` to see the arguments
the adapter recorded for the worker. For Claude Code, a supplied budget is
forwarded as `--max-budget-usd`. This shows that a limit was requested and
forwarded; it does not independently prove provider enforcement or cap the
reporter's calls, nested trials, or other tool spending. Other adapters may not
support this limit. A `null` spending limit means none was requested.

```sh
jq '.constraints | {time_limit_seconds, spending_limit}' "$AJX_RUN_DIR/run.json"
jq '.execute | {requested, argv, started_at, stopped_at, stop_reason}' \
  "$AJX_RUN_DIR/state.json"
```

Keep recorded arguments private: they can contain user-supplied values.

An exposure scan identifies patterns in observed tool inputs. No matches do
not prove that an agent could not access a file or that it made no network
requests. Distinguish supplied materials, observed access, and enforced
environment boundaries.
