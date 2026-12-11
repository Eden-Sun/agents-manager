#!/usr/bin/env python3
import argparse
import json
import os
import shutil
import signal
import socket
import sqlite3
import subprocess
import sys
import tempfile
import time
import urllib.request
from pathlib import Path

ROOT_TOKEN = "/shadow-rec"
SESSION = "agm-shadow-rec"
KINDS = [("shc", "claude"), ("shx", "codex"), ("sha", "agy"), ("shg", "grok")]
SIDS = {
    "claude": "4f1e2d3c-1111-4a5b-8c6d-000000000001",
    "codex": "019b0000-2222-7000-8000-000000000002",
    "agy": "5e69519d-3333-496d-aa7a-000000000003",
    "grok": "6a7b8c9d-4444-4e5f-9a0b-000000000004",
}
SKIP_TABLES = {"sqlite_stat1", "sqlite_sequence"}


def free_port():
    with socket.socket() as s:
        s.bind(("127.0.0.1", 0))
        return s.getsockname()[1]


def run_id(kind):
    head = "01SHRUN" + kind.upper()
    return head + "0" * (26 - len(head))


def scenarios(root):
    cwd = f"{root}/work/p"
    claude_tp = f"{root}/home/.claude/projects/-shadow/{SIDS['claude']}.jsonl"
    c = {"session_id": SIDS["claude"], "cwd": cwd, "transcript_path": claude_tp, "scratchpad_dir": f"{root}/scratch"}
    x = {"session_id": SIDS["codex"], "cwd": cwd, "model": "gpt-5.6-sol", "permission_mode": "bypassPermissions",
         "transcript_path": f"{root}/home/.codex/sessions/2026/12/10/rollout-{SIDS['codex']}.jsonl"}
    a = {"conversationId": SIDS["agy"], "rootConversationId": SIDS["agy"], "cwd": cwd, "modelName": "gemini-4-neon-medium",
         "workspacePaths": [cwd], "transcriptPath": f"{root}/home/.gemini/antigravity-cli/brain/{SIDS['agy']}/transcript.jsonl",
         "artifactDirectoryPath": f"{root}/home/.gemini/antigravity-cli/brain/{SIDS['agy']}"}
    g = {"sessionId": SIDS["grok"], "cwd": cwd, "transcriptPath": f"{root}/home/.grok/sessions/{SIDS['grok']}/chat_history.jsonl"}
    out = [
        ("claude", dict(c, hook_event_name="SessionStart", source="resume", model="claude-opus-5-5", prompt_id="cp-0")),
        ("claude", dict(c, hook_event_name="UserPromptSubmit", prompt="列出目前目錄的檔案", prompt_id="cp-1", permission_mode="bypassPermissions")),
        ("claude", dict(c, hook_event_name="PostToolUse", tool_name="Bash", tool_input={"command": "ls"}, tool_use_id="toolu_shadow_1",
                        tool_response={"stdout": "README.md\nsrc", "stderr": "", "interrupted": False, "isImage": False, "noOutputExpected": False},
                        duration_ms=120, prompt_id="cp-1", effort={"level": "high"}, permission_mode="bypassPermissions")),
        ("claude", dict(c, hook_event_name="Stop", prompt_id="cp-1", last_assistant_message="目錄裡有 README.md 與 src/。", stop_hook_active=False,
                        background_tasks=[], session_crons=[], effort={"level": "high"}, permission_mode="bypassPermissions")),
        ("claude", dict(c, hook_event_name="Stop", prompt_id="cp-1", last_assistant_message="目錄裡有 README.md 與 src/。", stop_hook_active=False,
                        background_tasks=[], session_crons=[], effort={"level": "high"}, permission_mode="bypassPermissions")),
        ("claude", dict(c, hook_event_name="UserPromptSubmit", prompt="跑一次測試", prompt_id="cp-2", permission_mode="bypassPermissions")),
        ("claude", dict(c, hook_event_name="Notification", notification_type="idle_prompt", message="Claude is waiting for your input", prompt_id="cp-2")),
        ("claude", dict(c, hook_event_name="Stop", prompt_id="cp-2", last_assistant_message="測試全部通過。", stop_hook_active=True,
                        background_tasks=[], session_crons=[], effort={"level": "high"}, permission_mode="bypassPermissions")),
        ("claude", dict(c, hook_event_name="Stop", prompt_id="cp-2", last_assistant_message="測試全部通過。", stop_hook_active=False,
                        background_tasks=[], session_crons=[], effort={"level": "high"}, permission_mode="bypassPermissions")),
        ("claude", dict(c, hook_event_name="PreCompact", trigger="auto", custom_instructions=None, prompt_id="cp-2")),
        ("claude", dict(c, hook_event_name="PostCompact", trigger="auto", compact_summary="<summary>\n先前列了目錄並跑過測試。\n</summary>", prompt_id="cp-2")),
        ("claude", dict(c, hook_event_name="SessionStart", source="compact", model="claude-opus-5-5", prompt_id="cp-2")),
        ("claude", dict(c, hook_event_name="UserPromptSubmit", prompt="整理一下 README", prompt_id="cp-3", permission_mode="bypassPermissions")),
        ("claude", dict(c, hook_event_name="SubagentStop", agent_id="a0f27b5575331dfbc", agent_type="", agent_transcript_path=f"{root}/home/.claude/projects/-shadow/sub.jsonl",
                        last_assistant_message="子任務完成", stop_hook_active=False, background_tasks=[], session_crons=[], prompt_id="cp-3", effort={"level": "high"}, permission_mode="bypassPermissions")),
        ("claude", dict(c, hook_event_name="Interrupt", reason="stop", source="user", via="terminal", prompt_id="cp-3", effort={"level": "high"}, permission_mode="bypassPermissions")),
        ("claude", dict(c, hook_event_name="UserPromptSubmit", prompt="再試一次", prompt_id="cp-4", permission_mode="bypassPermissions")),
        ("claude", dict(c, hook_event_name="StopFailure", error="rate_limit", last_assistant_message="You've hit your 5-hour limit · resets 3pm (UTC)", prompt_id="cp-4", effort={"level": "high"})),
        ("claude", dict(c, hook_event_name="Stop", prompt_id="cp-5", last_assistant_message="最近三個 commit 都在修測試。", stop_hook_active=False,
                        background_tasks=[], session_crons=[], effort={"level": "high"}, permission_mode="bypassPermissions")),
        ("claude", dict(c, hook_event_name="Stop", prompt_id="cp-6", last_assistant_message="背景工作已完成。", stop_hook_active=False,
                        background_tasks=[], session_crons=[], effort={"level": "high"}, permission_mode="bypassPermissions")),
        ("herdr", ("claude", "working!")),
        ("herdr", ("claude", "idle")),
        ("herdr", ("claude", "working")),
        ("claude", dict(c, hook_event_name="Stop", prompt_id="cp-7", last_assistant_message="CI 紅在 lint，已修好。", stop_hook_active=False,
                        background_tasks=[], session_crons=[], effort={"level": "high"}, permission_mode="bypassPermissions")),
        ("herdr", ("claude", "idle")),
        ("codex", dict(x, hook_event_name="UserPromptSubmit", prompt="檢查 lint", turn_id="xt-1")),
        ("codex", dict(x, hook_event_name="Stop", turn_id="xt-1", last_assistant_message="lint 沒有問題。", stop_hook_active=False)),
        ("codex", dict(x, hook_event_name="Stop", turn_id="xt-2", last_assistant_message="再次確認。", stop_hook_active=True)),
        ("codex", {"type": "agent-turn-complete", "thread-id": SIDS["codex"], "turn-id": "xt-3", "cwd": cwd,
                   "input-messages": ["補一個測試"], "last-assistant-message": "已補上測試。"}),
        ("agy", dict(a, hookEventName="SessionStart", lastUserInput="")),
        ("agy", dict(a, hookEventName="PreInvocation", lastUserInput="說明這個專案", initialNumSteps=0, invocationNum=0)),
        ("agy", dict(a, hookEventName="state", agent_state="working", session_id=SIDS["agy"], conversation_id=SIDS["agy"], context_window=200000, exceeds_200k_tokens=False, model="gemini-4-neon-medium", product="antigravity", sandbox=False, terminal_width=120, version="1.0.0", workspace=cwd, transcript_path=a["transcriptPath"])),
        ("agy", dict(a, hookEventName="Stop", fullyIdle=False, terminationReason="NO_TOOL_CALL", error="", executionNum=0, continuationActive=True, lastUserInput="說明這個專案", lastUserMessage="說明這個專案", lastAssistantMessage="還在讀檔……", lastInputTokens=1200)),
        ("agy", dict(a, hookEventName="Stop", fullyIdle=True, terminationReason="NO_TOOL_CALL", error="", executionNum=1, continuationActive=False, lastUserInput="說明這個專案", lastUserMessage="說明這個專案", lastAssistantMessage="這是一個多 agent 管理工具。", lastInputTokens=2400)),
        ("agy", dict(a, hookEventName="state", agent_state="idle", session_id=SIDS["agy"], conversation_id=SIDS["agy"], context_window=200000, exceeds_200k_tokens=False, model="gemini-4-neon-medium", product="antigravity", sandbox=False, terminal_width=120, version="1.0.0", workspace=cwd, transcript_path=a["transcriptPath"])),
        ("agy", dict(a, hookEventName="PreInvocation", lastUserInput="列出待辦", initialNumSteps=4, invocationNum=1)),
        ("agy", dict(a, hookEventName="Stop", fullyIdle=True, terminationReason="ERROR", error="RESOURCE_EXHAUSTED: quota exceeded", executionNum=2, continuationActive=False, lastUserInput="列出待辦", lastUserMessage="列出待辦", lastAssistantMessage="", lastInputTokens=0)),
        ("grok", dict(g, hookEventName="session_start")),
        ("grok", dict(g, hookEventName="stop", reason="end_turn", promptId="gp-1", lastAssistantMessage="已完成重構。", stopHookActive=False)),
        ("grok", dict(g, hookEventName="stop", reason="cancelled", promptId="gp-2", lastAssistantMessage="", stopHookActive=False)),
        ("grok", dict(g, hookEventName="stop", reason="end_turn", promptId="gp-3", lastAssistantMessage="第二輪完成。", stopHookActive=False)),
    ]
    return with_transcripts(root, out)


