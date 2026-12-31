"""When a [[teardown]] asks first. It works on whatever the workspace leads to, and that can be the person's own database. ajx does
not look for addresses: no list of them is ever whole. It asks when the workspace is not as the [[setup]] commands left it, in a
file that they set apart, or when not all of them ended well. (Go: internal/spec/unrun_setup.go.)"""

import functools
import hashlib
import os
import re
import shlex
import stat
import time

from . import asks, compose_name, erroroutput, payers, root_inside, spec as specmod, waysback
from .base import withheld
from .owncopy import ask_git, is_venv, small_text
from .real_things import LIST, _has
from .util import env_name_matches

STAYS = "touch -t 0102030405"   # what the person types for a workspace that a teardown may use as it is: a date that nothing else gives a folder
_BIG = 1 << 20
_QUIET = r"[ \t]*(?:\|\|[ \t]*(?:true|:)|\d?>+[ \t]*/dev/null|2>&1)"
_SECRET_URL = re.compile(r"""(://)[^\s:/@]{16,}@|(://[^\s:/@]*:)[^\s"']*@""", re.A)
_SECRET = re.compile(r"""((?i:[\w-]*(?:pass|pwd|secret|token|key|authorization)[\w-]*(?:["']?=|["']: ?|: )(?:(?:bearer|basic|token) )?|--[\w-]*(?:pass|pwd|secret|token|key)[\w-]* )|\b(?:mysql|mariadb)\w*(?: [^|;&]*)? -p|\b(?:sshpass|mongo\w*|docker login)(?: [^|;&]*)? -p ?|\bredis-cli(?: [^|;&]*)? -a | (?:-u|--user) ?["']?[^\s:"']+:)(?:"[^"]*"|'[^']*'|[^\s"'$][^\s"']*)""", re.A)
_QUOTED_PART = re.compile(r"""((?:^|\s)#[^\n]*)|\\.|"((?:\\.|[^"\\])*)"|'([^']*)'""", re.A)
_COMMAND_IN = re.compile(r"[$<>]\(([^()`]*)\)|`([^`]*)`", re.A)
_PLAIN_WORD = re.compile(r"[\w.@=:,%+/~$-]+\Z", re.A)
_IS_UP = re.compile(r"https?://[^/?#\s$]+(?:\$\{\w+\})?(?:/|/(?:api/)?(?:health|healthz|healthcheck|ready|readyz|live|livez|ping|status|up)/?)?", re.A)
_COMMAND_CUT = re.compile(r"&&|\|\||[;|&\n(){}]")
_QUIET_OUTPUT = re.compile(r"\d?>&\d|&>[ \t]*/dev/null|\d?>+[ \t]*/dev/null|<[ \t]*[^\s<>(;&|]+", re.A)
_BEFORE_WORD = re.compile(r"(?:(?:!|if|then|else|elif|do|while|until|\w+=\S*) )+", re.A)
# A line that gives a name a value (NAME=value, name: value, "name": value, name "x" {), and a text in quotes.
_SETTING = re.compile(r"""^[ \t{,-]*(?:export )?["']?[A-Za-z](?:[\w.-]|\[[^\]\n]*\])*["']?[ \t]*(?:=>|[?:+]?=|:)[ \t]*[^\s=].*|^[ \t]*\w+(?:[ \t]+"[^"\n]*")*[ \t]*\{.*""", re.A | re.M)
_GIVEN = re.compile(r"""^[ \t]*(?:export[ \t]+)?(\w+)[ \t]*:?=[ \t]*["']?([^"'\s]+)""", re.A | re.M)
_VALUE = re.compile(r"""^[ \t]*(?:export[ \t]+)?["']?([\w.-]+)["']?[ \t]*(?::=|=|:)[ \t]*["']?([^"'\s]+)""", re.A | re.M)
_ONLY_SAMPLE = re.compile(r"(?i)(?:^|[/._-])(?:example|sample)(?:[._-][^/]*)?$|(?:^|/)\.env\.(?:[^/]*[._-])?(?:template|tpl|tmpl|dist)(?:\.[^/]*)?$")   # for a key: template.yaml and config.default.js are read for real
_ONLY_SETTING = re.compile(r"(?i)\.(?:env|ya?ml|json[c5]?|toml|ini|cfg|conf|config|properties|xml|example|sample)$|(?:^|/)\.env(?:\.[^/]*)?$")   # only of these the name says that it is a sample or for tests
_TEST_NAME = re.compile(r"[._-](?:test|spec)(\.\w+)$", re.A)
_ADDRESS = re.compile(r"(?!https?:|git|ssh:)[\w.+-]+:(?:[\w.+-]+:)*//\S", re.A | re.I)
_HERE = re.compile(r"(?:^|[=@/(;,])(?:localhost|\d{1,3}(?:\.\d{1,3}){3})(?:$|[:/);,\\])", re.A | re.I)
_PATH = re.compile(r"(?:file:)?~?/\S*\w", re.A)
_INSIDE = re.compile(r"\w*sqlite[\w+]*://(?:/?[^/\s]|$)", re.A)   # a file beside the settings
_SAMPLE = {"example", "sample", "template", "tpl", "tmpl", "dist", "default", "defaults"}
_NOWHERE = re.compile(r"[$`]|(?:\d+|true|false)\Z", re.A)   # not a place that a command goes to
_COMMENT = re.compile(r"^[ \t]*(?:#|//|--|;|\*|/\*|<!--).*", re.M)
_QUOTED = re.compile(r""""[^"\n]*"|'[^'\n]*'|`[^`\n]*`""")


