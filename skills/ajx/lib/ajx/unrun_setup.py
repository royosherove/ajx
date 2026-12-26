"""A [[setup]] can take out of the workspace what leads to the person's own servers or data. An attempt that ended before that
setup is cleaned up all the same, and its [[teardown]] would then work on the person's. (Go: internal/spec/unrun_setup.go.)"""
import os
import re

from . import local_things, spec as specmod, waysback
from .owncopy import servers_in, small_text, working_in
from .real_things import LIST, _has, _removed, _settled

# A command that runs Terraform, or a runner of scripts, whose text is not looked at.
_TERRAFORM = re.compile(r"terraform|tofu|terragrunt|\b(?:tf|npm|pnpm|yarn|bun|just|task|mise|rake)\b", re.I | re.A)


def before_teardown(spec, workspace, token, done):
    """Does in the workspace what a [[setup]] of the trial says and has not done yet: it removes the copied note of a server that
    runs, an MLflow store, a Terraform state, a .env file, and gives a Supabase stack another name. done: the commands of
    [[setup]] that ended well. Returns what it did, and a function that says why a [[teardown]] command must not run all
    the same, "" when it may."""
    fixture, stays, backend, said, took = spec["task"].get("fixture_dir"), [], [], [], []
    every = "".join(f"{cmd.get('run') or ''}\n" for cmd in spec["setup"])
    left = "".join(f"{line}\n" for cmd in spec["setup"] if cmd.get("run") not in done
                   for line in (cmd.get("run") or "").split("\n") if not _has(r"\b(?:cd|pushd)\b", line))
    root = os.path.realpath(workspace)

    def hold(run):
        why = stays[-1] if stays else ""
        if not why and backend and _TERRAFORM.search("\n".join([run, *map(small_text, waysback._files_run(root, run))])):
            why = backend[-1]
        return why and f"ajx did not run this command: {why}"
    if not fixture or "project_id" not in every and not _has(r"\brm\b", left) and "backend" not in left:
        return said, hold
    look = waysback._WaysBack(fixture, root, True, lambda folder, names: (), "")
    its = working_in(root)
    working = {pid: one for pid, one in working_in(look.fixture).items() if pid not in its}

    def failed(rel):
        stays.append(f"{rel} in {root} still leads to your own servers or data. Its [[setup]] had not run, and ajx could not do it. Do that there yourself, then repeat the cleanup")

    def seen(path, rel):
        text, yours = small_text(path), small_text(os.path.join(look.fixture, rel))
        if local_things._STACK.search(rel):
            own = local_things.supabase_id(text)
            if own and own == local_things.supabase_id(yours) and not own.startswith("env(") and local_things.settled(every, rel, own):
                try:
                    with open(path, "w", encoding="utf-8", errors="surrogateescape", newline="") as handle:
                        handle.write(re.sub(r"""(project_id["']?[ \t]*[=:][ \t]*["']?)""" + re.escape(own) + r"""(?=["'])""", lambda m: f"{m[1]}ajx-{token}", text))
                    said.append(f"{rel} in the workspace had your own project_id. Before the cleanup ajx wrote ajx-{token} there, so that no command reaches your own stack")
                except OSError:
                    failed(rel)
            return
        same = text != "" and text == yours
        real = same and not _has(LIST["skip"], rel) and any(_has(f["name"], rel) and _has(f["holds"], text) for f in LIST["files"])
        if not _removed(left, rel):
            if real and _settled(left, rel) and not _has_override(os.path.dirname(path)):
                backend.append(f"the [[setup]] that writes another backend beside {rel} had not run, so this could work on your real things. Run that [[setup]] command in {root} yourself, then repeat the cleanup")
            return
        leads = real or same and _has(LIST["dotenv"], rel) or servers_in(path, rel, working) > 0
        if not leads and b"artifact_location" in (store := waysback._database_head(path)):
            place = look.artifacts(store + os.fsencode(small_text(f"{path}-wal")))
            leads = place != "" and not specmod._inside(os.path.realpath(place), root)
        if leads:
            try:
                os.remove(path)
                took.append(rel)
            except OSError:
                failed(rel)
    look.seen = seen
    look.walk()
    if took:
        said.append(f"the [[setup]] that removes {waysback._some_of(took)} had not run. ajx removed that from the workspace before the cleanup, because it leads to your own servers or data")
    return said, hold


def _has_override(folder):
    """A file in folder gives Terraform another backend."""
    return any(_has(r"^\w*override\.(?:tf|tofu)\Z", name) and "backend" in small_text(os.path.join(folder, name)) for name in os.listdir(folder))
