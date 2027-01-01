#!/usr/bin/env python3
"""Start agents-managerd.exe serve on Windows and drive it over HTTP.

Usage: windows-smoke.py <agents-managerd.exe> without-herdr|with-herdr|double-click

double-click starts the program without arguments, like Explorer does, with AM_NO_BROWSER set.

with-herdr needs a real herdr.exe and claude on the PATH. Claude stays signed out: the bot only has to start and show its screen.
"""
import json
import os
import pathlib
import signal
import socket
import subprocess
import sys
import tempfile
import time
import traceback
import urllib.error
import urllib.request

BASE = "http://127.0.0.1:7788"
daemons = []
RESTARTS = 30


def request(method, path, body=None, token=None, timeout=90):
    headers = {"Content-Type": "application/json"}
    if token:
        headers["X-AM-Token"] = token
    data = None if body is None else json.dumps(body).encode()
    req = urllib.request.Request(BASE + path, data=data, headers=headers, method=method)
    try:
        with urllib.request.urlopen(req, timeout=timeout) as res:
            return res.status, res.read().decode("utf-8", "replace")
    except urllib.error.HTTPError as error:
        return error.code, error.read().decode("utf-8", "replace")
    except ConnectionError as error:
        report_drop(f"{method} {path}", error)
        raise


def report_drop(what, error):
    time.sleep(2)
    try:
        with urllib.request.urlopen(BASE + "/api/healthz", timeout=5) as res:
            after = res.status
    except OSError as again:
        after = again
    codes = [daemon.proc.poll() for daemon in daemons]
    print(f"dropped connection: {what}: {error!r}; serve exit codes: {codes}; healthz 2s later: {after}", flush=True)


def ok(method, path, body=None, token=None):
    status, text = request(method, path, body, token)
    assert 200 <= status < 300, f"{method} {path} -> {status}: {text[:2000]}"
    return json.loads(text)


def wait(what, check, seconds=60):
    deadline = time.monotonic() + seconds
    last = None
    while time.monotonic() < deadline:
        try:
            last = check()
            if last:
                return last
        except OSError as error:
            last = error
        time.sleep(0.5)
    raise AssertionError(f"timed out waiting for {what}: {last!r}")


class Daemon:
    def __init__(self, exe, log, *args):
        self.log = log
        self.out = open(log, "wb")
        self.proc = subprocess.Popen([exe, *args], stdin=subprocess.DEVNULL, stdout=self.out, stderr=subprocess.STDOUT, creationflags=subprocess.CREATE_NEW_PROCESS_GROUP)
        daemons.append(self)

    def text(self):
        return self.log.read_text("utf-8", "replace")

    def wait_healthy(self):
        def healthy():
            assert self.proc.poll() is None, f"serve exited with {self.proc.returncode}"
            return request("GET", "/api/healthz", timeout=5)[0] == 200

        wait("/api/healthz", healthy)
        wait("the startup list", lambda: "Windows 啟動檢查" in self.text())

    def stop(self):
        self.proc.send_signal(signal.CTRL_BREAK_EVENT)
        code = self.proc.wait(60)
        assert code == 0, f"serve did not shut down cleanly: {code}"

    def close(self):
        if self.proc.poll() is None:
            self.proc.kill()
            self.proc.wait(30)
        self.out.close()


def session():
    return ok("GET", "/api/session")["token"]


def without_herdr(exe, daemon):
    wait("the startup list", lambda: "Windows 啟動檢查" in daemon.text())
    text = daemon.text()
    assert "[缺少] herdr" in text and "winget install --id Herdr.Herdr -e" in text, "herdr must be reported missing"
    status, page = request("GET", "/")
    assert status == 200 and "<div id=\"root\">" in page, f"web UI: {status} {page[:300]}"
    token = session()
    state = ok("GET", "/api/state", token=token)
    assert state["platform"] == "windows" and state["connected"] is False, state
    status, text = request("POST", "/api/hosts", {"name": "far", "ssh": "user@example.invalid"}, token)
    assert status == 422 and "unsupported_on_windows" in text, (status, text)
    second = subprocess.run([exe, "serve"], capture_output=True, timeout=120)
    assert second.returncode != 0, "a second daemon must not share the data directory"
    data = pathlib.Path(os.environ["APPDATA"]) / "agents-manager"
    acl = subprocess.run(["icacls", str(data / "ui-token")], capture_output=True, text=True).stdout
    print(acl)
    assert "Everyone" not in acl and "BUILTIN\\Users" not in acl, acl


