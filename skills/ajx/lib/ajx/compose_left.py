"""What docker compose left of an attempt whose workspace went into the reports.

docker compose names its project after the folder it works in. A cleanup that is owed can miss what the attempt made (an older
ajx ran it in the saved folder), and compose says then that all is well. ajx changes no command for it: it asks docker what is
left. (Go: internal/runner/composeleft.go.)"""
import json
import os
import re
import shutil
import subprocess
import time
from contextlib import suppress

from . import compose_name, cut_docker, first_place, util
from .spec import _inside

SAYS_DOCKER = re.compile(r"(?a)\b(docker|compose)\b")
SAYS_COMPOSE = re.compile(r"(?a)\bcompose\b")
ASKS_CONTAINER = re.compile(r"(?a)\b(docker|podman|nerdctl|devcontainer)\b")
# The text of a check asks a server or a container.
_REACHES_OUT = re.compile(r"(?a)\b(?:docker|podman|nerdctl|devcontainer|curl|wget|localhost|127\.0\.0\.1)\b|\[::1\]")
_COMPOSE_FILE = re.compile(r"(.*[.-])?compose([.-].*)?\.ya?ml", re.S)
_PROJECT = "com.docker.compose.project"


def after_archive(run):
    """The workspace went into the reports; the commands run where the person put it back."""
    return bool((run.state.get("paths") or {}).get("workspace") and first_place.saved_apart(run)
                and (not run.environment_profile or run.environment_profile["backend"] == "local"))


def trial_says(run, it, *keys):
    """One of these commands of the trial speaks of it. shortcut: a script behind a command is not read."""
    return any(it.search(cmd.get("run") or "") for key in keys for cmd in run.spec.get(key) or [])


def older(run, ctx):
    """An older ajx began this attempt. Its commands had no compose_name.own, so their project can have had another name."""
    return "compose_project" not in run.state and (
        (ctx.get("env") or {}).get(compose_name.NAME) == os.path.basename((run.state.get("paths") or {}).get("workspace") or "").lower())


def older_checks(run):
    """What to know before a start about the compose checks of such an attempt; "" when none is asked there."""
    if run.state.get("own_compose_worker") or not run.status("execute") or run.status("verify") == "done" or run._checks_refused() \
            or not trial_says(run, SAYS_COMPOSE, "verify") or not older(run, run.ctx()):
        return ""
    return (f"{run.run_id}: an older ajx ran its worker without a docker compose project of its own, so its checks use the name that your files or your "
            "shell give. A check that stops or removes that project reaches your own stack of the same name: look with `docker compose ls -a` first")


def _has_compose_file(folder):
    try:
        return any(_COMPOSE_FILE.fullmatch(name) for name in os.listdir(folder))
    except OSError:
        return False


def docker_doubt(run, check, ctx):
    """A failed check after the archive says nothing about the work when it, or another command of the trial, speaks of
    docker. A file is there or not."""
    if not after_archive(run) or check["type"] == "file_exists":
        return False
    argv = ((run.spec.get("adapters") or {}).get(run.cell.get("harness")) or {}).get("execute") or []
    worker = " ".join(map(str, argv)) if isinstance(argv, list) else ""
    return bool(SAYS_DOCKER.search(worker)) or trial_says(run, SAYS_DOCKER, "setup", "preflight", "verify", "teardown")


CONTAINERS = ("ps", "-a", "--filter", f"label={_PROJECT}", "--format", f'{{{{.Label "{_PROJECT}"}}}} {{{{.Label "{_PROJECT}.working_dir"}}}}')


def docker_in(env):
    return shutil.which("docker", path=env.get("PATH") or os.devnull)   # on the PATH of the commands


def ask(docker, env, *args, most=10):
    """The lines of docker's answer, and whether it gave a whole one."""
    try:
        res = subprocess.run([docker, *args], env=env, stdin=subprocess.DEVNULL, stdout=subprocess.PIPE, stderr=subprocess.DEVNULL, timeout=most)
    except (OSError, subprocess.SubprocessError):
        return [], False
    return [line for line in res.stdout.decode("utf-8", "replace").split("\n") if line], res.returncode == 0


def of_home(lines, homes, saved=""):
    """Sorts the lines of CONTAINERS: how many containers are of a project that has its name from one of the folders, and
    which other projects started some in there, or in saved, where an older ajx ran commands. The name of that one proves
    nothing."""
    own, others = 0, set()
    for line in lines:
        name, _, folder = line.partition(" ")
        if name in map(os.path.basename, homes):
            own += 1
        elif any(_inside(folder, home) for home in homes) or saved and _inside(folder, saved):
            others.add(name)
    return own, sorted(others)


def keeps_gone_folder(run, check, ctx):
    """The check asks a server or a container, and a container still has the workspace that was copied to another disk, or put
    back since: it keeps the folder that was there first. shortcut: a server that only a script behind the check asks is not seen."""
    if run.docker_silent or not after_archive(run) or check["type"] != "http" and not _REACHES_OUT.search(check.get("run") or ""):
        return False
    home = run.state["paths"]["workspace"]
    try:
        if not run.first_place and os.stat(os.path.dirname(home)).st_dev == os.stat(ctx["workspace"]).st_dev:
            return False
    except OSError:
        return False
    env = util.child_env(ctx.get("check_env"), ctx.get("unset_env") or ())
    docker = docker_in(env)
    if not docker:
        return False
    ids, answered = ask(docker, env, "ps", "-q")
    mounts = []
    if ids:   # one can go meanwhile: then docker answers for the others and fails
        mounts = ask(docker, env, "inspect", "--format", '{{range .Mounts}}{{println .Source}}{{end}}{{println "-"}}', *ids)[0]
        answered = bool(mounts)
    run.docker_silent = not answered   # it is not waited for at each check
    return any(_inside(source.removeprefix("/host_mnt"), home) for source in mounts)


