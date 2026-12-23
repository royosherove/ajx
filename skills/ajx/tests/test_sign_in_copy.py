"""A copy of the person's sign-in never outlives the run that made it.

The copy (auth `codex-chatgpt`) lies in a folder under trial.workspace_root. It stayed there when the
reader of ajx's output went away (`ajx run | head`, `| tee` and one Ctrl-C), on a full disk, after an
error of ajx's own, and with --keep-workspace. The sign-in and the agent here are made up."""

import json
import os
import shutil
import signal
import subprocess
import sys
import tempfile
import time
import unittest
from datetime import datetime, timedelta, timezone
from pathlib import Path
from unittest import mock

sys.path.insert(0, str(Path(__file__).resolve().parent))
import _guard  # noqa: E402,F401

from ajx import reporter, runner, spec as specmod, util  # noqa: E402

AJX = Path(__file__).resolve().parents[1] / "bin" / "ajx"
AGENT = r'''#!/bin/sh
[ "$1" = --version ] && { echo "codex-cli 0.0.0 (fake)"; exit 0; }
[ "$1" = login ] && { echo "Logged in (fake)"; exit 0; }
cat > /dev/null
echo '{"type":"thread.started","thread_id":"th-1"}'
[ -e "$CODEX_HOME/auth.json" ] && touch "$HERE/had-sign-in"
[ "$SLOW" = execute ] && { touch "$HERE/started"; exec sleep 300; }
# an answer that serves as a journey and as an empty register: a reporter without one is an error of the run
cat <<'ANSWER'
{"type":"item.completed","item":{"id":"i-1","type":"agent_message","text":"{\"asks\": [], \"journey_errata\": [], \"strengths\": [], \"gates\": [], \"no_obstacles_observed\": true}"}}
ANSWER
echo '{"type":"turn.completed","usage":{"input_tokens":1,"cached_input_tokens":0,"output_tokens":1}}'
'''


