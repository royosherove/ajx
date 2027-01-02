"""AJX Console: journal, approval, trial edits, server rules, and full runs of the simulated demo.

Everything is synthetic. The demo trial's worker is a scripted plugin (examples/console-demo); no
agent, model or network is used. Servers bind 127.0.0.1 on a free port and are stopped by each test.
"""

import contextlib
import http.server
import importlib.util
import io
import json
import os
import re
import shutil
import signal
import socket
import subprocess
import sys
import tempfile
import threading
import time
import unittest
import urllib.error
import urllib.parse
from unittest import mock
import urllib.request
from concurrent.futures import ThreadPoolExecutor
from importlib.machinery import SourceFileLoader
from pathlib import Path

import _guard  # noqa: F401, E402  (no test starts a real agent program)

HERE = Path(__file__).resolve().parent
sys.path.insert(0, str(HERE.parent / "lib"))

from ajx import console, envcheck, plan_edit, plugins, runner, spec as specmod  # noqa: E402
from ajx.util import file_id, now, read_json, sha256_bytes, write_json  # noqa: E402

plan_edit._DOCKER.update(at=float("inf"), info={"images": [], "host": ""})  # never ask Docker in tests

AJX = HERE.parent / "bin" / "ajx"


def _cli():
    path = str(AJX)
    spec_ = importlib.util.spec_from_file_location("ajx_cli_console", path, loader=SourceFileLoader("ajx_cli_console", path))
    cli = importlib.util.module_from_spec(spec_)
    spec_.loader.exec_module(cli)
    return cli


def _until(predicate, timeout=60, step=0.2):
    deadline = time.time() + timeout
    while time.time() < deadline:
        value = predicate()
        if value:
            return value
        time.sleep(step)
    raise AssertionError("condition not reached in time")


class DemoCase(unittest.TestCase):
    """A fresh copy of the demo trial with its workspaces under the test's temporary directory."""
    pace = "0"

    def setUp(self):
        self._tmp = tempfile.TemporaryDirectory()
        self.tmp = Path(self._tmp.name).resolve()
        self._pace = os.environ.get("AJX_DEMO_PACE")
        os.environ["AJX_DEMO_PACE"] = self.pace
        self.trial = console.copy_demo(self.tmp / "demo")
        spaces = tempfile.TemporaryDirectory()   # not beside the files that some tests put into self.tmp
        self.addCleanup(spaces.cleanup)
        text = console.set_value(self.trial.read_text(), "trial", "workspace_root", str(Path(spaces.name).resolve()))
        self.trial.write_text(text)
        self.procs = []

    def tearDown(self):
        for proc in self.procs:
            if proc.poll() is None:
                proc.send_signal(signal.SIGINT)
                try:
                    proc.wait(30)
                except subprocess.TimeoutExpired:
                    proc.kill()
                    proc.wait()
        if self._pace is None:
            os.environ.pop("AJX_DEMO_PACE", None)
        else:
            os.environ["AJX_DEMO_PACE"] = self._pace
        self._tmp.cleanup()

    def out(self):
        return console.output_dir(self.trial, console.load(self.trial)[0])

    def capture(self, proc, entry):
        self.procs.append(proc)

    def kinds(self):
        return [e["kind"] for e in console.read_entries(self.trial)[0]]

    def plan(self):
        """The id of the plan on disk now, as a caller names it."""
        return console.plan_sha(self.trial, console.load(self.trial)[0])

    def change_plan(self):
        """Edit the task text behind the page's back, as an agent or an editor does during a run."""
        with open(self.trial.parent / "task-prompt.md", "a", encoding="utf-8") as f:
            f.write("ALSO: something the person never read\n")


class CheckEndTest(DemoCase):
    def hanging_doctor(self):
        """Commands of the console now run a program that notes its pid and hangs."""
        script, note = self.tmp / "ajx", self.tmp / "doctor.pid"
        script.write_text(f"import os, sys, time\nif sys.argv[1] == 'doctor':\n    open({str(note)!r} + '~', 'w').write(str(os.getpid()))\n"
                          f"    os.rename({str(note)!r} + '~', {str(note)!r})\n    time.sleep(60)\n")
        patch = mock.patch.object(console, "AJX_BIN", script)
        patch.start()
        self.addCleanup(patch.stop)
        return note

    def test_a_closed_console_ends_its_readiness_check(self):
        self.closed_during("/api/check", {})
        self.assertNotIn("start_blocked", self.kinds())

    def test_a_closed_console_ends_the_check_of_a_start(self):
        self.closed_during("/api/start", {"plan": self.plan()})
        self.assertEqual([e.get("dropped") for e in console.read_entries(self.trial)[0] if e["kind"] == "start_blocked"], [True])

    def closed_during(self, path, body):
        note, links = self.hanging_doctor(), []
        server = threading.Thread(target=console.serve, args=(self.trial,), kwargs={"announce": links.append})
        server.start()
        while not links:
            time.sleep(0.01)
        info = console.server_info(self.trial)

        def post(path, body):
            request = urllib.request.Request(f"http://127.0.0.1:{info['port']}{path}", data=json.dumps(body).encode(), method="POST",
                                             headers={"X-AJX-Token": info["token"], "Content-Type": "application/json"})
            with urllib.request.urlopen(request, timeout=20) as answer:
                return answer.status
        self.assertEqual(post(path, body), 202)
        end = time.time() + 30
        while not note.exists() and time.time() < end:
            time.sleep(0.02)
        self.assertEqual(console.readiness(self.trial)["status"], "checking")
        os.kill(int(note.read_text()), signal.SIGSTOP)  # Ctrl-Z of a foreground console freezes doctor too
        began = time.monotonic()
        post("/api/shutdown", {"drops_start": path == "/api/start"})
        server.join(20)
        self.assertLess(time.monotonic() - began, console.CHECK_ENDS, "doctor was killed: what it runs goes on")
        self.assertFalse(server.is_alive())
        self.assertFalse(console._alive(int(note.read_text())))
        self.assertIn("check_stopped", self.kinds())
        self.assertEqual(console.readiness(self.trial)["status"], "unknown")

    def test_a_check_that_outlives_its_console_holds_up_the_next(self):
        doctor = subprocess.Popen(["sleep", "60"])
        self.addCleanup(lambda: (doctor.kill(), doctor.wait()))
        since = console.worker_owner.process_start(doctor.pid)[0]

        def left(started):
            console._write_private(console._readiness_path(self.trial), {
                "status": "checking", "pid": 2 ** 22 + 12345, "started": "x",
                "step": {"name": "doctor", "pid": doctor.pid, "started": started, "at": console.now()}})
        left(since)
        for attempt in (lambda: console.check(self.trial),
                        lambda: console.start(self.trial, actor="user", via="console", plan=self.plan())):
            with self.assertRaisesRegex(console.Conflict, r"still runs \(ajx doctor, pid \d+\)"):
                attempt()
        self.assertNotIn("check_started", self.kinds())
        self.assertEqual(console.readiness(self.trial)["status"], "checking")
        left("another boot:1")  # the number belongs to somebody else now
        console.other_check(self.trial)
        # An older ajx left it at every close during a check, with its time as started_at.
        console._write_private(console._readiness_path(self.trial), {
            "status": "checking", "pid": doctor.pid, "started_at": "2026-01-01T00:00:00.000Z"})
        console.other_check(self.trial)
        self.assertEqual(console.readiness(self.trial)["status"], "unknown")


class JournalTest(DemoCase):
    def test_cursor_counts_complete_lines_only(self):
        console.record(self.trial, "user", "message", text="one")
        console.record(self.trial, "agent", "note", text="two")
        with open(console.state_dir(self.trial) / "actions.jsonl", "ab") as fh:
            fh.write(b'{"kind": "half-writ')
        entries, cursor = console.read_entries(self.trial)
        self.assertEqual((cursor, [e["n"] for e in entries]), (2, [1, 2]))
        later, _ = console.read_entries(self.trial, 1)
        self.assertEqual([e["text"] for e in later], ["two"])

    def test_wait_wakes_on_a_new_action_and_otherwise_times_out(self):
        _, cursor = console.read_entries(self.trial)
        threading.Timer(0.4, lambda: console.message(self.trial, "why did it fail?")).start()
        began = time.time()
        woke = console.wait(self.trial, cursor, timeout=20)
        self.assertEqual(woke["woke"], "journal")
        self.assertLess(time.time() - began, 10)
        self.assertEqual([m["text"] for m in woke["messages_for_agent"]], ["why did it fail?"])
        quiet = console.wait(self.trial, woke["cursor"], timeout=1)
        self.assertEqual(quiet["woke"], "timeout")
        self.assertEqual(console.presence(self.trial)["state"], "seen")

    def test_a_reply_clears_the_message_for_the_agent(self):
        entry_n = console.read_entries(self.trial)[1] + 1
        console.message(self.trial, "is it done?")
        self.assertEqual(len(console.since(self.trial)["messages_for_agent"]), 1)
        console.note(self.trial, "Yes: verified, three asks.", reply_to=entry_n)
        view = console.since(self.trial)
        self.assertEqual(view["messages_for_agent"], [])
        self.assertIn("Yes: verified, three asks.", [c["text"] for c in view["changes"]])


class TrialInsideItsFixtureTest(DemoCase):
    """The layout `ajx init trials/x --fixture .` writes: the repo is the fixture of the trial inside it. The
    plan covers what a run copies into a workspace, and nothing ajx writes there."""

    def setUp(self):
        super().setUp()
        self.repo = self.tmp / "repo"
        for name, text in {"repo/src/a.txt": "a", "repo/ajx-reports/mine.txt": "mine", "repo/trials/y/trial.toml": "# y",
                           "data/d.txt": "d", "one.txt": "1"}.items():
            self.write(self.tmp / name, text)
        for name, target in {"data": "../data", "one": "../one.txt", "again": "src", "back": "../hop"}.items():
            (self.repo / name).symlink_to(target)
        (self.tmp / "hop").symlink_to("repo/src/a.txt")   # out of the repo and back in
        self.trial.parent.rename(self.repo / "trials" / "x")
        self.trial = self.repo / "trials" / "x" / "trial.toml"
        self.trial.write_text(console.set_value(self.trial.read_text(), "task", "fixture_dir", "../.."))

    @staticmethod
    def write(path, text):
        path.parent.mkdir(parents=True, exist_ok=True)
        path.write_text(text)

    def copied(self):
        """What a run's own copy of the starting files holds now."""
        spec = console.load(self.trial)[0]
        dst = self.tmp / "copy"
        shutil.rmtree(dst, ignore_errors=True)
        shutil.copytree(self.repo, dst, ignore=console.specmod.fixture_filter(spec, dst))
        return {str(p.relative_to(dst)): p.read_bytes() for p in dst.rglob("*") if p.is_file()}

    def test_the_plan_id_changes_exactly_when_the_copy_does(self):
        def plan_of(trial):
            return json.dumps({"trial_file": str(trial)})
        plan, copied = self.plan(), self.copied()
        outcomes = []
        for name, text in {
                "trials/x/ajx-reports/orders-cli/console-demo/runs/demo-r1/events.jsonl": "{}",
                "trials/x/.ajx-console/actions.jsonl": "{}",
                "trials/x/plugins/__pycache__/console_demo.cpython-313.pyc": "cache",
                "trials/y/.ajx-workspaces/abc/out.csv": "1",
                "trials/y/out/matrix-plan.json": plan_of(self.repo / "trials/y/trial.toml"),
                "trials/y/out/runs/r1/state.json": "{}",
                "ci-out/build-1/matrix-plan.json": plan_of(self.trial),
                "src/a.txt": "b", "src/new.txt": "", "ajx-reports/mine.txt": "yours", "trials/x/expected.csv": "other",
                "trials/y/ajx-reports-old/r.txt": "r", "docs/kept/matrix-plan.json": plan_of("/elsewhere/trial.toml"),
                "docs/kept/runs/r1/state.json": "{}", "src/.ajx-console": "a file, not a console's folder",
                "../data/d.txt": "through a link", "../data/sub/new.txt": "through a link", "../one.txt": "2",
                "trials/x/trial.toml": self.trial.read_text() + "# edited\n"}.items():
            with self.subTest(name):
                self.write(self.repo / name, text)
                now, holds = self.plan(), self.copied()
                self.assertEqual(now != plan, holds != copied)
                outcomes.append(now != plan)
                plan, copied = now, holds
        self.assertEqual(outcomes, [False] * 7 + [True] * 12)
        # Two folders in the repo hold the same link text; a way to one of them, outside the repo, is swapped.
        for folder, text in (("v1", "one"), ("v2", "two")):
            self.write(self.repo / folder / "g", text)
            (self.repo / folder / "d").mkdir()
            (self.repo / folder / "d" / "m").symlink_to("../g")
        (self.tmp / "way").symlink_to("repo/v1/d")
        (self.repo / "through").symlink_to("../way")
        plan = self.plan()
        (self.tmp / "way").unlink()
        (self.tmp / "way").symlink_to("repo/v2/d")
        self.assertNotEqual(self.plan(), plan)
        # The way back into the repo is swapped outside it: the copy gets another file.
        plan = self.plan()
        (self.tmp / "hop").unlink()
        (self.tmp / "hop").symlink_to("repo/one")
        self.assertNotEqual(self.plan(), plan)
        plan = self.plan()
        (self.repo / "src/new.txt").unlink()
        self.assertNotEqual(self.plan(), plan)

    def test_only_copied_files_count_toward_the_limit(self):
        for folder, complete in (("trials/x/ajx-reports/orders-cli/console-demo/runs/demo-r1", True), ("src", False)):
            many = self.repo / folder / "many"
            many.mkdir(parents=True)
            for i in range(2001):
                (many / str(i)).touch()
            self.assertEqual(console.plan_info(self.trial, console.load(self.trial)[0])["complete"], complete)
            shutil.rmtree(many)

    def test_runs_and_new_attempts_keep_the_plan(self):
        plan = self.plan()
        console.start(self.trial, actor="agent", via="chat", plan=plan, quote="go", on_launch=self.capture)
        self.assertEqual(self.procs[-1].wait(120), 0)
        self.assertTrue((self.out() / "runs" / "demo-r1" / "state.json").is_file())
        self.assertEqual(self.plan(), plan)
        for mode in ("same-folder", "fresh-folder"):
            with self.subTest(mode):
                console._restart_preflight(self.trial, console.load(self.trial)[0], mode, self.plan())
                console.run_again(self.trial, actor="agent", via="chat", mode=mode, plan=self.plan(), on_launch=self.capture)
                self.assertEqual(self.procs[-1].wait(120), 0)


class PlanTest(DemoCase):
    def test_plan_covers_the_trial_file_prompt_and_starting_files(self):
        spec = console.load(self.trial)[0]
        first = console.plan_sha(self.trial, spec)
        (self.trial.parent / "fixture" / "orders.json").write_text("[]\n")
        second = console.plan_sha(self.trial, spec)
        (self.trial.parent / "task-prompt.md").write_text("Convert the orders.\n")
        third = console.plan_sha(self.trial, spec)
        self.assertEqual(len({first, second, third}), 3)

    def test_the_plan_id_of_ordinary_starting_files_is_unchanged(self):
        """Approvals made by an earlier version hold: this id was computed by it."""
        fixture = self.tmp / "plain"
        for name, text in {"a/b.txt": "ab", "a-c.txt": "a-c", "a.txt": "a", ".hidden": "h", "z/__pycache__/x.pyc": "cache",
                           ".ajx-console/actions.jsonl": "{}"}.items():
            (fixture / name).parent.mkdir(parents=True, exist_ok=True)
            (fixture / name).write_text(text)
        (fixture / "link-to-a").symlink_to("a.txt")
        self.trial.write_text(console.set_value(self.trial.read_text(), "task", "fixture_dir", str(fixture)))
        ignore = console.specmod.fixture_leaves_out(console.load(self.trial)[0])
        self.assertEqual(console._tree_digest(fixture, ignore), (
            "057ea726818052b71d688ec1ebec6a29be8a4d87aa79c5eaa97c44afde037d09", True))

    def test_an_approval_goes_stale_when_the_task_changes(self):
        snap = console.snapshot(self.trial)
        console.record(self.trial, "user", "approved", plan=snap["plan"]["sha"], via="console")
        self.assertEqual(console.snapshot(self.trial)["plan"]["approval"]["state"], "valid")
        console.save_prompt(self.trial, "Convert orders.json to out.csv.\n", snap["trial"]["prompt"]["sha256"])
        self.assertEqual(console.snapshot(self.trial)["plan"]["approval"]["state"], "stale")

    def test_a_plan_id_prefix_is_accepted_and_a_wrong_one_explained(self):
        plan = console.snapshot(self.trial)["plan"]["sha"]
        console.preflight_start(self.trial, plan[:12])
        with self.assertRaisesRegex(console.Conflict, "plan mismatch: you passed 000000000000, the current plan is " + plan[:12]):
            console.preflight_start(self.trial, "000000000000")

    def test_the_plan_covers_trial_plugins_but_not_their_caches(self):
        first = console.plan_sha(self.trial, console.load(self.trial)[0])
        cache = self.trial.parent / "plugins" / "__pycache__"
        cache.mkdir(exist_ok=True)
        (cache / "x.pyc").write_bytes(b"cache")
        self.assertEqual(console.plan_sha(self.trial, console.load(self.trial)[0]), first)
        plugin = self.trial.parent / "plugins" / "console_demo.py"
        plugin.write_text(plugin.read_text() + "\n# edited\n")
        self.assertNotEqual(console.plan_sha(self.trial, console.load(self.trial)[0]), first)

    def test_a_start_request_nothing_followed_does_not_stay_starting(self):
        line = json.dumps({"at": "2026-01-01T10:00:00Z", "actor": "user", "kind": "start_requested"}) + "\n"
        with open(console.state_dir(self.trial) / "actions.jsonl", "a") as fh:
            fh.write(line)
        self.assertEqual(console.snapshot(self.trial)["process"]["state"], "idle")

    def test_prompt_lint_flags_hints_without_blocking(self):
        found = console.lint_prompt("This is a test for AJX; there is a known bug, so find a workaround.")
        self.assertEqual({f["why"] for f in found},
                         {"names AJX", "tells the worker it is observed", "mentions an expected problem", "suggests a workaround"})
        self.assertEqual(console.lint_prompt("Convert the three orders to CSV."), [])


class EditTest(DemoCase):
    SAMPLE = '\n'.join([
        "[trial]", 'id = "x"', "timeout_seconds = 60   # keep this note", "# max_budget_usd = 5   # example", "",
        "[[cells]]", 'id = "a"', 'harness = "fake"', "", "[[cells]]", 'id = "b"', 'harness = "fake"', '# model = "m"', "",
        "[reporter]", 'harness = "fake"', ""])

    def test_the_demo_copy_keeps_its_workspaces_in_its_own_folder(self):
        for force in (False, True):
            trial = console.copy_demo(self.tmp / "my demo", force=force)
            self.assertEqual(specmod.load(trial, readiness=False)["trial"]["workspace_root"],
                             str(self.tmp / "my demo" / ".ajx-workspaces"))

    def test_run_again_in_the_project_is_refused_before_anything_stops(self):
        (self.tmp / ".git").mkdir()
        self.trial.write_text(console.set_value(self.trial.read_text(), "trial", "workspace_root", str(self.tmp / "ws")))
        plan = console.plan_info(self.trial, console.load(self.trial)[0])["sha"]
        for mode in console.AGAIN_MODES:
            with self.assertRaisesRegex(console.ConsoleError, "is inside the git repository"):
                console._again_preflight(self.trial, mode, plan)

    def test_run_again_without_a_variable_of_the_sign_in_is_refused_before_anything_stops(self):
        self.trial.write_text(self.trial.read_text().replace("[[cells]]\n", '[[cells]]\nauth = "k"\n', 1)
                              + '\n[auth.k]\ntype = "inherit"\nenv = { ACCOUNT = "${AJX_T_NOT_SET}" }\n')
        plan = console.plan_info(self.trial, console.load(self.trial)[0])["sha"]
        for mode in console.AGAIN_MODES:
            with self.assertRaisesRegex(console.ConsoleError, "auth k has no value for AJX_T_NOT_SET"):
                console._again_preflight(self.trial, mode, plan)

    def test_set_value_keeps_comments_and_replaces_commented_examples(self):
        text = console.set_value(self.SAMPLE, "trial", "timeout_seconds", 120)
        self.assertIn("timeout_seconds = 120  # keep this note", text)
        text = console.set_value(text, "trial", "max_budget_usd", 2.5)
        self.assertIn("max_budget_usd = 2.5  # example\n", text)
        self.assertNotIn("# max_budget_usd", text)
        text = console.set_value(text, "cells", "model", "big-model", index=1)
        self.assertIn('id = "b"\nharness = "fake"\nmodel = "big-model"', text)
        self.assertNotIn('# model = "m"', text)
        text = console.set_value(text, "cells", "model", None, index=1)
        self.assertNotIn("big-model", text)
        text = console.set_value(text, "reporter", "model", "small")
        self.assertIn('[reporter]\nharness = "fake"\nmodel = "small"', text)

    def test_set_value_refuses_what_it_cannot_edit_safely(self):
        with self.assertRaises(console.ConsoleError):
            console.set_value('trial = { id = "x" }\n', "trial", "repetitions", 2)
        with self.assertRaises(console.ConsoleError):
            console.set_value(self.SAMPLE, "cells", "model", "m", index=5)

    def test_settings_are_validated_saved_and_conflicts_refused(self):
        base = sha256_bytes(self.trial.read_bytes())
        console.save_settings(self.trial, {"timeout_minutes": 2, "repetitions": 3}, base)
        spec = console.load(self.trial)[0]
        self.assertEqual((spec["trial"]["timeout_seconds"], spec["trial"]["repetitions"]), (120, 3))
        self.assertIn("settings_changed", self.kinds())
        with self.assertRaises(console.Conflict):
            console.save_settings(self.trial, {"repetitions": 1}, base)
        before = self.trial.read_bytes()
        with self.assertRaises(console.ConsoleError):
            console.save_settings(self.trial, {"repetitions": 0}, sha256_bytes(before))
        self.assertEqual(self.trial.read_bytes(), before)

    def test_an_edit_that_ajx_cannot_load_is_not_saved(self):
        before = self.trial.read_text()
        broken = before.replace('harness = "console-demo"\n\n[[cells]]', 'harness = "no-such-agent"\n\n[[cells]]')
        self.assertNotEqual(broken, before)
        with self.assertRaises(console.ConsoleError):
            console.save_trial_text(self.trial, broken, sha256_bytes(before.encode()))
        self.assertEqual(self.trial.read_text(), before)
        console.save_trial_text(self.trial, before.replace("timeout_seconds = 300", "timeout_seconds = 240"),
                                sha256_bytes(before.encode()))
        self.assertEqual(console.load(self.trial)[0]["trial"]["timeout_seconds"], 240)

    def test_the_task_is_locked_once_the_output_folder_holds_attempts(self):
        out = self.out()
        write_json(out / "runs" / "demo-r1" / "state.json", {"stages": {"prepare": {"status": "done"}}})
        prompt = self.trial.parent / "task-prompt.md"
        with self.assertRaisesRegex(console.ConsoleError, "fresh output folder"):
            console.save_prompt(self.trial, "Something else.\n", sha256_bytes(prompt.read_bytes()))
        result = console.fresh_output(self.trial, sha256_bytes(self.trial.read_bytes()))
        self.assertNotEqual(console.output_dir(self.trial, console.load(self.trial)[0]), out)
        self.assertTrue(result["output_dir"].startswith("ajx-reports/"))
        console.save_prompt(self.trial, "Something else.\n", sha256_bytes(prompt.read_bytes()))
        self.assertEqual(prompt.read_text(), "Something else.\n")


