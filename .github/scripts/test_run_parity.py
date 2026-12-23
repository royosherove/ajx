"""The side-by-side parity run loses no test and hides no failure."""
import contextlib
import importlib.util
import io
from pathlib import Path
import tempfile
import unittest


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
    def run_with(self, case, parts=2):
        with tempfile.TemporaryDirectory(prefix="ajx-run-parity-test-") as folder:
            go = Path(folder, "go")
            go.write_text(GO % case)
            go.chmod(0o755)
            said = io.StringIO()
            with contextlib.redirect_stdout(said):
                code = run_parity.run(folder, parts, "1m", str(go), folder)
            return code, said.getvalue()

    def test_every_listed_test_runs_once(self):
        for parts in (1, 2, 5, 9):
            code, said = self.run_with('echo "--- PASS: $name (0.10s)"', parts)
            self.assertEqual(code, 0, said)
            for name in ("TestParityA", "TestParityAB", "TestParityC", "FuzzParityD", "ExampleParityE"):
                self.assertEqual(said.count(f"--- PASS: {name} ("), 1, said)
            self.assertIn("5 tests listed, 5 ended", said)

    def test_a_failure_in_one_part_fails_the_run(self):
        code, said = self.run_with('echo "--- FAIL: $name (0.10s)"; code=1')
        self.assertEqual(code, 1)
        self.assertIn("FAILED: TestParityC\n", said)

    def test_a_part_that_fails_after_its_tests_passed_is_named(self):
        code, said = self.run_with('echo "--- PASS: $name (0.10s)"; code=1')
        self.assertEqual(code, 1)
        self.assertIn("FAILED: part 1 (exit code 1)", said)

    def test_a_test_that_did_not_end_fails_the_run(self):
        code, said = self.run_with(":")
        self.assertEqual(code, 1)
        self.assertIn("NOT ENDED: TestParityC\n", said)


if __name__ == "__main__":
    unittest.main()
