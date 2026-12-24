"""The folder above a workspace that keeps other users of the machine out. The workspace itself has the modes of the
starting files, which a worker's build, git or a container of another user can need.
(Go: internal/util/closed_folder.go and internal/spec/otheruser.go.)"""
import os
import re
import stat

_BETWEEN_WORDS = re.compile("[ \t\r\n;&|()\"'`]+")
_SUDO = {"sudo", "doas", "pkexec"}
_SUDO_USER = re.compile(r"(?:-[ABbEeHiKklNnPSsVv]*u=?|--user(?:=|$))(.*)")
_SUDO_VALUE = re.compile(r"-[ABbEeHiKklNnPSsVv]*[gpCDhRrtTU]|--(?:group|prompt|close-from|chdir|host|chroot|role|type|command-timeout|other-user)")
_SWITCHES = {"su", "runuser", "gosu", "su-exec", "setuidgid"}
_SSH = {"ssh", "slogin", "autossh"}
_SSH_USER = re.compile(r"(?:ssh://)?([^@/=]+)@[^@]+|-l(.+)|(?:-o)?User=(.+)")
_CONTAINERS = {"docker", "podman", "nerdctl", "kubectl", "oc", "devcontainer"}
_MOUNTS_IT = re.compile(r"\{workspace\}:|(?:source|src)=\{workspace\}")
_AS_USER = re.compile(r"--uid(?:=.*)?|User=.+|--property=User=.+|--reuid(?:=.*)?|--userspec(?:=.*)?")


def admits(folder):
    """Who can get to folder, by the modes of it and of all folders above it: (others, group). others: every user of the
    machine. group: only one that a person chose for a folder on the way (not their own first group, which on a Mac is
    everybody's)."""
    others, group, at = True, False, os.path.realpath(folder)
    while True:
        try:
            info = os.stat(at)
        except OSError:
            info = None
        # one of somebody else: its owner is another user who gets in
        if info and info.st_uid in (0, os.geteuid()) and not info.st_mode & 0o001:
            others = False
            group = group or bool(info.st_mode & 0o010 and (info.st_gid != os.getegid() or info.st_mode & stat.S_ISGID))
        if at == os.path.dirname(at):
            return others, group and not others
        at = os.path.dirname(at)


def mode_in(root, other_user):
    """The mode of the folder above a workspace in root. other_user: the trial runs something as another user, who must
    get through."""
    if admits(root)[1]:
        return 0o755   # root itself says who gets in
    if other_user:
        return 0o711   # its random names cannot be listed
    try:
        mode = os.stat(root).st_mode
    except OSError:
        mode = 0
    if mode & stat.S_ISGID and mode & 0o022 == 0o020:
        return 0o750   # a folder that a group shares: what is made in it belongs to the group
    return 0o700


def make(path, mode):
    """Make path with that mode, whatever the umask. One that is there already must be ours."""
    try:
        os.mkdir(path, 0o700)
    except FileExistsError:
        pass
    info = os.lstat(path)
    if not stat.S_ISDIR(info.st_mode) or info.st_uid != os.geteuid():
        raise OSError(f"{path} is there already and is not a folder of yours")
    os.chmod(path, mode | info.st_mode & stat.S_ISGID)


def switches_user(text, me, prefix):
    """The program in text that starts something as another user than the caller and root; "" when none does. Cases for
    both CLIs: fixtures/other-user.json.
    shortcut: only the text is read, not a script that it starts."""
    words = _BETWEEN_WORDS.split(text)

    def another(name):
        return name not in ("", me, "root", "0", "#0")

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
                k = len(words) if at(k) == "-c" else k + 1
            if another(at(k)):
                return name
        elif name in ("setpriv", "systemd-run", "chroot"):
            if any(map(_AS_USER.fullmatch, words[i + 1:])):
                return name
        elif prefix and name in _SSH:
            for k in range(i + 1, len(words)):
                found = _SSH_USER.fullmatch(words[k])
                if words[k] == "-l" and another(at(k + 1)) or found and another("".join(filter(None, found.groups()))):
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
        if program := switches_user(" ".join(map(str, argv)) if isinstance(argv, list) else "", me, True):
            return program, f"[adapters.{cell['harness']}]"
    for key in ("setup", "preflight", "verify", "teardown"):
        for cmd in spec.get(key) or []:
            if program := switches_user(str(cmd.get("run") or ""), me, False):
                return program, f"[[{key}]]"
    return "", ""


def warning(spec, cell, profile):
    """A workspace that other users of the machine can read."""
    program, where = other_user(spec, cell, profile)
    if not program or not admits(spec["trial"]["workspace_root"])[0]:
        return ""
    return (f"{program} in {where} works as another user, who must get into the workspace, so ajx does not close it to the other users "
            "of this machine: they can read a file in it that is open to all, as most files are. To close it, set trial.workspace_root "
            "to a folder that only you and that user can enter")
