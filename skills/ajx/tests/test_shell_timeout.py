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
from pathlib import Path
from unittest import mock

import _guard  # noqa: F401, E402  (no test starts a real agent program)

SKILL = Path(__file__).resolve().parents[1]

sys.path.insert(0, str(SKILL / "lib"))

from ajx import util  # noqa: E402
from ajx.util import run_shell  # noqa: E402

NAP = "sleep 613"  # the long-lived child every shape ends in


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
        # Each test starts with no interruption on record.
        patch = mock.patch.object(util, "_interruptions", 0)
        patch.start()
        self.addCleanup(patch.stop)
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


class TimeLimitLeavesNothing(ShellTimeoutCase):
    def _timed_out_and_gone(self, command):
        res = run_shell(command, self.tmp, timeout=2)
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
        # The shell is gone; the child holds the output pipes until the time limit.
        self._timed_out_and_gone(f"{self.child} &")

    def test_children_that_ignore_term(self):
        self._timed_out_and_gone(f"trap '' TERM; {self.child} | cat")

    def test_output_before_the_time_limit_is_kept(self):
        res = self._timed_out_and_gone(f"echo before; echo oops >&2; {self.child} | cat")
        self.assertEqual((res["stdout"], res["stderr"]), ("before\n", "oops\n"))

    def test_a_child_in_a_session_of_its_own_is_out_of_reach_and_does_not_hang_ajx(self):
        # Known limit, the same in the Go CLI: such a child left the group ajx made, and ajx never
        # signals a process outside it. ajx must still answer, without waiting for that child.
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
        res = run_shell(f"exec >&- 2>&-; {self.child}", self.tmp, timeout=2)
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
        # A collected pid can be handed to another process: from then on ajx sends nothing.
        recorded = subprocess.Popen(["true"], start_new_session=True)
        recorded.wait()
        with mock.patch.object(util.os, "killpg") as killpg:
            util._stop_shell_group(recorded)
        killpg.assert_not_called()

    @unittest.skipUnless(hasattr(os, "waitid"), "needs os.waitid")
    def test_no_signal_when_the_shell_was_collected_but_not_yet_recorded(self):
        # An interruption can land between the two steps: Popen does not know yet, the system does.
        unrecorded = subprocess.Popen(["true"], start_new_session=True)
        os.waitpid(unrecorded.pid, 0)
        self.assertIsNone(unrecorded.returncode)
        with mock.patch.object(util.os, "killpg") as killpg:
            util._stop_shell_group(unrecorded)
        killpg.assert_not_called()
        unrecorded.returncode = 0  # nothing left for Popen to collect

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
        util.note_interruption()
        thread.join(30)
        self.assertFalse(thread.is_alive())
        self.assertLess(time.monotonic() - began, 10)
        self.assertEqual(len(caught), 1)
        self.assertTrue(_gone(pid), f"child {pid} outlived the cancelled parallel run")

    def test_an_interruption_between_two_commands_stops_the_next_one_then_lets_the_cleanup_run(self):
        # The run's thread was not inside a command when ajx was told to stop (the worker was
        # running, or it was between two checks): the next command must not start, and the
        # cleanup commands after it must run, once per interruption.
        seen = []

        def run():
            util.note_interruption()
            try:
                run_shell(f"touch {self.tmp}/started; sleep 611", self.tmp, timeout=120)
            except KeyboardInterrupt:
                seen.append("stopped")
            seen.append(run_shell("sleep 0.5; echo cleaned", self.tmp, timeout=30)["stdout"])

        began = time.monotonic()
        thread = threading.Thread(target=run)
        thread.start()
        thread.join(30)
        self.assertEqual(seen, ["stopped", "cleaned\n"])
        self.assertFalse((self.tmp / "started").exists())
        self.assertLess(time.monotonic() - began, 10)

    def test_the_time_limit_holds_in_a_parallel_run(self):
        results = []
        thread = threading.Thread(target=lambda: results.append(run_shell(f"{self.child} | cat", self.tmp, timeout=1)))
        thread.start()
        thread.join(30)
        self.assertEqual([(r["exit_code"], r["timed_out"]) for r in results], [(None, True)])
        self.assertTrue(_gone(self._child_pid()))


if __name__ == "__main__":
    unittest.main()
