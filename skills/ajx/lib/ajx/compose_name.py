"""docker compose works on the project of one name. In a workspace that is the name of its folder, which nobody else has,
unless something fixes another: the person's shell, a .env, a "name:" in the compose file, the subfolder that this lies in.
Then a cleanup `docker compose down -v` takes the person's own containers and volumes. So each attempt gets the name that it has
when nothing is fixed. (Go: internal/spec/compose_name.go.)"""
import contextlib
import os
import re

from . import ownvars, root_inside
from . import spec as specmod
from .owncopy import small_text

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
    if env.get(NAME) != "" and (fixes := _fixed_names(spec, fixture)):   # "": the person chose what is fixed
        out.append(f"the name of a docker compose project is fixed in {', '.join(fixes[:3])}. ajx gives every command another name, but a command that drops "
                   "that (sudo without -E, a script or Makefile that sets its own, -p) reaches your own stack of the fixed name, and `down -v` deletes its "
                   "data. Write sudo -E, and set no name in the script. If no command does that, all is well")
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


_SETTING_FILE = re.compile(r"^[^.]+\Z|\.env|\.(?:ya?ml|(?:ba|z|fi)?sh|mk|just|json|toml)\Z", re.A)
_HASH_LINE = re.compile(r"^[ \t]*#.*$", re.M)
_FIXES = re.compile(r"""^["']?name["']?[ \t]*:(?s:.*)^["']?(?:services|include)["']?[ \t]*:|^["']?(?:services|include)["']?[ \t]*:(?s:.*)^["']?name["']?[ \t]*:|(?:^|[^\w$#{])COMPOSE_PROJECT_NAME\b|\{COMPOSE_PROJECT_NAME:?[-=]|\bcompose(?:[\s\\]+--?[a-z-]+(?:[=\s]\s*[^\s-]\S*)?)*?[\s\\]+(?:-p|--project-name)[\s=]""", re.A | re.M)


def _fixed_names(spec, fixture):
    """The places that give a compose project a name of their own: files of settings and scripts, a compose file in a subfolder
    (compose takes the folder's name), and the commands of the trial. Not how a command drops ajx's name: that has no end of
    spellings. shortcut: three folders down, no source code."""
    found, leave_out = [], specmod.fixture_leaves_out(spec) if fixture else None

    def look(folder, rel, depth):
        try:
            entries = sorted(os.scandir(folder), key=lambda entry: os.fsencode(entry.name))
        except OSError:
            return
        for entry in entries:
            if entry.is_dir(follow_symlinks=False):
                if depth < 3 and entry.name not in (".git", "node_modules") and not leave_out(folder, [entry.name]):
                    look(entry.path, f"{rel}{entry.name}/", depth + 1)
            elif _SETTING_FILE.search(entry.name):
                with contextlib.suppress(OSError):
                    if entry.stat().st_size <= 1 << 16 and (_FIXES.search(_HASH_LINE.sub("", small_text(entry.path)))
                                                            or rel and entry.path in root_inside.compose_in(folder)):
                        found.append(rel + entry.name)
    if fixture:
        look(os.path.realpath(fixture), "", 0)
    if any(_FIXES.search(_HASH_LINE.sub("", cmd.get("run") or "")) for key in ("setup", "preflight", "verify", "teardown") for cmd in spec[key]):
        found.append("a command of the trial")
    return found
