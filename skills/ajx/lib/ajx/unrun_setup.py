"""A [[setup]] can take out of the workspace what leads to the person's own servers or data. When it did not run, or git
brought the file back, a [[teardown]] would work on the person's. So before the first command ajx writes down each file that
leads there and that a [[setup]] changes. No teardown starts while one still does and such a [[setup]] has not ended well,
unless the person gave the file the date that says it may stay (STAYS). What they edit in the trial or in the starting files
changes nothing.
(Go: internal/spec/unrun_setup.go.)"""
import hashlib
import os
import re
import shlex
from datetime import datetime, timedelta, timezone

from . import local_things, spec as specmod, util, waysback
from .owncopy import ask_git, servers_in, small_text, working_in
from .real_things import LIST, _has, _removed, _settled
from .util import read_json

_TERRAFORM = r"\.(?:tf|tofu)(?:\.json)?\Z"
_OVERRIDE = r"^(?:\w*_)?override\.(?:tf|tofu)(?:\.json)?\Z"


STAYS = "touch -t 0102030405"   # what the person types for a file that may stay as it is: a date that nothing else gives a file
_COMMON = r"^(?i:\w|\w\w|localhost|postgres\w*|mysql\w*|redis|mongodb|database|host|http|https|default)\Z"


def leads(spec, cell, at, salt):
    """These files in the folder at, a fresh workspace (or the starting files): each with the commands that change it (open),
    and marks of what leads there (short and with a salt: they tell no value)."""
    fixture, out = spec["task"].get("fixture_dir"), []
    setup = [_runs_all((at, fixture), cmd["run"]) for cmd in spec["setup"]]
    if not fixture or not setup:
        return out
    look, text = _Leading(spec, cell, fixture, at, salt), "\n".join(setup)

    def named(rel):   # else the whole workspace is read, and links in a ring make very many ways
        return os.path.basename(rel) in text or look.ways.removed(rel, text)

    def seen(path, rel):
        if _has(LIST["skip"], rel) and not local_things._STACK.search(rel):   # a sample
            return
        parts, todo = look.parts(path, rel), []
        for cmd, run in zip(spec["setup"], setup):
            if look.changes(run, rel, parts):
                plain = _beside_cd(run)
                todo.append({"run": cmd["run"], "remove": bool(_removed(plain, rel) or look.ways.removed(rel, plain) and not _settled(plain, rel))})
        server = servers_in(path, rel, look.working) > 0
        if todo and (parts or server or _has(LIST["dotenv"], rel)):   # git can bring an older .env
            out.append({"file": rel, "open": todo, "marks": [look.mark(part) for part in parts], "server": server})
    look.ways.seen, look.ways.inner = seen, named
    look.ways.leave_out = lambda folder, names: [name for name in names if not named(os.path.relpath(f"{folder}/{name}", look.ways.root))]
    look.ways.walk()
    return out


def leads_after(spec, cell, noted, run, fixture, workspace, salt):
    """Goes over them when the [[setup]] run ended well: what it left there is as the trial wants it. From then on the file is
    watched, for git can bring an older one back, and so is one that only an override takes there no more."""
    if not noted:
        return
    look = _Leading(spec, cell, fixture, workspace, salt)
    for one in noted:
        i = next((i for i, cmd in enumerate(one["open"]) if cmd["run"] == run), None)
        wrote = i is not None or any(_writes(line, one["file"]) for line in _runs_all((look.ways.root, fixture), run).split("\n"))
        if i is not None:
            one["did"], one["open"] = one.get("did") or one["open"][i], one["open"][:i] + one["open"][i + 1:]
        path, at = os.path.join(look.ways.root, one["file"]), datetime.now(timezone.utc) - timedelta(seconds=1)   # the clock of files is not that fine
        if os.path.isfile(path):
            at = datetime.fromtimestamp(os.stat(path).st_mtime, timezone.utc) + timedelta(milliseconds=1)
        if look.has(one) and not look.still(one, noted):
            one["overridden"] = True
            one.pop("gone", None)
        elif wrote or not look.has(one) and not one.get("gone"):
            one["gone"] = at.isoformat(timespec="milliseconds").replace("+00:00", "Z")


def still_leads(spec, cell, noted, fixture, workspace, salt):
    """Those of them that hold a teardown now."""
    look, out = _Leading(spec, cell, fixture, workspace, salt), []
    for one in noted:
        rel, path = one["file"], os.path.join(look.ways.root, one["file"])
        if not os.path.exists(path) or abs(os.stat(path).st_mtime - 981173100) < 86400 or local_things._STACK.search(rel) and _stops_own_stack(spec):   # in any time zone
            continue
        if ((one["open"] or one.get("overridden")) and look.still(one, noted) or one["server"] and servers_in(path, rel, look.working) > 0
                or one.get("gone") and look.parts(path, rel) and _came_back(look.ways, path, int(util.parse_ts(one["gone"]).timestamp() * 1e9))):
            out.append(one)
    return out


