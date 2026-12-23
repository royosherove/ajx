"""A check is judged by all it printed, where the trial says it runs, and by its own exit code."""

import io
import json
import os
import random
import re
import shutil
import signal
import subprocess
import sys
import tempfile
import threading
import time
import unittest
from pathlib import Path
from unittest import mock

import _guard  # noqa: F401, E402  (no test starts a real agent program)

SKILL = Path(__file__).resolve().parents[1]

sys.path.insert(0, str(SKILL / "lib"))

from ajx import environments, outsearch, runner, spec, util  # noqa: E402
from ajx.builtin.generic import ShellCheck  # noqa: E402


def _alive(pid):
    out = subprocess.run(["ps", "-o", "stat=", "-p", str(pid)], capture_output=True, text=True).stdout.strip()
    return bool(out) and not out.startswith("Z")


def _gone(pid, within=5.0):
    end = time.monotonic() + within
    while _alive(pid):
        if time.monotonic() > end:
            return False
        time.sleep(0.05)
    return True


class Folder(unittest.TestCase):
    def setUp(self):
        self.tmp = Path(tempfile.mkdtemp()).resolve()
        self.addCleanup(shutil.rmtree, self.tmp, ignore_errors=True)

    def check(self, run, pattern=None, timeout=30, **more):
        check = {"run": run, "timeout": timeout, "location": "host", **more}
        if pattern is not None:
            check["expect_stdout"] = pattern
        ctx = {"workspace": self.tmp, "env": {}, "check_env": {}, "unset_env": ()}
        return ShellCheck().run(check, ctx)


