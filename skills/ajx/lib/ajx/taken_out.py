"""A person can take a secret out of the recorded output of an attempt. The agent's own log, outside of the reports, still has it: no page gets
it from there. (Go: util/takenout.go, and inStream in builtin/claude_code.go.)"""

import json
import os
from contextlib import suppress
from pathlib import Path

from . import util

STREAM_WAS_CHANGED = "execute.raw.jsonl was changed after the agent wrote it, or is gone"


def stream_changed(path, pages):
    """A *.raw.jsonl is not as ajx left it. pages: the digests in the state of the attempt. There is none after a kill, or from an older ajx.
    But ajx stamps each line as it comes, so a later time of the file is somebody else's."""
    changed, data = float("inf"), b""   # one that is not there is as an empty one: a plugin can record nothing
    with suppress(OSError):
        changed, data = os.lstat(path).st_mtime, Path(path).read_bytes()
    if sums := (pages or {}).get(Path(path).name):
        return sums[0] != util.sha256_bytes(data)
    for line in reversed(data.split(b"\n")):   # a kill can cut the last one
        with suppress(ValueError, TypeError, KeyError, AttributeError, RecursionError):
            return changed > util.parse_ts(json.loads(line)["at"]).timestamp() + 1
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
