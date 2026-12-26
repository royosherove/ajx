"""Keep the tests from starting a real agent program (the Go suite's testenv.Guard).

A stand-in for `aws` and for the program of every built-in harness goes first on PATH: a signed-in
agent CLI on a developer's machine would otherwise make a live, paid call. A stand-in records the
call and refuses it; when a test reached an agent's stand-in the run ends as a failure. A test that
needs such a program brings a fake of its own, ahead on PATH. Import it in every test module."""

import atexit
import faulthandler
import os
import shutil
import sys
import tempfile
import threading
import time
from pathlib import Path
from unittest import mock

sys.path.insert(0, str(Path(__file__).resolve().parent.parent / "lib"))

from ajx import agent_configuration, plugins  # noqa: E402

ENV = "AJX_TEST_GUARD"
# The empty reached-<program> file is what counts; the call's text is kept to show.
_STAND_IN = ('#!/bin/sh\n: >> "${0%/*}/reached-${0##*/}"\nprintf \'%s %s\\n\' "${0##*/}" "$*" >> "${0%/*}/calls"\n'
             'echo "ajx tests: real ${0##*/} blocked" >&2\nexit 97\n')
_VERSION_FAKE = ('#!/bin/sh\nif [ "$*" = "--version" ]; then echo "0.0.0 (ajx test fake)"; exit 0; fi\n'
                 'exec "$' + ENV + '/${0##*/}" "$@"\n')


def programs():
    """`aws`, and the program of every built-in harness that has one: taken from the product's
    harness data, so a new harness is covered without a list kept by hand."""
    builtin = Path(plugins.__file__).resolve().parent / "builtin"
    found = {"aws", *agent_configuration.PROGRAMS.values()}  # the capability check's own program names
    for name in plugins.names("harness"):
        source = plugins.source("harness", name)
        if not source or Path(source).resolve().parent != builtin:
            continue  # a harness a test registered: its program is the test's own
        harness = plugins.get("harness", name)
        if not getattr(harness, "version_argv", None):
            continue  # no agent program of its own
        found.update(filter(None, (harness.version_argv[0], harness.binary)))
    return sorted(found)


def agent_calls(folder=None):
    """The calls the stand-ins refused, aws aside: tests reach the aws stand-in on purpose. Whether a
    program was reached is read from its reached-<program> file, never from the text of the calls,
    which an argument can shape."""
    folder = Path(folder or os.environ[ENV])
    try:
        lines = (folder / "calls").read_text(errors="replace").split("\n")
    except OSError:  # no record, or one that cannot be read: the marks still decide
        lines = []
    found = []
    for name in sorted(mark.name[len("reached-"):] for mark in folder.glob("reached-*")):
        if name != "aws":
            found += [line for line in lines if line == name or line.startswith(name + " ")] or [name]
    return found


def fake_versions(folder):
    """Write into folder a fake of each agent program that answers only `--version`, with a made-up
    one; any other call goes on to the stand-in, which refuses it. For a test that lists the
    installed agents: put folder ahead on PATH."""
    for name in programs():
        if name != "aws":
            (Path(folder) / name).write_text(_VERSION_FAKE)
            (Path(folder) / name).chmod(0o755)


def without(names, folders, into):
    """The folders as a PATH when none holds one of names; else the folder `into`, filled with links
    to everything else in them."""
    if not any(os.path.lexists(Path(folder) / name) for folder in folders for name in names):
        return os.pathsep.join(folders)
    Path(into).mkdir(parents=True, exist_ok=True)
    for folder in folders:
        for entry in (os.listdir(folder) if os.path.isdir(folder) else []):
            if entry not in names and not os.path.lexists(Path(into) / entry):  # the first folder wins
                os.symlink(Path(folder) / entry, Path(into) / entry)
    return str(into)


_SYSTEM_PATH = []


def system_path():
    """The PATH for a test that sets its own: the system folders /usr/bin and /bin, without any of
    programs(). A test that wrote the folders themselves would start an agent CLI or aws installed
    there, past the guard."""
    if not _SYSTEM_PATH:
        _SYSTEM_PATH.append(without(programs(), ["/usr/bin", "/bin"], Path(os.environ[ENV]) / f"system-{os.getpid()}"))
    return _SYSTEM_PATH[0]


def _finish(folder, owner):
    if os.getpid() != owner:
        return  # a forked child: the guard is its parent's to judge and remove
    reached = agent_calls(folder)
    shutil.rmtree(folder, True)
    if reached:
        print("_guard: a test tried to start an agent program from PATH (blocked):\n  " + "\n  ".join(reached)
              + "\ngive that test a fake of its own, ahead on PATH", file=sys.stderr)
        sys.stdout.flush()
        sys.stderr.flush()
        os._exit(1)  # atexit cannot change the exit code any other way


def _owner(folder):
    """The pid of the process that made the guard in folder. A folder left by a killed run, or named
    in the caller's shell, is not shared: it would swallow the failure."""
    try:
        return (Path(folder) / "owner").read_text()
    except OSError:
        return ""


def install():
    """Put the stand-ins first on PATH. A test process started by a guarded one shares its folder."""
    shared = os.environ.get(ENV, "")
    if shared and all((Path(shared) / name).is_file() for name in programs()) and _owner(shared) == str(os.getppid()):
        folder = Path(shared)  # the test process that started this one checks the calls
    else:
        folder = Path(tempfile.mkdtemp(prefix="ajx-test-guard-"))
        for name in programs():
            (folder / name).write_text(_STAND_IN)
            (folder / name).chmod(0o755)
        (folder / "owner").write_text(str(os.getpid()))
        os.environ[ENV] = str(folder)
        atexit.register(_finish, folder, os.getpid())
    os.environ["PATH"] = f"{folder}{os.pathsep}{os.environ.get('PATH', '')}"
    return folder


FOLDER = install()


def no_upkeep(env):
    """Git cleans a repository up in the background after a commit. A test that compares or removes the folder then
    meets files that come and go, such as .git/objects/maintenance.lock. As variables, for a test can set GIT_CONFIG_GLOBAL."""
    n = int(env.get("GIT_CONFIG_COUNT") or 0)
    for key, value in (("maintenance.auto", "false"), ("gc.auto", "0")):
        env[f"GIT_CONFIG_KEY_{n}"], env[f"GIT_CONFIG_VALUE_{n}"] = key, value
        n += 1
    env["GIT_CONFIG_COUNT"] = str(n)


no_upkeep(os.environ)


def _name_a_hang(seconds):
    """CI sets the seconds a little under the job's own limit: a test that hangs then names itself with a stack
    of every thread. The job's limit would end it without a word."""
    end = time.monotonic() + seconds

    def arm():
        faulthandler.dump_traceback_later(max(end - time.monotonic(), 0.1), exit=True)

    arm()
    # A forked child has no such thread and would wait for it as it exits.
    os.register_at_fork(before=faulthandler.cancel_dump_traceback_later, after_in_parent=arm)


if os.environ.get("AJX_TEST_LIMIT_SECONDS"):
    _name_a_hang(float(os.environ["AJX_TEST_LIMIT_SECONDS"]))


def own_sleep(stand_in):
    """Replaces time.sleep for the calling thread only. A thread that an earlier test left behind (the watchdog of
    a console) sleeps on, instead of taking the exception or the count that a test waits for."""
    real, mine = time.sleep, threading.get_ident()
    return mock.patch.object(time, "sleep", lambda s: stand_in(s) if threading.get_ident() == mine else real(s))