class WholeOutput(Folder):
    LONG = "i=0; while [ $i -lt 4000 ]; do echo 123456789; i=$((i+1)); done"

    def test_the_first_line_of_a_long_output(self):
        res = self.check(f"echo id,item; {self.LONG}", "^id,item$")
        self.assertEqual((res["passed"], res["detail"], len(res["stdout"])), (True, "exit=0", 8000))

    def test_a_pattern_that_is_not_there_is_said(self):
        for run in ("echo a", self.LONG):
            res = self.check(run, "absent")
            self.assertEqual((res["passed"], res["detail"]), (False, "exit=0; expect_stdout not found"))

    def test_another_exit_code_needs_no_search(self):
        res = self.check(f"echo hit; {self.LONG}; exit 3", "hit")
        self.assertEqual((res["passed"], res["detail"]), (False, "exit=3"))

    def test_over_the_edge_of_two_reads(self):
        res = self.check(f"{self.LONG}; printf 'one tw'; sleep 0.3; printf 'o three'", "^one two three$")
        self.assertTrue(res["passed"], res["detail"])

    def test_line_ends_and_bytes_that_are_not_utf8(self):
        for run, pattern in (("printf 'no line end'", "end$"), ("printf 'ok\\r\\nnext\\r\\n'", "^ok$"),
                             ("printf 'a\\377b\\n'", "^a.b$"), ("printf 'a\\342\\202b\\n'", "^a.b$"),
                             (f"printf 'a\\342\\202b\\r\\n'; {self.LONG}", "^a.b$"),
                             (f"{self.LONG}; printf '\\303'; sleep 0.2; printf '\\251t\\303\\251'", "^été$")):
            with self.subTest(run=run[:40]):
                res = self.check(run, pattern)
                self.assertTrue(res["passed"], res["detail"])

    def test_a_slow_pattern_ends_at_the_limit_and_says_so(self):
        for size in (60, 9000):
            search = outsearch.OutputSearch("(a+)+b", 1)
            with search:
                search.feed(b"a" * size)
                began = time.monotonic()
                passed, note = search.found()
                self.assertLess(time.monotonic() - began, 5)
            self.assertFalse(passed)
            self.assertIn("not all of the output was looked at: the search took longer than 1 seconds", note)
            self.assertIsNotNone(search.child.returncode)

    def test_the_end_is_looked_at_when_a_search_is_given_up(self):
        with outsearch.OutputSearch("(a+)+b", 1) as search:
            search.feed(b"a" * 9000 + b"\nok aab\n")
            self.assertEqual(search.found("ok aab\n"), (True, ""))

    def test_a_slow_search_does_not_hide_the_end_of_the_output(self):
        # The search is slower than ajx waits for a child that holds the output. All of it is still read.
        lines = "import sys\nfor _ in range(8): sys.stdout.write('x' * 99999 + chr(10))\nprint('the end')\n"
        (self.tmp / "many.py").write_text(lines)

        def feed(search, chunk, real=outsearch.OutputSearch.feed):
            time.sleep(1.5 if b"the end" not in chunk and len(chunk) > 60 and not slept else 0)
            slept.append(1) if len(chunk) > 60 else None
            real(search, chunk)

        slept = []
        self.enterContext(mock.patch.object(util, "HELD_SECONDS", 1))
        with mock.patch.object(outsearch.OutputSearch, "feed", feed):
            res = self.check(f"{sys.executable} -I many.py", "^the end$", timeout=60)
        self.assertTrue(res["passed"], res["detail"])

    def test_a_search_that_makes_no_progress_is_given_up(self):
        (self.tmp / "long.py").write_text("print('a' * 33000000)\nprint('b')\n")
        with outsearch.OutputSearch("(a+)+c", 2) as search:
            res = util.run_shell(f"{sys.executable} -I long.py", self.tmp, timeout=60, watch=search.feed)
            self.assertEqual((res["exit_code"], res["stdout"][-3:]), (0, "\nb\n"))
            passed, note = search.found()
        self.assertFalse(passed)
        self.assertIn("slower than the command", note)

    def test_a_slow_pattern_is_not_the_commands_time_limit(self):
        # Until the end of the match is there, this pattern tries again from every line.
        (self.tmp / "log.py").write_text("print('INFO a line of the log, as long as most of them are\\n' * 170000 + 'DONE')")
        res = self.check(f"{sys.executable} -I log.py", "(?s)INFO.*DONE", timeout=20)
        self.assertEqual((res["passed"], res["detail"]), (True, "exit=0"))

    def test_a_slow_search_is_not_the_commands_time(self):
        def feed(search, chunk, real=outsearch.OutputSearch.feed):
            time.sleep(2.5 if b"end" in chunk else 0)
            real(search, chunk)

        with mock.patch.object(outsearch.OutputSearch, "feed", feed):
            res = self.check("echo end; sleep 0.2; echo more", "more", timeout=2)
        self.assertEqual((res["passed"], res["detail"]), (True, "exit=0"))

    def test_a_silent_command_does_not_end_the_search(self):
        # The search child has an alarm for the case that ajx is gone; silence is not that case.
        child = subprocess.Popen([sys.executable, "-I", outsearch.__file__], stdin=subprocess.PIPE,
                                 stdout=subprocess.PIPE)
        child.stdin.write(json.dumps(["wanted", -4, True]).encode() + b"\nwanted\n")  # an alarm of one second
        child.stdin.flush()
        time.sleep(1.5)
        self.assertEqual(child.communicate(b"more\n", timeout=30)[0], b"found")

    def test_a_stop_does_not_wait_for_the_search_in_an_environment(self):
        def stop(signum, frame):
            raise KeyboardInterrupt

        self.addCleanup(signal.signal, signal.SIGALRM, signal.signal(signal.SIGALRM, stop))
        signal.setitimer(signal.ITIMER_REAL, 0.5)
        began, made, real = time.monotonic(), [], subprocess.Popen
        with mock.patch.object(environments.subprocess, "Popen", side_effect=lambda *a, **o: made.append(real(*a, **o)) or made[-1]), \
                self.assertRaises(KeyboardInterrupt):
            environments._tail_process(["/bin/sh", "-c", "echo slow; sleep 30"], self.tmp, 60, dict(os.environ),
                                       watch=lambda chunk: time.sleep(4))
        self.assertLess(time.monotonic() - began, 3.5)
        while not (made[0].stdout.closed and made[0].stderr.closed):  # an unclosed pipe is a warning at a random later moment
            self.assertLess(time.monotonic() - began, 20)
            time.sleep(0.05)

    def test_the_clock_counts_only_what_the_command_can_have_written(self):
        for size, least, most in ((10, 0.9, 5), (100, 0, 0.9)):
            tail = util._Tail(1, lambda chunk: time.sleep(1))
            began, left = time.monotonic(), tail.clock(0.2, 50)
            threading.Thread(target=tail.take, args=(b"x" * size,), daemon=True).start()
            while left() > 0:
                time.sleep(0.02)
            self.assertTrue(least < time.monotonic() - began < most, size)

    def test_a_child_that_writes_without_a_pause_is_waited_for_5_seconds(self):
        began = time.monotonic()
        left = []
        with outsearch.OutputSearch("^absent$", 60) as search:
            res = util.run_shell("yes & echo $! > pid", self.tmp, timeout=60, watch=search.feed, left=left)
            self.assertFalse(search.found()[0])
        self.assertLess(time.monotonic() - began, 20)
        self.assertEqual(res["exit_code"], 0)
        left[0].stop()
        self.assertTrue(_gone(int((self.tmp / "pid").read_text())))

    def test_a_search_without_its_ajx_ends(self):
        child = subprocess.Popen([sys.executable, "-I", outsearch.__file__], stdin=subprocess.PIPE,
                                 stdout=subprocess.DEVNULL)
        self.addCleanup(lambda: child.poll() is None and child.kill())
        child.stdin.write(json.dumps(["(a+)+b", 1, True]).encode() + b"\n" + b"a" * 9000)
        child.stdin.close()
        self.assertEqual(child.wait(30), -signal.SIGALRM)

    def test_a_search_that_cannot_start_is_said(self):
        with mock.patch.object(outsearch.subprocess, "Popen", side_effect=OSError("no more processes")), \
                outsearch.OutputSearch("a", 1) as search:
            search.feed(b"a" * 9000)
            passed, note = search.found()
        self.assertFalse(passed)
        self.assertIn("no more processes", note)

    def test_windows_give_the_answer_of_the_whole_text(self):
        # A small window, so that texts cross many: "found" must be true, "absent" must be true, and a
        # match that was not seen must be told as such.
        rng = random.Random(5)
        patterns = ["^ab$", "a$", "b\\b", "\\Bab", "a.*b", "ab[\\s\\S]*c$", "\\Aab", "c\\Z", "a(?!b)", "(?<=c)ab",
                    "^$", "ab\\n+c", "[^a]c$", "(?i)AB C", "a(?=c)", "b$[\\s\\S]c"]
        seen = set()
        with mock.patch.object(outsearch, "BEFORE", 5):
            for _ in range(3000):
                text = "".join(rng.choice("aabc \n") for _ in range(rng.randrange(0, 120)))
                pattern, stream = rng.choice(patterns), io.BytesIO(text.encode())
                answer = outsearch.search(pattern, lambda _: stream.read(rng.randrange(1, 9)), hold=12)
                real = re.search(pattern, text, re.M) is not None
                seen.add((answer, real))
                if answer == outsearch.FOUND:
                    self.assertTrue(real, (pattern, text))
                elif answer == outsearch.ABSENT or not real:
                    self.assertFalse(real, (pattern, text))
                elif answer == outsearch.LONG:  # only a match longer than the window can be missed
                    self.assertGreater(re.search(pattern, text, re.M).end()
                                       - re.search(pattern, text, re.M).start(), 12, (pattern, text))
        self.assertTrue({("found", True), ("absent", False), ("long", False)} <= seen, seen)


