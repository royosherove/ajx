"""docker compose works on the project of one name. In a workspace that is the name of its folder, which nobody else has,
unless something fixes another: the person's shell, a .env, a "name:" in the compose file, the subfolder that this lies in.
Then a cleanup `docker compose down -v` takes the person's own containers and volumes. So each attempt gets the name that it has
when nothing is fixed. (Go: internal/spec/compose_name.go.)"""
import contextlib
import os
import re

from . import asks, local_things, ownvars, root_inside, waysback
from . import spec as specmod
from .owncopy import small_text

NAME = "COMPOSE_PROJECT_NAME"   # the variable that wins over all of these


def own(spec, cell, env, workspace):
    """Sets it in env, the variables of an attempt with this first workspace. One of the trial's own stays."""
    if NAME not in env and workspace and root_inside.starts_here(spec, specmod.environment_for(spec, cell)):
        env[NAME] = os.path.basename(str(workspace)).lower()


def warnings(spec, cell, fixed):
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
        out.append(asks.first("COMPOSE_FILE of your shell leads out of the starting files: docker compose takes that file and the folders that it names, "
                   "not the workspace's. Type `unset COMPOSE_FILE` first, or set it in [env]"))
    fixture = spec["task"].get("fixture_dir")
    if env.get(NAME) != "" and (fixes := fixed()[0]):   # "": the person chose what is fixed
        gets, needs = ("the one in [env]", "") if NAME in env else (
            "another name", f'A command that needs your running stack does not find it: set {NAME} = "<its name>" in [env], and the whole trial works on that stack, its cleanup too. ')
        out.append(f"the name of a docker compose project is fixed in {', '.join(fixes[:3])}. Every command gets {gets}. A command that drops that (sudo without "
                   "-E, a script or Makefile that sets its own, -p) reaches your own stack of the fixed name, and `down -v` deletes its data: write sudo -E, "
                   f"and set no name in the script. {needs}Else all is well")
        if fixed()[3]:
            asks.first(out[-1])
    if volumes := fixed()[1]:
        out.append(asks.first(f"a docker volume has a name of its own in {', '.join(volumes[2:5])}, so an attempt that starts it works on your own data. Give each "
                   f'attempt another one, and keep yours: write name: "${{AJX_RUN_TOKEN:+${{COMPOSE_PROJECT_NAME}}_}}{volumes[0]}"{volumes[1]}. '
                   "The same for each such volume; one without a name: has its key as name. If a variable in the name gets another value than yours in [env], all is well"))
    if things := local_things.warning(spec, env, fixed()[2]):
        out[-1:] = [f"{out[-1]}. Also, {things}"] if fixed()[1] else [*out[-1:], things]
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


