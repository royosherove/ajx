"""An attempt that goes on where a value that it began with is missing or is another one: what its commands print is not written
down, and their verdict counts. internal/parity/given_parity_test.go has the same for both CLIs, also one after the other."""

import json
import os
import re
import secrets
import subprocess
import sys
import tempfile
import unittest
from pathlib import Path

sys.dont_write_bytecode = True
ROOT = Path(__file__).resolve().parents[1]
sys.path.insert(0, str(ROOT / "lib"))

import _guard  # noqa: F401, E402  (no test starts a real agent program)
import _testenv  # noqa: F401, E402  (own HOME, TMPDIR and sign-in variables)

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

    def ajx(self, stages, **env):
        base = {name: value for name, value in os.environ.items() if name != "OPENAI_API_KEY"}
        for _ in range(2):
            done = subprocess.run([sys.executable, "-I", str(ROOT / "bin" / "ajx"), "run", str(self.trial), "--runs", "c-r1", "--stages", stages],
                                  capture_output=True, text=True, timeout=120, stdin=subprocess.DEVNULL, env={**base, **env})
            yes = re.search("(?:OPENAI_API_KEY|OLD) (?:has another value|is set, and was not) .*`touch ([^`]+)`", done.stdout + done.stderr)
            if not yes:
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
                self.assertEqual(said.count("what its checks and its cleanup print is not kept"), 1, said)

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

    def test_the_products_version_after_the_worker(self):
        plain = self.trial.read_text()
        for command, after in (("echo tool 1.2.3", "tool 1.2.3"), ("cat dev.log", "unavailable (not kept")):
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
