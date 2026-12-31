"""Offline tests: adapters against synthetic fixtures, spec validation, evidence math, rendering,
and a full lifecycle with a fake harness (no LLM calls)."""

import contextlib
import hashlib
import io
import json
import os
import re
import shutil
import signal
import subprocess
import sys
import tempfile
import threading
import time
import unittest
from pathlib import Path
from unittest import mock

HERE = Path(__file__).resolve().parent
sys.path.insert(0, str(HERE.parent / "lib"))

import _guard  # noqa: E402
import _testenv  # noqa: F401, E402  (own HOME, TMPDIR and sign-in variables)
from ajx import base, console, envcheck, evidence, leftover, mdlite, plugins, render, runner, spec as specmod, unrun_setup, worker_owner  # noqa: E402
from ajx.base import Harness, empty_telemetry, tool_event, text_event, finish_tool, unchecked_probe  # noqa: E402
from ajx.util import now, read_json, write_json  # noqa: E402

FIX = HERE / "fixtures"

# The suite is offline: _guard shadows `aws` and every agent program for every test.
for _var in ("CLAUDE_CODE_USE_BEDROCK", "CLAUDE_CODE_USE_VERTEX", "CLAUDE_CODE_USE_FOUNDRY"):
    os.environ.pop(_var, None)


def _cli():
    import importlib.util
    from importlib.machinery import SourceFileLoader
    path = str(HERE.parent / "bin" / "ajx")
    spec_ = importlib.util.spec_from_file_location("ajx_cli", path, loader=SourceFileLoader("ajx_cli", path))
    cli = importlib.util.module_from_spec(spec_)
    spec_.loader.exec_module(cli)
    return cli


def _run_cli(argv):
    out = io.StringIO()
    with contextlib.redirect_stdout(out), contextlib.redirect_stderr(io.StringIO()):
        code = _cli().main(argv)
    return code, out.getvalue()


def _signed_in_agents(tmp):
    """A folder of fakes for PATH: doctor asks each agent whether it is signed in, and a docker whether it answers."""
    agents = tmp / "signed-in"
    agents.mkdir()
    for name, answer in (("claude", 'echo \'{"loggedIn": true}\''), ("codex", "echo Logged in using ChatGPT"), ("docker", "true")):
        (agents / name).write_text(f'#!/bin/sh\n[ "$1" = --version ] && echo "codex 2.1.330 (Claude Code)" || {answer}\n')
        (agents / name).chmod(0o755)
    return agents


def _fake_shell(tmp, name="zsh", exports="export AJX_T_SHELLVAR=from-rc"):
    """A shell whose startup file sets a variable, like a ~/.zshenv export, then behaves as sh."""
    path = Path(tmp) / "bin" / name
    path.parent.mkdir(exist_ok=True)
    path.write_text(f'#!/bin/sh\n{exports}\nexec /bin/sh "$@"\n')
    path.chmod(0o755)
    return str(path)


def _ctx(tmp, cell, stage_state, config_dir=""):
    run_dir = Path(tmp) / "run"
    run_dir.mkdir(exist_ok=True)
    return {"spec": {"trial": {"max_budget_usd": None}}, "cell": cell, "run_dir": run_dir, "workspace": Path(tmp),
            "config_dir": config_dir, "state": stage_state, "env": {}, "unset_env": [], "timeout": 10,
            "prompt_text": "x", "runner": plugins.get("runner", "local")(), "auth": None}


class ClaudeAdapterTest(unittest.TestCase):
    def test_normalize_reconciles_tokens_and_tools(self):
        with tempfile.TemporaryDirectory() as tmp:
            cell = {"id": "c", "harness": "claude-code", "config": "clean", "model": "haiku"}
            ctx = _ctx(tmp, cell, {"execute": {"session_id": "00000000-0000-4000-8000-000000000001",
                                               "config_isolated": True}}, config_dir=tmp)
            shutil.copy(FIX / "claude-stream.jsonl", ctx["run_dir"] / "execute.raw.jsonl")
            proj = Path(tmp) / "projects" / "-private-tmp-x"
            proj.mkdir(parents=True)
            shutil.copy(FIX / "claude-transcript.jsonl", proj / "00000000-0000-4000-8000-000000000001.jsonl")
            # raw capture is a run_streaming file: wrap fixture lines
            lines = (FIX / "claude-stream.jsonl").read_text().splitlines()
            (ctx["run_dir"] / "execute.raw.jsonl").write_text(
                "\n".join(json.dumps({"at": now(), "line": l}) for l in lines) + "\n")
            tel = plugins.get("harness", "claude-code")().normalize(ctx, "execute")
        self.assertEqual(tel["usage_status"], "complete")
        self.assertEqual(tel["expected_output_tokens"], 131)
        self.assertEqual(sum(u["output_tokens"] for u in tel["usage"]), 131)
        self.assertEqual(tel["tool_status"], "complete")
        self.assertEqual(tel["expected_tool_calls"], 1)
        tools = [e for e in tel["events"] if e["kind"] == "tool"]
        self.assertEqual(tools[0]["name"], "Bash")
        self.assertIn("echo hi", tools[0]["input"])
        self.assertFalse(tools[0]["is_error"])
        self.assertIn("hi", tools[0]["output"])
        self.assertEqual(tel["final_text"], "It printed `hi`.")
        self.assertIn("haiku", tel["model_ids"][0])
        self.assertEqual(tel["harness_reported"]["cost_note"], "harness-computed estimate; not billed money")


class ClaudeNarrateReconciliationTest(unittest.TestCase):
    def test_forked_narrate_transcript_counts_only_new_messages(self):
        """A --fork-session transcript repeats the task's messages (same ids); narrate telemetry must
        exclude them so reporter tokens never leak into the task's count and vice versa."""
        with tempfile.TemporaryDirectory() as tmp:
            cell = {"id": "c", "harness": "claude-code", "config": "clean", "model": "haiku"}
            rows = [json.loads(l) for l in (FIX / "claude-transcript.jsonl").read_text().splitlines()]
            task_ids = [r["message"]["id"] for r in rows if r.get("type") == "assistant"]
            new = {"type": "assistant", "timestamp": "2026-01-01T00:05:00.000Z", "message": {
                "id": "msg_new_narration", "model": "claude-haiku", "usage": {"output_tokens": 1197},
                "content": [{"type": "text", "text": "# Journey: x\n" + "y" * 300}]}}
            ctx = _ctx(tmp, cell, {"execute": {"session_id": "orig", "config_isolated": True},
                                   "narrate": {"session_id": "forked"}}, config_dir=tmp)
            proj = Path(tmp) / "projects" / "-slug"
            proj.mkdir(parents=True)
            (proj / "forked.jsonl").write_text("\n".join(json.dumps(r) for r in rows + [new]) + "\n")
            result = {"type": "result", "subtype": "success", "result": new["message"]["content"][0]["text"],
                      "usage": {"output_tokens": 1197}, "modelUsage": {}}
            (ctx["run_dir"] / "narrate.raw.jsonl").write_text(json.dumps({"at": now(), "line": json.dumps(result)}) + "\n")
            tel = plugins.get("harness", "claude-code")().normalize(ctx, "narrate", exclude_message_ids=task_ids)
        self.assertEqual([u["id"] for u in tel["usage"]], ["msg_new_narration"])
        self.assertEqual(tel["usage_status"], "complete")
        self.assertEqual(tel["expected_output_tokens"], 1197)
        self.assertEqual([e["kind"] for e in tel["events"]], ["text"])  # the task's tool calls are not re-counted
        self.assertTrue(tel["final_text"].startswith("# Journey"))


class KiroAdapterTest(unittest.TestCase):
    def test_normalize_acp_stream(self):
        with tempfile.TemporaryDirectory() as tmp:
            cell = {"id": "k", "harness": "kiro-cli", "config": "clean", "model": "claude-haiku-4.5"}
            ctx = _ctx(tmp, cell, {"execute": {}})
            lines = (FIX / "kiro-stream.jsonl").read_text().splitlines()
            (ctx["run_dir"] / "execute.raw.jsonl").write_text(
                "\n".join(json.dumps({"at": now(), "line": l}) for l in lines) + "\n")
            tel = plugins.get("harness", "kiro-cli")().normalize(ctx, "execute")
        self.assertEqual(tel["session_id"], "00000000-0000-4000-8000-000000000002")
        self.assertEqual(tel["usage_status"], "unavailable")
        self.assertEqual(tel["tool_status"], "partial")
        tools = [e for e in tel["events"] if e["kind"] == "tool"]
        self.assertEqual(len(tools), 1)
        self.assertEqual(tools[0]["name"], "shell")
        self.assertFalse(tools[0]["is_error"])
        self.assertEqual(tel["final_text"], "It printed `hi` to stdout.")
        self.assertEqual(tel["harness_reported"]["final_text_concatenated"], "It printed `hi` to stdout.")
        self.assertGreater(tel["harness_reported"]["credits"], 0.04)
        self.assertEqual(tel["stop_reason"], "end_turn")


class SpecTest(unittest.TestCase):
    def _write(self, tmp, extra=""):
        (Path(tmp) / "task-prompt.md").write_text("do the thing\n")
        (Path(tmp) / "trial.toml").write_text(f'''
[trial]
id = "t1"
product = "p"
[task]
prompt_file = "task-prompt.md"
[[cells]]
id = "a"
harness = "claude-code"
{extra}
''')
        return Path(tmp) / "trial.toml"

    def test_load_and_plan(self):
        with tempfile.TemporaryDirectory() as tmp:
            spec = specmod.load(self._write(tmp, '[[cells]]\nid = "b"\nharness = "kiro-cli"\n[trial.x]\n'))
            self.assertEqual(len(spec["cells"]), 2)
            self.assertEqual(len(spec["task"]["prompt_sha256"]), 64)
            spec["trial"]["repetitions"] = 2
            plan = specmod.run_plan(spec)
            self.assertEqual([r for _, r in plan], [1, 1, 2, 2])

    def test_rejects_unknown_harness_and_bad_auth(self):
        with tempfile.TemporaryDirectory() as tmp:
            with self.assertRaises(specmod.SpecError):
                specmod.load(self._write(tmp, '[[cells]]\nid = "b"\nharness = "nope"\n'))
            with self.assertRaises(specmod.SpecError):
                specmod.load(self._write(tmp, '[[cells]]\nid = "b"\nharness = "claude-code"\nauth = "openai-api"\n'))

    def test_declarative_adapter_and_auth_profile(self):
        with tempfile.TemporaryDirectory() as tmp:
            os.environ["AJX_TEST_KEY"] = "sekret"
            spec = specmod.load(self._write(tmp, '''
[adapters.mytool]
execute = ["mytool", "run", "{prompt}"]
[auth.gw]
type = "env"
env = { MY_KEY = "${AJX_TEST_KEY}" }
[[cells]]
id = "d"
harness = "mytool"
auth = "gw"
'''))
            cell = spec["cells"][1]
            auth = specmod.auth_for(spec, cell)
            self.assertEqual(auth.env(), {"MY_KEY": "sekret"})
            self.assertEqual(auth.describe()["env_names"], ["MY_KEY"])
            h = specmod.harness_for(spec, "mytool")
            self.assertEqual(h.name, "mytool")
            self.assertFalse(h.can_resume)


class EvidenceTest(unittest.TestCase):
    def _tel(self):
        tel = empty_telemetry(usage_status="complete", expected_output_tokens=30, tool_status="complete",
                              expected_tool_calls=2)
        t1 = tool_event("a", "Bash", {"command": "ls"}, "2026-01-01T00:00:01Z", "m1")
        finish_tool(t1, "2026-01-01T00:00:03Z", True, "boom")
        t2 = tool_event("b", "Bash", {"command": "ls -a"}, "2026-01-01T00:00:10Z", "m2")
        finish_tool(t2, "2026-01-01T00:00:11Z", False, "ok")
        tel["events"] = [text_event("hello", "2026-01-01T00:00:00Z", "m0"), t1, t2]
        tel["usage"] = [{"id": "m0", "at": "2026-01-01T00:00:00Z", "output_tokens": 10},
                        {"id": "m1", "at": "2026-01-01T00:00:01Z", "output_tokens": 5},
                        {"id": "m2", "at": "2026-01-01T00:00:10Z", "output_tokens": 15}]
        tel["message_ids"] = ["m0", "m1", "m2"]
        return evidence.assign_ids(tel)

    def test_ids_costs_and_retries(self):
        tel = self._tel()
        self.assertEqual([e["eid"] for e in tel["events"]], ["E-001", "E-002", "E-003"])
        asks = [{"id": "ASK-001", "event_refs": ["E-002", "E-003", "E-999"]}, {"id": "ASK-002", "event_refs": ["E-003"]}]
        evidence.ask_costs(asks, tel)
        m = asks[0]["measured"]
        self.assertEqual(m["tool_calls"], 2)
        self.assertEqual(m["failed_tool_calls"], 1)
        self.assertEqual(m["output_tokens"], 20)
        self.assertEqual(m["span_seconds"], 10.0)
        self.assertEqual(m["shared_events"], ["E-003"])
        self.assertEqual(asks[0]["invalid_refs"], ["E-999"])
        state = {"execute": {"started_at": "2026-01-01T00:00:00Z", "stopped_at": "2026-01-01T00:00:20Z", "stop_reason": "exit"}}
        s = evidence.task_summary(state, tel)
        self.assertEqual(s["retries_after_error"], 1)
        self.assertEqual(s["elapsed_seconds"], 20.0)
        self.assertEqual(s["output_tokens"], 30)

    def test_isolation_scan(self):
        tel = self._tel()
        tel["events"].append(evidence.assign_ids({"events": [tool_event("c", "Read", {"file_path": "/tmp/example-home/.claude/skills/ajx/SKILL.md"}, "2026-01-01T00:00:12Z")]})["events"][0])
        spec = {"trial": {"output_dir": "/out", "workspace_root": "/tmp"}, "path": "/trial/trial.toml"}
        flags = evidence.isolation_scan(tel, spec, {"paths": {"workspace": "/tmp/abc123def"}})
        self.assertEqual(len(flags), 1)
        self.assertIn("skills dir", flags[0]["reasons"])

    def test_isolation_scan_ignores_own_paths_containing_ajx(self):
        tel = evidence.assign_ids({"events": [tool_event("c", "shell", {"command": "ls", "cwd": "/tmp/ajx-ws/abc123def"}, "2026-01-01T00:00:12Z")]})
        spec = {"trial": {"output_dir": "/out", "workspace_root": "/tmp/ajx-ws"}, "path": "/trial/trial.toml"}
        self.assertEqual(evidence.isolation_scan(tel, spec, {"paths": {"workspace": "/tmp/ajx-ws/abc123def"}}), [])

    def test_measure_run_reconciles_phases(self):
        with tempfile.TemporaryDirectory() as tmp:
            tel = self._tel()
            write_json(Path(tmp) / "telemetry.execute.json", tel)
            state = {"execute": {"started_at": "2026-01-01T00:00:00Z", "stopped_at": "2026-01-01T00:00:20Z", "stop_reason": "exit"},
                     "narrate": {"started_at": "2026-01-01T00:01:00Z", "stopped_at": "2026-01-01T00:02:00Z",
                                 "reconstruction": True, "output_tokens": 500}}
            write_json(Path(tmp) / "verify.json", {"window": {"start": "2026-01-01T00:00:30Z", "end": "2026-01-01T00:00:40Z"}})
            out = evidence.measure_run({"trial": {}}, {}, tmp, state)
            self.assertIsNone(out["measurement_error"], out["measurement_error"])
            self.assertEqual(out["schema_version"], 1)
            sessions = {s["id"]: s for s in out["phase_measurements"]["sessions"]}
            self.assertEqual(sessions["execute"]["output_tokens"], 30)
            self.assertEqual(sessions["execute"]["tool_calls"], 2)
            self.assertEqual(sessions["execute"]["phases"][0]["scope"], "task")
            self.assertEqual(sessions["narrate"]["usage_status"], "partial")
            self.assertEqual(sessions["verify"]["phases"][0]["scope"], "verification")


class MdliteTest(unittest.TestCase):
    def test_render_escapes_and_tables(self):
        html = mdlite.render("# T\n\n| a | b |\n|---|---|\n| 1 | <x> |\n\n- `c` **b** [l](http://x)\n\n```sh\necho <hi>\n```")
        self.assertIn("<table>", html)
        self.assertIn("&lt;x&gt;", html)
        self.assertIn("<code>c</code>", html)
        self.assertIn('<a href="http://x">l</a>', html)
        self.assertIn("echo &lt;hi&gt;", html)

    def test_blank_lines_between_items_keep_one_list(self):
        for text, want in {
            "1. a\n\n2. b\n\n\n3. c": "<ol><li>a</li><li>b</li><li>c</li></ol>",
            "- a\n\n- b": "<ul><li>a</li><li>b</li></ul>",
            "1. a\n\n- b": "<ol><li>a</li></ol>\n<ul><li>b</li></ul>",
            "1. a\n\ntext\n\n2. b": "<ol><li>a</li></ol>\n<p>text</p>\n<ol><li>b</li></ol>",
            "1. a\n\n## H\n\n2. b": '<ol><li>a</li></ol>\n<h2 id="h">H</h2>\n<ol><li>b</li></ol>',
            "1. a\n\n": "<ol><li>a</li></ol>",
            "1. a\n\n   more\n\n2. b": "<ol><li>a</li></ol>\n<p>more</p>\n<ol><li>b</li></ol>",
        }.items():
            self.assertEqual(mdlite.render(text), want, text)


class FakeHarness(Harness):
    """Deterministic harness: writes a file, emits two events, supports narrate."""
    plugin_name = "fake"
    binary = "true"
    can_resume = True
    clean_supported = True
    verified_live = True

    def plan(self, ctx):
        return {"session_id": "fake-sid"}

    def execute(self, ctx):
        (ctx["workspace"] / "made.txt").write_text("hello")
        proc = self.run(ctx, ["sh", "-c", "echo fake-run; sleep 0.2; echo done"], "execute")
        proc.update(session_id="fake-sid")
        return proc

    def narrate(self, ctx, prompt):
        text = ("# Journey: fake\n\n## Outcome I declared\nI made the file.\n\n## What I asked for first\n- nothing\n\n"
                "## Chronological account\n1. I ran the command [E-001]. It printed done [E-002].\n" + "x" * 200)
        proc = self.run(ctx, ["sh", "-c", f"printf %s {json.dumps(text)}"], "narrate", timeout=10)
        proc.update(session_id="fake-sid", tools_disabled=True)
        return proc

    def normalize(self, ctx, stage, exclude_message_ids=()):
        from ajx.util import read_jsonl
        rows = read_jsonl(ctx["run_dir"] / f"{stage}.raw.jsonl")
        tel = empty_telemetry(session_id="fake-sid", model_ids=["fake-1"], usage_status="complete",
                              expected_output_tokens=7, tool_status="complete", expected_tool_calls=1,
                              timestamp_source="arrival")
        if stage == "execute":
            t = tool_event("t1", "shell", {"command": "echo fake-run"}, rows[0]["at"], "m1")
            finish_tool(t, rows[-1]["at"], False, "done")
            tel["events"] = [t, text_event("I made the file.", rows[-1]["at"], "m2")]
            tel["usage"] = [{"id": "m1", "at": rows[0]["at"], "output_tokens": 3}, {"id": "m2", "at": rows[-1]["at"], "output_tokens": 4}]
            tel["message_ids"] = ["m1", "m2"]
            tel["final_text"] = "I made the file."
            tel["stop_reason"] = "success"
        else:
            tel["final_text"] = "\n".join(r["line"] for r in rows)
            tel["usage_status"], tel["tool_status"] = "unavailable", "unavailable"
        return tel


plugins.register("harness", "fake")(FakeHarness)


class LifecycleTest(unittest.TestCase):
    def test_full_run_without_llm(self):
        with tempfile.TemporaryDirectory() as tmp:
            tmp = Path(tmp)
            (tmp / "task-prompt.md").write_text("make a file\n")
            (tmp / "trial.toml").write_text(f'''
[trial]
id = "fake-trial"
product = "fakeprod"
workspace_root = "{tmp}/ws"
product_version_cmd = "echo v1.2.3"
[task]
prompt_file = "task-prompt.md"
[[setup]]
run = "echo setup > setup.marker"
[[verify]]
name = "file made"
type = "file_exists"
path = "made.txt"
contains = "hello"
[[verify]]
name = "shell check fails"
run = "test -f nope.txt"
[[teardown]]
run = "echo torn-$AJX_RUN_TOKEN"
[[cells]]
id = "f"
harness = "fake"
''')
            spec = specmod.load(tmp / "trial.toml")
            # stub the extract stage (reporter LLM) with a deterministic register
            run = runner.Run(spec, spec["cells"][0], 1, lambda m: None)

            def fake_extract():
                tel = read_json(run.run_dir / "telemetry.execute.json")
                asks = [{"id": "ASK-001", "title": "Say more", "requested_behavior": "print progress", "evidence_status": "observed_friction",
                         "how_observed": "I ran it", "consequence": "waited", "event_refs": ["E-001"], "journey_anchors": [],
                         "labels": ["Wait"], "priority_rationale": "one slow call", "modeled_saving": None, "verification": "rerun", "workaround": None}]
                evidence.ask_costs(asks, tel)
                write_json(run.run_dir / "asks.json", {"asks": asks, "journey_errata": [], "strengths": [], "gates": [], "no_obstacles_observed": False, "extraction_status": "ok", "extractor": {}})
                run.state["extract"] = {"started_at": now(), "stopped_at": now(), "output_tokens": 50}
            run.stage_extract = fake_extract
            state = run.go()
            statuses = {k: v["status"] for k, v in state["stages"].items()}
            self.assertTrue(all(v == "done" for v in statuses.values()), statuses)
            rd = run.run_dir
            verify = read_json(rd / "verify.json")
            self.assertEqual((verify["passed"], verify["total"], verify["outcome"]), (1, 2, "partial"))
            self.assertIn("torn-" + state["run_token"], read_json(rd / "teardown.json")[0]["stdout"])
            env = read_json(rd / "environment.json")
            self.assertEqual(env["product_version_before"], "v1.2.3")
            runj = read_json(rd / "run.json")
            self.assertEqual(runj["stages"], statuses)
            self.assertEqual(runj["task_outcome_verified"], "partial")
            self.assertEqual(runj["task_outcome_declared"], "I made the file.")
            self.assertIsNone(runj["report_instructions_visible_during_task"])
            self.assertTrue(runj["journey_provenance"].startswith("self-narrated"))
            self.assertEqual(runj["review_status"], "ready")
            self.assertIn("ASK-001", (rd / "asks.md").read_text())
            # the recorded argv never contains the prompt or auth values
            self.assertNotIn("make a file", json.dumps(state["execute"]["argv"]))
            self.assertTrue((rd / "report.html").exists())
            meas = read_json(rd / "measurements.json")
            self.assertIsNone(meas["measurement_error"], meas["measurement_error"])
            self.assertEqual(meas["task_summary"]["output_tokens"], 7)
            # archive moved the workspace under the run dir and nothing is left in workspace_root
            self.assertTrue((rd / "workspace" / "made.txt").exists())
            self.assertEqual([p for p in (tmp / "ws").iterdir()], [])
            # workspace path was unnamed (no cell/trial identifiers)
            self.assertNotIn("fake", Path(state["paths"]["workspace"]).name)
            # matrix report
            render.matrix_report(spec, synthesize=False, log=lambda m: None)
            out = Path(spec["trial"]["output_dir"])
            self.assertTrue((out / "index.html").exists())
            mx = read_json(out / "matrix.json")
            self.assertEqual(mx["runs"][0]["verified"], "partial")
            self.assertEqual(mx["runs"][0]["asks"], 1)
            self.assertIn("- product_versions: v1.2.3\n", (out / "matrix.md").read_text())

    def test_resume_skips_done_and_runs_pending_teardown(self):
        with tempfile.TemporaryDirectory() as tmp:
            tmp = Path(tmp)
            (tmp / "task-prompt.md").write_text("x\n")
            (tmp / "trial.toml").write_text(f'''
[trial]
id = "t"
product = "p"
workspace_root = "{tmp}/ws"
[task]
prompt_file = "task-prompt.md"
[[teardown]]
run = "echo td"
[[cells]]
id = "f"
harness = "fake"
''')
            spec = specmod.load(tmp / "trial.toml")
            run = runner.Run(spec, spec["cells"][0], 1, lambda m: None)
            run.go(stages=["prepare", "execute"])
            self.assertEqual(run.state["stages"]["execute"]["status"], "done")
            self.assertNotIn("teardown", run.state["stages"])
            run2 = runner.Run(spec, spec["cells"][0], 1, lambda m: None)
            run2.go(stages=["verify"])
            self.assertEqual(run2.state["stages"]["teardown"]["status"], "done")
            self.assertEqual(run2.state["stages"]["verify"]["status"], "done")
            with self.assertRaisesRegex(specmod.SpecError, r"its \[\[teardown\]\] ran; they would now judge a world"):
                runner.Run(spec, spec["cells"][0], 1, lambda m: None).go(stages=["verify"])
            first = run2.state["stages"]["teardown"]["at"]
            run3 = runner.Run(spec, spec["cells"][0], 1, lambda m: None)
            run3.go(stages=["teardown"])  # explicit post-processing stage is redone, not skipped
            self.assertNotEqual(run3.state["stages"]["teardown"]["at"], first)
            exec_at = run3.state["stages"]["execute"]["at"]
            run4 = runner.Run(spec, spec["cells"][0], 1, lambda m: None)
            run4.go(stages=["execute"])  # a task is never re-run in place
            self.assertEqual(run4.state["stages"]["execute"]["at"], exec_at)


