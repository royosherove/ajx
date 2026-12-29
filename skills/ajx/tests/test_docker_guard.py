"""The script that stands before docker (assets/docker-guard.sh), alone: docker_guard.json has the words, and a docker for tests. The lists behind
it are asked in both CLIs by TestParityDockerGuard, with the same table."""
import json
import re
import subprocess
import tempfile
import unittest
from pathlib import Path

import _guard  # noqa: F401
from ajx import docker_guard, util

HERE = Path(__file__).resolve().parent
TABLE = json.loads((HERE / "docker_guard.json").read_text(encoding="utf-8"))


class DockerGuardTest(unittest.TestCase):
    def setUp(self):
        tmp = tempfile.TemporaryDirectory()
        self.addCleanup(tmp.cleanup)
        self.dir = Path(tmp.name).resolve()
        self.real, self.state = self.dir / "real", self.dir / "d"
        for folder in (self.real, self.state):
            folder.mkdir()
        self.put(self.real / "docker", TABLE["docker"].replace("HERE", str(self.dir)))
        self.put(self.real / "docker-compose", '#!/bin/sh\nexec "$(dirname "$0")/docker" compose "$@"\n')

    def put(self, path, text):
        path.write_text(text, encoding="utf-8")
        path.chmod(0o755)

    def run_it(self, command, at="teardown", theirs="container shop-db-1\nvolume shop_data\nnetwork devnet\n", stdin="", since=""):
        guard = self.dir / "it's a guard"
        guard.mkdir(exist_ok=True)
        for name, text in TABLE["theirs"].items():
            (self.state / name).write_text(text, encoding="utf-8")
        for name in ("docker", "docker-compose"):
            quoted = str(guard).replace("'", "'\\''")
            self.put(guard / name, f"#!/bin/sh\najx_dir='{quoted}' ajx_at={at} ajx_since='{since}'\n" + (HERE.parent / "assets" / "docker-guard.sh").read_text(encoding="utf-8"))
        (guard / "theirs").write_text(theirs, encoding="utf-8")
        (guard / "held").unlink(missing_ok=True)
        done = subprocess.run(["/bin/sh", "-c", 'PATH="$1:$2:$PATH"; ' + command, "sh", str(guard), str(self.real)], input=stdin, capture_output=True, text=True, timeout=60)
        held = (guard / "held").read_text(encoding="utf-8").strip() if (guard / "held").exists() else ""
        self.assertEqual([p.name for p in guard.iterdir() if p.is_dir()], [], "a folder of the script stays")
        return done, held, (self.state / "c").read_text(encoding="utf-8") == TABLE["theirs"]["c"]

    def test_what_is_not_run(self):
        for at, command, want in TABLE["script"]:
            with self.subTest(command=command, at=at):
                done, held, there = self.run_it(command, at, stdin="services: {}\n")
                self.assertEqual(held, want, done.stderr)
                self.assertEqual(done.returncode == 1 and "ajx did not run this" in done.stderr, bool(want), done.stderr)
                self.assertTrue(there or not want)

    def test_a_full_disk_and_a_list_that_is_gone(self):
        done, held, there = self.run_it("ulimit -f 0; docker compose -p shop down -v")
        self.assertTrue(there and done.returncode, done.stderr)
        done, held, there = self.run_it('rm "$1/theirs"; docker compose -p shop down -v || true')
        self.assertEqual((held, there), ("lost", True), done.stderr)

    def test_the_shell_of_macos_can_read_it(self):
        script = re.sub(r"#.*", "", (HERE.parent / "assets" / "docker-guard.sh").read_text(encoding="utf-8"))
        for found in re.finditer(r"\$\((?!\()", script):   # bash 3.2 takes the ) of a case in there for the end
            depth = 0
            for end in range(found.start() + 1, len(script)):
                depth += {"(": 1, ")": -1}.get(script[end], 0)
                if not depth:
                    break
            self.assertNotRegex(script[found.start():end], r"\bcase\b")

    def test_all_else_comes_as_it_was_typed(self):
        done, held, _ = self.run_it("docker cp 'a  b' '' '*' \"it's\"; echo $?")
        self.assertEqual((done.stdout, held), ("<cp><a  b><><*><it's>7\n", ""))

    def test_a_variable_of_the_person_comes_as_it_was(self):
        script = (HERE.parent / "assets" / "docker-guard.sh").read_text(encoding="utf-8")
        names = {*re.findall(r"(?:^|[\s;(])(\w+)=", script, re.M), *re.findall(r"^ *for (\w+)", script, re.M)} - {"IFS", "AJX_DOCKER_BEEN", "AJX_DOCKER_ASKS", "COMPOSE_PROGRESS"}
        self.assertEqual({name for name in names if not name.startswith("ajx_") and name not in ("label", "status", "dangling", "since")}, set())
        self.put(self.real / "docker", '#!/bin/sh\necho "$group $file $me $a $n"\n')
        done, *_ = self.run_it("export group=payments file=f me=m a=a n=n; docker compose up -d")
        self.assertEqual(done.stdout, "payments f m a n\n", done.stderr)

    def test_a_wrapper_that_runs_the_next_docker_which_is_not_its_own(self):
        own = self.dir / "own"
        own.mkdir()
        self.put(own / "docker", '#!/bin/bash\nIFS=$\'\\n\'\nfor each in $(type -ap docker); do [ "$each" -ef "$0" ] || exec "$each" "$@"; done\n')
        done, held, _ = self.run_it(f'PATH="$1:{own}:$2:$PATH"; docker login; docker compose -p shop down -v')
        self.assertEqual((done.stdout, held), ("<login>", "container shop-db-1, volume shop_data"), done.stderr)

    def test_dockers_that_call_each_other_end(self):
        other = self.dir / "other"
        other.mkdir()
        self.put(other / "docker", '#!/bin/sh\nexec docker "$@"\n')
        done, *_ = self.run_it(f'PATH="$1:{other}:{other}:$2:$PATH"; docker login')
        self.assertEqual(done.stdout, "<login>", done.stderr)
        done, *_ = self.run_it(f'PATH="$1:{other}:/nowhere"; docker login')
        self.assertEqual((done.returncode, done.stderr), (127, "docker: not found\n"))

    def test_docker_that_does_not_answer(self):
        (self.state / "off").touch()
        done, held, _ = self.run_it("docker compose -p shop down -v")
        self.assertEqual((done.returncode, held, done.stderr), (1, "", "Cannot connect to the Docker daemon\n"))   # its own words and answer
        (self.dir / "it's a guard" / "silent").touch()
        done, held, _ = self.run_it("docker compose -p shop down -v")
        self.assertEqual((done.returncode, held, done.stderr), (1, "", "Cannot connect to the Docker daemon\n"))
        (self.state / "off").unlink()   # it is back: whose the things are is not known
        self.assertEqual(self.run_it("docker compose -p shop down -v")[1], "silent")
        for since, want in (("2026-01-01T00:00:00Z", ""), ("2026-01-01T01:30:00+02:00", ""), ("2025-12-31T00:00:00Z", ""), ("2026-01-01T00:00:01Z", "container shop-db-1, volume shop_data"), ("2025-12-31T23:30:00-01:00", "container shop-db-1, volume shop_data")):
            with self.subTest(since=since):   # the age tells where a docker may be another one, or is on only now
                self.assertEqual(self.run_it("docker -H unix:///x compose -p shop down -v", since=since)[1], want)

    def test_docker_made_it_while_a_command_of_the_worker_ran(self):
        for case in TABLE["calls"]:
            with self.subTest(case["name"]):
                self.assertEqual(docker_guard._worker_made(case["calls"], util.parse_ts(case["made"]).timestamp(), "w1", ""), case["want"])


if __name__ == "__main__":
    unittest.main()
