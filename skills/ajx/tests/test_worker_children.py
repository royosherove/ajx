"""No process that descends from the worker outlives the attempt, and no other process is touched.

The worker is a stand-in that starts children in the ways tools do: a session of its own, nohup, a
double fork, a cleared environment, a child that ignores TERM. Everything is found by the pid it wrote
down itself, and every test stops its own leftovers by pid."""

import json
import os
import signal
import subprocess
import sys
import tempfile
import threading
import time
import unittest
from concurrent.futures import ThreadPoolExecutor
from pathlib import Path
from unittest import mock

sys.path.insert(0, str(Path(__file__).resolve().parent))
import _guard  # noqa: E402,F401
from test_worker_stop import _alive, _gone, _pids, _stop_own_file, _trial  # noqa: E402

from ajx import console, runner, spec as specmod, util, worker_owner  # noqa: E402
from ajx.util import read_json, run_streaming, write_json  # noqa: E402

AJX = Path(__file__).resolve().parents[1] / "bin" / "ajx"
LINUX = sys.platform.startswith("linux")

FAMILY = r'''
import os, signal, subprocess, sys, time
shape, pids, then = sys.argv[1], sys.argv[2], float(sys.argv[3])
def note(pid=None):
    with open(pids, "a") as fh:
        fh.write(f"{pid or os.getpid()}\n")
def rest():
    time.sleep(600)
def fork(body):
    if os.fork() == 0:
        try:
            body()
        finally:
            os._exit(0)
def session():
    os.setsid(); note(); rest()
def stubborn():
    signal.signal(signal.SIGTERM, signal.SIG_IGN); session()
def daemon():                      # setsid, then a second fork whose parent stays a moment
    os.setsid(); fork(lambda: (note(), rest())); time.sleep(1.5)
def breeder():                     # starts a new child, in a session of its own, when it is told to end
    signal.signal(signal.SIGTERM, lambda *_: fork(session)); os.setsid(); note()
    while True:
        time.sleep(0.05)
note()
if shape == "bare":
    subprocess.Popen(["env", "-i", sys.executable, "-c", "import os,sys,time; os.setsid(); "
                      "open(sys.argv[1],'a').write(f'{os.getpid()}\\n'); time.sleep(600)", pids])
elif shape == "nohup":
    note(subprocess.Popen(["nohup", "sleep", "600"], stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL).pid)
elif shape == "many":
    for _ in range(40):
        fork(session)
else:
    fork({"session": session, "stubborn": stubborn, "daemon": daemon, "breeder": breeder}[shape])
print("ready", flush=True)
end = time.time() + 30             # a slow machine: go on when every child has noted itself
while len(open(pids).read().split()) < (41 if shape == "many" else 2) and time.time() < end:
    time.sleep(0.05)
time.sleep(then)
'''
SHAPES = {"session": 2, "stubborn": 2, "daemon": 2, "breeder": 2, "bare": 2, "nohup": 2, "many": 41}


