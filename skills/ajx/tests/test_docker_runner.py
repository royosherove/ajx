"""The docker runner must end the container it started: after the time limit, after a cancel and on
resume.

Most tests use a stand-in `docker` that records its calls. A "container" is a marker file that only
`docker rm` (or the worker's own exit) removes, as a real container outlives its client.
AJX_TEST_CONTAINER_IMAGE switches on the same endings against the real docker."""

import json
import os
import shutil
import signal
import subprocess
import sys
import tempfile
import time
import unittest
import uuid
from pathlib import Path
from unittest import mock

import _guard  # noqa: F401, E402  (no test starts a real agent program)

from ajx import base, left_worker, runner, spec as specmod, worker_owner  # noqa: E402
from ajx.builtin.generic import DockerRunner  # noqa: E402

AJX = Path(__file__).resolve().parents[1] / "bin" / "ajx"

STAND_IN = r"""#!/bin/sh
d="$FAKE_DOCKER"
printf '%s\n' "$*" >> "$d/calls"
down() { echo "Cannot connect to the Docker daemon at unix:///var/run/docker.sock." >&2; exit 1; }
case "$1" in
context) echo here ;;
image)
  [ -e "$d/image-fails" ] && down
  cat "$d/image" 2>/dev/null || echo sha256:one ;;
create)
  [ -e "$d/create-fails" ] && { echo "Error response from daemon: Conflict. The container name is already in use." >&2; exit 125; }
  id=$(printf '%064x' $$)
  shift; seen=; : > "$d/$id.argv"
  for a; do
    [ -n "$seen" ] && printf '%s\n' "$a" >> "$d/$id.argv"
    [ "$a" = "img:1" ] && seen=1
  done
  echo '{"Status":"created","StartedAt":"0001-01-01T00:00:00Z"}' > "$d/$id.state"
  : > "$d/$id.alive"; echo "$id" ;;
start)
  id=$4; set --
  while IFS= read -r line; do set -- "$@" "$line"; done < "$d/$id.argv"
  [ -e "$d/no-program" ] && { echo "Error response from daemon: exec: no such program in the image" >&2; exit 127; }
  echo '{"Status":"running","Running":true,"StartedAt":"2026-01-01T00:00:00Z"}' > "$d/$id.state"
  ran() { "$@"; echo "{\"Status\":\"exited\",\"ExitCode\":$?,\"StartedAt\":\"2026-01-01T00:00:00Z\"}" > "$d/$id.new"; mv "$d/$id.new" "$d/$id.state"; }
  if [ -e "$d/cut" ]; then # the connection is lost, the container goes on
    # exec: a dash that runs a function with its output elsewhere keeps the old output open, so the client would not end.
    # The worker ends once ajx has asked for its state three times, however slow the machine is.
    ( exec > /dev/null 2>&1
      n=0; while [ $n -lt 600 ] && [ "$(grep -c 'json .State' "$d/calls")" -lt 3 ]; do n=$((n+1)); sleep 0.05; done
      ran "$@" ) &
    echo "error waiting for container: unexpected EOF" >&2; exit 0
  fi
  ran "$@"; exit "$(sed 's/.*ExitCode":\([0-9]*\).*/\1/' "$d/$id.state")" ;;
container)
  [ -e "$d/down" ] && down
  [ -e "$d/lost" ] && [ "$4" != "{{.Id}}" ] && down
  [ -e "$d/$5.alive" ] && { [ "$4" = "{{.Id}}" ] && echo "$5" || cat "$d/$5.state"; exit 0; }
  echo "Error response from daemon: No such container: $5" >&2; exit 1 ;;
rm)
  [ -e "$d/down" ] && down
  [ -e "$d/stuck" ] && { echo "Error response from daemon: cannot remove container" >&2; exit 1; }
  rm -f "$d/$4.alive" ;;
esac
"""


