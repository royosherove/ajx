# AJX architecture

## Roles

- **Coordinator**: the user's agent running `SKILL.md`. Interviews, writes the trial file, confirms the task identity (the account the worker acts in, not the model's credentials) and the plan, runs `ajx`, summarizes. Never researches the product before the run.
- **ajx CLI** (`bin/ajx`, `lib/ajx`): deterministic orchestration and measured-cost calculations. Modeled savings are separate reporter claims with stated assumptions. The same CLI is also a native Go binary (`cmd/ajx`, `internal/`; see [the Go CLI](GO-CLI.md)) that follows this architecture and reads and writes the same files.
- **Workers**: one fresh harness session per (cell, repetition). Receive only the task prompt bytes. Run in an unnamed random workspace with isolated harness config (where the harness supports it) and isolated package caches. The home folder is not isolated: without an environment profile every attempt uses the caller's (sign-ins live there), so an attempt can find what an earlier one installed in it. `validate`, `doctor`, the Start card and the comparison page say so when more than one attempt does; an [environment profile](../skills/ajx/references/environments.md) gives each attempt a home of its own. Session-coupling env vars from the parent agent are stripped per harness.
- **Narrator**: the same worker session, resumed after the task with the adapter's tool restrictions, asked for the first-person journey. Falls back to a labeled reconstruction by the reporter when the harness cannot resume.
- **Reporter**: a fresh restricted session in a report-capable harness, with its harness and model fixed for the whole trial. Built-in reporter adapters support Claude Code, Codex, and Kiro CLI. Produces schema-validated JSON (asks, errata, strengths, gates; optional cross-run clusters). Never computes costs.

## Plugin model

One registry (`plugins.py`) with four kinds, all discovered from `lib/ajx/builtin/`, `<skill>/plugins/`, `~/.config/ajx/plugins/`, `<trial>/plugins/`:

