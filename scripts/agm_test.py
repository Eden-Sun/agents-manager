#!/usr/bin/env python3
"""scripts/agm.py 的測試。`python3 scripts/agm_test.py` 或 `python3 -m unittest`。

真的起一個 loopback HTTP server 來當 daemon：token 交換、proxy/redirect 的防護、
逾時的處理都只有走過真連線才驗得到。
"""

from __future__ import annotations

import contextlib
import copy
import io
import json
import os
import re
import socket
import socketserver
import subprocess
import sys
import tempfile
import threading
import time
import unittest
from unittest.mock import patch
import urllib.parse
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
from pathlib import Path

sys.path.insert(0, str(Path(__file__).resolve().parent))
import agm  # noqa: E402

TOKEN = "test-token-do-not-leak"

class ChildAuthHeadersTest(unittest.TestCase):
    def test_child_credential_takes_precedence_and_never_falls_back(self):
        with patch.dict(os.environ, {"AM_BOT_ID": "parent", "AM_BOT_TOKEN": "parent-token", "AM_CHILD_SPAWN_ID": "spawn", "AM_CHILD_TOKEN": "child-token"}, clear=True):
            self.assertEqual(agm.bot_auth_headers({}), {"X-AM-Child-Spawn-Id": "spawn", "X-AM-Child-Token": "child-token"})
        with patch.dict(os.environ, {"AM_BOT_ID": "parent", "AM_BOT_TOKEN": "parent-token", "AM_CHILD_SPAWN_ID": "spawn"}, clear=True):
            self.assertNotIn("X-AM-Bot-Token", agm.bot_auth_headers({}))

class Raw:
    def __init__(self, text: str, content_type: str = "text/html") -> None:
        self.text = text
        self.content_type = content_type

class FakeDaemon(BaseHTTPRequestHandler):
    routes: dict = {}
    seen: list = []
    slow: set = set()
    drop: set = set()
    release: threading.Event = threading.Event()

    def log_message(self, *_args):
        pass

    def _run(self, method: str) -> None:
        length = int(self.headers.get("Content-Length") or 0)
        raw = self.rfile.read(length) if length else b""
        is_json = self.headers.get("Content-Type", "application/json").startswith("application/json")
        body = (json.loads(raw or b"null") if is_json else raw) if length else None
        path = self.path
        type(self).seen.append({
            "method": method, "path": path, "token": self.headers.get("X-AM-Token"), "body": body,
            "bot_id": self.headers.get("X-AM-Bot-Id"), "bot_token": self.headers.get("X-AM-Bot-Token"),
            "service_id": self.headers.get("X-AM-Service-Id"), "service_token": self.headers.get("X-AM-Service-Token"),
            "caller": self.headers.get("X-AM-Caller"),
            "content_type": self.headers.get("Content-Type"), "slide_name": self.headers.get("X-Slide-Filename"),
        })
        if path in type(self).slow:
            type(self).release.wait(1.5)
        if path in type(self).drop:
            self.request.shutdown(socket.SHUT_RDWR)
            return
        entry = type(self).routes.get(f"{method} {path.split('?')[0]}")
        if entry is None:
            self._send(404, {"error": "not_found"})
            return
        if callable(entry):
            entry = entry(path)
        self._send(*entry)

    def _send(self, status: int, payload: object) -> None:
        if isinstance(payload, Raw):
            raw, ctype = payload.text.encode(), payload.content_type
        else:
            raw, ctype = json.dumps(payload).encode(), "application/json"
        self.send_response(status)
        self.send_header("Content-Type", ctype)
        self.send_header("Content-Length", str(len(raw)))
        self.end_headers()
        self.wfile.write(raw)

    def do_GET(self):  # noqa: N802
        self._run("GET")

    def do_POST(self):  # noqa: N802
        self._run("POST")

    def do_PUT(self):  # noqa: N802
        self._run("PUT")

    def do_PATCH(self):  # noqa: N802
        self._run("PATCH")

    def do_DELETE(self):  # noqa: N802
        self._run("DELETE")

class FakeServer(ThreadingHTTPServer):
    daemon_threads = True
    allow_reuse_address = True

    def __init__(self, *args, **kwargs):
        super().__init__(*args, **kwargs)
        self._idle = threading.Condition()
        self.inflight = 0
        self.errors: list = []

    def process_request(self, request, client_address):
        with self._idle:
            self.inflight += 1
        super().process_request(request, client_address)

    def process_request_thread(self, request, client_address):
        try:
            super().process_request_thread(request, client_address)
        finally:
            with self._idle:
                self.inflight -= 1
                self._idle.notify_all()

    def handle_error(self, request, client_address):
        self.errors.append(sys.exc_info()[1])

    def drain(self, timeout: float) -> bool:
        with self._idle:
            return self._idle.wait_for(lambda: self.inflight == 0, timeout)

    def server_bind(self):
        socketserver.TCPServer.server_bind(self)
        self.server_name = "127.0.0.1"
        self.server_port = self.server_address[1]

class CliCase(unittest.TestCase):
    """跑真的 `agm.main(argv)`，把 stdout/stderr 接下來當 JSON 讀。"""

    @classmethod
    def setUpClass(cls):
        cls.server = FakeServer(("127.0.0.1", 0), FakeDaemon)
        cls.port = cls.server.server_address[1]
        cls.thread = threading.Thread(target=cls.server.serve_forever, daemon=True)
        cls.thread.start()

    @classmethod
    def tearDownClass(cls):
        cls.server.shutdown()
        cls.server.server_close()

    def setUp(self):
        FakeDaemon.routes = {"GET /api/session": (200, {"token": TOKEN})}
        FakeDaemon.seen = []
        FakeDaemon.slow = set()
        FakeDaemon.drop = set()
        FakeDaemon.release = threading.Event()
        self.addCleanup(self.release_server)
        self.dir = tempfile.TemporaryDirectory()
        self.addCleanup(self.dir.cleanup)
        self.write_runtime({"daemon_url": f"http://127.0.0.1:{self.port}", "manager_bot_id": "bot-agm"})
        os.environ["AGM_RUNTIME_DIR"] = self.dir.name
        self.addCleanup(lambda: os.environ.pop("AGM_RUNTIME_DIR", None))
        for var in ("HTTP_PROXY", "http_proxy", "ALL_PROXY", "all_proxy"):
            os.environ[var] = "http://127.0.0.1:9"
            self.addCleanup(lambda v=var: os.environ.pop(v, None))
        for var in ("AM_BOT_ID", "AM_BOT_TOKEN", "AM_HOOK_TOKEN", "AM_CHILD_SPAWN_ID", "AM_CHILD_TOKEN", "AM_SERVICE_ID", "AM_SERVICE_TOKEN_FILE", "AM_DAEMON_URL"):
            old = os.environ.pop(var, None)
            if old is not None:
                self.addCleanup(lambda v=var, o=old: os.environ.__setitem__(v, o))

    def release_server(self) -> None:
        """收尾：放行卡在 slow 的 handler，等 in-flight 的全部跑完（#560）。

        不等的話，逾時測試留下的 handler 會在**下一個**測試裡醒來、往關掉的連線寫回應，
        那時的錯誤輸出會落進下一個測試 `bad()` 正在接的 stderr。
        """
        FakeDaemon.release.set()
        self.assertTrue(self.server.drain(5), f"假 daemon 還有 {self.server.inflight} 個 handler 沒跑完")

    def write_runtime(self, cfg: dict) -> None:
        (Path(self.dir.name) / "runtime.json").write_text(json.dumps(cfg), encoding="utf-8")

    def run_cli(self, *argv: str, stdin: str | None = None):
        out, err = io.StringIO(), io.StringIO()
        real_stdin = sys.stdin
        if stdin is not None:
            sys.stdin = io.StringIO(stdin)
        try:
            with contextlib.redirect_stdout(out), contextlib.redirect_stderr(err):
                try:
                    code = agm.main(list(argv))
                except SystemExit as e:
                    code = e.code if isinstance(e.code, int) else 2
        finally:
            sys.stdin = real_stdin
        return code, out.getvalue(), err.getvalue()

    def ok(self, *argv: str):
        code, out, err = self.run_cli(*argv)
        self.assertEqual(code, 0, f"stderr={err}")
        return json.loads(out)

    def bad(self, *argv: str):
        code, out, err = self.run_cli(*argv)
        self.assertNotEqual(code, 0, f"expected failure, stdout={out}")
        return json.loads(err)

def _wait_until(cond, timeout: float = 5.0) -> bool:
    end = time.monotonic() + timeout
    while time.monotonic() < end:
        if cond():
            return True
        time.sleep(0.01)
    return cond()

class FakeServerIsolationTest(CliCase):
    """假 daemon 的 handler 執行緒不能漏到別的指令、別的測試（issue #560）。

    CI run 36124164820：逾時測試的 slow handler 活過了自己的測試，1.5 秒後在下一個測試裡醒來、
    往關掉的連線寫回應而出錯，`socketserver` 把 traceback 印到當下的 `sys.stderr`——正好是
    `test_missing_id_is_not_found` 的 `bad()` 在接的那個，JSON 解析失敗。這裡用 Event 把時序釘死重現。
    """

    def _fire(self, path: str) -> None:
        """不經 agm、不等回應地打一發（proxy 環境變數在 setUp 被設成壞的，這裡直接開 socket）。"""
        with contextlib.suppress(OSError), socket.create_connection(("127.0.0.1", self.port), timeout=10) as s:
            s.sendall(f"GET {path} HTTP/1.0\r\n\r\n".encode())
            while s.recv(4096):
                pass

    def test_a_late_handler_error_does_not_land_in_another_commands_stderr(self):
        gate = threading.Event()

        def late(_path):
            gate.wait(5)
            raise RuntimeError("late handler blew up")

        FakeDaemon.routes["GET /late"] = late
        threading.Thread(target=self._fire, args=("/late",), daemon=True).start()
        self.assertTrue(_wait_until(lambda: self.server.inflight == 1), "那一發要先卡在 handler 裡")

        def listing(_path):
            gate.set()
            _wait_until(lambda: self.server.inflight == 1)
            return (200, {"assignments": [], "has_more": False})

        FakeDaemon.routes["GET /api/supervisor/assignments"] = listing
        self.assertEqual(self.bad("assignments", "--id", "nope")["error"], "not_found")
        self.assertTrue(_wait_until(lambda: len(self.server.errors) == 1), "handler 的錯要記在伺服器上")
        self.assertIn("late handler blew up", str(self.server.errors[0]))

    def test_a_slow_handler_does_not_outlive_its_test(self):
        FakeDaemon.routes["POST /api/supervisor/assignments"] = (200, {"id": "a1"})
        FakeDaemon.slow = {"/api/supervisor/assignments"}
        self.assertEqual(
            self.bad("--timeout", "0.2", "assign", "--bot", "b1", "--text", "x", "--request-id", "r-slow")["error"],
            "delivery_unknown",
        )
        self.assertGreaterEqual(self.server.inflight, 1, "客戶端逾時走了，handler 還在等")
        started = time.monotonic()
        self.release_server()
        self.assertEqual(self.server.inflight, 0)
        self.assertLess(time.monotonic() - started, 1.0, "收尾要放行它，不是乾等 1.5 秒")

class LoopbackTest(unittest.TestCase):
    def test_accepts_loopback_forms(self):
        for url in ("http://127.0.0.1:7788", "http://localhost:7788", "http://[::1]:7788"):
            self.assertTrue(agm.check_loopback(url).startswith("http://"))

    def test_rejects_remote_host(self):
        with self.assertRaises(agm.AgmError) as cm:
            agm.check_loopback("http://192.168.1.9:7788")
        self.assertEqual(cm.exception.kind, "not_loopback")

    def test_rejects_userinfo(self):
        with self.assertRaises(agm.AgmError):
            agm.check_loopback("http://user:pw@127.0.0.1:7788")
        with self.assertRaises(agm.AgmError):
            agm.check_loopback("http://127.0.0.1@evil.example:7788")

    def test_rejects_non_http_scheme(self):
        with self.assertRaises(agm.AgmError):
            agm.check_loopback("file:///etc/passwd")

    def test_client_ctor_rechecks(self):
        with self.assertRaises(agm.AgmError):
            agm.Client("http://evil.example:7788")

class RuntimeTest(unittest.TestCase):
    def test_env_overrides_explicit(self):
        os.environ["AGM_RUNTIME_DIR"] = "/tmp/agm-env"
        self.addCleanup(lambda: os.environ.pop("AGM_RUNTIME_DIR", None))
        self.assertEqual(agm.runtime_dir("/tmp/agm-flag"), Path("/tmp/agm-env"))

    def test_manager_bot_id_accepts_legacy_key(self):
        self.assertEqual(agm.manager_bot_id({"bot_id": "b1"}), "b1")
        self.assertEqual(agm.manager_bot_id({"manager_bot_id": "b2", "bot_id": "b1"}), "b2")
        with self.assertRaises(agm.AgmError):
            agm.manager_bot_id({})

class SlimTest(unittest.TestCase):
    def test_state_reads_bots_nested_under_projects(self):
        out = agm.slim_state(
            {
                "projects": [
                    {
                        "id": "p1",
                        "label": "AG Man",
                        "path": "/x",
                        "bots": [
                            {
                                "id": "b1",
                                "name": "cc0",
                                "model": "opus",
                                "lamp": "busy",
                                "queued_turn": {"id": "q1", "status": "queued", "origin": "web", "created_at": "2026-09-09T01:00:00Z"},
                                "team": {"id": "t1", "label": "登入修復", "role": "worker", "phase": "working"},
                            }
                        ],
                        "teams": [{"id": "t1", "label": "登入修復", "phase": "working", "pause_reason": None}],
                    }
                ]
            },
            "b1",
        )
        self.assertEqual([b["id"] for b in out["bots"]], ["b1"])
        self.assertEqual(out["bots"][0]["project_id"], "p1")
        self.assertEqual(out["bots"][0]["queued_turn"]["id"], "q1")
        self.assertEqual(out["bots"][0]["queued_turn"]["status"], "queued")
        self.assertIsNone(out["bots"][0]["queued_turns"], "`/api/state` 只給下一筆 turn：知道 ≥1，不知道幾筆")
        self.assertEqual(out["bots"][0]["lamp"], "busy", "daemon 算好的照抄，不自己推")
        self.assertNotIn("team", out["bots"][0])
        self.assertTrue(out["bots"][0]["is_manager"])
        self.assertEqual(set(out), {"projects", "bots", "manager_bot_id"})

    def test_state_bot_without_queue_or_teams(self):
        out = agm.slim_state({"projects": [{"id": "p1", "bots": [{"id": "b1", "lamp": "idle", "queued_turn": None}]}]})
        self.assertIsNone(out["bots"][0]["queued_turn"])
        self.assertEqual(out["bots"][0]["queued_turns"], 0, "明講 null 就是 0，不是不知道")
        self.assertEqual(set(out), {"projects", "bots"})

    def test_state_reads_the_shape_the_supervisor_endpoint_really_returns(self):
        """issue #514：走的是 `/api/supervisor/state`，它沒有 `lamp`、`queued_turn` 叫 `queued_turns`。

        這份 fixture 照 `supervisor::sanitized_state` 真的會給的欄位抄，`/api/state` 的那份留在上面——
        兩種形狀各一份，欄位名之後再漂掉就會在這裡紅。
        """
        out = agm.slim_state(
            {
                "supervisor_id": "agm",
                "projects": [{"id": "p1", "label": "AG Man", "path": "/x", "host": "local"}],
                "bots": [
                    {
                        "id": "b1",
                        "project_id": "p1",
                        "name": "AM-1-L",
                        "kind": "claude",
                        "model": "claude-opus-5-5",
                        "effort": "low",
                        "identity": "cc0",
                        "managed_by": "user",
                        "parent_bot_id": None,
                        "is_supervisor": False,
                        "supervisor_role": None,
                        "cwd": "/x",
                        "host": "local",
                        "host_connected": True,
                        "queued_turns": 2,
                        "asleep": None,
                        "lamp": "working",
                        "run": {
                            "id": "r1",
                            "state": "running",
                            "agent_status": "working",
                            "agent_title": "在跑測試",
                            "native_session_id": "sess-1",
                            "runtime_model": "claude-opus-5-5",
                            "runtime_effort": "low",
                            "pane_id": "w1:p1",
                            "started_at": "2026-09-24T01:00:00.000Z",
                        },
                    },
                    {
                        "id": "b2",
                        "project_id": "p1",
                        "name": "AM-2",
                        "host_connected": True,
                        "queued_turns": 0,
                        "asleep": {"since": "2026-09-24T01:03:25.662Z", "idle_minutes": 92},
                        "run": None,
                    },
                ],
            },
            "b1",
        )
        busy, asleep = out["bots"]
        self.assertEqual(busy["lamp"], "working")
        self.assertEqual(busy["queued_turns"], 2)
        self.assertIsNone(busy["queued_turn"], "筆數不塞進 turn 欄位")
        self.assertIs(busy["host_connected"], True)
        self.assertIsNone(busy["asleep"])
        self.assertEqual(busy["run"]["native_session_id"], "sess-1")
        self.assertEqual(asleep["lamp"], "offline")
        self.assertEqual(asleep["asleep"], {"since": "2026-09-24T01:03:25.662Z", "idle_minutes": 92})
        self.assertEqual(asleep["queued_turns"], 0)

    def test_an_old_daemon_without_a_lamp_field_still_gets_one(self):
        """`/api/supervisor/state` 現在會吐 `lamp`；沒吐的是還沒更新的 daemon，那才輪到 CLI 推。"""
        out = agm.slim_state({"bots": [{"id": "b1", "host_connected": False, "run": {"state": "running", "agent_status": "working"}}]})
        self.assertEqual(out["bots"][0]["lamp"], "disconnected")
        self.assertIs(out["bots"][0]["host_connected"], False)
        out = agm.slim_state({"bots": [{"id": "b1", "lamp": "blocked", "host_connected": False, "run": None}]})
        self.assertEqual(out["bots"][0]["lamp"], "blocked")

    def test_state_does_not_call_an_unknown_queue_empty(self):
        """舊 daemon 兩個欄位都沒有：回 None（不知道），不是 0（沒有人在排隊）。"""
        out = agm.slim_state({"bots": [{"id": "b1"}]})
        self.assertIsNone(out["bots"][0]["queued_turns"])
        self.assertIsNone(out["bots"][0]["host_connected"])

    def test_state_reads_top_level_bots(self):
        out = agm.slim_state({"bots": [{"id": "b9", "name": "n", "project_id": "p2"}]})
        self.assertEqual(out["bots"][0]["project_id"], "p2")
        self.assertFalse(out["bots"][0]["is_manager"])

    def test_state_dedupes_bot_seen_twice(self):
        out = agm.slim_state({"projects": [{"id": "p1", "bots": [{"id": "b1"}]}], "bots": [{"id": "b1"}]})
        self.assertEqual(len(out["bots"]), 1)

    def test_state_keeps_run_details_and_drops_secrets(self):
        out = agm.slim_state(
            {
                "projects": [
                    {
                        "id": "p1",
                        "bots": [
                            {
                                "id": "b1",
                                "env": {"ANTHROPIC_API_KEY": "sk-secret"},
                                "args": ["--dangerous"],
                                "persona": "long text",
                                "run": {
                                    "id": "r1",
                                    "state": "running",
                                    "agent_status": "working",
                                    "runtime_model": "fable",
                                    "runtime_effort": "low",
                                    "native_session_id": "sess-1",
                                },
                            }
                        ],
                    }
                ]
            }
        )
        bot = out["bots"][0]
        self.assertEqual(bot["run"]["agent_status"], "working")
        self.assertEqual(bot["run"]["runtime_model"], "fable")
        self.assertEqual(bot["run"]["native_session_id"], "sess-1")
        blob = json.dumps(out)
        self.assertNotIn("sk-secret", blob)
        self.assertNotIn("dangerous", blob)
        self.assertNotIn("long text", blob)

    def test_message_keeps_evidence_quality_fields(self):
        m = agm.slim_message(
            {"id": "m1", "role": "assistant", "content": "半截", "source": "terminal_fallback", "incomplete": True}
        )
        self.assertEqual(m["source"], "terminal_fallback")
        self.assertTrue(m["incomplete"])

    def test_message_without_relay_metadata_keeps_source_unknown(self):
        m = agm.slim_message({"id": "m1", "role": "user", "content": "交辦"})
        self.assertIsNone(m["relay_from"])
        self.assertIsNone(m["relay_unverified"])

    def test_message_preserves_relay_metadata(self):
        m = agm.slim_message(
            {"id": "m1", "role": "user", "relay_from": "manager", "relay_unverified": True}
        )
        self.assertEqual(m["relay_from"], "manager")
        self.assertTrue(m["relay_unverified"])

    def test_message_keeps_the_rewind_mark(self):
        m = agm.slim_message({"id": "m1", "role": "assistant", "rewound_at": "2026-09-10T00:00:00.000Z"})
        self.assertEqual(m["rewound_at"], "2026-09-10T00:00:00.000Z")
        self.assertIsNone(agm.slim_message({"id": "m2", "role": "user"})["rewound_at"])

class StateCommandTest(CliCase):
    def test_prefers_supervisor_state_and_marks_manager(self):
        FakeDaemon.routes["GET /api/supervisor/state"] = (200, {"bots": [{"id": "bot-agm", "name": "AGM"}]})
        out = self.ok("state")
        self.assertTrue(out["bots"][0]["is_manager"])
        self.assertEqual(out["manager_bot_id"], "bot-agm")

    def test_falls_back_to_api_state_on_404(self):
        FakeDaemon.routes["GET /api/state"] = (200, {"projects": [{"id": "p1", "bots": [{"id": "b1", "env": {"K": "sekrit"}}]}]})
        out = self.ok("state")
        self.assertEqual(out["bots"][0]["id"], "b1")
        self.assertNotIn("sekrit", json.dumps(out))

    def test_preserves_identity_diagnostics_on_supervisor_and_raw_state_paths(self):
        cases = [
            (1, None, "missing_instance_identity"),
            (1, " ", "missing_instance_identity"),
            (1, "terminal", None),
            (1, None, None),
            (0, None, None),
            (None, None, None),
        ]
        bots = [{"id": f"b{i}", "env": {"SECRET": "private-fixture"}, "args": ["private-fixture"],
                 "hook_token": "private-fixture", "run": {"id": f"r{i}", "state": "running",
                 "adopted": adopted, "terminal_id": terminal, "identity_recovery_reason": reason,
                 "native_session_id": "native" if i == 3 else None,
                 "env": {"SECRET": "private-fixture"}, "token": "private-fixture"}}
                for i, (adopted, terminal, reason) in enumerate(cases)]
        for key in ("adopted", "terminal_id", "identity_recovery_reason"):
            bots[-1]["run"].pop(key)
        for source in ("supervisor", "raw"):
            with self.subTest(source=source):
                FakeDaemon.seen.clear()
                FakeDaemon.routes["GET /api/supervisor/state"] = (
                    (200, {"bots": bots}) if source == "supervisor" else (404, {}))
                FakeDaemon.routes["GET /api/state"] = (200, {"projects": [{"id": "p1", "bots": bots}]})
                out = self.ok("state")
                self.assertEqual(len(out["bots"]), len(cases))
                for row, (adopted, terminal, reason) in zip(out["bots"], cases):
                    self.assertEqual(row["run"]["adopted"], adopted)
                    self.assertIs(type(row["run"]["adopted"]), type(adopted))
                    self.assertEqual(row["run"]["terminal_id"], terminal)
                    self.assertEqual(row["run"]["identity_recovery_reason"], reason)
                paths = [r["path"] for r in FakeDaemon.seen]
                self.assertEqual("/api/state" in paths, source == "raw")
                self.assertNotIn("private-fixture", json.dumps(out))

    def test_token_never_appears_in_output(self):
        FakeDaemon.routes["GET /api/state"] = (200, {"projects": []})
        code, out, err = self.run_cli("state")
        self.assertEqual(code, 0)
        self.assertNotIn(TOKEN, out + err)
        self.assertIn(TOKEN, [r["token"] for r in FakeDaemon.seen if r["path"].startswith("/api/state")])

    def test_no_raw_flag(self):
        code, _out, _err = self.run_cli("state", "--raw")
        self.assertEqual(code, 2)

class SearchCommandTest(CliCase):
    def test_uses_evidence_endpoint(self):
        FakeDaemon.routes["GET /api/supervisor/evidence"] = (
            200,
            {"messages": [{"id": "m1", "bot_id": "b1", "turn_id": "t1", "content": "登入"}], "has_more": True, "next_cursor": "m1"},
        )
        out = self.ok("search", "登入", "--project", "p1")
        self.assertEqual(out["source"], "evidence")
        self.assertEqual(out["messages"][0]["turn_id"], "t1")
        self.assertIsNone(out["messages"][0]["relay_from"])
        self.assertIsNone(out["messages"][0]["relay_unverified"])
        self.assertEqual(out["next_cursor"], "m1")
        path = [r["path"] for r in FakeDaemon.seen if "evidence" in r["path"]][0]
        self.assertIn("project_id=p1", path)

    def test_falls_back_to_legacy_search_with_a_warning(self):
        FakeDaemon.routes["GET /api/search/messages"] = (200, {"b1": {"hits": 3, "snippet": "…"}})
        out = self.ok("search", "登入")
        self.assertEqual(out["source"], "legacy_search")
        self.assertIn("沒有 message/turn ID", out["note"])

class MessagesCommandTest(CliCase):
    def test_cursor_uses_oldest_seq_when_created_at_order_differs(self):
        def messages_page(path):
            before = urllib.parse.parse_qs(urllib.parse.urlparse(path).query).get("before", [""])[0]
            if before == "oldest-insertion":
                return (200, {
                    "messages": [{
                        "id": "older-page", "seq": 5, "created_at": "2026-09-10T10:02:00Z",
                        "role": "assistant",
                    }],
                    "has_more": False,
                })
            return (200, {
                "messages": [
                    {"id": "newer-insertion", "seq": 20, "created_at": "2026-09-10T10:00:00Z", "role": "user"},
                    {"id": "oldest-insertion", "seq": 10, "created_at": "2026-09-10T10:01:00Z", "role": "assistant"},
                ],
                "has_more": True,
            })

        FakeDaemon.routes["GET /api/bots/b1/messages"] = messages_page
        first = self.ok("messages", "b1")
        self.assertEqual([m["seq"] for m in first["messages"]], [20, 10])
        self.assertEqual(first["next_cursor"], "oldest-insertion")

        second = self.ok("messages", "b1", "--before", first["next_cursor"])
        self.assertEqual([m["id"] for m in second["messages"]], ["older-page"])
        self.assertTrue({m["id"] for m in first["messages"]}.isdisjoint(
            {m["id"] for m in second["messages"]}
        ))
        requests = [r for r in FakeDaemon.seen if r["path"].startswith("/api/bots/b1/messages")]
        second_query = urllib.parse.parse_qs(urllib.parse.urlparse(requests[1]["path"]).query)
        self.assertEqual(second_query["before"], ["oldest-insertion"])

    def test_cursor_comes_from_the_oldest_message(self):
        FakeDaemon.routes["GET /api/bots/b1/messages"] = (
            200,
            {
                "bot_id": "b1",
                "conversation_id": "c1",
                "messages": [{"id": "m5", "role": "user"}, {"id": "m6", "role": "assistant"}],
                "turns": [
                    {
                        "id": "t1",
                        "conversation_id": "c1",
                        "run_id": "r1",
                        "origin": "web",
                        "status": "done",
                        "delivery": "confirmed",
                        "client_request_id": "req-1",
                        "created_at": "2026-09-09T01:00:00Z",
                        "completed_at": "2026-09-09T01:02:00Z",
                    }
                ],
                "has_more": True,
            },
        )
        out = self.ok("messages", "b1")
        self.assertEqual(out["next_cursor"], "m5")
        turn = out["turns"][0]
        self.assertEqual(turn["delivery"], "confirmed")
        self.assertEqual(turn["status"], "done")
        self.assertEqual(turn["completed_at"], "2026-09-09T01:02:00Z")
        self.assertEqual(turn["client_request_id"], "req-1")

    def test_no_cursor_when_no_more(self):
        FakeDaemon.routes["GET /api/bots/b1/messages"] = (200, {"messages": [{"id": "m5"}], "has_more": False})
        self.assertIsNone(self.ok("messages", "b1")["next_cursor"])

class RequestReplyCommandTest(CliCase):
    def test_reads_the_reply_of_one_request(self):
        FakeDaemon.routes["GET /api/relay-requests/r1/reply"] = (200, {"request_id": "r1", "turn_id": "t1", "chars": 2, "reply": "ok"})
        self.assertEqual(self.ok("requests", "--reply", "r1")["reply"], "ok")

    def test_withdraws_a_request(self):
        FakeDaemon.routes["POST /api/relay-requests/r9/withdraw"] = (200, {"withdrawn": True, "request_id": "r9", "error": "withdrawn by sender"})
        out = self.ok("requests", "--withdraw", "r9")
        self.assertTrue(out["withdrawn"])
        self.assertEqual(out["error"], "withdrawn by sender")
        seen = [r for r in FakeDaemon.seen if r["path"] == "/api/relay-requests/r9/withdraw"]
        self.assertEqual(len(seen), 1)
        self.assertEqual(seen[0]["method"], "POST")

    def test_withdraw_rejects_other_modes(self):
        FakeDaemon.routes["POST /api/relay-requests/r9/withdraw"] = (200, {"withdrawn": True})
        code, _out, err = self.run_cli("requests", "--withdraw", "r9", "--open")
        self.assertEqual(code, 2)
        self.assertEqual(json.loads(err)["error"], "bad_args")

class AssignCommandTest(CliCase):
    def test_posts_the_given_request_id(self):
        FakeDaemon.routes["POST /api/supervisor/assignments"] = (200, {"id": "a1", "status": "pending"})
        out = self.ok("assign", "--bot", "b1", "--text", "修登入", "--request-id", "req-1")
        self.assertEqual(out["id"], "a1")
        body = [r["body"] for r in FakeDaemon.seen if r["method"] == "POST"][0]
        self.assertEqual(body, {"target_bot_id": "b1", "text": "修登入", "client_request_id": "req-1"})

    def test_notice_is_marked_as_one(self):
        """通知不是交辦：daemon 要知道它送到就結案，不用你回頭驗收。"""
        FakeDaemon.routes["POST /api/supervisor/assignments"] = (200, {"id": "a9", "kind": "notice"})
        self.ok("assign", "--bot", "b1", "--text", "收到，進 idle", "--request-id", "n-1", "--notice")
        body = [r["body"] for r in FakeDaemon.seen if r["method"] == "POST"][0]
        self.assertEqual(body["kind"], "notice")
        self.assertIs(body["expects_review"], False)

    def test_a_handover_reply_says_so_and_an_unmarked_one_does_not(self):
        """寄件端明講才算回覆（review 2026-09-16 H1）：`--ack`／`--reply-to` 要進 body；沒帶就不能多出這兩個欄位。"""
        FakeDaemon.routes["POST /api/supervisor/assignments"] = (200, {"kind": "handover", "routed": "patrol", "wake": False})
        self.ok("assign", "--bot", "b1", "--text", "收到，我接手", "--request-id", "h-1", "--notice", "--ack", "--reply-to", "ev-7")
        self.ok("assign", "--bot", "b1", "--text", "需要使用者裁示", "--request-id", "h-2", "--notice")
        posted = [r["body"] for r in FakeDaemon.seen if r["method"] == "POST"]
        self.assertIs(posted[0]["ack"], True)
        self.assertEqual(posted[0]["reply_to"], "ev-7")
        self.assertNotIn("ack", posted[1])
        self.assertNotIn("reply_to", posted[1])

    def test_without_the_flag_nothing_changes(self):
        FakeDaemon.routes["POST /api/supervisor/assignments"] = (200, {"id": "a8"})
        self.ok("assign", "--bot", "b1", "--text", "做這個", "--request-id", "t-1")
        body = [r["body"] for r in FakeDaemon.seen if r["method"] == "POST"][0]
        self.assertNotIn("kind", body)
        self.assertNotIn("expects_review", body)

    def test_timeout_reports_delivery_unknown_and_sends_once(self):
        FakeDaemon.routes["POST /api/supervisor/assignments"] = (200, {"id": "a1"})
        FakeDaemon.slow = {"/api/supervisor/assignments"}
        err = self.bad("--timeout", "0.3", "assign", "--bot", "b1", "--text", "x", "--request-id", "req-9")
        self.assertEqual(err["error"], "delivery_unknown")
        self.assertEqual(err["client_request_id"], "req-9")
        posts = [r for r in FakeDaemon.seen if r["path"] == "/api/supervisor/assignments"]
        self.assertEqual(len(posts), 1, "逾時不能自己重送——那會派出第二份同樣的工")

    def test_a_token_fetch_that_times_out_is_not_delivery_unknown(self):
        """取 token（GET /api/session）逾時時，交辦根本還沒送出：不能報「送達未知」叫人去對帳，
        也不能讓呼叫端以為同一個 request id 已經可能派出去。"""
        FakeDaemon.routes["POST /api/supervisor/assignments"] = (200, {"id": "a1"})
        FakeDaemon.slow = {"/api/session"}
        code, _out, err = self.run_cli("--timeout", "0.3", "assign", "--bot", "b1", "--text", "x", "--request-id", "req-tok")
        self.assertNotEqual(code, 0)
        self.assertNotEqual(json.loads(err)["error"], "delivery_unknown")
        self.assertNotEqual(code, 7)
        self.assertEqual([r for r in FakeDaemon.seen if r["method"] == "POST"], [], "token 都沒拿到，不會有任何 POST")

    def test_a_review_whose_token_fetch_times_out_is_not_delivery_unknown(self):
        FakeDaemon.slow = {"/api/session"}
        code, _out, err = self.run_cli("--timeout", "0.3", "review", "a1", "--decision", "accept", "--actor", "AGM", "--source", "test")
        self.assertNotEqual(json.loads(err)["error"], "delivery_unknown")
        self.assertNotEqual(code, 7)

    def test_a_non_utf8_text_file_is_a_bad_arg_not_a_traceback(self):
        f = Path(self.dir.name) / "bin.txt"
        f.write_bytes(b"\xff\xfe not utf8 \x80")
        err = self.bad("assign", "--bot", "b1", "--text-file", str(f), "--request-id", "r-bin")
        self.assertEqual(err["error"], "bad_args")
        self.assertEqual([r for r in FakeDaemon.seen if r["method"] == "POST"], [], "沒送出任何請求")

    def test_a_connection_dropped_after_sending_is_delivery_unknown_not_connect_failed(self):
        FakeDaemon.routes["POST /api/supervisor/assignments"] = (200, {"id": "a1"})
        FakeDaemon.drop = {"/api/supervisor/assignments"}
        err = self.bad("assign", "--bot", "b1", "--text", "x", "--request-id", "req-drop")
        self.assertEqual(err["error"], "delivery_unknown")
        self.assertEqual(err["client_request_id"], "req-drop")
        posts = [r for r in FakeDaemon.seen if r["path"] == "/api/supervisor/assignments"]
        self.assertEqual(len(posts), 1, "不能自己重送")

    def test_oversized_text_is_refused_before_any_request(self):
        err = self.bad("assign", "--bot", "b1", "--text", "x" * (agm.MAX_TEXT_CHARS + 1), "--request-id", "r-big")
        self.assertEqual(err["error"], "bad_args")
        self.assertEqual(err["max_chars"], agm.MAX_TEXT_CHARS)
        self.assertEqual([r for r in FakeDaemon.seen if r["method"] == "POST"], [])

    def test_empty_text_rejected_before_any_request(self):
        err = self.bad("assign", "--bot", "b1", "--text", "   ", "--request-id", "r")
        self.assertEqual(err["error"], "bad_args")
        self.assertEqual([r for r in FakeDaemon.seen if r["method"] == "POST"], [])

    def test_text_file(self):
        f = Path(self.dir.name) / "t.md"
        f.write_text("從檔案來的交辦", encoding="utf-8")
        FakeDaemon.routes["POST /api/supervisor/assignments"] = (200, {"id": "a2"})
        self.ok("assign", "--bot", "b1", "--text-file", str(f), "--request-id", "r2")
        body = [r["body"] for r in FakeDaemon.seen if r["method"] == "POST"][0]
        self.assertEqual(body["text"], "從檔案來的交辦")

