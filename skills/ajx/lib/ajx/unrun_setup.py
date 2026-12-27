"""A [[setup]] can take out of the workspace what leads to the person's own servers or data. An attempt that ended before that
setup is cleaned up all the same, git can bring such a file back later, and a setup can have changed another one: its
[[teardown]] would then work on the person's. (Go: internal/spec/unrun_setup.go.)"""
import os
import re
import shlex

from . import local_things, spec as specmod, waysback
from .owncopy import ask_git, servers_in, small_text, working_in
from .real_things import LIST, _has, _removed, _settled


def still_leads(spec, cell, workspace, since, ended, done):
    """The files in the workspace that still lead to the person's own things, though a [[setup]] of the trial changes that: each
    with that command, and whether it removes the file. since: when the attempt began, 0 when that is not known. done: the
    commands of [[setup]] that ended well. ended: when all had, 0 when not; then a live server counts, and what git brought back."""
    fixture, out = spec["task"].get("fixture_dir"), []
    setup = [cmd for cmd in spec["setup"] if _has(r"\brm\b|-delete|backend|project_id", cmd["run"])]
    if not fixture or not setup:
        return out
    look = waysback._WaysBack(fixture, os.path.realpath(workspace), True, lambda folder, names: [name for name in names if not named(os.path.relpath(f"{folder}/{name}", look.root))], "")
    own_env, its = specmod.worker_env(spec, cell, specmod.auth_for(spec, cell)), working_in(look.root)
    working = {pid: one for pid, one in working_in(look.fixture).items() if pid not in its}

    def seen(path, rel):
        yours = os.path.join(look.fixture, rel)
        if local_things._STACK.search(rel):
            own = local_things.supabase_id(small_text(path))
            if own and own == local_things.supabase_id(small_text(yours)) and not own.startswith("env(") and not _stops_own_stack(spec) and (not ended or _came_back(look, path, ended)):
                out.extend([(rel, cmd, False) for cmd in setup if local_things.settled(cmd["run"], rel, own)][:1])
            return
        cmd = next((cmd for cmd in setup if look.removed(rel, _beside_cd(cmd["run"]))), None)
        if not cmd:
            return
        remove = _removed(_beside_cd(cmd["run"]), rel) or not _settled(_beside_cd(cmd["run"]), rel)   # else it writes an override
        text, theirs = small_text(path), small_text(yours)
        if not ended and remove and _beside_cd(cmd["run"]) == cmd["run"] and cmd["run"] in done and (text == "" or text != theirs):
            return   # it was gone: what is there now is the attempt's own, or git brought it back
        leads = server = servers_in(path, rel, working) > 0
        # The copy keeps the time of a file, and the person can have changed theirs since.
        copied = ended or text != "" and (text == theirs or os.path.getmtime(path) < since <= (os.path.getmtime(yours) if os.path.exists(yours) else since))

        def still(part):   # also when an earlier [[setup]] changed the file elsewhere
            return copied or _holds_part(theirs, part)
        if not _has(LIST["skip"], rel):
            for f in LIST["files"]:
                if _has(f["name"], rel) and (held := re.search(f["holds"], text, re.A)):
                    part = held if f["what"] == "Terraform backend" else re.search(r'"lineage":[ \t\n\r]*"[^"]+"', text)   # each new Terraform state has its own
                    if rel.endswith(".terraform/terraform.tfstate"):   # what `terraform init` wrote, and the workspace
                        part = re.search(r'"config":[ \t\n\r]*\{(?:[^{}]|\{(?:[^{}]|\{[^{}]*\})*\})*\}', text)
                        if small_text(f"{os.path.dirname(path)}/environment") != small_text(f"{os.path.dirname(yours)}/environment"):
                            continue
                    leads = leads or still(part[0] if part else "")
            their = re.findall(LIST["assignment"], theirs, re.A)
            leads = leads or _has(LIST["dotenv"], rel) and any(
                name not in own_env and _leads_elsewhere(name, value) and (copied or (name, value) in their) for name, value in re.findall(LIST["assignment"], text, re.A))
        if waysback._database_head(path):   # the attempt's own store has its files in another place
            place, theirs = (look.artifacts(waysback._database_head(at) + os.fsencode(small_text(f"{at}-wal"))) for at in (path, yours))
            leads = place != "" and place == theirs
        if leads and (remove or not _has_override(os.path.dirname(path), os.path.dirname(yours), lambda file: ended and not _came_back(look, file, ended))) and (not ended or server or not remove or _came_back(look, path, ended)):
            out.append((rel, cmd, remove))
    text = "\n".join(cmd["run"] for cmd in setup)

    def named(rel):   # else the whole workspace is read, and links in a ring make very many ways
        return rel in text or look.removed(rel, text)
    look.seen, look.inner = seen, named
    look.walk()
    return out


