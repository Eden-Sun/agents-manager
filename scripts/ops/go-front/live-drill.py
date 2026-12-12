#!/usr/bin/env python3
import argparse
import contextlib
import datetime
import json
import os
from pathlib import Path
import shutil
import signal
import socket
import sqlite3
import subprocess
import sys
import time
import urllib.error
import urllib.request
import uuid


ROOT = Path("/drill")
DATA = ROOT / "data"
HOME = ROOT / "home"
PORT = 18788
SESSION = "live-drill"
URL = f"http://127.0.0.1:{PORT}"
SCHEDULER = "drill-scheduler"
BOTS = ("drill-first", "drill-second", "drill-third", "drill-scheduler")
ACTIVE = "drill-inflight"
QUEUED = "drill-queued-once"
RETURNED = "drill-after-rollback"
SCHEDULED = "drill-scheduled-once"
CHECKS = (
    "isolation",
    "rust_ready",
    "three_running_panes",
    "active_turn_and_durable_queue",
    "rust_stopped_before_takeover",
    "takeover_preserves_runs_and_panes",
    "active_turn_completes_after_takeover",
    "queue_delivered_and_completed_once",
    "takeover_stopped_before_rollback",
    "rollback_preserves_runs_and_panes",
    "rollback_accepts_new_turn_without_replay",
    "scheduled_occurrence_fires_once",
    "final_shutdown",
    "no_duplicate_bot_starts",
    "no_unwired_markers",
)
UNWIRED_MARKERS = ("not wired", "尚未接上", "live_not_wired", "unwired", "not_wired")


class DrillFailure(RuntimeError):
    pass


def require(value, reason):
    if not value:
        raise DrillFailure(reason)
    return value


def wait_for(check, label, seconds=45):
    until = time.monotonic() + seconds
    while time.monotonic() < until:
        value = check()
        if value:
            return value
        time.sleep(0.1)
    raise DrillFailure(f"timed out waiting for {label}")


def request(path, body=None, token=None, bot_token=None, timeout=5):
    headers = {}
    if token is not None:
        headers["X-AM-Token"] = token
    if bot_token is not None:
        headers["X-AM-Bot-Token"] = bot_token
    encoded = None
    if body is not None:
        headers["Content-Type"] = "application/json"
        encoded = json.dumps(body).encode()
    req = urllib.request.Request(URL + path, data=encoded, headers=headers)
    try:
        with urllib.request.urlopen(req, timeout=timeout) as response:
            raw = response.read()
            record_response(path, response.status, raw)
            return response.status, json.loads(raw) if raw else {}
    except urllib.error.HTTPError as error:
        with error:
            raw = error.read()
            record_response(path, error.code, raw)
            try:
                return error.code, json.loads(raw) if raw else {}
            except ValueError:
                return error.code, {}
    except (OSError, ValueError):
        return 0, {}


def record_response(path, status, raw):
    with (ROOT / "responses.log").open("a", encoding="utf-8", errors="replace") as log:
        log.write(f"{status} {path} {raw.decode(errors='replace')}\n")


def response_lines():
    file = ROOT / "responses.log"
    return len(file.read_text(encoding="utf-8", errors="replace").splitlines()) if file.is_file() else 0


def unwired_scan():
    hits = {}
    files = [ROOT / "responses.log", *sorted((ROOT / "logs").glob("*"))]
    for file in files:
        if not file.is_file():
            continue
        text = file.read_text(encoding="utf-8", errors="replace")
        for marker in UNWIRED_MARKERS:
            count = text.count(marker)
            if count:
                hits[f"{file.name}:{marker}"] = count
    return hits


def rpc(method):
    sock = HOME / ".config/herdr/sessions" / SESSION / "herdr.sock"
    with socket.socket(socket.AF_UNIX) as conn:
        conn.settimeout(2)
        conn.connect(str(sock))
        call = {"id": "drill", "method": method, "params": {}}
        conn.sendall(json.dumps(call).encode() + b"\n")
        with conn.makefile("rb") as stream:
            reply = json.loads(stream.readline())
        require(reply.get("id") == "drill" and "result" in reply, f"herdr {method} failed")
        return reply["result"]


def herdr_ready():
    try:
        return rpc("ping")
    except OSError:
        return None