# A script, a Makefile or a command of the trial can use the fixed name in place of the one that ajx gives. So can
# `docker compose -p` in any file, and a .env that a script reads. Else it does nothing in a compose file or .env, so nobody is asked.
_GIVES = r"""(?i:compose|\bdc\b)[ \t\r\n\\"',)}]+(?:[-$][^ \t\r\n\\"',)}]+[ \t\r\n\\"',)}]+(?:[^-$ \t\r\n\\"',)}][^ \t\r\n\\"',)}]*[ \t\r\n\\"',)}]+)?)*(?:-p|--project-name)"""   # docker compose -p
_GIVES_TO = re.compile(_GIVES, re.A)
_KEEPS = re.compile(r"\$\{COMPOSE_PROJECT_NAME(?::?[-=][^{}]*)?\}|\$COMPOSE_PROJECT_NAME\b", re.A)   # ajx's own, for that is set
_OF_CI = re.compile(r"^\.(?:github|gitlab|circleci|buildkite|travis)|(?:^|/)(?:azure-pipelines|bitbucket-pipelines|cloudbuild)[^/]*\Z")
# A script or a makefile takes the variables of a .env, which then win over those of ajx. What follows can name it.
_READS_ENV = re.compile(r"""(?:^|[;&|({"'`:]|\b(?:then|do|else)\b)[ \t@-]*(?:\.|source)[ \t]+((?:[$<]\([^\n]*\)|[^\n;&|])*)|^[ \t]*-?s?include[ \t]+([^\n]*)|\b(?:export|eval|env)[ \t]+["']?(?:\$?\$\(|`)([^\n]*)""", re.A | re.M)
# ajx's name does not reach docker compose, so any fixed one counts. Not when sudo is told to keep it.
_DROPS = re.compile(r"\bsudo[ \t]+[^\n;&|]*\bcompose\b|\benv[ \t]+-i[ \t][^\n;&|]*\bcompose\b|\b(?:unset|env[ \t]+-u)[ \t]+COMPOSE_PROJECT_NAME\b", re.A)
_KEEPS_IT = re.compile(r"[ \t](?:-\w*E\w*|--preserve-env)\b|COMPOSE_PROJECT_NAME=", re.A)
_ENV_FILE = re.compile(r"""([^\s"'`;|&()<>=]{0,200}\.env(?:\.[\w-]+)*)(?:[^\w./-]|\Z)""", re.A)
_ENV_IN_VAR = re.compile(r"^[ \t]*(?:(?:export|local|readonly)[ \t]+)?\w+[ \t]*[:?]?=[ \t]*([^\n]*)", re.A | re.M)
_FROM_HERE = re.compile(r"^(?:.*/)?(?:\.{0,2}|[^/]*[$})][^/]*)/")
_USES_FIXED = re.compile(r"(?:^|/)(?:[^./]+|[^/]+\.(?:\w*sh|mk|mak|just|jsonc?|toml)|\.justfile|\.?taskfile[^/]*)\Z", re.A | re.I)
_SETTING_FILE = re.compile(r"^\.?[^.]+\Z|\.env|makefile|\.(?:ya?ml(?:\..*)?|(?:ba|z|k|fi)?sh|mk|mak|just|jsonc?|toml|ini|cfg|properties)\Z", re.A | re.I)
_HASH_LINE = re.compile(r"^[ \t]*#.*$", re.M)
_FIXES = re.compile(r"""(?:^|[^\w$])COMPOSE_PROJECT_NAME["']?[ \t]*(?:[:?+]{0,2}=|:)[ \t]*["']?[^ \t\r\n"'#)-]|\{COMPOSE_PROJECT_NAME:?[-=][^}]|\bset(?:[ \t]+-[^ \t\r\n]+)+[ \t]+COMPOSE_PROJECT_NAME[ \t]+[^ \t\r\n]|""" + _GIVES, re.A | re.M)
_TOP_NAME, _TOP_INCLUDE = (re.compile(rf"""^["']?{key}["']?[ \t]*:""", re.M) for key in ("name", "include"))
_TOP_SERVICES = re.compile(r"""^["']?services["']?[ \t]*:[ \t\r]*(?:#.*)?(?:\{|(?:\n[ \t\r]*)*\n[ \t]+[^- \t\r\n])""", re.M)   # a list of services is of another tool
_TOP_VOLUMES = re.compile(r"""^["']?volumes["']?[ \t]*:[ \t\r]*(?:#[^\n]*)?(?:\{|(?:\n[ \t\r]*)*\n[ \t]+[^- \t\r\n])[^\n]*(?:\n(?:[ \t\r][^\n]*)?)*""", re.M)
_OWN_VOLUME = re.compile(r"""(?:^|[\s{,"'])(?:external["']?[ \t]*:(?:[ \t]*["']?(?:[Tt]rue\b|TRUE\b|yes\b|on\b|\$\{OWN_VOLUME)|[ \t\r]*(?:\n|\{[ \t]*name["']?[ \t]*:[^\n}]*))|name["']?[ \t]*:(?:\$\{[^{}\n]*\}|[^\n#},])*)""", re.A)
_END_COMMENT = re.compile(r"[ \t]#[^\n]*")
_IS_EXTERNAL = re.compile(r"""\bexternal["']?[ \t]*:""", re.A)
_HAS_LABELS = re.compile(r"""(?:labels|driver_opts)["']?[ \t]*:""")
_PLAIN_NAME = re.compile(r"""name["']?[ \t]*:[ \t]*["']?([\w.-]+)["']?[ \t\r]*$""", re.A | re.M)
_OF_SERVICE = re.compile(r"""["']?\b(?:image|build|extends)["']?[ \t]*:""", re.A)


def _can_use(name, text):
    """Something in the text gives the name itself. Not `-p "$COMPOSE_PROJECT_NAME"`, nor the port of `compose --x run -p`."""
    text = _KEEPS.sub("\0", text)
    text = _GIVES_TO.sub(lambda m: "\0" * len(m[0]) if "run" in m[0].split() or text[m.end():].lstrip(" \t=\"'").startswith("\0") else m[0], text)
    return bool(_USES_FIXED.search(name) and _FIXES.search(text) or _GIVES_TO.search(text) and not _OF_CI.search(name))


