"""Probe B: the list of the worker's processes against the truth. The probe signals nobody: what it starts ends
by itself. ajx signals its own process group only; every signal it sends is written down and checked."""
import collections, ctypes, glob, json, os, plistlib, shutil, socket, struct, subprocess, sys, threading, time
from concurrent.futures import ThreadPoolExecutor

root, repo, rounds, broken = sys.argv[1], sys.argv[2], int(sys.argv[3]), "broken" in sys.argv
MAC = sys.platform == "darwin"
os.makedirs(root)
if MAC:
    lib = ctypes.CDLL("/usr/lib/libproc.dylib")
    lib.proc_pidinfo.argtypes = [ctypes.c_int, ctypes.c_int, ctypes.c_uint64, ctypes.c_void_p, ctypes.c_int]


def number(pid):
    """The process's number that is never given twice; read here on its own, not by ajx's code."""
    if MAC:
        buf = ctypes.create_string_buffer(56)
        return struct.unpack_from("<Q", buf, 16)[0] if lib.proc_pidinfo(pid, 17, 1, buf, 56) == 56 else None
    try:
        return int(open(f"/proc/{pid}/stat").read().rpartition(")")[2].split()[19]) << 22 | pid
    except OSError:
        return None


# ---------------------------------------------------------------- ajx with a log of every list and every signal
def patch(path, pairs):
    text = open(path).read()
    for old, new in pairs:
        assert text.count(old) == 1, (path, text.count(old), old)
        text = text.replace(old, new)
    open(path, "w").write(text)


PY_LOG = '''def _log(**row):
    with open(LOGS + f"/{os.getpid()}.jsonl", "a") as f: f.write(json.dumps(row) + chr(10))


class WorkerStopError(RuntimeError):'''
GO_LOG = '''package util
import ("encoding/json"; "fmt"; "os"; "syscall"; "time")
var probeBegan time.Time
var probeQuick bool
func probeLog(row map[string]any) {
	f, err := os.OpenFile(fmt.Sprintf("LOGS/%d.jsonl", os.Getpid()), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if err == nil { data, _ := json.Marshal(row); f.Write(append(data, 10)); f.Close() }
}
func probeRows(rows []relative, members map[uint64]bool) [][]uint64 {
	out := [][]uint64{}
	for _, r := range rows { if members[r.id] && !r.ended { out = append(out, []uint64{uint64(r.pid), r.id, r.version, r.starter}) } }
	return out
}
func init() {
	sendSignal = func(to int, sig syscall.Signal) error { probeLog(map[string]any{"signal": to}); return syscall.Kill(to, sig) }
	if FOLLOW { guardMode = "follow" }
}
'''


def build(name, mutant=()):
    """A copy of the tree. `mutant`: the proof broken on purpose."""
    tree, logs = f"{root}/tree-{name}", f"{root}/logs-{name}"
    shutil.copytree(repo, tree, ignore=shutil.ignore_patterns(".git"), symlinks=True); os.makedirs(logs)
    patch(tree + "/skills/ajx/lib/ajx/worker_owner.py", [
        ("class WorkerStopError(RuntimeError):", f"LOGS = {logs!r}\n" + PY_LOG),
        ("_send = os.kill  #", "def _send(to, sig):\n    _log(signal=to)\n    os.kill(to, sig)\n\n\n_unused = 0  #"),
        ("        self.unseen = False\n        if self.forks is not None:\n            self.watched &=",
         "        _log(quick=quick, ms=round(1000 * (time.monotonic() - _began), 2), list=[[pid, *row[:3]] for pid, row in everyone.items() if row.id in self.members and not row.ended])\n"
         "        self.unseen = False\n        if self.forks is not None:\n            self.watched &="),
        ("        # A shell that starts a server lives for some milliseconds, and most processes are known strangers: a quick\n", "        _began = time.monotonic()\n        # A shell that starts a server lives for some milliseconds, and most processes are known strangers: a quick\n"),
        *([] if MAC else [("FOLLOW = False ", "FOLLOW = True ")]), *mutant])
    if mutant:
        return {"py": [sys.executable, "-I", tree + "/skills/ajx/bin/ajx"]}, logs
    open(tree + "/internal/util/probe_log.go", "w").write(GO_LOG.replace("LOGS", logs).replace("FOLLOW", str(not MAC).lower()))
    patch(tree + "/internal/util/family.go", [("	f.unseen = false\n	live, watched :=", '	probeLog(map[string]any{"list": probeRows(rows, f.members), "ms": float64(time.Since(probeBegan).Microseconds()) / 1000, "quick": probeQuick})\n	f.unseen = false\n	live, watched :='),
        ("	known := map[int]relative{}\n", "	probeBegan, probeQuick = time.Now(), quick\n	known := map[int]relative{}\n")])
    subprocess.run(["go", "build", "-o", root + "/ajx", "./cmd/ajx"], cwd=tree, check=True)
    return {"go": [root + "/ajx"], "py": [sys.executable, "-I", tree + "/skills/ajx/bin/ajx"]}, logs


