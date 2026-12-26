"""A check that asks git says something about the work, and no attempt sees what another left (Go: internal/runner/git_checks_test.go)."""
import json
import os
import re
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
        groups = {}   # cases of one project and one worker are checks of one attempt
        for case in CASES:
            groups.setdefault((case["make"], case["setup"], case["worker"], len(case["outcomes"])), []).append(case)
        for group in groups.values():
            with self.subTest(group[0]["name"]), tempfile.TemporaryDirectory() as tmp:
                root = Path(tmp).resolve()
                with mock.patch.dict(os.environ, {**GIT, "AJX_ONCE": f"{root}/once"}):
                    self.one(group, root)

    def one(self, group, root):
        case = group[0]
        done = subprocess.run(["sh", "-c", case["make"]], cwd=root, capture_output=True, text=True)
        self.assertEqual(done.returncode, 0, done.stderr)
        before = self.files(root / "proj")
        (root / "trial").mkdir()
        (root / "trial/task-prompt.md").write_text("x\n")
        (root / "trial/trial.toml").write_text(
            f'[trial]\nid = "t"\nproduct = "p"\nworkspace_root = "{root}/ws"\nrepetitions = {len(case["outcomes"])}\n[task]\nprompt_file = "task-prompt.md"\n'
            f'fixture_dir = "../proj"\n[[setup]]\nrun = {json.dumps(case["setup"])}\n'
            f'[adapters.sh1]\nversion = ["true"]\nexecute = ["/bin/sh", "-c", {json.dumps(case["worker"])}]\n[[cells]]\nid = "a"\nharness = "sh1"\n'
            + "".join(f'[[verify]]\nname = {json.dumps(one["name"])}\nrun = {json.dumps(one["check"])}\n' for one in group))
        spec = specmod.load(root / "trial/trial.toml")
        if case["setup"] == "as printed":   # each printed line, word for word, in the printed order
            printed = re.findall(r"\[\[setup\]\] (?:of its own )?(?:with )?run = ('[^'\n]+')", "\n".join([*git_checks.warnings(spec), *specmod.runner_warnings(spec, specmod.run_plan(spec, None))]))
            self.assertTrue(printed)
            trial = root / "trial/trial.toml"
            trial.write_text(trial.read_text().replace('[[setup]]\nrun = "as printed"\n', "".join(f"[[setup]]\nrun = {line}\n" for line in printed)))
            spec = specmod.load(trial)
        warned = git_checks.warnings(spec)
        warn = next((one["warn"] for one in group if one["warn"]), "")
        self.assertEqual(len(warned), bool(warn), warned)
        self.assertIn(warn, "".join(warned))
        for rep in range(1, len(case["outcomes"]) + 1):
            run = runner.Run(spec, spec["cells"][0], rep, lambda line: None)
            run.go(["prepare", "execute", "verify", "teardown", "archive"])
            for one, check in zip(group, json.loads((run.run_dir / "verify.json").read_text())["checks"], strict=True):
                outcome = "succeeded" if check["passed"] else "not_run" if check.get("not_made") else "failed"
                self.assertEqual(outcome, one["outcomes"][rep - 1], check)
        for one, check in zip(group, json.loads((run.run_dir / "verify.json").read_text())["checks"]):
            said = check["detail"] if check.get("not_made") else check.get("note") or ""
            self.assertEqual(bool(said), bool(one["note"]), check)
            self.assertIn(one["note"], said)
        self.assertEqual(self.files(root / "proj"), before)

    @staticmethod
    def files(folder):
        return {str(p): os.readlink(p) if p.is_symlink() else p.read_bytes() for p in Path(folder).resolve().rglob("*") if p.is_symlink() or p.is_file()}


if __name__ == "__main__":
    unittest.main()