class Left:
    """How the [[setup]] commands leave the files of a workspace. Only marks are kept, short and with a salt: they tell no value."""

    def __init__(self, workspace, fixture, token, salt):
        self.root, self.fixture, self.token, self.salt, self.was = os.path.realpath(workspace), fixture, token, salt, {}
        self.dates, self.ids = _dates(self.root), {}
        for rel in self.dates:
            self.ids[rel] = _mark(salt, _read(self.root, rel))

    def after(self):
        """One more [[setup]] ended well."""
        now = _dates(self.root)
        began = not self.dates   # it brings the project: only what has the token was put there for the attempt
        for rel in {*now, *self.dates}:
            if now.get(rel) == self.dates.get(rel):
                continue
            data = _read(self.root, rel) if rel in now else None
            mark = data is not None and _mark(self.salt, data)
            if mark == self.ids.get(rel, False):
                continue
            told = data is not None and _told(self.token, self.salt, rel, data)
            if not began or told["token"]:
                self.was.setdefault(rel, [self._first(rel)]).append(told)
            if data is None:
                del self.ids[rel]
            else:
                self.ids[rel] = mark
        self.dates = now

    def _first(self, rel):
        """What the file was before the first [[setup]]: the person's folder has it still."""
        if rel not in self.ids:
            return False
        data = _read(self.fixture, rel) if self.fixture else b""
        return _told(self.token, self.salt, rel, data) if _mark(self.salt, data) == self.ids[rel] else {"id": self.ids[rel]}

    def record(self):
        return {"files": self.was, "names": sorted(rel for rel in self.ids if not _quiet(rel))}


def has_notes(left):
    """The record is whole."""
    return isinstance(left, dict) and isinstance(left.get("files"), dict) and isinstance(left.get("names"), list) and all(
        isinstance(states, list) and len(states) > 1 and all(state is False or isinstance(state, dict) and state.get("id") for state in states) for states in left["files"].values())


