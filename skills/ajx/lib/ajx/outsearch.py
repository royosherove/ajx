"""Look for a check's `expect_stdout` pattern in all of a command's output, with bounded memory.

The output goes, while the command writes it, to a child process that runs this file: `re` cannot be
interrupted and holds every other thread, so a slow pattern would otherwise make ajx deaf to Ctrl-C
and to every time limit.
"""

import codecs
import io
import json
import os
import re
import select
import signal
import subprocess
import sys
import threading
import time

HOLD = 16_000_000     # characters kept from one step to the next; a longer match can be missed
BEFORE = 1000         # characters kept in front of them, for `^`, `\b` and lookbehind

FOUND, ABSENT, LONG, END_ONLY = "found", "absent", "long", "end-only"
NOTES = {
    ABSENT: "expect_stdout not found",
    LONG: f"expect_stdout not found (the output is too long to hold at once: a match longer than {HOLD} "
          "characters is not seen)",
    END_ONLY: f"expect_stdout not found in the last {HOLD} characters (this pattern looks ahead to the end, and "
              "the output is too long to hold at once: the part before was not looked at)",
}


def without_mark(text, pattern):
    """Text without the byte order mark that Excel and PowerShell put in front, unless the pattern names it."""
    return text[1:] if text.startswith("\ufeff") and not re.search(r"(?i)feff|\ufeff", pattern) else text


def names_cr(pattern):
    """How a file is read for a pattern that names a carriage return: (as it is too, only as it is). `[^\\r]\\n`
    asks for a line end without one; `[^\\r\\n]` and `[^\\r]*` are just the rest of a line."""
    for part in ("\\\\", r"[^\r\n]", r"[^\n\r]"):
        pattern = pattern.replace(part, "")
    return re.search(r"\r|\\r|\\x0[dD]", pattern) is not None, \
        re.search(r"\[\^\\r\]($|[^*+{])|\\A\[\^\\r\][*+]\\[Zz]", pattern) is not None


def search(pattern, read, hold=HOLD, lines=True):
    """Search the text that `read(size)` gives as bytes, b"" at its end, for a multi-line `pattern`. Without
    `lines` it is one text, not lines, and must be shorter than 2 * `hold`; with "raw" the line ends stay as they are."""
    regex = re.compile(pattern, re.M if lines else 0)
    looks_ahead = re.search(r"\\Z|\(\?[=!]", pattern) is not None  # right only when the end is known
    at_edge = re.search(r"\$|\\[bB]", pattern) is not None         # right only when the next character is known
    decoder = io.IncrementalNewlineDecoder(codecs.getincrementaldecoder("utf-8")("replace"), translate=lines is True)
    text, start, cut, begun = "", 0, False, False
    while True:
        chunk = read(1 << 20)
        text += decoder.decode(chunk, final=not chunk)
        if text and not begun:
            text, begun = without_mark(text, pattern), True
        if not chunk:
            break
        if len(text) < 2 * hold:
            continue
        if not looks_ahead:
            match = regex.search(text, start)
            if match and at_edge and match.end() == len(text):
                # That may be no real edge. Up to a line end the answer is the same as in the whole text.
                line_end = text.rfind("\n", start)
                match = regex.search(text, start, line_end) if line_end >= 0 else None
            if match:
                return FOUND
        text, start, cut = text[-hold - BEFORE:], BEFORE, True
    if regex.search(text, start):
        return FOUND
    return ABSENT if not cut else END_ONLY if looks_ahead else LONG


class OutputSearch:
    """`feed` takes the output as it comes; `found(tail)` gives (verdict, what to tell the person).

    A search that kept the command waiting for `seconds`, or needs `seconds` after its end, is given up.
    Then `tail`, the stored end of the output, is searched alone, and a miss says that this was not all."""

    def __init__(self, pattern, seconds, lines=True):
        re.compile(pattern)  # a bad pattern is an error before the command runs
        self.pattern, self.seconds, self.waited, self.problem = pattern, seconds, 0.0, ""
        self.busy, self.closed, self.child = threading.Lock(), False, None
        try:
            self.child = subprocess.Popen([sys.executable, "-I", "-S", __file__], stdin=subprocess.PIPE,
                                          stdout=subprocess.PIPE, stderr=subprocess.DEVNULL, start_new_session=True)
            os.set_blocking(self.child.stdin.fileno(), False)
        except (OSError, ValueError) as exc:
            self.problem = f"{type(exc).__name__}: {exc}"
        self.feed(json.dumps([pattern, seconds, lines]).encode() + b"\n")

    def feed(self, chunk):
        with self.busy:
            if self.closed or self.problem:
                return
            try:
                ready = select.poll()
                ready.register(self.child.stdin, select.POLLOUT)
                data = memoryview(chunk)
                while data:
                    began = time.monotonic()
                    can_write = ready.poll(max(self.seconds - self.waited, 0) * 1000)
                    self.waited += time.monotonic() - began
                    if not can_write:
                        self.problem = "the search is slower than the command"
                        self.child.kill()
                        return
                    try:
                        data = data[os.write(self.child.stdin.fileno(), data):]
                    except BlockingIOError:
                        pass
            except (OSError, ValueError):  # it has its answer, or was stopped
                self.closed = True

    def found(self, tail=None):
        answer = self._answer()
        if answer == FOUND or answer in NOTES:
            return answer == FOUND, NOTES.get(answer, "")
        if tail is not None:
            with OutputSearch(self.pattern, 10) as last:
                last.feed(tail.encode())
                if last.found()[0]:
                    return True, ""
        return False, f"expect_stdout not found, and not all of the output was looked at: {self.problem}"

    def _answer(self):
        from .util import check_stop
        end = time.monotonic() + self.seconds
        self.closed = True  # what a background child still writes is not the command's output
        while not self.busy.acquire(timeout=0.1):
            check_stop()
        self.busy.release()
        if self.problem:
            return None
        try:
            self.child.stdin.close()
        except OSError:
            pass
        while self.child.poll() is None:
            check_stop()
            if time.monotonic() >= end:
                self.problem = f"the search took longer than {self.seconds} seconds"
                return None
            time.sleep(0.005)
        answer = self.child.stdout.read().decode()
        self.problem = f"the search ended with code {self.child.returncode}"
        return answer

    def __enter__(self):
        return self

    def __exit__(self, *_):
        from .worker_owner import collect
        self.closed = True
        if self.child is not None:
            self.child.kill()
            # A feed that was waiting for the child ends with it. A Ctrl-C just after the lock was taken leaves
            # it taken, so this is no wait without a limit.
            free = self.busy.acquire(timeout=1)
            collect(self.child)
            self.child.stdout.close()
            try:
                self.child.stdin.close()
            except OSError:
                pass
            if free:
                self.busy.release()


if __name__ == "__main__":
    pattern, seconds, lines = json.loads(sys.stdin.buffer.readline())

    def read(size):
        signal.alarm(0)  # a command may be silent for long
        chunk = sys.stdin.buffer.read1(size)
        signal.alarm(int(seconds) + 5)  # ends a search whose ajx was killed; ajx itself gives up before
        return chunk

    sys.stdout.write(search(pattern, read, lines=lines))
