#!/usr/bin/env python3
"""Exercise a Windows CLI bot against a loopback API through its interactive pane."""
import contextlib
import http.server
import json
import pathlib
import os
import re
import runpy
import sqlite3
import subprocess
import sys
import time
import tempfile
import threading
import urllib.parse
import uuid

smoke = runpy.run_path(str(pathlib.Path(__file__).with_name("windows-smoke.py")))
ok = smoke["ok"]
wait = smoke["wait"]


class Messages(http.server.BaseHTTPRequestHandler):
    def do_POST(self):
        data = json.loads(self.rfile.read(int(self.headers["Content-Length"])))
        path = urllib.parse.urlsplit(self.path).path
        if path.endswith("/count_tokens"):
            self.send_response(200)
            self.send_header("Content-Type", "application/json")
            self.end_headers()
            self.wfile.write(b'{"input_tokens":10}')
            return
        if path == "/v1/responses":
            self.send_codex_response(data)
            return
        if path != "/v1/messages":
            self.send_error(404)
            return
        content = next((msg["content"] for msg in reversed(data["messages"]) if msg["role"] == "user"), "")
        answer = self.answer(content)
        msg = dict(id="msg_" + uuid.uuid4().hex, type="message", role="assistant",
                   model=data["model"], content=[], stop_reason=None, stop_sequence=None,
                   usage=dict(input_tokens=10, output_tokens=0))
        self.send_response(200)
        streaming = data.get("stream", False)
        self.send_header("Content-Type", "text/event-stream" if streaming else "application/json")
        self.end_headers()
        if streaming:
            events = [
                ("message_start", dict(message=msg)),
                ("content_block_start", dict(index=0, content_block=dict(type="text", text=""))),
                ("content_block_delta", dict(index=0, delta=dict(type="text_delta", text=answer))),
                ("content_block_stop", dict(index=0)),
                ("message_delta", dict(delta=dict(stop_reason="end_turn", stop_sequence=None), usage=dict(output_tokens=8))),
                ("message_stop", {}),
            ]
            for event, fields in events:
                body = json.dumps(dict(type=event, **fields))
                self.wfile.write(f"event: {event}\ndata: {body}\n\n".encode())
        else:
            msg.update(content=[dict(type="text", text=answer)], stop_reason="end_turn")
            msg["usage"]["output_tokens"] = 8
            self.wfile.write(json.dumps(msg).encode())


    def answer(self, content):
        blocks = [content] if isinstance(content, str) else [p.get("text", "") for p in content]
        matched = self.server.prompt in blocks
        if matched or any(block in self.server.prompt.splitlines() for block in blocks):
            self.server.receipts.append(blocks.count(self.server.prompt))
        return self.server.reply if matched else "OK"

    def send_codex_response(self, data):
        content = next((msg["content"] for msg in reversed(data["input"]) if msg.get("role") == "user"), "")
        answer = self.answer(content)
        item = dict(id="msg_1", type="message", role="assistant", status="completed",
                    content=[dict(type="output_text", text=answer, annotations=[])])
        response = dict(id="resp_1", object="response", model=data["model"], status="completed",
                        output=[item], usage=dict(input_tokens=10, output_tokens=8, total_tokens=18))
        events = [
            ("response.created", dict(response={**response, "output": [], "status": "in_progress"})),
            ("response.output_item.added", dict(output_index=0, item={**item, "content": [], "status": "in_progress"})),
            ("response.output_text.delta", dict(output_index=0, item_id=item["id"], content_index=0, delta=answer)),
            ("response.output_item.done", dict(output_index=0, item=item)),
            ("response.completed", dict(response=response)),
        ]
        self.send_response(200)
        self.send_header("Content-Type", "text/event-stream")
        self.end_headers()
        for seq, (event, fields) in enumerate(events):
            body = json.dumps(dict(type=event, sequence_number=seq, **fields))
            self.wfile.write(f"event: {event}\ndata: {body}\n\n".encode())


def wait_for_composer(url, run_id, token):
    handled = set()
    last = ""

    def ready():
        nonlocal last
        screen = ok("GET", url + "/terminal", token=token).get("text", "")
        if screen != last:
            print("First-use screen:", screen[-1400:], flush=True)
            last = screen
        words = " ".join(screen.split())
        if "Choose the text style that looks best" in words:
            step, key = "theme", "Enter"
        elif "Do you want to use this API key?" in words and "t-windows-smoke-test" in words:
            if re.search(r"❯\s*(?:1\.\s*)?Yes", words):
                step, key = "approve smoke key", "Enter"
            else:
                step, key = "select smoke key", "Up"
        elif "Security notes:" in words and "Press Enter to continue" in words:
            step, key = "security notes", "Enter"
        elif "Yes, I trust this folder" in words and "delivery project" in words:
            if re.search(r"❯\s*(?:2\.\s*)?Yes, I trust", words):
                step, key = "trust temporary project", "Enter"
            else:
                step, key = "select temporary project", "Down"
        else:
            return any(line.strip() == "❯" for line in screen.splitlines()) or (
                "❯" in words and "? for shortcuts" in words
            )
        if step not in handled:
            ok("POST", url + "/keys", {"keys": [key], "expect_run_id": run_id}, token)
            handled.add(step)
            print(f"Completed first-run step: {step}", flush=True)
        return False

    wait("Claude message composer", ready, 90)


def codex_env(root, base):
    home = root / "codex"
    home.mkdir()
    (home / "config.toml").write_text(
        'model_provider = "smoke"\n'
        '[model_providers.smoke]\nname = "Windows smoke"\n'
        f'base_url = "{base}/v1"\nwire_api = "responses"\nenv_key = "SMOKE_API_KEY"\n',
        encoding="utf-8",
    )
    return {"CODEX_HOME": str(home), "SMOKE_API_KEY": "local-smoke"}


