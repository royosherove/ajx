"""Offline tests for `ajx export --ask ID --format issue`: one ask as a Markdown text made to be pasted
into a public tracker. Synthetic run directories only; every planted secret, name and address is
invented and built from pieces."""

import base64
import hashlib
import json
import re
import shutil
import sys
import tempfile
import unittest
from pathlib import Path

import _guard  # noqa: F401, E402  (no test starts a real agent program)

HERE = Path(__file__).resolve().parent
sys.path.insert(0, str(HERE.parent / "lib"))
sys.path.insert(0, str(HERE))

from ajx import export, export_issue, issue_names  # noqa: E402
from ajx.util import unmark_page, write_json  # noqa: E402
from test_export import _layout, _run_cli, _run_dir  # noqa: E402

EXAMPLE = HERE.parents[2] / "docs" / "example-report"

FAKE_CLOUD_KEY = "AK" + "IA" + "FAKEFAKEFAKE0000"
FAKE_HUB_TOKEN = "gh" + "p_" + "Fake0" * 8
FAKE_MODEL_KEY = "sk" + "-" + "fake-" + "0a" * 12
FAKE_WEB_TOKEN = "ey" + "J" + "a" * 12 + "." + "ey" + "J" + "b" * 12 + "." + "c" * 12
FAKE_PASSWORD = "Fake-Pass-Word-1"
MADE_UP_VALUES = ("FAKEpw9zQ", "Zq7FakeTok" + "0" * 7 + "1")   # stand-ins for {V} in the shared list of shapes
MASK_SHAPES = HERE / "fixtures" / "issue-mask-shapes.json"
OTHER_HOME = "/ho" + "me/" + "fakeperson"
MAC_HOME = "/Us" + "ers/" + "fakeperson"
FAKE_MAIL = "fake.person" + "@" + "example.com"
FAKE_KEY_BLOCK = "-----BEGIN " + "RSA PRIVATE KEY-----\nFAKEFAKEFAKE\n-----END " + "RSA PRIVATE KEY-----"
FAKE_ACCOUNT = "123456789012"
FAKE40 = "Fake0" * 8
FAKE_HEX = "0a" * 20
# Well-known token prefixes, each split so that no scanner reads the made-up value as real.
KNOWN_TOKENS = [prefix + tail for prefix, tail in (
    ("sk" + "_live_", FAKE40), ("sk" + "_test_", FAKE40), ("rk" + "_live_", FAKE40), ("whsec" + "_", FAKE40),
    ("hf" + "_", FAKE40), ("SG" + ".", FAKE40[:22] + "." + FAKE40), ("shp" + "at_", FAKE_HEX), ("shp" + "ss_", FAKE_HEX),
    ("dop" + "_v1_", FAKE_HEX), ("doo" + "_v1_", FAKE_HEX), ("pypi" + "-", "AgEIcHlwaS5vcmc" + FAKE40),
    ("npm" + "_", FAKE40), ("dckr" + "_pat_", FAKE40), ("glptt" + "-", FAKE40), ("gldt" + "-", FAKE40),
    ("glrt" + "-", FAKE40), ("xapp" + "-", "1-A00FAKE00-" + FAKE40), ("ya29" + ".", FAKE40), ("GOCSPX" + "-", FAKE40),
    ("dapi", FAKE_HEX[:32]), ("hvs" + ".", FAKE40), ("AGE-SECRET" + "-KEY-1", FAKE40.upper()), ("sntrys" + "_", FAKE40),
    ("glsa" + "_", FAKE40[:32] + "_0a0a0a0a"), ("NRAK" + "-", FAKE40.upper()), ("PMAK" + "-", FAKE_HEX[:24] + "-" + FAKE_HEX[:34]), ("lin" + "_api_", FAKE40),
    ("ATATT" + "3", FAKE40), ("pul" + "-", FAKE_HEX), ("dp" + ".pt.", FAKE40), ("pscale" + "_tkn_", FAKE40),
    ("sbp" + "_", FAKE_HEX), ("ntn" + "_", FAKE40), ("gsk" + "_", FAKE40), ("xai" + "-", FAKE40), ("r8" + "_", FAKE40),
    ("pplx" + "-", FAKE40), ("12345678" + "9:AA", FAKE40[:33]))]


def _tool(eid, command, output, failed):
    return {"eid": eid, "kind": "tool", "name": "shell", "input": "command: " + command,
            "input_raw": {"command": command}, "output": output, "is_error": failed}


def _ask(ask_id, title, *refs):
    return {"id": ask_id, "title": title, "requested_behavior": f"Do the thing for {ask_id}.",
            "how_observed": "It did not work.", "consequence": "Time was lost.", "workaround": None,
            "verification": "Run it again; it must work.", "event_refs": list(refs)}


def _issue_run(tmp, asks, events):
    lay = _layout(Path(tmp).resolve())
    d = _run_dir(Path(tmp).resolve() / "out", lay)
    write_json(d / "asks.json", {"asks": asks})
    (d / "events.jsonl").write_text("".join(json.dumps(ev) + "\n" for ev in events), encoding="utf-8")
    return d, lay


def _outside_fences(case, text):
    """The lines that are not inside a code block; fails when a block is left open."""
    out, fence = [], ""
    for line in text.split("\n"):
        m = re.match("^(`{3,})(.*)$", line)
        if not fence and m:
            case.assertEqual(m.group(2), "text", line)
            fence = m.group(1)
        elif fence and m and len(m.group(1)) >= len(fence) and not m.group(2).strip(" "):
            case.assertEqual(m.group(1), fence, line)
            fence = ""
        elif not fence:
            out.append(line)
    case.assertEqual(fence, "", "a code block is left open")
    return out


def _prose_is_ours(case, text):
    """No line outside the code blocks carries, outside its code spans, anything a tracker acts on."""
    for line in _outside_fences(case, text):
        bare = line
        while True:
            m = re.search("`+", bare)
            if not m:
                break
            close = next((c for c in re.finditer("`+", bare[m.end():]) if len(c.group()) == len(m.group())), None)
            case.assertIsNotNone(close, f"unclosed code span in {line!r}")
            bare = bare[:m.start()] + bare[m.end() + close.end():]
        for bad in ("@", "http", "www.", "](", "<a", "#1", "!["):
            case.assertNotIn(bad, bare, line)


LONG_LOG = "\n".join(["I replaced changeme with Welcome@123, not dragon22.", "Output:", "", "```text",
                      *("  " + "  ".join(f"lib{name}{n}" for name in ("font", "x", "gtk", "ssl")) for n in range(10, 15)),
                      "RUN bundle config gems.x.dev app:shop-dev-2024! && bundle install", "```"])
LONG_LOG_TOLD = """Still in ASK-001-issue.md are 23 words, and AJX cannot tell what they are. Most are harmless; take out what is a secret before you post. The most likely first:
  line 1: Welcome@123
  line 1: dragon22
  line 10: app:shop-dev-2024!
  lines 5 to 9: 20 words in lines that are alike, such as libfont10, libx10, libgtk10, libssl10, libfont11
All 23 words are in ASK-001-words.txt, in the same folder. Look there too before you post."""


