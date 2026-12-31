# Configure an agent environment

An environment describes where the task agent runs, its starting tools and
permissions. An agent configuration selects its skills and optional extensions.
Select both per matrix cell. The initial implementation supports local processes
and local Docker containers; AWS and other remote hosts can be added as backends.

## Try a skill comparison

From an AJX checkout, copy the example into the ignored trials directory:

```sh
mkdir -p trials
cp -R skills/ajx/examples/environment-profiles trials/environment-profiles
ajx validate trials/environment-profiles/trial.toml
ajx doctor trials/environment-profiles/trial.toml
```

The example compares a plain Codex worker with one given a small CSV skill. Both
receive the same task and synthetic input. Review the plan and credentials, then
run the trial:

```sh
ajx run trials/environment-profiles/trial.toml
```

Agent and reporter calls use the configured provider. Validation, capability
checks and the repository's synthetic tests do not run paid agent tasks.

## Select named profiles

```toml
[environments.developer]
backend = "local"
tools = [{ name = "python", argv = ["python3", "--version"], required = true }]

[agent_configurations.plain]
skills = { mode = "none" }
plugins = { mode = "none" }
hooks = { mode = "none" }

[agent_configurations.guided]
skills = { mode = "selected", paths = ["skills/csv-guide"] }
plugins = { mode = "none" }
hooks = { mode = "none" }

[[cells]]
id = "guided"
harness = "codex"
config = "clean"
environment = "developer"
agent_configuration = "guided"
```

`trial.environment` and `trial.agent_configuration` supply defaults for cells.
An agent profile without an environment uses an implicit local environment.
Profiles require `config = "clean"` and isolated caches, and cannot be combined
with legacy `[runner]` settings.