class AssignmentsCommandTest(CliCase):
    def setUp(self):
        super().setUp()
        FakeDaemon.routes["GET /api/supervisor/assignments"] = (
            200,
            {
                "assignments": [
                    {"id": "a1", "status": "queued", "client_request_id": "req-1"},
                    {"id": "a2", "status": "completed"},
                    {"id": "a3", "status": "awaiting_review", "turn_status": "completed"},
                    {"id": "a4", "status": "blocked"},
                    {"id": "a5", "status": "quota_blocked", "resume_at": "2026-09-13T01:00:00Z"},
                ]
            },
        )

    def test_filter_by_status(self):
        out = self.ok("assignments", "--status", "queued")
        self.assertEqual([a["id"] for a in out["assignments"]], ["a1"])

    def test_open_includes_awaiting_review_and_blocked(self):
        """回合跑完不等於結案：等驗收與被標阻塞的都還算未結案。"""
        out = self.ok("assignments", "--open")
        self.assertEqual([a["id"] for a in out["assignments"]], ["a1", "a3", "a4", "a5"])
        self.assertEqual(out["awaiting_review"], 1)
        self.assertEqual([a["id"] for a in self.ok("assignments", "--awaiting-review")["assignments"]], ["a3"])

    def test_status_open_matches_open_flag_when_old_daemon_ignores_filter(self):
        FakeDaemon.routes["GET /api/supervisor/assignments"] = (
            200,
            {
                "assignments": [
                    {"id": "a1", "status": "queued"},
                    {"id": "a2", "status": "delivered"},
                    {"id": "a3", "status": "unknown"},
                    {"id": "a4", "status": "awaiting_review"},
                    {"id": "a5", "status": "blocked"},
                    {"id": "a6", "status": "quota_blocked"},
                    {"id": "a7", "status": "completed"},
                ],
                "has_more": False,
                "next_cursor": None,
            },
        )
        by_status = self.ok("assignments", "--status", "open")
        by_flag = self.ok("assignments", "--open")
        self.assertEqual(
            [a["id"] for a in by_status["assignments"]],
            ["a1", "a2", "a3", "a4", "a5", "a6"],
        )
        self.assertEqual(by_status["assignments"], by_flag["assignments"])
        self.assertEqual(by_status["open"], 6)
        self.assertIs(by_status["complete"], True)
        self.assertEqual(
            [a["id"] for a in self.ok("assignments", "--status", "queued")["assignments"]],
            ["a1"],
        )

    def test_single_lookup_prefers_the_detail_endpoint(self):
        FakeDaemon.routes["GET /api/supervisor/assignments/a2"] = (
            200,
            {"id": "a2", "status": "completed", "reviews": [{"decision": "accept", "actor": "AGM"}]},
        )
        out = self.ok("assignments", "--id", "a2")
        self.assertEqual(out["reviews"][0]["decision"], "accept")

    def test_single_lookup_does_not_scan_the_whole_list_when_the_detail_endpoint_answers(self):
        """`--id` 先問 `/assignments/{id}`；答得出來就不該先把整份清單（可能上萬筆、上百頁）翻完再丟掉。
        清單那支壞掉時，詳情那支好好的，指令也不該跟著失敗。"""
        FakeDaemon.routes["GET /api/supervisor/assignments/a2"] = (200, {"id": "a2", "status": "completed"})
        FakeDaemon.routes["GET /api/supervisor/assignments"] = (500, {"error": "boom"})
        out = self.ok("assignments", "--id", "a2")
        self.assertEqual(out["id"], "a2")
        paths = [r["path"] for r in FakeDaemon.seen if r["path"].startswith("/api/supervisor/assignments")]
        self.assertEqual(paths, ["/api/supervisor/assignments/a2"], "詳情答得出來，清單一頁都不用讀")

    def test_single_lookup_falls_back_to_the_list_on_404(self):
        """舊 daemon 沒有 /assignments/{id}：退回清單過濾，不要把 404 當成「查無此筆」。"""
        self.assertEqual(self.ok("assignments", "--id", "req-1")["id"], "a1")

    def test_missing_id_is_not_found(self):
        self.assertEqual(self.bad("assignments", "--id", "nope")["error"], "not_found")

    def test_work_that_keeps_retrying_is_called_out(self):
        """一直重試但從沒送出去的（bot 停了／在忙）最容易看漏：它看起來一直在動。"""
        FakeDaemon.routes["GET /api/supervisor/assignments"] = (
            200,
            {
                "assignments": [
                    {
                        "id": "a9",
                        "status": "queued",
                        "turn_id": None,
                        "attempts": 12,
                        "next_attempt_at": "2026-09-13T01:00:00Z",
                        "error": "bot has no active run",
                        "target_bot_id": "bot-dead",
                    },
                    {"id": "a1", "status": "queued", "turn_id": None, "attempts": 1},
                ]
            },
        )
        out = self.ok("assignments", "--open")
        stuck = out["retrying_undelivered"]
        self.assertEqual([s["id"] for s in stuck], ["a9"], "剛排隊的那筆不算卡住")
        self.assertEqual(stuck[0]["last_error"], "bot has no active run", "要看得到真正的理由，不是 conflict")
        self.assertEqual(stuck[0]["next_attempt_at"], "2026-09-13T01:00:00Z")

    def test_no_retrying_section_when_nothing_is_stuck(self):
        self.assertNotIn("retrying_undelivered", self.ok("assignments", "--open"))

class AssignmentsPagingTest(CliCase):
    """issue #515：過濾要對**全量**做。

    daemon 的清單預設只回最新一頁，而 `blocked`（＝還在等，保持未結案）天生活得比一頁久；
    只對第一頁過濾的話，卡最久的那幾筆會被 `--open` 講成「沒有」。
    """

    ROWS = [
        {"id": "a5", "client_request_id": "crid-5", "status": "completed", "created_at": "2026-09-24T00:00:00.000Z"},
        {"id": "a4", "client_request_id": "crid-4", "status": "completed", "created_at": "2026-09-23T00:00:00.000Z"},
        {"id": "a3", "client_request_id": "crid-3", "status": "completed", "created_at": "2026-09-22T00:00:00.000Z"},
        {"id": "a2", "client_request_id": "crid-2", "status": "blocked", "created_at": "2026-09-19T00:00:00.000Z"},
        {"id": "a1", "client_request_id": "crid-1", "status": "awaiting_review", "created_at": "2026-09-16T00:00:00.000Z"},
    ]

    def setUp(self):
        super().setUp()
        FakeDaemon.routes["GET /api/supervisor/assignments"] = self._page

    @classmethod
    def _page(cls, path: str):
        q = urllib.parse.parse_qs(urllib.parse.urlparse(path).query)
        limit = min(int((q.get("limit") or ["2"])[0]), 2)
        before = (q.get("before") or [None])[0]
        rows = cls.ROWS
        if before:
            key = tuple(json.loads(before))
            rows = [r for r in rows if (r["created_at"], r["id"]) < key]
        chunk, more = rows[:limit], len(rows) > limit
        nxt = json.dumps([chunk[-1]["created_at"], chunk[-1]["id"]]) if more and chunk else None
        return (200, {"assignments": chunk, "has_more": more, "next_cursor": nxt, "limit": limit})

    def _reads(self):
        return [r for r in FakeDaemon.seen if r["method"] == "GET" and r["path"].startswith("/api/supervisor/assignments")]

    def test_open_keeps_paging_until_the_oldest_blocked_work_shows_up(self):
        out = self.ok("assignments", "--open")
        self.assertEqual([a["id"] for a in out["assignments"]], ["a2", "a1"])
        self.assertEqual(out["open"], 2)
        self.assertIs(out["complete"], True)
        self.assertNotIn("note", out)
        self.assertGreater(len(self._reads()), 1, "第一頁看不到 a2／a1，一定要翻頁")

    def test_the_status_filter_is_sent_to_the_daemon(self):
        """issue #543：為了 6 筆未結案把一千多筆搬回來再篩，成本正好落在最需要的那個答案上。"""
        for argv, want in (
            (("assignments", "--open"), "open"),
            (("assignments", "--awaiting-review"), "awaiting_review"),
            (("assignments", "--status", "blocked"), "blocked"),
            (("assignments", "--open", "--awaiting-review"), "open"),
        ):
            FakeDaemon.seen.clear()
            self.ok(*argv)
            q = urllib.parse.parse_qs(urllib.parse.urlparse(self._reads()[0]["path"]).query)
            self.assertEqual(q.get("status"), [want], f"{argv}")
        FakeDaemon.seen.clear()
        self.ok("assignments", "--id", "crid-1")
        q = urllib.parse.parse_qs(urllib.parse.urlparse(self._reads()[0]["path"]).query)
        self.assertNotIn("status", q)
        FakeDaemon.seen.clear()
        self.ok("assignments", "--all")
        q = urllib.parse.parse_qs(urllib.parse.urlparse(self._reads()[0]["path"]).query)
        self.assertNotIn("status", q)

    def test_an_old_daemon_that_ignores_status_still_gets_filtered_here(self):
        """伺服器端過濾是省搬運，不是把客戶端那層換掉：舊 daemon 忽略 status，答案還是要對。"""
        FakeDaemon.routes["GET /api/supervisor/assignments"] = (
            200,
            {"assignments": self.ROWS, "has_more": False, "next_cursor": None},
        )
        out = self.ok("assignments", "--open")
        self.assertEqual([a["id"] for a in out["assignments"]], ["a2", "a1"])
        self.assertEqual(out["open"], 2)

    def test_paging_stops_when_the_cursor_stops_moving(self):
        """拿掉頁數上限（#543）之後，防無窮迴圈的是「游標必須往前走」。"""
        calls = {"n": 0}

        def stuck(_path: str):
            calls["n"] += 1
            more = calls["n"] < 6
            return (200, {"assignments": [self.ROWS[0]], "has_more": more, "next_cursor": "same-cursor" if more else None})

        FakeDaemon.routes["GET /api/supervisor/assignments"] = stuck
        out = self.ok("assignments", "--open")
        self.assertEqual(calls["n"], 2, "第二頁游標沒動就停，不要一直問下去")
        self.assertIs(out["complete"], False)
        self.assertIn("note", out)

    def test_a_client_request_id_outside_the_first_page_is_found(self):
        """`/assignments/{id}` 只吃 assignment id，crid 一定 404 —— 退路掃的必須是全量。"""
        out = self.ok("assignments", "--id", "crid-1")
        self.assertEqual(out["id"], "a1")

    def test_a_plain_listing_still_reads_one_page(self):
        out = self.ok("assignments")
        self.assertEqual([a["id"] for a in out["assignments"]], ["a5", "a4"])
        self.assertEqual(len(self._reads()), 1, "沒有過濾條件就不要多打幾輪")
        self.assertIs(out["complete"], False)
        self.assertIn("note", out)

    def test_all_pages_everything(self):
        out = self.ok("assignments", "--all")
        self.assertEqual(len(out["assignments"]), 5)
        self.assertIs(out["complete"], True)

    def test_an_old_daemon_without_paging_says_so_instead_of_pretending(self):
        FakeDaemon.routes["GET /api/supervisor/assignments"] = (200, {"assignments": self.ROWS[:2]})
        out = self.ok("assignments", "--open")
        self.assertIs(out["complete"], False)
        self.assertIn("note", out)
        err = self.bad("assignments", "--id", "crid-1")
        self.assertEqual(err["error"], "not_found")
        self.assertIs(err["complete"], False)
        self.assertEqual(err["searched"], 2)

class ReviewCommandTest(CliCase):
    def setUp(self):
        super().setUp()
        FakeDaemon.routes["POST /api/supervisor/assignments/a1/review"] = (
            200,
            {"id": "a1", "status": "completed", "review": {"decision": "accept"}},
        )

    def _body(self):
        return [r for r in FakeDaemon.seen if r["method"] == "POST"][0]["body"]

    def test_accept_carries_actor_reason_and_evidence(self):
        out = self.ok("review", "a1", "--decision", "accept", "--reason", "測試通過", "--evidence", "commit abc")
        self.assertEqual(out["status"], "completed")
        body = self._body()
        self.assertEqual(body["decision"], "accept")
        self.assertEqual(body["reason"], "測試通過")
        self.assertEqual(body["evidence"], "commit abc")
        self.assertEqual(body["actor"], "AGM")
        self.assertEqual(body["source"], "cli")

    def test_followup_needs_text_and_a_stable_request_id(self):
        """續作是新的一筆交辦，不是改寫已經送出去的字，所以它要自己的冪等鍵。"""
        self.assertEqual(self.bad("review", "a1", "--decision", "followup")["error"], "bad_args")
        self.assertEqual(
            self.bad("review", "a1", "--decision", "followup", "--followup-text", "把 A 做完")["error"],
            "bad_args",
        )
        self.assertEqual([r for r in FakeDaemon.seen if r["method"] == "POST"], [])
        self.ok(
            "review",
            "a1",
            "--decision",
            "followup",
            "--followup-text",
            "把 A 做完",
            "--followup-request-id",
            "agm-follow-1",
        )
        body = self._body()
        self.assertEqual(body["followup_text"], "把 A 做完")
        self.assertEqual(body["followup_request_id"], "agm-follow-1")

    def test_followup_from_a_file_gets_the_same_checks_as_assign(self):
        """issue #516：續作會變成一筆新的交辦，就該跟 `assign` 走同一組檢查。"""
        good = Path(self.dir.name) / "follow.md"
        good.write_text("  接著把 B 做完  ", encoding="utf-8")
        self.ok("review", "a1", "--decision", "followup", "--followup-file", str(good), "--followup-request-id", "f-1")
        self.assertEqual(self._body()["followup_text"], "接著把 B 做完")

        binary = Path(self.dir.name) / "bin.bin"
        binary.write_bytes(b"\xff\xfe not utf8 \x80")
        err = self.bad("review", "a1", "--decision", "followup", "--followup-file", str(binary), "--followup-request-id", "f-2")
        self.assertEqual(err["error"], "bad_args", "非 UTF-8 是參數錯（exit 2），不是 internal（exit 1）")
        self.assertEqual(err["path"], str(binary))

        err = self.bad("review", "a1", "--decision", "followup", "--followup-file", str(self.dir.name) + "/nope", "--followup-request-id", "f-3")
        self.assertEqual(err["error"], "bad_args")

        err = self.bad("review", "a1", "--decision", "followup", "--followup-text", "   ", "--followup-request-id", "f-4")
        self.assertEqual(err["error"], "bad_args", "只有空白的續作不要送出去")

        err = self.bad("review", "a1", "--decision", "followup", "--followup-text", "x" * (agm.MAX_TEXT_CHARS + 1), "--followup-request-id", "f-5")
        self.assertEqual((err["error"], err["max_chars"]), ("bad_args", agm.MAX_TEXT_CHARS))

        posts = [r for r in FakeDaemon.seen if r["method"] == "POST"]
        self.assertEqual(len(posts), 1, "只有第一次合法的續作送得出去")

    def test_timeout_reports_delivery_unknown_without_retrying(self):
        FakeDaemon.slow.add("/api/supervisor/assignments/a1/review")
        code, _out, err = self.run_cli("--timeout", "0.2", "review", "a1", "--decision", "accept")
        self.assertEqual(code, 7)
        self.assertEqual(json.loads(err)["error"], "delivery_unknown")
        self.assertEqual(len([r for r in FakeDaemon.seen if r["method"] == "POST"]), 1, "逾時不自動重試")

    def test_unknown_decision_is_rejected_by_the_parser(self):
        code, _out, _err = self.run_cli("review", "a1", "--decision", "looks-fine")
        self.assertEqual(code, 2)

class RelayPrincipalOwnerTest(unittest.TestCase):
    def test_nr_relay_default_owner_survives_agent_rename_and_name_reuse(self):
        class Capture:
            def post(self, path, body):
                return body

        args = agm.build_parser().parse_args(["lease", "acquire", "rebuild", "--approval", "ap", "--request-id", "stable-request"])
        for name in ("old-name", "renamed-agent"):
            with patch.dict(os.environ, {"AM_BOT_ID": "stable-bot-id", "AM_AGENT_NAME": name}):
                body = agm.cmd_lease(Capture(), {}, args)
            self.assertEqual(body["owner"], "stable-bot-id")

class ApprovalLeaseCommandTest(CliCase):
    def setUp(self):
        super().setUp()
        FakeDaemon.routes["POST /api/supervisor/approvals"] = (200, {"id": "ap-1", "status": "pending"})
        FakeDaemon.routes["GET /api/supervisor/approvals"] = (200, {"approvals": [{"id": "ap-1", "status": "approved"}]})
        FakeDaemon.routes["POST /api/supervisor/approvals/ap-1/decide"] = (200, {"id": "ap-1", "status": "approved"})
        FakeDaemon.routes["GET /api/supervisor/maintenance/safety"] = (200, {"safe": True, "working": []})
        FakeDaemon.routes["POST /api/supervisor/leases/rebuild/acquire"] = (200, {"lease": {"fence": 3}})
        FakeDaemon.routes["POST /api/supervisor/leases/rebuild/release"] = (200, {"released": True})

    def _last_body(self):
        return [r for r in FakeDaemon.seen if r["method"] == "POST"][-1]["body"]

    def test_request_records_who_what_and_which_commit(self):
        self.assertEqual(self.ok("approval", "request", "--requester", "bot-a", "--purpose", "rebuild",
                                 "--scope", "daemon/", "--commit", "abc123", "--expires-in", "600")["id"], "ap-1")
        body = self._last_body()
        self.assertEqual(
            (body["requester"], body["purpose"], body["target_commit"], body["expires_in_secs"]),
            ("bot-a", "rebuild", "abc123", 600),
        )

    def test_a_given_ttl_is_sent_and_an_omitted_one_is_not(self):
        self.ok("lease", "acquire", "rebuild", "--approval", "ap-1", "--ttl", "120")
        self.assertEqual(self._last_body()["ttl_secs"], 120)
        self.ok("lease", "acquire", "rebuild", "--approval", "ap-1")
        self.assertNotIn("ttl_secs", self._last_body())

    def test_request_can_supersede_its_own_earlier_request(self):
        """換 commit 重新申請：帶上舊的 id，daemon 才接得起等待（SPEC §18.10）；不帶就不送這個欄位。"""
        self.ok("approval", "request", "--requester", "bot-a", "--purpose", "rebuild", "--scope", "daemon/",
                "--commit", "def456", "--supersedes", "ap-0")
        self.assertEqual(self._last_body()["supersedes"], "ap-0")
        self.ok("approval", "request", "--requester", "bot-a", "--purpose", "rebuild", "--scope", "daemon/", "--commit", "def456")
        self.assertNotIn("supersedes", self._last_body())

    def test_request_needs_its_fields(self):
        self.assertEqual(self.bad("approval", "request", "--requester", "bot-a")["error"], "bad_args")
        self.assertEqual([r for r in FakeDaemon.seen if r["method"] == "POST"], [], "缺欄位時不送出請求")

    def test_decide_carries_the_actor(self):
        self.ok("approval", "decide", "ap-1", "--decision", "approve", "--reason", "沒有人在跑")
        body = self._last_body()
        self.assertEqual((body["decision"], body["actor"], body["reason"]), ("approve", "AGM", "沒有人在跑"))

    def test_acquire_needs_an_approval_and_defaults_to_requiring_idle(self):
        """租約不是「我覺得可以」：沒有核准 id 就不該送出。"""
        self.assertEqual(self.bad("lease", "acquire", "rebuild")["error"], "bad_args")
        self.ok("lease", "acquire", "rebuild", "--approval", "ap-1", "--commit", "abc123", "--owner", "bot-a")
        body = self._last_body()
        self.assertEqual((body["approval_id"], body["commit"], body["owner"]), ("ap-1", "abc123", "bot-a"))
        self.assertIs(body["require_idle"], True)

    def test_acquire_always_carries_a_request_id_so_a_lost_response_can_be_replayed(self):
        """`lease_token` 只在 acquire 的回應出現一次；回應丟了要靠同一個 request_id 拿回同一張租約。
        自己給的照送，沒給就自己產一個（高熵、每次不同）。"""
        self.ok("lease", "acquire", "rebuild", "--approval", "ap-1", "--request-id", "my-req-1")
        self.assertEqual(self._last_body()["request_id"], "my-req-1")
        self.ok("lease", "acquire", "rebuild", "--approval", "ap-1")
        first = self._last_body()["request_id"]
        self.assertRegex(first, r"^[0-9a-f]{32}$")
        self.ok("lease", "acquire", "rebuild", "--approval", "ap-1")
        self.assertNotEqual(self._last_body()["request_id"], first)

    def test_an_acquire_that_times_out_is_delivery_unknown_and_names_the_request_id_to_replay(self):
        """逾時＝租約可能已經開了、token 卻沒收到：不能只回含糊的 timeout，要說「用同一個 request_id 重送拿回同一張」，
        而且 CLI 自己不重送（換一個 id 重送會被 lease_held 擋住、窗口握到 TTL）。"""
        FakeDaemon.slow = {"/api/supervisor/leases/rebuild/acquire"}
        err = self.bad("--timeout", "0.3", "lease", "acquire", "rebuild", "--approval", "ap-1", "--request-id", "req-t1")
        self.assertEqual(err["error"], "delivery_unknown")
        self.assertEqual(err["request_id"], "req-t1")
        self.assertIn("req-t1", err["message"])
        posts = [r for r in FakeDaemon.seen if r["path"].endswith("/leases/rebuild/acquire")]
        self.assertEqual(len(posts), 1, "不能自己重送")

    def test_an_acquire_whose_connection_drops_after_sending_is_delivery_unknown(self):
        FakeDaemon.drop = {"/api/supervisor/leases/rebuild/acquire"}
        err = self.bad("lease", "acquire", "rebuild", "--approval", "ap-1", "--request-id", "req-d1")
        self.assertEqual(err["error"], "delivery_unknown")
        self.assertEqual(err["request_id"], "req-d1")

    def test_a_token_fetch_timeout_before_acquire_is_not_delivery_unknown(self):
        """取 token 就逾時＝acquire 根本沒送出（跟 assign 同一條規則）。"""
        FakeDaemon.slow = {"/api/session"}
        code, _out, err = self.run_cli("--timeout", "0.3", "lease", "acquire", "rebuild", "--approval", "ap-1")
        self.assertNotEqual(json.loads(err)["error"], "delivery_unknown")
        self.assertEqual([r for r in FakeDaemon.seen if r["method"] == "POST"], [])

    def test_renew_and_release_need_the_fence(self):
        """fence 是防舊持有人的那道鎖，缺了就不要送。"""
        self.assertEqual(self.bad("lease", "release", "rebuild", "--owner", "bot-a")["error"], "bad_args")
        self.ok("lease", "release", "rebuild", "--owner", "bot-a", "--fence", "3")
        self.assertEqual(self._last_body()["fence"], 3)

    def test_safety_is_a_plain_read(self):
        self.assertIs(self.ok("lease", "safety")["safe"], True)
        self.assertEqual([r for r in FakeDaemon.seen if r["method"] == "POST"], [], "等窗口不會改到任何狀態")

    def test_safety_forwards_repeated_exclusions_as_a_query(self):
        self.ok("lease", "safety", "--exclude-bot", "builder", "--exclude-bot", "manager")
        reads = [r for r in FakeDaemon.seen if r["method"] == "GET" and "/maintenance/safety" in r["path"]]
        self.assertEqual(len(reads), 1)
        self.assertEqual(urllib.parse.parse_qs(urllib.parse.urlparse(reads[0]["path"]).query),
                         {"exclude": ["builder,manager"]})
        self.assertEqual([r for r in FakeDaemon.seen if r["method"] == "POST"], [])
        self.ok("lease", "acquire", "rebuild", "--approval", "ap-1",
                "--exclude-bot", "builder", "--exclude-bot", "manager")
        self.assertEqual(self._last_body()["exclude_bot_ids"], ["builder", "manager"])

class CliSyncReportTest(unittest.TestCase):
    """issue #532：`ops-sync --check` 也要看 `bin/agm`。

    兩段落差的修法完全不同（一個換檔案、一個非重建＋重啟不可），所以報告要分得出來。
    這裡不連真 daemon：`cli_sync_report` 只用到 client 的 `get`／`post`。
    """

    class Fake:
        def __init__(self, payload=None, error=None):
            self.payload = payload
            self.error = error
            self.posted = []

        def get(self, path, query=None):
            if self.error:
                raise RuntimeError(self.error)
            return self.payload

        def post(self, path, body=None):
            self.posted.append((path, body))
            return {"refreshed": True}

    def repo(self, content: bytes) -> Path:
        d = tempfile.TemporaryDirectory()
        self.addCleanup(d.cleanup)
        root = Path(d.name)
        (root / "scripts").mkdir()
        (root / "scripts" / "agm.py").write_bytes(content)
        for args in (["init", "-q"], ["config", "user.email", "t@t"], ["config", "user.name", "t"],
                     ["add", "-A"], ["commit", "-qm", "init"]):
            subprocess.run(["git", "-C", str(root), *args] if args[0] != "init" else ["git", "init", "-q", str(root)],
                           check=True, capture_output=True)
        return root

    def test_the_repo_hash_is_the_same_algorithm_as_the_daemon(self):
        self.assertEqual(agm.short_hash(b""), "cbf29ce48422")
        self.assertEqual(agm.short_hash(b"a"), "af63dc4c8601")

    def test_an_installed_cli_that_is_not_the_embedded_one_is_drift(self):
        body = b"# repo version\n"
        repo = self.repo(body)
        embedded = agm.short_hash(body)
        client = self.Fake({"embedded_hash": embedded,
                            "roles": [{"role": "patrol", "state": "stale", "installed_hash": "deadbeef1234"}]})
        r = agm.cli_sync_report(client, repo, "HEAD")
        self.assertEqual(r["state"], "drift")
        self.assertEqual([x["role"] for x in r["stale_roles"]], ["patrol"])
        self.assertFalse(r["binary_behind"], "binary 本身是跟得上的")
        self.assertIn("--refresh-cli", r["action"])
        self.assertNotIn("重啟", r["action"], "這一種換個檔案就好，不該叫人去重啟 daemon")

    def test_a_binary_older_than_the_repo_needs_a_rebuild_and_restart(self):
        repo = self.repo(b"# repo version\n")
        client = self.Fake({"embedded_hash": agm.short_hash(b"# older\n"),
                            "roles": [{"role": "patrol", "state": "ok", "installed_hash": agm.short_hash(b"# older\n")}]})
        r = agm.cli_sync_report(client, repo, "HEAD")
        self.assertEqual(r["state"], "drift")
        self.assertTrue(r["binary_behind"])
        self.assertIn("重啟 daemon", r["action"])

    def test_everything_matching_is_in_sync(self):
        body = b"# repo version\n"
        repo = self.repo(body)
        client = self.Fake({"embedded_hash": agm.short_hash(body),
                            "roles": [{"role": "patrol", "state": "ok", "installed_hash": agm.short_hash(body)}]})
        r = agm.cli_sync_report(client, repo, "HEAD")
        self.assertEqual(r["state"], "ok")
        self.assertEqual(r["stale_roles"], [])

    def test_a_daemon_that_cannot_be_reached_is_unknown_not_a_failure(self):
        r = agm.cli_sync_report(self.Fake(error="connection refused"), self.repo(b"x\n"), "HEAD")
        self.assertEqual(r["state"], "unknown")
        self.assertIn("connection refused", r["error"])

class LeaseTokenTest(CliCase):
    """issue #517（守 #477）：`lease_token` 不可以走 argv，而守衛本身以前一條測試都沒有。

    它是「只在 acquire 回應出現一次、任何 API 都查不到」的一次性憑證：拿到就能把別人正在
    換 binary 的窗口收掉。守衛全靠 `lease_token_of` 那幾行，失效了不會有任何人發現。
    """

    def setUp(self):
        super().setUp()
        FakeDaemon.routes["POST /api/supervisor/leases/rebuild/release"] = (200, {"released": True})
        FakeDaemon.routes["POST /api/supervisor/leases/rebuild/renew"] = (200, {"lease": {"fence": 3}})
        FakeDaemon.routes["GET /api/supervisor/maintenance/safety"] = (200, {"safe": True})
        self.tok = Path(self.dir.name) / "lease-token"
        self.tok.write_text("one-shot-secret\n", encoding="utf-8")
        os.chmod(self.tok, 0o600)

    def _bodies(self):
        return [r["body"] for r in FakeDaemon.seen if r["method"] == "POST"]

    def test_a_0600_file_gets_the_token_into_the_body_and_never_into_argv(self):
        argv = ["lease", "release", "rebuild", "--owner", "bot-a", "--fence", "3", "--lease-token-file", str(self.tok)]
        code, _out, err = self.run_cli(*argv)
        self.assertEqual(code, 0, err)
        self.assertEqual(self._bodies()[-1]["lease_token"], "one-shot-secret")
        self.assertNotIn("one-shot-secret", " ".join(argv))

    def test_a_file_anyone_else_can_read_is_treated_as_already_leaked(self):
        for mode in (0o640, 0o604, 0o644, 0o666):
            os.chmod(self.tok, mode)
            err = self.bad("lease", "release", "rebuild", "--owner", "b", "--fence", "3", "--lease-token-file", str(self.tok))
            self.assertEqual(err["error"], "bad_args", f"{mode:o}")
            self.assertIn(f"{mode:o}", err["message"], "訊息要講出實際權限，不然不知道要 chmod 什麼")
        self.assertEqual(self._bodies(), [], "被拒的憑證一個請求都不送出去")

    def test_the_path_itself_may_not_be_a_symlink(self):
        """O_NOFOLLOW：驗過的跟讀到的要是同一個檔，而 `os.stat` 會跟著 symlink 走到別人的 0600。"""
        link = Path(self.dir.name) / "link-to-token"
        link.symlink_to(self.tok)
        self.assertTrue(link.is_symlink() and link.exists(), "前提：symlink 真的建起來而且指得到東西")
        err = self.bad("lease", "release", "rebuild", "--owner", "b", "--fence", "3", "--lease-token-file", str(link))
        self.assertEqual(err["error"], "bad_args")
        self.assertNotIn("No such file", err["message"])
        self.assertEqual(self._bodies(), [])
        self.ok("lease", "release", "rebuild", "--owner", "b", "--fence", "3", "--lease-token-file", str(self.tok))
        self.assertEqual(self._bodies()[-1]["lease_token"], "one-shot-secret")

    def test_something_that_is_not_a_regular_file_is_a_bad_arg_not_a_traceback(self):
        """目錄 `fdopen` 會丟 IsADirectoryError、fifo 會讓 open 一直等寫端（整支 CLI 卡住）。"""
        fifo = Path(self.dir.name) / "fifo"
        os.mkfifo(fifo, 0o600)
        for path in (self.dir.name, str(fifo)):
            err = self.bad("lease", "release", "rebuild", "--owner", "b", "--fence", "3", "--lease-token-file", path)
            self.assertEqual(err["error"], "bad_args", path)
        self.assertEqual(self._bodies(), [])

    def test_an_empty_file_is_refused(self):
        empty = Path(self.dir.name) / "empty"
        empty.write_text("", encoding="utf-8")
        os.chmod(empty, 0o600)
        err = self.bad("lease", "release", "rebuild", "--owner", "b", "--fence", "3", "--lease-token-file", str(empty))
        self.assertEqual(err["error"], "bad_args")
        self.assertEqual(self._bodies(), [])

    def test_the_two_ways_of_giving_it_are_mutually_exclusive(self):
        err = self.bad(
            "lease", "release", "rebuild", "--owner", "b", "--fence", "3",
            "--lease-token-file", str(self.tok), "--lease-token", "inline",
        )
        self.assertEqual(err["error"], "bad_args")
        self.assertEqual(self._bodies(), [], "含糊不清的時候什麼都不送")

    def test_a_dash_reads_the_token_from_stdin(self):
        code, _out, _err = self.run_cli(
            "lease", "renew", "rebuild", "--owner", "b", "--fence", "3", "--lease-token", "-", stdin="from-stdin\n"
        )
        self.assertEqual(code, 0)
        self.assertEqual(self._bodies()[-1]["lease_token"], "from-stdin")
        code, _out, err = self.run_cli(
            "lease", "renew", "rebuild", "--owner", "b", "--fence", "3", "--lease-token", "-", stdin=""
        )
        self.assertEqual(code, 2)
        self.assertEqual(json.loads(err)["error"], "bad_args")

    def test_release_without_a_token_still_sends_the_owner_and_fence(self):
        """舊的租約（token 出現之前拿的）還交得回來：沒帶就是不帶這個欄位，不是空字串。"""
        self.ok("lease", "release", "rebuild", "--owner", "b", "--fence", "3")
        self.assertNotIn("lease_token", self._bodies()[-1])

    def test_safety_forwards_the_owner_and_the_approval_it_is_waiting_on(self):
        """SPEC §18.10「自己的租約不擋自己」：`--owner` 要真的進 query，不然等的是別人的答案。"""
        self.ok("lease", "safety", "--owner", "bot-a", "--approval", "ap-1", "--exclude-bot", "builder")
        read = [r for r in FakeDaemon.seen if r["method"] == "GET" and "/maintenance/safety" in r["path"]][-1]
        self.assertEqual(
            urllib.parse.parse_qs(urllib.parse.urlparse(read["path"]).query),
            {"exclude": ["builder"], "approval": ["ap-1"], "owner": ["bot-a"]},
        )
        self.ok("lease", "safety")
        read = [r for r in FakeDaemon.seen if r["method"] == "GET" and "/maintenance/safety" in r["path"]][-1]
        self.assertEqual(urllib.parse.parse_qs(urllib.parse.urlparse(read["path"]).query), {})

    def test_a_forced_release_needs_a_reason(self):
        err = self.bad("lease", "release", "rebuild", "--owner", "b", "--fence", "3", "--force")
        self.assertEqual(err["error"], "bad_args")
        self.assertEqual(self._bodies(), [])
        self.ok("lease", "release", "rebuild", "--owner", "b", "--fence", "3", "--force", "--reason", "持有者的 pane 沒了")
        self.assertEqual((self._bodies()[-1]["force"], self._bodies()[-1]["reason"]), (True, "持有者的 pane 沒了"))

class PersonaCommandTest(CliCase):
    def setUp(self):
        super().setUp()
        FakeDaemon.routes["GET /api/supervisor/persona"] = (
            200,
            {
                "stored": {"version": 3, "hash": "fnv1a64:abc", "source": "api", "text": "你是 AGM。（全文）"},
                "embedded": {"hash": "fnv1a64:def"},
                "loaded": {"status": "unverified"},
                "upgrade_available": True,
                "needs_restart": False,
            },
        )
        FakeDaemon.routes["PUT /api/supervisor/persona"] = (200, {"stored": {"version": 4}})
        FakeDaemon.routes["POST /api/supervisor/persona/adopt-embedded"] = (200, {"changed": True, "version": 5})

    def test_show_hides_the_full_text_unless_asked(self):
        """人設很長，預設不要整段倒進總管的對話紀錄裡。"""
        out = self.ok("persona", "show")
        self.assertNotIn("text", out["stored"])
        self.assertEqual(out["stored"]["version"], 3)
        self.assertIn("text", self.ok("persona", "show", "--full")["stored"])

    def test_show_never_claims_the_session_loaded_it(self):
        out = self.ok("persona", "show")
        self.assertEqual(out["loaded"]["status"], "unverified")
        self.assertNotEqual(out["loaded"]["status"], "verified")

    def test_set_needs_text_and_passes_the_expected_version(self):
        self.assertEqual(self.bad("persona", "set")["error"], "bad_args")
        self.ok("persona", "set", "--text", "新版人設", "--expected-version", "3")
        body = [r for r in FakeDaemon.seen if r["method"] == "PUT"][-1]["body"]
        self.assertEqual((body["text"], body["expected_version"]), ("新版人設", 3))

    def test_set_from_a_file_and_a_non_utf8_one_is_a_bad_arg(self):
        """issue #516：`--file` 跟 `--text-file` 是同一件事，錯法也該一樣。"""
        good = Path(self.dir.name) / "persona.md"
        good.write_text("新的人設", encoding="utf-8")
        self.ok("persona", "set", "--file", str(good))
        self.assertEqual([r for r in FakeDaemon.seen if r["method"] == "PUT"][-1]["body"]["text"], "新的人設")
        binary = Path(self.dir.name) / "persona.bin"
        binary.write_bytes(b"\xff\xfe\x00")
        err = self.bad("persona", "set", "--file", str(binary))
        self.assertEqual(err["error"], "bad_args")
        self.assertEqual(err["path"], str(binary))

    def test_adopt_embedded_is_explicit(self):
        """內嵌版只會透過這支明確的遷移覆蓋持久版，不會是 setup 的副作用。"""
        self.assertEqual(self.ok("persona", "adopt-embedded", "--reason", "跟上新版")["version"], 5)
        body = [r for r in FakeDaemon.seen if r["method"] == "POST"][-1]["body"]
        self.assertEqual((body["actor"], body["reason"]), ("AGM", "跟上新版"))

    def test_old_daemon_says_unsupported(self):
        FakeDaemon.routes.pop("GET /api/supervisor/persona")
        self.assertEqual(self.bad("persona", "show")["error"], "unsupported")

