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
    def refused(self, files, base=""):
        try:
            return generic._refuse_wrong_line(files, base)
        except RuntimeError as exc:
            return str(exc)

    def test_a_wrong_line_is_named_and_not_shown(self):
        for case in CASES["files"]:
            with self.subTest(case["name"]), tempfile.TemporaryDirectory() as tmp:
                (Path(tmp) / "box.env").write_bytes(case["text"].encode("latin-1"))
                want = case["line"] and (f"docker does not take line {case['line']} of box.env: {case['wrong']}. {generic._RIGHT_LINE}. "
                                         "ajx does not show the line, because it can hold a secret")
                self.assertEqual(self.refused(["box.env"], tmp), want or False)
                # docker stops at one that is not there, and not at one that ajx leaves to it
                self.assertIs(self.refused(["none.env", "box.env"], tmp), True)
                self.assertEqual(self.refused([os.devnull, "box.env"], tmp), want or True)
                prefix = ["docker", "run", "--env-file", "{workspace}/box.env", "img"]
                # where the file is right, docker had another one
                want = want.replace("box.env", f"{tmp}/box.env") if want else generic._hidden_answer([f"{tmp}/box.env"])
                said = "note\ndocker: poorly formatted environment: variable 'x: GSECRET73' contains whitespaces.\nSee help"
                self.assertEqual(self.settled(prefix, said, workspace=tmp), (want, f"note\n{want}\nSee help"))

    def settled(self, prefix, said, out="", code=125, workspace="/ws"):
        """What a wrapper says after its command, and what is left of the command's errors."""
        with tempfile.TemporaryDirectory() as tmp:
            errors = Path(tmp) / "execute.stderr.txt"
            errors.write_text(said)
            (Path(tmp) / "execute.raw.jsonl").write_text(out)
            problem = generic.WrapperRunner({"prefix": prefix}).settle_worker({"workspace": workspace}, [], errors, {"exit_code": code}, 0)
            return problem, errors.read_text()

    def test_a_link_and_two_dots_lead_where_docker_goes(self):
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            (root / "real" / "deep").mkdir(parents=True)
            (root / "link").symlink_to(Path("real") / "deep")
            (root / "real" / "e").write_text("A B\n")
            (root / "e").write_text("A=1\n")
            self.assertIn("line 1 of link/../e", self.refused(["link/../e"], tmp))

    def test_docker_reads_a_line_of_65535_bytes(self):
        with tempfile.TemporaryDirectory() as tmp:
            for size, end, wrong in ((65535, "\n", False), (65535, "", False), (65536, "\n", True), (65536, "", True)):
                (Path(tmp) / "long.env").write_text("A=".ljust(size, "x") + end)
                self.assertEqual("longer than" in str(self.refused(["long.env"], tmp)), wrong, (size, end))

    def test_a_wrapper_keeps_no_answer_about_a_line(self):
        docker = "docker: poorly formatted environment: variable 'x: GSECRET73' contains whitespaces.\n"
        for case in CASES["prefixes"]:
            want = generic._hidden_answer(case["files"]) if case["files"] else ""
            self.assertEqual(self.settled(case["prefix"], docker), (want, want + "\n" if want else docker), case["prefix"])
        prefix = ["docker", "run", "--env-file", "none.env", "img"]
        for said, out, code in ((docker, "", 0), (docker, "{}", 1), ("docker: open none.env: no such file or directory.", "", 125), ("", "", 1),
                                ("config.yaml is poorly formatted: a name contains whitespaces", "", 3)):
            self.assertEqual(self.settled(prefix, said, out, code), ("", said))   # not docker's words about a line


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
