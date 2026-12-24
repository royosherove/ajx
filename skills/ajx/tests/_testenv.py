"""Give the test process its own environment, so a test's result does not depend on the shell
that started it (the Go suite's internal/testenv). Import it before anything reads the environment."""

import atexit
import os
import shutil
import subprocess
import tempfile
from pathlib import Path

import _guard  # noqa: F401  (no test starts a real agent program)

# What a developer's shell commonly carries and the product reads: cloud and agent sign-in,
# model choice, and shell start-up redirection.
_DROP = ("AWS_", "ANTHROPIC_", "CLAUDE_", "OPENAI_", "CODEX_", "GEMINI_", "GOOGLE_", "KIRO_", "XDG_")
_DROP_NAMES = ("BASH_ENV", "ENV", "ZDOTDIR", "AJX_TRIAL_DIR")  # the last is set by the product for its own hooks
# The agent folders the discovery guard looks for above a workspace.
_MARKS = (".claude", ".codex", ".kiro", ".agents")


def neutral(folder):
    """True when the folder exists and neither it nor a folder above it holds an agent folder."""
    real = Path(folder).resolve()
    return real.is_dir() and not any(os.path.lexists(parent / mark)
                                     for parent in (real, *real.parents) for mark in _MARKS)


def apply():
    """Drop the caller's cloud and agent variables; point HOME and TMPDIR at fresh neutral folders.
    shortcut: a killed test process leaves its ajx-test-* folder behind (atexit does not run)."""
    root = next((folder for folder in (tempfile.gettempdir(), "/tmp", "/var/tmp") if neutral(folder)), None)
    if root is None:
        raise RuntimeError("no temporary folder without agent settings above it; set TMPDIR to one")
    base = Path(tempfile.mkdtemp(prefix="ajx-test-", dir=root))
    atexit.register(shutil.rmtree, base, True)
    for name in list(os.environ):
        if name.startswith(_DROP) or name in _DROP_NAMES:
            del os.environ[name]
    for name, folder in (("HOME", "home"), ("TMPDIR", "tmp")):
        (base / folder).mkdir()
        os.environ[name] = str(base / folder)
    tempfile.tempdir = None  # forget the cached choice
    return base


apply()


def put_back(call):
    """call() must stop because no owed command runs in the reports. The command that ajx names is run word for word, then
    call() again; its result."""
    from ajx import spec
    try:
        call()
    except spec.SpecError as exc:
        lines = [line for line in str(exc).split("\n") if line.startswith("  ") and "mkdir -p -m 700 " in line]
        assert lines, exc
        for line in lines:
            subprocess.run(["/bin/sh", "-c", line], check=True)
        return call()
    raise AssertionError("a command that was owed ran in the reports")
