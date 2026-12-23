"""The exit code of the docker client is not the worker's or the command's: ajx asks Docker what became of the
container or of the command. The native CLI's settle_test.go and docker_runner_test.go hold the same cases."""

import json
import threading
import time
import types
import unittest
from unittest import mock

import _guard  # noqa: F401, E402  (no test starts a real agent program)

import test_docker_runner as stand_in  # noqa: E402
import test_environments as fakes  # noqa: E402
from ajx import environments as envmod, runner as runmod, spec as specmod  # noqa: E402
from ajx.builtin.generic import DockerRunner  # noqa: E402
from ajx.util import read_json  # noqa: E402


def event(action, known, code=""):
    return json.dumps({"Action": action, "Actor": {"Attributes": {"execID": known, "exitCode": code}}}) + "\n"


class CommandInAContainerTest(fakes.TempTest):
    def setUp(self):
        super().setUp()
        self.engine = fakes.FakeDocker()
        self.client = None
        for patch in (mock.patch.object(envmod, "_tail_process", side_effect=self.process),
                      mock.patch.object(envmod, "_LOST_WAIT", 0.3)):
            patch.start()
            self.addCleanup(patch.stop)
        self.said = []
        self.runner = fakes.FakeRunner(fakes.profile(self.base), self.engine)
        self.ctx = {**fakes.context(self.root), "log": self.said.append}
        self.handle = fakes.persist(self.runner, self.ctx)
        self.runner.prepare(self.ctx)
        self.container = self.engine.containers[self.handle["name"]]
        self.asked = 0

    def process(self, argv, cwd, timeout, env):
        if self.client:
            return {**fakes.result(""), "exit_code": self.client[0], "stderr": self.client[1]}
        if argv[-1].startswith("printf 'system='"):
            uid, gid = self.engine._option(argv, "--user").split(":")
            return fakes.result(f"system=Linux\nrelease=synthetic\nmachine=x86_64\nuid={uid}\ngid={gid}\n"
                                "CapEff:=0000000000000000\nNoNewPrivs:=1\nSeccomp:=2\nsupervisor_uid=0\n"
                                "interface=lo\nos_ID=synthetic-linux\n")
        return fakes.result("synthetic-tool 1.0\n" if "version" in argv[-1] else "")

    def mine(self, code=None):
        text = event(f"exec_create: /bin/sh -c x {self.runner._started['mark']} /bin/sh", "mine")
        return text + (event("exec_die", "mine", str(code)) if code is not None else "")

    def shell(self, code, stderr="", events=None, timeout=5):
        self.client, self.engine.events = (code, stderr), events
        return self.runner.shell("x", self.ctx, timeout=timeout)

    def refused(self, problem, *args):
        with self.assertRaisesRegex(envmod.EnvironmentError, problem):
            self.shell(*args)

    def test_the_commands_own_exit_code_counts(self):
        other = event("exec_create: sh ajx-env-other", "other")
        for name, args, wanted in (
                ("ended as the client says", (3, "", lambda: self.mine(3)), 3),
                ("the client lost Docker", (1, "error during connect: EOF", lambda: self.mine(0)), 0),
                ("another command", (0, "", lambda: other + self.mine(1) + event("exec_die", "other", "0")), 1),
                ("the log does not name it", (0, "", lambda: event("exec_die", "long", "5")), 5),
                ("own words that sound like Docker, no longer named",
                 (1, "write: broken pipe\nunexpected EOF", lambda: event("exec_die", "sounds", "1")), 1),
                ("two ended and none is named, ours well",
                 (0, "", lambda: event("exec_die", "u1", "0") + event("exec_die", "u2", "7")), 0),
                ("an engine without a log", (0,), 0),
                ("a failure there", (7,), 7),
                ("killed, the container lives", (137, "", lambda: self.mine(137)), 137)):
            with self.subTest(name):
                self.assertEqual(self.shell(*args)["exit_code"], wanted)

    def test_a_command_that_outlives_its_client_is_waited_for(self):
        def events():
            self.asked += 1
            self.container["ExecIDs"] = ["mine"] if self.asked < 8 else None
            return self.mine() if self.asked < 8 else self.mine(1)
        result = self.shell(0, "", events)
        self.assertEqual(result["exit_code"], 1)
        self.assertIn("waited for the end of the command", result["docker_note"])
        self.assertIn("the command still runs in the container", self.said[0])

        def runs():
            self.container["ExecIDs"] = ["mine"]
            return self.mine()
        result = self.shell(0, "", runs, timeout=1)
        self.assertEqual((result["timed_out"], result["exit_code"]), (True, None))
        self.assertTrue(result["environment_abort"]["confirmed"])

    def test_a_shell_that_somebody_has_open_is_not_the_command(self):
        self.container["ExecIDs"] = ["theirs"]
        self.assertEqual(self.shell(1, "", lambda: event("exec_die", "mine", "1"))["exit_code"], 1)

        def events():
            self.asked += 1
            if self.asked < 4:
                self.container["ExecIDs"] = ["long"]
                return event(f"exec_create: sh {self.runner._started['mark']}", "long")
            self.container["ExecIDs"] = ["theirs"]
            return event("exec_die", "long", "0") + event("exec_die", "other", "9")
        self.assertEqual(self.shell(0, "", events)["exit_code"], 0)

    def test_the_id_of_a_long_command_is_learned_while_it_runs(self):
        docker = self.root / "docker"
        (self.root / "log").write_text(self.mine() if self.runner._started else "")
        docker.write_text(f"#!/bin/sh\ncat {self.root}/log\n")
        docker.chmod(0o755)
        started = {**self.runner._started, "id": None, "enough": threading.Event()}
        with mock.patch.object(envmod, "_LEARN_IN", 0.05):
            envmod.EnvironmentRunner._learn(self.runner, [str(docker)], started)
            for _ in range(200):
                if started["id"]:
                    break
                time.sleep(0.05)
        self.assertEqual(started["id"], "mine")

    def test_the_log_is_read_as_a_stream_and_may_come_late(self):
        """After a wait too: the command is no longer live, and its end is not in the log yet. It is added after the
        look that finds the command gone, and the next look comes when the stream has brought it: no clock decides."""
        path, docker = self.root / "log", self.root / "docker"
        path.write_text(self.runner._started and self.mine())
        docker.write_text(f"#!/bin/sh\nexec tail -n +1 -f {path}\n")
        docker.chmod(0o755)
        self.engine.events, began, logs, gone = None, time.monotonic(), [], []
        find = self.engine.call

        def call(args, **kwargs):
            if args[:2] == ["container", "inspect"]:
                self.container["ExecIDs"] = ["mine"] if time.monotonic() - began < 3.5 else None
                if not self.container["ExecIDs"] and not gone:
                    gone.append("exec_die" in logs[0].text())
                    with open(path, "a", encoding="utf-8") as log:
                        log.write(event("exec_die", "mine", "4"))
            return find(args, **kwargs)

        def rest(seconds):
            time.sleep(min(seconds, 0.1))
            end = time.monotonic() + 30
            while gone and "exec_die" not in logs[0].text() and time.monotonic() < end:
                time.sleep(0.01)

        def follow(*_):
            logs.append(envmod._EventLog([str(docker)], "c"))
            return logs[0]
        self.engine.call = call
        self.client = (0, "")
        with mock.patch.object(fakes.FakeRunner, "_events", follow), \
                mock.patch.object(envmod, "time", types.SimpleNamespace(**{**vars(time), "sleep": rest})), \
                mock.patch.object(self.runner, "wrap", lambda argv, ctx, env: argv):
            self.assertEqual(self.runner.shell("x", self.ctx, timeout=20)["exit_code"], 4)
        self.assertEqual(gone, [False])

    def test_without_a_log_the_id_is_the_only_new_command_that_runs(self):
        docker = self.root / "docker"
        docker.write_text("#!/bin/sh\ncase $* in *events*) exit 1 ;; *) echo '[\"old\",\"mine\"]' ;; esac\n")
        docker.chmod(0o755)
        started = {**self.runner._started, "id": None, "others": {"old"}, "enough": threading.Event()}
        with mock.patch.object(envmod, "_LEARN_IN", 0.05):
            envmod.EnvironmentRunner._learn(self.runner, [str(docker)], started)
            for _ in range(200):
                if started["id"]:
                    break
                time.sleep(0.05)
        self.assertEqual(started["id"], "mine")
        self.runner._started = started
        self.runner.hurry()  # a stop: nobody looks any more
        self.assertTrue(started["enough"].is_set())

    def test_a_command_that_ended_in_time_is_no_time_limit(self):
        self.runner._started = None

        def late():
            time.sleep(1.2)
            return self.mine(0)
        self.assertEqual(self.shell(0, "", late, timeout=1)["exit_code"], 0)

    def test_a_command_without_an_end_of_its_own_is_no_answer(self):
        self.refused("Docker does not say how the command ended", 1, "Cannot connect to the Docker daemon at unix:///x")
        self.refused("lost before the command was started", 1, "error during connect: EOF", self.mine)
        self.refused("Docker does not say how", 0, "", lambda: event("exec_die", "v1", "5") + event("exec_die", "v2", "7"))
        def theirs():
            self.container["ExecIDs"] = ["theirs"]
            return ""
        with self.assertRaisesRegex(envmod.EnvironmentError, "Docker does not say which command still runs"):
            self.shell(0, "", theirs, timeout=2)
        self.container["ExecIDs"] = None
        self.refused("Docker could not start the command: OCI", 126, "OCI runtime exec failed: exec failed: cannot fork")

        def restarted():
            self.container["State"]["StartedAt"] = "2026-02-02T00:00:00Z"
            return self.mine(137)
        self.refused("the container was restarted", 137, "", restarted)

        def silent():
            self.engine.unreachable = True
            return ""
        self.refused("Docker gave no answer after the connection to it was lost", 1, "unexpected EOF", silent)

    def test_a_docker_that_is_away_when_the_time_limit_passes_gives_no_verdict(self):
        def silent():
            self.engine.unreachable = True
            return ""
        self.client, self.engine.events = (1, ""), silent
        with mock.patch.object(envmod, "_LOST_WAIT", 60), \
                self.assertRaisesRegex(envmod.EnvironmentError, "Docker gave no answer"):
            self.runner.shell("x", self.ctx, timeout=1)

    def test_a_client_that_was_killed_does_not_give_the_command_its_signal(self):
        self.refused("Docker does not say how the command ended", -9)
        self.assertFalse(self.runner.gone(self.ctx))
        self.engine.containers.clear()
        self.assertTrue(self.runner.gone(self.ctx))

    def test_a_container_that_is_gone_is_no_failure_of_the_command(self):
        def removed():
            self.engine.containers.clear()
            return self.mine(137)
        self.refused("the container was gone before the end of the command", 137, "", removed)

    def test_a_stopped_container(self):
        def stopped():
            self.container["State"]["Running"] = False
            return self.mine(137)
        self.refused("the container was stopped, restarted or removed", 137, "", stopped)


