"""What several links of the starting files lead to outside them (`npm link` of one library in two packages, a shared
settings file) is one for the worker too, while an attempt runs: it lies in shared_folder, beside the workspace as it lies beside the
project, and each link leads there. What
is done to a link is then done to the link alone, as in the person's project. Before the workspace is kept with the
reports, own_places gives each link's place a copy of its own: what git ignores and what the pages show goes by the place
of a file. The Go CLI does the same (internal/spec/sharedlinks.go), and each finishes what the other began."""

import os
import re
import shutil
import stat
from contextlib import contextmanager

from .spec import _inside

# The folders of a repository in which no link is looked for.
GIT_INNER = ("objects", "refs", "worktrees")
_PART = ".ajx-part-"   # a copy that is not whole yet
# A path that owncopy wrote for an editable install, as seen from its file.
_SITE_STEP = re.compile(r"""(f_locals\['sitedir'\], |realpath\(__file__ \+ )(?:'([^'\\\n]*)'|"([^"\\\n]*)")""")


def shared_folder(workspace):
    """The folder beside a workspace that holds what several links lead to."""
    return f"{workspace}-shared"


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
        in shared_folder. There the places are to each other as they are outside: Node looks for a package's neighbours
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
        self.shared = shared_folder(self.workspace)
        common = os.path.commonpath([os.path.dirname(root) for root in self.places])
        for root in self.places:
            self.places[root] = os.path.join(self.shared, os.path.relpath(root, common))
        os.mkdir(self.shared)
        for source, path, real in sorted(links, key=lambda link: os.fsencode(link[2])):
            to = self.counterpart(real)
            if os.path.lexists(to):
                remove_copy(path)
            else:
                _move_into(path, to)
            with opened(os.path.dirname(path)):
                os.symlink(to, path)
        for source, path, real in links:   # now that each folder is where it stays
            if not os.path.isabs(os.readlink(source)):
                with opened(os.path.dirname(path)):
                    os.remove(path)
                    os.symlink(os.path.relpath(self.counterpart(real), os.path.realpath(os.path.dirname(path))), path)
        self.neighbours()
        self.fallback(links)

    def fallback(self, links):
        """Lets a package find what the project has beside the links to it: with a copy at the link's place it did, and outside
        it finds what was installed above it, which no link leads to. The packages of the project come last, after all that
        was copied."""
        own = os.path.join(self.shared, "node_modules")
        if os.path.lexists(own):
            return
        folders = [os.path.realpath(os.path.dirname(path)) for _, path, _ in sorted(links, key=lambda link: os.fsencode(link[2])) if os.path.isdir(path)]
        for packages in (True, False):
            self.beside([folder for folder in folders if ("/node_modules/" in folder + "/") == packages], own)

    def beside(self, folders, own):
        """Links in own what is installed at folders and above them: what is near before what is at the top."""
        seen = set()
        for folder in folders:   # it grows
            if _inside(folder, self.workspace) and folder not in seen:
                seen.add(folder)
                folders.append(os.path.dirname(folder))
                source = os.path.join(folder, "node_modules")
                for name in _packages_in(source):
                    place = os.path.join(own, name)
                    if not os.path.lexists(place):
                        os.makedirs(os.path.dirname(place), exist_ok=True)
                        os.symlink(os.path.relpath(os.path.join(source, name), os.path.dirname(place)), place)

    def neighbours(self):
        """Puts a package beside those that it has beside it outside, when they were copied too: pnpm gives each package
        its dependencies so."""
        seen = set()
        for root, at in self.places.items():
            folder, own = os.path.dirname(root), os.path.dirname(at)
            if os.path.basename(folder).startswith("@"):
                folder, own = os.path.dirname(folder), os.path.dirname(own)
            if os.path.basename(folder) != "node_modules" or folder in seen:
                continue
            seen.add(folder)
            for name in _packages_in(folder):
                to, place = self.counterpart(os.path.realpath(os.path.join(folder, name))), os.path.join(own, name)
                if to and os.path.lexists(to) and not os.path.lexists(place):
                    os.makedirs(os.path.dirname(place), exist_ok=True)
                    os.symlink(os.path.relpath(to, os.path.dirname(place)), place)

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
            if entry.name.startswith("python") and os.path.basename(dst) == "bin" and _is_venv(os.path.dirname(dst)) and not os.path.isdir(to):
                continue   # owncopy makes it a link to the interpreter again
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


def _packages_in(folder):
    """The names in a node_modules, those of a scope one by one."""
    out = []
    for name in _names(folder):
        if name.startswith("@"):
            out += [os.path.join(name, inner) for inner in _names(os.path.join(folder, name))]
        elif not name.startswith("."):
            out.append(name)
    return out


def _is_venv(folder):
    from .owncopy import is_venv   # it imports this module
    return is_venv(folder)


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
    """All places in the workspace that lead into the shared folder, also through each other, each with what it leads to."""
    giver = _Giver(workspace, dry=True)
    if os.path.isdir(giver.shared):
        giver.all()
    return giver.places


def shared_as(places, name):
    """What name, a path in the workspace, was in the shared folder while the attempt ran, "" for nothing."""
    return next((of + name[len(place):] for place, of in places or () if (name + "/").startswith(place + "/")), "")


