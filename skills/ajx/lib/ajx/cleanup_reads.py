"""What a command reads that its text does not say: a script that it starts, and the variables that this or a tool looks at.
(Go: internal/runner/cleanupreads.go.)"""
import os
import re
import stat
from datetime import datetime, timezone

from . import compose_left, ownvars, util
from .spec import _inside

SHELLS_OWN = ("PATH", "PWD", "OLDPWD", "SHLVL", "_", "VIRTUAL_ENV", "GIT_CEILING_DIRECTORIES")   # the last two by ajx, too
_BETWEEN = re.compile(r"[;&|\n(){}`]+")
_BEFORE = re.compile(r"\s*(?:(?:!|if|then|elif|else|while|until|do|sudo|exec|command|time|nohup|xargs)(?:\s+-\S+)*\s+|[A-Za-z_]\w*=\S*\s+)*", re.A)
_SET_ONLY = re.compile(r"[A-Za-z_]\w*=\S*", re.A)
# Commands that start no file of the workspace.
_PLAIN = frozenset("docker podman nerdctl rm rmdir mkdir mv cp echo printf true false : test [ [[ kill sleep touch cat head tail wc ls cd pwd stat cmp diff "
                   "grep egrep fgrep sed cut tr sort uniq jq curl wget aws gcloud az gh exit set export unset for case esac fi done".split())
# Tools that read variables of these names, whatever their command says.
_TOOL_READS = ((re.compile(r"COMPOSE_"), compose_left.SAYS_COMPOSE),
               (re.compile(r"DOCKER_"), compose_left.SAYS_DOCKER),
               (re.compile(r"(?:TF|TERRAGRUNT)_"), re.compile(r"\b(?:terraform|tofu|terragrunt)\b", re.A)),
               (re.compile(r"(?:KUBECONFIG\Z|HELM_)"), re.compile(r"\b(?:kubectl|helm|kustomize)\b", re.A)),
               (re.compile(r"(?:PULUMI|ANSIBLE|VAGRANT)_"), re.compile(r"\b(?:pulumi|ansible|vagrant)\b", re.A)))
ASKS_CONTAINER = re.compile(r"\b(docker|podman|nerdctl|devcontainer)\b", re.A)
_REACHES_OUT = re.compile(r"\b(?:docker|podman|nerdctl|devcontainer|compose|curl|wget|localhost|127\.0\.0\.1)\b|\[::1\]", re.A)


def _starts_files(command):
    """A command can start or read a script of the workspace."""
    for part in _BETWEEN.split(command):
        words = part[_BEFORE.match(part).end():].split()
        if words and not _SET_ONLY.fullmatch(words[0]) and words[0] not in _PLAIN:
            return True
    return False


def speaks(folder, commands, it):
    """One of the commands speaks of it, or one can start a script of the workspace and a file there speaks of it. Which script
    is not looked for: tools find theirs in too many ways.
    shortcut: files over 8 MB, node_modules, .git, *.md and .envrc are not read."""
    if any(it.search(command) for command in commands):
        return True
    if not any(map(_starts_files, commands)):
        return False
    files = 0
    for at, dirs, names in os.walk(folder):
        dirs[:] = [name for name in dirs if name not in (".git", "node_modules")]
        for name in names:
            path = os.path.join(at, name)
            try:
                info = os.lstat(path)
                if not stat.S_ISREG(info.st_mode) or info.st_size > 8 << 20 or name.endswith(".md") or name == ".envrc":
                    continue
                files += 1
                if files > 20_000:   # too many to look at: it cannot be ruled out
                    return True
                with open(path, "rb") as handle:
                    if it.search(handle.read().decode("utf-8", "surrogateescape")):
                        return True
            except OSError:
                pass
    return False


def _led_variables(run, ctx):
    """The person's variables that lead into the starting files, which the [[teardown]] commands or what they start can read.
    This ajx points them at the workspace; one before #224 gave them to the attempt as they are."""
    if run.environment_profile:
        return []
    names, given = [], ctx.get("check_env") or {}
    commands, folder = [cmd["run"] for cmd in run.spec["teardown"]], ctx["workspace"]
    for name in ownvars.shell_leads_back(run.spec, folder, util.child_env(None, ctx.get("unset_env") or ())):
        if name in SHELLS_OWN or str(folder) not in (given.get(name) or ""):   # else the trial sets it
            continue
        reads = [re.compile(rf"(?:^|\W){re.escape(name)}(?:\W|\Z)", re.A), *(says for var, says in _TOOL_READS if var.match(name))]
        if any(speaks(folder, commands, it) for it in reads):
            names.append(name)
    return names


def _by_older(state):
    """The attempt was prepared by an ajx that let its commands use the person's variables as they are."""
    return not state.get("shell_led") and not state.get("shell_values")


def note_older_shell(run, ctx):
    """Keep what makes the cleanup of an older ajx's attempt uncertain: a later command can run in a shell without the
    variables."""
    if not _by_older(run.state):
        return
    if names := _led_variables(run, ctx):
        run.state["shell_unsure"] = list(dict.fromkeys([*(run.state.get("shell_unsure") or []), *names]))
    note_older_containers(run, ctx)