class WorkerInTheDockerRunnerTest(stand_in.StandInDockerCase):
    def run_with(self, mode):
        (self.docker / mode).touch()
        logs = []
        path = stand_in.write_trial(self.root, ["sh", "-c", "echo whole > out"])
        path.write_text(path.read_text() + '[[verify]]\nname = "whole"\nrun = "grep whole out"\n')
        spec = specmod.load(path)
        run = runmod.Run(spec, spec["cells"][0], 1, logs.append)
        with mock.patch.object(DockerRunner, "lost_wait", 0.5):
            run.go(["prepare", "execute", "verify", "teardown"])
        self.assertEqual(self.alive(), [])
        return run, read_json(run.run_dir / "verify.json"), "\n".join(logs)

    def test_a_worker_that_outlives_its_client_is_waited_for(self):
        run, verify, said = self.run_with("cut")
        self.assertEqual((run.status("execute"), run.state["execute"]["exit_code"], verify["outcome"]), ("done", 0, "succeeded"))
        self.assertIn("the worker still runs in its container", said)
        self.assertIn("ajx waited", run.state["execute"]["docker_note"])

    def test_a_worker_without_an_end_is_not_judged(self):
        for mode, problem in (("no-program", "the worker never started in its container: Error response from daemon: exec: no such"),):
            run, verify, said = self.run_with(mode)
            self.assertEqual((run.status("execute"), run.state["execute"]["exit_code"], verify["outcome"]), ("error", None, "not_run"))
            self.assertIn("could not check: " + problem, verify["checks"][0]["detail"])
            self.assertIn(problem, said)

    def test_a_docker_that_gives_no_answer(self):
        run, verify, said = self.run_with("lost")
        self.assertEqual((run.status("execute"), verify["outcome"]), ("error", "not_run"))
        self.assertRegex(said, "Docker gave no answer for \\d seconds")

    def test_an_odd_answer_is_no_state(self):
        docker = DockerRunner({"image": "img:1"})
        docker.lost_wait = 0.3
        for answer in ("null", "{}", "[]", "no json"):
            with mock.patch("ajx.builtin.generic._docker", return_value=(0, answer, "")):
                proc = {"exit_code": 7, "timed_out": False}
                problem = docker.settle_worker({}, ["docker", "start", "-a", "-i", "x"], self.root / "none", proc, float("inf"))
                self.assertIn("Docker gave no answer", problem)
                self.assertEqual(proc["exit_code"], 7)

    def test_dockers_words_name_no_known_secret(self):
        from ajx import known_values, util
        known_values.note("DT_TOKEN", "tok-docker-truth-1")
        said = []
        util.say({"log": said.append}, 'exec: "tok-docker-truth-1": not found')
        self.assertEqual(said, ['exec: "<redacted>": not found'])

    def test_a_restart_policy_is_refused(self):
        from ajx.builtin.generic import _without_removal
        args = ["--rm=1", "--name", "img", "--restart", "no"]
        self.assertEqual(_without_removal(["--rm", "-i", *args, "img", "--rm", "--restart=always"], args, "img"),
                         ["-i", "--name", "img", "--restart", "no", "img", "--rm", "--restart=always"])
        for args in (["--name", "img", "--restart=always"], ["--restart", "on-failure:2"]):
            with self.assertRaisesRegex(RuntimeError, "takes no restart policy"):
                _without_removal(["--rm", *args, "img"], args, "img")


if __name__ == "__main__":
    unittest.main()
