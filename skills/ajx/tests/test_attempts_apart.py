"""An attempt is not judged by what another one left: whose server answered, what git may start, what may keep the archive."""

import json
import os
import shutil
import signal
import socket
import subprocess
import sys
import tempfile
import time
import unittest
from pathlib import Path
from unittest import mock

import _guard  # noqa: F401, E402  (no test starts a real agent program)

sys.path.insert(0, str(Path(__file__).resolve().parents[1] / "lib"))

from ajx import check_truth, console, runner, spec, util, worker_owner  # noqa: E402

LINUX = sys.platform.startswith("linux")
SERVER = """import os, socket, sys, time
s = socket.socket(); s.setsockopt(socket.SOL_SOCKET, socket.SO_REUSEADDR, 1); s.bind(("127.0.0.1", int(sys.argv[1]))); s.listen()
if os.fork(): os._exit(0)
os.setsid(); open("pid", "w").write(str(os.getpid())); time.sleep(600)"""


def _alive(pid):
    out = subprocess.run(["ps", "-o", "stat=", "-p", str(pid)], capture_output=True, text=True).stdout.strip()
    return bool(out) and not out.startswith("Z")


class Folder(unittest.TestCase):
    def setUp(self):
        self.tmp = Path(tempfile.mkdtemp()).resolve()
        self.addCleanup(runner._remove_own_tree, self.tmp)