class FamilyTest(unittest.TestCase):
    def setUp(self):
        holder = tempfile.TemporaryDirectory()
        self.addCleanup(holder.cleanup)
        self.tmp = Path(os.path.realpath(holder.name))
        (self.tmp / "family.py").write_text(FAMILY)
        self.records = []
        shorter = mock.patch.object(worker_owner, "LIMIT_ASK_SECONDS", 1.0)  # for children that ignore TERM
        shorter.start()
        self.addCleanup(shorter.stop)
        self.addCleanup(self.stop_records)

    def stop_records(self):
        for record in self.records:
            if record.exists():
                worker_owner.stop_recorded(record)

    def start(self, shape, name="a", then=2.0, **options):
        """Run the worker to its end, or to its limit. Returns (result, record, the pids it noted)."""
        pids, record = self.tmp / f"{name}.pids", self.tmp / f"{name}.json"
        self.addCleanup(_stop_own_file, pids)
        self.records.append(record)
        options = {"timeout": 90, "grace": 0.2, "reap_after_exit": False, **options}
        result = run_streaming([sys.executable, str(self.tmp / "family.py"), shape, str(pids), str(then)], self.tmp,
                               self.tmp / f"{name}.jsonl", self.tmp / f"{name}.err", record=record, **options)
        return result, record, pids

    def test_every_shape_ends_with_the_worker(self):
        for follow in (False, True):  # True: as on macOS, by parent links
            with self.subTest(follow=follow), mock.patch.object(worker_owner, "FOLLOW", follow), \
                    ThreadPoolExecutor(len(SHAPES)) as pool:
                attempts = {shape: pool.submit(self.start, shape, f"{shape}-{follow}") for shape in SHAPES}
                for shape, attempt in attempts.items():  # side by side, ended one by one
                    result, record, pids = attempt.result()
                    self.assertEqual((shape, result["exit_code"], result["timed_out"]), (shape, 0, False))
                    noted = _pids(pids)
                    self.assertEqual((shape, len(noted)), (shape, SHAPES[shape]))
                    self.assertTrue(_alive(noted[-1]), f"{shape}: what the worker left must stay up for the checks")
                    proven = worker_owner.stop_recorded(record)
                    self.assertEqual((shape, _gone(_pids(pids), 1)), (shape, []))
                    self.assertEqual((shape, proven), (shape, LINUX and not follow))
                    self.assertFalse(Path(read_json(record)["socket"]).parent.exists())

    def test_the_time_limit_and_a_stop_end_the_whole_family(self):
        result, record, pids = self.start("stubborn", then=600, timeout=2)
        self.assertEqual((result["exit_code"], result["timed_out"]), (-signal.SIGKILL, True))
        self.assertEqual(_gone(_pids(pids), 1), [])
        util.clear_stop()
        self.addCleanup(util.clear_stop)
        box = []

        def attempt():
            try:
                self.start("session", "b", then=600)
            except KeyboardInterrupt:
                box.append("stopped")

        thread = threading.Thread(target=attempt)
        thread.start()
        deadline = time.monotonic() + 20
        while len(_pids(self.tmp / "b.pids")) < 2 and time.monotonic() < deadline:
            time.sleep(0.05)
        util.request_stop()
        thread.join(20)
        self.assertEqual(box, ["stopped"])
        self.assertEqual(_gone(_pids(self.tmp / "b.pids"), 1), [])

    def test_a_child_that_just_started_is_ended_too(self):
        for follow in (False, True):  # it starts after one look, and the stop comes before the next
            with self.subTest(follow=follow), mock.patch.object(worker_owner, "FOLLOW", follow):
                pids, record = self.tmp / f"j{follow}.pids", self.tmp / f"j{follow}.json"
                self.addCleanup(_stop_own_file, pids)
                self.records.append(record)
                with (self.tmp / "o").open("w") as out:
                    worker = worker_owner.OwnedWorker(record, ["sh", "-c", 'sleep 0.25; exec "$@"', "sh", sys.executable,
                                                               str(self.tmp / "family.py"), "session", str(pids), "600"], self.tmp, None, subprocess.DEVNULL, out, out)
                deadline = time.monotonic() + 30
                while len(_pids(pids)) < 2 and time.monotonic() < deadline:
                    time.sleep(0.005)
                worker.stop()
                self.assertEqual((len(_pids(pids)), _gone(_pids(pids), 0.5)), (2, []))

    def test_no_other_process_is_touched(self):
        for follow in (False, True):
            with self.subTest(follow=follow), mock.patch.object(worker_owner, "FOLLOW", follow):
                # The same program in the same folder, with the same words, started by the person.
                alike = subprocess.Popen([sys.executable, str(self.tmp / "family.py"), "session",
                                          str(self.tmp / f"alike-{follow}"), "600"], start_new_session=True,
                                         stdout=subprocess.DEVNULL)
                self.addCleanup(alike.wait)
                self.addCleanup(alike.kill)
                self.addCleanup(_stop_own_file, self.tmp / f"alike-{follow}")
                _, other, other_pids = self.start("daemon", f"other-{follow}")  # another attempt at the same time
                _, record, pids = self.start("session", f"mine-{follow}", then=1)
                worker_owner.stop_recorded(record)
                self.assertEqual(_gone(_pids(pids), 1), [])
                self.assertTrue(all(_alive(p) for p in _pids(self.tmp / f"alike-{follow}")))
                self.assertTrue(_alive(_pids(other_pids)[-1]))
                self.assertIsNone(alike.poll())

    def test_a_worker_that_signals_its_own_group_does_not_end_its_owner(self):
        record = self.tmp / "k.json"
        self.records.append(record)
        result = run_streaming(["sh", "-c", "trap '' TERM; kill -TERM 0; exit 7"], self.tmp, self.tmp / "o", self.tmp / "e",
                               60, record=record, reap_after_exit=False)
        self.assertEqual(result["exit_code"], 7)

    def test_a_worker_that_signals_its_group_while_it_is_ended_saves_no_child(self):
        for follow in (False, True):  # following needs ps, which that signal must not hit
            with self.subTest(follow=follow), mock.patch.object(worker_owner, "FOLLOW", follow):
                pids, record = self.tmp / f"g{follow}.pids", self.tmp / f"g{follow}.json"
                self.addCleanup(_stop_own_file, pids)
                self.records.append(record)
                run_streaming(["sh", "-c", "trap 'while :; do kill 0; done' TERM; "
                               f"'{sys.executable}' '{self.tmp}/family.py' stubborn '{pids}' 600 & sleep 600 & wait; wait"],
                              self.tmp, self.tmp / "o", self.tmp / "e", 3, record=record)
                self.assertEqual(len(_pids(pids)), 2)
                self.assertEqual(_gone(_pids(pids), 1), [])

    def test_a_stop_that_cannot_be_confirmed_at_once_is_still_a_stop(self):
        real, tries = worker_owner.stop_recorded, []

        def slow(path, *ask):
            tries.append(path)
            if len(tries) == 1:
                raise worker_owner.WorkerStopError("not yet")
            return real(path, *ask)

        timer = threading.Timer(1.0, os.kill, (os.getpid(), signal.SIGINT))
        self.addCleanup(timer.cancel)
        previous = signal.signal(signal.SIGINT, signal.default_int_handler)
        self.addCleanup(signal.signal, signal.SIGINT, previous)
        timer.start()
        with mock.patch.object(worker_owner, "stop_recorded", slow), self.assertRaises(KeyboardInterrupt):
            self.start("session", then=600)
        with mock.patch.object(worker_owner, "stop_recorded", slow):
            worker_owner.stop_recorded(self.records[-1])

    def test_a_second_try_after_a_cut_stop_gets_the_owners_last_word(self):
        _, record, pids = self.start("stubborn")  # it ignores TERM: the stop takes a second
        cuts = []

        def cut(seconds, real=time.sleep):
            if worker_owner._OWNERS[read_json(record)["socket"]].asked and not cuts:
                cuts.append(seconds)
                raise KeyboardInterrupt
            real(seconds)

        with mock.patch.object(worker_owner.time, "sleep", cut):
            with self.assertRaises(KeyboardInterrupt):
                worker_owner.stop_recorded(record)
            self.assertEqual(worker_owner.stop_recorded(record), LINUX)
        self.assertEqual(_gone(_pids(pids), 0.2), [])

    def test_a_worker_that_empties_the_temporary_folder_is_still_known_and_ended(self):
        # As with a full one: neither its result nor its end goes through a file there.
        record, pids = self.tmp / "w.json", self.tmp / "w.pids"
        self.addCleanup(_stop_own_file, pids)
        code = (f"import json,shutil,os; shutil.rmtree(os.path.dirname(json.load(open({str(record)!r}))['socket'])); "
                f"os.execv({sys.executable!r}, [{sys.executable!r}, {str(self.tmp / 'family.py')!r}, 'session', {str(pids)!r}, '1'])")
        result = run_streaming([sys.executable, "-c", code], self.tmp, self.tmp / "o", self.tmp / "e", 60, record=record)
        self.assertEqual((result["exit_code"], result["timed_out"]), (0, False))
        self.assertEqual(worker_owner.stop_recorded(record), LINUX)
        self.assertEqual((len(_pids(pids)), _gone(_pids(pids), 1)), (2, []))

    def test_a_worker_can_save_its_work_at_the_time_limit(self):
        worker_owner.LIMIT_ASK_SECONDS = 5.0  # setUp puts it back
        record = self.tmp / "s.json"
        self.records.append(record)
        result = run_streaming(["sh", "-c", "trap 'sleep 2; echo saved > saved; exit 0' TERM; sleep 600 & wait"], self.tmp,
                               self.tmp / "o", self.tmp / "e", 1, record=record)
        self.assertEqual((result["exit_code"], result["timed_out"]), (-9, True))
        self.assertTrue((self.tmp / "saved").exists())

    def test_the_launch_is_like_a_plain_one(self):
        record = self.tmp / "l.json"
        self.records.append(record)
        env = {"PATH": os.environ["PATH"], "ODD": "\udcff\n \u00e9", "LC_ALL": "C.UTF-8"}
        code = "import os,sys; print(sorted(os.environb), ascii(os.environb[b'ODD']), sys.stdin.read(), flush=True); " \
               "os.kill(os.getpid(), 9)"
        result = run_streaming([sys.executable, "-I", "-c", code], self.tmp, self.tmp / "o", self.tmp / "e", 60, env=env,
                               stdin_data="hello", record=record)
        line = json.loads((self.tmp / "o").read_text().splitlines()[0])["line"]
        self.assertEqual(result["exit_code"], -9)
        self.assertIn(r"b'\xff\n \xc3\xa9' hello", line)
        self.assertTrue(line.startswith("[b'LC_ALL', b'ODD', b'PATH'"), line)
        self.assertNotIn("AJX", line)
        with self.assertRaises(FileNotFoundError):
            run_streaming([str(self.tmp / "missing")], self.tmp, self.tmp / "o", self.tmp / "e", 60,
                          record=self.tmp / "m.json")
        self.assertTrue(read_json(self.tmp / "m.json")["stopped"])


