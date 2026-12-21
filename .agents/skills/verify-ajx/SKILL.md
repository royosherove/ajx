---
name: verify-ajx
description: "Launch AJX from this checkout and prove a change the way a user meets it, on the ajx CLI (Go build or Python twin), the report pages it writes, and the local web console. Use before calling a change to AJX done, when a test passes but nobody has seen the feature work, or when asked to verify, drive or screenshot AJX. Uses only the fictional example, the simulated console demo and a shell worker; never an agent, a model, a sign-in or an account."
---

# Verify AJX

AJX is a command-line tool. A user types `ajx ...`, reads what it prints, opens the
HTML reports it writes, and reviews, starts and watches a trial in a local web page
(`ajx console`). This skill drives those three surfaces from the source checkout and
keeps proof. The feature recipes are in [features/](features/README.md); read the
index, then the file for the feature you changed.

The commands below are written for the repository root (the helper itself works
from any folder of the checkout). Set the helper once:

```sh
V=.agents/skills/verify-ajx/scripts/verify-ajx
```

If your shell forgets variables between commands, set `V` again each time and save
the run folder's path when `$V new` prints it: `new` makes another folder every
time it is called.

## Hard limits

- **No paid or signed-in run, ever.** Drive only `ajx example`, the console demo
  (`ajx console demo`), and trials made by `$V fake-trial`. A trial from `ajx init`
  names a real agent CLI: validate it, check it with `doctor --offline`, dry-run it,
  and stop there. Never `ajx run`, `ajx ci`, `ajx console start` or **Check and
  start** on it, and never plain `ajx doctor` on it (that checks sign-in).
- **Run `ajx` only through `$V ajx`.** It gives each call an empty environment, a
  throwaway home folder and refusing stand-ins for agent, `aws` and `docker`
  commands. A bare `bin/ajx` has none of that. It also refuses any word that,
  read as a path, points outside this run's `scratch/work`: an absolute path,
  `..`, a link that leads out, the part after `=`, a word that starts with `-`
  (after `--`, `ajx` reads that as a path too), and any word that starts with
  `~`. So a drive cannot read, start or stop a trial or console of another run.
  The check is on the words of the command. It does not look inside a trial
  file: a path written in a `trial.toml` is followed by `ajx` as usual.
- **Never `ajx console stop --all`** and never `ajx update`. The first stops every
  console of this user, including other people's work; the second contacts the
  release server. The helper refuses both, in any spelling, short ones such as
  `--al` and `--a` too. `ajx` itself now refuses a shortened `--all` (exit code 2)
  and prints the consoles before it stops them, but an older `ajx` build still
  takes the short spellings, so the helper's refusal stays as the second lock.
- **Change no product code while verifying.** A fault you find goes in your report
  with the exact steps.

## Launch

AJX has no server to keep alive. Launch means: build once, make a run folder, then
start each drive inside it.

```sh
$V build                 # go build into bin/ajx; prints "AJX <version> (go)" and the skill fingerprint
RUN=$($V new my-change)  # prints the absolute path of .ajx-local/verify/<time>-my-change-<pid>
$V doctor "$RUN"         # must end with DOCTOR OK
```

- Needs Go 1.26.12 or newer, `git`, `curl`, `lsof`, `python3` and a POSIX shell. Dependencies
  are vendored, so the build needs no network.
- Rebuild after every source change, including files under `skills/ajx/`: they are
  compiled into the binary.
- The run folder holds `evidence/` (kept) and `scratch/` (deleted by cleanup).
  Commands run with `scratch/work` as the current folder, so name trial folders with
  short relative names such as `demo`.
- Ready means `DOCTOR OK`. There is no port or log line to wait for at this point.
- The console is the only long-lived process. It starts when a recipe runs
  `ajx console demo <dir> --no-open`, picks a free port on `127.0.0.1` by itself, and
  is ready when that command returns its `AJX Console: http://127.0.0.1:...` line.
- Two runs can work side by side: each has its own folders, home and console port.
  One trial folder has one console; never point two drives at the same trial folder.

To verify the Python twin instead of the Go build, prefix the same commands:

```sh
AJX_VERIFY_IMPL=python AJX_VERIFY_PY=/path/to/python3.11-or-newer $V ajx "$RUN" ...
```

### Browser tools

Recipes that look at a page need Playwright with Chromium. Install them once (this
step downloads from the network; nothing else in this skill does):

```sh
$V tools     # venv in .ajx-local/verify-tools/, then Playwright and Chromium
```

