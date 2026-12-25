"""What leads to real things outside the workspace is told in one warning before the start, by name and never by value. The cases
are shared with the Go suite (internal/spec)."""

import json
import os
import re
import sys
import tempfile
import unittest
from pathlib import Path
from unittest import mock

HERE = Path(__file__).resolve().parent
sys.path.insert(0, str(HERE.parent / "lib"))

import _testenv  # noqa: F401, E402  (own HOME, TMPDIR and sign-in variables; no real agent program)
from ajx import real_things  # noqa: E402

SHARED = json.loads((HERE / "fixtures" / "real_things.json").read_text())


class RealThingsTests(unittest.TestCase):
    def test_what_leads_to_real_things_is_told_in_one_warning(self):
        for case in SHARED["cases"]:
            with self.subTest(case["name"]), tempfile.TemporaryDirectory() as tmp:
                root = Path(tmp).resolve()
                (root / "proj").mkdir()
                for name, text in case.get("files", {}).items():
                    (root / "proj" / name).parent.mkdir(parents=True, exist_ok=True)
                    (root / "proj" / name).write_text(text.replace("@P@", str(root / "proj")).replace("{at}", "@"))
                env = {name: "" for name in os.environ if any(re.search(v["name"], name) for v in real_things.LIST["variables"])}
                env.update({name: value.replace("@P@", str(root / "proj")).replace("{at}", "@") for name, value in case.get("env", {}).items()})
                commands = lambda key, location: [{"type": "shell", "run": run, "location": location} for run in case.get(key, [])]  # noqa: E731
                cell = {"id": "a", "harness": "sh1", **case.get("cell", {})}
                spec = {"path": str(root / "trial/trial.toml"), "task": {"fixture_dir": str(root / "proj"), "prompt_text": case.get("prompt", "")},
                        "env": case.get("set", {}), "setup": commands("setup", "environment"), "preflight": [], "teardown": [],
                        "verify": commands("verify", case.get("location", "host")), "adapters": {"sh1": {"execute": ["sh"]}, **case.get("adapters", {})},
                        "environments": {"box": {"backend": "container"}},
                        "trial": {"output_dir": str(root / "trial/ajx-reports"), "workspace_root": str(root / "all")}}
                with mock.patch.dict(os.environ, env):
                    said = real_things.real_things(spec, [(cell, 1), (cell, 2)])
                self.assertEqual(len(said), min(len(case["says"]), 1), said)
                for words in case["says"]:
                    self.assertIn(words, said[0])
                for piece in ("hunter", "corp-prod", "10.0.4.7", "shop"):
                    self.assertFalse(said and piece in said[0], said)
                for value in env.values():
                    self.assertFalse(said and len(value) > 4 and value in said[0], said)


if __name__ == "__main__":
    unittest.main()