def changed(left, workspace, fixture, token, salt):
    """What is not as the [[setup]] commands left it: for each such file what is different, in words without a value."""
    root, fixture, out = os.path.realpath(workspace), fixture and os.path.realpath(fixture), {}
    names, files = set(left["names"]), left["files"]
    now = _dates(root)

    top, above = _repository(fixture if fixture and os.path.isdir(fixture) else root)

    def git(rel, *args):   # whether the person's git says something of it
        return top != "" and ask_git(top, None, "", *args, "--", os.path.normpath(f"{above}/{rel}") + "/" * rel.endswith("/"))[0] != ""

    @functools.cache
    def left_out(folder):
        return folder != "" and git(folder + "/", "check-ignore", "--no-index")

    def built(rel):   # it is in a folder that git leaves out: a build makes it again
        return left_out(os.path.dirname(rel))

    @functools.cache
    def settings(rel):
        return set(_told(token, salt, rel, _read(root, rel))["set"])

    by_word = {}   # for there can be many
    for name in left["names"]:
        for word in set(_words(name)) if name in now else ():
            by_word.setdefault(word, []).append(name)
    made = [rel for rel, states in files.items() if states[-1] and not states[0] and (states[-1]["settings"] or states[-1]["quoted"]) and not built(rel)]
    # `git clean`, `git stash -u`: nothing that they made is left, but for what git leaves out.
    cleaned = functools.cache(lambda: not any(rel in now and not git(rel, "check-ignore", "--no-index") for rel in made))
    for rel in sorted({*files, *(rel for rel in now if rel not in names and not _quiet(rel))}):
        states = files.get(rel) or [False]
        was, had = states[-1] or {}, [state for state in states[:-1] if state and state["id"] != (states[-1] or {}).get("id")]
        data = _read(root, rel) if rel in now else None
        if data is None and not was or data is not None and was and _mark(salt, data) == was["id"]:
            continue
        quiet, new, code = _quiet(rel), _told(token, salt, rel, data) if data is not None else {}, _has(LIST["code"], rel)
        mine, its, old = was.get("set", {}), new.get("set", {}), {mark for state in had for mark in state.get("set", ())}
        texts = {mark for state in had for mark in state.get("quoted", ())} - set(was.get("quoted", ()))
        if new.get("token", 0) < was.get("token", 0):
            out[rel] = "is gone" if not new else "has less of the run token than a [[setup]] had put in"
        elif not new:
            if (was["settings"] and not quiet or code and (rel in made and cleaned() or was["settings"] and git(rel, "check-ignore", "--no-index"))) and not built(rel):
                out[rel] = "is gone"
        elif _has(LIST["skip"], rel):
            continue
        elif back := next((state for state in had if state["id"] == new["id"]), None):
            if not was and not quiet:
                out[rel] = "is back, though a [[setup]] had removed it"
            elif was and ("set" not in back or set(new["quoted"]) != set(was["quoted"]) or not quiet and set(its) != set(mine)):
                out[rel] = "is as it was before a [[setup]] changed it"
        elif any(line in its and line not in old and new["last"].get(name) != line and not any(line in settings(other) for other in by_word.get((_words(rel) or [""])[0], ()) if other != rel and _made_from(rel, other))
                 for name, line in was.get("last", {}).items()):
            out[rel] = "gives a name of a [[setup]] another value further down"
        elif code:
            if was.get("token") and texts & set(new["quoted"]) or any(_swapped_back(state.get("framed", {}), was.get("framed", {}), new["framed"]) for state in had):
                out[rel] = "has a text again that a [[setup]] had taken out"
        elif not quiet:
            fresh, lost = {mark: name for mark, name in its.items() if mark not in mine}, set(mine) - set(its)
            samples = [other for other in by_word.get((_words(rel) or [""])[0], ()) if other != rel and _made_from(rel, other)]
            again, words = (old - set(mine)) & set(its), {mark for state in had for mark in state.get("words", ())} - set(was.get("words", ()))
            text = _text(root, rel)
            # A solution that is written anew has some line of the old one: then it takes half of either, or one that leads to a place.
            if again and (was or _has(LIST["dotenv"], rel) or len(again) * 2 >= min(len(its), *(len(state.get("set", ())) for state in had))
                          or again & set(_told(token, salt, rel, "\n".join(line for line in text.split("\n") if _places(line)).encode("utf-8", "surrogateescape"))["set"])):
                out[rel] = "has a line again that a [[setup]] had taken out"
            elif was and words & set(new["words"]):   # in another spelling
                out[rel] = "has something again that a [[setup]] had taken out"
            elif (was or _places(text)) and (sample := next((other for other in samples if any(mark in settings(other) and (not was or lost or name in mine.values()) for mark, name in fresh.items())), None)):
                out[rel] = f"has lines of {sample} that no [[setup]] had put there"
            elif was.get("settings") and any(mine[mark] not in fresh.values() and mark not in old and not any(mark in settings(other) for other in samples) for mark in lost) and all("set" in state for state in had):
                out[rel] = "lacks a line that a [[setup]] had put there"
            elif mine and lost == set(mine) and not had and git(rel, "--literal-pathspecs", "log", "--all", "--reflog", "-1", "--format=%H", "--no-show-signature"):
                out[rel] = "has nothing left of what a [[setup]] had put there, and your git has an older one"
        if rel in out and not was and built(rel):
            del out[rel]
    return [f"{rel} {what}" for rel, what in out.items()]


def _swapped_back(before, own, there):
    """`git checkout` and one more edit in source code: a line of a setup's is out, and the one in which it had changed only a text is back.
    Only when the setups took out no line in another way: what is written anew in place of a stub has some line of the old file."""
    out, put = {line: frame for line, frame in before.items() if line not in own}, {line: frame for line, frame in own.items() if line not in before}
    gone = {frame for line, frame in put.items() if line not in there}
    return len(out) <= len(put) and set(out.values()) <= set(put.values()) and any(line in there and frame in gone for line, frame in out.items())


def own_settings(spec, plan):
    """The one warning before the first command: a [[teardown]] that can reach more than the attempt's own runs with a settings file of the
    project. Whether a [[setup]] changes that, only the run can tell, so the line leaves it open. Where they use the run token it is said
    only when no file has it afterwards (own_settings_left)."""
    fixture, setups, cmd, envs = spec["task"].get("fixture_dir"), _setup_texts(spec), "", []
    for cell, _ in plan if fixture and "AJX_RUN_TOKEN" not in setups else ():
        if root_inside.starts_here(spec, specmod.environment_for(spec, cell)) and (found := _reaches(spec, cell, fixture)):
            cmd = cmd or found
            envs.append({**(spec.get("env") or {}), **(cell.get("env") or {})})
    return _own_settings(cmd, fixture, fixture, envs, setups) if cmd else []


def _setup_texts(spec):
    return "".join(f"{one.get('run') or ''}\n" for one in spec["setup"])


def command_key_notes(spec, plan):
    """The commands get a key that the sign-in type keeps from the agent, so a command that starts the agent itself is paid with it. No pattern finds
    each such command (make, npx, a script of a script), so it is said to all who have the key in the shell."""
    cells = {}
    if not any(cmd.get("run") for kind in ("setup", "preflight", "verify", "teardown") for cmd in spec.get(kind) or ()):
        return []
    for cell, _ in plan:
        if specmod.environment_for(spec, cell):
            continue
        auth = specmod.auth_for(spec, cell)
        env, runner = specmod.worker_env(spec, cell, auth), cell.get("runner") or spec.get("runner")
        if payers.for_commands_alone(auth, env, ()):
            names = payers.for_commands_alone(auth, env, withheld(auth, spec, cell, env, None, runner if isinstance(runner, dict) else None))   # each that can pay in place of the sign-in
            cells.setdefault(f"setup, checks and cleanup get {', '.join(names)} of your shell, the agent does not (auth {auth.profile}). If one of them starts an agent itself, that call can be paid with it: "
                             f"to keep it on your sign-in, write `env -u {' -u '.join(names)}` before it", {})[cell["id"]] = True
    return [f"{'cells' if len(ids) > 1 else 'cell'} {', '.join(ids)}: {said}" for said, ids in cells.items()]