class WhoseServer(Folder):
    def test_a_server_is_known_by_the_attempt_that_started_it(self):
        for name, token in (("a-r1", "aaaa1"), ("a-r2", "bbbb2")):
            util.write_json(self.tmp / "runs" / name / "state.json", {"run_token": token})
        own = self.tmp / "runs" / "a-r1"
        with socket.socket() as free:
            free.bind(("127.0.0.1", 0))
            port = free.getsockname()[1]
        self.assertEqual(check_truth.server_owner(own, None, port), check_truth.PortServer())
        for token, owner, mine in (("aaaa1", "attempt a-r1", True), ("bbbb2", "attempt a-r2", False),
                                   ("cccc3", "another ajx run", False), ("", "", False)):
            (self.tmp / "pid").unlink(missing_ok=True)
            env = {"PATH": os.environ["PATH"], **({check_truth.CHECK_MARK: token} if token else {})}
            subprocess.run([sys.executable, "-c", SERVER, str(port)], cwd=self.tmp, env=env, check=True)
            while not (self.tmp / "pid").exists() or not (self.tmp / "pid").read_text():
                time.sleep(0.05)
            pid = int((self.tmp / "pid").read_text())
            try:
                for ip in ("127.0.0.1", None):
                    found = check_truth.server_owner(own, ip, port)
                    self.assertEqual((found.owner, found.mine, found.listening, found.sure), (owner, mine, True, False), token)
                self.assertEqual(check_truth.end_marked("dddd4", [port]), [])
                self.assertTrue(_alive(pid))
                named = check_truth.end_marked(token, [port])
                if token and LINUX:
                    self.assertEqual((named, _alive(pid)), ([], False))
                elif token:
                    self.assertIn(str(pid), " ".join(named))
            finally:
                if _alive(pid):
                    os.kill(pid, signal.SIGKILL)
                while _alive(pid):
                    time.sleep(0.05)

    def test_the_ports_a_command_names(self):
        for command, want in (("curl -f http://localhost:3000/x | grep a", [3000]),
                              ("curl http://u:p@127.0.0.1:8080 http://LOCALHOST:8081", [8080, 8081]),
                              ("nc -z 127.0.0.1 5432; echo > /dev/tcp/localhost/6379", [5432, 6379]),
                              ("curl http://[::1]:9000/ http://0.0.0.0:9001", [9000, 9001]),
                              ("curl https://localhost/ && curl http://localhost", [443, 80]),
                              ("curl https://example.com:8443; echo localhost", []),
                              ("curl http://mylocalhost:3000 localhost:99999", []),
                              ("curl https://localhost.example.com http://localhost/2024/x", [80])):
            self.assertEqual(spec.local_ports(command), want, command)

    def test_who_looks_for_a_port_and_who_only_writes_it(self):
        for command, want in (("curl -fs http://localhost:3000/", True),
                              ("pg_isready -h localhost -p 5432 || nc -z localhost 3000", True),
                              ("until curl -s localhost:3000; do sleep 1; done", True),
                              ("while ! nc -z localhost 3000; do sleep 1; done", True),
                              ("bash -c 'exec 3<>/dev/tcp/localhost/3000'", True),
                              ("echo > /dev/tcp/localhost/3000", True),
                              ("DB=x psql postgres://u@localhost:3000/db -c 'select 1'", True),
                              ("if curl -s localhost:3000; then true; fi", True),
                              ("curl -s http://localhost:3000/ || true", True),
                              ("if ! curl -sf http://localhost:3000/; then exit 1; fi", True),
                              ("python3 - <<E\nopen('http://localhost:3000')\nE", True),
                              ("echo URL=http://localhost:3000 > .env", False),
                              ("export URL=http://localhost:3000", False),
                              ("URL=http://localhost:3000", False),
                              ("command -v curl && echo URL=http://localhost:3000 > .env", False),
                              ("! curl -s http://localhost:3000/", False),
                              ("cat > .env <<E\nURL=http://localhost:3000\nE", False),
                              ("sed -i s,@,http://localhost:3000, .env", False),
                              ("curl http://localhost:3001", False)):
            self.assertEqual(spec.asks_port(command, 3000), want, command)
        for command, want in (("curl -s http://127.0.0.1:3000/x | grep a", "127.0.0.1"),
                              ("curl http://[::1]:3000/", "::1"),
                              ("curl http://localhost:3000/", ""),
                              ("curl http://127.0.0.1:3000 http://[::1]:3000", ""),
                              ("curl http://127.0.0.1:3000 http://localhost:4000", "127.0.0.1"),
                              ("nc -z 0.0.0.0 3000", "")):
            self.assertEqual(spec.port_address(command, 3000), want, command)

    def test_the_one_command_that_proves_what_it_asked(self):
        for command, want in (("curl -fsS http://localhost:3000/index.html | grep -q RIGHT", True),
                              ("curl -s --max-time 5 -o out.txt 'http://127.0.0.1:3000/a?b'", True),
                              ("curl -s localhost:3000/page.txt | grep GOOD", True),
                              ("curl -s -o /dev/null -w '%{http_code}' http://localhost:3000/ | grep 200", True),
                              ("curl " + "--some-flag " * 30 + '"http://localhost:3000/$X"', False),
                              ("wget -q http://localhost:3000/", True),
                              ("curl http://localhost:3000/ || curl http://localhost:4000/", False),
                              ("grep -q 'curl http://localhost:3000/' README.md", False),
                              ("# by hand: curl http://localhost:3000/\ntest -f out.txt", False),
                              ("curl -H 'Origin: http://localhost:3000' http://example.com", False),
                              ("curl -x proxy.local http://localhost:3000/", False),
                              ("flock l sh -c 'curl http://localhost:3000/'", False),
                              ("docker exec app curl http://localhost:3000/", False),
                              ("curl http://localhost:3000/ | grep a\ntest -f out.txt", False),
                              ("curl http://localhost:4000/", False)):
            self.assertEqual(spec.only_asks(command, 3000), want, command)

    def test_the_user_of_a_container(self):
        for args, want in (([], ""), (["--user", "1:2"], "1:2"), (["-u", "root", "--network", "none"], "root"),
                           (["--user=me"], "me"), (["-u1000"], "1000"), (["--ulimit", "x"], "")):
            self.assertEqual(spec.docker_user(args), want)


