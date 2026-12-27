"""A Python `ajx run` always ends, and leaves no worker behind.

Two faults are pinned here. With `parallel` above 1 a stop reached the main thread only, so the
workers of the pool threads ran on and the lock was dropped beside them. And a child that still held
the worker's output or input after the worker ended made the run wait for ever. Every test finds
what it started by pid, has its own time limit, and stops its own leftovers."""

import json
import os
import signal
import subprocess
import sys
import tempfile
import threading
import time
import unittest
from pathlib import Path
from unittest import mock

sys.path.insert(0, str(Path(__file__).resolve().parent))
import _guard  # noqa: E402,F401

from ajx import environments, outsearch, runner, spec as specmod, util, worker_owner  # noqa: E402
from ajx.util import run_streaming  # noqa: E402

AJX = Path(__file__).resolve().parents[1] / "bin" / "ajx"
LIMIT = 60  # seconds a test waits before it calls the run hung

# A stand-in worker. It records its pid, then acts by mode. A child it starts records its pid too.
WORKER = r'''
import os, signal, subprocess, sys, time
mode, pids = sys.argv[1], sys.argv[2]
def note(pid):
    with open(pids, "a") as fh:
        fh.write(f"{pid}\n")
note(os.getpid())
def child(code, own_session=False, **kw):
    note(subprocess.Popen([sys.executable, "-c", code], start_new_session=own_session, **kw).pid)
SLEEP = "import time; time.sleep(600)"
if mode == "sleep":
    print("started", flush=True)
    time.sleep(600)
elif mode == "ignore-term":
    signal.signal(signal.SIGTERM, signal.SIG_IGN)
    print("started", flush=True)
    time.sleep(600)
elif mode in ("holder", "own-session-holder"):       # a server left for the checks holds stdout and stdin
    child(SLEEP, own_session=mode == "own-session-holder")
    print("done", flush=True)
elif mode == "holder-then-sleep":                    # the worker never ends by itself
    child(SLEEP, own_session=True)
    print("started", flush=True)
    time.sleep(600)
elif mode == "talker":                               # the left server keeps writing to the worker's output
    child("import sys, time\nwhile True:\n    print('tick', flush=True); time.sleep(0.05)")
    print("done", flush=True)
elif mode in ("burst", "burst-holder"):              # one full pipe of output, its last line without an end
    if mode == "burst-holder":
        child(SLEEP, own_session=True)
    os.write(1, b"".join(b"%d\n" % n for n in range(11000)) + b"the last words")
    open(pids + ".written", "w").close()
    time.sleep(600)
elif mode == "stop-and-end":                         # asks for the stop, and ends by itself at once
    child(SLEEP, stdin=subprocess.DEVNULL, stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL)
    os.kill(os.getppid(), signal.SIGINT)
    time.sleep(float(sys.argv[3]))
elif mode == "holder-no-end":
    child(SLEEP, own_session=True)
    os.write(1, b"one\nno end")
elif mode == "text":
    sys.stdout.buffer.write(b"one\r\ntwo \xff bad\nlast")
'''


def _alive(pid):
    """True while the process runs; a process that ended and waits to be collected does not count."""
    try:
        os.kill(pid, 0)
    except ProcessLookupError:
        return False
    except PermissionError:
        return True
    try:
        state = subprocess.run(["ps", "-o", "stat=", "-p", str(pid)], capture_output=True, text=True).stdout.strip()
    except OSError:
        return True
    return bool(state) and not state.startswith("Z")


def _pids(path):
    return [int(line) for line in Path(path).read_text().split()] if Path(path).exists() else []


def _gone(pids, within=10.0):
    """The pids still running after `within` seconds."""
    deadline = time.monotonic() + within
    while time.monotonic() < deadline and any(_alive(p) for p in pids):
        time.sleep(0.1)
    return [p for p in pids if _alive(p)]


def _stop_own(pids):
    """Stop what this test started, by pid, and only while it still runs."""
    for pid in pids:
        if _alive(pid):
            try:
                os.kill(pid, signal.SIGKILL)
            except (ProcessLookupError, PermissionError):
                pass


