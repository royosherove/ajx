"""A lifecycle or check command that hits its time limit, or is cancelled, leaves no process behind."""

import os
import shutil
import signal
import subprocess
import sys
import tempfile
import threading
import time
import unittest
import weakref
from pathlib import Path
from unittest import mock

import _guard  # noqa: F401, E402  (no test starts a real agent program)

SKILL = Path(__file__).resolve().parents[1]

sys.path.insert(0, str(SKILL / "lib"))

from ajx import environments, util  # noqa: E402
from ajx.base import probe_command  # noqa: E402
from ajx.util import run_shell  # noqa: E402

NAP = "sleep 613"  # the long-lived child every shape ends in
BASH = "/bin/bash"  # for `set -m`: dash, the /bin/sh of Debian and Ubuntu, has no job control without a terminal


def _state(pid):
    """`ps` state letters of a pid; "" when it is gone (the same call on Linux and macOS)."""
    out = subprocess.run(["ps", "-o", "stat=", "-p", str(pid)], capture_output=True, text=True)
    return out.stdout.strip()


def _alive(pid):
    state = _state(pid)
    return bool(state) and not state.startswith("Z")


def _gone(pid, within=5.0):
    end = time.monotonic() + within
    while _alive(pid):
        if time.monotonic() > end:
            return False
        time.sleep(0.05)
    return True


class ShellTimeoutCase(unittest.TestCase):
    def setUp(self):
        # Resolved: on macOS the temporary folder sits behind a link.
        self.tmp = Path(tempfile.mkdtemp()).resolve()
        self.addCleanup(shutil.rmtree, self.tmp, ignore_errors=True)
        self.pidfile = self.tmp / "child.pid"
        self.addCleanup(util.clear_stop)
        self.addCleanup(self._stop_leftover)
        # The child records its own pid, then becomes the long sleep.
        self.child = f"sh -c 'echo $$ > {self.pidfile}; exec {NAP}'"

    def _child_pid(self, within=10.0):
        end = time.monotonic() + within
        while time.monotonic() < end:
            text = self.pidfile.read_text().strip() if self.pidfile.exists() else ""
            if text:
                return int(text)
            time.sleep(0.05)
        self.fail("the child never started")

    def _stop_leftover(self):
        """A failing test must not leave its sleep behind: stop it by pid, only when it is still that sleep."""
        if not self.pidfile.exists() or not self.pidfile.read_text().strip():
            return
        pid = int(self.pidfile.read_text())
        out = subprocess.run(["ps", "-o", "command=", "-p", str(pid)], capture_output=True, text=True).stdout
        if NAP in out or str(self.tmp) in out:
            os.kill(pid, signal.SIGKILL)

    def _script(self, name, body):
        path = self.tmp / name
        path.write_text("#!/bin/sh\n" + body + "\n")
        path.chmod(0o755)
        return path

    def _run_to_the_limit(self, command, shell=None):
        """The time limit has to come while the child runs. One that came before the child started says
        nothing (seen with `make` on Macs), so the command then gets a longer one."""
        for limit in (2, 10, 60):
            res = run_shell(command, self.tmp, timeout=limit, shell=shell)
            if not res["timed_out"] or self.pidfile.exists() and self.pidfile.read_text().strip():
                break
        return res


