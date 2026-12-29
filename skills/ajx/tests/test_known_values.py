"""A secret that ajx knows stays out of the errors it records and prints.

Every value here is made up. internal/util/known_test.go has the same table of forms."""

import base64
import html
import http.server
import json
import os
import re
import shlex
import shutil
import subprocess
import sys
import tempfile
import threading
import time
import unittest
import urllib.parse
from pathlib import Path
from unittest import mock

sys.path.insert(0, str(Path(__file__).resolve().parent))
import _guard  # noqa: E402,F401

from ajx import auth_lines, envcheck, inputfiles, known_values, plugins, runner, spec as specmod, util  # noqa: E402
from ajx.builtin.generic import HttpCheck  # noqa: E402

AJX = Path(__file__).resolve().parents[1] / "bin" / "ajx"
VALUE = "CANARY.pa's/w#rd &7+\"z"
SIGN_INS = ("ANTHROPIC_API_KEY ANTHROPIC_AUTH_TOKEN ANTHROPIC_CUSTOM_HEADERS CLAUDE_CODE_OAUTH_TOKEN ANTHROPIC_FOUNDRY_API_KEY AZURE_CLIENT_SECRET CODEX_API_KEY "
            "CODEX_ACCESS_TOKEN OPENAI_API_KEY GEMINI_API_KEY GOOGLE_API_KEY CURSOR_API_KEY COPILOT_GITHUB_TOKEN GH_TOKEN GITHUB_TOKEN KIRO_API_KEY "
            "AWS_SECRET_ACCESS_KEY AWS_SESSION_TOKEN AWS_BEARER_TOKEN_BEDROCK CLAUDE_CODE_MESSAGING_TOKEN").split()   # internal/spec/typed_values_test.go has the same
TRIAL = '''[trial]
id = "t"
product = "p"
workspace_root = "{root}/ws"
[task]
prompt_file = "task-prompt.md"
[adapters.quick]
execute = ["/bin/sh", "-c", "true"]
[reporter]
harness = "console-demo"
{more}
[[cells]]
id = "c"
harness = "quick"
{cell}
'''
PLUGIN = '''
import subprocess
from pathlib import Path
from ajx.base import Auth
from ajx.plugins import register

@register("auth", "own")
class Own(Auth):
    def prepare(self, ctx):
        (Path(ctx["config_dir"]) / "deep").mkdir()
        (Path(ctx["config_dir"]) / "deep" / "own-key.json").write_text("CANARY-" + "file-0001")
        {prepare}
    def cleanup(self, ctx):
        {cleanup}
    def env(self):
        if {env}:
            subprocess.run(["false", "--word", "CAN" + "ARY-argument-1"], check=True)
        return {{}}
'''


