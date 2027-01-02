# Review, start and watch a trial in the AJX Console

`ajx console` serves a local web page for one trial. You can review the plan, set the common
parameters, check readiness, start, stop, watch the run and read the results there. Your agent
sees the same trial from chat. The console runs as the user who started it, on `127.0.0.1` only.

## Try it without an agent or a model

```sh
ajx console demo trials/console-demo
```

This copies a demo trial into `trials/console-demo` and opens it. The demo's worker is
simulated (`plugins/console_demo.py`): it prints a scripted session for a fictional
`orders-cli`, writes `out.csv`, and answers the reporting calls with canned text. Press
**Check and start**; a run takes about a minute. Set `AJX_DEMO_PACE=0.2` before opening the
console to make it faster.

To read a finished trial without pressing anything, add `--finished`:

```sh
ajx console demo trials/console-demo-finished --finished --no-open
ajx console since trials/console-demo-finished --cursor 0
```

The first command copies the demo, runs it to the end in a few seconds with no pauses, then
opens the console. `since` and `state` then show a finished attempt, and the report files are
under `trials/console-demo-finished/ajx-reports/orders-cli/console-demo/` (`index.html`, and
`runs/demo-r1/` with `report.html`, `asks.md` and `journey.md`). It is the same as `ajx run` on
the demo: there is no readiness check, no approval and no "worker started" line in the Activity
list. If the run does not finish cleanly, the command says so, exits non-zero and opens no
console; use a new folder. Agents can use it to learn what a finished trial looks like before a
real one.

## Open a trial

```sh
ajx console trials/my-cli                  # same as: ajx console open trials/my-cli/trial.toml
```

The command starts a background server, opens your browser and prints a link that carries a
private key. Run it again to reuse the server and print the link again. Use `--no-open` to print
the link only, or `--foreground` to keep the server in the terminal until Ctrl-C.
The server stops after 30 idle minutes, or with `ajx console stop trials/my-cli`.

The printed link works as long as this console runs, in any browser that reaches it (over an SSH
forward of the same port too). Whoever has it can do all that the page can do, so do not share it.
The browser that the command opens gets another link, because other users of the machine can read a
browser's command line: it holds a ticket that works once, for two minutes. A ticket that was used
or is too old shows **This link was used already, or is too old**. If the page never opened for you,
someone else may have used it: run `ajx console stop trials/my-cli`, then open the console again.
When a console gives no ticket (it is just ending), the command says `Not opened in the browser: ...`
and prints the link for you to open.

The page sends the key itself, in a header. Its cookie, which a browser also sends to other servers
on `127.0.0.1`, holds another value: that one opens reports, logs and the worker's files, and cannot
save, check, start or stop anything. A console key in such a file reads `(key hidden)` in the tab
that the link opens.

A console kept in the terminal is a console like any other. `ajx console list` shows it with its
folder and link, whatever folder the terminal stood in, and `ajx console stop` and
`ajx console stop --all` stop it. The 30 idle minutes end it too. When it stops, the terminal
prints `AJX Console stopped; runs keep going.` and the command exits with code 0. In the process
table it reads `ajx console serve <absolute trial file> --port N --foreground`.

One trial has one console. When one already serves the trial, `ajx console open` starts no second
server, with `--foreground` too: it prints the link again, says where the console runs
(`Already running in the background (pid N)` or `Already running in a terminal (pid N)`) and exits
with code 0. With `--foreground` it adds `Not started in this terminal: one trial has one console.
Stop that one first to serve here.` Two opens at the same moment, by a person and an agent say,
end with one console too, and both print its link.

**After an update** a console goes on with the ajx that started it. Its page follows the old rules, so its
**Retry task cleanup** can run a cleanup that the new ajx holds back to protect your data. The new ajx
never gives you that console's link. `ajx console open` starts its own console beside it, and ajx
never ends the old one by itself. One line on stderr names it, with its process and the command that ends only that one
(`kill <pid>`; runs keep going): after the update, at each command for that trial, and in the line of a cleanup that is held
back. `ajx console list` marks it with `started by an older ajx`, or `started by ajx <version>`. `ajx console stop <trial>` ends both. A
console that ajx 1.2.3 or older kept in the terminal (`--foreground`) is not in that list and not named by the update, only at each command for
its trial. A page that is already open cannot change: close it.

