"""The folder above a workspace that keeps other users of the machine out. The workspace itself has the modes of the
starting files, which a worker's build, git or a container of another user can need.
(Go: internal/util/closed_folder.go and internal/spec/otheruser.go.)"""
import os
import re
import stat
import tempfile

_BETWEEN_WORDS = re.compile("[ \t()\"'`]+")
_BETWEEN_STEPS = re.compile("[\r\n;&|]+")
_SUDO = {"sudo", "doas", "pkexec"}
_SUDO_USER = re.compile(r"(?:-[ABbEeHiKklNnPSsVv]*u=?|--user(?:=|$))(.*)")
_SUDO_VALUE = re.compile(r"-[ABbEeHiKklNnPSsVv]*[gpCDhRrtTU]|--(?:group|prompt|close-from|chdir|host|chroot|role|type|command-timeout|other-user)")
_SU_COMMAND = re.compile(r"""\b((?:su|runuser)(?:[ \t]+-[^ \t]*)*?)[ \t]+-c[ \t]+(?:"[^"]*"|'[^']*'|[^ \t]+)""")
_SWITCHES = {"su", "runuser", "gosu", "su-exec", "setuidgid"}
_SSH = {"ssh", "slogin", "autossh"}
_SSH_HOST = re.compile(r"(?:ssh://)?([^@/]+)@")
_SSH_VALUE = re.compile(r"-[46AaCfGgKkNnqsTtVvXxYyM]*([BbcDEeFIiJLlmOoPpQRSWw])(.*)")
_CONTAINERS = {"docker", "podman", "nerdctl", "kubectl", "oc", "devcontainer"}
_MOUNTS_IT = re.compile(r"\{workspace\}:|(?:source|src)=\{workspace\}")
_AS_USER = re.compile(r"(?:--uid|User|--property=User|--reuid|--userspec)(?:=([^:]*).*)?")


def admits(folder):
    """Who can get to folder, by the modes of it and of all folders above it: (others, more). others: every user of the
    machine. more: somebody whom no person chose: every user, or the caller's own first group, which on a Mac is
    everybody's (not one with the caller's own number, as Linux makes for each user). Without more a folder in there needs no closing: the way to it is closed, or open only to a group that a
    person chose."""
    others, more, at = True, True, os.path.realpath(folder)
    while True:
        try:
            info = os.stat(at)
        except OSError:
            info = None
        # one of somebody else: its owner is another user who gets in
        if info and info.st_uid in (0, os.geteuid()) and not info.st_mode & 0o001:
            others = False
            more = more and bool(info.st_mode & 0o010 and info.st_gid == os.getegid() != os.geteuid() and not info.st_mode & stat.S_ISGID)
        if at == os.path.dirname(at):
            return others, more
        at = os.path.dirname(at)


def mode_in(root, other_user):
    """The mode of the folder above a workspace in root, and the group that it goes to (-1: as it is made). It is closed
    where root is closed too: a person can open root later. other_user: the trial runs something as another user, who must
    get through."""
    if other_user:
        return 0o711, -1   # its random names cannot be listed
    if (group := chosen_group(root)) >= 0:
        return 0o750, group
    try:
        mode = os.stat(root).st_mode
    except OSError:
        mode = 0
    if mode & stat.S_ISGID and mode & 0o022 == 0o020:
        return 0o750, -1   # a folder that a group shares: what is made in it belongs to the group
    return 0o700, -1


def chosen_group(root):
    """The group that a person let into root, or into a folder above it, and nobody else; -1: every user gets there, or
    only the caller."""
    if admits(root)[1]:
        return -1
    found, at = -1, os.path.realpath(root)
    while at != os.path.dirname(at):
        try:
            info = os.stat(at)
        except OSError:
            info = None
        if info and info.st_uid in (0, os.geteuid()) and not info.st_mode & 0o001:
            if not info.st_mode & 0o010:
                return -1
            if found < 0:
                found = info.st_gid
        at = os.path.dirname(at)
    return found


def own(path):
    """A real folder of the caller is there, no link to one."""
    try:
        info = os.lstat(path)
    except OSError:
        return False
    return stat.S_ISDIR(info.st_mode) and info.st_uid == os.geteuid()


def make(path, mode, group=-1):
    """Make path with that mode, whatever the umask. One that is there already must be ours. group: see mode_in."""
    try:
        os.mkdir(path, 0o700)
    except FileExistsError:
        pass
    if not own(path):
        raise OSError(f"{path} is there already and is not a folder of yours")
    if group >= 0:
        try:
            os.chown(path, -1, group)
        except OSError:
            mode = 0o700   # not a group of the caller
    os.chmod(path, mode | os.lstat(path).st_mode & stat.S_ISGID)