Each attempt gets separate workspace, home, harness configuration and cache
directories. The worker receives a minimal environment plus explicitly declared
variables and the selected auth profile's required variables. Other caller
credentials, proxies and startup variables are not inherited. Declare any extra
provider or task variables in the trial or auth profile ([`[env]` is taken as written](#variables-for-the-agent-and-the-checks)). An explicit `PATH` can
select additional local tools; otherwise the environment uses its own install
paths and a small system path. An agent installed in `~/.local/bin` is not on that
path: `doctor` says so, and prints the `PATH` line that cures it.

Authentication must work with these fresh directories even when no agent skill
profile is selected. AJX rejects auth profiles that depend on the caller's home
or stored login without staging credentials. Use a supported credential-copying
profile, such as `codex-chatgpt`, or explicitly configured environment-based
authentication; a successful login in the caller's terminal is insufficient.

Local profiles isolate starting directories and configuration. They **do not
enforce a filesystem, network or privilege sandbox**. Required restrictions that
this backend cannot enforce are rejected.

## Run inside a container

Prepare a Linux image containing the chosen harness and the initial tools. Pull
or build it explicitly, inspect its immutable image ID, and use that ID or a
repository digest in the profile:

```sh
docker image inspect YOUR-IMAGE --format '{{.Id}}'
```

The image value below is a placeholder that must be replaced:

```toml
[environments.container]
backend = "container"
image = "sha256:REPLACE_WITH_THE_FULL_IMAGE_ID"
network = "bridge"
required = ["filesystem_isolation", "non_root", "resource_limits", "lifetime"]
permissions = { filesystem = "isolated", root = "forbid", package_install = "user" }
limits = { cpus = 1, memory_mb = 1024, pids = 256, tmpfs_mb = 64, lifetime_seconds = 3600 }
```

`lifetime_seconds` counts from the preparation, for everything: the worker, the
checks inside, the cleanup and the narration. Give it more than `timeout_seconds` plus
`narrate_timeout_seconds`; `ajx validate` warns when it is less, and `ajx init` writes
a fitting number. A check that the end of the container cut is recorded as "could not
check", never as failed.

Images must already exist on the local Linux Docker daemon. Mutable tags,
implicit pulls, privileged containers, arbitrary Docker arguments and remote
daemon endpoints are unsupported. `docker_host` can select an explicit local
Unix socket; the default is `unix:///var/run/docker.sock`. Engines that use a
Docker context instead of that socket (Colima, Docker Desktop, Rancher Desktop)
need the context's socket:

```sh
docker context inspect --format '{{(index .Endpoints "docker").Host}}'
```

AJX drives the engine through a `docker` CLI found on a fixed management
`PATH` (`/usr/local/bin`, `/opt/homebrew/bin`, `/usr/bin`, `/bin`). Finch,
nerdctl and other CLIs are not supported.

A virtual-machine engine can bind-mount only the directories it shares with the
VM, usually the home directory. Put `trial.workspace_root` under a shared
directory that is in no project of yours, such as `~/ajx-workspaces`
([why](artifacts.md#keep-the-workspaces-outside-your-project)); the scaffolded
`/tmp` (`/private/tmp`) is not shared on macOS.
`ajx doctor` creates an empty private directory under `workspace_root`,
bind-mounts it read-only into a short-lived unprivileged probe container,
removes both, and prints `workspace bind-mount probe: ok|skipped|FAILED`
(recorded as `mount_probe` in the doctor report). A failed probe marks the
trial NOT READY and prints the engine's error with a hint; the probe is skipped
when `workspace_root` does not exist yet. If a container still fails to start
during `prepare`, the error includes the engine's exit code and stderr, and
`environment.json` records them under `environment_cleanup.creation_failure`.

The worker runs as a numeric non-root user with a read-only root filesystem,
dropped capabilities and no privilege escalation. It can install user-level
tools in its own writable directories. Those installations survive setup,
execution and narration in the same container. System package installation as
root is not supported in this initial backend.

`network = "none"` is the default and leaves only loopback. `bridge` permits
outbound access, including reachable host/LAN services; it is not an endpoint
allowlist. A provider-backed harness normally needs outbound access.

Only the attempt's declared directories are mounted. Reports, verifier files,
other attempts, caller credentials and the Docker socket are not automatically
mounted. The image must contain ordinary Linux `sh`, `env`, `sleep`, `uname` and
`id` utilities. AJX checks runtime identity, resource settings and synthetic
allowed/denied operations before launching the agent.

### Additional directories

Declare bounded fixture directories under the trial directory:

```toml
[[environments.container.mounts]]
source = "reference-data"
target = "/reference-data"
access = "read"

[[environments.container.mounts]]
source = "starting-project"
target = "/project"
access = "write"
```

Read mounts are read-only. Write mounts use a fresh copy stored with the attempt,
so the original directory is preserved. Overlapping mounts, traversal, symlinks,
special files and credential/configuration/report directories are rejected.
Recorded hashes describe the starting data; read-mount sources must remain fixed
while a trial runs.

### What doctor checks

`ajx doctor` does not say `READY` while the agent's program, its sign-in, a required tool or a preflight is open.

| Check | `backend = "local"` | `backend = "container"` |
|---|---|---|
| the agent's program | looked for as `prepare` does: on the `PATH` of the environment, or on yours with an `agent_configuration` | `NOT CHECKED`: `prepare` looks in the image, and starts no worker without it |
| model sign-in | asked in the profile's environment, with a fresh home | `NOT CHECKED`: only the container can answer. A key that is passed in is named |
| starting files | a link that leads out of them, or to a folder, is `NOT READY` | the same |
| task identity (`[task] identity_cmd`) | asked the same way | `NOT CHECKED` |
| a required tool (`tools`) | run first, as `prepare` does; a missing one is `NOT READY` | `NOT CHECKED`: `prepare` runs it before the worker starts |
| `[[preflight]]`, `location = "environment"` | run the same way | `NOT CHECKED`: `prepare` runs it before the worker starts |
| `[[preflight]]`, `location = "host"` | run on this machine | run on this machine |
| `[[preflight]]` that uses `$AJX_RUN_TOKEN`, with or without a profile | `NOT CHECKED`: the run runs it before each worker | the same |

What a preflight makes under `$AJX_RUN_TOKEN` is removed by the `[[teardown]]` of its attempt. `doctor` has no attempt and
runs no `[[teardown]]`, so it leaves such a preflight to the run, also when that only looks. One that is nothing but `test`, `[`,
`command -v` and `cd` is run. AJX sees the token in the text of the preflight and of a script or makefile that it names by a
path, whatever that does with it. It does not see it in a script behind that one, in a program named without its path, or behind
a path that the command puts together (a loop, a `$(...)`): `doctor` runs those with the token `doctor`, and what they make
stays. To have a check asked by `doctor`, put it in a `[[preflight]]` of its own without the token.
With several cells, a run comes to the preflight of a later cell after the workers of earlier ones were paid for.

A `NOT CHECKED` line makes the verdict `NOT FULLY CHECKED` (exit code 4), not
`READY`. The run asks no sign-in inside a container either. To stop before a
worker starts with a broken one, ask it in a `[[preflight]]`:

```toml
[[preflight]]
name = "model sign-in"
run = "my-cli whoami"
```

With a local profile, or with none, a sign-in that fails here is also only `NOT CHECKED` when
a `[[preflight]]` or `[[setup]]` of the trial says that it makes that sign-in: `signs_in = "task"`
for the task's account, or the name of the auth profile, or a list. Without that it is `NOT READY`.
An `identity_cmd` for the sign-in that `codex-chatgpt` copies is asked where that lies now; a step
comes after the copy, so none can mend it. An auth plugin that copies a sign-in of its own is asked
only in the run, and `NOT CHECKED` here. Also only `NOT CHECKED` is a
sign-in whose program is not on the `PATH` of the environment, and a failing preflight
of a cell with an `agent_configuration`: the run installs that before the preflight.

### How doctor asks a sign-in

An `identity_cmd` in the auth profile is asked when there is one. Else a built-in agent is asked by itself.
No model is called, and no secret is read or printed.

| Agent | What doctor asks | When it cannot tell (`NOT CHECKED`) |
|---|---|---|
| Claude Code | `claude auth status`; with Bedrock `aws sts get-caller-identity` | before version 2.1.325, where asking is not safe; Vertex AI and Foundry without a key; Bedrock without `aws`, or with `awsCredentialExport` or `awsAuthRefresh` in its settings |
| Codex | `codex login status`, for `codex-chatgpt` where the saved sign-in lies | a `codex-provider` without a key; before version 0.44.0 a key beside a saved sign-in |
| Kiro CLI | `kiro-cli whoami` | |
| Cursor Agent | `cursor-agent status` | |
| Gemini CLI | whether `~/.gemini` is there at all | always, when it is |
| Copilot CLI | nothing | without a token in the environment |

An OpenAI API key for Codex needs the auth type `openai-api`. Codex itself reads `OPENAI_API_KEY` only before version
0.35.0, and `CODEX_API_KEY` from 0.44.0. With that type AJX gives your `OPENAI_API_KEY` to Codex as `CODEX_API_KEY` too. It
stands in place of a `CODEX_API_KEY` of your own and wins over a saved sign-in. Setup, preflight, checks and cleanup do not
get that second name. Without the key `doctor` says `NOT READY` and `run` refuses, so that Codex takes no other sign-in in its
place; `validate` does not ask for it. A Codex from 0.35.0 to 0.43.0 reads no key at all: update it.
With `config = "user"` an `OPENAI_BASE_URL` that is not OpenAI's own is refused: a Codex before 0.44.0 would send your saved sign-in there.
So is one behind a `runner.prefix` that may not pass the key on (ssh, sudo, `env -i`, a script that AJX does not know): Codex could send a sign-in of that side
there. Set key and address up on that side and use the auth type `inherit`.

An `OPENAI_BASE_URL` (a gateway) goes to Codex as its setting `openai_base_url` too, because newer versions do not read the
variable. (Behind a `runner.prefix` or in a docker runner it stands, as a model provider `ajx`, in the `config.toml` of the clean Codex folder of the attempt
while Codex runs, so it is lost together with that folder. A prefix that passes variables on
by name has to name `CODEX_HOME` and `AJX_OPENAI_API_KEY`, the key for that provider.) It stands in the process list, so one that holds a user, a password or a query is refused: use `codex-provider`, with the secret in a
variable that its `env_key` or `env_http_headers` names.
AJX does not give Codex a gateway's key without its address, so the address belongs beside the key: write `OPENAI_BASE_URL` in
the `env` of the auth profile, with a profile of its own for each address (OpenAI's own is `https://api.openai.com/v1`).
`validate`, `doctor` and `run` refuse before any start when that is empty, when a cell's `env` names another one, or when the
profile has none and the trial names one anywhere else (`OPENAI_BASE_URL`, a `base_url`, `--env-file`). AJX does not see an address that is only in an
image, or in a script that a runner starts. A command of your own from `[adapters.*]` gets the second name only when there is no address.

A key and the address it is for stay together. The reporter and a clean cell do not read your own settings, so an address that stands only
there does not reach them. AJX compares the key itself, and never tells it, with each place that sends it to an address:

| The address stands in | What AJX does when a call gets the same key without it |
|---|---|
| `~/.codex/config.toml` (`openai_base_url`, or the provider of `model_provider`), also for a key that `codex login` saved | refuses before the start |
| the `env` of `~/.claude/settings.json` (`ANTHROPIC_BASE_URL`) | refuses |
| what the trial gives a worker that uses it (its cell, `[auth.*]` or `[adapters.*]` table, runner, `--settings`), for the reporter; a cell's own `args`, for the call in which the agent tells how the work went | refuses |
| `[env]` or a cell's `env`, for a worker that does not use it itself: it can be for your product | says it in one line, and runs |
| your shell, but `unset` or a container keeps it out; the starting files; another cell; a file that cannot be read | says it in one line, and runs |

`OPENAI_BASE_URL` in the `env` of a Codex sign-in goes to Codex as `openai_base_url` too, when it uses an API key and runs on this machine. A ChatGPT
sign-in beside a `model_provider` of your own gets a line: the ChatGPT account is used. AJX does not see an address that a script, an image, a
sign-in plugin or an option of your own agent sets, or that a prefix such as `env -u` takes away.

It holds for a login too. When a sign-in such as `claude-subscription` takes your shell's key away but not the `ANTHROPIC_BASE_URL` beside it, your
Claude login would go to that address: AJX refuses, and `unset = ["ANTHROPIC_BASE_URL"]` in the sign-in is the way out. Any other login (Claude,
ChatGPT, `CLAUDE_CODE_OAUTH_TOKEN`, `CODEX_ACCESS_TOKEN`) that goes to an address which is not its own, as with a gateway that takes your Claude
login, gets one line. So does a key of the trial's own that would go to the gateway your shell names for another key. An `OPENAI_BASE_URL` in your shell or in `[env]` gets none beside a ChatGPT login: only a Codex before 0.119.0 reads it.

A refusal names the setting and the file, never a value. Give the reporter a sign-in of its own, as a copy of the old one with the address
added; a finished attempt gets its report that way too:

```toml
[reporter]
harness = "claude-code"
auth = "report"

[auth.report]
type = "anthropic-api"
env = { ANTHROPIC_BASE_URL = "https://gateway.example.com" }
```

For Codex the type is `openai-api` and the variable `OPENAI_BASE_URL`. For a key that `codex login` saved:

```toml
[auth.report]
type = "codex-chatgpt"
env = { OPENAI_BASE_URL = "https://gateway.example.com/v1" }
args = ["-c", 'openai_base_url="https://gateway.example.com/v1"']
```

An agent that says it is signed out, or whose sign-in has ended, is `NOT READY`. A sign-in that is there, or a
key that is set, is `READY`: whether the provider accepts it shows only in a model call, so the `READY` line says
that this was not checked. An agent from `[adapters.*]` or a plugin is named there too: AJX has no way to ask it.
The sign-in of a worker that a docker or wrapper runner starts is not asked on this machine, but for the saved one that
a docker runner gets a copy of. It is `NOT CHECKED`, also when AJX has no way to ask it, unless a key is passed in.

## Select skills without changing your installation

Skills support `none`, `selected` and `snapshot`. Both `selected` and `snapshot`
require explicit local directories containing `SKILL.md`; snapshot mode never
imports a live user configuration directory. AJX copies the complete supported
skill tree, records content hashes, and checks for source changes during copying.
An optional `pins = { "csv-guide" = "FULL_SHA256" }` table asserts expected hashes.

The parser accepts portable name/description frontmatter and descriptive
metadata (`license`, `compatibility`, `metadata`, `version`,
`disable-model-invocation`, `user-invocable`, `argument-hint`). `allowed-tools`
is accepted and recorded on the skill entry as `declared_tool_grants`; AJX does
not enforce tool grants, and a worker that bypasses approval prompts is not
restricted by them. The configuration manifest states this per skill, and
reports list it under profile limitations. Write `allowed-tools` and `version`
as single plain or quoted scalars; grants separate on spaces or commas outside
parentheses, so `Bash(git add:*), Read` stays two grants. YAML block or flow
lists for these fields are not accepted. Fields that imply execution semantics
AJX cannot resolve (hooks, dependencies, context) fail validation, as do hidden
caches, credential-like filenames, symlinks and ambiguous trees. Empty
`.gitkeep` and `.keep` placeholders are copied and hashed like other files so
the recorded hash matches the published skill; a non-empty placeholder is
rejected like any other hidden file. This structural check
does not scan arbitrary file contents for secrets. Snapshot copies are checked
again before execution and narration. Setup or a previous turn cannot silently
add a different skill or modify the pinned profile.

Codex, Claude Code and Kiro CLI have explicit profile controls. AJX checks the
installed CLI's version, required flags and supported configuration before use,
inside the selected environment. Unsupported versions fail before the task.
Other harnesses can still use existing worker adapters, but explicit skill
profiles require a qualified adapter.

| Harness | Authentication for explicit profiles |
|---|---|
| Codex | Copied `codex-chatgpt` login or a configured API/provider auth profile |
| Claude Code | API-key or supported cloud-provider credentials below; subscription/OAuth account skill syncing is not supported |
| Kiro CLI | Explicit `env` auth declaring `KIRO_API_KEY`; the image/local install needs its chat companion executable |

For example, Kiro can use:

```toml
[auth.kiro]
type = "env"
isolates_config = true
required_env = ["KIRO_API_KEY"]
```

### The sign-in that the trial names pays

Each agent takes its credentials in an order of its own, and a variable of your shell can stand before the one that your trial names. AJX
keeps such a variable from every call that has this sign-in: the worker and its own account, with an environment profile or without, and the
report calls when `[reporter]` names a sign-in too. A `[reporter]` with a `harness` and no `auth` goes on with what your shell has: beside a cell on your plan
an `ANTHROPIC_API_KEY` of your shell pays the report calls. `validate`, `run`, `ci` and the page say so before the start; to put them on your
plan too, write `auth = "claude-subscription"` under `[reporter]`. Setup, preflight, checks and cleanup still get it, so a product that calls Claude or Gemini itself can be tested beside any sign-in.
`ajx doctor` says it in one line: "the agent does not get ANTHROPIC_API_KEY of your shell; setup, checks and cleanup do ...".

| The trial names | AJX keeps from the agent, when only your shell has it |
|---|---|
| `AWS_PROFILE` (`claude-bedrock`) | `AWS_BEARER_TOKEN_BEDROCK`; `CLAUDE_CODE_SKIP_BEDROCK_AUTH` with its `ANTHROPIC_BEDROCK_BASE_URL` |
| `AWS_ACCESS_KEY_ID` | the same, and `AWS_PROFILE` |
| `AWS_WEB_IDENTITY_TOKEN_FILE`, `AWS_CONTAINER_CREDENTIALS_*` | these, and `AWS_ACCESS_KEY_ID` |
| `ANTHROPIC_API_KEY` | `ANTHROPIC_AUTH_TOKEN`, and what chooses another provider (`CLAUDE_CODE_USE_*`) |
| `CLAUDE_CODE_OAUTH_TOKEN`, or the type `claude-subscription` | these two and `ANTHROPIC_API_KEY`, `ANTHROPIC_PROFILE`, `ANTHROPIC_FEDERATION_RULE_ID` |
| `ANTHROPIC_FOUNDRY_API_KEY`; `AZURE_CLIENT_ID` | `ANTHROPIC_FOUNDRY_AUTH_TOKEN`; that and `ANTHROPIC_FOUNDRY_API_KEY` |
| `CODEX_ACCESS_TOKEN` | `CODEX_API_KEY` (for an account see below) |
| `GEMINI_API_KEY`; `GOOGLE_APPLICATION_CREDENTIALS` (`gemini-vertex`) | `GOOGLE_GENAI_USE_GCA`; that and `GOOGLE_API_KEY` |
| `auth` with `cursor-login` or `github-login` | `CURSOR_API_KEY`; `COPILOT_GITHUB_TOKEN`, `GH_TOKEN` and `GITHUB_TOKEN` |

- **A command of yours that starts the agent itself**, such as a check with `claude -p`, gets the key too, and then that call is paid with it and not with
  the sign-in of the trial. Write `env -u ANTHROPIC_API_KEY claude -p ...` there to keep it on your plan. ajx cannot see what each command starts, so
  `validate` and `run` say it in one NOTE whenever your shell has `ANTHROPIC_API_KEY`, `GEMINI_API_KEY` or a `*_USE_*` switch that the sign-in type keeps from the agent.
- **To keep one from the commands too**, write it under `unset` in the `[auth.*]` table: `unset = ["ANTHROPIC_API_KEY"]`. Then no NOTE is said.
- **An attempt that an ajx up to version 1.2.3 began** goes on as it began: its checks and its cleanup do not get the key. For checks with the key start a new attempt.
- **An `[environments.*]` profile** gives nothing of your shell to the commands: hand the key over under another name, as `TASK_ANTHROPIC_API_KEY` below.
- **To name one** is to write it in the `env` or the `required_env` of the `[auth.*]` table, or to write the type as the `auth` of the cell or
  the reporter. In `[env]` and in the `env` of a cell a credential can be for the task: there only the key that the type itself needs counts.
- **Who names none** goes on with what the shell has: no `auth` at all, or `claude-bedrock` or `gemini-vertex` without an account.
- **Every variable that a sign-in names must have a value**, whatever it is for and whoever pays: each `${VARIABLE}` in `env`, `args` or `codex_home` of the
  `[auth.*]` table, each name in `required_env` that the call does not get (the reporter gets no `[env]` and no `env` of a cell), and
  `CODEX_HOME = "${VARIABLE}"` in `[env]` or the cell with `codex-chatgpt`. When one is missing or empty, `run` says which, starts nothing and ends with exit code 2,
  `ajx doctor` says `NOT READY`, `ajx ci` ends as `not_ready` (when doctor is not skipped), and `validate` warns. Else a call, the setup, a check or the cleanup could
  act with another account, key or address: the task's own `AWS_ACCESS_KEY_ID` would give way to the default account in `~/.aws`. `run --dry-run` needs none.
  - The ways out: set the variable; take the name out of the table, to go on with what the agent and the commands find by themselves; write a value that is
    empty on purpose out (`NAME = ""`); or put a value that only some machines have (`HTTPS_PROXY`, `AWS_REGION`) into a second `[auth.*]` table.
  - What may be missing: `AWS_SESSION_TOKEN`, since a lasting key has none; `CODEX_HOME` beside a `codex_home`, which counts first; and of two credentials of one agent the one
    that it takes first, when the same table gives the next one too (`GH_TOKEN` is there, `COPILOT_GITHUB_TOKEN` is not). The other way round the start stops: the agent would not use the missing one, so it is for the task.
  - An attempt whose worker is done waits too: its checks and its `[[teardown]]` get these variables, so without one they could act in your own account. `run` ends with exit code 2 and
    changes nothing of it, and `ajx status` and the console say what it `WAITS` for. The same holds when such a variable has another value than when the attempt began. Set the variable and type the command again: they go on once. Or clean up by hand and say so with `--cleaned-by-hand`.
    A name that only the agent gets (`args`, `codex_home`, its own key such as `ANTHROPIC_API_KEY`) holds nothing: such an attempt is cleaned up and shown, and its missing report call says the same line and is not made.
  A worker behind `[runner] type = "docker"`, or behind a prefix that begins with `ssh`, `docker`, `podman` or `kubectl`, can have a `required_env` name on
  its own side (the image, `-e NAME=value`): there `run` only warns, but for `openai-api`, which hands the key over itself. `-e NAME` fetches it from this
  machine, so it has to be here. The reporter and an `[environments.*]` profile get it from this machine alone.
- **`anthropic-api` without a name in the table** is for the key and for the token. When your shell has both, Claude Code takes `ANTHROPIC_AUTH_TOKEN`,
  and `validate` and `run` say so in one line.
- **What the trial gives** stays, wherever it stands. To pay with the variable of your shell, name it:
  `env = { AWS_BEARER_TOKEN_BEDROCK = "${AWS_BEARER_TOKEN_BEDROCK}" }`.
- **`cursor-login` and `github-login`** mean the saved login alone: on a machine that has only a key, such as a CI runner, leave `auth` out or name
  the key. `validate` and `run` say in one line that the key is not used.
- **With `github-login`** the `gh` commands of the worker do not get `GH_TOKEN` from your shell. When the task needs it, name it in the `env` of the `[auth.*]` table; Copilot then pays with it too.
- **Kiro CLI** takes a saved login before `KIRO_API_KEY`, also before one that the trial names, so AJX leaves that key where it is. `ajx doctor` then says that the login pays;
  `kiro-cli logout` ends it.
- When earlier calls of a trial got the variable, `run` and `report` say in one line that the payer changes.

### Variables for the agent and the checks

`[env]` and a cell's `env` give plain values to the agent, the setup, the checks and the cleanup. They are taken as written: `TOKEN = "${TOKEN}"`
there is the text `${TOKEN}`, not your token. AJX fills in `${VAR}` in the `env` and `args` of an `[auth.*]` table:

```toml
[auth.mine]                          # the cell says auth = "mine"
type = "inherit"                     # or the sign-in type that the cell names; the line of ajx says which
env = { SHOP_TOKEN = "${SHOP_TOKEN}" }
```

| Where the agent runs | A variable of your shell |
|---|---|
| this machine, no environment profile | the agent and the checks have it anyway, so you need not write it. But ajx hides only what the trial gives: for a secret write `required_env = ["SHOP_TOKEN"]` in `[auth.*]`, or its `env` as above, else a command that prints it shows it. They do not have it when `unset` of the sign-in names it, and not `GIT_*`, `CLAUDE*`, `BASH_ENV` or a cache folder: ajx or the agent can drop or set those |
| `[runner] type = "docker"` | the checks have it; for the agent name it in `[auth.*]` as above. A path such as `$HOME` is another one in there: write it out |
| `[runner] type = "wrapper"` | it depends on the prefix: `ssh`, `sudo` and `docker exec` pass nothing on, `nice` and the like all |
| an `[environments.*]` profile, local or container | name it in `[auth.*]` as above. A path such as `$HOME` is another one in there: write it out |

With Cursor or Copilot, `type = "cursor-login"` or `"github-login"` in such a table means the saved login alone: a key in your shell pays no more.
`inherit` keeps what paid before.

**A variable that the agent itself signs in with** (`ANTHROPIC_API_KEY` for Claude Code, `GH_TOKEN` for Copilot, and the others in the table above)
is a sign-in when an `[auth.*]` table names it, in `env` or `required_env`: the agent can then pay with it in place of another sign-in that your shell has.

- **Write no line for it, and who pays stays as it is.** The agent and the checks get it from your shell, and AJX hides these by name. The agent takes
  its sign-ins in its own order, so it can be this one that pays; `ajx doctor` says which are set.
- **For the task alone**, or where your shell's value does not get there (docker, an environment profile), hand it over under another name:
  `env = { TASK_ANTHROPIC_API_KEY = "${ANTHROPIC_API_KEY}" }`, and `ANTHROPIC_API_KEY="$TASK_ANTHROPIC_API_KEY" ./shop` in the commands that need it.
  When it must never pay for the agent on this machine, do not export it under its own name either.

`validate`, `doctor`, `run` and `ajx ci` say it in one line when a value under `[env]` holds `${NAME}` or `$NAME` of a variable that your shell has or an
`[auth.*]` table fills in. They say nothing of `EDITOR`, `VISUAL`, `PAGER`, `BASH_ENV`, `PS1` or a name that ends in `_COMMAND` or `_CMD`: a shell
reads such a value again and fills it in then.

### The Codex sign-in

With `codex-chatgpt`, AJX uses one Codex account for the worker, the reporter and `ajx doctor`, which
prints the file it looked at. The account is that of the first folder that the trial names, else your own:

1. `codex_home` in the auth profile: a path; `~/` and `${VAR}` work
2. `CODEX_HOME` in the auth profile's `env`, in the cell's `env` or in `[env]` (a cell's own counts for that worker only)
3. your own `CODEX_HOME`
4. `~/.codex`

A folder with a `${VAR}` that is missing or empty here is refused, and no later step is taken in its place. `CODEX_HOME = ""` means `~/.codex`.

```toml
[auth.work]
type = "codex-chatgpt"
codex_home = "~/.codex-work"
```

Name the profile on the cell and under `[reporter]` (`auth = "work"`): each of them that does not name it uses
the account of steps 2 to 4.

A `CODEX_API_KEY` or `CODEX_ACCESS_TOKEN` in your shell would go before that account, so AJX keeps both from the agent (setup, checks and
cleanup still get them), and `ajx doctor` says that it is not used. The account pays for each call, unless:

- the trial gives the key itself, in `[env]` or in the `env` of the cell or the sign-in: then the key pays;
- no sign-in names a `codex_home` (or a `CODEX_HOME` that is not there), and no ChatGPT sign-in is saved when the attempt begins (an API key that `codex login` saved is none): then the key goes on to pay;
- the settings or options that this Codex reads choose another model provider or address: then all stays as you set it up;
- the words of the runner name the key (docker's `args = ["-e", "CODEX_API_KEY"]`);
- `codex_home` names a folder where nobody signed in, or `CODEX_HOME` in the `env` of the sign-in names a folder that is not there: `validate`, `doctor` and `run` refuse, and say how to sign in there or how to use the key.

When earlier calls of a trial got the key and the account pays from here on, `run` and `report` say so in one line. To pay with the key, name it: `type = "openai-api"` with `env = { OPENAI_API_KEY = "${CODEX_API_KEY}" }`.

A clean worker and every report call get a copy of `auth.json`, which AJX removes afterwards. AJX never
changes your own file. Codex renews a sign-in while it runs, about 8 days after the last renewal, and
a renewal uses up the sign-in it started from. When that happens in the copy, the renewed sign-in is removed with
it: your own Codex, and every attempt or report call that still comes, can then fail with "refresh token was already used".

- **Before the run**, `ajx doctor` says `NOT CHECKED`, not `READY`, when the last renewal is more than 7 days old,
  or when the file has no date of it (an API key saved with `codex login` has none: use `openai-api` for that).
  It reads that date only. Run `codex login`, then start the run.
- **After the run**, `ajx run`, `ajx ci` and `ajx report` end with a `SIGN-IN:` line when a copy was renewed
  (`ajx ci` also records the warning `sign_in_renewed`). Run `codex login` to sign in again.

With `config = "user"` the worker uses your own folder, so a renewal stays; a Codex reporter still gets a copy.

`required_env` works in a profile of any type: `ajx doctor` and the run ask for each variable and start nothing without it, and its value is
hidden in what a command prints. Only `type = "env"` also hands it on to an explicit environment; with
another type give it there by name, as in `env = { MY_TOKEN = "${MY_TOKEN}" }`.

Select `auth = "kiro"` on the Kiro cell. Required variable values come from the
caller; do not write credentials into TOML.

Explicit environments reject a variable that is both supplied and matched by
`auth.unset`, including trailing-star patterns. For example, an
`env.OPENAI_API_KEY` declaration together with `unset = ["OPENAI_*"]` fails
validation before preparation. Remove the overlapping unset pattern or remove
the declaration. This check covers trial, cell and auth variables, including
variables forwarded through `required_env`. Unrelated caller credentials are
not inherited, so broad ambient-clearing patterns are usually unnecessary.
Legacy runners retain their existing override precedence.

Built-in cloud profiles require complete, explicitly declared credential routes
for both local and container environments:

| Auth type | Supported route |
|---|---|
| `claude-bedrock` | `AWS_REGION` plus `AWS_ACCESS_KEY_ID` and `AWS_SECRET_ACCESS_KEY`, or `AWS_BEARER_TOKEN_BEDROCK`. Declare `AWS_SESSION_TOKEN` too when using temporary keys. When the profile's `env` sets `AWS_REGION` and nothing declares `AWS_DEFAULT_REGION`, the worker also receives `AWS_DEFAULT_REGION` with the same value (botocore-based tools read only that name); an `[env]` or cell value identical to the profile's is not reported as a collision, and an `unset` pattern covering `AWS_DEFAULT_REGION` suppresses the mirror. |
| `claude-foundry` | `ANTHROPIC_FOUNDRY_RESOURCE` or `ANTHROPIC_FOUNDRY_BASE_URL`, plus `ANTHROPIC_FOUNDRY_API_KEY` or all of `AZURE_CLIENT_ID`, `AZURE_TENANT_ID`, and `AZURE_CLIENT_SECRET`. |
| `gemini-vertex` | `GOOGLE_CLOUD_PROJECT`, `GOOGLE_CLOUD_LOCATION`, and `GOOGLE_API_KEY`. |
| `claude-vertex` | Built-in file-based ADC is unsupported in explicit environments; use a custom auth plugin with credential staging and cleanup. |

Declare credentials in the trial, cell, or auth environment. Prefer `auth.env`
with `${VAR}` references so secrets stay outside the trial:

```toml
[auth.bedrock]
type = "claude-bedrock"
env = { AWS_REGION = "${AJX_AWS_REGION}", AWS_BEARER_TOKEN_BEDROCK = "${AJX_BEDROCK_TOKEN}" }
```

Selecting a cloud profile does not forward ambient credentials. AWS profile/SSO
files, default ADC, Azure CLI login, file-based and default identity routes, and
skip-auth controls are not supplied by these built-ins. Explicit file paths do
not make caller files available in a container. Unsupported selectors are
rejected even alongside direct credentials; remove them from explicit env
declarations. An unset pattern cannot cancel a conflicting declaration. A custom auth
plugin must stage credentials inside the selected environment and remove them
before archival. A preconfigured gateway can use `type = "env"` with its complete
explicit auth contract. Legacy runs without environment profiles retain their
existing credential behavior.

Optional plugins and hooks currently support **`none` only**. Their controls
are separate from skills; selecting plugins/hooks is rejected until their
dependencies and permissions have an implemented adapter. Managed policy and
harness built-ins may remain and are reported separately. `require_absence`
is not supported: disabled activation is not a claim that arbitrary content is
unreadable or that every built-in was removed.

Installed, discoverable, enabled, loaded and invoked are separate report states.
Without activation telemetry, loaded/invoked remain `unknown`. No skill-use or
usability improvement is inferred merely from enabling a skill.

## Setup, verification and cleanup

Setup, preflight and teardown default to `location = "environment"`. Verification
defaults to `location = "host"`, using trusted check code outside the container.
Shell checks can explicitly select either location. A cell with a legacy
`docker` or `wrapper` runner has no such environment: `ajx validate`, `doctor`,
`run` and `report` refuse `location = "environment"` there, and say to write
`"host"` or to use an environment profile. `ajx status` and the cleanup stages
still read such a trial. File and HTTP checks run on
the host; host file checks inspect collected/bind-mounted output. `file_exists`
globs must stay beneath the workspace. `*`, `?` and `**` are patterns, and `[0-9]` is one of these characters. A part in brackets also counts
as the name that it is, so `app/[slug]/page.tsx` finds that file of Next.js. It finds `app/s/page.tsx` too: when the starting files pass
the check by such a file, `validate` and `run` say it before the start, with the path for the name alone (`app/[[]slug]/page.tsx`). Only regular files can satisfy a file
check, reached without symlinks; a symlink that the starting files have counts
as what it leads to in the workspace, one that the worker made never does. `**`
goes into no linked folder.

What a `[[setup]]` makes in the container may not work on the host: a `.venv`
points to the container's Python, a build folder to its compiler. A check on the
host that uses it can fail right work, and pass work that is broken in the
container. When a `[[setup]]` runs in the container and a shell check has no
`location`, `ajx validate`, `ajx doctor` and `ajx run` name that check in one
`NOTE` line. It is about where the check runs, not a fault: write
`location = "environment"` to check in the container, or `location = "host"` if
the host is right, and the line is gone. Checks that only use programs such as
`test`, `grep` or `curl` of another address are not named. Beside each verdict
of an attempt in a container, `ajx run`, `ajx status` and the reports say where
the checks ran.

A check on the host may start a server in the background for the checks after
it. The check is judged by its own exit code, and ajx stops the server after
teardown. On Linux that holds also for one that detached itself (`setsid`, a
daemon) when it listens on a port that your checks name. Other detached
programs, and all of them on macOS, stay and are named. In a container environment such a server lives until the container is
removed; with the `local` backend a command with `location = "environment"`
ends together with everything it started.

HTTP checks use a fresh direct connection with ambient and global-opener proxies
disabled, recorded as `proxy_policy = "disabled"` in verification results.
They ask from the host. No port of an AJX container is open there, so
`url = "http://localhost:3000/"` never reaches a server that the worker started
in its container: right work would count as wrong. `ajx validate`, `ajx doctor`
and the console's Start card warn about such a check, unless a `[[setup]]`
command with `location = "host"` names the port. Ask from inside instead, with a
program that the image has:

```toml
[[verify]]
name = "the page answers"
type = "shell"
location = "environment"
run = "curl -fsS http://localhost:3000/"
```

The coordinator's normal TLS certificate trust still applies. The `url` may hold
`${VAR}` references and a sign-in (`https://user:${PASSWORD}@host/health`), which
is sent as basic authentication; percent-encode a value that holds a space, `%`
or one of `/ ? # @ : [ ]`. Records show the url as it is written. An HTTP check
that needs a proxy must use an explicitly configured host shell check.

With a root coordinator, AJX restores the planned non-root worker's ownership
of its private workspace, home, configuration and cache after staging
configuration and after each successful host-located setup command. This lets
the worker modify prepared files without changing ownership of original
extra-mount sources or unrelated host directories.

Host shell checks use a separate private home and cache, with tools resolved
from the coordinator's absolute search paths outside worker directories. A
worker-installed tool cannot replace the host check's executable through its
`PATH`. Checks still read worker-controlled output; use trusted validation code
and an isolated interpreter mode when applicable, such as Python's `-I`.

Git is such a tool, and the worker's repository can name programs that git
starts. In the `[[verify]]` commands of a host check AJX switches off those that
`git status`, `git diff` and `git log` would start, through git's environment
variables. The repository is not changed, and neither is what it does not name.

| The repository names | In a host check |
|---|---|
| `core.fsmonitor` | off |
| hooks (`core.hooksPath`, `.git/hooks`, `hook.*`) | off, unless the command itself asks for hooks: `git commit`, `merge`, `rebase`, `push`, `pull`, `checkout` and the like |
| `filter.*.clean`, `smudge`, `process` | off: the file counts as it is. Git LFS that your starting files have (`git lfs install --local`) stays on while the worker changed no setting of that repository |
| `diff.external`, `diff.*.command` | replaced by plain `diff -u` |
| `diff.*.textconv` | off: the file's own text |
| `gpg.program`, `gpg.*.program` | git's defaults, from your own `PATH` |
| missing objects of a partial clone | not fetched (git 2.45 or newer) |

When a filter or a diff program was off, a note beside the verdict says so:
git can then call a file changed that is not, or the other way round (`nbstripout`,
LFS that the worker installed). `location = "environment"` runs the check with it. A command
that does nothing but read settings (`git config`) sees the repository as it is. When AJX cannot
know what a repository names, a check that calls git is not run and fails with
the reason: a folder that git can enter and nobody can list, or settings for
some branches only (`includeIf "onbranch:..."`).

Not covered: teardown commands; a check that itself asks for a hook, or runs
the worker's code (`make test`); other git commands that start programs of their
own (`git merge` drivers, `git fetch` helpers, `git commit` editors, submodule
`update` commands); git older than 2.31; a worker's process that still runs and
changes the repository meanwhile; and settings that change what git reports
without a program (`info/exclude`, `status.showUntrackedFiles`). A legacy
`docker` or `wrapper` runner has no such protection: its checks run with your
own git and settings. A repository that belongs to another user, such as root in
the container, git refuses to read; a check that passed only because of that
fails, and says why.

A shell check inside the environment shares its potentially modified tools and
files. Its result has that trust limit. Specify the task's success checks,
credentials and stop conditions before running the matrix.

AJX records ownership before creating an environment and keeps it through
narration. The `release` stage then removes the environment before independent
reporting. Container timeout cancellation stops the non-root worker processes
and retains the same environment for teardown. If cancellation cannot be
confirmed, AJX removes the owned container and records that environment cleanup
commands are no longer available. A root-owned bounded supervisor also expires
the container if the coordinator disappears.
Local processes have weaker cancellation guarantees, recorded in their report.

If teardown includes environment-located commands and any teardown step fails,
automatic release and archival are deferred so you can repair the cleanup
inputs and retry the full sequence in the same environment:

```sh
ajx run trial.toml --runs ATTEMPT --stages teardown,release,render,archive
```

`ajx run` and `ajx status` name the container that waits, until when it lives,
and the command that ends it without that cleanup
(`--stages release,render,archive`).

`--runs` names attempts by id (`mycell-r2`, as `ajx status` lists them) and acts on those only.
`--cells CELL` repeats the stages for every attempt of the cell.

When the requested stages contain only `teardown`, `release`, `render` and
`archive`, AJX uses the normalized profiles and task prompt saved in the matrix
plan, and for each attempt the cell it ran with, by its own record. An edited cell
(another `environment`, `model` or `effort`, or none any more) is only compared, as long as the trial file is valid. Deleted or changed skill sources, task fixtures and mount fixtures do not
prevent cleanup of an existing attempt. Recovery preserves the original plan,
skips repetitions that never started, and renders without model synthesis.
Saved cleanup profiles cannot prepare, execute or narrate a task. A fresh run
still validates its source files. If a matrix has no saved profile contract,
restore its original profile sources before retrying cleanup: a profile that is not the
one an attempt ran in is refused, and the refusal names it.

Known staged credential files are still purged; restore any task credentials
needed for the retry through the trial's declared credential inputs. A container
keeps its original expiry deadline and is never restarted or recreated for a
retry. A teardown that a signal cut (Ctrl-C, the console's Stop) is different: ajx
removes the container at once, and the commands that ran in it cannot be repeated:
remove what is left yourself, then repeat the cleanup with `--cleaned-by-hand`.
If `ajx status` names a container that is not confirmed removed, run its
`docker rm -f` command or the `ajx run` command beside it. To discard the environment while leaving task cleanup recorded as failed,
explicitly run `--stages release,render,archive` without `teardown`. Host-located
cleanup failures do not retain the worker environment when the teardown has no
environment-located commands.

A stop while `prepare` makes the container waits a few seconds for Docker. When Docker
gives no answer, `run` and `status` name the container that it may still make. The next
run removes it; right after such a stop that run first looks for it, for up to 30 seconds.

Resume never recreates a missing container or silently repeats a task. Changing
a recorded profile, cell or prompt requires a new output directory. A failed
preparation is preserved too; fix the configuration and start a new attempt
instead of silently replacing its environment. Failed
release remains an error with evidence preserved; it cannot become successful
cleanup merely because the task succeeded. Retry release with the unchanged
trial using `--stages release,render`.

`--keep-workspace` retains local files for inspection, but no copied sign-in; a full run still releases
its container. A sign-in that `[[setup]]` made stays in the retained agent home. Without the flag the agent's
home and configuration folder are removed during archival, but for the transcript a report
is made from. Real
outputs can contain sensitive data and require review before sharing.

AJX makes a copy of a sign-in (`codex-chatgpt`), for a worker or for a report call, only outside the
output folder and outside any git repository, so that neither an upload of the reports nor `git add .`
takes it: in a private folder under `trial.workspace_root`, or, when that lies in one of the two, under
`/tmp`, `TMPDIR` or `/var/tmp`. If none of them will do, the run says so and stops. The copy is removed
when the attempt or the call ends. After a hard kill (`kill -9`) it stays there until the next `ajx run`
of the same trial.

An agent that runs on your machine can move or change your own Codex sign-in. AJX notes where it is before
an attempt or a report call begins, and looks again before it archives or removes anything. When the file or
its folder is not as it was (missing, another file, or other content without a later renewal date), AJX does not search for it: it takes nothing of that attempt into the reports,
deletes nothing, and an `ajx run` that should finish it ends with exit code 1. A `SIGN-IN:` line and the file `SIGN-IN-MOVED.txt` in the
attempt's folder name the folders to look in. Put back all that was moved, also the rest of
`~/.codex`. If you sign in again instead, still take every old sign-in and every file of yours out of those
folders: what stays there goes into the reports or is deleted. Then delete `SIGN-IN-MOVED.txt`: the next
`ajx run` finishes the attempt. As nobody can
tell whose agent it was, attempts that ran at the same time are held too, and no new one begins while the
sign-in is away. The folders of a report call lie in the output folder, so they are moved out of it, whole;
`SIGN-IN-MOVED-REPORT-CALLS.txt` beside them says where to, and each run says it again until you delete that folder.
The trial's own `[[teardown]]` runs also while an attempt is held, and can delete files in the workspace. A
`CODEX_HOME` that only the trial names, and that its own setup made or its own teardown removes, may go. When a setup or teardown makes a link that was there
lead elsewhere, AJX cannot tell that from an agent's doing, so it holds the attempt.
A renewal of the sign-in in its place, or a new `codex login`, is no change; a new API key during a run is.
While your sign-in is in its place, copies of it are left out of the reports, also when a later command archives a
workspace that a stopped run left, or, with `--stages archive`, one that `--keep-workspace` left. A file that AJX cannot read, as one that belongs to root, also one that git ignores, or that
has the form of a Codex sign-in that AJX does not know, can be a sign-in too, perhaps the only file of another account. AJX
does not delete it: the whole workspace stays outside the reports, and the run says where, and what to do to keep the rest. The folders of a report call are then moved out.
A sample of such a file that lies in your fixture is no reason for that; one that a `[[setup]]` makes is.
AJX cannot tell a changed file from yours after a hard kill when it had made no copy, notices nothing when
the sign-in was away already as `ajx` began, does not notice when only another file of `~/.codex` was moved,
and does not find a copy that is packed, part of another file or in another form.
AJX ends all that the agent of a report call started before it looks at the folder of that call. On a Mac it can miss a
process that moved to a session of its own, which can then still write a copy into that folder. The next `ajx run` moves
that folder out and says so: on a Mac, run it once more before you share the reports.

Versions up to 1.2.3 made the copy of a report call inside the output folder: if you
committed or uploaded that folder while a run was at work, or after a hard kill, look for an `auth.json`
in it, and sign out and in again if there is one.

On a handled interruption, AJX attempts pending task teardown and environment
release, then archives partial evidence unless `--keep-workspace` was requested.
Known staged credential files are purged even when release is unconfirmed or the
workspace is retained. Failed release keeps the original ownership records and
directories for retry; custom auth cleanup hooks wait for confirmed release.

Inspect `environment.json`, `agent-configuration.json` and `run.json`. The report,
journey and matrix show profile identities, hashes, capabilities, extension
states and cleanup status alongside the asks.