class TimeLimitLeavesNothing(ShellTimeoutCase):
    def _timed_out_and_gone(self, command, shell=None):
        res = self._run_to_the_limit(command, shell)
        self.assertTrue(res["timed_out"], res)
        self.assertIsNone(res["exit_code"], res)
        pid = self._child_pid()
        self.assertTrue(_gone(pid), f"child {pid} of {command!r} outlived the time limit")
        return res

    def test_pipe(self):
        self._timed_out_and_gone(f"{self.child} | cat")

    def test_script_that_starts_a_script(self):
        inner = self._script("inner.sh", self.child)
        outer = self._script("outer.sh", str(inner))
        self._timed_out_and_gone(str(outer))

    @unittest.skipUnless(shutil.which("make"), "needs make")
    def test_make(self):
        (self.tmp / "Makefile").write_text(f"test:\n\techo $$$$ > {self.pidfile}; exec {NAP}\n")
        self._timed_out_and_gone("make test")

    def test_background_child_the_shell_waits_for(self):
        self._timed_out_and_gone(f"{self.child} & wait")

    def test_background_child_of_a_shell_that_already_exited(self):
        # The shell is gone; the child holds the output pipes. The answer is the shell's exit code, and
        # what stays belongs to the caller (setUp stops it here).
        res = run_shell(f"{self.child} & exit 4", self.tmp, timeout=60)
        self.assertEqual((res["exit_code"], res["timed_out"]), (4, False))
        self.assertTrue(_alive(self._child_pid()))

    def test_a_child_in_a_group_of_its_own(self):
        self._timed_out_and_gone(f"set -m; {self.child} & wait", BASH)
        self.pidfile.unlink()
        self._timed_out_and_gone(f"set -m; ({self.child} &) & sleep 612", BASH)  # its parent has ended

    @unittest.skipUnless(shutil.which("timeout"), "needs timeout")
    def test_timeout_in_the_middle_of_a_script(self):
        self._timed_out_and_gone(f"echo a; timeout 300 {self.child}; echo b")

    @unittest.skipUnless(sys.platform.startswith("linux") and shutil.which("setsid"), "Linux ends these too")
    def test_a_child_in_a_session_of_its_own_whose_parent_is_known(self):
        self._timed_out_and_gone(f"echo a; setsid -w {self.child}; echo b")

    def test_a_leftover_in_a_group_of_its_own_ends_when_it_is_stopped(self):
        left = []
        run_shell(f"set -m; {self.child} >/dev/null 2>&1 & while [ ! -s {self.pidfile} ]; do sleep 0.05; done",
                  self.tmp, timeout=60, left=left, shell=BASH)
        self.assertTrue(_alive(self._child_pid()))
        self.assertEqual([one.stop() for one in left], [[]])
        self.assertTrue(_gone(self._child_pid()))

    def test_a_profiles_setup_command_may_leave_a_server_in_a_group_of_its_own(self):
        start = f"set -m; {self.child} >/dev/null 2>&1 & while [ ! -s {self.pidfile} ]; do sleep 0.05; done"
        for end, stays in (("", True), ("; sleep 30", False)):
            res = environments._tail_process([BASH, "-c", start + end], self.tmp, 2 if end else 60, dict(os.environ))
            self.assertEqual(res["timed_out"], not stays)
            self.assertEqual(_alive(self._child_pid()), stays)
            self._stop_leftover()
            self.pidfile.unlink()

    def test_a_version_command_takes_its_other_groups_along(self):
        probe = probe_command([BASH, "-c", f"set -m; {self.child} & wait"], 2)
        self.assertTrue(probe["timed_out"])
        self.assertTrue(_gone(self._child_pid()))

    def test_nobody_else_is_signalled(self):
        other = subprocess.Popen(["sleep", "60"], start_new_session=True)
        self.addCleanup(other.wait)
        self.addCleanup(other.kill)
        self._timed_out_and_gone(f"set -m; {self.child} & wait", BASH)
        self.assertIsNone(other.poll())
        for session in (-1, 0, 1, os.getsid(0)):
            self.assertEqual(util._session_members(session, False), ({}, []))

    def test_what_cannot_be_ended_is_named(self):
        real = util._Member.send

        def refuse(member, signum):
            if member.pid == self._child_pid():
                raise PermissionError(1, "not permitted")
            return real(member, signum)
        stray = []
        with mock.patch.object(util._Member, "send", refuse):
            run_shell(f"set -m; {self.child} & wait", self.tmp, timeout=2, stray=stray.append, shell=BASH)
        self.assertEqual([one["pid"] for one in stray], [self._child_pid()])
        self.assertIn("sleep", stray[0]["name"])
        self.assertTrue(util.stray_runs(stray[0]))
        self.assertFalse(util.stray_runs({**stray[0], "id": "1"}))
        self._stop_leftover()
        self.assertTrue(_gone(stray[0]["pid"]))
        self.assertFalse(util.stray_runs(stray[0]))

    def test_children_that_ignore_term(self):
        self._timed_out_and_gone(f"trap '' TERM; {self.child} | cat")

    def test_output_before_the_time_limit_is_kept(self):
        res = self._timed_out_and_gone(f"echo before; echo oops >&2; {self.child} | cat")
        self.assertEqual((res["stdout"], res["stderr"]), ("before\n", "oops\n"))

    def test_a_child_in_a_session_of_its_own_is_out_of_reach_and_does_not_hang_ajx(self):
        # Known limit, the same in the Go CLI: such a child left the session ajx made and its parent has ended, so
        # nothing says any more whose it is, and ajx does not signal it. ajx must still answer, without waiting for that child.
        escape = self._script("escape.py", "")
        escape.write_text("import os, sys, time\nif os.fork():\n    os._exit(0)\nos.setsid()\n"
                          f"open({str(self.pidfile)!r}, 'w').write(str(os.getpid()))\ntime.sleep(613)\n")
        began = time.monotonic()
        res = run_shell(f"{sys.executable} -I {escape}; sleep 611", self.tmp, timeout=1)
        self.assertTrue(res["timed_out"], res)
        self.assertLess(time.monotonic() - began, 12)  # the limit, then 5 seconds for the output
        pid = self._child_pid()
        self.assertTrue(_alive(pid))
        os.kill(pid, signal.SIGKILL)
        self.assertTrue(_gone(pid))


    def test_nothing_is_read_for_an_escaped_child_that_keeps_writing(self):
        # It left the group, so it is not signalled. But ajx must not collect its output for ever: its
        # pipe is closed, no thread stays, and the child ends at its next write.
        escape = self._script("escape.py", "")
        escape.write_text("import os, time\nif os.fork():\n    os._exit(0)\nos.setsid()\n"
                          f"open({str(self.pidfile)!r}, 'w').write(str(os.getpid()))\n"
                          "for _ in range(3000):\n    os.write(1, b'x' * 1000)\n    time.sleep(0.01)\n")
        before = set(threading.enumerate())   # those of an earlier test can still be ending, so their number says nothing
        res = run_shell(f"{sys.executable} -I {escape}; sleep 611", self.tmp, timeout=1)
        self.assertTrue(res["timed_out"], res)
        end = time.monotonic() + 5
        while (stays := set(threading.enumerate()) - before) and time.monotonic() < end:
            time.sleep(0.02)
        self.assertEqual(stays, set())
        self.assertTrue(_gone(self._child_pid()), "the pipe of the escaped child is still being read")


