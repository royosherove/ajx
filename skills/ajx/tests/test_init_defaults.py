"""The scaffold's first-trial limits: a shorter time limit, and a spend cap where the harness enforces one."""

import contextlib
import importlib.util
import io
import sys
import tempfile
import unittest
from importlib.machinery import SourceFileLoader
from pathlib import Path

import _guard  # noqa: F401, E402  (no test starts a real agent program)

SKILL = Path(__file__).resolve().parents[1]
sys.path.insert(0, str(SKILL / "lib"))

from ajx import spec as specmod  # noqa: E402


def load_cli():
    path = str(SKILL / "bin" / "ajx")
    spec = importlib.util.spec_from_file_location("ajx_cli_init_defaults", path,
                                                 loader=SourceFileLoader("ajx_cli_init_defaults", path))
    module = importlib.util.module_from_spec(spec)
    spec.loader.exec_module(module)
    return module


class InitDefaultsTest(unittest.TestCase):
    def scaffold(self, *flags):
        temporary = tempfile.TemporaryDirectory()
        self.addCleanup(temporary.cleanup)
        trial = Path(temporary.name) / "trial"
        with contextlib.redirect_stdout(io.StringIO()):
            self.assertEqual(load_cli().main(["init", str(trial), "--product", "demo", *flags]), 0)
        text = (trial / "trial.toml").read_text(encoding="utf-8")
        return text, specmod.load(trial / "trial.toml")["trial"]

    @staticmethod
    def line(text, part):
        return next(line for line in text.split("\n") if part in line)

    def test_claude_code_gets_a_time_limit_and_an_enforced_spend_cap(self):
        text, trial = self.scaffold()
        self.assertEqual((trial["timeout_seconds"], trial["max_budget_usd"]), (900, 5))
        self.assertTrue(self.line(text, "max_budget_usd").startswith("max_budget_usd = 5 "))
        self.assertIn("enforced by claude-code", self.line(text, "max_budget_usd"))
        self.assertTrue(self.line(text, "timeout_seconds").startswith("timeout_seconds = 900 "))
        self.assertEqual(Path(trial["workspace_root"]), Path("/tmp").resolve())

    def test_other_harnesses_say_that_no_spend_cap_is_enforced(self):
        for harness in ("codex", "kiro-cli"):
            text, trial = self.scaffold("--harness", harness)
            self.assertIsNone(trial["max_budget_usd"])
            line = self.line(text, "max_budget_usd")
            self.assertTrue(line.startswith("# max_budget_usd = "), line)
            self.assertIn(f"not enforced by {harness}: timeout_seconds is what limits a run", line)
            text, trial = self.scaffold("--harness", harness, "--max-budget-usd", "2.5")
            self.assertEqual(trial["max_budget_usd"], 2.5)
            self.assertIn(f"not enforced by {harness}", self.line(text, "max_budget_usd"))

    def test_budget_is_written_with_the_same_bytes_as_the_go_cli(self):
        # Expected strings are what the Go CLI writes (strconv.FormatFloat(v, 'g', -1, 64)).
        for raw, written in (("5", "5"), ("5.0", "5"), ("3e2", "300"), ("2.5", "2.5"), ("0.01", "0.01"), (".5", "0.5"),
                             ("123456", "123456"), ("1234567", "1.234567e+06"), ("1e15", "1e+15"), ("1e-05", "1e-05"),
                             ("0.0001", "0.0001"), ("1.5e300", "1.5e+300")):
            for harness in ("claude-code", "codex"):
                text, trial = self.scaffold("--harness", harness, "--max-budget-usd", raw)
                self.assertTrue(self.line(text, "max_budget_usd").startswith(f"max_budget_usd = {written} "),
                                (raw, self.line(text, "max_budget_usd")))
                self.assertEqual(trial["max_budget_usd"], float(raw))

    def test_help_states_the_default_cap(self):
        output = io.StringIO()
        with contextlib.redirect_stdout(output), self.assertRaises(SystemExit):
            load_cli().main(["init", "--help"])
        self.assertIn("default 5 where the harness enforces one", " ".join(output.getvalue().split()))

    def test_a_plugin_harness_gets_no_guess_about_enforcement(self):
        from ajx import plugins
        from ajx.builtin.claude_code import ClaudeCode

        @plugins.register("harness", "defaults-team-agent")
        class TeamAgent(ClaudeCode):
            pass

        self.addCleanup(plugins._REGISTRY["harness"].pop, "defaults-team-agent", None)
        self.addCleanup(plugins._SOURCES["harness"].pop, "defaults-team-agent", None)
        text, trial = self.scaffold("--harness", "defaults-team-agent")
        line = self.line(text, "max_budget_usd")
        self.assertIsNone(trial["max_budget_usd"])
        self.assertTrue(line.startswith("# max_budget_usd = 5 "), line)
        self.assertIn("ajx cannot tell whether defaults-team-agent enforces this", line)
        self.assertNotIn("not enforced", line)

    def test_the_budget_flag_overrides_the_default_cap(self):
        text, trial = self.scaffold("--max-budget-usd", "12.5")
        self.assertEqual(trial["max_budget_usd"], 12.5)
        self.assertIn("enforced by claude-code", self.line(text, "max_budget_usd"))


if __name__ == "__main__":
    unittest.main()
