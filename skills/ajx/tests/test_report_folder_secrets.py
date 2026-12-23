"""What ajx keeps of the agent's home and config folder, and what git takes of the folders ajx makes.

The whole way, in both CLIs, is in internal/parity/report_folder_secrets_test.go. Every secret here is made up."""

import os
import shutil
import subprocess
import sys
import tempfile
import unittest
from pathlib import Path
from unittest import mock

sys.path.insert(0, str(Path(__file__).resolve().parent))
import _guard  # noqa: E402,F401

from ajx import console, runner, spec as specmod, util  # noqa: E402

TRIAL = '''[trial]
id = "t"
product = "p"
workspace_root = "{root}/ws"
[task]
prompt_file = "task-prompt.md"
[reporter]
harness = "claude-code"
[[cells]]
id = "c"
harness = "claude-code"
config = "clean"
'''


class ReportFolderSecretsTest(unittest.TestCase):
    def setUp(self):
        holder = tempfile.TemporaryDirectory()
        self.addCleanup(holder.cleanup)
        self.root = Path(os.path.realpath(holder.name))

    def attempt(self):
        """An attempt whose worker has ended, with a config folder as Claude Code leaves it. No agent starts."""
        (self.root / "task-prompt.md").write_text("x\n")
        (self.root / "trial.toml").write_text(TRIAL.format(root=self.root))
        spec = specmod.load(self.root / "trial.toml")
        self.said = []
        run = runner.Run(spec, spec["cells"][0], 1, self.said.append)
        (self.root / "ws").mkdir()
        paths = {key: str(self.root / "ws" / key) for key in ("workspace", "config_dir", "cache_dir")}
        for path in paths.values():
            Path(path).mkdir()
        self.config = Path(paths["config_dir"])
        for name in ("projects/-w/sid-1.jsonl", "projects/-w/sid-other.jsonl", "projects/-w/sid-1/subagents/a.jsonl", "history.jsonl",
                     "shell-snapshots/s.sh", "gh/hosts.yml", "locked/file"):
            (self.config / name).parent.mkdir(parents=True, exist_ok=True)
            (self.config / name).write_text("{}\n")
        (self.config / "locked").chmod(0o500)
        run.state.update(paths=paths, owned_paths=list(paths.values()), execute={"session_id": "sid-1", "config_isolated": True})
        for stage in ("prepare", "execute", "verify", "teardown"):
            run.state["stages"][stage] = {"status": "done"}
        run.save()
        return run

    @staticmethod
    def files(folder):
        return sorted(str(p.relative_to(folder)) for p in Path(folder).rglob("*") if not p.is_dir() or p.is_symlink())

    def test_only_the_transcript_is_kept_also_before_the_report_was_made(self):
        run = self.attempt()   # normalize has not run, as after a stop: a rerun reads the transcript from the archive
        (self.root / "outside").mkdir()
        (self.root / "outside" / "precious").write_text("mine")
        (self.config / "link").symlink_to(self.root / "outside")
        run.go(["archive"])
        self.assertEqual(run.status("archive"), "done", run.state)
        self.assertEqual(self.files(run.run_dir / "harness-config"), ["projects/-w/sid-1.jsonl"])
        self.assertFalse(self.config.exists())
        self.assertTrue((self.root / "outside" / "precious").exists())
        run.go(["normalize"])
        telemetry = util.read_json(run.run_dir / "telemetry.execute.json")
        self.assertEqual(telemetry["transcript_path"], str(run.run_dir / "harness-config/projects/-w/sid-1.jsonl"))

    def test_a_transcript_a_plugin_names_is_kept(self):
        run = self.attempt()
        run.state["execute"]["session_id"] = None
        util.write_json(run.run_dir / "telemetry.execute.json", {"events": [], "transcript_path": str(self.config / "history.jsonl")})
        run.go(["archive"])
        self.assertEqual(self.files(run.run_dir / "harness-config"), ["history.jsonl"])

    def test_the_persons_own_sign_in_is_not_removed_when_an_agent_moved_it_here(self):
        for whole in (False, True):
            with self.subTest(whole_folder=whole), mock.patch.dict(util._ORIGINAL_FILES, clear=True), \
                    mock.patch.dict(util._ORIGINAL_FOLDERS, clear=True), \
                    mock.patch.dict(util._MARKS, clear=True), mock.patch.dict(util._FOLDER_PLACES, clear=True):
                shutil.rmtree(self.root / "ws", ignore_errors=True)
                shutil.rmtree(self.root / "ajx-reports", ignore_errors=True)
                run = self.attempt()
                own = self.root / "own"
                own.mkdir()
                (own / "auth.json").write_text('{"made-up": "a sign-in"}')
                util.note_original(own / "auth.json")
                run._prepared, run.state["sign_in_files"], run.state["sign_in_folders"] = True, [str(own / "auth.json")], util.folder_marks()
                if whole:
                    own.rename(self.config / "moved")
                else:
                    (own / "auth.json").rename(self.config / "sign-in")
                    own.rmdir()
                run.go(["archive"])
                [kept] = (self.root / "ws").glob("kept-sign-in-*")   # moved_sign_in
                self.assertEqual(self.files(kept), ["codex/auth.json" if whole else "auth.json"])
                self.assertEqual(self.files(run.run_dir / "harness-config"), ["projects/-w/sid-1.jsonl"])

    def git(self, *args):
        return subprocess.run(["git", "-c", "user.name=n", "-c", "user.email=n@example.com", *args], cwd=self.root, check=True,
                              text=True, capture_output=True,
                              env={**os.environ, "GIT_CONFIG_GLOBAL": "/dev/null", "GIT_CONFIG_NOSYSTEM": "1"}).stdout

    @unittest.skipUnless(shutil.which("git"), "no git")
    def test_a_persons_choice_about_git_stays(self):
        self.git("init", "-q", ".")
        out = self.root / "ajx-reports" / "p" / "t"
        self.assertIn("git leaves", util.own_folder(out, siblings=True))
        self.assertEqual(self.git("status", "--porcelain"), "")
        ignore = out / ".gitignore"
        ignore.write_text(ignore.read_text().removesuffix("*\n"))   # as the file itself says
        (out / "runs").mkdir()
        util.own_folder(out, ours=True, siblings=True)
        util.own_folder(out / "runs" / "c-r1", ours=True, top=out, siblings=True)
        (out / "runs" / "c-r1" / "run.json").write_text("{}")
        self.assertIn("run.json", self.git("status", "--porcelain", "-uall"))
        own = self.root / "own"
        own.mkdir()
        (own / ".gitignore").write_text("*.log\n")
        util.own_folder(own, ours=True)
        self.assertEqual((own / ".gitignore").read_text(), "*.log\n")

    @unittest.skipUnless(shutil.which("git"), "no git")
    def test_the_consoles_folder_is_left_out_of_git(self):
        self.git("init", "-q", ".")
        (self.root / ".ajx-console").mkdir()   # an older ajx made it
        (self.root / ".ajx-console" / "server.json").write_text("{}")
        console.state_dir(self.root / "trial.toml")
        self.assertEqual(self.git("status", "--porcelain"), "")

    def test_a_full_disk_leaves_no_empty_gitignore(self):
        with mock.patch.object(util, "_IGNORE_ALL", "\u20ac"), self.assertRaises(ValueError):   # any failed write
            util.own_folder(self.root / "out")
        self.assertFalse((self.root / "out" / ".gitignore").exists())


if __name__ == "__main__":
    unittest.main()
