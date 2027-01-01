#!/usr/bin/env python3
"""Sign an identity in and out through a Windows daemon's local shell, with a stand-in codex and agy on the PATH.

Usage: windows-smoke-login.py <agents-managerd.exe>

Needs herdr and codex on the PATH. A pane does not take the daemon's PATH, so the stand-in codex takes the real one's
place in its folder until the script ends. No real CLI is signed in.
"""
import os
import pathlib
import runpy
import shutil
import subprocess
import sys
import tempfile

smoke = runpy.run_path(str(pathlib.Path(__file__).with_name("windows-smoke.py")))
ok = smoke["ok"]
wait = smoke["wait"]

STANDIN = """import os, sys
sys.stdout.reconfigure(encoding="utf-8")
if sys.argv[1:] == ["--version"]:
    print("9.9.9")
else:
    print("STANDIN home=<" + os.environ.get("CODEX_HOME", "") + "> args=<" + "|".join(sys.argv[1:]) + ">")
"""


def main():
    sys.stdout.reconfigure(encoding="utf-8")
    exe = sys.argv[1]
    folder = pathlib.Path(shutil.which("codex")).parent
    root = pathlib.Path(tempfile.mkdtemp(prefix="am-login-"))
    (root / "standin.py").write_text(STANDIN, encoding="utf-8")
    parked = [(folder / name, folder / f"parked-{name}") for name in ("codex", "codex.cmd", "codex.ps1", "codex.exe") if (folder / name).is_file()]
    for shown, hidden in parked:
        shown.rename(hidden)
    standins = [folder / "codex.cmd"]
    if not shutil.which("agy"):
        standins.append(folder / "agy.cmd")
    for standin in standins:
        standin.write_text(f'@"{sys.executable}" "{root / "standin.py"}" %*\n', encoding="mbcs")

    codex_home = root / "co dex o'neil é"
    agy_home = root / "ag y o'neil é"
    token_file = agy_home / ".gemini" / "antigravity-cli" / "antigravity-oauth-token"
    token_file.parent.mkdir(parents=True)
    codex_home.mkdir()

    daemon = smoke["Daemon"](exe, pathlib.Path(tempfile.gettempdir()) / "agents-managerd-login.log", "serve")
    try:
        daemon.wait_healthy()
        token = smoke["session"]()
        wait("herdr", lambda: ok("GET", "/api/state", token=token)["connected"])
        ok("POST", "/api/identities", {"name": "smoke-codex", "kind": "codex", "env": {"CODEX_HOME": str(codex_home)}}, token)
        ok("POST", "/api/identities", {"name": "smoke-agy", "kind": "agy", "env": {"HOME": str(agy_home)}}, token)
        ok("POST", "/api/hosts/local/tools/refresh", {}, token)
        for op, args in (("login", "login|--device-auth"), ("logout", "logout")):
            check_shell(token, op, f"STANDIN home=<{codex_home}> args=<{args}>")
        token_file.write_text("stand-in", encoding="utf-8")
        ok("POST", "/api/hosts/local/identities/smoke-agy/logout", {}, token)
        wait("the agy stand-in token to be removed", lambda: not token_file.exists(), 30)
        daemon.stop()
        print("login: ok")
    finally:
        daemon.close()
        print(daemon.text())
        for standin in standins:
            standin.unlink()
        for shown, hidden in parked:
            hidden.rename(shown)


def check_shell(token, op, expected):
    pane = ok("POST", f"/api/hosts/local/identities/smoke-codex/{op}", {}, token)["pane_id"]
    url = f"/api/hosts/local/shells/{pane}"
    screen = ""

    def shows(text):
        nonlocal screen
        screen = ok("GET", url + "/terminal", token=token).get("text", "")
        return text in screen.replace("\r", "").replace("\n", "")

    try:
        wait(f"the {op} stand-in output", lambda: shows(expected), 10)
        ok("POST", url + "/text", {"text": '"AM_" + "AFTER=<$env:CODEX_HOME>"'}, token)
        wait(f"the variable to be gone after {op}", lambda: shows("AM_AFTER=<>"), 10)
    finally:
        print(f"{op} pane:\n{screen[-1500:]}", flush=True)


if __name__ == "__main__":
    main()