class RecordTest(unittest.TestCase):
    def setUp(self):
        holder = tempfile.TemporaryDirectory()
        self.addCleanup(holder.cleanup)
        self.tmp = Path(os.path.realpath(holder.name))
        self.bystander = subprocess.Popen(["sleep", "600"], start_new_session=True)
        self.addCleanup(self.bystander.wait)
        self.addCleanup(self.bystander.kill)

    def record(self, **changes):
        write_json(self.tmp / "r.json", {"version": 1, "pid": self.bystander.pid, "host": worker_owner.socket.gethostname(),
                                         "token": "0" * 64, "socket": str(self.tmp / "none" / "control.sock"),
                                         "stopped": False, **changes})
        return self.tmp / "r.json"

    def test_a_number_from_disk_is_never_signalled(self):
        with mock.patch.object(worker_owner.os, "kill") as kill, mock.patch.object(worker_owner.os, "killpg") as killpg, \
                mock.patch.object(worker_owner, "group_active", return_value=True):
            for changes in ({}, {"host": "elsewhere.invalid"}, {"token": "short"}, {"pid": 1}):
                with self.subTest(changes), self.assertRaises(worker_owner.WorkerStopError), \
                        mock.patch.object(worker_owner.time, "monotonic", side_effect=iter(range(0, 100000, 3))):
                    worker_owner.stop_recorded(self.record(**changes))
        self.assertFalse(kill.called or killpg.called)
        self.assertIsNone(self.bystander.poll())

    def test_a_record_without_a_pid_is_a_worker_that_never_ran(self):
        # ajx was killed between the record and the pid: the start is granted only after the pid is on record.
        with mock.patch.object(worker_owner.time, "monotonic", side_effect=iter(range(0, 100000, 3))):
            self.assertTrue(worker_owner.stop_recorded(self.record(pid=0)))
        self.assertIs(read_json(self.tmp / "r.json")["stopped"], True)

    def test_the_owners_last_word_counts_whatever_the_machine_is_called(self):
        folder = self.tmp / ".ajx-worker-x"
        for token, expected in (("0" * 64, True), ("1" * 64, None)):
            folder.mkdir(mode=0o700)
            write_json(folder / "ended.json", {"descendants": "none", "token": token})
            record = self.record(host="old-name.invalid", socket=str(folder / "control.sock"))
            with self.subTest(expected):
                if expected:
                    self.assertTrue(worker_owner.stop_recorded(record))
                    self.assertFalse(folder.exists())
                else:
                    with self.assertRaisesRegex(worker_owner.WorkerStopError, "launch host .* run again"):
                        worker_owner.stop_recorded(record)
        self.assertIsNone(self.bystander.poll())

    def test_a_killed_owner_is_not_called_confirmed(self):
        ended = subprocess.Popen(["true"], start_new_session=True)
        ended.wait()
        self.assertFalse(worker_owner.stop_recorded(self.record(pid=ended.pid)))
        self.assertEqual(read_json(self.tmp / "r.json")["descendants"], "unproven")

    @unittest.skipUnless(LINUX, "Linux only")
    def test_a_foreign_proc_is_not_replaced_by_ps(self):
        with mock.patch.object(worker_owner, "_proc_table", return_value=None), \
                mock.patch.object(worker_owner, "_ps_table", side_effect=AssertionError("ps shows another namespace")):
            self.assertTrue(worker_owner.group_active(self.bystander.pid))
            family = worker_owner._Family()
        self.assertTrue(family.blind and not family.whole)


