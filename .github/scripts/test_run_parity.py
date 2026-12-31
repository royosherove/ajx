"""The side-by-side parity run loses no test and hides no failure."""
import contextlib
import importlib.util
import io
import os
from pathlib import Path
import subprocess
import sys
import tempfile
import unittest
from unittest import mock


spec = importlib.util.spec_from_file_location("run_parity", Path(__file__).with_name("run_parity.py"))
run_parity = importlib.util.module_from_spec(spec)
spec.loader.exec_module(run_parity)

# Stands in for go: lists five tests, then ends each one it is asked for as the case says.
GO = """#!/bin/sh
if [ "$2" = -list ]; then printf 'TestParityA\\nTestParityAB\\nTestParityC\\nFuzzParityD\\nExampleParityE\\nok  \\tparity\\t0.1s\\n'; exit 0; fi
code=0
for name in $(echo "$3" | tr -d '^()$' | tr '|' ' '); do
  case "$name" in
    TestParityC) %s ;;
    *) echo "--- PASS: $name (0.10s)" ;;
  esac
done
exit $code
"""


class RunParityTest(unittest.TestCase):
    def run_with(self, case, parts=2, share=(1, 1)):
        with tempfile.TemporaryDirectory(prefix="ajx-run-parity-test-") as folder:
            go = Path(folder, "go")
            go.write_text(GO % case)
            go.chmod(0o755)
            said = io.StringIO()
            with contextlib.redirect_stdout(said):
                code = run_parity.run(folder, parts, "1m", str(go), folder, share)
            return code, said.getvalue()

    def test_every_listed_test_runs_once(self):
        for parts in (1, 2, 5, 9):
            code, said = self.run_with('echo "--- PASS: $name (0.10s)"', parts)
            self.assertEqual(code, 0, said)
            for name in ("TestParityA", "TestParityAB", "TestParityC", "FuzzParityD", "ExampleParityE"):
                self.assertEqual(said.count(f"--- PASS: {name} ("), 1, said)
            self.assertIn("5 tests listed, 5 ended", said)

    def test_the_shares_together_run_every_test_once(self):
        for shares in (1, 2, 3, 7):
            ran = []
            for share in range(1, shares + 1):
                code, said = self.run_with('echo "--- PASS: $name (0.10s)"', share=(share, shares))
                self.assertEqual(code, 0, said)
                self.assertIn(f"share {share} of {shares}: ", said)
                self.assertIn("of the package's 5 tests\n", said)
                ran += [name for _, name, _ in run_parity.ENDED.findall(said)]
            self.assertEqual(sorted(ran), ["ExampleParityE", "FuzzParityD", "TestParityA", "TestParityAB", "TestParityC"])

    def test_a_share_that_is_none_is_refused(self):
        for share in ("0/2", "3/2", "1/0", "2", "1/2/3", "-1/2", ""):
            with self.subTest(share=share), mock.patch.object(sys, "argv", ["run_parity.py", f"--share={share}"]), \
                    mock.patch.object(run_parity, "run") as run, contextlib.redirect_stderr(io.StringIO()):
                with self.assertRaises(SystemExit) as stopped:
                    run_parity.main()
                self.assertEqual(stopped.exception.code, 2)
                run.assert_not_called()

    def test_a_failure_in_one_part_fails_the_run(self):
        code, said = self.run_with('echo "--- FAIL: $name (0.10s)"; code=1')
        self.assertEqual(code, 1)
        self.assertIn("FAILED: TestParityC\n", said)

    def test_a_failed_test_fails_the_run_when_go_says_0(self):
        self.assertEqual(self.run_with('echo "--- FAIL: $name (0.10s)"')[0], 1)

    def test_a_part_that_fails_after_its_tests_passed_is_named(self):
        code, said = self.run_with('echo "--- PASS: $name (0.10s)"; code=1')
        self.assertEqual(code, 1)
        self.assertIn("FAILED: part 1 (exit code 1)", said)

    def test_a_test_that_did_not_end_fails_the_run(self):
        code, said = self.run_with(":")
        self.assertEqual(code, 1)
        self.assertIn("NOT ENDED: TestParityC\n", said)

    # Stands in for a process that outlives its test and has made its folder again.
    WRITER = ("import os,sys,time\n"
              "os.makedirs(sys.argv[1] + '/tmp-1/again')\n"
              "print('ready', flush=True)\n"
              "time.sleep(60)\n")
    TOKEN = "0a" * 32

    def main_with(self, case, writer):
        """Run main() with the stand-in for go and, with writer, a process that outlives the tests."""
        with tempfile.TemporaryDirectory(prefix="ajx-run-parity-test-") as top:
            go, folder, said = Path(top, "go"), Path(top, "parts"), io.StringIO()
            go.write_text(GO % case)
            go.chmod(0o755)
            folder.mkdir()
            temporary = tempfile.TemporaryDirectory(dir=top)
            temporary.cleanup()
            temporary.name = str(folder)
            real, started = run_parity.run, []
            if writer:  # it can win the race against the removal
                temporary.cleanup = lambda: None

            def run(parts_in, parts, timeout, share):
                code = real(parts_in, parts, timeout, str(go), top, share)
                if writer:
                    started.append(subprocess.Popen([sys.executable, "-I", "-c", self.WRITER, str(folder), self.TOKEN], stdout=subprocess.PIPE))
                    started[0].stdout.readline()
                return code

            try:
                with mock.patch.object(run_parity, "run", run), mock.patch.object(sys, "argv", ["run_parity.py"]), \
                        mock.patch.object(run_parity.tempfile, "TemporaryDirectory", return_value=temporary), contextlib.redirect_stdout(said):
                    code = run_parity.main()
                return code, said.getvalue(), started[0].pid if started else None, folder.exists()
            finally:
                for process in started:
                    process.kill()
                    process.wait()
                    process.stdout.close()

    def test_the_tests_alone_decide_when_the_folder_cannot_be_removed(self):
        for case, want in (('echo "--- PASS: $name (0.10s)"', 0), ('echo "--- FAIL: $name (0.10s)"; code=1', 1), (":", 1)):
            with self.subTest(case=case):
                code, said, pid, left = self.main_with(case, writer=True)
                self.assertEqual(code, want, said)
                if os.path.exists("/proc/self/cmdline"):
                    self.assertIn(f"\n  {pid}: {sys.executable}", said.partition("STILL RUNS")[2], said)
                self.assertTrue(left)
                self.assertIn("NOT REMOVED: ", said)
                self.assertNotIn(self.TOKEN, said)
                self.assertIn("/parts/tmp-1/again\n", said)

    def test_a_removed_folder_says_nothing(self):
        code, said, _, left = self.main_with('echo "--- PASS: $name (0.10s)"', writer=False)
        self.assertEqual((code, left), (0, False))
        self.assertNotIn("NOT REMOVED", said)
        self.assertNotIn("STILL RUNS", said)


if __name__ == "__main__":
    unittest.main()
