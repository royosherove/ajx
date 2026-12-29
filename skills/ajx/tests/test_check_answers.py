"""What a check or a cleanup says is true: credential errors anywhere in an output, lines whatever ends them, the
body of any answer, and a check that could not be made is not a failure."""

import json
import os
import random
import re
import sys
import tempfile
import threading
import time
import unittest
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
from pathlib import Path
from unittest import mock

import _guard  # noqa: F401, E402  (no test starts a real agent program)

sys.path.insert(0, str(Path(__file__).resolve().parents[1] / "lib"))

from ajx import auth_lines, envcheck, environments, known_values, outsearch, runner, spec, util  # noqa: E402
from ajx.builtin.generic import FileExistsCheck, HttpCheck, ShellCheck  # noqa: E402

FLOOD = "i=0; while [ $i -lt 9000 ]; do echo \"delete: s3://b/$i\"; i=$((i+1)); done"


class AuthErrors(unittest.TestCase):
    def test_a_scan_finds_what_the_lines_hold_however_they_are_written(self):
        rng = random.Random(3)
        words = ("An error occurred (AccessDenied) when calling X", "Error: ExpiredToken", "403 Forbidden", "ok", "",
                 "delete: s3://b/k.json", "\x1b[31mAccessDenied\x1b[0m: no", "token refreshed", "é (ExpiredToken) é",
                 "z" * 300 + " AADSTS700016")
        for _ in range(300):
            text = "".join(rng.choice(words) + rng.choice(("\n", "\r\n", "\r")) for _ in range(rng.randrange(30)))
            text += rng.choice(words)
            scan, rest = auth_lines.AuthScan(), text.encode()
            while rest:
                size = rng.randrange(1, len(rest) + 1)
                scan.feed(rest[:size])
                rest = rest[size:]
            self.assertEqual(scan.lines(), envcheck.auth_error_lines(text, limit=1000), repr(text))

    def test_both_clis_look_for_the_same_words(self):
        source = Path(__file__).resolve().parents[3] / "internal" / "util" / "auth_lines.go"
        if not source.exists():
            self.skipTest("an installed skill has no Go source")
        for name, mine in (("authWords", auth_lines.WORDS), ("authPhrases", auth_lines.PHRASES)):
            text = source.read_text().split(f"var {name} = wordList(", 1)[1].split('")\n', 1)[0] + '"'
            words = "".join(part.split('"')[1] for part in text.splitlines()).split("|")
            self.assertEqual([word.decode() for word in mine], words)

    def test_little_is_kept_of_a_long_line(self):
        scan = auth_lines.AuthScan()
        for i in range(500):
            scan.feed(b"x" * 9973 + (b" (AccessDenied) " if i == 200 else b""))
        self.assertLessEqual(len(scan._rest), auth_lines.WINDOW)
        self.assertIn(len(scan.lines()), (1, 2))

    def test_a_known_value_is_not_kept(self):
        # The lines go into a record: a value is taken out before a line is clipped or cut into pieces.
        value = "zq7-" + "Rw" * 20 + "-end"
        with mock.patch.object(known_values, "_values", set()), mock.patch.object(known_values, "_ready", None):
            known_values.note("MY_TOKEN", value)
            known_values.note("TWO_LINES", "RwRw-one\nRwRw-two")
            known_values.note("LONG_TOKEN", "RwRw-long" * 110)
            for line in ("AccessDenied for " + value, "AccessDenied " + "x" * 210 + value,
                         "y" * (auth_lines.WINDOW - auth_lines.OVERLAP - 10) + value + " AccessDenied " + "z" * auth_lines.OVERLAP,
                         "AccessDenied RwRw-one\nRwRw-two", "AccessDenied zq7-RwRw\x1b[31m" + value[8:],
                         "AccessDenied " + ("RwRw-long" * 110 + " ") * 9, "AccessDenied " + value[:-3]):
                scan = auth_lines.AuthScan()
                scan.feed(line.encode() + b"\n")
                got = "\n".join(scan.lines())
                self.assertIn("<redacted>", got)
                self.assertNotIn("RwRw", got)

    def test_an_error_far_from_the_end(self):
        run = f"(echo 'An error occurred (AccessDenied): no'; {FLOOD})"
        for how, shell in (("host", lambda cmd: util.run_shell(cmd, "/", timeout=60)),
                           ("environment", lambda cmd: environments._tail_process(["/bin/sh", "-c", cmd], "/", 60,
                                                                                  dict(os.environ)))):
            for stream, to, other in (("stdout", "", "stderr"), ("stderr", " >&2", "stdout")):
                with self.subTest(how=how, stream=stream):
                    res = shell(run + to)
                    self.assertNotIn("AccessDenied", res[stream])
                    self.assertEqual(auth_lines.auth_errors_of(dict(res), other), [])
                    self.assertEqual(auth_lines.auth_errors_of(res, "stdout", "stderr"),
                                     ["An error occurred (AccessDenied): no"])
                    self.assertNotIn(auth_lines.SEEN, res)
        self.assertEqual(auth_lines.auth_errors_of({"stderr": "x\nBad credentials"}, "stderr"), ["Bad credentials"])

    def test_a_passed_test_is_no_error_of_a_check(self):
        res = util.run_shell("printf 'test_401 (T.test) returns 401 Unauthorized ... ok\\n  \\342\\234\\223 says 403 Forbidden (3 ms)\\n"
                             "PASS AccessDenied\\nExpiredToken\\n' >&2", "/")
        self.assertEqual(auth_lines.check_auth_errors_of(dict(res), "x"), ["ExpiredToken"])
        self.assertEqual(len(auth_lines.auth_errors_of(res, "stderr")), 4)

    def test_an_early_error_of_a_plain_command_that_worked(self):
        plain = ("npm test\n[ $? -eq 0 ]", "v=$(cat v); test -n \"$v\" && npm test",
                 "npm test", "npm test && npm run e2e 2>&1", "\nset -e\ncd app\nnpm test\n", "cd .; npm test",
                 "npm test || exit 1", "cd \"$(pwd)\" && npm test", "U=\"http://x/?a=1&b=2\" npm test",
                 "sleep 1 & npm test", "grep -qE \"a|b\" f", "FOO=1\nnpm test", "npm test > log 2>&1", "npm \\\n test",
                 "./server & ./test.sh", "npm ci\nnpm test", "set -eo pipefail\nnpm test | tee test.log",
                 "npm test; exit $?", "npm test || { echo failed; exit 1; }", "if ! npm test; then exit 1; fi",
                 "if ! npm test; then echo bad; exit 1; fi", "npm test\nstatus=$?\nexit $status",
                 "export X=$(echo 1); npm test", "npm test > out.txt\ntest -f out.txt", "npm test || (echo bad; exit 1)",
                 "test \"$(wc -l < o)\" -eq 3 && npm test", "pytest -q \"$D\" -k \"a|b\"",
                 "go test ./... # all; ! the tests", "set -e\nnpm test\necho ok",
                 "if npm test; then echo ok; else exit 1; fi", "for f in t/*.sh; do sh $f || exit 1; done",
                 "npm test | tee log")
        hiding = ("aws x || { echo gone; }", "aws x\n[ $? -ne 0 ]", "case \"$(aws x)\" in \"\") exit 0;; esac", "out=$(aws x); test -z \"$out\"",
                  "! aws x | grep -q y", "! aws x", "aws x; true", "aws x\ntrue", "aws x || true", "test -z $(aws x)",
                  "[ -z \"$(aws x)\" ]", "aws x | grep -c y", "test -z `aws x`", "if ! aws x; then exit 0; fi",
                  "(! aws x)", "aws s3 ls \"s3://$B\" || echo \"gone\"", "aws s3 ls \"s3://$B\" \"$R\" | wc -l",
                  "set -e\nif aws s3 ls s3://b; then\n  echo still there\n  exit 1\nfi", "aws s3 rb s3://b; echo done",
                  "aws s3 ls s3://b && exit 1; echo gone", "sh -c 'aws s3 ls s3://b || true'", "bash -c \"! aws x\"",
                  "test \"$(aws s3 ls \"s3://$B\")\" = \"\"")
        for command, code, want in (*((c, 0, []) for c in plain), *((c, 0, ["ExpiredToken"]) for c in hiding),
                                    ("npm test", 1, ["ExpiredToken"])):
            with self.subTest(command=command):
                res = {"exit_code": code, "stderr": "long after", auth_lines.SEEN: {"stderr": ["ExpiredToken"]}}
                self.assertEqual(auth_lines.check_auth_errors_of(res, command), want)

    def test_many_passed_tests_do_not_hide_an_error(self):
        scan = auth_lines.AuthScan()
        scan.feed(b"".join(b"test_%d returns 401 Unauthorized ... ok\n" % i for i in range(3000)) + b"Unable to locate credentials\n")
        self.assertEqual(scan.lines()[-1], "Unable to locate credentials")
        self.assertEqual(len(scan.lines()), 6)

    def test_a_preflight(self):
        entry = {"name": "p", "run": f"echo 'token has expired'; {FLOOD}", "timeout": 60}
        self.assertFalse(envcheck.run_preflight([entry], "/", dict(os.environ))[0]["passed"])
        self.assertTrue(envcheck.run_preflight([{**entry, "allow_auth_errors": True}], "/", dict(os.environ))[0]["passed"])