class AskIssueTest(unittest.TestCase):
    def test_bundled_example_stays_readable(self):
        with tempfile.TemporaryDirectory() as tmp:
            text, summary = export_issue.ask_issue(EXAMPLE / "runs" / "baseline-codex-r1", "ASK-001", home=tmp)
        for want in ("# `Make the quick-start export command executable`\n",
                     "Ask `ASK-001` from an AJX trial of `Demo Export CLI` version `1.2.0`, run `baseline-codex-r1`.",
                     "## Failing command\n\nEvent `E-003`, tool `shell`, failed:\n\n```text\n"
                     "demo-export export --format csv --out report.csv\n```\n\nOutput:\n\n```text\nUnknown option: --out\n```\n",
                     "## Re-check\n\n```text\nRun the documented command in a fresh workspace; it must produce a 100-row CSV.\n```\n",
                     "The command starts a new run of the agent, which can cost money:\n\n"
                     "```text\najx ci trial.toml --output <new-folder>\n```\n"):
            self.assertIn(want, text)
        self.assertNotIn("removed>", text.replace("a marker such as `<secret removed>`", "", 1))
        self.assertEqual(summary["masked"], {})
        _prose_is_ours(self, text)

    def test_planted_secrets_homes_and_account_names_are_masked(self):
        leak = "\n".join([
            "export AWS_ACCESS_KEY_ID=" + FAKE_CLOUD_KEY,
            "token " + FAKE_HUB_TOKEN + " and key " + FAKE_MODEL_KEY,
            "curl -H 'Authorization: Bearer " + FAKE_WEB_TOKEN + "' https://fakeperson:" + FAKE_PASSWORD + "@host.example.com/x",
            'db_password = "' + FAKE_PASSWORD + '"',
            "tool login --password " + FAKE_PASSWORD + " --user fakeperson",
            "Account: " + FAKE_ACCOUNT + " arn:aws:iam::" + FAKE_ACCOUNT + ":role/fake",
            "cat " + OTHER_HOME + "/.config/x " + MAC_HOME + "/y",
            "mail " + FAKE_MAIL,
            FAKE_KEY_BLOCK])
        with tempfile.TemporaryDirectory() as tmp:
            ask = _ask("ASK-001", "Leak " + FAKE_HUB_TOKEN, "E-001", "E-002")
            ask["requested_behavior"] = "Stop printing " + FAKE_MODEL_KEY + " for " + FAKE_MAIL
            d, lay = _issue_run(tmp, [ask], [])
            events = [_tool("E-001", leak, leak + "\nran in " + lay["paths"]["workspace"] + "/src under " + lay["home"] + "/notes", True),
                      {"eid": "E-002", "kind": "text", "text": "I saw " + FAKE_CLOUD_KEY + " in " + OTHER_HOME}]
            (d / "events.jsonl").write_text("".join(json.dumps(ev) + "\n" for ev in events), encoding="utf-8")
            text, summary = export_issue.ask_issue(d, "ASK-001", home=lay["home"])
        for bad in (FAKE_CLOUD_KEY, FAKE_HUB_TOKEN, FAKE_MODEL_KEY, FAKE_WEB_TOKEN, FAKE_PASSWORD, "fakeperson", FAKE_ACCOUNT,
                    FAKE_MAIL, "FAKEFAKE", lay["home"], lay["paths"]["workspace"]):
            self.assertNotIn(bad, text)
        for want in ("<secret removed>", "<private key removed>", "<account removed>", "<user removed>", "<email removed>",
                     "/workspace/src", "~/notes"):
            self.assertIn(want, text)
        self.assertEqual(list(summary["masked"]), list(export_issue.MASK_KINDS))
        _prose_is_ours(self, text)

    def test_run_text_cannot_leave_its_code_block(self):
        hostile = ("ok\n```\n# Injected heading\n@fakeperson please see https://host.example.com [x](https://host.example.com) "
                   "fixes #1\n````\n~~~\n<a href=\"https://host.example.com\">x</a>\n`````` six")
        with tempfile.TemporaryDirectory() as tmp:
            ask = _ask("ASK-001", "Title with `ticks` @fakeperson [x](https://host.example.com)\n\n# heading #1", "E-001", "E-002")
            ask["requested_behavior"] = hostile
            d, lay = _issue_run(tmp, [ask], [_tool("E-001", hostile, hostile, True),
                                             {"eid": "E-002", "kind": "text", "text": hostile}])
            write_json(d / "run.json", {"product": {"name": "prod @fakeperson\n\n# h", "version": "`1` https://host.example.com"},
                                        "task_stop_reason": "timeout @fakeperson"})
            text, _ = export_issue.ask_issue(d, "ASK-001", home=lay["home"])
        _prose_is_ours(self, text)
        self.assertIn("\n```````text\nok\n```\n# Injected heading\n", text)
        headings = [line for line in _outside_fences(self, text) if line.startswith("#")]
        self.assertEqual([h for h in headings if not re.match("^(# `|## [A-Z][A-Za-z -]+$)", h)], [])

    def test_long_and_binary_output_is_cut_with_a_marker(self):
        many = "\n".join(f"line {i}" for i in range(500))
        with tempfile.TemporaryDirectory() as tmp:
            refs = [f"E-{i:03d}" for i in range(1, 31)]
            events = [_tool(ref, "x" * 5000, many, i % 2 == 1) for i, ref in enumerate(refs)]
            events[0]["output"] = "a\x00\x01\x02\x1b[31mred\x7f\u202e\u2066b\r\nc\rd"
            ask = _ask("ASK-001", "t" * 900, *refs)
            for key in ("requested_behavior", "how_observed", "consequence", "workaround", "verification"):
                ask[key] = ("w" * 99 + " ") * 400
            d, lay = _issue_run(tmp, [ask], events)
            text, _ = export_issue.ask_issue(d, "ASK-001", home=lay["home"])
            self.assertLess(len(text), 60000)
            for want in ("line 11\n[... 481 lines cut by ajx ...]\nline 493\n", " [... 4800 more characters cut by ajx]",
                         " and 5 more. They are in the run's events.jsonl.", "# `" + "t" * 200 + "...`\n"):
                self.assertIn(want, text)
            ask["event_refs"] = ["E-001"]
            write_json(d / "asks.json", {"asks": [ask]})
            text, _ = export_issue.ask_issue(d, "ASK-001", home=lay["home"])
        self.assertIn("```text\na\ufffdred\ufffdb\nc\nd\n```\n", text)

    def test_nearby_inputs(self):
        asks = [_ask("ASK-001", "No failing command", "E-002", "E-003"),
                _ask("ASK-002", "Several events", "E-001", "E-001", "E-002", "E-009", "E-004"),
                _ask("ASK-003", "No events"), {"id": "ASK-004"}, {"id": "../../etc"}, "junk", {"id": 5}]
        events = [_tool("E-001", "tool --bad", "no such flag", True), _tool("E-002", "tool --help", "", False),
                  {"eid": "E-003", "kind": "text", "text": "a note"}, {"eid": "E-004", "kind": "usage"}]
        with tempfile.TemporaryDirectory() as tmp:
            d, lay = _issue_run(tmp, asks, events)
            text, _ = export_issue.ask_issue(d, "ask-001", home=lay["home"])
            self.assertIn("## Failing command\n\nNo failing command was recorded for this ask.\n\n## Other evidence from the run\n\n"
                          "Event `E-002`, tool `shell`:\n\n```text\ntool --help\n```\n\nOutput: none recorded.\n\n"
                          "Event `E-003`, the agent's note:\n\n```text\na note\n```\n", text)
            text, _ = export_issue.ask_issue(d, "ASK-002", home=lay["home"])
            self.assertIn("Event `E-001`, tool `shell`, failed:", text)
            self.assertIn("Event `E-009`: not found in the run's events.\n", text)
            self.assertIn("Event `E-004`: no command or text recorded.\n", text)
            self.assertEqual(text.count("Event `E-001`"), 1)
            text, _ = export_issue.ask_issue(d, "ASK-003", home=lay["home"])
            self.assertIn("## Failing command\n\nNo failing command was recorded for this ask.\n\n## Re-check\n", text)
            text, _ = export_issue.ask_issue(d, "ASK-004", home=lay["home"])
            self.assertIn("# (not recorded)\n", text)
            for ask_id, want in (("ASK-009", "ask ASK-009 not found in f-r1; asks: ASK-001, ASK-002, ASK-003, ASK-004"),
                                 ("../../etc", "an ask id looks like ASK-001"), ("", "an ask id looks like ASK-001")):
                with self.assertRaisesRegex(export.ExportError, re.escape(want)):
                    export_issue.ask_issue(d, ask_id, home=lay["home"])
            write_json(d / "asks.json", {"asks": []})
            with self.assertRaisesRegex(export.ExportError, "f-r1: no asks recorded in asks.json; there is nothing to export"):
                export_issue.ask_issue(d, "ASK-001", home=lay["home"])
            (d / "asks.json").write_text("{not json")
            with self.assertRaisesRegex(export.ExportError, "f-r1: asks.json is unreadable in "):
                export_issue.ask_issue(d, "ASK-001", home=lay["home"])
            (d / "asks.json").unlink()
            with self.assertRaisesRegex(export.ExportError, "f-r1: cannot export an ask without asks.json in "):
                export_issue.ask_issue(d, "ASK-001", home=lay["home"])

    def test_a_good_run_is_not_called_cut_off(self):
        """The runner writes "exit" for a worker that ended by itself: that run did complete."""
        for stop, cut in (("exit", False), ("completed", False), ("", False), ("exit_1", True), ("timeout", True), ("running", True),
                          ("unknown", False)):
            with self.subTest(stop=stop), tempfile.TemporaryDirectory() as tmp:
                d, lay = _issue_run(tmp, [_ask("ASK-001", "Good", "E-001")], [_tool("E-001", "tool", "ok", False)])
                write_json(d / "run.json", {"task_stop_reason": stop})
                write_json(d / "state.json", {"execute": {"stop_reason": stop}})
                text, _ = export_issue.ask_issue(d, "ASK-001", home=lay["home"])
                self.assertEqual("did not complete" in text, cut)
                self.assertEqual("it is not known how the agent's run ended" in text, stop == "unknown")

    def test_run_that_failed_or_was_cut_off(self):
        with tempfile.TemporaryDirectory() as tmp:
            d, lay = _issue_run(tmp, [_ask("ASK-001", "Cut off", "E-001")], [_tool("E-001", "tool", "partial", True)])
            write_json(d / "run.json", {"task_outcome_verified": "failed"})
            write_json(d / "state.json", {"execute": {"stop_reason": "interrupted"}})
            with open(d / "events.jsonl", "ab") as fh:
                fh.write(b'{"eid": "E-002", "kind": "tool", "outp\n\n[1, 2]\n"text"\n{"eid": 7}\n\xff\xfe{}')
            text, _ = export_issue.ask_issue(d, "ASK-001", home=lay["home"])
            self.assertIn("Note: the agent's run did not complete (stop reason `interrupted`), so the evidence may be partial.\n", text)
            self.assertIn("Note: the task's verified outcome was `failed`.\n", text)
            self.assertIn("```text\npartial\n```\n", text)
            for name in ("run.json", "state.json", "events.jsonl"):
                (d / name).unlink()
            text, summary = export_issue.ask_issue(d, "ASK-001", home=lay["home"])
            self.assertIn("Ask `ASK-001` from an AJX trial, run `f-r1`.", text)
            self.assertIn("Event `E-001`: not found in the run's events.\n", text)
            self.assertEqual(len(summary["warnings"]), 1)

    def test_one_file_is_written_and_an_existing_one_is_kept(self):
        with tempfile.TemporaryDirectory() as tmp:
            d, lay = _issue_run(tmp, [_ask("ASK-001", "One", "E-001")], [_tool("E-001", "tool", "out", True)])
            dest = d.parents[1] / "share" / "f-r1"
            summary = export_issue.export_ask_issue(d, dest, "ask-001", home=lay["home"])
            self.assertEqual([p.name for p in dest.iterdir()], ["ASK-001-issue.md"])
            self.assertEqual(summary["files"], ["ASK-001-issue.md"])
            self.assertEqual((dest / "ASK-001-issue.md").read_text(encoding="utf-8"),
                             export_issue.ask_issue(d, "ASK-001", home=lay["home"])[0])
            with self.assertRaisesRegex(export.ExportError, "/ASK-001-issue.md exists; pass --force to overwrite it$"):
                export_issue.export_ask_issue(d, dest, "ASK-001", home=lay["home"])
            victim = dest.parent / "victim.txt"
            victim.write_text("keep me")
            (dest / "ASK-001-issue.md").unlink()
            (dest / "ASK-001-issue.md").symlink_to(victim)
            export_issue.export_ask_issue(d, dest, "ASK-001", home=lay["home"], force=True)
            self.assertEqual(victim.read_text(), "keep me")

    def test_mask_rules_one_by_one(self):
        for text, want in (
                ("left-pad@1.3.0 and pkg@latest stay", "left-pad@1.3.0 and pkg@latest stay"),
                ("Unknown option: --out", "Unknown option: --out"),
                ("bearer of bad news", "bearer of bad news"),
                ("https://host.example.com/a?b=c", "https://host.example.com/a?b=c"),
                ("git clone https://x-access-token:abc" + "@" + "host.example.com/r.git",
                 "git clone https://<secret removed>@host.example.com/r.git"),
                ("https://fakeperson:Fa/kePass" + "@" + "db.example.com/x", "https://<secret removed>@db.example.com/x"),
                ("API_KEY=abc;TailLeak&More next", "API_KEY=<secret removed>"),
                ('{"apiKey": "abc def", "n": 1}', '{"apiKey": <secret removed>, "n": 1}'),
                ('{"password": "Fake\\"Tail"}', '{"password": <secret removed>}'),
                ('{\\"password\\":\\"FakeNested123\\"}', '{\\"password\\":<secret removed>'),
                ('password="Fake unterminated', "password=<secret removed>"),
                ('tokens: ["FakeTokA", "FakeTokB"]', "tokens: <secret removed>"),
                ("token: |\n  FakeYamlToken\n  more\nnext: 1", "token: <secret removed>next: 1"),
                ("Cookie: sid=FakeSid1; auth=FakeAuth2", "Cookie: <secret removed>"),
                ("--api-key abc --verbose", "--api-key <secret removed> --verbose"),
                ('tool --password "FakePass Phrase-One" x', "tool --password <secret removed> x"),
                ("--token -FakeDashToken123 x", "--token <secret removed> x"),
                ("cu" + "rl -u fakeperson:FakeCurlPass https://host.example.com", "curl -u <secret removed> https://host.example.com"),
                ("USER=fakeperson LOGNAME=x", "USER=<account removed>"),
                ("user.name=Alice Fakesurname", "user.name=<account removed>"),
                ("token=" + FAKE_HUB_TOKEN, "token=<secret removed>"),
                ("Bearer FakeShort123", "Bearer <secret removed>"),
                ("-----BEGIN " + "OPENSSH PRIVATE KEY-----\nabc", "<private key removed>"),
                ("-----BEGIN " + "PGP PRIVATE KEY BLOCK-----\nlQOYFAKE\n-----END " + "PGP PRIVATE KEY BLOCK-----\nafter",
                 "<private key removed>\nafter"),
                (MAC_HOME + "/a b", "/Users/<user removed>/a b"),
                ("/Us" + "ers/" + "Alice Fakesurname/Documents", "/Users/<user removed>/Documents"),
                ("ls " + OTHER_HOME + " && cat /x", "ls /home/<user removed> && cat /x"),
                ("C:\\\\Us" + "ers\\\\fakeperson\\\\proj", "C:\\\\Users\\\\<user removed>\\\\proj"),
                (FAKE_ACCOUNT + ".dkr.ecr.us-east-1.amazonaws.com/repo", "<account removed>.dkr.ecr.us-east-1.amazonaws.com/repo"),
                ("Account ID " + FAKE_ACCOUNT + " s3://bucket-" + FAKE_ACCOUNT + "/key 1234567890123 12345678901",
                 "Account ID <account removed> s3://bucket-<account removed>/key 1234567890123 12345678901"),
                ("arn:aws:iam::" + FAKE_ACCOUNT + ":user/fakeperson next", "arn:aws:iam::<account removed> next"),
                ('"token":\n  "FakeTokOnNextLine"\nafter', '"token":<secret removed>\nafter'),
                ("author: Jane and authentication failed: bad header", "author: Jane and authentication failed: bad header"),
                ("auth=FakeAuth1 x", "auth=<secret removed>"),
                ("user-agent: tool/8.0", "user-agent: tool/8.0"),
                ("error: unknown flag --user-data given; see --help", "error: unknown flag --user-data given; see --help"),
                ("db_username = fakeperson", "db_username = <account removed>"),
                ('os.environ["API_KEY"] = "FAKEvalue123"', 'os.environ["API_KEY"] = <secret removed>'),
                ("https://bob:FAKE@value123" + "@" + "host.example.com/x", "https://<secret removed>@host.example.com/x"),
                ("GET http://localhost:4873/@babel/core - not found", "GET http://localhost:4873/@babel/core - not found"),
                ("Password:\nFAKEvalue123\nafter", "Password:<secret removed>\nafter"),
                ("token='FAKE'value123 x", "token=<secret removed> x"),
                ("DB_PASS=FAKEvalue123", "DB_PASS=<secret removed>"),
                ("SIGNING_KEY=FAKEvalue123", "SIGNING_KEY=<secret removed>"),
                ("passed: 10, failed: 2", "passed: 10, failed: 2"),
                ("tool -uadmin:FAKEvalue123 http://x", "tool -u<secret removed> http://x"),
                ("-----begin " + "private key-----\nFAKEvalue123", "<private key removed>"),
                ("PuTTY-User-Key-File-2: ssh-rsa\nPrivate-Lines: 1\nFAKEvalue123",
                 "PuTTY-User-Key-File-2: ssh-rsa\n<private key removed>"),
                ("/HO" + "ME/" + "fakeperson", "/HOME/<user removed>"),
                ("botocore.exceptions.NoCredentialsError: Unable to locate credentials",
                 "botocore.exceptions.NoCredentialsError: Unable to locate credentials"),
                ("usage: tool deploy [--token TOKEN] [--user USER] [--region REGION]",
                 "usage: tool deploy [--token <secret removed>] [--user <account removed>] [--region REGION]"),
                ("\x1b[1mpassword\x1b[0m: FAKEvalue123", "password: <secret removed>"),
                ("tool --password \\\n  FAKEpw https://x", "tool --password <secret removed> https://x"),
                ("tool --pass FAKEpw --pwd FAKEpw2 --auth FAKEpw3 --bypass",
                 "tool --pass <secret removed> --pwd <secret removed> --auth <secret removed> --bypass"),
                ("tool -u bob:'FAKE one FAKEtwo' https://x", "tool -u <secret removed> https://x"),
                ("jos\u00e9" + "@" + "example.com x", "<email removed> x"),
                ("https://host.example.com:8443/a/b?c=d@e", "https://host.example.com:8443/a/b?c=d@e")):
            self.assertEqual(export_issue.mask(export_issue.clean(text)), want)


    def test_known_token_shapes_are_masked_with_no_name_near_them(self):
        for token in KNOWN_TOKENS:
            self.assertEqual(export_issue.mask("see " + token + " here"), "see <secret removed> here", token[:8])
        self.assertEqual(export_issue.mask("POST https://hooks.sl" + "ack.com/services/T00FAKE00/B00FAKE00/" + FAKE40[:24]),
                         "POST https://hooks.slack.com/services/<secret removed>")
        self.assertEqual(export_issue.mask("curl https://api.telegram.org/bot" + KNOWN_TOKENS[-1] + "/getMe"), "curl https://api.telegram.org/bot<secret removed>/getMe")
        for value in ("aB3/dE5gH7+K9mN1pQ3sT5uV7wX/9yZ1", "aB3/dE5gH7+K9mN1pQ3sT5uV7wX9yZ1bC3dE5g/7jI="):   # openssl rand -base64
            self.assertIn(export_issue.mask(value + "\n"), ("<secret removed>\n", "<secret removed>=\n"))
        for text in ("shelf_life half_time MSG.txt SG.short.one", "pip install pypi-server-configuration-file-2024.toml npm_config_registry",
                     "sk_live_mode hf_hub_download task_do_v1_x network_test_connection1 glsa_grafana_service_account_name", "xapp-1 ya29.x dapi0a0a pul-request"):
            self.assertEqual(export_issue.mask(text), text)

    def test_a_password_after_p_is_masked_for_the_tools_that_take_one_there(self):
        for text, want in (
                ("sshpass -p FAKEpw ssh -p 2222 host", "sshpass -p <secret removed> ssh -p 2222 host"),
                ("sshpass -pFAKEpw scp a host:b", "sshpass -p<secret removed> scp a host:b"),
                ("sshpass -v -p 'FAKE pw' ssh host", "sshpass -v -p <secret removed> ssh host"),
                ("docker login -u fakeperson -p FAKEpw registry.example.com",
                 "docker login -u fakeperson -p <secret removed> registry.example.com"),
                ("docker login registry.example.com --username fakeperson -p FAKEpw",
                 "docker login registry.example.com --username <account removed> -p <secret removed>"),
                ("docker login \\\n  -u fakeperson \\\n  -p FAKEpw", "docker login \\\n  -u fakeperson \\\n  -p <secret removed>"),
                ("podman login -p FAKEpw quay.example.com", "podman login -p <secret removed> quay.example.com"),
                ("docker login -u bob -p " + FAKE_HUB_TOKEN, "docker login -u bob -p <secret removed>"),
                ("mysql -h db -u root -pFAKEpw shop", "mysql -h db -u root -p<secret removed> shop"),
                ("mysqldump -uroot -p'FAKE pw' shop > x.sql", "mysqldump -uroot -p<secret removed> shop > x.sql"),
                ("mariadb -pFAKEpw", "mariadb -p<secret removed>"),
                ("mysqladmin -u root -pFAKEpw status", "mysqladmin -u root -p<secret removed> status"),
                ("az acr login -n reg -u bob -p FAKEpw", "az acr login -n reg -u bob -p <secret removed>"),
                ("docker --config /x/.docker login -u bob -p FAKEpw", "docker --config /x/.docker login -u bob -p <secret removed>"),
                ("docker.exe login -u bob -p FAKEpw", "docker.exe login -u bob -p <secret removed>"),
                ("docker login\\\n  -u bob \\\n-p FAKEpw reg", "docker login\\\n  -u bob \\\n-p <secret removed> reg"),
                ("go test ./mysql/... -parallel 4; ssh mysql-host -p2222; pytest tests/test_mysql.py -pno:cacheprovider", "go test ./mysql/... -parallel 4; ssh mysql-host -p2222; pytest tests/test_mysql.py -pno:cacheprovider"),
                ("doc login -p 5; docker run -d --name mysqldb -p3306:3306 img", "doc login -p 5; docker run -d --name mysqldb -p3306:3306 img"),
                ("/usr/bin/mysqldump.exe -uroot -pFAKEpw shop", "/usr/bin/mysqldump.exe -uroot -p<secret removed> shop"),
                ("{\"a\":\"l1\\n" + KNOWN_TOKENS[0] + "\"}", "{\"a\":\"l1\\n<secret removed>\"}"),
                ("mysqlpump -pFAKEa; mysqlbinlog -pFAKEb; mysqlslap -pFAKEc",
                 "mysqlpump -p<secret removed>; mysqlbinlog -p<secret removed>; mysqlslap -p<secret removed>"),
                ("mysql -u root -p shop", "mysql -u root -p shop"),
                ("mysql -P 3306 -h db shop", "mysql -P 3306 -h db shop"),
                ("ssh -p 2222 host; psql -p 5432 -h db; nc -p 9 x", "ssh -p 2222 host; psql -p 5432 -h db; nc -p 9 x"),
                ("podman login -p FAKEpw quay.example.com && podman run -p 8080:80 img", "podman login -p <secret removed> quay.example.com && podman run -p 8080:80 img"),
                ("sshpass -p FAKEa x; docker login -p FAKEb; mysql -pFAKEc", "sshpass -p <secret removed> x; docker login -p <secret removed>; mysql -p<secret removed>"),
                ("docker login -p FAKEa && docker login -p FAKEb", "docker login -p <secret removed> && docker login -p <secret removed>"),
                ("mysql -uroot -pFAKEa;mysql -uroot -pFAKEb", "mysql -uroot -p<secret removed>;mysql -uroot -p<secret removed>"),
                ("docker login -u bob -p $'FAKE pw' reg", "docker login -u bob -p <secret removed> reg"),
                ("gh auth login -p ssh; after login run: ssh -p 2222 host", "gh auth login -p ssh; after login run: ssh -p 2222 host"),
                ("az login -u bob -p FAKEpw; helm registry login -p FAKEpw reg", "az login -u bob -p <secret removed>; helm registry login -p <secret removed> reg"),
                ("pypi-test-repository-api-token: FAKEvalue123", "pypi-test-repository-api-token: <secret removed>"),
                ("glsa_service_account_token=FAKEvalue123 x", "glsa_service_account_token=<secret removed>"),
                ("docker login registry.example.com && mkdir -p build/out", "docker login registry.example.com && mkdir -p build/out"),
                ("mysql -h db | ssh host -p2222", "mysql -h db | ssh host -p2222"),
                ("mysql -uroot -pFAKE]pw9 shop", "mysql -uroot -p<secret removed> shop"),
                ("sshpass -P assphrase -p FAKEpw ssh host", "sshpass -P assphrase -p <secret removed> ssh host"),
                ("sshpass -v -v -p FAKEpw ssh host", "sshpass -v -v -p <secret removed> ssh host"),
                ("sshpass -e ssh -p 2222 host", "sshpass -e ssh -p 2222 host"),
                ("sshpass -p FAKE\\ pw ssh host", "sshpass -p <secret removed> ssh host"),
                ("docker login -u bob -p \"" + FAKE_HUB_TOKEN + "\" reg", "docker login -u bob -p \"<secret removed>\" reg"),
                ("docker login -u bob -p \\\n  " + FAKE_HUB_TOKEN, "docker login -u bob -p \\\n  <secret removed>"),
                ("disk_test_passphrase=FAKEpw", "disk_test_passphrase=<secret removed>"),
                ("disk_test_performance1 work_live_integration2 PASSED", "disk_test_performance1 work_live_integration2 PASSED"),
                ("x 123e4567-e89b-12d3-a456-426614174000_token FAKEpw", "x 123e4567-e89b-12d3-a456-426614174000_token <secret removed>"),
                ("GET http://localhost:8080/" + KNOWN_TOKENS[0], "GET http://localhost:8080/<secret removed>"),
                ("keys=" + KNOWN_TOKENS[0] + "," + KNOWN_TOKENS[0], "keys=<secret removed>,<secret removed>"),
                ("[" + KNOWN_TOKENS[0] + "," + KNOWN_TOKENS[0] + "]", "[<secret removed>,<secret removed>]"),
                ("docker login registry.example.com\nssh -p 2222 host", "docker login registry.example.com\nssh -p 2222 host")):
            counts = {}
            self.assertEqual(export_issue.mask(text, counts), want)
            self.assertEqual(counts.get("secret", 0), want.count("<secret removed>"), text)

    def test_no_recorded_form_of_a_password_option_or_credential_header_leaks(self):
        """The list is shared with the Go CLI's TestNoRecordedFormLeaks; {V} stands for a made-up value."""
        # {K} stands for the two words that open a key block: the file itself must pass the secret scan.
        shapes = json.loads(MASK_SHAPES.read_text(encoding="utf-8").replace("{K}", "PRIVATE" + " KEY"))
        self.assertGreater(len(shapes["masked"]), 80)
        for value in MADE_UP_VALUES:
            for text, want in shapes["masked"]:
                counts = {}
                got = export_issue.mask(text.replace("{V}", value), counts)
                self.assertNotIn(value, got, text)
                self.assertEqual(got, want, text)
                self.assertEqual(counts.get("secret", 0), want.count("<secret removed>"), text)
                self.assertEqual(counts.get("private key", 0), want.count("<private key removed>"), text)
            for text in shapes["kept"]:
                self.assertEqual(export_issue.mask(text.replace("{V}", value)), text.replace("{V}", value))

    def test_issue_text_masks_a_list_of_arguments_a_piped_value_and_a_vendor_header(self):
        value = MADE_UP_VALUES[0]
        with tempfile.TemporaryDirectory() as tmp:
            d, lay = _issue_run(tmp, [_ask("ASK-001", "Login fails", "E-001")], [
                _tool("E-001", json.dumps(["docker", "login", "-u", "bob", "-p", value]),
                      f"echo {value} | docker login --password-stdin\n> X-Acme-Key: {value}\nmongosh -u bob -p {value} shop\n", True)])
            text, summary = export_issue.ask_issue(d, "ASK-001", home=lay["home"])
        self.assertNotIn(value, text)
        self.assertEqual(summary["masked"], {"secret": 4})
        self.assertIn('["docker", "login", "-u", "bob", "-p", "<secret removed>"]', text)
        self.assertIn("echo <secret removed> | docker login --password-stdin\n> X-Acme-Key: <secret removed>\nmongosh -u bob -p <secret removed> shop", text)

    def test_a_value_is_hidden_where_its_name_does_not_stand(self):
        """What a command that names a secret prints, a value shown once beside its name and again without it, also
        as base64, and a value that was cut off when the run was recorded."""
        value, other = MADE_UP_VALUES[1], "Kq8wFakePw7"
        with tempfile.TemporaryDirectory() as tmp:
            run_dir, lay = _issue_run(tmp, [_ask("ASK-001", "Login fails", "E-001", "E-002", "E-003", "E-004", "E-005")], [
                _tool("E-001", "kubectl get secret db -o jsonpath='{.data.password}' | base64 -d", value, True),
                _tool("E-002", f"DB_PASSWORD={other}", "", True),
                _tool("E-003", "./run.sh", f"started with {other}\nand {base64.b64encode(other.encode()).decode()}", True),
                _tool("E-004", "./dump.sh", "x " * 700 + "psql postgres://bob:hunter... [40 more chars]", True),
                _tool("E-005", "kubectl get pods", "api-6d5f7c9b8-x2x7q   1/1   Running", True)])
            text, _ = export_issue.ask_issue(run_dir, "ASK-001", home=lay["home"])
        for bad in (value, other, base64.b64encode(other.encode()).decode(), "hunter"):
            self.assertNotIn(bad, text)
        self.assertIn("started with <secret removed>\nand <secret removed>\n", text)
        self.assertIn("api-6d5f7c9b8-x2x7q   1/1   Running", text)
        self.assertTrue(text.startswith("> **Read this whole text once before you post it.** AJX cannot know every secret: a password, a token or a key\n"))

    def test_what_is_found_once_is_known_in_other_forms_and_counted_once(self):
        value = "Kq8wFakePw7"
        encoded = base64.b64encode(f"bob:{value}".encode()).decode()
        self.assertIn(value, export_issue._known([encoded]))
        ordinary = "see build api2server9 createOAuth2Client(x)"
        self.assertEqual(issue_names.whole_values(ordinary, 0, len(ordinary)), [])
        self.assertEqual(issue_names.whole_values("hunter22!", 0, 9), ["hunter22!", "hunter22"])
        counts = {}
        self.assertEqual(export_issue.mask(f"was <secret removed>\ue001\napi_token {value}", counts), "was <secret removed>\ufffd\napi_token <secret removed>")
        self.assertEqual(counts, {"secret": 1})
        self.assertEqual(export_issue.mask(f"done\n {value} x\n", None, None, True), "done\n <secret removed> x\n")

    def test_what_is_hidden_once_is_hidden_everywhere_whatever_its_signs(self):
        """Issues of three texts: a command with a made-up password, and two sentences that repeat it. The list is shared
        with the Go CLI's TestHiddenOnceIsHiddenEverywhere; {C} stands for curl, as the file must pass the secret scan."""
        for issue in json.loads((HERE / "fixtures" / "issue-hidden-everywhere.json").read_text(encoding="utf-8").replace("{C}", "curl")):
            first = export_issue._Writer([])
            for text in issue["texts"]:
                first.quoted(text)
            second = export_issue._Writer([], export_issue._known(first.found))
            got = [second.quoted(text) for text in issue["texts"]]
            self.assertEqual(got, issue["want"])
            self.assertFalse([text for text in got if issue["value"] in text], issue["texts"][0])

    def test_what_no_rule_hides_is_named(self):
        """The list is shared with the Go CLI's TestWhatNoRuleHidesIsNamed."""
        for case in json.loads((HERE / "fixtures" / "issue-left.json").read_text(encoding="utf-8")):
            got = export_issue.issue_left.words_left("a\n" + case["text"], [issue_names.PLAIN + word for word in case.get("hidden", [])])
            self.assertEqual([item["word"] for item in got], case["want"], case["text"])
            self.assertTrue(all(item["lines"] == [2] for item in got), got)
        twice = export_issue.issue_left.words_left("Falcon2019!\nx\nit was **Falcon2019!**.")
        self.assertEqual(export_issue.issue_left.told(twice, "x.md").split("\n")[1:], ["  line 1, 3: Falcon2019!"])
        self.assertEqual(export_issue.issue_left.told(export_issue.issue_left.words_left("x" + "aB3" * 40), "x.md")[-85:], ": x" + ("aB3" * 40)[:79] + "...")
        many = export_issue.issue_left.words_left("\n".join(f"q{n}w{n}e{n}r{n} and Falcon{n} {'X' * n}" for n in range(10, 32)))
        told = export_issue.issue_left.told(many, "ASK-001-issue.md").split("\n")
        self.assertEqual((told[1], told[2], told[21]), ("  line 1: Falcon10", "  line 2: Falcon11", "  and 24 more like these"))
        self.assertEqual((told[22], len(told)), ("All 44 words are in ASK-001-words.txt, in the same folder. Look there too before you post.", 23))

    def test_rows_of_hex_that_are_left_are_named_with_their_lines(self):
        """The same as the Go CLI's TestRowsOfHexThatAreLeftAreNamed: a key that no rule hid, not a MAC address, an IPv6 address or a time."""
        row = ":".join(["a4", "b1", "c2"] * 5)
        text = (f"x\nOutput:\n<li>priv:</li>\n[32m    {row}:\n    {row}:\n    a4:b1:c2:<secret removed>\n    0c:0d\n"
                f"link/ether 02:42:ac:11:00:02 brd ff:ff:ff:ff:ff:ff at 10:00:01, inet6 fe80:0000:0000:0000:42:acff:fe11:2\nSHA1 Fingerprint={row}\n| 0c:0d |\nok 10:00:01")
        left = export_issue.issue_left.words_left("Falcon2019!") + export_issue.issue_left.rows_left(text)
        self.assertEqual(export_issue.issue_left.told(left, "x.md").split("\n")[1:], [
            "  line 1: Falcon2019!", "In x.md, each of these rows of bytes could be a key, a password or only a fingerprint. Take out what is a secret before you post, and the rows right above and below that belong to it:",
            "  lines 4 to 7: a4:b1:c2:a4:b1:c2:a4:b1...", "  lines 9 to 10: a4:b1:c2:a4:b1:c2:a4:b1..."])

    def test_the_bytes_of_a_dump_are_hidden_with_its_text_or_named(self):
        """Real output of xxd, hexdump and od for made-up values. The list is shared with the Go CLI's TestTheBytesOfADumpAreHiddenOrNamed."""
        for case in json.loads((HERE / "fixtures" / "issue-bytes.json").read_text(encoding="utf-8")):
            with self.subTest(case["what"]):
                got = export_issue.mask(case["text"])
                self.assertEqual(got, case["text"] if case["masked"] is True else case["masked"])
                self.assertEqual([item["lines"] for item in export_issue.issue_left.rows_left(got)], case["rows"])

    def test_a_word_hidden_at_one_place_is_named_at_the_other(self):
        """A plain word is not hidden everywhere: postgres is also the name of the image. A list of words is not taken for a phrase."""
        packages = "curl make wget nano tree gawk grep patch sudo zip unzip rsync"
        with tempfile.TemporaryDirectory() as tmp:
            run_dir, lay = _issue_run(tmp, [_ask("ASK-001", "Login fails", "E-001", "E-002", "E-003")], [
                _tool("E-001", "docker run -e POSTGRES_PASSWORD=postgres -e MYSQL_PASSWORD=my_secret_pw db", "", True), _tool("E-002", f"apt-get install -y {packages} && psql -U postgres", "", True),
                _tool("E-003", "DB_PASSWORD=butterfly ./app; echo '<password>tigermoon</password>'", "no butterfly, no tigermoon, no my_secret_pw", True)])
            text, summary = export_issue.ask_issue(run_dir, "ASK-001", home=lay["home"])
        self.assertIn(f"apt-get install -y {packages} && psql -U postgres", text)
        self.assertEqual([item["word"] for item in summary["could_be_secret"]], ["postgres", "my_secret_pw", packages, "tigermoon", "butterfly"])

    def test_no_part_of_a_hidden_value_stands_in_silence(self):
        """A key in groups is hidden whole or its rest is named, and a plain word that was hidden in any form is named where
        it stands again. The list is shared with the Go CLI's TestNoPartOfAHiddenValueStandsInSilence; {C} stands
        for curl, {V} and {U} for a password in base64, as the file must pass the secret scan."""
        encoded = [base64.b64encode(word).decode() for word in (b"tigermoon", b"app:tigermoon")]
        text = (HERE / "fixtures" / "issue-words-again.json").read_text(encoding="utf-8")
        for case in json.loads(text.replace("{C}", "curl").replace("{V}", encoded[0]).replace("{U}", encoded[1])):
            with tempfile.TemporaryDirectory() as tmp:
                run_dir, lay = _issue_run(tmp, [{**_ask("ASK-001", "Login fails", "E-001"), "how_observed": case["prose"]}], [_tool("E-001", case["command"], case["output"], True)])
                text, summary = export_issue.ask_issue(run_dir, "ASK-001", home=lay["home"])
            self.assertEqual([item["word"] for item in summary["could_be_secret"]], case["named"], case["command"])
            self.assertEqual([piece for piece in case["gone"] if piece in text.partition("\n\n# ")[2]], [], case["output"])

    def test_the_log_of_an_install_pushes_no_word_out(self):
        """The list is shared with the Go CLI's TestTheLogOfAnInstallPushesNoWordOut."""
        left = export_issue.issue_left
        got = left.words_left(LONG_LOG)
        self.assertEqual([item["word"] for item in got[:3]], ["Welcome@123", "dragon22", "app:shop-dev-2024!"])
        self.assertEqual({item.get("crowd", 0) for item in got[3:]}, {1})
        self.assertEqual(left.told(got, "ASK-001-issue.md"), LONG_LOG_TOLD)
        self.assertEqual(left.whole(got, "ASK-001-issue.md").split("\n")[2:6], ["line 1: Welcome@123", "line 1: dragon22", "line 10: app:shop-dev-2024!", "line 5: libfont10"])
        # The one that is unlike the others of its crowd comes first.
        got = left.words_left("x\n" + "\n".join(f"web{n} = {'dragon22' if n == 30 else f'webnode{n}'}" for n in range(10, 40)))
        self.assertEqual((got[0]["word"], got[0].get("crowd")), ("dragon22", 1))
        # A log that somebody pasted is not typed by hand.
        got = left.words_left("```text\n" + "\n".join(f"{n}ae{n}bb8f010b8e {'X' * n}" for n in range(10, 22)) + "\n```\nOutput:\n\n```text\nas dragon22\n```")
        self.assertEqual(got[0]["word"], "dragon22")

    def test_the_whole_list_is_written_beside_a_text_with_many_words(self):
        with tempfile.TemporaryDirectory() as tmp:
            run_dir, dest = Path(tmp) / "x-r1", Path(tmp) / "share"
            run_dir.mkdir()
            def export(words, force):
                (run_dir / "asks.json").write_text(json.dumps({"asks": [{"id": "ASK-001", "title": "x", "how_observed": words}]}), encoding="utf-8")
                return export_issue.export_ask_issue(run_dir, dest, "ASK-001", home=tmp, force=force)["files"]
            self.assertEqual(export("It took Welcome@123.", False), ["ASK-001-issue.md"])
            many = " ".join(f"Falcon{n}" for n in range(10, 32))
            self.assertEqual(export(many, True), ["ASK-001-issue.md", "ASK-001-words.txt"])
            self.assertIn(": Falcon31\n", (dest / "ASK-001-words.txt").read_text(encoding="utf-8"))
            (dest / "ASK-001-issue.md").unlink()
            with self.assertRaisesRegex(export_issue.ExportError, "ASK-001-words.txt exists; pass --force"):
                export(many, False)
            self.assertFalse((dest / "ASK-001-issue.md").exists())
            export("It took Welcome@123.", True)   # the list of the export before does not stay
            self.assertNotIn("Falcon", (dest / "ASK-001-words.txt").read_text(encoding="utf-8"))

    def test_the_middle_of_a_very_long_text_is_left_out_before_the_mask(self):
        got = export_issue.shorten("a b" * 30000)
        self.assertLess(len(got), 41000)
        self.assertRegex(got, r"\n\[\.\.\. [0-9]+ characters cut by ajx \.\.\.\]\n")
        # A line of the tail whose name went with the middle is not shown.
        got = export_issue.shorten("é " * 6000 + "password:\n" + "x" * 9990 + "\nend of it\nlast\n")
        self.assertTrue(got.endswith(" characters cut by ajx ...]\nlast\n"), got[-60:])
        self.assertEqual(export_issue.shorten("curl -u 'bob:hunt... [7 more chars]"), "curl -u '... [15 more chars]")

    def test_a_uuid_keeps_its_last_group(self):
        for text in ("request id 123e4567-e89b-12d3-a456-426614174000 failed",
                     "X-Request-Id: 00000000-0000-4000-8000-123456789012", "trace=ABCDEF01-2345-6789-ABCD-123456789012."):
            self.assertEqual(export_issue.mask(text), text)
        self.assertEqual(export_issue.mask("id 123456789012 and a456-426614174000"),
                         "id <account removed> and a456-<account removed>")

    def test_cut_never_splits_a_marker(self):
        got = export_issue.cut(export_issue.mask("é" * 190 + " token=FakeTok123 trailing"))
        self.assertTrue(got.startswith("é" * 190 + " token=<secret removed> [... "), got[-80:])

    def test_span_never_splits_a_marker(self):
        got = export_issue.span(export_issue.mask("é" * 189 + " password=FakePw1"))
        self.assertIn("password=<secret removed>", got)

    def test_a_dest_that_is_a_file_is_refused(self):
        with tempfile.TemporaryDirectory() as tmp:
            d, lay = _issue_run(tmp, [_ask("ASK-001", "One")], [])
            (d.parent / "a-file").write_text("x")
            with self.assertRaisesRegex(export.ExportError, "/a-file is not a directory$"):
                export_issue.export_ask_issue(d, d.parent / "a-file", "ASK-001", home=lay["home"], force=True)

    def test_long_unbroken_text_is_masked_in_linear_time(self):
        import time

        def cpu(text):  # not the clock: other programs on the machine do not count
            start = time.process_time()
            export_issue.mask(text)
            return time.process_time() - start

        for text in ("x" * 200000, "-" * 200000, "token" * 40000, "a.b" * 60000 + "@", "ab://" * 40000, "\\" * 200000,
                     "ey" + "Jaaaaaaaa" * 20000, "user" * 50000, "-u" * 150000,
                     ("://" + ":" * 199) * 1485, "-----BEGIN " * 20000, "auth=\"" * 30000, "a@b" * 60000,
                     " login" * 30000, "login: " + "ab_" * 190 + "\n" + "password: x " + "aa_" * 40000, "mysql " * 30000, "sshpass -p" * 20000, " -p" * 60000, "hf_" * 60000,
                     "echo " * 4000, "echo x" * 3000 + "|", '","' * 7000, 'login","' * 2500, '\\"' * 10000,
                     "--password\"," * 1600, "login <<<" * 2200, "docker login\",\"" * 700, "stdin<<" * 3000,
                     "sshpass\",\"-P" * 1600, "printf %s " * 2000, "-key" * 5000, "echo '" * 3300,
                     " -sudo" * 8000, "sudo\t-x" * 6000, "stdin<<A\n" * 2000, "login <<EOF\nx\n" * 1500,
                     "sshpass\",\"-P\",\"" * 2500, "sudo  -p" * 5000, " -psudo  -S" * 4000, "-Sxsshpasssudo " * 3000,
                     "<<A login " * 2000, "token\",\"value\":" * 3000, "echo a | " * 1000, "key: \\\n" * 5000,
                     "a|b\necho" + " " * 20000, "echo a |" + " " * 20000, "a|echo a" + " " * 20000,
                     "sudo -S id <<-E\n" * 99 + "\\t" * 20000 + "x", "-key: a" * 5000, "--token \\\"" * 4000, "token\", \"a\": {" * 3000,
                     "redis-cli " * 4000, "redis-cli -a \\\"" * 3000, "redis-cli " + "a " * 15000, "\"mongosh\",\"-p\"," * 3000,
                     "docker login -p " * 3000, "-u \"a:b" * 6000, "curl -" + "s" * 15000, "redis-cli " + "\\" * 15000, "redis-cli\\\\\\n" * 3000, "mongosh =\\''" * 2500,
                     "redis-cli a\\'b'c " * 2500, 'redis-cli", a\\\\"' * 2500, "\\\\\"\"mongosh -a " * 1500, "mysql -e '\\''x'\\'' " * 2500,
                     "mysql -e '\\''x " * 13400, "password,a\n" * 18000, "| password | a |\n" * 11000, "secret  a\n" * 20000, "value: a\n" * 20000,
                     "password: {\n" * 15000, "a password b " * 15000, "<password>x</" * 15000, "a:b@c " * 30000, "kind: secret\ndata:\n" * 10000,
                     "SG." * 60000, "0a0a-" * 40000, " login <secret removed>" * 8000):
            took = cpu(text)
            self.assertLess(took, 60, text[:40])  # the slowest takes about 13 seconds on a slow Mac
            if took > 1 and len(text) >= 100000:  # growth of a long text: 4 when linear, 16 when not
                self.assertLess(took / cpu(text[:len(text) // 4]), 9, text[:40])

    def test_deeply_nested_state_file_is_a_warning_not_a_traceback(self):
        with tempfile.TemporaryDirectory() as tmp:
            d, lay = _issue_run(tmp, [_ask("ASK-001", "One")], [])
            (d / "state.json").write_text('{"x":' + "[" * 200000 + "]" * 200000 + "}")
            _, summary = export_issue.ask_issue(d, "ASK-001", home=lay["home"])
        self.assertEqual(summary["warnings"], ["state.json is unreadable; the worker's directories were not relabeled"])


class PlainExportUnchangedTest(unittest.TestCase):
    def test_plain_export_bytes_are_unchanged(self):
        """The three files of an export without the new flags keep the bytes the code before this
        change wrote for the same synthetic run (hashes recorded from main at 1ac6cf1, with the stop reason the runner writes)."""
        lay = _layout("/srv/fixed")
        with tempfile.TemporaryDirectory() as tmp:
            d = _run_dir(Path(tmp) / "out", lay)
            (d / "asks.json").write_text('{"asks": [{"id": "ASK-001", "title": "x"}]}')
            (d / "events.jsonl").write_text("{}\n")
            dest = Path(tmp) / "share"
            summary = export.export_run(d, dest, home=lay["home"])
            got = {p.name: hashlib.sha256(unmark_page(p.read_text(encoding="utf-8")).encode()).hexdigest() for p in dest.iterdir()}
        self.assertEqual(got, {"report.html": "cadaaa7ece43272766ce977932f9551532390d614f63682eff14df02298104bb",
                               "journey.html": "0d33497e1f58641ca9f15b3f0b58b5999887a37d3e6f71e0a5dd65bf31b1fd54",
                               "asks.md": "cfc3eeafc2d3af6f892369a38c4f4bd8fd7b635d8f44ab6d07cb9bf4fff87e16"})
        self.assertEqual(summary["replacements"], {"/agent-home/.config/harness": 3, "/agent-home/.cache": 1, "/workspace": 5,
                                                   "/agent-home": 1, "/agent-home/attempt": 1, "/agent-home/attempts": 0, "~": 2})
        self.assertEqual(summary["warnings"], [])


class ExportAskCliTest(unittest.TestCase):
    def test_issue_export_over_the_bundled_example(self):
        with tempfile.TemporaryDirectory() as tmp:
            out = Path(tmp) / "matrix"
            shutil.copytree(EXAMPLE, out)
            base = ["export", str(out), "--run", "baseline-codex-r1"]
            code, stdout, stderr = _run_cli(base + ["--ask", "ask-001", "--format", "issue"])
            self.assertEqual(code, 0, stderr)
            share = out / "share" / "baseline-codex-r1"
            self.assertEqual(stdout.splitlines()[0], str(share / "ASK-001-issue.md"))
            self.assertIn("masked by pattern: 0 values (this does not mean that the text holds no secret)\n", stderr)
            self.assertIn("AJX names no word in ASK-001-issue.md. That proves nothing.\nRead ASK-001-issue.md once, from top to bottom, before you post it: AJX cannot know every secret", stderr)
            self.assertEqual([p.name for p in share.iterdir()], ["ASK-001-issue.md"])
            code, _, stderr = _run_cli(base + ["--ask", "ASK-001", "--format", "issue"])
            self.assertEqual(code, 1)
            self.assertIn("/ASK-001-issue.md exists; pass --force to overwrite it", stderr)
            asks = out / "runs" / "baseline-codex-r1" / "asks.json"
            asks.write_text(asks.read_text(encoding="utf-8").replace('"how_observed": "', '"how_observed": "It took Falcon2019! and ', 1), encoding="utf-8")
            code, _, stderr = _run_cli(base + ["--ask", "ASK-001", "--format", "issue", "--force"])
            self.assertEqual(code, 0)
            self.assertRegex(stderr, "Still in ASK-001-issue.md, .*post:\n  line [0-9]+: Falcon2019!\n")
            for args, want in (
                    (["--ask", "ASK-001"], "export: --ask needs --format issue\n"),
                    (["--format", "issue"], "export: --format issue needs --ask with an ask id such as ASK-001\n"),
                    (["--ask", "ASK-001", "--format", "html"], "export: --format takes issue, not 'html'\n"),
                    (["--format", ""], "export: --format takes issue, not ''\n"),
                    (["--ask", "../x", "--format", "issue"], "export: --ask takes an ask id such as ASK-001, not '../x'\n"),
                    (["--ask", "", "--format", "issue"], "export: --ask takes an ask id such as ASK-001, not ''\n"),
                    (["--ask", "ASK-099", "--format", "issue"],
                     "export: ask ASK-099 not found in baseline-codex-r1; asks: ASK-001, ASK-002, ASK-003\n")):
                self.assertEqual(_run_cli(base + args), (1, "", want), args)


if __name__ == "__main__":
    unittest.main()
