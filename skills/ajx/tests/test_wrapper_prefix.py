"""[runner] type = "wrapper": no text of the task, an argument or a path runs as a command through the prefix."""

import json
import os
import shutil
import subprocess
import sys
import tempfile
import unittest
from pathlib import Path

import _guard  # noqa: F401, E402  (no test starts a real agent program)

SKILL = Path(__file__).resolve().parents[1]
sys.path.insert(0, str(SKILL / "lib"))

from ajx import plugins, spec as specmod  # noqa: E402

ROWS = json.loads((SKILL / "tests/fixtures/wrapper-prefix.json").read_text(encoding="utf-8"))["rows"]
ARGV = ["claude", "-p", "it's `id`"]
LINE = """claude -p 'it'"'"'s `id`'"""
TWICE = """'claude -p '"'"'it'"'"'"'"'"'"'"'"'s `id`'"'"''"""
HOSTILE = ["`touch RAN`", "$(touch RAN)", "$HOME", "it's; touch RAN; echo 'x", '"; touch RAN; "', "a\ntouch RAN\nb", "a && touch RAN",
           "*", "-rf", "--", "", " ", "hist!x !! !$", "a\\' $(touch RAN) (touch RAN) \\", "%s %d 100% \\n \\047", "tab\tcr\r", "é ✓",
           "#touch RAN", "~", "{a,b}", "| touch RAN", "\n", "'\n`touch RAN`\n'"]


def wrap(row_or_prefix, argv=ARGV, **conf):
    row = row_or_prefix if isinstance(row_or_prefix, dict) else {"prefix": row_or_prefix, **conf}
    conf = {k: row[k] for k in ("prefix", "shell_join") if k in row}
    return plugins.get("runner", "wrapper")({"type": "wrapper", **conf}).wrap(
        argv, {"workspace": row.get("workspace", "/ws"), "run_token": "tok"}, {})


class WrapperPrefixTest(unittest.TestCase):
    def test_each_prefix_gets_words_or_one_quoted_line(self):
        for row in ROWS:
            with self.subTest(row=row):
                if "problem" in row:
                    with self.assertRaises(ValueError) as caught:
                        wrap(row)
                    self.assertIn(row["problem"], str(caught.exception))
                    continue
                filled = row.get("filled") or [p.replace("{workspace}", "/ws") for p in row["prefix"]]
                self.assertEqual(wrap(row), filled + {"words": ARGV, "line": [LINE], "line twice": [TWICE]}[row["gets"]])
                warning = plugins.get("runner", "wrapper")(row).prefix().warning()
                self.assertIn(row["warning"], warning) if "warning" in row else self.assertEqual(warning, "")

    def test_a_shell_that_gets_the_joined_line_runs_no_text(self):
        with tempfile.TemporaryDirectory() as tmp:
            tmp = Path(tmp).resolve()
            tool = tmp / "show args"
            tool.write_text('#!/bin/sh\nprintf "%s\\0" "$@"\n')
            tool.chmod(0o755)
            shells = [s for s in ("sh", "bash", "dash", "zsh", "ksh", "tcsh", "csh", "fish") if shutil.which(s)]
            for shell in shells:
                # What ssh does: drop the host, join the rest with spaces, give the line to the login shell.
                ssh = tmp / shell / "ssh"
                ssh.parent.mkdir()
                ssh.write_text(f'#!/bin/sh\nshift\nexec {shutil.which(shell)} -c "$*"\n')
                ssh.chmod(0o755)
                (tmp / "a b").mkdir(exist_ok=True)
                for prefix, conf in (([str(ssh), "host"], {}), ([str(ssh), "host", "cd {workspace} &&"], {}),
                                     ([str(ssh), "host", "sh", "-c"], {}), ([str(ssh), "host", "env", "A=b"], {}),
                                     ([str(ssh), "host", "bash", "-c", "--"], {}),
                                     (["env", str(ssh), "host"], {"shell_join": True}),
                                     (["env", str(ssh), "host", "bash", "-lc"], {"shell_join": True}),
                                     ([shutil.which(shell), "-c"], {"shell_join": True})):
                    for text in [HOSTILE, *([t] for t in HOSTILE if prefix[2:] == [])]:
                        with self.subTest(shell=shell, prefix=prefix[1:], text=text):
                            full = wrap({"prefix": prefix, "workspace": str(tmp / "a b"), **conf}, [str(tool), "-p", *text])
                            done = subprocess.run(full, cwd=tmp, capture_output=True, timeout=30,
                                                  input=b"touch RAN\n")   # adapters put the task text here
                            self.assertEqual(done.stdout.decode().split("\0")[:-1], ["-p", *text], done.stderr)
                            self.assertEqual(list(tmp.rglob("RAN")), [])

    def test_load_refuses_before_anything_starts_and_validate_says_what_it_cannot_know(self):
        with tempfile.TemporaryDirectory() as tmp:
            trial = Path(tmp) / "trial.toml"
            (Path(tmp) / "task-prompt.md").write_text("Do it.\n")

            def load(runner, **kw):
                trial.write_text('[trial]\nid = "t"\nproduct = "p"\noutput_dir = "out"\n[task]\nprompt_file = "task-prompt.md"\n'
                                 f'{runner}\n[[cells]]\nid = "a"\nharness = "codex"\n[[cells]]\nid = "b"\nharness = "codex"\n')
                return specmod.load(trial, **kw)

            refused = '[runner]\ntype = "wrapper"\nprefix = ["env", "TOKEN=hidden", "ssh", "h"]'
            with self.assertRaisesRegex(specmod.SpecError, "^cell a: ajx cannot tell whether runner.prefix runs ssh") as caught:
                load(refused)
            self.assertNotIn("hidden", str(caught.exception))
            self.assertFalse((Path(tmp) / "out").exists())
            load(refused, cleanup_only=True)   # status and cleanup start no worker
            spec = load('[runner]\ntype = "wrapper"\nprefix = ["my-box hidden", "hidden"]')
            [warning] = specmod.runner_warnings(spec, specmod.run_plan(spec))
            self.assertTrue(warning.startswith("cells a, b: ajx cannot tell"), warning)
            self.assertNotIn("hidden", warning)
            self.assertEqual(len(specmod.runner_warnings(spec, specmod.run_plan(spec, ["b"]))), 1)
            spec = load('[runner]\ntype = "wrapper"\nprefix = ["ssh", "h", "cd {workspace} &&"]')
            self.assertEqual(specmod.runner_warnings(spec, specmod.run_plan(spec)), [])


if __name__ == "__main__":
    unittest.main()
