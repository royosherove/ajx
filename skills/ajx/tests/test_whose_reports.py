"""Reports of ajx are known by what is in the folder (Go: internal/spec/whose_reports_test.go)."""

import json
import os
import subprocess
import tempfile
import time
import unittest
from datetime import datetime, timezone
from pathlib import Path

import _guard  # noqa: F401, E402  (no test starts a real agent program)

from ajx import inputfiles, project_files
from ajx import spec as specmod


def laid_out(root, files):
    for name, text in files.items():
        (root / name).parent.mkdir(parents=True, exist_ok=True)
        (root / name).write_text(text)


def git(repo, *args):
    subprocess.run(["git", "-C", repo, *args], check=True, capture_output=True)


class WhoseReportsTests(unittest.TestCase):
    def setUp(self):
        tmp = tempfile.TemporaryDirectory()
        self.addCleanup(tmp.cleanup)
        self.top = Path(tmp.name).resolve()
        self.repo = self.top / "repo"

    def test_whose_reports(self):
        top, repo = self.top, self.repo
        text = (Path(__file__).parent / "fixtures/whose_reports.json").read_text()
        for name, path in (("$REPO", "repo"), ("$OLD", "before"), ("$ELSE", "else")):
            text = text.replace(name, f"{top}/{path}")
        scene = json.loads(text)
        laid_out(repo, {**scene["files"], "trials/x/trial.toml": ""})
        laid_out(top / "else", scene["elsewhere"])
        (repo / "to-old").symlink_to(top / "else")
        (repo / "to-own").symlink_to(top / "own")
        git(repo, "init", "-q")
        git(repo, "add", "-f", ".")
        git(repo, "rm", "-q", "--cached", "-r", *scene["untracked"])
        spec = {"path": f"{repo}/trials/x/trial.toml", "task": {"fixture_dir": str(repo)}, "cells": [],
                "trial": {"output_dir": f"{repo}/trials/x/ajx-reports/p/x", "workspace_root": f"{top}/ws", "order_seed": 0, "repetitions": 1}}
        leave_out = specmod.fixture_leaves_out(spec)
        for name, want in sorted(scene["left_out"].items()):   # a folder before what is in it, as a copy goes
            with self.subTest(name):
                self.assertEqual(bool(leave_out(str((repo / name).parent), [os.path.basename(name)])), want)
        first, second = specmod.left_out_notes(spec)
        self.assertIn(f" Not in it: {inputfiles.listing(scene['named'])}. ", first)
        self.assertIn(specmod._ONLY_TRACKED, first)
        self.assertIn(f"can read them: {scene['old']}. ", second)
        marks = project_files.look(spec).marks
        self.assertIn("example/verify.json", marks)
        self.assertIn("cleaned/own.txt", marks)
        self.assertIn("old-runs/a-r1/state.json", marks)
        laid_out(repo, {"chosen/runs/a-r1/state.json": '{"stages": {"archive": {}}}'})
        # The task is about these reports: the trial lies elsewhere and names the folder itself.
        chosen = {**spec, "path": f"{top}/t/trial.toml", "task": {"fixture_dir": f"{repo}/chosen"}}
        self.assertEqual(specmod.fixture_leaves_out(chosen)(f"{repo}/chosen/runs", ["a-r1"]), [])

    def test_an_update_of_ajx_changes_no_starting_files(self):
        """An older ajx took the reports of another trial for starting files. That they are left out now, or the person's folder is
        not, is no change of theirs."""
        top, repo = self.top, self.repo
        laid_out(repo, {"a.txt": "a", "old/runs/a-r1/state.json": '{"stages": {"archive": {}}}', "old/runs/exp/own.csv": "own", "old/runs/a-r1/x": "x", "b/matrix-plan.json": json.dumps({"trial_file": f"{repo}/t.toml"}), "b/runs/exp-r1/run.json": "{}"})
        git(repo, "init", "-q")
        git(repo, "add", "-f", "old/runs/exp", "b/runs/exp-r1")
        laid_out(top, {"t/trial.toml": "", "out/runs/a-r1/state.json": "{}"})
        spec = {"path": f"{top}/t/trial.toml", "task": {"fixture_dir": str(repo)}, "cells": [], "reporter": {"harness": "claude-code"}, "sha256": "",
                "trial": {"output_dir": f"{top}/out", "workspace_root": f"{top}/ws", "order_seed": 0, "repetitions": 1}}

        def changed(at, **more):
            (top / "out" / inputfiles.INPUTS_FILE).write_text(json.dumps({
                "recorded_at": datetime.fromtimestamp(at, timezone.utc).strftime("%Y-%m-%dT%H:%M:%S.000Z"), "ajx_files": [], **more,
                "files": {"trial": {}, "fixture": {
                    "a.txt": "ca978112ca1bbdcafac231b39a23dc4da786eff8147c4e72b9807785afee48bb 1", "old/runs/a-r1/state.json": "x", "old/runs/exp/other": "x", "old/runs/a-r1/x": "2d711642b726b04401627ca9fbac32f5c8530fb1903cc4db02258717921a4881 1"}}}))
            return inputfiles.check(spec).changed
        other, own = changed(time.time() + 60)   # the reports and exp-r1 are no change, the person's own files are
        self.assertIn("old/runs/exp/other (gone", other)
        self.assertIn("old/runs/exp/own.csv (new", own)
        self.assertEqual(len(changed(time.time() + 60, reports_by="content")), 4)   # with a record of this ajx each change counts
        self.assertTrue(any("own.csv (new" in name for name in changed(time.time() - 3600)))


if __name__ == "__main__":
    unittest.main()