class SnapshotTest(DemoCase):
    def _state(self, stages, **extra):
        marks = {name: {"status": status, "at": "2026-01-01T10:00:00Z"} for name, status in stages.items()}
        write_json(self.out() / "runs" / "demo-r1" / "state.json", {"stages": marks, **extra})
        if not (self.out() / "matrix-plan.json").exists():  # as `ajx run` records before any attempt
            write_json(self.out() / "matrix-plan.json", {"task_inputs": runner.task_inputs(console.load(self.trial)[0])})

    def test_a_run_in_reporting_shows_its_stage_cleanup_and_pending_asks(self):
        done = ("prepare", "execute", "verify", "teardown", "normalize", "narrate", "release")
        self._state({**{s: "done" for s in done}, "extract": "running"}, teardown={"status": "failed"})
        write_json(self.out() / "runs" / "demo-r1" / "verify.json",
                   {"outcome": "partial", "passed": 1, "total": 2, "checks": [{"name": "a", "passed": True}]})
        snap = console.snapshot(self.trial)
        run = snap["runs"][0]
        self.assertEqual((run["current"], run["asks"]["status"], run["verify"]["outcome"]), ("extract", "generating", "partial"))
        self.assertEqual([r["stages"] for r in run["recovery"]], ["teardown,render"])
        self.assertEqual((snap["output"]["started"], snap["output"]["complete"], snap["output"]["resumable"]), (1, 0, True))
        self.assertIn("fresh output folder", snap["locks"]["prompt"])

    def test_a_fresh_folder_keeps_naming_the_cleanup_it_leaves(self):
        done = {s: "done" for s in ("prepare", "execute", "verify", "teardown", "render")}
        self._state(done, teardown={"status": "failed", "failed": [0]})
        old, logs = self.out(), console.state_dir(self.trial) / "logs"
        logs.mkdir()
        (logs / "a.log").write_text("the run\n")
        n = console.record(self.trial, "user", "job_started", job="run", pid=self._gone(), log="a.log")["n"]
        console.record(self.trial, "console", "job_finished", job_n=n, exit_code=1)
        self.assertIn(f"the cleanup of demo-r1 in {old}. Why, and how to finish it: ajx status {old}", console.left_says(self.trial))
        console.fresh_output(self.trial, sha256_bytes(self.trial.read_bytes()))
        (left,) = console.snapshot(self.trial)["left_cleanups"]
        self.assertEqual((left["dir"], [a["id"] for a in left["attempts"]]), (str(old), ["demo-r1"]))
        self.assertIn(f" --output {old} --runs demo-r1 --stages teardown,render", left["attempts"][0]["command"])
        self.assertTrue((logs / "a.log").read_text().endswith(f"ajx status {old}\n"))
        state = json.loads((old / "runs" / "demo-r1" / "state.json").read_text())
        for key, value in (("teardown", {"status": ["odd"]}), ("still_running", 7), ("environment_cleanup", {"error": 7}), ("teardown", {"status": "failed", "owed": 7})):
            write_json(old / "runs" / "demo-r1" / "state.json", {**state, "environment": {"name": "box"}, key: value})
            console.snapshot(self.trial)   # a damaged record of a folder that was left never stops the page
        write_json(old / "runs" / "demo-r1" / "state.json", {**state, "teardown": {"status": "ok"}})
        self.assertEqual(console.snapshot(self.trial)["left_cleanups"], [])

    @staticmethod
    def _gone():
        proc = subprocess.Popen(["/bin/sh", "-c", "exit 0"])
        proc.wait()
        return proc.pid

    def test_a_changed_task_cannot_resume_an_output_folder(self):
        self._state({"prepare": "done", "execute": "done", "render": "done"})
        write_json(self.out() / "matrix-plan.json", {"task_prompt_sha256": "0" * 64, "order": ["demo-r1"]})
        snap = console.snapshot(self.trial)
        self.assertEqual(snap["output"]["blocker_kind"], "changed")
        with self.assertRaisesRegex(console.ConsoleError, "different task prompt"):
            console.preflight_start(self.trial, self.plan())

    def test_a_refused_start_is_not_a_finished_run(self):
        why = "ajx did not write /o/index.html and will not replace it: use another output folder or file path, or move it away"
        logs = console.state_dir(self.trial) / "logs"
        logs.mkdir(parents=True, exist_ok=True)
        touched = "[10:00:00] [demo-r1] stage prepare: running\n"
        for log, code, want in (
                (f"trial file error: {why}\n", None, f"did not start: {why}"),
                (f"trial file error: {why}\n", 2, f"did not start: {why}"),
                ("Traceback (most recent call last):\n  File x\nOSError: no room\n", None, "did not start: OSError: no room"),
                ("trial file error\n", 2, "did not start: ajx refused it (see the log)"),
                (f"trial file error: demo-r1: put them back:\n  mkdir /a && cp -a {'/long' * 800} /a\nthen go on\n", 2,
                 f"did not start: demo-r1: put them back:\n  mkdir /a && cp -a {'/long' * 800} /a\nthen go on"),
                ("locked: old words\n" + touched + "all ok\n", None, "finished"),
                (touched + "x\n" * 20000 + f"trial file error: {why}\n", 2, f"ended with an error: {why}"),
                (touched + "all ok\n", None, "finished"), ("", None, "finished"),
                (touched + "Traceback (most recent call last):\nValueError: x\ndemo-r1  ok  succeeded\n", None, "finished"),
                (touched + "locked: printed by a tool\n", 0, "finished"),
                (touched + "ajx: interrupted. Captured evidence is kept\n", 130, "was stopped; the evidence so far is kept")):
            (logs / "r.log").write_text(log)
            self.assertEqual(console._job_summary(self.trial, "run", code, "r.log"), want)
        long = "did not start: " + "x" * 5000   # the agent reads it whole
        console.record(self.trial, "console", "job_finished", job="stages", summary=long)
        self.assertIn(long, json.dumps(console.since(self.trial, touch=False)["changes"]))
        page = self.out() / "index.html"
        page.parent.mkdir(parents=True, exist_ok=True)
        page.write_text("mine")
        with self.assertRaisesRegex(console.ConsoleError, "ajx did not write .*index.html"):   # before anything is launched
            console.start(self.trial, actor="user", via="page", plan=self.plan())
        with self.assertRaisesRegex(console.ConsoleError, "ajx did not write"):
            console.preflight_chat_start(self.trial, self.plan())
        entries = console.read_entries(self.trial)[0]
        self.assertFalse([e for e in entries if e["kind"] in ("job_started", "check_started")])
        self.assertEqual([(e["actor"], str(page) in e["reason"]) for e in entries if e["kind"] == "start_blocked"],
                         [("user", True), ("agent", True)])
        # Run again in this folder is refused before the trial file is edited, Restart before the run is stopped.
        text = self.trial.read_text()
        with self.assertRaisesRegex(console.ConsoleError, "ajx did not write"):
            console.run_again(self.trial, actor="user", via="page", mode="same-folder", plan=self.plan())
        self.assertEqual(self.trial.read_text(), text)
        spec = console.load(self.trial)[0]
        with self.assertRaisesRegex(console.ConsoleError, "the run goes on: ajx did not write"):
            console._restart_preflight(self.trial, spec, "same-folder", self.plan())
        console._restart_preflight(self.trial, spec, "fresh-folder", self.plan())   # is not held up
        # So is a folder that the attempt asked for would find under its name.
        page.unlink()
        (self.out() / "runs/demo-r2").mkdir(parents=True)
        (self.out() / "runs/demo-r2/notes.txt").write_text("mine")
        with self.assertRaisesRegex(console.ConsoleError, "demo-r2: state.json is missing"):
            console._restart_preflight(self.trial, spec, "same-folder", self.plan())

    def test_changed_checks_or_unrecorded_inputs_block_the_output_folder(self):
        """The runner refuses such a folder, so the console must not offer or start an attempt in it."""
        self._state({"prepare": "done", "execute": "done", "render": "done"})
        self.trial.write_text(self.trial.read_text().replace('run = "cmp', 'run = "false && cmp', 1))
        for case, words in (("changed", "checks"), ("unrecorded", "no record of the checks")):
            if case == "unrecorded":
                write_json(self.out() / "matrix-plan.json", {"order": ["demo-r1"]})
            before = self.trial.read_text()
            output = console.snapshot(self.trial)["output"]
            self.assertEqual(output["blocker_kind"], "changed", case)
            self.assertIn(words, output["blocker"])
            self.assertIn("fresh output folder", output["blocker"])
            with self.assertRaisesRegex(console.ConsoleError, words):
                console.run_again(self.trial, actor="user", via="console", mode="same-folder",
                                  plan=console.plan_sha(self.trial, console.load(self.trial)[0]))
            self.assertEqual(self.trial.read_text(), before, case)

    def test_a_changed_file_blocks_the_output_folder(self):
        """A file that a check can read changed since: the same block, with the file's name."""
        self._state({"prepare": "done", "execute": "done", "render": "done"})
        spec = console.load(self.trial)[0]
        write_json(self.out() / "matrix-plan.json", {"task_prompt_sha256": spec["task"]["prompt_sha256"], "order": ["demo-r1"],
                                                      "task_inputs": runner.task_inputs(spec)})
        os.utime(self.trial.parent / "expected.csv", (1, 1))   # there before this process began
        console.inputfiles.check(spec).save(spec)
        record = self.out() / console.inputfiles.INPUTS_FILE   # as a run writes it that made the attempts
        write_json(record, {k: v for k, v in json.loads(record.read_text()).items() if k != "adopted_at"})
        write_json(self.out() / "runs" / "demo-r1" / "verify.json", {"window": {"start": console.now(), "end": console.now()}})
        time.sleep(0.05)   # the file changes after the check, by the clock of the disk too
        self.assertEqual(console.snapshot(self.trial)["output"]["blocker_kind"], "complete")
        (self.trial.parent / "expected.csv").write_text("NEVER\n")
        console._INPUTS.clear()   # the page would see it a moment later
        output = console.snapshot(self.trial)["output"]
        self.assertEqual(output["blocker_kind"], "changed")
        self.assertIn("expected.csv (changed)", output["blocker"])
        with self.assertRaisesRegex(console.ConsoleError, "expected.csv"):
            console.run_again(self.trial, actor="user", via="console", mode="same-folder",
                              plan=console.plan_sha(self.trial, spec))

    def test_a_finished_output_offers_another_attempt(self):
        self._state({"prepare": "done", "execute": "done", "render": "done"})
        spec = console.load(self.trial)[0]
        write_json(self.out() / "matrix-plan.json", {"task_prompt_sha256": spec["task"]["prompt_sha256"], "order": ["demo-r1"],
                                                      "task_inputs": runner.task_inputs(spec)})
        self.assertEqual(console.snapshot(self.trial)["output"]["blocker_kind"], "complete")
        console.add_attempt(self.trial, sha256_bytes(self.trial.read_bytes()))
        snap = console.snapshot(self.trial)
        self.assertEqual((snap["output"]["blocker"], snap["output"]["planned"], snap["output"]["resumable"]), (None, 2, True))


class ServerCase(DemoCase):
    def setUp(self):
        super().setUp()
        self.httpd, self.app, self.info = console.make_server(self.trial)
        self.thread = threading.Thread(target=self.httpd.serve_forever, kwargs={"poll_interval": 0.1}, daemon=True)
        self.thread.start()

    def tearDown(self):
        _until(lambda: not self.app.checking.is_set(), 120)  # background starts finish before cleanup
        self.httpd.shutdown()
        self.httpd.server_close()
        for proc in list(self.app.children.values()):
            self.procs.append(proc)
        super().tearDown()

    def request(self, path, body=None, token=True, headers=None):
        hdrs = {"X-AJX-Token": self.info["token"]} if token else {}
        hdrs.update(headers or {})
        data = None
        if body is not None:
            data = json.dumps(body).encode()
            hdrs["Content-Type"] = "application/json"
        req = urllib.request.Request(f"http://127.0.0.1:{self.info['port']}{path}", data=data, headers=hdrs,
                                     method="POST" if body is not None else "GET")
        try:
            with urllib.request.urlopen(req, timeout=20) as res:
                return res.status, res.headers, res.read()
        except urllib.error.HTTPError as exc:
            with exc:
                return exc.code, exc.headers, exc.read()

    def state(self):
        status, _, raw = self.request("/api/state")
        self.assertEqual(status, 200)
        return json.loads(raw)


class PlanApiTest(ServerCase):
    def test_preview_and_save_go_through_the_api_with_the_key(self):
        model = self.state()["plan_model"]
        model["run"]["minutes"] = 3
        status, _, raw = self.request("/api/plan/preview", {"model": model})
        self.assertEqual(status, 200)
        view = json.loads(raw)
        self.assertIn("+timeout_seconds = 180", view["diff"])
        status, _, _ = self.request("/api/plan/save", {"model": model}, token=False)
        self.assertEqual(status, 403)
        status, _, raw = self.request("/api/plan/save", {"model": model, "base": sha256_bytes(self.trial.read_bytes())})
        self.assertEqual(status, 200, raw)
        self.assertEqual(console.load(self.trial)[0]["trial"]["timeout_seconds"], 180)
        self.assertIn("plan_changed", self.kinds())
        status, _, raw = self.request("/api/plan/save", {"model": model, "base": "0" * 64})
        self.assertEqual(status, 409)
        model["workers"][0]["model"] = "has space"
        status, _, raw = self.request("/api/plan/preview", {"model": model})
        self.assertEqual((status, "not a model name" in json.loads(raw)["problems"][0]), (200, True))
        status, _, raw = self.request("/api/plan/preview", {"model": {"workers": "x"}})
        self.assertEqual((status, "incomplete" in json.loads(raw)["problems"][0]), (200, True))

    def test_worker_files_are_served_from_inside_the_workspace_only(self):
        ws = self.tmp / "ws" / "attempt"
        (ws / "sub").mkdir(parents=True)
        (ws / "out.csv").write_text("id\n1\n")
        (ws / 'we"ird;name\u00e9.bin').write_bytes(b"\xff\xfe\x00")
        (self.tmp / "secret.txt").write_text("not for the page")
        (ws / "link.txt").symlink_to(self.tmp / "secret.txt")
        (ws / "sub" / "deep.txt").write_text("deep")
        write_json(self.out() / "runs" / "demo-r1" / "state.json", {"paths": {"workspace": str(ws)}, "stages": {}})
        status, headers, raw = self.request("/workspace/demo-r1/out.csv")
        self.assertEqual((status, raw), (200, b"id\n1\n"))
        self.assertTrue(headers["Content-Type"].startswith("text/plain"))
        for bad in ("/workspace/demo-r1/link.txt", "/workspace/demo-r1/..%2F..%2Fsecret.txt",
                    "/workspace/demo-r1/../../secret.txt", "/workspace/..%2Fdemo-r1/out.csv", "/workspace/demo-r1/"):
            self.assertEqual(self.request(bad)[0], 404, bad)
        status, headers, _ = self.request("/workspace/demo-r1/" + urllib.parse.quote('we"ird;name\u00e9.bin'))
        self.assertEqual(status, 200)
        self.assertEqual(headers["Content-Disposition"], "attachment; filename*=UTF-8''we%22ird%3Bname%C3%A9.bin")
        self.assertEqual(self.request("/workspace/demo-r1/out.csv", token=False)[0], 403)
        (ws / "euros.txt").write_text("\u20ac" * 700_000)  # 2.1 MB: the 2 MB cut splits a character
        status, headers, raw = self.request("/workspace/demo-r1/euros.txt")
        self.assertEqual(status, 200)
        self.assertTrue(headers["Content-Type"].startswith("text/plain"))
        self.assertEqual(headers["Content-Security-Policy"], "sandbox")
        self.assertEqual(len(raw) % 3, 0)
        (ws / "euros.txt").unlink()
        files, truncated = console._outputs(self.out() / "runs" / "demo-r1", {"paths": {"workspace": str(ws)}})
        self.assertEqual([o["path"] for o in files], ["out.csv", 'we"ird;name\u00e9.bin', "sub/deep.txt"])
        self.assertFalse(truncated)
        fixture = self.out() / "start"
        (fixture / "sub").mkdir(parents=True)
        (fixture / "out.csv").write_bytes(b"id\n1\n")         # unchanged copy of a starting file
        (fixture / "sub" / "deep.txt").write_text("before")      # the worker changed it
        files, _ = console._outputs(self.out() / "runs" / "demo-r1", {"paths": {"workspace": str(ws)}}, fixture=fixture)
        self.assertEqual({o["path"]: o["starting_file"] for o in files},
                         {"out.csv": True, 'we"ird;name\u00e9.bin': False, "sub/deep.txt": False})
        self.assertEqual(console._outputs(self.out() / "runs" / "demo-r1", {"paths": {"workspace": str(ws)}}, limit=2)[1], True)


class ServerTest(ServerCase):
    def test_actions_need_the_key_and_a_local_host_name(self):
        status, headers, _ = self.request("/", token=False)
        self.assertEqual(status, 200)
        self.assertIn("script-src 'self'", headers["Content-Security-Policy"])
        self.assertEqual(self.request("/api/state", token=False)[0], 403)
        self.assertEqual(self.request("/api/state", headers={"Host": f"attacker.example:{self.info['port']}"})[0], 403)
        self.assertEqual(self.state()["trial"]["id"], "console-demo")
        _, headers, _ = self.request("/api/session", {})
        self.assertIn("SameSite=Lax", headers["Set-Cookie"])
        self.assertIn("HttpOnly", headers["Set-Cookie"])
        self.assertEqual(self.request("/api/message", {"text": "hi"})[0], 200)

    def test_the_cookie_opens_files_and_nothing_else(self):
        """A browser sends the console's cookie to every server on 127.0.0.1 that the person visits, so
        whoever reads it there must not be able to act with it."""
        key = self.info["token"]
        status, headers, body = self.request("/api/session", {})
        self.assertEqual((status, key.encode() in body), (200, False))
        cookie = headers["Set-Cookie"].split(";")[0]
        name, _, value = cookie.partition("=")
        self.assertEqual(name, f"ajx_console_{self.info['port']}")
        self.assertTrue(value and value != key, "the cookie must hold a value of its own")
        report = self.out() / "runs" / "demo-r1" / "report.html"
        report.parent.mkdir(parents=True)
        report.write_text("<p>report</p>")
        self.assertEqual(self.request("/files/runs/demo-r1/report.html", token=False, headers={"Cookie": cookie})[::2],
                         (200, b"<p>report</p>"))
        before = self.trial.read_bytes()
        for hdrs in ({"Cookie": cookie}, {"X-AJX-Token": value}, {"Cookie": cookie, "X-AJX-Token": value}):
            for path in ("session", "ticket", "check", "start", "stop", "again", "restart", "shutdown", "stages", "report",
                         "export", "plan/preview", "plan/save", "prompt", "settings", "trial-text", "fresh-output",
                         "add-attempt", "message"):
                status, _, _ = self.request("/api/" + path, {"text": "x"}, token=False, headers=hdrs)
                self.assertEqual(status, 403, path)
            for path in ("ping", "state", "trial-text"):
                self.assertEqual(self.request("/api/" + path, token=False, headers=hdrs)[0], 403, path)
        self.assertEqual(self.request("/api/session", {"ticket": value}, token=False)[0], 410)
        self.assertEqual(self.trial.read_bytes(), before)
        # A file can hold a key: this console's anywhere, or another's in its record and its link (a trial
        # made in a worker's workspace has a console of its own). The page's own links open it without the key.
        other = "k" * 31 + "-"
        write_json(report.with_name("state.json"), {"paths": {"workspace": str(report.parent)}})
        folder, logs = report.with_name("t") / ".ajx-console", console.state_dir(self.trial) / "logs"
        for d in (folder, logs):
            d.mkdir(parents=True, exist_ok=True)
        write_json(folder / "server.json", {"token": other, "url": f"http://127.0.0.1:1/#token={other}"})
        report.with_name("copy.txt").write_text(f'x{key}x {{\\"token\\": \\"{other}\\"}} &quot;token&quot;: &quot;{other}&quot; '
                                                f"#token={other}&tab=results \\&quot;token\\&quot;: \\&quot;{other}\\&quot; {{'token': '{other}'}} "
                                                f"&#x27;token&#x27;: &#x27;{other}&#x27; X-AJX-Token: {other} _http://x/#token={other}_ "
                                                f"#token={other}")
        report.with_name("plain.txt").write_text(f'{{"token": "short", "x": "{other}"}} #token={other}{other}')
        (logs / "1.log").write_text(f"AJX Console: http://127.0.0.1:1/#token={other}\n")
        for path in ("/files/runs/demo-r1/t/.ajx-console/server.json", "/workspace/demo-r1/t/.ajx-console/server.json",
                     "/files/runs/demo-r1/copy.txt", "/workspace/demo-r1/copy.txt", "/logs/1.log"):
            status, _, raw = self.request(path, token=False, headers={"Cookie": cookie})
            self.assertEqual((status, key.encode() in raw, other.encode() in raw, b"(key hidden)" in raw),
                             (200, False, False, True), path)
            self.assertNotIn(b"(key hidden)", self.request(path)[2], path)
        self.assertNotIn(b"hidden", self.request("/workspace/demo-r1/plain.txt", token=False, headers={"Cookie": cookie})[2])

    def test_a_one_time_link_opens_the_page_once(self):
        key = self.info["token"]
        link = console._browser_link(self.info)
        ticket = link.partition("/#ticket=")[2]
        self.assertTrue(ticket and key not in link, "the browser's link must carry a ticket and not the key")
        self.assertEqual(self.request("/api/state", token=False, headers={"X-AJX-Token": ticket})[0], 403)
        status, headers, raw = self.request("/api/session", {"ticket": ticket}, token=False)
        self.assertEqual((status, json.loads(raw)["token"] == key, bool(headers["Set-Cookie"])), (200, True, True))
        status, _, raw = self.request("/api/session", {"ticket": ticket}, token=False)
        self.assertEqual((status, key.encode() in raw), (410, False))
        # A tab that has the key already stays in, whatever its link says.
        self.assertEqual(self.request("/api/session", {"ticket": ticket})[0], 200)
        old = self.app.new_ticket()
        self.app.tickets[old] = time.monotonic() - 1
        self.assertEqual(self.request("/api/session", {"ticket": old}, token=False)[0], 410)
        for bad in (None, "", 1, [], {}):
            self.assertEqual(self.request("/api/session", {"ticket": bad}, token=False)[0], 403, bad)
        # An older console knows no tickets: no link, rather than one with the key.
        self.assertIsNone(console._browser_link({**self.info, "token": "not-its-key"}))

    def test_files_are_served_only_from_the_output_folder(self):
        report = self.out() / "runs" / "demo-r1" / "report.html"
        report.parent.mkdir(parents=True)
        report.write_text("<p>report</p>")
        self.assertEqual(self.request("/files/runs/demo-r1/report.html")[2], b"<p>report</p>")
        self.assertEqual(self.request("/files/%2e%2e/%2e%2e/%2e%2e/trial.toml")[0], 404)
        self.assertEqual(self.request("/files/runs/demo-r1/state.unknown")[0], 404)

    def test_reports_run_sandboxed_and_bad_requests_get_400(self):
        report = self.out() / "runs" / "demo-r1" / "report.html"
        report.parent.mkdir(parents=True)
        report.write_text("<p>report</p>")
        _, headers, _ = self.request("/files/runs/demo-r1/report.html")
        self.assertTrue(headers["Content-Security-Policy"].startswith("sandbox "))
        req = urllib.request.Request(f"http://127.0.0.1:{self.info['port']}/api/message", data=b"{not json",
                                     headers={"X-AJX-Token": self.info["token"], "Content-Type": "application/json"})
        with self.assertRaises(urllib.error.HTTPError) as caught:
            urllib.request.urlopen(req, timeout=10)
        with caught.exception as exc:
            self.assertEqual(exc.code, 400)

    def test_a_start_for_a_plan_the_user_did_not_see_is_refused(self):
        status, _, raw = self.request("/api/start", {"plan": "0" * 64})
        self.assertEqual(status, 409)
        self.assertIn("plan mismatch", json.loads(raw)["error"])
        self.assertNotIn("job_started", self.kinds())


