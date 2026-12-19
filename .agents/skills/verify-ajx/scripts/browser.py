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

Every request that leaves 127.0.0.1 is listed in LABEL.requests.txt and makes
the exit code 4: these pages are meant to work without the network.
Errors the page logs go to LABEL.console-errors.txt and make the exit code 5.
Exit codes: 0 done, 3 a step failed (LABEL-failed.png shows the page), 4 the page
asked the network, 5 the page logged an error.
"""
import argparse
import json
import pathlib
import re
import sys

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

    if args.target.is_dir():
        url = json.loads((args.target / ".ajx-console" / "server.json").read_text())["url"]
    else:
        url = args.target.resolve().as_uri()
    out = lambda name: args.evidence / f"{args.label}{name}"
    outside, problems, log = [], [], []

    def local(u):
        return u.startswith(("http://127.0.0.1:", "file:", "data:", "blob:", "about:"))

    with sync_playwright() as p:
        browser = p.chromium.launch()
        page = browser.new_page(viewport={"width": 1280, "height": 900})
        page.set_default_timeout(args.timeout * 1000)
        page.on("request", lambda r: None if local(r.url) else outside.append(r.url))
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
