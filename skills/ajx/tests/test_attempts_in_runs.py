"""A folder of the person in runs/ is no attempt, and an attempt that lost its state is one (fault H942)."""

import json
import os
from pathlib import Path
import tempfile
import unittest
from unittest import mock

import _guard  # noqa: F401, E402  (no test starts a real agent program)

from ajx import spec as specmod

SHARED = json.loads((Path(__file__).parent / "fixtures" / "attempts_in_runs.json").read_text())


class AttemptsInRunsTest(unittest.TestCase):
    def test_a_folder_of_the_person_in_runs_is_no_attempt(self):
        with tempfile.TemporaryDirectory() as tmp, mock.patch.dict(os.environ, {"XDG_STATE_HOME": f"{tmp}/state"}):
            out = Path(tmp) / "out"
            for name, files in {**SHARED["person"], **SHARED["attempt"]}.items():
                (out / "runs" / name).mkdir(parents=True)
                for file, text in files.items():
                    path = out / "runs" / name / file
                    path.parent.mkdir(exist_ok=True)
                    path.mkdir() if file.endswith("/") else path.write_text(text)
            (out / "matrix-plan.json").write_text(json.dumps({"order": ["a-r1", "a-r2", "a-r3", "a-r4"]}))
            spec = {"trial": {"repetitions": 2, "order_seed": 1}, "cells": [{"id": "a"}]}
            self.assertEqual([path.name for path in specmod.attempts_in(out, spec)], sorted(SHARED["attempt"]))
            self.assertEqual([specmod.in_plan(out, spec, "a-r4"), specmod.in_plan(out, spec, "a-r2"), specmod.in_plan(out, None, "a-r4")], [False, True, True])
            with self.assertRaises(FileNotFoundError):
                specmod.attempts_in(out / "none", spec)


if __name__ == "__main__":
    unittest.main()