Any `python3` from 3.9 on will do. The venv (about 150 MB) stays in the ignored
`.ajx-local/verify-tools/`; Playwright puts Chromium (about 300 MB) in its own cache
in your home folder, and `pip` fills its cache. Nothing removes them for you. On a
Linux that Playwright does not list as supported it says so and uses a fallback
build, which is fine. If Chromium then fails to start, the error names the missing
system libraries: install those with the system's package manager (on Debian or
Ubuntu, `playwright install --with-deps chromium` does it and needs root).

If the machine already has a Python with Playwright, point at it instead:
`export AJX_VERIFY_BROWSER_PY=/path/to/python`.

## Doctor

```sh
$V doctor "$RUN"
```

Run it before driving and whenever something looks off. It changes nothing in the
app or the run. (It builds one temporary file to compare and removes it; like any
Go build, that uses Go's build cache.) It answers:

| Line | Healthy answer |
|---|---|
| `build` | `bin/ajx matches this checkout`: a fresh build of the sources gives the same bytes. `STALE` means run `$V build`. |
| `shims` | agent, `aws` and `docker` commands resolve to the run's refusing stand-ins |
| `tripwire` | `0 of them agent launches`. Anything else means a drive tried to start a real agent: stop and find out why. |
| `console` | each console this run started: `up, pid N owns 127.0.0.1:PORT and answers`, or `stopped`. The server is found by its own command line among the run's processes, and must be the one listening on that port. |
| `others` | how many consoles belong to other runs. Never drive or stop those. |
| `procs` | the processes this run started that are alive |
| `guests` | shown only when a process the run did not start sits in its scratch folder (a shell left there, say). Cleanup will not delete the folder under it. |

It exits 0 with `DOCTOR OK`, or 1 with `DOCTOR NOT OK`. Without a build it still
runs to the end and says `DOCTOR NOT OK`.

## Drive

Two harnesses, both through the helper.

**The terminal.** `$V ajx RUN LABEL ARGS...` runs `ajx ARGS...` and records it:

```sh
$V ajx "$RUN" example example ex            # runs: ajx example ex
```

It prints what `ajx` printed, returns `ajx`'s exit code, and writes
`evidence/LABEL.meta` (command, times, exit code), `LABEL.out` (stdout) and
`LABEL.err` (stderr). A label used twice gets `-2`, `-3`, here and for the browser,
so an earlier record is never overwritten. Prefer `--json` where a
command has it and assert on fields, not on wording.

**The browser.** `$V browser RUN LABEL TARGET [--timeout N] STEP...` opens a page
in headless Chromium and runs the steps in order. `TARGET` is a trial folder whose
console this run started and still runs, or an `.html` file, both relative to
`scratch/work`; a target outside this run's `scratch/work` is refused. After
`TARGET` only `--timeout N` and steps are accepted; any other word is refused, so
the evidence folder, the label and the target are always the ones named here:

```sh
$V browser "$RUN" start demo 'click=button:Check and start' tab=Live shot=live
$V browser "$RUN" index ex/index.html snap=index shot=index
```

| Step | Does |
|---|---|
| `tab=NAME` | selects the console tab whose name starts with `Plan`, `Live`, `Results` or `Activity` |
| `click=ROLE:NAME` | clicks by role and exact accessible name |
| `fill=ROLE:NAME:VALUE` | fills a field found by role and exact accessible name |
| `press=KEY` | presses a key, such as `Escape` |
| `wait=TEXT` / `gone=TEXT` | waits until the text is visible / hidden (up to 120 s; put `--timeout N` right after `TARGET` to change it). The match ignores case and finds the text inside longer text, so pick words that appear nowhere else on the page. |
| `snap=NAME` | saves the accessibility tree as `LABEL-NAME.aria.txt` |
| `shot=NAME` | saves a full-page screenshot as `LABEL-NAME.png` |

`NAME` takes letters, digits, `.`, `-` and `_`. A call that would write over a
file already in the evidence, or through a link someone put there (also a link
that points at nothing), is refused with exit code 2 before the page opens: pick
another label or name.

Each call is a new page, so a recipe that clicks and then reads does both in one
call. Exit codes, first match wins: 3 means a step failed (`LABEL-failed.png`
shows the page); 4 means the page asked for something outside `127.0.0.1` and the
ask is listed in `LABEL.requests.txt`; 5 means the page logged an error
(`LABEL.console-errors.txt` has it); 0 means none of these.

The browser has no way off the machine: no name is looked up, and every address
but `127.0.0.1` goes to a proxy the driver runs itself, which answers nothing and
writes down what was asked.

| Attempt by the page | Blocked | Listed, exit 4 |
|---|---|---|
| a page, script, image, `fetch`, beacon or WebSocket, by address or by name | yes | yes, once each (`GET http://...` or `CONNECT host:port`) |
| the same after a redirect, also to another `127.x` address | yes | yes |
| WebRTC TURN over TCP | yes | yes |
| WebRTC STUN or TURN over UDP, WebTransport | yes | **no**: the browser stops these itself. WebTransport logs a page error (exit 5); UDP WebRTC leaves no trace |
| `preconnect` and `dns-prefetch` hints | yes | no |

So exit 0 with `none left 127.0.0.1` means: no page load, script call or socket
asked for another address. It does not rule out a UDP attempt that was blocked.

Stable handles in the console: the four tabs (`role=tab`), the buttons
**Check and start**, **Check now** and **Close console**, and the region
`Verified outcome` on the Results tab. Do not rely on the layout of the Plan tab.
The console's own agent commands are the second stable handle and need no browser:
`ajx console since <trial> --cursor 0`, `ajx console state <trial>` and
`ajx console wait <trial> --cursor N --timeout 60` print JSON with `headline`,
`changes[]` (the journal), `plan`, `process` and `runs[]`.

**A fake worker.** `$V fake-trial RUN NAME [pass|fail]` writes a trial folder whose
worker is a shell one-liner declared as `[adapters.fake]` and whose reporter is the
console demo's simulated one. `pass` writes the expected file; `fail` writes one
wrong value, so the success check fails. Use it wherever a recipe needs a real
`ajx run` or `ajx ci`.

## Evidence

Everything a proof needs ends up in `$RUN/evidence/`, which is git-ignored and
survives cleanup:

- `LABEL.meta`, `.out`, `.err` for every command;
- `LABEL-NAME.aria.txt` and `.png` for every page looked at, with `LABEL.steps.txt`,
  `LABEL.requests.txt` (what the page asked for off this machine, as the table
  above says; all of it is blocked) and `LABEL.console-errors.txt`;
- `tripwire.log`: every agent, `aws` or `docker` command a drive tried to start by
  name. A call by full path goes around the stand-ins and is not seen;
- `kept/`: files the app wrote. Copy them before cleanup:
  `$V keep "$RUN" demo/ajx-reports` (paths relative to `scratch/work`; a path kept
  before is refused, not replaced, and so is one that leaves `scratch/work` or
  `evidence/kept` through a link, or lands on a link).
- No record is written over an earlier one or through a link: `.meta`, `.out` and
  `.err` are made new for each call, and a label that is taken moves on to
  `LABEL-2`.

Evidence can hold local paths and the page key of a console that has since stopped.
Keep it out of commits, issues and pull requests; quote only what a reader needs.

What counts as proof:

- Use the path a user uses: the `ajx` command, the page, the buttons. Not a Go test,
  not an internal function, not a hand-edited state file.
- Record the action and the state after it: the command and its exit code, the click
  and the page that followed.
- Check the side effect in a second view: the file on disk, `ajx status`, or
  `ajx console since` after a click.
- A screenshot is only proof once you have opened it and looked.
- If the map lists several ways into a feature, prove the one your change touches,
  and say which ones you did not drive.

### What the safe paths really do

Watched on Linux with `strace -f -e trace=connect,bind` around each command, with
the helper's shims on `PATH`. Repeat the watch when you change how AJX starts
processes; do not trust the names.

| Path | Network | Processes it starts | Files it writes |
|---|---|---|---|
| `ajx example` | none | none | the folder you name |
| `ajx init --no-input`, `validate` | none | none | `trial.toml`, `task-prompt.md` |
| `ajx doctor --offline` | none | `<harness> --version` for each harness in the trial, `ps`, and a shell that prints its environment | none |
| `ajx run --dry-run` | none | none | **not write-free**: `matrix-plan.json` and a copy of the prompt in the output folder |
| `ajx run`, `ajx ci` on a fake trial | none | version probes (`docker`, `git`, `node`, `npm`, `python3`, `uv`, `uname`), the shell worker, the check, `ps` | the output folder; a workspace that is moved into it afterwards |
| `ajx console demo` | loopback only: one listening port on `127.0.0.1` (plus short-lived binds on loopback addresses while it picks the port); no outgoing connection | a background `ajx console serve`; `docker context inspect` and `docker image ls` while the page is open | `<trial>/.ajx-console/` |
| the demo run | none | a scripted `sh` worker. Its workspace is a fresh folder in the copy's own `.ajx-workspaces`, moved into the output folder when the run ends. **One folder is outside the run**: the worker's control folder `.ajx-worker-*`, which lands in `/tmp` because the helper's temporary folder has too long a path for a socket; it is removed when the run ends | the output folder and `.ajx-workspaces` |

Two things the names hide. Plain `ajx doctor`, `ajx run` and `ajx ci` call
`aws sts get-caller-identity` when the calling shell sets `CLAUDE_CODE_USE_BEDROCK`,
even for a fake worker; the helper's empty environment and `aws` stand-in are why
the table says "none". And a trial without a `[reporter]`
table reports with the first real agent CLI it finds, which is a paid model call:
every trial you run must say `[reporter] harness = "console-demo"`, as the demo and
`fake-trial` do.

`strace` follows the background console and waits for it, so trace a command that
leaves a console running only together with its `console stop`.

## Cleanup

```sh
$V cleanup "$RUN"
```

It signals only what this run started. The helper starts every process of a run
with `AJX_VERIFY_RUN=<run folder>` in its environment; a process was started by
the run when it carries that mark or descends from one that does. Cleanup sends
SIGINT to an `ajx run` or `ajx ci` of the run (AJX then stops its own worker and
cleans up) and waits for it, closes a page driver left open, stops each console
of the run by its own folder (`ajx console stop <dir>`), and sends SIGTERM to
anything else the run started and left behind. Only when none of them is alive
does it delete `scratch/`. It never kills by name and never trusts a process ID
read from a file. If something is still alive it lists the process IDs, deletes
nothing and exits 1.

A process the run did not start is never signalled. If one sits in the run's
scratch folder (your own shell after `cd`, say) or, on Linux, holds a file open
there, cleanup names it, stops and deletes nothing and exits 1: move it out and run cleanup
again. Cleanup works without a build. It refuses to run from inside the scratch
folder, and from a process that itself carries this run's mark.

Two limits. A process that drops its environment, outlives its parent and works
outside the run folder carries no mark and is not seen. And a demo run killed
halfway leaves its `/tmp/.ajx-worker-*` control folder, which cleanup does not
know; the next start of that trial from its console (**Resume** or **Run again**) removes it.

`evidence/` stays. After cleanup, check it:

```sh
ls "$RUN/evidence"
```

Run cleanup after a failed drive too, then start again with a new `$V new`. A
cleaned-up run cannot be driven again. Old run folders under `.ajx-local/verify/`
are yours to delete when their evidence is no longer needed.

## Helpers

All four are in `scripts/` and are executable: `verify-ajx` (the one you call),
`browser.py`, `run-procs.py` and `test-guards`.

| Command | Use |
|---|---|
| `$V tools` | install Playwright and Chromium for the browser steps |
| `$V build` | build `bin/ajx` from this checkout |
| `$V new [label]` | make a run folder and print its path |
| `$V doctor RUN` | the read-only health check above |
| `$V ajx RUN LABEL ARGS...` | run `ajx ARGS...` inside the run and record it |
| `$V fake-trial RUN NAME [pass\|fail]` | write a trial with a shell worker and the simulated reporter |
| `$V browser RUN LABEL TARGET [--timeout N] STEP...` | drive a page (`scripts/browser.py` is the driver; call it only through the helper) |
| `$V keep RUN PATH...` | copy files or folders from `scratch/work` into `evidence/kept/` |
| `$V cleanup RUN` | stop this run's processes, delete its scratch, keep its evidence |

`scripts/run-procs.py RUN` lists the live processes the run started, and
`scripts/run-procs.py --guests RUN` the ones it did not start that sit in its
scratch folder. Doctor and cleanup call it, and you can too when cleanup says
something is still alive.

`scripts/test-guards` checks every refusal named in this file: stop-all and
update in each spelling, each word form of a path that leaves the run, the page
driver's own options, links planted in the evidence, and the three cases in which
cleanup holds back. It starts no real `ajx` and no browser: the program behind the
helper is a stand-in the script writes, which records its words and does nothing.
The script first proves that the stand-in is what runs, then shows that no stop-all
spelling reaches it, and that each one does reach it in a scratch copy of the helper
with the guard taken out. It makes two run folders of its own and removes them, also
when it is interrupted. Run it after any change to a script here; it must end with
`all N checks hold`.

## Keeping this skill true

When a change adds, renames or removes a command, a flag, a page label or an exit
code that a recipe names, update the feature file in the same pull request and run
that recipe once. A new user-facing feature gets its own file in `features/` and a
line in the index.
