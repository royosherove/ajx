"""What reaches an agent: the task text as text, a long text, and the cell's own settings. The agents are
stand-ins that read their command line as the real programs do (fixtures/agent-standin)."""

import json
import os
import shutil
import subprocess
import sys
import tempfile
import unittest
from pathlib import Path
from unittest import mock

sys.dont_write_bytecode = True
ROOT = Path(__file__).resolve().parents[1]
sys.path.insert(0, str(ROOT / "lib"))

import _guard  # noqa: F401, E402  (no test starts a real agent program)
import _testenv  # noqa: F401, E402  (own HOME, TMPDIR and sign-in variables)
from ajx import plugins, render, spec as specmod  # noqa: E402
from ajx.builtin.codex import Codex  # noqa: E402
from ajx.builtin.generic import Declarative  # noqa: E402
from ajx.wrapper_prefix import text_in_line  # noqa: E402

PROGRAMS = {"kiro-cli": "kiro-cli", "gemini-cli": "gemini", "cursor-agent": "cursor-agent", "copilot-cli": "copilot",
            "codex": "codex", "claude-code": "claude", "other": "other"}
OTHER = '[adapters.other]\nexecute = ["other", "{prompt}"]\nversion = ["other", "--version"]\n'
BULLETS = "- Create made.txt\n- Then stop\n"
FRONT = "---\ntitle: a task\n---\nCreate made.txt\n"


