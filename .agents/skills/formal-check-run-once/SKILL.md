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
returned. `OneRunning` is a weaker form used by two broken variants: a Go
coordinator counts only after `RunMatrixLocked` validated its lock.

## Does your change touch it?

Yes, when it changes anything listed under `covered` in `record.json`. In short:

- the lock: `AcquireMatrixLock`, `heldBy`, `validate`, `Close`, `RunMatrixLocked`,
  `ValidateMatrixLocked` in `internal/runner/lock.go`; `RunMatrix` in
  `internal/runner/matrix.go`; `claimOutput` in `internal/ci/output.go`;
  `lockRecord`, `RecordRuns` there; `acquire_lock`, `_held_by`, `_lock_record`, `release_lock`, `run_matrix`, `refuse_output` in
  `skills/ajx/lib/ajx/runner.py`
- resume and skipping: `Run.Go`, `detectInterrupted`, `skip`, `ready`,
  `handleInterrupt` in `internal/runner/driver.go`; `inspectMatrix`; `_go`,
  `_detect_interrupted`, `_skip`, `_ready` in the Python `Run`; the `Terminal`,
  `NotRedoable`, `RedoWhenInterrupted` and `Prereqs` lists in both
- state on disk: `loadRun`, `mark`, `save`, `callStage`, `stageExecute` in
  `internal/runner/run.go`; `Run.__init__`, `mark`, `save`, `stage_execute` in
  Python; `ReadJSON`, `ReadMap`, `WriteJSON`, `WriteFileAtomic`, `read_json`,
  `write_json`; `PidAlive`, `_pid_alive`, and what tells a process from a later
  one with its number: `SameProcess`, `ProcessStart`, `same_process`, `process_start`; `ensureWorkerStopped`

Also yes when you add a new way to reach the same things: another caller of
`Harness.Execute` / `harness.execute`, another writer of `state.json` or
`.lock`, another command that runs a matrix, a first caller of the unused
`AcquireLock` in `internal/runner/runner.go`. The script cannot see new code,
so look for it yourself.

The drift guard hashes only the text of the definitions listed in
`record.json`. Beside the functions above it watches these helpers, one call
below them: `util.Num`, `DecodeJSON`, `exactNumbers`, `MapOr`, `S`, `Get`,
`MarshalIndent`, `lockPid`, `hostname`, `resolvePath`, `randHex` (the lock
record and its checks), and `RunPlan` / `run_plan` (which attempts are run).
Everything else is not watched. A change there can switch a rule off while
the check still says "as recorded". In particular:

- anything that changes what a name used inside a listed definition points
  at: another import of `fcntl`, `syscall` or `os`, a module-level name such
  as `_LOCK_FDS`, a class or function defined later in the file under the
  same name inside an `if`, an `X += ...` on a listed list, an `init` in Go
- a second Go file in the same package that defines a listed name under a
  build tag, and the `//go:build` line of a listed file
- anything a listed helper calls in turn (`canonical` and `pyIndent` under
  `MarshalIndent`, for one), the standard library, `Run.Ctx`, the `ajx ci`
  session, and every other `util` or `spec` function (`util.Map`,
  `util.Truthy` and `util.Copy` are called by covered code)
- a Go function whose body has a `}` in the first column inside a raw
  string: it would be hashed only up to that line. None is like that today.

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
same jar. TLC looks up the local host name when it starts. Measured run time: 81 s on 4 cores, about 140 s on 2 cores; the
self-test adds about 55 s on 4 cores.

Options: `--steps` prints the steps of every known finding, `--self-test` also
runs the broken variants (see below), `--keep DIR` keeps TLC's raw output.

## Reading the result

| Line | Meaning | What you do |
|---|---|---|
| `PASS` | The named rules hold for that set of coordinators. | Nothing. |
| `KNOWN FINDING F…` | A rule is broken in today's code, and that is already recorded here. None is recorded now. | Nothing, unless your change was meant to fix it. |
| `FAIL` | A rule that held is now broken. The steps are printed. | See "Real bug or wrong model". |
| `CHANGED` | A known finding no longer shows. | See below. |
| `COVERED CODE CHANGED` | The text of a listed definition differs from its stored hash, or the definition was not found. | See "When covered code changed". The run ends with exit 3 even when all rules hold. |
| `NOTE` | A self-test variant no longer matches the model text. | Update its `find` text in `record.json` before `--self-test` or `--resync`. |
| `TOOL PROBLEM` | Java, the jar, the model file or `record.json` could not be used. | Fix what the line names. Exit 2. |

