"""Each line of validate and doctor says itself whether a console asks for the person's OK first (ajx.asks). The groups are in
fixtures/asks_first.json, which the Go test (internal/cli/asks_first_test.go) reads too."""
import ast
import contextlib
import json
import os
import re
import shutil
import sqlite3
import subprocess
import sys
import tempfile
import unittest
from pathlib import Path

HERE = Path(__file__).resolve().parent
LIB = HERE.parent / "lib"
sys.path.insert(0, str(LIB))

import _testenv  # noqa: F401, E402  (own HOME, TMPDIR and sign-in variables; no real agent program)
from ajx import asks, compose_name, console  # noqa: E402

GROUPS = json.loads((HERE / "fixtures" / "asks_first.json").read_text(encoding="utf-8"))
# These make such lines and nearly nothing else: each of their sentences counts. Elsewhere those of functions with such a name,
# and every sentence about what happens to the person's own things.
MAKERS = {"closed_folder", "compose_name", "git_checks", "image_user", "local_things", "outside_links", "own_server", "real_things",
          "root_inside", "unrun_setup", "waysback"}
NAMED = re.compile(r"warning|_says|_notes?\b|older_checks|_workspace_in_repository")
SENTENCE = re.compile(r"(?:[\w`'(),.:-]+ ){7}")
HARM = re.compile(r"\b(?:overwrit\w+|delet\w+|empt(?:y|ies)|remov\w+|stops?|ends?|kills?|replaces?|chang\w+|writes?|works? (?:on|in|with)|reach\w*|lands?|uses?)\b[^.;]{0,60}\byours?\b", re.I)
SAYS = """is in no group. Does it say that an attempt can overwrite, delete, empty, change or stop something of the person's? Then make it
with asks.first (Go: util.AsksFirst), so that no console starts before the person accepts it, and add it to "asks" in
tests/fixtures/asks_first.json. If it does not, add it to "does_not_ask" there, with the reason."""


def sentences(node, marked=False, named=False):
    """(line, marked, named, text) for each text below node; a value in it is \\0."""
    if isinstance(node, ast.Expr) and isinstance(node.value, ast.Constant):
        return   # a docstring
    if isinstance(node, ast.FunctionDef):
        named = named or bool(NAMED.search(node.name))
    if isinstance(node, ast.Call) and ast.unparse(node.func) == "asks.first":
        marked = True
    if isinstance(node, (ast.Constant, ast.JoinedStr, ast.BinOp)):
        text = _text(node)
        if text.strip("\0"):
            yield node.lineno, marked, named, text
            node = ast.Module([part for part in _values(node)], [])
    for child in ast.iter_child_nodes(node):
        yield from sentences(child, marked, named)


def _text(node):
    if isinstance(node, ast.Constant):
        return node.value if isinstance(node.value, str) else "\0"
    if isinstance(node, ast.JoinedStr):
        return "".join(map(_text, node.values))
    return _text(node.left) + _text(node.right) if isinstance(node, ast.BinOp) and isinstance(node.op, ast.Add) else "\0"


def _values(node):
    if isinstance(node, ast.JoinedStr):
        return [part for part in node.values if isinstance(part, ast.FormattedValue)]
    if isinstance(node, ast.BinOp) and isinstance(node.op, ast.Add):
        return [part for side in (node.left, node.right) for part in _values(side)]
    return [] if isinstance(node, ast.Constant) else [node]


