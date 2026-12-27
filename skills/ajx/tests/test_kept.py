"""What an attempt changes or removes in the person's own folder can be put back, with the command that ajx prints. The
cases are shared with the Go suite (internal/runner/kept_test.go)."""

import json
import os
import re
import stat
import subprocess
import sys
import tempfile
import time
import unittest
from contextlib import redirect_stderr
from io import StringIO
from pathlib import Path
from unittest import mock

HERE = Path(__file__).resolve().parent
sys.path.insert(0, str(HERE.parent / "lib"))

import _testenv  # noqa: F401, E402  (own HOME, TMPDIR and sign-in variables; no real agent program)
from ajx import kept, project_files, report_ui, runner, spec as specmod  # noqa: E402

SHARED = json.loads((HERE / "fixtures" / "kept.json").read_text())


def tree(root, *names):
    """Each path: kind, mode, content or target, and the time of a file."""
    found = {}
    for name in names:
        paths = [root / name, *sorted((root / name).rglob("*"))] if os.path.lexists(root / name) else []
        for path in paths:
            info = os.lstat(path)
            what = os.readlink(path) if path.is_symlink() else path.read_bytes() if stat.S_ISREG(info.st_mode) else ""
            found[str(path.relative_to(root))] = (info.st_mode, what, info.st_mtime_ns if stat.S_ISREG(info.st_mode) else 0)
    return found