class FailurePathTest(unittest.TestCase):
    def _trial(self, tmp, cells_extra="", setup=""):
        (tmp / "task-prompt.md").write_text("x\n")
        (tmp / "trial.toml").write_text(f"""
[trial]
id = "t"
product = "p"
workspace_root = "{tmp}/ws"
[task]
prompt_file = "task-prompt.md"
{setup}
[[verify]]
name = "file made"
type = "file_exists"
path = "made.txt"
[[cells]]
id = "f"
harness = "fake"
{cells_extra}
""")
        return specmod.load(tmp / "trial.toml")

    def test_interrupted_execute_keeps_evidence_and_produces_artifacts_without_llm(self):
        with tempfile.TemporaryDirectory() as tmp:
            tmp = Path(tmp)
            spec = self._trial(tmp)
            run = runner.Run(spec, spec["cells"][0], 1, lambda m: None)
            run.go(stages=["prepare"])
            # simulate ajx dying mid-execute: planned session recorded, stage left "running"
            run.state["execute"] = {"session_id": "fake-sid", "started_at": now(), "stopped_at": None, "stop_reason": "running",
                                    "process_record": str(run.process_record)}
            run.mark("execute", "running")
            (run.run_dir / "execute.raw.jsonl").write_text(json.dumps({"at": now(), "line": "partial"}) + "\n")
            run2 = runner.Run(spec, spec["cells"][0], 1, lambda m: None)
            run2.stage_extract = lambda: write_json(run2.run_dir / "asks.json", {"asks": [], "journey_errata": [], "strengths": [], "gates": [], "no_obstacles_observed": True, "extraction_status": "ok", "extractor": {}})
            state = run2.go()
            self.assertEqual(state["stages"]["execute"]["status"], "interrupted")
            self.assertEqual(state["execute"]["stop_reason"], "interrupted")
            self.assertEqual(state["execute"]["session_id"], "fake-sid")
            for st in ("verify", "teardown", "normalize", "narrate", "measure", "render", "archive"):
                self.assertEqual(state["stages"][st]["status"], "done", st)
            runj = read_json(run2.run_dir / "run.json")
            self.assertEqual(runj["task_stop_reason"], "interrupted")
            self.assertEqual(runj["task_outcome_verified"], "failed")  # made.txt never created
            self.assertTrue((run2.run_dir / "journey.md").exists())
            self.assertIn("interrupted", " ".join(runj["limitations"]))

    def test_execute_error_yields_stub_artifacts_and_incomplete_status(self):
        with tempfile.TemporaryDirectory() as tmp:
            tmp = Path(tmp)
            spec = self._trial(tmp)
            run = runner.Run(spec, spec["cells"][0], 1, lambda m: None)
            def boom(ctx):
                raise RuntimeError("binary exploded")
            run.harness.execute = boom
            state = run.go()
            self.assertEqual(state["stages"]["execute"]["status"], "error")
            self.assertEqual(state["stages"]["teardown"]["status"], "done")
            self.assertEqual(state["journey_provenance"], "unavailable")
            asks = read_json(run.run_dir / "asks.json")
            self.assertTrue(asks["extraction_status"].startswith("skipped"))
            runj = read_json(run.run_dir / "run.json")
            self.assertEqual(runj["review_status"], "incomplete")
            self.assertIn("Extraction did not complete", (run.run_dir / "asks.md").read_text())
            self.assertEqual([p for p in (tmp / "ws").iterdir()], [])  # archived despite the failure

    def test_prepare_failure_archives_workspace(self):
        with tempfile.TemporaryDirectory() as tmp:
            tmp = Path(tmp)
            spec = self._trial(tmp, setup='[[setup]]\nrun = "exit 3"\n')
            run = runner.Run(spec, spec["cells"][0], 1, lambda m: None)
            state = run.go()
            self.assertEqual(state["stages"]["prepare"]["status"], "error")
            self.assertEqual([p for p in (tmp / "ws").iterdir()], [])
            self.assertTrue((run.run_dir / "workspace").exists())
            self.assertEqual(read_json(run.run_dir / "setup.json")[0]["exit_code"], 3)

    def _setup_trial(self, tmp, second, teardown, extra=""):
        """[[setup]]: one command that makes something, counts itself and says as the person can that a teardown may run, then `second`."""
        first = f"touch -t 0102030405 .; echo x >> {tmp}/setups; touch {tmp}/made-$AJX_RUN_TOKEN"
        return self._trial(tmp, setup=extra + "".join(f"[[{kind}]]\nrun = {json.dumps(cmd)}\ntimeout = 5\n" for kind, cmd in
                                                      (("setup", first), ("setup", second), ("teardown", teardown))))

    def _attempt(self, spec, logs=None, **options):
        run = runner.Run(spec, spec["cells"][0], 1, (logs if logs is not None else []).append)
        run.harness.execute = mock.Mock(side_effect=AssertionError("the worker must not start"))
        run.go(**options)
        return run

    def test_teardown_is_not_ok_while_a_stopped_command_runs(self):
        with tempfile.TemporaryDirectory() as tmp:
            tmp = Path(tmp)
            spec = self._setup_trial(tmp, "exit 3", "true")
            child = subprocess.Popen(["sleep", "60"])
            self.addCleanup(child.wait)
            self.addCleanup(child.kill)
            logs = []
            run = runner.Run(spec, spec["cells"][0], 1, logs.append)
            run.ctx()["stray"]({"pid": child.pid, "id": "", "name": "7 (deploy)"})
            run.go()
            self.assertEqual((run.state["teardown"]["status"], run.state["teardown"]["still_running"]), ("failed", ["7 (deploy)"]))
            self.assertIn("7 (deploy)", " ".join(logs))
            record = render.teardown_record(run.state, {"teardown": []})  # also for a trial without a teardown
            self.assertEqual(record["status"], "failed")
            self.assertIn("7 (deploy)", render.credential_limitations({}, {}, record, "redo")[0])
            code, out = _run_cli(["status", str(tmp / "trial.toml")])
            self.assertEqual(code, 1)
            self.assertIn("CLEANUP NOT CONFIRMED f-r1: a command that ajx stopped may still run and can still make things: 7 (deploy)", out)
            by_hand = runner.Run(spec, spec["cells"][0], 1, logs.append)
            by_hand.cleaned_by_hand = True
            by_hand.go(["teardown"])
            self.assertEqual((by_hand.state["teardown"]["status"], by_hand.state["teardown"]["still_running"]), ("failed", ["7 (deploy)"]))
            child.kill()
            child.wait()
            for _ in range(2):  # it could go on after the command had ended well: that command is owed, also when it left the trial
                other = runner.Run({**spec, "teardown": []}, spec["cells"][0], 1, logs.append)
                other.go(["teardown"])
                self.assertEqual((other.state["teardown"]["status"], other.state["teardown"]["owed"]), ("failed", ["true"]))
            again = runner.Run(spec, spec["cells"][0], 1, logs.append)
            again.go()
            self.assertEqual(again.state["teardown"]["status"], "ok")
            self.assertNotIn("still_running", again.state)

    def test_a_cut_docker_run_is_told_until_the_person_confirms(self):
        with tempfile.TemporaryDirectory() as tmp:
            spec = self._setup_trial(Path(tmp), "exit 3", "true")
            run = runner.Run(spec, spec["cells"][0], 1, [].append)
            run.ctx()["stray"]({"pid": 0, "id": "", "name": "a container of `docker run`"})
            run.go()
            self.assertEqual((run.state["teardown"]["status"], run.state["teardown"]["still_running"]), ("failed", ["a container of `docker run`"]))
            state = json.loads(json.dumps(run.state))
            state["teardown"]["status"], state["stages"]["teardown"]["status"] = "unfinished", "running"
            self.assertIn("a container of `docker run` may still run", leftover.cleanup_owed(run.run_dir, state))
            killed = runner.Run(spec, spec["cells"][0], 1, [].append)   # in its cleanup: nobody was told
            killed.state["teardown"]["status"] = "unfinished"
            self.assertEqual(killed._strays(), ["a container of `docker run`"])
        for name, starts in (("setup", "For a fresh attempt"), ("preflight", "Then `ajx run <trial> --runs f-r1` starts it")):
            with self.subTest(name), tempfile.TemporaryDirectory() as tmp:
                begins = "exit 3" if name == "setup" else ": $AJX_RUN_TOKEN; exit 3"
                self._trial(Path(tmp), setup=f'[[{name}]]\nrun = "{begins}"\n[[teardown]]\nrun = "true"\n')
                spec = specmod.load(Path(tmp) / "trial.toml")

                def go(stages=None, by_hand=False):
                    run = runner.Run(spec, spec["cells"][0], 1, [].append)
                    run.cleaned_by_hand = by_hand
                    if not run.status("prepare"):
                        run.ctx()["stray"]({"pid": 0, "id": "", "name": "a container of `docker run`"})
                    run.go(stages)
                    return run.state
                for stages in (None, None, ["render"], ["teardown", "render"], ["teardown", "render"]):   # the one that cut it, then others
                    teardown = go(stages)["teardown"]
                    self.assertEqual((teardown["status"], teardown.get("still_running")), ("failed", ["a container of `docker run`"]), stages)
                way = leftover.why_not_started(spec, spec["cells"][0], 1)
                self.assertIn("`ajx run <trial> --runs f-r1 --stages teardown,render --cleaned-by-hand`", way)
                self.assertIn(starts, way)
                elsewhere = leftover.why_not_started({**spec, "_own_output_dir": "/x"}, spec["cells"][0], 1)
                self.assertEqual(elsewhere.count(" --runs "), elsewhere.count(" --output "))
                cut = runner.Run(spec, spec["cells"][0], 1, [].append)   # the cleanup itself was cut: the person who names it confirms it at once
                cut.state["teardown"]["status"] = "unfinished"
                cut.save()
                state = go(["teardown", "render"], by_hand=True)
                self.assertEqual((state["teardown"]["status"], state.get("still_running")), ("ok", None))

    def test_a_failed_teardown_runs_again_before_the_person_confirms(self):   # their word stands for the cut docker client only
        again = "`ajx run <trial> --runs f-r1 --stages teardown,render`"
        hand = again[:-1] + " --cleaned-by-hand`"
        for flag_alone in (True, False):
            with self.subTest(flag_alone=flag_alone), tempfile.TemporaryDirectory() as tmp:
                free = Path(tmp).resolve() / "free"
                self._trial(Path(tmp), setup=f'[[setup]]\nrun = "touch -t 0102030405 .; exit 3"\n[[teardown]]\nrun = "mkdir {tmp}/once"\n[[teardown]]\nrun = "test -e {free}"\n')
                spec, logs = specmod.load(Path(tmp) / "trial.toml"), []

                def go(stages=None, by_hand=False):
                    run = runner.Run(spec, spec["cells"][0], 1, logs.append)
                    run.cleaned_by_hand = by_hand
                    if not run.status("prepare"):
                        run.ctx()["stray"]({"pid": 0, "id": "", "name": "a container of `docker run`"})
                    run.go(stages)
                    return run.state

                def way(state):
                    return render.cleanup_way(state, leftover.cleanup_command(state, "f-r1"))
                said = way(go())
                self.assertLess(said.index(again), said.index(hand))
                self.assertIn("no teardown runs then", said)
                self.assertIn(said, "\n".join(logs))
                if flag_alone:
                    for _ in range(2):   # typed twice
                        teardown = go(["teardown", "render"], True)["teardown"]
                        self.assertEqual((teardown["status"], teardown["not_run"]), ("ok", [f"test -e {free}"]))
                        spec["teardown"] = []   # out of the trial file since: it is still not run
                    self.assertIn("was not run again", "\n".join(logs))
                    continue
                free.touch()
                said = way(go(["teardown", "render"]))
                self.assertNotIn(again, said)
                self.assertIn(hand, said)
                self.assertIn("failed when it was repeated", said)
                later = runner.Run(spec, spec["cells"][0], 1, logs.append)   # prepared again: a preflight can have made something since
                later.state["stages"]["prepare"] = {"status": "interrupted", "at": runner.now()}
                del later.state["teardown"]
                self.assertEqual(len(later._not_ended_well()), 2)
                teardown = go(["teardown", "render"], True)["teardown"]
                self.assertEqual((teardown["status"], teardown.get("not_run")), ("ok", None))

    def test_the_person_confirms_also_with_an_environment(self):   # its preflight was cut before anything was set up
        with tempfile.TemporaryDirectory() as tmp:
            self._trial(Path(tmp), 'environment = "e"\nauth = "z"', '[auth.z]\ntype = "env"\nenv = { ZZ = "1" }\n[environments.e]\nbackend = "local"\n[[teardown]]\nrun = "true"\n')
            spec = specmod.load(Path(tmp) / "trial.toml")
            for of in ("", "exec box", "looks"):
                run = runner.Run(spec, spec["cells"][0], 1, [].append)
                run.state["stages"] = {"prepare": {"status": "interrupted"}}
                run.state.update(still_running=[{"pid": 0, "id": "", "of": of, "name": "it"}], teardown={"status": "failed", "still_running": ["it"]})
                run.save()
                run = runner.Run(spec, spec["cells"][0], 1, [].append)
                run.cleaned_by_hand = True
                run.go(["teardown", "release", "render", "archive"])
                self.assertEqual(run.state["teardown"]["status"], "ok", of)

    def test_a_stop_while_docker_is_asked_forgets_nothing(self):
        with tempfile.TemporaryDirectory() as tmp:
            spec = self._setup_trial(Path(tmp), "true", "true")
            run = runner.Run(spec, spec["cells"][0], 1, [].append)
            run.state["still_running"] = [{"pid": 0, "id": "", "of": "compose:", "name": "it"}]
            with mock.patch.object(runner.compose_left, "containers", side_effect=KeyboardInterrupt), self.assertRaises(KeyboardInterrupt):
                run._strays()
            self.assertEqual(len(run.state["still_running"]), 1)

    def test_a_cut_compose_is_gone_only_when_docker_showed_it_before(self):
        with tempfile.TemporaryDirectory() as tmp:
            tmp = Path(tmp)
            spec = self._setup_trial(tmp, "true", "true")
            run = runner.Run(spec, spec["cells"][0], 1, [].append)
            run.go(["prepare"])
            mine = f"echo '1f2e t-1 {Path(run.state['paths']['workspace']).name} /x'"
            with mock.patch.dict(os.environ, {"PATH": f"{tmp}{os.pathsep}{os.environ['PATH']}"}):
                for name, before, after, told in (("silent", "exit 1", "exit 1", 1), ("shown, then gone", mine, "true", 0), ("shown, then silent", mine, mine + "; exit 1", 1),
                                                  ("never shown", "true", "true", 0), ("another stack", "echo '1f2e t-1 other /x'", "true", 0), ("still there", mine, mine, 1), ("looks", mine, mine, 0)):
                    run.state["still_running"] = [{"pid": 0, "id": "", "of": "looks" if name == "looks" else "compose:", "name": "it"}]
                    for script, tells, known in ((before, 1, []), (after, told, ["it"])):   # known: the cleanup before told it
                        (tmp / "docker").write_text(f"#!/bin/sh\n{script}\n")
                        (tmp / "docker").chmod(0o755)
                        run.docker_silent, run.docker_took, run._told = False, 0, known
                        self.assertEqual(len(run._strays()), tells, name)

    @unittest.skipUnless(sys.platform.startswith("linux"), "ps gives no exact words, so no container is named")
    def test_a_worker_behind_docker_exec_is_told_until_its_container_was_ended(self):
        with tempfile.TemporaryDirectory() as tmp:
            tmp = Path(tmp)
            docker = tmp / "docker"
            docker.write_text(f"#!/bin/sh\ncase $1 in exec) sleep 60;; rm) touch {tmp}/gone;; ps) test -e {tmp}/gone || echo '1f2e box  ';; esac\nexit 0\n")
            docker.chmod(0o755)
            path = mock.patch.dict(os.environ, {"PATH": f"{tmp}{os.pathsep}{os.environ['PATH']}"})
            path.start()
            self.addCleanup(path.stop)

            def trial(teardown):
                self._trial(tmp, setup=f'[runner]\ntype = "wrapper"\nprefix = ["{docker}", "exec", "-i", "box"]\n[[teardown]]\nrun = "{teardown}"\n')
                path = tmp / "trial.toml"
                path.write_text(path.read_text().replace("[trial]\n", "[trial]\ntimeout_seconds = 1\n"))
                return specmod.load(path)

            def go(spec, stages, by_hand=False):
                run = runner.Run(spec, spec["cells"][0], 1, [].append)
                run.cleaned_by_hand = by_hand
                run.go(stages)
                return run
            spec, stages = trial("true"), ["prepare", "execute", "teardown"]
            self.assertEqual("\n".join(specmod.runner_warnings(spec, specmod.run_plan(spec))).count("starts the worker through docker"), 1)
            for step in (stages, ["teardown"]):   # a cleanup that ended well says nothing about a command in there
                state = go(spec, step).state
                self.assertEqual(state["teardown"]["status"], "failed", step)
                self.assertIn("a command inside the container box, whose `docker exec` was cut", state["teardown"]["still_running"][0])
            self.assertEqual(go(spec, ["teardown"], by_hand=True).state["teardown"]["status"], "ok")
            shutil.rmtree(spec["trial"]["output_dir"])
            state = go(trial("docker rm -f box"), stages).state   # docker says that it is gone
            self.assertEqual((state["teardown"]["status"], state.get("still_running") or []), ("ok", []))

    def test_a_repair_tells_what_the_workers_docker_left(self):
        with tempfile.TemporaryDirectory() as tmp:
            tmp = Path(tmp)
            docker = tmp / "docker"
            docker.write_text("#!/bin/sh\nsleep 60\nexit 0\n")
            docker.chmod(0o755)
            spec = self._setup_trial(tmp, "true", "true")
            run = runner.Run(spec, spec["cells"][0], 1, [].append)
            run.go(["prepare"])
            worker = worker_owner.OwnedWorker(run.process_record, [str(docker), "compose", "up"], tmp, None, subprocess.DEVNULL, subprocess.DEVNULL,
                                              subprocess.DEVNULL, own_docker=True)
            self.addCleanup(worker.stop)
            time.sleep(0.5)
            run.state["execute"] = {"process_record": str(run.process_record), "stop_reason": "running"}
            run.state["stages"]["execute"] = {"status": "interrupted"}
            run._end_worker()
            self.assertIn("a container of a `docker compose` command that was cut", run.state["still_running"][0]["name"])
            run.state.pop("still_running")   # as after --end-left-worker: only the launch record knows
            run.state.pop("worker_cleanup")
            self.assertIn("a container of a `docker compose` command that was cut", leftover.cleanup_owed(run.run_dir, run.state))

    def test_a_stopped_command_that_ends_during_the_teardown_leaves_it_in_doubt(self):
        with tempfile.TemporaryDirectory() as tmp:
            child = subprocess.Popen(["sleep", "60"])
            self.addCleanup(child.wait)
            self.addCleanup(child.kill)
            spec = self._setup_trial(Path(tmp), "exit 3", f"kill {child.pid} 2>/dev/null; sleep 0.3")
            run = runner.Run(spec, spec["cells"][0], 1, [].append)
            run.ctx()["stray"]({"pid": child.pid, "id": "", "name": "7 (deploy)"})
            run.go()
            self.assertEqual((run.state["teardown"]["status"], run.state["teardown"]["still_running"]), ("failed", ["7 (deploy)"]))
            child.wait()
            again = runner.Run(spec, spec["cells"][0], 1, [].append)
            again.go(["teardown"])
            self.assertEqual(again.state["teardown"]["status"], "ok")

    def test_failed_setup_is_torn_down_once_and_never_run_again(self):
        for label, second in (("fails", "exit 3"), ("hits its time limit", "sleep 30")):
            with self.subTest(label), tempfile.TemporaryDirectory() as tmp:
                tmp = Path(tmp)
                spec = self._setup_trial(tmp, second, f"echo x >> {tmp}/teardowns; rm -f {tmp}/made-*")
                spec["setup"][1]["timeout"] = 1
                run = self._attempt(spec)
                self.assertEqual((run.status("prepare"), run.status("teardown"), run.state["teardown"]["status"]),
                                 ("error", "done", "ok"))
                self.assertEqual(list(tmp.glob("made-*")), [])
                self.assertEqual(list((tmp / "ws").iterdir()), [])
                logs = []
                again = self._attempt(spec, logs)
                self.assertIn("an earlier run stopped after [[setup]] had begun", " ".join(logs))
                self.assertIn(f"or delete {again.run_dir}", " ".join(logs))
                self.assertIsNone(again.status("execute"))
                self.assertEqual([(tmp / name).read_text() for name in ("setups", "teardowns")], ["x\n", "x\n"])
                self.assertEqual(_run_cli(["status", str(tmp / "trial.toml")])[0], 1)
                view = console._run_view(spec, spec["trial"]["output_dir"], "f-r1", True, 0)
                self.assertEqual((view["never_ran"], view["complete"], view["teardown"]), (True, True, "ok"))

    def test_failed_teardown_after_a_failed_setup_is_named_and_retried_by_a_rerun(self):
        with tempfile.TemporaryDirectory() as tmp:
            tmp = Path(tmp)
            spec = self._setup_trial(tmp, "exit 3", f"test -f {tmp}/fixed && rm -f {tmp}/made-*")
            run = self._attempt(spec)
            self.assertEqual((run.state["teardown"]["status"], run.status("archive")), ("failed", "error"))
            self.assertTrue(Path(run.state["paths"]["workspace"]).is_dir())  # the retry needs it
            code, out = _run_cli(["status", str(tmp / "trial.toml")])
            self.assertEqual(code, 1)
            self.assertIn("CLEANUP NOT CONFIRMED f-r1: a teardown command failed or timed out", out)
            view = console._run_view(spec, spec["trial"]["output_dir"], "f-r1", True, 0)
            self.assertEqual((view["never_ran"], view["complete"]), (True, False))  # a resume retries the cleanup
            logs = []
            self._attempt(spec, logs)
            self.assertNotIn("or delete", " ".join(logs))  # the retry needs the folder
            (tmp / "fixed").touch()
            again = self._attempt(spec)
            self.assertEqual((again.state["teardown"]["status"], again.status("archive")), ("ok", "done"))
            self.assertEqual(list(tmp.glob("made-*")), [])
            self.assertEqual((tmp / "setups").read_text(), "x\n")

    def test_teardown_after_a_failed_setup_cut_by_a_stop_is_repeated_by_a_rerun(self):
        with tempfile.TemporaryDirectory() as tmp:
            tmp = Path(tmp)
            spec = self._setup_trial(tmp, "exit 3", f"rm -f {tmp}/made-*")
            run, logs = runner.Run(spec, spec["cells"][0], 1, lambda m: logs.append(m)), []
            real = run._command
            with mock.patch.object(run, "_command", side_effect=lambda cmd, ctx: real(cmd, ctx) if cmd in spec["setup"]
                                   else (_ for _ in ()).throw(KeyboardInterrupt("synthetic Ctrl-C"))):
                with self.assertRaises(KeyboardInterrupt):
                    run.go()
            self.assertEqual((run.status("teardown"), run.state["teardown"]["status"]), ("interrupted", "unfinished"))
            self.assertEqual(run.state["interruption_cleanup"]["steps"]["credentials"]["status"], "done")
            self.assertIn("a rerun repeats it", " ".join(logs))
            code, out = _run_cli(["status", str(tmp / "trial.toml")])
            self.assertEqual((code, "CLEANUP NOT CONFIRMED" in out), (1, True))
            again = self._attempt(spec)
            self.assertEqual((again.state["teardown"]["status"], again.status("archive")), ("ok", "done"))
            self.assertEqual(list(tmp.glob("made-*")), [])

    def test_ajx_killed_during_setup_tears_down_on_the_rerun(self):
        with tempfile.TemporaryDirectory() as tmp:
            tmp = Path(tmp)
            spec = self._setup_trial(tmp, "exit 3", f"rm -f {tmp}/made-*")
            run = runner.Run(spec, spec["cells"][0], 1, lambda m: None)
            real = run._command
            with mock.patch.object(run, "_command", side_effect=lambda cmd, ctx: real(cmd, ctx) if cmd is spec["setup"][0]
                                   else (_ for _ in ()).throw(SystemExit)):
                with self.assertRaises(SystemExit):
                    run.stage_prepare()  # nothing after it runs, as after kill -9
            state = read_json(run.state_path)
            state["stages"]["prepare"] = {"status": "running", "at": now()}
            write_json(run.state_path, state)
            again = self._attempt(spec)
            self.assertEqual((again.status("prepare"), again.state["teardown"]["status"]), ("interrupted", "ok"))
            self.assertEqual((list(tmp.glob("made-*")), list((tmp / "ws").iterdir())), ([], []))
            self.assertEqual((tmp / "setups").read_text(), "x\n")
            self.assertEqual(_run_cli(["status", str(tmp / "trial.toml")])[0], 1)

    def test_a_stop_in_the_look_after_a_setup_that_ended_well_counts_it(self):   # Go: TestAStopInTheLookAfterASetup
        for setups, ran in ((1, True), (2, False)):
            with self.subTest(setups=setups), tempfile.TemporaryDirectory() as tmp:
                self._trial(Path(tmp), setup='[[setup]]\nrun = "true"\n' * setups + f'[[teardown]]\nrun = "touch {tmp}/ran"\n')
                spec = specmod.load(Path(tmp) / "trial.toml")
                run, real, cut = runner.Run(spec, spec["cells"][0], 1, [].append), unrun_setup.Left.after, []

                def after(left):
                    if not cut:
                        cut.append(True)
                        raise KeyboardInterrupt("synthetic Ctrl-C")
                    real(left)
                with mock.patch.object(unrun_setup.Left, "after", after), self.assertRaises(KeyboardInterrupt):
                    run.go(None, True)
                self.assertEqual((Path(tmp, "ran").exists(), run.state["setups"]["ended"], (run.run_dir / "setup-left.json").exists()), (ran, 1, ran))
                self.assertTrue(ran or run.held_back["why"].startswith("[[setup]] 2 of 2 did not end well"), run.held_back)

    def test_teardown_asked_for_before_setup_does_not_answer_for_a_later_setup(self):
        with tempfile.TemporaryDirectory() as tmp:
            tmp = Path(tmp)
            spec = self._setup_trial(tmp, "exit 3", f"rm -f {tmp}/made-*",
                                     extra=f'[[preflight]]\nname = "p"\nrun = "touch -t 0102030405 .; test -f {tmp}/ready"\n')
            self._attempt(spec)
            again = _testenv.put_back(lambda: self._attempt(spec, stages=["teardown", "render"]))
            self.assertEqual(again.state["teardown"]["status"], "ok")
            self.assertEqual(self._attempt(spec).state["teardown"]["status"], "ok")  # no setup yet: its record stays
            (tmp / "ready").touch()
            run = self._attempt(spec)
            self.assertEqual((run.status("prepare"), run.state["teardown"]["status"]), ("error", "ok"))
            self.assertEqual(((tmp / "setups").read_text(), list(tmp.glob("made-*"))), ("x\n", []))

    def test_failed_prepare_before_any_setup_command_is_retried_without_teardown(self):
        with tempfile.TemporaryDirectory() as tmp:
            tmp = Path(tmp)
            spec = self._setup_trial(tmp, "true", f"echo x >> {tmp}/teardowns",
                                     extra=f'[[preflight]]\nname = "p"\nrun = "test -f {tmp}/ready"\n')
            run = self._attempt(spec)
            self.assertEqual((run.status("prepare"), run.status("teardown")), ("error", None))
            (tmp / "ready").touch()
            again = self._attempt(spec, stages=["measure"])  # not an execute request: only shows the state is untouched
            self.assertIsNone(again.status("teardown"))
            again = runner.Run(spec, spec["cells"][0], 1, lambda m: None)
            _stub_extract(again)
            again.go()
            self.assertEqual((again.status("execute"), again.state["teardown"]["status"]), ("done", "ok"))
            self.assertEqual([(tmp / name).read_text() for name in ("setups", "teardowns")], ["x\n", "x\n"])

    def test_demo_plugin_gives_a_second_attempt_a_valid_register(self):
        demo = Path(__file__).resolve().parent.parent / "examples" / "console-demo"
        with tempfile.TemporaryDirectory() as tmp:
            trial = Path(tmp).resolve() / "demo"
            shutil.copytree(demo, trial)
            text = (trial / "trial.toml").read_text()
            text = re.sub(r"(?m)^workspace_root = .*$", f'workspace_root = "{trial}/.ws"', text)
            (trial / "trial.toml").write_text(text.replace("[trial]\n", "[trial]\nrepetitions = 2\n", 1))
            cli = Path(__file__).resolve().parent.parent / "bin" / "ajx"
            done = subprocess.run([sys.executable, "-I", str(cli), "run", str(trial / "trial.toml")], capture_output=True,
                                  text=True, timeout=120, env={**os.environ, "AJX_DEMO_PACE": "0.01"})
            runs = sorted(trial.glob("ajx-reports/*/*/runs/*/asks.json"))
            self.assertEqual([read_json(path)["extraction_status"] for path in runs], ["ok", "ok"], done.stdout + done.stderr)