class _Leading:
    def __init__(self, spec, cell, fixture, at, salt):
        self.ways = waysback._WaysBack(fixture, os.path.realpath(at), True, lambda folder, names: (), "")
        self.own, self.salt = specmod.worker_env(spec, cell, specmod.auth_for(spec, cell)), salt   # what the trial sets
        self.working = working_in(self.ways.fixture)   # the person's processes
        if self.ways.root != self.ways.fixture:
            its = working_in(self.ways.root)
            self.working = {pid: one for pid, one in self.working.items() if pid not in its}

    def has(self, one):
        """What led there is in the file still."""
        path = os.path.join(self.ways.root, one["file"])
        return one["server"] and servers_in(path, one["file"], self.working) > 0 or any(self.mark(part) in one["marks"] for part in self.parts(path, one["file"]))

    def still(self, one, noted):
        """The file leads there as it did. An override gives a Terraform file another backend, if it is not the person's."""
        path = os.path.join(self.ways.root, one["file"])
        if not self.has(one) or not _has(_TERRAFORM, one["file"]) or _has(_OVERRIDE, os.path.basename(path)):
            return self.has(one)
        folder = os.path.dirname(path)
        beside = [f"{folder}/{name}" for name in os.listdir(folder) if _has(_OVERRIDE, name)]
        return not any(_has(r'(?m)^[^#/\n]*(?:\bbackend\b|(?:^|[{\s])cloud\s*\{|"cloud"\s*:)', small_text(file)) and not any(
            os.path.join(self.ways.root, other["file"]) == file and self.has(other) for other in noted) for file in beside)

    def mark(self, part):
        """A short sign of a part: without a password, for that could be guessed from it."""
        words = [word for word in re.split(r"[ \t\r\n\v\f]+", re.sub(r"(?i)//[^/\s@]*@|pass\w*=[^&\s\"';]*", "//", part, flags=re.A)) if word]
        return hashlib.sha256(f"{self.salt}\0{' '.join(words)}".encode("utf-8", "surrogateescape")).hexdigest()[:8]

    def parts(self, path, rel):
        """The texts of what leads to the person's things in this file."""
        text, out = small_text(path), []
        mark = out.append
        if local_things._STACK.search(rel):
            name = local_things.supabase_id(text)
            if name and not name.startswith("env("):
                mark(name)
            return out
        if head := waysback._database_head(path):
            if place := self.ways.artifacts(head + os.fsencode(small_text(f"{path}-wal"))):
                mark(place)
            return out
        for f in LIST["files"]:
            if _has(f["name"], rel) and (held := re.search(f["holds"], text, re.A)) and held[0]:
                part = held[0]
                if f"/{rel}".endswith("/.terraform/terraform.tfstate"):   # what `terraform init` wrote, and the workspace
                    config = re.search(r'"config":[ \t\n\r]*\{(?:[^{}]|\{(?:[^{}]|\{[^{}]*\})*\})*\}', text)
                    part = (config[0] if config else "") + small_text(f"{os.path.dirname(path)}/environment")
                elif f["what"] != "Terraform backend":
                    lineage = re.search(r'"lineage":[ \t\n\r]*"[^"]+"', text)   # each new Terraform state has its own
                    part = lineage[0] if lineage else text
                mark(part)

        def beside(line):   # DB_HOST: DB_NAME beside it says which database
            return "" if "://" in line else "\n" + "\n".join(re.findall(r"(?im)^[ \t]*(?:export[ \t]+)?(?:db|database|pg|postgres|mysql|mongo)(?:\w*(?:database|_name|dbname|_db)|name)[ \t]*[:=][^\n]*", text, re.A))
        for line in (found[0] for found in re.finditer(LIST["store_here"], text, re.A)):
            named = re.search(LIST["assignment"], line, re.A)
            if not named or not self.own.get(named[1]):
                mark(line + beside(line))
        for name, value in re.findall(LIST["assignment"], text, re.A) if _has(LIST["dotenv"], rel) else ():
            if name not in self.own and _leads_elsewhere(name, value):
                mark(f"{name}={value}")
                if beside(value):
                    mark(f"{name}={value}{beside(value)}")
        return out

    def changes(self, run, rel, parts):
        """These commands remove the file, put another in its place that has not all of these parts too, or edit what one of them
        names. A .env.local stands before the .env beside it."""
        plain, base = _beside_cd(run), os.path.basename(rel)
        if self.ways.removed(rel, plain) or _settled(plain, rel) or local_things._STACK.search(rel) and base in run and "project_id" in run:
            return True
        if base not in run and not (base == ".env" and ".env" in run):
            return False
        names = [rel]
        for line in _only_if_missing(run, base).split("\n"):
            line = re.sub(r"\([ \t]*(?:cd|pushd)\b[^()]*\)", "", line, flags=re.A)   # (cd web && npm ci) && cp a .env
            here = names
            if waysback.OTHER_FOLDER.search(line) and "cd .." not in line:
                here, to = [], re.search(r"""(?:^|[\s;&|("'`])(?:cd|pushd)[ \t]+["']?([\w./@-]+)""", line, re.A)
                folder = os.path.normpath(to[1]) if to else ""
                if folder == ".":
                    here = names
                elif folder and rel.startswith(folder + "/"):
                    here = [rel[len(folder) + 1:]]
                    names = [*names, *here]
            for name in here:
                how = _writes(line, name)
                if how == "removes":
                    return True
                if how == "replaces":
                    within = os.path.join(self.ways.root, rel[:len(rel) - len(name)])
                    others = [file for word in re.findall(r"[\w./@%+-]+", line, re.A) if word != name and os.path.isfile(file := os.path.normpath(f"{within}/{word}")) and file != os.path.join(self.ways.root, rel)]
                    if not parts or not any(set(parts) <= set(self.parts(file, rel)) for file in others):   # a file named there has it all too
                        return True
                if how in ("edits", "appends"):
                    said = re.findall(r"\w+", line, re.A)
                    if any(word in said and not _has(_COMMON, word) and (word > "9" or base == ".env") and (how == "edits" or f"{word}=" in line) for part in parts for word in re.findall(r"\w+", part, re.A)):
                        return True
        return False


