"""Where trial.workspace_root may lie. The Go suite runs the same cases (internal/spec/root_inside_test.go)."""

import json
import os
import re
import sys
import tempfile
import unittest
from pathlib import Path
from unittest import mock

HERE = Path(__file__).resolve().parent
sys.path.insert(0, str(HERE.parent / "lib"))

import _testenv  # noqa: F401, E402  (own HOME, TMPDIR and sign-in variables; no real agent program)
from ajx import root_inside, runner, spec as specmod  # noqa: E402

CASES = json.loads((HERE / "fixtures" / "root_inside.json").read_text())["cases"]


class RootInsideTests(unittest.TestCase):
    def put(self, path, text):
        path.parent.mkdir(parents=True, exist_ok=True)
        path.write_text(text)

    def look(self, case, top):
        for file in case.get("files", ()):
            name, given, text = file.partition("=")
            self.put(top / name, text if given else "a project\n")
        for link, target in case.get("links", {}).items():
            (top / target).mkdir(parents=True, exist_ok=True)
            (top / link).symlink_to(top / target)
        trial, task, profile, cells = "", "", case.get("profile"), '[[cells]]\nid = "a"\nharness = "claude-code"\n'
        if case.get("fixture"):
            task = f'fixture_dir = "{top / case["fixture"]}"\n'
        if case.get("output"):
            trial = f'output_dir = "{case["output"]}"\n'
        if case.get("sticky"):
            (top / case["sticky"]).chmod(0o1777)
        if profile:
            trial += 'environment = "e"\n'
            task += f'[environments.e]\nbackend = "{profile}"\n'
            cells = f'[auth.k]\ntype = "env"\n{cells}auth = "k"\nconfig = "clean"\n'
        if profile == "container":
            task += f'image = "sha256:{"a" * 64}"\n'
        folder = top / case["trial"]
        self.put(folder / "task-prompt.md", "x\n")
        self.put(folder / "trial.toml", (
            f'[trial]\nid = "t"\nproduct = "p"\nworkspace_root = "{case["root"].replace("@R@", str(top))}"\n{trial}'
            f'[task]\nprompt_file = "task-prompt.md"\n{task}{case.get("text", "").replace("@R@", str(top))}{cells}'))
        env = {"HOME": "" if case.get("home") == "-" else str(top / case.get("home", "home")), **({"TMPDIR": str(top / case["tmpdir"])} if case.get("tmpdir") else {})}
        before = os.getcwd()
        os.chdir(top / case.get("cwd", ""))
        try:
            with mock.patch.dict(os.environ, env):
                spec = specmod.load(folder / "trial.toml")
                cell = spec["cells"][0]
                return (specmod.root_problem(spec, [(cell, 1)]),
                        root_inside.root_says(spec) if root_inside.starts_here(spec, specmod.environment_for(spec, cell)) else "")
        finally:
            os.chdir(before)

    def test_where_the_workspace_root_may_lie(self):
        self.assertGreaterEqual(len(CASES), 30)
        for case in CASES:
            with self.subTest(case["name"]), tempfile.TemporaryDirectory(dir="/var/tmp", prefix="ajx-test-") as tmp:
                top = Path(tmp).resolve()
                refusal, warning = self.look(case, top)
                if "refuse" in case:
                    self.assertRegex(refusal, re.escape(f"set it to a folder outside {top / case['refuse']}") + r"(, or |\. )")
                    self.assertIn(str(top / case.get("names", "")), refusal)
                else:
                    self.assertEqual(refusal, "")
                    if "warn" in case:
                        self.assertIn(f"inside the folder of {top / case['warn']}: ", warning)
                    else:
                        self.assertEqual(warning, "")

    def test_an_attempt_cut_before_its_setup_is_a_new_one(self):
        """It is prepared again in a new folder, so it is asked where that lies. The Go suite has the same cases."""
        for state, begun in (({"setup_started": False}, False), ({"setup_started": True}, True),
                             ({"environment_contract_sha256": "x", "setup_started": False}, True)):
            self.assertEqual(bool(runner._has_begun({"setup": [{}]}, state, "interrupted", None)), begun, state)

    def test_the_refusal_names_an_attempt_that_an_older_ajx_cut_in_setup(self):
        """With a changed trial file it could not be ended any more. The Go suite has the same test."""
        with tempfile.TemporaryDirectory() as tmp:
            top = Path(tmp).resolve()
            self.put(top / "compose.yml", "services: {}\n")
            self.put(top / "task-prompt.md", "x\n")
            self.put(top / "trial.toml", (
                f'[trial]\nid = "t"\nproduct = "p"\noutput_dir = "own"\nrepetitions = 2\nworkspace_root = "{top}/ws"\n[task]\nprompt_file = '
                '"task-prompt.md"\n[[setup]]\nrun = "true"\n[[cells]]\nid = "a"\nharness = "claude-code"\n'))
            self.put(top / "own/runs/a-r1/state.json", '{"stages": {"prepare": {"status": "running"}}, "owned_paths": []}')
            spec = specmod.load(top / "trial.toml")
            said = runner.root_problem(spec, specmod.run_plan(spec))
            self.assertIn(str(top / "compose.yml"), said)
            self.assertIn("finish what was begun (a-r1)", said)


if __name__ == "__main__":
    unittest.main()