class AgentCommandsTest(unittest.TestCase):
    def setUp(self):
        temp = tempfile.TemporaryDirectory(prefix="ajx-agent-commands-")
        self.addCleanup(temp.cleanup)
        self.root = Path(temp.name).resolve()
        self.bin, self.record = self.root / "bin", self.root / "record.jsonl"
        self.bin.mkdir()
        for program in PROGRAMS.values():
            shutil.copy(ROOT / "tests" / "fixtures" / "agent-standin", self.bin / program)
        (self.bin / "python3").symlink_to(sys.executable)

    def trial(self, cells, prompt="Create made.txt\n", reporter="kiro-cli", name="t"):
        folder = self.root / name
        folder.mkdir(exist_ok=True)
        (folder / "task-prompt.md").write_text(prompt, encoding="utf-8")
        path = folder / "trial.toml"
        path.write_text(f"""
[trial]
id = "t"
product = "demo"
workspace_root = {json.dumps(str(self.root / "ws"))}
output_dir = "out"
timeout_seconds = 60
shell_startup = "skip"
[task]
prompt_file = "task-prompt.md"
[[verify]]
name = "made"
run = "test -f made.txt"
[reporter]
harness = "{reporter}"
{OTHER}
{cells}
""", encoding="utf-8")
        return path

    def ajx(self, *args, **env):
        done = subprocess.run([sys.executable, "-I", str(ROOT / "bin" / "ajx"), *map(str, args)], capture_output=True, text=True,
                              timeout=120, stdin=subprocess.DEVNULL,
                              env={**os.environ, "PATH": f"{self.bin}{os.pathsep}{os.environ['PATH']}",
                                   "STANDIN_REC": str(self.record), **env})
        return done.returncode, done.stdout + done.stderr

    def calls(self):
        lines = self.record.read_text(encoding="utf-8").splitlines() if self.record.exists() else []
        self.record.unlink(missing_ok=True)
        return [json.loads(line) for line in lines]

    def state(self, trial, run):
        return json.loads((trial.parent / "out" / "runs" / run / "state.json").read_text())

    def test_a_text_that_starts_with_a_dash_reaches_every_agent(self):
        for name in ("kiro-cli", "gemini-cli", "cursor-agent", "copilot-cli", "codex"):
            for kind, text in (("bullets", BULLETS), ("front", FRONT), ("long", "- made.txt " + "word " * 40_000)):
                with self.subTest(agent=name, text=kind):
                    trial = self.trial(f'[[cells]]\nid = "c"\nharness = "{name}"\n', text, name=f"{name}-{kind}")
                    code, said = self.ajx("run", trial, "--stages", "prepare,execute,verify,teardown")
                    worker = self.calls()[0]
                    self.assertEqual((code, worker["prompt"].strip()), (0, text.strip()), said)
                    self.assertEqual(json.loads((trial.parent / "out/runs/c-r1/verify.json").read_text())["outcome"], "succeeded")
                    self.assertNotIn("word word", json.dumps(self.state(trial, "c-r1")))

    def test_an_ordinary_text_stays_an_argument(self):
        for name, flag in (("kiro-cli", []), ("gemini-cli", ["-p"]), ("cursor-agent", []), ("copilot-cli", ["-p"])):
            trial = self.trial(f'[[cells]]\nid = "c"\nharness = "{name}"\n', name=name)
            self.ajx("run", trial, "--stages", "prepare,execute")
            worker = self.calls()[0]
            at = worker["argv"].index("<prompt>")
            self.assertEqual((worker["stdin"], worker["argv"][at - len(flag):at]), (False, flag), name)

    def test_the_cells_own_args_can_end_the_options(self):
        for prompt, extra in ((BULLETS, ""), ("Create made.txt\n", 'permission_args = ["--trust-tools=fs_read"]')):
            trial = self.trial(f'[[cells]]\nid = "c"\nharness = "kiro-cli"\nargs = ["--"]\n{extra}\n', prompt, name="d" + str(len(extra)))
            self.ajx("run", trial, "--stages", "prepare,execute")
            self.assertEqual(self.calls()[0]["prompt"].strip(), prompt.strip())

    def test_a_plugin_that_builds_on_an_agent_answers_for_itself(self):
        cell = '[[cells]]\nid = "{0}"\nharness = "team"\nauth = "inherit"\npermission_mode = "plan"\neffort = "{0}"\n'
        trial = self.trial(cell.format("low") + cell.format("high"))
        (trial.parent / "plugins").mkdir()
        (trial.parent / "plugins" / "team.py").write_text(
            "from ajx.builtin.gemini_cli import GeminiCli\nfrom ajx.plugins import register\n"
            "@register('harness', 'team')\nclass Team(GeminiCli):\n    pass\n")
        code, said = self.ajx("validate", trial)
        self.assertEqual(code, 0, said)
        self.assertNotIn("has no effect", said)
        self.assertNotIn("same command", said)

    def test_a_long_kiro_run_ends_with_its_asks(self):
        trial = self.trial('[[cells]]\nid = "c"\nharness = "kiro-cli"\n')
        code, said = self.ajx("run", trial, "--no-synthesis", STANDIN_CALLS="250")
        worker, narrator, reporter = self.calls()
        self.assertGreater(len(reporter["prompt"]), 131_072)
        self.assertGreater(len(narrator["prompt"]), 131_072)
        run = trial.parent / "out" / "runs" / "c-r1"
        self.assertEqual((code, json.loads((run / "asks.json").read_text())["extraction_status"]), (0, "ok"), said)
        self.assertIn("self-narrated", self.state(trial, "c-r1")["journey_provenance"])

    def test_codex_tells_its_own_journey(self):
        trial = self.trial('[[cells]]\nid = "c"\nharness = "codex"\n', reporter="codex")
        code, said = self.ajx("run", trial, "--no-synthesis")
        self.assertEqual((code, len(self.calls())), (0, 3), said)
        self.assertIn("self-narrated", self.state(trial, "c-r1")["journey_provenance"])

    def test_what_the_account_goes_without_is_said_and_the_way_out_reaches_it(self):
        cell = '[[cells]]\nid = "c"\nharness = "{}"\nauth = "me"\n{}\n[auth.me]\ntype = "inherit"\n{}\n'
        said_so = "cell c: args go to the worker only"
        for name, option in (("claude-code", "--settings"), ("codex", "--profile"), ("kiro-cli", "--agent"),
                             ("gemini-cli", "--extensions"), ("cursor-agent", "--endpoint")):
            args = f'args = ["{option}", "corp"]'
            with self.subTest(agent=name):
                trial = self.trial(cell.format(name, args, ""), name=f"{name}-lost")
                for command in ("validate", "doctor", "run"):
                    said = self.ajx(command, trial, *(["--no-synthesis"] if command == "run" else []))[1]
                    self.assertEqual(said.count(said_so), 1, (command, said))
                    self.assertIn('args = [...] in [auth.me] (type = "inherit")', said)
                self.assertEqual([option in call["argv"] for call in self.calls()[:2]], [True, False])
                self.assertNotIn(said_so, self.ajx("run", trial, "--stages", "extract")[1])
                self.calls()
                trial = self.trial(cell.format(name, 'model = "small"', args), name=f"{name}-kept")
                self.assertNotIn(said_so, self.ajx("validate", trial)[1])
                said = self.ajx("run", trial, "--no-synthesis")[1]
                self.assertNotIn(said_so, said)
                for call in self.calls()[:2]:
                    at = call["argv"].index(option)
                    self.assertEqual((call["argv"][at + 1], "small" in call["argv"]), ("corp", True), call["argv"])
                self.assertIn("self-narrated", self.state(trial, "c-r1")["journey_provenance"], said)
        for name in ("copilot-cli", "other"):   # no such call; an adapter's own table says what it gets
            trial = self.trial(cell.format(name, 'args = ["--model", "small"]', ""), name=name)
            self.assertNotIn(said_so, self.ajx("validate", trial)[1])

    def test_a_key_never_goes_to_another_address_than_the_workers(self):
        cell = '[[cells]]\nid = "c"\nharness = "codex"\nauth = "corp"\nconfig = "{}"\n{}\n[auth.corp]\ntype = "openai-api"\n{}\n'
        choose = "the cell's own options choose where Codex sends its calls"
        for config, args, stopped in (
                ("user", ["--profile", "corp"], True), ("clean", ["-pcorp"], True), ("user", ["--oss"], True),
                ("user", ["--local-provider=ollama"], True), ("user", ["-c", 'model_provider="corp"'], True),
                ("user", ['-cmodel_provider="corp"'], True), ("user", ["--config=profile=corp"], True),
                ("user", ["-c", "model_providers = {}"], True), ("user", ["--ignore-user-config"], True),
                ("clean", ["--ignore-user-config"], False), ("user", ["-m", "profile-model"], False),
                ("user", ["-c", 'model_reasoning_effort="low"'], False), ("user", ["--add-dir", "/x/model_provider"], False)):
            with self.subTest(config=config, args=args):
                trial = self.trial(cell.format(config, f"args = {json.dumps(args)}", ""))
                for command in ("validate", "run"):
                    code, said = self.ajx(command, trial, OPENAI_API_KEY="made-up")
                    self.assertEqual((choose in said, code == 0 or not stopped), (stopped, not stopped), said)
                self.assertEqual(self.calls() == [], stopped)
                shutil.rmtree(trial.parent / "out", ignore_errors=True)
        other = cell.replace("openai-api", "inherit")   # the key is the caller's own
        for args, env, stopped in ((["--oss"], {"CODEX_API_KEY": "made-up"}, True), (["-c", "profiles.x.model_provider=y"], {"CODEX_API_KEY": "made-up"}, True),
                                   (["--oss"], {}, False), (["--add-dir", "/x"], {"CODEX_API_KEY": "made-up"}, False)):
            said = self.ajx("validate", self.trial(other.format("user", f"args = {json.dumps(args)}", "")), **env)[1]
            self.assertEqual((choose in said, "args go to the worker only" in said), (stopped, not stopped), said)
        apart = self.trial(other.format("user", 'args = ["--oss"]\nrunner = { type = "docker", image = "x" }', ""))
        self.assertNotIn(choose, self.ajx("validate", apart, CODEX_API_KEY="made-up")[1])
        limits = self.trial(cell.format("user", 'permission_args = ["--profile", "corp"]', ""))
        self.assertIn(choose, self.ajx("validate", limits)[1])
        kept = self.trial(cell.format("user", "", 'args = ["--profile", "corp"]'), name="kept")
        code, said = self.ajx("run", kept, "--no-synthesis", OPENAI_API_KEY="made-up")
        self.assertEqual((code, ["--profile" in call["argv"] for call in self.calls()[:2]]), (0, [True, True]), said)

    def test_codex_resumes_in_an_environment_that_does_not_get_the_callers_key(self):
        auth = plugins.get("auth", "inherit")({})
        auth.profile = "me"
        codex, ctx = Codex(), {"cell": {"id": "c", "args": ["--oss"], "config": "clean"}, "auth": auth, "env": {}, "config_dir": "x"}
        with mock.patch.dict(os.environ, CODEX_API_KEY="made-up"), mock.patch.object(codex, "run", return_value={}) as run, \
                mock.patch.object(codex, "stage_state", return_value={"session_id": "sid"}):
            codex.narrate({**ctx, "environment_profile": {"backend": "local"}}, "tell")
            self.assertEqual(run.call_count, 1)
            with self.assertRaisesRegex(RuntimeError, "could go to another address"):
                codex.narrate(ctx, "tell")
            self.assertEqual(run.call_count, 1)

    def test_a_reporters_key_goes_nowhere_but_to_its_own_address(self):
        cell = '[[cells]]\nid = "c"\nharness = "{0}"\nconfig = "user"\nauth = "inherit"\n{1}\n'
        table = '[auth.report]\ntype = "{}"\nenv = {{ {} = "https://gateway.example/v1" }}\n'
        corp = 'model_provider = "corp"\n[model_providers.corp]\nbase_url = "https://gateway.example/v1"\n'
        claude = json.dumps({"env": {"ANTHROPIC_BASE_URL": "https://gateway.example/v1"}})
        own_key = json.dumps({"env": {"ANTHROPIC_BASE_URL": "https://gateway.example/v1", "ANTHROPIC_AUTH_TOKEN": "another"}})
        env = {"OPENAI_API_KEY": "made-up", "ANTHROPIC_API_KEY": "made-up", "HOME": str(self.root / "own")}
        reads = "this agent does not read that file"
        for agent, kind, variable, file, text, says in (
                ("codex", "openai-api", "OPENAI_BASE_URL", ".codex/config.toml", corp + 'env_key = "OPENAI_API_KEY"\n', "model_provider in ~/"),
                ("codex", "openai-api", "OPENAI_BASE_URL", ".codex/config.toml", corp + "requires_openai_auth = true\n", reads),
                ("codex", "openai-api", "OPENAI_BASE_URL", ".codex/config.toml", 'openai_base_url = "https://gateway.example/v1"\n', "openai_base_url in ~/"),
                ("codex", "openai-api", "OPENAI_BASE_URL", ".codex/config.toml", 'profile = "p"\n[profiles.p]\n' + corp + 'env_key = "OPENAI_API_KEY"\n', reads),
                ("codex", "openai-api", "OPENAI_BASE_URL", ".codex/config.toml", corp + 'env_key = "CORP_KEY"\n', ""),
                ("codex", "openai-api", "OPENAI_BASE_URL", ".codex/config.toml", 'model = "gpt"\nmodel_providers = 3\n', ""),
                ("codex", "openai-api", "OPENAI_BASE_URL", ".codex/config.toml", 'openai_base_url = "https://api.openai.com/v1"\n', ""),
                ("codex", "openai-api", "OPENAI_BASE_URL", ".codex/config.toml", "secret = = made", None),
                ("claude-code", "anthropic-api", "ANTHROPIC_BASE_URL", ".claude/settings.json", claude, "ANTHROPIC_BASE_URL in ~/"),
                ("claude-code", "anthropic-api", "ANTHROPIC_BASE_URL", ".claude/settings.json", own_key, ""),
                ("claude-code", "anthropic-api", "ANTHROPIC_BASE_URL", ".claude/settings.json", "[]", ""),
                ("claude-code", "anthropic-api", "ANTHROPIC_BASE_URL", ".claude/settings.json", '{"env": made', None)):
            with self.subTest(agent=agent, text=text):
                shutil.rmtree(self.root / "own", ignore_errors=True)
                settings = self.root / "own" / file
                settings.parent.mkdir(parents=True)
                settings.write_text(text)
                trial = self.trial(cell.format(agent, ""), reporter=f'{agent}"\nauth = "{kind}')
                code, said = self.ajx("validate", trial, **env)
                self.assertNotIn("gateway.example", said)
                self.assertNotIn("made", said.replace(str(trial), ""))
                self.assertEqual("ajx cannot read your own settings in ~/" in said, says is None, said)
                self.assertEqual((code, reads in said), (2, True) if says else (0, False), said)
                self.assertIn(says or "", said)
                if says and says != reads:
                    code, said = self.ajx("run", trial, **env)
                    self.assertEqual((code, self.calls()), (2, []), said)
                    trial = self.trial(cell.format(agent, table.format(kind, variable)), reporter=f'{agent}"\nauth = "report')
                    code, said = self.ajx("run", trial, "--no-synthesis", **env)
                    report = self.calls()[-1]
                    self.assertTrue(code == 0 and report["reports"] and variable in report["env"], said)
                    self.assertEqual("openai_base_url=" in " ".join(report["argv"]), agent == "codex")
                    shutil.rmtree(trial.parent / "out")

    def test_a_finished_attempt_gets_its_report_by_the_way_out(self):
        own = self.root / "own"
        cell = '[[cells]]\nid = "c"\nharness = "claude-code"\nconfig = "user"\nauth = "anthropic-api"\n'
        env = {"ANTHROPIC_API_KEY": "made-up", "HOME": str(own)}
        trial = self.trial(cell, reporter='claude-code"\nauth = "anthropic-api')
        code, said = self.ajx("run", trial, "--stages", "prepare,execute,verify,teardown,normalize,narrate", **env)
        self.assertEqual((code, len(self.calls())), (0, 2), said)
        (own / ".claude").mkdir(parents=True)
        (own / ".claude" / "settings.json").write_text('{"env": {"ANTHROPIC_BASE_URL": "https://gateway.example"}}')
        said = self.ajx("run", trial, "--no-synthesis", **env)[1]
        self.assertIn("this agent does not read that file", said)
        self.assertEqual(self.calls(), [])
        for auth, table in (("inherit", ""), ("report", '[auth.report]\ntype = "anthropic-api"\nenv = { ANTHROPIC_BASE_URL = "https://gateway.example" }\n')):
            self.trial(cell + table, reporter=f'claude-code"\nauth = "{auth}')
            shutil.copytree(trial.parent / "out", self.root / "kept", dirs_exist_ok=True)
            code, said = self.ajx("run", trial, "--no-synthesis", **env)
            self.assertEqual((code, [call["reports"] for call in self.calls()]), (0, [True]), said)
            shutil.rmtree(trial.parent / "out")
            shutil.copytree(self.root / "kept", trial.parent / "out")

    def test_a_saved_key_and_an_own_agents_key_go_only_with_their_address(self):
        own, gateway = self.root / "own", "https://gateway.example/v1"
        (own / ".codex").mkdir(parents=True)
        (own / ".codex" / "auth.json").write_text('{"auth_mode": "apikey", "OPENAI_API_KEY": "made-up"}')
        config, env = own / ".codex" / "config.toml", {"HOME": str(own), "ANTHROPIC_API_KEY": "made-up"}
        saved = '[[cells]]\nid = "c"\nharness = "codex"\n'
        cure = f'''with type = "codex-chatgpt", env = {{ OPENAI_BASE_URL = "{gateway}" }} and args = ["-c", 'openai_base_url="{gateway}"']'''
        lines = cure.removeprefix("with ").replace(", env =", "\nenv =").replace(" and args =", "\nargs =")
        trial = self.trial(saved, reporter="codex")
        code, said = self.ajx("run", trial, "--no-synthesis", **env)
        self.assertEqual((code, len(self.calls())), (0, 3), said)   # a plain key
        config.write_text(f'openai_base_url = "{gateway}"\n')
        code, said = self.ajx("run", trial, "--no-synthesis", **env)
        self.assertEqual((code, self.calls()), (0, []), said)   # a finished trial starts no call, so nothing is refused
        shutil.rmtree(trial.parent / "out")
        for command in ("validate", "run"):
            code, said = self.ajx(command, trial, **env)
            self.assertEqual((code, self.calls()), (2, []), said)
            self.assertIn(cure.replace(gateway, "..."), said)
        other = '[[cells]]\nid = "c"\nharness = "own"\n[adapters.own]\nexecute = ["other", "{prompt}"]\nenv = { ANTHROPIC_BASE_URL = "' + gateway + '" }\n'
        inherit = f'[auth.report]\ntype = "inherit"\nenv = {{ ANTHROPIC_BASE_URL = "{gateway}" }}\n'
        for cells, agent, typed in ((saved, "codex", f"[auth.codex-chatgpt]\n{lines}\n[auth.report]\n{lines}\n"), (other, "claude-code", inherit)):
            trial = self.trial(cells, reporter=agent)
            code, said = self.ajx("run", trial, **env)
            self.assertEqual((code, self.calls()), (2, []), said)
            trial = self.trial(cells + typed, reporter=f'{agent}"\nauth = "report')
            code, said = self.ajx("run", trial, "--no-synthesis", **env)
            calls = self.calls()
            self.assertEqual(code, 0, said)
            for call in calls if agent == "codex" else calls[1:]:
                self.assertTrue(f'openai_base_url="{gateway}"' in call["argv"] if agent == "codex" else "ANTHROPIC_BASE_URL" in call["env"], call)
            self.assertEqual((self.ajx("run", trial, "--no-synthesis", **env)[0], self.calls()), (0, []))
            shutil.rmtree(trial.parent / "out")
        trial = self.trial(saved + 'auth = "g"\n[auth.g]\ntype = "codex-chatgpt"\nenv = { OPENAI_BASE_URL = "' + gateway + '" }\n', reporter="claude-code")
        code, said = self.ajx("run", trial, "--stages", "prepare,execute,verify,teardown,normalize,narrate", **env)   # ajx hands it along
        self.assertEqual([call["argv"].count(f'openai_base_url="{gateway}"') for call in self.calls()], [1, 1], said)

    def test_the_reporter_does_not_get_the_key_of_a_worker_with_another_address(self):
        cell = '[[cells]]\nid = "c"\nharness = "claude-code"\nauth = "anthropic-api"\n'
        for more, key, stopped in (('[env]\nANTHROPIC_BASE_URL = "https://gateway.example"\n', "made-up", True),
                                   ('[env]\nANTHROPIC_BASE_URL = "https://gateway.example"\nANTHROPIC_API_KEY = "of-the-gateway"\n', "made-up", False),
                                   ('[env]\nANTHROPIC_BASE_URL = "https://api.anthropic.com"\n', "made-up", False), ("", "made-up", False)):
            trial = self.trial(cell + more, reporter='claude-code"\nauth = "anthropic-api')
            code, said = self.ajx("validate", trial, ANTHROPIC_API_KEY=key)
            self.assertEqual((code, "for the worker only" in said), (2, True) if stopped else (0, False), said)
        code, said = self.ajx("validate", trial, ANTHROPIC_API_KEY="made-up", ANTHROPIC_BASE_URL="https://gateway.example")
        self.assertEqual(code, 0, said)   # the shell's address goes along

    def test_the_way_out_keeps_the_key_and_a_run_without_a_report_call_starts(self):
        own = self.root / "own"
        (own / ".claude").mkdir(parents=True)
        settings = own / ".claude" / "settings.json"
        settings.write_text('{"env": {"ANTHROPIC_BASE_URL": "https://gateway.example", "ANTHROPIC_API_KEY": "of-corp"}}')
        cell = '[[cells]]\nid = "c"\nharness = "claude-code"\nconfig = "user"\nauth = "inherit"\n'
        corp = '[auth.corp]\ntype = "anthropic-api"\nenv = { ANTHROPIC_API_KEY = "${CORPKEY}" }\n'
        env = {"ANTHROPIC_API_KEY": "of-me", "CORPKEY": "of-corp", "HOME": str(own)}
        trial = self.trial(cell + corp, reporter='claude-code"\nauth = "corp')
        code, said = self.ajx("validate", trial, **env)
        self.assertEqual(code, 2, said)
        self.assertIn('[auth.report] as a copy of [auth.corp] with ANTHROPIC_BASE_URL = "..." added to its env', said)
        code, said = self.ajx("run", trial, "--stages", "prepare,execute,verify,teardown,normalize", **env)
        self.assertEqual((code, len(self.calls())), (0, 1), said)
        self.trial(cell + corp.replace("${CORPKEY}", "of-corp"), reporter='claude-code"\nauth = "corp')
        said = self.ajx("validate", trial, **env)[1]
        self.assertIn("as a copy of [auth.corp]", said)
        self.assertNotIn("of-corp", said)
        self.trial(cell + corp, reporter='claude-code"\nauth = "corp')   # another key than the one for the gateway
        self.assertEqual(self.ajx("validate", trial, **{**env, "CORPKEY": "of-mine"})[0], 0)
        gateway = '[auth.gw]\ntype = "anthropic-api"\nenv = { ANTHROPIC_BASE_URL = "https://gateway.example" }\n'
        settings.write_text('{"env": {"ANTHROPIC_BASE_URL": "https://gateway.example"}}')   # the reporter reads it, or needs no key
        self.trial(cell.replace("inherit", "gw") + gateway, reporter='claude-code"\nauth = "inherit')
        self.assertEqual(self.ajx("validate", trial, **env)[0], 0)
        settings.write_text('{"env": {"CLAUDE_CODE_USE_BEDROCK": "1"}}')
        self.assertEqual(self.ajx("validate", trial, **env)[0], 0)
        settings.write_text('{"env": {"ANTHROPIC_API_KEY": "another of mine"}}')   # it wins over the shell's, for both of them
        self.assertEqual(self.ajx("validate", trial, **env)[0], 2)
        self.trial(cell.replace("inherit", "gw").replace('"user"', '"clean"') + gateway, reporter='claude-code"\nauth = "inherit')
        self.assertEqual(self.ajx("validate", trial, **env)[0], 0)   # a clean worker has the shell's
        for text in ('{"env": ', "{}"):
            settings.write_text(text)
            self.assertIn("for the worker only", self.ajx("validate", trial, **env)[1])
        settings.write_text('{"env": {"ANTHROPIC_API_KEY": "of-corp"}}')   # worker and reporter take it from there
        self.trial(cell + '[env]\nANTHROPIC_BASE_URL = "https://gateway.example"\n', reporter='claude-code"\nauth = "inherit')
        self.assertIn("for the worker only", self.ajx("validate", trial, HOME=str(own))[1])
        (own / ".codex").mkdir()
        config, corp = own / ".codex" / "config.toml", corp.replace("anthropic-api", "openai-api").replace("ANTHROPIC", "OPENAI")
        self.trial(cell.replace("claude-code", "codex") + corp, reporter='codex"\nauth = "corp')
        config.write_text('model_provider = "corp"\n[model_providers.corp]\nbase_url = "https://gateway.example"\nenv_key = "CORPKEY"\n'
                          "requires_openai_auth = true\n")
        self.assertIn("model_provider in ~/", self.ajx("validate", trial, OPENAI_API_KEY="of-me", **env)[1])
        config.write_text('openai_base_url = "https://gateway.example"\n')
        self.assertEqual(self.ajx("validate", trial, OPENAI_API_KEY="of-me", **env)[0], 0)
        self.assertEqual(self.ajx("validate", trial, OPENAI_API_KEY="of-corp", **env)[0], 2)
        (own / ".codex" / "auth.json").write_text('{"tokens": {}}')   # that address gets the saved sign-in, not this key
        self.assertEqual(self.ajx("validate", trial, OPENAI_API_KEY="of-corp", **env)[0], 0)
        (own / ".codex" / "auth.json").write_text('{"OPENAI_API_KEY": "of-corp"}')
        self.assertIn("openai_base_url in ~/", self.ajx("validate", trial, OPENAI_API_KEY="of-me", **env)[1])

    def test_another_reporter_takes_over_until_one_has_reported(self):
        cells = '[[cells]]\nid = "c"\nharness = "kiro-cli"\n'
        self.trial(cells)
        code, said = self.ajx("run", self.trial(cells), "--no-synthesis", AJX_STANDIN_FAIL="kiro-cli")
        self.calls()
        trial = self.trial(cells, reporter="codex")
        run = trial.parent / "out" / "runs" / "c-r1"
        self.assertNotEqual(json.loads((run / "asks.json").read_text())["extraction_status"], "ok", said)
        code, said = self.ajx("run", trial, "--stages", "extract,measure,render", "--no-synthesis")
        self.assertEqual((code, [c["program"] for c in self.calls()]), (0, ["codex"]), said)
        self.assertEqual(json.loads((run / "asks.json").read_text())["extraction_status"], "ok")
        self.assertEqual(json.loads((run / "run.json").read_text())["reporter"]["harness"], "codex")
        code, said = self.ajx("run", self.trial(cells), "--no-synthesis")
        self.assertEqual((code, self.calls()), (2, []), said)
        self.assertIn("reporter harness: 'codex' -> 'kiro-cli'", said)

    def test_a_setting_without_effect_is_named_and_is_no_difference(self):
        trial = self.trial("".join(f'[[cells]]\nid = "{i}"\nharness = "cursor-agent"\neffort = "{e}"\n' for i, e in
                                   (("one", "low"), ("two", "high"))))
        words = ("effort has no effect in cells one, two: cursor-agent takes no effort setting",
                 "cells one, two start the same command (effort differs, and cursor-agent does not take that)")
        for args in (["validate", trial], ["doctor", "--offline", trial], ["run", trial, "--stages", "prepare,execute"],
                     ["run", trial, "--dry-run"]):
            said = self.ajx(*args)[1]
            for text in words:
                self.assertIn(text, said, args)
        one, two = self.calls()
        self.assertEqual(one["argv"], two["argv"])
        self.ajx("run", trial, "--no-synthesis")
        record = json.loads((trial.parent / "out/runs/one-r1/run.json").read_text())
        self.assertNotIn("effort", record["agent"]["settings"])
        self.assertIn("effort was set for this cell, and cursor-agent does not take it: the worker ran without it", record["limitations"])

    def test_kiro_gets_the_permissions_of_the_cell_and_no_others(self):
        for value, want in (('["--trust-tools=fs_read"]', ["--trust-tools=fs_read"]), ("[]", [])):
            trial = self.trial(f'[[cells]]\nid = "c"\nharness = "kiro-cli"\npermission_args = {value}\n', name="p" + str(len(want)))
            code, said = self.ajx("run", trial, "--no-synthesis")
            argv = self.calls()[0]["argv"]
            self.assertEqual((code, [a for a in argv if "trust" in a]), (0, want), said)
            self.assertIn("--no-interactive", argv)
            allowed = json.loads((trial.parent / "out/runs/c-r1/run.json").read_text())["constraints"]["authorized_operations"]
            self.assertIn("permission_args: " + value, allowed[0])
        cell = {"permission_mode": "plan"}   # a run of an older ajx, which dropped the key
        self.assertIn("all tool calls", render.authorized_operations(cell, None, ["codex", "--dangerously-bypass-approvals-and-sandbox"]))
        self.assertIn("plan", render.authorized_operations(cell, None, ["claude", "--permission-mode", "plan"]))

    def test_a_key_that_would_not_limit_the_worker_is_refused(self):
        for harness, line, words in (
                ("codex", 'permission_mode = "plan"', "codex does not take permission_mode, so the worker would get full approval"),
                ("gemini-cli", 'permission_mode = "plan"', "for gemini-cli set permission_args"),
                ("claude-code", 'permission_args = ["--x"]', 'for claude-code set permission_mode (for example "plan")'),
                ("other", 'permission_mode = "plan"', "[adapters.other] has no place for permission_mode"),
                ("claude-code", 'permision_mode = "plan"', "did you mean 'permission_mode'?"),
                ("claude-code", 'Auth = "inherit"', "did you mean 'auth'?"),
                ("kiro-cli", 'permission-args = ["--trust-tools="]', "did you mean 'permission_args'?"),
                ("kiro-cli", 'permission_args = "--trust-tools="', "permission_args must be a list of strings")):
            with self.subTest(harness=harness, line=line):
                trial = self.trial(f'[[cells]]\nid = "c"\nharness = "{harness}"\n{line}\n')
                for args in (["validate", trial], ["doctor", "--offline", trial], ["run", trial]):
                    code, said = self.ajx(*args)
                    self.assertEqual(code, 2, said)
                    self.assertIn(f"cell c: ", said)
                    self.assertIn(words, said)
                self.assertEqual(self.calls(), [])
                specmod.load(trial, cleanup_only=True)   # what is finished stays readable
                specmod.load(trial, starts=False)

    def test_a_key_ajx_does_not_know_is_named(self):
        trial = self.trial('[[cells]]\nid = "c"\nharness = "kiro-cli"\nretries = 3\nmode = "fast"\n')
        code, said = self.ajx("validate", trial)
        self.assertEqual(code, 0, said)
        self.assertIn("'retries' in cell c is not a cell key that ajx knows, so it has no effect\n", said)
        self.assertIn("'mode' in cell c is not a cell key that ajx knows, so it has no effect; did you mean 'model'?", said)

    def test_a_declared_agent_that_gets_the_text_as_an_argument(self):
        cells = '[[cells]]\nid = "c"\nharness = "other"\n'
        trial, cause = self.trial(cells, BULLETS), 'the task text starts with "-" and is passed as an argument, so other may read it as an option'
        for args in (["validate", trial], ["doctor", "--offline", trial]):
            self.assertIn(f"WARNING cell c: {cause}", self.ajx(*args)[1])
        code, said = self.ajx("run", trial, "--no-synthesis")
        self.assertIn(f"[c-r1] the worker exited with an error (exit 2); {cause}", said)
        self.assertIn(f"failed: the worker exited with an error (exit 2); {cause}", said)
        path = self.trial(cells, BULLETS, name="fixed")
        path.write_text(path.read_text().replace('"{prompt}"', '"--", "{prompt}"'))
        self.assertNotIn("option", self.ajx("validate", path)[1])
        self.calls()
        self.ajx("run", path, "--no-synthesis")
        self.assertEqual(self.calls()[0]["prompt"], BULLETS)

    def test_the_task_text_is_no_code_of_a_shell(self):   # Go reads the same cases: internal/builtin/code_reader_test.go
        for case in json.loads((ROOT / "tests" / "fixtures" / "code-reader.json").read_text()):
            with self.subTest(**case):
                if "line" in case:   # not stopped, but said before the start
                    self.assertEqual((text_in_line([*case["execute"], *case.get("args", [])]) or [""])[0], case["line"])
                    continue
                conf = {"execute": case["execute"], **({"prompt_via": "stdin"} if case.get("stdin") else {})}
                kind, said = Declarative("x", conf).prompt_argument("some text", case.get("args")) or ("", "")
                self.assertEqual((kind, said.split(" ")[0]), ("code", case["reader"]) if case["reader"] else ("", ""))

    def test_a_task_text_in_a_shell_line_stops_every_start(self):
        task = "Say `touch RAN` and $(touch RAN) and ' \" ;\n"
        line = '["bash", "-c", "other \\"{prompt}\\""]'
        right = '["bash", "-c", "other \\"$1\\"", "agent", "{prompt}"]'
        for name, execute, resume, key in (("a", line, right, "execute"), ("b", right, line, "resume")):
            trial = self.trial('[[cells]]\nid = "c"\nharness = "other"\n', task, name=name)
            text = trial.read_text()
            trial.write_text(text.replace('["other", "{prompt}"]', f"{execute}\nresume = {resume}"))
            for args in (["validate", trial], ["doctor", "--offline", trial], ["run", trial]):
                code, said = self.ajx(*args)
                self.assertEqual(code, 2, said)
                self.assertIn(f"cell c: bash reads the task text in [adapters.other] {key} as code", said)
                self.assertIn('as in ["bash", "-c", "agent \\"$1\\"", "agent", "{prompt}"]', said)
            self.assertEqual(self.calls(), [])
            specmod.load(trial, cleanup_only=True)   # what is finished stays readable
            specmod.load(trial, starts=False)
            trial.write_text(text.replace('["other", "{prompt}"]', right))
            code, said = self.ajx("run", trial, "--stages", "prepare,execute")
            self.assertEqual((code, self.calls()[0]["prompt"]), (0, task), said)
            self.assertEqual(list(self.root.rglob("RAN")), [])

    def test_a_line_before_the_start_for_a_text_a_shell_may_read(self):
        cells = '[[cells]]\nid = "c"\nharness = "other"\n'
        one, far = "WARNING cell c: [adapters.other] execute has the task text and other words in one part", "has ssh in front of the task text"
        for name, execute, words in (("a", '["other", "Do this: {prompt}"]', one), ("b", '["env", "other", "ssh", "{prompt}"]', far),
                                     ("c", '["other", "{prompt}"]', "")):
            trial = self.trial(cells, name=name)
            trial.write_text(trial.read_text().replace('["other", "{prompt}"]', execute))
            for args in (["validate", trial], ["doctor", "--offline", trial], ["run", trial, "--stages", "prepare,execute"]):
                code, said = self.ajx(*args)
                self.assertEqual(said.count("words of the task can run as commands"), 1 if words else 0, said)
                self.assertIn(words, said)
            self.assertEqual((code, len(self.calls())), (0, 1), said)   # it is said, and the worker starts
        for key in ("resume", "model_args", "clean_args"):
            self.assertIn("words of the task can run as commands", Declarative("x", {"execute": ["x"], key: ["-c", "x {prompt}"]}).prompt_line())

    def test_a_narration_gives_a_shell_no_code(self):   # an attempt of an older ajx is not asked at the start
        line = ["bash", "-c", 'agent --session {session_id} "$1"', "agent", "{prompt}"]
        for resume, sid, starts in ((["bash", "-c", 'agent "{prompt}"'], "abcdef12", 0), (line, "a`id`", 0),
                                    (line, "abc-12_3", 1), (["agent", "{session_id}", "{prompt}"], "a`id`", 1)):
            with self.subTest(resume=resume, sid=sid):
                agent, ran = Declarative("x", {"execute": ["x"], "resume": resume}), []
                agent.stage_state = lambda ctx, stage, sid=sid: {"session_id": sid}
                agent.run = lambda ctx, argv, *a, **k: ran.append(argv) or {}
                agent.safe_argv = lambda ctx, argv, **k: argv
                ctx = {"cell": {"args": [], "config": "user"}, "run_dir": self.root, "workspace": self.root, "config_dir": ""}
                if starts:
                    agent.narrate(ctx, "say `id`")
                else:
                    self.assertRaises(ValueError, agent.narrate, ctx, "say `id`")
                self.assertEqual(len(ran), starts)

    @unittest.skipUnless(sys.platform == "linux", "Linux limits one argument")
    def test_a_text_too_long_for_a_declared_agent_is_refused_before_the_run(self):
        trial = self.trial('[[cells]]\nid = "c"\nharness = "other"\n', "x" * 131_072)
        for args in (["validate", trial], ["doctor", "--offline", trial], ["run", trial]):
            code, said = self.ajx(*args)
            self.assertEqual(code, 2, said)
            self.assertIn("Linux takes at most 131071", said)
        trial.with_name("task-prompt.md").write_text("x" * 131_071)
        self.assertEqual(self.ajx("run", trial, "--stages", "prepare,execute")[0], 0)
        self.assertEqual(len(self.calls()[0]["prompt"]), 131_071)


if __name__ == "__main__":
    unittest.main()
