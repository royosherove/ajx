"""The bytes of the person's files, kept from before an attempt, so that what a command of the trial changes or removes in
their own folder is not lost (project_files.py sees it). ajx brings nothing back by itself, and never writes over anything.

    <state home>/ajx/kept/<id of the output folder>/      closed to others: it can hold secrets
        of                      the output folder
        all-<random>/f/<name>   the files as they were, while an attempt runs; marks: which, written last
        runs/<attempt>-<random>/<n>/<name>   what an attempt changed or removed, n for each folder that it lay in; to: those folders

The Go CLI does the same (internal/spec/kept.go), and each goes on with what the other left."""

import base64
import collections
import errno
import functools
import glob
import hashlib
import json
import os
import re
import secrets
import shlex
import stat
import sys
import threading
import time
from contextlib import suppress
from pathlib import Path

from .util import stop_requested, write_json, wrote

FEW = 200 << 20   # bytes of commits, for a disk without links to them
LIMIT = 2 << 30   # of bytes that are copied, for one look; a clone takes no room
SLOW = 3   # seconds
DISK_STEP = 0.012   # a kernel stamps files at most every 10 ms
FORGOTTEN = 90 * 86400
# Written by an installer into the node_modules that it makes, and makes again.
INSTALLED = (".package-lock.json", ".modules.yaml", ".yarn-integrity", ".yarn-state.yml")
CACHE_TAG = b"Signature: 8a477f597d28d172789f06886806bc55"
_NAME = re.compile(r"(?:all|.+)-[0-9a-f]{8}", re.S)
_STATE = re.compile(r" (?:d [0-7]+|f [0-7]+ \d+ -?\d+ -?\d+ \d+)\Z", re.A)
_LOCKED = stat.UF_IMMUTABLE | stat.UF_APPEND | stat.SF_IMMUTABLE | stat.SF_APPEND   # macOS
NO_COPY = "-"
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
    return store_at(os.path.realpath(out))


def store_at(out):
    """store() for the path that a store or an attempt has on record: a link can stand there now, and lead to the renamed folder."""
    with _guard:
        return _stores.setdefault((home(), out), Store(out, real=False))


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
        wrote(path)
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


def _written_at(state):
    return int(state.split(" ")[4]) / 1e9


def _state_at(path):
    try:
        return state_of(os.lstat(path))
    except OSError:
        return ""


def _size(state):
    return int(state.split(" ")[2])


def _link_text(mark):
    return _STATE.sub("", mark[2:])


def _drop(path):
    """Removes a folder of ajx's own in the store, never through a link."""
    from .runner import _drop as drop   # it imports this module
    with suppress(OSError):
        if not os.path.islink(path):
            if (os.path.basename(os.path.dirname(path)) == "runs" or os.path.basename(path) == "reports") and not path.endswith(".tmp"):
                os.rename(path, f"{path}.tmp")   # first: a stop half way leaves nothing that counts
                path += ".tmp"
            Path(f"{path}/marks").unlink(missing_ok=True)
            drop(path)


class Store:
    """What is kept for one output folder. One ajx at a time works there: the lock of its reports sees to it."""

    def __init__(self, out, real=True):
        self.out = os.path.realpath(out) if real else out
        self.dir = f"{home()}/{_id(self.out)}"
        self.lock, self.have, self.begun, self.told, self.no_clone = threading.RLock(), {}, False, set(), set()
        self.open = set()   # attempts that have not looked again
        self.held = False   # also when that cannot be written down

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
        Path(f"{self.dir}/.gitignore").write_text("*\n")   # the home can be a repository, and a copy a .env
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
            held, away = os.path.exists(f"{path}/held"), in_another(path, folder, "f")
            if not waits and not held and not away and all(_untouched(f"{folder}/{file}", state) for file, state in pairs):
                _drop(path)
                continue
            self.have.update({pair: f"{path}/f/{pair[0]}" for pair in pairs if os.path.lexists(f"{path}/f/{pair[0]}")})
            if not waits and not held:   # its attempt is gone, and nobody was told what it changed
                self.hold([name])
                say(f"NOTE an earlier run of this trial ended before ajx looked again. {away}" if away else
                    f"NOTE an earlier run of this trial ended before ajx could see what it changed in {folder}. The files as they were before it "
                    f"lie in `{path}/f`. Delete `{path}` when you do not need them.")
        for name in os.listdir(f"{self.dir}/runs"):
            path = f"{self.dir}/runs/{name}"   # .put: an ajx put-back makes something there now, or was killed
            if name.endswith(".tmp") or name.endswith(".put") and time.time() - os.lstat(path).st_mtime > 86400:
                _drop(f"{self.dir}/runs/{name}")
            elif _NAME.fullmatch(name):
                with suppress(OSError, ValueError, TypeError, IndexError):
                    units, away = _read(f"{self.dir}/runs/{name}")
                    if not _missing_of(away) and all(unit.is_back(place, strict=True) for place, unit in units.items()):
                        self.drop_run(f"{self.dir}/runs/{name}")   # the same bytes stand in the project
        self.begun = True
        with suppress(OSError):
            _sweep(place, self.dir, say)

    def waits(self):
        """An attempt has not looked again yet."""
        return bool(self.looks())

    def runs(self):
        """The folder of the attempts. A link in its place counts when it was there before the first second name: one that came later leads
        elsewhere, and nothing goes through it."""
        return self.linked_runs() or f"{self.out}/runs"

    def linked_runs(self):
        """Where that link leads, "" when none counts."""
        to, noted = os.path.realpath(f"{self.out}/runs"), None
        with suppress(OSError):
            noted = os.fsdecode(Path(f"{self.dir}/reports/linked").read_bytes())
        return "" if to == f"{self.out}/runs" or noted != to and os.path.isdir(f"{self.dir}/reports") else to

    def note_runs(self, runs):
        """Writes down where that link leads."""
        if runs != f"{self.out}/runs" and not os.path.lexists(f"{self.dir}/reports/linked"):
            with suppress(OSError):
                Path(f"{self.dir}/reports/linked").write_bytes(os.fsencode(runs))

    def at(self, name):
        """Where the reports of an attempt lie, or one of OUT_FILES."""
        from .kept_reports import OUT_FILES   # it imports this module
        return f"{self.out}/{name}" if name in OUT_FILES else f"{self.runs()}/{name}"

    def holds_attempts(self):
        """What lies beside them in the store says something about these only. Who deletes them as ajx says can leave it there."""
        return bool(glob.glob(f"{glob.escape(self.dir)}/reports/runs/*"))

    def looks(self):
        """The first looks of those attempts, by their files: in the reports, or in the store when these are gone."""
        from .kept_reports import token_of   # it imports this module
        stored = Path(f"{self.dir}/reports").glob("runs/*/project-files")
        return sorted(Path(self.out).glob("runs/*/project-files")) + sorted(
            path for path in stored if not os.path.lexists(f"{(there := f'{self.out}/runs/{path.parent.name}')}/state.json") or token_of(there) != token_of(path.parent))   # or one of another project

    def closes(self, attempt):
        """The attempt has looked again. The second name of its look goes first, else it would come back."""
        self.open.discard(attempt)
        if home():
            Path(f"{self.dir}/reports/runs/{attempt}/project-files").unlink(missing_ok=True)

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
                self._begin(lambda text: print(text, file=sys.stderr))   # an ajx that was stopped made it
            else:
                self.have = {}   # a command of the trial removed it
            return _Lost(self, before, found, attempt).run()

    def set_aside(self, attempt, project, names):
        """Looks for names of the project, which now stands at project, in what an earlier look of this attempt put aside: (the folders that have
        some of them, those of which there is no copy)."""
        found = []
        for folder in sorted(glob.glob(f"{glob.escape(self.dir)}/runs/*")) if names else ():
            if _NAME.fullmatch(os.path.basename(folder)) and os.path.basename(folder)[:-9] == attempt:
                with suppress(*_DAMAGED):
                    units = _read(folder, project if _of_folder(folder, project) else "")[0]
                    left = [name for name in names if not any(f"{project}/{name}" in (unit.parts or ()) or f"{project}/{name}/".startswith(f"{place}/") for place, unit in units.items())]
                    if len(left) < len(names):
                        names = left
                        found.append(folder)
        return found, names

    def hold(self, names=None):
        """These copies stay, until a person removes them. False when there are none."""
        self.held = self.held or not names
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
            if self.begun and not self.held and not self.open and not self.waits():
                self.have, self.begun = {}, False
                for name in _alls(self.dir):
                    if not os.path.exists(f"{self.dir}/{name}/held"):
                        _drop(f"{self.dir}/{name}")
                _drop_empty(self.dir)


def _id(out):
    return hashlib.sha256(os.fsencode(out)).hexdigest()[:12]


def _untouched(path, state):
    try:
        return state_of(os.stat(path)) == state
    except OSError:
        return False


def _alls(folder):
    return [name for name in (os.listdir(folder) if os.path.isdir(folder) else ()) if name.startswith("all-") and _NAME.fullmatch(name)]


def _some(names):
    return ", ".join(names[:5]) + (f" and {len(names) - 5} more" if len(names) > 5 else "")


def _drop_empty(folder):
    with suppress(OSError):   # a copy apart lies there
        os.rmdir(f"{folder}/apart")
    if not os.listdir(f"{folder}/runs") and not _alls(folder) and not os.path.lexists(f"{folder}/reports") and not os.path.lexists(f"{folder}/apart"):
        Path(f"{folder}/.gitignore").unlink(missing_ok=True)
        os.unlink(f"{folder}/of")
        os.rmdir(f"{folder}/runs")
        os.rmdir(folder)


def _sweep(place, mine, say):
    """What no report tells of any more goes when it is 90 days old: reports can be moved, or lie on a disk that is not there now."""
    for ident in os.listdir(place):
        folder = f"{place}/{ident}"
        try:
            out = os.fsdecode(base64.b64decode(json.loads(Path(f"{folder}/of").read_text())[1]))
            if os.path.islink(folder) or ident != _id(out):
                continue   # none of ajx's
            for path, reports in [(f"{folder}/{name}", out) for name in [*_alls(folder), *(["reports"] if os.path.isdir(f"{folder}/reports") else [])]] + [
                    (f"{folder}/runs/{name}", f"{out}/runs/{name[:-9]}") for name in os.listdir(f"{folder}/runs") if _NAME.fullmatch(name)] + [
                    (path, "") for path in glob.glob(f"{glob.escape(folder)}/apart/*")]:   # of these the days are counted from the start
                if os.path.islink(path):
                    continue
                gone = Path(f"{path}/gone")
                if os.path.isdir(reports):
                    gone.unlink(missing_ok=True)
                elif not gone.exists():
                    gone.touch(0o600)   # the days are counted from now on
                elif time.time() - gone.stat().st_mtime <= FORGOTTEN:
                    continue
                elif os.path.basename(path).startswith("all-") and not os.path.lexists(f"{path}/held"):   # nobody was told of them
                    Path(f"{path}/held").touch(0o600)
                    os.utime(gone)
                    say(f"NOTE an ajx was killed in `{out}`, and nobody looked since. The files of the project as they were then lie in `{path}/f`. Take what you need: ajx deletes them in 90 days.")
                else:
                    _drop(path)
            if folder != mine and not os.path.isdir(out):
                _drop_empty(folder)
        except (OSError, ValueError, TypeError, IndexError):
            continue


@functools.cache
def _libc():
    import ctypes
    return ctypes.CDLL(None, use_errno=True)


def _clone(fd, source, target):
    """0 when the two share their bytes now, else the error's number, and there is no target."""
    code = errno.ENOSYS
    if sys.platform == "darwin":
        import ctypes
        code = ctypes.get_errno() if _libc().clonefile(os.fsencode(source), os.fsencode(target), 1) else 0   # CLONE_NOFOLLOW
        if not code and os.fstat(fd).st_flags & _LOCKED:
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
    return code


