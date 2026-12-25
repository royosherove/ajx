"""What a worker does with git or a Python environment in its workspace never reaches the repository or the
environment the starting files came from. The cases are shared with the Go suite (internal/runner)."""

import json
import os
import subprocess
import sys
import tempfile
import unittest
from pathlib import Path
from unittest import mock

HERE = Path(__file__).resolve().parent
sys.path.insert(0, str(HERE.parent / "lib"))

import _testenv  # noqa: F401, E402  (own HOME, TMPDIR and sign-in variables; no real agent program)
from ajx import envcheck, owncopy, plugins, runner, shared_links, spec as specmod  # noqa: E402
from ajx.base import Harness  # noqa: E402
from ajx.builtin.generic import DockerRunner, WrapperRunner  # noqa: E402

SHARED = json.loads((HERE / "fixtures" / "shared_links.json").read_text())["cases"]
CASES = json.loads((HERE / "fixtures" / "own_workspace.json").read_text())
GIT = {"GIT_CONFIG_GLOBAL": os.devnull, "GIT_CONFIG_NOSYSTEM": "1", **{f"GIT_{who}_{what}": value for who in ("AUTHOR", "COMMITTER")
       for what, value in (("NAME", "t"), ("EMAIL", "t@example.com"))}}


@plugins.register("harness", "own-workspace-idle")
class Idle(Harness):
    plugin_name = "own-workspace-idle"
    binary = "true"
    clean_supported = True