class RemoteCommandRemovedTest(CliCase):
    def test_remote_is_no_longer_a_subcommand(self):
        """手機 Remote Control 已廢（#1477）：`agm remote` 不存在，也不會再打 /api/supervisor/remote。"""
        code, _out, _err = self.run_cli("remote", "show")
        self.assertEqual(code, 2, "argparse 不認得的子命令")
        self.assertEqual(FakeDaemon.seen, [], "什麼請求都不該送出")

class BuildInputsCommandTest(CliCase):
    def test_lists_the_embedded_paths(self):
        """例行更新判斷「只動到 docs」要吃這份清單，不然 persona 改了會被當成不必重建。"""
        FakeDaemon.routes["GET /api/supervisor/build-inputs"] = (
            200,
            {"paths": ["daemon", "web", "docs/goals/agm-supervisor-persona.md", "scripts/agm.py"]},
        )
        self.assertIn("docs/goals/agm-supervisor-persona.md", self.ok("build-inputs")["paths"])

    def test_old_daemon_says_unsupported(self):
        self.assertEqual(self.bad("build-inputs")["error"], "unsupported")

class IncidentsCommandTest(CliCase):
    def test_lists_open_incidents(self):
        FakeDaemon.routes["GET /api/supervisor/incidents"] = (
            200,
            {"incidents": [{"kind": "host_disconnected", "resource": "mac2"}], "open": 1},
        )
        self.assertEqual(self.ok("incidents")["open"], 1)
        self.ok("incidents", "--all")
        self.assertIn("all=1", FakeDaemon.seen[-1]["path"])

    def test_old_daemon_says_unsupported_rather_than_pretending(self):
        self.assertEqual(self.bad("incidents")["error"], "unsupported")

