"""Odd text from an agent never costs the report: half an emoji, bytes that are no UTF-8, NUL, U+2028. The text is
the Go CLI's, which has U+FFFD for each half and each such byte."""

import json
import sys
import tempfile
import unittest
from pathlib import Path

import _guard  # noqa: F401, E402  (no test starts a real agent program)

sys.path.insert(0, str(Path(__file__).resolve().parents[1] / "lib"))

from ajx import console, evidence, plugins, render, reporter, util  # noqa: E402

BAD = "\ufffd"
SEPARATORS = "a\u2028b\u2029c\u0085d"


class OddTextTest(unittest.TestCase):
    def setUp(self):
        folder = tempfile.TemporaryDirectory()
        self.addCleanup(folder.cleanup)
        self.dir = Path(folder.name)

    def test_half_an_emoji_becomes_the_replacement_character(self):
        for text, want in ((r'"\ud83d"', BAD), (r'"\ude00 x"', BAD + " x"), (r'"\ud83d\ude00"', "\U0001f600"),
                           (r'"\uD83D\ud83d\uDE00"', BAD + "\U0001f600"), (r'"\ud83dA"', BAD + "A"),
                           (r'"\\ud83d"', r"\ud83d"), (r'"\\\ud83d"', "\\" + BAD), (r'{"\ud83d": ["\udfff"]}', {BAD: [BAD]}),
                           (r'"\u0041\n\u00e9"', "A\n\u00e9")):
            with self.subTest(text):
                self.assertEqual(util.loads(text), want)

    def test_each_byte_that_is_no_utf8_becomes_one(self):
        self.assertEqual(util.decode(b"a\xffb\xe2\x82c\xed\xa0\xbdd\xc3\xa9"), "a" + BAD + "b" + BAD * 2 + "c" + BAD * 3 + "d\u00e9")

    def test_records_are_split_at_line_ends_only(self):
        path = self.dir / "x.jsonl"
        path.write_bytes(json.dumps({"a": SEPARATORS}, ensure_ascii=False).encode() + b'\r\n\n{"b": "\xff"}\n')
        self.assertEqual(util.read_jsonl(path), [{"a": SEPARATORS}, {"b": BAD}])

    def test_a_file_name_that_is_no_utf8_does_not_stop_a_record(self):
        util.write_json(self.dir / "verify.json", {"detail": "made x\udcff.txt"})   # as os.listdir() gives it
        self.assertEqual(util.read_json(self.dir / "verify.json"), {"detail": "made x" + BAD + ".txt"})

    def test_the_capture_has_the_same_text(self):
        lines = r"b'one \xff\xe2\x82 two\n' + b'cut \xf0\x9f' + b'\x98\x80 \x00 ' + '\u2028\u0085'.encode() + b'\nlast \xf0\x9f'"
        util.run_streaming([sys.executable, "-I", "-c", f"import sys; sys.stdout.buffer.write({lines})"], self.dir,
                           self.dir / "out.jsonl", self.dir / "err.txt", 30)
        self.assertEqual([r["line"] for r in util.read_jsonl(self.dir / "out.jsonl")],
                         ["one " + BAD * 3 + " two", "cut \U0001f600 \0 \u2028\u0085", "last " + BAD * 2])

    def test_a_run_keeps_its_telemetry_and_its_pages(self):
        """The whole way: stream, telemetry, digest, account, asks, pages, console."""
        said = r"odd \ud83d \u0000 " + "\u2028\u2029\u0085 end"
        rows = [r'{"type": "message", "role": "assistant", "content": "%s"}' % said, '{"type": "result", "status": "success"}']
        (self.dir / "execute.raw.jsonl").write_text("".join(json.dumps({"at": "2026-01-01T00:00:00.000Z", "line": r}) + "\n" for r in rows),
                                                    encoding="utf-8")
        tel = plugins.get("harness", "gemini-cli")().normalize({"run_dir": self.dir, "cell": {}, "state": {}}, "execute")
        evidence.assign_ids(tel)
        self.assertEqual(tel["final_text"], "odd " + BAD + " \0 \u2028\u2029\u0085 end")
        util.write_json(self.dir / "telemetry.execute.json", tel)
        digest = evidence.build_digest({"trial": {}}, {"harness": "h", "config": "clean"}, {"execute": {}}, tel, {}, {})
        (self.dir / "digest.md").write_text(digest, encoding="utf-8")
        (self.dir / "journey.md").write_text("# Journey: x\n\n" + tel["final_text"], encoding="utf-8")
        ask = {**{k: "x" for k in reporter.ASK_REQUIRED}, "how_observed": "@"}
        answer = json.dumps({"asks": [ask]}).replace("@", r"\ud83d")   # a reporter's answer as text
        sent = []
        self.addCleanup(setattr, reporter, "_reporter_call", reporter._reporter_call)
        reporter._reporter_call = lambda spec, run_dir, stage, prompt, schema: sent.append(prompt) or {
            "proc": {}, "structured": None, "text": answer}
        reporter.extract({"trial": {"product": "p"}}, self.dir)
        self.assertNotIn("\0", sent[0])   # no command line takes it
        self.assertEqual(util.read_json(self.dir / "asks.json")["asks"][0]["how_observed"], BAD)
        util.write_json(self.dir / "run.json", {"product": {"name": "p", "version": "1"}, "run_id": "a-r1", "agent": {
            "harness_name": "h", "harness_version": "1", "model_id": "m", "model_requested": "m"}, "task_outcome_verified": "succeeded",
            "verification_scope": "1/1", "journey_provenance": "self", "limitations": [],
            "evidence": {"usage_coverage": "x", "tool_call_coverage": "y", "timestamp_coverage": "z"}})
        render.run_report(self.dir)
        for name in ("report.html", "pretty-journey.html", "asks.md"):
            self.assertIn("odd " + BAD if name != "asks.md" else BAD, (self.dir / name).read_text(encoding="utf-8"), name)
        self.assertEqual(console.read_json(self.dir / "run.json")["task_outcome_declared"], tel["final_text"])


if __name__ == "__main__":
    unittest.main()