class OwnWorkspaceTests(unittest.TestCase):
    def setUp(self):
        tmp = tempfile.TemporaryDirectory()
        self.addCleanup(tmp.cleanup)
        self.root = Path(tmp.name).resolve()

    def fill(self, text):
        for name, value in (("@R@", str(self.root)), ("@PYTHON@", sys.executable), ("@PATH@", os.environ["PATH"])):
            text = text.replace(name, value)
        return text

    def sh(self, command):
        return subprocess.run(["sh", "-c", command], cwd=self.root, env={**os.environ, **GIT}, capture_output=True, text=True)

    def trial(self, case):
        folder = self.root / "trial"
        folder.mkdir()
        (folder / "task-prompt.md").write_text("x\n")
        (folder / "work.sh").write_text(f"set -e\n{self.fill(case['work'])}\n")
        (folder / "trial.toml").write_text(
            f'[trial]\nid = "t"\nproduct = "p"\nworkspace_root = "{self.root / case.get("workspace_root", "ws")}"\n'
            f'[task]\nprompt_file = "task-prompt.md"\nfixture_dir = "../{case["fixture"]}"\n'
            '[[setup]]\nrun = "sh \\"$AJX_TRIAL_DIR/work.sh\\""\n'
            f'{case.get("trial", "")}[[cells]]\nid = "f"\nharness = "own-workspace-idle"\n')
        return specmod.load(folder / "trial.toml")

    def test_the_worker_never_reaches_the_persons_own(self):
        for case in CASES["cases"]:
            with self.subTest(case["name"]):
                self.setUp()
                made = self.sh(self.fill(case["make"]))
                if made.returncode == 77:
                    continue
                self.assertEqual(made.returncode, 0, made.stderr)
                snapshot = self.fill(CASES["snapshot"]).replace("@PERSONS@", " ".join(case["persons"]))
                before = self.sh(snapshot).stdout
                spec = self.trial(case)
                with mock.patch.dict(os.environ, {**GIT, **{k: self.fill(v) for k, v in case.get("env", {}).items()}}):
                    runner.run_matrix(spec, stages=["prepare", "teardown", "release", "archive"], synthesize=False,
                                      log=lambda _: None)
                    with tempfile.TemporaryDirectory() as tmp:   # doctor's own copy
                        workspace = envcheck.scratch_workspace(spec, tmp)
                        self.assertFalse((workspace / ".git").is_file())
                setup = json.loads(next(self.root.glob("trial/ajx-reports/p/t/runs/*/setup.json")).read_text())
                self.assertEqual([s["exit_code"] for s in setup], [0], setup)
                self.assertEqual(self.sh(snapshot).stdout, before)
                self.doCleanups()

    def test_what_several_links_lead_to_is_one(self):
        for case in SHARED:
            with self.subTest(case["name"]):
                self.setUp()
                made = self.sh(self.fill(case["make"]))
                self.assertEqual(made.returncode, 0, made.stderr)
                snapshot = "find . \\( -name ws -o -name trial \\) -prune -o -type f -exec cksum {} + | sort; find . \\( -name ws -o -name trial \\) -prune -o -type l -exec ls -l {} +"
                before = self.sh(snapshot).stdout
                self.assertEqual(self.sh("mkdir trial && echo x > trial/task-prompt.md").returncode, 0)
                (self.root / "trial/trial.toml").write_text(
                    f'[trial]\nid = "t"\nproduct = "p"\nworkspace_root = "{self.root}/ws"\n[task]\nprompt_file = "task-prompt.md"\n'
                    f'fixture_dir = "../proj"\n[[setup]]\nrun = {json.dumps(case["setup"])}\n[[verify]]\nname = "c"\nrun = {json.dumps(case["check"])}\n'
                    f'[adapters.sh1]\nversion = ["true"]\nexecute = ["/bin/sh", "-c", {json.dumps(case["worker"])}]\n[[cells]]\nid = "a"\nharness = "sh1"\n')
                with mock.patch.dict(os.environ, GIT):
                    spec = specmod.load(self.root / "trial/trial.toml")
                    run = runner.Run(spec, spec["cells"][0], 1, lambda line: None)
                    run.go(["prepare", "execute", "verify", "teardown", "archive"])
                why = run.state["stages"]["prepare"].get("error") or ""
                self.assertTrue(case["error"] in why and bool(case["error"]) == bool(why), why)
                verify = json.loads((run.run_dir / "verify.json").read_text()) if (run.run_dir / "verify.json").exists() else {}
                self.assertEqual(verify.get("outcome", ""), case["outcome"], verify)
                if case["kept"]:
                    at = run.state["archived"]["workspace"]
                    self.assertEqual(at != f"{run.run_dir}/workspace", case["stays"], at)
                    kept = self.sh(f"cd '{at}' && {case['kept']}")
                    self.assertEqual(kept.returncode, 0, kept.stdout + kept.stderr)
                self.assertEqual(self.sh(snapshot).stdout, before)
                self.doCleanups()

    def test_commands_find_the_old_place_once_each_link_has_its_copy(self):
        """What a command wrote down while the attempt ran is found when checks are asked again after the archive."""
        self.assertEqual(self.sh("mkdir -p ws/a ws/b ws-shared/lib/in saved && echo 1 > ws-shared/lib/in/f && ln -s ../../ws-shared/lib ws/a/l && "
                                 "ln -s ../../ws-shared/lib/in ws/b/in && echo 2 > ws-shared/beside").returncode, 0)
        ws, shared = str(self.root / "ws"), self.root / "ws-shared"
        places = shared_links.shared_places(ws)
        self.assertEqual(places, [["a/l", "lib"], ["b/in", "lib/in"]])
        self.assertEqual(shared_links.own_places(ws, places), (None, str(shared / "beside")))
        self.assertEqual([p.name for p in shared.iterdir()], ["beside"])
        moved = str(self.root / "saved/ws")
        os.rename(ws, moved)
        shared_links.lead_back(ws, moved, places)
        self.assertEqual((shared / "lib/in/f").read_text(), "1\n")
        shared_links.drop_back(ws, moved)
        self.assertEqual([p.name for p in shared.iterdir()], ["beside"])
        self.assertEqual((self.root / "saved/ws/b/in/f").read_text(), "1\n")

    def test_a_runner_shows_what_lies_beside_the_workspace(self):
        """A container is given it too, and a runner that can hide it is known."""
        shared = self.root / "ws-shared"
        for there in (False, True):
            if there:
                shared.mkdir()
            argv = DockerRunner({"image": "i"}).wrap(["x"], {"workspace": str(self.root / "ws"), "spec": {"path": str(self.root / "t.toml")}}, {})
            self.assertEqual(f"{shared}:{shared}" in argv, there, argv)
        for prefix, word in ((["nice", "-n", "5"], ""), (["ssh", "h", "cd {workspace} &&"], ""), (["env", "ROOT={workspace}"], ""), (["env", "-C", "{workspace}"], ""), (["docker", "exec", "-v", "{workspace}:/w"], "{workspace}:/w"), (["/usr/bin/bwrap", "--dev", "/dev"], "/usr/bin/bwrap"),
                             (["box", "--bind={workspace}"], "--bind={workspace}"), (["devcontainer", "exec", "--workspace-folder", "{workspace}"], "devcontainer"),
                             (["/x/box.sh", "{workspace}"], "")):
            self.assertEqual(WrapperRunner({"prefix": prefix}).shows_only(), word)
        for prefix, word in ((["/x/box.sh", "{workspace}"], "/x/box.sh"), (["nice", "/x/box.sh", "{workspace}"], "/x/box.sh"), (["/x/box.sh"], ""),
                             (["env", "-C", "{workspace}"], ""), (["ssh", "h", "cd {workspace} &&"], "")):
            self.assertEqual(WrapperRunner({"prefix": prefix}).may_show_only(), word)

    def test_a_dependency_list_in_a_read_only_folder_is_settled(self):
        """A folder that nobody may write in, as a package manager leaves it, does not stop the copy."""
        for tree in ("proj", "ws"):
            (self.root / tree / "ro").mkdir(parents=True)
            (self.root / tree / "ro/m.d").write_text(f"m.o: {self.root}/proj/a.h\n")
            (self.root / tree / "ro/m.d").chmod(0o444)
        ro = self.root / "ws/ro"
        ro.chmod(0o555)
        self.addCleanup(ro.chmod, 0o755)
        owncopy.own_copy({"path": str(self.root / "trial.toml"), "task": {"fixture_dir": str(self.root / "proj")}, "setup": [],
                          "trial": {"output_dir": str(self.root / "out"), "workspace_root": str(self.root / "all")}}, self.root / "ws")
        self.assertEqual((ro / "m.d").read_text(), f"m.o: {self.root}/ws/a.h\n")
        self.assertEqual((ro / "m.d").stat().st_mode & 0o777, 0o444)

    def test_a_temporary_folder_is_made_in_a_workspace_that_is_there(self):
        """One that is not there is not made: that is the work of prepare, which also closes it to other users."""
        (self.root / "proj/tmp").mkdir(parents=True)
        ws = self.root / "ws"
        for there in (False, True):
            if there:
                ws.mkdir()
            env = {}
            with mock.patch.dict(os.environ, {"TMPDIR": str(self.root / "proj/tmp")}):
                owncopy.own_env({"path": str(self.root / "trial.toml"), "task": {"fixture_dir": str(self.root / "proj")},
                                 "trial": {"output_dir": str(self.root / "out"), "workspace_root": str(self.root / "all")}}, ws, env, True)
            self.assertEqual((env["TMPDIR"], (ws / "tmp").is_dir(), ws.is_dir()), (str(ws / "tmp"), there, there))

    def test_doctors_commands_use_the_copy(self):
        case = next(c for c in CASES["cases"] if c["name"] == "active Python environment")
        self.assertEqual(self.sh(self.fill(case["make"])).returncode, 0)
        self.trial(case)
        path = self.root / "trial" / "trial.toml"
        path.write_text(path.read_text().replace("own-workspace-idle", "idle").replace("[[setup]]", "[[preflight]]")
                        + '[reporter]\nharness = "idle"\n')
        (path.parent / "plugins").mkdir()
        (path.parent / "plugins" / "idle.py").write_text(
            "from ajx.base import Harness\nfrom ajx.plugins import register\n\n\n@register('harness', 'idle')\n"
            "class Idle(Harness):\n    plugin_name = 'idle'\n    binary = 'true'\n    clean_supported = can_report = True\n")
        env = {**os.environ, **{k: self.fill(v) for k, v in case["env"].items()}}
        done = subprocess.run([sys.executable, "-I", str(HERE.parent / "bin" / "ajx"), "doctor", str(path)], env=env,
                              capture_output=True, text=True)
        self.assertRegex(done.stdout, r"preflight .*: ok", done.stdout + done.stderr)
        self.assertEqual(list((self.root / "proj/.venv").glob("changed-by-*")), [])

    @unittest.skipIf(os.geteuid() == 0, "root reads everything")
    def test_a_repository_that_cannot_be_copied_stops_the_run_before_the_worker(self):
        case = next(c for c in CASES["cases"] if c["name"] == "worktree")
        self.assertEqual(self.sh(self.fill(case["make"])).returncode, 0)
        spec = self.trial(case)
        packed = self.root / "repo/.git/objects"
        packed.chmod(0)
        self.addCleanup(packed.chmod, 0o755)
        with self.assertRaisesRegex(RuntimeError, "the worker's git commands would change yours"):
            with tempfile.TemporaryDirectory() as tmp:
                envcheck.scratch_workspace(spec, tmp)
        runner.run_matrix(spec, synthesize=False, log=lambda _: None)
        state = json.loads(next(self.root.glob("trial/ajx-reports/p/t/runs/*/state.json")).read_text())
        self.assertEqual(state["stages"]["prepare"]["status"], "error")
        self.assertNotIn("execute", state["stages"])


if __name__ == "__main__":
    unittest.main()