class ExpertBotCommandsTest(CliCase):
    def test_models_and_quota_use_the_daemon_address_with_bot_proof(self):
        FakeDaemon.routes["GET /api/models"] = (200, {"models": []})
        FakeDaemon.routes["GET /api/quota"] = (200, {})
        with patch.dict(os.environ, {"AM_BOT_ID": "bot-a", "AM_BOT_TOKEN": "bot-secret", "AM_DAEMON_URL": f"http://127.0.0.1:{self.port}", "AGM_RUNTIME_DIR": "/nonexistent"}):
            self.ok("models", "--kind", "codex")
            self.ok("quota")
        self.assertEqual([(r["bot_id"], r["bot_token"], r["token"]) for r in FakeDaemon.seen], [("bot-a", "bot-secret", None)] * 2)

    def test_lineage_subcommands_call_the_project_routes_with_bot_proof(self):
        session = {"line": "web", "session_id": "sess-2", "state": "checkpoint"}
        FakeDaemon.routes["GET /api/projects/p1/lineage"] = (200, {"project_id": "p1", "sessions": [session]})
        FakeDaemon.routes["POST /api/projects/p1/lineage"] = (200, {"session": dict(session, state="active")})
        FakeDaemon.routes["POST /api/projects/p1/lineage/advance"] = (200, {"session": session, "retired": {"session_id": "sess-1", "state": "retired"}})
        FakeDaemon.routes["POST /api/projects/p1/lineage/retire"] = (200, {"session": dict(session, state="retired")})
        with patch.dict(os.environ, {"AM_BOT_ID": "bot-a", "AM_BOT_TOKEN": "bot-secret", "AM_PROJECT_ID": "p1", "AM_DAEMON_URL": f"http://127.0.0.1:{self.port}", "AGM_RUNTIME_DIR": "/nonexistent"}):
            self.assertEqual(self.ok("lineage", "list")["sessions"], [session])
            self.ok("lineage", "list", "--line", "web", "--state", "checkpoint")
            self.assertEqual(self.ok("lineage", "add", "web", "sess-2", "--parent", "sess-1", "--role", "thinker", "--context-tokens", "1200")["session"]["state"], "active")
            advanced = self.ok("lineage", "advance", "web", "sess-2", "--parent", "sess-1", "--head", "0b43a28e4", "--summary", "merged the quota fix")
            self.assertEqual(advanced["retired"]["session_id"], "sess-1")
            self.ok("lineage", "advance", "web", "sess-2")
            self.assertEqual(self.ok("lineage", "retire", "sess-2")["session"]["state"], "retired")
        seen = FakeDaemon.seen
        self.assertEqual([(r["method"], r["path"]) for r in seen], [
            ("GET", "/api/projects/p1/lineage"),
            ("GET", "/api/projects/p1/lineage?line=web&state=checkpoint"),
            ("POST", "/api/projects/p1/lineage"),
            ("POST", "/api/projects/p1/lineage/advance"),
            ("POST", "/api/projects/p1/lineage/advance"),
            ("POST", "/api/projects/p1/lineage/retire"),
        ])
        for request in seen:
            self.assertEqual((request["bot_id"], request["bot_token"], request["token"]), ("bot-a", "bot-secret", None))
        self.assertEqual(seen[2]["body"], {"line": "web", "session_id": "sess-2", "parent_session_id": "sess-1", "role": "thinker", "context_tokens": 1200})
        self.assertEqual(seen[3]["body"], {"line": "web", "session_id": "sess-2", "parent_session_id": "sess-1", "head_sha": "0b43a28e4", "summary": "merged the quota fix"})
        self.assertEqual(seen[4]["body"], {"line": "web", "session_id": "sess-2"}, "沒給的欄位不送，daemon 才不會動到既有值")
        self.assertEqual(seen[5]["body"], {"session_id": "sess-2"})

    def test_lineage_needs_a_project_and_surfaces_daemon_refusals(self):
        FakeDaemon.routes["POST /api/projects/p1/lineage/advance"] = (403, {"error": "forbidden", "reason": "role_required"})
        FakeDaemon.routes["POST /api/projects/p1/lineage/retire"] = (404, {"error": "not_found", "reason": "lineage_session_not_found"})
        env = {"AM_BOT_ID": "bot-a", "AM_BOT_TOKEN": "bot-secret", "AM_DAEMON_URL": f"http://127.0.0.1:{self.port}", "AGM_RUNTIME_DIR": "/nonexistent"}
        with patch.dict(os.environ, env):
            os.environ.pop("AM_PROJECT_ID", None)
            self.assertEqual(self.bad("lineage", "list")["error"], "no_project")
            self.assertEqual(FakeDaemon.seen, [])
        with patch.dict(os.environ, dict(env, AM_PROJECT_ID="p1")):
            self.assertNotEqual(self.run_cli("lineage", "advance", "web")[0], 0, "session_id 必填")
            self.assertNotEqual(self.run_cli("lineage", "advance", "web", "s", "--role", "boss")[0], 0)
            self.assertEqual(FakeDaemon.seen, [])
            refused = self.bad("lineage", "advance", "web", "sess-2")
            self.assertIn("role_required", json.dumps(refused))
            missing = self.bad("lineage", "retire", "nope")
            self.assertIn("lineage_session_not_found", json.dumps(missing))

    def test_ledger_subcommands_patch_each_op_with_bot_proof(self):
        item = {"id": "01X", "code": "L3", "version": 4, "status": "untriaged"}
        FakeDaemon.routes["GET /api/projects/p1/ledger"] = (200, {"items": [item], "counts": {"open": 1}})
        FakeDaemon.routes["PATCH /api/projects/p1/ledger/L3"] = (200, dict(item, version=5))
        env = {"AM_BOT_ID": "bot-a", "AM_BOT_TOKEN": "bot-secret", "AM_PROJECT_ID": "p1", "AM_DAEMON_URL": f"http://127.0.0.1:{self.port}", "AGM_RUNTIME_DIR": "/nonexistent"}
        with patch.dict(os.environ, env):
            self.assertEqual(self.ok("ledger", "list")["items"], [item])
            self.ok("ledger", "list", "--status", "all", "--owner", "unassigned")
            self.assertEqual(self.ok("ledger", "claim", "L3", "--expect-version", "4")["version"], 5)
            self.ok("ledger", "handback", "L3", "--expect-version", "5")
            self.ok("ledger", "handback", "L3", "--expect-version", "5", "--to", "bot-b")
            self.ok("ledger", "update", "L3", "--expect-version", "6", "--status", "answered", "--deliverable", "commit abc1234", "--wait-for", "")
            self.ok("ledger", "merge", "L3", "--expect-version", "7", "--into", "L1")
            self.ok("ledger", "cancel", "L3", "--expect-version", "8")
            self.ok("ledger", "cancel", "L3", "--expect-version", "8", "--reason", "dup")
        seen = FakeDaemon.seen
        self.assertEqual([(r["method"], r["path"]) for r in seen[:2]], [
            ("GET", "/api/projects/p1/ledger"),
            ("GET", "/api/projects/p1/ledger?status=all&owner=unassigned"),
        ])
        self.assertTrue(all((r["method"], r["path"]) == ("PATCH", "/api/projects/p1/ledger/L3") for r in seen[2:]))
        for request in seen:
            self.assertEqual((request["bot_id"], request["bot_token"], request["token"]), ("bot-a", "bot-secret", None))
        self.assertEqual([r["body"] for r in seen[2:]], [
            {"op": "claim", "expected_version": 4},
            {"op": "handback", "expected_version": 5},
            {"op": "handback", "expected_version": 5, "owner_bot_id": "bot-b"},
            {"op": "update", "expected_version": 6, "status": "answered", "deliverable": "commit abc1234", "wait_for": ""},
            {"op": "merge", "expected_version": 7, "merged_into_id": "L1"},
            {"op": "cancel", "expected_version": 8},
            {"op": "cancel", "expected_version": 8, "close_reason": "dup"},
        ])

    def test_ledger_rejects_bad_args_locally_and_surfaces_version_conflicts(self):
        FakeDaemon.routes["PATCH /api/projects/p1/ledger/L3"] = (409, {"error": "ledger_version_conflict", "current_version": 9, "current_owner_bot_id": "bot-b"})
        env = {"AM_BOT_ID": "bot-a", "AM_BOT_TOKEN": "bot-secret", "AM_DAEMON_URL": f"http://127.0.0.1:{self.port}", "AGM_RUNTIME_DIR": "/nonexistent"}
        with patch.dict(os.environ, env):
            os.environ.pop("AM_PROJECT_ID", None)
            self.assertEqual(self.bad("ledger", "list")["error"], "no_project")
        with patch.dict(os.environ, dict(env, AM_PROJECT_ID="p1")):
            self.assertNotEqual(self.run_cli("ledger", "claim", "L3")[0], 0, "--expect-version 必填")
            self.assertNotEqual(self.run_cli("ledger", "merge", "L3", "--expect-version", "1")[0], 0, "--into 必填")
            self.assertEqual(self.bad("ledger", "update", "L3", "--expect-version", "1")["error"], "bad_args")
            self.assertEqual(FakeDaemon.seen, [])
            conflict = self.bad("ledger", "claim", "L3", "--expect-version", "4")
            self.assertIn("ledger_version_conflict", json.dumps(conflict))
            self.assertIn("9", json.dumps(conflict))

    def test_lineage_pick_single_cross_and_unmatched(self):
        res = self.ok("lineage", "pick", "web/src/App.tsx", "web/package.json")
        self.assertEqual(res["line"], "web")
        self.assertEqual(res["lines"], {"web": ["web/src/App.tsx", "web/package.json"]})
        self.assertEqual(res["unmatched"], [])

        res = self.ok("lineage", "pick", "web/src/App.tsx", "scripts/agm.py")
        self.assertIsNone(res["line"])
        self.assertEqual(res["lines"], {"web": ["web/src/App.tsx"], "ops": ["scripts/agm.py"]})
        self.assertEqual(res["unmatched"], [])

        res = self.ok("lineage", "pick", "web/src/App.tsx", "unknown/path.txt")
        self.assertIsNone(res["line"])
        self.assertEqual(res["lines"], {"web": ["web/src/App.tsx"]})
        self.assertEqual(res["unmatched"], ["unknown/path.txt"])

        res = self.ok("lineage", "pick", "unknown/a.txt", "unknown/b.txt")
        self.assertIsNone(res["line"])
        self.assertEqual(res["lines"], {})
        self.assertEqual(res["unmatched"], ["unknown/a.txt", "unknown/b.txt"])

        res = self.ok("lineage", "pick", "web/a.ts", "web/a.ts")
        self.assertEqual(res["line"], "web")
        self.assertEqual(res["lines"]["web"], ["web/a.ts"])

    def test_lineage_pick_glob_rules_and_error_cases(self):
        with tempfile.TemporaryDirectory() as tmpdir:
            tmppath = Path(tmpdir)
            cfg = tmppath / "lines.toml"
            cfg.write_text("""
[lines.quota]
paths = ["crates/am-base/src/quota*", "daemon/src/quota*.rs"]

[lines.single_star]
paths = ["dir/*"]
""", encoding="utf-8")
            res = self.ok("lineage", "pick", "--lines-file", str(cfg), "crates/am-base/src/quota_claude.rs")
            self.assertEqual(res["line"], "quota")
            self.assertEqual(res["lines"]["quota"], ["crates/am-base/src/quota_claude.rs"])

            res = self.ok("lineage", "pick", "--lines-file", str(cfg), "dir/sub/file.txt", "dir/file.txt")
            self.assertIsNone(res["line"])
            self.assertEqual(res["lines"]["single_star"], ["dir/file.txt"])
            self.assertEqual(res["unmatched"], ["dir/sub/file.txt"])

            err = self.bad("lineage", "pick", "--lines-file", str(tmppath / "missing.toml"), "a.txt")
            self.assertEqual(err["error"], "no_lines_config")

            bad_cfg = tmppath / "bad.toml"
            bad_cfg.write_text("not a valid toml = [", encoding="utf-8")
            err = self.bad("lineage", "pick", "--lines-file", str(bad_cfg), "a.txt")
            self.assertEqual(err["error"], "invalid_lines_toml")

            invalid_name_cfg = tmppath / "invalid_name.toml"
            invalid_name_cfg.write_text("""
[lines."_invalid"]
paths = ["web/**"]
""", encoding="utf-8")
            err = self.bad("lineage", "pick", "--lines-file", str(invalid_name_cfg), "a.txt")
            self.assertEqual(err["error"], "invalid_line_name")

    def test_lineage_since_diff_and_prompt_prefix(self):
        with tempfile.TemporaryDirectory() as repo_dir:
            root = Path(repo_dir)
            for args in (["init", "-q"], ["config", "user.email", "t@t"], ["config", "user.name", "t"]):
                subprocess.run(["git", "-C", str(root), *args], check=True, capture_output=True)

            lines_file = root / "lines.toml"
            lines_file.write_text("""
[lines.web]
paths = ["web/**"]

[lines.ops]
paths = ["scripts/**"]
""", encoding="utf-8")

            (root / "web").mkdir(parents=True, exist_ok=True)
            (root / "web" / "App.tsx").write_text("export const App = 1;\n", encoding="utf-8")
            (root / "scripts").mkdir(parents=True, exist_ok=True)
            (root / "scripts" / "tool.sh").write_text("#!/bin/sh\n", encoding="utf-8")
            subprocess.run(["git", "-C", str(root), "add", "-A"], check=True, capture_output=True)
            subprocess.run(["git", "-C", str(root), "commit", "-qm", "checkpoint commit"], check=True, capture_output=True)
            chk_sha = subprocess.run(["git", "-C", str(root), "rev-parse", "HEAD"], check=True, capture_output=True, text=True).stdout.strip()

            (root / "web" / "App.tsx").write_text("export const App = 2;\n", encoding="utf-8")
            (root / "web" / "index.html").write_text("<html/>\n", encoding="utf-8")
            (root / "scripts" / "tool.sh").write_text("#!/bin/sh\necho 1\n", encoding="utf-8")
            subprocess.run(["git", "-C", str(root), "add", "-A"], check=True, capture_output=True)
            subprocess.run(["git", "-C", str(root), "commit", "-qm", "update web and scripts"], check=True, capture_output=True)

            session = {"line": "web", "session_id": "sess-chk-1", "state": "checkpoint", "head_sha": chk_sha}
            FakeDaemon.routes["GET /api/projects/p1/lineage"] = (200, {"project_id": "p1", "sessions": [session]})

            env = {"AM_BOT_ID": "bot-a", "AM_BOT_TOKEN": "bot-secret", "AM_PROJECT_ID": "p1", "AM_DAEMON_URL": f"http://127.0.0.1:{self.port}", "AGM_RUNTIME_DIR": "/nonexistent"}
            with patch.dict(os.environ, env):
                res = self.ok("lineage", "since", "web", "--repo", str(root), "--lines-file", str(lines_file))
                self.assertEqual(res["line"], "web")
                self.assertEqual(res["checkpoint_session"], "sess-chk-1")
                self.assertEqual(res["head_sha"], chk_sha)
                self.assertIn("web/App.tsx", res["diff_stat"])
                self.assertIn("web/index.html", res["diff_stat"])
                self.assertNotIn("scripts/tool.sh", res["diff_stat"])
                self.assertIn(f"上次之後這條線動過的檔案（{chk_sha}..HEAD）：", res["prompt_prefix"])
                self.assertIn("涉及的請重讀。", res["prompt_prefix"])

                head_sha = subprocess.run(["git", "-C", str(root), "rev-parse", "HEAD"], check=True, capture_output=True, text=True).stdout.strip()
                session_ops = {"line": "ops", "session_id": "sess-chk-ops", "state": "checkpoint", "head_sha": head_sha}
                FakeDaemon.routes["GET /api/projects/p1/lineage"] = (200, {"project_id": "p1", "sessions": [session_ops]})
                res_ops = self.ok("lineage", "since", "ops", "--repo", str(root), "--lines-file", str(lines_file))
                self.assertEqual(res_ops["diff_stat"], "")
                self.assertIn("（無變動）", res_ops["prompt_prefix"])

    def test_lineage_since_error_cases(self):
        with tempfile.TemporaryDirectory() as repo_dir:
            root = Path(repo_dir)
            for args in (["init", "-q"], ["config", "user.email", "t@t"], ["config", "user.name", "t"]):
                subprocess.run(["git", "-C", str(root), *args], check=True, capture_output=True)
            (root / "dummy.txt").write_text("hello", encoding="utf-8")
            subprocess.run(["git", "-C", str(root), "add", "-A"], check=True, capture_output=True)
            subprocess.run(["git", "-C", str(root), "commit", "-qm", "init"], check=True, capture_output=True)

            lines_file = root / "lines.toml"
            lines_file.write_text("""
[lines.web]
paths = ["web/**"]
""", encoding="utf-8")

            env = {"AM_BOT_ID": "bot-a", "AM_BOT_TOKEN": "bot-secret", "AM_PROJECT_ID": "p1", "AM_DAEMON_URL": f"http://127.0.0.1:{self.port}", "AGM_RUNTIME_DIR": "/nonexistent"}
            with patch.dict(os.environ, env):
                code, out, err = self.run_cli("lineage", "since", "_invalid", "--repo", str(root), "--lines-file", str(lines_file))
                self.assertEqual(code, 2)
                self.assertEqual(json.loads(err)["error"], "invalid_line")

                FakeDaemon.routes["GET /api/projects/p1/lineage"] = (200, {"project_id": "p1", "sessions": []})
                err = self.bad("lineage", "since", "web", "--repo", str(root), "--lines-file", str(lines_file))
                self.assertEqual(err["error"], "no_checkpoint")

                FakeDaemon.routes["GET /api/projects/p1/lineage"] = (200, {"project_id": "p1", "sessions": [{"line": "web", "session_id": "s1", "state": "checkpoint"}]})
                err = self.bad("lineage", "since", "web", "--repo", str(root), "--lines-file", str(lines_file))
                self.assertEqual(err["error"], "no_head_sha")

                FakeDaemon.routes["GET /api/projects/p1/lineage"] = (200, {"project_id": "p1", "sessions": [{"line": "unknown", "session_id": "s2", "state": "checkpoint", "head_sha": "abc1234"}]})
                err = self.bad("lineage", "since", "unknown", "--repo", str(root), "--lines-file", str(lines_file))
                self.assertEqual(err["error"], "unknown_line")

                FakeDaemon.routes["GET /api/projects/p1/lineage"] = (200, {"project_id": "p1", "sessions": [{"line": "web", "session_id": "s3", "state": "checkpoint", "head_sha": "0123456789abcdef0123456789abcdef01234567"}]})
                err = self.bad("lineage", "since", "web", "--repo", str(root), "--lines-file", str(lines_file))
                self.assertEqual(err["error"], "sha_not_found")
                self.assertIn("git fetch", err["message"])

    def _setup_lineage_repo(self, root: Path):
        for args in (["init", "-q"], ["config", "user.email", "t@t"], ["config", "user.name", "t"]):
            subprocess.run(["git", "-C", str(root), *args], check=True, capture_output=True)
        lines_file = root / "lines.toml"
        lines_file.write_text("[lines.web]\npaths = [\"web/**\"]\n\n[lines.ops]\npaths = [\"scripts/**\"]\n", encoding="utf-8")
        (root / "web").mkdir(parents=True, exist_ok=True)
        (root / "web" / "App.tsx").write_text("export const App = 1;\n", encoding="utf-8")
        subprocess.run(["git", "-C", str(root), "add", "-A"], check=True, capture_output=True)
        subprocess.run(["git", "-C", str(root), "commit", "-qm", "checkpoint"], check=True, capture_output=True)
        chk_sha = subprocess.run(["git", "-C", str(root), "rev-parse", "HEAD"], check=True, capture_output=True, text=True).stdout.strip()
        (root / "web" / "App.tsx").write_text("export const App = 2;\n", encoding="utf-8")
        subprocess.run(["git", "-C", str(root), "add", "-A"], check=True, capture_output=True)
        subprocess.run(["git", "-C", str(root), "commit", "-qm", "change"], check=True, capture_output=True)
        prompt_file = root / "task.md"
        prompt_file.write_text("請修好 App.tsx 的按鈕", encoding="utf-8")
        return lines_file, chk_sha, prompt_file

    def _write_fake_bin(self, path: Path, script: str) -> Path:
        path.write_text(script, encoding="utf-8")
        path.chmod(0o755)
        return path

    def test_lineage_dispatch_resume_expert_mode(self):
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            lines_file, chk_sha, prompt_file = self._setup_lineage_repo(root)
            codex_log = root / "codex.log"
            fake_codex = self._write_fake_bin(
                root / "fake-codex",
                f"#!/usr/bin/env python3\nimport json, sys\nopen({str(codex_log)!r}, 'a').write(json.dumps(sys.argv[1:]) + '\\n')\nprint(json.dumps({{'type': 'thread.started', 'thread_id': 'bak-sess-1'}}))\n",
            )
            cp = {"line": "web", "session_id": "chk-sess-1", "state": "checkpoint", "head_sha": chk_sha}
            FakeDaemon.routes["GET /api/projects/p1/lineage"] = (200, {"project_id": "p1", "sessions": [cp]})
            FakeDaemon.routes["POST /api/projects/p1/lineage/claim"] = (200, {"claim": {"id": "clm-1", "line": "web", "mode": "resume", "base_session_id": "chk-sess-1", "backup_session_id": "bak-sess-1", "state": "open"}, "checkpoint": cp})
            FakeDaemon.routes["GET /api/supervisor/state"] = (200, {"projects": [{"id": "p1", "bots": [{"id": "b-exec", "name": "exec", "kind": "codex", "run": {"id": "r1", "state": "running", "agent_status": "idle"}}]}]})
            FakeDaemon.routes["POST /api/bots/b-exec/restart"] = (200, {"run_id": "r2", "resumed": True, "session_id": "chk-sess-1", "resume_outcome": "verified"})
            FakeDaemon.routes["POST /api/bots/b-exec/prompt"] = (200, {"ok": True, "turn_id": "t1"})

            env = {
                "AM_BOT_ID": "bot-mgr", "AM_BOT_TOKEN": "bot-secret", "AM_PROJECT_ID": "p1",
                "AM_DAEMON_URL": f"http://127.0.0.1:{self.port}", "AGM_RUNTIME_DIR": "/nonexistent",
                "AGM_CODEX_BIN": str(fake_codex),
            }
            with patch.dict(os.environ, env):
                out = self.ok("lineage", "dispatch", "--paths", "web/App.tsx", "--prompt-file", str(prompt_file), "--bot", "b-exec", "--repo", str(root), "--lines-file", str(lines_file))
            self.assertEqual(out["line"], "web")
            self.assertEqual(out["mode"], "resume")
            self.assertEqual(out["claim_id"], "clm-1")
            self.assertEqual(out["base_session_id"], "chk-sess-1")
            self.assertEqual(out["backup_session_id"], "bak-sess-1")
            self.assertEqual(out["work_session_id"], "chk-sess-1")
            self.assertEqual(out["worker"], {"kind": "bot", "bot_id": "b-exec"})
            codex_argv = json.loads(codex_log.read_text(encoding="utf-8").strip())
            self.assertEqual(codex_argv, ["exec", "fork", "--json", "chk-sess-1"])
            prompt_call = [r for r in FakeDaemon.seen if r["path"] == "/api/bots/b-exec/prompt"][0]
            self.assertIn(f"上次之後這條線動過的檔案（{chk_sha}..HEAD）：", prompt_call["body"]["text"])
            self.assertTrue(prompt_call["body"]["text"].endswith("請修好 App.tsx 的按鈕"))

    def test_lineage_dispatch_expert_manager_reads_target_via_peers_when_supervisor_state_is_refused(self):
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            lines_file, chk_sha, prompt_file = self._setup_lineage_repo(root)
            codex_log = root / "codex.log"
            fake_codex = self._write_fake_bin(
                root / "fake-codex",
                f"#!/usr/bin/env python3\nimport json, sys\nopen({str(codex_log)!r}, 'a').write(json.dumps(sys.argv[1:]) + '\\n')\nprint(json.dumps({{'type': 'thread.started', 'thread_id': 'bak-sess-1'}}))\n",
            )
            cp = {"line": "web", "session_id": "chk-sess-1", "state": "checkpoint", "head_sha": chk_sha}
            FakeDaemon.routes["GET /api/projects/p1/lineage"] = (200, {"project_id": "p1", "sessions": [cp]})
            FakeDaemon.routes["POST /api/projects/p1/lineage/claim"] = (200, {"claim": {"id": "clm-1", "line": "web", "mode": "resume", "base_session_id": "chk-sess-1", "backup_session_id": "bak-sess-1", "state": "open"}, "checkpoint": cp})
            FakeDaemon.routes["GET /api/supervisor/state"] = (403, {"error": "forbidden", "reason": "role_required"})
            FakeDaemon.routes["GET /api/projects/p1/peers"] = (200, {"project_id": "p1", "peers": [{"id": "b-exec", "name": "exec", "kind": "codex", "run_state": "running", "native_session_id": "chk-sess-1"}]})
            FakeDaemon.routes["POST /api/bots/b-exec/restart"] = (200, {"run_id": "r2", "resumed": True, "session_id": "chk-sess-1", "resume_outcome": "verified"})
            FakeDaemon.routes["POST /api/bots/b-exec/prompt"] = (200, {"ok": True, "turn_id": "t1"})

            env = {
                "AM_BOT_ID": "bot-mgr", "AM_BOT_TOKEN": "bot-secret", "AM_PROJECT_ID": "p1",
                "AM_DAEMON_URL": f"http://127.0.0.1:{self.port}", "AGM_RUNTIME_DIR": "/nonexistent",
                "AGM_CODEX_BIN": str(fake_codex),
            }
            with patch.dict(os.environ, env):
                out = self.ok("lineage", "dispatch", "--paths", "web/App.tsx", "--prompt-file", str(prompt_file), "--bot", "b-exec", "--repo", str(root), "--lines-file", str(lines_file))
            self.assertEqual(out["mode"], "resume")
            self.assertEqual(out["work_session_id"], "chk-sess-1")
            self.assertEqual(out["worker"], {"kind": "bot", "bot_id": "b-exec"})
            paths = [r["path"] for r in FakeDaemon.seen]
            self.assertIn("/api/projects/p1/peers", paths)
            self.assertIn("/api/bots/b-exec/restart?resume=native&session=chk-sess-1", paths)

    def test_lineage_dispatch_fork_and_busy_fallback_expert_mode(self):
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            lines_file, chk_sha, prompt_file = self._setup_lineage_repo(root)
            fake_codex = self._write_fake_bin(
                root / "fake-codex",
                "#!/usr/bin/env python3\nimport json\nprint(json.dumps({'type': 'thread.started', 'thread_id': 'bak-unused'}))\n",
            )
            cp = {"line": "web", "session_id": "chk-sess-1", "state": "checkpoint", "head_sha": chk_sha}
            FakeDaemon.routes["GET /api/projects/p1/lineage"] = (200, {"project_id": "p1", "sessions": [cp]})
            FakeDaemon.routes["GET /api/supervisor/state"] = (200, {"projects": [{"id": "p1", "bots": [{"id": "b-exec", "name": "exec", "kind": "codex", "run": None}]}]})
            FakeDaemon.routes["POST /api/bots/b-exec/start"] = (200, {"run_id": "r-fork", "forked": True, "session_id": "fork-sess-1"})
            FakeDaemon.routes["POST /api/projects/p1/lineage"] = (200, {"session": {"line": "web", "session_id": "fork-sess-1", "state": "active"}})
            FakeDaemon.routes["PATCH /api/projects/p1/lineage/claim/clm-fork"] = (200, {"claim": {"id": "clm-fork", "work_session_id": "fork-sess-1"}})
            FakeDaemon.routes["POST /api/bots/b-exec/prompt"] = (200, {"ok": True})

            def claim_side_effect(_path):
                body = FakeDaemon.seen[-1]["body"]
                if body.get("mode") == "resume":
                    return (409, {"error": "conflict", "reason": "lineage_line_busy"})
                return (200, {"claim": {"id": "clm-fork", "line": "web", "mode": "fork", "base_session_id": "chk-sess-1", "state": "open"}, "checkpoint": cp})

            FakeDaemon.routes["POST /api/projects/p1/lineage/claim"] = claim_side_effect

            env = {
                "AM_BOT_ID": "bot-mgr", "AM_BOT_TOKEN": "bot-secret", "AM_PROJECT_ID": "p1",
                "AM_DAEMON_URL": f"http://127.0.0.1:{self.port}", "AGM_RUNTIME_DIR": "/nonexistent",
                "AGM_CODEX_BIN": str(fake_codex),
            }
            with patch.dict(os.environ, env):
                out = self.ok("lineage", "dispatch", "--paths", "web/App.tsx", "--prompt-file", str(prompt_file), "--bot", "b-exec", "--repo", str(root), "--lines-file", str(lines_file))
                self.assertEqual(out["mode"], "fork")
                self.assertIsNone(out["backup_session_id"])
                self.assertEqual(out["work_session_id"], "fork-sess-1")
                FakeDaemon.seen.clear()
                out2 = self.ok("lineage", "dispatch", "--line", "web", "--fork", "--prompt-file", str(prompt_file), "--bot", "b-exec", "--repo", str(root), "--lines-file", str(lines_file))
                self.assertEqual(out2["mode"], "fork")
                self.assertEqual(out2["work_session_id"], "fork-sess-1")
                self.assertTrue(any(r["method"] == "PATCH" and r["path"] == "/api/projects/p1/lineage/claim/clm-fork" for r in FakeDaemon.seen))

    def test_lineage_dispatch_parent_child_mode(self):
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            lines_file, chk_sha, prompt_file = self._setup_lineage_repo(root)
            herdr_log = root / "herdr.log"
            fake_herdr = self._write_fake_bin(
                root / "fake-herdr",
                f"""#!/usr/bin/env python3
import json, sys
args = sys.argv[1:]
open({str(herdr_log)!r}, 'a').write(json.dumps(args) + '\\n')
if args[:2] == ['pane', 'split']:
    print(json.dumps({{'pane_id': 'pane-child-1'}}))
elif args[:2] == ['agent', 'get']:
    print(json.dumps({{'agent': 'codex', 'agent_session': {{'kind': 'id', 'value': 'child-fork-sess'}}}}))
else:
    print(json.dumps({{'ok': True}}))
""",
            )
            cp = {"line": "web", "session_id": "chk-sess-1", "state": "checkpoint", "head_sha": chk_sha}
            FakeDaemon.routes["GET /api/projects/p1/lineage"] = (200, {"project_id": "p1", "sessions": [cp]})
            FakeDaemon.routes["POST /api/projects/p1/lineage/claim"] = (200, {"claim": {"id": "clm-pc", "line": "web", "mode": "fork", "base_session_id": "chk-sess-1", "state": "open"}, "checkpoint": cp})
            FakeDaemon.routes["POST /api/projects/p1/lineage"] = (200, {"session": {"line": "web", "session_id": "child-fork-sess", "state": "active"}})
            FakeDaemon.routes["PATCH /api/projects/p1/lineage/claim/clm-pc"] = (200, {"claim": {"id": "clm-pc", "work_session_id": "child-fork-sess"}})

            env = {
                "AM_BOT_ID": "bot-parent", "AM_BOT_TOKEN": "bot-secret", "AM_PROJECT_ID": "p1",
                "AM_DAEMON_URL": f"http://127.0.0.1:{self.port}", "AGM_RUNTIME_DIR": "/nonexistent",
                "AGM_HERDR_BIN": str(fake_herdr), "HERDR_PANE_ID": "pane-parent",
            }
            with patch.dict(os.environ, env):
                out = self.ok("lineage", "dispatch", "--line", "web", "--fork", "--prompt-file", str(prompt_file), "--child", "p-kid", "--repo", str(root), "--lines-file", str(lines_file))
            self.assertEqual(out["worker"], {"kind": "child", "child": "p-kid", "pane_id": "pane-child-1"})
            self.assertEqual(out["work_session_id"], "child-fork-sess")
            calls = [json.loads(ln) for ln in herdr_log.read_text(encoding="utf-8").splitlines()]
            self.assertEqual(calls[0], ["pane", "split", "--pane", "pane-parent"])
            self.assertEqual(calls[1], ["agent", "start", "p-kid", "--kind", "codex", "--pane", "pane-child-1", "--", "fork", "chk-sess-1"])
            self.assertEqual(calls[2], ["agent", "get", "p-kid"])
            self.assertEqual(calls[3][:3], ["agent", "prompt", "p-kid"])

    def test_lineage_dispatch_rollback_on_failure(self):
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            lines_file, chk_sha, prompt_file = self._setup_lineage_repo(root)
            fake_codex = self._write_fake_bin(
                root / "fake-codex",
                "#!/usr/bin/env python3\nimport json\nprint(json.dumps({'type': 'thread.started', 'thread_id': 'bak-sess-1'}))\n",
            )
            cp = {"line": "web", "session_id": "chk-sess-1", "state": "checkpoint", "head_sha": chk_sha}
            FakeDaemon.routes["GET /api/projects/p1/lineage"] = (200, {"project_id": "p1", "sessions": [cp]})
            FakeDaemon.routes["POST /api/projects/p1/lineage/claim"] = (200, {"claim": {"id": "clm-rb", "line": "web", "mode": "resume", "base_session_id": "chk-sess-1", "state": "open"}, "checkpoint": cp})
            FakeDaemon.routes["GET /api/supervisor/state"] = (200, {"projects": [{"id": "p1", "bots": [{"id": "b-exec", "name": "exec", "kind": "codex", "run": {"id": "r1"}}]}]})
            FakeDaemon.routes["POST /api/bots/b-exec/restart"] = (409, {"error": "conflict", "resumed": False})
            FakeDaemon.routes["POST /api/projects/p1/lineage/claim/clm-rb/abandon"] = (200, {"claim": {"id": "clm-rb", "state": "abandoned"}, "backup_session_id": "bak-sess-1"})

            env = {
                "AM_BOT_ID": "bot-mgr", "AM_BOT_TOKEN": "bot-secret", "AM_PROJECT_ID": "p1",
                "AM_DAEMON_URL": f"http://127.0.0.1:{self.port}", "AGM_RUNTIME_DIR": "/nonexistent",
                "AGM_CODEX_BIN": str(fake_codex),
            }
            with patch.dict(os.environ, env):
                err = self.bad("lineage", "dispatch", "--paths", "web/App.tsx", "--prompt-file", str(prompt_file), "--bot", "b-exec", "--repo", str(root), "--lines-file", str(lines_file))
            self.assertEqual(err["error"], "http_error")
            self.assertTrue(any(r["path"] == "/api/projects/p1/lineage/claim/clm-rb/abandon" for r in FakeDaemon.seen), "失敗時必須自動 abandon 回滾 claim")

    def test_lineage_dispatch_cross_line_requires_line_or_forces_fork(self):
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            lines_file, chk_sha, prompt_file = self._setup_lineage_repo(root)
            (root / "scripts").mkdir(exist_ok=True)
            (root / "scripts" / "a.sh").write_text("#!/bin/sh\n", encoding="utf-8")
            cp = {"line": "web", "session_id": "chk-sess-1", "state": "checkpoint", "head_sha": chk_sha}
            FakeDaemon.routes["GET /api/projects/p1/lineage"] = (200, {"project_id": "p1", "sessions": [cp]})
            FakeDaemon.routes["POST /api/projects/p1/lineage/claim"] = (200, {"claim": {"id": "clm-x", "line": "web", "mode": "fork", "base_session_id": "chk-sess-1", "state": "open"}, "checkpoint": cp})
            FakeDaemon.routes["GET /api/supervisor/state"] = (200, {"projects": [{"id": "p1", "bots": [{"id": "b-exec", "name": "exec", "kind": "codex", "run": None}]}]})
            FakeDaemon.routes["POST /api/bots/b-exec/start"] = (200, {"run_id": "r-x", "forked": True, "session_id": "fork-x"})
            FakeDaemon.routes["POST /api/projects/p1/lineage"] = (200, {"session": {"line": "web", "session_id": "fork-x", "state": "active"}})
            FakeDaemon.routes["PATCH /api/projects/p1/lineage/claim/clm-x"] = (200, {"claim": {"id": "clm-x", "work_session_id": "fork-x"}})
            FakeDaemon.routes["POST /api/bots/b-exec/prompt"] = (200, {"ok": True})

            env = {
                "AM_BOT_ID": "bot-mgr", "AM_BOT_TOKEN": "bot-secret", "AM_PROJECT_ID": "p1",
                "AM_DAEMON_URL": f"http://127.0.0.1:{self.port}", "AGM_RUNTIME_DIR": "/nonexistent",
            }
            with patch.dict(os.environ, env):
                err = self.bad("lineage", "dispatch", "--paths", "web/App.tsx", "scripts/a.sh", "--prompt-file", str(prompt_file), "--bot", "b-exec", "--repo", str(root), "--lines-file", str(lines_file))
                self.assertEqual(err["error"], "no_single_line")
                out = self.ok("lineage", "dispatch", "--paths", "web/App.tsx", "scripts/a.sh", "--line", "web", "--prompt-file", str(prompt_file), "--bot", "b-exec", "--repo", str(root), "--lines-file", str(lines_file))
                self.assertEqual(out["mode"], "fork")

    def test_lineage_finish_merged_abandon_and_409_passthrough(self):
        FakeDaemon.routes["POST /api/projects/p1/lineage/advance"] = (200, {"session": {"line": "web", "session_id": "w1", "state": "checkpoint"}, "claim": {"id": "clm-1", "state": "advanced"}})
        FakeDaemon.routes["POST /api/projects/p1/lineage/claim/clm-1/abandon"] = (200, {"claim": {"id": "clm-1", "state": "abandoned"}, "backup_session_id": "bak-1"})
        env = {"AM_BOT_ID": "bot-mgr", "AM_BOT_TOKEN": "bot-secret", "AM_PROJECT_ID": "p1", "AM_DAEMON_URL": f"http://127.0.0.1:{self.port}", "AGM_RUNTIME_DIR": "/nonexistent"}
        with patch.dict(os.environ, env):
            merged = self.ok("lineage", "finish", "clm-1", "--merged", "--head", "abcdef1", "--summary", "done")
            self.assertEqual(merged["claim"]["state"], "advanced")
            adv_req = FakeDaemon.seen[-1]["body"]
            self.assertEqual(adv_req, {"claim_id": "clm-1", "head_sha": "abcdef1", "summary": "done"})

            ab = self.ok("lineage", "finish", "clm-1", "--abandon")
            self.assertEqual(ab["backup_session_id"], "bak-1")

            for reason in ("lineage_checkpoint_moved", "lineage_claim_closed"):
                FakeDaemon.seen.clear()
                FakeDaemon.routes["POST /api/projects/p1/lineage/advance"] = (409, {"error": "conflict", "reason": reason})
                err = self.bad("lineage", "finish", "clm-1", "--merged")
                self.assertEqual(err["status"], 409)
                self.assertEqual(err["detail"]["reason"], reason)
                self.assertEqual(len(FakeDaemon.seen), 1, "409 不重試、不改用無 claim 的 advance")

    def test_bot_resume_fork_requires_session(self):
        FakeDaemon.routes["POST /api/bots/b1/start"] = (200, {"run_id": "r1", "forked": True, "session_id": "sess-2"})
        out = self.ok("bot", "start", "b1", "--resume", "fork", "--session", "sess-1")
        self.assertTrue(out["forked"])
        self.assertEqual(FakeDaemon.seen[-1]["path"], "/api/bots/b1/start?resume=fork&session=sess-1")
        self.assertNotEqual(self.run_cli("bot", "restart", "b1", "--resume", "fork")[0], 0)

    def test_consult_ephemeral_fork_and_model_resolution(self):
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            lines_file, chk_sha, _ = self._setup_lineage_repo(root)
            lines_file.write_text("[lines.lead]\nrole = \"thinker\"\npaths = []\n\n[lines.web]\npaths = [\"web/**\"]\n", encoding="utf-8")
            argv_log = root / "codex_argv.json"
            stdin_log = root / "codex_stdin.txt"
            fake_codex = self._write_fake_bin(
                root / "fake-codex",
                f"""#!/usr/bin/env python3
import json, sys
open({str(argv_log)!r}, 'w').write(json.dumps(sys.argv[1:]))
open({str(stdin_log)!r}, 'w').write(sys.stdin.read())
print(json.dumps({{'type': 'thread.started', 'thread_id': 'eph-1'}}))
print(json.dumps({{'type': 'item.completed', 'item': {{'id': 'i1', 'type': 'agent_message', 'text': '請拆成小步重構，先驗單元測試。'}}}}))
print(json.dumps({{'type': 'turn.completed', 'usage': {{'input_tokens': 145000, 'cached_input_tokens': 144000, 'output_tokens': 320}}}}))
""",
            )
            cp = {"line": "lead", "session_id": "lead-chk-1", "role": "thinker", "state": "checkpoint", "head_sha": chk_sha}
            FakeDaemon.routes["GET /api/projects/p1/lineage"] = (200, {"project_id": "p1", "sessions": [cp]})
            FakeDaemon.routes["GET /api/models"] = (200, {
                "kind": "codex",
                "host": "local",
                "models": [
                    {"id": "gpt-6.1-sol"},
                    {"id": "gpt-6.2-sol"},
                    {"id": "gpt-6.3-terra"},
                ],
            })

            env = {
                "AM_BOT_ID": "bot-mgr", "AM_BOT_TOKEN": "bot-secret", "AM_PROJECT_ID": "p1",
                "AM_DAEMON_URL": f"http://127.0.0.1:{self.port}", "AGM_RUNTIME_DIR": "/nonexistent",
                "AGM_CODEX_BIN": str(fake_codex),
                "CODEX_HOME": str(root / "codex-home"),
            }
            day = root / "codex-home" / "sessions" / "2026" / "11" / "21"
            day.mkdir(parents=True)
            (day / "rollout-2026-11-21T00-00-00-lead-chk-1.jsonl").write_text(
                json.dumps({"payload": {"type": "token_count", "info": {"total_token_usage": {"input_tokens": 100000, "cached_input_tokens": 90000, "output_tokens": 50}}}}) + "\n",
                encoding="utf-8",
            )
            with patch.dict(os.environ, env):
                out = self.ok("consult", "這張票怎麼拆？", "--repo", str(root), "--lines-file", str(lines_file))
                self.assertEqual(out["line"], "lead")
                self.assertEqual(out["checkpoint_session"], "lead-chk-1")
                self.assertEqual(out["model"], "gpt-6.2-sol")
                self.assertEqual(out["effort"], "xhigh")
                self.assertEqual(out["answer"], "請拆成小步重構，先驗單元測試。")
                self.assertEqual(out["usage"], {"input": 45000, "cached": 54000, "output": 270})
                self.assertEqual(out["usage_scope"], "this_call")
                argv = json.loads(argv_log.read_text(encoding="utf-8"))
                self.assertEqual(argv, ["exec", "-s", "read-only", "-m", "gpt-6.2-sol", "-c", "model_reasoning_effort=xhigh", "--json", "--ephemeral", "fork", "lead-chk-1", "-"])
                prompt_text = stdin_log.read_text(encoding="utf-8")
                self.assertIn("唯讀諮詢：禁止修改任何檔案", prompt_text)
                self.assertIn(f"上次之後這條線動過的檔案（{chk_sha}..HEAD）：", prompt_text)
                self.assertIn("這張票怎麼拆？", prompt_text)
                self.assertFalse(any(r["method"] == "POST" for r in FakeDaemon.seen))

                qfile = root / "q.txt"
                qfile.write_text("幫我看這個 diff", encoding="utf-8")
                out2 = self.ok("consult", "--prompt-file", str(qfile), "--model", "custom-sol", "--effort", "high", "--repo", str(root), "--lines-file", str(lines_file))
                self.assertEqual(out2["model"], "custom-sol")
                self.assertEqual(out2["effort"], "high")

    def test_consult_error_cases_no_checkpoint_timeout_and_no_sol(self):
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            lines_file, chk_sha, _ = self._setup_lineage_repo(root)
            lines_file.write_text("[lines.lead]\nrole = \"thinker\"\npaths = []\n", encoding="utf-8")
            slow_codex = self._write_fake_bin(
                root / "slow-codex",
                "#!/usr/bin/env python3\nimport time\ntime.sleep(3)\n",
            )
            env = {
                "AM_BOT_ID": "bot-mgr", "AM_BOT_TOKEN": "bot-secret", "AM_PROJECT_ID": "p1",
                "AM_DAEMON_URL": f"http://127.0.0.1:{self.port}", "AGM_RUNTIME_DIR": "/nonexistent",
                "AGM_CODEX_BIN": str(slow_codex),
            }
            with patch.dict(os.environ, env):
                FakeDaemon.routes["GET /api/projects/p1/lineage"] = (200, {"project_id": "p1", "sessions": []})
                err = self.bad("consult", "hello", "--repo", str(root), "--lines-file", str(lines_file))
                self.assertEqual(err["error"], "no_thinker_checkpoint")
                self.assertIn("agm lineage advance lead", err["message"])
                self.assertIn("--role thinker", err["message"])

                cp = {"line": "lead", "session_id": "lead-chk-1", "role": "thinker", "state": "checkpoint", "head_sha": chk_sha}
                FakeDaemon.routes["GET /api/projects/p1/lineage"] = (200, {"project_id": "p1", "sessions": [cp]})
                FakeDaemon.routes["GET /api/models"] = (200, {"kind": "codex", "host": "local", "models": [{"id": "gpt-6.3-terra"}]})
                err2 = self.bad("consult", "hello", "--repo", str(root), "--lines-file", str(lines_file))
                self.assertEqual(err2["error"], "no_sol_model")

                FakeDaemon.routes["GET /api/models"] = (200, {"kind": "codex", "host": "local", "models": [{"id": "gpt-6.2-sol"}]})
                err3 = self.bad("consult", "hello", "--exec-timeout", "0.2", "--repo", str(root), "--lines-file", str(lines_file))
                self.assertEqual(err3["error"], "consult_timeout")

    def test_meeting_stdin_and_bot_proof(self):
        route = "/api/bots/bot-a/meeting"
        answer = {"join": ["m"], "next_seconds": 20}
        FakeDaemon.routes["PUT " + route + "/upcoming"] = (200, answer)
        marker = os.urandom(8).hex()
        data = json.dumps({"upcoming_id": "m", "link": marker, "password": marker})
        with patch.dict(os.environ, {"AM_BOT_ID": "bot-a", "AM_BOT_TOKEN": "bot-secret", "AM_DAEMON_URL": f"http://127.0.0.1:{self.port}", "AGM_RUNTIME_DIR": "/nonexistent"}):
            code, out, err = self.run_cli("meeting", "upcoming", stdin="[]")
            self.assertEqual((code, json.loads(out), err), (0, answer, ""))
            for status, expected in [(202, 0), (403, 4)]:
                FakeDaemon.routes["POST " + route] = (status, {"error": "meeting_not_due", "message": marker})
                code, out, err = self.run_cli("meeting", "join", stdin=data)
                self.assertEqual(code, expected)
                self.assertNotIn(marker, out + err)
                if code:
                    self.assertIn("meeting_not_due", err)
            self.assertNotIn(marker, str(self.bad("meeting", "join", marker)))
        self.assertEqual(len(FakeDaemon.seen), 3)
        for req in FakeDaemon.seen:
            self.assertEqual((req["bot_id"], req["bot_token"], req["token"]), ("bot-a", "bot-secret", None))

    def test_meeting_slides_uploads_the_bytes_with_bot_proof(self):
        route = "PUT /api/bots/bot-a/meeting/slides"
        FakeDaemon.routes[route] = (200, {"staged": {"pages": 1}})
        env = {"AM_BOT_ID": "bot-a", "AM_BOT_TOKEN": "bot-secret", "AM_DAEMON_URL": f"http://127.0.0.1:{self.port}", "AGM_RUNTIME_DIR": "/nonexistent"}
        with tempfile.TemporaryDirectory() as d, patch.dict(os.environ, env):
            deck = Path(d) / "季 報.png"
            deck.write_bytes(b"\x89PNG\r\n\x1a\nrest")
            code, out, err = self.run_cli("meeting", "slides", str(deck))
            self.assertEqual((code, json.loads(out), err), (0, {"staged": {"pages": 1}}, ""))
            wrong = Path(d) / "deck.pdf"
            wrong.write_bytes(b"not a pdf")
            self.assertEqual(self.bad("meeting", "slides", str(wrong))["error"], "unsupported_type")
            self.assertEqual(self.bad("meeting", "slides", str(Path(d) / "none.pdf"))["error"], "bad_file")
            self.assertEqual(self.bad("meeting", "slides")["error"], "bad_args")
        self.assertEqual(len(FakeDaemon.seen), 1)
        sent = FakeDaemon.seen[0]
        self.assertEqual((sent["content_type"], sent["slide_name"], sent["body"]), ("image/png", urllib.parse.quote("季 報.png", safe=""), b"\x89PNG\r\n\x1a\nrest"))
        self.assertEqual((FakeDaemon.seen[0]["bot_id"], FakeDaemon.seen[0]["bot_token"], FakeDaemon.seen[0]["token"]), ("bot-a", "bot-secret", None))

    def test_peers_and_requests_use_only_bot_proof_without_runtime(self):
        FakeDaemon.routes["GET /api/projects/p1/peers"] = (200, {"peers": []})
        FakeDaemon.routes["GET /api/projects/p1/peers?for=ticket-1"] = (200, {"candidates": []})
        FakeDaemon.routes["GET /api/relay-requests"] = (200, {"requests": []})
        with patch.dict(os.environ, {"AM_BOT_ID": "bot-a", "AM_BOT_TOKEN": "bot-secret", "AM_PROJECT_ID": "p1", "AM_DAEMON_URL": f"http://127.0.0.1:{self.port}", "AGM_RUNTIME_DIR": "/nonexistent"}):
            self.ok("peers")
            self.ok("peers", "--for", "ticket-1")
            self.ok("requests", "--open", "--to", "bot-b")
        self.assertEqual(len(FakeDaemon.seen), 3)
        for request in FakeDaemon.seen:
            self.assertEqual(request["bot_id"], "bot-a")
            self.assertEqual(request["bot_token"], "bot-secret")
            self.assertIsNone(request["token"])
        self.assertIn("for=ticket-1", FakeDaemon.seen[1]["path"])
        self.assertIn("open=1", FakeDaemon.seen[-1]["path"])

    def test_schedules_list_show_history_use_bot_proof(self):
        sched = {"id": "sch1", "code": "S1", "name": "nightly", "bot_id": "b1", "mode": "daily", "next_due": "2026-12-01T00:00:00Z",
                 "enabled": True, "from_base": False, "prompt": "p", "open": None,
                 "last": {"status": "failed", "outcome": "error", "error": "bot offline", "finished_at": "2026-11-30T00:00:00Z"}}
        FakeDaemon.routes["GET /api/projects/p1/schedules"] = (200, {"schedules": [sched]})
        FakeDaemon.routes["GET /api/schedules/S1"] = (200, {**sched, "recent": []})
        FakeDaemon.routes["GET /api/schedules/S1/history"] = (200, {"occurrences": [], "limit": 5, "offset": 0})
        with patch.dict(os.environ, {"AM_BOT_ID": "bot-a", "AM_BOT_TOKEN": "bot-secret", "AM_PROJECT_ID": "p1", "AM_DAEMON_URL": f"http://127.0.0.1:{self.port}", "AGM_RUNTIME_DIR": "/nonexistent"}):
            listed = self.ok("schedules")
            self.assertEqual(self.ok("schedules", "list"), listed)
            shown = self.ok("schedules", "show", "S1")
            history = self.ok("schedules", "history", "S1", "--limit", "5")
        self.assertEqual(listed["schedules"][0]["code"], "S1")
        self.assertEqual(listed["schedules"][0]["last_error"], "bot offline")
        self.assertEqual(listed["schedules"][0]["last_outcome"], "error")
        self.assertNotIn("prompt", listed["schedules"][0])
        self.assertEqual(shown["recent"], [])
        self.assertEqual(history["limit"], 5)
        self.assertIn("limit=5", FakeDaemon.seen[-1]["path"])
        self.assertEqual({r["bot_id"] for r in FakeDaemon.seen}, {"bot-a"})

    def _weekly_schedule(self, **spec_extra):
        spec = {"mode": "weekly", "time": "08:55", "weekdays": [0, 1, 2, 3, 4], "slots": [{"time": "08:55", "label": "早", "until": "09:00"}, {"time": "09:00", "label": "晚", "until": "09:05"}]}
        spec.update(spec_extra)
        return {"id": "s1", "code": "S7", "project_id": "p1", "bot_id": "b2", "name": "打卡", "prompt": "p", "tz": "Asia/Taipei", "enabled": True, "spec": spec, "next_due": "2026-12-28T00:55:00.000Z"}

    def test_schedules_set_holidays_roundtrip(self):
        before = self._weekly_schedule()
        state = {"row": copy.deepcopy(before)}

        def get(_path):
            return (200, copy.deepcopy(state["row"]))

        def patch(_path):
            state["row"] = copy.deepcopy(before)
            state["row"]["spec"]["holidays"] = "skip"
            state["row"]["next_due"] = "2026-12-29T00:55:00.000Z"
            return (200, {})

        FakeDaemon.routes["GET /api/schedules/S7"] = get
        FakeDaemon.routes["PATCH /api/schedules/S7"] = patch
        out = self.ok("schedules", "set", "S7", "--holidays", "skip")
        self.assertEqual(out["old_spec"], before["spec"])
        self.assertEqual(out["new_spec"]["holidays"], "skip")
        self.assertEqual(out["next_due"], "2026-12-29T00:55:00.000Z")
        patches = [r for r in FakeDaemon.seen if r["method"] == "PATCH"]
        self.assertEqual(len(patches), 1)
        self.assertEqual(list(patches[0]["body"]), ["spec"])
        sent = patches[0]["body"]["spec"]
        self.assertEqual(sent["slots"], before["spec"]["slots"])
        self.assertEqual(sent["weekdays"], before["spec"]["weekdays"])
        self.assertEqual(sent["time"], before["spec"]["time"])
        self.assertEqual(sent["slots"][0]["until"], "09:00")

    def test_schedules_set_none_dry_run_skips_patch(self):
        before = self._weekly_schedule(holidays="skip")
        FakeDaemon.routes["GET /api/schedules/s1"] = (200, before)
        out = self.ok("schedules", "set", "s1", "--holidays", "none", "--dry-run")
        self.assertTrue(out["dry_run"])
        self.assertNotIn("holidays", out["new_spec"])
        self.assertEqual(out["next_due"], before["next_due"])
        self.assertEqual([r for r in FakeDaemon.seen if r["method"] == "PATCH"], [])

    def test_schedules_set_mismatching_readback_fails(self):
        before = self._weekly_schedule()
        state = {"row": copy.deepcopy(before)}

        def get(_path):
            return (200, copy.deepcopy(state["row"]))

        def patch(_path):
            state["row"]["spec"] = dict(state["row"]["spec"], time="10:00", holidays="skip")
            return (200, {})

        FakeDaemon.routes["GET /api/schedules/S7"] = get
        FakeDaemon.routes["PATCH /api/schedules/S7"] = patch
        err = self.bad("schedules", "set", "S7", "--holidays", "skip")
        self.assertEqual(err["error"], "schedules_set_mismatch")

    def test_schedules_set_rejects_weekly_only_and_wrong_project(self):
        FakeDaemon.routes["GET /api/schedules/S7"] = (200, self._weekly_schedule())
        self.assertEqual(self.bad("schedules", "set", "S7", "--holidays", "only")["error"], "bad_args")
        self.assertEqual(self.bad("schedules", "set", "S7", "--project", "p9", "--holidays", "skip")["error"], "bad_args")
        self.assertEqual([r for r in FakeDaemon.seen if r["method"] == "PATCH"], [])

    def test_role_puts_with_bot_proof(self):
        FakeDaemon.routes["PUT /api/bots/bot-b/role"] = (200, {"needs_restart": True})
        with patch.dict(os.environ, {"AM_BOT_ID": "bot-a", "AM_BOT_TOKEN": "bot-secret", "AM_PROJECT_ID": "p1", "AM_DAEMON_URL": f"http://127.0.0.1:{self.port}", "AGM_RUNTIME_DIR": "/nonexistent"}):
            self.ok("role", "bot-b", "executor")
            self.ok("role", "bot-b", "none")
        self.assertEqual([r["bot_id"] for r in FakeDaemon.seen], ["bot-a", "bot-a"])
        self.assertEqual([r.get("body") for r in FakeDaemon.seen], [{"role": "executor"}, {"role": None}])

    def test_expert_manager_restart_uses_bot_proof_and_daemon_url(self):
        FakeDaemon.routes["POST /api/bots/bot-b/restart"] = (200, {"ok": True})
        with patch.dict(os.environ, {"AM_BOT_ID": "bot-a", "AM_BOT_TOKEN": "bot-secret", "AM_PROJECT_ID": "p1", "AM_PROJECT_MODE": "expert", "AM_DAEMON_URL": f"http://127.0.0.1:{self.port}", "AGM_RUNTIME_DIR": "/nonexistent"}):
            self.ok("bot", "restart", "bot-b")
        self.assertEqual(FakeDaemon.seen[-1]["bot_id"], "bot-a")
        self.assertEqual(FakeDaemon.seen[-1]["path"], "/api/bots/bot-b/restart")

    def test_hire_and_member_use_bot_proof(self):
        FakeDaemon.routes["POST /api/projects/p1/members"] = (200, {"bot_id": "b-w1", "name": "w1", "role": "executor"})
        FakeDaemon.routes["POST /api/bots/b1/member"] = (200, {"ok": True, "role": "advisor", "effort": "high", "native_session_id": "s1"})
        with patch.dict(os.environ, {"AM_BOT_ID": "bot-a", "AM_BOT_TOKEN": "bot-secret", "AM_PROJECT_ID": "p1", "AM_DAEMON_URL": f"http://127.0.0.1:{self.port}", "AGM_RUNTIME_DIR": "/nonexistent"}):
            self.ok("hire", "w1", "--kind", "codex")
            self.ok("member", "b1", "--role", "advisor", "--effort", "high", "--session-id", "s1")
        self.assertEqual([r["bot_id"] for r in FakeDaemon.seen], ["bot-a", "bot-a"])
        self.assertEqual(FakeDaemon.seen[0]["path"], "/api/projects/p1/members")
        self.assertEqual(FakeDaemon.seen[0]["body"], {"name": "w1", "kind": "codex"})
        self.assertEqual(FakeDaemon.seen[1]["path"], "/api/bots/b1/member")
        self.assertEqual(FakeDaemon.seen[1]["body"], {"role": "advisor", "effort": "high", "session_id": "s1"})

    def test_project_set_path_patches_the_project_path(self):
        FakeDaemon.routes["PATCH /api/projects/p9"] = (200, {"project_id": "p9", "path": "/Users/m4p/project/wt", "needs_restart": False})
        with patch.dict(os.environ, {"AM_BOT_ID": "bot-a", "AM_BOT_TOKEN": "bot-secret", "AM_DAEMON_URL": f"http://127.0.0.1:{self.port}", "AGM_RUNTIME_DIR": "/nonexistent"}):
            out = self.ok("project", "set-path", "p9", " /Users/m4p/project/wt ")
        self.assertEqual(out["path"], "/Users/m4p/project/wt")
        self.assertEqual(FakeDaemon.seen[-1]["bot_id"], "bot-a")
        self.assertEqual(FakeDaemon.seen[-1]["path"], "/api/projects/p9")
        self.assertEqual(FakeDaemon.seen[-1]["body"], {"path": "/Users/m4p/project/wt"})

    def test_bot_set_env_sends_an_env_merge(self):
        FakeDaemon.routes["PATCH /api/bots/b7"] = (200, {"ok": True})
        with patch.dict(os.environ, {"AM_BOT_ID": "bot-a", "AM_BOT_TOKEN": "bot-secret", "AM_DAEMON_URL": f"http://127.0.0.1:{self.port}", "AGM_RUNTIME_DIR": "/nonexistent"}):
            self.ok("bot", "set", "b7", "--env", "A=1", "--env", "B=x=y", "--env-unset", "C")
        self.assertEqual(FakeDaemon.seen[-1]["path"], "/api/bots/b7")
        self.assertEqual(FakeDaemon.seen[-1]["body"], {"env_merge": {"A": "1", "B": "x=y", "C": None}})
        bad = self.bad("bot", "set", "b7", "--env", "NOEQUALS")
        self.assertEqual(bad["error"], "bad_args")
        clash = self.bad("bot", "set", "b7", "--env", "A=1", "--env-unset", "A")
        self.assertEqual(clash["error"], "bad_args")

    def test_bot_set_context_tokens_keeps_other_overrides_and_default_drops_only_it(self):
        FakeDaemon.routes["GET /api/state"] = (200, {"projects": [{"id": "p1", "bots": [{"id": "b7", "runtime_override": {"context_tokens": 300000, "keep_warm": False}}]}], "bots": []})
        FakeDaemon.routes["PATCH /api/bots/b7"] = (200, {"ok": True})
        with patch.dict(os.environ, {"AM_BOT_ID": "bot-a", "AM_BOT_TOKEN": "bot-secret", "AM_DAEMON_URL": f"http://127.0.0.1:{self.port}", "AGM_RUNTIME_DIR": "/nonexistent"}):
            self.ok("bot", "set", "b7", "--context-tokens", "400000")
            self.assertEqual(FakeDaemon.seen[-1]["body"], {"runtime_override": {"context_tokens": 400000, "keep_warm": False}})
            self.ok("bot", "set", "b7", "--context-tokens", "default")
            self.assertEqual(FakeDaemon.seen[-1]["body"], {"runtime_override": {"keep_warm": False}})
        FakeDaemon.routes["GET /api/state"] = (200, {"projects": [{"id": "p1", "bots": [{"id": "b7", "runtime_override": {"context_tokens": 300000}}]}], "bots": []})
        with patch.dict(os.environ, {"AM_BOT_ID": "bot-a", "AM_BOT_TOKEN": "bot-secret", "AM_DAEMON_URL": f"http://127.0.0.1:{self.port}", "AGM_RUNTIME_DIR": "/nonexistent"}):
            self.ok("bot", "set", "b7", "--context-tokens", "default")
        self.assertEqual(FakeDaemon.seen[-1]["body"], {"runtime_override": None}, "全空就送 null")
        for bad_value in ("0", "x", "-5"):
            with self.subTest(value=bad_value):
                self.assertEqual(self.bad("bot", "set", "b7", "--context-tokens", bad_value)["error"], "bad_args")

    def test_bot_set_context_tokens_refuses_when_the_bot_is_not_visible(self):
        FakeDaemon.routes["GET /api/state"] = (200, {"projects": [{"id": "p1", "bots": []}], "bots": []})
        FakeDaemon.routes["PATCH /api/bots/b9"] = (200, {"ok": True})
        before = len(FakeDaemon.seen)
        with patch.dict(os.environ, {"AM_BOT_ID": "bot-a", "AM_BOT_TOKEN": "bot-secret", "AM_DAEMON_URL": f"http://127.0.0.1:{self.port}", "AGM_RUNTIME_DIR": "/nonexistent"}):
            err = self.bad("bot", "set", "b9", "--context-tokens", "300000")
        self.assertEqual(err["error"], "bot_not_visible")
        self.assertFalse(any(req["method"] == "PATCH" for req in FakeDaemon.seen[before:]), "未送出 PATCH")

    def test_identity_delete_uses_bot_proof_and_host(self):
        FakeDaemon.routes["DELETE /api/identities/cc3"] = (200, {})
        with patch.dict(os.environ, {"AM_BOT_ID": "bot-a", "AM_BOT_TOKEN": "bot-secret", "AM_DAEMON_URL": f"http://127.0.0.1:{self.port}", "AGM_RUNTIME_DIR": "/nonexistent"}):
            self.ok("identity", "delete", "cc3", "--host", "m4p")
        self.assertEqual(FakeDaemon.seen[-1]["bot_id"], "bot-a")
        self.assertTrue(FakeDaemon.seen[-1]["path"].startswith("/api/identities/cc3"), FakeDaemon.seen[-1])
        self.assertIn("host=m4p", FakeDaemon.seen[-1].get("query", "") + FakeDaemon.seen[-1]["path"])

    def test_hire_requires_kind_and_rejects_retired_pool_flag(self):
        missing_kind = self.bad("hire", "w2")
        self.assertEqual(missing_kind["error"], "bad_args")
        self.assertIn("--kind", json.dumps(missing_kind, ensure_ascii=False))

        retired_flag = self.bad("hire", "w2", "--kind", "codex", "--pool", "old-entry")
        self.assertEqual(retired_flag["error"], "bad_args")
        self.assertIn("--pool", json.dumps(retired_flag, ensure_ascii=False))
        self.assertEqual(FakeDaemon.seen, [])

    def test_hire_fork_from_sends_the_source(self):
        FakeDaemon.routes["POST /api/projects/p1/members"] = (200, {"bot_id": "b-f1", "name": "f1", "role": "executor"})
        with patch.dict(os.environ, {"AM_BOT_ID": "bot-a", "AM_BOT_TOKEN": "bot-secret", "AM_PROJECT_ID": "p1", "AM_DAEMON_URL": f"http://127.0.0.1:{self.port}", "AGM_RUNTIME_DIR": "/nonexistent"}):
            self.ok("hire", "f1", "--kind", "codex", "--fork-from", "b-src")
        self.assertEqual(FakeDaemon.seen[-1]["body"], {"name": "f1", "kind": "codex", "fork_from": "b-src"})

    def test_hire_specialist_sends_role_and_track(self):
        FakeDaemon.routes["POST /api/projects/p1/members"] = (200, {"bot_id": "b-s1", "name": "s1", "role": "specialist"})
        with patch.dict(os.environ, {"AM_BOT_ID": "bot-a", "AM_BOT_TOKEN": "bot-secret", "AM_PROJECT_ID": "p1", "AM_DAEMON_URL": f"http://127.0.0.1:{self.port}", "AGM_RUNTIME_DIR": "/nonexistent"}):
            self.ok("hire", "s1", "--kind", "claude", "--role", "specialist", "--track", "infra")
        self.assertEqual(FakeDaemon.seen[-1]["body"], {"name": "s1", "kind": "claude", "role": "specialist", "track": "infra"})

    def test_bot_remote_without_daemon_url_does_not_guess(self):
        with patch.dict(os.environ, {"AM_BOT_ID": "bot-a", "AM_BOT_TOKEN": "bot-secret", "AM_PROJECT_ID": "p1"}, clear=True):
            self.assertEqual(self.bad("peers")["error"], "no_daemon_url")

class ModelsCommandTest(CliCase):
    @patch.dict(os.environ, {"AM_BOT_ID": "bot-agm", "AM_BOT_TOKEN": "model-test-proof"})
    def test_remote_refresh_preserves_host_identity_and_bot_auth(self):
        FakeDaemon.routes["GET /api/models"] = (200, {"host": "mac_builder", "models": [{"id": "test-model"}]})
        out = self.ok("models", "--kind", "codex", "--host", "mac_builder", "--identity", "cc & 1", "--refresh")
        self.assertEqual(out["host"], "mac_builder")
        self.assertEqual(len(FakeDaemon.seen), 1, "Bot must not bootstrap a User credential")
        req = FakeDaemon.seen[0]
        self.assertEqual(urllib.parse.parse_qs(urllib.parse.urlsplit(req["path"]).query),
                         {"kind": ["codex"], "host": ["mac_builder"], "identity": ["cc & 1"], "refresh": ["1"]})
        self.assertEqual(req["bot_token"], "model-test-proof")

    def test_plain_read_does_not_request_refresh(self):
        FakeDaemon.routes["GET /api/models"] = (200, {"models": []})
        self.ok("models", "--kind", "claude")
        req = next(r for r in FakeDaemon.seen if r["path"].startswith("/api/models"))
        self.assertEqual(urllib.parse.parse_qs(urllib.parse.urlsplit(req["path"]).query),
                         {"kind": ["claude"], "host": ["local"]})

    @patch.dict(os.environ, {"AM_BOT_ID": "ordinary-bot", "AM_BOT_TOKEN": "model-test-proof"})
    def test_errors_keep_status_and_never_retry_with_another_credential(self):
        for status, error in [(403, "user_only"), (503, "model_cache_miss")]:
            with self.subTest(status=status):
                FakeDaemon.seen = []
                FakeDaemon.routes["GET /api/models"] = (status, {"error": error})
                err = self.bad("models", "--kind", "codex", "--host", "mac_builder", "--refresh")
                self.assertEqual(err["status"], status)
                self.assertEqual(err["detail"]["error"], error)
                self.assertEqual(len(FakeDaemon.seen), 1)