def report_payer(spec, plan):
    """The cells name a sign-in, the reporter names none, so a key of the shell pays the report calls. "" else."""
    rep = spec["reporter"]
    payer, cells = payers.shell_payer(specmod.auth_for(spec, {"id": "reporter", "harness": rep["harness"], "auth": rep.get("auth")})), {}
    apart = []
    for cell, _ in plan if payer else ():
        if cell["harness"] != rep["harness"] or cell["id"] in cells:
            continue
        auth = specmod.auth_for(spec, cell)
        env, runner = specmod.worker_env(spec, cell, auth), cell.get("runner") or spec.get("runner")
        value, table = env.get(payer), auth.env()   # with another key in its [auth.*] table the cell does not pay with the one of the shell
        if payer not in env and (env_name_matches(payer, auth.unset()) or payer in withheld(auth, spec, cell, env, None, runner if isinstance(runner, dict) else None)) \
                or value and payer in payers.AGENT_KEYS and table.get(payer) == value != os.environ.get(payer):
            apart = apart if cells else sorted({*(spec.get("env") or {}), *(cell.get("env") or {})} - {*table})
            cells[cell["id"]] = auth.profile
    if not cells:
        return ""
    first, way = next(iter(cells.items()))
    return (f"The report calls are paid with {payer} of your shell, the agent of {'cells' if len(cells) > 1 else 'cell'} {', '.join(cells)} is not. "
            f'To put them on the sign-in of cell {first} too, write `auth = "{way}"` under [reporter]'
            + (f". The reporter gets no [env] and no env of a cell: when that account needs {' or '.join(apart)}, give it in an [auth.*] table and name that table there" if apart else ""))


def payer_notes(spec, plan, reported):
    """command_key_notes, and in the same line who pays the report calls of the attempts in reported."""
    out, said = command_key_notes(spec, plan), report_payer(spec, reported)
    return [*out[:-1], f"{out[-1]}. {said}"] if out and said else out or [said] * bool(said)


def own_notes(spec, plan):
    """The one line before the first command that names what runs as the person and can do more than read. ajx does not judge whether that is
    safe: a run token in one place says nothing of the next command, and the worker can change a setting."""
    folder, token, me, program, named = spec["task"].get("fixture_dir") or "/nowhere", False, False, False, {}
    for kind in ("teardown", "verify", "preflight", "setup"):   # what most often deletes comes first
        for cmd in spec.get(kind) or ():
            run = cmd.get("run") or ""
            token = token or "AJX_RUN_TOKEN" in run
            if away := _away_from_here(cmd):
                if plan:
                    me = named.setdefault(kind, {})[away] = True
                continue
            if (cmd.get("type") or "shell") != "shell" or _harmless(run):
                continue
            for cell, _ in plan:
                box = specmod.environment_for(spec, cell) or {}
                inside = box.get("backend") == "container" and cmd.get("location") != "host"
                env = {**(spec.get("env") or {}), **(cell.get("env") or {})}
                unseen = "compose" in run and (env.get(compose_name.NAME) or (folder == "/nowhere" or env.get("COMPOSE_FILE")) and _has(r" (?:-v|--volumes)\b", run))
                if not only_its_own({**spec, "teardown": [{"run": run, "location": cmd.get("location")}]}, cell, folder) or unseen and not (inside and box.get("network") == "none"):
                    me, program = me or not inside, True
                    named.setdefault(kind, {})[run] = True
    if not named:
        return []
    room = 40 if sum(map(len, named.values())) > 8 else 80   # each is named still
    shown = {kind: [(run, _in_short(run, room)) for run in runs] for kind, runs in named.items()}
    said = "; ".join(f"[[{kind}]] {', '.join(f'`{short}`' for _, short in runs)}" for kind, runs in shown.items())
    cut = " The trial file has what [...] leaves out." if any("[...]" in short and "[...]" not in run for runs in shown.values() for run, short in runs) else ""
    way = ("The trial has $AJX_RUN_TOKEN, but ajx cannot see whether each command uses it, also after the worker changed a setting. Look that each has its own." if token
           else "Give each its own with $AJX_RUN_TOKEN in the name, or use a container without a network." if program
           else "Look that each leads to a server of the trial's own.")   # no token and no container leads an address elsewhere
    # not by the form of a command: a script can have each
    docker = (" If they use docker, ajx holds back only some plain `docker` commands that would remove what is yours. Do not count on it for `sudo docker`, docker by its full path, podman, or a program that talks to docker itself, also in a script."
              if me and compose_name.speaks_of_docker(spec) else "")
    return [f"These commands run {'as you' if me else 'in a container with a network'}: {said}. Which database, server or account they use, ajx cannot see. {way}{cut}{docker}"]


