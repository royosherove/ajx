"""A person can take a secret out of the recorded output of an attempt. The agent's own log, outside of the reports, still has it: no page gets
it from there. (Go: util/takenout.go, and inStream in builtin/claude_code.go.)"""

import os
import re
from contextlib import suppress
from pathlib import Path

from . import base, util

WAS_CHANGED = " is not as ajx left it (changed, deleted, or copied after a kill)"
_SAID_MARK = re.compile(r"(?m)\n?^\[ajx: (.*)\]$\n?")
_STAMPED = re.compile(rb'(?m)^\{"at": ?"([^"]+)"')


def stream_changed(path, state):
    """A *.raw.jsonl is not as ajx left it: what ajx printed into it is on record beside it (util.stream_note). A plugin that writes the file
    itself has a digest in the state of the attempt instead. An older ajx has neither after a kill, then the time tells: ajx stamps each line as
    it comes, so a later time of the file is somebody else's. An empty one is as old as the start."""
    changed, data, state = float("inf"), b"", state or {}   # one that is not there is as an empty one: a plugin can record nothing
    with suppress(OSError):
        changed, data = os.lstat(path).st_mtime, Path(path).read_bytes()
    if len(lines := util.note_lines(util.stream_note(path))) > 1:
        return util.line_changed(lines[0], data)
    if sums := (state.get("pages") or {}).get(Path(path).name):
        return sums[0] != util.sha256_bytes(data)
    last, room = ("", 1) if data else ((state.get("execute") or {}).get("started_at"), 5)
    for line in _STAMPED.finditer(data):   # a kill can cut the last one
        last = line[1].decode("utf-8", "replace")
    try:
        return changed > util.parse_ts(last).timestamp() + room
    except (ValueError, TypeError, AttributeError):
        return True


def _words(path, state):
    """The words that stand in the stream_note now, and whether a person changed or deleted them. Only an agent that speaks in pieces has some."""
    note, has = util.stream_note(path), ((state or {}).get("execute") or {}).get("output_note") is True
    if len(lines := util.note_lines(note)) == 4:
        return lines[3].decode("utf-8", "replace"), has and util.words_cut(note)
    return "", has and Path(path).name == "execute.raw.jsonl"


def output_changed(run_dir, state):
    """Which file with the worker's output is not as ajx left it, or ""."""
    raw, errors = Path(run_dir) / "execute.raw.jsonl", Path(run_dir) / "execute.stderr.txt"
    if stream_changed(raw, state):
        return raw.name
    if _words(raw, state)[1]:
        return util.stream_note(raw).name
    lines = util.note_lines(util.stream_note(raw))
    return errors.name if len(lines) == 4 and util.line_changed(lines[1], errors.read_bytes() if errors.is_file() else b"") else ""


def said_now(path, state):
    """stream_records of an agent that speaks in pieces. When a person changed the joined words in the stream_note, these stand in it."""
    words, changed = _words(path, state)
    now, marks = {}, _SAID_MARK.split(re.sub("\\S{0,200}\0+\\S{0,200}", " ", words) if changed else "")[1:]   # a hole, where a shorter text took the place while the agent went on: the words at its two sides go too
    for of, text in zip(marks[::2], marks[1::2]):
        now[of] = text if of.startswith("shown") else now.get(of, "") + text
    for at, ev, line in base.stream_records(path):
        if changed and isinstance(ev, dict):
            if ev.get("type") == "runFinished" and isinstance(ev.get("data"), dict):   # Kiro CLI repeats all that was said, also after a cut
                ev["data"]["finalText"] = ""
            of, parts = util.pieces(ev)
            if of == "said":
                of = max((begin for begin in now if begin <= (at or "")), default="")   # a time, or shown by
            for part, key in parts:
                part[key], now[of] = now.get(of, ""), ""   # the first piece has all of it
        yield at, ev, line


class InStream:
    """What the recorded output has now, when it is not as ajx left it: a person can have taken a secret out of it, and the transcript in the
    agent's own folder still has it. So of a text only what stands here counts."""

    def __init__(self):
        self.blocks, self.left_out = {}, 0

    @staticmethod
    def _key(message, block):
        kind = block.get("type") if isinstance(block, dict) else None
        return {"text": ("text", message), "tool_use": ("call", block.get("id")), "tool_result": ("result", block.get("tool_use_id"))}.get(kind) if kind else None

    def add(self, ev):
        msg = ev.get("message") if isinstance(ev.get("message"), dict) else {}
        for block in msg["content"] if isinstance(msg.get("content"), list) else ():
            if key := self._key(msg.get("id"), block):
                self.blocks.setdefault(key, []).append(block)

    def now(self, message, block):
        """This block of the transcript as it stands in the recorded output; None when it is not there."""
        key = self._key(message, block)
        if not key:
            return block
        found = self.blocks[key].pop(0) if self.blocks.get(key) else None
        if any((found or {}).get(part) != block.get(part) for part in ("text", "name", "input", "content")):
            self.left_out += 1
        return found
