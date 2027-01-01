#!/usr/bin/env python3
import contextlib
import http.server
import json
import os
import pathlib
import runpy
import shutil
import sqlite3
import subprocess
import sys
import tempfile
import threading
import time
import uuid

smoke = runpy.run_path(str(pathlib.Path(__file__).with_name("windows-smoke.py")))
delivery = runpy.run_path(str(pathlib.Path(__file__).with_name("windows-smoke-delivery.py")))
ok = smoke["ok"]
wait = smoke["wait"]


def find_git_bashes():
    found = []
    seen = set()
    candidates = [
        pathlib.Path(r"C:\Program Files\Git\bin\bash.exe"),
        pathlib.Path(r"C:\Program Files\Git\usr\bin\bash.exe"),
        pathlib.Path(r"C:\Program Files (x86)\Git\bin\bash.exe"),
        pathlib.Path(r"C:\Program Files (x86)\Git\usr\bin\bash.exe"),
    ]
    res = subprocess.run(["where.exe", "bash"], capture_output=True, text=True)
    if res.returncode == 0:
        for line in res.stdout.splitlines():
            p = line.strip()
            if p:
                candidates.append(pathlib.Path(p))
    for p in candidates:
        key = str(p).lower()
        if key not in seen and p.exists():
            seen.add(key)
            found.append(p)
    return found


@contextlib.contextmanager
def hide_git_bash(hide):
    if not hide:
        yield
        return
    renamed = []
    orig_path = os.environ.get("PATH", "")
    orig_env = os.environ.pop("CLAUDE_CODE_GIT_BASH_PATH", None)
    try:
        for p in find_git_bashes():
            backup = p.with_name(p.name + ".am-hidden")
            p.rename(backup)
            renamed.append((p, backup))
        parts = [seg for seg in orig_path.split(os.pathsep) if "git" not in seg.lower()]
        os.environ["PATH"] = os.pathsep.join(parts)
        print(f"Hidden Git Bash binaries: {[str(p) for p, _ in renamed]}", flush=True)
        yield
    finally:
        os.environ["PATH"] = orig_path
        if orig_env is not None:
            os.environ["CLAUDE_CODE_GIT_BASH_PATH"] = orig_env
        for orig, backup in reversed(renamed):
            if backup.exists() and not orig.exists():
                backup.rename(orig)


