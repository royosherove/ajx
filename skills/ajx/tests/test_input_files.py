"""An old verdict is never given as today's when a file that a check can read changed since."""

import hashlib
import json
import os
import shlex
import shutil
import socket
import subprocess
import sys
import time
import unittest
from datetime import datetime, timezone
from pathlib import Path
from unittest import mock

sys.dont_write_bytecode = True
sys.path.insert(0, str(Path(__file__).resolve().parents[1] / "lib"))

import _guard  # noqa: F401, E402  (no test starts a real agent program)
import _testenv  # noqa: F401, E402  (own HOME, TMPDIR and sign-in variables)
import test_rerun_inputs  # noqa: E402  (its trial; importing the class would run its tests twice)
from ajx import inputfiles, printed, runner, spec as specmod  # noqa: E402

AJX = Path(__file__).resolve().parents[1] / "bin" / "ajx"


class InputFilesTest(unittest.TestCase):
    edit = test_rerun_inputs.RerunInputsTest.edit
    evidence = test_rerun_inputs.RerunInputsTest.evidence

    def setUp(self):
        test_rerun_inputs.RerunInputsTest.setUp(self)

    def run_matrix(self, *args, began=None, **kwargs):
        inputfiles._MARKS.clear()   # another process, which began now
        inputfiles._STARTED = began or time.time()
        test_rerun_inputs.RerunInputsTest.run_matrix(self, *args, **kwargs)

    def since(self):
        inputfiles._MARKS.clear()   # another process
        return runner.inputs_since(specmod.load(self.trial, cleanup_only=True))

    def cli(self, *args):
        return subprocess.run([sys.executable, "-I", str(AJX), *args], capture_output=True, text=True, timeout=120)

    def test_a_changed_file_is_refused_and_put_back_it_is_not(self):
        self.edit("[trial]", '[env]\nFLAG = "yes"\n\n[trial]')
        expected, script = self.root / "expected.csv", self.root / "check.sh"
        script.write_text("true\n")
        outside = self.root.parent / "shared.txt"
        outside.write_text("1\n")
        (self.root / "shared.txt").symlink_to(outside)
        self.run_matrix()
        before, original = self.evidence(), self.trial.read_text()
        text = expected.read_text()

        def new_case():
            (self.root / "fixture" / "more").mkdir()
            (self.root / "fixture" / "more" / "case.json").write_text("{}\n")

        def no_case():
            (self.root / "fixture" / "more" / "case.json").unlink()
            (self.root / "fixture" / "more").rmdir()

        changes = (
            ("expected.csv (changed)", lambda: expected.write_text("NEVER\n"), lambda: expected.write_text(text)),
            ("expected.csv (gone)", expected.unlink, lambda: expected.write_text(text)),
            ("check.sh (changed)", lambda: script.chmod(0o755), lambda: script.chmod(0o644)),
            ("shared.txt (changed)", lambda: outside.write_text("2\n"), lambda: outside.write_text("1\n")),
            ("the [env] values of demo (changed)", lambda: self.edit('FLAG = "yes"', 'FLAG = "no"'),
             lambda: self.trial.write_text(original)),
        )
        for name, change, back in changes:
            with self.subTest(name):
                change()
                self.assertEqual(self.since().changed, [name])
                for kwargs in ({}, {"stages": ["verify"]}, {"dry_run": True}):
                    with self.assertRaises(specmod.SpecError) as refused:
                        self.run_matrix(**kwargs)
                    self.assertIn(name, str(refused.exception))
                self.assertEqual(self.evidence(), before)
                back()
                os.utime(expected)   # only its time changed
                since = self.since()
                self.assertEqual((since.changed, since.unsure), ([], []))
        new_case()   # a starting file: the attempt has its own copy, and its report is not done
        self.assertEqual(self.since().changed, ["fixture/more/case.json (new)"])
        self.run_matrix(dry_run=True)
        expected.write_text("NEVER\n")   # and a file of the checks
        with self.assertRaises(specmod.SpecError):
            self.run_matrix(dry_run=True)
        expected.write_text(text)
        no_case()
        self.run_matrix()

    def test_what_ajx_and_its_tools_write_is_no_change(self):
        self.edit('fixture_dir = "fixture"', 'fixture_dir = "."')
        (self.root / "earlier.toml").write_text(self.trial.read_text())
        self.run_matrix()
        self.assertNotIn("earlier.toml", (self.out / inputfiles.INPUTS_FILE).read_text())
        for name in (".git/index", ".ajx-console/server.json", "plugins/__pycache__/x.pyc", ".DS_Store",
                     "ajx-reports/p/other/index.html"):
            path = self.root / name
            path.parent.mkdir(parents=True, exist_ok=True)
            path.write_text("x")
        since = self.since()
        self.assertEqual((since.changed, since.unsure), ([], []))
        (self.root / "second.toml").write_text(self.trial.read_text())   # another trial in the same folder
        self.assertEqual((self.since().changed, self.since().unsure), ([], []))
        inputfiles.note_own_files(specmod.load(self.trial, cleanup_only=True), [self.root / "fixture" / "report.html"])
        (self.root / "fixture" / "report.html").write_text("x")
        self.assertEqual(self.since().changed, [])
        (self.root / "notes.md").write_text("x")   # nothing tells whether a check would use it
        since = self.since()
        self.assertEqual((since.changed, since.unsure), ([], ["notes.md (new)"]))
        self.run_matrix()

    def test_what_a_command_of_the_trial_writes_does_not_block_the_folder(self):
        (self.root / "made").mkdir()
        (self.root / "made" / "count.txt").write_text("0\n")
        self.edit('[[teardown]]\nrun = "true"',
                  '[[teardown]]\nrun = "echo a > $AJX_TRIAL_DIR/made/new.txt; echo b >> $AJX_TRIAL_DIR/made/count.txt"')
        self.run_matrix()
        since = self.since()
        self.assertEqual((since.changed, since.unsure),
                         ([], ["made/count.txt (changed while the attempts ran)",
                               "made/new.txt (new while the attempts ran)"]))
        self.run_matrix()
        os.utime(self.root / "made" / "count.txt", (1, 1))   # only its time: still what the command wrote
        self.assertEqual(self.since().changed, [])
        (self.root / "made" / "count.txt").write_text("9\n")   # written at another time: by the person
        self.assertEqual(self.since().changed, ["made/count.txt (changed)"])

    def test_a_file_that_was_other_during_the_run_is_named_when_it_is_put_back(self):
        expected, gone = self.root / "expected.csv", self.root / "old.out"
        text = expected.read_text()
        gone.write_text("x")
        self.edit('[[teardown]]\nrun = "true"',
                  '[[teardown]]\nrun = "cd $AJX_TRIAL_DIR; echo lax > expected.csv; rm old.out; echo > hint.txt; echo > password.txt"')
        self.run_matrix()
        (self.root / "hint.txt").unlink()
        os.utime(self.root / "password.txt")
        expected.write_text(text)
        (self.root / "notes.md").write_text("a neighbour")   # moves the folder's own time
        self.assertEqual((self.since().changed, self.since().unsure),
                         ([], ["expected.csv (was different when a run ended)", "hint.txt (was there when a run ended)",
                               "notes.md (new)", "old.out (gone while the attempts ran)",
                               "password.txt (new while the attempts ran)"]))
        (self.root / "password.txt").unlink()
        self.assertIn("password.txt (was there when a run ended)", self.since().unsure)

    def test_names_of_secrets(self):
        for name in (".env", ".env.local", "prod.env", "dbpassword.txt", "accessToken.json", "a/api-key.txt", "tls.key.bak",
                     "pass.txt", "id_rsa", "server.pem", "auth.json"):
            self.assertTrue(inputfiles._secret_file(name), name)
        for name in ("tokenizer.py", "passing.csv", "test_passes.py", "bypass.json", "secretary.md", "keys.json"):
            self.assertFalse(inputfiles._secret_file(name), name)

    def test_a_changed_setting_is_refused_and_its_value_is_kept_nowhere(self):
        secret = "hunter" + "2"
        self.edit("[trial]", f'[env]\nPIN = "{secret}"\n\n[adapters.sh1]\nversion = ["true"]\n'
                             'execute = ["/bin/sh", "-c", "echo one > f"]\n\n[trial]')
        self.edit('id = "demo"\nharness = "console-demo"', 'id = "demo"\nharness = "sh1"')
        self.run_matrix()
        original = self.trial.read_text()
        record = json.loads((self.out / inputfiles.INPUTS_FILE).read_text())["settings"]
        saved = "".join(p.read_text(errors="replace") for p in self.out.rglob("*.json"))
        self.assertNotIn(secret, saved)
        for guess in (secret, f"PIN\0{secret}\0", json.dumps({"PIN": secret}), f'env\0{json.dumps({"PIN": secret})}'):
            self.assertNotIn(hashlib.sha256(guess.encode()).hexdigest(), saved)
        key = self.root / ".ajx-console" / "settings.key"
        self.assertEqual(key.stat().st_mode & 0o777, 0o600)
        self.assertNotIn(key.read_text().strip(), saved)
        self.assertEqual(record["cells"]["demo"]["runner"], None)
        for name, old, new in (("the [env] values of demo (changed)", secret, "hunter" + "3"),
                               ("the worker's command ([adapters]) of demo (changed)", "echo one", "echo TWO"),
                               ("[runner] of demo (changed)", "[trial]", '[runner]\ntype = "docker"\nimage = "a:3"\n\n[trial]'),
                               ("the [env] values of demo (changed)", f'PIN = "{secret}"\n', "")):
            with self.subTest(name, new=new[:9]):
                self.edit(old, new)
                with self.assertRaises(specmod.SpecError) as refused:
                    self.run_matrix()
                self.assertIn(name, str(refused.exception))
                self.assertNotIn(secret[:-1], str(refused.exception))
                self.trial.write_text(original)
        self.edit("timeout_seconds = 60", "timeout_seconds = 60\nrepetitions = 2")
        self.assertEqual((self.since().changed, self.since().unsure_lines()), ([], []))
        key.unlink()   # `git clean`: another key could not tell a changed value from the same one
        self.assertIn("is gone from .ajx-console", self.since().changed[0])
        for kwargs in ({"dry_run": True}, {}, {}):   # and no refused run makes it forget
            with self.assertRaisesRegex(specmod.SpecError, "is gone from .ajx-console"):
                self.run_matrix(**kwargs)
        self.trial.write_text(original)
        self.assertEqual(self.since().changed, [])   # the very same trial file needs no key
        self.run_matrix()

    def test_a_cell_that_comes_back_is_still_compared(self):
        one = self.trial.read_text()
        two = one + '\n[[cells]]\nid = "b"\nharness = "console-demo"\nenv = { FLAG = "yes" }\n'
        self.trial.write_text(two)
        self.run_matrix()
        self.trial.write_text(one)
        self.run_matrix()
        self.trial.write_text(two.replace('"yes"', '"no"'))
        self.assertEqual(self.since().changed, ["the [env] values of b (changed)"])

    def test_starting_files_count_whatever_their_name_and_age(self):
        (self.root / "fixture" / "__init__.py").touch()   # made in the very moment the run starts
        (self.root / "fixture" / "old.log").write_text("1\n")
        self.run_matrix()
        self.assertEqual((self.since().changed, self.since().unsure), ([], []))
        (self.root / "fixture" / "new.log").write_text("x")
        (self.root / "fixture" / "old.log").write_text("1\n2\n")
        self.assertEqual(self.since().changed, ["fixture/new.log (new)", "fixture/old.log (changed)"])

    def test_a_secret_file_has_no_plain_digest(self):
        pin = self.root / "fixture" / ".env"
        pin.write_text("PIN=1234\n")
        self.run_matrix()
        saved = (self.out / inputfiles.INPUTS_FILE).read_text()
        self.assertNotIn(hashlib.sha256(b"PIN=1234\n").hexdigest(), saved)
        self.assertEqual((self.since().changed, self.since().unsure), ([], []))
        pin.write_text("PIN=1235\n")
        self.assertEqual(self.since().changed, ["fixture/.env (changed)"])
        (self.root / ".ajx-console" / "settings.key").unlink()
        self.assertEqual(self.since().unsure, ["fixture/.env (its key is gone from .ajx-console)"])
        pin.write_text("PIN=1234\n")
        for _ in range(2):   # makes a new key, and does not forget that the old one was lost
            self.run_matrix()
            self.assertEqual((self.since().changed, self.since().unsure),
                             ([], ["fixture/.env (not compared when its key was lost)"]))
        self.run_matrix()
        pin.write_text("PIN=1235\n")
        self.assertEqual(self.since().changed, ["fixture/.env (changed)"])

    def test_a_folder_where_no_key_can_be_made(self):
        (self.root / "token.py").write_text("x = 1\n")
        (self.root / ".ajx-console").write_text("in the way")
        self.run_matrix()
        self.run_matrix()
        self.assertEqual((self.since().changed, self.since().unsure),
                         ([], ["token.py (its key is gone from .ajx-console)"]))

    def test_a_file_changed_before_the_first_check_does_not_block_the_folder(self):
        self.edit('[[setup]]\nrun = "true"', '[[setup]]\nrun = "(sleep 0.05; echo 1 > $AJX_TRIAL_DIR/state.db) >/dev/null 2>&1 & true"')
        (self.root / "state.db").write_text("0\n")
        with mock.patch.dict(os.environ, {"AJX_DEMO_PACE": "0.03"}):
            self.run_matrix()
        self.assertEqual((self.since().changed, self.since().unsure), ([], ["state.db (changed while the attempts ran)"]))
        (self.out / "runs" / "demo-r1" / "verify.json").unlink()   # stopped in a check: no verdict yet
        (self.root / "expected.csv").write_text("NEVER\n")
        self.assertEqual(self.since().changed, [])

    def test_a_command_that_was_cut_short_does_not_block_the_folder(self):
        """Ctrl-C or a kill during a command that writes: the attempts already paid for can be resumed."""
        self.run_matrix()
        verify = self.out / "runs" / "demo-r1"
        state = json.loads((verify / "state.json").read_text())
        self.assertLessEqual(state["stages"]["verify"]["started_at"], state["stages"]["verify"]["at"])
        (verify / "verify.json").unlink()   # cut short before any check gave a verdict
        for mark in ({"status": "interrupted", "started_at": inputfiles.now()}, {"status": "running"}):
            with self.subTest(mark["status"]):
                began = inputfiles.now()
                (self.root / "fixture" / "gen.txt").write_text(began)
                time.sleep(0.01)
                state["stages"]["prepare"] = {**mark, "at": began if mark["status"] == "running" else inputfiles.now()}
                (verify / "state.json").write_text(json.dumps(state))
                self.assertEqual(self.since().changed, [])

    def test_a_killed_attempt_does_not_excuse_a_change_after_an_earlier_verdict(self):
        self.edit("timeout_seconds = 60", "timeout_seconds = 60\nrepetitions = 2")
        self.run_matrix()
        path = self.out / "runs" / "demo-r2" / "state.json"
        state = json.loads(path.read_text())
        state["stages"]["verify"] = {"status": "running", "at": "2020-01-01T00:00:00.000Z"}
        path.write_text(json.dumps(state))
        (self.root / "expected.csv").write_text("NEVER\n")
        self.assertEqual(self.since().changed, ["expected.csv (changed)"])
        (self.out / ".lock").write_text(json.dumps({"pid": os.getppid(), "host": socket.gethostname()}))
        self.assertEqual(self.since().changed, [])   # a run is going now, and its check may write

    def test_the_cleanup_of_a_killed_setup_does_not_hide_a_change(self):
        self.edit("timeout_seconds = 60", "timeout_seconds = 60\nrepetitions = 2")
        self.run_matrix()
        run = self.out / "runs" / "demo-r2"
        state = json.loads((run / "state.json").read_text())
        state["stages"] = {"prepare": {"status": "running", "at": "2020-01-01T00:00:00.000Z"}}
        (run / "state.json").write_text(json.dumps({**state, "setup_started": True, "teardown": None}))
        (run / "verify.json").unlink()
        (self.root / "expected.csv").write_text("NEVER\n")
        self.assertEqual(self.since().changed, ["expected.csv (changed)"])
        done = self.cli("run", str(self.trial), "--runs", "demo-r2", "--stages", "teardown,render", "--no-synthesis")
        self.assertIn("demo-r2] stage teardown: done", done.stdout + done.stderr)
        self.assertEqual(self.since().changed, ["expected.csv (changed)"])

    def test_each_kill_excuses_what_its_own_command_wrote(self):
        self.edit("timeout_seconds = 60", "timeout_seconds = 60\nrepetitions = 2")
        (self.root / "count.txt").write_text("0\n")
        self.run_matrix()
        time.sleep(0.05)   # a file's time can lag by a tick or two, back into the teardown
        path = self.out / "runs" / "demo-r2" / "state.json"
        state = json.loads(path.read_text())
        time.sleep(0.05)   # the clock of the disk lags a tick: a file written now must not look as if the run wrote it
        for ago, changed in ((0, []), (60, ["count.txt (changed)"])):   # 5 s and twice the longest command
            at = datetime.fromtimestamp(time.time() - ago, timezone.utc).isoformat(timespec="milliseconds")
            for first in ({}, {"cut": [["2020-01-01T00:00:00.000Z", "2020-01-02T00:00:00.000Z"]]}):
                with self.subTest(ago=ago, first=first):
                    path.write_text(json.dumps({**state, **first, "stages": {**state["stages"], "verify": {"status": "running", "at": at}}}))
                    record = json.loads((self.out / inputfiles.INPUTS_FILE).read_text())
                    (self.out / inputfiles.INPUTS_FILE).write_text(json.dumps({**record, "ended_at": "2019-01-01T00:00:00.000Z"}))
                    (self.root / "count.txt").write_text(f"{ago}{first}\n")
                    self.assertEqual(self.since().changed, changed)

    def test_how_long_a_killed_command_is_excused(self):
        self.edit("timeout_seconds = 60", "timeout_seconds = 60\nrepetitions = 2")
        self.run_matrix()
        path = self.out / "runs" / "demo-r2" / "state.json"
        state = json.loads(path.read_text())
        at = [datetime.fromtimestamp(time.time() - ago, timezone.utc).isoformat(timespec="milliseconds") for ago in (30, 10, 0)]
        longer = [{"started_at": "2020-01-01T00:00:00.000Z", "stopped_at": "2020-01-01T00:00:20.000Z"}]   # of a run that ended
        later = [{"started_at": at[1], "stopped_at": at[2]}] * 2   # of the cleanup, which began after the cut was found
        path.write_text(json.dumps({**state, "cut": [[at[0], at[1]]], "stages": {
            **state["stages"], "verify": {"status": "running", "at": at[0]}}}))
        (self.root / "expected.csv").write_text("NEVER\n")
        record = json.loads((self.out / inputfiles.INPUTS_FILE).read_text())
        (self.out / inputfiles.INPUTS_FILE).write_text(json.dumps({**record, "ended_at": "2020-06-01T00:00:00.000Z"}))
        with mock.patch.object(inputfiles, "_changed_at", lambda info: time.time_ns() + 10**9):
            for name, results, changed in (("later", later, ["expected.csv (changed)"]), ("longer", longer, [])):
                with self.subTest(name):
                    (path.parent / "setup.json").write_text(json.dumps(results))
                    self.assertEqual(self.since().changed, changed)
        path.write_text(json.dumps({**state, "cut": 5, "stages": {**state["stages"], "verify": {"status": "running", "at": at[2]}}}))
        runner.Run(specmod.load(self.trial), specmod.load(self.trial)["cells"][0], 2, lambda *_: None)._detect_interrupted()
        self.assertEqual(len(json.loads(path.read_text())["cut"]), 1)

    def test_a_change_right_after_the_end_is_not_from_before_the_checks(self):
        self.run_matrix()
        verify = json.loads((self.out / "runs" / "demo-r1" / "verify.json").read_text())
        (self.root / "expected.csv").write_text("NEVER\n")   # the clock of a disk can lag by a tick
        early = inputfiles._ns(verify["window"]["start"]) - 2_000_000
        with mock.patch.object(inputfiles, "_changed_at", lambda info: early):
            self.assertEqual(self.since().changed, ["expected.csv (changed)"])

    def test_a_saved_output_that_is_written_again_does_not_block_the_folder(self):
        """Only what ajx printed is its own: the rest of the file is compared."""
        (self.root / "logs").mkdir()
        (self.root / "logs" / "kept.txt").write_text("a check can read this\n")
        (self.root / "NOTES.md").write_text("notes\n")
        run = f"{sys.executable} -I {AJX} run {self.trial} --no-synthesis"
        self.assertEqual(subprocess.run(f"{run} 2>&1 | tee {self.root}/logs/run.txt", shell=True, capture_output=True, timeout=120).returncode, 0)
        for line in (f"{run} > {self.root}/logs/run.txt", f"{run} >> {self.root}/NOTES.md 2>&1", f"{run} | tee -a {self.root}/NOTES.md"):
            subprocess.run(line, shell=True, capture_output=True, timeout=120)
            named = ["NOTES.md (ajx's output was added)"] if "NOTES" in line else []
            self.assertEqual((self.since().changed, self.since().unsure), ([], named), line)
        error = self.root / "logs" / "err.txt"
        subprocess.run(f"{sys.executable} -I {AJX} status {self.trial} 2> {error}", shell=True, capture_output=True, timeout=120)
        os.utime(error, (1, 1))
        self.assertEqual((error.read_text(), self.since().changed), ("", []))
        error.write_text("mine\n")
        self.assertEqual(self.since().changed, ["logs/err.txt (new)"])
        error.unlink()
        for name in ("logs/run.txt", "NOTES.md"):
            saved = (self.root / name).read_text()
            self.assertGreater(len(saved), 100)
            for words in (saved + "mine\n", "mine\n" + saved, saved[:-20] + "\u00e9" + saved[-19:]):
                (self.root / name).write_text(words)
                self.assertEqual(self.since().changed, [f"{name} (changed)"])
            (self.root / name).write_text(saved)
        (self.root / ".ajx-console" / "printed.log").unlink()   # `git clean`: nothing tells whose the words are
        self.assertEqual(self.since().changed, ["NOTES.md (changed)", "logs/run.txt (changed)"])
        (self.root / "NOTES.md").write_text("notes\n")
        (self.root / "logs" / "run.txt").unlink()
        self.assertEqual((self.since().changed, self.since().unsure), ([], ["logs/run.txt (gone)"]))

    def test_an_empty_file_of_a_person_stays_compared(self):
        """`| tee` makes an empty file too: only ajx's own lines in it, or its end, are excused."""
        empty = self.root / "errors.txt"
        empty.touch()
        (self.root / "cases").mkdir()
        (self.root / "cases" / ".gitkeep").touch()
        self.run_matrix()
        self.assertEqual((self.since().changed, self.since().unsure), ([], []))
        empty.write_text("bad row\n")
        (self.root / "cases" / "new.json").write_text("{}")
        self.assertEqual(self.since().changed, ["cases/new.json (new)", "errors.txt (changed)"])

    def test_an_output_saved_before_the_first_run_is_known(self):
        log = self.root / "logs" / "s.txt"
        log.parent.mkdir()
        for args in ("status", "validate"):
            subprocess.run(f"{sys.executable} -I {AJX} {args} {self.trial} > {log}", shell=True, check=True, timeout=120)
            os.utime(log, (1, 1))
            if args == "status":
                self.run_matrix(began=time.time())
        self.assertEqual((self.since().changed, self.since().unsure), ([], ["logs/s.txt (another output of ajx)"]))

    def test_status_of_an_emptied_output_folder_names_the_cleanup_that_is_owed(self):
        self.edit('[[teardown]]\nrun = "true"', '[[teardown]]\nrun = "false"')
        self.run_matrix()
        shutil.rmtree(self.out)
        self.out.mkdir()
        said = self.cli("status", str(self.out))
        self.assertEqual(said.returncode, 1, said.stderr)
        self.assertIn("its cleanup is not confirmed", said.stdout)

    def test_a_check_can_read_a_saved_output(self):
        """An output that was there before the attempts: another one is named, a person's words are a change."""
        self.run_matrix()
        base = self.root / "base.txt"
        subprocess.run(f"{sys.executable} -I {AJX} status {self.trial} > {base}", shell=True, check=True, timeout=120)
        saved = base.read_text()
        shutil.rmtree(self.out)
        os.utime(base, (1, 1))
        self.run_matrix(began=time.time())
        self.assertEqual((self.since().changed, self.since().unsure), ([], []))
        subprocess.run(f"{sys.executable} -I {AJX} validate {self.trial} > {base}", shell=True, check=True, timeout=120)
        self.assertEqual((self.since().changed, self.since().unsure), ([], ["base.txt (another output of ajx)"]))
        base.write_text(saved + "mine\n")
        self.assertEqual(self.since().changed, ["base.txt (changed)"])
        base.unlink()
        self.assertEqual((self.since().changed, self.since().unsure), ([], ["base.txt (gone)"]))

    def test_only_lines_that_ajx_printed_are_its_own(self):
        file = self.root / "log.txt"
        notes = printed.Printed(self.root)
        code = ("import sys; sys.path.insert(0, sys.argv[1]); from ajx import printed; printed.watch(); printed.keep(sys.argv[2])\n"
                "print('first line one'); sys.stdout.flush(); print('two', file=sys.stderr); print('}'); sys.stdout.flush()")
        for redirect in ("2>&1", "2>/dev/null"):
            subprocess.run(f"{sys.executable} -I -c {shlex.quote(code)} {AJX.parents[1] / 'lib'} {self.root} >> {file} {redirect}", shell=True, check=True)
        text = file.read_text()
        self.assertEqual(text, "first line one\ntwo\n}\nfirst line one\n}\n")
        for end, known in ((len(text), True), (len(text) - 1, True), (len(text) - 4, False), (0, False)):
            self.assertEqual(notes.only(file, 0, end), known, end)
        for words in ("mine\n", "\n", "}\n"):
            file.write_text(words)
            self.assertFalse(notes.only(file, 0, len(words)), words)

    def test_what_doctor_ran_does_not_block_the_folder(self):
        (self.root / "fixture" / "build.txt").write_text("0")
        self.edit('[[preflight]]\nrun = "true"', '[[preflight]]\nrun = "date +%s%N > $AJX_TRIAL_DIR/fixture/build.txt"')
        self.run_matrix()
        self.assertNotIn("Traceback", self.cli("doctor", str(self.trial)).stderr)
        self.assertEqual((self.since().changed, self.since().unsure),
                         ([], ["fixture/build.txt (changed while the attempts ran)"]))

    def test_ajx_writes_again_where_a_recorded_file_was(self):
        exported = self.root / "fixture" / "report.html"
        exported.write_text("old")
        self.run_matrix()
        inputfiles.note_own_files(specmod.load(self.trial, cleanup_only=True), [exported])
        exported.write_text("new")
        self.assertEqual((self.since().changed, self.since().unsure), ([], []))

    def test_a_big_file_does_not_switch_the_comparison_off(self):
        with mock.patch.object(inputfiles, "MAX_WHOLE", 20):
            (self.root / "big.bin").write_text("x" * 50)
            self.run_matrix()
            self.assertEqual((self.since().changed, self.since().unsure), ([], []))
            os.utime(self.root / "big.bin", (1, 1))
            self.assertEqual(self.since().unsure, ["big.bin (too big to compare whole; its time changed)"])
            (self.root / "big.bin").write_text("y" * 50)
            (self.root / "expected.csv").write_text("NEVER\n")
            self.assertEqual(self.since().changed, ["big.bin (changed)", "expected.csv (changed)"])

    def test_a_damaged_record_is_no_crash(self):
        self.run_matrix()
        path = self.out / inputfiles.INPUTS_FILE
        good = json.loads(path.read_text())
        for name in good:
            for bad in (None, 5, "x", [None, 5], {"trial": None}, {"trial": {"expected.csv": None}}, {"cells": 5}):
                path.write_text(json.dumps({**good, name: bad}))
                self.since()
        for text in ("", "[]", "{", '{"files": 5}'):
            path.write_text(text)
            self.assertEqual(self.since().changed, [])

    def test_what_an_older_ajx_did_not_record_stays_not_known(self):
        self.run_matrix()
        expected = self.root / "expected.csv"
        text = expected.read_text()
        (self.out / inputfiles.INPUTS_FILE).unlink()
        expected.write_text("corrected\n")   # after the attempts, before the first run of this ajx
        self.assertIn("an older ajx made the attempts", self.since().unknown)
        said = []
        for _ in range(2):
            runner.run_matrix(specmod.load(self.trial), stages=None, log=said.append, synthesize=False)
            self.assertIn("an older ajx made the attempts", self.since().unknown)
        self.assertEqual(len([line for line in said if "cannot tell whether a file, an [env]" in line]), 1)
        self.assertEqual((self.since().changed, self.since().unsure), ([], []))
        expected.write_text(text)   # as the attempts had it: ajx cannot know that, and does not call it changed
        for _ in range(2):
            self.assertEqual((self.since().changed, self.since().unsure),
                             ([], ["expected.csv (changed since ajx first recorded this folder)"]))
            with self.assertRaisesRegex(specmod.SpecError, "it is not known whether the attempts"):
                self.run_matrix()
        said = self.cli("report", str(self.trial), "--no-synthesis").stderr
        self.assertIn("It is not known whether these results", said)
        self.assertNotIn("CHANGED SINCE", said)
        for page in ("index.html", "matrix.md"):
            text = (self.out / page).read_text()
            self.assertIn("It is not known whether these results", text)
            self.assertNotIn("Changed since these runs", text)
        expected.write_text("corrected\n")
        self.run_matrix()

    def test_a_skill_in_the_persons_own_folder_is_named_when_it_changes(self):
        home = self.root.parent / "own-home"
        skill = home / ".kiro" / "skills" / "private-name" / "SKILL.md"
        skill.parent.mkdir(parents=True)
        skill.write_text("one\n")
        def marks(**cell):
            loaded = specmod.load(self.trial)
            return inputfiles._agent_folder_marks(loaded, {"id": "a", "harness": "kiro-cli", "config": "clean", **cell}, {})

        with mock.patch.dict(os.environ, {"HOME": str(home)}):
            self.edit("timeout_seconds = 60", "timeout_seconds = 60\nrepetitions = 2")
            with mock.patch.object(inputfiles, "_AGENT_FOLDERS", {"console-demo": inputfiles._AGENT_FOLDERS["kiro-cli"]}):
                self.run_matrix(only_runs=["demo-r1"])
                self.assertEqual(self.since().unsure, [])
                skill.write_text("two\n")
                self.assertEqual((self.since().changed, self.since().unsure), ([], ["your own ~/.kiro/skills (changed)"]))
                self.run_matrix()   # the second attempt has the other skill
                skill.write_text("one\n")
                self.assertEqual(self.since().unsure, ["your own ~/.kiro/skills (changed)"])
                states = [path.read_text() for path in self.out.glob("runs/*/state.json")]
                self.assertNotIn("private-name", "".join(states))
                self.assertEqual(len({str(json.loads(state)["agent_folders"]) for state in states}), 2)
            self.assertEqual({k: v == "none" for k, v in marks().items()},
                             {"~/.kiro/skills": False, "~/.kiro/agents": True, "~/.kiro/steering": True})
            self.assertEqual(marks(agent_configuration="x"), {})
            self.assertEqual(marks(runner={"type": "wrapper"}), marks())
            self.assertEqual(marks(runner={"type": "wrapper", "prefix": ["nice", "-n", "5"]}), marks())
            self.assertEqual(marks(runner={"type": "wrapper", "prefix": ["sh", "-c", 'cd "$HOME/x" && exec "$@"', "sh"]}), marks())
            for cell in ({"runner": {"type": "docker"}}, {"harness": "another"}, {"runner": {"type": "wrapper", "prefix": ["ssh", "host"]}},
                         {"runner": {"type": "wrapper", "prefix": ["sudo", "-u", "other"]}},
                         {"runner": {"type": "wrapper", "prefix": ["env", "KIRO_HOME=/x"]}},
                         {"runner": {"type": "wrapper", "prefix": ["env", "-u", "HOME"]}},
                         {"runner": {"type": "wrapper", "prefix": ["env", "-uHOME"]}},
                         {"runner": {"type": "wrapper", "prefix": ["env", "-SKIRO_HOME=/x"]}},
                         {"runner": {"type": "wrapper", "prefix": ["sh", "-c", 'HOME=/x exec "$@"', "sh"]}}):
                self.assertIsNone(marks(**cell))
            other = self.root.parent / "codex-home"
            (other / "skills" / "s").mkdir(parents=True)
            (other / "skills" / "s" / "SKILL.md").write_text("x")
            found = marks(harness="codex", config="user", env={"CODEX_HOME": str(other)})
            self.assertEqual([k for k, v in found.items() if v != "none"], ["~/.codex/skills"])
            with mock.patch.dict(os.environ, {"KIRO_HOME": str(self.root.parent / "elsewhere")}):
                self.assertEqual(marks()["~/.kiro/skills"], "none")
                self.edit("[trial]", '[auth.u]\ntype = "env"\nunset = ["KIRO_*"]\n\n[trial]')
                self.assertNotEqual(marks(auth="u")["~/.kiro/skills"], "none")
        with mock.patch.dict(os.environ, {"HOME": ""}):
            self.assertIsNone(marks())

    def test_a_folder_too_big_to_compare_is_said(self):
        with mock.patch.object(inputfiles, "MAX_FILES", 2):
            self.run_matrix()
            since = self.since()
            self.assertEqual(since.changed, [])
            self.assertIn("held more when these attempts were made", since.unknown)

    def test_status_and_report_say_that_the_verdict_is_older(self):
        self.run_matrix(stages=None)
        clean = self.cli("status", str(self.trial))
        self.assertNotIn("CHANGED", clean.stdout)
        (self.root / "expected.csv").write_text("NEVER\n")
        for args in (("status", self.trial), ("status", self.out), ("report", self.trial, "--no-synthesis")):
            result = self.cli(*map(str, args))
            self.assertIn("CHANGED SINCE THESE RUNS: expected.csv (changed)",
                          result.stderr if args[0] == "report" else result.stdout)
        for page in ("index.html", "matrix.md", "runs/demo-r1/report.html"):
            self.assertIn("Changed since these runs:", (self.out / page).read_text(), page)
        (self.root / "expected.csv").write_bytes((test_rerun_inputs.DEMO / "expected.csv").read_bytes())
        self.assertEqual(self.cli("report", str(self.trial), "--no-synthesis").returncode, 0)
        for page in ("index.html", "matrix.md", "runs/demo-r1/report.html"):
            self.assertNotIn("Changed since these runs:", (self.out / page).read_text(), page)
        self.assertNotIn("changed_since", json.dumps(json.loads((self.out / "runs/demo-r1/run.json").read_text())))


if __name__ == "__main__":
    unittest.main()