def _came_back(look, path, ended):
    """The file was written after that time, and the person's git has these bytes for it, in the index, a commit, a branch or a
    stash. Or it tracks the file, and it is as in the person's folder (a filter can stand between)."""
    rel = os.path.relpath(os.path.realpath(path), look.root)

    def ask(given, *args):
        return ask_git(look.fixture, None, given, *args)[0].strip()
    try:
        if os.stat(path).st_mtime_ns <= ended:
            return False
        with open(path, "rb") as handle:
            data = handle.read()
    except OSError:
        return False
    tracked = ask(b"", "--literal-pathspecs", "ls-files", "-s", "--", rel)
    try:
        with open(os.path.join(look.fixture, rel), "rb") as handle:
            if tracked and handle.read() == data:
                return True
    except OSError:
        pass
    ids = [ask(text, "hash-object", "--stdin") for text in (data, data.replace(b"\r\n", b"\n"))]
    return any(one and (one in tracked or ask(b"", "--literal-pathspecs", "log", "--all", "--reflog", "--full-history", "-m", "-1", "--format=%H", "--no-show-signature", f"--find-object={one}", "--", rel) != "") for one in ids)


def _stops_own_stack(spec):
    """Each [[teardown]] only stops the Supabase stack with the attempt's own name."""
    return all(re.search(r"""\A[ \t\n\r]*supabase stop(?: --no-backup)? --project-id[ =]["']?[\w-]*\$(?:AJX_RUN_TOKEN(?:-[\w-]*)?|\{AJX_RUN_TOKEN\}[\w-]*)["']?(?: --no-backup)?(?: \|\| true)?[ \t\n\r]*\Z""", cmd["run"], re.A) for cmd in spec.get("teardown") or ())


def _beside_cd(run):
    """A command without its lines that can work in another folder."""
    return "\n".join(line for line in run.split("\n") if not waysback.OTHER_FOLDER.search(line))


def _leads_elsewhere(name, value):
    """The variable of a .env leads to another machine."""
    for v in LIST["variables"]:
        if value and _has(v["name"], name) and _has(v["leads"], value) and not _has(v["harmless"], value):
            host = re.search(v["remote"], value, re.A)
            if host and not _has(LIST["here"], host[1]):
                return True
    return False


def _has_override(folder, theirs, made):
    """A file in folder gives Terraform another backend, not the one that it gives in the person's folder theirs, or a setup made it so."""
    return any(_has(r"^(?:\w*_)?override\.(?:tf|tofu)(?:\.json)?\Z", name) and (says := re.search(r"(?m)^[^#/\n]*\bbackend\b[^{\n]*\{?", small_text(os.path.join(folder, name)), re.A))
               and (not _holds_part(small_text(os.path.join(theirs, name)), says[0]) or made(os.path.join(folder, name))) for name in os.listdir(folder))


def _holds_part(text, part):
    """part stands in text, whatever the white space."""
    return part != "" and "".join(part.split()) in "".join(text.split())


def step_for(undone, workspace, token):
    """What the person can do in the workspace in place of the [[setup]] of the first of them."""
    if not undone[0][2]:
        run = undone[0][1]["run"].replace("${AJX_RUN_TOKEN}", token).replace("$AJX_RUN_TOKEN", token)
        return f"In {workspace} do only that part of `{run}` which changes it"
    return f"Type `(cd {shlex.quote(workspace)} && {' '.join(['rm -f', *(shlex.quote(f'./{rel}') for rel, _, remove in undone if remove)])})`"
