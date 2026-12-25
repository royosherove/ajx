"""A stop or a time limit ends docker's client only: ajx says that its container may still run. The native CLI's
cut_docker_test.go and stray_test.go hold the same cases."""

import tempfile
import unittest
from pathlib import Path

import _guard  # noqa: F401, E402  (no test starts a real agent program)

from ajx import cut_docker, util  # noqa: E402

LOOK = "look with `docker --host 'unix:///x y' ps`"


class CutDockerTest(unittest.TestCase):
    def setUp(self):
        folder = tempfile.TemporaryDirectory()
        self.addCleanup(folder.cleanup)
        self.tmp = Path(folder.name)
        docker = self.tmp / "bin" / "docker"   # its client does not end on TERM
        docker.parent.mkdir()
        docker.write_text("#!/bin/sh\ntrap '' TERM\necho up\nsleep 60\nexit 0\n")
        docker.chmod(0o755)
        self.env = {"PATH": f"{docker.parent}:/usr/bin:/bin", "DOCKER_HOST": "unix:///x y"}

    def test_which_words_start_a_container(self):
        for line, look in {
                "docker run --rm x": "docker ps", "/usr/bin/docker container run x": "docker ps", "docker -H unix:///a run x": "docker -H unix:///a ps",
                "docker --context=b -D run x": "docker --context=b -D ps", "docker compose -f run.yml run --rm s": "docker ps", "docker-compose run s": "docker ps",
                "/x/docker-compose compose -p a run s": "docker ps", "sudo docker run x": "docker ps", "/bin/sh /x/docker run x": "docker ps",
                "podman run x": "podman ps", "docker exec c npm run x": "", "docker ps": "", "docker build run": "", "docker compose up": "",
                "docker compose exec s run": "", "docker start -a run": "", "npm run docker": "", "docker logs -f run": ""}.items():
            found = cut_docker._RUN.match(line.replace(" ", "\0") + "\0")
            self.assertEqual(" ".join([found[1], *found[2].split("\0")[:-1], "ps"]) if found else "", look, line)

    def test_a_cut_docker_run_is_named(self):
        for command, named in {"docker run --rm x": 1, "docker run x | cat": 1, "docker run x & wait": 1, "docker logs -f x": 0}.items():
            said = []
            self.assertTrue(util.run_shell(command, self.tmp, timeout=1, env=self.env, stray=said.append)["timed_out"])
            self.assertEqual([(one["pid"], LOOK in one["name"]) for one in said], [(0, True)] * named, command)

    def test_one_in_the_background_that_a_later_stop_ends(self):
        left = []
        util.run_shell("docker run x >/dev/null & sleep 0.5", self.tmp, env=self.env, left=left)
        self.assertEqual([LOOK in one["name"] for one in left[0].stop()], [True])

    def test_a_cut_worker(self):
        for name, argv in {"itself": [str(self.tmp / "bin" / "docker"), "run", "x"], "shell": ["/bin/sh", "-c", "docker run x & wait"]}.items():
            said = []
            util.run_streaming(argv, self.tmp, self.tmp / "o", self.tmp / "e", 1.5, env=self.env, record=self.tmp / f"{name}.process.json", stray=said.append)
            self.assertEqual([LOOK in one["name"] for one in said], [True], name)


if __name__ == "__main__":
    unittest.main()
