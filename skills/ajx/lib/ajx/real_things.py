"""What leads a trial's commands to real things outside the workspace: a copied Terraform state, KUBECONFIG. ajx runs them as the
person and does not prevent it, it tells before the start, by name and never by value. The list is assets/real-things.json; the
Go CLI does the same (realthings.go)."""

import json
import os
import re

from . import asks, ownvars, root_inside, spec as specmod, waysback
from .owncopy import small_text
from .util import SKILL_ROOT, env_name_matches

LIST = json.loads((SKILL_ROOT / "assets" / "real-things.json").read_text(encoding="utf-8"))


def _has(pattern, text):
    return re.search(pattern, text, re.A) is not None


def _settled(setup, rel):
    """Whether setup removes the file rel or a folder that it is in, or writes a backend's override beside it."""
    return _removed(setup, rel) or (
        _has(r"\.(?:tf|tofu)(?:\.json)?\Z", rel) and "backend" in setup
        and _has(r">[ \t]*[\"']?(?:\./)?" + re.escape(rel[:rel.rfind("/") + 1]) + r"\w*override\.(?:tf|tofu)\b", setup))


def _removed(setup, rel):
    """Whether setup removes the file rel or a folder that it is in."""
    if rel.partition("/")[0] not in setup:   # most files: no pattern is made for them
        return False
    parts = re.escape(rel).replace("/", "(?:/") + r"\*?" + ")?" * rel.count("/") + "/?"
    return _has(r"(?m)(?:^|[;&|])[ \t]*rm[ \t](?:[^;&|\n]*[ \t])?[\"']?(?:\./)?" + parts + r"[\"']?(?:[\s;&|]|$)", setup)


def real_things(spec, plan):
    """The one warning about it for the planned attempts, none for nothing. shortcut: a database on this
    machine that only source code reads and a file above 8 MB are not seen; a [[setup]] with cd settles nothing."""
    fixture, names, files = spec["task"].get("fixture_dir"), [], []
    given, named, in_shell = [], {}, []   # what a .env gives (file, variable, value); the files that count, with their variables; the shell's variables
    setup = "".join(f"{run}\n" for cmd in spec["setup"] if not waysback.OTHER_FOLDER.search(run := cmd.get("run") or ""))

    def seen(path, rel):
        if not _has(LIST["skip"], rel):
            names.append(rel)
            if _has(LIST["dotenv"], rel) and not _settled(setup, rel):
                given.extend((rel, *found) for found in re.findall(LIST["assignment"], small_text(path), re.A))
            files.extend(f"{rel} ({f['what']})" for f in LIST["files"] if _has(f["name"], rel) and _has(f["holds"], small_text(path)) and not _settled(setup, rel))
    if fixture and any(root_inside.starts_here(spec, specmod.environment_for(spec, cell)) for cell, _ in plan):
        look = waysback._WaysBack(fixture, os.path.realpath(fixture), False, specmod.fixture_leaves_out(spec), "")
        look.seen = seen
        look.walk()
    for cell, _ in plan:
        profile, text = specmod.environment_for(spec, cell), ""
        for cmd in (*spec["setup"], *spec["preflight"], *spec["verify"], *spec["teardown"]):
            if (run := cmd.get("run") or "") and (not profile or cmd.get("location") == "host"):
                text += "\n".join([run, *(waysback.LINE_COMMENT.sub(r"\1", small_text(f)) for f in waysback._files_run(os.path.realpath(fixture or "."), run)), ""])
        kind, conf = specmod.runner_type(spec, cell), cell.get("runner") or spec.get("runner")
        if not profile and (kind == "local" or kind == "wrapper" and not _has(r"\b(?:ssh|sudo|su|doas|docker|podman)\b", str(conf))):   # the worker has the person's variables too
            text += " ".join([spec["task"]["prompt_text"], *map(str, ((spec.get("adapters") or {}).get(cell["harness"]) or {}).get("execute") or ())])
        auth = specmod.auth_for(spec, cell)
        own = specmod.worker_env(spec, cell, auth)
        led = ownvars.shell_leads_back(spec, "/workspace", os.environ)
        shell = [("", *item) for item in sorted(os.environ.items()) if text.strip() and not env_name_matches(item[0], auth.unset())]
        for file, name, value in (*given, *shell):
            for v in LIST["variables"] if value and name not in own else ():
                if not _has(v["name"], name) or not _has(v["leads"], value) or _has(v["harmless"], value):
                    continue
                host = re.search(v["remote"], value, re.A)
                elsewhere = host is not None and not _has(LIST["here"], host[1])   # then no tool has to be in play
                if file and elsewhere:
                    named.setdefault(file, {})[name] = True
                elif not file and (v.get("copy_leads") or name not in led) and (files or not v.get("beside_files")) and (
                        elsewhere or _has(v["words"], text) or any(_has(v["files"], rel) for rel in names)):
                    in_shell.append(name)
    cures = ["start from files without them (or override a backend in a first [[setup]] of its own)"] if files else []
    files += [f"{file} ({', '.join(sorted(named[file]))})" for file in sorted(named)]
    if len(files) > 3:
        files[3:] = [f"{len(files) - 3} more files"]
    if in_shell:
        files.append(f"{', '.join(dict.fromkeys(in_shell))} of your shell")
    if variables := sorted({*in_shell, *(name for of in named.values() for name in of)}):
        cures.append(f"set {', '.join(variables)} under [env] to something you can lose" + (" (most .env loaders keep that one; else start without the file)" if named else ""))
    return [asks.first(f"commands in the workspace can reach real things outside it through {', '.join(files)}: what they change or delete there is changed for real, "
            f"and ajx does not stop them. To avoid that, {', and '.join(cures)}")] if files else []