# ---------------------------------------------------------------- strangers
strangers, guard = {}, threading.Lock()   # number -> what it is


def stranger(pid, what):
    n = number(pid)
    if n:
        with guard:
            strangers[n] = what
    return n


HELPER = """import os,socket,subprocess,sys
s=socket.socket(socket.AF_UNIX); s.bind(sys.argv[1]); s.listen(9); s.settimeout(1500)
while True:
    c=s.accept()[0]; c.recv(9); c.sendall(str(subprocess.Popen(['sleep','40'],start_new_session=True).pid).encode()); c.close()
"""
subprocess.Popen([sys.executable, "-c", HELPER, root + "/before.sock"], start_new_session=True, stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL)   # as a tmux server that ran before

SHELL = "/bin/zsh" if os.path.exists("/bin/zsh") else "/bin/sh"
WORKER = """import json,os,socket,subprocess,sys,time
n,forks,wait,script=int(sys.argv[1]),int(sys.argv[2]),float(sys.argv[3]),sys.argv[4]
for i in range(n): subprocess.run([%r,'-c',script],start_new_session=True)
for i in range(forks): subprocess.run(['true'])
time.sleep(wait)
""" % SHELL
plain = "nohup sleep 40 >/dev/null 2>&1 & echo $! >> PIDS"
inner = "(nohup sleep 40 >/dev/null 2>&1 & echo $! >> PIDS)"
double = "python3 -c 'import os,time\nif os.fork()==0:\n os.setsid()\n if os.fork()==0:\n  open(\"PIDS\",\"a\").write(str(os.getpid())+chr(10)); time.sleep(40)'; while ! test -s PIDS; do sleep 0.05; done"
asks = f"python3 -c 'import socket; s=socket.socket(socket.AF_UNIX); s.connect(\"{root}/before.sock\"); s.send(b\"x\"); open(\"OTHER\",\"a\").write(s.recv(9).decode()+chr(10))'"
service = "launchctl bootstrap gui/$(id -u) JOB >/dev/null 2>&1 || launchctl bootstrap user/$(id -u) JOB; for i in 1 2 3 4 5 6 7 8 9 10 11 12 13 14 15 16 17 18 19 20; do test -s OTHER && break; sleep 0.1; done"
CASES = {"one server": (1, 0, 1, 60, plain), "ends at once": (1, 0, 0, 60, plain), "five servers": (5, 0, 1, 60, plain), "time limit": (1, 0, 60, 4, plain),
         "300 forks": (1, 300, 0, 60, plain), "subshell": (1, 0, 1, 60, inner), "double fork": (1, 0, 1, 60, double),
         "asks one that ran before": (1, 0, 1, 60, asks)}
if MAC:
    CASES["a launchd service"] = (1, 0, 1, 60, service)


