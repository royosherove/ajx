"""What the workspace holds can lead a [[teardown]] to the person's own servers or data: an address in a .env, a note of servers.
A [[setup]] can take that out, in more ways than its text can tell. So before the first command ajx writes down what leads there.
Until every [[setup]] ended well, no teardown starts while any of it is still in its file. After that, only when something that a
[[setup]] had taken out is back. A file with the date that says it may stay (STAYS) holds nothing.
All of it stands in the attempt's own record: what the person edits, moves or removes later changes nothing.
(Go: internal/spec/unrun_setup.go.)"""
import hashlib
import os
import re
import shlex
from datetime import datetime, timedelta, timezone
from functools import cached_property

from . import compose_name, local_things, root_inside, spec as specmod, util, waysback
from .owncopy import ask_git, servers_in, small_text, working_in
from .real_things import LIST, _has

_TERRAFORM = r"\.(?:tf|tofu)(?:\.json)?\Z"
_OVERRIDE = r"^(?:\w*_)?override\.(?:tf|tofu)(?:\.json)?\Z"
_BACKEND = r'(?m)^[^#/\n]*(?:\bbackend\b|(?:^|[{\s])cloud\s*\{|"cloud"\s*:)'
_LOCAL = r"^(?i:localhost|127\.[\d.]+|0\.0\.0\.0|\[?::1\]?|host\.docker\.internal)\Z"
_QUIET = r"[ \t]*(?:\|\|[ \t]*(?:true|:)|[0-9]?>+[ \t]*/dev/null|2>&1)"

# Python tries a pattern anew from each place, so a word of a megabyte takes hours. These say the same with one try for each word.
_NAMES, _ENV_HOST = (re.compile(re.sub(r"\\w\*(\(\?:[A-Za-z|]+\)|HOST)", r"(?>\\w*?\1)", LIST[key]), re.A) for key in ("names", "env_host"))
_SECRET = re.compile(re.sub(r"(\(\?:[a-z|]+\))\\w\*", r"(?<!\\w)(?>(\\w*?)\1)\\w*", LIST["secret_value"], count=1), re.A)
_USER_INFO = re.compile(r"(?i)//[^/\s@]*@|(?<!\w)(?>(\w*?)pass)\w*=[^&\s\"';]*", re.A)

_MOST_MARKS = 20000   # a file of more hosts and names of databases than this gets one mark for each further host, not one for each of its names

STAYS = "touch -t 0102030405"   # what the person types for a file that may stay as it is: a date that nothing else gives a file


def leads(spec, cell, known, start, at, salt):
    """Adds to known the files below at, a workspace, that lead there: each with marks of what does (short and with a salt: they
    tell no value). sample: a tool does not read it, but a [[setup]] can make a file from it."""
    look, out = _Leading(spec, cell, start, at, salt), list(known)
    have, quiet = {one["file"]: one for one in known}, _LED_NOWHERE.setdefault((at, salt), {})

    def seen(path, rel):
        if waysback.PAST_FILES.search(rel) or not os.path.exists(path):
            return
        st = os.stat(path)
        if quiet.get(rel) == (st.st_mtime_ns, st.st_size):
            return
        if rel in have:
            if not have[rel]["marks"] and not start["ended"]:   # a [[setup]] put it there
                have[rel].update(marks=look.marks(path, rel), all=look.marks(path, rel, True))
            return
        sample = _has(LIST["skip"], rel) and not local_things._STACK.search(rel)
        marks, server = look.marks(path, rel), not sample and servers_in(path, rel, look.working) > 0
        if marks or server or not sample and _has(LIST["dotenv"], rel):   # git can bring an older .env
            out.append({"text": look.text(path), "file": rel, "marks": marks, "server": server, "sample": sample, "all": look.marks(path, rel, True), "at": _wrote(path)})
            if start.get("later"):   # a [[setup]] made it
                out[-1].update(gone=_wrote(path, 1), left=out[-1]["all"])
        else:
            quiet[rel] = (st.st_mtime_ns, st.st_size)
    look.ways.seen = seen
    look.ways.inner = lambda rel: not os.path.isdir(os.path.join(look.ways.root, rel))   # what a link to a folder leads to is looked at in its place
    look.ways.leave_out = lambda folder, names: [name for name in names if waysback.PAST_FILES.search(os.path.relpath(f"{folder}/{name}", look.ways.root) + "/") or waysback.KNOWN_CACHE.search(f"{folder}/{name}")]
    look.ways.walk()
    if start["ended"]:
        _LED_NOWHERE.pop((at, salt), None)
    return out