def write_trial(root, execute, image="img:1", extra="", name="mine"):
    (root / "task-prompt.md").write_text("Create the requested file.\n")
    (root / "trial.toml").write_text(f"""
[trial]
id = "synthetic"
product = "sample"
workspace_root = {json.dumps(str(root / "workspaces"))}
{extra}
[task]
prompt_file = "task-prompt.md"
[runner]
type = "docker"
image = {json.dumps(image)}
args = ["--name", {json.dumps(name)}]
[adapters.worker]
execute = {json.dumps(execute)}
[[cells]]
id = "c"
harness = "worker"
""")
    return root / "trial.toml"


class StandInDockerCase(unittest.TestCase):
    def setUp(self):
        tmp = tempfile.TemporaryDirectory()
        self.addCleanup(tmp.cleanup)
        self.root = Path(tmp.name).resolve()
        self.docker = self.root / "docker-stand-in"
        self.docker.mkdir()
        (self.docker / "docker").write_text(STAND_IN)
        (self.docker / "docker").chmod(0o755)
        env = mock.patch.dict(os.environ, {"FAKE_DOCKER": str(self.docker),
                                           "PATH": f"{self.docker}{os.pathsep}{os.environ['PATH']}"})
        env.start()
        self.addCleanup(env.stop)

    def make_run(self, execute, extra="", logs=None):
        spec = specmod.load(write_trial(self.root, execute, extra=extra))
        run = runner.Run(spec, spec["cells"][0], 1, (logs.append if logs is not None else lambda text: None))
        run.stage_extract = lambda: None
        return run

    def alive(self):
        return sorted(p.name for p in self.docker.glob("*.alive"))

    def calls(self):
        return (self.docker / "calls").read_text()


class DockerRunnerImageTest(StandInDockerCase):
    """An attempt is the answer about the image its worker ran in, not about what the tag leads to later."""

    def said(self, extra="", stages=("verify",)):
        lines, trial = [], self.root / "trial"   # the stand-in's own files are not beside it
        trial.mkdir(exist_ok=True)
        spec = specmod.load(write_trial(trial, ["sh", "-c", "echo fake-run"], extra=extra))
        runner.run_matrix(spec, stages=stages, log=lines.append, synthesize=False)
        self.spec = spec
        return [line for line in lines if "cannot tell" in line]

    def test_a_rebuilt_image_is_another_one(self):
        self.assertEqual(self.said(stages=["prepare", "execute", "teardown"]), [])
        run = Path(self.spec["trial"]["output_dir"]) / "runs" / "c-r1"
        self.assertEqual(json.loads((run / "runner.image.json").read_text()), {"image": "img:1", "id": "sha256:one"})
        self.assertIn("img:1 (sha256:one)", runner.image_line(self.spec))
        self.assertEqual(self.said(), [])
        (self.docker / "image").write_text("sha256:two\n")
        for extra in ("", "repetitions = 2"):
            with self.assertRaisesRegex(specmod.SpecError, "c-r1: img:1 sha256:one -> sha256:two"):
                self.said(extra)
        self.assertTrue(runner.image_refused(self.spec))
        state = json.loads((run / "state.json").read_text())   # its ajx was killed while the worker worked
        cut = {**state, "stages": {"prepare": state["stages"]["prepare"], "execute": {"status": "running", "at": state["stages"]["execute"]["at"]}}}
        (run / "state.json").write_text(json.dumps({**cut, "teardown": None, "worker_cleanup": None}))
        with self.assertRaisesRegex(specmod.SpecError, "still owed here works: `ajx run <trial> --runs c-r1 --stages teardown,release,archive`"):
            runner.refuse_today(self.spec, lambda line: None)
        (run / "state.json").write_text(json.dumps(state))
        (self.docker / "image").unlink()
        (self.docker / "image-fails").touch()   # not asked is not another
        self.assertFalse(runner.image_refused(self.spec))
        said = self.said()
        self.assertEqual(len(said), 1, said)
        self.assertIn("docker does not name it now: Cannot connect to the Docker daemon", said[0])
        other = run.parent / "c-r2"   # the setup of each attempt built its own image under the name
        shutil.copytree(run, other)
        state = json.loads((other / "state.json").read_text())
        (other / "state.json").write_text(json.dumps({**state, "place": "here"}))   # it stands for one made here
        (other / "runner.image.json").write_text('{"image": "img:1", "id": "sha256:two"}')
        (self.docker / "image").write_text("sha256:two\n")
        (self.docker / "image-fails").unlink()
        said = self.said("repetitions = 2")
        self.assertEqual(len(said), 1, said)
        self.assertIn("attempts in this folder ran in both", said[0])
        shutil.rmtree(other)
        (self.docker / "image").unlink()
        (self.docker / "image-fails").touch()
        (self.docker / "image-fails").unlink()
        (run / "runner.image.json").unlink()   # an older ajx
        (self.docker / "image").write_text("sha256:two\n")
        said = self.said()
        self.assertEqual(len(said), 1, said)
        self.assertIn("its id was not recorded", said[0])
        self.assertEqual(runner.image_line(self.spec), "")


