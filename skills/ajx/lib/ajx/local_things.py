"""What has one name on this machine whatever folder a command runs in: the local stack of a Supabase project_id, and a container or a
volume that a script starts with `docker run`. A command of an attempt then works on the person's own one. ajx changes nothing, it tells
before the start. (Go: internal/spec/local_things.go.)"""
import re

from . import asks, git_checks, waysback

_TABLE = re.compile(r"^[ \t]*\[", re.M)
_TOML_ID = re.compile(r"""^[ \t]*["']?project_id["']?[ \t]*=[ \t]*("[^"\n]+"|'[^'\n]+')""", re.M)
_JSON_ID = re.compile(r'"project_id"\s*:\s*("[^"\n]+")', re.A)
_JSON_COMMENT = re.compile(r"^[ \t]*//[^\n]*", re.M)
_OWN_STACK = re.compile(r"""^[ \t]*\[experimental\.stack\][^\[]*?\n[ \t]*enabled[ \t]*=[ \t]*true|"stack"\s*:\s*\{[^{}]*"enabled"\s*:\s*true""", re.A | re.M)
_STACK = re.compile(r"(?:^|/)supabase/config\.(?:toml|jsonc?)\Z")

_SCRIPT = re.compile(r"^(?-i:[^.A-Z]+)\Z|(?:^|\.|gnu)(?:make|just)file|\.(?:(?:ba|z|k|fi)?sh|mk|mak|just)\Z|^\.?(?:package|composer|deno|taskfile|mise)[^/]*\.(?:jsonc?|ya?ml|toml)\Z", re.A | re.I)
_TASK_VALUE = re.compile(r"""^[ \t]+(\w+):[ \t]+([\w.-]+|"[^"\n]*"|'[^'\n]*')[ \t]*$""", re.A | re.M)
_BRACES = re.compile(r"\{\{[ \t]*\.?(\w+)[ \t]*\}\}", re.A)
_MAKE = re.compile(r"makefile|\.(?:mk|mak)\Z", re.A | re.I)
_HERE_TEXT = re.compile(r"""([^<])<<-?[ \t]*["'\\]?[A-Za-z_]\w*["']?([^\n]*)\n(?:[^\n]*\n){0,200}?[ \t]*(?:[A-Z_]{3,}|eof|end|usage|help)[ \t]*(?:\n|\Z)""", re.A)
_DOCKER = r"""(?:(?:[\w./-]*/)?\b(?:docker|podman|nerdctl)|\$[({]?\w*(?i:docker|podman|container_)\w*[)}]?)["']?(?:[ \t]+(?:container|volume))?[ \t]+"""
_RUN = re.compile(_DOCKER + r"run[ \t]+", re.A)
_NOT_RUN = re.compile(r"""(?:^|[^\w-])(?:echo|printf|print|cat|log\w*|info|warn\w*|err\w*|die|say|fail|usage|help|grep|ssh)\b[^;|&]*\Z|\bssh[ \t][^"']*["'][^"']*\Z""", re.A | re.I)
_LEADS_IN = re.compile(r"^[\s@+-]*(?:(?:sudo(?:\s+-u\s+\S+)?|exec|eval|dotenv|npx|then|do|else|if|elif|while|until|!|time|nohup|command|env|run|retry|timeout|[\w-]+:|\w+=\S*|-\S+|\d+\w?)\s+)*\Z", re.A)
_BREAK = re.compile(r"""[;|&(){`"'=]""")
_PLAIN = re.compile(r"^\w[\w.-]*\Z", re.A)
_COMMAND = re.compile(r"""^(?:"(?:[^"\\]|\\.)*"|'[^']*'|[^;|&"'\n])*""", re.A)
_OWN = re.compile(r"""(?:(--name)|\B-[dit]*v|--volume)[= \t]+["']?(\w[\w.-]+)["']?(?:[ \t]|(:/?[^/\s]\S*)|\Z)|--mount[= \t]+\S*?(?:source|src)=["']?(\w[\w.-]+)""", re.A)
_SAYS_DOCKER = re.compile(r"docker|podman|nerdctl|container_", re.I)
_HAS_CURE = re.compile(r"""\$AJX-\}?["']?(\w[\w.-]+)""", re.A)
_VOLUME = re.compile(r"""(?:\B-[dit]*v|--volume)[= \t]+["']?(?:\$\{[^{}]*\}|\$AJX-)?["']?\w[\w.-]+["']?:/?[^/\s]""", re.A)
_DONE = re.compile(_DOCKER + r"""(?:exec(?:[ \t]+(?:-[dit]*[euw]|--(?:env|user|workdir|env-file|detach-keys))[ \t]+(?:"[^"\n]*"|'[^'\n]*'|\S+)|[ \t]+-\S+)*[ \t]+(\S+)|cp[ \t](?:[^\n;|&]*?[ \t])?["']?(\w[\w.-]*)["']?:|(?:ps|ls)[ \t][^\n;|&]*?name=["'\^/]*(\w[\w.-]*)|(?:rm|remove|stop|kill|start|restart|rename)[ \t]([^\n;|&(]*))""", re.A)
_EACH_OF = re.compile(r"""\bfor[ \t]+(\w+)[ \t]+in[ \t]+([^;\n()`]+?)[ \t]*(;|\n)""", re.A)
_LIST = re.compile(r"""^([ \t]*(?:\w+[ \t]+)*\w+)=\(([^()]*)\)()""", re.A | re.M)
_FUNCTION = re.compile(r"""^[ \t]*(?:function[ \t]+([\w-]+)[ \t]*(?:\(\))?|([\w-]+)[ \t]*\(\))[ \t\n]*\{((?:[^\n]*\n){0,60}?[^\n]*)\}[ \t]*$""", re.A | re.M)
_ARGUMENT = re.compile(r"\s\$\{?[@*1-9]", re.A)
_NO_CURE = re.compile(r"""(^|[^$])\$\{AJX_RUN_TOKEN:\+\$AJX_RUN_TOKEN-\}""")
_USES_STACK = re.compile(r"(?m)(?:^|[;&|(])[ \t]*(?:(?:npx|pnpm|yarn|bunx|sudo|exec|dlx)[ \t]+(?:-\S+[ \t]+)*)*supabase[ \t]+(?:-\S+[ \t]+)*(?:start\b|db[ \t]+reset\b|stop[ \t]+--no-backup[ \t]*(?:$|[;&|)]))", re.A)
_RENAMES_STACK = re.compile("project_id")
_STOPS_STACK = re.compile(r"""\bsupabase[ \t][^;&|\n]*?\bstop\b[^;&|\n]*?(?:(--all)\b(?:[^=]|\Z)|--project-id[= \t]+["']?([\w.-]+))[^;&|\n]*""", re.A)
_CACHE = re.compile(r"cache|node_modules|\.m2|\.npm|cargo|pnpm|bundle|\.gradle|go/pkg|/nix", re.I)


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
    """What a script starts with `docker run` under a name of its own ("container x", "volume x"), also one that has the cure there
    ("container or volume x"), and what its other docker commands say. Not a container that is gone at its end (--rm) and has no volume, not a cache."""
    if not _SAYS_DOCKER.search(text):
        return set(), ""
    if "taskfile" in name.lower():
        text = _TASK_VALUE.sub(r"\1=\2", text)
    text = _BRACES.sub(r"${\1}", text)   # of just and Task
    make, text = bool(_MAKE.search(name)) or "just" in name.lower(), re.sub(r"\\\r?\n", " ", text).replace("\r\n", "\n").replace('\\"', '"')
    for a_list in (_LIST, _EACH_OF):   # V=(a b) and for x in a b: x="a b"
        text = a_list.sub(lambda m: f' {m[1]}="' + re.sub("[\"\'\n]", lambda c: " " if c[0] == "\n" else "", m[2]) + f'"{m[3]}', text.replace("[@]}", "}").replace("[*]}", "}"))
    if _MAKE.search(name):   # make takes a single $ for its own: the cure is not there then
        text = _NO_CURE.sub(r"\1", text)
    text = _HERE_TEXT.sub(r"\1\2\n", text.replace("$$", "$") if make else text)   # text for a person, or for another machine
    text = waysback._with_values(waysback.LINE_COMMENT.sub(r"\1", text), make, {**dict.fromkeys(chosen, "$"), "AJX_RUN_TOKEN": "$AJX"}, {"DOCKER": "docker", "PODMAN": "podman"})[0]   # "$": ajx or the trial sets it, no name of the script's own
    out = {"container or volume " + own for own in _HAS_CURE.findall(text)}

    def line_to(at):
        return text[max(0, at - 1000):at].rpartition("\n")[2]
    done = "".join(f"{'~' if at == 2 else ' '}{waysback._unquoted(said)}\n" for found in _DONE.finditer(text) if not _NOT_RUN.search(line_to(found.start()))
                   for at, said in enumerate(found.groups()) if said is not None)   # the container of an exec or cp, not what is done in it; ~: docker looks for a part of a name
    own = sorted({re.escape(name or other) for name, other, body in _FUNCTION.findall(text)   # functions of the script that hand their arguments to docker
                  if any(_ARGUMENT.search(" " + waysback._unquoted(f"{said[0]} {said[3]}")) for said in _DONE.findall(body))})
    if own:
        done += "".join(f" {waysback._unquoted(said)}\n" for said in re.findall(rf"(?:^|[;&|{{(]|\b(?:then|do|else|if))[ \t!]*(?:{'|'.join(own)})[ \t]+([^\n;|&(]+)", text, re.A | re.M))
    for run in _RUN.finditer(text):
        before = line_to(run.start())
        if _NOT_RUN.search(before) or not _LEADS_IN.search(_BREAK.split(before)[-1]):
            continue
        command = _COMMAND.search(text[run.end():run.end() + 4000])[0]
        for own in _OWN.finditer(command):   # two letters or more: one is a disk of Windows
            if not own[1] and (own[3] or own[4]) and not _CACHE.search(own[0]):
                out.add("volume " + (own[4] or own[2]))
            elif own[1] and not own[3] and ("--rm" not in command or _VOLUME.search(command) and not _CACHE.search(command)):
                out.add("container " + own[2])
    return out, done


