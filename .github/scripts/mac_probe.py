"""Temporary: is it the Mac's tail, or the clock? Removed before the merge."""
import collections, concurrent.futures, os, subprocess, sys, tempfile, threading, time, unittest
from pathlib import Path
sys.path.insert(0, str(Path(__file__).resolve().parents[2] / "skills/ajx/tests"))
NAME = "test_the_log_is_read_as_a_stream_and_may_come_late"


def follow(how):
    """How long tail -f takes to show a second line; None: not within 6 seconds."""
    with tempfile.TemporaryDirectory() as top:
        log, first, second = Path(top, "log"), "a" * 200 + "\n", "b" * 120 + "\n"
        log.write_text(first)
        p = subprocess.Popen(["tail", "-n", "+1", "-f", str(log)], stdout=subprocess.PIPE, stderr=subprocess.DEVNULL)
        got = bytearray()

        def read():
            while chunk := p.stdout.read1(65536):
                got.extend(chunk)
        reader = threading.Thread(target=read, daemon=True)
        reader.start()
        time.sleep(1)
        began = time.monotonic()
        if how == "cut, then write":
            log.write_text(first + second)
        elif how == "cut, 20 ms, write":
            with open(log, "w") as f:
                time.sleep(0.02)
                f.write(first + second)
        else:
            with open(log, "a") as f:
                f.write(second)
        while second.encode() not in got and time.monotonic() - began < 6:
            time.sleep(0.005)
        took = time.monotonic() - began if second.encode() in got else None
        p.kill(); p.wait(); reader.join(1); p.stdout.close()
        return took


def one(which):
    import importlib
    t = importlib.import_module({"old": "test_docker_truth_old", "new": "test_docker_truth"}[which])
    r = unittest.TestResult()
    t.CommandInAContainerTest(NAME).run(r)
    why = r.errors + r.failures
    return "ok" if not why else why[0][1].strip().splitlines()[-1][-100:]


if __name__ == "__main__":
    what, times, side = sys.argv[1], int(sys.argv[2]), int(sys.argv[3])
    if what == "tail":
        for how in ("cut, then write", "cut, 20 ms, write", "append"):
            with concurrent.futures.ThreadPoolExecutor(side) as pool:
                took = list(pool.map(follow, [how] * times))
            seen = sorted(x for x in took if x is not None)
            print(f"tail, {how}: missed {took.count(None)} of {times}; slowest seen {seen[-1] if seen else 0:.2f} s, over 1 s: {sum(x > 1 for x in seen)}", flush=True)
    else:
        with concurrent.futures.ProcessPoolExecutor(side) as pool:
            print(what, side, "at once:", dict(collections.Counter(pool.map(one, [what] * times))), flush=True)
