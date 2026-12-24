"""What a command reads that its text does not say: the scripts that it starts, and the variables that they or a tool look at.
(Go: internal/runner/cleanupreads.go.)"""
import os
import re
import stat

from . import compose_left, ownvars, util
from .spec import _inside

SHELLS_OWN = ("PATH", "PWD", "OLDPWD", "SHLVL", "_", "VIRTUAL_ENV", "GIT_CEILING_DIRECTORIES")   # the last two by ajx, too
_WORD = re.compile(r"[\w./@-]+", re.A)
# The file that a tool reads when nobody names one.
_TOOL_FILES = {"make": ("GNUmakefile", "makefile", "Makefile"), "npm": ("package.json",), "pnpm": ("package.json",),
               "yarn": ("package.json",), "bun": ("package.json",), "just": ("justfile", ".justfile"), "task": ("Taskfile.yml",),
               "rake": ("Rakefile",)}
_SCRIPT_ENDS = ("", ".sh", ".py", ".js", ".ts", ".rb", ".mk")
# A tool that reads variables of these names, whatever its command says.
_TOOL_READS = ((re.compile(r"(?:COMPOSE|DOCKER)_"), compose_left.SAYS_DOCKER),
               (re.compile(r"(?:TF|TERRAGRUNT)_"), re.compile(r"\b(?:terraform|tofu|terragrunt)\b", re.A)),
               (re.compile(r"(?:KUBECONFIG\Z|HELM_)"), re.compile(r"\b(?:kubectl|helm|kustomize)\b", re.A)),
               (re.compile(r"(?:PULUMI|ANSIBLE|VAGRANT)_"), re.compile(r"\b(?:pulumi|ansible[\w-]*|vagrant)\b", re.A)))


def texts_of(folder, *commands):
    """The commands and the text of each file in folder that they, or those files, name.
    shortcut: a name that is put together while it runs is not seen, and no more than 500 files of at most 8 MB are read."""
    folder = str(folder)
    texts, dirs, seen = list(commands), [folder], set()

    def look(name):
        for at in list(dirs):
            for end in _SCRIPT_ENDS:
                path = os.path.normpath(os.path.join(at, name + end))
                if path in seen or len(seen) > 100_000 or not _inside(path, folder) or path.endswith(".md"):
                    continue
                seen.add(path)
                try:
                    info = os.stat(path)
                    if stat.S_ISDIR(info.st_mode):
                        if path not in dirs and len(dirs) < 10:
                            dirs.append(path)
                    elif stat.S_ISREG(info.st_mode) and info.st_size <= 8 << 20 and len(texts) < 500:
                        with open(path, "rb") as handle:
                            texts.append(handle.read().decode("utf-8", "surrogateescape"))
                        if os.path.dirname(path) not in dirs and len(dirs) < 10:
                            dirs.append(os.path.dirname(path))
                except (OSError, ValueError):
                    pass

    for text in texts:   # it grows meanwhile
        if len(text) > 64 << 10:   # a program or data: it is searched, and what it names is not read
            continue
        for word in dict.fromkeys(_WORD.findall(text)):
            for name in (word, os.path.basename(word), word.replace(".", "/"), *_TOOL_FILES.get(word, ())):   # the second: "$HERE/common.sh"
                look(name)
    return texts


def led_variables(run, ctx):
    """The person's variables that lead into the starting files, which the [[teardown]] commands or what they start can read.
    This ajx points them at the workspace; one before #224 gave them to the attempt as they are."""
    if run.environment_profile:
        return []
    names, texts, given = [], None, ctx.get("check_env") or {}
    for name in ownvars.shell_leads_back(run.spec, ctx["workspace"], util.child_env(None, ctx.get("unset_env") or ())):
        if name in SHELLS_OWN or str(ctx["workspace"]) not in (given.get(name) or ""):   # else the trial sets it
            continue
        texts = texts or texts_of(ctx["workspace"], *(cmd["run"] for cmd in run.spec["teardown"]))
        reads = [re.compile(rf"(?:^|\W){re.escape(name)}(?:\W|\Z)", re.A), *(says for var, says in _TOOL_READS if var.match(name))]
        if any(it.search(text) for it in reads for text in texts):
            names.append(name)
    return names


def older_shell(state):
    """Why the cleanup of an older ajx's attempt is not confirmed though its commands ended well; "" when nothing speaks against it."""
    names = ", ".join(state.get("shell_unsure") or ())
    return names and (
        f"an older ajx made this attempt and let its commands use {names} as your shell has it, with a path into your own project. Now that path leads to the "
        "workspace, so ajx cannot tell whether the cleanup found what the attempt had made. Look for it yourself (`docker compose ls` names projects; "
        "one that you started can have the same name), remove what is the attempt's, and then repeat this with --cleaned-by-hand")


def missed_by_container(run, check, ctx):
    """The check's answer depends on a container that the worker started and that cannot be asked truly any more. Two cases: a
    script of this check speaks of compose, which looks for another project in the saved folder; or the workspace was copied
    to another disk, and the container keeps the folder that is gone."""
    home = run.state["paths"]["workspace"]
    env = util.child_env(ctx.get("check_env"), ctx.get("unset_env") or ())
    docker = compose_left.docker_in(env)
    if not docker:
        return False
    text = check.get("run")
    if text and any(compose_left.SAYS_COMPOSE.search(t) for t in texts_of(ctx["workspace"], text)):
        own, others = compose_left.of_home(compose_left.ask(docker, env, *compose_left.CONTAINERS)[0], [home])
        if own or others:
            return True
    try:
        if os.stat(os.path.dirname(home)).st_dev == os.stat(ctx["workspace"]).st_dev:
            return False
    except OSError:
        return False
    ids = compose_left.ask(docker, env, "ps", "-aq")[0]
    # One can go meanwhile: then docker answers for the others and fails.
    mounts = ids and compose_left.ask(docker, env, "inspect", "--format", "{{range .Mounts}}{{println .Source}}{{end}}", *ids)[0]
    return any(_inside(source.removeprefix("/host_mnt"), home) for source in mounts)