class DockerRunnerStopTest(StandInDockerCase):
    def test_a_run_that_ends_by_itself_leaves_no_container(self):
        run = self.make_run(["sh", "-c", "echo fake-run"])
        state = run.go(["prepare", "execute", "teardown"])
        self.assertEqual(state["stages"]["execute"]["status"], "done")
        self.assertEqual(state["execute"]["stop_reason"], "exit")
        self.assertIn("fake-run", (run.run_dir / "execute.raw.jsonl").read_text())
        calls = self.calls()
        self.assertIn("create -i ", calls)
        self.assertIn(" --name mine img:1 sh -c ", calls)  # the trial's own options reach docker create
        self.assertIn("start -a -i ", calls)
        self.assertEqual(calls.count("\nrm "), 1)  # once ajx knows how it ended
        self.assertEqual(self.alive(), [])
        self.assertFalse((run.run_dir / "runner.container.json").exists())

    def test_time_limit_removes_its_container_by_id(self):
        run = self.make_run(["sleep", "60"], extra="timeout_seconds = 1")
        state = run.go(["prepare", "execute", "teardown"])
        self.assertEqual(state["execute"]["stop_reason"], "timeout")
        stop = state["execute"]["runner_stop"]
        self.assertEqual((stop["confirmed"], stop["status"], len(stop["container"])), (True, "removed", 64))
        calls = self.calls()
        self.assertIn(f"rm -f -v {stop['container']}\n", calls)
        for never in ("rm -f -v mine", "prune", "--filter"):  # never by a name or a filter
            self.assertNotIn(never, calls)
        self.assertEqual(self.alive(), [])

    def test_says_so_when_the_container_cannot_be_stopped_and_stops_it_on_resume(self):
        for mode, gone in (("stuck", ""), ("down", ""), ("stuck", "the worker's"), ("stuck", "the journey call's")):
            with self.subTest(mode=mode, gone=gone), mock.patch.object(worker_owner, "LEFT_DIR", str(self.root)), mock.patch.object(DockerRunner, "stop_wait", 1):
                logs = []
                run = self.make_run(["sleep", "60"], extra="timeout_seconds = 1", logs=logs)
                (self.docker / mode).write_text("")
                state = run.go()
                self.assertEqual(state["stages"]["execute"]["status"], "error")
                self.assertIn("could not confirm that the worker's container", state["stages"]["execute"]["error"])
                # Nothing is checked, cleaned up or moved under a worker that may still be live.
                for stage in ("verify", "teardown", "archive"):
                    self.assertEqual(state["stages"][stage]["status"], "error", stage)
                self.assertFalse(state.get("archived"))
                self.assertEqual(state["teardown"]["status"], "skipped")  # it never started, so it was not cut
                self.assertIn("`docker --context here rm -f ", "\n".join(logs))
                self.assertFalse(state["worker_cleanup"]["confirmed"])   # it is not on record as stopped
                self.assertEqual(state["worker_cleanup"]["status"], "unconfirmed")
                self.assertEqual(len(self.alive()), 1)
                # Docker answers again: the same command ends the recorded container, then tears down.
                (self.docker / mode).unlink()
                if gone:   # its record went with the reports; the note of its launch lies beside them
                    file, note = run.run_dir / "runner.container.json", json.loads(run.process_record.read_text())
                    worker_owner.left_folder().mkdir(mode=0o700, exist_ok=True)
                    if "journey" in gone:   # the worker itself is on record as ended
                        note["token"] = "b" * 64
                        (run.run_dir / "narrate.process.json").write_text(json.dumps(note))
                        run.state_path.write_text(json.dumps({**json.loads(run.state_path.read_text()), "worker_cleanup": {"status": "stopped", "confirmed": True}}))
                    (worker_owner.left_folder() / worker_owner.left_name("out", note["token"])).write_text(json.dumps({**note, "container": json.loads(file.read_text())}))
                    file.unlink()
                again = self.make_run(["sleep", "60"], extra="timeout_seconds = 1")
                state = again.go()
                for stage in ("verify", "teardown", "archive"):
                    self.assertEqual(state["stages"][stage]["status"], "done", stage)
                self.assertEqual(self.alive(), [])
                shutil.rmtree(run.run_dir.parent.parent)

    def test_the_printed_rm_takes_the_note_of_the_launch_too(self):
        # the note has the container too: a cleanup would ask for that container again
        with mock.patch.object(worker_owner, "LEFT_DIR", str(self.root)):
            launch, record = json.dumps({"token": "b" * 64}), self.root / "runner.container.json"
            note = worker_owner.left_folder() / worker_owner.left_name("out", "b" * 64)
            note.parent.mkdir(mode=0o700)
            for path, text in ((note, launch), (self.root / "narrate.process.json", launch), (record, "{")):
                path.write_text(text)
            self.assertTrue(left_worker.container_left(self.root)[1].endswith(f"type `rm {record} {note}`"))

    def test_a_cleanup_ends_the_container_also_when_the_runner_is_out_of_the_trial_file(self):
        with mock.patch.object(DockerRunner, "stop_wait", 1):
            run = self.make_run(["sleep", "60"], extra="timeout_seconds = 1")
            (self.docker / "stuck").write_text("")
            run.go()
        self.assertEqual(len(self.alive()), 1)
        (self.docker / "stuck").unlink()
        trial = self.root / "trial.toml"
        trial.write_text(trial.read_text().replace("[runner]\ntype = \"docker\"\nimage = \"img:1\"\nargs = [\"--name\", \"mine\"]\n", ""))
        spec = specmod.load(trial, cleanup_only=True)
        self.assertFalse(spec["runner"].get("image"))
        runner.Run(spec, spec["cells"][0], 1, lambda _: None).go(["teardown", "release", "archive"])
        self.assertEqual(self.alive(), [])

    def test_the_docker_that_holds_the_container_is_asked_after_docker_context_use(self):
        with mock.patch.object(DockerRunner, "stop_wait", 1):
            run = self.make_run(["sleep", "60"], extra="timeout_seconds = 1")
            (self.docker / "stuck").write_text("")
            run.go()
        (self.docker / "stuck").unlink()
        (self.docker / "docker").write_text(STAND_IN.replace('case "$1" in', '[ "$DOCKER_CONTEXT" = here ] || { echo "No such container" >&2; exit 1; }\ncase "$1" in', 1))
        self.make_run(["sleep", "60"]).go(["teardown", "release", "archive"])
        self.assertEqual(self.alive(), [])

    def test_the_note_of_the_launch_names_the_docker_too(self):   # as the record does: a cleanup can have only the note
        run = self.make_run(["true"])
        ctx = run.ctx()
        argv = run.runner.prepare_worker(ctx, run.runner.wrap(["true"], ctx, dict(os.environ)), dict(os.environ))
        record = json.loads((run.run_dir / "runner.container.json").read_text())
        self.assertEqual(record["env"], {"DOCKER_CONTEXT": "here"})
        self.assertEqual(base._container_of(run.runner, argv, {}), record)

    def test_the_container_of_a_killed_run_is_ended_before_its_cleanup_is_refused(self):
        with mock.patch.object(DockerRunner, "stop_wait", 1):
            run = self.make_run(["sleep", "60"], extra="timeout_seconds = 1")
            (self.docker / "stuck").write_text("")
            run.go()
        (self.docker / "stuck").unlink()
        state = json.loads(run.state_path.read_text())   # as a kill leaves it
        state["stages"] = {"prepare": state["stages"]["prepare"], "execute": {"status": "running", "at": state["stages"]["execute"]["at"]}}
        for name in ("teardown", "worker_cleanup"):
            state.pop(name, None)
        run.state_path.write_text(json.dumps(state))
        trial = self.root / "trial.toml"
        # Another docker, too: that one knows nothing of the container, and is not believed.
        (self.docker / "docker").write_text(STAND_IN.replace('case "$1" in', '[ -z "$DOCKER_HOST" ] || { echo "No such container" >&2; exit 1; }\ncase "$1" in', 1))
        trial.write_text(trial.read_text() + '[env]\nDOCKER_HOST = "unix:///another"\n[[teardown]]\nrun = "true"\n')
        spec = specmod.load(trial, cleanup_only=True)
        self.assertEqual(len(self.alive()), 1)
        with self.assertRaisesRegex(specmod.SpecError, "its cleanup was not run"):
            runner.Run(spec, spec["cells"][0], 1, lambda _: None).go(["teardown", "release", "archive"])
        self.assertEqual(self.alive(), [])

    def test_a_failed_create_is_reported_in_dockers_words(self):
        run = self.make_run(["sh", "-c", "echo fake-run"])
        (self.docker / "create-fails").write_text("")
        state = run.go(["prepare", "execute", "teardown"])
        self.assertEqual(state["stages"]["execute"]["status"], "error")
        self.assertIn("docker create did not give a container", state["stages"]["execute"]["error"])
        self.assertIn("name is already in use", state["stages"]["execute"]["error"])
        self.assertNotIn("\nrm ", self.calls())  # nothing was created, so nothing may be removed