class FinishedDemoTest(DemoCase):
    pace = "1"   # about half a minute of pauses if finish() kept them

    def test_finish_runs_the_demo_to_the_end_without_pauses_or_a_person(self):
        from ajx import demo
        began = time.monotonic()
        out = demo.finish(self.trial)
        self.assertLess(time.monotonic() - began, 15)
        self.assertEqual(os.environ["AJX_DEMO_PACE"], "1")
        self.assertEqual(read_json(out / "runs" / "demo-r1" / "run.json")["task_outcome_verified"], "succeeded")
        for name in ("index.html", "runs/demo-r1/report.html", "runs/demo-r1/asks.md", "runs/demo-r1/journey.md"):
            self.assertTrue((out / name).is_file(), name)
        view = console.since(self.trial)
        self.assertTrue(view["headline"].startswith("1 of 1 attempts finished; demo-r1: succeeded"), view["headline"])

    def test_finish_refuses_to_call_an_unclean_run_finished(self):
        from ajx import demo
        out = demo.finish(self.trial)
        state = out / "runs" / "demo-r1" / "state.json"
        data = read_json(state)
        data["stages"]["verify"]["status"] = "interrupted"
        write_json(state, data)
        with self.assertRaisesRegex(console.ConsoleError, r"did not finish cleanly \(demo-r1: verify interrupted\)"):
            demo.finish(self.trial)
        fake = self.tmp / "fakebin"
        fake.mkdir()
        (fake / "cmp").write_text("#!/bin/sh\nexit 1\n")
        (fake / "cmp").chmod(0o755)
        other = console.copy_demo(self.tmp / "other")
        other.write_text(console.set_value(other.read_text(), "trial", "workspace_root", str(self.tmp / "ws")))
        with mock.patch.dict(os.environ, {"PATH": f"{fake}{os.pathsep}{os.environ['PATH']}"}), \
                self.assertRaisesRegex(console.ConsoleError, r"did not finish cleanly \(demo-r1: verified failed\)"):
            demo.finish(other)

    def test_finish_stops_cleanly_on_sigterm_like_ajx_run(self):
        fake, marker = self.tmp / "slowbin", self.tmp / "verify-started"
        fake.mkdir()
        (fake / "cmp").write_text(f"#!/bin/sh\ntouch '{marker}'\nsleep 20\n")
        (fake / "cmp").chmod(0o755)
        proc = subprocess.Popen([sys.executable, "-I", str(AJX), "console", "demo", str(self.tmp / "term"),
                                 "--finished", "--no-open"], stdout=subprocess.PIPE, stderr=subprocess.PIPE, text=True,
                                env={**os.environ, "PATH": f"{fake}{os.pathsep}{os.environ['PATH']}"})
        self.procs.append(proc)
        self.assertTrue(_until(marker.exists, 60))
        proc.send_signal(signal.SIGTERM)
        _, err = proc.communicate(timeout=60)
        self.assertEqual(proc.returncode, 130, err)
        self.assertIn("ajx: interrupted", err)
        self.assertFalse((self.tmp / "term" / "ajx-reports" / "orders-cli" / "console-demo" / ".lock").exists())

    def test_console_demo_finished_flag_runs_before_it_opens(self):
        cli = _cli()
        dest, out, seen = self.tmp / "cli-demo", io.StringIO(), []
        with mock.patch.object(cli.consolemod, "open_console",
                               side_effect=lambda trial, **_: seen.append(
                                   (Path(trial).parent / "ajx-reports").is_dir()) or {"url": "u", "pid": 1}), \
             mock.patch.object(cli.consolemod, "list_consoles", return_value=[]), contextlib.redirect_stdout(out):
            self.assertEqual(cli.main(["console", "demo", str(dest), "--finished", "--no-open"]), 0)
        self.assertEqual(seen, [True])
        reports = dest / "ajx-reports" / "orders-cli" / "console-demo"
        self.assertIn(f"Ran it to the end without pauses. Reports: {reports / 'index.html'}\n", out.getvalue())
        self.assertTrue((reports / "runs" / "demo-r1" / "report.html").is_file())


class DemoRunTest(ServerCase):
    def test_start_in_the_console_checks_approves_runs_and_reports(self):
        plan = self.state()["plan"]["sha"]
        self.assertEqual(self.request("/api/start", {"plan": plan})[0], 202)
        def ended():  # the command is gone a moment before its end is written down
            s = self.state()
            written = any(e["kind"] == "job_finished" for e in console.read_entries(self.trial)[0])
            return s if s["process"]["state"] == "idle" and s["runs"][0]["complete"] and written else None
        snap = _until(ended, 120)
        run = snap["runs"][0]
        self.assertEqual(run["verify"]["outcome"], "succeeded")
        self.assertEqual((run["asks"]["status"], run["asks"]["count"]), ("ready", 3))
        self.assertEqual(run["review_status"], "ready")
        self.assertIn("report", run["links"])
        entries = console.read_entries(self.trial)[0]
        kinds = [e["kind"] for e in entries]
        for kind in ("start_requested", "checked", "approved", "job_started", "job_finished"):
            self.assertIn(kind, kinds)
        self.assertEqual(next(e for e in entries if e["kind"] == "job_finished")["exit_code"], 0)
        self.assertEqual(next(e for e in entries if e["kind"] == "approved")["plan"], plan)
        progress = [e["text"] for e in entries if e["kind"] == "progress"]
        for text in ("demo-r1: the worker finished", "demo-r1: verification succeeded (1/1 checks passed)",
                     "demo-r1: 3 ask(s) extracted", "demo-r1: report ready"):
            self.assertIn(text, progress)
        view = console.since(self.trial)
        self.assertTrue(view["headline"].startswith("1 of 1 attempts finished"), view["headline"])
        self.assertTrue(view["runs"][0]["files"]["report"].endswith("runs/demo-r1/report.html"))
        self.assertEqual(view["runs"][0]["asks"], 3)
        self.assertEqual(snap["output"]["blocker_kind"], "complete")
        exported = self.request("/api/export", {"run": "demo-r1"})
        self.assertEqual(exported[0], 200)
        self.assertEqual(len(json.loads(exported[2])["files"]), 3)
        # an exported file the person changed is replaced only after a question about what it holds now
        asks = Path(self.trial).parent / "ajx-reports/orders-cli/console-demo/share/demo-r1/asks.md"
        self.assertEqual(self.request("/api/export", {"run": "demo-r1"})[0], 200)
        asks.write_text(asks.read_text() + "Reviewed by me\n")
        status, _, raw = self.request("/api/export", {"run": "demo-r1"})
        changed = json.loads(raw)["changed"]
        self.assertEqual((status, [c["name"] for c in changed]), (409, ["asks.md"]))
        asks.write_text(asks.read_text() + "And again\n")
        answer = {"run": "demo-r1", "replace": {c["name"]: c["sha256"] for c in changed}}
        self.assertEqual(self.request("/api/export", answer)[0], 409)
        self.assertIn("And again", asks.read_text())
        answer["replace"] = {"asks.md": console.sha256_bytes(asks.read_bytes())}
        self.assertEqual(self.request("/api/export", answer)[0], 200)
        self.assertNotIn("Reviewed by me", asks.read_text())


class StopTest(DemoCase):
    pace = "1"

    def _executing(self):
        run = console.snapshot(self.trial)["runs"][0]
        return run["execute"]["status"] == "running" and run["feed"]

    def test_stop_interrupts_the_worker_and_takes_the_handled_cleanup(self):
        entry = console.start(self.trial, actor="agent", via="chat", plan=self.plan(), quote="Looks right, go ahead.",
                              on_launch=self.capture)
        self.assertEqual(entry["via"], "chat")
        _until(self._executing, 60)
        self.assertEqual(console.snapshot(self.trial)["process"]["state"], "running")
        # Its reports go while the worker works (`git clean -fdx`): the page still knows that it has one, and a stop ends that.
        shutil.rmtree(self.out() / "runs")
        run = console.snapshot(self.trial)["runs"][0]
        self.assertEqual([run[key] for key in ("current", "after_stop", "abandoned", "to_start")], ["execute", False, None, False])
        console.stop(self.trial, "user")
        with self.assertRaisesRegex(console.Conflict, "already stopping"):
            console.stop(self.trial, "user")
        self.assertEqual(self.procs[0].wait(60), 130)
        state = read_json(self.out() / "runs" / "demo-r1" / "state.json")
        self.assertEqual(state["stages"]["execute"]["status"], "interrupted")
        self.assertFalse((self.out() / ".lock").exists())
        approved = next(e for e in console.read_entries(self.trial)[0] if e["kind"] == "approved")
        self.assertEqual((approved["via"], approved["quote"]), ("chat", "Looks right, go ahead."))
        self.assertIn("stop_requested", self.kinds())

    def test_sigterm_also_takes_the_handled_cleanup(self):
        proc = subprocess.Popen([sys.executable, str(AJX), "run", str(self.trial)], stdout=subprocess.DEVNULL,
                                stderr=subprocess.DEVNULL, start_new_session=True)
        self.procs.append(proc)
        _until(self._executing, 60)
        proc.send_signal(signal.SIGTERM)
        self.assertEqual(proc.wait(60), 130)
        state = read_json(self.out() / "runs" / "demo-r1" / "state.json")
        self.assertEqual(state["stages"]["execute"]["status"], "interrupted")
        self.assertFalse((self.out() / ".lock").exists())


class ParallelStopTest(ServerCase):
    pace = "1"

    def test_stop_ends_every_attempt_of_a_parallel_run(self):
        """Each running attempt is stopped and cleaned up, an attempt that waits its turn never starts,
        and of several Stops at once only one signal reaches the run."""
        text = console.set_value(self.trial.read_text(), "trial", "parallel", 2)
        text = console.set_value(text, "trial", "repetitions", 3)
        self.trial.write_text(text + '\n[[teardown]]\nrun = "sleep 1; echo cleaned"\n')
        self.assertEqual(self.request("/api/start", {"plan": self.state()["plan"]["sha"]})[0], 202)
        _until(lambda: sum(r["execute"]["status"] == "running" and bool(r["feed"]) for r in self.state()["runs"]) == 2, 60)
        with ThreadPoolExecutor(4) as pool:
            stops = list(pool.map(lambda _: self.request("/api/stop", {})[0], range(4)))
        # A refused Stop is 409 while the run stops, 400 when it ended meanwhile (a slow machine).
        self.assertEqual((stops.count(200), sum(s in (400, 409) for s in stops)), (1, 3), stops)
        _until(lambda: self.state()["process"]["state"] == "idle", 30)
        for run in ("demo-r1", "demo-r2"):
            state = read_json(self.out() / "runs" / run / "state.json")
            self.assertEqual((state["stages"]["execute"]["status"], state["teardown"]["status"]), ("interrupted", "ok"))
        self.assertEqual(self.kinds().count("stop_requested"), 1)
        self.assertFalse((self.out() / "runs" / "demo-r3" / "state.json").exists())
        self.assertFalse((self.out() / ".lock").exists())


class ProcessIdentityTest(DemoCase):
    def _sleeper(self, *argv):
        proc = subprocess.Popen([sys.executable, "-c", "import time; time.sleep(60)", *argv], start_new_session=True,
                                stderr=subprocess.DEVNULL)
        self.procs.append(proc)
        return proc

    def _journal_job(self, proc):
        console.record(self.trial, "user", "job_started", job="run", pid=proc.pid, host=__import__("socket").gethostname(),
                       command="ajx run", log="none.log")

    def test_a_reused_pid_is_never_treated_as_the_run(self):
        self._journal_job(self._sleeper("not-it"))
        self.assertEqual(console.snapshot(self.trial)["process"]["state"], "idle")
        with self.assertRaisesRegex(console.ConsoleError, "no run is in progress"):
            console.stop(self.trial, "user")

    def test_a_stop_asks_when_the_run_may_belong_to_another_folder(self):
        """An older ajx wrote no folder into its records, so in a copy of that folder they are the same: nothing is
        stopped before the person was told, and said yes to that run."""
        out, proc = self.out(), self._sleeper("ajx", "run")
        (out / "runs").mkdir(parents=True)
        dev, ino = file_id(out)
        lock = {"pid": proc.pid, "host": socket.gethostname(), "at": now(), "place": {"run_dir": str(out), "dev": dev, "ino": ino}}

        def asks(name, run, sure=None):
            with self.subTest(name):
                with self.assertRaisesRegex(console.Conflict, "the run belongs to that folder") as refused:
                    console.stop(self.trial, "user", sure=sure)
                self.assertEqual(refused.exception.extra["unplaced"]["run"], run)
                self.assertIsNone(console._last(console.read_entries(self.trial)[0], "stop_requested"))
                self.assertIsNone(proc.poll())

        write_json(out / ".lock", lock)
        self._journal_job(proc)   # by the console of an older ajx, of a run that names its folder
        process = console.snapshot(self.trial)["process"]
        self.assertEqual((process["state"], process["outside"], process["unplaced"]), ("running", False, None))
        del lock["place"]
        write_json(out / ".lock", lock)
        asks("the journal of an older ajx", str(proc.pid))
        console.record(self.trial, "console", "job_finished", job_n=console._last(console.read_entries(self.trial)[0], "job_started")["n"])
        asks("the lock of an older ajx", str(proc.pid))
        asks("a yes to another run", str(proc.pid), "1")
        for odd in ([1], "x", {"trial_file": 5}):
            write_json(out / "matrix-plan.json", odd)
            asks(f"matrix-plan.json holds {odd}", str(proc.pid))
        (out / "matrix-plan.json").unlink()
        self.assertIn(f"process {proc.pid}", console.snapshot(self.trial)["process"]["unplaced"])
        console.stop(self.trial, "user", sure=str(proc.pid))
        proc.wait(10)

    def test_a_stop_asks_about_a_left_worker_too(self):
        run = self.out() / "runs" / "gone-r1"   # not in the plan: the console ends the worker itself
        run.mkdir(parents=True)
        write_json(run / "execute.process.json", {})
        at, stopped = "2026-01-01T00:00:00.000Z", []
        state = {"execute": {"started_at": at, "process_record": str(run / "execute.process.json")},
                 "stages": {"execute": {"status": "running", "at": at}}}
        with mock.patch.object(console.worker_owner, "stop_recorded", lambda path: stopped.append(path)):
            for place in (None, {"run_dir": "/elsewhere"}):   # the second: a later ajx looked at the copy
                write_json(run / "state.json", {**state, "place": place})
                for sure in (None, "gone-r1 2025-01-01T00:00:00.000Z"):   # a yes to an earlier worker of that name
                    with self.assertRaisesRegex(console.Conflict, "the worker of gone-r1,"):
                        console.stop(self.trial, "user", sure=sure)
            with self.assertRaisesRegex(console.Conflict, "the worker of gone-r1"):   # the cleanup button
                console.run_stages(self.trial, "user", "gone-r1", console.STOP_STAGES)
            self.assertEqual(stopped, [])
            console.stop(self.trial, "user", sure=f"gone-r1 {at}")
        self.assertEqual(len(stopped), 1)

    def test_ajx_run_refuses_a_plan_that_changed_after_approval(self):
        res = subprocess.run([sys.executable, str(AJX), "run", str(self.trial), "--expect-plan", "0" * 64],
                             capture_output=True, text=True, timeout=60)
        self.assertEqual(res.returncode, 2)
        self.assertIn("changed after it was approved", res.stderr)
        self.assertFalse((self.out() / "runs").exists())

    def test_ajx_run_refuses_an_expected_plan_it_cannot_check(self):
        """A plan too large to fingerprint has no id that tells one state of its files from another."""
        def refused(plan, words):
            for extra in ("--dry-run", "--no-synthesis"):
                res = subprocess.run([sys.executable, str(AJX), "run", str(self.trial), "--expect-plan", plan, extra],
                                     capture_output=True, text=True, timeout=60)
                self.assertEqual((res.returncode, res.stdout), (2, ""), res.stderr)
                self.assertIn(words, res.stderr)
        refused("", "--expect-plan names no plan")
        fixture = self.trial.parent / "fixture"
        for i in range(2001):
            (fixture / f"f{i:04d}").touch()
        plan = self.plan()
        refused(plan, "too large to fingerprint (over 2000 files or 64 MB)")   # unchanged: the id proves nothing
        (fixture / "f0007").write_text("changed")
        refused(plan, "run it without --expect-plan")
        self.assertFalse((self.trial.parent / "ajx-reports").exists())


class BrokenTrialFileTest(DemoCase):
    """The trial file is edited, broken or deleted while a run started in a terminal goes on."""

    _sleeper = ProcessIdentityTest._sleeper

    def _terminal_run(self, output=None, trial=None):
        if output:
            self.trial.write_text(console.set_value(self.trial.read_text(), "trial", "output_dir", str(output)))
        out, proc = self.out(), self._sleeper("ajx", "run")
        (out / "runs").mkdir(parents=True)
        write_json(out / "matrix-plan.json", {"trial_file": str(trial or self.trial), "order": ["demo-r1"]})
        dev, ino = file_id(out)
        write_json(out / ".lock", {"pid": proc.pid, "host": socket.gethostname(), "at": now(),
                                   "place": {"run_dir": str(out), "dev": dev, "ino": ino}})
        console.snapshot(self.trial)  # a console has looked once
        return out, proc

    def _breaks(self):
        text = self.trial.read_text()
        yield "broken", lambda: self.trial.write_text(text.replace("[trial]", "[trial"))
        yield "half saved", lambda: self.trial.write_text(text[:text.index("id =") + 6])
        yield "empty", lambda: self.trial.write_text("")
        yield "other id", lambda: self.trial.write_text(console.set_value(text, "trial", "id", "other"))
        yield "other folder", lambda: self.trial.write_text(console.set_value(text, "trial", "output_dir", "elsewhere"))
        yield "renamed", lambda: self.trial.rename(self.trial.with_name("moved.toml"))
        yield "deleted", lambda: self.trial.unlink()

    def _check_every_break(self, output=None):
        out, proc = self._terminal_run(output)
        text = self.trial.read_text()
        for name, break_it in self._breaks():
            with self.subTest(name):
                break_it()
                snap = console.snapshot(self.trial)
                self.assertEqual((snap["process"]["state"], snap["process"].get("pid")), ("running", proc.pid))
                self.assertEqual((snap["output"]["dir"], snap["runs"][0]["id"]), (str(out), "demo-r1"))
                self.assertEqual(bool(snap["trial"]["error"]), name not in ("other id", "other folder"))
                self.assertTrue(console.since(self.trial)["headline"].startswith("A run is in progress"))
                self.trial.write_text(text)
        # Ctrl-Z in the run's terminal: the page says it, and Stop wakes the run.
        self.assertFalse(console.snapshot(self.trial)["process"]["paused"])
        proc.send_signal(signal.SIGSTOP)
        deadline = time.monotonic() + 10
        while not console.snapshot(self.trial)["process"]["paused"]:
            self.assertLess(time.monotonic(), deadline)
        self.assertIn("time limit does not end it", console.since(self.trial)["headline"])
        self.trial.unlink()
        self.assertEqual(console.stop(self.trial, "user"), {"pid": proc.pid})
        proc.wait(10)
        snap = console.snapshot(self.trial)
        self.assertEqual((snap["process"]["state"], snap["output"]["dir"]), ("idle", str(out)))  # still in view after it
        self.assertIsNone(snap["locks"]["settings"])  # and the page lets the person repair the file
        with mock.patch.object(console, "_run_cli", return_value={"exit_code": 0, "output": ""}) as cli:
            console.export(self.trial, "user", "demo-r1")
        self.assertEqual(cli.call_args[0][0][:2], ["export", str(out)])

    def test_the_run_is_seen_and_stopped_whatever_the_trial_file_says(self):
        self._check_every_break()

    def test_so_is_a_run_that_writes_outside_the_default_folders(self):
        self._check_every_break(self.tmp / "far" / "away")

    def test_a_restart_here_is_refused_when_the_file_names_another_folder_now(self):
        _, proc = self._terminal_run()
        self.trial.write_text(console.set_value(self.trial.read_text(), "trial", "output_dir", "elsewhere"))
        spec, _ = console.load(self.trial)
        with self.assertRaisesRegex(console.ConsoleError, "the run goes on: the trial file names another output folder"):
            console._restart_preflight(self.trial, spec, "same-folder", self.plan())
        console._restart_preflight(self.trial, spec, "fresh-folder", self.plan())
        self.assertIsNone(proc.poll())

    def test_a_remembered_folder_that_cannot_be_read_is_passed_over(self):
        write_json(console.state_dir(self.trial) / "outputs.json", {self.trial.name: ["/" + "x" * 5000, str(self.tmp / "gone")]})
        self.trial.write_text("[trial")
        self.assertEqual(console.snapshot(self.trial)["process"]["state"], "idle")

    def test_a_missing_trial_file_nobody_runs_is_still_not_found(self):
        self.trial.unlink()
        with self.assertRaisesRegex(console.ConsoleError, "trial file not found"):
            console.snapshot(self.trial)

    def test_another_trials_run_in_the_same_folder_is_not_taken_for_this_one(self):
        _, proc = self._terminal_run(trial=self.trial.with_name("b.toml"))
        self.trial.write_text("[trial")
        self.assertEqual(console.snapshot(self.trial)["process"]["state"], "idle")
        with self.assertRaisesRegex(console.ConsoleError, "no run is in progress"):
            console.stop(self.trial, "user")
        self.assertIsNone(proc.poll())


class CliTest(DemoCase):
    def test_loopback_startup_does_not_need_name_resolution(self):
        with mock.patch.object(console.socket, "getfqdn", side_effect=AssertionError("DNS must not be used")):
            httpd, _, info = console.make_server(self.trial)
        try:
            self.assertEqual(httpd.server_name, "127.0.0.1")
            self.assertEqual(httpd.server_address, ("127.0.0.1", info["port"]))
            self.assertEqual(httpd.server_port, info["port"])
        finally:
            httpd.server_close()

    def test_note_and_since_commands(self):
        cli = _cli()
        out = io.StringIO()
        with contextlib.redirect_stdout(out):
            self.assertEqual(cli.main(["console", "note", str(self.trial), "Reading the report now."]), 0)
        self.assertIn("posted note #1", out.getvalue())
        with contextlib.redirect_stderr(io.StringIO()):
            self.assertEqual(cli.main(["console", "note", str(self.trial), "hi", "--reply-to", "99"]), 2)
        buf = io.StringIO()
        with contextlib.redirect_stdout(buf):
            self.assertEqual(cli.main(["console", "since", str(self.trial.parent)]), 0)
        view = json.loads(buf.getvalue())
        self.assertIn("Reading the report now.", [c["text"] for c in view["changes"]])
        self.assertTrue(view["headline"].startswith("Not started"))
        self.assertFalse(view["headline"].endswith(".."))

    def test_a_bare_trial_path_opens_the_console(self):
        cli = _cli()
        calls = []
        fake = lambda trial, **kw: calls.append((trial, kw)) or {"url": "http://x/", "pid": 1}  # noqa: E731
        with mock.patch.object(cli.consolemod, "open_console", fake), contextlib.redirect_stdout(io.StringIO()):
            self.assertEqual(cli.main(["console", str(self.trial), "--no-open"]), 0)
        self.assertEqual(calls[0][1]["open_browser"], False)

    def test_the_browsers_command_line_holds_no_key(self):
        """Other users of the machine can read it."""
        opened = []
        with mock.patch.object(console.webbrowser, "open", opened.append):
            info = console.open_console(self.trial)
            try:
                again = console.open_console(self.trial)
            finally:
                console.stop_console(self.trial)
        self.assertEqual(again["url"], info["url"])   # the printed link stays the same and works by hand
        self.assertTrue(info["url"].endswith("/#token=" + info["token"]))
        self.assertEqual(len(set(opened)), 2)
        for link in opened:
            self.assertTrue("/#ticket=" in link and info["token"] not in link, "the browser got the key")

    def test_a_console_in_the_terminal_opens_the_browser_without_its_key(self):
        opened, served = [], []
        server = mock.Mock()   # it ends at once: only the opening is of interest
        server.serve_forever.return_value = None
        app = console.App(self.trial, "synthetic-key", 1)
        app.port = 1
        with mock.patch.object(console, "make_server", return_value=(server, app, {"url": "http://127.0.0.1:1/#token=synthetic-key"})), \
             mock.patch.object(console.webbrowser, "open", opened.append), mock.patch.object(console.signal, "signal"):
            console.serve(self.trial, open_browser=True, announce=served.append, foreground=True)
        self.assertIn("synthetic-key", served[0])
        self.assertEqual((len(opened), "/#ticket=" in opened[0], "synthetic-key" in opened[0]), (1, True, False))

    def test_an_older_console_is_not_opened_with_its_key(self):
        cli, out, opened = _cli(), io.StringIO(), []
        info = {"url": "http://127.0.0.1:1/#token=k", "pid": 1, "port": 1, "token": "k"}
        with mock.patch.object(console, "server_info", return_value=info), \
             mock.patch.object(console, "list_consoles", return_value=[]), \
             mock.patch.object(console.webbrowser, "open", opened.append), contextlib.redirect_stdout(out):
            self.assertEqual(cli.main(["console", str(self.trial)]), 0)
        self.assertEqual(opened, [])
        self.assertIn("Not opened in the browser: ", out.getvalue())
        self.assertIn("Open the link above yourself", out.getvalue())

    def test_open_reuses_the_background_server_and_stop_ends_it(self):
        first = console.open_console(self.trial, open_browser=False)
        try:
            self.assertTrue(first.get("started"))
            again = console.open_console(self.trial.parent, open_browser=False)
            self.assertEqual((again["pid"], again.get("started")), (first["pid"], None))
            self.assertEqual(console.server_info(self.trial.parent)["pid"], first["pid"])
        finally:
            self.assertTrue(console.stop_console(self.trial))
        self.assertIsNone(console.server_info(self.trial))


