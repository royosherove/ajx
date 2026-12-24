"""What several links of the starting files lead to outside them (`npm link` of one library in two packages, a shared
settings file) is one in the workspace too, while an attempt runs: it lies in SHARED_LINKS, and each link leads there. What
is done to a link is then done to the link alone, as in the person's project. Before the workspace is kept with the
reports, own_places gives each link's place a copy of its own: what git ignores and what the pages show goes by the place
of a file. The Go CLI does the same (internal/spec/sharedlinks.go), and each finishes what the other began."""

import os
import re
import shutil
import stat
from contextlib import contextmanager

from .spec import SpecError, _inside

SHARED_LINKS = ".shared-links"   # the folder at the top of a workspace that holds it
# The folders of a repository in which no link is looked for.
GIT_INNER = ("objects", "refs", "worktrees")
_PART = ".ajx-part-"   # a copy that is not whole yet
# A path that owncopy wrote for an editable install, as seen from its file.
_SITE_STEP = re.compile(r"""(f_locals\['sitedir'\], |realpath\(__file__ \+ )(?:'([^'\\\n]*)'|"([^"\\\n]*)")""")


class Outside:
    """What links lead out to, resolved, and the place of its copy; none is in another one.
    shortcut: files with two names (hard links), a folder mounted at two places and links that differ only in case on a
    Mac are not seen as one."""

    def __init__(self, fixture, workspace, links=True):
        self.fixture, self.workspace = fixture, workspace
        self.targets = []   # where each link leads, once per link
        self.places, self.shared = {}, ""   # shared: the folder of these copies, "" when each is at its one link's place
        if links:
            self.follow()

    def follow(self):
        """Finds what links lead out to, and places it: at its one link's place, or, when several lead to one of these, all
        in SHARED_LINKS. There the places are to each other as they are outside: Node looks for a package's neighbours
        from its real place."""
        links, out = [], set()

        def find(source, path):
            real = os.path.realpath(source)
            links.append((source, path, real))
            self.targets.append(real)
            if self.copied(real) or real in out:
                return None
            out.add(real)
            return real
        self.each_link(self.fixture, self.workspace, find)
        for real in sorted(out, key=os.fsencode):   # an outer folder before what is in it
            if not self.around(real):
                self.places[real] = ""
        ways = {}
        links = [link for link in links if self.leads_out(*link)]
        for source, path, real in links:
            root = self.around(real)
            ways.setdefault(root, []).append(source)
            if real == root and not self.places[root]:
                self.places[root] = path
        if all(len(sources) < 2 for sources in ways.values()):
            return
        self.shared = os.path.join(self.workspace, SHARED_LINKS)
        if os.path.lexists(self.shared):
            raise SpecError(f"the starting files hold {SHARED_LINKS}, a name that ajx needs in the workspace: several links there lead "
                            "to one place outside them. Rename it")
        common = os.path.commonpath([os.path.dirname(root) for root in self.places])
        for root in self.places:
            packages = "/node_modules/" not in root + "/" and all("/node_modules/" in source for source in ways.get(root, ()))
            # as before, a test runner or a linter that is started for the project passes over a package
            self.places[root] = os.path.join(self.shared, ".packages/node_modules" if packages else "", os.path.relpath(root, common))
        with opened(self.workspace):
            os.mkdir(self.shared)
        for source, path, real in sorted(links, key=lambda link: os.fsencode(link[2])):
            to = self.counterpart(real)
            if os.path.lexists(to):
                remove_copy(path)
            else:
                _move_into(path, to)
            text = to if os.path.isabs(os.readlink(source)) else os.path.relpath(to, os.path.realpath(os.path.dirname(path)))
            with opened(os.path.dirname(path)):
                os.symlink(text, path)
        self.neighbours()

    def neighbours(self):
        """Puts a package beside those that it has beside it outside, when they were copied too: pnpm gives each package
        its dependencies so."""
        for root, at in self.places.items():
            folder, own = os.path.dirname(root), os.path.dirname(at)
            if os.path.basename(folder).startswith("@"):
                folder, own = os.path.dirname(folder), os.path.dirname(own)
            if os.path.basename(folder) != "node_modules":
                continue
            names = []
            for name in _names(folder):
                names += [name, *(os.path.join(name, inner) for inner in (_names(os.path.join(folder, name)) if name.startswith("@") else ()))]
            for name in names:
                to, place = self.counterpart(os.path.realpath(os.path.join(folder, name))), os.path.join(own, name)
                if to and os.path.lexists(to) and not os.path.lexists(place):
                    os.makedirs(os.path.dirname(place), exist_ok=True)
                    os.symlink(os.path.relpath(to, os.path.dirname(place)), place)

    def apart(self):
        """Keeps SHARED_LINKS out of the workspace's git: a commit does not take it, and `git clean` passes over it, for it
        looks like another repository."""
        git, own = os.path.join(self.workspace, ".git"), os.path.join(self.shared, ".git")
        if not self.shared or not os.path.isdir(git):
            return
        for folder in (f"{git}/info", f"{own}/objects", f"{own}/refs"):
            os.makedirs(folder, exist_ok=True)
        with open(f"{own}/HEAD", "w", encoding="utf-8") as handle:
            handle.write("ref: refs/heads/main\n")
        exclude, text = f"{git}/info/exclude", b""
        if os.path.exists(exclude):
            with open(exclude, "rb") as handle:
                text = handle.read().removesuffix(b"\n") + b"\n"
            mode = stat.S_IMODE(os.stat(exclude).st_mode)
            os.chmod(exclude, mode | 0o200)
        with open(exclude, "wb") as handle:
            handle.write(text + f"/{SHARED_LINKS}/\n".encode())
        if text:
            os.chmod(exclude, mode)

    def copied(self, path):
        """Whether the resolved path has a copy at its own place in the workspace."""
        return _inside(path, self.fixture) and os.path.lexists(self.workspace + path[len(self.fixture):])

    def leads_out(self, source, _, real):
        """The link is a way of its own to something outside. One that leads to another copied link, or stays in the folder
        it is in, is settled by relink."""
        root = self.around(real)
        if not root or self.around(source) == root:
            return False
        by = _read_step(source)
        if self.copied(by) and os.path.exists(by) and os.path.samefile(source, by):
            return False   # by way of one
        step = link_step(source)
        return not os.path.islink(step) or not self.copied(step) and not self.around(step)

    def around(self, path):
        """The outermost place outside that path is in, "" for none."""
        while path not in self.places:
            above = os.path.dirname(path)
            if above == path:
                return ""
            path = above
        return path

    def counterpart(self, path):
        """The workspace's copy of the resolved path, "" for what was not copied."""
        root = self.around(path)
        if root and self.places[root]:
            return self.places[root] + path[len(root):]
        return self.workspace + path[len(self.fixture):] if _inside(path, self.fixture) else ""

    def each_link(self, src, dst, visit):
        """Calls visit for each link below the resolved folder src that was copied to dst, by name, and goes on in the
        folder that visit returns."""
        try:
            entries = sorted(os.scandir(src), key=lambda e: os.fsencode(e.name))
        except OSError:
            return   # what cannot be read was not copied either
        repository = is_repository(dst)
        for entry in entries:
            to = os.path.join(dst, entry.name)
            if not os.path.lexists(to) or entry.name == ".git" and not os.path.isdir(to):
                continue   # left out of the copy; git_file
            follow = visit(entry.path, to) if entry.is_symlink() else entry.path
            if follow and os.path.isdir(follow) and not (repository and entry.name in GIT_INNER):
                self.each_link(follow, to, visit)

    def reached(self, src):
        """Whether a link leads to the folder src, or to one that holds it, beside the place of its copy: a program can
        then see it at another place."""
        return sum(_inside(src, target) for target in self.targets) > (0 if self.shared or _inside(src, self.fixture) else 1)


