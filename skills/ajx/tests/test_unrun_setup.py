"""What asks before a [[teardown]] though every [[setup]] ended well, and which commands never ask. The cases are shared with the Go suite (internal/spec)."""

import json
import subprocess
import sys
import tempfile
import time
import unittest
from pathlib import Path

HERE = Path(__file__).resolve().parent
sys.path.insert(0, str(HERE.parent / "lib"))

import _guard  # noqa: E402  (no test starts a real agent program)
from ajx import unrun_setup  # noqa: E402

SHARED = json.loads((HERE / "fixtures" / "unrun_setup.json").read_text())


def put(folder, files):
    for name, text in files.items():
        if text is None or text == "@GONE@":   # it is out of git from here on
            (folder / name).unlink()
            continue
        (folder / name).parent.mkdir(parents=True, exist_ok=True)
        (folder / name).write_text(text)


class UnrunSetupTests(unittest.TestCase):
    def test_what_is_not_as_the_setups_left_it(self):
        for case in SHARED["cases"]:
            with self.subTest(case["name"]), tempfile.TemporaryDirectory() as tmp:
                project, workspace = Path(tmp).resolve() / "proj", Path(tmp).resolve() / "ws"
                project.mkdir()
                workspace.mkdir()
                for commit in (case[key] for key in ("older", "head") if key in case):
                    put(project, commit)
                    subprocess.run(["sh", "-c", "git init -q && git add -A && git -c user.name=a -c user.email=a commit -qm a"], cwd=project, check=True)
                for folder in (project, workspace):
                    put(folder, case["files"])
                    for name, to in case.get("links", {}).items():
                        (folder / name).symlink_to(to)
                left = unrun_setup.Left(str(workspace), str(project), "t0k", "salt")
                for run in case["setup"]:
                    subprocess.run(["/bin/sh", "-c", run], cwd=workspace, env={"PATH": _guard.system_path(), "AJX_RUN_TOKEN": "t0k"}, capture_output=True)
                    left.after()
                record = json.loads(json.dumps(left.record()))
                self.assertEqual(unrun_setup.changed(record, str(workspace), str(project), "t0k", "salt"), [])
                put(workspace, case.get("workspace", {}))
                self.assertEqual(unrun_setup.changed(record, str(workspace), str(project), "t0k", "salt"), case["asks"])

    def test_a_command_that_can_only_reach_the_attempts_own(self):
        for case in SHARED["own"]:
            with self.subTest(case["teardown"]), tempfile.TemporaryDirectory() as tmp:
                put(Path(tmp), case.get("files", {}))
                spec = {"task": {}, "env": {}, "trial": {}, "adapters": {"sh1": {"execute": ["sh"]}}, "teardown": [{"run": run, "location": case.get("location", "environment")} for run in case["teardown"]]}
                if "network" in case:
                    spec["trial"]["environment"], spec["environments"] = "box", {"box": {"backend": "container", "network": case["network"]}}
                self.assertEqual(unrun_setup.only_its_own(spec, {"id": "a", "harness": "sh1"}, tmp), case["own"])

    def test_a_teardown_that_runs_with_the_projects_own_settings(self):
        for case in SHARED["beside"]:
            with self.subTest(case["name"]), tempfile.TemporaryDirectory() as tmp:
                put(Path(tmp), case["files"])
                if case.get("git"):
                    subprocess.run(["git", "init", "-q"], cwd=tmp, check=True)
                spec = {"task": {"fixture_dir": tmp}, "env": case["env"], "trial": {}, "adapters": {"sh1": {"execute": ["sh"]}},
                        **{key: [{"run": run} for run in case.get(key, default)] for key, default in (("setup", ()), ("teardown", ["make reset"]))}}
                said = unrun_setup.own_settings(spec, [({"id": "a", "harness": "sh1"}, 1)])
                self.assertEqual(len(said), bool(case["says"]), said)
                self.assertTrue(not said or said[0].startswith(case["says"]) and "shop" not in said[0], said)

    def test_the_same_after_the_setups(self):
        for case in SHARED["after"]:
            with self.subTest(case["name"]), tempfile.TemporaryDirectory() as tmp:
                project, workspace = Path(tmp) / "proj", Path(tmp) / "ws"
                for folder in (project, workspace):
                    folder.mkdir()
                    put(folder, case["files"])
                left = unrun_setup.Left(str(workspace), str(project), "t0k", "salt")
                for run in case["setup"]:
                    subprocess.run(["/bin/sh", "-c", run], cwd=workspace, env={"PATH": _guard.system_path(), "AJX_RUN_TOKEN": "t0k"}, capture_output=True)
                    left.after()
                spec = {"task": {"fixture_dir": str(project)}, "env": {}, "trial": {}, "adapters": {"sh1": {"execute": ["sh"]}},
                        "setup": [{"run": run} for run in case["setup"]], "teardown": [{"run": "make reset"}]}
                said, _ = unrun_setup.own_settings_left(spec, {"id": "a", "harness": "sh1"}, left, str(workspace), str(project))
                self.assertTrue(said.startswith(case["says"]) and bool(said) == bool(case["says"]), said)

    def test_the_calm_line_where_no_file_is_named(self):
        for case in SHARED["notes"]:
            with self.subTest(case["name"]), tempfile.TemporaryDirectory() as tmp:
                project, workspace = Path(tmp) / "proj", Path(tmp) / "ws"
                for folder in (project, workspace):
                    folder.mkdir()
                    put(folder, case["files"])
                spec = {"path": f"{tmp}/trial.toml", "task": {"fixture_dir": str(project)}, "env": case.get("env", {}), "trial": {}, "adapters": {"sh1": {"execute": ["sh"]}},
                        "setup": [{"run": run} for run in case["setup"]], "teardown": [{"run": run} for run in case.get("teardown", ["make reset"])]}
                cell = {"id": "a", "harness": "sh1"}
                self.assertEqual("".join(unrun_setup.own_notes(spec, [(cell, 1)])), case["before"])
                left = unrun_setup.Left(str(workspace), str(project), "t0k", "salt")
                for run in case["setup"]:
                    subprocess.run(["/bin/sh", "-c", run], cwd=workspace, env={"PATH": _guard.system_path(), "AJX_RUN_TOKEN": "t0k"}, capture_output=True)
                    left.after()
                self.assertEqual(unrun_setup.own_settings_left(spec, cell, left, str(workspace), str(project))[1], case["after"])
                self.assertEqual([unrun_setup.first_told(spec) for _ in range(2)], [True, False])
                spec["teardown"][0]["run"] += " now"
                self.assertEqual([unrun_setup.first_told(spec) for _ in range(2)], [True, False])

    def test_a_record_that_is_not_whole(self):
        whole = {"files": {".env": [False, {"id": "a"}]}, "names": []}
        self.assertTrue(unrun_setup.has_notes(whole))
        for bad in (None, {}, [], {"x": 1}, {**whole, "files": []}, {"files": {}}, {**whole, "files": {".env": []}}, {**whole, "files": {".env": [False, {}]}}):
            self.assertFalse(unrun_setup.has_notes(bad), bad)

    def test_a_workspace_that_may_stay(self):
        with tempfile.TemporaryDirectory() as tmp:
            self.assertFalse(unrun_setup.stays(tmp))
            subprocess.run(["sh", "-c", unrun_setup.STAYS + ' "$0"', tmp], check=True)
            self.assertTrue(unrun_setup.stays(tmp))
            unrun_setup.asks_again(tmp)
            self.assertFalse(unrun_setup.stays(tmp))

    def test_a_look_at_one_long_line_is_short(self):
        line = """{"id":1,"url":"https://shop.example/a","name":'x""" * 21000
        with tempfile.TemporaryDirectory() as tmp:
            put(Path(tmp), {"a.json": "A=" + line, "b.js": "A=" + line, ".env": "A=" + line})
            at = time.monotonic()
            left = unrun_setup.Left(tmp, "", "t0k", "salt")
            put(Path(tmp), {"b.js": line, ".env": "t0k" + line})
            left.after()
            put(Path(tmp), {".env": "B=" + line})
            self.assertEqual(len(unrun_setup.changed(left.record(), tmp, "", "t0k", "salt")), 1)
            self.assertLess(time.monotonic() - at, 5)


if __name__ == "__main__":
    unittest.main()