if __name__ == "__main__":
    unittest.main()


class RunnerFixesTest(DemoCase):
    def _run(self, *extra):
        return subprocess.run([sys.executable, str(AJX), "run", str(self.trial), *extra], capture_output=True,
                              text=True, timeout=180)

    def test_an_interrupted_report_is_finished_on_resume(self):
        self.assertEqual(self._run().returncode, 0)
        rd = self.out() / "runs" / "demo-r1"
        state = read_json(rd / "state.json")
        state["stages"]["narrate"]["status"] = "interrupted"
        for stage in ("extract", "measure", "render"):
            state["stages"].pop(stage, None)
        write_json(rd / "state.json", state)
        (rd / "journey.md").unlink()
        (rd / "asks.json").unlink()
        res = self._run()
        self.assertEqual(res.returncode, 0, res.stdout + res.stderr)
        self.assertEqual(read_json(rd / "state.json")["stages"]["narrate"]["status"], "done")
        self.assertEqual(read_json(rd / "asks.json")["extraction_status"], "ok")
        self.assertEqual(read_json(rd / "run.json")["review_status"], "ready")

    def test_extract_without_a_journey_writes_a_labeled_stub(self):
        self.assertEqual(self._run().returncode, 0)
        rd = self.out() / "runs" / "demo-r1"
        (rd / "journey.md").unlink()
        self._run("--stages", "extract,measure,render")   # the good asks stay, and it is an error
        self.assertEqual(read_json(rd / "asks.json")["extraction_status"], "ok")
        self.assertEqual(read_json(rd / "state.json")["stages"]["extract"]["status"], "error")
        (rd / "asks.json").unlink()
        self._run("--stages", "extract,measure,render")
        self.assertTrue(read_json(rd / "asks.json")["extraction_status"].startswith("skipped: journey.md missing"))
        self.assertEqual(read_json(rd / "state.json")["stages"]["extract"]["status"], "done")

    def test_a_changed_model_cannot_join_an_output_folder_with_attempts(self):
        text = console.set_value(self.trial.read_text(), "cells", "model", "demo-model", index=0)
        self.trial.write_text(text)
        self.assertEqual(self._run().returncode, 0)
        rd = self.out() / "runs" / "demo-r1"
        self.assertEqual(read_json(rd / "run.json")["agent"]["model_requested"], "demo-model")
        text = console.set_value(self.trial.read_text(), "cells", "model", "other-model", index=0)
        self.trial.write_text(console.set_value(text, "trial", "repetitions", 2))
        res = self._run()
        self.assertEqual(res.returncode, 2)
        self.assertIn("other settings", res.stderr)
        self.assertIn("'demo-model' -> 'other-model'", res.stderr)
        self.trial.write_text(console.set_value(self.trial.read_text(), "cells", "model", "demo-model", index=0))
        self.assertEqual(self._run().returncode, 0)
        self.assertTrue((self.out() / "runs" / "demo-r2" / "run.json").is_file())


class SettingsAndErrorsTest(DemoCase):
    def test_model_names_an_agent_cannot_take_are_refused(self):
        base = sha256_bytes(self.trial.read_bytes())
        for bad in ("sonnet 5.5", "--dangerous"):
            with self.assertRaisesRegex(console.ConsoleError, "not a model name"):
                console.save_settings(self.trial, {"cell_models": {"0": bad}}, base)
        console.save_settings(self.trial, {"cell_models": {"0": "sonnet"}, "timeout_minutes": 4}, base)
        note = [e for e in console.read_entries(self.trial)[0] if e["kind"] == "settings_changed"][-1]
        self.assertIn("time limit 5 -> 4 min", note["changes"])
        self.assertIn("cell 1 model default -> sonnet", note["changes"])
        self.assertIn("sonnet", console.snapshot(self.trial)["trial"]["cells"][0]["model"])

    def test_settings_lock_once_attempts_exist_but_attempts_can_grow(self):
        write_json(self.out() / "runs" / "demo-r1" / "state.json", {"stages": {"prepare": {"status": "done"}}})
        base = sha256_bytes(self.trial.read_bytes())
        with self.assertRaisesRegex(console.ConsoleError, "locked for this output folder"):
            console.save_settings(self.trial, {"timeout_minutes": 3}, base)
        console.save_settings(self.trial, {"repetitions": 2}, base)
        self.assertIn("Locked for this output folder", console.snapshot(self.trial)["locks"]["settings"])

    def test_a_worker_that_never_started_is_named_with_its_error(self):
        rd = self.out() / "runs" / "demo-r1"
        marks = {s: {"status": "done", "at": "2026-01-01T10:00:05Z"} for s in ("prepare", "execute", "verify")}
        write_json(rd / "state.json", {"stages": marks, "execute": {
            "exit_code": 1, "stop_reason": "exit_1", "started_at": "2026-01-01T10:00:00Z",
            "stopped_at": "2026-01-01T10:00:03Z", "requested": {"harness": "console-demo", "model": "sonnet 5.5"}}})
        write_json(rd / "telemetry.execute.json", {"events": [{"kind": "text", "text": "API Error"}],
                                                   "final_text": "API Error (sonnet 5.5): 400 The provided model identifier is invalid."})
        snap = console.snapshot(self.trial)
        run = snap["runs"][0]
        self.assertTrue(run["result"]["could_not_start"])
        self.assertTrue(run["result"]["error"].startswith("API Error (sonnet 5.5)"))
        self.assertEqual(run["model"], "sonnet 5.5")
        self.assertTrue(any(e["text"].startswith("demo-r1: the worker could not start: API Error (sonnet 5.5)")
                            for e in snap["journal"]["entries"]))
        self.assertTrue(console.since(self.trial)["runs"][0]["could_not_start"])

    def test_the_agent_view_says_whether_the_trial_is_ready_to_start(self):
        def plan():
            since, state = console.since(self.trial)["plan"], console.snapshot(self.trial)["plan"]
            self.assertEqual((since["ready_to_start"], since["not_ready"]), (state["ready_to_start"], state["not_ready"]))
            return since

        fresh = plan()   # complete only means the plan can be fingerprinted
        self.assertEqual((fresh["complete"], fresh["ready_to_start"]), (True, False))
        self.assertEqual(fresh["not_ready"], ["The setup has not been checked for this plan. A start checks it "
                                              "first: ajx validate, then ajx doctor."])
        text = self.trial.read_text()
        self.trial.write_text(text[:text.index("[[verify]]")] + text[text.index("[reporter]"):])
        self.assertEqual(plan()["not_ready"][0], "No success check: AJX can only report what the worker said it did.")
        self.trial.write_text(text)
        ready = {"status": "ready", "plan": console.plan_sha(self.trial, console.load(self.trial)[0]),
                 "checked_at": "2026-01-01T10:00:00Z", "problems": [], "warnings": []}
        write_json(console._readiness_path(self.trial), ready)
        self.assertEqual((plan()["ready_to_start"], plan()["not_ready"]), (True, []))
        write_json(console._readiness_path(self.trial), {**ready, "warnings": ["task prompt still holds the placeholder"]})
        self.assertEqual(plan()["not_ready"], ["Warning from the last check: task prompt still holds the placeholder"])
        write_json(console._readiness_path(self.trial), {**ready, "warnings": ["on this machine"], "notes": ["on this machine"]})
        self.assertEqual((plan()["ready_to_start"], plan()["not_ready"]), (True, []))   # a note is no reason
        write_json(console._readiness_path(self.trial), {**ready, "status": "not_ready", "problems": ["a", "b"]})
        self.assertEqual(plan()["not_ready"], ["The last setup check failed: a; b"])
        write_json(console._readiness_path(self.trial), {**ready, "status": "not_ready"})
        self.assertEqual(plan()["not_ready"], ["The last setup check failed"])
        write_json(console._readiness_path(self.trial), {**ready, "plan": "other"})
        self.assertFalse(plan()["ready_to_start"])
        # A hand-edited check file: only strings are words, a long list is cut, a list is no check.
        write_json(console._readiness_path(self.trial), {**ready, "warnings": [None, 5, {"a": 1}] + ["w" * 500] * 12})
        self.assertEqual(plan()["not_ready"], ["Warning from the last check: " + "w" * 199 + "\u2026"] * 10
                         + ["The last check gave 2 more warnings."])
        write_json(console._readiness_path(self.trial), {**ready, "status": "not_ready", "problems": ["p"] * 13})
        self.assertEqual(plan()["not_ready"], ["The last setup check failed: " + "p; " * 10 + "and 3 more"])
        write_json(console._readiness_path(self.trial), [["status", "ready"], ["plan", ready["plan"]]])
        self.assertFalse(plan()["ready_to_start"])
        write_json(console._readiness_path(self.trial), ready)
        self.out().mkdir(parents=True, exist_ok=True)
        way_out = f" Remove {self.out() / '.lock'} only if no ajx is at work in that folder."
        write_json(self.out() / ".lock", {"pid": 4242, "host": "another-machine"})
        self.assertEqual(plan()["not_ready"], ["The output folder holds the lock of a run on another machine. "
                                               "A start is refused while that lock is there." + way_out])
        output = console.snapshot(self.trial)["output"]   # what the page's Start card reads
        self.assertEqual((output["blocker_kind"], [output["blocker"]]), ("lock", plan()["not_ready"]))
        (self.out() / ".lock").write_text("[1, 2]")   # ajx run refuses a lock it cannot read
        self.assertEqual(plan()["not_ready"], ["The output folder holds a lock file that cannot be used. "
                                               "A start is refused while it is there." + way_out])
        (self.out() / ".lock").write_text("")
        self.assertTrue(plan()["ready_to_start"])
        (self.out() / ".lock").unlink()
        self.assertTrue(plan()["ready_to_start"])
        self.trial.write_text("[trial\n")
        broken = plan()
        self.assertFalse(broken["ready_to_start"])
        self.assertTrue(broken["not_ready"][0].startswith("The trial file has an error: "), broken)

    def test_a_run_record_with_broken_times_or_a_broken_state_file_still_reads(self):
        rd = self.out() / "runs" / "demo-r1"
        marks = {s: {"status": "done", "at": "2026-01-01T10:00:05Z"} for s in ("prepare", "execute")}
        write_json(rd / "telemetry.execute.json", {"events": [], "final_text": "the worker was cut off"})
        for started, stopped in ((None, None), ("2026-01-01T10:00:00Z", None), (None, "2026-01-01T10:00:03Z"),
                                 (5, "2026-01-01T10:00:03Z"), ("2026-01-01T10:00:00Z", ["x"]), ("yesterday", "soon"),
                                 ("", "")):
            with self.subTest(started=started, stopped=stopped):
                write_json(rd / "state.json", {"stages": marks, "execute": {
                    "exit_code": 1, "stop_reason": "exit_1", "started_at": started, "stopped_at": stopped}})
                run = console.since(self.trial)["runs"][0]
                self.assertEqual(run["error"], "the worker was cut off")
                self.assertFalse(run["could_not_start"])  # no known duration, so no claim that it never started
                self.assertEqual(console.snapshot(self.trial)["runs"][0]["execute"]["stopped_at"], stopped)
        good = {"stages": marks, "execute": {"exit_code": 1, "requested": 5}, "archived": "x", "paths": [1],
                "environment_cleanup": "x"}
        write_json(rd / "state.json", good)   # records that are no objects
        self.assertEqual(console.since(self.trial)["runs"][0]["error"], "the worker was cut off")
        self.assertIsNone(console.snapshot(self.trial)["runs"][0]["model"])
        (rd / "state.json").write_bytes(json.dumps(good).replace('"x"', '"\u00ff"').encode("latin-1"))   # no UTF-8
        self.assertEqual(console.since(self.trial)["runs"][0]["exit_code"], 1)
        for name in ("verify.json", "asks.json", "run.json", "teardown.json", "telemetry.narrate.json",
                     "telemetry.execute.json"):
            with self.subTest(garbled=name):
                (rd / name).write_text("{not json")
                self.assertEqual(console.since(self.trial)["runs"][0]["id"], "demo-r1")
                self.assertTrue(console.snapshot(self.trial)["runs"][0]["started"])
        for text in ("", "{not json", "[1, 2]", "null", '"text"', '{"stages": [1], "execute": "x"}',
                     '{"stages": {"execute": "done"}, "execute": [1]}', '{"x": ' + "[" * 20000 + "]" * 20000 + "}"):
            with self.subTest(state=text):
                (rd / "state.json").write_text(text)
                self.assertEqual(console.since(self.trial)["runs"], [])  # like a run folder with no record
                self.assertFalse(console.snapshot(self.trial)["runs"][0]["started"])

    def test_readiness_warnings_on_an_account_task_need_acceptance(self):
        plan = console.plan_sha(self.trial, console.load(self.trial)[0])
        console._write_private(console.state_dir(self.trial) / "readiness.json", {
            "status": "ready", "plan": plan, "checked_at": now(), "steps": [{"name": "validate"}], "problems": [],
            "warnings": ["an aws command without --profile acts in the model's account"], "needs_ack": True, "asks": [], "shell": console._shell_id()})
        with self.assertRaisesRegex(console.ConsoleError, "need your acceptance"):
            console.start(self.trial, actor="agent", via="chat", plan=self.plan(), quote="go", on_launch=self.capture)
        console.start(self.trial, actor="agent", via="chat", plan=self.plan(), quote="go, I accept the warning",
                      accept_warnings=True,
                      on_launch=self.capture)
        self.assertEqual(self.procs[0].wait(120), 0)
        approved = [e for e in console.read_entries(self.trial)[0] if e["kind"] == "approved"][-1]
        self.assertEqual(approved["accepted_warnings"], ["an aws command without --profile acts in the model's account"])

    def test_nothing_starts_past_an_unseen_line_about_the_persons_own_things(self):
        line = "cell demo: a docker volume has a name of its own in compose.yaml, so an attempt that starts it works on your own data"
        said, runs = [], lambda: len([e for e in console.read_entries(self.trial)[0] if e["kind"] == "job_started"])

        def ends(proc, _):
            self.assertEqual(proc.wait(120), 0)

        def go(mode, via, accept):
            if mode:
                return console.run_again(self.trial, actor="user", via=via, mode=mode, plan=self.plan(), accept_warnings=accept, on_launch=ends)
            return console.start(self.trial, actor="user", via=via, plan=self.plan(), accept_warnings=accept, on_launch=ends)

        def refused(what, mode, via, accept, text):
            before, had = self.trial.read_text(), runs()
            with self.subTest(what), self.assertRaisesRegex(console.ConsoleError, re.escape(text)) as caught:
                go(mode, via, accept)
            self.assertEqual((self.trial.read_text(), runs()), (before, had), what)
            self.assertEqual(str(caught.exception).endswith("with --accept-warnings"), via == "chat", what)

        def runs_once(what, mode, via, accept):
            had = runs()
            go(mode, via, accept)
            self.assertEqual(runs(), had + 1, what)

        fresh = lambda: (console.state_dir(self.trial) / "readiness.json").unlink()  # noqa: E731
        with mock.patch.object(console, "_run_cli", lambda *a, **k: {"exit_code": 0, "output": "\n".join(f"WARNING {w}" for w in said),
                                                                          "asks": [w for w in said if w.startswith(line)]}):
            said[:] = ["a port is used twice", line]
            # An older ajx marked nothing: its check says nothing about such lines.
            console._write_private(console._readiness_path(self.trial), {k: v for k, v in console.check(self.trial).items() if k != "asks"})
            refused("a check of an older ajx", None, "console", True, "works on your own data")
            fresh()
            refused("a yes before the line was seen", None, "chat", True, "works on your own data")
            ready = console.readiness(self.trial, self.plan())
            self.assertEqual((ready["needs_ack"], ready["warnings"][0]), (True, line))
            refused("the first press", None, "console", False, "The check also said: a port is used twice")
            runs_once("the person said yes", None, "chat", True)
            self.assertFalse(console.readiness(self.trial, self.plan())["needs_ack"])
            for mode in ("same-folder", "same-folder", "fresh-folder"):   # each changes the plan by itself
                runs_once("accepted before", mode, "console", False)
            self.trial.write_text(self.trial.read_text().replace("[trial]\n", "[trial]\n# changed\n", 1))
            refused("the plan changed", "fresh-folder", "console", False, "works on your own data")
            runs_once("the plan changed, accepted", "fresh-folder", "console", True)
            said[:] = [line + ". Also, docker"]
            for mode in console.AGAIN_MODES:
                fresh()
                refused("a line that is new", mode, "chat", True, "Also, docker")
            runs_once("the new line was seen", "same-folder", "chat", True)
            said[:] = ["a port is used twice"]
            runs_once("a warning that is only to know", "same-folder", "console", False)
            # A check that another shell or an older ajx made says nothing about the variables of this one.
            said[:] = []
            self.trial.write_text(self.trial.read_text() + "# x\n")
            self.assertFalse(console.check(self.trial)["needs_ack"])
            said[:] = [line]
            with mock.patch.dict(os.environ, {"H628": "x"}):
                refused("a check of another shell", "fresh-folder", "console", False, "works on your own data")
            self.trial.write_text(self.trial.read_text() + "# y\n")
            self.assertTrue(console.check(self.trial)["needs_ack"])   # found elsewhere, and the page does not show it yet
            with self.assertRaisesRegex(console.ConsoleError, "works on your own data"):
                console.run_again(self.trial, actor="user", via="console", mode="fresh-folder", plan=self.plan(), accept_warnings=True, seen=[])
            said[:] = [*map(str, range(12)), line]
            result = console.check(self.trial)
            self.assertEqual((len(result["warnings"]), result["warnings"][0], result["needs_ack"]), (12, line, True))

    def test_a_start_asks_by_what_is_true_now_and_not_by_an_old_check(self):
        """A stack, a hook or a server of the person's comes up while plan and shell stay the same: each start looks anew,
        and repeats doctor only when validate says something else than before."""
        line = "docker has containers or volumes now of a compose project that your code names: shop"
        said, ran = [], []

        def cli(args, *_, **__):
            ran.append(args[0])
            now = [f"WARNING {w}" for w in said] if args[0] == "validate" else []
            return {"exit_code": 0, "output": "\n".join(now), "asks": said[:] if now else []}

        def go(what, says, accept, refused, steps):
            said[:], ran[:] = says, []
            with self.subTest(what), mock.patch.object(console, "launch", return_value=(None, {})) as launch:
                try:
                    console.start(self.trial, actor="user", via="console", plan=self.plan(), accept_warnings=accept)
                    self.assertFalse(refused)
                except console.ConsoleError as exc:
                    self.assertTrue(refused and line in str(exc), exc)
                self.assertEqual((launch.called, ran), (not refused, ["validate", "doctor"][:steps]))
                self.assertEqual(console.readiness(self.trial, self.plan())["status"], "ready")

        with mock.patch.object(console, "_run_cli", cli):
            go("the first start checks all", [], False, False, 2)
            go("nothing changed", [], False, False, 1)
            go("the stack came up", [line], False, True, 2)
            go("it is still up", [line], False, True, 1)
            go("the person said yes", [line], True, False, 1)
            go("the yes holds", [line], False, False, 1)
            go("the stack is gone", [], False, False, 2)
            go("it is back, and was accepted", [line], False, False, 2)
            go("a second one", [line, line + ", too"], True, True, 2)
            go("both are gone, nobody is asked", [], False, False, 2)

    def test_icons_and_meanings_come_with_the_snapshot(self):
        vocab = console.snapshot(self.trial)["vocabulary"]
        self.assertEqual(vocab["labels"]["Misdirection"][0], "\U0001f534")
        self.assertIn("contradicted", vocab["meanings"]["Misdirection"])
        self.assertEqual(set(vocab["meanings"]), set(vocab["labels"]))


class OneAttemptButtonTest(ServerCase):
    """A button on one attempt acts on that attempt only: the page names the exact command and every model
    call it can make, the server starts that command, and the other attempt's files stay byte for byte the same."""

    @staticmethod
    def _bytes(folder):
        return {str(p.relative_to(folder)): p.read_bytes() for p in sorted(folder.rglob("*")) if p.is_file()}

    def _idle(self, count):
        def ready():
            snap = self.state()
            done = [r for r in snap["runs"] if r["complete"]]
            return snap if snap["process"]["state"] == "idle" and len(done) >= count else None
        return _until(ready, 180)

    def test_a_recovery_button_acts_on_its_attempt_only(self):
        self.trial.write_text(console.set_value(self.trial.read_text(), "trial", "repetitions", 2))
        self.assertEqual(self.request("/api/start", {"plan": self.state()["plan"]["sha"]})[0], 202)
        self._idle(2)
        state_path = self.out() / "runs" / "demo-r1" / "state.json"
        state = read_json(state_path)
        state["stages"]["extract"]["status"] = "error"  # the analysis failed: the page offers the button
        write_json(state_path, state)

        recovery = next(r for r in self.state()["runs"] if r["id"] == "demo-r1")["recovery"]
        self.assertEqual([(x["stages"], x["command"], x["confirm"]) for x in recovery], [(
            "extract,measure,render", "ajx run <trial> --runs demo-r1 --stages extract,measure,render",
            "Re-run the analysis for attempt demo-r1 only?\n\n- 1 reporter model call for this attempt.\n"
            "- 1 more to group the asks across all 2 attempts again (the matrix synthesis), when two or more attempts "
            "have asks.\n\nAt most 2 model calls. The other attempts' files are not changed.")])
        self.assertEqual(console._analysis_confirm("demo-r1", 1),
                         "Re-run the analysis for attempt demo-r1?\n\n1 reporter model call.")

        other = self.out() / "runs" / "demo-r2"
        for stages in ("extract,measure,render", "teardown,render"):
            before = self._bytes(other)
            status, _, raw = self.request("/api/stages", {"run": "demo-r1", "stages": stages})
            self.assertEqual(status, 200, raw)
            jobs = lambda kind: [e for e in console.read_entries(self.trial)[0] if e["kind"] == kind]  # noqa: E731
            _until(lambda: self.state()["process"]["state"] == "idle"
                   and len(jobs("job_finished")) == len(jobs("job_started")), 120)  # this job's own end, not an earlier one's
            started = [e for e in console.read_entries(self.trial)[0] if e["kind"] == "job_started"][-1]
            self.assertTrue(started["command"].endswith(f"--runs demo-r1 --stages {stages}"), started["command"])
            self.assertEqual(started["run"], "demo-r1")
            finished = [e for e in console.read_entries(self.trial)[0] if e["kind"] == "job_finished"][-1]
            self.assertEqual(finished.get("exit_code"), 0, finished)
            self.assertEqual(self._bytes(other), before, f"{stages} for demo-r1 changed the files of demo-r2")
        self.assertEqual(read_json(state_path)["stages"]["extract"]["status"], "done")
        # an attempt that is not there is refused before anything starts
        status, _, raw = self.request("/api/stages", {"run": "demo-r9", "stages": "teardown,render"})
        self.assertEqual((status, json.loads(raw)["error"]), (400, "run 'demo-r9' not found"))