class MiscCommandTest(CliCase):
    def test_handoff_read_and_write(self):
        FakeDaemon.routes["GET /api/supervisor/handoff"] = (200, {"summary": "舊摘要"})
        FakeDaemon.routes["PUT /api/supervisor/handoff"] = (200, {"ok": True})
        self.assertEqual(self.ok("handoff")["summary"], "舊摘要")
        self.ok("handoff", "--summary", "新摘要")
        body = [r["body"] for r in FakeDaemon.seen if r["method"] == "PUT"][0]
        self.assertEqual(body, {"summary": "新摘要"})

    def test_handoff_from_a_file_and_a_non_utf8_one_is_a_bad_arg(self):
        """issue #516：`--summary-file` 也走同一個讀檔 helper。"""
        FakeDaemon.routes["PUT /api/supervisor/handoff"] = (200, {"summary_version": 9})
        good = Path(self.dir.name) / "handoff.md"
        good.write_text("交接摘要", encoding="utf-8")
        self.ok("handoff", "--summary-file", str(good))
        self.assertEqual([r for r in FakeDaemon.seen if r["method"] == "PUT"][-1]["body"]["summary"], "交接摘要")
        binary = Path(self.dir.name) / "handoff.bin"
        binary.write_bytes(b"\x80\x81")
        err = self.bad("handoff", "--summary-file", str(binary))
        self.assertEqual(err["error"], "bad_args")
        self.assertEqual(err["path"], str(binary))

    def test_an_empty_handoff_summary_is_refused_and_nothing_is_written(self):
        FakeDaemon.routes["PUT /api/supervisor/handoff"] = (200, {"summary_version": 9})
        empty = Path(self.dir.name) / "empty.md"
        empty.write_text("\n\n", encoding="utf-8")
        for argv in (("handoff", "--summary", ""), ("handoff", "--summary", "   \n"),
                     ("handoff", "--summary-file", str(empty)), ("handoff", "--summary-file", ""),
                     ("handoff", "--summary", "甲", "--summary-file", str(empty))):
            code, out, err = self.run_cli(*argv)
            self.assertEqual((code, out), (2, ""), argv)
            self.assertEqual(json.loads(err)["error"], "bad_args", argv)
        self.assertFalse([r for r in FakeDaemon.seen if r["method"] == "PUT"], "空的摘要不能送到 daemon")

    def test_ack_and_inbox(self):
        FakeDaemon.routes["GET /api/supervisor/inbox"] = (200, {"events": [{"id": "e1"}]})
        FakeDaemon.routes["POST /api/supervisor/inbox/e1/ack"] = (200, {"ok": True})
        self.assertEqual(self.ok("inbox")["events"][0]["id"], "e1")
        self.assertTrue(self.ok("ack", "e1")["ok"])

    def test_ack_without_a_role_identity_says_why(self):
        """issue #432：ack 只有 AGM 角色做得到。403 要講「去角色的 pane 裡跑」，不是丟一個 http_error。"""
        FakeDaemon.routes["POST /api/supervisor/inbox/e1/ack"] = (
            403,
            {"error": "forbidden", "reason": "role_required", "message": "這支只給 AGM 角色"},
        )
        err = self.bad("ack", "e1")
        self.assertEqual(err["error"], "role_required")
        self.assertIn("pane", err["message"])
        self.assertIn("AM_HOOK_TOKEN", err["message"])
        FakeDaemon.routes["POST /api/supervisor/inbox/e3/ack"] = (
            403,
            {"error": "forbidden", "reason": "bot_proof_mismatch", "message": "對不上"},
        )
        err = self.bad("ack", "e3")
        self.assertEqual(err["error"], "bot_proof_mismatch")
        self.assertIn("token", err["message"])
        self.assertNotIn("去角色", err["message"])
        self.assertNotIn("裡跑 bin/agm", err["message"])
        FakeDaemon.routes["POST /api/supervisor/inbox/e2/ack"] = (403, {"error": "forbidden", "reason": "something_else"})
        self.assertEqual(self.bad("ack", "e2")["error"], "http_error")

    def test_ops_alert_and_approval_lookup_by_id(self):
        """排程腳本卡住時喊得到人，而且查得到被清單擠掉的那筆核准（review 2026-09-16 c1 M1）。"""
        FakeDaemon.routes["POST /api/supervisor/ops-alerts"] = (200, {"queued": True, "inbox_event_id": "e9"})
        out = self.ok("ops-alert", "--source", "daemon-update-kick", "--reason", "stale_lock", "--detail", "鎖清不掉")
        self.assertEqual(out["inbox_event_id"], "e9")
        body = [r["body"] for r in FakeDaemon.seen if r["method"] == "POST"][-1]
        self.assertEqual((body["source"], body["reason"], body["detail"]), ("daemon-update-kick", "stale_lock", "鎖清不掉"))

        FakeDaemon.routes["GET /api/supervisor/approvals"] = (200, {"approvals": [{"id": "ap-1", "status": "approved"}]})
        self.assertEqual(self.ok("approval", "list", "--id", "ap-1")["approvals"][0]["status"], "approved")
        self.assertEqual([r["path"] for r in FakeDaemon.seen if r["method"] == "GET"][-1], "/api/supervisor/approvals?id=ap-1")

    def test_ops_alert_uses_am_daemon_url_for_remote_bot(self):
        FakeDaemon.routes["POST /api/supervisor/ops-alerts"] = (200, {"queued": True, "inbox_event_id": "e10"})
        env = {
            "AM_BOT_ID": "01MREMOTE",
            "AM_BOT_TOKEN": "tok-remote",
            "AM_DAEMON_URL": f"http://127.0.0.1:{self.port}",
            "AGM_RUNTIME_DIR": str(Path(self.dir.name) / "nonexistent-runtime"),
        }
        old = {k: os.environ.get(k) for k in env}
        os.environ.update(env)
        try:
            code, out, err = self.run_cli("ops-alert", "--source", "m4p-bot", "--reason", "grok_loop", "--detail", "chrome")
        finally:
            for k, v in old.items():
                if v is None:
                    os.environ.pop(k, None)
                else:
                    os.environ[k] = v
        self.assertEqual(code, 0, err)
        self.assertEqual(json.loads(out)["inbox_event_id"], "e10")
        req = [r for r in FakeDaemon.seen if r["path"] == "/api/supervisor/ops-alerts"][-1]
        self.assertEqual(req["bot_id"], "01MREMOTE")
        self.assertEqual(req["bot_token"], "tok-remote")

    def test_release_triage_submit_show_dispatched(self):
        FakeDaemon.routes["POST /api/release-triage/verdicts"] = (200, {"status": "judged"})
        FakeDaemon.routes["GET /api/release-triage"] = (200, {"rows": []})
        FakeDaemon.routes["POST /api/release-triage/dispatched"] = (200, {"dispatched": 2})
        f = Path(self.dir.name) / "verdicts.json"
        f.write_text(json.dumps({"kind": "claude", "version": "2.1.277", "verdicts": [], "issues": []}), encoding="utf-8")
        self.assertEqual(self.ok("release-triage", "submit", "--file", str(f))["status"], "judged")
        posted = [r["body"] for r in FakeDaemon.seen if r["path"] == "/api/release-triage/verdicts"][-1]
        self.assertEqual((posted["kind"], posted["version"]), ("claude", "2.1.277"))
        self.ok("release-triage", "show", "--kind", "claude", "--version", "2.1.277")
        self.assertEqual([r["path"] for r in FakeDaemon.seen if r["method"] == "GET"][-1], "/api/release-triage?kind=claude&version=2.1.277")
        out = self.ok("release-triage", "dispatched", "--kind", "claude", "--version", "2.1.277", "--version", "2.1.278", "--bot", "bot-release")
        self.assertEqual(out["dispatched"], 2)
        self.assertEqual([r["body"] for r in FakeDaemon.seen if r["path"] == "/api/release-triage/dispatched"][-1]["versions"], ["2.1.277", "2.1.278"])
        self.assertEqual([r["body"] for r in FakeDaemon.seen if r["path"] == "/api/release-triage/dispatched"][-1]["bot_id"], "bot-release")
        self.assertEqual(self.bad("release-triage", "submit")["error"], "bad_args")
        f.write_text("not json", encoding="utf-8")
        self.assertEqual(self.bad("release-triage", "submit", "--file", str(f))["error"], "bad_args")

    def test_supervisor_actions(self):
        for act in ("setup", "start", "stop", "fallback"):
            FakeDaemon.routes[f"POST /api/supervisor/{act}"] = (200, {"status": act})
            self.assertEqual(self.ok(f"supervisor-{act}")["status"], act)

    def test_bot_create_needs_project_and_name(self):
        self.assertEqual(self.bad("bot", "create")["error"], "bad_args")

    def test_bot_set_patches_only_supplied_fields_and_preserves_daemon_response(self):
        response = {"needs_restart": True, "live_apply": {"applied": False, "reason": "busy"}}
        FakeDaemon.routes["PATCH /api/bots/b1"] = (200, response)
        self.assertEqual(self.ok("bot", "set", "b1", "--model", "claude-opus-5-5", "--identity", "cc1"), response)
        self.assertEqual(FakeDaemon.seen[-1]["method"], "PATCH")
        self.assertEqual(FakeDaemon.seen[-1]["path"], "/api/bots/b1")
        self.assertEqual(FakeDaemon.seen[-1]["body"], {"model": "claude-opus-5-5", "identity": "cc1"})

    def test_bot_set_sends_only_effort_when_that_is_the_only_option(self):
        FakeDaemon.routes["PATCH /api/bots/b1"] = (200, {"needs_restart": False})
        self.ok("bot", "set", "b1", "--effort", "high")
        self.assertEqual(FakeDaemon.seen[-1]["body"], {"effort": "high"})

    def test_bot_set_http_errors_are_structured_for_client_and_server_errors(self):
        for status in (422, 503):
            with self.subTest(status=status):
                FakeDaemon.routes["PATCH /api/bots/b1"] = (status, {"error": "rejected", "reason": "invalid setting"})
                err = self.bad("bot", "set", "b1", "--model", "opus")
                self.assertEqual(err["error"], "http_error")
                self.assertEqual(err["status"], status)
                self.assertEqual(err["detail"]["reason"], "invalid setting")

    def test_bot_set_requires_at_least_one_field(self):
        self.assertEqual(self.bad("bot", "set", "b1")["error"], "bad_args")

    def test_bot_delete_uses_http_delete(self):
        FakeDaemon.routes["DELETE /api/bots/b9"] = (200, {"removed_children": []})
        self.assertEqual(self.ok("bot", "delete", "b9"), {"removed_children": []})
        self.assertEqual([r["method"] for r in FakeDaemon.seen if r["path"] == "/api/bots/b9"], ["DELETE"])
        self.assertEqual(self.bad("bot", "delete")["error"], "bad_args")

    def test_expert_manager_bot_delete_uses_bot_proof_and_daemon_url(self):
        FakeDaemon.routes["DELETE /api/bots/bot-b"] = (200, {"removed_children": []})
        with patch.dict(os.environ, {"AM_BOT_ID": "bot-a", "AM_BOT_TOKEN": "bot-secret", "AM_PROJECT_ID": "p1", "AM_PROJECT_MODE": "expert", "AM_DAEMON_URL": f"http://127.0.0.1:{self.port}", "AGM_RUNTIME_DIR": "/nonexistent"}):
            self.assertEqual(self.ok("bot", "delete", "bot-b"), {"removed_children": []})
        self.assertEqual(FakeDaemon.seen[-1]["bot_id"], "bot-a")
        self.assertEqual(FakeDaemon.seen[-1]["method"], "DELETE")
        self.assertEqual(FakeDaemon.seen[-1]["path"], "/api/bots/bot-b")

    def test_expert_manager_bot_interrupt_uses_bot_proof_and_daemon_url(self):
        FakeDaemon.routes["POST /api/bots/bot-b/interrupt"] = (200, {})
        with patch.dict(os.environ, {"AM_BOT_ID": "bot-a", "AM_BOT_TOKEN": "bot-secret", "AM_PROJECT_ID": "p1", "AM_PROJECT_MODE": "expert", "AM_DAEMON_URL": f"http://127.0.0.1:{self.port}", "AGM_RUNTIME_DIR": "/nonexistent"}):
            self.assertEqual(self.ok("bot", "interrupt", "bot-b"), {})
        seen = FakeDaemon.seen[-1]
        self.assertEqual((seen["bot_id"], seen["method"], seen["path"], seen["body"]), ("bot-a", "POST", "/api/bots/bot-b/interrupt", {}))

    def test_expert_manager_bot_set_uses_bot_proof_and_sends_model_effort_and_name(self):
        FakeDaemon.routes["PATCH /api/bots/bot-b"] = (200, {"ok": True})
        with patch.dict(os.environ, {"AM_BOT_ID": "bot-a", "AM_BOT_TOKEN": "bot-secret", "AM_PROJECT_ID": "p1", "AM_PROJECT_MODE": "expert", "AM_DAEMON_URL": f"http://127.0.0.1:{self.port}", "AGM_RUNTIME_DIR": "/nonexistent"}):
            self.ok("bot", "set", "bot-b", "--effort", "medium", "--model", "claude-haiku-5-5", "--name", "w2")
        self.assertEqual(FakeDaemon.seen[-1]["bot_id"], "bot-a")
        self.assertEqual(FakeDaemon.seen[-1]["path"], "/api/bots/bot-b")
        self.assertEqual(FakeDaemon.seen[-1]["method"], "PATCH")
        self.assertEqual(FakeDaemon.seen[-1]["body"], {"effort": "medium", "model": "claude-haiku-5-5", "name": "w2"})

    def test_bot_set_without_fields_is_bad_args_and_name_alone_is_enough(self):
        FakeDaemon.routes["PATCH /api/bots/b9"] = (200, {"ok": True})
        self.assertEqual(self.bad("bot", "set", "b9")["error"], "bad_args")
        self.assertEqual(self.ok("bot", "set", "b9", "--name", "w9"), {"ok": True})

    def test_bot_delete_confirm_supervisor_goes_in_the_query_and_every_call_names_agm(self):
        FakeDaemon.routes["DELETE /api/bots/build"] = (200, {"removed_children": []})
        self.ok("bot", "delete", "build", "--confirm-supervisor")
        self.assertEqual(FakeDaemon.seen[-1]["path"], "/api/bots/build?confirm=supervisor")
        self.assertEqual(FakeDaemon.seen[-1]["caller"], "agm")
        self.ok("bot", "delete", "build")
        self.assertEqual(FakeDaemon.seen[-1]["path"], "/api/bots/build", "沒帶旗標就不帶 confirm")

    def test_bot_delete_conflict_is_a_structured_error(self):
        FakeDaemon.routes["DELETE /api/bots/tm"] = (409, {"error": "conflict", "reason": "all bots must be stopped first"})
        err = self.bad("bot", "delete", "tm")
        self.assertEqual(err["status"], 409)
        self.assertEqual(err["detail"]["reason"], "all bots must be stopped first")

    def test_bot_restart(self):
        FakeDaemon.routes["POST /api/bots/b1/restart"] = (200, {"run_id": "r1"})
        self.assertEqual(self.ok("bot", "restart", "b1")["run_id"], "r1")
        self.assertEqual(FakeDaemon.seen[-1]["path"], "/api/bots/b1/restart", "沒帶 --resume 就沒有 query")

    def test_bot_restart_resume_native_goes_in_the_query_and_the_answer_is_passed_through(self):
        FakeDaemon.routes["POST /api/bots/b1/restart"] = (200, {"run_id": "r1", "resumed": True, "session_id": "s-9", "resume_outcome": "native"})
        out = self.ok("bot", "restart", "b1", "--resume", "native")
        self.assertEqual(FakeDaemon.seen[-1]["path"], "/api/bots/b1/restart?resume=native")
        self.assertEqual(FakeDaemon.seen[-1]["body"], {})
        self.assertEqual((out["resumed"], out["session_id"]), (True, "s-9"))
        FakeDaemon.routes["POST /api/bots/b1/start"] = (200, {"resumed": True})
        self.ok("bot", "start", "b1", "--resume", "native")
        self.assertEqual(FakeDaemon.seen[-1]["path"], "/api/bots/b1/start?resume=native")

    def test_bot_resume_native_conflict_is_a_structured_error(self):
        FakeDaemon.routes["POST /api/bots/b1/restart"] = (409, {"error": "resume_failed", "resumed": False, "session_id": "s-9"})
        err = self.bad("bot", "restart", "b1", "--resume", "native")
        self.assertEqual(err["status"], 409)
        self.assertEqual((err["detail"]["resumed"], err["detail"]["session_id"]), (False, "s-9"))

    def test_bot_resume_with_an_explicit_session_goes_in_the_query(self):
        FakeDaemon.routes["POST /api/bots/b1/start"] = (200, {"resumed": True, "session_id": "246fcf93-af39"})
        out = self.ok("bot", "start", "b1", "--resume", "native", "--session", "246fcf93-af39")
        self.assertEqual(FakeDaemon.seen[-1]["path"], "/api/bots/b1/start?resume=native&session=246fcf93-af39")
        self.assertEqual(out["session_id"], "246fcf93-af39")
        self.assertNotEqual(self.run_cli("bot", "start", "b1", "--session", "246fcf93-af39")[0], 0, "沒有 --resume 不收 --session")

    def test_bot_question_prints_descriptor_without_posting(self):
        FakeDaemon.routes["GET /api/bots/b1/answer-prompt"] = (200, {"supported": True, "fingerprint": "fp-1", "question": "Which color?", "options": [{"index": 1, "label": "Red"}, {"index": 2, "label": "Green"}]})
        FakeDaemon.routes["POST /api/bots/b1/answer-prompt"] = (200, {"answered": True})
        out = self.ok("bot", "question", "b1")
        self.assertEqual(out["fingerprint"], "fp-1")
        self.assertEqual(out["question"], "Which color?")
        posts = [s for s in FakeDaemon.seen if s["method"] == "POST" and s["path"] == "/api/bots/b1/answer-prompt"]
        self.assertEqual(posts, [])

    def test_bot_answer_posts_given_fingerprint_without_reading(self):
        FakeDaemon.routes["GET /api/bots/b1/answer-prompt"] = (200, {"supported": True, "fingerprint": "fp-other"})
        FakeDaemon.routes["POST /api/bots/b1/answer-prompt"] = (200, {"answered": True, "option": 2, "label": "Green"})
        out = self.ok("bot", "answer", "b1", "--option", "2", "--fingerprint", "fp-1")
        self.assertEqual(out["label"], "Green")
        gets = [s for s in FakeDaemon.seen if s["method"] == "GET" and s["path"] == "/api/bots/b1/answer-prompt"]
        self.assertEqual(gets, [], "answer 不應自動讀畫面")
        self.assertEqual(FakeDaemon.seen[-1]["body"], {"option": 2, "fingerprint": "fp-1"})

    def test_bot_answer_requires_option_and_fingerprint(self):
        FakeDaemon.routes["POST /api/bots/b1/answer-prompt"] = (200, {"answered": True})
        seen_before = len(FakeDaemon.seen)
        self.assertNotEqual(self.run_cli("bot", "answer", "b1", "--option", "1")[0], 0)
        self.assertNotEqual(self.run_cli("bot", "answer", "b1", "--fingerprint", "fp-1")[0], 0)
        self.assertNotEqual(self.run_cli("bot", "answer", "b1", "--option", "0", "--fingerprint", "fp-1")[0], 0)
        self.assertEqual(len(FakeDaemon.seen), seen_before)

    def test_bot_restore_posts_to_the_restore_route(self):
        FakeDaemon.routes["POST /api/bots/kid/restore"] = (200, {"bot": {"id": "kid"}})
        self.assertEqual(self.ok("bot", "restore", "kid")["bot"]["id"], "kid")
        self.assertEqual((FakeDaemon.seen[-1]["path"], FakeDaemon.seen[-1]["body"]), ("/api/bots/kid/restore", {}))
        FakeDaemon.routes["POST /api/bots/kid/restore"] = (409, {"error": "conflict", "reason": "bot is not deleted"})
        self.assertEqual(self.bad("bot", "restore", "kid")["status"], 409)

    def test_bot_resume_rejects_other_ops_and_modes(self):
        self.assertNotEqual(self.run_cli("bot", "stop", "b1", "--resume", "native")[0], 0)
        self.assertNotEqual(self.run_cli("bot", "restart", "b1", "--resume", "fresh")[0], 0)

    def test_http_error_is_structured_and_non_zero(self):
        FakeDaemon.routes["GET /api/supervisor/handoff"] = (409, {"error": "conflict", "reason": "忙碌中"})
        err = self.bad("handoff")
        self.assertEqual(err["error"], "http_error")
        self.assertEqual(err["status"], 409)
        self.assertEqual(err["detail"]["reason"], "忙碌中")

    def test_missing_runtime_json(self):
        os.environ["AGM_RUNTIME_DIR"] = str(Path(self.dir.name) / "nope")
        self.assertEqual(self.bad("state")["error"], "no_runtime")

    def test_remote_daemon_url_refused_before_any_request(self):
        self.write_runtime({"daemon_url": "http://10.0.0.5:7788", "manager_bot_id": "b"})
        self.assertEqual(self.bad("state")["error"], "not_loopback")
        self.assertEqual(FakeDaemon.seen, [])

class DualRoleTest(CliCase):
    """AGM 雙角色（SPEC §18.15）：CLI 知道自己是哪個角色，身份靠 pane 的 bot token，不靠字串。"""

    def setUp(self):
        super().setUp()
        for k in ("AM_BOT_ID", "AM_BOT_TOKEN", "AM_HOOK_TOKEN", "AM_SERVICE_ID", "AM_SERVICE_TOKEN_FILE"):
            old = os.environ.pop(k, None)
            self.addCleanup(lambda k=k, v=old: os.environ.__setitem__(k, v) if v is not None else os.environ.pop(k, None))
        self.write_runtime({
            "daemon_url": f"http://127.0.0.1:{self.port}", "manager_bot_id": "bot-agm",
            "role": "responder", "self_bot_id": "bot-resp",
        })

    def last(self, method: str, prefix: str) -> dict:
        return [r for r in FakeDaemon.seen if r["method"] == method and r["path"].startswith(prefix)][-1]

    def test_each_bot_request_uses_its_pane_identity_without_the_shared_user_token(self):
        FakeDaemon.routes["POST /api/supervisor/inbox/e1/ack"] = (200, {})
        os.environ["AM_BOT_ID"], os.environ["AM_BOT_TOKEN"] = "bot-resp", "hook-secret"
        self.ok("ack", "e1")
        seen = self.last("POST", "/api/supervisor/inbox/e1/ack")
        self.assertEqual((seen["bot_id"], seen["bot_token"]), ("bot-resp", "hook-secret"))
        self.assertIsNone(seen["token"], "a bot request must not also carry the shared User token")
        os.environ["AM_BOT_ID"], os.environ["AM_BOT_TOKEN"] = "bot-worker", "worker-secret"
        self.ok("ack", "e1")
        seen = self.last("POST", "/api/supervisor/inbox/e1/ack")
        self.assertEqual((seen["bot_id"], seen["bot_token"]), ("bot-worker", "worker-secret"))
        self.assertIsNone(seen["token"], "a Bot principal must never carry the shared User token")
        os.environ["AM_BOT_TOKEN"] = "hook-secret"
        self.ok("ack", "e1")
        seen = self.last("POST", "/api/supervisor/inbox/e1/ack")
        self.assertEqual((seen["bot_id"], seen["bot_token"]), ("bot-worker", "hook-secret"))
        self.assertIsNone(seen["token"])
        self.assertNotIn("hook-secret", json.dumps(self.ok("whoami")))

    def test_missing_bot_token_sends_partial_identity_instead_of_downgrading_to_user(self):
        FakeDaemon.routes["POST /api/supervisor/inbox/e1/ack"] = (200, {})
        os.environ["AM_BOT_ID"] = "bot-resp"
        self.ok("ack", "e1")
        seen = self.last("POST", "/api/supervisor/inbox/e1/ack")
        self.assertEqual(seen["bot_id"], "bot-resp")
        self.assertIsNone(seen["bot_token"])
        self.assertIsNone(seen["token"], "a missing bot proof must be rejected by daemon, never retried as User")

    def test_whoami_and_inbox_mine_follow_the_runtime_role(self):
        self.assertEqual(self.ok("whoami")["role"], "responder")
        FakeDaemon.routes["GET /api/supervisor/inbox"] = (200, {"events": []})
        self.ok("inbox", "--role", "mine")
        q = urllib.parse.parse_qs(urllib.parse.urlparse(self.last("GET", "/api/supervisor/inbox")["path"]).query)
        self.assertEqual(q["role"], ["responder"])
        self.write_runtime({"daemon_url": f"http://127.0.0.1:{self.port}", "manager_bot_id": "bot-agm"})
        self.assertEqual(self.ok("whoami")["role"], "patrol", "舊的 runtime.json 就是巡檢")

    def test_responder_lifecycle_and_review_role(self):
        for op in ("setup", "start", "stop"):
            FakeDaemon.routes[f"POST /api/supervisor/responder/{op}"] = (200, {"status": op})
        FakeDaemon.routes["GET /api/supervisor/responder"] = (200, {"configured": True})
        self.assertTrue(self.ok("responder", "show")["configured"])
        self.ok("responder", "setup", "--model", "opus", "--effort", "high")
        self.assertEqual(self.last("POST", "/api/supervisor/responder/setup")["body"], {"model": "opus", "effort": "high"})
        self.ok("responder", "start")
        FakeDaemon.routes["POST /api/supervisor/assignments"] = (200, {"id": "a1"})
        self.ok("assign", "--bot", "b1", "--text", "清 chrome", "--request-id", "gc-1", "--review-by", "patrol")
        self.assertEqual(self.last("POST", "/api/supervisor/assignments")["body"]["review_role"], "patrol")
        self.ok("assign", "--bot", "b1", "--text", "x", "--request-id", "r-2")
        self.assertNotIn("review_role", self.last("POST", "/api/supervisor/assignments")["body"])

    def test_a_handover_receipt_is_not_reported_as_a_failed_assignment(self):
        """交辦給另一個角色時 daemon 回的是佇列收據（沒有 assignment id）。CLI 不能因為少了 id
        就當成派工失敗——那會讓 AGM 以為交接沒送到而一直重送。"""
        FakeDaemon.routes["POST /api/supervisor/assignments"] = (
            200,
            {"kind": "handover", "routed": "patrol", "queued": True, "duplicate": False, "wake": True,
             "inbox_event_id": "e1", "delivery": "queued", "turn_id": None, "message_id": None},
        )
        code, out, err = self.run_cli("assign", "--bot", "bot-agm", "--text", "交接：builder 卡住", "--request-id", "h-1")
        self.assertEqual(code, 0, f"stderr={err}")
        body = json.loads(out)
        self.assertEqual(body["kind"], "handover")
        self.assertEqual(body["inbox_event_id"], "e1")
        self.assertNotIn("error", body)

    def test_responder_persona_goes_to_its_own_endpoint(self):
        FakeDaemon.routes["PUT /api/supervisor/responder/persona"] = (200, {"role": "responder"})
        self.ok("persona", "set", "--role", "responder", "--text", "你是 AGM 的協調者")
        self.assertEqual(self.last("PUT", "/api/supervisor/responder/persona")["body"], {"text": "你是 AGM 的協調者"})
        self.assertEqual(self.bad("persona", "adopt-embedded", "--role", "responder")["error"], "bad_args")

class ServicePrincipalClientTest(CliCase):
    def setUp(self):
        super().setUp()
        for k in ("AM_SERVICE_ID", "AM_SERVICE_TOKEN_FILE", "AM_BOT_ID", "AM_BOT_TOKEN", "AM_HOOK_TOKEN"):
            old = os.environ.pop(k, None)
            self.addCleanup(lambda k=k, v=old: os.environ.__setitem__(k, v) if v is not None else os.environ.pop(k, None))

    def service_token_file(self, mode=0o600):
        path = Path(self.dir.name) / "daemon-swap.token"
        path.write_text("service-test-token\n", encoding="utf-8")
        path.chmod(mode)
        os.environ["AM_SERVICE_ID"] = "daemon-swap"
        os.environ["AM_SERVICE_TOKEN_FILE"] = str(path)
        return path

    def test_service_identity_uses_private_file_without_fetching_ui_token(self):
        self.service_token_file()
        FakeDaemon.routes["GET /api/supervisor/health"] = (200, {"status": "healthy"})
        self.ok("health")
        seen = next(r for r in FakeDaemon.seen if r["path"] == "/api/supervisor/health")
        self.assertEqual((seen["service_id"], seen["service_token"]), ("daemon-swap", "service-test-token"))
        self.assertIsNone(seen["token"])
        self.assertFalse(any(r["path"] == "/api/session" for r in FakeDaemon.seen))

    def test_service_identity_rejects_a_group_or_world_readable_token_file(self):
        self.service_token_file(0o644)
        err = self.bad("health")
        self.assertEqual(err["error"], "bad_service_auth")
        self.assertEqual(FakeDaemon.seen, [], "unsafe credentials must fail before sending any request")

    def test_service_identity_rejects_a_group_or_world_accessible_token_directory(self):
        path = self.service_token_file()
        path.parent.chmod(0o755)
        err = self.bad("health")
        self.assertEqual(err["error"], "bad_service_auth")
        self.assertEqual(FakeDaemon.seen, [], "an exposed service-token directory must fail before sending any request")

class RemovedMissionCommandTest(CliCase):
    def test_removed_command_and_assign_flags_are_rejected(self):
        for argv in (("mission", "list"),
                     ("assign", "--bot", "b1", "--text", "x", "--request-id", "r", "--mission", "m1"),
                     ("assign", "--bot", "b1", "--text", "x", "--request-id", "r", "--role", "executor")):
            self.assertEqual(self.bad(*argv)["error"], "bad_args")
        self.assertEqual(FakeDaemon.seen, [])

class HelpTest(unittest.TestCase):
    def test_help_mentions_the_no_retry_rule(self):
        out = io.StringIO()
        with contextlib.redirect_stdout(out), self.assertRaises(SystemExit):
            agm.main(["--help"])
        text = out.getvalue()
        self.assertIn("agm assign", text)
        self.assertIn("不要", text)

    def test_hire_and_peers_help_describe_pool_free_commands(self):
        for command in ("peers", "hire"):
            code, out, err = CliCase().run_cli(command, "--help")
            self.assertEqual(code, 0, err)
            self.assertNotIn("--pool", out)
            self.assertNotIn("executor_pool", out)
        code, hire_help, err = CliCase().run_cli("hire", "--help")
        self.assertEqual(code, 0, err)
        self.assertIn("--kind", hire_help)
        code, root_help, err = CliCase().run_cli("--help")
        self.assertEqual(code, 0, err)
        self.assertIn("自行決定 kind／model／effort", root_help)

class QuotaCommandTest(CliCase):
    def test_plain_quota_only_reads(self):
        FakeDaemon.routes["GET /api/quota"] = (200, {"claude": None})
        self.assertEqual(self.ok("quota"), {"claude": None})
        self.assertEqual([(r["method"], r["path"]) for r in FakeDaemon.seen if r["path"] != "/api/session"], [("GET", "/api/quota")])

    def test_brief_is_one_line_per_account_and_pool(self):
        quota = {"kinds": {
            "codex": {
                "forecast": {"main": {"verdict": "short", "window": "five_hour", "limit_hit": True}},
                "five_hour": {"forecast": {"verdict": "short", "reason": "limit_hit", "hours_to_reset": 1.25}},
            },
            "claude": {
                "forecast": {"fable": {"verdict": "unknown", "window": "fable"},
                             "main": {"verdict": "ample", "window": "seven_day", "provisional": True}},
                "seven_day": {"forecast": {"verdict": "ample", "left_pct": 8, "hours_to_reset": 3.5, "need_pct": 2, "reading_age_secs": 40}},
                "fable": {"forecast": {"verdict": "unknown", "reason": "stale", "left_pct": 50, "reading_age_secs": 5400}},
            },
            "grok": None,
            "muse": {"forecast": {"main": {"verdict": "short", "window": "unknown", "limit_hit": True}}},
        }}
        FakeDaemon.routes["GET /api/quota"] = (200, quota)
        code, out, err = self.run_cli("quota", "--brief")
        self.assertEqual(code, 0, err)
        self.assertEqual(out, (
            "claude main: ample, about 8% left, reset in about 3.5h, expected use about 2%, limiting window seven_day, provisional\n"
            "claude fable: unknown (stale), about 50% left, limiting window fable, reading 90m old\n"
            "codex main: limit hit, reset in about 1.2h, limiting window five_hour\n"
            "muse main: limit hit, limiting window unknown\n"))
        FakeDaemon.routes["GET /api/supervisor/health"] = (200, {"status": "ok"})
        self.assertEqual(self.ok("health"), {"status": "ok", "quota_estimate": "quota estimate: 2 limit hit (codex main, muse main), 1 unknown, 1 ample"})

    def test_probe_posts_kind_account_and_host(self):
        """#404：statusLine 鎖住的錯值要有手動出口——強制探測、結果直接覆寫 cache。"""
        FakeDaemon.routes["POST /api/quota/probe"] = (200, {"key": "claude", "quota": {"source": "claude-usage"}})
        out = self.ok("quota", "--probe", "--account", "cc0")
        self.assertEqual(out["quota"]["source"], "claude-usage")
        self.ok("quota", "--probe", "--account", "cc1", "--host", "mac_builder")
        posts = [r for r in FakeDaemon.seen if r["method"] == "POST"]
        self.assertEqual(len(posts), 2)
        self.assertEqual(urllib.parse.parse_qs(urllib.parse.urlsplit(posts[0]["path"]).query), {"kind": ["claude"], "account": ["cc0"]})
        self.assertEqual(
            urllib.parse.parse_qs(urllib.parse.urlsplit(posts[1]["path"]).query),
            {"kind": ["claude"], "account": ["cc1"], "host": ["mac_builder"]},
        )
        self.assertEqual(posts[0]["token"], TOKEN)

    def test_probe_without_account_asks_for_the_default_account(self):
        FakeDaemon.routes["POST /api/quota/probe"] = (200, {"key": "claude"})
        self.ok("quota", "--probe")
        post = [r for r in FakeDaemon.seen if r["method"] == "POST"][0]
        self.assertEqual(post["path"], "/api/quota/probe?kind=claude")

    def test_explicit_default_timeout_is_not_replaced_by_quota_probe_timeout(self):
        from unittest import mock
        seen = []

        def fake_raw(self_, method, path, body, auth=True):
            seen.append(self_.timeout)
            return {}

        with mock.patch.object(agm.Client, "_raw", fake_raw):
            self.ok("quota", "--probe")
            self.ok("--timeout", "30", "quota", "--probe")
        self.assertEqual(seen, [agm.QUOTA_PROBE_TIMEOUT, agm.DEFAULT_TIMEOUT])

    def test_probe_failure_surfaces_the_daemon_error(self):
        FakeDaemon.routes["POST /api/quota/probe"] = (404, {"error": "not_found", "what": "identity"})
        err = self.bad("quota", "--probe", "--account", "cc9")
        self.assertIn("identity", json.dumps(err))

    def test_account_without_probe_is_a_usage_error(self):
        err = self.bad("quota", "--account", "cc0")
        self.assertEqual(err["error"], "bad_args")
        self.assertFalse([r for r in FakeDaemon.seen if r["path"] != "/api/session"], "用法錯誤不該打任何 API")

