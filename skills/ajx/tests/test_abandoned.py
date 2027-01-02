"""An attempt whose ajx is gone is never "running"; the same table as internal/runner/abandoned_test.go."""

import json
import os
import socket
import sys
import tempfile
import unittest
from pathlib import Path
from unittest import mock

sys.path.insert(0, str(Path(__file__).resolve().parents[1] / "lib"))

import _guard  # noqa: F401, E402  (no test starts a real agent program)
from ajx import abandoned, envcheck, left_worker, leftover, runner, util, worker_owner  # noqa: E402
from ajx.util import now, write_json  # noqa: E402


class AbandonedTest(unittest.TestCase):
    def test_only_a_lock_that_an_ajx_at_work_could_hold_counts(self):
        def lock(host, pid, at):
            return json.dumps({"host": host, "pid": pid, "at": at, "started": worker_owner.process_start(pid)[0]})

        plan = {"cells": [{"id": "a", "harness": "h"}], "trial": {"order_seed": 0, "repetitions": 1}, "task": {}, "path": "/nowhere/trial.toml", "setup": [], "preflight": [], "verify": [], "teardown": []}
        here, dead = socket.gethostname(), (1 << 22) + 7  # above the highest pid of either system
        for what, text, gone in (
                ("no lock", None, True),
                ("an empty lock", "", True),
                ("the lock of a dead ajx", lock(here, dead, "2026-01-02T09:59:59.000Z"), True),
                ("the ajx that began the stage", lock(here, os.getpid(), "2026-01-02T09:59:59.000Z"), False),
                ("another process that has its pid now", json.dumps({"host": here, "pid": os.getpid(), "started": "1",
                                                                     "at": "2026-01-02T09:59:59.000Z"}), True),
                ("an ajx that came later", lock(here, os.getpid(), "2026-01-02T10:00:01.000Z"), True),
                ("a live ajx, no time", lock(here, os.getpid(), ""), False),
                ("another machine", lock("elsewhere", dead, "2026-01-02T10:00:01.000Z"), False),
                ("a lock that was cut", "{", True),  # a full disk or a crash: it proves no ajx at work
                ("a lock with no record in it", "{}", True)):
            with self.subTest(what), tempfile.TemporaryDirectory() as temp:
                run = Path(temp) / "runs" / "a-r1"
                run.mkdir(parents=True)
                if text is not None:
                    (Path(temp) / ".lock").write_text(text)
                state = {"stages": {"prepare": {"status": "done"},
                                    "execute": {"status": "running", "started_at": "2026-01-02T10:00:00.000Z"}}}
                write_json(run / "state.json", state)
                found = abandoned.look(run, state)
                self.assertEqual(bool(found), gone)
                if found:
                    self.assertIn("cannot tell whether its worker still runs; its cleanup did not run. Repair it with: "
                                  "ajx run 't' --runs a-r1", abandoned.text(found, "a-r1", abandoned.repair(found, plan, "t", temp, "a-r1", True)))
                    # the trial file is not where it was: whether it names this folder is not known
                    self.assertEqual(abandoned.repair(found, None, "", temp, "a-r1", True), f"Repair it with: ajx run <trial> --output '{temp}' --runs a-r1")
                write_json(run / "state.json", {"stages": {"execute": {"status": "done"}}})
                self.assertIsNone(abandoned.look(run, state), "it finished between the two reads")

    def test_a_run_without_its_lock_file_is_not_abandoned(self):  # it still holds its second lock
        with tempfile.TemporaryDirectory() as temp:
            run, lock = Path(temp) / "runs" / "a-r1", runner.acquire_lock(temp)
            run.mkdir(parents=True)
            state = {"stages": {"execute": {"status": "running", "started_at": now()}}}
            write_json(run / "state.json", state)
            for text in (None, "", "{", "{}"):
                (Path(temp) / ".lock").unlink(missing_ok=True)
                if text is not None:
                    (Path(temp) / ".lock").write_text(text)
                self.assertIsNone(abandoned.look(run, state), text)
            runner.release_lock(lock)
            self.assertTrue(abandoned.look(run, state))

    def test_what_is_left_of_a_journey_that_was_cut(self):  # the same table as internal/runner/abandoned_test.go
        plan = {"cells": [{"id": "a", "harness": "h"}], "trial": {"order_seed": 0, "repetitions": 1}, "task": {}, "path": "/nowhere/trial.toml", "setup": [], "preflight": [], "verify": [], "teardown": []}
        box, nothing = {"backend": "container"}, "nothing of it is left to clean up"
        for teardown, environment, end, call, want in (
                ("ok", None, None, True, " --stages release,archive"),
                ("ok", None, None, False, nothing),
                ("failed", box, None, True, " --stages teardown,release,archive"),
                ("failed", None, None, False, " --stages teardown,release,archive"),
                ("ok", box, None, False, " --stages release,archive"),
                ("ok", box, {"confirmed": True}, False, nothing)):
            with self.subTest(teardown=teardown, environment=environment, end=end, call=call), tempfile.TemporaryDirectory() as temp:
                run = Path(temp) / "runs" / "a-r1"
                run.mkdir(parents=True)
                state = {"stages": {**{name: {"status": "done"} for name in ("prepare", "execute", "teardown")},
                                    "narrate": {"status": "running", "at": "2026-01-02T10:00:00.000Z"}},
                         "teardown": {"status": teardown}, "environment": environment, "environment_cleanup": end,
                         "worker_cleanup": {"status": "stopped", "confirmed": True}}
                write_json(run / "state.json", state)
                if call:
                    write_json(run / "narrate.process.json", {})
                found = abandoned.look(run, state)
                said = abandoned.text(found, "a-r1", abandoned.repair(found, plan, "t", temp, "a-r1", True, "The trial"))
                self.assertTrue(said.endswith(want), said)
                self.assertEqual("may still run;" in said, call, said)
                self.assertEqual("its cleanup ran" in said, teardown == "ok", said)

    def test_only_docker_ends_a_worker_in_a_container(self):  # the same table as internal/runner/abandoned_test.go
        gone, silent = "Error response from daemon: No such container: x", "Cannot connect to the Docker daemon"
        here, runs, unsure, ended = {"DOCKER_CONTEXT": "here"}, worker_owner.RUNS, worker_owner.NOT_CERTAIN, worker_owner.HAS_ENDED
        for i, (env, host, says, problem, worker, words) in enumerate((   # host: what this shell names
                (here, "", "", silent, unsure, "end it with `docker --context here rm -f ID` once docker answers"),
                (here, "tcp://other", "", silent, unsure, "is gone for good, type `rm "),
                (here, "tcp://other", "true", "", runs, "still runs: end it with `docker --context here rm -f ID`"),
                ({"DOCKER_CONTEXT": "default"}, "tcp://other", "true", "", runs, "`env -u DOCKER_HOST docker --context default rm -f ID`"),
                ({"DOCKER_HOST": "unix:///a b"}, "tcp://other", "true", "", runs, "`docker --host 'unix:///a b' rm -f ID`"),
                ({"DOCKER_HOST": "tcp://bob:apw@far:1"}, "tcp://other", "", f"{silent} at tcp://bob:apw@far:1", unsure, "`docker --host tcp://bob@far:1 rm -f ID`"),   # an older ajx recorded the password
                (here, "tcp://other", "", gone, ended, ""),
                (here, "", "false", "", ended, ""),
                (None, "", "", gone, unsure, "which docker made it is not on record"),   # an older ajx
                (None, "", "true", "", runs, "`docker rm -f ID`"),
                ("broken", "", "", gone, unsure, "its container record cannot be read"))):
            with self.subTest(env=env, host=host, says=says, problem=problem), tempfile.TemporaryDirectory() as temp:
                run = Path(temp) / "out" / "runs" / "a-r1"
                run.mkdir(parents=True)
                (Path(temp) / "docker").write_text("""#!/bin/sh
[ "$DOCKER_CONTEXT$DOCKER_HOST" = "$WANT" ] || { echo "No such container, for another docker was asked" >&2; exit 1; }
[ -z "$SAID" ] || { echo "$SAID"; exit 0; }
echo "$PROBLEM" >&2; exit 1
""")
                (Path(temp) / "docker").chmod(0o755)
                left_worker._SAID.clear()
                mark = {"status": "running", "at": "2026-01-02T10:00:00.000Z"}
                state = {"stages": {"prepare": {"status": "done"}, "execute": mark}, "execute": {"started_at": "2026-01-02T10:00:00.000Z", "runner_stop": None},
                         "worker_cleanup": {"status": "stopped", "confirmed": True}}   # as an older ajx left it
                write_json(run / "state.json", state)
                write_json(run / "execute.process.json", {"version": 1, "pid": 99999999, "token": "a" * 64, "socket": "/x/control.sock", "stopped": True})
                cid, want = f"{(1 << 60) + i:064x}", host if not isinstance(env, dict) else next(iter(env.values())).replace(":apw@", "@")
                (run / "runner.container.json").write_text("{" if env == "broken" else json.dumps({"id": cid, **({"env": env} if env else {})}))
                with mock.patch.dict(os.environ, {"PATH": f"{temp}{os.pathsep}{os.environ['PATH']}", "DOCKER_HOST": host, "WANT": want, "SAID": says, "PROBLEM": problem}):
                    self.assertEqual(abandoned.look(run, state)["worker"], worker)
                    said = leftover.cleanup_owed(run, state).replace(cid[:12], "ID")
                    self.assertTrue(words in said and bool(words) == bool(said), said)
                    lines = []
                    self.assertEqual(left_worker.end(run.parent.parent, None, lines.append), (0, int(bool(words))))
                    self.assertEqual(len(lines), int(bool(words)))
                    self.assertNotIn("apw", said + "".join(lines))
                    mark["status"], state["stages"]["narrate"] = "done", {"status": "running", "at": "2026-01-02T11:00:00.000Z"}   # of its journey
                    write_json(run / "state.json", state)
                    found = abandoned.look(run, state)
                    self.assertEqual((found["worker"], found["call"]), (ended, bool(words)))

    def test_an_address_of_docker_without_its_password(self):   # the same in internal/util/shell_test.go
        for address, want in (("tcp://bob:a:p%40w@far:2376", "tcp://bob@far:2376"), ("ssh://bob:apw@far", "ssh://bob@far"), ("tcp://:apw@far:1", "tcp://@far:1"),
                              ("tcp://bob:a@b@far:1", "tcp://bob@far:1"), ("ssh://bob@far:22", "ssh://bob@far:22"), ("tcp://far:2376", "tcp://far:2376"), ("unix:///run/a b.sock", "unix:///run/a b.sock"), ("", ""),
                              ("bob:apw@far:1", "bob@far:1"), ("far:2376", "far:2376"), ("bob@far:1", "bob@far:1"), ("/run/a:b@sock", "/run/a:b@sock"),
                              ("tcp://bob@example.com:apw@far:1", "tcp://bob@example.com@far:1"), ("unix:///run/a:b@sock", "unix:///run/a:b@sock"), ("tcp://far:1/path@x", "tcp://far:1/path@x"),
                              ("at tcp://bob:apw@far:1. Is it a@b?", "at tcp://bob@far:1. Is it a@b?")):
            self.assertEqual(util.without_password(address), want)
        self.assertEqual(util.docker_place({"DOCKER_HOST": "ssh://bob:apw@far"}), ({"DOCKER_HOST": "ssh://bob@far"}, "docker --host ssh://bob@far"))

    def test_end_left_worker_names_each_container(self):  # the same in internal/runner/abandoned_test.go
        began = {"started_at": "2026-01-02T10:00:00.000Z", "pid": 99999999, "process_record": "x"}
        cut = {"stages": {"prepare": {"status": "done"}, "execute": {"status": "interrupted"}}, "execute": began}
        box, unsure = {"backend": "container", "name": "ajx-box"}, {"status": "unconfirmed", "confirmed": False}
        with tempfile.TemporaryDirectory() as temp:
            for name, more in {
                    "a-r1": {}, "b-r1": {"environment": box, "worker_cleanup": unsure},
                    "c-r1": {"environment": box, "environment_cleanup": {"status": "failed", "confirmed": False}},
                    "d-r1": {"environment": box, "environment_cleanup": {"status": "deferred_teardown", "confirmed": False}},
                    "e-r1": {"execute": {"runner_stop": None}, "worker_cleanup": unsure}}.items():
                run = Path(temp) / "runs" / name
                run.mkdir(parents=True)
                write_json(run / "state.json", {**cut, **more})
                write_json(run / "environment.json", {"runner": {"type": "docker"}})
            lines = []
            self.assertEqual(left_worker.end(temp, None, lines.append), (0, 3), lines)
            for line, want in zip(lines, ("a-r1: an older ajx started this worker in a docker container", "b-r1: the end of its worker is not confirmed",
                                          "c-r1: container ajx-box is not confirmed removed"), strict=True):
                self.assertTrue(line.startswith(want), line)

    def test_a_cut_check_takes_the_older_doubt_along(self):  # the same table as internal/envcheck/was_cut_test.go
        doubt = "2 check(s) hit credential errors; 1 check(s) in doubt; the worker reached the time limit"
        for status, outcome, words in (("done", "failed", doubt), ("running", "check_cut", ""),
                                       ("interrupted", "check_cut", ""), ("error", "check_cut", "")):
            with self.subTest(status):
                state = {"execute": {"timed_out": True}, "stages": {"verify": {"status": status}}}
                self.assertEqual(envcheck.task_outcome("failed", state), outcome)
                self.assertEqual(envcheck.verdict_doubt("failed", ["a", "b"], state, {"check_notes": ["n"]}), words)
                self.assertEqual(envcheck.was_cut(state), outcome == "check_cut")


if __name__ == "__main__":
    unittest.main()
