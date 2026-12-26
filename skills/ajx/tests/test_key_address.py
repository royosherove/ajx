"""A key and the address it is for. fixtures/key-address-cases.json is the one list, which the Go CLI's test reads too: each place
of a key by each place of its address, and what both say, word for word. Each cure is typed as it is printed."""

import json
import os
import re
import sys
import tempfile
import tomllib
import unittest
from pathlib import Path
from unittest import mock

sys.dont_write_bytecode = True
ROOT = Path(__file__).resolve().parents[1]
sys.path.insert(0, str(ROOT / "lib"))

import _guard  # noqa: F401, E402  (no test starts a real agent program)
import _testenv  # noqa: F401, E402  (own HOME, TMPDIR and sign-in variables)
from ajx import spec as specmod  # noqa: E402

CASES = json.loads((ROOT / "tests" / "fixtures" / "key-address-cases.json").read_text(encoding="utf-8"))
NAMES = ("ANTHROPIC_API_KEY", "ANTHROPIC_AUTH_TOKEN", "ANTHROPIC_BASE_URL", "OPENAI_API_KEY", "OPENAI_BASE_URL", "CODEX_API_KEY",
         "CLAUDE_CONFIG_DIR", "CODEX_HOME", "CLAUDE_CODE_USE_BEDROCK", "CLAUDE_CODE_USE_VERTEX", "CLAUDE_CODE_USE_FOUNDRY")
HEAD = ('[trial]\nid = "t"\nproduct = "p"\nworkspace_root = "{HOME}/ws"\noutput_dir = "out"\n[[verify]]\nname = "v"\nrun = "true"\n'
        '[task]\nprompt_file = "task.md"\n')
GATEWAY, KEY = "https://gw.example/v1", "gwkey-made-up-0001"


def dumped(value):
    """A value as TOML."""
    if isinstance(value, dict):
        return "{" + ", ".join(f"{json.dumps(name)} = {dumped(item)}" for name, item in value.items()) + "}"
    if isinstance(value, list):
        return "[" + ", ".join(map(dumped, value)) + "]"
    return json.dumps(value)


def typed(raw, said):
    """Do what the text tells: change the trial file, with the words that it prints."""
    if "is not that account" in said:   # the way without `codex login`
        name, *lines = re.search(r'and \[auth\.(\w+)\] with (type = "[^"]*") and (env = .*)$', said).groups()
        raw.setdefault("auth", {})[name] = tomllib.loads("\n".join(lines))
        (raw["reporter"] if said.startswith("reporter: ") else raw["cells"][0])["auth"] = re.search(r': auth = "(\w+)"', said)[1]
        return
    said = said.replace('"..."', json.dumps(GATEWAY)).replace("the key itself, or a ${VARIABLE} that holds it", KEY)
    said = said.replace("openai_base_url=" + json.dumps(GATEWAY), f'openai_base_url="{GATEWAY}"')
    said = said if "takes only that key away" in said else said[said.rfind("Write the right one (that one counts too) as"):] if "Move them" not in said else said
    auth, reporter = raw.setdefault("auth", {}), "under [reporter]" in said
    if "Move them to args" in said:
        name, kind = re.search(r'in \[auth\.([\w-]+)\] \(type = "([\w-]+)"\)', said).groups()
        table = auth.setdefault(name, {"type": kind})
        for cell in raw["cells"]:
            table["args"] = table.get("args", []) + cell.pop("args", []) + cell.pop("permission_args", [])
        return
    if "takes only that key away" in said:
        name = "report" if "under [reporter]" in said else re.search(r"Write \[auth\.([\w-]+)\]", said)[1]
        if copy := re.search(r"as a copy of \[auth\.([\w-]+)\]", said):
            auth[name] = json.loads(json.dumps(auth[copy[1]]))
        if name == "report":
            raw["reporter"]["auth"] = name
        table = auth.setdefault(name, {})
        table["type"] = re.search(r'with type = "([\w-]+)"', said)[1]
        table["unset"] = [*table.get("unset", []), re.search(r'(?:unset = \[|and )"(\w+)"(?:\]| added to its unset)$', said)[1]]
        return
    name = "report" if reporter else re.search(r"in \[auth\.([\w-]+)\]", said)[1]
    if reporter:
        assert 'auth = "report" under [reporter], and [auth.report]' in said, said
        raw["reporter"]["auth"] = "report"
    if copy := re.search(r"as a copy of \[auth\.([\w-]+)\]", said):
        auth[name] = json.loads(json.dumps(auth[copy[1]]))
    table = auth.setdefault(name, {})
    if new := re.search(r' with (type = "[^"]*"(?:, | and )env = \{(?:\$\{\w+\}|[^}])*\}(?: and args = \[.*?\])?)', said):
        table.update(tomllib.loads(re.sub(r"(?:, | and )(?=(?:env|args) = )", "\n", new[1])))
    else:
        added = re.search(r'(?:: add|with) (\w+ = "[^"]*") (?:added )?to its env', said)
        table.setdefault("env", {}).update(tomllib.loads(added[1]))