class _Copy:
    """One round of copying: what is not at hand yet."""

    def __init__(self, store, look):
        self.store, self.look, self.dir, self.marks, self.left, self.copied, self.began = store, look, "", [], [], 0, time.time()
        self.links = False   # nobody writes to these files again, so a second name does where there is no clone

    def run(self):
        look, have = self.look, self.store.have
        made = self._made_again()

        def skip(name):
            return look.quiet(name) or made and any(name[:i] in made for i, c in enumerate(name) if c == "/")
        want = []
        for name, mark in look.marks.items():
            state = _content(mark)
            if state and (name, state) not in have and not skip(name):
                want.append((_size(state), name, state))
        try:
            space = os.statvfs(self.store.dir)
            self.room = min(LIMIT, space.f_bavail * space.f_frsize // 4)
            for size, name, state in sorted(want, key=lambda item: (item[0], os.fsencode(item[1]))):   # many small ones before a large one
                state_now, fits = self._put(name, look.marks[name][0] == "l")
                if not fits:
                    self.left.append((size, name))
                elif state_now and state_now != state:   # it changed since the look
                    look.marks[name] = look.marks[name][:-len(state)] + state_now
            self._databases(skip)
            for repo, files in look.repos.items():
                self._repo(repo, files)
            self.links = True
            for name, state in sorted(look.reports.items(), key=lambda item: os.fsencode(item[0])):
                if state != NO_COPY and (name, state) not in have:
                    said = len(self.left)
                    now, fits = self._put(name, False)
                    for wait in range(6):   # another ajx can write it anew just now
                        there = ""
                        with suppress(OSError):
                            there = state_of(os.lstat(f"{look.folder}/{name}"))
                        if now or not fits or there in ("", state):
                            break
                        del self.left[said:]
                        if wait == 5:
                            del look.reports[name]   # that one sees to it
                            break
                        time.sleep(0.005)
                        state = there
                        now, fits = self._put(name, False)
                    if name not in look.reports:
                        continue
                    self.left += [] if fits else [(_size(state), name)]
                    if now or os.path.lexists(f"{look.folder}/{name}"):
                        look.reports[name] = now or NO_COPY
                    else:
                        del look.reports[name]
            if self.marks:
                write_json(f"{self.dir}/{FOLDER_FILE}", {"dev": look.dev, "ino": look.ino})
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

    def _databases(self, skip):
        """Sees to it that the files of a database are of one moment: none changed between the first copy and the last."""
        marks, have, folder = self.look.marks, self.store.have, self.look.folder

        def head(name):
            return _head(f"{folder}/{name}")
        for base, parts in databases_in(marks, head).items():
            if skip(base):
                continue
            place = base[:len(base) - len(os.path.basename(base))]
            begun, tries = time.time(), 0
            while True:
                if stop_requested():
                    raise KeyboardInterrupt
                now = {}
                with suppress(OSError), os.scandir(f"{folder}/{place}") as entries:
                    for entry in entries:
                        with suppress(OSError):
                            if entry.is_file(follow_symlinks=False):
                                now[place + entry.name] = state_of(os.lstat(entry.path))
                of = databases_in(now, head).get(base, set()) | ({base} & now.keys())   # alone, when its program ended just now
                for name in parts - now.keys():
                    marks.pop(name, None)   # gone since the look
                whole = all(holds_nothing(name) or marks.get(name) == now[name] and (name, now[name]) in have for name in of)
                last = max((_written_at(now[name]) for name in of if not holds_nothing(name)), default=0)
                if whole and last > self.began - 2 * DISK_STEP:   # a disk counts times in steps: what was written again within one step, only the bytes tell
                    time.sleep(min(DISK_STEP, max(0, last + DISK_STEP - time.time())))   # the disk's clock can be ahead by hours
                    whole = all(holds_nothing(name) or _same(have[name, now[name]], f"{folder}/{name}") and _state_at(f"{folder}/{name}") == now[name] for name in of)
                tries += 1
                give_up = not whole and tries > 4 and time.time() - begun > 1
                if whole or give_up:
                    self.left[:] = [one for one in self.left if one[1] not in of] + ([(sum(_size(now[name]) for name in of), base)] if give_up else [])
                if whole:
                    break
                for name in of:
                    key = name, marks.get(name)
                    if key in self.marks:
                        self.marks.remove(key)
                        os.unlink(have[key])
                    have.pop(key, None)
                    if not give_up and (state := self._put(name, False)[0]):
                        marks[name] = state
                if give_up:
                    break

    def _repo(self, repo, files):
        """A repository whole or not at all. Its objects come last: what names one is never newer than they are."""
        begun = len(self.marks)
        for name in sorted(files, key=lambda name: ("/objects/" in name, os.fsencode(name))):
            if files[name][0] in "dl-" or (name, files[name]) in self.store.have:
                continue
            now, fits = self._put(name, False)
            if not fits:
                for key in self.marks[begun:]:
                    os.unlink(self.store.have.pop(key))
                del self.marks[begun:]
                self.left.append((sum(_size(state) for state in files.values() if state[0] == "f"), repo))
                files.update({name: NO_COPY for name, state in files.items() if state[0] != "d"})   # what of it is gone later is said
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
                    if not self._clone(fd, info, source, target) and not (self.links and _linked(source, target)):
                        if self.copied + info.st_size > self.room:
                            return "", False
                        self._bytes(fd, target, info.st_size)
                        self.copied += info.st_size
                    if self.links and os.path.samestat(os.fstat(fd), os.lstat(target)):
                        info = os.fstat(fd)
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
        try:   # closed to this person, or written all the time
            self.left.append((os.lstat(source).st_size, name))
        except OSError:
            if not link:
                self.look.marks.pop(name, None)   # gone since the look, so no command of the trial took it
        return "", True

    def _clone(self, fd, info, source, target):
        """Lets the file system share the bytes, where it can."""
        if info.st_dev in self.store.no_clone:
            return False
        code = _clone(fd, source, target)
        if code in (errno.EXDEV, errno.EOPNOTSUPP, errno.ENOTSUP, errno.ENOTTY, errno.ENOSYS):
            self.store.no_clone.add(info.st_dev)
        return not code

    def _bytes(self, fd, target, size):
        with open(os.open(target, os.O_WRONLY | os.O_CREAT | os.O_EXCL | os.O_CLOEXEC, 0o600), "wb") as into:
            while size > 0 and (data := os.read(fd, min(size, 1 << 20))):   # no more than it had: it can grow all the time
                if stop_requested():
                    raise KeyboardInterrupt
                into.write(data)
                size -= len(data)


def _linked(source, target):
    with suppress(OSError):
        os.link(source, target)
        return True
    return False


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
        self.missing, self.items, self.no_repo = [], {}, set()   # no_repo: repositories without a copy
        self.pages = set()   # of reports, in which the person wrote
        self.refs = []   # (repository, ref, its commit, the text of a stash, and the folder of its files) that nothing leads to any more
        self.in_repos = {name: state for files in before.repos.values() for name, state in files.items()}
        self.repos = {name: state for name, state in self.in_repos.items() if state != NO_COPY}
        self.git_repos = git_repos(self.in_repos)

    def place(self, name):
        """(folder, name in it): behind a link that leads out it is another folder than the project's."""
        if name[0] == "/":   # the repository of a worktree or a submodule
            return os.path.split(name)
        for i in range(len(name) - 1, 0, -1):
            if name[i] == "/" and name[:i] in self.before.real:
                return self.before.real[name[:i]], name[i + 1:]
        return self.before.folder, name

    def add(self, name, kind, value=""):
        self.items.setdefault(self.place(name), (name, kind, value))

    def file(self, name, state, at=None):
        if os.path.lexists(self.store.have.get((name, state), "")):   # a command of the trial can have removed it
            self.items.setdefault(at or self.place(name), (name, "f", self.store.have[name, state]))
        else:
            self.missing.append(name)

    def there(self, name):
        return os.path.lexists("/".join(self.place(name)))

    def went_on(self, name):
        """An ajx worked on the attempt that this file lay in since the first look, and takes files away itself, or moved it to replaced/."""
        from .kept_reports import attempt_in, last_time   # it imports this module
        root, rel = self.place(name)
        path = f"{root}/{rel}"
        while rel := os.path.dirname(rel):
            if os.path.dirname(f"{root}/{rel}") == self.store.runs() and any(
                    os.path.lexists(f"{moved}{path[len(root) + 1 + len(rel):]}") for moved in Path(f"{self.store.out}/replaced").glob("*") if moved.name.startswith(os.path.basename(rel) + "-")):
                return True
            if attempt_in(f"{root}/{rel}") is not None:
                return last_time(f"{root}/{rel}") > f'"{self.before.at}'
        return False

    def comes_again(self, name):
        """The folder of an attempt of this trial. kept_reports.py puts it back, without what ajx did not write there."""
        return os.path.dirname("/".join(self.place(name))) == self.store.runs()

    def beside(self):
        """What is gone from a repository of git that is there, and that git does not remove by itself: {a name that says it: its
        files}. Also of one inside another, as a submodule's, or the entry of a worktree. What one is, its content tells."""
        names, repos, gone, lost = self.in_repos, self.git_repos, {}, {}
        for repo in repos:
            outer = os.path.dirname(repo)
            while outer and outer not in repos and outer != repo_of(repo):   # one of Jujutsu holds one of git
                outer = os.path.dirname(outer)
            entry = f"{repo}/commondir" in names
            part_gone = any(not self.there(f"{repo}/{part}") for part in (("HEAD",) if entry else REPO_PARTS[".git"]))
            if part_gone and (self.there(repo) or outer and self.there(outer) and self.misses(repo)):
                gone[repo] = [name for name in names if name == repo or name.startswith(repo + "/")]
        for name in names:
            if names[name][0] == "d" or name in self.before.marks or name[0] == "/":
                continue
            repo = os.path.dirname(name)
            while repo and repo not in repos:
                repo = os.path.dirname(repo)
            if repo and repo not in gone and not GOES.fullmatch(name[len(repo):]) and not self.there(name) and self.there(repo):
                top = f"{repo}/{name[len(repo) + 1:].split('/')[0]}"
                if self.there(top) or top in self.before.marks:
                    gone[name] = [name]
                else:
                    lost[top] = True
        gone |= {top: [name for name in names if name.startswith(top + "/")] or [top] for top in lost}
        unread = {*self.before.missing, *self.found.missing}
        return {} if "." in unread else {name: files for name, files in gone.items() if not any(name.startswith(f"{folder}/") for folder in unread)}

    def misses(self, repo):
        """The entry of a worktree is of no use when that was removed too, as `git worktree remove` does, and it was not in
        the project's folder; but a submodule of it has its commits there."""
        name = f"{repo}/gitdir"
        if name not in self.repos or any(other.startswith(repo + "/") for other in self.git_repos):
            return True
        gitdir, entry = self.store.have.get((name, self.repos[name]), ""), f"{self.before.folder}/{repo}"
        at = worktree_of(gitdir, entry)
        return _of_worktree(gitdir, entry) or not os.path.lexists(at) and at.startswith(self.before.folder + "/") and at[len(self.before.folder) + 1:] in self.before.marks

    def run(self):
        from .project_files import commits_gone
        marks, found, torn, databases = self.before.marks, self.found.marks, set(), set()

        files = marks | {name: mark for name, mark in found.items() if name not in marks and mark[:2] == "f " and _size(mark)}
        bases = databases_in(files, lambda name: _head(self.store.have.get((name, marks.get(name))) or f"{self.before.folder}/{name}"))
        base_of = self.base_of = {name: base for base, parts in bases.items() for name in parts}

        def changed(name, state, at=None):
            with suppress(OSError):
                place = "/".join(at or self.place(name))
                now_is, copied = state_of(os.lstat(place)), self.store.have.get((name, state))
                if now_is == state or linked_only(state, now_is) and (not copied or _same(copied, place)):
                    return   # only the way to it is another one, or it got another name
            if name not in base_of:
                self.file(name, state, at)
            elif not holds_nothing(name) and not (is_idle(self.store.have.get((name, state), "")) and is_idle("/".join(at or self.place(name)))):
                databases.add(base_of[name])

        filled = {os.path.dirname(name) for name in marks if not self.before.quiet(name)}
        for name in self.found.lost:
            was, now = marks[name], found.get(name)
            if was[0] == "f" or was[0] == "g" and name in self.repos:
                changed(name, self.repos.get(name, was))
            elif was[0] == "g":
                self.missing += [] if os.path.lexists("/".join(self.place(name))) else [name]   # a link led there, and only that is gone
            elif was[0] == "d" and now is not None and now[0] != "d":   # what is found below it now is another folder's
                for below, mark in marks.items():
                    if below.startswith(name + "/") and mark[0] == "f":
                        changed(below, mark)
                    elif below.startswith(name + "/") and mark == "x":
                        torn.add(os.path.dirname(below))
            elif was[0] == "l":
                if now is None or now[0] != "l" or _link_text(now) != _link_text(was):
                    self.add(name, "l", _link_text(was))
                if _content(was):
                    changed(name, _content(was), os.path.split(self.before.real[name]))
            elif now is None and was[0] == "x":
                torn.add(os.path.dirname(name))
            elif now is None and was[0] == "d" and name not in filled:   # what was in it brings it back, or has no copy
                self.add(name, "d")
        for base, parts in bases.items():   # what a server of the trial wrote to a database is in a new file beside it at first
            if base in databases or any(name not in marks and not holds_nothing(name) and not is_idle(f"{self.before.folder}/{name}") for name in parts):
                for name in parts & marks.keys():   # all of it
                    self.file(name, marks[name])
        for name, state in self.repos.items():   # git writes an object once: other bytes in it are damage
            once = WRITTEN_ONCE.search(name) if state[0] == "f" else None
            if once and name[:once.start()] not in torn and (name, state) in self.store.have:
                place = "/".join(self.place(name))
                with suppress(OSError):
                    if state_of(os.lstat(place)) != state and not _same(self.store.have[name, state], place):
                        torn.add(name[:once.start()])
        self.before.copies = self.store.have
        self.found.lacks = commits_gone(self.before, self.found)
        beside = self.beside()
        self.found.beside = {name: "changed" if self.there(name) else "gone" for name in beside if f"{name}/HEAD" not in marks}   # else since names it
        away = [name.removeprefix(self.before.folder + "/") for name in self.in_repos if name[0] == "/" and not os.path.lexists(name)]
        self.missing += away
        self.found.beside |= dict.fromkeys(away, "gone")
        for name, state in self.repos.items():   # Mercurial and Subversion
            if state[0] == "f" and STAYS.search(name) and not self.there(name):
                torn.add(repo_of(name))
        for repo in {*torn, *self.found.lacks, *beside}:   # all of it, too
            inside = [name for name in beside.get(repo) or self.repos if name in self.repos and (repo in beside or name.startswith(repo + "/"))]
            if all(self.repos[name][0] == "d" for name in inside):   # without a copy
                inside = []
            there = repo not in beside and all(
                self.there(name) for name, mark in marks.items() if mark == "x" and os.path.dirname(name) == repo)
            if not inside and (not there or repo in self.found.lacks):   # there: only the link that led to it is gone
                self.missing.append(repo)
                self.no_repo |= {repo} if repo not in beside or repo in self.git_repos else set()
            for name in inside:
                if self.repos[name][0] in "dl":
                    self.add(name, self.repos[name][0], self.repos[name][2:])
                else:
                    self.file(name, self.repos[name])
        for repo in sorted({*self.git_repos, *self.before.refs}, key=os.fsencode):
            place = "/".join(self.place(repo))
            if repo in torn or not is_repo(place) or repo in self.git_repos and f"{repo}/objects" not in self.in_repos:
                continue
            packed = self.there(f"{repo}/packed-refs")   # else that file brings them back
            was = _refs((name[len(repo):], self.store.have.get((name, state), "")) for name, state in self.repos.items()
                        if name.startswith(repo + "/") and (packed or not name.endswith("/packed-refs")))
            files = _top_of(place)
            was = {ref: (*one, files) for ref, one in was.items()} | self.before.refs.get(repo, {})
            for ref, (ident, text, _) in self.staged(repo, place, was):
                self.refs.append((repo, ref, ident, text, ""))
                self.found.beside[f"{text.partition(chr(10))[2]}, as it was staged"] = "gone"
            was = {ref: one for ref, one in was.items() if not ref.startswith(STAGED)}
            now_is, loose = _refs_at(place), _loose(place, [(ref, one[0], one[2] if one[1] else None, 0) for ref, one in was.items()])
            for ref, (ident, text, top) in sorted(was.items()):
                state = loose.get((ref, ident))
                if state == "gone" and (repo[0] != "/" or ref in now_is):   # gone from a repository in the project: lacks says it
                    continue
                if state:
                    self.refs.append((repo, ref, ident, text, top))
                    if repo[0] != "/":
                        self.found.beside[f"{repo}/refs/stash" if text else f"{repo}/{ref}"] = "changed" if text or ref in now_is else "gone"
        unread = {*self.before.missing, *self.found.missing}
        from .kept_reports import NO_MARK, edited_since   # it imports this module
        for name, state in self.before.reports.items():
            copy = self.store.have.get((name, state), "")
            if copy and self.there(name) and not NO_MARK.search(name) and edited_since(copy, "/".join(self.place(name))) and not self.went_on(name):
                self.file(name, state)
                self.pages.add(name)
                self.found.beside[name] = "changed"
                continue
            if self.there(name) or "." in unread or any(name.startswith(f"{folder}/") for folder in unread):
                continue
            if state == NO_COPY:
                if self.went_on(name):
                    continue
                self.missing.append(name)
            else:
                self.file(name, state)
            while (up := os.path.dirname(name)) and not self.there(up) and not self.comes_again(up):
                name = up
            self.found.beside[name] = "gone"
        missing = set(self.missing)   # what is in a folder that is missing itself says nothing
        self.missing = sorted((name for name in missing if not any(name[:i] in missing for i, c in enumerate(name) if c == "/")), key=os.fsencode)
        return self.write() if self.items or self.refs else "", self.missing

    def staged(self, repo, place, was):
        """The contents that were only in the index at the first look, and are gone: refs. A newer version that was staged or
        committed in their place, of a file that is there, is everyday work and says nothing, while nothing else is gone."""
        from .owncopy import small_text   # it imports this module
        more_gone = any(name[0] != "/" and not repo_of(name) and not self.there(name) for name, _, _ in self.items.values())
        if repo[0] != "/":
            def copy(name):
                return self.store.have.get((f"{repo}/{name}", self.repos.get(f"{repo}/{name}")), "")
            if not copy("index") or _untouched(f"{place}/index", self.repos[f"{repo}/index"]):
                return []
            top, head = _top_of(place), small_text(copy("HEAD")).strip()
            if not os.path.isdir(top):
                return []
            head = was.get(head[5:], (UNBORN,))[0] if head.startswith("ref: ") and not head.endswith("/.invalid") else head.partition("ref: ")[0]   # .invalid: in tables
            was = _staged_in(top, copy("index"), head, _size(self.repos.get(f"{repo}/logs/HEAD", "f 0 0")))
        gone = []
        for ref, one in sorted(was.items()):
            top, _, path = one[1].partition("\n")
            name = f"{top}/{path}".removeprefix(self.before.folder + "/")
            if not ref.startswith(STAGED) or name[0] == "/" or _staged_stands(one[0], one[1], self.store.have.get((name, _content(self.before.marks.get(name, "-"))), "")):   # a copy: the file had it too, and tells
                continue
            _, _, before, size, _ = ref.split("/")
            log = small_text(f"{place}/logs/HEAD")
            done = {what for one in re.findall(r"(?m)> \d+ [+-]\d+\t(?:(commit)|(reset): moving to HEAD$)", log.encode()[int(size):].decode(errors="replace")) for what in one}
            now_is, commits = _staged_now(top, path)
            if more_gone or "reset" in done or now_is in ("", before) or now_is == commits and "commit" not in done and log or not os.path.lexists(f"{top}/{path}"):
                gone.append((ref, one))
        return gone

    def keep_commits(self, repo, own):
        """Makes a repository with the same objects, for git can clean these commits up before the person looks. Links cost nothing;
        on another disk they are copied when they are few."""
        from .owncopy import _git_common   # it imports this module
        place, inside = "/".join(self.place(repo)), repo in self.git_repos
        place = place if inside else _git_common(place)
        if inside:   # what was kept of it
            files = {name[len(repo) + 1:]: self.store.have.get((name, state), "") for name, state in self.repos.items() if name.startswith(repo + "/")}
        else:
            files = {f"{at[len(place) + 1:]}/{name}": f"{at}/{name}" for at, _, names in os.walk(f"{place}/objects") for name in names} | {"shallow": f"{place}/shallow"}
        files = {name: path for name, path in files.items() if (name.startswith("objects/") or name == "shallow") and os.path.lexists(path)}
        os.makedirs(f"{own}/refs/kept", 0o700)
        with suppress(OSError):
            copied = 0
            for name, path in files.items():
                os.makedirs(os.path.dirname(f"{own}/{name}"), exist_ok=True)
                try:
                    os.link(path, f"{own}/{name}")
                except OSError:
                    copied += os.lstat(path).st_size
                    if copied > FEW:
                        return
                    _bring(path, f"{own}/{name}")
            for _, _, ident, *_ in (one for one in self.refs if one[0] == repo):
                Path(f"{own}/refs/kept/{ident}").write_text(f"{ident}\n")
            Path(f"{own}/HEAD").write_text("ref: refs/heads/none\n")   # last: only now it counts

    def without_copy(self):
        """What is gone and has no copy: [(the outermost folder that is gone with nothing kept in it, or a file; how many files)]."""
        def there(name):
            return is_whole("/".join(self.place(name))) if name in self.no_repo else self.there(name)
        holds, count = set(), {}
        for name, _, _ in self.items.values():
            while name := os.path.dirname(name):
                holds.add(name)
        lost = {name: 1 for name in self.missing if not there(name)}
        lost |= {name: sum(mark[:2] == "f " and other.startswith(name + "/") for other, mark in self.before.marks.items()) for name in self.found.quiet_gone}
        for name, files in lost.items():
            up = name
            while name[0] != "/" and name not in self.no_repo and (up := os.path.dirname(up)) and up not in holds and not there(up) and not self.comes_again(up):
                name = up
            count[name] = count.get(name, 0) + files
        count |= {name: 0 for name in count if name in self.no_repo}   # 0: a repository
        return sorted(((name, files) for name, files in count.items() if files or name in self.no_repo), key=lambda one: os.fsencode(one[0]))

    def write(self):
        folder = f"{self.store.dir}/runs/{self.attempt}-{secrets.token_hex(4)}"
        tmp = f"{folder}.tmp"
        os.mkdir(tmp, 0o700)
        try:
            copied = []   # a copy that is missing later is not taken for one that was never made
            roots, made = [], {}   # a folder here: the mark of the one that it stands for
            for (root, rel), (name, kind, value) in sorted(self.items.items(), key=lambda item: os.fsencode("/".join(item[0]))):
                if root not in roots:
                    roots.append(root)
                top = f"{tmp}/{roots.index(root)}"
                target, parent = f"{top}/{rel}", rel if kind == "d" else os.path.dirname(rel)
                os.makedirs(f"{top}/{parent}", 0o700, exist_ok=True)
                while parent:
                    whole = name[:len(name) - len(rel)] + parent
                    made[f"{top}/{parent}"] = self.repos.get(whole) or self.before.marks.get(whole) or ("d 700" if name in self.before.reports else "")   # a workspace can be closed to others
                    parent = os.path.dirname(parent)
                if root == self.before.folder:
                    made[top] = self.before.marks["."]
                if kind == "f":
                    try:
                        os.link(value, target)
                    except OSError:   # a disk without a second name for a file
                        _bring(value, target)
                elif kind == "l":
                    os.symlink(value, target)
                mark = copy_mark(target)
                if kind == "f" and name in self.base_of and not holds_nothing(name):
                    mark = f"b{mark[1:]}"   # its database is not whole without it
                if kind == "f" and name in self.before.reports and name not in self.pages:
                    mark = f"k{mark[1:]}"   # ajx itself can write it anew
                copied.append((target[len(tmp) + 1:], mark))
            for repo, ref, ident, text, files in self.refs:
                root, rel = self.place(repo)
                if root not in roots:
                    roots.append(root)
                    os.mkdir(f"{tmp}/{roots.index(root)}", 0o700)
                own = f"commits-{sorted({one[0] for one in self.refs}, key=os.fsencode).index(repo)}"
                copied.append((f"{roots.index(root)}/{rel}/{ref}", f"c {ident} {ref} {own} {_b64(files)}\n{text}"))
                if not os.path.isdir(f"{tmp}/{own}"):
                    self.keep_commits(repo, f"{tmp}/{own}")
            for name in self.git_repos:   # what of it lies here goes only into it
                root, rel = self.place(name)
                if root in roots and os.path.lexists(f"{tmp}/{roots.index(root)}/{rel}"):
                    copied.append((f"{roots.index(root)}/{rel}", "r"))
            for name, count in self.without_copy():   # an ajx put-back says it too
                root, rel = self.place(name)
                if root not in roots:
                    roots.append(root)
                copied.append((f"{roots.index(root)}/{rel}", f"{NO_COPY} {count}"))
            for path, mark in made.items():
                os.chmod(path, int(mark[2:], 8) | 0o700 if mark[:2] == "d " else 0o755)   # ajx has to read it
            head = [1 if os.path.isdir(self.before.folder) else 2, self.before.at, [_b64(root) for root in roots], _b64(self.before.folder)]   # 2: the folder itself was gone, and is made again
            write_records(f"{tmp}/names", [*head, len(copied)], copied)
            write_json(f"{tmp}/to", head)
            write_json(f"{tmp}/{FOLDER_FILE}", {"dev": self.before.dev, "ino": self.before.ino})
            os.rename(tmp, folder)
        except BaseException:
            _drop(tmp)
            raise
        return folder


HOT = b"\xd9\xd5\x05\xf9\x20\xa1\x63\xd7"   # begins a journal of SQLite; one that it is done with, it keeps with zeros there
BESIDE_IT = re.compile(r"-(?:wal|shm|journal|mj[0-9A-F]+)|\.wal")   # SQLite, DuckDB
IN_LEVELDB = re.compile(r"CURRENT|LOCK|LOG(?:\.old.*)?|IDENTITY|(?:MANIFEST|OPTIONS)-\d+|\d+\.(?:log|ldb|sst|blob|dbtmp)")   # RocksDB, too


def databases_in(marks, head):
    """{a database: its files}: SQLite and DuckDB keep what they wrote last in files beside it that they name after it
    (x.db, x.db-wal), and LevelDB makes one of a whole folder, which its CURRENT stands for. What a file is, its first bytes tell;
    a copy that a person keeps beside it (x.db.gz) is a file of its own."""
    found, files = {}, {name for name, mark in marks.items() if mark[:2] == "f "}
    folders = {os.path.dirname(name): name for name in files if os.path.basename(name) == "CURRENT" and head(name).startswith(b"MANIFEST-")}
    for name in files:
        if (first := folders.get(os.path.dirname(name))) and IN_LEVELDB.fullmatch(os.path.basename(name)):
            found.setdefault(first, set()).add(name)
            continue
        for i in range(name.rfind("/") + 2, len(name)):
            if BESIDE_IT.fullmatch(name[i:]) and name[:i] in files and is_database(head(name[:i])) and (
                    not (own := head(name)) or own.startswith(HOT) or b"\0" in own and not is_database(own)):   # an open server's log is empty at first
                found.setdefault(name[:i], {name[:i]}).add(name)
                break
    return found


def is_database(head):
    return head.startswith(b"SQLite format 3\0") or head[8:12] == b"DUCK"


def is_idle(path):
    """A journal of SQLite that it is done with."""
    return path.endswith("-journal") and not _head(path).startswith(HOT)


def holds_nothing(name):
    """A program that only reads a database writes there too, and what it says can be made again."""
    return name.endswith("-shm") or os.path.basename(name) in ("LOG", "LOG.old", "LOCK")


def _head(path):
    """Enough to tell a text from other files."""
    try:
        with open(path, "rb") as handle:
            return handle.read(4096)
    except OSError:
        return b""


REFS = re.compile(r"/(?:HEAD|packed-refs|refs/.*|logs/refs/stash)\Z", re.S)
# What git writes once, and what never goes by itself.
WRITTEN_ONCE = re.compile(r"/objects/(?:[0-9a-f]{2}/[0-9a-f]{38,}|pack/pack-[0-9a-f]+\.(?:pack|idx))\Z")
# Of Mercurial, Subversion and Jujutsu.
STAYS = re.compile(r"(?:^|/)\.(?:hg|svn)/(?:hgrc|store/(?:data/.*|meta/.*|00.*)|wc\.db)\Z", re.S)
# What git and the programs beside it remove by themselves: they pack it, are done with it, or make it again. The rest says that something is lost.
GOES = re.compile(r"/(?:(?!(?:HEAD|index|packed-refs|config|config\.worktree|description|commondir|gitdir)\Z)[^/]*|(?:objects|refs|rebase-[^/]*|sequencer|NOTES_MERGE_WORKTREE|fsmonitor--daemon)/.*|"
                  r"logs/(?!HEAD\Z).*|reftable/(?!tables\.list\Z).*|(?:.*/)?(?:[^/]*(?:tmp|cache)[^/]*|incomplete)/.*|(?:.*/)?[^/]*(?:\.lock|\.sw[a-z]|~))", re.S)
# These decide what git does: only the person brings them back.
SETTINGS = re.compile(r"/(?:config|config\.worktree|info/[^/]*|hooks(?:/.*)?)\Z", re.S)


def lacks_commits(repo, refs):
    """Of the commits that these files name, the repository misses one, or it cannot be asked."""
    from .owncopy import ask_git, small_text   # it imports this module
    named = {ident for path in refs for ident in re.findall("[0-9a-f]{40,64}", small_text(path))} - {"0" * 40, "0" * 64}   # before the first stash there was none
    if not named and os.path.isdir(f"{repo}/reftable"):   # only git reads that
        named = set(ask_git(repo, None, "", "--git-dir=.", "--work-tree=.", "for-each-ref", "--format=%(objectname)")[0].split())
    if not named:
        return False
    ids = "\n".join(sorted(named)) + "\n"
    said, why = ask_git(repo, None, ids, "--git-dir=.", "--work-tree=.", "cat-file", "--batch-check")
    if not why:   # and what these commits lead to; a very large repository takes too long for that, and it has the commits
        why = ask_git(repo, None, ids, "--git-dir=.", "--work-tree=.", "rev-list", "--objects", "--quiet", "--exclude-promisor-objects", "--stdin")[1].replace("time", "")
    return bool(why) or " missing" in said


def linked_only(was, now_is):
    """Another name was made for the file, or taken away: package managers do it with every install (uv, pnpm)."""
    a, b = was.split(" "), now_is.split(" ")
    return len(a) == len(b) == 6 and a[:4] == b[:4] and (a[5] != "1" or b[5] != "1")


# What each kind of repository cannot do without. The first of them is in the store only with all the rest.
REPO_PARTS = {".git": ("objects", "HEAD", "refs"), ".hg": ("store",), ".svn": ("wc.db",), ".jj": ("repo",)}


def repo_of(name):
    """The outermost repository that a name lies in, or ""."""
    found = re.match(r"(?:.*?/)?\.(?:git|hg|svn|jj)(?=/|\Z)", name, re.S)
    return found[0] if found else ""


def is_repo(path):
    """A repository of git, or the entry of a worktree in one."""
    return os.path.lexists(f"{path}/HEAD") and (os.path.lexists(f"{path}/commondir") or all(os.path.lexists(f"{path}/{part}") for part in REPO_PARTS[".git"]))


def is_whole(path):
    kind = os.path.basename(path)
    return all(os.path.lexists(f"{path}/{part}") for part in REPO_PARTS[kind]) if kind in REPO_PARTS else is_repo(path)


def git_repos(names):
    """The repositories of git and the entries of worktrees among the files of repositories."""
    return {name[:-5] for name in names if name.endswith("/HEAD") and (f"{name[:-5]}/commondir" in names or {f"{name[:-5]}/objects", f"{name[:-5]}/refs"} <= names.keys())}


def worktree_of(gitdir, entry):
    """The file .git of the worktree that this file of its entry names, "" for none."""
    from .owncopy import small_text   # it imports this module
    text = small_text(gitdir).rstrip("\n") if gitdir else ""
    return os.path.normpath(os.path.join(entry, text)) if text else ""


def repository_named(place):
    """The folder that a file .git names as its repository, "" for none."""
    from .owncopy import small_text   # it imports this module
    found = re.match(r"gitdir: ([^\r\n]+)", small_text(place))
    return os.path.normpath(os.path.join(os.path.dirname(place), found[1])) if found else ""


def _of_worktree(gitdir, entry):
    """A worktree still names this entry as its repository, or that cannot be told: at its place can be another one now."""
    at = worktree_of(gitdir, entry)
    return not at or repository_named(at) == entry


def _repo_back(kept, place, strict):
    """The repository at the place has each file, or the same commits, and what git does not remove by itself."""
    packed, refs, git = False, [], is_repo(kept)
    for at, folders, files in os.walk(kept):
        rel = at[len(kept):]
        if rel and is_repo(at):
            folders.clear()
            if os.path.lexists(place + rel):
                if not _repo_back(at, place + rel, strict):
                    return False
            elif strict or _of_worktree(f"{at}/gitdir", place + rel):   # else it went with its worktree
                return False
            continue
        for path in (at, *(f"{at}/{name}" for name in files)):
            rel = path[len(kept):]
            there = os.path.lexists(place + rel)
            if not there and (strict or rel in ("", "/objects", "/refs", "/store", "/repo") or (path != at and not GOES.fullmatch(rel) if git else STAYS.search(path))):
                return False
            if there and (strict or WRITTEN_ONCE.search(rel)) and not _same(path, place + rel):
                return False
            packed = packed or not there
            refs += [path] if REFS.match(rel) else []
    return not packed or not git or not lacks_commits(place, refs)


class _Unit:
    """What comes back, or is named, as one. kind: f a file, l a link, d an empty folder, r a whole repository, p a part of
    one, b a database with the files beside it, c the commit of a branch, a tag or a stash, which kept names. root: the folder it was in, top: what stands for that in the store."""

    def __init__(self, kept, kind, root, top):
        self.kept, self.kind, self.root, self.top = kept, kind, root, top
        self.repo = ""   # the one that it is a part of
        self.report = False   # of another trial: what stands there now is as good
        self.ref = self.text = self.own = ""   # of a commit; own: a repository of ajx's with it
        self.files, self.told = "", 0   # of a stash: the folder of the repository's files, and when ajx saw that it is gone
        self.parts = {}   # of a database: each file in its place, and its copy; "": there was none

    def is_back(self, place, strict=False):
        """At the place stands what was kept. strict: byte for byte; else a repository only has to have each file, or
        the same commits, and no object with other bytes: a commit or a clean-up of git changes the rest."""
        if self.kind == "c" and self.ref.startswith(STAGED):
            return is_repo(self.repo) and _staged_stands(self.kept, self.text, "", self.repo)   # its folder can be another one now
        if self.kind == "c":
            return is_repo(self.repo) and not _loose(self.repo, [(self.ref, self.kept, self.files if self.text else None, self.told)])
        if os.path.realpath(os.path.dirname(place)) != os.path.dirname(place):   # it is seen through a link that came since: another folder's
            return False
        if self.report:
            return os.path.lexists(place)
        if self.kind == "r":
            return _repo_back(self.kept, place, strict)
        if self.kind == "b":
            return all(holds_nothing(part) or not _bytes_in(kept) and not _bytes_in(part) or _same(kept, part) for part, kept in self.parts.items())
        return _same(self.kept, place)

    def comes_back(self, place, made):
        """`ajx put-back` makes it again. Never where something stands now or the way there leads through a link, and never a
        database or a setting of a repository: what stands beside it can be newer."""
        at, within = place, self.repo   # what is in it only while it is there, and no branch without its commits
        if within and self.kind != "c" and (not is_whole(within) or os.path.basename(place) == "packed-refs" and lacks_commits(within, [self.kept])):
            return False
        while self.kind not in ("b", "c", "p"):
            try:
                fits = stat.S_ISDIR(os.lstat(at).st_mode) and at != place and os.path.realpath(at) == at
                up = at
                while fits and not within and up not in (self.root, "/"):   # a repository of any name
                    fits, up = not all(os.path.lexists(f"{up}/{part}") for part in REPO_PARTS[".git"]) or made(up), os.path.dirname(up)
                return fits
            except FileNotFoundError:
                at = os.path.dirname(at)
            except OSError:
                break
        return False

    def put_back(self, place):
        """Makes it whole in the store, or beside its place when that is another disk, then moves it there in one step that
        fails when something stands there by then."""
        self._folders_to(os.path.dirname(place))
        if self.kind == "l":
            return _bring(self.kept, place)
        for tmp in (f"{os.path.dirname(os.path.dirname(self.top))}/{secrets.token_hex(4)}.put", f"{os.path.dirname(place)}/.ajx-put-back-{secrets.token_hex(4)}"):
            try:
                os.mkdir(tmp, 0o700)
                _bring(self.kept, f"{tmp}/x")
                return (os.link if self.kind == "f" else os.rename)(f"{tmp}/x", place)   # a folder takes no place but that of an empty one
            except OSError as exc:
                if os.path.lexists(place) or self.kind != "f" and exc.errno != errno.EXDEV:
                    raise
            finally:
                _drop(tmp)
        _bring(self.kept, place)   # a disk without a second name for a file

    def _folders_to(self, folder):
        """Makes the folders on the way, with the modes that they had."""
        if os.path.lexists(folder):
            return
        self._folders_to(os.path.dirname(folder))
        os.mkdir(folder)
        if f"{folder}/".startswith(f"{self.root}/"):
            os.chmod(folder, stat.S_IMODE(os.stat(self.top + folder[len(self.root):]).st_mode))


def _bring(source, target):
    """Copies to a place where nothing is."""
    info = os.lstat(source)
    if stat.S_ISLNK(info.st_mode):
        return os.symlink(os.readlink(source), target)
    if stat.S_ISDIR(info.st_mode):
        os.mkdir(target, 0o700)
        for name in os.listdir(source):
            _bring(f"{source}/{name}", f"{target}/{name}")
    elif not stat.S_ISREG(info.st_mode):   # a pipe would wait for ever
        raise OSError(errno.ENOTSUP, os.strerror(errno.ENOTSUP), source)
    else:
        fd = os.open(source, os.O_RDONLY | os.O_CLOEXEC)
        try:
            if _clone(fd, source, target):
                with open(os.open(target, os.O_WRONLY | os.O_CREAT | os.O_EXCL | os.O_CLOEXEC, 0o600), "wb") as into:
                    while data := os.read(fd, 1 << 20):
                        into.write(data)
        finally:
            os.close(fd)
    _attributes(target, info)


def move_over(source, target):
    """Moves also to another disk."""
    try:
        return os.rename(source, target)
    except OSError as exc:
        if exc.errno != errno.EXDEV:
            raise
    try:
        _bring(source, target)
    except OSError:
        _drop(target) if os.path.isdir(target) else Path(target).unlink(missing_ok=True)   # half of it
        raise
    _drop(source) if os.path.isdir(source) and not os.path.islink(source) else os.unlink(source)


def _fails(exc):
    raise exc


def copy_mark(path):
    """Enough to know a copy again that the person moved to its place."""
    try:
        info = os.lstat(path)
    except OSError:
        return ""
    if stat.S_ISDIR(info.st_mode):
        return "d"
    return f"l {os.readlink(path)}" if stat.S_ISLNK(info.st_mode) else f"f {info.st_size} {info.st_mtime_ns}"


def _top_of(place):
    """The folder of the files of a repository, or of the entry of a worktree."""
    from .owncopy import ask_git   # it imports this module
    if os.path.lexists(f"{place}/gitdir"):
        return os.path.dirname(worktree_of(f"{place}/gitdir", place))
    return os.path.dirname(place) if os.path.basename(place) == ".git" else ask_git(place, None, "", "--git-dir=.", "rev-parse", "--show-toplevel")[0].strip()


def _refs(files):
    """{a branch, a tag or a stash: (its commit, the text of a stash)} from the files that hold them: (name in the repository, where it is)."""
    from .owncopy import small_text   # it imports this module
    found = {}
    for name, path in sorted(files, key=lambda one: one[0] != "/packed-refs"):   # a file of its own counts more
        if name == "/packed-refs":
            found.update((ref, (ident, "")) for ident, ref in re.findall(r"(?m)^([0-9a-f]{40,64}) (refs/(?:heads|tags)/[^\n]+)$", small_text(path)))
        elif name.startswith(("/refs/heads/", "/refs/tags/")) and re.fullmatch("[0-9a-f]{40,64}", ident := small_text(path).strip()):
            found[name[1:]] = ident, ""
        elif name == "/logs/refs/stash":
            found.update((f"refs/stash-{i:05}-{ident[:12]}", (ident, text or "stash")) for i, (ident, text) in enumerate(re.findall(r"(?m)^[0-9a-f]+ ([0-9a-f]{40,64}) [^\t\n]*\t?(.*)$", small_text(path))))   # the oldest first
    return found


def _refs_at(repo):
    if os.path.isdir(f"{repo}/reftable"):
        return {ref: one[:2] for ref, one in _asked_refs(repo).items()}
    names = ["/packed-refs", "/logs/refs/stash"]
    for part in ("heads", "tags"):
        names += [f"{at[len(repo):]}/{name}" for at, _, files in os.walk(f"{repo}/refs/{part}") for name in files]
    return _refs((name, repo + name) for name in names)


def _asked_refs(repo):
    """The same from git itself: {the ref: (what it names, the text of a stash, the commit that a tag or a stash was made on)}."""
    from .owncopy import ask_git   # it imports this module
    said, _ = ask_git(repo, None, "", "--git-dir=.", "--work-tree=.", "for-each-ref", "--format=%(objectname) %(*objectname) %(refname)", "refs/heads", "refs/tags")
    found = {ref: (ident, "", commit or ident) for ident, commit, ref in (line.split(" ", 2) for line in said.split("\n") if line)}
    said, _ = ask_git(repo, None, "", "--git-dir=.", "--work-tree=.", "reflog", "show", "--format=%H %P\t%gs", "refs/stash", "--")
    for i, line in enumerate(reversed([line for line in said.split("\n") if line])):   # the oldest first
        (ident, *parents), text = line.partition("\t")[0].split(" "), line.partition("\t")[2]
        found[f"refs/stash-{i:05}-{ident[:12]}"] = ident, text or "stash", parents[0] if parents else ""
    return found


def refs_of_folder(folder, gitdirs):
    """{a repository that lies outside of the folder: {a branch, tag or stash that was made or checked out here: (its commit, the text of a
    stash, the folder of its files)}}, for `git worktree` lets many people and programs work on one at once. gitdirs: {the folder that git has for the files in a
    folder: that folder}."""
    from .owncopy import _git_common, _read, ask_git   # it imports this module
    found = {}
    for gitdir, top in sorted(gitdirs.items(), key=lambda one: os.fsencode(one[0])):
        repo = os.path.realpath(_git_common(gitdir))
        said, _ = ask_git(gitdir, None, "", f"--git-dir={gitdir}", "--work-tree=.", "reflog", "show", "--format=%H %gs", "HEAD", "--")
        size = os.path.getsize(f"{gitdir}/logs/HEAD") if os.path.exists(f"{gitdir}/logs/HEAD") else 0
        if staged := _staged_in(top, "", "", size):   # a worktree has an index of its own
            found.setdefault(gitdir, {}).update(staged)
        lines = said.split("\n")
        ids = {line.partition(" ")[0] for line in lines}
        names = {name for one in re.findall(r"(?m)^\w+ checkout: moving from (\S+) to (\S+)$", said) for name in one}
        with suppress(OSError):
            names.add(_read(f"{gitdir}/HEAD").strip().removeprefix("ref: refs/heads/"))
        for ref, (ident, text, commit) in _asked_refs(repo).items():
            on = text.partition(": ")[0].removeprefix("WIP on ").removeprefix("On ")
            if (on in names or on == "(no branch)" and commit in ids) if text else commit in ids or ref.removeprefix("refs/heads/") in names:
                found.setdefault(repo, {}).setdefault(ref, (ident, text, top))
    return found


# A version of a file that is only staged stands in the index of git and nowhere else: `git reset` drops it without a word. Each is a
# ref staged/<mode>/<what the commit has>/<size of the log of HEAD>/<number>, with the content for its commit and, for its text, the
# folder of the repository's files and the path in it. The Go CLI does the same (internal/spec/kept_staged.go).
STAGED = "staged/"
UNBORN = "unborn"   # before the first commit


def _staged_in(top, index, head, log):
    """The contents in the index that the commit head does not have. index: a copy of it, "" for the one that is there."""
    from .owncopy import ask_git   # it imports this module
    args = [*([f"GIT_INDEX_FILE={index}"] if index else []), "diff-index", "--cached", "-z", "--no-renames", "--ignore-submodules"]
    said, why = ("", "unread") if head == UNBORN else ask_git(top, None, "", *args, head or "HEAD", "--")
    if why == "unread":
        said, _ = ask_git(top, None, "", *args, ask_git(top, None, "", "hash-object", "-t", "tree", "--stdin")[0].strip(), "--")
    parts, found = said.split("\0"), {}
    for i, (head, path) in enumerate(zip(parts[::2], parts[1::2])):
        _, mode, before, ident, what = head.split(" ")
        if ident.strip("0") and what != "U" and ident != _blob_id(b"", ident):
            found[f"{STAGED}{mode}/{before}/{log}/{i:05}"] = ident, f"{top}\n{path}", top
    return found


def _blob_id(data, like):
    """What git calls this content, as long as like."""
    return hashlib.new("sha1" if len(like) == 40 else "sha256", b"blob %d\0" % len(data) + data).hexdigest()


def _file_has(path, ident, content):
    """The file has the content, as git wrote it there: with other line ends, or a large one that git keeps beside its own."""
    try:
        data = os.fsencode(os.readlink(path)) if os.path.islink(path) else Path(path).read_bytes()
    except OSError:
        return False
    return ident in (_blob_id(data, ident), _blob_id(data.replace(b"\r\n", b"\n"), ident)) or f"oid sha256:{hashlib.sha256(data).hexdigest()}\n" in content()


def _staged_stands(ident, text, copied="", repo=""):
    """The content that was only staged is in an index, in the file, or in a commit that something leads to. Without repo the folder of
    the files tells it."""
    from .owncopy import ask_git   # it imports this module
    top, _, path = text.partition("\n")

    def content():
        return ask_git(top, None, "", "cat-file", "blob", ident)[0]
    return f" {ident} " in ask_git(top, None, "", "ls-files", "-s", "-z")[0] or _file_has(f"{top}/{path}", ident, content) or bool(copied) and _file_has(copied, ident, content) \
        or f"\n{ident}" in "\n" + ask_git(repo or top, None, "", *("--git-dir=.", "--work-tree=.") * bool(repo), "rev-list", "--objects", "--all", "--reflog", "--indexed-objects")[0]


def _staged_now(top, path):
    """The content that is staged at its place, and the one that the commit has there."""
    from .owncopy import ask_git   # it imports this module
    return (ask_git(top, None, "", "--literal-pathspecs", "ls-files", "-s", "-z", "--", path)[0].split() + ["", ""])[1], ask_git(top, None, "", "rev-parse", "--verify", "-q", f"HEAD:{path}")[0].strip()


def _loose(repo, refs):
    """Of these (ref, its commit, of a stash the folder of its files, else None, and when ajx saw that it is gone, 0 while it looks) those
    that nothing leads to now: {the two: "loose", or "gone" when git does not know the commit}. While
    a branch is there, its own log leads to them, too: that is how an amend or a rebase leaves the old one. The log of HEAD does not count:
    it goes on when a branch is deleted and made anew. A stash is not among them while what it changed stands in a commit, or in
    files that were all written after ajx told of it: the person popped it. takes_out knows of the copies that would take it out again."""
    from .owncopy import ask_git   # it imports this module
    now_is = _refs_at(repo)
    there, said = {one[0] for one in now_is.values()}, {}
    tops = {}
    for ref, ident, *where in refs:
        tops.setdefault((ref, ident), []).append(where)
    asked = [one for one in tops if one[1] not in there]
    if not asked:
        return {}
    git = "--git-dir=.", "--work-tree=."
    checked = ask_git(repo, None, "".join(f"{ident}^{{commit}}\n" for _, ident in asked), *git, "cat-file", "--batch-check=%(objectname)")[0].split("\n")
    commit = {one: None if line.endswith(" missing") else line for one, line in zip(asked, checked)}
    of = [one for one in asked if commit.get(one)]
    if of:
        out, why = ask_git(repo, None, "".join(f"{commit[one]}\n" for one in of), *git, "rev-list", "--stdin", "--not", "--all")
        loose, until = set(out.split("\n")), time.monotonic() + 20   # for all of the stashes
        said = {one: "loose" for one in of if (why or commit[one] in loose) and not (one[0] in now_is and (_in_own_log(repo, *one) or one[0].startswith("refs/tags/") and _in_branch_log(repo, commit[one], now_is)) or tops[one][0][0] is not None and (_stands(repo, "", one[1], until) or all(told and _stands(repo, top, one[1], until, told) for top, told in tops[one])))}
    return said | {one: "gone" for one in asked if not commit.get(one)}


def _in_own_log(repo, ref, ident):
    """A branch that is made anew begins a new log. Without a log nobody can tell that from an amend; a tag has none."""
    from .owncopy import ask_git, small_text   # it imports this module
    if os.path.isdir(f"{repo}/reftable"):
        return ident in ask_git(repo, None, "", "--git-dir=.", "--work-tree=.", "reflog", "show", "--format=%H", ref, "--")[0]
    log = f"{repo}/logs/{ref}"
    return ident in small_text(log) or ref.startswith("refs/heads/") and not os.path.lexists(log)


def _in_branch_log(repo, ident, now_is):
    """A tag was moved along after an amend or a rebase, and the log of that branch leads to the old commit."""
    return any(_in_own_log(repo, ref, ident) for ref in now_is
               if ref.startswith("refs/heads/") and (os.path.isdir(f"{repo}/reftable") or os.path.lexists(f"{repo}/logs/{ref}")))


def _stands(repo, top, ident, until, since=0):
    """What the stash changed stands in a commit that a branch or a tag leads to, or, with top, in the project now, as after `git stash
    pop`, in files that were all written after since. That a file has more in it says nothing. The second parent has the staged part,
    which only `git stash pop --index` stages again, and the third the files that git did not know."""
    from .owncopy import ask_git   # it imports this module

    def ask(*args):
        return ask_git(repo, until, "", "--git-dir=.", "--work-tree=.", *args)[0]
    count, held, working = 0, "", set()
    for part, of in enumerate(([f"{ident}^1", ident], [f"{ident}^1", f"{ident}^2"], ["--root", "--no-commit-id", f"{ident}^3"])):
        parts = ask("diff-tree", "-r", "-z", "--no-renames", *of).split("\0")
        for head, name in zip(parts[::2], parts[1::2]):
            path, (_, mode, base, blob, _), count = f"{top}/{name}", head.split(" "), count + 1
            if mode == "160000" or part == 1 and ((name, blob) in working or not blob.strip("0")):   # a submodule: a pop leaves its files alone; staged: only what the first part has not
                continue
            working.add((name, blob))
            try:
                data = os.fsencode(os.readlink(path)) if os.path.islink(path) else Path(path).read_bytes()
            except OSError:
                data = None
            data = data if top else None
            if top:
                with suppress(OSError):
                    if os.lstat(path if os.path.lexists(path) else os.path.dirname(path)).st_mtime_ns <= since:   # of one that is gone the folder tells when
                        return False
            if not blob.strip("0"):   # the stash deleted it
                if (data is not None or not top) and not ask("log", "-1", "--format=%H", "--all", "--not", f"{ident}^1", "--full-history", "--no-renames", "--diff-filter=D", "--", f":(top,literal){name}"):
                    return False
                continue
            if data is not None and _blob_id(data, blob) == blob:
                continue
            held = held or "\n" + ask("rev-list", "--objects", "--all", "--not", f"{ident}^1")
            if f"\n{blob}" in held:
                continue
            of = [os.fsencode(ask("cat-file", "blob", one)) for one in (base, blob)]
            if data is not None and (_brings_nothing(*of, data) or base == blob and os.path.exists(path) and bool(os.stat(path).st_mode & 0o100) == (mode == "100755")):   # chmod alone
                continue
            index, why = ask_git(top, until, "", "cat-file", "blob", f":{name}") if top else ("", "no folder")
            index = os.fsencode(index)
            if why or base == blob or index != of[1] and not _brings_nothing(*of, index):   # the file as it was in the newest commits
                versions = [line[:len(blob)] for line in held.split("\n") if line[len(blob):] == f" {name}"]
                if not any(_brings_nothing(*of, os.fsencode(ask("cat-file", "blob", one))) for one in versions[:20]):
                    return False
    return count > 0 and time.monotonic() < until   # else an answer can be missing


def _stash_tops(unit):
    """The folders that the files of a stash can stand in: all worktrees of a repository share its stashes."""
    tops = {unit.files}
    with suppress(OSError):
        tops |= {os.path.dirname(worktree_of(f"{unit.repo}/worktrees/{name}/gitdir", f"{unit.repo}/worktrees/{name}")) for name in os.listdir(f"{unit.repo}/worktrees")}
    return tops


def _stash_files(unit):
    """The places of the files of a stash."""
    from .owncopy import ask_git   # it imports this module
    for repo in (unit.own, unit.repo):
        said = "".join(ask_git(repo, None, "", "--git-dir=.", "--work-tree=.", "diff-tree", "-r", "-z", "--no-renames", "--name-only", *of)[0]
                       for of in ([f"{unit.kept}^1", unit.kept], [f"{unit.kept}^1", f"{unit.kept}^2"], ["--root", "--no-commit-id", f"{unit.kept}^3"]))
        if said:
            return {f"{top}/{name}" for name in said.split("\0") if name for top in _stash_tops(unit)}
    return set()


def _has_staged(unit):
    """The stash has a staged part of its own, which a plain `git stash pop` drops."""
    from .owncopy import ask_git   # it imports this module
    for repo in (unit.repo, unit.own):
        said, why = ask_git(repo, None, "", "--git-dir=.", "rev-parse", *(f"{unit.kept}{of}^{{tree}}" for of in ("", "^2", "^1")))
        if not why:
            tree, staged, before = said.split()
            return staged not in (tree, before)
    return False


def _brings_nothing(base, stash, now):
    """Each line that the stash brought to a file is in it now, and each that it took away is away. Lines that stand in the file more than
    once, brackets and empty lines come and go with other work, so they count only when nothing else tells. Of a stash that only took
    lines away, one that it left must be there: else the file is another one. Or the stash has only the name of a large file that git
    keeps beside its own."""
    was, has, there = (collections.Counter(line.rstrip(b"\r") for line in text.removesuffix(b"\n").split(b"\n") if text) for text in (base, stash, now))

    def word(line):
        return re.search(rb"[\w\x80-\xff]", line)

    def telling(one, other):   # of the lines that one has more of, those that tell most
        tells = {line: 1 if not word(line) else 2 if other[line] else 3 for line in one - other}
        best = max(tells.values(), default=0)
        return [line for line in tells if tells[line] == best], best
    (more, brought), (less, took) = telling(has, was), telling(was, has)
    if (brought > 1 or took < 2) and any(there[line] < has[line] for line in more):
        return b"oid sha256:%s\n" % hashlib.sha256(now).hexdigest().encode() in stash
    if (took > 1 or brought < 2) and any(there[line] > has[line] for line in less):
        return False
    if was == has and has:   # it only moved lines: they stand in its order
        def in_order(text):
            lines = (line.strip() for line in text.split(b"\n"))
            return all(line.strip() in lines for line in stash.strip().split(b"\n"))
        return in_order(now) and not in_order(base)
    return not has or bool(more) or bool(less) and any(there[line] and word(line) for line in has)


def _missing_of(away):
    """The names of those that the person did not move to their places."""
    from .project_files import _plain
    return [_plain(place) for place in sorted(away or (), key=os.fsencode) if away[place][0] != NO_COPY and copy_mark(place) not in (away[place], re.sub("^b", "f", away[place])) and not (away[place][0] == "k" and os.path.lexists(place))]


def _never_of(away, project):
    """{the name of what is gone and never had a copy: the same with the number of its files}"""
    from .project_files import _plain
    gone = {}
    for place in sorted(away or (), key=os.fsencode):
        if away[place][0] == NO_COPY and not (is_whole(place) if away[place][2:] == "0" else os.path.lexists(place)):
            name, count = _plain(place.removeprefix(f"{project}/")), away[place][2:]
            gone[name] = f"{name} ({count} files)" if count not in "01" else name
    return gone


def _head_of(folder):
    """A number, when, the folders that the copies are from, and the project. It is written twice."""
    with suppress(OSError, ValueError):
        head = json.loads(Path(f"{folder}/to").read_text())
        if isinstance(head, list) and len(head) > 2:
            return head
    head = read_records(f"{folder}/names")[0]
    if len(head) < 5:
        raise ValueError("damaged")
    return head[:4]


def _read(folder, project=""):
    """(What an attempt lost: {the place where it lay: _Unit}, what was copied but is not in the store any more: {its place:
    what it was}; None when an older ajx wrote no list of it, or that is damaged). project: where that very project stands now, "" for the path of then."""
    was = _project_in(folder)[0]

    def path_of(text):
        path = os.fsdecode(base64.b64decode(text))
        return project + path[len(was):] if project and f"{path}/".startswith(f"{was}/") else path
    if text := not project and in_another(folder, *_project_in(folder)):   # so no reader of copies has to ask
        raise AnotherFolder(text)
    head, units, away, repos, commits, reports = _head_of(folder), {}, None, set(), {}, set()
    with suppress(OSError, ValueError):
        copied = read_records(f"{folder}/names")[1]
        away = {}
        for name, mark in copied:
            top, _, rel = name.partition("/")
            if mark[:2] == "c ":
                root = path_of(head[2][int(top)])
                (_, ident, ref, own, *files), text = mark.partition("\n")[0].split(" "), mark.partition("\n")[2]
                unit = commits[f"{root}/{rel}"] = _Unit(ident, "c", root, f"{folder}/{top}")
                unit.repo, unit.ref, unit.text, unit.own = f"{root}/{rel[:-len(ref) - 1]}", ref, text, f"{folder}/{own}"
                if ref.startswith(STAGED) and os.path.basename(os.path.dirname(unit.repo)) == "worktrees" and is_repo(os.path.dirname(os.path.dirname(unit.repo))):   # the entry goes with its worktree, the repository stays
                    unit.repo = os.path.dirname(os.path.dirname(unit.repo))
                unit.files = path_of(files[0]) if files else os.path.dirname(unit.repo)   # else an ajx before this one wrote it
                unit.told = os.stat(f"{folder}/names").st_mtime_ns
            elif mark == "r":
                repos.add(f"{path_of(head[2][int(top)])}/{rel}")
            elif not os.path.lexists(f"{folder}/{name}"):
                away[f"{path_of(head[2][int(top)])}/{rel}"] = mark
            if mark[0] == "k":
                reports.add(f"{path_of(head[2][int(top)])}/{rel}")
    for i, root in enumerate(map(path_of, head[2])):
        top = f"{folder}/{i}"
        if away and not os.path.lexists(top):
            continue
        for path, folders, files in os.walk(top, onerror=_fails):
            rel = path[len(top) + 1:]
            repo = repo_of(rel)
            if repo and (rel == repo and os.path.lexists(f"{path}/{REPO_PARTS[os.path.basename(rel)][0]}") or is_repo(path)):
                units[f"{root}/{rel}"] = _Unit(path, "r", root, top)
                folders.clear()
                continue
            found = [(f"{path}/{name}", "l" if os.path.islink(f"{path}/{name}") else "f") for name in files]
            found += [(f"{path}/{name}", "l") for name in folders if os.path.islink(f"{path}/{name}")]
            for kept, kind in found if files or folders or path == top else [(path, "d")]:
                rel = kept[len(top) + 1:]   # a worktree has a file .git
                repo = repo_of(rel)
                part = repo not in ("", rel) and (os.path.basename(repo) != ".git" or SETTINGS.search(rel))
                units[root + kept[len(top):]] = _Unit(kept, "p" if part else kind, root, top)
    for place, unit in units.items():
        unit.report = place in reports
        repo, up = repo_of(place[len(unit.root) + 1:]), os.path.dirname(place)
        if repo and place != f"{unit.root}/{repo}":
            while up not in repos and up != f"{unit.root}/{repo}":
                up = os.path.dirname(up)
            unit.repo = up
    units |= commits
    files = {place: unit.kept for place, unit in units.items() if unit.kind == "f"}   # and what stands beside their places
    for beside in {os.path.dirname(place) for place in files}:
        with suppress(OSError), os.scandir(beside) as entries:
            for entry in entries:
                if entry.is_file(follow_symlinks=False):
                    files.setdefault(entry.path, entry.path)
    found = databases_in(dict.fromkeys(files, "f "), lambda place: _head(files[place]))
    part_of = {part for parts in found.values() for part in parts}
    found.update({place: {place} for place, unit in units.items() if unit.kind == "f" and place not in part_of and is_database(_head(unit.kept))})
    for base, parts in found.items():
        if not parts & units.keys():
            continue
        unit = units.get(base) or units[min(parts & units.keys())]
        unit.kind, unit.parts = "b", {part: units[part].kept if part in units else "" for part in parts}
        for part in parts:
            units.pop(part, None)
        if os.path.basename(base) == "CURRENT":   # the folder is the database
            base, unit.kept = os.path.dirname(base), os.path.dirname(unit.kept)
        units[base] = unit
    return units, away


def _bytes_in(path):
    try:
        return 0 if is_idle(path) else os.stat(path).st_size
    except OSError:
        return 0


def _same(kept, place):
    try:
        one, two = os.lstat(kept), os.lstat(place)
        if stat.S_IFMT(one.st_mode) != stat.S_IFMT(two.st_mode):
            return False
        if stat.S_ISLNK(one.st_mode):
            return os.readlink(kept) == os.readlink(place)
        if not stat.S_ISREG(one.st_mode):
            return stat.S_ISDIR(one.st_mode)
        if one.st_size != two.st_size:
            return False
        with open(kept, "rb") as one, open(place, "rb") as two:
            while data := one.read(1 << 20):
                if data != two.read(1 << 20):
                    return False
        return True
    except OSError:
        return False


def _made_from(units):
    """Tells of a repository whether nothing stands in it but what is kept there too, as after a put-back that was stopped half way."""
    @functools.cache
    def made(repo):
        try:
            for at, folders, files in os.walk(repo, onerror=_fails):
                for path in (f"{at}/{name}" for name in (*files, *(name for name in folders if os.path.islink(f"{at}/{name}")))):
                    if path not in units or not _same(units[path].kept, path):
                        return False
            return True
        except OSError:
            return False
    return made


FOLDER_FILE = "place.json"   # beside copies of a project: which folder that was, by its number on the disk; a clone or another project can stand at its path now


def number_of(folder):
    try:
        info = os.stat(folder)
        return str(info.st_dev), str(info.st_ino)
    except OSError:
        return "", ""


def ino_at(folder):
    return number_of(folder)[1]


def _born(path):
    """When the file or folder was made, in ns: no copy, move or change gives it another time. 0 when the disk does not tell."""
    with suppress(OSError, AttributeError, ValueError):
        if hasattr(info := os.stat(path), "st_birthtime"):
            return int(info.st_birthtime * 1e9)
        import ctypes
        found = ctypes.create_string_buffer(256)   # struct statx
        if _libc().statx(-100, os.fsencode(path), 0, 0x800, found) == 0 and int.from_bytes(found[0:4], sys.byteorder) & 0x800:
            return int.from_bytes(found[80:88], sys.byteorder) * 10**9 + int.from_bytes(found[88:92], sys.byteorder)
    return 0


def same_folder(place, project, *written):
    """project is the very folder that place names by its number on the disk, whatever path it had then. A number is given again after a delete, so the folder has
    to be made before ajx wrote then. Where the disk does not tell that, something in it has to be older: a clone or an unpacked folder is newer as a whole.
    written: these files."""
    place, (dev, ino) = place if isinstance(place, dict) else {}, number_of(project)
    if not ino or ino != str(place.get("ino")) or dev != str(place.get("dev")):
        return False
    last = 0
    for path in written:
        with suppress(OSError):
            last = max(last, os.stat(path).st_mtime_ns)
    if last > time.time_ns():   # the clock went back since
        return False
    return born < last if (born := _born(project)) else holds_older(project, *written)


def holds_older(folder, *written):
    """Something in the folder is older than these files."""
    with suppress(OSError), os.scandir(folder) as entries:
        last = max((os.stat(path).st_mtime_ns for path in written if os.path.exists(path)), default=0)
        return any(entry.stat(follow_symlinks=False).st_ctime_ns < last for entry in entries)
    return False


def apart_at(was, now):
    """The folders of two paths that have another name; what is below them is the same."""
    while os.path.basename(was) == os.path.basename(now) and "/" not in (was, now):
        was, now = os.path.dirname(was), os.path.dirname(now)
    return was, now


def moved(was, now, path):
    """The path that a folder has since was got the path now."""
    was, now = apart_at(was, now)
    return os.path.normpath(now + path[len(was):]) if f"{path}/".startswith(f"{was}/") else path


def _of_folder(copies, project):
    """These copies of own files are of that folder."""
    try:
        place = json.loads(Path(f"{copies}/{FOLDER_FILE}").read_text())
    except (OSError, ValueError, RecursionError):
        return False
    return same_folder(place, project, f"{copies}/{FOLDER_FILE}")


def _ino_of(copies):
    try:
        return str(json.loads(Path(f"{copies}/{FOLDER_FILE}").read_text())["ino"] or "")
    except (OSError, ValueError, TypeError, KeyError, RecursionError):
        return ""


def is_another(ino, project):
    """The folder at that path is not the one with this number."""
    return bool(ino) and ino_at(project) not in ("", ino)


def in_another(copies, project, top):
    """What to say when another folder stands at the path of the project that these copies are of, "" when it is that one, nothing, or not known."""
    return (f"Another folder stands at `{project}` now, not the one that these files came from, so ajx puts nothing into it. {_lies_in(copies, top)} "
            "Or move your project back to that path (and what stands there now aside), and ask `ajx status` again.") if is_another(_ino_of(copies), project) else ""


def _lies_in(copies, top):
    """Prints no command: ajx lays copies nowhere but back into the very folder that they came from. In another one a database of two times
    loses what was written since, and git can take a file there that it ignored in the project."""
    inner = os.path.isdir(f"{copies}/{top}") and os.listdir(f"{copies}/{top}")
    files = f" The files of the project are in `{shlex.quote(f'{copies}/{top}')}`." if inner else ""
    return (f"What ajx kept lies in `{shlex.quote(copies)}`, closed to other users and left out by git.{files} Take from there what you need. "
            "Never mix the files of a database or a repository from two times.")


def _project_in(copies):
    """The project, and the folder in these copies that stands for the project itself."""
    with suppress(*_DAMAGED):
        head = _head_of(copies)
        return os.fsdecode(base64.b64decode(head[3])), str(head[2].index(head[3]) if head[3] in head[2] else -1)
    return "", "-"


class AnotherFolder(ValueError):
    """These copies came from another folder than the one that stands there now: it says so to the person."""


def away_at(out, ino, project):
    """What to say of an attempt that did not look again and began in the folder with this number, when another one stands there now."""
    place = store(out).dir
    return next((in_another(f"{place}/{name}", os.path.realpath(project), "f") for name in sorted(_alls(place)) if _ino_of(f"{place}/{name}") == (ino or "")), "")


def put_back(folder):
    """Makes again what is gone, from the folder of an attempt: (what the person is told, what went wrong)."""
    from .project_files import _plain
    real = os.path.realpath(folder)
    if os.path.dirname(os.path.dirname(os.path.dirname(real))) != home() or not os.path.lexists(real):
        return "", f"{folder} is no folder of an attempt in {home()}. Type the command as `ajx status` prints it"
    try:
        units, away = _read(real)
    except AnotherFolder as exc:
        return "", str(exc)
    except _DAMAGED:
        return "", _cannot_read(real)
    head, of = _head_of(real), ""   # of: no more than this folder is looked at
    with suppress(*_DAMAGED):
        of = os.fsdecode(base64.b64decode(head[3]))
    if of and not os.path.isdir(of) and (head[0] != 2 or not os.path.isdir(os.path.dirname(of))):
        return "", f"{of} is not there, so nothing was brought back: ajx cannot tell where your project is now. If it was renamed or moved, move it back to that path, type this command again, and then give it its new name again. {_lies_in(real, _project_in(real)[1])}"
    back, failed = [], []
    # asked before the first is back: a repository of any name takes nothing more once it is one again
    made = _made_from(units)
    places, ino = [place for place in sorted(units, key=os.fsencode) if units[place].comes_back(place, made)], _ino_of(real)
    if not ino and places:
        print(f"NOTE ajx has no note of which folder these copies came from (an older ajx made none), so it cannot tell whether `{of}` is still the folder that they came from. It writes there.", file=sys.stderr, flush=True)
    all = [real]
    if of:   # what came back can have the damage of an earlier attempt
        all = list(of_project(of))
        all += [] if real in all else [real]   # the project was moved, or the store does not say what it is for
    first = next((units[place] for place in places if units[place].root == of), None)
    if first and not os.path.isdir(of):
        with suppress(OSError):
            first._folders_to(of)
            dev, is_now = number_of(of)   # before anything is in it: a put-back that is stopped can go on
            for one in all:
                if ino and _ino_of(one) == ino:
                    write_json(f"{one}/{FOLDER_FILE}", {"dev": dev, "ino": is_now})
    for place in places:
        try:
            units[place].put_back(place)
            back.append(_plain(place))
        except OSError as exc:
            failed.append(f"{_plain(place)} ({'something came there meanwhile' if os.path.lexists(place) else exc.strerror or exc})")
    failed += [f"{name} (its copy is not in the store any more)" for name in _missing_of(away)]
    said = "\n  ".join([f"Brought back {len(back)} of {len(back) + len(failed)}:", *back]) if back or failed else "Nothing to bring back: what can be is there."
    now = not_back(all, asked=Asked(of))
    unsure = "" if away is not None else " ajx cannot tell whether a copy is missing there, for it has no list of them."
    if not now.left or now.only_never:   # the copies stay: a run that is at work can take the files again, or they went to the place of a disk that is away
        what = "What lies there is back." if away is None else "All that ajx kept is back." if now.left else f"All that ajx named is back in `{of}`." if of else "All that ajx named is back."
        now.lines = [*now.lines, f"{what} The copies stay in `{real}`.{unsure} Delete that folder when you go on with your work: else ajx tells what you change there as not as before."]
    elif unsure:
        now.lines.append(f"The copies stay in `{real}`.{unsure}")
    return "\n".join([said, *now.lines]), f"not brought back: {', '.join(failed)}" if failed else ""


_DAMAGED = (OSError, ValueError, TypeError, IndexError, KeyError)


def _cannot_read(folder):
    return f"ajx cannot read all of its copies in `{folder}`: look there for what is missing in your folder"


class Now:
    """What not_back found: lines for the person, the command that is in the first of them ("" for none), the folders of
    attempts that hold something which is not back, or that ajx cannot read, and the places that it tells of."""

    def __init__(self):
        self.lines, self.command, self.left, self.told = [], "", [], set()
        self.away = []   # and of those that came from another folder than the one at that path now
        self.never, self.only_never = {}, False   # what is gone and has no copy; nothing else is

    def end(self):
        """How the person says that their folder is as they want it."""
        return f"When your folder is as you want it, or it was you, delete `{'` and `'.join(self.left)}`, and ajx says no more of this." if self.left else ""


class _Copied:
    """A copy that the person can take. stand, whole: of a database, what stands there now and the files of the copy."""

    def __init__(self, name, top):
        self.name, self.top, self.database, self.stand, self.whole = name, f"`{top}`", False, set(), set()


def not_back(folders, told=(), asked=None):
    """What of these folders does not stand in its place now, the newest folder first. Every place that tells a person of it
    asks here, and nothing remembers an answer. What other attempts on the project took of the same files is told with it: each
    alone would send the person from one copy to the next, and the last can have the damage of an earlier attempt. told: places
    that another answer beside this one tells of."""
    from .project_files import _plain
    now, asked = Now(), asked or Asked()
    gone, commands, taken, lefts, earlier, said, torn = [], [], {}, {}, {}, [], []
    own, is_left, is_earlier = {}, set(), set()   # the last two by place
    links = set()   # that stand in the place of a folder: root and name
    loose = {}   # commits that nothing leads to: {place: (unit, folder)}
    of_before = {}   # {folder: what is gone}: of the project under an earlier path
    brought = set()   # what the newer folders bring back, and the folders on the way
    for folder in folders:
        try:
            own[folder] = asked.read(folder)
        except AnotherFolder as exc:
            now.away.append(folder)
            said.append(str(exc))
            continue
        except _DAMAGED:
            if os.path.lexists(folder):
                now.left.append(folder)
                said.append(f"{_cannot_read(folder)}.")
            continue
        for place, unit in own[folder][0].items():
            if place not in told and not asked.is_back(unit, place):
                now.told |= {place, *unit.parts}
    for folder in asked.with_others(folders, now.told):
        try:
            mine, (units, away) = folder in own, asked.read(folder)
        except _DAMAGED:
            continue
        made, brings = _made_from(units), set()
        for place in asked.places(folder):
            unit = units[place]
            if not mine and place not in now.told and unit.kind != "c":
                continue
            if unit.kind == "c":
                if place not in told and (mine and not asked.is_back(unit, place) or asked.takes_out(unit, {*now.told, *told})):
                    now.told.add(place)
                    loose.setdefault(place, (unit, folder))
                    now.left += [folder] if mine and folder not in now.left else []
                continue
            name, newer, left = _plain(place[len(unit.root) + 1:]), taken.get(place), lefts.setdefault(unit.root, [])
            if place in told or asked.is_back(unit, place):
                if place not in is_left:
                    continue
                is_left.remove(place)
                is_earlier.add(place)
                # two attempts wrote to it: the earlier one may have made the version that is missed
                earlier.setdefault(unit.root, []).extend(one for one in left if one.name == name)
                left[:] = [one for one in left if one.name != name]
                continue
            now.left += [folder] if mine and folder not in now.left else []   # also when a newer one has the same: it speaks when that is deleted
            if place in is_earlier or newer and asked.is_back(unit, newer.kept):
                continue
            if not newer and unit.comes_back(place, made) and not _in_newer(brought, unit, place):
                taken[place], at = unit, place
                if folder in asked.moved:
                    of_before.setdefault(folder, []).append(name)
                    continue
                while at != unit.root and at not in brings:
                    brings.add(at)
                    at = os.path.dirname(at)
                gone.append(name)
                commands.append(f"ajx put-back {shlex.quote(folder)}")
                continue
            at = os.path.dirname(place)
            while len(at) > len(unit.root):
                if os.path.islink(at):
                    links.add((unit.root, _plain(at[len(unit.root) + 1:])))
                at = os.path.dirname(at)
            one = _Copied(name, unit.top)
            if unit.kind == "b" and any(mark[0] == "b" and (part == place or part.startswith(place) and part[len(place)] in "-._/") for part, mark in (away or {}).items()):
                torn.append(f"{name} can be a database, and its copy in `{unit.top}` is not whole: a file of it is missing there.")
            elif unit.kind == "b":
                parts = unit.parts if place in unit.parts else {place: unit.kept}   # else a folder
                one.database = True
                one.stand = {_plain(part[len(unit.root) + 1:]) for part in parts if os.path.lexists(part)}
                one.whole = {_plain(part[len(unit.root) + 1:]) for part, copied in parts.items() if copied}
            left.append(one)
            is_left.add(place)
        brought |= brings
    if gone:
        now.command = "; ".join(dict.fromkeys(commands))   # each of them, also when one before it misses a copy
        gone.sort(key=lambda name: repo_of(name) not in ("", name))   # the person's own files first
        said.insert(0, f"ajx kept what is gone now: {_some(gone)}. This brings it back and writes over nothing: `{now.command}`.")
    said[bool(gone):bool(gone)] = [f"ajx kept what is gone now: {_some(names)}. Your project had another path then, and `ajx put-back` knows only that one. {_lies_in(folder, _project_in(folder)[1])}"
                                   for folder, names in of_before.items()]

    if loose:
        refs_at = {unit.repo: _refs_at(unit.repo) for unit, _ in loose.values()}
        brings = {place: _brings_ref(unit, refs_at[unit.repo]) if is_repo(unit.repo) else "" for place, (unit, _) in loose.items()}
        away = {place: f"; its repository `{unit.repo}` is not there now, and once it is back `ajx status` says how" for place, (unit, _) in loose.items() if not is_repo(unit.repo)}
        show = [f"Then `{_git_for(unit)} show refs/tags/{_staged_tag(unit.kept)}` shows what was staged. " for place, (unit, _) in loose.items() if brings[place] and unit.ref.startswith(STAGED)][:1]
        shown = [f"the {'staged version of' if unit.ref.startswith(STAGED) else 'stash' if unit.text else 'tag' if unit.ref.startswith('refs/tags/') else 'branch'} "
                 f"{_plain(unit.text.partition(chr(10))[2] if unit.ref.startswith(STAGED) else unit.text or unit.ref.split('/', 2)[2])} ({unit.kept[:12]}{'' if brings[place] else away.get(place) or ', which git has cleaned up since, and ajx has no copy'})" for place, (unit, _) in loose.items()]
        steps, at = " && ".join(dict.fromkeys(filter(None, brings.values()))), "` and `".join(dict.fromkeys(folder for _, folder in loose.values()))
        stashes = [unit for place, (unit, _) in loose.items() if brings[place] and unit.text and not unit.ref.startswith(STAGED)]
        gone = "Deleted while the attempt ran, and no branch or tag leads to its commits now"
        if all(unit.ref.startswith(STAGED) for unit, _ in loose.values()):
            gone = "Dropped while the attempt ran, and no file and no commit has it now"
        said.append(f"{gone}: {_some(shown)}. " + f"To bring it back, which writes over nothing, type `{steps}`. " * bool(steps) + "".join(show)
                    + "What a stash held stands in your files now, as after `git stash pop`: type that before you copy an earlier version over them. "
                    * any(_stands(unit.repo, top, unit.kept, time.monotonic() + 20) for unit in stashes for top in _stash_tops(unit))
                    + "Then `git stash pop --index` brings the staged part of a stash back too; when git refuses, `git diff 'stash@{0}^1' 'stash@{0}^2'` shows it. " * any(map(_has_staged, stashes))
                    + f"If that was you, and you need nothing else from there, delete `{at}`, and ajx says no more of it.")

    def names(all):
        return sorted({one.name for one in all}, key=os.fsencode)

    def listed(names):
        return ", ".join(sorted(names, key=os.fsencode))

    order = " (the newest first; the last is from before the first loss)"
    for root in sorted((root for root in lefts if lefts[root]), key=os.fsencode):
        left, places = lefts[root], list(dict.fromkeys(one.top for one in lefts[root]))
        groups, bases = {}, []   # databases with copies in the same places
        for name in names(left):
            if found := [one for one in left if one.database and one.name == name]:
                bases.append(name)
                groups.setdefault(tuple(one.top for one in found), []).append(found)
        said.append(f"Not as before in `{root}`, and for you to decide: {_some(names(left))}. What stood there before lies under the same "
                    f"names in {', '.join(places)}{f': take each from one place only{order}' * (len(places) > 1)}."
                    + " End each program that writes to one of them before you copy it back." * (len(bases) < len(names(left))))
        for tops, of in groups.items():   # the files of two moments do not fit
            stand = set().union(*(one.stand for found in of for one in found))
            what = "; ".join(f"from {top}: {', '.join(listed(found[i].whole) for found in of)}" for i, top in enumerate(tops))
            said.append(f"Before you open {_some([found[0].name for found in of])} again: it can be a database, which is whole only with all its files. End the programs that "
                        f"use it, {f'move {listed(stand)} away, ' if stand else ''}then copy back {f'all from one place only{order}: ' * (len(tops) > 1)}{what}.")
    for root in sorted((root for root in earlier if earlier[root]), key=os.fsencode):
        said.append(f"In `{root}`, now as before an earlier attempt: {_some(names(earlier[root]))}. If you put that back, there is nothing more to do for it. "
                    f"If not: what a later attempt found there lies under the same names in {', '.join(dict.fromkeys(one.top for one in earlier[root]))}.")
    for root, name in sorted(links):
        said.append(f"In `{root}`, {name} is a link now: what you copy there goes into the folder that it leads to. Move it away, "
                    "then ask `ajx status` again: ajx can bring back what stood there.")
    said += torn
    for folder in folders:
        if missing := _missing_of(own.get(folder, ({}, None))[1]):
            said.append(f"Copies that ajx kept are not in `{folder}` any more: {_some(missing)}.")
            now.left += [folder] if folder not in now.left else []
        if folder in own and (never := _never_of(own[folder][1], asked.project if folder in asked.moved else _project_in(folder)[0])):
            now.never |= never
            now.left += [folder] if folder not in now.left else []
    if now.never:
        now.only_never = not said
        said.append(f"Gone, and ajx has no copy: {_some([now.never[name] for name in sorted(now.never, key=os.fsencode)])}. What an install or a build made, it makes again.")
    now.lines = said
    return now


def _staged_tag(ident):
    """The tag that brings it back. Not the index: what is staged there when the person types the command can stand nowhere else."""
    return f"staged-{ident[:7]}"


def _git_for(unit):
    """Begins a command for the repository. The folder of its files can be moved or gone when it is typed."""
    if os.path.basename(unit.repo) == ".git":
        return f"git -C {shlex.quote(os.path.dirname(unit.repo))}"
    return f"git --git-dir={shlex.quote(unit.repo)}" + " --work-tree=." * bool(unit.text)   # a stash asks for one, and that of a submodule can be gone


def _brings_ref(unit, there):
    """The command that names the commit again. A name that is taken now, or that a screen cannot show, gets another form."""
    from .owncopy import ask_git   # it imports this module
    from .project_files import _plain
    git = _git_for(unit)
    short = unit.kept[:7]
    if ask_git(unit.repo, None, "", "--git-dir=.", "--work-tree=.", "cat-file", "-e", unit.kept)[1]:   # git cleaned it up since
        if ask_git(unit.own, None, "", "--git-dir=.", "cat-file", "-e", unit.kept)[1]:
            return ""
        git = f"{git} fetch --no-tags {shlex.quote(unit.own)} refs/kept/{unit.kept} && {git}"
    if unit.ref.startswith(STAGED):
        return f"{git} -c tag.gpgSign=false tag {_staged_tag(unit.kept)} {unit.kept}"   # to sign it git would ask for a message
    if unit.text:
        return f"{git} stash store -m {shlex.quote(_plain(unit.text))} {unit.kept}"
    _, kind, name = unit.ref.split("/", 2)
    if _plain(name) != name:
        name = f"unnamed-{short}"
    if any(f"{ref}/".startswith(f"refs/{kind}/{name}/") or f"refs/{kind}/{name}/".startswith(f"{ref}/") for ref in there):
        name = f"{name.replace('/', '-')}-before-{short}"
    if name[0] == "-":   # git would take it for an option; '': only when there is none
        return f"{git} update-ref {shlex.quote(f'refs/{kind}/{name}')} {unit.kept} ''"
    return f"{git} {'-c tag.gpgSign=false tag' if kind == 'tags' else 'branch'} {shlex.quote(name)} {unit.kept}"


class Asked:
    """What the store and the project answered already, for questions that are asked at once: each card of a page asks for its
    own attempt, and all look at the same folders. Never keep one for later. project: where it stands now; copies of it from an
    earlier path are compared there."""

    def __init__(self, project=""):
        self.project, self.moved = os.path.realpath(project) if project else "", set()
        self.units, self.backs, self.others = {}, {}, {}
        self.stands = {}   # {the commit of a stash that only files can hold now: the places of these}

    def read(self, folder):
        if folder not in self.units:
            try:
                if self.project and _project_in(folder)[0] not in ("", self.project) and _of_folder(folder, self.project):
                    self.moved.add(folder)
                units = _read(folder, self.project if folder in self.moved else "")
                self.units[folder] = units, sorted(units[0], key=os.fsencode)
            except _DAMAGED as exc:
                self.units[folder] = exc, []
        found = self.units[folder][0]
        if isinstance(found, Exception):
            raise found
        return found

    def places(self, folder):
        return self.units[folder][1]

    def is_back(self, unit, place):
        key = unit.kind, unit.kept, place
        if key not in self.backs and unit.kind == "c" and not unit.ref.startswith(STAGED) and is_repo(unit.repo):   # all of one folder at once: a large repository takes a second
            mine = {at: one for units, _ in self.units.values() if isinstance(units, tuple) for at, one in units[0].items() if one.kind == "c" and one.repo == unit.repo and not one.ref.startswith(STAGED)}
            loose = _loose(unit.repo, [(one.ref, one.kept, one.files if one.text else None, one.told) for one in mine.values()])
            self.backs.update({("c", one.kept, at): (one.ref, one.kept) not in loose for at, one in mine.items()})
        if key not in self.backs:
            self.backs[key] = unit.is_back(place)
        return self.backs[key]

    def takes_out(self, unit, told):
        """A file of the stash is among those that ajx tells an earlier version of, and the work of the stash stands in no commit: who
        copies that version back takes the work out of the last place that has it."""
        if not unit.text or unit.ref.startswith(STAGED):
            return False
        if unit.kept not in self.stands:
            only = is_repo(unit.repo) and _loose(unit.repo, [(unit.ref, unit.kept, unit.files, 0)])
            self.stands[unit.kept] = _stash_files(unit) if only else set()
        return not self.stands[unit.kept].isdisjoint(told)

    def with_others(self, folders, missed):
        """These folders and those of other attempts on the project that hold one of the missed places, or a stash with one, the newest first."""
        project, found = None, []
        for folder in folders if missed else ():
            with suppress(*_DAMAGED):
                project = self.project if folder in self.moved else os.fsdecode(base64.b64decode(_head_of(folder)[3]))
                break
        if project and project not in self.others:
            self.others[project] = list(of_project(project))
        for folder in self.others.get(project, ()):
            with suppress(*_DAMAGED):
                if folder in folders or not missed.isdisjoint(self.read(folder)[0]) or any(self.takes_out(unit, missed) for unit in self.read(folder)[0].values()):
                    found.append(folder)
        return found + [folder for folder in folders if missed and folder not in found]   # an older ajx did not write down the project


def _in_newer(brought, unit, place):
    """It is of a repository of any name that newer folders make whole again; nothing goes into that one then."""
    up = os.path.dirname(place)
    while up not in (unit.root, "/"):
        if up in brought and all(f"{up}/{part}" in brought or os.path.lexists(f"{up}/{part}") for part in REPO_PARTS[".git"]):
            return True
        up = os.path.dirname(up)
    return False


def words(records, asked=None):
    return " ".join(now_of(records, asked).lines)


def lines(records):
    return now_of(records).lines


def now_of(records, asked=None):
    """not_back for what these attempts have on record, with the rest that a person is told of them. Only folders of this
    person's own store count, whatever a record says."""
    folders, missing, more, stays, place, unasked = [], [], 0, None, home(), []
    for record in sorted((record for record in records if isinstance(record, dict)), key=lambda record: str(record.get("since"))):
        folders += [folder for folder in record.get("kept") or [] if os.path.dirname(os.path.dirname(os.path.dirname(folder))) == place]
        lost = record.get("no_copy") or {}
        if lost.get("in"):
            names = lost.get("files") or []
            unasked.append(f"ajx did not look for its copies of {_some(names + [''] * ((lost.get('count') or 0) - len(names)))}: it put them into `{shlex.quote(lost['in'])}`, and works with another store now. Look there.")
            lost = {}
        missing += [name for name in lost.get("files") or [] if name not in missing]
        more = max(more, (lost.get("count") or 0) - len(lost.get("files") or []))
        held = record.get("stays") or {}
        if held and os.path.dirname(held["in"]) == place and os.path.isdir(held["in"]) and _alls(held["in"]):
            stays = held
    now = not_back(folders[::-1], asked=asked)
    said = now.lines
    if told := {name for name in missing for one in now.never if f"{name}/".startswith(f"{one}/")}:   # above, in short
        missing, more = [name for name in missing if name not in told], 0
    if missing:
        said.append(f"ajx has no earlier copy of {_some(missing + [''] * more)}.")
    said += dict.fromkeys(unasked)
    if stays:
        said.append(f"{stays['why']}, so ajx removed none of its copies: your files as they were before lie in `{stays['in']}`. Delete that folder when you "
                    "do not need them.")
    return now


# What an attempt took from the person's folder outlives its output folder: a run in a fresh one gets the project as it is
# now, and no report there tells of it. So who asks what ajx keeps of a project asks the store, not the reports, and not_back
# compares anew each time (Go: spec/kept_now.go).

def _outputs():
    """(the folder of a store, the output folder that it is for)"""
    place = home()
    for folder in sorted(glob.glob(f"{glob.escape(place)}/*")) if place else ():
        with suppress(OSError, ValueError, TypeError, IndexError, KeyError):   # none of ajx's
            out = os.fsdecode(base64.b64decode(json.loads(Path(f"{folder}/of").read_text())[1]))
            if os.path.basename(folder) == _id(out):
                yield folder, out


def of_project(project):
    """The folders of all attempts on this project, the newest first: {folder: its output folder}."""
    found = []
    for place, out in _outputs():
        for folder in glob.glob(f"{glob.escape(place)}/runs/*"):
            with suppress(OSError, ValueError, TypeError, IndexError):
                _, at, _, of = _head_of(folder)
                if _NAME.fullmatch(os.path.basename(folder)) and (os.fsdecode(base64.b64decode(of)) == os.path.realpath(project) or _of_folder(folder, os.path.realpath(project))):
                    found.append((str(at), folder, out))
    found = sorted(sorted(found, key=lambda one: os.fsencode(one[1])), key=lambda one: one[0], reverse=True)
    return {folder: out for _, folder, out in found}


def orphans(project):
    """Copies of this project that no report tells of: an ajx was killed, and then the reports were removed.
    [(the store, the output folder, where the copies lie, what to say when they came from another folder)]"""
    from . import kept_reports   # it imports this module
    found = []
    for place, out in _outputs():
        if not os.path.isdir(f"{out}/runs") and (not glob.glob(f"{glob.escape(place)}/reports/runs/*") or store_at(out).looks()):   # else it was looked at since
            of, away, today, project = [], "", out, os.path.realpath(project)
            for name in sorted(_alls(place)):
                with suppress(OSError, ValueError, TypeError, IndexError):
                    was = os.fsdecode(base64.b64decode(read_records(f"{place}/{name}/marks")[0][1]))
                    if was == project or _of_folder(f"{place}/{name}", project):
                        of.append(f"`{place}/{name}/f`")
                        away, today = away or in_another(f"{place}/{name}", project, "f"), moved(was, project, out)
            if today != out:   # what went along with the project is looked at there
                left = [path for path in store_at(out).looks() if kept_reports.token_of(path.parent) != kept_reports.token_of(f"{today}/runs/{path.parent.name}")]
                if not left and (os.path.isdir(f"{today}/runs") or glob.glob(f"{glob.escape(place)}/reports/runs/*")):
                    continue
            found += [(place, out, of, away)] if of else []
    return found