Exit 0 means: every check came out as recorded, and the text of the listed
definitions, the model files, the pinned tool and the list of checks match
what `record.json` and `RECORD_SHAPE` in `check.py` hold. Nothing checks that
a person compared code and model before those were stored, and a hash typed
into `record.json` by hand passes like one stored with `--resync`: read any
change to those two files.
Exit 1 means a `FAIL`, a `CHANGED` or a `MISSED`.

A check with a known finding stops at that finding. It cannot show a second,
new way to break the same rule with the same set of coordinators. No finding
is recorded now, so nothing hides that way today.

Three more lines can follow a result. `MODEL CHANGED`: the model or a `.cfg`
differs from the last stored text; a weakened rule passes every check, so
only `--self-test` and a reading can clear it. `MODEL SIZE CHANGED`: a passing check
explored a different number of states than recorded, so the model lost or
gained behaviour. `FINDING CHANGED SHAPE`: a known finding's shortest path has
a different length than recorded, so it may be a new fault. All three end with
exit 3 and are handled like changed code: understand why, then `--resync`.

`check.py` also pins the whole `tool` block (name, version, URL, SHA-256), the
list of checks, their rules, the broken variants and the covered names
(`RECORD_SHAPE`). It does not pin the stored hashes, state counts or finding
lengths; those are what `--resync` writes. A `record.json` that lists anything else is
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

## Findings this check made, now closed

The first version of this check found three faults. All needed the Python
twin, which took no kernel lock. They are fixed; each has a real-code test and
a broken variant in the self-test that brings it back.

| Finding | What happened | Closed by | Test | Broken variant |
|---|---|---|---|---|
| F1 | Two Python coordinators both read a stale `.lock`; each removed it and created its own. The late removal also hit a Go coordinator's fresh lock. | `acquire_lock` holds a kernel lock, replaces the record in place and never removes the file. | `test_two_runners_on_a_stale_lock_leave_one_holder` (Python); `TestGoAndPythonOnAStaleLockLeaveOneHolder` (Go) | `closed-f1-python-flock-ignored` |
| F2 | Go took a `.lock` that Python had created and not yet written. Python then wrote over Go's record, with no truncate. | The same kernel lock, taken before anything is written; `os.ftruncate` before the write. | `TestGoDoesNotTakeTheLockFilePythonIsWriting`; `test_lock_replaces_a_longer_stale_record_whole` | `closed-f2-python-flock-ignored` |
| F3 | A holder with no kernel lock removed `.lock` and ended while another coordinator was between reading its record and the pid check. That coordinator got a lock on the removed file. | Both CLIs check once more, after writing, that the name still points at their file. | `TestAcquireReturnsNoLockOnARemovedFile`; `test_no_lock_on_a_file_an_older_holder_removed` | `closed-f3-go-no-second-check`, `python-no-second-check` |

The Go tests are in `internal/runner/lock_race_test.go`, the Python ones in
`skills/ajx/tests/test_ajx.py`. Each holds one coordinator at the named step.

## Bounds and what is left out

Checked, in every order of steps:

- three Go coordinators; one Python coordinator alone; a second Python
  coordinator that starts after one that holds the lock (kill, then resume);
  two Python coordinators starting freely; one Go with one Python; one Go with
  two Python; two Go with one Python; two Go coordinators that start while one
  Python coordinator holds the lock
- one Go and one Python coordinator of this version that start while a Python
  coordinator of an older ajx holds a written `.lock` with no kernel lock
- each coordinator starts once, at any time, with or without `--stages execute`,
  and may be killed at any step. So one attempt sees at most three starts.
  A Python coordinator that holds the lock at the start runs without
  `--stages`.
- any leftovers at the start: no `.lock`, an empty `.lock`, or a `.lock` naming
  a dead pid; any recorded execute status in `state.json`. A `.lock` naming a
  live pid is the holder at the start.
- one matrix output folder, one attempt, one host

Not checked. A pass says nothing about these:

- an older released ajx that starts beside this version. An older Go CLI takes
  the same kernel lock, so by reading it is safe beside both new CLIs; that
  pair is not in the model. An older Python twin takes no kernel lock: when it
  starts while a stale `.lock` is there, it can still remove a lock this
  version just took (F1), and a Go CLI of any version, and now also the
  Python twin of this version, can still take a file an older Python twin
  created and has not yet written (F2). Only an older Python
  twin that already holds the lock is checked.
