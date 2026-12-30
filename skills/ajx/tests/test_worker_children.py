"""No process that descends from the worker outlives the attempt, and no other process is touched. Where
the system cannot prove descent (macOS), only the worker's own group is ended and the rest is named.

The worker is a stand-in that starts children in the ways tools do: a session of its own, nohup, a
double fork, a cleared environment, a child that ignores TERM. Everything is found by the pid it wrote
down itself, and every test stops its own leftovers by pid."""

import json
import os
import re
import shutil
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

from ajx import console, kept_reports, runner, spec as specmod, util, worker_owner  # noqa: E402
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
# A dev server as a worker starts it: it says a word for each request.
SERVER = '''\
import http.server, socketserver, sys
out = {"stdout": [sys.stdout], "stderr": [sys.stderr], "both": [sys.stdout, sys.stderr]}[sys.argv[2]]
class Page(http.server.BaseHTTPRequestHandler):
    def do_GET(self):
        for stream in out: print("served", self.path, file=stream, flush=True)
        self.send_response(200); self.end_headers(); self.wfile.write(b"hello")
    def log_message(self, *words): pass
http.server.HTTPServer.server_bind = socketserver.TCPServer.server_bind  # without the name lookup, slow on a Mac
server = http.server.HTTPServer(("127.0.0.1", 0), Page)
open(sys.argv[1] + ".new", "w").write(str(server.server_address[1]))
import os; open(sys.argv[1] + ".pid", "w").write(str(os.getpid())); os.rename(sys.argv[1] + ".new", sys.argv[1])
server.serve_forever()
'''
# Faster than a shell's `while :; do kill 0; done`, which alone starved the owner on GitHub's machines.
STORM = "import os, time; end = time.time() + 40\nwhile time.time() < end:\n for _ in range(1000): os.kill(0, 15)"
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

    def check(self, pids, record, follow=False):
        """Everything the worker noted has ended, or, where ajx may not end it, still runs and is named."""
        noted, named = _pids(pids), read_json(record).get("left") or []
        if LINUX and not follow:
            self.assertEqual((_gone(noted, 1), named), ([], []))
            return
        self.assertEqual(_gone(noted[:1], 1), [])
        for pid in noted[1:]:
            self.assertTrue(_alive(pid) == any(one.startswith(f"{pid} (") for one in named),
                            f"{pid} runs: {_alive(pid)}, named: {named}")

    def start(self, shape, name="a", then=2.0, **options):
        """Run the worker to its end, or to its limit. Returns (result, record, the pids it noted)."""
        pids, record = self.tmp / f"{name}.pids", self.tmp / f"{name}.json"
        self.addCleanup(_stop_own_file, pids)
        self.records.append(record)
        options = {"timeout": 90, "grace": 0.2, "reap_after_exit": False, **options}
        result = run_streaming([sys.executable, str(self.tmp / "family.py"), shape, str(pids), str(then)], self.tmp,
                               self.tmp / f"{name}.jsonl", self.tmp / f"{name}.err", record=record, **options)
        return result, record, pids

    def test_a_removed_temp_folder_harms_no_worker(self):
        # `rm -rf "$TMPDIR"` at the end of a task: the control socket is in that folder. Others start beside it.
        shared = self.tmp / "shared"
        with mock.patch.object(tempfile, "tempdir", str(shared)):
            for name, mkdir in (("removes", True), ("starts without", False)):
                with self.subTest(name):
                    if mkdir:
                        shared.mkdir()
                    record = self.tmp / f"{name[:3]}.json"
                    self.records.append(record)
                    result = run_streaming(["/bin/sh", "-c", f'rm -rf "{shared}"; exit 7'], self.tmp, self.tmp / "o",
                                           self.tmp / "e", timeout=60, record=record, reap_after_exit=False)
                    self.assertEqual((result["exit_code"], shared.exists()), (7, False))
                    self.assertEqual(worker_owner.stop_recorded(record), LINUX)

    def test_the_socket_comes_back_for_a_later_ajx(self):
        # The ajx that has the line is gone (kill -9, --stages prepare,execute); the worker removed the socket's folder.
        shared, record = self.tmp / "shared", self.tmp / "later.json"
        shared.mkdir()
        self.records.append(record)
        with mock.patch.object(tempfile, "tempdir", str(shared)):
            run_streaming(["/bin/sh", "-c", f'sleep 600 & rm -rf "{shared}"'], self.tmp, self.tmp / "o", self.tmp / "e",
                          timeout=60, grace=0.2, record=record, reap_after_exit=False)
        own = worker_owner._OWNERS.pop(read_json(record)["socket"])
        self.addCleanup(own.process.wait)
        own.close()
        worker_owner._LAUNCHES.pop(str(record))
        self.assertEqual(worker_owner.stop_recorded(record), LINUX)

    def test_an_owner_whose_folder_went_before_it_listened_still_works(self):
        real = subprocess.Popen

        def late(argv, **kw):
            if worker_owner.__file__ in argv:
                for folder in self.tmp.glob(".ajx-worker-*"):
                    os.rmdir(folder)
            return real(argv, **kw)
        record = self.tmp / "late.json"
        self.records.append(record)
        with mock.patch.object(tempfile, "tempdir", str(self.tmp)), mock.patch.object(subprocess, "Popen", late):
            result = run_streaming(["/bin/sh", "-c", "exit 7"], self.tmp, self.tmp / "o", self.tmp / "e", timeout=60,
                                   record=record, reap_after_exit=False)
        self.assertEqual((result["exit_code"], list(self.tmp.glob(".ajx-worker-*"))), (7, []))
        self.assertEqual(worker_owner.stop_recorded(record), LINUX)

    def test_a_process_is_known_by_its_start(self):
        child = subprocess.Popen(["sleep", "600"])
        self.addCleanup(lambda: (child.kill(), child.wait()))
        since, at = worker_owner.process_start(child.pid)
        self.assertLess(abs(time.time() - at), 5)
        now, before = util.now(), "2026-01-01T00:00:00.000Z"
        for record, same in (({"started": since, "at": before}, True), ({"started": "another boot:1", "at": now}, False),
                             ({"at": now}, True), ({"at": before}, False), ({"at": "x"}, True), ({}, True)):
            self.assertEqual((record, util.same_process({"pid": child.pid, **record})), (record, same))
        for odd in (None, 0, -1, "x", [], 10 ** 30):
            self.assertFalse(util.same_process({"pid": odd}), odd)
        # The owner's number belongs to a stranger: its whole group has ended.
        self.assertFalse(worker_owner._owner_active({"pid": os.getpid(), "started": "another boot:1"}))
        child.kill()
        os.waitid(os.P_PID, child.pid, os.WEXITED | os.WNOWAIT)
        self.assertFalse(LINUX and util.same_process({"pid": child.pid, "started": since}))  # ended, not collected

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
                    self.check(pids, record, follow)
                    if follow:
                        self.assertEqual((shape, len(read_json(record)["left"])), (shape, 0 if shape == "nohup" else SHAPES[shape] - 1))
                    self.assertEqual((shape, proven), (shape, LINUX and not follow))
                    self.assertFalse(Path(read_json(record)["socket"]).parent.exists())

    def test_the_time_limit_and_a_stop_end_the_whole_family(self):
        result, record, pids = self.start("stubborn", then=600, timeout=2)
        self.assertEqual((result["exit_code"], result["timed_out"]), (-signal.SIGKILL, True))
        self.check(pids, record)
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
        self.check(self.tmp / "b.pids", self.tmp / "b.json")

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
                self.assertEqual(len(_pids(pids)), 2)
                self.check(pids, record, follow)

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
                self.check(pids, record, follow)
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
        for follow in (False, True):
            with self.subTest(follow=follow), mock.patch.object(worker_owner, "FOLLOW", follow):
                pids, record = self.tmp / f"g{follow}.pids", self.tmp / f"g{follow}.json"
                self.addCleanup(_stop_own_file, pids)
                self.records.append(record)
                run_streaming(["sh", "-c", "trap 'while :; do kill 0; done' TERM; "
                               f"'{sys.executable}' '{self.tmp}/family.py' stubborn '{pids}' 600 & sleep 600 & wait; wait"],
                              self.tmp, self.tmp / "o", self.tmp / "e", 3, record=record)
                self.assertEqual(len(_pids(pids)), 2)
                self.check(pids, record, follow)

    def test_the_worker_can_be_signalled_as_in_a_plain_launch(self):
        """The owner holds signals back for itself only."""
        record = self.tmp / "x.json"
        self.records.append(record)
        code = "import signal; print(signal.pthread_sigmask(signal.SIG_BLOCK, []) or 'none', signal.getsignal(15) == signal.SIG_DFL)"
        run_streaming([sys.executable, "-c", code], self.tmp, self.tmp / "o", self.tmp / "e", 60, record=record)
        self.assertEqual(self.output(), ["none True"])

    def test_what_is_left_has_its_name_while_the_worker_signals_its_group_without_pause(self):
        with mock.patch.object(worker_owner, "FOLLOW", True):
            pids, record = self.tmp / "v.pids", self.tmp / "v.json"
            self.addCleanup(_stop_own_file, pids)
            self.records.append(record)
            run_streaming(["sh", "-c", f"trap '' TERM; '{sys.executable}' '{self.tmp}/family.py' session '{pids}' 600 & "
                           f"while ! test -s '{pids}'; do sleep 0.1; done; sleep 1; '{sys.executable}' -c \"$1\"", "sh", STORM],
                          self.tmp, self.tmp / "o", self.tmp / "e", 8, record=record)
            self.assertEqual(len(_pids(pids)), 2)
            self.check(pids, record, True)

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

    def output(self, name="o"):
        return [json.loads(line)["line"] for line in (self.tmp / name).read_text().splitlines()]

    def test_what_the_worker_wrote_before_a_stop_is_kept(self):
        real_stop, real_read = worker_owner.stop_recorded, util._Output._read
        self.addCleanup(util.clear_stop)
        for how in ("limit", "stop", "failed stop"):
            with self.subTest(how=how):
                util.clear_stop()
                name, may_read, seen = how.replace(" ", "-"), threading.Event(), []
                record, wrote = self.tmp / f"{name}.json", self.tmp / f"{name}.wrote"
                self.records.append(record)

                def stop(path, *ask, how=how, may_read=may_read):
                    try:
                        if how == "failed stop":
                            raise worker_owner.WorkerStopError("not yet")
                        return real_stop(path, *ask)
                    finally:
                        threading.Timer(0.3, may_read.set).start()

                def slow_read(capture, may_read=may_read):  # a busy machine: the reader comes late
                    may_read.wait(30)
                    real_read(capture)

                def attempt(how=how, name=name, record=record, wrote=wrote, seen=seen):
                    try:
                        run_streaming(["sh", "-c", f"echo one; echo two; printf half; : > '{wrote}'; sleep 600"], self.tmp,
                                      self.tmp / name, self.tmp / "e", 2 if how == "limit" else 60, record=record)
                    except KeyboardInterrupt:
                        seen.append("stopped")

                with mock.patch.object(worker_owner, "stop_recorded", stop), \
                        mock.patch.object(util._Output, "_read", slow_read):
                    thread = threading.Thread(target=attempt)
                    thread.start()
                    deadline = time.monotonic() + 30
                    while not wrote.exists() and time.monotonic() < deadline:
                        time.sleep(0.02)
                    if how != "limit":
                        util.request_stop()
                    thread.join(30)
                self.assertEqual(seen, [] if how == "limit" else ["stopped"])
                self.assertEqual(self.output(name), ["one", "two", "half"])

    def test_a_stop_just_as_the_worker_ends_leaves_no_process_of_it(self):
        previous = signal.signal(signal.SIGINT, signal.default_int_handler)
        self.addCleanup(signal.signal, signal.SIGINT, previous)
        code = ("import os,signal,subprocess,sys,time\n"
                "null = dict(stdin=-3, stdout=-3, stderr=-3)\n"
                "a = subprocess.Popen(['sleep', '600'], **null)\n"
                "b = subprocess.Popen(['sleep', '600'], start_new_session=True, **null)\n"
                "open(sys.argv[1], 'w').write(f'{a.pid} {b.pid} ')\n"
                "print('last words', flush=True)\n"
                f"os.kill({os.getpid()}, signal.SIGINT)\n"
                "time.sleep(float(sys.argv[2]))")
        for n, lag in enumerate(("0", "0.01", "0.02", "0.04", "0.06")):
            with self.subTest(lag=lag):
                pids, record = self.tmp / f"e{n}.pids", self.tmp / f"e{n}.json"
                self.addCleanup(_stop_own_file, pids)
                self.records.append(record)
                with self.assertRaises(KeyboardInterrupt):
                    run_streaming([sys.executable, "-c", code, str(pids), lag], self.tmp, self.tmp / "o", self.tmp / "e", 60,
                                  record=record, reap_after_exit=False)
                noted = _pids(pids)
                self.assertEqual(len(noted), 2)
                self.assertEqual(_gone(noted if LINUX else noted[:1], 1), [])
                self.assertEqual(self.output(), ["last words"])

    def test_an_owner_that_is_slow_to_answer_does_not_end_the_worker(self):
        record = self.tmp / "z.json"
        self.records.append(record)

        def pause():
            deadline = time.monotonic() + 30
            while not (self.tmp / "runs").exists() and time.monotonic() < deadline:
                time.sleep(0.02)
            own = next(iter(o.process for o in worker_owner._OWNERS.values() if o.process.pid == read_json(record)["pid"]))
            own.send_signal(signal.SIGSTOP)
            time.sleep(2.6)
            own.send_signal(signal.SIGCONT)

        thread = threading.Thread(target=pause)
        thread.start()
        result = run_streaming(["sh", "-c", ": > runs; sleep 4; echo done"], self.tmp, self.tmp / "o", self.tmp / "e", 60,
                               record=record)
        thread.join()
        self.assertEqual((result["exit_code"], self.output()), (0, ["done"]))

    def test_a_stop_during_a_launch_that_fails_is_still_a_stop(self):
        util.clear_stop()
        self.addCleanup(util.clear_stop)
        util.request_stop()
        with ThreadPoolExecutor(1) as pool, self.assertRaises(KeyboardInterrupt):
            with mock.patch.object(worker_owner, "OwnedWorker", side_effect=FileNotFoundError("no such program")):
                pool.submit(run_streaming, ["x"], self.tmp, self.tmp / "o", self.tmp / "e", 60, record=self.tmp / "q.json").result()

    def test_what_a_left_server_says_after_the_stage_is_read_and_not_recorded(self):
        code = ("import os,sys,time\n"
                "open('pid','w').write(str(os.getpid()))\n"
                "while True: os.write(1, b'out\\n' * 9999); os.write(2, b'err\\n' * 9999); open('n','a').write('x'); time.sleep(0.01)")
        record = self.tmp / "f.json"
        self.records.append(record)
        run_streaming(["sh", "-c", f"{sys.executable} -c \"$1\" & while ! test -s n; do sleep 0.05; done; echo first >&2", "sh", code],
                      self.tmp, self.tmp / "o", self.tmp / "e", 60, record=record, grace=0.3, reap_after_exit=False)
        self.assertIn("first\n", (self.tmp / "e").read_text())
        sizes = [(self.tmp / name).stat().st_size for name in ("o", "e")]
        said = (self.tmp / "n").stat().st_size
        time.sleep(1)
        self.assertGreater((self.tmp / "n").stat().st_size, said + 5, "the server must be able to go on writing")
        self.assertEqual([(self.tmp / name).stat().st_size for name in ("o", "e")], sizes)
        worker_owner.stop_recorded(record)
        self.assertEqual(_gone(_pids(self.tmp / "pid"), 1), [])

    def test_error_output_that_comes_just_after_the_worker_is_recorded(self):
        record = self.tmp / "g.json"
        self.records.append(record)
        run_streaming(["sh", "-c", "(sleep 0.1; echo late >&2) >/dev/null & echo done"], self.tmp, self.tmp / "o", self.tmp / "e", 60,
                      record=record, reap_after_exit=False)
        self.assertEqual((self.output(), (self.tmp / "e").read_text()), (["done"], "late\n"))

    def test_a_worker_starts_also_when_ajx_holds_many_files(self):
        import resource
        if resource.getrlimit(resource.RLIMIT_NOFILE)[0] < 1200:
            self.skipTest("the system allows too few open files")
        held = [os.open(os.devnull, os.O_RDONLY) for _ in range(1100)]
        try:
            record = self.tmp / "i.json"
            self.records.append(record)
            self.assertEqual(run_streaming(["true"], self.tmp, self.tmp / "o", self.tmp / "e", 60, record=record)["exit_code"], 0)
        finally:
            for fd in held:
                os.close(fd)

    def test_a_last_line_without_an_end_is_kept_while_a_left_server_holds_the_output(self):
        record = self.tmp / "h.json"
        self.records.append(record)
        run_streaming(["sh", "-c", "sleep 600 & echo one; printf half"], self.tmp, self.tmp / "o", self.tmp / "e", 60,
                      record=record, grace=0.5, reap_after_exit=False)
        self.assertEqual(self.output(), ["one", "half"])

    def test_a_second_try_after_a_cut_stop_gets_the_owners_last_word(self):
        # The cut comes at the first look after the owner took the stop, not in a sleep: on a Mac the owner can be gone
        # before the first sleep. A slow owner gets the time to take it. Only this record counts: a console that an
        # earlier test left behind looks at its own.
        _, record, pids = self.start("stubborn")
        mine = read_json(record)["socket"]
        own = worker_owner._OWNERS[mine]
        call, active, said, cuts = worker_owner._call, worker_owner._owner_active, [], []

        def patient(known, action, deadline, *ask, **options):
            if known["socket"] != mine:
                return call(known, action, deadline, *ask, **options)
            said.append(action)
            return call(known, action, deadline + 60, *ask, wait=60)

        def cut(known):
            if known["socket"] == mine and own.asked and not cuts:
                cuts.append(known)
                raise KeyboardInterrupt
            return active(known)

        with mock.patch.object(worker_owner, "_call", patient), mock.patch.object(worker_owner, "_owner_active", cut):
            with self.assertRaises(KeyboardInterrupt):
                worker_owner.stop_recorded(record)
            self.assertEqual(worker_owner.stop_recorded(record), LINUX)
        self.assertEqual(said, ["status", "stop"], "the second try asks nothing: the next word is the owner's last one")
        self.assertIsInstance(read_json(record)["left_at"], int, "only the owner's last word has it")
        self.check(pids, record)

    def test_a_worker_that_empties_the_temporary_folder_is_still_known_and_ended(self):
        # As with a full one: neither its result nor its end goes through a file there.
        record, pids = self.tmp / "w.json", self.tmp / "w.pids"
        self.addCleanup(_stop_own_file, pids)
        code = (f"import json,shutil,os; shutil.rmtree(os.path.dirname(json.load(open({str(record)!r}))['socket'])); "
                f"os.execv({sys.executable!r}, [{sys.executable!r}, {str(self.tmp / 'family.py')!r}, 'session', {str(pids)!r}, '1'])")
        result = run_streaming([sys.executable, "-c", code], self.tmp, self.tmp / "o", self.tmp / "e", 60, record=record)
        self.assertEqual((result["exit_code"], result["timed_out"]), (0, False))
        self.assertEqual(worker_owner.stop_recorded(record), LINUX)
        self.assertEqual(len(_pids(pids)), 2)
        self.check(pids, record)

    def test_a_worker_can_save_its_work_at_the_time_limit(self):
        worker_owner.LIMIT_ASK_SECONDS = 5.0  # setUp puts it back
        record = self.tmp / "s.json"
        self.records.append(record)
        result = run_streaming(["sh", "-c", "trap 'sleep 2; echo saved > saved; exit 0' TERM; sleep 600 & wait"], self.tmp,
                               self.tmp / "o", self.tmp / "e", 1, record=record)
        self.assertEqual((result["exit_code"], result["timed_out"]), (-9, True))
        self.assertTrue((self.tmp / "saved").exists())

    def test_a_left_server_can_say_much_while_it_is_ended_after_its_ajx_has_gone(self):
        server = ("import os,signal,sys,time\n"
                  "def end(*_):\n"
                  "    for _ in range(300): os.write(1, b'x' * 1000)\n"
                  "    open('saved', 'w').close(); os._exit(0)\n"
                  "signal.signal(15, end); open('pid', 'w').write(str(os.getpid()))\n"
                  "while True: time.sleep(1)\n")
        (self.tmp / "server.py").write_text(server)
        first = ("import sys; sys.path.insert(0, sys.argv[1]); from ajx.util import run_streaming\n"
                 "run_streaming(['sh', '-c', f'{sys.executable} server.py & while ! test -s pid; do sleep 0.05; done'], '.', 'o', 'e', 60,\n"
                 "              record='y.json', grace=0.3, reap_after_exit=False)")
        self.addCleanup(_stop_own_file, self.tmp / "pid")
        self.records.append(self.tmp / "y.json")
        subprocess.run([sys.executable, "-c", first, str(Path(worker_owner.__file__).parents[1])], cwd=self.tmp, check=True, timeout=60)
        worker_owner.stop_recorded(self.tmp / "y.json")
        self.assertEqual(_gone(_pids(self.tmp / "pid"), 1), [])
        self.assertTrue((self.tmp / "saved").exists(), "it was killed in the middle of its own end")

    def test_the_owner_needs_no_thread(self):
        """At a container's process limit none can be started, and the owner must still end the worker."""
        self.assertNotIn("import threading", Path(worker_owner.__file__).read_text())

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


