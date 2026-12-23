"""An agent can move the person's own Codex sign-in, or copy it, into any folder it can write to. Before ajx removes
such a folder or takes it into the output folder, `settle` looks through it. The file is known by its identity, by its
content (a move to another disk is a copy) or, when ajx was killed since, by what a sign-in of Codex looks like. Only
what the person has all the same is removed: a file with the content of the one in its place, or of one that was put
aside. Anything else can be the only one: it goes into a folder of its own, outside the reports and any git
repository, and the person is told. Nothing it is known by is written, logged or told.
Go: internal/runner/moved_sign_in.go."""

import glob
import hashlib
import json
import os
import stat
import tempfile
import threading
from contextlib import contextmanager, suppress
from dataclasses import dataclass, field

from . import util

LARGEST = 1 << 20
# The sign-ins of this process that lie in a folder of their own, by content, and the places that a note told a way back to.
_ASIDE, _TOLD, _LOCK = {}, set(), threading.Lock()


@dataclass
class Tree:
    """A folder to look through. home: it is one that ajx gave Codex, and the auth.json in it began as a copy of that
    file. fixture: the starting files; what looks like a sign-in there already is a sample."""
    path: str
    home: str = ""
    fixture: str = ""


@dataclass
class Watch:
    """What is known of the person's sign-ins from before the agent ran: the files that were there, and the folders
    (util.folder_marks). seen: by this process, so it knows the files themselves too."""
    files: list
    folders: list = field(default_factory=list)
    seen: bool = False

    def unsettled(self, trees):
        """One of the files is not sound in its place, or a folder of the person is gone from its own."""
        marks = util.sign_in_marks()
        places = [_look_at_place(file, trees, marks, self.seen) for file in self.files]
        return bool(util.moved_folders(self.folders)) or any(not at.sound or at.link for at in places)


@dataclass
class _Found:
    path: str
    info: os.stat_result
    rank: int = 3        # the surest first: 0 the file or folder itself, 1 its content, 2 its looks
    home: str = ""       # the person's place, when it is known
    folder: bool = False  # the person's whole folder
    given: bool = False   # ajx's own copy, or what an agent put over it
    sum: bytes = b""


@dataclass
class _Place:
    """What lies where the person has a sign-in. sound: it is the one that was noted, or looks like one."""
    sound: bool = False
    sum: bytes = b""     # of what lies there; empty when that is not known
    real: str = ""
    info: os.stat_result = None
    link: bool = False   # the person's own link is gone, the file it led to is not


def _no_number(name):
    raise ValueError(f"{name} is no JSON")


def looks_like_sign_in(data):
    """Codex's own file, by its fields."""
    if not data.lstrip(b" \t\r\n").startswith(b"{"):
        return False
    try:
        fields = json.loads(data.decode("utf-8", "replace"), parse_int=str, parse_constant=_no_number)
    except (ValueError, RecursionError):
        return False

    def text(value):
        return isinstance(value, str) and value != ""
    tokens, mode = fields.get("tokens"), text(fields.get("auth_mode"))
    if isinstance(tokens, dict) and text(tokens.get("refresh_token")) and (mode or fields.keys() & {"OPENAI_API_KEY", "last_refresh"}):
        return True
    return mode and any(fields.get(name) not in (None, "", {}) for name in ("OPENAI_API_KEY", "tokens", "agent_identity",
                        "personal_access_token", "bedrock_api_key", "bedrock_access_keys"))


def _telling(data):
    """A file with this content can be known by it. "{}" says nothing."""
    return len(data) >= 20 or looks_like_sign_in(data)