class SafetyTest(unittest.TestCase):
    def test_safe_argv_redacts_auth_values_and_prompt(self):
        from ajx.base import Auth
        auth = Auth({"env": {"MY_KEY": "supersecretvalue"}, "args": ["--token", "tok-abcdefgh"]})
        h = FakeHarness()
        argv = ["tool", "--token", "tok-abcdefgh", "--key", "supersecretvalue", "the prompt text", "-v"]
        out = h.safe_argv({"auth": auth}, argv, hide=("the prompt text",))
        self.assertEqual(out, ["tool", "--token", "<redacted>", "--key", "<redacted>", "<prompt>", "-v"])

    def test_safe_argv_hides_a_resolved_auth_value_in_every_spelling(self):
        from ajx.base import Auth
        env = {"AJX_T_SECRET": "CANARY.long+(1)", "AJX_T_DASH": "-CANARY-dash", "AJX_T_SHORT": "c4n"}
        auth = Auth({"env": {"MY_KEY": "${AJX_T_SECRET}", "URL": "https://u:${AJX_T_SHORT}@host"},
                     "args": ["--key=${AJX_T_SECRET}", "--key", "${AJX_T_SECRET}", "${AJX_T_DASH}", "--pin=${AJX_T_SHORT}"]})
        h = FakeHarness()
        argv = ["tool", "--key=CANARY.long+(1)", "--key", "CANARY.long+(1)", "-CANARY-dash", "--pin=c4n", "c4n",
                "sh -c 'tool --key CANARY.long+(1) CANARY.long+(1)'", "xCANARY.long+(1)x", "--pin", "c4n", "-e",
                "MY_KEY=CANARY.long+(1)", "https://u:c4n@host", "CANARYXlong+(1)", "c4nal", "the prompt text", "-v"]
        with mock.patch.dict(os.environ, env):
            out = h.safe_argv({"auth": auth}, argv, hide=("the prompt text",))
            self.assertEqual(out, [
                "tool", "--key=<redacted>", "--key", "<redacted>", "<redacted>", "--pin=<redacted>", "<redacted>",
                "sh -c 'tool --key <redacted> <redacted>'", "x<redacted>x", "--pin", "<redacted>", "-e",
                "MY_KEY=<redacted>", "<redacted>", "CANARYXlong+(1)", "c4nal", "<prompt>", "-v"])
            # No auth, or an auth with nothing resolved: the record is the argv.
            self.assertEqual(h.safe_argv({}, ["tool", "-v"]), ["tool", "-v"])
        # Short values joined into one argument of the profile, and a value that is not valid UTF-8.
        joined = Auth({"env": {"TYPED": "typed-long-value"}, "args": [
            "--auth=${AJX_T_USER}:${AJX_T_SHORT}", "--raw=${AJX_T_BYTES}", "--half=${AJX_T_UNSET}:${AJX_T_SHORT}",
            "--typed=typed-long-value${AJX_T_SHORT}"]})
        with mock.patch.dict(os.environ, {**env, "AJX_T_USER": "bob", "AJX_T_BYTES": "CANARY\udcff\udcfebytes"}):
            self.assertEqual(
                h.safe_argv({"auth": joined}, ["tool", "--auth=bob:c4n", "--raw=CANARY\udcff\udcfebytes",
                                               "xCANARY\udcff\udcfebytesx", "--half=:c4n", "--typed=typed-long-valuec4n"]),
                ["tool", "--auth=<redacted>:<redacted>", "--raw=<redacted>", "x<redacted>x",
                 "--half=<redacted>:<redacted>", "--typed=<redacted><redacted>"])

        class OwnAuth:  # a plugin's auth that keeps no conf, or a conf of its own kind
            conf = None

            def env(self):
                return {"TOKEN": "CANARY-own-plugin", "RAW": b"CANARY-as-bytes"}

            def extra_args(self):
                return ["--token", "CANARY-own-plugin"]
        for conf in (None, ["x"], "abc", {"env": ["x"], "args": "abc"}):
            OwnAuth.conf = conf
            self.assertEqual(h.safe_argv({"auth": OwnAuth()}, ["tool", "--token=CANARY-own-plugin"]),
                             ["tool", "--token=<redacted>"])
        with mock.patch.dict(os.environ, {**env, "AJX_T_SECRET": ""}):
            self.assertEqual(h.safe_argv({"auth": auth}, ["tool", "--key=", ""]), ["tool", "--key=", ""])

    def test_fill_leaves_literal_braces(self):
        from ajx.util import fill
        self.assertEqual(fill('{"json": true} {model} {nope}', {"model": "m1"}), '{"json": true} m1 {nope}')

    def test_auth_flags_unresolved_env_reference(self):
        from ajx.base import Auth
        os.environ.pop("AJX_DEFINITELY_UNSET", None)
        auth = Auth({"env": {"K": "${AJX_DEFINITELY_UNSET}"}})
        self.assertTrue(any("AJX_DEFINITELY_UNSET" in p for p in auth.problems()))

    def test_isolation_scan_scrubs_own_paths_before_needles(self):
        trial_dir = "/trials/t1"
        tel = evidence.assign_ids({"events": [tool_event("c", "shell", {"command": "ls", "cwd": f"{trial_dir}/ws/abc123def"}, "2026-01-01T00:00:12Z")]})
        spec = {"trial": {"output_dir": f"{trial_dir}/ajx-reports", "workspace_root": f"{trial_dir}/ws"}, "path": f"{trial_dir}/trial.toml"}
        self.assertEqual(evidence.isolation_scan(tel, spec, {"paths": {"workspace": f"{trial_dir}/ws/abc123def"}}), [])


class RenderTest(unittest.TestCase):
    def test_asks_table_escapes_pipes_and_reports_extraction_failure(self):
        run = {"product": {"name": "p", "version": "1"}, "run_id": "r1", "agent": {"harness_name": "h", "harness_version": "1", "model_id": "m", "model_requested": "m"},
               "task_outcome_verified": "failed", "verification_scope": "0/1", "journey_provenance": "self", "evidence": {"usage_coverage": "x", "tool_call_coverage": "y", "timestamp_coverage": "z"}, "limitations": []}
        asks = {"asks": [{"id": "ASK-001", "title": "a | b", "evidence_status": "verified_defect", "labels": [], "event_refs": ["E-001"], "journey_anchors": [],
                          "priority_rationale": "x|y", "how_observed": "o", "requested_behavior": "r", "consequence": "c", "verification": "v",
                          "measured": {"tool_calls": 1, "failed_tool_calls": 0, "span_seconds": 1.0, "output_tokens": None, "tool_seconds": 1.0, "shared_events": [], "basis": "b"}}],
                "extraction_status": "ok", "strengths": [], "gates": [], "journey_errata": [], "extractor": {}}
        md = render.asks_markdown(run, asks, {"events": []})
        self.assertIn("a \\| b", md)
        self.assertIn("x\\|y", md)
        md2 = render.asks_markdown(run, {**asks, "asks": [], "extraction_status": "failed: timeout"}, {"events": []})
        self.assertIn("Extraction did not complete", md2)
        self.assertNotIn("No obstacles observed", md2)

    def test_digest_is_bounded_for_long_tasks(self):
        events = []
        for i in range(500):
            e = tool_event(f"t{i}", "Bash", {"command": f"cmd {i}"}, f"2026-01-01T00:{i // 60:02d}:{i % 60:02d}Z", f"m{i}")
            finish_tool(e, f"2026-01-01T00:{i // 60:02d}:{i % 60:02d}Z", i == 250, "out")
            events.append(e)
        tel = evidence.assign_ids(empty_telemetry(events=events))
        shown = evidence.digest_events(tel["events"])
        self.assertLess(len(shown), 300)
        self.assertIn("E-251", [e.get("eid") for e in shown])  # the failed call in the middle survives
        self.assertEqual(sum(1 for e in shown if e.get("kind") == "omitted"), 1)
        digest = evidence.build_digest({"trial": {}}, {"harness": "fake", "config": "clean"}, {"execute": {"started_at": "2026-01-01T00:00:00Z", "stopped_at": "2026-01-01T00:09:00Z"}}, tel, {}, {})
        self.assertIn("routine events omitted", digest)


class ReviewRegressionTest(unittest.TestCase):
    """Cases from the independent review of the first build."""

    def test_gap_measured_from_end_of_running_tool(self):
        t = tool_event("a", "Bash", {"command": "npm install"}, "2026-01-01T00:00:00Z", "m1")
        finish_tool(t, "2026-01-01T00:01:30Z", False, "ok")  # ran 90 s
        tel = evidence.assign_ids(empty_telemetry(events=[t, text_event("done", "2026-01-01T00:01:31Z", "m2")]))
        s = evidence.task_summary({"execute": {}}, tel)
        self.assertEqual(s["gaps_over_60s"], [])  # the agent was not idle while the tool ran

    def test_narrator_digest_omits_verification(self):
        tel = evidence.assign_ids(empty_telemetry(events=[], final_text="```sh\necho hi\n```"))
        verify = {"checks": [{"passed": False, "name": "x", "type": "shell", "detail": "exit=1"}], "passed": 0, "total": 1, "outcome": "failed"}
        full = evidence.build_digest({"trial": {}}, {"harness": "h", "config": "clean"}, {"execute": {}}, tel, verify, {})
        narr = evidence.build_digest({"trial": {}}, {"harness": "h", "config": "clean"}, {"execute": {}}, tel, verify, {}, include_verification=False)
        self.assertIn("FAIL: x", full)
        self.assertNotIn("FAIL", narr)
        self.assertNotIn("verification", narr.lower())
        self.assertIn("````text", full)  # fence longer than the agent's own ``` block

    def test_errata_block_is_replaced_not_appended(self):
        from ajx import reporter
        with tempfile.TemporaryDirectory() as tmp:
            (Path(tmp) / "journey.md").write_text("# Journey\n\nbody\n")
            reporter.write_errata(tmp, [{"journey_claim": "a", "evidence": "b", "event_refs": ["E-001"]}])
            reporter.write_errata(tmp, [{"journey_claim": "c", "evidence": "d", "event_refs": []}])
            text = (Path(tmp) / "journey.md").read_text()
            self.assertEqual(text.count("Corrections added"), 1)
            self.assertIn("c -> evidence: d", text)
            self.assertNotIn("a -> evidence: b", text)
            self.assertTrue(text.startswith("# Journey\n\nbody"))

    def test_isolation_scan_ignores_tempfile_dirs_under_root(self):
        tel = evidence.assign_ids({"events": [tool_event("c", "Bash", {"command": "ls /tmp/tmpk3j2h1ab /tmp/0123456789"}, "2026-01-01T00:00:12Z")]})
        spec = {"trial": {"output_dir": "/out", "workspace_root": "/tmp"}, "path": "/trial/trial.toml"}
        flags = evidence.isolation_scan(tel, spec, {"paths": {"workspace": "/tmp/abcdef0123"}})
        self.assertEqual(len(flags), 1)
        self.assertEqual(flags[0]["reasons"], ["another run's workspace root entry"])  # only the 10-hex sibling

    def test_mdlite_neutralizes_javascript_links(self):
        html = mdlite.render("[x](javascript:alert(1)) [y](data:text/html,zz)")
        self.assertNotIn("javascript:", html)
        self.assertNotIn("data:", html)
        self.assertIn('href="#"', html)

    def test_lock_blocks_second_runner_and_tolerates_stale_lock(self):
        with tempfile.TemporaryDirectory() as tmp:
            lock = runner.acquire_lock(tmp)
            with self.assertRaises(runner.LockedError):
                runner.acquire_lock(tmp)
            runner.release_lock(lock)
            write_json(Path(tmp) / ".lock", {"pid": 2 ** 22 + 12345, "host": __import__("socket").gethostname(), "at": "x"})
            runner.release_lock(runner.acquire_lock(tmp))  # dead pid: stale lock is replaced

    def test_a_record_whose_number_another_process_has_now_holds_nobody_up(self):
        # A restarted container: the old ajx was pid 1, and so is this one. Or a stranger has the number.
        import socket
        import subprocess
        from ajx import worker_owner
        from ajx.util import now
        stranger = subprocess.Popen([sys.executable, "-c", "import time; time.sleep(60)"])
        self.addCleanup(lambda: (stranger.kill(), stranger.wait()))
        host, long_ago = socket.gethostname(), "2026-01-01T00:00:00.000Z"
        for case, record, reads_as_live, refused in (
                ("own number, older ajx", {"pid": os.getpid(), "at": now()}, False, False),
                ("own number", {"pid": os.getpid(), "at": now(), "started": "another boot:1"}, False, False),
                ("a stranger's", {"pid": stranger.pid, "at": now(), "started": "another boot:1"}, False, False),
                ("a stranger's, older ajx", {"pid": stranger.pid, "at": long_ago}, False, False),
                ("a run with no kernel lock", {"pid": stranger.pid, "at": now()}, True, True),
                # It ran when the record was made and still does, but the kernel says that it holds nothing.
                ("a live Go process", {"pid": stranger.pid, "at": now(), "owner_token": "x",
                                       "started": worker_owner.process_start(stranger.pid)[0]}, True, False)):
            with self.subTest(case), tempfile.TemporaryDirectory() as tmp:
                write_json(Path(tmp) / ".lock", {"host": host, **record})
                self.assertEqual("another ajx" in runner.lock_problem(tmp), reads_as_live)
                self.assertEqual(runner.live_record(tmp) is not None, reads_as_live or case == "own number, older ajx")
                if refused:
                    with self.assertRaisesRegex(runner.LockedError, r"another ajx \(pid \d+\).*\.lock only if"):
                        runner.acquire_lock(tmp)
                else:
                    runner.release_lock(runner.acquire_lock(tmp))

    def test_two_runners_on_a_stale_lock_leave_one_holder(self):
        # B reads the dead pid and is held up; A takes the lock; B goes on. B must not remove A's lock.
        import socket
        import threading
        with tempfile.TemporaryDirectory() as tmp:
            lock = Path(tmp) / ".lock"
            write_json(lock, {"pid": 2 ** 22 + 12345, "host": socket.gethostname(), "at": "x"})
            reached, go, results, real = threading.Event(), threading.Event(), {}, runner.read_json

            def held_up_read(path, default=None):
                value = real(path, default)
                if threading.current_thread().name == "B" and not reached.is_set():
                    reached.set()
                    go.wait(20)
                return value

            def take(name):
                try:
                    results[name] = runner.acquire_lock(tmp)
                except runner.LockedError as problem:
                    results[name] = problem

            with mock.patch.object(runner, "read_json", held_up_read):
                b = threading.Thread(target=take, args=("B",), name="B")
                b.start()
                self.assertTrue(reached.wait(20))
                take("A")
                go.set()
                b.join(20)
            holders = [name for name, got in results.items() if not isinstance(got, Exception)]
            self.assertEqual(len(holders), 1, results)
            self.assertEqual(read_json(lock)["pid"], os.getpid())
            with self.assertRaises(runner.LockedError):
                runner.acquire_lock(tmp)
            runner.release_lock(results[holders[0]])
            self.assertFalse(lock.exists())

    def test_no_lock_on_a_file_an_older_holder_removed(self):
        # An older ajx (no kernel lock) holds .lock. B reads its record and is held up; the holder
        # removes .lock and ends; A takes a new lock. B must not get a lock on the removed file.
        import socket
        import subprocess
        import threading
        with tempfile.TemporaryDirectory() as tmp:
            lock = Path(tmp) / ".lock"
            holder = subprocess.Popen([sys.executable, "-c", "import time; time.sleep(60)"])
            self.addCleanup(lambda: (holder.kill(), holder.wait()))
            write_json(lock, {"pid": holder.pid, "host": socket.gethostname(), "at": "x"})
            reached, go, results, real = threading.Event(), threading.Event(), {}, runner.read_json

            def held_up_read(path, default=None):
                value = real(path, default)
                if threading.current_thread().name == "B" and not reached.is_set():
                    reached.set()
                    go.wait(20)
                return value

            def take(name):
                try:
                    results[name] = runner.acquire_lock(tmp)
                except runner.LockedError as problem:
                    results[name] = problem

            with mock.patch.object(runner, "read_json", held_up_read):
                b = threading.Thread(target=take, args=("B",), name="B")
                b.start()
                self.assertTrue(reached.wait(20))
                lock.unlink()
                holder.kill()
                holder.wait()
                take("A")
                go.set()
                b.join(20)
            self.assertIsInstance(results["B"], runner.LockedError, results)
            self.assertEqual(results["A"], lock)
            self.assertTrue(lock.exists())
            runner.release_lock(lock)

    @unittest.skipIf(os.geteuid() == 0, "root may write any file")
    def test_lock_we_may_not_write_is_a_refusal_not_a_crash(self):
        import socket
        with tempfile.TemporaryDirectory() as tmp:
            lock = Path(tmp) / ".lock"
            write_json(lock, {"pid": os.getpid(), "host": socket.gethostname(), "at": "x"})
            lock.chmod(0o444)  # as when another user's ajx holds the matrix
            with self.assertRaisesRegex(runner.LockedError, rf"another ajx \(pid {os.getpid()}\) is running this matrix"):
                runner.acquire_lock(tmp)

    def test_lock_that_is_a_link_is_a_refusal_not_a_crash(self):
        with tempfile.TemporaryDirectory() as tmp:
            (Path(tmp) / ".lock").symlink_to(Path(tmp) / "elsewhere")
            with self.assertRaisesRegex(runner.LockedError, "could not take"):
                runner.acquire_lock(tmp)
            self.assertFalse((Path(tmp) / "elsewhere").exists())  # the link is not followed

    def test_failed_lock_acquire_leaves_no_record_naming_this_process(self):
        with tempfile.TemporaryDirectory() as tmp:
            real, calls = os.path.samestat, []

            def second_check_fails(a, b):
                calls.append(1)
                if len(calls) == 2:
                    raise PermissionError("no stat")
                return real(a, b)

            with mock.patch.object(os.path, "samestat", second_check_fails), self.assertRaises(PermissionError):
                runner.acquire_lock(tmp)
            runner.release_lock(runner.acquire_lock(tmp))  # not refused by our own leftover record

    def test_lock_replaces_a_longer_stale_record_whole(self):
        import socket
        with tempfile.TemporaryDirectory() as tmp:
            lock = Path(tmp) / ".lock"
            write_json(lock, {"pid": 2 ** 22 + 12345, "host": socket.gethostname(), "at": "x", "owner_token": "f" * 64})
            held = runner.acquire_lock(tmp)
            self.assertEqual(sorted(read_json(lock)), ["at", "host", "pid", "place", "started"])  # valid JSON, nothing left of the old record
            runner.release_lock(held)

    def test_release_leaves_a_lock_that_is_not_ours(self):
        with tempfile.TemporaryDirectory() as tmp:
            lock = runner.acquire_lock(tmp)
            lock.unlink()
            lock.write_text('{"pid": 7, "host": "other.example"}', encoding="utf-8")  # someone replaced the file
            runner.release_lock(lock)
            self.assertTrue(lock.exists())

    def test_cli_main_dry_run_and_unknown_stage(self):
        import importlib.util
        from importlib.machinery import SourceFileLoader
        path = str(HERE.parent / "bin" / "ajx")
        spec_ = importlib.util.spec_from_file_location("ajx_cli", path, loader=SourceFileLoader("ajx_cli", path))
        cli = importlib.util.module_from_spec(spec_)
        spec_.loader.exec_module(cli)
        with tempfile.TemporaryDirectory() as tmp:
            tmp = Path(tmp)
            (tmp / "task-prompt.md").write_text("x\n")
            (tmp / "trial.toml").write_text(f'[trial]\nid = "t"\nproduct = "p"\nworkspace_root = "{tmp}/ws"\n[task]\nprompt_file = "task-prompt.md"\n[[cells]]\nid = "f"\nharness = "fake"\n')
            import contextlib, io
            buf = io.StringIO()
            with contextlib.redirect_stdout(buf), contextlib.redirect_stderr(io.StringIO()):  # no checks: it warns
                self.assertEqual(cli.main(["run", str(tmp / "trial.toml"), "--dry-run"]), 0)
            self.assertIn('"f-r1"', buf.getvalue())
            self.assertTrue((tmp / "ajx-reports" / "p" / "t" / "matrix-plan.json").exists())
            with contextlib.redirect_stderr(io.StringIO()):
                self.assertEqual(cli.main(["run", str(tmp / "trial.toml"), "--stages", "rendr"]), 2)
            # the help of --dry-run says both things, in the native CLI's words (cli_test.go)
            buf = io.StringIO()
            with contextlib.redirect_stdout(buf), self.assertRaises(SystemExit):
                cli.main(["run", "--help"])
            self.assertIn("--dry-run start no worker: print the matrix plan as JSON and save it as matrix-plan.json "
                          "in the trial's output folder", " ".join(buf.getvalue().split()))
            with contextlib.redirect_stdout(io.StringIO()):
                self.assertEqual(cli.main(["validate", str(tmp / "trial.toml")]), 0)
                self.assertEqual(cli.main(["plugins"]), 0)

    def test_validate_and_dry_run_warn_on_unfilled_task(self):
        import contextlib, io
        cli = _cli()
        placeholder = cli.PROMPT_TEMPLATE[cli.PROMPT_TEMPLATE.index("<"):].strip().split("\n")
        real = "I want to try p.\n\nInstall it from the README and print its version.\n"
        with tempfile.TemporaryDirectory() as tmp:
            trial, prompt = _trial(tmp, ""), (Path(tmp) / "task-prompt.md").resolve()
            warning = ("WARNING task prompt still holds the placeholder text from ajx init: replace the <...> "
                       f"lines in {prompt} with the real task\n")
            for name, text, warned in [
                    ("untouched scaffold", cli.PROMPT_TEMPLATE.replace("{product}", "p"), True),
                    ("placeholder line left among real text", real + placeholder[1] + "\nAlso clean up.\n", True),
                    ("indented placeholder line", real + "   " + placeholder[0] + "  \r\n", True),
                    ("real task", real, False),
                    ("real task quoting similar words",
                     real + "Describe the real outcome you want in a <placeholder> file.\n", False)]:
                with self.subTest(name):
                    prompt.write_bytes(text.encode())
                    for args, stream in ((["validate", str(trial)], "out"), (["run", str(trial), "--dry-run"], "err")):
                        output, diagnostic = io.StringIO(), io.StringIO()
                        with contextlib.redirect_stdout(output), contextlib.redirect_stderr(diagnostic):
                            self.assertEqual(cli.main(args), 0)
                        shown = {"out": output, "err": diagnostic}[stream].getvalue()
                        self.assertEqual(shown.count(warning), 1 if warned else 0, shown)
                        self.assertEqual((output.getvalue() + diagnostic.getvalue()).count("WARNING task prompt"),
                                         1 if warned else 0)
                    self.assertTrue(output.getvalue().startswith("{"))  # the dry-run plan stays alone on stdout
            # Cleanup reads the prompt copy saved with the plan; that copy must not be edited.
            prompt.write_bytes(cli.PROMPT_TEMPLATE.encode())
            with contextlib.redirect_stdout(io.StringIO()), contextlib.redirect_stderr(io.StringIO()):
                self.assertEqual(cli.main(["run", str(trial), "--dry-run"]), 0)
            attempt = Path(tmp) / "ajx-reports" / "p" / "t" / "runs" / "f-r1"
            attempt.mkdir(parents=True)
            write_json(attempt / "state.json", {"stages": {}})
            prompt.write_text(real)
            output, diagnostic = io.StringIO(), io.StringIO()
            with contextlib.redirect_stdout(output), contextlib.redirect_stderr(diagnostic):
                self.assertEqual(cli.main(["run", str(trial), "--stages", "teardown", "--dry-run"]), 0)
            self.assertNotIn("WARNING", output.getvalue() + diagnostic.getvalue())

    def test_validate_and_dry_run_warn_on_no_success_check(self):
        import contextlib, io
        cli = _cli()
        check = '[[verify]]\nname = "made"\nrun = "test -s out.txt"\n'
        for body, warned in (("", True), (check, False)):
            with self.subTest(body=body), tempfile.TemporaryDirectory() as tmp:
                trial = _trial(tmp, body)
                # Not "can only end inconclusive": a policy that requires cleanup can still end it failed.
                warning = ("WARNING the trial has no success check, so no run can be verified and ajx ci can never end "
                           f"passed: add a [[verify]] check of the requested outcome to {trial.resolve()}\n")
                for args, stream in ((["validate", str(trial)], "out"), (["run", str(trial), "--dry-run"], "err")):
                    output, diagnostic = io.StringIO(), io.StringIO()
                    with contextlib.redirect_stdout(output), contextlib.redirect_stderr(diagnostic):
                        self.assertEqual(cli.main(args), 0)
                    shown = {"out": output, "err": diagnostic}[stream].getvalue()
                    self.assertEqual(shown.count(warning), 1 if warned else 0, shown)
                    self.assertEqual((output.getvalue() + diagnostic.getvalue()).count("no success check"), 1 if warned else 0)
                self.assertTrue(output.getvalue().startswith("{"))  # the dry-run plan stays alone on stdout
                if warned:  # cleanup acts on the saved plan: the trial file must stay as planned
                    attempt = Path(tmp) / "ajx-reports" / "p" / "t" / "runs" / "f-r1"
                    attempt.mkdir(parents=True)
                    write_json(attempt / "state.json", {"stages": {}})
                    output, diagnostic = io.StringIO(), io.StringIO()
                    with contextlib.redirect_stdout(output), contextlib.redirect_stderr(diagnostic):
                        self.assertEqual(cli.main(["run", str(trial), "--stages", "teardown", "--dry-run"]), 0)
                    self.assertNotIn("WARNING", output.getvalue() + diagnostic.getvalue())

    def test_check_never_fails_rule(self):
        # The same table as the native CLI's TestNeverFails.
        from ajx import spec as specmod
        cases = {
            "true": True, ":": True, "exit 0": True, "exit": True, "/bin/true": True, "/usr/bin/true": True,
            "  true  ": True, "\ttrue\t": True, " : ": True, "  exit   0 ": True, " /bin/true ": True,
            "true anything": True, ": a comment": True, 'echo "hello"': True, "echo done": True,
            "test -s result.txt": False, "test -s response.json": False, "test -s out.csv": False, "jq . out.json": False,
            "exit 1": False, "exit 0 1": False, "exit $?": False, "false": False, "truex": False, "/bin/false": False,
            "./true": False, "bin/true": False, "true && test -f out": False, "true; test -f out": False,
            "true\ntest -f out": False, "echo ok | grep ok": False, "echo ok > out.txt": False, "echo $(cat out)": False,
            "echo `cat out`": False, "printf": False, "printf %d x": False, "printf '\\x'": False, 'echo "open': False,
            "echo it's": False, "": False, "   ": False, "cmp -s out.csv expected.csv": False, "grep -q true out.txt": False,
            "! true": False, "X=1 true": False, "(true)": False, "{ true; }": False,
            "true\n": True, "\n exit 0\n": True, "true\r": False, "\f:\v": False, "exit\r": False, "/bin/true\f": False,
            "echo\v": False, 'echo "\'"\'': False, 'true "\'"\'': False, 'echo \\"a"': False, 'echo "a\'" \'b': False,
            "echo a\\ b": False, "printf ok": False, "printf --": False, "printf -x": False, "printf -v 1x foo": False,
            "printf #x": False, "printf *": False, "/bin/true *": False, "echo *": False, "true ?": False, ": [a]": False,
            "echo caf\u00e9": False, "echo a\u00a0b": False, "true \u2028": False, "echo \x01": False}
        for cmd, want in cases.items():
            with self.subTest(cmd):
                self.assertEqual(specmod.never_fails(cmd), want)

    def test_validate_and_dry_run_warn_on_check_that_never_fails(self):
        import contextlib, io
        cli = _cli()
        mark = ", so it cannot show whether the task succeeded; check the outcome instead"
        for body, count in (('[[verify]]\nrun = "true"\n', 1), ('[[verify]]\nname = "done"\nrun = " exit 0 "\n', 1),
                            ('[[verify]]\nrun = ":"\n[[verify]]\nrun = "/bin/true"\n', 2),
                            ('[[verify]]\nrun = "true"\n[[verify]]\nrun = "test -s out.txt"\n', 1),
                            ('[[verify]]\nrun = "test -s out.txt"\n', 0),
                            ('[[verify]]\nrun = "true"\nexpect_exit = 1\n', 0),
                            ('[[verify]]\nrun = "echo ok"\nexpect_stdout = "ok"\n', 0),
                            ('[[verify]]\ntype = "file_exists"\npath = "true"\n', 0)):
            with self.subTest(body=body), tempfile.TemporaryDirectory() as tmp:
                trial = _trial(tmp, body)
                for args, stream in ((["validate", str(trial)], "out"), (["run", str(trial), "--dry-run"], "err")):
                    output, diagnostic = io.StringIO(), io.StringIO()
                    with contextlib.redirect_stdout(output), contextlib.redirect_stderr(diagnostic):
                        self.assertEqual(cli.main(args), 0)
                    shown = {"out": output, "err": diagnostic}[stream].getvalue()
                    self.assertEqual(shown.count(mark), count, shown)
                    self.assertEqual(sum(1 for line in shown.split("\n") if line.startswith("WARNING the check ")), count)
                if "/bin/true" in body:  # a path exists only on some systems (/bin/true does not on macOS)
                    self.assertIn("WARNING the check '/bin/true' always passes where that command exists, so it cannot show "
                                  "whether the task succeeded; check the outcome instead", shown)
                if body.startswith('[[verify]]\nrun = "true"\n') and count:
                    self.assertIn("WARNING the check 'true' always passes, so it cannot show whether the task succeeded; "
                                  "check the outcome instead (for example a file the task creates, or a command that "
                                  "tests it)\n", shown)

    def test_validate_and_dry_run_warn_on_spend_cap_the_harness_cannot_enforce(self):
        import contextlib, io
        from ajx import plugins
        cli = _cli()
        self.assertEqual([n for n in plugins.names("harness") if getattr(plugins.get("harness", n), "enforces_budget", False)],
                         ["claude-code"])  # a plugin harness that says nothing does not enforce it
        mark = "max_budget_usd is not enforced by "
        tail = ": timeout_seconds is what limits a run there\n"

        def shown(tmp, cap, cells, *more):
            tmp = Path(tmp)
            (tmp / "task-prompt.md").write_text("x\n")
            (tmp / "trial.toml").write_text(
                f'[trial]\nid = "t"\nproduct = "p"\nworkspace_root = "{tmp}/ws"\n{cap}\n[task]\nprompt_file = "task-prompt.md"\n'
                '[[verify]]\nrun = "test -s out.txt"\n[adapters.decl]\nexecute = ["/bin/sh", "-c", "true"]\n' + cells)
            texts = []
            for args, stream in ((["validate", str(tmp / "trial.toml"), *more], "out"),
                                 (["run", str(tmp / "trial.toml"), "--dry-run", *more], "err")):
                output, diagnostic = io.StringIO(), io.StringIO()
                with contextlib.redirect_stdout(output), contextlib.redirect_stderr(diagnostic):
                    self.assertEqual(cli.main(args), 0)
                text = {"out": output, "err": diagnostic}[stream].getvalue()
                texts.append("".join(line + "\n" for line in text.split("\n")
                                     if line.startswith(("WARNING " + mark, "WARNING ajx cannot tell whether "))))
            self.assertEqual(texts[0], texts[1])
            return texts[0]

        cell = lambda cid, harness: f'[[cells]]\nid = "{cid}"\nharness = "{harness}"\n'  # noqa: E731
        mixed = cell("cc", "claude-code") + cell("kiro-a", "kiro-cli") + cell("decl-a", "decl") + cell("kiro-b", "kiro-cli")
        with tempfile.TemporaryDirectory() as tmp:
            self.assertEqual(shown(tmp, "max_budget_usd = 3", mixed),
                             f"WARNING {mark}kiro-cli, so the worker spend of cells kiro-a, kiro-b has no cap{tail}"
                             # a harness ajx does not ship (declared in the trial, or a plugin): it cannot know
                             "WARNING ajx cannot tell whether decl enforces max_budget_usd, so the worker spend of cell "
                             "decl-a may have no cap: count on timeout_seconds to limit a run there\n")
            self.assertEqual(shown(tmp, "max_budget_usd = 3", mixed, "--cells", "cc,kiro-b"),
                             f"WARNING {mark}kiro-cli, so the worker spend of cell kiro-b has no cap{tail}")
            self.assertEqual(shown(tmp, "max_budget_usd = 3", mixed, "--cells", "cc"), "")
            self.assertEqual(shown(tmp, "# max_budget_usd = 5", mixed), "")  # the scaffold's commented-out line
            self.assertEqual(shown(tmp, "max_budget_usd = 3", cell("cc", "claude-code")), "")
            # a plugin harness, and a declared adapter under a shipped name, are not ajx's own either
            unknown = ("WARNING ajx cannot tell whether {0} enforces max_budget_usd, so the worker spend of cell {1} "
                       "may have no cap: count on timeout_seconds to limit a run there\n")
            self.assertEqual(shown(tmp, "max_budget_usd = 3", cell("plug", "fake")), unknown.format("fake", "plug"))
            self.assertEqual(shown(tmp, "max_budget_usd = 3", cell("k", "kiro-cli")
                                   + '[adapters.kiro-cli]\nexecute = ["/bin/sh", "-c", "true"]\n'),
                             unknown.format("kiro-cli", "k"))

    def test_spend_cap_on_the_demo_warns_of_nothing(self):  # it calls no model and spends nothing
        import contextlib, io
        cli = _cli()
        with tempfile.TemporaryDirectory() as tmp:
            demo = Path(tmp) / "demo"
            shutil.copytree(Path(__file__).resolve().parent.parent / "examples" / "console-demo", demo,
                            ignore=shutil.ignore_patterns("__pycache__"))
            trial = demo / "trial.toml"
            capped = trial.read_text().replace("[trial]\n", "[trial]\nmax_budget_usd = 5\n", 1)
            self.assertIn("max_budget_usd = 5", capped)
            declared = capped.replace('[reporter]\nharness = "console-demo"\n',
                                      '[adapters.console-demo]\nexecute = ["/bin/sh", "-c", "true"]\n', 1)
            for text, count in ((capped, 0), (declared, 1)):  # a declared adapter under its name is not the demo
                trial.write_text(text)
                output = io.StringIO()
                with contextlib.redirect_stdout(output):
                    self.assertEqual(cli.main(["validate", str(trial)]), 0)
                self.assertEqual(output.getvalue().count("max_budget_usd"), count, output.getvalue())
            plugin = demo / "plugins" / "console_demo.py"  # edited, it can start an agent that costs money
            plugin.write_text(plugin.read_text() + "# mine\n")
            trial.write_text(capped)
            output = io.StringIO()
            with contextlib.redirect_stdout(output):
                self.assertEqual(cli.main(["validate", str(trial)]), 0)
            self.assertIn("WARNING ajx cannot tell whether console-demo enforces max_budget_usd", output.getvalue())

    def test_timeout_kills_worker_and_records_stop_reason(self):
        from ajx.util import run_streaming
        with tempfile.TemporaryDirectory() as tmp:
            res = run_streaming(["sh", "-c", "echo start; sleep 30; echo never"], tmp, Path(tmp) / "o.jsonl", Path(tmp) / "e.txt", timeout=1)
            self.assertTrue(res["timed_out"])
            self.assertNotEqual(res["exit_code"], 0)
            lines = [json.loads(l)["line"] for l in (Path(tmp) / "o.jsonl").read_text().splitlines()]
            self.assertEqual(lines, ["start"])

    def test_archive_purges_copied_credentials_and_repoints_transcript(self):
        with tempfile.TemporaryDirectory() as tmp:
            tmp = Path(tmp)
            (tmp / "task-prompt.md").write_text("x\n")
            (tmp / "trial.toml").write_text(f'[trial]\nid = "t"\nproduct = "p"\nworkspace_root = "{tmp}/ws"\n[task]\nprompt_file = "task-prompt.md"\n[[cells]]\nid = "f"\nharness = "fake"\n')
            spec = specmod.load(tmp / "trial.toml")
            run = runner.Run(spec, spec["cells"][0], 1, lambda m: None)
            run.go(stages=["prepare", "execute", "verify", "teardown"])
            cfg = Path(run.state["paths"]["config_dir"])
            (cfg / "auth.json").write_text("{\"token\": \"secret\"}")
            (cfg / "projects").mkdir()
            (cfg / "projects" / "s.jsonl").write_text("{}\n")
            write_json(run.run_dir / "telemetry.execute.json", {"events": [], "transcript_path": str(cfg / "projects" / "s.jsonl")})
            run.go(stages=["archive"])
            archived = run.run_dir / "harness-config"
            self.assertFalse((archived / "auth.json").exists())
            self.assertTrue((archived / "projects" / "s.jsonl").exists())
            self.assertEqual(read_json(run.run_dir / "telemetry.execute.json")["transcript_path"], str(archived / "projects" / "s.jsonl"))

    def test_token_variance_excludes_partial_runs(self):
        rows = [{"output_tokens": 100, "usage_status": "complete"}, {"output_tokens": 5, "usage_status": "partial"}]
        self.assertEqual(render._variance(rows, "output_tokens")["n"], 1)
        self.assertEqual(render._variance(rows, "tool_calls"), None)

    def test_parallel_matrix_runs_both_cells(self):
        with tempfile.TemporaryDirectory() as tmp:
            tmp = Path(tmp)
            (tmp / "task-prompt.md").write_text("x\n")
            # both attempts meet in their setup and in their check, so each task surely runs while the other is at work
            meet = f"mktemp {tmp}/here.XXXXXX; i=0; while [ $(ls {tmp}/here.* | wc -l) -lt 2 ] && [ $i -lt 300 ]; do sleep 0.1; i=$((i+1)); done"
            again = meet.replace("/here.", "/there.")
            (tmp / "trial.toml").write_text(f'[trial]\nid = "t"\nproduct = "p"\nparallel = 2\nworkspace_root = "{tmp}/ws"\n[task]\nprompt_file = "task-prompt.md"\n[[setup]]\nrun = \'\'\'{meet}\'\'\'\n[[verify]]\nname = "meet again"\nrun = \'\'\'{again}\'\'\'\n[[cells]]\nid = "a"\nharness = "fake"\n[[cells]]\nid = "b"\nharness = "fake"\n')
            spec = specmod.load(tmp / "trial.toml")
            def _ok_extract(self):
                write_json(self.run_dir / "asks.json", {"asks": [], "journey_errata": [], "strengths": [], "gates": [], "no_obstacles_observed": True, "extraction_status": "ok", "extractor": {}})
            with mock.patch.object(runner.Run, "stage_extract", _ok_extract):
                runner.run_matrix(spec, log=lambda m: None, synthesize=False)
            mx = read_json(tmp / "ajx-reports" / "p" / "t" / "matrix.json")
            self.assertEqual(sorted(r["run_id"] for r in mx["runs"]), ["a-r1", "b-r1"])
            self.assertIs(mx["consistency"]["wall_clock_comparable"], False)
            self.assertFalse((tmp / "ajx-reports" / "p" / "t" / ".lock").exists())
            # parallel = 1 later says nothing about the attempts that ran together, and the new ones run alone.
            text = (tmp / "trial.toml").read_text().replace("parallel = 2\n", "parallel = 1\nrepetitions = 2\n")
            (tmp / "trial.toml").write_text(text)
            with mock.patch.object(runner.Run, "stage_extract", _ok_extract):
                runner.run_matrix(specmod.load(tmp / "trial.toml"), log=lambda m: None, synthesize=False)
            consistency = read_json(tmp / "ajx-reports" / "p" / "t" / "matrix.json")["consistency"]
            self.assertEqual(consistency["attempts_at_once"], "2 (a-r1, b-r1); 1 (a-r2, b-r2)")
            self.assertIs(consistency["wall_clock_comparable"], False)

    def test_a_task_knows_how_many_attempts_were_at_work_beside_it(self):
        """Whatever another attempt does in the call beside a task counts, whatever its records said before."""
        crowd = runner._Crowd(3)
        crowd.starts("a", "execute")
        self.assertEqual(crowd.task_ended("a"), 1)
        crowd.starts("a", "verify")
        crowd.starts("b", "execute")  # beside a's checks
        crowd.leaves("a")
        self.assertEqual(crowd.task_ended("b"), 2)
        crowd.leaves("b")
        crowd.starts("a", "execute")
        crowd.starts("b", "extract")  # a report that is redone, started during the task and over before it ends
        crowd.leaves("b")
        self.assertEqual(crowd.task_ended("a"), 2)

    def test_a_task_that_was_cut_off_keeps_the_upper_limit(self):
        with tempfile.TemporaryDirectory() as tmp:
            spec = specmod.load(_trial(tmp, ""))
            run = runner.Run(spec, spec["cells"][0], 1, lambda m: None)
            run.crowd = runner._Crowd(3)
            Path(run.ctx()["workspace"]).mkdir(parents=True)
            with mock.patch.object(run.harness, "execute", side_effect=RuntimeError("cut")), self.assertRaises(RuntimeError):
                run.stage_execute()
            self.assertEqual(run.state["execute"]["attempts_at_once"], 3)


