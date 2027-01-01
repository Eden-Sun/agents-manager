#!/usr/bin/env python3
import json
import os
import pathlib
import runpy
import shutil
import subprocess
import sys
import tempfile
import time
import urllib.error

smoke = runpy.run_path(str(pathlib.Path(__file__).with_name("windows-smoke.py")))
ok = smoke["ok"]
wait = smoke["wait"]

STANDIN_CLAUDE_GO = """package main

import (
\t"fmt"
\t"os"
\t"path/filepath"
\t"strings"
\t"time"
)

func main() {
\targs := os.Args[1:]
\tif len(args) == 1 && args[0] == "--version" {
\t\tfmt.Println("9.9.9")
\t\treturn
\t}
\tdir := os.Getenv("CLAUDE_CONFIG_DIR")
\tfmt.Printf("STANDIN home=<%s> args=<%s>\\n", dir, strings.Join(args, "|"))
\tstopFile := __STOP_FILE__
\tdeadline := time.Now().Add(90 * time.Second)
\tfor time.Now().Before(deadline) {
\t\tif _, err := os.Stat(stopFile); err == nil {
\t\t\tif dir != "" {
\t\t\t\t_ = os.WriteFile(filepath.Join(dir, ".credentials.json"), []byte("{}"), 0o600)
\t\t\t}
\t\t\treturn
\t\t}
\t\ttime.Sleep(250 * time.Millisecond)
\t}
}
"""

STANDIN_CODEX_JS = """const fs = require("fs");
const path = require("path");
const args = process.argv.slice(2);
if (args.length === 1 && args[0] === "--version") {
  console.log("9.9.9");
  process.exit(0);
}
const home = process.env.CODEX_HOME || "";
console.log("STANDIN home=<" + home + "> args=<" + args.join("|") + ">");
const cancelFile = __CANCEL_FILE__;
const holdFile = __HOLD_FILE__;
const stopFile = __STOP_FILE__;
if (args[0] === "login" && fs.existsSync(cancelFile)) {
  setTimeout(() => process.exit(1), 2000);
} else if (args[0] === "login" && fs.existsSync(holdFile)) {
  const deadline = Date.now() + 90000;
  const tick = () => {
    if (fs.existsSync(stopFile) || Date.now() >= deadline) {
      if (home) {
        fs.writeFileSync(path.join(home, "auth.json"), "{}");
      }
      process.exit(0);
    }
    setTimeout(tick, 250);
  };
  tick();
}
"""

STANDIN_AGY_PY = """import sys
if sys.argv[1:] == ["--version"]:
    print("9.9.9")
"""


def pane_exists(token, pane):
    try:
        ok("GET", f"/api/hosts/local/shells/{pane}/terminal", token=token)
        return True
    except (urllib.error.HTTPError, AssertionError, RuntimeError):
        return False


def identity_logged_in(token, name):
    state = ok("GET", "/api/state", token=token)
    for host in state.get("hosts", []):
        if host.get("name") == "local":
            return host.get("identities", {}).get(name, {}).get("logged_in")
    return None