def exercise(api, root, token, kind):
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
    if kind == "codex":
        env = codex_env(root, f"http://127.0.0.1:{api.server_port}")
        ok("POST", "/api/identities", {"name": "delivery-test", "kind": "codex",
                                       "env": {"CODEX_HOME": env["CODEX_HOME"]}}, token)
        trusted = ok("POST", "/api/codex/stop-hook/trust", {"host": "local", "identity": "delivery-test"}, token)
        assert trusted["status"] == "trusted", trusted
        assert ok("GET", "/api/codex/stop-hook", token=token)["enabled"]
    spec = {"name": "delivery-" + kind, "kind": kind, "env": env}
    if kind == "codex":
        spec["model"] = "windows-smoke"
    bot = ok("POST", f"/api/projects/{project_id}/bots", spec, token)["bot_id"]
    url = f"/api/bots/{bot}"
    try:
        run_id = ok("POST", url + "/start", {}, token)["run_id"]
        print(f"{kind} bot started", flush=True)
        if kind == "claude":
            wait_for_composer(url, run_id, token)

            def transcript_ready():
                state = ok("GET", "/api/state", token=token)
                return any(b.get("run") and b["run"].get("transcript_path") for project in state["projects"]
                           for b in project["bots"] if b["id"] == bot)

            wait("session transcript registration", transcript_ready, 25)
        else:
            def codex_ready():
                screen = ok("GET", url + "/terminal", token=token).get("text", "")
                return "›" in screen and ("OpenAI Codex" in screen or "? for shortcuts" in screen)

            wait("Codex message composer", codex_ready, 45)
        turn = ok("POST", url + "/prompt", {"text": api.prompt, "client_request_id": uuid.uuid4().hex}, token)["turn_id"]
        wait("one complete Chinese multiline prompt at the Messages API", lambda: api.receipts, 90)
        print(f"{kind} CLI submitted the multiline message", flush=True)
        def replied():
            rows = ok("GET", url + "/messages", token=token)["messages"]
            return rows if any(m["role"] == "assistant" and m["content"] == api.reply and
                               m["turn_id"] == turn and m["source"] == "hook" for m in rows) else None
        rows = wait("Stop hook reply in conversation", replied, 90)
        assert [m["turn_id"] for m in rows if m["content"] == api.prompt] == [turn]
        assert [m["turn_id"] for m in rows if m["content"] == api.reply] == [turn]
        db = pathlib.Path(os.environ["APPDATA"]) / "agents-manager" / "agents-manager.sqlite3"
        with contextlib.closing(sqlite3.connect(db.as_uri() + "?mode=ro", uri=True)) as conn:
            stops, = conn.execute(
                "SELECT count(*) FROM hook_events WHERE bot_id=? AND provider=? AND source='http' "
                "AND json_extract(body_json, '$.payload.hook_event_name')='Stop'", (bot, kind)
            ).fetchone()
        assert stops == 1, f"{kind}: expected one native HTTP Stop, received {stops}"
    except Exception:
        status, text = smoke["request"]("GET", url + "/terminal", token=token)
        print("Terminal", status, text[-3000:], flush=True)
        raise
    finally:
        status, _ = smoke["request"]("POST", url + "/stop", {}, token)
    assert 200 <= status < 300, f"bot stop returned {status}"
    assert api.receipts == [1], api.receipts
    print(f"{kind} hook reply received once", flush=True)


@contextlib.contextmanager
def temporary_project():
    temp = tempfile.TemporaryDirectory(prefix="am-delivery-", dir=pathlib.Path.home())
    root = pathlib.Path(temp.name)
    try:
        yield root
    finally:
        deadline = time.monotonic() + 45
        while root.exists():
            try:
                temp.cleanup()
            except PermissionError:
                if time.monotonic() >= deadline:
                    raise
                time.sleep(0.5)


def main():
    sys.stdout.reconfigure(encoding="utf-8")
    with temporary_project() as root:
        if sys.argv[2] == "codex":
            os.environ["APPDATA"] = str(root / "Roaming ’測試")
            config = pathlib.Path(os.environ["APPDATA"]) / "agents-manager" / "config.toml"
            config.parent.mkdir(parents=True)
            config.write_text("[codex]\nstop_hook = true\n", encoding="utf-8")
        with http.server.ThreadingHTTPServer(("127.0.0.1", 0), Messages) as api:
            api.prompt = f"第一行 {uuid.uuid4().hex}\n第二行 保留中文換行"
            api.reply = f"已收到兩行 {uuid.uuid4().hex}"
            api.receipts = []
            server = threading.Thread(target=api.serve_forever)
            server.start()
            try:
                with contextlib.closing(smoke["Daemon"](sys.argv[1], pathlib.Path(tempfile.gettempdir()) / (root.name + "-serve.log"))) as daemon:
                    daemon.wait_healthy()
                    try:
                        exercise(api, root, smoke["session"](), sys.argv[2])
                    except Exception:
                        for line in daemon.text().splitlines():
                            if any(word in line.lower() for word in ("error", "warn", "failed", "refused", "exit", "stopped", "done", "run state")):
                                print(line[:800])
                        raise
                    daemon.stop()
            finally:
                subprocess.run(["herdr", "--session", "agents-manager", "server", "stop"], capture_output=True, timeout=60)
                api.shutdown()
                server.join()


if __name__ == "__main__":
    main()
