"""Which variables of the shell an owed cleanup asks about. internal/parity/other_shell_parity_test.go has whole runs of both CLIs. All names and
values are made up; the environment is replaced for each look."""

import json
import os
import re
import sys
import tempfile
import unittest
from pathlib import Path
from types import SimpleNamespace
from unittest import mock

HERE = Path(__file__).resolve().parent
sys.path.insert(0, str(HERE.parent / "lib"))

import _guard  # noqa: E402  (no test starts a real agent program)
from ajx import other_shell, payers, runner  # noqa: E402
from ajx.builtin.gemini_cli import GeminiLogin  # noqa: E402

DESK = {"HOME": "/h", "PWD": "/h/p", "SHLVL": "1", "PATH": _guard.system_path(), "USER": "me", "LANG": "C", "TERM": "xterm", "EDITOR": "vi", "DISPLAY": ":0", "http_proxy": "http://proxy:3128"}
# Everyday changes of a terminal where nothing is wrong.
EVERYDAY = {
    "ssh from another place": {"PWD": "/h", "OLDPWD": "/h/p", "SHLVL": "3", "SSH_CONNECTION": "192.0.2.7 6011 192.0.2.9 22", "SSH_TTY": "/dev/pts/5", "DISPLAY": "localhost:12.0", "http_proxy": "http://other:3128"},
    "tmux": {"TMUX": "/t/1,2,0", "TMUX_PANE": "%1", "TERM": "screen"},
    "VS Code": {"TERM_PROGRAM": "vscode", "TERM_PROGRAM_VERSION": "1", "VSCODE_IPC_HOOK_CLI": "/r/c", "GIT_ASKPASS": "/x", "BROWSER": "/b", "COLORTERM": "truecolor"},
    "JetBrains": {"TERMINAL_EMULATOR": "JetBrains-JediTerm", "TERM_SESSION_ID": "a", "IDEA_INITIAL_DIRECTORY": "/x"},
    "macOS": {"__CFBundleIdentifier": "com.apple.Terminal", "XPC_SERVICE_NAME": "0", "XPC_FLAGS": "0x0", "TERM_PROGRAM": "Apple_Terminal"},
    "direnv, nvm, mise": {"DIRENV_DIR": "-/x", "DIRENV_DIFF": "z", "NVM_BIN": "/n", "NVM_DIR": "/d", "MISE_SHELL": "bash", "__MISE_DIFF": "x"},
    "conda, venv, pyenv": {"CONDA_PREFIX": "/c", "CONDA_SHLVL": "1", "_CE_M": "", "_P9K_TTY": "/x", "ATUIN_SESSION": "s", "STARSHIP_SESSION_KEY": "k", "MOTD_SHOWN": "pam", "VIRTUAL_ENV": "/v", "VIRTUAL_ENV_PROMPT": "v", "PS1": "$", "PYENV_VERSION": "3"},
    "an agent": {"CLAUDECODE": "1", "CLAUDE_CODE_SESSION_ID": "s", "GIT_EDITOR": "true", "CODEX_THREAD_ID": "t", "NO_COLOR": "1", "GH_PAGER": "cat"},
    "npm run, make": {"npm_lifecycle_event": "x", "npm_package_name": "shop", "NODE": "/n", "INIT_CWD": "/x", "COLOR": "1", "MAKEFLAGS": "", "MAKELEVEL": "1"},
    "a desktop": {"DESKTOP_SESSION": "gnome", "XDG_SESSION_ID": "3", "SESSION_MANAGER": "l", "INVOCATION_ID": "e", "WAYLAND_DISPLAY": "w"},
}


