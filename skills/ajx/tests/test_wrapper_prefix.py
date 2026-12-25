"""[runner] type = "wrapper": no text of the task, an argument or a path runs as a command through the prefix."""

import json
import os
import re
import shlex
import shutil
import subprocess
import sys
import tempfile
import unittest
from pathlib import Path
from unittest import mock

import _guard  # noqa: F401, E402  (no test starts a real agent program)

SKILL = Path(__file__).resolve().parents[1]
sys.path.insert(0, str(SKILL / "lib"))

from ajx import plugins, spec as specmod, wrapper_prefix  # noqa: E402

ROWS = json.loads((SKILL / "tests/fixtures/wrapper-prefix.json").read_text(encoding="utf-8"))["rows"]
ARGV = ["claude", "-p", "it's `id`"]
LINE = """claude -p 'it'"'"'s `id`'"""
TWICE = """'claude -p '"'"'it'"'"'"'"'"'"'"'"'s `id`'"'"''"""
HOSTILE = ["`touch RAN`", "$(touch RAN)", "$HOME", "it's; touch RAN; echo 'x", '"; touch RAN; "', "a\ntouch RAN\nb", "a && touch RAN",
           "*", "-rf", "--", "", " ", "hist!x !! !$", "a\\' $(touch RAN) (touch RAN) \\", "%s %d 100% \\n \\047", "tab\tcr\r", "é ✓",
           "#touch RAN", "~", "{a,b}", "| touch RAN", "\n", "'\n`touch RAN`\n'",
           "{a,{b,c}}", "{1..3}", "it's {a,b}! `touch RAN` {a,b}", "Run `touch RAN` {", "--tools", "Read,Write", "all done}!", "{a,b}",
           "\U0001f460touch RAN\U0001f460", "the \U0001f427 page; touch RAN; the \U0001f427 icon", "\U0001f389\U0010ffff", "中文 é"]
