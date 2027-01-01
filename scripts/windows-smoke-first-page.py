#!/usr/bin/env python3
"""Start agents-managerd.exe like a double-click on a clean data directory and load its page in headless Edge.

Usage: windows-smoke-first-page.py <agents-managerd.exe> <screenshot.png>

Needs the playwright package and Microsoft Edge. The data directory in APPDATA is set aside first.
"""
import os
import pathlib
import re
import runpy
import shutil
import subprocess
import sys
import tempfile
import time

from playwright.sync_api import sync_playwright

smoke = runpy.run_path(str(pathlib.Path(__file__).with_name("windows-smoke.py")))
wait = smoke["wait"]


def main():
    sys.stdout.reconfigure(encoding="utf-8")
    built, shot = pathlib.Path(sys.argv[1]).resolve(), pathlib.Path(sys.argv[2]).resolve()
    root = pathlib.Path(tempfile.mkdtemp(prefix="am-first-page-"))
    exe = shutil.copy2(built, root / "agents-managerd.exe")
    os.chdir(root)
    data = pathlib.Path(os.environ["APPDATA"]) / "agents-manager"
    subprocess.run(["herdr", "--session", "agents-manager", "server", "stop"], capture_output=True, timeout=30)
    if data.exists():
        shutil.move(str(data), str(root / "earlier-data"))
    os.environ["AM_NO_BROWSER"] = "1"
    shot.parent.mkdir(parents=True, exist_ok=True)
    daemon = None
    try:
        with sync_playwright() as playwright:
            browser = playwright.chromium.launch(channel="msedge", headless=True)
            page = browser.new_page(viewport={"width": 1280, "height": 900})
            problems, answered = [], []
            page.on("console", lambda message: message.type == "error" and problems.append(f"console: {message.text} {message.location.get('url', '')}"))
            page.on("pageerror", lambda error: problems.append(f"page error: {error}"))
            page.on("requestfailed", lambda request: (request.resource_type == "script" or "ERR_ABORTED" not in str(request.failure)) and problems.append(f"request failed: {request.url.split('?')[0]} {request.failure}"))
            page.on("response", lambda response: answered.append((response.status, response.url.split("?")[0])))

            began = time.monotonic()
            daemon = smoke["Daemon"](exe, root / "serve.log")
            printed = wait("the address line", lambda: re.search(r"Agents Manager is at (http://[^\s(]+)", daemon.text()), 60)
            address = printed.group(1)
            page.goto(address, wait_until="domcontentloaded", timeout=30_000)
            try:
                page.locator(".onb-banner .onb-steps li").first.wait_for(state="visible", timeout=30_000)
                rendered = time.monotonic() - began
                page.wait_for_timeout(5_000)
            finally:
                page.screenshot(path=str(shot))
                print("requests:", sorted({f"{status} {url.removeprefix(address)}" for status, url in answered if "/assets/" not in url}))
                print("problems:", problems)
            steps = page.locator(".onb-banner .onb-steps > li").all_inner_texts()
            print(f"start to rendered page: {rendered:.1f}s at {address}")
            print("setup steps:", [" ".join(step.split())[:60] for step in steps])
            assert len(steps) >= 2, steps
            assert page.locator("input[type=password]").count() == 0, "the page asks for a token"
            assert (200, address + "/api/state") in answered, "the page never read the state, so it is not signed in"
            bad = [f"{status} {url}" for status, url in answered if status >= 400]
            known = address + "/api/push/presence"
            retried = [entry for entry in problems if entry.startswith("console:") and "status of 401" in entry and entry.endswith(" " + known)][:1]
            if retried:
                print("tolerated once: 401 on /api/push/presence (first call without a token, then retried)")
                problems.remove(retried[0])
                bad.remove(f"401 {known}")
            assert not problems and not bad, (problems, bad)
            browser.close()
        daemon.stop()
        print("first page: ok")
    finally:
        os.chdir(built.parent)
        subprocess.run(["herdr", "--session", "agents-manager", "server", "stop"], capture_output=True, timeout=30)
        if daemon:
            daemon.close()
            print(daemon.text()[-4000:])


if __name__ == "__main__":
    main()