@unittest.skipUnless(shutil.which("git"), "needs git")
class SlowStart(Folder):
    def test_a_helper_that_does_not_start_in_time_holds_up_no_other_attempt(self):
        """Two attempts at once; the owner process of the first does not start. ajx gives it up only after the other one was
        judged, so that one had to get through beside it. Files say who goes on and when, not the speed of the machine."""
        runs = self.tmp / "ajx-reports/p/t/runs"
        slow = self.tmp / "python"
        slow.write_text(f"""#!/bin/sh
cd '{self.tmp}'
case "$*" in *worker_owner*)
    n=0
    while [ ! -e "free-$$" ] && [ ! -e "held-$$" ] && [ $n -lt 3000 ]; do sleep 0.1; n=$((n + 1)); done
    n=0
    while [ -e "held-$$" ] && ! {{ grep -qs 'did not start' '{runs}'/*/state.json && grep -qs succeeded '{runs}'/*/verify.json; }}; do
        sleep 0.1; n=$((n + 1))
        [ $n -lt 3000 ] || {{ touch late; break; }}
    done
esac
cd "$OLDPWD"
exec '{sys.executable}' "$@"
""")
        slow.chmod(0o755)
        (self.tmp / "task-prompt.md").write_text("x\n")
        (self.tmp / "trial.toml").write_text(f"""[trial]
id = "t"
product = "p"
workspace_root = "{self.tmp}/ws"
repetitions = 2
parallel = 2
[task]
prompt_file = "task-prompt.md"
[adapters.q]
execute = ["/bin/sh", "-c", "echo hi > out.txt"]
[[verify]]
run = "test -s out.txt"
[[cells]]
id = "c"
harness = "q"
""")
        write, launched = worker_owner._write_json, []

        def written(path, record):
            write(path, record)
            path = str(path)  # it comes as text and as Path
            if not record.get("pid") or path in launched:
                return
            launched.append(path)  # ajx waits for this owner next
            held = path == launched[0]
            (self.tmp / f"{'held' if held else 'free'}-{record['pid']}").touch()
            if held:
                end = time.monotonic() + 300
                while not any("succeeded" in verdict.read_text() for verdict in runs.glob("*/verify.json")):
                    if time.monotonic() > end:
                        (self.tmp / "late").touch()
                        break
                    time.sleep(0.05)
                worker_owner.START_SECONDS = 1  # the other one no longer needs a long one

        loaded = spec.load(self.tmp / "trial.toml")
        with mock.patch.object(worker_owner, "START_SECONDS", 600), mock.patch.object(worker_owner, "_write_json", written), \
                mock.patch.object(worker_owner.sys, "executable", str(slow)):
            try:
                runner.run_matrix(loaded, stages=["prepare", "execute", "verify", "teardown"])
            except Exception as exc:  # noqa: BLE001 - the end of the slow one is not confirmed, and the run says so
                self.assertIn("cleanup", str(exc))
        self.assertFalse((self.tmp / "late").exists(), "ajx did not give the held owner up, or the other attempt waited for it")
        states = [json.loads(path.read_text()) for path in sorted(runs.glob("*/state.json"))]
        self.assertEqual(sorted(state["stages"]["execute"]["status"] for state in states), ["done", "error"])
        error = next(state for state in states if state["stages"]["execute"]["status"] == "error")
        self.assertIn("did not start", error["stages"]["execute"]["error"])


class SafeGit(Folder):
    def test_a_repository_starts_nothing(self):
        base = {"PATH": os.environ["PATH"], "HOME": str(self.tmp), "GIT_CONFIG_NOSYSTEM": "1", "GIT_CONFIG_COUNT": "1",
                "GIT_CONFIG_KEY_0": "user.name", "GIT_CONFIG_VALUE_0": "somebody"}

        def git(env, *args):
            res = subprocess.run(["git", *args], cwd=self.tmp, env=env, capture_output=True, text=True)
            return res.stdout, res.returncode
        program = self.tmp / "program"
        program.write_text(f'#!/bin/sh\necho x >> "{self.tmp}/started"\ncat\n')
        program.chmod(0o755)
        (self.tmp / "a.nb").write_text("one\n")
        git(base, "init", "-q")
        git(base, "add", "a.nb")
        self.assertEqual(git(base, "-c", "user.email=a@example.com", "-c", "maintenance.auto=false", "commit", "-qm", "x")[1], 0)
        for key, value in (("filter.f.clean", program), ("filter.f.required", "true"), ("filter..clean", program), ("gpg.program", program), ("diff.d.textconv", program),
                           ("diff.external", program), ("diff.external.command", program), ("core.fsmonitor", program)):
            git(base, "config", key, str(value))
        (self.tmp / ".git" / "info" / "attributes").write_text("*.nb filter=f diff=d\n")
        (self.tmp / "a.nb").write_text("two\n")
        env = check_truth.GitRules(base, self.tmp).env("git status; git diff", base)
        self.assertEqual(git(env, "status", "--porcelain", "a.nb"), (" M a.nb\n", 0))
        out, code = git(env, "diff", "--exit-code")
        self.assertEqual((code, "\n+two\n" in out), (1, True))
        self.assertEqual(git(env, "config", "user.name")[0], "somebody\n")
        self.assertFalse((self.tmp / "started").exists())


    def test_only_lfs_of_the_starting_files_stays_on(self):
        env = {"PATH": os.environ["PATH"], "HOME": str(self.tmp)}
        for i, (clean, later, off) in enumerate((("git-lfs clean -- %f", None, []), ("git-lfs clean -- %f", "lfs.extension.x.clean", ["filter.lfs"]),
                                                 ('"$(git rev-parse --show-toplevel)"/clean.sh', None, ["filter.lfs"]))):
            dirs = [self.tmp / f"{i}{name}" for name in "ab"]
            for folder in dirs:
                subprocess.run(["git", "init", "-q", str(folder)], check=True, env=env)
                subprocess.run(["git", "-C", str(folder), "config", "filter.lfs.clean", clean], check=True, env=env)
            if later:
                subprocess.run(["git", "-C", str(dirs[1]), "config", later, "prog"], check=True, env=env)
            rules = check_truth.GitRules(env, dirs[1], dirs[0])
            self.assertEqual((rules.off, rules.unknown), (off, ""), clean)

    def test_git_config_alone_sees_the_settings(self):
        for command, want in (('test "$(git config core.hooksPath)" = .husky', True), ("git config filter.lfs.clean | grep git-lfs", True),
                              ("git config user.name me && sh sc.sh", False), ('git config --get user.name; git -C "$(echo .)" status', False),
                              ('git config -l >/dev/null; git "status"', False), ("git status", False),
                              ('git config filter.nb.clean 2>&1 | grep -q nbstripout', True),
                              ('git config --get filter.nb.clean | cut -d" " -f1 | grep -q nbstripout', True),
                              ('if [ "$(git config filter.nb.clean)" = nbstripout ]; then exit 0; else exit 1; fi', True),
                              ('v=$(git config filter.nb.clean); test "$v" = nbstripout', True),
                              ('git config -l >/dev/null && >out.log git status', False),
                              ('git config --get user.name\n> /dev/null git diff', False),
                              ('git config -l; if sh sc.sh; then true; fi', False),
                              ('X=1 sh sc.sh; git config -l', False),
                              ):
            self.assertEqual(check_truth.GitRules._reads_settings_only(command), want, command)


