"""docker compose works on the project of one name. In a workspace that is the name of its folder, which nobody else has,
unless something fixes another: the person's shell, a .env, a "name:" in the compose file, the subfolder that this lies in.
Then a cleanup `docker compose down -v` takes the person's own containers and volumes. So each attempt gets the name that it has
when nothing is fixed. (Go: internal/spec/compose_name.go.)"""
import contextlib
import functools
import os
import re
import shutil
import subprocess
import time
from datetime import datetime
from pathlib import Path

from . import asks, inputfiles, local_things, ownvars, root_inside, util, waysback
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
        users = fixed()[3]
        look = (f"Look at {', '.join(users[:3])}: docker is used there, or the name is set, and ajx cannot tell whether your stack is reached. "
                "A script that reads a .env with the name reaches it too. ") if users else ""
        out.append(f"the name of a docker compose project is fixed in {', '.join(fixes[:3])}. Every command gets {gets}. A command that drops that (sudo without "
                   "-E, a script or Makefile that sets its own, -p) reaches your own stack of the fixed name, and `down -v` deletes its data: write sudo -E, "
                   f"and set no name in the script. {look}{needs}Else all is well")
        if users:
            asks.first(out[-1])
    if fixed()[4].startswith(_SILENT):
        out.append(asks.first("docker did not answer in two seconds, so ajx cannot tell whether your own stack of a compose project that your code names is there: "
                   f"look at {fixed()[4][len(_SILENT):]}. If it is, an attempt that runs such a command works on it, and `down -v` deletes its data. Check again when docker "
                   "answers, or take the name out of the code: each attempt has one of its own"))
    elif fixed()[4]:
        out.append(asks.first(f"docker has containers or volumes now of a compose project that your code names: {fixed()[4]}. If an attempt runs such a command, it "
                   "works on them, not on its own, and `down -v` deletes their data. ajx cannot tell whether one does. Take the name out of the code: each attempt has one of "
                   "its own. If nothing of yours is in that project, all is well"))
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