class StreamingNeverWaitsForEverTest(unittest.TestCase):
    def setUp(self):
        holder = tempfile.TemporaryDirectory()
        self.addCleanup(holder.cleanup)
        self.tmp = Path(os.path.realpath(holder.name))
        self.pids = self.tmp / "pids"
        (self.tmp / "worker.py").write_text(WORKER)
        self.addCleanup(_stop_own_file, self.pids)

    def stream(self, mode, **options):
        """run_streaming in a thread with a time limit: a hang fails the test and does not hang the suite."""
        box = {}

        def call():
            try:
                box["result"] = run_streaming([sys.executable, str(self.tmp / "worker.py"), mode, str(self.pids)],
                                              self.tmp, self.tmp / "out.jsonl", self.tmp / "err.txt", **options)
            except BaseException as problem:  # noqa: BLE001
                box["error"] = problem

        thread = threading.Thread(target=call, daemon=True)
        started = time.monotonic()
        thread.start()
        thread.join(LIMIT)
        if thread.is_alive():
            _stop_own(_pids(self.pids))  # the holder is what the hung call waits on
            thread.join(10)
            self.fail(f"run_streaming still waited after {LIMIT} s (mode {mode})")
        if "error" in box:
            raise box["error"]
        box["result"]["took"] = time.monotonic() - started
        return box["result"]

    def lines(self):
        return [json.loads(row)["line"] for row in (self.tmp / "out.jsonl").read_text().splitlines()]

    def test_execute_goes_on_when_a_left_server_holds_the_output_and_keeps_it_alive(self):
        result = self.stream("holder", timeout=300, grace=0.3, reap_after_exit=False)
        self.assertEqual((result["exit_code"], result["timed_out"]), (0, False))
        self.assertEqual(self.lines(), ["done"])
        worker, server = _pids(self.pids)
        self.assertTrue(_alive(server), "the server left for the checks must stay up until teardown")
        os.killpg(result["pid"], signal.SIGKILL)
        self.assertEqual(_gone([worker, server]), [])

    def test_a_left_server_that_keeps_writing_is_not_cut_off_before_teardown(self):
        result = self.stream("talker", timeout=300, grace=0.3, reap_after_exit=False)
        _, server = _pids(self.pids)
        time.sleep(1.0)  # many writes after ajx went on: a closed pipe would end the server here
        self.assertTrue(_alive(server), "the server must not lose its output while the checks run")
        os.killpg(result["pid"], signal.SIGKILL)
        self.assertEqual(_gone([server]), [])

    def test_narrate_goes_on_and_reaps_the_group_when_a_child_holds_the_output(self):
        result = self.stream("holder", timeout=300, grace=0.3)
        self.assertEqual(result["exit_code"], 0)
        self.assertEqual(_gone(_pids(self.pids)), [])

    def test_a_child_in_its_own_session_that_holds_the_output_does_not_hang_the_stage(self):
        result = self.stream("own-session-holder", timeout=300, grace=0.3)
        self.assertEqual((result["exit_code"], result["timed_out"]), (0, False))
        self.assertLess(result["took"], 30)

    def test_the_time_limit_holds_while_another_process_holds_the_output(self):
        result = self.stream("holder-then-sleep", timeout=1, grace=0.3)
        self.assertTrue(result["timed_out"])
        self.assertLess(result["took"], 30)
        self.assertEqual(_gone(_pids(self.pids)[:1]), [])

    def test_a_prompt_nobody_reads_does_not_hang_the_stage(self):
        result = self.stream("own-session-holder", timeout=300, grace=0.3, stdin_data="x" * 2_000_000)
        self.assertEqual(result["exit_code"], 0)
        self.assertLess(result["took"], 30)

    def test_output_text_is_recorded_as_before(self):
        self.stream("text", timeout=300, grace=0.3)
        self.assertEqual(self.lines(), ["one", "two \ufffd bad", "last"])

    def test_a_stop_asked_from_another_thread_ends_the_worker_and_its_group(self):
        util.clear_stop()
        self.addCleanup(util.clear_stop)
        timer = threading.Timer(1.0, util.request_stop)
        self.addCleanup(util.clear_stop)  # runs after the cancel below: a late stop must not reach another test
        self.addCleanup(timer.join)
        self.addCleanup(timer.cancel)
        timer.start()
        with self.assertRaises(KeyboardInterrupt):
            self.stream("holder-then-sleep", timeout=300, grace=0.3)
        self.assertEqual(_gone(_pids(self.pids)[:1]), [])


    # A busy machine: the reader comes to the output late. The stop must wait for it.
    BURST = [str(n) for n in range(11000)] + ["the last words"]

    def stopped_after_the_burst(self, mode, stop, late=0.5, grace=3.0):
        real = os.read

        def slow(fd, size):
            if size == 65536:  # only run_streaming's reader
                time.sleep(late)
            return real(fd, size)

        def stop_when_written():
            deadline = time.monotonic() + LIMIT
            while not Path(f"{self.pids}.written").exists() and time.monotonic() < deadline:
                time.sleep(0.002)
            self.stopped = time.monotonic()
            stop()

        stopper = threading.Thread(target=stop_when_written, daemon=True)
        self.addCleanup(stopper.join, LIMIT)
        stopper.start()
        with mock.patch.object(util.os, "read", slow), self.assertRaises(KeyboardInterrupt):
            run_streaming([sys.executable, str(self.tmp / "worker.py"), mode, str(self.pids)], self.tmp,
                          self.tmp / "out.jsonl", self.tmp / "err.txt", timeout=300, grace=grace)
        self.assertEqual(_gone(_pids(self.pids)[:1]), [])
        return time.monotonic() - self.stopped

    def test_all_the_worker_wrote_before_a_stop_is_recorded(self):
        self.addCleanup(signal.signal, signal.SIGINT, signal.signal(signal.SIGINT, signal.default_int_handler))

        def ctrl_c(times):
            for _ in range(times):
                os.kill(os.getpid(), signal.SIGINT)
                time.sleep(0.15)

        for times in (1, 3):  # a further Ctrl-C comes while ajx waits for the reader
            with self.subTest(times=times):
                self.stopped_after_the_burst("burst", lambda: ctrl_c(times))
                self.assertEqual(self.lines(), self.BURST)
                Path(f"{self.pids}.written").unlink()
                self.pids.unlink()

    def test_a_stop_while_the_worker_is_being_started_ends_it_and_keeps_its_output(self):
        self.addCleanup(signal.signal, signal.SIGINT, signal.signal(signal.SIGINT, signal.default_int_handler))
        real, written = subprocess.Popen, Path(f"{self.pids}.written")

        def slow_launch(*args, **options):
            made = real(*args, **options)
            deadline = time.monotonic() + LIMIT
            while not written.exists() and time.monotonic() < deadline:
                time.sleep(0.01)
            time.sleep(0.3)  # the stop lands here: the worker runs, and its launch has not returned
            return made

        with mock.patch.object(util.subprocess, "Popen", side_effect=slow_launch):
            self.stopped_after_the_burst("burst", lambda: os.kill(os.getpid(), signal.SIGINT), late=0)
        self.assertEqual(self.lines(), self.BURST)

    def test_a_stop_just_as_the_worker_ends_leaves_no_server_of_it(self):
        self.addCleanup(signal.signal, signal.SIGINT, signal.signal(signal.SIGINT, signal.default_int_handler))
        for lag in ("0", "0.01", "0.02", "0.04"):
            with self.subTest(lag=lag), self.assertRaises(KeyboardInterrupt):
                run_streaming([sys.executable, str(self.tmp / "worker.py"), "stop-and-end", str(self.pids), lag],
                              self.tmp, self.tmp / "out.jsonl", self.tmp / "err.txt", timeout=300,
                              reap_after_exit=False)
        self.assertEqual(len(_pids(self.pids)), 8)
        self.assertEqual(_gone(_pids(self.pids)), [])

    def test_a_stop_during_a_launch_that_fails_is_still_a_stop(self):
        self.addCleanup(signal.signal, signal.SIGINT, signal.signal(signal.SIGINT, signal.default_int_handler))

        def fails(*args, **options):
            os.kill(os.getpid(), signal.SIGINT)
            raise FileNotFoundError("no such program")

        with mock.patch.object(util.subprocess, "Popen", side_effect=fails), self.assertRaises(KeyboardInterrupt):
            run_streaming(["x"], self.tmp, self.tmp / "out.jsonl", self.tmp / "err.txt", timeout=300)

    def test_all_the_worker_wrote_before_a_stop_of_a_parallel_run_is_recorded(self):
        util.clear_stop()
        self.addCleanup(util.clear_stop)
        box = []
        thread = threading.Thread(target=lambda: box.append(self.stopped_after_the_burst("burst", util.request_stop)))
        thread.start()
        thread.join(LIMIT)
        self.assertEqual(len(box), 1, "the stop did not end")
        self.assertEqual(self.lines(), self.BURST)

    def test_a_stop_does_not_wait_longer_than_the_grace_for_a_child_that_holds_the_output(self):
        self.addCleanup(signal.signal, signal.SIGINT, signal.signal(signal.SIGINT, signal.default_int_handler))
        took = self.stopped_after_the_burst("burst-holder", lambda: os.kill(os.getpid(), signal.SIGINT), late=0, grace=1.0)
        self.assertLess(took, 10)
        self.assertEqual(self.lines(), self.BURST)

    def test_a_last_line_without_an_end_is_recorded_while_a_child_holds_the_output(self):
        self.stream("holder-no-end", timeout=300, grace=0.3, reap_after_exit=False)
        self.assertEqual(self.lines(), ["one", "no end"])


