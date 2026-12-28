"""Links of the starting files that lead out of the project (Go: internal/spec/outsidelinks.go).

The workspace has a copy at the place of each such link. Two links to one place are two copies there: what is changed
through one is not seen through the other. ajx says so before a worker starts, and at the checks when the copies differ.
"""
import os
import re
import shlex
import stat
import time

from . import asks, spec as specmod
from .owncopy import IN_SHELL, _git_common, ask_git, git_dir_of, hooks_in, hooks_path, is_venv, small_text
from .spec import _inside
from .waysback import PAST_FILES

_PROGRAMS = ("bin", "Scripts", "include")   # of a Python environment: links to its Python
_CACHES = re.compile(r"(?:^|/)(?:\.vite|\.parcel-cache|\.coverage)\Z")   # more than PAST_FILES
_PYTHON = re.compile(r"(?:^|/)(?:bin|Scripts)/python[0-9.]*\Z")
_IN_GIT = re.compile(r"120000 (?:blob )?([0-9a-f]+)[^\t]*\t(.+)\Z", re.S)   # of ls-files and ls-tree
_NAMED = 3   # so many are named, the rest is counted


class _LinksOut:
    """found: (name, path, real), each has a copy of a place outside. repos: (name, path) of the folders
    with a repository that the workspace has a copy of. others: (name, path, ".jj" or ".hg"), those with one of jj or Mercurial."""
    def __init__(self, spec):
        self.found, self.repos, self.others, self.open = [], [], [], set()
        if fixture := spec["task"].get("fixture_dir"):
            self.fixture, self.leave_out = os.path.realpath(fixture), specmod.fixture_leaves_out(spec)
            self.look(self.fixture, "", "")

    def look(self, folder, rel, linked):
        """Walks folder as the copy does. linked: the folder outside that a link on the way here leads to."""
        real = os.path.realpath(folder)
        if real in self.open:
            return
        self.open.add(real)
        env = is_venv(folder)
        for entry in _entries(folder):   # the copy reports what it cannot read
            name = os.path.join(rel, entry)
            path = os.path.join(folder, entry)
            if entry == ".git" and not self.leave_out(folder, [entry]):
                self.repos.append((rel, folder))
            if entry in (".jj", ".hg") and os.path.isdir(path):
                self.others.append((rel, folder, entry))
            if entry == ".git" or env and entry in _PROGRAMS or self.leave_out(folder, [entry]):
                continue
            if not os.path.islink(path):
                if os.path.isdir(path):
                    self.look(path, name, linked)
                continue
            if not os.path.isdir(path) and not os.path.isfile(path):
                continue
            to, step = os.path.realpath(path), os.readlink(path)
            if self.stays(path, to, os.path.normpath(os.path.join(real, step)), linked):
                continue
            self.found.append((name, path, to))
            if os.path.isdir(path):
                self.look(path, name, to)
        self.open.discard(real)

    def stays(self, path, to, step, linked):
        """The workspace has a link there too (owncopy), by which it reaches a copy that has another place."""
        within = lambda place: _inside(place, self.fixture) or bool(linked) and _inside(place, linked)  # noqa: E731
        near = os.path.join(os.path.realpath(os.path.dirname(step)), os.path.basename(step))
        return within(to) or not is_venv(path) and any(within(p) and os.path.exists(p) and os.path.samefile(p, path) for p in (near, step))

    def together(self):
        """The links that lead to one place, or into it, the outermost first."""
        groups = {}
        for link in sorted(self.found, key=lambda link: (len(os.fsencode(link[2])), os.fsencode(link[0]))):
            at = link[2]
            while at not in groups and at != os.path.dirname(at):
                at = os.path.dirname(at)
            groups.setdefault(at if at in groups else link[2], []).append(link)
        return sorted((g for g in groups.values() if len(g) > 1), key=lambda g: os.fsencode(g[0][0]))


def _entries(folder):
    try:
        return sorted(os.listdir(folder), key=os.fsencode)
    except OSError:
        return []


def _same_as(first, link):
    """Where the first link of a group has what link leads to."""
    return os.path.normpath(os.path.join(first[0], os.path.relpath(link[2], first[2])))


def _first_of(items):
    return items[:_NAMED] + ([f"{len(items) - _NAMED} more"] if len(items) > _NAMED else [])


