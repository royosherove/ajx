"""Folders that ajx v1.2.3 left: a worker or a container that is not on record is not known to have ended, and a check
that was tightened is not answered by an old result."""

import json
import os
import re
import shutil
import socket
import subprocess
import sys
import tempfile
import unittest
from pathlib import Path
from unittest import mock

sys.dont_write_bytecode = True
sys.path.insert(0, str(Path(__file__).resolve().parents[1] / "lib"))

import _guard  # noqa: F401, E402  (no test starts a real agent program)
import _testenv  # noqa: F401, E402  (own HOME, TMPDIR and sign-in variables)
from ajx import console as consolemod, first_place, leftover, older, runner, spec as specmod, util  # noqa: E402
from ajx.util import read_json, write_json  # noqa: E402

DEMO = Path(__file__).resolve().parents[1] / "examples" / "console-demo"
CLI = [sys.executable, str(Path(__file__).resolve().parents[1] / "bin" / "ajx")]
TRIAL = """
[trial]
id = "t"
product = "p"
workspace_root = {ws}
output_dir = "out"
timeout_seconds = 60
[task]
prompt_file = "task.md"
[adapters.sh1]
execute = ["sh", "-c", "echo done > made.txt"]
[[verify]]
name = "made"
run = "test -f made.txt"
[[teardown]]
run = "echo torn >> {root}/torn.log"
[reporter]
harness = "console-demo"
[[cells]]
id = "a"
harness = "sh1"
"""
WAY_OUT = re.compile(r"then run: (echo .*older-worker\.json)")
PLUGIN = """from ajx.plugins import register
from ajx.base import Check


@register("check", "mine")
class Mine(Check):
    def run(self, check, ctx):
        check.setdefault("added", 1)
        return {"passed": True, "detail": "", "name": "mine says"}
"""
START = "2026-01-01T00:00:00.000Z"
SEEN = "execution interrupted; keeping captured evidence"
UNSEEN = "ajx was not running when this run was resumed; the worker may have been killed or finished unobserved"