class StopInsideSubprocessTest(unittest.TestCase):
    """A Ctrl-C can land just after Popen took its own lock, which then stays taken. Every later wait() of that
    process would hang for ever; ajx's clean-up must not."""

    def setUp(self):
        test, self.fired = self, 0

        class Lock:
            def __init__(self, real):
                self.real, self.release = real, real.release

            def acquire(self, blocking=True):
                got = self.real.acquire(blocking, -1 if not blocking else 20)
                if not blocking and got and not test.fired:
                    test.fired += 1
                    raise KeyboardInterrupt
                return got

            def __enter__(self):
                test.assertTrue(self.acquire(), "waits for ever for the lock")

            def __exit__(self, *_):
                self.release()

        class Popen(subprocess.Popen):
            def __init__(self, *args, **kwargs):
                super().__init__(*args, **kwargs)
                self._waitpid_lock = Lock(self._waitpid_lock)

        self.enterContext(mock.patch.object(subprocess, "Popen", Popen))
        self.addCleanup(lambda: self.assertEqual(self.fired, 1, "the stop never landed: this test proves nothing"))

    def in_time(self, fn, *args):
        """fn in a thread of its own, so that a hang fails the test."""
        ended = []
        thread = threading.Thread(target=lambda: ended.append(fn(*args)), daemon=True)
        thread.start()
        thread.join(15)
        self.assertTrue(ended, "hangs")

    def test_a_command_of_an_environment(self):
        def run():
            with self.assertRaises(KeyboardInterrupt):
                environments._tail_process(["/bin/sh", "-c", "sleep 60"], "/", 30, dict(os.environ))
            return True
        self.in_time(run)

    def test_a_docker_command(self):
        def run():
            with self.assertRaises(KeyboardInterrupt):
                environments._run_docker(["/bin/sh", "-c", "exec >&- 2>&-; sleep 60"], timeout=30, grace=0, watch=True)
            return True
        self.in_time(run)

    def test_a_search_in_the_output(self):
        def run():
            with self.assertRaises(KeyboardInterrupt), outsearch.OutputSearch("(a+)+b", 9) as search:
                search.feed(b"a" * 9000)
                search.found()
            return True
        self.in_time(run)

    def test_a_stop_just_after_the_search_took_its_own_lock(self):
        self.fired = 1  # the other lock is not meant here

        def run():
            with self.assertRaises(KeyboardInterrupt), outsearch.OutputSearch("(a+)+b", 9) as search:
                real = search.busy
                search.busy = mock.MagicMock(wraps=real, __enter__=lambda _: real.__enter__())
                search.busy.acquire.side_effect = [KeyboardInterrupt, False]
                real.acquire()  # it was taken when the stop landed
                search.found()
            return True
        self.in_time(run)

    def test_the_owner_of_a_worker(self):
        with tempfile.TemporaryDirectory() as tmp:
            record = Path(tmp) / "execute.process.json"
            run_streaming(["/bin/sh", "-c", "true"], tmp, Path(tmp) / "out", Path(tmp) / "err", 30, record=record)
            with self.assertRaises(KeyboardInterrupt):
                worker_owner.stop_recorded(record)
            self.in_time(lambda: worker_owner.stop_recorded(record) in (True, False))
            self.assertTrue(json.loads(record.read_text())["stopped"])


