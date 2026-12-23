"""An agent can move the person's own Codex sign-in, or copy it, into any folder it can write to. Before ajx removes
such a folder or takes it into the output folder, `settle` looks through it. The file is known by its identity, by its
content (a move to another disk is a copy) or by what a sign-in of Codex looks like: after a kill nothing else is known,
and an agent can have signed in itself. Only what the person has all the same is removed: a file with the content of the
one in its place, or of one that was put aside. Anything else can be the only one: it goes into a folder of its own,
outside the reports and any git repository, and the person is told. Nothing it is known by is written, logged or told.
Go: internal/runner/moved_sign_in.go."""

import glob
import hashlib
import json
import os
import re
import stat
import tempfile
import threading
from contextlib import contextmanager, suppress
from dataclasses import dataclass, field

from . import util

LARGEST = 1 << 20
# The sign-ins of this process that lie in a folder of their own, by content, and the places that a note told a way back to,
# also those of whole folders. _MADE: where they lie.
_ASIDE, _TOLD, _MADE, _LOCK = {}, set(), set(), threading.Lock()
# A name that git gives in its folder of objects. What it holds is packed: nothing there can be known again by content.
_GITS_OWN = re.compile(r"/\.git/objects/(.*/)?([0-9a-f]{38}|[0-9a-f]{62}|(tmp_)?(pack|obj|idx)[-_].*|multi-pack-index.*|"
                       r"commit-graph.*|graph-.*|packs|alternates)\Z")
_OWN_NAMES = {"config.toml", "history.jsonl", "sessions", "archived_sessions", "version.json", "models_cache.json"}   # hardly any other folder has two
_CODEX_NAMES = _OWN_NAMES | {"auth.json", "AGENTS.md", "skills", "prompts", "rules", "memories", "log"}
_CODEX_MODE = re.compile(r"(api_?key|chatgpt|agent|personal|bedrock)", re.I)   # what Codex gives auth_mode; other programs have the field too
_SHORT_LIVED = ("/tmp/", "/private/tmp/", "/private/var/folders/", "/dev/shm/", "/run/")


@dataclass
class Tree:
    """A folder to look through. home: it is one that ajx gave Codex, and the auth.json in it began as a copy of that
    file. fixture: the starting files; what looks like a sign-in there already is a sample.
    number: the util.folder_id that ajx made it with. stays: nothing removes it before the archive, and checks and the
    teardown can need what is in it."""
    path: str
    home: str = ""
    fixture: str = ""
    number: str = ""
    stays: bool = False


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

    def accounted(self, trees):
        """What is not in its place was put aside by this process."""
        marks = util.sign_in_marks()
        return all(home in _TOLD for home in util.moved_folders(self.folders).values()) and all(
            _look_at_place(file, trees, marks, self.seen).sound
            or any(os.path.lexists(_ASIDE.get(mark.sum, "")) for mark in marks.get(file, [])) for file in self.files)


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
    full: bool = False   # it looks like one, and is more than a key
    key: bool = False    # util.key_only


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
    tokens = fields["tokens"] if isinstance(fields.get("tokens"), dict) else {}
    codex = text(fields.get("auth_mode")) and _CODEX_MODE.match(fields["auth_mode"])
    if text(tokens.get("refresh_token")) and (codex or fields.keys() & {"OPENAI_API_KEY", "last_refresh"}):
        return True
    if not codex:
        return False
    key = fields.get("OPENAI_API_KEY")
    return bool(text(key) and not key.startswith("$") or text(tokens.get("access_token")) or text(tokens.get("id_token"))
                or any(text(fields.get(name)) or isinstance(fields.get(name), dict) and fields[name]
                       for name in ("agent_identity", "personal_access_token", "bedrock_api_key", "bedrock_access_keys")))


def _telling(data):
    """A file with this content can be known by it. "{}" says nothing."""
    return len(data) >= 20 or looks_like_sign_in(data)


