"""Commands that can fail unseen, and checks whose program is not there. The Go twin is internal/spec/shellchecks_test.go."""

import sys
import tempfile
import unittest
from pathlib import Path

import _guard  # noqa: F401

sys.path.insert(0, str(Path(__file__).resolve().parents[1] / "lib"))

from ajx import envcheck, shellchecks  # noqa: E402

LOST = (
    ("test -f a\ntest -f b", "test -f a", "line"),
    ("test -f a; test -f b", "test -f a", "line"),
    ("pytest -q\necho done", "pytest -q", "line"),
    ("cd app\ngrep -q x f\ntest -f g", "grep -q x f", "line"),
    ("test -f a && echo ok\ntest -f b && echo ok", "test -f a && echo ok", "line"),
    ("python3 - <<'PY'\nassert 1\nPY\ntest -f b", "python3 -", "line"),
    ("server & P=$!\nsleep 1\ncurl -sf localhost:3000\nkill $P", "curl -sf localhost:3000", "line"),
    ("bash -c 'test -f a; test -f b'", "test -f a", "line"),
    ("if true; then\n test -f a\n test -f b\nfi", "test -f a", "line"),
    ("for f in a b; do test -f $f; done", "test -f $f", "loop"),
    ("npm test 2>&1 | tee log.txt", "npm test | tee log.txt", "pipe"),
    ("set -e\n! grep -q TODO a\ntest -f b", "! grep -q TODO a", "kept"),
    ("set -e\ntest -f a && test -f b\ntest -f c", "test -f a && test -f b", "kept"),
    ("set -e\nbash -c 'bad; good'", "bad", "line"),
    ("ls | while read f; do test -s \"$f\"; done\ntest -f b", "test -s \"$f\"", "loop"),
    ("ls | while read f; do test -s \"$f\" || exit 1; done\ntest -f b", "test -s \"$f\" || exit 1", "inner"),
    ("(npm run build; npm test) || exit 1", "npm run build", "line"),
    ("test -f a || { echo no; exit 1; }\nnpm run lint\nnpm test", "npm run lint", "line"),
    ("# don't skip\nnpm run lint # it's\nnpm test", "npm run lint", "line"),
    ("{ npm run lint; npm test; } 2>&1 | tee log", "{ ... } | tee log", "pipe"),
    ("pytest && echo PASS || echo FAIL", "pytest && echo PASS || echo FAIL", "answer"),
    ("curl -f https://bob:secret-word@h/x\ntest -f b", "curl -f https://***@h/x", "line"),
    ("[ \"$(./app 1 2)\" = \"3\" ]\n[ \"$(./app \"2\" 2)\" = \"4\" ]", "[ \"$(./app 1 2)\" = \"3\" ]", "line"),
    ("npm run build || (echo bad; exit 1)\nnpm test", "npm run build || ( ... )", "inner"),
    ("test -f ${OUT}/a.txt\nnpm test", "test -f ${OUT}/a.txt", "line"),
    ("cut -d' ' -f1 a\nnpm test", "cut -d' ' -f1 a", "line"),
)
NOT_LOST = (
    "test -f a", "test -f a # first\n", "set -e\ntest -f a\ntest -f b", "set -eu\npytest\ntest -f b", "cd x && pytest", "X=1\ntest -f $X",
    "out=$(cat f)\ntest \"$out\" = x", "test -f a && \\\ntest -f b", "test -f a &&\n test -f b", "mkdir -p t\ncp a t\npytest t", "npm ci\nnpm test",
    "pytest\ncode=$?\ntest $code = 0", "if ! test -f a; then echo no; exit 1; fi\ntest -f b", "test -f a || exit 1\ntest -f b",
    "test -f a || { echo no; exit 1; }\ntest -f b", "fail() { echo \"$1\"; exit 1; }\ntest -f a || fail \"no a\"\ntest -f b",
    "for i in 1 2 3; do curl -sf x && break; sleep 1; done\ncurl -sf x", "python3 - <<'PY'\nimport os\nassert os.path.exists('a')\nPY",
    "cat a | grep -q x", "bash -ec 'test -f a; test -f b'", "bash -euo pipefail -c 'npm test | tee l'", "[ -f .env ] && . ./.env\nnpm test",
    "while ! curl -s x; do sleep 1; done\ntest -f a", "case $x in a) b;; esac\ntest -f b", ". .venv/bin/activate\npytest",
    "for f in a b; do test -s \"$f\" || exit 1; done",
    "set -Eeuo pipefail\nnpm run lint\nnpm test",
    "grep -q TODO a && (echo t; exit 1)\npytest",
    "grep -q TODO a && { echo t; exit 1; }\npytest",
    "fail() {\n echo \"F: ${1}\"\n exit 1\n}\ngrep -q TODO s && fail \"x\"\ntest -f a || fail \"no a\"\ntest -f b",
    "ls | while read f; do test -s \"$f\" || exit 1; done || exit 1\ntest -f b",
    "(npm run build || exit 1; npm test) || exit 1",
    "bash -c 'diff <(sort a) <(sort b)'",
    "node s.js & disown\ntest -f a",
    "test \"$?\" = 0; test -f a",
    "[ \"$(cat a)\" = \"1\" ] || exit 1\necho \"ok\"\nnpm run x || exit 1\nnpm test",
    "function die { echo \"$1\"; exit 1; }\nnpm run build || die \"b\"\nnpm test",
    "eval \"npm run x || exit 1\"\nnpm test",
    "files=(a.txt b.txt)\nfor f in \"${files[@]}\"; do test -f \"$f\" || exit 1; done",
    "grep -q 'it'\\''s; ok' note.txt",
    "(( n > 3 ))\ntest -f a",
)