def _away_from_here(check):
    """What a check that is no command asks for, on this machine: an address, or a plugin's check by its type. "" for a command, for a file,
    and for an address that only says whether a server is up."""
    kind = check.get("type") or "shell"
    if kind in ("shell", "file_exists") or kind == "http" and _IS_UP.fullmatch(check.get("url") or ""):
        return ""
    if kind != "http":
        return kind
    url = re.sub(r"([?&;][^=&;\s]*=)[^&;#\s]+", r"\1***", re.sub(r"(://)[^\s/?#]+@", r"\1***@", check.get("url") or "", flags=re.A), flags=re.A)
    return "GET " + re.sub(r"/[^\s/?#]{20,}", lambda m: "/***" if re.search("[0-9]", m[0]) else m[0], url, flags=re.A)   # the values of a query can be anything, and a long part with a digit can be a webhook's secret


def _harmless(run):
    """Each program of the command only reads, or makes files in the workspace. What this does not surely know is not harmless."""
    if len(run) > 20_000 or "$'" in run or re.search(r"#[^\n]*\\\n", run):   # a comment does not go on in the next line
        return False
    makes = False
    while part := _COMMAND_IN.search(run):
        inside = (part[1] or "") + (part[2] or "")
        if inside.count('"') % 2 or inside.count("'") % 2 or not _harmless(inside):   # a bracket in quotes
            return False
        run, makes = run.replace(part[0], "\x02", 1), True   # it can make files too
    if "`" in run or "$(" in run or "<<" in run:
        return False
    run = _QUOTED_PART.sub(lambda m: " " if m[1] else text if _PLAIN_WORD.match(text := (m[2] or "") + (m[3] or "")) else "\x02", run.replace("\\\n", " "))
    away = False
    for part in _COMMAND_CUT.split(_QUIET_OUTPUT.sub(" ", run)):
        part = " ".join(part.split()) + " "
        to = re.sub(LIST["into_file"], " ", part, flags=re.A)
        makes = makes or to != part
        part = _BEFORE_WORD.sub("", to, count=1).strip() if _BEFORE_WORD.match(to) else to.strip()
        word = part.split(" ")[0]
        if ">" in part:
            return False
        if not part or _BEFORE_WORD.match(part + " "):
            continue
        if _has(LIST["in_folder"], part):
            makes = makes or word != "cd"
        elif word == "cd":
            away = True
        elif word in ("curl", "wget", "sort", "uniq") or word not in specmod._SAME_ON_BOTH_SIDES and word not in ("fi", "done", "jq", "tr"):
            return False
    return not (makes and away)


_CUT = " [...] "


