"""An agent can move the person's own Codex sign-in, or copy it, into any folder it can write to. Before ajx removes
such a folder or takes it into the output folder, `settle` looks through it. The file is known by its identity, by its
content (a move to another disk is a copy) or, when ajx was killed since, by what a sign-in of Codex looks like. When
the person's file is not in its place any more, what is found is their only one: it goes into a folder of its own,
outside the reports and any git repository, and the person is told. When it is in its place, what is found is a copy,
and it does not go into the reports. Nothing it is known by is written, logged or told.
Go: internal/runner/moved_sign_in.go."""

import hashlib
import json
import os
import stat
import tempfile
import threading
from contextlib import contextmanager, suppress
from dataclasses import dataclass
from pathlib import Path

from . import util

LARGEST = 1 << 20
_KEPT, _KEPT_LOCK = set(), threading.Lock()   # contents put aside by this process: a second one with the same is a copy


@dataclass
class Tree:
    """A folder to look through. config: it is one that ajx gave Codex, so the auth.json in it is a sign-in whatever it
    holds. fixture: the starting files; what looks like a sign-in there already is a sample."""
    path: str
    config: bool = False
    fixture: str = ""


@dataclass
class _Found:
    path: str
    info: os.stat_result
    rank: int = 3        # the surest first: 0 the file or folder itself, 1 its content, 2 its looks
    home: str = ""       # the person's place, when it is known
    folder: bool = False  # the person's whole folder
    given: bool = False   # ajx's own copy
    sum: bytes = b""


def _fields(data):
    if not data.lstrip(b" \t\r\n").startswith(b"{"):
        return None
    try:
        fields = json.loads(data.decode("utf-8", "replace"), parse_int=str, parse_constant=_no_number)
    except (ValueError, RecursionError):
        return None
    return fields if isinstance(fields, dict) else None


def _no_number(name):
    raise ValueError(f"{name} is no JSON")


def looks_like_sign_in(data):
    """Codex's own file, by its fields."""
    fields = _fields(data)
    if fields is None:
        return False

    def text(value):
        return isinstance(value, str) and value != ""
    tokens = fields.get("tokens")
    if isinstance(tokens, dict) and text(tokens.get("refresh_token")) and fields.keys() & {"auth_mode", "OPENAI_API_KEY", "last_refresh"}:
        return True
    return fields.keys() <= {"auth_mode", "OPENAI_API_KEY", "tokens", "last_refresh"} and text(fields.get("OPENAI_API_KEY"))


def _in_place(file, trees, marks):
    """The person has a sign-in at file, and it does not lie in one of trees."""
    try:
        real = os.path.realpath(file, strict=True)
    except FileNotFoundError:
        return False
    except OSError:
        return True
    mark = marks.get(file)
    for tree in trees:
        root = os.path.realpath(tree.path)
        if (real == root or real.startswith(root + "/")) and not (mark and mark.real == real):
            return False   # a link that leads into the agent's folder
    try:
        data, info = util.read_sign_in(real)
    except PermissionError:
        return True
    except OSError:
        return False
    if mark and (mark.sum == hashlib.sha256(data).digest() or len(data) > 2 and os.path.samestat(mark.info, info)):
        return True
    fields = _fields(data) or {}
    return any(fields.get(name) not in (None, "") for name in ("tokens", "OPENAI_API_KEY", "last_refresh"))   # renewed, or new


def missing(places, trees):
    """The person's sign-ins that are not in their place any more."""
    marks = util.sign_in_marks()
    return [file for file in dict.fromkeys(places) if not _in_place(file, trees, marks)]


def settle(spec, places, trees, everything=False, log=lambda line: None):
    """Do what the text at the top says. places are the files of the person that were there when the attempt began.
    Without `everything`, nothing is done while each of them is in its place."""
    marks = {file: mark for file, mark in util.sign_in_marks().items() if file in places}
    gone = missing(places, trees)
    if not places or not gone and not everything:
        return
    sums = {}
    for file in places:
        with suppress(OSError):
            data, _ = util.read_sign_in(file)
            if len(data) > 2:
                sums[hashlib.sha256(data).digest()] = file   # it can be renewed since the attempt began
    sums.update({mark.sum: file for file, mark in marks.items()})
    # No folder of an agent: a person can keep it where ajx looks.
    there = {}
    for file in places:
        if file not in gone:
            with suppress(OSError):
                info = os.stat(file)
                there[info.st_dev, info.st_ino] = os.path.realpath(file)
    look, failed = _Look(marks, sums, gone, there), None
    try:
        for tree in trees:
            if os.path.isdir(tree.path) and not os.path.islink(tree.path):
                look.folder(str(tree.path), tree)
        for one in sorted(look.found, key=lambda one: one.rank):
            if not os.path.lexists(one.path):
                continue   # it went with its folder
            try:
                _settle_one(spec, one, gone, log)
            except (OSError, RuntimeError) as exc:
                failed = failed or RuntimeError(str(exc))
    finally:
        look.close()
    if failed:
        raise failed


