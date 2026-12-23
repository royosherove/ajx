#!/usr/bin/env python3
"""Check that one matrix has one coordinator and one paid launch per attempt.

Runs the TLC model checker on model/RunOnce.tla and compares each result with
record.json. Standard library only; needs Java 11 or newer on PATH.

  check.py                run every check and the drift guard
  check.py --self-test    also break the model in known ways; each must fail
  check.py --steps        also print the steps of each known finding
  check.py --resync       run everything with the self-test; when all is as
                          recorded, store the covered code and the model sizes
                          as they are now (only after you confirmed the model
                          describes that code)
  check.py --keep DIR     keep TLC's raw output in DIR

Exit: 0 as recorded, 1 a rule broke or a result changed, 2 tool problem,
3 covered code or the explored model changed since the last sync.
"""
import argparse
import hashlib
import http.client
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
RECORD_SHAPE = "eb5bd2bc0236eee81f4e508f06ccc06c7c39a904e9a2bd1934e86cff2189f389"  # see record_shape(); a thinner record.json must not pass unseen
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
            print(f"downloading tla2tools {tool['version']} (about 2 MB, once)")
            part = path.with_suffix(".part")
            try:
                cache.mkdir(parents=True, exist_ok=True)
                with urllib.request.urlopen(tool["url"], timeout=120) as reply:
                    part.write_bytes(reply.read())
                if sha256_file(part) != tool["sha256"]:
                    part.unlink()
                    fail_tool(f"the download from {tool['url']} is not tla2tools {tool['version']}: sha256 differs")
                part.replace(path)
            except (OSError, http.client.HTTPException) as exc:
                fail_tool(f"cannot fetch or store the jar ({exc}); fetch {tool['url']} yourself and set "
                          "AJX_TLA2TOOLS_JAR to its path")
    if sha256_file(path) != tool["sha256"]:
        fail_tool(f"{path} is not tla2tools {tool['version']}: sha256 differs from record.json; "
                  + ("point AJX_TLA2TOOLS_JAR at the right file" if given else "remove it and retry"))
    return path


# ---------------------------------------------------------------- drift guard

BRACKETS = {"(": ")", "[": "]", "{": "}"}


def balanced(lines, start):
    """Lines from start to the line where every bracket opened since start is closed."""
    depth = 0
    for end in range(start, len(lines)):
        for char in lines[end]:
            depth += (char in BRACKETS) - (char in BRACKETS.values())
        if depth <= 0:
            return "\n".join(lines[start:end + 1])
    return None


def python_def(source, name):
    """Source of one module-level def, or Class.name, decorators included (ast decides where it ends)."""
    import ast
    try:
        body = ast.parse(source).body
    except SyntaxError as exc:
        fail_tool(f"this Python cannot parse the Python twin ({exc}); run the check with a newer python3")
    for part in name.split(".")[:-1]:
        owners = [node for node in body if isinstance(node, ast.ClassDef) and node.name == part]
        if len(owners) != 1:
            return None
        body = owners[0].body
    found = [node for node in body if isinstance(node, (ast.FunctionDef, ast.AsyncFunctionDef))
             and node.name == name.split(".")[-1]]
    if len(found) != 1:
        return None
    first = min([found[0].lineno] + [d.lineno for d in found[0].decorator_list])
    return "\n".join(source.split("\n")[first - 1:found[0].end_lineno])


def function_text(root, file, name):
    """Source text of one Go func or method (Type.name), one Python def (Class.name), or `var NAME`: one
    top-level list such as `var Terminal = ...` or `TERMINAL = ...`. None when it is missing or not unique."""
    try:
        source = (root / file).read_text(encoding="utf-8")
    except OSError:
        return None
    lines = source.split("\n")
    if name.startswith("var "):
        starts = [i for i, line in enumerate(lines) if re.match(r"^(var )?" + re.escape(name[4:]) + r" = ", line)]
        return balanced(lines, starts[0]) if len(starts) == 1 else None
    if not file.endswith(".go"):
        return python_def(source, name)
    owner, _, short = name.rpartition(".")
    head = re.compile(r"^func (\([^)]*\) )?" + re.escape(short) + r"\(")
    starts = [i for i, line in enumerate(lines) if head.match(line)]
    if owner:  # Type.method: the receiver must name the type
        starts = [i for i in starts if re.match(r"^func \(\w+ \*?" + re.escape(owner) + r"\)", lines[i])]
    else:
        starts = [i for i in starts if not lines[i].startswith("func (")]
    if len(starts) != 1:
        return None
    if lines[starts[0]].endswith("}"):
        return lines[starts[0]]
    end = next((i for i in range(starts[0], len(lines)) if lines[i] == "}"), None)
    return None if end is None else "\n".join(lines[starts[0]:end + 1])


