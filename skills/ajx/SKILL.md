---
name: ajx
description: Review how agents experience a CLI, SDK, API, or project while doing a real task. Prepare and run an AJX trial, then deliver evidence-linked product asks, visual journeys, and comparison reports. Use for agent usability reviews, comparing harnesses or models, resuming AJX trials, and regenerating AJX reports.
---

# AJX: orchestrated agent journey trials

AJX uses the common Agent Skills format. Coordinate it from Codex, Claude Code,
Kiro CLI, or another compatible harness with file access and shell execution.
Use the host's available tools for reading files, asking questions, running
commands, and showing reports; no vendor-specific tool name is required.

You are the coordinator. `bin/ajx` does the deterministic work: fresh unnamed workspaces, worker launches, telemetry normalization, verification, measurement, rendering. It gives workers only the task prompt; configuration isolation depends on the adapter and auth profile, and possible exposure to AJX material is recorded. The method produces a first-person journey by the agent that did the task where supported, asks extracted in a separate pass and checked against evidence, measured costs kept apart from modeled savings, and explicit gaps where evidence is unavailable.

Paths below are relative to this skill directory. First run
`<skill-dir>/bin/ajx --version` directly, using the actual installed skill path.
Use that executable for the `ajx` commands below; it works even when this agent
session's `PATH` does not include `~/.local/bin`.

The one-line installer bundles the matching native Go executable here. Do not
pass it to Python or require Python for a native trial. It adds `--json` output,
`ajx ci` for unattended pipelines, `ajx results`, and for `ajx init` the flags
`--no-input`, `--check`, `--timeout` and `--template`. In a source checkout, `bin/ajx` is the
Python launcher and needs Python 3.11+. Downloaded packages retain that launcher
as `bin/ajx-python`: use `python3 <skill-dir>/bin/ajx-python ...` only when the
trial requires Python plugins. Native AJX does not execute Python plugins.
Never replace an installed native CLI with a source launcher as a setup fix.

For a first console trial, read `ajx docs first-trial` first: one short page
with the exact commands in order. Use `ajx docs` to list the bundled references
without network access. Read `ajx docs briefing` for planning, `ajx docs environments` for explicit profiles,
`ajx docs console` for console handoffs, and `ajx docs artifacts` when inspecting
saved results.

## Flow

For a complete, already authorized unattended trial, follow
[references/headless.md](references/headless.md). Reuse its supplied brief and
proceed to validation without another interview or approval prompt. Report
missing required inputs or authorization before starting; never invent them.

### 1. Turn the user's goal into a small brief

Reuse the conversation, supplied trial, and current repository context. Do not
research the product's docs, issues, or defects before the task: those findings
could leak into the worker's prompt or success checks. Read AJX's own setup and
adapter instructions as needed; checking installed tool versions is fine.

For a first trial, ask only for missing information in these three areas:

- **Outcome and materials:** what a real user should accomplish, the product or
  checkout, and the instructions that user would receive. If the task is already
  concrete, use it. If it is vague, propose one small, checkable outcome; offer
  alternatives only when a meaningful scope choice remains.
- **Boundaries:** what the worker may access or change, whether humans may help,
  and time, spend, or cleanup constraints. Explain actual process permissions,
  not just what the prompt asks the worker to avoid.
- **Starting conditions:** tools, filesystem/network access, and any requirement
  for a sandbox or particular skills. Ask about these in user terms before
  presenting profile syntax. Only expand cloud, container, or matrix choices
  when requested or needed by the task.

Check prerequisites yourself before asking the user to choose technical details:
the installed AJX executable, installed worker and reporter CLIs, `ajx plugins` capabilities and
validation status, available starting tools, and the selected auth route. Do not
inspect or print secret values, initiate login flows, or run a paid model probe
as a setup check. Explain a missing prerequisite and its next action plainly.
A coordinator desktop login is not proof that the worker CLI can authenticate.
Check Python 3.11+ only when using the Python launcher or Python plugins.

Propose one cell and one attempt using the current host's CLI when its adapter
and authentication are available; otherwise explain the installed alternatives.
Use the harness default model unless specified, and name that default choice.
Keep one supported reporter fixed. A fresh local workspace is a simple option
for an authorized low-risk task, but it is not a sandbox. Do not silently switch
an existing-login trial to an explicit profile that cannot use that login.

Use [references/briefing.md](references/briefing.md) for the compact plan format
and conditional environment, account, model-auth, and comparison choices. Use
[references/environments.md](references/environments.md) for explicit profiles.
Avoid a full questionnaire when only one decision is missing. Explain what the
user supplies, what you will handle, and what reports to expect.

### 2. Write and check the plan

