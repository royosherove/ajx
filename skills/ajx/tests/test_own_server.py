"""A server of the person's own that a check can ask is named before the start and beside the verdict (Go: internal/spec/ownserver_test.go)."""
import json
import os
import socket
import subprocess
import sys
import tempfile
import unittest
from pathlib import Path
from types import SimpleNamespace
from unittest import mock

import _guard  # noqa: F401  (no test starts a real agent program)

HERE = Path(__file__).resolve().parent
sys.path.insert(0, str(HERE.parent / "lib"))
from ajx import check_truth, own_server, runner, spec as specmod  # noqa: E402

CASES = json.loads((HERE / "fixtures" / "own_server.json").read_text())
SERVER = """import os, socket, time
at = os.environ["ON"]; s = socket.socket(socket.AF_INET6 if ":" in at else socket.AF_INET); s.bind((at, int(os.environ["AT"]))); s.listen()
print(s.getsockname()[1], flush=True); time.sleep(600)"""


class OwnServer(unittest.TestCase):
    def setUp(self):
        folder = tempfile.TemporaryDirectory()
        self.addCleanup(folder.cleanup)
        self.dir = Path(folder.name).resolve()
        for name in ("p/web/src", "p/api", "p/web2", "p/web/ws/0123456789"):
            (self.dir / name).mkdir(parents=True)

    def server(self, folder, host="127.0.0.1", port=-1, words=()):
        for number in range(30001, 32000):
            if port >= 0:
                break
            with socket.socket(socket.AF_INET6 if ":" in host else socket.AF_INET) as one:
                try:
                    one.bind((host, number))
                    port = number
                except OSError:
                    continue
        env = {"PATH": os.environ["PATH"], "ON": host, "AT": str(port)}
        words = [word.replace("DIR", str(self.dir)) for word in words]
        if words and words[0].startswith("MARK "):
            name, _, value = words.pop(0)[5:].partition("=")
            env[name] = value
        proc = subprocess.Popen([sys.executable, "-c", SERVER, *words], cwd=self.dir / folder, env=env, stdout=subprocess.PIPE, stderr=subprocess.DEVNULL, text=True)
        self.addCleanup(lambda: (proc.kill(), proc.wait(), proc.stdout.close()))
        line = proc.stdout.readline()
        if not line:
            self.skipTest(f"no server at {host} here")
        return int(line), proc.pid

    def trial(self, check, more="", port=0, harness='"claude-code"'):
        (self.dir / "task-prompt.md").write_text("x\n")
        (self.dir / "trial.toml").write_text(
            f'[trial]\nid = "t"\nproduct = "p"\nworkspace_root = "{self.dir}/p/web/ws"\n[task]\nprompt_file = "task-prompt.md"\nfixture_dir = "p/web"\n'
            f'[[verify]]\nname = "c"\n{check}\n{more}[[cells]]\nid = "a"\nharness = {harness}\n'.replace("PORT", str(port)))
        return specmod.load(self.dir / "trial.toml")

    def test_the_persons_own_server_is_named(self):
        for case in CASES:
            with self.subTest(case["name"]):
                self.setUp()
                port, pid = self.server(case["folder"], case["host"], case["port"], case["words"])
                spec = self.trial(case["check"], case["more"], port)
                plan = specmod.run_plan(spec)
                said = "\n".join(own_server.warnings(spec, plan))
                self.assertEqual(bool(said), case["said"], said)
                run, check, res = SimpleNamespace(spec=spec, cell=plan[0][0]), spec["verify"][0], {"server": {"port": port, "unknown": True}}
                note = own_server.note(run, check, res, own_server.before(run, check), "")
                self.assertEqual(bool(note), case["said"], note)
                if said:
                    self.assertRegex(said, rf"listens on port {port} \(pid {pid} \(.*`curl -s -m 5 http://localhost:{port}/ \|\| true`")
                    self.assertIn(f"listened on port {port} (pid {pid} (", note)
                    self.assertEqual(own_server.note(run, check, res, {}, f"port {port} was in use"), "")
                if case["port"] == 0:   # such a port counts when a file at the top of the project names it
                    (self.dir / "p/web/vite.config.js").write_text(f"port: {port},\n")
                    self.assertEqual(len(own_server.warnings(spec, plan)), 1)
            self.doCleanups()

    def test_it_stands_beside_the_verdict_and_changes_none(self):
        port, pid = self.server("p/web")
        for run_, outcome in (("sh ./ok.sh", "succeeded"), ("sh ./no.sh", "failed")):
            (self.dir / "p/web/ok.sh").write_text("exit 0\n")
            (self.dir / "p/web/no.sh").write_text("exit 1\n")
            (self.dir / "ws").mkdir(exist_ok=True)
            spec = self.trial(f'run = "{run_}"', '[adapters.sh1]\nversion = ["true"]\nexecute = ["true"]\n', harness='"sh1"')
            spec["trial"]["workspace_root"] = self.dir / "ws"
            lines = []
            one = runner.Run(spec, spec["cells"][0], 1, lines.append)
            one.go(["prepare", "execute", "verify", "teardown", "archive"])
            self.assertTrue((one.run_dir / "verify.json").exists(), (one.state, lines))
            verify = json.loads((one.run_dir / "verify.json").read_text())
            self.assertEqual(verify["outcome"], outcome)
            self.assertIn(f"listened on port {port} (pid {pid} (", "".join(verify["check_notes"]))
            self.assertIn("listened on port", "\n".join(lines))
            runner._remove_own_tree(self.dir / "ajx-reports")

    def test_a_search_that_fails_says_nothing(self):
        self.server("p/web")
        spec = self.trial("run = 'npm test'")
        plan = specmod.run_plan(spec)
        with mock.patch.object(check_truth, "_ask", return_value=""), mock.patch.object(own_server.Path, "read_text", side_effect=PermissionError):
            self.assertEqual(own_server.warnings(spec, plan), [])
        with mock.patch.object(check_truth, "_folder", return_value=""), mock.patch.object(check_truth, "_ask", return_value="p\nnx\n"):
            self.assertEqual(own_server.warnings(spec, plan), [])


if __name__ == "__main__":
    unittest.main()
