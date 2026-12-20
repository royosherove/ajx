---
name: formal-check-run-once
description: "Model-check that one matrix output folder has one running ajx at a time and that the paid worker of an attempt starts at most once, across kills, resumes and racing starts. Use before finishing any change to the matrix .lock, to resume and stage skipping, or to how state.json is read and written, in the Go runner or the Python twin."
---

# Formal check: one coordinator, one paid launch

A coordinator is one `ajx run` process (also `ajx ci`, or the console starting
a run). This skill checks two rules about it with a model checker, which tries
every order of steps inside stated bounds, not only the orders a test thought of.

| | Rule | Harm when it breaks |
|---|---|---|
| `OneCoordinator` | Two coordinators are never inside the same matrix output folder at once. | The second one marks the first one's live worker interrupted, stops it, and archives a workspace still in use. |
| `LaunchAtMostOnce` | The paid worker of one attempt (`runs/<cell>-r<n>`) is started at most once, also when a coordinator is killed and the run is resumed (up to the number of starts listed under "Bounds"). | The user pays for the same agent run twice, and the second run overwrites the first one's evidence. |

`OneCoordinator` counts a coordinator as inside from the moment its lock call
returned. `OneRunning` is a weaker form used in one check: a Go coordinator
counts only after `RunMatrixLocked` validated its lock.

## Does your change touch it?

Yes, when it changes anything listed under `covered` in `record.json`. In short:

- the lock: `AcquireMatrixLock`, `validate`, `Close`, `RunMatrixLocked`,
  `ValidateMatrixLocked` in `internal/runner/lock.go`; `RunMatrix` in
  `internal/runner/matrix.go`; `claimOutput` in `internal/ci/output.go`;
  `acquire_lock`, `release_lock`, `run_matrix` in `skills/ajx/lib/ajx/runner.py`
- resume and skipping: `Run.Go`, `detectInterrupted`, `skip`, `ready`,
  `handleInterrupt` in `internal/runner/driver.go`; `inspectMatrix`; `_go`,
  `_detect_interrupted`, `_skip`, `_ready` in the Python `Run`; the `Terminal`,
  `NotRedoable`, `RedoWhenInterrupted` and `Prereqs` lists in both
- state on disk: `loadRun`, `mark`, `save`, `callStage`, `stageExecute` in
  `internal/runner/run.go`; `Run.__init__`, `mark`, `save`, `stage_execute` in
  Python; `ReadJSON`, `ReadMap`, `WriteJSON`, `WriteFileAtomic`, `read_json`,
  `write_json`; `PidAlive`, `_pid_alive`; `ensureWorkerStopped`

Also yes when you add a new way to reach the same things: another caller of
`Harness.Execute` / `harness.execute`, another writer of `state.json` or
`.lock`, another command that runs a matrix, a first caller of the unused
`AcquireLock` in `internal/runner/runner.go`. The script cannot see new code,
so look for it yourself. It also hashes only the listed definitions: a later
line that rebinds one (a second assignment in Python, an `init` in Go), and
helpers further down (`util` map helpers, `Run.Ctx`, the `ajx ci` session) are
not watched.

If you are not sure, run the check. Its drift guard compares each covered
piece of code with a recorded hash and names the ones that changed.

## Run it

```sh
python3 .agents/skills/formal-check-run-once/check.py
```

Needs Python 3.9 or newer and Java 11 or newer on `PATH`; nothing else. The
first run downloads `tla2tools.jar` 1.7.4 (TLC 2.19, about 2 MB) into
`~/.cache/ajx-formal/` and checks its SHA-256 against `record.json` on every
run. Without network, fetch that file yourself and set `AJX_TLA2TOOLS_JAR` to
its path. The script writes nothing into the repository, except `record.json`
with `--resync`. A tool problem keeps TLC's output in a temp folder and names
it. The Java version is not pinned; any Java 11 or newer runs the
same jar. TLC looks up the local host name when it starts. Measured run time: 46 s on 4 cores, about 70 s on 2 cores; the
self-test adds about 30 s.

