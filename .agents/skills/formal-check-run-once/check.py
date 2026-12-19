#!/usr/bin/env python3
"""Check that one matrix has one coordinator and one paid launch per attempt.

Runs the TLC model checker on model/RunOnce.tla and compares each result with
record.json. Standard library only; needs Java 11 or newer on PATH.

  check.py                run every check and the drift guard
  check.py --self-test    also break the model in known ways; each must fail
  check.py --steps        also print the steps of each known finding
  check.py --resync       record the covered functions as they are now
                          (only after you confirmed the model describes them)

Exit: 0 as recorded, 1 a rule broke or a result changed, 2 tool problem,
3 covered code changed since the last sync.
"""
import argparse
import hashlib
import json
import os
import re
import shutil
import subprocess
import sys
import tempfile
import time
import urllib.request
from pathlib import Path

HERE = Path(__file__).resolve().parent
MODEL = HERE / "model"
RECORD = HERE / "record.json"
SPEC = "RunOnce.tla"


def fail_tool(message):
    print(f"TOOL PROBLEM: {message}")
    sys.exit(2)


def repo_root():
    for folder in HERE.parents:
        if (folder / "go.mod").is_file():
            return folder
    fail_tool("cannot find the repository root (go.mod) above this skill")


# ---------------------------------------------------------------- the tool

def java():
    exe = shutil.which("java")
    if not exe:
        fail_tool("java is not on PATH; install a Java runtime, version 11 or newer")
    shown = subprocess.run([exe, "-version"], capture_output=True, text=True).stderr
    found = re.search(r'version "(\d+)', shown)
    if not found or int(found.group(1)) < 11:
        fail_tool(f"Java 11 or newer is needed; found: {shown.splitlines()[0] if shown else 'unknown'}")
    return exe


def sha256_file(path):
    return hashlib.sha256(Path(path).read_bytes()).hexdigest()


def jar(tool):
    """The pinned tla2tools.jar: $AJX_TLA2TOOLS_JAR, else a cached download. The hash always decides."""
    given = os.environ.get("AJX_TLA2TOOLS_JAR")
    if given:
        path = Path(given)
        if not path.is_file():
            fail_tool(f"AJX_TLA2TOOLS_JAR names no file: {path}")
    else:
        cache = Path(os.environ.get("XDG_CACHE_HOME") or Path.home() / ".cache") / "ajx-formal"
        path = cache / f"tla2tools-{tool['version']}.jar"
        if not path.is_file():
            cache.mkdir(parents=True, exist_ok=True)
            print(f"downloading tla2tools {tool['version']} (about 2 MB, once)")
            part = path.with_suffix(".part")
            try:
                with urllib.request.urlopen(tool["url"], timeout=120) as reply:
                    part.write_bytes(reply.read())
            except OSError as exc:
                fail_tool(f"download failed ({exc}); fetch {tool['url']} yourself and set AJX_TLA2TOOLS_JAR")
            part.replace(path)
    if sha256_file(path) != tool["sha256"]:
        fail_tool(f"{path} is not tla2tools {tool['version']}: sha256 differs from record.json; remove it and retry")
    return path


# ---------------------------------------------------------------- drift guard