def _names(folder):
    try:
        return sorted(os.listdir(folder))
    except OSError:
        return []


def is_repository(folder):
    return os.path.isfile(f"{folder}/HEAD") and os.path.isdir(f"{folder}/objects") and os.path.isdir(f"{folder}/refs")


def link_step(link):
    """Where one step of the link leads, its folder resolved."""
    step = os.readlink(link)
    if not os.path.isabs(step):
        step = os.path.join(os.path.realpath(os.path.dirname(link)), step)
    step = os.path.normpath(step)
    return os.path.join(os.path.realpath(os.path.dirname(step)), os.path.basename(step))


def _read_step(link):
    """Where one step of the link leads as it reads."""
    return os.path.normpath(os.path.join(os.path.dirname(link), os.readlink(link)))


@contextmanager
def opened(folder):
    """The body changes what is in the folder, also when nobody may write there."""
    mode = stat.S_IMODE(os.stat(folder).st_mode)
    os.chmod(folder, mode | 0o700)
    try:
        yield
    finally:
        os.chmod(folder, mode)


def remove_copy(path):
    """Removes a part of the workspace, also from and with folders that nobody may write in."""
    with opened(os.path.dirname(path)):
        if os.path.isdir(path) and not os.path.islink(path):
            os.chmod(path, 0o700)
            for folder, folders, _ in os.walk(path):
                for name in folders:
                    if not os.path.islink(os.path.join(folder, name)):
                        os.chmod(os.path.join(folder, name), 0o700)
            shutil.rmtree(path)
        else:
            os.remove(path)


