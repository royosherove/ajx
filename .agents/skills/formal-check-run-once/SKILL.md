---
name: formal-check-run-once
description: "Model-check that one matrix output folder has one running ajx at a time and that the paid worker of an attempt starts at most once, across crashes, resumes and racing starts. Use before finishing any change to the matrix .lock, to resume and stage skipping, or to how state.json is read and written, in the Go runner or the Python twin."
---

# Formal check: one coordinator, one paid launch

A coordinator is one `ajx run` process (also `ajx ci`, or the console starting
a run). This skill checks two rules about it with a model checker, which tries
every order of steps inside stated bounds, not only the orders a test thought of.

| | Rule | Harm when it breaks |
|---|---|---|
| `OneCoordinator` | Two coordinators are never inside the same matrix output folder at once. | The second one marks the first one's live worker interrupted, stops it, and archives a workspace still in use. |
| `LaunchAtMostOnce` | The paid worker of one attempt (`runs/<cell>-r<n>`) is started at most once, whatever crashed and however often the run is resumed. | The user pays for the same agent run twice, and the second run overwrites the first one's evidence. |

## Does your change touch it?

Yes, when it changes any function listed under `covered` in `record.json`.
In short:

- the lock: `internal/runner/lock.go`, `RunMatrix` in `internal/runner/matrix.go`,
  `acquire_lock`, `release_lock`, `run_matrix` in `skills/ajx/lib/ajx/runner.py`
- resume and skipping: `Run.Go`, `detectInterrupted`, `skip`, `ready` in
  `internal/runner/driver.go`; `_go`, `_detect_interrupted`, `_skip`, `_ready`
  in the Python `Run`; the `Terminal` and `NotRedoable` lists in both
- state on disk: `loadRun`, `mark`, `save`, `stageExecute` in
  `internal/runner/run.go`; `Run.__init__`, `mark`, `save`, `stage_execute` in
  Python; `ReadJSON`, `ReadMap`, `WriteJSON`, `WriteFileAtomic`, `read_json`,
  `write_json`; `PidAlive`, `_pid_alive`; `ensureWorkerStopped`

Also yes when you add a new way to reach the same things: another caller of
`Harness.Execute` / `harness.execute`, another writer of `state.json` or
`.lock`, another command that runs a matrix. The script cannot see new code, so
look for it yourself.

If you are not sure, run the check. Its drift guard compares every covered
function with a recorded hash and names the ones that changed.

## Run it

```sh
python3 .agents/skills/formal-check-run-once/check.py
```

Needs Python 3.9 or newer and Java 11 or newer on `PATH`; nothing else. The
first run downloads `tla2tools.jar` 1.7.4 (TLC 2.19, about 2 MB) into
`~/.cache/ajx-formal/` and checks its SHA-256 against `record.json` on every
run. Without network, fetch that file yourself and set `AJX_TLA2TOOLS_JAR` to
its path. Measured run time: 27 s on 4 cores, 43 s on 2 cores.

Options: `--steps` prints the steps of every known finding, `--self-test` also
runs the broken variants (see below, about 25 s more), `--keep DIR` keeps TLC's
raw output.

## Reading the result

| Line | Meaning | What you do |
|---|---|---|
| `PASS` | Both rules hold for that set of coordinators. | Nothing. |
| `KNOWN FINDING F…` | A rule is broken in today's code, and that is already recorded here. | Nothing, unless your change was meant to fix it. |
| `FAIL` | A rule that held is now broken. The steps are printed. | See "Real bug or wrong model". |
| `CHANGED` | A known finding no longer shows. | If you fixed the code and the model follows it, set that check to `"expect": "holds"` in `record.json`. |
| `COVERED CODE CHANGED` | A covered function differs from the last confirmed version. | See "When covered code changed". The run ends with exit 3 even when all rules hold. |
| `TOOL PROBLEM` | Java, the jar or the model file could not be used. | Fix what the line names. Exit 2. |

Exit 0 means: every check came out as recorded and no covered function changed.

If the `/statechart` skill is installed, read every result with it as well: for
a broken rule it gives the shortest path in plain words, and for a pass it
draws how the system moves between states.

## Real bug or wrong model

A `FAIL` prints numbered steps. Each step names one coordinator, what it did,
and the file and function in square brackets. Open that code and walk the steps.

- Every step is something the code can do, in that order: it is a real bug.
  Report it with those steps. Do not change the model or the rule to make it pass.
- A step cannot happen in the code (the code checks something first, or does
  two things in one system call): the model is wrong. Fix `model/RunOnce.tla` so
  that step matches the code, and say in your change what you corrected and why.

## When covered code changed

1. Read your diff of the functions the drift guard named.
2. Find the matching actions in `model/RunOnce.tla`. The comment above each
   action names its code, and the `actions` map in `record.json` holds the same.
3. Change the model so that it says what the code now does. One system call,
   or one atomic file replace, is one action. A new check is a new condition; a
   new step between two existing ones is a new action. Write this from the
   code, before you look at the result.
4. Run the check. A `FAIL` now means your code change broke a rule.
5. Only when the model describes the code again: commit, then run
   `check.py --resync`. It stores the new hashes and the sync commit (the last
   commit that touched a covered file) in `record.json`. Commit that file too.
   Never run `--resync` only to make exit 3 go away.

Change a rule itself only when the promise changed on purpose, and say so in
your change, with the evidence (docs, tests).

## Findings in today's code

Both findings need the Python twin. Three coordinators that all run the Go CLI
pass both rules.

**F1. Two Python coordinators can both take a stale lock.**
`acquire_lock` in `skills/ajx/lib/ajx/runner.py`.

1. An earlier ajx died and left `.lock` naming its dead pid.
2. Python A and Python B both start. Each fails to create `.lock`, reads it,
   and sees the dead pid: stale.