def _in_short(run, room=80):
    """The start of a long command and, after a mark, the last one in it that can do more than read: a reset often stands there."""
    short = _SECRET.sub(r"\1***", _SECRET_URL.sub(r"\1\2***@", " ".join(run[:2000].split())))
    return short if len(run) <= 2000 and len(short) <= room else (short[:room] + _CUT + _last_command(run, room // 2)).strip()


def _last_command(run, room):
    """The last command with a program of a short list (plain_program): of its words those of another (plain_word), all else is ***, for a
    password can stand in any place. A mark behind it says that more follows. "" when there is none, or it cannot tell."""
    if "<<" in run:   # a text for a command: go on behind it
        run = run[run.rindex("<<"):]
        if not (word := re.match(r"""<<-?[ \t]*["']?(\w+)""", run, re.A)):
            return ""
        run = f"\n{run.partition(chr(10))[2]}\n".partition(f"\n{word[1]}\n")[2]
    if len(run.encode()) > 20_000 or run.startswith("GET "):
        return ""
    more = any(not _harmless((m[1] or "") + (m[2] or "")) for m in _COMMAND_IN.finditer(run))
    run = re.sub(r"""=\$?(?:"(?:\\.|[^"\\])*"|'[^']*')""", "=?", _COMMAND_IN.sub("$", run))
    run = _QUOTED_PART.sub(lambda m: " " if m[1] else "?" if m[0][0] == "\\" else _COMMAND_CUT.sub(" ? ", (m[2] or "") + (m[3] or "")), run)
    if re.search("[\"'`]", run):
        return ""
    run = _QUIET_OUTPUT.sub(" ", re.sub(r"\$\{[^}]*\}", "$", run.replace("\\\n", " ")))
    for part in reversed(_COMMAND_CUT.split(run)):
        part = " ".join(part.split()) + " "
        words = part[before.end() if (before := _BEFORE_WORD.match(part)) else 0:].split()
        if not words:
            continue
        if not re.search(LIST["plain_program"], words[0], re.A):
            more = more or not _harmless(" ".join(words))
            continue
        said = words[0]
        for before, word in zip(words, words[1:]):
            if not re.search(LIST["plain_word"], word, re.A) or re.match(r"(?:-[aPpkw]|--[\w-]*(?:pass|pw|token|key|secret|auth)[\w-]*)$", before, re.A):
                word = "***"
            if len(said) + len(word) >= room:
                said += " ***"
                break
            if word != "***" or not said.endswith("***"):
                said += " " + word
        return said + _CUT * more
    return ""


def _fixed(setups):
    return " No [[setup]] has $AJX_RUN_TOKEN in it: when the worker undoes its change, the cleanup can reach your own data." if setups else ""


def own_settings_left(spec, cell, left, workspace, fixture):
    """The same after the last [[setup]], where nothing was said before the start: the setups use the run token, but no file has it, or they
    bring the project."""
    setups = _setup_texts(spec)
    if not setups or fixture and "AJX_RUN_TOKEN" not in setups or not root_inside.starts_here(spec, specmod.environment_for(spec, cell)) or not (cmd := _reaches(spec, cell, workspace)):
        return ""
    if any(left.token and left.token in _text(left.root, rel) for rel in left.was) or fixture and not still_own(left.was, workspace, fixture):
        return ""
    return "".join(_own_settings(cmd, left.root, fixture or left.root, [{**(spec.get("env") or {}), **(cell.get("env") or {})}], ""))


def still_own(files, workspace, fixture):
    """ajx sees no [[setup]] that led the workspace away from what the project works with: none put the run token in a file, changed a text in
    source code, gave a name another value (a number alone is no place), or wrote a file that is no copy of the own settings or a sample."""
    root, base, pairs = os.path.realpath(workspace), os.path.realpath(fixture), {}
    for rel in _dates(base):
        if not _quiet(rel) and (not _has(LIST["dotenv"], rel) or _sample(rel) or os.path.basename(rel) in (".env", ".env.local")):
            pairs[rel] = _VALUE.findall(_text(base, rel))
    own = {pair for found in pairs.values() for pair in found if _leads(pair[1])}
    for rel, (first, *_, last) in files.items():
        code, dotenv = _has(LIST["code"], rel), _has(LIST["dotenv"], rel)
        if last and (last["token"] or code and set(last["quoted"]) != set((first or {}).get("quoted", ()))):
            return False
        if code or _quiet(rel) and not dotenv:
            continue
        was, now = _VALUE.findall(_text(base, rel)) if first else [], _VALUE.findall(_text(root, rel)) if last else []
        if first:
            lasts = dict(now)
            led = not was or any(not _NOWHERE.match(value) and (now.count((name, value)) < was.count((name, value)) or lasts[name] != dict(was)[name]) for name, value in was)
        else:
            led = dotenv and bool(now) and not own & set(now) or any(name in {each for each, _ in own} and (name, value) not in own and not _NOWHERE.match(value) for name, value in now)
        if led:
            return False
    return True


def _own_settings(cmd, root, fixture, envs, setups):
    own, files, sets = set(_settings_of(root, fixture, setups)), {}, set()
    for rel in sorted(_dates(os.path.realpath(root)) if any(envs) else own):
        differ = {name for env in envs for name in _differ(root, rel, env)}
        if names := sorted(differ | (_leading(_text(root, rel)) if rel in own else set())):
            files[rel] = names
            sets |= differ
    if not files:
        return []
    also = f" It does so though [env] sets {', '.join(sorted(sets))}, when it reads the file itself (`source`, `include`, override=True)." if sets else ""
    unless = f", unless a [[setup]] changes {'them' if len(files) > 1 else 'it'}" if setups else ""
    each = few_of([f"{_few_names(names)} in {rel}" for rel, names in files.items()])
    return [asks.first(f"[[teardown]] `{_in_short(cmd)}` runs with your project's own {few_of(list(files))}{unless}: if that leads to a database or server of yours, it works on that one.{also}"
            f"{_fixed(setups)} To keep it apart, a [[setup]] must lead each of these to a database or server of the trial, with $AJX_RUN_TOKEN in its name: {each}")]


def _few_names(names):
    return ", ".join(names[:3] + ["more"] * (len(names) > 3))


def _reaches(spec, cell, folder):
    """The first [[teardown]] command that can reach more than the attempt's own things."""
    return next((cmd["run"] for cmd in spec.get("teardown") or () if not only_its_own({**spec, "teardown": [cmd]}, cell, folder)), "")


def _differ(root, rel, env):
    """The names of env that the file gives another value. It compares names: which of the two a command takes, ajx does not know."""
    if _quiet(rel) or _has(LIST["skip"], rel):
        return []
    text = _text(root, rel)
    return sorted({name for name, value in (_GIVEN.findall(text) if any(name in text for name in env) else ()) if name in env and value != str(env[name]) and not _NOWHERE.match(value)})


def _settings_of(root, fixture, setups=""):
    """The files with settings of the person's machine that lead somewhere: a .env, a file that git leaves out by its name, one with an address that is no
    web page's. A sample only when a [[setup]] names it, as `cp .env.example .env` does."""
    root, sure, ask = os.path.realpath(root), [], []
    for rel in _dates(root):
        if _quiet(rel) or (_has(LIST["skip"], rel) or _sample(rel)) and os.path.basename(rel) not in setups or not (places := _places(_text(root, rel))):
            continue
        (sure if _has(LIST["dotenv"], rel) or any(map(_no_page, places)) else ask).append(rel)
    top, above = _repository(fixture)
    if ask and top:
        said = ask_git(top, None, "\0".join(f"{above}/{rel}\0{above}/{os.path.dirname(rel) or '.'}/" for rel in ask), "check-ignore", "--no-index", "-z", "--stdin")[0].split("\0")
        sure += [rel for rel in ask if f"{above}/{rel}" in said and f"{above}/{os.path.dirname(rel) or '.'}/" not in said]
    return sorted(sure)


def _sample(rel):
    """.env.example, database.default.yml; config/default.json is what node-config reads."""
    words = _words(rel)
    return bool(_SAMPLE & set(words)) and not words[0].startswith("default")


def _places(text):
    """The values that lead to a place out of the workspace: an address, this machine by its name, or a full path."""
    return [value for _, value in _VALUE.findall(text) if _leads(value)]


def _leading(text):
    """The names with such a value; web pages only when there is nothing else."""
    found = {name: value for name, value in _VALUE.findall(text) if _leads(value)}
    return {name for name, value in found.items() if _no_page(value)} or set(found)


def _leads(value):
    return ("://" in value or _HERE.search(value) or _PATH.match(value)) and not _INSIDE.match(value)


def _no_page(place):
    return bool(_ADDRESS.match(place) or "://" not in place and _HERE.search(place))


def _text(root, rel):
    data = _read(root, rel)
    return "" if b"\0" in data else data.decode("utf-8", "surrogateescape")


def _repository(folder):
    """The top of the repository that folder is in, "" for none, and the way from there."""
    top = folder = os.path.realpath(folder)
    while not os.path.lexists(f"{top}/.git"):
        if top == os.path.dirname(top):
            return "", ""
        top = os.path.dirname(top)
    return top, os.path.relpath(folder, top)


def stays(workspace):
    """The person says that a [[teardown]] may use it as it is."""
    try:
        return abs(os.stat(workspace).st_mtime - 981173100) < 86400   # in any time zone
    except OSError:
        return False


def own_keys(root):
    """The names that the .env of the project gives a value as long as a key. That of .env.test is made up."""
    return {name for rel in _dates(root) if os.path.basename(rel) in (".env", ".env.local") for name, value in _GIVEN.findall(_text(root, rel)) if len(value) >= 16 and re.search("[0-9]", value)}


def keys_in_files(spec, workspace, names):
    """Those of these variables that a file of the project, or one beside the trial, has by the name, whatever it does with it: no list of the ways to give
    a value is ever whole. Also openai_api_key and openai.api-key, from which libraries make the name. Tests and scripts too. No prose, no sample, no trial
    file, no reports."""
    named, past = set(), (str(spec["trial"].get("output_dir") or ""), str(spec["trial"].get("workspace_root") or ""))
    for root in (workspace, spec["task"].get("fixture_dir"), os.path.dirname(os.path.realpath(spec["path"]))):
        if not root or str(root) in past[2:]:
            continue
        files, past = _dates(str(root), past), (*past, str(root))   # what lies below another one is read there
        for rel in files:
            text = _text(str(root), rel)
            setting = _ONLY_SETTING.search(rel)
            name = rel if setting else _TEST_NAME.sub(r"\1", os.path.basename(rel))   # a script is run whatever it is called, in any language
            if not _has(LIST["code"], rel) and _has(LIST["aside"], name) or setting and _ONLY_SAMPLE.search(rel) or rel.endswith(".toml") and "[[cells]]" in text:
                continue
            folded = text.lower().replace(".", "_").replace("-", "_")   # a quick look first
            named |= {name for name in names - named if name.lower() in folded and re.search(rf"(?:^|[^_]){name.replace('_', '[._-]')}\b", text, re.A | re.I)}   # what goes before can be \n, -e or -D
    return named


def asks_again(workspace):
    """What runs in it from now on is not what the person looked at."""
    if stays(workspace):
        os.utime(workspace)


def _words(rel):
    return [word for word in re.split(r"[._-]", os.path.basename(rel)) if word]


def _made_from(rel, other):
    """Whether other calls itself the sample of rel: .env.example and example.env of .env, also in another folder, database.yml.dist of
    database.yml. For a .env another one beside it counts too, such as .env.dev."""
    words, its = set(_words(rel)), set(_words(other))
    return its - words != set() and (its - _SAMPLE != its and its - _SAMPLE <= words or its > words and os.path.dirname(rel) == os.path.dirname(other) and _has(LIST["dotenv"], rel))


def _quiet(rel):
    """Source code is written anew in right work, and no tool reads prose for its settings."""
    return _has(LIST["code"], rel) or _has(LIST["aside"], rel)


def _dates(root, past=()):
    """The small files, with what tells that one was written again. past: folders to leave out, and with them each one of ajx's own."""
    out = {}
    for folder, names, files in os.walk(root):
        rel = os.path.relpath(folder, root)
        names[:] = [name for name in names if name not in (".git", "node_modules") and not is_venv(f"{folder}/{name}") and not waysback.PAST_FILES.search(os.path.normpath(f"{rel}/{name}") + "/") and not waysback.KNOWN_CACHE.search(f"{folder}/{name}")]
        if past:
            names[:] = [name for name in names if f"{folder}/{name}" not in past and name not in (".ajx-console", ".ajx-workspaces") and not os.path.isfile(f"{folder}/{name}/matrix-plan.json")]
        for name in files:
            at = os.path.normpath(f"{rel}/{name}")
            try:
                st = os.stat(f"{folder}/{name}")
            except OSError:
                continue
            if stat.S_ISREG(st.st_mode) and st.st_size <= _BIG and not waysback.PAST_FILES.search(at):
                fresh = time.time_ns()   # the clock of files is not that fine: one that was just written is read again the next time
                out[at] = (st.st_mtime_ns, st.st_ctime_ns, st.st_size, st.st_ino, fresh if fresh - st.st_ctime_ns < 50_000_000 else 0)
    return out


def _read(root, rel):
    try:
        with open(os.path.join(root, rel), "rb") as handle:
            return handle.read(_BIG + 1)
    except OSError:
        return b""


def _mark(salt, data):
    return hashlib.sha256(salt.encode() + b"\0" + data).hexdigest()[:12]


def _told(token, salt, rel, data):
    """What the record has of a file at one moment: how often it has the token, each line that gives a name a value (all lines where none
    does) with its name, the last one of each name, the texts in quotes of source code and each line beside the same line without
    its texts, the words of other files. No comments."""
    text = "" if b"\0" in data else data.decode("utf-8", "surrogateescape")
    code, body = _has(LIST["code"], rel), _COMMENT.sub("", text)
    found = [m[0] for m in _SETTING.finditer(body)]

    def mark(part):
        return _mark(salt, re.sub(r"""[\s"'`;,]""", "", part, flags=re.A).encode("utf-8", "surrogateescape"))[:8]

    def named(line):
        return mark(line), mark(next(part for part in re.split("[=:{]", f"{line.removeprefix('export ')}\0") if part))
    return {"id": _mark(salt, data), "token": body.count(token) if token else 0, "settings": bool(found), "quoted": sorted({mark(m) for m in _QUOTED.findall(body)}) if code else [],
            "framed": {mark(line): mark(_QUOTED.sub("\0", line)) for line in body.split("\n") if line.strip()} if code else {},
            "set": dict(named(line) for line in found or body.split("\n") if line.strip()),
            "last": {name: line for line, name in (named(line) for line in found if line[0] not in " \t")},   # what stands deeper is of a block
            "words": [] if _quiet(rel) else sorted({mark(word) for word in set(re.findall(r"[\w-]{3,}", body, re.A)) if re.search("[A-Za-z]", word)})}


def only_its_own(spec, cell, workspace):
    """Each [[teardown]] can only reach what the attempt made: its command names that by the run token, by compose's project name of
    ajx, or as a thing in the folder. `down -v` deletes a volume with a name of its own too."""
    fixed = any(re.search(r"""(?ms)^["']?volumes["']?:.*?\bname["']?[ \t]*:|^["']?include["']?:""", small_text(file)) for file in root_inside.compose_in(str(workspace))) or "COMPOSE_FILE" in small_text(os.path.join(workspace, ".env"))
    ours = compose_name.NAME not in (spec.get("env") or {}) and root_inside.starts_here(spec, specmod.environment_for(spec, cell))
    box = specmod.environment_for(spec, cell) or {}
    closed = box.get("backend") == "container" and box.get("network") == "none"   # what runs in it reaches the workspace and copies, nothing else
    for cmd in spec.get("teardown") or ():
        for part in () if closed and cmd.get("location") != "host" else re.split(r"&&|;|\n", re.sub(_QUIET, "", cmd["run"])):
            part = " ".join(part.split())
            if part and (not _has(LIST["own_only"], part) or part.startswith("docker") and "compose" in part and (not ours or _has(r" (?:-v|--volumes)\b", part) and (fixed or " -f " in part))):
                return False
    return True


def check_reaches(spec, cell, workspace, check):
    """A check can do more than read, and more than to the attempt's own: then it waits like a [[teardown]] when the workspace is not as the
    [[setup]] commands left it."""
    if check["type"] != "shell":
        return False
    run = check["run"]
    if ">" not in re.sub(_QUIET, "", run) and not any(part.words and (part.words[0] not in specmod._SAME_ON_BOTH_SIDES or part.words[0] in ("curl", "wget")) for part in erroroutput.command_parts(run)):
        return False
    return not only_its_own({**spec, "teardown": [{"run": run, "location": check.get("location") or "host"}]}, cell, workspace)


def few_of(files):
    """Names the files, the first three when they are many."""
    return " and ".join([*files[:3], f"{len(files) - 3} more files"] if len(files) > 4 else files)