# A script, a Makefile or a command of the trial has the name, and can use it in place of the one that ajx gives. In a compose file
# or .env alone it does nothing in an attempt. But where the person fixed a name there, whatever works with docker can drop ajx's: it
# reads the .env, or sudo clears the variables. How has no end of spellings, so ajx does not guess: it asks, except when only compose
# files and plain commands of the trial are there.
_USES_FIXED = re.compile(r"(?:^|/)(?:[^./]+|[^/]+\.(?:\w*sh|mk|mak|just|jsonc?|toml)|\.justfile|\.?taskfile[^/]*)\Z", re.A | re.I)
_WORKS_WITH_DOCKER = re.compile(r"docker|podman|nerdctl|\bcompose\b|\bsail\b|\bdc\b", re.A | re.I)
_RUNS_NOTHING = re.compile(r"(?:^|/)(?:\.[^./]+|\.env[^/]*|[^/]*(?:docker|container)file[^/]*|(?:readme|licen[cs]e|changelog|authors|contributing|notice|codeowners)[^/]*|[^/]*compose[^/]*\.ya?ml[^/]*|[^/]*[.-]lock[^/]*)\Z", re.A | re.I)
_OF_CI = re.compile(r"(?:^|/)(?:\.(?:github|gitlab|circleci|buildkite|travis|drone|woodpecker|azure|semaphore|cirrus)|azure-pipelines|bitbucket-pipelines|cloudbuild|jenkinsfile|buildspec|appveyor|codefresh)", re.A | re.I)
_SUDO_COMPOSE = re.compile(r"\bsudo(?:[ \t]|\\\r?\n)+(?:(?:-u(?:[ \t]|\\\r?\n)+\S+|--user[= \t]\S+|-[nHSkb]+|\w+=\S*|env)(?:[ \t]|\\\r?\n)+)*(?:[\w./-]*/)?(?:docker|podman)(?:-compose\b|(?:[ \t]|\\\r?\n)+compose\b)", re.A)   # then also the name that compose takes from a subfolder is the person's
_IN_SOURCE = re.compile("docker|podman", re.I)
# The name that code gives to docker compose. What follows it tells that it is only a part of one.
_LITERAL = re.compile(r"""(?:(?:compose|\bdc\b)((?:[^\n;|&]|[,()\[\]`^\\][ \t\r]*\n|\r?\n[ \t]*-){0,200}?)(?:[\s"'`,\[(]|["'][ \t\r]*\n[ \t]*["'])(?:-p|--project-name)(?:[\s=,"'`\\]|\)\s*\.\w+\(|\n[ \t]*-[ \t])+|((?:get|getenv|fetch|default)\(\s*\\?["'])?COMPOSE_PROJECT_NAME[\\"'\])]*\s*(?:[?+:|]*=>?|:|,|->|to\b)[\s"'`\\]*)([a-z0-9][\w-]*)([$\{%.(\[#]|["'`]?[ \t]*\+)?""", re.A | re.I)
_VERB = re.compile(r"""[\s"'`,(](?:exec|run|up|down|build|pull|push|logs|ps|start|stop|restart|rm|kill|create|config|cp|images|ls)[\s"'`,)]""", re.A | re.I)   # a -p after it is not the name
_IN_ATTEMPT = re.compile(r"/[0-9a-f]{10}(?:/|\Z)")   # a workspace, of this trial or of another
_PROJECT = "com.docker.compose.project"
_NO_CODE = re.compile(r"\.(?:mdx?|rst|adoc|txt|html?|s?css|less|svg|csv|tsv|log|map|ipynb|png|jpe?g|gif|ico|webp|woff2?|pdf|zip|gz|jar|so|pyc|class|sql)\Z", re.A | re.I)   # read by people, or data
_OWN_AGAIN = re.compile(r"""(?:COMPOSE_PROJECT_NAME["']?[ \t]*[:=]|-p\b|--project-name\b)[ \t=]*["']?\$(?:COMPOSE_PROJECT_NAME\b|\{COMPOSE_PROJECT_NAME\})""", re.A)   # passes ajx's name on
_NAMES_ENV = re.compile(r"\.env\b|dotenv", re.A)
_COMMAND_END = re.compile(r"&&|\|\||[;|\n]|&(?:[ \t]|$)")
_PLAIN_COMMAND = re.compile(r"^[ \t]*(?:(?:until|while|do|done|then|if|fi|!|\()[ \t]*)*(?:(?:docker|podman|docker-compose|cd|curl|wget|sleep|echo|true|test|cat|grep|head|tail|wc|ls|mkdir|rm|cp|jq|psql|nc|exit)\b(?:[^$`]|\$[^(])*|\[(?:[^$`]|\$[^(])*|\)?[ \t]*)\Z", re.A)
_SETTING_FILE = re.compile(r"^\.?[^.]+\Z|\.env|makefile|\.(?:ya?ml(?:\..*)?|(?:ba|z|k|fi)?sh|mk|mak|just|jsonc?|toml|ini|cfg|properties)\Z", re.A | re.I)
_HASH_LINE = re.compile(r"^[ \t]*#.*$", re.M)
_FIXES = re.compile(r"""(?:^|[^\w$])COMPOSE_PROJECT_NAME["']?[ \t]*(?:[:?+]{0,2}=|:)[ \t]*["']?[^ \t\r\n"'#)-]|\{COMPOSE_PROJECT_NAME:?[-=][^}]|\bset(?:[ \t]+-[^ \t\r\n]+)+[ \t]+COMPOSE_PROJECT_NAME[ \t]+[^ \t\r\n]|(?i:compose|\bdc\b)[ \t\r\n\\"',)}]+(?:[-$][^ \t\r\n\\"',)}]+[ \t\r\n\\"',)}]+(?:[^-$ \t\r\n\\"',)}][^ \t\r\n\\"',)}]*[ \t\r\n\\"',)}]+)?)*(?:-p|--project-name)""", re.A | re.M)
_TOP_NAME, _TOP_INCLUDE = (re.compile(rf"""^["']?{key}["']?[ \t]*:""", re.M) for key in ("name", "include"))
_NAME_IN_TEXT = re.compile(r"[A-Za-z0-9][\w.-]*", re.A)
_TOP_SERVICES = re.compile(r"""^["']?services["']?[ \t]*:[ \t\r]*(?:#.*)?(?:\{|(?:\n[ \t\r]*)*\n[ \t]+[^- \t\r\n])""", re.M)   # a list of services is of another tool
_TOP_VOLUMES = re.compile(r"""^["']?volumes["']?[ \t]*:[ \t\r]*(?:#[^\n]*)?(?:\{|(?:\n[ \t\r]*)*\n[ \t]+[^- \t\r\n])[^\n]*(?:\n(?:[ \t\r][^\n]*)?)*""", re.M)
_OWN_VOLUME = re.compile(r"""(?:^|[\s{,"'])(?:external["']?[ \t]*:(?:[ \t]*["']?(?:[Tt]rue\b|TRUE\b|yes\b|on\b|\$\{OWN_VOLUME)|[ \t\r]*(?:\n|\{[ \t]*name["']?[ \t]*:[^\n}]*))|name["']?[ \t]*:(?:\$\{[^{}\n]*\}|[^\n#},])*)""", re.A)
_END_COMMENT = re.compile(r"[ \t]#[^\n]*")
_IS_EXTERNAL = re.compile(r"""\bexternal["']?[ \t]*:""", re.A)
_HAS_LABELS = re.compile(r"""(?:labels|driver_opts)["']?[ \t]*:""")
_PLAIN_NAME = re.compile(r"""name["']?[ \t]*:[ \t]*["']?([\w.-]+)["']?[ \t\r]*$""", re.A | re.M)
_OF_SERVICE = re.compile(r"""["']?\b(?:image|build|extends)["']?[ \t]*:""", re.A)


