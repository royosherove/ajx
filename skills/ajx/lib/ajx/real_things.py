"""What leads a trial's commands to real things outside the workspace: a copied Terraform state, KUBECONFIG. ajx runs them as the
person and does not prevent it, it tells before the start. The list is assets/real-things.json; the Go CLI does the same (realthings.go)."""

import json
import os
import re

from . import ownvars, root_inside, spec as specmod, waysback
from .owncopy import small_text
from .util import SKILL_ROOT, env_name_matches

LIST = json.loads((SKILL_ROOT / "assets" / "real-things.json").read_text(encoding="utf-8"))


def _has(pattern, text):
    return re.search(pattern, text, re.A) is not None


def real_things(spec, plan):
    """The one warning about it for the planned attempts, none for nothing.
    shortcut: DATABASE_URL that only source code reads, a .env among the starting files and a state above 8 MB are not seen."""
    fixture, names, files, variables = spec["task"].get("fixture_dir"), [], [], []
    setup = "".join(f"{cmd.get('run') or ''}\n" for cmd in spec["setup"])

    def seen(path, rel):
        if _has(LIST["skip"], rel):
            return
        names.append(rel)
        settled = _has(r"(?m)(?:^|[;&|])[ \t]*rm[ \t](?:[^;&|\n]*[ \t])?[\"']?(?:\./)?(?:" + re.escape(rel) + r"\*?|" + re.escape(rel.removesuffix("/terraform.tfstate")) + r"/?)[\"']?(?:[\s;&|]|$)", setup) \
            or rel.endswith(".tf") and "override.tf" in setup and "backend" in setup
        files.extend(f"{rel} ({f['what']})" for f in LIST["files"] if _has(f["name"], rel) and not settled and _has(f["holds"], small_text(path)))
    if fixture and any(root_inside.starts_here(spec, specmod.environment_for(spec, cell)) for cell, _ in plan):
        look = waysback._WaysBack(fixture, os.path.realpath(fixture), False, specmod.fixture_leaves_out(spec), "")
        look.seen = seen
        look.walk()
    for cell, _ in plan:
        profile, text = specmod.environment_for(spec, cell), ""
        for cmd in (*spec["setup"], *spec["preflight"], *spec["verify"], *spec["teardown"]):
            if (run := cmd.get("run") or "") and (not profile or cmd.get("location") == "host"):
                text += "\n".join([run, *(waysback.LINE_COMMENT.sub(r"\1", small_text(f)) for f in waysback._files_run(os.path.realpath(fixture or "."), run)), ""])
        if not profile and specmod.runner_type(spec, cell) == "local":   # the worker has the person's variables too
            text += f"{spec['task']['prompt_text']} {spec.get('adapters')}"
        if not text.strip():
            continue
        auth = specmod.auth_for(spec, cell)
        own, led = specmod.worker_env(spec, cell, auth), ownvars.shell_leads_back(spec, "/workspace", os.environ)
        for name, value in sorted(os.environ.items()):
            for v in LIST["variables"] if value and name not in own and not env_name_matches(name, auth.unset()) else ():
                if (re.fullmatch(v["name"], name, re.A) and _has(v["leads"], value) and not _has(v["harmless"], value) and (v.get("copy_leads") or name not in led)
                        and (files or not v.get("beside_files")) and (_has(rf"(?i)\b(?:{v['words']})\b", text) or any(_has(v["files"], rel) for rel in names))):
                    variables.append(name)
    if not files and not variables:
        return []
    cures = ["start from files without them"] if files else []
    if len(files) > 3:
        files[3:] = [f"{len(files) - 3} more files"]
    if variables:
        named = ", ".join(dict.fromkeys(variables))
        files.append(f"{named} of your shell")
        cures.append(f"set {named} under [env] to something you can lose")
    return [f"commands in the workspace can reach real things outside it through {', '.join(files)}: what they change or delete there is changed for real, "
            f"and ajx does not stop them. To avoid that, {', and '.join(cures)}"]
