#!/usr/bin/env python3
"""Drive one AJX page in headless Chromium and keep proof of what it showed.

Called only through `verify-ajx browser RUN LABEL TARGET [--timeout N] STEP...`,
which chooses the evidence folder, the label and the target itself. TARGET is a trial
folder with a running console (its link is read from .ajx-console/server.json)
or an .html file. Steps run in order:

  tab=NAME              select the tab whose name starts with this (Plan, Live, Results, Activity)
  click=ROLE:NAME       click by role and exact accessible name, e.g. click=button:Check and start
  fill=ROLE:NAME:VALUE  fill a field found by role and exact accessible name
  press=KEY             press a key, e.g. press=Escape
  wait=TEXT             wait until this text is visible (see --timeout)
  gone=TEXT             wait until this text is no longer visible
  snap=NAME             save the page's accessibility tree as LABEL-NAME.aria.txt
  shot=NAME             save a full-page screenshot as LABEL-NAME.png

Nothing but 127.0.0.1 can be reached. Every other address is sent to a proxy
that this script runs on 127.0.0.1 for the length of the drive; it answers no
request, it only writes down what was asked for. No name is looked up, and
WebRTC may not go around the proxy. What the proxy saw is listed, once each, in
LABEL.requests.txt and makes the exit code 4: these pages are meant to work
without the network. A WebRTC attempt (STUN, TURN) is stopped inside the
browser before it reaches the proxy, so it is blocked but NOT listed.

NAME takes letters, digits, . - and _ only. No file already in the evidence is
ever overwritten, and nothing is written through a link.
Errors the page logs go to LABEL.console-errors.txt and make the exit code 5.
Exit codes, first match wins: 3 a step failed (LABEL-failed.png shows the page),
4 the page asked for something off this machine, 5 the page logged an error,
0 none of these.
"""
import argparse
import json
import pathlib
import re
import os
import socketserver
import sys
import threading
import urllib.parse


