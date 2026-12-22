"""Look for a check's `expect_stdout` pattern in all of a command's output, with bounded memory.

A short output is searched here. A longer one goes, while the command writes it, to a child process that
runs this file: `re` cannot be interrupted and holds every other thread, so a slow pattern on a long
output would otherwise make ajx deaf to Ctrl-C and to the check's time limit.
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

SHORT = 8000          # bytes searched without a child process
HOLD = 16_000_000     # characters kept from one step to the next; a longer match can be missed
BEFORE = 1000         # characters kept in front of them, for `^`, `\b` and lookbehind

FOUND, ABSENT, HELD, LONG, END_ONLY = "found", "absent", "held", "long", "end-only"
NOTES = {
    ABSENT: "expect_stdout not found",
    HELD: "expect_stdout not found (a background process still held the output 5 seconds after the command "
          "ended; what it wrote later was not looked at)",
    LONG: f"expect_stdout not found (the output is too long to hold at once: a match longer than {HOLD} "
          "characters is not seen)",
    END_ONLY: f"expect_stdout not found in the last {HOLD} characters (this pattern looks ahead to the end, and "
              "the output is too long to hold at once: the part before was not looked at)",
}


def search(pattern, read, hold=HOLD):
    """Search the text that `read(size)` gives as bytes, b"" at its end, for a multi-line `pattern`."""
    regex = re.compile(pattern, re.M)
    looks_ahead = re.search(r"\\Z|\(\?[=!]", pattern) is not None  # right only when the end is known
    at_edge = re.search(r"\$|\\[bB]", pattern) is not None         # right only when the next character is known
    decoder = io.IncrementalNewlineDecoder(codecs.getincrementaldecoder("utf-8")("replace"), translate=True)
    text, start, cut = "", 0, False
    while True:
        chunk = read(1 << 20)
        text += decoder.decode(chunk, final=not chunk)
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
    """`feed` takes the output as it comes; `found` gives (verdict, what to tell the person). A
    search that kept the command waiting for half of `seconds`, or needs `seconds` after its end, is
    given up and said to be: a slow pattern is not the command's time limit."""

    def __init__(self, pattern, seconds):
        re.compile(pattern, re.M)  # a bad pattern is an error before the command runs
        self.pattern, self.head, self.child, self.problem = pattern, b"", None, ""
        self.busy, self.closed, self.seconds, self.waited = threading.Lock(), False, seconds, 0.0

    def feed(self, chunk):
        with self.busy:
            if self.closed or self.problem:
                return
            if self.child is None:
                self.head += chunk
                if len(self.head) <= SHORT:
                    return
                chunk = json.dumps([self.pattern, self.seconds]).encode() + b"\n" + self.head
                try:
                    self.child = subprocess.Popen([sys.executable, "-I", __file__], stdin=subprocess.PIPE,
                                                  stdout=subprocess.PIPE, stderr=subprocess.DEVNULL,
                                                  start_new_session=True)
                except (OSError, ValueError) as exc:
                    self.problem = f"{type(exc).__name__}: {exc}"
                    return
                os.set_blocking(self.child.stdin.fileno(), False)
            try:
                ready = select.poll()
                ready.register(self.child.stdin, select.POLLOUT)
                data = memoryview(chunk)
                while data:
                    began = time.monotonic()
                    can_write = ready.poll(max(self.seconds / 2 - self.waited, 0) * 1000)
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

    def found(self):
        from .util import check_stop
        end = time.monotonic() + self.seconds
        self.closed = True  # what a background child still writes is not the command's output
        while not self.busy.acquire(timeout=0.1):
            check_stop()
            if time.monotonic() >= end:
                return False, self._unseen(f"the search took longer than {self.seconds} seconds")
        self.busy.release()
        if self.problem:
            return False, self._unseen(self.problem)
        if self.child is None:
            answer = search(self.pattern, io.BytesIO(self.head).read)
            return answer == FOUND, NOTES.get(answer, "")
        try:
            self.child.stdin.close()
        except OSError:
            pass
        while self.child.poll() is None:
            check_stop()
            if time.monotonic() >= end:
                return False, self._unseen(f"the search took longer than {self.seconds} seconds")
            time.sleep(0.02)
        answer = self.child.stdout.read().decode()
        if answer == FOUND or answer in NOTES:
            return answer == FOUND, NOTES.get(answer, "")
        return False, self._unseen(f"the search ended with code {self.child.returncode}")

    @staticmethod
    def _unseen(why):
        return f"could not look for expect_stdout in all of the output: {why}"

    def __enter__(self):
        return self

    def __exit__(self, *_):
        self.closed = True
        if self.child is not None:
            self.child.kill()
        with self.busy:  # a feed that was waiting for the child has ended with it
            if self.child is not None:
                self.child.kill()
                self.child.wait()
                self.child.stdout.close()
                try:
                    self.child.stdin.close()
                except OSError:
                    pass


if __name__ == "__main__":
    pattern, seconds = json.loads(sys.stdin.buffer.readline())

    def read(size):
        chunk = sys.stdin.buffer.read1(size)
        signal.alarm(int(seconds) + 5)  # ends a search whose ajx was killed; ajx itself gives up before
        return chunk

    sys.stdout.write(search(pattern, read))
