"""An old verdict is never given as today's when the permissions, the sign-in or the product changed since."""

import hashlib
import json
import shutil
import sys
import unittest
from pathlib import Path

sys.dont_write_bytecode = True
sys.path.insert(0, str(Path(__file__).resolve().parents[1] / "lib"))

import _guard  # noqa: F401, E402  (no test starts a real agent program)
import _testenv  # noqa: F401, E402  (own HOME, TMPDIR and sign-in variables)
import test_input_files  # noqa: E402
import test_rerun_inputs  # noqa: E402  (its trial; importing the class would run its tests twice)
from ajx import inputfiles, runner, spec as specmod  # noqa: E402


class ChangedSettingsTest(unittest.TestCase):
    edit = test_rerun_inputs.RerunInputsTest.edit
    since = test_input_files.InputFilesTest.since
    run_matrix = test_input_files.InputFilesTest.run_matrix

    def setUp(self):
        test_rerun_inputs.RerunInputsTest.setUp(self)
        self.edit("[trial]", '[auth.gw]\ntype = "env"\nargs = ["--p=hunter2"]\nenv = { PIN = "4711" }\n\n[trial]')
        self.edit('harness = "console-demo"\n\n[[cells]]', 'harness = "console-demo"\nauth = "gw"\n\n[[cells]]')

    def said(self, **kwargs):
        lines = []
        spec = specmod.load(self.trial)
        inputfiles._MARKS.clear()
        runner.run_matrix(spec, log=lines.append, synthesize=False, **kwargs)
        return [line for line in lines if "cannot tell" in line]

    def refused(self, words):
        with self.assertRaises(specmod.SpecError) as refused:
            self.said()
        self.assertIn(words, str(refused.exception))
        return str(refused.exception)

    def test_no_value_of_a_sign_in_is_kept(self):
        self.edit('id = "demo"\nharness = "console-demo"', 'id = "demo"\nharness = "console-demo"\nauth = "gw"\nplugin_pin = "0815"')
        self.run_matrix()
        saved = "".join(p.read_text(errors="replace") for p in (self.out / inputfiles.INPUTS_FILE, self.out / "matrix-plan.json"))
        for value in (["--p=hunter2"], {"PIN": "4711"}, "0815"):
            text = json.dumps(value)
            self.assertNotIn(text, saved)
            for name in ("", "auth args\0", "auth env\0", "cell plugin_pin\0"):
                self.assertNotIn(hashlib.sha256((name + text).encode()).hexdigest(), saved)
        for old, new, words in (("hunter2", "hunter3", "[auth.gw] args of demo (changed)"),
                                ("0815", "0816", "the cell key plugin_pin of demo (changed)")):
            self.edit(old, new)
            self.assertEqual(self.since().changed, [words])
            self.assertNotIn(new, self.refused(words))
            self.edit(new, old)

    def test_a_folder_of_an_older_ajx_is_said_once_and_compared_from_then_on(self):
        self.edit('id = "demo"', 'id = "demo"\nauth = "gw"')
        self.run_matrix()
        path = self.out / inputfiles.INPUTS_FILE
        record, plan = json.loads(path.read_text()), json.loads((self.out / "matrix-plan.json").read_text())
        del record["settings"]["reporter"]
        for tags in record["settings"]["cells"].values():
            for name in [n for n in tags if n.startswith(("auth", "cell"))]:
                del tags[name]
        del plan["cells_contract"]["trial"]
        for cell in plan["cells_contract"]["cells"].values():
            del cell["permission_mode"], cell["permission_args"]
        path.write_text(json.dumps(record))
        (self.out / "matrix-plan.json").write_text(json.dumps(plan))
        state = json.loads((self.out / "runs" / "demo-r1" / "state.json").read_text())
        del state["cell_contract"]
        (self.out / "runs" / "demo-r1" / "state.json").write_text(json.dumps(state))
        self.edit('id = "demo"', 'id = "demo"\npermission_mode = "plan"')
        said = self.said()
        self.assertEqual(len(said), 1, said)
        self.assertIn("no record of the permissions, the [auth] tables", said[0])
        self.assertEqual(self.said(), [])
        self.edit('permission_mode = "plan"', 'permission_mode = "default"')
        self.refused("cell demo permission_mode: 'plan' -> 'default'")

    def test_only_what_an_attempt_used_counts(self):
        two = self.trial.read_text() + '\n[[cells]]\nid = "b"\nharness = "console-demo"\nauth = "late"\npermission_mode = "plan"\n'
        self.trial.write_text('[auth.late]\ntype = "env"\nargs = ["--one"]\n' + two)
        self.run_matrix(only_cells=["demo"])
        self.edit("--one", "--two")   # no attempt of b yet
        self.edit('permission_mode = "plan"', 'permission_mode = "default"')
        self.assertEqual(self.since().changed, [])
        self.run_matrix()
        text = self.trial.read_text()
        self.trial.write_text(text[:text.rindex("[[cells]]")])   # b leaves the plan and comes back other
        self.run_matrix()
        self.trial.write_text(text.replace("--two", "--three").replace('permission_mode = "default"', 'permission_mode = "plan"'))
        self.assertEqual(self.since().changed, ["[auth.late] args of b (changed)",
                                                "cell b permission_mode: 'default' -> 'plan'"])

    def test_the_settings_of_a_start_that_failed_can_be_put_right(self):
        self.edit('id = "demo"', 'id = "demo"\nauth = "gw"')
        self.edit('[[preflight]]\nrun = "true"', '[[preflight]]\nrun = "test \\"$PIN\\" = 4712"')
        self.run_matrix()
        self.edit("4711", "4712")
        self.assertEqual(self.said(), [])
        self.assertTrue((self.out / "runs" / "demo-r1" / "verify.json").exists())

    def test_the_version_of_the_product(self):
        version, count = self.root.parent / "version", self.root.parent / "count"
        version.write_text("tool 1.0\n")
        self.edit("[trial]", f'[trial]\nproduct_version_cmd = "cat {version}"')
        self.run_matrix()
        self.assertEqual(self.said(), [])
        version.write_text("tool 2.0\n")
        self.assertIn("demo-r1: 'tool 1.0' -> 'tool 2.0'", self.refused("another version of the product"))
        env = self.out / "runs" / "demo-r1" / "environment.json"
        record = json.loads(env.read_text())
        for after, today, words in (("tool 2.0", "tool 2.0", None),   # the worker installed it
                                    ("tool 1.5", "tool 2.0", "it printed two versions while they ran")):
            env.write_text(json.dumps({**record, "product_version_after": after}))
            said = self.said()
            self.assertEqual(len(said), 1 if words else 0, said)
            self.assertIn(words or "", "".join(said))
        env.write_text(json.dumps({**record, "product_version_before": "unavailable (exit 1)", "product_version_after": None}))
        self.assertIn("it gave no version when they were made", self.said()[0])
        # one that prints something new each time: every run goes on
        shutil.rmtree(self.out)
        self.edit(f"cat {version}", f"echo x >> {count}; wc -l < {count}")
        self.run_matrix()
        env.write_text(json.dumps({**json.loads(env.read_text()), "product_version_after": None}))
        for _ in range(2):
            self.assertIn("prints something new each time", self.said()[0])


if __name__ == "__main__":
    unittest.main()
