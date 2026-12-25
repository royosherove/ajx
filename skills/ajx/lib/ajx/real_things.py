"""What leads a trial's commands to real things outside the workspace: a copied Terraform state, KUBECONFIG. ajx runs them as the
person and does not prevent it, it tells before the start, by name and never by value. The list is assets/real-things.json; the
Go CLI does the same (realthings.go)."""

import json
import os
import re

from . import ownvars, root_inside, spec as specmod, waysback
from .owncopy import small_text
from .util import SKILL_ROOT, env_name_matches

LIST = json.loads((SKILL_ROOT / "assets" / "real-things.json").read_text(encoding="utf-8"))


def _has(pattern, text):
    return re.search(pattern, text, re.A) is not None


def _settled(setup, rel):
    """Whether setup removes the file rel or a folder that it is in, or writes a backend's override beside it."""
    parts = re.escape(rel).replace("/", "(?:/") + r"\*?" + ")?" * rel.count("/") + "/?"
    return _has(r"(?m)(?:^|[;&|])[ \t]*rm[ \t](?:[^;&|\n]*[ \t])?[\"']?(?:\./)?" + parts + r"[\"']?(?:[\s;&|]|$)", setup) or (
        not rel.endswith(".tfstate") and "backend" in setup
        and _has(r">[ \t]*[\"']?(?:\./)?" + re.escape(rel[:rel.rfind("/") + 1]) + r"\w*override\.(?:tf|tofu)\b", setup))


def real_things(spec, plan):
    """The one warning about it for the planned attempts, none for nothing. shortcut: DATABASE_URL that only source code
    reads, a .env and a state above 8 MB are not seen; a [[setup]] with cd settles nothing."""
    fixture, names, files, variables = spec["task"].get("fixture_dir"), [], [], []
    setup = "".join(f"{run}\n" for cmd in spec["setup"] if not _has(r"\b(?:cd|pushd)\b", run := cmd.get("run") or ""))

    def seen(path, rel):
        if not _has(LIST["skip"], rel):
            names.append(rel)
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
        if not text.strip():
            continue
        auth = specmod.auth_for(spec, cell)
        own, led = specmod.worker_env(spec, cell, auth), ownvars.shell_leads_back(spec, "/workspace", os.environ)
        for name, value in sorted(os.environ.items()):
            for v in LIST["variables"] if value and name not in own and not env_name_matches(name, auth.unset()) else ():
                if (_has(v["name"], name) and _has(v["leads"], value) and not _has(v["harmless"], value) and (v.get("copy_leads") or name not in led)
                        and (files or not v.get("beside_files")) and (_has(v["words"], text) or any(_has(v["files"], rel) for rel in names))):
                    variables.append(name)
    cures = ["start from files without them (or override a backend in a [[setup]])"] if files else []
    if len(files) > 3:
        files[3:] = [f"{len(files) - 3} more files"]
    if named := ", ".join(dict.fromkeys(variables)):
        files.append(f"{named} of your shell")
        cures.append(f"set {named} under [env] to something you can lose")
    return [f"commands in the workspace can reach real things outside it through {', '.join(files)}: what they change or delete there is changed for real, "
            f"and ajx does not stop them. To avoid that, {', and '.join(cures)}"] if files else []