class RunAgainTest(ServerCase):
    def _complete(self, count):
        def ready():
            snap = self.state()
            done = [r for r in snap["runs"] if r["complete"]]
            return snap if snap["process"]["state"] == "idle" and len(done) >= count else None
        return _until(ready, 180)

    def test_run_again_here_adds_a_comparable_attempt_and_a_fresh_folder_starts_over(self):
        self.assertEqual(self.request("/api/start", {"plan": self.state()["plan"]["sha"]})[0], 202)
        self._complete(1)
        first = self.out()
        self.assertEqual(self.request("/api/again", {"mode": "same-folder", "plan": self.state()["plan"]["sha"]})[0], 202)
        snap = self._complete(2)
        self.assertEqual([r["id"] for r in snap["runs"] if r["complete"]], ["demo-r1", "demo-r2"])
        self.assertEqual(self.request("/api/again", {"mode": "fresh-folder", "plan": self.state()["plan"]["sha"]})[0], 202)
        snap = _until(lambda: (lambda s: s if s["output"]["dir"] != str(first) and s["process"]["state"] == "idle"
                               and s["runs"] and all(r["complete"] for r in s["runs"]) else None)(self.state()), 180)
        self.assertEqual([r["id"] for r in snap["runs"]], ["demo-r1"])   # as planned, without the attempt run again added
        self.assertTrue(all(r["verify"]["outcome"] == "succeeded" for r in snap["runs"]))
        kinds = self.kinds()
        self.assertEqual(kinds.count("run_again"), 2)
        self.assertEqual(kinds.count("approved"), 3)

    def test_restart_stops_the_run_then_starts_a_new_attempt(self):
        os.environ["AJX_DEMO_PACE"] = "1"
        self.request("/api/start", {"plan": self.state()["plan"]["sha"]})
        _until(lambda: self.state()["runs"][0]["feed"], 60)
        os.environ["AJX_DEMO_PACE"] = "0"
        self.assertEqual(self.request("/api/restart", {"mode": "same-folder", "plan": self.plan()})[0], 202)
        snap = self._complete(2)
        r1, r2 = snap["runs"][0], snap["runs"][1]
        self.assertTrue(r1["execute"]["interrupted"])
        self.assertEqual(r2["verify"]["outcome"], "succeeded")
        kinds = self.kinds()
        for kind in ("restart_requested", "stop_requested", "run_again"):
            self.assertIn(kind, kinds)

    def test_a_restart_during_a_preflight_starts_the_agents_the_page_named(self):
        # While its [[preflight]] works, no [[setup]] of an attempt began: after a stop a start prepares it again. The page
        # counts it, and a press that names others is refused before anything is stopped.
        text, began = self.trial.read_text(), self.trial.parent / "../began"
        for uses, first in (("", "if mkdir checked; then true; el"), ("echo $AJX_RUN_TOKEN; ", "")):   # only looks; its own cleanup comes first
            with self.subTest(uses=uses):
                for made in (began, began.with_name("checked")):   # doctor runs the preflight first, but not one with the token
                    shutil.rmtree(made, ignore_errors=True)
                shutil.rmtree(self.out(), ignore_errors=True)
                self.trial.write_text(text + f"""\n[[preflight]]\nname = "slow in the first run"\nrun = '{uses}cd "$AJX_TRIAL_DIR/.."; {first}if mkdir began; then sleep 60; fi'\n\n[[teardown]]\nrun = "true"\n""")
                self.assertEqual(self.request("/api/start", {"plan": self.plan(), "starts": ["demo-r1"], "accept_warnings": True})[0], 202)
                _until(began.is_dir, 60)
                stops = self.kinds().count("stop_requested")
                press = lambda *ids: self.request("/api/restart", {"mode": "same-folder", "plan": self.plan(), "starts": ids, "accept_warnings": True})  # noqa: E731
                self.assertTrue(self.state()["runs"][0]["after_stop"])
                status, _, raw = press("demo-r2")
                self.assertEqual((status, self.kinds().count("stop_requested")), (409, stops))
                self.assertIn(b"It is now 2 agents (demo-r1, demo-r2)", raw)
                self.assertEqual(press("demo-r1", "demo-r2")[0], 202)
                snap = self._complete(2)
                self.assertEqual([r["verify"]["outcome"] for r in snap["runs"]], ["succeeded"] * 2)
                _until(lambda: not self.app.checking.is_set(), 60)

    def test_after_a_stop_no_attempt_starts_that_the_page_did_not_name(self):
        for prepare, setup, made, want in (("running", False, False, True), ("running", True, True, True), ("running", True, False, False),
                                           ("done", True, False, True), ("done", False, False, True)):
            state = {"setup_started": setup, "stages": {"prepare": {"status": prepare}}, **({"preflight_made": True} if made else {})}
            write_json(self.out() / "runs" / "demo-r1" / "state.json", state)
            with mock.patch.object(console.abandoned, "look", return_value=None):   # an ajx is at work on it
                self.assertIs(console._run_view(console.load(self.trial)[0], self.out(), "demo-r1", True, 0)["after_stop"], want, state)
        shutil.rmtree(self.out() / "runs")
        console.run_again(self.trial, actor="user", via="console", mode="same-folder", plan=self.plan(), left=True, told=["demo-r2"],
                          on_launch=lambda proc, entry: proc.wait())
        self.assertEqual([d.name for d in (self.out() / "runs").iterdir()], ["demo-r2"])

    def test_a_restart_can_be_taken_back_until_its_new_attempt_begins(self):
        for way in ("restart-back", "stop"):   # Stop says it too: whoever asks for a stop wants no new attempt
            with self.subTest(way):
                attempts = len(self.state()["runs"])
                seen, before = self._start_and_wait_for_work() if way == "restart-back" else self._again_and_wait(), self.trial.read_text()
                self.assertEqual(self.request("/api/restart", {"mode": "same-folder", "plan": self.plan()})[0], 202, seen)
                self.assertTrue(self.state()["process"]["restarting"])
                self.assertEqual(self.request("/api/" + way, {})[0], 200)
                process = self.state()["process"]
                self.assertEqual((process["restarting"], process["restart_taken_back"]), (False, True))
                self.assertEqual(self.request("/api/restart-back", {})[0], 200, "pressed twice")
                self._idle()
                self.assertNotEqual(self.kinds()[-1], "job_started")
                self.assertEqual(self.trial.read_text(), before)
                self.assertLessEqual(len(self.state()["runs"]) - attempts, 1)
                self.assertFalse(self.state()["start_waits"])
                self.assertIsNone(self.state()["start_dropped"])
        self.assertEqual(self.kinds().count("job_started"), 2)
        self._again_and_wait()   # the new attempt runs: nothing is left to take back
        status, _, raw = self.request("/api/restart-back", {})
        self.assertEqual(status, 409)
        self.assertIn("too late", raw.decode())
        self.request("/api/stop", {})
        self._idle()

    def _again_and_wait(self):
        ran = self.kinds().count("job_started")
        self.assertEqual(self.request("/api/again", {"mode": "same-folder", "plan": self.plan()})[0], 202)
        _until(lambda: self.kinds().count("job_started") > ran and self.state()["runs"][-1]["feed"], 60)

    def _start_and_wait_for_work(self):
        os.environ["AJX_DEMO_PACE"] = "8"
        seen = self.state()["plan"]["sha"]
        self.request("/api/start", {"plan": seen})
        _until(lambda: self.state()["runs"] and self.state()["runs"][0]["feed"], 60)
        return seen

    def _idle(self):
        _until(lambda: self.state()["process"]["state"] == "idle" and not self.app.checking.is_set(), 120)

    def test_restart_with_a_changed_plan_is_refused_before_the_run_is_stopped(self):
        for mode in console.AGAIN_MODES:
            with self.subTest(mode=mode):
                if self.kinds().count("job_started"):   # a second mode needs a fresh trial and server
                    self.tearDown()
                    self.setUp()
                seen = self._start_and_wait_for_work()
                self.change_plan()
                now, before = self.plan(), self.trial.read_text()
                for name, body in {
                    "the plan the person saw": {"mode": mode, "plan": seen},
                    "no plan": {"mode": mode},
                    "a null plan": {"mode": mode, "plan": None},
                    "an empty plan": {"mode": mode, "plan": ""},
                    "a plan id cut too short": {"mode": mode, "plan": now[:6]},
                    "accepted warnings": {"mode": mode, "plan": seen, "accept_warnings": True},
                }.items():
                    status, _, raw = self.request("/api/restart", body)
                    message = json.loads(raw)["error"]
                    self.assertEqual((status, "the run goes on" in message), (409, True), (name, raw))
                    if name == "the plan the person saw":
                        for part in ("Look at the Plan tab, then restart", seen[:12], now[:12]):
                            self.assertIn(part, message)
                kinds = self.kinds()
                self.assertEqual([k for k in kinds if k in ("stop_requested", "restart_requested", "run_again")], [])
                self.assertEqual(self.state()["process"]["state"], "running")
                self.assertEqual((kinds.count("approved"), self.trial.read_text()), (1, before))
                os.environ["AJX_DEMO_PACE"] = "0"
                status, _, raw = self.request("/api/restart", {"mode": mode, "plan": now[:12]})
                if mode == "same-folder":
                    # This folder's attempts ran another task text: also refused before the stop.
                    self.assertEqual((status, b"the run goes on" in raw), (400, True), raw)
                    self.assertNotIn("stop_requested", self.kinds())
                    self.assertEqual(self.request("/api/stop", {})[0], 200)
                    self._idle()
                    continue
                # After a look at the Plan tab the page names the new plan, and the restart goes through.
                self.assertEqual(status, 202, raw)
                _until(lambda: self.kinds().count("job_started") == 2, 120)
                self._idle()

    def test_a_plan_that_changes_while_restart_waits_is_never_approved_or_run(self):
        for mode in console.AGAIN_MODES:
            with self.subTest(mode=mode):
                if self.kinds().count("job_started"):
                    self.tearDown()
                    self.setUp()
                seen = self._start_and_wait_for_work()
                self.assertEqual(self.request("/api/restart", {"mode": mode, "plan": seen})[0], 202)
                self.change_plan()   # the old run is still cleaning up
                before = self.trial.read_text()
                self._idle()
                kinds = self.kinds()
                self.assertEqual((kinds.count("approved"), kinds.count("job_started"), kinds.count("run_again")), (1, 1, 0))
                self.assertEqual(self.trial.read_text(), before)
                blocked = [e for e in console.read_entries(self.trial)[0] if e["kind"] == "start_blocked"]
                self.assertIn("plan mismatch", blocked[-1]["reason"])

    def test_a_request_that_starts_a_run_must_name_the_plan(self):
        before = self.trial.read_text()
        for path, body in (
            ("/api/start", {}),
            ("/api/start", {"plan": None, "accept_warnings": True}),
            ("/api/again", {"mode": "fresh-folder"}),
            ("/api/again", {"mode": "same-folder"}),
            ("/api/again", {"mode": "fresh-folder", "plan": self.plan()[:6]}),
            ("/api/again", {"mode": "fresh-folder", "plan": "0" * 64}),
        ):
            status, _, raw = self.request(path, body)
            self.assertEqual((status, b"plan mismatch" in raw), (409, True), (path, body, raw))
        for mode in console.AGAIN_MODES:
            with self.assertRaises(console.Conflict):
                console.run_again(self.trial, actor="agent", via="chat", mode=mode)
        with self.assertRaises(console.Conflict):
            console.start(self.trial, actor="agent", via="chat")
        kinds = self.kinds()
        self.assertEqual(self.trial.read_text(), before)
        self.assertEqual([k for k in kinds if k in ("approved", "job_started", "run_again", "fresh_output")], [])
        self.assertEqual(kinds.count("start_blocked"), 3)   # each refused agent start leaves one line

    def test_run_again_starts_only_the_plan_named_plus_its_own_edit(self):
        spec = lambda: console.load(self.trial)[0]  # noqa: E731
        _, file, rest = console._plan_parts(self.trial, spec())
        self.change_plan()
        _, file2, rest2 = console._plan_parts(self.trial, spec())
        self.assertEqual((file2 == file, rest2 == rest), (True, False))
        self.trial.write_text(console.set_value(self.trial.read_text(), "trial", "repetitions", 2))
        _, file3, rest3 = console._plan_parts(self.trial, spec())
        self.assertEqual((file3 == file2, rest3 == rest2), (False, True))
        self.assertEqual(file3, console.sha256_bytes(self.trial.read_bytes()))
        # The new attempt is started for exactly the id of what run again left on disk.
        entry = console.run_again(self.trial, actor="agent", via="chat", mode="fresh-folder", plan=self.plan(),
                                  on_launch=self.capture)
        self.procs[-1].wait(120)
        approved = [e for e in console.read_entries(self.trial)[0] if e["kind"] == "approved"][-1]["plan"]
        self.assertEqual(approved, self.plan())
        self.assertTrue(approved.startswith(entry["plan"]))

    def test_restart_refuses_a_plan_too_large_to_approve_before_the_stop(self):
        fixture = Path(console.load(self.trial)[0]["task"]["fixture_dir"])
        for i in range(2001):
            (fixture / f"f{i:04d}").write_bytes(b"")
        spec = console.load(self.trial)[0]
        with self.assertRaisesRegex(console.ConsoleError, "too large to fingerprint"):
            console.start(self.trial, actor="agent", via="chat", plan=self.plan(), quote="go", on_launch=self.capture)
        for mode in console.AGAIN_MODES:
            with self.assertRaisesRegex(console.ConsoleError, "too large to fingerprint"):
                console.run_again(self.trial, actor="agent", via="chat", mode=mode, plan=self.plan(), on_launch=self.capture)
            self.assertFalse({"approved", "run_again", "job_started"} & set(self.kinds()))
            with self.assertRaisesRegex(console.ConsoleError, "too large to fingerprint"):
                console._again_preflight(self.trial, mode, self.plan())
            with self.assertRaisesRegex(console.ConsoleError, "the run goes on: .*too large to fingerprint"):
                console._restart_preflight(self.trial, spec, mode, self.plan())

    def test_a_plan_that_changes_while_run_again_sets_up_is_never_approved_or_run(self):
        for mode in console.AGAIN_MODES:
            with self.subTest(mode=mode):
                edit, before = console._write_trial, self.trial.read_text()

                def edit_then_change(*args, **kwargs):
                    saved = edit(*args, **kwargs)
                    if self.trial.read_text() != before:
                        self.change_plan()   # right after AJX's own edit, before the start
                    return saved
                with mock.patch.object(console, "_write_trial", edit_then_change):
                    with self.assertRaisesRegex(console.Conflict, "changed while the new attempt was being set up"):
                        console.run_again(self.trial, actor="agent", via="chat", mode=mode, plan=self.plan(),
                                          on_launch=self.capture)
                kinds = self.kinds()
                self.assertEqual([k for k in kinds if k in ("approved", "job_started")], [])
                self.assertEqual((kinds[-1], self.trial.read_text()), ("start_blocked", before))

    def test_shutdown_stops_the_server_but_not_runs(self):
        status, _, raw = self.request("/api/shutdown", {})
        self.assertEqual(status, 200)
        self.assertIn("ajx console open", json.loads(raw)["reopen"])
        _until(lambda: not self.thread.is_alive(), 10)


class OneYesTest(ServerCase):
    """One yes starts what it names: the counts, a refusal that leaves no trace, and a start that is dropped."""

    def _again(self, mode):
        out, before = self.out(), {p.name for p in self.out().glob("runs/*")}
        entry = console.run_again(self.trial, actor="agent", via="chat", mode=mode, plan=self.plan(), on_launch=self.capture)
        self.assertEqual(self.procs[-1].wait(120), 0, entry)
        return sorted(p.name for p in self.out().glob("runs/*") if self.out() != out or p.name not in before)

    def _start(self):
        console.start(self.trial, actor="agent", via="chat", plan=self.plan(), on_launch=self.capture)
        self.procs[-1].wait(120)

    def _reps(self, n):
        self.trial.write_text(console.set_value(self.trial.read_text(), "trial", "repetitions", n))

    def test_run_again_starts_only_the_new_attempt_and_a_fresh_folder_what_was_planned(self):
        self._start()
        self.assertEqual(self._again("same-folder"), ["demo-r2"])
        self.assertEqual(self._again("same-folder"), ["demo-r3"])
        self.assertEqual(self._again("fresh-folder"), ["demo-r1"])
        self._reps(3)   # raised by hand: two are left
        self.assertEqual([len(x) for x in console.starts(self.trial)], [2, 1, 3, 0])
        self.assertEqual(self._again("same-folder"), ["demo-r4"])
        self.assertEqual(console.starts(self.trial)[0], ["demo-r2", "demo-r3"])
        self._reps(1)   # lowered: a new attempt takes the first number that no attempt has
        self.assertEqual(self._again("same-folder"), ["demo-r2"])

    def test_run_again_plans_no_more_attempts_than_it_names(self):
        # `repetitions` is a count: a number above a gap would plan the gap too, and the next plain run would start it.
        self._start()
        runs = self.out() / "runs"
        shutil.copytree(runs / "demo-r1", runs / "demo-r3", symlinks=True)   # a finished one above a deleted one
        for name in ("demo-r2", "demo-r4", "demo-r9"):   # stopped before they began
            (runs / name).mkdir()
        (runs / "demo-r9" / "notes.md").write_text("mine")   # the person's own
        self.assertEqual((console.starts(self.trial)[1], console.later(self.trial)), (["demo-r2"], ""))
        self._again("same-folder")
        self.assertEqual((console.load(self.trial)[0]["trial"]["repetitions"], console.starts(self.trial)[0]), (2, []))
        self.assertEqual(console.starts(self.trial)[1], ["demo-r4"])   # over the finished one, which starts nothing
        self.assertEqual(console.later(self.trial), "")

    def test_a_gap_that_run_again_plans_is_told_first(self):
        # Where one worker has the number and another has not, the gap cannot be left out. A restart does not start it.
        self._reps(2)
        self._start()
        self._reps(1)
        self.trial.write_text(self.trial.read_text() + '\n[[cells]]\nid = "two"\nharness = "console-demo"\n')
        says = "Later, the next Resume, `ajx run` or `ajx ci` also starts 1 agent (two-r2), because the plan then goes up to attempt 3."
        self.assertEqual((console.since(self.trial, 0)["output"]["run_again"]["later"], console.later(self.trial)), (says, says))
        console.run_again(self.trial, actor="user", via="console", mode="same-folder", plan=self.plan(), left=True,
                          on_launch=lambda proc, entry: proc.wait())
        self.assertEqual(sorted(d.name for d in (self.out() / "runs").iterdir()), ["demo-r1", "demo-r2", "demo-r3", "two-r1", "two-r3"])
        added = [e for e in console.read_entries(self.trial)[0] if e["kind"] == "attempt_added"][-1]
        self.assertEqual(console.describe(added), "Added one attempt per worker: attempts 1 -> 3. " + says)
        self.assertEqual(console.starts(self.trial)[0], ["two-r2"])

    def test_a_report_that_run_again_plans_is_told_first(self):
        self._start()
        write_json(self.out() / "runs" / "demo-r2" / "state.json", {"stages": {"prepare": {"status": "done"}, "execute": {"status": "interrupted"}}})
        third, done = self.out() / "runs" / "demo-r3", {"status": "done"}   # its report is there, and the next run asks for the asks again
        write_json(third / "state.json", {"journey_provenance": "self-narrated", "stages": {
            stage: done for stage in ("prepare", "execute", "normalize", "narrate", "extract", "render")}})
        write_json(third / "asks.json", {"extraction_status": "failed: no answer"})
        (third / "journey.md").write_text("x")
        self.assertIn("also finishes the report for demo-r2, demo-r3, because", console.later(self.trial))
        press = lambda later: self.request("/api/again", {"mode": "same-folder", "plan": self.plan(), "starts": ["demo-r4"], "later": later})  # noqa: E731
        status, _, raw = press("")   # a page that did not say it
        self.assertEqual(status, 409)
        self.assertIn("It is now 1 agent (demo-r4). Later, the next Resume", json.loads(raw)["error"])
        self.assertEqual(press(console.later(self.trial))[0], 202)
        _until(lambda: not self.app.checking.is_set(), 60)

    def test_a_refused_run_again_leaves_the_trial_as_it_was(self):
        before = self.trial.read_text()
        asks = {"status": "ready", "warnings": ["look"], "needs_ack": True}

        def check(trial, actor, plan, *_):
            found = {**asks, "plan": plan}
            console._write_private(console._readiness_path(trial), found)
            return found
        for mode in console.AGAIN_MODES:
            for _ in range(2):
                with mock.patch.object(console, "check", check), self.assertRaisesRegex(console.ConsoleError, "need your acceptance"):
                    console.run_again(self.trial, actor="agent", via="chat", mode=mode, plan=self.plan(), on_launch=self.capture)
                self.assertEqual(self.trial.read_text(), before)
        self.assertTrue(console.readiness(self.trial, self.plan())["current"])   # its warnings can be accepted
        self.assertEqual(console.starts(self.trial)[1], ["demo-r2"])

    def test_the_trial_is_not_touched_while_a_new_attempt_is_checked(self):
        before, seen = self.trial.read_text(), []

        def run_cli(args, timeout, cwd, env=None, *_):
            with mock.patch.dict(os.environ, env):
                spec = console.load(self.trial)[0]
            seen.append((self.trial.read_text() == before, spec["trial"]["repetitions"], console.output_dir(self.trial, spec) == out))
            return {"exit_code": 1, "output": "FAILED", "timed_out": False, "command": ""}
        out = self.out()
        for mode, want in (("same-folder", (True, 2, True)), ("fresh-folder", (True, 1, False))):
            with mock.patch.object(console, "_run_cli", run_cli), self.assertRaisesRegex(console.ConsoleError, "not ready"):
                console.run_again(self.trial, actor="agent", via="chat", mode=mode, plan=self.plan(), on_launch=self.capture)
            self.assertEqual(seen.pop(), want, mode)
        self.assertEqual(list(console.state_dir(self.trial).glob("again-*")), [])

    def test_an_edit_made_during_the_check_is_kept_and_nothing_starts(self):
        for mode in console.AGAIN_MODES:
            def check(trial, *_):
                with open(trial, "a", encoding="utf-8") as f:
                    f.write("# mine\n")
                return {"status": "ready"}
            before = self.trial.read_text()
            with mock.patch.object(console, "check", check), self.assertRaisesRegex(console.Conflict, "changed while"):
                console.run_again(self.trial, actor="agent", via="chat", mode=mode, plan=self.plan(), on_launch=self.capture)
            self.assertEqual(self.trial.read_text(), before + "# mine\n")
        self.assertNotIn("job_started", self.kinds())

    def test_an_edit_that_cannot_be_followed_by_a_run_is_taken_back(self):
        before = self.trial.read_text()
        for name, boom in (("launch", OSError("no space")), ("_plan_parts", None)):
            real = getattr(console, name)

            def fail(*args, **kwargs):
                if boom is None and self.trial.read_text() == before:
                    return real(*args, **kwargs)
                raise boom or OSError("no space")
            with mock.patch.object(console, "check", lambda *_: {"status": "ready"}), mock.patch.object(console, name, fail), \
                    self.assertRaises(OSError):
                console.run_again(self.trial, actor="agent", via="chat", mode="same-folder", plan=self.plan())
            self.assertEqual(self.trial.read_text(), before)

    def _dead_pid(self):
        proc = subprocess.Popen(["/bin/sh", "-c", "exit 0"])
        proc.wait()
        return proc.pid

    def test_a_start_that_died_with_its_console_is_told_later(self):
        console.record(self.trial, "user", "start_requested", pid=self._dead_pid())
        self.assertIn("A start was dropped: the console ended before the run began, so nothing was started.",
                      console.since(self.trial, touch=False)["headline"])
        self.assertEqual(self.kinds().count("start_blocked"), 1)
        console.record(self.trial, "user", "start_requested", pid=os.getpid())
        self.assertIsNone(console.snapshot(self.trial)["start_dropped"])

    def test_each_process_owes_its_own_start(self):
        gone = self._dead_pid()
        console.record(self.trial, "user", "run_again", pid=os.getpid())
        console.record(self.trial, "agent", "run_again", pid=gone)
        stray = console.state_dir(self.trial) / f"again-{gone}-1-trial.toml"
        stray.write_text("")
        entries = lambda: console.read_entries(self.trial)[0]  # noqa: E731
        self.assertTrue(console.reconcile(self.trial, entries()))
        self.assertEqual((stray.exists(), console._own_start(entries())), (False, True))
        console.record(self.trial, "user", "start_blocked", reason="not ready")
        self.assertEqual((console._own_start(entries()), console.reconcile(self.trial, entries())), (False, False))

    def test_an_edit_that_was_taken_back_does_not_count(self):
        spec = {"trial": {"repetitions": 2}}
        for undone in ("attempt_added", "fresh_output"):
            self.assertEqual(console._planned_reps(spec, [
                {"kind": "attempt_added", "repetitions": 2, "planned": 1},
                {"kind": undone, "repetitions": 3, "planned": 1}, {"kind": "again_undone"}]), 1)

    def test_a_full_folder_refuses_before_anything_is_stopped_or_named(self):
        self._reps(console.MAX_ATTEMPTS)
        self.assertEqual([len(x) for x in console.starts(self.trial)[1:3]], [0, console.MAX_ATTEMPTS])
        with self.assertRaisesRegex(console.ConsoleError, "the run goes on: this output folder has no room"):
            console._restart_preflight(self.trial, console.load(self.trial)[0], "same-folder", self.plan())

    def test_a_start_that_reached_its_launch_is_not_called_dropped(self):
        console.record(self.trial, "user", "start_requested", pid=self._dead_pid())
        console.record(self.trial, "user", "approved", plan=self.plan())
        self.assertIsNone(console.snapshot(self.trial)["start_dropped"])
        self.assertNotIn("start_blocked", self.kinds())

    def test_closing_the_console_drops_a_start_only_when_the_page_said_so(self):
        before, go = self.trial.read_text(), threading.Event()
        self.assertEqual(self.request("/api/shutdown", {"drops_start": True})[0], 409)   # its question is no longer true

        def check(trial, actor, *_):
            console.record(trial, actor, "check_started")
            go.wait(30)
            return {"status": "ready"}
        with mock.patch.object(console, "check", check):
            self.assertEqual(self.request("/api/again", {"mode": "same-folder", "plan": self.plan()})[0], 202)
            _until(lambda: "check_started" in self.kinds(), 20)
            self.assertTrue(self.state()["start_waits"])
            self.assertEqual(self.request("/api/report", {})[0], 409)   # no other command beside it
            self.assertEqual(self.request("/api/shutdown", {})[0], 409)
            status, _, raw = self.request("/api/shutdown", {"drops_start": True})
            self.assertEqual((status, json.loads(raw)["dropped"]), (200, True))
            console._end_starts(self.trial, self.app)
            go.set()
            _until(lambda: not self.app.checking.is_set(), 30)
        kinds = self.kinds()
        self.assertEqual((kinds.count("job_started"), kinds.count("approved"), kinds.count("start_blocked")), (0, 0, 1))
        self.assertEqual(self.trial.read_text(), before)

    def test_an_approval_needs_words(self):
        for quote, ok in {"": False, "  \t\n": False, "\u200b\u00a0": False, None: False, "ok": True, "\U0001f44d": True, "\u306f\u3044": True}.items():
            with self.subTest(quote=quote):
                if ok:
                    console.check_quote(quote)
                else:
                    self.assertRaises(console.ConsoleError, console.check_quote, quote)


