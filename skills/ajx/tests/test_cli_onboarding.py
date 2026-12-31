"""Offline coverage for documentation discovery and doctor output."""

import contextlib
import importlib.util
import io
import os
from importlib.machinery import SourceFileLoader
from pathlib import Path
import re
import shutil
import tempfile
import unittest
import warnings
from unittest import mock

import _guard  # noqa: E402  (no test starts a real agent program)


SKILL = Path(__file__).resolve().parents[1]


def load_cli():
    path = str(SKILL / "bin" / "ajx")
    spec = importlib.util.spec_from_file_location("ajx_cli_onboarding", path,
                                                 loader=SourceFileLoader("ajx_cli_onboarding", path))
    module = importlib.util.module_from_spec(spec)
    spec.loader.exec_module(module)
    return module


class OnboardingTest(unittest.TestCase):
    def test_init_names_each_next_step_once_in_order(self):
        import tempfile
        cli = load_cli()
        with tempfile.TemporaryDirectory() as tmp:
            output = io.StringIO()
            with contextlib.redirect_stdout(output):
                self.assertEqual(cli.main(["init", str(Path(tmp) / "trial"), "--product", "demo"]), 0)
        lines = [line for line in output.getvalue().splitlines() if line.startswith("Next: ")]
        self.assertEqual(len(lines), 1)
        steps = ["task-prompt.md", "[[verify]]", "ajx validate ", "ajx doctor ", "person is present",
                 "ajx console ", " --no-open", "unattended", "ajx run "]
        positions = [lines[0].find(step) for step in steps]
        self.assertNotIn(-1, positions, lines[0])
        self.assertEqual(positions, sorted(positions), lines[0])
        for command in ("ajx validate ", "ajx doctor ", "ajx console ", "ajx run "):
            self.assertEqual(lines[0].count(command), 1, lines[0])

    def test_init_next_line_names_only_what_is_missing_by_full_path(self):
        cli = load_cli()
        with tempfile.TemporaryDirectory() as tmp:
            trial = Path(tmp).resolve() / "trial"

            def next_line(*args):
                output = io.StringIO()
                with contextlib.redirect_stdout(output):
                    self.assertEqual(cli.main(["init", str(trial), "--product", "demo", *args]), 0)
                return next(line for line in output.getvalue().splitlines() if line.startswith("Next: "))
            task = f"describe the task in {trial / 'task-prompt.md'}"
            check = f"add a [[verify]] check of the requested outcome to {trial / 'trial.toml'}"
            self.assertIn(f"Next: {task} and {check}. Validate with ", next_line())
            (trial / "task-prompt.md").rename(trial / "real.md")
            (trial / "task-prompt.md").symlink_to("real.md")
            self.assertIn(f"Next: {task} and {check}. Validate with ", next_line())   # by the name init wrote it to
            self.assertIn(f"Next: {check}. Validate with ", next_line("--force", "--task", "Install demo."))
            with (trial / "trial.toml").open("a", encoding="utf-8") as fh:
                fh.write('\n[[verify]]\nname = "there"\nrun = "test -f done"\n')
            self.assertIn("Next: Validate with ", next_line())   # both files are kept
            with (trial / "trial.toml").open("a", encoding="utf-8") as fh:
                fh.write(f"  {cli.CHECK_BLANK}\n")   # as a template of the native CLI
            self.assertIn(f"Next: make the marked [[verify]] check in {trial / 'trial.toml'} stricter. ", next_line())

    def test_init_next_line_reads_the_prompt_that_a_kept_trial_names(self):
        cli = load_cli()
        with tempfile.TemporaryDirectory() as tmp:
            trial, shared = Path(tmp).resolve() / "trial", Path(tmp).resolve() / "shared"
            trial.mkdir()
            shared.mkdir()
            (trial / "trial.toml").symlink_to(shared / "trial.toml")
            own = shared / "own.md"

            def told(name='"own.md"'):
                (shared / "trial.toml").write_text(f'[task]\nprompt_file = {name}\n[[verify]]\nrun = "test -f done"\n', encoding="utf-8")
                output = io.StringIO()
                with contextlib.redirect_stdout(output):
                    self.assertEqual(cli.main(["init", str(trial), "--product", "demo", "--task", "Install demo."]), 0)
                return next(line for line in output.getvalue().splitlines() if line.startswith("Next: ")).split(" Validate ")[0]
            self.assertEqual(told(), f"Next: describe the task in {own}.")   # it is not there
            for text, missing in ((b" \n", True), (b"\xff", True), ("\u00a0".encode(), False), (cli.PROMPT_TEMPLATE.encode(), True), (b"Do it.", False)):
                with self.subTest(text=text):
                    own.write_bytes(text)
                    self.assertEqual(told(), f"Next: describe the task in {own}." if missing else "Next:")
            self.assertEqual(told('"gone/../own.md"'), "Next:")   # as a trial that loads finds it
            own.unlink()
            os.mkfifo(own)
            self.assertEqual(told(), f"Next: describe the task in {own}.")
            self.assertEqual(told("5"), "Next:")   # no name: the file that init wrote

    def test_init_without_an_open_output_ends_well(self):
        import subprocess, sys
        with tempfile.TemporaryDirectory() as tmp:
            ran = subprocess.run(["/bin/sh", "-c", '"$@" >&-', "sh", sys.executable, str(SKILL / "bin" / "ajx"),
                                  "init", tmp, "--product", "demo"], capture_output=True, text=True)
            self.assertEqual((ran.returncode, ran.stderr), (0, ""))

    def test_init_next_line_of_a_kept_trial_that_cannot_be_read_or_printed(self):
        import subprocess, sys
        with tempfile.TemporaryDirectory() as tmp:
            trial = Path(tmp).resolve() / "trial.toml"
            check = b'[[verify]]\nrun = "test -f done"\n'
            for text, said in ((check + b"broken", f"Next: fix {trial}: ajx can read no settings in it. "),
                               (check + b"# \xff", f"Next: fix {trial}: ajx can read no settings in it. "),
                               (b"", f"Next: fix {trial}: ajx can read no settings in it. "),
                               ('[task]\nprompt_file = "\u00e9.md"\n'.encode() + check,
                                f"Next: describe the task in {trial.parent / chr(92)}xe9.md. ")):
                with self.subTest(text=text):
                    trial.write_bytes(text)
                    ran = subprocess.run([sys.executable, str(SKILL / "bin" / "ajx"), "init", tmp, "--product", "demo"],
                                         env={**os.environ, "PYTHONIOENCODING": "ascii"}, capture_output=True, text=True)
                    self.assertEqual(ran.returncode, 0, ran.stderr)
                    self.assertIn(said, ran.stdout)

    def test_init_next_commands_survive_a_path_with_spaces_and_quotes(self):
        import shlex
        import tempfile
        cli = load_cli()
        with tempfile.TemporaryDirectory() as tmp:
            trial = Path(tmp).resolve() / "my dir it's"
            output = io.StringIO()
            with contextlib.redirect_stdout(output):
                self.assertEqual(cli.main(["init", str(trial), "--product", "demo"]), 0)
        line = next(line for line in output.getvalue().splitlines() if line.startswith("Next: "))
        words = shlex.split(line)
        for action, path, after in (("validate", trial / "trial.toml", ","), ("doctor", trial / "trial.toml", "."),
                                    ("console", trial, "--no-open"), ("run", trial / "trial.toml", ".")):
            at = words.index(action)
            self.assertEqual(words[at - 1], "ajx", line)
            self.assertIn(words[at + 1], (str(path), str(path) + after), line)
            self.assertIn(f"ajx {action} '", line)

    def test_a_trial_folder_is_read_as_its_trial_file(self):
        cli = load_cli()
        with tempfile.TemporaryDirectory() as tmp:
            folder = Path(tmp).resolve() / "trial"
            shutil.copytree(SKILL / "examples" / "console-demo", folder)

            def ajx(command, trial, *options):
                output, diagnostic = io.StringIO(), io.StringIO()
                with contextlib.redirect_stdout(output), contextlib.redirect_stderr(diagnostic):
                    code = cli.main([command, str(trial), *options])
                return code, re.sub(r"\d{4}-\d\d-\d\dT\d\d:\d\d:\d\d\.\d+Z", "", output.getvalue()), diagnostic.getvalue()   # the plan has the time
            for command in (["validate"], ["doctor", "--offline"], ["run", "--dry-run"], ["report"]):
                with self.subTest(command=command):
                    named = ajx(command[0], folder / "trial.toml", *command[1:])
                    self.assertEqual(named[0], 0, named)
                    self.assertEqual(ajx(command[0], folder, *command[1:]), named)
            (folder / "runs").mkdir()
            self.assertEqual(ajx("status", folder), ajx("status", folder / "trial.toml"))   # of the person, or output_dir = "runs"
            (folder / "matrix-plan.json").write_text("{}")   # an output folder of ajx 1.2.3, with or without a trial.toml
            self.assertIn("No runs yet", ajx("status", folder)[1])
            self.assertNotIn("start with: ", ajx("status", folder)[1])
            (folder / "trial.toml").unlink()
            for trial in ("missing", "a folder"):
                with self.subTest(trial=trial):
                    code, _, said = ajx("validate", folder)
                    self.assertEqual(code, 2)
                    self.assertIn(f"cannot read trial file {folder}: ", said)
                (folder / "trial.toml").mkdir(exist_ok=True)

    def test_root_help_entry_points_share_banner(self):
        cli = load_cli()
        prefix = (SKILL / "assets/logo.txt").read_text(encoding="utf-8") + f"v{cli.__version__}\n\n"
        baseline = None
        for args in ([], ["help"], ["--help"], ["-h"]):
            with self.subTest(args=args):
                output, diagnostic = io.StringIO(), io.StringIO()
                # A thread that another test left behind can end now and warn of its open pipe.
                with mock.patch("subprocess.run", side_effect=AssertionError("no commands allowed")), \
                        warnings.catch_warnings(action="ignore", category=ResourceWarning), \
                        contextlib.redirect_stdout(output), contextlib.redirect_stderr(diagnostic), \
                        self.assertRaises(SystemExit) as result:
                    cli.main(args)
                self.assertEqual(result.exception.code, 0)
                self.assertEqual(diagnostic.getvalue(), "")
                self.assertTrue(output.getvalue().startswith(prefix + "usage: ajx"))
                self.assertEqual(output.getvalue().count(prefix), 1)
                if baseline is not None:
                    self.assertEqual(output.getvalue(), baseline)
                baseline = output.getvalue()

    def test_banner_does_not_decorate_subcommand_help_version_or_errors(self):
        cli = load_cli()
        logo = (SKILL / "assets/logo.txt").read_text(encoding="utf-8")
        for args, code in ((["doctor", "--help"], 0), (["--version"], 0),
                           (["unknown-command"], 2), (["doctor", "--unknown"], 2),
                           (["help", "--unknown"], 2)):
            with self.subTest(args=args):
                output, diagnostic = io.StringIO(), io.StringIO()
                with contextlib.redirect_stdout(output), contextlib.redirect_stderr(diagnostic), \
                        self.assertRaises(SystemExit) as result:
                    cli.main(args)
                self.assertEqual(result.exception.code, code)
                self.assertNotIn(logo, output.getvalue() + diagnostic.getvalue())

    def test_docs_reads_local_reference_without_processes(self):
        cli = load_cli()
        for topic, relative in [
            ("trial", "examples/trial.toml"),
            ("artifacts", "references/artifacts.md"),
            ("briefing", "references/briefing.md"),
            ("environments", "references/environments.md"),
            ("console", "references/console.md"),
        ]:
            with self.subTest(topic=topic):
                output = io.StringIO()
                with mock.patch("subprocess.run", side_effect=AssertionError("no commands allowed")), \
                        contextlib.redirect_stdout(output):
                    self.assertEqual(cli.main(["docs", topic]), 0)
                self.assertEqual(output.getvalue(), (SKILL / relative).read_text())

    def test_preparation_docs_are_discoverable(self):
        cli = load_cli()
        output = io.StringIO()
        with mock.patch("subprocess.run", side_effect=AssertionError("no commands allowed")), \
                contextlib.redirect_stdout(output):
            self.assertEqual(cli.main(["docs"]), 0)
        lines = output.getvalue().splitlines()
        for topic in ("briefing", "environments", "console"):
            self.assertIn(f"ajx docs {topic:12s} references/{topic}.md", lines)
        output = io.StringIO()
        with contextlib.redirect_stdout(output), self.assertRaises(SystemExit) as result:
            cli.main(["docs", "--help"])
        self.assertEqual(result.exception.code, 0)
        for topic in ("briefing", "environments", "console"):
            self.assertIn(topic, output.getvalue())

    def test_help_names_first_trial_before_the_guide(self):
        cli = load_cli()
        output = io.StringIO()
        with contextlib.redirect_stdout(output), self.assertRaises(SystemExit) as result:
            cli.main(["--help"])
        self.assertEqual(result.exception.code, 0)
        help_text = output.getvalue()
        self.assertIn("\nStart with: ajx docs first-trial   |   Full guide: ajx docs guide\n", help_text)

    def test_first_trial_page_is_short_listed_and_in_order(self):
        cli = load_cli()
        output = io.StringIO()
        with contextlib.redirect_stdout(output):
            self.assertEqual(cli.main(["docs"]), 0)
        self.assertEqual(output.getvalue().splitlines()[0], "ajx docs first-trial  references/first-trial.md")
        output = io.StringIO()
        with mock.patch("subprocess.run", side_effect=AssertionError("no commands allowed")), \
                contextlib.redirect_stdout(output):
            self.assertEqual(cli.main(["docs", "first-trial"]), 0)
        page = output.getvalue()
        self.assertEqual(page, (SKILL / "references/first-trial.md").read_text())
        self.assertLess(len(page.split()), 500)
        at = 0
        for step in ("ajx console demo ", " --finished", "ajx init ", "[[verify]]", "ajx validate ", "ajx doctor ",
                     "ajx console trials/my-cli --no-open", "ajx console since trials/my-cli --cursor",
                     "examples/jq-smoke"):
            self.assertIn(step, page[at:])
            at += page[at:].index(step)
        # The example it points to starts real agents: every mention must say so, in these words.
        self.assertEqual(page.count("examples/jq-smoke"), 1)
        self.assertIn("`<skill-dir>/examples/jq-smoke` (two live workers and a reporter: it\ncalls models)", page)
        # The page's init command and its check block must give a valid trial with one check here too.
        block = '[[verify]]\nname = "out.csv is not empty"\ntype = "shell"\nrun = "test -s out.csv"\n'
        self.assertIn('ajx init trials/my-cli --product my-cli --harness claude-code '
                      '--task "Use my-cli to export the orders to out.csv."', page)
        self.assertIn(block, page)
        self.assertNotIn("--check ", page)
        with tempfile.TemporaryDirectory() as tmp:
            trial = Path(tmp) / "trials" / "my-cli"
            output = io.StringIO()
            with contextlib.redirect_stdout(output):
                self.assertEqual(cli.main(["init", str(trial), "--product", "my-cli", "--harness", "claude-code",
                                           "--task", "Use my-cli to export the orders to out.csv."]), 0)
                file = trial / "trial.toml"
                file.write_text(file.read_text().replace("\n[reporter]", "\n" + block + "\n[reporter]", 1))
                self.assertEqual(cli.main(["validate", str(file)]), 0)
            self.assertIn("verify checks=1 ", output.getvalue())
        guide = (SKILL / "SKILL.md").read_text()
        self.assertIn("ajx docs first-trial", guide)
        self.assertLess(guide.index("ajx docs first-trial"), guide.index("ajx docs briefing"))

    def test_doctor_prints_final_ready_verdict(self):
        cli = load_cli()
        output = io.StringIO()
        with mock.patch.object(cli.plugins, "load"), mock.patch.object(cli.plugins, "names", return_value=[]), \
                mock.patch("subprocess.run", side_effect=AssertionError("no commands allowed")), \
                contextlib.redirect_stdout(output):
            self.assertEqual(cli.main(["doctor"]), 0)
        self.assertTrue(output.getvalue().splitlines()[-1].startswith("READY:"))
        prefix = (SKILL / "assets/logo.txt").read_text(encoding="utf-8") + f"v{cli.__version__}\n\n"
        self.assertTrue(output.getvalue().startswith(prefix + "python "))
        self.assertEqual(output.getvalue().count(prefix), 1)

    def test_doctor_offline_lists_skipped_checks_and_never_says_ready(self):
        cli = load_cli()
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp).resolve()
            marks = root / "marks"
            marks.mkdir()
            (root / "codex").write_text("#!/bin/sh\necho synthetic-v1\n", encoding="utf-8")
            (root / "codex").chmod(0o700)
            (root / "task-prompt.md").write_text("make result", encoding="utf-8")
            trial = root / "trial.toml"
            trial.write_text(
                f"[trial]\nid='doctor'\nproduct='demo'\nworkspace_root='{root}/work'\noutput_dir='{root}/output'\n"
                f"[task]\nprompt_file='task-prompt.md'\nidentity_cmd='/usr/bin/touch {marks}/task; echo task'\n"
                f"[auth.synthetic]\ntype='env'\nidentity_cmd=['/usr/bin/touch','{marks}/model']\n"
                "[reporter]\nharness='codex'\nauth='synthetic'\n"
                "[[cells]]\nid='worker'\nharness='codex'\nauth='synthetic'\n"
                "[[verify]]\ntype='file_exists'\npath='result'\n"
                f"[[preflight]]\nname='reach'\nrun='/usr/bin/touch {marks}/preflight'\n", encoding="utf-8")
            env = {"PATH": f"{root}:{_guard.system_path()}", "HOME": str(root), "TMPDIR": str(root)}
            for flags, last, count in ((["--offline"], "CONFIG OK, SIGN-IN NOT CHECKED:", 0), ([], "READY:", 3)):
                output = io.StringIO()
                with mock.patch.dict("os.environ", env, clear=True), contextlib.redirect_stdout(output):
                    self.assertEqual(cli.main(["doctor", str(trial), *flags]), 0)
                text = output.getvalue()
                self.assertTrue(text.splitlines()[-1].startswith(last), text)
                self.assertEqual(len(list(marks.iterdir())), count, text)
                self.assertEqual("SKIPPED" in text, bool(flags), text)
                if flags:
                    self.assertNotIn("READY", text)
                    for line in ("reporter: model sign-in and credentials", "reporter: model identity",
                                 "worker: model sign-in and credentials", "worker: model identity", "worker: task identity",
                                 "worker: task identity in the verify/teardown shell", "worker: preflight reach"):
                        self.assertIn(f"    SKIPPED (--offline) {line}\n", text)
                    self.assertIn("(7 marked SKIPPED above)", text)

    def test_doctor_offline_skips_default_aws_identity_and_container_backend(self):
        cli = load_cli()
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp).resolve()
            marks = root / "marks"
            marks.mkdir()
            for name, body in (("codex", "echo synthetic-v1"), ("aws", f"/usr/bin/touch {marks}/aws; exit 97")):
                (root / name).write_text(f"#!/bin/sh\n{body}\n", encoding="utf-8")
                (root / name).chmod(0o700)
            (root / "task-prompt.md").write_text("make result", encoding="utf-8")
            trial = root / "trial.toml"
            # The image does not exist: any image, daemon or bind-mount probe would fail the boxed cell.
            trial.write_text(
                f"[trial]\nid='doctor'\nproduct='demo'\nworkspace_root='{root}/work'\noutput_dir='{root}/output'\n"
                "[task]\nprompt_file='task-prompt.md'\nidentity_cmd='aws sts get-caller-identity'\n"
                "[auth.synthetic]\ntype='env'\n"
                f"[environments.box]\nbackend='container'\nimage='sha256:{'a' * 64}'\n"
                "[reporter]\nharness='codex'\nauth='synthetic'\n"
                "[[cells]]\nid='worker'\nharness='codex'\nauth='synthetic'\n"
                "[[cells]]\nid='boxed'\nharness='codex'\nauth='synthetic'\nenvironment='box'\n"
                "[[verify]]\ntype='file_exists'\npath='result'\n", encoding="utf-8")
            env = {"PATH": f"{root}:{_guard.system_path()}", "HOME": str(root), "TMPDIR": str(root)}
            output = io.StringIO()
            with mock.patch.dict("os.environ", env, clear=True), contextlib.redirect_stdout(output):
                self.assertEqual(cli.main(["doctor", str(trial), "--offline"]), 0, output.getvalue())
            text = output.getvalue()
            self.assertEqual(list(marks.iterdir()), [], text)
            self.assertIn("    SKIPPED (--offline) worker: default AWS identity\n", text)
            self.assertIn("    SKIPPED (--offline) boxed: container backend prerequisites and bind-mount probe\n", text)
            self.assertNotIn("backend prerequisites:", text)
            self.assertNotIn("bind-mount probe:", text)

    def test_doctor_offline_reports_config_problems_as_not_ready(self):
        cli = load_cli()
        output = io.StringIO()
        harness = mock.Mock(verified_live=False, can_resume=False, clean_supported=False, telemetry="none")
        harness.available.return_value = False
        harness.version.return_value = None
        with mock.patch.object(cli.plugins, "load"), mock.patch.object(cli.plugins, "names", return_value=["x"]), \
                mock.patch.object(cli.plugins, "get", return_value=lambda: harness), \
                contextlib.redirect_stdout(output):
            self.assertEqual(cli.main(["doctor", "--offline"]), 1)
        self.assertTrue(output.getvalue().splitlines()[-1].startswith("NOT READY (offline):"), output.getvalue())

    def test_doctor_keeps_startup_source_in_identity_warning(self):
        cli = load_cli()
        auth = mock.Mock(profile="synthetic", name="env", isolates_config=True)
        auth.problems.return_value = []
        auth.env.return_value = {}
        auth.unset.return_value = []
        runner = mock.Mock(name="local")
        runner.name = "local"
        runner.describe.return_value = {"type": "local"}
        spec = {
            "reporter": {"harness": "synthetic"},
            "cells": [{"id": "worker", "harness": "synthetic", "config": "clean"}],
            "task": {}, "preflight": [], "setup": [],
        }
        checks = {
            "harness_settings": [], "local_runner": True, "tool_shell": "/bin/sh",
            "tool_shell_probed": True, "overrides": [], "collisions": [],
            "snapshot_restored": [], "errors": [],
        }
        output = io.StringIO()
        patches = [
            mock.patch.object(cli.specmod, "auth_for", return_value=auth),
            mock.patch.object(cli.specmod, "harness_for", return_value=mock.Mock(binary=None)),
            mock.patch.object(cli.specmod, "runner_for", return_value=runner),
            mock.patch.object(cli.specmod, "environment_for", return_value=None),
            mock.patch.object(cli.specmod, "worker_env", return_value={}),
            mock.patch.object(cli.envcheck, "scratch_workspace", return_value=Path("/tmp")),
            mock.patch.object(cli.envcheck, "placeholder_ctx", return_value={}),
            mock.patch.object(cli.envcheck, "worker_view", return_value={"effective": {}}),
            mock.patch.object(cli.envcheck, "inspect_cell",
                              return_value=(checks, {"effective": {}, "process": {}, "shell": "/bin/sh"})),
            mock.patch.object(cli.envcheck, "auth_identity", return_value="synthetic-model"),
            mock.patch.object(cli.envcheck, "uses_aws", return_value=True),
            mock.patch.object(cli.envcheck, "identity_result",
                              return_value={"ok": True, "output": "synthetic-default"}),
            mock.patch.object(cli.envcheck, "startup_source", return_value="~/.zshenv line 1"),
            mock.patch.object(cli.envcheck, "command_env", return_value={}),
            mock.patch("subprocess.run", side_effect=AssertionError("no commands allowed")),
        ]
        with contextlib.ExitStack() as stack, contextlib.redirect_stdout(output):
            for patch in patches:
                stack.enter_context(patch)
            self.assertTrue(cli._doctor_cells(spec, Path("/tmp")))
        self.assertIn("~/.zshenv line 1", output.getvalue())
        self.assertIn('shell_startup = "skip"', output.getvalue())


if __name__ == "__main__":
    unittest.main()
