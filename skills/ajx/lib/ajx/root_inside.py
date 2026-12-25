"""trial.workspace_root in the person's project.

The worker, the checks and the cleanup start in a folder below it, and many tools look for their project in the
folders above the one they start in. With a root inside the person's project they find that one: a cleanup
`docker compose down -v` takes the person's own containers and volumes. So no new attempt starts there. The rule asks
for no tool by name: the root lies in the starting files, in a git repository, or in a folder that holds the trial or
the starting files beside files of the person. Loose files are ordinary in a home folder, in a shared one and in the
trial's own folder: there they get a warning that names them, and a home folder may be a repository. The Go CLI does
the same (internal/spec/root_inside.go)."""
import os
import pwd
import re
import stat
import sys

_MAC_TEMP = re.compile(r"(?:/private)?/var/folders/[^/]+/[^/]+/T")   # the temporary folder that a Mac gives each person
_OWN_REPORT = re.compile(r"index\.html|matrix(?:-plan)?\.json|ci-[\w-]+\.json|junit\.xml|input-files\.json", re.A)   # what ajx writes there
FINDS = ": a tool that the worker, a check or the cleanup starts there (docker compose, npm, cargo) would find "


def starts_here(spec, profile):
    """Whether a command of the cell starts in the workspace on this machine. In a container nothing of the person's is
    above the workspace."""
    if not profile or profile.get("backend") != "container":
        return True
    return any(cmd.get("location") == "host" and not (key == "verify" and cmd.get("type") in ("http", "file_exists"))
               for key in ("setup", "preflight", "verify", "teardown") for cmd in spec.get(key) or [])


def problem(spec):
    """Why no new attempt may start; "" when the root does not lie in the person's project."""
    root = os.path.realpath(spec["trial"]["workspace_root"])
    project, outside, _ = _around(spec, root)
    return _refusal(root, project, outside) if project else ""


def _refusal(root, project, outside):
    return (f'trial.workspace_root ({root}) is inside {project}{FINDS}your own project and change it. Set workspace_root = "/tmp", '
            f"or a folder outside {outside}. Attempts made before keep their folder")


def beside_files(spec):
    """A root below folders with files that are no project by the rule above. The refusal itself is for attempts that
    were made before, and for doctor."""
    root = os.path.realpath(spec["trial"]["workspace_root"])
    project, outside, files = _around(spec, root)
    if project:
        return _refusal(root, project, outside)
    return (f"trial.workspace_root ({root}) is inside {files}{FINDS}a project of yours among them and change it. Is there one? "
            "Then set workspace_root to a folder outside") if files else ""


def place_inside(spec, profile, workspace):
    """What of the person's is around the workspace of an attempt that was made before: (a project, folders with files);
    nothing when no command of the cell starts on this machine."""
    if not starts_here(spec, profile):
        return "", ""
    project, _, files = _around(spec, os.path.realpath(os.path.dirname(workspace)))
    return project, files


def prepared_inside(spec, profile, run_id, workspace):
    """An attempt that was prepared before in a folder inside the person's project, where its worker does not start (stops),
    or below folders with files. Returns (text, stops); "" for neither, and when the warning about trial.workspace_root
    says it."""
    if not workspace:
        return "", False
    project, files = place_inside(spec, profile, workspace)
    if project:
        return (f"{run_id} was prepared in {workspace}, inside {project}{FINDS}your own project and change it. So its worker does not "
                "start there. For another attempt set a new trial.output_dir"), True
    if not files or files == _around(spec, os.path.realpath(spec["trial"]["workspace_root"]))[2]:
        return "", False
    return (f"{run_id} was prepared in {workspace}, and its worker starts there. That is inside {files}{FINDS}a project of yours "
            "among them and change it. Is there one? Then set a new trial.output_dir"), False