# In GB18030 the last byte of 第, the 7 and the quote after it are one character to bash; in GBK on macOS 第 and the quote.
FAR = [["第7", "; touch RAN; ", "第7"], ["第", "; touch RAN; ", "第"], ["-é\n\n", "é1\n", "\n", "100% 第%s", "", "`touch RAN`", "第7", "$(touch RAN)", "文25", "\udcff8", "7", "第7章 é3'4"]]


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
                    for text in [HOSTILE, ["{a,b}", *HOSTILE], HOSTILE[-9:-4], *([t] for t in HOSTILE if prefix[2:] == [])]:
                        with self.subTest(shell=shell, prefix=prefix[1:], text=text):
                            full = wrap({"prefix": prefix, "workspace": str(tmp / "a b"), **conf}, [str(tool), "-p", *text])
                            done = subprocess.run(full, cwd=tmp, capture_output=True, timeout=30,
                                                  env={**os.environ, "LC_ALL": "C.UTF-8"},   # there a tcsh cuts emoji
                                                  input=b"touch RAN\n")   # adapters put the task text here
                            self.assertEqual(done.stdout.decode().split("\0")[:-1], ["-p", *text], done.stderr)
                            self.assertEqual(list(tmp.rglob("RAN")), [])

    def test_no_text_runs_when_the_far_side_has_a_chinese_or_japanese_locale(self):
        with tempfile.TemporaryDirectory() as tmp:
            tmp = Path(tmp).resolve()
            if not shutil.which("locale"):
                self.skipTest("no locale program")
            if sys.platform == "linux" and shutil.which("localedef"):
                subprocess.run(["localedef", "-c", "-i", "zh_CN", "-f", "GB18030", str(tmp / "zh_CN.GB18030")], capture_output=True)
            tool = tmp / "show"
            tool.write_text('#!/bin/sh\nwas=$LC_ALL; export LC_ALL=C; printf "%s\\0" "$was" "$@"\n')   # sh itself adds bytes in GBK
            tool.chmod(0o755)
            for name in ("zh_CN.GB18030", "zh_CN.GBK", "zh_TW.Big5", "ja_JP.SJIS"):
                env = {**os.environ, "LC_ALL": name}
                if (tmp / name).exists():
                    env["LOCPATH"] = str(tmp)
                if subprocess.run(["locale", "charmap"], env=env, capture_output=True).stdout.strip() in (b"US-ASCII", b"ANSI_X3.4-1968", b""):
                    continue   # not on this system
                for shell in filter(shutil.which, ("sh", "bash", "dash", "zsh", "ksh", "tcsh")):
                    flags = ["-f", "-c"] if shell == "tcsh" else ["-c"]   # its start-up files can set another locale
                    for prefix in (["ssh", "host"], ["ssh", "host", "bash", "-c"], *([["bash", "-c"]] if shell == "bash" else [])):
                        for argv in FAR:
                            with self.subTest(locale=name, shell=shell, prefix=prefix, argv=argv):
                                line = " ".join(wrap(prefix, [str(tool), *argv])[2:])
                                done = subprocess.run([shell, *flags, os.fsencode(line)], cwd=tmp, env=env, capture_output=True, timeout=30)
                                self.assertEqual(done.stdout, b"".join(os.fsencode(a) + b"\0" for a in [name, *argv]), done.stderr)
                                self.assertFalse((tmp / "RAN").exists())

    def test_a_line_for_printf_holds_no_character_a_shell_reads(self):
        for argv in (["claude", *HOSTILE], *(["claude", *a] for a in FAR)):
            [line] = wrap(["ssh", "host"], argv)[2:]
            self.assertTrue(line.startswith("sh -c '") and line.endswith("'"), line)
            self.assertIn(wrapper_prefix._PUT_BACK, line)
            text = line[7:-1].replace(wrapper_prefix._PUT_BACK, "")
            # A character that is not ASCII keeps four signs between it and the next quote: a bash can take the bytes
            # after it as a part of it.
            self.assertNotRegex(text, r"""[^\x00-\x7f][^"']{0,3}["']""")
            for ours in ("$(printf ", '")', "${1%.}", '"'):
                text = text.replace(ours, "")
            # bash 3.2, the /bin/sh of macOS, expands {a,b} here.
            self.assertNotRegex(re.sub(r"\\[0-7]{3}", "", text), r"""[{}\n!\\'"$`]""")
            # A tcsh (6.24.14 of Amazon Linux) cuts a character above U+FFFF to one byte: U+1F460 became a backtick.
            self.assertLessEqual(max(text), "\uffff")
        self.assertIn('"$(printf "\\360\\237\\221\\240\\377")"', wrap(["ssh", "host"], ["claude", "\U0001f460\udcff"])[2])
        self.assertIn("中文中文", wrap(["ssh", "host"], ["claude", "中文中文 long"])[2])   # not four times longer

    def test_a_program_path_with_an_equals_sign_is_no_assignment_for_env(self):
        with tempfile.TemporaryDirectory() as tmp:
            tool = Path(tmp).resolve() / "a=b"
            tool.write_text('#!/bin/sh\nprintf %s "$1"\n')
            tool.chmod(0o755)
            [line] = wrap(["ssh", "h"], [str(tool), "echo", "RAN é"])[2:]
            for name in ("C.UTF-8", "de_DE.ISO-8859-1"):
                done = subprocess.run(["sh", "-c", line], capture_output=True, env={**os.environ, "LC_ALL": name}, timeout=30)
                self.assertEqual(done.stdout, b"echo", done.stderr)

    def test_what_a_prefix_passes_on(self):
        rows = json.loads((SKILL / "tests/fixtures/wrapper-prefix.json").read_text(encoding="utf-8"))["reach"]
        for row in rows:
            with self.subTest(row=row):
                prefix = wrapper_prefix.Prefix(row)
                self.assertEqual((*prefix.reach(), prefix.spoils), (row["env"], row["by"], row["here"], row["packed"]))
        text, names = wrapper_prefix.Prefix({"prefix": ["ssh", "-o", "SendEnv=KEPT", "h"]}).env_warning(
            [("[env]", "AWS_PROFILE"), ("[env]", "KEPT"), ("sign-in", "AWS_PROFILE"), ("sign-in", "KEY")])
        self.assertTrue(text.startswith("the worker does not get what ajx sets here: AWS_PROFILE ([env]), KEY (sign-in). ssh in"), text)
        self.assertEqual(names, ["AWS_PROFILE", "KEY"])

    def test_sudo_with_a_shell_gives_the_worker_the_exact_text(self):
        def as_sudo(shell, command):   # a backslash before each byte but letters, digits, _, - and $, one line, `shell -c`
            line = b" ".join(re.sub(rb"([^A-Za-z0-9_$-])", rb"\\\1", os.fsencode(word)) for word in command)
            return subprocess.run([shell, "-c", line], cwd=tmp, input=b"touch RAN\n", capture_output=True, timeout=30)
        with tempfile.TemporaryDirectory() as tmp:
            tmp = Path(tmp).resolve()
            tool = tmp / "show"
            tool.write_text('#!/bin/sh\nLC_ALL=C; export LC_ALL; printf "%s\\0" "$@"\n')
            tool.chmod(0o755)
            for shell in filter(None, map(shutil.which, ("sh", "bash", "dash", "zsh", "ksh", "tcsh", "csh", "fish"))):
                for text in (HOSTILE, *FAR, ["Costs $20, $HOME and ${HOME}\nsecond line\n\n", "", "$$ $- $@", "許功蓋; touch RAN; "]):
                    for prefix in (["sudo", "-i"], ["sudo", "-s", "bash", "-c"], ["ssh", "h", "sudo", "-i"], ["ssh", "h", "sudo", "-i", "bash", "-lc"]):
                        with self.subTest(shell=shell, prefix=prefix, text=text):
                            full = wrap(prefix, [str(tool), *text])
                            if full[0] == "ssh":   # the shell of the host cuts the line into words
                                words = subprocess.run([shell, "-c", f"{tool} {' '.join(full[4:])}"], capture_output=True, check=True, timeout=30)
                                full = ["sudo", "-i", *map(os.fsdecode, words.stdout.split(b"\0")[:-1])]
                            done = as_sudo(shell, full[2:])
                            self.assertEqual(done.stdout, b"".join(os.fsencode(a) + b"\0" for a in text), done.stderr)
                            self.assertEqual(list(tmp.rglob("RAN")), [])
            # a long Chinese text still fits into one argument of 128 KB where the locale is UTF-8
            text = "中文字" * 6000 + "\n"
            with mock.patch.dict(os.environ, {"LC_ALL": "C.UTF-8"}):
                full = wrap(["sudo", "-i"], [str(tool), text])
            self.assertEqual(as_sudo("sh", full[2:]).stdout.decode(), text + "\0")
        self.assertEqual(wrap(["sudo", "-i"], ["claude", "-p", "it's"]), ["sudo", "-i", "claude", "-p", "it's"])
        with self.assertRaises(ValueError):   # sudo would change the path
            wrap({"prefix": ["sudo", "-i", "env", "-C", "{workspace}"], "workspace": "/a$b"})

    def test_a_script_that_hands_the_text_to_a_shell_is_refused(self):
        with tempfile.TemporaryDirectory() as tmp:
            script = Path(tmp).resolve() / "box"
            for text, name in (('#!/bin/sh\nexec ssh me@host "$@"\n', "ssh"), ('#!/bin/bash\nHOST=h\ntimeout 60 /usr/bin/ssh \\\n  -t "$HOST" $* # x\n', "ssh"),
                               ('#!/bin/sh\ncd /x && eval "$@"\n', "eval"), ('#!/bin/sh\ndocker exec c bash -lc "$*"\n', "bash"),
                               ('#!/bin/sh\n# ssh h "$@"\nexec "$@"\n', ""), ('#!/bin/bash\nssh h "$(printf \'%q \' "$@")"\n', ""),
                               ('#!/bin/bash\neval set -- "$(getopt -o +x -- "$@")"\n[ "$1" = -- ] && shift\nexec "$@"\n', ""),
                               ('#!/bin/sh\ncat <<EOF\n  ssh host "$@"\nEOF\nexec "$@"\n', ""),
                               ('#!/bin/sh\nssh host "cd /tmp && $*"\n', 'ssh'),
                               ('#!/bin/sh\nsu - bob -c "cd /x && $*"\n', 'su'),
                               ('#!/bin/sh\n# quote it\nif ssh h "$@"; then exit 0; fi\n', 'ssh'),
                               ('#!/bin/sh\nrun() { ssh h "$@"; }; run "$@"\n', ''),
                               ('#!/bin/sh\nretry 3 ssh h "$@"\n', 'ssh'),
                               ('#!/bin/sh\nssh -fN bastion & exec "$@"\n', ''),
                               ('#!/bin/sh\nssh h true # for "$@"\nexec "$@"\n', ''),
                               ('#!/bin/sh\necho ssh "$@"; exec "$@"\n', ''),
                               ('#!/bin/sh\nexec bwrap --ro-bind /etc/ssh /etc/ssh "$@"\n', ''),
                               ('#!/bin/sh\nexec sh -c \'cd /x && exec "$@"\' _ "$@"\n', ''),
                               ('#!/bin/bash\nGIT_SSH_COMMAND="ssh -i /k -o A=no" exec "$@"\n', ''),
                               ('#!/bin/sh\nexec docker run --rm -e GIT_SSH_COMMAND="ssh -i /k" img "$@"\n', ''),
                               ('#!/bin/sh\nexec bash -c \'ssh -fN tunnel; exec "$@"\' _ "$@"\n', ''),
                               ('#!/bin/sh\nlog "no ssh here: $*"\nexec "$@"\n', ''),
                               ('#!/bin/sh\nnix-shell -p git ssh --run "$*"\n', ''),
                               ('#!/bin/bash\neval set -- "$(getopt -n "$(basename "$(readlink -f "$0")")" -o +v -- "$@")"\nexec "$@"\n', ''),
                               ('#!/bin/sh\ncat <<END-USAGE\nx\nEND-USAGE\nssh h "$@"\n', 'ssh'),
                               ('#!/bin/sh\nsshpass -f f ssh h "$@"\n', 'ssh'),
                               ('#!/bin/bash\nremote() { ssh build@h "$@"; }\nremote mkdir -p /c\nexec "$@"\n', ''),
                               ('#!/bin/sh\nssh vault cat /key | "$@"\n', ''),
                               ('#!/bin/sh\neval "exec \\"\\$@\\""\n', ''),
                               ('#!/bin/sh\nssh h "echo \\$*"; exec "$@"\n', ''),
                               ('#!/bin/sh\nc="$*"; set -- -N h; ssh "$@" & exec $c\n', ''),
                               ('#!/bin/sh\ncat x | ssh h "$@"\n', 'ssh'),
                               ('#!/bin/bash\nset -euo pipefail\nssh build@h "$@"\n', 'ssh'),
                               ('#!/bin/sh\nset -x\nssh h "cd /srv && $*"\n', 'ssh'),
                               ('#!/bin/sh\necho "usage()"\nssh h "$@"\n', 'ssh'),
                               ('#!/bin/sh\nset -e -- nice "$@"\nssh h true; exec "$@"\n', ''),
                               ('#!/bin/bash\nremote::run() {\n  ssh h "$@"\n}\nremote::run true\nexec "$@"\n', ''),
                               ('#!/bin/bash\nif true; then run() {\nssh h "$@"\n}; fi\nexec "$@"\n', ''),
                               ('#!/bin/bash\nset -o errexit -- -N h\nssh "$@"\n', ''),
                               ('#!/bin/sh\nssh h true && exec "$@"\n', ""), ('#!/usr/bin/env python3\nssh "$@"\n', ""), ('ssh h "$@"\n', "")):
                script.write_text(text)
                for prefix in ([str(script)], ["nice", str(script), "x"]):
                    with self.subTest(text=text, prefix=prefix):
                        if name:
                            with self.assertRaisesRegex(ValueError, f"hands its arguments to {name}, which"):
                                wrap(prefix)
                        else:
                            wrap(prefix)
                        wrap(prefix, shell_join=True)   # the person said which it is
                        wrap(prefix, shell_join=False)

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
            spec["trial"]["workspace_root"] = str(Path(tmp) / "repo" / "ws")
            (Path(tmp) / "repo" / ".git").mkdir(parents=True)
            own, warning = specmod.runner_warnings(spec, specmod.run_plan(spec))
            self.assertRegex(own, r"^cells a, b: trial.workspace_root .* is inside the git repository .*/repo\. ")
            self.assertRegex(warning, "is inside the git repository .* a folder outside ")
            spec["task"]["fixture_dir"] = str(Path(tmp) / "repo")   # the workspace gets a repository of its own
            self.assertNotIn(own, specmod.runner_warnings(spec, specmod.run_plan(spec)))


if __name__ == "__main__":
    unittest.main()