class LeftServerTest(unittest.TestCase):
    """The worker starts a real web server and ends well; every check asks the server for a page."""

    def attempt(self, talk, redirect, split):
        with tempfile.TemporaryDirectory() as tmp:
            tmp = Path(os.path.realpath(tmp))
            port = tmp / "port"
            (tmp / "server.py").write_text(SERVER)
            (tmp / "task-prompt.md").write_text("x\n")
            (tmp / "worker.sh").write_text(f"'{sys.executable}' '{tmp}/server.py' '{port}' {talk} {redirect} &\n"
                                           f"while ! test -s '{port}'; do sleep 0.05; done\necho done; echo problem >&2\n")
            (tmp / "check.py").write_text("import sys, urllib.request\n"
                                          f"url = 'http://127.0.0.1:' + open({str(port)!r}).read() + '/late'\n"
                                          "sys.exit(urllib.request.urlopen(url, timeout=10).read() != b'hello')\n")
            (tmp / "trial.toml").write_text(f"""[trial]
id = "t"
product = "p"
workspace_root = "{tmp}/ws"
[task]
prompt_file = "task-prompt.md"
[adapters.a]
execute = ["/bin/sh", "{tmp}/worker.sh"]
""" + f"[[verify]]\nrun = \"'{sys.executable}' '{tmp}/check.py'\"\n" * 3 + '[[cells]]\nid = "s"\nharness = "a"\n')
            try:
                for stages in ("prepare,execute", "verify,teardown") if split else ("prepare,execute,verify,teardown",):
                    done = subprocess.run([sys.executable, "-I", str(AJX), "run", str(tmp / "trial.toml"), "--no-synthesis",
                                           "--stages", stages], cwd=tmp, capture_output=True, text=True, timeout=120)
                run = tmp / "ajx-reports" / "p" / "t" / "runs" / "s-r1"
                checks = read_json(run / "verify.json")
                self.assertEqual((checks["outcome"], checks["passed"]), ("succeeded", 3), done.stderr)
                recorded = "".join(f.read_text() for f in run.glob("execute.*") if f.name != "execute.process.json")
                self.assertIn('"line": "done"', recorded)
                self.assertIn("problem", recorded)
                self.assertNotIn("/late", recorded)
                self.assertEqual(_gone(_pids(f"{port}.pid"), 2), [])
            finally:
                _stop_own_file(f"{port}.pid")

    def test_it_lives_until_teardown_however_it_is_started(self):
        cases = [(talk, redirect, split) for talk, redirect in (("stdout", ""), ("stderr", ""), ("both", ""), ("stderr", "2>&1"))
                 for split in (False, True)]
        with ThreadPoolExecutor(4) as pool:
            for case, attempt in [(case, pool.submit(self.attempt, *case)) for case in cases]:
                with self.subTest(case=case):
                    attempt.result()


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
        state = read_json(run_dir / "state.json")
        self.assertEqual(_gone(first if LINUX else first[:1], 0.2), [], done.stdout + done.stderr)
        if not LINUX:  # the child in a session of its own stays, and ajx says so
            self.assertIn(f"UTC: {first[1]} (", state["worker_cleanup"]["reason"])
            self.assertIn(f"UTC: {first[1]} (", done.stdout + done.stderr)
            self.assertIn("There may be others that ajx did not see", state["worker_cleanup"]["reason"])
        self.assertEqual(state["stages"]["execute"]["status"], "interrupted")
        self.assertEqual(state["worker_cleanup"]["confirmed"], LINUX)
        self.assertEqual(_pids(self.pids), first, "the task must not run again")

    def test_a_worker_that_cannot_be_reached_keeps_the_attempt_as_it_is(self):
        run_dir = self.kill_ajx_while_the_worker_runs()
        record = read_json(run_dir / "execute.process.json")
        self.addCleanup(worker_owner.stop_recorded, self.tmp / "good.json")
        write_json(self.tmp / "good.json", record)
        write_json(run_dir / "execute.process.json", {**record, "token": "0" * 64})
        worker_owner.forget_left(record["token"])   # else the run names the command that does reach it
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
        shutil.rmtree(kept_reports.place(run_dir.parents[1]))   # and no copy knows more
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
        worker_owner.forget_left(read_json(self.tmp / "good.json")["token"])   # an older ajx kept no copy
        shutil.rmtree(kept_reports.place(run_dir.parents[1]))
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
        self.assertEqual(_gone(_pids(self.pids) if LINUX else _pids(self.pids)[:1], 1), [])


