# Console demo

`ajx console` serves a local web page for one trial, where a person reviews the
plan, starts it, watches it and reads the results, while their agent follows the
same trial from the terminal. `ajx console demo` opens that page on a simulated
trial, so the whole path can be driven with no agent or model.

## Sub-features

- `console-open` copies the demo, starts a background server on `127.0.0.1` and prints a link with a page key.
- `console-start` checks readiness and starts the run when the person presses **Check and start**.
- `console-live` shows the attempt while it runs on the Live tab.
- `console-results` shows the verified outcome, the journey and the asks on the Results tab.
- `console-activity` lists what the person, the console and the runner did.
- `console-agent-view` gives the agent the same story as JSON (`since`, `state`, `wait`).
- `console-chat-start` starts the run after an approval given in chat (`console start --plan --quote`).
- `console-finished` makes a finished demo in one command (`--finished`).
- `console-stop` stops one trial's server and nothing else.

## How to get to it (user POV)

- Run `ajx console demo <dir>`; the browser opens (the recipes add `--no-open` and open the link themselves).
- Run `ajx console <trial-dir>` for an existing trial; running it again prints the same link.
- Press **Check and start** on the page, or approve in chat so the agent runs `ajx console start <dir> --plan <id> --quote "<words>"`.
- Run `ajx console demo <dir> --finished --no-open` for a trial that is already finished.
- Run `ajx console since|state|wait <dir>` as the agent.
- Press **Close console** on the page or run `ajx console stop <dir>`.

## Driving it with verify-ajx

Preconditions:

- The baseline in [the index](./README.md) holds and `$V doctor "$RUN"` ends with `DOCTOR OK`.
- Browser tools are installed.
- `scratch/work` holds no folder named `demo`, `chat` or `done`.

- **Open.** Start the demo console. Run `$V ajx "$RUN" open console demo demo --no-open`. Exit code `0`; stdout has `Its worker is simulated`, an `AJX Console: http://127.0.0.1:` link and `Started in the background (pid N)`.
- **Doctor.** Confirm the server is ours. Run `$V doctor "$RUN"`. It lists `console:  demo up, pid N owns 127.0.0.1:PORT and answers`.
- **Agent view before.** Read the state as the agent. Run `$V ajx "$RUN" since-before console since demo --cursor 0`. The JSON has `"headline": "Not started. The user reviews and starts the trial in the console."`, `plan.approval.state` `none` and an empty `runs`.
- **Plan tab.** Look at the page a person lands on. Run `$V browser "$RUN" plan demo 'wait=Check and start' snap=plan shot=plan`. The snapshot has the tabs `Plan`, `Live`, `Results` and `Activity`, a region `Start` with the buttons `Check now` and `Check and start`, and the button `Close console`.
- **Start from the page.** Press the button and watch it finish. Run `$V browser "$RUN" start demo 'click=button:Check and start' tab=Live 'wait=Run in progress' shot=live tab=Results 'wait=Verified: the success check passed' 'wait=report ready' snap=results shot=results tab=Activity snap=activity`. Exit code `0`. `start-results.aria.txt` has a region `Verified outcome` with `Passed: out.csv has the three orders, in order, with every value`, a region `Journey`, and links `Report`, `Journey` and `asks.md`. `start-activity.aria.txt` tells the story from `Opened the console` to `report ready`.
- **Agent view after.** Confirm the same in a second view. Run `$V ajx "$RUN" since-after console since demo --cursor 0`. The `headline` is `1 of 1 attempts finished; demo-r1: succeeded, 3 asks.`; `changes[]` holds, in order, `start_requested`, `checked` (`Readiness: ready`), `approved` (`Approved plan ... in the console`), `job_started` and `job_finished`; `runs[0].verified` is `succeeded`.
- **Files.** Check what the run wrote. Run `ls "$RUN/scratch/work/demo/ajx-reports/orders-cli/console-demo/runs/demo-r1" | head -40`. The folder holds `report.html`, `pretty-journey.html`, `asks.md`, `journey.md` and `verify.json`.
- **Chat approval.** Start a second demo without the page. Run `$V ajx "$RUN" chat-open console demo chat --no-open`, then `$V ajx "$RUN" chat-since console since chat --cursor 0` and copy `plan.sha`. Run `$V ajx "$RUN" chat-start console start chat --plan <sha> --quote "yes, start the demo"`. Exit code `0`; stdout says `started ajx run ... --expect-plan`.
- **Wait as the agent.** Follow the run. Run `$V ajx "$RUN" chat-wait console wait chat --cursor 0 --timeout 60`, then again with the `cursor` each answer returns, until `changes[]` holds `job_finished`. The `approved` entry reads `Approved plan ... in chat: “yes, start the demo”`.
- **Finished in one command.** Run `$V ajx "$RUN" done-open console demo done --finished --no-open`. Exit code `0`; stdout has `Ran it to the end without pauses.` Run `$V browser "$RUN" done done tab=Results 'wait=report ready' snap=results`. The Results tab shows the same verified outcome.
- **Stop one console.** Run `$V ajx "$RUN" stop console stop done`. stdout is `console stopped; runs keep going`. Run `$V doctor "$RUN"`; `done` reads `stopped`, while `demo` and `chat` are still `up`.
- **Proof.** Open `plan-plan.png`, `start-live.png` and `start-results.png` and look. Run `cat "$RUN"/evidence/*.requests.txt` (every file says `none left 127.0.0.1`), `$V keep "$RUN" demo/ajx-reports demo/.ajx-console/actions.jsonl`, then `$V cleanup "$RUN"`.