def db(sql, params=()):
    with contextlib.closing(sqlite3.connect(
        f"file:{DATA}/agents-manager.sqlite3?mode=ro", uri=True, timeout=2
    )) as conn:
        return conn.execute(sql, params).fetchall()


def active_runs():
    return db(
        "SELECT b.name, r.id, r.pane_id FROM runs r JOIN bots b ON b.id=r.bot_id "
        "WHERE r.ended_at IS NULL AND r.state='running' ORDER BY b.name"
    )


def turn_rows(text):
    return db(
        "SELECT t.id,t.status FROM turns t JOIN messages m ON m.turn_id=t.id "
        "WHERE m.role='user' AND m.content=?", (text,)
    )


def replies(turn_id, text):
    return db(
        "SELECT count(*) FROM messages WHERE turn_id=? AND role='assistant' AND content=?",
        (turn_id, f"drill-complete {text}"),
    )[0][0]


def completed(turn_id, text):
    return turn_rows(text) == [(turn_id, "completed")] and replies(turn_id, text) == 1


def journal(name):
    log = ROOT / "events" / name
    if not log.exists():
        return []
    return [json.loads(line) for line in log.read_text().splitlines() if line]


FINAL_OCCURRENCE = ("done", "failed", "cancelled", "unknown")


def occurrences(schedule_id):
    return db("SELECT status,source FROM schedule_occurrences WHERE schedule_id=?", (schedule_id,))


def delivered(name, text):
    return journal(name).count(["prompt", text])


def snapshot():
    rows = active_runs()
    require(sorted(row[0] for row in rows) == sorted(BOTS), "running bot set changed")
    panes = {pane["pane_id"] for pane in rpc("pane.list")["panes"]}
    require(len({row[2] for row in rows}) == len(BOTS), "bots need distinct panes")
    pids = {}
    for name, _, pane in rows:
        require(pane in panes, f"{name} lost its herdr pane")
        starts = [value for event, value in journal(name) if event == "start"]
        require(len(starts) == 1, f"{name} was started more or less than once")
        os.kill(starts[0], 0)
        pids[name] = starts[0]
    return rows, pids


def add_event(name, event, value):
    with (ROOT / "events" / name).open("a") as stream:
        stream.write(json.dumps([event, value]) + "\n")


def fake_bot():
    if "--version" in sys.argv:
        print("2.1.336 (Claude Code)")
        return 0
    name = os.environ["DRILL_BOT"]
    require(name in BOTS, "unknown fake bot")
    require("--session-id" in sys.argv, "fake bot needs the daemon-assigned session")
    session = str(uuid.UUID(sys.argv[sys.argv.index("--session-id") + 1]))
    transcript = HOME / ".claude/projects/drill" / f"{session}.jsonl"
    transcript.parent.mkdir(parents=True, exist_ok=True)
    transcript.touch()
    add_event(name, "start", os.getpid())

    def hook(event, **extra):
        data = {
            "bot_id": os.environ["AM_BOT_ID"],
            "run_id": os.environ["AM_RUN_ID"],
            "provider": "claude",
            "payload": {
                "hook_event_name": event,
                "session_id": session,
                "transcript_path": str(transcript),
                "cwd": str(ROOT / "project"),
                **extra,
            },
        }
        status, _ = request("/hook/claude", data, bot_token=os.environ["AM_HOOK_TOKEN"])
        require(status == 200, f"fake {event} hook returned HTTP {status}")

    def log_message(role, content):
        row = {
            "type": role, "message": {"role": role, "content": content},
            "uuid": str(uuid.uuid4()), "sessionId": session,
            "timestamp": datetime.datetime.now(datetime.timezone.utc).isoformat(),
        }
        with transcript.open("a") as stream:
            stream.write(json.dumps(row) + "\n")

    def composer(text, busy=False):
        rule = "─" * 20
        status = "✻ Working… (esc to cancel)\n" if busy else ""
        title = "⠋" if busy else "✳"
        print(f"\x1b]0;{title} Claude Code\x07\x1b[2J\x1b[H{text}\n{status}{rule}\n❯ \n{rule}\n  manual mode\x1b[2A\r\x1b[2C",
              end="", flush=True)

    composer("Claude Code")
    hook("SessionStart", source="startup")
    for line in sys.stdin:
        text = line.replace("\x1b[200~", "").replace("\x1b[201~", "").strip()
        if text not in (ACTIVE, QUEUED, RETURNED, SCHEDULED):
            continue
        add_event(name, "prompt", text)
        prompt_id = str(uuid.uuid4())
        log_message("user", text)
        hook("UserPromptSubmit", prompt=text, prompt_id=prompt_id)
        composer("Claude Code", busy=True)
        if text == ACTIVE:
            wait_for(lambda: (ROOT / "release-active").is_file(), "cutover release", seconds=150)
        answer = f"drill-complete {text}"
        composer(answer)
        log_message("assistant", answer)
        hook("Stop", prompt_id=prompt_id, stop_hook_active=False, last_assistant_message=answer)
    return 0


