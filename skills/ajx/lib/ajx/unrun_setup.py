"""A [[setup]] can take out of the workspace what leads to the person's own servers or data. An attempt that ended before that
setup is cleaned up all the same, and its [[teardown]] would then work on the person's. (Go: internal/spec/unrun_setup.go.)"""
import os
import re

from . import local_things, spec as specmod, waysback
from .owncopy import servers_in, small_text, working_in
from .real_things import _settled

_NEW_NAME = re.compile(r"project_id.*?([\w.-]*)\$\{?AJX_RUN_TOKEN\}?([\w.-]*)", re.A)   # what a [[setup]] gives a Supabase stack


def before_teardown(spec, workspace, token, done):
    """Does in the workspace what a [[setup]] of the trial says and has not done: it removes the copied note of a server that runs
    and a store of MLflow, and gives a Supabase stack another name. done: the commands of [[setup]] that ended well. Returns what
    it did, and why no [[teardown]] command may run, "" when they may."""
    fixture, stays, said, took, left = spec["task"].get("fixture_dir"), [], [], [], ""
    every = "".join(f"{cmd.get('run') or ''}\n" for cmd in spec["setup"])
    for cmd in spec["setup"]:
        for line in (cmd.get("run") or "").split("\n") if cmd.get("run") not in done else ():
            if re.search(r"\b(?:cd|pushd)\b", line, re.A):   # from here on it can work elsewhere
                break
            left += f"{line}\n"
    if not fixture or "project_id" not in every and "rm" not in left:
        return said, ""
    root = os.path.realpath(workspace)
    look = waysback._WaysBack(fixture, root, True, lambda folder, names: (), "")
    its = working_in(root)
    working = {pid: one for pid, one in working_in(look.fixture).items() if pid not in its}

    def failed(rel):
        stays.append(f"ajx did not run this command: {rel} in {root} still leads to your own servers or data. Its [[setup]] had not run, and ajx could not do it. Do that there yourself, then repeat the cleanup")

    def seen(path, rel):
        if local_things._STACK.search(rel):
            text = small_text(path)
            own = local_things.supabase_id(text)
            if not own or own != local_things.supabase_id(small_text(os.path.join(look.fixture, rel))) or own.startswith("env(") or not local_things.settled(every, rel, own):
                return
            m = _NEW_NAME.search(every)
            name = f"{m[1]}{token}{m[2]}" if m else f"ajx-{token}"
            text = re.sub(r"""(project_id["']?[ \t]*[=:][ \t]*["'])""" + re.escape(own.strip("'")) + r"""(?=["'])""", lambda m: m[1] + name, text)
            try:
                if local_things.supabase_id(text) == own:
                    return failed(rel)
                with open(path, "w", encoding="utf-8", errors="surrogateescape", newline="") as handle:
                    handle.write(text)
            except OSError:
                return failed(rel)
            said.append(f"{rel} in the workspace had your own project_id. Before the cleanup ajx wrote {name} there, so that no command takes your own stack from that file")
            return
        if not _settled(left, rel):
            return
        leads = servers_in(path, rel, working) > 0
        if b"artifact_location" in (store := waysback._database_head(path)):
            place = look.artifacts(store + os.fsencode(small_text(f"{path}-wal")))
            leads = place != "" and not specmod._inside(os.path.realpath(place), root)
        if leads:
            try:
                os.remove(path)
                took.append(rel)
            except OSError:
                failed(rel)
    look.seen, look.inner = seen, True
    look.walk()
    if took:
        said.append(f"the [[setup]] that removes {waysback._some_of(took)} had not run. ajx removed that from the workspace before the cleanup, because it leads to your own servers or data")
    return said, stays[-1] if stays else ""
