"""A copied, cloned or renamed trial folder holds a state that names folders, a worker and resources by full
paths. They stay with the folder the attempt was made in. internal/runner/place_test.go has the same cases."""

import json
import os
import shutil
import signal
import socket
import subprocess
import sys
import tempfile
import time
import unittest
import unittest.mock
from pathlib import Path

HERE = Path(__file__).resolve().parent
sys.path.insert(0, str(HERE.parent / "lib"))

import _guard  # noqa: F401, E402  (no test starts a real agent program)
import _testenv  # noqa: F401, E402  (own HOME, TMPDIR and sign-in variables)
from ajx import console, runner, spec as specmod, util  # noqa: E402
from ajx.util import read_json, write_json  # noqa: E402

RUN = Path("ajx-reports/p/t/runs/s-r1")
FINISH = ["verify", "teardown", "archive"]
STAGES = ["prepare", "execute", *FINISH]


class PlaceTest(unittest.TestCase):
    def setUp(self):
        self.tmp = Path(tempfile.mkdtemp()).resolve()
        self.addCleanup(shutil.rmtree, self.tmp, ignore_errors=True)
        self.first, self.second = self.tmp / "first", self.tmp / "second"

    def trial(self, extra="", ws=None):
        self.first.mkdir()
        (self.first / "task-prompt.md").write_text("x\n")
        (self.first / "trial.toml").write_text(
            f'[trial]\nid = "t"\nproduct = "p"\nworkspace_root = "{ws or self.tmp / "ws"}"\ntimeout_seconds = 30\n'
            '[task]\nprompt_file = "task-prompt.md"\n'
            '[adapters.shtool]\nexecute = ["sh", "-c", "echo top > top.txt"]\n'
            '[[cells]]\nid = "s"\nharness = "shtool"\n'
            f'[[verify]]\nname = "top"\nrun = "pwd >> {self.tmp}/.checked; grep -q top top.txt"\n{extra}')

    def go(self, folder, stages=None, **kw):
        spec = specmod.load(folder / "trial.toml", cleanup_only=runner.cleanup_only(stages))
        runner.run_matrix(spec, stages=stages, log=lambda *_: None, synthesize=False, **kw)

    def outcome(self, folder):
        return read_json(folder / RUN / "verify.json")["outcome"]

    def refused(self, folder, words, stages=None):
        with self.assertRaisesRegex(specmod.SpecError, words):
            self.go(folder, stages)

    def test_a_copy_never_takes_what_belongs_to_the_first_folder(self):
        for name, stages, keep, finish in (("kept", STAGES, True, ["archive"]),
                                           ("executed", ["prepare", "execute"], False, FINISH),
                                           ("prepared", ["prepare"], False, ["execute", *FINISH])):
            for older in (False, True):  # older: a state of an ajx that did not record the place
                with self.subTest(name, older=older):
                    for folder in self.tmp.iterdir():
                        shutil.rmtree(folder) if folder.is_dir() else folder.unlink()
                    self.trial('[[setup]]\nrun = "echo x > ../../resource"\n[[teardown]]\nrun = "rm ../../resource"\n')
                    self.go(self.first, stages, keep_workspace=keep)
                    if older:
                        state = read_json(self.first / RUN / "state.json")
                        del state["place"]
                        write_json(self.first / RUN / "state.json", state)
                    shutil.copytree(self.first, self.second)
                    resource = (self.tmp / "resource").exists()
                    for asked in (None, ["verify"], ["archive"], ["teardown"]):
                        self.refused(self.second, str(self.first), asked)
                    self.assertTrue(any((self.tmp / "ws").iterdir()))
                    self.assertEqual((self.tmp / "resource").exists(), resource)
                    self.go(self.first, finish)
                    self.assertEqual(self.outcome(self.first), "succeeded")
                    self.assertTrue((self.first / RUN / "workspace" / "top.txt").exists())
                    self.assertFalse((self.tmp / "resource").exists())

    def test_owed_checks_after_a_copy_or_a_rename(self):
        # A check with a verdict is not asked again after the attempt ended. This one could not sign in at first.
        self.trial()
        path, sign_in = self.first / "trial.toml", self.tmp / "signed-in"
        text = path.read_text()
        path.write_text(text.replace("; grep -q top", f"; test -e {sign_in} || {{ echo ExpiredToken >&2; exit 254; }}; grep -q top", 1))
        self.assertNotEqual(path.read_text(), text)
        self.go(self.first, STAGES)
        sign_in.touch()
        renamed = self.tmp / "renamed"
        shutil.copytree(self.first, self.second)
        self.first.rename(renamed)
        shutil.copytree(self.second, self.first)   # a folder of the old name: nobody may look there
        (self.first / RUN / "workspace" / "top.txt").write_text("wrong\n")
        (self.tmp / ".checked").unlink(missing_ok=True)
        self.refused(self.second, "the first place of the files belongs to the folder it was copied from", ["verify", "render"])
        _testenv.put_back(lambda: self.go(renamed, ["verify", "render"]))
        self.assertEqual(self.outcome(renamed), "succeeded")
        self.assertEqual((self.tmp / ".checked").read_text().strip(),
                         json.loads((renamed / RUN / "state.json").read_text())["paths"]["workspace"])
        self.refused(self.second, "Use that folder", ["teardown"])
        self.go(renamed, ["teardown"])
        shutil.rmtree(self.second / RUN / "workspace")   # a clone whose ignore rules left it out
        (self.second / RUN / "verify.json").unlink()
        self.refused(self.second, "are not in this folder", ["verify"])

    def test_a_renamed_trial_finishes_its_own_attempt(self):
        self.trial()
        self.go(self.first, ["prepare", "execute"])
        self.first.rename(self.tmp / "renamed")
        self.go(self.tmp / "renamed", FINISH)
        self.assertEqual(self.outcome(self.tmp / "renamed"), "succeeded")
        # With the workspaces inside the trial folder the recorded path moved away, or leads into a copy.
        shutil.rmtree(self.tmp / "renamed")
        self.trial(ws=self.first / "ws")
        self.go(self.first, ["prepare", "execute"])
        self.first.rename(self.tmp / "renamed")
        self.refused(self.tmp / "renamed", "Move the folder back")
        shutil.copytree(self.tmp / "renamed", self.first)
        self.refused(self.tmp / "renamed", "There is a new folder at the old path")
        shutil.rmtree(self.first)
        (self.tmp / "renamed").rename(self.first)
        self.go(self.first, FINISH)
        self.assertEqual(self.outcome(self.first), "succeeded")

    def test_a_person_can_say_that_a_copy_took_the_place(self):
        self.trial()
        self.go(self.first, ["prepare", "execute"])
        shutil.copytree(self.first, self.second)
        self.first.rename(self.tmp / "backup")
        self.second.rename(self.first)
        self.refused(self.first, "in another folder that was at this path")
        shutil.rmtree(self.tmp / "backup")
        write_json(self.first / RUN / "state.json", {**read_json(self.first / RUN / "state.json"), "place": "here"})
        self.go(self.first, FINISH)
        self.assertEqual(self.outcome(self.first), "succeeded")

    def test_a_second_run_is_refused_after_the_output_folder_was_removed(self):
        out = self.tmp / "out"
        out.mkdir()
        first = runner.acquire_lock(out)
        shutil.rmtree(out)
        self.assertIn("removed", runner.lock_problem(out))   # doctor would call the folder free
        out.mkdir()
        fds = dict(runner._LOCK_FDS), dict(runner._BESIDE)   # another process has tables of its own
        runner._LOCK_FDS.clear()
        runner._BESIDE.clear()
        with self.assertRaisesRegex(runner.LockedError, "removed"):
            runner.acquire_lock(out)
        self.assertFalse((out / ".lock").exists())
        runner._LOCK_FDS.update(fds[0])
        runner._BESIDE.update(fds[1])
        runner.release_lock(first)
        runner.release_lock(runner.acquire_lock(out))
        self.assertFalse(runner._beside_path(out).exists())

    def test_a_second_run_is_refused_after_a_link_to_the_output_folder_was_changed(self):
        # The next start comes to another folder, whose .lock is free.
        def link(target, name):
            if name.is_dir() and not name.is_symlink():
                shutil.rmtree(name)
            name.unlink(missing_ok=True)
            name.symlink_to(target)

        for case in ("removed", "elsewhere", "real folder", "in a chain", "to itself", "a parent"):
            with self.subTest(case):
                shutil.rmtree(self.first, ignore_errors=True)
                self.trial()
                reports, middle = self.first / "ajx-reports", self.tmp / "middle"
                for name in ("real", "other"):
                    (self.tmp / name).mkdir(exist_ok=True)
                link("real", middle)
                link("../middle", reports)
                trial = self.first / "trial.toml"
                if case == "a parent":   # of the folder that the link leads to
                    trial.write_text(trial.read_text().replace('id = "t"', 'id = "t"\noutput_dir = "link/../p/t"'))
                    (self.tmp / "real/deep").mkdir(exist_ok=True)
                    link("../real/deep", self.first / "link")
                spec = specmod.load(trial)
                was = Path(spec["trial"]["output_dir"])
                self.assertEqual(was, self.tmp / "real/p/t")
                was.mkdir(parents=True, exist_ok=True)
                first = runner.acquire_lock(was, spec["_output_name"])
                fds = dict(runner._LOCK_FDS), dict(runner._BESIDE)   # another process has tables of its own
                runner._LOCK_FDS.clear()
                runner._BESIDE.clear()
                try:
                    if case == "a parent":
                        (self.first / "link").unlink()
                    elif case == "in a chain":
                        link("other", middle)
                    elif case in ("elsewhere", "to itself"):
                        link("../other" if case == "elsewhere" else "ajx-reports", reports)
                    else:
                        reports.unlink()
                        if case == "real folder":
                            (reports / "p/t").mkdir(parents=True)
                    now = specmod.load(trial, cleanup_only=True)["trial"]["output_dir"]
                    self.assertNotEqual(now, str(was))
                    self.assertEqual(runner.live_record(now, spec["_output_name"])["output"], str(was))
                    self.assertIn("link", runner.lock_problem(now, spec["_output_name"]))
                    with unittest.mock.patch.object(console, "_is_ajx", lambda *_: True):
                        self.assertEqual(console.output_dir(str(trial)), was)
                        self.assertEqual(console.active_job(str(trial), [], was)["pid"], os.getpid())
                    with self.assertRaisesRegex(runner.LockedError, f"in {was}: a link"):
                        self.go(self.first)
                    if case == "removed":
                        self.assertFalse(reports.exists())   # it would stand in the way of the link that a person puts back
                    said = subprocess.run([sys.executable, "-I", str(HERE.parent / "bin" / "ajx"), "status", str(trial)],
                                          capture_output=True, text=True, timeout=60)
                    self.assertIn(f"in {was}: a link", said.stdout, said.stderr)
                finally:
                    runner._LOCK_FDS.update(fds[0])
                    runner._BESIDE.update(fds[1])
                    runner.release_lock(first)
                for name in runner._output_names(now, spec["_output_name"]):
                    self.assertFalse(runner._beside_path(name).exists(), name)
                if case != "to itself":
                    self.go(self.first, STAGES)
                    self.assertFalse((self.tmp / "ws").exists() and any((self.tmp / "ws").iterdir()))

    def test_a_stale_lock_behind_a_changed_link_does_not_hide_the_run(self):
        # The folder that the link leads to now holds the lock of a run that was killed, and another program has its
        # number. That record names nobody: the run to name is the one that goes on in the first folder.
        self.trial()
        trial, reports = self.first / "trial.toml", self.first / "ajx-reports"
        for name in ("real", "other"):
            (self.tmp / name / "p/t").mkdir(parents=True)
        reports.symlink_to("../real")
        stranger = subprocess.Popen(["sleep", "60"])
        self.addCleanup(stranger.wait)
        self.addCleanup(stranger.kill)
        other = self.tmp / "other/p/t"
        (other / ".lock").write_text(json.dumps({"pid": stranger.pid, "started": "another start", "at": runner.now(),
                                                 "host": socket.gethostname(), "owner_token": "x"}))
        spec = specmod.load(trial)
        was = self.tmp / "real/p/t"
        lock = runner.acquire_lock(was, spec["_output_name"])
        try:
            reports.unlink()
            reports.symlink_to("../other")
            live = runner.live_record(other, spec["_output_name"])
            self.assertEqual((live["pid"], live["output"]), (os.getpid(), str(was)))
            self.assertIn(f"in {was}: a link", runner.lock_problem(other, spec["_output_name"]))
            with unittest.mock.patch.object(console, "_is_ajx", lambda *_: True):
                self.assertEqual(console.output_dir(str(trial)), was)
                self.assertEqual(console.active_job(str(trial), [], was)["pid"], os.getpid())
            with self.assertRaisesRegex(runner.LockedError, f"in {was}: a link"):
                self.go(self.first)
        finally:
            runner.release_lock(lock)
        self.go(self.first, STAGES)   # the number of another program holds nobody up

    def test_the_lock_needs_no_current_folder(self):
        gone = self.tmp / "gone"
        gone.mkdir()
        self.addCleanup(os.chdir, os.getcwd())
        os.chdir(gone)
        gone.rmdir()
        self.assertEqual(runner.lock_problem(self.tmp / "out", specmod.output_name("/t", self.tmp / "out")), "")

    def test_without_a_trials_name_only_the_folder_counts(self):
        """`ajx status <folder>` has no second name to ask by. All that have none must not share one lock (Go did)."""
        one, two, beside = self.tmp / "one", self.tmp / "two", self.tmp / "beside"
        beside.mkdir()
        for name in (None, ""):
            with self.subTest(name=name), unittest.mock.patch.object(runner, "_BESIDE_DIR", str(beside)):
                for folder in (one, two):
                    folder.mkdir(exist_ok=True)
                lock = runner.acquire_lock(one, name)
                try:
                    self.assertIsNone(runner.lock_record(two, named=name))
                    self.assertEqual(runner.lock_problem(two, name), "")
                    runner.release_lock(runner.acquire_lock(two, name))
                    shutil.rmtree(one)
                    self.assertEqual(runner.live_record(one, name)["pid"], os.getpid())
                    self.assertIn("removed or replaced", runner.lock_problem(one, name))
                finally:
                    runner.release_lock(lock)

    def test_a_second_run_of_a_trial_is_told_or_refused(self):
        """A run is found by its trial file alone, whatever output folder it works in. A start in another folder is told of it,
        and is refused only when the reports of that run went. A copy of the trial, and an ended run, say nothing."""
        trial, one, two, beside = self.tmp / "a trial.toml", self.tmp / "one", self.tmp / "two", self.tmp / "beside"
        for folder in (one, two, beside):
            folder.mkdir()
        for path in (trial, self.tmp / "a trial-2.toml"):   # the second name is taken
            path.touch()
        with unittest.mock.patch.object(runner, "_BESIDE_DIR", str(beside)):
            lock = runner.acquire_lock(one, specmod.output_name(trial, one))
            try:
                self.assertEqual(runner.trial_runs(two, specmod.output_name(trial, two)), [])   # a process is not told of itself
                (path,) = beside.glob(Path(runner._trial_path(specmod.output_name(trial, one))[0]).name + "*")
                other = {**read_json(path, {}), "pid": os.getppid(), "started": "then"}   # as if another process held it
                for file in (path, one / ".lock"):
                    file.write_text(json.dumps(other))
                for name, out, named in (("the same folder", one, specmod.output_name(trial, one)), ("no trial", two, None),
                                         ("a copy", two, specmod.output_name(self.tmp / "copy" / "a trial.toml", two))):
                    with self.subTest(name):
                        self.assertEqual(runner.second_run(out, named), [])
                named = specmod.output_name(trial, two)
                (note,) = runner.second_run(two, named)
                self.assertRegex(note, rf"^NOTE another ajx \(pid {os.getppid()}\) is at work on this trial since .*, in {one}\. This is a second run beside it$")
                with unittest.mock.patch.object(console, "same_process", lambda *_: True), \
                        unittest.mock.patch.object(console, "_is_ajx", lambda *_: True):
                    self.assertEqual(console._lock(two, named)["pid"], os.getppid())
                    console._beside_job(str(trial), {"pid": os.getppid()})
                    with self.assertRaisesRegex(console.Conflict, "^Not restarted, and the run goes on: another ajx .* Stop it with"):
                        console._beside_job(str(trial), {"pid": 1})
                shutil.rmtree(one)
                with self.assertRaises(runner.LockedError) as refused:
                    runner.second_run(two, named)
                self.assertIn(f"Stop it with `kill {os.getppid()}`, or wait.", str(refused.exception))
                self.assertIn(f"`cp '{trial}' '{self.tmp / 'a trial-3.toml'}'`", str(refused.exception))
            finally:
                for _, fd in runner._BESIDE.pop(str(lock)):   # killed: the files stay, and nobody holds them
                    os.close(fd)
                runner.release_lock(lock)
            self.assertEqual(runner.second_run(two, named), [])
        with unittest.mock.patch.object(runner, "_BESIDE_DIR", str(self.tmp / "not there")):   # or one that cannot be written
            runner.release_lock(runner.acquire_lock(two, named))

    def test_two_trial_files_in_one_folder_keep_their_own_runs(self):
        # `cp trial.toml trial-2.toml`: both files have one journal. Neither page takes the other's run for its own.
        self.trial()
        first, second, job = self.first / "trial.toml", self.first / "trial-2.toml", {"trial_file": "trial-2.toml"}
        self.assertTrue(console._own_job(first, job), "trial-2.toml is not there: it was renamed to this one")
        self.assertFalse(console._own_job(first, {**job, "beside": ["trial.toml"]}), "this file was there beside it")
        second.touch()
        self.assertEqual([console._own_job(first, job), console._own_job(second, job), console._own_job(first, {})], [False, True, True])

    def test_a_link_that_two_trials_share_holds_nobody_up(self):
        # When the link is changed, the second trial comes to a folder of its own. It is not held up, and never shown
        # the run of the first one, which its page could stop.
        for name in ("one", "two"):
            (self.tmp / name).mkdir()
        link = self.tmp / "current"
        link.symlink_to("one")
        self.trial()
        path = self.first / "trial.toml"
        path.write_text(path.read_text().replace('id = "t"', f'id = "t"\noutput_dir = "{link}"'))
        shutil.copytree(self.first, self.second)
        spec = specmod.load(path)
        lock = runner.acquire_lock(spec["trial"]["output_dir"], spec["_output_name"])
        self.addCleanup(runner.release_lock, lock)
        link.unlink()
        link.symlink_to("two")
        spec = specmod.load(self.second / "trial.toml")
        with unittest.mock.patch.object(console, "_is_ajx", lambda *_: True):
            self.assertIsNone(console.active_job(str(self.second / "trial.toml"), [], spec["trial"]["output_dir"]))
            self.assertEqual(console.active_job(str(path), [], spec["trial"]["output_dir"])["pid"], os.getpid())
        self.go(self.second, STAGES)

    def test_a_link_that_a_copy_shares_holds_nobody_up(self):
        # `cp -r first second`: both lead by the same middle link. When that one is changed, the copy comes to a folder
        # of its own. It is not held up, and never shown the run of the first folder, which its page could stop.
        for name in ("one", "two"):
            (self.tmp / name).mkdir()
        (self.tmp / "middle").symlink_to("one")
        self.trial()
        (self.first / "ajx-reports").symlink_to("../middle")
        shutil.copytree(self.first, self.second, symlinks=True)
        spec = specmod.load(self.first / "trial.toml")
        Path(spec["trial"]["output_dir"]).mkdir(parents=True)
        lock = runner.acquire_lock(spec["trial"]["output_dir"], spec["_output_name"])
        self.addCleanup(runner.release_lock, lock)
        (self.tmp / "middle").unlink()
        (self.tmp / "middle").symlink_to("two")
        spec = specmod.load(self.second / "trial.toml")
        self.assertIsNone(runner.live_record(spec["trial"]["output_dir"], spec["_output_name"]))
        with unittest.mock.patch.object(console, "_is_ajx", lambda *_: True):
            self.assertIsNone(console.active_job(str(self.second / "trial.toml"), [], spec["trial"]["output_dir"]))
        self.go(self.second, STAGES)

    def test_the_second_lock_is_believed_only_while_it_is_held(self):
        # What lies under its name in /tmp may be anybody's: a pipe must not hang status, a stale file names no run.
        out = self.tmp / "out"
        out.mkdir()
        path = runner._beside_path(out)
        self.addCleanup(path.unlink, missing_ok=True)
        path.write_text(json.dumps({"pid": 1, "host": socket.gethostname()}))
        self.assertEqual((runner.lock_problem(out), runner.live_record(out)), ("", None))
        path.unlink()
        os.mkfifo(path)
        self.assertEqual((runner.lock_problem(out), runner.live_record(out)), ("", None))
        runner.release_lock(runner.acquire_lock(out))

    def test_a_run_is_named_when_its_folder_was_replaced_by_a_copy(self):
        self.first.mkdir()
        lock = runner.acquire_lock(self.first)
        self.addCleanup(runner.release_lock, lock)
        shutil.copytree(self.first, self.second)
        self.assertIsNone(runner.live_record(self.second))
        shutil.rmtree(self.first)
        self.second.rename(self.first)
        self.assertEqual(runner.live_record(self.first)["pid"], os.getpid())
        self.assertIn("still running", runner.lock_problem(self.first))

    def test_another_folders_command_is_never_recorded_as_finished(self):
        self.trial()
        trial = str(self.first / "trial.toml")
        for ino, ended in ((console.file_id(console.state_dir(trial))[1], True), ("1", False)):
            entry = {"n": 1, "kind": "job_started", "job": "run", "pid": 2 ** 22 + 12345, "host": "x", "journal_ino": ino}
            self.assertEqual(console.reconcile(trial, [entry]), ended)

    def test_a_link_that_leads_to_itself_is_no_crash(self):
        loop = self.tmp / "loop"
        loop.symlink_to(loop)   # before Python 3.13, Path.resolve() raises on it
        self.assertIsNone(runner.live_record(loop))
        self.assertEqual(runner.lock_problem(loop), "")
        self.assertFalse(runner.made_elsewhere(loop, {"place": {"run_dir": str(loop)}}))

    def test_the_lock_in_a_copy_holds_nobody_up(self):
        self.first.mkdir()
        first = runner.acquire_lock(self.first)
        self.addCleanup(runner.release_lock, first)
        shutil.copytree(self.first, self.second)
        self.assertEqual(runner.lock_problem(self.second), "")
        self.assertIsNone(console._lock(self.second))   # its Stop would end the first folder's run
        self.assertIsNone(console._foreign_lock(self.second))
        self.assertIsNone(console.active_job(self.second / "trial.toml", [], self.second))
        runner.release_lock(runner.acquire_lock(self.second))

    def test_a_worker_is_ended_after_its_records_were_removed(self):
        # `git clean -fdx` or a rename during a run. ajx must neither forget its worker nor call it confirmed gone.
        for limit in (False, True):
            with self.subTest(limit=limit):
                shutil.rmtree(self.first, ignore_errors=True)
                for name in ("pid", "gone"):
                    shutil.rmtree(self.tmp / name, ignore_errors=True)
                    (self.tmp / name).unlink(missing_ok=True)
                self.trial()
                path = self.first / "trial.toml"
                path.write_text(path.read_text().replace("echo top > top.txt", f"echo $$ > {self.tmp}/pid; sleep 50")
                                .replace("timeout_seconds = 30", f"timeout_seconds = {3 if limit else 30}"))
                run = subprocess.Popen([sys.executable, "-I", str(HERE.parent / "bin" / "ajx"), "run", str(path), "--stages",
                                        ",".join(STAGES)], stdout=subprocess.PIPE, stderr=subprocess.STDOUT, text=True)
                self.addCleanup(run.kill)
                end = time.monotonic() + 30
                while not (self.tmp / "pid").exists() or not (self.tmp / "pid").read_text().strip():
                    self.assertLess(time.monotonic(), end)
                    time.sleep(0.02)
                (self.first / "ajx-reports").rename(self.tmp / "gone")
                self.assertIsNotNone(runner.live_record(self.first / "ajx-reports" / "p" / "t"))
                if not limit:
                    run.send_signal(signal.SIGINT)
                said = run.communicate(timeout=60)[0]
                self.assertFalse(runner._pid_alive(int((self.tmp / "pid").read_text())), said)
                state = read_json(self.first / RUN / "state.json")
                self.assertIn(state["worker_cleanup"]["status"], ("stopped", util.UNPROVEN), said)

    def test_the_console_of_a_copy_leaves_the_first_folders_worker_alone(self):
        record = {"version": 1, "pid": 0, "host": "x", "token": "", "socket": "", "stopped": False}
        asked = []
        with unittest.mock.patch.object(console.worker_owner, "stop_recorded", lambda path: asked.append(str(path))):
            self.trial()
            self.go(self.first, ["prepare", "execute"])
            console.worker_owner.forget_left(read_json(self.first / RUN / "execute.process.json")["token"])
            write_json(self.first / RUN / "execute.process.json", record)
            shutil.copytree(self.first, self.second)
            console._release_abandoned(self.second / "ajx-reports" / "p" / "t")
            self.assertEqual(asked, [])
            console._release_abandoned(self.first / "ajx-reports" / "p" / "t")
            self.assertEqual(asked, [str(self.first / RUN / "execute.process.json")])
        entry = {"job": "run", "pid": 1, "host": "x", "journal_ino": util.file_id(console.state_dir(self.first / "trial.toml"))[1]}
        with unittest.mock.patch.multiple(console, _alive=lambda _: True, _is_ajx=lambda *_: True):
            entry["host"] = console.socket.gethostname()
            self.assertTrue(console._job_alive(entry) and console._own_job(self.first / "trial.toml", entry))
            self.assertFalse(console._own_job(self.second / "trial.toml", entry))


if __name__ == "__main__":
    unittest.main()