class Location(Folder):
    def load(self, tables="", cell="", **options):
        (self.tmp / "task-prompt.md").write_text("x\n")
        path = self.tmp / "trial.toml"
        path.write_text(f'''[trial]
id = "t"
product = "p"
[task]
prompt_file = "task-prompt.md"
[adapters.quick]
execute = ["true"]
{tables}
[[cells]]
id = "s"
harness = "quick"
{cell}
''')
        return spec.load(path, **options)

    def test_a_place_the_cell_cannot_give_is_refused(self):
        docker, wrapper = '[runner]\ntype = "docker"\nimage = "i"\n', '[runner]\ntype = "wrapper"\nprefix = ["nice"]\n'
        for key in ("verify", "setup", "preflight", "teardown"):
            asks = f'[[{key}]]\nrun = "true"\n[[{key}]]\nrun = "true"\nlocation = "environment"\n'
            for tables, cell in ((docker, ""), (wrapper, ""), ("", 'runner = {type = "docker", image = "i"}')):
                with self.subTest(key=key, tables=tables), self.assertRaises(spec.SpecError) as caught:
                    self.load(tables + asks, cell)
                self.assertIn(f'cell s: {key}[1].location = "environment" needs an environment profile', str(caught.exception))
                self.assertIn('Write location = "host"', str(caught.exception))
            self.load(docker + asks, cleanup_only=True)  # an old run can still be cleaned up and read
            self.load(docker + asks.replace('"environment"', '"host"'))
            self.load(docker + asks.replace('location = "environment"', ""))
            self.load(asks)  # the local runner: the worker runs in the same place