def function_text(root, file, name):
    """Source text of one top-level Go func/method, or one Python def (Class.name for a method)."""
    lines = (root / file).read_text(encoding="utf-8").split("\n")
    if name.startswith("var "):  # one top-level constant line, such as `var Terminal = ...` or `TERMINAL = ...`
        word = re.escape(name[4:])
        found = [line for line in lines if re.match(r"^(var )?" + word + r" = ", line)]
        return found[0] if len(found) == 1 else None
    if file.endswith(".go"):
        head = re.compile(r"^func (\([^)]*\) )?" + re.escape(name.split(".")[-1]) + r"\(")
        starts = [i for i, line in enumerate(lines) if head.match(line)]
        if name.count("."):  # Type.method: the receiver must name the type
            starts = [i for i in starts if re.match(r"^func \(\w+ \*?" + re.escape(name.split(".")[0]) + r"\)", lines[i])]
        if len(starts) != 1:
            return None
        end = next(i for i in range(starts[0], len(lines)) if lines[i] == "}" or (i == starts[0] and lines[i].endswith("}")))
        return "\n".join(lines[starts[0]:end + 1])
    low, indent = 0, ""
    if "." in name:
        owner, name = name.split(".")
        tops = [i for i, line in enumerate(lines) if re.match(r"^class " + re.escape(owner) + r"\b", line)]
        if len(tops) != 1:
            return None
        low, indent = tops[0] + 1, "    "
    head = re.compile("^" + indent + r"def " + re.escape(name) + r"\(")
    start = None
    for i in range(low, len(lines)):
        if indent and lines[i].strip() and not lines[i].startswith(" "):
            break  # left the class
        if head.match(lines[i]):
            start = i
            break
    if start is None:
        return None
    end = start + 1
    while end < len(lines) and (not lines[end].strip() or lines[end].startswith(indent + " ")):
        end += 1
    return "\n".join(lines[start:end]).rstrip()


def covered_now(root, record):
    out = []
    for item in record["covered"]:
        text = function_text(root, item["file"], item["function"])
        out.append((item, None if text is None else hashlib.sha256(text.encode("utf-8")).hexdigest()))
    return out


def drift(root, record):
    changed = [(item, now) for item, now in covered_now(root, record) if now != item["sha256"]]
    if not changed:
        print(f"drift guard: {len(record['covered'])} covered functions are as they were at sync commit "
              f"{record['sync_commit'][:12]}")
        return False
    print("COVERED CODE CHANGED since sync commit " + record["sync_commit"][:12] + ":")
    for item, now in changed:
        print(f"  {item['file']}  {item['function']}" + ("  (not found: renamed or moved?)" if now is None else ""))
    print("The model may no longer describe the code. Read 'When covered code changed' in SKILL.md,")
    print("bring model/RunOnce.tla in line, rerun, and only then run: check.py --resync")
    return True


def resync(root, record):
    files = sorted({item["file"] for item in record["covered"]})
    dirty = subprocess.run(["git", "-C", str(root), "status", "--porcelain", "--"] + files,
                           capture_output=True, text=True).stdout.strip()
    if dirty:
        fail_tool("covered files have uncommitted changes; commit them first:\n" + dirty)
    for item, now in covered_now(root, record):
        if now is None:
            fail_tool(f"{item['file']} has no {item['function']}; fix the entry in record.json")
        item["sha256"] = now
    record["sync_commit"] = subprocess.run(["git", "-C", str(root), "log", "-1", "--format=%H", "--"] + files,
                                           capture_output=True, text=True, check=True).stdout.strip()
    RECORD.write_text(json.dumps(record, indent=2) + "\n", encoding="utf-8")
    print(f"record.json: sync commit {record['sync_commit'][:12]}, {len(record['covered'])} function hashes")


# ---------------------------------------------------------------- TLC

def run_tlc(java_exe, jar_path, spec_text, config, rules, workers, work):
    """One TLC run. Returns (verdict, broken rule, trace states, stats line, seconds)."""
    folder = Path(tempfile.mkdtemp(prefix="tlc-", dir=work))
    (folder / SPEC).write_text(spec_text, encoding="utf-8")
    base = (MODEL / config).read_text(encoding="utf-8")
    base = base.split("INVARIANTS")[0] + "INVARIANTS\n" + "".join(f"  {rule}\n" for rule in rules)
    (folder / "run.cfg").write_text(base, encoding="utf-8")
    began = time.time()
    done = subprocess.run([java_exe, "-XX:+UseParallelGC", "-cp", str(jar_path), "tlc2.TLC", "-workers", workers,
                           "-seed", "0", "-fp", "0", "-config", "run.cfg", SPEC],
                          cwd=folder, capture_output=True, text=True)
    out = done.stdout + done.stderr
    (folder / "tlc.out").write_text(out, encoding="utf-8")
    seconds = time.time() - began
    stats = next((line for line in out.splitlines() if "distinct states found" in line and "Progress" not in line), "")
    broken = re.search(r"Invariant (\w+) is violated", out)
    if broken:
        return "broken", broken.group(1), parse_trace(out), stats, seconds
    if done.returncode == 0 and "No error has been found" in out:
        return "holds", None, [], stats, seconds
    print(out[-3000:])
    fail_tool(f"TLC did not finish ({config}, exit {done.returncode}); output kept in {folder}")