## Gotchas

- The name of the Results tab grows once a report exists (`Results1 report(s) ready`). `tab=Results` matches the start of the name; an exact match would hang.
- The words `Verified outcome` are on the Results tab before the run ends, and `Verified: the success check passed` appears while the report is still being written. The run is over when the attempt's card says `report ready`, or when `since` lists `job_finished`.
- The console page keeps polling its server, so it never becomes "network idle". Wait for a text or a role instead.
- `ajx console list` sees every console of this user on the machine, whatever its home folder, and `ajx console stop --all` stops them all, other people's too. Stop a console only by its own trial folder (`ajx console stop <dir>`), and only one this run started. `ajx` now refuses a shortened `--all` (exit code 2) and prints each console before it stops any, but an older `ajx` build takes `--al` and `--a` for `--all`. So a guard must look at what the command does (console, stop, anything that can mean all), not at one spelling. The helper refuses all of them, short ones too; never test that with a real `ajx`.
- `ajx console demo` on a folder that is not empty exits `2`. Use a new folder name per drive, never `--force`.
- The demo runs at one fifth of its usual pauses under the helper (`AJX_DEMO_PACE=0.2`, about 15 seconds). Set `AJX_DEMO_PACE=1` before `$V ajx` to see the real pace.
- While the page is open, the console asks `docker` for its images to fill the container choices. Under the helper these calls land in `tripwire.log`; they are expected and are not agent launches.
- The Plan tab fills in a moment after the tabs appear. Wait for one of its buttons before a snapshot, or the snapshot shows an empty page.
- The demo's workspace is a fresh folder in `/tmp`, because the run folder lies in this repository (elsewhere `ajx console demo` writes the copy's own `.ajx-workspaces` into its `workspace_root`). The run moves it into its output folder when it ends; a run killed halfway leaves it there, and a `/tmp/.ajx-worker-*` control folder, until the next start of that trial. **Resume** removes both; **Run again in a fresh folder** removes the control folder.
- **Close console** on the page asks for a confirmation in a browser dialog. The helper's browser dismisses that dialog, so a `click=button:Close console` step exits `0` and the console stays up. Prove `console-stop` with `ajx console stop <dir>`, and say that the page button was not driven.
- The link carries a page key. Do not paste a live link or `server.json` into an issue or a pull request.
- The Plan tab changes once a run has finished: its region `Start` then has `See the results`, `Run again here` and `Run again in a fresh folder` in place of `Check and start`, so `wait=Check and start` times out there (it also does while a run is in progress). Drive the Plan tab step before the start step, as the recipe does. Before a run the tab also shows a region `The trial in short`, a region whose accessible name is `Best result coach` (the heading on the page starts with `Best result`) and a folded group whose text starts with `More settings`; the wording inside them is not a stable handle. Re-run this recipe when the Plan tab changes.
- `--finished` runs the demo like `ajx run`: there is no readiness check, no approval, and neither a `the worker started` nor a `job_finished` entry in the journal: `report ready` is what says it is over. Do not use it to prove `console-start`.
