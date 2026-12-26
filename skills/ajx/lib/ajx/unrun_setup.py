"""A [[setup]] can take out of the workspace what leads to the person's own servers or data. An attempt that ended before that
setup is cleaned up all the same, git can bring such a file back later, and a setup can have changed another one: its
[[teardown]] would then work on the person's. (Go: internal/spec/unrun_setup.go.)"""
import os
import re
import shlex

from . import local_things, spec as specmod, waysback
from .owncopy import ask_git, servers_in, small_text, working_in
from .real_things import LIST, _has, _removed, _settled


def still_leads(spec, cell, workspace, since, done):
    """The files in the workspace that still lead to the person's own things, though a [[setup]] of the trial changes that: each
    with that command, and whether it removes the file. since: when the attempt began, 0 when that is not known. done: the
    commands of [[setup]] that ended well."""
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
            if own and own == local_things.supabase_id(small_text(yours)) and not own.startswith("env("):
                out.extend([(rel, cmd, False) for cmd in setup if local_things.settled(cmd["run"], rel, own)][:1])
            return
        cmd = next((cmd for cmd in setup if look.removed(rel, _beside_cd(cmd["run"]))), None)
        if not cmd:
            return
        remove = _removed(_beside_cd(cmd["run"]), rel) or not _settled(_beside_cd(cmd["run"]), rel)   # else it writes an override
        text, theirs = small_text(path), small_text(yours)
        if text != theirs and ask_git(look.fixture, None, "", "cat-file", "blob", f"HEAD:./{rel}")[0] == text:   # git brought it back
            theirs = text
        leads = servers_in(path, rel, working) > 0
        if not leads and remove and cmd["run"] in done and (_beside_cd(cmd["run"]) == cmd["run"] or os.path.getmtime(path) >= since) and (text == "" or text != theirs):
            return   # it was gone: what is there now is the attempt's own
        # The copy keeps the time of a file, and the person can have changed theirs since.
        copied = text != "" and (text == theirs or os.path.getmtime(path) < since <= (os.path.getmtime(yours) if os.path.exists(yours) else since))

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
        if leads and (remove or not _has_override(os.path.dirname(path), os.path.dirname(yours))):
            out.append((rel, cmd, remove))
    text = "\n".join(cmd["run"] for cmd in setup)

    def named(rel):   # else the whole workspace is read, and links in a ring make very many ways
        return rel in text or look.removed(rel, text)
    look.seen, look.inner = seen, named
    look.walk()
    return out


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


def _has_override(folder, theirs):
    """A file in folder gives Terraform another backend, not the one that it gives in the person's folder theirs."""
    return any(_has(r"^(?:\w*_)?override\.(?:tf|tofu)(?:\.json)?\Z", name) and (says := re.search(r"(?m)^[^#/\n]*\bbackend\b[^{\n]*\{?", small_text(os.path.join(folder, name)), re.A))
               and not _holds_part(small_text(os.path.join(theirs, name)), says[0]) for name in os.listdir(folder))


def _holds_part(text, part):
    """part stands in text, whatever the white space."""
    return part != "" and "".join(part.split()) in "".join(text.split())


def step_for(undone, workspace, token):
    """What the person can do in the workspace in place of the [[setup]] of the first of them."""
    if not undone[0][2]:
        run = undone[0][1]["run"].replace("${AJX_RUN_TOKEN}", token).replace("$AJX_RUN_TOKEN", token)
        return f"In {workspace} do only that part of `{run}` which changes it"
    return f"Type `(cd {shlex.quote(workspace)} && {' '.join(['rm -f', *(shlex.quote(f'./{rel}') for rel, _, remove in undone if remove)])})`"