def switches_user(text, me, prefix):
    """The program in text that starts something as another user than the caller and root; "" when none does. Cases for
    both CLIs: fixtures/other-user.json.
    shortcut: only the text is read, not a script that it starts."""
    words = _BETWEEN_WORDS.split(_BETWEEN_STEPS.sub(" ; ", _SU_COMMAND.sub(r"\1 -c=", text)))

    def another(name):
        return name not in ("", ";", me, str(os.getuid()), f"#{os.getuid()}", "root", "0", "#0", "$USER", "${USER}", "$LOGNAME", "${LOGNAME}", "$", "whoami")

    def at(i):
        return words[i] if i < len(words) else ""

    for i, word in enumerate(words):
        name = os.path.basename(word)
        if name in _SUDO:
            k = i + 1
            while at(k).startswith("-") or "=" in at(k):   # or a variable for the program
                if found := _SUDO_USER.fullmatch(at(k)):
                    if another(found[1] or at(k + 1)):
                        return name
                    k += not found[1]
                elif _SUDO_VALUE.fullmatch(at(k)):
                    k += 1
                k += 1
        elif name in _SWITCHES:
            k = i + 1
            while at(k).startswith("-"):
                if at(k) in ("-u", "--user"):
                    k += 1
                    break
                k += 1
            if another(at(k)):
                return name
        elif name in ("setpriv", "systemd-run", "chroot"):
            for k in range(i + 1, len(words)):
                if (found := _AS_USER.fullmatch(words[k])) and another(found[1] or at(k + 1)):
                    return name
        elif prefix and name in _SSH:
            k = i + 1
            while at(k).startswith("-"):
                if found := _SSH_VALUE.fullmatch(at(k)):
                    k += not found[2]
                    value = found[2] or at(k)
                    if found[1] == "l" and another(value) or found[1] == "o" and value.startswith("User=") and another(value[5:]):
                        return name
                k += 1
            if (found := _SSH_HOST.match(at(k))) and another(found[1]):
                return name
        elif prefix and name in _CONTAINERS and not _MOUNTS_IT.search(text):
            return name
    return ""


def other_user(spec, cell, profile):
    """What in the trial works in the cell's workspace as another user of this machine, who must be able to enter it, and
    where that is said: (program, where), ("", "") when nothing does. An environment profile has always closed the
    workspace."""
    if profile:
        return "", ""
    me, conf = os.environ.get("LOGNAME") or os.environ.get("USER") or "", cell.get("runner") or spec.get("runner")
    if isinstance(conf, dict) and conf.get("type") == "wrapper":
        prefix = conf.get("prefix") or []
        if program := switches_user(prefix if isinstance(prefix, str) else " ".join(map(str, prefix)), me, True):
            return program, "runner.prefix"
    if not isinstance(conf, dict) or conf.get("type") != "docker":
        argv = ((spec.get("adapters") or {}).get(cell.get("harness")) or {}).get("execute") or []
        if program := switches_user(" ".join(map(str, argv)) if isinstance(argv, list) else "", me, False):
            return program, f"[adapters.{cell['harness']}]"
    for key in ("setup", "preflight", "verify", "teardown"):
        for cmd in spec.get(key) or []:
            if program := switches_user(str(cmd.get("run") or ""), me, False):
                return program, f"[[{key}]]"
    return "", ""


def beside(spec):
    """The names in trial.workspace_root that are none of ajx's own folders: what `../x` leads to from a workspace that
    lies directly in it."""
    root = os.path.realpath(spec["trial"]["workspace_root"])
    output, trial = (os.path.realpath(path or "/") + os.sep for path in (spec["trial"].get("output_dir"), spec.get("path")))
    try:
        names = sorted(os.listdir(root))
    except OSError:
        return []
    if spec["trial"].get("output_dir") and (root + os.sep).startswith(output):
        return []   # all of it is ajx's
    return [name for name in names if name not in (".git", ".gitignore", ".DS_Store") and not re.fullmatch("[0-9a-f]{10}(-changed(-[0-9]+)?)?", name)
            and (not output.startswith(at := os.path.join(root, name) + os.sep) or trial.startswith(at))]


def temporary(root):
    """What lies in it is of many programs, and nobody means it by `../x`."""
    try:
        if os.stat(root).st_mode & stat.S_ISVTX:
            return True
    except OSError:
        pass
    return os.path.realpath(root) == os.path.realpath(tempfile.gettempdir())


def deeper(spec):
    """Files beside the workspaces, which `../x` does not reach from a workspace that lies one folder deeper: a
    workspace_root in the person's project. A shared temporary folder is not one."""
    root = spec["trial"]["workspace_root"]
    output = os.path.realpath(spec["trial"].get("output_dir") or "/") + os.sep
    closed = not admits(root)[1]
    names = [name for name in beside(spec) if closed or not output.startswith(os.path.join(os.path.realpath(root), name) + os.sep)]
    if not names or temporary(root):
        return ""
    if closed:
        return (f"there are files in trial.workspace_root ({root}, such as {names[0]}), so the workspaces lie directly in it, where ../{names[0]} leads to them: what an "
                "attempt makes there too, as `git worktree add ../feature` does, the next one meets. When the work does not need these files, set "
                "trial.workspace_root to an empty folder: each workspace then has a folder of its own around it")
    return (f"other users of this machine can enter trial.workspace_root ({root}), so each workspace lies one folder deeper in it, in a closed "
            f"one: a path such as ../{names[0]} does not lead from the workspace to what is in that folder. When the work needs such a "
            "path, close the folder, or one above it, to others (chmod o-rwx,g-rwx): the workspaces then lie directly in it")


def group_warning(spec):
    """The person let a group into the output folder, but a saved workspace is for the caller only."""
    output = spec["trial"].get("output_dir")
    group = chosen_group(output) if output else -1
    if group in (-1, os.geteuid()):   # the caller's own group, as Linux makes for each user
        return ""
    return (f"the output folder ({output}) is open to the group with the number {group}: that group can read the reports at most, not the saved "
            "workspaces in them, which ajx closes to everybody but you. To let it into one after the run: `chgrp {group} <run folder>/workspace && chmod 750 <run folder>/workspace`")


def warning(spec, cell, profile):
    """A workspace that other users of the machine can read."""
    program, where = other_user(spec, cell, profile)
    group = "" if profile else group_warning(spec)
    if not program or not admits(spec["trial"]["workspace_root"])[0]:
        return group
    return (f"{program} in {where} works as another user, who must get into the workspace, so ajx does not close it to the other users "
            "of this machine: they can read a file in it that is open to all, as most files are. To close it, set trial.workspace_root "
            "to a folder that only you and that user can enter" + (group and f". Also: {group}"))
