"""A check that asks git says something about the work, and no attempt sees what another left (Go: internal/runner/git_checks_test.go)."""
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
from ajx import git_checks, runner, spec as specmod  # noqa: E402

CASES = json.loads((HERE / "fixtures" / "git_truth.json").read_text())["cases"]
GIT = {"GIT_CONFIG_GLOBAL": os.devnull, "GIT_CONFIG_NOSYSTEM": "1", "GIT_AUTHOR_NAME": "t", "GIT_AUTHOR_EMAIL": "t@example.com",
       "GIT_COMMITTER_NAME": "t", "GIT_COMMITTER_EMAIL": "t@example.com"}


class GitChecksTests(unittest.TestCase):
    def test_what_git_answers_counts(self):
        for case in CASES:
            with self.subTest(case["name"]), tempfile.TemporaryDirectory() as tmp:
                root = Path(tmp).resolve()
                with mock.patch.dict(os.environ, {**GIT, "AJX_ONCE": f"{root}/once"}):
                    self.one(case, root)

    def one(self, case, root):
        done = subprocess.run(["sh", "-c", case["make"]], cwd=root, capture_output=True, text=True)
        self.assertEqual(done.returncode, 0, done.stderr)
        before = self.files(root / "proj")
        (root / "trial").mkdir()
        (root / "trial/task-prompt.md").write_text("x\n")
        (root / "trial/trial.toml").write_text(
            f'[trial]\nid = "t"\nproduct = "p"\nworkspace_root = "{root}/ws"\nrepetitions = {len(case["outcomes"])}\n[task]\nprompt_file = "task-prompt.md"\n'
            f'fixture_dir = "../proj"\n[[setup]]\nrun = {json.dumps(case["setup"])}\n[[verify]]\nname = "c"\nrun = {json.dumps(case["check"])}\n'
            f'[adapters.sh1]\nversion = ["true"]\nexecute = ["/bin/sh", "-c", {json.dumps(case["worker"])}]\n[[cells]]\nid = "a"\nharness = "sh1"\n')
        spec = specmod.load(root / "trial/trial.toml")
        warned = git_checks.warnings(spec)
        self.assertEqual(len(warned), bool(case["warn"]), warned)
        self.assertIn(case["warn"], "".join(warned))
        for rep, want in enumerate(case["outcomes"], 1):
            run = runner.Run(spec, spec["cells"][0], rep, lambda line: None)
            run.go(["prepare", "execute", "verify", "teardown", "archive"])
            if why := run.state["stages"]["prepare"].get("error"):
                self.assertIn(want, why)
                continue
            verify = json.loads((run.run_dir / "verify.json").read_text())
            said = "\n".join(verify["check_notes"] + [c["detail"] for c in verify["checks"] if c.get("not_made")])
            self.assertEqual((verify["outcome"], bool(said)), (want, bool(case["note"])), verify["checks"])
            self.assertIn(case["note"], said)
        self.assertEqual(self.files(root / "proj"), before)

    @staticmethod
    def files(folder):
        return {str(p): os.readlink(p) if p.is_symlink() else p.read_bytes() for p in Path(folder).resolve().rglob("*") if p.is_symlink() or p.is_file()}


if __name__ == "__main__":
    unittest.main()
