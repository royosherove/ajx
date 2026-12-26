"""A stop or a time limit ends docker's client only: ajx says that its container may still run. The native CLI's
cut_docker_test.go and stray_test.go hold the same cases."""

import os
import tempfile
import unittest
from pathlib import Path
from unittest import mock

import _guard  # noqa: E402  (no test starts a real agent program)

from ajx import cut_docker, util  # noqa: E402

LOOK = "look with `docker ps`"


class CutDockerTest(unittest.TestCase):
    def setUp(self):
        folder = tempfile.TemporaryDirectory()
        self.addCleanup(folder.cleanup)
        self.tmp = Path(folder.name)
        docker = self.tmp / "bin" / "docker"   # its client does not end on TERM
        docker.parent.mkdir()
        docker.write_text("#!/bin/sh\ntrap '' TERM\necho up\nsleep 60\nexit 0\n")
        docker.chmod(0o755)
        self.env = {"PATH": f"{docker.parent}{os.pathsep}{_guard.system_path()}"}

    def _named(self, line, ended=False):
        with mock.patch.object(cut_docker, "_EXACT", True), mock.patch.object(cut_docker, "_words", lambda pids: [line.replace(" ", "\0") + "\0"]):
            return [one["name"] for one in cut_docker.named([], ended)]

    def test_which_clients_are_told(self):
        for line, look in {
                "docker run --rm x": "docker ps", "/usr/bin/docker container run x": "docker ps", "docker -H unix:///a run x": "docker ps",
                "docker --context=b -D run x": "docker ps", "docker compose -f run.yml run --rm s": "docker ps", "docker-compose run s": "docker ps",
                "/x/docker-compose compose -p a run s": "docker ps", "sudo docker run x": "docker ps", "/bin/sh /x/docker run x": "docker ps",
                "podman --url u run x": "podman ps", "docker compose up --exit-code-from t": "docker ps", "docker start -a x": "docker ps",
                "docker compose -f a.yml down": "docker ps", "docker unknown x": "docker ps", "docker logs -f run": "docker ps",
                "docker exec -it -u me -e A=b box npm run x": "docker top box", "docker compose exec s sh": "docker top CONTAINER",
                "sudo -u me docker exec -iu me box x": "docker top box", "podman --url u exec box x": "podman top box",
                "docker ps": "", "docker build run": "", "docker compose build": "", "docker compose -f a pull": "", "npm run docker": "",
                "grep docker run": "", "docker --help": ""}.items():
            said = self._named(line)
            self.assertEqual((len(said), f"`{look}`" in "".join(said)), (bool(look), bool(look)), line)
        self.assertEqual(self._named("docker logs -f x", ended=True), [])   # a log that a command left open

    def test_each_cut_client_is_told_and_what_docker_can_be_asked(self):
        for lines, want in {
                "docker compose up|docker-compose compose up": ["compose:"],
                "docker compose run --rm t|docker run x|docker exec -it box sh -c x|docker exec b2 x": ["compose:", "", "exec box", "exec b2"],
                "docker exec -unode box sleep 9|docker exec -itw /x --env A=b --user=me b2 x": ["exec box", "exec b2"],
                "docker -H tcp://h exec box x": ["exec "], "docker compose -p other up": [""], "docker --context=a run x": [""], "docker logs -f x|docker start -a x": ["looks", ""], "docker wait x": ["looks"], "docker stop x": ["looks"], "podman exec box x": ["exec "],
                "docker exec --new-option v box x": ["exec "], "docker compose exec db sh": ["exec compose:"]}.items():
            with mock.patch.object(cut_docker, "_EXACT", True), mock.patch.object(cut_docker, "_words", lambda pids: [line.replace(" ", "\0") + "\0" for line in lines.split("|")]):
                self.assertEqual([one["of"] for one in cut_docker.named([])], want, lines)
        with mock.patch.object(cut_docker, "_words", lambda pids: ["docker\0compose\0up\0", "docker\0compose\0-p\0x\0up\0"]):
            self.assertEqual(len({one["name"] for one in cut_docker.named([])}), 2)   # a run keeps one row for one text
        # ps on a Mac: `-e "AUTH=Bearer part"` is two words more, and the second is no container
        with mock.patch.object(cut_docker, "_words", lambda pids: ["docker\0run\0-e\0K=part\0x\0", "docker\0--new\0part\0run\0x\0"]):
            for one, says in zip(cut_docker.named([]), ("`docker run`", "`docker`"), strict=True):   # the command is named, but no word that can be a value
                self.assertIn(says, one["name"])
                self.assertIn("cannot tell whether", one["name"])
                self.assertIn("--cleaned-by-hand", one["name"])
                self.assertNotIn("part", one["name"])
        with mock.patch.object(cut_docker, "_EXACT", False), mock.patch.object(cut_docker, "_words", lambda pids: ["docker\0exec\0-e\0AUTH=Bearer\0part\0box\0x\0"]):
            [one] = cut_docker.named([])
        self.assertEqual((one["of"], "part" in one["name"]), ("exec ", False))

    def test_which_worker_starts_through_docker(self):
        for words, said in {"docker exec -i c": True, "sudo docker exec c": True, 'ssh h docker exec c "$@"': True, "docker run --rm x": True,
                            "nice": False, "ssh docker": False, "ssh docker cd /x": False, "ssh docker docker exec c": True, "sudo -u docker docker exec c": True, "sudo -u docker env A=b": False, "docker build .": False}.items():
            self.assertEqual(bool(cut_docker.worker(words.split())), said, words)

    def test_a_cut_docker_run_is_named(self):
        for command, named in {"docker -H tcp://u:pass-word@h run --rm x": 1, "docker run x | cat": 1, "docker run x & wait": 1, "docker logs -f x": 1, "docker build x": 0}.items():
            said = []
            self.assertTrue(util.run_shell(command, self.tmp, timeout=1, env=self.env, stray=said.append)["timed_out"])
            self.assertEqual([(one["pid"], LOOK in one["name"] and "pass-word" not in one["name"]) for one in said], [(0, True)] * named, command)

    def test_one_in_the_background_that_a_later_stop_ends(self):
        left = []
        util.run_shell("docker run x >/dev/null & sleep 0.5", self.tmp, env=self.env, left=left)
        self.assertEqual([LOOK in one["name"] for one in left[0].stop()], [True])

    def test_a_cut_worker(self):
        for name, argv in {"itself": [str(self.tmp / "bin" / "docker"), "run", "x"], "shell": ["/bin/sh", "-c", "docker run x & wait"]}.items():
            said = []
            util.run_streaming(argv, self.tmp, self.tmp / "o", self.tmp / "e", 1.5, env=self.env, record=self.tmp / f"{name}.process.json", stray=said.append)
            self.assertEqual([LOOK in one["name"] for one in said], [True], name)
            self.assertEqual(cut_docker.on_record(self.tmp / f"{name}.process.json"), said)


if __name__ == "__main__":
    unittest.main()
