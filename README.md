# AJX

**A**gent **J**ourney e**X**perience

[![Visit ajx.dev — the AJX website](docs/images/website-button.svg)](https://ajx.dev/)

## Get started: see your product through an agent's first attempt

Give AJX a **project and a real user task**. Your agent prepares a trial, a fresh
worker attempts the task, and AJX returns **product asks with evidence** and a
**visual journey**. Start with one attempt; add comparisons after you understand it.

### Paste this into your agent

Open your project in **Codex, Claude Code, Kiro CLI, or another agent with file
and shell access** on macOS or Linux. Paste the whole prompt below.
**You do not need to install AJX first.** Your machine needs Bash, `curl`, and
internet access; your agent handles the AJX installation and setup checks.

```text
Set up AJX and help me test how a fresh agent experiences this project.
Follow https://raw.githubusercontent.com/royosherove/ajx/main/docs/AGENT-QUICKSTART.md
to install the latest stable CLI and skill, then continue with the installed skill.

Use the project in this folder. Help me choose one small user task if needed.
Handle installation and setup checks; ask only for missing details or sign-in.
Show me the task, success check, access, and costs before running one attempt.
Then open the report and visual journey, and explain the top product
improvements with supporting evidence.
```

**What happens next:** your agent installs the CLI and skill, checks the worker
and reporter, and opens a small trial plan in the **AJX Console**. Review it and
press **Check and start**, or approve in chat. After the attempt, you get
prioritized product asks and the journey behind them.

You may need to sign in to the chosen agent CLI; the agent guides you when that
is necessary. No GitHub account is needed. The
[agent setup guide](docs/AGENT-QUICKSTART.md) lets it read the installed skill
directly in the current session. A host that requires a restart gets a short
resume prompt.

**Just exploring?** Replace “Use the project in this folder” with “Start with
the simulated AJX demo; do not make model calls.” The agent can install AJX and
show the demo without worker credentials.

![Four steps: bring a task, check the plan, run a fresh agent, and inspect asks and evidence](docs/images/first-run.svg)

**Why run it?** Find confusing setup, unclear errors, missing instructions, and
workarounds that a passing test might miss. Each supported ask gives your team a
change to consider, the events behind it, and a way to check the result of a fix.
A trial describes the tested task and conditions, not a universal product score.

## Manual setup and a ready-to-run example

Prefer to install AJX yourself? Follow these steps. If you used the prompt
above, your agent handles setup; you can skip to [what you get back](#what-you-get-back).

### 1. Install the CLI and skill

On **macOS or Linux** (Apple silicon/ARM64 or Intel/x86-64), run this one line
in Bash or Zsh. It uses `curl` and needs **no GitHub login**:

```sh
bash -o pipefail -c 'curl -fsSL https://github.com/royosherove/ajx/releases/latest/download/install.sh | bash' && export PATH="$HOME/.local/bin:$PATH"
```

This downloads the **latest stable release**, verifies its checksum,
and installs `ajx` plus the **matching complete skill** for Codex, Claude Code,
and Kiro CLI. It sets up your shell's `PATH` and needs **no Go, Python, Git,
or administrator access**.
**The one-liner installs both the CLI and the skill; there is no separate
`ajx install` step.** Its output lists every installed skill location.
Existing unmanaged files are preserved; the installer explains how to back
them up and replace them if needed. See [installation options](docs/INSTALL.md)
for a single host, another skills directory, pinned versions, and manual setup.

After installing, run **`ajx update`** for future releases. It checks the CLI
and skill separately, then lets you choose **CLI + skill** or **CLI only**.
Use `ajx update --check` to check without changing anything. The one-liner
also works for updating older installations that do not have this command.

**Start a fresh agent session** after installing. Kiro custom agents also need
the [skill resource entry](docs/HARNESS-SUPPORT.md#install-and-invoke).

For a real trial, you also need:

- **An agent with file and shell access**, such as Codex, Claude Code, or Kiro CLI.
- **An installed, authenticated agent CLI** for the worker and reporter. The
  coordinator helps check compatibility; a desktop chat login alone may not
  authenticate a separately installed CLI.
- **A small task and permission to run it.** Start with fictional data in a
  disposable workspace. No AWS account or Docker is required for a local trial.

**Try the CLI before a real trial:**

```sh
ajx version
ajx console demo trials/console-demo
```

The console opens a simulated trial. Press **Check and start** to see the run,
asks, and journey; this uses no agent, model, cloud account, or provider login.
For static fictional reports, run `ajx example trials/example` and open
`trials/example/index.html`.

### 2. Give your agent this first brief

Paste this into the agent where you installed AJX. Use `$ajx` in Codex or `/ajx`
in Claude Code and Kiro CLI if you prefer an explicit invocation.

```text
Use the AJX skill to try jq as a new user would.

Task: convert three fictional orders from JSON to CSV, preserving the order,
column names, and every value. Check the actual CSV after the worker stops.
Materials: jq's built-in help only.

Start with one attempt using my current agent CLI if supported.
Check AJX, the worker and reporter CLIs, authentication, and jq first.
Use a disposable local workspace; no cloud resources or system installations.
Propose a short time limit and explain any model costs and access limits.
Open the trial in the AJX Console so I can review the task, success check,
environment, and run plan, and start it there.

Afterward, open the report and visual journey. Explain the top product asks,
what evidence supports them, and what I should try changing next.
```

Replace **jq**, the **task**, and the **materials** with your own CLI, SDK, API,
or project. For example: “Use the quickstart to create a local project and save
a successful response.” You do not need to write TOML or choose a matrix first.

### 3. Check the small plan, then let AJX run

Your coordinator checks setup, proposes defaults, and opens the plan in the
**AJX Console**: a local page where you review it, press **Check and start**,
watch the run, and read the results. You can also approve in chat. Supply what it cannot
infer: the intended user outcome, allowed materials, permissions, and any limits.
The [first-run guide](docs/GETTING-STARTED.md) shows a sample plan and common fixes.

| You decide | Your coordinator handles |
|---|---|
| What a user should accomplish | A neutral task prompt and a check of the actual result |
| Which materials the user would have | Giving the worker those materials, without hints about expected defects |
| What the worker may access or change | Checking the CLI, authentication, environment, and cleanup requirements |
| Whether the proposed scope is right | Writing the trial, running checks, launching, and opening the reports |

The task worker receives the task, not your discussion of suspected problems.
AJX analyzes evidence after the attempt. Model and reporting calls can cost
money; budget enforcement depends on the adapter. A fresh local directory
**does not sandbox filesystem or network access**. Workers may bypass tool
approval prompts. Choose a supported container profile when you need enforced
boundaries; your coordinator should explain this choice before launch.
Setup, check, and cleanup commands of a trial run as you, too: before each start
AJX names those that could reach
[your own database, server, or account](skills/ajx/references/artifacts.md#what-the-trials-commands-can-reach).

![A coordinator prepares the trial, a worker does the task, and reporting follows the recorded attempt](docs/images/roles.svg)

Expect a setup check, the task attempt, verification and cleanup, then narration
and reporting. Reporting adds time and model calls after the task ends. If the
worker blocks or times out, AJX preserves the available evidence. Incomplete
reporting stays labeled; an empty asks list is not proof of success.

On a Mac, a program the agent started in a session of its own, such as a
background server, can outlive the run. AJX says so, names the ones it knows
of, and gives the command that ends them; see
[Ending a worker](docs/ARCHITECTURE.md#ending-a-worker).

## What you get back

Open `index.html` in the output directory first. These are local HTML files;
you need no hosted AJX service to read generated reports.

The screenshots and [bundled reports](docs/example-report/) below use **fictional
commands, versions, events, and measurements**. They demonstrate the actual
renderer, not benchmark results.

### Decide what to improve: product asks first

`report.html` starts with prioritized changes. Expand an ask to see the
observation, workaround, evidence, measured cost, and verification steps.
Filter or sort the register to plan work.

![Fictional AJX report showing prioritized asks, linked events, and measured costs](docs/images/report.png)

### Understand why: follow the journey

`pretty-journey.html` includes a clickable event map, a filterable **table of
happenings**, and the first-person account. Forks, roadblocks, detours, waits,
gates, trust decisions, and helpful behavior have distinct annotation icons.
Reconstructed accounts and evidence gaps stay labeled.

![Fictional AJX journey with a fork, roadblock, wait, and evidence table](docs/images/journey.png)

### Compare the experience: asks for every configuration

`index.html` puts each run's asks alongside its version, harness, model, outcome,
time, tokens, and gates. Select runs to compare, then inspect the technical
table and comparability notes.

![Fictional AJX matrix showing asks for three configurations](docs/images/matrix.png)

| When you want to… | Open… |
|---|---|
| Start reviewing or compare runs | `index.html` |
| Prioritize a change | Per-run `report.html` or `asks.md` |
| Reproduce the obstacle | Per-run `pretty-journey.html` or `journey.md` |
| Inspect the evidence programmatically | `run.json`, `measurements.json`, `events.jsonl`, `matrix.json` |

Measured time, tokens, and tool calls come from code and available telemetry.
Modeled savings remain estimates. Several asks can share an event; do not add
their costs as independent savings. See the [FAQ](docs/FAQ.md).

## After your first report

Pick one supported ask, make a product or documentation change, and request a
fresh trial with comparable conditions. Use a new output directory: rerunning
the old directory resumes its saved attempt.

![An improvement loop: inspect evidence, make one change, run a fresh attempt, and compare](docs/images/improvement.svg)

| Next question | Where to go |
|---|---|
| How do I choose a task or recover from a setup problem? | [First-run guide](docs/GETTING-STARTED.md) |
| Can I see the flow interactively? | Open [the visual walkthrough](docs/start-here.html) locally after cloning |
| How does another harness or model perform? | [Harness support](docs/HARNESS-SUPPORT.md) and [trial options](skills/ajx/examples/trial.toml) |
| What if the worker has different tools, skills, or access? | [Environment and agent profiles](skills/ajx/references/environments.md), with a [plain vs guided CSV example](skills/ajx/examples/environment-profiles/) |
| Can a pipeline run this without an interview? | [Headless execution](skills/ajx/references/headless.md). `ajx run` can return exit code zero when task verification fails; the Go CLI's [`ajx ci`](docs/GO-CLI.md#headless-evaluation-ajx-ci) decides passed, failed or inconclusive from the task checks. |
| How does the evidence become a report? | [Architecture](docs/ARCHITECTURE.md) and [reporting method](skills/ajx/references/reporting.md) |
| Can I review, start and watch a trial in a browser? | [The AJX Console](skills/ajx/references/console.md). Try it free with `ajx console demo trials/console-demo`. |

The skill can coordinate from a compatible Agent Skills host; launching a
worker requires a supported CLI adapter. Local and local Docker environments
are implemented, and `ajx console` serves a local page for one trial. Remote
provisioning, selected plugins/hooks, a remote or shared live dashboard,
baseline regression gates and automatic improvement loops remain [designs](docs/design/).

## Work directly with the CLI

The skill uses this same CLI. For a hand-written trial:

```sh
ajx init trials/my-cli --product my-cli --harness codex
$EDITOR trials/my-cli/trial.toml trials/my-cli/task-prompt.md
# Replace the scaffold's task and add a check of the requested outcome.
ajx validate trials/my-cli/trial.toml
ajx doctor trials/my-cli/trial.toml
# Run only when the scope is authorized and doctor reports ready.
ajx run trials/my-cli/trial.toml
ajx status trials/my-cli/trial.toml
ajx status trials/my-cli/trial.toml --tail 10          # what the worker is doing right now
ajx export trials/my-cli/trial.toml --run my-cell-r1   # report.html, journey.html, asks.md to hand on; read them first
ajx console trials/my-cli                             # or review, start and watch it in a local web page
```

Without `--ask`, `ajx export` replaces local folders (the worker's, and your home)
with labels, turns links to files outside the three into plain text, and masks
nothing. The three files keep the agent's commands, their output, account
identifiers and URLs as they were recorded, a secret included if a command
printed one. Read them before you share them.

Choose `claude-code` or `kiro-cli` instead of `codex` as needed. `init` selects
the same reporter when supported; use `--reporter` to choose another.
`ajx plugins` describes adapters and their validation status. `ajx report trial.toml`
rebuilds the report pages from saved files. When two or more runs have asks, it
calls the reporter model once to group them (the synthesis), keeps the answer,
and calls again only when the runs, their asks, the `[reporter]` settings or the
prompt changed. `--no-synthesis` never calls a model; `--new-synthesis` makes a new synthesis
even when nothing changed.

### Native binary

The same CLI is also available as a single Go binary that reads and writes the
same trials and output folders. It adds a setup wizard for `ajx init`, `--json`
output, and `ajx ci` for pipelines.

The one-line installer above installs this native binary from
[GitHub Releases](https://github.com/royosherove/ajx/releases). Each version
includes checksums, its source commit, and a matching skill, tested together on
all four platforms. Successful `main` builds also keep development packages as
CI artifacts. See [manual downloads](docs/GO-CLI.md#download-and-install)
and [installation options](docs/INSTALL.md).

To build it yourself with Go 1.26.12 or newer:

```sh
go build -o bin/ajx ./cmd/ajx
bin/ajx init        # in a terminal, asks for the product, task, check and limits
```

See [the Go CLI](docs/GO-CLI.md) for installation, `ajx ci`, the JSON formats
and the differences from the Python CLI.

## Share and contribute

Keep real runs in the ignored `trials/` directory. Reports and archived
workspaces can contain private task content; review them before sharing.
See [SECURITY.md](SECURITY.md).

The native runtime is Go; the source checkout also includes a Python CLI that
uses only the standard library. Python plugins require that Python CLI and
Python 3.11+. Tests use synthetic fixtures:

```sh
python3 -I -m unittest discover -s skills/ajx/tests -p 'test_*.py'
```

See [CONTRIBUTING.md](CONTRIBUTING.md), the [coordinator skill](skills/ajx/SKILL.md),
and the [release checklist](docs/releasing.md). Licensed under [MIT](LICENSE).