def fixed_names(spec, read=lambda file, text: None):
    """The places that give a compose project a name of their own: files of settings and scripts, a compose file in a subfolder
    (compose takes the folder's name), and the commands of the trial. Not how a command drops ajx's name: that has no end of
    spellings. And the name of a volume that is the same for every project, more for an external one, then the compose files with such a one. And path and text of the files for local_things. And what can use the name in an attempt, none when nothing does.
    shortcut: three folders down; of the files of other kinds, and down to six, only the first that names docker. A config of Supabase
    at any depth, but not behind a link that lies deeper than three."""
    fixture = spec["task"].get("fixture_dir")
    found, volumes, texts, leave_out = [], [], [], specmod.fixture_leaves_out(spec) if fixture else None

    users, docker, sources, named, aside, texts_of = [], [], [], [], [], []   # docker: the files that work with it; texts_of: what can run a command
    code = []   # the names that code gives, each with its file. read gets each text that a script can lead to

    def uses(name, text):
        texts_of.append(text)
        if _WORKS_WITH_DOCKER.search(text):
            docker.append(name)

    def look(folder, rel, depth):
        try:
            entries = sorted(os.scandir(folder), key=lambda entry: os.fsencode(entry.name))
        except OSError:
            return
        for entry in entries:
            with contextlib.suppress(OSError):
                if entry.is_dir():   # also through a link, as the copy
                    if (depth < 3 or not entry.is_symlink()) and entry.name not in (".git", "node_modules") and not leave_out(folder, [entry.name]):
                        look(entry.path, f"{rel}{entry.name}/", depth + 1)
                elif (depth <= 3 or local_things._STACK.search(rel + entry.name)) and _SETTING_FILE.search(entry.name) and entry.stat().st_size <= 1 << 18:
                    text = _HASH_LINE.sub("", small_text(entry.path))
                    if local_things.can_hold(rel + entry.name):
                        texts.append((rel + entry.name, text))
                    read(rel + entry.name, text)
                    services = _TOP_SERVICES.search(text) and _OF_SERVICE.search(text)
                    if _FIXES.search(text) or rel and (services or entry.path in root_inside.compose_in(folder)) \
                            or _TOP_NAME.search(text) and (services or _TOP_INCLUDE.search(text)):
                        found.append(rel + entry.name)
                        if _USES_FIXED.search(rel + entry.name):
                            users.append(rel + entry.name)
                        if not _OF_CI.search(rel + entry.name) and (_FIXES.search(_OWN_AGAIN.sub("", text)) or _TOP_NAME.search(text)):
                            # compose reads the .env beside its file, or in the folder where it starts
                            (aside if rel and ".env" in entry.name and not root_inside.compose_in(folder) else named).append(entry.name)
                    if not services and (entry.name == ".justfile" or not _RUNS_NOTHING.search(rel + entry.name)) and not _OF_CI.search(rel + entry.name):
                        uses(rel + entry.name, text)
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
                elif depth <= 6 and entry.is_file() and (depth > 3 or not _SETTING_FILE.search(entry.name)) and entry.stat().st_size <= 1 << 18 and not any(
                        kind.search(rel + entry.name) for kind in (_NO_CODE, _RUNS_NOTHING, _OF_CI)):
                    sources.append(rel + entry.name)
    if fixture:
        look(os.path.realpath(fixture), "", 0)
    trial = os.path.dirname(str(spec["path"]))
    for run in (_HASH_LINE.sub("", cmd.get("run") or "") for key in ("setup", "preflight", "verify", "teardown") for cmd in spec[key]):
        if _FIXES.search(run):
            for names in (found, users, named):
                names.append("a command of the trial")
        if not all(map(_PLAIN_COMMAND.search, _COMMAND_END.split(run))):
            uses("a command of the trial", run)
        for file in waysback._files_run(str(fixture or trial), run.replace("$AJX_TRIAL_DIR", trial).replace("${AJX_TRIAL_DIR}", trial)):   # a script beside the trial file
            if not fixture or not specmod._inside(os.path.realpath(file), os.path.realpath(fixture)):
                name, text = os.path.basename(file), _HASH_LINE.sub("", small_text(file))
                read(name, text)
                if _FIXES.search(text):
                    for names in (found, users, named):
                        names.append(name)
                uses(name, text)
    for name in sources:   # text and code look the same there, so a name in them tells only what to ask docker for
        text = small_text(os.path.join(fixture, name))
        if (not docker if named else aside and not (docker and any(map(_NAMES_ENV.search, texts_of)))) and _IN_SOURCE.search(text):
            uses(name, text)
        code += _literal_names(text, name)
        read(name, _HASH_LINE.sub("", text))
    if named or aside and any(map(_NAMES_ENV.search, texts_of)) or any(not _OF_CI.search(name) for name in found) and any(map(_SUDO_COMPOSE.search, texts_of)):
        users += docker
    found, users = list(dict.fromkeys(found)), list(dict.fromkeys(users))
    found.sort(key=lambda path: path.endswith((".yml", ".yaml")))   # a script that can use the name comes first: three are told
    return found, volumes, texts, users, code