class SignalTest(unittest.TestCase):
    """What the owner may signal, with a recorder in place of kill. On 2026-12-22 a follower for macOS that
    signalled what it found took the kernel (pid 0) for family, and with it every process of a machine."""

    def setUp(self):
        self.sent = []
        recorder = mock.patch.object(worker_owner, "_send", lambda number, signum: self.sent.append(number))
        recorder.start()
        self.addCleanup(recorder.stop)
        mock_prctl = mock.patch.object(worker_owner, "_become_subreaper", return_value=LINUX)
        mock_prctl.start()
        self.addCleanup(mock_prctl.stop)
        self.family = worker_owner._Family()

    def child(self, **options):
        proc = subprocess.Popen(["sleep", "600"], **options)
        self.addCleanup(proc.wait)
        self.addCleanup(proc.kill)
        return proc.pid

    def grandchild(self):
        proc = subprocess.Popen(["sh", "-c", "setsid sleep 600 & echo $!; wait" if LINUX else "sleep 600 & echo $!; wait"],
                                stdout=subprocess.PIPE, text=True)
        pid = int(proc.stdout.readline())
        self.addCleanup(proc.stdout.close)
        self.addCleanup(proc.wait)
        self.addCleanup(proc.kill)
        self.addCleanup(os.kill, pid, signal.SIGKILL)
        return pid

    def test_everything_that_is_not_an_own_child_is_refused(self):
        me, parent = os.getpid(), os.getppid()
        ended = subprocess.Popen(["true"])
        ended.wait()  # collected: its number can belong to anybody now
        for number in (0, 1, -1, -me, -parent, me, parent, *self.family.above, self.grandchild(), ended.pid, 2 ** 22 + 1,
                       None, "7", 7.0, True):
            for group in (False, True):
                with self.subTest(number, group=group):
                    self.assertIsNone(self.family.signal(number, signal.SIGKILL, group))
        self.assertEqual(self.sent, [])

    @unittest.skipUnless(LINUX, "elsewhere only the own group is signalled")
    def test_an_own_child_and_its_group_are_allowed(self):
        inside, leader = self.child(), self.child(start_new_session=True)
        self.assertEqual(self.family.signal(inside, signal.SIGTERM), inside)
        self.assertIsNone(self.family.signal(inside, signal.SIGTERM, group=True), "that is the group of this test")
        self.assertEqual(self.family.signal(leader, signal.SIGTERM, group=True), -leader)
        self.assertEqual(self.sent, [inside, -leader])

    @unittest.skipUnless(LINUX, "elsewhere only the own group is signalled")
    def test_a_group_a_live_child_could_leave_is_refused(self):
        """Its number could go to a stranger between the look and the signal."""
        leader = subprocess.Popen(["sleep", "600"], process_group=0)
        member = self.child(process_group=leader.pid)
        leader.kill()
        leader.wait()
        self.assertIsNone(self.family.signal(member, signal.SIGKILL, group=True))
        self.assertEqual(self.family.signal(member, signal.SIGKILL), member)
        os.kill(member, signal.SIGKILL)
        os.waitid(os.P_PID, member, os.WEXITED | os.WNOWAIT)  # ended, not collected: it holds the number
        self.assertEqual(self.family.signal(member, signal.SIGKILL, group=True), -leader.pid)
        self.assertEqual(self.sent, [member, -leader.pid])

    def test_no_signal_comes_after_a_process_at_its_time_limit_is_gone(self):
        """The narrator and the reporter have no owner: a late KILL would hit whoever has the number then."""
        with tempfile.TemporaryDirectory() as tmp:
            before = set(threading.enumerate())   # a timer of an earlier test can still be ending
            result = run_streaming(["sleep", "600"], tmp, Path(tmp) / "o", Path(tmp) / "e", 0.3)
            self.assertTrue(result["timed_out"])
            time.sleep(0.2)
            self.assertEqual([t for t in threading.enumerate() if isinstance(t, threading.Timer) and t not in before], [])

    def test_without_a_subreaper_no_single_process_is_signalled(self):
        self.family.whole = False
        self.assertIsNone(self.family.signal(self.child(start_new_session=True), signal.SIGTERM))
        self.assertIsNone(self.family.signal(self.child(start_new_session=True), signal.SIGTERM, group=True))
        self.assertEqual(self.sent, [])

    @unittest.skipUnless(LINUX, "reads /proc")
    def test_a_wrong_process_list_reaches_nobody_else(self):
        """The list names everyone as a child of the owner: the kernel is asked, and only the real one is hit."""
        mine, stranger, me = self.child(start_new_session=True), self.grandchild(), os.getpid()
        real, children = worker_owner._proc_table(), self.own_children()
        everyone = {pid: (me, group, "S") for pid, (_, group, _) in real.items()}
        crowd = {pid: (me, pid, "S") for pid in range(2 ** 22 + 1, 2 ** 22 + 5000)}
        for name, table in {"all are children": {0: (me, 0, "S"), 1: (me, 1, "S"), -1: (me, -1, "S"), **everyone}, "empty": {},
                            "none": None, "thousands": {**everyone, **crowd}}.items():
            with self.subTest(name), mock.patch.object(worker_owner, "_proc_table", return_value=table), \
                    mock.patch.object(worker_owner, "FORCE_SECONDS", 0.1), mock.patch.object(self.family, "collect", return_value=False):
                del self.sent[:]
                left = self.family._end_children(0.05)
                self.assertLessEqual(set(self.sent), {mine, -mine, *children})
                self.assertNotIn(stranger, self.sent)
                self.assertTrue(left)

    def own_children(self):
        """This process's direct children, by /proc, and the groups they are in: other tests leave some."""
        rows = {pid: row for pid, row in worker_owner._proc_table().items() if row[0] == os.getpid()}
        return set(rows) | {-row[1] for row in rows.values()} - {-os.getpgrp()}

    def test_only_a_members_version_makes_a_member(self):
        """Numbers: id, version, starter, ended. The worker is 200, version 2000; its owner 199, version 1990."""
        launchd, ajx, owner, worker = 7, 500, 1990, 2000
        base = {50: (50, ajx, launchd, False), 199: (199, owner, ajx, False), 200: (200, worker, owner, False)}

        def look(rows, family=None):
            if family is None:
                family = worker_owner._Family()
                family.whole, family.blind, family.forks = False, False, None
                family.members, family.versions = {200}, {worker: 200}
            everyone = {pid: worker_owner._Relative(*row) for pid, row in {**base, **rows}.items()}
            with mock.patch.object(worker_owner, "_relatives", return_value=everyone):
                return sorted(family.look()), family

        for name, rows, more in (
                ("a child", {300: (300, 3000, worker, False)}, [300]),
                ("an orphan that started a program", {301: (301, 3010, worker, True), 302: (302, 3999, 3010, False)}, [302]),
                ("children in any order", {304: (304, 3040, 3030, False), 303: (303, 3030, worker, False)}, [303, 304]),
                ("the owner's own helper", {305: (305, 3050, owner, False)}, []),
                ("a service, and a child of the kernel", {306: (306, 3060, launchd, False), 307: (307, 3070, 0, False)}, []),
                ("a sister of ajx", {308: (308, 3080, ajx, False)}, []),
                ("its parent was never seen", {309: (309, 3090, 3085, False)}, []),
                ("older than who should have started it", {310: (100, 3100, worker, False)}, [])):
            with self.subTest(name):
                self.assertEqual(look(rows)[0], [200, *more])
        # A middle one that is gone at the next look, and one that started a program in between.
        _, family = look({311: (311, 3110, worker, False)})
        look({311: (311, 3111, worker, False)}, family)
        self.assertEqual(look({312: (312, 3120, 3110, False), 313: (313, 3130, 3111, False)}, family)[0], [200, 312, 313])
        self.assertEqual(look({311: (500, 5000, launchd, False)}, family)[0], [200])  # another process got its pid
        with self.assertRaises(OSError):  # the numbers came round
            look({400: (400, 3110, launchd, False)}, family)
        self.assertTrue(family.blind)
        with self.assertRaises(OSError):
            look({401: (401, worker, launchd, False)})

    def test_the_own_group_on_a_mac_is_empty_only_when_nobody_new_comes(self):
        """Group 9 as the system lists it, one list after the other, and who of it lives."""
        for name, lists, alive, want in (
                ("one ends and leaves a child", [[9, 1], [9, 2]], {2}, 1), ("ended ones stay", [[9, 3], [9, 3]], set(), 0),
                ("nobody", [[9]], set(), 0), ("a cut list", [[4]], {4}, None), ("two live", [[9, 5, 6]], {5, 6}, 2),
                ("a chain without end", [[9, pid] for pid in range(10, 20)], set(), 1)):
            with self.subTest(name), mock.patch.object(worker_owner.sys, "platform", "darwin"), \
                    mock.patch.object(worker_owner, "_listed", side_effect=lists), \
                    mock.patch.object(worker_owner, "_relative", lambda pid, alive=alive: worker_owner._Relative(pid, 1, 1, pid not in alive)):
                self.assertEqual(worker_owner._group_members(9), want)

    def test_the_kill_line_is_only_for_numbers_the_owner_gave_a_moment_ago(self):
        record, now = Path(self.enterContext(tempfile.TemporaryDirectory())) / "r.json", int(time.time())
        for at, command in ((now, True), (now - 3600, False), (now + 3600, False), (None, False)):
            with self.subTest(at=at):
                write_json(record, {"stopped": True, "left": ["123 (my prog)", "456"], "left_at": at})
                text = worker_owner.unproven_reason(record)
                self.assertEqual(("`ps -p 123,456`" in text, "`kill 123 456`" in text), (command, command), text)
                self.assertIn("123 (my prog), 456. ", text)
                self.assertEqual("UTC" in text, at is not None)

    def test_the_mac_reader_only_reads(self):
        """On a Mac the same library also sends signals to processes."""
        text = Path(worker_owner.__file__).read_text()
        self.assertEqual(sorted(re.findall(r"\bproc_[a-z_]+", re.sub("struct proc_[a-z]+", "", text))),
                         ["proc_listpids"] + ["proc_pidinfo"] * 4)
        self.assertNotIn("syscall", text)

    def test_the_program_name(self):
        sleeper = subprocess.Popen(["sleep", "600"], start_new_session=True)
        self.addCleanup(sleeper.wait)
        self.addCleanup(sleeper.kill)
        ended = subprocess.Popen(["true"])
        ended.wait()
        self.assertEqual((worker_owner._name(sleeper.pid), worker_owner._name(ended.pid)), (f"{sleeper.pid} (sleep)", str(ended.pid)))
        self.assertTrue(worker_owner._program(1), "a process of another user has no name")

    def test_there_is_one_place_that_signals(self):
        text = Path(worker_owner.__file__).read_text()
        self.assertEqual(text.count("os.kill"), text.count("_send = os.kill ") + text.count("os.killpg(group, 0)"))
        self.assertEqual(text.count("_send("), 1)


if __name__ == "__main__":
    unittest.main()
