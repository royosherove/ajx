"""When a [[teardown]] asks first. It works on whatever the workspace leads to, and that can be the person's own database. ajx does
not look for addresses: no list of them is ever whole. It asks when the workspace is not as the [[setup]] commands left it, in a
file that they set apart, or when not all of them ended well. (Go: internal/spec/unrun_setup.go.)"""

import hashlib
import os
import re
import shlex
import stat
import time

from . import asks, compose_name, root_inside, spec as specmod, waysback
from .owncopy import ask_git, is_venv, small_text
from .real_things import LIST, _has

STAYS = "touch -t 0102030405"   # what the person types for a workspace that a teardown may use as it is: a date that nothing else gives a folder
_BIG = 1 << 20
_QUIET = r"[ \t]*(?:\|\|[ \t]*(?:true|:)|\d?>+[ \t]*/dev/null|2>&1)"
# A line that gives a name a value (NAME=value, name: value, "name": value, name "x" {), and a text in quotes.
_SETTING = re.compile(r"""^[ \t{,-]*(?:export )?["']?[A-Za-z][\w.\[\]-]*["']?[ \t]*(?:=>|[?:+]?=|:)[ \t]*[^\s=].*|^[ \t]*\w+(?:[ \t]+"[^"\n]*")*[ \t]*\{.*""", re.A | re.M)
_GIVEN = re.compile(r"""^[ \t]*(?:export[ \t]+)?(\w+)[ \t]*:?=[ \t]*["']?([^"'\s]+)""", re.A | re.M)
_VALUE = re.compile(r"""^[ \t]*(?:export[ \t]+)?["']?([\w.-]+)["']?[ \t]*(?::=|=|:)[ \t]*["']?([^"'\s]+)""", re.A | re.M)
_ADDRESS = re.compile(r"(?!https?:)[\w.+-]+:(?:[\w.+-]+:)*//\S", re.A | re.I)
_PATH = re.compile(r"(?:file:)?~?/\S*\w", re.A)
_INSIDE = re.compile(r"\w*sqlite[\w+]*://(?:/?[^/\s]|$)", re.A)   # a file beside the settings
_NOWHERE = re.compile(r"[$`]|(?:\d+|true|false)\Z", re.A)   # not a place that a command goes to
_QUOTED = re.compile(r""""[^"\n]*"|'[^'\n]*'|`[^`\n]*`""")


class Left:
    """How the [[setup]] commands leave the files of a workspace. Only marks are kept, short and with a salt: they tell no value."""

    def __init__(self, workspace, fixture, token):
        self.root, self.fixture, self.token, self.was = os.path.realpath(workspace), fixture, token, {}
        self.dates, self.ids = _dates(self.root), {}
        for rel in self.dates:
            self.ids[rel] = _mark(token, _read(self.root, rel))

    def after(self):
        """One more [[setup]] ended well."""
        now = _dates(self.root)
        began = not self.dates   # it brings the project: only what has the token was put there for the attempt
        for rel in {*now, *self.dates}:
            if now.get(rel) == self.dates.get(rel):
                continue
            data = _read(self.root, rel) if rel in now else None
            mark = data is not None and _mark(self.token, data)
            if mark == self.ids.get(rel, False):
                continue
            told = data is not None and _told(self.token, rel, data)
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
        return _told(self.token, rel, data) if _mark(self.token, data) == self.ids[rel] else {"id": self.ids[rel]}

    def record(self):
        return {"files": self.was, "names": sorted(rel for rel in self.ids if not _quiet(rel))}


