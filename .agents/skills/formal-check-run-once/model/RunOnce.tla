------------------------------ MODULE RunOnce ------------------------------
(***************************************************************************)
(* One matrix output folder, one attempt (runs/<cell>-r<n>), and a few     *)
(* `ajx run` processes ("coordinators") that start at any time, crash at   *)
(* any step, and resume.                                                   *)
(*                                                                         *)
(* Rules checked:                                                          *)
(*   OneCoordinator    never two coordinators inside the matrix at once    *)
(*   LaunchAtMostOnce  the paid worker of the attempt starts at most once  *)
(*                                                                         *)
(* Every action below is one step of the code that reads or changes what   *)
(* coordinators share: the .lock name, the lock file, the kernel lock,     *)
(* state.json. The comment above each action names the file and function.  *)
(* SKILL.md lists the few places where one action stands for more calls.   *)
(* record.json in the folder above holds the same map for the script.     *)
(***************************************************************************)
EXTENDS Naturals, FiniteSets

CONSTANTS GoProcs,    \* coordinators running the Go CLI (internal/runner)
          PyProcs,    \* coordinators running the Python twin (skills/ajx/lib/ajx/runner.py)
          PyHolding,  \* Python coordinators that already hold a written .lock and are inside when the model starts
          OldHolding, \* the same, but running an older ajx whose Python twin takes no kernel lock (at most one)
          MaxInodes   \* how many .lock files may ever be created; InodeBoundNotHit shows the bound is never reached

Procs  == GoProcs \cup PyProcs
Holding == PyHolding \cup OldHolding
Inodes == 1..MaxInodes
NoProc == "nobody"
Old    == "old"     \* the pid of an ajx that died before this model starts

GoTries == 5        \* lock.go AcquireMatrixLock: for attempt := 0; attempt < 5
PyTries == 5        \* runner.py acquire_lock: for _ in range(5)

Final    == {"done", "error", "interrupted"}   \* runner.go Terminal / runner.py TERMINAL
ExecVals == {"none", "running"} \cup Final     \* state.json stages.execute.status ("none": no record)

VARIABLES
  path,       \* inode the name <output>/.lock points at; 0: no such file
  content,    \* per inode: "empty", or the pid recorded in it (a coordinator, or Old)
  flock,      \* per inode: the coordinator holding the kernel flock, or NoProc
  nextInode,  \* next unused inode number
  stateFile,  \* state.json on disk: status of the execute stage
  launches,   \* how many times the paid worker of this attempt was started
  pc,         \* per coordinator: where it is in the code
  fd,         \* per coordinator: inode of its open .lock handle (0: none)
  sizePos,    \* pinned.Size() > 0, as sampled by f.Stat() / os.fstat(fd)
  rd,         \* per coordinator: inode opened for reading the record (0: none)
  tries,      \* per coordinator: loop rounds used
  loc,        \* per coordinator: its in-memory copy of the execute status (Run.State)
  wants       \* per coordinator: started with --stages naming execute

vars == <<path, content, flock, nextInode, stateFile, launches, pc, fd, sizePos, rd, tries, loc, wants>>

Gone == {"idle", "exited", "crashed"}

\* util.PidAlive / _pid_alive: the recorded pid names a running process.
PidAlive(who) == who \in Procs /\ pc[who] \notin Gone

\* heldBy / _held_by, asked by a coordinator that has the kernel lock on the file:
\* a record with a token or a start was written by an ajx that takes that lock, so
\* its writer holds nothing now, alive or not. Only a live ajx of an older Python
\* kind, which takes none, refuses. (util.SameProcess / same_process: a later process
\* with a recorded number is not the one recorded. The model has no such reuse.)
HoldsWithoutKernel(who) == who \in OldHolding /\ PidAlive(who)

\* Inside the matrix: from the moment acquire returned a lock until release
\* starts. For Go that includes the validate steps of RunMatrixLocked, because
\* internal/ci/output.go claimOutput already writes under the lock before them.
RunPcs == {"v_stat", "v_ropen", "v_read",
           "r_load", "r_detect", "r_request", "r_skip", "r_mark", "r_launch", "r_end"}

\* close(2) or death ends a flock.
Drop(p) == [i \in Inodes |-> IF flock[i] = p THEN NoProc ELSE flock[i]]

