"""`ajx run --stages X` starts X and nothing else, and the commands ajx prints as advice work as typed. The model
calls are counted with a recording stand-in for `claude`."""

import json
import os
import re
import shutil
import subprocess
import sys
import tempfile
import unittest
from pathlib import Path

import _testenv  # noqa: F401  (own HOME, TMPDIR and sign-in variables; no real agent program)
from ajx import runner, spec as specmod
from ajx.util import read_json

HERE = Path(__file__).resolve().parent
AJX = HERE.parent / "bin" / "ajx"


class NamedStagesTest(unittest.TestCase):
    """Cells a, b and c, one attempt each. The preflight fails while the file `block` exists."""

    def make(self, profile=False):
        tmp = tempfile.TemporaryDirectory()
        self.addCleanup(tmp.cleanup)
        self.tmp = Path(tmp.name).resolve()
        self.bin = self.tmp / "bin"
        self.bin.mkdir()
        shutil.copy(HERE / "fixtures" / "recording-claude", self.bin / "claude")
        (self.bin / "claude").chmod(0o755)
        self.record, self.block, self.out = self.tmp / "calls.log", self.tmp / "block", self.tmp / "out"
        path = f"{self.bin}{os.pathsep}{os.environ['PATH']}"
        self.env = {**os.environ, "PATH": path, "AJX_FAKE_REC": str(self.record)}
        self.trial = self.tmp / "trial.toml"
        (self.tmp / "task-prompt.md").write_text("say hi\n")
        text = f'''[trial]
id = "t"
product = "p"
workspace_root = "{self.tmp / "ws"}"
output_dir = "{self.out}"
timeout_seconds = 60
narrate_timeout_seconds = 60
[task]
prompt_file = "task-prompt.md"
[[preflight]]
name = "service"
run = "test ! -f {self.block}"
[[verify]]
name = "true"
run = "true"
[reporter]
harness = "claude-code"
'''
        within = ""
        if profile:
            text += (f'[auth.key]\ntype = "env"\nisolates_config = true\nenv = {{ ANTHROPIC_API_KEY = "stand-in" }}\n'
                     f'[environments.dev]\nbackend = "local"\n[env]\nPATH = "{path}"\nAJX_FAKE_REC = "{self.record}"\n')
            within = 'environment = "dev"\nauth = "key"\n'
        for cell in "abc":
            text += f'[[cells]]\nid = "{cell}"\nharness = "claude-code"\n{within}'
        self.trial.write_text(text)

    def test_the_preflight_mark_of_an_older_prepare_counts_for_nothing(self):
        """v1.2.3 keeps the mark, gives the attempt a new token and runs [[setup]]: that is not run a second time."""
        state = {"preflight_made": True, "setup_started": True, "teardown": {"status": "ok"}, "run_token": "a", "prepare_token": "a"}
        self.assertTrue(runner._preflight_gone(state))
        state["run_token"] = "b"
        self.assertFalse(runner._preflight_gone(state))
        self.assertTrue(runner.setup_may_have_run({"setup": [{}]}, state))

    def test_a_failed_preflight_is_cleaned_up_under_its_own_token(self):
        """Before the attempt is prepared again with another token. One that only looks starts no [[teardown]]."""
        make, look = 'touch "ROOT/made/$AJX_RUN_TOKEN"', "test ! -f ROOT/block"
        for name, (preflight, cleaned) in {   # the teardowns after each run
                "it makes something": (f"{make}; {look}", [1, 2]), "a script of it does": ('sh "$AJX_TRIAL_DIR/pre.sh"', [1, 2]),
                "behind a variable": ('D="$AJX_TRIAL_DIR"; sh "$D/pre.sh"', [1, 2]),
                "an earlier one made it": (f"{make}'\n[[preflight]]\nrun = '{look}", [1, 2]), "it only looks": (look, [0, 1]),
                "its cleanup fails once": (make + "; " + look + " || { touch ROOT/stuck; false; }", [0, 1, 2]),
                "the one that makes is later": (f"{look}'\n[[preflight]]\nrun = '{make}", [0, 1])}.items():
            with self.subTest(name):
                self.make()
                (self.tmp / "made").mkdir()
                (self.tmp / "pre.sh").write_text(f"{make}; {look}\n".replace("ROOT", str(self.tmp)))
                text = self.trial.read_text()
                start, end = text.index("[[preflight]]"), text.index("[[verify]]")
                self.trial.write_text(text[:start] + f"""[[preflight]]
run = '{preflight}'
[[teardown]]
run = 'if test -f ROOT/stuck; then exit 1; fi; rm -f "ROOT/made/$AJX_RUN_TOKEN"; echo x >> ROOT/cleaned'
""".replace("ROOT", str(self.tmp)) + text[end:])
                self.block.touch()
                for i, count in enumerate(cleaned):
                    res = self.run_cli("--runs", "a-r1")
                    did, left = self.tmp / "cleaned", list((self.tmp / "made").iterdir())
                    self.assertEqual(did.read_text().count("x") if did.exists() else 0, count, res.stdout + res.stderr)
                    self.assertEqual(bool(left), len(cleaned) == 3 and i == 0, res.stdout)
                    confirmed = (read_json(self.out / "runs" / "a-r1" / "state.json").get("teardown") or {}).get("status") == "ok"
                    self.assertFalse(left and confirmed)
                    self.assertEqual("a-r1: its worker does not start yet" in self.cli("status", self.trial).stdout, bool(left))
                    self.assertEqual(self.status("a-r1", "execute"), "done" if i == len(cleaned) - 1 else None, res.stdout)
                    (self.tmp / "stuck").unlink(missing_ok=True)
                    self.block.unlink(missing_ok=True)

    def test_what_a_failed_preflight_of_an_older_ajx_made_is_cleaned_up_first(self):
        """v1.2.3 forgot its token when it prepared the attempt again. It is on record until then."""
        makes, looks = "mkdir made-$AJX_RUN_TOKEN", "test -f ready"
        self.make()
        text = self.trial.read_text()
        start, end = text.index("[[preflight]]"), text.index("[[verify]]")
        run_dir = self.out / "runs" / "a-r1"
        run_dir.mkdir(parents=True)
        for name, (prepare, ran, now, cleaned, owed) in {   # cleaned: when a [[teardown]] ended well
                "preflight a failed": ("error", makes, makes, 0, True), "preflight a failed, another command by now": ("error", makes, looks, 0, True),
                "cut": ("interrupted", "", makes, 0, True),
                "preflight a failed, cleaned up before": ("error", makes, makes, 1, True), "preflight a failed, cleaned up since": ("error", makes, makes, 9, False),
                "it only looks": ("error", looks, looks, 0, False), "it failed before any [[preflight]]": ("error", "", makes, 0, False),
                "no agent program, after a try that failed": ("error", makes, makes, 0, True),
                "prepared": ("done", makes, makes, 0, False)}.items():
            with self.subTest(name):
                self.trial.write_text(text[:start] + f"[[preflight]]\nrun = '{now}'\n[[teardown]]\nrun = 'rmdir made-$AJX_RUN_TOKEN'\n" + text[end:])
                state = {"run_token": "0ldt0ken", "prepare_token": "of a try of this ajx before", "setup_started": False, "owned_paths": [], "paths": {}, "stages": {"prepare": {"status": prepare, "at": "2026-12-01T10:00:05.000Z", "error": f"RuntimeError: {name}"}}}
                if cleaned:
                    state["teardown"] = {"status": "ok"}
                    state["stages"]["teardown"] = {"status": "done", "at": f"2026-12-01T10:00:0{cleaned}.000Z"}
                (run_dir / "state.json").write_text(json.dumps(state))
                (run_dir / "preflight.json").write_text(json.dumps([{"cmd": ran, "passed": False}] if ran else []))
                said = self.cli("status", self.trial).stdout
                self.assertEqual("a-r1: its worker does not start yet" in said and "under the token 0ldt0ken" in said, owed, said)
                if owed:   # the mark is not dropped as one of that earlier try
                    spec = specmod.load(self.trial)
                    run = runner.Run(spec, spec["cells"][0], 1, lambda line: None)
                    run._detect_interrupted()
                    self.assertEqual(run.why_not_started(), runner.PREFLIGHT_OPEN)

    def test_an_older_ajx_cut_with_a_setup_is_not_taken_for_the_try_before(self):
        """What is on record of a try of this ajx before, a confirmed cleanup too, says nothing."""
        self.make()
        text = self.trial.read_text()
        self.trial.write_text(text.replace("[[verify]]", "[[setup]]\nrun = 'true'\n[[teardown]]\nrun = 'true'\n[[verify]]"))
        run_dir = self.out / "runs" / "a-r1"
        run_dir.mkdir(parents=True)
        (run_dir / "state.json").write_text(json.dumps({
            "run_token": "b", "prepare_token": "a", "setup_started": False, "owned_paths": [], "paths": {}, "teardown": {"status": "ok"}, "stages": {
                "prepare": {"status": "interrupted", "at": "2026-12-01T10:00:05.000Z"}, "teardown": {"status": "done", "at": "2026-12-01T10:00:01.000Z"}}}))
        spec = specmod.load(self.trial)
        run = runner.Run(spec, spec["cells"][0], 1, lambda line: None)
        self.assertNotIn("teardown", run.state)
        self.assertTrue(run.why_not_started())

    def cli(self, *args, fail=""):
        return subprocess.run([sys.executable, str(AJX), *map(str, args)], capture_output=True, text=True, timeout=180,
                              env={**self.env, "AJX_FAKE_FAIL": fail})

    def run_cli(self, *args, fail=""):
        return self.cli("run", self.trial, *args, fail=fail)

    def calls(self):
        """The model calls since the last look, as "<kind> <last two parts of the folder it ran in>", sorted."""
        lines = self.record.read_text().splitlines() if self.record.is_file() else []
        self.record.unlink(missing_ok=True)
        calls = [line.split("\t", 1) for line in lines]
        return sorted(f"{kind} {'/'.join(Path(where).parts[-2:])}" for kind, where in calls if kind != "version")

    def status(self, run, stage):
        return (read_json(self.out / "runs" / run / "state.json")["stages"].get(stage) or {}).get("status")

    def asks(self, run):
        return (self.out / "runs" / run / "asks.md").read_text()

    def advised(self, text):
        """The one command that text names, as the arguments a person would type."""
        found = re.findall(r"ajx run <trial>( [^`)\n]*)", text)
        self.assertEqual(len(found), 1, text)
        return found[0].split()

    def test_named_stages_start_only_what_they_name(self):
        for profile in (False, True):   # archived; released and not archived
            with self.subTest(released=profile):
                self.make(profile)
                first = ["--no-synthesis"] + ["--keep-workspace"] * profile
                self.run_cli(*first, "--runs", "a-r1,b-r1")
                self.block.touch()
                self.run_cli(*first, "--runs", "c-r1")
                self.block.unlink()
                self.assertEqual((self.status("a-r1", "extract"), self.status("c-r1", "prepare")), ("done", "error"))
                kept = sorted((self.tmp / "ws").iterdir())
                self.assertEqual(bool(kept), profile)
                self.calls()
                for stages in ("narrate", "verify", "teardown", "normalize", "release", "measure", "render", "prepare", "execute",
                               "narrate,render", "measure,render", "teardown,render", "extract", "narrate,extract",
                               "extract,measure,render"):
                    shutil.rmtree(self.out / "synthesis", ignore_errors=True)   # nothing to reuse: a call would be made
                    res = self.run_cli("--stages", stages)
                    self.assertEqual(self.calls(), ["report-schema a-r1/extract.reporter", "report-schema b-r1/extract.reporter",
                                                    "report-schema synthesis/synthesize.reporter"] if "extract" in stages else [],
                                     f"{stages}\n{res.stdout}{res.stderr}")
                    if stages in ("prepare", "execute"):
                        self.assertIn(f"refusing to redo ['{stages}']", res.stdout)
                self.assertEqual(sorted((self.tmp / "ws").iterdir()), kept)

    def test_a_kept_workspace_stays_until_an_archive_is_named_by_itself(self):
        for older in (False, True):   # it did not note the wish; here with an environment profile, too
            with self.subTest(older=older):
                self.make(profile=older)
                (self.tmp / "project").mkdir()
                (self.tmp / "project" / ".gitignore").write_text("*.log\n")
                self.trial.write_text(self.trial.read_text().replace("[task]\n", '[task]\nfixture_dir = "project"\n', 1))
                self.run_cli("--no-synthesis", "--keep-workspace", "--runs", "a-r1")
                file = self.out / "runs" / "a-r1" / "state.json"
                state = read_json(file)
                self.assertIs(state["workspace_kept"], True)
                workspace = Path(state["paths"]["workspace"])
                mine = [workspace / "notes.log", workspace / ".git" / "mine"]
                for path in mine:
                    path.parent.mkdir(exist_ok=True)
                    path.write_text("mine\n")
                if older:
                    del state["workspace_kept"]
                    file.write_text(json.dumps(state))
                self.calls()
                for more in ((), ("--cells", "a"), ("--stages", "render"), ("--stages", "teardown,release,render,archive"),
                             ("--stages", "teardown,release,archive"), ("--stages", "release,archive"),
                             ("--stages", "execute,archive"), ("--stages", "render", "away"), ()):   # refused; its disk is not mounted
                    gone, more = "away" in more, more[:2]
                    if gone:
                        workspace.rename(self.tmp / "away")
                    said = self.run_cli("--no-synthesis", "--runs", "a-r1", *more).stdout
                    if gone:
                        (self.tmp / "away").rename(workspace)
                    self.assertEqual(f"{workspace} stays as it is" in said, not more or more[1] == "a" or "release" in more[1], f"{more}\n{said}")
                    self.assertEqual([path.is_file() and path.read_text() for path in mine], ["mine\n"] * 2, f"{more}\n{said}")
                self.assertEqual(self.calls(), [])
                self.run_cli("--no-synthesis", "--runs", "b-r1")   # another attempt is put away as ever
                self.assertEqual((self.status("a-r1", "archive"), self.status("b-r1", "archive")), (None, "done"))
                self.run_cli("--no-synthesis", "--runs", "a-r1", "--stages", "archive,render")
                self.assertEqual((self.status("a-r1", "archive"), workspace.exists()), ("done", False))

    def test_a_kept_workspace_of_a_failed_preparation_stays(self):
        self.make()
        self.block.touch()
        self.run_cli("--no-synthesis", "--runs", "a-r1", "--keep-workspace")
        mine = Path(read_json(self.out / "runs" / "a-r1" / "state.json")["paths"]["workspace"]) / "mine"
        mine.touch()
        self.assertIn("prepared again, in a new folder", self.run_cli("--no-synthesis", "--runs", "a-r1").stdout)
        self.assertTrue(mine.exists())
        self.block.unlink()
        self.run_cli("--no-synthesis", "--runs", "a-r1")
        self.assertEqual((mine.exists(), self.status("a-r1", "render"), self.status("a-r1", "archive")), (True, "done", None))

    def test_an_ordered_archive_that_did_not_end(self):
        """One that waits for the teardown does not end the wish; one that a kill cut is finished by a plain run."""
        self.make(profile=True)
        down = self.tmp / "down"
        self.trial.write_text(self.trial.read_text().replace("[reporter]\n", f'[[teardown]]\nrun = "test ! -f {down}"\n[reporter]\n', 1))
        down.touch()
        self.run_cli("--no-synthesis", "--runs", "a-r1", "--keep-workspace")
        file = self.out / "runs" / "a-r1" / "state.json"
        state = read_json(file)
        del state["workspace_kept"]   # as an older ajx leaves it
        file.write_text(json.dumps(state))
        self.run_cli("--no-synthesis", "--runs", "a-r1", "--stages", "archive,render")
        down.unlink()
        self.run_cli("--no-synthesis", "--runs", "a-r1", "--stages", "teardown,release,render,archive")
        state = read_json(file)
        self.assertEqual((Path(state["paths"]["workspace"]).exists(), state["workspace_kept"]), (True, True))
        self.assertEqual(self.run_cli("--no-synthesis", "--runs", "a-r1").returncode, 0)   # the refused archive is no failure
        for more, code, archive in (["--keep-workspace"], 0, None), ([], 0, "done"):
            state = read_json(file)
            state["stages"]["archive"] = {"status": "running", "at": "2026-01-01T00:00:00Z"}
            file.write_text(json.dumps(state))
            self.assertEqual((self.run_cli("--no-synthesis", "--runs", "a-r1", *more).returncode, self.status("a-r1", "archive")), (code, archive))

    def test_a_wish_to_keep_is_noted_when_no_stage_is_left(self):
        self.make()
        self.run_cli("--no-synthesis", "--runs", "a-r1,b-r1", "--stages",
                     "prepare,execute,verify,teardown,normalize,narrate,release,extract,measure,render")
        self.run_cli("--no-synthesis", "--runs", "a-r1", "--keep-workspace")
        self.run_cli("--no-synthesis", "--runs", "a-r1,b-r1")
        self.assertEqual((self.status("a-r1", "archive"), self.status("b-r1", "archive")), (None, "done"))

    def test_narrate_again_in_a_kept_workspace(self):
        self.make()
        self.assertEqual(self.run_cli("--runs", "a-r1", "--keep-workspace").returncode, 0)
        self.calls()
        self.run_cli("--runs", "a-r1", "--stages", "narrate")
        self.assertEqual([call.split()[0] for call in self.calls()], ["narrate", "report"])   # its own words are too short
        self.assertIsNone(self.status("a-r1", "archive"))
        self.run_cli("--runs", "a-r1", "--stages", "archive")
        self.run_cli("--runs", "a-r1", "--stages", "archive", "--keep-workspace")
        self.assertEqual(self.status("a-r1", "archive"), "done")

    def test_the_advice_after_a_failed_extraction_repairs_that_attempt(self):
        self.make()
        self.assertEqual(self.run_cli("--runs", "a-r1", fail="extract").returncode, 1)
        self.assertEqual(self.status("a-r1", "extract"), "error")
        self.run_cli("--runs", "b-r1,c-r1")
        advice = self.advised(self.asks("a-r1"))
        others = [(self.out / "runs" / run / name).read_bytes() for run in ("b-r1", "c-r1") for name in ("asks.json", "state.json")]
        self.calls()
        self.assertEqual(self.run_cli(*advice).returncode, 0)
        self.assertEqual(self.calls(), ["report-schema a-r1/extract.reporter", "report-schema synthesis/synthesize.reporter"])
        self.assertEqual(others, [(self.out / "runs" / run / name).read_bytes()
                                  for run in ("b-r1", "c-r1") for name in ("asks.json", "state.json")])
        self.assertIn("Fake ask", self.asks("a-r1"))
        self.assertNotIn("ajx run", self.asks("a-r1"))

        # every attempt again, and every call fails: all good asks stay, and it is said
        self.assertEqual(self.run_cli("--stages", "extract,measure,render", fail="extract").returncode, 1)
        self.assertEqual(len(self.calls()), 3)
        for run in ("a-r1", "b-r1", "c-r1"):
            self.assertIn("Fake ask", self.asks(run))
            self.assertIn("The last extraction did not end well", self.asks(run))
            self.assertIn("those of an earlier extraction", (self.out / "runs" / run / "report.html").read_text())
            self.assertIn(run, self.advised(self.asks(run)))
            self.assertEqual(self.status(run, "extract"), "error")
        self.assertEqual(self.run_cli().returncode, 0)   # a plain rerun repairs it too, and the page says so
        self.assertNotIn("extraction failed", self.asks("a-r1"))

    def test_the_advice_after_a_failed_journey_repairs_that_attempt(self):
        self.make()
        self.run_cli("--runs", "a-r1", fail="narrate,report")
        self.run_cli("--runs", "b-r1")
        advice = self.advised(self.asks("a-r1"))
        self.calls()
        self.assertEqual(self.run_cli(*advice).returncode, 0, advice)
        calls = " ".join(self.calls())
        self.assertNotIn("execute", calls)
        self.assertNotIn("b-r1", calls)
        self.assertIn("Fake ask", self.asks("a-r1"))

    def test_the_workers_own_account_is_not_replaced_by_a_reconstruction(self):
        self.make()
        self.env["AJX_FAKE_TOLD"] = "\\n# Journey\\n" + " The port was not in the docs, so I looked it up." * 12
        self.run_cli("--runs", "a-r1", "--keep-workspace")
        run = self.out / "runs" / "a-r1"
        own = (run / "journey.md").read_text()
        self.assertIn("provenance: self-narrated", own)
        self.calls()
        self.env["AJX_FAKE_TOLD"] = ""
        res = self.run_cli("--runs", "a-r1", "--stages", "narrate,render", fail="narrate")
        self.assertEqual((res.returncode, [call.split()[0] for call in self.calls()]), (1, ["narrate"]))
        self.assertEqual((run / "journey.md").read_text(), own)
        self.assertIn("the journey of before is kept", res.stdout)
        self.assertIn("The journey shown is the one of before", (run / "report.html").read_text())
        # after the archive the session is gone: a plain rerun keeps it, for no money, and all is well again
        self.run_cli("--runs", "a-r1", "--stages", "archive")
        self.calls()
        res = self.run_cli("--runs", "a-r1")
        self.assertEqual((res.returncode, self.calls()), (0, []), res.stdout + res.stderr)
        self.assertEqual((run / "journey.md").read_text(), own)
        self.assertNotIn("of before", (run / "report.html").read_text())

    def test_an_old_failed_extraction_is_repaired_by_a_plain_rerun(self):
        self.make()
        self.run_cli("--runs", "a-r1")
        for status in ("failed: reporter returned no valid register (error)", "skipped: no journey to extract from"):
            (self.out / "runs" / "a-r1" / "asks.json").write_text(json.dumps({"asks": [], "extraction_status": status}))
            self.calls()
            self.assertEqual(self.run_cli("--runs", "a-r1").returncode, 0)
            self.assertEqual(self.calls(), ["report-schema a-r1/extract.reporter"])
            self.assertIn("Fake ask", self.asks("a-r1"))

    def test_the_advice_of_an_export_works(self):
        self.make()
        self.run_cli("--runs", "a-r1")
        self.run_cli("--runs", "b-r1", "--stages", "prepare,execute")
        for number, (run, lost, calls) in enumerate((("a-r1", "asks.md", 0), ("a-r1", "asks.json", 1),
                                                     ("b-r1", "", 4))):   # 4: narrate, report, extract, synthesis
            args = ["export", self.trial, "--run", run, "--dest", self.tmp / f"x{number}"]
            if lost:
                (self.out / "runs" / run / lost).unlink()
            if lost == "asks.json":
                args += ["--ask", "ASK-001", "--format", "issue"]
            refused = self.cli(*args)
            self.assertNotEqual(refused.returncode, 0)
            advice = self.advised(refused.stdout + refused.stderr)
            self.calls()
            self.run_cli(*advice)
            self.assertEqual(len(self.calls()), calls, advice)
            res = self.cli(*args)
            self.assertEqual(res.returncode, 0, f"{advice}\n{res.stdout}{res.stderr}")
        self.block.touch()
        self.run_cli("--runs", "c-r1")
        refused = self.cli("export", self.trial, "--run", "c-r1")
        self.assertIn("its task has not run to an end", refused.stdout + refused.stderr)
        self.assertNotIn("ajx run", refused.stdout + refused.stderr)

    def test_a_damaged_asks_file_stops_no_other_attempt(self):
        self.make()
        self.run_cli("--runs", "a-r1")
        (self.out / "runs" / "a-r1" / "asks.json").write_text('{"asks": [')
        self.run_cli("--runs", "a-r1,b-r1")
        self.assertEqual(self.status("b-r1", "render"), "done")

    def test_an_empty_selector_is_refused(self):
        self.make()
        for args in (["--cells", ""], ["--cells="], ["--stages", ""], ["--stages=", "--cells", "a"], ["--dry-run", "--cells", ""]):
            res = self.run_cli(*args)
            self.assertEqual(res.returncode, 2, args)
            self.assertIn("leave the option out", res.stderr)
        self.assertEqual((self.calls(), self.out.exists()), ([], False))

    def test_a_version_command_never_starts_the_worker(self):
        self.make(profile=True)
        worker, version = self.tmp / "worker.log", self.tmp / "version.log"
        for name, script in (("run-agent", f"printf '%s\\n' \"$1\" >> {worker}"), ("my-agent", f"pwd >> {version}\necho my-agent 1.0 $1")):
            (self.bin / name).write_text(f"#!/bin/sh\n{script}\n")
            (self.bin / name).chmod(0o755)
        self.trial.write_text(self.trial.read_text().replace(
            "[auth.key]", '[adapters.mine]\nexecute = ["run-agent", "{prompt}"]\nversion = ["my-agent", "--version"]\n[auth.key]').replace(
            'id = "a"\nharness = "claude-code"', 'id = "a"\nharness = "mine"'))
        res = self.run_cli("--runs", "a-r1", "--no-synthesis")
        self.assertEqual(worker.read_text().strip(), "say hi", res.stdout + res.stderr)
        env = read_json(self.out / "runs" / "a-r1" / "environment.json")
        self.assertEqual((env["harness"]["version_before"], env["harness_version_after"]), ("my-agent 1.0 --version",) * 2)
        for where in version.read_text().split():
            self.assertNotIn(f"{os.sep}ws{os.sep}", where)


if __name__ == "__main__":
    unittest.main()