_LED_NOWHERE = {}   # for each attempt of this process, the files that led nowhere, with their time and size: only what a [[setup]] changed since is read again


def leads_from(fixture):
    """What the look at them needs of the starting files: the folder, and the person's processes that work there."""
    return {"from": fixture, "working": sorted(working_in(os.path.realpath(fixture))) if fixture else [], "files": [], "ended": False}


def leads_after(spec, cell, noted, workspace, salt):
    """Goes over them when one more [[setup]] ended well. Of a file that was changed: lost are the marks that are out of it, left what
    it holds now, gone is since when."""
    noted["later"] = True
    look = _Leading(spec, cell, noted, workspace, salt)
    for one in noted["files"]:
        path = os.path.join(look.ways.root, one["file"])
        now = look.marks(path, one["file"], True)
        missing = [mark for mark in one["all"] if mark not in now]
        if one["server"] and not servers_in(path, one["file"], look.working):
            one["stopped"] = True
        one["removed"] = not os.path.isfile(path)
        one["overridden"] = len(missing) < len(one["all"]) and look.overridden(one["file"], noted["files"])
        if missing or one["removed"] or one["at"] != _wrote(path) or one["text"] != look.text(path):
            one.update(gone=_wrote(path, 1), lost=missing, left=now, left_text=look.text(path),
                       commit=not missing and look.ways.root != look.ways.fixture and _came_back(look.ways, path, 0))   # it took another of the person's, and cured nothing


def _wrote(path, after=0):
    """When the file was written, and so many milliseconds. One that is gone: a second ago, for the clock of files is not that fine."""
    at = datetime.fromtimestamp(os.stat(path).st_mtime, timezone.utc) + timedelta(milliseconds=after) if os.path.isfile(path) else datetime.now(timezone.utc) - timedelta(seconds=1)
    return at.isoformat(timespec="milliseconds").replace("+00:00", "Z")


def still_leads(spec, cell, noted, workspace, salt):
    """Those of them that hold a teardown now."""
    if _only_its_own(spec, cell, workspace):
        return []
    look, out = _Leading(spec, cell, noted, workspace, salt), []
    first = {mark for one in noted["files"] for mark in one["marks"]}   # a [[setup]] can carry an address to another file
    samples = {mark for one in noted["files"] if one["sample"] for mark in one["marks"]}
    yours_is_there = look.ways.fixture != look.ways.root and os.path.isdir(look.ways.fixture)
    for one in noted["files"]:
        rel, path = one["file"], os.path.join(look.ways.root, one["file"])
        if one["sample"] or not os.path.exists(path) or abs(os.stat(path).st_mtime - 981173100) < 86400:   # in any time zone
            continue
        now, server = set(look.marks(path, rel, True)), one["server"] and servers_in(path, rel, look.working) > 0
        holds = (server or bool(now & first) and not look.overridden(rel, noted["files"])
                 or not noted["ended"] and yours_is_there and now - set(one["all"]) and _came_back(look.ways, path, 0))   # another commit of the person's
        if noted["ended"]:
            gone, lost, left, older = one.get("gone") and int(util.parse_ts(one["gone"]).timestamp() * 1e9), one.get("lost") or (), set(one.get("left") or ()), noted.get("older")
            if older and gone and os.stat(path).st_mtime_ns > gone:
                lost = one["marks"]
            if one.get("removed") and _has(LIST["code"], rel):   # a build, or the worker, made it again
                now = set()
            named = {mark for mark in now if not mark.endswith("?")}
            # Source code is written anew in right work, and so is what a build makes: there only the very bytes of the person's git tell.
            again = named & set(lost) and (not yours_is_there or not older and not _has(LIST["code"], rel) and (not one.get("removed") or _came_back(look.ways, path, 0, False)))
            holds = (server and one.get("stopped") or one.get("overridden") and holds or again
                     or gone and left and (named - left) & samples   # from an example, over what a [[setup]] had left
                     or gone and now - left and yours_is_there and _came_back(look.ways, path, gone if older else 0)
                     # As it began, though a [[setup]] had changed it, in what no mark tells.
                     or gone and not older and now and not look.overridden(rel, noted["files"]) and not one.get("commit") and one.get("left_text") != one["text"] == look.text(path) and (not yours_is_there or _came_back(look.ways, path, 0)))
        if holds:
            out.append(one)
    return out