@unittest.skipUnless(hasattr(signal, "SIGHUP"), "needs POSIX signals")
class SignInCopyTest(unittest.TestCase):
    def make(self, slow=""):
        holder = tempfile.TemporaryDirectory()
        self.addCleanup(holder.cleanup)
        root = Path(os.path.realpath(holder.name))
        (root / "ws").mkdir()  # the copies of report calls lie there too: the same disk as the original
        (root / "login").mkdir()
        (root / "login" / "auth.json").write_text('{"made-up": "no sign-in"}')
        (root / "bin").mkdir()
        (root / "bin" / "codex").write_text(AGENT)
        (root / "bin" / "codex").chmod(0o755)
        (root / "task-prompt.md").write_text("x\n")
        nap = f"touch {root}/started; sleep 300"
        (root / "trial.toml").write_text(f'''[trial]
id = "t"
product = "p"
workspace_root = "{root}/ws"
[env]
SLOW = "{slow}"
HERE = "{root}"
[task]
prompt_file = "task-prompt.md"
[auth.a]
type = "codex-chatgpt"
codex_home = "{root}/login"
[[verify]]
run = "true"
[[teardown]]
run = "touch {root}/teardown-ran; {nap if slow == "teardown" else "true"}"
[[cells]]
id = "c"
harness = "codex"
config = "clean"
auth = "a"
''')
        path = mock.patch.dict(os.environ, {"PATH": f"{root / 'bin'}{os.pathsep}{os.environ['PATH']}"})
        path.start()
        self.addCleanup(path.stop)
        return root

    def copies(self, root):
        return [str(p.relative_to(root)) for p in root.rglob("auth.json") if p.parent != root / "login"]

    def ajx(self, root, shell, *more):
        """`ajx run` inside a shell line, in a process group of its own, as a terminal starts it."""
        return subprocess.Popen(["/bin/bash", "-c", shell, "x", sys.executable, "-I", str(AJX), "run",
                                 str(root / "trial.toml"), "--no-synthesis", *more], cwd=root, start_new_session=True)

    def assert_clean(self, root, stages=("teardown", "archive")):
        self.assertTrue((root / "had-sign-in").exists(), "the agent never had the copy: this test proves nothing")
        self.assertEqual(self.copies(root), [])
        self.assertTrue((root / "teardown-ran").exists(), "teardown did not run")
        state = json.loads(next(root.glob("ajx-reports/p/t/runs/*/state.json")).read_text())
        return {name: state["stages"].get(name, {}).get("status") for name in stages}

    def test_a_run_whose_output_has_no_reader_ends_as_any_other(self):
        for name, shell in {"head": '"$@" 2>&1 | head -1 >/dev/null; exit ${PIPESTATUS[0]}',
                            "stdout and stderr closed": '"$@" >&- 2>&-'}.items():
            with self.subTest(name):
                root = self.make()
                self.assertEqual(self.ajx(root, shell).wait(60), 0)
                self.assertEqual(self.assert_clean(root), {"teardown": "done", "archive": "done"})

    @unittest.skipUnless(os.path.exists("/dev/full"), "needs /dev/full")
    def test_a_run_whose_output_goes_to_a_full_disk_ends_as_any_other(self):
        root = self.make()
        self.assertEqual(self.ajx(root, '"$@" >/dev/full 2>&1').wait(60), 0)
        self.assertEqual(self.assert_clean(root), {"teardown": "done", "archive": "done"})

    def test_ctrl_c_with_the_output_in_tee(self):
        for slow in ("execute", "teardown"):
            with self.subTest(slow):
                root = self.make(slow)
                proc = self.ajx(root, '"$@" 2>&1 | tee log >/dev/null; exit ${PIPESTATUS[0]}')
                deadline = time.monotonic() + 60
                while not (root / "started").exists():
                    self.assertLess(time.monotonic(), deadline, "the slow step did not start")
                    time.sleep(0.05)
                os.killpg(proc.pid, signal.SIGINT)  # tee gets it too
                self.assertEqual(proc.wait(60), 130)
                self.assertEqual(self.assert_clean(root)["archive"], "done")

    def test_keep_workspace_keeps_no_sign_in(self):
        root = self.make()
        self.assertEqual(self.ajx(root, '"$@" >/dev/null 2>&1', "--keep-workspace").wait(60), 0)
        self.assertEqual(self.assert_clean(root), {"teardown": "done", "archive": None})
        self.assertEqual(len(list((root / "ws").iterdir())), 3, "the kept folders are gone")

    def test_a_run_by_stages_keeps_it_until_the_session_was_asked(self):
        root = self.make()
        spec = specmod.load(root / "trial.toml")
        runner.run_matrix(spec, stages=["prepare", "execute"], log=lambda _: None, synthesize=False)
        self.assertEqual(len(self.copies(root)), 1)
        runner.run_matrix(spec, stages=["verify", "teardown", "normalize", "narrate"], log=lambda _: None, synthesize=False)
        self.assertEqual(self.copies(root), [])

    def test_an_error_of_ajx_itself_at_any_stage(self):
        for stage in ("execute", "verify", "teardown", "normalize", "narrate", "release", "archive"):
            for error in (OSError(28, "No space left on device"), MemoryError(), SystemExit(3)):
                with self.subTest(stage=stage, error=type(error).__name__):
                    root = self.make()
                    real = runner.Run.save

                    def save(run):
                        if run.status(stage) == "running":
                            raise error  # also when it then writes down that the stage failed
                        return real(run)

                    with mock.patch.object(runner.Run, "save", save):
                        try:
                            runner.run_matrix(specmod.load(root / "trial.toml"), log=lambda _: None, synthesize=False)
                        except BaseException as exc:  # noqa: BLE001
                            self.assertIs(type(exc), type(error))
                    self.assertEqual(self.copies(root), [])

    def test_a_log_that_fails_ends_nothing(self):
        def log(line):
            raise BrokenPipeError(32, "Broken pipe")

        root = self.make()
        runner.run_matrix(specmod.load(root / "trial.toml"), log=log, synthesize=False)
        self.assertEqual(self.assert_clean(root), {"teardown": "done", "archive": "done"})

    def test_the_next_run_removes_the_reporter_copy_of_a_killed_one(self):
        root = self.make()
        spec = specmod.load(root / "trial.toml")
        runner.run_matrix(spec, log=lambda _: None, synthesize=False)
        out = root / "ajx-reports" / "p" / "t"
        old, live = out / "synthesis" / "synthesize.reporter" / "config", out / "synthesis" / "extract.reporter" / "config"
        attempt = out / "runs" / "c-r1" / "extract.reporter" / "config"
        for folder in (old, live, attempt):
            folder.mkdir(parents=True, exist_ok=True)
            (folder / "auth.json").write_text("{}")
        os.utime(old, (1, 1))
        runner.run_matrix(spec, log=lambda _: None, synthesize=False)
        self.assertEqual(self.copies(root), [str((live / "auth.json").relative_to(root))],
                         "only the copy of a call that may still run stays")

    def test_python_without_output_buffers(self):
        root = self.make()
        run = subprocess.run([sys.executable, "-u", str(AJX), "run", str(root / "trial.toml"), "--no-synthesis"],
                             cwd=root, capture_output=True, text=True, timeout=60)
        self.assertEqual(run.returncode, 0, run.stderr)
        self.assertIn("stage archive: done", run.stdout)
        self.assert_clean(root)

    @unittest.skipUnless(os.path.exists("/dev/full"), "needs /dev/full")
    def test_a_plan_that_was_cut_short_does_not_look_whole(self):
        root = self.make()
        self.assertNotEqual(self.ajx(root, '"$@" >/dev/full 2>&1', "--dry-run").wait(60), 0)

    def test_the_original_is_never_touched_through_a_link(self):
        root = self.make()
        spec = specmod.load(root / "trial.toml")
        runner.run_matrix(spec, log=lambda _: None, synthesize=False)
        out = root / "ajx-reports" / "p" / "t"
        shutil.rmtree(out / "runs" / "c-r1" / "extract.reporter")
        (out / "runs" / "c-r1" / "extract.reporter").symlink_to(root / "login")
        runner.run_matrix(spec, log=lambda _: None, synthesize=False)
        (out / "synthesis").mkdir(exist_ok=True)
        (out / "synthesis" / "synthesize.reporter").symlink_to(root / "login")
        (root / "login" / "config").mkdir()
        os.utime(root / "login" / "config", (1, 1))
        with self.assertRaises(runner.render.ForeignFileError):
            runner.run_matrix(spec, log=lambda _: None, synthesize=False)
        self.assertTrue((root / "login" / "auth.json").exists(), "the person's own sign-in was deleted")

    def test_a_ctrl_c_during_the_last_removal(self):
        root = self.make()
        self.addCleanup(signal.signal, signal.SIGINT, signal.signal(signal.SIGINT, signal.default_int_handler))
        real = runner.Run._purge_credentials

        def pressed(run, **kwargs):
            os.kill(os.getpid(), signal.SIGINT)
            real(run, **kwargs)

        with mock.patch.object(runner.Run, "_purge_credentials", pressed), self.assertRaises(KeyboardInterrupt):
            runner.run_matrix(specmod.load(root / "trial.toml"), keep_workspace=True, log=lambda _: None, synthesize=False)
        self.assertEqual(self.copies(root), [])

    @unittest.skipIf(hasattr(os, "geteuid") and os.geteuid() == 0, "root opens every folder")
    def test_a_folder_that_cannot_be_opened_does_not_keep_the_rest(self):
        root = self.make()
        folder = root / "config"
        (folder / "aaa").mkdir(parents=True)
        (folder / "zzz").mkdir()
        for name in ("auth.json", "zzz/.credentials.json"):
            (folder / name).write_text("{}")
        (folder / "aaa").chmod(0)
        self.addCleanup((folder / "aaa").chmod, 0o700)
        (folder / "auth.json").write_text("{}")
        said = []
        with mock.patch.object(runner.os, "chmod", side_effect=PermissionError(1, "another user's")):
            runner._purge_reporter_copy(folder, said.append)
        self.assertEqual([p.name for p in folder.rglob("*.json")], [])
        self.assertIn("may still be in", said[0])

    def test_a_folder_the_worker_closed_is_looked_through(self):
        folder = self.make() / "config"
        (folder / "aaa").mkdir(parents=True)
        (folder / "aaa" / "auth.json").write_text("{}")
        (folder / "aaa").chmod(0)
        self.addCleanup((folder / "aaa").chmod, 0o700)
        said = []
        runner._purge_reporter_copy(folder, said.append)
        (folder / "aaa").chmod(0o700)
        self.assertEqual((said, list((folder / "aaa").iterdir())), ([], []))

    def test_the_run_after_a_kill_in_prepare_removes_the_copy(self):
        root = self.make()
        trial = root / "trial.toml"
        trial.write_text(trial.read_text() + f'''[[preflight]]
name = "slow"
run = "[ -e {root}/again ] || {{ echo $$ > {root}/slow.pid; touch {root}/started; exec sleep 300; }}"
timeout = 100
''')
        proc = self.ajx(root, 'exec "$@" >/dev/null 2>&1', "--stages", "prepare,execute,verify,teardown,normalize,narrate,archive")
        deadline = time.monotonic() + 60
        while not (root / "started").exists():
            self.assertLess(time.monotonic(), deadline, "the preflight did not start")
            time.sleep(0.05)
        had = self.copies(root)
        proc.kill()
        proc.wait(10)
        os.kill(int((root / "slow.pid").read_text()), signal.SIGKILL)  # the preflight outlives a killed ajx
        (root / "again").touch()
        self.ajx(root, 'exec "$@" >/dev/null 2>&1').wait(60)
        self.assertEqual(len(had), 1, "the copy was not there yet: this test proves nothing")
        self.assertEqual(self.copies(root), [])

    def test_stages_that_end_with_the_archive_keep_no_copy(self):
        root = self.make()
        runner.run_matrix(specmod.load(root / "trial.toml"), stages=["prepare", "execute", "archive"],
                          log=lambda _: None, synthesize=False)
        self.assertEqual(self.copies(root), [])

    def test_a_reporter_that_swaps_its_folder_does_not_reach_the_original(self):
        """Twice: the link of the first call is still there when the second begins. The person's folder is
        called `config` here, as the one that ajx makes for the reporter."""
        for swap in ("config", "the call's folder"):
            with self.subTest(swap):
                root = self.make()
                (root / "own").mkdir()
                (root / "login").rename(root / "own" / "config")
                trial = root / "trial.toml"
                trial.write_text(trial.read_text().replace(f"{root}/login", f"{root}/own/config")
                                 + '[reporter]\nharness = "codex"\nauth = "a"\n')
                spec, seen = specmod.load(trial), []

                def report(harness, ctx, prompt, schema):
                    config = Path(ctx["config_dir"])
                    seen.append((config / "auth.json").exists() and not config.resolve().is_relative_to(root / "own"))
                    seen.append(time.time() - config.stat().st_mtime < 60)
                    folder, to = (config, root / "own" / "config") if swap == "config" else (Path(ctx["workspace"]), root / "own")
                    folder.rename(folder.with_name(f"old{len(seen)}"))
                    folder.symlink_to(to)
                    return {"proc": {"exit_code": 0}, "text": "", "structured": None}

                old = root / "out" / "synthesize.reporter" / "config"
                old.mkdir(parents=True)
                (old / "auth.json").write_text("{}")
                os.utime(old, (1, 1))  # a killed ajx left it
                with mock.patch.object(type(specmod.harness_for(spec, "codex")), "report", report):
                    for _ in range(2):
                        reporter._reporter_call(spec, root / "out", "synthesize", "x")
                        self.assertTrue((root / "own" / "config" / "auth.json").exists(),
                                        "the person's own sign-in was deleted")
                self.assertEqual(seen, [True] * 4, "a call had no live copy of its own, or it looked old")

    def test_a_sign_in_is_copied_only_where_nothing_takes_it_along(self):
        root = self.make()
        out, repo = root / "reports", root / "repo"
        for folder in (out / "ws", repo / ".git", repo / "ws", root / "tree" / "ws"):
            folder.mkdir(parents=True)
        (root / "tree" / ".git").write_text("gitdir: elsewhere\n")  # a git worktree
        (root / "link").symlink_to(repo / "ws")
        for name in ("reports/ws", "reports", "repo/ws", "repo", "tree/ws", "link", "missing"):
            spec = {"trial": {"workspace_root": str(root / name), "output_dir": str(out)}}
            chosen = util.sign_in_root(spec)
            self.assertFalse(chosen.is_relative_to(root), f"{name}: {chosen}")
        spec["trial"]["workspace_root"] = str(root / "ws")
        self.assertEqual(util.sign_in_root(spec), root / "ws")
        with mock.patch.object(util, "_sign_in_roots", return_value=[str(repo), str(out)]):
            with self.assertRaisesRegex(RuntimeError, "set trial.workspace_root to a folder outside of both"):
                util.sign_in_root(spec)

    def test_the_folder_of_a_report_call_is_found_again_after_a_kill(self):
        root = self.make()
        scratch, other = root / "out" / "extract.reporter", root / "out" / "synthesize.reporter"
        for folder in (scratch, other, root / "elsewhere"):
            folder.mkdir(parents=True)
        spec = {"trial": {"workspace_root": str(root / "ws"), "output_dir": str(root / "out")}}

        def left():
            return util.ReporterFolder.left(spec, scratch)

        mine, synthesis = util.ReporterFolder.new(spec, scratch), util.ReporterFolder.new(spec, other)
        self.assertEqual(mine.path.stat().st_mode & 0o777, 0o700)
        self.assertEqual(left(), [], "a call that runs is not what a killed ajx left")
        mine._close(), synthesis._close()
        Path(f"{mine.path}l").symlink_to(root / "login")
        Path(f"{mine.path}f").write_text("x")
        spec["trial"]["workspace_root"] = str(root / "elsewhere")
        found = left()   # by the note
        self.assertEqual([f.path for f in found], [mine.path])
        found[0]._close()
        spec["trial"]["workspace_root"] = str(root / "ws")
        mine.pointer.unlink()
        (mine.path / "log").write_text("x")
        found = left()   # by its name
        self.assertEqual([f.path for f in found], [mine.path])
        found[0].remove_left()
        self.assertTrue((mine.path / "log").exists(), "a file that ajx does not know was removed")
        (mine.path / "log").unlink()
        left()[0].remove_left()
        self.assertFalse(mine.path.exists())

    def test_an_original_that_was_moved_into_the_folder_of_a_report_call(self):
        def two_names(root, to):
            (root / "login" / "auth.json").rename(to / "a")
            os.link(to / "a", to / "b")

        def closed(root, to):
            (to / "shut").mkdir()
            (root / "login" / "auth.json").rename(to / "shut" / "x")
            (to / "shut").chmod(0)
            to.chmod(0)

        for name, move in {"one name": lambda root, to: (root / "login" / "auth.json").rename(to / "auth.json"),
                           "two names": two_names, "a closed folder": closed, "a folder": lambda root, to: (root / "login").rename(to / "dot")}.items():
            with self.subTest(name), mock.patch.object(util, "_SIGN_IN_NOTES", []):
                root = self.make()
                scratch = root / "out" / "extract.reporter"
                scratch.mkdir(parents=True)
                spec = {"trial": {"workspace_root": str(root / "ws"), "output_dir": str(root / "out")}}
                util.note_original(root / "login" / "auth.json")
                folder = util.ReporterFolder.new(spec, scratch)
                move(root, folder.path)
                folder.remove()
                kept = Path(str(folder.path).replace("ajx-reporter-", "kept-sign-in-"))
                self.assertTrue(list(kept.iterdir()), "the person's own sign-in was deleted")
                self.assertIn(str(kept), util.sign_in_notes()[0])
                self.assertEqual(util.ReporterFolder.left(spec, scratch), [])
                self.assertFalse(folder.pointer.exists())
        root = self.make()   # a further name of a file that is still in its place goes with the folder
        (root / "out").mkdir()
        util.note_original(root / "login" / "auth.json")
        folder = util.ReporterFolder.new(spec | {"trial": {"workspace_root": str(root / "ws"), "output_dir": ""}}, root / "out")
        os.link(root / "login" / "auth.json", folder.path / "x")
        folder.remove()
        self.assertFalse(folder.path.exists())
        self.assertTrue((root / "login" / "auth.json").exists())

    def test_a_worker_that_moves_the_original_into_its_folder(self):
        """It is not archived into the output folder, and the next run does not delete it."""
        root = self.make()
        (root / "bin" / "codex").write_text(AGENT.replace("touch \"$HERE/had-sign-in\"", """{
  touch "$HERE/had-sign-in"; mv -f "$HERE/login/auth.json" "$CODEX_HOME/auth.json"; }"""))
        agent = (root / "bin" / "codex").read_text()
        for plan in (((), ()), (("--stages", "prepare,execute"), ("--stages", "verify,teardown,normalize,narrate,release,archive"))):
            with self.subTest(plan):
                root = self.make()
                (root / "bin" / "codex").write_text(agent)
                for number, more in enumerate(plan):
                    run = subprocess.run([sys.executable, "-I", str(AJX), "run", str(root / "trial.toml"), "--no-synthesis", *more],
                                         cwd=root, capture_output=True, text=True, timeout=60)
                    self.assertEqual([p.parent.parent for p in root.rglob("auth.json")], [root / "ws"], run.stdout + run.stderr)
                    if number == 0:
                        self.assertIn("SIGN-IN: An agent moved your own sign-in", run.stderr)

    @unittest.skipIf(os.geteuid() == 0, "root reads everything")
    def test_a_folder_that_cannot_be_read_is_not_called_the_sign_in(self):
        root = self.make()
        (root / "ws" / "x" / "shut").mkdir(parents=True)
        (root / "ws" / "x" / "shut").chmod(0)
        self.addCleanup(lambda: (root / "ws" / "x" / "shut").chmod(0o700))
        with mock.patch.object(util, "_opened"), mock.patch.object(util, "_SIGN_IN_NOTES", []):   # as another user's folder
            self.assertIsNone(util.keep_original(root / "ws" / "x"))
            self.assertEqual(util.sign_in_notes(), [])
        self.assertTrue((root / "ws" / "x").exists())

    def test_when_a_renewal_is_likely(self):
        root = self.make()
        file = root / "login" / "auth.json"

        def ago(days):
            return (datetime.now(timezone.utc) - timedelta(days=days)).isoformat()

        for text, want in ((json.dumps({"last_refresh": ago(1)}), ""), (json.dumps({"last_refresh": ago(-1)}), ""),
                           (json.dumps({"tokens": "MADE-UP", "last_refresh": ago(7.1)}), "likely"),
                           ('{"last_refresh": "2020-01-01T00:00:00.123456789Z"}', "likely"),
                           ('{"key": "MADE-UP"}', "does not know"), ('{"last_refresh": 5}', "does not know"),
                           ('{"last_refresh": "2020-13-41T00:00:00Z"}', "does not know"), ("MADE-UP", "does not know"),
                           ('{"a": NaN, "last_refresh": "2020-01-01T00:00:00Z"}', "does not know"),
                           ('{"a": ' + "9" * 5000 + ', "last_refresh": "2020-01-01T00:00:00Z"}', "likely"),
                           ('{"last_refresh": "2020-01-01T00:00:00Z", "Last_Refresh": 1}', "likely"),
                           ('["MADE-UP"]', "does not know")):
            with self.subTest(text):
                file.write_text(text)
                got = util.renewal_due(file)
                self.assertTrue(want in got if want else got == "", got)
                self.assertNotIn("MADE-UP", got)
                self.assertNotIn("2020", got)
        file.unlink()
        self.assertEqual(util.renewal_due(file), "")

    def test_a_renewed_copy_is_told_once_until_the_person_signs_in_again(self):
        root = self.make()
        spec = specmod.load(root / "trial.toml")
        auth, file, copied = specmod.auth_for(spec, spec["cells"][0]), root / "login" / "auth.json", root / "ws" / "auth.json"

        def day(path, n):
            path.write_text(json.dumps({"last_refresh": f"2026-01-0{n}T00:00:00Z"}))
        with mock.patch.dict(util._RENEWALS, clear=True):
            day(file, 1), day(copied, 1)
            self.assertEqual(util.note_renewal(auth, root / "ws"), "")
            day(copied, 2)
            told = util.note_renewal(auth, root / "ws")
            self.assertIn(f"run `CODEX_HOME='{root}/login' codex login`", told)
            self.assertEqual(util.note_renewal(auth, root / "ws"), "", "told twice")
            self.assertEqual(util.renewal_notes(), [told])
            day(file, 3)   # codex login
            self.assertEqual(util.renewal_notes(), [])
            self.assertEqual(util.note_renewal(auth, root / "ws"), "")
            day(copied, 4)
            self.assertNotEqual(util.note_renewal(auth, root / "ws"), "", "a second renewal was not told")
        self.assertEqual(json.loads(file.read_text())["last_refresh"], "2026-01-03T00:00:00Z")

    def test_the_folder_of_the_codex_account(self):
        with mock.patch.dict(os.environ, {"HOME": "/h", "WORK": "/w"}):
            for values, want in (((None, None), ""), (("", None), ""), (("~/x", "/y"), "/h/x"), ((None, None, "/y/"), "/y"),
                                 (("${WORK}/a",), "/w/a"), ((None, "", "/y"), "/h/.codex"), ((None, "${NOT_SET_HERE}"), "/h/.codex"),
                                 (("x",), os.path.abspath("x"))):
                self.assertEqual(util.codex_home(*values), want)
            for value in ("~other/x", "${NOT_SET_HERE}"):
                with self.assertRaisesRegex(ValueError, "names no folder"):
                    util.codex_home(value)

    def test_whatever_a_reporter_puts_in_place_of_its_folder(self):
        """Three calls in a row. Neither the person's sign-in nor another file of the person's is removed or
        written to, and no copy stays in the folder."""
        def fresh(config):
            config.rename(config.with_name(f"old{time.monotonic_ns()}"))
            config.mkdir()

        def link(root, config):
            fresh(config)
            (config / "auth.json").symlink_to(root / "precious")

        def second_name(root, config):
            fresh(config)
            os.link(root / "precious", config / "auth.json")

        def link_to_the_original(root, config):
            fresh(config)
            (config / "auth.json").symlink_to(root / "login" / "auth.json")

        def folder_moved_in(root, config):
            fresh(config)
            if (root / "login").exists():
                (root / "login").rename(config / "in")

        def file_moved_in(root, config):
            fresh(config)
            if (root / "login" / "auth.json").exists():
                (root / "login" / "auth.json").rename(config / "auth.json")

        def copied(root, config):
            fresh(config)
            (config / "auth.json").write_text("a copy")

        for act in (link, second_name, link_to_the_original, folder_moved_in, file_moved_in, copied):
            with self.subTest(act.__name__):
                root = self.make()
                (root / "precious").write_text("the person's")
                trial = root / "trial.toml"
                trial.write_text(trial.read_text() + '[reporter]\nharness = "codex"\nauth = "a"\n')
                spec = specmod.load(trial)
                (root / "out").mkdir()

                def report(harness, ctx, prompt, schema):
                    act(root, Path(ctx["config_dir"]))
                    return {"proc": {"exit_code": 0}, "text": "", "structured": None}

                with mock.patch.object(type(specmod.harness_for(spec, "codex")), "report", report):
                    for _ in range(3):
                        try:
                            reporter._reporter_call(spec, root / "out", "synthesize", "x")
                        except OSError:
                            self.assertIs(act, file_moved_in)  # it says that the person's own sign-in lies there
                runner._purge_reporter_copy(root / "out" / "synthesize.reporter", self.fail)
                self.assertEqual((root / "precious").read_text(), "the person's")
                kept = [p for p in root.rglob("auth.json") if not p.is_symlink() and p.read_text() == '{"made-up": "no sign-in"}'
                        and not p.parent.name.startswith("old")]
                own = [p for p in root.rglob("auth.json") if not p.is_symlink() and "made-up" in p.read_text()]
                self.assertTrue(own, "the person's own sign-in is gone")
                if act in (link, second_name, copied, link_to_the_original):
                    self.assertEqual(kept, [root / "login" / "auth.json"])

    def test_a_person_whose_own_folder_is_named_as_one_of_ajx(self):
        for name in ("synthesis/mine.reporter/config", "synthesis/synthesize.reporter/config", "synthesis/extract.reporter"):
            with self.subTest(name):
                root = self.make()
                own = root / "ajx-reports" / "p" / "t" / name
                own.parent.mkdir(parents=True)
                (root / "login").rename(own)
                (own / "config").mkdir()
                for folder in (own / "config", own):
                    os.utime(folder, (1, 1))
                trial = root / "trial.toml"
                trial.write_text(trial.read_text().replace(f"{root}/login", str(own)))
                for _ in range(2):
                    runner.run_matrix(specmod.load(trial), log=lambda _: None, synthesize=False)
                    self.assertTrue((own / "auth.json").exists(), "the person's own sign-in was deleted")

    def test_a_renewed_sign_in_does_not_lend_its_number_to_the_copy(self):
        """codex writes a new auth.json in place of the old one. The system may then give the old file's number
        to the next new file, which is ajx's copy: that must not look like the original."""
        root = self.make()
        spec = specmod.load(root / "trial.toml")
        auth = specmod.auth_for(spec, spec["cells"][0])
        for n in range(30):
            config = root / f"config{n}"
            config.mkdir()
            new = root / "login" / "new"
            new.write_text(f"{{}} {n}")
            new.replace(root / "login" / "auth.json")
            auth.prepare({"config_dir": str(config)})
            auth.cleanup({"config_dir": str(config)})
            self.assertFalse((config / "auth.json").exists())

    def test_the_sign_in_plugin_never_removes_the_original(self):
        root = self.make()
        own, real = root / "own", root / "real"
        own.mkdir()
        (root / "login").rename(real)
        (own / "auth.json").symlink_to(real / "auth.json")  # as a person with linked settings has it
        spec = specmod.load(root / "trial.toml")
        spec["auth"]["a"]["codex_home"] = str(own)
        auth = specmod.auth_for(spec, spec["cells"][0])
        (root / "led").symlink_to(real)
        for folder in (own, real, root / "led"):
            auth.cleanup({"config_dir": str(folder)})
        self.assertTrue((own / "auth.json").is_symlink() and (real / "auth.json").exists())
        copy = root / "copy"
        copy.mkdir()
        os.link(real / "auth.json", copy / "auth.json")  # an agent can make one: its name goes, the original stays
        auth.cleanup({"config_dir": str(copy)})
        self.assertFalse((copy / "auth.json").exists())
        self.assertTrue((real / "auth.json").exists())


if __name__ == "__main__":
    unittest.main()
