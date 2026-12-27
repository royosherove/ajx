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

    top = fixture if fixture and os.path.isdir(fixture) else root
    while not os.path.lexists(f"{top}/.git") and top != os.path.dirname(top):
        top = os.path.dirname(top)
    above = os.path.relpath(fixture, top) if fixture and os.path.isdir(fixture) else os.path.relpath(root, top)

    def git(rel, *args):   # whether the person's git says something of it
        return os.path.lexists(f"{top}/.git") and ask_git(top, None, "", *args, "--", os.path.normpath(f"{above}/{rel}") + "/" * rel.endswith("/"))[0] != ""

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


def env_beside(spec, plan):
    """The one warning about a name that [env] sets and a file of the workspace gives another value, none for nothing. It compares names: which
    of the two a command takes, ajx does not know. Not when a [[setup]] names the file, and not when no [[teardown]] can go there."""
    fixture, ours, files = os.path.realpath(spec["task"].get("fixture_dir") or "."), {}, {}
    for cell, _ in plan:
        if root_inside.starts_here(spec, specmod.environment_for(spec, cell)) and not only_its_own(spec, cell, fixture):
            ours |= {**(spec.get("env") or {}), **(cell.get("env") or {})}
    setups = "\n".join(cmd.get("run") or "" for cmd in spec["setup"])
    for rel in sorted(_dates(fixture)) if ours and spec["task"].get("fixture_dir") else ():
        if _quiet(rel) or _has(LIST["skip"], rel) or os.path.basename(rel) in setups:
            continue
        text = _read(fixture, rel).decode("utf-8", "surrogateescape")
        given = re.findall(_GIVEN, text) if any(name in text for name in ours) else ()
        if names := {name for name, value in given if name in ours and value != str(ours[name]) and not re.match(_NOWHERE, value)}:
            files[rel] = sorted(names)
    if not files:
        return []
    first, names = next(iter(files)), sorted({name for of in files.values() for name in of})
    return [asks.first(f"{', '.join(names)}: [env] gives another value than {few_of(list(files))}. A command that reads the file itself (`source`, `include`, override=True) goes where the file says, "
                       f"and the [[teardown]] can then delete what is yours there. To avoid that, write it into the file in a first [[setup]] of its own: run = '''printf '\\n%s\\n' \"{files[first][0]}=${files[first][0]}\" >> {shlex.quote(first)}'''")]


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
