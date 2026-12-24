"""Starting files that lead back to the person's own folder are named before a start, and no worker starts while the
workspace leads there. The cases are shared with the Go suite (internal/spec)."""

import json
import os
import shutil
import subprocess
import sys
import tempfile
import time
import unittest
from pathlib import Path
from unittest import mock

HERE = Path(__file__).resolve().parent
sys.path.insert(0, str(HERE.parent / "lib"))

import _testenv  # noqa: F401, E402  (own HOME, TMPDIR and sign-in variables; no real agent program)
from ajx import waysback  # noqa: E402
from ajx.builtin.generic import FileExistsCheck  # noqa: E402

CASES = json.loads((HERE / "fixtures" / "waysback.json").read_text())["cases"]


class WaysBackTests(unittest.TestCase):
    def setUp(self):
        tmp = tempfile.TemporaryDirectory()
        self.addCleanup(tmp.cleanup)
        self.root = Path(tmp.name).resolve()

    def fill(self, text):
        for name, folder in (("@P@", "proj"), ("@OLD@", "old"), ("@FAR@", "far")):
            text = text.replace(name, str(self.root / folder))
        return text

    def write(self, name, text):
        path = self.root / name
        path.parent.mkdir(parents=True, exist_ok=True)
        path.write_bytes(self.fill(text).encode())

    def ajx(self, command):
        """The CLI on trial/trial.toml, with a stand-in for the reporter's program."""
        self.write("bin/claude", "#!/bin/sh\necho 1.0.0\n")
        (self.root / "bin/claude").chmod(0o755)
        done = subprocess.run([sys.executable, "-I", str(HERE.parent / "bin" / "ajx"), command, str(self.root / "trial/trial.toml"),
                               *(["--stages", "prepare,execute,verify"] if command == "run" else [])],
                              env={**os.environ, "PATH": f"{self.root / 'bin'}:{os.environ['PATH']}"}, capture_output=True, text=True, cwd=self.root / "trial")
        return done.returncode, done.stdout + done.stderr

    def test_starting_files_that_lead_back_are_named(self):
        for case in CASES:
            with self.subTest(case["name"]):
                self.setUp()
                for name, text in case["files"].items():
                    self.write(f"proj/{name}", text)
                    self.write(f"ws/{name}", text)
                    for tree in ("proj", "ws"):
                        os.utime(self.root / tree / name, (1e9 + 60 * (name in case.get("newer", ())),) * 2)
                for folder in ("old", "far", "proj/lib", "proj/src"):
                    (self.root / folder).mkdir(parents=True, exist_ok=True)
                env = {"VIRTUAL_ENV": "", "CONDA_PREFIX": ""}
                if case.get("active"):
                    self.write("far/venv/pyvenv.cfg", "")
                    self.write("far/venv/lib/python3.13/site-packages/a.pth", "@P@/src\n")
                    env["VIRTUAL_ENV"] = str(self.root / "far/venv")
                for name, to in case.get("links", {}).items():
                    (self.root / name).symlink_to(self.fill(to))
                    env["PATH"] = str(self.root / "far/commands")
                spec = {"path": str(self.root / "trial/trial.toml"), "task": {"fixture_dir": str(self.root / "proj")},
                        "setup": [{"run": run} for run in case.get("setup", [])],
                        "verify": [{"run": run} for run in case.get("verify", [])], "env": {k: self.fill(v) for k, v in case.get("env", {}).items()},
                        "trial": {"output_dir": str(self.root / "trial/ajx-reports"), "workspace_root": str(self.root / "all")}}
                spec = {**spec, **case.get("trial", {})}
                spec["task"] = {**spec["task"], "fixture_dir": str(self.root / "proj")}
                with mock.patch.dict(os.environ, env):
                    found = waysback.starting_files(spec)
                self.assertEqual([(f.file, f.stops, f.cured) for f in found],
                                 [(self.fill(w["file"]), w["stops"], w.get("cured", False)) for w in case["expect"]], found)
                back = waysback.leads_back(spec, self.root / "ws")
                for f, want in zip(found, case["expect"]):
                    for words in want["words"]:
                        self.assertIn(self.fill(words), f.text)
                    if want["stops"]:
                        self.assertIn(want["file"] + " in the workspace", back)
                if not any(w["stops"] for w in case["expect"]):
                    self.assertEqual(back, "")
                self.doCleanups()

    def test_a_test_log_in_the_persons_build_folder_is_no_verdict(self):
        """`meson test` in a build folder made for the person's folder runs the programs there."""
        info = '{"directories": {"source": "@P@", "build": "@P@/build"}}'
        for name, text in (("proj/build/meson-info/meson-info.json", info), ("ws/build/meson-info/meson-info.json", info),
                           ("ws/build/meson-logs/mine.txt", ""), ("ws/notes", "@P@")):
            self.write(name, text)
        # The trial is beside the project.
        spec, now = {"path": str(self.root / "trial.toml"), "task": {"fixture_dir": str(self.root / "proj")}}, time.time_ns()
        self.assertEqual(waysback.used_persons(spec, self.root / "ws", now + 60 * 10**9), "")
        self.assertIn("`meson test` or `meson install` in build,", waysback.used_persons(spec, self.root / "ws", now - 60 * 10**9))
        self.write("ws/build/meson-info/meson-info.json", info.replace("@P@/build", str(self.root / "ws/build")))
        self.assertRegex(waysback.used_persons(spec, self.root / "ws", now + 60 * 10**9), "^a check changed it: build/meson-info/meson-info.json in the workspace was made for")
        self.write("ws/build/meson-info/meson-info.json", info.replace("@P@", str(self.root / "ws")))
        self.assertEqual(waysback.used_persons(spec, self.root / "ws", now - 60 * 10**9), "")

    def test_a_build_folder_stops_the_attempt_until_setup_makes_a_new_one(self):
        self.write("proj/build/CMakeCache.txt", "CMAKE_CACHEFILE_DIR:INTERNAL=@P@/build\nCMAKE_HOME_DIRECTORY:INTERNAL=@P@\n")
        self.write("trial/task-prompt.md", "x\n")
        toml = ('[trial]\nid = "t"\nproduct = "p"\nworkspace_root = "../ws"\n[task]\nprompt_file = "task-prompt.md"\nfixture_dir = "../proj"\n'
                '[[verify]]\nname = "c"\nrun = "test -e started"\n[adapters.sh1]\nversion = ["true"]\n'
                'execute = ["/bin/sh", "-c", "touch started"]\n[[cells]]\nid = "a"\nharness = "sh1"\n')
        self.write("trial/trial.toml", toml)
        self.assertRegex(self.ajx("validate")[1], r"(?m)^WARNING starting files: build/CMakeCache.txt was made for")
        code, said = self.ajx("doctor")
        self.assertEqual(code, 1, said)
        self.assertRegex(said, r"FAILED starting files: build/CMakeCache.txt(?s:.*)NOT READY")
        code, said = self.ajx("run")
        self.assertEqual(code, 2, said)
        self.assertRegex(said, r"starting files: build/CMakeCache.txt was made for .*ajx starts no worker with it")
        self.write("trial/trial.toml", toml + '[[setup]]\nrun = "true"\n')
        self.assertRegex(self.ajx("run")[1], r"prepare failed: build/CMakeCache.txt in the workspace .*the worker was not started")
        self.assertFalse(list(self.root.rglob("started")))
        shutil.rmtree(self.root / "trial/ajx-reports")
        self.write("trial/trial.toml", toml + '[[setup]]\nrun = "rm -rf build"\n')
        self.assertIn("NOTE starting files: build/CMakeCache.txt", self.ajx("doctor")[1])
        self.assertRegex(self.ajx("run")[1], r"(?m)^a-r1 .*succeeded")

    def test_a_meson_build_folder_that_went_back_gives_no_verdict(self):
        """A script that the worker runs has made ninja set the folder up again for the person's source."""
        meson = '{"directories": {"source": "@P@", "build": "%s/build"}}'
        self.write("proj/meson.build", "x\n")
        self.write("proj/build/meson-info/meson-info.json", meson % "@P@")
        self.write("proj/build/build.ninja", "build build.ninja: REGENERATE_BUILD ../meson.build\n")
        os.utime(self.root / "proj/meson.build", (1e9, 1e9))
        self.write("trial/task-prompt.md", "x\n")
        self.write("proj/again.sh", 'sed "s#proj/build#ws/build#" build/meson-info/meson-info.json > m && mv m build/meson-info/meson-info.json')
        for worker, outcome in (("touch other", "succeeded"), ("sh again.sh", "not_run")):
            with self.subTest(worker):
                self.write("trial/trial.toml", (
                    '[trial]\nid = "t"\nproduct = "p"\nworkspace_root = "../ws"\n[task]\nprompt_file = "task-prompt.md"\nfixture_dir = "../proj"\n'
                    '[[verify]]\nname = "c"\nrun = "true && test -e again.sh"\n[adapters.sh1]\nversion = ["true"]\n'
                    f'execute = ["/bin/sh", "-c", \'\'\'{worker}\'\'\']\n[[cells]]\nid = "a"\nharness = "sh1"\n'))
                self.assertIn("WARNING starting files: build/meson-info/meson-info.json was made for", self.ajx("run")[1])
                verify = json.loads(next(self.root.glob("trial/ajx-reports/p/t/runs/*/verify.json")).read_text())
                self.assertEqual(verify["outcome"], outcome, verify)
                if outcome == "not_run":
                    self.assertRegex(verify["checks"][0]["detail"], "could not check: build/meson-info/meson-info.json in the workspace")
                shutil.rmtree(self.root / "trial/ajx-reports")

    def test_a_file_check_follows_the_links_of_the_starting_files(self):
        self.write("far/out.txt", "text")
        for folder in ("ws", "proj"):
            self.write(f"{folder}/packages/lib/out.txt", "text")
            for link, target in (("node_modules", "packages"), ("way-out", "../far"), ("out.txt", "packages/lib/out.txt")):
                (self.root / folder / link).symlink_to(target)
        (self.root / "ws/made").symlink_to("packages")   # by the worker
        (self.root / "ws/made.txt").symlink_to("packages/lib/out.txt")
        ctx = {"workspace": self.root / "ws", "spec": {"task": {"fixture_dir": str(self.root / "proj")}}}
        for pattern, count in (("node_modules/lib/out.txt", 1), ("node_modules/*/out.txt", 1), ("node*/lib/out.txt", 1), ("way-out/out.txt", 0),
                               ("way-out/*", 0), ("out.txt", 1), ("*.txt", 1), ("made/lib/out.txt", 0), ("ma*/lib/out.txt", 0),
                               ("made.txt", 0), ("*/lib/out.txt", 2), ("**/lib/out.txt", 1)):
            with self.subTest(pattern):
                self.assertRegex(FileExistsCheck().run({"path": pattern}, ctx)["detail"], rf"^{count} match")


if __name__ == "__main__":
    unittest.main()
