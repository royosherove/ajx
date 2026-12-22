"""Checks can hold on the starting files: they never make a run "succeeded" when its worker did not end well."""

import contextlib
import importlib.machinery
import importlib.util
import io
import json
import shutil
import sys
import tempfile
import unittest
from argparse import Namespace
from pathlib import Path

sys.dont_write_bytecode = True
sys.path.insert(0, str(Path(__file__).resolve().parents[1] / "lib"))

import _guard  # noqa: F401, E402  (no test starts a real agent program)
import _testenv  # noqa: F401, E402  (own HOME, TMPDIR and sign-in variables)
from ajx import console, envcheck, runner, spec as specmod  # noqa: E402
from ajx.util import read_json, write_json  # noqa: E402

SKILL = Path(__file__).resolve().parents[1]
DONE = {"execute": {"status": "done"}}


def cli():
    loader = importlib.machinery.SourceFileLoader("ajx_cli_dead_worker", str(SKILL / "bin" / "ajx"))
    module = importlib.util.module_from_spec(importlib.util.spec_from_loader(loader.name, loader))
    loader.exec_module(module)
    return module


class DeadWorkerTest(unittest.TestCase):
    def test_the_rule(self):
        for problem, state in (
                (None, {"stages": DONE, "execute": {"exit_code": 0, "stop_reason": "exit"}}),
                (None, {}),
                (None, {"stages": {"execute": {"status": "running"}}, "execute": {"stop_reason": "running"}}),
                (None, {"stages": {"execute": "x"}, "execute": "x"}),
                (None, {"stages": "x", "execute": {"exit_code": True}}),
                ("the worker exited with an error (exit 1)", {"stages": DONE, "execute": {"exit_code": 1, "stop_reason": "exit_1"}}),
                ("the worker reached the time limit", {"stages": DONE, "execute": {"exit_code": 0, "timed_out": True}}),
                ("the worker was ended by signal 9", {"stages": DONE, "execute": {"exit_code": -9, "stop_reason": "exit_-9"}}),
                ("the worker ended without an exit code", {"stages": DONE, "execute": {"exit_code": None, "stop_reason": "exit_None"}}),
                ("the worker was interrupted", {"stages": {"execute": {"status": "interrupted"}}}),
                ("running the worker failed", {"stages": {"execute": {"status": "error"}}})):
            with self.subTest(state=state):
                self.assertEqual(envcheck.worker_problem(state), problem)
                self.assertEqual(envcheck.task_outcome("succeeded", state), "worker_failed" if problem else "succeeded")
                for kept in ("failed", "partial", "not_run", None):
                    self.assertEqual(envcheck.task_outcome(kept, state), kept)

    def test_no_surface_calls_it_succeeded(self):
        for worker, limit, problem in (("exit 1", 60, "the worker exited with an error (exit 1)"),
                                       ("sleep 30", 1, "the worker reached the time limit"),
                                       ("true", 60, None)):
            with self.subTest(worker=worker), tempfile.TemporaryDirectory(prefix="ajx-dead-worker-") as temp:
                root = Path(temp).resolve() / "trial"
                shutil.copytree(SKILL / "examples" / "console-demo", root)
                (root / "trial.toml").write_text(f"""
[trial]
id = "t"
product = "orders-cli"
workspace_root = {json.dumps(str(root / ".ws"))}
output_dir = "out"
timeout_seconds = {limit}
[task]
prompt_file = "task-prompt.md"
fixture_dir = "fixture"
[[verify]]
name = "still there"
run = "test -s orders.json"
[reporter]
harness = "console-demo"
[adapters.sh1]
execute = ["/bin/sh", "-c", {json.dumps(worker)}]
[[cells]]
id = "a"
harness = "sh1"
""")
                runner.run_matrix(specmod.load(root / "trial.toml"), log=lambda *_: None, synthesize=False)
                run, want = root / "out" / "runs" / "a-r1", "worker_failed" if problem else "succeeded"
                verify = read_json(run / "verify.json", {})
                self.assertEqual((verify["outcome"], verify["passed"], verify["worker_problem"]), (want, 1, problem))
                self.assertEqual(read_json(run / "run.json", {})["task_outcome_verified"], want)
                for page in (run / "report.html", root / "out" / "index.html"):
                    self.assertEqual("Verified success" in page.read_text(), problem is None, page)
                # what an ajx before this rule saved
                write_json(run / "verify.json", {**verify, "outcome": "succeeded"})
                said = io.StringIO()
                with contextlib.redirect_stdout(said):
                    cli().cmd_status(Namespace(trial=str(root / "trial.toml")))
                self.assertIn(want, said.getvalue())
                self.assertEqual("succeeded" in said.getvalue(), problem is None)
                self.assertIn(problem or "", said.getvalue())
                self.assertEqual(console.since(root / "trial.toml")["runs"][0]["verified"], want)


if __name__ == "__main__":
    unittest.main()