class AnswersStay(ShellTimeoutCase):
    def test_a_command_that_ends_keeps_its_code_and_output(self):
        res = run_shell("echo out; echo err >&2; exit 7", self.tmp, timeout=30)
        self.assertEqual((res["exit_code"], res["timed_out"], res["stdout"], res["stderr"]), (7, False, "out\n", "err\n"))
        self.assertEqual(sorted(res), ["cmd", "exit_code", "started_at", "stderr", "stdout", "stopped_at", "timed_out"])

    def test_tails(self):
        res = run_shell("i=0; while [ $i -lt 3000 ]; do echo 123456789; echo 123456789 >&2; i=$((i+1)); done", self.tmp)
        self.assertEqual((len(res["stdout"]), len(res["stderr"])), (8000, 4000))

    def test_a_missing_folder_is_reported_not_raised(self):
        res = run_shell("true", self.tmp / "absent", timeout=5)
        self.assertEqual((res["exit_code"], res["timed_out"], res["stdout"]), (None, False, ""))
        self.assertTrue(res["stderr"].startswith("FileNotFoundError: "), res)

    def test_no_time_limit(self):
        res = run_shell("echo out", self.tmp, timeout=None)
        self.assertEqual((res["exit_code"], res["timed_out"], res["stdout"]), (0, False, "out\n"))

    def test_newlines_and_bad_bytes_read_as_before(self):
        res = run_shell("printf 'a\\377b\\r\\nc'", self.tmp, timeout=30)
        self.assertEqual(res["stdout"], "a\ufffdb\nc")
        res = run_shell("printf 'a\\377b\\r\\nc'; sleep 611", self.tmp, timeout=1)
        self.assertEqual((res["timed_out"], res["stdout"]), (True, "a\ufffdb\r\nc"))

    def test_a_shell_that_closed_its_output_still_has_a_time_limit(self):
        res = self._run_to_the_limit(f"exec >&- 2>&-; {self.child}")
        self.assertEqual((res["exit_code"], res["timed_out"]), (None, True))
        self.assertTrue(_gone(self._child_pid()))

    def test_another_shell(self):
        res = run_shell("echo $0", self.tmp, timeout=30, shell="/bin/sh")
        self.assertEqual((res["exit_code"], res["stdout"]), (0, "/bin/sh\n"))