Options: `--steps` prints the steps of every known finding, `--self-test` also
runs the broken variants (see below), `--keep DIR` keeps TLC's raw output.

## Reading the result

| Line | Meaning | What you do |
|---|---|---|
| `PASS` | The named rules hold for that set of coordinators. | Nothing. |
| `KNOWN FINDING F…` | A rule is broken in today's code, and that is already recorded here. | Nothing, unless your change was meant to fix it. |
| `FAIL` | A rule that held is now broken. The steps are printed. | See "Real bug or wrong model". |
| `CHANGED` | A known finding no longer shows. | See below. |
| `COVERED CODE CHANGED` | Covered code differs from the last confirmed version. | See "When covered code changed". The run ends with exit 3 even when all rules hold. |
| `NOTE` | A self-test variant no longer matches the model text. | Update its `find` text in `record.json` before `--self-test` or `--resync`. |
| `TOOL PROBLEM` | Java, the jar, the model file or `record.json` could not be used. | Fix what the line names. Exit 2. |

Exit 0 means: every check came out as recorded, and the covered code, the
model files and the list of checks are the ones last confirmed.
Exit 1 means a `FAIL`, a `CHANGED` or a `MISSED`.

A check with a known finding stops at that finding. It cannot show a second,
new way to break the same rule with the same set of coordinators. Until F1 and
F2 are fixed, a new fault in the Python lock itself can hide behind them. The
`PASS` checks guard, on their own: the Go kernel lock among Go coordinators,
Go's refusal of a lock whose pid is alive, and the resume rules of both CLIs.

Three more lines can follow a result. `MODEL CHANGED`: the model or a `.cfg`
differs from the last confirmed text; a weakened rule passes every check, so
only `--self-test` and a reading can clear it. `MODEL SIZE CHANGED`: a passing check
explored a different number of states than recorded, so the model lost or
gained behaviour. `FINDING CHANGED SHAPE`: a known finding's shortest path has
a different length than recorded, so it may be a new fault. All three end with
exit 3 and are handled like changed code: understand why, then `--resync`.

`check.py` also pins the list of checks, their rules, the broken variants and
the covered names (`RECORD_SHAPE`). A `record.json` that lists anything else is
a tool problem, so a check cannot be dropped unseen. To change the list on
purpose, set `RECORD_SHAPE` to the value the message prints.

Limits of these guards: `--resync` accepts whatever the checks and the
self-test accept. A rule weakened only where no broken variant aims, or an
action dropped on purpose, is stored. Whoever reviews a change to the model,
`record.json` or `check.py` must read it.

On `CHANGED`: if you fixed the code and the model follows the fix, remove the
finding's checks for that set of coordinators from `record.json` and give that
set one check with `"expect": "holds"` and the rules `TypeOK`,
`OneCoordinator`, `LaunchAtMostOnce`, `InodeBoundNotHit`, `NoStuck`. If you
did not mean to fix anything, the model lost the behaviour: find out why.

If the `/statechart` skill is available to you, read every result with it as
well: for a broken rule it gives the shortest path in plain words, and for a
pass it draws how the system moves between states.

## Real bug or wrong model

A `FAIL` prints numbered steps. Each step names one coordinator, what it did,
and the file and function in square brackets. Open that code and walk the steps.

- Every step is something the code can do, in that order: it is a real bug.
  Report it with those steps. Do not change the model or the rule to make it pass.
- A step cannot happen in the code (the code checks something first, or does
  two things in one system call): the model is wrong. Fix `model/RunOnce.tla` so
  that step matches the code, and say in your change what you corrected and why.

`NoStuck` or `TypeOK` broken means the model itself is damaged (a wrong step
label, a coordinator with no step left), not the code. An action dropped from
`Next` shows as `MODEL SIZE CHANGED`, not as `NoStuck`.

## When covered code changed