class _Leading:
    def __init__(self, spec, cell, start, at, salt):
        self.ways = waysback._WaysBack(start["from"] or str(at), os.path.realpath(at), True, lambda folder, names: (), "")
        self.own, self.salt, self.working = specmod.worker_env(spec, cell, specmod.auth_for(spec, cell)), salt, {}   # what the trial sets
        self.cleans = "\n".join(cmd["run"] for cmd in spec.get("teardown") or ())
        if self.ways.root != self.ways.fixture:
            alive = {pid: pid for pid in start["working"] if isinstance(pid, int) and pid > 1 and _alive(pid)}   # the folder can be gone, or have another name
            its = working_in(self.ways.root)
            self.working = {pid: one for pid, one in (working_in(self.ways.fixture) | alive).items() if pid not in its}

    def overridden(self, rel, noted):
        """A file beside this Terraform file gives it another backend, and that is not the person's."""
        folder = os.path.dirname(os.path.join(self.ways.root, rel))
        if not _has(_TERRAFORM, rel) or _has(_OVERRIDE, os.path.basename(rel)) or not os.path.isdir(folder):
            return False
        beside = [f"{folder}/{name}" for name in os.listdir(folder) if _has(_OVERRIDE, name)]
        return any(_has(_BACKEND, small_text(file)) and not any(
            os.path.join(self.ways.root, other["file"]) == file and set(self.marks(file, other["file"])) & set(other["marks"]) for other in noted) for file in beside)

    def marks(self, path, rel, whole=False):
        """whole asks for those of a host alone or with its port too. The first count only where no name of a database stands beside it,
        the others only for what a [[setup]] took out."""
        return list(dict.fromkeys(self.mark(part) for part in self.parts(path, rel, whole) if not (self.salt and self.salt in part or "AJX_RUN_TOKEN" in part)))   # those are the attempt's own

    def mark(self, part):
        """A short sign of a part: without a password, for that could be guessed from it."""
        words = [word for word in re.split(r"[ \t\r\n\v\f]+", _USER_INFO.sub(r"\1//", part)) if word]
        return hashlib.sha256(f"{self.salt}\0{' '.join(words)}".encode("utf-8", "surrogateescape")).hexdigest()[:8] + "?" * (part[0] == "~")   # no name of a database: many have the same

    def text(self, path):
        """A mark of the whole file, but for secrets and the port of an app."""
        return self.mark("text" + re.sub(LIST["idle_line"], "", _SECRET.sub(r"\1", small_text(path)), flags=re.A))

    def parts(self, path, rel, whole):
        """The texts of what leads to the person's things in this file."""
        if head := waysback._database_head(path):
            place = self.ways.artifacts(head + os.fsencode(small_text(f"{path}-wal")))
            return [place] if place else []
        text, out = small_text(path), []
        if local_things._STACK.search(rel):
            name = local_things.supabase_id(text)
            return [name] if name and not name.startswith("env(") else []
        for f in LIST["files"]:
            if _has(f["name"], rel) and (held := re.search(f["holds"], text, re.A)) and held[0]:
                part = held[0]
                if f"/{rel}".endswith("/.terraform/terraform.tfstate"):   # what `terraform init` wrote, and the workspace
                    config = re.search(r'"config":[ \t\n\r]*\{(?:[^{}]|\{(?:[^{}]|\{[^{}]*\})*\})*\}', text)
                    part = (config[0] if config else "") + small_text(f"{os.path.dirname(path)}/environment")
                elif f["what"] != "Terraform backend":
                    lineage = re.search(r'"lineage":[ \t\n\r]*"[^"]+"', text)   # each new Terraform state has its own
                    part = lineage[0] if lineage else text
                else:
                    part = _plain(_block(text[held.start():]))
                out.append(part)
        return out + self.stores(text, rel, whole)

    def stores(self, text, rel, whole):
        """The data stores of the person's that the text has an address of: on this machine, or on another that is no example.
        Not: one that code puts together from pieces, and one that only its port tells (http://localhost:9200 with no word of a store beside it)."""
        if len(text) > 1 << 20 or "\0" in text or _has(LIST["aside"], rel):
            return []
        code, out, small = _has(LIST["code"], rel), [], _lower(text)
        own = {} if os.path.basename(rel) in self.cleans else self.own   # the teardown reads it itself

        def each(key):   # each find, and its line
            begins = set()
            for word in LIST["words"][key.removeprefix("store_")]:
                at = small.find(word)
                while at >= 0:
                    begins.add(text.rfind("\n", 0, at) + 1)
                    end = text.find("\n", at)
                    at = small.find(word, end) if end >= 0 else -1
            for begin in sorted(begins):
                line = text[begin:_line_end(text, begin)]
                found = list(_urls(line) if key == "store_url" else re.finditer(LIST[key], line, re.A))
                if not found or line.lstrip(" \t").startswith(("#", "//", "*", "/*", "--", "<!--")):
                    continue
                given = re.search(LIST["assignment"], line, re.A)
                given = given and given[1].upper() == given[1] and given[1]
                if not (given and own.get(given)):
                    on, note = _Line(text, begin, line, given, of_file), line.find(" #", len(line) - len(line.lstrip(" \t")))
                    for m in found:
                        on.first.setdefault(m[0], m.start())
                    yield from ((m, on) for m in found if note < 0 or note + 2 > m.start())
        of_file = _Line(text, 0, text, "", None)

        def add(key, host, on):   # the host with each name of a database, so that one more name in the file changes no other mark, and an address in parts has the mark of a whole one
            if (key, host) in on.had:   # once for each host of a line: a file can hold thousands on one
                return
            on.had.add((key, host))
            names = on.names if len(out) + len(on.names) <= _MOST_MARKS else []
            if whole or not names:
                out.append(f"~{key}@{host}")
            out.extend(f"{_lower(host)}/{name}" for name in names)
            if whole and len(out) + len(on.ports) <= _MOST_MARKS:   # a [[setup]] can change only the port
                out.extend(f"~{host}|{_plain(port)}" for port in on.ports)
        for m, on in each("store_url"):
            rest = m[2] or m[3] or m[4] or ""
            rest = rest[rest.split("/", 1)[0].rfind("@") + 1:]
            host = re.match(r"\[[^\]]*\]|[\w.-]*", rest, re.A)[0]
            if m[1] and _has(LIST["no_store"], m[1]) or not _yours(host) and (host or not re.match(r"/\w|:\d", rest, re.A)) or m[1] and not _has(_LOCAL, host) and not _has(LIST["store_scheme"], m[1]):   # postgres:///shop
                continue
            place, _, params = rest[len(host):].partition("?")
            place = "&".join([_same_host(host) + re.sub(r"\A:(?:5432|3306|27017|6379|1433|5672)\b", "", place).rstrip("/}),;"), *(param for param in params.split("&") if _has(LIST["store_param"], param))])
            if not re.search("[/&;]", place) or re.search("[${%]", rest):
                add("", place, on)
            else:
                out.append(_lower(place))
        for m, on in each("store_engine"):
            if not on.far_host:   # then it is this machine
                add("django", "localhost", on)
        out += ["localhost/" + _plain(m[1]) for m, on in each("store_dbname") if "host=" not in on.text]
        for m, _ in each("store_file"):
            place = m[1] or m[2]
            if not waysback._inside(os.path.normpath(place), self.ways.root) and (m[1] or os.path.isfile(place)):
                out.append(place)
        for m, on in each("store_host"):
            if (_yours(m[2]) or m[2][0] in "(./" or "\\" in m[2]) and not (code and not m[1] and not on.given and _has(r"^[\w-]*[A-Za-z][\w-]*(?:\.[\w-]+)+\Z", m[2]) and not _has(_LOCAL, m[2])) and on.far_store:   # config.db.host in code
                at = begin = on.first[m[0]]
                while begin and re.match(r"\w", on.text[begin - 1], re.A):
                    begin -= 1
                add(_plain(on.text[begin:at] + re.match(r"[\w.-]*", m[0], re.A)[0]), _same_host(m[2]), on)
        for m, on in each("store_http"):
            if (on.given or _has(_LOCAL, m[1]) or m[1].endswith(".supabase.co")) and _yours(m[1]) and on.store:
                out.append(_same_host(m[1]) + m[0].split(m[1], 1)[1])
        for m, _ in each("store_name"):
            if not (code and not m[1]) and of_file.named and "/" not in m[2] and not m[2].endswith(".sqlite3"):
                out.append(_plain(m[0]))
        if _has(LIST["dotenv"], rel) and not _ENV_HOST.search(text):
            out += [_plain(m[0]) for m in re.finditer(LIST["env_name"], text, re.A) if not own.get(re.search(LIST["assignment"], m[0], re.A)[1])]
        return out