def rel_of(root, path):
    return path[len(root) + 1:]


def claude_line(kind, prompt_id, text, origin="human", at="2026-12-10T00:00:00.000Z"):
    base = {"parentUuid": None, "isSidechain": False, "promptId": prompt_id, "uuid": f"{prompt_id}-{kind}", "timestamp": at,
            "userType": "external", "entrypoint": "cli", "cwd": "/shadow-rec/work/p", "sessionId": SIDS["claude"], "version": "2.1.341"}
    if kind == "user":
        return dict(base, type="user", message={"role": "user", "content": text}, permissionMode="bypassPermissions",
                    origin={"kind": origin}, promptSource="typed", turnOrigin=origin, turnPromptId=prompt_id)
    return dict(base, type="assistant", message={"role": "assistant", "type": "message", "model": "claude-opus-5-5",
                                                 "content": [{"type": "text", "text": text}], "stop_reason": "end_turn"})


def codex_line(role, text):
    kind = "input_text" if role == "user" else "output_text"
    return {"timestamp": "2026-12-10T00:00:00.000Z", "type": "response_item",
            "payload": {"type": "message", "role": role, "content": [{"type": kind, "text": text}]}}


def with_transcripts(root, hooks):
    claude_tp = f"{root}/home/.claude/projects/-shadow/{SIDS['claude']}.jsonl"
    codex_tp = f"{root}/home/.codex/sessions/2026/12/10/rollout-{SIDS['codex']}.jsonl"
    agy_tp = f"{root}/home/.gemini/antigravity-cli/brain/{SIDS['agy']}/transcript.jsonl"
    out, seen = [], set()
    for provider, payload in hooks:
        if provider == "herdr":
            if payload == ("claude", "working"):
                out.append(("file", (rel_of(root, claude_tp), claude_line("user", "cp-7", "幫我看 CI 為什麼紅"))))
            out.append((provider, payload))
            continue
        ev = payload.get("hook_event_name") or payload.get("hookEventName") or payload.get("type")
        pid = payload.get("prompt_id")
        lines = []
        if provider == "claude" and ev == "UserPromptSubmit":
            lines.append((claude_tp, claude_line("user", pid, payload["prompt"])))
        elif provider == "claude" and ev == "Stop" and (pid, ev) not in seen:
            if pid == "cp-5":
                lines.append((claude_tp, claude_line("user", pid, "看一下 git log")))
            if pid == "cp-7":
                lines.append((claude_tp, claude_line("assistant", pid, payload["last_assistant_message"])))
                seen.add((pid, ev))
                out.append((provider, payload))
                continue
            if pid == "cp-6":
                lines.append((claude_tp, claude_line("user", pid, "<task-notification>背景工作結束</task-notification>", origin="task-notification")))
            lines.append((claude_tp, claude_line("assistant", pid, payload["last_assistant_message"])))
        elif provider == "codex" and ev == "UserPromptSubmit":
            lines.append((codex_tp, codex_line("user", payload["prompt"])))
        elif provider == "codex" and ev == "Stop" and payload.get("last_assistant_message") and not payload.get("stop_hook_active"):
            lines.append((codex_tp, codex_line("assistant", payload["last_assistant_message"])))
        elif provider == "agy" and ev == "PreInvocation":
            lines.append((agy_tp, {"type": "USER_INPUT", "content": f"<USER_REQUEST>{payload['lastUserInput']}</USER_REQUEST>"}))
        elif provider == "agy" and ev == "Stop" and payload.get("fullyIdle") and payload.get("lastAssistantMessage"):
            lines.append((agy_tp, {"type": "PLANNER_RESPONSE", "content": {"response": payload["lastAssistantMessage"]}}))
        if provider == "claude" and ev == "Stop":
            seen.add((pid, ev))
        for path, line in lines:
            out.append(("file", (rel_of(root, path), line)))
        out.append((provider, payload))
    return out


