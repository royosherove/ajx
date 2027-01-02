# The Go CLI

The release installer provides a native `ajx` binary built from `cmd/ajx`.
It reads the same trial files and report formats as the Python CLI, with
additional setup, JSON, recovery and CI features. Use the same executable to
run and recover an attempt; either implementation can view completed reports.

Run `ajx`, `ajx help`, or `ajx --help` to show the command guide with the AJX
logo and installed version. `ajx doctor` shows the same banner before its
readiness checks. `ajx doctor --json` remains a single JSON document without a
banner; version queries, command-specific help, and shell completions stay concise.

The Go CLI adds:

- an interactive setup wizard for `ajx init`, with flags for every question;
- `ajx init --template` for three first-task shapes;
- `--json` output on `init`, `validate`, `doctor`, `run`, `status`, `report`,
  `export` and `plugins`;
- `ajx ci`, a headless evaluation that decides `passed`, `failed` or
  `inconclusive` and writes `ci-result.json`, `junit.xml` and `ci-summary.md`;
- `ajx version` and `ajx completion bash|zsh|fish`;
- `ajx update`, with separate CLI and skill choices and a read-only update check;
- a trial folder for `ajx ci` too, and for `ajx export`.

In both CLIs `validate`, `doctor`, `run`, `report` and `console` also take a trial
folder: `ajx validate trials/my-cli` reads its `trial.toml`. So does `ajx status`,
also when a folder `runs` lies in it. (Only a trial folder that ajx 1.2.3 used as
its output folder too, with a `matrix-plan.json` in it, is read as an output folder.)

## Download and install