- a platform where the Python twin cannot take a kernel file lock (no
  `fcntl`): `acquire_lock` refuses to run there. Not tried on such a platform.
- network file systems: whether `flock` works across clients depends on the
  file system. Where it fails with an error, both CLIs refuse to run; where it
  succeeds without excluding the other client, two hosts are told apart only
  by the host name in the record. Not checked.
- a child of a coordinator that inherits the open `.lock` and outlives it: the
  kernel lock then stays, and the next run is refused until that child ends.
  Go opens the file close-on-exec and Python handles are not inherited, so
  this needs a fork without exec.
- more coordinators than listed, or two hosts sharing one folder
- a recorded pid reused by an unrelated live process. The kernel lock decides, so
  such a record holds nobody up. For the record of an older Python twin the process's
  start is compared with the record's time; the model has no clock.
- power loss. A save is a temp file and a rename with no sync to disk, so a
  power cut can undo a saved `execute = running` after the worker started.
  The model only has a killed process, where files stay as they are.
- the prepare stage: the model assumes prepare is done. A run whose prepare did
  not finish never reaches execute in the code (`ready`). One that was cut
  before any `[[setup]]` command started is prepared again first, and one that
  was cleaned up before its worker is closed (`cleanupCounts`,
  `_cleanup_counts`); neither touches the execute status, which alone decides
  about the launch.
- what happens inside `Harness.Execute`: one call counts as one start
- several attempts in one matrix and `parallel > 1`: each attempt has its own
  `state.json`; the model has one
- a half-written or hand-edited `state.json` or `.lock`. The Go `loadRun`
  refuses many of these; the model only has whole, valid records. The Python
  twin has none of those refusals: a `state.json` deleted from a run folder
  reads as a fresh attempt there.
- a file write that fails (disk full): the code then stops before the launch
- the second lock outside the output folder (`lockBeside`, `_lock_beside`): it is taken last
  and released first, and can only refuse one more start. It is for a folder that is removed
  or replaced during a run, or a link to it that is, which the model does not have. Nor does it have a copied `.lock`
  (`LockCopied`, `lock_copied`: the record names another inode, so it holds nobody up).
- early exits that only stop a run: dry run, changed trial inputs, cleanup-only
  mode, an unfinished or failed prepare, an attempt cleaned up before its worker, an interrupt between two stages
- saves that do not change the execute status. They matter only once two
  coordinators are already inside, which `OneCoordinator` reports first.
- `ajx demo` and the report demo, which write made-up `state.json` files of
  their own before they run a matrix
- `ajx ci`: it takes and releases the same Go lock (`claimOutput`), and the
  model counts it as inside from that moment, but its own reads and writes
  under the lock are not modelled
- the later stages (verify, teardown, narrate, extract, archive), credential
  cleanup, the console's plan and approval. Nothing here speaks about them.
- checks that the kernel lock makes redundant among coordinators of this
  version: the first same-file check in both CLIs, the token and pid compare in
  Go's `validate`, the `validate` inside `Close`, the same-file check in
  `release_lock`. Removing one of them alone breaks no recorded check. They
  matter against an older Python twin and with more coordinators. The live-pid
  refusals and the second same-file checks do have a check that fails when
  they are removed (the older-holder check).
- the content of a lock record beyond whose pid it is: the Python write is
  `os.ftruncate` then one write, and the model has both. A kill between them
  leaves an empty file, which the next run takes as a leftover. Only a record
  cut short inside the one write reads as no record; both CLIs then refuse
  until someone looks at the file. No model rule depends on the truncate: it
  is guarded by `test_lock_replaces_a_longer_stale_record_whole` and the drift
  guard only.
- a killed holder that its parent has not yet reaped (a zombie). On Linux it
  counts as dead, as in the model; on macOS an older ajx's record can refuse until
  the parent reaps it.
- a `.lock` this user may not open for writing, and a file system where
  `flock` fails with an error: the Python twin refuses (`LockedError`); the Go
  CLI returns the error. An error after the record was written empties the
  file again before the handle closes. None of these is in the model.
- lock records with a pid that is not a positive whole number: the two CLIs
  differ (Python may stop with an error where Go takes the lock over). Never
  two holders; not changed here.
- the model has one value for the pid and the token in a lock record, so a
  change to the token compare alone cannot be expressed
- whether the model matches the code. That is a reading by a person or an
  agent, backed by the drift guard. The checker proves the model, not the Go
  and Python source.