class OnlyItsOwnGroup(ShellTimeoutCase):
    def test_the_command_runs_in_a_group_of_its_own(self):
        res = run_shell("echo $$; ps -o pgid= -p $$", self.tmp, timeout=30)
        shell_pid, group = (int(v) for v in res["stdout"].split())
        self.assertEqual(group, shell_pid)
        self.assertNotEqual(group, os.getpgrp())

    def test_no_signal_when_the_command_ended(self):
        with mock.patch.object(util.os, "killpg") as killpg:
            run_shell("true", self.tmp, timeout=30)
            run_shell("exit 3", self.tmp, timeout=30)
        killpg.assert_not_called()

    def test_no_signal_once_the_shell_is_collected(self):
        # A collected pid can be handed to another process: a stop that comes then sends nothing.
        def attempt():
            with self.assertRaises(KeyboardInterrupt):
                run_shell("kill -INT $$", self.tmp, timeout=30)

        real = time.sleep  # run_shell first sleeps after it collected this command

        def nap(seconds):
            if threading.current_thread() is thread:  # one that an earlier test left behind may sleep too
                util.request_stop()
            real(seconds)

        sent, ask = [], os.killpg  # signal 0 only asks whether the group is there

        def record(pgid, sig):
            sent.append(sig) if sig else None
            ask(pgid, 0)

        with mock.patch.object(util.os, "killpg", side_effect=record), \
                mock.patch.object(util.time, "sleep", side_effect=nap):
            thread = threading.Thread(target=attempt)
            thread.start()
            thread.join(30)
        self.assertEqual(sent, [])

    def test_the_time_limit_signals_the_shell_group_and_nothing_else(self):
        real, seen = os.killpg, []

        def record(pgid, sig):
            seen.append(pgid)
            real(pgid, sig)

        with mock.patch.object(util.os, "killpg", side_effect=record):
            run_shell(f"echo $$ > {self.tmp}/shell.pid; {self.child} | cat", self.tmp, timeout=2)
        shell_pid = int((self.tmp / "shell.pid").read_text())
        self.assertEqual(set(seen), {shell_pid})
        self.assertNotIn(os.getpgrp(), seen)
        self.assertTrue(_gone(self._child_pid()))


