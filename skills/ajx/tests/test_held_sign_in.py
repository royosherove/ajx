"""When the person's own Codex sign-in is not as it was before an agent ran, nothing of that attempt goes. The sign-ins here
are made up. The whole runs of both CLIs are in internal/parity/moved_sign_in_test.go."""

import json
import os
import shutil
import sys
import tempfile
import time
import unittest
from pathlib import Path
from unittest import mock

sys.path.insert(0, str(Path(__file__).resolve().parent))
import _guard  # noqa: E402,F401

from ajx import held_sign_in, util  # noqa: E402


def sign_in(day, token="MADE-UP"):
    return json.dumps({"auth_mode": "chatgpt", "tokens": {"refresh_token": token}, "last_refresh": f"2026-01-{day:02}T00:00:00Z"})


class HeldSignInTest(unittest.TestCase):
    def setUp(self):
        holder = tempfile.TemporaryDirectory()
        self.addCleanup(holder.cleanup)
        self.root = Path(os.path.realpath(holder.name))
        self.file, self.work = self.root / "own" / "auth.json", self.root / "work"
        self.file.parent.mkdir()
        self.work.mkdir()
        self.file.write_text(sign_in(2))
        for target, name, value in ((held_sign_in, "_KNOWN", {}), (held_sign_in, "_SUMS", set()), (held_sign_in, "_TRIAL", set()), (held_sign_in, "_MADE", set()), (held_sign_in, "_ENDED", set()), (held_sign_in, "_SETUP", set()), (held_sign_in, "_BUSY", []), (held_sign_in, "_TURN", [0]), (held_sign_in, "_FRESH", set()), (util, "_ORIGINAL_FILES", {}), (util, "_SIGN_IN_NOTES", []), (util, "sign_in_files", lambda spec: [str(self.file)])):
            patch = mock.patch.object(target, name, value)
            patch.start()
            self.addCleanup(patch.stop)

    def test_what_is_a_change(self):
        copy = self.root / "copy"

        def replaced(text):
            return lambda: self.file.write_text(text)

        def folder_again():
            self.file.parent.rename(self.work / "dot")
            shutil.copytree(self.work / "dot", self.file.parent)

        def link():
            self.file.rename(self.work / "x")
            self.file.symlink_to(self.work / "x")

        # name: (what happened, a change for the ajx that saw it before, a change for a later ajx with and without a copy)
        cases = {
            "nothing": (lambda: None, False, False, False),
            "renewed": (replaced(sign_in(3)), False, True, False),
            "older": (replaced(sign_in(1)), True, True, False),
            "another of that day": (replaced(sign_in(2, "OTHER")), True, True, False),
            "junk": (replaced("{}"), True, True, False),
            "gone": (lambda: self.file.unlink(), True, True, True),
            "a link": (link, True, True, True),
            "its folder gone": (lambda: self.file.parent.rename(self.work / "dot"), True, True, True),
            "another folder": (folder_again, True, True, True),
            "a copy in its place": (lambda: (self.file.rename(self.work / "x"), shutil.copyfile(self.work / "x", self.file)), True, False, False),
            "written anew": (lambda: (shutil.copyfile(self.file, self.work / "x"), os.replace(self.work / "x", self.file)), False, False, False),
            "away and back": (lambda: (self.file.rename(self.work / "x"), (self.work / "x").rename(self.file)), False, False, False),
        }
        for name, (act, seen, with_copy, without) in cases.items():
            with self.subTest(name):
                for folder in (self.root / "own", self.work):
                    shutil.rmtree(folder, ignore_errors=True)
                self.work.mkdir()
                self.file.parent.mkdir()
                self.file.write_text(sign_in(2))
                held_sign_in._KNOWN.clear()
                places, missing = held_sign_in.watch({})
                self.assertEqual((len(places), missing), (2, ""))
                shutil.copyfile(self.file, copy)
                act()
                later = held_sign_in.places_from(json.loads(json.dumps(held_sign_in.record(places))))
                self.assertEqual([bool(held_sign_in.away(places)), bool(held_sign_in.away(later, str(self.file), str(copy))),
                                  bool(held_sign_in.away(later))], [seen, with_copy, without])

    def test_the_record_tells_nothing_of_the_content(self):
        recorded = held_sign_in.record(held_sign_in.watch({})[0])
        self.assertEqual([set(one) for one in recorded], [{"path", "real", "number"}] * 2)
        self.assertEqual(recorded[1]["number"], "", "the number of the file itself is written down")

    def test_the_trials_own_commands(self):
        """What its setup made is its own. What was there stays the person's, however it changed meanwhile."""
        def made():
            self.file.write_text(sign_in(1))

        cases = {   # there before, what the commands do, own, removed
            "made": (False, made, True, False),
            "renewed": (True, lambda: self.file.write_text(sign_in(3)), False, False),
            "removed": (True, self.file.unlink, False, True),
        }
        for name, (before, act, own, removed) in cases.items():
            for personal in (False, True):
                with self.subTest(name, personal=personal), \
                        mock.patch.object(util, "own_codex_home", return_value=str(self.file.parent) if personal else "/none"):
                    held_sign_in._KNOWN.clear()
                    held_sign_in._TRIAL.clear()
                    held_sign_in._MADE.clear()
                    held_sign_in._SETUP.clear()
                    self.file.unlink(missing_ok=True)
                    if before:
                        self.file.write_text(sign_in(2))
                    held_sign_in.watch({})
                    done = held_sign_in.trial_commands({})
                    act()
                    self.assertEqual(done(), ([str(self.file)] if own and not personal else [], [str(self.file)] if removed else [],
                                              [str(self.file)] if own and personal else []))
                    self.assertEqual(held_sign_in.watch({})[1], "")

    def test_the_setup_makes_the_own_folder_and_the_teardown_removes_it(self):
        shutil.rmtree(self.file.parent)
        with mock.patch.object(util, "own_codex_home", return_value=str(self.file.parent)):
            for attempt in range(2):
                self.assertEqual(held_sign_in.watch({}), ([], ""))
                done = held_sign_in.trial_commands({})
                self.file.parent.mkdir()
                self.file.write_text(sign_in(2))
                made = done()[2]
                self.assertEqual(made, [str(self.file.parent), str(self.file)])
                places, _ = held_sign_in.watch({})
                self.file.rename(self.work / "x")   # an agent: it is looked after
                self.assertTrue(held_sign_in.away(places))
                (self.work / "x").rename(self.file)
                if attempt:   # another process does the teardown
                    held_sign_in._KNOWN.clear()
                    held_sign_in._MADE.clear()
                    held_sign_in._SETUP.clear()
                    held_sign_in.trial_sign_ins([], made)
                    held_sign_in.watch({})
                done = held_sign_in.trial_commands({})
                shutil.rmtree(self.file.parent)
                self.assertEqual(done()[2], [])
                self.assertEqual((held_sign_in.watch({}), held_sign_in.away(places)), (([], ""), ""))

    def test_setups_that_run_at_once(self):
        """Each writes the same file. Which of them notes it first, and what it holds then, is chance."""
        shutil.rmtree(self.file.parent)
        with mock.patch.object(util, "own_codex_home", return_value=str(self.file.parent)):
            one, two = held_sign_in.trial_commands({}), None
            self.file.parent.mkdir()
            self.file.write_text("")
            two = held_sign_in.trial_commands({})   # it finds the file of the first there
            self.assertEqual(two()[2], [str(self.file.parent), str(self.file)], "it can be done first, and its teardown too")
            places, _ = held_sign_in.watch({})      # and notes it, before the first is done
            self.file.write_text(sign_in(2))
            self.assertEqual(one()[2], [str(self.file.parent), str(self.file)])
            self.assertEqual(held_sign_in.away(places), "")
            self.file.rename(self.work / "x")
            self.assertTrue(held_sign_in.away(places), "a missing file still counts")
            (self.work / "x").rename(self.file)
            done = held_sign_in.trial_commands({})   # the teardown of the first, while the second still runs
            shutil.rmtree(self.file.parent)
            self.assertEqual((held_sign_in.away(places), held_sign_in.watch({})), ("", ([], "")))
            done()

    def test_a_teardown_between_two_setups(self):
        """The next setup finds the file of the last one there; a teardown removes it; then that setup writes it anew."""
        shutil.rmtree(self.file.parent)

        def write():
            self.file.parent.mkdir(exist_ok=True)
            self.file.write_text(sign_in(3))

        with mock.patch.object(util, "own_codex_home", return_value=str(self.file.parent)):
            first = held_sign_in.trial_commands({})
            write()
            first()
            second, teardown = held_sign_in.trial_commands({}), held_sign_in.trial_commands({})
            shutil.rmtree(self.file.parent)
            teardown()
            late = held_sign_in.trial_commands({})   # another teardown: it begins while no file is there
            write()
            self.assertEqual(second()[2], [str(self.file.parent), str(self.file)])
            places, _ = held_sign_in.watch({})
            shutil.rmtree(self.file.parent)
            self.assertEqual(held_sign_in.away(places), "")
            late()
            self.assertEqual((held_sign_in.away(places), held_sign_in.watch({})), ("", ([], "")))
            held_sign_in.trial_commands({})   # the setup of the next attempt: it is not done yet
            write()
            self.assertEqual(held_sign_in.away(places), "")

    def test_the_person_signs_in_where_a_setup_wrote(self):
        with mock.patch.object(util, "own_codex_home", return_value=str(self.file.parent)):
            self.file.unlink()
            done = held_sign_in.trial_commands({})
            self.file.write_text(sign_in(3))
            done()
            done = held_sign_in.trial_commands({})
            self.file.unlink()
            done()
            held_sign_in.trial_commands({})    # of another attempt, and still at work
            self.file.write_text(sign_in(1))   # the person's
            places, _ = held_sign_in.watch({})
            self.assertEqual(held_sign_in.away(places), "")
            self.file.rename(self.work / "x")
            self.assertTrue(held_sign_in.away(places))
            self.file.symlink_to(self.work / "x")
            self.assertTrue(held_sign_in.away(places))
            self.file.unlink()
            self.file.write_text('{"OPENAI_API_KEY": "another-made-up-key"}')
            self.assertTrue(held_sign_in.away(places))
            (self.work / "x").unlink()
            self.assertEqual(held_sign_in.away(places), "", "written anew, nothing is anywhere else")
            copy, own = self.work / "copy", self.work / "own"
            copy.write_text(sign_in(1))
            self.assertEqual(held_sign_in.last_copy_in(places, [str(self.work)], str(copy)), "")
            self.assertIn(str(copy), held_sign_in.last_copy_in(places, [str(self.work)], str(own)))

    def test_the_person_signs_in_while_no_command_runs(self):
        with mock.patch.object(util, "own_codex_home", return_value=str(self.file.parent)):
            self.file.unlink()
            for act in (lambda: self.file.write_text(sign_in(3)), self.file.unlink):
                done = held_sign_in.trial_commands({})
                act()
                done()
            self.file.write_text(sign_in(1))   # the person's
            held_sign_in.trial_commands({})()
            places, _ = held_sign_in.watch({})
            held_sign_in.trial_commands({})    # a slow setup of another attempt
            self.file.unlink()
            self.assertTrue(held_sign_in.away(places))

    def test_only_an_agent_ran_since_it_was_noted(self):
        with mock.patch.object(util, "own_codex_home", return_value=str(self.file.parent)):
            self.file.unlink()
            done = held_sign_in.trial_commands({})
            self.file.write_text(sign_in(3))
            done()
            places, _ = held_sign_in.watch({})
            self.file.write_text(sign_in(2))
            self.assertTrue(held_sign_in.away(places))
            held_sign_in.trial_commands({})
            self.assertEqual(held_sign_in.away(places), "")

    def test_setups_that_link(self):
        account = self.root / "account.json"
        self.file.rename(account)
        with mock.patch.object(util, "own_codex_home", return_value=str(self.file.parent)):
            done = held_sign_in.trial_commands({})
            os.utime(account)
            self.file.symlink_to(account)
            done()
            places, _ = held_sign_in.watch({})
            held_sign_in.trial_commands({})
            self.file.unlink()
            self.assertEqual(held_sign_in.away(places), "")

    def test_a_container_that_reaches_the_sign_in(self):
        places, _ = held_sign_in.watch({})
        home, base = str(self.file.parent), str(self.root / "trial")
        for words, reached in {(f"{home}:/h:ro",): True, (f"{self.root}:/h",): True, (f"{self.file}:/a",): True, ("../own:/h",): True,
                               ("-v", f"{self.root}:/h"): True, (f"-v{home}:/h:ro",): True, (f"--mount=type=bind,source={home},target=/h",): True, ("/:/host",): True,
                               (f"{self.work}:/w", "cache:/c", "--network", "none"): False, (f"{home}er:/h",): False, (): False}.items():
            with self.subTest(words):
                self.assertEqual(held_sign_in.mounts_reach(words, base, places), reached)
        self.assertFalse(held_sign_in.mounts_reach(("/:/host",), base, []))

    def test_a_link_of_the_setup_to_an_account_of_the_person(self):
        account = self.root / "account.json"
        self.file.rename(account)
        with mock.patch.object(util, "own_codex_home", return_value="/none"), mock.patch.object(held_sign_in.time, "time", return_value=time.time() + 5):
            done = held_sign_in.trial_commands({})
            self.file.symlink_to(account)
            self.assertEqual(done(), ([], [], []))
        places, _ = held_sign_in.watch({})
        account.rename(self.work / "x")
        self.assertTrue(held_sign_in.away(places))

    def test_no_attempt_begins_while_it_is_away(self):
        held_sign_in.watch({})
        self.file.rename(self.work / "x")
        self.assertEqual(held_sign_in.watch({})[1], str(self.file))
        (self.work / "x").rename(self.file)
        self.file.write_text(sign_in(1))   # the person's own doing between two attempts is no change
        places, missing = held_sign_in.watch({})
        self.assertEqual((missing, held_sign_in.away(places)), ("", ""))

    def test_a_person_without_a_sign_in(self):
        self.file.unlink()
        shutil.rmtree(self.file.parent)
        self.assertEqual(held_sign_in.watch({}), ([], ""))
        (self.work / "a").write_text(sign_in(1))
        self.assertEqual((held_sign_in.away([]), held_sign_in.copies_in(self.work, [])), ("", ([], [str(self.work / "a")], [])))

    def test_copies(self):
        places, _ = held_sign_in.watch({})
        (self.work / "deep").mkdir()
        shutil.copyfile(self.file, self.work / "deep" / "notes.txt")
        os.link(self.file, self.work / "second")
        (self.work / "link").symlink_to(self.file)
        (self.work / "other").write_text('{"tokens": {"input_tokens": 12}, "OPENAI_API_KEY": null}')
        (self.work / "deep").chmod(0o500)
        copies = held_sign_in.copies_in(self.work, places)[0]
        held_sign_in.remove_copies(copies)
        self.assertEqual(sorted(copies), [str(self.work / "deep" / "notes.txt"), str(self.work / "second")])
        self.assertEqual((self.file.read_text(), sorted(p.name for p in self.work.iterdir())), (sign_in(2), ["deep", "link", "other"]))
        (self.root / "way").symlink_to(self.file.parent)
        for folder in (self.root / "way", self.file.parent):   # never the original
            self.assertEqual(held_sign_in.copies_in(folder, places), ([], [], []))
        self.assertTrue(self.file.exists())
        self.file.write_text(sign_in(5))   # renewed: a copy of what it held before is a copy too, and one of ajx's own that was renewed
        (self.work / "before").write_text(sign_in(2))
        (self.work / "renewed").write_text(sign_in(6))
        (self.root / "ajx-copy").write_text(sign_in(6))
        self.assertEqual(sorted(held_sign_in.copies_in(self.work, places, held_sign_in.content(self.root / "ajx-copy"))[0]), [str(self.work / "before"), str(self.work / "renewed")])
        held_sign_in._SUMS.clear()
        self.file.write_text("{}")   # it says nothing: a file of the product can hold the same
        places, _ = held_sign_in.watch({})
        (self.work / "package.json").write_text("{}")
        for name in ("before", "renewed"):
            (self.work / name).unlink()
        self.assertEqual(held_sign_in.copies_in(self.work, places), ([], [], []))

    def test_what_looks_like_a_sign_in(self):
        """It can be another account: such a file never goes."""
        fixture = self.root / "fixture"
        fixture.mkdir()
        for folder in (fixture, self.work):
            (folder / "example.json").write_text(sign_in(1, "EXAMPLE"))
            (folder / "changed.json").write_text(sign_in(1, folder.name))
        (self.work / "bom.json").write_bytes(b"\xef\xbb\xbf" + sign_in(4).encode())
        (self.work / "key.json").write_text('{"OPENAI_API_KEY": "MADE-UP-KEY", "tokens": null}')
        (self.work / "newer.json").write_text('{"auth_mode": "agentIdentity", "OPENAI_API_KEY": null, "agent_identity": "MADE-UP"}')
        (self.work / "undated.json").write_text('{"OPENAI_API_KEY": null, "tokens": {"refresh_token": "MADE-UP"}}')
        (self.work / "dist").mkdir()
        (self.work / "dist" / "again.json").write_text(sign_in(1, "EXAMPLE"))
        for name, text in {"alone": '{"OPENAI_API_KEY": "sk-your-key-here"}', "session": '{"tokens": {"access_token": "test"}, "user": "bob"}', "app": '{"OPENAI_API_KEY": "sk-your-key-here", "port": 80}', "mode": '{"auth_mode": "chatgpt", "tokens": null}', "list": '["access_token"]', "null": '{"tokens": {"access_token": null}}', "text": 'x["access_token"]' * 3, "cut": sign_in(4)[:-1]}.items():
            (self.work / name).write_text(text)
        copies, alike, _ = held_sign_in.copies_in(self.work, [], fixture=str(fixture))
        self.assertEqual((copies, [os.path.basename(path) for path in alike]), ([], ["bom.json", "changed.json", "key.json", "newer.json", "undated.json"]))
        self.assertIn("bom.json", held_sign_in.take_copies_out(self.work, held_sign_in.watch({})[0]))
        self.assertEqual(held_sign_in.take_copies_out(self.work, []), "", "without a sign-in no agent could reach one")
        self.assertTrue((self.work / "bom.json").exists())

    @unittest.skipIf(os.geteuid() == 0, "root can read all")
    def test_what_it_cannot_look_into(self):
        places, _ = held_sign_in.watch({})
        (self.work / "shut").mkdir()
        for path in (self.work / "shut" / "x", self.work / "two", self.work / "small"):
            path.write_text(sign_in(2) if path.name != "small" else "{}")
            path.chmod(0)
        os.link(self.work / "two", self.root / "elsewhere")   # that can be a file of the person: its rights stay
        (self.work / "shut").chmod(0)
        self.assertEqual(held_sign_in.copies_in(self.work, places), ([str(self.work / "shut" / "x")], [], [str(self.work / "two")]))
        self.assertEqual([oct((self.work / name).stat().st_mode & 0o777) for name in ("shut", "two")], ["0o0", "0o0"])
        (self.work / "shut").chmod(0o700)
        self.assertEqual((self.work / "shut" / "x").stat().st_mode & 0o777, 0)
        self.assertIn(str(self.work / "two"), held_sign_in.take_copies_out(self.work, places))
        self.assertFalse((self.work / "shut" / "x").exists())
        self.assertEqual(held_sign_in.take_copies_out(self.work, []), "", "without a sign-in there is nothing to miss")

    def test_the_folders_of_a_report_call(self):
        scratch, private = self.root / "out" / "extract.reporter", self.root / "ws" / "private"
        for folder in (scratch, private):
            folder.mkdir(parents=True)
            (folder / "x").write_text("mine")
        spec = {"trial": {"workspace_root": str(self.root / "ws"), "output_dir": str(self.root / "out")}}
        self.assertIn("moved, changed or copied", str(held_sign_in.hold_call(spec, str(scratch), str(private), "why")))
        [kept] = (self.root / "ws").iterdir()
        self.assertEqual(sorted(str(p.relative_to(kept)) for p in kept.rglob("x")), ["call/x", "config/x"])
        self.assertFalse(scratch.exists())
        self.assertIn(str(kept), util.sign_in_notes()[1])
        util._SIGN_IN_NOTES.clear()   # a later run says it again, as long as the folder is there
        held_sign_in.tell_held_calls(self.root / "out")
        self.assertIn(str(kept), util.sign_in_notes()[0])
        shutil.rmtree(kept)
        self.assertEqual(held_sign_in.held_calls(self.root / "out"), [])

    def test_a_report_call_that_can_only_be_renamed(self):
        """Its folder and the place for it are on two disks, and a file in it cannot be read."""
        from ajx import runner
        out, other = self.root / "trials" / "t" / "ajx-reports" / "p" / "t", self.root / "ws"
        scratch = out / "extract.reporter"
        scratch.mkdir(parents=True)
        other.mkdir()
        spec = {"trial": {"workspace_root": str(other), "output_dir": str(out)}}
        with mock.patch.object(runner, "_move_tree", side_effect=PermissionError(13, "no")):
            held_sign_in.hold_call(spec, str(scratch), "", held_sign_in.UNSURE_CALL + "x")
        self.assertFalse(scratch.exists())
        [near] = [path for path in (self.root / "trials").iterdir() if path.name.startswith("kept-report-call-")]
        self.assertTrue((near / "call").is_dir())
        self.assertNotIn("only a part", "".join(util.sign_in_notes()))
        scratch.mkdir()
        util._SIGN_IN_NOTES.clear()
        with mock.patch.object(runner, "_move_tree", side_effect=PermissionError(13, "no")), mock.patch.object(util, "nearest_folders", return_value=[]):
            held_sign_in.hold_call(spec, str(scratch), "", held_sign_in.UNSURE_CALL + "x")
        self.assertIn("could not take the folders", "".join(util.sign_in_notes()))

    def test_a_cut_report_call_whose_note_is_gone(self):
        scratch = self.root / "trials" / "t" / "ajx-reports" / "p" / "t" / "extract.reporter"
        scratch.mkdir(parents=True)
        (self.root / "ws").mkdir()
        spec = {"trial": {"workspace_root": str(self.root / "ws"), "output_dir": str(scratch.parent)}}
        (scratch / "extract.response.txt").write_text("a call that ended well")
        self.assertFalse(held_sign_in.hold_left_call(spec, scratch))
        shutil.copyfile(self.file, scratch / "a")
        self.assertTrue(held_sign_in.hold_left_call(spec, scratch))
        self.assertFalse(scratch.exists())
        [kept] = (self.root / "ws").iterdir()
        self.assertEqual((kept / "call" / "a").read_text(), sign_in(2))

    def test_a_cut_report_call_that_has_the_only_file(self):
        """Its agent moved the sign-in into the private folder, and removed or overwrote ajx's note."""
        scratch = self.root / "trials" / "t" / "ajx-reports" / "p" / "t" / "extract.reporter"
        spec = {"trial": {"workspace_root": str(self.root / "ws"), "output_dir": str(scratch.parent)}}
        (self.root / "ws").mkdir()
        for note in (None, "{}", '{"places": []}'):
            for back in (False, True):   # the person signed in again, or put it back
                with self.subTest(note=note, back=back):
                    scratch.mkdir(parents=True)
                    self.file.write_text(sign_in(2))
                    held_sign_in._KNOWN.clear()
                    private = util.ReporterFolder.new(spec, scratch)
                    self.file.rename(private.path / "auth.json")
                    if note:
                        (scratch / held_sign_in.AT_WORK).write_text(note)
                    if back:
                        shutil.copyfile(private.path / "auth.json", self.file)
                    if not note:
                        self.assertTrue(held_sign_in.hold_left_call(spec, scratch), "it is at work")
                        self.assertTrue((private.path / "auth.json").exists())
                    private.close()
                    self.assertEqual(held_sign_in.hold_left_call(spec, scratch), not back)
                    self.assertEqual([path.read_text() for path in (self.root / "ws").rglob("auth.json")], [sign_in(2)])
                    shutil.rmtree(self.root / "trials")
                    for folder in (self.root / "ws").iterdir():
                        shutil.rmtree(folder)

    def test_two_cut_report_calls_and_a_new_sign_in(self):
        """Each private folder is looked at, whatever the order of their names, and the call's own config folder."""
        scratch = self.root / "trials" / "t" / "ajx-reports" / "p" / "t" / "extract.reporter"
        spec = {"trial": {"workspace_root": str(self.root / "ws"), "output_dir": str(scratch.parent)}}
        (self.root / "ws").mkdir()
        for place in (0, 1, "config"):
            for noted in (False, True):
                with self.subTest(place=place, noted=noted):
                    (scratch / "config").mkdir(parents=True)
                    self.file.write_text(sign_in(2))
                    held_sign_in._KNOWN.clear()
                    places = held_sign_in.record(held_sign_in.watch(spec)[0])
                    folders = [util.ReporterFolder.new(spec, scratch) for _ in range(2)] if place != "config" else []
                    for folder in folders:
                        (folder.path / "session.log").write_text("x")
                        folder.close()
                    self.file.rename(scratch / "config" / "auth.json" if place == "config" else sorted(folder.path for folder in folders)[place] / "auth.json")
                    if noted:
                        (scratch / held_sign_in.AT_WORK).write_text(json.dumps({"places": places}))
                    self.file.write_text(sign_in(5, "NEW"))   # the person signed in again
                    held_sign_in._KNOWN.clear()
                    held_sign_in._SUMS.clear()
                    self.assertTrue(held_sign_in.hold_left_call(spec, scratch))
                    self.assertFalse(scratch.exists())
                    self.assertEqual([path.read_text() for path in (self.root / "ws").rglob("auth.json")], [sign_in(2)])
                    self.assertEqual(len(list((self.root / "ws").rglob("session.log"))), len(folders))
                    shutil.rmtree(self.root / "trials")
                    for folder in (self.root / "ws").iterdir():
                        shutil.rmtree(folder)

    def test_a_report_call_that_is_at_work_is_left_alone(self):
        import subprocess
        scratch = self.root / "out" / "synthesize.reporter"
        scratch.mkdir(parents=True)
        spec = {"trial": {"workspace_root": str(self.root), "output_dir": str(self.root / "out")}}
        code = f"import sys; sys.path.insert(0, {str(Path(held_sign_in.__file__).parents[1])!r}); from ajx import held_sign_in as h; " \
               f"f = h.mark_at_work({str(scratch / held_sign_in.AT_WORK)!r}, {{}}); print(flush=True); input()"
        with subprocess.Popen([sys.executable, "-I", "-c", code], stdin=subprocess.PIPE, stdout=subprocess.PIPE) as other:
            other.stdout.readline()
            self.assertTrue(held_sign_in.hold_left_call(spec, scratch))
            self.assertTrue((scratch / held_sign_in.AT_WORK).exists())
            other.kill()
        self.assertFalse(held_sign_in.hold_left_call(spec, scratch))
        self.assertFalse((scratch / held_sign_in.AT_WORK).exists())


if __name__ == "__main__":
    unittest.main()