3. A removes `.lock`, creates a new one and writes its pid. A holds the lock.
4. B, still acting on what it read in step 2, removes `.lock`. That file is now
   A's. B creates a new one and writes its pid. B holds the lock too.
5. Both read `state.json`, both see no execute record, both start the paid worker.

**F2. A Go coordinator takes a lock file that a Python coordinator has created but not yet written.**
`AcquireMatrixLock` in `internal/runner/lock.go` with `acquire_lock` in Python.

1. No `.lock` exists. Python creates `.lock`; for a moment the file is empty.
2. Go opens the same file, gets the kernel lock (Python takes none), sees size
   0, treats the file as free, and writes its own pid and token. Go's own
   re-check passes. Go holds the lock.
3. Python writes its pid into the same file and returns. Python holds the lock too.
4. Both read `state.json` and both start the paid worker.

Both were replayed against the real functions, with the pauses forced at the
steps above, and both ended with two holders.

## Bounds and what is left out

Checked, in every order of steps:

- up to three Go coordinators; one Python coordinator alone; two Python
  coordinators; one Go with one Python
- each coordinator starts once, at any time, with or without `--stages execute`,
  and may die at any step
- any leftovers at the start: no `.lock`, an empty `.lock`, or a `.lock` naming
  a dead pid; any recorded execute status in `state.json`
- one matrix output folder, one attempt, one host

Not checked. A pass says nothing about these:

- more coordinators than listed, or two hosts sharing one folder (network file
  systems, where the kernel lock may not work)
- a recorded pid reused by an unrelated live process (ajx then refuses to start)
- the prepare stage: the model assumes prepare is done. A run whose prepare did
  not finish never reaches execute in the code (`ready`).
- what happens inside `Harness.Execute`: one call counts as one start
- several attempts in one matrix and `parallel > 1`: each attempt has its own
  `state.json`; the model has one
- a half-written or hand-edited `state.json` or `.lock`. The code refuses many
  of these in `loadRun`; the model only has whole, valid records.
- a file write that fails (disk full): the code then stops before the launch
- saves that do not change the execute status. They matter only once two
  coordinators are already inside, which `OneCoordinator` reports first.
- the later stages (verify, teardown, narrate, extract, archive), credential
  cleanup, the console's plan and approval. Nothing here speaks about them.
- whether the model matches the code. That is a reading by a person or an
  agent, backed by the drift guard. The checker proves the model, not the Go
  and Python source.

## How the model maps to the code

`model/RunOnce.tla` has one action per system call or atomic file replace.

| Model actions | Code |
|---|---|
| `GoOpen`, `GoFlock`, `GoFstat`, `GoPathStat`, `GoReadOpen`, `GoRead`, `GoTruncate`, `GoWrite` | `internal/runner/lock.go` `AcquireMatrixLock`, one action per call: `os.OpenFile`, `syscall.Flock`, `f.Stat`, `os.Stat` with `os.SameFile`, `util.ReadMap` (open, then read and the host and pid checks), `f.Truncate`, `f.Write` |
| `GoValidateStat`, `GoValidateOpen`, `GoValidateRead` | `lock.go` `RunMatrixLocked` calling `MatrixLock.validate` |
| `GoCloseStat`, `GoCloseOpen`, `GoCloseRead`, `GoCloseRemove`, `GoCloseFile` | `lock.go` `MatrixLock.Close`: `validate`, `os.Remove`, then the deferred `l.file.Close` |
| `PyOpen`, `PyExists`, `PyReadOpen`, `PyRead`, `PyUnlink`, `PyWrite` | `skills/ajx/lib/ajx/runner.py` `acquire_lock`: `os.open` with `O_EXCL`, `read_json` (`path.exists`, `path.read_text`), `_pid_alive`, `path.unlink`, `fh.write` |
| `PyRelease` | `runner.py` `release_lock`, called from the `finally` of `run_matrix` |
| `LoadRun` | `internal/runner/run.go` `loadRun`; `runner.py` `Run.__init__` |
| `DetectInterrupted` | `internal/runner/driver.go` `Run.detectInterrupted` with `processes.go` `ensureWorkerStopped`; `runner.py` `Run._detect_interrupted` |
| `ExplicitStages` | `driver.go` `Run.Go`, the `NotRedoable` refusal and the delete of named stage records; `runner.py` `Run._go` |
| `SkipExecute` | `driver.go` `Run.skip`; `runner.py` `Run._skip` |
| `MarkRunning`, `MarkEnded` | `run.go` `Run.mark` as called from `Run.Go`; `runner.py` `Run.mark` from `Run._go`. Each save is `util.WriteJSON` / `write_json`: a temp file and one rename. |
| `LaunchWorker` | `run.go` `Run.stageExecute` calling `Harness.Execute`; `runner.py` `Run.stage_execute` calling `harness.execute` |
| `Crash` | the process is killed at that point; the kernel drops its file lock |

The four `.cfg` files in `model/` choose who runs. `record.json` holds, for the
script: the pinned tool, the sync commit, the expected result of each check,
the action map, the covered functions with their hashes, and the self-test
variants.

## Self-test: the check can fail

```sh
python3 .agents/skills/formal-check-run-once/check.py --self-test
```

It breaks the model in six ways, each standing for one small change to the
code (the kernel lock ignored, `skip` forgetting `interrupted` or `error`,
`detectInterrupted` removed, `--stages execute` no longer refused, the worker
started before `running` is saved), and expects the matching rule to break each
time. `MISSED` means the model no longer guards that rule: treat it as a
failure of this skill and fix the model. Run it after every edit to the model.
If you rewrite an action, update the `find` text of its variant in `record.json`.
