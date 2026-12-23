"""Run the parity tests of internal/parity in several `go test` processes side by side.

Each process gets a part of the tests. It has a home folder, stand-in programs,
signals and a temporary folder of its own, so tests that share those within one
process never meet another part's.
Fails when a part failed, or when a listed test did not say how it ended.

    python3 -I .github/scripts/run_parity.py [--parts 4] [--timeout 25m]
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
ENDED = re.compile(r"--- (PASS|FAIL|SKIP): ([^\s/]+) \(([0-9.]+)s\)$", re.M)  # no "/": subtests belong to their test


def run(folder, parts, timeout, go="go", cwd=PACKAGE):
    """Run every test the package lists; return the exit code."""
    env = {**os.environ, "AJX_PARITY": "1"}
    listed = subprocess.run([go, "test", "-list", "Parity", "-timeout", "5m", "."], cwd=cwd, env=env, stdout=subprocess.PIPE, text=True, errors="replace")
    names = re.findall(r"^(?:Test|Fuzz|Example)\w*$", listed.stdout, re.M)
    if listed.returncode or not names:
        print(f"parity: could not list the tests (exit code {listed.returncode})\n{listed.stdout}")
        return 1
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
    return int(bool(failed or missing))


def main():
    parser = argparse.ArgumentParser(description=__doc__.splitlines()[0])
    parser.add_argument("--parts", type=int, default=4)
    parser.add_argument("--timeout", default="25m", help="go test's limit for each part")
    args = parser.parse_args()
    if args.parts < 1:
        parser.error("--parts must be at least 1")
    with tempfile.TemporaryDirectory(prefix="ajx-parity-parts-") as folder:
        return run(folder, args.parts, args.timeout)


if __name__ == "__main__":
    sys.exit(main())