class Lines(unittest.TestCase):
    def test_file_and_output_are_read_alike(self):
        for text, pattern, want in (
                (b"id,item,quantity\r\n1,pen,3\r\n", "^id,item,quantity$", True), (b"a\r\nid,item\r\n", "^id,item$", True),
                (b"a\rb\rc", "^b$", True), (b"\xef\xbb\xbfid,item\r\n1,pen\r\n", "^id,item$", True),
                (b"\xef\xbb\xbfid\n", "^\ufeffid$", True), (b"\xef\xbb\xbfid\n", r"^\ufeffid$", True),
                (b"\xef\xbb\xbf\xef\xbb\xbfid\n", "^id$", False), (b"a\n\xef\xbb\xbfid\n", "^id$", False),
                (b"\xef\xbb\xbf", "^$", True), (b"a\xffb\r\n", "^a.b$", True),
                (b"x" * 3_000_000 + b"end\r\nlast", "end$", True), (b"id,item\n", "^item$", False),
                (b"id,total\r\n7,42\r\n", r"^7,[^\r\n]+$", True), (b"path=C:\\reports\r\n", r"^path=C:\\reports$", True),
                (b"a\r\nb\r\n", r"a\r?\nb$", True)):
            with self.subTest(text=text[:40], pattern=pattern), tempfile.TemporaryDirectory() as folder:
                (Path(folder) / "out.csv").write_bytes(text)
                ctx = {"workspace": folder, "env": {}, "check_env": {}, "unset_env": ()}
                self.assertEqual(FileExistsCheck().run({"path": "out.csv", "contains": pattern}, ctx)["passed"], want)
                res = ShellCheck().run({"run": "cat out.csv", "expect_stdout": pattern, "timeout": 30}, ctx)
                self.assertEqual(res["passed"], want, res["detail"])

    def test_a_file_can_be_asked_for_its_line_ends(self):
        for big in (b"", b"x\n" * 700_000):
            for pattern, dos, unix in ((r"a\r\nb", True, False), ("b\r\n", True, False), (r"[^\r]\nend", False, True), (r"^b[^\r\n]*$", True, True),
                                       (r"^b[^\r]*$", True, True)):
                for text, want in ((b"a\r\nb\r\nend", dos), (b"a\nb\nend", unix)):
                    with self.subTest(big=len(big), pattern=pattern, text=text), tempfile.TemporaryDirectory() as folder:
                        (Path(folder) / "f").write_bytes(big + text)
                        self.assertEqual(FileExistsCheck().run({"path": "f", "contains": pattern}, {"workspace": folder})["passed"], want)

    def test_a_long_file_is_read_in_pieces_up_to_the_limit(self):
        with tempfile.TemporaryDirectory() as folder, mock.patch.object(FileExistsCheck, "LIMIT", 3_000_000):
            for name, text in (("a.log", b"x\n" * 1_400_000 + b"\nthe end"), ("b.log", b"x\n" * 1_600_000 + b"\nthe end")):
                (Path(folder) / name).write_bytes(text)
            for path, count, want, detail in (
                    ("a.log", 1, True, "1 match(es): ['a.log']"), ("*.log", 1, True, "1 match(es): ['a.log']"),
                    ("b.log", 1, False, "0 match(es): []; only the first 3 MB were looked at of ['b.log']")):
                res = FileExistsCheck().run({"path": path, "contains": "^the end$", "min_count": count}, {"workspace": folder})
                self.assertEqual((res["passed"], res["detail"]), (want, detail))
            res = FileExistsCheck().run({"path": "a.log", "contains": "absent"}, {"workspace": folder})
            self.assertEqual(res["detail"], "0 match(es): []")

    def test_a_part_in_brackets_is_a_name_too(self):
        for case in json.loads((Path(__file__).parent / "fixtures" / "file_names.json").read_text())["cases"]:
            with self.subTest(path=case["path"], files=case["files"]), tempfile.TemporaryDirectory() as folder:
                for name in case["files"]:
                    (Path(folder) / name).parent.mkdir(parents=True, exist_ok=True)
                    (Path(folder) / name).write_text("x")
                check = {"type": "file_exists", "name": "page", "path": case["path"], "min_count": len(case["found"]) or 1}
                res = FileExistsCheck().run(check, {"workspace": folder})
                self.assertEqual((res["passed"], sorted(re.findall(r"'([^']*)'", res["detail"].partition(FileExistsCheck.LOOKED_FOR)[0]))), (bool(case["found"]), case["found"]), res)
                said = FileExistsCheck.read_as_set({"task": {"fixture_dir": folder}}, {**check, "min_count": 1})
                self.assertEqual(said.partition("write path = ")[2], f"'{case['said']}'" if case.get("said") else "", said)
                self.assertEqual(FileExistsCheck.read_as_set({"task": {}}, check), "")

        with tempfile.TemporaryDirectory() as folder:
            for path, detail in (("app/[slug]/page.tsx", "0 match(es): []; looked for app/[slug]/page.tsx by this name, and with each [ ] as one character of those in it"),
                                 ("[0-9]*.txt", "0 match(es): []"), ("[Mm]akefile", "0 match(es): []"), ("*.[Cc][Ss][Vv]", "0 match(es): []")):
                self.assertEqual(FileExistsCheck().run({"path": path}, {"workspace": folder})["detail"], detail)

    def test_a_name_in_brackets_leads_through_no_link_of_the_worker(self):
        with tempfile.TemporaryDirectory() as folder, tempfile.TemporaryDirectory() as away:
            for at in (Path(away) / "own", Path(folder) / "app" / "[slug]"):
                at.mkdir(parents=True)
                (at / "page.tsx").write_text("x")
            (Path(folder) / "app" / "s").symlink_to(away)
            with mock.patch.object(os, "listdir", side_effect=os.listdir) as asked:
                res = FileExistsCheck().run({"path": "app/[slug]/**/page.tsx"}, {"workspace": folder})
            self.assertIn("1 match(es): ['app/[slug]/page.tsx']", res["detail"])
            self.assertNotIn(Path(folder), [call.args[0] for call in asked.call_args_list], "app is looked up by its name")
            self.assertFalse([call for call in asked.call_args_list if str(call.args[0]).endswith(("/s", "/own"))])

    def test_a_plain_folder_is_found_as_the_disk_finds_it(self):
        with tempfile.TemporaryDirectory() as folder:
            (Path(folder) / "app" / "[slug]").mkdir(parents=True)
            (Path(folder) / "app" / "[slug]" / "page.tsx").write_text("x")
            self.assertEqual(FileExistsCheck().run({"path": "App/[slug]/page.tsx"}, {"workspace": folder})["passed"], (Path(folder) / "App").exists())   # a Mac's does

    @unittest.skipIf(os.geteuid() == 0, "root enters every folder")
    def test_a_folder_that_cannot_be_entered_hides_no_other_file(self):
        with tempfile.TemporaryDirectory() as folder:
            for name in ("a", "b/[slug]"):
                (Path(folder) / name).mkdir(parents=True)
            (Path(folder) / "a" / "sub").mkdir()
            (Path(folder) / "b" / "[slug]" / "page1.tsx").write_text("x")
            (Path(folder) / "a").chmod(0o444)
            try:
                for path in ("**/[slug]/*.tsx", "[a-z]*/**/page1.tsx", "**/page[0-9].tsx", "**/**/**/**/**/**/[slug]/*.tsx"):
                    res = FileExistsCheck().run({"path": path}, {"workspace": folder})
                    self.assertIn("1 match(es): ['b/[slug]/page1.tsx']", res["detail"], path)
            finally:
                (Path(folder) / "a").chmod(0o755)

    def test_a_mark_in_the_first_piece_alone(self):
        pieces = [b"\xef\xbb", b"\xbfid", b"\n", b""]
        self.assertEqual(outsearch.search("^id$", lambda size: pieces.pop(0)), outsearch.FOUND)