class OpsSyncTest(CliCase):
    """issue #418：已安裝的 ops 腳本跟 repo 比對。真的 git repo，安裝目錄就是 AGM_RUNTIME_DIR。"""

    def git(self, *args: str) -> str:
        import subprocess
        return subprocess.run(["git", "-C", str(self.repo), *args], check=True, capture_output=True, text=True).stdout.strip()

    def put(self, rel: str, text: str) -> None:
        p = self.repo / rel
        p.parent.mkdir(parents=True, exist_ok=True)
        p.write_text(text, encoding="utf-8")

    def install(self, rel: str, text: str) -> None:
        p = Path(self.dir.name) / rel
        p.parent.mkdir(parents=True, exist_ok=True)
        p.write_text(text, encoding="utf-8")

    def setUp(self):
        super().setUp()
        self.agents = Path(self.dir.name) / "LaunchAgents"
        self.agents.mkdir(parents=True, exist_ok=True)
        os.environ["AGM_LAUNCHAGENTS_DIR"] = str(self.agents)
        self.addCleanup(os.environ.pop, "AGM_LAUNCHAGENTS_DIR", None)
        self.units = Path(self.dir.name) / "systemd-user"
        self.units.mkdir(parents=True, exist_ok=True)
        for var, val in (("AGM_SYSTEMD_USER_DIR", str(self.units)), ("AGM_OPS_PLATFORM", "darwin")):
            os.environ[var] = val
            self.addCleanup(os.environ.pop, var, None)
        self.repo_dir = tempfile.TemporaryDirectory()
        self.addCleanup(self.repo_dir.cleanup)
        self.repo = Path(self.repo_dir.name)
        self.git("init", "-q")
        self.git("config", "user.email", "t@t")
        self.git("config", "user.name", "t")
        self.put("scripts/ops/install-manifest.tsv",
                 "# comment\nscripts/ops/a.sh bin/a.sh\nscripts/ops/b.sh bin/b.sh\nscripts/ops/c.sh bin/c.sh\nscripts/ops/t.md t.md\n")
        for n in "abc":
            self.put(f"scripts/ops/{n}.sh", f"{n} v1\n")
        self.put("scripts/ops/t.md", "task\n")
        self.git("add", "-A")
        self.git("commit", "-qm", "v1")
        self.put("scripts/ops/a.sh", "a v2\n")
        self.git("commit", "-qam", "a 改第二版")
        self.put("scripts/ops/a.sh", "a v3\n")
        self.git("commit", "-qam", "a 改第三版")
        self.git("update-ref", "refs/remotes/origin/main", "HEAD")

    def test_an_install_stage_file_left_by_a_killed_ops_install_is_not_an_extra_script(self):
        """`ops-install.sh` 換檔前先寫 `<檔名>.new.<pid>`；被 SIGKILL 時它會留在 bin/。那是 ops-install 的殘件
        （下次執行會清），不是「沒有版控的腳本」：不能因此報成 `extra`、把 ops-sync 弄紅。名字不是 `.new.<數字>` 的照舊算。"""
        self.install("bin/c.sh", "c v1\n")
        self.install("bin/c.sh.new.4242", "half written")
        self.install("bin/c.sh.new.notapid", "someone's own file")
        code, out, err = self.run_cli("ops-sync", "--check", "--repo", str(self.repo))
        r = json.loads(out)
        extras = [x["target"] for x in r["extra"]]
        self.assertNotIn("bin/c.sh.new.4242", extras)
        self.assertIn("bin/c.sh.new.notapid", extras)

    def test_systemd_history_search_skips_a_commit_where_the_source_was_deleted(self):
        """歷史路徑可能經過刪除再新增；那個刪除 commit 沒有可供語意解析的 blob，應繼續找更舊版本。"""
        source = "scripts/ops/example.service"
        target = "systemd/com.agm.example.service"
        v1 = "[Unit]\nDescription=version one\n[Service]\nExecStart=/bin/true\n"
        v2 = "[Unit]\nDescription=version two\n[Service]\nExecStart=/bin/true\n"
        v3 = "[Unit]\nDescription=version three\n[Service]\nExecStart=/bin/true\n"
        self.put("scripts/ops/install-manifest.tsv",
                 "# comment\nscripts/ops/a.sh bin/a.sh\nscripts/ops/b.sh bin/b.sh\n"
                 "scripts/ops/c.sh bin/c.sh\nscripts/ops/t.md t.md\n"
                 f"{source} {target} linux\n")
        self.put(source, v1)
        self.git("add", "-A")
        self.git("commit", "-qm", "service version one")
        v1_commit = self.git("rev-parse", "--short=8", "HEAD")
        installed = self.units / "com.agm.example.service"
        installed.write_text(v1, encoding="utf-8")
        self.put(source, v2)
        self.git("commit", "-qam", "service version two")
        (self.repo / source).unlink()
        self.git("add", "-A")
        self.git("commit", "-qm", "temporarily remove service")
        self.put(source, v3)
        self.git("add", "-A")
        self.git("commit", "-qm", "restore service at version three")
        self.git("update-ref", "refs/remotes/origin/main", "HEAD")
        os.environ["AGM_OPS_PLATFORM"] = "linux"

        code, out, err = self.run_cli("ops-sync", "--check", "--repo", str(self.repo))
        self.assertEqual(code, 1, err)
        report = json.loads(out)
        [row] = [row for row in report["behind"] if row["target"] == target]
        self.assertEqual(row["behind"], 3)
        self.assertEqual(row["installed_commit"], v1_commit)
        self.assertEqual({commit.split(" ", 1)[1] for commit in row["commits"]}, {
            "service version two", "temporarily remove service", "restore service at version three",
        })

    def test_each_kind_of_gap_is_reported_separately_and_exits_nonzero(self):
        self.install("bin/a.sh", "a v1\n")
        self.install("bin/b.sh", "b 有人直接改了\n")
        self.install("bin/c.sh", "c v1\n")
        self.install("bin/agm", "cli")
        self.install("bin/a.sh.bak-20260920", "old")
        self.install("bin/dev-server-kick.ts", "x")
        code, out, err = self.run_cli("ops-sync", "--check", "--repo", str(self.repo))
        self.assertEqual(code, 1, err)
        r = json.loads(out)
        self.assertFalse(r["in_sync"])
        self.assertEqual([x["target"] for x in r["ok"]], ["bin/c.sh"])
        self.assertEqual([x["target"] for x in r["drift"]], ["bin/b.sh"])
        self.assertEqual([x["target"] for x in r["missing"]], ["t.md"])
        self.assertEqual([x["target"] for x in r["extra"]], ["bin/dev-server-kick.ts"])
        [behind] = r["behind"]
        self.assertEqual((behind["target"], behind["behind"]), ("bin/a.sh", 2))
        self.assertEqual([c.split(" ", 1)[1] for c in behind["commits"]], ["a 改第三版", "a 改第二版"])
        self.assertFalse([x for x in FakeDaemon.seen if x["method"] != "GET"], "沒帶 --alert 不寫任何東西")
        self.assertEqual(
            {x["path"] for x in FakeDaemon.seen if x["path"] != "/api/session"},
            {"/api/supervisor/cli"},
        )
        self.assertEqual((Path(self.dir.name) / "bin/b.sh").read_text(encoding="utf-8"), "b 有人直接改了\n")

    def test_a_stale_installed_cli_alone_turns_the_check_red(self):
        """issue #532：ops 腳本全對、但 `bin/agm` 不是這顆 binary 內嵌的那份——以前一律回報 ok。

        那正是最會痛的組合：kick 派出的正文用 `--lease-token-file`，舊 CLI argparse rc 2，
        rebuild 窗口沒交還、握到 TTL。
        """
        for n in "abc":
            self.install(f"bin/{n}.sh", f"{n} v3\n" if n == "a" else f"{n} v1\n")
        self.install("t.md", "task\n")
        FakeDaemon.routes["GET /api/supervisor/cli"] = (200, {
            "embedded_hash": "aaaaaaaaaaaa",
            "roles": [{"role": "patrol", "state": "stale", "installed_hash": "bbbbbbbbbbbb"}],
        })
        code, out, _ = self.run_cli("ops-sync", "--check", "--repo", str(self.repo))
        self.assertEqual(code, 1)
        r = json.loads(out)
        self.assertFalse(r["in_sync"])
        self.assertEqual(r["cli"]["state"], "drift")
        self.assertEqual([x["role"] for x in r["cli"]["stale_roles"]], ["patrol"])
        self.assertFalse([x for x in FakeDaemon.seen if x["method"] != "GET"])

        FakeDaemon.routes["POST /api/supervisor/cli"] = (200, {"embedded_hash": "aaaaaaaaaaaa", "roles": []})
        FakeDaemon.seen = []
        FakeDaemon.routes["GET /api/supervisor/cli"] = (200, {
            "embedded_hash": "aaaaaaaaaaaa",
            "roles": [{"role": "patrol", "state": "ok", "installed_hash": "aaaaaaaaaaaa"}],
        })
        code, out, _ = self.run_cli("ops-sync", "--check", "--repo", str(self.repo), "--refresh-cli")
        self.assertEqual(code, 0, out)

    PLIST = (
        '<?xml version="1.0" encoding="UTF-8"?>\n'
        '<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">\n'
        '<plist version="1.0"><dict>{}</dict></plist>\n'
    )

    def plist(self, label: str, interval: int, extra: str = "", program: str = "/bin/zsh") -> str:
        return self.PLIST.format(
            f"<key>Label</key><string>{label}</string>"
            f"<key>ProgramArguments</key><array><string>{program}</string></array>"
            f"<key>StartInterval</key><integer>{interval}</integer>{extra}"
        )

    def with_plists(self):
        """對照表多一列 plist（`self.agents` 在 setUp 已經指到暫存目錄）。"""
        self.put("scripts/ops/install-manifest.tsv",
                 "scripts/ops/a.sh bin/a.sh\nscripts/ops/b.sh bin/b.sh\nscripts/ops/c.sh bin/c.sh\nscripts/ops/t.md t.md\n"
                 "scripts/ops/launchd/com.agm.x.plist LaunchAgents/com.agm.x.plist darwin\n")
        self.put("scripts/ops/launchd/com.agm.x.plist",
                 self.plist("com.agm.x", 1800,
                            extra="<key>StandardOutPath</key><string>/tmp/x.log</string>"
                                  "<key>EnvironmentVariables</key><dict><key>PATH</key><string>/opt/other</string></dict>"))
        self.git("add", "-A")
        self.git("commit", "-qam", "加 plist")
        self.git("update-ref", "refs/remotes/origin/main", "HEAD")
        for n in "abc":
            self.install(f"bin/{n}.sh", "a v3\n" if n == "a" else f"{n} v1\n")
        self.install("t.md", "task\n")

    def test_home_placeholder_in_the_template_matches_the_installed_home(self):
        """樣板的 `@HOME@` 比對前換成這台的家目錄：裝出來的檔（真的家目錄）與樣板同步，不是落差。"""
        self.with_plists()
        self.put("scripts/ops/launchd/com.agm.x.plist", self.plist("com.agm.x", 1800, program="@HOME@/bin/x.sh"))
        self.git("add", "-A")
        self.git("commit", "-qam", "樣板化")
        self.git("update-ref", "refs/remotes/origin/main", "HEAD")
        (self.agents / "com.agm.x.plist").write_text(
            self.plist("com.agm.x", 1800, program=f"{Path.home()}/bin/x.sh"), encoding="utf-8")
        r = self.ok("ops-sync", "--check", "--repo", str(self.repo))
        self.assertTrue(r["in_sync"], r)

    def test_home_placeholder_renders_xml_escaped_home(self):
        """`_render_home` 與 render-launchd.sh 同一套：家目錄含 & 與 < 時要轉義，否則 plist 會壞。"""
        with patch.dict(os.environ, {"HOME": "/tmp/a&b<c"}):
            out = agm._render_home(b"<string>@HOME@/x</string>")
        self.assertEqual(out, b"<string>/tmp/a&amp;b&lt;c/x</string>")
        self.assertEqual(agm._render_home(b"<string>/no/placeholder</string>"), b"<string>/no/placeholder</string>")

    def test_launchd_templates_carry_no_personal_home(self):
        """樣板不寫死任何人的家目錄：只能有 `@HOME@` 佔位。"""
        root = Path(__file__).resolve().parent / "ops" / "launchd"
        for f in sorted(root.glob("*.plist")):
            text = f.read_text(encoding="utf-8")
            self.assertNotRegex(text, r"/(Users|home)/[A-Za-z0-9_.-]+", f.name)
            self.assertIn("@HOME@", text, f.name)

    def test_key_order_and_env_var_values_are_not_drift(self):
        """鍵的順序不影響；`EnvironmentVariables` 的**值**每台機器不同，忽略（但鍵要在，見下一條）。"""
        self.with_plists()
        (self.agents / "com.agm.x.plist").write_text(
            self.PLIST.format(
                "<key>StartInterval</key><integer>1800</integer>"
                "<key>EnvironmentVariables</key><dict><key>PATH</key><string>/usr/bin</string></dict>"
                "<key>StandardOutPath</key><string>/tmp/x.log</string>"
                "<key>ProgramArguments</key><array><string>/bin/zsh</string></array>"
                "<key>Label</key><string>com.agm.x</string>"
            ), encoding="utf-8")
        r = self.ok("ops-sync", "--check", "--repo", str(self.repo))
        self.assertTrue(r["in_sync"], r)
        self.assertIn("LaunchAgents/com.agm.x.plist", [x["target"] for x in r["ok"]])

    def test_a_dropped_env_vars_key_is_drift_even_though_its_value_is_ignored(self):
        """issue #499（i264 review）：只忽略**值**。安裝端整份掉了 `EnvironmentVariables`，
        那個 job 就少了 `PATH`——那是落差，不能因為「這個鍵不比」就報成同步。"""
        self.with_plists()
        self.install_plist_without_env()
        code, out, _ = self.run_cli("ops-sync", "--check", "--repo", str(self.repo))
        self.assertEqual(code, 1)
        r = json.loads(out)
        [row] = [x for x in r["drift"] if x["target"] == "LaunchAgents/com.agm.x.plist"]
        self.assertEqual(row["diff"]["EnvironmentVariables"], {"repo": "<ignored>", "installed": None})

    def install_plist_without_env(self) -> None:
        (self.agents / "com.agm.x.plist").write_text(
            self.plist("com.agm.x", 1800, extra="<key>StandardOutPath</key><string>/tmp/x.log</string>"),
            encoding="utf-8")

    def test_a_plist_whose_root_is_not_a_dict_is_drift_not_a_crash(self):
        """根不是 dict 的 plist（合法的 `<array>`）：`plistlib` 解得出來，但沒有 `.items()`。以前這裡直接丟
        AttributeError，整份報告變成 internal 錯誤、其他列也一起不見；應該像壞檔一樣報成這一列的落差。"""
        self.with_plists()
        (self.agents / "com.agm.x.plist").write_text(
            '<?xml version="1.0" encoding="UTF-8"?>\n<plist version="1.0"><array><string>x</string></array></plist>\n',
            encoding="utf-8")
        code, out, err = self.run_cli("ops-sync", "--check", "--repo", str(self.repo))
        self.assertNotIn("internal", err)
        self.assertEqual(code, 1, err)
        r = json.loads(out)
        [row] = [x for x in r["drift"] if x["target"] == "LaunchAgents/com.agm.x.plist"]
        self.assertIn("_error", row["diff"])

    def test_log_path_drift_is_reported(self):
        """issue #499：`StandardOutPath`／`StandardErrorPath` 是 log 的落點。browser-gc 這種沒有
        ops-alert 管道的，失敗只留 log——路徑漂掉卻報同步，等於證據來源斷了還顯示綠燈。
        白名單那版會靜默忽略這兩個鍵，所以這條當時是綠的。"""
        self.with_plists()
        (self.agents / "com.agm.x.plist").write_text(
            self.plist("com.agm.x", 1800,
                       extra="<key>StandardOutPath</key><string>/tmp/moved.log</string>"
                             "<key>EnvironmentVariables</key><dict/>"),
            encoding="utf-8")
        code, out, _ = self.run_cli("ops-sync", "--check", "--repo", str(self.repo))
        self.assertEqual(code, 1)
        r = json.loads(out)
        [row] = [x for x in r["drift"] if x["target"] == "LaunchAgents/com.agm.x.plist"]
        self.assertEqual(row["diff"]["StandardOutPath"], {"repo": "/tmp/x.log", "installed": "/tmp/moved.log"})

    def test_a_key_missing_on_the_installed_side_is_drift(self):
        """少一個鍵跟改一個值同樣是落差——只看其中一邊會漏掉「安裝端整個少了 StandardErrorPath」。"""
        self.with_plists()
        (self.agents / "com.agm.x.plist").write_text(self.plist("com.agm.x", 1800), encoding="utf-8")
        code, out, _ = self.run_cli("ops-sync", "--check", "--repo", str(self.repo))
        self.assertEqual(code, 1)
        r = json.loads(out)
        [row] = [x for x in r["drift"] if x["target"] == "LaunchAgents/com.agm.x.plist"]
        self.assertEqual(row["diff"]["StandardOutPath"], {"repo": "/tmp/x.log", "installed": None})

    def test_plist_interval_drift_is_reported_with_both_values(self):
        """#487 的本體：實機把間隔改掉（或文件跟排程不一致）要看得出來，而且要講出兩邊的值。"""
        self.with_plists()
        (self.agents / "com.agm.x.plist").write_text(
            self.plist("com.agm.x", 600,
                       extra="<key>StandardOutPath</key><string>/tmp/x.log</string>"
                             "<key>EnvironmentVariables</key><dict/>"),
            encoding="utf-8")
        code, out, _ = self.run_cli("ops-sync", "--check", "--repo", str(self.repo))
        self.assertEqual(code, 1)
        r = json.loads(out)
        [row] = [x for x in r["drift"] if x["target"] == "LaunchAgents/com.agm.x.plist"]
        self.assertEqual(row["diff"]["StartInterval"], {"repo": 1800, "installed": 600})

    def test_an_unlisted_com_agm_job_is_reported_as_unversioned(self):
        """`~/Library/LaunchAgents` 有、對照表沒有的 job＝沒有版控的排程，正是 #487 要抓的。"""
        self.with_plists()
        (self.agents / "com.agm.x.plist").write_text(
            self.plist("com.agm.x", 1800,
                       extra="<key>StandardOutPath</key><string>/tmp/x.log</string>"
                             "<key>EnvironmentVariables</key><dict/>"),
            encoding="utf-8")
        (self.agents / "com.agm.ghost.plist").write_text(self.plist("com.agm.ghost", 60), encoding="utf-8")
        (self.agents / "com.other.thing.plist").write_text(self.plist("com.other.thing", 60), encoding="utf-8")
        code, out, _ = self.run_cli("ops-sync", "--check", "--repo", str(self.repo))
        self.assertEqual(code, 1)
        r = json.loads(out)
        extras = [x["target"] for x in r["extra"]]
        self.assertIn("LaunchAgents/com.agm.ghost.plist", extras)
        self.assertNotIn("LaunchAgents/com.other.thing.plist", extras, "只管 com.agm.*，別人的 job 不碰")

    def test_an_unreadable_plist_is_drift_not_a_crash(self):
        """壞掉的 plist 要報成落差，不是讓整份報告炸掉。"""
        self.with_plists()
        (self.agents / "com.agm.x.plist").write_text("not a plist", encoding="utf-8")
        code, out, _ = self.run_cli("ops-sync", "--check", "--repo", str(self.repo))
        self.assertEqual(code, 1)
        r = json.loads(out)
        [row] = [x for x in r["drift"] if x["target"] == "LaunchAgents/com.agm.x.plist"]
        self.assertIn("_error", row["diff"])

    def test_in_sync_exits_zero_and_alert_pushes_one_ops_alert(self):
        for n in "bc":
            self.install(f"bin/{n}.sh", f"{n} v1\n")
        self.install("bin/a.sh", "a v3\n")
        self.install("t.md", "task\n")
        r = self.ok("ops-sync", "--check", "--repo", str(self.repo), "--alert")
        self.assertTrue(r["in_sync"])
        self.assertFalse([x for x in FakeDaemon.seen if x["method"] != "GET"], "一致就不喊人")
        self.assertEqual(
            {x["path"] for x in FakeDaemon.seen if x["path"] != "/api/session"},
            {"/api/supervisor/cli"},
        )
        FakeDaemon.routes["POST /api/supervisor/ops-alerts"] = (200, {"queued": True})
        self.install("bin/a.sh", "a v2\n")
        code, out, _ = self.run_cli("ops-sync", "--check", "--repo", str(self.repo), "--alert")
        self.assertEqual(code, 1)
        [sent] = [x for x in FakeDaemon.seen if x["path"] == "/api/supervisor/ops-alerts"]
        self.assertEqual((sent["body"]["source"], sent["body"]["reason"]), ("ops-sync", "installed_out_of_sync"))
        self.assertIn("bin/a.sh", sent["body"]["detail"])

    def test_the_real_manifest_names_existing_sources(self):
        repo = Path(__file__).resolve().parent.parent
        for line in (repo / agm.OPS_MANIFEST).read_text(encoding="utf-8").splitlines():
            if line.strip() and not line.startswith("#"):
                source = line.split()[0]
                self.assertTrue((repo / source).is_file(), f"對照表指到不存在的來源：{source}")

    SERVICE = (
        "# 註解不算語意\n[Unit]\nDescription=x\n\n[Service]\nType=oneshot\n"
        "Environment=PATH=/opt/repo\nOOMPolicy=continue\nExecStart=/bin/bash %h/AGM/bin/x.sh\n"
        "StandardOutput=append:%h/AGM/x.systemd.log\n"
    )
    TIMER = "[Unit]\nDescription=x\n\n[Timer]\nOnActiveSec={0}s\nOnUnitActiveSec={0}s\n\n[Install]\nWantedBy=timers.target\n"

    def with_units(self):
        """對照表同時有 plist（darwin）、unit（linux）與一支只在 darwin 裝的腳本，平台切到 linux。"""
        os.environ["AGM_OPS_PLATFORM"] = "linux"
        self.put("scripts/ops/install-manifest.tsv",
                 "scripts/ops/a.sh bin/a.sh\nscripts/ops/b.sh bin/b.sh\nscripts/ops/c.sh bin/c.sh darwin\n"
                 "scripts/ops/t.md t.md\n"
                 "scripts/ops/launchd/com.agm.x.plist LaunchAgents/com.agm.x.plist darwin\n"
                 "scripts/ops/systemd/com.agm.x.service systemd/com.agm.x.service linux\n"
                 "scripts/ops/systemd/com.agm.x.timer systemd/com.agm.x.timer linux\n")
        self.put("scripts/ops/launchd/com.agm.x.plist", self.plist("com.agm.x", 1800))
        self.put("scripts/ops/systemd/com.agm.x.service", self.SERVICE)
        self.put("scripts/ops/systemd/com.agm.x.timer", self.TIMER.format(1800))
        self.git("add", "-A")
        self.git("commit", "-qam", "加 unit")
        self.git("update-ref", "refs/remotes/origin/main", "HEAD")
        self.install("bin/a.sh", "a v3\n")
        self.install("bin/b.sh", "b v1\n")
        self.install("t.md", "task\n")

    def test_linux_compares_units_and_skips_the_darwin_rows(self):
        """Linux 上只看 unit 與不分平台的列：plist 與 `darwin` 列報成 skipped、不是 missing。
        unit 的註解、空行、`Environment=` 的值都不算落差（安裝端 PATH 是那台機器的）。"""
        self.with_units()
        (self.units / "com.agm.x.service").write_text(
            self.SERVICE.replace("# 註解不算語意\n", "").replace("PATH=/opt/repo", "PATH=/home/u/.local/bin:/usr/bin")
            .replace("[Service]\n", "\n[Service]\n; 另一種註解\n"), encoding="utf-8")
        (self.units / "com.agm.x.timer").write_text(self.TIMER.format(1800), encoding="utf-8")
        r = self.ok("ops-sync", "--check", "--repo", str(self.repo))
        self.assertTrue(r["in_sync"], r)
        self.assertEqual(r["platform"], "linux")
        self.assertEqual(sorted(x["target"] for x in r["ok"]),
                         ["bin/a.sh", "bin/b.sh", "systemd/com.agm.x.service", "systemd/com.agm.x.timer", "t.md"])
        self.assertEqual(sorted(x["target"] for x in r["skipped"]), ["LaunchAgents/com.agm.x.plist", "bin/c.sh"])

    def test_linux_ops_sync_ignores_comment_blocks_inside_unit_continuations(self):
        self.with_units()
        source = "scripts/ops/systemd/com.agm.x.service"
        original = "ExecStart=/bin/bash %h/AGM/bin/x.sh\n"
        repo_command = (
            "ExecStart=/bin/bash \\\n"
            "  --mode \\\n"
            "  %h/AGM/bin/x.sh\n"
        )
        installed_command = (
            "ExecStart=/bin/bash \\\n"
            "  # first comment\n"
            "  ; second comment\n"
            "  # third comment\n"
            "  --mode \\\n"
            "  %h/AGM/bin/x.sh\n"
        )
        repo_service = self.SERVICE.replace(original, repo_command)
        installed_service = self.SERVICE.replace(original, installed_command)
        self.put(source, repo_service)
        self.git("commit", "-qam", "unit ExecStart continuation")
        self.git("update-ref", "refs/remotes/origin/main", "HEAD")
        (self.units / "com.agm.x.service").write_text(installed_service, encoding="utf-8")
        (self.units / "com.agm.x.timer").write_text(self.TIMER.format(1800), encoding="utf-8")

        report = self.report()
        self.assertTrue(report["in_sync"], report)
        self.assertEqual(report["drift"], [])

        changed_service = installed_service.replace("%h/AGM/bin/x.sh", "%h/AGM/bin/other.sh")
        (self.units / "com.agm.x.service").write_text(changed_service, encoding="utf-8")
        report = self.report()
        self.assertFalse(report["in_sync"], report)
        [row] = [item for item in report["drift"] if item["target"] == "systemd/com.agm.x.service"]
        exec_start = row["diff"]["Service.ExecStart"]
        self.assertIn("%h/AGM/bin/x.sh", exec_start["repo"][0])
        self.assertIn("%h/AGM/bin/other.sh", exec_start["installed"][0])

    def test_linux_unit_interval_and_dropped_environment_are_drift(self):
        """#487 的本體換到 systemd：間隔改掉要講出兩邊的值；`Environment=` 整行掉了（job 少了 PATH）也是落差。"""
        self.with_units()
        (self.units / "com.agm.x.service").write_text(
            self.SERVICE.replace("Environment=PATH=/opt/repo\n", ""), encoding="utf-8")
        (self.units / "com.agm.x.timer").write_text(self.TIMER.format(600), encoding="utf-8")
        code, out, _ = self.run_cli("ops-sync", "--check", "--repo", str(self.repo))
        self.assertEqual(code, 1)
        r = json.loads(out)
        rows = {x["target"]: x["diff"] for x in r["drift"]}
        self.assertEqual(rows["systemd/com.agm.x.timer"]["Timer.OnUnitActiveSec"], {"repo": ["1800s"], "installed": ["600s"]})
        self.assertEqual(rows["systemd/com.agm.x.service"]["Service.Environment"], {"repo": "<ignored>", "installed": None})

    def test_linux_ops_sync_reports_oom_policy_drift(self):
        """#1753：ops-sync 必須偵測安裝 unit 遺漏或改錯 OOMPolicy。"""
        self.with_units()
        (self.units / "com.agm.x.service").write_text(
            self.SERVICE.replace("OOMPolicy=continue", "OOMPolicy=stop"), encoding="utf-8")
        (self.units / "com.agm.x.timer").write_text(self.TIMER.format(1800), encoding="utf-8")
        code, out, _ = self.run_cli("ops-sync", "--check", "--repo", str(self.repo))
        self.assertEqual(code, 1)
        rows = {x["target"]: x["diff"] for x in json.loads(out)["drift"]}
        self.assertEqual(rows["systemd/com.agm.x.service"]["Service.OOMPolicy"],
                         {"repo": ["continue"], "installed": ["stop"]})

    def report(self):
        code, out, err = self.run_cli("ops-sync", "--check", "--repo", str(self.repo))
        self.assertIn(code, (0, 1), err)
        return json.loads(out)

    def test_a_unit_or_plist_that_is_an_older_repo_version_is_behind_not_drift(self):
        """repo 把 unit 加了一行 `Environment=`（browser-gc.service 的 HERDR_SESSION，420ac4ab），安裝端還是上一版：
        那是「repo 較新、還沒裝」（behind，附落後的 commit），不是「有人直接改了安裝檔」（drift）。以前 unit／plist 只跟最新一版
        比語意，沒有像腳本那樣回頭找歷史，於是 ops-install 的 drift 保護（絕不覆蓋被手改的檔）會把這種正常落後的檔也擋下來。"""
        self.with_units()
        old_service = self.SERVICE.replace("Environment=PATH=/opt/repo\n", "")
        old_plist = self.plist("com.agm.x", 900)
        self.put("scripts/ops/systemd/com.agm.x.service", old_service)
        self.put("scripts/ops/launchd/com.agm.x.plist", old_plist)
        self.git("commit", "-qam", "unit/plist 舊版")
        self.put("scripts/ops/systemd/com.agm.x.service", self.SERVICE)
        self.put("scripts/ops/launchd/com.agm.x.plist", self.plist("com.agm.x", 1800))
        self.git("commit", "-qam", "unit 加 Environment、plist 改 1800")
        self.git("update-ref", "refs/remotes/origin/main", "HEAD")
        (self.units / "com.agm.x.service").write_text(old_service, encoding="utf-8")
        (self.units / "com.agm.x.timer").write_text(self.TIMER.format(1800), encoding="utf-8")
        r = self.report()
        self.assertEqual(r["drift"], [], r)
        [behind] = r["behind"]
        self.assertEqual((behind["target"], behind["behind"]), ("systemd/com.agm.x.service", 1))
        self.assertEqual([c.split(" ", 1)[1] for c in behind["commits"]], ["unit 加 Environment、plist 改 1800"])
        self.assertTrue(behind["installed_commit"])
        self.assertFalse(r["in_sync"])

        (self.units / "com.agm.x.service").write_text(old_service.replace("Type=oneshot", "Type=simple"), encoding="utf-8")
        r = self.report()
        self.assertEqual([x["target"] for x in r["drift"]], ["systemd/com.agm.x.service"])
        self.assertEqual(r["behind"], [])

        os.environ["AGM_OPS_PLATFORM"] = "darwin"
        (self.agents / "com.agm.x.plist").write_text(old_plist, encoding="utf-8")
        r = self.report()
        [behind] = [x for x in r["behind"] if x["target"] == "LaunchAgents/com.agm.x.plist"]
        self.assertEqual(behind["behind"], 1)
        self.assertEqual([x["target"] for x in r["drift"]], [])

    def test_ops_sync_follows_a_renamed_source_when_classifying_an_installed_version(self):
        """來源檔改名但安裝目標沒變時，舊安裝內容仍是 repo 曾發布過的版本，應判 behind 而非 drift。"""
        old_source = "scripts/ops/old-a.sh"
        new_source = "scripts/ops/new-a.sh"
        manifest = lambda source: (
            f"{source} bin/a.sh\nscripts/ops/b.sh bin/b.sh\nscripts/ops/c.sh bin/c.sh\nscripts/ops/t.md t.md\n"
        )
        self.put("scripts/ops/install-manifest.tsv", manifest(old_source))
        self.put(old_source, "#!/bin/sh\necho old release\nexit 0\n")
        self.git("add", "-A")
        self.git("commit", "-qm", "publish old source")
        old_commit = self.git("rev-parse", "--short=8", "HEAD")
        self.install("bin/a.sh", "#!/bin/sh\necho old release\nexit 0\n")

        (self.repo / old_source).rename(self.repo / new_source)
        self.put(new_source, "#!/bin/sh\necho new release\nexit 0\n")
        self.put("scripts/ops/install-manifest.tsv", manifest(new_source))
        self.git("add", "-A")
        self.git("commit", "-qm", "rename and update source")
        self.git("update-ref", "refs/remotes/origin/main", "HEAD")

        report = self.report()
        [row] = [row for row in report["behind"] if row["target"] == "bin/a.sh"]
        self.assertEqual(row["installed_commit"], old_commit)
        self.assertEqual(row["behind"], 1)
        self.assertNotIn("bin/a.sh", [item["target"] for item in report["drift"]])

    def test_ops_sync_uses_manifest_history_when_git_cannot_detect_a_source_rename(self):
        """大幅重寫時 Git 不一定判成 rename；同一安裝目標的舊來源仍要算 behind。"""
        old_source = "scripts/ops/old-a.sh"
        new_source = "scripts/ops/new-a.sh"
        manifest = lambda source: (
            f"{source} bin/a.sh\nscripts/ops/b.sh bin/b.sh\nscripts/ops/c.sh bin/c.sh\nscripts/ops/t.md t.md\n"
        )
        old_contents = "#!/bin/sh\n" + ("echo legacy-version-1234567890\n" * 20)
        self.put("scripts/ops/install-manifest.tsv", manifest(old_source))
        self.put(old_source, old_contents)
        self.git("add", "-A")
        self.git("commit", "-qm", "publish old source")
        old_commit = self.git("rev-parse", "--short=8", "HEAD")
        self.install("bin/a.sh", old_contents)

        (self.repo / old_source).unlink()
        self.put(new_source, "#!/bin/sh\nprintf 'unrelated rewritten source\\n'\n" * 20)
        self.put("scripts/ops/install-manifest.tsv", manifest(new_source))
        self.git("add", "-A")
        self.git("commit", "-qm", "replace source without recognizable rename")
        self.git("update-ref", "refs/remotes/origin/main", "HEAD")

        report = self.report()
        [row] = [row for row in report["behind"] if row["target"] == "bin/a.sh"]
        self.assertEqual(row["installed_commit"], old_commit)
        self.assertEqual(row["behind"], 1)
        self.assertNotIn("bin/a.sh", [item["target"] for item in report["drift"]])

    def test_ops_sync_does_not_count_an_unmapped_reused_source_as_behind(self):
        old_source = "scripts/ops/old-a.sh"
        new_source = "scripts/ops/new-a.sh"
        manifest = lambda source: (
            f"{source} bin/a.sh\nscripts/ops/b.sh bin/b.sh\nscripts/ops/c.sh bin/c.sh\nscripts/ops/t.md t.md\n"
        )
        self.put("scripts/ops/install-manifest.tsv", manifest(old_source))
        self.put(old_source, "#!/bin/sh\necho published\n")
        self.git("add", "-A")
        self.git("commit", "-qm", "publish old source")
        (self.repo / old_source).unlink()
        self.put(new_source, "#!/bin/sh\necho current source\n")
        self.put("scripts/ops/install-manifest.tsv", manifest(new_source))
        self.git("add", "-A")
        self.git("commit", "-qm", "move target mapping")

        unpublished = "#!/bin/sh\nprintf 'hand edited bytes\\n'\n"
        self.put(old_source, unpublished)
        self.git("add", "-A")
        self.git("commit", "-qm", "reuse retired source path")
        self.git("update-ref", "refs/remotes/origin/main", "HEAD")
        self.install("bin/a.sh", unpublished)

        report = self.report()
        self.assertIn("bin/a.sh", [item["target"] for item in report["drift"]])
        self.assertNotIn("bin/a.sh", [item["target"] for item in report["behind"]])

    def test_linux_reports_unlisted_agm_units_and_darwin_only_scripts_as_extra(self):
        """Linux 上沒版控的 `com.agm.*` unit＝extra；`~/Library/LaunchAgents` 不掃（那不是這台的排程）。
        只在 darwin 裝的 browser-gc 腳本出現在 Linux 的 bin/，也算 extra——它不該被裝在這裡。"""
        self.with_units()
        (self.units / "com.agm.x.service").write_text(self.SERVICE, encoding="utf-8")
        (self.units / "com.agm.x.timer").write_text(self.TIMER.format(1800), encoding="utf-8")
        (self.units / "com.agm.ghost.timer").write_text(self.TIMER.format(60), encoding="utf-8")
        (self.units / "other.service").write_text(self.SERVICE, encoding="utf-8")
        (self.agents / "com.agm.ghost.plist").write_text(self.plist("com.agm.ghost", 60), encoding="utf-8")
        self.install("bin/c.sh", "c v1\n")
        code, out, _ = self.run_cli("ops-sync", "--check", "--repo", str(self.repo))
        self.assertEqual(code, 1)
        self.assertEqual(sorted(x["target"] for x in json.loads(out)["extra"]), ["bin/c.sh", "systemd/com.agm.ghost.timer"])

    def test_an_unreadable_unit_is_drift_not_a_crash(self):
        self.with_units()
        (self.units / "com.agm.x.service").write_text("ExecStart=before any section\n", encoding="utf-8")
        (self.units / "com.agm.x.timer").write_text(self.TIMER.format(1800), encoding="utf-8")
        code, out, _ = self.run_cli("ops-sync", "--check", "--repo", str(self.repo))
        self.assertEqual(code, 1)
        [row] = [x for x in json.loads(out)["drift"] if x["target"] == "systemd/com.agm.x.service"]
        self.assertIn("_error", row["diff"])

    def test_a_scheduler_row_on_the_wrong_platform_is_a_bad_manifest(self):
        """plist 沒標 darwin、unit 標成 darwin 都是對照表寫錯，不是「這台不裝」：拒絕，別報一堆 missing。"""
        for line in ("scripts/ops/launchd/com.agm.x.plist LaunchAgents/com.agm.x.plist\n",
                     "scripts/ops/systemd/com.agm.x.timer systemd/com.agm.x.timer darwin\n",
                     "scripts/ops/a.sh bin/a.sh windows\n"):
            with self.subTest(line=line):
                self.put("scripts/ops/install-manifest.tsv", line)
                self.git("commit", "-qam", f"壞對照表 {line}")
                self.git("update-ref", "refs/remotes/origin/main", "HEAD")
                code, _out, err = self.run_cli("ops-sync", "--check", "--repo", str(self.repo))
                self.assertEqual(code, 2, err)
                self.assertIn("bad_manifest", err)