def can_hold(path):
    return _STACK.search(path) or _SCRIPT.search(path[path.rfind("/") + 1:])


def settled(setup, path, own):
    """setup gives the stack of the config at path, whose project_id is own, another name."""
    return bool(re.search(rf"""(?:^|[\s"']|\./){re.escape(path)}""", setup, re.A | re.M)) and "project_id" in setup and (own in setup or ".*" in setup)


def setup_before(spec, uses, cure):
    """The text of the [[setup]] commands that count as a cure: all, or those above the first one that uses the person's own
    thing while no cure stands above it or in it."""
    setup = ""
    for cmd in spec["setup"]:
        run = f"{cmd.get('run') or ''}\n"
        if uses.search(run) and not cure.search(setup + run):
            break
        setup += run
    return setup


def warning(spec, env, texts):
    """The line about them, or "". env: what the trial sets; texts: the starting files that can hold one, path and text."""
    chosen, says = {*env, "COMPOSE_PROJECT_NAME", "AJX_RUN_TOKEN", "AJX_TRIAL_DIR"}, []
    setup, commands = setup_before(spec, _USES_STACK, _RENAMES_STACK), "\n".join(cmd.get("run") or "" for stage in ("preflight", "setup", "verify", "teardown") for cmd in spec[stage])
    stacks, things, scripts, runs = {}, [], set(), {}
    for path, text in sorted(texts, key=lambda one: one[0].count("/")):   # the project's own before those of examples and tests
        if _STACK.search(path):
            own = supabase_id(text)
            if own and not (settled(setup, path, own) or own in [f"env({name})" for name in chosen]):
                stacks[path] = own if _PLAIN.search(own) else "<its project_id>"
            elif own and not own.startswith("env(") and (until := git_checks.holds_until(spec, path, own)):
                says.append(until)
            if stop := next((m[0] for m in _STOPS_STACK.finditer(commands) if m[1] or own and m[2] == own), ""):
                says.append(asks.first(f"`{stop}` in this trial stops your own local Supabase stack too, and --no-backup deletes its data. Write `supabase stop --no-backup --project-id ajx-$AJX_RUN_TOKEN`"))
        else:
            runs[path] = _runs(path[path.rfind("/") + 1:], text, chosen)
    for thing in sorted({thing for starts, _ in runs.values() for thing in starts}):
        name = thing.rpartition(" ")[2]
        used = re.compile(rf"""\s{re.escape(name)}(?:[\s:$)>]|$)""", re.A | re.M)
        its = [path for path, (_, done) in runs.items() if used.search(done) or any(said[0] == "~" and said[1:] in name for said in done.splitlines())]
        # A container that no docker command works on: the name is taken, and nothing happens. A volume is written into by its start.
        if its or thing.startswith("volume "):
            things.append(thing)
            scripts.update(its, (path for path, (starts, _) in runs.items() if thing in starts and not thing.startswith("container or")))
    if stacks:
        path, own = next(iter(stacks.items()))
        says.append(asks.first(f"the local Supabase stack has one name in every folder ({', '.join([*stacks][:3])}), so `supabase db reset` in an attempt empties your own local "
                    f"""database. Give each attempt another stack: a first [[setup]] of its own with run = 'sed -i.bak "/project_id/s/\\"{own}\\"/\\"ajx-$AJX_RUN_TOKEN\\"/" {path}' and a [[teardown]] """
                    "with run = 'supabase stop --no-backup --project-id ajx-$AJX_RUN_TOKEN'. If yours runs, type `supabase stop` before the run: that keeps its data"
                    + (f". Git counts that change of {path} as work, and a check here asks git what changed. {git_checks.leave_out(path)}" if git_checks.counts(spec, path) else "")
                    + (f". But {until}" if (until := git_checks.holds_until(spec, path, own)) else "")))
    if things:
        says.append(asks.first(f"docker commands in {', '.join(sorted(scripts)[:6])} use one name in every folder ({', '.join(things[:4])}), so an attempt that runs them stops, replaces or changes your own. "
                    f"Give each attempt another one, and keep yours: write ${{AJX_RUN_TOKEN:+$AJX_RUN_TOKEN-}} (in a Makefile $${{AJX_RUN_TOKEN:+$$AJX_RUN_TOKEN-}}) in front of the name, never in single quotes, in every file that has it, and remove what an attempt starts in a [[teardown]]. If yours runs, type `docker stop` for it before the run: else it keeps the port, and an attempt can reach it there. If each docker command there gets the name with that text, all is well"))
    return ". Also, ".join(says)
