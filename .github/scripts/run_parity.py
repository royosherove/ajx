"""Run the parity tests of internal/parity in several `go test` processes side by side.

Each process gets a part of the tests. It has a home folder, stand-in programs,
signals and a temporary folder of its own, so tests that share those within one
process never meet another part's.
Fails when a part failed, or when a listed test did not say how it ended.
A temporary folder that cannot be removed, and a process of the tests that
still runs, are printed: they do not change the result.

    python3 -I .github/scripts/run_parity.py [--share 1/2] [--parts 4] [--timeout 60m]

With --share 1/2 only the first, the third, the fifth test and so on, with 2/2
the others. CI gives each share a machine of its own.
"""
import argparse
import os
from pathlib import Path
import re
import subprocess
import sys
import tempfile
import time

PACKAGE = Path(__file__).resolve().parents[2] / "internal" / "parity"
TOKEN = re.compile(r"\b[0-9a-f]{64}\b")  # what the process that guards a worker is asked with
ENDED = re.compile(r"--- (PASS|FAIL|SKIP): ([^\s/]+) \(([0-9.]+)s\)$", re.M)  # no "/": subtests belong to their test


def run(folder, parts, timeout, go="go", cwd=PACKAGE, share=(1, 1)):
    """Run every test of the share, of all that the package lists; return the exit code."""
    env = {**os.environ, "AJX_PARITY": "1"}
    listed = subprocess.run([go, "test", "-list", "Parity", "-timeout", "5m", "."], cwd=cwd, env=env, stdout=subprocess.PIPE, text=True, errors="replace")
    names = re.findall(r"^(?:Test|Fuzz|Example)\w*$", listed.stdout, re.M)
    if listed.returncode or not names:
        print(f"parity: could not list the tests (exit code {listed.returncode})\n{listed.stdout}")
        return 1
    package, names = len(names), names[share[0] - 1::share[1]]
    print(f"share {share[0]} of {share[1]}: {len(names)} of the package's {package} tests")
    started, running = time.monotonic(), []
    for part in range(min(parts, len(names))):
        temporary = Path(folder, f"tmp-{part + 1}")
        temporary.mkdir()
        log = open(Path(folder, f"part-{part + 1}.log"), "w+", encoding="utf-8", errors="replace")
        pattern = "^(" + "|".join(names[part::parts]) + ")$"
        running.append((log, subprocess.Popen(
            [go, "test", "-run", pattern, "-count=1", "-v", "-timeout", timeout, "."],
            cwd=cwd, env={**env, "TMPDIR": str(temporary)}, stdout=log, stderr=subprocess.STDOUT)))
    ended = []
    try:
        for _, process in running:
            process.wait()
    finally:  # also after Ctrl-C: how far each part came
        for part, (log, process) in enumerate(running, 1):
            log.seek(0)
            text = log.read()
            log.close()
            ended += ENDED.findall(text)
            print(f"=== part {part} of {len(running)}: exit code {process.returncode}\n{text}", flush=True)
    print("slowest: " + ", ".join(f"{name} {seconds}s" for _, name, seconds in sorted(ended, key=lambda e: -float(e[2]))[:5]))
    print(f"parity: {len(names)} tests listed, {len(ended)} ended, in {len(running)} parts and {time.monotonic() - started:.0f} s")
    for result, name, _ in ended:
        if result == "FAIL":
            print(f"FAILED: {name}")
    failed = [f"part {part} (exit code {process.returncode})" for part, (_, process) in enumerate(running, 1) if process.returncode]
    if failed:
        print("FAILED: " + ", ".join(failed) + "; its output above says why")
    missing = sorted(set(names) - {name for _, name, _ in ended})
    if missing:
        print("NOT ENDED: " + ", ".join(missing))
    return int(bool(failed or missing or any(result == "FAIL" for result, _, _ in ended)))


def users(folder):
    """The processes that work in the folder, or name it in their command or environment (searched, not printed);
    None where there is no /proc to ask."""
    proc, found, real = Path("/proc"), [], os.path.realpath(folder)
    if not Path(proc, "self", "cmdline").exists():
        return None
    for process in sorted((p for p in proc.iterdir() if p.name.isdigit() and int(p.name) != os.getpid()), key=lambda p: int(p.name)):
        try:
            command = (process / "cmdline").read_bytes()
            if (os.fsencode(folder) in command or Path(os.readlink(process / "cwd")).is_relative_to(real)
                    or os.fsencode(folder) in (process / "environ").read_bytes()):
                words = " ".join(command.replace(bytes(1), b" ").decode(errors="replace").split())
                found.append(f"{process.name}: {TOKEN.sub('<token>', words)[:500]}")
        except OSError:  # it has ended, or belongs to someone else
            continue
    return found


def tidy(temporary):
    """Remove the folder and say what stays: the tests alone decide the result."""
    folder = temporary.name
    running = users(folder)
    if running:
        print("STILL RUNS after its test, with this run's temporary folder:" + "".join(f"\n  {line}" for line in running), flush=True)
    temporary.cleanup()
    if not os.path.lexists(folder):
        return
    left = sorted(os.path.join(top, name) for top, folders, files in os.walk(folder) for name in folders + files)
    print(f"NOT REMOVED: {folder}, with {len(left)} files and folders in it when looked at"
          + "".join(f"\n  {os.fsencode(path).decode(errors='replace')}" for path in left[:20]))
    writers = users(folder)
    print("who may write there:" + (" not known, there is no /proc here" if writers is None else
                                    "".join(f"\n  {line}" for line in writers) or " no process was found that names it"), flush=True)


def main():
    parser = argparse.ArgumentParser(description=__doc__.splitlines()[0])
    parser.add_argument("--parts", type=int, default=4)
    parser.add_argument("--timeout", default="60m", help="go test's limit for each part")
    parser.add_argument("--share", default="1/1", help="which share of the tests, of how many: 1/2")
    args = parser.parse_args()
    if args.parts < 1:
        parser.error("--parts must be at least 1")
    share = tuple(int(number) for number in args.share.split("/")) if re.fullmatch(r"[0-9]+/[0-9]+", args.share) else (0, 0)
    if not 1 <= share[0] <= share[1]:
        parser.error("--share must be like 1/2, from 1/2 to 2/2")
    temporary = tempfile.TemporaryDirectory(prefix="ajx-parity-parts-", ignore_cleanup_errors=True)
    try:
        return run(temporary.name, args.parts, args.timeout, share=share)
    finally:
        try:
            tidy(temporary)
        except (OSError, ValueError) as exc:
            print(f"could not look at what is left in {temporary.name}: {exc}")


if __name__ == "__main__":
    sys.exit(main())