def leads_back(spec, workspace, next, places, was=""):
    """waysback.leads_back for the workspace and for what lies in the shared folder. Not looked at there is what only links in
    a node_modules lead to, as in a workspace."""
    from . import waysback   # it imports owncopy, which imports this module
    shared = shared_folder(os.path.realpath(workspace))
    if was or not os.path.isdir(shared):
        return waysback.leads_back(spec, workspace, next, was)
    out, looked = [waysback.leads_back(spec, workspace, next, shared)], set()
    fixture, own = spec["task"].get("fixture_dir"), (os.path.realpath(workspace), shared)
    for place, of in places or ():
        at = os.path.join(shared, of)
        if at in looked or "/node_modules/" in f"/{place}" or not fixture:
            continue
        look = waysback._WaysBack(fixture, at, True, lambda folder, names: (), "")
        look.its_own = lambda real: any(_inside(real, folder) for folder in own)
        if not os.path.isdir(at):   # a file: alone, by the name that it has in the workspace
            look.names(at, place)
            behind = ""
        else:
            looked.add(at)
            look.walk()
            behind = f"behind the link {place}: "
        why = [f.text for f in look.found if f.early or f.stops and next != "setup" and (next != "teardown" or not waysback.SOURCE_FILES.search(f.file))]
        if why:
            out.append(behind + "; ".join(why))
    return "; ".join(dict.fromkeys(filter(None, out)))


def lead_back(workspace, moved, places):
    """Puts links in the shared folder's old place, to the copies in moved, the saved workspace: a program can hold the path
    that it had while the attempt ran."""
    for place, of in sorted(places, key=lambda p: os.fsencode(p[1])):   # an outer folder first
        source, to = os.path.join(shared_folder(workspace), of), os.path.join(moved, place)
        # Never into the saved workspace, by way of an outer one.
        if os.path.exists(to) and not os.path.lexists(source) \
                and _inside(os.path.realpath(os.path.dirname(source)), os.path.realpath(shared_folder(workspace))):
            os.makedirs(os.path.dirname(source), exist_ok=True)
            os.symlink(to, source)


def drop_back(workspace, moved):
    """Takes these links away."""
    for folder, folders, files in os.walk(shared_folder(workspace), topdown=False):
        for path in (os.path.join(folder, name) for name in folders + files):
            if os.path.islink(path) and _inside(os.readlink(path), moved):
                os.remove(path)
        try:
            os.rmdir(folder)   # only one that is empty
        except OSError:
            pass


def own_places(workspace, known):
    """Makes each of them a copy, and removes the shared folder. When it was cut, the next call goes on. Gives (left, beside):
    why that folder could not be removed, as when a container's root owns a part (then all have their copies), and a file that
    was made beside what the links lead to; it stays there."""
    giver = _Giver(workspace)
    if not os.path.isdir(giver.shared):
        return None, ""
    giver.all()
    whole, kept, beside = {of for _, of in [*known, *giver.places]}, [], ""
    for folder, folders, files in os.walk(giver.shared):
        for name in sorted(folders + files):
            path = os.path.join(folder, name)
            if os.path.relpath(path, giver.shared) in whole:
                kept.append(path)
                if name in folders:
                    folders.remove(name)
            elif name in files and not os.path.islink(path):
                beside = beside or path
    left = None
    for path in kept if beside else (giver.shared,):
        try:
            remove_copy(path)
        except OSError as exc:
            left = exc
    return left, beside


def same_places(places, name, file):
    """The other places that name, a path in the workspace, had while the attempt ran. file: it is no folder. What is in a
    folder that is itself a link's place can have been made through any link: see shared_with."""
    out = []
    for place, of in places:
        if name.startswith(place + "/") or file and name == place:
            whole = of + name[len(place):]
            out += [other + whole[len(its):] for other, its in places if (whole + "/").startswith(its + "/")]
            out += [other for other, its in places if its.startswith(whole + "/")]
    return [other for other in dict.fromkeys(out) if other != name]


def shared_with(places, name):
    """The places that showed what a link's place showed, where name is that place or a folder around it."""
    out = []
    for place, of in places:
        if (place + "/").startswith(name + "/"):
            out += [other + of[len(its):] for other, its in places if (of + "/").startswith(its + "/")]
            out += [other for other, its in places if its.startswith(of + "/")]
    return list(dict.fromkeys(out))


def _raise(problem):
    raise problem


class _Giver:
    def __init__(self, workspace, dry=False):
        self.workspace, self.dry, self.places = os.path.realpath(workspace), dry, []
        self.shared = shared_folder(self.workspace)

    def all(self):
        links = []
        for folder, folders, files in os.walk(self.workspace, onerror=_raise):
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
                try:
                    self.give(real, real, path, part, (real,))
                except OSError:
                    if os.path.lexists(part):
                        remove_copy(part)
                    raise
                if os.path.lexists(part):   # not a pipe, a socket: that link stays
                    os.remove(path)
                    _rename_closed(part, path)

    def note(self, place, real):
        self.places.append([os.path.relpath(place, self.workspace), os.path.relpath(real, self.shared)])

    def held(self, link, around):
        """What the link leads to in the shared folder, unless that is around it: the worker can have made a circle."""
        real = os.path.realpath(link)
        return real if os.path.exists(real) and _inside(real, self.shared) and not any(_inside(outer, real) for outer in around) else ""

    def give(self, src, top, place, dst, around):
        """Copies src, a part of top, to dst, which will be at place."""
        info = os.lstat(src)
        mode = stat.S_IMODE(info.st_mode)
        need = 0o500 if stat.S_ISDIR(info.st_mode) else 0o400
        if self.dry or stat.S_ISLNK(info.st_mode) or mode & need == need:
            self._give(info, mode, src, top, place, dst, around)
            return
        os.chmod(src, mode | need)   # the worker closed it to everybody
        try:
            self._give(info, mode, src, top, place, dst, around)
        finally:
            os.chmod(src, mode)

    def _give(self, info, mode, src, top, place, dst, around):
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
                shutil.copy2(src, dst)
                os.chmod(dst, mode)
        elif stat.S_ISDIR(info.st_mode):   # not a socket, a pipe
            if not self.dry:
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
