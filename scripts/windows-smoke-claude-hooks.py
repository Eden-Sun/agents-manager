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
import urllib.parse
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
            if p and "git" in p.lower():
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


class GuardMessages(http.server.BaseHTTPRequestHandler):
    def do_POST(self):
        data = json.loads(self.rfile.read(int(self.headers["Content-Length"])))
        path = urllib.parse.urlsplit(self.path).path
        if path.endswith("/count_tokens"):
            self.send_response(200)
            self.send_header("Content-Type", "application/json")
            self.end_headers()
            self.wfile.write(b'{"input_tokens":10}')
            return
        if path != "/v1/messages":
            self.send_error(404)
            return

        tool_names = [t.get("name") for t in data.get("tools", []) if isinstance(t, dict)]
        if "PowerShell" in tool_names:
            self.server.saw_powershell_tool = True

        tool_results = {}
        for msg in data.get("messages", []):
            content = msg.get("content")
            if isinstance(content, list):
                for block in content:
                    if isinstance(block, dict) and block.get("type") == "tool_result":
                        tid = block.get("tool_use_id", "")
                        tool_results[tid] = block

        if "toolu_guard_deny" in tool_results:
            self.server.deny_result = tool_results["toolu_guard_deny"]
        if "toolu_guard_allow" in tool_results:
            self.server.allow_result = tool_results["toolu_guard_allow"]

        has_prompt = False
        for msg in data.get("messages", []):
            if msg.get("role") != "user":
                continue
            c = msg.get("content", "")
            blocks = [c] if isinstance(c, str) else [p.get("text", "") for p in c if isinstance(p, dict)]
            if any(self.server.prompt in b for b in blocks):
                has_prompt = True

        streaming = data.get("stream", False)
        if not has_prompt:
            self.send_text(data["model"], "OK", streaming)
            return
        if "toolu_guard_deny" not in tool_results:
            self.send_tool_use(data["model"], "toolu_guard_deny", "PowerShell", {"command": "Stop-Process -Name node -Force"}, streaming)
            return
        if "toolu_guard_allow" not in tool_results:
            self.send_tool_use(data["model"], "toolu_guard_allow", "PowerShell", {"command": "Write-Output 'am-ps-guard-ok'"}, streaming)
            return
        self.send_text(data["model"], self.server.reply, streaming)

    def send_text(self, model, text, streaming):
        msg = dict(id="msg_" + uuid.uuid4().hex, type="message", role="assistant",
                   model=model, content=[], stop_reason=None, stop_sequence=None,
                   usage=dict(input_tokens=10, output_tokens=0))
        self.send_response(200)
        self.send_header("Content-Type", "text/event-stream" if streaming else "application/json")
        self.end_headers()
        if streaming:
            events = [
                ("message_start", dict(message=msg)),
                ("content_block_start", dict(index=0, content_block=dict(type="text", text=""))),
                ("content_block_delta", dict(index=0, delta=dict(type="text_delta", text=text))),
                ("content_block_stop", dict(index=0)),
                ("message_delta", dict(delta=dict(stop_reason="end_turn", stop_sequence=None), usage=dict(output_tokens=8))),
                ("message_stop", {}),
            ]
            for event, fields in events:
                body = json.dumps(dict(type=event, **fields))
                self.wfile.write(f"event: {event}\ndata: {body}\n\n".encode())
        else:
            msg.update(content=[dict(type="text", text=text)], stop_reason="end_turn")
            msg["usage"]["output_tokens"] = 8
            self.wfile.write(json.dumps(msg).encode())

    def send_tool_use(self, model, tool_id, name, tool_input, streaming):
        msg = dict(id="msg_" + uuid.uuid4().hex, type="message", role="assistant",
                   model=model, content=[], stop_reason=None, stop_sequence=None,
                   usage=dict(input_tokens=10, output_tokens=0))
        self.send_response(200)
        self.send_header("Content-Type", "text/event-stream" if streaming else "application/json")
        self.end_headers()
        if streaming:
            events = [
                ("message_start", dict(message=msg)),
                ("content_block_start", dict(index=0, content_block=dict(type="tool_use", id=tool_id, name=name, input={}))),
                ("content_block_delta", dict(index=0, delta=dict(type="input_json_delta", partial_json=json.dumps(tool_input)))),
                ("content_block_stop", dict(index=0)),
                ("message_delta", dict(delta=dict(stop_reason="tool_use", stop_sequence=None), usage=dict(output_tokens=12))),
                ("message_stop", {}),
            ]
            for event, fields in events:
                body = json.dumps(dict(type=event, **fields))
                self.wfile.write(f"event: {event}\ndata: {body}\n\n".encode())
        else:
            msg.update(content=[dict(type="tool_use", id=tool_id, name=name, input=tool_input)], stop_reason="tool_use")
            msg["usage"]["output_tokens"] = 12
            self.wfile.write(json.dumps(msg).encode())


