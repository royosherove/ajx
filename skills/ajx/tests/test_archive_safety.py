"""The archive stage moves the worker's folders into the run folder. A move that cannot finish
(the original cannot be removed) must never cost a file, however often the command is run again."""

import os
import shutil
import stat
import sys
import tempfile
import unittest
from pathlib import Path
from unittest import mock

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
        archive = (read_json(self.run_dir / "state.json").get("stages") or {}).get("archive")
        self.assertEqual(_names(workspace), WORKER_NAMES, f"{step} (archive: {archive})")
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
    def test_finishes_once_the_original_can_be_removed(self):
        path = self.trial(WORKER_FILES + "; chmod 555 .")
        state, _ = self.go(path, STAGES)
        original = Path(state["paths"]["workspace"])
        if original.exists():
            original.chmod(0o755)
            extra = original / "made-later.txt"  # a file the copy does not hold keeps the original in place
            extra.write_text("later\n")
            state, _ = self.go(path, ["archive"])
            self.assertTrue(extra.exists())
            message = state["stages"]["archive"]["error"]
            self.assertIn("differs from its copy in the run folder", message)
            self.assertNotIn("Nothing is lost", message)
            extra.unlink()
            # A file changed after the copy (same name, other content) keeps the original too.
            (original / "top.txt").write_text("top\nnewer\n")
            state, _ = self.go(path, ["archive"])
            self.assertEqual((original / "top.txt").read_text(), "top\nnewer\n")
            self.assertIn("differs from its copy", state["stages"]["archive"]["error"])
            (original / "top.txt").write_text("top\n")
            copied = (self.run_dir / "workspace" / "top.txt").stat()
            os.utime(original / "top.txt", ns=(copied.st_mtime_ns, copied.st_mtime_ns))
        state, _ = self.go(path, ["archive"])
        self.assertEqual(state["stages"]["archive"]["status"], "done")
        self.assertFalse(original.exists())
        self.check_archived_copy("after the fix by hand")

    @unittest.skipIf(os.geteuid() == 0, "root removes anything")
    def test_copy_of_a_read_only_workspace_lands_where_such_a_rename_is_refused(self):
        # macOS refuses to rename a folder its owner may not write, also inside one parent.
        real = os.rename

        def rename_as_macos(src, dst, **kwargs):
            if os.path.isdir(src) and not os.path.islink(src) and not os.lstat(src).st_mode & stat.S_IWUSR:
                raise PermissionError(13, "Permission denied", str(src), None, str(dst))
            return real(src, dst, **kwargs)

        with mock.patch("os.rename", rename_as_macos):
            state, _ = self.go(self.trial(WORKER_FILES + "; chmod 555 ."), STAGES)
        archive = state["stages"]["archive"]
        self.assertEqual((state.get("archived") or {}).get("workspace"), str(self.run_dir / "workspace"), archive)
        self.check_archived_copy("run")
        self.assertEqual(stat.S_IMODE(os.lstat(self.run_dir / "workspace").st_mode), 0o500)  # the original's mode, closed to others
        self.assertIn("Nothing is lost", archive["error"])
        self.assertFalse((self.run_dir / "workspace.partial").exists())

    @unittest.skipIf(os.geteuid() == 0, "root removes anything")
    def test_goes_on_to_the_other_folders_when_one_original_cannot_be_removed(self):
        state, _ = self.go(self.trial(WORKER_FILES + "; chmod 555 ."), STAGES)
        self.assertFalse(os.path.exists(state["paths"]["config_dir"]))

    def test_across_filesystems_moves_everything_and_keeps_links(self):
        root = self.other_filesystem()
        state, _ = self.go(self.trial(WORKER_FILES, root), STAGES)
        self.check_archived_copy("run")
        self.assertEqual(state["stages"]["archive"]["status"], "done")
        self.assertEqual(list(root.iterdir()), [])

    def test_across_filesystems_leaves_a_named_pipe_out(self):
        root = self.other_filesystem()
        state, _ = self.go(self.trial(WORKER_FILES + "; mkfifo pipe; mkdir closed; echo in > closed/in; chmod 000 closed/in closed", root), STAGES)
        self.assertEqual(state["stages"]["archive"]["status"], "done")
        self.assertEqual(len(_names(self.run_dir / "workspace")), len(WORKER_NAMES) + 2)
        self.assertEqual((self.run_dir / "workspace" / "closed" / "in").read_text(), "in\n")
        self.assertEqual(list(Path(root).iterdir()), [])

    def test_sets_aside_an_earlier_copy_that_holds_more(self):
        # An older ajx failed after copying: the state does not know the copy.
        path = self.trial("echo top > top.txt")
        self.go(path, STAGES[:-1])
        earlier = self.run_dir / "workspace"
        earlier.mkdir()
        for name in ("top.txt", "only-in-the-copy.txt"):
            (earlier / name).write_text("earlier\n")
        earlier.chmod(0o555)  # read-only, as the copy of a read-only workspace is
        real = os.rename

        def rename_as_macos(src, dst, **kwargs):
            if os.path.isdir(src) and not os.path.islink(src) and not os.lstat(src).st_mode & stat.S_IWUSR:
                raise PermissionError(13, "Permission denied", str(src), None, str(dst))
            return real(src, dst, **kwargs)

        with mock.patch("os.rename", rename_as_macos):
            _, logs = self.go(path, ["archive"])
        aside = self.run_dir / "workspace.previous-1"
        self.assertEqual(stat.S_IMODE(os.lstat(aside).st_mode), 0o555)
        self.assertEqual((aside / "only-in-the-copy.txt").read_text(), "earlier\n")
        self.assertEqual((self.run_dir / "workspace" / "top.txt").read_text(), "top\n")
        self.assertTrue(any(str(aside) in line for line in logs), logs)
        self.assertEqual(read_json(self.run_dir / "state.json")["archive_kept"], [str(aside)])

    @unittest.skipIf(os.geteuid() == 0, "root removes anything")
    def test_rerun_does_not_trust_a_link_where_the_copy_was(self):
        # A recorded copy swapped for a link (here: to the original itself) is no copy.
        path = self.trial(WORKER_FILES + "; chmod 555 .")
        state, _ = self.go(path, STAGES)
        original = Path(state["paths"]["workspace"])
        if not original.exists():
            self.skipTest("a read-only folder can be renamed here; nothing is left behind")
        original.chmod(0o755)
        saved = self.run_dir / "workspace"
        saved.chmod(0o755)
        for path_ in list(saved.iterdir()):   # into the same folder: another one there would be the person's
            old = original / path_.name
            shutil.rmtree(old) if old.is_dir() else old.unlink(missing_ok=True)
            os.rename(path_, old)
        saved.rmdir()
        os.symlink(original, self.run_dir / "workspace")
        self.go(path, ["archive"])
        self.assertFalse((self.run_dir / "workspace").is_symlink())
        self.check_archived_copy("after the link")

    def test_an_earlier_copy_with_the_same_names_goes_only_when_its_contents_are_the_same(self):
        # The report folder was removed during a run: two workers' results can meet under one name.
        for stale, kept in (("top\n", False), ("TOP\n", True)):
            with self.subTest(stale=stale):
                shutil.rmtree(self.tmp / "ajx-reports", ignore_errors=True)
                path = self.trial("echo top > top.txt; echo more > more.txt")
                self.go(path, ["prepare", "execute", "verify", "teardown"])
                (self.run_dir / "workspace").mkdir()
                (self.run_dir / "workspace" / "top.txt").write_text(stale)
                self.go(path, ["archive"])
                self.assertEqual((self.run_dir / "workspace" / "top.txt").read_text(), "top\n")
                aside = self.run_dir / "workspace.previous-1" / "top.txt"
                self.assertEqual(aside.exists(), kept)
                if kept:
                    self.assertEqual(aside.read_text(), stale)

    def test_tree_covers_wants_the_same_kind_of_thing(self):
        a, b = self.tmp / "a", self.tmp / "b"
        for folder in (a, b):
            (folder / "sub").mkdir(parents=True)
            (folder / "f").write_text("x")
            os.utime(folder / "f", (1700000000, 1700000000))  # the same second on both sides
        self.assertTrue(runner._tree_covers(str(a), str(b), same=True) and runner._tree_covers(str(b), str(a), same=True))
        (a / "f").unlink()
        (a / "f").symlink_to(b / "f")
        self.assertFalse(runner._tree_covers(str(a), str(b)))  # a link is not the file it points at
        (a / "f").unlink()
        (a / "f").write_text("x")
        (a / "sub").rmdir()
        (a / "sub").symlink_to(b / "sub")
        self.assertFalse(runner._tree_covers(str(a), str(b)))  # nor the folder

    def test_a_workspace_the_worker_swapped_for_a_link_is_archived_without_an_error(self):
        root = self.other_filesystem()
        script = WORKER_FILES + "; d=$(pwd); cd ..; mv $d $d.real; ln -s $d.real $d"
        state, _ = self.go(self.trial(script, root), STAGES)
        self.assertEqual(state["stages"]["archive"]["status"], "done")
        self.assertFalse(os.path.lexists(state["paths"]["workspace"]))
        self.assertTrue((self.run_dir / "workspace").is_symlink())


if __name__ == "__main__":
    unittest.main()