def parse_trace(out):
    states = []
    for block in re.split(r"\nState \d+: ", out)[1:]:
        head, _, body = block.partition("\n")
        body = body.split("\n\n")[0]
        action = re.match(r"<(\w+)", head)
        values = {}
        for name, value in re.findall(r"/\\ (\w+) = (.*?)(?=\n/\\ |\Z)", body, re.S):
            values[name] = " ".join(value.split())
        states.append((action.group(1) if action else "Initial", values))
    return states


def per_proc(value):
    return dict(re.findall(r'(\w+) :> "?(\w+)"?', value))


def says(action, note, who, old, new):
    """What this step did, told from the values before and after it."""
    text = note.get("says", action)
    wants = per_proc(new.get("wants", "")).get(who) == "TRUE"
    status = new.get("stateFile")
    if action == "Start" and wants:
        text += " --stages execute"
    elif action == "DetectInterrupted":
        text = ("finds execute left `running` and saves it as `interrupted`" if status != old.get("stateFile")
                else "finds no execute left `running`")
    elif action == "ExplicitStages" and not wants:
        text = "has no --stages execute to refuse"
    elif action == "SkipExecute":
        text = ("finds no finished execute in its copy of state.json: execute must run"
                if per_proc(new.get("pc", "")).get(who) == "r_mark" else "finds execute finished: it is never run again")
    if per_proc(new.get("pc", "")).get(who) == "exited" and action not in ("GoCloseFile", "PyRelease"):
        text += " -> gives up and exits"
    return text


def tell(trace, actions, go_names):
    """The counterexample as steps in the code's words."""
    first = trace[0][1]
    lock = "no .lock file"
    if first.get("path") != "0":
        lock = "a leftover .lock file" + (" naming a dead pid" if '"old"' in first.get("content", "") else ", empty")
    already = "" if first.get("launches") == "0" else " (a recorded execute counts as one start already made)"
    print(f"    start: {lock}; state.json execute = {first.get('stateFile')}{already}")
    old = first
    for number, (action, new) in enumerate(trace[1:], 1):
        before, after = per_proc(old.get("pc", "")), per_proc(new.get("pc", ""))
        who = next((p for p in after if after[p] != before.get(p)), "?")
        kind = "Go" if who in go_names else "Python"
        note = actions.get(action, {})
        print(f"    {number:2}. {who} ({kind})  {says(action, note, who, old, new)}"
              f"   [{note.get(kind.lower(), note.get('code', ''))}]")
        old = new
    inside = [p for p, at in per_proc(old.get("pc", "")).items() if at[:2] in ("r_", "v_")]
    print(f"    end: inside the matrix: {', '.join(inside) or 'nobody'}; paid worker starts: {old.get('launches')}; "
          f"state.json execute = {old.get('stateFile')}")


def go_procs(config):
    """Names in the config's GoProcs set."""
    found = re.search(r"GoProcs\s*=\s*\{([^}]*)\}", (MODEL / config).read_text(encoding="utf-8"))
    return [name.strip() for name in found.group(1).split(",") if name.strip()] if found else []


# ---------------------------------------------------------------- main

