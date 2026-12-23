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
        for name, value in (("_ASIDE", {}), ("_TOLD", set()), ("_MADE", set())):
            patch = mock.patch.object(moved_sign_in, name, value)
            patch.start()
            self.addCleanup(patch.stop)
        for name, value in (("_MARKS", {}), ("_ORIGINAL_FILES", {}), ("_ORIGINAL_FOLDERS", {}), ("_BESIDE", {}), ("_NAMES", {}), ("_SIGN_IN_NOTES", [])):
            patch = mock.patch.object(util, name, value)
            patch.start()
            self.addCleanup(patch.stop)
        util.note_original(str(self.file))
        self.said, self.seen, self.folders = [], True, util.folder_marks()

    def settle(self, everything=True):
        trees = [moved_sign_in.Tree(str(self.root / "ws" / "config"), home=str(self.file)),
                 moved_sign_in.Tree(str(self.work), fixture=str(self.root / "fixture"))]
        moved_sign_in.settle(self.spec, moved_sign_in.Watch([str(self.file)], self.folders, self.seen), trees, everything, self.said.append)

    def kept(self):
        return sorted(str(p.relative_to(p.parents[len(p.relative_to(self.root / "ws").parts) - 2]))
                      for p in (self.root / "ws").glob("kept-sign-in-*/**/*") if p.is_file())

    def left(self):
        return sorted(p.name for p in self.work.rglob("*") if p.is_file())

    def forget(self):
        """As a new ajx after a kill: nothing is known of the file."""
        for known in (util._MARKS, util._ORIGINAL_FILES, util._ORIGINAL_FOLDERS, util._BESIDE):
            known.clear()
        self.seen = False
        util.note_original(str(self.file))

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
            for killed in (False, True):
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
        (self.root / "ws" / "config" / "auth.json").write_text('{"made-up": "another one"}')
        self.settle(everything=False)
        self.assertEqual(self.kept(), [], "the person's own one is in its place")
        self.file.unlink()
        self.settle(everything=False)
        self.assertEqual(self.kept(), ["auth.json"])

    def test_a_copy_stays_out_of_the_reports(self):
        (self.work / "a").write_text(OWN)
        os.link(self.file, self.work / "b")
        (self.work / "link").symlink_to(self.file)
        keep = {"d": '{"tokens": {"refresh_token": "MADE-UP"}, "user": 1}', "e": '{"OPENAI_API_KEY": "your-key-here"}',
                "f": "{}", "g": '["x"]', "h": "not json", "i": '{"auth_mode": "basic"}'}
        for name, text in keep.items():
            (self.work / name).write_text(text)
        for place in (self.work / "sample.json", self.work / "deep" / "copy.json", self.root / "fixture" / "sample.json"):
            place.write_text(OWN.replace("MADE-UP", "SAMPLE"))   # among the starting files
        self.settle()
        self.assertEqual(self.left(), sorted([*keep, "link", "sample.json", "copy.json"]))
        self.assertEqual((self.file.read_text(), self.kept(), len(self.said)), (OWN, [], 2))

    def test_another_sign_in_is_never_deleted(self):
        for text in (OWN.replace("2026-01-01", "2026-01-02"), '{"auth_mode": "apikey", "OPENAI_API_KEY": "MADE-UP"}',
                     '{"auth_mode": "agentIdentity", "agent_identity": "MADE-UP"}'):
            with self.subTest(text):
                self.setUp()
                (self.work / "c").write_text(text)
                self.settle()
                self.assertEqual((self.left(), self.kept(), self.file.read_text()), ([], ["auth.json"], OWN))
                self.assertIn("not the one you have now", util.sign_in_notes()[0])
                self.assertNotIn("mv ", util.sign_in_notes()[0])

    def test_only_one_note_gives_the_way_back(self):
        """A second `mv` to the same place would overwrite what the first put there."""
        self.file.rename(self.work / "x")
        (self.root / "ws" / "config" / "auth.json").write_text(OWN.replace("2026-01-01", "2026-01-02"))   # renewed
        self.settle()
        self.assertEqual(self.kept(), ["auth.json", "auth.json"])
        self.assertEqual(sorted("mv -i" in note for note in util.sign_in_notes()), [False, True])

    def test_the_way_back_works(self):
        import subprocess
        for name, act in {"file": lambda: self.file.rename(self.work / "x"),
                          "folder": lambda: self.file.parent.rename(self.work / "x"),
                          "folder gone": lambda: (self.file.rename(self.work / "x"), (self.root / "own" / "config.toml").unlink(),
                                                  (self.root / "own").rmdir())}.items():
            with self.subTest(name):
                self.setUp()
                act()
                self.settle()
                command = util.sign_in_notes()[0].split("To put it back: ")[1]
                subprocess.run(["/bin/sh", "-c", command], check=True, stdin=subprocess.DEVNULL)
                self.assertEqual(self.file.read_text(), OWN)

    def test_a_file_goes_back_into_its_folder(self):
        self.file.rename(self.work / "a")
        self.file.parent.rename(self.work / "z")
        self.settle()
        folder, file = util.sign_in_notes()
        self.assertIn("To put it back: mv -i", folder)
        self.assertIn(f"Put the folder back first, then this file: mv -i '{self.root}/ws/kept-", file)

    def test_a_new_sign_in_after_a_kill(self):
        """What lies in its place then came later: ajx's copy, or what an agent put over it, can be the only old one."""
        self.file.rename(self.root / "ws" / "config" / "auth.json")
        self.file.write_text(OWN.replace("2026-01-01", "2026-02-02"))
        self.forget()
        self.settle(everything=False)
        self.assertEqual(self.kept(), ["auth.json"])
        self.assertIn("try this one: mv -i", util.sign_in_notes()[0])

    def test_a_folder_without_the_names_of_codex(self):
        (self.root / "own" / "config.toml").rename(self.root / "own" / "AGENTS.md")
        self.file.parent.rename(self.work / "dot")
        self.forget()
        self.settle()
        self.assertEqual(self.kept(), ["codex/AGENTS.md", "codex/auth.json"])

    def test_a_folder_of_the_product_stays(self):
        (self.work / "samples").mkdir()
        for name, text in {"auth.json": '{"user": "x"}', "config.toml": "y", "README": "z"}.items():
            (self.work / "samples" / name).write_text(text)
        self.file.rename(self.work / "x")
        self.forget()
        self.settle()
        self.assertEqual((self.kept(), self.left()), (["auth.json"], ["README", "auth.json", "config.toml"]))

    def test_the_link_of_a_person_who_keeps_it_elsewhere(self):
        self.file.rename(self.root / "own" / "real.json")
        self.file.symlink_to("real.json")
        util._MARKS.clear()
        util.note_original(str(self.file))
        self.file.rename(self.work / "auth.json")
        self.settle()
        self.assertEqual(self.kept(), [])
        self.assertIn(f"ln -s '{self.root}/own/real.json' '{self.file}'", util.sign_in_notes()[0])

    def test_a_file_that_says_nothing_is_not_known_by_its_content(self):
        self.file.write_text("{}")
        util._MARKS.clear()
        util.note_original(str(self.file))
        (self.work / "package.json").write_text("{}")
        self.settle()
        self.assertEqual((self.left(), self.kept()), (["package.json"], []))

    def test_a_link_left_where_the_folder_was(self):
        import subprocess
        for killed in (False, True):
            with self.subTest(killed=killed):
                self.setUp()
                self.file.parent.rename(self.work / "dot")
                self.file.parent.symlink_to(self.work / "dot")
                if killed:
                    folders = self.folders
                    self.forget()
                    self.folders = folders
                self.settle(everything=False)
                self.assertEqual(self.kept(), ["codex/auth.json", "codex/config.toml"])
                command = util.sign_in_notes()[0].split("To put it back: ")[1]
                subprocess.run(["/bin/sh", "-c", command], check=True, stdin=subprocess.DEVNULL)
                self.assertEqual((self.file.read_text(), self.file.parent.is_symlink()), (OWN, False))

    def test_a_folder_that_came_from_another_disk(self):
        """It has another number there: it is known by its looks, also at the top when it replaced a folder of ajx."""
        import shutil
        for name, to, less in (("top", self.root / "ws" / "config", ()), ("no names", self.work / "dot", ("history.jsonl", "config.toml")),
                               ("no sign-in", self.work / "dot", ("auth.json",))):
            with self.subTest(name):
                self.setUp()
                to = self.root / to.relative_to(to.parents[1] if to.parent.name == "ws" else to.parents[2])
                (self.root / "own" / "history.jsonl").write_text("mine")
                (self.root / "own" / "notes").write_text("mine")
                for gone in less:
                    (self.root / "own" / gone).unlink()
                number = util.folder_id(os.stat(self.root / "ws" / "config"))
                shutil.rmtree(to, ignore_errors=True)
                os.mkdir(self.root / "ws" / "other")   # the number of the folder that is gone is not given again
                shutil.copytree(self.root / "own", to)
                shutil.rmtree(self.root / "own")
                trees = [moved_sign_in.Tree(str(self.root / "ws" / "config"), home=str(self.file), number=number), moved_sign_in.Tree(str(self.work))]
                moved_sign_in.settle(self.spec, moved_sign_in.Watch([str(self.file)], self.folders, True), trees)
                self.assertIn("codex/notes", self.kept())
                self.assertIn("looks like it", util.sign_in_notes()[0])

    def test_a_file_with_a_key_and_nothing_else(self):
        """Codex wrote it so once. Files of a product look so too, and stay as long as the person's own is another."""
        key = '{"OPENAI_API_KEY": "MADE-UP"}'
        (self.work / "product.json").write_text(key)
        self.forget()
        self.settle()
        self.assertEqual((self.kept(), self.left()), ([], ["product.json"]))
        for killed in (False, True):
            with self.subTest(killed=killed):
                self.setUp()
                self.file.write_text(key)
                util._MARKS.clear()
                util.note_original(str(self.file))
                self.file.rename(self.work / "a")
                if killed:
                    self.forget()
                self.settle()
                self.assertEqual((self.kept(), self.left()), (["auth.json"], []))
        self.setUp()   # it is in its place, and a sample must not go over it
        self.file.write_text(key)
        (self.work / "s").write_text(OWN)
        self.forget()
        self.settle()
        self.assertNotIn("put it back", util.sign_in_notes()[0])

    def test_what_the_person_made_anew_before_an_attempt(self):
        """Another number of the folder, another file: the marks of the first attempt do not know them."""
        import shutil
        for folder in (False, True):
            with self.subTest(folder=folder):
                self.setUp()
                shutil.copytree(self.file.parent, self.root / "new")
                shutil.rmtree(self.file.parent)
                (self.root / "new").rename(self.file.parent)
                self.file.unlink()
                self.file.write_text('{"OPENAI_API_KEY": "MADE-UP"}')
                with mock.patch.object(util, "sign_in_files", return_value=[str(self.file)]):
                    util.renote_originals(self.spec)
                self.folders = util.folder_marks()
                self.assertEqual(util.moved_folders(self.folders), {})
                (self.file.parent if folder else self.file).rename(self.work / "x")
                self.settle()
                self.assertEqual(self.kept(), ["codex/auth.json", "codex/config.toml"] if folder else ["auth.json"])

    def test_a_copied_and_removed_folder_is_known_by_its_names(self):
        import shutil
        self.file.unlink()
        for name in ("a", "b", "c"):
            (self.file.parent / name).write_text("mine")
        util._BESIDE.clear()
        util.note_original(str(self.file))
        self.folders = util.folder_marks()
        shutil.copytree(self.file.parent, self.work / "dot")
        shutil.rmtree(self.file.parent)
        (self.work / "app").mkdir()
        (self.work / "app" / "config.toml").write_text("product")
        self.settle()
        self.assertEqual((self.kept(), self.left()), (["codex/a", "codex/b", "codex/c", "codex/config.toml"], ["config.toml"]))

    def test_a_number_from_a_record_is_no_proof(self):
        """The folder was removed, and the disk gave its number to a folder of the product."""
        (self.work / "dist").mkdir()
        (self.work / "dist" / "x").write_text("product")
        self.file.unlink()
        (self.root / "own" / "config.toml").unlink()
        self.file.parent.rmdir()
        self.forget()
        self.folders = [f"{util.folder_id(os.stat(self.work / 'dist'))} {self.root / 'own'}"]
        self.settle()
        self.assertEqual((self.kept(), self.left()), ([], ["x"]))

    def test_what_only_looks_like_one_stays_until_the_archive(self):
        """A check or the teardown can need it."""
        (self.work / "s.json").write_text(OWN.replace("MADE-UP", "OTHER"))
        self.file.unlink()
        for everything in (False, True):
            moved_sign_in.settle(self.spec, moved_sign_in.Watch([], [], True), [moved_sign_in.Tree(str(self.work), stays=True)], everything)
            self.assertEqual(self.left(), [] if everything else ["s.json"])

    def test_the_form_of_a_sign_in(self):
        for text, yes in {'{"auth_mode": "api", "tokens": 4096}': False, '{"auth_mode": "apikey", "OPENAI_API_KEY": "${KEY}"}': False,
                          '{"auth_mode": "oauth", "tokens": {"refresh_token": "x"}}': False, '{"auth_mode": "chatgpt", "tokens": {}}': False,
                          '{"auth_mode": "apikey", "OPENAI_API_KEY": "x"}': True, '{"auth_mode": "chatgpt", "tokens": {"access_token": "x"}}': True,
                          '{"last_refresh": "x", "tokens": {"refresh_token": "x"}}': True}.items():
            with self.subTest(text):
                self.assertEqual(moved_sign_in.looks_like_sign_in(text.encode()), yes)

    def test_folders_of_git(self):
        objects = self.work / ".git" / "objects"
        (objects / "ab").mkdir(parents=True)
        (objects / "ab" / ("0" * 38)).write_text(OWN)
        self.file.rename(objects / "a.json")
        self.settle()
        self.assertEqual((self.kept(), self.left()), (["auth.json"], ["0" * 38]))

    def test_deep_folders(self):
        deep = self.work
        at = os.open(self.work, os.O_RDONLY)
        for _ in range(1200):
            os.mkdir("d", dir_fd=at)
            deeper = os.open("d", os.O_RDONLY, dir_fd=at)
            os.close(at)
            at = deeper
        os.close(at)
        self.file.rename(deep / "d" / "x")
        self.settle()
        self.assertEqual(self.kept(), ["auth.json"])

    def test_two_places_with_the_same_content(self):
        second = self.root / "alt" / "auth.json"
        second.parent.mkdir()
        second.write_text(OWN)
        util.note_original(str(second))
        second.rename(self.work / "x")
        moved_sign_in.settle(self.spec, moved_sign_in.Watch([str(self.file), str(second)], [], True), [moved_sign_in.Tree(str(self.work))])
        self.assertEqual(self.kept(), ["auth.json"])
        self.assertIn(f"no longer at {second}", util.sign_in_notes()[0])

    def test_a_sample_stays_though_another_folder_was_looked_at_first(self):
        sample = OWN.replace("MADE-UP", "SAMPLE")
        for place in (self.root / "fixture" / "s.json", self.work / "s.json"):
            place.write_text(sample)
        (self.root / "ws" / "config" / "bak.json").write_text(OWN)
        self.settle()
        self.assertEqual(self.left(), ["s.json"])

    def test_a_folder_that_was_made_again(self):
        self.file.parent.rename(self.work / "dot")
        self.file.parent.mkdir()
        self.settle()
        self.assertEqual(self.kept(), ["codex/auth.json", "codex/config.toml"])
        self.assertIn("There is another", util.sign_in_notes()[0])

    def test_a_folder_without_a_sign_in(self):
        self.forget()
        util._MARKS.clear()
        self.file.unlink()
        self.file.parent.rename(self.work / "dot")
        moved_sign_in.settle(self.spec, moved_sign_in.Watch([], self.folders), [moved_sign_in.Tree(str(self.work))], True)
        self.assertEqual(self.kept(), ["codex/config.toml"])

    def test_the_folder_that_ajx_gave_codex_is_not_the_persons(self):
        (self.root / "ws" / "config" / "config.toml").write_text("x")
        (self.root / "ws" / "config" / "auth.json").write_text(OWN)
        self.file.parent.rename(self.work / "dot")
        self.settle()
        self.assertEqual(self.kept(), ["codex/auth.json", "codex/config.toml"])
        self.assertTrue((self.root / "ws" / "config" / "config.toml").exists(), "evidence is missing")

    def test_a_later_run_says_it_again(self):
        self.file.rename(self.work / "x")
        self.settle()
        util._SIGN_IN_NOTES.clear()   # the command was killed before it said so
        with mock.patch.object(util, "sign_in_files", return_value=[str(self.file)]):
            moved_sign_in.tell_put_aside(self.spec)
            self.assertIn("An earlier run put this aside for you", util.sign_in_notes()[0])
            util._SIGN_IN_NOTES.clear()
            self.file.write_text(OWN)
            moved_sign_in.tell_put_aside(self.spec)
        self.assertEqual(util.sign_in_notes(), [])

    def test_the_old_file_is_kept_though_a_new_one_is_in_its_place(self):
        self.file.rename(self.work / "old")
        self.file.write_text(OWN.replace("2026-01-01", "2026-02-02"))   # the person signed in again
        self.settle()
        self.assertEqual((self.kept(), self.left(), self.file.exists()), (["auth.json"], [], True))

    def test_a_sign_in_that_came_after_the_start(self):
        """The person signed in while the agent worked, or another agent had the folder away for a while."""
        for folder in (False, True):
            with self.subTest(folder=folder):
                self.setUp()
                for known in (util._MARKS, util._BESIDE):
                    known.clear()
                (self.file.parent if folder else self.file).rename(self.work / "x")
                (self.work / "product.json").write_text('{"OPENAI_API_KEY": "placeholder"}')
                with mock.patch.object(util, "sign_in_files", return_value=[str(self.file)]):
                    moved_sign_in.settle(self.spec, moved_sign_in.Watch([], [], True), [moved_sign_in.Tree(str(self.work))])
                self.assertEqual((self.kept(), self.left()), (["codex/auth.json", "codex/config.toml"] if folder else ["auth.json"], ["product.json"]))
                [note] = util.sign_in_notes()
                self.assertIn("To put it back: mv -i '", note)
                self.assertNotIn("no longer", note)

    def test_what_was_left_of_a_folder_is_not_called_the_whole(self):
        """ajx was killed while it deleted the first one, after the copy to another disk."""
        whole = self.root / "ws" / "kept-sign-in-1" / "codex"
        whole.mkdir(parents=True)
        self.file.unlink()
        self.file.parent.rename(self.work / "dot")
        with mock.patch.object(util, "sign_in_roots", return_value=[str(self.root / "ws")]):
            self.settle()
        self.assertIn(f"An earlier run put aside {whole}", util.sign_in_notes()[0])
        self.assertNotIn("mv -i", util.sign_in_notes()[0])

    def test_no_place_for_it_is_an_error_and_nothing_moves(self):
        self.file.rename(self.work / "x")
        with mock.patch.object(util, "sign_in_root", side_effect=RuntimeError("no place")):
            with self.assertRaisesRegex(RuntimeError, "your own sign-in may be at .*work/x; ajx left it there: no place"):
                self.settle()
        self.assertEqual(self.left(), ["x"])

    def test_a_person_who_keeps_it_where_ajx_looks(self):
        own = self.work / "mine" / "auth.json"
        own.parent.mkdir()
        self.file.rename(own)
        self.file = own
        self.forget()
        self.settle()
        self.assertEqual((self.kept(), self.left()), ([], ["auth.json"]))


if __name__ == "__main__":
    unittest.main()