def containers(run):
    """Every container that is not over: its id, names, and compose project and folder, for in_docker; None: docker does not say.
    All questions of a run together take 10 seconds at most."""
    ctx = run.ctx()
    env = util.child_env(ctx.get("check_env"), ctx.get("unset_env") or ())
    docker, most = docker_in(env), 10 - run.docker_took
    if not docker or run.docker_silent or most <= 0:
        return None
    began = time.monotonic()
    lines, answered = ask(docker, env, "ps", "-a", "--no-trunc", *(word for state in ("created", "restarting", "running", "paused") for word in ("--filter", f"status={state}")),
                          "--format", f'{{{{.ID}}}} {{{{.Names}}}} {{{{.Label "{_PROJECT}"}}}} {{{{.Label "{_PROJECT}.working_dir"}}}}', most=most)
    run.docker_took += time.monotonic() - began
    run.docker_silent = not answered
    return lines if answered else None


def in_docker(run, lines, of, seen):
    """The id of a container that a cut docker client may have left (`of` in cut_docker.named), "" for none: one that compose
    started in the workspace or under this attempt's project name, or that of an exec. `seen`: what it gave before."""
    name, home = of.removeprefix("exec "), (run.state.get("paths") or {}).get("workspace") or ""
    by_id = ""
    for part in (line.split(" ", 3) for line in lines or ()):
        if len(part) < 4:
            continue
        if name == "compose:":
            if any(of_home([f"{part[2]} {part[3]}"], [home, os.path.realpath(home)])):
                return part[0]
        elif seen == part[0] or not seen and name in part[1].split(","):
            return part[0]
        elif not seen and part[0].startswith(name):   # as docker: a name goes before the start of an id
            by_id = part[0]
    return by_id


def run_left(run, lines, name, seen):
    """The ids of the containers that a cut `docker run` can have left, with a space between; "" for none. `seen`: what it gave
    before. Else they are found by what the client was asked: see cut_docker.fits. And whether it is one, and this attempt's own.
    shortcut: one that a repair or another docker client left is not found, then only the person knows."""
    ids = [line.split(" ", 1)[0] for line in lines or ()]
    clients, most = cut_docker.asked.get(name), 10 - run.docker_took
    if seen or not ids or not clients or most <= 0:
        return " ".join(one for one in ids if one in seen.split()), False
    ctx = run.ctx()
    env = util.child_env(ctx.get("check_env"), ctx.get("unset_env") or ())
    began, boxes, found, sure = time.monotonic(), [], [], False
    told, _ = ask(docker_in(env), env, "inspect", "--type", "container", "--format", cut_docker.BOX, *ids, most=most)
    run.docker_took += time.monotonic() - began
    for line in told:   # one can go meanwhile: then docker tells the others and fails
        with suppress(ValueError):
            boxes.append(json.loads(line))
    for client in clients:
        how = [cut_docker.fits(client, box) for box in boxes]
        best = [box for box, one in zip(boxes, how) if one and one == max(how) and box["id"] not in found]
        found += [box["id"] for box in best]
        sure = len(found) == 1 and (sure or any(cut_docker.owns(client, box, run.state.get("run_token"), run.state["paths"]["workspace"]) for box in best))
    return " ".join(found), sure


def left(run, ctx):
    """What docker still has of this attempt after a cleanup; "" when it has nothing. It asks for the first folder's project
    when the cleanup ran in the saved one, and for those of the folders that a failed preflight had. It only asks.
    Returns (left, answered); answered: docker did."""
    homes, saved = [], ""
    if not run.environment_profile or run.environment_profile["backend"] == "local":
        homes = list(run.state.get("earlier_workspaces") or ())
    if older(run, ctx) and not after_archive(run):
        homes.append(run.state["paths"]["workspace"])
    if after_archive(run):
        homes.append(run.state["paths"]["workspace"])
        saved = os.path.realpath(run.state["archived"]["workspace"])
    if not homes:
        return "", True
    env = util.child_env(ctx.get("check_env"), ctx.get("unset_env") or ())
    docker = docker_in(env)
    if not docker and not after_archive(run):   # the cleanup ran in its own place, and without docker no preflight used it
        return "", True
    answered = bool(docker)

    def lines_of(*args):
        nonlocal answered
        lines = []
        if answered:
            lines, answered = ask(docker, env, *args)
        return lines
    lines, networks, volumes, remove = lines_of(*CONTAINERS), 0, 0, []
    containers, others = of_home(lines, homes, saved)
    for home in homes:
        project = os.path.basename(home)
        nets, vols = (len(lines_of(kind, "ls", "-q", "--filter", f"label={_PROJECT}={project}")) for kind in ("network", "volume"))
        networks, volumes = networks + nets, volumes + vols
        if of_home(lines, [home])[0] + nets + vols:
            remove.append(f"`docker compose -p {project} down -v`")
    if not answered:
        speaks = trial_says(run, SAYS_COMPOSE, "teardown") or docker and _has_compose_file(ctx["workspace"])
        return ("docker did not answer, so ajx cannot tell whether all that docker compose made is gone; run the teardown again when "
                "docker answers, or look yourself and then add --cleaned-by-hand") if speaks else "", False
    if remove:
        return (f"docker still has what this attempt made with docker compose (containers: {containers}, networks: {networks}, volumes: {volumes}); "
                f"remove it with {' and '.join(remove)}, then run the teardown again"), True
    if others:
        return (f"docker still has containers that docker compose started in this attempt's folder, of the project {', '.join(others)}; others can "
                "use that project too, so look before you remove them, then run the teardown again"), True
    return "", True