def attempt(cli, words, case, n, logs, tag):
    count, forks, wait, limit, script = CASES[case]
    d = f"{root}/{tag}-{cli}-{case.replace(' ', '-')}-{n}"
    os.makedirs(d + "/fixture")
    script = script.replace("PIDS", d + "/pids").replace("OTHER", d + "/other").replace("JOB", d + "/job.plist")
    open(d + "/fixture/w.py", "w").write(WORKER); open(d + "/task-prompt.md", "w").write("x\n")
    with open(d + "/job.plist", "wb") as f:
        plistlib.dump({"Label": f"ajx.probe.{os.getpid()}.{tag}.{cli}.{n}", "RunAtLoad": True,
                       "ProgramArguments": ["/bin/sh", "-c", f"echo $$ >> {d}/other; exec sleep 40"]}, f)
    open(d + "/trial.toml", "w").write(f'[trial]\nid = "t"\nproduct = "p"\ntimeout_seconds = {limit}\nworkspace_root = "{d}/ws"\n[task]\nprompt_file = "task-prompt.md"\nfixture_dir = "fixture"\n'
        f'[adapters.a]\nexecute = {json.dumps([sys.executable, "w.py", str(count), str(forks), str(wait), script])}\n[[cells]]\nid = "s"\nharness = "a"\n')
    ajx = subprocess.Popen(words + ["run", d + "/trial.toml", "--no-synthesis", "--stages", "prepare,execute,teardown"], stdout=open(d + "/said", "w"), stderr=subprocess.STDOUT)
    stranger(ajx.pid, "ajx"); born = 1
    record = d + "/ajx-reports/p/t/runs/s-r1/execute.process.json"
    while ajx.poll() is None:   # the same program with the same words, from another shell, all through the run
        s = subprocess.Popen([SHELL, "-c", f"{plain.replace('PIDS', d + '/strangers').replace('40', '15')}; sleep 0.2; true"], cwd=d, start_new_session=True)
        stranger(s.pid, "sister shell"); s.wait(); born += 2
        time.sleep(0.1)
    for f, what in (("strangers", "sister's server"), ("other", case)):
        if os.path.exists(f"{d}/{f}"):
            for pid in open(f"{d}/{f}").read().split():
                stranger(int(pid), what)
    truth = {int(p): number(int(p)) for p in open(d + "/pids").read().split()} if os.path.exists(d + "/pids") else {}
    rec = json.load(open(record)); stranger(rec["pid"], "owner")
    left = {int(x.split()[0]): x for x in rec.get("left") or []}
    said = open(d + "/said").read()
    return dict(cli=cli, case=case, owner=rec["pid"], truth=truth, left=left, born=born, logs=logs,
                line=("kill " + " ".join(map(str, left))) in said if left else "cannot prove that there is none" in said, wrong=[left[p] for p in left if p not in truth])