class RerunTest(unittest.TestCase):
    def setUp(self):
        holder = tempfile.TemporaryDirectory()
        self.addCleanup(holder.cleanup)
        self.tmp = Path(os.path.realpath(holder.name))
        self.pids = self.tmp / "pids"
        self.addCleanup(_stop_own_file, self.pids)
        self.trial = _trial(self.tmp, self.pids, parallel=1, cells=1, mode="holder-then-sleep")
        fake = self.tmp / "bin" / "claude"  # the reporter's program: a fake that fails at once
        fake.parent.mkdir()
        fake.write_text("#!/bin/sh\nexit 1\n")
        fake.chmod(0o755)
        self.env = {**os.environ, "PATH": f"{fake.parent}{os.pathsep}{os.environ['PATH']}"}
        self.run_dir = self.tmp / "ajx-reports" / "p" / "t" / "runs"

    def ajx(self, *words):
        return [sys.executable, "-I", str(AJX), *words]

    def kill_ajx_while_the_worker_runs(self):
        with open(self.tmp / "first.txt", "w") as log:
            ajx = subprocess.Popen(self.ajx("run", str(self.trial)), stdout=log, stderr=log, cwd=self.tmp, env=self.env)
        deadline = time.monotonic() + 30
        while len(_pids(self.pids)) < 2 and time.monotonic() < deadline:
            time.sleep(0.05)
        ajx.kill()
        ajx.wait()
        self.assertTrue(all(_alive(p) for p in _pids(self.pids)) and _pids(self.pids))
        return next(self.run_dir.glob("*/state.json")).parent

    def test_a_rerun_after_a_kill_stops_the_first_worker_before_it_checks(self):
        run_dir = self.kill_ajx_while_the_worker_runs()
        first = _pids(self.pids)
        done = subprocess.run(self.ajx("run", str(self.trial)), capture_output=True, text=True, cwd=self.tmp,
                              env=self.env, timeout=120)
        self.assertEqual(_gone(first, 0.2), [], done.stdout + done.stderr)
        state = read_json(run_dir / "state.json")
        self.assertEqual(state["stages"]["execute"]["status"], "interrupted")
        self.assertEqual(state["worker_cleanup"]["confirmed"], LINUX)
        self.assertEqual(_pids(self.pids), first, "the task must not run again")

    def test_a_worker_that_cannot_be_reached_keeps_the_attempt_as_it_is(self):
        run_dir = self.kill_ajx_while_the_worker_runs()
        record = read_json(run_dir / "execute.process.json")
        self.addCleanup(worker_owner.stop_recorded, self.tmp / "good.json")
        write_json(self.tmp / "good.json", record)
        write_json(run_dir / "execute.process.json", {**record, "token": "0" * 64})
        done = subprocess.run(self.ajx("run", str(self.trial)), capture_output=True, text=True, cwd=self.tmp,
                              env=self.env, timeout=120)
        self.assertEqual(done.returncode, 1)
        self.assertIn("cleanup unconfirmed:", done.stderr)
        self.assertTrue(all(_alive(p) for p in _pids(self.pids)))
        self.assertFalse((self.tmp / "later-stages").exists())
        self.assertIs(read_json(run_dir / "state.json")["worker_cleanup"]["confirmed"], False)

    def test_a_kill_before_the_launch_record_does_not_block_the_attempt(self):
        run_dir = self.kill_ajx_while_the_worker_runs()
        worker_owner.stop_recorded(run_dir / "execute.process.json")
        (run_dir / "execute.process.json").unlink()  # the state as it is before the record is written
        subprocess.run(self.ajx("run", str(self.trial)), capture_output=True, cwd=self.tmp, env=self.env, timeout=120)
        state = read_json(run_dir / "state.json")
        self.assertEqual(state["worker_cleanup"]["status"], util.UNPROVEN)
        self.assertEqual(state["stages"]["archive"]["status"], "done")

    def test_an_attempt_of_an_older_ajx_is_not_signalled(self):
        run_dir = self.kill_ajx_while_the_worker_runs()
        state = read_json(run_dir / "state.json")
        owner = read_json(run_dir / "execute.process.json")["pid"]
        self.addCleanup(worker_owner.stop_recorded, self.tmp / "good.json")
        (run_dir / "execute.process.json").rename(self.tmp / "good.json")
        del state["execute"]["process_record"]
        write_json(run_dir / "state.json", {**state, "execute": {**state["execute"], "pid": owner}})
        done = subprocess.run(self.ajx("run", str(self.trial)), capture_output=True, text=True, cwd=self.tmp,
                              env=self.env, timeout=120)
        self.assertEqual(done.returncode, 1)
        self.assertIn("launch identity is missing", done.stderr)
        self.assertTrue(all(_alive(p) for p in _pids(self.pids)))

    def test_a_stop_while_a_failed_task_is_ended_still_cleans_up(self):
        spec = specmod.load(self.trial)
        run = runner.Run(spec, spec["cells"][0], 1, lambda text: None)
        real, tries = worker_owner.stop_recorded, []

        def failing(ctx):
            run_streaming(["sleep", "0"], self.tmp, self.tmp / "o", self.tmp / "e", 60, record=ctx["process_record"],
                          reap_after_exit=False)
            raise RuntimeError("the adapter failed")

        def cut(path, *ask):
            tries.append(path)
            if len(tries) <= 2:  # the wait after the failure, then the first step of the cleanup
                raise KeyboardInterrupt
            return real(path, *ask)

        run.harness.execute = failing
        with mock.patch.object(worker_owner, "stop_recorded", cut), self.assertRaises(KeyboardInterrupt):
            run.go()
        state = read_json(run.run_dir / "state.json")
        self.assertEqual({s: state["stages"][s]["status"] for s in ("execute", "teardown", "archive")},
                         {"execute": "interrupted", "teardown": "done", "archive": "done"})
        self.assertTrue((self.tmp / "teardown-ran").exists())
        self.assertEqual(state["worker_cleanup"]["confirmed"], LINUX)

    def test_a_fresh_folder_stops_what_a_killed_run_left(self):
        run_dir = self.kill_ajx_while_the_worker_runs()
        console._release_abandoned(run_dir.parents[1])
        self.assertEqual(_gone(_pids(self.pids), 1), [])


if __name__ == "__main__":
    unittest.main()