def warnings(spec):
    """For validate, doctor and a run before its worker starts."""
    links, shared, tracked = _LinksOut(spec), [], []
    for first, *others in links.together():
        group = [first, *others]
        # A link to a Python environment is a copy in any case, and a program can need what lies beside it.
        cure = "" if any(is_venv(path) or os.path.isfile(path) and os.stat(path).st_mode & 0o111 for _, path, _ in group) else " To have one, put that place in the project and let the links lead to it there."
        shared.append(f"starting files: links lead to one place outside your project ({first[2]}): {', '.join(_first_of([link[0] for link in group]))}. "
                      f"Each gets its own copy in the workspace: what is changed through one is not seen through the other.{cure}")
    way = "With `git config core.hooksPath .githooks` your project has a hooks folder of its own, and these hooks no longer run in it."
    hooks, unseen = [], {}   # unseen: why, and the repositories
    for rel, top in links.repos:
        told, (in_git, why), gitdir = set(), _full_links_in_git(top), git_dir_of(top)
        if why:
            unseen.setdefault(why, []).append(top)
        place, origin = hooks_path(gitdir)
        if (place and os.path.isdir(place) and place not in hooks and (origin == IN_SHELL or not hooks_in(place, gitdir, links.fixture)[0])
                and any(_changeable(os.path.join(place, name)) for name in ["", *_entries(place)])):
            hooks.append(place)
            if origin == IN_SHELL:
                way = "GIT_CONFIG_COUNT or GIT_CONFIG_PARAMETERS in your shell says so: without it the workspace has hooks of its own."
        for name, text, branch in in_git:
            if name in told or not _changeable(text):
                continue
            path = os.path.join(top, name)
            env, programs = os.path.split(os.path.dirname(path))
            if programs in _PROGRAMS and is_venv(env) or branch and _PYTHON.search(name):
                continue
            told.add(name)
            when = "In the workspace it leads to a copy, but after `git reset --hard` or `git checkout .` in it"
            cure = "Make it a relative link and commit that, or take it out of git."
            if branch.startswith("refs/tags/"):
                when = f"It is in the tag {branch.removeprefix('refs/tags/')}: after `git checkout` of that tag in the workspace"
                cure = "`git tag -d` takes the tag away."
            elif branch.startswith("refs/stash@"):
                stash = branch.removeprefix("refs/")
                when = f"It is in {stash}: after `git stash pop {stash}` in the workspace"
                cure = f"`git stash drop {stash}` takes that stash away; begin with the highest number, as the others move up."
            elif branch:
                when = f"It is on the branch {branch}: after `git checkout` or `git merge` of that branch in the workspace"
            elif not os.path.islink(path) or os.readlink(path) != text:
                when = "Your folder does not have it now, but after `git reset --hard` or `git checkout .` in the workspace"
            tracked.append(asks.first(f"starting files: git tracks the link {os.path.join(rel, name)} with a full path ({text}). {when} the link leads to your own files, "
                           f"and the worker can change them. {cure}"))
    out = [text if i < _NAMED else f"starting files: {text} of these links" for kind in (shared, tracked) for i, text in enumerate(_first_of(kind))]
    for why, (words, way_out) in _UNSEEN.items():
        if why in unseen:
            out.append(asks.first(f"starting files: ajx could not look for all links with a full path in the git repository {', '.join(_first_of(unseen[why]))}: {words}. "
                       f"When the worker checks such a link out, it leads to your own files, and the worker can change them. {way_out}"))
    if hooks:
        out.append(asks.first(f"starting files: git takes its hooks from {', '.join(_first_of(hooks))} (core.hooksPath), outside the workspace. A worker that installs or changes a hook writes there, "
                   f"and it then runs for you too. {way}"))
    return out + _shared_repositories(spec, links)


# The hooks that can refuse a commit, and how a script or a Python program asks for its real place.
# shortcut: a hook that asks in another way, or that starts a program which asks, is not seen; so is a single hook that is a link.
_COMMIT_HOOK = re.compile("pre-commit|pre-merge-commit|prepare-commit-msg|commit-msg")
_REAL_PLACE = re.compile(r"\b(?:readlink|realpath)\b|\b(?:pwd|cd) -P\b|\.resolve\(", re.A)