def _look_at_place(file, trees, marks, seen):
    """seen says that this process noted the files before the agent ran. Else what lies there now proves nothing by
    being there."""
    mark = marks.get(file)
    try:
        real = os.path.realpath(file, strict=True)
        for tree in trees:
            root = os.path.realpath(tree.path)
            if (real == root or real.startswith(root + "/")) and not (seen and mark and mark.real == real) \
                    and not file.startswith(root + "/"):
                return _Place()   # a link that leads into the agent's folder
        data, info = util.read_sign_in(real)
    except OSError:
        if seen and mark and mark.real != file and not os.path.lexists(file):
            with suppress(OSError):
                data, info = util.read_sign_in(mark.real)
                if hashlib.sha256(data).digest() == mark.sum:
                    return _Place(True, mark.sum if _telling(data) else b"", mark.real, info, link=True)
        return _Place()
    content = hashlib.sha256(data).digest()
    return _Place(bool(looks_like_sign_in(data) or seen and mark and mark.sum == content), content if _telling(data) else b"", real, info)


def sound(file):
    """The person has a sign-in in its place, before any agent runs."""
    return _look_at_place(file, [], util.sign_in_marks(), True).sound


def settle(spec, watch, trees, everything=False, log=lambda line: None):
    """Do what the text at the top says. Without `everything`, nothing is done while everything of the person is in its
    place. After a kill only the folders can tell that: what is in its place may have come later."""
    if not watch.unsettled(trees) and not ((everything or not watch.seen) and watch.files):
        return
    marks = {file: mark for file, mark in util.sign_in_marks().items() if file in watch.files}
    places = {file: _look_at_place(file, trees, marks, watch.seen) for file in watch.files}
    for file, at in places.items():
        if at.link:
            util.tell_sign_in(f"The link {file} is gone. Your Codex sign-in itself is still at {at.real}. To put the link back: ln -s "
                              f"{_quoted(at.real)} {_quoted(file)}")
    look, failed = _Look(marks, places, watch), None
    try:
        for tree in trees:
            if os.path.isdir(tree.path) and not os.path.islink(tree.path):
                look.folder(str(tree.path), tree)
        # A folder goes back first: the way back of a file leads into it.
        for one in sorted(look.found, key=lambda one: -1 if one.folder else one.rank):
            if not os.path.lexists(one.path):
                continue   # it went with its folder
            try:
                look.settle(spec, one, log)
            except RuntimeError as exc:
                failed = failed or exc
    finally:
        look.close()
    if failed:
        raise failed


def tell_put_aside(spec):
    """Say again where an earlier run put a sign-in, as long as one is missing: the command that did it may have been
    killed before it said so."""
    missing = [file for file in dict.fromkeys(util.sign_in_files(spec)) if not os.path.lexists(file)]
    aside = []
    for root in util.sign_in_roots(spec):
        for name in ("auth.json", "codex"):
            for path in sorted(glob.glob(os.path.join(glob.escape(root), "kept-sign-in-*", name))):
                with suppress(OSError):
                    if os.lstat(path).st_uid == os.geteuid():
                        aside.append(path)
    if missing and aside:
        util.tell_sign_in(f"There is no Codex sign-in at {', '.join(missing)}. An earlier run put this aside for you: {', '.join(aside)}.")


def _quoted(path):
    return "'" + path.replace("'", "'\"'\"'") + "'"


