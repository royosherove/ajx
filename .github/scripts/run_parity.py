"""Run the parity tests of internal/parity in several processes side by side.

Each process is the same test binary with a part of the tests. It has a home
folder, stand-in programs, signals and a temporary folder of its own, so tests
that share those within one process never meet another part's.
Fails when a test failed, or when a listed test did not say how it ended.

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
ENDED = re.compile(r"^--- (PASS|FAIL|SKIP): (\S+) \(([0-9.]+)s\)$", re.M)


def run(binary, folder, parts, timeout, cwd):
    """Run every test the binary lists; return the exit code."""
    env = {**os.environ, "AJX_PARITY": "1"}
    listed = subprocess.run([binary, "-test.list", "Parity"], cwd=cwd, env=env, stdout=subprocess.PIPE, text=True, check=True)
    names = [line for line in listed.stdout.splitlines() if line.startswith("Test")]
    if not names:
        print("parity: the test binary lists no test")
        return 1
    started, running = time.monotonic(), []
    for part in range(min(parts, len(names))):
        temporary = Path(folder, f"tmp-{part + 1}")
        temporary.mkdir()
        log = open(Path(folder, f"part-{part + 1}.log"), "w+", encoding="utf-8", errors="replace")
        pattern = "^(" + "|".join(names[part::parts]) + ")$"
        running.append((log, subprocess.Popen(
            [binary, "-test.run", pattern, "-test.v", "-test.count=1", f"-test.timeout={timeout}"],
            cwd=cwd, env={**env, "TMPDIR": str(temporary)}, stdout=log, stderr=subprocess.STDOUT)))
    failed, ended = False, []
    for part, (log, process) in enumerate(running, 1):
        code = process.wait()
        failed |= code != 0
        log.seek(0)
        text = log.read()
        log.close()
        ended += ENDED.findall(text)
        print(f"=== part {part} of {len(running)}: exit code {code}\n{text}", flush=True)
    print("slowest: " + ", ".join(f"{name} {seconds}s" for _, name, seconds in sorted(ended, key=lambda e: -float(e[2]))[:5]))
    print(f"parity: {len(names)} tests listed, {len(ended)} ended, in {len(running)} parts and {time.monotonic() - started:.0f} s")
    for result, name, _ in ended:
        if result == "FAIL":
            print(f"FAILED: {name}")
    if sorted(names) != sorted(name for _, name, _ in ended):
        print("NOT ENDED: " + ", ".join(sorted(set(names) - {name for _, name, _ in ended})))
        failed = True
    return int(failed)


def main():
    parser = argparse.ArgumentParser(description=__doc__.splitlines()[0])
    parser.add_argument("--parts", type=int, default=4)
    parser.add_argument("--timeout", default="25m", help="go test's limit for each part")
    args = parser.parse_args()
    if args.parts < 1:
        parser.error("--parts must be at least 1")
    with tempfile.TemporaryDirectory(prefix="ajx-parity-parts-") as folder:
        binary = str(Path(folder, "parity.test"))
        subprocess.run(["go", "test", "-c", "-o", binary, "."], cwd=PACKAGE, check=True)
        return run(binary, folder, args.parts, args.timeout, PACKAGE)


if __name__ == "__main__":
    sys.exit(main())