def run_cli_and_signal(trial, signals, started, env=None, wait=60):
    """Start `ajx run`, wait until started() is true, send the signals, return the exit code."""
    proc = subprocess.Popen([sys.executable, "-I", str(AJX), "run", str(trial), "--no-synthesis"], env=env,
                            stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL, start_new_session=True)
    try:
        deadline = time.monotonic() + wait
        while not started():
            if proc.poll() is not None or time.monotonic() > deadline:
                raise AssertionError("the worker did not start")
            time.sleep(0.05)
        for sig in signals:
            proc.send_signal(sig)
            time.sleep(0.3)
        return proc.wait(timeout=wait)
    finally:
        if proc.poll() is None:
            proc.kill()
            proc.wait()


class DockerRunnerCancelTest(StandInDockerCase):
    def test_every_cancel_signal_removes_the_container(self):
        cases = {"Ctrl-C": [signal.SIGINT], "Ctrl-C twice": [signal.SIGINT, signal.SIGINT],
                 "TERM": [signal.SIGTERM], "HUP": [signal.SIGHUP]}
        for label, signals in cases.items():
            with self.subTest(cancel=label):
                root = self.root / label.replace(" ", "-")
                root.mkdir()
                trial = write_trial(root, ["sh", "-c", "echo up > up.txt; exec sleep 60"])
                (self.docker / "calls").unlink(missing_ok=True)
                code = run_cli_and_signal(trial, signals, lambda: any((root / "workspaces").rglob("up.txt")))
                self.assertEqual(code, 130)
                self.assertEqual(self.alive(), [])
                self.assertIn("\nrm -f -v ", self.calls())


    def test_a_cancel_removes_the_container_of_every_parallel_run(self):
        trial = write_trial(self.root, ["sh", "-c", "echo up > up.txt; exec sleep 60"],
                            extra="parallel = 2\nrepetitions = 2")
        code = run_cli_and_signal(trial, [signal.SIGINT],
                                  lambda: len(list((self.root / "workspaces").rglob("up.txt"))) == 2)
        self.assertEqual(code, 130)
        self.assertEqual(self.alive(), [])
        self.assertEqual(self.calls().count("\nrm -f -v "), 2)