def changed(left, workspace, fixture, token):
    """What is not as the [[setup]] commands left it: for each such file what is different, in words without a value."""
    root, fixture, out = os.path.realpath(workspace), fixture and os.path.realpath(fixture), {}
    names, files = set(left["names"]), left["files"]
    now = _dates(root)

    top, above = _repository(fixture if fixture and os.path.isdir(fixture) else root)

    def git(rel, *args):   # whether the person's git says something of it
        return top != "" and ask_git(top, None, "", *args, "--", os.path.normpath(f"{above}/{rel}") + "/" * rel.endswith("/"))[0] != ""

    def ignored(rel):
        return git(rel, "check-ignore", "--no-index")

    def built(rel):   # it is in a folder that git leaves out: a build makes it again
        folder = os.path.dirname(rel)
        return folder != "" and ignored(folder + "/")

    def settings(rel):
        return set(_told(token, rel, _read(root, rel))["set"])
    for rel in sorted({*files, *(rel for rel in now if rel not in names and not _quiet(rel))}):
        states = files.get(rel) or [False]
        was, had = states[-1], [state for state in states[:-1] if state and state["id"] != (states[-1] or {}).get("id")]
        data = _read(root, rel) if rel in now else None
        if data is None and not was or data is not None and was and _mark(token, data) == was["id"]:
            continue
        quiet, new = _quiet(rel), data is not None and _told(token, rel, data)
        if was and was["token"] and not (new and new["token"]):
            out[rel] = "is gone" if not new else "has no more what a [[setup]] had put in"
        elif not new:
            if was["settings"] and (not quiet or _has(LIST["code"], rel) and ignored(rel)) and not built(rel):
                out[rel] = "is gone"
        elif new["token"] or _has(LIST["skip"], rel):
            pass
        elif back := next((state for state in had if state["id"] == new["id"]), None):
            if not was and not quiet and not built(rel):
                out[rel] = "is back, though a [[setup]] had removed it"
            elif was and ("set" not in back or set(new["quoted"]) - set(was["quoted"]) or not quiet and set(new["set"]) != set(was["set"])):
                out[rel] = "is as it was before a [[setup]] changed it"
        elif not quiet and (was or not built(rel)):
            mine, its = set(was["set"]) if was else set(), set(new["set"])
            if ({mark for state in had for mark in state.get("set", ())} - mine) & its:
                out[rel] = "has a line again that a [[setup]] had taken out"
            elif mine and not mine & its and not had and git(rel, "--literal-pathspecs", "log", "--all", "--reflog", "-1", "--format=%H", "--no-show-signature"):
                out[rel] = "has nothing left of what a [[setup]] had put there, and your git has an older one"
            elif not was or mine - its:
                sample = next((other for other in sorted(names - {rel}) if other in now and _made_from(rel, other) and settings(other) & (its - mine)), None)
                if sample:
                    out[rel] = f"has lines of {sample} that no [[setup]] had put there"
    return [f"{rel} {what}" for rel, what in out.items()]


def own_settings(spec, plan):
    """The one warning before the start: a [[teardown]] that can reach more than the attempt's own runs with a settings file of the
    project. When there are [[setup]] commands only they can tell whether they change it (see own_settings_left), but for a file that
    gives a name of [env] another value and that none of them names."""
    fixture, cmd, env = spec["task"].get("fixture_dir"), "", {}
    for cell, _ in plan if fixture else ():
        if root_inside.starts_here(spec, specmod.environment_for(spec, cell)) and (found := _reaches(spec, cell, fixture)):
            cmd = cmd or found
            env |= {**(spec.get("env") or {}), **(cell.get("env") or {})}
    if not cmd:
        return []
    setups, files, differ = "\n".join(one.get("run") or "" for one in spec["setup"]), _settings_of(fixture, fixture), {}
    for rel in _dates(os.path.realpath(fixture)) if env else ():
        if names := _differ(fixture, rel, env):
            if os.path.basename(rel) not in setups:
                differ[rel] = names
    return _own_settings(cmd, sorted({*([] if spec["setup"] else files), *differ}), differ)


def own_settings_left(spec, cell, left, workspace, fixture):
    """The same after the last [[setup]], for the files that were not told before: "" when one of them put settings of the attempt somewhere."""
    if not spec["setup"] or not root_inside.starts_here(spec, specmod.environment_for(spec, cell)) or not (cmd := _reaches(spec, cell, workspace)):
        return ""
    root = os.path.realpath(workspace)
    if any((text := _text(root, rel)) and (left.token and left.token in text or not _quiet(rel) and _places(text)) for rel in left.was):
        return ""
    env, setups = {**(spec.get("env") or {}), **(cell.get("env") or {})}, "\n".join(one.get("run") or "" for one in spec["setup"])
    files = [rel for rel in _settings_of(root, fixture or root) if rel not in left.was and (os.path.basename(rel) in setups or not _differ(root, rel, env))]
    return "".join(_own_settings(cmd, files, {}))


def _own_settings(cmd, files, differ):
    if not files:
        return []
    first = next((rel for rel in files if rel in differ), "")
    also = f" It does so though [env] sets {', '.join(sorted({name for names in differ.values() for name in names}))}, when it reads the file itself (`source`, `include`, override=True)." if differ else ""
    cure = f": run = '''printf '\\n%s\\n' \"{differ[first][0]}=${differ[first][0]}\" >> {shlex.quote(first)}'''" if first else ""
    return [asks.first(f"[[teardown]] `{' '.join(cmd.split())[:80]}` runs with your project's own {few_of(files)}: if that leads to a database or server of yours, it works on that one.{also} "
            f"To keep it apart, add a [[setup]] that puts the trial's own settings there{cure}")]


def _reaches(spec, cell, folder):
    """The first [[teardown]] command that can reach more than the attempt's own things."""
    return next((cmd["run"] for cmd in spec.get("teardown") or () if not only_its_own({**spec, "teardown": [cmd]}, cell, folder)), "")


