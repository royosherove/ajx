"""Which checks lead to a file that ajx does not compare: the cases of internal/spec/checks_outside_test.go."""

import json
import os
import sys
import tempfile
import unittest
from pathlib import Path
from unittest import mock

sys.dont_write_bytecode = True
sys.path.insert(0, str(Path(__file__).resolve().parents[1] / "lib"))

import _guard  # noqa: F401, E402  (no test starts a real agent program)
import _testenv  # noqa: F401, E402  (own HOME, TMPDIR and sign-in variables)
from ajx import inputfiles  # noqa: E402

CASES = json.loads((Path(__file__).resolve().parent / "fixtures" / "checks_outside.json").read_text())["cases"]


class ChecksOutsideTest(unittest.TestCase):
    def test_a_checks_way_out_of_the_compared_folders_is_named(self):
        for case in CASES:
            with self.subTest(case["run"], script=case.get("script")), tempfile.TemporaryDirectory() as temp:
                root = Path(temp).resolve()
                trial, script = root / "shop" / "ajx", case.get("script", "").replace("ROOT", str(root))
                for path, text in {"shop/scripts/check.sh": "true\n", "shop/Makefile": "check:\n", "shop/starter/a.txt": "a\n", "ws é's/checks/check.sh": "true\n",
                                   "ws/a.txt": "a\n", "shop/ajx/starter/a.txt": "a\n", "shop/ajx/expected.csv": "a\n", "shop/ajx/check.sh": script,
                                   "shop/ajx/checks/deep.sh": script, "shop/ajx/out/runs/a-r1/state.json": "{}"}.items():
                    (root / path).parent.mkdir(parents=True, exist_ok=True)
                    (root / path).write_text(text)
                (trial / "link.sh").symlink_to("../scripts/check.sh")

                def here(text, root=root):
                    return text.replace("ROOT", str(root))

                with mock.patch.dict(os.environ, {"HOME": str(root / "ws é's")}), mock.patch.object(inputfiles, "_compare_agent_folders"):
                    got = inputfiles.check({
                        "path": str(trial / "trial.toml"), "cells": [], "env": {name: here(value) for name, value in case.get("env", {}).items()},
                        "task": {"fixture_dir": here(case.get("fixture", "")) or str(trial / "starter")},
                        "trial": {"output_dir": str(trial / "out"), "workspace_root": here(case.get("workspace_root", "")) or str(root / "ws")},
                        "verify": [{"name": "plain", "type": "shell", "run": "true"}, {"name": "right", "type": "shell", "run": here(case["run"])}]})
                told = any(line.startswith("Not compared: files outside the trial folder that a check can read (checks: right).") for line in got.unsure_lines())
                self.assertEqual((told, got.outside), (case["outside"], ["right"] if case["outside"] else []))


if __name__ == "__main__":
    unittest.main()