def speaks_of_docker(spec):
    """A command of the trial or its worker, or a file of the project that can lead a command, works with docker."""
    commands = "\n".join(str(spec.get(key)) for key in ("setup", "preflight", "verify", "teardown", "adapters"))
    if _WORKS_WITH_DOCKER.search(commands):
        return True
    key, texts = f"{spec['path']} {spec['task'].get('fixture_dir')} {commands}", []
    says, at = _READ.get(key, (False, None))
    if at is None or time.monotonic() - at >= 60:
        fixed_names(spec, lambda file, text: texts.append(f"{file}\n{text}"))
        says = any(map(_WORKS_WITH_DOCKER.search, texts))
        _READ[key] = says, time.monotonic()
    return says


_READ = {}   # the page asks every few seconds, and a project can have thousands of files


def counts_as_workers(spec):
    """Stands before the cleanup of an attempt whose ajx was killed; "" for a trial without docker."""
    return "What came into docker while its worker worked can count as the worker's: then the cleanup removes it. " if speaks_of_docker(spec) else ""


def _literal_names(text, file):
    """The names that the text of this file gives to docker compose, as it looks. Whose -p it is has no end of spellings, and one that is missed costs
    the person their stack. So one can be another program's password, and is only told when docker has a project of that name."""
    if "compose" not in text and "COMPOSE" not in text:
        return []
    return [(m[3].lower(), file) for m in _LITERAL.finditer(_HASH_LINE.sub("", text))   # the default of a variable that ajx sets is not used
            if not m[2] and not m[4] and "?=" not in m[0] and not _VERB.search(re.split("compose", m[1] or "", flags=re.I)[-1])]


