"""A worker whose ajx was killed and whose reports are gone, and the model calls that a start says it makes. The parity
tests run both CLIs through it (internal/parity/left_worker_parity_test.go)."""

import fcntl
import json
import os
import socket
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
sys.path.insert(0, str(Path(__file__).resolve().parents[1] / "lib"))
from ajx import owner, kept, left_worker, runner, spec as specmod, util, worker_owner  # noqa: E402


class LeftRecordTest(unittest.TestCase):
    """A record names a process by its number. After a restart, or some days, that is another program: it is never
    signalled, and the record blocks nobody for good. internal/runner/leftworker_test.go has the same cases."""

    def setUp(self):
        folder = tempfile.TemporaryDirectory()
        self.addCleanup(folder.cleanup)
        self.dir = Path(folder.name).resolve()
        (self.dir / "left").mkdir()
        patch = mock.patch.object(worker_owner, "LEFT_DIR", str(self.dir / "left"))
        patch.start()
        self.addCleanup(patch.stop)
        self.stranger = subprocess.Popen(["sleep", "300"], start_new_session=True)
        self.addCleanup(self.stranger.wait)
        self.addCleanup(self.stranger.kill)
        self.out = self.dir / "out"
        self.trial = str(self.dir / "trial.toml")
        self.name = specmod.output_name(self.trial, str(self.out))

    def keep(self, text=None, **more):
        record = {"version": 1, "pid": self.stranger.pid, "host": socket.gethostname(), "started": "another start", "token": "a" * 64,
                  "socket": "/nowhere/.ajx-worker-1/control.sock", "stopped": False, "output": str(self.out), "trial": self.trial, "trial_folder": dict(zip(("dev", "ino"), util.file_id(self.dir))),
                  "run": "c-r1", "stage": "execute", "at": "2026-01-01T00:00:00Z", **more}
        path = worker_owner.left_folder() / worker_owner.left_name(self.name, record["token"])
        path.parent.mkdir(mode=0o700, exist_ok=True)
        path.write_text(json.dumps(record) if text is None else text, encoding="utf-8")
        return path

    def test_the_number_of_a_stranger(self):
        path = self.keep()
        self.assertEqual(left_worker.look(self.out, self.name), [])
        self.assertFalse(path.exists())
        for more in ({"started": worker_owner.process_start(self.stranger.pid)[0]}, {"host": "elsewhere", "started": "x"}):
            with self.subTest(**more):
                path = self.keep(**more)
                text = left_worker.text(left_worker.look(self.out, self.name), own=True)
                self.assertIn(" MAY STILL RUN, ", text)
                self.assertIn(f"delete {path.with_name('*-' + path.name.rpartition('-')[2])} and go on.", text)
                self.assertIn(f"ajx run '{self.trial}' --end-left-worker", text)
                self.assertIn(f"--end-left-worker --output '{self.out}'", left_worker.text(left_worker.look(self.out, self.name), own=False))
                if "host" in more:   # the other one waits for its owner's answer
                    self.assertEqual(left_worker.end(self.out, self.name, lambda line: None), (0, 1))
                path.unlink()
                self.assertEqual(left_worker.look(self.out, self.name), [])
        self.assertIsNone(self.stranger.poll())

    def test_only_the_folder_that_started_it_ends_it(self):
        """A path is no proof of whose worker it is. internal/runner/leftworker_test.go has the same table."""
        mine, other, later, record = (self.dir / name for name in ("mine", "other", "later", "left.json"))
        mine.mkdir(), other.mkdir()
        time.sleep(0.05)   # a disk counts time in steps
        record.write_text("{}")
        later.mkdir()
        while owner._born(later) <= record.stat().st_mtime_ns:   # one that was made after the start
            later.rmdir(), later.mkdir()
        number = lambda path: dict(zip(("dev", "ino"), util.file_id(path)))  # noqa: E731
        for what, folder, at, trial, silent, answer in (
                ("the folder itself", number(mine), mine, mine, False, (True, True)),
                ("renamed since", number(mine), self.dir / "gone", mine, False, (True, True)),
                ("renamed since, no trial named", number(mine), other, "", False, (False, True)),
                ("no trial named, it stands", number(mine), mine, "", False, (True, True)),
                ("another folder at its path", number(other), mine, mine, False, (False, True)),
                ("a later one with the number of a deleted", number(later), later, later, False, (False, True)),
                ("another disk", {**number(mine), "dev": "another"}, mine, mine, False, (False, True)),
                ("a disk that does not tell", number(mine), mine, mine, True, (False, False)),
                ("an older ajx", None, mine, mine, False, (False, False)),
                ("a damaged note", [1], mine, mine, False, (False, False))):
            with self.subTest(what), mock.patch.object(owner, "_born", (lambda path: 0) if silent else owner._born):
                one = {"trial": f"{at}/trial.toml", "trial_folder": folder, "path": str(record), "on_record": ""}
                self.assertEqual(left_worker._started_by(one, trial and f"{trial}/trial.toml"), answer)

    def test_an_owner_that_ends_after_it_answered(self):
        """It gives no answer while it ends: that is no doubt. internal/runner/leftworker_test.go has the same case."""
        with tempfile.TemporaryDirectory(prefix=".ajx-worker-", dir="/tmp") as control:
            path = self.keep(started=worker_owner.process_start(self.stranger.pid)[0], socket=control + "/control.sock")
            server = socket.create_server(control + "/control.sock", family=socket.AF_UNIX)
            server.settimeout(10)

            def owner():
                until = time.monotonic() + 0.8
                while time.monotonic() < until:
                    client = server.accept()[0]
                    with client, client.makefile("rb") as lines:
                        lines.readline()
                        client.sendall(json.dumps({"pid": self.stranger.pid, "ended": True}).encode() + b"\n")
                server.close()
                time.sleep(0.4)
                Path(control, "ended.json").write_text(json.dumps({"token": "a" * 64}), encoding="utf-8")

            thread = threading.Thread(target=owner)
            thread.start()
            self.assertEqual(left_worker.look(self.out, self.name), [])
            thread.join()
            self.assertFalse(path.exists())

    def test_a_file_that_is_no_record(self):
        for text in ("", '{"version": 1, "pi', "[1]", '{"version":1,"pid":1}'):
            with self.subTest(text):
                self.keep(text)
                self.assertEqual(left_worker.look(self.out, self.name), [])


    def test_a_comparison_on_record(self):
        """internal/runner/leftworker_test.go has the same cases."""
        gone = {"pid": os.getpid(), "started": "another start", "at": "2026-01-01T00:00:00Z"}
        runs = {"pid": os.getpid(), "started": worker_owner.process_start(os.getpid())[0], "at": util.now()}
        first = self.dir / "first" / "synthesize.process.json"
        path = self.out / "synthesis" / "synthesize.process.json"
        for what, more, told in (("its ajx is gone", {"by": gone}, True), ("its ajx is at work", {"by": runs}, False),
                                 ("of another machine", {"by": gone, "host": "elsewhere"}, False), ("a copy", {"by": gone, "record": str(first)}, False),
                                 ("of an older ajx", {}, True), ("an older ajx at work", {"lock": True}, False),
                                 ("in another container", {"by": gone, "lock": True}, False),   # its number says nothing here
                                 ("it has ended", {"by": gone, "stopped": True}, False), ("beside another run", {"by": gone, "beside": True}, True)):
            with self.subTest(what):
                record = {"version": 1, "pid": self.stranger.pid, "host": socket.gethostname(), "started": worker_owner.process_start(self.stranger.pid)[0],
                          "token": "b" * 64, "socket": "/nowhere/.ajx-worker-1/control.sock", "stopped": False, **more}
                for file in (path, first):
                    file.parent.mkdir(parents=True, exist_ok=True)
                    file.write_text(json.dumps(record), encoding="utf-8")
                (self.out / ".lock").unlink(missing_ok=True)
                if "beside" in more:   # the parent stands for another ajx
                    (self.out / ".lock").write_text(json.dumps({"pid": os.getppid(), "host": socket.gethostname(), "at": util.now()}), encoding="utf-8")
                with open(self.out / ".report.lock", "w") as lock:
                    if "lock" in more:
                        fcntl.flock(lock, fcntl.LOCK_EX)
                    problem, call = left_worker.texts(self.out, None, "/t/trial.toml", True)
                self.assertEqual(problem, "")
                self.assertEqual(call.startswith(left_worker.COMPARISON + ", started "), told, call)
                self.assertEqual(f"delete {path} and go on." in call, told, call)
        self.assertIsNone(self.stranger.poll())

    def test_the_next_launch_drops_the_notes_of_what_has_ended(self):
        """internal/util/left_test.go has the same cases."""
        over = subprocess.Popen(["true"], start_new_session=True)
        over.wait()
        for what, more, stays in (("ended", {"pid": over.pid}, False), ("runs", {}, True), ("ended in a container", {"pid": over.pid, "container": {"id": "c" * 64}}, True),
                                  ("on another machine", {"pid": over.pid, "host": "elsewhere"}, True)):
            with self.subTest(what):
                path = self.keep(**more)
                worker_owner._drop_ended_copies()
                self.assertEqual(path.exists(), stays)