def _rename_closed(source, target):
    mode = os.lstat(source).st_mode
    if not stat.S_ISDIR(mode):
        os.rename(source, target)
        return
    os.chmod(source, stat.S_IMODE(mode) | 0o700)   # its ".." changes
    os.rename(source, target)
    os.chmod(target, stat.S_IMODE(mode))


def _move_into(source, target):
    os.makedirs(os.path.dirname(target), exist_ok=True)
    with opened(os.path.dirname(source)), opened(os.path.dirname(target)):
        _rename_closed(source, target)


# ---------------------------------------------------------------- the kept workspace


def shared_places(workspace):
    """All places in the workspace that lead into SHARED_LINKS, also through each other, each with what it leads to."""
    giver = _Giver(workspace, dry=True)
    if os.path.isdir(giver.shared):
        giver.all()
    return giver.places


def own_places(workspace):
    """Makes each of them a copy, and removes SHARED_LINKS. When it was cut, the next call goes on."""
    giver = _Giver(workspace)
    if os.path.isdir(giver.shared):
        giver.all()
        remove_copy(giver.shared)


def same_places(places, name):
    """The other places that name, a path in the workspace, had while the attempt ran."""
    out = []
    for place, of in places:
        if name.startswith(place + "/"):
            whole = of + name[len(place):]
            out += [other + whole[len(its):] for other, its in places if whole.startswith(its + "/")]
    return [other for other in dict.fromkeys(out) if other != name]


def _raise(problem):
    raise problem