def judge(results, logs, ends=True):
    """Every list and every signal of these runs."""
    lists = bad = 0; hits, unknown, sent = collections.Counter(), collections.Counter(), collections.Counter()
    truth = {n for r in results for n in r["truth"].values() if n}
    owners = {r["owner"] for r in results}
    for r in results:
        path = f"{logs}/{r['owner']}.jsonl"
        for line in open(path) if os.path.exists(path) else ():
            row = json.loads(line)
            if "signal" in row:
                sent["own group" if row["signal"] == -r["owner"] else f"OTHER {row['signal']}"] += 1
                continue
            lists += 1
            for pid, n, version, starter in row["list"]:
                if n in strangers:
                    hits[strangers[n]] += 1
                elif n not in truth:
                    unknown[pid] += 1
    for cli in sorted({r["cli"] for r in results}):   # how long one look takes, and how many are full ones
        times = {True: [], False: []}
        for r in results:
            path = f"{logs}/{r['owner']}.jsonl"
            if r["cli"] == cli and os.path.exists(path):
                for line in open(path):
                    row = json.loads(line)
                    if "ms" in row:
                        times[row["quick"]].append(row["ms"])
        print(cli, "look, ms:", {("quick" if q else "full"): (len(t), "median", sorted(t)[len(t) // 2], "worst of 100", sorted(t)[len(t) * 99 // 100]) for q, t in times.items() if t}, flush=True)
    return lists, hits, len(unknown), sent


def run(tag, words, logs, cases, rounds, workers=2):
    jobs = [(cli, w, case, n, logs, tag) for n in range(rounds) for cli, w in words.items() for case in cases]
    with ThreadPoolExecutor(workers) as pool:
        return list(pool.map(lambda job: attempt(*job), jobs))


failed = []
if not broken:
    words, logs = build("real")
    b = time.time(); results = run("r", words, logs, CASES, rounds)
    for cli in words:
        for case in CASES:
            mine = [r for r in results if r["cli"] == cli and r["case"] == case]
            total = sum(len(r["truth"]) for r in mine); named = sum(p in r["left"] for r in mine for p in r["truth"])
            wrong = [x for r in mine for x in r["wrong"]]; silent = sum(not r["line"] for r in mine)
            print(f"{cli} | {case:24} | runs {len(mine)} | left {total}, named {named} | named and not the worker's {wrong or 0} | without the line for the person {silent}", flush=True)
            if wrong or silent: failed.append((cli, case))
    lists, hits, unknown, sent = judge(results, logs)
    print(f"LISTS {lists} | strangers in them: {dict(hits) or 0} | strangers born meanwhile {sum(r['born'] for r in results)} | short-lived members (shells and the like) {unknown} | signals {dict(sent)} | {time.time() - b:.0f} s", flush=True)
    if hits or set(sent) - {"own group"}: failed.append("lists")
    # pid numbers come round while a worker runs: every fork is a stranger
    d = root + "/wrap"; os.makedirs(d); open(d + "/task-prompt.md", "w").write("x\n")
    for cli, w in words.items():
        open(d + "/trial.toml", "w").write(f'[trial]\nid = "{cli}"\nproduct = "p"\nworkspace_root = "{d}/ws"\n[task]\nprompt_file = "task-prompt.md"\n[adapters.a]\nexecute = ["/bin/sh", "-c", "sleep 400 & echo $! > {d}/{cli}; while ! test -e {d}/{cli}.go; do /bin/sleep 0.2; done"]\n[[cells]]\nid = "s"\nharness = "a"\n')
        ajx = subprocess.Popen(w + ["run", d + "/trial.toml", "--no-synthesis", "--stages", "prepare,execute,teardown"], stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL)
        while not os.path.exists(f"{d}/{cli}"): time.sleep(0.05)
        first, wraps, forks, last, b = os.getpid(), 0, 0, 0, time.time()
        # Small processes, many at once: every one is a stranger, and they get the numbers that others had.
        perl = 'my ($e,$l,$n,$w)=(time+ARGV0,0,0,0); while(time<$e&&$w<2){ my $p=fork; if(!$p){exec "/usr/bin/true" if rand()<0.02; exit} waitpid $p,0; $n++; $w++ if $p<$l-50000; $l=$p } print "$n $w\\n"'
        storm = [subprocess.Popen(["perl", "-e", perl.replace("ARGV0", "150" if MAC else "4")], stdout=subprocess.PIPE, text=True) for _ in range(3)]
        seen = [tuple(map(int, one.communicate()[0].split())) for one in storm]; forks, wraps = sum(n for n, _ in seen), max(w for _, w in seen)
        open(f"{d}/{cli}.go", "w").close(); ajx.wait()
        owner = json.load(open(f"{d}/ajx-reports/p/{cli}/runs/s-r1/execute.process.json"))["pid"]
        rows = [json.loads(line).get("list") for line in open(f"{logs}/{owner}.jsonl")]
        rows = [r for r in rows if r is not None]; most = max(map(len, rows))
        print(f"{cli} | pid numbers came round {wraps} times in {forks} forks, {time.time() - b:.0f} s | lists {len(rows)}, most members in one {most} (4 is right at most)", flush=True)
        if most > 4: failed.append((cli, "wrap"))
else:
    LOOP = "                if row.id not in self.members and row.id > self.versions.get(row.starter, row.id):\n"
    ROOT = "                self.members, self.versions = {worker.id}, {worker.version: worker.id}\n"
    MUTANTS = {
        "launchd's version is family": ([(ROOT, ROOT + "                self.versions[_relative(1).version] = 1\n")], "strangers"),
        "a sister's parent is family": ([(ROOT, ROOT + "                up = _relative(int(subprocess.run(['/bin/ps', '-o', 'ppid=', '-p', str(os.getppid())], capture_output=True, text=True).stdout))\n"
                                          "                self.versions[up.version] = up.id\n")], "strangers"),
    }
    if MAC:
        MUTANTS.update({
            "the parent number of now for the fourth field": ([('"<16xQ8xII", calls.info)', '"<16xQ8xI", calls.info), struct.unpack_from("<24xQ", calls.info)[0]')], "nobody"),
            "the wrong place (40)": ([('"<16xQ8xII", calls.info)', '"<16xQ8xI4xI", calls.info)')], "nobody"),
            "the rule of the accident: session, and pid 0 allowed": ([("[pid for pid in pids if pid > 1] if 0 in pids else None", "list(pids)"),
                (LOOP, "                pid = next(p for p, r in everyone.items() if r is row)\n                if row.id not in self.members and (_sid(pid) == self.me or row.starter in self.versions):\n"),
                ("def _calls():\n", "def _sid(pid):\n    try:\n        return os.getsid(pid)\n    except OSError:\n        return -1\n\n\ndef _calls():\n")], "strangers"),
        })
    for n, (name, (mutant, want)) in enumerate(MUTANTS.items()):
        words, logs = build(f"m{n}", mutant)
        results = run(f"m{n}", words, logs, ["one server", *(["a launchd service"] if MAC else [])], 2, 2)
        lists, hits, unknown, sent = judge(results, logs)
        named = sum(len(r["left"]) for r in results)
        got = "strangers" if hits or unknown > 60 else "nobody" if not named else "some"
        ok = got == want and not set(sent) - {"own group"}
        print(f"{'ok   ' if ok else 'WRONG'} broken on purpose: {name}: {got} (want {want}) | lists {lists}, known strangers {dict(hits)}, others {unknown}, named {named} | signals {dict(sent)}", flush=True)
        if not ok: failed.append(name)
print("RESULT", failed or "as it must be", flush=True)
sys.exit(bool(failed))
