"""The archive stage moves the worker's folders into the run folder. A move that cannot finish
(the original cannot be removed) must never cost a file, however often the command is run again."""

import os
import shutil
import sys
import tempfile
import unittest
from pathlib import Path

HERE = Path(__file__).resolve().parent
sys.path.insert(0, str(HERE.parent / "lib"))

import _guard  # noqa: F401, E402  (no test starts a real agent program)
import _testenv  # noqa: F401, E402  (own HOME, TMPDIR and sign-in variables)
from ajx import runner, spec as specmod  # noqa: E402
from ajx.util import read_json  # noqa: E402

STAGES = ["prepare", "execute", "verify", "teardown", "archive"]
WORKER_FILES = "echo top > top.txt; mkdir -p sub/deep; echo x > sub/deep/a.txt; ln -s a.txt sub/deep/link"
WORKER_NAMES = ["sub", "sub/deep", "sub/deep/a.txt", "sub/deep/link", "top.txt"]


def _names(folder):
    return sorted(str(p.relative_to(folder)) for p in Path(folder).rglob("*"))


def _unlock(*roots):
    for root in roots:
        for folder, _dirs, _files in os.walk(root):
            os.chmod(folder, 0o755)


class ArchiveSafetyTest(unittest.TestCase):
    def setUp(self):
        self.tmp = Path(tempfile.mkdtemp()).resolve()
        self.addCleanup(shutil.rmtree, self.tmp, ignore_errors=True)
        self.addCleanup(_unlock, self.tmp)
        self.run_dir = self.tmp / "ajx-reports" / "p" / "t" / "runs" / "s-r1"

    def trial(self, script, root=None):
        (self.tmp / "task-prompt.md").write_text("x\n")
        (self.tmp / "trial.toml").write_text(
            f'[trial]\nid = "t"\nproduct = "p"\nworkspace_root = "{root or self.tmp / "ws"}"\ntimeout_seconds = 30\n'
            f'[task]\nprompt_file = "task-prompt.md"\n'
            f'[adapters.shtool]\nexecute = ["sh", "-c", "{script}"]\n'
            f'[[cells]]\nid = "s"\nharness = "shtool"\n')
        return self.tmp / "trial.toml"

    def go(self, path, stages):
        logs = []
        runner.run_matrix(specmod.load(path), stages=stages, log=logs.append, synthesize=False)
        return read_json(self.run_dir / "state.json"), logs

    def other_filesystem(self):
        shm = Path("/dev/shm")
        if not shm.is_dir() or shm.stat().st_dev == self.tmp.stat().st_dev:
            self.skipTest("no second filesystem to copy across")
        try:
            other = Path(tempfile.mkdtemp(prefix="ajx-test-", dir=shm)).resolve()
        except OSError as exc:
            self.skipTest(f"no second filesystem to copy across: {exc}")
        self.addCleanup(shutil.rmtree, other, ignore_errors=True)
        return other

    def check_archived_copy(self, step):
        workspace = self.run_dir / "workspace"
        self.assertEqual(_names(workspace), WORKER_NAMES, step)
        self.assertEqual(os.readlink(workspace / "sub" / "deep" / "link"), "a.txt", step)
        self.assertEqual((workspace / "sub" / "deep" / "a.txt").read_text(), "x\n", step)

    @unittest.skipIf(os.geteuid() == 0, "root removes anything")
    def test_rerun_keeps_the_complete_copy_when_the_original_cannot_be_removed(self):
        # The worker took away the write bit; a container worker's root-owned folders behave the same.
        path = self.trial(WORKER_FILES + "; chmod 555 .")
        for step, stages in (("first run", STAGES), ("rerun 1", ["archive"]), ("rerun 2", ["archive"])):
            state, _ = self.go(path, stages)
            self.check_archived_copy(step)
            original = state["paths"]["workspace"]
            self.assertEqual(state["archived"]["workspace"], str(self.run_dir / "workspace"), step)
            archive = state["stages"]["archive"]
            if not os.path.exists(original):
                # Where a read-only folder can still be renamed there is nothing left behind.
                self.assertEqual(archive["status"], "done", step)
                continue
            self.assertEqual(archive["status"], "error", step)
            self.assertIn(original, archive["error"], step)
            self.assertIn("Nothing is lost", archive["error"], step)
            self.assertFalse((self.run_dir / "workspace.partial").exists(), step)

    @unittest.skipIf(os.geteuid() == 0, "root removes anything")
    def test_goes_on_to_the_other_folders_when_one_original_cannot_be_removed(self):
        state, _ = self.go(self.trial(WORKER_FILES + "; chmod 555 ."), STAGES)
        self.assertEqual(state["archived"]["config_dir"], str(self.run_dir / "harness-config"))
        self.assertFalse(os.path.exists(state["paths"]["config_dir"]))

    def test_across_filesystems_moves_everything_and_keeps_links(self):
        root = self.other_filesystem()
        state, _ = self.go(self.trial(WORKER_FILES, root), STAGES)
        self.check_archived_copy("run")
        self.assertEqual(state["stages"]["archive"]["status"], "done")
        self.assertEqual(list(root.iterdir()), [])

    def test_across_filesystems_refuses_a_named_pipe_and_leaves_the_original(self):
        root = self.other_filesystem()
        state, _ = self.go(self.trial(WORKER_FILES + "; mkfifo pipe", root), STAGES)
        original = state["paths"]["workspace"]
        archive = state["stages"]["archive"]
        self.assertEqual(archive["status"], "error")
        self.assertIn("pipe", archive["error"])
        self.assertIn(original, archive["error"])
        self.assertEqual(len(_names(original)), len(WORKER_NAMES) + 1)
        self.assertFalse((self.run_dir / "workspace").exists())
        self.assertFalse((self.run_dir / "workspace.partial").exists())

    def test_sets_aside_an_earlier_copy_that_holds_more(self):
        # An older ajx failed after copying: the state does not know the copy.
        path = self.trial("echo top > top.txt")
        self.go(path, STAGES[:-1])
        earlier = self.run_dir / "workspace"
        earlier.mkdir()
        for name in ("top.txt", "only-in-the-copy.txt"):
            (earlier / name).write_text("earlier\n")
        _, logs = self.go(path, ["archive"])
        aside = self.run_dir / "workspace.previous-1"
        self.assertEqual((aside / "only-in-the-copy.txt").read_text(), "earlier\n")
        self.assertEqual((self.run_dir / "workspace" / "top.txt").read_text(), "top\n")
        self.assertTrue(any(str(aside) in line for line in logs), logs)

    def test_replaces_an_earlier_copy_that_holds_nothing_more(self):
        path = self.trial("echo top > top.txt; echo more > more.txt")
        self.go(path, STAGES[:-1])
        earlier = self.run_dir / "workspace"
        earlier.mkdir()
        (earlier / "top.txt").write_text("stale\n")
        self.go(path, ["archive"])
        self.assertEqual((self.run_dir / "workspace" / "top.txt").read_text(), "top\n")
        self.assertFalse((self.run_dir / "workspace.previous-1").exists())


if __name__ == "__main__":
    unittest.main()