def hook_notes(spec):
    """Tell of a worktree whose main clone has its hooks folder as a link into the project's own files (.git/hooks -> ../.githooks).
    The workspace has a copy of that folder in .git/hooks. A link to its own .githooks would be no cure: the hooks would come and
    go with the branch, and what a tool installs would land among the tracked files."""
    links, out = _LinksOut(spec), []
    for name, top in links.repos:
        gitdir, real = git_dir_of(top), os.path.realpath(top)
        common = _git_common(gitdir) if gitdir else ""
        link = f"{common}/hooks"
        if not os.path.isfile(f"{top}/.git") or not gitdir or common == gitdir or _inside(common, links.fixture) or not os.path.islink(link):
            continue
        place = os.path.realpath(link)
        what, rel = hooks_in(place, gitdir, links.fixture)
        rel = (rel if what == "checkout" else place[len(real):] if _inside(place, real) else "").lstrip("/")
        asks_place = [hook for hook in _entries(place) if _COMMIT_HOOK.fullmatch(hook) and os.access(f"{place}/{hook}", os.X_OK) and _REAL_PLACE.search(small_text(f"{place}/{hook}"))]
        # The second: a shell takes the hook that git then starts for an option, so there is no way out to name.
        if not rel or rel[0] == "-" or not asks_place or ask_git(top, None, "", "config", "-z", "--get", "core.hooksPath")[0]:
            continue
        git = f"git -C {shlex.quote(name)}" if name else "git"
        way = f"./{rel}" if rel[0] == "~" else rel   # else git takes it for a home folder
        now = "" if os.path.isdir(f"{top}/{rel}") else ", as in your project now"
        out.append(f"this git worktree shares the hooks of its main repository, and {link} is a link to {os.readlink(link)}. The workspace has a copy of that folder "
                   f"in .git/hooks. A hook that looks for its real place ({', '.join(asks_place)}) can miss its files there and refuse commits, so right work can read failed. To avoid that, type "
                   f"`{git} config core.hooksPath {shlex.quote(way)}` in your project. That setting counts for the main repository and all its worktrees, for they share one git config: "
                   f"each then runs the hooks of its own {rel} with its own files, and none where it has no such folder{now}. Try a commit after it; `{git} config --unset core.hooksPath` takes it back")
    return out


# A [[setup]] that gives the workspace its own repository, or takes the copied way to the person's away.
_MADE_OWN = {".jj": re.compile(r"""\brm\s[^;&|\n]*\.jj(?:/repo)?/?(?:["'\s;&|]|\Z)""", re.A),
             ".hg": re.compile(r"""\bhg\s[^;&|\n]*\bunshare\b|\brm\s[^;&|\n]*\.hg/?(?:["'\s;&|]|\Z)""", re.A)}


def _shared_repositories(spec, links):
    """Lines for a second jj workspace, a jj repository with its commits in a git repository elsewhere, and `hg share`: only
    the way to the person's repository is copied. ajx makes no copy of these itself."""
    def leads(start, file, own):
        """Where the text of file, seen from its folder, leads to; "" when a copy has that too, for it is in one of own. And
        whether the worker gets there."""
        start = os.path.realpath(start)
        text = small_text(f"{start}/{file}").strip()
        place = os.path.realpath(os.path.join(start, text)) if text and "\0" not in text else ""
        in_own = not os.path.isabs(text) and any(_inside(place, folder) for folder in own)
        if os.path.isfile(place):   # the .git file of a worktree or submodule
            place = git_dir_of(os.path.dirname(place))
        if in_own or not place or not os.path.isdir(place):
            return "", False
        return _git_common(place), os.path.isabs(text)
    out, quote = [], shlex.quote
    for rel, folder, name in links.others:
        at, own, steps, into = f"{folder}/{name}", (links.fixture, os.path.realpath(folder)), [], f"cd {quote(rel)} && " if rel else ""
        kind, program = ("Mercurial", "hg") if name == ".hg" else ("jj", "jj")
        place, full = leads(at, "sharedpath" if name == ".hg" else "repo", own)
        if name == ".hg":
            unshare = f"printf %s {quote(place)} > .hg/sharedpath && " * (not full) + "hg --config extensions.share= unshare"
            if into:   # a subrepository goes with the one around it
                unshare = f"if [ -e .hg/sharedpath ]; then {unshare}; fi"
            steps += [unshare, "rm -rf .hg/store", f"cp -a {quote(place + '/store')} .hg/store"]   # unshare makes hard links, and forgets which commits are drafts
        else:
            if place:
                steps += ["rm .jj/repo", f"cp -a {quote(place)} .jj/repo"]
            git, full_git = leads(f"{place or at + '/repo'}/store", "git_target", (place,) if place else own)
            if git:
                steps += [f"cp -a {quote(git)} .jj/repo/store/git", "printf git > .jj/repo/store/git_target"]
                place, full = (place, full) if place else (git, full_git)
        cure = " && ".join(steps)
        settled = False
        for c in spec["setup"]:
            run = (c.get("run") or "").strip()
            made, here = _MADE_OWN[name].search(run), run.removeprefix(into)
            settled = run.startswith(into) and (here == cure or bool(made) and not here.startswith("cd "))
            if settled or not made and re.search(rf"\b{program}\s", run, re.A):
                break   # a cure after a command that uses the person's comes too late
        if place and not settled:
            what = asks.first(f"What the worker commits with {program} lands in it, so in your own, and other attempts can meet it there.") if full else f"In the workspace {program} does not find it."
            run = (into + cure).replace("\\", "\\\\").replace('"', '\\"')
            out.append(f'starting files: the {kind} repository of {folder} lies elsewhere ({place}). {what} To give each workspace its own, add before any other [[setup]]: run = "{run}"')
    return out