def model_hash():
    """One hash over the model and every .cfg beside it."""
    total = hashlib.sha256()
    for path in sorted(MODEL.glob("*.cfg")) + [MODEL / SPEC]:
        total.update(path.name.encode("utf-8") + b"\0" + path.read_bytes() + b"\0")
    return total.hexdigest()


def record_shape(record):
    """Hash of what the record promises to check: the pinned tool, the checks and their rules, the broken variants,
    the covered names."""
    shape = [record["tool"],
             [[c.get(k) for k in ("id", "config", "rules", "expect", "finding")] for c in record["checks"]],
             record["self_test"],
             [[c["file"], c["function"]] for c in record["covered"]]]
    return hashlib.sha256(json.dumps(shape, sort_keys=True).encode("utf-8")).hexdigest()


def covered_now(root, record):
    out = []
    for item in record["covered"]:
        text = function_text(root, item["file"], item["function"])
        out.append((item, None if text is None else hashlib.sha256(text.encode("utf-8")).hexdigest()))
    return out


def drift(root, record):
    changed = [(item, now) for item, now in covered_now(root, record) if now is None or now != item.get("sha256")]
    if not changed:
        print(f"drift guard: all {len(record['covered'])} covered pieces of code match their recorded hashes "
              f"(last stored at commit {record['sync_commit'][:12]})")
        return False
    print("COVERED CODE CHANGED since its hashes were last stored (commit " + record["sync_commit"][:12] + "):")
    for item, now in changed:
        print(f"  {item['file']}  {item['function']}" + ("  (not found: renamed or moved?)" if now is None else ""))
    print("The model may no longer describe the code. Read 'When covered code changed' in SKILL.md,")
    print("bring model/RunOnce.tla in line, rerun, and only then run: check.py --resync")
    return True


def resync_allowed(root, record, same_model):
    """Stop early when --resync would bless something nobody compared."""
    files = sorted({item["file"] for item in record["covered"]})
    status = subprocess.run(["git", "-C", str(root), "status", "--porcelain", "--"] + files,
                            capture_output=True, text=True)
    if status.returncode != 0:
        fail_tool("git status failed; --resync needs a git checkout: " + status.stderr.strip())
    if status.stdout.strip():
        fail_tool("covered files have uncommitted changes; commit them first:\n" + status.stdout.strip())
    code_changed = any(now is None or now != item.get("sha256") for item, now in covered_now(root, record))
    if code_changed and model_hash() == record.get("model_sha256") and not same_model:
        fail_tool("covered code changed but the model did not. If you compared them and the model already "
                  "says what the code does, run: check.py --resync --same-model")


def resync(root, record, seen):
    files = sorted({item["file"] for item in record["covered"]})
    record["model_sha256"] = model_hash()
    for check in record["checks"]:
        check.update(seen[check["id"]])
    for item, now in covered_now(root, record):
        if now is None:
            fail_tool(f"{item['file']} has no single {item['function']}; fix the entry in record.json")
        item["sha256"] = now
    log = subprocess.run(["git", "-C", str(root), "log", "-1", "--format=%H", "--"] + files,
                         capture_output=True, text=True)
    if log.returncode != 0 or not log.stdout.strip():
        fail_tool("git log failed: " + log.stderr.strip())
    record["sync_commit"] = log.stdout.strip()
    RECORD.write_text(json.dumps(record, indent=2) + "\n", encoding="utf-8")
    print(f"record.json: {len(record['covered'])} hashes stored; covered code as of commit {record['sync_commit'][:12]}")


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
    kept = Path(tempfile.mkdtemp(prefix="ajx-formal-failed-")) / "tlc.out"
    kept.write_text(out, encoding="utf-8")
    print(out[-3000:])
    why = ("the model does not parse" if done.returncode in (150, 151) else
           "the model reached a state with no next step (deadlock)" if "Deadlock reached" in out else "TLC stopped early")
    fail_tool(f"{why} ({config}, TLC exit {done.returncode}); full output: {kept}")