A console can lose its `.ajx-console/server.json` while it runs, for example to `git clean -fdx`. Its
link then cannot be printed again, so the next `ajx console open` stops that console and starts a new
one; runs keep going. When the old one cannot be stopped, no new one is started and the command
exits with code 2 and names the process. (Where `ps` cannot be read, `open` cannot see the old one
and starts a new one beside it.) A copy of a trial folder gets a console of its own.

A folder can hold more than one trial file, but one console at a time, and its page shows and starts
only the file it was opened for. While the console of `trial.toml` runs, `ajx console open
trials/my-cli/b.toml` starts none, names the process and the file it serves, and exits with code 2:
stop that one first.

Closing the page, the terminal or the chat never stops a run. Runs started from the page use the
environment of the process that opened the console, including its credential variables.

## What each tab does

| Tab | What you can do |
|---|---|
| Plan | Review the trial as a short list with one Start card, and change any part of it; the other settings are under **More settings** (see [The Plan editor](#the-plan-editor)). The **Best result** checklist reviews the setup. Edit `trial.toml` directly under More settings, in **Advanced: details and trial.toml**; an edit is saved only if AJX can load it. Check readiness, then start, resume, finish a report, or run again. |
| Live | Watch every attempt on a map of the trial, with a pulse on what each one is doing now (see [The Live tab](#the-live-tab)). Each attempt shows its stages, model, the worker's latest events and any error it stopped with, the files in its workspace, verification, cleanup and reporting, plus AJX's own output. Stop or restart a run, or retry cleanup when it was not confirmed. |
| Results | Read each attempt's verified outcome first, then its journey as a timeline of labeled steps, then the asks, helpful behavior and gates (see [The Results tab](#the-results-tab)). With more than one attempt, a table compares them one row per attempt. Open the report, the journey and `asks.md`. Export a run for a team, or rebuild the reports without model calls. |
| Activity | See everything you, your agent, the console and the runner did, as one story. Send a message to your agent and see whether it answered. |

Each button runs an existing command, and the page shows it: `ajx validate`, `ajx doctor`,
`ajx run`, `ajx run --runs ATTEMPT --stages S` (one attempt only), `ajx report --no-synthesis` and `ajx export`. The page
adds no other way to execute a task.

Live worker events need an adapter that reports progress. Claude Code and the demo do. Other
agents show stages only until the report lists every event.

## The Plan editor

The Plan tab opens on one short path:

- **A short list:** what is tested, the task, how success is checked, who runs it, and the time
  and cost limit, each with its current value. Each row but the first opens its editor.
- **The Start card:** the readiness result, the Start button, and what to know before you start:
  where the worker runs, that it runs commands without asking first, what can cost money, and how
  to stop a run. The demo says that its worker is simulated and costs nothing.
- **More settings**, folded: the reporter, the task account, what the worker is given and what
  comes back, the output folder, where the worker runs, and the trial file. Each row shows its
  current value.
- **Where the worker runs** (under More settings): one box for each environment. A fresh folder
  or a fresh profile on your machine is marked **Not a sandbox**: the worker runs as you. A
  container box reads **Runs in a container**. It sees only its own folders, but it still has the
  network and the credentials you give it. Inside each box is one card for each worker. Drag a
  card to another environment, or use **Runs in** in its editor.

Click a row or a box to edit it. The page updates as you type. Press Esc or **Close** to close
the editor. Rarely used fields are folded inside an editor.
A command can have several lines, as in `trial.toml`; pasted lines stay lines. What you type in
an **Add** box is part of the draft before you press **Add** or Enter (Shift+Enter starts a new
line): **Save** takes it in, and Start waits for it.
A console link with `&open=task` added after its key (or `checks`, `run`, `reporter`, `account`,
`advanced`, `worker-<name>`, `env-<name>`) opens that editor when the page loads; `advanced` is
the output folder, and the environment on your machine is `env-@local`.

- **Best result** lists ten checks for a trustworthy setup, such as a success check of the actual
  outcome, a neutral prompt, a clean baseline worker, enough attempts to see variance, a strong
  reporter, comparisons that change one thing, and preflight and cleanup for a task account. Each
  item that needs attention is listed first with **Show me**, and many have a one-click **Fix**;
  the items in order are folded. A worker on your machine whose agent cannot start clean
  (`clean=False` in `ajx plugins`, or an `[adapters.*]` entry without `clean_args` or `clean_env`)
  keeps the clean-baseline item open and, when the agent is installed, is tagged **your setup**:
  a fresh profile, a container or an agent profile gives it a fresh home. This is advice
  about setup quality, not a guarantee of a good result. Only real errors block saving.
- **Recipes** change several settings at once: a first-time-user baseline, a comparison of two
  models, with versus without a skill, and a cloud task run safely. Open one to see each change
  before you press **Apply recipe**. The rows and boxes it touches are outlined; open More
  settings to see the ones there.
- **Unsaved changes** collect in a bar at the bottom, which shows only while there is something
  to save, undo or reload. Use **Save**, **Discard** or **Undo**.
  **What this writes** shows the exact `trial.toml` and prompt diff, or the whole file. Start and
  Run again wait until you save or discard, so what you approve is what is saved.
  The editor is read only for the moment a save takes.
- A new sign-in for a container or fresh profile, such as Bedrock keys or a Kiro API key, adds an
  `[auth.*]` table. It holds only `${VAR}` references, which are read from the terminal that
  started the console. No secret is written.
- If your agent or an editor changes something the editor shows while you have unsaved edits, the
  bar says so. **Reload** asks first, then shows the new version and drops your edits. A change the editor does
  not show, such as a new comment, keeps your edits.
- Saving rewrites only what you changed. Other keys, checks, commands, workers, sections and their
  comments stay as written.
- Under More settings, **Edit trial.toml directly** has its own **Save trial.toml**. When AJX refuses the text, or the
  file changed on disk while you typed, your text stays in the box and the page says why. **Show the saved
  trial.toml** shows the file; then keep yours or take that one.
- The browser asks before you leave or reload a page that has unsaved text.
  Settings the editor does not show, such as directory mounts, are kept as written. Change those
  in `trial.toml` or ask your agent.

## The Live tab

The Live tab draws a map of the trial: your side, and the environment and worker boxes of the
Plan tab. With one attempt, its card comes first and the map follows. Each worker card lists its
attempts with a bar of their stages, and a pulse marks the stage running now. The boxes on your side
light up while an attempt is being prepared, checked or reported, and each environment box says how
its cleanup went. Select an attempt to jump to its card. A stage that was still running when AJX
stopped unexpectedly reads **AJX is not running** instead of pulsing.

Each attempt's card shows everything it produced so far:

- **Worker feed:** the worker's latest events. The report lists every event.
- **Files in its workspace:** names, sizes and times, including the starting files. **New or
  changed** means modified after the worker started. Select a name to read it on the page as plain
  text, or open it in a new tab. A file that is not text downloads. Nothing is run. The list shows
  up to 200 files. A long file shows its beginning, and the console serves up to 2 MB of any file.
- **Verification:** each success check with its result and details. Checks run on your machine after
  the worker stops, unless a check is marked to run inside the environment.
- **Cleanup:** task cleanup, then the environment. A fresh folder moves into the run's evidence, a
  fresh profile is released, and a container is removed. Anything AJX could not confirm reads
  **not confirmed**, with a button to retry.
- **Reporting:** the transcript, the journey (the worker's own account, or a labeled reconstruction
  and why), the asks, and links to the report. The reporter runs on your machine after the worker
  stops. If the analysis failed, **Re-run the analysis** asks before it calls the reporter model.

When a run ends with a new report, the page opens Results. After a Stop it stays on Live, so you can
check the cleanup.

## The Results tab

Each attempt's card starts with its **verified outcome**: whether the success checks passed, each
check by name, and where they ran. A check that hit credential errors, or a worker that could not
start, stopped with an error or reached the time limit, means the checks do not show what the worker achieved: the attempt reads **Not verified**
with the reason, whatever the checks returned. What the worker said when it stopped is shown below
as its own claim; the checks are what AJX verified.

- **Journey:** the numbered steps of the journey's chronological account, in order. A step with a
  label shows its icon (Roadblock, Misdirection, Blind Spot and the rest; hover one for its
  meaning), and above the steps a count for each label. Each event id, such as `E-003`, opens the
  journey page at that event. The page shows up to 30 steps and says how many there are in all;
  the counts cover every step.
- **Who wrote it:** the worker's own account, given when AJX resumed it after the task, or a
  **labeled reconstruction** that the reporter wrote from the recorded evidence. A reconstruction
  is never shown as the worker's recollection, and the card says why there is one: the model's
  safeguards stopped the worker's own account, the worker's reply did not contain the requested
  `# Journey` account, the worker's reply was empty or too short, or the worker could not be
  resumed. Its labels are the reporter's.
- **Asks, what helped and gates:** as in the report, each linked to its evidence. Asks are the
  reporter model's judgments of one attempt, not a score. An attempt with no asks did not
  necessarily go smoothly; check its verification and journey.

With two or more attempts, **Compare the attempts** lists one row per attempt, grouped by worker
and model: the verified outcome, who wrote the journey, the count of each label, and the number of
asks. A label cell stays empty when no steps could be read from that attempt's journey. Select an
attempt to jump to its card. The matrix overview (`index.html`) compares them in the report.

## Approval

Pressing Start approves one exact plan: the bytes of `trial.toml`, the task prompt, the starting
files and the trial's own `plugins/`. The page shows the plan ID. Before launching, the console
runs `ajx validate` and `ajx doctor`, and it starts only if both pass. When both already passed for this
exact plan, only `ajx validate` runs again: your own stack or a git hooks path can have come up since. If its
warnings are the same as before, `ajx doctor` is not repeated. Any later change to those files voids the approval.

The starting files are the files a run copies into a workspace, the content behind a link included. When
the trial lives inside its own fixture, the reports, workspaces and console state AJX writes there are
not copied, so they are not part of the plan and do not count toward its limit of 2000 files or 64 MB
(see "What the fixture copy leaves out" in the skill). Folders named `__pycache__` never count.

- A plan that changed after the page showed it is held, so a change your agent made meanwhile
  cannot be approved unseen. The Start card then says what changed: the task text, the settings, the
  starting files or the plugins, with the changed lines. Start and Run again wait until you press
  **I have seen the changes**; the next press on Start approves the new plan. A change you saved on
  this page, and a plan you approved in chat, need no second look. A reload in the same browser tab
  keeps the notice.
- The launched `ajx run --expect-plan <id>` refuses to start if the files changed between approval
  and launch.
- A plan over that limit has no ID that would show a change: `complete` is `false`, and Start, Restart,
  Run again and `--expect-plan` refuse it. Review the files yourself and start it with `ajx run`.
- Scripts that your checks call from elsewhere are not part of the plan.

## Output folders, running again and stopping

- **What a yes starts.** The Start card, the Run again and the Restart box name the agents they
  start, attempt by attempt, and the most model calls that follow. An attempt is one worker run; its
  report takes up to three more calls (the worker's own account, a reconstruction when there is none,
  and the asks). With two or more attempts, one more call compares them. A budget covers the worker's
  own run only, and only for an agent that enforces it: the calls for the reports are not under it.
  When the attempts moved on between the words and your press, nothing starts and nothing is stopped:
  the page shows the new numbers and you press again.
- **Resume and finish a report.** Start resumes an output folder with unfinished work. Its label
  says what it does: **Resume: N attempt(s) left**, or **Finish the report for r1** when the
  worker already stopped. It never runs a finished or stopped attempt again.
- **Run again.** Once attempts exist, **Run again here** adds one new attempt for each worker in the
  same folder with the same settings, so the results compare directly. It starts only those: attempts
  that were left before stay left, and **Resume** starts them. The new attempt takes the first number above
  your plan that is free for every worker, also one whose attempt you deleted or that never began. When
  only some workers have that number free, a higher one is used, and the plan then holds the numbers in between
  too: the page and the command say before your yes what the next Resume, `ajx run` or `ajx ci` starts for that. **Run again in a fresh folder** points
  `trial.output_dir` at a new, empty folder and starts the attempts you planned; the ones Run again
  added to the old folder are not repeated. Both check readiness first. When the check fails or needs
  your acceptance, nothing starts and `trial.toml` is not touched: it is changed only when the run starts.
- **Settings are locked once attempts exist.** The task prompt, models, time limit, budget and
  reporter stay as the attempts used them, and `ajx run` refuses a changed configuration for an
  output folder with attempts. You can still change the number of attempts and the output folder,
  and add workers to the existing environments. To change anything else, switch to a fresh output
  folder first. While a run or command is in progress, the Plan tab is read only.
- **Stop.** Stop sends SIGINT to `ajx run`, and wakes it first when it is paused (Ctrl-Z in its terminal; the page
  says so, and that the worker's time limit does not hold meanwhile). AJX stops the worker, runs task cleanup, releases the
  environment and archives the evidence. When the worker already finished, the button reads **Stop
  reporting**: stopping then leaves the report for **Finish the report**. A second Stop is refused
  while cleanup runs. `ajx run` treats SIGTERM and SIGHUP the same way. With `parallel` above 1,
  Stop ends every running attempt at once, and attempts that wait for their turn do not start;
  **Resume** runs them later. A `[[teardown]]` command that already runs when you press Stop can
  be cut short. The page then says that the cleanup is not confirmed and, unless its container is
  already removed, offers to run it again. Success checks that a stop cuts are not run again, and
  an attempt stopped once its `[[setup]]` began never runs its worker. One stopped before that, in a
  `[[preflight]]`, is prepared again by **Resume**. When the ajx of a run was killed, its worker
  can go on with no time limit: the Live tab says so and offers **Stop it and clean up**, which ends the
  worker, runs task cleanup and archives the evidence, with no model call. While another run goes on beside such
  a worker, Stop ends only that run: the question names the worker, and the button comes when the run has ended.
  A run of an older ajx (1.2.3 and before) has no proof of its folder, and a copy of a folder (`cp -r`) holds the same
  records. The Live tab then says that the run may belong to another folder and which trial file its records name. Stop,
  Restart and the cleanup buttons ask once more before they end it.
- **Restart.** While a run is in progress, **Restart** stops it the same way, waits for the
  cleanup, then runs again here or in a fresh folder. Until the new attempt begins, **Do not start a new
  attempt** on the Live tab takes the restart back: the old run still ends and cleans up, and nothing new
  starts. Stop from another page does the same. After that the page says that it is too late; **Stop** ends the new run. **Restart here** starts the new attempt and
  the attempts that have no worker yet, one that is still in its `[[preflight]]` among them. It also finishes the report of
  each stopped attempt whose worker had started, which calls the worker's model and the reporter's
  again. Like Stop, Restart can cut short a cleanup that already runs, and the new attempt then
  starts without it. Restart names the plan the Plan tab last showed you, or the plan you last
  approved when that is still the plan on disk. When the plan changed since (your agent or an
  editor changed the trial file, the task or the starting files), Restart is refused before
  anything is stopped: look at the Plan tab, confirm the changes there, then restart. When the plan changes while the old run
  cleans up, the new attempt does not start and the Live tab says why. When the setup check has
  warnings to accept, the Restart box has its own box to tick first; while a run is on, the Plan
  tab shows those warnings as a note with nothing to tick.
- **A cleanup that is left in an earlier folder.** A restart or a new run in a fresh folder starts also when the
  cleanup in the old folder failed or was cut. Every tab then shows a red box above the tabs: which attempts, in which folder, why,
  and the commands that clean that folder up. It stays, also after a reload, in a new console and when the trial's folder was moved (the command then asks you to move it back first), until the
  cleanup is confirmed or that folder is gone. The log of the old run says so at its end, because the commands
  it printed before act on the folder that the trial file names now. A folder that you changed by hand in `trial.toml` is
  not watched like this: `ajx status <old folder>` tells about it.
- **A trial file that breaks during a run.** The run goes on with the settings it started with.
  The page, `console state` and `console since` still show it, and Stop on the page still ends it,
  when `trial.toml` has an error, names another output folder, or was renamed or deleted. The Live
  tab says so. When the whole folder of the trial was renamed or deleted (also by `git switch` or `git clean`), a page that is
  open still says that the run is at work, and Stop still ends it; it cannot show how far the run is. A run of the same trial file is found in any output folder, also when `output_dir` was edited or the
  reports were deleted, and nothing is started from the console beside it. The page of the Python CLI
  says "Console not responding" then, and the run goes on. `console open` and `console stop` need the file: with it gone, use a page that is already open, or
  Ctrl-C in the run's own terminal. A run that an ajx up to 1.2.3 began,
  with its output folder outside `ajx-reports/`, is found only when a console has seen the trial before.
- **A worker that could not start.** When the worker exits with an error within two minutes
  without a single tool call, for example because the agent rejected the model name, the page,
  the journal and `since` say so and quote the error. Fix the cause, then use Run again.

## Accounts and readiness warnings

When the task acts in a cloud or SaaS account (it declares `identity_cmd` or `[[preflight]]`),
warnings from `ajx doctor` must be accepted before starting: tick **I accept these warnings for
this run**, and the approval records them. Where the page has plain words for a warning it shows
them first, with the check's exact words folded under them. If doctor says a startup file such as `~/.zshenv`
sets the AWS profile for the worker's tool shell, set `shell_startup = "skip"` in `[trial]`,
then rerun doctor and review the effective identity and remaining warnings.
Skipping shell startup does not disable harness settings or establish a
filesystem boundary; see [configuration inheritance](briefing.md#configuration-inheritance).

The same box comes on any trial when the check finds that an attempt can change something of yours outside its
workspace: your own local database, a Docker volume with a fixed name, a hook or a program of your own project. The first press on
Start, Resume, Run again or Restart then starts no attempt. The page shows the line and how to avoid it, and starts
when you accept it. AJX asks once for a plan. It asks again when the plan changes or when such a line is new: each
start looks again, also when the last check found nothing.
`ajx run` in a terminal prints these lines and does not ask.

When doctor could not check everything (`NOT CHECKED` lines, for example a sign-in that only
a container can answer), the page does not say Ready: it lists what is open, first, and a start
waits for the same tick, also for a task without an account.
In `ajx console since`, `readiness.unchecked` is then `true`. When doctor says READY and names what it could
not prove (a sign-in that only the provider can confirm), the page says so beside Ready, and `readiness.note` holds it.

## Stop the console

**Close console** in the page header stops the server for that trial; runs keep going. A readiness
check that this console runs ends with it, and so do doctor and your `[[preflight]]` commands (`TERM`,
then `KILL` for doctor after 3 seconds). After `kill -9` of a console its check goes on by itself: the
next console shows it as `checking`, and starts no second one before it has ended. A start that
is still being checked, or waits for a Restart, is not a run yet: closing drops it. The page asks before it does, and
afterwards the page, the Activity list and `ajx console since` say that a start was dropped, also
when the console was stopped from a terminal or killed. From a terminal:

```sh
ajx console list                 # every console server running for you, with its link
ajx console stop trials/my-cli   # one trial's console
ajx console stop --all           # every console (same as: ajx console stop all)
```

`ajx console stop <trial>` looks for the trial's consoles in `.ajx-console/server.json` and in the
process table, by the trial's folder, and looks again after the wait. So `console stopped; runs keep
going` and `no console was running for this trial` (both exit code 0) mean that none is left, also
after `git clean -fdx` removed `.ajx-console`. Given a folder (one with a
`trial.toml`) it stops the console of any trial file in it. Given a trial file it leaves the console of another file in the folder alone and says so. A console it could
not stop makes the exit code 2, and the message names the process:

- `console: not stopped: process <pid> is a console of this trial and still runs after the
  signal. ...` The wait is 5 seconds. (A console suspended with Ctrl-Z is woken, so that it can end.)
- `... process <pid> is a console of this trial, and the signal was refused ...`
- `... process <pid> names this trial as a console does, but could not be proven to be one, so it got
  no signal ...`: a console started by a program under another name or with a space in its path, or a
  program (not a shell) that shows a console's command line. Look at the process, and end it yourself if it is one.
- `console: the process table could not be read (...), so it is not known which consoles run`. On Linux
  `/proc` stands in for a missing `ps`, so this needs a system without both. `ajx console list` and
  `--all` say the same and exit with code 2.

The process that `server.json` names gets a signal only after proving it is the console of that trial's
folder. (One found in the process table must pass the test of `ajx console list` below.) The process
table must show it as an `ajx console` process. Then either the server on the recorded port answers with this folder's session key, as that process, serving a trial in this
folder; or, failing that, its command line is `ajx console serve` with an absolute trial path in
this folder. A console that answers but serves a trial elsewhere is this folder's only when
that trial is gone and no folder it names still has a `server.json` for it (the folder was moved,
not copied). Otherwise
no signal is sent and the command exits with code 2:

- The process table does not show the process as a console (usually a left-over
  `.ajx-console/server.json` whose process id now belongs to something else): `console: ... named process <pid>, which is not this trial's console.
  No signal was sent and the stale file was removed. ...`
- The process is a console, but not provably this folder's (another folder's, or one that does
  not answer and was started by hand with a relative path, was started in the foreground by an
  ajx older than this rule, or was moved), or neither
  `ps` nor `/proc` says anything about it: `console: ... names process
  <pid>, which could not be proven to be this trial's console ... No signal was sent and the file
  was kept. ...` Find it with `ajx console list`.

`--all` stops every console server running for you on this machine, in any folder, other sessions'
too. So it must be written in full: a shortened spelling such as `--al` is a usage error (exit
code 2) and stops nothing. Before it stops anything, the command prints each console it will stop
and marks those outside the current folder:

```text
stopping 2 console(s):
  pid   41200  ~/work/trials/my-cli
  pid   41377  ~/other/trials/their-cli  (outside the current folder)
stopped 2 console(s); runs keep going
```

`ajx console stop --all --json` prints the same list as one document, before it stops anything:
`consoles[]` (`pid`, `trial`, `folder`, `other_folder`) and `count`. That document is the only
output on stdout: no `stopped N console(s)` line follows it.

`ajx console list` and `--all` take a process for a console only when it is yours and either its
command line is a console's word for word (a program named `ajx` or `ajx-python`, alone or as the
script file of a Python, or the very program that asks; then `console serve`), or the folder it names has a `server.json`
for it and it passes the proof above. A console kept in a terminal (`--foreground`) has such a command line too. A console
started in the foreground by an older ajx reads `ajx console open ...` there and is not listed:
stop it with Ctrl-C or `ajx console stop <trial>`, which finds it only while its
`server.json` is there. A shell wrapper, an editor or a search whose
command line only shows those words is never
listed or signalled, and neither is another user's console. `--all` looks each console up again
just before its signal. One that has ended by then is counted on a line of its own
(`1 console(s) had already ended`). One that could not be stopped does not keep the rest from being
stopped: the count on the `stopped` line leaves it out, stderr names it
(`console stop: pid <pid> (<folder>) was not stopped: the signal was refused`,
`... it was still running after the signal`, or
`... the process table could not be read, so no signal was sent`), and the exit code is 1, with `--json` too.

## For the coordinating agent

The console is the default way to hand a trial to a user who is present. Open it after the
trial validates. Draft the task prompt, the success check and any fixture as usual; the page
does not write task text. Skip it only for unattended runs or when the user asks to stay in chat.

```sh
ajx console <trial-dir> --no-open      # prints the link; the server keeps running
```

Tell the user what needs their decision, and that you cannot see the page live. Then:

- **Catch up before every reply.** Run `ajx console since <trial> --cursor N`, passing the
  `cursor` from your previous call, or 0 the first time. Summarize `headline` and `changes` in a
  sentence or two; never paste the JSON. Answer each item in `messages_for_agent`, and when the
  user is in the browser, post a short answer with `ajx console note <trial> "..." --reply-to <n>`.
- **Never approve, start, stop, restart or run again for the user.** If they approve in chat, run
  `ajx console start <trial> --plan <id> --quote "<their words>"`. Use the plan ID from `since`;
  its first 7 or more characters are enough. The command checks readiness, records the quote and
  launches. It refuses a plan that changed after the user saw it, and a quote without words
  (`--quote ""`): exit code 2, nothing started.
- **Name the number of agents before you ask.** `since` lists the attempts that `console start` starts
  a worker for in `output.to_start`, and those of `console again` in `output.run_again`. When its `later`
  is not empty, tell the user that too: it says what a later run starts because of `--same-folder`. Each is paid
  work, and so are the up to three model calls for each report. `output.start_calls` counts every model
  call that `console start` can make now, `text` in words, also when no agent starts and only a report
  is finished, after a stop or after AJX was killed. Name that number too.
- **Run a finished trial again when asked.** Use `ajx console again <trial> --same-folder` for one
  new comparable attempt for each worker, or `--fresh-folder` after changed settings, with `--plan`
  and `--quote`. The command prints what it starts. Attempts that were left before stay left:
  `ajx console start` runs those. When it is refused, the trial file is as it was; give the same
  command again after the cure. Never edit `repetitions` or `output_dir` by hand for this.
- **Readiness warnings.** When `since` lists `readiness.warnings` with
  `warnings_need_acceptance`, show them to the user. Pass `--accept-warnings` only when they
  accepted them in their own words. It covers what the last check of this plan listed: when `start` or `again`
  finds a new line about the user's own things, it starts nothing and prints the line. Show it, then give the
  same command again.
- **Watch only when asked.** Loop `ajx console wait <trial> --cursor N --timeout 90`, passing back
  the `cursor` each call returns. It returns when the journal gains an entry (`woke: journal`) or
  at the timeout (`woke: timeout`). Entries include the user's actions and run milestones from
  actor `runner`, such as "the worker finished", "verification succeeded" and "report ready".
  Tell the user the chat is paused while you wait, and keep the timeout under your tool-call
  limit.
- **Respect what changed in the browser.** If the plan's approval is `stale` or the user edited
  the trial, re-read the files before you change anything. Follow `do_not`.
- **Deliver results as usual.** A run started in the console needs no `ajx run` from you. When
  `since` shows it finished, explain the outcome as in step 4 of the skill. Link the page's
  Results tab (`console.results_url`) and the report files (`runs[].files`).

`since` returns:

| Field | Meaning |
|---|---|
| `cursor`, `since` | Journal position now and at your previous call |
| `headline` | One line about the trial's current state |
| `changes` | Journal entries after your cursor: `actor` (user, agent, console, runner), `kind`, readable `text` |
| `messages_for_agent` | The user's messages you have not answered with a `--reply-to` note |
| `plan` | The plan ID (`sha`) and its approval: `none`, `valid` or `stale`, `via` console or chat. `ready_to_start` says whether the trial is ready to start; when it is `false`, `not_ready` lists why (the setup is not checked for this plan, the last check failed or warned, there is no success check, the trial file has an error, a run is in progress or its runner died, the output folder's lock is another machine's or cannot be used, the output folder blocks a start, the plan is too large to fingerprint). At most ten warnings or problems are quoted, each clipped. Tell the user these reasons; do not call the trial ready. Not every reason stops a start: the user can still start when the only reasons are a setup that is not checked or failed its last check (a start checks it again first), warnings, or no success check. `complete` only says that the plan can be fingerprinted for approval: it does not mean ready. `runs_as_you` names the trial's commands that can reach the user's own database, server or account (empty: none): show it before they start |
| `readiness` | The last check's status, whether it covers the current plan, and its problems |
| `process`, `runs`, `output` | What is running; each attempt's stage, model, `exit_code`, `stop_reason`, `error` and `could_not_start`, verification, cleanup, asks and report `files`; the output folder, its `pending_reports` and `unstarted` attempts, the attempts a start runs a worker for (`to_start`), the model calls it makes at most (`start_calls`: `workers`, `reports`, `compares` and `text`; `null` when a start is refused), those `console again` would start (`run_again`: `same_folder`, `fresh_folder`, and `later`, in words: what a later run starts because of `same_folder`, or `""`), and a model call that a killed ajx left at work and that blocks no start (`left_call`, with the command that ends it; else `null`); `unsure`: what changed or can have changed since the attempts were made, in words |
| `own_files` | What the user has to hear first: files in their own folder that an attempt changed or removed and that are not as before, also from an earlier output folder; and attempts whose reports are gone, and files that the user changed while ajx worked and that ajx put back, so that a secret that they took out can be there again, in the words of `ajx status`, with the command to type. Empty when all is back |
| `left_cleanups` | Earlier output folders that a restart or a fresh folder left with a cleanup that is not confirmed: `dir`, and for each attempt its `id`, `why`, the step that comes `first` (or `""`) and the `command` that goes on with it. Tell the user; empty when there is none |
| `console` | Whether the server is running, and its `url` and `results_url` |
| `do_not` | Actions to avoid in the current state |

## Files

The console keeps its state in `<trial-dir>/.ajx-console/`:

- `actions.jsonl`: the journal
- `readiness.json`: the last readiness check
- `agent.json`: the agent's last check-in
- `server.json`: the port and the page key, mode 0600; `foreground: true` when the console holds a terminal
- `logs/`: output of the commands the console started

None of this is given to the worker: the fixture copy leaves every folder named `.ajx-console`
out, also when the trial folder is inside the fixture. Keep the folder out of mount directories, and
out of version control: AJX puts a `.gitignore` into it for that.

## Limits

- One console per trial directory, on the local machine. For a remote developer machine, forward
  the port over SSH.
- The Plan editor covers what a test runner usually sets. Everything else needs the `trial.toml`
  editor or your agent.
- A container needs an image already on this machine, pinned by digest. It also needs a sign-in
  that works with a fresh home folder: an API key or cloud keys from your terminal, not a desktop
  login. See [environments.md](environments.md).
- The console assumes the person and the agent using it are the same user who started it.
  It refuses other hosts and requests without the page key, and it serves reports as sandboxed
  pages. It does not defend against other processes running as that user.