def _only_if_missing(run, base):
    """The text without what runs only when the file is not there."""
    name, then, test = rf"""["']?(?:[\w./$-]*/)?{re.escape(base)}["']?""", r"(?:\{[^}]*\}|[^;&|\n]*)", r"(?:\[\[?|\btest)[ \t]+"
    return re.sub(rf"(?s:\bif[ \t]+{test}![ \t]*-[efs][ \t]+{name}.*?\bthen\b.*?\bfi\b)|{test}-[efs][ \t]+{name}[ \t]*\]?\]?[ \t]*\|\|[ \t]*{then}"
                  rf"|{test}![ \t]*-[efs][ \t]+{name}[ \t]*\]?\]?[ \t]*&&[ \t]*{then}|exists\([ \t]*{name}[ \t]*\)[ \t]*\|\|[^;\n]*|\bcp[ \t]+(?:-\w*n\w*|--no-clobber|--update=none)[ \t][^;&|\n]*", "", run, flags=re.A)


def _runs_all(roots, run):
    """A command and the scripts that it runs: of make only the named targets, of npm and its like the named script."""
    run = run.replace("\\\n", " ")
    text = run
    for root in roots:
        for file in waysback._files_run(root, run) if root else ():
            more = small_text(file)
            if file.lower().endswith("makefile"):
                more = "".join(lines for target, lines in re.findall(r"(?m)^([\w.-]+)[ \t]*:(?:[^=].*)?\n((?:\t.*(?:\n|$))+)", more, re.A) if target in run.split())
            text += "\n" + waysback.LINE_COMMENT.sub(r"\1", more)
        for name in re.findall(r"\b(?:npm|pnpm|yarn|bun)[ \t]+(?:run[ \t]+)?(?:-\S+[ \t]+)*([\w:.-]+)", run, re.A) if root else ():
            package = read_json(os.path.join(root, "package.json"), None)
            scripts = package.get("scripts") if isinstance(package, dict) else None
            if isinstance(scripts, dict) and isinstance(scripts.get(name), str):
                text += "\n" + scripts[name]
    return text