def main():
    sys.stdout.reconfigure(encoding="utf-8")
    exe = sys.argv[1]
    codex_folder = pathlib.Path(shutil.which("codex")).parent
    claude_folder = pathlib.Path(shutil.which("claude")).parent
    node_exe = shutil.which("node")
    assert node_exe, "node not on PATH"

    root = pathlib.Path(tempfile.mkdtemp(prefix="am-login-"))
    stop_claude = root / "stop-claude"
    cancel_codex = root / "cancel-codex"
    hold_codex = root / "hold-codex"
    stop_codex = root / "stop-codex"

    claude_src = root / "standin_claude.go"
    claude_src.write_text(STANDIN_CLAUDE_GO.replace("__STOP_FILE__", json.dumps(str(stop_claude))), encoding="utf-8")
    codex_js = root / "codex.js"
    codex_js.write_text(
        STANDIN_CODEX_JS.replace("__CANCEL_FILE__", json.dumps(str(cancel_codex)))
        .replace("__HOLD_FILE__", json.dumps(str(hold_codex)))
        .replace("__STOP_FILE__", json.dumps(str(stop_codex))),
        encoding="utf-8",
    )
    agy_py = root / "standin_agy.py"
    agy_py.write_text(STANDIN_AGY_PY, encoding="utf-8")

    parked = []
    for folder, names in (
        (codex_folder, ("codex", "codex.cmd", "codex.ps1", "codex.exe")),
        (claude_folder, ("claude", "claude.cmd", "claude.ps1", "claude.exe")),
    ):
        for name in names:
            p = folder / name
            if p.is_file():
                hidden = folder / f"parked-{name}"
                p.rename(hidden)
                parked.append((p, hidden))

    standins = []
    try:
        claude_exe = claude_folder / "claude.exe"
        subprocess.run(["go", "build", "-o", str(claude_exe), str(claude_src)], check=True)
        standins.append(claude_exe)

        codex_cmd = codex_folder / "codex.cmd"
        codex_cmd.write_text(f'@"{node_exe}" "{codex_js}" %*\n', encoding="mbcs")
        standins.append(codex_cmd)

        if not shutil.which("agy"):
            agy_cmd = codex_folder / "agy.cmd"
            agy_cmd.write_text(f'@"{sys.executable}" "{agy_py}" %*\n', encoding="mbcs")
            standins.append(agy_cmd)

        codex_home = root / "co dex o'neil é"
        claude_home = root / "cl aude o'neil é"
        agy_home = root / "ag y o'neil é"
        token_file = agy_home / ".gemini" / "antigravity-cli" / "antigravity-oauth-token"
        token_file.parent.mkdir(parents=True)
        codex_home.mkdir()
        claude_home.mkdir()

        daemon = smoke["Daemon"](exe, pathlib.Path(tempfile.gettempdir()) / "agents-managerd-login.log", "serve")
        try:
            daemon.wait_healthy()
            token = smoke["session"]()
            wait("herdr", lambda: ok("GET", "/api/state", token=token)["connected"])
            ok("POST", "/api/identities", {"name": "smoke-codex", "kind": "codex", "env": {"CODEX_HOME": str(codex_home)}}, token)
            ok("POST", "/api/identities", {"name": "smoke-claude", "kind": "claude", "env": {"CLAUDE_CONFIG_DIR": str(claude_home)}}, token)
            ok("POST", "/api/identities", {"name": "smoke-agy", "kind": "agy", "env": {"HOME": str(agy_home)}}, token)
            ok("POST", "/api/hosts/local/tools/refresh", {}, token)

            check_logout_and_env_restore(token, "smoke-codex", "CODEX_HOME", f"STANDIN home=<{codex_home}> args=<logout>")
            wait("smoke-codex marked logged out", lambda: identity_logged_in(token, "smoke-codex") is False, 20)

            cancel_codex.write_text("1", encoding="utf-8")
            check_cancelled_login(token, "smoke-codex", f"STANDIN home=<{codex_home}> args=<login|--device-auth>")
            assert identity_logged_in(token, "smoke-codex") is False, "cancelled login must keep smoke-codex signed out"
            cancel_codex.unlink()

            hold_codex.write_text("1", encoding="utf-8")
            check_login_stays_open_past_30s(
                token,
                "smoke-codex",
                f"STANDIN home=<{codex_home}> args=<login|--device-auth>",
                stop_codex,
            )
            wait("smoke-codex reset to unknown after login", lambda: identity_logged_in(token, "smoke-codex") is None, 15)

            check_login_stays_open_past_30s(
                token,
                "smoke-claude",
                f"STANDIN home=<{claude_home}> args=<auth|login>",
                stop_claude,
            )

            token_file.write_text("stand-in", encoding="utf-8")
            for op in ("login", "logout"):
                code, raw = smoke["request"]("POST", f"/api/hosts/local/identities/smoke-agy/{op}", {}, token)
                assert code == 422, f"smoke-agy {op} expected 422, got {code} {raw!r}"
                body = json.loads(raw)
                assert body.get("reason") == "unsupported_on_windows", f"smoke-agy {op} body: {body!r}"
            assert token_file.exists(), "smoke-agy stand-in token must remain untouched"
            daemon.stop()
            print("login: ok")
        finally:
            daemon.close()
            print(daemon.text())
    finally:
        for standin in standins:
            if standin.exists():
                standin.unlink()
        for shown, hidden in parked:
            if hidden.exists():
                hidden.rename(shown)


def check_logout_and_env_restore(token, identity, env_var, expected):
    pane = ok("POST", f"/api/hosts/local/identities/{identity}/logout", {}, token)["pane_id"]
    url = f"/api/hosts/local/shells/{pane}"
    screen = ""

    def shows(text):
        nonlocal screen
        screen = ok("GET", url + "/terminal", token=token).get("text", "")
        return text in screen.replace("\r", "").replace("\n", "")

    try:
        wait(f"{identity} logout stand-in output", lambda: shows(expected), 15)
        ok("POST", url + "/text", {"text": f'"AM_" + "AFTER=<$env:{env_var}>"'}, token)
        wait(f"{env_var} cleared after logout", lambda: shows("AM_AFTER=<>"), 10)
    finally:
        print(f"{identity} logout pane:\n{screen[-1500:]}", flush=True)


def check_cancelled_login(token, identity, expected):
    pane = ok("POST", f"/api/hosts/local/identities/{identity}/login", {}, token)["pane_id"]
    url = f"/api/hosts/local/shells/{pane}"
    screen = ""

    def shows(text):
        nonlocal screen
        screen = ok("GET", url + "/terminal", token=token).get("text", "")
        return text in screen.replace("\r", "").replace("\n", "")

    try:
        wait(f"{identity} cancelled login output", lambda: shows(expected), 15)
        wait(f"{identity} cancelled login pane to close", lambda: not pane_exists(token, pane), 25)
    finally:
        print(f"{identity} cancelled login pane:\n{screen[-1500:]}", flush=True)


def check_login_stays_open_past_30s(token, identity, expected, stop_file):
    started = time.monotonic()
    pane = ok("POST", f"/api/hosts/local/identities/{identity}/login", {}, token)["pane_id"]
    url = f"/api/hosts/local/shells/{pane}"
    screen = ""

    def shows(text):
        nonlocal screen
        screen = ok("GET", url + "/terminal", token=token).get("text", "")
        return text in screen.replace("\r", "").replace("\n", "")

    try:
        wait(f"{identity} login stand-in output", lambda: shows(expected), 15)
        while time.monotonic() - started < 32:
            assert pane_exists(token, pane), f"{identity} login pane closed early at {time.monotonic() - started:.1f}s"
            time.sleep(2)
        elapsed = time.monotonic() - started
        print(f"{identity} login pane stayed open for {elapsed:.1f}s", flush=True)
        stop_file.write_text("1", encoding="utf-8")
        wait(f"{identity} login pane to close after CLI exit", lambda: not pane_exists(token, pane), 25)
    finally:
        stop_file.write_text("1", encoding="utf-8")
        print(f"{identity} login pane:\n{screen[-1500:]}", flush=True)


if __name__ == "__main__":
    main()
