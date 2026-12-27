"""The bytes of the person's files, kept from before an attempt, so that what a command of the trial changes or removes in
their own folder can be put back (project_files.py sees it). ajx puts nothing back by itself.

    <state home>/ajx/kept/<id of the output folder>/      closed to others: it can hold secrets
        of                      the output folder
        all-<random>/f/<name>   the files as they were, while an attempt runs; marks: which, written last
        runs/<attempt>-<random>/<n>/<name>          what an attempt changed or removed, n for each folder that it lay in
        runs/<attempt>-<random>/by-hand/<n>/<name>  the same, where a cp could do harm
        runs/<attempt>-<random>/to                  those folders; back: when all was seen to be back once

The Go CLI does the same (internal/spec/kept.go), and each goes on with what the other left."""

import base64
import errno
import functools
import glob
import hashlib
import json
import os
import re
import secrets
import shlex
import shutil
import stat
import sys
import threading
import time
from contextlib import suppress
from pathlib import Path

from .util import now, own_folder, stop_requested, write_json

LIMIT = 2 << 30   # of bytes that are copied, for one look; a clone takes no room
SLOW = 3   # seconds
FORGOTTEN = 90 * 86400
# Written by an installer into the node_modules that it makes, and makes again.
INSTALLED = (".package-lock.json", ".modules.yaml", ".yarn-integrity", ".yarn-state.yml")
CACHE_TAG = b"Signature: 8a477f597d28d172789f06886806bc55"
_NAME = re.compile(r"(?:all|.+)-[0-9a-f]{8}", re.S)
_STATE = re.compile(r" (?:d [0-7]+|f [0-7]+ \d+ -?\d+ -?\d+ \d+)\Z", re.A)
_LOCKED = stat.UF_IMMUTABLE | stat.UF_APPEND | stat.SF_IMMUTABLE | stat.SF_APPEND   # macOS
_stores, _guard = {}, threading.Lock()


def home():
    """The folder of all stores, whether it is there or not; "" when nothing says where."""
    base = os.environ.get("XDG_STATE_HOME") or ""
    if not os.path.isabs(base):
        base = os.environ.get("HOME") or ""
        if not os.path.isabs(base):
            return ""
        base += "/.local/state"
    return os.path.join(os.path.realpath(base), "ajx", "kept")


def store(out):
    with _guard:
        return _stores.setdefault((home(), os.path.realpath(out)), Store(out))


def state_of(info):
    """It moves with each change of a file, also one that puts its size and time back. The time of a folder moves with each
    temporary file in it, so only its mode counts."""
    if stat.S_ISDIR(info.st_mode):
        return f"d {info.st_mode & 0o7777:o}"
    return f"f {info.st_mode & 0o7777:o} {info.st_size} {info.st_mtime_ns} {info.st_ctime_ns} {info.st_nlink}"


def write_records(path, head, pairs):
    """With NUL between the records: a name can hold anything else."""
    text = "\0".join([json.dumps(head), *(part for name, mark in pairs for part in (mark, name)), ""])
    try:
        with open(os.open(f"{path}.tmp", os.O_WRONLY | os.O_CREAT | os.O_TRUNC, 0o600), "wb") as handle:
            handle.write(os.fsencode(text))
        os.replace(f"{path}.tmp", path)
    except BaseException:
        Path(f"{path}.tmp").unlink(missing_ok=True)   # the attempt needs that room
        raise


def read_records(path):
    """(head, [(name, mark)]); the head ends with their number. ValueError for a damaged file."""
    parts = os.fsdecode(Path(path).read_bytes()).split("\0")
    head = json.loads(parts[0])
    if not isinstance(head, list) or not head or not isinstance(head[-1], int) or len(parts) != 2 * head[-1] + 2:
        raise ValueError("damaged")
    return head, list(zip(parts[2::2], parts[1::2]))


def _b64(text):
    return base64.b64encode(os.fsencode(text)).decode()