_UNSEEN = {   # and the way out
    "owner": ("it belongs to another user, and git does not read it for you", "If you trust it, add it to safe.directory in your git settings."),
    "time": ("20 seconds were not enough", "A clone made with `git clone --single-branch --no-tags` has less."),
    "unread": ("some of its branches, tags or stashes are not here in full, as in a partial clone", "Take a full clone as the starting files."),
}


def _changeable(path):
    """It is there, and the person, so the worker too, can change it."""
    return (os.path.isdir(path) or os.path.isfile(path)) and os.access(path, os.W_OK)


def _full_links_in_git(top):
    """The links with a full path that the index of the repository at top or its HEAD holds, then those of its branches, tags
    and stashes: (name, text, the branch, refs/tags/... or refs/stash@{...}). Older commits are not looked at. And what kept ajx
    from seeing them all: "" or a key of _UNSEEN."""
    found, branches, pairs, last = [], {}, [], ""   # found: with the object that holds the text
    until, problems = time.monotonic() + 20, []

    def ask(given, *args, optional=False):
        said, problem = ask_git(top, until, given, *args)
        if problem and not (optional and problem == "unread"):
            problems.append(problem)
        return said

    def add(listed, branch):
        found.extend((m[2], m[1], branch) for m in map(_IN_GIT.match, listed.split("\0")) if m)
    add(ask("", "ls-files", "-s", "-z"), "")
    if problems and problems[0] in ("owner", "none"):   # none: in the workspace neither
        return [], problems[0].removesuffix("none")
    add(ask("", "ls-tree", "-r", "-z", "HEAD", optional=True), "")   # before the first commit there is none
    kinds = [("%T %S", "--no-walk", "--branches", "--exclude=*/HEAD", "--remotes"), ("%T refs/tags/%S", "--no-walk", "--tags"),
             ("%T refs/%gd %P", "-g", "refs/stash"), ("%T refs/stash@{0} %P", "--no-walk", "refs/stash")]
    for form, *kind in kinds:
        listed = ask("", "-c", "log.showSignature=false", "-c", "log.date=default", "-c", "i18n.logOutputEncoding=UTF-8", "log", "--ignore-missing",
                     f"--format={form}", *kind, "--", optional=form.endswith("%P"))   # there may be no stash
        for line in listed.split("\n"):
            words = line.split(" ")   # not at any other space: a name can hold one
            if len(words) < 2:
                continue
            if len(words) == 5 and form.endswith("%P"):   # `git stash -u` keeps the files that git did not track in a third parent
                kinds.append(("%T " + words[1], "--no-walk", words[4]))
            tree = words[0]
            if tree in branches:
                continue
            branches[tree] = words[1]
            if last:
                pairs.append(f"{last} {tree}\n")
            else:
                add(ask("", "ls-tree", "-r", "-z", tree), branches[tree])
            last = tree
    for at in range(0, len(pairs), 10):   # what each has that the one before it has not, ten at a time: it can be much
        parts, name = ask("".join(pairs[at:at + 10]), "diff-tree", "--stdin", "-r", "-z", "--no-renames").split("\0"), ""
        for start, path in zip(parts[::2], parts[1::2]):
            *begun, about = start.split("\n")   # the pairs that begin here, and what changed
            if begun:
                name = branches.get(begun[-1].partition(" ")[2], "")
            about = about.split()
            if len(about) == 5 and about[1] == "120000":
                add(f"120000 {about[3]}\t{path}", name)
    until, out, at = time.monotonic() + 20, [], 0
    texts = os.fsencode(ask("".join(f"{link[1]}\n" for link in found), "cat-file", "--batch")) if found else b""
    for name, object_id, branch in found:
        end, text = texts.find(b"\n", at) + 1 or len(texts), ""
        about, at = texts[at:end].split(), end
        if len(about) == 3 and about[0] == object_id.encode():
            if (stop := at + int(about[2])) < len(texts):
                text, at = os.fsdecode(texts[at:stop]), stop + 1
        elif not branch and os.path.islink(os.path.join(top, name)):   # git does not have it here, the folder has
            text = os.readlink(os.path.join(top, name))
        if os.path.isabs(text):
            out.append((name, text, branch))
        elif not text:
            problems.append("unread")
    return out, problems[0] if problems else ""