class KeyAddressTest(unittest.TestCase):
    def setUp(self):
        temp = tempfile.TemporaryDirectory(prefix="ajx-key-address-")
        self.addCleanup(temp.cleanup)
        self.root = Path(temp.name).resolve()

    def told(self, home):
        """(what ajx does with this trial: go, note or stop; its words)"""
        spec = specmod.load(home / "trial" / "trial.toml")
        plan = specmod.run_plan(spec)
        said = [problem for cell, _ in plan for problem in specmod.setting_problems(spec, cell)]
        said += [why for why in [specmod.reporter_key_problem(spec)[0]] if why]
        notes = specmod._key_warning(spec, plan)
        self.assertLessEqual(len(notes), 1)
        return ("stop", said) if said else ("note", notes) if notes else ("go", [])

    def placed(self, number, case):
        home = self.root / str(number)
        for name, text in {"trial/task.md": "Say hi\n", "trial/trial.toml": HEAD.replace("{HOME}", str(home)) + case["trial"], **case["files"]}.items():
            (home / name).parent.mkdir(parents=True, exist_ok=True)
            (home / name).write_text(text.replace("{DIR}", str(home / "trial")), encoding="utf-8")
        for name in NAMES:
            os.environ.pop(name, None)
        os.environ.update({**case["shell"], "HOME": str(home)})
        return home

    def test_the_whole_list(self):
        for number, case in enumerate(CASES):
            with self.subTest(case["name"]), mock.patch.dict(os.environ):
                home = self.placed(number, case)
                want, said = self.told(home)
                self.assertEqual((want, [text.replace(str(home), "~") for text in said]), (case["want"], case["says"]))
                for text in said:
                    self.assertNotIn("made-up", text)
                    self.assertNotIn("gw.example", text)

    def test_who_pays_stays_for_an_attempt(self):
        """Whether a sign-in was copied when the attempt began decides, not what lies in the person's folder later."""
        from ajx.builtin.codex import CodexChatGPT
        with mock.patch.dict(os.environ, CODEX_HOME=str(self.root)):
            for signed_in in (False, True):
                if signed_in:
                    (self.root / "auth.json").write_text('{"tokens": {"id_token": "x"}}', encoding="utf-8")
                for state, want in (({}, signed_in), ({"sign_in_copied": False}, False), ({"sign_in_copied": True}, True)):
                    self.assertEqual(bool(CodexChatGPT({}).withhold({}, {}, state)), want, (signed_in, state))

    def test_each_cure_works_as_it_is_printed(self):
        tried = 0
        for number, case in enumerate(CASES):
            with self.subTest(case["name"]), mock.patch.dict(os.environ):
                home = self.placed(number, case)
                path = home / "trial" / "trial.toml"
                want, said = self.told(home)
                if not said or not all(re.search(r"Write the right one \(that one counts too\) as|Move them to args|takes only that key away|is not that account", text) for text in said):
                    continue
                tried += 1
                for _ in range(2):   # a line can name the worker's call when the reporter's is right
                    raw = tomllib.loads(path.read_text(encoding="utf-8"))
                    for text in said:
                        typed(raw, text)
                    path.write_text("\n".join(f"{name} = {dumped(value)}" for name, value in raw.items()), encoding="utf-8")
                    want, said = self.told(home)
                    if want == "go":
                        break
                self.assertEqual(want, "go", said)
        self.assertGreater(tried, 40)


if __name__ == "__main__":
    unittest.main()
