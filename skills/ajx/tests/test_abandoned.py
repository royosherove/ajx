"""An attempt whose ajx is gone is never "running"; the same table as internal/runner/abandoned_test.go."""

import json
import os
import socket
import sys
import tempfile
import unittest
from pathlib import Path

sys.path.insert(0, str(Path(__file__).resolve().parents[1] / "lib"))

import _guard  # noqa: F401, E402  (no test starts a real agent program)
from ajx import abandoned, envcheck, runner, worker_owner  # noqa: E402
from ajx.util import now, write_json  # noqa: E402


class AbandonedTest(unittest.TestCase):
    def test_only_a_lock_that_an_ajx_at_work_could_hold_counts(self):
        def lock(host, pid, at):
            return json.dumps({"host": host, "pid": pid, "at": at, "started": worker_owner.process_start(pid)[0]})

        plan = {"cells": [{"id": "a", "harness": "h"}], "trial": {"order_seed": 0, "repetitions": 1}}
        here, dead = socket.gethostname(), (1 << 22) + 7  # above the highest pid of either system
        for what, text, gone in (
                ("no lock", None, True),
                ("an empty lock", "", True),
                ("the lock of a dead ajx", lock(here, dead, "2026-01-02T09:59:59.000Z"), True),
                ("the ajx that began the stage", lock(here, os.getpid(), "2026-01-02T09:59:59.000Z"), False),
                ("another process that has its pid now", json.dumps({"host": here, "pid": os.getpid(), "started": "1",
                                                                     "at": "2026-01-02T09:59:59.000Z"}), True),
                ("an ajx that came later", lock(here, os.getpid(), "2026-01-02T10:00:01.000Z"), True),
                ("a live ajx, no time", lock(here, os.getpid(), ""), False),
                ("another machine", lock("elsewhere", dead, "2026-01-02T10:00:01.000Z"), False),
                ("a lock that was cut", "{", True),  # a full disk or a crash: it proves no ajx at work
                ("a lock with no record in it", "{}", True)):
            with self.subTest(what), tempfile.TemporaryDirectory() as temp:
                run = Path(temp) / "runs" / "a-r1"
                run.mkdir(parents=True)
                if text is not None:
                    (Path(temp) / ".lock").write_text(text)
                state = {"stages": {"prepare": {"status": "done"},
                                    "execute": {"status": "running", "started_at": "2026-01-02T10:00:00.000Z"}}}
                write_json(run / "state.json", state)
                found = abandoned.look(run, state)
                self.assertEqual(bool(found), gone)
                if found:
                    self.assertIn("cannot tell whether its worker still runs; its cleanup did not run. Repair it with: "
                                  "ajx run 't' --runs a-r1", abandoned.text(found, "a-r1", abandoned.repair(found, plan, "t", temp, "a-r1", True)))
                write_json(run / "state.json", {"stages": {"execute": {"status": "done"}}})
                self.assertIsNone(abandoned.look(run, state), "it finished between the two reads")

    def test_a_run_without_its_lock_file_is_not_abandoned(self):  # it still holds its second lock
        with tempfile.TemporaryDirectory() as temp:
            run, lock = Path(temp) / "runs" / "a-r1", runner.acquire_lock(temp)
            run.mkdir(parents=True)
            state = {"stages": {"execute": {"status": "running", "started_at": now()}}}
            write_json(run / "state.json", state)
            for text in (None, "", "{", "{}"):
                (Path(temp) / ".lock").unlink(missing_ok=True)
                if text is not None:
                    (Path(temp) / ".lock").write_text(text)
                self.assertIsNone(abandoned.look(run, state), text)
            runner.release_lock(lock)
            self.assertTrue(abandoned.look(run, state))

    def test_a_cut_check_takes_the_older_doubt_along(self):  # the same table as internal/envcheck/was_cut_test.go
        doubt = "2 check(s) hit credential errors; 1 check(s) have a note on what they saw; the worker reached the time limit"
        for status, outcome, words in (("done", "failed", doubt), ("running", "check_cut", ""),
                                       ("interrupted", "check_cut", ""), ("error", "check_cut", "")):
            with self.subTest(status):
                state = {"execute": {"timed_out": True}, "stages": {"verify": {"status": status}}}
                self.assertEqual(envcheck.task_outcome("failed", state), outcome)
                self.assertEqual(envcheck.verdict_doubt("failed", ["a", "b"], state, {"check_notes": ["n"]}), words)
                self.assertEqual(envcheck.was_cut(state), outcome == "check_cut")


if __name__ == "__main__":
    unittest.main()