def with_herdr(_exe, daemon):
    wait("the startup list", lambda: "Windows 啟動檢查" in daemon.text())
    assert "[正常] herdr" in daemon.text(), "herdr must be reported ready"
    token = session()
    state = ok("GET", "/api/state", token=token)
    assert state["connected"] is True, state
    failures = []
    for step in (host_shell, restarted_claude_bot):
        try:
            step(token)
        except Exception:
            failures.append(f"{step.__name__}:\n{traceback.format_exc()}")
    assert not failures, "\n".join(failures)


def restarted_claude_bot(token):
    bot = claude_bot(token)
    failed = []
    for round_number in range(1, RESTARTS + 1):
        began = time.monotonic()
        status, text = request("POST", f"/api/bots/{bot}/start", {}, token, timeout=180)
        started = time.monotonic()
        stopped_status, stopped_text = request("POST", f"/api/bots/{bot}/stop", {}, token, timeout=180)
        print(f"restart {round_number}/{RESTARTS}: start {status} in {started - began:.1f}s, stop {stopped_status} in {time.monotonic() - started:.1f}s", flush=True)
        if status >= 300 or stopped_status >= 300:
            failed.append(f"{round_number}: {text[:300]} {stopped_text[:300]}")
    assert not failed, f"{len(failed)}/{RESTARTS} restarts failed: " + " | ".join(failed)


def host_shell(token):
    pane = ok("POST", "/api/hosts/local/shells", {"cwd": str(pathlib.Path.home())}, token)["pane_id"]
    shells = ok("GET", "/api/hosts/local/shells", token=token)["shells"]
    assert any(shell["pane_id"] == pane for shell in shells), shells
    url = f"/api/hosts/local/shells/{pane}"
    ok("POST", f"{url}/text", {"text": "echo am-smoke-$(40+2)"}, token)

    def echoed():
        return "am-smoke-42" in json.dumps(ok("GET", f"{url}/terminal", token=token))

    wait("the shell output", echoed, 30)
    ok("DELETE", f"{url}?confirm=true", token=token)


def claude_bot(token):
    work = pathlib.Path(tempfile.mkdtemp(prefix="am-smoke-", dir=pathlib.Path.home()))
    listed = ok("GET", f"/api/fs/dirs?path={urllib.request.quote(str(work.parent))}", token=token)
    assert any(entry["name"] == work.name for entry in listed["entries"]), listed
    project = ok("POST", "/api/projects", {"path": str(work), "label": "smoke"}, token)
    project_id = project.get("project_id") or project["id"]
    bot = ok("POST", f"/api/projects/{project_id}/bots", {"name": "smoke", "kind": "claude"}, token)["bot_id"]
    status, text = request("POST", f"/api/bots/{bot}/start", {}, token, timeout=180)
    print("start:", status, text[:1500])

    def screen():
        status, text = request("GET", f"/api/bots/{bot}/terminal", token=token)
        return status == 200 and len(json.loads(text).get("text", "").strip()) > 40 and json.loads(text)["text"]

    print(wait("the claude screen", screen, 60))
    ok("POST", f"/api/bots/{bot}/stop", {}, token)
    return bot


def double_click(exe, daemon):
    wait("the address line", lambda: "Agents Manager is at http://127.0.0.1:7788" in daemon.text())
    second = subprocess.run([exe], stdin=subprocess.DEVNULL, capture_output=True, timeout=60)
    assert second.returncode == 0 and b"already running" in second.stdout, second
    assert daemon.proc.poll() is None and request("GET", "/api/healthz")[0] == 200, "the first daemon must survive"


def other_program_on_the_port(exe):
    with socket.create_server(("127.0.0.1", 7788)):
        failed = subprocess.run([exe], stdin=subprocess.DEVNULL, capture_output=True, timeout=60)
    print(failed.stderr.decode("utf-8", "replace"))
    assert failed.returncode == 1 and b"used by another program" in failed.stderr, failed


def main():
    sys.stdout.reconfigure(encoding="utf-8")
    exe, mode = sys.argv[1:]
    scenario = {"without-herdr": without_herdr, "with-herdr": with_herdr, "double-click": double_click}[mode]
    log = pathlib.Path(tempfile.gettempdir()) / f"agents-managerd-{mode}.log"
    args = ["serve"]
    if mode == "double-click":
        os.environ["AM_NO_BROWSER"] = "1"
        other_program_on_the_port(exe)
        args = []
    daemon = Daemon(exe, log, *args)
    try:
        daemon.wait_healthy()
        scenario(exe, daemon)
        daemon.stop()
        print(f"{mode}: ok")
    finally:
        daemon.close()
        print(daemon.text())


if __name__ == "__main__":
    main()
