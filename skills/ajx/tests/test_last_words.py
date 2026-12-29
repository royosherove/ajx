"""The end of what an agent said reaches the pages and the reporter: it is where "NOT DONE" stands."""

import json
import sys
import tempfile
import unittest
from pathlib import Path

import _guard  # noqa: F401, E402  (no test starts a real agent program)

sys.path.insert(0, str(Path(__file__).resolve().parents[1] / "lib"))

from ajx import console, evidence, export, given, plugins, render, report_ui, reporter, runner  # noqa: E402
from ajx.base import text_event  # noqa: E402
from ajx.builtin.generic import Declarative  # noqa: E402

END = "NOT DONE: the deploy step failed"
LONG = "\n".join(f"- Step {i}: made resource {i} and read the answer" for i in range(80)) + "\n\n" + END   # over 3,000


def digest(tel):
    return evidence.build_digest({"trial": {}}, {"harness": "h", "config": "clean"}, {"execute": {}},
                                 {"events": [], **tel}, {}, {}, include_verification=False)


class LastWordsTest(unittest.TestCase):
    def setUp(self):
        folder = tempfile.TemporaryDirectory()
        self.addCleanup(folder.cleanup)
        self.dir = Path(folder.name)

    def normalize(self, harness, stage, lines):
        (self.dir / f"{stage}.raw.jsonl").write_text("".join(
            json.dumps({"at": "2026-01-01T00:00:00.000Z", "line": x if isinstance(x, str) else json.dumps(x)}) + "\n"
            for x in lines), encoding="utf-8")
        return harness.normalize({"run_dir": self.dir, "cell": {"id": "a", "config": "user"}, "state": {}}, stage)

    def test_stream_adapters_keep_the_message_and_the_journey_whole(self):
        journey = "# Journey: x\n\n" + LONG
        streams = {
            "gemini-cli": lambda text: [{"type": "init", "session_id": "s"}] + [
                {"type": "message", "role": "assistant", "content": text[i:i + 50]} for i in range(0, len(text), 50)] + [
                {"type": "result", "status": "success"}],
            "cursor-agent": lambda text: [{"type": "assistant", "message": {"content": [{"type": "text", "text": text}]}},
                                          {"type": "result", "subtype": "success", "result": "\n"}]}
        for name, stream in streams.items():
            with self.subTest(name):
                harness = plugins.get("harness", name)()
                self.assertEqual(self.normalize(harness, "execute", stream(LONG))["final_text"], LONG)
                tel = self.normalize(harness, "narrate", stream(journey))
                self.assertEqual(tel["final_text"], journey)
                self.assertIsNone(runner.narration_rejection(tel["final_text"], tel))

    def test_an_account_made_of_cut_text_events_is_not_self_narrated(self):
        event = text_event("# Journey: x\n\n" + LONG, None)   # what an adapter of a plugin may hand on
        self.assertEqual(runner.narration_rejection(event["text"], {"events": [event]}), "cut_short")
        whole = "# Journey: x\n\n" + LONG
        self.assertIsNone(runner.narration_rejection(whole, {"events": [event]}))
        quoting = "# Journey: x\n\n" + "detail " * 60 + "\n\nThe tool printed: abc... [300 more chars]"   # the agent's own words
        self.assertIsNone(runner.narration_rejection(quoting, {"events": [text_event(quoting, None)]}))

    def test_a_line_end_after_the_last_tool_call_is_not_the_last_word(self):
        gemini = [{"type": "message", "role": "assistant", "content": END}, {"type": "tool_use", "tool_id": "t", "tool_name": "x"},
                  {"type": "message", "role": "assistant", "content": "\n"}, {"type": "result", "status": "success"}]
        self.assertEqual(self.normalize(plugins.get("harness", "gemini-cli")(), "execute", gemini)["final_text"], END)

        def chunk(text):
            return {"type": "sessionUpdate", "data": {"update": {"sessionUpdate": "agent_message_chunk", "content": {"text": text}}}}
        kiro = [chunk(END), {"type": "sessionUpdate", "data": {"update": {"sessionUpdate": "tool_call", "toolCallId": "t"}}},
                chunk("\n"), {"type": "runFinished", "data": {"stopReason": "end_turn", "finalText": "x" * 50_000}}]
        tel = self.normalize(plugins.get("harness", "kiro-cli")(), "execute", kiro)
        self.assertEqual(tel["final_text"], END)
        self.assertLess(len(digest({**tel, "events": []})), 5000)   # kiro's own copy of all messages is not in it

    def test_plain_output_keeps_its_end_and_counts_what_came_before(self):
        harnesses = [plugins.get("harness", "copilot-cli")(), Declarative("mine", {"execute": ["mine"]})]
        for harness in harnesses:
            with self.subTest(harness.name):
                tel = self.normalize(harness, "execute", [f"line {i}" for i in range(2004)] + [END])
                self.assertTrue(tel["final_text"].startswith("line 5\n") and tel["final_text"].endswith(END))
                self.assertEqual(tel["final_text_lines_before"], 5)
                self.assertIn("5 earlier lines are only in execute.raw.jsonl", digest(tel))
                self.assertNotIn("final_text_lines_before", self.normalize(harness, "execute", ["log", END]))
        tel = self.normalize(harnesses[1], "narrate", [f"line {i}" for i in range(3000)])
        self.assertTrue(tel["final_text"].startswith("line 0\n"))

    def test_verbatim_stands_only_over_a_whole_message(self):
        self.assertIn("(verbatim declared outcome)", digest({"final_text": LONG}))
        for text in ("x" * 30_000_000 + END, "ok\n" * 1_000_000 + END, LONG * 3):
            cut = digest({"final_text": text})
            self.assertNotIn("verbatim", cut)
            self.assertIn("characters left out here by ajx", cut)
            self.assertIn(END + "\n```", cut)
            self.assertLess(len(cut), 8000)
            self.assertLess(cut.count("\n"), 300)

    def test_both_ends_says_exactly_what_is_left_out(self):
        self.assertEqual(evidence.both_ends("a" * 10, 10), "a" * 10)
        self.assertIn("aaaaa\n\n(... 3 characters left out here by ajx; here ...)\n\nbbbbb",
                      evidence.both_ends("a" * 5 + "ccc" + "b" * 5, 10, whole="; here"))
        self.assertEqual(evidence.both_ends("1\n2\n3\n4\n5", 100, 4), "1\n2\n\n(... 3 characters left out here by ajx ...)\n\n4\n5")

    def test_the_report_shows_the_end_and_links_to_the_whole(self):
        run = {}
        render.declare(run, self.dir, {"final_text": LONG})
        self.assertEqual({**run, "final_message_sha256": 0}, {"task_outcome_declared": LONG, "final_message_sha256": 0})
        self.assertIn(END, report_ui.declared_outcome(run))
        text = LONG * 3
        render.declare(run, self.dir, {"final_text": text, "final_text_lines_before": 7})
        page = report_ui.declared_outcome(run)
        self.assertIn(END + "</div>", page)
        self.assertIn('<a href="final-message.txt">', page)
        self.assertIn("printed 7 lines before this text", page)
        self.assertEqual((self.dir / "final-message.txt").read_text(encoding="utf-8"), text + "\n")
        render.declare(run, self.dir, {"final_text": "Done."})   # a later one replaces the old text
        self.assertEqual({**run, "final_message_sha256": 0}, {"task_outcome_declared": "Done.", "final_message_sha256": 0})
        self.assertEqual((self.dir / "final-message.txt").read_text(encoding="utf-8"), "Done.\n")
        render.declare(run, self.dir, {"final_text": text})
        render.declare(run, self.dir, {"final_text": ""})
        self.assertEqual({**run, "final_message_sha256": 0}, {"task_outcome_declared": None, "final_message_sha256": 0})
        self.assertEqual((self.dir / "final-message.txt").read_text(encoding="utf-8"), "")
        run = {"task_outcome_declared": "Done."}
        render.declare(run, self.dir, {"events": []})   # the telemetry is gone: the record stays
        self.assertEqual(run, {"task_outcome_declared": "Done."})

    def test_a_very_long_account_is_bounded_on_the_page_and_in_the_prompt(self):
        journey = "# Journey: x\n\n" + "I read a line.\n\n" * 200_000 + END
        page = report_ui.journey_body({}, {}, {"events": []}, {}, journey)
        self.assertIn(END, page)
        self.assertIn('<a href="journey.md">journey.md</a>', page)
        self.assertLess(len(page), 400_000)
        self.assertNotIn("This account is very long", report_ui.journey_body({}, {}, {"events": []}, {}, "# Journey: x\n\n" + LONG))
        (self.dir / "journey.md").write_text(journey, encoding="utf-8")
        (self.dir / "digest.md").write_text("", encoding="utf-8")
        sent = []
        self.addCleanup(setattr, reporter, "_reporter_call", reporter._reporter_call)
        reporter._reporter_call = lambda spec, run_dir, stage, prompt, schema: sent.append(prompt) or {
            "proc": {}, "structured": {"asks": []}, "text": ""}
        self.assertTrue(reporter.extract({"trial": {"product": "p"}}, self.dir)["proc"]["journey_cut"])
        self.assertIn(END, sent[0])
        self.assertLess(len(sent[0]), 80_000)

    def test_an_export_keeps_the_words_and_drops_only_the_link(self):
        html = '<ul><li>See <a href="journey.md">the account</a>. NOT DONE</li><li><a href="verify.json">Checks</a></li></ul>'
        self.assertEqual(export.rewrite_html_links(html), "<ul><li>See the account. NOT DONE</li></ul>")
        self.assertEqual(export.rewrite_markdown_links("- [all](execute.raw.jsonl)\n- [run](run.json)\n"), "- all\n")
        self.assertEqual(export.rewrite_html_links('<p><a href="final-message.txt">final-message.txt</a>.</p>'), "<p>final-message.txt.</p>")

    def test_the_console_shows_how_the_text_ends(self):
        text = console._ends(LONG, 400)
        self.assertTrue(text.startswith("- Step 0") and text.endswith(END) and "[\u2026]" in text)
        self.assertEqual(len(text), 400)
        self.assertEqual(console._ends("short", 400), "short")
        spec = {"path": str(self.dir / "trial.toml"), "trial": {"output_dir": str(self.dir)}}
        error = given.worker_error(given.Outside(spec, print, self.dir), None, {"final_text": LONG})
        self.assertTrue(error.endswith(END) and len(error) == 300, error)
        self.assertEqual(console._execution_uncached(None, self.dir, {"execute": {"exit_code": 1, "error_text": error}})["error"], error)


if __name__ == "__main__":
    unittest.main()
