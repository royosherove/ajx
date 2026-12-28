"""Which variables of the shell an owed cleanup asks about. internal/parity/other_shell_parity_test.go has whole runs of both CLIs. All names and
values are made up; the environment is replaced for each look."""

import json
import os
import sys
import tempfile
import unittest
from pathlib import Path
from types import SimpleNamespace
from unittest import mock

HERE = Path(__file__).resolve().parent
sys.path.insert(0, str(HERE.parent / "lib"))

import _guard  # noqa: F401, E402  (no test starts a real agent program)
from ajx import other_shell, runner, unrun_setup  # noqa: E402

TERMINAL = {"HOME": "/h", "PWD": "/h/p", "SHLVL": "1", "WINDOW_NAME": "w0", "LINK_FROM": "10.0.0.2 5022 10.0.0.9 22", "SCREEN": "localhost:10.0", "http_proxy": "http://proxy:3128"}
ANOTHER = {"HOME": "/h", "PWD": "/h", "OLDPWD": "/h/p", "SHLVL": "3", "WINDOW_NAME": "w5", "LINK_FROM": "10.0.0.7 6011 10.0.0.9 22", "SCREEN": "localhost:12.0", "http_proxy": "http://other:3128"}

FORMS = {"Makefile": "SHOP_NAME ?= own\n", "compose.yml": "environment:\n  - SHOP_NAME\n", "m.py": 'os.environ.setdefault("SHOP_NAME", "own")', "s.py": "class S(BaseSettings):\n    shop_name: str",
         "p.py": 'env_prefix="SHOP_"', "d.js": "const { SHOP_NAME = 'own' } = process.env", ".env.example": "\ufeffSHOP_NAME=own\r\n", "justfile": 'env_var("SHOP_NAME")'}


class OtherShellTest(unittest.TestCase):
    def asks(self, files, first, later, table=(), teardown="make reset"):
        root = Path(self.enterContext(tempfile.TemporaryDirectory())).resolve()
        for name, text in files.items():
            if isinstance(text, str) and text != "@GONE@":
                (root / "p" / name).parent.mkdir(parents=True, exist_ok=True)
                (root / "p" / name).write_text(text)
        run = SimpleNamespace(environment_profile=None, auth=SimpleNamespace(conf={"required_env": list(table)}, unset=lambda: ["TAKEN_*"], harness="", plugin_name="inherit"),
                              cell={"id": "a", "harness": "sh1"}, state={"paths": {"workspace": str(root / "p")}},
                              spec={"path": str(root / "trial.toml"), "task": {"fixture_dir": str(root / "p")}, "env": {"SET_HERE": "x"}, "trial": {}, "adapters": {"sh1": {"execute": ["sh"]}},
                                    "verify": [], "setup": [], "teardown": [{"run": teardown, "location": "host"}]})
        run._shell_names = lambda commands: runner.Run._shell_names(run, commands)
        with mock.patch.dict(os.environ, first, clear=True):
            other_shell.record(run)
        with mock.patch.dict(os.environ, later, clear=True):
            found, told = other_shell.others(run, True, ())
        return sorted(set(found) - told), sorted(told)

    def test_no_healthy_project_asks_after_a_change_of_terminal(self):
        shared = json.loads((HERE / "fixtures" / "unrun_setup.json").read_text())
        for case in (*shared["cases"], *shared["told"]):
            with self.subTest(case["name"]):
                self.assertEqual(self.asks(case.get("files") or {}, TERMINAL, ANOTHER), ([], []))

    def test_a_name_counts_wherever_a_file_of_the_project_has_it(self):   # internal/spec/mentions_test.go has the same ones
        for file, text in FORMS.items():
            with self.subTest(text):
                self.assertEqual(self.asks({file: text}, {"SHOP_NAME": "test"}, {}), (["SHOP_NAME"], []))
                self.assertEqual(self.asks({file: text}, {}, {"SHOP_NAME": "own"}), (["SHOP_NAME"], []))
        for file, text in {"a.py": "SHOP_NAMES = MY_SHOP_NAME", "vendor/x/a.go": "SHOP_NAME", "yarn.lock": "SHOP_NAME"}.items():
            self.assertEqual(self.asks({file: text}, {"SHOP_NAME": "test"}, {}), ([], []))

    def test_a_linked_folder_is_looked_into_and_a_closed_one_is_never_taken_for_empty(self):   # so in internal/spec/mentions_test.go
        root = Path(self.enterContext(tempfile.TemporaryDirectory()))
        for name in ("p", "t", "shared", "shut"):
            (root / name).mkdir()
        looked = lambda: unrun_setup.mentions(str(root / "t"), [str(root / "p")], {"SHOP_NAME", "OTHER"})  # noqa: E731
        (root / "p/round").symlink_to(root / "p")
        (root / "p/conf").symlink_to("../shared")
        (root / "p/nowhere").symlink_to("../none")
        self.assertEqual(looked(), set())
        (root / "shared/big.py").write_text("#" * (1 << 20) + "\nSHOP_NAME")
        self.assertEqual(looked(), {"SHOP_NAME"})
        (root / "shared/big.py").write_bytes(b"\0SHOP_NAME")
        self.assertEqual(looked(), set())
        with mock.patch.object(unrun_setup, "_ROOM", 3):
            self.assertEqual(looked(), {"SHOP_NAME", "OTHER"})
        if os.getuid():
            (root / "p/shut").symlink_to(root / "shut")
            (root / "shut").chmod(0)
            self.addCleanup((root / "shut").chmod, 0o700)
            self.assertEqual(looked(), {"SHOP_NAME", "OTHER"})

    def test_what_the_trial_sets_or_takes_away_is_not_asked(self):
        first = {name: "postgres://h/1" for name in ("SET_HERE", "TAKEN_DB", "OPENAI_API_KEY", "AJX_X")}
        self.assertEqual(self.asks({}, first, {}, teardown="drop $SET_HERE $TAKEN_DB"), ([], []))

    def test_a_token_that_is_new_each_day(self):
        first, later = ({"SHOP_TOKEN": f"t{day}", "SHOP_ID": f"i{day}"} for day in (1, 2))
        self.assertEqual(self.asks({}, first, later, table=first), (["SHOP_ID", "SHOP_TOKEN"], []))
        with mock.patch.object(other_shell, "_EACH_DAY", {"SHOP_ID"}), mock.patch.object(other_shell, "_DAY", "SHOP_TOKEN"):   # one that ajx knows as such
            self.assertEqual(self.asks({}, first, later, table=first), ([], ["SHOP_ID", "SHOP_TOKEN"]))


if __name__ == "__main__":
    unittest.main()