def _look_at_place(file, trees, marks, seen):
    """seen says that this process noted the files before the agent ran. Else what lies there now proves nothing by
    being there."""
    marks = marks.get(file, []) if seen else []
    try:
        real = os.path.realpath(file, strict=True)
        for tree in trees:
            root = os.path.realpath(tree.path)
            if (real == root or real.startswith(root + "/")) and not any(mark.real == real for mark in marks) \
                    and not file.startswith(root + "/"):
                return _Place()   # a link that leads into the agent's folder
        data, info = util.read_sign_in(real)
    except OSError:
        for mark in marks:
            if mark.real != file and not os.path.lexists(file):
                with suppress(OSError):
                    data, info = util.read_sign_in(mark.real)
                    if hashlib.sha256(data).digest() == mark.sum:
                        return _Place(True, mark.sum if _telling(data) else b"", mark.real, info, link=True)
        return _Place()
    content = hashlib.sha256(data).digest()
    full, key = bool(looks_like_sign_in(data)), util.key_only(data)
    sound = full or key and not marks or any(mark.sum == content or key and mark.key for mark in marks)
    return _Place(sound, content if _telling(data) else b"", real, info, full=full, key=key)


def settle(spec, watch, trees, everything=False, log=lambda line: None):
    """Do what the text at the top says. Without `everything`, nothing is done while everything of the person is in its
    place. After a kill only the folders can tell that: what is in its place may have come later. The same goes for a
    place where ajx knew of no sign-in: the person can have signed in since, or another agent had it away for a while."""
    files = list(dict.fromkeys([*watch.files, *util.sign_in_files(spec)]))
    absent = [file for file in files if file not in watch.files and not _look_at_place(file, trees, {}, False).sound]
    early = not everything and watch.seen and not watch.unsettled(trees)
    if early and not absent:
        return
    marks = {file: mark for file, mark in util.sign_in_marks().items() if file in files}
    places = {file: _look_at_place(file, trees, marks, watch.seen) for file in files}
    for file, at in places.items():
        if at.link:
            link, to = file, at.real
            if not os.path.lexists(os.path.dirname(file)) and os.path.basename(file) == os.path.basename(to):
                link, to = os.path.dirname(file), os.path.dirname(to)   # it was the folder that is a link
            util.tell_sign_in(f"The link {link} is gone. Your Codex sign-in itself is still at {at.real}. To put the link back: ln -s "
                              f"{_quoted(to)} {_quoted(link)}")
    look, failed = _Look(marks, places, watch, absent, everything), None
    try:
        look.find_folders(trees)
        for tree in trees:
            if not (early and tree.stays) and os.path.isdir(tree.path) and not os.path.islink(tree.path):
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
    aside = kept_aside(spec)
    if missing and aside:
        note = f"There is no Codex sign-in at {', '.join(missing)}. An earlier run put this aside for you: {', '.join(aside)}."
        if len(missing) == len(aside) == 1:
            home = os.path.dirname(missing[0]) if os.path.basename(aside[0]) == "codex" else missing[0]
            if not os.path.lexists(home) and (os.path.lexists(os.path.dirname(home)) or os.path.basename(home) == "auth.json"):
                note += _Look({}, {}, Watch([]), [])._way_back(aside[0], home)
        util.tell_sign_in(note)