def _differ(root, rel, env):
    """The names of env that the file gives another value. It compares names: which of the two a command takes, ajx does not know."""
    if _quiet(rel) or _has(LIST["skip"], rel):
        return []
    text = _text(root, rel)
    return sorted({name for name, value in (_GIVEN.findall(text) if any(name in text for name in env) else ()) if name in env and value != str(env[name]) and not _NOWHERE.match(value)})


def _settings_of(root, fixture):
    """The files with settings of the person's machine that lead somewhere: a .env, a file that git leaves out by its name, one with an address that is no web page's."""
    root, sure, ask = os.path.realpath(root), [], []
    for rel in _dates(root):
        if _quiet(rel) or _has(LIST["skip"], rel) or not (places := _places(_text(root, rel))):
            continue
        (sure if _has(LIST["dotenv"], rel) or any(_ADDRESS.match(place) for place in places) else ask).append(rel)
    top, above = _repository(fixture)
    if ask and top:
        said = ask_git(top, None, "\0".join(f"{above}/{rel}\0{above}/{os.path.dirname(rel) or '.'}/" for rel in ask), "check-ignore", "--no-index", "-z", "--stdin")[0].split("\0")
        sure += [rel for rel in ask if f"{above}/{rel}" in said and f"{above}/{os.path.dirname(rel) or '.'}/" not in said]
    return sorted(sure)


def _places(text):
    """The values that lead to a place out of the workspace: an address or a full path."""
    return [value for _, value in _VALUE.findall(text) if ("://" in value or _PATH.match(value)) and not _INSIDE.match(value)]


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


def asks_again(workspace):
    """What runs in it from now on is not what the person looked at."""
    if stays(workspace):
        os.utime(workspace)


def _made_from(rel, other):
    """Whether other can be the sample of rel, by its name: .env.example of .env, database.yml.dist of database.yml."""
    words = [[word for word in re.split(r"[._-]", os.path.basename(name)) if word] for name in (rel, other)]
    return (os.path.dirname(rel) == os.path.dirname(other) and words[0][:1] == words[1][:1]
            and (_has(LIST["skip"], other) or set(words[0]) < set(words[1])))


def _quiet(rel):
    """Source code is written anew in right work, and no tool reads prose for its settings."""
    return _has(LIST["code"], rel) or _has(LIST["aside"], rel)


def _dates(root):
    """The small files, with what tells that one was written again."""
    out = {}
    for folder, names, files in os.walk(root):
        rel = os.path.relpath(folder, root)
        names[:] = [name for name in names if name not in (".git", "node_modules") and not is_venv(f"{folder}/{name}") and not waysback.PAST_FILES.search(os.path.normpath(f"{rel}/{name}") + "/") and not waysback.KNOWN_CACHE.search(f"{folder}/{name}")]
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


def _told(salt, rel, data):
    text = "" if b"\0" in data else data.decode("utf-8", "surrogateescape")
    found = [m[0] for m in _SETTING.finditer(text)]
    marks = lambda these: sorted({_mark(salt, re.sub(r"""[\s"'`;,]""", "", one, flags=re.A).encode("utf-8", "surrogateescape"))[:8] for one in these if one.strip()})
    return {"id": _mark(salt, data), "token": bool(salt) and salt in text, "set": marks(found or text.split("\n")), "settings": bool(found), "quoted": marks(_QUOTED.findall(text)) if _has(LIST["code"], rel) else []}


def only_its_own(spec, cell, workspace):
    """Each [[teardown]] can only reach what the attempt made: its command names that by the run token, by compose's project name of
    ajx, or as a thing in the folder. `down -v` deletes a volume with a name of its own too."""
    fixed = any(re.search(r"""(?ms)^["']?volumes["']?:.*?\bname["']?[ \t]*:|^["']?include["']?:""", small_text(file)) for file in root_inside.compose_in(str(workspace))) or "COMPOSE_FILE" in small_text(os.path.join(workspace, ".env"))
    ours = compose_name.NAME not in (spec.get("env") or {}) and root_inside.starts_here(spec, specmod.environment_for(spec, cell))
    for cmd in spec.get("teardown") or ():
        for part in re.split(r"&&|;|\n", re.sub(_QUIET, "", cmd["run"])):
            part = " ".join(part.split())
            if part and (not _has(LIST["own_only"], part) or part.startswith("docker") and "compose" in part and (not ours or _has(r" (?:-v|--volumes)\b", part) and (fixed or " -f " in part))):
                return False
    return True


def few_of(files):
    """Names the files, the first three when they are many."""
    return " and ".join([*files[:3], f"{len(files) - 3} more files"] if len(files) > 4 else files)