def run_case(src_exe, case_name, with_space, hide_bash):
    result = {
        "case": case_name,
        "with_space": with_space,
        "git_bash_hidden": hide_bash,
        "transcript_registered": False,
        "prompt_received": False,
        "stop_reply": False,
        "hook_events": {},
        "error": "",
    }
    orig_appdata = os.environ.get("APPDATA")
    with delivery["temporary_project"]() as root:
        exe_dir = root / ("John Smith" if with_space else "nospace")
        exe_dir.mkdir(parents=True)
        exe_path = exe_dir / "agents-managerd.exe"
        shutil.copy2(src_exe, exe_path)
        appdata = root / "appdata"
        appdata.mkdir()
        os.environ["APPDATA"] = str(appdata)
        try:
            with hide_git_bash(hide_bash):
                with http.server.ThreadingHTTPServer(("127.0.0.1", 0), delivery["Messages"]) as api:
                    api.prompt = f"probe {case_name} {uuid.uuid4().hex}"
                    api.reply = f"reply {case_name} {uuid.uuid4().hex}"
                    api.receipts = []
                    server = threading.Thread(target=api.serve_forever)
                    server.start()
                    try:
                        log = pathlib.Path(tempfile.gettempdir()) / f"{root.name}-{case_name}.log"
                        with contextlib.closing(smoke["Daemon"](str(exe_path), log, "serve")) as daemon:
                            daemon.wait_healthy()
                            token = smoke["session"]()
                            work = root / "delivery project"
                            work.mkdir()
                            project = ok("POST", "/api/projects", {"path": str(work), "label": "delivery"}, token)
                            project_id = project.get("project_id") or project["id"]
                            (root / "claude" / "projects").mkdir(parents=True)
                            env = {
                                "ANTHROPIC_API_KEY": "sk-ant-windows-smoke-test",
                                "ANTHROPIC_BASE_URL": f"http://127.0.0.1:{api.server_port}",
                                "CLAUDE_CONFIG_DIR": str(root / "claude"),
                                "CLAUDE_CODE_DISABLE_NONESSENTIAL_TRAFFIC": "1",
                            }
                            bot = ok("POST", f"/api/projects/{project_id}/bots", {"name": f"probe-{case_name}", "kind": "claude", "env": env}, token)["bot_id"]
                            url = f"/api/bots/{bot}"
                            try:
                                run_id = ok("POST", url + "/start", {}, token)["run_id"]
                                settings_file = appdata / "agents-manager" / "bots" / bot / "claude-settings.json"
                                if settings_file.exists():
                                    cfg = json.loads(settings_file.read_text("utf-8"))
                                    print(f"[{case_name}] Stop hook: {json.dumps(cfg.get('hooks', {}).get('Stop'))}", flush=True)
                                    print(f"[{case_name}] PreToolUse hook: {json.dumps(cfg.get('hooks', {}).get('PreToolUse'))}", flush=True)
                                delivery["wait_for_composer"](url, run_id, token)

                                def transcript_ready():
                                    state = ok("GET", "/api/state", token=token)
                                    return any(
                                        b.get("run") and b["run"].get("transcript_path")
                                        for p in state["projects"]
                                        for b in p["bots"]
                                        if b["id"] == bot
                                    )

                                try:
                                    wait("session transcript registration", transcript_ready, 15)
                                    result["transcript_registered"] = True
                                except AssertionError:
                                    result["transcript_registered"] = False

                                turn = ok("POST", url + "/prompt", {"text": api.prompt, "client_request_id": uuid.uuid4().hex}, token)["turn_id"]
                                try:
                                    wait("prompt at fake API", lambda: api.receipts, 60)
                                    result["prompt_received"] = True
                                except AssertionError:
                                    result["prompt_received"] = False

                                def replied():
                                    rows = ok("GET", url + "/messages", token=token)["messages"]
                                    return any(
                                        m["role"] == "assistant"
                                        and m["content"] == api.reply
                                        and m["turn_id"] == turn
                                        and m["source"] == "hook"
                                        for m in rows
                                    )

                                try:
                                    wait("Stop hook reply", replied, 25)
                                    result["stop_reply"] = True
                                except AssertionError:
                                    result["stop_reply"] = False

                                db = appdata / "agents-manager" / "agents-manager.sqlite3"
                                with contextlib.closing(sqlite3.connect(db.as_uri() + "?mode=ro", uri=True)) as conn:
                                    rows = conn.execute(
                                        "SELECT json_extract(body_json, '$.payload.hook_event_name'), count(*) "
                                        "FROM hook_events WHERE bot_id=? AND provider='claude' GROUP BY 1",
                                        (bot,),
                                    ).fetchall()
                                    result["hook_events"] = {str(k): v for k, v in rows}
                                if not result["stop_reply"]:
                                    _, term = smoke["request"]("GET", url + "/terminal", token=token)
                                    print(f"[{case_name}] terminal tail:\n{term[-1500:]}", flush=True)
                            finally:
                                smoke["request"]("POST", url + "/stop", {}, token)
                            daemon.stop()
                    finally:
                        subprocess.run(["herdr", "--session", "agents-manager", "server", "stop"], capture_output=True, timeout=60)
                        api.shutdown()
                        server.join()
        except Exception as exc:
            result["error"] = repr(exc)
        finally:
            if orig_appdata is not None:
                os.environ["APPDATA"] = orig_appdata
    print("CASE RESULT:", json.dumps(result, sort_keys=True), flush=True)
    return result


def main():
    sys.stdout.reconfigure(encoding="utf-8")
    exe = sys.argv[1]
    mode = sys.argv[2] if len(sys.argv) > 2 else "probe"
    cases = [
        ("nospace-gitbash", False, False),
        ("space-gitbash", True, False),
        ("nospace-nobash", False, True),
        ("space-nobash", True, True),
    ]
    results = [run_case(exe, name, sp, hb) for name, sp, hb in cases]
    print("=== HOOK MATRIX SUMMARY ===", flush=True)
    for r in results:
        print(json.dumps(r, sort_keys=True), flush=True)
    if mode == "verify":
        for r in results:
            assert not r["error"], r
            assert r["transcript_registered"], r
            assert r["prompt_received"], r
            assert r["stop_reply"], r
            assert r["hook_events"].get("SessionStart", 0) >= 1, r
            assert r["hook_events"].get("Stop", 0) >= 1, r


if __name__ == "__main__":
    main()
