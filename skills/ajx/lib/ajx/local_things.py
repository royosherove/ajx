"""What has one name on this machine whatever folder a command runs in: the local stack of a Supabase project_id, and a container or a
volume that a script starts with `docker run`. A command of an attempt then works on the person's own one. ajx changes nothing, it tells
before the start. (Go: internal/spec/local_things.go.)"""
import re

from . import waysback

_TABLE = re.compile(r"^[ \t]*\[", re.M)
_TOML_ID = re.compile(r"""^[ \t]*["']?project_id["']?[ \t]*=[ \t]*("[^"\n]+"|'[^'\n]+')""", re.M)
_JSON_ID = re.compile(r'"project_id"\s*:\s*("[^"\n]+")', re.A)
_JSON_COMMENT = re.compile(r"^[ \t]*//[^\n]*", re.M)
_OWN_STACK = re.compile(r"""^[ \t]*\[experimental\.stack\][^\[]*?\n[ \t]*enabled[ \t]*=[ \t]*true|"stack"\s*:\s*\{[^{}]*"enabled"\s*:\s*true""", re.A | re.M)
_STACK = re.compile(r"(?:^|/)supabase/config\.(?:toml|jsonc?)\Z")

_SCRIPT = re.compile(r"^(?-i:[^.A-Z]+)\Z|(?:^|\.)(?:make|just)file|\.(?:(?:ba|z|k|fi)?sh|mk|mak|just)\Z|^\.?(?:package|composer|deno|taskfile|mise)[^/]*\.(?:jsonc?|ya?ml|toml)\Z", re.A | re.I)
_TASK_VALUE = re.compile(r"""^[ \t]+(\w+):[ \t]+([\w.-]+|"[^"\n]*"|'[^'\n]*')[ \t]*$""", re.A | re.M)
_BRACES = re.compile(r"\{\{[ \t]*\.?(\w+)[ \t]*\}\}", re.A)
_MAKE = re.compile(r"makefile|\.(?:mk|mak)\Z", re.A | re.I)
_HERE_TEXT = re.compile(r"""[^<]<<-?[ \t]*["'\\]?[A-Za-z_]\w*[^\n]*\n(?:[^\n]*\n){0,200}?[ \t]*(?:[A-Z_]{3,}|eof|end|usage|help)[ \t]*(?:\n|\Z)""", re.A)
_DOCKER = r"""(?:(?:[\w./-]*/)?\b(?:docker|podman|nerdctl)|\$[({]?\w*(?i:docker|podman|container_)\w*[)}]?)["']?(?:[ \t]+container)?[ \t]+"""
_RUN = re.compile(_DOCKER + r"run[ \t]+", re.A)
_NOT_RUN = re.compile(r"(?:^|[^\w-])(?:echo|printf|print|cat|log\w*|info|warn\w*|err\w*|die|say|fail|usage|help|grep|ssh)\b[^;|&]*\Z", re.A | re.I)
_LEADS_IN = re.compile(r"^[\s@+-]*(?:(?:sudo(?:\s+-u\s+\S+)?|exec|eval|dotenv|npx|then|do|else|if|elif|while|until|!|time|nohup|command|env|run|retry|timeout|cmds?:|run:|\w+=\S*|-\S+|\d+\w?)\s+)*\Z", re.A)
_BREAK = re.compile(r"""[;|&(){`"'=]""")
_PLAIN = re.compile(r"^\w[\w.-]*\Z", re.A)
_COMMAND = re.compile(r"""^(?:"(?:[^"\\]|\\.)*"|'[^']*'|[^;|&"'\n])*""", re.A)
_OWN = re.compile(r"""(?:(--name)|\B-[dit]*v|--volume)[= \t]+["']?(\w[\w.-]+)["']?(?:[ \t]|(:\S*)|\Z)|--mount[= \t]+\S*?(?:source|src)=(\w[\w.-]+)""", re.A)
_DONE = re.compile(_DOCKER + r"(?:rm|remove|stop|kill|start|restart|exec|cp|rename)[ \t][^\n;|&]*", re.A)
_CACHE = re.compile(r"cache|node_modules|\.m2|\.npm|\.cargo|\.gradle|go/pkg|/nix", re.I)


def supabase_id(text):
    """The project_id at the top of a Supabase config, or "": none, so the folder's name is it, or a stack that each folder has of its own."""
    text = _JSON_COMMENT.sub("", text)
    if _OWN_STACK.search(text):
        return ""
    if found := _TOML_ID.search(_TABLE.split(text, maxsplit=1)[0]):
        return found[1].strip('"')   # one in ' stays so: the printed cure does not fit it
    for found in _JSON_ID.finditer(text):   # a deeper one is another service's
        if text.count("{", 0, found.start()) - text.count("}", 0, found.start()) == 1:
            return found[1].strip('"')
    return ""


