"""A folder that holds attempts takes no run with other checks, lifecycle commands or task inputs."""

import json
import os
import shutil
import sys
import tempfile
import unittest
from pathlib import Path
from unittest import mock

sys.dont_write_bytecode = True
sys.path.insert(0, str(Path(__file__).resolve().parents[1] / "lib"))

import _guard  # noqa: F401, E402  (no test starts a real agent program)
import _testenv  # noqa: F401, E402  (own HOME, TMPDIR and sign-in variables)
from ajx import runner, spec as specmod  # noqa: E402

DEMO = Path(__file__).resolve().parents[1] / "examples" / "console-demo"
FIRST = ["prepare", "execute", "verify", "teardown"]
CHANGED = "verification, setup, preflight, teardown or task inputs changed"
UNRECORDED = "no recorded task-input contract"
ADVICE = "use a new output directory, or request only cleanup stages"

# each change is one a person makes in trial.toml between two runs
CHANGES = {
    "verify": ('run = "cmp -s out.csv \\"$AJX_TRIAL_DIR/expected.csv\\""', 'run = "false"'),
    "verify name": ('name = "the check"', 'name = "a stricter check"'),
    "setup": ('[[setup]]\nrun = "true"', '[[setup]]\nrun = "echo other"'),
    "preflight": ('[[preflight]]\nrun = "true"', '[[preflight]]\nrun = "echo other"'),
    "teardown": ('[[teardown]]\nrun = "true"', '[[teardown]]\nrun = "echo other"'),
    "teardown removed": ('[[teardown]]\nrun = "true"', ""),
    "fixture": ('fixture_dir = "fixture"', 'fixture_dir = "fixture2"'),
    "materials": ('materials = ["orders-cli --help"]', 'materials = ["orders-cli --help", "a new note"]'),
    "identity_cmd": ('identity_cmd = "echo v1"', 'identity_cmd = "echo v2"'),
    "human": ('human = "unavailable"', 'human = "available"'),
}


class RerunInputsTest(unittest.TestCase):
    def setUp(self):
        temp = tempfile.TemporaryDirectory(prefix="ajx-rerun-inputs-")
        self.addCleanup(temp.cleanup)
        self.root = Path(temp.name).resolve() / "trial"
        shutil.copytree(DEMO, self.root)
        shutil.copytree(self.root / "fixture", self.root / "fixture2")
        spaces = tempfile.TemporaryDirectory()   # outside the starting files, which some tests set to the trial's folder
        self.addCleanup(spaces.cleanup)
        self.trial = self.root / "trial.toml"
        self.out = self.root / "out"
        self.trial.write_text(f"""
[trial]
id = "t"
product = "orders-cli"
workspace_root = {json.dumps(str(Path(spaces.name).resolve()))}
output_dir = "out"
timeout_seconds = 60

[task]
prompt_file = "task-prompt.md"
materials = ["orders-cli --help"]
fixture_dir = "fixture"
identity_cmd = "echo v1"
human = "unavailable"

[[setup]]
run = "true"

[[preflight]]
run = "true"

[[verify]]
name = "the check"
run = "cmp -s out.csv \\"$AJX_TRIAL_DIR/expected.csv\\""

[[teardown]]
run = "true"

[reporter]
harness = "console-demo"

[[cells]]
id = "demo"
harness = "console-demo"
""", encoding="utf-8")
        patch = mock.patch.dict(os.environ, {"AJX_DEMO_PACE": "0"})
        patch.start()
        self.addCleanup(patch.stop)

    def run_matrix(self, stages=FIRST, **kwargs):
        spec = specmod.load(self.trial, cleanup_only=runner.cleanup_only(stages))
        return runner.run_matrix(spec, stages=stages, log=lambda _line: None, synthesize=False, **kwargs)

    def edit(self, old, new):
        text = self.trial.read_text(encoding="utf-8")
        self.assertIn(old, text)
        self.trial.write_text(text.replace(old, new), encoding="utf-8")

    def evidence(self):
        return {str(p.relative_to(self.out)): p.read_bytes() for p in sorted(self.out.rglob("*"))
                if p.is_file() and p.name != ".ajx.lock"}

    def test_every_kind_of_change_is_refused_and_leaves_the_folder_as_it_was(self):
        self.run_matrix()
        before = self.evidence()
        self.assertIn("runs/demo-r1/verify.json", before)
        original = self.trial.read_text(encoding="utf-8")
        for kind, (old, new) in CHANGES.items():
            with self.subTest(kind):
                self.trial.write_text(original, encoding="utf-8")
                self.edit(old, new)
                for kwargs in ({}, {"stages": None}, {"stages": ["verify"]}, {"dry_run": True}):
                    with self.assertRaises(specmod.SpecError) as refused:
                        self.run_matrix(**kwargs)
                    self.assertIn(CHANGED, str(refused.exception))
                    self.assertIn(ADVICE, str(refused.exception))
                self.assertEqual(self.evidence(), before)

    def test_a_changed_plan_still_gets_its_cleanup_stages(self):
        self.run_matrix()
        recorded = json.loads((self.out / "matrix-plan.json").read_text())["task_inputs"]
        self.edit(*CHANGES["verify"])
        self.run_matrix(stages=["teardown", "release", "render", "archive"])
        self.assertEqual(json.loads((self.out / "matrix-plan.json").read_text())["task_inputs"], recorded)

    def test_an_unchanged_plan_resumes_and_takes_one_more_repetition(self):
        self.run_matrix()
        self.run_matrix(stages=None)
        self.edit('timeout_seconds = 60', 'timeout_seconds = 60\nrepetitions = 2')
        self.run_matrix()
        self.assertTrue((self.out / "runs" / "demo-r2" / "verify.json").is_file())

    def test_a_folder_with_no_attempts_takes_any_plan(self):
        self.run_matrix(dry_run=True)
        self.assertFalse(list(self.out.glob("runs/*/state.json")))
        self.edit(*CHANGES["verify"])
        self.run_matrix()
        self.assertEqual(json.loads((self.out / "matrix-plan.json").read_text())["task_inputs"]["verify"][0]["run"],
                         "false")

    def test_attempts_with_no_recorded_inputs_are_refused_with_the_way_out(self):
        self.run_matrix()
        plan = self.out / "matrix-plan.json"
        meta = json.loads(plan.read_text())
        del meta["task_inputs"]
        plan.write_text(json.dumps(meta))
        before = self.evidence()
        with self.assertRaises(specmod.SpecError) as refused:
            self.run_matrix(stages=None)
        self.assertIn(UNRECORDED, str(refused.exception))
        self.assertIn(ADVICE, str(refused.exception))
        self.assertEqual(self.evidence(), before)
        self.run_matrix(stages=["render", "archive"])
        self.assertNotIn("task_inputs", json.loads(plan.read_text()))

    def test_numbers_compare_by_value_and_a_truth_value_is_no_number(self):
        self.assertTrue(runner.same_inputs({"a": [1, {"b": 2.0}], "c": None}, {"c": None, "a": [1.0, {"b": 2}]}))
        for saved, current in ((True, 1), (1, True), (0, False), ([1], [1, 2]), ({"a": 1}, {"a": 1, "b": None}),
                               ("1", 1), (None, False), ([], {}), ({"a": 1}, {"b": 1})):
            self.assertFalse(runner.same_inputs(saved, current), (saved, current))


if __name__ == "__main__":
    unittest.main()
