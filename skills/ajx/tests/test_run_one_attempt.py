"""`ajx run --runs <attempt>` acts on the named attempt only: the model calls are counted with a
recording stand-in for `claude`, and every other attempt's files are compared byte for byte."""

import hashlib
import os
import shutil
import subprocess
import sys
import tempfile
import unittest
from pathlib import Path

import _testenv  # noqa: F401  (own HOME, TMPDIR and sign-in variables; no real agent program)
from ajx.util import read_json

HERE = Path(__file__).resolve().parent
AJX = HERE.parent / "bin" / "ajx"
ALL = "['a-r1', 'b-r1', 'a-r2', 'b-r2', 'b-r3', 'a-r3']"


class OneAttemptCase(unittest.TestCase):
    """A finished trial of two cells with three attempts each. The worker and the reporter are the
    recording stand-in, so every model call the CLI would make is one line in `self.record`."""
    parallel = 1

    def setUp(self):
        self._tmp = tempfile.TemporaryDirectory()
        self.tmp = Path(self._tmp.name).resolve()
        fake = self.tmp / "fake"
        fake.mkdir()
        shutil.copy(HERE / "fixtures" / "recording-claude", fake / "claude")
        (fake / "claude").chmod(0o755)
        self.record, self.marker = self.tmp / "calls.log", self.tmp / "teardown.log"
        self.env = {**os.environ, "PATH": f"{fake}{os.pathsep}{os.environ['PATH']}", "AJX_FAKE_REC": str(self.record)}
        self.trial = self.tmp / "trial.toml"
        (self.tmp / "task-prompt.md").write_text("say hi\n")
        self.trial.write_text(f'''[trial]
id = "t"
product = "p"
workspace_root = "{self.tmp / "ws"}"
repetitions = 3
parallel = {self.parallel}
timeout_seconds = 60
narrate_timeout_seconds = 60
[task]
prompt_file = "task-prompt.md"
[[verify]]
name = "true"
type = "shell"
run = "true"
[[teardown]]
run = "echo $AJX_RUN_TOKEN >> {self.marker}"
[reporter]
harness = "claude-code"
[[cells]]
id = "a"
harness = "claude-code"
[[cells]]
id = "b"
harness = "claude-code"
''')
        self.out = self.tmp / "ajx-reports" / "p" / "t"
        full = self.run_cli()
        self.assertEqual(full.returncode, 0, full.stdout + full.stderr)

    def tearDown(self):
        self._tmp.cleanup()

    def run_cli(self, *extra):
        return subprocess.run([sys.executable, str(AJX), "run", str(self.trial), *extra], capture_output=True,
                              text=True, timeout=180, env=self.env)

    def files(self):
        """Each attempt with a digest of every file under its folder."""
        sums = {}
        for run in sorted((self.out / "runs").iterdir()):
            digest = hashlib.sha256()
            for path in sorted(p for p in run.rglob("*") if p.is_file()):
                digest.update(f"{path.relative_to(run)}\0{hashlib.sha256(path.read_bytes()).hexdigest()}\n".encode())
            sums[run.name] = digest.hexdigest()
        return sums

    def model_calls(self):
        """The stand-in's calls as "<kind> <last two parts of the folder it ran in>", sorted. A version
        probe is not a model call."""
        lines = self.record.read_text().splitlines() if self.record.is_file() else []
        calls = [line.split("\t", 1) for line in lines]
        return sorted(f"{kind} {'/'.join(Path(where).parts[-2:])}" for kind, where in calls if kind != "version")

    def teardowns(self):
        return len(self.marker.read_text().splitlines())

    @staticmethod
    def changed(before, after):
        return sorted(run for run, digest in after.items() if before.get(run) != digest)


class RunOneAttemptTest(OneAttemptCase):
    def test_one_attempt_leaves_the_other_attempts_alone(self):
        before = self.files()
        self.assertEqual((len(before), self.teardowns()), (6, 6))
        order = read_json(self.out / "matrix-plan.json")["order"]

        self.record.unlink()
        res = self.run_cli("--runs", "a-r2", "--stages", "extract,measure,render")
        self.assertEqual(res.returncode, 0, res.stdout + res.stderr)
        # the asks came out the same, so the kept synthesis is used and not paid for again
        self.assertEqual(self.model_calls(), ["report-schema a-r2/extract.reporter"])
        after = self.files()
        self.assertEqual(self.changed(before, after), ["a-r2"])
        self.assertEqual(read_json(self.out / "matrix-plan.json")["order"], order)

        self.record.unlink()
        res = self.run_cli("--runs", "a-r2", "--stages", "teardown,render")
        self.assertEqual(res.returncode, 0, res.stdout + res.stderr)
        self.assertEqual(self.teardowns(), 6)   # it is confirmed and its files are in the reports: no command runs again
        self.assertEqual(self.model_calls(), [])
        self.assertEqual(self.changed(after, self.files()), ["a-r2"])