class Archive(Folder):
    def test_a_copy_leaves_sockets_out_and_opens_what_the_worker_closed(self):
        src = self.tmp / "s"
        (src / "closed").mkdir(parents=True)
        (src / "closed" / "x").write_text("x")
        (src / "z").write_text("z")
        os.mkfifo(src / "pipe")
        (src / "z").chmod(0)
        (src / "closed").chmod(0)
        real = os.rename
        with mock.patch.object(runner.os, "rename", lambda a, b: real(a, b) if str(a).endswith(".partial") else (_ for _ in ()).throw(OSError(18, "other disk"))):
            self.assertRaises(OSError, runner._move_tree, str(src), str(self.tmp / "dst")) if os.geteuid() else None
            self.assertTrue(runner._unlock_tree(src) or not os.geteuid())
            self.assertTrue(runner._move_tree(str(src), str(self.tmp / "dst")))
        self.assertTrue(runner._tree_covers(str(self.tmp / "dst"), str(src), same=True))
        self.assertEqual(((self.tmp / "dst" / "closed" / "x").read_text(), (self.tmp / "dst" / "pipe").exists()), ("x", False))

    def test_a_sign_in_in_a_read_only_folder_is_removed(self):
        folder = self.tmp / "home" / "ro"
        folder.mkdir(parents=True)
        (folder / runner.CREDENTIAL_FILES[0]).write_text("x")
        folder.chmod(0o500)
        fd = os.open(self.tmp / "home", os.O_RDONLY)
        try:
            runner._purge_credential_tree(fd)
        finally:
            os.close(fd)
        self.assertEqual(list(folder.iterdir()), [])


class StartCard(Folder):
    def test_what_is_only_to_know_needs_no_acceptance(self):
        (self.tmp / "task-prompt.md").write_text("x\n")
        trial = self.tmp / "trial.toml"
        trial.write_text('[trial]\nid = "t"\nproduct = "p"\n[task]\nprompt_file = "task-prompt.md"\n[adapters.q]\nexecute = ["true"]\n'
                         '[[preflight]]\nrun = "true"\n[[verify]]\nrun = "test -f x"\n[[cells]]\nid = "a"\nharness = "q"\n')
        for lines, warnings, ack in (("NOTE shared", ["shared"], False), ("NOTE shared\n  WARNING port", ["port", "shared"], True)):
            with mock.patch.object(console, "_run_cli", lambda *a, **k: {"exit_code": 0, "output": lines}):
                result = console.check(trial)
            self.assertEqual((result["warnings"], result["needs_ack"], result["problems"]), (warnings, ack, []))


if __name__ == "__main__":
    unittest.main()