class ReportCallsTest(unittest.TestCase):
    def test_how_many_model_calls_a_plain_start_makes_at_most(self):
        """internal/runner/leftworker_test.go has the same table."""
        told, own = {"journey_provenance": "EDITORIAL"}, {"journey_provenance": "self-narrated: x"}
        session = {"execute": {"session_id": "s"}}
        for stages, more, asks, to_start, can, cannot in (
                ("", {}, "", True, 3, 2),
                ("execute=error", {}, "", False, 0, 0),
                ("execute=running", {}, "", False, 3, 2),
                ("execute=interrupted", {}, "", False, 2, 2),
                ("execute=done", session, "", False, 3, 2),
                ("execute=done narrate=interrupted", session, "", False, 3, 2),
                ("execute=done normalize=error narrate=done extract=done", {**session, "journey_provenance": "unavailable"}, "skipped: x", False, 3, 2),
                ("execute=done narrate=done", told, "", False, 1, 1),
                ("execute=done narrate=done extract=error", told, "", False, 1, 1),
                ("execute=done narrate=done extract=done", told, "failed: x", False, 1, 1),
                ("execute=done narrate=done extract=done", told, "ok", False, 0, 0),
                ("execute=done narrate=error extract=done", own, "ok", False, 2, 0),
                ("execute=done narrate=error extract=done", {**own, "archived": {"workspace": "w"}}, "ok", False, 0, 0)):
            with tempfile.TemporaryDirectory() as folder:
                if more.get("journey_provenance") not in (None, "unavailable"):
                    Path(folder, "journey.md").write_text("x", encoding="utf-8")
                if asks:
                    Path(folder, "asks.json").write_text(json.dumps({"extraction_status": asks}), encoding="utf-8")
                state = {**more, "stages": {name: {"status": status} for name, _, status in (one.partition("=") for one in stages.split())}}
                for harness, want in (("claude-code", can), ("copilot-cli", cannot)):
                    with self.subTest(harness=harness, stages=stages, more=more, asks=asks):
                        self.assertEqual(runner.report_calls(specmod.harness_for({"adapters": {}}, harness), state, folder, to_start), want)


if __name__ == "__main__":
    unittest.main()