| Kind | Contract (`base.py`) | Built in |
|---|---|---|
| harness | `execute(ctx)`, `narrate(ctx, prompt)`, `report(ctx, prompt, schema)`, `normalize(ctx, stage)`, `transcripts(ctx)` (the files in the agent's home or config folder that `normalize` reads; only these outlive the run), `settings_env(env)` (env the harness applies from its own settings), `tool_shell(env)`; flags `can_resume`, `can_report`, `clean_supported`, `verified_live`, `strip_env`, `default_auth`, `takes` (which of `model`, `effort`, `permission_mode`, `permission_args` it passes on) | claude-code, kiro-cli (workers verified live); codex, gemini-cli, cursor-agent, copilot-cli (documented formats, unverified); `Declarative` from `[adapters.*]`. Reporter adapters have offline command/response tests; see [harness support](HARNESS-SUPPORT.md). |
| auth | `env()`, `unset()`, `extra_args()`, `prepare(ctx)`, `problems()`, `identity(env)`, `model_vars(env)` (vars the model's access depends on), `isolates_config` | 18 types across providers; `env` generic |
| runner | `wrap(argv, ctx, env)` | local, docker, wrapper |
| check | `run(check, ctx) -> {passed, detail}` | shell, file_exists, http |

Auth values reference the caller's environment as `${VAR}`; only variable names are ever recorded.
In the recorded worker command (`state.json`) every value a `${VAR}` of the profile's `env` or `args`
resolved to is written as `<redacted>`, in any spelling: `--key=${VAR}` is recorded as `--key=<redacted>`,
so the flag name stays readable. An `env` value of 8 or more characters is hidden the same way, typed or resolved.
The limits: a value shorter than 8 characters is hidden in the profile's own `args`, and elsewhere only
as a whole argument or as the end of one after `=`; other text typed as-is into the trial file (no `${VAR}`)
can be recorded as typed; a value an auth plugin resolves by itself is hidden only when its `env()` also
returns it; and what the worker itself prints stays in its transcript (see "Docker and compose repeat a line" below).

The same values are hidden in what the trial's own commands print (`[[preflight]]`, `[[setup]]`, `[[verify]]`,
`[[teardown]]`, the identity and version commands), in the terminal and in every file, also when they are
printed in a common encoding (base64, percent, JSON, HTML, shell quotes, hex). Base64 and hex are decoded, up to two
layers deep (base64 in base64), with line breaks, log prefixes and the columns of `xxd`, `od`, `hexdump` and `curl --trace`.
A value that a program broke over several lines is found too: in the data of `curl --trace-ascii`, with `fold`, and in a column
with spaces or `│` beside it, as the log handler and the panels of Python's `rich` write it.
What is public in a value (`postgres://`, the host of an address, a `BEGIN` line, the header of a JWT, the names in a JSON
file) can stay in base64 and hex. Hidden like this are also the variables of
`required_env` (in an `[auth]` profile of any type), a `${VAR}` in the `url` of an `http` check, and an `[env]` or cell `env` value of 6 or more
characters that is a secret or holds one: its name says so (`KEY`, `TOKEN`, `PASSWORD`, `GITHUB_PAT`, `JWT`, `DB_CREDS` and the like), or,
whatever its name, it is an address with a password (`DATABASE_URL`) or with a token as the user (`SENTRY_DSN`), an Oracle address (`scott/...@//db`), has a password or a
key beside a name or behind `Bearer`, or has letters and digits that look random. Not taken without such a name: a password alone, `user:password`
without an address, and small letters and digits that look like a commit or an identifier (but for the address of a webhook). So is what
your shell has for a sign-in that AJX knows (`ANTHROPIC_API_KEY`, `AWS_SESSION_TOKEN` and the like).

The secret part of such a value is hidden where it stands alone too: the password of an address (`postgres://app:...@db/shop`)
or of `user:password`, what stands beside a name that says so (`Password=...;`, `AccountKey=...`, `password=...`,
`X-Api-Key: ...`, `"private_key": "..."`), what follows `Bearer` or `--password`, all of these in a value that is itself base64, and
anything in it with 12 or more letters and digits in a row, large and small ones mixed with digits and no words, or 24 of small letters and digits (the end of a webhook address). A program
that cannot read an address prints that part: `psql` the whole password when it holds a raw `%`, and `psql` and `redis-cli` what
stands before or behind a raw `/` or `@`; other programs do so at other signs. So those halves are hidden as well, from 6 characters on. A private key is hidden also when its lines
are broken anew. What of a part stays readable, because hiding it would blank ordinary output: a word of letters alone
under 12 characters (`postgres`, `admin`, `changeme`), a number under 8 digits, 4 or 5 plain characters (`app1`), and
a password that is also the user, the host or the database beside it. Beside a name such as `KEY` or `TOKEN` and behind `Bearer`,
which often hold no secret, everything that looks like a name (`new-checkout-flow`, `customerId`, `hunter22`) stays, and so does what only a colon divides
(`file:./dev.db`, `shop.wsgi:createApp`, an ARN, but also `app:TigerMoon42`) unless the variable's name says that it holds a password.
A variable that ends in `AUTH`, `LOGIN` or `CREDS` says so only with a colon in its value, or when the value looks like no name. A part of 4 to 7 characters, or one that looks like a
name under 20 characters (`hunter22`, `my-secret-pw`), is hidden only as a word of its own, and
one under 8 characters not in base64 or hex.

Docker and compose repeat a line of an env file that they do not take, value and all (`variable 'PASSWORD: ...' contains whitespaces`,
`no variable name on line '...'`, `invalid utf8 bytes at line 2: [80 61 ...]`; compose: `unexpected character "!" in variable name "..."`,
`unterminated quoted value ...`, `Invalid template: "..."`). When a command of the trial says it, AJX puts `<redacted>` in the place of that line and leaves the
rest of the sentence, which names the file and what is wrong. It looks for the whole sentence, with the words before it (`poorly formatted environment:`,
`invalid env file (...):`, `failed to parse env_file ...:`; compose: `failed to read ...:`), because other programs say the rest of it about other things. The same goes for
what AJX makes of the text that a worker printed (the final message, the pages, the matrix, the narrator's prompt), as when a `wrapper` starts docker.
The worker's raw output itself, `execute.raw.jsonl` and `execute.stderr.txt` in the run folder, is kept as it came, WITH that line. What else stays: the one character that compose names; the sentence inside JSON or a
quoted text, and so in the agent's own events; a rest of the line when the line holds a carriage return of its own; the end of an answer longer than
what AJX keeps of an output, when `docker exec` or compose gave it (nothing behind the line tells what it was); a sentence without those words or in other ones, as
podman's, an older compose's, that of a library for `.env` files, or compose's `The "..." variable is not set` for what stands behind a `$`.

The limits: a value of
4 to 7 characters is hidden only as a word of its own (and not when it is all small letters or all digits, unless the
variable's name says that it is a secret), a shorter one only after `=` and not in base64 or hex; where a recorded output
is cut, up to 6 characters of a value in base64 or hex can stay, and up to 16 when the cut is inside a line of a dump; a piece of up to 11 characters of a value in base64 or hex can stay where ajx cannot join the lines;
a value broken over lines stays when other text stands between its pieces (a second column of a table, a log's prefix on each line, an offset
that is not at the start of its line), when it was broken at a space of its own, or when it is hidden only as a word (but in `curl --trace-ascii`); where an output is cut
inside a value that stands in such a column, the rest of it can stay; the id inside a cookie (`sid=...`) is hidden only with its name; a value
that a command itself changes otherwise (shortens, as `rich` does in a table and in the values of a traceback, compresses, writes as `od -c` or as numbers, percent-encodes after base64) can stay; a region, a profile or
project name, the path of something that exists and an everyday word (`true`, `none`, `localhost`, `production`) stay readable; and ajx cannot hide a secret that it was
never given, such as one that a command reads from a file.

An `http` check that cannot make its request names the url as the trial file has it. When an auth plugin's own
command fails, the record names the program and leaves its arguments out. When its `cleanup()` fails, ajx
removes the files that `prepare()` put into the attempt's folders and says so.

Run folders written by release 1.2.3 or older, or by a build from source older than this paragraph (the
GitHub Action builds from source by default), can hold a resolved value in `runs/<run>/state.json` when an
auth profile passed it inside one argument (`args = ["--key=${VAR}"]`) or the value starts with `-`. To
check, read the `argv` lists in each `state.json` of the folder and of its copies (CI artifacts included);
a plain text search can miss a value with quotes or backslashes, which the file stores escaped. If the
value is there: rotate the credential, and delete the folder and its copies or replace the value in
`state.json` with `<redacted>`.

### Runners and stopping the worker

`local` and `wrapper` start the worker as a local process; AJX ends it together with every process it started (see "Ending a worker" below). A docker client that is stopped leaves its container running, so the `docker` runner works differently: AJX creates the container itself (`docker create` with the trial's options, then `docker start -a -i <id>`), keeps the id docker returned in `runner.container.json` in the run folder while the container exists, and removes that one container by its id (`docker rm -f -v <id>`) when the worker ends, at the time limit, on a cancel (Ctrl-C, SIGTERM, SIGHUP, the console's Stop) and when the run is resumed. It never stops or removes a container by name, pattern or filter, so a trial's own `--name` in `args` still works. An image that is not on the machine is pulled first. `docker create` gets two minutes and is not cut short by a cancel, so that no container exists that AJX does not know. If docker needs longer, the run fails and AJX says that a container docker still makes then will have status Created and will not be started. `runner.container.json` is trusted like `state.json`: AJX removes the container whose id it holds.

The end of the docker client is not the end of the worker, and its exit code is not the worker's until docker was asked. So when `docker start` ends, AJX reads the container's state (`docker container inspect`; for that reason a `--rm` in `args` is dropped, so a SIGKILL of AJX leaves the ended container until the next `ajx run`, and a restart policy is refused). A container that never started (the program is not in the image) makes `execute` fail with docker's cause. A container that still runs means that the client lost docker: AJX says so and waits for the worker's own end or the time limit; the worker's output after the loss is not in the record (`execute.docker_note`, also under the report's limitations). A docker that gives no answer is asked again for a minute. A container that docker itself ended meanwhile (exit 137, 143 or 255 after a lost connection, as when the daemon restarts) is no end of the worker's own. A command in a container environment is asked for in the same way: `docker events`, read as a stream so that docker's clock does not matter, names its exit code (that log holds the last 256 events of the whole machine, so AJX looks up docker's id of a command that runs longer than a second while it runs), `docker container inspect` says whether it still runs and whether it is still the same, not restarted container. A worker without an end of its own has `execute.runner_problem`: `execute` is an error, no check is made (`checks_not_made`), and the outcome is `not_run`.

The `docker` runner reads the left part of a mount as docker compose does. ajx never lets docker put an empty folder or a named volume where the trial names a folder:

| `mounts` entry | Means |
|---|---|
| `./data:/data`, `../x:/x`, `.:/all` | a path beside `trial.toml` |
| `~/x:/x`, `/abs/x:/x` | that path |
| `data:/data` | the docker volume `data`. Refused when `data` is also beside `trial.toml`: write `./data:/data` for that one, or `args = ["-v", "data:/data"]` for the volume |
| `a/b:/x`, `$HOME/x:/x`, `~user/x:/x`, `/data` | refused, with the right spelling |

A path that does not exist is refused before anything starts. When the trial has `[[setup]]` or `[[preflight]]`, which may make it, `doctor` says `NOT CHECKED` and ajx looks again right before the worker starts. `doctor` prints what each mount is. The runner's settings are `type`, `image`, `mounts`, `args` and `local_transcripts`. Any other one (`network`, `read_only`, `user`, `memory`, `env`) is refused with the place it belongs to, because docker would never get it. So are a misspelt `environment`, `agent_configuration` or `runner`, a `runner` under `[trial]` (it is a table of its own, or a key of the cell) and a runner without `type`: the worker would run on your machine. An output folder that an older ajx made with a `./` or `../` mount takes no more attempts: its workers did not see that folder. `validate`, `doctor`, `run`, `ci` and the console's Start refuse; `status`, `results` and `report` still read such a trial.

Docker repeats a line of an `--env-file` or `--label-file` that it does not take, value and all. So before the worker starts AJX reads the files that the runner's `args` name by docker's own rules, and stops with the file, the number of the line and what is wrong with it, but not the line. When AJX cannot find the line in docker's own answer (it cannot read the file), it names the file only. Docker's other errors are shown as they are. With a `wrapper`, and in the trial's commands, your own command starts docker: there AJX takes the line out of docker's answer, but not in the raw output of a worker (see [Plugin model](#plugin-model)).

If docker does not confirm that the container is gone (AJX tries for about 20 seconds, once per `ajx run`), AJX says so and names the `docker rm -f` command to run. The stage that hit it is recorded as failed (after a cancel: teardown and archive), verification, task cleanup and archiving are not run against a worker that may still be live, and the next `ajx run` of the same trial tries the removal again. `state.json` keeps the result in `execute.runner_stop`.

With `wrapper` (an `ssh` prefix, a sandbox launcher) AJX can stop only the local prefix process. What that program started elsewhere ends only if the program ends it when it is signaled; AJX cannot see or stop a remote worker, so `timeout_seconds` and a cancel do not bound it. Put the limit on the remote side yourself (for example a remote `timeout` command), or use an environment profile.

A `wrapper` prefix goes in front of the worker's command. For a worker on another machine:

```toml
[runner]
type = "wrapper"
prefix = ["ssh", "user@host", "cd {workspace} &&"]
```

The workspace is a new folder for each run, so that machine must see it at the same path (a shared disk). `ssh` joins its arguments with spaces and gives the line to the login shell there, so AJX hands it the worker's command as one quoted line, and no text of the task, an argument or a path runs as a command. Do not add quotes yourself; in the part the remote shell reads, `{workspace}` is quoted where it needs it. (If the text has a line end, `!`, a backslash or a character that is not ASCII, the line starts with `sh -c`, because csh and fish read the first three inside quotes, and a shell in a Chinese locale that is not UTF-8 can take a character and the quote after it as one. So name a program as the worker, not a shell alias.) For the same reason a workspace path with such a character up to three signs before an apostrophe (`/home/x/René's work`) is refused, and `validate` warns when your own prefix has one that close before a quote (`cd '/data/第7' &&`). The same goes for a prefix that ends in `sh -c`; `ssh host bash -lc` works too. A prefix that ends in the script of a shell needs `"$@"` in the script and a name after it (or `"$0" "$@"` and no name), and one that starts a shell with nothing to run (`bash -s`, `su - x &&`) is refused, because that shell would read the task text as commands. AJX knows the common shells by name, not every program that opens one (`nix develop &&`): give each its command. `sudo -i` and `sudo -s` put the words together again for a shell and spoil some (a line end is dropped, `$20` becomes `0`), and `systemd-run` fills in `${NAME}`. A command with such a text goes as `sh -c` with the text in a form they leave alone, so the worker gets it exactly; there must be an `sh` where it runs. A program that keeps its arguments apart (`sudo -u x`, `nice`, `docker exec c`, `env A=b`) gets the words as they are.

AJX looks at the first program of the prefix. When it does not know that one, `validate`, `doctor`, `run` and `ci` warn before a worker starts, and the words go apart. The run goes on, because most programs of that kind are safe. When a shell script in the prefix (named by its full path, or found on `PATH` as the first program) plainly hands its arguments to `ssh`, `eval` or `sh -c` (`ssh me@host "$@"`), the trial is refused until `shell_join` says which it is. AJX does not follow variables in such a script, nor a relative path (`sudo ./my-script`): check yourself that it passes its arguments on as `"$@"`, never as `$*`. When AJX sees `ssh` behind another program (`sudo ssh host`), it refuses to load the trial. Say which it is with `shell_join`: `true` when the program joins its arguments into a line for a shell, `false` when it keeps them apart. A second `ssh` inside the first is refused: use `ssh -J`. `doctor`, checks and the agent's version lookup do not go through the prefix; they run on this machine.

So AJX cannot answer for a worker on another machine or of another user:

| What | With `ssh`, `sudo -u x`, `docker exec` or a program AJX does not know |
|---|---|
| the workspace | It is closed to other users. AJX opens it for a prefix that plainly names another user, and says so: [who can read a workspace](../SECURITY.md#who-can-read-a-workspace) |
| `[env]`, the sign-in variables, the config folder | They do not get there (`ssh`, `sudo` without `-E`, `docker exec`), or AJX cannot tell. `validate`, `doctor` and `run` name them. Set them on that side. A value that is no secret can go at the end of the prefix: `env AWS_PROFILE=sandbox`; anyone on both machines can read it in the process list |
| A stop, a time limit | They end only the client on this machine. After `docker exec` or `docker run` AJX says that the agent in the container can go on working and spending, before the start and after the stop, and does not confirm the cleanup until you do (`--cleaned-by-hand`), or docker says that this container does not run any more, as after `docker rm -f NAME` in a `[[teardown]]`. After `docker run` a repeated cleanup confirms it too |
| Sign-in, task identity | `doctor` does not ask them on this machine, where another sign-in would answer, and says `NOT CHECKED`. The same for an auth profile without `identity_cmd`. The program of the agent is `NOT CHECKED` too: ask both there by hand |
| `[[preflight]]` | It runs on this machine, in `doctor` and in the run. One that fails stops the run. One that passes is `NOT CHECKED` for the worker, unless you write `location = "host"`: then it is about this machine, or reaches the other side itself (`run = "ssh user@host aws sts get-caller-identity"`) |
| Clean configuration | `config_isolated` in `state.json` is `null`, and `run.json` and the report say `clean asked for, not known` |

`nice`, `timeout`, `env` and the like only start the worker here, so none of this applies to them, except that `doctor` still lists the sign-in, the task identity and the program of the agent as `NOT CHECKED`: such a prefix can change them (`env HOME=...`), so that holds for a copied sign-in too.

## Environment and agent profiles

Named `[environments.NAME]` and `[agent_configurations.NAME]` profiles are
selected by each cell or by trial defaults. `environments.py` validates supported
permissions and manages a local process environment or a persistent local Docker
container. It persists ownership before creation, records capability probes,
keeps the environment through narration, and releases only its own resources.
Local profiles do not enforce a filesystem or network sandbox. Container profiles
use pinned images, bounded lifetimes and explicit mounts.

`agent_configuration.py` snapshots and hashes explicitly selected skill trees,
checks harness controls in the execution environment, and verifies prepared
content before worker/narrator launches. Optional plugins/hooks currently support
`none`. Reporter contexts have no worker profile. Runtime manifests distinguish
installed/enabled configuration from unknown or observed activation.

Profiled workers receive a minimal process environment plus declared variables
and required auth variables. Setup, preflight and teardown default to the
environment; verification defaults to the host. Shell commands can explicitly
select `location`. Host commands get private configuration directories and
coordinator tool lookup, excluding worker-writable search paths. With a legacy
runner every trial command runs on the host. A cell with the `docker` or
`wrapper` runner refuses a command that asks for `location = "environment"`.

`doctor` checks profiles and backend prerequisites without provisioning. It asks
the required tools, sign-ins and preflights of a local profile in the environment `prepare` would
give it, and lists what only a container can answer as `NOT CHECKED`.
`prepare` performs actual inventory and permission checks before the task.
The [implementation guide](../skills/ajx/references/environments.md) describes the
supported schema, auth requirements and limits.

## Credentials: three environments (`envcheck.py`)

A cloud task's credentials pass through three environments that can disagree, and a trial is only sound when doctor shows what each one resolves to:

| Environment | Built from | Used by |
|---|---|---|
| harness process | ajx's worker env (trial `[env]`, cell env, auth env), then the harness's own settings env (Claude Code applies `env` from `settings.json` over its process env, `--safe-mode` included, unless the config dir is isolated) | the model calls |
| agent tool shell | the harness process env, then the startup files of `<shell> -c` (observed: Claude Code runs each Bash call as `$SHELL -c 'source <snapshot> && eval ...'`, not a login shell, so zsh reads `~/.zshenv`; the snapshot restores only functions, options and `PATH`) | the agent's commands |
| check shell | ajx's env under `/bin/sh`, no settings, no startup files | `[[preflight]]`, `[[verify]]`, `[[teardown]]` |

Every environment holds `AJX_RUN_TOKEN`, the random token of the attempt: a task prompt that says "tag what you create with $AJX_RUN_TOKEN" and a `[[teardown]]` that deletes by that tag mean the same one. The local and docker runners and environment profiles all pass it to the worker, and for Codex ajx also sets it in the environment policy of its commands. A `wrapper` passes it only if its program passes variables on, which ssh and sudo do not: put `{run_token}` into the prefix, as in `["ssh", "me@host", "cd {workspace} && env AJX_RUN_TOKEN={run_token}"]`; `ajx validate` warns when a trial needs it. `AJX_TRIAL_DIR` stays with the trial's commands.

`doctor` prints the harness auth identity (model credentials) apart from the task identity (`[task] identity_cmd`, run in the agent's tool shell and again in the check shell, failing loudly), the default AWS identity of the agent's tool shell when AWS is involved (a command without `--profile` inherits the model's Bedrock profile), warns when a trial `[env]`/cell env value is replaced before the worker sees it (by harness settings, an adapter's launch env, or shell startup files; `PATH` is reset from Claude Code's snapshot and flagged as unprobed) or matches an auth profile's `model_vars` (Bedrock: the AWS credential variables, not output settings such as `AWS_PAGER`), and runs `[[preflight]]`. `validate` prints the same warnings without running identity commands. The model of the worker env uses a full placeholder run ctx, so plugin `clean_env` hooks see what they see in a run; a failing hook becomes a warning. Values are printed only for allowlisted non-secret names (profiles, regions, projects). Tool shells are observed for Claude Code and labeled `(assumed)` for other harnesses. Only the local runner is probed; for docker/wrapper the worker's shell is elsewhere.

## Run lifecycle (resumable, per run dir `runs/<cell>-r<n>/state.json`)

Rules: post-processing stages can run once their prerequisites reached a terminal status (`done`, `error`, `interrupted`) and degrade gracefully. Execution requires successful preparation. A failed or cut-off task can still yield `journey.md` (possibly a labeled stub), `asks.md` (with an explicit extraction status), `run.json` and `measurements.json`. `execute` is never retried implicitly; a worker found `running` on resume is marked `interrupted` and its evidence kept. An attempt is only running while an ajx that could have begun its stage holds the folder's `.lock`; else `status` and `results` call it abandoned, ask the launch record (`execute.process.json`) whether its worker lives, and name the command that repairs it (`runner.AbandonedAttempt` / `abandoned.py`). `prepare`/`execute` cannot be redone with `--stages`; a failed profiled preparation is also preserved on resume. Recorded argv is redacted (prompt marker, auth values). Session ids are chosen before launch where the harness allows, so a crash still leaves a findable transcript.

1. **prepare**: random unnamed `workspace`, `config_dir`, `cache_dir` under `workspace_root`; the workspace, which gets the modes of the starting files, lies in a folder of its own that is closed to other users of the machine when they can get to `workspace_root` (`workspace_parent`; `closed_folder.py`, `closed_folder.go`; [who can read a workspace](../SECURITY.md#who-can-read-a-workspace)) (a folder that can hold a copied sign-in goes elsewhere when that lies in the output folder or in a git repository), plus `home_dir` for explicit environments; fixture copy, made to stand alone (`owncopy`: a repository of its own for a git worktree or submodule, a `.venv` whose programs and editable installs use the copy, links between starting files as links, dependency lists of compilers and variables of the person's shell that lead into the workspace (`ownvars`), build folders that lead to the person's folder emptied (`waysback`), no git search above the workspace); the attempt stops here, before any command of the trial, when one could write into the person's folder (`waysback`: a place to install in, a preset, a source outside the project); durable environment plan, preparation and skill snapshots; auth preparation; `[[preflight]]` at its declared location (exit 0 and no credential errors, or no worker starts); `[[setup]]`; a last look for a file that still leads to the person's folder (`waysback`: what a build tool wrote down there, a build folder that was emptied and not set up again, a full path in `go.mod` and the like; the attempt stops); environment snapshot with tool and version probes, profile evidence and credential checks.
2. **execute**: `harness.plan()` facts (session id) saved first; worker launch with the prompt on stdin or argv; stdout lines stamped with arrival time (`execute.raw.jsonl`), stdin fed from a thread; the worker and everything it started are ended on timeout, with container-wide cancellation for managed containers. Servers started by the worker may survive a normal exit for verification; teardown reaps local descendants and environment release removes container workers. A stage never waits on the worker's output or input once the worker has ended: a child that still holds the pipe is left to teardown. With `parallel` above 1 a stop (SIGINT, SIGTERM, SIGHUP) is passed to every running attempt, an attempt that waits its turn never starts, no later check or report call starts, and the lock is held until every attempt has cleaned up. Stop reason (`exit`, `exit_N`, `timeout`, `interrupted`) is recorded separately from outcome.
3. **verify**: `[[verify]]` checks in their own time window -> `verify.json` (k/m passed; outcome succeeded/partial/failed/not_run/worker_failed). `worker_failed` means that every check passed but the worker exited with an error, was ended by a signal, reached the time limit or was interrupted (`worker_problem` says which): checks can hold on the starting files, so this is never `succeeded`. Every reader applies the same rule to `verify.json` and `state.json` (`envcheck.TaskOutcome` / `task_outcome`), so a folder made by an older AJX reads the same way. Checks whose stderr shows credential or permission errors are listed in `checks_with_auth_errors` (the line of a passed test, such as `returns 401 Unauthorized ... ok`, does not count, and of a command that ended with 0 only the last 4,000 characters are looked at unless the command itself shows that it hides a failure: `!`, `|| true`, a pipe into `grep`, an answer inside `test`, a last `echo`), named beside the outcome in every reader (`envcheck.VerdictDoubt` / `verdict_doubt`) and in `run.json`. Stdout is often the product's own output, so it counts only where the command sends its errors there (`2>&1`; `spec.ErrorOutput` / `erroroutput.py`). Explicit environments use declared variables and required auth variables; verification defaults to the host, while preflight and teardown default to the environment. Legacy runners retain their inherited check environment. Any command can set `allow_auth_errors = true` when a denial is expected. A check with `location = "environment"` that the environment did not run, or that the end, a stop or a restart of the container cut, is no failure, nor is one that is asked after the cleanup and answers for what ajx ended: it is listed in `checks_not_made`, its `detail` begins with `could not check:`, and when no other check failed the outcome is `not_run` (`ajx ci`: inconclusive, exit 4). The checks judge what the worker left, so they are asked before the cleanup, whatever stages a request names; when they can be asked again is in [GO-CLI.md](GO-CLI.md#asking-the-checks-again). A saved outcome counts only while the stage is `done`: a later check that was cut, failed to run or still runs reads as `check_cut` (the same function), and the pages are made again when that check starts and when it ends, with `run.json` and `digest.md`. What the earlier checks met (credential errors) is then not named either.
4. **teardown**: always, after the checks and after the worker: a teardown that ran before the worker does not count, and an attempt that was cleaned up before its worker started never starts it; `$AJX_RUN_TOKEN` exported (the attempt's token, which the worker, setup and the checks had too; an attempt with none on record runs no command that names it, and that cleanup counts as failed); versions re-probed for drift. Also forced on the next invocation if a crash skipped it. All of the output, on both streams, is scanned for credential errors while it is written (heuristic phrases from cloud and SaaS CLIs), however much follows, so `state.json`/`run.json` record `teardown.status` = ok | failed | auth_errors | skipped | unfinished regardless of exit code; `ajx status` shows `FAIL`/`AUTH`/`SKIP`/`INT` instead of `ok`, `run`/`status` exit 1, and the report carries a "Cleanup not confirmed" banner. `unfinished` is recorded when the cleanup starts and replaced when its last command ends, so a cleanup cut by a signal (a second Ctrl-C, the console's Stop) stays `unfinished`; a plain rerun never repeats it, because its commands may be half done. With a container environment the cut also removes the container (see release). `--stages teardown,render` redoes it and refreshes `run.json` and the reports (the worker's processes are ended only once, then marked `reaped`). A redo confirms a cleanup only when the commands recorded with the attempt (`task_inputs` in `matrix-plan.json`) have ended well; those that the trial file no longer has are listed in `teardown.owed`, and `--cleaned-by-hand` is how a person confirms the cleanup without them. When the grace time of `ajx ci` ends during a teardown, its command is killed and the stage stays `running` on record, as after a kill of ajx, so the next run does it again. It also runs, once, when a `[[setup]]` command was started and prepare did not finish (a failed or timed-out command, a stop, a killed ajx, a later step of prepare: `state.json` holds `setup_started`). Setup never runs a second time in one attempt: a rerun starts no worker, repeats only a teardown that is not `ok` (an unfinished one too), says so and exits 1, and until that teardown is `ok` the attempt's folders stay where they are. A fresh attempt needs a new `output_dir`, or the attempt's folder deleted once its archive is `ok` (before that, the cleanup is retried from it). A `[[preflight]]` that uses `$AJX_RUN_TOKEN`, in its own text or in a file that it runs, can make something that only this attempt's teardown finds, so its cleanup is owed in the same way before it starts (`setup_started` and `preflight_made`); once that is `ok` the attempt can be prepared again, with a new token (not one with a named environment). When no setup command was started (`setup_started` is `false`), a failed or interrupted prepare (a preflight) is retried and clears the first attempt's archive state, so the retry gets fresh dirs and is archived in turn. A teardown that is asked for by name when prepare failed and not even a preflight command was started (`commands_started` is `false`) runs nothing and is `ok`. When only a cleanup is asked for (`--stages teardown,render`) and the workspace leads to the person's own folder (an old build in it), no teardown command starts: the stage ends with an error, `teardown.status` stays `unfinished`, and the error says how to go on.
5. **normalize**: harness adapter -> normalized telemetry; `E-###` ids by timestamp; isolation scan of tool inputs (own paths scrubbed first); `digest.md` (factual timeline bounded to ~300 rows for long tasks, final message verbatim, or of one over 6,000 characters or 200 lines its beginning and its end with a line that says how much is left out, verification results labeled as reporter work, limitations).
6. **narrate**: resume with the adapter's tool restrictions, prompt = `prompts/narrate.md` + `digest.narrator.md` (the digest without verification results or isolation flags, so the agent's "outcome I declared" is not colored by checks it never ran) -> `journey.md` with a provenance header identifying the restrictions. Codex uses its read-only sandbox; this is not a guarantee that no tool runs. Narrate tokens are a separate measurement session (new message ids only). Cannot be redone after archive (the original cwd and config are gone).
7. **release**: for environment profiles, stop/remove the owned environment after narration. Independent reporting uses captured evidence. Cleanup failure is recorded separately from task success. Missing containers are never recreated on resume. A container is kept for a retry when its `[[teardown]]` failed by itself (`run` and `status` name it, with the command that retries and the one that ends it), and removed when a signal cut that teardown: nobody should wait for the lifetime to end. If that removal is not confirmed, `run` and `status` name the container and the `docker rm -f` command, and a plain rerun only tries the removal again: no worker, no narration, no report. Legacy runners have nothing to release here: the docker runner removes its container as soon as each worker ends (see Runners and stopping the worker).
8. **extract**: one configured reporter harness (Claude Code, Codex, Kiro CLI, or a plugin), with a fresh restricted session. Native schema output is requested where supported; every response is also validated locally against `schemas/asks.schema.json`. Event refs are validated; costs are attached per ask by `evidence.ask_costs` (shared events listed, counted once); errata is appended to the journey, never merged. Copied reporter credentials lie in a private folder outside the output folder and are removed after each call. A reporter failure is an `error` of the stage and never replaces the asks of an earlier good extraction.
9. **measure**: `measure.py` validates sessions execute(task), verify(verification), narrate(report), extract(report) -> `measurements.json`. Reconciled results are in `phase_measurements`; calculation failures are recorded in `measurement_error`.
10. **render**: `run.json`, `asks.md`, `report.html` and `pretty-journey.html` include environment and agent-profile evidence alongside asks, measurements, the event map and happenings table. Reports remain self-contained and escape untrusted content; no unseen branches or skill invocations are inferred.
11. **archive**: release any remaining owned environment; stop when the person's own Codex sign-in is not as it was before the agent ran (`held_sign_in.py`, `held.go`: nothing is archived or removed until the person deletes `SIGN-IN-MOVED.txt`); remove copied credentials, and copies of that sign-in from the workspace (which stays where it is when a file in it can be a sign-in that ajx does not know, or cannot be read); move the workspace, without what git ignores and without `.git` folders (`leftout.py`, `leftout.go`; it waits while a check or the teardown has not finished well), under the run directory, closed to other users of the machine, and of the harness config and agent home only the transcripts the adapter reads (`transcripts(ctx)`, or the `transcript_path` that `normalize` returned); remove the rest of both, which can hold any sign-in; delete caches; update evidence paths. Local isolation limits remain recorded. A move that cannot be a rename (another filesystem, a read-only directory) copies into `<name>.partial` first, so the run directory never shows a half copy. If the original then cannot be removed (root-owned files from a container worker, read-only directories), the stage ends in `error`, names the original, and a rerun only retries that removal, after checking that the copy still matches the original (names, kinds, sizes, times, link targets); an earlier copy is deleted only when the incoming directory holds every name it holds, otherwise it is kept as `<name>.previous-N`.

### A full disk and lost files

- **A change in the project's own folder** is said, whatever led there (`internal/spec/project.go`, `internal/runner/project.go`, `project_files.py`). ajx looks at the folder of the starting files just before the first command stage of an `ajx run` (prepare, execute, verify, teardown) and after the last one: kind, mode, size and times of what the copy takes, also behind a link that leads out, and of a repository its settings (without which branch follows which), hooks and whether it is whole; no content. The rest of `.git`, ajx's own folders (another trial's too), caches, what an editor leaves and a file that only got another name (a hard link) are not named, so a commit there is not seen. `attributes changed` means that size and time are as before: another mode, or a time that was put back. Not seen: what lies outside the project and outside the folders its links lead to, and what a process that a `[[setup]]` or `[[teardown]]` left does after the last look. The first look lies in the attempt's folder (`project-files`) and outlives a kill: the next `ajx run` of the attempt goes on with it, in either CLI. When it cannot look, ajx says why. The note changes no verdict and no exit code; a change that a person made meanwhile gives the same note.
- **Output the disk does not take** (full, or a quota) waits in memory, 16 MB at most, and is tried again. Lines that are lost in the end are counted in `execute.output_lost` of `state.json`: the run and `ajx status` say so, coverage that was `complete` becomes `partial`, the digest and `run.json` list it as a limitation, and `ajx ci` gives the warning `transcript_incomplete`. A narration or report call whose answer was not recorded whole fails instead.
- **The workspace is gone before or while the checks run** (a temporary folder that was emptied, a restart): no check is recorded as failed. The verify stage ends in `error`, says that the files are gone, and writes no `verify.json`. `files_gone` in `state.json` keeps that true when an empty folder is made again for the teardown; files that come back are checked by the next run. A worker that removed its own workspace has `failed`.
- **Teardown on a full disk**: an attempt keeps 512 KB of the report disk aside (`.ajx-room` in its folder, removed when the run ends) for the records of its clean-up, so the teardown runs then too; no worker and no reporting stage starts. If nothing can be recorded at all, the commands are not started, because a rerun would check the result after they ran: the run says `TEARDOWN WAS NOT RUN`, `ajx status` says that no finished teardown is on record and exits 1, and the same command, once there is room, goes on from there. `wanted` in `state.json` holds the stages the last run set out to do, so a pause (`--stages prepare,execute`) is not taken for such a run.
- **An interrupted archive** is finished by the same command; until then the run and `ajx status` name the folder the files are in.

### Ending a worker

In both CLIs a small owner process starts the worker and leads its session. Every other model call has one too, which ends with the call: the narration, a reconstruction, the asks and the synthesis (`Harness.run`, `BaseHarness.Run`; a plugin that starts its agent another way has none). The worker's lives until teardown, so servers the worker left stay up for the checks. When ajx itself is gone (`kill -9`) and nothing of the worker is left, the owner ends by itself. What such a server says after the execute stage is read and thrown away, by the owner too when the ajx that started it is gone, so the server never meets a closed or full pipe before teardown; the recorded output ends with the stage (of what is said between the worker's own end and the end of the stage, 64 MB per output are kept). AJX reaches it through a private socket with a random token, both in `execute.process.json`; a later `ajx run` of either CLI can so end the worker of a run that was killed, before it checks anything. That socket is in the temporary folder, which a worker can empty, remove or fill (`rm -rf "$TMPDIR"`). So the ajx that started the owner has a line of its own to it (a socket pair, which has no name on disk): the worker's result, a stop and the owner's last word go through that. Only a later ajx needs the socket (after `kill -9`, or `--stages teardown` after `--stages prepare,execute`): once the first ajx is gone, the owner looks twice a second whether its socket is still there, and puts it back. AJX itself never signals a process number it read from disk.

At teardown, at the time limit, on a stop and at such a rerun the owner ends the worker and, on Linux, all its descendants, also those in a session of their own (`setsid`, a daemon, each command of an agent's shell tool): TERM first, KILL after one second (five at the time limit, so that an agent can save its session).

| System | What gets a signal | `worker_cleanup` in `state.json` |
|---|---|---|
| Linux | The owner is the worker's child subreaper: the kernel hands it every descendant whose parent ends. It signals only its own uncollected children and their groups, so no reused number and no foreign process can be hit. | `confirmed: true` when the kernel says no child is left |
| macOS and others | The worker's own process group, nothing else. While the worker runs the owner looks, reading only, who else descends from it. | `status: "stopped_unproven"`, `confirmed: false`. AJX prints the processes of the worker it knows to be still running (number, program name, time) and the commands to look at them and to end them, says that there may be others, and goes on. When what is left is read from the record of an earlier run it gives no command: the numbers can belong to other programs by then. |

How the owner knows them on macOS (15.4 or later; before that it names none): each process keeps the version number its parent had when it made it, also when the parent has ended and when the process starts another program. A process counts as the worker's only when that number is one that the worker, or a process already known as the worker's, had. Session, group, name or folder count for nothing, so a process that is not the worker's is never named. A shell that starts a server can be gone within milliseconds; when the owner did not see it, the server stays unnamed.

`stopped_unproven` is also what remains when the owner itself was killed. When a process cannot be ended (another user's, for example), AJX says so with its number, keeps the workspace, and tries again at the next run.

On Linux a background service that the worker started counts as the worker's: a build daemon, `gpg-agent`, an `ssh` control master, a new `tmux` server (also when you attached to it since). One that ran before is never touched. What another service starts on request is not a descendant and is not ended: `docker run -d`, `systemd-run`, `at`, `launchctl`, a window in a `tmux` server that ran before. End those in `[[teardown]]`. The same holds for a Python plugin that starts a process by itself and not with `self.run(...)`.

### Attempts of an older AJX

AJX 1.2.3 and older recorded less. What is not on record is not known, so AJX never reads it as "ended":

| Attempt | What is missing | What AJX does |
|---|---|---|
| Python CLI, killed while the worker ran, or stopped with several attempts at once | the worker's process | `ajx run`, cleanup stages too, refuses with exit 1 before it writes or starts anything |
| `docker` runner, stopped, killed or at its time limit, while the worker ran or while the agent narrated | the container | the same |
| Python CLI, `[[setup]]` failed or was cut | that setup had begun | the attempt's own files say it: teardown runs once, setup does not run again, and the worker is not started. For a fresh attempt use a new `output_dir` |
| `workspace_root` on another disk, the archive failed | how far it came | the copy in the run folder stays when it holds all that is left of the original; AJX does not call it complete, because a second try of that AJX could lose files |
| Environment profile with a container | nothing: the container is on record | the rerun ends what runs in it, then goes on |

`status`, `results`, `ci`, the reports and the console say of such an attempt that cleanup is not confirmed, although that AJX may have written "stopped" and "ok".

The message says how to look for the worker and how to end it. AJX signals no process and removes no container that it cannot identify. When the worker has ended, say so with the command in the message: it writes `{"stopped": true}` to `older-worker.json` in the attempt's folder, and the next `ajx run` finishes the attempt. An attempt whose end the older AJX saw itself (it finished, it could not start, or a single Ctrl-C, later than its first second, ended its process group) needs none of this.

The Python CLI of those versions also wrote the trial's current checks over the recorded ones. So AJX compares the trial's checks with the full definitions in each attempt's `verify.json` too, and refuses when one differs. Of a check plugin of your own it compares only what the trial says today: such a plugin could write into its recorded definition.

### Host commands

**Whose server answered.** Attempts share the ports of the machine, and an earlier attempt's server can still be up (`parallel`, stages run one by one, a check that left a server). ajx asks whose server listens.

| The server on that port | `http` on this machine, or a shell check that is only `curl ADDRESS` or `wget ADDRESS` with what reads the answer | any other shell check that names the port |
|---|---|---|
| runs below another attempt's worker, in that one's workspace | the check fails, and says whose server it was | a note |
| is likely another attempt's: a daemon that its worker or its check started, or one that came up during its check | a note | a note |
| carries no mark, and works in the workspace of another attempt or another trial | a note | a note |
| is nobody's that ajx knows, and held the port before this attempt began | a note, with the program's name | the same |
| is nobody's that ajx knows (a container, another user's), and came up later, and other attempts worked on this machine | a note | a note |

A note leaves the verdict and says beside it what may be wrong with it. A service that `[[setup]]` or `[[preflight]]` started counts as shared on purpose, when ajx can see that they did: not for a container, which the next attempt or trial finds there like any other server. So does what holds a port that one of them looks for (`curl`, `nc -z localhost 5432`; not one that only writes the address into a file): that is how to say that a service of your own is meant. `run = "curl -s http://localhost:3000/ || true"` under `[[preflight]]` is enough, also for a database. The text must hold the address with the port as a number. ajx cannot tell your own service from a server that something else left there, so without that line it says so on each run. A server that came up during the attempt and shows nothing of where it is from, such as a container, counts as the worker's when no other attempt of the trial was at work: another trial that starts one at that moment is not seen. A remote address, and a port that only a script or a variable names, is not looked at: `parallel = 1` is safe. The notes are in `check_notes` of `verify.json`, in `ajx status` and in the report.

A host command of the trial (`[[setup]]`, `[[preflight]]`, `[[verify]]`, `[[teardown]]`, an identity command) runs under `sh -c` in a session of its own, in both CLIs: it has no terminal (`/dev/tty` cannot be opened, so nothing can prompt) and its input is empty. At its time limit ajx ends every process of that session, so a pipe, `make`, a script's children, background jobs and what `timeout` or a job of `set -m` put in a process group of its own end with the command. `ajx run` does the same when it is interrupted (Ctrl-C, `TERM`, the console's Stop), also for the commands of runs in parallel (there the Python CLI lets a `[[teardown]]` that began finish, the Go CLI cuts it and says so); `ajx doctor` does it for its version, identity and preflight commands, in both CLIs. On Linux a child in a session of its own (`setsid`) ends too while the process that started it is there; a daemon, whose parent has ended, is out of reach, and so is every such child on a Mac: ajx signals only what it can prove to be the command's, and it stops waiting for such a child's output 5 seconds after the limit. What ajx finds and cannot end (another user's process, `sudo`) is named, and the teardown does not read `ok` while it runs. A command that ends by itself is answered with its own exit code, in both CLIs. A background child that keeps the command's output open holds that answer for at most 5 seconds, and its output is still read afterwards, so a server that logs keeps running. What a `[[verify]]` command left running in its session stays for the later checks and for `[[teardown]]`; ajx stops it (`TERM`, then `KILL` after 2 seconds; a child it had put in a session of its own can outlive it) after the last teardown command, when a stop cuts the teardown, or after the last check when the stages of this `ajx run` name no teardown. A server that `[[setup]]` left in the background is not stopped by ajx: stop it in `[[teardown]]`.

`expect_stdout` is looked for in all of the command's standard output, while the command writes it; only the last 8,000 characters are stored in `verify.json`. A byte order mark at the start (Excel and PowerShell write one) is not part of the first line, unless the pattern names it. Lines may end in `\n` or `\r\n`, and bytes that are not UTF-8 read as the replacement character. When it is not there, the check's `detail` says so. The time the search needs is not the command's time. A search that keeps the command waiting for longer than the check's `timeout` (at least 10, at most 60 seconds) is given up; then the last 8,000 characters are searched alone, and `detail` says that not all was looked at. It also says so when a background process still held the output after those 5 seconds (`"output_held_open": true` in `verify.json`). The Python CLI holds at most about 32 million characters at once: in a longer output it does not see a match that is itself longer than 16 million characters, and `detail` then names that limit.

`contains` of a `file_exists` check reads lines in the same way, in the first 1 GB (1,000,000,000 bytes) of each file. A pattern that asks for a carriage return (`\r\n`) is also looked for in the file as it is. `expect_body` of an `http` check is looked for in the answer of any status, also 404 or 500 when `expect_status` asks for that, in its first 10 MB (10,000,000 bytes); there `^` stands for the start of the whole answer, and `$` for its end or a last line end before it. When the text is not found and the file or the answer is longer, `detail` says that the rest was not looked at. `timeout` counts for the whole `http` check: an answer that is still coming then is judged by what has arrived, and `detail` says that it broke off.

A `.lock` (pid, host) in the matrix dir, held with a kernel file lock (`flock`) by both CLIs, makes `ajx run` single-instance per matrix; a stale lock is replaced in place. The kernel's lock decides: who gets it goes on, whatever pid the old record names (after a restart of a container that is often the new ajx itself). Two records still refuse: one of another host, and one of an older Python ajx that takes no kernel lock and still runs. A `.lock` that a full disk or a crash left empty or cut is no record of a run: `status` goes on without it, asks the second lock (below), and says when such a file stands in the way of a run. Who only reads the record (`status`, `doctor`, the console before it stops a run) believes its pid only when that process started when the record says (`started`); a later process with the same number is a stranger. The folder, and the lock in it, can be removed during a run (`git clean -fdx`), so the run also holds a second lock on a small file outside of it, `/tmp/.ajx-lock-<user>-<hash of the output path>`, which goes when the run ends. When a link leads to the folder (`ajx-reports`, a folder below it, `output_dir`, `--output`), there is one such file for the folder and one for the trial file with the output path as written, so a link that is removed or changed during the run does not hide it; the run itself follows the links once, at its start. In all these cases a second start is still refused (exit 3), `status` and the console still name the run, and its launch record is also kept in memory, so a stop and the time limit still end its worker.

A killed ajx holds no lock, and its worker goes on. So the launch record of each agent is copied to `/tmp/.ajx-left-<user>/`, one file for each of the same two names, until its end is on record. When a start, `status`, `doctor` or the console finds one there that the output folder does not tell of, the reports were removed or moved under a worker that may still run (`left_worker.py`, `leftworker.go`): a start is refused, and `ajx run --end-left-worker` ends it through its owner, which proves itself with the record's token (and removes its container by Docker's id). A record whose number belongs to another process since, by the start time, is dropped.

Each launch record names the ajx that started it (`by`: number, start time). Nothing of a launch counts as left while that ajx runs, and no comparison does while somebody holds the lock of the report (`.report.lock`; in another container the number says nothing). So a second command never disturbs an `ajx report`, which holds no lock on the output folder. When `ajx report` or the end of a run is killed, no attempt tells of the model call that compares the attempts. Its record is in `synthesis/` and, for a report too, in `/tmp/.ajx-left-<user>/`: `status`, `results`, `doctor`, `console since` (`output.left_call`) and the console page name it, and the next `ajx run` or `ajx report` ends it first and says so. It blocks no start, also when the reports were removed. Each launch also drops the notes of workers that have ended and that nobody asked about.

The owner writes when the worker itself ended to `result.json` beside its socket. A later ajx that stops the owner keeps that as `task` in the launch record, and the attempt that was cut in `execute` gets these times. When there is none (the worker still ran when ajx came back, the machine was restarted, the worker was in a container and only its docker client was seen), `stopped_at` stays empty: every report and `ajx ci` say that the task time is not recorded, and `ajx compare` leaves the attempt out of its times.

`report_instructions_visible_during_task` is derived, not assumed: a Claude Code `config="user"` worker whose session lists an `ajx*` skill is recorded as evaluation-aware.

### A copied, renamed or moved trial folder

`state.json` names the workspace, the worker and what `[[setup]]` made by full paths and tokens. A copy of the trial folder (`cp -r`, a clone) holds the same state, but all of that stays with the folder the attempt was made in. `place` in `state.json` says which one that is: the path, the device and the inode of the run folder. (Without it, for attempts of an older ajx, the recorded paths decide.)

| The folder | An attempt that is finished and archived | An attempt that is not |
|---|---|---|
| renamed or moved on one disk | goes on: checks run on the archived files in this folder | goes on when its workspace is still at its place, else refused: move the folder back |
| copied, cloned, moved to another disk | the same, but `teardown` and `release` are refused: they would end what belongs to the first folder | refused, and nothing is touched; for new attempts set a new `output_dir` |

A `.lock` or a console journal that came along in a copy does not count there: the copy's page does not show the first folder's run, and its Stop cannot reach it. `status`, `results` and the page say of an unfinished attempt in a copy that it is one and where the attempt itself is; they name no process of it and no command that ends or cleans up something. When the first folder is really gone, set `"place": "here"` in the attempt's `state.json` to let the copy take over.

## Matrix

A cell may list `models = [...]`: it becomes one cell per model (`<id>-<model>`, grouped under `<id>` for `--cells`), each passing its model to the harness's `--model`. `run_plan` interleaves cells (all r1 shuffled, then r2, ...) with a recorded seed. `matrix.json/md/index.html` carry per-run rows, per-cell min/median/max, and comparability notes (prompt hash, product and harness versions seen, concurrency, tokenizer and cost-unit caveats). Optional synthesis clusters asks across runs into `AJX-###` with "observed in k/n", where n is the runs that have a register of asks; clustering is labeled inferred. Run times are called comparable only when each timed attempt recorded that it ran alone; an attempt of an older ajx does not say, and then the pages say so.

## Telemetry honesty per harness

| Harness | Timestamps | Output tokens | Tool calls | Money |
|---|---|---|---|---|
| claude-code | transcript event times | per message from on-disk transcript, reconciled to stream `result.usage` (complete) | stream ids == transcript ids (complete) | `total_cost_usd` = harness estimate |
| kiro-cli | ajx arrival times | unavailable | partial (no independent total) | credits (harness-reported) |
| codex | arrival | per turn, partial | partial | none |
| gemini-cli | event times | session total (complete, single record) | result.stats vs seen ids | none |
| cursor-agent | arrival | unavailable | partial | none |
| copilot-cli / declarative | process window | unavailable | unavailable | none |

## Operational limits

- Configuration isolation depends on the adapter and authentication profile. A fresh worker process is not a security sandbox.
- A worker orphaned by an AJX crash is reported as interrupted on resume. AJX avoids killing a potentially reused process ID; inspect and clean up remaining work explicitly.
- The lock protects one matrix directory. It does not coordinate distributed execution across machines.
- Narration and extraction are model outputs checked against recorded evidence. Review their claims; valid event references alone do not establish a correct explanation.

## Proposed extensions

[Configurable agent environments](design/execution-environments.md) describes
the longer-term design beyond the initial implementation: additional permission
profiles, selected plugins/hooks, remote backends and optional AWS hosting.

[Live run dashboard](design/live-dashboard.md) describes a future local or remote
view of matrix progress, incremental traces, and artifacts before completion,
including partial-result labels and connection recovery. It can be developed
independently of environment management.

[CI/CD evaluation and improvement loops](design/ci-and-improvement-loops.md)
describes headless evaluation, acceptance policies, pipeline results,
and bounded product changes followed by fresh matrix tests. The Go CLI's `ajx ci`
implements the evaluate-once part; `ajx run`'s exit status is still not a usability acceptance gate.
