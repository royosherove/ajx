"""A [[setup]] can take out of the workspace what leads to the person's own servers or data. An attempt that ended before that
setup is cleaned up all the same, and its [[teardown]] would then work on the person's. (Go: internal/spec/unrun_setup.go.)"""
import os
import re
import shlex

from . import local_things, spec as specmod, waysback
from .owncopy import servers_in, small_text, working_in
from .real_things import LIST, _has, _removed, _settled

# Each text fits in one way only: the search would take very long else.
_WORD = r"""(?:[\w./*=:,%+@~\[\]-]|\$(?:\{\w+\}|\w)|'[^']*'|"(?:[^"`\\$]|\\.|\$(?:\{\w+\}|\w))*")+"""


def _script(quote, text):
    """Of sed, which can start programs too: only `s` and `d` count."""
    by = "|".join(f"s{d}" + f"(?:[^{d}{text})*{d}" * 2 + "[gpI0-9]*" for d in ("/", r"\|", "#", ",", ":", "@"))
    one = rf"[ \t]*(?:(?:[0-9,]+|/(?:[^/{text})*/)[ \t]*)?(?:d|{by})[ \t]*"
    return f"{quote}{one}(?:;{one})*{quote}"


_SED = (r"""sed(?:[ \t]+(?:-[Enr]*i?|-i\.\w+|''|""))*[ \t]+(?:""" + _script("'", r"\\\n']|\\.") + "|" + _script('"', r"""\\\n"`$]|\\[^\\\n]|\$\{?AJX_RUN_TOKEN\}?""")
        + rf")(?:[ \t]+[\w./*](?:{_WORD})?)*")
_COMMAND = (r"(?:(?:rm|mv|cp|printf|echo|cat|mkdir|rmdir|touch|chmod|ls|test|\[|true|cd|set|exit)"
            rf"(?:[ \t]+{_WORD}|[ \t]*(?:>>?|<)[ \t]*{_WORD}|[ \t]*>&[0-9])*|{_SED})"
            r"(?:[ \t]*<<[ \t]*(?:'EOF'|EOF)[ \t]*\n(?:(?:[^E\n$`][^\n$`]*)?\n)*EOF)?(?:[ \t]+#[^\n]*)?")   # the text has no line that begins with E
_ONLY_FILES = re.compile(rf"^[ \t\n]*(?:#[^\n]*\n[ \t\n]*)*{_COMMAND}(?:[ \t]*(?:(?:&&|\|\||\|)[ \t\n]*|;[ \t]*|(?:;[ \t]*)?\n[ \t\n]*(?:#[^\n]*\n[ \t\n]*)*){_COMMAND})*[ \t]*;?[ \t\n]*\Z", re.A)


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
        yours = os.path.join(look.fixture, rel)
        if local_things._STACK.search(rel):
            own = local_things.supabase_id(small_text(path))
            if own and own == local_things.supabase_id(small_text(yours)) and not own.startswith("env("):
                out.extend([(rel, cmd, False) for cmd in spec["setup"] if local_things.settled(cmd["run"], rel, own)][:1])
            return
        cmd = next((cmd for cmd in spec["setup"] if _settled(_beside_cd(cmd["run"]), rel)), None)
        if not cmd:
            return
        leads = servers_in(path, rel, working) > 0
        # The copy keeps the time of a file, and the person can have changed theirs since.
        text, theirs = small_text(path), small_text(yours)
        copied = text != "" and (text == theirs or os.path.getmtime(path) < since <= (os.path.getmtime(yours) if os.path.exists(yours) else since))

        def still(part):   # also when an earlier [[setup]] changed the file elsewhere
            return copied or part != "" and part in theirs
        if not _has(LIST["skip"], rel):
            for f in LIST["files"]:
                if _has(f["name"], rel) and (held := re.search(f["holds"], text, re.A)):
                    lineage = re.search(r'"lineage":[ \t\n\r]*"[^"]+"', text)   # each new Terraform state has its own
                    leads = leads or still(held[0].strip() if f["what"] == "Terraform backend" else lineage[0] if lineage else "")
            leads = leads or _has(LIST["dotenv"], rel) and any(
                name not in own_env and _leads_elsewhere(name, value) and still(value) for name, value in re.findall(LIST["assignment"], text, re.A))
        if waysback._database_head(path):   # the attempt's own store has its files in another place
            place, theirs = (look.artifacts(waysback._database_head(at) + os.fsencode(small_text(f"{at}-wal"))) for at in (path, yours))
            leads = place != "" and place == theirs
        remove = _removed(_beside_cd(cmd["run"]), rel)
        if leads and (remove or not _has_override(os.path.dirname(path), os.path.dirname(yours))):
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


def _has_override(folder, theirs):
    """A file in folder, and not as it is in the person's folder theirs, gives Terraform another backend."""
    return any(_has(r"^(?:\w*_)?override\.(?:tf|tofu)(?:\.json)?\Z", name) and _has(r"(?m)^[^#/\n]*\bbackend\b", text := small_text(os.path.join(folder, name)))
               and text != small_text(os.path.join(theirs, name)) for name in os.listdir(folder))


def only_files(run):
    """Whether a command does nothing but read and write files, so that it can run in a cleanup too. What it does not know in
    full is a no."""
    return bool(_ONLY_FILES.match(run))


def step_for(undone, token):
    """What the person can type in the workspace in place of the [[setup]] of the first of them, "" when that does more."""
    if not undone[0][2]:
        run = undone[0][1]["run"]
        return run.replace("${AJX_RUN_TOKEN}", token).replace("$AJX_RUN_TOKEN", token) if only_files(run) else ""
    return " ".join(["rm -f", *(shlex.quote(f"./{rel}") for rel, _, remove in undone if remove)])