def note_older_containers(run, ctx):
    """Keep the containers that docker compose made in the person's own project folder while the commands of an older ajx's
    attempt ran: a variable such as COMPOSE_FILE led there, perhaps one that this shell does not have."""
    fixture = run.spec["task"].get("fixture_dir")
    if not _by_older(run.state) or run.environment_profile or not fixture:
        return
    stages = run.state.get("stages") or {}
    times = [(stages.get(stage) or {}).get("at") for stage in ("execute", "verify", *(("prepare",) if run.done("prepare") else ()))]
    for name in ("preflight.json", "setup.json"):
        try:
            ran = util.read_json(run.run_dir / name, []) or []
        except (OSError, ValueError):
            ran = []
        times += [cmd.get(key) for cmd in ran if isinstance(cmd, dict) for key in ("started_at", "stopped_at")]
    times = [at for at in times if at]
    docker, env = _docker_of(ctx)
    if not times or not docker:
        return
    folders = (os.path.realpath(fixture), os.path.normpath(fixture))
    label = "com.docker.compose.project"
    known = dict(run.state.get("older_containers") or {})
    for line in compose_left.ask(docker, env, "ps", "-a", "--filter", f"label={label}", "--format",
                                 f'{{{{.ID}}}} {{{{.CreatedAt}}}}|{{{{.Label "{label}"}}}}|{{{{.Label "{label}.working_dir"}}}}')[0]:
        part = line.split("|", 2)
        words = part[0].split()
        if len(part) != 3 or len(words) < 4 or _inside(part[2], str(ctx["workspace"])) or not any(_inside(part[2], at) for at in folders):
            continue
        try:
            made = datetime.strptime(" ".join(words[1:4]), "%Y-%m-%d %H:%M:%S %z").astimezone(timezone.utc).strftime("%Y-%m-%dT%H:%M:%S.000Z")
        except ValueError:
            continue
        if util.seconds_between(made, min(times)) < 2 and util.seconds_between(max(times), made) < 2:   # docker gives whole seconds
            known[words[0]] = part[1]
    if known:
        run.state["older_containers"] = known


def _docker_of(ctx):
    env = util.child_env(ctx.get("check_env"), ctx.get("unset_env") or ())
    return compose_left.docker_in(env), env


def older_shell(run, ctx):
    """Why the cleanup of an older ajx's attempt is not confirmed though its commands ended well; "" when nothing speaks
    against it."""
    why = []
    if names := ", ".join(run.state.get("shell_unsure") or ()):
        why.append(
            f"an older ajx made this attempt and let its commands use {names} as your shell has it, with a path into your own project. Now that path leads to the "
            "workspace, so ajx cannot tell whether the cleanup found what the attempt had made. Look for it yourself (`docker compose ls -a` names projects; "
            "one that you started can have the same name), remove what is the attempt's, and then repeat this with --cleaned-by-hand")
    if made := run.state.get("older_containers"):
        docker, env = _docker_of(ctx)
        ids, answered = compose_left.ask(docker, env, "ps", "-aq") if docker else ([], False)
        if projects := sorted({project for key, project in made.items() if not answered or key in ids}):
            why.append(f"docker compose made containers in your own project folder while an older ajx ran this attempt, of the project {', '.join(projects)}"
                       ". ajx cannot tell whether they are the attempt's or yours. Remove what is the attempt's, and then run the teardown again; "
                       "or keep what is yours and repeat this with --cleaned-by-hand")
    return ". Also, ".join(why)


def missed_by_container(run, check, ctx):
    """The check depends on a container that the worker started and that cannot be asked truly any more. It speaks of compose,
    which looks for another project in the saved folder, and docker still has the attempt's; or it asks a container, and that
    one has the workspace that was copied to another disk and is gone, or one that is closed now."""
    docker, env = _docker_of(ctx)
    if not docker or run.docker_silent:
        return False
    home, folder, commands = run.state["paths"]["workspace"], ctx["workspace"], [check.get("run") or ""]
    if speaks(folder, commands, compose_left.SAYS_COMPOSE):
        lines, answered = compose_left.ask(docker, env, *compose_left.CONTAINERS)
        if not answered:
            run.docker_silent = True   # it is not waited for at each check
            return False
        if any(compose_left.of_home(lines, [home])):
            return True
    try:
        closed = not os.stat(folder).st_mode & 0o077 and bool(run.state.get("workspace_mode"))
    except OSError:
        closed = False
    if closed and speaks(folder, commands, ASKS_CONTAINER):
        return True
    try:
        other_disk = os.stat(os.path.dirname(home)).st_dev != os.stat(folder).st_dev
    except OSError:
        other_disk = False
    if not closed and not other_disk or check["type"] != "http" and not speaks(folder, commands, _REACHES_OUT):
        return False
    ids, answered = compose_left.ask(docker, env, "ps", "-aq")
    run.docker_silent = not answered
    # One can go meanwhile: then docker answers for the others and fails.
    mounts = ids and compose_left.ask(docker, env, "inspect", "--format", "{{range .Mounts}}{{println .Source}}{{end}}", *ids)[0]
    return any(_inside(source.removeprefix("/host_mnt"), home) for source in mounts)
