"""A [[setup]] can take out of the workspace what leads to the person's own servers or data. An attempt that ended before that
setup is cleaned up all the same, and its [[teardown]] would then work on the person's. (Go: internal/spec/unrun_setup.go.)"""
import os
import re
import shlex

from . import local_things, spec as specmod, waysback
from .owncopy import servers_in, small_text, working_in
from .real_things import LIST, _has, _removed, _settled

_TOUCHES_FILES = {"rm", "mv", "cp", "sed", "printf", "echo", "cat", "mkdir", "rmdir", "touch", "chmod", "ls", "test", "[", "true", ":", "cd", "set", "exit"}
_HERE_DOCUMENT = re.compile(r"""<<[ \t]*(?:'(\w+)'|"(\w+)"|(\w+))""", re.A)
_SED_OPTION = re.compile(r"(?:-[Enr]*i?|-i\.\w+|-e|--in-place(?:=\.\w+)?)\Z", re.A)
# sed can start programs and write other files too, so only `s` and `d` count.
_ONE = r"[ \t]*(?:[0-9,$]+|/(?:[^/\\\n]|\\.)*/)?[ \t]*(?:d|" + "|".join(f"s{d}" + rf"(?:[^{d}\\\n]|\\.)*{d}" * 2 + "[gpI0-9]*" for d in ("/", r"\|", "#", ",", ":", "@")) + r")[ \t]*"
_SED_REPLACES = re.compile(rf"{_ONE}(?:[;\n]{_ONE})*\Z")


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
        # The copy keeps the time of a file, and the person can have changed theirs since.
        if text and not _has(LIST["skip"], rel) and (text == small_text(yours) or os.path.getmtime(path) < since <= (os.path.getmtime(yours) if os.path.exists(yours) else since)):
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
    return any(_has(r"^(?:\w*_)?override\.(?:tf|tofu)(?:\.json)?\Z", name) and "backend" in small_text(os.path.join(folder, name)) for name in os.listdir(folder))


def only_files(run):
    """Whether a command does nothing but read and write files, so that it can run in a cleanup too. What it does not know in
    full is a no."""
    words, word, quote, tag, i = [], None, "", "", -1   # words: of one command

    def ends():   # the word, and the command with it
        nonlocal words, word
        its, words, word = words + ([] if word is None else [word]), [], None
        if not its or its[0] != "sed":
            return not its or its[0] in _TOUCHES_FILES
        script = next((one for one in its[1:] if not one.startswith("-") and one), "")
        at = its.index(script) if script else len(its)
        return all(_SED_OPTION.match(one) for one in its[1:at] if one) and bool(_SED_REPLACES.match(script)) and "-e" not in its[at + 1:]
    while (i := i + 1) < len(run):
        c, rest = run[i], run[i:i + 2]
        if quote == "'":
            quote, word = ("", word) if c == quote else (quote, word + c)
        elif c == "`" or rest == "$(":
            return False
        elif c == "\\":
            i += 1
            if i == len(run):
                return False
            if run[i] != "\n":
                word = (word or "") + ("\\" if quote and run[i] not in '$`"\\' else "") + run[i]
        elif quote:
            quote, word = ("", word) if c == quote else (quote, word + c)
        elif c in "'\"":
            if (word or "").endswith("$"):
                return False
            quote, word = c, word or ""
        elif c == "#" and word is None:
            i = run.find("\n", i) - 1 if "\n" in run[i:] else len(run)
        elif c in "<>" and word is None and not words:   # its file would count as the command
            return False
        elif rest == "<<":
            m = _HERE_DOCUMENT.match(run, i)
            if not m or tag:
                return False
            tag, i = m[1] or m[2] or m[3], m.end() - 1
        elif c in "<>":
            if run[i + 1:i + 2] == "(":
                return False
            i += rest in (">&", ">>")
            if word is not None:
                words, word = [*words, word], None
        elif rest in ("&&", "||"):
            i += 1
            if not ends():
                return False
        elif c == "&":
            return False
        elif c in ";|()\n":
            if not ends():
                return False
            if c == "\n" and tag:   # what is written, no command
                end = run.find(f"\n{tag}\n", i)
                end = end + len(tag) + 1 if end >= 0 else len(run) if run.endswith(f"\n{tag}") and i < len(run) - len(tag) else -1
                if end < 0 or "`" in run[i:end] or "$(" in run[i:end]:
                    return False
                i, tag = end, ""
        elif c in " \t":
            if word is not None:
                words, word = [*words, word], None
        else:
            word = (word or "") + c
    return not quote and not tag and ends()


def step_for(undone, token):
    """What the person can type in the workspace in place of the [[setup]] of the first of them, "" when that does more."""
    if not undone[0][2]:
        run = undone[0][1]["run"]
        return run.replace("${AJX_RUN_TOKEN}", token).replace("$AJX_RUN_TOKEN", token) if only_files(run) else ""
    return " ".join(["rm -f", *(shlex.quote(f"./{rel}") for rel, _, remove in undone if remove)])
