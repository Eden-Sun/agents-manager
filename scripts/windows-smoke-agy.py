#!/usr/bin/env python3
"""Start an agy bot (real agy.exe, signed out) and a grok stand-in, then run the written agy hook commands as cmd.exe would."""
import json
import os
import pathlib
import runpy
import subprocess
import sys
import tempfile
import time

smoke = runpy.run_path(str(pathlib.Path(__file__).with_name("windows-smoke.py")))
ok = smoke["ok"]
wait = smoke["wait"]


def run_state(token, bot):
    state = ok("GET", "/api/state", token=token)
    return next((b.get("run") for p in state["projects"] for b in p["bots"] if b["id"] == bot), None)


def start(token, project, kind):
    bot = ok("POST", f"/api/projects/{project}/bots", {"name": "smoke-" + kind, "kind": kind}, token)["bot_id"]
    status, text = smoke["request"]("POST", f"/api/bots/{bot}/start", {}, token, timeout=180)
    print(kind, "start:", status, text[:1500], flush=True)
    assert 200 <= status < 300, f"{kind} start refused: {status} {text[:1500]}"

    def running():
        run = run_state(token, bot)
        return run and run.get("state") == "running" and run

    wait(kind + " run running", running, 90)
    time.sleep(10)
    assert running(), f"{kind} run did not stay running: {run_state(token, bot)}"
    print(kind, "screen:", ok("GET", f"/api/bots/{bot}/terminal", token=token).get("text", "")[-600:], flush=True)
    return bot


def hook(command, bot, payload):
    env = {**os.environ, "AM_BOT_ID": bot, "AM_HOOK_TOKEN": "smoke", "AM_PORT": "7788"}
    for name in ("AM_INSTANCE", "AM_CHILD_OF"):
        env.pop(name, None)
    began = time.monotonic()
    done = subprocess.run(command, shell=True, env=env, input=payload.encode(), capture_output=True, timeout=30)
    print(f"hook answered in {time.monotonic() - began:.2f}s rc={done.returncode}: {done.stdout[:200]!r}", flush=True)
    assert done.returncode == 0, done
    return done.stdout.decode("utf-8", "replace").strip()


def main():
    sys.stdout.reconfigure(encoding="utf-8")
    root = pathlib.Path(tempfile.mkdtemp(prefix="am-agy-", dir=pathlib.Path.home()))
    log = pathlib.Path(tempfile.gettempdir()) / "agents-managerd-agy.log"
    daemon = smoke["Daemon"](sys.argv[1], log, "serve")
    try:
        daemon.wait_healthy()
        token = smoke["session"]()
        project = ok("POST", "/api/projects", {"path": str(root), "label": "agy"}, token)
        project_id = project.get("project_id") or project["id"]
        bot = start(token, project_id, "agy")
        hooks = json.loads((pathlib.Path.home() / ".gemini" / "config" / "hooks.json").read_text("utf-8"))
        command = hooks["agents-manager"]["PreToolUse"][0]["hooks"][0]["command"]
        call = lambda line: json.dumps({"toolCall": {"name": "run_command", "args": {"CommandLine": line}}})
        assert hook(command, bot, call("echo hello")) == "", "a harmless tool call must pass"
        assert '"deny"' in hook(command, bot, call("kill -9 -1")), "a broad kill must be denied"
        assert not command.startswith('"'), f"the runner drive has short names: {command}"
        for name, argv in (("powershell", ["powershell.exe", "-NoProfile", "-NonInteractive", "-Command", command]), ("exec", ["cmd.exe", "/c", command])):
            done = subprocess.run(argv, env={**os.environ, "AM_BOT_ID": bot, "AM_HOOK_TOKEN": "smoke"}, input=call("kill -9 -1").encode(), capture_output=True, timeout=30)
            assert b'"deny"' in done.stdout, (name, done)
        assert not (pathlib.Path(os.environ["APPDATA"]) / "agents-manager" / "bots" / "agy-readiness").exists()
        stop = hooks["agents-manager"]["Stop"][0]["command"]
        assert hook(stop, bot, "{}") == "{}"
        ok("POST", f"/api/bots/{bot}/stop", {}, token)
        grok = start(token, project_id, "grok")
        assert not list((pathlib.Path.home() / ".grok" / "hooks").glob("agents-manager*")), "no grok hook file on Windows"
        ok("POST", f"/api/bots/{grok}/stop", {}, token)
        daemon.stop()
        print("agy and grok: ok")
    finally:
        subprocess.run(["herdr", "--session", "agents-manager", "server", "stop"], capture_output=True, timeout=60)
        daemon.close()
        print(daemon.text()[-20000:])


if __name__ == "__main__":
    main()