class _Line:
    """A line with an address, and what stands around it, each looked for once, when it is first asked: the line can be the whole file."""

    def __init__(self, file, begin, text, given, of_file):
        self.file, self.begin, self.text, self.given, self.of_file = file, begin, text, given, of_file   # given: NAME=value of a shell or a .env
        self.had, self.first = set(), {}   # first: where each find stands first

    store = cached_property(lambda self: _has(LIST["store"], self.text))   # the line has a word of a store
    far_store = cached_property(lambda self: _has(LIST["store"], self.around(True)))
    far_host = cached_property(lambda self: _has(LIST["engine_host"], self.around(True)))
    named = cached_property(lambda self: _has(LIST["store_named"], self.text))

    @cached_property
    def names(self):
        return self.of_file.names if self.given else list(dict.fromkeys(_plain(m[1]) for m in _NAMES.finditer(self.around(False)) if not _has(LIST["not_name"], m[0])))

    @cached_property
    def ports(self):
        return self.of_file.store_ports if self.given else [m[0] for m in re.finditer(LIST["ports"], self.around(False), re.A)]

    @cached_property
    def store_ports(self):
        return [port for port in self.ports if _has(LIST["store"], port)]

    def around(self, far):   # the lines around it, but not for NAME=value; if not far, only those of its own block
        text, begin, end = self.file, self.begin, self.begin + len(self.text)
        deep = len(self.text) - len(self.text.lstrip(" \t"))

        def in_block(line):
            return far or line.strip() and len(line) - len(line.lstrip(" \t")) >= deep and line[0] != "["
        for _ in range(0 if self.given or not self.of_file else 8):
            if begin and in_block(text[(up := text.rfind("\n", 0, begin - 1) + 1):begin - 1]):
                begin = up
            if end + 1 < len(text) and in_block(text[end + 1:(down := _line_end(text, end + 1))]):
                end = down
        return text[begin:end]