class AsksFirstTest(unittest.TestCase):
    def test_each_line_is_in_one_group_and_has_the_mark_when_it_asks(self):
        wrong, met = [], set()
        for file in [*sorted(LIB.glob("ajx/**/*.py")), HERE.parent / "bin" / "ajx"]:
            for line, marked, named, text in sentences(ast.parse(file.read_text(encoding="utf-8"))):
                found = {(group, words) for group, of in GROUPS.items() for words in of if words in text}
                met |= found
                if HARM.search(text) and {group for group, _ in found} == {"part"}:
                    found = set()   # a known cure excuses no harm
                counts = len(text) >= 60 and SENTENCE.search(text) and (named or file.stem in MAKERS or "WARNING " in text) or HARM.search(text)
                of = {group for group, _ in found}
                if "asks" in of and not marked or marked and "asks" not in of and (counts and not of or "does_not_ask" in of):
                    wrong.append(f"{file.name}:{line} the mark and the group differ: {text[:300]!r}")
                elif counts and not found:
                    wrong.append(f"{file.name}:{line} {SAYS} {text[:300]!r}")
        wrong += [f"no text has the words {words!r} of the group {group}" for group, of in GROUPS.items() for words in of if (group, words) not in met]
        self.assertEqual(wrong, [], "\n\n".join(wrong).replace("\0", "{}"))

    def test_a_check_finds_the_marked_lines_of_both_commands_and_keeps_the_mark_to_itself(self):
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp).resolve()
            shutil.copytree(LIB.parent / "examples" / "console-demo", root / "demo")
            trial, project = root / "demo" / "trial.toml", root / "project"
            project.mkdir()
            (project / "readme.txt").write_text("orders\n")
            text = trial.read_text(encoding="utf-8")
            trial.write_text(re.sub(r"(?m)^fixture_dir.*\n", "", text).replace("[task]\n", f"[task]\nfixture_dir = {json.dumps(str(project))}\n"), encoding="utf-8")
            self.assertEqual((console.check(trial)["needs_ack"], console.check(trial)["asks"]), (False, []))
            with contextlib.closing(sqlite3.connect(project / "mlflow.db")) as store:
                store.executescript(f"""create table experiments (name text, artifact_location text, lifecycle_stage text);
                    create table runs (artifact_uri text); insert into experiments values ('Default', '{project}/mlruns/0', 'active');""")
            ready = console.check(trial)
            self.assertEqual(len(ready["asks"]), 1, ready)
            self.assertIn("`mlflow gc` deletes them", ready["asks"][0])
            self.assertEqual((ready["own_things"], ready["needs_ack"], "AJX-ASKS" in json.dumps(ready)), (ready["asks"], True, False))

    def test_only_a_console_is_told_and_no_command_of_the_check_gets_the_variable(self):
        code = "from ajx import asks; import os; asks.first('a\\rb'); asks.first(''); print(asks.ENV in os.environ)"
        for set_, told in (({asks.ENV: "1"}, "AJX-ASKS a b\n"), ({}, "")):
            ran = subprocess.run([sys.executable, "-c", code], env={"PATH": os.environ["PATH"], "PYTHONPATH": str(LIB), **set_}, capture_output=True, text=True)
            self.assertEqual((ran.stdout, ran.stderr), ("False\n", told))
        self.assertEqual(asks.take("one\nAJX-ASKS b \nAJX-ASKS a\nAJX-ASKS a\ntwo\n"), ("one\ntwo\n", ["a", "b"]))

    def test_a_compose_project_with_a_name_asks_only_when_a_script_has_it(self):
        for place, asks_ in json.loads((HERE / "fixtures" / "compose_name.json").read_text())["uses_fixed_name"].items():
            self.assertEqual(bool(compose_name._USES_FIXED.search(place)), asks_, place)

    def test_another_programs_password_is_no_compose_project(self):
        # Every spelling that gives docker compose a name is found. But ajx tells no word of a script before docker knows it: it can be a password.
        for text in json.loads((HERE / "fixtures" / "compose_name.json").read_text())["names_shop"]:
            self.assertEqual([name for name, _ in compose_name._literal_names(text, "x")], ["shop"], text)
        with tempfile.TemporaryDirectory() as there:
            (Path(there) / "backup.sh").write_text("docker run --network compose -d mongo mongosh -u root -p tiger\n")
            (Path(there) / "down.sh").write_text("docker compose -p shop down -v\n")
            spec = {"path": f"{there}/trial.toml", "trial": {"output_dir": f"{there}/out", "workspace_root": f"{there}/ws"}, "task": {}, "setup": [], "preflight": [], "verify": [], "teardown": [{"run": "sh backup.sh"}]}
            said = compose_name.cleanup_deletes(spec, there)
        self.assertIn("a compose project that is named in backup.sh, down.sh, the", said)
        self.assertNotIn("tiger", said)


if __name__ == "__main__":
    unittest.main()