def prepare():
    for directory in (DATA, HOME, ROOT / "bin", ROOT / "project", ROOT / "events", ROOT / "logs"):
        directory.mkdir(mode=0o700)
    (ROOT / "bin/herdr").symlink_to("/inputs/herdr")
    fake = ROOT / "bin/claude"
    fake.write_text(
        "#!/usr/bin/python3\n"
        "import runpy\n"
        "raise SystemExit(runpy.run_path('/inputs/drill.py')['fake_bot']())\n"
    )
    fake.chmod(0o700)
    config = DATA / "config.toml"
    config.write_text(
        f'[server]\nlisten = "127.0.0.1:{PORT}"\n'
        f'herdr_session = "{SESSION}"\nexternal_access = false\n'
        f'data_dir = "{DATA}"\n'
        f'\n[[projects]]\nlabel = "Live drill"\npath = "{ROOT / "project"}"\n'
        + "".join(
            f'\n[[projects.bots]]\nname = "{name}"\nkind = "claude"\n'
            + ('role = "scheduler"\n' if name == SCHEDULER else "")
            + f'[projects.bots.env]\nDRILL_BOT = "{name}"\n'
            for name in BOTS
        )
    )
    return config


class Processes:
    def __init__(self):
        self.children = []

    def start(self, label, args):
        with (ROOT / "logs" / label).open("w") as log:
            proc = subprocess.Popen(args, stdin=subprocess.DEVNULL, stdout=log, stderr=log)
        self.children.append(proc)
        return proc

    def stop(self, proc):
        require(proc.poll() is None, "daemon exited before shutdown")
        proc.terminate()
        try:
            status = proc.wait(timeout=20)
        except subprocess.TimeoutExpired as error:
            raise DrillFailure("daemon did not shut down within 20 seconds") from error
        require(status == 0, f"daemon shutdown exited {status}")

    def close(self):
        for proc in reversed(self.children):
            if proc.poll() is None:
                proc.terminate()
                try:
                    proc.wait(timeout=3)
                except subprocess.TimeoutExpired:
                    proc.kill()
                    proc.wait(timeout=3)


def listener_closed():
    with socket.socket() as conn:
        conn.settimeout(1)
        try:
            conn.connect(("127.0.0.1", PORT))
        except ConnectionRefusedError:
            return True
    return False


def daemon_ready(proc):
    require(proc.poll() is None, f"daemon exited during startup ({proc.returncode})")
    tokenfile = DATA / "ui-token"
    if not tokenfile.is_file():
        return None
    token = tokenfile.read_text().strip()
    status, state = request("/api/healthz", token=token)
    if status != 200 or not state.get("ok") or request("/api/state", token=token)[0] != 200:
        return None
    if request("/api/healthz", {}, token=token)[0] in (404, 405):
        return token
    return None


def post(token, bot_id, operation, data):
    status, body = request(f"/api/bots/{bot_id}/{operation}", data, token=token, timeout=25)
    reason = body.get("reason") or body.get("error")
    require(status in (200, 201, 202), f"{operation} returned HTTP {status} ({reason})")
    return body


def pending_checks():
    return {name: {"result": "FAIL", "detail": "not run"} for name in CHECKS}


def emit_report(mode, checks, stop):
    print(json.dumps({"mode": mode, "stop": stop, "checks": checks}, indent=2))
    return int(any(row["result"] != "PASS" for row in checks.values()))