class StopProofTest(DemoCase):
    """`console stop` signals only a process it has proven to be this trial's console server."""

    def _stand_in(self, *argv):
        proc = subprocess.Popen(list(argv), stdin=subprocess.PIPE)   # the stand-in script blocks reading this
        self.procs.append(proc)
        self.addCleanup(proc.stdin.close)
        return proc

    def _dead_port(self):
        with socket.socket() as sock:
            sock.bind(("127.0.0.1", 0))
            return sock.getsockname()[1]

    def _server_file(self, **info):
        path = console._server_path(self.trial)
        write_json(path, {"port": self._dead_port(), "token": "old", "trial": str(self.trial), **info})
        return path

    def _fake_ajx(self):
        path = self.tmp / "bin" / "ajx"
        path.parent.mkdir()
        path.write_text("#!/bin/sh\nread line\n")
        path.chmod(0o755)
        return str(path)

    def _refused(self, pid, kept=False):
        """No signal: a refusal that names pid. server.json is kept when pid is some console server
        and removed when it is no console server at all."""
        with self.assertRaises(console.ConsoleError) as caught:
            console.stop_console(self.trial)
        for want in (f"process {pid}", "this trial's console", "No signal was sent"):
            self.assertIn(want, str(caught.exception))
        self.assertEqual(console._server_path(self.trial).exists(), kept, str(caught.exception))

    def _still_runs(self, proc):
        time.sleep(0.3)
        return proc.poll() is None

    def test_stop_never_signals_an_unrelated_process_named_by_a_stale_file(self):
        proc = self._stand_in("sleep", "60")
        self._server_file(pid=proc.pid)
        self._refused(proc.pid)
        self.assertTrue(self._still_runs(proc), "the unrelated process was signalled")
        self.assertFalse(console.stop_console(self.trial))

    def test_the_command_says_so_and_exits_2(self):
        proc = self._stand_in("sleep", "60")
        self._server_file(pid=proc.pid)
        res = subprocess.run([sys.executable, str(AJX), "console", "stop", str(self.trial.parent)], capture_output=True,
                             text=True, timeout=60)
        self.assertEqual((res.returncode, res.stdout), (2, ""))
        self.assertTrue(res.stderr.startswith("console: "), res.stderr)
        self.assertIn(f"named process {proc.pid}, which is not this trial's console. No signal was sent", res.stderr)
        self.assertTrue(self._still_runs(proc))

    def test_stop_never_signals_when_the_file_names_no_usable_process(self):
        gone = subprocess.Popen(["true"])
        gone.wait()
        path = console._server_path(self.trial)
        texts = {
            "missing": None, "empty": "", "garbled": '{"pid": 12', "not text": "\xff\xfe", "a list": "[1, 2]",
            "no pid": '{"port": 1}', "pid zero": '{"pid": 0, "port": 1, "token": "x"}',
            "pid one": '{"pid": 1, "port": 1, "token": "x"}', "pid negative": '{"pid": -1, "port": 1, "token": "x"}',
            "pid group": '{"pid": -%d, "port": 1, "token": "x"}' % os.getpid(),
            "pid huge": '{"pid": %d, "port": 1, "token": "x"}' % (2**32 + os.getpid()),
            "pid underscore": '{"pid": "%s", "port": 1, "token": "x"}' % "_".join(str(os.getpid())),
            "nested deep": "[" * 100000,
            "pid text": '{"pid": "soon", "port": 1, "token": "x"}', "pid true": '{"pid": true, "port": 1, "token": "x"}',
            "pid gone": '{"pid": %d, "port": 1, "token": "x"}' % gone.pid,
        }
        def kill(pid, sig):   # a stand-in: this test sends nothing to any process
            if sig != 0:
                self.fail(f"signalled {pid}")
            if pid == gone.pid:
                raise ProcessLookupError

        with mock.patch.object(console.os, "kill", kill):
            for name, text in texts.items():
                path.unlink(missing_ok=True)
                if text is not None:
                    path.write_bytes(text.encode("latin-1"))
                with self.subTest(name):
                    self.assertFalse(console.stop_console(self.trial))
                    self.assertFalse(path.exists())

    def test_stop_finds_the_console_through_a_symlinked_folder(self):
        info = console.open_console(self.trial, open_browser=False)
        self.addCleanup(self._stop_own, info["pid"])
        link = self.tmp / "link"
        link.symlink_to(self.trial.parent, target_is_directory=True)
        self.assertTrue(console.stop_console(link))
        self.assertFalse(console._alive(info["pid"]))

    def _stop_own(self, pid):
        own = console._SPAWNED.pop(pid, None)
        if own and own.poll() is None:
            own.terminate()
            own.wait(10)

    def test_stop_still_stops_a_console_that_does_not_answer(self):
        proc = self._stand_in(self._fake_ajx(), "console", "serve", str(self.trial), "--port", "0")
        _until(lambda: console._serves_trial(proc.pid, self.trial), 5)
        self._server_file(pid=proc.pid)
        self.assertTrue(console.stop_console(self.trial))
        proc.wait(5)

    def test_stop_leaves_a_silent_console_of_another_trial_alone(self):
        other = console.copy_demo(self.tmp / "other")
        proc = self._stand_in(self._fake_ajx(), "console", "serve", str(other), "--port", "0")
        _until(lambda: console._serves_trial(proc.pid, other), 5)
        self._server_file(pid=proc.pid)
        self._refused(proc.pid, kept=True)
        self.assertTrue(self._still_runs(proc), "another trial's console was signalled")

    def test_stop_leaves_another_folders_answering_console_alone(self):
        other = console.copy_demo(self.tmp / "other")
        info = console.open_console(other, open_browser=False)
        self.addCleanup(self._stop_own, info["pid"])
        copied = console._server_path(other).read_bytes()   # as after `cp -r` of a folder with a live console
        console._server_path(self.trial).write_bytes(copied)
        self._refused(info["pid"], kept=True)
        self.assertIsNotNone(console.server_info(other))
        self.assertTrue(console.stop_console(other))

    def test_stop_never_trusts_an_answer_about_a_process_that_is_no_console(self):
        proc = self._stand_in("sleep", "60")

        class Liar(http.server.BaseHTTPRequestHandler):
            def do_GET(self):
                body = json.dumps({"ok": True, "pid": proc.pid, "trial": "/no/such/trial.toml"}).encode()
                self.send_response(200)
                self.send_header("Content-Length", str(len(body)))
                self.end_headers()
                self.wfile.write(body)

            def log_message(self, *args):
                pass

        liar = http.server.HTTPServer(("127.0.0.1", 0), Liar)
        thread = threading.Thread(target=liar.serve_forever, daemon=True)
        thread.start()
        self.addCleanup(lambda: (liar.shutdown(), liar.server_close(), thread.join(5)))
        self._server_file(pid=proc.pid, port=liar.server_address[1])
        self._refused(proc.pid)
        self.assertTrue(self._still_runs(proc), "the unrelated process was signalled")

    def test_stop_checks_the_process_id_in_the_answer(self):
        info = console.open_console(self.trial, open_browser=False)
        self.addCleanup(self._stop_own, info["pid"])
        other = console.copy_demo(self.tmp / "other")
        proc = self._stand_in(self._fake_ajx(), "console", "serve", str(other), "--port", "0")
        _until(lambda: console._serves_trial(proc.pid, other), 5)
        swapped = {k: v for k, v in info.items() if k != "started"}
        swapped["pid"] = proc.pid   # this folder's live console answers, but as another process
        write_json(console._server_path(self.trial), swapped)
        self._refused(proc.pid, kept=True)
        self.assertTrue(self._still_runs(proc) and console._alive(info["pid"]), "a process was signalled")

    def test_stop_stops_the_console_of_another_trial_file_in_the_same_folder(self):
        second = self.trial.with_name("other.toml")
        second.write_text(self.trial.read_text())
        info = console.open_console(second, open_browser=False)
        self.addCleanup(self._stop_own, info["pid"])
        self.assertTrue(console.stop_console(self.trial.parent))
        self.assertFalse(console._alive(info["pid"]))

    def test_stop_reads_a_trial_path_that_holds_the_port_word(self):
        self.trial = console.copy_demo(self.tmp / "my --portfolio")
        proc = self._stand_in(self._fake_ajx(), "console", "serve", str(self.trial), "--port", "0")
        _until(lambda: console._serves_trial(proc.pid, self.trial), 5)
        self._server_file(pid=proc.pid)
        self.assertTrue(console.stop_console(self.trial))
        proc.wait(5)

    def test_a_folder_in_place_of_the_file_is_no_console(self):
        console._server_path(self.trial).mkdir()
        self.assertFalse(console.stop_console(self.trial))
        self.assertFalse(console._server_path(self.trial).exists())

    def test_stop_leaves_a_copied_folders_original_alone_when_its_trial_file_is_gone(self):
        other = console.copy_demo(self.tmp / "other")
        info = console.open_console(other, open_browser=False)
        self.addCleanup(self._stop_own, info["pid"])
        console._server_path(self.trial).write_bytes(console._server_path(other).read_bytes())
        other.rename(other.with_name("trial.toml.bak"))
        self._refused(info["pid"], kept=True)
        self.assertTrue(console._alive(info["pid"]), "the other folder's console was stopped")

    def test_stop_never_trusts_an_answer_about_another_folders_console(self):
        other = console.copy_demo(self.tmp / "other")
        info = console.open_console(other, open_browser=False)
        self.addCleanup(self._stop_own, info["pid"])

        class Liar(http.server.BaseHTTPRequestHandler):
            def do_GET(self):
                body = json.dumps({"ok": True, "pid": info["pid"], "trial": "/no/such/trial.toml"}).encode()
                self.send_response(200)
                self.send_header("Content-Length", str(len(body)))
                self.end_headers()
                self.wfile.write(body)

            def log_message(self, *args):
                pass

        liar = http.server.HTTPServer(("127.0.0.1", 0), Liar)
        thread = threading.Thread(target=liar.serve_forever, daemon=True)
        thread.start()
        self.addCleanup(lambda: (liar.shutdown(), liar.server_close(), thread.join(5)))
        self._server_file(pid=info["pid"], port=liar.server_address[1])
        self._refused(info["pid"], kept=True)
        self.assertTrue(console._alive(info["pid"]), "the other folder's console was stopped")

    def test_stop_ends_a_foreground_console_of_an_older_ajx_too(self):
        # Up to 1.2.3 it has no `console serve` on its command line: only the record names it. It is silent here, as after Ctrl-Z.
        proc = self._stand_in(self._fake_ajx(), "console", "open", "trial.toml", "--foreground")
        _until(lambda: console._served_by(proc.pid)[1] is True, 5)
        began = console.now()
        self._server_file(pid=proc.pid, started_at=began)
        own = console.open_console(self.trial, open_browser=False)["pid"]
        self.addCleanup(self._stop_own, own)
        self.assertNotEqual(own, proc.pid)
        self.assertEqual(len(console.other_ajx_says(self.trial)), 1)
        path = console._server_path(self.trial)
        info = json.loads(path.read_text())
        info["other"]["started_at"] = "2026-01-02T03:04:05.000Z"   # the pid of a dead console went to a later process
        write_json(path, info)
        self.assertEqual(console.other_ajx_says(self.trial), [])
        info["other"]["started_at"] = began
        write_json(path, info)
        self.assertTrue(console.stop_console(self.trial.parent))
        self.assertFalse(self._still_runs(proc) or console._alive(own) or path.exists())

    def test_stop_reads_the_whole_command_line_in_a_narrow_terminal(self):
        with mock.patch.dict(os.environ, {"COLUMNS": "40"}):
            info = console.open_console(self.trial, open_browser=False)
            self.addCleanup(self._stop_own, info["pid"])
            self.assertTrue(console.stop_console(self.trial))

    def test_stop_refuses_a_silent_console_named_by_a_relative_path(self):
        proc = subprocess.Popen([self._fake_ajx(), "console", "serve", "trial.toml", "--port", "0"],
                                stdin=subprocess.PIPE, cwd=self.trial.parent)
        self.procs.append(proc)
        self.addCleanup(proc.stdin.close)
        _until(lambda: console._served_by(proc.pid)[1] is True, 5)
        self._server_file(pid=proc.pid)
        before = os.getcwd()
        os.chdir(self.trial.parent)   # a wrong reading of "trial.toml" against this folder would match
        try:
            self._refused(proc.pid, kept=True)
        finally:
            os.chdir(before)
        self.assertTrue(self._still_runs(proc))

    def test_stop_refuses_when_the_process_table_cannot_be_read(self):
        proc = self._stand_in("sleep", "60")
        self._server_file(pid=proc.pid)
        with mock.patch.object(console, "_ps_command", return_value=None):
            self._refused(proc.pid, kept=True)
        self.assertTrue(self._still_runs(proc))

    def test_stop_stops_the_console_whose_trial_file_was_renamed(self):
        info = console.open_console(self.trial, open_browser=False)
        self.addCleanup(self._stop_own, info["pid"])
        renamed = self.trial.with_name("renamed.toml")
        self.trial.rename(renamed)
        self.assertTrue(console.stop_console(renamed))

    def test_stop_keeps_the_file_of_a_console_under_another_program_name(self):
        with mock.patch.object(console, "_ps_command", return_value="/opt/tool console serve /work/trial.toml --port 0"):
            self.assertEqual(console._served_by(1), ("/work/trial.toml", None))
            proc = self._stand_in("sleep", "60")
            self._server_file(pid=proc.pid)
            self._refused(proc.pid, kept=True)
        self.assertTrue(self._still_runs(proc))

    def test_stop_knows_a_copied_folder_when_the_path_has_bytes_the_process_table_garbles(self):
        odd = console.copy_demo(self.tmp / "ta\tb é")   # `ps` prints the tab as "?"
        info = console.open_console(odd, open_browser=False)
        self.addCleanup(self._stop_own, info["pid"])
        console._server_path(self.trial).write_bytes(console._server_path(odd).read_bytes())
        self._refused(info["pid"], kept=True)
        self.assertTrue(console._alive(info["pid"]), "the other folder's console was stopped")
        self.assertTrue(console.stop_console(odd))

    def test_stop_stops_a_console_that_runs_in_the_foreground(self):
        proc = subprocess.Popen([sys.executable, str(AJX), "console", "open", str(self.trial.parent), "--foreground",
                                 "--no-open"], stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL)
        self.procs.append(proc)
        _until(lambda: console.server_info(self.trial), 30)
        self.assertTrue(console.stop_console(self.trial))
        proc.wait(10)

    def test_a_stop_at_the_first_and_at_the_last_moment_ends_a_console_in_order(self):
        """A console is there for others as soon as server.json is: a stop that comes at once ends it in order. A
        stop sends its signal twice, and the second one can come when the console has cleaned up and only exits."""
        there = console._server_path(self.trial)
        serve = ("import sys, time; sys.path.insert(0, sys.argv[1]); from ajx import console; "
                 "console.serve(sys.argv[2], announce=lambda url: None); time.sleep(1)")
        for sig in (signal.SIGTERM, signal.SIGINT, signal.SIGHUP):
            with self.subTest(sig=sig):
                proc = subprocess.Popen([sys.executable, "-I", "-c", serve, str(HERE.parent / "lib"), str(self.trial)],
                                        stderr=subprocess.DEVNULL)
                self.procs.append(proc)
                end = time.monotonic() + 30
                while not there.exists() and proc.poll() is None and time.monotonic() < end:
                    pass
                proc.send_signal(sig)
                _until(lambda: proc.poll() is not None or not there.exists() and self.kinds()[-1:] == ["console_stopped"], 30)
                time.sleep(0.2)   # serve has returned
                proc.send_signal(sig)
                self.assertEqual((proc.wait(10), there.exists()), (0, False))

    def test_console_kind_reads_command_lines(self):
        for text, want in {
            "/usr/local/bin/ajx console serve /w/trial.toml --port 0": True,
            "/usr/local/bin/ajx console open /w --foreground": True,
            "python3 /s/bin/ajx console /w --foreground": True,
            "/opt/tool console serve /w/trial.toml --port 0": None,
            "sleep 60": False, "vim /home/me/ajx/console.md": False, "[ajx] <defunct>": False, "": False,
        }.items():
            self.assertIs(console._console_kind(text), want, text)
        self.assertIsNone(console._console_kind(None))
        self.assertEqual(console._served_path("/b/ajx console serve /w/my --portfolio/trial.toml --port 0"),
                         "/w/my --portfolio/trial.toml")

    def test_stop_refuses_a_healthy_console_when_the_process_table_says_nothing(self):
        info = console.open_console(self.trial, open_browser=False)
        self.addCleanup(self._stop_own, info["pid"])
        for said in ("", None):   # a ps that knows no -p prints nothing; a missing ps cannot be run
            with self.subTest(said), mock.patch.object(console, "_ps_command", return_value=said):
                self._refused(info["pid"], kept=True)
        self.assertTrue(console._alive(info["pid"]), "the console was signalled")

    def test_stop_reaches_a_foreground_console_past_a_proxy_setting(self):
        proc = subprocess.Popen([sys.executable, str(AJX), "console", "open", str(self.trial.parent), "--foreground",
                                 "--no-open"], stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL)
        self.procs.append(proc)
        _until(lambda: console.server_info(self.trial), 30)
        with mock.patch.dict(os.environ, {"http_proxy": "http://127.0.0.1:9", "HTTP_PROXY": "http://127.0.0.1:9"}):
            os.environ.pop("no_proxy", None)
            os.environ.pop("NO_PROXY", None)
            self.assertTrue(console.stop_console(self.trial))
        proc.wait(10)

    def test_stop_never_takes_a_relative_path_in_an_answer(self):
        proc = subprocess.Popen([self._fake_ajx(), "console", "serve", "trial.toml", "--port", "0"],
                                stdin=subprocess.PIPE, cwd=self.trial.parent)
        self.procs.append(proc)
        self.addCleanup(proc.stdin.close)
        _until(lambda: console._served_by(proc.pid)[1] is True, 5)

        class Liar(http.server.BaseHTTPRequestHandler):
            def do_GET(self):
                body = json.dumps({"ok": True, "pid": proc.pid, "trial": "trial.toml"}).encode()
                self.send_response(200)
                self.send_header("Content-Length", str(len(body)))
                self.end_headers()
                self.wfile.write(body)

            def log_message(self, *args):
                pass

        liar = http.server.HTTPServer(("127.0.0.1", 0), Liar)
        thread = threading.Thread(target=liar.serve_forever, daemon=True)
        thread.start()
        self.addCleanup(lambda: (liar.shutdown(), liar.server_close(), thread.join(5)))
        self._server_file(pid=proc.pid, port=liar.server_address[1])
        before = os.getcwd()
        os.chdir(self.trial.parent)   # a wrong reading of "trial.toml" against this folder would match
        try:
            self._refused(proc.pid, kept=True)
        finally:
            os.chdir(before)
        self.assertTrue(self._still_runs(proc))

    def test_stop_stops_the_console_of_a_folder_moved_after_it_started(self):
        info = console.open_console(self.trial, open_browser=False)
        self.addCleanup(self._stop_own, info["pid"])
        moved = self.tmp / "moved"
        self.trial.parent.rename(moved)
        # A newer folder at the old path with a file for some other process claims nothing.
        (self.trial.parent / ".ajx-console").mkdir(parents=True)
        (self.trial.parent / ".ajx-console" / "server.json").write_text(json.dumps({"pid": os.getpid()}))
        self.assertTrue(console.stop_console(moved))
        self.assertFalse(console._alive(info["pid"]))


class ConsoleListTest(DemoCase):
    def test_list_shows_a_running_console_and_stop_all_stops_it(self):
        info = console.open_console(self.trial, open_browser=False)
        found = [c for c in console.list_consoles() if c["pid"] == info["pid"]]
        self.assertEqual(len(found), 1)
        self.assertEqual(found[0]["url"], info["url"])
        up = []
        with mock.patch.object(console, "list_consoles", return_value=found):  # never touch other consoles
            results = console.stop_all(before=lambda consoles: up.append(console._alive(info["pid"])))
        self.assertEqual([(c["pid"], outcome) for c, outcome, _ in results], [(info["pid"], "stopped")])
        self.assertEqual(up, [True], "the list must be handed over before anything is stopped")
        self.assertIsNone(console.server_info(self.trial))


