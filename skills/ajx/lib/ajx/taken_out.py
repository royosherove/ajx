"""A person can take a secret out of the recorded output of an attempt. The agent's own log, outside of the reports, still has it: no page gets
it from there. (Go: util/takenout.go, and inStream in builtin/claude_code.go.)"""

import os
import re
from contextlib import suppress
from pathlib import Path

from . import util

STREAM_WAS_CHANGED = "execute.raw.jsonl is not as ajx left it (changed, deleted, or copied after a kill)"
_STAMPED = re.compile(rb'(?m)^\{"at": ?"([^"]+)"')


def stream_changed(path, state):
    """A *.raw.jsonl is not as ajx left it: what ajx printed into it is on record beside it (util.stream_note). A plugin that writes the file
    itself has a digest in the state of the attempt instead. An older ajx has neither after a kill, then the time tells: ajx stamps each line as
    it comes, so a later time of the file is somebody else's. An empty one is as old as the start."""
    changed, data, state = float("inf"), b"", state or {}   # one that is not there is as an empty one: a plugin can record nothing
    with suppress(OSError):
        changed, data = os.lstat(path).st_mtime, Path(path).read_bytes()
    with suppress(OSError, ValueError, KeyError, TypeError):
        note = util.read_json(util.stream_note(path))
        return util.sha256_bytes(data[:note["bytes"]]) != note["sha256"]
    if sums := (state.get("pages") or {}).get(Path(path).name):
        return sums[0] != util.sha256_bytes(data)
    last, room = ("", 1) if data else ((state.get("execute") or {}).get("started_at"), 5)
    for line in _STAMPED.finditer(data):   # a kill can cut the last one
        last = line[1].decode("utf-8", "replace")
    try:
        return changed > util.parse_ts(last).timestamp() + room
    except (ValueError, TypeError, AttributeError):
        return True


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
