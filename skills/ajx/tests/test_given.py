"""An attempt that goes on where a value that it began with is missing or is another one: what its commands print is not written
down, and their verdict counts. internal/parity/given_parity_test.go has the same for both CLIs, also one after the other."""

import json
import os
import re
import secrets
import shutil
import subprocess
import sys
import tempfile
import unittest
from pathlib import Path
from unittest import mock

sys.dont_write_bytecode = True
ROOT = Path(__file__).resolve().parents[1]
sys.path.insert(0, str(ROOT / "lib"))

import _guard  # noqa: E402  (no test starts a real agent program)
import _testenv  # noqa: F401, E402  (own HOME, TMPDIR and sign-in variables)

from ajx import base, given, kept, known_values, runner  # noqa: E402

TRIAL = """[trial]
id = "t"
product = "demo"
workspace_root = {ws}
output_dir = "out"
timeout_seconds = 60
shell_startup = "skip"
[task]
prompt_file = "task.md"
[adapters.w]
execute = ["sh", "-c", "echo client key=$OPENAI_API_KEY >> dev.log"]
[auth.k]
type = "openai-api"
[[cells]]
id = "c"
harness = "w"
auth = "k"
[[verify]]
name = "seen"
run = "cat dev.log"
expect_stdout = "client key=Zq7"
[[verify]]
name = "refused"
run = "echo AccessDenied for $(cat dev.log) >&2; exit 1"
[[teardown]]
run = "echo ExpiredToken $(cat dev.log) >&2; exit 1"
location = "host"
"""