1. Read your diff of the code the drift guard named.
2. Find the matching actions in `model/RunOnce.tla`. The comment above each
   action names its code, and the `actions` map in `record.json` holds the same.
3. If the model already says what the code now does (a comment, a log line, a
   rename, formatting), say so in your change, commit, and run
   `check.py --resync --same-model`. Without `--same-model` the script refuses
   to store new hashes while the model file is unchanged.
4. Otherwise change the model so that it says what the code now does. Each
   step that reads or changes what coordinators share is one action. A new
   check is a new condition; a new step between two existing ones is a new
   action. Write this from the code, before you look at the result. If you add
   an action, add it to `Next`, to `StepOf`, to `AllPcs` and to `actions` in
   `record.json`.
5. Run the check. A `FAIL` now means your code change broke a rule.
6. Commit, then run `check.py --resync`. It runs every check and the
   self-test again and stores the new hashes, state counts and finding lengths
   only when every rule came out as recorded. Commit `record.json` too. Never run `--resync` on a model you have
   not compared with the code: it would bless whatever is there.

The commit stored in `record.json` is only a pointer for `git diff`; the
hashes decide. After a squash merge that commit may not exist on `main`.

Change a rule itself only when the promise changed on purpose, and say so in
your change, with the evidence (docs, tests).

## Findings in today's code

All three need the Python twin. Three coordinators that all run the Go CLI
pass both rules.

**F1. Two Python coordinators can both take a stale lock.**
`acquire_lock` in `skills/ajx/lib/ajx/runner.py`.

1. An earlier ajx died and left `.lock` naming its dead pid.
2. Python A and Python B both start. Each fails to create `.lock`, reads it,
   and sees the dead pid: stale.
3. A removes `.lock`, creates a new one and writes its pid. A holds the lock.
4. B, still acting on what it read in step 2, removes `.lock`. That file is now
   A's. B creates a new one and writes its pid. B holds the lock too.
5. Both read `state.json` before either saves `running`, both see no execute
   record, and both start the paid worker.

The same late removal hits a Go coordinator: Go takes the stale lock in place
and validates it, then a Python coordinator that read the dead pid earlier
removes Go's `.lock` and creates its own. The one-Go-one-Python check stops at
F2 first; this path showed in a side copy of the model with F2 closed, so a
fix for F2 alone does not make that check pass.

**F2. A Go coordinator takes a lock file that a Python coordinator has created but not yet written.**
`AcquireMatrixLock` in `internal/runner/lock.go` with `acquire_lock` in Python.

1. No `.lock` exists. Python creates `.lock`; for a moment the file is empty.
2. Go opens the same file, gets the kernel lock (Python takes none), sees size
   0, treats the file as free, and writes its own pid and token. Go's own
   re-check passes. Go holds the lock.
3. Python writes its pid into the same file, over Go's record, and returns.
   Python holds the lock too. Go already passed its re-check and is inside.
4. Both read `state.json` before either saves `running`, and both start the
   paid worker.

F1 and F2 were each replayed once by hand against the real functions, with the
pauses forced at the steps above, and both ended with two holders. The replay
scripts are not in the repository.

**F3 (small). `AcquireMatrixLock` can return a lock on a file that is no longer `.lock`.**
`internal/runner/lock.go`, when a Python coordinator releases at one exact moment.

1. Python holds a written `.lock` and is inside. Go A opens `.lock`, gets the
   kernel lock, checks that the name still points at its file, and opens the
   file by name to read the record.
2. Python finishes, removes `.lock`, and its process ends.
3. Go B starts, finds no `.lock`, creates a new one and takes it.
4. Go A now reads the record from the old file, finds Python's pid dead, and
   writes its own record into that old, removed file. `AcquireMatrixLock`
   returns a lock to A as well.