def parse_trace(out):
    """States of a TLC counterexample; a rule broken by the first state gives that one state."""
    blocks = re.split(r"\nState \d+: ", out)[1:]
    if not blocks and "violated by the initial state" in out:
        blocks = ["<Initial predicate>\n" + out.split("violated by the initial state", 1)[1].split(":\n", 1)[-1]]
    states = []
    for block in blocks:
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
    if per_proc(new.get("pc", "")).get(who) == "exited" and action not in ("GoCloseFile", "PyExit"):
        text += " -> gives up and exits"
    return text


def tell(trace, actions, go_names):
    """The counterexample as steps in the code's words."""
    if not trace:
        print("    (TLC printed no steps; rerun with --keep DIR and read tlc.out there)")
        return
    first = trace[0][1]
    lock = "no .lock file"
    if first.get("path") != "0":
        holder = [p for p, at in per_proc(first.get("pc", "")).items() if at != "idle"]
        lock = (f"a .lock written by {holder[0]}, which is inside the matrix" if holder else
                "a leftover .lock file" + (" naming a dead pid" if '"old"' in first.get("content", "") else ", empty"))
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

def count_states(stats):
    found = re.search(r"([\d,]+) distinct states found", stats)
    return int(found.group(1).replace(",", "")) if found else None


def check_record(record, spec_text, self_test):
    """Refuse a record the run could trip over later."""
    for item in record["covered"]:
        if not self_test and not re.fullmatch(r"[0-9a-f]{64}", str(item.get("sha256"))):
            fail_tool(f"record.json covered entry {item.get('file')} {item.get('function')} has no valid stored hash; "
                      "run check.py --resync after comparing the model with the code")
    for check in record["checks"]:
        if check.get("expect") not in ("holds", "finding") or (check["expect"] == "finding") != ("finding" in check):
            fail_tool(f"record.json check '{check.get('id')}': expect must be \"holds\", or \"finding\" with a "
                      "\"finding\" name; a check that holds has no \"finding\" key")
    for change in record["self_test"]:
        if spec_text.count(change["find"]) != 1:
            note = (f"self-test '{change['id']}': its 'find' text must occur exactly once in {SPEC}; "
                    "update it in record.json to match the model")
            if self_test:
                fail_tool(note)
            print("NOTE: " + note + " (needed before --self-test and --resync)")


def run_checks(record, args, java_exe, jar_path, spec_text, work, self_test, seen):
    """Every check, and the broken variants when asked. Returns (results not as recorded, sizes that moved).
    seen collects, per check, the size of what TLC explored: states for a pass, steps for a finding."""
    surprises, moved = 0, 0
    for check in record["checks"]:
        expect = check["expect"]
        verdict, broken, trace, stats, seconds = run_tlc(java_exe, jar_path, spec_text, check["config"], check["rules"],
                                                         "auto" if expect == "holds" else "1", work)
        label = f"{check['id']}: {check['what']}"
        if verdict == "holds" and expect == "holds":
            seen[check["id"]] = {"states": count_states(stats)}
            print(f"PASS   {label}\n       {', '.join(check['rules'])} hold; {stats} ({seconds:.0f}s)")
            if check.get("states") != seen[check["id"]]["states"]:
                moved += 1
                print(f"       MODEL SIZE CHANGED: {check.get('states')} distinct states were recorded. The model "
                      "explores other behaviour than when its size was last stored.")
        elif verdict == "broken" and expect == "finding" and broken in check["rules"]:
            seen[check["id"]] = {"steps": len(trace) - 1}
            print(f"KNOWN FINDING {check['finding']} (as recorded)   {label}\n       {broken} is broken"
                  + (":" if args.steps else f" in {len(trace) - 1} steps; --steps shows them, SKILL.md tells them short"))
            if args.steps:
                tell(trace, record["actions"], go_procs(check["config"]))
            if check.get("steps") != seen[check["id"]]["steps"]:
                moved += 1
                print(f"       FINDING CHANGED SHAPE: its shortest path had {check.get('steps')} steps when recorded. "
                      "Print it with --steps: it may be a new fault, not the known one.")
        elif verdict == "broken":
            surprises += 1
            if expect == "holds":  # again with one worker: the shortest steps, the same on every run
                _, broken, trace, _, _ = run_tlc(java_exe, jar_path, spec_text, check["config"], check["rules"], "1", work)
            print(f"FAIL   {label}\n       {broken} is broken:")
            tell(trace, record["actions"], go_procs(check["config"]))
        else:
            surprises += 1
            print(f"CHANGED  {label}\n       finding {check['finding']} no longer shows. Read 'Reading the result' "
                  "in SKILL.md before you change record.json.")
        print()
    if self_test:
        print("self-test: each broken variant must break its rule")
        for change in record["self_test"]:
            broken_spec = spec_text.replace(change["find"], change["put"])
            verdict, broken, _, _, seconds = run_tlc(java_exe, jar_path, broken_spec, change["config"],
                                                     [change["breaks"]], "auto", work)
            if verdict == "broken" and broken == change["breaks"]:
                print(f"  caught   {change['id']}: {change['stands_for']} -> {broken} broken ({seconds:.0f}s)")
            else:
                surprises += 1
                print(f"  MISSED   {change['id']}: {change['stands_for']} -> {change['breaks']} still held")
        print()
    return surprises, moved


