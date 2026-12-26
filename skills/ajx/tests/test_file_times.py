"""A file's time against the times in which the attempts ran: the cases of internal/spec/filetimes_test.go."""

import hashlib
import json
import os
import sys
import tempfile
import unittest
from datetime import datetime, timezone
from pathlib import Path
from unittest import mock

sys.dont_write_bytecode = True
sys.path.insert(0, str(Path(__file__).resolve().parents[1] / "lib"))

import _guard  # noqa: F401, E402  (no test starts a real agent program)
import _testenv  # noqa: F401, E402  (own HOME, TMPDIR and sign-in variables)
from ajx import inputfiles, outside_links  # noqa: E402

SHARED = json.loads((Path(__file__).resolve().parent / "fixtures" / "file_times.json").read_text())


def write(value, *path):
    file = Path(*path)
    file.parent.mkdir(parents=True, exist_ok=True)
    file.write_text(json.dumps(value))


class FileTimesTest(unittest.TestCase):
    def setUp(self):
        temp = tempfile.TemporaryDirectory()
        self.addCleanup(temp.cleanup)
        self.root = Path(temp.name).resolve()

    def test_a_files_time_at_the_edge_of_a_run_time(self):
        run = self.root / "runs" / "a-r1"
        write(SHARED["setup"], run, "setup.json")
        write(SHARED["verify"], run, "verify.json")
        times = inputfiles._CommandTimes(self.root, SHARED["record"])
        for case in SHARED["edges"]:
            at = case["at"][0] * 10**9 + case["at"][1]
            with self.subTest(case["name"]):
                self.assertEqual((times.during(at), times.before_checks(at)), (case["during"], case["before_checks"]))
        for case in SHARED["ends"]:
            write([{"started_at": case["end"], "stopped_at": case["end"]}], run, "setup.json")
            times, at = inputfiles._CommandTimes(self.root, SHARED["record"]), case["at"][0] * 10**9 + case["at"][1]
            with self.subTest(case["end"]):
                self.assertEqual((times.during(at), times.during(at + 1)), (True, False))

    def test_a_new_file_is_judged_by_its_time_not_by_when_ajx_looks(self):
        for n, case in enumerate(SHARED["files"]):
            root = self.root / str(n)
            out, file = root / "out", root / "cases" / "new.flag"
            write({}, root, "cases", "a.json")
            file.write_text(case["text"])
            info = file.stat()

            def at(ms):
                return datetime.fromtimestamp(max(info.st_mtime, info.st_ctime) + ms / 1000, timezone.utc).isoformat(timespec="milliseconds")

            write({"window": {"start": at(case["window"][0]), "end": at(case["window"][1])}}, out, "runs", "a-r1", "verify.json")
            write({}, out, "runs", "a-r1", "state.json")
            during = {"trial/cases/new.flag": [f"{hashlib.sha256().hexdigest()} 0", "unsure"]} if case.get("noted_empty") else {}
            write({"schema_version": 1, "during": during, "ended_at": at(-9500), "recorded_at": at(-10000),
                   "ajx_files": [], "files": {"trial": {"cases/a.json": "x"}}}, out, inputfiles.INPUTS_FILE)
            with self.subTest(case["name"]), mock.patch.object(inputfiles, "_compare_settings"), \
                    mock.patch.object(inputfiles, "_compare_agent_folders"), \
                    mock.patch.object(inputfiles, "_STARTED", info.st_mtime + case["began"] / 1000):
                check = inputfiles.check({"path": str(root / "trial.toml"), "task": {}, "cells": [],
                                          "trial": {"output_dir": str(out), "workspace_root": str(self.root / "ws")}})
                ours = [[name for name in names if name.startswith("cases/new.flag")] for names in (check.changed, check.unsure)]
                self.assertEqual(ours, [case.get("changed", []), case.get("unsure", [])])

    def test_two_files_with_the_same_time_ahead_of_the_clock_are_read(self):
        a, b, ahead = self.root / "a", self.root / "b", 4_000_000_000
        a.write_text("one")
        b.write_text("two")
        for file in (a, b):
            os.utime(file, (ahead, ahead))
        since = max(a.stat().st_ctime, b.stat().st_ctime) + 60
        self.assertFalse(outside_links._same_thing(a, b, a.stat(), b.stat(), since))


if __name__ == "__main__":
    unittest.main()