def main():
    ap = argparse.ArgumentParser(description=__doc__, formatter_class=argparse.RawDescriptionHelpFormatter,
                                 allow_abbrev=False)
    ap.add_argument("--evidence", required=True, type=pathlib.Path)
    ap.add_argument("--label", required=True)
    ap.add_argument("--target", required=True, type=pathlib.Path)
    ap.add_argument("--timeout", type=float, default=120, help="seconds a wait may take (default 120)")
    ap.add_argument("steps", nargs="*")
    args = ap.parse_args()

    verbs = ("tab", "click", "fill", "press", "wait", "gone", "snap", "shot")
    for step in args.steps:
        if step.partition("=")[0] not in verbs or "=" not in step:
            ap.error(f"unknown step: {step}")

    out = lambda name: args.evidence / f"{args.label}{name}"
    # Refuse, before anything runs, a name that could leave the evidence
    # folder or land on a file that is already there.
    planned = [out(".steps.txt"), out(".requests.txt"), out(".console-errors.txt"), out("-failed.png")]
    for step in args.steps:
        verb, _, rest = step.partition("=")
        if verb in ("snap", "shot"):
            if not re.fullmatch(r"[A-Za-z0-9_.-]+", rest) or rest in (".", ".."):
                ap.error(f"{step}: the name takes letters, digits, . - and _ only")
            planned.append(out(f"-{rest}.aria.txt" if verb == "snap" else f"-{rest}.png"))
    for path in planned:
        # is_symlink: a link that points at nothing "does not exist", yet a
        # write would go through it.
        if path.exists() or path.is_symlink() or planned.count(path) > 1:
            ap.error(f"{path.name} is already in the evidence (or is a link there) or named twice: pick another label or name")

    def save(path, data):
        """Write a new file; never over a file and never through a link."""
        fd = os.open(path, os.O_WRONLY | os.O_CREAT | os.O_EXCL | getattr(os, "O_NOFOLLOW", 0), 0o644)
        with os.fdopen(fd, "wb") as fh:
            fh.write(data if isinstance(data, bytes) else data.encode())

    def local(u):
        parts = urllib.parse.urlsplit(u)
        if parts.scheme in ("http", "ws"):
            return parts.hostname == "127.0.0.1"
        return parts.scheme in ("file", "data", "blob", "about")

    if args.target.is_dir():
        url = json.loads((args.target / ".ajx-console" / "server.json").read_text())["url"]
        if not local(url):
            ap.error(f"server.json names a page that is not on 127.0.0.1: {url}")
    else:
        url = args.target.resolve().as_uri()
    outside, problems, log = [], [], []

    class Recorder(socketserver.StreamRequestHandler):
        """The proxy every non-127.0.0.1 request ends at: note it, refuse it."""

        def handle(self):
            try:
                self.connection.settimeout(5)
                words = self.rfile.readline(4096).decode("latin-1").split()
                if len(words) >= 2:
                    asked = f"{words[0]} {words[1]}"
                    if asked not in outside:
                        outside.append(asked)
                self.wfile.write(b"HTTP/1.1 502 Blocked by verify-ajx\r\nConnection: close\r\nContent-Length: 0\r\n\r\n")
            except OSError:
                pass

    class Proxy(socketserver.ThreadingTCPServer):
        daemon_threads = True

    # Imported here, not at the top: every refusal above works without Playwright.
    from playwright.sync_api import Error, sync_playwright

    proxy = Proxy(("127.0.0.1", 0), Recorder)
    threading.Thread(target=proxy.serve_forever, daemon=True).start()
    with sync_playwright() as p:
        # Redirects, beacons, WebSockets and names all end at the recorder.
        # "<-loopback>" drops the browser's built-in exceptions (all of
        # 127.0.0.0/8 and the link-local ranges), so 127.0.0.1 is the only
        # address reached directly. No name is ever looked up.
        browser = p.chromium.launch(
            args=[f"--proxy-server=http://127.0.0.1:{proxy.server_address[1]}",
                  "--proxy-bypass-list=<-loopback>;127.0.0.1",
                  "--host-resolver-rules=MAP * ~NOTFOUND, EXCLUDE 127.0.0.1",
                  "--force-webrtc-ip-handling-policy=disable_non_proxied_udp",
                  "--webrtc-ip-handling-policy=disable_non_proxied_udp"],
        )
        context = browser.new_context(viewport={"width": 1280, "height": 900})
        page = context.new_page()
        page.set_default_timeout(args.timeout * 1000)
        page.on("console", lambda m: problems.append(m.text) if m.type == "error" else None)
        page.on("pageerror", lambda e: problems.append(str(e)))
        failed = None
        try:
            step = "open the page"
            page.goto(url)
            # Not "networkidle": the console page keeps polling its server.
            page.locator("h1, [role=tab]").first.wait_for(state="visible")
            for step in args.steps:
                verb, _, rest = step.partition("=")
                if verb == "tab":
                    # A tab can carry a count after its name ("Results1 report(s) ready").
                    page.get_by_role("tab", name=re.compile("^" + re.escape(rest))).click()
                elif verb == "click":
                    role, _, name = rest.partition(":")
                    page.get_by_role(role, name=name, exact=True).first.click()
                elif verb == "fill":
                    role, name, value = rest.split(":", 2)
                    page.get_by_role(role, name=name, exact=True).first.fill(value)
                elif verb == "press":
                    page.keyboard.press(rest)
                elif verb == "wait":
                    page.get_by_text(rest).first.wait_for(state="visible")
                elif verb == "gone":
                    page.get_by_text(rest).first.wait_for(state="hidden")
                elif verb == "snap":
                    save(out(f"-{rest}.aria.txt"), page.locator("body").aria_snapshot() + "\n")
                elif verb == "shot":
                    save(out(f"-{rest}.png"), page.screenshot(full_page=True))
                log.append(f"ok   {step}")
        except Error as exc:
            failed = f"FAIL {step}: {str(exc).splitlines()[0]}"
            log.append(failed)
            save(out("-failed.png"), page.screenshot(full_page=True))
        browser.close()
    proxy.shutdown()

    save(out(".steps.txt"), "\n".join(log) + "\n")
    save(out(".requests.txt"), "".join(u + "\n" for u in outside) or "none left 127.0.0.1\n")
    save(out(".console-errors.txt"), "".join(t + "\n" for t in problems) or "none\n")
    print("\n".join(log))
    print(f"requests outside this machine: {len(outside)}; page errors: {len(problems)}")
    if failed:
        return 3
    if outside:
        return 4
    return 5 if problems else 0


if __name__ == "__main__":
    sys.exit(main())