def _trial(tmp, body, cells='[[cells]]\nid = "f"\nharness = "fake"\n'):
    tmp = Path(tmp)
    (tmp / "task-prompt.md").write_text("x\n")
    (tmp / "trial.toml").write_text(f'[trial]\nid = "t"\nproduct = "p"\nworkspace_root = "{tmp}/ws"\n'
                                    f'[task]\nprompt_file = "task-prompt.md"\n{body}\n{cells}')
    return tmp / "trial.toml"


def _stub_extract(run):
    run.stage_extract = lambda: write_json(run.run_dir / "asks.json", {
        "asks": [], "journey_errata": [], "strengths": [], "gates": [], "no_obstacles_observed": True,
        "extraction_status": "ok", "extractor": {}})


class OutputFolderTest(unittest.TestCase):
    """A run saves a copy of the prompt as <output_dir>/task-prompt.md. When that name is the prompt
    itself, the trial is refused by name before a run can write over it."""

    def _spellings(self, tmp):
        def out_dir(d):
            (d / "out").mkdir()
            return 'output_dir = "out"'

        def hard_link(d):
            setting = out_dir(d)
            os.link(d / "task-prompt.md", d / "out" / "task-prompt.md")
            return setting

        def link(d):
            setting = out_dir(d)
            (d / "out" / "task-prompt.md").symlink_to(d / "task-prompt.md")
            return setting

        def through_a_link(d):
            (d.parent / "link").symlink_to(d)
            return 'output_dir = "../link"'

        return {"dot": lambda d: 'output_dir = "."', "full path": lambda d: f'output_dir = "{d}"',
                "dot dot": lambda d: f'output_dir = "../{d.name}"', "through a link": through_a_link,
                "hard link to the prompt": hard_link, "link to the prompt": link,
                "prompt also kept in the output folder": hard_link}

    def _trial(self, d, setting, prompt_file="task-prompt.md"):
        d.mkdir()
        (d / "task-prompt.md").write_text("do the thing\n")
        (d / "trial.toml").write_text(f'[trial]\nid = "t"\nproduct = "p"\nworkspace_root = "{d}/ws"\n{setting(d)}\n'
                                      f'[task]\nprompt_file = "{prompt_file}"\n[[cells]]\nid = "f"\nharness = "fake"\n')
        return d / "trial.toml"

    def test_every_spelling_of_the_prompts_own_folder_is_refused_and_the_prompt_is_whole(self):
        for name, setting in self._spellings(None).items():
            with self.subTest(name), tempfile.TemporaryDirectory() as tmp:
                d = Path(tmp).resolve() / "trial"
                trial = self._trial(d, setting, "out/task-prompt.md" if name.startswith("prompt also") else "task-prompt.md")
                before = sorted(str(p) for p in d.rglob("*"))
                for cleanup_only in (False, True):
                    with self.assertRaisesRegex(specmod.SpecError, "^trial.output_dir must not "):
                        specmod.load(trial, cleanup_only=cleanup_only)
                for argv in (["run", str(trial), "--dry-run"], ["run", str(trial), "--no-synthesis"],
                             ["validate", str(trial)]):
                    self.assertEqual(_run_cli(argv)[0], 2, argv)
                self.assertEqual((d / "task-prompt.md").read_text(), "do the thing\n")
                self.assertEqual(sorted(str(p) for p in d.rglob("*")), before)

    def test_a_file_ajx_did_not_write_is_kept_and_cleanup_goes_on(self):
        with tempfile.TemporaryDirectory() as tmp:
            d = Path(tmp).resolve() / "trial"
            spec = specmod.load(self._trial(d, lambda d: 'output_dir = "out"'))
            page = d / "out" / "index.html"
            page.parent.mkdir()
            page.write_text("mine")
            for dry_run in (True, False):
                with self.assertRaisesRegex(specmod.SpecError, "^ajx did not write .*/out/index.html and will not replace it: "):
                    runner.run_matrix(spec, dry_run=dry_run, synthesize=False, log=lambda m: None)
            self.assertEqual([p.name for p in page.parent.iterdir()], ["index.html"])
            # A cleanup request is not turned away for it: here it goes on to find no attempt.
            with self.assertRaisesRegex(specmod.SpecError, "no recorded attempts were found for cleanup"):
                runner.run_matrix(specmod.load(d / "trial.toml", cleanup_only=True), stages=["teardown"], log=lambda m: None)
            self.assertEqual(page.read_text(), "mine")

    def test_a_page_that_appears_during_synthesis_is_kept(self):
        with tempfile.TemporaryDirectory() as tmp:
            d = Path(tmp).resolve() / "trial"
            spec = specmod.load(self._trial(d, lambda d: 'output_dir = "out"'))
            for run in ("f-r1", "f-r2"):
                (d / "out" / "runs" / run).mkdir(parents=True)
                (d / "out" / "runs" / run / "state.json").write_text('{"stages": {}}')
            page = d / "out" / "index.html"
            with mock.patch.object(render, "synthesize_clusters", side_effect=lambda *a: page.write_text("mine") and None):
                with self.assertRaisesRegex(specmod.SpecError, "index.html and will not replace it"):
                    render.matrix_report(spec, log=lambda m: None)
            self.assertEqual(page.read_text(), "mine")

    def test_the_saved_prompt_is_the_text_the_plan_names(self):
        with tempfile.TemporaryDirectory() as tmp:
            d = Path(tmp).resolve() / "trial"
            trial = self._trial(d, lambda d: 'output_dir = "out"')
            spec = specmod.load(trial)
            (d / "task-prompt.md").write_text("edited while doctor ran\n")
            (d / "task-prompt.md").chmod(0o600)
            runner.run_matrix(spec, dry_run=True, log=lambda m: None)
            self.assertEqual((d / "out" / "task-prompt.md").read_text(), "do the thing\n")
            self.assertEqual((d / "out" / "task-prompt.md").stat().st_mode & 0o777, 0o600)
            (d / "task-prompt.md").write_text("do the thing\n")
            runner.run_matrix(specmod.load(trial), dry_run=True, log=lambda m: None)   # not refused as someone else's

    def test_a_folder_inside_the_trial_folder_is_an_output_folder_like_any_other(self):
        with tempfile.TemporaryDirectory() as tmp:
            d = Path(tmp).resolve() / "trial"
            spec = specmod.load(self._trial(d, lambda d: 'output_dir = "out"'))
            runner.run_matrix(spec, dry_run=True, log=lambda m: None)
            self.assertEqual((d / "out" / "task-prompt.md").read_text(), "do the thing\n")
            self.assertEqual((d / "task-prompt.md").read_text(), "do the thing\n")


class ModelMatrixTest(unittest.TestCase):
    """'claude code with sonnet and opus, codex with example-model-a and example-model-b' -> one cell (and run) per model."""

    def test_models_expand_and_reach_each_harness_argv(self):
        with tempfile.TemporaryDirectory() as tmp:
            spec = specmod.load(_trial(tmp, "", '[[cells]]\nid = "cc"\nharness = "claude-code"\nmodels = ["sonnet", "opus"]\n'
                                                '[[cells]]\nid = "codex"\nharness = "codex"\nmodels = ["example-model-a", "example-model-b"]\n'))
        self.assertEqual([(c["id"], c["model"], c["group"]) for c in spec["cells"]],
                         [("cc-sonnet", "sonnet", "cc"), ("cc-opus", "opus", "cc"),
                          ("codex-example-model-a", "example-model-a", "codex"), ("codex-example-model-b", "example-model-b", "codex")])
        self.assertEqual(sorted(c["id"] for c, _ in specmod.run_plan(spec, ["cc"])), ["cc-opus", "cc-sonnet"])
        self.assertEqual([c["id"] for c, _ in specmod.run_plan(spec, ["codex-example-model-b"])], ["codex-example-model-b"])
        for cell in spec["cells"]:
            h = specmod.harness_for(spec, cell["harness"])
            argv = h._common({"cell": cell, "auth": None})
            self.assertEqual(argv[argv.index("--model") + 1], cell["model"])

    def test_models_rejects_ambiguous_or_bad_cells(self):
        bad = ['id = "cc"\nharness = "claude-code"\nmodel = "opus"\nmodels = ["sonnet"]',
               'id = "cc"\nharness = "claude-code"\nmodels = []',
               'id = "cc"\nharness = "claude-code"\nmodels = ["opus", "opus"]',
               'id = "cc"\nharness = "claude-code"\nmodels = ["' + "x" * 60 + '"]']
        for cell in bad:
            with tempfile.TemporaryDirectory() as tmp, self.assertRaises(specmod.SpecError, msg=cell):
                specmod.load(_trial(tmp, "", f"[[cells]]\n{cell}\n"))
        with tempfile.TemporaryDirectory() as tmp, self.assertRaises(specmod.SpecError):
            specmod.load(_trial(tmp, "", '[[cells]]\nid = "cc-opus"\nharness = "claude-code"\n'
                                         '[[cells]]\nid = "cc"\nharness = "claude-code"\nmodels = ["opus"]\n'))

    def test_task_identity_cmd_and_preflight_parse(self):
        with tempfile.TemporaryDirectory() as tmp:
            spec = specmod.load(_trial(tmp, 'identity_cmd = ["aws", "sts", "get-caller-identity", "--profile", "my sb"]\n'
                                            '[[preflight]]\nrun = "true"\n'))
            self.assertEqual(spec["task"]["identity_cmd"], "aws sts get-caller-identity --profile 'my sb'")
            self.assertEqual(spec["preflight"][0]["run"], "true")
            with self.assertRaises(specmod.SpecError):
                specmod.load(_trial(tmp, "identity_cmd = 3\n"))