def _content(mark):
    """The part of a mark that stands for the bytes of a file; of a link, for those that it leads to."""
    if mark[:2] == "f ":
        return mark
    found = _STATE.search(mark) if mark[:2] == "l " else None
    return found[0][1:] if found and found[0][1] == "f" else ""


def _link_text(mark):
    return _STATE.sub("", mark[2:])


def _drop(path):
    """Removes a folder of ajx's own in the store, never through a link."""
    from .runner import _drop as drop   # it imports this module
    with suppress(OSError):
        if not os.path.islink(path):
            for list_of_it in ("marks", "to"):   # first: a stop half way leaves nothing that counts
                Path(f"{path}/{list_of_it}").unlink(missing_ok=True)
            drop(path)


class Store:
    """What is kept for one output folder. One ajx at a time works there: the lock of its reports sees to it."""

    def __init__(self, out):
        self.out = os.path.realpath(out)
        self.dir = f"{home()}/{_id(self.out)}"
        self.lock, self.have, self.begun, self.told, self.no_clone = threading.RLock(), {}, False, set(), set()
        self.open = set()   # attempts that have not looked again

    def once(self, what, text, say):
        if what not in self.told:
            self.told.add(what)
            say(text)

    def _begin(self, say):
        """Makes the folders, takes up what an ajx that was stopped left, and removes what nobody needs."""
        if self.begun:
            return
        place = home()
        if not place:
            raise OSError("HOME is not set to a full path")
        above = os.path.dirname(os.path.dirname(place))
        while not os.path.exists(above):
            above = os.path.dirname(above)
        if os.stat(above).st_uid not in (0, os.geteuid()):
            raise OSError(f"{above} belongs to another user")
        for folder in (os.path.dirname(place), place, self.dir, f"{self.dir}/runs"):
            os.makedirs(folder, 0o700, exist_ok=True)
            info = os.lstat(folder)
            if not stat.S_ISDIR(info.st_mode) or info.st_uid != os.geteuid():
                raise OSError(f"{folder} is a link or belongs to another user")
            if info.st_mode & 0o7777 != 0o700:
                os.chmod(folder, 0o700)
        own_folder(place, ours=True)   # a .env can be in it, and the home folder can be a git repository
        write_json(f"{self.dir}/of", [1, _b64(self.out)])
        waits = self.waits()
        for name in _alls(self.dir):
            path = f"{self.dir}/{name}"
            try:
                (_, folder, _), pairs = read_records(f"{path}/marks")
            except (FileNotFoundError, ValueError):   # a half one
                _drop(path)
                continue
            folder = os.fsdecode(base64.b64decode(folder))
            held = os.path.exists(f"{path}/held")
            if not waits and not held and all(_untouched(f"{folder}/{file}", state) for file, state in pairs):
                _drop(path)
                continue
            self.have.update({pair: f"{path}/f/{pair[0]}" for pair in pairs if os.path.lexists(f"{path}/f/{pair[0]}")})
            if not waits and not held:   # its attempt is gone, and nobody was told what it changed
                self.hold([name])
                say(f"NOTE an earlier run of this trial ended before ajx could see what it changed in {folder}. The files as they were before it "
                    f"lie in `{path}/f`. Delete `{path}` when you do not need them.")
        for name in os.listdir(f"{self.dir}/runs"):
            if name.endswith(".tmp") or _NAME.fullmatch(name) and not os.path.exists(f"{self.dir}/runs/{name}/to"):
                _drop(f"{self.dir}/runs/{name}")
        mine, roots = _runs(self.dir), set()
        for folder in mine:
            roots |= _roots(folder)
        # Not one by one: what an older one holds tells about a newer one, also of another trial.
        if all(_is_back(folder) for folder in _runs("") if folder in mine or roots & _roots(folder)):
            for folder in mine:
                self.drop_run(folder)
        self.begun = True
        with suppress(OSError):
            _sweep(place, self.dir)

    def waits(self):
        """An attempt has not looked again yet."""
        return any(Path(self.out).glob("runs/*/project-files"))

    def keep(self, look, say, attempt=""):
        """Sees to it that the bytes of all files of the look are at hand. What goes wrong stops no attempt: it is said."""
        with self.lock:
            timer = threading.Timer(SLOW, self.once, ("slow", "ajx first keeps a copy of your folder, so that what an attempt changes "
                                                      "there can be put back. This takes a moment.",
                                                      lambda text: print(text, file=sys.stderr, flush=True)))
            timer.daemon = True
            timer.start()
            try:
                self._begin(say)
                self.open.add(attempt)
                if left := _Copy(self, look).run():
                    size = max(1, sum(size for size, _ in left) // 10**6)
                    size = f"{size // 1000}.{size % 1000 // 100} GB" if size >= 1000 else f"{size} MB"
                    names = [look.plain(name) for _, name in sorted(left, key=lambda item: (-item[0], os.fsencode(item[1])))]
                    it = "it" if len(names) == 1 else "them"
                    self.once("left", f"NOTE ajx keeps no copy of {size} of your folder: {_some(names)}. Back {it} up if a "
                              f"command of the trial could change {it}.", say)
            except (OSError, ValueError) as exc:
                self.once("none", f"NOTE ajx can keep no copy of your folder in {home()}, so what a command of the trial changes there cannot be put back: "
                          f"{getattr(exc, 'strerror', None) or exc}", say)
            finally:
                timer.cancel()

    def lost(self, before, found, attempt):
        """Puts what the look before had and the folder has no more aside for the attempt: (its folder or "", the names of
        which ajx has no copy)."""
        with self.lock:
            if os.path.isdir(self.dir):
                self._begin(lambda text: None)   # an ajx that was stopped made it
            else:
                self.have = {}   # a command of the trial removed it
            return _Lost(self, before, found, attempt).run()

    def hold(self, names=None):
        """These copies stay, until a person removes them. False when there are none."""
        with suppress(OSError):
            for name in names or _alls(self.dir):
                Path(f"{self.dir}/{name}/held").touch(0o600)
        return bool(self.have and os.path.isdir(self.dir) and _alls(self.dir))

    def drop_run(self, folder):
        if os.path.dirname(folder) == f"{self.dir}/runs" and _NAME.fullmatch(os.path.basename(folder)):
            _drop(folder)

    def finish(self):
        """At the end of an ajx run: the copy of all goes, unless an attempt still has to look again."""
        with self.lock, suppress(OSError):
            if self.begun and not self.open and not self.waits():
                self.have, self.begun = {}, False
                for name in _alls(self.dir):
                    if not os.path.exists(f"{self.dir}/{name}/held"):
                        _drop(f"{self.dir}/{name}")
                _drop_empty(self.dir)


def _id(out):
    return hashlib.sha256(os.fsencode(out)).hexdigest()[:12]


def _untouched(path, state):
    """A file of a repository only has to be there: each commit changes some."""
    try:
        return state_of(os.stat(path)) == state or "/.git/" in path
    except OSError:
        return False


def _runs(store):
    """The folders of attempts in a store; "": in all of them."""
    return [path for path in glob.glob(f"{glob.escape(store or home())}{'' if store else '/*'}/runs/*") if _NAME.fullmatch(os.path.basename(path))]


def _roots(folder):
    try:
        return set(_read(folder)[1])
    except (OSError, ValueError, TypeError, IndexError):
        return set()


def _alls(folder):
    return [name for name in os.listdir(folder) if name.startswith("all-") and _NAME.fullmatch(name)]


def _some(names):
    return ", ".join(names[:5]) + (f" and {len(names) - 5} more" if len(names) > 5 else "")


def _drop_empty(folder):
    if not os.listdir(f"{folder}/runs") and not _alls(folder):
        os.unlink(f"{folder}/of")
        os.rmdir(f"{folder}/runs")
        os.rmdir(folder)


def _sweep(place, mine):
    """What no report tells of any more goes when it is 90 days old: reports can be moved, or lie on a disk that is not there now."""
    for ident in os.listdir(place):
        folder = f"{place}/{ident}"
        try:
            out = os.fsdecode(base64.b64decode(json.loads(Path(f"{folder}/of").read_text())[1]))
            if os.path.islink(folder) or ident != _id(out):
                continue   # none of ajx's
            for path, reports in [(f"{folder}/{name}", out) for name in _alls(folder)] + [
                    (f"{folder}/runs/{name}", f"{out}/runs/{name[:-9]}") for name in os.listdir(f"{folder}/runs") if _NAME.fullmatch(name)]:
                if not os.path.isdir(reports) and time.time() - os.lstat(path).st_mtime > FORGOTTEN:
                    _drop(path)
            if folder != mine and not os.path.isdir(out):
                _drop_empty(folder)
        except (OSError, ValueError, TypeError, IndexError):
            continue


@functools.cache
def _libc():
    import ctypes
    return ctypes.CDLL(None, use_errno=True)


class _Copy:
    """One round of copying: what is not at hand yet."""

    def __init__(self, store, look):
        self.store, self.look, self.dir, self.marks, self.left, self.copied = store, look, "", [], [], 0

    def run(self):
        look, have = self.look, self.store.have
        made = self._made_again()
        want = []
        for name, mark in look.marks.items():
            state = _content(mark)
            if state and (name, state) not in have and not look.quiet(name) and not (
                    made and any(name[:i] in made for i, c in enumerate(name) if c == "/")):
                want.append((int(state.split(" ")[2]), name, state))
        try:
            space = os.statvfs(self.store.dir)
            self.room = min(LIMIT, space.f_bavail * space.f_frsize // 4)
            for size, name, state in sorted(want, key=lambda item: (item[0], os.fsencode(item[1]))):   # many small ones before a large one
                state_now, fits = self._put(name, look.marks[name][0] == "l")
                if not fits:
                    self.left.append((size, name))
                elif state_now and state_now != state:   # it changed since the look
                    look.marks[name] = look.marks[name][:-len(state)] + state_now
            for repo, files in look.repos.items():
                self._repo(repo, files)
            if self.marks:
                write_records(f"{self.dir}/marks", [1, _b64(look.folder), len(self.marks)], self.marks)   # last: only now it counts
        except BaseException:
            for key in self.marks:
                have.pop(key, None)
            if self.dir:
                _drop(self.dir)
            raise
        return self.left

    def _made_again(self):
        """Folders whose maker says that it makes them again: an install, a virtual environment, a cache."""
        made = set()
        for name in self.look.marks:
            folder, _, base = name.rpartition("/")
            if base in INSTALLED and os.path.basename(folder) == "node_modules":
                made.add(folder)
            elif base == "pyvenv.cfg":
                made |= {at for at in self.look.marks if at.endswith("/site-packages") and os.path.dirname(os.path.dirname(os.path.dirname(at))) == folder}
            elif base == "CACHEDIR.TAG" and folder:
                with suppress(OSError), open(f"{self.look.folder}/{name}", "rb") as handle:
                    if handle.read(len(CACHE_TAG)) == CACHE_TAG:
                        made.add(folder)
        return made

    def _repo(self, repo, files):
        """A repository whole or not at all. Its objects come last: what names one is never newer than they are."""
        begun = len(self.marks)
        for name in sorted(files, key=lambda name: ("/objects/" in name, os.fsencode(name))):
            if files[name][0] == "d" or (name, files[name]) in self.store.have:
                continue
            now, fits = self._put(name, False)
            if not fits:
                for key in self.marks[begun:]:
                    os.unlink(self.store.have.pop(key))
                del self.marks[begun:]
                self.left.append((sum(int(state.split(" ")[2]) for state in files.values() if state[0] == "f"), repo))
                files.clear()
                return
            if now:
                files[name] = now

    def _put(self, name, link):
        """(the state of what was copied or "", False when it is too large)."""
        if stop_requested():
            raise KeyboardInterrupt
        if not self.dir:
            self.dir = f"{self.store.dir}/all-{secrets.token_hex(4)}"
            os.mkdir(self.dir, 0o700)
        source, target = f"{self.look.folder}/{name}", f"{self.dir}/f/{name}"
        if link:
            source = os.path.realpath(source)
        try:
            os.makedirs(os.path.dirname(target), 0o700, exist_ok=True)
            for _ in range(2):
                fd = os.open(source, os.O_RDONLY | os.O_NOFOLLOW | os.O_NONBLOCK | os.O_CLOEXEC)
                try:
                    info = os.fstat(fd)
                    if not stat.S_ISREG(info.st_mode):
                        return "", True
                    if not self._clone(fd, info, source, target):
                        if self.copied + info.st_size > self.room:
                            return "", False
                        self._bytes(fd, target)
                        self.copied += info.st_size
                    if state_of(os.fstat(fd)) == state_of(info) and os.lstat(target).st_size == info.st_size:
                        _attributes(target, info)
                        self.marks.append((name, state_of(info)))
                        self.store.have[name, state_of(info)] = target
                        return state_of(info), True
                    os.unlink(target)   # it was written just now
                finally:
                    os.close(fd)
        except OSError as exc:
            with suppress(OSError):
                os.unlink(target)
            if exc.errno in (errno.ENOSPC, errno.EDQUOT, errno.EROFS):
                raise
        with suppress(OSError):   # not gone: closed to this person, or written all the time
            self.left.append((os.lstat(source).st_size, name))
        return "", True

    def _clone(self, fd, info, source, target):
        """Lets the file system share the bytes, where it can."""
        if info.st_dev in self.store.no_clone:
            return False
        code = errno.ENOSYS
        if sys.platform == "darwin":
            import ctypes
            code = ctypes.get_errno() if _libc().clonefile(os.fsencode(source), os.fsencode(target), 1) else 0   # CLONE_NOFOLLOW
            if not code and info.st_flags & _LOCKED:
                os.chflags(target, 0)   # it could not be removed
        elif sys.platform == "linux":
            import fcntl
            into = os.open(target, os.O_WRONLY | os.O_CREAT | os.O_EXCL | os.O_CLOEXEC, 0o600)
            try:
                code = fcntl.ioctl(into, 0x40049409, fd)   # FICLONE
            except OSError as exc:
                code = exc.errno
            finally:
                os.close(into)
            if code:
                os.unlink(target)
        if code in (errno.EXDEV, errno.EOPNOTSUPP, errno.ENOTSUP, errno.ENOTTY, errno.ENOSYS):
            self.store.no_clone.add(info.st_dev)
        return not code

    def _bytes(self, fd, target):
        with open(os.open(target, os.O_WRONLY | os.O_CREAT | os.O_EXCL | os.O_CLOEXEC, 0o600), "wb") as into:
            while data := os.read(fd, 1 << 20):
                if stop_requested():
                    raise KeyboardInterrupt
                into.write(data)


def _attributes(path, info):
    """Only what differs: a clone of APFS has most of it, and each call costs there."""
    mine = os.lstat(path)
    other = (info.st_uid, info.st_gid) != (mine.st_uid, mine.st_gid)
    if other:
        with suppress(OSError):
            os.chown(path, info.st_uid, info.st_gid)
    if other or stat.S_IMODE(info.st_mode) != stat.S_IMODE(mine.st_mode):
        os.chmod(path, stat.S_IMODE(info.st_mode))
    if info.st_mtime_ns != mine.st_mtime_ns:
        os.utime(path, ns=(info.st_atime_ns, info.st_mtime_ns))


class _Lost:
    """What an attempt changed or removed, by the place where it lies for real."""

    def __init__(self, store, before, found, attempt):
        self.store, self.before, self.found, self.attempt = store, before, found, attempt
        self.missing, self.items = [], {}
        self.repos = {name: state for files in before.repos.values() for name, state in files.items()}

    def place(self, name):
        """(folder, name in it): behind a link that leads out it is another folder than the project's."""
        for i in range(len(name) - 1, 0, -1):
            if name[i] == "/" and name[:i] in self.before.real:
                return self.before.real[name[:i]], name[i + 1:]
        return self.before.folder, name

    def add(self, name, kind, value=""):
        self.items.setdefault(self.place(name), (name, kind, value))

    def file(self, name, state, at):
        with suppress(OSError):
            if state_of(os.lstat("/".join(at))) == state:
                return   # only the way to it is another one
        if (name, state) in self.store.have:
            self.items.setdefault(at, (name, "f", self.store.have[name, state]))
        else:
            self.missing.append(name)

    def run(self):
        marks, repos, torn = self.before.marks, self.repos, set()
        for name in self.found.lost:
            was, now = marks[name], self.found.marks.get(name)
            if was[0] == "f" or was[0] == "g" and name in repos:
                self.file(name, repos.get(name, was), self.place(name))
            elif was[0] == "g":
                self.missing.append(name)
            elif was[0] == "d" and now is not None and now[0] != "d":   # what is found below it now is another folder's
                for below, mark in marks.items():
                    if below.startswith(name + "/") and mark[0] == "f":
                        self.file(below, mark, self.place(below))
                torn |= {os.path.dirname(below) for below, mark in marks.items() if below.startswith(name + "/") and mark == "x"}
            elif was[0] == "l":
                if now is None or now[0] != "l" or _link_text(now) != _link_text(was):
                    self.add(name, "l", _link_text(was))
                if _content(was):
                    self.file(name, _content(was), os.path.split(self.before.real[name]))
            elif now is None and was[0] in "dx":
                if was[0] == "x":
                    torn.add(os.path.dirname(name))
                else:
                    self.add(name, "d")
        for repo in sorted(torn, key=os.fsencode):
            inside = [name for name in repos if name.startswith(repo + "/")]
            self.missing += [] if inside else [repo]
            for name in inside:
                if os.path.lexists("/".join(self.place(name))):
                    continue
                if repos[name][0] == "d":
                    self.add(name, "d")
                else:
                    self.file(name, repos[name], self.place(name))
        return self.write() if self.items else "", sorted(set(self.missing), key=os.fsencode)

    def write(self):
        folder = f"{self.store.dir}/runs/{self.attempt}-{secrets.token_hex(4)}"
        tmp = f"{folder}.tmp"
        os.mkdir(tmp, 0o700)
        try:
            roots, made, older = [], {}, _older(self.before.at)
            for (root, rel), (name, kind, value) in sorted(self.items.items(), key=lambda item: os.fsencode("/".join(item[0]))):
                if root not in roots:
                    roots.append(root)
                top = f"{tmp}/{'by-hand/' if _blocked(root, rel, kind) or _others(older, f'{root}/{rel}', kind, value) else ''}{roots.index(root)}"
                target, parent = f"{top}/{rel}", rel if kind == "d" else os.path.dirname(rel)
                os.makedirs(f"{top}/{parent}", 0o700, exist_ok=True)
                while parent:
                    made[f"{top}/{parent}"] = f"{root}/{parent}", name[:len(name) - len(rel)] + parent
                    parent = os.path.dirname(parent)
                made[top] = root, "."
                if kind == "f":
                    try:
                        os.link(value, target)
                    except OSError:   # a disk without a second name for a file
                        shutil.copy2(value, target)
                elif kind == "l":
                    os.symlink(value, target)
            for path in sorted(made, key=len, reverse=True):   # cp gives a folder that is there the mode and the time of this one
                # 0700: ajx has to read it. Where the person's lacks that, all in it is by hand.
                real, name = made[path]
                with suppress(OSError):
                    info = os.lstat(real)
                    if stat.S_ISDIR(info.st_mode):
                        _attributes(path, info)
                        os.chmod(path, info.st_mode & 0o7777 | 0o700)
                        continue
                mark = self.repos.get(name) or self.before.marks.get(name, "")
                os.chmod(path, int(mark[2:], 8) | 0o700 if mark[:2] == "d " else 0o755)
            write_json(f"{tmp}/to", [1, self.before.at, [_b64(root) for root in roots]])
            os.rename(tmp, folder)
        except BaseException:
            _drop(tmp)
            raise
        return folder


def _blocked(root, rel, kind):
    """In the person's folder something is in the way now: `cp` would fail there, or write through a link, also a hard one."""
    if os.path.realpath(root) != root:
        return True
    at = root
    for part in rel.split("/"):
        try:
            info = os.lstat(at)
        except OSError:
            return False   # nothing is there
        if not stat.S_ISDIR(info.st_mode) or info.st_mode & 0o700 != 0o700:
            return True
        at = f"{at}/{part}"
    try:
        info = os.lstat(at)
    except OSError:
        return False
    return not (kind == "f" and stat.S_ISREG(info.st_mode) and info.st_nlink == 1 or kind == "d" and stat.S_ISDIR(info.st_mode))


def _fails(exc):
    raise exc


def _read(folder):
    """What an attempt lost: (when it began, the folders, {place: (kept, kind, by hand)})."""
    head = json.loads(Path(f"{folder}/to").read_text())
    roots, items = [os.fsdecode(base64.b64decode(root)) for root in head[2]], {}
    for hand in ("", "by-hand/"):
        for i, root in enumerate(roots):
            top = f"{folder}/{hand}{i}"
            for path, folders, files in os.walk(top, onerror=_fails) if os.path.isdir(top) else ():
                for name in files + [name for name in folders if os.path.islink(f"{path}/{name}")]:
                    kept = f"{path}/{name}"
                    items[f"{root}{kept[len(top):]}"] = kept, "l" if os.path.islink(kept) else "f", bool(hand), root
                if not files and not folders:
                    items[f"{root}{path[len(top):]}"] = path, "d", bool(hand), root
    return head[1], roots, items


def _same(kept, kind, place):
    """Whether the place holds what was kept. The one answer to "is it back already"."""
    try:
        if kind != "f":
            return stat.S_ISDIR(os.lstat(place).st_mode) if kind == "d" else os.readlink(place) == os.readlink(kept)
        if os.path.islink(place) or os.path.getsize(place) != os.path.getsize(kept):
            return False
        with open(kept, "rb") as one, open(place, "rb") as two:
            while data := one.read(1 << 20):
                if data != two.read(1 << 20):
                    return False
        return True
    except OSError:
        return False


def _older(when):
    """{place: what attempts of any trial that began before then found there}: (kept, kind, when all of that one was back). Not of one that was all back by
    then: what lay there since is the person's work."""
    older = {}
    for folder in _runs(""):
        with suppress(OSError, ValueError, TypeError, IndexError):
            began, _, items = _read(folder)
            back = Path(f"{folder}/back")
            settled = back.read_text()[4:] if back.exists() else ""
            for place, (kept, kind, _, _) in items.items() if began < when and not "" < settled < when else ():
                older.setdefault(place, []).append((kept, kind, settled))
    return older


def _others(older, place, kind, value):
    """Those that are not the same as value: a file in the store, or where a link leads."""
    return [one for one in older.get(place, ()) if one[1] != kind or not (
        kind == "d" or (os.readlink(one[0]) == value if kind == "l" else _same(one[0], kind, value)))]


def _todo(folder):
    """What is not back yet: (what one cp puts back, what is left to a hand, what an older attempt has another copy of). The
    older one counts, for the newer can be the damage: no cp may write it over the older. That all is back is noted once, with
    the time: what the person changes after that is theirs. "old": for some of it an older attempt's is back."""
    if os.path.exists(f"{folder}/back"):
        return [], [], []
    when, _, items = _read(folder)
    older, plain, hand, later, strict, whole = _older(when), [], [], [], True, True   # whole: one cp may take all that is not by hand
    for place, (kept, kind, by_hand, root) in items.items():
        if _same(kept, kind, place):
            continue
        strict = False
        if others := _others(older, place, kind, os.readlink(kept) if kind == "l" else kept):
            whole = whole and by_hand
            if not any(settled for _, _, settled in others):   # the person put the older one back since
                later.append(place)
        elif by_hand or _blocked(root, place[len(root) + 1:], kind):
            whole = whole and by_hand
            hand.append(place)
        else:
            plain.append(place)
    if not plain and not hand and not later:
        with suppress(OSError):
            Path(f"{folder}/back").write_text(("all " if strict else "old ") + now())
    return (plain, hand, later) if whole else ([], plain + hand, later)


def _is_back(folder):
    with suppress(OSError, ValueError, TypeError, IndexError):
        _todo(folder)
        return Path(f"{folder}/back").read_text().startswith("all")
    return False


def words(records):
    """What a person is told of what these attempts changed: how to put it back, and of what ajx has no copy. Only folders of
    this person's own store count, whatever a record says."""
    from .project_files import _plain
    cps, count, hands, hand, later, missing, more, stays, place = [], 0, [], set(), set(), [], 0, None, home()
    for record in sorted((record for record in records if isinstance(record, dict)), key=lambda record: str(record.get("since"))):
        for folder in record.get("kept") or []:
            try:
                if os.path.dirname(os.path.dirname(os.path.dirname(folder))) != place:
                    continue
                plain, by_hand, others = _todo(folder)
                _, roots, items = _read(folder)
            except (OSError, ValueError, TypeError, IndexError):
                continue
            if plain:
                count += sum(not item[2] for item in items.values())
                cps += [f"{'' if os.path.isdir(root) else f'mkdir -p {shlex.quote(root)} && '}cp -Rpf {shlex.quote(f'{folder}/{i}/.')} {shlex.quote(root + '/')}"
                        for i, root in enumerate(roots) if os.path.isdir(f"{folder}/{i}")]
            hands += [folder] if by_hand else []
            hand |= set(by_hand)
            later |= set(others)
        lost = record.get("no_copy") or {}
        missing += [name for name in lost.get("files") or [] if name not in missing]
        more = max(more, (lost.get("count") or 0) - len(lost.get("files") or []))
        held = record.get("stays") or {}
        if held and os.path.dirname(held["in"]) == place and os.path.isdir(held["in"]) and _alls(held["in"]):
            stays = held
    said = []
    if cps:
        said.append(f"ajx kept what was there before ({count} file{'s' * (count != 1)}), and puts nothing back by itself: this also writes over what "
                    f"you changed there yourself since. To put it back: `{' && '.join(cps)}`.")
    if hand:
        said.append(f"To put back by hand from `{hands[0] if len(hands) == 1 else place}`, for a link, a folder or a closed folder is in the way "
                    f"there now: {_some([_plain(name) for name in sorted(hand, key=os.fsencode)])}.")
    if later:
        said.append(f"A later attempt found other content there than the first one. In case that was your own edit, it lies in `{place}`: "
                    f"{_some([_plain(name) for name in sorted(later, key=os.fsencode)])}.")
    if missing:
        said.append(f"ajx has no earlier copy of {_some(missing + [''] * more)}.")
    if stays:
        said.append(f"{stays['why']}, so ajx removed none of its copies: your files as they were before lie in `{stays['in']}`. Delete that folder when you "
                    "do not need them.")
    return " ".join(said)