def link_copies(spec):
    """The pairs of places in a workspace that are copies of one place: each with its two names."""
    return [[_same_as(first, link), link[0]] for first, *others in _LinksOut(spec).together() for link in others]


def differ(workspace, pairs, since):
    """Where they differ, by the pair and the name below it: what both have there. The worker is no cause of what was so
    before it. since: a file changed before is the same as one of the same size and time; later, two can be written in one
    tick of the clock."""
    out = {}
    for one, other in pairs or ():
        _differ(os.path.join(workspace, one), os.path.join(workspace, other), "", f"{one} and {other}", since, out)
    return out


def _differ(a, b, rel, pair, since, out):
    if rel and (os.path.basename(rel) == ".git" or PAST_FILES.search(rel) or PAST_FILES.search(rel + "/") or _CACHES.search(rel)):
        return   # what git and tools keep for themselves
    sa, sb = _stat(a, rel), _stat(b, rel)
    if sa is None and sb is None or sa and sb and os.path.samestat(sa, sb):
        return
    if sa and sb and stat.S_ISDIR(sa.st_mode) and stat.S_ISDIR(sb.st_mode):
        for name in {*_entries(a), *_entries(b)}:
            _differ(os.path.join(a, name), os.path.join(b, name), os.path.join(rel, name), pair, since, out)
    elif not (sa and sb and _same_thing(a, b, sa, sb, since)):
        out[f"{pair} in {rel}" if rel else pair] = f"{_stamp(sa)} {_stamp(sb)}"


def _stat(path, rel):
    """The place itself can be a link by now."""
    try:
        return os.lstat(path) if rel else os.stat(path)
    except OSError:
        return None


def _stamp(st):
    if st and stat.S_ISDIR(st.st_mode):
        return "folder"   # a cache in it changes its time
    return f"{st.st_size}:{st.st_mtime_ns}" if st else "-"


def _same_thing(a, b, sa, sb, since):
    if (stat.S_IFMT(sa.st_mode), sa.st_mode & 0o111, sa.st_size) != (stat.S_IFMT(sb.st_mode), sb.st_mode & 0o111, sb.st_size):
        return False
    if stat.S_ISLNK(sa.st_mode):
        return os.readlink(a) == os.readlink(b)
    if not stat.S_ISREG(sa.st_mode) or sa.st_mtime_ns == sb.st_mtime_ns and max(sa.st_mtime, sa.st_ctime, sb.st_ctime) < since - 1:   # the disk's clock is a little behind
        return True
    try:
        with open(a, "rb") as x, open(b, "rb") as y:
            while (part := x.read(1 << 16)) == y.read(1 << 16):
                if not part:
                    return True
            return False
    except OSError:
        return True   # nothing is known


def note(before, after):
    """For each check, "" when the worker changed no such copy. before: `differ` as it began."""
    where = [name for name in sorted(after, key=os.fsencode) if after[name] != (before or {}).get(name)]
    if not where:
        return ""
    return (f"links to one place outside the project are copies in the workspace, and they differ after the worker ({'; '.join(_first_of(where))}): "
            "the check can have judged the copy that the worker did not change")
