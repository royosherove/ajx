"""What docker compose left of an attempt whose workspace went into the reports.

docker compose names its project after the folder it works in. Owed checks and cleanups run in the saved folder, which has
another name than the first one, so compose finds nothing there and says that all is well. ajx changes no command for it: it
asks docker what is left. (Go: internal/runner/composeleft.go.)"""
import os
import re
import shutil
import subprocess

from . import util
from .spec import _inside

SAYS_DOCKER = re.compile(r"(?a)\b(docker|compose)\b")
SAYS_COMPOSE = re.compile(r"(?a)\bcompose\b")
_COMPOSE_FILE = re.compile(r"(.*[.-])?compose([.-].*)?\.ya?ml", re.S)
_PROJECT = "com.docker.compose.project"


def in_saved_folder(run, ctx):
    """The commands run where the archive put the workspace."""
    home, now = (run.state.get("paths") or {}).get("workspace"), str(ctx["workspace"])
    return bool(home and home != now and (run.state.get("archived") or {}).get("workspace") == now
                and (not run.environment_profile or run.environment_profile["backend"] == "local"))


def _trial_says(run, it, *keys):
    """One of these commands of the trial speaks of it. shortcut: a script behind a command is not read."""
    return any(it.search(cmd.get("run") or "") for key in keys for cmd in run.spec.get(key) or [])


def _has_compose_file(folder):
    try:
        return any(_COMPOSE_FILE.fullmatch(name) for name in os.listdir(folder))
    except OSError:
        return False


def docker_doubt(run, check, ctx):
    """A failed check in the saved folder says nothing about the work when it, or another command of the trial, speaks of
    docker, or when docker shows that it depends on a container that cannot answer truly now. A file is there or not."""
    from . import cleanup_reads
    if not in_saved_folder(run, ctx) or check["type"] == "file_exists":
        return False
    argv = ((run.spec.get("adapters") or {}).get(run.cell.get("harness")) or {}).get("execute") or []
    worker = " ".join(map(str, argv)) if isinstance(argv, list) else ""
    return bool(SAYS_DOCKER.search(worker)) or _trial_says(run, SAYS_DOCKER, "setup", "preflight", "verify", "teardown") \
        or cleanup_reads.missed_by_container(run, check, ctx)


CONTAINERS = ("ps", "-a", "--filter", f"label={_PROJECT}", "--format", f'{{{{.Label "{_PROJECT}"}}}} {{{{.Label "{_PROJECT}.working_dir"}}}}')


def docker_in(env):
    return shutil.which("docker", path=env.get("PATH") or os.devnull)   # on the PATH of the commands


def ask(docker, env, *args):
    """The lines of docker's answer, and whether it gave a whole one."""
    try:
        res = subprocess.run([docker, *args], env=env, stdin=subprocess.DEVNULL, stdout=subprocess.PIPE, stderr=subprocess.DEVNULL, timeout=10)
    except (OSError, subprocess.SubprocessError):
        return [], False
    return [line for line in res.stdout.decode("utf-8", "replace").split("\n") if line], res.returncode == 0


def of_home(lines, homes):
    """Sorts the lines of CONTAINERS: how many containers are of a project that has its name from one of the folders, and
    which other projects started some in there."""
    own, others = 0, set()
    for line in lines:
        name, _, folder = line.partition(" ")
        if name in map(os.path.basename, homes):
            own += 1
        elif any(_inside(folder, home) for home in homes):
            others.add(name)
    return own, sorted(others)


def left(run, ctx):
    """What docker still has of this attempt after a cleanup; "" when it has nothing. It asks for the first folder's project
    when the cleanup ran in the saved one, and for those of the folders that a failed preflight had. It only asks.
    Returns (left, answered); answered: docker did."""
    homes = []
    if not run.environment_profile or run.environment_profile["backend"] == "local":
        homes = list(run.state.get("earlier_workspaces") or ())
    if in_saved_folder(run, ctx):
        homes.append(run.state["paths"]["workspace"])
    if not homes:
        return "", True
    env = util.child_env(ctx.get("check_env"), ctx.get("unset_env") or ())
    docker = docker_in(env)
    answered = bool(docker)

    def lines_of(*args):
        nonlocal answered
        lines = []
        if answered:
            lines, answered = ask(docker, env, *args)
        return lines
    lines, networks, volumes, remove = lines_of(*CONTAINERS), 0, 0, []
    containers, others = of_home(lines, homes)
    for home in homes:
        project = os.path.basename(home)
        nets, vols = (len(lines_of(kind, "ls", "-q", "--filter", f"label={_PROJECT}={project}")) for kind in ("network", "volume"))
        networks, volumes = networks + nets, volumes + vols
        if of_home(lines, [home])[0] + nets + vols:
            remove.append(f"`docker compose -p {project} down -v`")
    if not answered:
        speaks = _trial_says(run, SAYS_COMPOSE, "teardown") or docker and _has_compose_file(ctx["workspace"])
        return ("docker did not answer, so ajx cannot tell whether all that docker compose made is gone; run the teardown again when "
                "docker answers, or look yourself and then add --cleaned-by-hand") if speaks else "", False
    if remove:
        return (f"docker still has what this attempt made with docker compose (containers: {containers}, networks: {networks}, volumes: {volumes}); "
                f"remove it with {' and '.join(remove)}, then run the teardown again"), True
    if others:
        return (f"docker still has containers that docker compose started in this attempt's folder, of the project {', '.join(others)}; others can "
                "use that project too, so look before you remove them, then run the teardown again"), True
    return "", True
