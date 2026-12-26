"""What of the person's lies above trial.workspace_root.

The worker, the checks and the cleanup start in a folder below it, and many tools look for their project in the
folders above the one they start in. A cleanup `docker compose down -v` below the person's compose.yml takes the
person's own containers and volumes. So each folder from the root up to / is asked, /tmp too. No new attempt starts in
the starting files, in a git repository (a home folder, a temporary one and / may be one: git itself looks no higher than
the workspace), below a compose file, or below a project file in a folder that holds the trial, unless the starting files
have their own (or, for a compose file, any). Any other project file gets a warning, and any other file means nothing. The Go CLI does the same
(internal/spec/root_inside.go)."""
import contextlib
import json
import os
import pwd
import stat
import sys
from collections import namedtuple

from . import asks

# The names that docker compose looks for by itself.
COMPOSE_FILES = ("compose.yaml", "compose.yml", "docker-compose.yml", "docker-compose.yaml")
# Names by which an everyday tool finds its project from a folder below.
PROJECT_FILES = ("package.json", "node_modules", "pnpm-workspace.yaml", "Cargo.toml", "go.work", "go.mod", "pyproject.toml", "pytest.ini",
                 "justfile", "Taskfile.yml", "Rakefile", "Vagrantfile", "Pulumi.yaml")

# A reason that lies in one folder above a workspace: files are the ones that make it, none for a repository and for the
# starting files.
_Above = namedtuple("_Above", "folder text files compose")


class Place(namedtuple("Place", "stops warns", defaults=((), ()))):
    """What of the person's is around a folder where commands of a trial start."""

    @property
    def project(self):
        """What stops a command there, "" for nothing."""
        return _named(self.stops)

    @property
    def files(self):
        """The project files that only warn."""
        return _named(self.warns)

    @property
    def movable(self):
        """The files without which nothing stops there; "" when they are not all."""
        return _movable(self.stops)


def _named(reasons):
    return " and inside ".join(a.text for a in reasons)


def _movable(reasons):
    return " and ".join(file for a in reasons for file in a.files) if all(a.files for a in reasons) else ""


def _harm(reasons):
    if any(a.compose for a in reasons):
        return (": in a workspace without a compose file docker compose takes the one above, and a cleanup `docker compose down -v` "
                "removes its containers and volumes")
    if any(a.files for a in reasons):
        return (": in a workspace without such a file a tool (npm, cargo, vagrant) takes the one above. It can change that, and right "
                "work can then read failed")
    return ": a tool that looks for its project in the folders above finds yours there, and can change it"


def starts_here(spec, profile):
    """Whether a command of the cell starts in the workspace on this machine. In a container nothing of the person's is
    above the workspace."""
    if not profile or profile.get("backend") != "container":
        return True
    return any(cmd.get("location") == "host" and not (key == "verify" and cmd.get("type") in ("http", "file_exists"))
               for key in ("setup", "preflight", "verify", "teardown") for cmd in spec.get(key) or [])


def root_says(spec, stops_only=False):
    """Why no new attempt may start in trial.workspace_root, or else, without stops_only, the warning about it; ""."""
    root = os.path.realpath(spec["trial"]["workspace_root"])
    place = for_new(spec, root)
    reasons = place.stops or (() if stops_only else place.warns)
    if not reasons:
        return ""
    ways = [f"set workspace_root = {json.dumps(free, ensure_ascii=False)}"] if (free := free_root(spec)) else []
    last = reasons[-1].folder
    if last != "/":
        ways.append(f"set it to a folder outside {last}")
    if files := _movable(reasons):
        ways.append(f"move {files} away")
    elif not ways:   # a file in / and more below it
        ways.append(f"first move {_movable(reasons[-1:])} away")
    return asks.first(f"trial.workspace_root ({root}) is inside {_named(reasons)}{_harm(reasons)}. To go on, {', or '.join(ways)}. "
            "Attempts made before keep their folder")


def free_root(spec):
    """A workspace root that a run can use, about which there is nothing to say; "" when none of the usual ones is."""
    for root in ("/tmp", "/var/tmp", os.path.join(os.environ.get("HOME") or "", "ajx-workspaces")):
        if not any(for_new(spec, os.path.realpath(root))) and _writable(root):
            return root
    return ""


def for_new(spec, root):
    """What a new attempt finds: with a compose file in the starting files docker compose looks no higher. Should the worker
    remove it, no check and no cleanup starts (place_inside)."""
    place, fixture = around(spec, root), spec["task"].get("fixture_dir")
    return place._replace(stops=[a for a in place.stops if not a.compose]) if fixture and compose_in(fixture) else place


