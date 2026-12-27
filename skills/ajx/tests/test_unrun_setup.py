"""Which files of the workspace still lead to the person's own things though a [[setup]] changes that. The cases are shared with the Go suite (internal/spec)."""

import json
import os
import random
import re
import subprocess
import sys
import tempfile
import time
import unittest
from pathlib import Path

HERE = Path(__file__).resolve().parent
sys.path.insert(0, str(HERE.parent / "lib"))

import _guard  # noqa: E402  (no test starts a real agent program)
from ajx import unrun_setup  # noqa: E402
from ajx.real_things import LIST  # noqa: E402

SHARED = json.loads((HERE / "fixtures" / "unrun_setup.json").read_text())


class UnrunSetupTests(unittest.TestCase):
    def test_a_password_is_no_name_of_a_database(self):   # a mark of it could be guessed
        for name, want in (("DB_PASSWD", False), ("MYSQL_DB_PASSWD", False), ("DB_PASSWORD_DEV", False), ("DB_PASS_2", False), ("DB_PWD", False), ("DB_NAME", True), ("PASSPORT_DB", True), ("DB_NAME_DEV", True)):
            found = [m for m in re.finditer(unrun_setup.LIST["names"], f"{name}=shop\n", re.A) if not unrun_setup._has(unrun_setup.LIST["not_name"], m[0])]
            self.assertEqual(bool(found), want, name)

    def test_what_still_leads_to_the_persons_own_things(self):
        for case in SHARED["cases"]:
            with self.subTest(case["name"]), tempfile.TemporaryDirectory() as tmp:
                project, workspace = Path(tmp).resolve() / "proj", Path(tmp).resolve() / "ws"
                project.mkdir()
                server = subprocess.Popen(["sleep", "60"], cwd=project)
                try:
                    for commit in (case[key] for key in ("older", "head") if key in case):
                        for name, text in commit.items():
                            (project / name).parent.mkdir(parents=True, exist_ok=True)
                            (project / name).write_text(text)
                            if text == "@GONE@":   # it is out of git from here on
                                (project / name).unlink()
                        subprocess.run(["sh", "-c", "git init -q && git add -A && git -c user.name=a -c user.email=a commit -qm a"], cwd=project, check=True)
                    def put(folder, name, text):
                        if text is None:
                            (folder / name).unlink()
                            return
                        (folder / name).parent.mkdir(parents=True, exist_ok=True)
                        (folder / name).write_text(text.replace("@PID@", str(server.pid)).replace("@P@", str(project)).replace("@W@", str(workspace)))
                    for name, text in case["files"].items():
                        put(project, name, text)
                        put(workspace, name, text)
                    for name, to in case.get("links", {}).items():
                        (project / name).symlink_to(to)
                        (workspace / name).symlink_to(to)
                    since = time.time() - 3600
                    for name in case.get("old", []):
                        os.utime(workspace / name, (since, since - 3600))
                        if case.get("yours_old"):
                            os.utime(project / name, (since, since - 7200))
                    spec = {"task": {"fixture_dir": str(project)}, "env": {}, "trial": {}, "adapters": {"sh1": {"execute": ["sh"]}}, "setup": [{"run": run} for run in case["setup"]],
                            "teardown": [{"run": run} for run in case.get("teardown", ["./stop.sh"])]}
                    cell = {"id": "a", "harness": "sh1"}
                    noted = unrun_setup.leads_from(str(project))
                    noted["files"] = unrun_setup.leads(spec, cell, [], noted, str(workspace), "salt")
                    for i, run in enumerate(case.get("done", []), 1):
                        subprocess.run(["/bin/sh", "-c", run], cwd=workspace, env={"PATH": _guard.system_path(), "AJX_RUN_TOKEN": "t0k"}, capture_output=True)
                        unrun_setup.leads_after(spec, cell, noted, str(workspace), "salt")
                        noted["ended"] = i == len(case["setup"])
                        noted["files"] = unrun_setup.leads(spec, cell, noted["files"], noted, str(workspace), "salt")
                    for name in case.get("back", []):
                        put(workspace, name, case["files"][name])
                        os.utime(workspace / name, (time.time(), time.time() + 1))   # the worker is later than the setup
                    for name, text in case.get("workspace", {}).items():
                        put(workspace, name, text)
                        if text is not None:
                            os.utime(workspace / name, (time.time(), time.time() + 1))
                    if not noted["ended"]:
                        noted["files"] = unrun_setup.leads(spec, cell, noted["files"], noted, str(workspace), "salt")
                    undone = unrun_setup.still_leads(spec, cell, noted, str(workspace), "salt")
                    self.assertEqual(sorted(one["file"] for one in undone), case["live"])
                    if "step" in case:
                        self.assertEqual(unrun_setup.step_for(undone, str(workspace)), case["step"].replace("@W@", str(workspace)))
                    for one in undone:   # it holds until the person says that it may stay
                        os.utime(workspace / one["file"], (time.time(), time.time() + 60))
                        self.assertTrue(unrun_setup.still_leads(spec, cell, noted, str(workspace), "salt"))
                        subprocess.run(["sh", "-c", unrun_setup.STAYS + ' "$0"', str(workspace / one["file"])], check=True)
                    self.assertEqual(unrun_setup.still_leads(spec, cell, noted, str(workspace), "salt"), [])
                finally:
                    server.kill()
                    server.wait()

    def test_a_megabyte_on_one_line_takes_seconds(self):
        """The Go suite has the same forms. Before, each address looked at the whole line again: minutes for a third of it."""
        size, head = 1 << 20, "https://x.io database host "
        with tempfile.TemporaryDirectory() as tmp:
            for name, text in {
                "addresses.json": "".join(f'"https://img{i}.shop.io/{i}",' for i in range(size // 32)),
                "databases.json": "postgres" + "".join(f'{{"host":"h{i}.shop.io","name":"db{i}"}},' for i in range(size // 44)),
                "values.env": "".join(f"DB_X{i}_HOST=h{i}.shop.io DB_NAME{i}=n{i} " for i in range(size // 48)),
                ".env": "".join(f"DB_NAME=a{i} DB_HOST=h{i}.io PORT={i}\n" for i in range(size // 40)),
                "quotes.js": head + '"' * size, "word.js": head + "a" * size, "keys.js": head + "passkey" * (size // 7), "dots.js": head + "a." * (size // 2) + "://x",
            }.items():
                with self.subTest(name):
                    path, began = Path(tmp, name), time.process_time()
                    path.write_text(text[:size - 1])
                    look = unrun_setup._Leading.__new__(unrun_setup._Leading)
                    look.ways, look.own, look.salt, look.cleans = unrun_setup.waysback._WaysBack(tmp, tmp, True, lambda *_: (), ""), {}, "salt", ""
                    look.marks(str(path), name, True)
                    look.text(str(path))
                    self.assertLess(time.process_time() - began, 20)

    def test_the_faster_forms_find_the_same(self):
        pick, had = random.Random(5), lambda found: [(m.span(), m.groups()) for m in found]
        parts = ["a", "db", "host", "name", "port", "catalog", "key", "pass", "secret", "://", "postgres", "jdbc:oracle:x:@", "tcp(", ".", "-", "+", "_", "/", "@", ":", "=", ")", '"', " ", ",", "1", "HOST", "DB", "pg", "\u00e9"]
        for _ in range(3000):
            text = "".join(pick.choices(parts, k=pick.randint(1, 30)))
            with self.subTest(text):
                self.assertEqual(had(unrun_setup._urls(text)), had(re.finditer(LIST["store_url"], text, re.A)))
                self.assertEqual(had(unrun_setup._NAMES.finditer(text)), had(re.finditer(LIST["names"], text, re.A)))
                self.assertEqual(bool(unrun_setup._ENV_HOST.search(text)), bool(re.search(LIST["env_host"], text, re.A)))
                self.assertEqual(unrun_setup._SECRET.sub(r"\1", text), re.sub(LIST["secret_value"], "", text, flags=re.A))


if __name__ == "__main__":
    unittest.main()
