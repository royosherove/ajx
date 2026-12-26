"""No test may start a real agent program: the guard covers every harness and every test module."""

import os
import re
import shutil
import subprocess
import sys
import tempfile
import unittest
from pathlib import Path

import _guard

from ajx import agent_configuration, plugins

HERE = Path(__file__).resolve().parent
# Harnesses that start no agent program of their own, with the reason.
NO_AGENT = {"generic": "runs the command a trial file declares"}


class GuardTest(unittest.TestCase):
    def _child(self, body, **more):
        """Run a test process of its own, with its own guard, and return (exit code, output)."""
        env = {k: v for k, v in os.environ.items() if k != _guard.ENV} | more
        code = f"import sys, subprocess, os, tempfile\nsys.path.insert(0, {str(HERE)!r})\nimport _guard\n{body}"
        done = subprocess.run([sys.executable, "-I", "-c", code], env=env, capture_output=True, text=True, timeout=120)
        return done.returncode, done.stdout + done.stderr

    def test_a_test_that_hangs_names_itself(self):
        code, out = self._child("def test_waits_for_ever():\n    import time; time.sleep(100)\ntest_waits_for_ever()",
                                AJX_TEST_LIMIT_SECONDS="0.5")
        self.assertNotEqual(code, 0)
        self.assertIn("in test_waits_for_ever", out)

    def test_a_forked_child_ends_with_that_limit_set(self):
        # The limit's thread may still be on its way out at the fork, and Python then warns. Any other word on stderr is a fault.
        code, out = self._child("import warnings; warnings.simplefilter('ignore', DeprecationWarning)\n"
                                "pid = os.fork()\nif not pid: sys.exit(0)\nprint(os.waitpid(pid, 0)[1])",
                                AJX_TEST_LIMIT_SECONDS="60")
        self.assertEqual((code, out), (0, "0\n"))

    def test_every_harness_program_is_behind_the_guard(self):
        builtin = Path(plugins.__file__).resolve().parent / "builtin"
        checked = 0
        for name in plugins.names("harness"):
            source = plugins.source("harness", name)
            if name in NO_AGENT or not source or Path(source).resolve().parent != builtin:
                continue
            binary = plugins.get("harness", name).binary
            self.assertTrue(binary, f"{name} names no program: add it to NO_AGENT with the reason")
            found = shutil.which(binary)
            self.assertEqual(Path(found).resolve().parent if found else None, _guard.FOLDER.resolve(),
                             f"a test could start the real {binary} (harness {name})")
            checked += 1
        self.assertGreaterEqual(checked, 6)
        # The capability check of an agent configuration names its programs itself.
        self.assertEqual(set(agent_configuration.PROGRAMS), set(agent_configuration._HARNESSES))
        for binary in agent_configuration.PROGRAMS.values():
            self.assertEqual(Path(shutil.which(binary) or "").resolve().parent, _guard.FOLDER.resolve(),
                             f"a test could start the real {binary} (capability check)")

    def test_every_test_module_starts_behind_the_guard(self):
        modules = sorted(HERE.glob("test_*.py"))
        self.assertGreaterEqual(len(modules), 20)
        for module in modules:
            lines = module.read_text().splitlines()
            self.assertTrue({"import _guard", "import _testenv"} & {line.split("  #")[0] for line in lines},
                            f"{module.name} does not import _guard")
        self.assertIn("import _guard  # noqa: F401  (no test starts a real agent program)",
                      (HERE / "_testenv.py").read_text().splitlines())

    def test_no_test_sets_path_to_the_system_folders_by_name(self):
        # Such a PATH drops the stand-ins, and an agent CLI installed in those folders would run.
        allowed = {"test_agent_configuration.py": "the env of a fake runner that starts nothing",
                   "test_environments.py": "a worker env that looks up the test's own custom-probe"}
        literal = re.compile(r"""["']PATH["']\]?\s*[:=]\s*f?["'][^"'\n]*/(usr/|usr/local/)?s?bin\b""")
        self.assertTrue(literal.search('env = {"PATH": f"{root}:/usr/bin:/bin"}'))
        self.assertFalse(literal.search('env = {"PATH": f"{root}:{_guard.system_path()}"}'))
        for module in sorted(HERE.glob("test_*.py")):
            if module.name not in allowed and module.name != "test_guard.py":
                self.assertIsNone(literal.search(module.read_text()),
                                  f"{module.name} sets PATH to system folders by name; use _guard.system_path()")

    def test_the_system_path_leaves_out_the_agent_programs(self):
        with tempfile.TemporaryDirectory() as tmp:
            bare, mixed, into = Path(tmp, "bare"), Path(tmp, "mixed"), Path(tmp, "links")
            for file in (bare / "ls", mixed / "ls", mixed / "sh", mixed / "claude"):
                file.parent.mkdir(exist_ok=True)
                file.write_text("#!/bin/sh\n")
            self.assertEqual(_guard.without(["claude"], [str(bare)], into), str(bare))
            self.assertEqual(_guard.without(["claude"], [str(bare), str(mixed)], into), str(into))
            self.assertEqual(sorted(os.listdir(into)), ["ls", "sh"])
            self.assertEqual(os.readlink(into / "ls"), str(bare / "ls"))  # the first folder wins
        path = _guard.system_path()
        self.assertEqual([name for name in _guard.programs() if shutil.which(name, path=path)], [])
        self.assertTrue(shutil.which("sh", path=path))

    def test_an_agent_program_is_refused_and_fails_the_run(self):
        code, out = self._child('print(subprocess.run(["claude", "-p", "hello"], capture_output=True, text=True).stderr)')
        self.assertEqual(code, 1, out)
        for text in ("real claude blocked", "a test tried to start an agent program from PATH (blocked):\n  claude -p hello"):
            self.assertIn(text, out)
        # What counts is the mark a stand-in leaves, not the text of a call: bytes that are no text still fail the run.
        code, out = self._child('subprocess.run([b"claude", b"-p", b"\\xff\\xfe"])\nsubprocess.run([b"aws", b"\\xff"])')
        self.assertEqual(code, 1, out)
        self.assertIn("  claude -p ", out)

    def test_the_mark_alone_decides(self):
        # A folder name that reads as a pattern, or a record of calls that cannot be read, must not
        # hide a reached agent program.
        with tempfile.TemporaryDirectory() as tmp:
            folder = Path(tmp, "t[b]c")
            (folder / "calls").mkdir(parents=True)  # a folder: reading it fails
            for name in ("reached-aws", "reached-kiro-cli-chat"):
                (folder / name).write_text("")
            self.assertEqual(_guard.agent_calls(folder), ["kiro-cli-chat"])

    def test_aws_is_refused_without_failing_the_run(self):
        code, out = self._child('print(subprocess.run(["aws", "sts", "get-caller-identity", "--x", "one\\nclaude -p on its own line"],'
                                ' capture_output=True, text=True).stderr)')
        self.assertEqual((code, "real aws blocked" in out, "agent program" in out), (0, True, False), out)

    def test_a_tests_own_fake_answers_the_version_question_only(self):
        body = ('own = tempfile.mkdtemp()\n_guard.fake_versions(own)\nos.environ["PATH"] = own + os.pathsep + os.environ["PATH"]\n'
                'print(subprocess.run(["codex", "--version"], capture_output=True, text=True).stdout)\n'
                '__import__("shutil").rmtree(own)\n')
        code, out = self._child(body)
        self.assertEqual((code, "0.0.0 (ajx test fake)" in out), (0, True), out)
        code, out = self._child(body.replace('"--version"', '"exec"'))
        self.assertEqual(code, 1, out)
        self.assertIn("  codex exec", out)

    def test_a_test_process_started_by_a_guarded_one_shares_its_guard(self):
        env = {**os.environ, "PYTHONPATH": str(HERE)}
        done = subprocess.run([sys.executable, "-c", 'import _guard, subprocess; subprocess.run(["aws", "shared-marker"])'],
                              env=env, capture_output=True, text=True, timeout=120)
        self.assertEqual(done.returncode, 0, done.stderr)
        self.assertIn("aws shared-marker", (_guard.FOLDER / "calls").read_text().splitlines())

    def test_a_forked_child_leaves_the_guard_to_its_parent(self):
        code, out = self._child('pid = os.fork()\nif pid == 0:\n    sys.exit(0)\nos.waitpid(pid, 0)\n'
                                'print("guard kept:", _guard.FOLDER.is_dir())')
        self.assertEqual((code, "guard kept: True" in out), (0, True), out)

    def test_a_folder_that_is_not_the_parents_guard_is_not_shared(self):
        # Neither an empty folder nor what a killed run leaves (the stand-ins and its own pid): the
        # failure would end in a folder nobody reads.
        for leftover in (False, True):
            with tempfile.TemporaryDirectory() as other:
                for name in (*_guard.programs(), "owner") if leftover else ():
                    Path(other, name).write_text("-1")  # no process has this pid
                env = {**os.environ, "PYTHONPATH": str(HERE), _guard.ENV: other}
                done = subprocess.run([sys.executable, "-c", 'import _guard, subprocess; subprocess.run(["claude", "-p", "hello"])'],
                                      env=env, capture_output=True, text=True, timeout=120)
            self.assertEqual(done.returncode, 1, done.stderr)
            self.assertIn("  claude -p hello", done.stderr)


if __name__ == "__main__":
    unittest.main()