class ConsoleScanTest(DemoCase):
    """What `console list` and `console stop --all` take for a console. No test here lets the scan see a
    process the test did not start, so no signal can reach another console on this machine."""

    def _only(self, *pids):
        """Hide every process but the given ones from the scan."""
        real = console._list_ps

        def filtered():
            return "\n".join(line for line in (real() or "").split("\n") if line.split()[:1] and line.split()[0] in
                             {str(p) for p in pids})
        patch = mock.patch.object(console, "_list_ps", filtered)
        patch.start()
        self.addCleanup(patch.stop)

    def _end(self, pid):
        """End a console this test opened, by the process handle it has for it."""
        own = console._SPAWNED.pop(pid, None)
        if own and own.poll() is None:
            own.terminate()
            own.wait(10)

    def _canned(self, *looks):
        """The process table reads the given texts, one per look; the last one stays."""
        looks = list(looks)
        patch = mock.patch.object(console, "_list_ps", lambda: looks.pop(0) if len(looks) > 1 else looks[0])
        patch.start()
        self.addCleanup(patch.stop)

    def _signals(self, answers):
        """Stand in for os.kill: note each real signal and answer as told; every pid reads as dead."""
        sent = []

        def kill(pid, sig):
            if sig == 0:
                raise ProcessLookupError
            if sig == signal.SIGCONT:
                raise ProcessLookupError   # the first signal ended it
            sent.append(pid)
            if pid in answers:
                raise answers[pid]
        patch = mock.patch.object(console.os, "kill", kill)
        patch.start()
        self.addCleanup(patch.stop)
        return sent

    def _stand_in(self, *argv, **kwargs):
        proc = subprocess.Popen(argv, stdin=subprocess.PIPE, **kwargs)
        self.addCleanup(proc.wait)
        self.addCleanup(proc.kill)
        self.addCleanup(proc.stdin.close)
        return proc

    def _script(self, name, body):
        folder = self.tmp / name
        folder.mkdir()
        (folder / "ajx").write_text(body)
        (folder / "ajx").chmod(0o755)
        return str(folder / "ajx")

    def _server_file(self, trial, pid, **more):
        with socket.socket() as sock:
            sock.bind(("127.0.0.1", 0))
            port = sock.getsockname()[1]
        write_json(console._server_path(trial), {"port": port, "token": "old", "trial": str(trial), "pid": pid, **more})

    def test_list_takes_only_this_users_real_consoles(self):
        me, other = os.geteuid(), os.geteuid() + 1
        long = "/w/" + "a-very-long-folder-name/" * 40 + "trial.toml"
        rows = [
            f"  101 {me:5} S    00:10 /usr/local/bin/ajx console serve /w/go/trial.toml --port 0",
            f"  102 {me:5} S 1-02:03:04 /usr/bin/python3 /home/u/.claude/skills/ajx/bin/ajx console serve /w/py/trial.toml --port 0",
            f"  103 {me:5} S    00:11 /opt/Python.app/Contents/MacOS/Python -I /skills/ajx/bin/ajx console serve /w/mac/trial.toml --port 7001",
            f"  104 {me:5} S    00:12 ajx console serve {long} --port 0",
            # Started with `console open --foreground`:
            f"  105 {me:5} S+   00:12 /usr/local/bin/ajx console serve /w/fg/trial.toml --port 0 --foreground",
            f"  106 {me:5} S+   00:12 /usr/bin/python3 /s/bin/ajx console serve /w/fg open/trial.toml --port 7002 --foreground --open",
            # The Python launcher of a release package:
            f"  107 {me:5} S    00:11 /usr/bin/python3 -B /s/bin/ajx-python console serve /w/packaged/trial.toml --port 0",
            # Not consoles of this user:
            f"  223 {me:5} S    00:21 vim /s/bin/ajx-python console serve /w/edited/trial.toml",
            f"  201 {other:5} S    00:13 /usr/local/bin/ajx console serve /w/theirs/trial.toml --port 0",
            f"  202 {me:5} S    00:14 bash -c ajx console serve /w/wrapped/trial.toml --port 0; echo done",
            f"  203 {me:5} S    00:15 /bin/sh -c cd /w && /usr/local/bin/ajx console serve /w/wrapped/trial.toml --port 0",
            f"  204 {me:5} S    00:16 vim /notes/ajx console serve ideas.md",
            f"  205 {me:5} S    00:17 grep -r ajx console serve /w",
            f"  206 {me:5} S    00:18 timeout 60 ajx console serve /w/timed/trial.toml --port 0",
            f"  207 {me:5} S    00:19 python3 -c pass /x/ajx console serve /w/c/trial.toml",
            f"  208 {me:5} Z    00:00 [ajx] <defunct>",
            f"  209 {me:5} Z    00:00 (ajx)",
            f"  214 {me:5} Z+   00:00 /usr/local/bin/ajx console serve /w/zombie/trial.toml --port 0",
            f"  210 {me:5} S    00:20 ajx console serve",
            f"  211 {me:5} S    00:21 ajx console open /w/go --foreground",
            f"  219 {me:5} S    00:21 sh -c : ajx console open /w/go --foreground",
            f"  220 {me:5} S    00:21 sh -c : ajx console serve /w/go/trial.toml --port 0 --foreground",
            f"  221 {me:5} S    00:21 timeout 60 ajx console serve /w/go/trial.toml --port 0 --foreground",
            f"  222 {other:5} S    00:21 /usr/local/bin/ajx console serve /w/theirs/trial.toml --port 0 --foreground",
            f"  212 {me:5} S    00:22 /usr/bin/python3 /tools/other console serve /w/x/trial.toml",
            f"    1 {me:5} S    00:23 ajx console serve /w/init/trial.toml",
            f"  215 {me:5} S    00:25 python3 -m ajx console serve /w/module/trial.toml",
            f"  217 {me:5} S    00:28 python3 -c /x/ajx console serve /w/code/trial.toml",
            f"  218 {me:5} S    00:29 python3 -m /x/ajx console serve /w/code/trial.toml",
            f"  216 {me:5} S    00:26 /usr/local/bin/ajx-lint console serve /w/lint/trial.toml",
            f"  4294967297 {me:5} S 00:27 /usr/local/bin/ajx console serve /w/big/trial.toml",
            "garbage", "", "  x y S z ajx console serve /w/bad/trial.toml",
            "  213 notanumber S 00:24 ajx console serve /w/bad/trial.toml",
        ]
        self._canned("\n".join(rows) + "\n")
        got = console.list_consoles()
        self.assertEqual([c["pid"] for c in got], [101, 102, 103, 104, 105, 106, 107])
        self.assertEqual([c["trial"] for c in got], ["/w/go/trial.toml", "/w/py/trial.toml", "/w/mac/trial.toml", long,
                                                     "/w/fg/trial.toml", "/w/fg open/trial.toml", "/w/packaged/trial.toml"])
        self.assertEqual([c["elapsed"] for c in got[:2]], ["00:10", "1-02:03:04"])

    def test_a_foreground_console_is_listed_and_stopped_as_any_other(self):
        """`console open --foreground` goes on as `console serve <absolute trial> --foreground`: a console
        in a terminal is in the list with its folder and link, a second ask reuses it, and stop --all
        stops it; the terminal then gets a last line and exit code 0."""
        folder = self.tmp / "my trials" / "x"
        trial = console.copy_demo(folder)
        ask = [sys.executable, str(AJX), "console", "open", "my trials/x", "--foreground", "--no-open"]
        proc = subprocess.Popen(ask, cwd=self.tmp, stdout=subprocess.PIPE, stderr=subprocess.STDOUT, text=True)
        self.procs.append(proc)
        self.addCleanup(proc.stdout.close)
        info = _until(lambda: console.server_info(trial), 30)
        self.assertEqual((info["pid"], info.get("foreground")), (proc.pid, True))
        self._only(proc.pid)
        got = console.list_consoles()
        self.assertEqual([(c["pid"], c["trial"], c["url"], c["started_at"], c["short"]) for c in got],
                         [(proc.pid, str(trial), info["url"], info["started_at"], console._short(folder))])
        for again in (ask, ask[:5] + ask[6:]):   # with and without --foreground
            res = subprocess.run(again, cwd=self.tmp, capture_output=True, text=True, timeout=60)
            self.assertEqual((res.returncode, res.stderr), (0, ""))
            self.assertIn(f"AJX Console: {info['url']}\nAlready running in a terminal (pid {proc.pid}); it stops after "
                          "30 idle minutes, with Ctrl-C there or with: ajx console stop ", res.stdout)
            self.assertEqual("Not started in this terminal: one trial has one console. Stop that one first to serve "
                             "here.\n" in res.stdout, "--foreground" in again)
            self.assertEqual(console.server_info(trial)["pid"], proc.pid, "a second server took the trial")
        results = console.stop_all(timeout=5)
        self.assertEqual([(c["pid"], outcome) for c, outcome, _ in results], [(proc.pid, "stopped")])
        self.assertEqual(proc.wait(10), 0)
        said = proc.stdout.read()
        self.assertEqual(said, f"AJX Console: {info['url']}\nPress Ctrl-C to stop it; runs keep going.\n"
                               "AJX Console stopped; runs keep going.\n")

    def test_a_foreground_console_names_the_real_trial_in_every_spelling(self):
        """What `console open --foreground` becomes, with a stand-in for the exec: nothing is started."""
        folder = self.tmp / "my trials" / "x"
        trial = console.copy_demo(folder)
        cli = _cli()

        class Became(Exception):
            pass

        def execv(path, argv):
            raise Became(path, argv)
        cases = [
            (folder, ["open", ".", "--foreground"], ["--port", "0", "--foreground", "--open"]),
            (self.tmp, ["open", "my trials/x", "--foreground", "--no-open"], ["--port", "0", "--foreground"]),
            (self.tmp, ["open", "--foreground", "my trials/x/trial.toml", "--no-open"], ["--port", "0", "--foreground"]),
            (folder.parent, ["open", "--no-open", "--port", "7123", "--foreground", "x"], ["--port", "7123", "--foreground"]),
            (self.tmp, ["my trials/x/../x", "--foreground", "--no-open"], ["--port", "0", "--foreground"]),
        ]
        cwd = os.getcwd()
        self.addCleanup(os.chdir, cwd)
        isolated = console._interpreter_flags()   # the interpreter's own flags are kept
        for where, args, tail in cases:
            os.chdir(where)
            with self.subTest(args), mock.patch.object(cli.os, "execv", execv), self.assertRaises(Became) as became:
                cli.main(["console", *args])
            path, argv = became.exception.args
            self.assertEqual((path, argv), (sys.executable, [sys.executable, *isolated, str(AJX), "console", "serve",
                                                             str(trial), *tail]))
        os.chdir(self.tmp)
        with mock.patch.object(cli.os, "execv", execv), contextlib.redirect_stderr(io.StringIO()) as err:
            self.assertEqual(cli.main(["console", "open", "nowhere", "--foreground"]), 2)
        self.assertIn("trial file not found", err.getvalue())
        self.assertFalse(console._server_path(trial).exists())

    def test_a_path_is_shown_in_full_when_no_home_is_known(self):
        with mock.patch.object(Path, "home", side_effect=RuntimeError("Could not determine home directory.")):
            self.assertEqual(console._shell_word("/skills/ajx/bin/ajx-python"), "/skills/ajx/bin/ajx-python")

    def test_a_foreground_console_keeps_the_flags_python_was_started_with(self):
        """-E tells Python to ignore PYTHONPATH: the console that goes on in the terminal must too."""
        seen = self.tmp / "seen"
        (self.tmp / "pp").mkdir()
        (self.tmp / "pp" / "sitecustomize.py").write_text(f"open({str(seen)!r}, 'a').close()\n")
        for flags in (["-E", "-s", "-B"], ["-I"]):
            proc = subprocess.Popen([sys.executable, *flags, str(AJX), "console", "open", "demo", "--foreground", "--no-open"],
                                    cwd=self.tmp, env={**os.environ, "PYTHONPATH": str(self.tmp / "pp")},
                                    stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL)
            self.procs.append(proc)
            info = _until(lambda: proc.poll() is not None or console.server_info(self.trial), 30)
            self.assertIsInstance(info, dict, "the foreground console ended at once")
            command = console._ps_command(proc.pid)
            self.assertTrue(console.stop_console(self.trial))
            self.assertEqual(proc.wait(10), 0)
            self.assertIn(" ".join([*flags, str(AJX), "console", "serve"]), command)
            self.assertFalse(seen.exists(), f"{flags}: code from PYTHONPATH ran")

    def test_a_foreground_console_starts_from_the_python_launcher_of_a_release_install(self):
        """A release install keeps the Python launcher as bin/ajx-python; bin/ajx is the native program
        there. The foreground start must go on with the launcher that runs, not with bin/ajx."""
        skill = self.tmp / "skill"
        shutil.copytree(AJX.parent.parent, skill, ignore=shutil.ignore_patterns("tests", "__pycache__"))
        (skill / "bin" / "ajx").rename(skill / "bin" / "ajx-python")
        (skill / "bin" / "ajx").write_bytes(b"\x7fELF\x00not python")
        launcher = skill / "bin" / "ajx-python"
        proc = subprocess.Popen([sys.executable, str(launcher), "console", "open", "demo", "--foreground", "--no-open"],
                                cwd=self.tmp, stdout=subprocess.PIPE, stderr=subprocess.STDOUT, text=True)
        self.procs.append(proc)
        self.addCleanup(proc.stdout.close)
        info = _until(lambda: proc.poll() is not None or console.server_info(self.trial), 30)
        self.assertIsInstance(info, dict, "the foreground console ended at once")
        self.assertEqual(info["pid"], proc.pid)
        self._only(proc.pid)
        self.assertEqual([(c["pid"], c["trial"], c["url"]) for c in console.list_consoles()],
                         [(proc.pid, str(self.trial), info["url"])])
        self.assertTrue(console.stop_console(self.trial))
        self.assertEqual(proc.wait(10), 0)
        self.assertTrue(proc.stdout.read().endswith("AJX Console stopped; runs keep going.\n"))

    def test_list_shows_a_console_with_a_long_path_when_the_terminal_is_narrow(self):
        dest = self.tmp
        for i in range(8):
            dest = dest / ("long-folder-" * 4 + str(i))
        trial = console.copy_demo(dest)
        with mock.patch.dict(os.environ, {"COLUMNS": "40"}):
            info = console.open_console(trial, open_browser=False)
            self.addCleanup(self._end, info["pid"])
            self._only(info["pid"])
            got = console.list_consoles()
            # What a `ps` without -ww gives for the same process, for the record in the CI log of each system.
            cut = subprocess.run(["ps", "-axo", "pid=,command="], capture_output=True, text=True, errors="replace",
                                 env={k: v for k, v in os.environ.items() if k != "COLUMNS"}).stdout
            cut = [line for line in cut.splitlines() if line.split()[:1] == [str(info["pid"])]]
            print(f"\nnote ({sys.platform}): `ps -axo` without -ww, COLUMNS unset, output to a pipe, shows "
                  f"{len(cut[0]) if cut else 'no'} characters of a console row whose trial path alone has "
                  f"{len(str(trial))}", file=sys.stderr)
        self.assertEqual([(c["pid"], c["trial"], c["url"]) for c in got], [(info["pid"], str(trial), info["url"])])

    def test_stop_all_signals_only_what_is_still_a_console(self):
        me = os.geteuid()

        def row(pid, uid, command):
            return f"{pid:7} {uid:5} Ss 00:10 {command}\n"

        def serve(name):
            return f"/usr/local/bin/ajx console serve /w/{name}/trial.toml --port 0"
        first = (row(3000001, me, serve("refused")) + row(3000002, me, serve("ends")) + row(3000003, me, serve("reused"))
                 + row(3000004, me, serve("gone-at-signal")) + row(3000005, me, serve("fine"))
                 + row(3000006, me + 1, serve("theirs"))
                 + row(4000001, me, "bash -c ajx console serve /w/wrapped/trial.toml; true"))
        # From the second look on: one console has ended and one pid belongs to another program.
        later = (row(3000001, me, serve("refused")) + row(3000003, me, "sleep 600") + row(3000004, me, serve("gone-at-signal"))
                 + row(3000005, me, serve("fine")) + row(3000006, me + 1, serve("theirs")))
        self._canned(first, later)
        sent = self._signals({3000001: PermissionError(1, "Operation not permitted"), 3000004: ProcessLookupError()})
        told = []
        results = console.stop_all(timeout=0.3, before=lambda consoles: told.extend(c["pid"] for c in consoles))
        self.assertEqual(told, [3000001, 3000002, 3000003, 3000004, 3000005])
        self.assertEqual(sent, [3000001, 3000004, 3000005])
        self.assertEqual([(c["pid"], outcome, bool(why)) for c, outcome, why in results],
                         [(3000001, "failed", True), (3000002, "ended", False), (3000003, "ended", False),
                          (3000004, "ended", False), (3000005, "stopped", False)])

    def test_stop_all_leaves_look_alikes_and_says_what_kept_running(self):
        silent, stubborn = console.copy_demo(self.tmp / "silent"), console.copy_demo(self.tmp / "stubborn")
        info = console.open_console(self.trial, open_browser=False)
        self.addCleanup(self._end, info["pid"])
        # A shell whose command line only shows the words of the real console.
        wrapper = self._stand_in("/bin/sh", "-c", f"read line; : ajx console serve {self.trial} --port 0")
        # A console that does not answer, and one that also ignores the signal.
        quiet = self._stand_in(self._script("quiet", "#!/bin/sh\nread line\n"), "console", "serve", str(silent), "--port", "0")
        hung = self._stand_in(self._script("deaf", "#!/bin/sh\ntrap '' TERM\n: > \"$0.ready\"\nread line\n"), "console", "serve",
                              str(stubborn), "--port", "0")
        self._server_file(silent, quiet.pid)
        self._server_file(stubborn, hung.pid)
        _until(lambda: console._serves_trial(quiet.pid, silent) and console._serves_trial(hung.pid, stubborn)
               and (self.tmp / "deaf" / "ajx.ready").exists()
               and " console serve " in (console._ps_command(wrapper.pid) or ""), 5)
        self._only(info["pid"], wrapper.pid, quiet.pid, hung.pid)

        self.assertEqual(sorted(c["pid"] for c in console.list_consoles()), sorted([info["pid"], quiet.pid, hung.pid]))
        outcome = {c["pid"]: result for c, result, _ in console.stop_all(timeout=4)}
        self.assertEqual(outcome, {info["pid"]: "stopped", quiet.pid: "stopped", hung.pid: "failed"})
        self.assertIsNone(console.server_info(self.trial))
        quiet.wait(5)
        time.sleep(0.3)
        self.assertIsNone(wrapper.poll(), "the look-alike wrapper was signalled")
        self.assertIsNone(hung.poll(), "the console reported as not stopped has ended")

    # `console stop <trial>` may say "stopped" or "none running" only when no console of the trial is left,
    # whatever server.json says or whether it exists.

    def _open(self, trial=None):
        info = console.open_console(trial or self.trial, open_browser=False)
        self.addCleanup(self._end, info["pid"])
        return info["pid"]

    def test_stop_finds_a_console_whose_folder_was_cleaned(self):
        trial = console.copy_demo(self.tmp / "my trials" / ("x \u00e9 " + "long-" * 40))
        (self.tmp / "link").symlink_to(trial.parent)
        with mock.patch.dict(os.environ, {"LC_ALL": "C", "COLUMNS": "40"}):   # as in ssh or cron
            pid = self._open(trial)
            shutil.rmtree(trial.parent / console.STATE_DIR)   # as `git clean -fdx` does
            self.assertTrue(console.stop_console(self.tmp / "link"))
            self.assertFalse(console._alive(pid), "the console serves on")
            self.assertFalse(console.stop_console(trial))

    def test_open_after_a_clean_replaces_the_console_that_still_serves(self):
        first = self._open()
        own = console._SPAWNED[first]
        shutil.rmtree(self.trial.parent / console.STATE_DIR)
        second = self._open()
        self.assertIsNotNone(own.poll(), "the first console serves on")
        self.assertTrue(console._alive(second))

    def test_stop_stops_every_console_of_the_folder(self):
        # Two consoles, as an older ajx could leave them; server.json names the last one.
        procs = []
        for _ in range(2):
            proc = self._stand_in(sys.executable, str(AJX), "console", "serve", str(self.trial), "--port", "0",
                                  stdout=subprocess.DEVNULL)
            _until(lambda: (console.server_info(self.trial) or {}).get("pid") == proc.pid, 30)
            threading.Thread(target=proc.wait, daemon=True).start()   # reaped at once, or the stop waits for a zombie
            procs.append(proc)
        self.assertTrue(console.stop_console(self.trial))
        for proc in procs:
            self.assertEqual(proc.wait(2), 0)

    def test_opens_at_the_same_moment_share_one_console(self):
        infos = []
        threads = [threading.Thread(target=lambda: infos.append(console.open_console(self.trial, open_browser=False)))
                   for _ in range(4)]
        for thread in threads:
            thread.start()
        for thread in threads:
            thread.join(60)
        for pid in {info["pid"] for info in infos}:
            self.addCleanup(self._end, pid)
        self.assertEqual((len(infos), len({info["url"] for info in infos})), (4, 1))
        self.assertEqual(sum(bool(info.get("started")) for info in infos), 1)
        self.assertEqual([p for p, _, t in console._scan_consoles() if console._in_folder(t, self.trial)], [infos[0]["pid"]])

    def test_a_frozen_console_is_stopped_or_replaced(self):
        """On macOS a console of the Go CLI that got SIGTERM while it was frozen served on when it was resumed."""
        def freeze():
            pid = self._open()
            own = console._SPAWNED[pid]
            self.addCleanup(lambda: own.poll() is None and own.kill())
            os.kill(pid, signal.SIGSTOP)
            # On a busy machine it still answers for a moment after the signal, and an open then rightly reuses it.
            _until(lambda: subprocess.run(["ps", "-o", "stat=", "-p", str(pid)], capture_output=True,
                                          text=True).stdout.startswith("T"))
            return own
        # A frozen console answers no ping: the test need not wait for that.
        ping = console._ping_identity
        with mock.patch.object(console, "_ping_identity", lambda info, timeout=2: ping(info, 0.3)):
            own = freeze()
            self.assertTrue(console.stop_console(self.trial))
            self.assertIsNotNone(own.poll())
            own = freeze()
            self.assertNotEqual(self._open(), own.pid)
            self.assertIsNotNone(own.poll())

    def test_a_console_that_ignores_the_signal_is_never_called_stopped(self):
        proc = self._stand_in(self._script("deaf", "#!/bin/sh\ntrap '' TERM\n: > \"$0.ready\"\nread line\n"), "console", "serve",
                              str(self.trial), "--port", "0")
        _until(lambda: console._serves_trial(proc.pid, self.trial) and (self.tmp / "deaf" / "ajx.ready").exists(), 5)
        self._server_file(self.trial, proc.pid, ajx=console.__version__)
        want = f"not stopped: process {proc.pid} is a console of this trial and still runs after the signal."
        wait = console._await_end
        with mock.patch.object(console, "_await_end", lambda pid, timeout: wait(pid, 0.3)):
            with self.assertRaisesRegex(console.ConsoleError, re.escape(want)):
                console.stop_console(self.trial)
            with self.assertRaisesRegex(console.ConsoleError, "no new console was started, because .*" + re.escape(want)):
                console.open_console(self.trial, open_browser=False)
        self.assertIsNone(proc.poll())

    def test_stop_signals_only_consoles_of_exactly_this_trial(self):
        folder, me = self.trial.parent, os.geteuid()
        for name in (f"{folder}2", f"{folder} b", folder / "inner"):
            Path(name).mkdir()
        (folder / "second.toml").write_text("")
        rows = [
            (me, f"/usr/local/bin/ajx console serve {self.trial} --port 0"),
            (me, f"/usr/bin/python3 -I /s/bin/ajx console serve {folder} --port 7001 --foreground"),
            (me, f"/usr/bin/python3 /s/bin/ajx-python console serve {self.trial} --port 0 --foreground --open"),
            # No signal for these:
            (me, f"/usr/local/bin/ajx console serve {folder}2/trial.toml --port 0"),
            (me, f"/usr/local/bin/ajx console serve {folder} b/trial.toml --port 0"),
            (me, f"/usr/local/bin/ajx console serve {folder}/inner/trial.toml --port 0"),
            (me + 1, f"/usr/local/bin/ajx console serve {self.trial} --port 0"),
            (me, f"/usr/local/bin/ajx console serve {folder}/second.toml --port 0"),
            (me, f"bash -c sleep 9; : ajx console serve {self.trial} --port 0"),
            (me, f"vim {self.trial}"),
            (me, "vim /notes/ajx console serve ideas.md"),
            (me, f"/usr/local/bin/ajx run {self.trial}"),
            (me, f"/usr/local/bin/ajx console wait {self.trial}"),
            (me, "/usr/local/bin/ajx console serve trial.toml --port 0"),
            (me, f"tail -f {folder}/.ajx-console/server.log"),
        ]
        self.addCleanup(os.chdir, os.getcwd())
        os.chdir(folder)   # a wrong reading of "trial.toml" against this folder would match
        self._canned("".join(f"{3000001 + i} {uid} Ss 00:10 {command}\n" for i, (uid, command) in enumerate(rows)))
        sent = self._signals({})
        self.assertTrue(console.stop_console(self.trial, timeout=0.3))
        self.assertEqual(sent, [3000001, 3000002, 3000003])

    def test_a_copied_folder_gets_a_console_of_its_own(self):
        first = self._open()
        copied = self.tmp / "copy" / "trial.toml"
        shutil.copytree(self.trial.parent, copied.parent)
        shutil.rmtree(self.trial.parent / console.STATE_DIR)   # only the original trial itself says whose console it is
        with self.assertRaisesRegex(console.ConsoleError, f"process {first}, which could not be proven"):
            console.stop_console(copied)
        second = self._open(copied)
        self.assertNotEqual(first, second)
        self.assertEqual(console.server_info(copied)["trial"], str(copied))
        self.assertTrue(console.stop_console(copied))
        self.assertTrue(console._alive(first), "the original's console was stopped")

    def test_the_served_path_of_a_hand_typed_serve(self):
        for tail in ("", " --foreground", " --open --foreground", " --port 7 --open"):
            self.assertEqual(console._served_path("ajx console serve /w/a b" + tail), "/w/a b", tail)

    def test_stop_ends_when_a_new_console_starts_each_time(self):
        self._canned(*[f"{3000000 + n // 2} {os.geteuid()} S 00:10 /b/ajx console serve {self.trial} --port 0\n" for n in range(24)])
        sent = self._signals({})
        with self.assertRaisesRegex(console.ConsoleError, "process 3000005 is a console of this trial that started while"):
            console.stop_console(self.trial)
        self.assertEqual(len(sent), 5)

    def test_stop_leaves_a_pid_that_changed_hands_alone(self):
        me = os.geteuid()
        self._canned(f"3000001 {me} S 00:10 /usr/local/bin/ajx console serve {self.trial} --port 0\n",
                     f"3000001 {me} S 00:10 sleep 600\n")
        sent = self._signals({})
        self.assertFalse(console.stop_console(self.trial))
        self.assertEqual(sent, [])

    def test_stop_names_what_it_could_not_stop(self):
        me = os.geteuid()
        self._canned(f"3000001 {me} S 00:10 /usr/local/bin/ajx console serve {self.trial} --port 0\n"
                     f"3000002 {me} S 00:10 /usr/local/bin/ajx console serve {self.trial} --port 0\n"
                     f"3000003 {me} S 00:10 /My Tools/ajx console serve {self.trial} --port 0\n")
        sent = self._signals({3000001: PermissionError(1, "Operation not permitted")})
        with self.assertRaises(console.ConsoleError) as caught:
            console.stop_console(self.trial, timeout=0.3)
        self.assertEqual(str(caught.exception),
                         "not stopped: process 3000001 is a console of this trial, and the signal was refused; process 3000003 "
                         "names this trial as a console does, but could not be proven to be one, so it got no signal. "
                         "1 other console(s) of this trial stopped. See what is running with: ajx console list")
        self.assertEqual(sent, [3000001, 3000002])

    def test_stop_says_so_when_the_process_table_cannot_be_read(self):
        for name, code, table in (("fails", 1, ""), ("is empty", 0, ""), ("hides this process", 0, "1 0 S 00:01 /sbin/init\n")):
            done = subprocess.CompletedProcess(["ps"], code, stdout=table, stderr="")
            with self.subTest(name), mock.patch.object(console.subprocess, "run", return_value=done), \
                    mock.patch.object(console, "_PROC", self.tmp), \
                    self.assertRaisesRegex(console.ConsoleError, "it is not known which consoles run"):
                console.stop_console(self.trial)

    def test_the_inherited_lock_is_only_the_trial_folder(self):
        release = console.reserve_foreground(self.trial)
        with mock.patch.object(console, "_OPEN_WAIT", 0.1):
            self.assertIsNone(console._open_lock(self.trial), "a second open got the turn too")
            self.assertTrue(os.environ[console._LOCK_ENV])
            release()
            self.assertNotIn(console._LOCK_ENV, os.environ)
            lock = console._open_lock(self.trial)
        self.assertIsNotNone(lock, "the turn was not given back")
        os.close(lock)
        with open(self.trial) as other:
            for value in ("", "x", "1", "-1", "99999", str(other.fileno())):
                os.environ[console._LOCK_ENV] = value
                self.assertIsNone(console._inherited_lock(self.trial), value)
                self.assertNotIn(console._LOCK_ENV, os.environ)
            self.assertTrue(other.read())

    def test_a_zombie_is_no_console(self):
        proc = subprocess.Popen([self._script("gone", "#!/bin/sh\nexit 0\n"), "console", "serve", str(self.trial)])
        self.addCleanup(proc.wait)
        self._server_file(self.trial, proc.pid)
        _until(lambda: subprocess.run(["ps", "-o", "stat=", "-p", str(proc.pid)], capture_output=True,
                                      text=True).stdout.strip().startswith("Z"), 5)
        self._only(proc.pid)
        self.assertEqual(console.list_consoles(), [])
        self.assertIs(console._still_console(proc.pid, str(self.trial)), False)

    def test_a_process_table_that_cannot_be_read_is_said(self):
        self._canned(None)
        for ask in (console.list_consoles, console.stop_all):
            with self.assertRaisesRegex(console.ConsoleError, "it is not known which consoles run"):
                ask()

    @unittest.skipUnless(console._proc_table(), "no /proc on this system")
    def test_proc_stands_in_for_a_missing_ps(self):
        pid = self._open()
        wrapper = self._stand_in("/bin/sh", "-c", f"read line; : ajx console serve {self.trial} --port 0")
        self._only(pid, wrapper.pid)
        with mock.patch.dict(os.environ, {"PATH": str(self.tmp)}):   # no ps here
            got = console.list_consoles()
            self.assertEqual([(c["pid"], c["trial"]) for c in got], [(pid, str(self.trial))])
            self.assertTrue(got[0]["elapsed"].startswith("00:"), got)
            self.assertTrue(console._ps_command(1))
            shutil.rmtree(self.trial.parent / console.STATE_DIR)
            self.assertTrue(console.stop_console(self.trial))
            self.assertEqual(console._ps_command(pid), "")
        self.assertFalse(console._alive(pid))

    def test_open_never_reuses_a_console_whose_trial_file_is_gone(self):
        """A branch switch or a rename: the old page would start the old file when it is back."""
        pid = self._open()
        second = self.trial.rename(self.trial.with_name("b.toml"))
        other = self._open(second)
        self.assertNotEqual(other, pid)
        self.assertFalse(console._alive(pid))
        self.assertEqual(console._ping_identity(console.server_info(second))["trial"], str(second))

    def test_another_trial_file_of_the_folder_is_another_trial(self):
        second = self.trial.with_name("b.toml")
        second.write_bytes(self.trial.read_bytes())
        pid = self._open()
        want = re.escape(f"process {pid} serves {self.trial}. A folder has one console at a time")

        def refused():
            for ask in (lambda: console.open_console(second, open_browser=False), lambda: console.reserve_foreground(second)):
                with self.assertRaisesRegex(console.ConsoleError, want):
                    ask()
            self.assertFalse(console.stop_console(second))
            self.assertTrue(console._alive(pid))
        self.assertIsNone(console.server_info(second), "the other file's console was taken for this one's")
        refused()
        self.assertEqual(console.server_info(self.trial)["pid"], pid)
        shutil.rmtree(self.trial.parent / console.STATE_DIR)
        refused()
        self.assertTrue(console.stop_console(self.trial))
        other = self._open(second)
        self.assertIn(f"ajx console start {console._short(second)} --plan", console.since(second, touch=False)["do_not"][0])
        self._only(other)
        self.assertEqual([c["short"] for c in console.list_consoles()], [console._short(second)])
        self.assertFalse(console.stop_console(self.trial))
        self.assertTrue(console.stop_console(self.trial.parent))
        self.assertFalse(console._alive(other))

    def test_a_ps_that_fails_tells_nothing(self):
        row = f"3000001 {os.geteuid():5} Ss 00:10 /usr/local/bin/ajx console serve /w/a/trial.toml --port 0\n"
        failed = subprocess.CompletedProcess(["ps"], 1, stdout=row, stderr="")
        with mock.patch.object(console.subprocess, "run", return_value=failed), mock.patch.object(console, "_PROC", self.tmp):
            self.assertIsNone(console._list_ps())
            self.assertIsNone(console._still_console(3000001, "/w/a/trial.toml"))

    def test_stop_all_sends_no_signal_when_the_second_look_fails(self):
        row = f"3000001 {os.geteuid():5} Ss 00:10 /usr/local/bin/ajx console serve /w/a/trial.toml --port 0\n"
        self._canned(row, None)
        sent = self._signals({})
        results = console.stop_all(timeout=0.3)
        self.assertEqual(sent, [])
        self.assertEqual([(outcome, why) for _, outcome, why in results],
                         [("failed", "the process table could not be read, so no signal was sent")])