def mutate(spec_text, change):
    if spec_text.count(change["find"]) != 1:
        fail_tool(f"self-test '{change['id']}': its text must occur exactly once in {SPEC}; "
                  "update the 'find' text in record.json to match the model")
    return spec_text.replace(change["find"], change["put"])


def main():
    parser = argparse.ArgumentParser(description=__doc__, formatter_class=argparse.RawDescriptionHelpFormatter)
    parser.add_argument("--self-test", action="store_true", help="also check that broken variants fail")
    parser.add_argument("--resync", action="store_true", help="record covered functions as they are now")
    parser.add_argument("--steps", action="store_true", help="print the steps of each known finding")
    parser.add_argument("--keep", metavar="DIR", help="keep TLC output in DIR (default: a temp folder, removed)")
    args = parser.parse_args()
    record = json.loads(RECORD.read_text(encoding="utf-8"))
    root = repo_root()
    if args.resync:
        resync(root, record)
        return 0
    java_exe, jar_path = java(), jar(record["tool"])
    spec_text = (MODEL / SPEC).read_text(encoding="utf-8")
    work = Path(args.keep).resolve() if args.keep else Path(tempfile.mkdtemp(prefix="ajx-formal-"))
    work.mkdir(parents=True, exist_ok=True)
    began = time.time()
    surprises = 0
    print(f"tool: tla2tools {record['tool']['version']} (sha256 ok)")
    drifted = drift(root, record)
    print()
    for check in record["checks"]:
        expect = check["expect"]
        verdict, broken, trace, stats, seconds = run_tlc(java_exe, jar_path, spec_text, check["config"], check["rules"],
                                                         "auto" if expect == "holds" else "1", work)
        label = f"{check['id']}: {check['what']}"
        if verdict == "holds" and expect == "holds":
            print(f"PASS   {label}\n       {', '.join(check['rules'])} hold; {stats} ({seconds:.0f}s)")
        elif verdict == "broken" and expect == "finding" and broken in check["rules"]:
            print(f"KNOWN FINDING {check['finding']} (still in the code)   {label}\n       {broken} is broken"
                  + (":" if args.steps else f" in {len(trace) - 1} steps; --steps shows them, SKILL.md tells them short"))
            if args.steps:
                tell(trace, record["actions"], go_procs(check["config"]))
        elif verdict == "broken":
            surprises += 1
            print(f"FAIL   {label}\n       {broken} is broken:")
            tell(trace, record["actions"], go_procs(check["config"]))
        else:
            surprises += 1
            print(f"CHANGED  {label}\n       finding {check['finding']} no longer shows. If the code was fixed and the "
                  "model follows it,\n       set this check to \"expect\": \"holds\" in record.json.")
        print()
    if args.self_test:
        print("self-test: each broken variant must break its rule")
        for change in record["self_test"]:
            verdict, broken, trace, _, seconds = run_tlc(java_exe, jar_path, mutate(spec_text, change), change["config"],
                                                         [change["breaks"]], "auto", work)
            if verdict == "broken" and broken == change["breaks"]:
                print(f"  caught   {change['id']}: {change['stands_for']} -> {broken} broken "
                      f"({seconds:.0f}s)")
            else:
                surprises += 1
                print(f"  MISSED   {change['id']}: {change['stands_for']} -> {change['breaks']} still held")
        print()
    if not args.keep:
        shutil.rmtree(work, ignore_errors=True)
    total = time.time() - began
    if surprises:
        print(f"RESULT: {surprises} unexpected result(s) in {total:.0f}s. Read 'Reading a failure' in SKILL.md.")
        return 1
    if drifted:
        print(f"RESULT: the model checks as recorded ({total:.0f}s), but covered code changed. Not confirmed.")
        return 3
    print(f"RESULT: as recorded, in {total:.0f}s. Known findings above are real and still open.")
    return 0


if __name__ == "__main__":
    sys.exit(main())