def _read_by_cleanup(spec, cell, workspace):
    """What the [[teardown]] of an attempt in this workspace can read: the compose projects that a script or code names for sure, and each
    word, with its file. A plain command reads no file, and gets ajx's compose name."""
    sure, words = {}, {}

    def read(file, text):
        if "/" in file:   # compose takes the name of a subfolder
            text += "\n" + file
        for word in _NAME_IN_TEXT.findall(text):
            words.setdefault(word.rstrip(".-").lower(), file)
        if ".env" not in os.path.basename(file) and not _OF_CI.search(file):   # what those give does not win over ajx's name
            for name, _ in _literal_names(text, file):
                sure.setdefault(name, file)
    for name, value in specmod.worker_env(spec, cell, specmod.auth_for(spec, cell)).items() if cell else ():
        if name != "PATH" and not name.startswith("AJX_"):
            read("[env]", value)
    runs = [_HASH_LINE.sub("", cmd.get("run") or "") for cmd in spec.get("teardown") or ()]
    for run in runs:
        read("a teardown command", run)
    if not all(_PLAIN_COMMAND.search(part) for run in runs for part in _COMMAND_END.split(run)):
        for cmd in spec["setup"] + spec["preflight"]:   # docker ps --filter name=shop | xargs docker rm
            read("a setup command", _HASH_LINE.sub("", cmd.get("run") or ""))
        fixed_names({**spec, "task": {**spec["task"], "fixture_dir": str(workspace)}}, read)   # what the worker or an edit changed counts
    return sure, words


def cleanup_deletes(spec, workspace):
    """That a cleanup in this workspace can delete a compose project that code or a script names, and where; "" for none. Not the name:
    docker is not asked here, so it can be another program's password."""
    files = list(dict.fromkeys(_read_by_cleanup(spec, None, workspace)[0].values()))[:3]   # the first can be the one with the password
    return f"If docker still runs a compose project that is named in {', '.join(files)}, the cleanup deletes what is in it, also what you put there. " if files else ""


def not_the_attempts(spec, cell, workspace, since):
    """What the [[teardown]] of an attempt can delete and no attempt made for sure, as ask_docker_for. since: when the attempt began."""
    return ask_docker_for(spec, *_read_by_cleanup(spec, cell, workspace), 10, since)


_SILENT = "?"   # stands before the files that give the names when docker gave no answer about them in time


def in_reach(spec, code):
    """The names of code of which docker has now what no attempt made, for warnings. When it is silent only the files: a name can be a password."""
    found, silent = ask_docker_for(spec, dict(reversed(code)))
    told = [file for _, file in code] if silent else [f"{what.removeprefix('compose project ')} ({file})" for what, file, _ in found]
    return (_SILENT if silent else "") + ", ".join(list(dict.fromkeys(told))[:3])