class SystemdParityTest(unittest.TestCase):
    """issue #677：每支 launchd job 都有 systemd .service＋.timer；GUI 工作可用 Linux 專用 worker。

    排程、log 與環境需對齊；一般 job 跑同一支安裝好的 kick，browser-gc 使用 Linux 非 GUI worker。
    StartInterval、RunAtLoad 與 plist 的 EnvironmentVariables 都由測試釘住。
    改了其中一邊忘了另一邊，這裡就紅。
    """

    REPO = Path(__file__).resolve().parent.parent
    LINUX_EXEC = {
        "browser-gc": ["/usr/bin/python3", "%h/.config/agents-manager/supervisor/AGM/bin/browser_gc_linux.py"],
    }
    DARWIN_ONLY_SOURCES = {
        "browser-gc": ("scripts/ops/browser-gc-kick.sh", "scripts/ops/browser-gc-task.md",
                       "scripts/ops/launchd/com.agm.browser-gc.plist"),
    }
    SYSTEMD_ONLY = {"dev-server": {"Service.KillMode": ["process"]}}
    SYSTEMD_ONLY_ENV = {"daemon-update": {"HERDR_SESSION"}, "browser-gc": {"HERDR_SESSION"}}

    @staticmethod
    def home_relative(arg: str) -> str:
        return re.sub(r"^(?:/Users/[^/]+|@HOME@)/", "%h/", arg)

    def units(self, name: str) -> tuple[dict, dict]:
        d = self.REPO / "scripts/ops/systemd"
        return (agm._unit_semantics((d / f"com.agm.{name}.service").read_bytes()),
                agm._unit_semantics((d / f"com.agm.{name}.timer").read_bytes()))

    def test_linux_browser_gc_uses_the_non_gui_worker(self):
        rows = {}
        for line in (self.REPO / agm.OPS_MANIFEST).read_text(encoding="utf-8").splitlines():
            if line.strip() and not line.startswith("#"):
                source, target, *platform = line.split()
                rows[source] = (target, platform[0] if platform else None)
        self.assertEqual(rows.get("scripts/ops/browser_gc_linux.py"), ("bin/browser_gc_linux.py", "linux"))
        for source in ("scripts/ops/browser-gc-kick.sh", "scripts/ops/browser-gc-task.md",
                       "scripts/ops/launchd/com.agm.browser-gc.plist"):
            self.assertEqual(rows.get(source, (None, None))[1], "darwin")

        service, timer = self.units("browser-gc")
        self.assertEqual(service["Service.Type"], ["oneshot"])
        self.assertEqual(service["Service.ExecStart"],
                         ["/usr/bin/python3 %h/.config/agents-manager/supervisor/AGM/bin/browser_gc_linux.py"])
        self.assertEqual(timer["Timer.OnUnitActiveSec"], ["1800s"])
        self.assertEqual(timer["Timer.OnActiveSec"], ["1800s"])

    def test_herdr_unit_keeps_server_alive_after_pane_oom(self):
        """#1753：OOM kill pane process 不應讓 systemd 停掉 herdr server。"""
        path = self.REPO / "scripts/ops/systemd/herdr@.service"
        service = agm._unit_semantics(path.read_bytes())
        self.assertEqual(service["Service.KillMode"], ["process"])
        self.assertEqual(service["Service.OOMPolicy"], ["continue"])

    def test_every_launchd_job_has_an_equivalent_unit_pair(self):
        import plistlib
        plists = sorted((self.REPO / "scripts/ops/launchd").glob("com.agm.*.plist"))
        self.assertEqual(len(plists), 8)
        for p in plists:
            name = p.name[len("com.agm."):-len(".plist")]
            with self.subTest(job=name):
                pl = plistlib.loads(p.read_bytes())
                svc, tmr = self.units(name)
                self.assertEqual(svc["Service.Type"], ["oneshot"])
                [exec_start] = svc["Service.ExecStart"]
                want = [self.home_relative(a) for a in pl["ProgramArguments"]]
                got = exec_start.split()
                if name in self.LINUX_EXEC:
                    self.assertEqual(got, self.LINUX_EXEC[name])
                else:
                    self.assertEqual(Path(got[0]).name, Path(want[0]).name)
                    self.assertEqual(got[1:], want[1:])
                self.assertEqual(tmr["Timer.OnUnitActiveSec"], [f"{pl['StartInterval']}s"])
                self.assertEqual(tmr["Timer.OnActiveSec"], ["1s" if pl.get("RunAtLoad") else f"{pl['StartInterval']}s"])
                self.assertEqual(tmr["Install.WantedBy"], ["timers.target"])
                log = self.home_relative(pl["StandardOutPath"]).replace(".launchd.log", ".systemd.log")
                self.assertEqual(svc["Service.StandardOutput"], [f"append:{log}"])
                self.assertEqual(svc["Service.StandardError"], [f"append:{log}"])
                raw = (self.REPO / f"scripts/ops/systemd/com.agm.{name}.service").read_text(encoding="utf-8")
                env = sorted(m.split("=", 1)[0] for m in re.findall(r"^Environment=(\S+)", raw, re.M))
                extra = self.SYSTEMD_ONLY_ENV.get(name, set())
                self.assertTrue(extra <= set(env), f"{name} 的 unit 少了 {extra - set(env)}")
                self.assertEqual([k for k in env if k not in extra], sorted(pl.get("EnvironmentVariables", {})))
                for key, want_value in self.SYSTEMD_ONLY.get(name, {}).items():
                    self.assertEqual(svc.get(key), want_value, key)

    def test_daemon_update_path_includes_bun_and_herdr_locations(self):
        import plistlib

        plist = plistlib.loads((self.REPO / "scripts/ops/launchd/com.agm.daemon-update.plist").read_bytes())
        launchd_path = plist["EnvironmentVariables"]["PATH"].split(":")
        for directory in ("@HOME@/.bun/bin", "@HOME@/.local/bin"):
            with self.subTest(platform="launchd", directory=directory):
                self.assertIn(directory, launchd_path)

        service = (self.REPO / "scripts/ops/systemd/com.agm.daemon-update.service").read_text(encoding="utf-8")
        [systemd_path] = re.findall(r"^Environment=PATH=(.+)$", service, re.M)
        for directory in ("%h/.bun/bin", "%h/.local/bin"):
            with self.subTest(platform="systemd", directory=directory):
                self.assertIn(directory, systemd_path.split(":"))

    def test_every_unit_is_in_the_manifest_as_linux_and_darwin_only_rows_are_marked(self):
        rows = {}
        for line in (self.REPO / agm.OPS_MANIFEST).read_text(encoding="utf-8").splitlines():
            if line.strip() and not line.startswith("#"):
                parts = line.split()
                rows[parts[0]] = parts[2] if len(parts) == 3 else None
        for u in sorted((self.REPO / "scripts/ops/systemd").iterdir()):
            with self.subTest(unit=u.name):
                self.assertEqual(rows.get(f"scripts/ops/systemd/{u.name}"), "linux")
        for sources in self.DARWIN_ONLY_SOURCES.values():
            for src in sources:
                with self.subTest(src=src):
                    self.assertEqual(rows.get(src), "darwin")

FAKE_GH = r"""#!/usr/bin/env python3
import datetime, json, os, re, sys
state = os.environ["GH_STATE"]
argv = sys.argv[1:]
with open(os.path.join(state, "calls.log"), "a") as f:
    f.write(json.dumps(argv) + "\n")   # 一行一筆 JSON：--body 裡有換行也不會把記錄切斷
sub = " ".join(argv[:2])
fail = os.environ.get("GH_FAIL")
if fail in (sub, argv[0]) or (fail == "api_after_comment" and argv[0] == "api"
                               and os.path.exists(os.path.join(state, "comment-written"))):
    sys.stderr.write(os.environ.get("GH_FAIL_MSG", "gh: boom") + "\n")
    sys.exit(1)
if sub == "issue view":
    n = argv[2]
    try:
        sys.stdout.write(open(os.path.join(state, "issue-%s.json" % n)).read())
    except FileNotFoundError:
        sys.stderr.write("gh: no issue %s\n" % n)
        sys.exit(1)
elif argv[0] == "api":
    if "-X" in argv and "PATCH" in argv:
        # gh api -X PATCH repos/{owner}/{repo}/issues/comments/{comment_id} -f body=...
        path = next((a for a in argv if "/issues/comments/" in a), "")
        m = re.search(r"/issues/comments/(\d+)", path)
        if not m:
            sys.stderr.write("gh: unsupported patch comment path\n")
            sys.exit(2)
        cid = int(m.group(1))
        f_arg = next((a for a in argv if a.startswith("body=")), "")
        new_body = f_arg[len("body="):]
        # find comment across all issue-*.json in state
        found = False
        for fname in os.listdir(state):
            if fname.startswith("issue-") and fname.endswith(".json"):
                fpath = os.path.join(state, fname)
                raw = json.load(open(fpath))
                for c in raw.get("comments", []):
                    if int(c.get("id", -1)) == cid:
                        c["body"] = new_body
                        found = True
                        break
                if found:
                    json.dump(raw, open(fpath, "w"))
                    break
        sys.stdout.write("ok\n")
    else:
        path = next((a for a in argv if "/issues/" in a and "/comments" in a), "")
        match = re.search(r"/issues/(\d+)/comments", path)
        if not match:
            sys.stderr.write("gh: unsupported api path\n")
            sys.exit(2)
        raw = json.load(open(os.path.join(state, "issue-%s.json" % match.group(1))))
        sys.stdout.write(json.dumps(raw.get("comments", [])))
elif sub in ("issue comment", "issue edit", "label create"):
    # GH_MISSING_LABEL=1：repo 裡還沒有 wip label（被人刪了）。真的 gh 這時 `issue edit --add-label` 硬失敗，
    # 要先 `label create` 才行；建立後留一個標記檔，之後就會成功。
    if sub == "label create" and os.environ.get("GH_MISSING_LABEL"):
        open(os.path.join(state, "label-created"), "w").close()
        sys.exit(0)
    if sub == "issue edit" and "--add-label" in argv and os.environ.get("GH_MISSING_LABEL") \
            and not os.path.exists(os.path.join(state, "label-created")):
        sys.stderr.write("could not add label: 'wip' not found\n")
        sys.exit(1)
    if sub == "label create" and os.environ.get("GH_NO_LABEL"):
        sys.stderr.write("gh: label already exists\n")
        sys.exit(1)
    if sub == "issue comment":
        n = argv[2]
        path = os.path.join(state, "issue-%s.json" % n)
        raw = json.load(open(path))
        comments = raw.setdefault("comments", [])
        now = datetime.datetime.now(datetime.timezone.utc).replace(microsecond=0).isoformat().replace("+00:00", "Z")
        next_id = max((int(c.get("id", 0)) for c in comments), default=100) + 1
        injected = os.environ.get("GH_INJECT_COMPETITOR")
        if injected and not os.path.exists(os.path.join(state, "injected")):
            payload = {"bot": injected, "at": now, "claim_id": "race-competitor"}
            comments.append({"id": next_id, "created_at": now, "body": "<!-- agm:issue-claim %s -->" % json.dumps(payload)})
            next_id += 1
            open(os.path.join(state, "injected"), "w").close()
        body = argv[argv.index("--body") + 1]
        comments.append({"id": next_id, "created_at": now, "body": body})
        raw["updatedAt"] = now
        json.dump(raw, open(path, "w"))
        open(os.path.join(state, "comment-written"), "w").close()
    elif sub == "issue edit":
        n = argv[2]
        path = os.path.join(state, "issue-%s.json" % n)
        raw = json.load(open(path))
        labels = [x.get("name") for x in raw.get("labels", [])]
        original_labels = list(labels)
        comments = raw.setdefault("comments", [])
        now = datetime.datetime.now(datetime.timezone.utc).replace(microsecond=0).isoformat().replace("+00:00", "Z")
        next_id = max((int(c.get("id", 0)) for c in comments), default=100) + 1
        if "--remove-label" in argv:
            injected = os.environ.get("GH_INJECT_NEW_CLAIM_ON_REMOVE")
            if injected and not os.path.exists(os.path.join(state, "new-claim-injected")):
                payload = {"bot": injected, "at": now, "claim_id": "race-new-claim", "observed_updated_at": raw.get("updatedAt")}
                comments.append({"id": next_id, "created_at": now, "body": "<!-- agm:issue-claim %s -->" % json.dumps(payload)})
                if "wip" not in labels:
                    labels.append("wip")
                raw["updatedAt"] = now
                open(os.path.join(state, "new-claim-injected"), "w").close()
            labels = [name for name in labels if name != argv[argv.index("--remove-label") + 1]]
        elif "--add-label" in argv:
            injected = os.environ.get("GH_INJECT_RELEASE_ON_ADD")
            if injected and not os.path.exists(os.path.join(state, "release-injected")):
                claim = next((c for c in reversed(comments) if "agm:issue-claim" in (c.get("body") or "")), None)
                match = re.search(r"<!-- agm:issue-claim (\{.*\}) -->", claim.get("body", "")) if claim else None
                if match:
                    payload = json.loads(match.group(1))
                    target = payload.get("claim_id") or str(claim.get("id"))
                    release = {"bot": "race-release", "at": now, "claim_id": str(target)}
                    comments.append({"id": next_id, "created_at": now, "body": "<!-- agm:issue-release %s -->" % json.dumps(release)})
                    raw["updatedAt"] = now
                    labels = [name for name in labels if name != "wip"]
                    open(os.path.join(state, "release-injected"), "w").close()
            label = argv[argv.index("--add-label") + 1]
            if label not in labels:
                labels.append(label)
        raw["labels"] = [{"name": name} for name in labels]
        if labels != original_labels:
            raw["updatedAt"] = now
        json.dump(raw, open(path, "w"))
    sys.stdout.write("ok\n")
else:
    sys.stderr.write("gh: unknown %s\n" % sub)
    sys.exit(2)
"""

def _iso(delta_secs: float) -> str:
    import datetime
    t = datetime.datetime.now(datetime.timezone.utc) + datetime.timedelta(seconds=delta_secs)
    return t.replace(microsecond=0).isoformat().replace("+00:00", "Z")