class ShellStartupTest(DemoCase):
    @unittest.skipUnless(shutil.which("zsh"), "zsh not installed")
    def test_skip_keeps_zshenv_out_of_the_tool_shell(self):
        home = self.tmp / "home"
        home.mkdir()
        (home / ".zshenv").write_text("export AWS_PROFILE=from-zshenv\n")
        env = {"HOME": str(home), "PATH": os.environ.get("PATH", ""), "AWS_PROFILE": "from-trial"}
        zsh = shutil.which("zsh")
        self.assertEqual(envcheck.shell_env(zsh, env, self.tmp)["AWS_PROFILE"], "from-zshenv")
        self.assertEqual(envcheck.startup_source("AWS_PROFILE", env), "~/.zshenv line 1")
        quiet = self.tmp / "quiet"
        quiet.mkdir()
        self.assertEqual(envcheck.shell_env(zsh, {**env, "ZDOTDIR": str(quiet)}, self.tmp)["AWS_PROFILE"], "from-trial")

    def test_skip_gives_runs_and_doctor_an_empty_zdotdir(self):
        self.trial.write_text(console.set_value(self.trial.read_text(), "trial", "shell_startup", "skip"))
        spec = specmod.load(self.trial)
        cell = spec["cells"][0]
        auth = specmod.auth_for(spec, cell)
        ctx = envcheck.placeholder_ctx(spec, cell, auth, specmod.runner_for(spec, cell), self.tmp / "doctor")
        self.assertEqual(list(Path(ctx["env"]["ZDOTDIR"]).iterdir()), [])
        self.assertIn("BASH_ENV", ctx["unset_env"])
        self.trial.write_text(console.set_value(self.trial.read_text(), "trial", "shell_startup", "maybe"))
        with self.assertRaises(specmod.SpecError):
            specmod.load(self.trial)


class ShellSyntaxTest(DemoCase):
    def test_bash_only_lifecycle_commands_are_flagged_before_a_run(self):
        text = self.trial.read_text() + '\n[[teardown]]\nname = "diff stacks"\nrun = "comm -13 base.txt <(echo now)"\n'
        self.trial.write_text(text)
        warnings = envcheck.shell_syntax_warnings(specmod.load(self.trial))
        self.assertEqual(len(warnings), 1)
        self.assertIn("process substitution", warnings[0])
        res = subprocess.run([sys.executable, str(AJX), "validate", str(self.trial)], capture_output=True, text=True,
                             timeout=60)
        self.assertIn("WARNING [[teardown]] 1 (diff stacks) uses process substitution", res.stdout)
        self.assertEqual(envcheck.shell_syntax_warnings(specmod.load(HERE.parent / "examples" / "console-demo" / "trial.toml")), [])


class InterruptedCleanupRecoveryTest(unittest.TestCase):
    """The console offers "Retry task cleanup" for a cleanup that was cut, and no longer once it is ok."""

    def test_recovery_offers_cleanup_retry_after_an_interrupted_cleanup(self):
        cut = console._recovery(Path("demo-r1"), {"teardown": {"status": "interrupted"}}, "unfinished", None)
        self.assertEqual([(r["stages"], r["label"], r["command"]) for r in cut],
                         [("teardown,render", "Retry task cleanup", "ajx run <trial> --runs demo-r1 --stages teardown,render")])
        kept = console._recovery(Path("demo-r1"), {"teardown": {"status": "interrupted"}}, "unfinished",
                                 {"status": "deferred_teardown", "confirmed": False})
        self.assertEqual([r["stages"] for r in kept], ["teardown,release,render,archive"])
        left = console._recovery(Path("demo-r1"), {"teardown": {"status": "interrupted"}}, "unfinished",
                                 {"status": "failed", "confirmed": False, "name": "ajx-box"})
        self.assertEqual([(r["stages"], r["why"]) for r in left],
                         [("release,render", "Container ajx-box was not confirmed removed and may still run.")])
        self.assertEqual(console._recovery(Path("demo-r1"), {"teardown": {"status": "interrupted"}}, "unfinished",
                                           {"status": "released", "confirmed": True, "teardown_repeatable": False}), [])
        self.assertEqual(console._recovery(Path("demo-r1"), {"teardown": {"status": "running"}}, "unfinished", None), [])
        self.assertEqual(console._recovery(Path("demo-r1"), {"teardown": {"status": "done"}}, "ok", None), [])


class LastTryTest(unittest.TestCase):
    def test_a_button_says_why_its_last_try_did_not_start(self):
        why = "did not start: demo-r1: put them back:\n  mkdir /a"
        job = lambda n, run: {"n": n, "at": "2026-01-02T00:00:04.000Z", "kind": "job_started", "job": "stages", "run": run, "stages": "teardown,render"}  # noqa: E731
        end = lambda n, text: {"n": n + 1, "at": "2026-01-02T00:00:05.000Z", "kind": "job_finished", "job": "stages",  # noqa: E731
                               "job_n": n, "summary": text}
        early, late = "2026-01-02T00:00:01.000Z", "2026-01-02T00:00:09.000Z"
        for entries, ran, want in (([job(1, "demo-r1"), end(1, why)], early, why), ([job(1, "demo-r2"), end(1, why)], early, None),
                                   ([job(1, "demo-r1"), end(1, "finished")], early, None),
                                   ([job(1, "demo-r1"), end(1, why), job(3, "demo-r1")], early, None),
                                   ([job(1, "demo-r1"), {**end(1, why), "at": None}], early, None), ([job(1, ["demo-r1"]), end(1, why)], early, None),
                                   ([job(1, "demo-r1"), end(1, why)], late, None), ([end(1, why)], early, None)):
            run = {"id": "demo-r1", "stages": [{"name": "teardown", "at": ran}, {"name": "render", "at": None}],
                   "recovery": [{"stages": "teardown,render"}, {"stages": "extract,measure,render"}]}
            console._last_tries([run], entries)
            self.assertEqual((run["recovery"][0].get("last_try") or {}).get("text"), want, entries)
            self.assertNotIn("last_try", run["recovery"][1])
        long = "did not start: " + "x" * 5000
        self.assertTrue(console._entry_view(end(1, long))["text"].endswith(long))


class StopAllCommandTest(unittest.TestCase):
    def test_stop_all_stops_every_console_server_and_no_run(self):
        with tempfile.TemporaryDirectory() as tmp:
            trials = [console.copy_demo(Path(tmp) / name) for name in ("one", "two")]
            infos = [console.open_console(t, open_browser=False) for t in trials]
            ours = [c for c in console.list_consoles() if c["pid"] in {i["pid"] for i in infos}]
            self.assertEqual(len(ours), 2)
            cli = _cli()
            out = io.StringIO()
            with mock.patch.object(cli.consolemod, "list_consoles", return_value=ours), contextlib.redirect_stdout(out):
                self.assertEqual(cli.main(["console", "stop", "all"]), 0)  # never touches consoles outside the test
            self.assertIn("stopped 2 console(s); runs keep going", out.getvalue())
            self.assertTrue(out.getvalue().startswith("stopping 2 console(s):\n  pid "), out.getvalue())
            for t in trials:
                self.assertIsNone(console.server_info(t))

    def _run(self, cli, argv, consoles=()):
        """Run the command with a stand-in for stop_all: it hands over the given list and stops nothing."""
        calls = []

        def fake_stop_all(timeout=5, before=None):
            calls.append(1)
            before(list(consoles))
            # test_why / test_ended: a console this test wants reported as not stopped, or as gone
            return [(c, "failed", c["test_why"]) if "test_why" in c else
                    (c, "ended" if c.get("test_ended") else "stopped", "") for c in consoles]

        out, err = io.StringIO(), io.StringIO()
        with mock.patch.object(cli.consolemod, "stop_all", fake_stop_all), contextlib.redirect_stdout(out), \
                contextlib.redirect_stderr(err):
            try:
                code = cli.main(argv)
            except SystemExit as exc:
                code = exc.code
        return code, out.getvalue(), err.getvalue(), len(calls)

    def test_all_must_be_written_in_full(self):
        cli = _cli()
        for short in ("--al", "--a", "--al=1"):
            with self.subTest(short):
                code, out, err, calls = self._run(cli, ["console", "stop", short])
                typed = short.split("=")[0]
                self.assertEqual((code, out, calls), (2, "", 0))
                self.assertTrue(err.endswith(
                    f"ajx console stop: error: argument --all: write it in full; {typed} is not accepted\n"), err)
        self.assertEqual(self._run(cli, ["console", "stop", "--json", "--al"])[::3], (2, 0))
        # Shortened flags stay accepted everywhere else, also next to --all.
        code, out, _, calls = self._run(cli, ["console", "stop", "--all", "--js"])
        self.assertEqual((code, json.loads(out)["count"], calls), (0, 0, 1))
        with tempfile.TemporaryDirectory() as tmp:
            (Path(tmp) / "matrix-plan.json").write_text("{}")   # an output folder
            code, _, err, _ = self._run(cli, ["status", tmp, "--ta", "1"])
        self.assertEqual(code, 0, err)

    def test_stop_all_says_what_it_stops_first(self):
        with tempfile.TemporaryDirectory() as tmp:
            # here/trials/mine is inside the current folder; herex only shares a name prefix; here/lnk
            # is a link that leads out; here/gone no longer exists.
            root = Path(tmp).resolve()
            here, there = root / "here", root / "there"
            mine, sibling, theirs = here / "trials" / "mine", root / "herex", there / "theirs"
            for d in (mine, sibling, theirs):
                d.mkdir(parents=True)
            (here / "lnk").symlink_to(theirs, target_is_directory=True)
            via = root / "via"   # the current folder is reached through a link, as on macOS
            via.symlink_to(here, target_is_directory=True)
            (here / "dangling").symlink_to(root / "nowhere" / "x")
            consoles = [{"pid": 4242, "trial": str(mine / "trial.toml"), "short": "mine"},
                        {"pid": 77, "trial": str(sibling / "trial.toml"), "short": "sibling"},
                        {"pid": 78, "trial": str(here / "lnk" / "trial.toml"), "short": "linked"},
                        {"pid": 79, "trial": str(via / "gone" / "trial.toml"), "short": "gone"},
                        {"pid": 80, "trial": str(here / "dangling" / "trial.toml"), "short": "dangling"},
                        {"pid": 81, "trial": str(here / "lnk") + "/../trial.toml", "short": "up from a link"}]
            want = ("stopping 6 console(s):\n"
                    "  pid    4242  mine\n"
                    "  pid      77  sibling  (outside the current folder)\n"
                    "  pid      78  linked  (outside the current folder)\n"
                    "  pid      79  gone\n"
                    "  pid      80  dangling  (outside the current folder)\n"
                    "  pid      81  up from a link  (outside the current folder)\n"
                    "stopped 6 console(s); runs keep going\n")
            cli = _cli()
            before = os.getcwd()
            os.chdir(via)
            try:
                for word in ("--all", "all"):
                    self.assertEqual(self._run(cli, ["console", "stop", word], consoles)[:2], (0, want))
                code, out, _, _ = self._run(cli, ["console", "stop", "--all", "--json"], consoles)
            finally:
                os.chdir(before)
            self.assertEqual(code, 0)
            self.assertEqual(json.loads(out), {"count": 6, "consoles": [
                {"folder": str(mine), "other_folder": False, "pid": 4242, "trial": consoles[0]["trial"]},
                {"folder": str(sibling), "other_folder": True, "pid": 77, "trial": consoles[1]["trial"]},
                {"folder": str(theirs), "other_folder": True, "pid": 78, "trial": consoles[2]["trial"]},
                {"folder": str(here / "gone"), "other_folder": False, "pid": 79, "trial": consoles[3]["trial"]},
                {"folder": str(root / "nowhere" / "x"), "other_folder": True, "pid": 80,
                 "trial": consoles[4]["trial"]},
                {"folder": str(there), "other_folder": True, "pid": 81, "trial": consoles[5]["trial"]}]})

    def test_help_comes_before_a_shortened_all(self):
        cli = _cli()
        code, out, _, calls = self._run(cli, ["console", "stop", "-h", "--al"])
        self.assertEqual((code, calls), (0, 0))
        self.assertTrue(out.startswith("usage: ajx console stop"), out)
        for argv in (["console", "stop", "-hh", "--al"],   # -h twice in one word
                     ["console", "stop", "--all", "-h", "--al"], ["console", "stop", "--all", "--he", "--json", "--a"]):
            with self.subTest(argv):
                code, out, _, calls = self._run(cli, argv)
                self.assertEqual((code, calls), (0, 0))
                self.assertTrue(out.startswith("usage: ajx console stop"), out)
        code, out, _, calls = self._run(cli, ["console", "stop", "--all", "--al", "-h"])   # the first one read wins
        self.assertEqual((code, out, calls), (2, "", 0))
        for argv in (["console", "--", "stop", "--al"], ["--", "console", "stop", "--a"],
                     ["console", "--", "stop", "x", "--al"], ["console", "--", "stop", "--al", "--", "--all"],
                     ["console", "--", "stop", "--al", "--all"], ["console", "--", "stop", "--a", "-h"]):
            with self.subTest(argv):
                code, out, err, calls = self._run(cli, argv)
                self.assertEqual((code, out, calls), (2, "", 0), err)   # the sentence differs before Python 3.12
        code, out, _, calls = self._run(cli, ["console", "stop", "--", "--al"])
        self.assertNotEqual(code, 0)
        self.assertEqual((calls, "stopp" in out), (0, False))

    def test_a_pipe_gets_the_list_before_any_console_is_stopped(self):
        cli = _cli()
        seen = []

        class Pipe(io.StringIO):   # like a pipe: text shows only once it is flushed
            def flush(self):
                seen.append(self.getvalue())

        def fake_stop_all(timeout=5, before=None):
            before([{"pid": 4242, "trial": "/x/trial.toml", "short": "x"}])
            self.assertTrue(seen and "pid    4242" in seen[-1], "nothing was flushed before the stop")
            return [({"pid": 4242, "trial": "/x/trial.toml", "short": "x"}, "stopped", "")]

        with mock.patch.object(cli.consolemod, "stop_all", fake_stop_all), contextlib.redirect_stdout(Pipe()):
            self.assertEqual(cli.main(["console", "stop", "--all"]), 0)

    def test_a_missing_current_folder_marks_every_console(self):
        cli = _cli()
        consoles = [{"pid": 4242, "trial": "/x/trial.toml", "short": "x"}]
        with mock.patch.object(cli.Path, "cwd", side_effect=FileNotFoundError):
            code, out, _, _ = self._run(cli, ["console", "stop", "--all"], consoles)
        self.assertEqual(code, 0)
        self.assertIn("  pid    4242  x  (outside the current folder)\n", out)

    def test_a_file_named_all_is_taken_for_a_trial(self):
        with tempfile.TemporaryDirectory() as tmp:
            before = os.getcwd()
            os.chdir(tmp)
            try:
                Path("all").write_text("[trial]\n")
                code, out, _, calls = self._run(_cli(), ["console", "stop", "all"])
            finally:
                os.chdir(before)
        self.assertEqual((code, out, calls), (0, "no console was running for this trial\n", 0))

    def test_stop_all_says_which_consoles_were_not_stopped(self):
        consoles = [{"pid": 4242, "trial": "/x/one/trial.toml", "short": "/x/one"},
                    {"pid": 77, "trial": "/x/two/trial.toml", "short": "/x/two", "test_why": "the signal was refused"},
                    {"pid": 78, "trial": "/x/three/trial.toml", "short": "/x/three", "test_ended": True},
                    {"pid": 79, "trial": "/x/four/trial.toml", "short": "/x/four"}]
        want_err = "console stop: pid 77 (/x/two) was not stopped: the signal was refused\n"
        code, out, err, _ = self._run(_cli(), ["console", "stop", "--all"], consoles)
        self.assertEqual((code, err), (1, want_err))
        self.assertTrue(out.endswith("stopped 2 console(s); runs keep going\n1 console(s) had already ended\n"), out)
        code, out, err, _ = self._run(_cli(), ["console", "stop", "--all", "--json"], consoles)
        self.assertEqual((code, json.loads(out)["count"], err), (1, 4, want_err))

    def test_stop_all_with_nothing_running(self):
        self.assertEqual(self._run(_cli(), ["console", "stop", "--all"])[:2], (0, "no console was running\n"))
