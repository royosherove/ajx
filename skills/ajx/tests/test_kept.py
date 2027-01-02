"""What an attempt changes or removes in the person's own folder can be put back, with the command that ajx prints. The
cases are shared with the Go suite (internal/runner/kept_test.go)."""

import functools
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
from ajx import kept, kept_reports, project_files, report_ui, runner, spec as specmod, util  # noqa: E402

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

    def test_a_record_from_before_hangs_no_report(self):
        """The record of what came back lies in the folder whose hook writes it: an older one there, and an older plan."""
        out = self.root / "p"
        plan = lambda at: (out / "matrix-plan.json").write_text(json.dumps({"trial_id": "t", "output_dir": str(out), "at": at}))
        plan("2027-01-01T00:00:00Z")
        (out / "cut-again.json").write_text('{"attempts": {"a-r1": {"files": {}}}}')
        reports = kept_reports.Reports(out, self.said.append)
        reports.begin()
        with mock.patch.dict(util.OUTPUTS, {str(out): reports.hold}):
            (out / "matrix-plan.json").unlink()
            plan("2019-01-01T00:00:00Z")
            (out / "matrix.json").write_text("{}")
            util.write_json(out / "matrix.json", {})
        self.assertIn("2027-01-01", (out / "matrix-plan.json").read_text())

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
        return project_files.lines(None, ((name, state, False) for name, state in self.states().items()))

    def stores(self):
        return sorted((self.root / "state/ajx/kept").glob("*"))

    @unittest.skipUnless(sys.platform == "darwin", "a locked file is one of macOS")
    def test_the_copy_of_a_locked_file_can_be_removed(self):
        self.begin()
        self.sh("mkdir -p p; echo 1 > p/a; chflags uchg p/a")
        self.addCleanup(self.sh, "chflags nouchg p/a")
        with open(self.root / "p/a", "rb") as handle:
            self.assertEqual(kept._clone(handle.fileno(), f"{self.root}/p/a", f"{self.root}/b"), 0)
        os.unlink(self.root / "b")

    def put_back(self, said):
        """Types the commands that ajx printed, and gives what ajx says to that."""
        command = re.search(r"over nothing: `(.*?)`\.", said, re.S)[1]
        return self.sh(f"ajx() {{ '{sys.executable}' '{HERE.parent / 'bin/ajx'}' \"$@\"; }}; {command}").stdout

    def test_each_loss_comes_back_with_the_printed_command(self):
        def words(short):
            def said(one):
                return functools.reduce(lambda text, part: text.replace("%", part, 1), one[2].split("|"), SHARED["sentences"][one[1]])
            return re.sub(r"<(\w+) ([^>]*)>", said, short)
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
                expect = case["words"] and re.escape(words(case["words"]).replace("@", str(self.root)).replace("K", folder)).replace(r"\*", ".+")
                self.assertRegex(said, f"^{expect}$" if expect else "^$")
                if command := re.search(r"over nothing: `(.*?)`\.", said, re.S):
                    if "`" not in command[1]:
                        self.assertIn(f"<code>{report_ui.esc(command[1])}</code><button", report_ui.project_notice(record))
                    self.put_back(said)
                    self.assertNotIn("put-back", kept.words([record]))
                now = tree(self.root, *names)
                differ = [name for name in sorted(set(before) | set(now)) if before.get(name) != now.get(name)]
                if case["still"] is not None:   # else git writes there
                    self.assertEqual(differ, sorted(case["still"]))
                if "after" in case:
                    self.sh(case["after"])
                self.assertEqual(any(store.glob("all-*") for store in self.stores() if list(store.glob("all-*"))), "stays" in record)
                self.assertFalse([path for store in self.stores() for path in [store, *store.glob("runs")] if path.stat().st_mode & 0o77])


    def test_what_a_stash_changed_stands_in_a_file(self):
        for *texts, stands in SHARED["stash_lines"]:
            with self.subTest(texts):
                self.assertIs(kept._brings_nothing(*(text.encode() for text in texts)), stands)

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

    def test_the_command_takes_no_work_away_when_it_is_typed_again(self):
        commit = "git -C p -c user.name=a -c user.email=a@example.com commit --allow-empty -qm"
        self.sh("echo good > p/a; echo b > p/b; cd p; git init -q .")
        self.trial("echo bad > p/a; rm p/b")
        self.run_all()
        one, = self.lines()
        self.put_back(one)
        self.sh(f"echo work > p/a; {commit} x")
        first = self.lines
        self.trial("rm -rf p/a p/.git p/b", extra='output_dir = "other"')
        self.run_all()
        two, = self.lines()
        self.assertIn("is gone now: .git, a, b. ", two)
        self.assertRegex(one, r"for you to decide: a\. What stood there before lies .*`")
        self.put_back(two)
        self.assertEqual(self.sh("cat p/a p/b; git -C p log --format=%s").stdout, "work\nb\nx\n")
        self.sh(f"echo more > p/a; echo mine > p/b; {commit} y; git -C p pack-refs --all")
        before = tree(self.root, "p")
        for said in (one, two):
            self.assertIn("Nothing to bring back", self.put_back(said))
            self.assertEqual(tree(self.root, "p"), before)
        said, = first()
        self.assertNotIn("put-back", said)
        self.assertIn("for you to decide: a, b. ", said)   # git only packed what was brought back
        self.trial("true", extra='output_dir = "third"')
        self.run_all()
        self.assertEqual(len([run for store in self.stores() for run in (store / "runs").iterdir()]), 2)

    def earlier(self, *states):
        return "".join(project_files.line(part) for part in project_files.not_back(self.spec, [("a-r1", state, False) for state in states]) if part["earlier"])

    def test_a_fresh_output_folder_says_what_is_still_gone(self):
        self.sh("echo a > p/a; echo b > p/b; mkdir q; echo q > q/a")
        self.trial("rm p/a; echo bad > p/b")
        self.run_all()
        self.assertEqual(self.earlier(self.states()["a-r1"]), "")   # an attempt at hand says it
        self.assertEqual(self.sh("git init -q state; git -C state add -A; git -C state ls-files; rm -r state/.git").stdout, "")   # the home can be a repository
        said = self.earlier()
        self.assertRegex(said, "^An earlier attempt on this project, a-r1 in .*is gone now: a[.] .*for you to decide: b[.] .*delete `.*`, and ajx says no more of this[.]$")
        self.put_back(said)
        self.sh("rm p/a")   # a run that was at work meanwhile
        self.assertIn("is gone now: a. ", self.earlier())
        self.put_back(said)
        self.assertRegex(self.earlier(), "for you to decide: b[.] ")
        self.assertNotIn("put-back", self.earlier())
        self.sh("echo b > p/b")
        self.assertEqual(self.earlier(), "")
        self.trial("rm -f p/b", extra='output_dir = "other"')
        self.run_all()
        self.assertIn("is gone now: b. ", self.earlier())
        self.trial("true", fixture="../q")
        self.assertEqual(self.earlier(), "")   # another project
        self.trial("true")
        self.sh("rm -r '" + re.search("delete `(.*?)`, and", self.earlier())[1].replace("` and `", "' '") + "'")
        self.assertEqual(self.earlier(), "")   # the person said that it is well

    def test_the_original_that_is_back_is_named_so(self):
        self.sh("echo good > p/a; echo 0 > n")   # two attempts each write other content to one file
        self.trial("echo x >> n; cat n > p/a", attempts=2)
        self.run_all()
        self.assertEqual("\n".join(project_files.lines(None, [one])[0] for one in self.attempts()).count("for you to decide: a. "), 2)
        self.sh("echo good > p/a")
        self.trial("true", extra='output_dir = "fresh"')
        self.assertIn("now as before an earlier attempt: a. If you put that back, there is nothing more to do", self.earlier())
        self.begin()   # but an attempt that itself brings an older version of the file took the person's work
        self.sh("echo good > p/a")
        self.trial("echo bad > p/a")
        self.run_all()
        self.sh("echo work > p/a")
        self.trial("echo good > p/a", extra='output_dir = "other"')
        self.run_all()
        self.assertIn("now as before an earlier attempt: a. ", self.lines()[0])   # it is still told

    def test_two_attempts_on_one_database_have_one_set_of_steps(self):
        self.sh("printf 'SQLite format 3\\0001' > p/a.db; printf '2\\000' > p/a.db-wal; echo good > p/a; echo b > p/b")
        self.trial("rm -f p/a.db-wal p/b; printf 'SQLite format 3\\000%s' $(date +%N) > p/a.db; date +%N > p/a", attempts=2)
        self.run_all()   # only the first sees the log and b go, so each has other words
        said = self.lines()
        self.assertEqual(len(said), 1)
        self.assertRegex(said[0], "^a-r1, a-r2: ")
        steps = re.search("copy back all from one place only .*", said[0])[0]
        self.assertRegex(steps, r"from `(\S+/a-r2-\w+/0)`: a\.db; from `(\S+/a-r1-\w+/0)`: a\.db, a\.db-wal\.")
        self.assertRegex(said[0], r"for you to decide: .* lies under the same names in `\S+/a-r2-\w+/0`, `\S+/a-r1-\w+/0`: take each from one place only ")
        first = re.search(r"from `(\S+/a-r1-\w+/0)`", steps)[1]
        self.sh(f"cp {first}/a.db {first}/a.db-wal {first}/a p/")   # as told, from the last place
        said = self.lines()
        self.assertNotIn("Before you open", "".join(said))
        self.assertNotIn("for you to decide", "".join(said))
        self.assertIn("now as before an earlier attempt: a, a.db. If you put that back, there is nothing more to do for it. ", said[0])

    def test_a_copy_that_is_missing_is_told(self):
        self.sh("echo a > p/a; echo b > p/b; git init -q --bare p/x.git; git -C p/x.git config a.b c; echo 1 > p/x.git/refs/heads/a; echo 1 > p/x.git/refs/heads/b")
        self.trial("rm -r p/a p/b p/x.git")
        self.run_all()
        line = self.lines()[0]
        folder = re.search("ajx put-back ([^`]*)", line)[1]
        self.sh(f"rm {folder}/0/a")
        said, problem = kept.put_back(folder)
        self.assertNotIn("is back", said)
        self.assertRegex(said, "^Brought back [0-9]+ of [0-9]+:")
        self.assertRegex(problem, "^not brought back: [^,]*/p/a [(]its copy is not in the store any more[)]$")
        self.assertRegex(said, f"Copies that ajx kept are not in `{folder}` any more: [^,]*/p/a[.]")
        self.assertEqual(self.sh("cat p/b p/x.git/refs/heads/a p/x.git/refs/heads/b").stdout, "b\n1\n1\n")   # a repository of any name is whole again
        self.assertIn(" any more: ", self.lines()[0])
        self.sh(f"rm p/b; mv {folder}/0/b p/b; rm {folder}/to; mv {folder}/0 {folder}/gone")   # by hand: that is known again
        self.assertRegex(kept.put_back(folder)[1], "^not brought back: [^,]*/p/a [(]")
        self.sh("echo a > p/a")
        self.trial("true", attempts=2)
        self.run_all()   # a new run does not take it for all back
        self.sh("rm p/a")
        self.trial("true", extra='output_dir = "fresh"')
        self.assertRegex(self.earlier(), " any more: [^,]*/p/a[.]")
        self.sh(f"mv {folder}/gone {folder}/0; echo '[' > {folder}/names")
        self.assertIn(f"cannot read all of its copies in `{folder}`", kept.put_back(folder)[1])
        self.trial("true")
        self.assertIn(f"cannot read all of its copies in `{folder}`", self.lines()[0])
        self.sh(f"rm -r {folder}")
        self.assertNotIn("cannot read", self.lines()[0])

    def test_a_repository_of_any_name_comes_back_also_after_a_stop(self):
        self.sh("git init -q --bare p/x.git; for i in a b c z; do echo 1 > p/x.git/refs/heads/$i; done")
        self.trial("if test -e n; then rm -r p/x.git; else rm p/x.git/refs/heads/z; fi; touch n", attempts=2)
        self.run_all()
        said, = self.lines()
        self.assertRegex(said, "for you to decide: x[.]git/refs/heads/z[.] ")   # it does not go into what a newer attempt gives back
        folder = re.search("ajx put-back ([^`]*)`", said)[1]
        kept.put_back(folder)
        self.sh("rm p/x.git/refs/heads/b p/x.git/refs/heads/c")   # as after a stop
        self.assertIn("is gone now: x.git/refs/heads/b, x.git/refs/heads/c. ", self.lines()[0])
        self.assertTrue(kept.put_back(folder)[0].startswith("Brought back 2 of 2:"))
        self.sh("rm p/x.git/refs/heads/b; echo 2 > p/x.git/refs/heads/new")   # it went on: what is gone can be meant so
        self.assertNotIn("put-back", self.lines()[0])
        self.sh(f"rm {folder}/to {folder}/names; echo 1 > p/x.git/refs/heads/z")
        self.assertIn("cannot read all of its copies", "".join(self.lines()))

    def test_a_moved_project_is_not_all_back(self):
        self.sh("echo a > p/a; echo b > p/b; git init -q --bare p/x.git; echo 1 > p/x.git/refs/heads/z")
        self.trial("if test -e n; then rm -r p/x.git/refs p/b; else rm p/x.git/refs/heads/z; echo bad > p/a; fi; touch n", attempts=2)
        self.run_all()
        said, = self.lines()
        self.assertRegex(said, "for you to decide: a, x[.]git/refs/heads/z[.] ")   # the second attempt's copies make that repository whole again
        folder = re.search("lies under the same names in `([^`]*)/0`", said)[1]
        self.sh("mv p moved; ln -s moved p")
        said = kept.put_back(folder)[0]
        self.assertNotIn("named is back", said)
        self.assertIn("for you to decide: a", said)

    def test_a_missing_neighbour_takes_no_steps_from_a_database(self):
        self.sh("printf 'SQLite format 3\\0001' > p/a.db; printf '2\\000' > p/a.db-wal; echo text > p/a.db.bak")
        self.trial("rm p/a.db-wal p/a.db.bak; printf 'SQLite format 3\\0002' > p/a.db")
        self.run_all()
        folder = re.search("copy back from `([^`]*)`: a[.]db, a[.]db-wal", self.lines()[0])[1]
        self.sh(f"rm {folder}/a.db.bak")
        self.assertRegex(self.lines()[0], "copy back from `[^`]*`: a[.]db, a[.]db-wal[.] Copies that ajx kept .*/a[.]db[.]bak[.]")
        self.sh(f"rm {folder}/a.db-wal")
        self.assertNotIn("copy back from", self.lines()[0])
        self.assertIn(f"a.db can be a database, and its copy in `{folder}` is not whole: ", self.lines()[0])

    def test_two_databases_have_steps_of_their_own(self):
        self.sh("for i in a b; do printf 'SQLite format 3\\0001' > p/$i.db; done; echo a > p/a")
        self.trial("if test -e n; then printf 'SQLite format 3\\0002' > p/b.db; rm p/a; else printf 'SQLite format 3\\0002' > p/a.db; echo bad > p/a; fi; touch n", attempts=2)
        self.run_all()
        said, = self.lines()
        self.assertRegex(said, r"open a\.db again: .*?, move a\.db away, then copy back from `\S+/a-r1-\w+/0`: a\.db\.")
        self.assertRegex(said, r"open b\.db again: .*?, move b\.db away, then copy back from `\S+/a-r2-\w+/0`: b\.db\.")
        said = kept.put_back(re.search("ajx put-back ([^`]*)", said)[1])[0]   # that a has the damage of the first attempt
        self.assertNotIn("named is back", said)
        self.assertRegex(said, r"for you to decide: a, a\.db, b\.db\. ")

    def test_a_folder_of_an_older_ajx_has_no_list(self):
        self.sh("echo a > p/a")
        self.trial("rm p/a")
        self.run_all()
        folder = re.search("ajx put-back ([^`]*)", self.lines()[0])[1]
        self.sh(f"rm {folder}/names")
        said, problem = kept.put_back(folder)
        self.assertIn("ajx cannot tell whether a copy is missing", said)
        self.assertEqual(problem, "")

    def attempts(self):
        return [(name, state, False) for name, state in self.states().items()]

    def test_the_next_run_looks_for_a_killed_one(self):
        self.sh("echo a > p/a")
        self.trial("true")
        self.run_all()
        run = runner.Run(self.spec, self.spec["cells"][0], 1, lambda line: None)
        run.state["project_folder"]["not_looked"] = project_files.STOPPED
        run.save()
        look = project_files.look(self.spec, True)
        run.project.kept.keep(look, self.said.append)
        project_files.save(look, run.run_dir / project_files.FILE)
        self.sh("rm p/a")
        kept._stores.clear()
        self.assertIn("The next `ajx run` of this trial looks", self.lines()[0])
        old, self.spec["trial"]["output_dir"] = self.spec["trial"]["output_dir"], str(self.root / "fresh")   # nobody goes back to that run
        self.assertRegex(self.earlier(), "^An earlier attempt on this project, a-r1 in .* The next `ajx run` of this trial looks")
        project_files.looks_again(self.spec, self.root / "fresh", self.said.append)
        self.assertIn("is gone now: a. ", self.earlier())
        self.spec = specmod.load(str(self.root / "trial/trial.toml"))
        runner.run_matrix(self.spec, log=self.said.append, dry_run=True)   # it looks, and says where the way back is before it finishes the attempt
        self.assertRegex("\n".join(self.said), "NOTE Starting files changed since: .*says how to bring them back")
        self.assertIn("is gone now: a. ", self.lines()[0])
        self.assertNotIn("could not see", self.lines()[0])

    def test_copies_without_a_report_and_behind_a_new_link(self):
        self.sh("mkdir p/d; echo a > p/d/a")
        self.trial("cp -r p/d cache; rm -r p/d; ln -s ../cache p/d")
        self.run_all()
        self.assertIn("d/a", self.earlier() + self.lines()[0])   # it is seen through the link, but is not in its place
        self.trial("true", extra='output_dir = "other"')
        kept.store(self.out).keep(project_files.look(self.spec, True), self.said.append)   # killed, and then the reports went
        self.sh("rm -rf trial/other trial/ajx-reports")
        self.trial("true", extra='output_dir = "fresh"')
        self.assertRegex(self.earlier(), "ajx was stopped before it looked again, and its reports are not there any more[.] Your files as they were before lie in `.*/all-.*/f`[.] When your folder")

    def test_each_moment_of_a_database_is_named_apart(self):
        self.sh("printf 'SQLite format 3\\0001' > p/a.db; printf '2\\000' > p/a.db-wal")
        self.trial("rm -f p/a.db-wal; printf 'SQLite format 3\\000%s' $(date +%N) > p/a.db", attempts=2)
        self.run_all()
        line = kept.words([state["project_folder"] for state in self.states().values()])
        self.assertRegex(line, r"move a\.db away, then copy back all from one place only \(the newest first; the last is from before the first loss\): "
                         r"from `\S+/a-r2-\w+/0`: a\.db; from `\S+/a-r1-\w+/0`: a\.db, a\.db-wal\.$")

    def test_a_disk_whose_clock_is_ahead_holds_no_run_up(self):
        self.sh("printf 'SQLite format 3\\0001' > p/a.db; printf '2\\000' > p/a.db-wal")
        self.trial("rm p/a.db p/a.db-wal")
        slept = []
        with mock.patch.object(kept, "time", mock.Mock(wraps=time, time=lambda: time.time() - 3600, sleep=slept.append)):
            self.run_all()
        self.assertTrue(slept)
        self.assertLess(max(slept), 1)
        self.assertIn("copy back from ", self.lines()[0])

    def test_a_repository_that_was_put_back_and_worked_in_is_back(self):
        git = "git -C p -c user.name=a -c user.email=a@example.com"
        self.sh(f"cd p; git init -q .; echo a > a; git add -A; cd ..; {git} commit -qm x; echo b > p/a; {git} stash -q; {git} stash pop -q; touch p/.git/AUTO_MERGE")
        self.trial("rm -rf p/.git")
        self.run_all()
        self.put_back(self.lines()[0])
        self.sh(f"rm p/.git/AUTO_MERGE; {git} commit -qam y; {git} gc -q")   # as a commit does
        self.assertNotIn(".git. ", self.lines()[0])
        self.sh("find p/.git/objects -type f -delete")
        self.assertIn("for you to decide: .git. ", self.lines()[0])

    def test_two_attempts_are_each_told_with_their_place(self):
        self.sh("echo good > p/a; echo b > p/b")
        self.trial("test -e second && rm p/a p/b; test -e second || echo bad > p/a; touch second", attempts=2)
        self.run_all()
        one, = self.lines()   # one set of steps
        self.assertIn("is gone now: a, b. ", one)
        self.put_back(one)
        self.assertEqual(self.sh("cat p/a p/b").stdout, "bad\nb\n")   # what stood there last
        said, = self.lines()[:1]
        where = re.search("under the same names in `(.*?)`", said)[1]
        self.assertEqual(self.sh(f"cat {where}/a").stdout, "good\n")

    def test_the_files_of_a_database_are_of_one_moment(self):
        self.sh("printf 'SQLite format 3\\000' | tee p/a.db p/b > p/a.db-wal; printf '1\\000' | tee p/a.db-wal > p/a.db-shm; rm p/b")
        self.trial("true")
        clone, busy = kept._clone, [2]

        def written(fd, source, target):
            code = clone(fd, source, target) and 5   # also where no clone can be: ajx asks again for the next file
            if source.endswith("a.db-wal") and busy[0]:   # the server goes on between the first file and the last
                busy[0] -= 1
                self.sh("echo more >> p/a.db; echo more >> p/a.db-wal")
            return code
        with mock.patch.object(kept, "_clone", written):
            store, look = kept.store(self.out), project_files.look(self.spec, True)
            store.keep(look, self.said.append)
            self.assertEqual((self.said, len(store.have)), ([], 3))
            for name in ("a.db", "a.db-wal"):
                self.assertEqual(Path(store.have[name, look.marks[name]]).read_text(), (self.root / "p" / name).read_text())
            kept._stores.clear()
            busy[0] = 1 << 30
            kept.store(self.out).keep(project_files.look(self.spec, True), self.said.append)
        self.assertEqual(self.said, ["NOTE ajx keeps no copy of 1 MB of your folder: a.db. Back it up if a command of the trial could change it."])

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

    def test_several_attempts_with_other_changes_have_one_line(self):
        self.sh("echo a > p/a; echo b > p/b; echo c > p/c")
        self.trial("echo x >> n; case $(wc -l < n | tr -d ' ') in 1) rm p/a;; 2) echo z2 > p/a; rm p/b;; 3) echo z3 > p/a; rm p/c;; esac", attempts=3)
        self.run_all()
        line, = self.lines()
        self.assertRegex(line, r"is gone now: c, b\. .*; ajx put-back .* for you to decide: a\. .* in `\S+/0`, `\S+/0`: take each from one place only \(the newest first; the last is from before the first loss\)\. ")
        self.put_back(line)
        self.assertEqual(self.sh("cat p/a p/b p/c").stdout, "z3\nb\nc\n")

    def test_reports_that_go_take_no_copy_with_them(self):
        self.sh("echo a > p/a")
        self.trial("rm -rf p/a trial/ajx-reports")   # git clean, for one
        self.run_all(["prepare", "execute"])
        self.assertIn("is gone now: a. ", self.lines()[0])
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

    def test_after_a_stop_in_the_copy_the_attempt_begins_anew(self):
        self.sh("echo a > p/a")
        self.trial("echo worked > seen")
        with open(self.root / "trial/trial.toml", "a") as handle:
            handle.write(f'[[setup]]\nrun = "echo setup >> {self.root}/seen-setup"\n[[teardown]]\nrun = "echo no > {self.root}/seen-teardown"\n')
        self.spec = specmod.load(str(self.root / "trial/trial.toml"))
        with mock.patch.object(kept, "stop_requested", return_value=True), self.assertRaises(KeyboardInterrupt):
            self.run_all()
        self.assertEqual(self.states()["a-r1"]["stages"], {})
        self.assertIn("before any command of prepare: the next `ajx run` begins it anew", self.said[-1])
        self.assertEqual(self.sh("ls").stdout.split(), ["p", "state", "trial", "work.sh"])
        self.run_all()
        self.assertEqual((self.lines(), self.stores(), self.sh("cat seen-setup seen seen-teardown").stdout), ([], [], "setup\nworked\nno\n"))

    def test_a_stop_tells_the_loss_of_each_attempt_at_once(self):
        self.sh("echo a > p/a")
        self.trial("rm p/a trial/trial.toml", attempts=2)
        run = runner.Run.stage_prepare

        def stopped(this):
            if this.run_id == "a-r2":
                raise KeyboardInterrupt
            run(this)
        with mock.patch.object(runner.Run, "stage_prepare", stopped), self.assertRaises(KeyboardInterrupt):
            self.run_all()
        said, again = self.said[-2:]
        self.assertRegex(said, "^a-r1: .* is gone now: a. ")
        self.assertEqual(again, f"`ajx status {self.out}` says this again. {self.root}/trial/trial.toml is gone too: `ajx run` goes on only when it is back.")

    def test_work_since_a_kill_is_what_comes_back(self):
        self.sh("echo a > p/a")
        self.trial("true", extra="")
        with open(self.root / "trial/trial.toml", "a") as handle:
            handle.write(f'[[teardown]]\nrun = "rm -r {self.root}/p/a {self.root}/p/new"\n')
        self.spec = specmod.load(str(self.root / "trial/trial.toml"))
        with mock.patch.object(project_files.Watch, "closes"):   # a kill: nobody looks again
            self.run_all(["prepare", "execute"])
        kept._stores.clear()
        self.sh("echo work > p/a; echo work > p/new")
        self.clean_up()
        self.assertRegex(self.lines()[0], r"a \(gone\)\. .* is gone now: a, new\. ")
        self.put_back(self.lines()[0])
        self.assertEqual(self.sh("cat p/a p/new").stdout, "work\nwork\n")
        self.assertRegex(self.lines()[0], r"for you to decide: a\. ")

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
        (self.root / "p/a").unlink()
        kept._stores.clear()   # another process
        self.assertRegex(self.lines()[0], "The next `ajx run` of this trial looks, and names what changed")
        self.clean_up()
        self.put_back(self.lines()[0])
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
            for gone_since in (Path(f"{other.dir}/runs/a-r1-0123abcd/gone"), kept_run / "gone"):   # the reports of the second are there
                gone_since.touch()
                os.utime(gone_since, (time.time() - days * 86400,) * 2)
        kept._stores.clear()
        kept.store(self.out)._begin(print)
        self.assertTrue(kept_run.is_dir() and not (kept_run / "gone").exists())   # its days have not begun
        self.assertFalse(os.path.exists(kept.Store(gone["out"] / "old").dir))
        self.assertTrue(os.path.exists(kept.Store(gone["out"] / "new").dir + "/runs/a-r1-0123abcd"))
        self.assertEqual((self.root / "mine/x").read_text(), "1\n")
        self.assertTrue((self.root / "state/ajx/kept/notes").is_dir() and (self.root / "state/ajx/kept/0123456789ab").is_dir())

    def gone(self):
        return "\n".join(project_files.lines(project_files.trial_on_record(self.out), []))

    def reports_trial(self, worker, attempts):
        self.trial(worker.replace("@", str(self.root / "trial/ajx-reports/p/t")), attempts)

    def run_reports(self):
        self.run_all(["prepare", "execute", "verify", "teardown", "render", "archive"])

    def test_what_is_printed_holds_at_any_time(self):
        # the person goes on with their work before they type it, and a repository that is away has nothing back
        self.sh("cd p; git init -q -b main .; git config user.name a; git config tag.gpgSign true; git config user.email a@example.com; echo one > a; git add a; git commit -qm x; echo S > a; git stash -q; echo GOOD > a; git add a; echo two > a")
        self.trial("cd p; git stash drop -q; git reset -q")
        self.run_all()
        record = self.states()["a-r1"]["project_folder"]
        said = kept.words([record])
        self.sh("mv p/.git g")
        away = kept.words([record])
        self.assertIn("the stash WIP on main", away)
        self.assertIn(f"its repository `{self.root}/p/.git` is not there now", away)
        self.assertNotIn("type `", away)
        self.sh("mv g p/.git; cd p; echo NEWER > a; git add a; echo later > a")
        typed = re.search(r"which writes over nothing, type `(.*?)`\. Then `(.*?)` shows", said)
        self.sh(typed[1])
        self.assertEqual(self.sh(f"cd p; git show :a; cat a; {typed[2]}").stdout, "NEWER\nlater\nGOOD\n")
        self.assertEqual(kept.words([record]), "")

    def test_a_staged_version_of_a_removed_worktree(self):
        # the tag is in the repository
        self.sh("rmdir p; mkdir m; cd m; git init -q -b main .; git config user.name a; git config user.email a@example.com; echo one > a; git add a; git commit -qm x; git worktree add -q -b w ../p; cd ../p; echo GOOD > a; git add a; echo two > a")
        self.trial("cd p; git reset -q")
        self.run_all()
        self.sh("git -C m worktree remove --force ../p")
        record = self.states()["a-r1"]["project_folder"]
        typed = re.search(r"which writes over nothing, type `(.*?)`\. Then `(.*?)` shows", kept.words([record]))
        self.assertEqual((self.sh(f"{typed[1]}; {typed[2]}").stdout, kept.words([record])), ("GOOD\n", ""))

    def test_the_checks_of_an_unfinished_attempt_come_back(self):
        # its reports were committed before the checks; then a tool puts these in the place of all
        self.reports_trial("[ -e n ] && { rm -rf @/runs/a-r1; cp -r old @/runs/a-r1; }; touch n", 2)

        def one(name, *stages):
            runner.run_matrix(self.spec, stages=list(stages), only_runs=[name], log=self.said.append)
        one("a-r1", "prepare", "execute")
        self.sh(f"cp -r {self.out}/runs/a-r1 old")
        one("a-r1", "verify")
        one("a-r2", "prepare", "execute")
        self.sh(f"grep -q succeeded {self.out}/runs/a-r1/verify.json && test -e {self.out}/runs/a-r1/teardown.json && grep -q '\"verify\"' {self.out}/runs/a-r1/state.json && test ! -e {self.out}/replaced/a-r1-*/verify.json")

    def test_a_pipe_is_not_copied(self):
        self.sh("mkdir a; mkfifo a/pipe")   # to another disk a folder is copied, and a pipe would wait for ever
        with self.assertRaises(OSError):
            kept._bring(str(self.root / "a"), str(self.root / "b"))

    def test_a_linked_folder_of_attempts(self):
        # what lies there is ajx's own by either way, and comes back through a link that was there before
        self.sh("mkdir -p p/data p/out; ln -s ../data p/out/runs; echo 1 > p/data/mine; mkdir p/data/exp-r1; echo 1 > p/data/exp-r1/mine")
        self.trial("[ -e n ] && rm -rf p/data/a-r1; touch n", 2, 'output_dir = "../p/out"')
        self.run_reports()
        for name in ("a-r1", "a-r2"):
            record = self.states()[name]["project_folder"]
            self.assertEqual((record["count"], kept.words([record])), (0, ""))
        self.sh("grep -q succeeded p/data/a-r1/verify.json && ! ls p/data/a-r2/workspace/data/a-r1 && test -e p/data/a-r2/workspace/data/mine && test -e p/data/a-r2/workspace/data/exp-r1/mine && test ! -e state/ajx/kept/*/reports")

    def test_a_note_in_a_kept_attempt_is_named(self):
        # of an attempt that is not archived ajx keeps only what it wrote itself
        self.assertEqual(tuple(kept_reports.STAGES), runner.STAGES)   # an attempt is known by them
        out = self.root / "p/out"
        self.trial(f"[ -e n ] && rm -rf {out}/runs; touch n", 2, 'output_dir = "../p/out"')
        stages = ["prepare", "execute", "verify", "teardown", "render"]
        runner.run_matrix(self.spec, stages=stages, only_runs=["a-r1"], log=self.said.append)
        self.sh(f"mkdir {out}/runs/a-r1/own; echo 1 > {out}/runs/a-r1/own/note")
        runner.run_matrix(self.spec, stages=stages, only_runs=["a-r2"], log=self.said.append)
        record = self.states()["a-r2"]["project_folder"]
        self.assertEqual((kept.words([record]), record["files"]), ("ajx has no earlier copy of out/runs/a-r1/own/note.", ["out/runs/a-r1/own (gone)"]))
        self.trial(f"mkdir -p {out}/replaced; mv {out}/runs/a-r1 {out}/replaced/a-r1-0a1b2c3d", 3, 'output_dir = "../p/out"')
        self.sh(f"echo 1 > {out}/runs/a-r1/note")
        runner.run_matrix(self.spec, stages=stages, only_runs=["a-r3"], log=self.said.append)
        self.assertEqual(kept.words([self.states()["a-r3"]["project_folder"]]), "")   # it is in replaced/

    def test_reports_that_a_later_attempt_deletes_come_back(self):
        self.reports_trial('[ -e n ] || { mkdir -p "$OLDPWD/s"; echo a > "$OLDPWD/s/a"; ln -s a "$OLDPWD/s/l"; chmod 555 "$OLDPWD/s"; }; '
                                  '[ -e n ] && { ls -lR @/runs/a-r1/workspace | awk \'{print $1, $5, $9}\' > before; chmod -R u+w @; rm -rf @; }; touch n', 2)
        self.run_reports()
        self.sh(f"ls -lR {self.out}/runs/a-r1/workspace | awk '{{print $1, $5, $9}}' | cmp - before && test -L {self.out}/runs/a-r1/workspace/s/l && test -e {self.out}/.gitignore "
                f"&& test -e {self.out}/task-prompt.md && test ! -e state/ajx/kept/*/reports")
        self.assertEqual((" ".join(self.said).count("NOTE reports of a-r1, a-r2 were gone: something deleted them"), self.gone()), (1, ""))
        self.assertIn("wrote there meanwhile can be lost", " ".join(self.said))
        self.clean_up()   # it is no copy of another attempt
        self.sh(f"chmod -R u+w {self.out}; rm -rf {self.out}/runs/a-r1")   # by the person, between two commands
        self.said.clear()
        self.run_all(["render"])
        self.assertEqual((" ".join(self.said).count("were gone"), self.gone()), (0, ""))
        self.sh(f"test ! -e {self.out}/runs/a-r1/verify.json")

    def test_other_reports_in_the_place_of_the_last_are_moved_aside(self):
        # `git checkout .` of reports that were committed, and made anew since
        self.reports_trial("[ -e n ] && { cp -r @/runs/a-r1 old; sed -i.b s/succeeded/failed/ old/verify.json; sed -i.b s/20[2-9][0-9]-/2009-/g old/state.json; rm -rf @/runs/a-r1; mv old @/runs/a-r1; }; touch n", 2)
        self.run_reports()
        self.run_reports()
        self.assertEqual("\n".join(self.said).count("NOTE other reports stood in the place of those of a-r1: "), 1)
        self.assertIn("can be back: ", self.gone())
        self.sh(f"grep -q succeeded {self.out}/runs/a-r1/verify.json && ! grep -q succeeded {self.out}/replaced/a-r1-*/verify.json && test ! -e state/ajx/kept/*/reports")

    def test_what_ajx_wrote_last_holds_until_the_end(self):
        # also right after the archive stage, and while the report of all attempts is made
        stages = ["prepare", "execute", "verify", "teardown", "render", "archive"]
        self.reports_trial("true", 2)
        self.run_reports()
        out = self.out
        self.sh(f"sed -i.b s/20[2-9][0-9]-/2009-/g {out}/runs/*/state.json {out}/*.json; sed -i.b s/succeeded/failed/ {out}/runs/*/verify.json; rm {out}/*.b {out}/runs/*/*.b; mv {out} old; mkdir -p {out}")
        comes = f"cd old; find . -type f | while read f; do mkdir -p '{out}'/$(dirname $f); rm -f '{out}'/$f; cp $f '{out}'/$f; done"

        def run(does):
            said = []

            def log(line):
                said.append(line)
                if line.endswith("[a-r2] stage archive: done"):
                    self.sh(does)
            for name in ("a-r1", "a-r2"):
                runner.run_matrix(self.spec, stages=stages, only_runs=[name], log=log)
            return "\n".join(said)
        said = run(comes)
        good = f"grep -q succeeded {out}/runs/a-r1/verify.json && grep -q succeeded {out}/runs/a-r2/verify.json && ! grep -q '\"2009-' {out}/input-files.json"
        self.sh(f"{good} {out}/matrix-plan.json && grep -q '\"2009-' {out}/replaced/*/input-files.json")
        self.assertIn("NOTE other files stood in the output folder: matrix-plan.json, input-files.json, index.html, matrix.json, matrix.md. ", said)
        self.sh(f"rm -rf {out}")
        run(f"rm -rf {out}/runs")
        self.sh(f"{good} && grep -A3 '\"archive\"' {out}/runs/a-r2/state.json | grep -q done")

        reports = kept_reports.Reports(out, self.said.append)
        reports.begin()
        reports.look()
        self.assertFalse(reports.again)
        self.sh(comes)
        self.assertIn("/reports/runs/a-r1", str(project_files.state_folder(out, "a-r1")))   # what `status` and the console show meanwhile
        self.sh(f"rm -r {out}/runs/a-r2")
        reports.keep("a-r2")   # the copy stays when nothing is there
        reports.end()
        self.assertTrue(reports.again)
        self.sh(f"{good} && test ! -e state/ajx/kept/*/reports")

    def test_whose_is_what_stands_there(self):
        # which page of another trial is the person's, and which record beside the attempts is an older one
        for name, mine in {"r/runs/a-r1/asks.md": False, "r/runs/a-r1/REVIEW.md": False, "r/runs/a-r1/workspace-notes.md": False, "r/task-prompt.md": True,
                           "r/ci-summary.md": True, "r/runs/a-r1/digest.narrator.md": True, "r/runs/a-r1/workspace.previous-1/x.md": True}.items():
            self.assertEqual(bool(kept_reports.NO_MARK.search(name)), mine, name)
        there, copy = str(self.root / "there"), str(self.root / "copy")
        Path(there).write_text('"2026-01-01T00:00:00Z"')
        Path(copy).write_text('"2026-01-02T00:00:00Z"')
        self.assertEqual((kept_reports.other("input-files.json", there, copy), kept_reports.other("input-files.json", copy, there)), (True, False))
        runner.util.wrote(there)
        self.assertFalse(kept_reports.other("input-files.json", there, copy))   # this process wrote it, whatever the clock said

    def test_notes_in_a_report_are_not_dropped(self):
        # a person writes in a page of a report that git tracks, and a command types `git checkout .`
        self.reports_trial("[ -e n ] && cp p1 p2 && mv p2 @/runs/a-r1/asks.md; touch n", 2)
        runner.run_matrix(self.spec, stages=["prepare", "execute", "verify", "teardown", "render", "archive"], only_runs=["a-r1"], log=self.said.append)
        runner.util.write_page(self.root / "p1", "asks")
        self.sh(f"cp p1 {self.out}/runs/a-r1/asks.md; echo my note >> {self.out}/runs/a-r1/asks.md")
        runner.run_matrix(self.spec, stages=["prepare", "execute", "verify", "teardown", "render", "archive"], only_runs=["a-r2"], log=self.said.append)
        said = "\n".join(self.said)
        self.assertEqual(said.count("NOTE asks.md of a-r1 changed after ajx had a copy"), 1, said)
        self.sh(f"grep -q 'my note' {self.out}/replaced/a-r1-*/asks.md")

    def test_a_secret_taken_out_of_a_report_stays_out(self):
        # Fault S16-1: a person takes it out while a later attempt works, or after a kill. What ajx wrote itself was laid beside the reports.
        stages = ["prepare", "execute", "verify", "teardown", "normalize", "render", "archive"]
        for how in ("at work", "older ajx", "killed"):
            with self.subTest(how):
                self.begin()
                self.reports_trial("[ -e n ] || echo river1234; touch n", 2)
                out = self.out
                clean = f"for f in $(grep -rl river1234 '{out}/runs/a-r1'); do sed -i.b s/river1234/x/ $f && rm $f.b; done"
                runner.run_matrix(self.spec, stages=stages, only_runs=["a-r1"], log=self.said.append)
                self.sh(f"grep -q river1234 {out}/runs/a-r1/digest.md && echo my note >> {out}/runs/a-r1/digest.narrator.md")
                if how == "older ajx":
                    state = json.loads((out / "runs/a-r1/state.json").read_text())
                    del state["pages"]
                    (out / "runs/a-r1/state.json").write_text(json.dumps(state))
                if how == "killed":
                    kept_reports.Reports(out, self.said.append).begin()   # an ajx that is killed now
                    self.sh(clean)
                    self.assertEqual(self.gone(), "")
                else:
                    self.reports_trial(clean, 2)
                self.said.clear()
                runner.run_matrix(self.spec, stages=stages, only_runs=["a-r2"], log=self.said.append)
                said = "\n".join(self.said)
                self.sh(f"grep -rl river1234 {out} state | grep -v /digest.narrator.md$ > left; ! grep . left")
                if how == "older ajx":
                    self.assertEqual(said.count("NOTE digest.md, digest.narrator.md of a-r1 changed after ajx had a copy. An older ajx made that attempt"), 1, said)
                else:
                    self.sh(f"grep -q 'my note' {out}/replaced/a-r1-*/digest.narrator.md")
                    self.assertEqual(said.count("NOTE digest.narrator.md of a-r1 changed after ajx had a copy: "), 1, said)

    def test_another_verdict_in_the_place_of_a_finished_attempt(self):
        # Fault CA16-1: while ajx still ran, git put another verdict in the place of a finished attempt's, and it was believed
        stages = ["prepare", "execute", "verify", "teardown", "normalize", "measure", "render", "archive"]
        for how in ("verify.json", "report.html", "copied verify.json", "all, newer"):
            with self.subTest(how):
                self.begin()
                self.reports_trial("true", 2)
                path, out = self.root / "trial/trial.toml", self.out
                path.write_text(path.read_text().replace('run = "true"', f"run = \"[ -e '{self.root}/good' ]\"", 1))
                self.spec = specmod.load(str(path))

                def work(name, does="true"):
                    (self.root / "work.sh").write_text(f"{does}\n")
                    self.said.clear()
                    runner.run_matrix(self.spec, stages=stages, only_runs=[name], log=self.said.append)
                    return "\n".join(self.said)
                self.sh("touch good")
                work("a-r1")
                self.sh(f"mv {out} old && rm good")
                work("a-r1")
                file, old = how.removeprefix("copied "), f"{self.root}/old"
                comes = f"rm {out}/runs/a-r1/{file}; cp {old}/runs/a-r1/{file} {out}/runs/a-r1/{file}"
                if file != how:
                    comes = f"cp {old}/runs/a-r1/{file} {out}/runs/a-r1/{file}"   # into the file that is there
                elif how == "all, newer":   # as `git pull` brings those of somebody else
                    self.sh("""sed -i.b 's/"20[2-9][0-9]-/"2098-/g' old/runs/a-r1/state.json old/*.json; sed -i.b 's#"output_dir": "#&/else#' old/matrix-plan.json; rm old/*.b old/runs/*/*.b""")
                    comes = f"rm -r {out}/runs/a-r1; cp -r {old}/runs/a-r1 {out}/runs/; for f in matrix-plan.json input-files.json; do rm {out}/$f; cp {old}/$f {out}; done"
                said = work("a-r2", comes)
                self.assertEqual(json.loads((out / "runs/a-r1/verify.json").read_text())["outcome"], "failed")
                self.assertEqual(said.count("NOTE other reports stood in the place of those of a-r1: "), 1, said)
                self.sh(f"! grep -q 'Verified success' {out}/runs/a-r1/report.html && ls {out}/replaced/a-r1-*/{'state.json' if how == 'all, newer' else file} && ! grep -q '\"2098-' {out}/*.json && test ! -e state/ajx/kept/*/reports")

    def test_words_below_the_checks_in_a_digest(self):
        # they are the person's, but not the verdict that `ajx report` wrote there anew
        from ajx.evidence import with_verification
        stages = ["prepare", "execute", "verify", "teardown", "normalize", "render", "archive"]

        def run(name):
            self.said.clear()
            runner.run_matrix(self.spec, stages=stages, only_runs=[name], log=self.said.append)
            return "\n".join(self.said)
        self.reports_trial("true", 3)
        run("a-r1")
        at = self.out / "runs/a-r1"
        self.sh(f"cp {at}/digest.md was && sed -i.b 's/\"exit_code\": 0/\"exit_code\": 3/; s/exit=0/exit=3/g' {at}/verify.json && rm {at}/*.b")
        was = (self.root / "was").read_text()
        fresh = with_verification(was, json.loads((at / "verify.json").read_text()), json.loads((at / "state.json").read_text()))
        self.assertNotEqual(fresh, was)
        (at / "digest.md").write_text(fresh)   # as `ajx report` writes it
        self.reports_trial("rm @/runs/a-r1/digest.md; cp was @/runs/a-r1/digest.md", 3)
        self.assertNotIn("digest.md", run("a-r2"))
        self.sh(f"sed -i.b 's/^Result: /flaky, see ticket 7: &/' {at}/digest.md && rm {at}/digest.md.b")
        said = run("a-r3")
        self.assertEqual(said.count("NOTE digest.md of a-r1 changed after ajx had a copy: "), 1, said)
        self.sh(f"grep -q 'see ticket 7' {self.out}/replaced/a-r1-*/digest.md")

    def test_words_in_a_page_without_a_mark_stay_when_ajx_writes_it_again(self):
        # fault H1000: asks.md was kept as asks.earlier.md, and these were written over without a word
        from ajx import render, reporter
        self.reports_trial("true", 1)
        self.run_all(["prepare", "execute", "verify", "teardown", "normalize", "measure", "render", "archive"])
        at = self.out / "runs/a-r1"

        def earlier(*stages):
            err = StringIO()
            with redirect_stderr(err):
                self.run_all(stages) if stages else render.run_report(at)
            names = sorted(path.name for path in at.glob("*.earlier*"))
            self.assertEqual(err.getvalue().count("is kept as"), len(names) - len(seen), err.getvalue())
            new = [name for name in names if name not in seen]
            seen.extend(new)
            return new
        seen = []
        self.assertEqual(earlier("normalize", "render"), [])
        pages = ("digest.md", "digest.narrator.md")
        for nth in "", "-2":
            self.sh("; ".join(f"echo my words{nth} >> {at}/{name}" for name in pages))
            self.assertEqual(earlier("normalize", "render"), [f"digest.earlier{nth}.md", f"digest.narrator.earlier{nth}.md"])
            self.sh(f"grep -c 'my words{nth}$' {at}/*.earlier{nth}.* && ! grep -l 'my words' " + " ".join(f"{at}/{name}" for name in pages))
        verdict = f"sed -i.b 's/exit=[0-9]/exit=%s/' {at}/verify.json; rm {at}/*.b"
        self.sh(f"sed -i.b 's/^Result: /flaky: &/' {at}/digest.md; " + verdict % 3)
        self.assertEqual(earlier(), ["digest.earlier-3.md"])   # `ajx report` with another verdict
        self.sh(verdict % 4)
        self.assertEqual(earlier(), [])
        self.sh(f"grep -q exit=4 {at}/digest.md && " + verdict % 5)
        self.assertEqual(earlier("normalize"), [])
        self.sh(f"sed -i.b '/^## Reporter/s/$/ my words/' {at}/digest.md; rm {at}/*.b")   # on the line that ajx looks for
        self.assertEqual((earlier(), earlier("normalize")), ([], ["digest.earlier-4.md"]))
        # fault H1016: with the line ends of Windows, or a lone CR, the words in the checks part were lost
        digest, was = at / "digest.md", (at / "digest.md").read_bytes()
        for end in b"\r\n", b"\r":
            digest.write_bytes(was.replace(b"\nResult: ", b"\nmy words\nResult: ").replace(b"\n", end))
            kept_as = digest.read_bytes()
            self.assertEqual((earlier(), digest.read_bytes()), ([], kept_as))
        digest.write_bytes(was)
        telemetry = json.loads((at / "telemetry.execute.json").read_text())
        (at / "telemetry.execute.json").write_text(json.dumps({**telemetry, "final_text": "done"}))
        self.assertEqual(earlier(), [])
        self.sh(f"echo my words >> {at}/final-message.txt")
        self.assertEqual((earlier(), (at / "final-message.txt").read_text()), (["final-message.earlier.txt"], "done\n"))
        journey, err = at / "journey.md", StringIO()
        journey.write_text("# told\n")
        reporter.write_errata(at, [{"journey_claim": "one", "evidence": "x"}])
        with open(journey, "a") as fh:
            fh.write("my words\n")
        with redirect_stderr(err):
            reporter.write_errata(at, [{"journey_claim": "two", "evidence": "x"}])
        self.sh(f"grep -q 'my words' {at}/journey.earlier.md && grep -q two {journey} && ! grep -q one {journey}")
        self.assertIn("ajx has no note that it wrote it", err.getvalue())

    def test_an_owed_cleanup_is_known_after_a_stop_and_git(self):
        # Fault SC16-2 and hunt 17: ajx has ended and a cleanup is owed. What stands in the folder counts, and the cleanup is named from the copy apart.
        self.reports_trial("true", 2)
        self.run_reports()
        out, path = self.out, self.out / "runs/a-r1/state.json"
        self.sh(f"cp -r {out} old; sed -i.b 's/\"20[2-9][0-9]-/\"2009-/g' old/runs/a-r1/state.json; rm old/runs/*/*.b")
        state = json.loads(path.read_text())
        state["stages"]["teardown"]["status"] = "interrupted"
        path.write_text(json.dumps(state))

        def ends(owed):
            reports = kept_reports.Reports(out, self.said.append)
            reports.owed = lambda name: owed and name == "a-r1"
            reports.begin()
            reports.end()   # a stop: ajx itself ended
        ends(True)
        ends(True)   # one copy of an attempt, not two
        self.sh("test $(ls -d state/ajx/kept/*/apart/*/runs/* | wc -l) = 1 && test ! -e state/ajx/kept/*/reports")
        self.assertEqual(project_files.apart_parts(out), [])   # the folder tells it itself
        for does in (f"rm -r {path.parent}; cp -r old/runs/a-r1 {out}/runs/", f"rm -r {path.parent}"):
            self.sh(does)
            self.assertEqual(len(project_files.apart_parts(out)), 1)
            project_files.question(out)
            self.assertNotIn("/kept/", str(project_files.state_folder(out, "a-r1")))
        ends(False)   # of what is in the folder nothing is owed; the copy apart stays
        self.sh(f"test -e state/ajx/kept/*/apart/*/runs/a-r1/state.json && test ! -e {path.parent}")
        kept_reports.drop_apart(state["run_token"])
        self.sh("test ! -e state/ajx/kept/*/apart")

    def puts_back(self):
        """What a question names for who wants the reports back."""
        said, problem = project_files.put_back_reports(kept_reports.place(self.out))
        self.assertTrue(said and not problem, (said, problem))
        self.said += said.split("\n")

    def test_what_a_person_did_since_is_meant_so(self):
        # between two runs, whatever ajx still has: after a kill, and while a cleanup is owed
        for how in ("killed", "owed"):
            with self.subTest(how):
                self.begin()
                self.reports_trial("echo river1234", 2)
                self.run_all(["prepare", "execute", "verify", "teardown", "normalize", "render", "archive"])
                out, at = self.out, self.out / "runs/a-r1"
                state = json.loads((at / "state.json").read_text())
                state["teardown"] = {"status": "failed"}
                (at / "state.json").write_text(json.dumps(state))
                self.sh(f"cp -r {at} old && sed -i.b 's/exit=0/exit=9/; s/river1234/y/' old/digest.md && rm old/*.b")

                def following():
                    reports = kept_reports.Reports(out, self.said.append)
                    reports.owed = lambda name: name == "a-r1"
                    reports.begin()
                    return reports
                reports = following()
                if how == "owed":
                    reports.end()
                    self.sh(f"rm {at}/execute.raw.jsonl; sed -i.b 's/\"succeeded\"/\"partial\"/' {at}/verify.json; rm {at}/*.b")   # because of what is in it
                self.sh(f"for f in $(grep -rl river1234 {at}); do sed -i.b s/river1234/x/ $f && rm $f.b; done; echo my words >> {at}/digest.md; echo mine > {at}/mine.txt")
                self.said.clear()
                reports = following()
                self.sh(f"rm {at}/mine.txt {at}/digest.md; cp old/digest.md {at}/; ! grep -rl river1234 {at} || exit 1")
                reports.end()
                self.sh(f"grep -q 'my words' {out}/replaced/a-r1-*/digest.md && grep -q mine {at}/mine.txt && rm -r {at}")
                project_files.question(out)
                self.sh(f"! grep -rl river1234 {out} | grep -v /a-r2")
                self.assertEqual("\n".join(self.said).count("NOTE "), 1, self.said)

    def test_a_page_of_an_attempt_that_is_not_archived_is_the_persons_too(self):
        # as after --keep-workspace: a change in it while ajx worked on another one was undone
        self.reports_trial("echo river1234", 2)
        self.run_all(["prepare", "execute", "verify", "teardown", "normalize", "render"])
        reports = kept_reports.Reports(self.out, self.said.append)
        reports.begin()
        at = self.out / "runs/a-r1"
        self.said.clear()
        self.sh(f"for f in $(grep -rl river1234 {at}); do sed -i.b s/river1234/x/ $f && rm $f.b; done; echo my words >> {at}/digest.md")
        reports.end()
        self.sh(f"! grep -rl river1234 {at} && grep -q 'my words' {at}/digest.md && test ! -e {self.out}/replaced")
        self.assertEqual(self.said, [])

    def test_an_attempt_that_comes_in_while_others_work_does_not_count(self):
        # Fault SC16-5: `git checkout .` in a run of some attempts put an old one of another cell there, and it counted as made from today's files
        self.reports_trial("true", 4)
        self.run_reports()
        out = self.out
        self.sh(f"cp -r {out}/runs old && rm -r {out}/runs/a-r2 {out}/runs/a-r3 {out}/runs/a-r4")
        self.reports_trial("cp -r old/a-r3 '@/runs/'", 4)
        self.said.clear()
        runner.run_matrix(self.spec, stages=["prepare", "execute", "verify", "teardown", "render", "archive"], only_runs=["a-r2"], log=self.said.append)
        said = "\n".join(self.said)
        self.sh(f"test -e {out}/runs/a-r1/state.json && test -e {out}/runs/a-r2/state.json && test ! -e {out}/runs/a-r3 && ls {out}/replaced/a-r3-*/state.json")
        self.assertEqual((said.count("NOTE a-r3 came into the output folder while ajx worked"), said.count("NOTE other")), (1, 0), said)

    def test_a_gitignore_alone_is_no_attempt_that_began(self):
        # fault H976: it counted as one that began and lost its state
        self.reports_trial("echo x >> n", 2)
        self.run_reports()
        self.sh(f"rm -rf {self.out}/runs/a-r2/*; echo '*' > {self.out}/runs/a-r2/.gitignore")
        self.assertEqual(runner.given.marks_lost(self.spec), "")
        self.run_reports()
        self.sh(f"test $(grep -c x n) = 3 && test -e {self.out}/runs/a-r2/verify.json && rm {self.out}/runs/a-r2/state.json")
        with self.assertRaisesRegex(specmod.SpecError, "a-r2: state.json is missing"):
            self.run_reports()
        self.sh("test $(grep -c x n) = 3")

    def test_other_reports_in_the_place_of_an_attempt_at_work(self):
        # The same in each stage: what it reads and what stays is its own
        stages = ["prepare", "execute", "verify", "teardown", "normalize", "render", "archive"]
        for stage in ("worker", "check", "cleanup"):
            with self.subTest(stage):
                self.begin()

                def comes(of):   # as git does it: new files, the old ones go
                    return f"[ ! -e '{self.root}/old' ] || [ {of} != {stage} ] || tar -C '{self.root}/old' -cf - . | tar -C '@/runs' -xUf -"
                self.reports_trial(f"echo from worker $(cat '{self.root}/n'); " + comes("worker"), 2)
                path = self.root / "trial/trial.toml"
                path.write_text(path.read_text().replace('run = "true"', f"run = \"{comes('check')}; [ $(cat '{self.root}/n') = 1 ]\"", 1).replace("@", str(self.out)) + f"\n[[teardown]]\nrun = \"{comes('cleanup')}; true\"\n".replace("@", str(self.out)))
                self.spec = specmod.load(str(path))
                self.sh("echo 1 > n")
                self.run_all(stages)
                self.sh(f"sed -i.b s/20[2-9][0-9]-/2009-/g {self.out}/runs/*/state.json && rm {self.out}/runs/*/*.b && mv {self.out}/runs old && rm -rf trial/ajx-reports && echo 2 > n")
                self.said.clear()
                self.run_all(stages)
                said = "\n".join(self.said)
                self.assertEqual((said.count("NOTE other files stood in the place of those of a-r"), said.count("NOTE a folder of a-r2 came back before that attempt began")), (2, 1), said)
                for name in ("a-r1", "a-r2"):
                    at = self.out / "runs" / name
                    self.assertEqual(json.loads((at / "verify.json").read_text())["outcome"], "failed")
                    self.sh(f"grep -q 'from worker 2' {at}/execute.raw.jsonl && ! grep -q 'from worker 1' {at}/events.jsonl {at}/digest.md && grep -q 'from worker 1' {self.out}/replaced/{name}-*/execute.raw.jsonl")
                self.sh("test ! -e state/ajx/kept/*/reports")

    def test_other_reports_written_into_those_of_an_attempt_at_work(self):
        # `cp -r` of a backup writes into the files that are there
        self.reports_trial("true", 1)
        path = self.root / "trial/trial.toml"
        path.write_text(path.read_text().replace('run = "true"', f"run = \"[ ! -e '{self.root}/old' ]\"", 1)
                        + f"\n[[teardown]]\nrun = \"[ ! -e '{self.root}/old' ] || cp -R '{self.root}/old/.' '{self.out}/runs/'\"\n")
        self.spec = specmod.load(str(path))
        self.run_reports()
        self.sh(f"mv {self.out}/runs old")
        self.said.clear()
        self.run_reports()
        said = "\n".join(self.said)
        self.assertEqual(json.loads((self.out / "runs/a-r1/verify.json").read_text())["outcome"], "failed", said)
        self.assertEqual(said.count("NOTE other files stood in the place of those of a-r1"), 1, said)
        self.sh(f"grep -q '\"succeeded\"' {self.out}/replaced/a-r1-*/verify.json")

    def test_other_reports_in_the_place_of_an_attempt_that_a_kill_cut(self):
        self.reports_trial("echo x >> starts", 1)
        self.run_reports()
        self.sh(f"sed -i.b s/20[2-9][0-9]-/2009-/g {self.out}/runs/a-r1/state.json; mv {self.out}/runs old")
        self.run_all(["prepare", "execute"])
        kept_reports.Reports(self.out, self.said.append).begin()
        kept.store(self.out).finish()
        self.sh(f"tar -C old -cf - . | tar -C {self.out}/runs -xUf - ; echo made-up > {self.out}/runs/a-r1/auth.json")
        self.said.clear()
        self.puts_back()
        self.run_all(["verify", "teardown", "render", "archive"])
        self.sh(f"grep -c x starts | grep -x 2 && ! grep -q 2009- {self.out}/runs/a-r1/state.json && grep -q 2009- {self.out}/replaced/a-r1-*/state.json && test ! -e {self.out}/replaced/a-r1-*/auth.json")
        said = "\n".join(self.said)
        self.assertEqual((said.count("NOTE other files stood in the place of those of a-r1"), said.count("were gone")), (1, 0), said)

    def test_reports_without_a_copy_are_told_as_lost(self):
        self.reports_trial("[ -e n ] && rm -rf @/runs/a-r1 state; touch n", 2)
        self.run_reports()
        self.assertEqual(self.gone(), "")   # the run said it, once
        runner.run_matrix(self.spec, stages=["prepare", "execute", "verify", "teardown", "render", "archive"], only_runs=["a-r1"], log=self.said.append)   # it is made again, and then the person removes it
        self.sh(f"rm -rf {self.out}/runs/a-r1")
        self.assertEqual(self.gone(), "")

    def test_reports_that_a_killed_run_still_has(self):
        self.reports_trial("true", 1)
        self.run_reports()

        def kill(then):
            kept_reports.Reports(self.out, self.said.append).begin()
            kept.store(self.out).finish()
            self.sh(then)
        kill("true")
        project_files.question(self.out)   # nothing is missing
        kill(f"mkdir else; rm -rf {self.out}/runs/a-r1; ln -s ../../../../../else {self.out}/runs/a-r1")
        self.assertTrue(self.gone().startswith(f"a-r1: reports of it are gone from `{self.out}`: "), self.gone())
        self.assertTrue(project_files.put_back_reports(kept_reports.place(self.out))[1])
        self.assertEqual(os.listdir(self.root / "else"), [])   # no link is followed
        self.sh(f"rm {self.out}/runs/a-r1; mv trial/trial.toml aside")
        with self.assertRaisesRegex(specmod.SpecError, "trial file not found"):
            specmod.load(self.root / "trial/trial.toml")
        self.sh("mv aside trial/trial.toml")
        with self.assertRaisesRegex(specmod.SpecError, "reports of it are gone"):
            runner.run_matrix(self.spec, log=self.said.append)
        self.puts_back()
        self.run_all(["render"])
        said = "\n".join(self.said)
        self.assertEqual((self.gone(), said.count("stage execute: running")), ("", 1), said)
        self.sh("test ! -e state/ajx/kept/*/reports")

    def test_reports_that_cannot_come_back_stay_in_the_store(self):
        self.reports_trial("[ -e n ] && { rm -rf @/runs/a-r1; echo mine > @/runs/a-r1; }; touch n", 2)
        for stopped in (False, True):
            with self.subTest(stopped=stopped):
                self.sh(f"rm -rf n {self.out}")
                self.said.clear()

                def log(line):
                    self.said.append(line)
                    if stopped and line.endswith("[a-r2] stage execute: done"):
                        raise KeyboardInterrupt
                try:
                    runner.run_matrix(self.spec, stages=["prepare", "execute", "verify", "teardown", "render", "archive"], log=log)
                except KeyboardInterrupt:
                    self.assertTrue(stopped)
                says = f"a-r1: reports of it are gone from `{self.out}`: "
                self.assertTrue(self.gone().startswith(says), self.gone())
                self.assertEqual(says in "\n".join(self.said), stopped)
                self.assertEqual(self.sh(f"cat {self.out}/runs/a-r1").stdout, "mine\n")
                with self.assertRaisesRegex(specmod.SpecError, "reports of it are gone"):
                    runner.run_matrix(self.spec, log=self.said.append)
                self.assertTrue(project_files.put_back_reports(kept_reports.place(self.out))[1])   # something stands in its place
                self.sh(f"rm {self.out}/runs/a-r1")
                self.puts_back()
                self.clean_up()
                self.spec = specmod.load(str(self.root / "trial/trial.toml"))
                self.sh(f"test -e {self.out}/runs/a-r1/verify.json")
                self.assertEqual(self.gone(), "")

    def test_output_of_an_unfinished_attempt_comes_back(self):
        self.reports_trial("echo from the worker $$; echo x >> starts; rm -rf @/runs", 2)   # each worker deletes what it prints itself
        path = self.root / "trial/trial.toml"
        path.write_text(path.read_text().replace('run = "true"', f"run = \"! grep -rl 'made-up-sign-i[n]' '{self.root}/state' && rm -rf '{self.out}/runs'\"", 1))
        self.spec = specmod.load(str(path))
        self.run_all(["prepare", "execute"])
        self.sh(f"cat {self.out}/runs/*/execute.raw.jsonl | tee all | grep -c 'from the worker' | grep -x 2")
        for name in ("auth.json", "harness-config/auth.json", "extract.reporter/config/auth.json", "host-environment/.env"):   # only what ajx wrote itself gets a second name
            self.sh(f"mkdir -p $(dirname {self.out}/runs/a-r1/{name}); echo made-up-sign-in > {self.out}/runs/a-r1/{name}")
        self.said.clear()
        self.run_all(["verify", "teardown", "render", "archive"])
        self.sh(f"cat {self.out}/runs/*/execute.raw.jsonl | cmp - all && grep -c x starts | grep -x 2 && test ! -e state/ajx/kept/*/reports")
        self.assertEqual(json.loads((self.out / "runs/a-r1/verify.json").read_text())["outcome"], "succeeded")
        self.assertEqual(("\n".join(self.said).count("NOTE reports of a-r1, a-r2 were gone"), self.gone()), (1, ""), self.said)

    def test_the_verdict_of_an_unfinished_attempt_comes_back(self):
        self.reports_trial("true", 2)
        path = self.root / "trial/trial.toml"   # the first attempt fails, and the check of the second deletes that
        path.write_text(path.read_text().replace('run = "true"', f"run = \"[ -e '{self.root}/n' ] && rm -rf '{self.out}/runs' || {{ touch '{self.root}/n'; exit 1; }}\"", 1))
        self.spec = specmod.load(str(path))
        self.run_all(["prepare", "execute", "verify", "teardown"])   # not archived, as with --keep-workspace
        self.assertEqual([json.loads((self.out / f"runs/{name}/verify.json").read_text())["outcome"] for name in ("a-r1", "a-r2")], ["failed", "succeeded"])

    def test_a_gitignore_is_never_taken_for_another_report(self):
        # `git checkout` puts older reports back, with the .gitignore that a person changed: that one is nobody's to move, and what is moved stays out of git
        for store in "", "; rm -rf state; touch state":   # or nobody can write there, so there are no second names
            with self.subTest(store):
                self.begin()
                self.reports_trial("true", 3)
                path, out = self.root / "trial/trial.toml", self.root / "trial/reports"
                path.write_text(path.read_text().replace("[trial]\n", '[trial]\noutput_dir = "reports"\n', 1)
                                + f"\n[[teardown]]\nrun = \"[ ! -e '{self.root}/old' ] || tar -C '{self.root}/old' -cf - . | tar -C '{out}/runs' -xUf -; rm -rf '{self.root}/old'\"\n")
                self.sh(f"git init -q trial; mkdir {out}")
                self.spec = specmod.load(str(path))
                self.run_reports()
                self.sh(f"for i in 1 2 3; do echo '# theirs' >> {out}/runs/a-r$i/.gitignore; done; sed -i.b s/20[2-9][0-9]-/2009-/g {out}/runs/*/state.json; rm {out}/runs/*/*.b; mv {out}/runs old; "
                        f"rm -rf old/a-r3/[a-z]*; rm -rf {out}; mkdir {out}{store}")
                self.said.clear()
                self.run_reports()
                self.sh(f"grep -c theirs {out}/runs/*/.gitignore | grep -c ':1$' | grep -Fx 3 && test ! -e {out}/replaced/.gitignore && test -e {out}/replaced/a-r1-*/state.json && test -e {out}/replaced/a-r1-*/.gitignore && ! grep theirs {out}/replaced/a-r1-*/.gitignore")
                self.sh("! git -C trial add -An . | grep reports/r")
                said = "\n".join(self.said)
                self.assertEqual((said.count("NOTE a folder of a-r2 came back"), said.count("a folder of a-r3")), (1, 0), said)

    def test_reports_that_come_back_stay_out_of_git(self):
        # `reports` was there before, so each attempt has a .gitignore of its own; the person changed that of the first
        self.reports_trial("true", 2)
        path, out = self.root / "trial/trial.toml", self.root / "trial/reports"
        path.write_text(path.read_text().replace("[trial]\n", '[trial]\noutput_dir = "reports"\n', 1)
                        + f"\n[[teardown]]\nrun = \"echo '# mine' >> '{out}/runs/a-r1/.gitignore'; rm -rf '{out}'\"\n[[teardown]]\nrun = \"ls -A '{out}'/runs/* >> '{self.root}/seen'\"\n")
        out.mkdir()
        self.spec = specmod.load(str(path))
        self.out, given_back, link = out, [], os.link

        def links(source, target, **more):
            link(source, target, **more)
            if str(target).startswith(f"{out}/runs/"):
                given_back.append(str(target)[len(f"{out}/runs/"):])
        with mock.patch.object(os, "link", links):
            self.run_reports()
        self.assertEqual((self.root / "seen").read_text().split("\n")[0], ".gitignore")   # before the first record
        for name in ("a-r1", "a-r2"):
            self.assertEqual(next(at for at in given_back if at.startswith(name)), f"{name}/.gitignore")
            self.assertTrue((out / "runs" / name / ".gitignore").read_text().startswith("# ajx made this file"))
        self.assertTrue((out / "runs/a-r1/.gitignore").read_text().endswith("# mine\n"))
        self.assertFalse((out / ".gitignore").exists())
        self.sh(f"rm -rf {out} seen state; mkdir {out}; touch state")   # nobody can write there, so there are no second names
        self.run_reports()
        self.sh(f"head -1 seen | grep -Fx .gitignore && test -e {out}/runs/a-r2/.gitignore")

    def test_the_second_name_of_the_state_knows_of_the_cleanup_that_began(self):
        # After a kill in the cleanup and a deletion this copy comes back: without the cleanup in it the checks would judge what the cleanup left.
        self.reports_trial("true", 1)
        path = self.root / "trial/trial.toml"
        path.write_text(path.read_text() + f"\n[[teardown]]\nrun = \"cp '{self.root}'/state/ajx/kept/*/reports/runs/a-r1/state.json '{self.root}/seen'\"\n")
        self.spec = specmod.load(str(path))
        self.run_all(["prepare", "execute", "verify", "teardown"])
        self.assertEqual(json.loads((self.root / "seen").read_text())["teardown"]["status"], "unfinished")

    def test_second_names_of_an_attempt_that_is_not_finished(self):
        """A look alone lets nothing go that the next run needs, and what comes back never says more than the checks did."""
        self.reports_trial("true", 1)
        path = self.root / "trial/trial.toml"
        path.write_text(path.read_text().replace('run = "true"', f"run = \"[ ! -e '{self.root}/bad' ]\"", 1)
                        + f"\n[[teardown]]\nrun = \"rm -rf '{self.root}/seen'; cp -r '{self.root}'/state/ajx/kept/*/reports '{self.root}/seen'\"\n")
        self.spec = specmod.load(str(path))
        self.sh("touch bad")
        self.run_all(["prepare", "execute", "verify", "teardown"])
        self.assertEqual(json.loads((self.root / "seen/runs/a-r1/verify.json").read_text())["outcome"], "failed")
        self.sh(f"test -s seen/matrix-plan.json && test -s seen/input-files.json && test -s seen/task-prompt.md && test -s seen/runs/a-r1/project-files "
                f"&& test ! -e {self.out}/runs/a-r1/project-files && test ! -e state/ajx/kept/*/reports")
        kept_reports.Reports(self.out, self.said.append).begin()
        kept.store(self.out).finish()
        self.sh(f"rm {self.out}/matrix-plan.json")
        with self.assertRaisesRegex(specmod.SpecError, "matrix-plan.json: it is gone from"):
            project_files.question(self.out)
        self.puts_back()
        self.sh(f"test -s {self.out}/matrix-plan.json && test -e state/ajx/kept/*/reports")

    def test_what_was_taken_out_while_ajx_worked_stays_said(self):
        # A person takes a secret out while ajx works, and ajx puts its own file back. That stays said until the person deletes the record.
        # What a command deletes with all the rest is no cut
        for cut, want in (("true", ""), ("sed s/river1234/x/ execute.raw.jsonl > n && mv n execute.raw.jsonl", ": execute.raw.jsonl of a-r1. "), ("rm execute.raw.jsonl", ": execute.raw.jsonl of a-r1. "),
                          ("rm -r ../a-r1", " more of a-r1. "), ("rm -r ../../../t", "")):
            with self.subTest(cut):
                self.begin()
                self.reports_trial("echo river1234", 1)
                cut = f"cd '{self.out}/runs/a-r1' && {cut}"
                (self.root / "cut.sh").write_text(cut)
                path = self.root / "trial/trial.toml"
                path.write_text(path.read_text().replace('run = "true"', f"run = 'sh {self.root}/cut.sh'"))
                self.spec = specmod.load(str(path))
                self.run_all(["prepare", "execute", "verify", "teardown", "normalize", "render", "archive"])
                self.assertEqual(self.gone() == "", want == "", self.gone())
                self.assertIn(want, self.gone())
                record = self.out / "cut-again.json"
                self.assertEqual(kept_reports.cut_again.text(self.out, True) == "", cut.endswith("true"))   # what is handed on
                if want:
                    self.sh(f"grep -q river1234 {self.out}/runs/a-r1/execute.raw.jsonl && ! grep river1234 {record}")
                    reports = kept_reports.Reports(self.out, self.said.append)
                    self.sh(f"mv {self.out}/runs/a-r1 aside")   # the attempt is elsewhere for one run, and a command of that run deletes the record
                    reports.begin()
                    self.sh(f"rm {record}")
                    reports.end()
                    self.sh(f"mv aside {self.out}/runs/a-r1")
                    self.assertIn(want, self.gone())
                    record.unlink()   # as the line says, when the person is done
                    self.assertEqual(self.gone(), "")

    def test_output_without_a_copy_is_told(self):
        self.reports_trial("rm -rf @/runs state", 1)
        self.run_reports()
        self.assertTrue(self.gone().startswith(f"a-r1: what its worker printed is gone from `{self.out}/runs/a-r1`"), self.gone())

    def test_a_cleanup_that_deletes_the_reports_of_its_own_attempt(self):
        for more, want in (("", "1/1 ajx checks passed; c"), ("state", "the results of its checks are gone: something deleted them")):   # state: ajx's own copies too
            with self.subTest(more):
                self.begin()
                self.reports_trial("true", 1)
                path = self.root / "trial/trial.toml"
                path.write_text(path.read_text() + f"\n[[teardown]]\nrun = \"cd '{self.root}' && rm -rf '{self.out}/runs' {more}\"\n")
                self.spec = specmod.load(str(path))
                self.run_all(["prepare", "execute", "verify", "teardown", "normalize", "measure", "render"])
                self.assertEqual(json.loads((self.out / "runs/a-r1/run.json").read_text())["verification_scope"], want)
                self.assertEqual("harness" in json.loads((self.out / "runs/a-r1/environment.json").read_text()), not more)
                self.assertEqual(self.gone() == "", not more)

    def test_an_unfinished_attempt_that_a_killed_run_still_has(self):
        self.reports_trial("echo x >> starts", 1)
        self.run_all(["prepare", "execute"])
        kept_reports.Reports(self.out, self.said.append).begin()
        kept.store(self.out).finish()
        self.sh(f"rm -rf {self.out}/runs/a-r1")
        self.assertTrue(self.gone().startswith("a-r1: reports of it are gone from"), self.gone())
        self.assertNotIn("/kept/", str(project_files.state_folder(self.out, "a-r1")))   # of an attempt that is not there nothing counts
        self.puts_back()
        self.run_all(["verify", "teardown", "render", "archive"])
        self.sh(f"grep -c x starts | grep -x 1 && test -e {self.out}/runs/a-r1/execute.raw.jsonl")
        self.assertEqual(self.gone(), "")

    def test_the_old_copy_stays_until_the_new_one_is_whole(self):
        # another attempt's command deletes the reports in the moment in which ajx renews its copy of them
        self.reports_trial("true", 2)
        self.run_all(["prepare", "execute", "verify", "teardown"])
        reports = kept_reports.Reports(self.out, self.said.append)
        reports.begin()
        self.sh(f"rm -rf {self.out}/runs/a-r1 {self.out}/runs/a-r2/verify.json")
        reports.keep("a-r1")
        reports.keep("a-r2")
        self.assertEqual(reports.end(), (["a-r1", "a-r2"], {}))
        self.sh(f"test -s {self.out}/runs/a-r1/verify.json && test -s {self.out}/runs/a-r2/verify.json && test ! -e state/ajx/kept/*/reports")

    def test_a_finished_attempt_keeps_its_first_copy(self):
        self.reports_trial("true", 2)
        self.run_reports()
        reports = kept_reports.Reports(self.out, self.said.append)
        for name in ("extract.reporter/config", "host-environment"):   # a killed ajx left a copy of a sign-in there
            self.sh(f"mkdir -p {self.out}/runs/a-r2/{name}; echo x > {self.out}/runs/a-r2/{name}/auth.json")
        reports.begin()
        self.sh(f'test -z "$(find state -name auth.json)" && rm -rf {self.out}/runs/a-r2/extract.reporter {self.out}/runs/a-r2/host-environment')
        self.sh(f"rm -rf {self.out}/runs/a-r1 {self.out}/runs/a-r2/verify.json")
        reports.keep("a-r1")   # its turn comes in the plan, and nothing is to do for it
        reports.keep("a-r2")
        self.assertEqual(reports.end(), (["a-r1", "a-r2"], {}))
        kept.store(self.out).finish()
        self.sh(f"test -s {self.out}/runs/a-r1/verify.json && test -s {self.out}/runs/a-r2/verify.json && test ! -e state/ajx/kept/*/reports "
                f"&& test ! -e {self.out}/runs/a-r2/extract.reporter && test ! -e {self.out}/runs/a-r2/host-environment")

    def test_a_report_file_that_cannot_come_back_is_told(self):
        self.reports_trial('[ -e n ] && { chmod -R u+w @/runs/a-r1; rm -rf @/runs/a-r1/verify.json @/runs/a-r1/workspace; echo mine > @/runs/a-r1/workspace; }; '
                           'mkdir -p "$OLDPWD/s"; echo a > "$OLDPWD/s/a"; touch n', 2)
        self.run_reports()
        self.assertTrue(self.gone().startswith(f"a-r1: reports of it are gone from `{self.out}`: "), self.gone())
        self.sh(f"rm {self.out}/runs/a-r1/workspace")
        self.puts_back()
        self.run_all(["render"])
        self.sh(f"test -s {self.out}/runs/a-r1/verify.json && test -e {self.out}/runs/a-r1/workspace/s/a")
        self.assertEqual(self.gone(), "")

    def test_a_report_file_that_a_later_attempt_deletes_comes_back(self):
        self.reports_trial("[ -e n ] && rm @/runs/a-r1/verify.json; touch n", 2)
        self.run_reports()
        self.sh(f"test -s {self.out}/runs/a-r1/verify.json")
        self.assertEqual("\n".join(self.said).count("NOTE reports of a-r1 were gone"), 1)

    def test_a_trial_file_that_is_gone_has_a_way_back(self):
        self.sh("echo a > p/a")
        self.trial("rm -f p/a p/t.toml")
        self.sh("cp trial/trial.toml p/t.toml")
        self.run_reports()
        with self.assertRaisesRegex(specmod.SpecError, "ajx kept what is gone now: a, t.toml. This brings it back"):
            specmod.load(self.root / "p/t.toml")
        with self.assertRaises(specmod.SpecError) as raised:
            specmod.load(self.root / "p/other.toml")
        self.assertEqual(str(raised.exception), f"trial file not found: {self.root}/p/other.toml")

    def test_what_is_too_large_is_said_and_a_store_that_cannot_be_is_said_once(self):
        self.sh("head -c 3000000 /dev/zero > p/big; echo s > p/small; mkdir p/.git; echo x > p/.git/HEAD; head -c 2000000 /dev/zero > p/.git/pack")
        self.trial("echo b > p/big; echo b > p/small", attempts=2)
        with mock.patch.object(kept, "LIMIT", 1000000), mock.patch.object(kept._Copy, "_clone", return_value=False):
            self.run_all()
        notes = [line for line in self.said if line.startswith("NOTE ajx keeps")]
        self.assertEqual(notes, ["NOTE ajx keeps no copy of 5 MB of your folder: big, .git. Back them up if a command of the trial could change them."])
        self.assertRegex(self.lines()[0], r"decide: small\. .*ajx has no earlier copy of big\.$")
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

    def test_a_part_of_a_repository_that_went_meanwhile_stays_in_the_store(self):
        git = "git -c user.name=a -c user.email=a@example.com"
        self.sh(f"mkdir s; for d in s p; do (cd $d; git init -q .; echo a > a; git add -A; {git} commit -qm x); done; cd p; git -c protocol.file.allow=always submodule --quiet add ../s sub; "
                f"mkdir -p .git/modules/sub/lfs/objects; echo 1 > .git/modules/sub/lfs/objects/k; git checkout -qb side; {git} commit -qm y --allow-empty; git checkout -q -; git pack-refs --all")
        self.trial("rm -r p/.git/modules/sub/lfs p/.git/packed-refs")
        self.run_all()
        folder = re.search("ajx put-back ([^`]*)", self.lines()[0])[1]
        self.sh("cd p; rm -rf .git/modules/sub; git reflog expire --expire=now --all; git prune --expire=now")
        said, problem = kept.put_back(folder)
        self.assertIn("for you to decide: .git/modules/sub/lfs/objects/k, .git/packed-refs.", said)
        self.assertFalse(problem or os.path.lexists(self.root / "p/.git/modules/sub") or os.path.lexists(self.root / "p/.git/packed-refs"))

    def test_a_deleted_branch_comes_back_with_the_printed_command(self):
        git = "git -c user.name=a -c user.email=a@example.com"
        self.sh(f"cd p; git init -q .; echo a > a; git add -A; {git} commit -qm x; for b in 'f;x' g; do git checkout -qb $b; {git} commit -qm $b --allow-empty; git checkout -q -; done; echo b > a; {git} stash -qm \"it's\"")
        ids = self.sh("cd p; git rev-parse 'f;x' g stash@{0}").stdout
        self.trial("cd p; git branch -qD 'f;x' g; git branch g; git stash drop -q; git reflog expire --expire=now --all; echo n > n")
        self.run_all()
        said = self.lines()[0]
        self.sh(re.search("over nothing, type `(.*?)`[.]", said)[1])
        self.assertEqual(self.sh("cd p; git rev-parse 'f;x' g-before-* stash@{0} 2>&1 || git for-each-ref --format='%(objectname)' refs/heads/f* refs/heads/g-* refs/stash").stdout.split()[-3:], ids.split())
        self.assertNotIn("Deleted", self.lines()[0])
        self.sh("cd p; git stash drop -q; git branch -qD 'f;x'; git reflog expire --expire=now --all; git gc -q --prune=now")   # git cleans the commits up
        self.assertIn("the stash ", self.lines()[0])
        self.sh(re.search("over nothing, type `(.*?)`[.]", self.lines()[0])[1])
        self.assertEqual(self.sh("cd p; git rev-parse 'f;x'").stdout, ids.splitlines(True)[0])
        self.assertNotIn("Deleted", self.lines()[0])
        self.sh("cd p; git branch -qD 'f;x'")
        self.sh(f"rm -r {re.search('from there, delete `([^`]*)`', said)[1]}")   # how it ends for who wants it so
        self.assertNotIn("Deleted", self.lines()[0])

    def test_a_name_is_no_option(self):
        git = "git -c user.name=a -c user.email=a@example.com"
        self.sh(f"cd p; git init -q .; echo a > a; git add -A; {git} commit -qm x; {git} commit -qm own --allow-empty; git update-ref refs/heads/-M HEAD; git reset -q --hard HEAD~1; echo b > a; echo n > n; {git} stash -qu")
        self.trial("cd p; git update-ref -d refs/heads/-M; git stash pop -q; echo more >> a; git reflog expire --expire=now --all")
        self.run_all()
        said, branch = self.lines()[0], self.sh("git -C p symbolic-ref HEAD").stdout
        self.assertIn("the stash", said)
        self.sh(re.search("over nothing, type `(.*?)`[.]", said)[1])
        self.assertEqual(self.sh("git -C p symbolic-ref HEAD").stdout, branch)
        self.sh("git -C p rev-parse refs/heads/-M")

    def test_a_popped_stash_is_named_while_a_copy_could_take_it_out(self):
        git = "git -c user.name=a -c user.email=a@example.com"
        self.sh(f"cd p; git init -q .; echo a > a; git add -A; {git} commit -qm x; for i in 1 2 3 4; do echo $i > s; {git} stash -qu; done; echo mine >> a; echo n > n; {git} stash -qu; git log -g --format=%H refs/stash > ../ids")
        self.trial("cd p; git stash pop -q; git stash clear")
        self.run_all()
        record = self.states()["a-r1"]["project_folder"]

        def bring_back():
            said = kept.words([record])
            self.assertIn("the stash", said)
            self.sh(re.search("over nothing, type `(.*?)`[.]", said)[1] + "; git -C p log -g --format=%H refs/stash | cmp - ids")   # in their order
        self.sh("echo more >> p/a; git -C p gc -q --prune=now")   # also when git cleaned it up since
        bring_back()
        self.sh(f"git -C p stash clear; cp {record['kept'][0]}/0/a p/a; rm p/n")   # copied back first
        bring_back()
        self.assertEqual(kept.words([record]), "")
        self.sh("git -C p stash pop -q")   # the line on a is there again, so this one is too
        self.assertRegex(kept.words([record]), "the stash .*decide: a[.]")

    def test_a_stash_is_named_with_the_copy_of_another_attempt(self):
        for at in ("", "w/"):   # w: a worktree in the project
            with self.subTest(at):
                self.begin()
                self.stash_of_another_attempt(at)

    def stash_of_another_attempt(self, at):
        git = "git -c user.name=a -c user.email=a@example.com"
        self.sh(f"cd p; git init -q .; echo a > a; git add -A; {git} commit -qm x; git worktree add -q -b w w; cd ./{at}; echo mine >> a; {git} stash -q")
        self.trial(f"cd p/{at}; echo x >> '{self.root}/n'; case $(wc -l < '{self.root}/n' | tr -d ' ') in 1) rm a;; 2) git stash pop -q;; 3) echo more >> a;; esac", 3)
        self.run_all()
        for attempt in ("a-r1", "a-r3"):   # the file is gone in the first, the stash in the second
            self.assertRegex(kept.words([self.states()[attempt]["project_folder"]]), f"the stash .*you copy an earlier .*decide: {at}a[.]")

    def test_what_is_gone_from_a_repository_without_a_copy_is_said(self):
        self.sh("cd p; echo 1 > a; for r in .git .git/modules/s; do mkdir -p $r/objects $r/refs; for f in HEAD objects/x refs/x; do echo x > $r/$f; done; done; "
                "mkdir -p .git/lfs/objects; head -c 2000 /dev/zero > .git/lfs/objects/x")
        self.trial("rm -rf p/a p/.git/lfs p/.git/modules")
        with mock.patch.object(kept, "LIMIT", 1000), mock.patch.object(kept, "_clone", lambda *a: 95):
            self.run_all()
        said, problem = kept.put_back(re.search("ajx put-back ([^`]*)", self.lines()[0])[1])
        self.assertIn("Gone, and ajx has no copy: .git/lfs, .git/modules/s. What an install or a build made, it makes again.\nAll that ajx kept is back.", said)
        self.assertEqual(problem, "")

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
        self.assertEqual(set(self.states()["a-r1"]["project_folder"]), {"since", "dev", "ino", "born", "count", "files", "quiet", "until"})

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