`ajx init <trial-dir> --product <name> --harness <chosen-cli>` scaffolds `trial.toml` and `task-prompt.md`; fill them from the brief (see `examples/trial.toml` for every option). Keep the task prompt neutral and within the supplied scope; once approved or launched, preserve its exact bytes. Its bytes are hashed. Verify checks must test the user's stated outcome, not the product's internals, and must not require evaluation knowledge. Add a `[[teardown]]` for anything the task creates outside the workspace; `$AJX_RUN_TOKEN` tags and finds resources: the worker and every trial command see the same value, so ask for that tag in the task prompt and delete by it. Setup, checks and cleanup run as the user: one that resets a database (`npm test` can) empties the user's own unless the trial leads it to another. ajx names such commands in one NOTE before each start and cannot see what they use: look yourself, and tell the user ([What the trial's commands can reach](references/artifacts.md#what-the-trials-commands-can-reach)). `$AJX_TRIAL_DIR` (the directory holding `trial.toml`) lets setup, preflight, verify and teardown commands reach trial files without absolute paths. The trial folder is exported to those commands only, never to the worker's harness; inside a container backend the host path is not mounted, so use it from host-located commands. A `wrapper` passes the token on only if its program passes variables on (ssh and sudo do not); `ajx validate` says how to put `{run_token}` into the prefix.

The scaffold sets visible limits: `timeout_seconds = 900` for the worker and,
when the worker harness enforces a spend cap (today `claude-code`),
`max_budget_usd = 5`; for other harnesses that line is written as a comment.
Change them with `--max-budget-usd` and, in the native CLI, `--timeout`, and show
them in the plan.

With the native CLI and no task text yet, `ajx init <trial-dir> --product <name>
--template <shape>` starts from a first-task shape (`cli-quickstart`,
`sdk-first-call` or `api-first-request`): a task sentence in `task-prompt.md`
above the placeholder block, and one active `[[verify]]` check that only tests
that the result file is not empty (a `--check` given with it replaces that
check). It does not change an existing trial unless `--force` is given, and
cannot be combined with `--task` or `--task-file`.

For a task already supplied in a file, use `--task-file <path>` to preserve its
bytes. Shell command substitution strips trailing newlines before `--task`
receives the text. Use either `--task-file` or `--task`, not both.

For explicit environment/agent profiles, see `examples/environment-profiles/`.
Select `environment` and `agent_configuration` per cell, or set trial defaults.
Use `config = "clean"` and isolated caches. Keep source skills outside the worker
fixture; AJX copies their pinned snapshots. Setup/preflight/teardown default to
the selected environment, while verification defaults to the host. Set shell
command `location` explicitly when necessary. A check inside the environment
shares its modified tools and files; report that limit.

Keep trial files and real output under an ignored `trials/` directory where
possible. Do not make the user author TOML unless they prefer direct CLI use.
A plain scaffold contains a placeholder prompt and no active success check: replace
the prompt and add a deterministic check of the requested outcome before launch.
The native CLI's `--check` and `--template` write an active check; a template's
check is only a start, so make it test the real outcome.
When the task calls for fictional input, prepare a small fixture and reference
it with `task.fixture_dir`; keep the observable expected result in the check.
What the fixture copy leaves out: AJX copies every file of the fixture into
each fresh workspace and follows links. A device, a named pipe or a socket is not copied, and a NOTE names it. It leaves out folders named
`__pycache__` (Python rebuilds them; the files in them that git tracks are copied), and what it writes itself, when that is
inside the fixture, and links that lead to it or into it:
`trial.output_dir`; the `ajx-reports` folder beside `trial.toml`; every folder
named `.ajx-console` or `.ajx-workspaces` (a console demo's workspaces); Nx's record of
its running daemon (`.nx/workspace-data/d`: `nx` in a workspace starts its own); the links that
Bazel makes (`bazel-bin`, `bazel-out` and the like, known by where they lead) and Mill's `out` folder when git does not track it, which each builds anew;
Gradle's configuration cache (`.gradle/configuration-cache`: with it a build in a workspace can work in the user's own folder), when git does not track it; the
output folder of any other trial whose `trial.toml` is inside the fixture
(known by its `matrix-plan.json`; an earlier `ajx ci --output` folder is one), and what AJX wrote for an attempt, and each report file of AJX, anywhere else
(known by what is in them, also after the project was moved or copied and when `matrix-plan.json` is gone); `trial.workspace_root` and the temp folder
(`TMPDIR`), with everything in them. A link to the workspace root or the temp
folder outside the fixture is left out; a link to a folder inside them is
followed. So a trial may live inside the repository it uses as its fixture,
and each attempt still starts from the same files; a folder of the user's own
named `ajx-reports` or `runs` anywhere else is copied. When one of these folders was the user's before (`output_dir = "reports"`, with their
`reports/template.html`), each file there that git tracked before the first attempt and AJX did not write is copied: what is in a file tells, so their own `junit.xml` is theirs. So is each file that the
attempts of this trial had before the folder became one of these, or before git stopped tracking it. A NOTE names their other files, logs too, which are not copied
(what came later is mostly about the attempts): put one that the task or a check needs into another folder. That holds for an `output_dir` and a `workspace_root`, of this trial or another one, not for the default `ajx-reports`.
Reports of AJX stay out also when they are committed, but for whole ones that were moved to a folder where no trial writes, and committed there
(`docs/results`): these are the project's files now, and a NOTE says that the worker can read them.
Reports that git does not track, kept as data or exported into `docs/`, stay out and a NOTE names them; the files beside them are copied, unless a whole output folder with its `matrix-plan.json` was put there (`cp -r <output>/. docs/`): then
`docs/` counts as an output folder, as above. When the task is about such reports, name their folder itself in `task.fixture_dir`,
with the trial and everything else outside it. A folder of the user's own with files such as `run.json` or `report.html` is theirs, whatever its name is: AJX looks at what is in them. Everything else in the fixture
reaches the worker, the trial folder included: when the trial is inside its
fixture the worker can read `trial.toml` and any expected answer kept beside
it, so keep answers the check compares against outside the fixture. A trial is
refused, with the setting to change, when the fixture is itself the output
folder, the workspace root or the temp folder, or holds a link that leads back
to a folder that holds it.
One Cargo build folder for all projects (`CARGO_TARGET_DIR` in the shell, `target-dir` or `build-dir` in the user's Cargo settings) is
one for all attempts too: Cargo then takes what another attempt built for this one's, and the tests run that. `validate`, `doctor` and `run` warn of it when the
fixture is a Cargo project. Write `CARGO_TARGET_DIR = "target"` under `[env]` (the warning names the variable), and `target/` in `.gitignore`: each attempt then builds everything anew.
A workspace stands alone. A file in which a server that runs keeps its process id (`tmp/pids/server.pid`,
`postmaster.pid`; not one that is so in the last commit) names no process there, and sbt's `project/target/active.json` is
left out, so that a stop in a workspace never ends the user's. Left out too is the record of any other helper that runs for the
project (`.dmypy.json`, eslint_d, shadow-cljs, a Next or Nuxt dev server): a small file, not tracked by git, with the number of a process of the user's (and a port or address, or a file name that says so) that began at
most five minutes before the file was written and still runs, and the port files that it wrote beside it. The `helpers_left_out` list in the attempt's
`state.json` names them. A person's own note of running servers
(`.pids` with a line for each, `run/api` with a bare number, `api_PID=123`, `{"api": 123}`) stays in the copy, and a stop script that reads it there ends the user's servers: `validate`, `doctor` and `run` name it before
anything starts, with a first `[[setup]]` of its own that removes it from the copy (an attempt that ends before it: no `[[teardown]]` starts, and a line says what to do). They look at files of up to 4 KB with the number of a process that works in the fixture's folder: the file must call one a pid, hold nothing but such
numbers, or have at most 40 and this one above 65535 or from the first five minutes of that process. They name the records that the copy lacks too (after three files only how many more; not port files, nor what lies in caches).
Not seen: notes that are so in the last commit, or in `*.log` files, caches, `node_modules` or a `.venv`, a number joined to letters, to `-` or by a dot (`api_123`), numbers with zero bytes between them, a server that works
in a folder outside the fixture, and what a tool keeps in the home folder (pm2) or finds by its port. A git worktree or submodule in the fixture becomes a
repository of the workspace's own, with the same branch, history and staged
files, so the worker's `git commit`, `reset`, `checkout` or `stash` never
changes the user's. Worktrees of a copied clone that are outside the fixture are
not in the copy's list. A Python environment in the fixture (`.venv`) gets its
programs, `activate` and Jupyter kernels pointed at the copy, and one that is on the user's
`PATH` is the copy for the worker, the checks and doctor; so is the one that `.pdm-python` names. A package installed in
editable mode (`pip install -e .`, `uv sync`) comes from the workspace, so a
check imports what the worker wrote. One-file programs over 1 MB still name the
user's folder. A link from one file or folder of the fixture to another
(`node_modules/.bin`, a workspace package in `node_modules`) is the same link in
the workspace, with its text where that leads to the same place there; a link out of the fixture, or to a Python environment, becomes a
copy. Files, folders and links keep the times that they have in the fixture, also where ajx writes a file anew: `make` compares them. Two links to one place outside are two copies: `validate`, `doctor` and `run` warn of it, and when the copies differ
after the worker, each check carries a note (in doubt; the verdict stands). They do the same for a dev server of the user that runs in the
fixture's folder: `npm test` can ask that one and not the workspace's, so ask the user to stop it for the run. They warn too of a link with a full path
that git tracks, here, on a branch, in a tag or in the stash: git puts it back as it was, and it leads to the user's files. When
git could not show all of these, and when `core.hooksPath` leads out of the workspace, they say so. If AJX cannot make such a copy, the attempt
stops before the worker starts. In a workspace that
has no repository, as when the fixture is one package of a monorepo, git finds none: `test -z "$(git status --porcelain
tests)"` would pass whatever the worker did. `validate`, `doctor` and `run` warn of a check that asks git what changed
there, and print a `[[setup]]` that makes a repository and gives it what the `.gitignore` files above the fixture ignore: use it word for word. A plain
`git init && git add -A && git commit` counts what the tests leave (`__pycache__`, `coverage/`) as work, and they warn of it. The new repository
has one commit: let a check ask for `HEAD`, not `origin/main`. A check that hangs on such an answer reads "could not check",
and one that passed after a script asked carries a note. Where git tracks what the copy leaves out or changes (committed
reports of AJX, a committed `.venv`), git calls it changed from the start: the run says so before the worker, and on each check that asks git.
AJX makes no copy of a jj or Mercurial repository that lies elsewhere (`jj workspace add`, `jj git init --git-repo`, `hg share`): what
the worker commits lands in the user's own. `validate`, `doctor` and `run` warn of it, with a way out. `git push` still reaches the remote the repository
names.
Keep `trial.workspace_root` outside the user's project, as the default `/tmp` is: a
tool that looks for its project in the folders above (`docker compose down -v`, `npm
run`, `cargo`) would find the user's own. AJX starts no new attempt when it lies in
the fixture, in a git repository, below a compose file (also one in `/tmp`), or below a
project file such as `package.json` in a folder that holds the trial (exit 2; `validate`
and `doctor` say so too, and name a place that will do). See
[artifacts](references/artifacts.md#keep-the-workspaces-outside-your-project).
Variables of the user's shell that hold a path into the fixture (`PYTHONPATH`,
`NODE_PATH`, `XDG_CACHE_HOME`, `TMPDIR`, the project's `bin` on the `PATH`, `-I` in
`CFLAGS`; direnv sets them) lead worker, setup, checks and cleanup to the same path in
the workspace. Left as they are: `HOME`, `PWD`, `AJX_*`, `GIT_*`, what starts with the
name of an agent or a cloud (`CLAUDE`, `CODEX`, `AWS_`, ...), and what `[env]` of the
trial sets. What the shell's own startup files set again for the worker gets a warning.
AJX does not see a variable that names a folder above the fixture (`PYTHONPATH=~/work`).
Dependency lists that a compiler wrote (`.d` files) with full paths name the
workspace's files.
What a build tool made in the user's folder keeps that folder's path: a build, a test or an install in
a copy of it would use the user's files, and could change them. AJX reads what CMake,
Meson, `configure`, cargo, node-gyp and ninja wrote down. When a path there leads to the
user's folder, no worker starts: `validate`, `doctor` and the start of a run name it
(without a `[[setup]]` doctor says NOT READY and `run` refuses, exit 2). AJX never says how to build.
A build folder of its own starts empty in the copy, also of files the user put there.
Take it out with a `[[setup]]` (`rm -rf build`) and set it up the way the user does, in the
same `[[setup]]` or in the check, with the same options: a build without its tests lets
every worker pass. A `[[setup]]` that already does so goes on working; one that counts on what was
in the old folder (`meson setup --reconfigure`) stops. A build among the source
(`./configure --prefix="$PWD/inst"`, a `Makefile` of `./configure` with a full path in its flags, `cmake .`), of a
source outside the fixture, or among the source of a library that a link leads to: set `task.fixture_dir`
to a clean copy of the project (`git clone <project> <new folder>`, whose `origin` is the user's repository until
`git -C <new folder> remote remove origin`; a plain `cp -r` takes the old
build along), or clean the project first.
Every other project that `./configure` set up in place gets one NOTE, and starts: its Makefiles and tests know the user's
folder, so a check in the copy can run the user's own build (jq's `make check` does) and judge that, not the worker's.
AJX does not look which project does so. Take the `[[setup]]` that the NOTE prints: it configures and builds the copy, and the NOTE is gone. With a
`[[setup]]` of another form the NOTE stays: AJX does not read what that does.
A full path into the fixture in `go.mod`, `go.work`, `Cargo.toml`, `.cargo/config.toml`,
`package.json`, `build.ninja`, or as `binaryDir` or `installDir` in a CMake presets file
stops the start too: write the path as seen from the project. AJX looks again
after `[[setup]]`. But where a command would write into the user's folder, no `[[setup]]` and no
`[[teardown]]` starts either: a place to install in that lies there, a source outside the fixture,
`build.ninja`, a preset. A build or a cargo target behind a link that leads out of the fixture
counts as one in the fixture. A full path into the fixture in any other text file of up to 8 MB
or in any binary or larger file, an SQLite database too (all of it; of a compiled program or object only what it uses when it runs, not debug information or the names of source files, but for a Go source that asks for its own folder with `runtime.Caller(0)`)
(one warning for all of them; logs, some caches that work in any place, what lies in `.cache`, what a Next.js build keeps beside the code of its server, `.nuxt`, reports, pictures, packed files and `.coverage` are left out; it prints the `[[setup]]` that removes a cache of a known tool (`.cpcache`, `var/cache`, `bootstrap/cache`, `framework/cache`, and `target` beside `dbt_project.yml`, `pom.xml`, `build.sbt`, `project.clj` or `Cargo.toml`), the pair of a DuckLake catalog, Feast's `registry.db`, Nextflow's `.nextflow` and `work`, `.next`, Turborepo's packed builds (`.turbo/cache/*.zst`), for it puts such a file back, or what was compiled (`rm -f` with its names, up to 40, but no library that no source and no build file has the name of), and only when git tracks nothing in it but what keeps the folder, and is gone when that stands above every other `[[setup]]` command, and also begins the first `[[preflight]]` when one there does more than look: preflights run earlier, in `doctor` too), the metastore of Spark or Hive
(`metastore_db` keeps the full path of the tables, mostly in `spark-warehouse`: a write or `drop table` in a workspace replaces or deletes the user's files; a warning of its own, with a `[[setup]]` that removes both), the store of MLflow (`mlflow.db` keeps the full path of `mlruns/`: a run that goes on in a workspace overwrites the
user's files there, `mlflow gc` deletes them; a warning of its own, with a `[[setup]]` that makes a new store; when git tracks what such a `[[setup]]` removes, it marks that first, so that a check that asks git does not count it), the data that coverage.py left from the user's own runs when the settings or a command add it to new data (`parallel = true`, `coverage combine`, `coverage run -a`, `--cov-append`; the line prints `rm -f .coverage.*`), Gradle's configuration cache when git tracks it, or when `gradle.properties` puts it outside the project by a full path, the same path from the home folder
(`~/work/app`, `$HOME/...`, `${HOME}/...`, `$(HOME)/...`; not in a README or other prose, but in `AGENTS.md` and the like), a
program on the `PATH` that is a link into the fixture, or pnpm's script for one (`npm link`, `pnpm link`: call it by its path, `./bin/cli.js`), an
editable install of a folder outside the fixture, and a Python environment outside it that
has the project, or another copy of it (a project of the same name), installed in editable mode and
that a run can use (it is active, a program of it is on the `PATH`, `pip` installed there for the
user, `UV_PROJECT_ENVIRONMENT` names it, or a `[[setup]]` or `[[verify]]` command or the Makefile or script that
it runs names it by a path), get a warning only: the way out is an environment of the project's own in the fixture.
One more line names the other environments that have the project so, however a command calls them: those that conda lists, those of
virtualenvwrapper, pyenv, mise and asdf, and those in folders such as `venv` or `envs` in the home folder and beside the fixture.
Not seen: an environment in another place that a script in a script, an included makefile, `nox`, `tox` or `npm test` turns on. Nor a path in packed data (parquet, Avro, joblib with `compress`; for the `*.avro` of an Iceberg table the warning says so), nor, in a compiled C program, a file with the name of a source (`.c`, `.h`) that it writes by its full path, or data that it looks for beside its `__FILE__`: build such a program again in a `[[setup]]`. After the attempts `run`, `status`, `results` and the report say when
something changed in the fixture itself meanwhile (`project_folder` in `state.json`), whoever did it, and give the command that puts it back. Show the user that command; do not run it unasked, for it also writes over what they changed meanwhile.
Do not ask the user to supply fictional records you can construct from the brief.
Record the product version source without inspecting defects or solving the task.

Run `ajx validate trial.toml`, then `ajx doctor trial.toml`. `validate` exits 0
and prints a `WARNING` line while the task prompt still holds the scaffold's
`<...>` placeholder: replace it before going on. While an item of the console's Best result checklist is still to do, the native
CLI also prints `ADVICE` lines; `ajx validate trial.toml
--json` gives every item in `advice[]` with its `state` (`todo` or `done`) and,
for an item to do, a `fix` naming the file and the change. `ajx doctor trial.toml
--offline` checks the configuration only: it marks each sign-in and identity
check `SKIPPED (--offline)`, ends with `CONFIG OK, SIGN-IN NOT CHECKED` when the configuration is sound, and does
not replace plain `ajx doctor` before a run. Summarize readiness
and any missing prerequisite. Doctor checks configuration and auth; explicit
profiles also perform runtime checks during preparation. It does not prove the
task will succeed. Do not launch while it reports NOT READY. On `NOT FULLY CHECKED`
(exit code 4) the checks that its last line names are open: tell the
user which, and launch only when they accept that. For account-bearing
tasks, follow the identity/preflight rules in the briefing reference.

Show a compact plan: task, materials, success check, worker/model and fixed
reporter, starting machine and skills, effective access, time/cost limits,
cleanup, and output. Explain that workers may bypass tool approval prompts,
local directories do not enforce isolation, model/reporting calls may cost
money, and budget limits are adapter-dependent. Reporting takes additional time
after the task. Mark inherited configuration and unverified adapter behavior.

Proceed when the existing authorization covers the plan. If the user requested
plan review before running, obtain their go once the concrete plan is ready.
Do not re-ask permission for already authorized steps. An unattended trial uses
its supplied authorization; missing scope is an error, not an interactive wait.

### Hand off to the AJX Console (the default)

When the user is present, the AJX Console is where they review, start and watch
the trial. After it validates, run `ajx console <trial-dir> --no-open`, give
them the link, say what needs their decision, and say that you cannot see the
page live. They may also approve in chat instead. Skip the console only for
unattended runs or when the user asks to stay in chat. Then follow
[references/console.md](references/console.md#for-the-coordinating-agent):

- Before every reply about that trial, run `ajx console since <trial> --cursor N`
  and summarize what changed, including any run's `error`; answer
  `messages_for_agent`.
- When `own_files` is not empty, say that first: files in the user's own folder are
  not as they were before an attempt. Pass on its command and paths word for word.
  Never put files back, delete the copies or start anything until they decided.
- Never approve, start, stop, restart or run again for the user. If they approve
  in chat, run `ajx console start <trial> --plan <id> --quote "<their words>"`.
  To repeat a finished trial, run `ajx console again <trial> --same-folder` (one
  new comparable attempt for each worker) or `--fresh-folder` (changed settings),
  with the same `--plan` and `--quote`. Before you ask, read how many agents each
  starts in `since` (`output.to_start`, `output.run_again`) and name that number,
  and for `console start` the model calls in `output.start_calls.text` too.
  Add `--accept-warnings` only when the user accepted the
  listed readiness warnings in their own words.
- Watch only when asked, with `ajx console wait`. A run started in the console
  needs no `ajx run` from you; deliver its results as in step 4.

### 3. Run

When a console is open, the user starts the run there, or you start it with
`ajx console start` after they approve in chat. Otherwise, for unattended runs or
a user who stays in chat, launch `ajx run trial.toml` using the host's background-command facility or a persistent terminal, then report progress from `ajx status trial.toml` (before any run it prints `No runs yet` and the commands to check and start the trial); `ajx status trial.toml --tail 10` adds, after the table, the worker's last 10 tool calls and messages for each cell still executing (for every run when none is), so you can tell the user what the agent is doing without opening raw transcripts; adapters without a progress feed print a one-line note instead. `status` needs no cell secrets. The runner is resumable: rerun the same command after a crash and it skips completed stages, finishes pending teardowns, and marks a worker that was cut off as `interrupted` (its evidence is kept; the task is never silently re-run). Use `--cells a,b` to run a subset, `--stages` to redo post-processing stages (for example `--stages extract,measure,render` to rebuild analysis from saved evidence; `prepare`/`execute` cannot be redone, use a fresh output for a new attempt), `--keep-workspace` to inspect a workspace, `--no-synthesis` to skip the cross-run clustering call. `ajx report trial.toml` rebuilds the pages; it calls the reporter model for that clustering only when the runs, their asks, the reporter settings or the prompt changed, or with `--new-synthesis`.

Profiled runs record the actual environment and extension manifest. `doctor`
checks configuration/backend prerequisites and, for a local profile, the sign-ins
and preflights; `prepare` checks the real runtime
before the worker starts. A missing/expired container is never recreated on
resume, and a changed profile, prompt, cell, model, limit, reporter, `[env]` value, worker command, starting file or file beside `trial.toml` requires a new
output directory; adding cells or repetitions does not.
The `release` stage follows narration and precedes extraction; a full run releases
its container even with `--keep-workspace`. Failed release is a separate error,
retriable with the unchanged trial and `--stages release,render`.

A teardown that ran is not a teardown that cleaned up: `ajx status` marks one that failed `FAIL`, printed credential or permission errors `AUTH` (even with exit 0), never ran `SKIP`, or was interrupted before it finished `INT` (a second Ctrl-C or a Stop during cleanup; `teardown.status` is `unfinished`), and `run`/`status` then exit 1 with a `CLEANUP NOT CONFIRMED` line. A plain rerun does not repeat cleanup, except for an attempt that stopped after `[[setup]]` had begun, before its worker started: there it only repeats the cleanup, never setup or the worker. A cut teardown of a container environment also removes the container, so it cannot be redone; when a line names a container that is not confirmed removed, give the user its `docker rm -f` command or the `ajx run ... --stages release,archive` command beside it. Tell the user at once that resources may still exist, and after the cause is fixed rerun it for that attempt only with `ajx run trial.toml --runs <attempt> --stages teardown,render` (render refreshes `run.json` and the reports; `--cells <cell>` instead repeats the teardown of every attempt of the cell). Once the worker's files are in the reports, no command of the trial runs there: AJX exits 2 (a plain `ajx run` does the rest and exits 1) and prints one `mkdir ... cp -a` command that puts them back at their first place. Run it as printed and repeat the AJX command; never copy the files elsewhere or run the owed commands yourself in the reports. When the line says that a command is still owed and no longer in the trial file, put that command back and retry; add `--cleaned-by-hand` only when the user says that they removed the resources themselves. After a cut `docker run` the line names an order: remove the container, run the teardown again, and only then the command with the flag; with the flag no teardown runs.

Per run the stages are: prepare (fresh directories, environment/profile checks, preflight and setup) -> execute (task prompt only) -> verify (separate check window) -> teardown -> normalize (events and digest) -> narrate (resume with adapter restrictions; labeled reconstruction if unavailable) -> release (owned environment) -> extract (fixed reporter, schema-validated asks and event references) -> measure -> render -> archive (the workspace without files git ignores, and the transcript a report is made from; the rest of the agent's home and configuration is removed).

One `ajx run` per matrix directory: a `.lock` file refuses a second concurrent run (which would otherwise mark live workers interrupted). A second run of the same trial file in another output folder starts, and prints a NOTE first that names the run already at work; it is refused when that run's reports were removed meanwhile. A stale lock from a dead process is replaced automatically. A copied or cloned trial folder never continues an attempt that the first folder has not finished: finish it there, or set a new `output_dir` in the copy.

### 4. Deliver

Start with `ajx results trial.toml --json` (native CLI): one small document with each run's verified outcome, cleanup, report completeness, top asks and report files.

Open `<output>/index.html` (asks by matrix configuration), `runs/<run>/report.html` (asks and verification), and `runs/<run>/pretty-journey.html` (event map, happenings table, and first-person account). Lead with whether the requested outcome was verified, whether cleanup/reporting completed, and the top supported asks. Link each ask to evidence and explain one useful next action. Then summarize details as needed: verified vs declared outcome per run, wall clock, tool calls, failed calls, tokens (with their coverage status), gates, teardown status, and the top asks with their IDs and evidence anchors. A verify check that printed credential errors measured ajx's credentials, not the agent's work; say so next to its result. Quote the comparability notes (prompt hash, versions, concurrency, tokenizers). State what was not measured. Point to `pretty-journey.html`, `journey.md`, `asks.md`, `run.json`, `measurements.json` per run and `matrix.md`/`matrix.json`.

For profiles, include backend, enforced/observed/unsupported controls, selected
skill hashes, unknown or observed activation, and environment cleanup. Link
`environment.json` and `agent-configuration.json`; enabled does not mean used.

After a product fix and a fresh follow-up run, `ajx compare <before> <after> --json` (native CLI) says which asks are gone, still there, new or may be the same, and the measured change; quote its `caveats` and never call an ask fixed.

Deliver files locally only. Filing tickets, publishing, or re-running paid trials needs the user's scope.

To hand one run to a product team, run `ajx export trial.toml --run <run-id>`. It writes `report.html`, `journey.html` (renamed from `pretty-journey.html`) and `asks.md` to `<output>/share/<run-id>`, with the worker's workspace, home, configuration and cache directories replaced by neutral labels (`/workspace`, `/agent-home`, ...), the coordinator's home shown as `~`, and links to files outside the bundle reduced to text. Use `--dest DIR` for another folder and `--force` to overwrite a non-empty one. Review the three files with the user before sharing: they still contain the agent's commands and outputs, account identifiers, and URLs. Share only those files; `run.json`, `environment.json` and the archived workspace stay local.

To hand one ask to a tracker or a coding agent, run `ajx export trial.toml --run <run-id> --ask ASK-001 --format issue`. It writes `<output>/share/<run-id>/ASK-001-issue.md`: the title, the requested behavior, the failing command and its output from the run's events, the re-check, and the command for the follow-up trial, with run text kept in code blocks. Paths are relabeled as above, and private keys, tokens, passwords, account and user names, home folders and e-mail addresses are masked by pattern only; the masked counts are printed on standard error. AJX cannot know every secret: the text says so at its top, and a person must read it once, from top to bottom, before it is posted. What is hidden: the value that belongs to a name such as password, token, secret or key, however the two are written (`NAME=VALUE`, a flag, a "value" field beside a "name" field, the lines under a name, a table column, an XML element, a Kubernetes Secret, an SQL statement); a private key that a tool prints as plain text (the rows of hex under `priv:` or `prime1:`); a dump (`xxd`, `hexdump -C`, `od`) in which something is hidden, with its bytes; a wallet's phrase of 12 or more small words, behind its name (`--mnemonic`, `seed phrase`) or in quotes; a word that looks like a secret (letters and digits mixed) near such a name or in what a command that names one printed; common token shapes; the password argument of everyday tools (`mysql -pVALUE`, `redis-cli -a VALUE`, `vault login VALUE`); a value sent to a login command's input; and the same value again elsewhere in the text, but for a plain word (`postgres`), which is named there instead (see below), also as JSON, a shell string, an address, HTML or base64 writes it. This also hides some harmless words near such names. Not covered: a password made of letters alone, or that reads like words, in a sentence; a password shorter than 6 characters, one that looks like a variable (`$name`), or one that the run cut or broke over two lines, where it stands again; a random value of lowercase letters and digits alone (`openssl rand -hex 32`) with no name near it; and a password that a tool AJX does not know takes without a name. The rest of the command output stays, so read the file with the user before it is pasted anywhere. The text's last section names the follow-up command; it starts a new agent run, which can cost money. AJX never files the issue.

AJX cannot know every secret, so **tell the user to read the whole text once before it is posted**, whatever the list says. After the export, standard error lists words left in the text that could still be a secret, with their lines (`line 14: ...`), the most likely first; most are harmless. When there are more than 20, it shows the first ones, counts the words that stand in long lists or logs, and names a file beside the issue text (`ASK-001-words.txt`) with all of them. **Show the user this whole list, and that file when there is one, and let them look at each word before the text is posted.** Rows of eight bytes or more (`79 42 ...`, `7942 1f03 ...`, `\x79...`, `od -c`) have a list of their own: a key, a password in a dump or only a fingerprint. Never post that file. Take out by hand what is a secret. A password that looks like an ordinary word, name, version, file, call, number or short hex id, or that is written with blanks in it or is made of ordinary words with a `:` or `/` between, is not in the list, so neither a short nor an empty list says that nothing is left.

## Extending

- **New harness**: drop `plugins/<name>.py` with a `@register("harness", "<name>")` subclass of `ajx.base.Harness` (execute/narrate/normalize), or declare `[adapters.<name>]` in the trial file for a no-code argv template. Plugin dirs: `<skill>/plugins/`, `~/.config/ajx/plugins/`, `<trial-dir>/plugins/`.
- **Reporter adapter**: implement `Harness.report(ctx, prompt, schema)` and set `can_report = True`. It must start a fresh session with restricted tools and return `{proc, text, structured}`. AJX validates the bundled response schemas and cleans up copied reporter credentials.
- **New auth target**: `@register("auth", "<name>")` subclass of `Auth` (env/unset/args/identity, plus `model_env` for the variables its provider reads so doctor can flag collisions), or use `type = "env"` in a `[auth.*]` profile. Secrets are referenced as `${VAR}`; recorded argv and environment snapshots carry names only: a value resolved from the profile's `env` or `args` is recorded as `<redacted>` in any spelling (`--key=${VAR}` becomes `--key=<redacted>`; outside the profile's own `args` a value under 8 characters is hidden only as a whole argument or as the end of one after `=`). A subclass that resolves a secret by itself must also return it from `env()`, or it is recorded as passed. When `cleanup()` raises, AJX says so and removes the files that `prepare()` had put into the config, home and workspace folders. A run folder from release 1.2.3 or older, or from an older build from source (the GitHub Action's default), may hold such a value in `runs/<run>/state.json`: read the `argv` lists there and in CI artifact copies, rotate the credential if you find it, and delete or edit the copies.
- Plugin files are ordinary Python executed by `ajx` (including `<trial-dir>/plugins/`); treat a trial directory from someone else like any other code you run.
- **New execution environment**: extend the profile/capability lifecycle in `lib/ajx/environments.py`. Legacy `@register("runner", ...)` wrappers remain available separately.
- **New verification type**: `@register("check", ...)` (shell, file_exists, http exist).

Built-in harnesses: `claude-code` and `kiro-cli` are verified live; `codex`, `gemini-cli`, `cursor-agent`, `copilot-cli` follow their documented headless JSON output and are marked unverified until a live run confirms them (run.json records this).

## Rules that keep the trial honest

- Never edit `task-prompt.md` after the user approves it; create a new trial id instead.
- Never put expected problems, workarounds, or AJX vocabulary in the prompt, setup, or verify checks.
- Harness cost figures are estimates; Kiro credits and Claude USD are different units. Output tokens across models are resource usage, not reasoning quality.
- Inspect configuration and authentication inheritance; follow [references/briefing.md](references/briefing.md) and the stricter explicit-profile rules in [references/environments.md](references/environments.md). A fresh context does not prove a fresh configuration or a permission sandbox.
- A run whose `review_status` is `incomplete` has a stub journey or a failed extraction; say so rather than reporting it as a clean run.
- A reconstruction is labeled as such; never present it as the agent's recollection.
- Keep observed cost separate from modeled savings in anything you summarize.
- If a run blocks or times out, the artifacts are still produced; report the stop reason, do not retry silently.