def probe_no_arguments(exe_path):
    payload = json.dumps({"hook_event_name": "PreToolUse", "tool_name": "PowerShell", "tool_input": {"command": "Stop-Process -Name node"}})
    try:
        proc = subprocess.run([str(exe_path)], input=payload, env=dict(os.environ, AM_NO_BROWSER="1"), capture_output=True, encoding="utf-8", errors="replace", timeout=30)
        print("NO-ARGUMENTS PROBE (Claude Code below 2.1.139): exit", proc.returncode, "stdout", repr(proc.stdout[-300:]), flush=True)
    except subprocess.TimeoutExpired:
        print("NO-ARGUMENTS PROBE (Claude Code below 2.1.139): still running after 30 s", flush=True)


def run_powershell_guard_proof(src_exe):
    orig_appdata = os.environ.get("APPDATA")
    with delivery["temporary_project"]() as root:
        exe_dir = root / "John Smith"
        exe_dir.mkdir(parents=True)
        exe_path = exe_dir / "agents-managerd.exe"
        shutil.copy2(src_exe, exe_path)
        appdata = root / "appdata"
        appdata.mkdir()
        os.environ["APPDATA"] = str(appdata)
        try:
            with hide_git_bash(True):
                with http.server.ThreadingHTTPServer(("127.0.0.1", 0), GuardMessages) as api:
                    api.prompt = f"guard-proof {uuid.uuid4().hex}"
                    api.reply = f"guard-done {uuid.uuid4().hex}"
                    api.saw_powershell_tool = False
                    api.deny_result = None
                    api.allow_result = None
                    server = threading.Thread(target=api.serve_forever)
                    server.start()
                    try:
                        log = pathlib.Path(tempfile.gettempdir()) / f"{root.name}-psguard.log"
                        with contextlib.closing(smoke["Daemon"](str(exe_path), log, "serve")) as daemon:
                            daemon.wait_healthy()
                            probe_no_arguments(exe_path)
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
                            bot = ok("POST", f"/api/projects/{project_id}/bots", {
                                "name": "ps-guard-proof",
                                "kind": "claude",
                                "auto_approve": True,
                                "env": env,
                            }, token)["bot_id"]
                            url = f"/api/bots/{bot}"
                            try:
                                run_id = ok("POST", url + "/start", {}, token)["run_id"]
                                delivery["wait_for_composer"](url, run_id, token)
                                turn = ok("POST", url + "/prompt", {"text": api.prompt, "client_request_id": uuid.uuid4().hex}, token)["turn_id"]

                                def replied():
                                    rows = ok("GET", url + "/messages", token=token)["messages"]
                                    return any(
                                        m["role"] == "assistant"
                                        and m["content"] == api.reply
                                        and m["turn_id"] == turn
                                        and m["source"] == "hook"
                                        for m in rows
                                    )

                                wait("PowerShell guard proof completion", replied, 90)
                                print("GUARD DENY RESULT:", json.dumps(api.deny_result, ensure_ascii=False), flush=True)
                                print("GUARD ALLOW RESULT:", json.dumps(api.allow_result, ensure_ascii=False), flush=True)
                                assert api.saw_powershell_tool, "Claude did not expose PowerShell tool"
                                assert api.deny_result is not None, "broad kill tool_result missing"
                                deny_text = json.dumps(api.deny_result, ensure_ascii=False)
                                assert api.deny_result.get("is_error") is True, api.deny_result
                                assert "Stop-Process -Id" in deny_text and "Get-NetTCPConnection -LocalPort" in deny_text, deny_text
                                assert api.allow_result is not None, "harmless command tool_result missing"
                                allow_text = json.dumps(api.allow_result, ensure_ascii=False)
                                assert not api.allow_result.get("is_error"), api.allow_result
                                assert "am-ps-guard-ok" in allow_text, allow_text
                                print("POWERSHELL GUARD PROOF: OK", flush=True)
                            except Exception:
                                _, term = smoke["request"]("GET", url + "/terminal", token=token)
                                print("ps-guard terminal tail:\n" + term[-2000:], flush=True)
                                raise
                            finally:
                                smoke["request"]("POST", url + "/stop", {}, token)
                            daemon.stop()
                    finally:
                        subprocess.run(["herdr", "--session", "agents-manager", "server", "stop"], capture_output=True, timeout=60)
                        api.shutdown()
                        server.join()
        finally:
            if orig_appdata is not None:
                os.environ["APPDATA"] = orig_appdata


