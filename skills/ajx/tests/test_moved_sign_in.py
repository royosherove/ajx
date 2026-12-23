"""Whatever an agent does with the person's own Codex sign-in, ajx takes neither it nor a copy into the reports and
never deletes the only one; the person is told where it is. The sign-ins and the agent here are made up.
The whole runs of both CLIs are in internal/parity/moved_sign_in_test.go."""

import hashlib
import json
import os
import sys
import tempfile
import unittest
from pathlib import Path
from unittest import mock

sys.path.insert(0, str(Path(__file__).resolve().parent))
import _guard  # noqa: E402,F401

from ajx import moved_sign_in, util  # noqa: E402

OWN = json.dumps({"OPENAI_API_KEY": None, "tokens": {"access_token": "MADE-UP", "refresh_token": "MADE-UP"}, "last_refresh": "2026-01-01T00:00:00Z"})


class MovedSignInTest(unittest.TestCase):
    def setUp(self):
        holder = tempfile.TemporaryDirectory()
        self.addCleanup(holder.cleanup)
        self.root = Path(os.path.realpath(holder.name))
        for name in ("own", "ws/work/deep", "ws/config", "out", "fixture"):
            (self.root / name).mkdir(parents=True)
        self.file, self.work = self.root / "own" / "auth.json", self.root / "ws" / "work"
        self.file.write_text(OWN)
        (self.root / "own" / "config.toml").write_text("x = 1\n")
        self.spec = {"trial": {"workspace_root": str(self.root / "ws"), "output_dir": str(self.root / "out")}}
        for name, value in (("_KEPT", set()),):
            patch = mock.patch.object(moved_sign_in, name, value)
            patch.start()
            self.addCleanup(patch.stop)
        for name, value in (("_MARKS", {}), ("_ORIGINAL_FILES", {}), ("_ORIGINAL_FOLDERS", {}), ("_SIGN_IN_NOTES", [])):
            patch = mock.patch.object(util, name, value)
            patch.start()
            self.addCleanup(patch.stop)
        util.note_original(str(self.file))
        self.said = []

    def settle(self, everything=True):
        trees = [moved_sign_in.Tree(str(self.root / "ws" / "config"), config=True),
                 moved_sign_in.Tree(str(self.work), fixture=str(self.root / "fixture"))]
        moved_sign_in.settle(self.spec, [str(self.file)], trees, everything, self.said.append)

    def kept(self):
        return sorted(str(p.relative_to(p.parents[len(p.relative_to(self.root / "ws").parts) - 2]))
                      for p in (self.root / "ws").glob("kept-sign-in-*/**/*") if p.is_file())

    def left(self):
        return sorted(p.name for p in self.work.rglob("*") if p.is_file())

    def forget(self):
        """As a new ajx after a kill: nothing is known of the file."""
        util._MARKS.clear(), util._ORIGINAL_FILES.clear(), util._ORIGINAL_FOLDERS.clear()

    def test_the_only_one_is_put_aside(self):
        def copied(to):   # a move to another disk
            to.write_text(self.file.read_text())
            self.file.unlink()

        def link_back(to):
            self.file.rename(to)
            self.file.symlink_to(to)

        def closed(to):
            self.file.rename(to)
            to.chmod(0)
            to.parent.chmod(0)

        def junk(to):
            self.file.rename(to)
            self.file.write_text("{}")

        for name, move in {"moved": self.file.rename, "copied": copied, "link": link_back, "closed": closed, "junk": junk}.items():
            for killed in (False, True) if name != "junk" else (False,):
                with self.subTest(name, killed=killed):
                    self.setUp()
                    if name == "moved":
                        self.file.rename(self.work / "deep" / "notes.txt")
                    else:
                        move(self.work / "deep" / "notes.txt")
                    if killed:
                        self.forget()
                    self.settle(everything=False)
                    self.assertEqual((self.kept(), self.left()), (["auth.json"], []))
                    (self.work / "deep").chmod(0o700)
                    [note] = util.sign_in_notes()
                    self.assertIn(f"' '{self.file}'", note)
                    self.assertNotIn("MADE-UP", note)
                    self.assertNotIn(hashlib.sha256(OWN.encode()).hexdigest(), note)

    def test_a_whole_folder_is_put_aside_whole(self):
        for killed in (False, True):
            with self.subTest(killed=killed):
                self.setUp()
                (self.root / "own").rename(self.work / "dot")
                (self.root / "ws" / "config" / "auth.json").write_text(OWN)   # ajx's copy: not a second one to keep
                if killed:
                    self.forget()
                self.settle()
                self.assertEqual((self.kept(), self.left()), (["codex/auth.json", "codex/config.toml"], []))
                self.assertFalse((self.root / "ws" / "config" / "auth.json").exists())

    def test_ajx_copy_is_kept_when_it_can_be_the_only_one(self):
        (self.root / "ws" / "config" / "auth.json").write_text('{"made-up": 1}')
        self.settle(everything=False)
        self.assertEqual(self.kept(), [], "the person's own one is in its place")
        self.file.unlink()
        self.settle(everything=False)
        self.assertEqual(self.kept(), ["auth.json"])

    def test_a_copy_stays_out_of_the_reports(self):
        (self.work / "a").write_text(OWN)
        os.link(self.file, self.work / "b")
        (self.work / "c").write_text(OWN.replace("2026-01-01", "2026-01-02"))   # renewed
        (self.work / "key").write_text('{"auth_mode": "apikey", "OPENAI_API_KEY": "MADE-UP"}')
        (self.work / "link").symlink_to(self.file)
        keep = {"d": '{"tokens": {"refresh_token": "MADE-UP"}, "user": 1}', "e": '{"OPENAI_API_KEY": "MADE-UP", "port": 1}',
                "f": "{}", "g": '["x"]', "h": "not json"}
        for name, text in keep.items():
            (self.work / name).write_text(text)
        for folder in (self.work, self.root / "fixture"):   # a sample among the starting files
            (folder / "sample.json").write_text(OWN.replace("MADE-UP", "SAMPLE"))
        self.settle()
        self.assertEqual(self.left(), [*keep, "link", "sample.json"])
        self.assertEqual((self.file.read_text(), self.kept(), len(self.said)), (OWN, [], 4))

    def test_the_old_file_is_kept_though_a_new_one_is_in_its_place(self):
        self.file.rename(self.work / "old")
        self.file.write_text(OWN.replace("2026-01-01", "2026-02-02"))   # the person signed in again
        self.settle()
        self.assertEqual((self.kept(), self.left(), self.file.exists()), (["auth.json"], [], True))

    def test_without_a_sign_in_nothing_is_touched(self):
        self.file.unlink()
        self.forget()
        (self.work / "a").write_text(OWN)
        moved_sign_in.settle(self.spec, [], [moved_sign_in.Tree(str(self.work))], True)
        self.assertEqual(self.left(), ["a"])

    def test_no_place_for_it_is_an_error_and_nothing_moves(self):
        self.file.rename(self.work / "x")
        with mock.patch.object(util, "sign_in_root", side_effect=RuntimeError("no place")):
            with self.assertRaisesRegex(RuntimeError, "your own sign-in is at .*work/x; ajx left it there: no place"):
                self.settle()
        self.assertEqual(self.left(), ["x"])

    def test_a_person_who_keeps_it_where_ajx_looks(self):
        own = self.work / "mine" / "auth.json"
        own.parent.mkdir()
        self.file.rename(own)
        self.file = own
        self.forget()
        util.note_original(str(own))
        self.settle()
        self.assertEqual((self.kept(), self.left()), ([], ["auth.json"]))


if __name__ == "__main__":
    unittest.main()
