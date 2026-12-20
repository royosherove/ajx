# Example reports

`ajx example <dir>` writes a complete set of fictional reports without calling any
agent or model, so a user can see what AJX returns before running a trial: a page
that compares three runs, and for each run a page of product asks and a page with
the agent's journey.

## Sub-features

- `example-write` writes the report set into a folder and says it is fictional.
- `example-index` shows the three runs side by side on `index.html`.
- `example-report` shows one run's product asks on `report.html`.
- `example-journey` shows one run's journey map and account on `pretty-journey.html`.
- `example-offline` loads every page with no request outside the machine.

## How to get to it (user POV)

- Run `ajx example <dir>` in a terminal.
- Open `<dir>/index.html` in a browser.
- Follow `Product asks` and `Agent journey` in a page's `Report views` navigation, or open `<dir>/runs/<run>/report.html` and `pretty-journey.html` directly.

## Driving it with verify-ajx

Preconditions:

- The baseline in [the index](./README.md) holds and `$V doctor "$RUN"` ends with `DOCTOR OK`.
- Browser tools are installed.
- `scratch/work` holds no folder named `ex`.

- **Write the example.** Ask for the example in a folder `ex`. Run `$V ajx "$RUN" example example ex`. Exit code `0`; stdout starts with `Fictional example; no agents or model providers were called.` and ends with the path of `ex/index.html`.
- **Check the files.** List what was written. Run `ls "$RUN/scratch/work/ex" "$RUN/scratch/work/ex/runs"`. Among its files are `index.html`, `matrix.md` and `matrix.json`, and `runs/` holds exactly `baseline-codex-r1`, `revised-codex-r1` and `headless-kiro-cli-r1`.
- **Open the comparison.** Open `index.html`. Run `$V browser "$RUN" index ex/index.html snap=index shot=index`. Exit code `0`. The snapshot has the heading `Demo Export CLI: compare runs`, the text `Fictional example.`, `3 of 3 runs`, and a checkbox for each of the three runs.
- **Open one run's asks.** Open the baseline report. Run `$V browser "$RUN" report ex/runs/baseline-codex-r1/report.html snap=report shot=report`. The snapshot has the heading `Demo Export CLI: product asks`, `Verified success 2/2 fictional checks passed`, the heading `Product asks` and `3 requested changes`.
- **Open one run's journey.** Open the baseline journey. Run `$V browser "$RUN" journey ex/runs/baseline-codex-r1/pretty-journey.html snap=journey shot=journey`. The snapshot has the heading `Demo Export CLI: agent journey`, the heading `Journey map` and a link named `E-001–E-002: Fork`.
- **Follow the navigation.** Go from a run's asks to its journey as a reader would. Run `$V browser "$RUN" nav ex/runs/baseline-codex-r1/report.html 'click=link:Agent journey' 'wait=Journey map' snap=after-nav shot=after-nav`. The snapshot is the journey page.
- **Offline and error-free.** Read the request and error lists. Run `cat "$RUN"/evidence/*.requests.txt "$RUN"/evidence/*.console-errors.txt`. Every request file says `none left 127.0.0.1` and every error file says `none`.
- **Proof.** Open `index-index.png`, `report-report.png` and `journey-journey.png` and look: styled pages, the fictional banner, no broken layout. Run `$V keep "$RUN" ex/index.html ex/matrix.md` to keep the written files, then finish as the index says (doctor, cleanup, list the evidence).

## Gotchas

- Running `ajx example` on a folder that already holds an example succeeds and writes it again. An exit code of `0` does not prove the folder was empty before.
- Every number on these pages is fictional by design. Assert on headings and labels, not on the values.
- The pages are local files. A step that exits with `4` means a page asked the network for something, which is a defect in the report, not in the helper.
- The link from the comparison page into one run is not driven here; the recipe opens the run's pages directly.
- The same renderer draws the reports of real runs. For a renderer change, also look at a report made by [Run a trial](./fake-harness-run.md).
