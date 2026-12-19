#!/usr/bin/env python3
"""Drive one AJX page in headless Chromium and keep proof of what it showed.

Called through `verify-ajx browser RUN LABEL TARGET STEP...`. TARGET is a trial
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

Nothing but 127.0.0.1 can be reached: the browser is given a proxy that does not
exist for every other address, and WebRTC may not go around it. A request to
another address is listed in LABEL.requests.txt and makes the exit code 4: these pages are meant to work
without the network. NAME takes letters, digits, . - and _ only, and no file
already in the evidence is ever overwritten.
Errors the page logs go to LABEL.console-errors.txt and make the exit code 5.
Exit codes: 0 done, 3 a step failed (LABEL-failed.png shows the page), 4 the page
asked the network, 5 the page logged an error.
"""
import argparse
import json
import pathlib
import re
import sys
import urllib.parse

from playwright.sync_api import Error, sync_playwright


def main():
    ap = argparse.ArgumentParser(description=__doc__, formatter_class=argparse.RawDescriptionHelpFormatter)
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
        if path.exists() or planned.count(path) > 1:
            ap.error(f"{path.name} is already in the evidence or named twice: pick another label or name")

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

    def gate(route):
        if local(route.request.url):
            route.continue_()
        else:
            outside.append(route.request.url)
            route.abort()

    with sync_playwright() as p:
        # Everything but 127.0.0.1 goes to a proxy on a closed local port, so
        # redirects, WebSockets and the like fail on this machine. The route
        # below only adds a clear record for the requests it sees.
        # "<-loopback>" drops the browser's built-in exceptions (all of
        # 127.0.0.0/8 and the link-local ranges), so 127.0.0.1 is the only
        # address reached directly. No name is ever looked up.
        browser = p.chromium.launch(
            args=["--proxy-server=http://127.0.0.1:9",
                  "--proxy-bypass-list=<-loopback>;127.0.0.1",
                  "--host-resolver-rules=MAP * ~NOTFOUND, EXCLUDE 127.0.0.1",
                  "--force-webrtc-ip-handling-policy=disable_non_proxied_udp",
                  "--webrtc-ip-handling-policy=disable_non_proxied_udp"],
        )
        context = browser.new_context(viewport={"width": 1280, "height": 900})
        context.route("**/*", gate)  # every page and popup of this drive
        context.on("request", lambda r: None if local(r.url) or r.url in outside else outside.append(r.url))
        page = context.new_page()
        page.set_default_timeout(args.timeout * 1000)
        page.on("websocket", lambda w: None if local(w.url) else outside.append(w.url))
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
                    out(f"-{rest}.aria.txt").write_text(page.locator("body").aria_snapshot() + "\n")
                elif verb == "shot":
                    page.screenshot(path=str(out(f"-{rest}.png")), full_page=True)
                log.append(f"ok   {step}")
        except Error as exc:
            failed = f"FAIL {step}: {str(exc).splitlines()[0]}"
            log.append(failed)
            page.screenshot(path=str(out("-failed.png")), full_page=True)
        browser.close()

    out(".steps.txt").write_text("\n".join(log) + "\n")
    out(".requests.txt").write_text("".join(u + "\n" for u in outside) or "none left 127.0.0.1\n")
    out(".console-errors.txt").write_text("".join(t + "\n" for t in problems) or "none\n")
    print("\n".join(log))
    print(f"requests outside this machine: {len(outside)}; page errors: {len(problems)}")
    if failed:
        return 3
    if outside:
        return 4
    return 5 if problems else 0


if __name__ == "__main__":
    sys.exit(main())
