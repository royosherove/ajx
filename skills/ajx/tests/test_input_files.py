"""An old verdict is never given as today's when a file that a check can read changed since."""

import hashlib
import json
import os
import subprocess
import sys
import time
import unittest
from pathlib import Path
from unittest import mock

sys.dont_write_bytecode = True
sys.path.insert(0, str(Path(__file__).resolve().parents[1] / "lib"))

import _guard  # noqa: F401, E402  (no test starts a real agent program)
import _testenv  # noqa: F401, E402  (own HOME, TMPDIR and sign-in variables)
import test_rerun_inputs  # noqa: E402  (its trial; importing the class would run its tests twice)
from ajx import inputfiles, runner, spec as specmod  # noqa: E402

AJX = Path(__file__).resolve().parents[1] / "bin" / "ajx"


class InputFilesTest(unittest.TestCase):
    edit = test_rerun_inputs.RerunInputsTest.edit
    evidence = test_rerun_inputs.RerunInputsTest.evidence

    def setUp(self):
        test_rerun_inputs.RerunInputsTest.setUp(self)

    def run_matrix(self, *args, **kwargs):
        test_rerun_inputs.RerunInputsTest.run_matrix(self, *args, **kwargs)
        time.sleep(0.05)   # a file written now must not carry the time of the last command (kernel tick)

    def since(self):
        inputfiles._MARKS.clear()   # another process
        return runner.inputs_since(specmod.load(self.trial, cleanup_only=True))

    def cli(self, *args):
        return subprocess.run([sys.executable, "-I", str(AJX), *args], capture_output=True, text=True, timeout=120)

    def test_a_changed_file_is_refused_and_put_back_it_is_not(self):
        self.edit("[trial]", '[env]\nFLAG = "yes"\n\n[trial]')
        expected, script = self.root / "expected.csv", self.root / "check.sh"
        script.write_text("true\n")
        outside = self.root.parent / "shared.txt"
        outside.write_text("1\n")
        (self.root / "shared.txt").symlink_to(outside)
        self.run_matrix()
        before, original = self.evidence(), self.trial.read_text()
        text = expected.read_text()

        def new_case():
            (self.root / "fixture" / "more").mkdir()
            (self.root / "fixture" / "more" / "case.json").write_text("{}\n")

        def no_case():
            (self.root / "fixture" / "more" / "case.json").unlink()
            (self.root / "fixture" / "more").rmdir()

        changes = (
            ("expected.csv (changed)", lambda: expected.write_text("NEVER\n"), lambda: expected.write_text(text)),
            ("expected.csv (gone)", expected.unlink, lambda: expected.write_text(text)),
            ("check.sh (changed)", lambda: script.chmod(0o755), lambda: script.chmod(0o644)),
            ("shared.txt (changed)", lambda: outside.write_text("2\n"), lambda: outside.write_text("1\n")),
            ("fixture/more/case.json (new)", new_case, no_case),
            ("the [env] values of demo (changed)", lambda: self.edit('FLAG = "yes"', 'FLAG = "no"'),
             lambda: self.trial.write_text(original)),
        )
        for name, change, back in changes:
            with self.subTest(name):
                change()
                self.assertEqual(self.since().changed, [name])
                for kwargs in ({}, {"stages": ["verify"]}, {"dry_run": True}):
                    with self.assertRaises(specmod.SpecError) as refused:
                        self.run_matrix(**kwargs)
                    self.assertIn(name, str(refused.exception))
                self.assertEqual(self.evidence(), before)
                back()
                os.utime(expected)   # only its time changed
                since = self.since()
                self.assertEqual((since.changed, since.unsure), ([], []))
        self.run_matrix()

    def test_what_ajx_and_its_tools_write_is_no_change(self):
        self.edit('fixture_dir = "fixture"', 'fixture_dir = "."')
        self.run_matrix()
        for name in (".git/index", ".ajx-console/server.json", "plugins/__pycache__/x.pyc", "run.log", ".DS_Store",
                     "ajx-reports/p/other/index.html"):
            path = self.root / name
            path.parent.mkdir(parents=True, exist_ok=True)
            path.write_text("x")
        since = self.since()
        self.assertEqual((since.changed, since.unsure), ([], []))
        (self.root / "second.toml").write_text(self.trial.read_text())   # another trial in the same folder
        self.assertEqual((self.since().changed, self.since().unsure), ([], []))
        inputfiles.note_own_files(specmod.load(self.trial, cleanup_only=True), [self.root / "fixture" / "report.html"])
        (self.root / "fixture" / "report.html").write_text("x")
        self.assertEqual(self.since().changed, [])
        (self.root / "notes.md").write_text("x")   # nothing tells whether a check would use it
        since = self.since()
        self.assertEqual((since.changed, since.unsure), ([], ["notes.md (new)"]))
        self.run_matrix()

    def test_what_a_command_of_the_trial_writes_does_not_block_the_folder(self):
        (self.root / "made").mkdir()
        (self.root / "made" / "count.txt").write_text("0\n")
        self.edit('[[teardown]]\nrun = "true"',
                  '[[teardown]]\nrun = "echo a > $AJX_TRIAL_DIR/made/new.txt; echo b >> $AJX_TRIAL_DIR/made/count.txt"')
        self.run_matrix()
        since = self.since()
        self.assertEqual((since.changed, since.unsure),
                         ([], ["made/count.txt (changed while the trial's commands ran)"]))
        self.run_matrix()
        os.utime(self.root / "made" / "count.txt", (1, 1))   # written at another time: by the person
        self.assertEqual(self.since().changed, ["made/count.txt (changed)"])

    def test_a_changed_setting_is_refused_and_its_value_is_kept_nowhere(self):
        secret = "hunter" + "2"
        self.edit("[trial]", f'[env]\nPIN = "{secret}"\n\n[adapters.sh1]\nversion = ["true"]\n'
                             'execute = ["/bin/sh", "-c", "echo one > f"]\n\n[trial]')
        self.edit('id = "demo"\nharness = "console-demo"', 'id = "demo"\nharness = "sh1"')
        self.run_matrix()
        original = self.trial.read_text()
        record = json.loads((self.out / inputfiles.INPUTS_FILE).read_text())["settings"]
        saved = "".join(p.read_text(errors="replace") for p in self.out.rglob("*.json"))
        self.assertNotIn(secret, saved)
        for guess in (secret, f"PIN\0{secret}\0", json.dumps({"PIN": secret}), f'env\0{json.dumps({"PIN": secret})}'):
            self.assertNotIn(hashlib.sha256(guess.encode()).hexdigest(), saved)
        key = self.root / ".ajx-console" / "settings.key"
        self.assertEqual(key.stat().st_mode & 0o777, 0o600)
        self.assertNotIn(key.read_text().strip(), saved)
        self.assertEqual(record["cells"]["demo"]["runner"], None)
        for name, old, new in (("the [env] values of demo (changed)", secret, "hunter" + "3"),
                               ("the worker's command ([adapters]) of demo (changed)", "echo one", "echo TWO"),
                               ("[runner] of demo (changed)", "[trial]", '[runner]\ntype = "docker"\nimage = "a:3"\n\n[trial]'),
                               ("the [env] values of demo (changed)", f'PIN = "{secret}"\n', "")):
            with self.subTest(name, new=new[:9]):
                self.edit(old, new)
                with self.assertRaises(specmod.SpecError) as refused:
                    self.run_matrix()
                self.assertIn(name, str(refused.exception))
                self.assertNotIn(secret[:-1], str(refused.exception))
                self.trial.write_text(original)
        self.edit("timeout_seconds = 60", "timeout_seconds = 60\nrepetitions = 2")
        self.assertEqual((self.since().changed, self.since().unsure_lines()), ([], []))
        key.unlink()   # `git clean`: another key could not tell a changed value from the same one
        self.assertEqual(self.since().changed, [])
        self.assertIn("compared with is gone", self.since().unsure_lines()[0])
        self.trial.write_text(original)
        self.assertEqual(self.since().unsure_lines(), [])   # the very same trial file needs no key

    def test_a_folder_of_an_older_ajx_is_said_once_and_compared_from_then_on(self):
        self.run_matrix()
        (self.out / inputfiles.INPUTS_FILE).unlink()
        said = []
        for _ in range(2):
            spec = specmod.load(self.trial)
            runner.run_matrix(spec, stages=None, log=said.append, synthesize=False)
        self.assertEqual(len([line for line in said if "cannot tell whether a file, an [env]" in line]), 1)
        (self.root / "expected.csv").write_text("NEVER\n")
        self.assertEqual(self.since().changed, ["expected.csv (changed)"])

    def test_a_folder_too_big_to_compare_is_said(self):
        with mock.patch.object(inputfiles, "MAX_FILES", 2):
            self.run_matrix()
            since = self.since()
            self.assertEqual(since.changed, [])
            self.assertIn("held more when these attempts were made", since.unknown)

    def test_status_and_report_say_that_the_verdict_is_older(self):
        self.run_matrix(stages=None)
        clean = self.cli("status", str(self.trial))
        self.assertNotIn("CHANGED", clean.stdout)
        (self.root / "expected.csv").write_text("NEVER\n")
        for args in (("status", self.trial), ("status", self.out), ("report", self.trial, "--no-synthesis")):
            result = self.cli(*map(str, args))
            self.assertIn("CHANGED SINCE THESE RUNS: expected.csv (changed)", result.stdout, result.stderr)
        for page in ("index.html", "matrix.md", "runs/demo-r1/report.html"):
            self.assertIn("Changed since these runs:", (self.out / page).read_text(), page)
        (self.root / "expected.csv").write_bytes((test_rerun_inputs.DEMO / "expected.csv").read_bytes())
        self.assertEqual(self.cli("report", str(self.trial), "--no-synthesis").returncode, 0)
        for page in ("index.html", "matrix.md", "runs/demo-r1/report.html"):
            self.assertNotIn("Changed since these runs:", (self.out / page).read_text(), page)
        self.assertNotIn("changed_since", json.dumps(json.loads((self.out / "runs/demo-r1/run.json").read_text())))


if __name__ == "__main__":
    unittest.main()