def halt(processes, proc, how):
    if how == "term":
        processes.stop(proc)
        return
    require(proc.poll() is None, "daemon exited before the kill")
    proc.kill()
    try:
        status = proc.wait(timeout=10)
    except subprocess.TimeoutExpired as error:
        raise DrillFailure("killed daemon did not exit") from error
    require(status == -signal.SIGKILL, f"daemon was not SIGKILLed (status {status})")


def drill(mode, outer_net, outer_pid, stop_how="term"):
    os.umask(0o077)
    checks = pending_checks()
    processes = Processes()
    stage = CHECKS[0]

    def passed():
        nonlocal stage
        checks[stage] = {"result": "PASS"}
        index = CHECKS.index(stage) + 1
        stage = CHECKS[index] if index < len(CHECKS) else None

    try:
        require(os.readlink("/proc/self/ns/net") != outer_net, "network namespace was not isolated")
        require(os.readlink("/proc/self/ns/pid") != outer_pid, "PID namespace was not isolated")
        require(socket.if_nameindex() == [(1, "lo")], "sandbox has a non-loopback interface")
        require(not HOME.exists() and not DATA.exists(), "sandbox is not fresh")
        config = prepare()
        passed()

        rust = ["/inputs/rust", "serve", "--config", str(config)]
        takeover = rust if mode == "rust-to-rust" else [
            "/inputs/go", "--live", "--data-dir", str(DATA), "--port", str(PORT),
        ]
        proc_herdr = processes.start("herdr", ["herdr", "--session", SESSION, "server"])
        wait_for(herdr_ready, "private herdr socket")
        require(proc_herdr.poll() is None, "private herdr exited")
        first = processes.start("rust-first", rust)
        token = wait_for(lambda: daemon_ready(first), "first Rust readiness")
        ids = dict(db("SELECT name,id FROM bots WHERE deleted_at IS NULL"))
        require(set(ids) == set(BOTS), "fixture bots not projected")
        passed()

        for name in BOTS:
            post(token, ids[name], "start", {})
        wait_for(lambda: len(active_runs()) == len(BOTS), "three active runs")
        wait_for(lambda: db(
            "SELECT count(*) FROM runs WHERE ended_at IS NULL AND state='running' "
            "AND agent_status='idle' AND transcript_path IS NOT NULL"
        ) == [(len(BOTS),)], "three idle bot sessions")
        original = snapshot()
        passed()

        post(token, ids[BOTS[0]], "prompt", {"text": ACTIVE})
        wait_for(lambda: delivered(BOTS[0], ACTIVE) == 1, "active prompt reaching the pane")
        active = turn_rows(ACTIVE)
        require(len(active) == 1 and active[0][1] == "in_flight", f"active turn not in flight: {active}")
        post(token, ids[BOTS[0]], "prompt", {"text": QUEUED, "queue_if_busy": True})
        queued = turn_rows(QUEUED)
        require(len(queued) == 1 and queued[0][1] == "queued", f"queued turn not persisted: {queued}")
        active_id, queued_id = active[0][0], queued[0][0]
        require(delivered(BOTS[0], QUEUED) == 0, "queue sent before takeover")
        passed()

        scheduled_at = (datetime.datetime.now(datetime.timezone.utc) + datetime.timedelta(seconds=10)).strftime("%Y-%m-%dT%H:%M:%S")
        status, created = request(
            f"/api/projects/{db('SELECT id FROM projects')[0][0]}/schedules",
            {"client_request_id": "drill-scheduled-once", "name": "drill scheduled", "prompt": SCHEDULED,
             "bot_id": ids[SCHEDULER], "tz": "UTC", "spec": {"mode": "once", "at": scheduled_at}},
            token=token, timeout=10,
        )
        require(status in (200, 201), f"schedule create returned HTTP {status} ({created})")
        schedule_id = db("SELECT id FROM schedules")[0][0]

        halt(processes, first, stop_how)
        require(listener_closed(), "Rust listener stayed open")
        require(snapshot() == original, "Rust shutdown changed the runs or panes")
        passed()

        second = processes.start("takeover", takeover)
        next_token = wait_for(lambda: daemon_ready(second), "takeover readiness")
        require(next_token == token, "takeover changed the fixture identity")
        require(snapshot() == original, "takeover changed the runs or panes")
        require(turn_rows(ACTIVE) == [(active_id, "in_flight")], "takeover lost the active turn")
        require(turn_rows(QUEUED) == [(queued_id, "queued")], "takeover changed the queued turn")
        passed()

        try:
            (ROOT / "release-active").touch()
            wait_for(lambda: completed(active_id, ACTIVE), "original turn completion")
            require(delivered(BOTS[0], ACTIVE) == 1, "active prompt was delivered again")
            passed()

            wait_for(lambda: completed(queued_id, QUEUED), "queued turn delivery and completion")
            require(delivered(BOTS[0], QUEUED) == 1, "queue did not reach the pane exactly once")
            passed()
        except DrillFailure as error:
            checks[stage]["detail"] = str(error)
            stage = "takeover_stopped_before_rollback"

        halt(processes, second, stop_how)
        require(listener_closed(), "takeover listener stayed open")
        require(snapshot() == original, "takeover shutdown changed the runs or panes")
        passed()

        last = processes.start("rust-rollback", rust)
        last_token = wait_for(lambda: daemon_ready(last), "rollback Rust readiness")
        require(last_token == token and snapshot() == original, "rollback changed the fixture")
        passed()

        post(last_token, ids[BOTS[1]], "prompt", {"text": RETURNED})
        returned = turn_rows(RETURNED)
        require(len(returned) == 1, "rollback prompt was not recorded once")
        wait_for(lambda: completed(returned[0][0], RETURNED), "rollback prompt completion")
        wait_for(lambda: completed(active_id, ACTIVE) and completed(queued_id, QUEUED),
                 "original and queued turns after rollback")
        require(delivered(BOTS[0], ACTIVE) == 1 and delivered(BOTS[0], QUEUED) == 1, "rollback repeated a prompt")
        require(delivered(BOTS[1], RETURNED) == 1, "rollback prompt was not sent exactly once")
        passed()

        wait_for(lambda: any(row[0] in FINAL_OCCURRENCE for row in occurrences(schedule_id)),
                 "scheduled occurrence reaching a final state", seconds=120)
        require(occurrences(schedule_id) == [("done", "scheduled")],
                f"scheduled occurrence did not finish exactly once: {occurrences(schedule_id)}")
        require(delivered(SCHEDULER, SCHEDULED) == 1, "scheduled prompt was not delivered exactly once")
        passed()

        halt(processes, last, stop_how)
        require(listener_closed() and snapshot() == original, "final shutdown changed the fixture")
        passed()
    except (DrillFailure, OSError, ValueError, sqlite3.Error) as error:
        checks[stage]["detail"] = str(error)
    finally:
        if any(row["result"] != "PASS" for row in checks.values()):
            with contextlib.suppress(Exception):
                sys.stderr.write("PANES " + json.dumps(rpc("pane.list"))[:3000] + "\n")
        processes.close()
    starts = {name: sum(1 for event in journal(name) if event[0] == "start") for name in BOTS}
    checks["no_duplicate_bot_starts"] = {
        "result": "PASS" if all(count == 1 for count in starts.values()) else "FAIL",
        "detail": json.dumps(starts),
    }
    hits = unwired_scan()
    checks["no_unwired_markers"] = {
        "result": "FAIL" if hits and mode == "rust-to-go-to-rust" else "PASS",
        "detail": json.dumps({"scanned_response_lines": response_lines(), "hits": hits}, ensure_ascii=False),
    }
    if any(row["result"] != "PASS" for row in checks.values()):
        with contextlib.suppress(Exception):
            sys.stderr.write("turns: " + json.dumps(db("SELECT t.status,m.role,m.content FROM turns t LEFT JOIN messages m ON m.turn_id=t.id ORDER BY t.rowid")) + "\n")
            sys.stderr.write("occurrences: " + json.dumps(db("SELECT schedule_id,status,source,waiting_reason,error,scheduled_for FROM schedule_occurrences")) + "\n")
            sys.stderr.write("schedules: " + json.dumps(db("SELECT id,bot_id,mode,next_due,enabled FROM schedules")) + "\n")
            sys.stderr.write("runs: " + json.dumps(db("SELECT bot_id,state,agent_status,ended_at IS NULL FROM runs")) + "\n")
            sys.stderr.write("queued: " + json.dumps(db("SELECT id,awaits_idle,next_flush_at FROM turns WHERE status='queued'")) + "\n")
            for name in BOTS:
                sys.stderr.write(f"events {name}: {journal(name)}\n")
            for line in (ROOT / "logs/rust-first").read_text(errors="replace").splitlines():
                if any(word in line for word in ("turn", "queue", "flush", "idle", "pane.send", "prompt")):
                    sys.stderr.write("RUSTLOG " + line[:400] + "\n")
        for log in sorted((ROOT / "logs").glob("*")):
            sys.stderr.write(f"--- {log.name} (tail)\n" + "".join(log.read_text(errors="replace").splitlines(True)[-40:]))
            for line in log.read_text(errors="replace").splitlines():
                if any(word in line for word in ("FLUSHDBG", "schedul", "occurrence", "WARN", "ERROR", "shutting")):
                    sys.stderr.write(f"MATCH {log.name}: {line[:300]}\n")
    return emit_report(mode, checks, stop_how)