def _runs(name, text, chosen):
    """What a script starts with `docker run` under a name of its own: "container x" or "volume x". Not a container that is gone at its
    end (--rm) or that no other docker command of the script works on, for there the name is taken and nothing happens; not a cache."""
    if "run" not in text:
        return
    if re.search(r"^\.?taskfile", name, re.I):
        text = _TASK_VALUE.sub(r"\1=\2", text)
    text = _BRACES.sub(r"${\1}", text)   # of just and Task
    make, text = bool(_MAKE.search(name)) or "just" in name.lower(), re.sub(r"\\\r?\n", " ", text).replace("\r\n", "\n").replace('\\"', '"')
    text = _HERE_TEXT.sub("\n", text.replace("$$", "$") if make else text)   # text for a person, or for another machine
    text = waysback._with_values(waysback.LINE_COMMENT.sub(r"\1", text), make, dict.fromkeys(chosen, "$"), {})[0]   # "$": ajx or the trial sets it, no name of the script's own
    done = "\n".join(_DONE.findall(text))
    for run in _RUN.finditer(text):
        before = text[max(0, run.start() - 1000):run.start()].rpartition("\n")[2]
        if _NOT_RUN.search(before) or not _LEADS_IN.search(_BREAK.split(before)[-1]):
            continue
        command = _COMMAND.search(text[run.end():run.end() + 4000])[0]
        for own in _OWN.finditer(command):   # two letters or more: one is a disk of Windows
            if not own[1] and (own[3] or own[4]) and not _CACHE.search(own[0]):
                yield "volume " + (own[4] or own[2])
            elif own[1] and not own[3] and "--rm" not in command and re.search(rf"""[\s"']{re.escape(own[2])}(?:[\s"':]|$)""", done, re.A | re.M):
                yield "container " + own[2]


def can_hold(path):
    return _STACK.search(path) or _SCRIPT.search(path[path.rfind("/") + 1:])


def warning(spec, env, texts):
    """The line about them, or "". env: what the trial sets; texts: the starting files that can hold one, path and text."""
    chosen, says = {*env, "COMPOSE_PROJECT_NAME", "AJX_RUN_TOKEN", "AJX_TRIAL_DIR"}, []
    setup = "\n".join(cmd.get("run") or "" for cmd in spec["setup"])
    stacks, things, scripts, some = {}, {}, [], set()   # some: in a Makefile, or not
    for path, text in texts:
        if _STACK.search(path):
            own = supabase_id(text)
            if own and not (re.search(rf"""(?:^|[\s"']|\./){re.escape(path)}""", setup, re.A | re.M) and "project_id" in setup and (own in setup or ".*" in setup) or own in [f"env({name})" for name in chosen]):
                stacks[path] = own if _PLAIN.search(own) else "<its project_id>"
        elif runs := dict.fromkeys(_runs(path[path.rfind("/") + 1:], text, chosen)):
            things.update(runs)
            scripts.append(path)
            some.add(bool(_MAKE.search(path)))
    if stacks:
        path, own = next(iter(stacks.items()))
        says.append(f"the local Supabase stack has one name in every folder ({', '.join([*stacks][:3])}), so `supabase db reset` in an attempt empties your own local "
                    f"""database. Give each attempt another stack: a first [[setup]] with run = 'sed -i.bak "/project_id/s/\\"{own}\\"/\\"ajx-$AJX_RUN_TOKEN\\"/" {path}' and a [[teardown]] """
                    "with run = 'supabase stop --no-backup --project-id ajx-$AJX_RUN_TOKEN'. If yours runs, type `supabase stop` before the run: that keeps its data")
    if things:
        write = "${AJX_RUN_TOKEN:+$AJX_RUN_TOKEN-}"
        doubled = write.replace("$", "$$")
        write = write if True not in some else doubled if len(some) == 1 else f"{write} (in a Makefile {doubled})"
        says.append(f"docker run in {', '.join(scripts[:3])} gives one name in every folder ({', '.join(sorted(things)[:4])}), so an attempt that runs that stops, replaces or changes your own. "
                    f"Give each attempt another one, and keep yours: write {write} in front of the name wherever it stands there, and remove what an attempt starts in a [[teardown]]. If yours runs, type `docker stop` for it before the run: else it keeps the port, and an attempt can reach it there")
    return ". Also, ".join(says)