def wait_for(fn, timeout, what):
    deadline = time.time() + timeout
    while time.time() < deadline:
        if fn():
            return
        time.sleep(0.3)
    raise SystemExit(f"timed out waiting for {what}")


class Sandbox:
    def __init__(self, rust, herdr, keep):
        self.rust, self.herdr_bin, self.keep = rust, herdr, keep
        self.root = Path(tempfile.mkdtemp(prefix="am-shadow-rec-"))
        self.home, self.bin, self.data, self.rec = (self.root / n for n in ("home", "bin", "data", "rec"))
        for d in (self.home / ".config/agents-manager", self.bin, self.data, self.rec, self.root / "work/p", self.root / "scratch"):
            d.mkdir(parents=True, exist_ok=True)
        for c in ("systemctl", "ssh"):
            p = self.bin / c
            p.write_text("#!/bin/sh\nexit 1\n")
            p.chmod(0o755)
        for _, k in KINDS:
            shutil.copy("/bin/cat", self.bin / k)
        self.port, self.preview = free_port(), free_port()
        self.daemon = None
        self.herdr = None

    def env(self):
        return {"HOME": str(self.home), "PATH": f"{self.bin}:/usr/bin:/bin", "TERM": "xterm", "SHELL": "/bin/sh", "RUST_LOG": "info"}

    def write_config(self):
        bots = "".join(f'\n[[projects.bots]]\nid = "{b}"\nname = "sh-{k}"\nkind = "{k}"\nautostart = false\n' for b, k in KINDS)
        cfg = (f'[server]\nlisten = "127.0.0.1:{self.port}"\nherdr_session = "{SESSION}"\ndata_dir = "{self.data}"\n\n'
               f'[preview]\nproxy_port = {self.preview}\n\n[golden]\nrecord_dir = "{self.rec}"\ntrace = true\nredact_content = false\n\n'
               f'[[projects]]\nid = "shp"\npath = "{self.root}/work/p"\nlabel = "shadow"\nhost = "local"\n{bots}')
        (self.home / ".config/agents-manager/config.toml").write_text(cfg)

    def herdr_cli(self, *args):
        out = subprocess.run([self.herdr_bin, "--session", SESSION, *args], env=self.env(), capture_output=True, text=True, timeout=30)
        return json.loads(out.stdout) if out.stdout.strip().startswith("{") else {}

    def start_herdr(self):
        log = open(self.root / "herdr.log", "w")
        self.herdr = subprocess.Popen([self.herdr_bin, "--session", SESSION, "server"], env=self.env(), stdout=log, stderr=log, cwd=self.root)
        sock = self.home / f".config/herdr/sessions/{SESSION}/herdr.sock"
        wait_for(sock.exists, 15, "herdr socket")
        panes = []
        for _, k in KINDS:
            pane = self.herdr_cli("workspace", "create", "--cwd", f"{self.root}/work/p", "--label", f"shadow-{k}")["result"]["root_pane"]
            started = self.herdr_cli("agent", "start", f"shadow-sh-{k}", "--kind", k, "--pane", pane["pane_id"], "--timeout", "10000")
            if "result" not in started:
                raise SystemExit(f"stub agent {k} did not start: {started}")
            panes.append(pane)
        return panes

    def db(self):
        return sqlite3.connect(self.data / "agents-manager.sqlite3", timeout=10)

    def start_daemon(self, log_name):
        log = open(self.root / log_name, "w")
        cfg = self.home / ".config/agents-manager/config.toml"
        self.daemon = subprocess.Popen([self.rust, "serve", "--config", str(cfg)], env=self.env(), stdout=log, stderr=log, cwd=self.root)

    def stop_daemon(self):
        self.daemon.send_signal(signal.SIGTERM)
        self.daemon.wait(timeout=60)
        self.daemon = None

    def seed_runs(self, panes):
        now = time.strftime("%Y-%m-%dT%H:%M:%SZ", time.gmtime())
        with self.db() as con:
            con.execute("DELETE FROM runs")
            for (bot, kind), pane in zip(KINDS, panes):
                con.execute("INSERT INTO runs (id,bot_id,state,agent_status,workspace_id,pane_id,tab_id,agent_name,herdr_session,native_session_id,started_at,host,terminal_id)"
                            " VALUES (?,?,'running','idle',?,?,?,?,?,?,?,'local',?)",
                            (run_id(kind), bot, pane["workspace_id"], pane["pane_id"], pane["tab_id"], f"shadow-sh-{kind}", SESSION, SIDS[kind], now, pane["terminal_id"]))

    def tokens(self):
        with self.db() as con:
            return dict(con.execute("SELECT id, hook_token FROM bots"))

    def post(self, provider, bot, token, payload):
        body = json.dumps({"bot_id": bot, "provider": provider, "run_id": run_id(provider), "payload": payload}).encode()
        req = urllib.request.Request(f"http://127.0.0.1:{self.port}/hook/{provider}", data=body, method="POST",
                                     headers={"Content-Type": "application/json", "X-AM-Bot-Token": token})
        with urllib.request.urlopen(req, timeout=10) as r:
            r.read()

    def external_turn_open(self, run):
        with self.db() as con:
            return con.execute("SELECT COUNT(*) FROM turns WHERE run_id = ? AND origin = 'external' AND status = 'in_flight'", (run,)).fetchone()[0] > 0

    def pending_hooks(self):
        with self.db() as con:
            return con.execute("SELECT COUNT(*) FROM hook_events WHERE processed_at IS NULL AND attempts = 0").fetchone()[0]

    def close(self):
        if self.daemon:
            self.daemon.kill()
            self.daemon.wait()
        if self.herdr:
            self.herdr.terminate()
            try:
                self.herdr.wait(timeout=10)
            except subprocess.TimeoutExpired:
                self.herdr.kill()
                self.herdr.wait()
        if not self.keep:
            shutil.rmtree(self.root, ignore_errors=True)


