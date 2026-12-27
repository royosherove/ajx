"""The credential that a trial names is the one that the agent uses. fixtures/payers.json holds the one table of who takes which
credential first, and the cases; the Go CLI's test reads the same file."""

import contextlib
import json
import os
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
from ajx import payers, spec as specmod  # noqa: E402
from ajx.base import withheld  # noqa: E402

FIXTURE = json.loads((ROOT / "tests" / "fixtures" / "payers.json").read_text(encoding="utf-8"))


def trial(case, home):
    """The trial file of a case: its auth is a table, the bare name of a type, or nothing."""
    auth = case["auth"] or ""
    use, table = ("", "") if not auth else (f'auth="{auth}"\n', "") if "=" not in auth else ('auth="a"\n', f"[auth.a]\n{auth}")
    reports = case["harness"] in ("claude-code", "codex", "kiro-cli", "mine")   # the others cannot write a report
    reporter = f'"{case["harness"]}"\n{use}' if reports and case["harness"] != "mine" else f'"claude-code"\n{use if reports else ""}'
    return (f'[trial]\nid="t"\nproduct="p"\nworkspace_root="{{HOME}}/ws"\noutput_dir="out"\n[[verify]]\nname="v"\nrun="true"\n'
            f'[task]\nprompt_file="task.md"\n[reporter]\nharness={reporter}[[cells]]\nid="c"\nharness="{case["harness"]}"\n{use}{case["cell"]}\n'
            f'{table}{case["more"]}').replace("{HOME}", str(home))


class PayersTest(unittest.TestCase):
    def test_the_table_is_that_of_the_go_cli(self):
        self.assertEqual(payers.PAYERS, FIXTURE["order"])
        self.assertEqual(payers.PAYER_OF, FIXTURE["types"])

    @contextlib.contextmanager
    def loaded(self, case):
        """The trial of a case, in a shell that has nothing but what the case names."""
        names = {name for orders in payers.PAYERS.values() for order in orders for rank in order for name in rank.split("|")} | {"MY_KEY", "CODEX_HOME", "SHOP_TOKEN"}
        with self.subTest(case["name"]), tempfile.TemporaryDirectory(prefix="ajx-payers-") as temp, mock.patch.dict(os.environ):
            for name in names:
                os.environ.pop(name, None)
            home = Path(temp).resolve()
            os.environ.update({name: "made-up" for name in case["shell"]}, HOME=str(home))
            for name, text in {"task.md": "x\n", "trial.toml": trial(case, home), **case.get("files", {})}.items():
                (home / name).parent.mkdir(parents=True, exist_ok=True)
                (home / name).write_text(text, encoding="utf-8")
            yield specmod.load(home / "trial.toml")

    def test_what_each_sign_in_keeps_from_its_agent(self):
        for case in FIXTURE["cases"]:
            with self.loaded(case) as spec:
                cell = spec["cells"][0]
                for cell, want in ((cell, case["kept"]), ({**spec["reporter"], "id": "reporter"}, case["reporter"])):
                    auth = specmod.auth_for(spec, cell)
                    env = auth.env() if cell["id"] == "reporter" else specmod.worker_env(spec, cell, auth)
                    self.assertEqual(payers.kept(auth, withheld(auth, spec, cell, env, {}, cell.get("runner"))), want, cell["id"])

    def test_a_named_credential_that_is_empty(self):
        for case in FIXTURE["empty"]:
            with self.loaded(case) as spec:
                self.assertEqual(specmod.missing_keys(spec, spec["cells"][0]), case["missing"])
                auth = specmod.auth_for(spec, spec["cells"][0])
                env = specmod.worker_env(spec, spec["cells"][0], auth)
                self.assertEqual(payers.commands_miss(auth, env), case.get("holds_cleanup", []), "what the checks and the cleanup miss")
                said = [one for one in payers.problems(auth, env) if "MY_KEY" in one or "SHOP_TOKEN" in one]   # only when a start does
                self.assertEqual(said, [one for one in case["missing"] if not one.startswith("reporter: ") and one in said], "doctor")


if __name__ == "__main__":
    unittest.main()
