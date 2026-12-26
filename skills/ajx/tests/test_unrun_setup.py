"""Which files of the workspace still lead to the person's own things though a [[setup]] changes that, and what a cleanup may
run. The cases are shared with the Go suite (internal/spec)."""

import json
import os
import subprocess
import sys
import tempfile
import time
import unittest
from pathlib import Path

HERE = Path(__file__).resolve().parent
sys.path.insert(0, str(HERE.parent / "lib"))

import _guard  # noqa: F401, E402  (no test starts a real agent program)
from ajx import unrun_setup  # noqa: E402

SHARED = json.loads((HERE / "fixtures" / "unrun_setup.json").read_text())


class UnrunSetupTests(unittest.TestCase):
    def test_a_cleanup_runs_only_commands_that_touch_files(self):
        for run, want in SHARED["only_files"].items():
            self.assertEqual(unrun_setup.only_files(run), want, run)

    def test_what_still_leads_to_the_persons_own_things(self):
        for case in SHARED["cases"]:
            with self.subTest(case["name"]), tempfile.TemporaryDirectory() as tmp:
                project, workspace = Path(tmp).resolve() / "proj", Path(tmp).resolve() / "ws"
                project.mkdir()
                server = subprocess.Popen(["sleep", "60"], cwd=project)
                try:
                    for folder, files in ((project, case["files"]), (workspace, case["files"]), (workspace, case.get("workspace", {}))):
                        for name, text in files.items():
                            if text is None:
                                (folder / name).unlink()
                                continue
                            (folder / name).parent.mkdir(parents=True, exist_ok=True)
                            (folder / name).write_text(text.replace("@PID@", str(server.pid)).replace("@P@", str(project)).replace("@W@", str(workspace)))
                    for name, to in case.get("links", {}).items():
                        (project / name).symlink_to(to)
                        (workspace / name).symlink_to(to)
                    since = time.time() - 3600
                    for name in case.get("old", []):
                        os.utime(workspace / name, (since, since - 3600))
                        if case.get("yours_old"):
                            os.utime(project / name, (since, since - 7200))
                    spec = {"task": {"fixture_dir": str(project)}, "env": {}, "trial": {}, "adapters": {"sh1": {"execute": ["sh"]}}, "setup": [{"run": run} for run in case["setup"]]}
                    undone = unrun_setup.still_leads(spec, {"id": "a", "harness": "sh1"}, str(workspace), since)
                    self.assertEqual(sorted(one[0] for one in undone), case["live"])
                    if "step" in case:
                        self.assertEqual(unrun_setup.step_for(undone, "t0k"), case["step"])
                finally:
                    server.kill()
                    server.wait()


if __name__ == "__main__":
    unittest.main()