def _line_end(text, at):
    end = text.find("\n", at)
    return len(text) if end < 0 else end


def _urls(line):
    """What finditer finds of store_url. It looks back from each ://, for a word of a megabyte has a million places where a scheme can begin."""
    begins = {len(line) - m.end() for m in re.finditer(r"(?i)//:(?:[\w+.-]+\+)?[a-z0-9.-]*[a-z]\b", line[::-1], re.A)}
    begins.update(m.start() for m in re.finditer(r"(?i)\b(?:tcp\(|jdbc:oracle:)", line, re.A))
    url, end = re.compile(LIST["store_url"], re.A), 0
    for begin in sorted(begins):
        if begin >= end and (m := url.match(line, begin)):
            end = m.end()
            yield m


def _block(text):
    """The text up to the end of its first { }."""
    deep = 0
    for m in re.finditer("[{}]", text):
        deep += 1 if m[0] == "{" else -1
        if deep <= 0:
            return text[:m.end()]
    return text


def _plain(text):
    """A name with its value, however it is written."""
    text = re.sub(r"""[ \t\r\n"'`]""", "", _lower(text))
    return re.sub("=>|:=|:", "=", text).translate(dict.fromkeys(map(ord, "{(,;")))


def _lower(text):
    small = text.lower()   # each letter at its place
    return small if text.isascii() else "".join(char.lower() if char.isascii() else char for char in text)


