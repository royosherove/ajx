"""Where a shell [[verify]] check runs, and that the scaffold and the example trial say so."""

import importlib.util
import json
import sys
import tempfile
import unittest
from importlib.machinery import SourceFileLoader
from pathlib import Path

import _guard  # noqa: F401, E402  (no test starts a real agent program)

SKILL = Path(__file__).resolve().parents[1]

sys.path.insert(0, str(SKILL / "lib"))

from ajx import envcheck, plugins, render, runner, spec as specmod  # noqa: E402
from ajx.base import Harness  # noqa: E402
from ajx.util import read_json  # noqa: E402

SHARED = json.loads((SKILL / "tests/fixtures/check_places.json").read_text(encoding="utf-8"))
WORDS = ("shell check runs in the run's workspace", "machine running ajx",
         'or inside a declared [environments.*] environment with location = "environment"',
         "$AJX_TRIAL_DIR is this file's host folder", "not mounted in a container")


@plugins.register("harness", "check-location-fake")
class CheckLocationFakeHarness(Harness):
    binary = "true"
    clean_supported = True

    def plan(self, ctx):
        return {"session_id": "check-location-sid"}

    def execute(self, ctx):
        proc = self.run(ctx, ["sh", "-c", "echo made > made.txt"], "execute")
        return {**proc, "session_id": "check-location-sid"}