def place_inside(spec, profile, workspace, saved, asked):
    """What of the person's is around the workspace of an attempt that was made before; nothing when no command of the cell
    starts on this machine. asked: this ajx asked for its place before it began. Of what came later only a compose file
    counts: a stack can be lost. None does when the workspace, or when that is gone what was saved of it,
    has its own at the top."""
    if not starts_here(spec, profile):
        return Place()
    place = around(spec, os.path.realpath(os.path.dirname(workspace)))
    own = compose_in(workspace if os.path.exists(workspace) else saved or workspace)
    return Place([a for a in place.stops if not (asked and not a.compose or own and a.compose)], () if asked else place.warns)


def prepared_inside(spec, profile, run_id, workspace, asked):
    """An attempt that was prepared before in a folder where its worker does not start (stops), or below a project file.
    Returns (text, stops); "" for neither, and when the warning about trial.workspace_root says it."""
    if not workspace:
        return "", False
    place = place_inside(spec, profile, workspace, "", asked)
    if place.stops:
        return (f"{run_id} was prepared in {workspace}, inside {place.project}{_harm(place.stops)}. So its worker does not start there. "
                "For another attempt set a new trial.output_dir" + (f", or move {place.movable} away" if place.movable else "")), True
    if not place.files or place.files == around(spec, os.path.realpath(spec["trial"]["workspace_root"])).files:
        return "", False
    return asks.first(f"{run_id} was prepared in {workspace}, and its worker starts there. That is inside {place.files}{_harm(place.warns)}. "
            "To go on without that, set a new trial.output_dir"), False


def around(spec, root):
    """Looks at root and every folder above it, the innermost first."""
    trial, fixture = os.path.realpath(os.path.dirname(spec.get("path") or ".")), spec["task"].get("fixture_dir")
    fixture = os.path.realpath(fixture) if fixture else ""
    stops, warns, folder, below = [], [], root, ""
    while folder != below:
        own = True
        if fixture and _same(folder, fixture):
            stops.append(_Above(folder, f"the folder of the starting files, {folder}", (), False))
        elif os.path.lexists(os.path.join(folder, ".git")) and not (_home(folder) or _temporary(folder) or folder == "/"):
            stops.append(_Above(folder, f"the git repository {folder}", (), False))
        else:
            own = False
        if files := compose_in(folder):
            stops.append(_Above(folder, f"the folder of {' and '.join(files)}", files, True))
        if not own and (files := _there(folder, PROJECT_FILES)):
            about = _holds(folder, trial) or bool(fixture) and _holds(folder, fixture)
            theirs = bool(fixture) and len(_there(fixture, [os.path.basename(file) for file in files])) == len(files)
            (stops if about and not theirs and not _shared(folder) else warns).append(_Above(folder, f"the folder of {' and '.join(files)}", files, False))
        folder, below = os.path.dirname(folder), folder
    return Place(stops, warns)


def compose_in(folder):
    """The compose files in folder that hold something."""
    found = []
    for path in _there(folder, COMPOSE_FILES):
        with contextlib.suppress(OSError):   # it can go meanwhile
            if os.path.getsize(path):
                found.append(path)
    return found


def _writable(path):
    """A run can make its folders in path, or can make path."""
    path = path if os.path.exists(path) else os.path.dirname(path)
    return os.path.isabs(path) and os.access(path, os.W_OK)


def _there(folder, names):
    paths = [os.path.join(folder, name) for name in names]
    return [path for path in paths if os.path.exists(path) and os.path.isdir(path) == path.endswith("/node_modules")]


def _same(a, b):
    """One folder or file, also in another spelling (a disk that ignores case)."""
    if a == b:
        return True
    try:
        return os.path.samefile(a, b)
    except (OSError, ValueError):
        return False


def _holds(folder, path):
    while not _same(folder, path):
        if path == os.path.dirname(path):
            return False
        path = os.path.dirname(path)
    return True


def _shared(folder):
    """Many programs or people put files there, so a project file in it says nothing about the trials below."""
    try:
        if os.stat(folder).st_mode & stat.S_ISVTX:
            return True
    except OSError:
        pass
    return folder == "/" or _temporary(folder) or _home(folder)


def _temporary(folder):
    return any(_same(folder, os.path.realpath(place)) for place in ("/tmp", "/var/tmp", os.environ.get("TMPDIR") or "/tmp"))


def _home(folder):
    """The person's home folder, or the one of another person. A folder below /home that is nobody's home (a container's
    /home/app) is none."""
    homes, above = [os.environ.get("HOME") or ""], os.path.dirname(folder)
    try:   # sudo and a test change HOME
        homes.append(pwd.getpwuid(os.getuid()).pw_dir)
    except KeyError:
        pass
    if _same(above, os.path.realpath("/home")):
        try:
            with open("/etc/passwd", encoding="utf-8", errors="replace") as handle:
                homes += [fields[5] for fields in (line.split(":") for line in handle) if len(fields) == 7]
        except OSError:
            pass
    return sys.platform == "darwin" and _same(above, "/Users") or any(home and _same(folder, os.path.realpath(home)) for home in homes)