def ask_docker_for(spec, sure, words=None, within=2, since=0):
    """What docker has now that no attempt made for sure: under the compose projects of sure, and what came after since (seconds) with a
    name in words. [(what, the file that names it, the command that removes it)], and whether docker is on and gave no whole answer. Docker is
    only asked, and only when there is a name."""
    from . import compose_left  # it imports this module
    docker = (sure or words) and shutil.which("docker")
    if not docker:
        return [], False
    end, ours, found, silent = time.monotonic() + within, set(), {}, False

    def ask(*args):
        nonlocal silent
        only = ("--filter", f"label={_PROJECT}") if words is None and args[1] != "inspect" else ()
        lines, whole = compose_left.ask(docker, None, *args, *only, most=max(0.01, end - time.monotonic()))
        if not whole:   # one that is off refuses at once, and deletes nothing either
            on = denied = False
            with contextlib.suppress(OSError, subprocess.SubprocessError):
                said = subprocess.run([docker, "version", "--format", "{{.Server.MinAPIVersion}}"], stdin=subprocess.DEVNULL, stdout=subprocess.PIPE,   # podman has none
                                      stderr=subprocess.STDOUT, timeout=max(0.01, end - time.monotonic()))
                on, denied = said.returncode == 0, b"permission denied" in said.stdout and "sudo" in (words or ())
            silent = silent or on or denied or time.monotonic() >= end
        return lines if whole else []

    def tell(name, kind, item, remove, made):   # of this project
        late = words if made is None or made + 1 > since else None   # docker tells whole seconds
        if file := sure.get(name) or (late or {}).get(name):
            found.setdefault(f"compose project {name}", (file, f"docker compose -p {name} down -v"))
        elif late and (file := late.get(item.lower())):
            found.setdefault(f"{kind} {item}", (file, f"{remove} {item}"))
    ran = _attempt_times(spec["trial"].get("output_dir"))
    trial, fixture = os.path.realpath(os.path.dirname(str(spec["path"]))), os.path.realpath(spec["task"].get("fixture_dir") or "")
    for line in ask("ps", "-a", "--format", compose_left.CONTAINERS[-1] + "\t{{.CreatedAt}}\t{{.Names}}"):
        labels, at, item, *_ = [*line.split("\t"), "", ""]
        name, _, folder = labels.partition(" ")
        made, where = _seconds(" ".join(at.split()[:3]), "%Y-%m-%d %H:%M:%S %z"), os.path.realpath(folder)
        # a compose file of the trial gives its own folder, not the workspace, and `docker run` none
        beside = not folder or not spec["task"].get("fixture_dir") or not specmod._inside(where, fixture) or specmod._inside(where, trial) and specmod._inside(trial, fixture) and trial != fixture
        if _IN_ATTEMPT.search(folder) or beside and made is not None and ran(made, False):
            ours.add(name)
        else:
            tell(name, "container", item, "docker rm -f", made)
    volumes = [volume for name, _, volume in (line.partition(" ") for line in ask("volume", "ls", "--format", f'{{{{.Label "{_PROJECT}"}}}} {{{{.Name}}}}'))
               if name in sure or words and (name in words or volume.lower() in words)]
    for line in ask("volume", "inspect", "--format", f'{{{{index .Labels "{_PROJECT}"}}}} {{{{.CreatedAt}}}} {{{{.Name}}}}', *volumes) if volumes else ():
        name, at, item, *_ = [*line.split(" "), "", ""]
        made = _seconds(at)
        if made is None or not ran(made, name != "" and name in ours):
            tell(name, "volume", item, "docker volume rm", made)
    if words is not None:   # a proxy before docker can keep the networks away, and then nobody removes one
        lines, whole = compose_left.ask(docker, None, "network", "ls", "--filter", "type=custom", "--format", f'{{{{.ID}}}}\t{{{{.Name}}}}\t{{{{.Label "{_PROJECT}"}}}}\t{{{{.CreatedAt}}}}', most=max(0.01, end - time.monotonic()))
        silent = silent or not whole and time.monotonic() >= end
        for _, item, name, at, *_ in ([*line.split("\t"), "", "", ""] for line in lines):
            made = _seconds(re.sub(r"\.\d+", "", " ".join(at.split()[:3])), "%Y-%m-%d %H:%M:%S %z")
            if made is None or not ran(made, name != "" and name in ours):
                tell(name, "network", item, "docker network rm", made)
    return [(what, *rest) for what, rest in found.items()][:3], silent and not found


def _seconds(text, form=None):
    try:
        return (datetime.strptime(text, form) if form else util.parse_ts(text)).timestamp()
    except (AttributeError, TypeError, ValueError, OverflowError):
        return None


def _attempt_times(out):
    """Tells whether a command or the worker of an attempt of the trial ran at a time, not only a report on it. A fresh start has an output
    folder beside the one before. Until when a killed one ran is not known, so that counts only with cut: a container of an attempt is there."""
    @functools.cache
    def windows():
        ran, cuts = [], []
        for folder in os.scandir(os.path.dirname(out)) if os.path.isdir(os.path.dirname(out)) else ():
            times = inputfiles._CommandTimes(Path(folder.path), {})
            for *_, state in inputfiles._attempts(folder.path, every=True):
                execute = inputfiles._dict(state.get("execute"))
                if execute.get("stopped_at"):
                    times._add(execute.get("started_at"), execute["stopped_at"])
                else:
                    times._add_cut(execute.get("started_at"), util.now())
            ran += times.ran
            cuts += times.cuts
        return ran, cuts
    return lambda made, cut: any(start < (made + 1) * 1e9 and made * 1e9 <= end for start, end in windows()[0] + (windows()[1] if cut else []))
