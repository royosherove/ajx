"""Links to one place outside the project are told, before the worker and at the checks (Go: internal/runner/outside_links_test.go)."""
import json
import os
import subprocess
import sys
import tempfile
import unittest
from pathlib import Path
from unittest import mock

import _guard  # noqa: F401  (no test starts a real agent program)

HERE = Path(__file__).resolve().parent
sys.path.insert(0, str(HERE.parent / "lib"))
from ajx import outside_links, runner, spec as specmod  # noqa: E402

CASES = json.loads((HERE / "fixtures" / "outside_links.json").read_text())["cases"]
GIT = {"GIT_CONFIG_GLOBAL": os.devnull, "GIT_CONFIG_NOSYSTEM": "1", "GIT_AUTHOR_NAME": "t", "GIT_AUTHOR_EMAIL": "t@example.com",
       "GIT_COMMITTER_NAME": "t", "GIT_COMMITTER_EMAIL": "t@example.com"}


class OutsideLinksTests(unittest.TestCase):
    def test_links_to_one_place_outside_are_told(self):
        for case in CASES:
            with self.subTest(case["name"]), tempfile.TemporaryDirectory() as tmp, mock.patch.dict(os.environ, GIT):
                self.root = Path(tmp).resolve()
                self.sh(case["make"])
                (self.root / "trial").mkdir()
                (self.root / "trial/task-prompt.md").write_text("x\n")
                (self.root / "trial/trial.toml").write_text(
                    f'[trial]\nid = "t"\nproduct = "p"\nworkspace_root = "{self.root}/ws"\n[task]\nprompt_file = "task-prompt.md"\n'
                    f'fixture_dir = "../proj"\n[[setup]]\nrun = {json.dumps(case.get("first", "true"))}\n[[setup]]\nrun = {json.dumps(case["setup"])}\n[[verify]]\nname = "c"\nrun = {json.dumps(case["check"])}\n'
                    f'[adapters.sh1]\nversion = ["true"]\nexecute = ["/bin/sh", "-c", {json.dumps(case["worker"])}]\n[[cells]]\nid = "a"\nharness = "sh1"\n')
                self.spec = specmod.load(self.root / "trial/trial.toml")
                os.environ.update({k: v.replace("@R@", str(self.root)) for k, v in case.get("env", {}).items()})
                warned = outside_links.warnings(self.spec)
                self.assertEqual(len(warned), len(case["warn"]), warned)
                for text, want in zip(warned, case["warn"]):
                    self.assertIn(want, text)
                told = specmod.left_out_notes(self.spec)
                self.assertEqual(len(told), bool(case.get("hooks")), told)
                self.assertIn(case.get("hooks", ""), "".join(told))
                outcome, notes = self.verdict()
                self.assertEqual((outcome, bool(notes)), (case["outcome"], bool(case["note"])), notes)
                self.assertIn(case["note"], notes)

    def sh(self, command):
        done = subprocess.run(["sh", "-c", command], cwd=self.root, capture_output=True, text=True)
        self.assertEqual(done.returncode, 0, done.stderr)

    def verdict(self):
        run = runner.Run(self.spec, self.spec["cells"][0], 1, lambda line: None)
        run.go(["prepare", "execute", "verify", "teardown", "archive"])
        self.assertIsNone(run.state["stages"]["prepare"].get("error"))
        verify = json.loads((run.run_dir / "verify.json").read_text())
        return verify["outcome"], "\n".join(verify["check_notes"])


if __name__ == "__main__":
    unittest.main()