def _drops(text):
    """See _DROPS."""
    return any(not _KEEPS_IT.search(said) for said in _DROPS.findall(waysback.LINE_COMMENT.sub(r"\1", text)))


def _envs_read(text):
    """The .env files that a script reads, as seen from a folder that it can be in."""
    text = waysback.LINE_COMMENT.sub(r"\1", text)
    said = ["".join(found) for found in _READS_ENV.findall(text)]
    if any("$" in one for one in said):   # ENV_FILE=.env; source "$ENV_FILE"
        said += _ENV_IN_VAR.findall(text)
    return [_FROM_HERE.sub("", file) for one in said for file in _ENV_FILE.findall(one)]


def fixed_names(spec):
    """The places that give a compose project a name of their own: files of settings and scripts, a compose file in a subfolder
    (compose takes the folder's name), and the commands of the trial. Not how a command drops ajx's name: that has no end of
    spellings. And the name of a volume that is the same for every project, more for an external one, then the compose files with such a one. And path and text of the files for local_things, and whether something can use the name (_USES_FIXED). shortcut: three folders down, no source code."""
    fixture = spec["task"].get("fixture_dir")
    found, volumes, texts, leave_out = [], [], [], specmod.fixture_leaves_out(spec) if fixture else None
    uses, names_it, read = [], [], []   # uses: true when one of them can use the name

    def look(folder, rel, depth):
        try:
            entries = sorted(os.scandir(folder), key=lambda entry: os.fsencode(entry.name))
        except OSError:
            return
        for entry in entries:
            with contextlib.suppress(OSError):
                if entry.is_dir():   # also through a link, as the copy
                    if depth < 3 and entry.name not in (".git", "node_modules") and not leave_out(folder, [entry.name]):
                        look(entry.path, f"{rel}{entry.name}/", depth + 1)
                elif _SETTING_FILE.search(entry.name) and entry.stat().st_size <= 1 << 18:
                    text = _HASH_LINE.sub("", small_text(entry.path))
                    if not _OF_CI.search(rel + entry.name):
                        read.extend(_envs_read(text))
                        uses.append(_drops(text))
                    if local_things.can_hold(rel + entry.name):
                        texts.append((rel + entry.name, text))
                    services = _TOP_SERVICES.search(text) and _OF_SERVICE.search(text)
                    if _FIXES.search(text) or rel and (services or entry.path in root_inside.compose_in(folder)) \
                            or _TOP_NAME.search(text) and (services or _TOP_INCLUDE.search(text)):
                        found.append(rel + entry.name)
                        uses.append(_can_use(rel + entry.name, text))
                        names_it.append(f"/{rel}{entry.name}")
                    block = ("compose" in entry.name or _TOP_SERVICES.search(text)) and _TOP_VOLUMES.search(text)
                    block = _END_COMMENT.sub("", block[0]) if block else ""   # the half of the cure without a name is none
                    if own := [own for own in _OWN_VOLUME.findall(block) if NAME not in own and not ("OWN_VOLUME" in own and NAME in block)]:
                        if not volumes:
                            name = _PLAIN_NAME.search("\n".join(own)) if not _HAS_LABELS.search(block) else None   # a name there is another one
                            volumes.append(name[1] if name else "<its name, or its key if it has none>")
                            volumes.append("")
                        if _IS_EXTERNAL.search("".join(own)):   # it stays that for the person: their `down -v` spares it
                            volumes[1] = '. In place of its external: write external: "${OWN_VOLUME:-true}", and set OWN_VOLUME = "false" under [env] of trial.toml, not in .env'
                        volumes.append(rel + entry.name)
    if fixture:
        look(os.path.realpath(fixture), "", 0)
    runs = [_HASH_LINE.sub("", cmd.get("run") or "") for key in ("setup", "preflight", "verify", "teardown") for cmd in spec[key]]
    read += [file for run in runs for file in _envs_read(run)]
    uses += map(_drops, runs)
    if any(map(_FIXES.search, runs)):
        found.append("a command of the trial")
        uses += [_can_use("a command of the trial", run) for run in runs]
    found.sort(key=lambda path: path.endswith((".yml", ".yaml")))   # a script that can use the name comes first: three are told
    return found, volumes, texts, any(uses) or any(file.endswith(f"/{at}") for at in read for file in names_it)