class OwnExitCode(Folder):
    def setUp(self):
        super().setUp()
        self.left = []
        self.enterContext(mock.patch.object(util, "HELD_SECONDS", 1))  # for the commands run in this process
        self.addCleanup(lambda: [left.stop() for left in self.left])

    def pid(self, name="pid"):
        return int((self.tmp / name).read_text())

    def test_a_server_that_holds_the_output(self):
        for code in (0, 7):
            began = time.monotonic()
            res = util.run_shell(f"echo out; sleep 617 & echo $! > pid; exit {code}", self.tmp, timeout=60, left=self.left)
            self.assertLess(time.monotonic() - began, 15)
            self.assertEqual((res["exit_code"], res["timed_out"], res["stdout"]), (code, False, "out\n"))
            self.assertTrue(_alive(self.pid()))
            self.left.pop().stop()
            self.assertTrue(_gone(self.pid()))

    def test_output_that_comes_too_late_is_said(self):
        ctx = {"workspace": self.tmp, "env": {}, "check_env": {}, "unset_env": (), "left_running": self.left}
        check = {"run": "sleep 617 & echo $! > pid", "timeout": 30, "expect_stdout": "late"}
        res = ShellCheck().run(check, ctx)
        self.assertFalse(res["passed"])
        self.assertIn("still held the output 5 seconds after the command ended", res["detail"])
        self.assertIs(res["output_held_open"], True)
        res = ShellCheck().run({**check, "run": "true"}, ctx)
        self.assertEqual(res["detail"], "exit=0; expect_stdout not found")

    def test_a_server_that_does_not_hold_it(self):
        began = time.monotonic()
        util.run_shell("sleep 617 >/dev/null 2>&1 & echo $! > pid", self.tmp, timeout=60, left=self.left)
        self.assertLess(time.monotonic() - began, 4)
        self.left.pop().stop()
        self.assertTrue(_gone(self.pid()))

    def test_a_server_that_ignores_term(self):
        util.run_shell("(trap '' TERM; echo > ready; while :; do sleep 0.2; done) >/dev/null 2>&1 & echo $! > pid; "
                       "while [ ! -e ready ]; do sleep 0.05; done", self.tmp, timeout=60, left=self.left)
        self.left.pop().stop()
        self.assertTrue(_gone(self.pid()))

    def test_a_server_that_keeps_logging_is_read_until_it_is_stopped(self):
        util.run_shell("(while :; do echo log; sleep 0.05; done) & echo $! > pid", self.tmp, timeout=60, left=self.left)
        time.sleep(1)
        self.assertTrue(_alive(self.pid()), "its output was closed")
        self.left.pop().stop()
        self.assertTrue(_gone(self.pid()))

    def test_an_empty_group_is_never_signalled(self):
        util.run_shell("sleep 1 >/dev/null 2>&1 &", self.tmp, timeout=60, left=self.left)
        left = self.left.pop()
        self.assertTrue(left.over.wait(20))
        with mock.patch.object(util.os, "killpg") as killpg:
            left.stop()
        killpg.assert_not_called()

    def test_only_the_commands_group_is_signalled(self):
        util.run_shell("sleep 617 >/dev/null 2>&1 & echo $! > pid", self.tmp, timeout=60, left=self.left)
        group = os.getpgid(self.pid())
        self.assertNotEqual(group, os.getpgrp())
        with mock.patch.object(util.os, "killpg", side_effect=os.killpg) as killpg:
            self.left.pop().stop()
        self.assertEqual({call.args[0] for call in killpg.call_args_list}, {group})
        self.assertTrue(_gone(self.pid()))

    def test_nothing_is_kept_when_nothing_was_left(self):
        util.run_shell("true", self.tmp, timeout=60, left=self.left)
        self.assertEqual(self.left, [])

    def test_a_second_stop_leaves_no_server(self):
        pids = []
        for _ in range(2):
            util.run_shell("(trap '' TERM; echo > ready; while :; do sleep 0.2; done) >/dev/null 2>&1 & echo $! > pid; "
                           "while [ ! -e ready ]; do sleep 0.05; done; rm ready", self.tmp, timeout=60, left=self.left)
            pids.append(self.pid())
        attempt = runner.Run.__new__(runner.Run)
        attempt._check_leftovers = list(self.left)
        with mock.patch.object(util.Leftover, "_gone", side_effect=KeyboardInterrupt), \
                self.assertRaises(KeyboardInterrupt):
            attempt._stop_check_leftovers()
        self.assertEqual([pid for pid in pids if not _gone(pid)], [])

    def _run(self, tables, stages="prepare,execute,verify,teardown", stop_when=None):
        (self.tmp / "task-prompt.md").write_text("x\n")
        (self.tmp / "trial.toml").write_text(f'''[trial]
id = "t"
product = "p"
workspace_root = "{self.tmp}/ws"
[task]
prompt_file = "task-prompt.md"
[adapters.quick]
execute = ["/bin/sh", "-c", "true"]
{tables}
[[cells]]
id = "s"
harness = "quick"
''')
        proc = subprocess.Popen([sys.executable, "-I", str(SKILL / "bin" / "ajx"), "run", str(self.tmp / "trial.toml"),
                                 "--stages", stages], cwd=self.tmp, stdin=subprocess.DEVNULL,
                                stdout=subprocess.PIPE, stderr=subprocess.STDOUT, text=True)
        self.addCleanup(lambda: proc.poll() is None and proc.kill())
        if stop_when:
            end = time.monotonic() + 60
            while not stop_when.exists() and time.monotonic() < end:
                time.sleep(0.05)
            proc.send_signal(signal.SIGINT)
        out, _ = proc.communicate(timeout=120)
        verify = self.tmp / "ajx-reports" / "p" / "t" / "runs" / "s-r1" / "verify.json"
        return out, json.loads(verify.read_text()) if verify.exists() else None

    def server(self, rest="", output=">/dev/null 2>&1"):
        return f'[[verify]]\nrun = "sleep 617 {output} & echo $! > {self.tmp}/pid{rest}"\ntimeout = 60\n'

    def test_a_later_check_and_the_teardown_still_have_the_server(self):
        self.addCleanup(lambda: _alive(self.pid()) and os.kill(self.pid(), signal.SIGKILL))
        out, verify = self._run(self.server() + f'''[[verify]]
run = "kill -0 $(cat {self.tmp}/pid)"
[[teardown]]
run = "kill -0 $(cat {self.tmp}/pid) && echo yes > {self.tmp}/teardown"
''')
        self.assertEqual((verify["outcome"], [c["detail"] for c in verify["checks"]]), ("succeeded", ["exit=0"] * 2), out)
        self.assertTrue((self.tmp / "teardown").exists(), out)
        self.assertTrue(_gone(self.pid(), 1), "the server outlived ajx")

    def test_ctrl_c_in_a_later_check(self):
        self.addCleanup(lambda: _alive(self.pid()) and os.kill(self.pid(), signal.SIGKILL))
        self._run(self.server() + f'[[verify]]\nrun = "echo > {self.tmp}/second; sleep 30"\n', stop_when=self.tmp / "second")
        self.assertTrue(_gone(self.pid(), 1), "the server outlived ajx")

    def test_ctrl_c_while_ajx_waits_for_the_output(self):
        self.addCleanup(lambda: _alive(self.pid()) and os.kill(self.pid(), signal.SIGKILL))
        self._run(self.server(f"; echo > {self.tmp}/ended", output=""), stop_when=self.tmp / "ended")
        self.assertTrue(_gone(self.pid(), 1), "the server outlived ajx")

    def test_checks_run_again_after_the_teardown(self):
        self._run(self.server("; echo ExpiredToken >&2"))
        self.assertTrue(_gone(self.pid(), 1))
        (self.tmp / "pid").unlink()
        self._run(self.server("; echo ExpiredToken >&2"), "verify")
        self.addCleanup(lambda: _alive(self.pid()) and os.kill(self.pid(), signal.SIGKILL))
        self.assertTrue(_gone(self.pid(), 1), "the server outlived ajx")


if __name__ == "__main__":
    unittest.main()
