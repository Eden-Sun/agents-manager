import argparse
import json
import os
import socket
import sqlite3
import subprocess
import time
import tomllib
import urllib.error
import urllib.parse
import urllib.request
from pathlib import Path

KINDS = {
    "codex": (("gpt-6.1-sol", "low"), ("gpt-6-astra", "high"), True),
    "grok": (("grok-4.6", "low"), ("grok-4.7", "high"), True),
    "agy": (("gemini-3.8-flash-low", None), ("gemini-3.8-flash-high", None), False),
    "muse": (("muse-spark-1.3", "low"), ("muse-wonder-1.0", "high"), False),
}


def check(condition, message):
    if not condition:
        raise RuntimeError(message)


def eventually(label, attempt, timeout=30):
    deadline = time.monotonic() + timeout
    interval = 0.02
    while time.monotonic() < deadline:
        result = attempt()
        if result:
            return result
        time.sleep(min(interval, max(0, deadline - time.monotonic())))
        interval = min(interval * 2, 0.25)
    raise RuntimeError(f"timed out waiting for {label}")


class RefuseRedirects(urllib.request.HTTPRedirectHandler):
    def redirect_request(self, req, fp, code, msg, headers, newurl):
        return None


class Scenario:
    def __init__(self, root, target):
        self.root = root.resolve(strict=True)
        check(self.root.is_relative_to("/tmp") and self.root != Path("/tmp"), "use a private sandbox under /tmp")
        descriptor = target.resolve(strict=True)
        check(descriptor.is_relative_to(self.root), "descriptor escaped the sandbox")
        config = json.loads(descriptor.read_text())
        origin = urllib.parse.urlsplit(config["base_url"])
        check(origin.scheme == "http" and origin.hostname == "127.0.0.1" and origin.port not in (None, 7788)
              and not any((origin.path, origin.query, origin.fragment, origin.username, origin.password)), "invalid isolated origin")
        self.base = origin.geturl()
        self.token = config["ui_token"]
        data = Path(config["data_dir"]).resolve(strict=True)
        check(data.is_relative_to(self.root), "data escaped the sandbox")
        self.config = (data / "config.toml").resolve(strict=True)
        candidates = {p.resolve(strict=True) for p in (data / "db.sqlite3", data / "agents-manager.sqlite3") if p.exists()}
        check(len(candidates) == 1, "expected exactly one fixture database")
        db, = candidates
        check(self.config.is_relative_to(data) and db.is_relative_to(data), "config or DB escaped the data directory")
        self.db_path = db
        self.db = sqlite3.connect(db.as_uri() + "?mode=ro", uri=True, timeout=2)
        self.http = urllib.request.build_opener(urllib.request.ProxyHandler({}), RefuseRedirects())

    def request(self, method, path, body=None, expected=(200,)):
        req = urllib.request.Request(
            self.base + path,
            data=json.dumps(body).encode() if body is not None else None,
            headers={"X-AM-Token": self.token, "Content-Type": "application/json"},
            method=method,
        )
        try:
            res = self.http.open(req, timeout=60)
        except urllib.error.HTTPError as exc:
            res = exc
        with res:
            payload = json.loads(res.read())
            if res.status not in expected:
                reason = payload.get("reason", payload.get("error")) if isinstance(payload, dict) else None
                raise RuntimeError(f"{method} {path}: status {res.status}, expected {expected}; reason={reason}")
            return payload

    def rows(self, query, *args):
        return self.db.execute(query, args).fetchall()

    def running(self, bot):
        return self.rows(
            "SELECT id, native_session_id, resume_session_id, runtime_model, runtime_effort FROM runs "
            "WHERE bot_id=? AND state='running' ORDER BY started_at DESC, rowid DESC", bot)

    def stopped(self, bot):
        return not self.rows("SELECT 1 FROM runs WHERE bot_id=? AND ended_at IS NULL", bot)

    def desired(self, bot, verify_config=True):
        observed, = self.rows("SELECT kind,model,effort FROM bots WHERE id=?", bot)
        if verify_config:
            cfg = tomllib.loads(self.config.read_text())
            persisted = next(b for p in cfg["projects"] for b in p.get("bots", []) if b.get("id") == bot)
            expected = tuple(persisted.get(key) for key in ("kind", "model", "effort"))
            check(observed == expected, "config and database disagree on desired kind/model/effort")
        return observed

    def seed_rust_router(self, kind, project_dir, first):
        project, bot = "project-" + kind, "live-" + kind
        with sqlite3.connect(self.db_path.as_uri() + "?mode=rw", uri=True, timeout=2) as fixture:
            fixture.execute("INSERT INTO projects(id,path,label,host,created_at) VALUES(?,?,?,'local','2026-01-01T00:00:00Z')",
                            (project, str(project_dir), project))
            fixture.execute(
                "INSERT INTO bots(id,project_id,name,kind,model,effort,args_json,autostart,inject_hooks,hook_token,managed_by,created_at) "
                "VALUES(?,?,?,?,?,?,'[]',0,1,?,'user','2026-01-01T00:00:00Z')",
                (bot, project, bot, kind, *first, "fixture-" + kind))
        return project, bot

    def turn(self, bot, tag):
        reply = "live-kinds-reply " + tag
        self.request("POST", f"/api/bots/{bot}/prompt", {"text": tag, "client_request_id": tag}, expected=(200, 202))
        eventually("the assistant reply on the submitted turn", lambda: self.rows(
            "SELECT t.status FROM turns t JOIN conversations c ON c.id=t.conversation_id "
            "JOIN messages m ON m.turn_id=t.id WHERE c.bot_id=? AND t.client_request_id=? "
            "AND t.status IN ('completed','completed_fallback') AND m.role='assistant' "
            "AND m.incomplete=0 AND m.content=?", bot, tag, reply))
        check(len(self.rows(
            "SELECT 1 FROM messages m JOIN turns t ON t.id=m.turn_id JOIN conversations c ON c.id=t.conversation_id "
            "WHERE c.bot_id=? AND t.client_request_id=? AND m.role='assistant' AND m.content=?", bot, tag, reply)) == 1,
            "prompt produced duplicate assistant replies")
        turn, = self.rows(
            "SELECT t.id FROM turns t JOIN conversations c ON c.id=t.conversation_id "
            "WHERE c.bot_id=? AND t.client_request_id=?", bot, tag)
        check(self.rows("SELECT content FROM messages WHERE turn_id=? AND role='user'", turn[0]) == [(tag,)],
              "the completed turn does not contain exactly the injected user prompt")

    def exercise(self, kind, startup_only):
        first, changed, fork_supported = KINDS[kind]
        project_dir = self.root / ("project-" + kind)
        project_dir.mkdir()
        if startup_only:
            project, bot = self.seed_rust_router(kind, project_dir, first)
        else:
            project = self.request("POST", "/api/projects", {"path": str(project_dir), "label": "live-" + kind})["project_id"]
            bot = self.request("POST", f"/api/projects/{project}/bots", {
                "name": "live-" + kind, "kind": kind, "model": first[0], "effort": first[1], "inject_hooks": True,
                "persona": "live-kinds fixture", "env": {"LIVE_KINDS_FIXTURE": kind},
            })["bot_id"]
        endpoint = f"/api/bots/{bot}"
        try:
            started = self.request("POST", endpoint + "/start?resume=fresh")
            initial, = eventually(kind + " starting", lambda: self.running(bot))
            check(initial[0] == started["run_id"], "start response disagrees with the running row")
            check(self.desired(bot, not startup_only) == (kind, *first), "initial options were not persisted")
            if not startup_only:
                self.lifecycle(kind, project, bot, initial[0], changed, fork_supported)
        finally:
            if not self.stopped(bot):
                self.request("POST", endpoint + "/stop")
                eventually(kind + " stopping", lambda: self.stopped(bot))
        return {"kind": kind, "scope": "startup and stop" if startup_only else "lifecycle",
                "desired": self.desired(bot, not startup_only), "initial_runtime": initial[3:], "passed": True}

    def lifecycle(self, kind, project, bot, initial_run, changed, fork_supported):
        endpoint = f"/api/bots/{bot}"
        self.turn(bot, "live-kinds-" + kind + "-first")
        session = eventually(kind + " native session", lambda: self.running(bot)[0][1])
        resumed = self.request("POST", endpoint + "/restart?resume=native")
        resumed_row, = eventually(kind + " resumed session", lambda: [
            run for run in self.running(bot) if run[0] == resumed["run_id"] and run[1] == session])
        check(resumed.get("resumed") and resumed_row[0] != initial_run, "restart did not reopen the original native session")
        self.turn(bot, "live-kinds-" + kind + "-resumed")

        if kind == "agy":
            self.request("PATCH", endpoint, {"effort": "high"}, expected=(400,))
        patch = self.request("PATCH", endpoint, {"model": changed[0], "effort": changed[1]})
        check(self.desired(bot) == (kind, *changed), "updated model or effort was not persisted")
        if patch.get("needs_restart"):
            self.request("POST", endpoint + "/restart?resume=native")
        eventually(kind + " runtime model and effort", lambda: [
            run for run in self.running(bot) if run[1] == session and run[3:] == changed])

        count_sql = "SELECT id FROM bots WHERE project_id=? AND deleted_at IS NULL"
        before = self.rows(count_sql, project)
        fork = self.request("POST", endpoint + "/fork", {"client_request_id": "live-kinds-" + kind + "-fork"},
                            expected=(200,) if fork_supported else (409,))
        if not fork_supported:
            check(fork.get("reason") == "unsupported_kind", "unsupported fork used the wrong reason")
            check(before == self.rows(count_sql, project), "unsupported fork wrote a bot")
            return

        child = fork["bot_id"]
        try:
            check(child != bot and not fork.get("start_error"), "fork did not start a distinct bot")
            check(fork["forked_from"] == {"bot_id": bot, "session_id": session}, "incorrect fork source")
            eventually(kind + " fork session", lambda: [run for run in self.running(child) if run[1] and run[1] != session])
            self.turn(child, "live-kinds-" + kind + "-forked")
        finally:
            if not self.stopped(child):
                self.request("POST", f"/api/bots/{child}/stop")
                eventually(kind + " fork stopping", lambda: self.stopped(child))


