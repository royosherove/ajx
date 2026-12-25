# Use AJX with your agent

The `skills/ajx` directory is a standard Agent Skills package: `SKILL.md` has a
name and description, and the remaining files supply instructions, scripts,
schemas, and report assets. Install the complete directory. The coordinator
needs file access and a shell. The native installation needs no Python;
the source checkout and Python plugins need Python 3.11+.

## Install and invoke

| Host | Personal skill directory | Explicit invocation |
|---|---|---|
| Codex | `~/.agents/skills/ajx` | `$ajx` |
| Claude Code | `~/.claude/skills/ajx` | `/ajx` |
| Kiro CLI | `~/.kiro/skills/ajx` | `/ajx` |
| Another Agent Skills host | Its documented skill directory | Its skill picker or “Use the AJX skill…” |

Start with the [one-line installer](../README.md#1-install-the-cli-and-skill) and
[first-run guide](GETTING-STARTED.md). Start a new session after installing.
The installer registers all three skill paths above. Use
[`--skill-dir`](INSTALL.md#updates-options-and-existing-installations) for a
single host or another compatible host.
The host's skill mechanism loads the coordinator instructions; the worker's
headless CLI is selected separately in the trial.

Kiro's default agent discovers personal and workspace skills. A custom Kiro
agent needs a resource entry such as `skill://~/.kiro/skills/ajx/SKILL.md` in its
existing `resources` list. Keep its other resource entries.

Installation references:

- [Agent Skills format](https://agentskills.io/specification)
- [Codex skills](https://developers.openai.com/codex/skills/)
- [Claude Code skills](https://code.claude.com/docs/en/skills)
- [Kiro skills](https://kiro.dev/docs/skills/)

## Worker and reporter adapters

Any compatible host can coordinate AJX. Automated trials need a worker adapter
for the CLI they launch, and a reporter adapter for evidence analysis.

| CLI | Worker | Reporter | Current validation |
|---|---|---|---|
| Claude Code | Included | Included; tools disabled | Worker exercised live during development; reporter covered by offline tests |
| Codex CLI | Included | Included; read-only sandbox | Documented CLI contract and offline tests; live adapter validation pending |
| Kiro CLI | Included | Included; no trusted tools in headless mode | Worker exercised live during development; reporter covered by offline tests |
| Gemini CLI, Cursor Agent, GitHub Copilot CLI | Included | Use one of the above or a plugin | Live adapter validation pending |
| Custom headless CLI | Command template or Python plugin | Python plugin implementing `report()` | Validate against the installed CLI |

These statuses describe the adapters. They do not limit which Agent Skills host
can load and coordinate the skill. Offline tests do not establish compatibility
with every CLI version or model provider.

A Claude Code session can emit more than one `result` event when the agent
schedules its own continuation. The adapter sums turns, durations and token
usage across those segments, reports the cumulative cost, records the segment
count as `result_events`, and notes the aggregation in the run's limitations.
Other adapters keep single-result handling until a live run shows otherwise.

```sh
ajx init trials/example-task --product my-cli --harness kiro-cli
ajx plugins
ajx doctor trials/example-task/trial.toml
```

`init` sets the selected worker as the reporter when it supports reporting, and
Claude Code when it does not. It prints which agent writes the report.
Choose another reporter with `--reporter codex`, for example. When a hand-written
trial omits `reporter.harness`, AJX selects the first worker harness that has a
reporter adapter, with a Claude Code fallback if none does. The selection stays
fixed across the trial; it does not vary with each matrix cell.

```toml
[reporter]
harness = "codex"       # claude-code | codex | kiro-cli | a reporter plugin
# model = "your-model"
# auth = "your-profile"
```

AJX validates extraction and clustering responses against its bundled schemas,
including responses from CLIs without native schema support. Invalid output is
an incomplete reporting result. It does not silently become an empty register.
Copied reporter credentials are cleaned up after success or failure.

Codex's reporter sandbox permits read-only commands. Kiro retains user
configuration and reports that limit. A fresh session or restricted tool policy
is not a guarantee of complete filesystem or context isolation.

## Cell settings each agent takes

A cell setting that an agent does not take changes nothing in its command.
AJX names such an `effort` or `model` in `validate`, `doctor` and `run`, leaves
it out of the run's recorded settings, and says when two cells start the same
command. A permission setting the agent does not take is refused, because the
worker would get full approval instead. So is a misspelt key, with the right one
in the message; any other key AJX does not know is named.

| Harness | `model` | `effort` | `permission_mode` | `permission_args` in place of |
|---|---|---|---|---|
| `claude-code` | yes | yes | yes | |
| `codex` | yes | yes | | `--dangerously-bypass-approvals-and-sandbox` |
| `kiro-cli` | yes | yes | | `--trust-all-tools` |
| `gemini-cli` | yes | | | `--yolo` |
| `cursor-agent` | yes | | | `--force` |
| `copilot-cli` | yes | | | `--allow-all-tools` |
| `[adapters.NAME]` | with `model_args` or `{model}` | with `effort_args` or `{effort}` | | |

`permission_args = []` passes no approval option. In a run without a terminal
most agents then deny what they would ask about.

A cell's `args` go to the worker only. For `claude-code`, `codex`, `kiro-cli`,
`gemini-cli` and `cursor-agent`, the call in which the agent then tells how the
work went goes without them: a model, provider or account that they choose does
not hold there. `validate`, `doctor` and `run` say so. Two places reach both calls: `model` in the
cell, and `args` in the `[auth.NAME]` table of its sign-in, which every cell and
reporter with that `auth` gets:

```toml
[[cells]]
id = "gateway"
harness = "claude-code"
auth = "gateway"
model = "haiku"

[auth.gateway]
type = "inherit"
args = ["--settings", "/path/to/gateway.json"]
```

For `codex` with an API key (the auth type `openai-api`, or a `CODEX_API_KEY` that the
worker gets from the trial or from your own shell), a provider, profile or address in
the cell's `args` is refused before the start: a resumed Codex session does not keep
the address, so the key could go to another one.

The task text is an argument for `kiro-cli`, `gemini-cli`, `cursor-agent` and
`copilot-cli`. A text that starts with `-`, or is longer than 100,000 bytes, goes
to them on standard input, so it is neither read as an option nor too long for
the system. For an `[adapters.NAME]` that passes `{prompt}` as an argument, AJX
says so before the run. Set `prompt_via = "stdin"` and leave `{prompt}` out, or use
`{prompt_file}`. A `"--"` before `"{prompt}"` works only when nothing follows it:
`model_args`, `effort_args`, `clean_args` and a cell's `args` come after `execute`.

Do not put `{prompt}` inside a line that a shell runs, as in
`["bash", "-lc", "agent \"{prompt}\""]`: words of the text in backticks or `$( )`
would run as commands, also with single quotes around it. AJX refuses such an
adapter before anything starts. Pass the text as an argument of its own, which
works in a container too:

```toml
[adapters.agent]
execute = ["bash", "-lc", "agent \"$1\"", "agent", "{prompt}"]
```

Write `\"$@\"` in place of `\"$1\"` when `model_args`, `effort_args` or a cell's
`args` must reach the agent too. The same holds for `resume`, for the code of
`python3 -c` or `node -e`, and for the words behind `ssh`. For an agent on
another machine use `[runner] type = "wrapper"`.

AJX cannot know every program that hands a line to a shell. When `{prompt}` stands
in one part with other words, as in `"Do this: {prompt}"`, or anywhere behind a word
`ssh`, `validate`, `doctor`, `run` and `ci` say so in one line and go on. For
`["sg", "docker", "-c", "agent {prompt}"]` the line is right: give the text on
standard input. For an agent that only reads its arguments it is harmless, and ends
when `"{prompt}"` is a part of its own, with the other words in the task file.
No line is no proof: a program that joins its arguments for a shell, as in
`["watch", "agent", "{prompt}"]`, runs words of the text too.

The reporter stays fixed from its first result on. While every call of it
failed, you can change `[reporter]` and make the analysis again in the same
output folder: `ajx run <trial> --stages extract,measure,render`. For an agent that
cannot tell its own journey (`copilot-cli`, an adapter without `resume`), run
`ajx run <trial>` first: there the new reporter writes the journey.

## Choose a model

`ajx init` and the web console show model suggestions for the selected harness,
for both the worker and reporter. Use the model picker rather than guessing a
provider's spelling. Leave the model empty for the agent's default. You can
always enter a custom model ID, including a gateway or cloud-provider ID.

Changing a worker's Agent CLI also updates its generated name, such as
`kiro-cli-default` to `claude-code-default`. Custom names such as `baseline`
stay unchanged. The model picker refreshes for the new agent; choose its model
and sign-in method before saving.

| Harness | Examples offered | How to check your account's models |
|---|---|---|
| Claude Code | `sonnet`, `opus`, `haiku`, `fable`, pinned Claude IDs | `/model` in Claude Code |
| Codex | `gpt-6.1-sol`, `gpt-6.1-terra`, `gpt-6-astra`, `gpt-6-luna` | `/model` in Codex |
| Kiro CLI | Claude Opus, Sonnet and Haiku versions; GPT-5.6 Sol, Terra and Luna; `auto` | `kiro-cli chat --list-models` |
| Gemini CLI | Gemini Pro, Flash and Flash Lite versions; automatic routing | `/model` in Gemini CLI |
| Cursor Agent | GPT-5.6 variants, Composer, `auto`; custom IDs for other providers | `agent models` or `cursor-agent --list-models` |
| Copilot CLI | Claude, OpenAI and Gemini choices; `auto` | `/model` in Copilot CLI |

For Kiro and Copilot, AJX expands `opus`, `sonnet`, and `haiku` into the matching
dotted IDs before saving a new choice. For example, `--harness kiro-cli --model
opus` writes `claude-opus-5.5`. In Claude Code, `opus` stays an alias so that
Claude can resolve it for your provider. Codex does not accept the `opus` alias;
AJX asks you to choose a Codex model before creating or saving that plan.
Existing trials and recorded runs are not silently migrated to newer models.

Short OpenAI names work too: with Codex, `sol` becomes `gpt-6.1-sol`, `terra`
becomes `gpt-6.1-terra`, `astra` becomes `gpt-6-astra`, and `luna` becomes
`gpt-6-luna`. With Kiro or Cursor, `sol`, `terra`, and `luna` select their
GPT-5.6 versions. The full saved ID makes the choice explicit for comparisons.

The bundled catalog was checked on **November 4, 2026** against the providers'
documentation. Suggestions do not confirm access: CLI version, sign-in method,
subscription, region, and organization policy can affect availability.
If a suggested model is unavailable, update the harness or choose a model its
own picker offers. AJX does not make a paid model call to populate its picker.

The shared [catalog](../skills/ajx/assets/model-catalog.json) records its sources:
[Claude Code](https://code.claude.com/docs/en/model-config),
[Codex](https://developers.openai.com/codex/models/),
[Kiro](https://kiro.dev/docs/models/),
[Gemini CLI](https://geminicli.com/docs/cli/model/),
[Cursor](https://cursor.com/docs/cli/reference/parameters), and
[Copilot CLI](https://docs.github.com/en/copilot/reference/copilot-cli-reference/cli-command-reference).

## Explicit worker skill profiles

[Environment and agent profiles](../skills/ajx/references/environments.md) add
`none`, `selected` and explicit `snapshot` skill modes for Codex, Claude Code and
Kiro CLI workers. They use fresh configuration directories and capability checks
inside the selected local/container environment. They do not change the fixed
reporter's configuration.

These controls require supported CLI versions and isolated authentication.
Codex can copy its login; Claude profiles use API/cloud-provider auth; Kiro
profiles require an explicit `KIRO_API_KEY` and the chat companion executable.
Unsupported controls fail before execution. Optional plugins and hooks support
`none`; selected entries remain future work.

Profiles record content hashes and separate installed/enabled state from
loaded/invoked telemetry. Built-in and managed sources retain explicit
limitations. This feature does not upgrade an adapter's live-validation status
in the table above.

## Extend an adapter

For a worker, define `[adapters.<name>]` with an argv template or implement the
`Harness` contract. `version` names the command that prints the agent's version. In
an environment profile it runs before and after the task; when its program is
not the first word of `execute`, it runs outside the task's workspace.
For reporting, implement
`report(ctx, prompt, schema=None) -> {proc, text, structured}` and set
`can_report = True`. Use a fresh session with explicit tool restrictions.
AJX performs response validation and credential cleanup around the call.

See [ARCHITECTURE.md](ARCHITECTURE.md) for plugin discovery, normalization, and
measurement contracts. Do not map a reporter to a worker's unrestricted
execution command.