def rows_sql(path, root):
    con = sqlite3.connect(f"file:{path}?mode=ro", uri=True)
    out = []
    tables = [r[0] for r in con.execute("SELECT name FROM sqlite_master WHERE type='table' ORDER BY name")]
    for t in tables:
        if t in SKIP_TABLES:
            continue
        cols = [r[1] for r in con.execute(f'PRAGMA table_info("{t}")')]
        for row in con.execute(f'SELECT * FROM "{t}" ORDER BY rowid'):
            vals = []
            for col, v in zip(cols, row):
                if t == "bots" and col == "hook_token" and v:
                    v = "shadow-hook-token"
                if v is None:
                    vals.append("NULL")
                elif isinstance(v, (int, float)):
                    vals.append(repr(v))
                elif isinstance(v, bytes):
                    vals.append("X'" + v.hex() + "'")
                else:
                    vals.append("'" + v.replace(root, ROOT_TOKEN).replace("'", "''") + "'")
            out.append(f'INSERT INTO "{t}" ({", ".join(chr(34) + c + chr(34) for c in cols)}) VALUES ({", ".join(vals)});')
    con.close()
    return "\n".join(out) + "\n"


def main():
    ap = argparse.ArgumentParser()
    ap.add_argument("--out", required=True)
    ap.add_argument("--rust", required=True)
    ap.add_argument("--herdr", required=True)
    ap.add_argument("--keep", action="store_true")
    args = ap.parse_args()
    sb = Sandbox(args.rust, args.herdr, args.keep)
    try:
        sb.write_config()
        panes = sb.start_herdr()
        sb.start_daemon("daemon-boot.log")
        wait_for(lambda: (sb.data / "agents-manager.sqlite3").exists() and sb.db().execute("SELECT COUNT(*) FROM bots").fetchone()[0] == len(KINDS), 60, "bots synced")
        sb.stop_daemon()
        sb.seed_runs(panes)
        shutil.rmtree(sb.rec)
        sb.rec.mkdir()
        sb.start_daemon("daemon-record.log")
        wait_for(lambda: any(sb.rec.glob("boot-*/init.sqlite3")), 60, "trace armed")
        time.sleep(5)
        tokens = sb.tokens()
        bot_of = {k: b for b, k in KINDS}
        for d in (".claude/projects/-shadow", ".codex/sessions/2026/12/10", f".gemini/antigravity-cli/brain/{SIDS['agy']}"):
            (sb.home / d).mkdir(parents=True, exist_ok=True)
        files, hook_no = [], 0
        for provider, payload in scenarios(str(sb.root)):
            if provider == "file":
                line = json.dumps(payload[1], ensure_ascii=False).replace(ROOT_TOKEN, str(sb.root))
                with open(sb.root / payload[0], "a") as f:
                    f.write(line + "\n")
                files.append({"before_hook": hook_no, "path": payload[0], "line": line.replace(str(sb.root), ROOT_TOKEN)})
                continue
            if provider == "herdr":
                kind, state = payload
                prime = state.endswith("!")
                state = state.rstrip("!")
                pane = panes[[k for _, k in KINDS].index(kind)]
                rep = subprocess.run([sb.herdr_bin, "--session", SESSION, "pane", "report-agent", "--source", "shadow-rec", "--agent", kind, "--state", state, pane["pane_id"]], env=sb.env(), capture_output=True, text=True, timeout=30)
                print("report-agent", state, rep.returncode, rep.stdout.strip()[:200], rep.stderr.strip()[:200], flush=True)
                if state == "working" and not prime:
                    wait_for(lambda: sb.external_turn_open(run_id(kind)), 30, "external turn opened")
                time.sleep(1)
                continue
            hook_no += 1
            sb.post(provider, bot_of[provider], tokens[bot_of[provider]], payload)
            wait_for(lambda: sb.pending_hooks() == 0, 30, "hooks processed")
            time.sleep(0.5)
        time.sleep(3)
        sb.stop_daemon()
        boot = next(sb.rec.glob("boot-*"))
        out = Path(args.out)
        out.mkdir(parents=True, exist_ok=True)
        root = str(sb.root)
        trace = (boot / "trace.jsonl").read_text().replace(root, ROOT_TOKEN)
        (out / "trace.jsonl").write_text(trace)
        (out / "transcripts.jsonl").write_text("".join(json.dumps(f, ensure_ascii=False) + "\n" for f in files))
        (out / "init.sql").write_text(rows_sql(boot / "init.sqlite3", root))
        (out / "expected.sql").write_text(rows_sql(boot / "expected_final.sqlite3", root))
        print(f"wrote {out} ({len(trace.splitlines())} trace lines)")
    finally:
        sb.close()


if __name__ == "__main__":
    sys.exit(main())