class RunRefusesUnknownAttemptTest(OneAttemptCase):
    def test_an_attempt_that_is_not_in_the_plan_refuses_the_whole_request(self):
        before = self.files()
        self.record.unlink()
        for args, want in (
                (["--runs", "a-r9"], f"unknown attempt id(s) ['a-r9']; attempts are {ALL}"),
                (["--runs", "a-r1,zz-r1"], f"unknown attempt id(s) ['zz-r1']; attempts are {ALL}"),
                (["--runs", "a"], f"unknown attempt id(s) ['a']; attempts are {ALL}"),
                (["--runs", ""], f"no attempt id was given; attempts are {ALL}"),
                (["--runs="], f"no attempt id was given; attempts are {ALL}"),
                (["--cells", "b", "--runs", "a-r1"],
                 "unknown attempt id(s) ['a-r1']; attempts are ['b-r1', 'b-r2', 'b-r3']")):
            for stages in ("extract,measure,render", "teardown,render"):
                res = self.run_cli(*args, "--stages", stages)
                self.assertEqual((res.returncode, res.stderr.strip()), (2, "trial file error: " + want), args)
        self.assertEqual((self.model_calls(), self.teardowns()), ([], 6))
        self.assertEqual(self.changed(before, self.files()), [])


class OwnFolderInRunsTest(OneAttemptCase):
    """Fault H942: a folder of the person in runs/ ended a paid run with exit 2, and the advice was to pay for all of it again."""

    def cli(self, *args):
        return subprocess.run([sys.executable, str(AJX), *map(str, args)], capture_output=True, text=True, timeout=180, env=self.env)

    def repetitions(self, was, now):
        self.trial.write_text(self.trial.read_text().replace(f"repetitions = {was}", f"repetitions = {now}"))

    def workers(self):
        return sum(call.startswith("execute ") for call in self.model_calls())

    def test_a_folder_of_the_person_in_runs_ends_no_paid_run(self):
        runs = self.out / "runs"
        for name, text in (("jottings/a.md", "mine"), ("exp-r1/run.md", "mine"), ("lr-r1/state.json", '{"lr": 1}')):
            (runs / name).parent.mkdir()
            (runs / name).write_text(text)
        self.repetitions(3, 4)
        for args in (("run", self.trial), ("status", self.trial), ("status", self.out), ("report", self.trial, "--no-synthesis")):
            res = self.cli(*args)
            self.assertEqual(res.returncode, 0, res.stdout + res.stderr)
            self.assertNotRegex(res.stdout, "jottings|exp-r1|lr-r1")
        self.assertEqual((self.workers(), (runs / "jottings/a.md").read_text(), len(self.files())), (8, "mine", 11))

        # a-r4 loses its state. In the plan it is refused, and outside it too, before a worker for b-r3 is paid
        (runs / "a-r4/state.json").unlink()
        shutil.rmtree(runs / "b-r3")
        res = self.cli("run", self.trial)
        self.assertEqual(res.returncode, 2, res.stdout + res.stderr)
        self.assertIn("a-r4: state.json is missing from a nonempty run directory", res.stderr)
        self.repetitions(4, 3)
        for cmd in ("run", "status", "doctor"):
            res = self.cli(cmd, self.trial)
            self.assertNotEqual(res.returncode, 0, res.stdout + res.stderr)
            self.assertIn(f"move `{runs / 'a-r4'}` out of `runs/`", res.stdout + res.stderr)
            self.assertNotIn("use a new output folder", res.stdout + res.stderr)
        self.assertEqual(self.workers(), 8)   # none was paid before the refusal
        (runs / "a-r4").rename(self.tmp / "a-r4")
        res = self.cli("run", self.trial)
        self.assertEqual((res.returncode, self.workers()), (0, 9), res.stdout + res.stderr)


class RunOneAttemptInParallelTest(RunOneAttemptTest):
    parallel = 2


if __name__ == "__main__":
    unittest.main()