`RunMatrixLocked` and `ValidateMatrixLocked` then refuse A, because the name
no longer points at A's file. So the matrix never runs twice (`OneRunning` and
`LaunchAtMostOnce` hold here), and `ajx run` does nothing in between. `ajx ci`
does a little work under the lock before it validates. It needs Go A to be
held up between opening the file and checking the pid for as long as Python
takes to remove the lock and end its process, so it is unlikely. It was not
replayed on the real code.

## Bounds and what is left out

Checked, in every order of steps:

- three Go coordinators; one Python coordinator alone; a second Python
  coordinator that starts after one that holds the lock (kill, then resume);
  two Python coordinators starting freely; one Go with one Python; two Go
  coordinators that start while one Python coordinator holds the lock
- each coordinator starts once, at any time, with or without `--stages execute`,
  and may be killed at any step. So one attempt sees at most three starts.
  A Python coordinator that holds the lock at the start runs without
  `--stages`.
- any leftovers at the start: no `.lock`, an empty `.lock`, or a `.lock` naming
  a dead pid; any recorded execute status in `state.json`
- one matrix output folder, one attempt, one host

Not checked. A pass says nothing about these:

- more coordinators than listed, or two hosts sharing one folder (network file
  systems, where the kernel lock may not work)
- a recorded pid reused by an unrelated live process (ajx then refuses to start)
- power loss. A save is a temp file and a rename with no sync to disk, so a
  power cut can undo a saved `execute = running` after the worker started.
  The model only has a killed process, where files stay as they are.
- the prepare stage: the model assumes prepare is done. A run whose prepare did
  not finish never reaches execute in the code (`ready`).
- what happens inside `Harness.Execute`: one call counts as one start
- several attempts in one matrix and `parallel > 1`: each attempt has its own
  `state.json`; the model has one
- a half-written or hand-edited `state.json` or `.lock`. The Go `loadRun`
  refuses many of these; the model only has whole, valid records. The Python
  twin has none of those refusals: a `state.json` deleted from a run folder
  reads as a fresh attempt there.
- a file write that fails (disk full): the code then stops before the launch
- early exits that only stop a run: dry run, changed trial inputs, cleanup-only
  mode, an unfinished or failed prepare, an interrupt between two stages
- saves that do not change the execute status. They matter only once two
  coordinators are already inside, which `OneCoordinator` reports first.
- `ajx demo` and the report demo, which write made-up `state.json` files of
  their own before they run a matrix
- `ajx ci`: it takes and releases the same Go lock (`claimOutput`), and the
  model counts it as inside from that moment, but its own reads and writes
  under the lock are not modelled
- the later stages (verify, teardown, narrate, extract, archive), credential
  cleanup, the console's plan and approval. Nothing here speaks about them.
- Go checks that the kernel lock makes redundant among up to three Go
  coordinators: the same-file check in `AcquireMatrixLock`, the token and pid
  compare in `validate`, the `validate` inside `Close`. Removing one of them
  alone breaks no recorded check. They matter against Python peers and with
  more coordinators (a reviewer broke `OneRunning` with three Go coordinators
  after a Python holder once `Close` skipped `validate`). Of these Go checks
  only the live-pid refusal and the `validate` call in `RunMatrixLocked` have
  a passing check that fails when they are removed.
- the model has one value for the pid and the token in a lock record, so a
  change to the token compare alone cannot be expressed
- whether the model matches the code. That is a reading by a person or an
  agent, backed by the drift guard. The checker proves the model, not the Go
  and Python source.

## How the model maps to the code

`model/RunOnce.tla` has one action per step that reads or changes what
coordinators share: the `.lock` name, the lock file's content, the kernel lock,
and `state.json`.