class OlderAjxTest(unittest.TestCase):
    def setUp(self):
        temp = tempfile.TemporaryDirectory(prefix="ajx-older-")
        self.addCleanup(temp.cleanup)
        self.root = Path(temp.name).resolve()
        (self.root / "task.md").write_text("do it\n")
        shutil.copytree(DEMO / "plugins", self.root / "plugins")
        self.trial = self.root / "trial.toml"
        self.trial.write_text(TRIAL.format(ws=json.dumps(str(self.root / "ws")), root=self.root))
        self.run_dir = self.root / "out" / "runs" / "a-r1"
        self.state_path = self.run_dir / "state.json"

    def ajx(self, *args):
        return subprocess.run([*CLI, args[0], str(self.trial), *args[1:]], capture_output=True, text=True, timeout=120)

    def killed_v123(self, status="running", note=None, docker=False, **execute):
        """An attempt as the Python CLI of v1.2.3 left it when it was killed while the worker ran."""
        self.assertEqual(self.ajx("run", "--stages", "prepare").returncode, 0)
        state = read_json(self.state_path)
        state["execute"] = {"requested": {"harness": "sh1"}, "started_at": "2026-01-01T00:00:00Z", "stop_reason": "running",
                            **execute}
        state["stages"]["execute"] = {"status": status, "at": "2026-01-01T00:00:00Z", **({"note": note} if note else {})}
        write_json(self.state_path, state)
        if docker:
            environment = read_json(self.run_dir / "environment.json")
            write_json(self.run_dir / "environment.json", {**environment, "runner": {"type": "docker", "image": "x"}})

    def files(self):
        return {str(p): p.read_bytes() for p in (self.root / "out").rglob("*") if p.is_file() and p.name != ".lock"}

    def refused(self):
        before = self.files()
        for args in (("run",), ("run", "--stages", "teardown,render"), ("run", "--stages", "verify")):
            done = self.ajx(*args)
            self.assertEqual(done.returncode, 1, done.stdout + done.stderr)
            self.assertIn("cleanup unconfirmed: a-r1:", done.stderr)
            self.assertIn("may still run", done.stderr)
        self.assertEqual(self.files(), before, "a refusal writes nothing")
        self.assertFalse((self.root / "torn.log").exists(), "no teardown beside a worker that may run")
        return done.stderr

    def test_a_copy_of_a_closed_attempt_does_not_answer_for_the_other_folders_worker(self):
        self.killed_v123()
        state = read_json(self.state_path)
        state["stages"].update(teardown={"status": "done"}, archive={"status": "done"})
        write_json(self.state_path, state)
        with self.assertRaises(runner.ProcessRecoveryError):
            runner.refuse_output(specmod.load(self.trial))
        write_json(self.state_path, {**state, "place": {"run_dir": str(self.run_dir.parent / "elsewhere")}})
        runner.refuse_output(specmod.load(self.trial))

    def test_a_worker_without_a_record_is_not_called_ended_and_the_printed_command_is_the_way_out(self):
        self.killed_v123()
        subprocess.run(WAY_OUT.search(self.refused()).group(1), shell=True, check=True)
        self.ajx("run")
        state = read_json(self.state_path)
        self.assertEqual({s: state["stages"][s]["status"] for s in ("execute", "teardown", "archive")},
                         {"execute": "interrupted", "teardown": "done", "archive": "done"})
        self.assertEqual(state["worker_cleanup"]["status"], util.UNPROVEN)
        self.assertEqual((self.root / "torn.log").read_text(), "torn\n")

    def test_a_finished_folder_with_a_container_that_may_run_is_not_called_clean(self):
        self.killed_v123("interrupted", SEEN, docker=True)
        state = read_json(self.state_path)
        state["teardown"] = {"status": "ok", "commands": 1, "failed": [], "auth_errors": []}
        for stage in ("teardown", "archive"):
            state["stages"][stage] = {"status": "done", "at": "2026-01-01T00:00:00Z"}
        write_json(self.state_path, state)
        self.assertIn("docker ps -a --filter volume=", self.refused())
        status = self.ajx("status")
        self.assertIn("CLEANUP NOT CONFIRMED a-r1: an older ajx started this worker in a docker container", status.stdout)
        self.assertIn("SKIP", status.stdout)
        write_json(self.run_dir / "older-worker.json", {"stopped": True})
        self.assertNotIn("NOT CONFIRMED", self.ajx("status").stdout)

    def test_a_killed_run_is_shown_only_when_no_ajx_is_at_work(self):
        self.killed_v123()
        done = self.ajx("status")
        self.assertEqual(done.returncode, 1)
        self.assertIn("a-r1 was abandoned during execute", done.stdout)
        self.assertRegex(done.stdout, r"its cleanup did not run\. An older ajx started this worker .*older-worker\.json")
        write_json(self.root / "out" / ".lock", {"pid": os.getpid(), "host": socket.gethostname(), "at": "x"})
        self.assertNotIn("an older ajx", self.ajx("status").stdout.lower())

    def test_status_names_the_teardown_that_a_failed_setup_still_owes(self):
        self.assertEqual(self.ajx("run", "--stages", "prepare").returncode, 0)
        state = read_json(self.state_path)
        plan = read_json(self.root / "out" / "matrix-plan.json")
        plan["task_inputs"].update(setup=[{"run": "false"}], teardown=[{"run": "true"}])
        write_json(self.root / "out" / "matrix-plan.json", plan)
        for key in ("setup_started", "prepare_token"):
            state.pop(key, None)
        state["stages"] = {"prepare": {"status": "error", "at": START}}
        write_json(self.state_path, state)
        self.assertNotIn("no finished teardown", self.ajx("status").stdout, "no setup command ran")
        write_json(self.run_dir / "setup.json", [{"cmd": "false", "exit_code": 1, "started_at": START}])
        self.assertIn("CLEANUP NOT CONFIRMED a-r1: no finished teardown is on record", self.ajx("status").stdout)

    def test_a_teardown_that_an_older_ajx_left_cut_is_named_and_one_that_ended_well_is_not(self):
        """v1.2.3 marked it and recorded no result: what the attempt made can still be there. The box after a fresh folder asks here."""
        cut, command = "teardown was interrupted before it finished", "ajx run <trial> --runs a-r1 --stages teardown,render"
        for name, mark, result, commands, execute, why, repeat in (
                ("cut", "interrupted", None, [{"run": "true"}], None, cut, command),
                ("no [[teardown]]", "interrupted", None, [], None, "", ""),
                ("ended well", "done", {"status": "ok"}, [{"run": "true"}], None, "", ""),
                ("ended well, its repeat was cut", "interrupted", {"status": "ok"}, [{"run": "true"}], None, "", ""),
                ("beside a worker that may still run", "interrupted", None, [{"run": "true"}],
                 {"started_at": START, "stopped_at": "2026-01-01T00:00:00.100Z"}, "an older ajx started this worker and kept no record of its process", "")):
            with self.subTest(name):
                self.run_dir.mkdir(parents=True, exist_ok=True)
                write_json(self.root / "out" / "matrix-plan.json", {"task_inputs": {"teardown": commands}})
                state = {"stages": {"prepare": {"status": "done"}, "execute": {"status": "interrupted" if execute else "done"}, "teardown": {"status": mark}},
                         "execute": execute, "teardown": result}
                write_json(self.state_path, state)
                said, again = leftover.left_cleanup(state, self.run_dir)
                self.assertEqual((said[:len(why)], bool(said), again), (why, bool(why), repeat))

    def test_the_consoles_stop_says_what_to_do_and_signals_nothing(self):
        self.killed_v123()
        with mock.patch.object(consolemod.worker_owner, "stop_recorded", side_effect=AssertionError("no proof")), \
                mock.patch.object(consolemod, "launch", side_effect=AssertionError("a run would refuse")), \
                self.assertRaisesRegex(consolemod.ConsoleError, "a-r1: an older ajx started this worker"):
            consolemod.stop(str(self.trial), "user")
        spec = specmod.load(self.trial)
        view = consolemod._run_view(spec, self.root / "out", "a-r1", True, 0)
        self.assertTrue(view["abandoned"]["may_run"] and view["worker_may_run"])
        self.assertEqual(view["recovery"], [], "the page offers nothing that a run would refuse")

    def test_a_report_takes_its_word_back_when_the_person_has_looked(self):
        self.ajx("run")
        state = read_json(self.state_path)
        del state["execute"]["runner_stop"]
        write_json(self.state_path, {**state, "execute": {**state["execute"], "timed_out": True}})
        write_json(self.run_dir / "environment.json", {**read_json(self.run_dir / "environment.json"), "runner": {"type": "docker"}})
        self.ajx("report", "--no-synthesis")
        self.assertEqual(read_json(self.run_dir / "run.json")["teardown"]["status"], "skipped")
        write_json(self.run_dir / "older-worker.json", {"stopped": True})
        self.ajx("report", "--no-synthesis")
        self.assertEqual(read_json(self.run_dir / "run.json")["teardown"]["status"], "ok")

    def test_a_check_plugin_that_writes_into_its_definition_changes_nothing(self):
        (self.root / "plugins" / "mine.py").write_text(PLUGIN)
        self.trial.write_text(self.trial.read_text() + '\n[[verify]]\nname = "own"\ntype = "mine"\nday = 2026-01-02\n')
        self.ajx("run")
        again = self.ajx("run")
        self.assertNotIn("changed", (again.stdout + again.stderr).lower())
        verify = read_json(self.run_dir / "verify.json")
        self.assertEqual((verify["checks"][1]["name"], verify["checks"][1]["definition"]["day"]), ("own", "2026-01-02"))
        self.assertNotIn("added", verify["checks"][1]["definition"])
        verify["checks"][1].update(name="mine says", definition={**verify["checks"][1]["definition"], "added": 1,
                                                                 "day": "2026-01-02T00:00:00Z"})
        write_json(self.run_dir / "verify.json", verify)   # what an older ajx recorded
        again = self.ajx("run")
        self.assertNotIn("trial file error", again.stderr)

    def test_what_an_older_setup_made_is_torn_down_and_setup_does_not_run_again(self):
        """v1.2.3, Python: a failed or cut [[setup]] left no mark in the state."""
        for name, status, files in (("failed", "error", {"setup.json": [{"cmd": "x", "exit_code": 1}]}),
                                    ("cut in its first command", "running", {})):
            with self.subTest(name):
                shutil.rmtree(self.root / "out", ignore_errors=True)
                (self.root / "torn.log").unlink(missing_ok=True)
                self.trial.write_text(TRIAL.format(ws=json.dumps(str(self.root / "ws")), root=self.root)
                                      + f'[[setup]]\nrun = "echo made >> {self.root}/made.log"\n')
                self.ajx("run", "--stages", "prepare")
                (self.root / "made.log").unlink()
                state = read_json(self.state_path)
                self.assertIs(state.pop("setup_started"), True)
                state["stages"]["prepare"]["status"] = status
                write_json(self.state_path, state)
                (self.run_dir / "setup.json").unlink()
                for file, content in files.items():
                    write_json(self.run_dir / file, content)
                done = self.ajx("run")
                self.assertIn("the worker was not started: an earlier run stopped after [[setup]] had begun", done.stdout)
                self.assertFalse((self.root / "made.log").exists(), "setup ran twice in one attempt")
                self.assertEqual((self.root / "torn.log").read_text(), "torn\n")

    def test_whether_an_older_setup_had_begun(self):
        spec = {"setup": [{"run": "x"}], "preflight": [{"run": "y"}]}
        passed, failed, ran = [{"passed": True}], [{"passed": False}], [{"cmd": "x", "exit_code": 1}]
        for name, status, state, preflight, setup, began in [
            ("setup failed", "error", {}, passed, ran, True),
            ("preflight failed", "error", {}, failed, None, False),
            ("the program is missing", "error", {}, None, None, False),
            ("cut in the first setup command", "running", {}, passed, None, True),
            ("cut in preflight", "running", {}, None, None, False),
            ("cut in preflight, after a try that failed there", "interrupted", {}, failed, None, False),
            ("this ajx, cut before setup", "running", {"setup_started": False, "prepare_token": "a"}, passed, None, False),
            ("this ajx, then the older one", "error", {"setup_started": False, "prepare_token": "b"}, passed, ran, True),
        ]:
            with self.subTest(name), tempfile.TemporaryDirectory() as folder:
                for file, content in (("preflight.json", preflight), ("setup.json", setup)):
                    if content is not None:
                        write_json(Path(folder) / file, content)
                state = {"stages": {"prepare": {"status": status}}, "owned_paths": [], "run_token": "a", **state}
                self.assertEqual(older.setup_began(state, spec, folder), began)

    def test_an_older_teardown_does_not_answer_for_a_later_setup(self):
        for status, at, kept in (("error", "2026-01-01T00:00:05Z", False), ("error", "2026-01-01T00:00:12Z", True),
                                 ("running", "2026-01-01T00:00:12Z", False), ("interrupted", "2026-01-01T00:00:12Z", False)):
            with self.subTest(at, status=status), tempfile.TemporaryDirectory() as folder:
                write_json(Path(folder) / "setup.json", [{"cmd": "x", "started_at": "2026-01-01T00:00:09Z"}])
                state = {"stages": {"prepare": {"status": status, "at": "2026-01-01T00:00:20Z"},
                                    "teardown": {"status": "done", "at": at}},
                         "teardown": {"status": "ok"}}
                older.drop_teardown(state, folder)
                self.assertEqual(("teardown" in state, "teardown" in state["stages"]), (kept, kept))

    def test_which_error_of_an_older_archive_means_that_its_copy_is_whole(self):
        for text, whole in (("unlinkat /ws/ab/ro/f: permission denied", True),
                            ("PermissionError: [Errno 13] Permission denied: '/ws/ab/ro'", True),
                            ("open /ws/ab/secret: permission denied", False),
                            ("Error: [('/ws/ab/f', '/out/runs/a-r1/workspace/f', '[Errno 28] No space left')]", False),
                            ("PermissionError: [Errno 13] Permission denied: '/out/runs/a-r1/workspace/ro'", False), (None, False)):
            with self.subTest(text):
                self.assertEqual(older.copied(text, "/ws/ab", Path("/out/runs/a-r1")), whole)

    def test_a_failed_archive_of_this_ajx_does_not_speak_of_an_older_one(self):
        self.ajx("run")
        spec = specmod.load(self.trial)
        run = runner.Run(spec, spec["cells"][0], 1, lambda text: None)
        source = Path(run.state["paths"]["workspace"])
        source.mkdir(parents=True)
        run.state["workspace_left"] = first_place._mark(source)   # else it is a folder of the person
        telemetry = read_json(self.run_dir / "run.json")
        write_json(self.run_dir / "run.json", {**telemetry, "transcript_path": "/somewhere"})
        run.state["stages"]["archive"]["status"] = "error"
        run._detect_interrupted()

        def refuse(path, **kw):
            raise PermissionError(13, "Permission denied")

        with mock.patch.object(runner.shutil, "rmtree", refuse), \
                mock.patch.object(runner, "_tree_covers", lambda *a, **k: True), self.assertRaises(RuntimeError) as raised:
            run.state["paths"].pop("cache_dir", None)
            run.stage_archive()
        self.assertIn("a complete copy is in the run folder", str(raised.exception))

    def test_an_archive_that_an_older_ajx_left_half_done_keeps_the_full_copy(self):
        """v1.2.3 copied to another disk, then removed the original piece by piece and stopped at a folder it may
        not change. What is left of the original is less than the copy."""
        self.ajx("run", "--stages", "prepare,execute,verify,teardown")
        state = read_json(self.state_path)
        source, copy = Path(state["paths"]["workspace"]), self.run_dir / "workspace"
        (source / "kept").mkdir()
        (source / "kept" / "f").write_text("x")
        shutil.copytree(source, copy)
        (source / "made.txt").unlink()
        del state["archive_tried"]
        state["stages"]["archive"] = {"status": "error", "at": START, "error": "permission denied"}
        write_json(self.state_path, state)
        spec = specmod.load(self.trial)
        run = runner.Run(spec, spec["cells"][0], 1, lambda text: None)
        run._detect_interrupted()

        def refuse():
            raise PermissionError(13, "Permission denied")

        with mock.patch.object(runner.shutil, "rmtree", lambda path, **kw: refuse() if str(path) == str(source) else None), \
                mock.patch.object(run, "_leave_out", side_effect=AssertionError("its copy holds what git ignores")), \
                self.assertRaises(RuntimeError) as raised:
            run.stage_archive()
        self.assertNotIn("complete copy", str(raised.exception))
        self.assertIn("An older ajx tried to archive it before", str(raised.exception))
        self.assertEqual((copy / "made.txt").read_text(), "done\n")
        self.assertEqual(list(self.run_dir.glob("workspace.*")), [])
        (source / "kept" / "f").write_text("changed since")
        with mock.patch.object(run, "_leave_out", side_effect=AssertionError("it would take the change away")), \
                self.assertRaisesRegex(RuntimeError, "the original differs from its copy"):
            run.stage_archive()
        self.assertEqual((source / "kept" / "f").read_text(), "changed since")
        shutil.copy2(copy / "kept" / "f", source / "kept" / "f")
        run.stage_archive()
        self.assertFalse(source.exists())
        self.assertEqual((copy / "made.txt").read_text(), "done\n")

    def test_which_attempts_are_asked_about(self):
        docker, local = {"type": "docker"}, {"type": "local"}
        for name, runner_, status, note, execute, extra, asked in [
            ("killed", local, "running", None, {}, {}, True),
            ("killed, then resumed by the older ajx", local, "interrupted", UNSEEN, {}, {}, True),
            ("stopped: the older ajx ended its group", local, "interrupted", SEEN, {}, {}, False),
            ("stopped in the moment of the launch", local, "interrupted", SEEN, {"stopped_at": "2026-01-01T00:00:00.002Z"}, {}, True),
            ("stopped later", local, "interrupted", SEEN, {"stopped_at": "2026-01-01T00:00:09.000Z"}, {}, False),
            ("ended", local, "done", None, {"pid": 7, "exit_code": 0, "reaped": True}, {}, False),
            ("did not start", local, "error", None, {}, {}, False),
            ("a launch record", local, "running", None, {"process_record": "x"}, {}, False),
            ("a container on record elsewhere", local, "running", None, {}, {"environment": {"backend": "container"}}, False),
            ("docker, stopped", docker, "interrupted", SEEN, {"process_record": "x"},
             {"worker_cleanup": {"status": "stopped", "confirmed": True}}, True),
            ("docker, time limit", docker, "done", None, {"timed_out": True, "exit_code": 137}, {}, True),
            ("docker, client killed", docker, "done", None, {"timed_out": False, "exit_code": -9}, {}, True),
            ("docker, ended", docker, "done", None, {"timed_out": False, "exit_code": 1}, {}, False),
            ("docker, did not start", docker, "error", None, {"process_record": "x"},
             {"worker_cleanup": {"status": "not_started", "confirmed": True}}, False),
            ("docker, cut before its record was saved", docker, "running", None, {"started_at": None}, {}, False),
            ("docker, narrating", docker, "done", None, {"exit_code": 0},
             {"stages": {"execute": {"status": "done"}, "narrate": {"status": "running"}}}, True),
            ("docker, narration at its limit", docker, "done", None, {"exit_code": 0}, {"narrate": {"timed_out": True}}, True),
            ("docker, narration rebuilt", docker, "done", None, {"exit_code": 0},
             {"narrate": {"reconstruction": True}, "narration_failure": {"category": "resume_error"}}, True),
            ("docker, narrated too little", docker, "done", None, {"exit_code": 0},
             {"narrate": {"reconstruction": True, "started_at": "2026-01-01T00:10:01.000Z"},
              "narration_failure": {"category": "empty_or_short", "stop_reason": "success"}}, False),
            ("docker, narrated too little and stayed", docker, "done", None, {"exit_code": 0},
             {"narrate": {"reconstruction": True, "started_at": "2026-01-01T00:20:00.000Z"},
              "narration_failure": {"category": "empty_or_short", "stop_reason": "success"}}, True),
            ("docker, never resumed", docker, "done", None, {"exit_code": 0},
             {"narrate": {"reconstruction": True}, "narration_failure": {"category": "session_unavailable"}}, False),
            ("docker, this ajx", docker, "interrupted", SEEN, {"process_record": "x", "runner_stop": None}, {}, False),
        ]:
            with self.subTest(name):
                with tempfile.TemporaryDirectory() as folder:
                    write_json(Path(folder) / "environment.json", {"runner": runner_})
                    (Path(folder) / "narrate.raw.jsonl").write_text('{"at": "2026-01-01T00:10:00.000Z", "line": "{}"}\n')
                    state = {"stages": {"execute": {"status": status, "note": note}}, "execute": {"started_at": START, **execute},
                             **extra}
                    self.assertEqual(bool(older.worker(state, folder)), asked)

    def test_this_ajx_marks_its_own_attempts(self):
        self.ajx("run", "--stages", "prepare,execute")
        self.assertIn("runner_stop", read_json(self.state_path)["execute"])

    def test_a_number_of_a_live_process_is_never_signalled_and_the_way_out_works(self):
        other = subprocess.Popen(["sleep", "60"], start_new_session=True)
        self.addCleanup(lambda: (other.kill(), other.wait()))
        self.killed_v123(pid=other.pid)
        done = self.ajx("run")
        self.assertIn("launch identity is missing", done.stderr)
        self.assertIsNone(other.poll())
        subprocess.run(WAY_OUT.search(done.stderr).group(1), shell=True, check=True)
        self.ajx("run")
        self.assertEqual(read_json(self.state_path)["stages"]["archive"]["status"], "done")
        self.assertIsNone(other.poll())

    def test_a_tightened_check_is_not_answered_after_an_older_ajx_rewrote_the_record(self):
        self.ajx("run")
        plan = self.root / "out" / "matrix-plan.json"
        honest = self.ajx("run")
        self.assertNotIn("trial file error", honest.stderr)
        self.trial.write_text(self.trial.read_text().replace("test -f made.txt", "test -s summary.md"))
        spec = specmod.load(self.trial)
        write_json(plan, {**read_json(plan), "task_inputs": runner.task_inputs(spec)})  # what v1.2.3 did
        os.unlink(self.root / "out" / "input-files.json")  # it kept no such file
        done = self.ajx("run")
        self.assertEqual(done.returncode, 2)
        self.assertIn("verification changed: a-r1 had other checks", done.stderr)
        self.assertIn("CHANGED SINCE THESE RUNS", self.ajx("status").stdout)


if __name__ == "__main__":
    unittest.main()
