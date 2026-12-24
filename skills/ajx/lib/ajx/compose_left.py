"""What docker compose left of an attempt whose workspace went into the reports.

docker compose names its project after the folder it works in. Owed checks and cleanups run in the saved folder, which has
another name than the first one, so compose finds nothing there and says that all is well. ajx changes no command for it: it
asks docker what is left. (Go: internal/runner/composeleft.go.)"""
import os
import re
import shutil
import subprocess

from . import util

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
    docker. A file is there or not."""
    argv = ((run.spec.get("adapters") or {}).get(run.cell.get("harness")) or {}).get("execute") or []
    worker = " ".join(map(str, argv)) if isinstance(argv, list) else ""
    return in_saved_folder(run, ctx) and check["type"] != "file_exists" and bool(SAYS_DOCKER.search(worker)
                                             or _trial_says(run, SAYS_DOCKER, "setup", "preflight", "verify", "teardown"))


def _ask(docker, env, *args):
    """The lines of docker's answer; None when it gives none."""
    try:
        res = subprocess.run([docker, *args], env=env, stdin=subprocess.DEVNULL, stdout=subprocess.PIPE, stderr=subprocess.DEVNULL, timeout=10)
    except (OSError, subprocess.SubprocessError):
        return None
    return [line for line in res.stdout.decode("utf-8", "replace").split("\n") if line] if res.returncode == 0 else None


def left(run, ctx):
    """What docker still has of this attempt after a cleanup in the saved folder; "" when it has nothing. It only asks.
    Returns (left, answered); answered: docker did."""
    if not in_saved_folder(run, ctx):
        return "", True
    home = run.state["paths"]["workspace"]
    env, project, mine = util.child_env(ctx.get("check_env"), ctx.get("unset_env") or ()), os.path.basename(home), f"label={_PROJECT}"
    docker, found = shutil.which("docker", path=env.get("PATH") or os.devnull), []   # on the PATH of the commands
    for args in (("ps", "-a", "--filter", mine, "--format", f'{{{{.Label "{_PROJECT}"}}}} {{{{.Label "{_PROJECT}.working_dir"}}}}'),
                 ("network", "ls", "-q", "--filter", f"{mine}={project}"), ("volume", "ls", "-q", "--filter", f"{mine}={project}")):
        lines = docker and _ask(docker, env, *args)
        if lines is None:
            speaks = _trial_says(run, SAYS_COMPOSE, "teardown") or docker and _has_compose_file(ctx["workspace"])
            return ("docker did not answer, so ajx cannot tell whether all that docker compose made is gone; run the teardown again when "
                    "docker answers, or look yourself and then add --cleaned-by-hand") if speaks else "", False
        found.append(lines)
    started = [line.partition(" ")[::2] for line in found[0]]
    counts = [sum(name == project for name, _ in started), len(found[1]), len(found[2])]
    if any(counts):
        return ("docker still has what this attempt made with docker compose (containers: {}, networks: {}, volumes: {}); remove it with "
                "`docker compose -p {} down -v`, then run the teardown again").format(*counts, project), True
    others = sorted({name for name, folder in started if folder == home or folder.startswith(home + "/")})
    if others:
        return (f"docker still has containers that docker compose started in this attempt's folder, of the project {', '.join(others)}; others can "
                "use that project too, so look before you remove them, then run the teardown again"), True
    return "", True
