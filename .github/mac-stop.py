"""stop.py <name>=<tree>... : the same stop of a left worker with each build; which signals its processes get, and when."""
import json, os, shutil, signal, subprocess, sys, tempfile, time
LOG = '''import os, signal, sys, time
out = open(sys.argv[1], "a", buffering=1)
def say(*a): out.write("%.3f %d " % (time.time(), os.getpid()) + " ".join(map(str, a)) + "\\n")
say("born", "parent", os.getppid(), "group", os.getpgrp(), "session", os.getsid(0), "TERM is", signal.getsignal(signal.SIGTERM), "blocked", sorted(map(int, signal.pthread_sigmask(signal.SIG_BLOCK, []))))
for n in (1, 2, 3, 15, 30, 31, 14): 
    try: signal.signal(n, lambda s, f: say("signal", s, "parent", os.getppid()))
    except OSError: pass
while True: time.sleep(0.02)
'''
WORKERS = {
    "test": """date > t0; trap 'echo > asked; exit 1' TERM; (trap "" TERM; echo $$ > HERE/pid; while :; do sleep 0.1; done) & while :; do sleep 0.1; done""",
    "sleeper": """trap 'echo > asked; exit 1' TERM; echo $$ > HERE/pid; while :; do sleep 0.1; done""",
    "logger": """'PY' -I HERE/log.py HERE/signals & echo $$ > HERE/pid; trap 'echo > asked; exit 1' TERM; while :; do sleep 0.1; done""",
    "logger alone": """echo $$ > HERE/pid; exec 'PY' -I HERE/log.py HERE/signals""",
    "deaf logger": """(trap "" TERM; while :; do sleep 0.1; done) & echo $$ > HERE/pid; exec 'PY' -I HERE/log.py HERE/signals""",
}
def ps():
    text = subprocess.run(["ps", "-axo", "pid=,ppid=,pgid=,stat=,command="], capture_output=True, text=True).stdout
    return [line.split(None, 4) for line in text.splitlines()]
def one(name, tree, cli, kind, pause):
    d = os.path.realpath(tempfile.mkdtemp(prefix="stop")); at = lambda *p: os.path.join(d, *p)
    shutil.copytree(os.path.join(tree, "skills/ajx/examples/console-demo/plugins"), at("plugins")); os.makedirs(at("fixture")); os.makedirs(at("home"))
    open(at("log.py"), "w").write(LOG); open(at("task-prompt.md"), "w").write("x\n"); open(at("fixture/a"), "w").write("a\n")
    work = WORKERS[kind].replace("HERE", d).replace("PY", sys.executable).replace("> asked", "> " + at("asked")).replace("> t0", "> " + at("t0"))
    open(at("trial.toml"), "w").write(f"""[trial]
id = "t"
product = "p"
output_dir = "own"
workspace_root = "{d}/ws"
timeout_seconds = 60
[task]
prompt_file = "task-prompt.md"
fixture_dir = "fixture"
[reporter]
harness = "console-demo"
[adapters.sh1]
version = ["true"]
execute = ["/bin/sh", "-c", '''{work}''']
[[verify]]
name = "c"
run = "true"
[[cells]]
id = "a"
harness = "sh1"
""".replace("'''" + work + "'''", json.dumps(work)))
    argv = [os.path.join(tree, "ajx-built")] if cli == "go" else [sys.executable, "-I", os.path.join(tree, "skills/ajx/bin/ajx")]
    env = {"HOME": at("home"), "PATH": "/usr/bin:/bin:/usr/local/bin", "LANG": "C.UTF-8", "TMPDIR": tempfile.gettempdir(), "SHELL": "/bin/sh"}
    p = subprocess.Popen(argv + ["run", "trial.toml", "--no-synthesis"], cwd=d, env=env, stdout=open(at("out"), "w"), stderr=subprocess.STDOUT)
    for _ in range(600):
        if os.path.exists(at("pid")) and os.path.getsize(at("pid")): break
        time.sleep(0.02)
    p.kill(); p.wait(); time.sleep(pause)
    worker = int(open(at("pid")).read()); rows = ps(); group = next((r[2] for r in rows if int(r[0]) == worker), "?")
    mine = [r for r in rows if r[2] == group and group != "?"]
    print(f"## {name} {cli} {kind}, asked {pause} s after the kill: worker {worker} group {group}")
    for r in mine: print("     ", *[x[:70] for x in r])
    begun = time.time(); q = subprocess.Popen(argv + ["run", "trial.toml", "--end-left-worker"], cwd=d, env=env, stdout=subprocess.PIPE, stderr=subprocess.STDOUT, text=True)
    gone, asked = {}, None
    while time.time() < begun + 12 and (q.poll() is None or time.time() < begun + 2):
        for r in mine:
            if r[0] not in gone:
                try: os.kill(int(r[0]), 0)
                except OSError: gone[r[0]] = round(time.time() - begun, 2)
        if asked is None and os.path.exists(at("asked")): asked = round(time.time() - begun, 2)
        time.sleep(0.005)
    print("   trap ran after:", asked, "| ended after:", gone, "| ajx:", q.stdout.read().strip()[:110])
    if os.path.exists(at("signals")):
        for line in open(at("signals")): t, rest = line.split(" ", 1); print("    log %+.3f" % (float(t) - begun), rest.strip())
    for r in mine:
        if int(r[0]) == worker or "sleep" in r[4]:
            try: os.kill(int(r[0]), 9)
            except OSError: pass
    shutil.rmtree(d, ignore_errors=True); sys.stdout.flush()
    return name, cli, kind, pause, asked is not None or "alone" in kind or "deaf" in kind
if __name__ == "__main__":
    got = [one(n, os.path.abspath(tree), cli, kind, pause) for kind in WORKERS for pause in (0, 3) for n, tree in (a.split("=") for a in sys.argv[1:]) for cli in ("go", "py")]
    print("\nSUMMARY trap ran"); [print("  ", *g) for g in got]