class Answer(BaseHTTPRequestHandler):
    BIG = b"0123456789abcde\n" * (1 << 12)

    def log_message(self, *_):
        pass

    def do_GET(self):
        big = self.BIG
        status, body = {"/404": (404, b'{"error":"not found"}'), "/500": (500, b"oops: database"),
                        "/late": (200, big * 2 + b"Order total 42"), "/mark": (200, b'\xef\xbb\xbf{"ok": true}'),
                        "/huge": (200, bytes(HttpCheck.BODY) + b"Order total 42"), "/just": (200, bytes(HttpCheck.BODY)),
                        "/cut": (200, big * 2), "/slow": (200, b"begin " + big), "/drip": (200, b""), "/line": (200, b"ok\n")}[self.path]
        self.send_response(status)
        self.send_header("Content-Length", str(len(body) + (500000 if self.path in ("/cut", "/slow", "/drip") else 0)))
        self.end_headers()
        try:
            while self.path == "/drip" and not self.server.over.wait(0.2):
                self.wfile.write(b"data: tick\n\n")
            self.wfile.write(body)
            self.wfile.flush()
            if self.path == "/slow":
                self.server.over.wait(20)
        except OSError:
            pass


class Bodies(unittest.TestCase):
    def test_expect_body_looks_at_the_whole_answer_of_any_status(self):
        server = ThreadingHTTPServer(("127.0.0.1", 0), Answer)
        server.over = threading.Event()
        threading.Thread(target=server.serve_forever, daemon=True).start()
        self.addCleanup(server.server_close)
        self.addCleanup(server.shutdown)
        self.addCleanup(server.over.set)
        none = "; expect_body not found"
        for path, pattern, status, passed, detail in (
                ("/404", "not found", 404, True, ""), ("/404", "absent", 404, False, none),
                ("/404", "not found", 200, False, ""), ("/500", "^oops: data", 500, True, ""),
                ("/late", "Order total 42", 200, True, ""), ("/late", "total 42$", 200, True, ""),
                ("/late", "total 43", 200, False, none), ("/mark", r'^\{"ok"', 200, True, ""),
                ("/line", "^ok$", 200, True, ""), ("/line", "^o$", 200, False, none),
                ("/huge", "Order total", 200, False, none + " in the first 10 MB; the answer is longer, and the rest was "
                                                            "not looked at"),
                ("/just", "Order total", 200, False, none), ("/cut", "Order total", 200, False, none + "; the answer broke off"),
                ("/slow", "Order total", 200, False, none + "; the answer broke off: timed out"),
                ("/slow", "begin", 200, True, ""), ("/drip", "tick", 200, True, ""), ("/drip", "", 200, True, ""),
                ("/drip", "tock", 200, False, none + "; the answer broke off: timed out")):
            with self.subTest(path=path, pattern=pattern):
                began = time.monotonic()
                res = HttpCheck().run({"url": f"http://127.0.0.1:{server.server_port}{path}", "expect_status": status,
                                       "expect_body": pattern,
                                       "timeout": 3 if path in ("/slow", "/drip") else 30}, {"environment_profile": {"id": "x"}})
                self.assertEqual(res["passed"], passed, res["detail"])
                self.assertTrue(res["detail"].startswith(f"status={res['detail'][7:10]}{detail}"), res["detail"])
                self.assertEqual(";" in res["detail"], bool(detail), res["detail"])
                self.assertLess(time.monotonic() - began, 20)


