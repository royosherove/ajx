"""`ajx status` on a trial whose later runs have not started, and on a run that lost its state."""

import contextlib
import io
from pathlib import Path
import tempfile
import unittest

import _guard  # noqa: F401, E402  (no test starts a real agent program)

from test_cli_onboarding import load_cli


class StatusUnstartedTest(unittest.TestCase):
    def status(self, out):
        stdout, stderr = io.StringIO(), io.StringIO()
        with contextlib.redirect_stdout(stdout), contextlib.redirect_stderr(stderr):
            code = load_cli().main(["status", str(out)])
        return code, stdout.getvalue(), stderr.getvalue()

    def live_output(self, tmp):
        """What a runner leaves while the first of two runs executes."""
        out = Path(tmp)
        first, nxt = out / "runs" / "demo-r1", out / "runs" / "demo-r2"
        first.mkdir(parents=True)
        nxt.mkdir()
        (first / "state.json").write_text('{"stages": {"prepare": {"status": "done"}}}', encoding="utf-8")
        return out, nxt

    def test_an_empty_run_folder_is_a_run_that_has_not_started(self):
        with tempfile.TemporaryDirectory() as tmp:
            out, nxt = self.live_output(tmp)
            code, text, err = self.status(out)
            (nxt / ".gitignore").write_text("*\n")   # as after `rm -rf runs/demo-r2/*`
            (nxt / "workspace").mkdir()               # as after `git checkout` of another branch
            self.assertEqual(self.status(out), (code, text, err))
        self.assertEqual((code, err), (0, ""))
        self.assertEqual(text.splitlines()[-1].split(), ["demo-r2"] + ["-"] * 11)

    def test_a_started_run_without_usable_state_is_refused(self):
        damage = {
            "files but no state": lambda d: (d / "verify.json").write_text('{"outcome": "succeeded"}'),
            "empty state file": lambda d: (d / "state.json").write_text(""),
            "half-written state file": lambda d: (d / "state.json").write_text('{"stages": {"prepare": {"sta'),
            "state without stages": lambda d: (d / "state.json").write_text("{}"),
            "only the temporary file of a first save": lambda d: (d / "state.json.tmp").write_text('{"stages": {}}'),
            "state that is a folder": lambda d: (d / "state.json").mkdir(),
            "state that is a list": lambda d: (d / "state.json").write_text("[]"),
            "stages that are a list": lambda d: (d / "state.json").write_text('{"stages": []}'),
        }
        for name, change in damage.items():
            with self.subTest(name), tempfile.TemporaryDirectory() as tmp:
                out, nxt = self.live_output(tmp)
                change(nxt)
                code, text, err = self.status(out)
                self.assertEqual(code, 2, text + err)
                self.assertIn("demo-r1", text)
                self.assertIn(f"trial file error: missing or invalid run state: {nxt / 'state.json'}; ", err)
                self.assertIn("use a new output folder", err)


if __name__ == "__main__":
    unittest.main()
