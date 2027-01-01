#!/usr/bin/env python3
"""Start agents-managerd.exe serve on Windows and drive it over HTTP.

Usage: windows-smoke.py <agents-managerd.exe> without-herdr|with-herdr|double-click|background

double-click starts the program without arguments, like Explorer does, with AM_NO_BROWSER set.

background runs a copy of the program from a folder with spaces and non-ASCII characters through start, status, stop and the
start-with-Windows switch. A real Windows sign-in cannot be tested here. It needs herdr.exe on the PATH.

with-herdr needs a real herdr.exe and claude on the PATH. Claude stays signed out: the bot only has to start and show its screen.
"""
import json
import os
import pathlib
import shutil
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
    for step in (host_shell, claude_bot):
        try:
            step(token)
        except Exception:
            failures.append(f"{step.__name__}:\n{traceback.format_exc()}")
    assert not failures, "\n".join(failures)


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


RUN_KEY = r"Software\Microsoft\Windows\CurrentVersion\Run"


def run_value():
    import winreg

    try:
        with winreg.OpenKey(winreg.HKEY_CURRENT_USER, RUN_KEY) as key:
            return winreg.QueryValueEx(key, "AgentsManager")[0]
    except FileNotFoundError:
        return None


def set_run_value(value):
    import winreg

    with winreg.CreateKey(winreg.HKEY_CURRENT_USER, RUN_KEY) as key:
        if value is not None:
            winreg.SetValueEx(key, "AgentsManager", 0, winreg.REG_SZ, value)
        elif run_value() is not None:
            winreg.DeleteValue(key, "AgentsManager")


def command(exe, *args, code=0):
    done = subprocess.run([exe, *args], stdin=subprocess.DEVNULL, capture_output=True, timeout=180)
    out = (done.stdout + done.stderr).decode("utf-8", "replace")
    print(f"$ {' '.join(args)} -> {done.returncode}\n{out}")
    assert done.returncode == code, (args, done.returncode, out)
    return out


def background(exe):
    folder = pathlib.Path(tempfile.mkdtemp(prefix="am bg ")) / "AG Man 測試"
    folder.mkdir()
    exe = str(shutil.copy(exe, folder / "agents-managerd.exe"))
    log = pathlib.Path(os.environ["APPDATA"]) / "agents-manager" / "agents-managerd.log"
    clean = "Agents Manager shut down cleanly"

    def log_text():
        return log.read_text("utf-8", "replace")

    def healthy():
        return request("GET", "/api/healthz", timeout=5)[0] == 200

    def down():
        try:
            request("GET", "/api/healthz", timeout=5)
        except OSError:
            return True
        return False

    def panes(token):
        return [shell["pane_id"] for shell in ok("GET", "/api/hosts/local/shells", token=token)["shells"]]

    try:
        shell = subprocess.run(
            ["powershell", "-NoProfile", "-Command", "& $env:AM_SMOKE_EXE start; exit $LASTEXITCODE"],
            env={**os.environ, "AM_SMOKE_EXE": exe},
            creationflags=subprocess.CREATE_NEW_CONSOLE,
            stdin=subprocess.DEVNULL, capture_output=True, timeout=180,
        )
        assert shell.returncode == 0, shell
        time.sleep(3)
        assert healthy(), "the daemon must outlive the shell and console that started it"
        assert "running in the background" in command(exe, "status")
        assert "already running in the background" in command(exe, "start")
        assert log_text().count("Windows 啟動檢查") == 1, "a second start must not start a second daemon"

        token = session()
        pane = ok("POST", "/api/hosts/local/shells", {"cwd": str(pathlib.Path.home())}, token)["pane_id"]
        assert "Bots keep running in herdr" in command(exe, "stop")
        assert down() and clean in log_text(), log_text()[-2000:]
        assert "not running" in command(exe, "status", code=1)
        command(exe, "stop")
        command(exe, "start")
        token = session()
        wait("the pane from before the stop", lambda: pane in panes(token), 60)
        ok("DELETE", f"/api/hosts/local/shells/{pane}?confirm=true", token=token)

        state = ok("GET", "/api/windows/background", token=token)
        assert state["mode"] == "background" and state["autostart"] == "off", state
        state = ok("PUT", "/api/windows/background/autostart", {"enabled": True}, token)
        written = run_value()
        assert state["autostart"] == "on" and written == f'"{exe}" start --at-sign-in', (state, written)
        ok("POST", "/api/windows/background/stop", {}, token)
        wait("the stop from the web UI", down, 90)
        wait("the background process to exit", lambda: subprocess.run([exe, "status"], capture_output=True, timeout=60).returncode == 1, 90)
        assert log_text().count(clean) == 2, log_text()[-2000:]

        assert subprocess.run(written, stdin=subprocess.DEVNULL, timeout=60).returncode == 0, written
        wait("the daemon started by the Run value", healthy, 120)
        assert "running in the background" in command(exe, "status")

        token = session()
        state = ok("PUT", "/api/windows/background/autostart", {"enabled": False}, token)
        assert state["autostart"] == "off" and run_value() is None, (state, run_value())
        set_run_value(r'"C:\gone\agents-managerd.exe" start --at-sign-in')
        state = ok("GET", "/api/windows/background", token=token)
        assert state["autostart"] == "stale" and state["autostart_path_exists"] is False, state
        assert "no longer exists" in command(exe, "status")
        command(exe, "stop")
    finally:
        set_run_value(None)
        subprocess.run([exe, "stop"], capture_output=True, timeout=180)
        if log.exists():
            print(log_text()[-6000:])
    print("background: ok")


def main():
    sys.stdout.reconfigure(encoding="utf-8")
    exe, mode = sys.argv[1:]
    if mode == "background":
        os.environ["AM_NO_BROWSER"] = "1"
        background(exe)
        return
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