def main():
    parser = argparse.ArgumentParser(description=__doc__, formatter_class=argparse.RawDescriptionHelpFormatter)
    parser.add_argument("--self-test", action="store_true", help="also check that broken variants fail")
    parser.add_argument("--resync", action="store_true", help="run everything, then record covered code as it is now")
    parser.add_argument("--same-model", action="store_true",
                        help="with --resync: the code changed and you confirmed the model needs no change")
    parser.add_argument("--steps", action="store_true", help="print the steps of each known finding")
    parser.add_argument("--keep", metavar="DIR", help="keep TLC output in DIR (default: a temp folder, removed)")
    args = parser.parse_args()
    record = json.loads(RECORD.read_text(encoding="utf-8"))
    root = repo_root()
    spec_text = (MODEL / SPEC).read_text(encoding="utf-8")
    if record_shape(record) != RECORD_SHAPE:
        fail_tool("record.json names another tool, or lists other checks, rules, broken variants or covered names, "
                  "than check.py pins. "
                  "If you mean the change, set RECORD_SHAPE in check.py to " + record_shape(record))
    check_record(record, spec_text, args.self_test or args.resync)
    if args.resync:
        resync_allowed(root, record, args.same_model)
    java_exe, jar_path = java(), jar(record["tool"])
    work = Path(args.keep).resolve() if args.keep else Path(tempfile.mkdtemp(prefix="ajx-formal-"))
    work.mkdir(parents=True, exist_ok=True)
    began = time.time()
    print(f"tool: tla2tools {record['tool']['version']} (sha256 ok)")
    drifted = drift(root, record)
    print()
    seen = {}
    try:
        surprises, moved = run_checks(record, args, java_exe, jar_path, spec_text, work,
                                      args.self_test or args.resync, seen)
    finally:
        if not args.keep:
            shutil.rmtree(work, ignore_errors=True)
    total = time.time() - began
    if surprises:
        print(f"RESULT: {surprises} unexpected result(s) in {total:.0f}s. Read 'Real bug or wrong model' in SKILL.md."
              + (" Nothing was recorded." if args.resync else ""))
        return 1
    if args.resync:
        resync(root, record, seen)
        return 0
    edited = model_hash() != record.get("model_sha256")
    if edited:
        print("MODEL CHANGED: the model or a .cfg differs from the last stored version. A weaker rule can pass "
              "every check;\nrun check.py --self-test, then follow 'When covered code changed' in SKILL.md.\n")
    if drifted or moved or edited:
        print(f"RESULT: every rule came out as recorded ({total:.0f}s), but "
              + " and ".join(["covered code changed"] * drifted + ["the model explores other behaviour"] * bool(moved)
                             + ["the model text changed"] * edited)
              + ". Not confirmed: read 'When covered code changed' in SKILL.md.")
        return 3
    print(f"RESULT: as recorded, in {total:.0f}s."
          + (" Known findings above came out as recorded." if any(c["expect"] == "finding" for c in record["checks"]) else ""))
    return 0


if __name__ == "__main__":
    try:
        sys.exit(main())
    except Exception as problem:  # anything unplanned is a tool problem, never a verdict on the rules
        print(f"TOOL PROBLEM: {type(problem).__name__}: {problem}")
        sys.exit(2)