def kept_aside(spec):
    """What lies in the folders of settle, also of earlier runs."""
    aside = []
    for root in util.sign_in_roots(spec):
        for name in ("auth.json", "codex"):
            for path in sorted(glob.glob(os.path.join(glob.escape(root), "kept-sign-in-*", name))):
                with suppress(OSError):
                    if os.lstat(path).st_uid == os.geteuid():
                        aside.append(path)
    return aside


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

    def __init__(self, marks, places, watch, absent, everything=True):
        self.seen, self.aside = watch.seen, False   # aside: a whole folder was put aside
        self.marks, self.places, self.moved = marks, places, util.moved_folders(watch.folders)
        self.missing = [file for file, at in places.items() if not at.sound and file in watch.files]
        self.everything = everything   # the look before the archive: until then what is known by its looks only stays in the workspace
        self.numbered = set()   # the places of folders that were found by their number
        self.absent = absent   # the places where ajx knew of none, and there is none
        self.sums = {at.sum: file for file, at in places.items() if at.sum}
        for file, mark in self._all_marks() if self.seen else ():   # of two with the same content, the one that is gone
            if mark.sum not in self.sums or not places[file].sound:
                self.sums[mark.sum] = file
        # The person's own can be util.key_only.
        self.keys = any(not places[file].full and not (self.seen and file in marks) for file in watch.files)
        self.samples, self.found, self.closed = {}, [], []

    def _all_marks(self):
        return [(file, mark) for file, marks in self.marks.items() for mark in marks]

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
        folders = [folder]
        while folders:   # an agent can nest folders deeper than Python calls itself
            folder = folders.pop()
            try:
                info = os.lstat(folder)
                self._open(folder, info, 0o500)
                names = os.listdir(folder)
            except OSError:
                continue
            home, by_looks = self._whole_folder(folder, tree, info, names)
            if home:
                self.found.append(_Found(folder, info, 2 if by_looks else 0, home, folder=True))
                continue
            inner = []
            for name in sorted(names):
                path = os.path.join(folder, name)
                try:
                    entry = os.lstat(path)
                except OSError:
                    continue
                if stat.S_ISDIR(entry.st_mode):
                    inner.append(path)
                elif stat.S_ISREG(entry.st_mode) and 2 < entry.st_size <= LARGEST and not self._in_place(path, entry):
                    self._file(path, entry, tree)
            folders += reversed(inner)

    def _in_place(self, path, info):
        """A person can keep the sign-in in a folder where ajx looks."""
        return any(at.info and os.path.samestat(at.info, info) and os.path.realpath(path) == at.real for at in self.places.values())

    def find_folders(self, trees):
        """Note which folders of the person lie in trees by their number: no other is taken for one of them by its looks."""
        for tree in trees if self.moved else ():
            for at, folders, files in os.walk(tree.path):
                with suppress(OSError):
                    home = self._by_number(os.lstat(at), folders + files)
                    if home:
                        self.numbered.add(home)
                        folders.clear()

    def _by_number(self, info, names):
        """The place of the person's folder with this number. One that this process does not hold can be gone, and its number
        given to another folder: that one has no name of Codex in it."""
        number = util.folder_id(info)
        home = self.moved.get(number, "")
        return home if home and (util.held_folder(number) or _CODEX_NAMES & set(names)) else ""

    def _whole_folder(self, folder, tree, info, names):
        """(the place of the person's folder when `folder` is that one, moved here as a whole; whether by its looks). A copy,
        as one on another disk, has another number. As long as one is gone and was not found, a folder with a sign-in, with
        half of the names that were in it, or with two of the names that Codex uses is taken for it: what else is in it can
        be the person's only one too. The folder that ajx gave Codex looks the same, so its own top is asked that only when
        an agent put another folder in its place."""
        home, names = self._by_number(info, names), set(names)
        if home:
            return home, False
        if folder == str(tree.path) and tree.number in ("", util.folder_id(info)):
            return "", False
        try:
            data, _ = util.read_sign_in(os.path.join(folder, "auth.json"))
        except OSError:
            data = b""
        if not self.everything and tree.stays and not (_telling(data) and hashlib.sha256(data).digest() in self.sums):
            return "", False
        gone = sorted(self.moved.values()) or [os.path.dirname(file) for file in self.missing]
        gone = [home for home in gone if home not in self.numbered and home not in _TOLD
                and (not os.path.exists(home) or os.path.realpath(home) != home)]
        for home in gone if self.seen else ():
            noted = util.folder_names(home)
            if noted and 2 * len(noted & names) >= len(noted):
                return home, True
        if gone and len(names & (_OWN_NAMES if self.seen else _CODEX_NAMES)) > 1:
            return gone[0], True
        unknown = not gone
        if unknown:
            gone = [os.path.dirname(file) for file in self.absent if not os.path.lexists(os.path.dirname(file))]
        if not gone or unknown and not names & _OWN_NAMES:
            return "", False
        if not (looks_like_sign_in(data) or self.keys and util.key_only(data)) \
                or self._sample(tree.fixture, hashlib.sha256(data).digest()):
            return "", False
        return gone[0], True

    def _file(self, path, info, tree):
        one = _Found(path, info)
        if tree.home and path == os.path.join(tree.path, "auth.json"):
            one.given, one.home, one.rank = True, tree.home, 2
            if tree.home not in self.places or tree.home in self.absent:
                one.rank = 3   # ajx gave none
        for file, mark in self._all_marks():
            if os.path.samestat(mark.info, info):
                one.rank, one.home, one.given = 0, file, False
        if one.rank > 0 and _GITS_OWN.search(path):
            return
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
        if one.rank == 3 and (looks_like_sign_in(data) or self.keys and util.key_only(data)):
            one.rank = 2
        if one.rank == 2 and not one.given and not self.everything and tree.stays:
            return
        if one.rank in (1, 2) and not one.given and self._sample(tree.fixture, one.sum):
            return
        if one.rank < 3:
            self.found.append(one)

    def _sample(self, fixture, content):
        """The starting files hold a file with this content."""
        if fixture not in self.samples:
            found = self.samples[fixture] = set()
            for at, _, names in os.walk(fixture) if fixture else ():
                for name in names:
                    with suppress(OSError):
                        data, _ = util.read_sign_in(os.path.join(at, name))
                        if _telling(data):
                            found.add(hashlib.sha256(data).digest())
        return content in self.samples[fixture]

    def settle(self, spec, one, log):
        from . import runner
        with _LOCK:
            at = self.places.get(one.home)
            if one.given and at.sound and (self.seen or at.sum and at.sum == one.sum):
                return   # ajx's own clean-up takes it, when the agent needs it no more
            aside = _ASIDE.get(one.sum)
            # A second place of the person with the same content is no reason to delete the one that is gone.
            gone = one.rank < 2 and one.home and not (at and at.sound)
            same = [file for file, at in self.places.items() if at.sum == one.sum and (not gone or file == one.home)]
            if not one.folder and one.sum and (same or aside and os.path.lexists(aside)):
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
                    if one.folder:
                        raise RuntimeError(f"your own sign-in, with its whole folder {one.home}, may be at {one.path}; ajx could not move it "
                                           f"out of there: {exc.strerror or exc}.{self._way_back(one.path, one.home)}") from None
                    raise RuntimeError(f"your own sign-in may be at {one.path}; ajx could not move it out of there: {exc.strerror or exc}") from None
                raise RuntimeError(f"your own sign-in may be at {one.path}, and a whole copy of it at {to}; ajx could not remove the "
                                   f"first: {exc.strerror or exc}") from None
            _MADE.add(to)
            file, content = to, one.sum
            if one.folder:   # what lies in it is put aside with it
                file, content, self.aside = os.path.join(to, "auth.json"), b"", True
                _TOLD.add(one.home)
                with suppress(OSError):
                    data, _ = util.read_sign_in(file)
                    content = hashlib.sha256(data).digest() if _telling(data) else b""
            if content:
                _ASIDE[content] = file
            note = self._note(spec, one, to)
        log(note)
        util.tell_sign_in(note, first=one.folder)   # before what other attempts say of a file that belongs in it

    def _note(self, spec, one, to):
        """Tell the person what lies at `to` now, and how it gets back."""
        end = f" ajx did not delete it or take it into the reports: it is now at {to}"
        if os.path.realpath(to).startswith(_SHORT_LIVED):
            end += " (a restart can empty that folder)"
        home = one.home or (self.missing[0] if len(self.missing) == 1 else "")
        if not home and not self.missing:
            sound = [file for file, at in self.places.items() if at.sound]
            if not sound and self.absent:
                home = self.absent[0]
            elif len(sound) == 1 and not self.seen:
                home = sound[0]
        if one.folder:
            text = f"Your folder {home} was moved into a folder of the agent.{end}."
            if one.rank:
                text = f"There is no {home} any more, and a folder that looks like it was in a folder of the agent.{end}."
            if os.path.exists(home):
                return f"{text} There is another {home} now: look what is in both before you put it back."
            for other in kept_aside(spec):
                if os.path.basename(other) == "codex" and other not in _MADE:
                    # A kill came between the copy to another disk and the end of this one.
                    return (f"{text} An earlier run put aside {other}: this one can be what was left of it. Look what is in both, and put the "
                            f"whole one back to {home}.")
            return text + self._way_back(to, home)
        if not home and len(self.missing) > 1:
            return (f"Your Codex sign-ins are not in their place any more: {', '.join(self.missing)}. ajx found one, or a copy of one, in a "
                    f"folder of the agent.{end}. Look whose it is before you put it back.")
        if home and self.places[home].sound and (one.rank < 2 or one.given or not self.seen):
            return (f"A Codex sign-in in a folder of the agent is not the same as what lies at {home} now: Codex renewed one of the two, or "
                    f"somebody changed one.{end}. If Codex says that you are signed out, try this one: mv -i {_quoted(to)} "
                    f"{_quoted(home)}. If you do not need it, delete it.")
        if not home or self.places[home].sound:
            return ("A file in a folder of the agent is, or looks like, a Codex sign-in that is not the one you have now. "
                    f"It was {one.path}.{end}. If you do not need it, delete it.")
        if home in self.absent:
            return (f"A file in a folder of the agent looks like a Codex sign-in, and there is none at {home}. It was {one.path}.{end}. "
                    f"If it is not yours, delete it.{self._way_back(to, home)}")
        text = f"Your Codex sign-in is no longer at {home}. ajx found it, or a copy of it, in a folder of the agent.{end}."
        try:
            os.lstat(home)
            text = (f"What lies at {home} is not the Codex sign-in you had. ajx found that one, or a copy of it, in a folder of the "
                    f"agent.{end}.")
        except PermissionError:
            text = (f"ajx cannot look at {home}: an agent may have closed the folder (to open it: chmod u+rwx "
                    f"{_quoted(os.path.dirname(home))}). A Codex sign-in was in a folder of the agent.{end}. Do this only if yours is gone.")
        except OSError:
            pass
        if home in _TOLD:
            return f"{text} There is more than one of them: look which one is right before you put it back."
        _TOLD.add(home)
        if self.seen and home in self.marks and os.path.lexists(home):
            home = self.marks[home][-1].real   # past a link of the person's own, such as to a folder of settings
        if self.aside:
            return f"{text} Put the folder back first, then this file: mv -i {_quoted(to)} {_quoted(home)}"
        return text + self._way_back(to, home)

    def _way_back(self, source, home):
        """The command that puts source back to home. What an agent left in the way is a link: the person's own place was
        a folder (util.folder_marks)."""
        command, folder = f"mv -i {_quoted(source)} {_quoted(home)}", os.path.dirname(home)
        for place in self.moved.values():
            if os.path.islink(place) and place in (home, folder):
                made = f"mkdir -p {_quoted(folder)} && " if place == folder else ""
                return f" To put it back: rm {_quoted(place)} && {made}{command}"
        if not os.path.exists(folder):
            if os.path.islink(folder):   # the person's own link, to a folder that is gone
                folder = os.path.normpath(os.path.join(os.path.dirname(folder), os.readlink(folder)))
            command = f"mkdir -p {_quoted(folder)} && {command}"
        return f" To put it back: {command}"


def settle_reporter(spec, scratch, private=None, number="", watch=None):
    """settle for the folders of one report call: the private one that held its sign-in, and its working folder in
    the reports."""
    from . import spec as specmod
    watch = watch or Watch([])
    files, home = [*watch.files, *util.noted_sign_ins(spec)], ""
    if private and os.path.lexists(os.path.join(private, "auth.json")):   # it was there when the copy was made
        with suppress(KeyError, specmod.SpecError):
            auth = specmod.auth_for(spec, {"id": "reporter", "harness": spec["reporter"]["harness"], "auth": spec["reporter"].get("auth")})
            if hasattr(auth, "sign_in_source"):
                home = str(auth.sign_in_source())
                files.append(home)
    trees = [Tree(str(scratch))] + ([Tree(str(private), home=home, number=number)] if private else [])
    settle(spec, Watch(list(dict.fromkeys(files)), watch.folders, watch.seen), trees, everything=True)
