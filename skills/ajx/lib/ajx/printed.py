"""What ajx prints is often saved beside the trial: `ajx run t.toml | tee logs/run.txt`, `ajx status t.toml >>
NOTES.md`. Those lines, and only those, are ajx's own there; the comparison of the trial's files takes them away
(inputfiles.py). ajx cannot see where a pipe leads, so it keeps a short digest of each line it printed in
<trial folder>/.ajx-console/printed.log, one per line.

internal/util/printed.go is the same code; the file is shared."""

import hashlib
import io
import os
import stat
import sys
import tempfile
import threading
from pathlib import Path

PRINTED_FILE = "printed.log"
# the size at which the older half of the list is dropped; a file that holds an output from before that is compared
# like any other
MAX_PRINTED = 4 << 20
CLEAR_LINE = 12   # so many characters without spaces has a line that no person writes by chance: "}" tells nothing
LONG_PART = 32    # a part of a line this long is noted before its end comes

_LOCK = threading.RLock()   # a stop can print in the middle of a note
_OWN = set()     # digests of this process
_KNOWN = set()   # digests that are in the file
_PATH = None
_WATCHED = False   # stdout or stderr goes into a file or a pipe


def _digest(line):
    return hashlib.sha256(line).hexdigest()[:16]


def _saves(fd):
    """Whether what is written there goes into a file or a pipe."""
    try:
        mode = os.fstat(fd).st_mode
    except OSError:
        return False
    return stat.S_ISREG(mode) or stat.S_ISFIFO(mode) or stat.S_ISSOCK(mode)


class Noted(io.FileIO):
    """Notes the lines before it writes them: who reads the file at any moment finds the note of all that is
    in it."""

    def __init__(self, fd, *args, **kwargs):
        super().__init__(fd, *args, **kwargs)
        self._saves, self._part = _saves(fd), b""   # part: a line whose end has not come

    def write(self, data):
        if self._saves:
            with _LOCK:
                *lines, self._part = (self._part + bytes(data)).split(b"\n")
                if len(self._part) >= LONG_PART:
                    lines.append(self._part)
                fresh = {_digest(line) for line in lines} - _OWN
                _OWN.update(fresh)
                _append(fresh)
        return super().write(data)


def into_a_file():
    """Whether stdout or stderr goes straight into a file."""
    for fd in (1, 2):
        try:
            if stat.S_ISREG(os.fstat(fd).st_mode):
                return True
        except OSError:
            pass
    return False


def _append(digests):
    text = "".join(f"{digest}\n" for digest in sorted(digests - _KNOWN))
    if _PATH and text:
        try:   # opened each time: another ajx may have replaced the file
            fd = os.open(_PATH, os.O_WRONLY | os.O_CREAT | os.O_APPEND, 0o600)
            with open(fd, "wb", buffering=0) as fh:
                fh.write(text.encode())
        except OSError:
            pass   # without a note one more file is called changed


def _empty_note(path):
    return "empty " + _digest(os.fsencode(path))


def note_empty(path):
    """Note that this process's output goes to a file that is empty so far (`2> logs/doctor.err`)."""
    with _LOCK:
        _append({_empty_note(path)})


def watch():
    """From now on, what goes to stdout and stderr is noted when it goes into a file or a pipe."""
    global _WATCHED
    for fd, name in ((1, "stdout"), (2, "stderr")):
        stream = getattr(sys, name)
        if stream is None or not _saves(fd):
            continue
        stream.flush()
        _WATCHED = True
        raw = Noted(fd, "wb", closefd=False)
        noted = io.TextIOWrapper(
            raw if isinstance(stream.buffer, io.FileIO) else io.BufferedWriter(raw), encoding=stream.encoding,
            errors=stream.errors, line_buffering=stream.line_buffering, write_through=stream.write_through)
        setattr(sys, name, noted)
        setattr(sys, f"__{name}__", noted)   # Python flushes this one as it exits


def make_state_dir(folder):
    """A console's state folder, with a .gitignore: what it holds must not be committed beside the reports."""
    folder = Path(folder)
    folder.mkdir(mode=0o700, exist_ok=True)
    if not (folder / ".gitignore").exists():
        (folder / ".gitignore").write_text("*\n", encoding="ascii")


def keep(folder):
    """Save the digests of what this process printed, and will print, in a console's state folder."""
    global _PATH, _KNOWN
    path = Path(folder) / PRINTED_FILE
    with _LOCK:
        if _PATH == path or not _WATCHED:
            return
        try:
            if path.is_symlink() or path.exists() and not path.is_file():
                return
            if path.exists() and path.stat().st_size > MAX_PRINTED:
                _trim(path)
            make_state_dir(folder)
        except OSError:
            return
        _PATH, _KNOWN = path, _read(path)
        _append(_OWN)


def _trim(path):
    if path.stat().st_size > 4 * MAX_PRINTED:   # not ajx's work
        path.unlink()
        return
    data = path.read_bytes()
    data = data[len(data) // 2:]
    fd, name = tempfile.mkstemp(prefix=f".{PRINTED_FILE}-", suffix=".tmp", dir=path.parent)
    try:
        with open(fd, "wb") as fh:
            fh.write(data[data.find(b"\n") + 1:])
        os.replace(name, path)
    except OSError:
        os.unlink(name)


def _read(path):
    try:
        info = os.lstat(path)
        if stat.S_ISREG(info.st_mode) and info.st_size <= 4 * MAX_PRINTED:
            return set(Path(path).read_text(encoding="ascii", errors="replace").split("\n"))
    except OSError:
        pass
    return set()


def _read_part(path, start, end):
    with open(path, "rb") as fh:
        fh.seek(start)
        data = fh.read(end - start)
    return data if len(data) == end - start else None


def _clear(line):
    return sum(map(len, line.split())) >= CLEAR_LINE


class Printed:
    """What ajx printed: all commands noted in a state folder, and this process. It is read at the first question;
    a file's size must be taken before that: all that was in the file then is noted."""

    def __init__(self, folder):
        self.path, self._known = Path(folder) / PRINTED_FILE, None

    def _all(self):
        if self._known is None:
            with _LOCK:
                self._known = _read(self.path) | _OWN
        return self._known

    def only(self, path, start, end):
        """Whether the file's bytes from start to end are lines that ajx printed."""
        known = self._all()
        if start >= end or len(known) <= 1:
            return False
        try:
            data = _read_part(path, start, end)
        except OSError:
            return False
        lines = data.removesuffix(b"\n").split(b"\n") if data else []
        return all(not line or _digest(line) in known for line in lines) and any(map(_clear, lines))

    def empty(self, path):
        """Whether an empty file is one that a command's output went to."""
        return _empty_note(path) in self._all()


def without_own_output(path, size):
    """How much of a file of this size was in it before this process printed into it."""
    if not _OWN:
        return size
    try:
        data = _read_part(path, 0, size)
    except OSError:
        return size
    if not data or not data.endswith(b"\n"):
        return size
    lines, found = data[:-1].split(b"\n"), False
    with _LOCK:
        while lines and _digest(lines[-1]) in _OWN:
            line = lines.pop()
            found = found or _clear(line)
            size -= len(line) + 1
    return size if found else len(data)
