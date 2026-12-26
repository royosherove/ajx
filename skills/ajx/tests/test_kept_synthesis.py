"""`ajx report` calls the reporter model for the synthesis only when something it is made from has
changed. The calls are counted with the recording stand-in for `claude`; its answers never look alike."""

import json
import os
import shutil
import subprocess
import sys
import unittest

import _guard  # noqa: F401  (no test may start a real agent program)
import test_run_one_attempt as attempts
from ajx.util import read_json, write_json

CALL = ["report-schema synthesis/synthesize.reporter"]


class KeptSynthesisTest(attempts.OneAttemptCase):
    def setUp(self):
        super().setUp()
        self.kept = self.out / "synthesis" / "clusters.json"
        self.first = self.title()
        self.assertTrue(self.first)
        self.record.unlink()

    def title(self):
        """The synthesis the page shows, or None; the three files must agree."""
        clusters = read_json(self.out / "matrix.json")["clusters"]
        title = clusters[0]["title"] if clusters else None
        for page in ("matrix.md", "index.html"):
            text = (self.out / page).read_text()
            self.assertEqual("Shared ask" in text, bool(title), page)
            self.assertIn(title or "", text)
        return title

    def command(self, *args):
        return [sys.executable, str(attempts.AJX), "report", str(self.trial), *args]

    def report(self, *args, calls=(), **env):
        """Run `ajx report`, check which model calls it made, and return the title shown."""
        self.record.unlink(missing_ok=True)
        res = subprocess.run(self.command(*args), capture_output=True, text=True, timeout=180, env={**self.env, **env})
        self.assertEqual((res.returncode, res.stdout), (0, f"{self.out / 'index.html'}\n"), res.stderr)
        self.assertEqual(self.model_calls(), list(calls), res.stderr)
        self.notes = res.stderr
        return self.title()

    def edit_asks(self, run, change):
        path = self.out / "runs" / run / "asks.json"
        asks = read_json(path)
        change(asks["asks"])
        write_json(path, asks)

    def test_unchanged_runs_make_no_call(self):
        for _ in range(2):
            self.assertEqual(self.report(), self.first)
        self.assertIn("no model call", self.notes)
        # a run whose asks and files are the same is no reason either: `ajx run` ends with the same report
        self.assertEqual(self.run_cli().returncode, 0)
        self.assertEqual((self.model_calls(), self.title()), ([], self.first))

    def test_each_changed_input_makes_one_call(self):
        def another_model():
            self.trial.write_text(self.trial.read_text().replace("[reporter]\n", '[reporter]\nmodel = "other"\n'))

        def another_sign_in():
            self.trial.write_text(self.trial.read_text().replace("[reporter]\n", '[reporter]\nauth = "gateway"\n')
                                  + '[auth.gateway]\ntype = "env"\nenv = { ANTHROPIC_BASE_URL = "http://localhost:1" }\n')

        def same_sign_in_name_other_values():
            self.trial.write_text(self.trial.read_text().replace("localhost:1", "localhost:2"))

        def product():
            self.trial.write_text(self.trial.read_text().replace('product = "p"', 'product = "p"\noutput_dir = "'
                                                                 + str(self.out) + '"').replace('product = "p"', 'product = "q"'))

        shown = self.first
        for change in (lambda: self.edit_asks("a-r2", lambda asks: asks[0].update(title="Another title")),
                       lambda: shutil.rmtree(self.out / "runs" / "b-r3"),
                       lambda: shutil.copytree(self.out / "runs" / "b-r2", self.out / "runs" / "b-r4"),
                       another_model, another_sign_in, same_sign_in_name_other_values, product):
            change()
            title = self.report(calls=CALL)
            self.assertNotEqual(title, shown)
            self.assertEqual(self.report(), title)
            shown = title

    def test_new_synthesis_is_made_when_asked(self):
        title = self.report("--new-synthesis", calls=CALL)
        self.assertNotEqual(title, self.first)
        self.assertEqual(self.report(), title)
        # a failed new one leaves the kept one, which is still current, in place
        self.assertEqual(self.report("--new-synthesis", calls=CALL, AJX_FAKE_SYNTHESIS="fail"), title)
        self.assertIn("the new call failed", self.notes)
        self.assertEqual(self.report(), title)

    def test_no_synthesis_calls_nothing_and_keeps_the_saved_one(self):
        self.assertIsNone(self.report("--no-synthesis"))
        self.assertEqual(self.report(), self.first)

    def test_a_failed_synthesis_is_not_kept_and_an_outdated_one_is_not_shown(self):
        self.edit_asks("a-r2", lambda asks: asks[0].update(title="Another title"))
        for _ in range(2):
            self.assertIsNone(self.report(calls=CALL, AJX_FAKE_SYNTHESIS="fail"))
            self.assertIn("synthesis skipped: ", self.notes)
        self.assertNotIn(self.report(calls=CALL), (None, self.first))

    def test_a_damaged_run_is_named(self):
        """No traceback: the error says which run it is and where its files are, as in the native CLI."""
        folder = self.out / "runs" / "a-r2"
        for name, damaged in (("run.json", "{}"), ("run.json", "null"), ("run.json", "[]"), ("run.json", '{"agent": "x"}'),
                              ("run.json", '{"run_id": "a-r2", '), ("asks.json", '{"asks": ["x"]}'),
                              ("verify.json", "[1]")):   # the last one ends the comparison, not the run's own page
            with self.subTest(name, damaged=damaged):
                saved = (folder / name).read_bytes()
                (folder / name).write_text(damaged)
                res = subprocess.run(self.command(), capture_output=True, text=True, timeout=180, env=self.env)
                (folder / name).write_bytes(saved)
                self.assertEqual((res.returncode, res.stdout, self.model_calls()), (1, "", []), res.stderr)
                self.assertIn("ajx: error: run a-r2 could not be reported: ", res.stderr)
                self.assertIn(f"(its saved files are in {folder})", res.stderr)
                self.assertNotIn("Traceback", res.stderr)

    def test_a_damaged_or_older_kept_file_is_made_again(self):
        good = read_json(self.kept)
        text = self.kept.read_text()

        def broken(**changes):
            return json.dumps({**good, **changes})

        cluster = good["clusters"][0]
        for bad in ("", broken(clusters=[1]),
                    broken(clusters=[{**cluster, "members": []}]), broken(clusters=[{"id": "AJX-001"}]),
                    broken(clusters=[{**cluster, "members": [{"run_id": "a-r1", "ask_id": "ASK-009"}]}]),
                    broken(inputs_sha256=None), json.dumps({k: good[k] for k in ("clusters", "reporter")})):  # v1.2.3
            with self.subTest(bad=bad[:60]):
                self.kept.write_text(bad, encoding="latin-1")
                title = self.report(calls=CALL)
                self.assertTrue(title)
                self.assertEqual(self.report(), title)

        # ajx cannot tell a cut file from one another tool wrote: it names the file and pays for nothing
        for bad in (text[:len(text) // 2], "[]", "null", "\xff", broken(clusters=None)):
            with self.subTest(bad=bad[:60]):
                self.kept.write_text(bad, encoding="latin-1")
                self.record.unlink(missing_ok=True)
                res = subprocess.run(self.command(), capture_output=True, text=True, timeout=180, env=self.env)
                self.assertEqual((res.returncode, self.model_calls()), (2, []), res.stderr)
                self.assertIn(str(self.kept), res.stderr)

    def test_an_answer_that_cannot_be_saved_is_still_shown(self):
        self.kept.unlink()
        self.env["AJX_FAKE_SYNTHESIS"] = "taken"
        self.assertTrue(self.report(calls=CALL))
        self.assertIn("could not be kept", self.notes)
        self.assertEqual(self.kept.read_text(), "mine\n")   # what appeared there during the call

    def test_nothing_to_group_is_said_when_a_new_one_is_asked_for(self):
        for run in (self.out / "runs").iterdir():
            if run.name != "a-r1":
                self.edit_asks(run.name, lambda asks: asks.clear())
        self.assertIsNone(self.report("--new-synthesis"))
        self.assertIn("nothing to group", self.notes)

    def test_two_reports_at_once_make_one_call(self):
        self.kept.unlink()
        env = {**self.env, "AJX_FAKE_SYNTHESIS": "slow"}
        both = [subprocess.Popen(self.command(), env=env, stdout=subprocess.PIPE, stderr=subprocess.PIPE, text=True)
                for _ in range(2)]
        notes = []
        for proc in both:
            out, err = proc.communicate(timeout=180)
            self.assertEqual((proc.returncode, out), (0, f"{self.out / 'index.html'}\n"), err)
            notes.append(err)
        self.assertEqual(self.model_calls(), CALL, notes)
        self.assertTrue(self.title())


del attempts.RunOneAttemptTest, attempts.RunRefusesUnknownAttemptTest, attempts.RunOneAttemptInParallelTest

if __name__ == "__main__":
    unittest.main()
