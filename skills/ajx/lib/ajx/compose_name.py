"""docker compose works on the project of one name. In a workspace that is the name of its folder, which nobody else has,
unless something fixes another: the person's shell, a .env, a "name:" in the compose file, the subfolder that this lies in.
Then a cleanup `docker compose down -v` takes the person's own containers and volumes. So each attempt gets the name that it has
when nothing is fixed. (Go: internal/spec/compose_name.go.)"""
import contextlib
import os
import re

from . import ownvars, root_inside, waysback
from . import spec as specmod

NAME = "COMPOSE_PROJECT_NAME"   # the variable that wins over all of these


def own(spec, cell, env, workspace):
    """Sets it in env, the variables of an attempt with this first workspace. One of the trial's own stays."""
    if NAME not in env and workspace and root_inside.starts_here(spec, specmod.environment_for(spec, cell)):
        env[NAME] = os.path.basename(str(workspace)).lower()


def warnings(spec, cell):
    """What the person's shell and several compose folders do to the trial."""
    env, out = specmod.worker_env(spec, cell, specmod.auth_for(spec, cell)), []
    shell = {name: value for name, value in os.environ.items()
             if name.startswith("COMPOSE_") and name not in env and not specmod.environment_for(spec, cell)}
    if shell.get(NAME):
        out.append(f"{NAME} of your shell is not used: each attempt has a docker compose project of its own. To use it, set it in [env]")
    files, there = shell.get("COMPOSE_FILE", ""), "/ajx-workspace"   # a path into the starting files becomes one into the workspace (own_vars)
    if files and spec["task"].get("fixture_dir"):
        files = ownvars.PathMap(spec["task"]["fixture_dir"], there, specmod.fixture_leaves_out(spec)).value(files)
    if any(os.path.isabs(path) and not specmod._inside(path, there) for path in files.split(shell.get("COMPOSE_PATH_SEPARATOR") or ":")):
        out.append("COMPOSE_FILE of your shell leads out of the starting files: docker compose takes that file and the folders that it names, "
                   "not the workspace's. Type `unset COMPOSE_FILE` first, or set it in [env]")
    fixture = spec["task"].get("fixture_dir")
    out += _name_lost(spec, cell, str(fixture or ""))
    if NAME in env or not fixture:
        return out
    folders = ["the top folder"] if root_inside.compose_in(str(fixture)) else []
    with contextlib.suppress(OSError):   # shortcut: one folder down; what lies deeper is in the docs
        folders += [entry.name for entry in sorted(os.scandir(fixture), key=lambda entry: os.fsencode(entry.name))
                    if entry.is_dir(follow_symlinks=False) and root_inside.compose_in(entry.path)]
    if len(folders) > 1:
        out.append(f"the starting files have docker compose files in several folders ({', '.join(folders)}). In an attempt they share one project "
                   f'name, and services of the same name replace each other. If that is wrong, set {NAME} = "" in [env]: compose then takes the '
                   "name from each folder or file again, and a project of yours with the same name is in reach")
    return out


_SUDO = re.compile(r"\bsudo\b(?:[^\n;|&]*\bcompose\b|(?:\s+(?:-[ugh]\s+\S+|-\S+|\w+=\S*))*\s+(?:make|(?:ba|da|z)?sh|\.\.?/\S+)(?:\s|$))", re.A | re.M)   # or a script, make or a shell behind it
_KEEPS = re.compile(r"\s-[a-zA-Z]*E\b|\s--preserve-env(?:\s|\Z|=\S*COMPOSE_PROJECT_NAME)|\bCOMPOSE_PROJECT_NAME=", re.A)


def _name_lost(spec, cell, fixture):
    """Commands that use docker compose without the name that ajx sets."""
    lost, out = ": docker compose then works on a project that can be yours, and `down -v` removes that. ", []
    text = waysback.LINE_COMMENT.sub(r"\1", waysback.command_texts(spec, cell).replace("\\\n", " "))
    says, runner = re.search(r"\bcompose\b", text, re.A), cell.get("runner") or spec.get("runner")
    prefix = " ".join(map(str, runner.get("prefix") or ())) if isinstance(runner, dict) and (says or fixture and root_inside.compose_in(fixture)) else ""
    if any(not _KEEPS.search(m[0]) for m in _SUDO.finditer(f"{text if says else ''}\n{prefix} compose")):
        out.append(f"sudo drops {NAME}, which ajx sets{lost}Write sudo --preserve-env={NAME}, or sudo -E")
    if says and re.search(r"\.env(?:[^.\w-]|\Z)", text, re.A) and re.search(
            r"^\s*(?:export\s+)?COMPOSE_PROJECT_NAME\s*=\s*[^\s#]", waysback.small_text(os.path.join(fixture, ".env")), re.M | re.A):
        out.append(f"a command of the trial, or a file that it runs, reads a .env that sets {NAME}{lost}Take the name out of that file")
    return out
