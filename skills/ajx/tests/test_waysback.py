"""Starting files that lead back to the person's own folder are named before a start, and no worker starts while the
workspace leads there. The cases are shared with the Go suite (internal/spec)."""

import json
import os
import shutil
import subprocess
import sys
import tempfile
import time
import unittest
from pathlib import Path
from unittest import mock

HERE = Path(__file__).resolve().parent
sys.path.insert(0, str(HERE.parent / "lib"))

import _testenv  # noqa: F401, E402  (own HOME, TMPDIR and sign-in variables; no real agent program)
from ajx import owncopy, runner, spec as specmod, waysback  # noqa: E402
from ajx.builtin.generic import FileExistsCheck  # noqa: E402

SHARED = json.loads((HERE / "fixtures" / "waysback.json").read_text())


class WaysBackTests(unittest.TestCase):
    def setUp(self):
        tmp = tempfile.TemporaryDirectory()
        self.addCleanup(tmp.cleanup)
        self.root = Path(tmp.name).resolve()

    def fill(self, text):
        for name, folder in (("@P@", "proj"), ("@OLD@", "old"), ("@FAR@", "far"), ("@ROOT@", "")):
            text = text.replace(name, str(self.root / folder))
        return text.replace("@J@", str(self.root / "proj").replace("/", "\\/")).replace("@PID@", str(os.getpid()))

    def write(self, name, text):
        path = Path(os.path.normpath(self.root / name))
        path.parent.mkdir(parents=True, exist_ok=True)
        path.write_bytes(self.fill(text).encode())
        if text.startswith("#!"):
            path.chmod(0o755)

    def ajx(self, command):
        """The CLI on trial/trial.toml, with a stand-in for the reporter's program."""
        self.write("bin/claude", "#!/bin/sh\necho 1.0.0\n")
        (self.root / "bin/claude").chmod(0o755)
        done = subprocess.run([sys.executable, "-I", str(HERE.parent / "bin" / "ajx"), command, str(self.root / "trial/trial.toml"),
                               *(["--stages", "prepare,execute,verify"] if command == "run" else [])],
                              env={**os.environ, "PATH": f"{self.root / 'bin'}:{os.environ['PATH']}"}, capture_output=True, text=True)
        return done.returncode, done.stdout + done.stderr

    def test_starting_files_that_lead_back_are_named(self):
        for case in SHARED["cases"]:
            with self.subTest(case["name"]):
                self.setUp()
                for name, text in case["files"].items():
                    self.write(f"proj/{name}", text)
                    self.write(f"ws/{name}", text)
                for folder in ("old", "far", "proj/lib", "proj/src"):
                    (self.root / folder).mkdir(parents=True, exist_ok=True)
                for name in case.get("aged", ()):
                    os.utime(self.root / "proj" / name, (1e9, 1e9))
                for name in case.get("old", ()):
                    self.write(f"old/{name}", case["files"].get(name, ""))
                for name, text in case.get("around", {}).items():
                    self.write(name, text)
                for name, to in case.get("links", {}).items():
                    (self.root / name).parent.mkdir(parents=True, exist_ok=True)
                    (self.root / name).symlink_to(self.fill(to))
                for args in (["init", "-q"], ["add", "-f", *case["git"]]) if "git" in case else ():
                    subprocess.run(["git", "-C", str(self.root / "proj"), *args], check=True, capture_output=True)
                env = {name: self.fill(value) for name, value in
                       {"VIRTUAL_ENV": "", "CONDA_PREFIX": "", "UV_PROJECT_ENVIRONMENT": "", "PYTHONNOUSERSITE": "", "PATH": "", "HOME": "/nowhere", **case.get("env", {})}.items()}
                if case.get("active"):
                    self.write("far/venv/pyvenv.cfg", "")
                    self.write("far/venv/lib/python3.13/site-packages/a.pth", "@P@/src\n")
                    env["VIRTUAL_ENV"] = str(self.root / "far/venv")
                spec = {"path": str(self.root / "trial/trial.toml"), "task": {"fixture_dir": str(self.root / "proj")},
                        **{key: [{"name": "c", "type": "shell", "run": self.fill(run)} for run in case.get(key, [])] for key in ("setup", "verify", "preflight")},
                        "cells": json.loads(self.fill(json.dumps(case.get("cells", [])))),
                        "environments": {"box": {"backend": "container"}, "here": {"backend": "local"}},
                        "trial": {"output_dir": str(self.root / "trial/ajx-reports"), "workspace_root": str(self.root / "all")}}
                with mock.patch.dict(os.environ, env):
                    found = waysback.starting_files(spec)
                self.assertEqual([(f.file, f.stops, f.cured, f.early, f.calm) for f in found],
                                 [(self.fill(w["file"]), w["stops"], w.get("cured", False), w.get("early", False), w.get("calm", False)) for w in case["expect"]], found)
                ws = self.root / "ws"
                owncopy.own_copy(spec, ws, links=False)
                back = waysback.leads_back(spec, ws, "worker")
                first = waysback.leads_back(spec, ws, "setup")
                for f, want in zip(found, case["expect"]):
                    self.assertEqual("; " + want["file"] + " in" in "; " + first, "early" in want, first)
                    for words in want["words"]:
                        self.assertIn(self.fill(words), f.text)
                    if own := want.get("own"):
                        left = [str(p.relative_to(ws)) for p in (ws / own).rglob("*") if p.is_file()]
                        self.assertEqual(left, [want["note"]] if "note" in want else [])
                        self.assertEqual(f"{own} in the workspace is empty: " in back, "note" in want)
                        shutil.rmtree(ws / own, ignore_errors=True)
                        self.assertNotIn(f"{own} in", waysback.leads_back(spec, ws, "worker"))
                    elif want["stops"]:
                        self.assertIn(want["file"] + " in the workspace", back)
                if not any(w["stops"] for w in case["expect"]):
                    self.assertEqual(back, "")
                self.doCleanups()

    @unittest.skipUnless(shutil.which("cc"), "no C compiler")
    def test_a_compiled_program_that_names_the_folder_is_named(self):
        """Debug information and the name of a source file in a trace say nothing, that of a script does. A pickle of Python 3.12 has a path in parts."""
        (self.root / "proj").mkdir(exist_ok=True)
        (self.root / "proj/pathlib.pkl").write_bytes(b"\x80\x04\x8c\x07pathlib\x8c\x09PosixPath(" + os.fsencode(self.root / "proj")[1:].replace(b"/", b"\x94\x8c\x04") + b"\x94")
        script, data = """-DDATA='"'$PWD'/run.py"'""", """-DDATA='"'$PWD'/golden/a.txt"'"""
        self.write("proj/Makefile", "test: t.o\n")
        for flags, setup, says in (("-DDATA=__FILE__", "", "pathlib.pkl names"), (script, "", 'run = "rm -f t.o test": the tool then makes that anew'), (data, "rm -f t.o test", "pathlib.pkl names"), (data, "rm -f t.o", "pathlib.pkl and test name")):
            with self.subTest(setup=setup, flags=flags):
                self.write("proj/t.c", "extern const char *at; const char *at = DATA; int main(void) { return !at; }\n")
                subprocess.run(["sh", "-c", f'cc -g {flags} -c "$PWD/t.c" -o t.o && cc -g t.o -o test && rm -rf test.dSYM'], cwd=self.root / "proj", check=True)
                found = self.lines(setup)
                self.assertEqual(len(found), 1, found)
                self.assertIn(says, found[0])

    def lines(self, setup=""):
        return waysback.starting_file_warnings({"path": str(self.root / "trial/trial.toml"), "task": {"fixture_dir": str(self.root / "proj")}, "setup": [{"run": setup}], "verify": [],
                                                "trial": {"output_dir": str(self.root / "trial/ajx-reports"), "workspace_root": str(self.root / "all")}})

    @unittest.skipUnless(shutil.which("cc"), "no C compiler")
    def test_a_library_that_nothing_makes_is_not_removed(self):
        """A library that no build file makes is not in the command that removes. Rust puts two texts together: the folder and data/x.txt, data.txt and the name of a source."""
        for command, says in (("""mkdir -p proj/lib proj/data && echo 'const char *a(void) { return ROOT; }' > a.c && cc -shared -fPIC -DROOT='"'$PWD'/projdata/x.txt"' a.c -o proj/lib/libfoo.so && echo 'app: ; cc a.c -Llib -lfoo' > proj/Makefile""", "broken work can pass. Let a first [[setup]]"),
                              ("echo 'lib/libfoo.so: ; cc -o $@' > proj/Makefile", 'run = "rm -f lib/libfoo.so"'), ("mkdir projdata", ""), ("""rm -r projdata proj/data && cc -shared -fPIC -DROOT='"'$PWD'/proj-data/x.txt"' a.c -o proj/lib/libfoo.so""", ""),
                              ("""echo > proj/data.txt && cc -shared -fPIC -DROOT='"'$PWD'/proj/data.txt{}/rustc/0123456789012345678901234567890123456789/x.rs"' a.c -o proj/lib/libfoo.so""", 'run = "rm -f lib/libfoo.so"'),
                              ("""mkdir -p proj/app/src && echo > proj/app/src/m.rs && cc -shared -fPIC -DROOT='"'$PWD'/proj/app/new.txtxsrc/m.rs"' a.c -o proj/lib/libfoo.so""", 'run = "rm -f lib/libfoo.so"'),
                              ("""cc -shared -fPIC -DROOT='"'$PWD'/proj/gone/src/x.rs"' a.c -o proj/lib/libfoo.so""", "")):
            with self.subTest(command):
                subprocess.run(["sh", "-c", command], cwd=self.root, check=True)
                found = self.lines()
                self.assertEqual(len(found), bool(says), found)
                self.assertIn(says, "".join(found))

    def test_a_path_anywhere_in_a_large_file_is_named(self):
        """All of every large file is looked into, also where two of the pieces that are read meet."""
        (self.root / "proj").mkdir(exist_ok=True)
        person = os.fsencode(self.root / "proj")

        def put(name, text, at):
            with open(self.root / "proj" / name, "wb") as handle:
                handle.seek(at)
                handle.write(text)
                handle.truncate(40 << 20)
        for i in range(8):
            put(f"a{i}.npy", b"", 0)
        for at in (20 << 20, (4 << 20) - 5, 4 << 20, (4 << 20) + 1, (4 << 20) - len(person)):
            with self.subTest(at):
                put("warehouse.duckdb", b"\0" + person + b"2/x\0", at)
                self.assertEqual(self.lines(), [])
                put("warehouse.duckdb", b"\0" + person + b"/x\0", at)
                found = self.lines()
                self.assertEqual(len(found), 1, found)
                self.assertIn("warehouse.duckdb names ", found[0])

    @unittest.skipUnless(shutil.which("go"), "no Go")
    def test_a_go_program_that_looks_beside_its_source_is_named(self):
        """Each Go program has the names of its sources; it matters when one of them asks for its place."""
        self.write("proj/go.mod", "module e.com/tool\n\ngo 1.21\n")
        for asks, takes, says in (("1", "Base", 0), ("0", "Base", 0), ("0", "Dir", 1)):
            with self.subTest(asks=asks, takes=takes):
                self.write("proj/main.go", f'package main\n\nimport (\n"path/filepath"\n"runtime"\n)\n\nfunc main() {{ _, at, _, _ := runtime.Caller({asks}); println(filepath.{takes}(at)) }}\n')
                subprocess.run(["go", "build", "-o", "bin/tool"], cwd=self.root / "proj", check=True, env={**os.environ, "GOFLAGS": "", "GOCACHE": str(self.root / "gocache"), "GOTOOLCHAIN": "local"})
                found = self.lines()
                self.assertEqual(len(found), says, found)
                self.assertIn('run = "rm -f bin/tool"' * says, "".join(found))

    def test_a_gradle_cache_that_git_tracks_is_named(self):
        """It stays in the copy, for git there would call it deleted. Taken out of git as ajx says, it is left out."""
        self.write("proj/a b/.gradle/configuration-cache/x/work.bin", "x")
        spec = {"path": str(self.root / "trial/trial.toml"), "task": {"fixture_dir": str(self.root / "proj")}, "setup": [], "verify": [], "cells": [],
                "trial": {"output_dir": str(self.root / "trial/ajx-reports"), "workspace_root": str(self.root / "all")}}
        cure = "git -C 'a b/.gradle' rm -r -f --cached -- configuration-cache"
        for command, says in (("git init -q && git add -f .", True), (cure, False),
                              ("cd 'a b' && mv .gradle/configuration-cache ../gc && ln -s ../../gc .gradle/configuration-cache && git add -f .", True), (cure, False)):   # a link
            subprocess.run(["sh", "-c", command], cwd=self.root / "proj", check=True)
            found = [f.text for f in waysback.starting_files(spec)]
            self.assertEqual(len(found), says, found)
            self.assertEqual(f"`{cure}`" in "".join(found), says, found)
            self.assertEqual(specmod.fixture_leaves_out(spec)(str(self.root / "proj/a b/.gradle"), ["configuration-cache"]), [] if says else ["configuration-cache"])

    def test_a_note_of_a_server_that_runs_is_named(self):
        """It can be the person's own: a fixture that was taken from a server that runs."""
        (self.root / "proj").mkdir()
        server = subprocess.Popen(["sleep", "60"], cwd=self.root / "proj")
        self.addCleanup(lambda: (server.kill(), server.wait()))
        spec = {"path": str(self.root / "trial/trial.toml"), "task": {"fixture_dir": str(self.root / "proj")}, "setup": [], "verify": [], "cells": [],
                "trial": {"output_dir": str(self.root / "trial/ajx-reports"), "workspace_root": str(self.root / "all")}}
        for name, text in (("run/api", f"{server.pid}\n"), ("run/web", f"{server.pid}"), ("run/state", f"pid {server.pid}\n"), ("tests/status.json", f'{{"pid": {server.pid}, "port": 5000}}')):
            self.write(f"proj/{name}", text)
        start = "starting files: the number of a process of yours that runs now is in "
        self.assertEqual([f.text for f in waysback.starting_files(spec)], [
            f"{start}tests/status.json ({server.pid}). The copy starts without that, so that a stop in a workspace does not end yours. "
            "If you need such a file as it is, stop what runs before you start ajx, or commit it (`git add -f` when git ignores it): then a stop script that reads it in a workspace ends yours",
            f"{start}run/api, run/state and run/web ({server.pid} in the first). The copy has it too. If that is a note of your servers, a stop script that reads it in a workspace ends them: "
            'add a first [[setup]] of its own with run = "rm -f run/api run/state run/web", or stop them before you start ajx'])
        spec["setup"] = [{"run": "rm -f run/api run/state run/web"}]
        self.assertEqual(len(waysback.starting_files(spec)), 1)
        for run, want in {"./stop.sh && npm ci": 2, "make stop": 2, "npm ci": 1, "echo no stop": 1, "docker compose stop": 1, "docker stop db": 1, "cat stopwords.txt > w": 1, "npm run stop": 2, "bash -e bin/stop": 2, "./stop.sh; rm -f run/api run/state run/web": 2, "cat run/* | xargs -r kill; rm -rf run": 2, "rm -rf run; ./stop.sh": 1}.items():
            spec["setup"] = [{"run": run}, {"run": "rm -f run/api run/state run/web"}]
            self.assertEqual(len(waysback.starting_files(spec)), want, run)
        spec["setup"] = [{"run": "rm -f run/api run/state run/web"}, {"run": "./stop.sh"}]
        self.assertEqual(len(waysback.starting_files(spec)), 1)
        for name in ("run/state", "tests/status.json"):
            (self.root / "proj" / name).unlink()
        many = " ".join(map(str, range(41)))
        self.write("proj/run/mixed", f"api_pid={server.pid}\nweb {server.pid}\n{many}\n")   # nothing but the word tells
        self.write("proj/bare/HEAD", "")
        (self.root / "proj/bare/objects").mkdir()
        (self.root / "proj/bare/refs").mkdir()
        self.write("proj/bare/.pids", f"{server.pid}\n")
        self.assertRegex(waysback.starting_files(spec)[0].text, r"is in bare/.pids and run/mixed \(.* The copy has it too\.")

    def test_a_process_group_is_known_by_its_oldest_process(self):
        """`kill -- -$(cat .pids)`: who began it has ended, and a server that watches its files starts its child anew."""
        (self.root / "proj").mkdir()
        run = subprocess.run(["perl", "-e", "setpgrp(0, 0); exec @ARGV", "sh", "-c", "sleep 60 > /dev/null 2>&1 & echo $! $$"], cwd=self.root / "proj", capture_output=True, text=True, check=True)
        first, group = map(int, run.stdout.split())
        self.addCleanup(os.kill, first, 9)
        time.sleep(1.1)   # start times have whole seconds
        child = subprocess.Popen(["sleep", "60"], cwd=self.root / "proj", preexec_fn=lambda: os.setpgid(0, group))
        self.addCleanup(lambda: (child.kill(), child.wait()))
        self.assertEqual(owncopy.working_in(str(self.root / "proj")), {first: first, child.pid: child.pid, group: first})

    def test_a_build_folder_stops_the_attempt_until_setup_makes_a_new_one(self):
        self.write("proj/build/CMakeCache.txt", "CMAKE_CACHEFILE_DIR:INTERNAL=@P@/build\nCMAKE_HOME_DIRECTORY:INTERNAL=@P@\n")
        self.write("trial/task-prompt.md", "x\n")
        toml = (f'[trial]\nid = "t"\nproduct = "p"\nworkspace_root = "{self.root}/ws"\n[task]\nprompt_file = "task-prompt.md"\nfixture_dir = "../proj"\n'
                '[[verify]]\nname = "c"\nrun = "test -e started"\n[adapters.sh1]\nversion = ["true"]\n'
                'execute = ["/bin/sh", "-c", "touch started"]\n[[cells]]\nid = "a"\nharness = "sh1"\n')
        self.write("trial/trial.toml", toml)
        self.assertRegex(self.ajx("validate")[1], r"(?m)^WARNING starting files: build/CMakeCache.txt leads to")
        code, said = self.ajx("doctor")
        self.assertEqual(code, 1, said)
        self.assertRegex(said, r"FAILED starting files: build/CMakeCache.txt(?s:.*)NOT READY")
        code, said = self.ajx("run")
        self.assertEqual(code, 2, said)
        self.assertRegex(said, r"starting files: build/CMakeCache.txt leads to .*ajx starts no worker with it")
        self.write("trial/trial.toml", toml + '[[setup]]\nrun = "true"\n')
        self.assertRegex(self.ajx("run")[1], r"prepare failed: build in the workspace is empty: .*the worker was not started")
        self.assertFalse(list(self.root.rglob("started")))
        shutil.rmtree(self.root / "trial/ajx-reports")
        self.write("trial/trial.toml", toml + '[[setup]]\nrun = "rm -rf build # and cmake -S . -B build"\n')
        self.assertIn("NOTE starting files: build/CMakeCache.txt", self.ajx("doctor")[1])
        self.assertRegex(self.ajx("run")[1], r"(?m)^a-r1 .*succeeded")

    def test_the_setups_that_ajx_printed_before_go_on_working(self):
        """What main printed as cures until now stands in people's own [[setup]]: word for word, through the whole run."""
        self.assertEqual(len(SHARED["setups"]), 12)
        for case in SHARED["setups"]:
            with self.subTest(case["run"]):
                self.setUp()
                for name, text in SHARED["tools"].items():
                    self.write(f"bin/{name}", text)
                    (self.root / "bin" / name).chmod(0o755)
                self.write("proj/configure", SHARED["tools"]["configure"])
                (self.root / "proj/configure").chmod(0o755)
                for name, text in case["files"].items():
                    self.write(f"proj/{name}", text)
                self.write("trial/task-prompt.md", "x\n")
                self.write("trial/trial.toml", (
                    f'[trial]\nid = "t"\nproduct = "p"\nworkspace_root = "{self.root}/ws"\n[task]\nprompt_file = "task-prompt.md"\nfixture_dir = "../proj"\n'
                    f'[[setup]]\nrun = "{case["run"]}"\n[[verify]]\nname = "c"\nrun = "test -e started"\n[adapters.sh1]\nversion = ["true"]\n'
                    'execute = ["/bin/sh", "-c", "touch started"]\n[[cells]]\nid = "a"\nharness = "sh1"\n'))
                self.assertEqual("WARNING starting files" in self.ajx("validate")[1], "stops" in case or "said" in case)
                code, said = self.ajx("run")
                if "stops" in case:
                    self.assertRegex(said, "prepare failed: (setup command failed: .* exit=1; )?build in the workspace is empty")
                    continue
                self.assertEqual(code, 0, said)
                self.assertRegex(said, r"(?m)^a-r1 .*succeeded")

    def test_no_setup_and_no_teardown_run_when_one_would_write_in_the_persons_folder(self):
        for case in SHARED["early"]:
            with self.subTest(case["run"]):
                self.setUp()
                for name, text in case["files"].items():
                    self.write(f"proj/{name}", text)
                self.write("proj/inst/old", "x")
                self.write("proj/install_manifest.txt", "@P@/inst/old\n")
                self.write("trial/task-prompt.md", "x\n")
                self.write("trial/trial.toml", (
                    f'[trial]\nid = "t"\nproduct = "p"\nworkspace_root = "{self.root}/ws"\n[task]\nprompt_file = "task-prompt.md"\nfixture_dir = "../proj"\n'
                    f'[[setup]]\nrun = "touch {self.root}/proj/new; {case["run"]}"\n[[teardown]]\nrun = "xargs rm < install_manifest.txt"\n[[verify]]\nname = "c"\nrun = "true"\n'
                    '[adapters.sh1]\nversion = ["true"]\nexecute = ["/bin/sh", "-c", "true"]\n[[cells]]\nid = "a"\nharness = "sh1"\n'))
                here = lambda: {str(p): p.read_bytes() for p in (self.root / "proj").rglob("*") if p.is_file()}  # noqa: E731
                before = here()
                self.assertRegex(self.ajx("doctor")[1], "FAILED starting files.*no \\[\\[setup\\]\\], which could write there")
                code, said = self.ajx("run")
                self.assertEqual(code, 2, said)
                self.assertIn("ajx starts no worker with it, and no [[setup]]", said)
                spec = specmod.load(str(self.root / "trial/trial.toml"))   # what changed since is seen in the copy
                runner.Run(spec, spec["cells"][0], 1, lambda line: None).go(["prepare", "execute", "verify", "teardown"])
                state = json.loads(next(self.root.rglob("state.json")).read_text())
                self.assertRegex(state["stages"]["prepare"]["error"], "no \\[\\[setup\\]\\] and no worker was started")
                self.assertFalse(state["setup_started"])
                self.assertEqual(here(), before)
                self.doCleanups()

    def test_a_teardown_that_nothing_owes_or_that_leads_back_starts_no_command(self):
        for case in SHARED["teardowns"]:
            name, files, more, worker, steps = (case[key] for key in ("name", "files", "more", "worker", "steps"))
            with self.subTest(name):
                self.setUp()
                for file, text in {**files, "keep": ""}.items():
                    self.write(f"proj/{file}", text)
                self.write("trial/task-prompt.md", "x\n")
                self.write("trial/trial.toml", (
                    f'[trial]\nid = "t"\nproduct = "p"\nworkspace_root = "{self.root}/ws"\n[task]\nprompt_file = "task-prompt.md"\nfixture_dir = "../proj"\n{more}'
                    f'[[teardown]]\nrun = "echo x >> {self.root}/cleaned"\n[[verify]]\nname = "c"\nrun = "true"\n'
                    f'[adapters.sh1]\nversion = ["true"]\nexecute = ["/bin/sh", "-c", {json.dumps(self.fill(worker))}]\n[[cells]]\nid = "a"\nharness = "sh1"\n'))
                spec = specmod.load(str(self.root / "trial/trial.toml"))
                for stages, times, status, why in steps:
                    if not stages:   # the person sets it right
                        next(self.root.glob("ws/**/b/CMakeCache.txt")).unlink()
                    def go():
                        runner.Run(spec, spec["cells"][0], 1, lambda line: None).go((stages or "teardown").split(","))  # noqa: B023
                    _testenv.put_back(go) if (name, stages) == ("a preflight ran", "teardown") else go()   # its files are in the reports
                    state = json.loads(next(self.root.rglob("state.json")).read_text())
                    cleaned = self.root / "cleaned"
                    self.assertEqual(len(cleaned.read_text().split()) if cleaned.exists() else 0, times, stages)
                    self.assertEqual((state.get("teardown") or {}).get("status"), status, stages)
                    said = state["stages"].get("teardown", {}).get("error") or ""
                    self.assertTrue(self.fill(why) in said and bool(why) == bool(said), said)
                self.doCleanups()

    def test_an_archived_workspace_does_not_lead_to_where_it_was(self):
        for name, place in (("a", "ws/1"), ("b", "ws/lib")):
            self.write(f"archived/{name}/CMakeCache.txt", f"CMAKE_CACHEFILE_DIR:INTERNAL=@P@/{place}/b\nCMAKE_HOME_DIRECTORY:INTERNAL=@P@/{place}\n")
        self.write("proj/ws/lib/x", "")
        spec = {"task": {"fixture_dir": str(self.root / "proj")}, "setup": []}
        self.assertEqual(waysback.leads_back(spec, self.root / "archived/a", "teardown", str(self.root / "proj/ws/1")), "")
        self.assertIn("leads to", waysback.leads_back(spec, self.root / "archived/b", "teardown", str(self.root / "proj/ws/1")))

    def test_a_file_check_follows_the_links_of_the_starting_files(self):
        self.write("far/out.txt", "text")
        for folder in ("ws", "proj"):
            self.write(f"{folder}/packages/lib/out.txt", "text")
            for link, target in (("node_modules", "packages"), ("way-out", "../far"), ("out.txt", "packages/lib/out.txt")):
                (self.root / folder / link).symlink_to(target)
        (self.root / "ws/made").symlink_to("packages")   # by the worker
        (self.root / "ws/made.txt").symlink_to("packages/lib/out.txt")
        ctx = {"workspace": self.root / "ws", "spec": {"task": {"fixture_dir": str(self.root / "proj")}}}
        for pattern, count in (("node_modules/lib/out.txt", 1), ("node_modules/*/out.txt", 1), ("node*/lib/out.txt", 1), ("way-out/out.txt", 0),
                               ("way-out/*", 0), ("out.txt", 1), ("*.txt", 1), ("made/lib/out.txt", 0), ("ma*/lib/out.txt", 0),
                               ("made.txt", 0), ("*/lib/out.txt", 2), ("**/lib/out.txt", 1)):
            with self.subTest(pattern):
                self.assertRegex(FileExistsCheck().run({"path": pattern}, ctx)["detail"], rf"^{count} match")


if __name__ == "__main__":
    unittest.main()