class EnvCheckTest(unittest.TestCase):
    """The three environments a worker's credentials pass through, compared before a run."""

    def setUp(self):
        self.tmp = Path(tempfile.mkdtemp())
        self.cfg = self.tmp / "claude-config"
        self.cfg.mkdir()
        (self.cfg / "settings.json").write_text(json.dumps({"env": {"AJX_T_SETTINGSVAR": "from-settings",
                                                                    "AJX_T_PROFILE": "from-settings-profile"}}))
        self.shell = _fake_shell(self.tmp)
        cc = plugins.get("harness", "claude-code")
        patches = [mock.patch.dict(os.environ, {"CLAUDE_CONFIG_DIR": str(self.cfg), "CLAUDE_CODE_SHELL": self.shell}),
                   mock.patch.object(cc, "managed_settings", self.tmp / "no-managed-settings.json")]
        for p in patches:
            p.start()
            self.addCleanup(p.stop)
        self.addCleanup(shutil.rmtree, self.tmp, True)

    def _inspect(self, env_block, cell, identities=False):
        spec = specmod.load(_trial(self.tmp, env_block, cell))
        cell = spec["cells"][0]
        auth = specmod.auth_for(spec, cell)
        rn = specmod.runner_for(spec, cell)
        checks, view = envcheck.inspect_cell(spec, cell, specmod.harness_for(spec, cell["harness"]), auth, rn,
                                             envcheck.scratch_workspace(spec, self.tmp),
                                             envcheck.placeholder_ctx(spec, cell, auth, rn, self.tmp), identities=identities)
        return checks, view, auth

    def test_overrides_by_harness_settings_and_shell_startup(self):
        checks, view, auth = self._inspect('[env]\nAJX_T_SETTINGSVAR = "trial"\nAJX_T_SHELLVAR = "trial"\nAJX_T_PLAIN = "trial"\n'
                                           'AJX_T_PROFILE = "trial"\n',
                                           '[[cells]]\nid = "u"\nharness = "claude-code"\nconfig = "user"\n')
        found = {o["name"]: o for o in checks["overrides"]}
        self.assertEqual(sorted(found), ["AJX_T_PROFILE", "AJX_T_SETTINGSVAR", "AJX_T_SHELLVAR"])
        self.assertTrue(found["AJX_T_SETTINGSVAR"]["model_affected"])
        self.assertTrue(found["AJX_T_SETTINGSVAR"]["settings_source"].endswith("settings.json"))
        self.assertEqual(found["AJX_T_SETTINGSVAR"]["tool_shell"], "from-settings")
        self.assertFalse(found["AJX_T_SHELLVAR"]["model_affected"])
        self.assertTrue(found["AJX_T_SHELLVAR"]["shell_startup"])
        self.assertEqual(found["AJX_T_SHELLVAR"]["tool_shell"], "from-rc")
        self.assertEqual(checks["tool_shell"], f"{self.shell} -c")
        text = " ".join(envcheck.warnings(checks, auth, view))
        self.assertIn('[env] sets AJX_T_PROFILE="trial", but the harness applies "from-settings-profile" from harness settings', text)
        self.assertIn("[env] sets AJX_T_SETTINGSVAR=<value hidden>", text)  # values only for allowlisted names
        self.assertNotIn('"from-settings"', text)
        # environment.json form carries names and sources, never values
        self.assertNotIn("from-settings", json.dumps(envcheck.record(checks)))

    def test_isolated_config_dir_ignores_user_settings(self):
        checks, _, _ = self._inspect('[env]\nAJX_T_SETTINGSVAR = "trial"\n[auth.bed]\ntype = "claude-bedrock"\n',
                                     '[[cells]]\nid = "c"\nharness = "claude-code"\nauth = "bed"\n')
        self.assertEqual(checks["harness_settings"], [])
        self.assertEqual(checks["overrides"], [])

    def test_task_env_colliding_with_model_credentials(self):
        env = '[env]\nAWS_PROFILE = "default"\nAWS_REGION = "us-east-1"\nMY_FLAG = "1"\n'
        cases = [('[auth.bed]\ntype = "claude-bedrock"\n', "claude-code", 'auth = "bed"', {}, ["AWS_PROFILE", "AWS_REGION"]),
                 ("", "claude-code", "", {"CLAUDE_CODE_USE_BEDROCK": "1"}, ["AWS_PROFILE", "AWS_REGION"]),
                 ("", "claude-code", "", {"CLAUDE_CODE_USE_BEDROCK": ""}, []),
                 ('[auth.key]\ntype = "anthropic-api"\n', "claude-code", 'auth = "key"', {}, []),
                 ("", "kiro-cli", 'auth = "inherit"', {"CLAUDE_CODE_USE_BEDROCK": "1"}, [])]
        for extra, harness, auth, caller, want in cases:
            with mock.patch.dict(os.environ, caller):
                checks, view, auth_obj = self._inspect(env + extra, f'[[cells]]\nid = "c"\nharness = "{harness}"\n{auth}\n')
            self.assertEqual(checks["collisions"], want, (harness, auth, caller))
            if want:
                self.assertIn("--profile", envcheck.collision_text(want, auth_obj, view))

    def test_aws_identity_is_asked_only_of_cells_whose_harness_uses_it(self):
        # A shell with CLAUDE_CODE_USE_BEDROCK set must not make a declared shell worker answer for
        # an AWS sign-in it does not use; the claude-code cell beside it is still checked.
        fake, calls = self.tmp / "awsbin" / "aws", self.tmp / "aws.calls"
        fake.parent.mkdir()
        fake.write_text(f'#!/bin/sh\necho "$@" >> "{calls}"\necho acct-synthetic\n')
        fake.chmod(0o755)
        _guard.fake_versions(fake.parent)  # doctor asks the installed claude for its version
        count = lambda: len(calls.read_text().splitlines()) if calls.exists() else 0  # noqa: E731
        adapter = '[adapters.shellworker]\nexecute = ["/bin/sh", "-c", "true"]\n'
        shell_cell = '[[cells]]\nid = "s"\nharness = "shellworker"\n'
        caller = {"PATH": f"{fake.parent}{os.pathsep}{os.environ['PATH']}", "CLAUDE_CODE_USE_BEDROCK": "1",
                  "CLAUDE_CONFIG_DIR": str(self.tmp / "empty-config"), "CLAUDE_CODE_SHELL": "/bin/sh", "SHELL": "/bin/sh"}
        # the caller's own agent-session variables would tell the two harnesses' environments apart
        caller = {**{k: v for k, v in os.environ.items() if not k.startswith("CLAUDE")}, **caller}
        with mock.patch.dict(os.environ, caller, clear=True):
            checks, view, auth = self._inspect(adapter, shell_cell, identities=True)
            self.assertEqual((count(), checks["auth_identity"], checks["default_aws_identity"]), (0, None, None))
            self.assertFalse(envcheck.uses_aws(specmod.load(self.tmp / "trial.toml"), auth, view))
            self.assertIn("AWS_PROFILE", auth.model_vars(view["effective"]))  # it may still read them
            named = specmod.load(_trial(self.tmp, '[auth.named]\ntype = "inherit"\nidentity_cmd = ["aws", "sts", "get-caller-identity"]\n'
                                        + adapter, shell_cell + 'auth = "named"\n'))
            self.assertEqual(specmod.auth_for(named, named["cells"][0]).identity(dict(os.environ)), "acct-synthetic")
            calls.unlink()

            checks, _, _ = self._inspect(adapter, '[[cells]]\nid = "c"\nharness = "claude-code"\n' + shell_cell, identities=True)
            self.assertEqual((count(), checks["auth_identity"], checks["default_aws_identity"]["output"]),
                             (2, "acct-synthetic", "acct-synthetic"))

            # The task's own aws identity command still brings the default identity for any worker.
            checks, _, _ = self._inspect('identity_cmd = "aws sts get-caller-identity --profile task-prof"\n' + adapter,
                                         shell_cell, identities=True)
            self.assertEqual((checks["auth_identity"], checks["default_aws_identity"]["output"]), (None, "acct-synthetic"))

            # So does an auth profile that names its own identity command: it says the adapter signs in.
            checks, _, _ = self._inspect('[auth.named]\ntype = "inherit"\nidentity_cmd = ["aws", "sts", "get-caller-identity"]\n'
                                         + adapter, shell_cell + 'auth = "named"\n', identities=True)
            self.assertEqual((checks["auth_identity"], checks["default_aws_identity"]["output"]),
                             ("acct-synthetic", "acct-synthetic"))

            # doctor keeps one answer per sign-in and harness: a shell worker with the same effective
            # environment as the claude-code cell must not lend it its "n/a", nor borrow its identity.
            line = "harness auth identity (model credentials): "
            claude_cell = '[[cells]]\nid = "c"\nharness = "claude-code"\nconfig = "user"\n'
            for cells in (shell_cell + claude_cell, claude_cell + shell_cell):
                calls.unlink()
                code, out = _run_cli(["doctor", str(_trial(self.tmp, '[env]\nDISABLE_AUTOUPDATER = "1"\n' + adapter, cells))])
                # three calls: the reporter's sign-in, the claude-code cell's, and the default identity
                self.assertEqual((out.count(line + "acct-synthetic"), out.count(line + "n/a"), count()), (2, 1, 3), out)

    def test_task_identity_in_tool_shell_and_check_shell(self):
        checks, _, _ = self._inspect('identity_cmd = "echo acct-$AJX_T_SHELLVAR"\n[env]\nAJX_T_SHELLVAR = "trial"\n',
                                     '[[cells]]\nid = "u"\nharness = "claude-code"\nconfig = "user"\n', identities=True)
        self.assertTrue(checks["task_identity"]["ok"])
        self.assertEqual(checks["task_identity"]["output"], "acct-from-rc")   # what the agent's commands see
        spec = specmod.load(self.tmp / "trial.toml")
        cell = spec["cells"][0]
        auth = specmod.auth_for(spec, cell)
        check_env = envcheck.command_env(specmod.worker_env(spec, cell, auth), auth.unset(), "t")
        self.assertEqual(envcheck.identity_result(spec["task"]["identity_cmd"], self.tmp, check_env)["output"], "acct-trial")
        failing = envcheck.identity_result('echo "An error occurred (NoCredentials): Unable to locate credentials" >&2; exit 253',
                                           self.tmp, check_env)
        self.assertEqual((failing["ok"], failing["exit_code"]), (False, 253))
        self.assertIn("NoCredentials", failing["output"])
        hidden = envcheck.identity_result('echo "Unable to locate credentials" >&2; true', self.tmp, check_env)
        self.assertFalse(hidden["ok"])  # exit 0 is not enough

    def test_auth_error_scanner(self):
        for line in ['aws: [ERROR]: An error occurred (NoCredentials): Unable to locate credentials. You can configure credentials by running "aws login".',
                     "An error occurred (ExpiredToken) when calling the DescribeInstances operation",
                     "The config profile (sandbox) could not be found", "Please run 'az login' to setup account.",
                     "error: You must be logged in to the server (Unauthorized)", "HTTP 401: Bad credentials"]:
            self.assertTrue(envcheck.auth_error_lines(line), line)
        for line in ["running=0", "sg=0 kp=0", "run the login flow later", "Authentication succeeded", "Token refreshed"]:
            self.assertFalse(envcheck.auth_error_lines(line), line)


def _group_ended(group, within=10.0):
    """True once no process of the group is left; one that stays is stopped, and the answer is False.

    On macOS killpg answers "not permitted" while the group holds only processes that ended and are
    not collected yet (XNU, killpg1 in bsd/kern/kern_sig.c). That is not "gone": look again."""
    deadline = time.monotonic() + within
    while time.monotonic() < deadline:
        try:
            os.killpg(group, 0)
        except ProcessLookupError:
            return True
        except PermissionError:
            pass
        time.sleep(0.1)
    try:
        os.killpg(group, signal.SIGKILL)
    except OSError:  # must not hide the test's own message
        pass
    return False


class DoctorValidateTest(unittest.TestCase):
    def setUp(self):
        self.tmp = Path(tempfile.mkdtemp())
        self.addCleanup(shutil.rmtree, self.tmp, True)
        cc = plugins.get("harness", "claude-code")  # the reporter harness is always checked; keep it offline
        agents = self.agents = _signed_in_agents(self.tmp)
        for p in (mock.patch.object(cc, "available", lambda self: True),
                  mock.patch.object(cc, "version_probe", lambda self: unchecked_probe("x")),
                  mock.patch.dict(os.environ, {"SHELL": _fake_shell(self.tmp, "sh"), "PATH": f"{agents}:{os.environ['PATH']}"})):
            p.start()
            self.addCleanup(p.stop)

    def _write(self, task_extra):
        return _trial(self.tmp, task_extra + '[auth.m]\ntype = "env"\nidentity_cmd = ["echo", "model-acct"]\n',
                      '[[cells]]\nid = "f"\nharness = "fake"\nauth = "m"\n')

    def test_doctor_separates_model_and_task_identity_and_fails_loudly(self):
        trial = self._write("identity_cmd = 'echo \"An error occurred (NoCredentials)\" >&2; exit 253'\n"
                            '[[preflight]]\nname = "task creds"\nrun = "echo Unable to locate credentials >&2; exit 253"\n')
        code, out = _run_cli(["doctor", str(trial)])
        self.assertEqual(code, 1, out)
        self.assertIn("harness auth identity (model credentials): model-acct", out)
        self.assertIn("FAILED (exit 253): An error occurred (NoCredentials)", out)  # the preflight does not say that it signs in
        self.assertIn("preflight task creds: FAILED", out)
        self.assertIn("NOT READY", out)

    def test_doctor_ok_shows_task_identity_and_flags_a_different_teardown_identity(self):
        trial = self._write('identity_cmd = "echo acct-$AJX_T_SHELLVAR"\n[[preflight]]\nrun = "true"\n'
                            '[env]\nAJX_T_SHELLVAR = "trial"\n')
        code, out = _run_cli(["doctor", str(trial)])
        self.assertEqual(code, 0, out)
        self.assertIn("task identity (worker tool shell", out)
        self.assertIn("acct-from-rc", out)
        self.assertIn("task identity: acct-trial", out)
        self.assertIn("differs from the worker's tool shell identity", out)
        self.assertIn("preflight true: ok", out)

    def _doctor_with(self, body, cells='[[cells]]\nid = "f"\nharness = "fake"\nauth = "m"\n', argv=()):
        return _run_cli(["doctor", str(_trial(self.tmp, body, cells)), *argv])

    def test_doctor_is_not_ready_when_the_model_identity_command_fails_whatever_it_prints(self):
        # A failed sign-in can print anything; how the command ended decides, as in the native CLI.
        for text in ("Error loading SSO Token: Token for sandbox does not exist",
                     'Could not connect to the endpoint URL: "https://sts.us-east-1.amazonaws.com/"',
                     "Partial credentials found in env, missing: AWS_SECRET_ACCESS_KEY", ""):
            self.assertFalse(envcheck.auth_error_lines(text), text)  # no pattern knows these
            script = self.tmp / "model-who"
            script.write_text(f"#!/bin/sh\necho '{text}' >&2\nexit 255\n")
            script.chmod(0o755)
            code, out = self._doctor_with(f'[auth.m]\ntype = "env"\nidentity_cmd = ["{script}"]\n')
            self.assertEqual(code, 1, out)
            self.assertIn("    FAILED model identity check: exit 255\n", out)
            self.assertIn("\nNOT READY: ", out)
            self.assertNotIn("\nREADY", out)

    def test_doctor_is_not_ready_when_the_model_identity_program_is_missing_or_prints_a_credential_error(self):
        code, out = self._doctor_with('[auth.m]\ntype = "env"\nidentity_cmd = ["ajx-no-such-program"]\n')
        self.assertEqual(code, 1, out)
        self.assertIn("    FAILED model identity check: executable not found: ajx-no-such-program\n", out)
        code, out = self._doctor_with('[auth.m]\ntype = "env"\nidentity_cmd = ["echo", "Unable to locate credentials"]\n')
        self.assertEqual(code, 1, out)
        self.assertIn("    FAILED model identity check: credential errors in identity output\n", out)

    def test_doctor_does_not_crash_on_an_identity_command_of_the_wrong_shape(self):
        for value, want in (('"echo"', 0), ("[1]", 1), ('["echo", 3]', 1), ("5", 1)):  # a bare string names the program
            code, out = self._doctor_with(f'[auth.m]\ntype = "env"\nidentity_cmd = {value}\n')
            self.assertEqual(code, want, out)
            self.assertIn("\nREADY: " if want == 0 else "    FAILED model identity check: ", out)

    def test_doctor_keeps_a_plugin_harness_own_version(self):
        class Wrapped(FakeHarness):
            plugin_name = "wrapped"
            version_argv = ["ajx-no-such-program", "--version"]  # inherited from the harness it wraps, unused

            def version(self):
                return "wrapped 1.0"
        plugins.register("harness", "wrapped")(Wrapped)
        for table in (plugins._REGISTRY, plugins._SOURCES):
            self.addCleanup(table["harness"].pop, "wrapped", None)
        code, out = self._doctor_with('[auth.m]\ntype = "env"\n', '[[cells]]\nid = "w"\nharness = "wrapped"\nauth = "m"\n')
        self.assertEqual(code, 0, out)
        self.assertIn("version=wrapped 1.0 ", out)
        Wrapped.version = Harness.version  # without its own version(), the declared command decides
        self.assertEqual(base.probe_failure(Wrapped().version_probe()), "executable not found: ajx-no-such-program")

    def test_doctor_checks_the_reporter_sign_in_too(self):
        # The report is a model call: a reporter that cannot sign in is not ready, though no cell uses its profile.
        body = ('[reporter]\nharness = "claude-code"\nauth = "r"\n[auth.r]\ntype = "env"\n'
                'identity_cmd = ["sh", "-c", "exit 4"]\n[auth.m]\ntype = "env"\nidentity_cmd = ["echo", "model-acct"]\n')
        code, out = self._doctor_with(body)
        self.assertEqual(code, 1, out)
        self.assertIn("reporter harness=claude-code model=harness default auth=r\n"
                      "    PROBLEMS: ['model identity check failed: exit 4']\n", out)
        self.assertIn("harness auth identity (model credentials): model-acct", out)
        code, out = self._doctor_with(body.replace("exit 4", "echo reporter-acct"))
        self.assertEqual(code, 0, out)

    def test_a_failed_sign_in_is_a_fault_unless_a_step_says_that_it_signs_in(self):
        auth = '[auth.m]\ntype = "env"\nidentity_cmd = ["sh", "-c", "echo expired; exit 3"]\n[[setup]]\nrun = "true"\n'
        code, out = self._doctor_with(auth)
        self.assertEqual(code, 1, out)
        self.assertIn("FAILED model identity check: exit 3", out)
        self.assertIn('write `signs_in = "m"` in it', out)
        code, out = self._doctor_with(auth + 'signs_in = "task"\n')  # another sign-in than the one that failed
        self.assertEqual(code, 1, out)
        code, out = self._doctor_with(auth + 'signs_in = ["task", "m"]\n')
        self.assertEqual(code, 4, out)
        self.assertIn("doctor could not settle 1 check(s) here: model sign-in (f).", out)
        self.assertNotIn("no fault", out)
        for value in ('true', '""', '[]', '["m", 1]'):
            with self.assertRaisesRegex(specmod.SpecError, "signs_in must name what the step signs in"):
                specmod.load(_trial(self.tmp, f'[[setup]]\nrun = "true"\nsigns_in = {value}\n'))

    def test_a_plugin_that_copies_another_sign_in_is_not_asked_where_codex_keeps_its_own(self):
        from ajx.builtin.codex import CodexChatGPT

        class Vault(CodexChatGPT):
            def prepare(self, ctx):
                pass
        from ajx.sign_in import saved_env
        env, says_where = saved_env(CodexChatGPT({"codex_home": "/x"}), {})
        self.assertEqual((env, says_where), ({"CODEX_HOME": "/x"}, True))
        self.assertEqual(saved_env(Vault(), {}), ({}, False))

    def test_a_signed_out_agent_is_no_fault_when_an_auth_plugin_may_sign_it_in(self):
        from ajx import sign_in
        from ajx.builtin.claude_code import ClaudeSubscription

        class Mine(ClaudeSubscription):
            plugin_name = "mine"

        def run(folder, env, *argv):
            said = '{"loggedIn": false}' if argv[1:] == ("auth", "status") else "2.1.330 (Claude Code)"
            code = int(argv[1] == "auth")
            return {**unchecked_probe(said), "checked": True, "ok": not code, "exit_code": code}
        claude = plugins.get("harness", "claude-code")()
        for auth, want in ((ClaudeSubscription(), sign_in.OUT), (Mine(), sign_in.OPEN)):
            state, _ = sign_in.sign_in_of(sign_in.Query(claude, auth, True, {}, [], "claude", self.tmp, run))
            self.assertEqual(state, want)

    def test_doctor_is_not_ready_when_the_version_command_fails(self):
        for script, failure in (("exit 3", "exit 3"), ("echo broken >&2; exit 1", "exit 1")):
            probe = base.probe_command(["sh", "-c", script], 20)
            probe["output"] = (probe["output"].splitlines() or [""])[0]
            with mock.patch.object(plugins.get("harness", "claude-code"), "version_probe", lambda self: probe):
                code, out = self._doctor_with('[auth.m]\ntype = "env"\n')
            self.assertEqual(code, 1, out)
            self.assertIn(f"    FAILED claude-code: version command failed: {failure}\n", out)
            self.assertIn("version=" + (probe["output"] or f"unavailable ({failure})") + " verified_live", out)

    def test_doctor_is_not_ready_when_a_trial_folder_cannot_be_used_also_offline(self):
        self.tmp = self.tmp.resolve()  # doctor prints resolved paths; macOS keeps the temporary folder behind a link
        (self.tmp / "plain-file").write_text("x")
        trial = _trial(self.tmp, '[auth.m]\ntype = "env"\n')
        trial.write_text(trial.read_text().replace(f'"{self.tmp}/ws"', f'"{self.tmp}/plain-file/ws"'))
        for argv, verdict in (((), "NOT READY: "), (("--offline",), "NOT READY (offline): ")):
            code, out = _run_cli(["doctor", str(trial), *argv])
            self.assertEqual(code, 1, out)
            self.assertIn(f"    FAILED trial.workspace_root: cannot access {self.tmp}/plain-file/ws: "
                          f"stat {self.tmp}/plain-file/ws: not a directory\n", out)
            self.assertIn("\n" + verdict, out)
            self.assertNotIn("CONFIG OK", out)
        cli = _cli()
        self.assertEqual(cli._doctor_directory(str(self.tmp / "plain-file")), f"{self.tmp}/plain-file is not a directory")
        os.symlink(self.tmp / "nowhere", self.tmp / "link")
        self.assertEqual(cli._doctor_directory(str(self.tmp / "link" / "x")), f"{self.tmp}/link is a dangling link")
        self.assertIsNone(cli._doctor_directory(str(self.tmp / "not" / "yet" / "made")))
        self.assertEqual(os.listdir(self.tmp / "ws") if (self.tmp / "ws").exists() else [], [])  # the probe is gone

    def test_probe_command_does_not_wait_for_a_child_that_holds_the_output(self):
        began = time.monotonic()
        answered = base.probe_command(["sh", "-c", "echo v1; sleep 60 &"], 30)
        self.assertEqual((answered["ok"], answered["output"], answered["timed_out"]), (True, "v1", False))
        silent = base.probe_command(["sh", "-c", "sleep 60 &"], 30)
        self.assertEqual((silent["ok"], silent["timed_out"]), (False, False))
        self.assertIn("printed nothing", base.probe_failure(silent))
        self.assertLess(time.monotonic() - began, 15)

    def test_probe_command_keeps_the_time_limit_and_leaves_nothing_running(self):
        # A child that outlives the program and holds its output open must not hold doctor.
        pid_file = self.tmp / "child.pid"
        started = time.monotonic()
        probe = base.probe_command(["sh", "-c", f"sleep 60 & echo $! > {pid_file}; wait"], 2)
        self.assertLess(time.monotonic() - started, 10)
        self.assertEqual((probe["checked"], probe["ok"], probe["timed_out"], base.probe_failure(probe)),
                         (True, False, True, "timed out"))
        child = int(pid_file.read_text())
        for _ in range(50):
            try:
                os.kill(child, 0)
            except ProcessLookupError:
                break
            time.sleep(0.1)
        else:
            self.fail("the probe left a child process running")
        auth = plugins.get("auth", "env")({"identity_cmd": ["sh", "-c", "sleep 60"]})
        with mock.patch.object(base, "probe_command", lambda argv, timeout, env=None: probe):
            self.assertEqual(envcheck.auth_probe_failure(envcheck.probe_auth_identity(auth, dict(os.environ))), "timed out")

    def test_a_stop_signal_to_doctor_takes_a_hung_identity_command_along(self):
        pid_file = self.tmp / "probe.pid"
        who = self.tmp / "model-who"
        who.write_text(f"#!/bin/sh\necho $$ > {pid_file}\nexec sleep 60\n")
        who.chmod(0o755)
        trial = _trial(self.tmp, f'[auth.m]\ntype = "env"\nidentity_cmd = ["{who}"]\n'
                       '[adapters.plain]\nexecute = ["sh", "-c", "true"]\n',
                       '[[cells]]\nid = "f"\nharness = "plain"\nauth = "m"\n')
        (self.tmp / "tool").mkdir()
        (self.tmp / "fakes").mkdir()
        _guard.fake_versions(self.tmp / "fakes")  # the reporter's claude: asked for its version only
        env = {**os.environ, "PATH": f"{self.tmp / 'fakes'}{os.pathsep}{os.environ['PATH']}"}
        cli = Path(__file__).resolve().parents[1] / "bin" / "ajx"
        tool = _trial(self.tmp / "tool", '[environments.here]\nbackend = "local"\n'
                      f'tools = [{{ name = "slow", argv = ["{who}"] }}]\n[auth.m]\ntype = "env"\n'
                      '[adapters.plain]\nexecute = ["sh", "-c", "true"]\n',
                      '[[cells]]\nid = "f"\nharness = "plain"\nauth = "m"\nenvironment = "here"\n')
        for trial, stop in ((trial, signal.SIGTERM), (trial, signal.SIGHUP), (tool, signal.SIGTERM), (tool, signal.SIGHUP)):
            if signal.getsignal(stop) is signal.SIG_IGN:
                continue  # run under nohup: doctor inherits the ignored signal, rightly
            pid_file.unlink(missing_ok=True)
            doctor = subprocess.Popen([sys.executable, "-I", str(cli), "doctor", str(trial)], stdout=subprocess.DEVNULL,
                                      stderr=subprocess.DEVNULL, stdin=subprocess.DEVNULL, env=env)
            probe = None
            try:
                for _ in range(200):
                    if pid_file.exists() and pid_file.read_text().strip():
                        break
                    time.sleep(0.1)
                probe = int(pid_file.read_text())
                doctor.send_signal(stop)
                self.assertEqual(doctor.wait(timeout=20), 128 + stop)
                for _ in range(50):
                    try:
                        os.kill(probe, 0)
                    except ProcessLookupError:
                        probe = None
                        break
                    time.sleep(0.1)
                else:
                    self.fail(f"signal {stop} left the identity command running")
            finally:
                if doctor.poll() is None:
                    doctor.kill()
                    doctor.wait()
                if probe:
                    try:
                        os.kill(probe, signal.SIGKILL)
                    except ProcessLookupError:
                        pass

    PROFILE_CELL = '[[cells]]\nid = "p"\nharness = "fake"\nconfig = "clean"\nauth = "m"\nenvironment = "here"\n'

    def test_doctor_asks_the_sign_in_of_a_cell_with_a_local_environment_profile(self):
        body = '[environments.here]\nbackend = "local"\n[auth.m]\ntype = "env"\nidentity_cmd = ["sh", "-c", "%s"]\n'
        code, out = self._doctor_with(body % "echo as $HOME", self.PROFILE_CELL)  # the profile's own home, as in the run
        self.assertEqual(code, 0, out)
        self.assertRegex(out, r"harness auth identity \(model credentials\): as /.*/environment-[0-9a-f]{16}/home\n")
        for cells in (self.PROFILE_CELL, '[[cells]]\nid = "plain"\nharness = "fake"\nauth = "m"\n' + self.PROFILE_CELL):
            code, out = self._doctor_with(body % "exit 3", cells)
            self.assertEqual(code, 1, out)
            self.assertEqual(out.count("    FAILED model identity check: exit 3\n"), cells.count("[[cells]]"), out)
            self.assertNotIn("\nREADY", out)

    def test_doctor_runs_a_preflight_of_a_cell_with_a_local_environment_profile(self):
        body = '[[preflight]]\nname = "acct"\nrun = "exit 4"\n%s[environments.here]\nbackend = "local"\n[auth.m]\ntype = "env"\n'
        for location in ("", 'location = "host"\n'):
            code, out = self._doctor_with(body % location, self.PROFILE_CELL)
            self.assertEqual(code, 1, out)
            self.assertIn("    preflight acct: FAILED (exit 4)\n", out)

    def test_doctor_leaves_a_preflight_that_uses_the_run_token_to_the_run(self):
        """What it makes only the cleanup of an attempt removes."""
        made = self.tmp / "made"
        made.mkdir()
        (self.tmp / "pre.sh").write_text('mkdir "$1/script-$AJX_RUN_TOKEN"\n')
        body = "".join(f"[[preflight]]\nname = '{name}'\nrun = '{run}'\n" for name, run in {
            "early": "exit 0", "makes": f'mkdir "{made}/$AJX_RUN_TOKEN"', "script": f'sh "{self.tmp}/pre.sh" "{made}"',
            "looks": 'cd "$AJX_TRIAL_DIR" && test -f pre.sh', "program": f'cd "$SCRIPTS" && cd made/.. && nice sh pre.sh "{made}"', "named": f'sh $SCRIPTS/pre.sh "{made}"', "folder": f'cd "$SCRIPTS" && sh pre.sh "{made}"',
            "needs": f'test -n "$(ls "{made}")"', "plain": "true"}.items()) + f"[[teardown]]\nrun = 'touch \"{made}/teardown\"'\n[env]\nSCRIPTS = '{self.tmp}'\n"
        cell = '[[cells]]\nid = "%s"\nharness = "fake"\n'
        for cells in (cell % "a", cell % "a" + cell % "b"):
            code, out = self._doctor_with(body, cells)
            self.assertEqual(code, 4, out)
            self.assertNotIn("\nREADY", out)
            for said in (": preflight makes. Its text, or that of a file that it names, has $AJX_RUN_TOKEN", ": preflight script. Its text, or that of a file",
                         ": preflight needs. It failed here (exit 1), but an earlier preflight, which has $AJX_RUN_TOKEN, runs first",
                         ": preflight program. Its text", ": preflight named. Its text", ": preflight folder. Its text",
                         "preflight early: ok", "preflight looks: ok", "preflight plain: ok"):
                self.assertIn(said, out)
            self.assertEqual("There are several cells" in out, cells.count("id") == 2, out)
            self.assertEqual(list(made.iterdir()), [])

    def test_doctor_is_not_ready_about_what_only_the_container_can_answer(self):
        from ajx import environments
        mark, image = self.tmp / "asked-on-this-machine", '[environments.here]\nbackend = "container"\nimage = "sha256:%s"\n' % ("a" * 64)
        body = (f'identity_cmd = "touch {mark}"\n[[preflight]]\nname = "inside"\nrun = "touch {mark}"\n'
                f'[[preflight]]\nname = "outside"\nlocation = "host"\nrun = "true"\n{image}'
                f'[auth.m]\ntype = "env"\nidentity_cmd = ["touch", "{mark}"]\n')
        with mock.patch.object(environments.EnvironmentRunner, "doctor", lambda self, ctx=None: {"status": "available"}):
            code, out = self._doctor_with(body, self.PROFILE_CELL)
            self.assertEqual(code, 4, out)
            for what in ("model sign-in", "task identity", "preflight inside"):
                self.assertIn(f"    WARNING NOT CHECKED p: {what}. ", out)
            self.assertIn("    preflight outside: ok\n", out)
            self.assertIn("\nNOT FULLY CHECKED: ", out)
            self.assertNotIn("\nREADY", out)
            self.assertFalse(mark.exists(), "the answer here may differ from the one in the container")
            code, out = self._doctor_with(image + '[auth.m]\ntype = "env"\n', self.PROFILE_CELL)
            self.assertEqual(code, 4, out)  # nobody asked the container, so a sign-in without identity_cmd is open too
            self.assertIn("could not settle 2 check(s) here: agent program (p); model sign-in (p).", out)
            self.assertIn("    WARNING NOT CHECKED p: model sign-in. Only the container can answer", out)

            # A host preflight that fails here may need what one in the container makes first.
            code, out = self._doctor_with('[[preflight]]\nname = "inside"\nrun = "touch made"\n[[preflight]]\nname = "outside"\n'
                                          'location = "host"\nrun = "test -f made"\n' + image + '[auth.m]\ntype = "env"\n', self.PROFILE_CELL)
            self.assertEqual(code, 4, out)
            self.assertIn("NOT CHECKED p: preflight outside. It failed here (exit 1), but an earlier preflight runs inside", out)
            # Bedrock: the container brings its own aws, so none on this machine is no answer.
            bedrock = plugins.get("auth", "inherit")({"isolates_config": True})
            bedrock.harness = "claude-code"
            with mock.patch("ajx.builtin.generic.which", lambda name: None):
                self.assertTrue(envcheck.asks_identity(bedrock, {"CLAUDE_CODE_USE_BEDROCK": "1"}))
                self.assertIsNone(bedrock.identity({"CLAUDE_CODE_USE_BEDROCK": "1"}))

            class Own(plugins.get("auth", "env")):  # a plugin may ask in a way of its own
                plugin_name = "own"

                def identity(self, env=None):
                    mark.write_text("asked")
                    return "somebody"
            plugins.register("auth", "own")(Own)
            for table in (plugins._REGISTRY, plugins._SOURCES):
                self.addCleanup(table["auth"].pop, "own", None)
            code, out = self._doctor_with(image + '[auth.m]\ntype = "own"\n', self.PROFILE_CELL)
            self.assertEqual(code, 4, out)
            self.assertFalse(mark.exists())

    def test_doctor_asks_the_required_tools_of_an_environment_profile(self):
        body = ('[environments.here]\nbackend = "%s"\n%stools = [{ name = "copy", argv = ["test", "-d", "."] }, '
                '{ name = "frob", argv = ["ajx-no-such-tool", "--version"]%s }]\n[auth.m]\ntype = "env"\n')
        code, out = self._doctor_with(body % ("local", "", ""), self.PROFILE_CELL)
        self.assertEqual(code, 1, out)
        self.assertIn("    tool copy: ok\n    FAILED required tool frob: exit 127\n", out)
        code, out = self._doctor_with(body % ("local", "", ", required = false"), self.PROFILE_CELL)
        self.assertEqual(code, 0, out)
        self.assertIn("    tool frob: unavailable (exit 127), not required\n", out)
        code, out = self._doctor_with(body % ("local", "", ""), self.PROFILE_CELL, ["--offline"])
        self.assertEqual(code, 0, out)
        self.assertIn("    SKIPPED (--offline) p: tool frob\n", out)
        from ajx import environments
        with mock.patch.object(environments.EnvironmentRunner, "doctor", lambda self, ctx=None: {"status": "available"}):
            code, out = self._doctor_with(body % ("container", 'image = "sha256:%s"\n' % ("a" * 64), ""), self.PROFILE_CELL)
        self.assertEqual(code, 4, out)
        self.assertIn("    WARNING NOT CHECKED p: tool frob. It runs inside the container", out)

    def test_doctor_does_not_blame_a_sign_in_that_a_step_of_the_trial_makes(self):
        who = 'identity_cmd = ["sh", "-c", "exit 3"]\n'
        body = 'identity_cmd = "exit 5"\n%s[auth.m]\ntype = "env"\n' + who
        step = '[[%s]]\nrun = "true"\nsigns_in = ["m", "r", "task"]\n'
        for key in ("setup", "preflight"):
            code, out = self._doctor_with(body % (step % key))
            self.assertEqual(code, 4, out)
            for what in ("model sign-in. It failed here (exit 3)", "task identity. It failed here (exit 5)",
                         "task identity in the verify/teardown shell. It failed here (exit 5)"):
                self.assertIn(f"    WARNING NOT CHECKED f: {what}, but a run first does a [[{key}]] that makes this sign-in. ", out)
        for steps in ("", '[[teardown]]\nrun = "true"\n'):
            code, out = self._doctor_with(body % steps)
            self.assertEqual(code, 1, out)
            self.assertIn("    FAILED model identity check: exit 3\n", out)

        # The reporter works on this machine: a step inside an environment does not sign it in.
        body = ('%s[environments.here]\nbackend = "local"\n[auth.m]\ntype = "env"\n[auth.r]\ntype = "env"\n' + who +
                '[reporter]\nharness = "claude-code"\nauth = "r"\n')
        for steps, cells, want in ((step % "setup", self.PROFILE_CELL, 1),
                                   (step % "setup" + 'location = "host"\n', self.PROFILE_CELL, 4),
                                   (step % "setup", '[[cells]]\nid = "f"\nharness = "fake"\nauth = "m"\n', 4)):
            code, out = self._doctor_with(body % steps, cells)
            self.assertEqual(code, want, out)
            self.assertIn("    WARNING NOT CHECKED reporter: model sign-in. It failed here (exit 3), but" if want == 4 else
                          "    PROBLEMS: ['model identity check failed: exit 3']\n", out)

    def test_doctor_does_not_blame_a_saved_sign_in_that_a_step_writes(self):
        body = '%s[auth.m]\ntype = "codex-chatgpt"\n%s' + f'codex_home = "{self.tmp / "no-codex"}"\n'
        signs = '[[setup]]\nrun = "true"\nsigns_in = "m"\n'
        cell = '[[cells]]\nid = "c"\nharness = "codex"\nauth = "m"\nconfig = "%s"\n'
        codex = plugins.get("harness", "codex")
        (self.agents / "codex").write_text('#!/bin/sh\n[ "$1" = --version ] && echo "codex 2.1.330" || { echo Not logged in; exit 1; }\n')
        with mock.patch.object(codex, "available", lambda self: True), \
                mock.patch.object(codex, "version_probe", lambda self: unchecked_probe("x")):
            for setup, env, config, want in ((signs, "", "user", 4), ("", "", "user", 1),
                                             (signs, "", "clean", 1),  # prepare copies it before setup
                                             (signs, 'env = { A = "${AJX_NOT_SET}" }\n', "user", 1)):
                code, out = self._doctor_with(body % (setup, env), cell % config)
                self.assertEqual(code, want, out)
                self.assertIn("NOT CHECKED c: saved sign-in. It failed here (no codex login found at" if want == 4 else
                              "    PROBLEMS: ['no codex login found at", out)

    def test_doctor_does_not_take_this_machine_for_the_docker_runner(self):
        code, out = self._doctor_with('[runner]\ntype = "docker"\nimage = "example/none:1"\n[auth.m]\ntype = "env"\n'
                                      'identity_cmd = ["echo", "me"]\n')
        self.assertEqual(code, 4, out)
        self.assertIn("    WARNING NOT CHECKED f: model sign-in where the worker runs. ", out)
        (self.agents / "aws").write_text("#!/bin/sh\necho acct\n")  # the reporter's
        (self.agents / "aws").chmod(0o755)
        with mock.patch.dict(os.environ, {"CLAUDE_CODE_USE_BEDROCK": "1"}):
            code, out = self._doctor_with('[runner]\ntype = "docker"\nimage = "example/none:1"\n',
                                          '[[cells]]\nid = "f"\nharness = "claude-code"\n')
        self.assertEqual(code, 4, out)  # no aws here is no answer from the container
        self.assertIn("    WARNING NOT CHECKED f: model sign-in where the worker runs. ", out)

    def test_doctor_does_not_blame_a_sign_in_that_prepare_has_yet_to_copy(self):
        class Staged(plugins.get("auth", "env")):
            plugin_name = "staged"

            def prepare(self, ctx):
                pass
        plugins.register("auth", "staged")(Staged)
        for table in (plugins._REGISTRY, plugins._SOURCES):
            self.addCleanup(table["auth"].pop, "staged", None)
        code, out = self._doctor_with('[[preflight]]\nname = "acct"\nrun = "exit 4"\n[environments.here]\nbackend = "local"\n'
                                      '[auth.m]\ntype = "staged"\nidentity_cmd = ["sh", "-c", "exit 3"]\n', self.PROFILE_CELL)
        self.assertEqual(code, 4, out)
        self.assertIn("NOT CHECKED p: model sign-in. It failed here (exit 3), but a run first copies the sign-in", out)
        self.assertIn("NOT CHECKED p: preflight acct. It failed here (exit 4), but a run first copies the sign-in", out)

    def test_a_stop_takes_a_hung_version_command_or_shell_startup_file_along(self):
        pid_file, main = self.tmp / "hung.pid", threading.main_thread().ident
        hang = f"echo $$ > {pid_file}; sleep 60 & wait"
        rc = self.tmp / "rc"
        rc.write_text(hang + "\n")
        bash = shutil.which("bash")
        probes = [lambda: base.version_of(["sh", "-c", hang])]
        if bash:
            probes.append(lambda: envcheck.shell_env(bash, {**os.environ, "BASH_ENV": str(rc)}, self.tmp))

        def stop():
            for _ in range(200):
                if pid_file.exists() and pid_file.read_text().strip():
                    signal.pthread_kill(main, signal.SIGINT)
                    return
                time.sleep(0.05)
        self.addCleanup(signal.signal, signal.SIGINT, signal.signal(signal.SIGINT, signal.default_int_handler))
        for probe in probes:
            pid_file.unlink(missing_ok=True)
            stopper = threading.Thread(target=stop, daemon=True)
            stopper.start()
            with self.assertRaises(KeyboardInterrupt):
                probe()
            stopper.join(20)
            self.assertTrue(_group_ended(int(pid_file.read_text())), "a stop left the program or its child running")

    @unittest.skipIf(signal.getsignal(signal.SIGTERM) is not signal.SIG_DFL, "the caller handles TERM itself")
    def test_a_stop_while_the_probe_program_starts_still_ends_it(self):
        pid_file, real_popen, made = self.tmp / "probe.pid", subprocess.Popen, []

        def stopped_while_starting(*args, **kwargs):  # the stop lands after the program began, before Popen is back
            proc = real_popen(*args, **kwargs)
            made.append(proc)
            for _ in range(100):
                if pid_file.exists() and pid_file.read_text().strip():
                    break
                time.sleep(0.05)
            os.kill(os.getpid(), signal.SIGTERM)
            return proc

        with mock.patch.object(base.subprocess, "Popen", stopped_while_starting):
            with self.assertRaises(SystemExit) as stop:
                base.probe_command(["sh", "-c", f"echo $$ > {pid_file}; sleep 60 & wait"], 30)
        self.assertEqual(stop.exception.code, 128 + signal.SIGTERM)
        self.assertIs(signal.getsignal(signal.SIGTERM), signal.SIG_DFL)
        self.assertTrue(_group_ended(int(pid_file.read_text())), "a stop during the start left the program running")
        # An unclosed pipe is a warning on stderr at a random later moment.
        self.assertTrue(made[0].stdout.closed and made[0].stderr.closed)

    def test_a_stop_during_the_probe_clean_up_still_ends_the_program(self):
        real_killpg, groups = os.killpg, []
        self.addCleanup(signal.signal, signal.SIGTERM, signal.getsignal(signal.SIGTERM))

        def stopped_before_the_kill(pgid, sig):  # the stop lands after the wait ended, before the group is ended
            if not groups:
                groups.append(pgid)
                os.kill(os.getpid(), signal.SIGTERM)
            return real_killpg(pgid, sig)

        for argv, limit in ((["sh", "-c", "sleep 60 >/dev/null 2>&1 & echo hi"], 30), (["sh", "-c", "sleep 60 & wait"], 1)):
            with self.subTest(limit=limit):
                del groups[:]
                with mock.patch.object(base.os, "killpg", stopped_before_the_kill):
                    with self.assertRaises(SystemExit) as stop:
                        base.probe_command(argv, limit)
                self.assertEqual(stop.exception.code, 128 + signal.SIGTERM)
                self.assertIs(signal.getsignal(signal.SIGTERM), signal.SIG_DFL)
                self.assertTrue(_group_ended(groups[0]), "a stop during the clean-up left the program running")

    def test_the_group_check_waits_for_ended_processes_and_reports_a_live_one(self):
        def answers(*errors):  # each look gives the next answer, then the last one for good
            errors = list(errors)

            def killpg(pgid, sig):
                error = errors.pop(0) if len(errors) > 1 else errors[0]
                if error:
                    raise error
            return killpg

        ended, uncollected = ProcessLookupError(), PermissionError()
        for name, killpg, expected in (("collected late", answers(uncollected, uncollected, ended), True),
                                       ("alive, then ended", answers(None, uncollected, ended), True),
                                       ("stays alive", answers(None), False),
                                       ("never collected", answers(uncollected), False)):
            with self.subTest(name), mock.patch.object(os, "killpg", killpg):
                self.assertIs(_group_ended(4242, within=10.0 if expected else 0.5), expected)

    def test_validate_warns_without_running_identity(self):
        marker = self.tmp / "identity-ran"
        trial = self._write(f'identity_cmd = "touch {marker}"\n[env]\nAJX_T_SHELLVAR = "trial"\n')
        code, out = _run_cli(["validate", str(trial)])
        self.assertEqual(code, 0, out)
        self.assertIn("WARNING f: [env] sets AJX_T_SHELLVAR=<value hidden>", out)
        self.assertIn("-c (assumed)", out)  # the fake harness's tool shell is not an observed one
        self.assertIn("preflight=0 task identity_cmd=set", out)
        self.assertFalse(marker.exists())