def _same_host(host):
    return "localhost" if _has(_LOCAL, host) else _lower(host)


def _yours(host):
    """The host is this machine, or another by its full name that is no example."""
    return _has(_LOCAL, host) or host.count(":") > 1 or _has(r"^[\w-]+(?:\.[\w-]+)+\Z", host) and not _has(LIST["here"], host)


def _alive(pid):
    try:
        os.kill(pid, 0)
    except OSError:
        return False
    return True


def _came_back(look, path, ended, whole=True):
    """The file was written after that time, and the person's git has these bytes for it, in the index, a commit, a branch or a
    stash. Or it tracks the file, and it is as in the person's folder (a filter can stand between). Not whole: git has or had the file."""
    rel, top = os.path.relpath(os.path.realpath(path), look.root), look.fixture
    folders = rel.split("/")[:-1]
    while folders and top == look.fixture:   # a submodule has a git of its own
        if os.path.lexists(os.path.join(look.fixture, *folders, ".git")):
            top = os.path.join(look.fixture, *folders)
        folders.pop()
    rel = os.path.relpath(os.path.join(look.fixture, rel), top)

    def ask(given, *args):
        return ask_git(top, None, given, *args)[0].strip()
    try:
        if os.stat(path).st_mtime_ns <= ended:
            return False
        with open(path, "rb") as handle:
            data = handle.read()
    except OSError:
        return False
    tracked = ask(b"", "--literal-pathspecs", "ls-files", "-s", "--", rel)
    if not whole:
        return tracked != "" or ask(b"", "--literal-pathspecs", "log", "--all", "--reflog", "-1", "--format=%H", "--no-show-signature", "--", rel) != ""
    try:
        with open(os.path.join(top, rel), "rb") as handle:
            if tracked and handle.read() == data:
                return True
    except OSError:
        pass
    ids = [ask(text, "hash-object", "--stdin") for text in (data, data.replace(b"\r\n", b"\n"))]
    return any(one and (one in tracked or ask(b"", "--literal-pathspecs", "log", "--all", "--reflog", "--full-history", "-m", "-1", "--format=%H", "--no-show-signature", f"--find-object={one}", "--", rel) != "") for one in ids)


def _only_its_own(spec, cell, workspace):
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


def step_for(held, workspace):
    """What the person can do in the workspace first."""
    remove = [shlex.quote("./" + one["file"]) for one in held if not one["marks"]]   # notes of servers
    change = [one["file"] for one in held if one["marks"]]
    steps = [f"Type `(cd {shlex.quote(workspace)} && {' '.join(['rm -f', *remove])})`"] if remove else []
    if change:
        steps.append(f"In {workspace} take what leads to your own servers or data out of {few_of(change)}")
    return ". ".join(steps)


def few_of(files):
    """Names the files, the first three when they are many."""
    return " and ".join([*files[:3], f"{len(files) - 3} more files"] if len(files) > 4 else files)
