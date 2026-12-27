"""docker compose works on the project of one name. In a workspace that is the name of its folder, which nobody else has,
unless something fixes another: the person's shell, a .env, a "name:" in the compose file, the subfolder that this lies in.
Then a cleanup `docker compose down -v` takes the person's own containers and volumes. So each attempt gets the name that it has
when nothing is fixed. (Go: internal/spec/compose_name.go.)"""
import contextlib
import os
import re
import shutil
import time
from datetime import timezone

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
                   f"{fixed()[4][len(_SILENT):]}. If it is, an attempt that runs such a command works on it, and `down -v` deletes its data. Check again when docker "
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
_TOP_SERVICES = re.compile(r"""^["']?services["']?[ \t]*:[ \t\r]*(?:#.*)?(?:\{|(?:\n[ \t\r]*)*\n[ \t]+[^- \t\r\n])""", re.M)   # a list of services is of another tool
_TOP_VOLUMES = re.compile(r"""^["']?volumes["']?[ \t]*:[ \t\r]*(?:#[^\n]*)?(?:\{|(?:\n[ \t\r]*)*\n[ \t]+[^- \t\r\n])[^\n]*(?:\n(?:[ \t\r][^\n]*)?)*""", re.M)
_OWN_VOLUME = re.compile(r"""(?:^|[\s{,"'])(?:external["']?[ \t]*:(?:[ \t]*["']?(?:[Tt]rue\b|TRUE\b|yes\b|on\b|\$\{OWN_VOLUME)|[ \t\r]*(?:\n|\{[ \t]*name["']?[ \t]*:[^\n}]*))|name["']?[ \t]*:(?:\$\{[^{}\n]*\}|[^\n#},])*)""", re.A)
_END_COMMENT = re.compile(r"[ \t]#[^\n]*")
_IS_EXTERNAL = re.compile(r"""\bexternal["']?[ \t]*:""", re.A)
_HAS_LABELS = re.compile(r"""(?:labels|driver_opts)["']?[ \t]*:""")
_PLAIN_NAME = re.compile(r"""name["']?[ \t]*:[ \t]*["']?([\w.-]+)["']?[ \t\r]*$""", re.A | re.M)
_OF_SERVICE = re.compile(r"""["']?\b(?:image|build|extends)["']?[ \t]*:""", re.A)


def fixed_names(spec):
    """The places that give a compose project a name of their own: files of settings and scripts, a compose file in a subfolder
    (compose takes the folder's name), and the commands of the trial. Not how a command drops ajx's name: that has no end of
    spellings. And the name of a volume that is the same for every project, more for an external one, then the compose files with such a one. And path and text of the files for local_things. And what can use the name in an attempt, none when nothing does.
    shortcut: three folders down; of the files of other kinds, and down to six, only the first that names docker. A config of Supabase
    at any depth, but not behind a link that lies deeper than three."""
    fixture = spec["task"].get("fixture_dir")
    found, volumes, texts, leave_out = [], [], [], specmod.fixture_leaves_out(spec) if fixture else None

    users, docker, sources, named, aside, texts_of, literals = [], [], [], [], [], [], []   # docker: the files that work with it; texts_of: what can run a command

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
                if _FIXES.search(text):
                    for names in (found, users, named):
                        names.append(name)
                uses(name, text)
    for name in sources:   # text and code look the same there, so a name in them tells only what to ask docker for
        text = small_text(os.path.join(fixture, name))
        if (not docker if named else aside and not (docker and any(map(_NAMES_ENV.search, texts_of)))) and _IN_SOURCE.search(text):
            uses(name, text)
        if "compose" in text or "COMPOSE" in text:
            literals += [(m[3].lower(), name) for m in _LITERAL.finditer(_HASH_LINE.sub("", text))   # the default of a variable that ajx sets is not used
                         if not m[2] and not m[4] and not _VERB.search(re.split("compose", m[1] or "", flags=re.I)[-1])]
    if named or aside and any(map(_NAMES_ENV.search, texts_of)) or any(not _OF_CI.search(name) for name in found) and any(map(_SUDO_COMPOSE.search, texts_of)):
        users += docker
    found, users = list(dict.fromkeys(found)), list(dict.fromkeys(users))
    found.sort(key=lambda path: path.endswith((".yml", ".yaml")))   # a script that can use the name comes first: three are told
    return found, volumes, texts, users, _stacks_there(literals, spec["trial"].get("output_dir"))


_SILENT = "?"   # stands before the names when docker gave no answer about them in time


def _stacks_there(literals, out):
    """The names of which docker has a container or a volume now that no attempt made, each with its file. Docker is only asked,
    and only when there is a name. No answer in two seconds is no "none": then all names come, after _SILENT.
    shortcut: a volume has no folder, so one that was made while an attempt of this trial ran counts as the attempt's."""
    from . import compose_left  # it imports this module
    docker = literals and shutil.which("docker")
    if not docker:
        return ""
    end, there, silent = time.monotonic() + 2, set(), []

    def ask(*args):
        lines, whole = compose_left.ask(docker, None, *args, most=max(0.01, end - time.monotonic()))
        if not whole and time.monotonic() >= end:
            silent.append(args)
        return [line.partition(" ")[::2] for line in lines] if whole else []
    there.update(name for name, folder in ask(*compose_left.CONTAINERS) if not _IN_ATTEMPT.search(folder))
    volumes = [volume for name, volume in ask("volume", "ls", "--filter", f"label={_PROJECT}", "--format", f'{{{{.Label "{_PROJECT}"}}}} {{{{.Name}}}}')
               if name not in there and name in dict(literals)]
    if volumes:
        there.update(name for name, at in ask("volume", "inspect", "--format", f'{{{{index .Labels "{_PROJECT}"}}}} {{{{.CreatedAt}}}}', *volumes)
                     if not _while_attempt(out, at))
    silent = silent and not there.intersection(dict(literals))   # one that docker did name is told as such
    return (_SILENT if silent else "") + ", ".join(list(dict.fromkeys(f"{name} ({file})" for name, file in literals if silent or name in there))[:3])


def _while_attempt(out, at):
    """An attempt of the trial was at work at this time. A fresh start has an output folder beside the one before."""
    try:
        when = util.parse_ts(at).astimezone(timezone.utc).isoformat()[:19]   # docker tells whole seconds
    except (ValueError, OverflowError):
        return False
    if not os.path.isdir(os.path.dirname(out)):
        return False
    for *_, state in (attempt for folder in os.scandir(os.path.dirname(out)) for attempt in inputfiles._attempts(folder.path, every=True)):
        stages = [stage for stage in inputfiles._dict(state.get("stages")).values() if isinstance(stage, dict)]
        times = [t[:19] for stage in stages for t in (stage.get("started_at"), stage.get("at"), stage.get("status") == "running" and util.now())
                 if isinstance(t, str) and len(t) >= 19]
        if times and min(times) <= when <= max(times):
            return True
    return False
