#!/usr/bin/env python3
"""List the live processes of one verify-ajx run, one "PID<TAB>COMMAND" per line.

Used by `verify-ajx doctor` and `verify-ajx cleanup`.

  run-procs.py RUN            processes this run started
  run-procs.py --guests RUN   processes the run did not start that sit in its scratch folder

The helper starts every process of a run with AJX_VERIFY_RUN=<run folder> in its
environment. A process was started by the run when it carries that mark, or
descends from one that does. Only those are ever signalled. A guest is any other
process whose current folder is inside the run's scratch folder, for example a
shell someone left there: it is reported, never signalled.
"""
import os
import subprocess
import sys

MARK = "AJX_VERIFY_RUN="


def main():
    args = sys.argv[1:]
    guests = args[:1] == ["--guests"]
    if guests:
        args = args[1:]
    if len(args) != 1:
        sys.exit("usage: run-procs.py [--guests] RUN")
    run = os.path.realpath(args[0])
    linux = os.path.isdir("/proc/self")

    # -ww: never cut a command line to the width of the terminal.
    rows = {}
    listing = subprocess.run(["ps", "-axww", "-o", "pid=,ppid=,command="], capture_output=True, text=True).stdout
    for line in listing.splitlines():
        parts = line.split(None, 2)
        if len(parts) == 3 and parts[0].isdigit() and parts[1].isdigit():
            rows[int(parts[0])] = (int(parts[1]), parts[2])

    marked, cwds = set(), {}
    if linux:
        wanted = (MARK + run).encode()
        for pid in rows:
            try:
                with open("/proc/%d/environ" % pid, "rb") as fh:
                    if wanted in fh.read().split(b"\0"):
                        marked.add(pid)
            except OSError:
                pass
            try:
                cwds[pid] = os.readlink("/proc/%d/cwd" % pid)
            except OSError:
                pass
    else:  # macOS and the BSDs: ps -E appends the environment to the command
        wanted = MARK + run
        out = subprocess.run(["ps", "-axEww", "-o", "pid=,command="], capture_output=True, text=True).stdout
        for line in out.splitlines():
            parts = line.split(None, 1)
            if len(parts) == 2 and parts[0].isdigit():
                at = parts[1].find(wanted)
                if at >= 0 and parts[1][at + len(wanted):at + len(wanted) + 1] in ("", " "):
                    marked.add(int(parts[0]))
        pid = None
        out = subprocess.run(["lsof", "-a", "-d", "cwd", "-Fpn"], capture_output=True, text=True).stdout
        for line in out.splitlines():
            if line.startswith("p"):
                pid = int(line[1:])
            elif line.startswith("n") and pid is not None:
                cwds[pid] = line[1:]

    children = {}
    for pid, (ppid, _) in rows.items():
        children.setdefault(ppid, []).append(pid)

    def descendants(pid, into):
        for child in children.get(pid, []):
            if child not in into:
                into.add(child)
                descendants(child, into)

    # Never listed: this script and its ancestors (the helper, the caller's shell).
    lineage = set()
    pid = os.getpid()
    while pid in rows and pid not in lineage:
        lineage.add(pid)
        pid = rows[pid][0]

    started = set(marked)
    for pid in marked:
        descendants(pid, started)
    started -= lineage

    if not guests:
        chosen = started
    else:
        # Also left out: what the caller started next to this script (ps, pipes).
        beside = set()
        descendants(rows.get(os.getpid(), (0, ""))[0], beside)
        scratch = run + "/scratch"
        chosen = set()
        for pid, cwd in cwds.items():
            if cwd.endswith(" (deleted)"):
                cwd = cwd[: -len(" (deleted)")]
            if (cwd == scratch or cwd.startswith(scratch + "/")) and pid in rows:
                chosen.add(pid)
        chosen -= started | lineage | beside

    try:
        for pid in sorted(chosen):
            print("%d\t%s" % (pid, rows[pid][1]))
        sys.stdout.flush()
    except BrokenPipeError:  # the reader had enough
        os.dup2(os.open(os.devnull, os.O_WRONLY), sys.stdout.fileno())


if __name__ == "__main__":
    main()
