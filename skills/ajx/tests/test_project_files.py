"""ajx says what changed in the project's own folder while an attempt ran, or that it could not look. The cases are shared
with the Go suite (internal/spec, internal/runner)."""

import json
import subprocess
import sys
import tempfile
import unittest
from pathlib import Path

HERE = Path(__file__).resolve().parent
sys.path.insert(0, str(HERE.parent / "lib"))

import _testenv  # noqa: F401, E402  (own HOME, TMPDIR and sign-in variables; no real agent program)
from ajx import project_files, report_ui, runner, spec as specmod  # noqa: E402

SHARED = json.loads((HERE / "fixtures" / "project_files.json").read_text())


class ProjectFilesTests(unittest.TestCase):
    def setUp(self):
        tmp = tempfile.TemporaryDirectory()
        self.addCleanup(tmp.cleanup)
        self.root = Path(tmp.name).resolve()

    def write(self, name, text):
        (self.root / name).parent.mkdir(parents=True, exist_ok=True)
        (self.root / name).write_text(text)

    def sh(self, command):
        subprocess.run(["/bin/sh", "-c", command], cwd=self.root, check=True)

    def test_what_changed_is_named(self):
        for case in SHARED["cases"]:
            with self.subTest(case["name"]):
                self.setUp()
                for name, text in case["files"].items():
                    self.write(name, text)
                self.sh(case.get("before", "true"))
                spec = {"path": str(self.root / "p/trial/trial.toml"), "task": {"fixture_dir": str(self.root / "p")},
                        "trial": {"output_dir": str(self.root / "p/trial/ajx-reports"), "workspace_root": str(self.root / "p/all")}}
                project_files.save(project_files.look(spec), self.root / "look")
                self.sh(case["run"])
                files, _, unread = project_files.since(project_files.read(self.root / "look"), project_files.look(spec))
                self.assertEqual((files, unread), (case["expect"], []))
                self.doCleanups()

    def test_the_words(self):
        for case in SHARED["notes"]:
            self.assertEqual(project_files.note(case["record"]), case["one"])
            if case["several"] is not None:
                self.assertEqual(project_files.note(case["record"], True), case["several"])
        self.assertIn('<div class="notice">Your project&#x27;s folder changed', report_ui.project_notice(SHARED["notes"][2]["record"]))
        states = {"a-r1": SHARED["notes"][2]["record"], "a-r2": SHARED["notes"][2]["record"], "b-r1": SHARED["notes"][4]["record"], "b-r2": None}
        said = project_files.lines(None, ((name, {"project_folder": record}, name == "b-r1") for name, record in states.items()))
        self.assertEqual(said, ["a-r1, a-r2: " + SHARED["notes"][2]["several"]])

    def test_two_looks_come_to_one(self):
        for case in SHARED["merged"]:
            self.assertEqual(project_files.merged(case["before"], case["after"]), case["both"])

    def test_different_changes_are_said_in_one_line(self):
        self.assertEqual(project_files.joined(SHARED["joined"]["lists"]), SHARED["joined"]["one"])
        states = {"a": {"count": 1, "files": ["a (new)"]}, "b": {"count": 300, "files": ["b (new)"]}, "c": {"count": 1, "files": ["a (gone)"]},
                  "d": {"count": 0, "files": [], "not_looked": "x"}}
        said = project_files.lines(None, ((name, {"project_folder": record}, False) for name, record in states.items()))
        self.assertEqual(len(said), 2, said)
        self.assertRegex(said[0], r"^a, b, c: .*ran: a \(changed\), b \(new\) and 299 more\. ")
        self.assertRegex(said[1], "^d: ajx could not see")

    def test_an_attempt_that_an_older_ajx_began_is_not_called_clean(self):
        self.attempt("true")
        run = runner.Run(self.spec, self.spec["cells"][0], 1, lambda line: None)
        run.go(["prepare", "execute"])
        del run.state["project_folder"]
        run.save()
        self.assertEqual(self.go("teardown")["not_looked"], "an older ajx ran a part of it")

    def test_either_cli_reads_the_first_look(self):
        self.write("look", SHARED["file"])
        found = project_files.read(self.root / "look")
        self.assertEqual((found.folder, found.marks), ("/p", {"a b": "f 644 1 5 6 1", "l": "l x"}))
        self.write("look", SHARED["file"][:-2])
        with self.assertRaisesRegex(ValueError, "damaged"):
            project_files.read(self.root / "look")

    def attempt(self, worker, teardown="true"):
        self.write("p/a", "x")
        self.write("trial/task-prompt.md", "x\n")
        self.write("trial/trial.toml", (
            f'[trial]\nid = "t"\nproduct = "p"\nworkspace_root = "{self.root}/ws"\n[task]\nprompt_file = "task-prompt.md"\nfixture_dir = "../p"\n'
            f'[[teardown]]\nrun = "{teardown}"\n[[verify]]\nname = "c"\nrun = "true"\n[adapters.sh1]\nversion = ["true"]\n'
            f'execute = ["/bin/sh", "-c", "{worker}"]\n[[cells]]\nid = "a"\nharness = "sh1"\n'))
        self.spec = specmod.load(str(self.root / "trial/trial.toml"))

    def go(self, *stages):
        run = runner.Run(self.spec, self.spec["cells"][0], 1, lambda line: None)
        run.go(list(stages))
        self.first = run.run_dir / project_files.FILE
        return json.loads((run.run_dir / "state.json").read_text())["project_folder"]

    def test_each_part_of_an_attempt_speaks_of_its_own_time(self):
        self.attempt(f"touch {self.root}/p/w", f"touch {self.root}/p/t")
        record = self.go("prepare", "execute")
        self.assertEqual((record["count"], record["files"], "not_looked" in record), (1, ["w (new)"], False))
        self.write("p/mine", "")   # the person, in between
        record = self.go("teardown")
        self.assertEqual((record["count"], record["files"]), (2, ["t (new)", "w (new)"]))
        self.assertFalse(self.first.exists())

    def test_a_first_look_that_a_stopped_ajx_left_counts(self):
        self.attempt("true")
        self.go("prepare", "execute")
        run = runner.Run(self.spec, self.spec["cells"][0], 1, lambda line: None)
        run.state["project_folder"]["not_looked"] = project_files.STOPPED
        run.save()
        project_files.save(project_files.look(self.spec), self.first)
        self.write("p/w", "")
        record = self.go("teardown")
        self.assertEqual((record["files"], record.get("paused"), "not_looked" in record), (["w (new)"], True, False))

    def test_no_false_calm(self):
        self.attempt(f"mv {self.root}/p {self.root}/q")
        self.assertRegex(self.go("prepare", "execute")["not_looked"], "/p is not there$")


if __name__ == "__main__":
    unittest.main()