class KeptTests(unittest.TestCase):
    def setUp(self):
        self.begin()

    def begin(self):
        tmp = tempfile.TemporaryDirectory()
        self.addCleanup(tmp.cleanup)
        self.root = Path(tmp.name).resolve()
        self.addCleanup(subprocess.run, ["chmod", "-R", "u+rwx", str(self.root)], stderr=subprocess.DEVNULL)
        home = mock.patch.dict(os.environ, {"XDG_STATE_HOME": str(self.root / "state")})
        home.start()
        self.addCleanup(home.stop)
        self.said, self.ws = [], self.root / "ws"
        (self.root / "p").mkdir()

    def sh(self, command, check=True):
        return subprocess.run(["/bin/sh", "-c", command], cwd=self.root, check=check, capture_output=True, text=True)

    def trial(self, worker, attempts=1, extra="", fixture="../p"):
        (self.root / "trial").mkdir(exist_ok=True)
        (self.root / "trial/task-prompt.md").write_text("x\n")
        (self.root / "work.sh").write_text(f"cd '{self.root}'\n{worker}\n")
        (self.root / "trial/trial.toml").write_text(
            f'[trial]\nid = "t"\nproduct = "p"\nworkspace_root = "{self.ws}"\nrepetitions = {attempts}\n{extra}\n'
            f'[task]\nprompt_file = "task-prompt.md"\nfixture_dir = "{fixture}"\n[[verify]]\nname = "c"\nrun = "true"\n'
            f'[adapters.sh1]\nversion = ["true"]\nexecute = ["/bin/sh", "{self.root}/work.sh"]\n[[cells]]\nid = "a"\nharness = "sh1"\n')
        self.spec = specmod.load(str(self.root / "trial/trial.toml"))
        self.out = Path(self.spec["trial"]["output_dir"])

    def run_all(self, stages=("prepare", "execute", "verify", "teardown", "render")):
        runner.run_matrix(self.spec, stages=list(stages), log=self.said.append)

    def clean_up(self):
        self.spec = specmod.load(str(self.root / "trial/trial.toml"), cleanup_only=True)
        self.run_all(["teardown", "render"])

    def states(self):
        return {path.parent.name: json.loads(path.read_text()) for path in sorted(self.out.glob("runs/*/state.json"))}

    def lines(self):
        return project_files.lines((name, state, False) for name, state in self.states().items())

    def stores(self):
        return sorted((self.root / "state/ajx/kept").glob("[!.]*"))

    @unittest.skipUnless(sys.platform == "darwin", "a locked file is one of macOS")
    def test_the_copy_of_a_locked_file_can_be_removed(self):
        self.begin()
        self.sh("mkdir -p p; echo 1 > p/a; chflags uchg p/a")
        self.addCleanup(self.sh, "chflags nouchg p/a")
        with open(self.root / "p/a", "rb") as handle:
            store = mock.Mock(no_clone=set())
            self.assertTrue(kept._Copy(store, None)._clone(handle.fileno(), os.fstat(handle.fileno()), f"{self.root}/p/a", f"{self.root}/b"))
        os.unlink(self.root / "b")

    def test_each_loss_comes_back_with_the_printed_command(self):
        for case in SHARED["cases"]:
            with self.subTest(case["name"]):
                self.begin()
                self.sh(case["before"])
                names = [path.name for path in self.root.iterdir() if path.name not in ("state",)]
                before = tree(self.root, *names)
                self.trial(case["run"])
                self.run_all()
                record = self.states()["a-r1"]["project_folder"]
                said = kept.words([record])
                folder = (record.get("kept") or [""])[0]
                expect = case["words"] and re.escape(case["words"].replace("@", str(self.root)).replace("K", folder)).replace(r"\*", ".+")
                self.assertRegex(said, f"^{expect}$" if expect else "^$")
                if command := re.search(r"back: `(.*?)`\.", said, re.S):
                    if said.count("`") == 2:
                        self.assertIn(f"<code>{report_ui.esc(command[1])}</code>.", report_ui.project_notice(record))
                    self.sh(command[1])
                    self.assertNotIn("To put it back", kept.words([record]))
                now = tree(self.root, *names)
                differ = [name for name in sorted(set(before) | set(now)) if before.get(name) != now.get(name)]
                if case["still"] is not None:   # else git writes there
                    self.assertEqual(differ, sorted(case["still"]))
                if "after" in case:
                    self.sh(case["after"])
                self.assertEqual(any(store.glob("all-*") for store in self.stores() if list(store.glob("all-*"))), "stays" in record)
                self.assertFalse([path for store in self.stores() for path in [store, *store.glob("runs")] if path.stat().st_mode & 0o77])


    def test_the_store_is_in_no_workspace_and_in_no_copy_of_itself(self):
        for project in ("p", "."):   # the state folder in the project; the project is what holds everything
            with self.subTest(project):
                self.begin()
                home = "p/home/.local/state" if project == "p" else "state"
                os.environ["XDG_STATE_HOME"] = str(self.root / home)
                self.sh("echo hunter-7 > p/.env; echo a > p/a")
                if project == ".":
                    ws = tempfile.TemporaryDirectory()
                    self.addCleanup(ws.cleanup)
                    self.ws = Path(ws.name).resolve()
                self.trial(f"find '{self.ws}' '{self.root}/{home}/ajx' -name .env > found; echo b > p/a", attempts=2, fixture=f"../{project}")
                self.run_all()
                found = [line for line in (self.root / "found").read_text().split("\n") if line]
                self.assertFalse([line for line in found if "/ajx/kept/" in line and f"/{home}/" in line.split("/ajx/kept/", 1)[1]], found)
                self.assertFalse([line for line in found if line.startswith(str(self.ws)) and "/ajx/kept/" in line], found)
                self.assertEqual(self.sh("grep -rl hunter-7 trial/ajx-reports || true").stdout, "")

    def test_an_older_attempts_copy_counts_and_all_goes_when_it_is_back(self):
        self.sh("echo good > p/a; echo b > p/b")
        self.trial("test -e second && rm p/b; echo bad >> p/a; touch second", attempts=2)
        self.run_all()
        one, two = self.lines()
        self.assertIn("(1 file)", one)
        self.assertRegex(two, r"\(1 file\).*A later attempt found other content there than the first one\. .*: \S+/p/a\.$")   # it can be the damage
        self.sh(re.search("back: `(.*?)`", one)[1])
        self.assertEqual((self.root / "p/a").read_text(), "good\n")
        self.assertNotIn("A later attempt", self.lines()[1])
        self.sh(re.search("back: `(.*?)`", self.lines()[1])[1])
        self.assertEqual(self.sh("cat p/a p/b").stdout, "good\nb\n")
        self.assertNotIn("back", " ".join(self.lines()))
        (self.root / "p/a").write_text("new work")   # a day later
        self.assertNotIn("back", " ".join(self.lines()))
        self.sh("echo mine > p/b")
        self.trial("echo bad > p/a; echo bad > p/b", extra='output_dir = "other"')   # its copy of both is the person's work since
        self.run_all()
        line, = self.lines()
        self.sh(re.search("back: `(.*?)`", line)[1])
        self.assertEqual(self.sh("cat p/a p/b").stdout, "new workmine\n")

    def test_an_own_edit_is_named_when_a_tool_puts_the_older_content_there(self):
        self.sh("echo good > p/a")
        self.trial("test -e second && cp good p/a; test -e second || { cp p/a good; echo bad > p/a; }; touch second")
        self.run_all()
        self.sh("echo mine > p/a")
        self.trial("cp good p/a", extra='output_dir = "other"')   # git checkout, for one
        self.run_all()
        self.assertRegex(self.lines()[0], r"In case that was your own edit, it lies in .*: \S+/p/a\.$")

    def test_a_stop_while_the_copies_go_leaves_none_that_counts(self):
        self.sh("echo a > p/a; echo b > p/b")
        self.trial("true")
        store = kept.store(self.out)
        store.keep(project_files.look(self.spec, True), self.said.append)
        path, = Path(store.dir).glob("all-*")
        with mock.patch.object(runner, "_drop", side_effect=KeyboardInterrupt), self.assertRaises(KeyboardInterrupt):
            kept._drop(str(path))
        self.assertTrue((path / "f/a").exists())
        self.sh("echo c > p/a")
        kept._stores.clear()
        kept.store(self.out).keep(project_files.look(self.spec, True), self.said.append)
        self.assertEqual((path.exists(), self.said), (False, []))

    def test_several_attempts_that_change_other_files_have_one_command(self):
        self.sh("echo a > p/a; echo b > p/b; echo c > p/c")
        self.trial("echo x >> n; case $(wc -l < n | tr -d ' ') in 1) echo z1 > p/a;; 2) echo z2 > p/a; echo z2 > p/b;; 3) echo z3 > p/a; rm p/c;; esac", attempts=3)
        self.run_all()
        line, = self.lines()
        self.assertIn("(3 files)", line)
        self.sh(re.search("back: `(.*?)`", line)[1])
        self.assertEqual(self.sh("cat p/a p/b p/c").stdout, "a\nb\nc\n")
        self.assertEqual([line.count("back") for line in self.lines()], [0])

    def test_reports_that_go_take_no_copy_with_them(self):
        self.sh("echo a > p/a")
        self.trial(f"echo bad > p/a; rm -rf trial/ajx-reports")   # git clean, for one
        self.run_all(["prepare", "execute"])
        self.assertIn("(1 file)", self.lines()[0])
        self.begin()   # killed in the worker, and the reports are moved away
        self.sh("echo a > p/a")
        self.trial("true")
        store = kept.store(self.out)
        store.keep(project_files.look(self.spec, True), self.said.append)
        self.sh("echo bad > p/a")
        kept._stores.clear()
        self.run_all()
        note, = [line for line in self.said if line.startswith("NOTE an earlier run of this trial ended")]
        self.assertEqual(self.sh(f"cat {re.search('lie in `(.*?)`', note)[1]}/a").stdout, "a\n")

    def test_a_stop_in_the_copy_leaves_no_word(self):
        self.sh("echo a > p/a")
        self.trial("true")
        with mock.patch.object(kept, "stop_requested", return_value=True), self.assertRaises(KeyboardInterrupt):
            self.run_all()
        self.run_all()
        self.assertEqual((self.lines(), self.stores()), ([], []))

    def test_a_killed_ajx_loses_no_copy(self):
        self.sh("echo a > p/a")
        self.trial("true")
        self.run_all(["prepare", "execute"])
        run = runner.Run(self.spec, self.spec["cells"][0], 1, lambda line: None)
        run.state["project_folder"]["not_looked"] = project_files.STOPPED
        run.save()
        look = project_files.look(self.spec, True)
        run.project.kept.keep(look, self.said.append)
        project_files.save(look, run.run_dir / project_files.FILE)
        store, = self.stores()
        (store / "all-0123abcd/f").mkdir(parents=True)   # a half one: no marks
        (store / "runs/a-r1-0123abcd.tmp").mkdir()
        (self.root / "p/a").write_text("bad")
        kept._stores.clear()   # another process
        self.assertRegex(self.lines()[0], "When it is finished or cleaned up, ajx names what changed")
        self.clean_up()
        self.sh(re.search("back: `(.*?)`", self.lines()[0])[1])
        self.assertEqual((self.root / "p/a").read_text(), "a\n")
        self.assertEqual([path.name for path in store.iterdir() if path.name.startswith("all-")], [])
        self.assertEqual(len(list((store / "runs").iterdir())), 1)

    def test_a_full_disk_when_the_attempt_ends_keeps_all(self):
        self.sh("echo a > p/a")
        self.trial("echo bad > p/a")
        with mock.patch.object(kept._Lost, "write", side_effect=OSError(28, "No space left on device")):
            self.run_all()
        record = self.states()["a-r1"]["project_folder"]
        self.assertIn("No space left on device, so ajx removed none of its copies", kept.words([record]))
        where = re.search("before lie in `(.*?)`", self.lines()[0])[1]
        self.assertEqual(self.sh(f"cat {where}/all-*/f/a").stdout, "a\n")
        kept._stores.clear()
        self.clean_up()   # it stays, and no other look comes later
        self.assertIn(where, self.lines()[0])
        self.assertEqual(self.sh(f"cat {where}/all-*/f/a").stdout, "a\n")
        self.sh(f"rm -r {where}")
        self.assertNotIn("copies", self.lines()[0])

    def test_only_what_is_ajxs_own_goes(self):
        self.sh("echo a > p/a; mkdir -p state/ajx/kept/notes state/ajx/kept/0123456789ab mine; echo 1 > mine/x; ln -s ../../../mine state/ajx/kept/fedcba987654")
        self.trial("echo b > p/a")
        self.run_all()
        store = next(path for path in self.stores() if (path / "of").is_file())
        kept_run, = (store / "runs").iterdir()
        os.symlink(self.root / "mine", store / "all-0123abcd")
        gone = {"out": self.root / "gone"}
        for name, days in (("old", 91), ("new", 89)):
            other = kept.Store(gone["out"] / name)
            other._begin(print)
            other.have["a", "f"] = str(self.root / "mine/x")
            os.makedirs(f"{other.dir}/runs/a-r1-0123abcd")
            os.utime(f"{other.dir}/runs/a-r1-0123abcd", (time.time() - days * 86400,) * 2)
        os.utime(kept_run, (time.time() - 1000 * 86400,) * 2)   # its reports are there
        kept._stores.clear()
        kept.store(self.out)._begin(print)
        self.assertTrue(kept_run.is_dir())
        self.assertFalse(os.path.exists(kept.Store(gone["out"] / "old").dir))
        self.assertTrue(os.path.exists(kept.Store(gone["out"] / "new").dir + "/runs/a-r1-0123abcd"))
        self.assertEqual((self.root / "mine/x").read_text(), "1\n")
        self.assertEqual([str(p.relative_to(self.root / "state")) for p in (self.root / "state").rglob(".gitignore")], ["ajx/kept/.gitignore"])   # git add -A in a home that is a repository
        self.assertTrue((self.root / "state/ajx/kept/notes").is_dir() and (self.root / "state/ajx/kept/0123456789ab").is_dir())

    def test_what_is_too_large_is_said_and_a_store_that_cannot_be_is_said_once(self):
        self.sh("head -c 3000000 /dev/zero > p/big; echo s > p/small; mkdir p/.git; echo x > p/.git/HEAD; head -c 2000000 /dev/zero > p/.git/pack")
        self.trial("echo b > p/big; echo b > p/small", attempts=2)
        with mock.patch.object(kept, "LIMIT", 1000000), mock.patch.object(kept._Copy, "_clone", return_value=False):
            self.run_all()
        notes = [line for line in self.said if line.startswith("NOTE ajx keeps")]
        self.assertEqual(notes, ["NOTE ajx keeps no copy of 5 MB of your folder: big, .git. Back them up if a command of the trial could change them."])
        self.assertRegex(self.lines()[0], r"\(1 file\).*ajx has no earlier copy of big\.$")
        self.begin()
        self.sh("echo a > p/a; ln -s /nowhere state")
        (self.root / "state").unlink()
        self.sh("mkdir -p state/ajx elsewhere; ln -s ../../elsewhere state/ajx/kept")
        self.trial("echo b > p/a", attempts=2)
        self.run_all()
        notes = [line for line in self.said if line.startswith("NOTE ajx can keep")]
        self.assertEqual(notes, [f"NOTE ajx can keep no copy of your folder in {self.root}/state/ajx/kept, so what a command of the trial changes there cannot be put back: {self.root}/state/ajx/kept "
                                 "is a link or belongs to another user"])
        self.assertEqual(os.listdir(self.root / "elsewhere"), [])
        self.assertIn("ajx has no earlier copy of a.", self.lines()[0])

    def test_a_file_that_is_written_all_the_time_is_said(self):
        self.sh("echo a > p/a; echo b > p/b")
        self.trial("true")

        def written(_, fd, info, source, target):
            if source.endswith("/a"):
                self.sh("echo more >> p/a")
            return False
        with mock.patch.object(kept._Copy, "_clone", written):
            kept.store(self.out).keep(project_files.look(self.spec, True), self.said.append)
        self.assertEqual(self.said, ["NOTE ajx keeps no copy of 1 MB of your folder: a. Back it up if a command of the trial could change it."])

    def test_wider_rights_are_taken_away_and_a_slow_copy_says_so_once(self):
        self.sh("echo a > p/a; echo b > p/b; mkdir -p state/ajx/kept; chmod 755 state/ajx/kept")
        self.trial("true", attempts=2)
        put = kept._Copy._put

        def slow(*args):
            time.sleep(0.1)
            return put(*args)
        with mock.patch.object(kept, "SLOW", 0.05), mock.patch.object(kept._Copy, "_put", slow), redirect_stderr(StringIO()) as err:
            self.run_all()
        self.assertEqual(err.getvalue().count("ajx first keeps a copy of your folder"), 1)
        self.assertEqual((self.root / "state/ajx/kept").stat().st_mode & 0o777, 0o700)
        self.assertEqual(self.stores(), [])   # nothing was lost
        self.assertEqual(set(self.states()["a-r1"]["project_folder"]), {"since", "count", "files", "quiet", "until"})

    def test_a_stop_leaves_no_half_copy(self):
        self.sh("echo a > p/a; echo b > p/b")
        self.trial("true")
        calls = []

        def stopped():
            calls.append(1)
            return len(calls) > 1
        store = kept.store(self.out)
        with mock.patch.object(kept, "stop_requested", stopped), self.assertRaises(KeyboardInterrupt):
            store.keep(project_files.look(self.spec, True), self.said.append)
        self.assertEqual(([name for name in os.listdir(store.dir) if name.startswith("all-")], store.have), ([], {}))


if __name__ == "__main__":
    unittest.main()
