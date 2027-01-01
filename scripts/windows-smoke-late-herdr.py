#!/usr/bin/env python3
"""Install herdr and claude while agents-managerd.exe serve runs: "check again" must find both without a restart.

Usage: windows-smoke-late-herdr.py <agents-managerd.exe>

Needs herdr and claude on the PATH. The daemon starts without their directories; they then show up where installers
put them, in the user's Path in the registry.
"""
import json
import os
import re
import pathlib
import runpy
import shutil
import subprocess
import sys
import tempfile
import time
import winreg

smoke = runpy.run_path(str(pathlib.Path(__file__).with_name("windows-smoke.py")))
ok = smoke["ok"]
ROUNDS = 10


def same(a, b):
    return os.path.normcase(os.path.normpath(a)) == os.path.normcase(os.path.normpath(b))


def set_user_path(value, kind=winreg.REG_EXPAND_SZ):
    with winreg.OpenKey(winreg.HKEY_CURRENT_USER, "Environment", 0, winreg.KEY_SET_VALUE) as key:
        if value is None:
            winreg.DeleteValue(key, "Path")
        else:
            winreg.SetValueEx(key, "Path", 0, kind, value)


def user_path():
    try:
        with winreg.OpenKey(winreg.HKEY_CURRENT_USER, "Environment") as key:
            return winreg.QueryValueEx(key, "Path")
    except FileNotFoundError:
        return None, winreg.REG_EXPAND_SZ


def recheck(token):
    tools = ok("POST", "/api/hosts/local/tools/refresh", {}, token)["tools"]
    state = ok("GET", "/api/state", token=token)
    local = next(host for host in state["hosts"] if host["name"] == "local")
    print("recheck:", state["connected"], local["herdr"], tools["claude"])
    return state["connected"], local["herdr"], tools["claude"]["installed"]


def start_herdr_by_recheck(daemon, token, herdr_dir, user):
    try:
        connected, herdr, claude = recheck(token)
        assert (connected, herdr["cli_version"], claude) == (False, None, False), "nothing is installed yet"
        set_user_path(os.pathsep.join([*user, herdr_dir]))
        connected, herdr, claude = recheck(token)
        assert connected and herdr["cli_version"] and herdr["server_version"], "herdr must be found, started and connected"
        assert not claude
    except OSError as error:
        time.sleep(2)
        try:
            after = smoke["request"]("GET", "/api/healthz", timeout=5)
        except OSError as again:
            after = again
        print(f"request failed: {error!r}; serve exit code: {daemon.proc.poll()}; healthz 2s later: {after}", flush=True)
        raise


def report_pane_claude(token):
    pane = ok("POST", "/api/hosts/local/shells", {"cwd": str(pathlib.Path.home())}, token)["pane_id"]
    url = f"/api/hosts/local/shells/{pane}"
    ok("POST", f"{url}/text", {"text": '$o = claude --version 2>&1 | Out-String; "CLV=" + $o.Trim() + " rc=" + $LASTEXITCODE; (Get-Command claude).Source'}, token)

    def done():
        status, text = smoke["request"]("GET", f"{url}/terminal", token=token)
        return status == 200 and re.search(r"rc=-?\d", text) and text

    print("pane claude:", json.loads(smoke["wait"]("the pane claude report", done, 40)).get("text", "")[-1500:], flush=True)
    ok("DELETE", f"{url}?confirm=true", token=token)


def main():
    sys.stdout.reconfigure(encoding="utf-8")
    exe = sys.argv[1]
    source = pathlib.Path(shutil.which("herdr")).parent
    npm = pathlib.Path(shutil.which("claude")).parent
    herdr_exe = str(source / "herdr.exe")
    subprocess.run([herdr_exe, "--session", "agents-manager", "server", "stop"], capture_output=True, timeout=30)

    root = pathlib.Path(tempfile.mkdtemp(prefix="am-late-"))
    os.environ["AM_LATE_ROOT"] = str(root)
    hidden = [(npm / name, npm / name.replace("claude", "late-claude")) for name in ("claude", "claude.cmd", "claude.ps1") if (npm / name).is_file()]
    for shown, parked in hidden:
        shown.rename(parked)
    if (npm / "late-claude.cmd").is_file():
        shim = (npm / "late-claude.cmd").read_bytes().replace(b"%~dp0", f"{npm}\\".encode())
        (root / "claude.cmd").write_bytes(shim)
    if (npm / "late-claude.ps1").is_file():
        script, count = re.subn(rb"\$basedir\s*=\s*Split-Path[^\r\n]*", lambda _: f'$basedir="{npm}"'.encode(), (npm / "late-claude.ps1").read_bytes())
        assert count, "the npm claude.ps1 shim has no $basedir line to relocate"
        (root / "claude.ps1").write_bytes(script)
    os.environ["PATH"] = os.pathsep.join(d for d in os.environ["PATH"].split(os.pathsep) if d and not same(d, str(source)))
    assert shutil.which("herdr") is None and shutil.which("claude") is None

    def stop_herdr(**kwargs):
        subprocess.run([herdr_exe, "--session", "agents-manager", "server", "stop"], timeout=30, **kwargs)

    before, kind = user_path()
    user = [part for part in (before or "").split(os.pathsep) if part]
    daemon = None
    try:
        for round_number in range(1, ROUNDS + 1):
            set_user_path(before, kind)
            daemon = smoke["Daemon"](exe, pathlib.Path(tempfile.gettempdir()) / "agents-managerd-late-herdr.log", "serve")
            daemon.wait_healthy()
            token = smoke["session"]()
            start_herdr_by_recheck(daemon, token, str(source), user)
            print(f"start {round_number}/{ROUNDS}: ok", flush=True)
            if round_number < ROUNDS:
                daemon.stop()
                daemon.close()
                stop_herdr(check=True)

        set_user_path(os.pathsep.join([*user, str(source), "%AM_LATE_ROOT%"]))
        assert recheck(token)[2], "claude must be found through an expanded registry variable"
        try:
            smoke["claude_bot"](token)
        except Exception:
            report_pane_claude(token)
            raise

        stop_herdr(check=True)
        smoke["wait"]("the dropped connection", lambda: not ok("GET", "/api/state", token=token)["connected"])
        connected, herdr, _ = recheck(token)
        assert connected and herdr["cli_version"], "check again must start a stopped herdr server"
        daemon.stop()
        print("late-herdr: ok")
    finally:
        set_user_path(before, kind)
        for shown, parked in hidden:
            parked.rename(shown)
        if daemon:
            daemon.close()
            print(daemon.text())


if __name__ == "__main__":
    main()