def probe_legacy(src_exe, case_name, with_space, hidden):
    result = {
        "case": "legacy-" + case_name,
        "with_space": with_space,
        "git_bash_hidden": hidden,
        "hook_events": {},
        "returncode": None,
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
            with hide_git_bash(hidden):
                with http.server.ThreadingHTTPServer(("127.0.0.1", 0), delivery["Messages"]) as api:
                    api.prompt = f"legacy {case_name} {uuid.uuid4().hex}"
                    api.reply = f"legacy-reply {case_name} {uuid.uuid4().hex}"
                    api.receipts = []
                    server = threading.Thread(target=api.serve_forever)
                    server.start()
                    try:
                        log = pathlib.Path(tempfile.gettempdir()) / f"{root.name}-legacy-{case_name}.log"
                        with contextlib.closing(smoke["Daemon"](str(exe_path), log, "serve")) as daemon:
                            daemon.wait_healthy()
                            token = smoke["session"]()
                            work = root / "delivery project"
                            work.mkdir()
                            project = ok("POST", "/api/projects", {"path": str(work), "label": "delivery"}, token)
                            project_id = project.get("project_id") or project["id"]
                            bot = ok("POST", f"/api/projects/{project_id}/bots", {"name": f"legacy-{case_name}", "kind": "claude"}, token)["bot_id"]
                            db = appdata / "agents-manager" / "agents-manager.sqlite3"
                            with contextlib.closing(sqlite3.connect(db.as_uri() + "?mode=ro", uri=True)) as conn:
                                hook_token, = conn.execute("SELECT hook_token FROM bots WHERE id=?", (bot,)).fetchone()
                            data_dir = str(appdata / "agents-manager")
                            legacy_cmd = f"'{exe_path}' hook claude --bot {bot} --port 7788 --data-dir '{data_dir}'"
                            hook_entry = {"type": "command", "command": legacy_cmd, "timeout": 5}
                            settings = {
                                "hooks": {
                                    "SessionStart": [{"hooks": [hook_entry]}],
                                    "UserPromptSubmit": [{"hooks": [hook_entry]}],
                                    "Stop": [{"hooks": [hook_entry]}],
                                }
                            }
                            settings_path = root / "legacy-settings.json"
                            settings_path.write_text(json.dumps(settings), encoding="utf-8")
                            (root / "claude" / "projects").mkdir(parents=True)
                            env = dict(os.environ)
                            env.update({
                                "ANTHROPIC_API_KEY": "sk-ant-windows-smoke-test",
                                "ANTHROPIC_BASE_URL": f"http://127.0.0.1:{api.server_port}",
                                "CLAUDE_CONFIG_DIR": str(root / "claude"),
                                "CLAUDE_CODE_DISABLE_NONESSENTIAL_TRAFFIC": "1",
                                "AM_BOT_ID": bot,
                                "AM_HOOK_TOKEN": hook_token,
                                "AM_PORT": "7788",
                                "AM_DATA_DIR": data_dir,
                            })
                            claude_bin = shutil.which("claude") or "claude"
                            proc = subprocess.run(
                                [claude_bin, "-p", api.prompt, "--settings", str(settings_path)],
                                cwd=str(work),
                                env=env,
                                capture_output=True,
                                text=True,
                                timeout=60,
                            )
                            result["returncode"] = proc.returncode
                            time.sleep(2)
                            with contextlib.closing(sqlite3.connect(db.as_uri() + "?mode=ro", uri=True)) as conn:
                                rows = conn.execute(
                                    "SELECT json_extract(body_json, '$.payload.hook_event_name'), count(*) "
                                    "FROM hook_events WHERE bot_id=? AND provider='claude' GROUP BY 1",
                                    (bot,),
                                ).fetchall()
                                result["hook_events"] = {str(k): v for k, v in rows}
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
    print("LEGACY CASE RESULT:", json.dumps(result, sort_keys=True), flush=True)
    return result


def main():
    sys.stdout.reconfigure(encoding="utf-8")
    claude_bin = shutil.which("claude") or "claude"
    ver = subprocess.run([claude_bin, "--version"], capture_output=True, text=True)
    print("CLAUDE VERSION:", (ver.stdout or ver.stderr).strip(), flush=True)
    exe = sys.argv[1]
    mode = sys.argv[2] if len(sys.argv) > 2 else "probe"
    if mode == "verify":
        for name, sp, hidden in (("nospace-gitbash", False, False), ("space-gitbash", True, False), ("nospace-nobash", False, True), ("space-nobash", True, True)):
            old = probe_legacy(exe, name, sp, hidden)
            assert not old["error"] and bool(old["hook_events"]) != hidden, old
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
        run_powershell_guard_proof(exe)


if __name__ == "__main__":
    main()