def _way_back(source, home):
    command = f"mv -i {_quoted(source)} {_quoted(home)}"
    if not os.path.lexists(os.path.dirname(home)):
        command = f"mkdir -p {_quoted(os.path.dirname(home))} && {command}"
    return f" To put it back: {command}"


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

    def __init__(self, marks, places, watch):
        self.seen, self.aside = watch.seen, False   # aside: a whole folder was put aside
        self.marks, self.places, self.moved = marks, places, util.moved_folders(watch.folders)
        self.missing = [file for file, at in places.items() if not at.sound]
        self.sums = {at.sum: file for file, at in places.items() if at.sum}
        if self.seen:
            self.sums |= {mark.sum: file for file, mark in marks.items()}
        self.samples, self.found, self.closed = None, [], []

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
        home = self._whole_folder(folder, tree, info, names)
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
            elif stat.S_ISREG(entry.st_mode) and 2 < entry.st_size <= LARGEST and not self._in_place(path, entry):
                self._file(path, entry, tree)

    def _in_place(self, path, info):
        """A person can keep the sign-in in a folder where ajx looks."""
        return any(at.info and os.path.samestat(at.info, info) and os.path.realpath(path) == at.real for at in self.places.values())

    def _whole_folder(self, folder, tree, info, names):
        """The place of the person's folder when `folder` is that one, moved here as a whole. One that went to another disk
        has another number: it is known by what lies in it. The folder that ajx gave Codex looks the same, so its own top
        is not asked that."""
        home = self.moved.get(util.folder_id(info))
        if home or folder == str(tree.path) or not {"config.toml", "history.jsonl", "sessions"} & set(names):
            return home or ""
        try:
            data, _ = util.read_sign_in(os.path.join(folder, "auth.json"))
        except OSError:
            return ""
        if not looks_like_sign_in(data) or self._sample(tree.fixture, hashlib.sha256(data).digest()):
            return ""
        return next((os.path.dirname(home) for home in self.missing if not os.path.lexists(os.path.dirname(home))), "")

    def _file(self, path, info, tree):
        one = _Found(path, info)
        if tree.home and path == os.path.join(tree.path, "auth.json"):
            if tree.home not in self.places:
                return   # the agent's own: the person had none
            one.given, one.home, one.rank = True, tree.home, 2
        for file, mark in self.marks.items():
            if os.path.samestat(mark.info, info):
                one.rank, one.home, one.given = 0, file, False
        self._open(path, info, 0o400)
        try:
            data, _ = util.read_sign_in(path)
        except OSError:
            if one.rank < 3:
                self.found.append(one)
            return
        one.sum = hashlib.sha256(data).digest()
        if one.rank > 1 and one.sum in self.sums and _telling(data):
            one.rank, one.home = 1, self.sums[one.sum]
        if one.rank == 3 and looks_like_sign_in(data):
            one.rank = 2
        if one.rank in (1, 2) and not one.given and self._sample(tree.fixture, one.sum):
            return
        if one.rank < 3:
            self.found.append(one)

    def _sample(self, fixture, content):
        """The starting files hold a file with this content."""
        if self.samples is None:
            self.samples = set()
            for at, _, names in os.walk(fixture) if fixture else ():
                for name in names:
                    with suppress(OSError):
                        data, _ = util.read_sign_in(os.path.join(at, name))
                        if _telling(data):
                            self.samples.add(hashlib.sha256(data).digest())
        return content in self.samples

    def settle(self, spec, one, log):
        from . import runner
        with _LOCK:
            at = self.places.get(one.home)
            if one.given and at.sound and (self.seen or at.sum and at.sum == one.sum):
                return   # ajx's own clean-up takes it, when the agent needs it no more
            aside = _ASIDE.get(one.sum)
            if not one.folder and one.sum and (one.sum in [at.sum for at in self.places.values()] or aside and os.path.lexists(aside)):
                try:
                    with _writable(os.path.dirname(one.path)):
                        os.unlink(one.path)
                except OSError as exc:
                    raise RuntimeError(f"could not take a copy of your own sign-in out of {one.path}: {exc.strerror or exc}") from None
                if not one.given:
                    log(f"left out of the reports, as it is a copy of your Codex sign-in: {one.path}")
                return
            try:
                aside = tempfile.mkdtemp(prefix="kept-sign-in-", dir=util.sign_in_root(spec))
            except (OSError, RuntimeError) as exc:
                raise RuntimeError(f"your own sign-in may be at {one.path}; ajx left it there: {exc}") from None
            to = os.path.join(aside, "codex" if one.folder else "auth.json")
            try:
                with _writable(os.path.dirname(one.path)):
                    if one.folder:
                        os.chmod(one.path, stat.S_IMODE(one.info.st_mode) | 0o700)   # a closed folder cannot go to another one
                    if runner._move_tree(one.path, to):
                        runner._remove_own_tree(one.path)
            except OSError as exc:
                if not os.path.lexists(to):
                    with suppress(OSError):
                        os.rmdir(aside)
                    raise RuntimeError(f"your own sign-in may be at {one.path}; ajx could not move it out of there: {exc.strerror or exc}") from None
                raise RuntimeError(f"your own sign-in may be at {one.path}, and a whole copy of it at {to}; ajx could not remove the "
                                   f"first: {exc.strerror or exc}") from None
            file, content = to, one.sum
            if one.folder:   # what lies in it is put aside with it
                file, content, self.aside = os.path.join(to, "auth.json"), b"", True
                with suppress(OSError):
                    data, _ = util.read_sign_in(file)
                    content = hashlib.sha256(data).digest() if _telling(data) else b""
            if content:
                _ASIDE[content] = file
            note = self._note(one, to)
        log(note)
        util.tell_sign_in(note)

    def _note(self, one, to):
        """Tell the person what lies at `to` now, and how it gets back."""
        end = f" ajx did not delete it or take it into the reports: it is now at {to}"
        home = one.home or (self.missing[0] if len(self.missing) == 1 else "")
        if one.folder:
            text = f"Your folder {home} was moved into a folder of the agent.{end}."
            if os.path.lexists(home):
                return f"{text} There is another {home} now: look what is in both before you put it back."
            return text + _way_back(to, home)
        if not home and len(self.missing) > 1:
            return (f"Your Codex sign-ins are not in their place any more: {', '.join(self.missing)}. ajx found one, or a copy of one, in a "
                    f"folder of the agent.{end}. Look whose it is before you put it back.")
        if one.given and self.places[home].sound:
            return (f"A run was killed, and ajx's copy of your Codex sign-in in it is not what lies at {home} now: Codex renewed the copy, "
                    f"or an agent changed one of the two.{end}. If Codex says that you are signed out, try this one: mv -i {_quoted(to)} "
                    f"{_quoted(home)}. If you do not need it, delete it.")
        if not home or self.places[home].sound:
            return ("A file in a folder of the agent is, or looks like, a Codex sign-in that is not the one you have now."
                    f"{end}. If you do not need it, delete it.")
        text = f"Your Codex sign-in is no longer at {home}. ajx found it, or a copy of it, in a folder of the agent.{end}."
        if os.path.lexists(home):
            text = (f"What lies at {home} is not the Codex sign-in you had. ajx found that one, or a copy of it, in a folder of the "
                    f"agent.{end}.")
        if home in _TOLD:
            return f"{text} There is more than one of them: look which one is right before you put it back."
        _TOLD.add(home)
        if self.seen and home in self.marks and os.path.lexists(home):
            home = self.marks[home].real   # past a link of the person's own, such as to a folder of settings
        if self.aside:
            return f"{text} Put the folder back first, then this file: mv -i {_quoted(to)} {_quoted(home)}"
        return text + _way_back(to, home)


def settle_reporter(spec, scratch, private=None, folders=(), seen=False):
    """settle for the folders of one report call: the private one that held its sign-in, and its working folder in
    the reports."""
    from . import spec as specmod
    files, home = util.noted_sign_ins(spec), ""
    if private and os.path.lexists(os.path.join(private, "auth.json")):   # it was there when the copy was made
        with suppress(KeyError, specmod.SpecError):
            auth = specmod.auth_for(spec, {"id": "reporter", "harness": spec["reporter"]["harness"], "auth": spec["reporter"].get("auth")})
            if hasattr(auth, "sign_in_source"):
                home = str(auth.sign_in_source())
                files.append(home)
    trees = [Tree(str(scratch))] + ([Tree(str(private), home=home)] if private else [])
    settle(spec, Watch(list(dict.fromkeys(files)), list(folders), seen), trees, everything=True)