class OtherShellTest(unittest.TestCase):
    def attempt(self, files, table, teardown):
        root = Path(self.enterContext(tempfile.TemporaryDirectory())).resolve()
        for name, text in files.items():
            if isinstance(text, str) and text != "@GONE@":
                (root / "p" / name).parent.mkdir(parents=True, exist_ok=True)
                (root / "p" / name).write_text(text)
        (root / "p").mkdir(exist_ok=True)
        run = SimpleNamespace(environment_profile=None, auth=SimpleNamespace(conf={"required_env": list(table)}, unset=lambda: ["TAKEN_*"], harness="", plugin_name="inherit"),
                              cell={"id": "a", "harness": "sh1"}, state={"paths": {"workspace": str(root / "p")}},
                              spec={"path": str(root / "trial.toml"), "task": {"fixture_dir": str(root / "p")}, "env": {"SET_HERE": "x"}, "trial": {}, "adapters": {"sh1": {"execute": ["sh"]}},
                                    "verify": [], "setup": [], "teardown": [{"run": teardown, "location": "host"}]})
        run._shell_names = lambda commands: runner.Run._shell_names(run, commands)
        return run

    def asks(self, files, first, later, table=(), teardown="make reset"):
        run = self.attempt(files, table, teardown)
        with mock.patch.dict(os.environ, first, clear=True):
            other_shell.record(run)
        with mock.patch.dict(os.environ, later, clear=True):
            found, told = other_shell.others(run, True, ())
        return sorted(set(found) - told), sorted(told)

    def test_an_everyday_terminal_does_not_ask(self):
        for name, more in EVERYDAY.items():
            with self.subTest(name):
                self.assertEqual(self.asks({}, DESK, {**DESK, **more}), ([], []))
                self.assertEqual(self.asks({}, {**DESK, **more}, DESK), ([], []))
        job = {"CI": "true", "GITHUB_ACTIONS": "true", "GITHUB_REPOSITORY": "me/shop"}
        first, later = ({**job, "GITHUB_RUN_ID": day, "GITHUB_SHA": day, "RUNNER_TEMP": day, "ACTIONS_RUNTIME_TOKEN": day, "GITHUB_TOKEN": day} for day in ("1", "2"))
        self.assertEqual(self.asks({}, first, later), ([], ["GITHUB_TOKEN"]))
        self.assertEqual(self.asks({}, {"GITHUB_TOKEN": "1"}, {"GITHUB_TOKEN": "2"}), (["GITHUB_TOKEN"], []))   # a person's own

    def test_any_other_variable_asks_whatever_its_name(self):
        for name in ("ConnectionStrings__Default", "SHOP_DB_NAME", "APP__DATABASE__NAME", "shop.db.name", "NODE_CONFIG_ENV", "DOTENV_CONFIG_PATH", "HELM_NAMESPACE", "RAILS_ENV", "PGHOST",
                     "HOME", "CI", "DEBUG", "XDG_CONFIG_HOME", "GITHUB_OWNER", "npm_config_db", "npm_package_config_db", "_SHOP_DB", "KRB5CCNAME", "RUNNER_DB", "WARP_DB", "CURSOR_DB", "CODEX_HOME",
                     "AJX_SHOP_DB", "AJX_X", "AJX_AWS_REGION", "AJX_RUN_TOKEN_DB", "KIRO_HOME", "ATUIN_DB_PATH", "KITTY_DATABASE_URL", "CI_JOB_DB"):
            for first, later in (({name: "test"}, {}), ({}, {name: "own"}), ({name: "test"}, {name: "own"})):
                with self.subTest(name, first=first):
                    self.assertEqual(self.asks({}, first, later), ([name], []))

    def test_one_of_a_terminal_asks_when_a_command_names_it(self):
        for name in ("CI_JOB_ID", "BUILD_NUMBER", "TMPDIR", "USER"):
            self.assertEqual(self.asks({}, {"CI": "1", name: "77"}, {"CI": "1", name: "78"}), ([], []))
            for later in ({}, {name: "78"}):   # no job of a CI: a script of the cleanup can read it
                self.assertEqual(self.asks({}, {name: "77"}, later), ([name] if "_" in name else [], []))
            self.assertEqual(self.asks({}, {name: "77"}, {name: "78"}, teardown="rm -f db/shop_${%s:-dev}" % name), ([name], []))
        for name in ("COMPOSE_PROJECT_NAME", "PYTHONUNBUFFERED", "AJX_RUN_TOKEN", "GIT_DIR"):   # as in the commands of the console
            self.assertEqual(self.asks({}, {}, {name: "1"}, teardown=f"echo ${name}"), ([], []))

    def test_a_persons_own_name_that_begins_with_ajx(self):
        for teardown in ("make reset", 'DB="${AJX_SHOP_DB:-own}" make reset'):
            self.assertEqual(self.asks({}, {"AJX_SHOP_DB": "test"}, {}, teardown=teardown), (["AJX_SHOP_DB"], []))
            self.assertEqual(self.asks({}, {"AJX_SHOP_DB": "test"}, {"AJX_SHOP_DB": "test"}, teardown=teardown), ([], []))
        run = self.attempt({}, (), "make reset")
        with mock.patch.dict(os.environ, {"SHOP_DB": "1"}, clear=True):
            other_shell.record(run)
        del run.state["shell_values"]["ajx_names"]   # an older ajx kept no mark of these: it is not said that the name is new
        with mock.patch.dict(os.environ, {"SHOP_DB": "1", "AJX_SHOP_DB": "own"}, clear=True):
            self.assertEqual(other_shell.others(run, True, ())[0], {"AJX_SHOP_DB": "cannot be compared with how it was when this attempt began"})
        with mock.patch.dict(os.environ, {"SHOP_DB": "2", "AJX_NOTE": "1"}, clear=True):
            self.assertIn("SHOP_DB has another value than when this attempt began. These differ too, or cannot be compared: AJX_NOTE. So", other_shell.asks(run, True, ()))

    def test_the_list_has_each_name_of_ajx_itself_and_no_other(self):
        """A name of ajx's own that is missing would make everyday runs ask; one too many can cost a person's database."""
        repo, found = HERE.parents[2], set()
        for top, ends in ((repo / "cmd", (".go",)), (repo / "internal", (".go",)), (HERE.parent / "lib", (".py",)), (HERE.parent / "bin", ("ajx",)), (HERE.parent / "assets", (".sh", ".js")), (HERE.parent / "examples", (".py",))):
            for file in top.rglob("*"):
                if file.name.endswith(ends) and not file.name.endswith("_test.go") and file.parent.name not in ("testenv", "paritytest"):   # helpers of the tests
                    found |= set(re.findall(r"(?<![A-Z_])AJX_[A-Z][A-Z_]*[A-Z]", file.read_text(encoding="utf-8")))
        self.assertGreater(len(found), 5)
        self.assertEqual({name for name in other_shell._NEVER if name.startswith("AJX_")}, found, "assets/another-terminal.json, never")
        self.assertFalse([name for name in other_shell._NEVER if "*" in name])

    def test_what_a_sign_in_hands_to_the_agent_alone(self):
        def asks(teardown):
            run = self.attempt({}, (), teardown)
            run.spec["auth"] = {"k": {"codex_home": "${WORK_CODEX}", "env": {"OPENAI_API_KEY": "${MY_KEY}"}, "args": ["--db", "${SHOP_DB}"]}, "other": {"codex_home": "/x/${STAGE}/codex"}}
            with mock.patch.dict(os.environ, {"WORK_CODEX": "/a", "MY_KEY": "k", "SHOP_DB": "77", "STAGE": "77"}, clear=True):
                other_shell.record(run)
            with mock.patch.dict(os.environ, {}, clear=True):
                return sorted(other_shell.others(run, True, ())[0])
        self.assertEqual(asks("sh clean.sh"), ["SHOP_DB", "STAGE"])
        self.assertEqual(asks("drop $MY_KEY"), ["MY_KEY", "SHOP_DB", "STAGE"])   # a command that names it uses it

    def test_a_key_that_the_sign_in_type_keeps_from_the_agent_alone(self):   # whole runs: internal/parity/product_key_parity_test.go
        def asks(first, later, older=False, unset=()):
            run = self.attempt({}, (), "sh clean.sh $GOOGLE_API_KEY")
            run.auth = GeminiLogin({"unset": list(unset)})
            with mock.patch.dict(os.environ, first, clear=True):
                other_shell.record(run)
            if older:
                del run.state["shell_values"]["type_names"], run.state["shell_values"]["values"]["GOOGLE_API_KEY"]
            with mock.patch.dict(os.environ, later, clear=True):
                return other_shell.others(run, True, ())[0]
        self.assertEqual(asks({"GOOGLE_API_KEY": "1"}, {"GOOGLE_API_KEY": "1"}), {})
        self.assertEqual(asks({"GOOGLE_API_KEY": "1"}, {"GOOGLE_API_KEY": "2"}), {"GOOGLE_API_KEY": "has another value than when this attempt began"})
        self.assertEqual(asks({"GOOGLE_API_KEY": "1"}, {}), {"GOOGLE_API_KEY": "is not set, and was when this attempt began"})
        self.assertEqual(asks({}, {"GOOGLE_API_KEY": "1"}), {"GOOGLE_API_KEY": "is set, and was not when this attempt began"})
        self.assertEqual(asks({"GOOGLE_API_KEY": "1"}, {"GOOGLE_API_KEY": "1"}, older=True), {})   # an older ajx gave it to no command, and this one does not either
        self.assertEqual(asks({"GOOGLE_API_KEY": "1"}, {"GOOGLE_API_KEY": "2"}, older=True), {})
        for state, gets in (({}, True), ({"paths": {"workspace": "/w"}}, False), ({"paths": {"workspace": "/w"}, "shell_values": {"values": {}}}, False), ({"paths": {"workspace": "/w"}, "shell_values": {"type_names": True}}, True)):
            self.assertEqual("GOOGLE_API_KEY" not in payers.commands_unset({"auth": GeminiLogin({}), "unset_env": GeminiLogin({}).unset(), "state": state}), gets, state)
        self.assertEqual(asks({"GOOGLE_API_KEY": "1"}, {"GOOGLE_API_KEY": "2"}, unset=["GOOGLE_*"]), {})   # no command gets it

        class Lets(GeminiLogin):   # a plugin's own, which lets the agent have it
            def unset(self):
                return [name for name in super().unset() if name != "GOOGLE_API_KEY"]
        with mock.patch.dict(os.environ, {"GOOGLE_API_KEY": "1", "GEMINI_API_KEY": "1"}, clear=True):
            self.assertEqual(payers.for_commands_alone(GeminiLogin({}), {}, ()), ["GEMINI_API_KEY", "GOOGLE_API_KEY"])
            self.assertEqual(payers.for_commands_alone(Lets({}), {}, ()), ["GEMINI_API_KEY"])

    def test_an_attempt_that_kept_the_names_of_some_as_marks(self):   # so for one day
        run = self.attempt({}, (), "make reset")
        with mock.patch.dict(os.environ, {"SHOP_DB": "1", "COLOUR": "red", "GONE": "x"}, clear=True):
            other_shell.record(run)
            key, saved = other_shell._key(run, False), run.state["shell_values"]
            saved["others"] = {other_shell._mark(key, name): saved["values"].pop(name) for name in ("COLOUR", "GONE")}
        with mock.patch.dict(os.environ, {"SHOP_DB": "1", "COLOUR": "red", "HOME": "/h", "CI": "1"}, clear=True):
            self.assertEqual(other_shell.others(run, True, ()), ({}, set()))
        with mock.patch.dict(os.environ, {"COLOUR": "blue"}, clear=True):
            self.assertEqual(set(other_shell.others(run, True, ())[0]), {"SHOP_DB", "COLOUR"})

    def test_many_are_one_question_with_what_leads_somewhere_first(self):
        run = self.attempt({}, (), "drop $ZZ")
        with mock.patch.dict(os.environ, {f"A{n}": "v-secret" for n in range(9)} | {"SHOP_DATABASE": "v-secret", "ZZ": "v-secret"}, clear=True):
            other_shell.record(run)
        with mock.patch.dict(os.environ, {}, clear=True):
            said = other_shell.asks(run, True, ())
        self.assertRegex(said, r"^ZZ is not set, and was when this attempt began\. These differ too: SHOP_DATABASE, A0, A1, A2, A3 and 5 more\. So ")
        self.assertNotIn("v-secret", said + json.dumps(run.state))

    def test_the_keys_of_agents(self):
        env = {"packages/api/.env": "OPENAI_API_KEY=made-up-3\nCLAUDE_CODE_OAUTH_TOKEN='made-up-3'\n"}
        for files in ({}, {".env.example": env["packages/api/.env"], "compose.yml": "  OPENAI_API_KEY: ${OPENAI_API_KEY}\n"}, env, {"settings.yml": "OPENAI_API_KEY: made-up-3\nCLAUDE_CODE_OAUTH_TOKEN: made-up-3\n"}):
            for name, renewed in (("OPENAI_API_KEY", False), ("CLAUDE_CODE_OAUTH_TOKEN", True)):
                first, other = {name: "made-up-1"}, {name: "made-up-2"}
                names = any(name in text for file, text in files.items() if file != ".env.example")
                with self.subTest(name, files=[*files]):
                    self.assertEqual(self.asks(files, first, first), ([], []))
                    self.assertEqual(self.asks(files, {}, other), ([name], []))
                    self.assertEqual(self.asks(files, first, {}), ([name] * names, []))
                    self.assertEqual(self.asks(files, first, other), ([name] * (names or not renewed), []))
                    for later in ({}, other):   # a command names it, or a table for the task
                        self.assertEqual(self.asks(files, first, later, teardown=f"drop ${name}"), ([name], []))
                        self.assertEqual(self.asks(files, first, later, table=(name,)), ([name], []))
        token, sh = "CODEX_ACCESS_TOKEN", "curl -H \"$CODEX_ACCESS_TOKEN\" h\n"
        for file, asks in (("p/tools/reset.sh", True), ("p/tests/test_api.py", True), ("reset.sh", True), ("tools/reset", True), ("p/README.md", False), ("p/.github/workflows/ci.yml", False), ("t.toml", False),
                           ("out/runs/a/state.json", False), ("old/runs/a/state.json", False), (".ajx-console/x", False), ("p/my.sh", False)):
            run = self.attempt({}, (), "make reset")
            root = Path(run.spec["path"]).parent
            run.spec["trial"] = {"output_dir": str(root / "out"), "workspace_root": str(root / "ws")}
            (root / "old").mkdir()
            (root / "old" / "matrix-plan.json").write_text("{}")
            (root / file).parent.mkdir(parents=True, exist_ok=True)
            (root / file).write_text(sh.replace(token, "MY_" + token) if file == "p/my.sh" else sh + "[[cells]]\n" * (file == "t.toml"))
            with self.subTest(file), mock.patch.dict(os.environ, {token: "1"}, clear=True):
                other_shell.record(run)
                for later in ({token: "2"}, {}):
                    with mock.patch.dict(os.environ, later, clear=True):
                        self.assertEqual({*other_shell.others(run, True, ())[0]}, {token} if asks else set())
        name = "OPENAI_API_KEY"   # files that have the name, whatever they do with it, and those that have not or do not count
        for file, text, names in (case.values() for case in json.loads((HERE / "fixtures" / "agent_keys.json").read_text(encoding="utf-8"))):   # the Go test reads them too
            with self.subTest(file, text=text):
                self.assertEqual(self.asks({file: text}, {name: "1"}, {}), ([name] * names, []))
        self.assertEqual(self.asks({"a.sh": f"{name}={' ' * 300_000}$x\n"}, {name: "1"}, {}), ([name], []))   # and at once
        run = self.attempt({}, (), "make reset")   # with a profile only what the sign-in hands on counts, and there the key of its own agent too
        run.environment_profile, run.auth.harness = {"backend": "local"}, "claude-code"
        for conf, required in (({"required_env": ["ANTHROPIC_API_KEY"]}, ()), ({"env": {"ANTHROPIC_API_KEY": "${ANTHROPIC_API_KEY}"}}, ()), ({}, ("ANTHROPIC_API_KEY",))):
            run.auth.conf, run.auth.required_env, run.spec["auth"] = conf, required, {"a": conf}
            with mock.patch.dict(os.environ, {"ANTHROPIC_API_KEY": "1"}, clear=True):
                other_shell.record(run)
            for later, found in (({}, set()), ({"ANTHROPIC_API_KEY": "2"}, {"ANTHROPIC_API_KEY"})):
                with self.subTest(conf, required=required, later=later), mock.patch.dict(os.environ, later, clear=True):
                    self.assertEqual({*other_shell.others(run, True, ())[0]}, found)
        run = self.attempt({}, (), "make reset")   # the table hands it to its own agent: only missing says nothing, another one does
        run.auth.conf = {"env": {"ANTHROPIC_API_KEY": "${MY_KEY}"}}
        run.spec["auth"] = {"a": run.auth.conf}
        run.auth.harness = "claude-code"
        with mock.patch.dict(os.environ, {"MY_KEY": "1"}, clear=True):
            other_shell.record(run)
        for later, found in (({}, set()), ({"MY_KEY": "2"}, {"MY_KEY"})):
            with mock.patch.dict(os.environ, later, clear=True):
                self.assertEqual({*other_shell.others(run, True, ())[0]}, found)
        del run.state["shell_values"]["agent_keys"]   # an older ajx kept no mark of the keys
        with mock.patch.dict(os.environ, {"MY_KEY": "2", "OPENAI_API_KEY": "1"}, clear=True):
            self.assertEqual(other_shell.others(run, True, ())[0], {})

    def test_without_a_folder_for_the_key_it_asks_and_never_goes_on_unasked(self):
        run = self.attempt({}, (), "make reset")
        folder = Path(run.spec["path"]).parent / ".ajx-console"
        folder.write_text("a file has the name")
        run.run_dir, run.log, run.save = Path(run.spec["path"]).parent / "p", self.fail, lambda: None
        self.assertIn(f"ajx cannot write and read {folder}, so", other_shell.no_marks(run.spec))
        for check, says in (("test -f out.txt", False), ("npm test", True)):   # one that only reads asks nothing
            self.assertEqual(bool(other_shell.no_marks({**run.spec, "cells": [run.cell], "teardown": [], "verify": [{"type": "shell", "run": check}]})), says)
        with mock.patch.dict(os.environ, {"SHOP_DB": "v-secret", "GONE": "v-secret"}, clear=True):
            other_shell.record(run)
            for _ in range(2):   # the same shell asks too, for nobody can tell; a yes holds for one call
                said = other_shell.asks(run, True, ())
                self.assertRegex(said, r"^SHOP_DB cannot be compared .*\. ajx could not write and read `\.ajx-console` when this attempt began, .*That holds for one call")
                self.assertNotIn("v-secret", said + json.dumps(run.state))
                yes = Path(said.split("first type `touch ")[1].split("`")[0])
                self.assertEqual(yes.parent, run.run_dir)
                yes.touch()
                self.assertEqual(other_shell.asks(run, True, ()), "")
                other_shell.accept(run)
                self.assertFalse(yes.exists())
        folder.unlink()   # mended: one more question, and from then on there are marks
        with mock.patch.dict(os.environ, {"SHOP_DB": "own", "NEW": "1"}, clear=True):
            said = other_shell.asks(run, True, ())
            self.assertRegex(said, "^NEW is set, and was not|^GONE is not set, and was")
            yes = Path(said.split("first type `touch ")[1].split("`")[0])
            self.assertEqual(yes.parent, folder)
            yes.touch()
            self.assertEqual(other_shell.asks(run, True, ()), "")
            run.said_right = True
            other_shell.accept(run)
            self.assertEqual((other_shell.asks(run, True, ()), other_shell.no_marks(run.spec)), ("", ""))
        with mock.patch.dict(os.environ, {"SHOP_DB": "third", "NEW": "1"}, clear=True):
            self.assertIn("SHOP_DB has another value", other_shell.asks(run, True, ()))

    def test_what_the_trial_sets_or_takes_away_is_not_asked(self):
        first = {name: "postgres://h/1" for name in ("SET_HERE", "TAKEN_DB", "OPENAI_API_KEY", "AJX_TRIAL_DIR")}
        self.assertEqual(self.asks({}, first, {}, teardown="drop $SET_HERE $TAKEN_DB"), ([], []))

    def test_a_token_that_is_new_each_day(self):
        first, later = ({"SHOP_TOKEN": f"t{day}", "SHOP_ID": f"i{day}"} for day in (1, 2))
        self.assertEqual(self.asks({}, first, later, table=first), (["SHOP_ID", "SHOP_TOKEN"], []))
        with mock.patch.object(other_shell, "_DAY", {"SHOP_ID", "SHOP_TOKEN"}):   # those that ajx knows as such
            self.assertEqual(self.asks({}, first, later, table=first), ([], ["SHOP_ID", "SHOP_TOKEN"]))
            for then, now, names in ((first, {}, ["SHOP_ID", "SHOP_TOKEN"]), (first, {"SHOP_ID": "own"}, ["SHOP_ID", "SHOP_TOKEN"]), (first, {**later, "SHOP_ID": ""}, ["SHOP_ID", "SHOP_TOKEN"]),
                                     ({"SHOP_ID": "own"}, later, ["SHOP_ID", "SHOP_TOKEN"]), ({}, later, ["SHOP_ID", "SHOP_TOKEN"]), ({"SHOP_ID": "own", "SHOP_TOKEN": ""}, later, ["SHOP_ID", "SHOP_TOKEN"])):
                with self.subTest(then=then, now=now):   # gone, or lasting ones: another account
                    self.assertEqual(self.asks({}, then, now), (names, []))

    def test_files_that_were_moved_back_from_the_reports(self):
        run = self.attempt({}, (), "make reset")
        run.state["archived"] = {"workspace": "/nowhere/saved"}
        with mock.patch.dict(os.environ, {"SHOP_DB": "test"}, clear=True):
            other_shell.record(run)
        with mock.patch.dict(os.environ, {"SHOP_DB": "own"}, clear=True):
            self.assertIn("SHOP_DB has another value", other_shell.asks(run, True, ()))

    def test_which_checks_reach_another_place(self):
        run = self.attempt({}, ("SHOP_ID",), "make reset")
        run.spec["teardown"] = []
        for check, found, changed in (({"type": "a plugin's"}, {"COLOUR", "SHOP_ID"}, False), ({"type": "http", "url": "http://h:80/"}, set(), False),
                                      ({"type": "http", "url": "http://h:${COLOUR}/"}, {"COLOUR"}, True)):
            run.spec["verify"] = [check]
            with self.subTest(check), mock.patch.dict(os.environ, {"COLOUR": "red", "SHOP_ID": "1"}, clear=True):
                other_shell.record(run)
                with mock.patch.dict(os.environ, {"COLOUR": "blue", "SHOP_ID": "2"}, clear=True):
                    self.assertEqual(set(other_shell.others(run, False, [check])[0]), found)
                    self.assertEqual(other_shell.address_changed(run), changed)   # the sign-in says nothing of an address

    def test_the_address_of_an_http_check(self):
        for profile in (None, {"backend": "container"}):   # ajx fills it in on this machine, past [env] and a profile
            run = self.attempt({}, (), "make reset")
            run.environment_profile, run.spec["teardown"] = profile, []
            run.spec["verify"] = [{"type": "http", "url": "http://h:${SET_HERE}/${PAGE}", "location": "host"}]
            with mock.patch.dict(os.environ, {"SET_HERE": "1", "PAGE": "a", "COLOUR": "red"}, clear=True):
                other_shell.record(run)
                self.assertEqual(other_shell.asks(run, False, run.spec["verify"]), "")
            with mock.patch.dict(os.environ, {"SET_HERE": "2", "PAGE": "a"}, clear=True):
                self.assertEqual(other_shell.others(run, False, run.spec["verify"]), ({"SET_HERE": "has another value than when this attempt began"}, set()))
                self.assertNotIn("SET_HERE", other_shell.others(run, True, ())[0])   # the cleanup gets that of [env]
                del run.state["shell_values"]["values"]["SET_HERE"]
                self.assertEqual(other_shell.others(run, False, run.spec["verify"])[0], {"SET_HERE": "is set, and was not when this attempt began"})
                del run.state["shell_values"]["addresses"]   # an older ajx kept no mark of it
                self.assertEqual(other_shell.others(run, False, run.spec["verify"])[0], {})


if __name__ == "__main__":
    unittest.main()
