"""Which files of the workspace still lead to the person's own things though a [[setup]] changes that. The cases are shared with the Go suite (internal/spec)."""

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
    def test_what_still_leads_to_the_persons_own_things(self):
        for case in SHARED["cases"]:
            with self.subTest(case["name"]), tempfile.TemporaryDirectory() as tmp:
                project, workspace = Path(tmp).resolve() / "proj", Path(tmp).resolve() / "ws"
                project.mkdir()
                server = subprocess.Popen(["sleep", "60"], cwd=project)
                try:
                    for commit in (case[key] for key in ("older", "head") if key in case):
                        for name, text in commit.items():
                            (project / name).parent.mkdir(parents=True, exist_ok=True)
                            (project / name).write_text(text)
                        subprocess.run(["sh", "-c", "git init -q && git add -A && git -c user.name=a -c user.email=a commit -qm a"], cwd=project, check=True)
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
                    spec = {"task": {"fixture_dir": str(project)}, "env": {}, "trial": {}, "adapters": {"sh1": {"execute": ["sh"]}}, "setup": [{"run": run} for run in case["setup"]],
                            "teardown": [{"run": run} for run in case.get("teardown", ["./stop.sh"])]}
                    undone = unrun_setup.still_leads(spec, {"id": "a", "harness": "sh1"}, str(workspace), since, int((since + 60) * 1e9) if case.get("ended") else 0, case.get("done", []))
                    self.assertEqual(sorted(one[0] for one in undone), case["live"])
                    if "step" in case:
                        self.assertEqual(unrun_setup.step_for(undone, str(workspace), "t0k"), case["step"].replace("@W@", str(workspace)))
                finally:
                    server.kill()
                    server.wait()


if __name__ == "__main__":
    unittest.main()