## How the model maps to the code

`model/RunOnce.tla` has one action per step that reads or changes what
coordinators share (the `.lock` name, the lock file's content, the kernel lock,
and `state.json`), apart from the merged steps listed under the table.

| Model actions | Code |
|---|---|
| `GoOpen`, `GoFlock`, `GoFstat`, `GoPathStat`, `GoReadOpen`, `GoRead`, `GoTruncate`, `GoWrite`, `GoRecheck` | `internal/runner/lock.go` `AcquireMatrixLock`: `os.OpenFile`, `syscall.Flock`, `f.Stat`, `os.Stat` with `os.SameFile`, `util.ReadMap` (open, then read) and `heldBy` (the host and pid checks), `f.Truncate`, `f.Write`, the second `os.Stat` with `os.SameFile` |
| `GoValidateStat`, `GoValidateOpen`, `GoValidateRead` | `lock.go` `RunMatrixLocked` calling `MatrixLock.validate` |
| `GoCloseStat`, `GoCloseOpen`, `GoCloseRead`, `GoCloseRemove`, `GoCloseFile` | `lock.go` `MatrixLock.Close`: `validate`, `os.Remove`, then the deferred `l.file.Close` |
| `PyOpen`, `PyFlock`, `PyFstat`, `PyPathStat`, `PyReadOpen`, `PyRead`, `PyTruncate`, `PyWrite`, `PyRecheck` | `skills/ajx/lib/ajx/runner.py` `acquire_lock`: `os.open`, `fcntl.flock`, `os.fstat`, `os.stat` with `os.path.samestat`, `_held_by` with `_lock_record` (open, then read and the host and pid checks), `os.ftruncate`, `fh.write`, the second `os.path.samestat` |
| `PyReleaseStat`, `PyUnlink`, `PyClose`, `PyExit` | `runner.py` `release_lock`, called from the `finally` of `run_matrix`: `os.path.samestat`, `Path.unlink`, `os.close`; then the process ends |
| `OldPyRelease` | the `release_lock` of an older ajx: `Path.unlink` with no check. Only the older holder takes this step. |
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
- `GoWrite` leaves out `f.Sync`. `GoValidateStat`, `GoCloseStat` and
  `PyReleaseStat` are a stat of the open file plus a stat of the name; only
  the name can change.
- `PyFlock`: when the kernel lock is refused, the code reads the record once
  more, only to word the refusal. `PyReadOpen`: `read_json` checks that the
  file exists and then opens it; the model has the open.
- `GoRecheck`, `PyRecheck`: the lock call returns right after this check.
- `LoadRun`: both read the run folder and `state.json`, and do so twice
  (`inspectMatrix`, then `NewRun`; `refuse_output`, then `Run`); the first read
  can only refuse.
- `DetectInterrupted` in Go: stop the old worker, save, then save `interrupted`.
- `LaunchWorker`: `Harness.Plan`, a save, then `Harness.Execute`. A save that
  fails stops before the worker starts, so the model can count a start that
  did not happen, never miss one.
- `MarkEnded`: the execute record and the stage status are two saves.

In each group only the last save changes the execute status on disk, and that
is the one the model has.

The nine `.cfg` files in `model/` choose who runs. `record.json` holds, for the
script: the pinned tool, the expected result of each check, the action map,
the covered code with its hashes, and the self-test variants.

## Self-test: the check can fail

```sh
python3 .agents/skills/formal-check-run-once/check.py --self-test
```

It breaks the model in sixteen ways and expects the matching rule to break each
time. Thirteen stand for one small change to the code: the kernel lock ignored
(Go; Python among two Python coordinators, which is F1; Python beside Go,
which is F2), the second same-file check dropped (Go, which is F3; Python), a
live pid in the lock ignored (Go, and Python), `skip` forgetting `interrupted`
(Go) or `error` (Python), `detectInterrupted` removed, `--stages execute` no
longer refused, the worker started before `running` is saved (Go, and Python).
Three damage the model itself (a wrong step label, a step that can never be
taken, a bound on lock files that is reached), so each model guard is seen to
fail too. `MISSED` means the model no longer guards that rule: treat
it as a failure of this skill and fix the model. Run it after every edit to
the model. If you rewrite an action, update the `find` text of its variant in
`record.json`; the script prints a note when a `find` text no longer matches
exactly once, and refuses to run `--self-test` or `--resync` until it does.