class GivenTest(unittest.TestCase):
    def setUp(self):
        temp = tempfile.TemporaryDirectory(prefix="ajx-given-")
        self.addCleanup(temp.cleanup)
        self.root = Path(temp.name).resolve()
        (self.root / "task.md").write_text("x\n")
        self.trial = self.root / "trial.toml"
        self.trial.write_text(TRIAL.format(ws=json.dumps(str(self.root / "ws"))))
        self.run_dir = self.root / "out/runs/c-r1"
        self.key, self.new = ("Zq7" + secrets.token_hex(12) for _ in range(2))

    def ajx(self, stages, run="c-r1", **env):
        base = {name: value for name, value in os.environ.items() if name != "OPENAI_API_KEY"}
        for _ in range(2):
            done = subprocess.run([sys.executable, "-I", str(ROOT / "bin" / "ajx"), "run", str(self.trial), "--runs", run, *(["--stages", stages] if stages else [])],
                                  capture_output=True, text=True, timeout=120, stdin=subprocess.DEVNULL, env={**base, **env})
            yes = re.search("(?:OPENAI_API_KEY|OLD) (?:has another value|is set, and was not) .*`touch ([^`]+)`", done.stdout + done.stderr)
            if not yes or run != "c-r1":
                break
            Path(yes[1]).touch()   # another key is asked about first
        return done.stdout + done.stderr

    def later(self, **env):
        said = self.ajx("verify,teardown", **env)
        checks = json.loads((self.run_dir / "verify.json").read_text())["checks"]
        self.assertEqual([check["passed"] for check in checks], [True, False], said)   # the verdicts are what they were
        self.assertTrue(checks[1]["auth_errors"][0].startswith("AccessDenied"), checks)
        self.assertEqual(json.loads((self.run_dir / "state.json").read_text())["teardown"]["status"], "auth_errors")
        shown = {str(path.relative_to(self.root)) for path in (self.root / "out").rglob("*") if path.is_file() and self.key in path.read_text(errors="replace")}
        return said, checks[0]["stdout"], shown | ({"the terminal"} if self.key in said else set())

    def test_a_value_that_is_gone_or_another_one(self):
        for env in ({}, {"OPENAI_API_KEY": self.new}):
            with self.subTest(another=bool(env)):
                self.setUp()
                self.ajx("prepare,execute", OPENAI_API_KEY=self.key)
                said, stdout, shown = self.later(**env)
                self.assertEqual(shown, set())
                self.assertIn("a value of OPENAI_API_KEY that ajx does not find here", stdout)
                self.assertEqual(said.count("what its commands print is not kept"), 1, said)

    def test_the_output_is_kept_where_the_value_is(self):
        for env in ({"OPENAI_API_KEY": self.key}, {"OPENAI_API_KEY": self.new, "OLD": self.key}):
            with self.subTest(under_another_name=len(env) > 1):
                self.setUp()
                env = {name: self.key if name == "OLD" or len(env) == 1 else self.new for name in env}
                self.ajx("prepare,execute", OPENAI_API_KEY=self.key)
                said, stdout, shown = self.later(**env)
                self.assertEqual((stdout, shown), ("client key=<redacted>\n", set()))
                self.assertNotIn("not kept", said)

    def test_nobody_can_test_a_guess_with_the_mark(self):
        self.ajx("prepare,execute", OPENAI_API_KEY=self.key)
        first = json.loads((self.run_dir / "state.json").read_text())["given"]
        (self.root / ".ajx-console/settings.key").unlink()
        said, _, shown = self.later_without_cleanup()
        self.assertEqual(shown, set())   # its marks cannot be read any more
        self.assertIn("settings.key", said)
        second = json.loads((self.run_dir / "state.json").read_text())["given"]
        self.assertEqual([list(marks.values()) for marks in second.values()], [["OPENAI_API_KEY"]] * 2)
        self.assertFalse({mark for marks in first.values() for mark in marks} & {mark for key, marks in second.items() if key not in first for mark in marks})

    def test_what_another_attempt_was_given(self):
        # The first attempt left its key in a log of the machine. The check deletes the reports, with the marks and the key of the marks, before it prints.
        show = f"cat '{self.root}/app.log'"
        text = self.trial.read_text().replace("timeout_seconds = 60", "timeout_seconds = 60\nrepetitions = 2").replace(">> dev.log", f">> '{self.root}/app.log'").replace("cat dev.log", show) \
            .replace('run = "cat ', f"run = \"rm -rf '{self.root}/out/runs/c-r1' '{self.root}/.ajx-console'; cat ")
        for env, kept in (({}, False), ({"OPENAI_API_KEY": self.new}, False), ({"OPENAI_API_KEY": self.key}, True), ({"OPENAI_API_KEY": self.new, "OLD": self.key}, True)):
            with self.subTest(kept=kept, names=sorted(env)):
                key, new, texts = self.key, self.new, []
                self.setUp()
                self.key, self.new = key, new
                self.trial.write_text(text.replace(text.partition("cat '")[2].partition("/app.log")[0], str(self.root))
                                      + "".join(f'[[{part}]]\nname = "n"\nrun = "cat {self.root}/app.log || true"\n'.replace('name = "n"\n' if part == "setup" else "\0", "") for part in ("preflight", "setup")))
                self.ajx("prepare,execute,verify,teardown", OPENAI_API_KEY=self.key)
                said = self.ajx("prepare,execute,verify,teardown", "c-r2", **env)
                for path in sorted((self.root / "out").rglob("*")):
                    if path.is_file():
                        self.assertNotIn(self.key, path.read_text(errors="replace"), path)
                run = self.root / "out/runs/c-r2"
                texts = [json.loads((run / f"{name}.json").read_text()) for name in ("preflight", "setup")]
                texts = [texts[0][0]["stdout"], texts[1][0]["stdout"], json.loads((run / "verify.json").read_text())["checks"][0]["stdout"]]
                for one in texts:
                    self.assertTrue(one.startswith("client key=<redacted>\n" if kept else "not kept: an earlier run of this trial was given a value of OPENAI_API_KEY that ajx"), (one, said))
                self.assertEqual(said.count("what its commands print is not kept"), int(not kept), said)

    def test_an_attempt_that_is_prepared_again(self):
        # The sign-in check of the first try fails, and the person sets another key.
        self.trial.write_text(self.trial.read_text() + f'[[preflight]]\nname = "in"\nrun = "echo key=$OPENAI_API_KEY >> {self.root}/app.log; cat {self.root}/app.log; exit 1"\n')
        self.ajx("", OPENAI_API_KEY=self.key)
        said = self.ajx("", OPENAI_API_KEY=self.new)
        text = (self.run_dir / "preflight.json").read_text()
        self.assertNotIn(self.key, text + said)
        self.assertIn("not kept: an earlier run of this trial was given a value of OPENAI_API_KEY", text, said)

    def test_a_version_that_is_hidden_is_still_compared(self):
        spec = {"path": str(self.trial), "trial": {"output_dir": str(self.root / "out")}, "cells": []}
        run = mock.Mock(state={}, run_dir=self.root / "out/runs/c-r2")
        run.spec = spec
        with mock.patch.object(given, "_why", lambda run: ("not kept: ...", "")):
            shown = given.version(run, "tool 1", "tool 1")
        self.assertRegex(shown, r"^<redacted> \[hidden part [0-9a-f]{12}-[0-9a-f]{4}\]$")
        self.assertEqual([runner.same_version(spec, shown, line) for line in ("tool 1", "tool 2")], [True, False])

    def test_a_trial_folder_that_nobody_can_write(self):
        self.trial.write_text(self.trial.read_text().replace("timeout_seconds = 60", "timeout_seconds = 60\nrepetitions = 2"))
        (self.root / ".ajx-console").write_text("in the way")
        self.assertNotIn("could not write .ajx-console/settings.key", self.ajx("prepare,execute,verify", OPENAI_API_KEY=self.key))
        self.assertEqual(self.ajx("prepare,execute,verify", "c-r2", OPENAI_API_KEY=self.key).count("could not write .ajx-console/settings.key"), 1)
        self.assertEqual(json.loads((self.root / "out/runs/c-r2/verify.json").read_text())["checks"][0]["stdout"], "client key=<redacted>\n")

    EVERYWHERE = """[trial]
id = "t"
product = "demo"
workspace_root = "{r}/ws"
output_dir = "out"
timeout_seconds = 60
repetitions = 2
shell_startup = "skip"
product_version_cmd = "cat {o}/version"
[task]
prompt_file = "task.md"
identity_cmd = "cat {o}/app.log"
[adapters.w]
execute = ["sh", "-c", "test ! -e {o}/late || {{ cat {o}/app.log >&2; echo second line >&2; exit 4; }}"]
version = ["cat", "{o}/app.log"]
[auth.k]
type = "openai-api"
identity_cmd = ["cat", "{o}/app.log"]
[[preflight]]
name = "p"
run = "test ! -e {o}/early || {{ echo AccessDenied $(cat {o}/app.log) >&2; exit 1; }}"
[[cells]]
id = "c"
harness = "w"
auth = "k"
"""

    def command(self, *args, **env):
        fakes = self.root / "fakes"   # doctor asks the reporter's claude for its version
        fakes.mkdir(exist_ok=True)
        _guard.fake_versions(fakes)
        env["PATH"] = f"{fakes}{os.pathsep}{os.environ['PATH']}"
        base = {name: value for name, value in os.environ.items() if name != "OPENAI_API_KEY"}
        done = subprocess.run([sys.executable, "-I", str(ROOT / "bin" / "ajx"), *args], capture_output=True, text=True, timeout=120, stdin=subprocess.DEVNULL, env={**base, **env})
        return done.stdout + done.stderr

    def test_every_other_text_that_a_command_prints(self):
        # An earlier key stands in a log of the machine. Every command of the trial prints it, and the worker fails with it.
        for env, kept in (({"OPENAI_API_KEY": self.new}, False), ({"OPENAI_API_KEY": self.key}, True), ({"OPENAI_API_KEY": self.new, "OLD": self.key}, True)):
            with self.subTest(names=sorted(env), kept=kept):
                key, new = self.key, self.new
                self.setUp()
                self.key, self.new, outside = key, new, self.root / "outside"
                outside.mkdir()
                (outside / "app.log").write_text(f"client key={key}\n")
                (outside / "version").write_text("tool 1\n")
                self.trial = self.root / "trial" / "trial.toml"
                self.trial.parent.mkdir()
                (self.trial.parent / "task.md").write_text("x\n")
                self.trial.write_text(self.EVERYWHERE.format(r=self.root, o=outside))
                out, stages = self.trial.parent / "out", "prepare,execute,verify,teardown,archive,normalize"
                self.ajx(stages, OPENAI_API_KEY=key)
                (outside / "late").touch()
                said = {"doctor": self.command("doctor", str(self.trial), **env), "run": self.ajx(stages, "c-r2", **env)}
                said["later"] = self.command("console", "since", str(self.trial), "--cursor", "0")   # the key is in no variable of that shell
                (outside / "early").touch()
                (outside / "version").write_text(f"tool {key}\n")
                said |= {"preflight": self.command("doctor", str(self.trial), **env), "version": self.ajx(stages, "c-r2", **env)}
                for name, text in said.items():
                    self.assertNotIn(key, text, name)
                for path in self.trial.parent.rglob("*"):
                    if path.is_file() and path.name != "execute.stderr.txt":   # what the worker printed stays as it came
                        self.assertNotIn(key, path.read_text(errors="replace"), path)
                self.assertIn(key, (out / "runs/c-r2/execute.stderr.txt").read_text())
                record = json.loads((out / "runs/c-r2/environment.json").read_text())
                self.assertEqual(record["harness"]["version_before"] == record["harness_version_after"], True, record["harness"])
                texts = [record["task_identity"]["output"], record["auth"]["identity"], record["harness"]["version_before"], json.loads((out / "runs/c-r2/state.json").read_text())["execute"]["error_text"]]
                for one in texts:
                    self.assertTrue(one.startswith("client key=<redacted>" if kept else "not kept: an earlier run of this trial was given a value of OPENAI_API_KEY"), one)
                self.assertTrue(record["task_identity"]["ok"])
                self.assertIn("could not start: " + ("client key=<redacted>" if kept else "not kept: "), said["later"])
                self.assertIn("preflight p: FAILED (exit 1: AccessDenied" + (" client key=<redacted>)" if kept else " (the rest is not kept: "), said["preflight"])
                self.assertRegex(said["version"], r"another version of the product \(c-r1: 'tool 1' -> '" + ("tool <redacted>" if kept else "<redacted> \\[hidden part"))
                self.assertEqual("not kept" in "".join(said.values()), not kept, said)

    def test_the_line_of_the_console_for_an_attempt_of_an_older_ajx(self):
        self.trial.write_text(self.trial.read_text().replace(">> dev.log", ">&2; exit 4"))
        self.ajx("prepare,execute,normalize", OPENAI_API_KEY=self.key)
        state = json.loads((self.run_dir / "state.json").read_text())
        self.assertEqual(state["execute"].pop("error_text"), "client key=<redacted>")
        (self.run_dir / "state.json").write_text(json.dumps(state))
        for env, line in (({}, "not kept: this attempt was given a value of OPENAI_API_KEY"), ({"OPENAI_API_KEY": self.key}, "client key=<redacted>")):
            said = self.command("console", "state", str(self.trial), **env)
            self.assertNotIn(self.key, said)
            self.assertIn(f'"error": "{line}', said)

    def test_a_setup_that_brings_the_settings_of_the_project(self):
        # Its key is in no shell. In the same shell the next attempt and doctor have every text.
        settings = json.dumps({"env": {"SHOP_API_TOKEN": self.key}})
        (self.root / "settings.txt").write_text(settings)
        self.trial.write_text(self.trial.read_text().replace("timeout_seconds = 60", "timeout_seconds = 60\nrepetitions = 2").replace("[task]", '[task]\nidentity_cmd = "echo me-the-account"')
                              + f"[[setup]]\nrun = \"mkdir .claude; cat '{self.root}/settings.txt' > .claude/settings.json\"\n")
        for run in ("c-r1", "c-r2"):
            said = self.ajx("prepare,execute,verify,teardown,archive", run, OPENAI_API_KEY=self.new)
            self.assertEqual(json.loads((self.root / "out/runs" / run / "environment.json").read_text())["task_identity"]["output"], "me-the-account", said)
        said = self.command("doctor", str(self.trial), OPENAI_API_KEY=self.new)
        self.assertEqual((said.count("me-the-account"), said.count("not kept")), (2, 0), said)

    def test_the_console_shows_no_piece_of_a_key(self):
        class Agent(base.Harness):
            def progress(self, run_dir, stage="execute", limit=10):
                return [{"kind": "text", "text": text}]
        run, key = mock.Mock(run_dir=self.root), "Zq7" + secrets.token_hex(12)
        known_values.note("SHOP_API_KEY", key)
        self.addCleanup(known_values._values.discard, key)
        with mock.patch.object(given, "_why", lambda run: ("", "")):
            text = ("word " * 60)[:185] + key[:12] + "..."   # as the agents' adapters cut it
            self.assertNotIn(key[:6], given.worker_error(run, Agent(), None))
            (self.root / "execute.stderr.txt").write_text(f"sent {key[:12]}")
            self.assertNotIn(key[:6], given.worker_error(run, None, None))

    def test_the_number_of_a_version_stays(self):
        run = mock.Mock(run_dir=self.root / "out/runs/c-r2")
        known_values.note("SHOP_API_KEY", self.key)
        self.addCleanup(known_values._values.discard, self.key)
        with mock.patch.object(given, "_why", lambda run: ("", "")):   # a plugin's own version() has hidden nothing
            self.assertEqual([give(run, f"9 {self.key} 9") for give in (given.answer, given.program_version)], ["9 <redacted> 9"] * 2)
        with mock.patch.object(given, "_why", lambda run: ("not kept: ...", "")):
            self.assertEqual(given.answer(run, "x" * 300 + " the token has expired\nmore"), "token has expired (the rest is not kept: ...)")   # doctor's verdict needs it
            self.assertEqual(given.answer(run, "\x1b[31mAccessDenied\x1b[0m for x"), "AccessDenied (the rest is not kept: ...)")
            self.assertEqual(given.answer(run, "identity check failed (exit 3): oh-no"), "identity check failed (exit 3): not kept: ...")
            self.assertEqual([given.program_version(run, text) for text in ("2.1.4 (Claude Code)", "git version 2.40.1", "key Zq7.1.2", "unavailable (exit 1)", "unavailable (login x)")],
                             ["2.1.4 (the rest is not kept)", "2.40.1 (the rest is not kept)", "not kept: ...", "unavailable (exit 1)", "not kept: ..."])

    def later_without_cleanup(self):
        said = self.ajx("verify", OPENAI_API_KEY=self.key)
        if yes := re.search("settings.key` is gone.*`touch ([^`]+)`", said):   # nothing can be compared then
            Path(yes[1]).touch()
            said = self.ajx("verify", OPENAI_API_KEY=self.key)
        text = (self.run_dir / "verify.json").read_text()
        return said, text, {"verify.json"} if self.key in text else set()

    def test_an_attempt_of_an_older_ajx_is_told_once(self):
        self.ajx("prepare,execute", OPENAI_API_KEY=self.key)
        state = json.loads((self.run_dir / "state.json").read_text())
        del state["given"], state["run_token"]   # the first ones kept none
        (self.run_dir / "state.json").write_text(json.dumps(state))
        told = [self.ajx("verify", OPENAI_API_KEY=self.key).count("did not note which keys and passwords it was given") for _ in range(2)]
        self.assertEqual(told, [1, 0])
        self.assertTrue(json.loads((self.run_dir / "verify.json").read_text())["checks"][0]["passed"])   # and did not crash

    def test_an_attempt_that_lost_its_state(self):
        """Fault H968: matrix-plan.json has the marks too, and one line says so when nothing has them."""
        self.trial.write_text(self.trial.read_text().replace("timeout_seconds = 60", "timeout_seconds = 60\nrepetitions = 2").replace("cat dev.log", f"cat '{self.root}/app.log'"))
        for form in ("gone", "cut", "folder", "both"):
            with self.subTest(form):
                shutil.rmtree(self.root / "out", ignore_errors=True)
                self.ajx("prepare,execute,verify,teardown", OPENAI_API_KEY=self.key)
                (self.root / "app.log").write_text(f"client key={self.key}\n")
                if form == "cut":
                    (self.run_dir / "state.json").write_text('{"given": {')
                elif form == "folder":
                    shutil.rmtree(self.run_dir)
                else:
                    (self.run_dir / "state.json").unlink()
                shutil.rmtree(kept.home(), ignore_errors=True)   # its cleanup failed, so ajx still has a copy
                if form == "both":
                    plan = json.loads((self.root / "out/matrix-plan.json").read_text())
                    del plan["met"]["given"]
                    (self.root / "out/matrix-plan.json").write_text(json.dumps(plan))
                said = self.ajx("prepare,execute,verify,teardown", "c-r2", OPENAI_API_KEY=self.new)
                stdout = json.loads((self.root / "out/runs/c-r2/verify.json").read_text())["checks"][0]["stdout"]
                self.assertEqual("cannot read which keys and passwords c-r1 was given" in said, form == "both", said)
                self.assertEqual((self.key in said + stdout, stdout.startswith("not kept: an earlier run")), (form == "both", form != "both"), (said, stdout))

    def test_an_attempt_that_only_a_copy_still_has(self):
        """Fault B1 of hunt 18: a cleanup is owed, or ajx was killed, and the reports are deleted. ajx's own copy tells which key was given."""
        self.ajx("prepare,execute,verify,teardown", OPENAI_API_KEY=self.key)
        (self.root / "app.log").write_text(f"client key={self.key}\n")
        shutil.rmtree(self.root / "out")
        self.trial.write_text(self.trial.read_text() + f"""[[preflight]]\nname = "p"\nrun = "cat '{self.root}/app.log'; exit 1"\nlocation = "host"\n""")
        for key, line in ((self.new, "not kept: an earlier run"), (self.key, "client key=<redacted>")):
            said = self.command("doctor", str(self.trial), OPENAI_API_KEY=key)
            self.assertIn(line, said)
            self.assertNotIn(self.key, said)
        self.trial.write_text(self.trial.read_text().partition("[[preflight]]")[0].replace("cat dev.log", f"cat '{self.root}/app.log'"))
        said = self.ajx("prepare,execute,verify", OPENAI_API_KEY=self.new)   # an attempt of the same name
        text = (self.run_dir / "verify.json").read_text()
        self.assertIn("not kept: an earlier run", text)
        self.assertNotIn(self.key, said + text)

    def test_the_products_version_after_the_worker(self):
        plain = self.trial.read_text()
        for command, after in (("echo tool 1.2.3", "tool 1.2.3"), ("cat dev.log", "<redacted> [hidden part ")):
            with self.subTest(command):
                self.setUp()
                self.trial.write_text(plain.replace(str(json.loads(plain.partition("workspace_root = ")[2].partition("\n")[0])), str(self.root / "ws"))
                                      .replace("[task]", f'product_version_cmd = "{command}"\n[task]').replace("[[teardown]]", '[[setup]]\nrun = "echo $OPENAI_API_KEY > dev.log"\n[[teardown]]', 1))
                self.ajx("prepare", OPENAI_API_KEY=self.key)
                said = self.ajx("execute,verify,teardown,normalize", OPENAI_API_KEY=self.new)
                text = (self.run_dir / "environment.json").read_text()
                self.assertTrue(str(json.loads(text)["product_version_after"]).startswith(after), said)
                self.assertNotIn(self.key, text)

    def test_what_a_check_of_the_trials_own_read(self):
        plugins = self.root / "plugins"
        plugins.mkdir()
        (plugins / "mine.py").write_text("""from ajx.base import Check
from ajx.plugins import register

@register("check", "mine")
class Mine(Check):
    def run(self, check, ctx):
        text = open(str(ctx["workspace"]) + "/dev.log").read()
        return {"passed": True, "detail": text, "note": text, "no_program": text, text: 1, "more": [text], "stderr": "AccessDenied for " + text}
""")
        self.trial.write_text(self.trial.read_text().replace('name = "seen"\nrun = "cat dev.log"\nexpect_stdout = "client key=Zq7"', 'name = "seen"\ntype = "mine"'))
        self.ajx("prepare,execute", OPENAI_API_KEY=self.key)
        said = self.ajx("verify,teardown,render", OPENAI_API_KEY=self.new)
        check = json.loads((self.run_dir / "verify.json").read_text())["checks"][0]
        self.assertEqual((check["passed"], check["detail"].partition(":")[0], check["auth_errors"][0].partition(" ")[0]), (True, "not kept", "AccessDenied"), said)
        self.assertEqual([path.name for path in (self.root / "out").rglob("*") if path.is_file() and self.key in path.read_text(errors="replace")], [])
        self.assertNotIn(self.key, said)


if __name__ == "__main__":
    unittest.main()