class CredentialLifecycleTest(unittest.TestCase):
    def test_preflight_failure_stops_the_run_before_the_worker(self):
        with tempfile.TemporaryDirectory() as tmp:
            spec = specmod.load(_trial(tmp, '[[preflight]]\nname = "creds"\nrun = "echo Unable to locate credentials >&2; exit 253"\n'))
            run = runner.Run(spec, spec["cells"][0], 1, lambda m: None)
            state = run.go()
            self.assertEqual(state["stages"]["prepare"]["status"], "error")
            self.assertIn("preflight 'creds' failed (exit 253", state["stages"]["prepare"]["error"])
            self.assertNotIn("execute", state["stages"])
            self.assertFalse((run.run_dir / "execute.raw.jsonl").exists())
            self.assertFalse(read_json(run.run_dir / "preflight.json")[0]["passed"])
            self.assertEqual([p for p in (Path(tmp) / "ws").iterdir()], [])

    def test_rerun_after_failed_preflight_uses_a_fresh_workspace(self):
        with tempfile.TemporaryDirectory() as tmp:
            marker = Path(tmp) / "creds-fixed"
            spec = specmod.load(_trial(tmp, f'[[preflight]]\nrun = "test -f {marker}"\n'))
            first = runner.Run(spec, spec["cells"][0], 1, lambda m: None)
            self.assertEqual(first.go()["stages"]["prepare"]["status"], "error")
            self.assertTrue(first.state.get("archived"))
            marker.write_text("ok")  # the user fixes the credentials and reruns
            run = runner.Run(spec, spec["cells"][0], 1, lambda m: None)
            _stub_extract(run)
            seen = []
            orig = run.harness.execute
            run.harness.execute = lambda ctx: seen.append(ctx["workspace"]) or orig(ctx)
            state = run.go()
            self.assertEqual(state["stages"]["execute"]["status"], "done")
            self.assertEqual(seen[0], Path(state["paths"]["workspace"]))
            self.assertNotIn(str(run.run_dir), str(seen[0]))  # never inside the report dir
            self.assertEqual(state["stages"]["archive"]["status"], "done")
            self.assertEqual([p for p in (Path(tmp) / "ws").iterdir()], [])  # the retry was archived too
            self.assertTrue(state["execute"]["reaped"])

    def test_teardown_and_verify_credential_errors_behind_exit_zero_are_surfaced(self):
        with tempfile.TemporaryDirectory() as tmp:
            spec = specmod.load(_trial(tmp, '[[preflight]]\nrun = "true"\n'
                                            '[[verify]]\nname = "nothing left"\n'
                                            "run = 'echo \"An error occurred (ExpiredToken)\" >&2; true'\n"
                                            "[[teardown]]\nrun = 'set +e; echo \"aws: [ERROR]: An error occurred (NoCredentials): "
                                            "Unable to locate credentials.\" >&2; true'\n"))
            run = runner.Run(spec, spec["cells"][0], 1, lambda m: None)
            _stub_extract(run)
            state = run.go()
            self.assertTrue(all(v["status"] == "done" for v in state["stages"].values()), state["stages"])
            self.assertEqual(state["teardown"]["status"], "auth_errors")
            self.assertEqual(read_json(run.run_dir / "teardown.json")[0]["exit_code"], 0)
            self.assertTrue(read_json(run.run_dir / "preflight.json")[0]["passed"])
            verify = read_json(run.run_dir / "verify.json")
            self.assertEqual((verify["outcome"], verify["checks_with_auth_errors"]), ("succeeded", ["nothing left"]))
            runj = read_json(run.run_dir / "run.json")
            self.assertEqual(runj["teardown"]["status"], "auth_errors")
            limits = " ".join(runj["limitations"])
            self.assertIn("cleanup: teardown printed credential or permission errors", limits)
            self.assertIn("verify: 1 check(s) printed credential or permission errors", limits)
            self.assertIn("Cleanup not confirmed", (run.run_dir / "report.html").read_text())
            self.assertIn("credential errors: the result reflects ajx's", (run.run_dir / "digest.md").read_text())
            render.matrix_report(spec, synthesize=False, log=lambda m: None)
            matrix = (Path(spec["trial"]["output_dir"]) / "matrix.md").read_text()
            self.assertIn("Cleanup not confirmed", matrix)
            self.assertIn("Verify checks that hit credential errors", matrix)
            code, out = _run_cli(["status", str(Path(tmp) / "trial.toml")])
            self.assertEqual(code, 1)
            self.assertIn("AUTH", out)
            self.assertIn("CLEANUP NOT CONFIRMED", out)
            self.assertIn("1 check(s) hit credential errors", out)

    def test_failing_teardown_command_is_not_ok(self):
        with tempfile.TemporaryDirectory() as tmp:
            spec = specmod.load(_trial(tmp, '[[teardown]]\nrun = "exit 4"\n'))
            run = runner.Run(spec, spec["cells"][0], 1, lambda m: None)
            _stub_extract(run)
            state = run.go()
            self.assertEqual(state["stages"]["teardown"]["status"], "done")
            self.assertEqual((state["teardown"]["status"], state["teardown"]["failed"]), ("failed", [0]))
            code, out = _run_cli(["status", str(Path(tmp) / "trial.toml")])
            self.assertEqual(code, 1)
            self.assertIn("FAIL", out)

    def test_teardown_redone_after_archive_clears_the_problem(self):
        with tempfile.TemporaryDirectory() as tmp:
            marker = Path(tmp) / "creds-fixed"
            spec = specmod.load(_trial(tmp, f'[[teardown]]\nrun = "test -f {marker} || {{ echo Unable to locate credentials >&2; exit 253; }}"\n'))
            run = runner.Run(spec, spec["cells"][0], 1, lambda m: None)
            _stub_extract(run)
            run.go()
            self.assertEqual((run.state["teardown"]["status"], bool(run.state.get("archived"))), ("auth_errors", True))
            self.assertIn("Cleanup not confirmed", (run.run_dir / "report.html").read_text())
            marker.write_text("ok")
            again = runner.Run(spec, spec["cells"][0], 1, lambda m: None)
            _testenv.put_back(lambda: again.go(stages=["teardown", "render"]))
            self.assertEqual(again.state["teardown"]["status"], "ok")
            self.assertEqual(read_json(again.run_dir / "run.json")["teardown"]["status"], "ok")
            self.assertNotIn("Cleanup not confirmed", (again.run_dir / "report.html").read_text())
            self.assertEqual(_run_cli(["status", str(Path(tmp) / "trial.toml")])[0], 0)

    def test_teardown_cut_by_an_interrupt_is_not_confirmed_until_redone(self):
        """A cleanup that was cut (a second Ctrl-C, a Stop) is not confirmed: a rerun does not repeat
        it, every record says so, and an explicit --stages teardown,render clears it."""
        with tempfile.TemporaryDirectory() as tmp:
            trial = _trial(tmp, '[[teardown]]\nrun = "true"\n[[teardown]]\nrun = "echo second"\n')
            spec = specmod.load(trial)
            run = runner.Run(spec, spec["cells"][0], 1, lambda m: None)
            _stub_extract(run)
            real = run._command

            def cut(cmd, ctx, *a, **k):
                if cmd["run"] == "echo second":
                    raise KeyboardInterrupt("synthetic second Ctrl-C")
                return real(cmd, ctx, *a, **k)

            with mock.patch.object(run, "_command", side_effect=cut):
                with self.assertRaises(KeyboardInterrupt):
                    run.go()
            self.assertEqual((run.status("teardown"), run.state["teardown"]["status"]), ("interrupted", "unfinished"))
            self.assertEqual([c["cmd"] for c in read_json(run.run_dir / "teardown.json")], ["true"])
            rerun = runner.Run(spec, spec["cells"][0], 1, lambda m: None)
            _stub_extract(rerun)
            rerun.go()
            self.assertEqual((rerun.status("teardown"), rerun.status("render")), ("interrupted", "done"))
            runj = read_json(rerun.run_dir / "run.json")
            self.assertEqual(runj["teardown"]["status"], "unfinished")
            self.assertIn("cleanup: teardown was interrupted before it finished", " ".join(runj["limitations"]))
            self.assertIn("Cleanup not confirmed", (rerun.run_dir / "report.html").read_text())
            render.matrix_report(spec, synthesize=False, log=lambda m: None)
            out_dir = Path(spec["trial"]["output_dir"])
            self.assertIn("Cleanup not confirmed", (out_dir / "matrix.md").read_text())
            self.assertIn("Cleanup not confirmed", (out_dir / "index.html").read_text())
            code, out = _run_cli(["status", str(trial)])
            self.assertEqual(code, 1)
            self.assertIn("CLEANUP NOT CONFIRMED f-r1: teardown was interrupted before it finished", out)
            self.assertIn("--stages teardown,render", out)
            again = runner.Run(spec, spec["cells"][0], 1, lambda m: None)
            _testenv.put_back(lambda: again.go(stages=["teardown", "render"]))
            self.assertEqual((again.status("teardown"), again.state["teardown"]["status"]), ("done", "ok"))
            self.assertEqual(read_json(again.run_dir / "run.json")["teardown"]["status"], "ok")
            self.assertNotIn("Cleanup not confirmed", (again.run_dir / "report.html").read_text())
            code, out = _run_cli(["status", str(trial)])
            self.assertEqual((code, "CLEANUP NOT CONFIRMED" in out), (0, False))
            # A redo that is cut in turn: run.json must not keep the earlier "ok" (ajx report reads it).
            third = runner.Run(spec, spec["cells"][0], 1, lambda m: None)
            with mock.patch.object(third, "_command", side_effect=KeyboardInterrupt("synthetic Ctrl-C")):
                with self.assertRaises(KeyboardInterrupt):
                    third.go(stages=["teardown", "render"])
            self.assertEqual(read_json(third.run_dir / "run.json")["teardown"]["status"], "unfinished")
            self.assertEqual([c["cmd"] for c in read_json(third.run_dir / "teardown.json")], [])
            # cut by an ajx that did not record "unfinished" yet
            old = {"stages": {"teardown": {"status": "interrupted"}}}
            self.assertEqual(render.teardown_record(old, spec)["status"], "unfinished")
            self.assertEqual(render.teardown_record({"stages": {}}, spec)["status"], "not run")

    def test_environment_records_task_identity_and_overrides(self):
        with tempfile.TemporaryDirectory() as tmp, mock.patch.dict(os.environ, {"SHELL": _fake_shell(tmp, "sh")}):
            spec = specmod.load(_trial(tmp, 'identity_cmd = "echo acct-$AJX_T_SHELLVAR"\n[env]\nAJX_T_SHELLVAR = "trial"\n'))
            run = runner.Run(spec, spec["cells"][0], 1, lambda m: None)
            _stub_extract(run)
            run.go()
            env = read_json(run.run_dir / "environment.json")
            self.assertEqual((env["task_identity"]["ok"], env["task_identity"]["output"]), (True, "acct-from-rc"))
            self.assertEqual([(o["name"], o["shell_startup"]) for o in env["env_checks"]["overrides"]], [("AJX_T_SHELLVAR", True)])
            runj = read_json(run.run_dir / "run.json")
            self.assertTrue(runj["task_identity"]["ok"])
            self.assertIn("env: [env] AJX_T_SHELLVAR was replaced by the tool shell's startup files", " ".join(runj["limitations"]))
            self.assertIn("Environment notes", (run.run_dir / "digest.md").read_text())
            self.assertNotIn("Environment notes", (run.run_dir / "digest.narrator.md").read_text())


