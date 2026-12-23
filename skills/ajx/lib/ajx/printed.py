"""What ajx prints is often saved beside the trial: `ajx run t.toml | tee logs/run.txt`, `ajx status t.toml >>
NOTES.md`. Those bytes, and only those, are ajx's own there; the comparison of the trial's files takes them
away (inputfiles.py). ajx cannot see where a pipe leads, so it keeps a digest of what it printed, after each
write, in <trial folder>/.ajx-console/printed.log:

    <digest of the command's output before this write, or -> <its size now> <its digest now>
    empty 1 <digest of the path>    a file that a command's output went to, and nothing came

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

_LOCK = threading.RLock()   # a stop can print in the middle of a note
_STREAMS = [[hashlib.sha256(), 0, False] for _ in range(3)]   # stdout, stderr, both as `2>&1` joins them: digest, size, text
_OWN = []   # the notes of this process
_PATH = None
_WATCHED = False   # stdout or stderr goes into a file or a pipe


def _saves(fd):
    """Whether what is written there goes into a file or a pipe."""
    try:
        mode = os.fstat(fd).st_mode
    except OSError:
        return False
    return stat.S_ISREG(mode) or stat.S_ISFIFO(mode) or stat.S_ISSOCK(mode)


class _Noted(io.FileIO):
    """Notes the bytes before it writes them: who reads the file at any moment finds the note of all that is
    in it."""

    def write(self, data):
        streams, data, written = (self.fileno() - 1, 2), bytes(data), 0
        with _LOCK:
            before = {i: [_STREAMS[i][0].copy(), *_STREAMS[i][1:]] for i in streams}
            _note(streams, data)
        try:
            written = super().write(data)
            return written
        finally:
            if (written or 0) < len(data):   # a stop cut it short, or the reader is gone: the rest may come again
                with _LOCK:
                    for i in streams:
                        _STREAMS[i] = before[i]
                    if written:
                        _note(streams, data[:written])


def _note(streams, data):
    lines = []
    for i in streams:
        stream = _STREAMS[i]
        before = stream[0].hexdigest() if stream[2] else "-"
        stream[0].update(data)
        stream[1] += len(data)
        stream[2] = stream[2] or bool(data.strip(b" \t\r\n\v\f"))   # more than white space so far
        note = (before, stream[1], stream[0].hexdigest())
        if stream[2] and note not in _OWN[-1:]:
            _OWN.append(note)
            lines.append(note)
    _append(lines)


def _append(notes):
    if _PATH and notes:
        try:   # opened each time: another ajx may have replaced the file
            fd = os.open(_PATH, os.O_WRONLY | os.O_CREAT | os.O_APPEND, 0o600)
            with open(fd, "wb", buffering=0) as fh:
                fh.write("".join(f"{before} {size} {digest}\n" for before, size, digest in notes).encode())
        except OSError:
            pass   # without a note one more file is called changed


def _empty_note(path):
    return "empty", 1, hashlib.sha256(os.fsencode(path)).hexdigest()


def note_empty(path):
    """Note that this process's output goes to a file that is empty so far (`2> logs/doctor.err`)."""
    with _LOCK:
        _append([_empty_note(path)])


def watch():
    """From now on, what goes to stdout and stderr is noted when it goes into a file or a pipe."""
    global _WATCHED
    for fd, name in ((1, "stdout"), (2, "stderr")):
        stream = getattr(sys, name)
        if stream is None or not _saves(fd):
            continue
        stream.flush()
        _WATCHED = True
        raw = _Noted(fd, "wb", closefd=False)
        setattr(sys, name, io.TextIOWrapper(
            raw if stream.write_through else io.BufferedWriter(raw), encoding=stream.encoding, errors=stream.errors,
            line_buffering=stream.line_buffering, write_through=stream.write_through))


def make_state_dir(folder):
    """A console's state folder, with a .gitignore: what it holds must not be committed beside the reports."""
    folder = Path(folder)
    folder.mkdir(mode=0o700, exist_ok=True)
    if not (folder / ".gitignore").exists():
        (folder / ".gitignore").write_text("*\n", encoding="ascii")


def keep(folder):
    """Save the digests of what this process printed, and will print, in a console's state folder."""
    global _PATH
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
        _PATH = path
        _append(_OWN)


def _trim(path):
    data = path.read_bytes()
    data = data[len(data) // 2:]
    fd, name = tempfile.mkstemp(prefix=f".{PRINTED_FILE}-", suffix=".tmp", dir=path.parent)
    try:
        with open(fd, "wb") as fh:
            fh.write(data[data.find(b"\n") + 1:])
        os.replace(name, path)
    except OSError:
        os.unlink(name)


def _add(digest, fh, size):
    """Read size bytes into digest; False when there are fewer."""
    while size > 0:
        block = fh.read(min(size, 1 << 20))
        if not block:
            return False
        digest.update(block)
        size -= len(block)
    return True


class Printed:
    """What ajx printed, of all commands noted in a state folder and of this process. It is read at the first
    question; a file's size must be taken before that: all that was in the file then is noted."""

    def __init__(self, folder):
        self.path, self._next, self._all = Path(folder) / PRINTED_FILE, None, set()

    def _read(self):
        if self._next is not None:
            return self._next
        with _LOCK:
            notes = dict.fromkeys(_OWN)
        try:
            info = os.lstat(self.path)
            text = self.path.read_text(encoding="ascii", errors="replace") \
                if stat.S_ISREG(info.st_mode) and info.st_size <= 4 * MAX_PRINTED else ""
        except OSError:
            text = ""
        for line in text.split("\n"):
            part = line.split()
            if len(part) == 3 and len(part[2]) == 64 and part[1].isdecimal() and 0 < int(part[1]) < 1 << 62:
                notes[part[0], int(part[1]), part[2]] = None
        self._next = {}
        for before, size, digest in sorted(notes, key=lambda note: note[1]):
            self._next.setdefault(before, []).append((size, digest))
            self._all.add(digest)
        return self._next

    def holds(self, digest):
        """Whether content with this sha256 is the output of one command, or its beginning."""
        self._read()
        return digest in self._all

    def empty(self, path):
        """Whether an empty file is one that a command's output went to."""
        return _empty_note(path)[1:] in self._read().get("empty", ())

    def only(self, path, start, end):
        """Whether the file's bytes from start to end are outputs of ajx, one after the other, each whole or, when
        it was cut short, its beginning."""
        following = self._read()
        if start >= end or not following:
            return False
        try:
            with open(path, "rb") as fh:
                while start < end:
                    fh.seek(start)
                    digest, read, fits, at = hashlib.sha256(), 0, 0, "-"
                    while at is not None:
                        here, at = at, None
                        for size, wanted in following.get(here, ()):
                            if start + size > end:
                                break
                            if not _add(digest, fh, size - read):
                                return False
                            read = size
                            if digest.hexdigest() == wanted:
                                at, fits = wanted, size
                                break
                    if not fits:
                        return False
                    start += fits
        except OSError:
            return False
        return True


def without_own_output(path, size):
    """How much of a file of this size was in it before this process printed into it."""
    with _LOCK:
        own = _OWN[::-1]
    try:
        with open(path, "rb") as fh:
            for _, length, wanted in own:
                if length <= size:
                    digest = hashlib.sha256()
                    fh.seek(size - length)
                    if _add(digest, fh, length) and digest.hexdigest() == wanted:
                        return size - length
    except OSError:
        pass
    return size
