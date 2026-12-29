"""A trial that lives inside its own fixture (`ajx init trials/x --fixture .`): every workspace holds the
person's files once, never ajx's own folders, and a fixture that cannot be copied is refused before anything
is made. Offline: a harness that starts nothing."""

import json
import os
import shutil
import subprocess
import sys
import tempfile
import unittest
from pathlib import Path
from unittest import mock

HERE = Path(__file__).resolve().parent
sys.path.insert(0, str(HERE.parent / "lib"))

import _testenv  # noqa: F401, E402  (own HOME, TMPDIR and sign-in variables; no real agent program)
from ajx import plugins, project_files, runner, spec as specmod, util  # noqa: E402
from ajx.base import Harness  # noqa: E402

PERSON_FILES = ["ajx-reports/mine.txt", "src/a.txt", "src/runs/mine.txt", "trials/x/task-prompt.md", "trials/x/trial.toml"]
LOOP = (("packages/a/node_modules/b", "../../b"), ("packages/b/node_modules/c", "../../c"),
        ("packages/c/node_modules/a", "../../a"))


@plugins.register("harness", "fixture-copy-idle")
class Idle(Harness):
    plugin_name = "fixture-copy-idle"
    binary = "true"
    clean_supported = True


class FixtureCopyTests(unittest.TestCase):
    def setUp(self):
        tmp = tempfile.TemporaryDirectory()
        self.addCleanup(tmp.cleanup)
        self.repo = Path(tmp.name).resolve() / "repo"
        self.trial = self.repo / "trials" / "x" / "trial.toml"
        for name, text in {"src/a.txt": "a\n", "ajx-reports/mine.txt": "mine\n", "src/runs/mine.txt": "mine\n",
                           "trials/x/plugins/__pycache__/p.pyc": "cache\n",
                           "trials/x/.ajx-console/server.json": "{}\n", "trials/x/task-prompt.md": "x\n"}.items():
            (self.repo / name).parent.mkdir(parents=True, exist_ok=True)
            (self.repo / name).write_text(text)
        self.out = self.trial.parent / "ajx-reports" / "p" / "t"
        self.elsewhere = str(Path(tmp.name).resolve() / "ws")

    def load(self, workspace_root, repetitions=1, extra=""):
        self.trial.write_text(
            f'[trial]\nid = "t"\nproduct = "p"\nworkspace_root = "{workspace_root}"\nrepetitions = {repetitions}\n{extra}'
            '[task]\nprompt_file = "task-prompt.md"\nfixture_dir = "../.."\n'
            '[[cells]]\nid = "f"\nharness = "fixture-copy-idle"\n')
        return specmod.load(self.trial)

    def workspaces(self):
        return {run.name: sorted(str(p.relative_to(run / "workspace")) for p in (run / "workspace").rglob("*") if p.is_file())
                for run in sorted((self.out / "runs").iterdir())}

    def links(self, links):
        for name, target in links:
            (self.repo / name).parent.mkdir(parents=True, exist_ok=True)
            (self.repo / name).symlink_to(target)

    def test_every_attempt_starts_from_the_fixture_alone(self):
        # A second run adds attempts beside the archived ones.
        for repetitions in (2, 4):
            runner.run_matrix(self.load(self.elsewhere, repetitions), stages=["prepare", "teardown", "release", "archive"],
                              synthesize=False, log=lambda _: None)
            self.assertEqual(self.workspaces(), {f"f-r{n}": PERSON_FILES for n in range(1, repetitions + 1)})

    def test_a_link_to_an_earlier_attempt_is_left_out_and_the_persons_link_is_followed(self):
        data = Path(self.elsewhere) / "data"
        data.mkdir(parents=True)
        (data / "d.txt").write_text("d\n")
        self.links((("last-runs", "trials/x/ajx-reports/p/t/runs"), ("data", str(data))))
        for repetitions in (1, 2):
            runner.run_matrix(self.load(self.elsewhere, repetitions), stages=["prepare", "teardown", "release", "archive"],
                              synthesize=False, log=lambda _: None)
        self.assertEqual(self.workspaces()["f-r2"], sorted(PERSON_FILES + ["data/d.txt"]))

    def test_other_trials_of_the_same_repo_are_left_out(self):
        # Their output is known by its plan file, a console's state folder by its name; an output folder
        # kept as data (its trial is elsewhere) is the person's and is copied.
        def plan(folder, trial):
            (self.repo / folder / "runs").mkdir(parents=True)
            (self.repo / folder / "matrix-plan.json").write_text(json.dumps({"trial_file": trial}))
        plan("trials/other/ajx-reports/p/other", str(self.repo / "trials/other/trial.toml"))
        plan("ci-out/build-1", str(self.trial))
        plan("docs/example-report", "/somewhere/else/trial.toml")
        (self.repo / "trials/other/.ajx-console").mkdir()
        (self.repo / "trials/other/.ajx-console/server.json").write_text("{}\n")
        (self.repo / "all-workspaces").symlink_to(self.elsewhere)   # the workspace root itself, by a link
        # Links into the middle of ajx's folders are left out; a pipe or a relative path is not ajx's plan.
        self.links((("links/runs", "../trials/other/ajx-reports/p/other/runs"),
                    ("links/key.json", "../trials/other/.ajx-console/server.json"),
                    ("links/ci-runs", "../ci-out/build-1/runs")))
        (self.repo / "pipes").mkdir()
        os.mkfifo(self.repo / "pipes" / "matrix-plan.json")
        plan("docs/relative-report", "trials/x/trial.toml")
        (self.repo / "docs/nan-report").mkdir()
        (self.repo / "docs/nan-report/matrix-plan.json").write_text('{"trial_file": "%s", "x": NaN}' % self.trial)
        leave_out = specmod.fixture_filter(self.load(self.elsewhere))
        self.assertEqual(leave_out(str(self.repo / "links"), ["runs", "key.json", "ci-runs"]), ["runs", "key.json", "ci-runs"])
        self.assertEqual(leave_out(str(self.repo / "docs"), ["example-report", "relative-report", "nan-report"]), [])
        shutil.rmtree(self.repo / "pipes")   # the copy itself cannot read a pipe, as before
        runner.run_matrix(self.load(self.elsewhere), stages=["prepare", "teardown", "release", "archive"],
                          synthesize=False, log=lambda _: None)
        self.assertEqual(self.workspaces()["f-r1"], sorted(PERSON_FILES + [
            "docs/example-report/matrix-plan.json", "docs/relative-report/matrix-plan.json",
            "docs/nan-report/matrix-plan.json"]))

    def test_only_files_and_folders_are_copied(self):
        os.mkfifo(self.repo / "a-pipe")
        self.links((("odd/null", "/dev/null"), ("odd/way", "../a-pipe")))
        (self.repo / "sub").mkdir(exist_ok=True)
        (self.repo / "sub/.git").write_text("gitdir: /\n")   # no repository: its folder would be the whole disk
        runner.run_matrix(self.load(self.elsewhere), stages=["prepare", "teardown", "release", "archive"], synthesize=False, log=lambda _: None)
        self.assertEqual(specmod.left_out_notes(self.load(self.elsewhere)), [
            "the workspace gets a copy of files and folders only, so these of your starting files are not in it: a-pipe (a named pipe), odd/null (a device), odd/way (a named pipe)"])
        self.assertEqual(self.workspaces()["f-r1"], PERSON_FILES)

    def test_the_files_of_a_folder_that_ajx_writes_to(self):
        """The output folder can be the project's own reports/: what git tracks there is in the workspace, what ajx wrote is not, and
        the rest is named. (Go: internal/spec/shared_folder_test.go.)"""
        def plan(trial, out):
            return json.dumps({"trial_file": f"{self.repo}/{trial}", "output_dir": f"{self.repo}/{out}"})
        for name, text in {"reports/template.html": "t", "reports/css/a.css": "c", "reports/note.md": "n", "reports/run.log": "[10:00:00] [a-r1] stage prepare: running", "reports/app.log": "[ci] stage one", "reports/index.earlier-2.html": "<small>Agent Journey Experience</small>", "reports/ci-summary.earlier-2.md": "## AJX: ✅ passed\nmine", "reports/ci-doctor.earlier.txt": "go 1.27.5 (ajx 1.2.3)\nmine", "reports/u/junit.xml": '<testsuite errors="0" name="ajx.x.runs">', "reports/kept.md": "k",
                           "reports/junit.xml": "<testsuites/>", "reports/ci-summary.md": "mine", "reports/ci-result.json": '{"decision": "passed","tool": {"name":"ajx"}}', "reports/synthesis/a.md": "s", "reports/hw/synthesis/synthesize.tcl": "own", "reports/u/verify.json": '{"checks_with_auth_errors": "own"}',
                           "reports/synthesis/clusters.json": '{"reporter": {"timed_out": 1}}', "reports/synthesis/synthesize.stderr.txt": "ajx",
                           "reports/matrix-plan.json": plan("trials/x/trial.toml", "reports"), "reports/matrix.md": "# AJX matrix: x\r\n\r\nTask prompt sha256 `",
                           "reports/runs/a-r1/state.json": '{"stages": {"archive": {}}}', "reports/runs/a-r1/report.html": "ajx", "reports/runs/b-r1/report.html": "<title>demo: product asks</title>",
                           "reports/input-files.json": '{"recorded_at": "2026-12-28T00:00:00Z", "ajx_files": [], "files": {"fixture": {"reports/template.html": "x", "reports/css/a.css": "x", "reports/latest/a.css": "x", "reports/junit.xml": "x", "reports/synthesis/a.md": "x", "reports/hw/synthesis/synthesize.tcl": "x", "reports/u/verify.json": "x", "reports/kept.md": "x"}}}',
                           "reports/late.md": "a note on the first attempt", "reports/aside/a-r1-old/state.json": '{"stages": {"archive": {}}}', "reports/aside/a-r1-old/report.html": "ajx",
                           "reports/aside/a-r1-old/run.json": "{}", "reports/aside/a-r1-old/workspace/x": "ajx", "t4/trial.toml": '[trial]\noutput_dir = "../results"\n',
                           "results/own.txt": "o", "results/notes-r1/.gitignore": "*.tmp", "results/notes-r1/x.txt": "x", "results/share/issue.md": "ajx", "results/replaced/a-r1-0a1b2c3d/verify.json": "ajx",
                           "results/input-files.json": '{"recorded_at": "2026-12-28T00:00:00Z", "ajx_files": ["../results/share/issue.md"], "files": {}}', "results/matrix-plan.json": plan("t4/trial.toml", "before"), "results/runs/a-r1/state.json": '{"stages": {"archive": {}}}',
                           "trials/x/ajx-reports/p/old/matrix-plan.json": plan("trials/x/trial.toml", "trials/x/ajx-reports/p/old"), "trials/x/ajx-reports/mine.txt": "m",
                           "shared/data.csv": "d", "shared/matrix-plan.json": plan("t2/trial.toml", "shared"), "shared/runs/a-r1/state.json": '{"stages": {"archive": {}}}',
                           "docs/moved/matrix-plan.json": plan("gone/trial.toml", "gone/ajx-reports/p/x"), "docs/moved/runs/a-r1/state.json": "{}",
                           "docs/loose/matrix-plan.json": plan("gone/trial.toml", "gone/ajx-reports/p/y"),
                           "t3/trial.toml": "", "t3/ajx-reports/p/x/matrix-plan.json": plan("t2/trial.toml", "t2/ajx-reports/p/x")}.items():
            (self.repo / name).parent.mkdir(parents=True, exist_ok=True)
            (self.repo / name).write_text(text)
        self.links((("page.html", "reports/template.html"), ("last.html", "reports/runs/a-r1/report.html"), ("reports/latest", "css")))
        os.utime(self.repo / "reports/app.log", (0, 0))   # else this command can be printing there
        for args in ("init -q", "add -f .", "rm -q --cached -r reports/note.md reports/run.log reports/app.log reports/kept.md reports/ci-summary.md docs/loose"):
            subprocess.run(["git", "-C", self.repo, *args.split()], check=True)
        spec = self.load(self.elsewhere, extra=f'output_dir = "{self.repo}/reports"\n')
        leave_out = specmod.fixture_leaves_out(spec)
        for name, want in (("src/a.txt", False), ("page.html", False), ("last.html", True), ("reports", False), ("reports/template.html", False), ("reports/css", False), ("reports/latest", False),
                           ("reports/css/a.css", False), ("reports/note.md", True), ("reports/index.earlier-2.html", True), ("reports/ci-summary.earlier-2.md", True), ("reports/ci-doctor.earlier.txt", True), ("reports/u/junit.xml", True), ("reports/kept.md", False), ("reports/junit.xml", False), ("reports/ci-summary.md", True), ("reports/ci-result.json", True), ("reports/synthesis", False),
                           ("reports/synthesis/a.md", False), ("reports/hw/synthesis/synthesize.tcl", False), ("reports/u/verify.json", False), ("reports/synthesis/clusters.json", True), ("reports/synthesis/synthesize.stderr.txt", True), ("reports/matrix-plan.json", True), ("reports/matrix.md", True), ("reports/runs", True),
                           ("reports/runs/a-r1/state.json", True), ("reports/runs/b-r1", True), ("reports/late.md", True), ("reports/aside", True), ("results", False), ("results/own.txt", False), ("results/notes-r1", False), ("results/notes-r1/x.txt", False), ("results/share", True), ("results/replaced", True), ("results/runs", True), ("trials/x/ajx-reports", True), ("trials/x/ajx-reports/mine.txt", True),
                           ("shared", False), ("shared/data.csv", False), ("shared/matrix-plan.json", True), ("shared/runs", True),
                           ("docs/moved", False), ("docs/moved/runs/a-r1/state.json", False), ("docs/loose", True), ("t3/ajx-reports/p/x", True)):
            with self.subTest(name):
                self.assertEqual(bool(leave_out(str((self.repo / name).parent), [os.path.basename(name)])), want)
        self.assertEqual(specmod.left_out_notes(spec), [
            "where ajx writes or wrote reports, the workspace gets only those of your files that git tracked before the first attempt. Not in it: docs/loose/, reports/app.log, reports/ci-summary.md, reports/late.md, reports/note.md. "
            "If the task or a check needs one, put it into another folder, or before the first attempt type `git add -f` for it" + specmod._ONLY_TRACKED,
            f"git tracks these reports of earlier attempts, so the workspace gets them and the worker can read them: docs/moved/. If it must not, move them out of {self.repo}"])
        (self.repo / "reports/input-files.json").write_text('{"recorded_at": "2026-12-28T00:00:00Z", "ajx_files": [], "files": {"trial": {"task-prompt.md": "x"}, "fixture": null}}')
        self.assertEqual(specmod.fixture_leaves_out(spec)(str(self.repo / "reports"), ["template.html"]), [])   # too many files to write down
        marks = project_files.look(spec).marks
        self.assertIn("reports/template.html", marks)
        self.assertNotIn("reports/matrix.md", marks)
        self.assertNotIn("reports/synthesis/clusters.json", marks)
        self.assertIn("reports/synthesis/a.md", marks)
        self.assertIn("reports/junit.xml", marks)

    def test_a_file_that_grows_is_copied_as_it_was(self):
        with open(self.repo / "log", "w+b", buffering=0) as log:
            log.write(b"x" * 10)
            real = os.fstat
            with mock.patch.object(util.os, "fstat", lambda fd: (real(fd), log.write(b"y" * 10))[0]):
                util.copy_file(self.repo / "log", self.repo / "copy")
        self.assertEqual((self.repo / "copy").read_bytes(), b"x" * 10)

    def test_links_inside_a_fixture_under_ajx_named_folders_are_kept(self):
        # The folders above the fixture never decide what a link inside it means.
        top = self.repo.parent / "top"
        fixture = top / ".ajx-console" / "data"
        (fixture / "sub").mkdir(parents=True)
        (fixture / "sub" / "f.txt").write_text("f\n")
        (fixture / "link").symlink_to("sub")
        (fixture / "flink").symlink_to("sub/f.txt")
        (top / "matrix-plan.json").write_text(json.dumps({"trial_file": str(fixture / "trial.toml")}))
        leave_out = specmod.fixture_filter({"path": str(fixture / "trial.toml"), "task": {"fixture_dir": str(fixture)},
                                            "trial": {"output_dir": str(top), "workspace_root": self.elsewhere}})
        self.assertEqual(leave_out(str(fixture), ["link", "flink", "sub"]), [])

    def test_a_link_that_leads_back_is_refused_before_anything_is_made(self):
        self.links(LOOP)
        spec = self.load(self.elsewhere)
        with self.assertRaisesRegex(specmod.SpecError, r"^task\.fixture_dir has a link that leads back to a folder "
                                    r"that holds it: packages/a/node_modules/b/node_modules/c/node_modules/a in "):
            runner.run_matrix(spec, synthesize=False, log=lambda _: None)
        self.assertFalse((self.trial.parent / "ajx-reports").exists())
        self.assertFalse(Path(self.elsewhere).exists())
        specmod.fixture_filter({**spec, "task": {"fixture_dir": None}})  # no fixture, nothing to walk

    def test_a_fixture_that_is_one_of_ajx_folders_is_refused_with_the_setting_to_change(self):
        for label, root, extra, want in (
                ("output", self.elsewhere, f'output_dir = "{self.repo}"\n', "set trial.output_dir to another folder"),
                ("workspaces", str(self.repo), "", "set trial.workspace_root to another folder")):
            with self.subTest(label), self.assertRaisesRegex(specmod.SpecError, want + "$"):
                self.load(root, extra=extra)
        # The temp folder is this process's, not the trial's: the file loads, a command that copies refuses.
        with mock.patch.dict(os.environ, {"TMPDIR": str(self.repo)}):
            spec = self.load(self.elsewhere)
            with self.assertRaisesRegex(specmod.SpecError, "set TMPDIR to another folder"):
                runner.run_matrix(spec, synthesize=False, log=lambda _: None)
        self.assertFalse((self.trial.parent / "ajx-reports").exists())

    def test_environment_fixture_check_skips_what_the_copy_leaves_out(self):
        # An archived workspace may hold links; they are not part of the fixture any more.
        (self.out / "runs" / "old" / "workspace").mkdir(parents=True)
        (self.out / "runs" / "old" / "workspace" / "link").symlink_to("nowhere")
        spec = self.load(self.elsewhere)
        leave_out = specmod.fixture_filter(spec)
        self.assertEqual(leave_out(str(self.trial.parent), ["ajx-reports", ".ajx-console", "trial.toml"]),
                         ["ajx-reports", ".ajx-console"])
        self.assertEqual(leave_out(str(self.repo), ["ajx-reports", "src", "trials"]), [])


if __name__ == "__main__":
    unittest.main()