class ExamplesTest(unittest.TestCase):
    def test_example_trials_load_and_cloud_example_keeps_credentials_apart(self):
        for path in sorted((HERE.parent / "examples").rglob("trial.toml")):
            self.assertTrue(specmod.load(path)["cells"], path)
        aws = specmod.load(HERE.parent / "examples" / "aws-cloud" / "trial.toml")
        self.assertEqual([c["id"] for c in aws["cells"]], ["cc-sonnet", "cc-opus"])
        self.assertTrue(aws["preflight"] and aws["teardown"])
        self.assertIn("--profile", aws["task"]["identity_cmd"])
        self.assertFalse([k for k in aws["env"] if k.startswith("AWS_")])
        for cell in aws["cells"]:
            auth = specmod.auth_for(aws, cell)
            view = envcheck.worker_view(aws, specmod.harness_for(aws, "claude-code"), auth,
                                        envcheck.placeholder_ctx(aws, cell, auth, specmod.runner_for(aws, cell), "/nonexistent"))
            self.assertEqual(envcheck.collision_findings(aws, cell, auth, view), [])


class ReviewFindingsTest(unittest.TestCase):
    """Independent review of the credential checks (2026-10-07)."""

    def setUp(self):
        self.tmp = Path(tempfile.mkdtemp())
        self.addCleanup(shutil.rmtree, self.tmp, True)
        cc = plugins.get("harness", "claude-code")
        for p in (mock.patch.object(cc, "available", lambda self: True),
                  mock.patch.object(cc, "version_probe", lambda self: unchecked_probe("x")),
                  mock.patch.object(cc, "managed_settings", self.tmp / "no-managed-settings.json"),
                  mock.patch.dict(os.environ, {"CLAUDE_CONFIG_DIR": str(self.tmp / "empty-config"),
                                               "CLAUDE_CODE_SHELL": "/bin/sh", "SHELL": "/bin/sh"})):
            p.start()
            self.addCleanup(p.stop)

    def test_secret_values_are_never_printed(self):
        shell = _fake_shell(self.tmp, "sh", 'export ANTHROPIC_CUSTOM_HEADERS="x-api-key: from-rc-SECRET"')
        trial = _trial(self.tmp, '[env]\nANTHROPIC_CUSTOM_HEADERS = "x-api-key: sk-live-SECRET"\n')
        with mock.patch.dict(os.environ, {"SHELL": shell}):
            code, out = _run_cli(["validate", str(trial)])
        self.assertIn("ANTHROPIC_CUSTOM_HEADERS=<value hidden>", out)
        self.assertNotIn("SECRET", out)

    def test_old_style_plugins_keep_working(self):
        plugdir = self.tmp / "plugins"
        plugdir.mkdir()
        (plugdir / "oldstyle.py").write_text(
            "from ajx.plugins import register\nfrom ajx.base import Auth, Harness\n"
            "@register('auth', 'old-style')\nclass OldStyle(Auth):\n    def identity(self):\n        return 'old-style-identity'\n")
        ws_harness = type("WsHarness", (FakeHarness,), {"clean_env": lambda self, ctx: {"AJX_T_WS": str(ctx["workspace"])}})
        plugins.register("harness", "fake-ws")(ws_harness)
        trial = _trial(self.tmp, "", '[[cells]]\nid = "f"\nharness = "fake-ws"\nauth = "old-style"\n')
        with mock.patch.dict(os.environ, {"PATH": f"{_signed_in_agents(self.tmp)}:{os.environ['PATH']}"}):
            code, out = _run_cli(["doctor", str(trial)])
        self.assertEqual(code, 0, out)
        self.assertIn("harness auth identity (model credentials): old-style-identity", out)
        spec = specmod.load(trial)
        run = runner.Run(spec, spec["cells"][0], 1, lambda m: None)
        self.assertEqual(run.go(stages=["prepare"])["stages"]["prepare"]["status"], "done")
        self.assertEqual(read_json(run.run_dir / "environment.json")["auth"]["identity"], "old-style-identity")
        broken = type("Broken", (FakeHarness,), {"clean_env": lambda self, ctx: ctx["no-such-key"]})
        plugins.register("harness", "fake-broken")(broken)
        code, out = _run_cli(["validate", str(_trial(self.tmp, "", '[[cells]]\nid = "b"\nharness = "fake-broken"\n'))])
        self.assertEqual(code, 0, out)
        self.assertIn("could not model the worker's env: fake-broken.clean_env failed: KeyError", out)

    def test_bedrock_without_sigv4_is_not_a_failed_identity(self):
        spec = specmod.load(_trial(self.tmp, "", '[[cells]]\nid = "c"\nharness = "claude-code"\n'))
        auth = specmod.auth_for(spec, spec["cells"][0])
        for var in ("AWS_BEARER_TOKEN_BEDROCK", "CLAUDE_CODE_SKIP_BEDROCK_AUTH"):
            note = auth.identity({**os.environ, "CLAUDE_CODE_USE_BEDROCK": "1", var: "1"})
            self.assertTrue(note.startswith("not checked"), note)
            self.assertFalse(envcheck.auth_error_lines(note))

    def test_adapter_launch_env_is_modeled(self):
        trial = _trial(self.tmp, '[env]\nAJX_T_PROFILE = "trial-value"\n[adapters.mytool]\nexecute = ["true"]\n'
                                 'env = { AJX_T_PROFILE = "adapter-value" }\n', '[[cells]]\nid = "d"\nharness = "mytool"\n')
        spec = specmod.load(trial)
        cell, auth, rn = spec["cells"][0], specmod.auth_for(spec, spec["cells"][0]), specmod.runner_for(spec, spec["cells"][0])
        checks, view = envcheck.inspect_cell(spec, cell, specmod.harness_for(spec, "mytool"), auth, rn,
                                             envcheck.scratch_workspace(spec, self.tmp),
                                             envcheck.placeholder_ctx(spec, cell, auth, rn, self.tmp))
        self.assertEqual(view["effective"]["AJX_T_PROFILE"], "adapter-value")
        self.assertIn('[env] sets AJX_T_PROFILE="trial-value", but the harness applies "adapter-value" from the '
                      "harness's launch env", " ".join(envcheck.warnings(checks, auth, view)))

    def test_default_aws_identity_shows_what_a_command_without_profile_acts_as(self):
        fake = self.tmp / "bin" / "aws"
        fake.parent.mkdir()
        fake.write_text('#!/bin/sh\np="$AWS_PROFILE"\nwhile [ $# -gt 0 ]; do [ "$1" = "--profile" ] && p="$2"; shift; done\n'
                        'echo "acct-$p"\n')
        fake.chmod(0o755)
        trial = _trial(self.tmp, 'identity_cmd = "aws sts get-caller-identity --profile task-prof"\n'
                                 '[auth.model]\ntype = "claude-bedrock"\nenv = { AWS_PROFILE = "model-prof", AWS_REGION = "us-east-1" }\n'
                                 'identity_cmd = ["aws", "sts", "get-caller-identity", "--profile", "model-prof"]\n',
                       '[[cells]]\nid = "c"\nharness = "claude-code"\nauth = "model"\n')
        with mock.patch.dict(os.environ, {"PATH": f"{fake.parent}{os.pathsep}{os.environ['PATH']}"}):
            code, out = _run_cli(["doctor", str(trial)])
        self.assertEqual(code, 0, out)
        self.assertIn("task identity (worker tool shell, /bin/sh -c): acct-task-prof", out)
        self.assertIn("default AWS identity in the agent's tool shell (any aws/SDK call without --profile): acct-model-prof", out)
        self.assertIn("omits the task's --profile acts as acct-model-prof (the model's account)", out)

    def test_auth_error_scopes_and_opt_out(self):
        for line in ["npm ERR! code E401", "Error: No valid credential sources found",
                     "CredentialsProviderError: Could not load credentials from any providers",
                     "Unable to resolve AWS account to use. It must be either configured when you define your CDK Stack",
                     "failed to refresh cached credentials, no EC2 IMDS role found",
                     "botocore.exceptions.NoCredentialsError: Unable to locate credentials"]:
            self.assertTrue(envcheck.auth_error_lines(line), line)
        self.assertFalse(envcheck.auth_error_lines("app.py:1:1: E401 multiple imports on one line"))
        spec = specmod.load(_trial(self.tmp, '[[preflight]]\nname = "denied as expected"\nallow_auth_errors = true\n'
                                             "run = 'echo \"An error occurred (AccessDenied)\" >&2; true'\n"
                                             '[[verify]]\nname = "cloudtrail"\nrun = \'echo \"{\\\"errorCode\\\": \\\"AccessDenied\\\"}\"\'\n'
                                             '[[verify]]\nname = "creds"\nrun = \'echo \"Unable to locate credentials\" >&2; true\'\n'))
        run = runner.Run(spec, spec["cells"][0], 1, lambda m: None)
        _stub_extract(run)
        state = run.go()
        self.assertEqual(state["stages"]["prepare"]["status"], "done")
        verify = read_json(run.run_dir / "verify.json")
        self.assertEqual(verify["checks_with_auth_errors"], ["creds"])  # stdout content is the product's, not ours

    def test_verify_env_matches_teardown_env(self):
        with mock.patch.dict(os.environ, {"AJX_T_UNSETME": "leak"}):
            spec = specmod.load(_trial(self.tmp, '[[verify]]\nname = "unset applied"\nrun = \'test -z "$AJX_T_UNSETME"\'\n'
                                                 '[auth.u]\ntype = "env"\nunset = ["AJX_T_UNSETME"]\n',
                                       '[[cells]]\nid = "f"\nharness = "fake"\nauth = "u"\n'))
            run = runner.Run(spec, spec["cells"][0], 1, lambda m: None)
            run.go(stages=["prepare", "execute", "verify"])
        self.assertEqual(read_json(run.run_dir / "verify.json")["outcome"], "succeeded")

    def test_probe_ignores_locale_coercion_and_flags_path_snapshot(self):
        spec = specmod.load(_trial(self.tmp, '[env]\nLC_CTYPE = "C"\nPATH = "/opt/x/bin:/usr/bin:/bin"\n',
                                   '[[cells]]\nid = "c"\nharness = "claude-code"\n'))
        cell, auth, rn = spec["cells"][0], specmod.auth_for(spec, spec["cells"][0]), specmod.runner_for(spec, spec["cells"][0])
        checks, view = envcheck.inspect_cell(spec, cell, specmod.harness_for(spec, "claude-code"), auth, rn,
                                             envcheck.scratch_workspace(spec, self.tmp),
                                             envcheck.placeholder_ctx(spec, cell, auth, rn, self.tmp))
        self.assertEqual([o["name"] for o in checks["overrides"]], [])
        self.assertEqual(checks["snapshot_restored"], ["PATH"])
        self.assertIn("PATH is reset before every tool command", " ".join(envcheck.warnings(checks, auth, view)))

    def test_spec_rejects_non_shell_preflight_and_reads_model_env_string(self):
        with self.assertRaises(specmod.SpecError):
            specmod.load(_trial(self.tmp, '[[preflight]]\ntype = "http"\nurl = "http://x"\n'))
        from ajx.base import Auth
        self.assertEqual(Auth({"model_env": "MY_*"}).model_vars()[-1], "MY_*")

    def test_offline_guard_shadows_real_aws(self):
        calls = _guard.FOLDER / "calls"
        before = calls.read_text() if calls.exists() else ""
        spec = specmod.load(_trial(self.tmp, "", '[[cells]]\nid = "c"\nharness = "claude-code"\n'))
        out = specmod.auth_for(spec, spec["cells"][0]).identity({**os.environ, "CLAUDE_CODE_USE_BEDROCK": "1"})
        self.assertIn("real aws blocked", out)
        self.assertIn("sts get-caller-identity", calls.read_text()[len(before):])


class PortableReporterTest(unittest.TestCase):
    @staticmethod
    def register():
        return {"asks": [], "journey_errata": [], "strengths": [], "gates": [], "no_obstacles_observed": True}

    def test_init_task_file_preserves_bytes_and_hashes_kept_or_forced_prompt(self):
        with tempfile.TemporaryDirectory() as tmp:
            source, trial = Path(tmp) / "source.md", Path(tmp) / "trial"
            original = "  Keep café.\r\n\r\nSecond line.\n\n".encode()
            source.write_bytes(original)
            args = ["init", str(trial), "--product", "demo", "--task-file", str(source)]
            code, out = _run_cli(args)
            self.assertEqual(code, 0)
            self.assertEqual((trial / "task-prompt.md").read_bytes(), original)
            self.assertIn("task-prompt.md sha256: " + hashlib.sha256(original).hexdigest(), out)
            replacement = b"Replacement without final newline."
            source.write_bytes(replacement)
            code, out = _run_cli(args)
            self.assertEqual(code, 0)
            self.assertIn("task-prompt.md sha256: " + hashlib.sha256(original).hexdigest(), out)
            self.assertEqual((trial / "task-prompt.md").read_bytes(), original)
            code, out = _run_cli(args + ["--force"])
            self.assertEqual(code, 0)
            self.assertEqual((trial / "task-prompt.md").read_bytes(), replacement)
            self.assertIn("task-prompt.md sha256: " + hashlib.sha256(replacement).hexdigest(), out)

    def test_init_product_version_cmd_is_written_and_prod_is_ambiguous_as_in_the_native_cli(self):
        with tempfile.TemporaryDirectory() as tmp:
            default_line = 'product_version_cmd = ""          # e.g. "mytool --version"; recorded before and after each run\n'
            for i, cmd in enumerate(("jq --version", 'tool -v # "q" \\ caf\u00e9\t{x}', "x" * 40, "v", "\u00e9", "a\x7fb\x01c", "a\r\nb")):
                trial = Path(tmp) / f"cmd-{i}"
                code, _ = _run_cli(["init", str(trial), "--product", "demo", "--product-version-cmd", cmd])
                self.assertEqual(code, 0)
                self.assertEqual(specmod.load(trial / "trial.toml")["trial"]["product_version_cmd"], cmd)
                self.assertNotIn(default_line, (trial / "trial.toml").read_text())
            text = (Path(tmp) / "cmd-0" / "trial.toml").read_text()
            self.assertIn('product_version_cmd = "jq --version" # e.g. "mytool --version"; recorded', text)
            # a short value leaves the comment in its column
            self.assertIn('product_version_cmd = "v"         # e.g. "mytool --version"; recorded',
                          (Path(tmp) / "cmd-3" / "trial.toml").read_text())
            self.assertIn('product_version_cmd = "tool -v # \\"q\\" \\\\ caf\u00e9\\t{x}" # e.g. "mytool',
                          (Path(tmp) / "cmd-1" / "trial.toml").read_text())
            # the column counts bytes and control characters are escaped, as the native CLI does
            self.assertIn('product_version_cmd = "\u00e9"        # e.g. "mytool', (Path(tmp) / "cmd-4" / "trial.toml").read_text())
            self.assertIn('product_version_cmd = "a\\u007Fb\\u0001c" # e.g. "mytool', (Path(tmp) / "cmd-5" / "trial.toml").read_text())
            self.assertIn('product_version_cmd = "a\\r\\nb"    # e.g. "mytool', (Path(tmp) / "cmd-6" / "trial.toml").read_text())
            for i, args in enumerate(([], ["--product-version-cmd", ""])):
                trial = Path(tmp) / f"plain-{i}"
                code, _ = _run_cli(["init", str(trial), "--product", "demo"] + args)
                self.assertEqual(code, 0)
                self.assertIn(default_line, (trial / "trial.toml").read_text())
            # the native CLI has both options, so there --prod names neither; the two CLIs answer alike
            trial = Path(tmp) / "short"
            err = io.StringIO()
            with self.assertRaises(SystemExit) as exc, contextlib.redirect_stderr(err):
                _cli().main(["init", "--prod", "p", str(trial)])
            self.assertEqual(exc.exception.code, 2)
            self.assertIn("ajx init: error: ambiguous option: --prod could match --product, --product-version-cmd\n",
                          err.getvalue())
            self.assertFalse(trial.exists())

    def test_init_rejects_bad_task_inputs_before_writing(self):
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            for name, data in (("empty", b" \r\n\t"), ("invalid", b"\xff\xfe"), ("valid", b"Task.\n")):
                (root / name).write_bytes(data)
            for source in ("missing", "empty", "invalid", ""):
                with self.subTest(source=source):
                    trial = root / ("trial-" + source)
                    code, _ = _run_cli(["init", str(trial), "--product", "demo", "--task-file", str(root / source)])
                    self.assertEqual(code, 2)
                    self.assertFalse(trial.exists())
            trial = root / "trial-conflict"
            with self.assertRaises(SystemExit) as exc:
                _run_cli(["init", str(trial), "--product", "demo", "--task", "",
                          "--task-file", str(root / "valid")])
            self.assertEqual(exc.exception.code, 2)
            self.assertFalse(trial.exists())
            code, _ = _run_cli(["init", str(trial), "--product", "demo", "--task", " \n"])
            self.assertEqual(code, 2)
            self.assertFalse(trial.exists())

    def test_init_accepts_valid_budget_and_rejects_invalid_values_before_writing(self):
        with tempfile.TemporaryDirectory() as tmp:
            for i, value in enumerate(("0.01", "2.5", "300", "3e2")):
                trial = Path(tmp) / f"valid-{i}"
                code, _ = _run_cli(["init", str(trial), "--product", "demo", "--task", "Task.",
                                    "--max-budget-usd", value])
                self.assertEqual(code, 0)
                self.assertEqual(specmod.load(trial / "trial.toml")["trial"]["max_budget_usd"], float(value))
                self.assertEqual((trial / "task-prompt.md").read_bytes(), b"Task.")
            for i, value in enumerate(("", "0", "-1", "NaN", "Inf", "-Inf", "1e309", "many")):
                trial = Path(tmp) / f"invalid-{i}"
                code, _ = _run_cli(["init", str(trial), "--product", "demo", "--max-budget-usd=" + value])
                self.assertEqual(code, 2, value)
                self.assertFalse(trial.exists())

    def test_init_selects_each_common_harness_for_worker_and_reporter(self):
        for harness in ("claude-code", "codex", "kiro-cli"):
            with self.subTest(harness=harness), tempfile.TemporaryDirectory() as tmp:
                code, _ = _run_cli(["init", tmp, "--product", "example", "--harness", harness])
                self.assertEqual(code, 0)
                spec = specmod.load(Path(tmp) / "trial.toml")
                self.assertEqual(spec["cells"][0]["harness"], harness)
                self.assertEqual(spec["reporter"]["harness"], harness)

    def test_init_says_which_agent_writes_the_report(self):
        for harness, extra, reporter in (("codex", [], "codex"), ("copilot-cli", [], "claude-code"),
                                         ("gemini-cli", [], "claude-code"), ("cursor-agent", ["--reporter", "codex"], "codex")):
            with self.subTest(harness=harness), tempfile.TemporaryDirectory() as tmp:
                argv = ["init", tmp, "--product", "example"]
                code, out = _run_cli([*argv, "--harness", harness, *extra])
                line = f"The report is written by {reporter}. To use another agent, set harness under [reporter] in trial.toml"
                self.assertEqual((code, out.count("The report is written by"), line in out), (0, 1, True), out)
                # A kept file decides, not the new command.
                code, out = _run_cli([*argv, "--harness", "kiro-cli"])
                self.assertEqual((code, line in out), (0, True), out)

    def test_init_names_the_reporter_of_a_kept_trial_as_the_loader_does(self):
        cell = '[[cells]]\nid = "a"\nharness = "codex"\n'
        for text, reporter in ((cell, "codex"), ('[reporter]\nharness = ""\n' + cell, "codex"),
                               (cell.replace("codex", "gemini-cli"), "claude-code"),
                               (cell.replace("codex", "of-a-trial-plugin"), None),
                               (cell + '[adapters.codex]\nexecute = ["true"]\n', None),
                               ("adapters = 5\n" + cell, "codex"),
                               ('[reporter]\nharness = "gemini-cli"\n' + cell, None),
                               ('[reporter]\nharness = "x\\u001b[31m"\n' + cell, None), ("reporter = 5\n", None), ("= x", None)):
            with self.subTest(text=text), tempfile.TemporaryDirectory() as tmp:
                (Path(tmp) / "trial.toml").write_text(text)
                code, out = _run_cli(["init", tmp, "--product", "example"])
                self.assertEqual((code, re.findall(r"The report is written by (.*?)\. ", out)), (0, [reporter] if reporter else []))

    def test_init_turns_any_folder_name_into_a_trial_id_that_loads(self):
        name = "Vercel CLI and Supabase CLI - Set up a TODO app that allows creating and listing todo items."
        with tempfile.TemporaryDirectory() as tmp:
            code, _ = _run_cli(["init", str(Path(tmp) / name), "--product", "Vercel CLI"])
            self.assertEqual(code, 0)
            tid = specmod.load(Path(tmp) / name / "trial.toml")["trial"]["id"]
            self.assertTrue(specmod._ID.match(tid) and len(tid) <= 48 and not tid.endswith("."), tid)
            code, _ = _run_cli(["init", str(Path(tmp) / "My CLI"), "--product", "x"])
            self.assertEqual(specmod.load(Path(tmp) / "My CLI" / "trial.toml")["trial"]["id"], "my-cli")

    def test_default_reporter_follows_first_capable_cell_and_auth(self):
        with tempfile.TemporaryDirectory() as tmp:
            spec = specmod.load(_trial(tmp, '[auth.model]\ntype = "openai-api"\n',
                                      '[[cells]]\nid = "a"\nharness = "codex"\nauth = "model"\n'))
            self.assertEqual(spec["reporter"]["harness"], "codex")
            self.assertEqual(spec["reporter"]["auth"], "model")

    def test_reporter_adapters_use_restricted_commands_and_parse_responses(self):
        from ajx import reporter
        schema = json.loads((HERE.parent / "schemas" / "asks.schema.json").read_text())
        data = self.register()
        for name in ("claude-code", "codex", "kiro-cli"):
            with self.subTest(harness=name), tempfile.TemporaryDirectory() as tmp:
                tmp = Path(tmp)
                spec = specmod.load(_trial(tmp, f'[reporter]\nharness = "{name}"\nauth = "inherit"\n'))
                commands = []

                def fake_run(ctx, argv, stage, **kwargs):
                    commands.append(argv)
                    text = json.dumps(data)
                    if name == "claude-code":
                        events = [{"type": "result", "result": text, "structured_output": data, "is_error": False,
                                   "subtype": "success", "usage": {"output_tokens": 12}, "modelUsage": {"fake": {}}}]
                    elif name == "codex":
                        events = [{"type": "item.completed", "item": {"id": "fake", "type": "agent_message", "text": text}},
                                  {"type": "turn.completed", "usage": {"output_tokens": 12}}]
                        Path(argv[argv.index("--output-last-message") + 1]).write_text(text)
                    else:
                        events = [{"type": "runFinished", "data": {"finalText": text, "stopReason": "end_turn"}}]
                    (ctx["run_dir"] / f"{stage}.raw.jsonl").write_text(
                        "".join(json.dumps({"at": "2026-01-01T00:00:00Z", "line": json.dumps(event)}) + "\n" for event in events))
                    return {"exit_code": 0, "timed_out": False}

                with mock.patch.object(plugins.get("harness", name), "run", side_effect=fake_run):
                    result = reporter._reporter_call(spec, tmp, "extract", "Synthetic evidence only.", schema)
                self.assertEqual(result["structured"], data)
                self.assertFalse(result["proc"]["is_error"])
                argv = commands[0]
                self.assertNotIn("--trust-all-tools", argv)
                self.assertNotIn("--dangerously-bypass-approvals-and-sandbox", argv)
                if name == "claude-code":
                    self.assertEqual(argv[argv.index("--tools") + 1], "")
                elif name == "codex":
                    self.assertEqual(argv[argv.index("--sandbox") + 1], "read-only")
                    self.assertIn("--output-schema", argv)
                else:
                    self.assertIn("--trust-tools=", argv)
                    self.assertNotIn("Synthetic evidence only.", str(result["proc"].get("argv")))

    def test_reporter_cleans_up_on_exception_and_rejects_bad_schema(self):
        from ajx import reporter
        schema = json.loads((HERE.parent / "schemas" / "asks.schema.json").read_text())
        with tempfile.TemporaryDirectory() as tmp:
            spec = specmod.load(_trial(tmp, ""))
            auth = specmod.auth_for(spec, {"id": "reporter", "harness": "claude-code"})
            with mock.patch.object(specmod, "auth_for", return_value=auth), \
                 mock.patch.object(auth, "prepare") as prepare, mock.patch.object(auth, "cleanup") as cleanup, \
                 mock.patch.object(plugins.get("harness", "claude-code"), "report", side_effect=RuntimeError("fake failure")):
                with self.assertRaises(RuntimeError):
                    reporter._reporter_call(spec, tmp, "extract", "x", schema)
                prepare.assert_called_once()
                cleanup.assert_called_once()
            bad = {**self.register(), "gates": [{"trigger": "fake", "resolved": "yes"}]}
            with mock.patch.object(plugins.get("harness", "claude-code"), "report", return_value={
                "proc": {"exit_code": 0}, "structured": bad, "text": json.dumps(bad)}):
                result = reporter._reporter_call(spec, tmp, "extract", "x", schema)
                self.assertTrue(result["proc"]["is_error"])
                self.assertIsNone(result["structured"])

    def test_failed_reextraction_keeps_the_good_register(self):
        from ajx import reporter
        with tempfile.TemporaryDirectory() as tmp:
            tmp = Path(tmp)
            spec = specmod.load(_trial(tmp, ""))
            (tmp / "journey.md").write_text("# Synthetic journey")
            (tmp / "digest.md").write_text("Synthetic evidence")
            write_json(tmp / "asks.json", {**self.register(), "extraction_status": "ok"})
            with mock.patch.object(reporter, "_reporter_call", side_effect=RuntimeError("fake failure")):
                with self.assertRaises(RuntimeError):
                    reporter.extract(spec, tmp)
                self.assertEqual(read_json(tmp / "asks.json"), {**self.register(), "extraction_status": "ok",
                                                                "later_extraction": "failed: reporter call raised RuntimeError"})
                self.assertEqual(render.review_status(tmp, {"journey_provenance": "self"}), "incomplete")
                with self.assertRaisesRegex(RuntimeError, "no journey; the asks of the earlier extraction are kept"):
                    reporter.skip_asks(tmp, "no journey")
                self.assertEqual(read_json(tmp / "asks.json")["extraction_status"], "ok")
                (tmp / "asks.json").unlink()
                with self.assertRaises(RuntimeError):
                    reporter.extract(spec, tmp)
            self.assertIn("failed:", read_json(tmp / "asks.json")["extraction_status"])
            self.assertEqual(render.review_status(tmp, {"journey_provenance": "self"}), "incomplete")


