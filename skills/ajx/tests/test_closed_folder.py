"""The folder above a workspace keeps other users of the machine out. The Go suite reads the same cases
(internal/spec, internal/util); the whole way of an attempt is in internal/parity."""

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

import _testenv  # noqa: F401, E402  (own HOME, TMPDIR and sign-in variables; no real agent program)
from ajx import closed_folder, runner  # noqa: E402

CASES = json.loads((HERE / "fixtures" / "other-user.json").read_text())["cases"]


class ClosedFolderTests(unittest.TestCase):
    def test_who_works_as_another_user(self):
        for case in CASES:
            with self.subTest(case=case):
                text = case.get("prefix", "") + case.get("command", "")
                self.assertEqual(closed_folder.switches_user(text, "me", "prefix" in case), case["program"])

    def test_the_mode_follows_the_folder_around(self):
        with tempfile.TemporaryDirectory(dir="/var/tmp") as tmp:
            os.chown(tmp, -1, os.getegid())   # on a Mac it has the group of the folder above, and then nothing in it can be setgid
            os.chmod(tmp, 0o755)
            root = Path(tmp) / "root"
            root.mkdir()
            for mode, other, want in ((0o755, False, 0o700), (0o1777, False, 0o700), (0o755, True, 0o711), (0o700, False, 0o700), (0o700, True, 0o711),
                                      (0o2775, False, 0o750), (0o2777, False, 0o700)):
                with self.subTest(root=oct(mode), other=other):
                    root.chmod(mode)
                    self.assertEqual(closed_folder.mode_in(root, other), (want, -1))
                    for _ in range(2):   # also one that is there already
                        closed_folder.make(root / "new", want)
                        self.assertEqual((root / "new").stat().st_mode & 0o777, want)
                    (root / "new").rmdir()
            (root / "link").symlink_to(tmp)
            with self.assertRaises(OSError):
                closed_folder.make(root / "link", 0o700)

    def test_who_can_get_to_a_folder(self):
        with tempfile.TemporaryDirectory(dir="/var/tmp") as tmp:
            os.chown(tmp, -1, os.getegid())   # on a Mac it has the group of the folder above
            for mode, want in ((0o755, (True, True)), (0o750, (False, os.getegid() != os.geteuid())), (0o700, (False, False)), (0o2750, (False, False))):
                os.chmod(tmp, mode)
                self.assertEqual(closed_folder.admits(tmp), want, oct(mode))

    def test_files_beside_a_deeper_workspace_are_said(self):
        with tempfile.TemporaryDirectory(dir="/var/tmp") as tmp:
            os.chmod(tmp, 0o755)
            spec = {"trial": {"workspace_root": tmp, "output_dir": tmp + "/out/x"}}
            (Path(tmp) / "out").mkdir()
            (Path(tmp) / "0123456789").mkdir()
            self.assertEqual(closed_folder.deeper(spec), "")
            (Path(tmp) / "lib").mkdir()
            self.assertIn("a path such as ../lib does not lead", closed_folder.deeper(spec))
            for mode, said in ((0o1777, ""), (0o700, "such as lib), so the workspaces lie directly in it")):
                os.chmod(tmp, mode)
                self.assertIn(said, closed_folder.deeper(spec))
                self.assertEqual(bool(said), bool(closed_folder.deeper(spec)))

    def test_an_open_workspace_is_said(self):
        with tempfile.TemporaryDirectory(dir="/var/tmp") as tmp:   # every user can get there; TMPDIR on a Mac is closed
            os.chmod(tmp, 0o755)
            spec = {"trial": {"workspace_root": tmp}, "setup": [{"run": "sudo -u postgres psql -f a.sql"}]}
            self.assertIn("sudo in [[setup]] works as another user", closed_folder.warning(spec, {}, None))
            self.assertEqual(closed_folder.warning(spec, {}, {"backend": "local"}), "")
            os.chmod(tmp, 0o750)
            self.assertEqual(closed_folder.warning(spec, {}, None), "")

    def test_a_group_that_reads_the_reports_only_is_told(self):
        with tempfile.TemporaryDirectory(dir="/var/tmp") as tmp:
            spec = {"trial": {"workspace_root": tmp, "output_dir": tmp}}
            for group, said in ((4321, True), (os.geteuid(), False), (-1, False)):
                with mock.patch.object(closed_folder, "chosen_group", lambda folder: group):
                    self.assertEqual("is open to the group with the number 4321" in closed_folder.warning(spec, {}, None), said)
                    self.assertEqual(closed_folder.warning(spec, {}, {"backend": "local"}), "")
                    os.chmod(tmp, 0o755)
                    both = closed_folder.warning({**spec, "setup": [{"run": "sudo -u postgres true"}]}, {}, None)
                    self.assertEqual(("works as another user" in both, ". Also: the output folder" in both), (True, said))

    def test_a_full_disk_does_not_keep_the_saved_workspace_open(self):
        def full():
            raise OSError(28, "No space left on device")
        with tempfile.TemporaryDirectory() as tmp:
            saved = os.path.join(tmp, "workspace")
            os.mkdir(saved)
            os.chmod(saved, 0o755)
            run = SimpleNamespace(state={}, run_dir=Path(tmp), save=full)
            runner.Run._close_workspace(run, saved)
            self.assertEqual((os.stat(saved).st_mode & 0o777, run.state), (0o700, {"workspace_mode": 0o755}))


if __name__ == "__main__":
    unittest.main()
