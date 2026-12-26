"""A line of an --env-file that docker does not take: docker repeats it, value and all, so ajx names it in words of its own.
fixtures/env-file-cases.json is the one list, which the Go CLI's test reads too."""
import json
import os
import sys
import tempfile
import unittest
from pathlib import Path

ROOT = Path(__file__).resolve().parents[1]
sys.path.insert(0, str(ROOT / "lib"))
sys.path.insert(0, str(ROOT / "tests"))
import _guard  # noqa: F401, E402  (no test starts a real agent program)
import test_docker_runner as stand_in  # noqa: E402

from ajx.builtin import generic  # noqa: E402

CASES = json.loads((ROOT / "tests" / "fixtures" / "env-file-cases.json").read_text(encoding="utf-8"))


class WrongLineTest(unittest.TestCase):
    def refused(self, files):
        try:
            return generic._refuse_wrong_line(files)
        except RuntimeError as exc:
            return str(exc)

    def test_a_wrong_line_is_named_and_not_shown(self):
        for case in CASES["files"]:
            with self.subTest(case["name"]), tempfile.TemporaryDirectory() as tmp:
                file = Path(tmp) / "box.env"
                file.write_bytes(case["text"].encode("latin-1"))
                want = case["line"] and (f"docker does not take line {case['line']} of {file}: {case['wrong']}. {generic._RIGHT_LINE}. "
                                         "ajx does not show the line, because it can hold a secret")
                self.assertEqual(self.refused([str(file)]), want or False)
                # docker stops at one that is not there, and not at one that ajx leaves to it
                self.assertIs(self.refused([f"{tmp}/none.env", str(file)]), True)
                self.assertEqual(self.refused([os.devnull, str(file)]), want or True)

    def test_a_link_and_two_dots_lead_where_docker_goes(self):
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            (root / "real" / "deep").mkdir(parents=True)
            (root / "link").symlink_to(Path("real") / "deep")
            (root / "real" / "e").write_text("A B\n")
            (root / "e").write_text("A=1\n")
            self.assertIn(f"line 1 of {tmp}/link/../e", self.refused([f"{tmp}/link/../e"]))

    def test_docker_reads_a_line_of_65535_bytes(self):
        with tempfile.TemporaryDirectory() as tmp:
            for size, end, wrong in ((65535, "\n", False), (65535, "", False), (65536, "\n", True), (65536, "", True)):
                (Path(tmp) / "long.env").write_text("A=".ljust(size, "x") + end)
                self.assertEqual("longer than" in str(self.refused([f"{tmp}/long.env"])), wrong, (size, end))

    def test_which_words_name_such_a_file(self):
        self.assertEqual(generic._line_files(["--env-file", "a", "-e", "X", "--env-file=b", "--label-file", "l", "--env-file"]), ["a", "b", "l"])


class WrapperEnvFileTest(unittest.TestCase):
    def test_what_docker_repeats_is_in_no_file_of_the_run(self):
        said = "docker: poorly formatted environment: variable 'PASSWORD: GSECRET73' contains whitespaces."
        for script, limit in ((f'echo "{said}" >&2; exit 125', 60), (f'echo starting; echo "{said}"', 60), (f'echo "{said}" >&2; sleep 60', 2)):   # the last: the time limit
            with self.subTest(script), tempfile.TemporaryDirectory() as tmp:
                root = Path(tmp).resolve()
                (root / "w.sh").write_text(script)
                trial = stand_in.write_trial(root, ["true"], extra=f"timeout_seconds = {limit}")
                head, _, rest = trial.read_text().partition("[runner]")
                trial.write_text(f'{head}[runner]\ntype = "wrapper"\nprefix = {json.dumps(["sh", str(root / "w.sh")])}\n[adapters{rest.partition("[adapters")[2]}')
                spec = stand_in.specmod.load(trial)
                run = stand_in.runner.Run(spec, spec["cells"][0], 1, lambda text: None)
                run.stage_extract = lambda: None
                run.go(["prepare", "execute", "teardown"])
                found = {p.name: p.read_text(errors="replace") for p in Path(run.run_dir).rglob("*") if p.is_file()}
                self.assertEqual([name for name, text in found.items() if "GSECRET73" in text], [])
                self.assertIn("variable '<redacted>' contains whitespaces", found["execute.stderr.txt"] + found["execute.raw.jsonl"])


class DockerRunnerEnvFileTest(stand_in.StandInDockerCase):
    def run_with(self, text, docker_says=""):
        file = self.root / "box.env"
        if text is not None:
            file.write_text(text)
        run = self.make_run(["sh", "-c", "echo fake-run"])
        run.spec["runner"]["args"] += ["--env-file", str(file)]
        if docker_says:
            (self.docker / "docker").write_text(stand_in.STAND_IN.replace("create)", f"create) cat '{self.root}/says' >&2; exit 125 ;;\nold)", 1))
            (self.root / "says").write_text(docker_says)
        state = run.go(["prepare", "execute", "teardown"])
        self.assertEqual([p.name for p in Path(run.run_dir).rglob("*") if p.is_file() and "GSECRET73" in p.read_text(errors="replace")], [])
        return state["stages"]["execute"].get("error") or "", self.calls() if (self.docker / "calls").exists() else ""

    def test_a_wrong_line_never_reaches_docker(self):
        error, calls = self.run_with("A=1\nPASSWORD: GSECRET73\n")
        self.assertIn(f"docker does not take line 2 of {self.root}/box.env: it has a space or a tab, and no `=`", error)
        self.assertNotIn("create", calls)

    def test_a_right_file_works(self):
        error, calls = self.run_with("PASSWORD=GSECRET73 and more\n")
        self.assertEqual(error, "")
        self.assertIn("create -i ", calls)

    def test_an_answer_that_repeats_a_line_is_not_told(self):
        # docker is a script with other rights, or the file was changed since
        for text, says in (("A=1\n", "docker: poorly formatted environment: variable 'PASSWORD: GSECRET73' contains whitespaces."),
                           (None, "x" * 700 + "GSECRET73'.")):
            with self.subTest(says[:20]):
                self.assertIn(f"docker may not take a line of {self.root}/box.env: its answer can repeat the line", self.run_with(text, says)[0])
                self.setUp()

    def test_dockers_other_words_stay(self):
        for text, says in ((None, "docker: open box.env: no such file or directory."), ("A=1\n", "Error response from daemon: No such image: img:1")):
            with self.subTest(says):
                self.assertIn(says, self.run_with(text, says)[0])
                self.setUp()


if __name__ == "__main__":
    unittest.main()
