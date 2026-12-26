"""A [[setup]] can take out of the workspace what leads to the person's own servers or data. An attempt that ended before that
setup is cleaned up all the same, and its [[teardown]] would then work on the person's. (Go: internal/spec/unrun_setup.go.)"""
import os
import re
import shlex

from . import local_things, spec as specmod, waysback
from .owncopy import servers_in, small_text, working_in
from .real_things import LIST, _has, _removed, _settled

_TOUCHES_FILES = re.compile(r"(?:rm|mv|cp|sed|printf|echo|cat|mkdir|rmdir|touch|test|\[|true|:|cd|set|[;&|()\n])\Z")


def still_leads(spec, cell, workspace, since):
    """The files in the workspace that still lead to the person's own things, though a [[setup]] of the trial changes that: each
    with that command, and whether it removes the file. since: when the attempt began, 0 when that is not known."""
    fixture, out = spec["task"].get("fixture_dir"), []
    if not fixture or not spec["setup"]:
        return out
    look = waysback._WaysBack(fixture, os.path.realpath(workspace), True, lambda folder, names: (), "")
    own_env, its = specmod.worker_env(spec, cell, specmod.auth_for(spec, cell)), working_in(look.root)
    working = {pid: one for pid, one in working_in(look.fixture).items() if pid not in its}

    def seen(path, rel):
        text, yours = small_text(path), os.path.join(look.fixture, rel)
        if local_things._STACK.search(rel):
            own = local_things.supabase_id(text)
            if own and own == local_things.supabase_id(small_text(yours)) and not own.startswith("env("):
                out.extend([(rel, cmd, False) for cmd in spec["setup"] if local_things.settled(cmd["run"], rel, own)][:1])
            return
        cmd = next((cmd for cmd in spec["setup"] if _settled(_beside_cd(cmd["run"]), rel)), None)
        if not cmd:
            return
        leads = servers_in(path, rel, working) > 0
        if text and not _has(LIST["skip"], rel) and (text == small_text(yours) or os.path.getmtime(path) < since):   # the copy keeps the time of a file
            leads = leads or any(_has(f["name"], rel) and _has(f["holds"], text) for f in LIST["files"]) or _has(LIST["dotenv"], rel) and any(
                name not in own_env and _leads_elsewhere(name, value) for name, value in re.findall(LIST["assignment"], text, re.A))
        if waysback._database_head(path):   # the attempt's own store has its files in another place
            place, theirs = (look.artifacts(waysback._database_head(at) + os.fsencode(small_text(f"{at}-wal"))) for at in (path, yours))
            leads = place != "" and place == theirs
        remove = _removed(_beside_cd(cmd["run"]), rel)
        if leads and (remove or not _has_override(os.path.dirname(path))):
            out.append((rel, cmd, remove))
    look.seen, look.inner = seen, True
    look.walk()
    return out


def _beside_cd(run):
    """A command without its lines that can work in another folder."""
    return "\n".join(line for line in run.split("\n") if not _has(r"\b(?:cd|pushd)\b", line))


def _leads_elsewhere(name, value):
    """The variable of a .env leads to another machine."""
    for v in LIST["variables"]:
        if value and _has(v["name"], name) and _has(v["leads"], value) and not _has(v["harmless"], value):
            host = re.search(v["remote"], value, re.A)
            if host and not _has(LIST["here"], host[1]):
                return True
    return False


def _has_override(folder):
    """A file in folder gives Terraform another backend."""
    return any(_has(r"^(?:\w*_)?override\.(?:tf|tofu)\Z", name) and "backend" in small_text(os.path.join(folder, name)) for name in os.listdir(folder))


def only_files(run):
    """Whether a command does nothing but read and write files, so that it can run in a cleanup too."""
    if any(part in run for part in ("`", "$(", "<(")):
        return False
    text, tag = "", ""
    for line in run.replace("\\\n", " ").split("\n"):
        if tag:   # what is written, no command
            tag = "" if line.strip() == tag else tag
            continue
        if m := re.search(r"""<<-?[ \t]*["']?(\w+)["']?""", line, re.A):
            tag = m[1]
        text += re.sub(r"[0-9]*>&[0-9]|&>", "", line) + "\n"
    first = True
    for word in waysback.WORD.findall(text):
        if first and not _TOUCHES_FILES.match(word):
            return False
        first = word in ";&|()\n"
    return True


def step_for(undone, token):
    """What the person can type in the workspace in place of the [[setup]] of the first of them."""
    if not undone[0][2]:
        return undone[0][1]["run"].replace("${AJX_RUN_TOKEN}", token).replace("$AJX_RUN_TOKEN", token)
    return " ".join(["rm -f", *(shlex.quote(f"./{rel}") for rel, _, remove in undone if remove)])
