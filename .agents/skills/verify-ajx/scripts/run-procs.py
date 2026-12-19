#!/usr/bin/env python3
"""List the live processes of one verify-ajx run, one "PID<TAB>COMMAND" per line.

Used by `verify-ajx doctor` and `verify-ajx cleanup`. A process belongs to the
run when its current folder is inside the run folder, or the run folder's path
is in its command line, or it descends from such a process. The caller and its
own ancestors and children are left out.
"""
import os
import re
import subprocess
import sys


def main():
    run = os.path.realpath(sys.argv[1])
    rows = {}
    listing = subprocess.run(["ps", "-axo", "pid=,ppid=,command="], capture_output=True, text=True).stdout
    for line in listing.splitlines():
        parts = line.split(None, 2)
        if len(parts) == 3 and parts[0].isdigit() and parts[1].isdigit():
            rows[int(parts[0])] = (int(parts[1]), parts[2])

    cwds = {}
    if os.path.isdir("/proc/self"):
        for pid in rows:
            try:
                cwds[pid] = os.readlink("/proc/%d/cwd" % pid)
            except OSError:
                pass
    else:  # macOS and the BSDs
        pid = None
        out = subprocess.run(["lsof", "-a", "-d", "cwd", "-Fpn"], capture_output=True, text=True).stdout
        for line in out.splitlines():
            if line.startswith("p"):
                pid = int(line[1:])
            elif line.startswith("n") and pid is not None:
                cwds[pid] = line[1:]

    def inside(path):
        if path.endswith(" (deleted)"):
            path = path[: -len(" (deleted)")]
        return path == run or path.startswith(run + "/")

    children = {}
    for pid, (ppid, _) in rows.items():
        children.setdefault(ppid, []).append(pid)

    def descendants(pid, into):
        for child in children.get(pid, []):
            if child not in into:
                into.add(child)
                descendants(child, into)

    # Left out: this script, the helper that called it, their ancestors, and
    # the helper's other children (ps, lsof, pipes).
    skip = set()
    pid = os.getpid()
    while pid in rows and pid not in skip:
        skip.add(pid)
        pid = rows[pid][0]
    descendants(rows.get(os.getpid(), (0, ""))[0], skip)

    named = re.compile(re.escape(run) + r"(/|\s|$)")
    mine = set()
    for pid, (_, command) in rows.items():
        if pid in skip:
            continue
        if inside(cwds.get(pid, "")) or named.search(command):
            mine.add(pid)
    for pid in list(mine):
        descendants(pid, mine)
    for pid in sorted(mine - skip):
        print("%d\t%s" % (pid, rows[pid][1]))


if __name__ == "__main__":
    main()