def _settle_one(spec, one, gone, log):
    home = one.home or (gone[0] if gone else "")
    only = home in gone
    if not one.folder and one.rank == 0 and one.info.st_nlink == 1:
        only = True   # the file itself, though another one is in its place now
    with _KEPT_LOCK:
        if not only or not one.folder and one.sum in _KEPT:
            try:
                with _writable(os.path.dirname(one.path)):
                    os.unlink(one.path)
            except OSError as exc:
                raise RuntimeError(f"could not take a copy of your sign-in out of {one.path}: {exc.strerror}") from None
            if not one.given:
                log(f"left out of the reports, as it is or looks like a copy of a Codex sign-in: {one.path}")
            return
        try:
            aside = tempfile.mkdtemp(prefix="kept-sign-in-", dir=util.sign_in_root(spec))
        except (OSError, RuntimeError) as exc:
            raise RuntimeError(f"your own sign-in is at {one.path}; ajx left it there: {exc}") from None
        to, back = os.path.join(aside, os.path.basename(home)), home
        if one.folder:
            to, back = os.path.join(aside, "codex"), os.path.dirname(home)
        from . import runner
        try:
            with _writable(os.path.dirname(one.path)):
                if runner._move_tree(one.path, to):
                    runner._remove_own_tree(one.path)
        except OSError as exc:
            if not os.path.lexists(to):
                with suppress(OSError):
                    os.rmdir(aside)
            raise RuntimeError(f"your own sign-in is at {one.path}; ajx could not move it out of there: {exc.strerror}") from None
        if one.folder:
            with suppress(OSError):
                one.sum = hashlib.sha256(util.read_sign_in(os.path.join(to, os.path.basename(home)))[0]).digest()
        _KEPT.add(one.sum)
    util.tell_sign_in(f"Your Codex sign-in is no longer at {home}. ajx found it, or a copy of it, in a folder of the agent and did not "
                      f"delete it or take it into the reports: it is now at {to}. To put it back: mv {_quoted(to)} {_quoted(back)}")


def _quoted(path):
    return "'" + path.replace("'", "'\"'\"'") + "'"


@contextmanager
def _writable(folder):
    """The owner may change folder meanwhile."""
    mode = stat.S_IMODE(os.lstat(folder).st_mode)
    changed = mode & 0o300 != 0o300
    if changed:
        with suppress(OSError):
            os.chmod(folder, mode | 0o700)
    try:
        yield
    finally:
        if changed:
            with suppress(OSError):
                os.chmod(folder, mode)


class _Look:
    """Walks folders for sign-ins. It follows no link. What it cannot look at, as a folder of another user, it passes over."""

    def __init__(self, marks, sums, gone, there):
        self.there = there
        self.marks, self.sums, self.gone, self.found, self.closed = marks, sums, gone, [], []

    def close(self):
        """Put the modes back of what an agent closed."""
        for path, info in reversed(self.closed):
            with suppress(OSError):
                if os.path.samestat(os.lstat(path), info):
                    os.chmod(path, stat.S_IMODE(info.st_mode))

    def _open(self, path, info, need):
        mode = stat.S_IMODE(info.st_mode)
        if mode & need != need:
            with suppress(OSError):
                os.chmod(path, mode | need)
                self.closed.append((path, info))

    def folder(self, folder, tree):
        try:
            info = os.lstat(folder)
            self._open(folder, info, 0o500)
            names = os.listdir(folder)
        except OSError:
            return
        home = self._whole_folder(folder, info, names)
        if home:
            self.found.append(_Found(folder, info, 0, home, folder=True))
            return
        for name in sorted(names):
            path = os.path.join(folder, name)
            try:
                entry = os.lstat(path)
            except OSError:
                continue
            if stat.S_ISDIR(entry.st_mode):
                if name != "objects" or os.path.basename(folder) != ".git":   # packed: nothing there can be known again
                    self.folder(path, tree)
            elif stat.S_ISREG(entry.st_mode) and not self._in_place(path, entry) and 2 < entry.st_size <= LARGEST:
                self._file(path, entry, tree)

    def _in_place(self, path, info):
        real = self.there.get((info.st_dev, info.st_ino))
        return real is not None and os.path.realpath(path) == real

    def _whole_folder(self, folder, info, names):
        """The person's sign-in file when folder is the one it lay in, moved here as a whole."""
        for home in self.gone:
            if os.path.lexists(os.path.dirname(home)):
                continue
            if util.original_folder(info) or os.path.basename(home) in names and {"config.toml", "history.jsonl", "sessions"} & set(names):
                return home
        return ""

    def _file(self, path, info, tree):
        one = _Found(path, info, given=tree.config and path == os.path.join(tree.path, "auth.json"))
        for file, mark in self.marks.items():
            if os.path.samestat(mark.info, info):
                one.rank, one.home = 0, file
        self._open(path, info, 0o400)
        try:
            data, _ = util.read_sign_in(path)
        except OSError:
            if one.rank == 0:
                self.found.append(one)
            return
        one.sum = hashlib.sha256(data).digest()
        if one.rank > 1 and one.sum in self.sums:
            one.rank, one.home = 1, self.sums[one.sum]
        if one.rank == 3 and (one.given and self.gone or looks_like_sign_in(data)):
            one.rank = 2
        if one.rank == 2 and tree.fixture:
            with suppress(OSError):
                if Path(tree.fixture, os.path.relpath(path, tree.path)).read_bytes() == data:
                    return
        if one.rank < 3:
            self.found.append(one)


def settle_reporter(spec, scratch, private=None):
    """settle for the folders of one report call: the private one that held its sign-in, and its working folder in
    the reports."""
    from . import spec as specmod
    places = util.noted_sign_ins(spec)
    if private and os.path.lexists(os.path.join(private, "auth.json")):   # it was there when the copy was made
        with suppress(KeyError, specmod.SpecError):
            auth = specmod.auth_for(spec, {"id": "reporter", "harness": spec["reporter"]["harness"], "auth": spec["reporter"].get("auth")})
            if hasattr(auth, "sign_in_source"):
                places.append(str(auth.sign_in_source()))
    trees = [Tree(str(scratch))] + ([Tree(str(private), config=True)] if private else [])
    settle(spec, places, trees, everything=True)