class LateLimitTest(unittest.TestCase):
    def test_the_time_limit_does_not_hit_a_worker_that_has_ended(self):
        with tempfile.TemporaryDirectory() as tmp:
            tmp = Path(tmp)
            code = ("import subprocess; p = subprocess.Popen(['sleep', '60'], start_new_session=True); "
                    "open('pid', 'w').write(str(p.pid))")
            try:
                result = run_streaming([sys.executable, "-c", code], tmp, tmp / "o", tmp / "e", 1.5, grace=2.0)
            finally:
                _stop_own(_pids(tmp / "pid"))
            self.assertEqual((result["exit_code"], result["timed_out"]), (0, False))


def _stop_own_file(path):
    _stop_own(_pids(path))


def _trial(folder, pids, *, parallel, cells, mode="sleep", repetitions=1, extra=""):
    (folder / "worker.py").write_text(WORKER)
    (folder / "task-prompt.md").write_text("x\n")
    body = (f'[trial]\nid = "t"\nproduct = "p"\nparallel = {parallel}\nrepetitions = {repetitions}\n'
            f'timeout_seconds = 300\nworkspace_root = "{folder}/ws"\n[task]\nprompt_file = "task-prompt.md"\n'
            f'[adapters.standin]\nexecute = ["{sys.executable}", "{folder}/worker.py", "{mode}", "{pids}"]\n'
            f'[[verify]]\nrun = "echo verify >> {folder}/later-stages"\n'
            f'[[teardown]]\nrun = "echo teardown >> {folder}/teardown-ran"\n{extra}')
    for n in range(cells):
        body += f'[[cells]]\nid = "c{n}"\nharness = "standin"\n'
    (folder / "trial.toml").write_text(body)
    return folder / "trial.toml"