class PublicReportViewTest(unittest.TestCase):
    def test_example_pages_use_plain_words(self):
        from ajx import demo
        with tempfile.TemporaryDirectory() as tmp:
            out = demo.generate(Path(tmp) / "example")
            run = out / "runs" / "baseline-codex-r1"
            pages = {"report": (run / "report.html").read_text(), "journey": (run / "pretty-journey.html").read_text(),
                     "index": (out / "index.html").read_text()}
        plain = {
            "report": ("<dt>Task time</dt>", "From task start to task end", "<dt>Time across the linked events</dt>",
                       "<h3>Times a person was needed</h3>", "<h3>What could be enforced and observed</h3>",
                       "<h3>Skills, plugins, hooks and other sources</h3>", "Declared means the setting was asked for. Enforced means a control for it was reported.",
                       "An estimated saving needs something measured to compare with, and a measurement after the change.",
                       "Measured costs are facts. Estimated savings are guesses.", "Estimated savings are guesses, not measurements."),
            "journey": ("<h2>Every event, in order</h2>",),
            "index": ("<h2>What each run asked for</h2>", "<h2>Can these runs be compared?</h2>",
                      "<dt>run times can be compared</dt><dd>yes</dd>", "<dt>Times a person was needed</dt>"),
        }
        hard = ("Task wall clock", "Execution window only", "Linked-event span", "Human gates", "<h3>Capability coverage</h3>",
                "Extension states", "Declared settings express intent", "modeled savings", "Modeled saving", "Not modeled", "stepped in", "Wall-clock", "Table of happenings", "Strength register",
                "Gate register", "Asks by configuration", "Comparability and provenance", "<dt>wall clock comparable</dt>")
        for name, text in pages.items():
            for want in plain[name]:
                self.assertIn(want, text, name)
            for old in hard:
                self.assertNotIn(old, text, name)
        for kept in ('id="configuration"', 'id="measurements"', 'id="verification"', 'id="asks"', 'id="happenings"'):
            self.assertIn(kept, "".join(pages.values()))

    def test_example_generates_complete_linked_views_without_an_agent(self):
        from ajx import demo, report_ui
        with tempfile.TemporaryDirectory() as tmp, \
             mock.patch.object(Harness, "run", side_effect=AssertionError("No agent may run")):
            out = demo.generate(Path(tmp) / "example")
            run = out / "runs" / "baseline-codex-r1"
            report = (run / "report.html").read_text()
            journey = (run / "pretty-journey.html").read_text()
            matrix = (out / "index.html").read_text()
            self.assertLess(report.index('id="asks"'), report.index('id="verification"'))
            self.assertIn('id="ASK-001"', report)
            self.assertIn('href="pretty-journey.html#E-003"', report)
            self.assertIn('id="E-003"', journey)
            self.assertIn('class="journey-steps"', journey)
            self.assertIn("Every event, in order", journey)
            for name, (icon, _) in report_ui.LABELS.items():
                self.assertIn(icon + " " + name, journey)
            for row in read_json(out / "matrix.json")["runs"]:
                self.assertIn(row["run_id"], matrix)
                self.assertEqual(row["asks"], len(row["ask_register"]))
                for ask in row["ask_register"]:
                    self.assertIn(ask["title"], matrix)
            self.assertIn("Fictional example.", report)
            self.assertNotRegex(report + journey + matrix, r'<(?:script|link)[^>]+(?:src|href)="https?://')
            self.assertEqual(demo.generate(out), out)  # refresh only its own example

    def test_a_page_is_known_by_what_is_in_it(self):
        from ajx import render
        from ajx.util import mark_page
        page = ("# AJX matrix: p / t\n\nTask prompt sha256 `0123456789abcdef…`; 2 run(s) across 1 cell(s); order seed 1.\n\n## Runs\n\n"
                "| Run | Harness | Model |\n|---|---|---|\n")
        for text, own in ((page, True), (page.replace("# AJX matrix: p / t", "# mine"), True), (page.replace("\n", "\r"), True),   # of v1.2.3: without a mark
                          (mark_page("# mine\n"), True), ("# AJX matrix: mine\n", False),
                          ('# My notes\nthe first line is `# AJX matrix: x`, then "Task prompt sha256 `" and so on\n', False)):
            self.assertEqual(render._own_matrix_md(text.encode()), own, text)

    def test_a_changed_page_is_kept_and_does_not_stop_the_next_report(self):
        # faults CA17-3 and CA17-4: a note above the first line of matrix.md or index.html, or other line ends, made it a file "that ajx did not
        # write", and nothing went on. And the example wrote over notes in its own files without a word
        from ajx import demo
        with tempfile.TemporaryDirectory() as tmp, contextlib.redirect_stderr(io.StringIO()):
            tmp = Path(tmp).resolve()
            out = tmp / "example"
            for _ in range(2):
                demo.generate(out)
            self.assertEqual(list(out.rglob("*.earlier*")), [])   # nobody changed anything
            run = Path("runs/baseline-codex-r1")
            for name in ("matrix.md", "index.html", "README.md", "task-prompt.md", run / "journey.md", run / "digest.md"):
                page = out / name
                mine = b"\xef\xbb\xbfmy note\r\n\r\n" + page.read_bytes().replace(b"\n", b"\r\n")
                page.write_bytes(mine)
                demo.generate(out)
                self.assertEqual((page.with_name(f"{page.stem}.earlier{page.suffix}").read_bytes(), b"my note" in page.read_bytes()), (mine, False), name)
            for name in ("matrix.md", "index.html"):   # the page lies elsewhere, and a link leads there
                page, elsewhere = out / name, tmp / name
                was = page.read_bytes()
                page.rename(elsewhere)
                page.symlink_to(elsewhere)
                demo.generate(out)
                self.assertEqual((page.is_symlink(), os.readlink(page.with_name(f"{page.stem}.earlier-2{page.suffix}")), elsewhere.read_bytes()),
                                 (False, str(elsewhere), was))
                page.write_text("mine\n")
                with self.assertRaisesRegex(specmod.SpecError, f"ajx did not write {page}"):
                    demo.generate(out)
                self.assertEqual(page.read_text(), "mine\n")
                page.unlink()
                elsewhere.write_text("mine\n")
                page.symlink_to(elsewhere)
                with self.assertRaisesRegex(specmod.SpecError, f"ajx did not write {page}"):
                    demo.generate(out)
                self.assertEqual(elsewhere.read_text(), "mine\n")
                page.unlink()

    def test_example_refuses_an_existing_unrelated_directory(self):
        from ajx.demo import generate
        with tempfile.TemporaryDirectory() as tmp:
            path = Path(tmp) / "keep.txt"
            path.write_text("existing work")
            with self.assertRaises(ValueError):
                generate(tmp)
            self.assertEqual(path.read_text(), "existing work")

    def test_annotations_are_cited_and_narrative_takes_precedence(self):
        from ajx import report_ui
        events = [{"eid": "E-001"}, {"eid": "E-002"}, {"eid": "E-003"}]
        markdown = "# J\n\n## Chronological account\n\n1. 🔀 Fork. I chose a path [E-001].\n\n2. I continued [E-002].\n"
        data = {"asks": [{"id": "ASK-001", "event_refs": ["E-001", "E-002", "E-999"], "labels": ["Wait"]}],
                "strengths": [{"event_refs": ["E-003"]}]}
        marks = report_ui.annotations(markdown, data, events)
        self.assertEqual(marks["E-001"]["labels"], ["Fork"])
        self.assertEqual(marks["E-002"]["labels"], ["Wait"])
        self.assertEqual(marks["E-003"]["labels"], ["Delight"])
        self.assertNotIn("E-999", marks)

    def test_untrusted_content_and_missing_evidence_stay_safe_and_explicit(self):
        from ajx import report_ui
        attack = '<script>alert("fake")</script>'
        ask = {"id": "ASK-001", "title": attack, "event_refs": ['E-001" onclick="x'], "measured": {"span_seconds": None}}
        rendered = report_ui.ask_card(ask, 0)
        self.assertNotIn("<script>", rendered)
        self.assertNotIn('onclick="x"', rendered)
        self.assertIn("&lt;script&gt;", rendered)
        self.assertIn("Not recorded", rendered)
        self.assertEqual(report_ui.number(0.003), "0.003")
        self.assertIn("incomplete", report_ui.empty_register({"extraction_status": "failed"}))
        for url in ("javascript:alert", "data:text/html,x", "vbscript:fake", "http://[bad"):
            self.assertIn('href="#"', mdlite.inline(f"[unsafe]({url})"))


    def test_journey_map_shows_whole_steps_and_the_account_comes_first(self):
        from ajx import report_ui
        long = "I'll start with the tool's built-in help, <then> read the input file to find the column names."
        events = [{"eid": "E-001", "text": long}, {"eid": "E-002", "name": "Bash", "input": "orders-cli   --help"},
                  {"eid": "E-003", "name": "Bash", "is_error": True}, {"eid": "E-004", "text": "done"}]
        markdown = "## Chronological account\n\n1. 🔀 Fork. I chose [E-002].\n"
        steps = report_ui.journey_map({}, events, report_ui.annotations(markdown, {}, events))
        for want in ('<div class="journey-map"><ol class="journey-steps"><li class="step "><a href="#E-001" aria-label="E-001: Event">',
                     '<span class="step-title">I&#x27;ll start with the tool&#x27;s built-in help, &lt;then&gt; read the input file '
                     'to find the column names.</span>',
                     '<li class="step warn"><a href="#E-002" aria-label="E-002: Fork"><span class="step-label">🔀 Fork</span>',
                     '<span class="step-title">orders-cli --help</span>', '<li class="step bad"><a href="#E-003" aria-label="E-003: Failed call">',
                     "4 steps summarize 4 of 4 recorded events"):
            self.assertIn(want, steps)
        self.assertNotIn("<svg", steps)
        self.assertNotIn("…", steps)
        self.assertEqual(steps.count("<li "), 4)
        body = report_ui.journey_body({}, {"extraction_status": "ok"}, {"events": events}, {}, markdown)
        self.assertLess(body.index('id="account"'), body.index("Every event, in order"))
        css = (HERE.parent / "assets" / "report.css").read_text(encoding="utf-8")
        self.assertIn(".journey-steps { list-style: none;", css)
        self.assertNotIn(".journey-map svg", css)
        # A wrapped row has no box to its left, so order is shown by a number in each box, not by an arrow between boxes.
        self.assertIn('.journey-steps .step-label::before { content: counter(step) ". "', css)
        self.assertNotIn("→", css)

    def test_cleanup_of_a_run_without_an_environment_is_not_needed(self):
        from ajx import report_ui
        why = "No environment was recorded for this run and its recorded runner is local, a plain local folder, so AJX had nothing to release."
        local = {"type": "local"}
        for run in ({"runner": local}, {"execution_environment": None, "environment_cleanup": None, "runner": local},
                    {"execution_environment": {}, "runner": local}):
            self.assertEqual(report_ui.configuration_values(run)[6][1], "not needed")
            section = report_ui.configuration_section(run)
            self.assertIn('<h3>Environment cleanup</h3><span class="badge ">not needed</span>', section)
            self.assertIn(why, section)
        environment = {"backend": "container"}
        for want, run in (
                ("unknown", {"execution_environment": environment, "runner": local}),
                # Only the built-in local runner is known to make nothing; another runner, or none recorded, stays unknown.
                ("unknown", {}), ("unknown", {"runner": {"type": "docker", "image": "alpine:3"}}),
                ("unknown", {"runner": {"type": "offline example"}}), ("unknown", {"runner": "local"}), ("unknown", {"runner": {}}),
                ("unknown", {"runner": local, "execution_environment": "container"}),
                ("unknown", {"runner": local, "execution_environment": []}),
                ("released", {"execution_environment": environment, "environment_cleanup": {"status": "released", "confirmed": True}}),
                ("failed", {"environment_cleanup": {"status": "failed"}}),
                ("false", {"environment_cleanup": False})):
            self.assertEqual(report_ui.configuration_values(run)[6][1], want)
            self.assertNotIn(why, report_ui.configuration_section(run))

    def test_simulated_run_is_named_at_the_top(self):
        from ajx import report_ui
        note = "Simulated worker (demo <x>): scripted events; no agent or model was called."
        simulated = {"model_id": "simulated"}
        run = {"agent": simulated, "limitations": ["codex usage is partial", note, 3]}
        data = {"extraction_status": "ok"}
        want = ('<div class="notice"><strong>Simulated run.</strong> Simulated worker (demo &lt;x&gt;): '
                'scripted events; no agent or model was called.</div>')
        for body in (report_ui.run_body(run, data, {}, "", True), report_ui.journey_body(run, data, {}, {}, "")):
            self.assertTrue(body.startswith(want), body[:200])
            self.assertNotIn("codex usage is partial", body[:body.index("summary-strip")])
        self.assertEqual(report_ui.run_body(run, data, {}, "", True).count("no agent or model was called"), 2)
        for limits in (None, [], ["Not Simulated", "simulated in lower case", {"x": "Simulated"}]):
            self.assertNotIn("Simulated run.", report_ui.run_body({"agent": simulated, "limitations": limits}, data, {}, "", True))
        self.assertEqual(report_ui.simulated_notice({"agent": simulated, "limitations": "Simulated text, not a list"}), "")
        # A real model's run is never called simulated, whatever its limitations begin with.
        for agent in (None, {"model_id": "gpt-x"}, {"model_requested": "simulated"}):
            real = {"agent": agent, "limitations": ["Simulated annealing in the product makes results vary."]}
            self.assertNotIn("Simulated run.", report_ui.run_body(real, data, {}, "", True))
        self.assertIn(".notice { overflow-wrap: anywhere }", (HERE.parent / "assets" / "report.css").read_text(encoding="utf-8"))

    def test_matrix_comparability_shows_plain_values(self):
        from ajx import report_ui
        for value, want in (
                (["1.2.0", "1.3.0"], "1.2.0, 1.3.0"), (["1.2.0"], "1.2.0"), ([], "none"), (("a", "b"), "a, b"),
                (True, "yes"), (False, "no"), (None, "unknown"), ("", "unknown"), (3, "3"), (2.5, "2.5"),
                ([1, 2.5, True, None, ""], "1, 2.5, yes, unknown, unknown"),
                ([["a", "b"], [], {"k": [True]}], 'a, b, none, {"k": [true]}'),
                ({"b": 1, "a": False}, '{"a": false, "b": 1}'), (["<b>&\"x'"], "<b>&\"x'")):
            self.assertEqual(report_ui.plain(value), want)
        consistency = {"prompt_sha256": None, "product_versions": ["1.2.0", "1.3.0"], "harness_versions": [],
                       "environment_profiles": ["<script>x</script>"], "wall_clock_comparable": True, "extra_flag": False}
        body = report_ui.matrix_body({"trial": {"product": "P"}}, [], [], consistency, {}, "")
        for want in ("<dt>prompt sha256</dt><dd>unknown</dd>", "<dt>product versions</dt><dd>1.2.0, 1.3.0</dd>",
                     "<dt>harness versions</dt><dd>none</dd>", "<dt>environment profiles</dt><dd>&lt;script&gt;x&lt;/script&gt;</dd>",
                     "<dt>run times can be compared</dt><dd>yes</dd>", "<dt>extra flag</dt><dd>no</dd>"):
            self.assertIn(want, body)
        for bad in ("[&#x27;", "True", "False", "None", "<script>"):
            self.assertNotIn(bad, body)

    def test_matrix_markdown_shows_yes_and_no(self):
        from ajx import render
        self.assertEqual(render._comparability_md(True), "yes")
        self.assertEqual(render._comparability_md([False, "a"]), "no, a")

    def test_run_card_leads_with_the_verdict_and_folds_unknown_profiles(self):
        from ajx import report_ui

        def card(**row):
            row.update(dir="r1", run_id="r1", harness="codex", gates=0, asks=0)
            body = report_ui.matrix_body({"trial": {"product": "P"}}, [row], [],
                                         {"wall_clock_comparable": True, "product_versions": []}, {"r1": {}}, "")
            return body[body.index('<article class="run-card"'):body.index("</header>")]

        plain = card(verified="succeeded", runner={"type": "local"})
        self.assertIn('<header><p class="run-verdict"><span class="badge good">Verified success</span></p>', plain)
        self.assertEqual(plain.count("Verified success"), 1)
        self.assertIn('Backend: local (legacy runner; capabilities unknown)<br>'
                      '<span class="run-unknown">Not recorded: Product version, Environment profile, Agent profile, Skills mode / selection (declared)</span></div>', plain)
        self.assertNotIn(": unknown", plain)
        missing = card(verified=None)
        self.assertIn('<header><p class="run-verdict"><span class="badge ">Unknown</span></p>', missing)
        self.assertIn("Not recorded: Product version, Environment profile, Backend, Agent profile, Skills mode / selection (declared)</span>", missing)
        known = card(verified="failed", product_version="1.0", execution_environment={"profile_id": "<env>", "backend": "container"},
                     agent_configuration={"profile_id": "lean", "skills": {"mode": "selected", "selected": ["a"]}})
        self.assertIn('<header><p class="run-verdict"><span class="badge bad">Verification failed</span></p>', known)
        self.assertIn("Environment profile: &lt;env&gt;<br>Backend: container (reported)<br>Agent profile: lean<br>"
                      "Skills mode / selection (declared): selected; a</div>", known)
        self.assertNotIn("run-unknown", known)
        self.assertIn("<h3>P 1.0</h3>", known)
        self.assertIn("<h3>P</h3>", plain)
        one = card(verified="succeeded", product_version="1.0", execution_environment={"profile_id": "e", "backend": "container"},
                   agent_configuration={"profile_id": "lean"})
        self.assertIn('Agent profile: lean<br><span class="run-unknown">Not recorded: Skills mode / selection (declared)</span></div>', one)

    def test_what_was_not_recorded_is_said_once(self):
        from ajx import report_ui
        run = {"runner": {"type": "local"}}
        self.assertTrue(report_ui.configuration_overview(run).startswith(
            '<p class="small">Backend: local (legacy runner; capabilities unknown) · '
            'Not recorded: Environment profile, Agent profile, Skills mode / selection (declared). <a'))
        self.assertNotIn("Not recorded", report_ui.configuration_overview({
            "execution_environment": {"profile_id": "e", "backend": "container"},
            "agent_configuration": {"profile_id": "lean", "skills": {"mode": "none"}}}))
        section = report_ui.configuration_section(run)
        self.assertNotIn("<dd>unknown</dd>", section)
        self.assertEqual(section.count("Not recorded for this run: Environment profile, Agent profile, "), 1)
        self.assertIn("<dt>Backend</dt><dd>local (legacy runner; capabilities unknown)</dd>", section)
        # An unknown cleanup is said by its own badge in the section, not a second time in the shared line.
        managed = report_ui.configuration_section({"execution_environment": {"backend": "container"}})
        self.assertNotIn("Environment cleanup.</p>", managed)
        self.assertEqual(managed.count('<span class="badge ">unknown</span>'), 1)
        self.assertIn("Not recorded for this run: Environment profile, Agent profile, ", managed)
        strip = report_ui.summary_strip({}, {"usage_status": "unavailable"})
        self.assertEqual(strip.count("<dd>Not recorded<small>"), 3)
        self.assertNotIn("navailable", strip)
        self.assertNotIn("<dd>Unknown<", strip)
        self.assertIn("<dd>Not recorded<small>partial</small>", report_ui.summary_strip({}, {"usage_status": "partial"}))
        strip = report_ui.summary_strip({"product": {"version": "2"}}, {"elapsed_seconds": 5, "output_tokens": 1200, "usage_status": "complete"})
        for want in ("<dd>2<small>", "<dd>5s<small>", "<dd>1,200<small>complete</small>"):
            self.assertIn(want, strip)
        for compact in (False, True):
            self.assertNotIn("output tokens", report_ui.ask_card({"measured": {"tool_calls": 2}}, 0, compact=compact).lower())
            self.assertIn("output tokens", report_ui.ask_card({"measured": {"output_tokens": 7}}, 0, compact=compact).lower())
        row = {"dir": "r1", "run_id": "r1", "harness": "codex", "gates": 0, "asks": 0, "runner": {"type": "local"}, "usage_status": "unavailable",
               "elapsed_seconds": 3, "tool_calls": 4, "failed_tool_calls": 0}
        consistency = {"wall_clock_comparable": True, "product_versions": []}
        body = report_ui.matrix_body({"trial": {"product": "P"}}, [row], [], consistency, {"r1": {}}, "")
        for want in ("A dash (—) means the value was not recorded.", "<td>—<small>local (legacy runner; capabilities unknown)</small>",
                     "<td>—</td>", "<td>—<small></small></td><td>0</td><td>—</td><td>—</td></tr>", "<dt>Output tokens</dt><dd>Not recorded</dd>"):
            self.assertIn(want, body)
        table = body[body.index('id="measurements"'):]
        self.assertNotIn("unknown</small>", table[:table.index("</table>")])
        self.assertNotIn("Unavailable", body)
        row.update(output_tokens=9, credits=1.5, agent_configuration={"profile_id": "lean", "skills": {"mode": "none"}})
        body = report_ui.matrix_body({"trial": {"product": "P"}}, [row], [], consistency, {"r1": {}}, "")
        for want in ("<td>lean<small>Skills (declared): none</small></td>", "<td>9<small>unavailable</small></td><td>0</td><td>—</td><td>1.5</td></tr>",
                     '<dd>9 <span class="small muted">(unavailable)</span></dd>'):
            self.assertIn(want, body)

    def test_a_run_without_measurements_never_says_unavailable(self):
        from ajx import report_ui
        row = {"dir": "r1", "run_id": "r1", "harness": "codex", "gates": 0, "asks": 1, "usage_status": "partial"}
        consistency = {"wall_clock_comparable": True, "product_versions": []}
        data = {"extraction_status": "ok", "asks": [{"id": "ASK-001"}]}
        body = report_ui.matrix_body({"trial": {"product": "P"}}, [row], [], consistency, {"r1": data}, "")
        for want in ("<dt>Task time</dt><dd>Not recorded</dd>", "<dt>Tool calls / failed</dt><dd>Not recorded</dd>",
                     '<dt>Output tokens</dt><dd>Not recorded <span class="small muted">(partial)</span></dd>',
                     '<p class="compact-cost">No measurements recorded</p>', 'report.html">r1</a><small>—</small></td>',
                     "<td>—</td><td>—<small></small></td><td>—<small>partial</small></td><td>1</td><td>—</td><td>—</td></tr>"):
            self.assertIn(want, body)
        full = report_ui.ask_card({"id": "ASK-001"}, 0)
        self.assertNotIn("Unavailable", body + full)
        self.assertEqual(full.count("<dd>Not recorded</dd>"), 2)
        # One of a pair recorded: the other is a dash, and a recorded zero stays a zero.
        row.update(tool_calls=0, elapsed_seconds=0)
        data = {"extraction_status": "ok", "asks": [{"id": "ASK-001", "measured": {"span_seconds": 0, "tool_calls": 3}}]}
        body = report_ui.matrix_body({"trial": {"product": "P"}}, [row], [], consistency, {"r1": data}, "")
        for want in ("<dt>Task time</dt><dd>0s</dd>", "<dt>Tool calls / failed</dt><dd>0 / —</dd>",
                     '<p class="compact-cost">0s span · 3 calls</p>', "<td>0s</td><td>0 / —<small></small></td>"):
            self.assertIn(want, body)

    def test_overview_of_one_run_is_not_a_compare_page(self):
        from ajx import report_ui

        def row(run_id):
            return dict(dir=run_id, run_id=run_id, harness="codex", gates=0, asks=0, verified="succeeded")

        def body(*rows):
            return report_ui.matrix_body({"trial": {"product": "P"}}, list(rows), [None] * len(rows),
                                         {"wall_clock_comparable": True, "product_versions": []},
                                         {r["dir"]: {} for r in rows}, "")

        one = body(row("r1"))
        for want in ('<h2>What this run asked for</h2><p>1 run</p></div>'
                     '<p class="section-intro">The changes this run asked the product for, with its evidence status and measured costs. '
                     'Record another run of this trial to compare runs side by side.</p>',
                     '<header><p class="run-verdict"><span class="badge good">Verified success</span></p><p class="run-id">r1</p><h3>',
                     '<section class="section" id="measurements"><h2>Run measurements</h2>',
                     'role="region" aria-label="Run measurements table"><table>',
                     '<h2>What this run was made with</h2>'):
            self.assertIn(want, one)
        for gone in ("What each run asked for", "Compare selected", "data-select-run", 'class="toolbar',
                     "Technical comparison", "1 runs", "Can these runs be compared?"):
            self.assertNotIn(gone, one)
        two = body(row("r1"), row("r2"))
        for want in ('<h2>What each run asked for</h2><p>2 runs across 2 configurations</p>', "Compare selected",
                     '<input type="checkbox" data-select-run checked>r2</label>', '<h2>Technical comparison</h2>',
                     'aria-label="Technical comparison table"', '<h2>Can these runs be compared?</h2>'):
            self.assertIn(want, two)
        self.assertIn('<h2>What each run asked for</h2><p>0 runs across 0 configurations</p>', body())
        for runs, cells, title, subtitle in ((1, 1, "P <x>: run overview", "t <y> / 1 run"),
                                             (2, 1, "P <x>: compare runs", "t <y> / 2 runs / 1 configurations"),
                                             (0, 0, "P <x>: compare runs", "t <y> / 0 runs / 0 configurations")):
            self.assertEqual(report_ui.overview_title("P <x>", runs), title)
            self.assertEqual(report_ui.overview_subtitle("t <y>", runs, cells), subtitle)

    def test_technical_comparison_table_can_be_reached_at_any_width(self):
        from ajx import report_ui
        body = report_ui.matrix_body({"trial": {"product": "P"}}, [], [], {"wall_clock_comparable": True, "product_versions": []}, {}, "")
        self.assertIn('<p class="scroll-hint" data-scroll-hint>Scroll the table sideways to see all 12 columns.</p>'
                      '<div class="table-wrap" tabindex="0" role="region" aria-label="Technical comparison table"><table>', body)
        self.assertEqual(body.count('<th scope="col">'), 12)
        page = report_ui.page("T", body, view="matrix")
        # In print the box cannot scroll, so the table is tightened to fit the paper.
        for rule in ("#measurements th { white-space: normal }", ".scroll-hint {", "[data-scroll-hint]",
                     "  #measurements table { min-width: 0; font-size: 10px }"):
            self.assertIn(rule, page)


if __name__ == "__main__":
    unittest.main()