def run_scenario(root, target, startup_only):
    scenario = Scenario(root, target)
    for kind in KINDS:
        print(json.dumps(scenario.exercise(kind, startup_only)), flush=True)


def rust_fixture(root, binary):
    target = root / "rust-target.json"
    executable = str(binary.resolve(strict=True))
    listed = subprocess.check_output([executable, "--list", "serve_a_contract_target"], text=True, timeout=15)
    tests = [line.removesuffix(": test") for line in listed.splitlines() if line.endswith("::serve_a_contract_target: test")]
    check(len(tests) == 1, "Rust executable has no unique serve_a_contract_target test")
    command = [executable, tests[0], "--ignored", "--exact"]
    env = {**os.environ, "TMPDIR": str(root), "AM_CONTRACT_TARGET": str(target)}
    with (root / "rust.log").open("w") as log, subprocess.Popen(
        command, env=env, stdout=log, stderr=subprocess.STDOUT,
    ) as child:
        def ready():
            check(child.poll() is None, f"Rust contract fixture exited before readiness; see {log.name}")
            return target.exists()

        try:
            eventually("Rust contract fixture startup", ready)
            run_scenario(root, target, True)
        finally:
            target.unlink(missing_ok=True)
            try:
                child.wait(timeout=5)
            except subprocess.TimeoutExpired:
                child.terminate()
                try:
                    child.wait(timeout=5)
                except subprocess.TimeoutExpired:
                    child.kill()
                    child.wait(timeout=5)


def main():
    parser = argparse.ArgumentParser(
        description="Exercise fake CLI bots inside an isolated daemon fixture",
        epilog="The fake CLI must submit a normal completion whose text is 'live-kinds-reply ' followed by the prompt.",
    )
    parser.add_argument("--root", type=Path, required=True)
    endpoint = parser.add_mutually_exclusive_group(required=True)
    endpoint.add_argument("--target", type=Path, help="descriptor with base_url, data_dir, ui_token")
    endpoint.add_argument("--rust-tests", type=Path, help="prebuilt Rust test executable; runs startup and stop")
    args = parser.parse_args()
    root = args.root.resolve(strict=True)
    check(root.is_relative_to("/tmp") and root != Path("/tmp"), "use a private sandbox under /tmp")
    check([name for _, name in socket.if_nameindex()] == ["lo"], "a loopback-only network namespace is required")
    if args.rust_tests is not None:
        rust_fixture(root, args.rust_tests)
    else:
        run_scenario(root, args.target, False)


if __name__ == "__main__":
    main()