def _around(spec, root):
    """Looks at root and every folder above it. Returns the one furthest out that is the person's project, its path (a
    folder outside it is outside all), and the folders that only hold files."""
    trial, fixture = os.path.realpath(os.path.dirname(spec.get("path") or ".")), spec["task"].get("fixture_dir")
    fixture, output = os.path.realpath(fixture) if fixture else "", os.path.realpath(spec["trial"]["output_dir"])
    project, outside, beside, folder = "", "", [], root
    while folder != os.path.dirname(folder):
        here, folder = folder, os.path.dirname(folder)
        if any(_same(here, os.path.realpath(place)) for place in ("/tmp", "/var/tmp", "/home", "/Users")) or _MAC_TEMP.fullmatch(here):
            continue
        home, about = _home(here), _holds(here, trial) or bool(fixture) and _holds(here, fixture)
        names = [] if _above_temp(here, root, trial, fixture) else _your_files(spec, here, trial, output, root)
        if fixture and _same(here, fixture):
            project, outside = f"the folder of the starting files, {here}", here
        elif os.path.lexists(os.path.join(here, ".git")) and not home:
            project, outside = f"the git repository {here}", here
        elif names and about and not (home or _loose(here) or _around_home(here, root, trial, fixture) or _same(here, trial) or _same(here, output)):
            project, outside = f"{here}, which holds this trial or its starting files beside other files ({', '.join(names)})", here
        elif names:
            beside.append(f"{here}, which holds files ({', '.join(names)})")
    return project, outside, ", and ".join(beside)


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


def _loose(folder):
    """A folder that many programs or people put files in."""
    try:
        if os.stat(folder).st_mode & stat.S_ISVTX:
            return True
    except OSError:
        pass
    return _same(folder, os.path.realpath(os.environ.get("TMPDIR") or "/tmp"))


def _above_temp(folder, root, trial, fixture):
    """folder is above the temporary folder, and the root and all of the trial are in that: files there are no reason (a CI
    machine keeps its scripts there)."""
    temp = os.path.realpath(os.environ.get("TMPDIR") or "/tmp")
    return not _same(folder, temp) and _holds(folder, temp) and _holds(temp, root) and _holds(temp, trial) and (
        not fixture or _holds(temp, fixture))


def _around_home(folder, root, trial, fixture):
    """folder is above the home folder, and the root or all of the trial is in there: what lies loose beside home folders
    is not the person's."""
    if not os.environ.get("HOME"):
        return False
    home = os.path.realpath(os.environ["HOME"])
    return not _same(folder, home) and _holds(folder, home) and (
        _holds(home, root) or _holds(home, trial) and (not fixture or _holds(home, fixture)))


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


def _your_files(spec, folder, trial, output, root):
    """Up to three files in folder that can be a tool's project file: not hidden, not empty, not text for people (.md,
    .txt, .log, .out), not a trial file, and not this trial's prompt."""
    try:
        names = sorted(os.listdir(folder), key=os.fsencode)
    except OSError:
        return []
    found, reports = [], _same(folder, output) or os.path.exists(os.path.join(folder, "matrix-plan.json"))   # also an earlier output folder
    demo = _same(folder, trial) and root == os.path.join(folder, ".ajx-workspaces")   # the console demo's own folder
    for name in names:
        path = os.path.join(folder, name)
        if name.startswith(".") or os.path.splitext(name)[1].lower() in (".md", ".txt", ".log", ".out") or not _filled(path):
            continue
        if reports and _OWN_REPORT.fullmatch(name) or demo and name == "expected.csv":
            continue
        if _same(folder, trial) and any(p and _same(path, str(p)) for p in (spec.get("path"), spec["task"].get("prompt_path"))):
            continue
        if name.endswith(".toml") and _trial_file(path):
            continue
        if len(found) == 3:
            return [*found, "..."]
        found.append(name.replace("\n", " "))
    return found


def _trial_file(path):
    try:
        with open(path, encoding="utf-8", errors="replace") as handle:
            return bool(re.search(r"^[ \t]*\[trial\]", handle.read(8 << 20), re.M))
    except OSError:
        return False


def _filled(path):
    try:
        info = os.stat(path)
    except OSError:
        return False
    return stat.S_ISREG(info.st_mode) and info.st_size > 4   # Python tries a temp folder with a file of 4 bytes