def main():
    parser = argparse.ArgumentParser(description="Run the live cutover drill in a private Linux sandbox.")
    parser.add_argument("--rust", required=True, type=Path, help="existing Rust daemon executable")
    parser.add_argument("--herdr", required=True, type=Path, help="existing herdr executable")
    parser.add_argument("--go", type=Path, help="existing Go daemon executable with --live; omit for Rust baseline")
    parser.add_argument("--stop", choices=("term", "kill"), default="term", help="how each daemon is stopped: SIGTERM, or SIGKILL with no shutdown")
    options = parser.parse_args()
    binaries = {"rust": options.rust, "herdr": options.herdr}
    if options.go:
        binaries["go"] = options.go
    for name, executable in binaries.items():
        if not executable.is_file() or not os.access(executable, os.X_OK):
            parser.error(f"--{name} must be an executable file")
    bwrap = shutil.which("bwrap")
    if not bwrap:
        parser.error("bubblewrap is required")
    command = [
        bwrap, "--die-with-parent", "--new-session", "--unshare-net", "--unshare-pid",
        "--unshare-ipc", "--unshare-uts", "--ro-bind", "/usr", "/usr",
        "--symlink", "usr/bin", "/bin", "--symlink", "usr/lib", "/lib",
        "--symlink", "usr/lib64", "/lib64", "--proc", "/proc", "--dev", "/dev",
        "--tmpfs", "/tmp", "--tmpfs", str(ROOT), "--dir", "/run",
        "--clearenv", "--setenv", "HOME", str(HOME), "--setenv", "TMPDIR", "/tmp",
        "--setenv", "PATH", f"{ROOT}/bin:/usr/bin:/bin", "--setenv", "TERM", "xterm-256color",
        "--setenv", "LC_ALL", "C.UTF-8", "--setenv", "AM_DATA_DIR", str(DATA),
        "--ro-bind", str(Path(__file__).resolve()), "/inputs/drill.py",
    ]
    for name, executable in binaries.items():
        command += ["--ro-bind", str(executable.resolve()), f"/inputs/{name}"]
    mode = "rust-to-go-to-rust" if options.go else "rust-to-rust"
    command += [
        "--chdir", str(ROOT), "--", "/usr/bin/python3", "-c",
        "import runpy, sys; raise SystemExit(runpy.run_path('/inputs/drill.py')['drill'](*sys.argv[1:]))",
        mode, os.readlink("/proc/self/ns/net"), os.readlink("/proc/self/ns/pid"), options.stop,
    ]
    try:
        result = subprocess.run(command, timeout=260, check=False, stdout=subprocess.PIPE, text=True)
        if result.stdout:
            print(result.stdout, end="")
            return result.returncode
        reason = f"sandbox exited {result.returncode} without a checklist"
    except subprocess.TimeoutExpired:
        reason = "drill exceeded its 260-second limit"
    checks = pending_checks()
    checks["isolation"]["detail"] = reason
    return emit_report(mode, checks, options.stop)


if __name__ == "__main__":
    sys.exit(main())