MISSING = (
    ("a >&2; $MY_TOKEN x", 127, "/bin/sh: line 1: abcdQlongvalue: command not found", "(/bin/sh: line 1: ...: command not found)"),
    ("gone -q", 127, "/bin/sh: 1: gone: not found\n", "was not found (/bin/sh: 1: gone: not found). If the worker was to install it"),
    ("gone", 127, "", "was not found (exit 127)"),
    ("exit 127", 127, "some words\n", "was not found (exit 127)"),
    ("./x", 126, "/bin/sh: line 0: ./x: Permission denied", "could not be started (/bin/sh"),
    ("./build/app", 127, "/bin/sh: line 1: ./build/app: No such file or directory", "If the worker was to make it"),
    ("! gone", 0, "/bin/sh: line 1: gone: command not found", "The check passed without it"),
    ("! gone || exit 1", 0, "/bin/sh: line 1: gone: command not found", "The check passed without it"),
    ("gone || grep x a", 0, "/bin/sh: 1: gone: not found", ""),
    ("python3 t.py", 0, "sh: foo: not found", ""),
    ("./chk.sh", 1, "./chk.sh: line 2: jqq: command not found", "was not found (./chk.sh"),
    ("python3 -m pytest", 1, "/usr/bin/python3: No module named pytest", "was not found (/usr"),
    ("gone", 1, "error: page not found", ""),
    ("gone", 1, "", ""),
    ("./app get k", 1, "./app: k: not found", ""),
    ("! jqq .x a 2>&1", 0, "/bin/sh: 1: jqq: not found", "passed without it"),
    ("! jqq '.a || .b' a", 0, "/bin/sh: 1: jqq: not found", "passed without it"),
)


class ShellChecksTest(unittest.TestCase):
    def test_a_failure_that_the_shell_passes_over(self):
        for cmd, command, why in LOST:
            with self.subTest(cmd=cmd):
                self.assertEqual(shellchecks.lost_failure(cmd), (command, why))
        for cmd in NOT_LOST:
            with self.subTest(cmd=cmd):
                self.assertIsNone(shellchecks.lost_failure(cmd))
        # what only prepares a check is the work of a setup; a check of the output sees what a command printed
        self.assertEqual(shellchecks.lost_failure("npm ci\nnpm run build", "setup"), ("npm ci", "line"))
        self.assertIsNone(shellchecks.lost_failure("./report\n./total", asked=True))

    def test_the_words_of_each_warning(self):
        two = "one-tool x\ntwo-tool y"
        setup, verify, teardown = shellchecks.lost_failure_warnings({key: [{"name": "n", "run": two}] for key in ("setup", "verify", "teardown")})
        self.assertIn("the check 'n' can pass when 'one-tool x' fails", verify)
        self.assertIn("the worker starts all the same", setup)
        self.assertIn("put `|| exit 1` behind it", setup)
        self.assertIn("what it should remove can stay", teardown)
        self.assertIn("a [[teardown]] of its own", teardown)

    def test_a_program_that_is_not_there(self):
        with tempfile.TemporaryDirectory() as folder:
            here = Path(folder, "here")
            here.write_text("#!/bin/sh\n")
            here.chmod(0o755)
            for cmd, want in {
                "here && gone-1 -q": "gone-1", "timeout-x 5 here": "timeout-x", "test \"$(gone-2 .a f)\" = 1": "gone-2", "here | gone-3": "gone-3",
                "./gone": "", "/opt/gone": "", "$TOOL x": "", "gone || here": "", "command -v gone && gone": "", ". env/bin/activate\ngone": "",
                "PATH=$PWD/bin:$PATH gone": "", "x=(gone b)": "", "(( gone > 3 ))": "", "here 'a'\\''; gone'": "", "test -f a; [ -f b ]; echo x": "", "if gone; then here; fi": "", "gone() { here; }\ngone": "",
            }.items():
                with self.subTest(cmd=cmd):
                    spec = {"setup": [], "verify": [{"type": "shell", "name": "c", "run": cmd}]}
                    got = shellchecks.missing_program_warnings(spec, [folder])
                    self.assertEqual([want] if want else [], [w.split(" starts ")[1].split(",")[0] for w in got])
                    spec["setup"] = [{"run": "npm install -g x"}]  # it may install it
                    self.assertEqual(shellchecks.missing_program_warnings(spec, [folder]), [])

    def test_a_program_that_was_not_there(self):
        for run, code, stderr, want in MISSING:
            with self.subTest(run=run, code=code, stderr=stderr):
                got = shellchecks.program_missing({"type": "shell", "run": run}, {"exit_code": code, "stderr": stderr, "passed": code == 0})
                self.assertIn(want, got)
                self.assertEqual(bool(want), bool(got))
        self.assertEqual("", shellchecks.program_missing({"type": "shell", "run": "gone", "expect_exit": 127}, {"exit_code": 127, "passed": True}))

    def test_it_stands_beside_the_verdict(self):
        verify = {"checks_without_program": ["a"], "check_notes": ["a: x", "b: y"]}
        self.assertEqual("1 check(s) did not find a program they need; 1 check(s) have a note on what they saw",
                         envcheck.verdict_doubt("failed", [], {}, verify))


if __name__ == "__main__":
    unittest.main()
