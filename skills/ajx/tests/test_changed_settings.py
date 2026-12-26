"""An old verdict is never given as today's when the permissions, the sign-in or the product changed since."""

import hashlib
import json
import os
import shutil
import sys
import unittest
from pathlib import Path
from unittest import mock

sys.dont_write_bytecode = True
sys.path.insert(0, str(Path(__file__).resolve().parents[1] / "lib"))

import _guard  # noqa: F401, E402  (no test starts a real agent program)
import _testenv  # noqa: F401, E402  (own HOME, TMPDIR and sign-in variables)
import test_input_files  # noqa: E402
import test_rerun_inputs  # noqa: E402  (its trial; importing the class would run its tests twice)
from ajx import inputfiles, known_values, runner, spec as specmod  # noqa: E402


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
        state = self.out / "runs" / "demo-r1" / "state.json"   # a start that was cut has no worker's result either
        saved = json.loads(state.read_text())
        self.edit("4712\" }", "4713\" }")
        self.assertEqual(self.since().changed, ["[auth.gw] env of demo+the reporter (changed)"])
        (state.parent / "asks.json").unlink()
        saved = {k: v for k, v in saved.items() if k not in ("execute", "narrate", "extract")}
        for status in ("running", "interrupted"):
            state.write_text(json.dumps({**saved, "stages": {"prepare": {"status": status, "at": inputfiles.now()}}}))
            self.assertEqual(self.since().changed, [])

    def test_damaged_records_are_no_crash(self):
        self.run_matrix()
        for name, key in (("runs/demo-r1/state.json", "cell_contract"), ("matrix-plan.json", "trial"), ("matrix-plan.json", "cells"),
                          ("matrix-plan.json", "images"), ("matrix-plan.json", "cut_images")):
            path = self.out / name
            saved = path.read_text()
            for value in (None, [1], 3, "x", True, [["a", "b", {}]], [["a", ["b"]]], ["n" * 5000]):
                record = json.loads(saved)
                (record if key == "cell_contract" else record["met" if "images" in key else "cells_contract"])[key] = value
                path.write_text(json.dumps(record))
                self.since()
                runner.met(specmod.load(self.trial, cleanup_only=True))
                try:
                    self.said(dry_run=True)
                except specmod.SpecError:
                    pass
            path.write_text(saved)

    def test_two_versions_with_a_hidden_part_are_not_the_same(self):
        version = self.root.parent / "version"
        commits = "Zq7made1" + "Up9Kd8made2", "Zq7made1" + "Up9Kd8made3"
        self.edit("[trial]", f'[trial]\nproduct_version_cmd = "cat {version}"')
        self.edit("args = [", 'required_env = ["BUILD"]\nargs = [')
        self.edit('id = "demo"', 'id = "demo"\nauth = "gw"')
        with mock.patch.dict(os.environ, {"BUILD": commits[0]}), mock.patch.object(known_values, "_values", set()), mock.patch.object(known_values, "_ready", None):
            version.write_text(f"tool 1.0 ({commits[0]})\n")
            self.run_matrix()
            self.assertEqual(self.said(), [])
            env = self.out / "runs" / "demo-r1" / "environment.json"
            before = json.loads(env.read_text())
            self.assertRegex(before["product_version_before"], r"^tool 1\.0 \(<redacted>\) \[hidden part [0-9a-f]{4}-[0-9a-f]{12}\]$")
            os.environ["BUILD"] = commits[1]
            version.write_text(f"tool 1.0 ({commits[1]})\n")
            self.refused("another version of the product")
            for path in self.out.rglob("*.json"):
                for commit in commits:
                    self.assertNotIn(commit, path.read_text(), path)
            record = lambda old: env.write_text(json.dumps({**before, **{f"product_version_{k}": old for k in ("before", "outside", "after")}}))  # noqa: E731
            for old in ("tool 1.0 (<redacted>)", "tool 1.0 (<redacted>) [hidden part 0000-000000000000]", "tool 1.0 (<redacted>) [hidden part unknown]"):
                record(old)
                self.assertIn("a part of it is hidden, and ajx cannot compare it", self.said()[0])
            for old in ("tool 0.9 (<redacted>)", f"tool 1.0 ({commits[0]})"):   # an older ajx hid another part, or nothing
                record(old)
                self.refused("another version of the product")
            record(f"tool 1.0 ({commits[1]})")
            self.assertEqual(self.said(), [])
            env.write_text(json.dumps(before))

    def test_the_version_of_the_product(self):
        version, count = self.root.parent / "version", self.root.parent / "count"
        version.write_text("tool 1.0\n")
        self.edit("[trial]", f'[trial]\nproduct_version_cmd = "cat {version}"')
        self.run_matrix()
        self.assertEqual(self.said(), [])
        version.write_text("tool 2.0\n")
        self.assertIn("demo-r1: 'tool 1.0' -> 'tool 2.0'", self.refused("another version of the product"))
        for path in self.out.rglob("*.json"):   # a token can be typed into the command
            self.assertNotIn(f"cat {version}", path.read_text(), path)
        # a cleanup asked for after the upgrade does not make the attempt one of the new version
        test_rerun_inputs.RerunInputsTest.run_matrix(self, stages=["teardown"])
        self.refused("demo-r1: 'tool 1.0' -> 'tool 2.0'")
        env = self.out / "runs" / "demo-r1" / "environment.json"
        record = json.loads(env.read_text())
        self.assertEqual(record["product_version_after"], "tool 1.0")
        for change, words in (({"after": "tool 1.5"}, "an attempt in this folder that was cut"),
                              ({"after": None}, "an attempt in this folder that was cut"),   # cut before it was asked
                              ({"outside": "tool 0.9"}, "the command prints something else outside an attempt"),
                              ({"outside": None}, "it was 'tool 1.0' then, product_version_cmd prints 'tool 2.0' now"),
                              ({"outside": None, "after": "tool 2.0"}, "it was 'tool 1.0' then"),   # an older ajx's cleanup
                              ({"before": "unavailable (exit 1)"}, "it gave no version when they were made"),
                              ({"after": "tool 2.0"}, "attempts in this folder met both")):   # the worker installed it
            with self.subTest(change):
                env.write_text(json.dumps({**record, **{f"product_version_{k}": v for k, v in change.items()}}))
                said = self.said()
                self.assertEqual(len(said), 1, said)
                self.assertIn(words, said[0])
        env.write_text(json.dumps({**record, "product_version_after": "tool 2.0"}))
        version.write_text("tool 1.0\n")   # it moved while the worker ran and is back
        self.assertIn("it was 'tool 2.0' after the worker, and is 'tool 1.0' again", self.said()[0])
        # each cell installs its own version: a rerun with nothing changed goes on
        shutil.rmtree(self.out)
        one = self.trial.read_text()
        self.edit('[[setup]]\nrun = "true"', f'[[setup]]\nrun = "echo $V > {version}"')
        self.edit('id = "demo"', 'id = "demo"\nenv = { V = "1.0" }')
        self.trial.write_text(self.trial.read_text() + '\n[[cells]]\nid = "b"\nharness = "console-demo"\nenv = { V = "2.0" }\n')
        self.run_matrix()
        self.assertIn("attempts in this folder met both", self.said()[0])
        version.write_text("3.0\n")
        self.refused("another version of the product")
        version.write_text("2.0\n")
        whole = self.trial.read_text()
        self.trial.write_text(whole[:whole.rindex("[[cells]]")])   # the cell that met it is out of the plan
        self.assertIn("attempts in this folder met both", self.said()[0])
        self.trial.write_text(whole)
        other = self.out / "runs" / "b-r1"   # cut in its setup
        plan = json.loads((self.out / "matrix-plan.json").read_text())
        plan["met"]["versions"] = []
        (self.out / "matrix-plan.json").write_text(json.dumps(plan))
        for path in other.iterdir():
            if path.is_file() and path.name != "state.json":
                path.unlink()
        state = json.loads((other / "state.json").read_text())
        state["stages"] = {"prepare": {"status": "error", "at": inputfiles.now()}}
        state.pop("execute"), state.pop("paths")
        (other / "state.json").write_text(json.dumps(state))
        self.assertIn("an attempt in this folder that was cut", self.said(only_cells=["demo"])[0])
        shutil.move(other, self.root.parent / "b-r1")   # as ajx advises for a fresh attempt
        self.assertIn("an attempt in this folder that was cut", self.said(only_cells=["demo"])[0])
        shutil.move(self.root.parent / "b-r1", other)
        state["setup_started"] = False   # it failed before anything could install a product
        (other / "state.json").write_text(json.dumps(state))
        self.refused("another version of the product")
        self.trial.write_text(one)
        # a command that reads what the setup makes: a rerun with nothing changed goes on, and says it
        shutil.rmtree(self.out)
        original = self.trial.read_text()
        self.edit(f"cat {version}", "cat VERSION || echo none")
        self.edit('[[setup]]\nrun = "true"', '[[setup]]\nrun = "echo 1.2 > VERSION"')
        self.run_matrix()
        self.assertIn("prints something else outside an attempt", self.said()[0])
        self.trial.write_text(original)
        # one that prints something new each time: every run goes on
        shutil.rmtree(self.out)
        self.edit(f"cat {version}", f"echo x >> {count}; wc -l < {count}")
        self.run_matrix()
        for _ in range(2):
            self.assertIn("prints something else outside an attempt", self.said()[0])
        record = json.loads(env.read_text())
        env.write_text(json.dumps({**record, **dict.fromkeys(("product_version_after", "product_version_outside"), record["product_version_before"])}))
        for _ in range(2):
            self.assertIn("prints something new each time", self.said()[0])


if __name__ == "__main__":
    unittest.main()