def _writes(line, name):
    """What the line does to the file: "removes", "replaces" it, "edits" it or "appends", "" for nothing."""
    folder, base = name[:name.rfind("/") + 1], os.path.basename(name)
    if base not in line and not (base == ".env" and ".env" in line):
        return ""
    begin, end = r"""["']?(?:\$\{?\w+\}?["']?/|\./)?""" + re.escape(folder), r"""["']?"""
    after = r"(?:[\s;&|),]|$)"
    exact = begin + re.escape(base) + end + after
    wide = (begin + r"\.env(?:(?:\.[\w-]+)*\.local)?" if base == ".env" else begin + re.escape(base)) + end
    last, wide = wide + r"[ \t]*(?:[;&|)#]|\d?>|$)", wide + after

    def does(*patterns):
        return any(re.search(pattern, line, re.A | re.M) for pattern in patterns)
    if does(r"\b(?:rm|unlink)\b[^;&|<]*[ \t]" + exact, r"\bmv\b[^;&|<]*[ \t]" + exact + r"[ \t]*[^\s;&|)#]", r"-name[ \t]+" + exact + ".*-delete",
            r"\bgit\b[^;&|]*[ \t](?:rm|mv|checkout|restore|clean)\b[^;&|]*[ \t]" + exact):
        return "removes"
    if does(r"(?:^|[^>])>\|?[ \t]*" + wide, r"\bcat\b[^;&|]*>>[ \t]*" + wide, r"\b(?:cp|mv|ln|install|rsync)\b[^;&|]*[ \t]" + last,
            r"\b(?:cp|install|rsync)\b[^;&|]*/" + re.escape(base) + r"""["']?[ \t]+["']?(?:\./)?""" + re.escape(folder).removesuffix("/") + r"""(?:\.|/)?["']?[ \t]*(?:[;&|)#]|$)""",
            r"[ \t](?:-\w*o|--output)[ \t=]*" + exact, r"(?i:writ|replac|copy|open\()\w*\W.*" + exact) or does(r"\b(?:tee|pull|truncate)\b[^;&|<]*[ \t]" + exact) and not does(r"\btee[ \t]+-a"):
        return "replaces"
    if does(r">>[ \t]*" + wide, r"\btee[ \t]+-a.*[ \t]" + exact):
        return "appends"
    return "edits" if does(r"\b(?:patch|ed|ex)\b[^;&|<]*[ \t]" + exact, r"\b(?:sed|perl|ruby|yq)\b.*[ \t](?:-\w*i|--in-place).*[ \t]" + exact) else ""


def _came_back(look, path, ended):
    """The file was written after that time, and the person's git has these bytes for it, in the index, a commit, a branch or a
    stash. Or it tracks the file, and it is as in the person's folder (a filter can stand between)."""
    rel = os.path.relpath(os.path.realpath(path), look.root)

    def ask(given, *args):
        return ask_git(look.fixture, None, given, *args)[0].strip()
    try:
        if os.stat(path).st_mtime_ns <= ended:
            return False
        with open(path, "rb") as handle:
            data = handle.read()
    except OSError:
        return False
    tracked = ask(b"", "--literal-pathspecs", "ls-files", "-s", "--", rel)
    try:
        with open(os.path.join(look.fixture, rel), "rb") as handle:
            if tracked and handle.read() == data:
                return True
    except OSError:
        pass
    ids = [ask(text, "hash-object", "--stdin") for text in (data, data.replace(b"\r\n", b"\n"))]
    return any(one and (one in tracked or ask(b"", "--literal-pathspecs", "log", "--all", "--reflog", "--full-history", "-m", "-1", "--format=%H", "--no-show-signature", f"--find-object={one}", "--", rel) != "") for one in ids)


def _stops_own_stack(spec):
    """Each [[teardown]] only stops the Supabase stack with the attempt's own name."""
    return all(re.search(r"""\A[ \t\n\r]*supabase stop(?: --no-backup)? --project-id[ =]["']?[\w-]*\$(?:AJX_RUN_TOKEN(?:-[\w-]*)?|\{AJX_RUN_TOKEN\}[\w-]*)["']?(?: --no-backup)?(?: \|\| true)?[ \t\n\r]*\Z""", cmd["run"], re.A) for cmd in spec.get("teardown") or ())


def _beside_cd(run):
    """A command without its lines that can work in another folder."""
    return "\n".join(line for line in run.split("\n") if not waysback.OTHER_FOLDER.search(line))


def _leads_elsewhere(name, value):
    """The variable of a .env leads to another machine."""
    for v in LIST["variables"]:
        if value and _has(v["name"], name) and _has(v["leads"], value) and not _has(v["harmless"], value):
            host = re.search(v["remote"], value, re.A)
            if host and not _has(LIST["here"], host[1]):
                return True
    return False


def step_for(noted, workspace, token):
    """What the person can do in the workspace in place of these [[setup]] commands."""
    remove, steps = [], []
    for one in noted:
        cmd = one["open"][-1] if one["open"] else one.get("did") or {"run": ""}
        if cmd.get("remove"):
            remove.append(shlex.quote("./" + one["file"]))
            continue
        run = cmd["run"].replace("${AJX_RUN_TOKEN}", token).replace("$AJX_RUN_TOKEN", token)
        steps.append(f"In {workspace} do only that part of `{run}` which changes {one['file']}")
    return ". ".join([f"Type `(cd {shlex.quote(workspace)} && {' '.join(['rm -f', *remove])})`", *steps] if remove else steps)