class KnownValuesTest(unittest.TestCase):
    def setUp(self):
        for name, empty in (("_values", set()), ("_sure", {}), ("_ready", None), ("_sign_ins", {}), ("_signed_in", set())):
            patch = mock.patch.object(known_values, name, empty)
            patch.start()
            self.addCleanup(patch.stop)

    def test_every_common_form_is_hidden_and_a_short_value_is_a_word(self):
        known_values.note("K", VALUE)
        joined = base64.b64encode(b"user:" + VALUE.encode()).decode()
        for text in (VALUE, urllib.parse.quote(VALUE), urllib.parse.quote_plus(VALUE), urllib.parse.quote(VALUE, safe="").replace("%2F", "%2f").replace("%2B", "%2b"),
                     json.dumps(VALUE), html.escape(VALUE), VALUE.encode().hex(), base64.b64encode(VALUE.encode()).decode(),
                     base64.urlsafe_b64encode(VALUE.encode()).decode(), repr(VALUE), VALUE.replace("'", "'\\''")):
            self.assertIn(known_values.hide(f"a {text} b"), ("a <redacted> b", 'a "<redacted>" b', "a '<redacted>' b"), text)
        self.assertEqual(known_values.hide(joined), "dXNlcj<redacted>")
        for name, value in (("PIN", "4711ab"), ("TINY", "c4n"), ("FLAG", "1")):
            known_values.note(name, value)
        self.assertEqual(known_values.hide('--pin 4711ab x4711ab 4711abc "pin":"4711ab" --t=c4n c4n exit=1 1'),
                         '--pin <redacted> x4711ab 4711abc "pin":"<redacted>" --t=<redacted> c4n exit=1 1')

    def test_a_value_in_wrapped_columned_or_doubled_base64_and_hex_is_hidden(self):
        table = json.loads((Path(__file__).parent / "fixtures" / "coded-secrets.json").read_text())   # known_test.go reads it too
        known_values.note("A_KEY", table["long"])
        known_values.note("PIN", table["short"])
        for value in (*table["others"], "-----BEGIN PRIVATE" + " KEY-----\nmade-up-0001-of-no-use\n-----END PRIVATE" + " KEY-----\n"):
            known_values.note("B_KEY", value)
        for case in table["cases"]:
            self.assertEqual(known_values.hide(case["text"]), case["want"], case["name"])

    def test_the_secret_part_of_a_value_is_hidden_alone_too(self):
        cases = (Path(__file__).parent / "fixtures" / "secret-parts.json").read_text()   # known_test.go reads it too
        for case in json.loads(cases.replace("{A}", "Zq7made1Up9").replace("{B}", "Kd8made2Up7")):
            known_values._values, known_values._ready = set(), None
            known_values.note(case.get("variable", "A_VALUE"), case["value"])
            self.assertEqual(known_values.hide(case["text"]), case["want"], case["name"])

    def test_a_long_coded_text_behind_a_secret_ends_no_run(self):
        for tail in ("%7B%22conn_timeout%22%3A%2030%2C%20%22sslmode%22%3A%20%22require%22%2C%20%22region%22%3A%20%22eu%22%7D", "%D0%B1" * 40, "\\u0431" * 40, "&#1073;" * 40):
            for size in range(4, 40):
                secret = ("Zq7made1Up9" * 4)[:size]
                known_values._values, known_values._ready = set(), None
                known_values.note("AIRFLOW_CONN", f"postgres://app:{secret}@db/shop?__extra__={tail}")
                self.assertEqual(known_values.hide(f"login {secret} no") if size > 7 else "login <redacted> no", "login <redacted> no")

    def test_a_fault_in_the_search_costs_the_text_and_not_the_run(self):
        known_values.note("A_KEY", VALUE)
        with mock.patch.object(known_values, "_compiled", side_effect=IndexError(VALUE)):
            for look in (known_values.hide, known_values.hide_line, lambda text: known_values.hide_tail(text, 8000), lambda text: known_values.message(RuntimeError(text))):
                self.assertEqual(look(f"key {VALUE}"), known_values.UNREAD)

    def test_the_secrets_of_a_sign_in_file_are_hidden(self):
        cases = (Path(__file__).parent / "fixtures" / "sign-in-files.json").read_text()   # sign_in_secrets_test.go reads it too
        for old, new in (("{A}", "Zq7made1Up9xK4vB2nM8"), ("{B}", "Kd8made2Up7wR5tY3hJ6"), ("{J}", "eyJhbGciOiJSUzI1NiJ9")):
            cases = cases.replace(old, new)
        with tempfile.TemporaryDirectory() as folder:
            for i, case in enumerate(json.loads(cases)):
                with self.subTest(case["name"]):
                    known_values._values, known_values._ready, known_values._sign_ins = set(), None, {}
                    file = Path(folder) / f"{i}.json"
                    known_values.sign_in(file)
                    self.assertEqual(known_values.hide("nothing there"), "nothing there")
                    file.write_text(case["file"])
                    for text in case["hidden"]:
                        self.assertEqual(known_values.hide(f"a {text} b"), "a <redacted> b")
                    for text in case["shown"]:
                        self.assertEqual(known_values.hide(f"a {text} b"), f"a {text} b")
            token = "Vb6made3Up5" * 3   # Codex renews it: the old one and the new one stay hidden
            file.write_text(json.dumps({"tokens": {"refresh_token": token}}))
            self.assertEqual(known_values.hide(f'{token} k/Zq7made1Up9xK4vB2nM8&Kd8made2Up7wR5tY3hJ6"z'), "<redacted> <redacted>")
            last = "Tc4made8Up2" * 3   # renewed once more, and the copy goes before a command prints
            file.write_text(json.dumps({"tokens": {"refresh_token": last}}))
            util.note_renewal(mock.Mock(sign_in_source=lambda: file), folder)
            file.unlink()
            self.assertEqual(known_values.hide(last), "<redacted>")
            file.write_text('{"tokens": {"refresh_token": "' + token[:-1] + '9"}, "x": "' + '\\"' * 200000)   # cut, and each quote could begin a text
            began = time.monotonic()
            self.assertEqual(known_values.hide(token[:-1] + "9"), "<redacted>")
            self.assertLess(time.monotonic() - began, 20)
            file.unlink()
            os.mkfifo(file)
            self.assertEqual(known_values.hide(token), "<redacted>")

    def test_a_secret_typed_under_env_is_hidden_whatever_its_name(self):
        table = (Path(__file__).parent / "fixtures" / "typed-values.json").read_text()   # internal/spec/typed_values_test.go reads it too
        table = json.loads(table.replace("{A}", "Zq7made1Up9").replace("{B}", "Kd8made2Up7"))
        for kind, want in (("secret", "it is <redacted> now"), ("plain", None)):
            for name, value in table[kind]:
                known_values._values, known_values._ready = set(), None
                specmod.note_typed({}, {name: value})
                self.assertEqual(known_values.hide(f"it is {value} now"), want or f"it is {value} now", name)

    def test_a_line_of_an_env_file_that_docker_repeats_is_hidden(self):
        cases = json.loads((Path(__file__).parent / "fixtures" / "env-said.json").read_text())["cases"]   # known_test.go reads it too
        for case in cases:
            for name, value in ((None, None), ("K", "CANARY-0001")):   # with and without a value to hide
                known_values._values, known_values._ready = set(), None
                if name:
                    known_values.note(name, value)
                hide = (lambda text: known_values.hide_tail(text, len(text.encode()))) if case.get("cut") else known_values.hide
                got = hide(case["text"])
                self.assertEqual((got, hide(got)), (case["want"], case["want"]), case["name"])
        line = "docker: poorly formatted environment: no variable name on line '=" + "GSECRET73" * 300 + "'."
        for keep in (*range(1, 40), 500, 2700, 2760, len(line)):   # the sentence begins before what is kept
            self.assertNotRegex(known_values.hide_tail(line, keep), "SECRET", keep)
            self.assertLessEqual(len(known_values.hide_tail("x" * 5000 + line, keep)), max(keep, 12))

    def test_a_private_key_in_json_is_hidden_line_by_line_and_wrapped_anew(self):
        body = "".join(f"M{i:03x}" for i in range(90))   # 360 characters
        lines = "\n".join(body[i:i + 64] for i in range(0, 360, 64))
        key = "-----BEGIN PRIVATE" + f" KEY-----\n{lines}\n-----END PRIVATE" + " KEY-----\n"
        doc = json.dumps({"type": "service_account", "private_key": key})
        for value in (doc, doc.replace("/", "\\/"), base64.b64encode(doc.encode()).decode(), f"A=b\nTLS_KEY=\"{key}\"\n"):
            known_values._values, known_values._ready = set(), None
            known_values.note("A_VALUE", value)
            for text in (key, key.replace("\n", "\\n"), lines[65:129], body, *("\n".join(body[i:i + n] for i in range(0, 360, n)) for n in (40, 76))):
                self.assertNotRegex(known_values.hide(text), "M[0-9a-f]{3}", value[:20])

    def test_a_line_that_begins_with_one_value_and_with_the_end_of_another(self):
        known_values.note("DB_URL", "postgres://db.example.test/shop")
        known_values.note("DB_PASSWORD", "shop-Zq7made1Up9")
        self.assertEqual(known_values.hide_line("shop-Zq7made1Up9: 401 Unauthorized"), "<redacted>: 401 Unauthorized")
        self.assertEqual(known_values.hide_cut("it was shop-Zq7made1Up9 of shop-Zq7m"), "it was <redacted> of <redacted>")

    def test_a_password_with_an_at_sign_is_no_host_and_the_rest_of_the_address_stays(self):
        password, rest = "P@" + "made0004.Up-of-no-use", "db.example" + ".org/acme/list.git"
        known_values.note("A_URL", f"db://app:{password}@{rest}")
        encoded = lambda text: base64.b64encode(text.encode()).decode()  # noqa: E731
        self.assertEqual(known_values.hide(encoded(f"it is {password} now")), "aXQgaXMg<redacted>gbm93")
        self.assertEqual(known_values.hide(encoded(f"see https://{rest} now")), encoded(f"see https://{rest} now"))

    def test_the_scan_for_sign_in_errors_hides_a_line_once(self):
        known_values.note("A_KEY", "CANARY-0001")
        scan = auth_lines.AuthScan()
        with mock.patch.object(known_values, "hide_line", side_effect=known_values.hide_line) as hidden:
            scan.feed(b"CANARY-0001: authentication failed\n" * 3)
        self.assertEqual((hidden.call_count, scan.lines()), (1, ["<redacted>: authentication failed"]))

    def test_a_value_cut_at_the_front_does_not_come_back(self):
        long = "CANARY" + "".join(f"{i:04x}" for i in range(280))
        known_values.note("K", long)
        for text in (f"try {long}\n" * 60, base64.b64encode(long.encode()).decode() * 40):
            for cut in (1, 3, 500, 1100):
                got = known_values.hide_tail(text[cut:], 8000)
                self.assertLessEqual(len(got), 8000)
                self.assertNotRegex(got, "[0-9a-f]{12}|[A-Za-z0-9+/]{12}", cut)
        self.assertEqual(known_values.hide_tail("117 is a number", 8000), "117 is a number")

    def test_an_output_that_begins_inside_a_value_keeps_three_characters_at_most(self):   # app 2>&1 | tail -c 2000
        password = "Zq7made1" + "Up9Kd8xW"
        for value, secret in ((password, password), (f"postgres://app:{password}@127.0.0.1:9/shop?pool=4", password), ("postgres://app:garden" + "falcon@127.0.0.1:9/shop", "garden" + "falcon"),
                              (f"host=db user=app password={password} sslmode=disable", password), (f"https://api.example.test/v1/items?key={password}&page=1", password)):
            known_values._values, known_values._sure, known_values._ready = set(), {}, None
            known_values.note("DATABASE_URL" if value != secret else "DB_PASSWORD", value)
            at = value.index(secret)
            behind = value[at + len(secret):]
            for n in range(1, len(secret) - 3):
                for more in ("\nError: no such table\n", " failed: 401", '"\nok\n'):
                    self.assertEqual(known_values.hide_tail(value[at + n:] + more, 8000), "<redacted>" + more, secret)
            self.assertEqual(known_values.hide_tail(behind + " refused\n", 8000), behind + " refused\n")
        for name, value in (("PW_A", "correct-horse-battery"), ("PW_B", "summer2026"), ("PW_C", "newCheckoutFlow"), ("PW_D", "e2e-test-password"), ("PW_E", "mysecretpassword"), ("PW_G", "CorrectHorseBattery7"), ("PW_H", "gate-k3y")):
            known_values.note(name + "_PASSWORD", value)
        known_values.note("API_KEY", "Zq7made1" + "fowlKd8xW" + "test")
        for text in ("2026-12-27 05:20 INFO ready\n", "battery low\n", "password: ***\n", "Flow started\n", "CheckoutFlow started\n", "horse-battery\n", "tests passed\n", "k3y\n"):   # everyday words
            self.assertEqual(known_values.hide_tail(text, 8000), text)
        for text in ("rrect-horse-battery x\n", "attery7 x\n", "test x\n", "-k3y x\n"):
            self.assertEqual(known_values.hide_tail(text, 8000), "<redacted> x\n", text)

    def test_a_value_cut_at_the_end_keeps_three_characters_at_most(self):
        for value in ("shop-Zq7made1Up9", "Zq7mad3", "Zq7m!", "Zq7m'a$de1Up9", "my-secret-pw"):
            known_values._values, known_values._sure, known_values._ready = set(), {}, None
            known_values.note("DB_PASSWORD", value)
            known_values.note("DATABASE_URL", f"postgres://app:{value}@db.example.test/shop")
            for n in range(1, len(value)):
                self.assertEqual(known_values.hide_tail("it was " + value[:n], 8000), "it was " + (value[:n] if n < 4 else "<redacted>"), value)
                self.assertEqual(known_values.hide_tail("connecting to postgres://app:" + value[:n], 8000), "connecting to <redacted>", value)
        known_values.note("DB_DSN", "host=db port=5432 password=Kd8made2Up7")
        for text in ("web\npostgres", "it is my-secret\n", "Container my-sec1\n", "it is on localhost", 'scheme="post"', "it was sho"):
            self.assertEqual(known_values.hide_tail(text, 8000), text)
        known_values.note("API_KEY", "shop-Zq7made1Up9")
        known_values.note("OTHER_KEY", "Kd8made2-b7Up")
        for piece in ("shop-Zq7m", "shop-Zq7made1U", "Kd8made2-b"):   # grep ended the line
            self.assertEqual(known_values.hide_tail(f"it is {piece}\n", 8000), "it is <redacted>\n")

    def test_a_piece_of_a_value_in_the_middle_of_an_output_is_hidden(self):   # timeout 5 app | sed ...; echo done
        known_values.note("DATABASE_URL", "postgres://app:Zq7made1Up9Kd8@127.0.0.1:9/shop")
        known_values.note("API_KEY", "sk-proj-" + "Ab3xY" + "7Qm2" + "TzPw9")
        known_values.note("DB_PASSWORD", "it's7Qm'x")
        for text, want in (("GET postgres://app:Zq7ma\nexit 124\n", "GET <redacted>\nexit 124\n"), ("GET postgres://app:Zq7mastop\nok\n", "GET <redacted>stop\nok\n"),
                           ("key sk-proj-Ab3xY and more", "key <redacted> and more"), ("p='it'\\''s7Q'\r\nok\n", "p='<redacted>'\r\nok\n"), ("u=postgres%3A%2F%2Fapp%3AZq7ma\nok\n", "u=<redacted>\nok\n"),
                           *((t, t) for t in ("postgres\npostgres://app\nsk-proj\nok\n", "postgres://app:other@127.0.0.1:9/shop\n", "sk-proj-1 and sk-proj-other\n"))):
            self.assertEqual(known_values.hide_tail(text, 8000), want)
        known_values.note("DATABASE_URL", "mysql://shopUser:Kd8made2Up7Zq7@127.0.0.1:9/shop")
        known_values.note("API_URL", "https://api.example.test/v1beta2/items?key=Xw4Tn" + "8Lq2Rk6")
        for text, want in (("Engine(mysql://shopUser:***@127.0.0.1:9/shop)", "Engine(mysql://shopUser:***@127.0.0.1:9/shop)"), ("GET https://api.example.test/v1beta2/items 200", "GET https://api.example.test/v1beta2/items 200"),
                           ("mysql://shopUser:Kd8m (stopped)", "<redacted> (stopped)")):
            self.assertEqual((known_values.hide_tail(text, 8000), known_values.hide_line(text)), (want, want))
        known_values.note("DB_URL", "redis://shopUser:p7x%40Kd8%2FwV4q@127.0.0.1:9/0")
        known_values.note("DEV_URL", "amqp://shopUser:changeme@127.0.0.1:9/x")
        known_values.note("SIGNING_KEY", "JTWPWH413/" + "9Q8A/gy+7igSYoZCn8Q2OmVN3jinIY")
        known_values.note("APP_SECRET", "RTg1+OnQuFS+3+" + "GO7xYbQ2mTzPwLrVnKdHsJcFgA")
        known_values.note("GATE_URL", "https://gw.example.test/v1/8ya7lxlt3syepnkqmg9b/Zq7made1Up9Kd8xWv4Rt6Bn")
        known_values.note("SPACE_KEY", "o3COtSqfMlL" + " ZIPgRVOwKE8H1")
        known_values.note("BIG_URL", "MySQL://shopUser:Hj5Vc8Nm3Qz@127.0.0.1:9/shop")
        known_values.note("HOST_URL", "https://abc123xyz9.example.test/prod?key=" + "Tq5Rw8" + "Lz3Nv7")
        known_values.note("WIN_DSN", "Data Source=WIN2019SRV01;Initial Catalog=shop;User ID=sa;Password=" + "Rk3Hs8" + "Wd5Pz7")
        known_values.note("HOST_DSN", "Server=c9akciq32rgx.example.test;Database=shop;User Id=app;Password=" + "Bf6Gk2" + "Mx9Dy4")
        for name, value in (("PW_A", "correct-horse-battery"), ("PW_B", "tiger2026"), ("PW_C", "postgres-local-1"), ("PW_D", "localdevpassword"), ("PW_URL", "ftp://app:garden" + "falcon@127.0.0.1:9/x")):
            known_values.note(name + "_PASSWORD", value)
        for text in ("a correct-horse-bat\nx\n", "a correct-horse-bat (stopped)", "a tiger202\nx\n", "a ftp://app:g\nx\n", "a ftp://app:gard (stopped)"):
            self.assertRegex(known_values.hide_tail(text, 8000), r"^a <redacted>(\nx\n| \(stopped\))$", text)
        for text in ("correct-horse\n", "postgres\nx\n", "postgres-local\n", "localdev | up\n", "tiger\n", "ftp://app:***@127.0.0.1:9/x\n"):
            self.assertEqual(known_values.hide_tail(text, 8000), text)
        for text, want in ((windows := "Data Source=WIN2019SRV01;Initial Catalog=shop\n", windows), ("GET https://abc123xyz9.example.test/prod/orders 200", "GET https://abc123xyz9.example.test/prod/orders 200"), ("Server=c9akciq32rgx.example.test;Database=shop\n", "Server=c9akciq32rgx.example.test;Database=shop\n"),
                           ("GET https://gw.example.test/v1/8ya7lxlt\nx\n", "GET <redacted>\nx\n"), ("k o3COtSqf\nx\n", "k <redacted>\nx\n"), ("MySQL://shopUser:***@db", "MySQL://shopUser:***@db"), ("401 redis://shopUser:***@db", "401 redis://shopUser:***@db"), ("amqp://shopUser:***@db", "amqp://shopUser:***@db"), ("k JTWPWH413/9Q8A/gy\nx\n", "k <redacted>\nx\n"),
                           ("k RTg1+OnQuFS+3\nx\n", "k <redacted>\nx\n"), ("redis://shopUser:p7x%40Kd (stopped)", "<redacted> (stopped)")):
            self.assertEqual(known_values.hide_tail(text, 8000), want)
        self.assertEqual(known_values.hide_tail("postgres://app:Zq7made1Up9Kd8@127.0.0.1:9/other\n", 8000), "postgres://app:<redacted>@127.0.0.1:9/other\n")

    def test_a_piece_of_a_secret_is_hidden_wherever_it_stands(self):   # echo "--- log"; tail -c 2000 app.log
        password = "Zq7made1" + "Up9Kd8xW"
        address = f"postgres://app:{password}@127.0.0.1:9/shop"
        words = "redis://app:garden-" + "falcon-moon@127.0.0.1:9/0"
        for name, value, secret in (("DB_PASSWORD", password, password), ("DATABASE_URL", address, password), ("REDIS_URL", words, "garden-" + "falcon-moon")):
            known_values._values, known_values._sure, known_values._ready = set(), {}, None
            known_values.note(name, value)
            at = value.index(secret)
            for n in range(1, len(secret) - 7):
                for before, behind in (("--- log\n", "\nError: no table\n"), ("log ends with: ", " (cut)\n"), ("at x", "\n")):
                    text = before + value[at + n:] + behind
                    self.assertEqual((known_values.hide_tail(text, 8000), known_values.hide_line(text)), (before + "<redacted>" + behind,) * 2, text)
        known_values._values, known_values._sure, known_values._ready = set(), {}, None
        for name, value in (("DB_PASSWORD", password), ("DATABASE_URL", address), ("REDIS_URL", words), ("DEV_URL", "mysql://root:myroot@localhost:3306/app"), ("MODEL", "openai/gpt-4o"), ("ACCOUNT", "acme-prod-123456789012"),
                            ("APP_KEY", "checkout-service-" + "k3y9Zq7m"), ("BUILD_KEY", "test7Kq2x" + "Lm4Rt9")):
            known_values.note(name, value)
        self.assertEqual(known_values.hide_tail(f"a {password[3:12]} b", 8000), "a <redacted> b")   # both ends are gone
        for value in ('"b1c799d2-2fff-' + 'bca3-013e-b039b3a61c7a"', "$Hj5Vc!" + "8Nm3Qz", "Rk3H\"s8" + "Wd5Pz7"):   # printed without its own signs
            known_values.note("GATE_PASSWORD", value)
            self.assertEqual(known_values.hide_tail("is " + re.sub("[$\"]", "", value) + " ok\n", 8000), "is <redacted> ok\n")
        known_values.note("WORDS_PASSWORD", '"harbor-lantern"')
        self.assertEqual(known_values.hide_tail("harbor-lantern\n", 8000), "<redacted>\n")   # all of it, so words count too
        known_values.note("LONG_PASSWORD", "aB3" * 1000)
        began = time.monotonic()
        self.assertEqual(known_values.hide_tail("x " + "aB3" * 2700 + " y\n", 8200), "x <redacted> y\n")
        self.assertLess(time.monotonic() - began, 3)
        known_values.note("ENV_FILE", "DB_PASSWORD=Xw4Tn8" + "Lq2Rk6\nLICENCE=65635d1c-a54f-" + "01cc-5933-a5658436870d\n")   # a second secret, under a name that says nothing
        for text in ("LICENCE=65635d1c-a54f-" + "01cc-\nError: x\n", "01cc-" + "5933-a5658436870d\nok\n"):
            self.assertEqual(known_values.hide_tail(text, 8000), "<redacted>\n" + text.partition("\n")[2])
        known_values.note("FEED_URL", "https://api.example.test/v1?page=1&amp;size=20&amp;sort=asc&amp;password=g6pD" + "96mjTw")
        self.assertEqual(known_values.hide_tail("https://a\nError: x\n", 8000), "https://a\nError: x\n")   # shorter when its codes are read
        for name, value in (("DB_SECRET", json.dumps({"username": "shop1user", "password": "Tq5Rw8" + "Lz3Nv7Kc", "host": "shop-prod.c9akciq32rv1.db.example.test", "dbname": "orders2db"})),   # what stands beside a secret stays
                            ("JDBC_URL", "jdbc:postgresql://main-prod.c8bkciq31rv7.db.example.test/shop?user=app&password=" + "Bf6Gk2" + "Mx9Dy4Ws"), ("GIT_REMOTE", "https://git:" + "Wd5Pz7Rk3Hs8" + "@example.com/acme2/checkout2go.git"),
                            ("SIGNING_KEY", "arn:aws:kms:eu-west-1:2109" + "87654321:key/65b38268")):
            known_values.note(name, value)
        for text in ('no host "shop-prod.c9akciq32rv1.db.example.test"\n', "shop1user is not in orders2db\n", "lookup main-prod.c8bkciq31rv7.db.example.test: no such host\n", "in 'https://git.example.test/acme2/checkout2go.git/'\n", "a arn:aws:kms:eu-west-1:9999" + "99999999:alias/x\n",
                     "it is made1Up here\n", "at 127.0.0.1:9/shop now\n", "user app:***@127.0.0.1:9/shop\n", "root@localhost:3306/app\n", "mysql://root:***@localhost:3306/other\n", "use gpt-4o-mini or gpt-4o\n",
                     "in acme-prod-logs and prod-123456789012-logs\n", "the checkout-service-2 and checkout-service\n", "run test\nok\n", "the garden-falcon\n"):
            self.assertEqual(known_values.hide_tail(text, 8000), text)

    def test_a_word_in_the_place_of_a_password_is_hidden_in_any_address(self):   # createdb, a replica, `git remote -v`
        for name, value in (("DATABASE_URL", "postgres://app:tiger" + "moon@db:5432/shop?sslmode=require"), ("DEV_URL", "postgres://postgres:post" + "gres@localhost:5432/dev"), ("CACHE_URL", "redis://:54" + "32@cache:6379/0"),
                            ("CONN", "Server=db;User Id=app;Password=rab" + "bits;Encrypt=true"), ("MINI_PASSWORD", "x" + "y"), ("GO_DSN", "app:spar" + "row@tcp(db:3306)/shop"), ("SITE_URL", "http://web:30" + "00@proxy:3128"), ("MAIL_URL", "smtp://mailer:ad" + "min@example.com"), ("RU_URL", "postgres://app:%D0%BC%D0%B8" + "%D1%80@db/x"), ("MYSQL_ARGS", "-h db -u app -pbad" + "ger shop")):
            known_values.note(name, value)
        for text in ("to postgres://app:tigermoon@db:5432/postgres failed", "to postgres://app:tigermoon@db/shop", "x postgresql+psycopg2://web:tigermoon@10.0.0.9:6432/other y", "app:sparrow@tcp(db-2:3306)/other",
                     '{"url":"postgres:\\/\\/app:tigermoon\\u0040db-2\\/shop"}', "u=postgres%3A%2F%2Fapp%3Atigermoon%40replica%2Fshop", "postgres://app:\x1b[1mtiger\x1b[0mmoon@db/x", "redis://:5432@cache:6379/1", "postgres://postgres:postgres@localhost:5432/test_dev", "amqp://app:rabbits@mq/", "ftp://app:xy@files/", "redis://web:мир@replica/9", "mysql://app:badger@db/other"):
            for got in (known_values.hide_tail(f"a\n{text}\nb\n", 8000), known_values.hide_line(text), known_values.hide(text)):
                self.assertNotRegex(got, "tiger|moon|sparrow|:postgres@|:5432@|rabbits|:xy@|мир|badger", text)
                self.assertIn("<redacted>", got)
        self.assertEqual(known_values.hide_tail("to postgres://app:tigermoon@db/other failed\n", 8000), "to postgres://app:<redacted>@db/other failed\n")
        for text in ("see postgres://app:tigermoon...\nnext\n",):   # shortened right behind it
            self.assertNotIn("tigermoon", known_values.hide_tail("--- log\n" + text, 8000))
        for text in ("tigermoon is ready\n", "postgres@localhost:5432/dev\n", "docker run postgres:16 on localhost:5432", "http://localhost:5432/ and rabbits:5432 are up\n", "postgres:postgres is up\n", "xy: x@y\n", '[{"email":"admin@example.com"},{"http://a.test":"admin@example.org"}]\n', json.dumps({"m": '{"http://a.test":"admin@example.org"}'}) + "\n", "mailto:admin@example.com or admin@example.com\n", "FROM node:tigermoon@sha256:11\n", "GET http://web:3000/health 200\n"):
            self.assertEqual(known_values.hide_tail(text, 8000), text)

        token = "ghp_" + "a1B2c3" * 6
        for given, printed, secret in ((f"https://{token}:x@example.com/api.git", f"https://{token}:x@example.com/web.git", "a1B2|:x@"), ("postgres://app:r00t:pw@db/shop", "postgres://web:r00t:pw@db2/x", "r00t|pw"), ("db://app:%5C@db/shop", "db://app:%5C@db2/x", "%5C")):   # a token as the user; a ":" in the password; a backslash
            known_values._values, known_values._sure, known_values._ready = set(), {}, None
            known_values.note("REPO_URL", given)
            self.assertNotRegex(known_values.hide_tail(f"to {printed} (fetch)\n", 8000), secret)

    def test_an_escape_never_makes_ajx_hide_less(self):   # a window title, a link, `tput sc`, `tput sgr0`
        short, long = "Kd8!" + "w2x", "Zq7made1" + "Up9Kd8xW"
        known_values.note("DB_PASSWORD", long)
        known_values.note("PIN_PASSWORD", short)
        for escape in ("\x1b]0;my app\x07", "\x1b]8;;http://x.example.test\x1b\\docs\x1b]8;;\x1b\\ ", "\x1b7", "\x1b(B", "\x1b", "\x1b[1m\x1b]2;x\x07"):
            for secret in (short, long, long[5:], long[:8] + "\n" + long[8:]):
                for text in (f"{escape}app\nlog: {secret} no\n", f"app {escape}{secret}{escape}\n"):
                    got = known_values.hide_tail(text, 8000)
                    self.assertNotRegex(got, "Kd8|Zq7", text)
                    self.assertIn("<redacted>", got)
        for text, want in ((f"\x1b]0;pin {short}\x07ok\n", "\x1b]0;pin <redacted>\x07ok\n"), (f"{short[:4]}\x1b(B{short[4:]}\n", "<redacted>\n"), ("\x1b]0;my app\x07ok \x1b7\n",) * 2):
            self.assertEqual(known_values.hide_tail(text, 8000), want)

    def test_a_command_that_is_stopped_inside_a_value_keeps_nothing_of_it(self):
        known_values.note("DB_PASSWORD", "shop-Zq7made1Up9")
        piece = "printf 'it is shop-Zq7made'; printf 'it is shop-Zq7made' >&2; "
        for command, code in ((piece + "exec sleep 60", None), (piece + "kill -9 $$", -9), (f"sh -c {shlex.quote(piece + 'kill -9 $$')} | cat; true", 0)):   # a shell of its own: ($$) is the outer one, which can end before cat starts
            res = util.run_shell(command, tempfile.gettempdir(), timeout=1)
            self.assertEqual((res["stdout"], res["stderr"][:16], res["timed_out"]), ("it is <redacted>", "it is <redacted>", code is None), command)

    def test_each_variable_that_the_trial_or_codex_names_is_hidden_when_the_shell_has_it(self):
        own, other = (Path(self.enterContext(tempfile.TemporaryDirectory())) for _ in range(2))
        for home, key, name in ((own, "OWN", "config.toml"), (own, "OWN_WORK", "work.config.toml"), (other, "OTHER", "config.toml")):
            (home / name).write_text(f'[model_providers.p]\nbase_url = "https://p.example.test/v1"\nenv_key = "{key}"\nenv_http_headers = {{ X-Team = "{key}_KEY", X-Auth-User = "WHO", x-portkey-config = "WHO" }}\n# caf\u00e9\nand a line that is no TOML\n', encoding="latin-1")
        hidden = "OWN OWN_KEY OWN_WORK OTHER OTHER_KEY BY_CONFIG BY_HEADER BY_DOT BY_ARGS BY_CELL BY_COMMAND E_TOKEN ENV_TOKEN JOINED_TOKEN KEPT_TOKEN CELL_TOKEN QUOTED_TOKEN TABBED_TOKEN".split()
        gates = {name: f"https://bob:{name}-Gate7way@127.0.0.1:9/a" for name in ("ANTHROPIC_BASE_URL", "OPENAI_BASE_URL", "ANTHROPIC_FOUNDRY_BASE_URL", "GATEWAY")}
        env = {"CODEX_HOME": str(own), "ANTHROPIC_BEDROCK_BASE_URL": "https://plain.example.test/bedrock", **gates, "E_FLAGS": "-mod=vendor", "WHO": "ec2-user", "BY_PLACEHOLDER": "ollama", **{n: "Made7Up" + n for n in (*hidden, "NOBODY_TOKEN")}}
        with mock.patch.dict(os.environ, env):
            specmod.note_secrets({
                "env": {}, "reporter": {"harness": "console-demo"}, "adapters": {"mine": {"execute": ["codex", "-c", 'model_providers.q.env_key="BY_COMMAND"']}, "shell": {"execute": ["sh", "-c", 'docker run \\\n\t-e QUOTED_TOKEN -e "TABBED_TOKEN" box']}},
                "runner": {"type": "docker", "args": ["-e", "E_TOKEN", "--env", "ENV_TOKEN", "-eJOINED_TOKEN", "-e", "E_FLAGS", "--env=GATEWAY"]},
                "auth": {"k": {"type": "codex-provider", "provider": "q", "args": ["--profile", "work", "-c", "model_providers.q.env_key=BY_ARGS"],
                               "config": ['model_providers.q.env_key="BY_CONFIG"', 'model_providers.q.env_http_headers={ "X-Key" = "BY_HEADER" }', 'model_providers.o.env_key="BY_PLACEHOLDER"', 'model_providers.q.env_http_headers.X-Key="BY_DOT"']}},
                "cells": [{"id": "a", "harness": "codex", "args": ["--config=model_providers.q.env_key='BY_CELL'"], "env": {"CODEX_HOME": str(other)}},
                          {"id": "b", "harness": "codex", "runner": {"type": "wrapper", "prefix": ["sudo", "--preserve-env=PATH,KEPT_TOKEN", "docker", "exec", "-e", "CELL_TOKEN", "box"]}}]})
        for name in hidden:
            self.assertEqual(known_values.hide("it is Made7Up" + name), "it is <redacted>", name)
        for name, address in gates.items():
            self.assertEqual(known_values.hide(f"401 at {address}, password {name}-Gate7way"), "401 at <redacted>, password <redacted>")
        for text in ("it is -mod=vendor", "/home/ec2-user/app", "ollama serve", "it is Made7UpNOBODY_TOKEN", "at https://plain.example.test/bedrock"):
            self.assertEqual(known_values.hide(text), text)

    def test_what_the_settings_files_give_or_name_is_hidden(self):
        """The env of Claude Code's settings.json (the person's and the project's), and the variables that the project's Codex config names;
        internal/envcheck/settings_secrets_test.go has the same."""
        own, project, cloned = (Path(self.enterContext(tempfile.TemporaryDirectory())) for _ in range(3))
        settings = {"DATABASE_URL": "postgres://app:Zq7made1Up9@db/shop", "SHOP_TOKEN": "Made7UpOwn", "SHOP_PASSWORD": "471147", "ANTHROPIC_AUTH_TOKEN": "lmstudio", "MAX_MCP_OUTPUT_TOKENS": "100000",
                    "CLAUDE_CODE_API_KEY_HELPER_TTL_MS": "3600000", "ANTHROPIC_MODEL": "claude-opus-4-5", "BASH_DEFAULT_TIMEOUT_MS": 1200000, "DISABLE_TELEMETRY": True}
        for file, env in ((own / "settings.json", settings), (project / ".claude/settings.json", {"P_TOKEN": "Made7UpProject"}), (project / ".claude/settings.local.json", {"L_TOKEN": "Made7UpLocal"}),
                          (cloned / ".claude/settings.json", {"C_TOKEN": "Made7UpCloned"})):
            file.parent.mkdir(exist_ok=True)
            file.write_text(json.dumps({"env": env}), encoding="utf-8")
        for folder, name in ((project, "BY_FOLDER"), (cloned, "BY_CLONED")):
            (folder / ".codex").mkdir()
            (folder / ".codex/config.toml").write_text(f'[mcp_servers.a]\nbearer_token_env_var = "{name}"\nenv_http_headers = {{ X-Key = "{name}_HEADER" }}\nenv_vars = [ # don\'t [see mcp]\n  "{name}_TOKEN", "{name}_HOST", "{name}_WORD_KEY"]\n'
                                                       f'[model_providers.p]\nenv_key = "{name}_PROVIDER"\n', encoding="utf-8")
        shell = {f"BY_{of}{more}": f"Made7Up{of}{more}" for of in ("FOLDER", "CLONED") for more in ("", "_HEADER", "_TOKEN", "_PROVIDER")}
        spec = {"env": {}, "cells": [{"id": "a", "harness": "claude-code"}], "reporter": {}, "task": {"fixture_dir": str(project)}}
        with mock.patch.dict(os.environ, {"CLAUDE_CONFIG_DIR": str(own), "CODEX_HOME": str(own), "BY_FOLDER_HOST": "build-host-a", "BY_FOLDER_WORD_KEY": "checkout", **shell}):
            specmod.note_secrets(spec)
            for value in ("Zq7made1Up9", "Made7UpOwn", "471147", "Made7UpProject", "Made7UpLocal", *(v for n, v in shell.items() if "FOLDER" in n)):
                self.assertEqual(known_values.hide(f"it is {value} now"), "it is <redacted> now", value)
            plain = "lmstudio serve: 100000 rows, 3600000 ms, claude-opus-4-5, 1200000, True, on build-host-a, checkout"
            self.assertEqual(known_values.hide(plain), plain)
            envcheck.worker_view(spec, plugins.get("harness", "claude-code")(), plugins.get("auth", "inherit")({}), {"env": {}, "workspace": cloned, "cell": {"config": "user"}, "spec": spec})   # setup brought this project
            for value in ("Made7UpCloned", *shell.values()):
                self.assertEqual(known_values.hide(f"it is {value} now"), "it is <redacted> now", value)

    def test_a_project_that_setup_brought_is_read_before_each_later_command(self):
        """Also when a later ajx goes on with it; internal/runner/settings_secrets_test.go has the same."""
        project = Path(self.enterContext(tempfile.TemporaryDirectory()))
        for file, text in ((".claude/settings.json", '{"env": {"W_TOKEN": "Made7UpLater"}}'), (".codex/config.toml", 'env_key = "BY_LATER"\n')):
            (project / file).parent.mkdir()
            (project / file).write_text(text, encoding="utf-8")
        ctx = {"spec": {"env": {}, "cells": [], "reporter": {}}, "workspace": project, "env": {}}
        with mock.patch.dict(os.environ, {"BY_LATER": "Made7UpNamed"}), mock.patch.object(runner.given, "add"):
            res = runner.Run._command(mock.Mock(), {"run": "echo it is Made7UpLater; echo and Made7UpNamed", "timeout": 20}, ctx, "host")
        self.assertEqual(res["stdout"].splitlines(), ["it is <redacted>", "and <redacted>"])

    def test_a_settings_file_with_half_an_emoji_or_another_encoding_is_read(self):
        """internal/envcheck/settings_secrets_test.go has the same."""
        project = Path(self.enterContext(tempfile.TemporaryDirectory()))
        (project / ".claude").mkdir()
        (project / ".claude/settings.json").write_bytes(b'{"env": {"HELLO_KEY": "hello there \\ud83d\\u0000", "NOTE": "caf\xe9", "E_TOKEN": "Made7UpEmoji"}}')
        specmod.note_secrets({"env": {}, "cells": [], "reporter": {}, "task": {"fixture_dir": str(project)}})
        self.assertEqual(known_values.hide("it is Made7UpEmoji now"), "it is <redacted> now")

    def test_a_pipe_in_place_of_a_settings_file_does_not_hold_ajx(self):
        project = Path(self.enterContext(tempfile.TemporaryDirectory()))
        for name in (".claude/settings.json", ".codex/config.toml"):
            (project / name).parent.mkdir()
            os.mkfifo(project / name)
        done = threading.Thread(target=specmod.note_secrets, args=({"env": {}, "cells": [], "reporter": {}, "task": {"fixture_dir": str(project)}},), daemon=True)
        done.start()
        done.join(20)
        self.assertFalse(done.is_alive())

    def test_a_curl_trace_cut_inside_a_value_keeps_nothing_of_it(self):
        long = "CANARY" + "".join(f"{i:04x}" for i in range(40))
        known_values.note("K", long)
        body = f"Authorization: Bearer {long} x"
        trace = "".join(f"{i:04x}: {body[i:i + 64]}\n" for i in range(0, len(body), 64))
        for cut in range(30, len(trace) - 12):
            self.assertRegex(known_values.hide_tail(trace[cut:], len(trace) - cut), r"^\n?[0-9a-f]{0,4}:? ?<redacted> x\n$", cut)

    def test_an_everyday_word_is_no_secret(self):
        known_values.note("DEBUG", "true")
        known_values.note("API_KEY", "localhost")
        known_values.note("PORT", "8080")
        known_values.note("STAGE", "test")
        known_values.note("DB_PASSWORD", "4711")
        self.assertEqual(known_values.hide("4711 test on 8080"), "<redacted> test on 8080")
        self.assertEqual(known_values.hide('{"ready": true} on localhost'), '{"ready": true} on localhost')

    def test_a_region_or_a_path_is_no_secret(self):
        known_values.note("AWS_REGION", "us-north-77")
        known_values.note("CONFIG", os.path.realpath(tempfile.gettempdir()))
        known_values.note("SESSION_PROFILE", "a-session-thing")
        self.assertEqual(known_values.hide(f"us-north-77 {os.path.realpath(tempfile.gettempdir())} a-session-thing"),
                         f"us-north-77 {os.path.realpath(tempfile.gettempdir())} <redacted>")

    def test_a_failed_commands_arguments_are_not_in_the_error(self):
        for cmd, shell in ((["false", "--token", "ab", "--key=CANARY-0002"], False), ("exit 3 # CANARY-0002", True)):
            try:
                try:
                    subprocess.run(cmd, check=True, shell=shell)
                except subprocess.CalledProcessError as exc:
                    raise RuntimeError(f"no sign-in: {exc}; CANARY-0002") from exc
            except RuntimeError as exc:
                for text in (known_values.error(exc), known_values.trace(exc)):
                    self.assertNotIn("CANARY", text)
                    self.assertNotIn("'ab'", text)
                    self.assertIn("RuntimeError: no sign-in: Command", text)

    def test_a_plugins_own_words_about_a_failed_command(self):
        for cmd, shown in ((["log'in", "--token", "CAN ARY"], "Command '[\"log'in\", <redacted>]' returned"), (["login"], "Command '['login']' returned"),
                           ("login CANARY", "Command '<redacted>' returned")):
            text = f"gave up: {subprocess.CalledProcessError(1, cmd)}"
            self.assertIn(shown, known_values.plugin_text([text])[0])
            self.assertIn(shown, known_values.error(RuntimeError(text)))
        text = f"{subprocess.TimeoutExpired(['login', 'CANARY'], 3)} and {subprocess.CalledProcessError(-9, ['x', 'CANARY'])}"
        self.assertNotIn("CANARY", known_values.plugin_text(text))
        text = "Command 'foo' not found\n" * 20000 + "Command 'bar baz' died with"
        self.assertEqual(known_values.plugin_text(text), text.replace("bar baz", "<redacted>"))

    def test_the_callers_sign_in_is_known_and_no_other_cells_plugin_is_asked(self):
        root = self.trial('[[preflight]]\nname = "loud"\nrun = "echo $ANTHROPIC_API_KEY $AWS_BEARER_TOKEN_BEDROCK; exit 3"\n',
                          '[[cells]]\nid = "d"\nharness = "quick"\nauth = "own"',
                          {"prepare": "pass", "cleanup": "pass", "env": "exit(9)"})
        code, text = self.ajx(root, "run", "--no-synthesis", "--cells", "c", ANTHROPIC_API_KEY="CANARY-shell-1",
                              AWS_BEARER_TOKEN_BEDROCK="CANARY-shell-2")
        self.assertIn("exit 3: <redacted> <redacted>", text)
        self.assertNotIn("CANARY", text)
        self.assertEqual((code, self.held(root)), (1, []))

    def test_every_sign_in_that_ajx_names_is_hidden_when_the_shell_has_it(self):
        for name in SIGN_INS:
            known_values._values, known_values._ready = set(), None
            with mock.patch.dict(os.environ, {name: "CANARY-shell-1"}):
                specmod.note_secrets({"env": {}, "cells": [], "reporter": {}})
            self.assertEqual(known_values.hide("it is CANARY-shell-1"), "it is <redacted>", name)

    def test_a_quote_ends_a_word_that_a_value_begins_with(self):
        known_values.note("DB_PASSWORD", "test-key-CANARY")
        for text, want in (('auth = "test"', 'auth = "test"'), ("auth = test", "auth = <redacted>"), (r"[[ x == \t\e\s\t\-\k", r"[[ x == \<redacted>"),
                           (r"[[ x == \t\e\s\t\-\k\\"[:-1], r"[[ x == \<redacted>"), ("C:\\src\\test\\", "C:\\src\\test\\"), ("GET /?q=test&page", "GET /?q=test&page"), ('for user "test"', 'for user "test"')):
            self.assertEqual(known_values.hide_line(text), want)

    def test_a_cut_at_a_code_leaves_nothing(self):
        for value, text, want in (("Harbor!Copper42", r"'\!'Copper42' z", "<redacted>' z"), ("Harbor!Copper42", r"'Harbor'\!'", "<redacted>"),
                                  ("Winter\u20acHarbor42", r"xe2\x82\xacHarbor42' z", "<redacted>' z"), ("Winter<Harbor42", "amp;amp;lt;Harbor42 z", "<redacted> z"),
                                  ("Harbor\u00e9Copper42", r"x Harbor\u00e9", "x <redacted>"), ("Harbor\u00e9Copper42", r"x Harbor\u00", "x <redacted>"),
                                  ("H5vX%268%26tpKHd%3D", "x H5vX%25268%2526tpKHd%253", "x <redacted>"), ("Garden\\Falcon70", "cmRlblxcRmFsY29uNzAifQ== z", "<redacted>ifQ== z"),
                                  ("c4'08u6d!'duxcr0un!5%\"9n", "x=%c4%2708u6d%21%27duxcr0un", "x=%<redacted>"), ("Q\\n%41qw4Gh%25jCV", "1qw4Gh%2525jCV z", "<redacted> z")):
            known_values._values, known_values._ready = set(), None
            known_values.note("DB_PASSWORD", value)
            self.assertEqual(known_values.hide_line(text), want)

    def test_a_blank_line_in_a_value_is_no_fault(self):
        known_values.note("A_KEY", "first-line-CANARY-1\n\nlast-line-CANARY-2\n")
        self.assertEqual(known_values.hide_line("x last-line-CANARY-2"), "x <redacted>")

    def test_an_http_check_names_its_url_as_written(self):
        def request(url, value):
            with mock.patch.dict(os.environ, {"AJX_T_URL": value}):
                return HttpCheck().run({"url": url, "timeout": 5}, {"environment_profile": {"id": "x"}})
        for url, value, why in (
                ("http://admin:${AJX_T_URL}@127.0.0.1:1/", "CANARYfirst/tail", "the url is not valid"),
                ("http://admin:${AJX_T_URL}@127.0.0.1:1/", "CANARYfirst", "connection refused"),
                ("http://127.0.0.1:1/?t=${AJX_T_URL}", "CANARYfirst x", "the url is not valid"),
                ("${AJX_T_URL}", "host.invalid/?t=CANARYfirst", "the url is not valid"),
                ("http://${AJX_T_URL}.invalid/", "canaryfirst", "")):
            found = request(url, value)
            self.assertFalse(found["passed"])
            self.assertNotIn("canary", json.dumps(found).lower())
            self.assertTrue(found["detail"].startswith("request failed: " + why), found)
            self.assertIn(f"(url as written: {url})", found["detail"])

    def test_an_http_check_signs_in_with_the_url_and_not_at_another_place(self):
        seen = []

        def serve(handler):
            server = http.server.HTTPServer(("127.0.0.1", 0), handler)
            self.addCleanup(server.server_close)
            threading.Thread(target=server.serve_forever, daemon=True).start()
            self.addCleanup(server.shutdown)
            return server.server_port

        class Server(http.server.BaseHTTPRequestHandler):
            def do_GET(self):
                seen.append(self.headers.get("Authorization"))
                to = {"/first": "/second", "/second": f"http://127.0.0.1:{other}/last"}.get(self.path)
                self.send_response(302 if to else 200)
                if to:
                    self.send_header("Location", to)
                self.end_headers()
                if not to:
                    self.wfile.write(f"got {seen[0]} {VALUE}".encode())

            def log_message(self, *_):
                pass
        other = serve(Server)
        port = serve(Server)
        with mock.patch.dict(os.environ, {"AJX_T_URL": urllib.parse.quote(VALUE, safe="")}):
            found = HttpCheck().run({"url": f"http://me:${{AJX_T_URL}}@127.0.0.1:{port}/first", "timeout": 5},
                                    {"environment_profile": {"id": "x"}})
        self.assertTrue(found["passed"], found)
        self.assertEqual(seen, ["Basic " + base64.b64encode(b"me:" + VALUE.encode()).decode()] * 2 + [None])
        self.assertNotIn("CANARY", found["stdout"])
        self.assertIn("<redacted>", found["stdout"])

    def trial(self, more="", cell="", plugin=None):
        holder = tempfile.TemporaryDirectory()
        self.addCleanup(holder.cleanup)
        root = Path(os.path.realpath(holder.name))
        (root / "task-prompt.md").write_text("x\n")
        (root / "trial.toml").write_text(TRIAL.format(root=root, more=more, cell=cell))
        shutil.copytree(Path(__file__).resolve().parents[1] / "examples" / "console-demo" / "plugins", root / "plugins")
        if plugin:
            (root / "plugins" / "own.py").write_text(PLUGIN.format(**{"env": "False", **plugin}))
        return root

    def ajx(self, root, *args, **env):
        done = subprocess.run([sys.executable, "-I", str(AJX), args[0], str(root / "trial.toml"), *args[1:]],
                              env={**os.environ, **env}, capture_output=True, text=True, timeout=120)
        return done.returncode, done.stdout + done.stderr

    def held(self, root, text="CANARY"):
        return sorted(str(p.relative_to(root)) for p in root.rglob("*") if p.is_file() and p.relative_to(root).parts[0] != "plugins"
                      and text in p.read_text(errors="replace"))

    def test_what_a_commands_error_prints_is_hidden_everywhere(self):
        auth = '[auth.gw]\ntype = "env"\nenv = { GW_KEY = "${AJX_T_KEY}" }\nrequired_env = ["AJX_T_NEEDED"]\n'
        loud = "printf '%s ' \\\"$GW_KEY\\\" \\\"$AJX_T_NEEDED\\\" >&2; exit 3"
        for kind in ("preflight", "setup", "teardown", "verify"):
            with self.subTest(kind):
                root = self.trial(auth + f'[[{kind}]]\nname = "loud"\nrun = "{loud}"\n'.replace(
                    'name = "loud"\n', "" if kind in ("setup", "teardown") else 'name = "loud"\n'), 'auth = "gw"')
                env = {"AJX_T_KEY": VALUE, "AJX_T_NEEDED": "CANARY-needed-1"}
                text = self.ajx(root, "doctor", **env)[1] + self.ajx(root, "run", "--no-synthesis", **env)[1]
                self.assertNotIn("CANARY", text)
                self.assertEqual(self.held(root), [])
                self.assertIn("<redacted> <redacted>", (root / f"ajx-reports/p/t/runs/c-r1/{kind}.json").read_text())
                if kind == "preflight":
                    self.assertIn("<redacted> <redacted>", text)

    def test_required_env_counts_with_every_type(self):
        """It is asked for and hidden, and handed on by none but "env"."""
        for name in plugins.names("auth"):
            cls = plugins.get("auth", name)
            if not cls.__module__.startswith("ajx."):
                continue
            with self.subTest(name):
                variable = "AJX_T_" + name.upper().replace("-", "_")
                auth, missing = cls({"required_env": [variable]}), f"missing env var {variable}"
                self.assertEqual(auth.problems().count(missing), 1)
                with mock.patch.dict(os.environ, {variable: f"needed {name} 1"}):
                    specmod.auth_env(auth)
                    self.assertNotIn(missing, auth.problems())
                self.assertEqual(known_values.hide(f"it is needed {name} 1."), "it is <redacted>.")
                self.assertEqual(variable in auth.required_env, name == "env")
                if name == "env":
                    continue   # it reads the profile's own list only
                own = type("Own", (cls,), {"required_env": (variable,)})({})   # a plugin's
                self.assertIn(missing, own.problems())
                with mock.patch.dict(os.environ, {variable: "x"}):
                    self.assertNotIn(missing, own.problems())

    def test_what_another_cell_or_the_reporter_signs_in_with_is_hidden_too(self):
        loud = 'printf \'%s \' \\"$AJX_T_KEY\\" \\"$AJX_T_TWO\\" >&2; exit 3'
        root = self.trial('auth = "rp"\n[auth.rp]\ntype = "env"\nenv = { A_KEY = "${AJX_T_KEY}" }\n[auth.oth]\ntype = "env"\n'
                          f'required_env = ["AJX_T_TWO"]\n[[preflight]]\nname = "loud"\nrun = "{loud}"\n',
                          '[[cells]]\nid = "d"\nharness = "quick"\nauth = "oth"')
        env = {"AJX_T_KEY": VALUE + "\r\n", "AJX_T_TWO": "CANARY-two-1"}
        for args in (["doctor"], ["run", "--no-synthesis", "--cells", "c"]):
            text = self.ajx(root, *args, **env)[1]
            self.assertNotIn("CANARY", text)
            self.assertIn("<redacted>", text)
        self.assertEqual(self.held(root), [])

    def test_a_failed_auth_hook_leaves_no_key_and_says_so(self):
        fail = 'subprocess.run(["false", "--word", "CAN" + "ARY-argument-1"], check=True)'
        for prepare, cleanup in ((fail, "pass"), ("pass", fail), (fail, fail)):
            for where in ("cell", "reporter"):
                with self.subTest(prepare=prepare, cleanup=cleanup, where=where):
                    root = self.trial('auth = "own"' if where == "reporter" else "", 'auth = "own"' if where == "cell" else "",
                                      {"prepare": prepare, "cleanup": cleanup})
                    _, text = self.ajx(root, "run", "--no-synthesis")
                    self.assertNotIn("CANARY", text)
                    if cleanup == fail:
                        self.assertEqual(self.held(root), [])
                        self.assertIn("auth cleanup failed: Command '['false', <redacted>]' returned", text)
                        self.assertIn("ajx removed what prepare() had made: config", text)
                    else:
                        self.assertEqual([p for p in self.held(root) if not p.endswith("own-key.json")], [])

    def test_an_auth_whose_env_fails_leaves_no_key_and_no_argument(self):
        # It works until the worker has run, as a sign-in that expires.
        root = self.trial('[[verify]]\nrun = "touch \\"$AJX_TRIAL_DIR/expired\\""\n', 'auth = "own"',
                          {"prepare": "pass", "cleanup": "pass", "env": 'Path(__file__).parent.with_name("expired").exists()'})
        text = "".join(self.ajx(root, *args)[1] for args in (["run", "--no-synthesis"], ["run", "--no-synthesis"], ["doctor"], ["validate"]))
        self.assertNotIn("CANARY", text)
        self.assertIn("auth cleanup failed: Command", text)
        self.assertEqual(self.held(root), [])

    def test_the_contract_in_the_output_folder_cannot_be_guessed(self):
        root = self.trial('[environments.dev]\nbackend = "local"\n[auth.none]\ntype = "env"\n',
                          'environment = "dev"\nauth = "none"\nenv = { DB_PASSWORD = "482913" }')

        def attempt(read_only=False):
            spec = specmod.load(root / "trial.toml")
            return runner.Run(spec, spec["cells"][0], 1, lambda _: None, read_only=read_only)
        run = attempt()
        run.state["environment_contract_sha256"] = run.contract_sha256
        run.save()
        self.assertRegex(run.contract_sha256, r"^keyed \w{64} \w{64} \w{64}$")
        attempt(read_only=True)
        trial, whole = root / "trial.toml", (root / "trial.toml").read_text()
        trial.write_text(whole.replace("482913", "482914"))
        with self.assertRaisesRegex(specmod.SpecError, "changed"):
            attempt()
        trial.write_text(whole)
        # An older ajx's plain digest still fits, and is replaced.
        spec = specmod.load(trial)
        contract = {"environment": run.environment_profile, "agent_configuration": None, "cell": spec["cells"][0],
                    "prompt_sha256": spec["task"]["prompt_sha256"]}
        run.state["environment_contract_sha256"] = runner.sha256_bytes(json.dumps(contract, sort_keys=True).encode())
        run.save()
        self.assertEqual(attempt().state["environment_contract_sha256"], run.contract_sha256)
        # Another checkout has another key: the names still have to fit.
        (root / ".ajx-console" / "settings.key").unlink()
        again = attempt()
        self.assertNotEqual(again.contract_sha256, run.contract_sha256)
        self.assertTrue(inputfiles.settings_key(trial, False))
        (root / ".ajx-console" / "settings.key").unlink()
        trial.write_text(whole.replace("DB_PASSWORD", "DB_PASS"))
        with self.assertRaisesRegex(specmod.SpecError, "changed"):
            attempt()


if __name__ == "__main__":
    unittest.main()