class CheckLocationTest(unittest.TestCase):
    def test_shell_check_runs_in_the_run_workspace_on_the_host(self):
        with tempfile.TemporaryDirectory() as temporary:
            root = Path(temporary).resolve()
            (root / "task-prompt.md").write_text("x\n")
            (root / "trial.toml").write_text(
                f'[trial]\nid = "t"\nproduct = "p"\nworkspace_root = {json.dumps(str(root / "ws"))}\n'
                '[task]\nprompt_file = "task-prompt.md"\n'
                '[[verify]]\nname = "where"\ntype = "shell"\n'
                'run = \'echo "pwd=$(pwd -P)"; echo "trial=$AJX_TRIAL_DIR"; '
                'test -f made.txt && test -f "$AJX_TRIAL_DIR/trial.toml"\'\n'
                '[[cells]]\nid = "f"\nharness = "check-location-fake"\n')
            spec = specmod.load(root / "trial.toml")
            run = runner.Run(spec, spec["cells"][0], 1, lambda m: None)
            state = run.go(stages=["prepare", "execute", "verify", "teardown"])
            workspace = state["paths"]["workspace"]
            check = read_json(run.run_dir / "verify.json")["checks"][0]
            self.assertTrue(check["passed"], check)
            self.assertEqual(check["location"], "host")
            self.assertIn(f"pwd={workspace}\n", check["stdout"])
            self.assertIn(f"trial={root}\n", check["stdout"])
            self.assertEqual(Path(workspace).parent.parent, root / "ws")

    def test_checks_that_run_here_while_setup_runs_in_the_container_are_named_in_one_line(self):
        place = lambda location: f"\nlocation = {json.dumps(location)}\n" if location else "\n"  # noqa: E731
        for case in SHARED["cases"]:
            with self.subTest(case["name"]), tempfile.TemporaryDirectory() as temporary:
                root = Path(temporary).resolve()
                (root / "p.md").write_text("Do it.\n")
                (root / "trial.toml").write_text(
                    '[trial]\nid = "t"\nproduct = "p"\nrepetitions = 2\n[task]\nprompt_file = "p.md"\n'
                    + "".join(f"[[setup]]\nrun = {json.dumps(run)}{place(location)}" for run, location in case["setup"])
                    + "".join(f"[[verify]]\nname = {json.dumps(name)}\nrun = {json.dumps(run)}{place(location)}" for name, run, location in case["verify"])
                    + '[environments.here]\nbackend = "local"\n[environments.box]\nbackend = "container"\n'
                    f'image = "sha256:{"a" * 64}"\n[auth.k]\ntype = "env"\nisolates_config = true\n'
                    f'[[cells]]\nid = "a"\nharness = "claude-code"\nauth = "k"\nenvironment = "{case["environment"]}"\n')
                spec = specmod.load(root / "trial.toml")
                said = specmod.check_place_notes(spec, specmod.run_plan(spec))
                self.assertEqual(len(said), min(len(case["told"]), 1), said)
                if said:
                    self.assertIn(f"run these checks: {', '.join(map(repr, case['told']))}. But [[setup]] prepares the project in the container (a),", said[0])
                    self.assertIn('location = "environment"', said[0])

    def test_the_side_of_the_checks_stands_beside_the_verdict_of_a_container(self):
        for case in SHARED["sides"]:
            with self.subTest(case):
                checks = [{"name": "tests", "location": location} for location in case["locations"]]
                if where := case.get("defined") or case.get("not_made"):
                    checks.append({"name": "tests", "not_made": "not_made" in case, "definition": {"location": where}})
                verify = {"checks": checks, "outcome": "failed", "passed": 0, "total": len(checks)}
                state = {"environment": {"backend": case["backend"]}, "stages": {"verify": {"status": case.get("verify", "")}}}
                self.assertEqual(envcheck.check_side(verify, state), case["said"])
                scope = render._verification_scope(verify, state)
                if case["said"]:
                    self.assertIn(f" ajx checks passed; {case['said']}; tests", scope)
                else:
                    self.assertNotIn("container", scope)

    def test_checks_that_run_here_while_setup_runs_in_the_container_are_named_in_one_line(self):
        place = lambda location: f"\nlocation = {json.dumps(location)}\n" if location else "\n"  # noqa: E731
        for case in SHARED["cases"]:
            with self.subTest(case["name"]), tempfile.TemporaryDirectory() as temporary:
                root = Path(temporary).resolve()
                (root / "p.md").write_text("Do it.\n")
                (root / "trial.toml").write_text(
                    '[trial]\nid = "t"\nproduct = "p"\nrepetitions = 2\n[task]\nprompt_file = "p.md"\n'
                    + "".join(f"[[setup]]\nrun = {json.dumps(run)}{place(location)}" for run, location in case["setup"])
                    + "".join(f"[[verify]]\nname = {json.dumps(name)}\nrun = {json.dumps(run)}{place(location)}" for name, run, location in case["verify"])
                    + '[environments.here]\nbackend = "local"\n[environments.box]\nbackend = "container"\n'
                    f'image = "sha256:{"a" * 64}"\n[auth.k]\ntype = "env"\nisolates_config = true\n'
                    f'[[cells]]\nid = "a"\nharness = "claude-code"\nauth = "k"\nenvironment = "{case["environment"]}"\n')
                spec = specmod.load(root / "trial.toml")
                said = specmod.check_place_notes(spec, specmod.run_plan(spec))
                self.assertEqual(len(said), min(len(case["told"]), 1), said)
                if said:
                    self.assertIn(f"run these checks: {', '.join(map(repr, case['told']))}. But [[setup]] prepares the project in the container (a),", said[0])
                    self.assertIn('location = "environment"', said[0])

    def test_the_side_of_the_checks_stands_beside_the_verdict_of_a_container(self):
        for case in SHARED["sides"]:
            with self.subTest(case):
                checks = [{"name": "tests", "location": location} for location in case["locations"]]
                if where := case.get("defined") or case.get("not_made"):
                    checks.append({"name": "tests", "not_made": "not_made" in case, "definition": {"location": where}})
                verify = {"checks": checks, "outcome": "failed", "passed": 0, "total": len(checks)}
                state = {"environment": {"backend": case["backend"]}, "stages": {"verify": {"status": case.get("verify", "")}}}
                self.assertEqual(envcheck.check_side(verify, state), case["said"])
                scope = render._verification_scope(verify, state)
                if case["said"]:
                    self.assertIn(f" ajx checks passed; {case['said']}; tests", scope)
                else:
                    self.assertNotIn("container", scope)

    def test_scaffold_and_example_say_where_a_shell_check_runs(self):
        path = str(SKILL / "bin" / "ajx")
        module_spec = importlib.util.spec_from_file_location("ajx_cli_check_location", path,
                                                            loader=SourceFileLoader("ajx_cli_check_location", path))
        cli = importlib.util.module_from_spec(module_spec)
        module_spec.loader.exec_module(cli)
        lines = cli.TRIAL_TEMPLATE.split("\n")
        start = next(i for i, line in enumerate(lines) if line.startswith("# [[verify]]"))
        under = []
        for line in lines[start + 1:]:
            if not line.startswith("    "):
                break
            under.append(line.strip())
        self.assertTrue(under and all(line.startswith("#") for line in under), under)
        example = (SKILL / "examples/trial.toml").read_text(encoding="utf-8").split("\n")
        first = next(i for i, line in enumerate(example) if "shell check runs" in line)
        self.assertTrue(all(line.startswith("# ") for line in example[first:first + 3]), example[first:first + 3])
        briefing = " ".join((SKILL / "references/briefing.md").read_text(encoding="utf-8").split())
        for words in WORDS:
            self.assertIn(words, " ".join(line.lstrip("# ") for line in under))
            self.assertIn(words, " ".join(line.lstrip("# ") for line in example[first:first + 3]))
        for words in ("A shell `[[verify]]` check runs in the run's workspace", "machine running ajx",
                      'or inside a declared `[environments.*]` environment with `location = "environment"`',
                      "`$AJX_TRIAL_DIR` is the host folder holding `trial.toml`", "not mounted in a container"):
            self.assertIn(words, briefing)


if __name__ == "__main__":
    unittest.main()