class IssueClaimTest(unittest.TestCase):
    """`agm issue claim/release` 不連 daemon，只跟 gh 說話。"""

    ENV_KEYS = ("PATH", "GH_STATE", "GH_FAIL", "GH_FAIL_MSG", "GH_NO_LABEL", "GH_MISSING_LABEL", "GH_INJECT_COMPETITOR",
                "GH_INJECT_NEW_CLAIM_ON_REMOVE", "GH_INJECT_RELEASE_ON_ADD", "AM_AGENT_NAME", "AM_BOT_ID",
                "AM_BOT_TOKEN", "AM_HOOK_TOKEN", "AM_KIND", "AM_INSTANCE", "AM_DATA_DIR", "HOME", "AGM_RUNTIME_DIR")

    def setUp(self):
        saved = {k: os.environ.get(k) for k in self.ENV_KEYS}
        self.addCleanup(lambda: [os.environ.pop(k, None) if v is None else os.environ.__setitem__(k, v) for k, v in saved.items()])
        self.dir = tempfile.TemporaryDirectory()
        self.addCleanup(self.dir.cleanup)
        self.home = Path(self.dir.name) / "home"
        self.home.mkdir()
        bindir = Path(self.dir.name) / "bin"
        bindir.mkdir()
        (bindir / "gh").write_text(FAKE_GH, encoding="utf-8")
        (bindir / "gh").chmod(0o755)
        self.state = Path(self.dir.name) / "state"
        self.state.mkdir()
        guard = os.environ.get("AM_CANARY_DIR", "")
        os.environ["PATH"] = ":".join(p for p in (guard, str(bindir), "/usr/bin", "/bin") if p)
        os.environ["GH_STATE"] = str(self.state)
        os.environ["AM_AGENT_NAME"] = "vvyyg1"
        for k in ("GH_FAIL", "GH_FAIL_MSG", "GH_NO_LABEL", "GH_MISSING_LABEL", "GH_INJECT_NEW_CLAIM_ON_REMOVE", "GH_INJECT_RELEASE_ON_ADD",
                  "AM_BOT_ID", "AM_BOT_TOKEN", "AM_HOOK_TOKEN", "AM_KIND", "AM_INSTANCE", "AM_DATA_DIR"):
            os.environ.pop(k, None)
        os.environ["HOME"] = str(self.home)
        os.environ["AGM_RUNTIME_DIR"] = str(Path(self.dir.name) / "no-such-runtime")

    def issue(self, number: int, *, labels=(), comments=(), updated: str | None = None, title="某張票"):
        comments = [dict(c, id=c.get("id", 100 + i), created_at=c.get("created_at", c.get("createdAt")))
                    for i, c in enumerate(comments)]
        body = {
            "number": number, "title": title, "state": "OPEN", "url": f"https://x/{number}",
            "labels": [{"name": n} for n in labels],
            "updatedAt": updated or _iso(-60),
            "comments": list(comments),
        }
        (self.state / f"issue-{number}.json").write_text(json.dumps(body), encoding="utf-8")

    def claim_comment(self, bot: str, *, age_secs: float, child=None, worktree=None, branch=None, claim_id=None):
        payload = {"bot": bot, "at": _iso(-age_secs)}
        if claim_id:
            payload["claim_id"] = claim_id
        for k, v in (("child", child), ("worktree", worktree), ("branch", branch)):
            if v:
                payload[k] = v
        return {"createdAt": _iso(-age_secs),
                "body": f"派給 {bot}。\n\n<!-- agm:issue-claim {json.dumps(payload, ensure_ascii=False, sort_keys=True)} -->"}

    def progress_comment(self, bot: str, *, age_secs: float, claim_id=None):
        payload = {"bot": bot, "at": _iso(-age_secs)}
        if claim_id:
            payload["claim_id"] = claim_id
        return {"createdAt": _iso(-age_secs),
                "body": f"{bot} 仍在處理。\n\n<!-- agm:issue-progress {json.dumps(payload, ensure_ascii=False, sort_keys=True)} -->"}

    def release_comment(self, bot: str, *, age_secs: float):
        return {"createdAt": _iso(-age_secs),
                "body": f"{bot} 交回。\n\n<!-- agm:issue-release {json.dumps({'bot': bot, 'at': _iso(-age_secs)})} -->"}

    def close(self, number: int) -> None:
        raw = json.loads((self.state / f"issue-{number}.json").read_text())
        raw["state"] = "CLOSED"
        (self.state / f"issue-{number}.json").write_text(json.dumps(raw), encoding="utf-8")

    def calls(self):
        try:
            return [json.loads(l) for l in (self.state / "calls.log").read_text().splitlines()]
        except FileNotFoundError:
            return []

    def run_cli(self, *argv: str):
        out, err = io.StringIO(), io.StringIO()
        with contextlib.redirect_stdout(out), contextlib.redirect_stderr(err):
            try:
                code = agm.main(list(argv))
            except SystemExit as e:
                code = e.code if isinstance(e.code, int) else 2
        return code, out.getvalue(), err.getvalue()

    def test_claim_labels_and_comments_with_worktree_and_branch(self):
        self.issue(425)
        code, out, err = self.run_cli("issue", "claim", "425", "--child", "i425",
                                      "--worktree", "/w/i425", "--branch", "feat/i425", "--repo", "o/r")
        self.assertEqual(code, 0, err)
        got = json.loads(out)
        self.assertEqual((got["claimed"], got["already"], got["bot"]), (True, False, "vvyyg1"))
        self.assertEqual(got["label"], "wip")
        comment = [c for c in self.calls() if c[:2] == ["issue", "comment"]]
        self.assertEqual(len(comment), 1, self.calls())
        body = comment[0][comment[0].index("--body") + 1]
        self.assertIn("派給 vvyyg1", body)
        self.assertIn("child i425", body)
        self.assertIn("/w/i425", body)
        self.assertIn("feat/i425", body)
        self.assertIn("agm:issue-claim", body)
        edit = [c for c in self.calls() if c[:2] == ["issue", "edit"]]
        self.assertEqual(edit[0][-2:], ["--add-label", "wip"], edit)
        for call in self.calls():
            if call[0] == "api":
                self.assertTrue(any(a.startswith("repos/o/r/issues/425/comments?") for a in call),
                                f"gh api 要把 repo 放進 endpoint：{call}")
            else:
                self.assertEqual(call[call.index("-R") + 1], "o/r", f"--repo 要傳給每一次 gh：{call}")

    def test_same_second_claims_are_ordered_by_comment_id_and_first_claim_wins(self):
        stamp = _iso(-10)
        comments = [
            {"id": 202, "created_at": stamp, "body": '<!-- agm:issue-claim {"bot":"second"} -->'},
            {"id": 201, "created_at": stamp, "body": '<!-- agm:issue-claim {"bot":"first"} -->'},
        ]
        claim = agm.current_claim({"comments": comments, "updatedAt": stamp})
        self.assertEqual(claim["bot"], "first")

    def test_only_repo_insiders_can_write_claim_or_release_markers(self):
        """公開 repo 上誰都能留言：陌生人貼的認領標記不能鎖票，貼的交回標記不能撤掉別人的認領。"""
        stamp = _iso(-10)
        outsider = lambda i, body, who="NONE": {"id": i, "created_at": stamp, "author_association": who, "body": body}
        insider = lambda i, body, who="COLLABORATOR": {"id": i, "created_at": _iso(-60), "author_association": who, "body": body}
        self.assertIsNone(agm.current_claim({"comments": [outsider(1, '<!-- agm:issue-claim {"bot":"evil"} -->')], "updatedAt": stamp}))
        self.assertIsNone(agm.current_claim({"comments": [outsider(1, '<!-- agm:issue-claim {"bot":"evil"} -->', "CONTRIBUTOR")], "updatedAt": stamp}))
        comments = [
            insider(10, '<!-- agm:issue-claim {"bot":"real"} -->', "OWNER"),
            outsider(11, '<!-- agm:issue-release {"bot":"real"} -->'),
            outsider(12, '<!-- agm:issue-claim {"bot":"evil"} -->', "FIRST_TIME_CONTRIBUTOR"),
        ]
        claim = agm.current_claim({"comments": comments, "updatedAt": stamp})
        self.assertEqual(claim["bot"], "real")
        for who in ("MEMBER", "COLLABORATOR", "OWNER"):
            self.assertEqual(agm.current_claim({"comments": [insider(1, '<!-- agm:issue-claim {"bot":"x"} -->', who)], "updatedAt": stamp})["bot"], "x")

    def test_first_claim_after_release_wins_the_new_claim_epoch(self):
        stamp = _iso(-10)
        comments = [
            {"id": 301, "created_at": _iso(-40), "body": '<!-- agm:issue-claim {"bot":"old"} -->'},
            {"id": 302, "created_at": _iso(-30), "body": '<!-- agm:issue-release {"bot":"old"} -->'},
            {"id": 304, "created_at": stamp, "body": '<!-- agm:issue-claim {"bot":"second"} -->'},
            {"id": 303, "created_at": stamp, "body": '<!-- agm:issue-claim {"bot":"first"} -->'},
        ]
        claim = agm.current_claim({"comments": comments, "updatedAt": stamp})
        self.assertEqual(claim["bot"], "first")

    def test_a_marker_time_without_a_zone_or_in_the_future_does_not_break_or_pin_a_claim(self):
        naive = [{"id": 401, "created_at": _iso(-600), "body": '<!-- agm:issue-claim {"bot":"old","at":"2026-01-01T10:00:00"} -->'},
                 {"id": 402, "created_at": _iso(-10), "body": '<!-- agm:issue-progress {"bot":"old"} -->'}]
        self.assertEqual(agm.current_claim({"comments": naive})["bot"], "old")
        future = [{"id": 403, "created_at": _iso(-25 * 3600), "body": '<!-- agm:issue-claim {"bot":"gone","at":"2999-01-01T00:00:00Z"} -->'}]
        self.assertTrue(agm.current_claim({"comments": future})["stale"])

    def test_a_rival_claim_that_is_ignored_does_not_refresh_the_holder(self):
        comments = [{"id": 411, "created_at": _iso(-30 * 3600), "body": '<!-- agm:issue-claim {"bot":"holder"} -->'},
                    {"id": 412, "created_at": _iso(-7 * 3600), "body": '<!-- agm:issue-claim {"bot":"rival"} -->'}]
        claim = agm.current_claim({"comments": comments})
        self.assertEqual(claim["bot"], "holder")
        self.assertTrue(claim["stale"])

    def test_claim_rereads_comments_and_loser_releases_its_claim_with_exit_3(self):
        self.issue(425)
        os.environ["GH_INJECT_COMPETITOR"] = "race-winner"
        code, _out, err = self.run_cli("issue", "claim", "425")
        self.assertEqual(code, 3, err)
        self.assertEqual(json.loads(err)["claimed_by"], "race-winner")
        calls = self.calls()
        self.assertGreaterEqual(sum(call[0] == "api" for call in calls), 2, "認領前後都要讀留言")
        bodies = [call[call.index("--body") + 1] for call in calls if call[:2] == ["issue", "comment"]]
        self.assertEqual(len(bodies), 2, "輸家要追加交回標記")
        self.assertIn("agm:issue-release", bodies[-1])
        self.assertIn('"claim_id"', bodies[-1])
        issue = json.loads((self.state / "issue-425.json").read_text())
        self.assertEqual(agm.current_claim(issue)["bot"], "race-winner", "輸家的交回不可清掉勝者")

    def test_claim_readback_failure_never_reports_success(self):
        self.issue(425)
        os.environ["GH_FAIL"] = "api_after_comment"
        code, _out, err = self.run_cli("issue", "claim", "425")
        self.assertNotEqual(code, 0, err)
        bodies = [call[call.index("--body") + 1] for call in self.calls() if call[:2] == ["issue", "comment"]]
        self.assertEqual(len(bodies), 2, "回讀失敗後要用 nonce 追加補償交回標記")
        self.assertIn("agm:issue-release", bodies[-1])

    def test_claim_taken_by_another_bot_exits_3_and_names_it(self):
        self.issue(413, labels=["wip"], comments=[self.claim_comment("kd61te", age_secs=600, child="life")])
        code, out, err = self.run_cli("issue", "claim", "413")
        self.assertEqual(code, 3, out)
        e = json.loads(err)
        self.assertEqual(e["error"], "issue_claimed")
        self.assertEqual(e["claimed_by"], "kd61te")
        self.assertIn("kd61te", e["message"])
        self.assertIn("life", e["message"])
        self.assertFalse([c for c in self.calls() if c[:2] in (["issue", "comment"], ["issue", "edit"])],
                         "被別人認領時什麼都不能寫")

    def _hint_daemon(self, extra_routes: dict | None = None):
        """#1330：撞題提示要 runtime.json 指到一顆假 daemon（這個類別的 setUp 把 AGM_RUNTIME_DIR 指向不存在的路徑）。"""
        FakeDaemon.routes = {"GET /api/session": (200, {"token": TOKEN}), **(extra_routes or {})}
        FakeDaemon.seen = []
        FakeDaemon.drop = set()
        server = FakeServer(("127.0.0.1", 0), FakeDaemon)
        threading.Thread(target=server.serve_forever, daemon=True).start()
        self.addCleanup(server.server_close)
        self.addCleanup(server.shutdown)
        rt = Path(self.dir.name) / "hint-runtime"
        rt.mkdir()
        (rt / "runtime.json").write_text(json.dumps({"daemon_url": f"http://127.0.0.1:{server.server_address[1]}", "manager_bot_id": "bot-agm"}), encoding="utf-8")
        os.environ["AGM_RUNTIME_DIR"] = str(rt)
        return server

    def _claim_spools(self, bot_id="remote-bot"):
        root = self.home / ".config" / "agents-manager"
        if os.environ.get("AM_INSTANCE"):
            root /= Path("instances") / os.environ["AM_INSTANCE"]
        return list((root / "bots" / bot_id / "hook-spool.d").glob("*.json"))

    def test_a_successful_claim_asks_the_collision_check_with_the_claim_facts(self):
        self._hint_daemon({"POST /api/judge/collision-check": (202, {"queued": True})})
        self.issue(1330, title="撞題提示要接上認領")
        code, out, err = self.run_cli("issue", "claim", "1330", "--bot", "newbie", "--child", "newbie", "--branch", "fix/newbie-g1330")
        self.assertEqual(code, 0, err)
        self.assertTrue(json.loads(out)["claimed"])
        hits = [c for c in FakeDaemon.seen if c["path"] == "/api/judge/collision-check"]
        self.assertEqual(len(hits), 1, FakeDaemon.seen)
        self.assertEqual(hits[0]["method"], "POST")
        body = dict(hits[0]["body"])
        self.assertRegex(body.pop("claim_id"), r"^[0-9a-f]{32}$", "帶這次認領的穩定 ID")
        self.assertEqual(body, {"issue": 1330, "title": "撞題提示要接上認領", "child": "newbie", "branch": "fix/newbie-g1330"})
        self.assertEqual(self._claim_spools(), [], "202 已確認收件，不再寫一份 spool")

    def test_a_claim_with_a_child_bot_id_sends_it_to_the_collision_check_and_the_spool(self):
        self._hint_daemon({"POST /api/judge/collision-check": (202, {"queued": True})})
        self.issue(1331, title="child 用 ID 認")
        code, out, err = self.run_cli("issue", "claim", "1331", "--bot", "newbie", "--child", "newbie", "--child-bot-id", "01CHILDBOTID")
        self.assertEqual(code, 0, err)
        hits = [c for c in FakeDaemon.seen if c["path"] == "/api/judge/collision-check"]
        self.assertEqual(hits[0]["body"]["child_bot_id"], "01CHILDBOTID")
        self.assertRegex(hits[0]["body"]["claim_id"], r"^[0-9a-f]{32}$")

        os.environ["AM_BOT_ID"] = "remote-bot"
        os.environ["AM_KIND"] = "codex"
        os.environ["AM_DATA_DIR"] = str(Path(self.dir.name) / "spool-data")
        FakeDaemon.drop = {"/api/judge/collision-check"}
        self.issue(1338, title="child 用 ID 認（spool）")
        code, out, err = self.run_cli("issue", "claim", "1338", "--bot", "newbie", "--child", "newbie", "--child-bot-id", "01CHILDBOTID")
        self.assertEqual(code, 0, err)
        spools = list((Path(self.dir.name) / "spool-data" / "bots" / "remote-bot" / "hook-spool.d").glob("*.json"))
        self.assertEqual(len(spools), 1)
        payload = json.loads(spools[0].read_text(encoding="utf-8"))["payload"]
        self.assertEqual(payload["child_bot_id"], "01CHILDBOTID")
        self.assertRegex(payload["claim_id"], r"^[0-9a-f]{32}$")

    def test_a_failing_collision_check_never_changes_the_claim_result(self):
        self._hint_daemon()
        os.environ["AM_BOT_ID"] = "remote-bot"
        os.environ["AM_KIND"] = "codex"
        for mode in ("404", "dropped"):
            FakeDaemon.seen = []
            FakeDaemon.drop = {"/api/judge/collision-check"} if mode == "dropped" else set()
            self.issue(1331, title="撞題失敗不影響認領")
            code, out, err = self.run_cli("issue", "claim", "1331", "--bot", "newbie", "--child", "newbie")
            self.assertEqual(code, 0, f"{mode}: {err}")
            self.assertTrue(json.loads(out)["claimed"], mode)
            self.assertTrue(any(c["path"] == "/api/judge/collision-check" for c in FakeDaemon.seen), mode)
            self.assertEqual(len(self._claim_spools()), 1 if mode == "dropped" else 0, mode)
            if mode == "404":
                self.assertIn("404", err, "4xx 要留下診斷，不能靜默略過")
            FakeDaemon.drop = set()

    def test_a_claim_spools_when_runtime_exists_but_connection_is_refused(self):
        server = self._hint_daemon()
        server.shutdown()
        server.server_close()
        os.environ["AM_BOT_ID"] = "remote-bot"
        os.environ["AM_KIND"] = "codex"
        self.issue(1334, title="runtime 存在但 daemon 未啟動")

        code, out, err = self.run_cli("issue", "claim", "1334", "--bot", "newbie", "--child", "newbie")

        self.assertEqual(code, 0, err)
        self.assertTrue(json.loads(out)["claimed"])
        self.assertEqual(len(self._claim_spools()), 1, "連線拒絕時將撞題提示排進 hook spool")

    def test_a_claim_spools_when_collision_check_returns_server_error(self):
        self._hint_daemon({"POST /api/judge/collision-check": (503, {"error": "unavailable"})})
        os.environ["AM_BOT_ID"] = "remote-bot"
        os.environ["AM_KIND"] = "codex"
        self.issue(1335, title="daemon 正在更新")

        code, out, err = self.run_cli("issue", "claim", "1335", "--bot", "newbie", "--child", "newbie")

        self.assertEqual(code, 0, err)
        self.assertTrue(json.loads(out)["claimed"])
        self.assertEqual(len(self._claim_spools()), 1, "5xx 時保留一份 hook spool")

    def test_a_claim_does_not_spool_on_forbidden_collision_check_but_reports_it(self):
        self._hint_daemon({"POST /api/judge/collision-check": (403, {"error": "forbidden", "reason": "bot_proof_mismatch"})})
        os.environ["AM_BOT_ID"] = "remote-bot"
        os.environ["AM_KIND"] = "codex"
        self.issue(1336, title="驗證失敗不要反覆排隊")

        code, out, err = self.run_cli("issue", "claim", "1336", "--bot", "newbie", "--child", "newbie")

        self.assertEqual(code, 0, err)
        self.assertTrue(json.loads(out)["claimed"])
        self.assertEqual(self._claim_spools(), [], "403 不應重複排隊")
        self.assertIn("403", err)
        self.assertIn("bot_proof_mismatch", err)

    def test_a_claim_spools_when_collision_check_times_out(self):
        self._hint_daemon()
        os.environ["AM_BOT_ID"] = "remote-bot"
        os.environ["AM_KIND"] = "codex"
        self.issue(1337, title="撞題檢查逾時")

        with patch.object(agm.Client, "post", side_effect=agm.AgmError("timeout", "simulated timeout", 5)):
            code, out, err = self.run_cli("issue", "claim", "1337", "--bot", "newbie", "--child", "newbie")

        self.assertEqual(code, 0, err)
        self.assertTrue(json.loads(out)["claimed"])
        self.assertEqual(len(self._claim_spools()), 1, "逾時之後排一份有穩定候選 key 的 spool")

    def test_a_claim_without_runtime_uses_injected_data_dir_for_collision_spool(self):
        os.environ["AM_BOT_ID"] = "remote-bot"
        os.environ["AM_KIND"] = "codex"
        data_dir = Path(self.dir.name) / "custom-daemon-data"
        os.environ["AM_DATA_DIR"] = str(data_dir)
        self.issue(1332, title="遠端認領要送進撞題檢查")

        code, out, err = self.run_cli("issue", "claim", "1332", "--bot", "newbie", "--child", "newbie", "--branch", "fix/remote-g1332")

        self.assertEqual(code, 0, err)
        self.assertTrue(json.loads(out)["claimed"])
        spool_dir = data_dir / "bots" / "remote-bot" / "hook-spool.d"
        spools = list(spool_dir.glob("*.json"))
        self.assertEqual(len(spools), 1, "沒有 runtime.json 時要以一則 hook spool 交給 daemon")
        event = json.loads(spools[0].read_text(encoding="utf-8"))
        self.assertEqual(event["bot_id"], "remote-bot")
        self.assertEqual(event["provider"], "codex")
        payload = dict(event["payload"])
        self.assertRegex(payload.pop("claim_id"), r"^[0-9a-f]{32}$", "帶這次認領的穩定 ID")
        self.assertEqual(payload, {
            "hook_event_name": "AmClaimCollisionCheck",
            "issue": 1332,
            "title": "遠端認領要送進撞題檢查",
            "child": "newbie",
            "branch": "fix/remote-g1332",
        })
        self.assertIsInstance(event["received_at"], str)

    def test_a_remote_claim_without_data_dir_uses_the_instance_spool_root(self):
        os.environ["AM_BOT_ID"] = "remote-bot"
        os.environ["AM_KIND"] = "codex"
        os.environ["AM_INSTANCE"] = "custom-instance"
        self.issue(1333, title="隔離實例遠端認領")

        code, out, err = self.run_cli("issue", "claim", "1333", "--bot", "newbie", "--child", "newbie")

        self.assertEqual(code, 0, err)
        self.assertTrue(json.loads(out)["claimed"])
        spool_dir = (self.home / ".config" / "agents-manager" / "instances" / "custom-instance" /
                     "bots" / "remote-bot" / "hook-spool.d")
        self.assertEqual(len(list(spool_dir.glob("*.json"))), 1, "remote instance root must match daemon spool scan")

    def test_a_remote_claim_follows_the_remote_daemon_server_data_dir(self):
        custom = Path(self.dir.name) / "remote-custom-data"
        cfg = self.home / ".config" / "agents-manager"
        cfg.mkdir(parents=True, exist_ok=True)
        (cfg / "config.toml").write_text(f'[server]\ndata_dir = "{custom}"  # 遠端 daemon 的資料目錄\n', encoding="utf-8")
        os.environ.pop("AM_DATA_DIR", None)
        os.environ["AM_BOT_ID"] = "remote-bot"
        os.environ["AM_KIND"] = "codex"
        self.issue(1346, title="遠端 daemon 自訂資料目錄")

        code, out, err = self.run_cli("issue", "claim", "1346", "--bot", "newbie", "--child", "newbie")

        self.assertEqual(code, 0, err)
        self.assertEqual(len(list((custom / "bots" / "remote-bot" / "hook-spool.d").glob("*.json"))), 1, "spool 要寫進遠端 daemon 的資料目錄")
        self.assertEqual(list((self.home / ".config" / "agents-manager" / "bots").glob("*/hook-spool.d/*.json")), [], "不該寫到家目錄預設路徑")

    def test_a_remote_claim_resolves_a_relative_server_data_dir_beside_the_config(self):
        cfg = self.home / ".config" / "agents-manager"
        cfg.mkdir(parents=True, exist_ok=True)
        (cfg / "config.toml").write_text('[server]\ndata_dir = "rel-data"\n', encoding="utf-8")
        os.environ.pop("AM_DATA_DIR", None)
        os.environ["AM_BOT_ID"] = "remote-bot"
        os.environ["AM_KIND"] = "codex"
        self.issue(1347, title="相對資料目錄")

        code, out, err = self.run_cli("issue", "claim", "1347", "--bot", "newbie", "--child", "newbie")

        self.assertEqual(code, 0, err)
        self.assertEqual(len(list((cfg / "rel-data" / "bots" / "remote-bot" / "hook-spool.d").glob("*.json"))), 1, "相對路徑接在設定檔所在目錄後面")

    def test_a_claim_with_no_activity_for_over_24h_can_be_taken_over(self):
        old = _iso(-30 * 3600)
        self.issue(413, labels=["wip"], comments=[self.claim_comment("kd61te", age_secs=30 * 3600)], updated=old)
        code, out, err = self.run_cli("issue", "claim", "413", "--child", "i413")
        self.assertEqual(code, 0, err)
        got = json.loads(out)
        self.assertEqual(got["took_over_stale_claim_from"], "kd61te")
        body = [c for c in self.calls() if c[:2] == ["issue", "comment"]][0][-1]
        self.assertIn("超過 24 小時沒動靜", body)

    def test_stale_claim_without_wip_label_can_still_be_taken_over(self):
        old = _iso(-30 * 3600)
        self.issue(413, comments=[self.claim_comment("kd61te", age_secs=30 * 3600)], updated=old)

        code, out, err = self.run_cli("issue", "claim", "413")

        self.assertEqual(code, 0, err)
        self.assertEqual(json.loads(out)["took_over_stale_claim_from"], "kd61te")
        self.assertEqual(agm.current_claim(json.loads((self.state / "issue-413.json").read_text()))["bot"], "vvyyg1")

    def test_a_stale_claim_with_recent_activity_is_still_held(self):
        self.issue(413, labels=["wip"], comments=[
            self.claim_comment("kd61te", age_secs=72 * 3600),
            self.progress_comment("kd61te", age_secs=3600),
        ], updated=_iso(-3600))
        code, _out, err = self.run_cli("issue", "claim", "413")
        self.assertEqual(code, 3, err)
        self.assertEqual(json.loads(err)["claimed_by"], "kd61te")
        self.assertIn("對方已 1 小時沒 touch；超過 24 小時才能接手", json.loads(err)["message"])

    def test_issue_updated_at_or_other_comments_do_not_refresh_stale(self):
        self.issue(413, labels=["wip"], comments=[
            self.claim_comment("kd61te", age_secs=72 * 3600),
            {"createdAt": _iso(-600), "body": "接手說明：我來做這張票"},
            self.progress_comment("other-bot", age_secs=300),
        ], updated=_iso(-10))
        code, out, err = self.run_cli("issue", "claim", "413")
        self.assertEqual(code, 0, err)
        got = json.loads(out)
        self.assertEqual(got["took_over_stale_claim_from"], "kd61te")

    def test_touch_updates_progress_comment_via_patch_or_creates_new(self):
        self.issue(500, labels=["wip"], comments=[self.claim_comment("vvyyg1", age_secs=3600, claim_id="c-500")])
        code, out, err = self.run_cli("issue", "touch", "500")
        self.assertEqual(code, 0, err)
        got = json.loads(out)
        self.assertTrue(got["touched"])
        self.assertFalse(got["patched"])

        code2, out2, err2 = self.run_cli("issue", "touch", "500")
        self.assertEqual(code2, 0, err2)
        got2 = json.loads(out2)
        self.assertTrue(got2["touched"])
        self.assertTrue(got2["patched"])

    def test_touch_by_other_bot_or_on_unclaimed_issue_is_rejected(self):
        self.issue(501, labels=["wip"], comments=[self.claim_comment("kd61te", age_secs=3600)])
        code, _out, err = self.run_cli("issue", "touch", "501")
        self.assertEqual(code, 3, err)
        self.assertEqual(json.loads(err)["claimed_by"], "kd61te")

        self.issue(502)
        code2, _out2, err2 = self.run_cli("issue", "touch", "502")
        self.assertEqual(code2, 2, err2)
        self.assertEqual(json.loads(err2)["error"], "issue_not_claimed")

    def test_reclaiming_my_own_issue_does_not_comment_twice(self):
        self.issue(425, labels=["wip"], comments=[self.claim_comment("vvyyg1", age_secs=300)])
        got = json.loads(self.run_cli("issue", "claim", "425")[1])
        self.assertTrue(got["already"])
        self.assertFalse([c for c in self.calls() if c[:2] == ["issue", "comment"]], "重跑不洗版")

    def test_same_bot_cannot_hand_one_issue_to_a_second_child(self):
        self.issue(425, labels=["wip"], comments=[self.claim_comment("vvyyg1", age_secs=300, child="child-a", worktree="/w/a", branch="fix/a")])
        code, out, err = self.run_cli("issue", "claim", "425", "--child", "child-b", "--worktree", "/w/b", "--branch", "fix/b")
        self.assertEqual(code, 3, err)
        e = json.loads(err)
        self.assertEqual(e["error"], "issue_claimed")
        self.assertEqual(e["claimed_by"], "vvyyg1")
        self.assertIn("child-a", e["message"])
        self.assertFalse([c for c in self.calls() if c[:2] in (["issue", "comment"], ["issue", "edit"])], "第二個 child 不能再寫一筆認領")

    def test_same_child_reclaim_stays_idempotent(self):
        self.issue(425, labels=["wip"], comments=[self.claim_comment("vvyyg1", age_secs=300, child="child-a")])
        got = json.loads(self.run_cli("issue", "claim", "425", "--child", "child-a")[1])
        self.assertTrue(got["already"])

    def test_reclaiming_my_own_issue_puts_a_missing_label_back(self):
        self.issue(425, comments=[self.claim_comment("vvyyg1", age_secs=300)])
        self.assertTrue(json.loads(self.run_cli("issue", "claim", "425")[1])["already"])
        self.assertEqual([c[-2:] for c in self.calls() if c[:2] == ["issue", "edit"]], [["--add-label", "wip"]])

    def test_reclaiming_my_own_issue_creates_a_wip_label_the_repo_does_not_have(self):
        os.environ["GH_MISSING_LABEL"] = "1"
        self.issue(425, comments=[self.claim_comment("vvyyg1", age_secs=300)])
        code, out, err = self.run_cli("issue", "claim", "425")
        self.assertEqual(code, 0, err)
        self.assertTrue(json.loads(out)["already"])

    def test_a_competitors_claim_on_an_unlabelled_issue_reports_the_conflict_not_a_gh_error(self):
        os.environ["GH_MISSING_LABEL"] = "1"
        self.issue(425, comments=[self.claim_comment("kd61te", age_secs=300)])
        code, _out, err = self.run_cli("issue", "claim", "425")
        self.assertEqual(code, 3, err)
        self.assertEqual(json.loads(err)["error"], "issue_claimed")

    def test_a_released_issue_is_free_again(self):
        self.issue(425, comments=[self.claim_comment("kd61te", age_secs=7200),
                                  self.release_comment("kd61te", age_secs=3600)])
        code, out, err = self.run_cli("issue", "claim", "425")
        self.assertEqual(code, 0, err)
        self.assertFalse(json.loads(out)["already"])

    def test_release_removes_the_label_and_leaves_a_marker(self):
        self.issue(425, labels=["wip"], comments=[self.claim_comment("vvyyg1", age_secs=300)])
        code, out, err = self.run_cli("issue", "release", "425")
        self.assertEqual(code, 0, err)
        self.assertTrue(json.loads(out)["released"])
        body = [c for c in self.calls() if c[:2] == ["issue", "comment"]][0][-1]
        self.assertIn("agm:issue-release", body)
        self.assertIn('"claim_id"', body)
        self.assertEqual([c[-2:] for c in self.calls() if c[:2] == ["issue", "edit"]], [["--remove-label", "wip"]])

    def test_release_reconciles_wip_when_a_new_claim_lands_during_label_removal(self):
        self.issue(425, labels=["wip"], comments=[self.claim_comment("vvyyg1", age_secs=300)])
        os.environ["GH_INJECT_NEW_CLAIM_ON_REMOVE"] = "race-winner"

        code, out, err = self.run_cli("issue", "release", "425")

        self.assertEqual(code, 0, err)
        self.assertTrue(json.loads(out)["released"])
        issue = json.loads((self.state / "issue-425.json").read_text())
        self.assertEqual(agm.current_claim(issue)["bot"], "race-winner")
        self.assertIn("wip", [label["name"] for label in issue["labels"]], "release must not remove the winner's label")

    def test_claim_does_not_report_success_if_released_before_its_label_write(self):
        self.issue(425)
        os.environ["GH_INJECT_RELEASE_ON_ADD"] = "1"

        code, _out, err = self.run_cli("issue", "claim", "425")

        self.assertEqual(code, 3, err)
        self.assertEqual(json.loads(err)["error"], "issue_claim_lost")
        issue = json.loads((self.state / "issue-425.json").read_text())
        self.assertIsNone(agm.current_claim(issue))
        self.assertNotIn("wip", [label["name"] for label in issue["labels"]], "a released marker must not leave a stale label")

    def test_release_does_not_take_someone_elses_issue_off(self):
        self.issue(413, labels=["wip"], comments=[self.claim_comment("kd61te", age_secs=600)])
        code, _out, err = self.run_cli("issue", "release", "413")
        self.assertEqual(code, 3)
        self.assertEqual(json.loads(err)["claimed_by"], "kd61te")
        self.assertFalse([c for c in self.calls() if c[:2] == ["issue", "edit"]], "別人的票不准把 label 拿掉")

    def test_the_holder_can_release_even_when_a_scope_flag_differs(self):
        """交回不看範圍：`--child`／`--worktree`／`--branch` 是 claim 才有意義的欄位。自己握著的票，
        帶了一個跟認領時不同的範圍去交回，不能被擋成「已經由自己認領，不要再派第二顆」（那會逼人等 24 小時）。"""
        self.issue(425, labels=["wip"], comments=[self.claim_comment("vvyyg1", age_secs=300, child="child-a", worktree="/w/a", branch="fix/a")])
        code, out, err = self.run_cli("issue", "release", "425", "--child", "child-b", "--worktree", "/w/b")
        self.assertEqual(code, 0, err)
        self.assertTrue(json.loads(out)["released"])
        self.assertIsNone(agm.current_claim(json.loads((self.state / "issue-425.json").read_text())))

    def test_release_on_an_unclaimed_issue_is_a_no_op(self):
        self.issue(425)
        got = json.loads(self.run_cli("issue", "release", "425")[1])
        self.assertTrue(got["already"])
        self.assertFalse([c for c in self.calls() if c[:2] in (["issue", "comment"], ["issue", "edit"])])

    def test_a_label_that_already_exists_does_not_fail_the_claim(self):
        os.environ["GH_NO_LABEL"] = "1"
        self.issue(425)
        code, _out, err = self.run_cli("issue", "claim", "425")
        self.assertEqual(code, 0, err)

    def test_a_broken_claim_marker_with_wip_fails_closed_until_released(self):
        self.issue(425, labels=["wip"], comments=[{"createdAt": _iso(-600), "body": "派給 x\n<!-- agm:issue-claim {oops -->"}])
        code, out, err = self.run_cli("issue", "claim", "425")
        self.assertEqual(code, 3, out)
        self.assertEqual(json.loads(err)["error"], "issue_claim_state_unknown")
        self.assertFalse([c for c in self.calls() if c[:2] in (["issue", "comment"], ["issue", "edit"])],
                         "marker 壞掉但 wip 還在時不能再派一顆")

    def test_gh_failure_is_reported_and_nothing_is_written(self):
        os.environ["GH_FAIL"] = "issue view"
        self.issue(425)
        code, _out, err = self.run_cli("issue", "claim", "425")
        self.assertEqual(code, 1)
        self.assertEqual(json.loads(err)["error"], "gh_failed")
        self.assertFalse([c for c in self.calls() if c[:2] == ["issue", "comment"]])

    def test_without_a_bot_identity_it_refuses_before_talking_to_gh(self):
        os.environ.pop("AM_AGENT_NAME", None)
        os.environ.pop("AM_BOT_ID", None)
        self.issue(425)
        code, _out, err = self.run_cli("issue", "claim", "425")
        self.assertEqual(code, 2)
        self.assertEqual(json.loads(err)["error"], "no_identity")
        self.assertFalse(self.calls(), "認不出自己就不要打 gh")

    def test_explicit_bot_flag_wins_over_the_pane_environment(self):
        self.issue(425)
        got = json.loads(self.run_cli("issue", "claim", "425", "--bot", "kd61te")[1])
        self.assertEqual(got["bot"], "kd61te")

    def test_a_closed_issue_is_not_claimed(self):
        self.issue(406)
        self.close(406)
        code, _out, err = self.run_cli("issue", "claim", "406")
        self.assertEqual(code, 2)
        self.assertEqual(json.loads(err)["error"], "issue_closed")
        self.assertFalse([c for c in self.calls() if c[:2] in (["issue", "comment"], ["issue", "edit"])],
                         "關掉的票不貼 label、不留言")

    def test_release_still_works_on_a_closed_issue(self):
        self.issue(406, labels=["wip"], comments=[self.claim_comment("vvyyg1", age_secs=300)])
        self.close(406)
        code, out, err = self.run_cli("issue", "release", "406")
        self.assertEqual(code, 0, err)
        self.assertTrue(json.loads(out)["released"])
        self.assertEqual([c[-2:] for c in self.calls() if c[:2] == ["issue", "edit"]], [["--remove-label", "wip"]])

    def test_a_quoted_marker_in_a_reply_is_not_a_claim_or_a_release(self):
        """GitHub 的「引用回覆」會把原留言的原始 markdown（含 HTML 註解）貼進新留言。引用別人的交回標記不能把那顆的認領清掉，
        引用認領標記也不能自己變成一筆認領。只有『標記自己一行』的留言才算（agm 自己寫的就是這個形狀）。"""
        quoted_release = {"createdAt": _iso(-100), "body": "> 交回。\n>\n> <!-- agm:issue-release {\"bot\":\"kd61te\"} -->\n\n我覺得還沒做完"}
        self.issue(413, labels=["wip"], comments=[self.claim_comment("kd61te", age_secs=600), quoted_release])
        code, _out, err = self.run_cli("issue", "claim", "413")
        self.assertEqual(code, 3, "引用的交回標記不算交回：kd61te 還按著")
        self.assertEqual(json.loads(err)["claimed_by"], "kd61te")

        quoted_claim = {"createdAt": _iso(-100), "body": "> <!-- agm:issue-claim {\"bot\":\"ghost\"} -->\n這個我來吧"}
        self.issue(414, comments=[quoted_claim])
        self.assertEqual(self.run_cli("issue", "claim", "414")[0], 0, "引用的認領標記不算認領")

        inline = {"createdAt": _iso(-100), "body": "文字 <!-- agm:issue-claim {\"bot\":\"ghost\"} --> 還有文字"}
        self.issue(415, comments=[inline])
        self.assertEqual(self.run_cli("issue", "claim", "415")[0], 0, "夾在句子中間的也不算")

    def test_a_label_only_release_cannot_erase_a_claim_that_lands_in_between(self):
        """票上有 wip 但沒有任何認領留言（上次交回只拿掉了一半、或人手貼的）：release 的標記沒有 claim_id 時，
        是『交回當下有效的任何一筆』——在它讀完留言、寫入之前搶進來的別人的新認領，就被它悄悄清掉了。"""
        self.issue(425, labels=["wip"])
        os.environ["GH_INJECT_COMPETITOR"] = "race-winner"
        code, _out, err = self.run_cli("issue", "release", "425")
        self.assertEqual(code, 0, err)
        issue = json.loads((self.state / "issue-425.json").read_text())
        claim = agm.current_claim(issue)
        self.assertIsNotNone(claim, "別人剛搶到的認領被這次的 label-only release 清掉了")
        self.assertEqual(claim["bot"], "race-winner")

    def test_rate_limits_are_told_apart_from_a_plain_failure(self):
        """限流不是『沒人認領』：呼叫端要等一等再試，不能當成可以直接派工。種類獨立、標 retryable。"""
        self.issue(425)
        for msg in ("gh: API rate limit exceeded for user ID 1", "HTTP 403: You have exceeded a secondary rate limit", "HTTP 429: Too Many Requests"):
            os.environ["GH_FAIL"] = "issue view"
            os.environ["GH_FAIL_MSG"] = msg
            code, _out, err = self.run_cli("issue", "claim", "425")
            e = json.loads(err)
            self.assertEqual((code, e["error"], e.get("retryable")), (1, "gh_rate_limited", True), msg)
            self.assertIn("不是", e["message"])
        os.environ["GH_FAIL_MSG"] = "gh: could not resolve host"
        self.assertEqual(json.loads(self.run_cli("issue", "claim", "425")[2])["error"], "gh_failed")
        self.assertFalse([c for c in self.calls() if c[:2] == ["issue", "comment"]])

    def test_a_failed_label_after_winning_leaves_a_claim_that_a_retry_completes(self):
        self.issue(425)
        os.environ["GH_FAIL"] = "issue edit"
        code, _out, err = self.run_cli("issue", "claim", "425")
        self.assertEqual((code, json.loads(err)["error"]), (1, "gh_failed"))
        os.environ.pop("GH_FAIL")
        got = json.loads(self.run_cli("issue", "claim", "425")[1])
        self.assertTrue(got["already"], "重跑不再留第二則留言")
        self.assertEqual(sum(c[:2] == ["issue", "comment"] for c in self.calls()), 1)
        self.assertEqual([c[-2:] for c in self.calls() if c[:2] == ["issue", "edit"]][-1], ["--add-label", "wip"])

    def test_a_failed_label_removal_after_release_is_cleaned_up_by_a_retry(self):
        self.issue(425, labels=["wip"], comments=[self.claim_comment("vvyyg1", age_secs=300)])
        os.environ["GH_FAIL"] = "issue edit"
        self.assertEqual(self.run_cli("issue", "release", "425")[0], 1)
        os.environ.pop("GH_FAIL")
        got = json.loads(self.run_cli("issue", "release", "425")[1])
        self.assertTrue(got["released"])
        self.assertEqual([c[-2:] for c in self.calls() if c[:2] == ["issue", "edit"]][-1], ["--remove-label", "wip"])

    def test_hand_mangled_markers_never_crash_or_hand_over_the_claim(self):
        """人手改壞的標記：欄位型別亂掉、claim_id 是物件、時間不是時間。不能丟例外，也不能因此讓別人搶走活的認領。"""
        weird = [
            {"createdAt": _iso(-600), "body": '<!-- agm:issue-claim {"bot": ["a"], "claim_id": {"x": 1}, "observed_updated_at": 5} -->'},
            {"createdAt": _iso(-500), "body": '<!-- agm:issue-release {"claim_id": [1, 2]} -->'},
            {"createdAt": "not a time", "body": '<!-- agm:issue-release {"bot":"kd61te"} -->'},
            {"createdAt": _iso(-400), "body": '<!-- agm:issue-claim [1,2,3] -->'},
        ]
        self.issue(413, labels=["wip"], comments=[self.claim_comment("kd61te", age_secs=900)] + weird)
        code, _out, err = self.run_cli("issue", "claim", "413")
        self.assertEqual(code, 3, err)
        self.assertEqual(json.loads(err)["claimed_by"], "kd61te")

    def test_claim_never_touches_the_daemon_runtime(self):
        self.issue(425)
        self.assertEqual(self.run_cli("issue", "claim", "425")[0], 0)

class AckPathTest(unittest.TestCase):
    """`agm ack <id>` 的 id 是一段路徑：不能讓 `/`、`?`、`#`、`..` 改變它打到哪一個端點。"""

    class Stub:
        def __init__(self):
            self.paths = []

        def post(self, path, body=None):
            self.paths.append(path)
            return {}

    def ack(self, event_id):
        stub = self.Stub()
        agm.cmd_ack(stub, {}, type("Args", (), {"event_id": event_id})())
        return stub.paths[0]

    def test_an_event_id_with_path_characters_stays_one_path_segment(self):
        for evil in ["a/b", "../../health", "a?x=1", "a#frag", "a b", "%2e%2e"]:
            path = self.ack(evil)
            self.assertTrue(path.startswith("/api/supervisor/inbox/") and path.endswith("/ack"), path)
            middle = path[len("/api/supervisor/inbox/") : -len("/ack")]
            self.assertNotIn("/", middle, f"{evil!r} 變成了好幾段：{path}")
            self.assertNotIn("?", middle)
            self.assertNotIn("#", middle)
            self.assertEqual(urllib.parse.unquote(middle), evil, "解回來還是原本那串")

    def test_a_real_ulid_is_unchanged(self):
        self.assertEqual(self.ack("01M3YJ0S4V0Y9004VFV0YJ386C"), "/api/supervisor/inbox/01M3YJ0S4V0Y9004VFV0YJ386C/ack")

class CliHardeningTest(CliCase):
    """審查補的：錯誤輸出的形狀、參數驗證、逾時、非 JSON 回應、Python 3.9 相容。"""

    def test_usage_errors_are_json_on_stderr_not_argparse_prose(self):
        for argv in (("messages",), ("assign",), ("nope-command",), ("messages", "b1", "--limit", "abc")):
            code, out, err = self.run_cli(*argv)
            self.assertEqual(code, 2, argv)
            self.assertEqual(out, "", argv)
            body = json.loads(err)
            self.assertEqual(body["error"], "bad_args", (argv, err))
            self.assertIn("message", body)

    def test_the_timeout_flag_must_be_a_sane_positive_number(self):
        for bad in ("0", "-5", "nan", "inf", "99999", "abc"):
            code, out, err = self.run_cli("--timeout", bad, "health")
            self.assertEqual(code, 2, bad)
            self.assertEqual(json.loads(err)["error"], "bad_args", bad)
        FakeDaemon.routes["GET /api/supervisor/health"] = (200, {"ok": True})
        self.assertEqual(self.ok("--timeout", "5", "health"), {"ok": True, "quota_estimate": "quota estimate: unknown (http_error)"})

    def test_limit_flags_reject_non_positive_and_absurd_values(self):
        for argv in (("messages", "b1", "--limit", "0"), ("messages", "b1", "--limit", "-1"),
                     ("messages", "b1", "--limit", "100000"), ("search", "x", "--limit", "0")):
            code, _out, err = self.run_cli(*argv)
            self.assertEqual(code, 2, argv)
            self.assertEqual(json.loads(err)["error"], "bad_args", argv)
        self.assertEqual(FakeDaemon.seen, [], "參數錯誤不能打到 daemon")

    def test_seconds_and_issue_numbers_must_be_positive_integers(self):
        for argv in (
            ("approval", "request", "--requester", "b", "--purpose", "rebuild", "--scope", "x", "--expires-in", "0"),
            ("approval", "request", "--requester", "b", "--purpose", "rebuild", "--scope", "x", "--expires-in", "-60"),
            ("approval", "decide", "ap-1", "--decision", "approve", "--expires-in", "0"),
            ("lease", "acquire", "rebuild", "--approval", "a1", "--ttl", "0"),
            ("lease", "acquire", "rebuild", "--approval", "a1", "--ttl", "-5"),
            ("lease", "renew", "rebuild", "--fence", "3", "--ttl", "abc"),
            ("issue", "claim", "0"),
        ):
            code, out, err = self.run_cli(*argv)
            self.assertEqual((code, out), (2, ""), argv)
            self.assertEqual(json.loads(err)["error"], "bad_args", argv)
        self.assertEqual([r for r in FakeDaemon.seen if r["path"] != "/api/session"], [], "參數錯誤不能打到 daemon")

    def test_a_lease_ttl_above_the_cap_is_refused_not_silently_clamped(self):
        """`--ttl` 的說明寫「上限 3600」。daemon 會把超過的悄悄夾到 3600 然後回成功：呼叫端要 2 小時，拿到 1 小時、exit 0。
        跟 `--limit`／`--timeout` 一樣在解析階段拒絕，不打到 daemon。"""
        for ttl in ("3601", "7200", "999999999999"):
            code, out, err = self.run_cli("lease", "acquire", "rebuild", "--approval", "a1", "--ttl", ttl)
            self.assertEqual((code, out), (2, ""), ttl)
            self.assertEqual(json.loads(err)["error"], "bad_args", ttl)
        self.assertEqual([r for r in FakeDaemon.seen if r["path"] != "/api/session"], [], "超過上限不能打到 daemon")
        args = agm.build_parser().parse_args(["lease", "acquire", "rebuild", "--approval", "a1", "--ttl", "3600"])
        self.assertEqual(args.ttl, 3600)

    def test_ids_must_be_non_empty_single_line_values(self):
        for bad in ("", "  ", "a\nb", "a\x00b", "x" * 300):
            code, _out, err = self.run_cli("messages", bad)
            self.assertEqual(code, 2, repr(bad))
            self.assertEqual(json.loads(err)["error"], "bad_args", repr(bad))
        self.assertEqual(FakeDaemon.seen, [])

    def test_a_200_with_a_non_json_body_is_an_error_not_a_success(self):
        FakeDaemon.routes["GET /api/supervisor/health"] = (200, Raw("<html>some other service</html>"))
        code, out, err = self.run_cli("health")
        self.assertNotEqual(code, 0)
        self.assertEqual(out, "", "不能把別人的 HTML 當成功印出去")
        body = json.loads(err)
        self.assertEqual(body["error"], "bad_response")
        self.assertLess(len(err), 2000)

    def test_a_non_json_session_answer_is_never_used_as_the_token(self):
        for text in ("<html>nope</html>", "tok\nX-Evil: 1", "has space", ""):
            FakeDaemon.routes["GET /api/session"] = (200, Raw(text))
            FakeDaemon.routes["GET /api/supervisor/health"] = (200, {"ok": True})
            code, out, err = self.run_cli("health")
            self.assertNotEqual(code, 0, repr(text))
            self.assertEqual(json.loads(err)["error"], "no_token", repr(text))
            self.assertEqual(out, "")
            self.assertNotIn("X-Evil", err)
            self.assertFalse([r for r in FakeDaemon.seen if r["path"] == "/api/supervisor/health"], "沒有 token 就不能送出請求")
            FakeDaemon.seen.clear()

    def test_the_token_never_appears_in_error_output(self):
        FakeDaemon.routes["GET /api/supervisor/health"] = (500, {"error": "boom"})
        code, out, err = self.run_cli("health")
        self.assertNotEqual(code, 0)
        self.assertNotIn(TOKEN, err + out)

    def test_a_daemon_error_cannot_reflect_the_session_token_to_cli_output(self):
        from unittest.mock import patch

        service_token_file = Path(self.dir.name) / "service.token"
        service_token_file.write_text("service-secret-token-0123456789abcdef\n", encoding="utf-8")
        service_token_file.chmod(0o600)
        cases = (
            (TOKEN, {}),
            ("bot-secret-token-0123456789abcdef", {"AM_BOT_ID": "bot-agm", "AM_BOT_TOKEN": "bot-secret-token-0123456789abcdef"}),
            ("service-secret-token-0123456789abcdef", {
                "AM_SERVICE_ID": "daemon-swap", "AM_SERVICE_TOKEN_FILE": str(service_token_file),
            }),
        )
        for secret, env in cases:
            with self.subTest(auth=env or "ui"), patch.dict(os.environ, env):
                FakeDaemon.routes["GET /api/supervisor/health"] = (500, {
                    "error": "request_failed", "message": f"bad credential {secret}",
                    "details": {"echo": secret, "nested": [f"Bearer {secret}"]},
                })
                code, out, err = self.run_cli("health")
                self.assertNotEqual(code, 0)
                self.assertEqual(out, "")
                self.assertNotIn(secret, err, "daemon-controlled error detail must not echo the credential used for this request")

                FakeDaemon.routes["GET /api/supervisor/health"] = (200, {"debug": {"auth": secret}})
                code, out, err = self.run_cli("health")
                self.assertEqual(code, 0, err)
                self.assertNotIn(secret, out, "successful daemon responses must not reflect the credential either")
                self.assertIn("[redacted]", out)

    def test_a_huge_error_body_is_capped(self):
        FakeDaemon.routes["GET /api/supervisor/health"] = (502, Raw("x" * 200_000))
        code, _out, err = self.run_cli("health")
        self.assertNotEqual(code, 0)
        body = json.loads(err)
        self.assertEqual((body["error"], body["status"]), ("http_error", 502))
        self.assertLess(len(err), 5000, "daemon 前面擋了一頁 HTML 也不能整頁灌進輸出")

    def test_a_daemon_that_is_not_running_is_a_json_error_with_exit_6(self):
        with socket.socket() as s:
            s.bind(("127.0.0.1", 0))
            dead = s.getsockname()[1]
        self.write_runtime({"daemon_url": f"http://127.0.0.1:{dead}", "manager_bot_id": "bot-agm"})
        code, out, err = self.run_cli("health")
        self.assertEqual((code, out), (6, ""))
        self.assertEqual(json.loads(err)["error"], "connect_failed")

    def test_slow_server_side_operations_get_a_longer_default_timeout(self):
        from unittest import mock
        seen = []

        def fake_raw(self_, method, path, body, auth=True):
            seen.append((path, self_.timeout))
            return {}

        with mock.patch.object(agm.Client, "_raw", fake_raw):
            self.ok("release-triage", "publish")
            self.ok("--timeout", "7", "release-triage", "publish")
            self.ok("--timeout", "30", "release-triage", "publish")
            self.ok("health")
        self.assertEqual([t for _p, t in seen], [agm.SLOW_TIMEOUT, 7.0, 30.0, agm.DEFAULT_TIMEOUT, agm.DEFAULT_TIMEOUT], seen)

class PythonThreeNineTest(unittest.TestCase):
    """mac_builder 只有 Python 3.9：agm.py 不能用 3.10+ 的語法或 API（`match`、執行期的 `X | Y`、`pairwise`…）。"""

    SRC = Path(agm.__file__).read_text(encoding="utf-8")

    def test_it_parses_as_python_3_9(self):
        import ast
        ast.parse(self.SRC, filename="agm.py", feature_version=(3, 9))

    def test_no_runtime_union_syntax_or_3_10_apis(self):
        import ast
        tree = ast.parse(self.SRC)
        annotation_nodes: set = set()
        for node in ast.walk(tree):
            anns = []
            if isinstance(node, (ast.FunctionDef, ast.AsyncFunctionDef)):
                anns += [a.annotation for a in node.args.args + node.args.kwonlyargs + node.args.posonlyargs]
                anns += [node.args.vararg.annotation if node.args.vararg else None, node.args.kwarg.annotation if node.args.kwarg else None, node.returns]
            elif isinstance(node, ast.AnnAssign):
                anns.append(node.annotation)
            for a in anns:
                if a is not None:
                    annotation_nodes.update(id(n) for n in ast.walk(a))
        self.assertIn("from __future__ import annotations", self.SRC)
        types = {"str", "int", "float", "bool", "dict", "list", "tuple", "set", "bytes", "object", "type"}
        problems = []
        for node in ast.walk(tree):
            if isinstance(node, ast.BinOp) and isinstance(node.op, ast.BitOr) and id(node) not in annotation_nodes:
                for side in (node.left, node.right):
                    if (isinstance(side, ast.Constant) and side.value is None) or (isinstance(side, ast.Name) and side.id in types):
                        problems.append(f"第 {node.lineno} 行：執行期的 X | Y（3.10+）")
            if isinstance(node, ast.Attribute) and node.attr in {"pairwise", "bit_count", "UTC"}:
                problems.append(f"第 {node.lineno} 行：.{node.attr}（3.10+／3.11+）")
            if isinstance(node, ast.Call) and any(k.arg == "strict" for k in node.keywords) and getattr(node.func, "id", "") == "zip":
                problems.append(f"第 {node.lineno} 行：zip(strict=)（3.10+）")
            if isinstance(node, ast.Call) and any(k.arg in ("slots", "kw_only") for k in node.keywords) and "dataclass" in ast.dump(node.func):
                problems.append(f"第 {node.lineno} 行：dataclass(slots/kw_only)（3.10+）")
            if isinstance(node, ast.ImportFrom) and node.module == "tomllib" or (isinstance(node, ast.Import) and any(a.name == "tomllib" for a in node.names)):
                problems.append(f"第 {node.lineno} 行：tomllib（3.11+）")
        self.assertEqual(problems, [])

class IssueCommentPagesTest(unittest.TestCase):
    """`gh api --paginate` 多頁時，每一頁各自輸出一個 JSON 陣列（`[…]\\n[…]`），不是合成一個陣列。
    超過 100 則留言的票（最需要認領判斷的那種）要能讀完所有頁，不能因為 json 解不開就認領失敗。"""

    class _Args:
        repo = "o/r"

    def test_comments_are_read_from_every_page_when_gh_prints_one_array_per_page(self):
        first = [{"id": 1, "body": "a", "created_at": "2026-10-12T00:00:00Z"}]
        second = [{"id": 2, "body": "b", "created_at": "2026-10-12T00:01:00Z"}]
        raw = json.dumps(first) + "\n" + json.dumps(second) + "\n"
        with patch.object(agm, "gh", return_value=raw):
            rows = agm.all_comments(self._Args(), 5)
        self.assertEqual([r["id"] for r in rows], [1, 2], "兩頁的留言都要讀到")

    def test_a_page_that_is_not_an_array_still_fails_closed(self):
        raw = json.dumps([{"id": 1}]) + "\n" + json.dumps({"message": "Not Found"}) + "\n"
        with patch.object(agm, "gh", return_value=raw):
            with self.assertRaises(agm.AgmError) as cm:
                agm.all_comments(self._Args(), 5)
        self.assertEqual(cm.exception.kind, "gh_failed")

if __name__ == "__main__":
    unittest.main(verbosity=2)
