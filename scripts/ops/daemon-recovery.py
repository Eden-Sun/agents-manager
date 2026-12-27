import fcntl
import hashlib
import json
import os
from pathlib import Path
import shlex
import socket
import sqlite3
import subprocess
import sys
import tempfile
import time


def stamp(path):
    try:
        info = path.stat()
    except FileNotFoundError:
        return None
    return [info.st_dev, info.st_ino, info.st_size, info.st_mtime_ns]


def files(db):
    return [stamp(db), stamp(Path(str(db) + "-wal"))]


def arm(ticket, db, digest, schema, owner, fence):
    record = dict(db=str(db), files=files(db), digest=digest, schema=int(schema),
                  owner=owner, fence=int(fence), created=time.time())
    with tempfile.NamedTemporaryFile(dir=ticket.parent, mode="w", delete=False) as tmp:
        json.dump(record, tmp)
    os.replace(tmp.name, ticket)


def check(record, db, binary, port):
    config = db.parent / "config.toml"
    if config.exists():
        import tomllib
        root = tomllib.loads(config.read_text()).get("server", {}).get("data_dir", "")
        if (db.parent / Path(root).expanduser()).resolve() != db.parent.resolve():
            sys.exit("configured database directory differs from checked directory")
    if not 0 <= time.time() - record["created"] <= 900:
        sys.exit("expired swap recovery record")
    if record["db"] != str(db) or not db.is_file() or db.is_symlink() or record["files"] != files(db):
        sys.exit("database missing or changed since swap")
    if not binary.is_absolute() or not binary.is_file() or binary.is_symlink() or not os.access(binary, os.X_OK):
        sys.exit("old binary unavailable")
    with binary.open("rb") as stream:
        digest = hashlib.sha256()
        for chunk in iter(lambda: stream.read(1048576), b""):
            digest.update(chunk)
    if digest.hexdigest()[:16] != record["digest"]:
        sys.exit("installed binary differs from pre-swap binary")
    with (db.parent / "daemon.lock").open("rb") as lock:
        fcntl.flock(lock, fcntl.LOCK_EX | fcntl.LOCK_NB)
        conn = sqlite3.connect(db.as_uri() + "?mode=ro", uri=True, timeout=1)
        try:
            if conn.execute("PRAGMA user_version").fetchone() != (record["schema"],):
                sys.exit("database schema differs from pre-swap schema")
            lease = conn.execute("SELECT owner, fence FROM supervisor_leases WHERE resource = 'restart'").fetchone()
            if lease != (record["owner"], record["fence"]):
                sys.exit("restart lease changed or missing")
        finally:
            conn.close()
    try:
        with socket.create_connection(("127.0.0.1", port), timeout=2):
            sys.exit("port already in use")
    except ConnectionRefusedError:
        pass


def recover(ticket, db, repo, port):
    env = os.environ
    binary = Path(env.get("AM_GO_BIN") or repo / "target/release/agents-managerd-go")
    starter = Path(__file__).with_name("daemon-start.py")
    log = env.get("DAEMON_LOG") or str(db.parent / "daemon.log")
    live = ["--live", "--port", str(port), "--data-dir", str(db.parent)]
    if env.get("AM_GO_LIVE_ARGS") and shlex.split(env["AM_GO_LIVE_ARGS"]) not in (["--live"], live):
        sys.exit("custom live arguments require manual review")
    if db.name != "agents-manager.sqlite3" or not starter.is_file():
        sys.exit("unknown database path or missing daemon-start.py")
    cmd = [sys.executable, str(starter), "--engine", "go", "--data-dir", str(db.parent),
           "--bin", str(binary), "--live-args", shlex.join(live), str(repo), log]
    if any(ticket.parent.glob("daemon-swap.lease-token.*")):
        sys.exit("swap lease token present")
    if not ticket.is_file() or ticket.is_symlink():
        sys.exit("no pending swap restart, possible intentional stop")
    record = json.loads(ticket.read_text())
    ticket.unlink()
    for attempt, delay in enumerate((1, 2, 4), 1):
        check(record, db, binary, port)
        unit = f"am-daemon-recovery-{os.getpid()}-{attempt}"
        print(f"starting pre-swap daemon, attempt {attempt}/3", flush=True)
        if env.get("AGM_OPS_PLATFORM", sys.platform) == "linux":
            env.setdefault("XDG_RUNTIME_DIR", f"/run/user/{os.getuid()}")
            subprocess.run([env.get("SYSTEMD_RUN_BIN", "systemd-run"), "--user", "--collect",
                            "--unit=" + unit, "-p", "Type=forking", "-p", "KillMode=process", "--", *cmd], timeout=20)
        else:
            launch = env.get("LAUNCHCTL_BIN", "launchctl")
            subprocess.run([launch, "submit", "-l", unit, "--", *cmd], timeout=20)
            time.sleep(2)
            subprocess.run([launch, "remove", unit], timeout=10)
        time.sleep(delay)
        result = subprocess.run([env.get("CURL_BIN", "curl"), "-s", "-m", "3", "-o", "/dev/null",
                                 "-w", "%{http_code}", f"http://127.0.0.1:{port}/api/session"], capture_output=True)
        if result.returncode == 0 and (result.stdout.startswith(b"2") or result.stdout == b"401"):
            return
    sys.exit("pre-swap daemon failed to serve after three attempts")


if __name__ == "__main__":
    action, directory, *args = sys.argv[1:]
    ticket = Path(directory) / "daemon-swap.recovery"
    if action == "arm":
        arm(ticket, Path(args[0]), *args[1:])
    else:
        with (ticket.parent / "daemon-swap.guard").open("a") as guard:
            fcntl.flock(guard, fcntl.LOCK_EX | fcntl.LOCK_NB)
            if action == "clear":
                ticket.unlink(missing_ok=True)
            elif action == "recover":
                recover(ticket, Path(args[0]), Path(args[1]), int(args[2]))
            else:
                sys.exit("unknown recovery action")