@unittest.skipUnless(hasattr(signal, "SIGHUP"), "needs POSIX signals")
class ParallelStopTest(unittest.TestCase):
    def setUp(self):
        holder = tempfile.TemporaryDirectory()
        self.addCleanup(holder.cleanup)
        self.tmp = Path(os.path.realpath(holder.name))
        self.pids = self.tmp / "pids"
        self.use(self.tmp)
        # The reporter's program: a fake of this test's own that records each call and fails at once.
        fake = self.tmp / "bin" / "claude"
        fake.parent.mkdir()
        fake.write_text(f'#!/bin/sh\n[ "$*" = "--version" ] && {{ echo "0.0.0 (fake)"; exit 0; }}\n'
                        f'echo call >> "{self.tmp}/reporter-calls"\nexit 1\n')
        fake.chmod(0o755)
        self.env = {**os.environ, "PATH": f"{fake.parent}{os.pathsep}{os.environ['PATH']}"}

    def use(self, folder):
        self.folder, self.pids, self.out = folder, folder / "pids", folder / "ajx-reports" / "p" / "t"
        self.addCleanup(_stop_own_file, self.pids)

    def start(self, trial):
        proc = subprocess.Popen([sys.executable, "-I", str(AJX), "run", str(trial), "--no-synthesis"],
                                cwd=self.folder, stdout=subprocess.PIPE, stderr=subprocess.PIPE, text=True,
                                start_new_session=True, env=self.env)
        self.addCleanup(lambda: proc.poll() is None and proc.kill())
        return proc

    def wait_workers(self, count):
        deadline = time.monotonic() + LIMIT
        while len(_pids(self.pids)) < count:
            self.assertLess(time.monotonic(), deadline, "the workers did not start")
            time.sleep(0.05)
        time.sleep(0.5)
        return _pids(self.pids)

    def finish(self, proc):
        """The run's exit code and output; a run that does not end is stopped by pid and fails."""
        try:
            out, err = proc.communicate(timeout=LIMIT)
        except subprocess.TimeoutExpired:
            proc.kill()
            proc.communicate()
            self.fail(f"ajx run did not end within {LIMIT} s of the stop")
        return proc.returncode, out, err

    def stages(self, run_id):
        state = json.loads((self.out / "runs" / run_id / "state.json").read_text())
        return {name: record.get("status") for name, record in state.get("stages", {}).items()}

    def started(self):
        """The attempts whose worker was started (the plan's order is not the cells' order)."""
        return sorted(folder.name for folder in (self.out / "runs").iterdir()
                      if (folder / "state.json").exists() and "execute" in self.stages(folder.name))

    def assert_stopped(self, proc, workers, started, message=1):
        code, out, err = self.finish(proc)
        # Checked at once: ajx may not exit, nor drop the lock, while a worker it started still runs.
        left = [p for p in workers if _alive(p)]
        self.assertEqual(left, [], f"workers left running after the stop\n{out}\n{err}")
        self.assertEqual(code, 130, err)
        self.assertNotIn("Traceback", err)
        self.assertEqual(err.count("ajx: interrupted."), message, err)
        self.assertFalse((self.out / ".lock").exists())
        self.assertFalse((self.folder / "later-stages").exists(), "a check ran after the stop")
        self.assertFalse((self.tmp / "reporter-calls").exists(), "the reporter was started after the stop")
        self.assertEqual(len(self.started()), started, self.started())
        for run_id in self.started():
            stages = self.stages(run_id)
            self.assertEqual((stages.get("execute"), stages.get("teardown"), stages.get("archive")),
                             ("interrupted", "done", "done"), f"{run_id}: {stages}")
        return out, err

    def test_one_signal_stops_every_worker_of_a_parallel_run(self):
        for name in ("SIGINT", "SIGTERM", "SIGHUP"):
            with self.subTest(signal=name):
                folder = self.tmp / name
                folder.mkdir()
                self.use(folder)
                proc = self.start(_trial(folder, self.pids, parallel=2, cells=3))
                workers = self.wait_workers(2)
                proc.send_signal(getattr(signal, name))
                # A hangup means the terminal is gone: the cleanup is the same, with nowhere to print.
                self.assert_stopped(proc, workers, 2, message=0 if name == "SIGHUP" else 1)
                self.assertEqual(len(_pids(self.pids)), 2, "the attempt that waited its turn must not start")
                self.assertEqual((folder / "teardown-ran").read_text().count("teardown"), 2)

    def stop_in_setup(self, setup, began="ws/**/setup-began"):
        proc = self.start(_trial(self.tmp, self.pids, parallel=2, cells=2, extra=setup))
        deadline = time.monotonic() + LIMIT
        while len(list(self.tmp.glob(began))) < 2:
            self.assertLess(time.monotonic(), deadline, "the setup commands did not start")
            time.sleep(0.05)
        proc.send_signal(signal.SIGTERM)
        code, out, err = self.finish(proc)
        self.assertEqual(code, 130, err)
        self.assertNotIn("Traceback", err)
        self.assertEqual(_pids(self.pids), [], "no worker may start after the stop")
        self.assertFalse((self.out / ".lock").exists())
        self.assertFalse((self.tmp / "later-stages").exists(), "a check ran after the stop")
        return [json.loads((self.out / "runs" / run_id / "state.json").read_text()) for run_id in ("c0-r1", "c1-r1")]

    def test_a_stop_while_attempts_prepare_starts_no_worker_and_still_tears_down(self):
        # After setup ajx asks each tool for its version: a slow one of this test's own holds both
        # attempts late in prepare. The stop ends it.
        probe = self.tmp / "bin" / "uv"
        probe.write_text(f'#!/bin/sh\n: > "{self.tmp}/probe-began-$$"\nsleep 30\necho "uv 0 (fake)"\n')
        probe.chmod(0o755)
        began = time.monotonic()
        states = self.stop_in_setup('[[setup]]\nrun = "true"\n', began="probe-began-*")
        self.assertLess(time.monotonic() - began, 20, "the stop waited for a version command")
        self.assert_torn_down_and_not_resumed(states)

    def test_a_stop_between_prepare_and_the_worker_starts_no_worker(self):
        spec = specmod.load(_trial(self.tmp, self.pids, parallel=2, cells=2))
        runs = [runner.Run(spec, cell, 1, lambda text: None) for cell in spec["cells"]]
        ready = threading.Barrier(2)
        for run in runs:
            def prepare(stage=run.stage_prepare):
                stage()
                ready.wait(LIMIT)
                util.request_stop()
            run.stage_prepare = prepare
        with self.assertRaises(KeyboardInterrupt):
            runner._go_parallel(runs, 2, None, False)
        for run in runs:
            self.assertIn("before the worker started", run.state["stages"]["prepare"]["note"])
        self.assert_torn_down_and_not_resumed([run.state for run in runs])

    def test_a_stop_that_cuts_a_setup_command_short_still_tears_down(self):
        began = time.monotonic()
        states = self.stop_in_setup('[[setup]]\nrun = "mkdir b; touch -t 0102030405 .; echo setup >> b/setup-began; sleep 55 | cat"\n')
        self.assertLess(time.monotonic() - began, 40, "the stop waited for the setup command")
        self.assert_torn_down_and_not_resumed(states)

    def test_a_stop_in_a_setup_asks_before_the_teardown_and_its_last_words_say_so(self):
        proc = self.start(_trial(self.tmp, self.pids, parallel=2, cells=2, extra='[[setup]]\nrun = "echo setup >> setup-began; sleep 55 | cat"\n'))
        deadline = time.monotonic() + LIMIT
        while len(list(self.tmp.glob("ws/**/setup-began"))) < 2:
            self.assertLess(time.monotonic(), deadline, "the setup commands did not start")
            time.sleep(0.05)
        proc.send_signal(signal.SIGINT)
        code, out, _ = self.finish(proc)
        self.assertEqual((code, (self.tmp / "teardown-ran").exists()), (130, False))
        for attempt in ("c0-r1", "c1-r1"):
            said = [line for line in out.splitlines() if f"[{attempt}] what its [[setup]] commands had started can still be there" in line]
            self.assertEqual(len(said), 1, out)
            self.assertIn(f"`touch -t 0102030405 ", said[0])
            self.assertIn(f"`ajx run <trial> --runs {attempt} --stages teardown,render`", said[0])

    def test_a_stop_that_cuts_the_setup_of_a_single_run_short_tears_down_too(self):
        proc = self.start(_trial(self.tmp, self.pids, parallel=1, cells=1,
                                 extra='[[setup]]\nrun = "mkdir b; touch -t 0102030405 .; echo setup >> b/setup-began; sleep 55 | cat"\n'))
        deadline = time.monotonic() + LIMIT
        while not list(self.tmp.glob("ws/**/setup-began")):
            self.assertLess(time.monotonic(), deadline, "the setup command did not start")
            time.sleep(0.05)
        proc.send_signal(signal.SIGTERM)
        self.assertEqual(self.finish(proc)[0], 130)
        stages = self.stages("c0-r1")
        self.assertEqual((stages.get("prepare"), stages.get("execute"), stages.get("teardown"), stages.get("archive")),
                         ("interrupted", None, "done", "done"), stages)
        self.assertEqual((self.tmp / "teardown-ran").read_text().count("teardown"), 1)

    def assert_torn_down_and_not_resumed(self, states):
        for state in states:
            stages = {name: record.get("status") for name, record in state["stages"].items()}
            self.assertEqual((stages.get("prepare"), stages.get("execute"), stages.get("teardown")),
                             ("interrupted", None, "done"), stages)
            self.assertNotIn("execute", state, "an execute that never started must not be recorded")
        self.assertEqual((self.tmp / "teardown-ran").read_text().count("teardown"), 2,
                         "what setup made must be torn down")
        # A rerun runs no check and no report for a task that never ran, and starts no worker.
        code, out, err = self.finish(self.start(self.tmp / "trial.toml"))
        self.assertNotIn("Traceback", err)
        self.assertEqual(_pids(self.pids), [])
        self.assertFalse((self.tmp / "later-stages").exists(), "a check ran for a task that never ran")
        self.assertFalse((self.tmp / "reporter-calls").exists(), "the reporter was called for a task that never ran")
        self.assertEqual((self.tmp / "teardown-ran").read_text().count("teardown"), 2)

    def test_a_stop_during_setup_starts_no_further_setup_command(self):
        setup = ('[[setup]]\nrun = "echo setup >> setup-began; sleep 3"\n'
                 f'[[setup]]\nrun = "echo second >> {self.tmp}/second-setup"\n')
        for state in self.stop_in_setup(setup):
            self.assertEqual(state["stages"]["prepare"]["status"], "interrupted")
            self.assertNotIn("execute", state["stages"])
        self.assertFalse((self.tmp / "second-setup").exists(), "a setup command started after the stop")

    def test_one_signal_stops_both_repetitions_of_one_cell(self):
        proc = self.start(_trial(self.tmp, self.pids, parallel=2, cells=1, repetitions=2))
        workers = self.wait_workers(2)
        proc.send_signal(signal.SIGINT)
        self.assert_stopped(proc, workers, 2)

    def test_more_signals_end_the_same_way_with_no_traceback(self):
        slow = '[[teardown]]\nrun = "sleep 2"\n'
        proc = self.start(_trial(self.tmp, self.pids, parallel=3, cells=3, mode="ignore-term", extra=slow))
        workers = self.wait_workers(3)
        for _ in range(3):
            proc.send_signal(signal.SIGINT)
            time.sleep(0.4)
        self.assert_stopped(proc, workers, 3)

    def test_a_rerun_after_a_stop_finds_no_worker_and_starts_none(self):
        trial = _trial(self.tmp, self.pids, parallel=2, cells=2)
        proc = self.start(trial)
        workers = self.wait_workers(2)
        proc.send_signal(signal.SIGTERM)
        self.assert_stopped(proc, workers, 2)
        code, out, err = self.finish(self.start(trial))
        self.assertNotIn("Traceback", err)
        self.assertEqual(_pids(self.pids), workers, "a stopped task is never run again")
        for run_id in ("c0-r1", "c1-r1"):
            self.assertEqual(self.stages(run_id).get("execute"), "interrupted")
        status = subprocess.run([sys.executable, "-I", str(AJX), "status", str(trial)], capture_output=True,
                                text=True, timeout=LIMIT)
        self.assertEqual(status.stdout.count(" INT "), 2, status.stdout)
        self.assertNotIn(" run ", status.stdout)

    def test_a_parallel_run_ends_when_left_servers_hold_the_output(self):
        proc = self.start(_trial(self.tmp, self.pids, parallel=2, cells=2, mode="holder"))
        code, out, err = self.finish(proc)
        self.assertNotIn("Traceback", err)
        self.assertEqual((self.tmp / "later-stages").read_text().count("verify"), 2)
        self.assertEqual(_gone(_pids(self.pids)), [], "teardown reaps the servers left for the checks")


if __name__ == "__main__":
    unittest.main()
