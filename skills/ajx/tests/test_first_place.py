"""No command of a trial runs in the reports: what is owed waits until the person has put the files back at their first
place. (Go: internal/runner/firstplace_test.go; both CLIs side by side: internal/parity/saved_folder_parity_test.go.)"""

import os
import shutil
import subprocess
import sys
import tempfile
import unittest
from pathlib import Path
from unittest import mock

HERE = Path(__file__).resolve().parent
sys.path.insert(0, str(HERE.parent / "lib"))

import _testenv  # noqa: E402
from ajx import first_place, runner, spec as specmod  # noqa: E402

TRIAL = """[trial]
id = "t"
product = "p"
workspace_root = "{root}/w s"
[task]
prompt_file = "task-prompt.md"
[[setup]]
run = "echo a > ids.txt; mkdir d; echo b > d/b"
[[teardown]]
run = "test -e {root}/online && pwd >> {root}/ran && rm ids.txt && echo dump > dump.sql"
[adapters.sh1]
version = ["true"]
execute = ["true"]
[[cells]]
id = "a"
harness = "sh1"
"""


class FirstPlaceTests(unittest.TestCase):
    def setUp(self):
        tmp = tempfile.TemporaryDirectory()
        self.addCleanup(tmp.cleanup)
        self.root = Path(tmp.name).resolve()
        folder = self.root / "it's a trial"   # the printed command must quote it
        folder.mkdir()
        (folder / "task-prompt.md").write_text("x\n")
        (folder / "trial.toml").write_text(TRIAL.format(root=self.root))
        self.spec = specmod.load(str(folder / "trial.toml"))
        run = self.go(["prepare", "execute", "teardown", "archive"])
        self.home, self.saved = Path(run.state["paths"]["workspace"]), run.run_dir / "workspace"
        self.assertEqual(run.state["archived"]["workspace"], str(self.saved))
        (self.root / "online").touch()

    def go(self, stages):
        run = runner.Run(self.spec, self.spec["cells"][0], 1, lambda line: None)
        run.go(stages)
        return run

    def test_the_folder_is_the_persons_and_the_next_command_finds_what_the_last_one_left(self):
        run = _testenv.put_back(lambda: self.go(["teardown"]))
        for stages in (None, ["archive"], ["teardown"]):
            if stages:
                run = self.go(stages)
            self.assertEqual(run.state["archived"]["workspace"], str(self.saved))
            self.assertTrue((self.home / "dump.sql").exists() and (self.saved / "ids.txt").exists())
            self.assertFalse((self.saved / "dump.sql").exists())
        self.assertEqual((self.root / "ran").read_text().split("\n")[:-1], [str(self.home)] * 2)
        (self.home / "dump.sql").unlink()   # a cleaner of temporary folders
        with self.assertRaisesRegex(specmod.SpecError, "its cleanup was not run.*\n  mv .*old-1.* && mkdir -m 700 "):
            self.go(["teardown"])

    def test_a_stop_while_ajx_compares_leaves_the_note_of_the_last_command(self):
        (self.root / "online").unlink()
        self.spec["cells"][0]["id"] = "b"
        self.spec["setup"] = [{"run": "echo old > .env; echo .env > .gitignore", "timeout": 60}]
        first = self.go(["prepare", "execute"])
        home = Path(first.state["paths"]["workspace"])
        (home / ".env").write_text("mended\n")
        with mock.patch.object(runner.leftout, "look", side_effect=KeyboardInterrupt), self.assertRaises(KeyboardInterrupt):
            self.go(["normalize"])
        run = self.go(["normalize"])
        self.assertEqual(run.state["workspace_changed"], [".env"])

    def test_with_the_saved_files_gone_the_folder_serves_only_the_cleanup(self):
        shutil.rmtree(self.saved)
        self.spec["verify"] = [{"name": "nothing is left", "type": "shell", "run": "test $(ls | wc -l) = 0", "timeout": 60}]
        run = runner.Run(self.spec, self.spec["cells"][0], 1, lambda line: None)
        run.first_place = str(self.home)
        with first_place.for_checks(run):
            self.assertEqual(str(run.ctx()["workspace"]), str(self.saved))
        self.assertEqual(str(run.ctx()["workspace"]), str(self.home))

    def test_nothing_runs_in_a_folder_that_another_user_made(self):
        run = runner.Run(self.spec, self.spec["cells"][0], 1, lambda line: None)
        shutil.copytree(self.saved, self.home)
        run.state["paths"].pop("workspace_parent", None)   # that one lets nobody in
        stat, reports = os.stat, mock.Mock(st_uid=os.geteuid() + 1)
        with mock.patch.object(first_place.os, "geteuid", return_value=os.geteuid() + 1):
            self.assertEqual(first_place.must_put_back(run, ["teardown"]), "")   # with sudo: the reports have the same owner
        with mock.patch.object(first_place.os, "geteuid", return_value=os.geteuid() + 1), \
                mock.patch.object(first_place.os, "stat", side_effect=lambda path, **kw: reports if path == run.run_dir else stat(path, **kw)):
            why = first_place.must_put_back(run, ["teardown"])
            self.assertIn("belongs to another user of this machine, or a container gave it away, so ajx runs nothing there", why)
            self.assertIn("--cleaned-by-hand", why)
            self.assertNotIn("mkdir", why)
            with mock.patch.object(first_place.os, "geteuid", return_value=0), mock.patch.dict(os.environ, {"SUDO_UID": str(os.getuid())}):
                self.assertEqual(first_place.must_put_back(run, ["teardown"]), "")   # with sudo, and the reports are root's
            with mock.patch.object(first_place.os, "geteuid", return_value=0), mock.patch.dict(os.environ, {"SUDO_UID": "77777"}):
                self.assertIn("`sudo chown 77777 ", first_place.must_put_back(run, ["teardown"]))
            for known in ("workspace_left", "first_place"):   # a container gave away the original, or the folder of the last try
                run.state[known] = first_place._mark(self.home)
                self.assertEqual(first_place.must_put_back(run, ["teardown"]), "")
                del run.state[known]
        self.assertEqual(first_place.must_put_back(run, ["teardown"]), "")

    def test_a_confirmed_cleanup_needs_no_folder(self):
        _testenv.put_back(lambda: self.go(["teardown"]))
        shutil.rmtree(self.home)
        self.go(["teardown"])
        self.assertEqual((self.root / "ran").read_text().count("\n"), 1)

    def test_a_confirmed_cleanup_does_not_speak_for_a_later_preflight(self):
        _testenv.put_back(lambda: self.go(["teardown"]))
        run = self.go(["archive"])
        self.assertTrue(first_place.confirmed(run))
        run.state["teardown"]["of_earlier"] = True   # as prepare marks it when it makes the attempt again
        self.assertFalse(first_place.confirmed(run))

    def test_by_hand_needs_no_folder_and_stays_confirmed(self):
        run = runner.Run(self.spec, self.spec["cells"][0], 1, lambda line: None)
        (run.run_dir / "teardown.json").write_text("[]")   # cut before its first command ended
        run.cleaned_by_hand = True
        run.go(["teardown"])
        self.assertEqual(self.go(["teardown"]).state["teardown"]["status"], "ok")
        self.assertFalse((self.root / "ran").exists() or self.home.exists())
        self.spec["teardown"].append({**self.spec["teardown"][0], "run": "true"})   # one that this attempt never ran
        with self.assertRaisesRegex(specmod.SpecError, "its cleanup was not run"):
            self.go(["teardown"])

    def test_a_folder_that_is_not_whole_is_not_used(self):
        def cut():
            shutil.copytree(self.saved, self.home)
            os.truncate(self.home / "ids.txt", 1)

        for spoil in (lambda: self.home.mkdir(parents=True), cut, lambda: self.home.symlink_to(self.saved), lambda: self.home.write_text("")):
            spoil()
            with self.assertRaises(specmod.SpecError):
                self.go(["teardown"])
            self.assertFalse((self.root / "ran").exists())
            shutil.rmtree(self.home) if self.home.is_dir() and not self.home.is_symlink() else self.home.unlink()

    @unittest.skipIf(os.geteuid() == 0, "root reads everything")
    def test_a_file_that_the_person_cannot_read_needs_sudo(self):
        self.assertNotIn("sudo", first_place.back_command(str(self.saved), str(self.home)))
        for path, mode in ((self.saved / "ids.txt", 0o600), (self.saved / "d", 0o700)):
            path.chmod(0)
            self.assertIn(" && sudo find ", first_place.back_command(str(self.saved), str(self.home)))
            path.chmod(mode)

    def test_the_new_folder_is_closed_all_the_time_and_never_somebody_elses(self):
        top, cp = self.root / "x", shutil.which("cp")
        (top / "spies").mkdir(parents=True)
        self.root.chmod(0o755)
        spy = top / "spies/cp"
        spy.write_text(f"#!/bin/sh\nfor to; do :; done\nls -ld \"$to\" > '{top}/during'\nexec {cp} \"$@\"\n")
        spy.chmod(0o700)
        nothing = lambda root: None   # noqa: E731
        for name, mode, inside, before, after, stops in (   # before the line is made, and between that and its use
                ("a profile", 0o700, False, nothing, nothing, False),
                ("an older ajx", 0o755, False, nothing, nothing, False),
                ("a closed parent", 0o755, True, nothing, nothing, False),
                ("the parent is there", 0o700, True, lambda root: (root / "p").mkdir(0o700), nothing, False),
                ("no root", 0o700, True, lambda root: root.rmdir(), nothing, False),
                ("a parent in between", 0o700, True, nothing, lambda root: (root / "p").mkdir(), True),
                ("a parent of others", 0o700, True, lambda root: (root / "p").symlink_to(top), nothing, True),
                ("the place in between", 0o700, False, nothing, lambda root: (root / "w s").mkdir(), True),
                ("a root in between", 0o700, False, lambda root: root.rmdir(), lambda root: root.mkdir(), True)):
            with self.subTest(name):
                root, saved = top / name / "root", top / name / "it's saved"
                parent = root / "p" if inside else root
                home = parent / "w s"
                root.mkdir(parents=True)
                (saved / "open").mkdir(parents=True)
                (saved / "open/.env").write_text("x")
                for path, bits in ((root, 0o755), (saved / "open/.env", 0o664), (saved / "open", 0o775), (saved, mode)):
                    path.chmod(bits)
                before(root)
                line = first_place.back_command(str(saved), str(home), str(parent) if inside else "")
                after(root)
                (top / "during").unlink(missing_ok=True)
                done = subprocess.run(["/bin/sh", "-c", "umask 0; " + line], capture_output=True, text=True,
                                      env={**os.environ, "PATH": f"{top}/spies:{os.environ['PATH']}"})
                if stops:
                    self.assertTrue(done.returncode and not (home / "open").exists() and not (top / "during").exists(), line)
                    continue
                self.assertEqual(done.returncode, 0, line + done.stderr)
                self.assertTrue((top / "during").read_text().startswith("drwx------"), line)
                want = mode if inside else 0o700   # a folder above that is closed now can be opened later
                for path, bits in ((home, want), (saved, mode), (home / "open", 0o775),
                                   (home / "open/.env", 0o664), (parent, 0o700 if inside else 0o755)):
                    self.assertEqual(oct(path.stat().st_mode & 0o777), oct(bits), f"{path}: {line}")


if __name__ == "__main__":
    unittest.main()