class CancelLeavesNothing(ShellTimeoutCase):
    """Ctrl-C or TERM while the command runs: `ajx run` turns both into KeyboardInterrupt."""

    def _cancel(self, sig, command=None):
        command = command or self.child + " | cat"
        code = ("import signal, sys\n"
                f"sys.path.insert(0, {str(SKILL / 'lib')!r})\n"
                "from ajx.util import run_shell\n"
                "def stop(signum, frame):\n    raise KeyboardInterrupt\n"
                "signal.signal(signal.SIGINT, stop)\nsignal.signal(signal.SIGTERM, stop)\n"
                "try:\n"
                f"    run_shell({command!r}, {str(self.tmp)!r}, timeout=120)\n"
                "except KeyboardInterrupt:\n    sys.exit(130)\n"
                "sys.exit(9)\n")
        runner = subprocess.Popen([sys.executable, "-I", "-c", code], stdin=subprocess.DEVNULL)
        self.addCleanup(runner.wait)
        self.addCleanup(runner.kill)
        pid = self._child_pid()
        runner.send_signal(sig)
        self.assertEqual(runner.wait(timeout=30), 130)
        self.assertTrue(_gone(pid), f"child {pid} outlived the cancelled command")

    def test_ctrl_c(self):
        self._cancel(signal.SIGINT)

    def test_term(self):
        self._cancel(signal.SIGTERM)

    def test_children_that_ignore_term(self):
        self._cancel(signal.SIGTERM, f"trap '' TERM; {self.child} | cat")

    def test_background_child_of_a_shell_that_already_exited(self):
        # Python's own waiting collects a shell that has exited when Ctrl-C arrives; ajx must not
        # take that as "nothing left to stop".
        self._cancel(signal.SIGTERM, f"{self.child} & echo started")

    def test_background_child_of_a_subshell_after_exit_0(self):
        self._cancel(signal.SIGINT, f"({self.child}) & exit 0")

    def test_a_signal_while_the_command_is_being_started(self):
        # Popen made the process and did not return yet: the stop must still find it.
        real = subprocess.Popen

        def slow(*args, **options):
            made = real(*args, **options)
            os.kill(os.getpid(), signal.SIGTERM)
            time.sleep(0.5)
            return made

        def stop(signum, frame):
            raise KeyboardInterrupt

        self.addCleanup(signal.signal, signal.SIGTERM, signal.signal(signal.SIGTERM, stop))
        with mock.patch.object(util.subprocess, "Popen", side_effect=slow), self.assertRaises(KeyboardInterrupt):
            run_shell(f"{self.child} | cat", self.tmp, timeout=120)
        time.sleep(0.5)
        if self.pidfile.exists():  # stopped before its child even started is fine too
            self.assertTrue(_gone(self._child_pid()))

    def test_a_stop_that_python_would_drop_still_ends_the_command(self):
        # Python drops an exception raised in a weakref callback ("Exception ignored in"), and thread
        # objects bring such callbacks. The signal lands in one here.
        def stop(signum, frame):
            raise KeyboardInterrupt

        class Thing:
            pass

        real = util._drained
        refs = []

        def drained(*args):
            thing = Thing()
            refs.append(weakref.ref(thing, lambda _: os.kill(os.getpid(), signal.SIGTERM)))
            del thing
            return real(*args)

        self.addCleanup(signal.signal, signal.SIGTERM, signal.signal(signal.SIGTERM, stop))
        began = time.monotonic()
        with mock.patch.object(util, "_drained", side_effect=drained), self.assertRaises(KeyboardInterrupt):
            run_shell(f"{self.child} | cat", self.tmp, timeout=20)
        self.assertLess(time.monotonic() - began, 10)

    def test_a_shell_that_closed_its_output_stops_too(self):
        self._cancel(signal.SIGTERM, f"exec >&- 2>&-; {self.child}")

    def test_a_default_term_or_hangup_stops_the_command_and_keeps_its_exit_code(self):
        # ajx doctor and validate leave these signals alone.
        for sig in (signal.SIGTERM, signal.SIGHUP):
            with self.subTest(sig=sig):
                self.pidfile.unlink(missing_ok=True)
                code = ("import signal, sys\n"
                        f"signal.signal({int(sig)}, signal.SIG_DFL)\n"
                        f"sys.path.insert(0, {str(SKILL / 'lib')!r})\n"
                        "from ajx.util import run_shell\n"
                        f"run_shell({self.child + ' | cat'!r}, {str(self.tmp)!r}, timeout=120)\n")
                caller = subprocess.Popen([sys.executable, "-I", "-c", code], stdin=subprocess.DEVNULL)
                self.addCleanup(lambda caller=caller: caller.poll() is None and caller.kill())
                pid = self._child_pid()
                caller.send_signal(sig)
                self.assertEqual(caller.wait(timeout=30), 128 + sig)
                self.assertTrue(_gone(pid), f"child {pid} outlived ajx")
        before = signal.getsignal(signal.SIGTERM)
        run_shell("true", self.tmp)
        self.assertIs(signal.getsignal(signal.SIGTERM), before)

    def test_a_command_killed_by_the_stop_itself_is_a_stop_not_an_answer(self):
        # Ctrl-C reaches ajx's whole group, a command that has no session of its own yet included.
        caught = []

        def attempt():
            threading.Timer(0.1, util.request_stop).start()
            try:
                caught.append(run_shell("kill -INT $$", self.tmp, timeout=30))
            except KeyboardInterrupt:
                caught.append("stopped")

        thread = threading.Thread(target=attempt)
        thread.start()
        thread.join(30)
        self.assertEqual(caught, ["stopped"])
        util.clear_stop()
        res = []  # with no stop it stays what it is: the command's own end
        thread = threading.Thread(target=lambda: res.append(run_shell("kill -INT $$", self.tmp, timeout=30)))
        thread.start()
        thread.join(30)
        self.assertEqual([r["exit_code"] for r in res], [-signal.SIGINT])

    def test_a_command_of_a_parallel_run_stops_too(self):
        # Runs in parallel are threads, and a signal reaches the main thread only. The command is in a
        # session of its own, so a terminal's Ctrl-C does not reach it either: ajx has to pass it on.
        caught = []

        def command():
            try:
                run_shell(f"{self.child} | cat", self.tmp, timeout=120)
            except KeyboardInterrupt as exc:
                caught.append(exc)

        thread = threading.Thread(target=command)
        thread.start()
        pid = self._child_pid()
        began = time.monotonic()
        util.request_stop()
        thread.join(30)
        self.assertFalse(thread.is_alive())
        self.assertLess(time.monotonic() - began, 10)
        self.assertEqual(len(caught), 1)
        self.assertTrue(_gone(pid), f"child {pid} outlived the cancelled parallel run")

    def test_a_stop_is_answered_once_so_the_cleanup_commands_run_to_their_end(self):
        seen = []

        def attempt():
            util.request_stop()
            try:
                util.check_stop()  # what the runner does before it starts anything more
            except KeyboardInterrupt:
                seen.append("stopped")
            seen.append(run_shell("sleep 0.5; echo cleaned", self.tmp, timeout=30)["stdout"])

        thread = threading.Thread(target=attempt)
        thread.start()
        thread.join(30)
        self.assertEqual(seen, ["stopped", "cleaned\n"])

    def test_a_stop_that_came_just_before_teardown_does_not_cut_it(self):
        # The attempt has not answered the stop yet when its teardown command starts.
        seen = []

        def attempt():
            util.request_stop()
            seen.append(run_shell("sleep 0.5; echo cleaned", self.tmp, timeout=30)["stdout"])
            try:
                util.check_stop()
            except KeyboardInterrupt:
                seen.append("stopped")

        thread = threading.Thread(target=attempt)
        thread.start()
        thread.join(30)
        self.assertEqual(seen, ["cleaned\n", "stopped"])

    def _parallel_run_stopped(self, sig, worker="true", check="true", setup="true", teardown="sleep 0.5"):
        """A real `ajx run` with two attempts at once, stopped by one signal when both long commands
        run. They end at once with their children, and each attempt's teardown runs to its end."""
        tmp = Path(tempfile.mkdtemp(dir=self.tmp))
        (tmp / "task-prompt.md").write_text("x\n")
        text = f'''[trial]
id = "t"
product = "p"
workspace_root = "{tmp}/ws"
repetitions = 2
parallel = 2
[task]
prompt_file = "task-prompt.md"
[adapters.quick]
execute = ["/bin/sh", "-c", """{worker}"""]
[[setup]]
run = """{setup}"""
timeout = 120
[[verify]]
run = """{check}"""
timeout = 120
[[teardown]]
run = """{teardown}; echo cleaned >> {tmp}/cleaned"""
[[cells]]
id = "s"
harness = "quick"
'''
        (tmp / "trial.toml").write_text(text.replace("@PIDS@", str(tmp / "pids")))
        pids = tmp / "pids"
        proc = subprocess.Popen([sys.executable, "-I", str(SKILL / "bin" / "ajx"), "run",
                                 str(tmp / "trial.toml"), "--no-synthesis"], cwd=tmp,
                                stdin=subprocess.DEVNULL, stdout=subprocess.PIPE, stderr=subprocess.STDOUT, text=True)
        self.addCleanup(lambda: proc.poll() is None and proc.kill())
        end = time.monotonic() + 60
        while not pids.exists() or len(pids.read_text().split()) < 2:
            self.assertLess(time.monotonic(), end, "the commands did not start")
            time.sleep(0.05)
        children = [int(pid) for pid in pids.read_text().split()]
        self.addCleanup(lambda: [os.kill(pid, signal.SIGKILL) for pid in children if _alive(pid)])
        began = time.monotonic()
        proc.send_signal(sig)
        out, _ = proc.communicate(timeout=60)
        self.assertLess(time.monotonic() - began, 30, out)
        self.assertEqual([pid for pid in children if not _gone(pid)], [], out)
        self.assertEqual(proc.returncode, 130, out)
        self.assertEqual((tmp / "cleaned").read_text(), "cleaned\n" * 2, out)

    def test_one_signal_ends_the_long_commands_of_a_parallel_run_and_cleans_up(self):
        nap = f"sh -c 'echo $$ >> @PIDS@; exec {NAP}' | cat"
        for sig in (signal.SIGINT, signal.SIGTERM, signal.SIGHUP):
            for kind in ("setup", "check"):
                with self.subTest(sig=sig, kind=kind):
                    # A cut [[setup]] says here what the person's `touch` says: its teardown may run.
                    self._parallel_run_stopped(sig, **{kind: ("touch -t 0102030405 .; " if kind == "setup" else "") + nap})

    def test_a_stop_during_the_teardown_of_a_parallel_run_lets_it_finish(self):
        for sig in (signal.SIGINT, signal.SIGTERM, signal.SIGHUP):
            with self.subTest(sig=sig):
                self._parallel_run_stopped(sig, teardown="sh -c 'echo $$ >> @PIDS@; exec sleep 2' | cat")

    def test_every_handler_is_put_back_when_a_stop_lands_in_between(self):
        def stop(signum, frame):
            raise KeyboardInterrupt

        sigs = (signal.SIGINT, signal.SIGTERM, signal.SIGHUP)
        for sig in sigs:
            self.addCleanup(signal.signal, sig, signal.signal(sig, stop))
        real, calls = signal.signal, []

        def put_back(sig, handler):
            real(sig, handler)
            calls.append(sig)
            if handler is stop and sig == sigs[0]:  # back already, the other two are not
                os.kill(os.getpid(), sig)
                time.sleep(0.01)

        def took_by_another_thread(sig, handler):
            real(sig, handler)
            calls.append(sig)
            if handler is stop:
                raise KeyboardInterrupt

        for restore in (put_back, took_by_another_thread):
            with self.subTest(restore=restore.__name__):
                calls.clear()
                with mock.patch.object(util.signal, "signal", side_effect=restore), \
                        self.assertRaises(KeyboardInterrupt):
                    run_shell("true", self.tmp)
                self.assertEqual([signal.getsignal(sig) for sig in sigs], [stop] * 3)
                self.assertEqual(len(calls), 6, "each handler is set once and put back once, whatever arrives")
                self.assertEqual(signal.pthread_sigmask(signal.SIG_BLOCK, ()), set())

    def test_a_parallel_run_stopped_during_the_worker_cleans_up(self):
        self._parallel_run_stopped(signal.SIGTERM, worker=f"echo $$ >> @PIDS@; exec {NAP}")

    def test_the_time_limit_holds_in_a_parallel_run(self):
        results = []
        thread = threading.Thread(target=lambda: results.append(run_shell(f"{self.child} | cat", self.tmp, timeout=1)))
        thread.start()
        thread.join(30)
        self.assertEqual([(r["exit_code"], r["timed_out"]) for r in results], [(None, True)])
        self.assertTrue(_gone(self._child_pid()))


if __name__ == "__main__":
    unittest.main()