| Model actions | Code |
|---|---|
| `GoOpen`, `GoFlock`, `GoFstat`, `GoPathStat`, `GoReadOpen`, `GoRead`, `GoTruncate`, `GoWrite` | `internal/runner/lock.go` `AcquireMatrixLock`: `os.OpenFile`, `syscall.Flock`, `f.Stat`, `os.Stat` with `os.SameFile`, `util.ReadMap` (open, then read and the host and pid checks), `f.Truncate`, `f.Write` |
| `GoValidateStat`, `GoValidateOpen`, `GoValidateRead` | `lock.go` `RunMatrixLocked` calling `MatrixLock.validate` |
| `GoCloseStat`, `GoCloseOpen`, `GoCloseRead`, `GoCloseRemove`, `GoCloseFile` | `lock.go` `MatrixLock.Close`: `validate`, `os.Remove`, then the deferred `l.file.Close` |
| `PyOpen`, `PyExists`, `PyReadOpen`, `PyRead`, `PyUnlink`, `PyWrite` | `skills/ajx/lib/ajx/runner.py` `acquire_lock`: `os.open` with `O_EXCL`, `read_json` (`path.exists`, `path.read_text`), `_pid_alive`, `path.unlink`, `fh.write` |
| `PyRelease`, `PyExit` | `runner.py` `release_lock`, called from the `finally` of `run_matrix`; then the process ends |
| `LoadRun` | `internal/runner/run.go` `loadRun`; `runner.py` `Run.__init__` |
| `DetectInterrupted` | `internal/runner/driver.go` `Run.detectInterrupted` with `processes.go` `ensureWorkerStopped`; `runner.py` `Run._detect_interrupted` |
| `ExplicitStages` | `driver.go` `Run.Go`, the `NotRedoable` refusal and the delete of named stage records; `runner.py` `Run._go` |
| `SkipExecute` | `driver.go` `Run.skip`; `runner.py` `Run._skip` |
| `MarkRunning`, `MarkEnded` | `run.go` `Run.mark` as called from `Run.Go` and `handleInterrupt`; `runner.py` `Run.mark` from `Run._go`. Each save is `util.WriteJSON` / `write_json`: a temp file and one rename. |
| `LaunchWorker` | `run.go` `Run.stageExecute` calling `Harness.Execute`; `runner.py` `Run.stage_execute` calling `harness.execute` |
| `Crash` | the process is killed at that point; the kernel drops its file lock |

Where one action stands for more than one call in the code:

- `GoRead`, `PyRead`: the read of the record and the pid check that follows.
  The model does both at the later moment.
- `GoWrite` leaves out `f.Sync`. `GoValidateStat` and `GoCloseStat` are a stat
  of the open file plus a stat of the name; only the name can change.
- `LoadRun`: Go reads the run folder and `state.json`, and does so twice
  (`inspectMatrix`, then `NewRun`); the first read can only refuse.
- `DetectInterrupted` in Go: stop the old worker, save, then save `interrupted`.
- `LaunchWorker`: `Harness.Plan`, a save, then `Harness.Execute`. A save that
  fails stops before the worker starts, so the model can count a start that
  did not happen, never miss one.
- `MarkEnded`: the execute record and the stage status are two saves.

In each group only the last save changes the execute status on disk, and that
is the one the model has.

The six `.cfg` files in `model/` choose who runs. `record.json` holds, for the
script: the pinned tool, the expected result of each check, the action map,
the covered code with its hashes, and the self-test variants.

## Self-test: the check can fail

```sh
python3 .agents/skills/formal-check-run-once/check.py --self-test
```

It breaks the model in twelve ways and expects the matching rule to break each
time. Nine stand for one small change to the code: the kernel lock ignored, a
live pid in the lock ignored (Go, and Python), `skip` forgetting `interrupted` (Go) or `error`
(Python), `detectInterrupted` removed, `--stages execute` no longer refused,
the worker started before `running` is saved (Go, and Python). Three damage
the model itself (a wrong step label, a step that can never be taken, a bound
on lock files that is reached), so each model guard is seen to fail too. `MISSED` means the model no longer guards that rule: treat
it as a failure of this skill and fix the model. Run it after every edit to
the model. If you rewrite an action, update the `find` text of its variant in
`record.json`; the script prints a note when a `find` text no longer matches
exactly once, and refuses to run `--self-test` or `--resync` until it does.