class DockerPullCancelTest(StandInDockerCase):
    def test_a_cancel_ends_the_pull_of_every_parallel_run(self):
        stand_in = self.docker / "docker"
        stand_in.write_text(STAND_IN.replace("\nimage)\n", "\nimage) exit 1 ;;\npull) echo $$ >> \"$d/pulls\"; exec sleep 50 ;;\nimages-there)\n"))
        trial = write_trial(self.root, ["true"], extra="parallel = 2\nrepetitions = 2")
        pulls = self.docker / "pulls"
        began = time.monotonic()
        code = run_cli_and_signal(trial, [signal.SIGINT], lambda: pulls.exists() and len(pulls.read_text().split()) == 2)
        self.assertEqual(code, 130)
        self.assertLess(time.monotonic() - began, 40)
        self.assertNotIn("\ncreate ", self.calls())
        for pid in map(int, pulls.read_text().split()):
            with self.assertRaises(ProcessLookupError):
                os.kill(pid, 0)


@unittest.skipUnless(os.environ.get("AJX_TEST_CONTAINER_IMAGE"), "set AJX_TEST_CONTAINER_IMAGE to opt into real Docker")
class RealDockerRunnerTest(unittest.TestCase):
    """The worker is a plain `sleep`: as process 1 of a container it ignores SIGTERM."""

    def setUp(self):
        tmp = tempfile.TemporaryDirectory()
        self.addCleanup(tmp.cleanup)
        self.root = Path(tmp.name).resolve()
        self.name = f"ajx-test-runner-{uuid.uuid4().hex[:12]}"
        self.addCleanup(self.remove)

    def inspect(self):
        return subprocess.run(["docker", "container", "inspect", "--format", "{{.State.Status}}", self.name],
                              capture_output=True, text=True)

    def remove(self):
        if self.inspect().returncode == 0:
            subprocess.run(["docker", "rm", "-f", "-v", self.name], capture_output=True)  # the exact name chosen here

    def assert_gone(self):
        result = self.inspect()
        self.assertNotEqual(result.returncode, 0, f"container {self.name} is still there: {result.stdout}")
        self.assertIn("no such container", result.stderr.lower())

    def trial(self, extra=""):
        return write_trial(self.root, ["sh", "-c", "echo up > up.txt; exec sleep 300"],
                           image=os.environ["AJX_TEST_CONTAINER_IMAGE"], extra=extra, name=self.name)

    def test_time_limit_removes_the_container(self):
        spec = specmod.load(self.trial("timeout_seconds = 3"))
        run = runner.Run(spec, spec["cells"][0], 1, lambda text: None)
        state = run.go(["prepare", "execute", "teardown"])
        self.assertEqual(state["execute"]["stop_reason"], "timeout")
        self.assertEqual(state["execute"]["runner_stop"]["status"], "removed")
        self.assert_gone()

    def test_cancel_removes_the_container(self):
        for label, signals in {"Ctrl-C": [signal.SIGINT], "Ctrl-C twice": [signal.SIGINT, signal.SIGINT]}.items():
            with self.subTest(cancel=label):
                shutil.rmtree(self.root / "workspaces", ignore_errors=True)
                shutil.rmtree(self.root / "ajx-reports", ignore_errors=True)
                code = run_cli_and_signal(self.trial(), signals,
                                          lambda: any((self.root / "workspaces").rglob("up.txt")))
                self.assertEqual(code, 130)
                self.assert_gone()


if __name__ == "__main__":
    unittest.main()
