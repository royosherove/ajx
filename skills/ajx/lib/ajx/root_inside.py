"""trial.workspace_root in the person's project.

The worker, the checks and the cleanup start in a folder below it, and many tools look for their project in the
folders above the one they start in. With a root inside the person's project they find that one: a cleanup
`docker compose down -v` takes the person's own containers and volumes. So no new attempt starts there. The rule asks
for no tool by name: the root lies in the starting files, in a git repository, or in a folder that holds the trial or
the starting files beside files of the person. A home folder and a shared temporary folder are no project, also when
they are a repository. The Go CLI does the same (internal/spec/root_inside.go)."""
import os
import pwd
import re
import stat

_TRIAL_TABLE = re.compile(r"^[ \t]*\[trial\]", re.M)


def starts_here(spec, profile):
    """Whether a command of the cell starts in the workspace on this machine. In a container nothing of the person's is
    above the workspace."""
    if not profile or profile.get("backend") != "container":
        return True
    return any(cmd.get("location") == "host" and not (key == "verify" and cmd.get("type") in ("http", "file_exists"))
               for key in ("setup", "preflight", "verify", "teardown") for cmd in spec.get(key) or [])


def problem(spec):
    """Why no new attempt may start; "" when the root does not lie in the person's project."""
    return _look(spec)[0]


def beside_files(spec, cell, profile):
    """A root below a folder with files that is no project by the rule above: a home folder, or one that has nothing of
    the trial. The refusal itself is for an attempt that was made before."""
    if not starts_here(spec, profile):
        return ""
    refusal, warning = _look(spec)
    return refusal or warning


def _look(spec):
    root, trial = os.path.realpath(spec["trial"]["workspace_root"]), os.path.realpath(os.path.dirname(spec.get("path") or "."))
    fixture = spec["task"].get("fixture_dir")
    fixture, output = os.path.realpath(fixture) if fixture else "", os.path.realpath(spec["trial"]["output_dir"])
    temp = os.path.realpath(os.environ.get("TMPDIR") or "/tmp")
    refusal, warning, folder = "", "", root
    while True:
        what, shared, home, above, files = "", _shared(folder), _home(folder), _above_home(folder), []
        if not (shared or above or _same(folder, output) or _same(folder, temp)):
            files = _your_files(spec, folder, trial)
        if fixture and _same(folder, fixture):
            what = f"the folder of the starting files, {folder}"
        elif os.path.lexists(os.path.join(folder, ".git")) and not (shared or home or above):
            what = f"the git repository {folder}"
        elif files and not home and (_holds(folder, trial) or fixture and _holds(folder, fixture)):
            what = f"{folder}, which holds this trial or its starting files beside other files ({', '.join(files)})"
        elif files and not warning:
            warning = (f"trial.workspace_root ({root}) is inside {folder}, which holds files ({', '.join(files)}): a tool that the "
                       "worker, a check or the cleanup starts there (docker compose, npm, cargo) would find a project of yours among "
                       "them and change it. Is there one? Then set workspace_root to a folder outside")
        if what:   # the last one is the one furthest out: a root outside it is outside all
            refusal = (f"trial.workspace_root ({root}) is inside {what}: a tool that the worker, a check or the cleanup starts there "
                       "(docker compose, npm, cargo) would find your own project and change it. Set workspace_root = \"/tmp\", or a "
                       f"folder outside {folder}. Attempts made before keep their folder")
        if folder == os.path.dirname(folder):
            return refusal, warning
        folder = os.path.dirname(folder)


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
    """A temporary folder, which many programs use."""
    try:
        if os.stat(folder).st_mode & stat.S_ISVTX:
            return True
    except OSError:
        pass
    return _same(folder, "/tmp") or _same(folder, "/var/tmp")


def _homes():
    found = [os.environ.get("HOME") or ""]
    try:   # sudo and a test change HOME
        found.append(pwd.getpwuid(os.getuid()).pw_dir)
    except KeyError:
        pass
    return [os.path.realpath(home) for home in found if home]


def _home(folder):
    """The person's home folder, or the one of another person."""
    above = os.path.dirname(folder)
    return any(_same(folder, home) for home in _homes()) or above != folder and any(
        _same(above, os.path.realpath(place)) for place in ("/home", "/Users"))


def _above_home(folder):
    return folder == os.path.dirname(folder) or any(_same(folder, os.path.realpath(place)) for place in ("/home", "/Users")) or any(
        not _same(folder, home) and _holds(folder, home) for home in _homes())


def _small_text(path):
    try:
        info = os.stat(path)
        if not stat.S_ISREG(info.st_mode) or info.st_size > 8 << 20:
            return ""
        with open(path, encoding="utf-8", errors="replace", newline="") as handle:
            return handle.read()
    except OSError:
        return ""


def _your_files(spec, folder, trial):
    """Up to three files in folder that can be a tool's project file: not hidden, not text for people (.md, .txt) and,
    in the trial's own folder, not a trial file or a file that one names."""
    try:
        names = sorted(os.listdir(folder), key=os.fsencode)
    except OSError:
        return []
    own = _same(folder, trial)
    trials = {}
    if own:
        for name in names:
            text = _small_text(os.path.join(folder, name)) if name.endswith(".toml") else ""
            if _TRIAL_TABLE.search(text):
                trials[name] = text
    places = "|".join(re.escape(place) for place in (trial, os.path.dirname(str(spec.get("path") or ""))))
    text, found = "".join(f"{t}\n" for t in trials.values()), []
    for name in names:
        path = os.path.join(folder, name)
        if name.startswith(".") or os.path.splitext(name)[1].lower() in (".md", ".txt") or not os.path.isfile(path):
            continue
        if own and (name in trials or any(p and _same(path, str(p)) for p in (spec.get("path"), spec["task"].get("prompt_path")))
                    or re.search(r"""(?:(?:AJX_TRIAL_DIR\}?["']?|""" + places + r""")/|_file[ \t]*=[ \t]*["'](?:\./)?)""" + re.escape(name) + r"(?:[^\w.-]|$)", text, re.A)):
            continue
        if len(found) == 3:
            return [*found, "..."]
        found.append(name)
    return found