class _Giver:
    def __init__(self, workspace, dry=False):
        self.workspace, self.dry, self.places = os.path.realpath(workspace), dry, []
        self.shared = os.path.join(self.workspace, SHARED_LINKS)

    def all(self):
        links = []
        for folder, folders, files in os.walk(self.workspace, onerror=_raise):
            if folder == self.workspace:
                folders.remove(SHARED_LINKS)
            folders.sort(key=os.fsencode)
            for name in sorted([*folders, *files], key=os.fsencode):
                path = os.path.join(folder, name)
                if name.startswith(_PART) and not self.dry:
                    whole = os.path.join(folder, name[len(_PART):])
                    if name in folders:
                        folders.remove(name)
                    if os.path.lexists(whole):
                        remove_copy(path)
                    else:
                        with opened(folder):
                            _rename_closed(path, whole)
                elif os.path.islink(path) and _inside(_read_step(path), self.shared):
                    links.append(path)
        for path in sorted(links, key=os.fsencode):
            real = self.held(path, ())
            if not real:
                continue   # it leads nowhere for the worker either
            self.note(path, real)
            part = os.path.join(os.path.dirname(path), _PART + os.path.basename(path))
            if self.dry:
                self.give(real, real, path, part, (real,))
                continue
            with opened(os.path.dirname(path)):
                self.give(real, real, path, part, (real,))
                os.remove(path)
                _rename_closed(part, path)

    def note(self, place, real):
        self.places.append([os.path.relpath(place, self.workspace), os.path.relpath(real, self.shared)])

    def held(self, link, around):
        """What the link leads to in SHARED_LINKS, unless that is around it: the worker can have made a circle."""
        real = os.path.realpath(link)
        return real if os.path.exists(real) and _inside(real, self.shared) and not any(_inside(outer, real) for outer in around) else ""

    def give(self, src, top, place, dst, around):
        """Copies src, a part of top, to dst, which will be at place."""
        info = os.lstat(src)
        mode = stat.S_IMODE(info.st_mode)
        if stat.S_ISLNK(info.st_mode):
            text, step = os.readlink(src), _read_step(src)
            if _inside(step, self.shared) and not _inside(step, top):
                if real := self.held(src, around):
                    self.note(place, real)
                    self.give(real, real, place, dst, (*around, real))
                    return
            elif _inside(step, top):
                text = os.path.relpath(step, os.path.dirname(src))
            elif _inside(step, self.workspace):
                text = os.path.relpath(step, os.path.dirname(place))
            if not self.dry:
                os.symlink(text, dst)
        elif stat.S_ISREG(info.st_mode):
            if not self.dry:
                if not mode & 0o400:   # the worker closed it to everybody; it goes when all is copied
                    os.chmod(src, mode | 0o600)
                shutil.copy2(src, dst)
                os.chmod(dst, mode)
        elif stat.S_ISDIR(info.st_mode):   # not a socket, a pipe
            if not self.dry:
                if mode & 0o500 != 0o500:
                    os.chmod(src, mode | 0o700)
                os.mkdir(dst, 0o700)
            for name in sorted(os.listdir(src), key=os.fsencode):
                self.give(os.path.join(src, name), top, os.path.join(place, name), os.path.join(dst, name), around)
            if not self.dry:
                from .owncopy import is_venv
                if is_venv(dst):
                    self.venv(src, top, place, dst)
                shutil.copystat(src, dst)
                os.utime(dst, ns=(info.st_atime_ns, info.st_mtime_ns))
                os.chmod(dst, mode)

    def venv(self, src, top, place, dst):
        """Turns the paths to the workspace's source in the copy of an environment to its new place."""
        from .owncopy import _read, _rewrite, site_files
        for file in site_files(dst):
            rel, text = os.path.dirname(file)[len(dst):], _read(file)

            def turn(m):
                step, up = m[2] or m[3] or "", "/../" if m[1].startswith("realpath") else ""
                if not step.startswith(up):
                    return m[0]
                to = os.path.normpath(os.path.join(src + rel, step[len(up):]))
                if _inside(to, top):
                    return m[0]
                if _inside(to, self.shared):
                    at = os.path.relpath(to, self.shared)
                    found = next(((p, of) for p, of in self.places if _inside(at, of)), None)
                    if not found:
                        return m[0]
                    to = os.path.join(self.workspace, found[0]) + at[len(found[1]):]
                return m[1] + repr(up + os.path.relpath(to, place + rel))
            if (turned := _SITE_STEP.sub(turn, text)) != text:
                _rewrite(file, turned)
