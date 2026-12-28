"""One Cargo build folder for all projects (CARGO_TARGET_DIR, or target-dir in the person's Cargo settings). Cargo looks at the
times of the sources there, not at which folder they are in: after one attempt's build it tells the next "Finished", and that
one's tests are the other's. ajx changes nothing, for a folder of its own costs the warm cache: it tells before the start.
(Go: internal/spec/cargo_folder.go.)"""
import os
import tomllib
from pathlib import Path

from . import spec as specmod


def warnings(spec, plan):
    """For validate, doctor and a run before its worker starts.
    shortcut: not for a cell with an environment profile, which gets no variable and no Cargo settings of the person's, nor for
    a --target-dir in a command, nor for settings in a folder above trial.workspace_root."""
    fixture = spec["task"].get("fixture_dir")
    for cell, _ in plan if fixture else ():
        if specmod.environment_for(spec, cell) is not None:
            continue
        env = {**os.environ, **{name: str(value) for name, value in {**(spec.get("env") or {}), **(cell.get("env") or {})}.items()}}
        folder, said_by, name = _folder(os.path.realpath(fixture), env)
        if folder and _has_crate(fixture):
            return [f"Cargo puts what it builds into {folder} ({said_by}), one folder for every copy of your project, so an attempt can get what another one, or you, built there: "
                    f'wrong work can pass, and right work can fail. Give each attempt its own: write {name} = "target" under [env] in trial.toml, and target/ in .gitignore. Each then builds everything anew']
    return []


def _folder(fixture, env):
    """The folder outside the workspace where Cargo keeps what it knows of its builds, what says so, and the variable that wins
    over that; "" for one in the workspace. build-dir is where that is; without it, target-dir."""
    home = env.get("CARGO_HOME") or f"{env.get('HOME', '')}/.cargo"
    files = [f"{folder}/{name}" for folder in (f"{fixture}/.cargo", home) for name in ("config", "config.toml")]   # the first one wins
    for key, *variables in (("build-dir", "CARGO_BUILD_BUILD_DIR"), ("target-dir", "CARGO_TARGET_DIR", "CARGO_BUILD_TARGET_DIR")):
        for variable in variables:
            if env.get(variable):
                return _outside_copy(env[variable], fixture, fixture), variable, variables[0]
        for file in files:
            try:
                with open(file, "rb") as handle:
                    value = (tomllib.load(handle).get("build") or {}).get(key)
            except (OSError, ValueError, AttributeError, RecursionError):
                continue
            if value and isinstance(value, str):
                return _outside_copy(value, os.path.dirname(os.path.dirname(file)), fixture), f"{key} in {file}", variables[0]
    return "", "", ""


def _outside_copy(value, base, fixture):
    """The folder that value names when each copy of the project has the same one."""
    if "{workspace-" in value:   # Cargo's word for the project's own place
        return ""
    value = os.path.normpath(os.path.join(base, value))
    # A variable that leads there leads into the workspace (ownvars); of a full path in a file waysback tells.
    return "" if specmod._inside(os.path.realpath(value), fixture) else value


def _has_crate(fixture):
    """Whether the starting files hold a Cargo project, not deeper than three folders."""
    return any("/node_modules/" not in str(path)[len(fixture):] for at in ("Cargo.toml", "*/Cargo.toml", "*/*/Cargo.toml", "*/*/*/Cargo.toml") for path in Path(fixture).glob(at))