Use the [one-line installer](INSTALL.md#one-command) to install the native CLI
and matching skill from the latest stable GitHub Release. No GitHub login, Go
compiler, Python, or source checkout is required:

```sh
bash -o pipefail -c 'curl -fsSL https://github.com/royosherove/ajx/releases/latest/download/install.sh | bash' && export PATH="$HOME/.local/bin:$PATH"
```

To pin a version, download that release's `install.sh` and run
`bash install.sh --version v1.0.0`. See [installation options](INSTALL.md) for
updates, custom skill locations and existing installations.

For a manual download, open [Releases](https://github.com/royosherove/ajx/releases)
and select the archive for your machine plus `SHA256SUMS`:

| Machine | Archive |
|---|---|
| macOS, Apple silicon | `ajx-darwin-arm64.tar.gz` |
| macOS, Intel | `ajx-darwin-amd64.tar.gz` |
| Linux, x86-64 | `ajx-linux-amd64.tar.gz` |
| Linux, ARM64 | `ajx-linux-arm64.tar.gz` |

For example, after downloading the Apple silicon archive and checksum file:

```sh
grep '  ajx-darwin-arm64.tar.gz$' SHA256SUMS | shasum -a 256 -c -
tar -xzf ajx-darwin-arm64.tar.gz
bash ajx-darwin-arm64/install.sh --package-dir .
export PATH="$HOME/.local/bin:$PATH"
ajx version
ajx console demo trials/console-demo
```

On Linux, use `sha256sum -c -` and the corresponding archive name. Each archive
contains the binary, matching complete skill, installer, dependency licenses,
and `build.json` with the version, source commit and platform. The installer
keeps the CLI and skill together and sets up their paths.

A release is published only after the Python, Go, container and privacy checks,
and tests and installation smoke tests on all four native platforms, pass.
Binaries are not signed or notarized. The demo needs no agent or cloud
credentials; real trials need the selected agent CLI and authentication.
Python plugins require Python 3.11+ and the skill's `bin/ajx-python` launcher;
the native CLI does not execute them.

Development builds of `main` remain available in **Actions → CI → Artifacts**
for 30 days. Those downloads require GitHub sign-in; the public release installer
does not use them.

## Build from source

You need Go 1.26.12 or newer. Dependencies are vendored, so no network access is
needed to build.

```sh
go build -o bin/ajx ./cmd/ajx        # from the AJX checkout
bin/ajx version
```

To install a pinned revision into `$(go env GOPATH)/bin`:

```sh
go install github.com/royosherove/ajx/cmd/ajx@<rev>
```

The skill's prompts, schemas, references, page assets and examples are compiled
into the binary. Set `AJX_SKILL_DIR` to a `skills/ajx` checkout to read them from
disk instead. `ajx version` prints the fingerprint of the resources in use.

Read the bundled references directly, without a source checkout or network:

```sh
ajx docs                  # list available topics
ajx docs first-trial      # one page: a first console trial, commands in order
ajx docs guide            # coordinator workflow
ajx docs trial            # complete trial.toml example
ajx docs briefing         # task planning and configuration boundaries
ajx docs environments     # explicit environment profiles
ajx docs console          # local console handoffs
ajx docs checks           # headless setup and success-check syntax
ajx docs reporting        # report artifacts and evidence
ajx docs artifacts        # JSON field paths and raw transcript decoding
ajx docs measurement      # metric definitions and limits
ajx docs trial --json     # source and content in one JSON document
```

These commands read the same skill resources as the runner. The Python CLI
also supports the text forms. The public quickstart is at
[ajx.dev/agents](https://ajx.dev/agents/).

## Relation to the Python CLI

The coordinating skill and the AJX Console run whichever `ajx` you invoke.
Both CLIs:

- read the common trial format;
- write compatible `state.json`, `run.json`, `verify.json`, reports and console journals;
- take the same matrix lock, so they never run the same output folder at once;
- preserve the rule that a completed task is not silently repeated.

Both record ownership of running workers, so either can end the worker of a
run that was killed. Native AJX additionally rejects malformed input and
incompatible reuse. An attempt that an older AJX made may lack such a record:
see [After an update](ARCHITECTURE.md#attempts-of-an-older-ajx). Python plugins
require the Python launcher.

The repository's parity tests run both CLIs side by side; see
[Testing](#testing).

## Set up a trial with the wizard

In a terminal, `ajx init` asks for whatever its flags leave out:

```sh
ajx init                    # asks for everything
ajx init trials/my-cli      # asks for the rest
ajx init trials/my-cli --product my-cli --wizard   # asks even though flags are complete
```

The wizard asks for the product, the folder, the outcome the user wants (written
into `task-prompt.md`), the materials the worker may use, the worker harness
(with whether each CLI is installed and its version), the model, the reporter, a
success check, the time limit, the attempts per worker, the spend limit per worker
run (asked where the worker's harness enforces one), a folder of starting files,
and where the worker runs (local, or a prepared local container image). It shows
a summary, writes `trial.toml` and `task-prompt.md`, checks that the trial loads,
and offers to open the AJX Console, run `ajx doctor`, or exit.

When the folder already holds a trial, the wizard says so right after the folder question,
shows that trial's product, task and limits, and asks what to do: keep it and go on with it
(the default; nothing is written and the other questions are left out), use another folder, or
replace it. Nothing there is replaced without that answer, and not at all when
the new trial would use the report folder of attempts that are there: a run refuses a new plan beside them. If the folder holds only a `task-prompt.md`, it can become
the task of the new trial. The plan shown at the end is always the one on disk.

At "Command to run" Enter goes on. A check of several lines can be pasted there and is saved exactly
as it is; Ctrl-J types a new line, and a pasted tab shows as `⇥`. In the line-by-line version
(`ACCESSIBLE=1`, or `TERM=dumb`) only one line can be typed: give a longer check with `--check`, and
Enter keeps it.

With several `--check` flags the wizard asks about the first one only. The others stay, each
with its `--check-name`, and the summary lists them all.

Only an answer that you give counts. A stop signal, a closed terminal or the end of the input
(Ctrl-D with `ACCESSIBLE=1`) at a question ends `ajx init` and `ajx update` with exit code 130 (in the
line-by-line version a signal ends them directly: a shell shows 143 for `TERM`), and nothing is written, opened or installed after it. Ctrl-C in the full-screen form cancels: `ajx init`
exits 1, `ajx update` changes nothing, and the last menu, after the files are written, just exits.

In the task and materials fields, **Enter adds a new line** and **Tab continues**.
Paste several URLs or put one URL on each line. **Shift+Tab goes back** without
discarding your text. Single-line questions still use Enter to continue.

Worker and reporter models each have a picker for the selected harness. Use
the arrow keys to browse, `/` to filter, and Enter to choose. Choose **Harness
default** to use that CLI's configured model, or **Custom model ID or alias**
to enter a model not listed. The web console offers the same suggestions, plus
models seen in the trial. See [model choices and aliases](HARNESS-SUPPORT.md#choose-a-model).

Set `ACCESSIBLE=1` for a line-by-line version of the form that works with screen
readers. In that mode, enter multiple material URLs on one line separated by
spaces or commas, then press Enter.

For a managed installation, `ajx update` checks public release assets and asks
whether to update **CLI + skill** or **CLI only**. `ajx update --check --json`
reports availability without changing files; `--with-skills` and `--cli-only`
choose the scope without prompting. See [updating AJX](INSTALL.md#update-an-existing-installation).

The wizard never starts when stdin or stdout is not a terminal, when `CI` is set,
or with `--no-input`, `--yes` or `--json`. Then `--product` and the folder are
required, as in the Python CLI, and a missing one is a usage error (exit 2).

Every question has a flag, so an agent can scaffold a complete trial in one call:

```sh
ajx init trials/jq --product jq --harness codex --no-input \
  --task "Use jq and its built-in help to convert the three orders in orders.json to orders.csv, keeping every value." \
  --material "jq --help" \
  --check "test -s orders.csv" --check-name "nonempty CSV" \
  --check "file:orders.csv" --check-name "saved CSV" \
  --product-version-cmd "jq --version" \
  --model example-model --timeout 600 --repetitions 2 --fixture fixtures/orders
```

| Flag | Writes |
|---|---|
| `--task TEXT` | `task-prompt.md`: exactly the supplied argument, without added framing, trimming, or a final newline |
| `--task-file FILE` | `task-prompt.md`: the file's exact UTF-8 bytes; mutually exclusive with `--task` |
| `--material TEXT` (repeatable) | `[task] materials` |
| `--check CHECK` (repeatable) | a `[[verify]]` entry: a shell command (or `shell:CMD`), `file:GLOB` beneath the workspace (a name with brackets such as `app/[slug]/page.tsx` counts as it is written), or `http:URL` |
| `--check-name NAME` (repeatable) | readable check names, paired with `--check` values in order; name every check or omit all names |
| `--product-version-cmd CMD` | `[trial] product_version_cmd`, recorded before and after each run |
| `--model`, `--reporter-model` | the cell's and the reporter's `model` |
| `--timeout SECONDS`, `--repetitions N` | `timeout_seconds`, `repetitions` |
| `--max-budget-usd USD` | `[trial] max_budget_usd`: a finite positive worker budget; excludes reporting calls and depends on harness support |
| `--fixture DIR` | `[task] fixture_dir`; the folder must exist. A relative `DIR` is read from the current folder and written relative to the trial folder, so the file holds no absolute path and the trial and its fixture can move together (a fixture outside the trial folder does not follow a trial folder that moves alone); an absolute `DIR` stays absolute, unless it is inside the trial folder. The fixture may hold the trial folder (`ajx init trials/x --fixture .`): the copy into a workspace leaves out the folders ajx writes (see "What the fixture copy leaves out" in the skill). A `DIR` that is the workspace root the file is written with (`/tmp`) or the temp folder is refused |
| `--environment container --image IMAGE` | an `[environments.container]` profile with the documented defaults, selected by the cell |
| `--template NAME` | a task shape in `task-prompt.md` and one `[[verify]]` check; `NAME` is `cli-quickstart`, `sdk-first-call` or `api-first-request` |

`--template` starts a trial from a common first task instead of an empty
prompt. It writes neutral task sentences, keeps the scaffold's placeholder
block under them, and adds a check that the file the task asks for exists and
is not empty, named for exactly that, with a comment inside it that asks you
to make it stricter. Replace the placeholder block with your outcome,
materials and boundaries, and tighten the check; `ajx validate` warns while
the placeholder is still there. A template needs a new trial folder or
`--force`, cannot be combined with `--task`, `--task-file` or `--wizard`, and
does not start the wizard, so `--product` must be given; `--check` replaces
the template's check. The Python CLI has no `--template`.

`init` counts the task as missing while `task-prompt.md` still holds a line of
the placeholder block, as `ajx validate` does.

A first trial gets visible limits: the scaffold writes `timeout_seconds = 900`,
and `max_budget_usd = 5` when the worker harness enforces a spend cap (today
`claude-code`). For the other built-in harnesses the cap stays a comment that
says it is not enforced, so the time limit is what limits a run; for a plugin
harness the comment says that ajx cannot tell. `--timeout` and
`--max-budget-usd` each override their default. Trial files that omit these
keys keep the loader's defaults (1800 seconds, no cap).
A `max_budget_usd` that is no finite positive number (`0`, `-1`, `nan`, `inf`, a
text) is refused before a start; `status`, `report` and a cleanup still read a
trial that already ran with one.

An explicit `--task` is the complete prompt. `--material` records allowed
materials in the trial metadata and does not append them to that prompt;
include any instructions about using them in the task text. Shell command
substitution such as `--task "$(cat task.md)"` removes trailing newlines before
AJX receives the argument. Use `--task-file task.md` to preserve file bytes,
including CRLF and trailing newlines. The file must contain nonempty UTF-8 text.
Task-file output includes the saved `task-prompt.md` SHA-256; native `init --json`
returns it as `prompt_sha256`. If an existing prompt is kept, the hash describes
that kept file. Use `--force` only when you intend to replace existing trial files.
The interactive wizard still composes its prompt from the task and materials
entered in the form. With `--task` it adds the materials that the task does not
name to its end, and the review shows them. A supplied task file is kept
verbatim instead: the review says which materials it does not name, and the
worker does not get those.

The Python alternative also accepts `--task`, `--task-file`,
`--product-version-cmd` and `--max-budget-usd`. A requested budget is not a cap
on the whole investigation: reporting and separately launched inner trials have
their own costs.

Generated checks include their explicit `type`, including `type = "shell"`.
Older trial files that omit this field still default to shell checks.

What you type is data: every value `init` puts into `trial.toml` (the product
name and the version command, and in the Go CLI also a material, check, check
name, model or path) is written as one escaped TOML string, so a quote, a backslash,
a new line or a `#` in it cannot end the string or add a setting. Both CLIs
write a product name as the same bytes. The product name and a check command
are trimmed of surrounding white space. An empty product name, a value
that is not UTF-8 and an `--id` that is not a short lowercase slug are refused
before anything is written.

Without these flags, `ajx init` writes exactly the Python CLI's scaffold. A
container trial still needs an image prepared as described in
[environments](../skills/ajx/references/environments.md), and credentials that
work in a fresh HOME. Invalid input returns a nonzero exit. If existing files
are kept, the result describes those files rather than the unapplied options.

## Output for agents and pipelines

Human-readable text stays the default. `--json` prints one JSON document on
stdout instead; progress lines of `run --json` go to stderr. No command writes
ANSI escape codes unless stdout is a terminal, and `NO_COLOR` turns styling off.

Every document has `schema_version` (currently `1`) and `command`. New fields
may appear within a schema version; existing fields keep their meaning.
`doctor` ends with one verdict line, and its exit code and JSON `ready` say the
same:

| Verdict | Exit code | `ready` | Means |
|---|---|---|---|
| `READY` | 0 | `true` | every check passed. When a sign-in is there and only the provider can say whether it still works, the same line names it (`sign_ins_not_proven[]` in JSON: `scope`, `harness`, `there`, `reason`) |
| `NOT READY` | 1 | `false` | a check failed |
| `NOT FULLY CHECKED` | 4 | `null` | `doctor` could not settle a check here, and no other failed. The verdict line names each; it has a `WARNING NOT CHECKED` line (`unchecked[]` in JSON: `scope`, `check`, `label`, `name`, `reason`) that says what is open and what checks it |

Readiness covers the checked prerequisites,
not authorization or a guarantee that the task will succeed.
For the checks both CLIs make, they give the same verdict and exit code. A
harness's version command, a model or task identity command and a preflight
fail their check when the program is missing, exits non-zero or does not
answer within its time limit, whatever it printed. An identity command or a
preflight that exits 0 but prints only a credential error fails too (a
preflight with `allow_auth_errors` aside). A preflight that uses `$AJX_RUN_TOKEN` is not run
but `NOT CHECKED`: what it makes, only the cleanup of an attempt removes. A built-in agent whose auth
profile has no `identity_cmd` is asked itself, without a model call: see
[how doctor asks a sign-in](../skills/ajx/references/environments.md#how-doctor-asks-a-sign-in). The agent's program is looked
for where the run looks for it: on the `PATH` that the worker gets, and for a container or
another runner not on this machine at all. The reporter's sign-in is checked like a
cell's. A sign-in or task identity that fails is `NOT READY`, also when the trial has a
`[[setup]]` or `[[preflight]]`: most of those only prepare files. When one of them does make the
sign-in, name it there: `signs_in = "task"` for the account of `[task] identity_cmd`, or the auth
profile that `doctor` prints (`auth=`), or a list. That sign-in is then `NOT CHECKED`, not a
fault: the line says what failed here. The reporter works on this machine: when every cell has an
environment profile, only a step with `location = "host"` makes its sign-in. The sign-in of a worker
that a runner starts elsewhere is not asked on this machine, unless it is a saved one that the run
copies from here for a `docker` runner. For a cell with an environment profile see
[what doctor checks](../skills/ajx/references/environments.md#what-doctor-checks).
`doctor --cells A,B` asks only for those cells or model groups, and `ajx ci --cells` asks doctor the same.
For Codex with a ChatGPT sign-in, `doctor` names the sign-in file that each worker and the reporter use,
and a copy that Codex will likely renew during the run is `NOT CHECKED`: see
[the Codex sign-in](../skills/ajx/references/environments.md#the-codex-sign-in).
A stop (Ctrl-C, `TERM`, `HUP`) ends `doctor` without a verdict, together with the
program it was waiting for. `trial.workspace_root` and `trial.output_dir`
must be folders a run can write to (also with `--offline`), `trial.workspace_root` must
[lie outside your project](../skills/ajx/references/artifacts.md#keep-the-workspaces-outside-your-project)
(`validate`, `run` and `ci` end with exit code 2 when it does not), and `doctor` names
what a run would refuse in the output folder, with the run's own words: a file AJX
did not write under a name it writes, an attempt's folder without its `state.json`,
attempts older than a changed file or setting, or another `ajx` at work there. It also says when a run
would start no worker there: an attempt whose `[[setup]]` had begun and did not finish is never set up
twice, nor is its named environment made twice (also when a `[[preflight]]` in it failed), so `doctor` is `NOT READY` and names the way on (a new `output_dir`, or that attempt's folder
deleted once its cleanup is done), as `status` does. What a `[[preflight]]` made under `$AJX_RUN_TOKEN` is cleaned up first
when it failed or was cut, also in an attempt of v1.2.3; after that the attempt starts as before (not one with a named environment). ajx sees the token in the text of the preflight
and of a script or makefile that it names, for whatever that does with it, not deeper. With other attempts left to run it says so in one
line and stays ready. Only the Go CLI
checks its coordinator and names Python plugins it cannot load.
`doctor --offline` checks configuration only. It runs no sign-in, model or task
identity, preflight or container-engine command, prints one `SKIPPED (--offline)`
line for each check it left out, and never claims readiness: a passing run ends with
`CONFIG OK, SIGN-IN NOT CHECKED` (exit 0) and a failing one with
`NOT READY (offline)` (exit 1). In JSON, `offline` is `true`, `config_ok` holds
the result of the checks that ran, `skipped[]` lists the rest, and `ready` is
`null` when the configuration passed (`false` when it did not), so it is `true`
only after a full `ajx doctor`. The skipped `sign_in` check covers all an auth
profile checks about its own credentials: a login file, a required variable.
`run --dry-run` starts no worker. It prints the matrix plan as JSON on stdout,
also without `--json`; with `--json` the plan is the `plan` field of the `run`
document. It also saves that plan as `matrix-plan.json`, and a copy of the
task prompt as `task-prompt.md`, in the trial's output folder: `[trial]
output_dir`, by default `ajx-reports/<product>/<id>/` beside the trial file.
In a project that was renamed the saved file keeps the old paths until a real run.
When that lies in your project, tell your own test tools to leave it out ([why and how](../skills/ajx/references/artifacts.md#git-and-the-output-folder)).
A product that would lead out of `ajx-reports` (`../x`) needs its own `output_dir`.
`status`, the console and a later `run` read that file. Like a run, a dry run
takes the folder's lock, so it exits 3 while a run holds it. A dry run of
cleanup stages only (`--stages teardown`) needs recorded attempts, as the real
cleanup does; it writes nothing and prints a `Recovering original attempts`
progress line before the saved plan (on stderr with `--json`).
`validate` and `run --dry-run` warn, without changing the exit code, when the
task prompt still holds the placeholder text that `ajx init` wrote, and when
the trial has no `[[verify]]` check, so that no run could be verified, and for
each plain shell check that can never fail (`true`, `:`, `exit 0`, `/bin/true`,
`echo ...`). They warn too when a check throws away the error output of a command
that may need a sign-in (`! aws ... >/dev/null 2>&1`, `aws ... 2>&1 | grep -q x`):
AJX cannot see an expired sign-in there, and the check can pass for that reason
alone. No such warning is given for local programs (`grep`, `test`, `git status`, `curl`,
...), for another program whose failure fails the check, or with `allow_auth_errors = true`.
They warn too, as `doctor` and `run` do, of a command that hides a failure of its own. A plain
shell goes on after a command that fails, and only the last result counts: a check of
two lines passes when only its second line does. A pipe has the result of its last
program (`pytest | tail -5`), a loop that of its last round. The cure is
`|| exit 1` behind the command that the warning names, or `set -e` in the first line when
no command of the rest ends with an error on purpose; for a `[[teardown]]`, an entry for
each command. A last `|| echo ...` makes a check pass always, and is named too. A line that only sets a variable or prepares something gets no warning. And they
name a check's program that is not on this machine's `PATH` now, unless a `[[setup]]`
or `[[preflight]]` command may install it; a check inside an environment is not looked at.
AJX reads the everyday shapes of a shell line, not every one: no warning is no proof.
They warn, as `doctor` and `run` do, of what leads out of the copy to real things: a Terraform or OpenTofu
state or shared backend or a Vagrant machine among the starting files, and a variable of your shell such as `KUBECONFIG`,
`TF_WORKSPACE`, `DOCKER_HOST` or `DATABASE_URL` when a command, the prompt or a starting file names its tool
([the list](../skills/ajx/assets/real-things.json)). `terraform destroy` in a workspace then destroys your real
resources: AJX runs commands as you and does not stop them. Start from files without the state, or remove it in a
`[[setup]]` (`rm -f infra/terraform.tfstate*`). For a backend, remove `.terraform` there and write an override beside
the file: `rm -rf infra/.terraform; printf 'terraform {\n  backend "local" {}\n}\n' > infra/backend_override.tf`.
Write the paths so: after a `cd` in the same `[[setup]]` the warning stays. Set a variable under `[env]` to something
you can lose. The warning names files and variables, never a value. A database address (`DATABASE_URL`, `PGHOST`,
`MYSQL_HOST`, `REDIS_URL`, `MONGODB_URI`, `MONGO_URL`) on another machine is named whatever command reads it, also in
a `.env` or `.env.*` among the starting files (`apps/api/.env (DATABASE_URL)`): a workspace gets that file too when git
ignores it. Most `.env` loaders keep a value that `[env]` sets; one told to override, and a script that
sources the file (`. ./.env`), do not: start without the file there. Not seen: `.env` when all cells run in a container, a database on
this machine that only your source code reads, other names, `.envrc`, `~/.kube/config`.
They also name what has [one name in every folder](../skills/ajx/references/artifacts.md#each-attempt-has-its-own-docker-compose-project) of this machine:
your local Supabase stack (`project_id`), and a container or volume that a script starts with `docker run`.
They also warn when `[trial] max_budget_usd` is set and the
harness of a planned cell does not enforce it (only `claude-code` does): the
warning names the harness and its cells. For a harness declared in the trial
or loaded as a plugin it says that ajx cannot tell. The text dry run prints these
warnings on stderr, so stdout stays the plan. `init --check` gives the
warning about a check that can never fail too: as a note on stderr, and
in `warnings[]` with `--json`.
`validate`, `run --dry-run` and `doctor` also say what attempts share:

| Line | When | Way out |
|---|---|---|
| `NOTE ... use the same home folder` | two or more attempts without an environment profile | an `[environments.<name>]` profile gives each attempt a home of its own |
| `NOTE These commands run as you: ...` | a `[[setup]]`, `[[preflight]]`, `[[verify]]` or `[[teardown]]` command can do more than read or make files in the workspace, or an `http` check asks more than whether a server is up | [give each its own database, server or account](../skills/ajx/references/artifacts.md#what-the-trials-commands-can-reach), or nothing: it is only to know |
| `WARNING ajx cannot write and read .../.ajx-console ...` (the run) | that folder belongs to root or is closed, and the trial has a cleanup or a check that can reach something | make it yours: the line has the command. Else owed checks and cleanups ask in every later call |
| `WARNING parallel = N, and the check ...` | attempts run at once, and a check asks an address of this machine | `parallel = 1` |
| `WARNING the worker in image ... runs as root` (`doctor` and the run) | `[runner] type = "docker"` on Linux, and neither the image nor `args` names a user | `"--user", "<your uid>:<your gid>"` in `args` |
| `WARNING the worker in image ... works as user ..., who cannot write in ...` (`doctor` and the run; also beside a failed verdict) | the same, and the user of the image or of `args` has no right to write in the starting folder or a file in it: another number than yours, no group of yours. Rootless Docker: any user but root | the same; `"--user", "0:0"` with rootless Docker |

`validate` also gives the console page's "Best result" checklist: `advice[]`
holds all ten items with stable ids, and the text output ends with the items
still to do (`ADVICE`, then one `TODO <id>: ...` line each). Advice never
changes the exit code.

| Command | Main fields |
|---|---|
| `docs --json` | `topics[]` (`topic`, `path`), `source`, `quickstart`; with a topic: `topic`, `source`, `content` |
| `validate --json` | `ok`, `trial` (`id`, `product`, `path`, `sha256`), `prompt` (`path`, `sha256`), `runs[]` (`run_id`, `cell`, `repetition`, `harness`, `model`, `config`, `auth`, `environment`, `agent_configuration`, `backend`), `verify_checks`, `setup`, `teardown`, `preflight`, `identity_cmd_set`, `output_dir`, `warnings[]` (`cell`, `text`), `notes[]` (to know, nothing to accept), `profiles[]`, `advice[]` (`id`, `state`: `done` or `todo`, `title`, `text`, `fix`: null, or the `file` to edit and the `change` to make), `lines[]` |
| `doctor --json` | `ready`, `exit_code`, `harnesses[]` (`name`, `checked`: host, environment, runner or container, `installed`, `version`, `verified_live`, `resume`, `reporter`, `clean`, `telemetry`), `reporter` (`harness`, `model`, `auth`, `problems[]`), `cells[]` (`auth`, `auth_identity`, `task_identity`, `default_aws_identity`, `aws_profile_source`, `configuration`, `shell_startup`, `aws_settings_sources`, `warnings[]`, `problems[]`, `runner`, or for environment profiles `backend`, `backend_prerequisites`, `mount_probe`), `command_environments[]` (`cells`, `task_identity`, `preflight[]`, `warnings[]`), `verify[]`, `codex_sign_ins[]` (`file`, `used_by[]`, `copied_for[]`), `unchecked[]`, `runner_warnings[]` (a runner prefix ajx cannot judge), `never_started[]` (attempts whose worker a run never starts, with the way on; only when there are some), `sign_ins_not_proven[]`, `temporary_folder_left` (a folder of doctor that only root can remove; only when there is one), `lines[]`; with `--offline` also `offline`, `config_ok`, `skipped[]` (`scope`, `check`, `name`, `reason`) |
| `status --json` | `ok`, `exit_code`, `output_dir`, `stages[]`, `runs[]` (`run_id`, `dir`, `stages` (stage to status), `marks[]`, `verified`, `check_side` (where the checks ran, for an attempt in a container, or `null`), `worker_problem` (why the worker did not end well, or `null`), `output_lost` (what the disk did not take of the worker's output, or `null`), `checks_with_auth_errors[]`, `check_notes[]` (what makes a check's answer say something else than it seems to), `teardown_status`, `cleanup_confirmed`, `started` (false for a planned run with no stage yet), `project_folder` (what changed in the folder of the starting files while the attempt ran, as in `state.json`, or `null`), `abandoned` (`null`, or `stage`, `worker`: `runs`, `child_runs`, `ended`, `unknown` or `not_started`, `left[]`: what still runs, as `12 (node)`, `cleanup`: `not_run`, `cut` or `ran`, and `text`: the ajx that ran this attempt is gone in the middle of that stage), `never_started` (why `ajx run` never starts its worker, with the way on, or `null`), `stage_errors[]`, and `events[]` with `--tail N`), `cleanup_not_confirmed[]`, `changed_since[]` (what changed after the attempts were made; `null` when that is not known), `unsure_since[]`, `left_worker` (`null`, or what still runs although its reports were removed or moved, with the command that ends it; `ok` is then false) and, when recorded, `product_versions[]` and `images[]` (of the docker runner, with their ids); `project_changed[]` (the same in words, attempts that say the same together) |
| `results --json` | `ok`, `exit_code` (as `status`), `summary`, `output_dir`, `index`, `run_files[]` (report file names under `runs/<run_id>/`), `runs[]` (`run_id`, `state`: `finished`, `running`, `interrupted`, `error`, `unfinished` or `not_started`; `verified`, `cleanup`, `cleanup_confirmed`, `review_status`, `asks_total`, `asks[]`: the first three with `id`, `title`, `status`, `evidence[]`, `recheck`; `problems[]`, `missing_files[]`, `check_notes[]` and `checks_with_auth_errors[]` only when not empty), `cleanup_not_confirmed[]`, `changed_since[]`, `unsure_since[]`, `product_versions[]` (what the product was when the attempts ran) and `images[]` only when not empty; `project_changed[]` (as `status`, missing when there is nothing to say) |
| `compare --json` | `ok`, `exit_code`, `before` and `after` (`path`, `attempts`, `asks`: distinct asks, `null` when unknown; `runs[]`: `run_id`, `state`, `asks_known`, `asks`, `verified`, `verified_doubt` (what stands beside the outcome, or `null`), `harness`, `model`, `product_version`), `fair` (`true`: every condition was compared and is the same; `false`: one differs; `null`: none is known to differ, and one in `not_checked[]` could), `differences[]` (`what`, `before[]`, `after[]`), `not_checked[]`, `not_compared[]`, `warnings[]`, `asks` (`compared`, `counts.before`: `gone`, `still_there`, `may_be_same`; `counts.after`: `new`, `still_there`, `may_be_same`; `gone[]` and `new[]`: asks with `id`, `run_id`, `title`, `requested_behavior`, `recheck`, `attempts`, `seen_in[]`; `still_there[]` and `may_be_same[]`: pairs with `before`, `after`, `title_similarity`, `behavior_similarity`, `overall_similarity`, and for a doubtful pair `before_also_still_there`, `after_also_still_there`), `measured` (`attempts`, `verified`: per side `attempts`, `recorded`, `succeeded`; `metrics[]`: `name`, `before` and `after` with `values[]` and `median`, `change`), `caveats[]` |
| `run --json` | `ok`, `exit_code`, `output_dir`, `matrix_report`, `markdown`, `order[]`, `status` (the `status --json` document); with `--dry-run`, `plan` (the matrix plan) and `warnings[]` (`cell`, `text`) |
| `report --json` | `index`, `matrix_markdown`, `matrix_json`, `runs_rendered[]`, `synthesis`, `changed_since[]` |
| `export --json` | `run_id`, `dest`, `files[]`, `replacements` (label to count), `replacement_order[]`, `warnings[]`, `changed_since[]` (as `status`; not with `--ask`); with `--ask ASK-001 --format issue` (one ask as `<dest>/ASK-001-issue.md`, a Markdown text for a tracker or a coding agent) also `ask_id`, `format`, `masked` (kind to count), `masked_order[]` and `could_be_secret[]` (`lines[]`, `word`, and `crowd` for a word that stands in a crowd). That text is masked by pattern only (private keys, tokens and passwords, account and user names, home folders, e-mail addresses): the count goes to standard error. AJX cannot know every secret: the text says so at its top, and a person must read it once, from top to bottom, before it is posted. What is hidden: the value that belongs to a name such as password, token, secret or key, however the two are written (`NAME=VALUE`, a flag, a "value" field beside a "name" field, the lines under a name, a table column, an XML element, a Kubernetes Secret, an SQL statement), and all of it when it is a key in groups of capitals and digits (`ABCD EF2H IJKL`); a private key that a tool prints as plain text (the rows of hex under `priv:` or `prime1:`); a dump (`xxd`, `hexdump -C`, `od`) in which something is hidden, with its bytes; a wallet's phrase of 12 or more small words, behind its name (`--mnemonic`, `seed phrase`) or in quotes; a word that looks like a secret (letters and digits mixed) near such a name or in what a command that names one printed; common token shapes; the password argument of everyday tools (`mysql -pVALUE`, `redis-cli -a VALUE`, `vault login VALUE`); a value sent to a login command's input; and the same value again elsewhere in the text, but for a plain word (`postgres`), which is named there instead (see below), also as JSON, a shell string, an address, HTML or base64 writes it. This also hides some harmless words near such names. Not covered: a password made of letters alone, or that reads like words, in a sentence; a password shorter than 6 characters, one that looks like a variable (`$name`), or one that the run cut or broke over two lines, where it stands again; a random value of lowercase letters and digits alone (`openssl rand -hex 32`) with no name near it; and a password that a tool AJX does not know takes without a name. `could_be_secret[]` names what is left and could still be one: each word of six signs or more that is not all letters or all digits and that its look does not explain (`p@ssword`, `letmein!`, `Tiger(moon)45`), each plain word or number that was hidden once, in whatever form (`-d 'password=VALUE&x=1'`, `**Password:** VALUE`, `password: string = "VALUE"`, `--user app:VALUE`, base64), and stands again, also behind a written line end (`\n`, `%0A`), a colour code or an option of one letter (`-pVALUE`), but not where letters or digits go on behind it (`postgres` in `postgresql`), nor, below 8 signs, behind other letters (`art` in `restart`) (of a longer hidden text the first word counts, each word behind a sign, and three more that are not ordinary: of a sentence AJX does not name all words), what is left behind a hidden value on its line, each key in groups that no rule hid, and each row of 12 or more small words, which can be a wallet's phrase or a list of packages, the most likely first: what looks like a password or was typed in a command or a sentence comes before what a program printed. Words of one kind in lines that are alike, as in the log of an install, are a crowd (`crowd` is its number) and come last. Last come the rows of 8 or more hex pairs with colons (`key` is true, `word` is how the first one begins, rows below each other are one): a key that a tool printed, or a fingerprint. Standard error always shows each of these. It shows all the words with their lines when they are 20 or fewer, or says that it names none, which proves nothing. When they are more it shows the first 20, one line for each crowd with its number of words, and names `<ASK-ID>-words.txt` beside the issue text (also in `files[]`), which holds the whole list; do not post that file. A version, a date, a path, an option, a variable, a call (`run(name)`), an ordinary word, name or number, a package with its version, a short hex id, or an id with its name in front is not listed, and neither is a password that looks like one of these, has blanks in it, is made of ordinary words with `:` `;` `,` `=` or `/` between, or begins or ends with a sign that ordinary text puts there (`#name`, `@name`, `name*`, `name?`) and stands in no quotes: neither a short nor an empty list says that the text holds no secret. The person reads the whole text before posting. AJX never files it |
| `init --json` | `dir`, `trial_file`, `prompt_file`, `prompt_sha256`, `written[]`, `kept[]`, `trial_id`, `harness`, `reporter`, `valid`, `problem`, `missing[]`, `next[]`, `next_argv[]`, `next_when[]`, `next_note`, `template`, `templates[]`, `warnings[]` (`cell`, `text`) |
| `plugins --json` | `harness[]`, `auth[]`, `runner[]`, `check[]` (`name`, `source`, and the same attributes as the text listing), `notes[]` |
| `version --json` | `version`, `implementation`, `build`, `skill_fingerprint`, `skill_resources` |
| `update --check --json` | `status` (`current_version`, `release`, `cli_update_available`, `skill_update_available`, `skill_installed`, `newer_than_release`, and for the `ajx` inside the skill `skill_cli_update_available`, `skill_cli_version`, `skill_cli_build`), `updated`, `message`; updating adds `scope` (`all` or `cli`) |

When a `--json` command fails, it prints the usual error line on stderr and a
document with `ok: false`, `exit_code` and `error` (`type`: `trial_file_error`,
`usage`, `console_error`, `locked`, `stage_refused`, `cleanup_unconfirmed`,
`interrupted` or `error`; `message`) on stdout. This includes missing arguments
and malformed options; for these `message` is the whole sentence that follows
`error: ` on stderr. Help remains human-readable.
`ajx console state`, `since`, `wait` and `list --json` print the console's own
JSON, as in the Python CLI.
`ajx console stop --all --json` prints `consoles[]` (`pid`, `trial`, `folder`,
`other_folder`: outside the current folder) and `count` before it stops them;
`--all` must be written in full there, in both CLIs. A console that was not
stopped is named on stderr and makes the exit code 1, with `--json` too.

`init --no-input` provides headless next steps; commands quote accepted paths,
including spaces, and `next_argv` supplies argument arrays for direct execution.
The order is given once: fill what `missing` lists, `ajx validate`, `ajx doctor`,
then `ajx console <dir> --no-open` when a person is present or `ajx run` when
unattended. In `next` and `next_argv` the commands are validate, doctor, run,
console; `next_when` has one entry per command (`always`, `always`,
`unattended`, `person_present`). Run only one of the last two, as `next_note`
says in words.
`doctor --json` includes `coordinator` readiness for local process control,
with specific problems and remediation when a sandbox prevents it.
`status --json` includes the observed `runner` state, `other_runs` (only while
another run of the same trial file works in another output folder: its number, start and folder) and a
`runner_state` per attempt. A missing or unrelated folder is an error; a valid
unstarted trial has an empty run list. Cleanup is confirmed only from recorded
cleanup results. `results` reads the same saved files as `status` and adds each
run's `review_status` (as `run.json` saved it when the report was rendered) and
first asks; it renders nothing and calls no model. It is about 4 KB for three
runs, about 1.4 KB a run: every saved value is cut to one printable line and
ends in `...`, a value that is not text shows as `(not text)`, and at most
eight evidence ids, check names and problems are listed; `asks.md` has the full
text. `problems[]` says what needs attention in a run: a stage that failed, was
interrupted or is still running, a report that was not rendered, report files
or a `run.json` that are missing, no recorded outcome, a recorded cleanup that
is not confirmed, credential errors in checks, a worker that did not end well,
an attempt whose ajx is gone, or an `asks.json` that is
missing or unreadable or holds no register because the reporter failed (then
`asks_total` is `null`, not `0`). A failed check alone is not a problem: read
`verified`. An attempt whose stage was cut (`INT`), the worker's too, is one: `run` and `status` exit 1 also after a rerun finished the rest, in both CLIs. `cleanup` is `null` when the run recorded no cleanup. It is `unfinished` from the moment the cleanup starts until its last command ends, so also after a cleanup that was interrupted. `console since` and `wait` retain `trial_error` and
`process.stale_lock`, so invalid configuration or a vanished runner cannot
look like an ordinary idle trial.

## Before and after a product change: `ajx compare`

```sh
ajx compare <before> <after> [--json]
```

After a product change and a fresh run, `compare` says which asks are gone,
which are still there, which are new, and how time, tool calls and failed
calls changed. Each side is a run folder (`<output>/runs/<run_id>`, one
attempt) or a `trial.toml`, its folder or a trial output folder (every attempt
in it). It reads saved files only, writes nothing and calls no model, so the
same two inputs always give the same answer.
A planned attempt that a side does not hold, because it never began or was deleted, is named in `warnings[]`. While ajx asks
which reports stay after a kill, `compare` ends with 2 and says that question, as `results` does.

Ask ids belong to one run (`ASK-001` of one run is not `ASK-001` of the next),
so asks are matched by the words of their title and requested behavior:

| Group | Meaning |
|---|---|
| Still there | Reported on both sides with the same title and the same request, word for word (only spacing may differ). |
| May be the same | Not word for word, but the titles, the requests or both texts together share at least 40% of their words (small words such as `the` and `to` and a plural `s` are left out, and a word counts by its first six letters). Both texts are shown, most alike first; a person judges. |
| Gone | Reported before, and no ask after is even that much alike. |
| New | Reported after, and no ask before is even that much alike. |

`compare` never says an ask was fixed: it sees asks, not causes. An ask
written again in all new words shows as one gone and one new. One attempt on
each side is not proof; with more attempts the measured values are the middle
value of each side and every ask says in how many attempts it was seen.

When the sides differ in product, harness, harness version, model, agent
settings, tool permissions, skills and agent profile, time limit, runner, image, network, memory and other limits, mounted
folders (by content), package caches, kind of machine ajx ran on, task text, checks or reporter, or in the share of attempts with each
value, the first line says so (`fair` is `false`): such a pair is not a
fair compare. So it does when the attempts of one side ran side by side
(`parallel`) and those of the other did not: then the times have no `change`,
because attempts that run at the same time can slow each other down.
Where the records of both sides do not say which model ran (the transcript is on another machine, behind `ssh` for
example, or the agent used its default), the models that were asked for are compared: `model asked for`. A model that
only one side recorded counts as different. A condition that could not be
compared is in `not_checked[]`, and `fair` is then `null`, never `true`. Two do not count for that: `own agent folders`,
because your own agent settings are never fully compared, and the `harness version` inside an image, when the image is the same.
ajx keeps only the number of an agent's version, or nothing of it, while a key or sign-in of an earlier attempt is missing or was renewed
(`2.1.400 (the rest is not kept)`, `not kept: ...`). Another number is another version (`fair` is `false`). The same number, or none, does not
tell, unless both ran in one and the same image: then `harness version` is in `not_checked[]`, `fair` is `null`, and `warnings[]` shows the numbers that each side recorded. `matrix.md` and
`index.html` say it as `harness_versions_note`.
The two output folders' records
also tell whether the `[env]` values, the worker's command, `shell_startup` (not applied in an environment), the setup and task
inputs and your own agent folders (`~/.kiro/skills`) were others; ajx says only that they
differ. So they do for the `[auth.NAME]` table of the worker and of the reporter: `[auth] args`, `[auth] env values`,
`[auth] unset` and `[auth] isolates_config` (`reporter's [auth] args`), and for a key of the cell that a plugin reads (`cell key speed`).
A pair that differs there is not fair, and its agent settings are not called the same. The sign-in itself is never compared: its `type`,
`region`, `provider` and `required_env`, `isolates_config` when the types differ or when it only says what holds without it, and `env` or `unset`
when each variable in it is one that chooses the account or the provider (`ANTHROPIC_API_KEY`, `AWS_PROFILE`, `*_BASE_URL`). ajx keeps no value,
so `args` that only choose an account count as different. What it cannot judge is `not_checked[]` when it differs: a `codex_home` whose settings the
worker loads too (`config = "user"`), a key that a plugin's sign-in reads, the `env`, `unset` or `isolates_config` of the reporter's own sign-in, and
those of an attempt that was cut before they were recorded. For attempts of an ajx that did not record these keys,
`not_checked[]` holds `[auth] and other cell settings` and `reporter's [auth] settings`.
A runner's other settings (its `args`, for example) are `runner settings`: the setting
is named, never its value. A `[runner]` image given by a name is compared by
the id it had then (`runner.image.json`). When some attempt has no recorded id, `image` is
`not_checked[]` when the names are the same, for a name can be given to another image, and when they cannot tell (a tag beside a digest).
The same digest is the same image. A stopped attempt has no `run.json`: its tool permissions, skills and agent profile, time limit, runner, image, network, limits, mounted folders, package caches and kind of machine are then `not_checked[]`, and its product, harness, model, agent settings and task text count as different. The folders in a `[runner]`'s `mounts`, `-v`,
`--mount` or `--env-file` are compared by path only, so `mounted folders` is then `not_checked[]` too. What `compare` never looks at is in `not_compared[]`, and on the
line `Never compared:`. One of them is what a command reads outside the trial folder: a check can call a script or a `make` target
of your project, and ajx does not know it. Each check that runs a command is named there, and the first line of a fair pair says
that it is fair only as far as ajx looked. The pair is not fair either when the two output folders' records
(`input-files.json`) differ in the files in the trial folder (a check can read each of them) or in the starting files; then the text does not call the checks the same, and
names each file with a short digest or `not there`. Each attempt notes how its starting files differ from that record as it begins (`starting_files` in its `state.json`), so two attempts of one
folder are compared by what each of them got. It notes the same of the files in the trial folder before its `[[setup]]` and before and after its checks (`trial_files`): a check's file that was edited while a later attempt
worked makes the pair not fair, and one that changed while the checks ran, or that a command of the trial may have changed, is `not_checked[]`. A file that only came there while the attempts ran (`junit.xml`, a snapshot, your notes) and a log that grew hold nothing up: they are named at the end of `not_compared[]`, for a check can have read them. An attempt without these notes (an older ajx) has files that are not known. A folder without
that record (an older ajx, a run folder copied out of its output folder), a saved output
of ajx and a digest made with another key cannot be compared: `not_checked[]` then holds
`files in the trial folder` or `starting files`. The text then names the conditions that are the same and the
ones some run did not record (`not_checked[]`), and shows a hash by its first
12 characters, or whole when two hashes start alike; the JSON holds it whole. A run that did not finish or did not pass its checks is named in
`warnings[]`. Exit code 1 means a side cannot say what its asks were (no run,
or an attempt whose `asks.json` is missing, unreadable or without
`extraction_status` `ok`): then no ask is called gone or new. Giving the same
run on both sides is an error (exit code 2). Text from the run folders is data:
it is printed as one clean line, cut, and never acted on.

## Headless evaluation: `ajx ci`

`ajx ci` runs a complete, already briefed trial in a pipeline and decides whether
the product met the declared target. It never prompts, opens a browser or waits
for a login.

```sh
ajx ci usability/trial.toml --output "$AJX_RESULTS_DIR" \
  --policy usability/acceptance.toml --timeout-grace 60 </dev/null
```

It performs these steps, in order:

1. Loads the acceptance policy, then runs the same checks as `ajx validate`.
2. Refuses an output folder that already holds attempts, unless `--allow-reuse`
   (resuming never repeats a finished task, so a reused folder does not test a
   new product revision; when ajx sees that the product is another one now, or
   cannot tell, it [refuses that too](#what-ajx-ci-does-not-cover)). When an earlier ajx was killed there and
   the folder was emptied since, plain `ajx ci` goes on, for you ordered new attempts: the result names where ajx keeps the old reports and which cleanup is still owed (`earlier_attempt`, a warning; it does not change the decision). With `--allow-reuse` it [asks first](../skills/ajx/references/artifacts.md#reports-that-a-later-attempt-deletes), exit code 2. It also refuses, with or without `--allow-reuse`, when
   a file it would replace was not written by AJX: another tool's `junit.xml` or
   `index.html` in a shared `reports/` folder, or a link. The message names each
   file; nothing is started and no file changes. Other files in the folder stay
   and are no obstacle.
3. Writes a provisional `ci-result.json` with decision `inconclusive` (reason
   `incomplete`), so a job killed later still leaves a non-passing result. With
   `--allow-reuse` it does so before it asks the product for its version.
   When the trial has no `[[verify]]` check it stops here (reason `no_checks`):
   no attempt could show the task was done, so nothing is started.
4. Runs the same checks as `ajx doctor` and saves them in `ci-doctor.txt`. When
   doctor reports a problem, it stops before any worker starts (reason
   `not_ready`), unless `--skip-doctor`. A sign-in that was asked and failed is
   such a problem, so an expired login costs no agent call; a trial whose own
   step makes that sign-in names it in `signs_in` in the `[[setup]]` or
   `[[preflight]]`. When doctor could not check everything
   (its exit code 4), the run goes on, and the result has `doctor.ready` `null`
   and the warning `doctor_unchecked`: read `NOT CHECKED` in that file.
5. Runs the planned matrix like `ajx run`, with the same lifecycle, cleanup and
   evidence.
6. Evaluates each planned attempt from its recorded files and writes
   `ci-result.json`, `junit.xml` and `ci-summary.md`.

| Option | Meaning |
|---|---|
| `--output DIR` | output folder for this evaluation, instead of the trial's `output_dir` |
| `--result FILE`, `--junit FILE` | where to write them (default: in the output folder); an existing file is replaced only when it is empty or AJX wrote it |
| `--policy FILE` | acceptance policy, below |
| `--min-success-rate R` | the verified-success rate each cell needs, 0 to 1 (default 1: every attempt) |
| `--require-cleanup` | unconfirmed cleanup fails the evaluation. After a failed `[[setup]]` ajx starts no `[[teardown]]` that could reach your own things, and in CI nobody can answer: let a last step that always runs remove what carries the run's token (`run_token` in each attempt's `state.json`) |
| `--allow-reuse` | resume an output folder that already holds attempts |
| `--timeout-grace S` | after SIGINT, SIGTERM or SIGHUP, wait at most S seconds for cleanup, then end what still runs, write the result and exit 130 (see [below](#when-the-grace-time-ends)) |
| `--cells A,B` | evaluate only these cells or model groups |
| `--no-synthesis` | skip the model-written matrix synthesis (at most one reporter call, see [the synthesis](#the-synthesis-and-its-model-call)) |
| `--skip-doctor` | run even when doctor reports problems (recorded) |

Command-line options override the policy file. An `ajx status` of a CI
evaluation takes the output folder: `ajx status "$AJX_RESULTS_DIR"`.

### When the grace time ends

`--timeout-grace` bounds the cleanup, not the stop of the agent. When it ends,
with `0` at once:

- a command that still runs, a `[[teardown]]` too, is killed with everything in its session, a child of `timeout` too. A program
  that moved to a session of its own (`setsid`, a daemon) is not seen;
- the agent is ended as at any stop: `TERM`, then `KILL` after a second. `ajx ci`
  writes its result first and then waits until the agent has ended, 6 seconds at
  most. An agent that obeys `TERM` ends in a moment;
- what `ajx ci` could not see end is named (reason `still_running`), with its
  number or its container and the command that ends it. Only the client of
  `docker run`, `docker compose up` or `docker exec` is a process of a command:
  its container, or the command in it, can stay at work. ajx says so, and to look
  with `docker ps`, because it cannot tell which container it was. After
  `docker run` no repeated cleanup confirms by itself: remove the container, then
  say so with `--cleaned-by-hand`. When the `[[teardown]]` failed as well (the
  container still held its network or volume), was cut or never ran, ajx first
  names the command without the flag, which runs it again. After
  `docker exec` it names the container, and a repeated cleanup confirms only
  when docker says that this container does not run any more: else end the
  command in there, then add `--cleaned-by-hand`. After `docker compose` ajx
  asks docker the same about the containers of this attempt;
- the reason `cleanup_not_confirmed` names each attempt whose cleanup did not
  finish. The reason `interrupted` has the command that goes on: this one with
  `--allow-reuse`. It runs such a cleanup from its start, so write `[[teardown]]`
  commands that can run twice, and then the attempts that did not start.

### Acceptance policy

```toml
schema_version = 1

[acceptance]
min_success_rate = 1.0     # verified-success rate each cell needs, over its planned attempts
min_repetitions = 1        # verified attempts (passed or failed) each cell needs
require_cleanup = true     # unconfirmed cleanup fails the evaluation
require_reports = false    # an unfinished report makes the evaluation inconclusive
required_cells = ["cc-sonnet", "codex"]   # cells the plan must include
```

Unknown keys are an error, so a misspelled setting cannot be ignored silently.
Rates must be finite numbers from 0 to 1; `min_repetitions` must be a
non-negative integer (default 1).
The result records the policy file's SHA-256. With `require_reports = true`,
incomplete reviews and missing or empty report artifacts are inconclusive.

### How the decision is made

Only the trial's deterministic `[[verify]]` checks count. An attempt passes when
`verify.json` says `succeeded` and no check printed credential or permission
errors. It fails when the checks report `failed` or `partial`. Any other attempt
has no trustworthy outcome: it is missing, stopped with a stage error,
interrupted, its checks did not run, its checks hit credential errors, or its worker did not
end well (`worker_failed`, below).

**A worker that did not end well is never `passed`.** Checks can hold on the
starting files ("the tests still pass"), so they do not show that a worker did
the task when it exited with an error, was ended by a signal, reached
`timeout_seconds` or was interrupted. When every check passes after such a
worker, the verified outcome is `worker_failed`, not `succeeded`, in every
command, file and page; the count of passed checks and the reason stay beside
it. `ajx ci` counts the attempt as one without an outcome (`inconclusive`).
This also holds for an agent program that exits non-zero after good work: read
the run, or wrap the program so that it exits 0 when its work is done. A check
that fails still counts as `failed`, and the reason stands beside it: such a
check judged only what the worker left behind.

**A check that hit credential errors is never a plain pass or failure.** It
measured AJX's access. `ajx ci` counts the attempt as `untrusted`; `status`,
`results`, `compare`, `console since` and the pages say so beside the outcome
(`verified_doubt`), and none counts it as verified. AJX looks for the words of
such errors in a check's error output. In its standard output it looks only when
the command sends its errors there (`2>&1`), and it then leaves out the line of a
passed test, words that `expect_stdout` asks for and words that stand in the check's
own command. Unless a program that signs in (`aws`, `gcloud`, `az`, `gh`,
`kubectl`, `terraform`, ...) runs in the command, only whole sentences count there
("An error occurred (ExpiredToken) when calling ...", "Unable to locate
credentials"), not a bare word such as `AccessDenied` or `401 Unauthorized`: test
runners print those for a good product. What a check throws away
nobody can see: `validate` warns about it, and `ajx ci` prints the warning and
records it as `check_errors_hidden`.

**A check whose program is not there is named.** It still counts as failed, for the
worker may have been asked to install that program. But every place that shows the
verdict says beside it that a program was not found, `verify.json` lists the check in
`checks_without_program`, and `ajx ci` adds the warning `check_program_missing`. AJX sees
it by the exit code (127, or 126 for a program that could not be started) and by the
shell's own words in the error output (`sh: 1: jq: not found`), which can stand beside a
check that passed (`! jq ...`).

Each cell is judged separately, so a good average cannot hide a failing cell:

- **failed**: the cell cannot reach the target even if every attempt without an
  outcome had succeeded; or cleanup is not confirmed and the policy requires it.
- **inconclusive**: the target depends on attempts without an outcome, a cell has
  fewer verified attempts than `min_repetitions`, the trial has no `[[verify]]`
  checks, doctor reported a problem, or the run stopped early.
- **passed**: every cell reaches the target and nothing above applies.

A check that could not be made (`not_made` in `verification.checks[]`: its container
had ended, for example) is not a failed one: when no other check failed, the attempt has
no outcome and the evaluation is `inconclusive`.

An empty asks list, a zero exit code from the worker or a finished report never
counts as success.

### Exit codes

| Code | Meaning |
|---|---|
| 0 | passed |
| 1 | failed |
| 2 | invalid configuration: trial file or policy error, or an output folder that is not fresh |
| 3 | locked: another `ajx` is running this output folder, or the worker of a killed one still runs and its reports were removed or moved |
| 4 | inconclusive |
| 130 | interrupted (SIGINT, SIGTERM or SIGHUP); cleanup was attempted first, or `--timeout-grace` expired |

### `ci-result.json`

| Field | Content |
|---|---|
| `schema_version` | `1` |
| `tool` | `name`, `implementation` (`go`), `version` |
| `started_at`, `finished_at` | UTC timestamps |
| `decision`, `exit_code` | as above |
| `reasons[]` | `code`, `severity` (`failure`, `inconclusive` or `warning`), `message`, and `run_id` or `cell` when specific |
| `trial` | `path`, `id`, `product`, `sha256` of `trial.toml`, `prompt_sha256` |
| `plan` | `sha256` (the plan ID the AJX Console approves: trial file, task prompt, starting files and the trial's plugins; `null` when those files are too large to fingerprint, over 2000 files or 64 MB), `runs[]`, `cells[]`, `verify_checks`, `only_cells[]` |
| `policy` | the effective policy and the file's `path` and `sha256` |
| `validate`, `doctor` | their warnings and output lines; doctor's `ready` and `file` |
| `runs[]` | per planned attempt: `run_id`, `cell`, `repetition`, `harness`, `model`, `outcome` (`passed`, `failed`, `missing`, `error`, `interrupted`, `untrusted`, `not_run`, `worker_failed`, `check_cut`), `worker_problem` (why the worker did not end well, or `null`), `stages`, `stage_errors[]`, `execute_seconds`, `verification` (`outcome`, `passed`, `total`, `checks[]`, `checks_with_auth_errors[]`, `checks_without_program[]`, `check_notes[]`), `cleanup` (`status`, `confirmed`), `report_complete`, `artifacts` (report, journey, asks, run/verify/state JSON, measurements) |
| `cells[]` | `cell`, `planned`, `passed`, `failed`, `unknown`, `success_rate`, `target`, `status` |
| `coverage` | counts: `planned`, `recorded`, `verified`, `passed`, `failed`, `unknown`, `cleanup_confirmed`, `reports_complete` |
| `pages` | digests of `ci-summary.md` and `ci-doctor.txt` as ajx wrote them last, by their path as seen from this file: with another one there, the next `ajx ci` knows that somebody changed it |
| `artifacts` | `output_dir`, `matrix_report`, `matrix_json`, `matrix_markdown`, `result`, `junit`, `doctor` |

Reason codes: `invalid_config`, `output_not_fresh`, `not_ready`, `locked`,
`interrupted`, `run_error`, `incomplete`, `run_missing`, `stage_error`,
`verification_missing`, `verification_cut`, `verification_untrusted`, `worker_failed`, `verification_failed`
(warning), `check_errors_hidden` (warning), `check_failure_passed_over` (warning),
`env_taken_as_text` (warning: a value under `[env]` holds `${NAME}` and stays that text, so the verdict can be wrong; the message names the way that works),
`check_program_missing` (warning), `check_note` (warning: a check is in doubt, its answer can say something else than it
seems to, for example because a program from before the attempt can have answered it; the decision stands), `success_rate_below_target`, `insufficient_evidence`,
`insufficient_repetitions`, `no_checks`, `cleanup_not_confirmed`, `cleanup_by_hand` (warning: the person confirmed it, and
the message names each `[[teardown]]` command that had not ended well and was not run again), `still_running`,
`reporting_incomplete`, `artifact_write_error`.

The log also holds each other warning of `validate` and `doctor` that can make the
verdict wrong or the run dangerous, as `ci: WARNING ...` before the decision, when the workers ran: a
cell key that ajx does not know, cells that start the same command, checks that
attempts with `parallel` can answer for each other, a check that always passes, a spend cap that the
agent does not enforce, and the like. The log names only the kind, for others read it and any text of a trial can hold a secret; `ajx validate` shows the line itself. They change no decision and are no reason.

A trial with no `[[verify]]` check ends at once: `inconclusive` (exit `4`) with
the reason `no_checks`, before `doctor` and before any worker starts. The
result, JUnit and summary files are written and say that nothing was run; there
is no `ci-doctor.txt` and no `runs/` folder, so `ajx status` has nothing to
read there (as after a `not_ready` ending).

When the trial file cannot be loaded, the output folder is unknown: the result is
written only where `--result` or `--output` points.
An invocation refused because the folder is busy or already contains attempts
preserves the previous result. Failure to write a provisional result stops
execution before a worker starts; failure to publish final results returns
nonzero. Keep separate result paths for separate evaluations.

### `junit.xml`

One `testsuites` document with two suites:

- `ajx.<trial-id>.runs`: one test case per planned attempt (`classname`
  `ajx.<trial-id>.<cell>`, name the run ID, time the worker's wall clock, or no `time` when it is not known). A
  failed verification is a `<failure>`; an attempt without a trustworthy outcome
  is an `<error>`. `<system-out>` lists the checks, those in doubt with the reason, stage errors, cleanup status
  and the report's path.
- `ajx.<trial-id>.acceptance`: one test case per cell's success-rate target, plus
  "verification checks defined", "cleanup confirmed" and "evaluation completed".
  "cleanup confirmed" is skipped when the result holds no recorded attempt and no unconfirmed cleanup.

A policy may tolerate some failed attempts. JUnit still reports those individual
failures, so configure your CI publisher accordingly when the acceptance target
is below 100%. The CLI exit and `ci-result.json` hold the policy decision.

### `ci-summary.md`

A Markdown view of the result, written in the output folder after
`ci-result.json`: the verdict first, then the reasons, the checks per attempt,
time and cost, the top asks, and where the files are. Check names, ask titles
and messages are cut to one line and escaped, so reported text cannot add
links, HTML, images, issue or commit references or `@mentions`. The escaping
puts invisible characters into such text: copy commands, paths and numbers
from `asks.md` and `ci-result.json`, not from the summary. It lists at most 25 attempts, 12
reasons, 12 failed checks, 12 checks in doubt and 5 asks, and is cut at 60,000 bytes so that it
fits a comment. `ci-result.json` has every attempt, reason and check; each
run's `asks.md` has its asks.

When you changed the file, the next `ajx ci` in that folder keeps your version
beside the new one as `ci-summary.earlier.md` and says so on standard error; so
it does with `ci-doctor.txt`. It knows its own version by `pages` in
`ci-result.json`. Without that note (an older ajx wrote the file, or you name
another `--result`) it keeps the file too: each evaluation writes "inconclusive"
first, and that differs. `junit.xml` is written anew: keep no notes in it.

When `GITHUB_STEP_SUMMARY` is set, as it is in GitHub Actions, `ajx ci` appends
the same text to that file, so the job page shows it. `ajx ci` posts nothing and
reads no token. To post the summary as a pull request comment, add a step of
your own that does it. These are the parts of a job, not a whole workflow:

```yaml
    permissions:
      contents: read
      pull-requests: write
    steps:
      - name: Agent usability check
        run: |
          rm -f "$RUNNER_TEMP/ajx/ci-summary.md"
          exec ajx ci usability/trial.toml --output "$RUNNER_TEMP/ajx" --timeout-grace 60 </dev/null
      - name: Comment the summary on the pull request
        if: ${{ !cancelled() && github.event.pull_request.head.repo.full_name == github.repository }}
        env:
          GH_TOKEN: ${{ github.token }}
          PR_NUMBER: ${{ github.event.pull_request.number }}
        run: |
          test -f "$RUNNER_TEMP/ajx/ci-summary.md" || exit 0
          gh pr comment "$PR_NUMBER" --repo "$GITHUB_REPOSITORY" \
            --body-file "$RUNNER_TEMP/ajx/ci-summary.md"
```

The `rm` is for a folder that a cache brought back: when `ajx ci` refuses it, the
summary of the earlier job would be posted as this one's.

Keep the `exec`, keep `ajx ci` the last command of its step, and do not pipe
its output (`| tee`): in a pipe the `exec` has no effect. The step needs bash
or sh, so a Linux or macOS runner.

When a job is cancelled or a step reaches its time limit, the runner signals
only the step's shell. A shell that waits for `ajx ci` does not pass the signal
on: the shell ends, the step shows as cancelled or timed out, and `ajx ci` and its
worker keep running until the job ends. Then the runner kills the processes it
started, and no cleanup runs. With `exec` the shell becomes `ajx ci`, so the
signal reaches it: it stops the worker, starts cleanup and exits 130. The
runner signals again after about 7 seconds and kills after 10, so a teardown
that needs longer is cut short; `ci-result.json` then says
`cleanup_not_confirmed`. The [GitHub Action](#github-action) below passes the
signal on by itself, under the same time limits. In a job that runs in a
container (`container:`), the signal reaches neither: the runner signals
`docker exec`, which does not pass it on.

Each run of the comment step adds a new comment.

The condition skips pull requests from forks, where the token cannot comment;
the step summary still works there. Dependabot pull requests also get a
read-only token. The file names local paths and whatever the checks and asks say. Review what a
public comment would show before you turn the step on. An invocation that is
refused because the output folder is busy, holds another tool's file, holds
attempts and `--allow-reuse` was not given, or holds the attempts of another trial, leaves an earlier `ci-result.json`,
`junit.xml` and `ci-summary.md` as they are, says so, and still appends its
refusal to the step summary. If the summary cannot be written,
`ajx ci` says so, removes an older `ci-summary.md` and keeps its decision and
exit code. A `GITHUB_STEP_SUMMARY` inside the output folder, or one that names
the result, JUnit or doctor file, is refused.

### GitHub Action

This repository is also a GitHub Action. It gets `ajx`, runs `ajx ci` on one
trial and hands on the result. A whole workflow:

```yaml
name: Agent usability
on:
  workflow_dispatch:
permissions:
  contents: read
jobs:
  ajx:
    runs-on: ubuntu-latest
    steps:
      - uses: actions/checkout@3d3c42e5aac5ba805825da76410c181273ba90b1 # v7.0.1
        with:
          persist-credentials: false
      # Install the harness that the trial names here.
      - name: Agent usability check
        id: ajx
        uses: royosherove/ajx@COMMIT
        with:
          trial: usability/trial.toml
      - name: Say what was decided
        if: ${{ !cancelled() }}
        env:
          VERDICT: ${{ steps.ajx.outputs.verdict }}
          RESULTS: ${{ steps.ajx.outputs.results-dir }}
        run: echo "ajx decided $VERDICT; the files are in $RESULTS"
```

Replace `COMMIT` with the full 40-character ID of a commit of this repository
that holds `action.yml`. No release holds it yet, so no release tag works there.

**A trial with a real harness calls a paid model, so every run of this workflow
spends money.** Choose with care what starts it: `workflow_dispatch` above runs
only when someone asks; `pull_request` would run on every push to every pull
request.

| Input | Meaning |
|---|---|
| `trial` | the trial file or its folder, relative to the workspace (required) |
| `version` | `source` (default) builds `ajx` from the Action's own commit with the Go on the runner; a release tag such as `v1.2.3` downloads that release and checks it against the release's `SHA256SUMS` |
| `output-dir` | folder for the result files; it must hold no earlier evaluation and no other tool's file under a name `ajx ci` writes (default: a new folder under the runner's temp folder) |
| `policy` | an acceptance policy file, passed as `--policy` |

| Output | Meaning |
|---|---|
| `verdict` | `passed`, `failed` or `inconclusive` |
| `exit-code` | the exit code of `ajx ci` |
| `results-dir` | absolute path of the folder with what `ajx ci` wrote (`ci-result.json`, `junit.xml`, `ci-summary.md`, and `ci-doctor.txt` when the trial has a check); empty when it wrote no result |

The step ends with the [exit code](#exit-codes) of `ajx ci`: `0` is `passed`,
`1` is `failed`, every other code is `inconclusive`. So the step fails unless
the verdict is `passed`. The outputs are set either way: read them in a later
step with `if: ${{ !cancelled() }}`. When the Action stopped before `ajx ci`
ran (`ajx` could not be fetched, the Action refused an input, or a cancel came
first), `verdict` is `inconclusive`, `exit-code` is `2` (`130` after a cancel)
and `results-dir` is empty. The job page shows the step summary that `ajx ci`
writes. The worker runs as the same user as the step, so treat the outputs as a
report, not as proof against a worker that tries to cheat.

- `version: source` with a full commit ID fixes the code and every dependency.
  The Go compiler is the runner's: it must be the Go version that `go.mod`
  names, or newer. An older Go fetches that version itself, unless
  `GOTOOLCHAIN=local` is set, as `actions/setup-go` does; then use
  `actions/setup-go` with `go-version: stable` before this step.
- A release tag is a name that can be moved, and releases up to `v1.2.3` write
  no `ci-summary.md` and no step summary.
- The Action reads no secret and no token, installs no harness, posts no
  comment and uploads nothing. Install the harness in a step before it, and
  pass what the harness needs as `env:` on the Action's step.
- Do not run it under `pull_request_target`: the trial and the product come
  from the checkout, and that event would run a fork's code with your secrets.
- When the job is cancelled, the Action passes the signal on, so `ajx ci` stops
  its worker and cleans up; a cancel that comes before `ajx ci` has started
  keeps it from starting. What the model did until then is still paid for.
- Lines that the trial prints are not obeyed as workflow commands. This too
  guards against accident, not against a worker that tries to cheat. A harness's
  own `::add-mask::` line is not obeyed either, so do not rely on one to hide a
  value in the log: mask it in a step before the Action.
- It needs `bash` and a Linux or macOS runner.

### What `ajx ci` does not cover

- No regression gate or `baseline-comparison.json`. [`ajx compare`](#before-and-after-a-product-change-ajx-compare) reads a before and an after by hand; it gates nothing.
- No `ajx improve` loop, automatic product changes or candidate promotion.
- Time, token, tool-call and cost limits are not part of the policy.
- No aggregation of shards run by separate jobs.
- A hard kill (SIGKILL, or a job deadline without a grace signal) can leave
  cleanup unfinished. The provisional result stays `inconclusive`; rerun the same
  command with `--allow-reuse` to recover the recorded worker, cleanup and reporting.
  Recovery refuses to verify or archive a workspace while worker termination
  remains uncertain. It never signals an unrelated process based on an old PID.
- Harnesses, auth profiles and setup commands must themselves work without
  interaction. `ajx ci` cannot make an interactive login unattended.

Keep the whole output folder as a CI artifact, including on failure. It holds no
file that your git ignores and no `.git` folder
([what is not kept](../skills/ajx/references/artifacts.md#what-is-not-kept-of-the-workspace)).
It does hold what the agent read, ran and printed: give it to no one who may not see that, and
note that anyone can download the artifacts of a public repository.

Do not delete `state.json` to force another run. An existing attempt with missing
state is an integrity error: `run`, `ci`, `status` and `results` refuse it (exit 2).
What tells the two cases apart is the run folder. A run makes the folder of
every run it is about to do before the first one starts, so an empty `runs/<run_id>/` is a run that has not started: `status`
shows it as a row of `-` (`started: false` in `--json`) and `results` as
`not_started` (so does `compare`), with the exit code of the runs that did start. A folder that holds
a file (other than a `.gitignore` or a desktop's own) but no readable `state.json` with its `stages` is an attempt whose state is gone. When it
never ran, or you do not need it, delete that folder with the printed `rm -r`: the other attempts stay. Or keep
it as evidence and use a new output folder, where all attempts are paid again.

Changed verification, setup, preflight, teardown or
task inputs (fixture, materials, `human`, `identity_cmd`) also require a new output
folder; old passing checks cannot certify a new plan. `ajx run`, in the Go CLI and
in the Python one, and `ajx ci` refuse such a folder with exit 2 and leave it as it
was; only the cleanup stages (`--stages teardown,release,render,archive`) still run
there. They work with the cell the attempt ran with, by its own record: its environment
profile, model, sign-in and runner. So the cleanup that `ajx status` names also works
after the cell was edited, renamed or taken out of the trial file. A folder whose attempts carry no recorded task inputs is refused the same way.

The same refusal, with the names of what changed, comes after a change to:

- a file in the trial folder or a starting file (the fixture). ajx cannot know which
  files a check opens, so every file there counts: one that changed or is gone, a new
  starting file, and a new file in a folder that held files before (`cases/new.json`);
- an `[env]` value, the worker's command in `[adapters]`, or `[runner]`;
- what the worker may do: `permission_mode`, `permission_args`, or any other key of its `[[cells]]` entry;
- the `[auth.NAME]` table that the cell or the reporter uses (`type`, `args`, `env` and every other
  key but `identity_cmd` and `model_env`, with which ajx only asks and warns). ajx names the key, never its value;
- the task prompt, also when its file is outside the trial folder, or a named `[environments.NAME]` or `[agent_configurations.NAME]`;
- the trial's `id`, `product` or `product_version_cmd`, or another trial folder that writes into the same
  `output_dir`. Give each trial its own.

Only what a recorded attempt used counts. The settings of a cell without an attempt, of an
attempt whose start failed or was cut (a preflight, the setup), and the sign-in of a reporter that wrote nothing
yet can be put right in the same folder. Each attempt keeps the settings it was made with, so a cell that
leaves the plan and comes back is still compared with them.

`run`, `ci` and `doctor` (without `--offline`, so also a start from the console) run `product_version_cmd` once
in a scratch copy of the starting files, and refuse the folder when the product has another version than
the recorded attempts had. When they cannot tell, they say so in one line and go on: the command fails or is gone,
it prints something new each time, it prints something else in an attempt than outside one (it reads what a
`[[setup]]` makes), the trial itself changes it (attempts of the folder met more than one version), an attempt was cut or failed
before it was asked again, the cell runs in a container, or an older ajx made the attempts. When it goes on to judge the attempts, `ajx ci` puts that line into its
result files too, as the warning `inputs_unsure`. If your command prints more than the
version (a date), take it out of the trial file and run again. The version is
the first line, up to 160 characters: a build id behind that is not compared. When a part of the version is a value that AJX hides (a commit that
`required_env` hands on too), the record reads `tool 1.0 (<redacted>) [hidden part 1a2b3c...]`: a digest made with the
settings' key (below), so another commit is still another version. Without that key (another checkout, or `.ajx-console` cannot be written)
ajx cannot tell.

`ajx ci --allow-reuse` answers "passed", so it refuses (exit 2) where `run` and `doctor` only say the line: a hidden part that ajx cannot
compare, a `product_version_cmd` that gave the version here when the attempts were made and gives none now,
and a folder that holds an attempt of an older ajx (1.2.3 and before) when the version is not the recorded one today, or ajx cannot tell (the command
fails or is gone, the cell runs in a container, the image has no recorded id). Take a new `--output`. The same version in such a folder goes on. When `ci --allow-reuse`
refuses the attempts of the folder, for these or another reason (a changed file, check or prompt, a trial or policy with an error), `ci-result.json`, `junit.xml` and `ci-summary.md` are written with that reason, in place of
those that an earlier evaluation left there: they would still say "passed". Undo the change and type the command again, and they are made anew from the attempts. A job that keeps the output folder between checkouts has to keep `.ajx-console/settings.key` too, in
a place as private as the variables themselves, or take a new `--output`. `status` and `results` do not run `product_version_cmd`; they
print the recorded version.

The same three compare the image of `[runner] type = "docker"`: each attempt keeps the id of the image its worker ran in
(`runner.image.json` in its run folder), and a tag that leads to another image today is refused. When docker cannot be
asked, the attempts have no recorded id, or attempts of the folder ran in both images (the trial builds them), or an attempt was cut
or failed after its setup began, ajx says so in one line and goes on (`ci --allow-reuse`: as above). The cleanup of an attempt that was cut is not refused:
the refusal and `status` name the command, `--stages teardown,release,archive`. An image behind a `wrapper`
prefix (`docker exec`) is not seen.

Windows line ends in `trial.toml` or a CI policy mean what plain ones mean: a
command in `"""` never gets a carriage return, and changing only the line ends
is no change. An output folder that an older Go CLI made from such a file, with
the carriage returns in its commands, stays usable as long as the file keeps those line ends; its recorded verdicts are what they were. The task
prompt is different: the worker gets its bytes as you wrote them, Windows line
ends included, and changing them is a changed prompt. The console saves both
files with the kind of line end they had.

**Only starting files changed.** An attempt that began has its own copy of them, so it can be finished: its checks,
its cleanup and its report. After Ctrl-C or a failed report call the same command goes on, also when a dev server wrote
its cache in your project meanwhile. A `NOTE` names what changed, no worker starts, and the pages and `status` go on saying
it. Still refused: a new attempt (the refusal then prints the `--runs` command that finishes those that began), a folder in which
nothing is left to do, a change in the trial folder itself, and an attempt whose open check or cleanup may read your own
folder (`$AJX_TRIAL_DIR/../want.csv`, or a script of the trial folder that looks further up). One that names only plain files of the
trial folder (`$AJX_TRIAL_DIR/check.sh`) goes on. `ajx ci` finishes the attempt and exits 4 when all passed, for its verdict is not about
today's files.

Undo the change and the folder is usable again: put a changed or missing file back,
move a new one, or a saved output that ajx does not know, out of the trial folder or
delete it. `status`, `results`, `report`,
`export` and the console say `CHANGED SINCE THESE RUNS` with the same names; their exit codes stay as
they are, because the attempts themselves are what they were. A file whose time alone
changed is no change.

| ajx only names it, or does not see it | |
|---|---|
| a new file elsewhere (notes beside `trial.toml`), a new or longer `*.log`, a file that held only what ajx printed when the attempts were made and that is deleted now, a file that the trial's own commands changed while they ran (after `kill -9`, one that changed within twice the longest command and 5 seconds, because ajx cannot know when the cut command ended), one that changed after the start and before the first check, an empty file made just before the command began (`| tee` makes one), and one that was different when a run ended and is put back since | one line, "ajx cannot tell whether these files matter"; the run goes on |
| what ajx itself printed into a file (see below) | never a change |
| ajx's own folders and files, `.git`, `__pycache__`, `.pytest_cache`, `.idea`, `.vscode`, editor backup files, another trial's `trial.toml` | never a change |
| a file outside the trial folder and the fixture that no link there leads to, when a check names its place: by a path in the command (`sh "$AJX_TRIAL_DIR/../scripts/check.sh"`, `cd "$AJX_TRIAL_DIR/.." && make check`), in an `[env]` value that it uses, or in a script of the trial folder that it names | not compared, and one line says so and names the check: "Not compared: files outside the trial folder that a check can read". `ajx ci --allow-reuse` puts it into its result files too, as the warning `inputs_unsure`. After a change there use a new output folder, or keep the script in the trial folder: then ajx compares it |
| another file outside these two folders (one that such a script opens in turn, one that a test in a folder reads when the command names only the folder, one that an `[env]` value such as `PYTHONPATH` brings in unnamed, one that only a `[[setup]]` or `[[teardown]]` command reads, one behind a variable of your shell, one in a folder of the system such as `/usr` or `/opt`, one whose full path has a blank in it outside your home folder); the product itself when it is installed elsewhere and the trial has no `product_version_cmd`; the caller's own variables behind a `${NAME}` | not seen: use a new output folder yourself |
| a folder with more than 100000 files; the middle of a file over 64 MB | said in one line |
| attempts made by an older ajx that kept no `input-files.json` | the commands that show these attempts or go on with them (`run`, `status`, `results`, `compare`, `ci`) say that it is not known whether a file or setting is what they had, `ajx ci` in its result files too; `doctor` says it when something has changed, and `validate` never. What changed since the first run of this ajx here is named with these words, and `run` and `ci` refuse it: put back what was there then, or use a new output folder. (One that kept that file, but no permissions and sign-in in it: the next run says so once, and they are compared from then on) |
| your own agent folder, which the worker may load: `~/.kiro/skills`, `agents`, `steering`; `~/.agents/skills`; with `config = "user"` also `skills`, `commands`, `agents`, `prompts` and the memory file of Claude Code and Codex | one line, "your own ~/.kiro/skills (changed)"; the run goes on. Each attempt records one digest per folder as its worker starts, and no name from it. Not looked at in a container, behind a `prefix` that leads to another machine or user (`ssh`, `sudo -u`), sets a home folder (`env HOME=...`) or that ajx does not know, and for other agents (`compare` then lists `own agent folders` in `not_checked`). With an agent profile only the profile's skills count, and a change of them is refused |

**Saved output.** You can save what ajx prints beside the trial, with `>`, `>>` or
`| tee`: `ajx run trial.toml | tee logs/run.txt`, `ajx status trial.toml >> NOTES.md`.
The lines that ajx printed count as nothing there, and every other line is compared: a
file that was there before stays compared as if nothing had been added to it (one line
says that ajx's output was added), and
`ajx status trial.toml > expected.csv` is a changed `expected.csv`. A file that already held
an output of ajx when the attempts were made is named when it holds another one now, and
is a change when it holds anything else. ajx knows its own lines by short digests in
`.ajx-console/printed.log` beside the trial file (no text is kept there; the oldest go when
it passes 4 MB).

| Not known as ajx's | What to do when the folder is refused for it |
|---|---|
| lines that another program changed on the way (`| ts`, `script`), a list that is gone (`git clean -fdx`, another checkout) | delete the log |
| another program's lines above ajx's (`{ date; ajx run trial.toml; } > logs/run.txt`) | save it outside the trial folder, or name it `*.log`; a new output folder for the attempts that are there |
| what `validate`, `doctor`, `status` or `run --dry-run` printed into a pipe before the first run (`| tee logs/plan.txt`), when the log holds other words later or is deleted | use `>`, `*.log` or a place outside the trial folder; a new output folder for the attempts that are there |
| ajx's lines added to a file whose name says that it holds a secret (`tokens.md`) | take them out again |
| ajx's lines in a fixture folder apart from the trial: the worker gets the whole file | take them out again |

In the fixture, a log and a new file count like every other starting file, unless the
trial itself is inside that fixture.

The record is `input-files.json` in the output folder: a digest per file, and no
setting's value. The digests of the settings, and of files whose name says that they
hold a secret (`.env`, `*.pem`, `token.txt`), are made with a random key that stays in
`.ajx-console/settings.key` beside the trial file, so nobody can test guesses against
them in a shared output folder. The digest in `state.json` of the conditions of an
attempt in a named environment is made with the same key when its cell sets `env`
values; that of an older ajx is replaced by the next run. (`matrix-plan.json` holds
a digest of the whole trial file, as before.) When that key is gone (`git clean`, another
checkout) and the trial file changed as well, the settings cannot be compared and the
folder is refused; with the same trial file it is not needed.

## Run part of a trial again: `--cells`, `--runs`, `--stages`

`ajx run trial.toml --stages S` repeats the named stages for every attempt in
the plan. Two options narrow it; both CLIs take them:

| Option | Acts on |
|---|---|
| `--cells A,B` | every attempt of these cells or model groups |
| `--runs a-r2,b-r1` | only these attempts, named by id as `ajx status` lists them (`<cell>-r<N>`) |

```sh
ajx run trial.toml --runs mycell-r2 --stages teardown,render          # one attempt's cleanup again
ajx run trial.toml --runs mycell-r2 --stages extract,measure,render   # one attempt's analysis again
```

`--stages verify` runs the checks again and gives the run's pages, `run.json` and
the matrix the new verdict; the journey and the asks stay as they were written.

With `--runs`, the other attempts' files are not touched: no reporter call and
no `[[teardown]]` command is repeated for them. An id that is not an attempt of
the plan, or an empty list, is refused with exit code 2 before anything runs,
and the message lists the plan's attempts. Combined with `--cells`, an attempt
outside the named cells is refused the same way. A request for named attempts
is not a new plan: `matrix-plan.json` keeps the attempt order an earlier run
recorded, and `--dry-run` prints that recorded order.

`--stages S` starts only what S names. A stage that cannot be done again is
refused and does nothing: `prepare` and `execute` of an attempt that had them
(in Go the whole request, with exit code 2; in Python that attempt), and `narrate` after the workspace was archived or
the environment released. An option that is given but empty (`--cells ""`,
`--stages ""`, `--runs ""`; for `ajx ci` also `--policy ""` and
`--min-success-rate ""`), as a script's unset variable makes it, is refused with
exit code 2.

An extraction that failed is an `error`: the run ends with exit code 1, and the
attempt's `asks.md` names the command that repairs it. A plain `ajx run` asks
again too, with one reporter call for each such attempt. When a later extraction
fails or is stopped, the asks of an earlier good one stay, and `asks.md` and the
report page say so (`later_extraction` in `asks.json` holds how the later one
ended). The journey has the same rule: the worker's own account is
replaced only by a new own account, never by a reconstruction, and any told
journey only by another one. A `narrate` that brings none is an `error`.

Re-running `extract` calls the reporter model once per attempt it acts on.
Unless `--no-synthesis` is given, the matrix report is then rebuilt with one
more reporter call (the synthesis that groups asks across all attempts) when
two or more attempts have asks and those changed. No other stage leads to that
call. So `--runs ONE --stages extract,measure,render`
makes at most two model calls. The synthesis reads the other attempts' asks and
does not change their files. The console's per-attempt buttons run exactly this
command, and the confirm box states these calls.

### Asking the checks again

`--stages verify` judges the world as it is now, and the cleanup takes the worker's
world away: servers end, `[[teardown]]` removes what was made, an environment is
released. So after the cleanup began a verdict stays, and the request is refused with
exit code 2 before anything runs. The exceptions are checks that gave no verdict:

| What happened | `ajx run <trial> --runs <attempt> --stages verify,render` |
|---|---|
| no cleanup yet (`--stages prepare,execute,verify`) | asks every check again |
| a check could not sign in (`AUTH`), there is no `[[teardown]]` | after you signed in: asks only the checks without a verdict |
| a check could not sign in, and each `[[teardown]]` command could not either | the same; add `teardown`: `--stages verify,teardown,render` asks first and cleans up then |
| Ctrl-C in a check, and there is no `[[teardown]]` | asks what has no verdict yet; a plain `ajx run` does the same and finishes the report. First it names the command that puts the files back (below) |
| a `[[teardown]]` command ran | refused: what the check looks at may be gone |
| the environment was released | a check with `location = "environment"` cannot be made any more; the others are asked by the rules above |
| every check gave a verdict | refused |

Where it is refused, a new verdict needs a new attempt: raise `repetitions`, or use a
new output directory.

After the archive the worker's files are in the reports, in `<run folder>/workspace`. No command of a trial runs there, neither
a check nor a cleanup that is still owed: the folder has another name than the first one, and it mostly lies inside your
project. docker compose names its project after the folder, and compose, npm, cargo and others look for their project file in
the folders above it, so such a command could remove your own stack, or let your own server answer a check. ajx stops before
anything runs (exit code 2) and names one command that puts the files back at their first place. (A plain `ajx run` does all that
needs no such command, new attempts and the report included, and names the command at its end.)

```
mkdir -m 700 <workspace_root>/<folder> && mkdir -m 700 <first place> && cp -a <run folder>/workspace/. <first place>/
```

The copy is closed to other users of the machine from its first moment to its last; the rights inside it are the saved ones. Each
`mkdir` stops at a folder that is there already, so nothing is copied into one that somebody else made in between. (The line names
only the folders that are missing. When the first place has no closed folder of ajx around it, it copies with `find`, so that the
new folder keeps its own rights and group and stays closed, also when you open a folder above it later.
Where others can get to `workspace_root`, a command that works there as another user, such as `docker run -u`, then needs a `chmod`
of yours first.)

Repeat the ajx command after it. What is owed then runs there, with the first path, name and `$PWD`. The command has `sudo`
before `cp` when a container's user made files that you cannot read, and first moves aside what is at that place. ajx itself
copies, moves and removes nothing for this, and leaves that folder, with all that the commands write, to you: delete it when
you need it no more. No later command of ajx takes, changes or removes anything in it, whatever comes first: a cleanup, `--cleaned-by-hand`,
`archive`, a plain run. (ajx knows an original that it could not remove itself. When it cannot tell, it leaves the folder and
says so.) A folder there that lacks files of the saved one, or has one of another size, or has fewer than the last command left, is
not used. ajx then says why, and its command renames that folder to `<first place>.old-1` first, with all that is in it.
In a folder there that belongs to another user of the machine, and that no container took over from you, ajx runs nothing.
Let its owner or root remove it, or clean up yourself and say so with `--cleaned-by-hand`. When it is yours and a container took it
over before ajx knew it, give it back to yourself: ajx names the `chown`.
A cleanup that is confirmed is not run again from the reports, unless the trial has a command now that this attempt never ran, or a
`[[preflight]]` ran again since.
In a copy of the trial folder (`cp -r`) nothing owed runs: the first place belongs to the folder it was copied from. A
`file_exists` or `http` check runs no command, so it is asked without this. When the first
place lies inside your project itself (an attempt of an older ajx: no new one starts there) or below a compose file, ajx names no
command to put the files back and runs nothing there. For a cleanup there is the other way as well:
remove what the task made yourself, and repeat the command with `--cleaned-by-hand`.

After such a cleanup ajx asks docker, and only asks: does it still have containers, networks or volumes of the project that
the first folder gave, or containers that docker compose started in that folder or in the saved one (an older ajx ran commands
there)? If so, the cleanup is not confirmed. ajx
then names the project and the command that removes it (`docker compose -p <name> down -v`, volumes included; not where
`COMPOSE_FILE` is set, which names other files). The next run of the teardown asks docker again, and repeats no command when
all had ended well. For a project whose name the trial sets, ajx names it but gives no command, as others can use it too.
When docker does not answer, and the cleanup speaks of compose or a compose file is in the workspace, the cleanup is not
confirmed either, and its commands run again the next time. (Without a docker program only the text of the cleanup counts.)
What a failed `[[preflight]]` brought up with docker compose stays the attempt's when it is prepared again in another folder:
ajx asks docker for that project, too.
A shell or http check that fails after the archive counts as one that could not be made when a command of the trial names
docker or compose. So does an http check, or one whose text asks a server (`curl`, `localhost`), while a container still holds a
workspace that had to be copied to another disk, or that you put back: the container keeps the folder it began with. Such a check counts as not made
also when it passes because something is gone (`! curl ...`). ajx also names each variable in the text of a cleanup whose value was another one when the attempt was made; the
cleanup still runs.

Each attempt has [a docker compose project of its own](../skills/ajx/references/artifacts.md#each-attempt-has-its-own-docker-compose-project).

An older ajx gave an attempt the variables of your shell as they are, also those with a path into your own project
(`COMPOSE_FILE`, `STACK_DIR`, a `PATH` with the project's `bin`; direnv sets such). This one points them at the workspace. When
it takes up such an older attempt whose cleanup is still owed, and your shell holds such a variable, the cleanup runs but is
not confirmed: what the attempt made can be where the cleanup no longer looks. ajx names the variable, not its value, and says
so until you have looked yourself and repeat the command with `--cleaned-by-hand`.

An answer that the cleanup may have caused is not taken as a verdict: when ajx has ended
something that the worker left running, removed its container, or started a
`[[teardown]]` command, a check that fails then counts as one that could not be made, and
so does one that wants something gone (a `!` before a command, `test -z`, or another
`expect_exit` than 0). A `file_exists` check counts as long as no `[[teardown]]` command was
started: the saved files are as the worker left them.

While a check is asked again the older verdict does not count. If that check is cut
(Ctrl-C, a kill, an error), every page, `status`, `results` and `ajx ci` say
`check_cut`: the last check has not finished. The next `ajx run <trial>` asks again, or
says why it cannot.

The order holds however you name the stages, and in however many commands: setup,
worker, checks, cleanup.

- A request that ends or removes something of an attempt whose worker has ended
  (`--stages normalize,narrate`, `--stages teardown`, `--stages release`) asks the checks
  that are still owed first. When the trial changed since, or its sign-in is not ready
  here, its checks cannot judge the attempt: the cleanup goes on without them, says so,
  and the attempt gets no verdict. While a variable that the sign-in names has no value in
  this shell, or one of the shell differs (below), nothing is done: it waits, whatever the stages.
- An attempt that was cleaned up before its worker started (`--stages prepare`, then
  `--stages teardown`) starts no worker: what `[[setup]]` made is gone. `ajx run` says so,
  exits with 1 and names the way on: a new `output_dir`, or that attempt's folder
  deleted. When the trial has no `[[setup]]` and no environment profile, the attempt
  is prepared again.
- After `--stages prepare,execute` a server that the worker left keeps running for the
  checks. `status`, and `run` when it is stopped, name it and the command that checks and
  ends it. (On a Mac a process in a session of its own is not seen here.)

If a sign-in may expire during a long task, run `--stages prepare,execute,verify`
first, look, and then the rest with a plain `ajx run`.

## The synthesis and its model call

`ajx report`, `ajx run` and `ajx ci` end with the matrix report. When two or
more attempts have asks, the reporter model groups them across attempts: one
paid call. The answer is kept in `<output>/synthesis/clusters.json` with a hash
of what it was made from, and both CLIs read it.

| Case | Model call |
|---|---|
| fewer than two attempts have asks | none, also with `--new-synthesis` |
| nothing changed since the kept synthesis | none; the kept one is shown |
| an attempt with asks was added or removed, the text of an ask that is sent to the model changed (title, status, requested behavior, the first 400 characters of what was observed), or the `[reporter]` settings, its sign-in profile or the prompt changed | one |
| the last call failed, or the kept file does not fit its form or is from AJX 1.2.3 or older | one |
| `clusters.json` is cut, or another tool wrote it | none; the report stops and names the file: move it away |
| `ajx run --stages ...` in which no attempt extracted asks | none; the kept one is shown when it is current, but not when only cleanup stages are named (`teardown`, `release`, `render`, `archive`) |
| `ajx report --new-synthesis` | one, also when nothing changed; if it fails, a kept one that is still current is shown |
| `--no-synthesis`, and the console's **Rebuild reports** | none; the page has no synthesis, and the kept one stays for a later report |

A kept synthesis that is out of date is never shown. AJX cannot see a change
outside the trial file, such as another default model of the reporter's program:
name `reporter.model`, or use `--new-synthesis`. Two reports of one folder wait
for each other, so the second one uses what the first one paid for. `ajx report`
says on standard error whether it calls the model; standard output is only the
path of `index.html`, or the `--json` document. SIGINT, SIGTERM and SIGHUP end
`ajx report` and its reporter call with exit code 130.

## Interruption

AJX needs permission to create a local Unix socket and to list processes
(`/proc` on Linux, `ps` elsewhere). These let it identify and stop its own
workers after an interruption. A sandbox that forbids local IPC or process
inspection must permit those operations, or run the coordinator outside it.
This is separate from the restrictions of the worker's configured environment.

`ajx run` and `ajx ci` treat SIGINT, SIGTERM and SIGHUP alike: the worker is
stopped, teardown runs, the environment is released and copied credentials are
purged before the command exits with 130. A launcher that left SIGINT ignored,
such as a background job of a non-interactive shell, does not prevent this. A
SIGHUP that was ignored at the start stays ignored: `nohup ajx run trial.toml &`
lives on when its terminal closes.
After a Ctrl-C at a terminal, ajx ends by SIGINT itself once the cleanup is done:
the shell still shows 130, and it stops there as after any program that Ctrl-C
ends, also in a loop over trials. (The bash 3.2 of macOS goes on after a `;`,
whatever the program was; its loops stop.) Without a terminal (CI, a service) the exit code is a plain 130.
After SIGHUP, output goes to `/dev/null` so cleanup cannot fail on a closed
terminal, and a closed pipe on stdout (`ajx run trial.toml | head`) does not end
the run before cleanup.

On a Mac, a program that starts a session of its own can outlive the run: an
agent's shell tool does that for each command, so a server the agent left in the
background can stay. AJX ends only the worker's own process group there. It names
what it knows to be still running, with the time, and gives the commands to look
at it (`ps -p 123`) and to end it (`kill 123`). It never names a process that is
not the worker's, but it can miss some, says so, and never records the end as
confirmed. Use the commands soon: a number can belong to another program later. Or
end such a program in `[[teardown]]`. Names need macOS 15.4 or later. On Linux AJX ends them all. See
[Ending a worker](ARCHITECTURE.md#ending-a-worker).

When ajx itself is killed (`kill -9`, out of memory), its worker goes on, with no
time limit, and nothing cleans up. `status`, `results`, `console since` and the
console page then call the attempt abandoned, say whether its worker still runs,
and name the command that repairs it: `ajx run <trial> --runs <attempt>` ends the
worker, cleans up and finishes the report. With `--stages teardown,release,archive`
it only ends the worker and cleans up, with no model call; the page's **Stop it and
clean up** does the same. That also works for an attempt that the trial no longer
plans, because `repetitions` was lowered or its cell is gone; `ajx ci --require-cleanup` does not
pass over such an attempt.

When you removed or moved the reports after such a kill (`rm -rf ajx-reports`,
`git clean -fdx`), the worker still runs, and no report tells of it. ajx keeps a
note of each worker outside the reports, so `status`, `results`, `doctor`,
`console since` and the console page say that it still runs, and `run`, `ci` and a
start in the console refuse to start a second one beside it (`run` and `ci`: exit
3). `ajx run <trial> --end-left-worker` ends it, and starts nothing; for a worker
of `ajx ci --output DIR` add `--output DIR`. It also ends a worker whose reports are
still there; `ajx status` then names the command for its cleanup. (A worker in a container goes with
its container, so a cleanup command inside it cannot run any more: use `ajx run`
alone, which ends the worker and cleans up first.) Without its reports the cleanup of
a worker cannot run, so look by hand for what it made. When docker gave no answer to an
earlier stop, it names the container and the command that removes it instead (exit 1): only
docker's own word ends a worker in a container. When you only moved the reports, put them back instead:
`ajx run` then ends the worker and finishes that attempt.

A worker is ended only from the folder that started it. ajx knows that folder by its
number on the disk and by when it was made, not by its path: a renamed folder ends its own
worker under the new name, and never that of a folder that has its old name now. Where ajx
has no proof (a clone or a fresh checkout at the same path, a folder moved to another disk,
a worker that an older ajx started and whose reports are gone), it ends nothing, says so and names
the process, so that you can end it by hand. `ajx put-back` brings no reports back while such a worker runs, for a run
of them would end it. No process is ended by its number alone. When ajx cannot reach the worker (after a restart, in a new
container), it says so and names the note to delete.

The model call that compares the attempts goes on too when `ajx report` is killed, or
`ajx run` at its very end. The same places name it, and `--end-left-worker` ends it.
It does not stop you from starting: the next `ajx run` or `ajx report` ends it first
and says so. A report that is still at work is never touched.

The task time of an attempt whose ajx was killed is the time that its worker needed,
when the worker ended by itself. Otherwise the reports say "Not recorded": the time
until you came back is not the time of the task.

A further signal during cleanup interrupts only the cleanup step in
progress, as in the Python CLI. A `[[teardown]]` cut this way is recorded as
`unfinished`: `run`, `status`, `results`, `ci`, the console and the report pages
say the cleanup is not confirmed, and `run` and `status` exit 1. A rerun finishes
the remaining stages but does not repeat the cleanup, because its commands may be
half done; `ajx run <trial> --runs <attempt> --stages teardown,render` does (with
an environment profile: `--stages teardown,release,render,archive`). For the attempts of
`ajx ci --output DIR`, add `--output DIR`: `ajx run <trial> --output DIR --runs <attempt> ...`
finishes or cleans up named attempts in that folder. The exception
is an attempt that stopped after `[[setup]]` had begun: its worker never started, so a rerun
repeats the cleanup until it is `ok` and does nothing else. (After a cut `docker run`
only `--cleaned-by-hand` confirms it, once the teardown itself has ended well.)

Once the files of the attempt are in the reports, that command first has to have them back at their first place:
`status` names the command for it (`First: ...`), and the console shows it below "Retry task cleanup" and in Activity
when a try did not start.

A cleanup that failed or was cut is confirmed only when the attempt's own
commands, as they were when it ran, have ended well. When one of them has left the
trial file since, or was changed, a retry says which one is still owed and stays
not confirmed. Put it back and retry, or remove the resources by hand and say so:
`ajx run <trial> --runs <attempt> --stages teardown,render --cleaned-by-hand`. That
runs no command and records `teardown.by_hand` in `state.json`. A `[[teardown]]` command that had not ended well
does not run again then: `run`, `status`, `results`, `ci` (reason `cleanup_by_hand`), the console and the reports name it (`teardown.not_run`).

Meanwhile the workspace stays where it is. What you mend there and the reports leave out
(`.env`, a commit) is not deleted when the cleanup ends well: ajx moves it to
`<workspace>-changed` and names that folder (`<workspace>-changed-1` when something is there that is not a folder of
your own closed to others).

An owed cleanup runs with the `[env]` and `[auth]` values that the attempt ran with, or
not at all: with another value the same command could remove another resource. When one
changed since, or ajx cannot tell, the command is refused (exit 2) and nothing is removed
or recorded. Put the values back and repeat it, or clean up by hand as above. ajx keeps
only keyed digests of the values, never the values.

What your shell sets counts too: `DATABASE_URL=.../shop_test ajx run trial.toml` works on the test database, and the cleanup typed
later without that prefix would work on the one in your `.env`. So owed checks and an owed cleanup wait, whatever stages you name, and so does a worker that did not start yet, when the trial has a `[[teardown]]` or a check that can write (exit 2, `WAITS` in `ajx status`)
when a variable of your shell is gone, has another value, or is set and was not. Every variable counts, whatever its name: frameworks join
names (`ConnectionStrings__Default`, `SHOP_DB_NAME` for `db.name`), so no search in your project could find them all. One exception: an agent's own key does not count when it is only missing, or is a renewed `CLAUDE_CODE_OAUTH_TOKEN` or `CODEX_ACCESS_TOKEN`, and no file of your project or beside the trial and no command has its name (below). Only what a terminal, a login, an editor, a CI job or a
tool of the system sets anew by itself does not ([the list](../skills/ajx/assets/another-terminal.json): `TMPDIR`, `SSH_TTY`, `TMUX`, `VIRTUAL_ENV`, and in CI a new `GITHUB_RUN_ID`), unless a command of the trial names it (`rm -rf "$TMPDIR/shop"`). A name of your own that begins with `AJX_` counts (`AJX_SHOP_DB`); only those that ajx itself sets or reads do not (`AJX_RUN_TOKEN`). Repeat the command where
the variable is as it was. If it is right as it is today, type the `touch` that the line prints: the file's name is made from today's values, so that yes
holds for them alone, and for every attempt of the trial that began before it and differs in the same way. Many variables are one question; it names six at most. One that is new with every command would ask each time: take it away with `env -u NAME ajx run ...`. For an `http` check the variables in its `url` count. Temporary AWS keys (with
`AWS_SESSION_TOKEN`) are other ones each day, and so is a `GITHUB_TOKEN` in each job of GitHub Actions: for those ajx warns and goes on (not when they are gone, or lasting ones stand there now: then the tools can take another account), as it does when an older ajx began the attempt.
When `.ajx-console/settings.key` is gone (`git clean -fdx`; a CI job that keeps the reports and not that folder), nothing can be compared with the start: then ajx asks, once for each attempt, for the shell and the files of the workspace together. Not seen: another folder or file behind the same value (an `.env`, `~/.aws/config`).
When ajx cannot write and read `.ajx-console` as an attempt begins (one `sudo ajx status` or a container that runs as root made it, or the trial's folder is closed for writing), no mark can be kept: the run says so in a
`WARNING` before the first command. What it leaves owed then asks in every later call, in the same shell too. The file for the yes lies in the attempt's folder then and holds for one call. Make the folder your own, and one more yes for each attempt is the last.
An agent's own key (`OPENAI_API_KEY`, `ANTHROPIC_API_KEY`, `GEMINI_API_KEY` and the like) counts when another one is set, for your product can use it too. One that is only missing counts when a file of the project or in the trial's folder has its name, whatever the file does with it (`.env`, a setting, source code, a script, a test), for your own key can come from there. It counts too when a
command or an `[auth]` table for the task names it. Else it holds nothing. `openai_api_key` and `openai.api-key` are that name as well. Source code and scripts of any language count whatever their name (`load_sample_data.py`, `db-test.sh`). Files that only tell of it do not: a README and other prose, settings with `example` or `sample` in the name (`.env.example`, `sample-app.yml`), settings for tests (`.env.test`, `docker-compose.test.yml`), copies (`.bak`), lock files, CI workflows, the trial file, the reports. `CLAUDE_CODE_OAUTH_TOKEN` and `CODEX_ACCESS_TOKEN` are renewed again and again: with another value they count by the same rule. Not seen: a file outside both folders, one over 1 MB or not in UTF-8, one in a folder that tools fill (`node_modules`, `venv`, `target`, `.idea`), and a name that is put together or spelled in another way (`openai:` with `api_key:` below it, a prefix in the code, `openaiApiKey`).

A call that asks or refuses has started nothing. When a killed ajx left workers, the next call ends them first, then looks at all its attempts, and only then begins
a new one. So one question holds back the new attempts of that call too; `--runs` names those that shall go on without it.

A check that failed while the agent's own key was missing, and the attempt had begun with that key, is recorded as "could not
check". Without a `[[teardown]]` it is asked again once the key is back; a cleanup waits for that key only
when a file or a command names it (above), and after it the check stays without a verdict.

Checks that a stopped ajx did not get to are asked by the next run. When what the worker
left is gone by then (ajx ended it at the end of `--timeout-grace`, or the machine or the
container was started again), a check that fails, or that wants something gone, is recorded
as "could not check", never as passed or failed.

When the cut `[[teardown]]` ran in a container environment, ajx then removes that
attempt's container, found by its owner label. A further signal does not cut the
removal, and a Docker that does not answer holds ajx up for half a minute at most. The commands that ran in the container cannot be repeated after that, so the
cleanup stays `unfinished`: check by hand for what the task created outside the
container. If the removal is not confirmed, `run` and `status` name the container
and print the `docker rm -f` command for it. A plain rerun then does nothing for
that attempt but try the removal again: it starts no worker and calls no model.
Once the container is gone, the next plain run finishes the report.

## Shell completion

```sh
source <(ajx completion bash)          # bash; add it to ~/.bashrc
source <(ajx completion zsh)           # zsh; add it to ~/.zshrc
ajx completion fish | source           # fish
```

## Known differences from the Python CLI

- **Python plugins are not executed.** The Go CLI cannot load `plugins/*.py`. A
  trial whose harness, runner, check or auth (of a cell or the reporter) comes from
  one, also one that takes the name of a built-in one,
  fails `ajx validate`, `ajx run`, `ajx run --dry-run` and `ajx ci` (exit 2) with
  a message naming the plugin, before anything starts, and `ajx doctor` lists it
  as a problem. Run such a trial with the Python CLI (`ajx-python`). Declarative
  `[adapters.*]` harnesses and `[auth.*]` profiles work in both CLIs. The console
  demo's simulated worker is built in.
- An `[auth.*] identity_cmd` or an adapter `version` that is not a list of
  strings: the Go CLI refuses the trial file (exit 2); the Python CLI loads it
  and `ajx doctor` fails that check when a cell or the reporter uses it and the
  value names no program (a bare string is taken as the program's name; an
  empty or zero value as no command).
- Other values of the wrong kind in `trial.toml`: the Go CLI refuses them for every
  command that reads the file (exit 2). The Python CLI refuses, before a start and
  in the same words, only what no worker or check can use: an `env` that is no table,
  a check's `run` or expectation of the wrong kind, a list for the `model` of a built-in
  agent.
  What it ran until now still runs, such as `materials = "orders --help"`.
- A check's pattern (`expect_stdout`, `contains`, `expect_body`) is a Go regular
  expression in the Go CLI and a Python one in the Python CLI. Each refuses, before
  a start, a pattern that it cannot read; the Go CLI also for `status` and a cleanup.
- `ajx doctor` prints `go <version> (ajx <version>)` as its first line instead of
  `python <version>`.
- `ajx validate` ends with the `ADVICE` checklist; the Python CLI does not print it.
- `ajx --help` and the usage lines list the added commands and options. Error
  messages for usage mistakes are otherwise the same, with exit code 2.
- A shortened option can mean something else where the Go CLI has more options:
  `ajx init --rep NAME` is `--reporter` in the Python CLI and ambiguous in the Go
  CLI (`--reporter`, `--reporter-model`, `--repetitions`). Write options in full.
- JSON files list keys in sorted order.

## Testing

```sh
go vet ./... && go test ./...
AJX_PARITY=1 go test ./internal/parity/ -run Parity -v    # needs Python 3.11+ (AJX_PYTHON to choose)
python3 -I .github/scripts/run_parity.py                 # the same tests in four processes side by side; CI gives each half (--share 1/2, 2/2) a machine
```

The parity tests build the Go binary and run both CLIs on synthetic inputs:
`plugins`, usage errors and help, `init` (both scaffolds validate in both CLIs),
`validate` and `doctor` on the bundled examples with fake harness binaries on
`PATH`, `doctor`'s verdict and exit code for each way a program it starts can
fail (stand-ins on `PATH`; `AJX_PARITY_SLOW=1` adds the two-minute case),
`example`, `status` and `export` over a copy of `docs/example-report`,
`console state` and `console since`, a full run, status and report of the console
demo and of a `/bin/sh` declarative adapter, resuming one CLI's attempt with the
other, and interruption by SIGTERM and by SIGINT from a launcher that ignored it.
They use a temporary HOME, a shadowed `aws`, and no agent, model provider,
network service or cloud account.
