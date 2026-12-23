"""A worker behind [runner] type = "wrapper": doctor and run say what validate says before it starts, and no record
calls its configuration isolated or clean when ajx cannot know that. The Go twin is internal/cli/prefix_far_side_test.go."""

import json
import os
import subprocess
import sys
import tempfile
import unittest
from pathlib import Path

import _guard  # noqa: F401, E402  (no test starts a real agent program)

AJX = Path(__file__).resolve().parents[1] / "bin/ajx"
CANNOT_TELL = "WARNING cell cc: ajx cannot tell whether runner.prefix (my-box ...) keeps"
DROPPED = "what ajx sets here: AWS_PROFILE ([env]), CLAUDE_CONFIG_DIR (config folder)"
TRIAL = """[trial]
id = "t"
product = "p"
workspace_root = "@/ws"
output_dir = "@/out"
[task]
prompt_file = "task.md"
[env]
AWS_PROFILE = "sandbox"
[runner]
type = "wrapper"
prefix = PREFIX
[reporter]
harness = "claude-code"
auth = "mine"
[auth.mine]
type = "env"
[[cells]]
id = "cc"
harness = "claude-code"
auth = "mine"
[[verify]]
name = "v"
type = "shell"
run = "test 1 = 1"
"""


class PrefixFarSideTest(unittest.TestCase):
    def test_run_and_records_tell_the_truth(self):
        for prefix, isolated, config, says in (
                ('["ssh", "h", "cd {workspace} &&"]', None, "clean asked for, not known", [DROPPED]),
                ('["my-box"]', None, "clean asked for, not known", [CANNOT_TELL, DROPPED]), ('["nice"]', True, "clean", [])):
            with self.subTest(prefix=prefix), tempfile.TemporaryDirectory() as tmp:
                tmp = Path(tmp).resolve()
                (tmp / "bin").mkdir()
                for name, text in (("claude", '[ "$1" = --version ] || cat > /dev/null\necho \'{"type":"result","subtype":"success",'
                                              '"is_error":false,"result":"done"}\'\n'),
                                   ("ssh", 'shift\nexec sh -c "$*"\n'), ("my-box", 'exec "$@"\n')):
                    (tmp / "bin" / name).write_text("#!/bin/sh\n" + text)
                    (tmp / "bin" / name).chmod(0o755)
                (tmp / "task.md").write_text("Say hello.\n")
                trial = tmp / "trial.toml"
                trial.write_text(TRIAL.replace("@", str(tmp)).replace("PREFIX", prefix))

                def ajx(command):
                    return subprocess.run([sys.executable, "-I", str(AJX), command, str(trial)], capture_output=True, text=True, timeout=120,
                                          env={**os.environ, "PATH": f"{tmp / 'bin'}:{os.environ['PATH']}", "HOME": str(tmp)}).stdout
                for command in ("doctor", "run"):
                    out = ajx(command)
                    self.assertNotIn("sandbox", out)
                    for line in says:
                        self.assertIn(line, out)
                    if not says:
                        self.assertNotIn("runner.prefix", out)
                self.assertNotIn(CANNOT_TELL, ajx("run"))   # no worker starts any more
                attempt = tmp / "out/runs/cc-r1"
                state, run = (json.loads((attempt / name).read_text()) for name in ("state.json", "run.json"))
                self.assertIs(state["execute"]["config_isolated"], isolated)
                self.assertEqual(run["agent"]["settings"]["config"], config)
                self.assertEqual("isolated" in run["starting_conditions"]["prior_context"], bool(isolated))
                self.assertEqual("configuration clean." in (attempt / "report.html").read_text(), bool(isolated))


if __name__ == "__main__":
    unittest.main()