Init ==
  \* What earlier, dead ajx processes may have left: no lock, an empty lock
  \* file, or a lock naming a dead pid; and any recorded execute status.
  \* Or, with PyHolding or OldHolding: a Python coordinator took the lock
  \* before anyone else started, wrote its pid, and is about to read
  \* state.json. Only a PyHolding one has the kernel lock.
  /\ IF Holding = {}
       THEN \E leftover \in {"absent", "empty", "stale"} :
              /\ path = IF leftover = "absent" THEN 0 ELSE 1
              /\ content = [i \in Inodes |-> IF i = 1 /\ leftover = "stale" THEN Old ELSE "empty"]
              /\ nextInode = IF leftover = "absent" THEN 1 ELSE 2
       ELSE /\ path = 1
            /\ content = [i \in Inodes |-> IF i = 1 THEN CHOOSE h \in Holding : TRUE ELSE "empty"]
            /\ nextInode = 2
  /\ flock = [i \in Inodes |-> IF i = 1 /\ PyHolding # {} THEN CHOOSE h \in PyHolding : TRUE ELSE NoProc]
  /\ stateFile \in ExecVals
  \* A recorded execute stage counts as one start already made.
  /\ launches = IF stateFile = "none" THEN 0 ELSE 1
  /\ pc = [p \in Procs |-> IF p \in Holding THEN "r_load" ELSE "idle"]
  /\ fd = [p \in Procs |-> IF p \in Holding THEN 1 ELSE 0]
  /\ sizePos = [p \in Procs |-> FALSE]
  /\ rd = [p \in Procs |-> 0]
  /\ tries = [p \in Procs |-> 0]
  /\ loc = [p \in Procs |-> "none"]
  /\ wants = [p \in Procs |-> FALSE]

Goto(p, where) == pc' = [pc EXCEPT ![p] = where]

\* Leave without the lock: an error return or an uncaught exception. Any handle closes.
Leave(p) == /\ Goto(p, "exited")
            /\ flock' = Drop(p)

(***************************************************************************)
(* A person, the console or CI runs `ajx run`, with or without             *)
(* --stages execute.                                                       *)
(***************************************************************************)
Start(p) ==
  /\ pc[p] = "idle"
  /\ \E w \in BOOLEAN : wants' = [wants EXCEPT ![p] = w]
  /\ Goto(p, IF p \in GoProcs THEN "g_open" ELSE "y_open")
  /\ UNCHANGED <<path, content, flock, nextInode, stateFile, launches, fd, sizePos, rd, tries, loc>>

(***************************************************************************)
(* Go lock: internal/runner/lock.go AcquireMatrixLock                      *)
(***************************************************************************)
\* os.OpenFile(path, O_RDWR|O_CREATE|O_NOFOLLOW); the loop gives up after 5 rounds.
GoOpen(p) ==
  /\ pc[p] = "g_open"
  /\ IF tries[p] = GoTries
       THEN /\ Leave(p)
            /\ UNCHANGED <<path, content, nextInode, fd, tries>>
       ELSE /\ tries' = [tries EXCEPT ![p] = @ + 1]
            /\ IF path = 0
                 THEN /\ nextInode \in Inodes
                      /\ path' = nextInode
                      /\ content' = [content EXCEPT ![nextInode] = "empty"]
                      /\ nextInode' = nextInode + 1
                      /\ fd' = [fd EXCEPT ![p] = nextInode]
                 ELSE /\ fd' = [fd EXCEPT ![p] = path]
                      /\ UNCHANGED <<path, content, nextInode>>
            /\ Goto(p, "g_flock")
            /\ UNCHANGED flock
  /\ UNCHANGED <<stateFile, launches, sizePos, rd, loc, wants>>

\* syscall.Flock(fd, LOCK_EX|LOCK_NB); on failure: f.Close(), LockedError.
GoFlock(p) ==
  /\ pc[p] = "g_flock"
  /\ IF flock[fd[p]] = NoProc
       THEN /\ flock' = [flock EXCEPT ![fd[p]] = p]
            /\ Goto(p, "g_fstat")
       ELSE Leave(p)
  /\ UNCHANGED <<path, content, nextInode, stateFile, launches, fd, sizePos, rd, tries, loc, wants>>

\* pinned, err := f.Stat(): samples the size of the pinned file.
GoFstat(p) ==
  /\ pc[p] = "g_fstat"
  /\ sizePos' = [sizePos EXCEPT ![p] = content[fd[p]] # "empty"]
  /\ Goto(p, "g_pathstat")
  /\ UNCHANGED <<path, content, flock, nextInode, stateFile, launches, fd, rd, tries, loc, wants>>

\* current, pathErr := os.Stat(path); if !os.SameFile(pinned, current): f.Close(); continue.
GoPathStat(p) ==
  /\ pc[p] = "g_pathstat"
  /\ IF path = fd[p]
       THEN /\ Goto(p, "g_ropen")
            /\ UNCHANGED flock
       ELSE /\ flock' = Drop(p)
            /\ Goto(p, "g_open")
  /\ UNCHANGED <<path, content, nextInode, stateFile, launches, fd, sizePos, rd, tries, loc, wants>>

\* util.ReadMap(path), first half: os.ReadFile opens the name, not the pinned handle.
GoReadOpen(p) ==
  /\ pc[p] = "g_ropen"
  /\ rd' = [rd EXCEPT ![p] = path]
  /\ Goto(p, "g_read")
  /\ UNCHANGED <<path, content, flock, nextInode, stateFile, launches, fd, sizePos, tries, loc, wants>>

\* util.ReadMap(path), second half, then the checks on the record. Only when
\* pinned.Size() > 0: a record from another host (also: no readable record)
\* or a live older ajx without the kernel lock refuses.
GoRead(p) ==
  /\ pc[p] = "g_read"
  /\ LET rec == IF rd[p] = 0 THEN "empty" ELSE content[rd[p]] IN
     IF sizePos[p] /\ (rec = "empty" \/ HoldsWithoutKernel(rec))
       THEN Leave(p)
       ELSE /\ Goto(p, "g_trunc")
            /\ UNCHANGED flock
  /\ UNCHANGED <<path, content, nextInode, stateFile, launches, fd, sizePos, rd, tries, loc, wants>>

\* f.Truncate(0)
GoTruncate(p) ==
  /\ pc[p] = "g_trunc"
  /\ content' = [content EXCEPT ![fd[p]] = "empty"]
  /\ Goto(p, "g_write")
  /\ UNCHANGED <<path, flock, nextInode, stateFile, launches, fd, sizePos, rd, tries, loc, wants>>

\* f.Write(data): pid, host, owner_token.
GoWrite(p) ==
  /\ pc[p] = "g_write"
  /\ content' = [content EXCEPT ![fd[p]] = p]
  /\ Goto(p, "g_recheck")
  /\ UNCHANGED <<path, flock, nextInode, stateFile, launches, fd, sizePos, rd, tries, loc, wants>>

\* The second os.Stat(path) and os.SameFile, after the write: a holder with no
\* kernel lock may have removed the name meanwhile; then f.Close(); continue.
\* Otherwise AcquireMatrixLock returns the handle.
GoRecheck(p) ==
  /\ pc[p] = "g_recheck"
  /\ IF path = fd[p]
       THEN /\ Goto(p, "v_stat")
            /\ UNCHANGED flock
       ELSE /\ flock' = Drop(p)
            /\ Goto(p, "g_open")
  /\ UNCHANGED <<path, content, nextInode, stateFile, launches, fd, sizePos, rd, tries, loc, wants>>

(***************************************************************************)
(* Go: lock.go RunMatrixLocked calls MatrixLock.validate, then          *)
(* matrix.go runMatrixLocked. A failed validate returns, and the deferred  *)
(* Close in matrix.go RunMatrix runs (c_stat).                             *)
(***************************************************************************)
\* validate: l.file.Stat(); os.Stat(l.path); os.SameFile.
GoValidateStat(p) ==
  /\ pc[p] = "v_stat"
  /\ Goto(p, IF path = fd[p] THEN "v_ropen" ELSE "c_stat")
  /\ UNCHANGED <<path, content, flock, nextInode, stateFile, launches, fd, sizePos, rd, tries, loc, wants>>

\* validate: util.ReadMap(l.path), open.
GoValidateOpen(p) ==
  /\ pc[p] = "v_ropen"
  /\ rd' = [rd EXCEPT ![p] = path]
  /\ Goto(p, "v_read")
  /\ UNCHANGED <<path, content, flock, nextInode, stateFile, launches, fd, sizePos, tries, loc, wants>>

\* validate: read; record["owner_token"] != l.token || pid != os.Getpid() refuses.
GoValidateRead(p) ==
  /\ pc[p] = "v_read"
  /\ Goto(p, IF rd[p] # 0 /\ content[rd[p]] = p THEN "r_load" ELSE "c_stat")
  /\ UNCHANGED <<path, content, flock, nextInode, stateFile, launches, fd, sizePos, rd, tries, loc, wants>>

(***************************************************************************)
(* Go release: lock.go MatrixLock.Close                                 *)
(***************************************************************************)
\* Close calls validate: stat and SameFile. A mismatch closes the file and removes nothing.
GoCloseStat(p) ==
  /\ pc[p] = "c_stat"
  /\ IF path = fd[p]
       THEN /\ Goto(p, "c_ropen")
            /\ UNCHANGED flock
       ELSE Leave(p)
  /\ UNCHANGED <<path, content, nextInode, stateFile, launches, fd, sizePos, rd, tries, loc, wants>>

\* Close, validate: util.ReadMap(l.path), open.
GoCloseOpen(p) ==
  /\ pc[p] = "c_ropen"
  /\ rd' = [rd EXCEPT ![p] = path]
  /\ Goto(p, "c_read")
  /\ UNCHANGED <<path, content, flock, nextInode, stateFile, launches, fd, sizePos, tries, loc, wants>>

\* Close, validate: read; another owner's record closes the file and removes nothing.
GoCloseRead(p) ==
  /\ pc[p] = "c_read"
  /\ IF rd[p] # 0 /\ content[rd[p]] = p
       THEN /\ Goto(p, "c_remove")
            /\ UNCHANGED flock
       ELSE Leave(p)
  /\ UNCHANGED <<path, content, nextInode, stateFile, launches, fd, sizePos, rd, tries, loc, wants>>

\* os.Remove(l.path): unlinks whatever the name points at now.
GoCloseRemove(p) ==
  /\ pc[p] = "c_remove"
  /\ path' = 0
  /\ Goto(p, "c_close")
  /\ UNCHANGED <<content, flock, nextInode, stateFile, launches, fd, sizePos, rd, tries, loc, wants>>

\* The deferred l.file.Close(): the flock ends here, after the unlink.
GoCloseFile(p) ==
  /\ pc[p] = "c_close"
  /\ Leave(p)
  /\ UNCHANGED <<path, content, nextInode, stateFile, launches, fd, sizePos, rd, tries, loc, wants>>

(***************************************************************************)
(* Python lock: skills/ajx/lib/ajx/runner.py acquire_lock, release_lock    *)
(***************************************************************************)
\* os.open(path, O_RDWR|O_CREAT|O_NOFOLLOW); the loop gives up after 5 rounds.
PyOpen(p) ==
  /\ pc[p] = "y_open"
  /\ IF tries[p] = PyTries
       THEN /\ Leave(p)
            /\ UNCHANGED <<path, content, nextInode, fd, tries>>
       ELSE /\ tries' = [tries EXCEPT ![p] = @ + 1]
            /\ IF path = 0
                 THEN /\ nextInode \in Inodes
                      /\ path' = nextInode
                      /\ content' = [content EXCEPT ![nextInode] = "empty"]
                      /\ nextInode' = nextInode + 1
                      /\ fd' = [fd EXCEPT ![p] = nextInode]
                 ELSE /\ fd' = [fd EXCEPT ![p] = path]
                      /\ UNCHANGED <<path, content, nextInode>>
            /\ Goto(p, "y_flock")
            /\ UNCHANGED flock
  /\ UNCHANGED <<stateFile, launches, sizePos, rd, loc, wants>>

\* fcntl.flock(fd, LOCK_EX|LOCK_NB); on failure: LockedError, and the
\* `finally` closes the handle. (The record is read there only for the words.)
PyFlock(p) ==
  /\ pc[p] = "y_flock"
  /\ IF flock[fd[p]] = NoProc
       THEN /\ flock' = [flock EXCEPT ![fd[p]] = p]
            /\ Goto(p, "y_fstat")
       ELSE Leave(p)
  /\ UNCHANGED <<path, content, nextInode, stateFile, launches, fd, sizePos, rd, tries, loc, wants>>

\* pinned = os.fstat(fd): samples the size of the pinned file.
PyFstat(p) ==
  /\ pc[p] = "y_fstat"
  /\ sizePos' = [sizePos EXCEPT ![p] = content[fd[p]] # "empty"]
  /\ Goto(p, "y_pathstat")
  /\ UNCHANGED <<path, content, flock, nextInode, stateFile, launches, fd, rd, tries, loc, wants>>

\* os.path.samestat(pinned, os.stat(path)); another file or no file: close and
\* `continue`. An empty file needs no record check.
PyPathStat(p) ==
  /\ pc[p] = "y_pathstat"
  /\ IF path = fd[p]
       THEN /\ Goto(p, IF sizePos[p] THEN "y_ropen" ELSE "y_trunc")
            /\ UNCHANGED flock
       ELSE /\ flock' = Drop(p)
            /\ Goto(p, "y_open")
  /\ UNCHANGED <<path, content, nextInode, stateFile, launches, fd, sizePos, rd, tries, loc, wants>>

\* _lock_record -> util.py read_json: opens the name, not the pinned handle. A
\* missing file reads as no record, which is "another host": LockedError.
PyReadOpen(p) ==
  /\ pc[p] = "y_ropen"
  /\ IF path = 0
       THEN /\ Leave(p)
            /\ UNCHANGED rd
       ELSE /\ rd' = [rd EXCEPT ![p] = path]
            /\ Goto(p, "y_read")
            /\ UNCHANGED flock
  /\ UNCHANGED <<path, content, nextInode, stateFile, launches, fd, sizePos, tries, loc, wants>>

\* _lock_record, then the checks: no readable record or a live older ajx without
\* the kernel lock raises LockedError; every other record is stale.
PyRead(p) ==
  /\ pc[p] = "y_read"
  /\ LET rec == content[rd[p]] IN
     IF rec = "empty" \/ HoldsWithoutKernel(rec)
       THEN Leave(p)
       ELSE /\ Goto(p, "y_trunc")
            /\ UNCHANGED flock
  /\ UNCHANGED <<path, content, nextInode, stateFile, launches, fd, sizePos, rd, tries, loc, wants>>

\* os.ftruncate(fd, 0): the stale record is replaced in place, never unlinked.
PyTruncate(p) ==
  /\ pc[p] = "y_trunc"
  /\ content' = [content EXCEPT ![fd[p]] = "empty"]
  /\ Goto(p, "y_write")
  /\ UNCHANGED <<path, flock, nextInode, stateFile, launches, fd, sizePos, rd, tries, loc, wants>>

\* fh.write(data)
PyWrite(p) ==
  /\ pc[p] = "y_write"
  /\ content' = [content EXCEPT ![fd[p]] = p]
  /\ Goto(p, "y_recheck")
  /\ UNCHANGED <<path, flock, nextInode, stateFile, launches, fd, sizePos, rd, tries, loc, wants>>

\* The second os.path.samestat(pinned, os.stat(path)), after the write: a
\* holder with no kernel lock may have removed the name meanwhile; then close
\* and `continue`. Otherwise the handle stays open in _LOCK_FDS, acquire_lock
\* returns and run_matrix goes on.
PyRecheck(p) ==
  /\ pc[p] = "y_recheck"
  /\ IF path = fd[p]
       THEN /\ Goto(p, "r_load")
            /\ UNCHANGED flock
       ELSE /\ flock' = Drop(p)
            /\ Goto(p, "y_open")
  /\ UNCHANGED <<path, content, nextInode, stateFile, launches, fd, sizePos, rd, tries, loc, wants>>

\* run_matrix `finally: release_lock(lock)`: os.path.samestat(os.fstat(fd),
\* os.stat(path)). Another file or no file under the name: remove nothing.
PyReleaseStat(p) ==
  /\ pc[p] = "y_release"
  /\ Goto(p, IF path = fd[p] THEN "y_unlink" ELSE "y_close")
  /\ UNCHANGED <<path, content, flock, nextInode, stateFile, launches, fd, sizePos, rd, tries, loc, wants>>

\* release_lock: Path(path).unlink(). Removes whatever the name points at now.
PyUnlink(p) ==
  /\ pc[p] = "y_unlink"
  /\ path' = 0
  /\ Goto(p, "y_close")
  /\ UNCHANGED <<content, flock, nextInode, stateFile, launches, fd, sizePos, rd, tries, loc, wants>>

\* release_lock: os.close(fd). The kernel lock ends here, after the unlink.
PyClose(p) ==
  /\ pc[p] = "y_close"
  /\ flock' = Drop(p)
  /\ Goto(p, "y_exit")
  /\ UNCHANGED <<path, content, nextInode, stateFile, launches, fd, sizePos, rd, tries, loc, wants>>

\* An older ajx (before the kernel lock): release_lock was Path(path).unlink()
\* with no ownership check.
OldPyRelease(p) ==
  /\ pc[p] = "o_release"
  /\ path' = 0
  /\ Goto(p, "y_exit")
  /\ UNCHANGED <<content, flock, nextInode, stateFile, launches, fd, sizePos, rd, tries, loc, wants>>

\* run_matrix returns and the Python process ends; only now is its pid dead.
PyExit(p) ==
  /\ pc[p] = "y_exit"
  /\ Leave(p)
  /\ UNCHANGED <<path, content, nextInode, stateFile, launches, fd, sizePos, rd, tries, loc, wants>>

(***************************************************************************)
(* The attempt, in both CLIs.                                              *)
(*   Go:     run.go loadRun; driver.go Run.Go, detectInterrupted, skip; *)
(*           run.go mark, stageExecute                                     *)
(*   Python: runner.py Run.__init__, Run._go, _detect_interrupted, _skip,  *)
(*           mark, stage_execute                                           *)
(* Each write is util.WriteJSON / util.py write_json: a temp file and one  *)
(* rename.                                                                 *)
(***************************************************************************)
Release(p) == IF p \in GoProcs THEN "c_stat" ELSE IF p \in OldHolding THEN "o_release" ELSE "y_release"

\* matrix.go inspectMatrix / runner.py run_matrix, under the lock: a folder whose
\* attempts were made with another plan (task inputs, profiles, cells, or no
\* recorded task inputs) is refused. No attempt is loaded, state.json and the
\* plan stay as they are, and the lock is released.
RefusePlan(p) ==
  /\ pc[p] = "r_load"
  /\ Goto(p, Release(p))
  /\ UNCHANGED <<path, content, flock, nextInode, stateFile, launches, fd, sizePos, rd, tries, loc, wants>>

\* loadRun / Run.__init__: read state.json into memory.
LoadRun(p) ==
  /\ pc[p] = "r_load"
  /\ loc' = [loc EXCEPT ![p] = stateFile]
  /\ Goto(p, "r_detect")
  /\ UNCHANGED <<path, content, flock, nextInode, stateFile, launches, fd, sizePos, rd, tries, wants>>

\* detectInterrupted / _detect_interrupted: an execute found "running" is saved
\* as "interrupted". Go first calls ensureWorkerStopped (processes.go); when
\* that fails, Go returns the error and nothing is launched.
DetectInterrupted(p) ==
  /\ pc[p] = "r_detect"
  /\ IF loc[p] = "running"
       THEN \/ /\ loc' = [loc EXCEPT ![p] = "interrupted"]
               /\ stateFile' = "interrupted"
               /\ Goto(p, "r_request")
            \/ /\ p \in GoProcs
               /\ Goto(p, Release(p))
               /\ UNCHANGED <<loc, stateFile>>
       ELSE /\ Goto(p, "r_request")
            /\ UNCHANGED <<loc, stateFile>>
  /\ UNCHANGED <<path, content, flock, nextInode, launches, fd, sizePos, rd, tries, wants>>

\* Run.Go / _go, the `stages` branch: a finished execute named in --stages
\* is refused (NotRedoable / NOT_REDOABLE); otherwise the named records are
\* deleted and the state is saved.
ExplicitStages(p) ==
  /\ pc[p] = "r_request"
  /\ IF wants[p]
       THEN IF loc[p] \in Final
              THEN /\ Goto(p, Release(p))
                   /\ UNCHANGED <<loc, stateFile>>
              ELSE /\ loc' = [loc EXCEPT ![p] = "none"]
                   /\ stateFile' = "none"
                   /\ Goto(p, "r_skip")
       ELSE /\ Goto(p, "r_skip")
            /\ UNCHANGED <<loc, stateFile>>
  /\ UNCHANGED <<path, content, flock, nextInode, launches, fd, sizePos, rd, tries, wants>>

\* skip / _skip for execute: done, interrupted and error are never run again.
SkipExecute(p) ==
  /\ pc[p] = "r_skip"
  /\ Goto(p, IF loc[p] \in Final THEN Release(p) ELSE "r_mark")
  /\ UNCHANGED <<path, content, flock, nextInode, stateFile, launches, fd, sizePos, rd, tries, loc, wants>>

\* mark("execute", "running"): saved before the worker starts.
MarkRunning(p) ==
  /\ pc[p] = "r_mark"
  /\ loc' = [loc EXCEPT ![p] = "running"]
  /\ stateFile' = "running"
  /\ Goto(p, "r_launch")
  /\ UNCHANGED <<path, content, flock, nextInode, launches, fd, sizePos, rd, tries, wants>>

\* stageExecute calls Harness.Execute / stage_execute: the paid worker starts.
LaunchWorker(p) ==
  /\ pc[p] = "r_launch"
  /\ launches' = launches + 1
  /\ Goto(p, "r_end")
  /\ UNCHANGED <<path, content, flock, nextInode, stateFile, fd, sizePos, rd, tries, loc, wants>>

\* The worker ended: mark done, error or interrupted.
MarkEnded(p) ==
  /\ pc[p] = "r_end"
  /\ \E s \in Final : /\ loc' = [loc EXCEPT ![p] = s]
                      /\ stateFile' = s
  /\ Goto(p, Release(p))
  /\ UNCHANGED <<path, content, flock, nextInode, launches, fd, sizePos, rd, tries, wants>>

(***************************************************************************)
(* A coordinator is killed at any step (kill -9). The kernel ends its      *)
(* flock; files stay as they are. Power loss is not modelled: it can undo   *)
(* a saved state.json.                                                     *)
(***************************************************************************)
Crash(p) ==
  /\ pc[p] \notin Gone
  /\ Goto(p, "crashed")
  /\ flock' = Drop(p)
  /\ UNCHANGED <<path, content, nextInode, stateFile, launches, fd, sizePos, rd, tries, loc, wants>>

AllGone ==
  /\ \A p \in Procs : pc[p] \in Gone
  /\ UNCHANGED vars

\* Every step coordinator p can take by itself, apart from being killed.
\* Keep this list equal to the actions in Next; NoStuck depends on it.
StepOf(p) ==
  \/ Start(p)
  \/ /\ p \in GoProcs
     /\ \/ GoOpen(p) \/ GoFlock(p) \/ GoFstat(p) \/ GoPathStat(p) \/ GoReadOpen(p) \/ GoRead(p)
        \/ GoTruncate(p) \/ GoWrite(p) \/ GoRecheck(p) \/ GoValidateStat(p) \/ GoValidateOpen(p) \/ GoValidateRead(p)
        \/ GoCloseStat(p) \/ GoCloseOpen(p) \/ GoCloseRead(p) \/ GoCloseRemove(p) \/ GoCloseFile(p)
  \/ /\ p \in PyProcs
     /\ \/ PyOpen(p) \/ PyFlock(p) \/ PyFstat(p) \/ PyPathStat(p) \/ PyReadOpen(p) \/ PyRead(p)
        \/ PyTruncate(p) \/ PyWrite(p) \/ PyRecheck(p) \/ PyReleaseStat(p) \/ PyUnlink(p) \/ PyClose(p) \/ OldPyRelease(p)
        \/ PyExit(p)
  \/ RefusePlan(p) \/ LoadRun(p) \/ DetectInterrupted(p) \/ ExplicitStages(p) \/ SkipExecute(p)
  \/ MarkRunning(p) \/ LaunchWorker(p) \/ MarkEnded(p)

Next ==
  \/ \E p \in Procs : Start(p)
  \/ \E p \in Procs : Crash(p)
  \/ \E p \in GoProcs : GoOpen(p)
  \/ \E p \in GoProcs : GoFlock(p)
  \/ \E p \in GoProcs : GoFstat(p)
  \/ \E p \in GoProcs : GoPathStat(p)
  \/ \E p \in GoProcs : GoReadOpen(p)
  \/ \E p \in GoProcs : GoRead(p)
  \/ \E p \in GoProcs : GoTruncate(p)
  \/ \E p \in GoProcs : GoWrite(p)
  \/ \E p \in GoProcs : GoRecheck(p)
  \/ \E p \in GoProcs : GoValidateStat(p)
  \/ \E p \in GoProcs : GoValidateOpen(p)
  \/ \E p \in GoProcs : GoValidateRead(p)
  \/ \E p \in GoProcs : GoCloseStat(p)
  \/ \E p \in GoProcs : GoCloseOpen(p)
  \/ \E p \in GoProcs : GoCloseRead(p)
  \/ \E p \in GoProcs : GoCloseRemove(p)
  \/ \E p \in GoProcs : GoCloseFile(p)
  \/ \E p \in PyProcs : PyOpen(p)
  \/ \E p \in PyProcs : PyFlock(p)
  \/ \E p \in PyProcs : PyFstat(p)
  \/ \E p \in PyProcs : PyPathStat(p)
  \/ \E p \in PyProcs : PyReadOpen(p)
  \/ \E p \in PyProcs : PyRead(p)
  \/ \E p \in PyProcs : PyTruncate(p)
  \/ \E p \in PyProcs : PyWrite(p)
  \/ \E p \in PyProcs : PyRecheck(p)
  \/ \E p \in PyProcs : PyReleaseStat(p)
  \/ \E p \in PyProcs : PyUnlink(p)
  \/ \E p \in PyProcs : PyClose(p)
  \/ \E p \in PyProcs : OldPyRelease(p)
  \/ \E p \in PyProcs : PyExit(p)
  \/ \E p \in Procs : RefusePlan(p)
  \/ \E p \in Procs : LoadRun(p)
  \/ \E p \in Procs : DetectInterrupted(p)
  \/ \E p \in Procs : ExplicitStages(p)
  \/ \E p \in Procs : SkipExecute(p)
  \/ \E p \in Procs : MarkRunning(p)
  \/ \E p \in Procs : LaunchWorker(p)
  \/ \E p \in Procs : MarkEnded(p)
  \/ AllGone

Spec == Init /\ [][Next]_vars

(***************************************************************************)
(* The rules                                                               *)
(***************************************************************************)
\* Never two coordinators inside one matrix at the same time.
OneCoordinator == Cardinality({p \in Procs : pc[p] \in RunPcs}) <= 1

\* Weaker form: never two coordinators running the attempt. A Go coordinator
\* counts only once RunMatrixLocked has validated its lock.
OneRunning == Cardinality({p \in Procs : pc[p] \in RunPcs \ {"v_stat", "v_ropen", "v_read"}}) <= 1

\* The paid worker of one attempt is started at most once, whatever crashed.
LaunchAtMostOnce == launches <= 1

\* The bound on lock files is never the reason a step could not happen.
InodeBoundNotHit == nextInode <= MaxInodes

\* The model itself is whole: a coordinator that is not finished can always
\* take a next step. A wrong label in the model would otherwise hide every
\* behaviour after it, and the rules would hold for no reason.
NoStuck == \A p \in Procs : pc[p] \in {"exited", "crashed"} \/ ENABLED StepOf(p)

AllPcs == Gone \cup RunPcs \cup
          {"g_open", "g_flock", "g_fstat", "g_pathstat", "g_ropen", "g_read", "g_trunc", "g_write", "g_recheck",
           "c_stat", "c_ropen", "c_read", "c_remove", "c_close",
           "y_open", "y_flock", "y_fstat", "y_pathstat", "y_ropen", "y_read", "y_trunc", "y_write", "y_recheck",
           "y_release", "y_unlink", "y_close", "o_release", "y_exit"}

TypeOK ==
  /\ pc \in [Procs -> AllPcs]
  /\ fd \in [Procs -> 0..MaxInodes]
  /\ rd \in [Procs -> 0..MaxInodes]
  /\ sizePos \in [Procs -> BOOLEAN]
  /\ tries \in [Procs -> 0..GoTries]
  /\ path \in 0..MaxInodes
  /\ content \in [Inodes -> {"empty", Old} \cup Procs]
  /\ flock \in [Inodes -> Procs \cup {NoProc}]
  /\ nextInode \in 1..(MaxInodes + 1)
  /\ stateFile \in ExecVals
  /\ launches \in 0..(Cardinality(Procs) + 1)
  /\ loc \in [Procs -> ExecVals]
  /\ wants \in [Procs -> BOOLEAN]
=============================================================================