class NotMade(unittest.TestCase):
    def attempt(self, folder, answers, ended):
        attempt = runner.Run.__new__(runner.Run)
        attempt.log = lambda text: None
        attempt.run_dir, attempt.state, attempt.run_id = Path(folder), {"stages": {}}, "a-r1"
        attempt.environment_profile = {"backend": "container"}
        attempt.cell = {"id": "a", "environment": "box"}
        attempt.runner = mock.Mock(ended=lambda ctx: ended, host_env=lambda *_: {})
        attempt.ctx = lambda: {"workspace": folder}
        attempt.save = attempt._ours_back = lambda: None
        attempt.spec = {"path": f"{folder}/trial.toml", "trial": {"output_dir": f"{folder}/out", "workspace_root": f"{folder}/ws"}, "task": {}, "cells": [], "environments": {"box": {"backend": "container"}}, "setup": [], "preflight": [], "verify": [{"name": str(i), "type": "shell", "run": "x", "location": "environment", "timeout": 5}
                                   for i in range(len(answers))]}
        answers = iter(answers)

        def answer(self, check, ctx):
            res = next(answers)
            if isinstance(res, Exception):
                raise res
            return {"exit_code": res, "timed_out": False, "passed": res == 0, "detail": f"exit={res}"}

        with mock.patch.object(ShellCheck, "run", answer):
            attempt._run_checks()
        return json.loads((Path(folder) / "verify.json").read_text())

    def test_a_check_cut_by_the_end_of_its_container(self):
        gone, lost = "the container had ended (lifetime_seconds = 9)", environments.EnvironmentError("Environment lifetime expired")
        for answers, ended, outcome, not_made in (
                ((137,), gone, "not_run", ["0"]), ((0, lost), gone, "not_run", ["1"]), ((0, 0), gone, "succeeded", []),
                ((1,), "", "failed", []), ((0, 137), "", "partial", [])):
            with self.subTest(answers=answers), tempfile.TemporaryDirectory() as folder:
                verify = self.attempt(folder, answers, ended)
                self.assertEqual((verify["outcome"], verify["checks_not_made"]), (outcome, not_made))
                for name in not_made:
                    self.assertTrue(verify["checks"][int(name)]["detail"].startswith("could not check: "))

    def test_a_lifetime_that_leaves_no_room_is_named(self):
        cell = {"id": "a", "environment": "box"}
        for worker, life, want in ((3600, 3600, 1), (3600, 4499, 1), (3600, 4500, 0), (86400, 86400, 0)):
            conf = {"trial": {"timeout_seconds": worker, "narrate_timeout_seconds": 900}, "cells": [cell],
                    "environments": {"box": {"id": "box", "backend": "container", "limits": {"lifetime_seconds": life}}}}
            self.assertEqual(len(spec.lifetime_warnings(conf, [(cell, 1), (cell, 2)])), want)


if __name__ == "__main__":
    unittest.main()
