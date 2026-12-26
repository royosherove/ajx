"""A [[teardown]] never works on the person's own things because the [[setup]] that takes them out of the workspace had not run.
The cases are shared with the Go suite (internal/spec)."""

import json
import subprocess
import sys
import tempfile
import unittest
from pathlib import Path

HERE = Path(__file__).resolve().parent
sys.path.insert(0, str(HERE.parent / "lib"))

import _guard  # noqa: F401, E402  (no test starts a real agent program)
from ajx import unrun_setup  # noqa: E402

SHARED = json.loads((HERE / "fixtures" / "unrun_setup.json").read_text())


class UnrunSetupTests(unittest.TestCase):
    def test_a_cleanup_does_first_what_a_setup_had_not_done(self):
        for case in SHARED["cases"]:
            with self.subTest(case["name"]), tempfile.TemporaryDirectory() as tmp:
                project, workspace = Path(tmp).resolve() / "proj", Path(tmp).resolve() / "ws"
                project.mkdir()
                server = subprocess.Popen(["sleep", "60"], cwd=project)
                try:
                    fill = lambda text: text.replace("@PID@", str(server.pid)).replace("@P@", str(project)).replace("@W@", str(workspace))  # noqa: E731, B023
                    for folder, files in ((project, case["files"]), (workspace, case["files"]), (workspace, case.get("workspace", {}))):
                        for name, text in files.items():
                            (folder / name).parent.mkdir(parents=True, exist_ok=True)
                            (folder / name).write_text(fill(text))
                    for name, to in case.get("links", {}).items():
                        (project / name).symlink_to(to)
                        (workspace / name).symlink_to(to)
                    spec = {"task": {"fixture_dir": str(project)}, "setup": [{"run": run} for run in case["setup"]]}
                    said, stays = unrun_setup.before_teardown(spec, str(workspace), "t0k", case.get("done", []))
                    self.assertEqual(stays, "")
                    self.assertEqual(len(said), case.get("lines", 1) if "said" in case else 0, said)
                    self.assertIn(case.get("said", ""), "".join(said))
                    for name, want in case.get("after", {}).items():
                        self.assertEqual((workspace / name).read_text() if (workspace / name).exists() else None, want and fill(want), name)
                    for name, text in case["files"].items():   # the person's own stay as they are
                        self.assertEqual((project / name).read_text(), fill(text))
                finally:
                    server.kill()
                    server.wait()


if __name__ == "__main__":
    unittest.main()
