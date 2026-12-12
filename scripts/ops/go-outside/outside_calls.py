#!/usr/bin/env python3
import argparse, asyncio, collections, hashlib, json, os, re, shutil, signal, socket, subprocess, sys, threading, time
from pathlib import Path
from urllib.parse import urlsplit, parse_qs

RECORDER_PORT = 18999
LISTEN = {"go": 17701, "rust": 17702}
SESSION = "cmp"
SHIMS = ["ssh", "gh", "herdr", "systemctl", "launchctl", "systemd-run", "curl", "wget", "npm", "npx", "codex", "claude", "agy", "open", "osascript", "security", "tailscale", "nc", "scp", "rsync"]
BOTS = {"claude": "01M9G2BZ4WV1QSVZ33HX4Y5H01", "codex": "01M9G2BZ4WV1QSVZ33HX4Y5H02", "agy": "01M9G2BZ4WV1QSVZ33HX4Y5H03", "grok": "01M9G2BZ4WV1QSVZ33HX4Y5H04", "b": "01M9G2BZ4WV1QSVZ33HX4Y5H05"}
STRACE = ["strace", "-f", "-qq", "-tt", "-e", "trace=execve,execveat,connect", "-s", "200"]
AUTH_LIKE = ("authorization", "x-api-key", "x-am-token", "cookie")


def write_config(data: Path, projects: Path, port: int) -> None:
    t = f'[server]\nlisten = "127.0.0.1:{port}"\nherdr_session = "{SESSION}"\ndata_dir = "{data}"\n\n'
    t += f'[[identities]]\nname = "cc0"\nkind = "claude"\nhost = "local"\n[identities.env]\nCLAUDE_CONFIG_DIR = "{data.parent}/cc0"\n\n'
    t += f'[[projects]]\nid = "pa"\npath = "{projects}/pa"\nlabel = "A"\nhost = "local"\n'
    for k in ("claude", "codex", "agy", "grok"):
        t += f'\n[[projects.bots]]\nid = "{BOTS[k]}"\nname = "sh-{k}"\nkind = "{k}"\nautostart = false\n'
    t += f'\n[[projects]]\nid = "pb"\npath = "{projects}/pb"\nlabel = "B"\nhost = "local"\n\n[[projects.bots]]\nid = "{BOTS["b"]}"\nname = "bee"\nkind = "claude"\nautostart = false\n'
    state = data.parent / "home" / ".config" / "agents-manager"
    for vendor, table in (("anthropic", "claude_api"), ("openai", "openai_api")):
        t += f'\n[{table}]\nenabled = true\nkey_file = "{state}/{vendor}-api-key"\nconsole_balance_enabled = true\nconsole_balance_interval_minutes = 10\nconsole_state_file = "{state}/{vendor}-console-state.json"\n'
    (data / "config.toml").write_text(t)


def write_fixtures(home: Path, data: Path) -> None:
    state = home / ".config" / "agents-manager"
    state.mkdir(parents=True, exist_ok=True)
    for d in (state, data):
        for vendor in ("anthropic", "openai"):
            f = d / f"{vendor}-api-key"
            f.write_text("FAKE-NOT-REAL\n")
            f.chmod(0o600)
    for vendor in ("anthropic", "openai"):
        f = state / f"{vendor}-console-state.json"
        f.write_text(json.dumps({"refresh_token": "FAKE-NOT-REAL", "id_token": "FAKE-NOT-REAL", "client_id": "fake", "cookie": "FAKE-NOT-REAL"}))
        f.chmod(0o600)


def make_shims(bindir: Path, log: Path) -> None:
    bindir.mkdir(parents=True, exist_ok=True)
    for name in SHIMS:
        p = bindir / name
        p.write_text(f'#!/bin/sh\nprintf \'%s\\t%s\\t%s\\n\' "$(date +%s.%N)" "{name}" "$*" >> "{log}"\nexit 1\n')
        p.chmod(0o755)


def fake_herdr(home: Path) -> None:
    d = home / ".config/herdr/sessions" / SESSION
    d.mkdir(parents=True, exist_ok=True)
    srv = socket.socket(socket.AF_UNIX)
    srv.bind(str(d / "herdr.sock"))
    srv.listen(64)

    def serve(c):
        f = c.makefile("rw")
        try:
            for line in f:
                r = json.loads(line)
                m, i = r.get("method"), r.get("id")
                if m == "ping":
                    o = {"id": i, "result": {"type": "pong", "version": "0.9.3", "protocol": 22}}
                else:
                    o = {"id": i, "error": {"code": "unsupported", "message": f"fake herdr does not implement {m}"}}
                f.write(json.dumps(o) + "\n")
                f.flush()
        except Exception:
            pass

    def loop():
        while True:
            c, _ = srv.accept()
            threading.Thread(target=serve, args=(c,), daemon=True).start()

    threading.Thread(target=loop, daemon=True).start()


class Recorder:
    def __init__(self, path: Path, t0: float):
        self.f = open(path, "a", buffering=1)
        self.t0 = t0
        self.lock = threading.Lock()

    def log(self, **kw) -> None:
        kw["t"] = round(time.time() - self.t0, 3)
        with self.lock:
            self.f.write(json.dumps(kw, ensure_ascii=False) + "\n")

    async def handle(self, reader, writer):
        try:
            head = await reader.readuntil(b"\r\n\r\n")
            lines = head.decode("latin-1").split("\r\n")
            method, target = lines[0].split(" ", 2)[:2]
            headers = {}
            for ln in lines[1:]:
                if ":" in ln:
                    k, v = ln.split(":", 1)
                    headers[k.strip().lower()] = v.strip()
            n = int(headers.get("content-length", "0") or 0)
            body = await reader.readexactly(n) if n else b""
            if method == "CONNECT":
                host, _, port = target.rpartition(":")
                self.log(kind="http", method="CONNECT", host=host, port=port, body_len=len(body))
                writer.write(b"HTTP/1.1 503 Service Unavailable\r\nContent-Length: 0\r\nConnection: close\r\n\r\n")
            else:
                u = urlsplit(target)
                keys = sorted(parse_qs(u.query).keys())
                self.log(
                    kind="http",
                    method=method,
                    host=u.hostname,
                    port=u.port,
                    path=u.path,
                    query_keys=keys,
                    auth_headers=sorted(h for h in headers if h in AUTH_LIKE),
                    user_agent=headers.get("user-agent"),
                    content_type=headers.get("content-type"),
                    body_len=len(body),
                    body_sha=hashlib.sha256(body).hexdigest()[:16],
                )
                payload = b'{"error":"recorder_offline"}'
                writer.write(
                    b"HTTP/1.1 503 Service Unavailable\r\nContent-Type: application/json\r\nContent-Length: "
                    + str(len(payload)).encode()
                    + b"\r\nConnection: close\r\n\r\n"
                    + payload
                )
            await writer.drain()
        except Exception as e:
            self.log(kind="http-error", error=type(e).__name__)
        finally:
            writer.close()


def start_recorder(path: Path, t0: float) -> Recorder:
    rec = Recorder(path, t0)
    loop = asyncio.new_event_loop()
    loop.run_until_complete(asyncio.start_server(rec.handle, "127.0.0.1", RECORDER_PORT))
    threading.Thread(target=loop.run_forever, daemon=True).start()
    return rec


def child_pid(pid: int) -> int:
    path = Path(f"/proc/{pid}/task/{pid}/children")
    for _ in range(100):
        kids = path.read_text().split() if path.exists() else []
        if kids:
            return int(kids[0])
        time.sleep(0.1)
    return 0


def check_no_egress() -> str:
    s = socket.socket()
    s.settimeout(3)
    try:
        s.connect(("1.1.1.1", 443))
        return "EXTERNAL-REACHABLE"
    except OSError as e:
        return f"no-egress:{e.errno}"
    finally:
        s.close()


def child(a) -> int:
    out = Path(a.out)
    home = out / "home"
    data = out / "data"
    bindir = out / "bin"
    tmp = out / "tmp"
    projects = out / "proj"
    cc0 = out / "cc0"
    for d in (home, data, tmp, projects, cc0):
        d.mkdir(parents=True, exist_ok=True)
    (cc0 / ".credentials.json").write_text(json.dumps({"claudeAiOauth": {"accessToken": "FAKE-NOT-REAL", "refreshToken": "FAKE-NOT-REAL", "expiresAt": 4102444800000}}))
    make_shims(bindir, out / "shims.log")
    fake_herdr(home)
    for p in ("pa", "pb"):
        (projects / p).mkdir(exist_ok=True)
        subprocess.run(["git", "init", "-qb", "main", str(projects / p)], check=True)
        subprocess.run(["git", "-C", str(projects / p), "-c", "user.name=t", "-c", "user.email=t@t", "commit", "-q", "--allow-empty", "-m", "one"], check=True)
    write_config(data, projects, LISTEN[a.role])
    write_fixtures(home, data)
    binary = Path(a.bin)
    if a.role == "go":
        argv = [*STRACE, "-o", str(out / "strace.log"), str(binary), "--live", "--data-dir", str(data)]
    else:
        argv = [*STRACE, "-o", str(out / "strace.log"), str(binary), "serve", "--config", str(data / "config.toml")]
    proxy = f"http://127.0.0.1:{RECORDER_PORT}"
    env = {
        "HOME": str(home),
        "PATH": f"{bindir}:/usr/bin:/bin",
        "TERM": "xterm",
        "TZ": "UTC",
        "RUST_LOG": "info",
        "TMPDIR": str(tmp),
        "CLAUDE_CONFIG_DIR": str(cc0),
        "HTTP_PROXY": proxy, "HTTPS_PROXY": proxy, "http_proxy": proxy, "https_proxy": proxy,
        "NO_PROXY": "127.0.0.1,localhost,::1", "no_proxy": "127.0.0.1,localhost,::1",
    }
    t0 = a.t0
    rec = start_recorder(out / "recorder.jsonl", t0)
    rec.log(kind="meta", role=a.role, egress_check=check_no_egress())
    while time.time() < t0:
        time.sleep(0.05)
    rec.log(kind="meta", role=a.role, phase="daemon-start")
    logf = open(out / "daemon.log", "w")
    proc = subprocess.Popen(argv, env=env, stdout=logf, stderr=subprocess.STDOUT, cwd=str(out))
    end = t0 + a.minutes * 60
    rc_early = None
    while time.time() < end:
        if proc.poll() is not None:
            rc_early = proc.returncode
            break
        time.sleep(1)
    rec.log(kind="meta", role=a.role, phase="stop", early_exit=rc_early)
    if proc.poll() is None:
        daemon = child_pid(proc.pid)
        if daemon:
            os.kill(daemon, signal.SIGTERM)
        try:
            proc.wait(timeout=120)
        except subprocess.TimeoutExpired:
            proc.kill()
            proc.wait()
    rec.log(kind="meta", role=a.role, phase="stopped", rc=proc.returncode)
    logf.close()
    return 0


def sandbox_cmd(base: Path, binds: list, argv: list, net: bool) -> list:
    cmd = ["bwrap", "--unshare-pid", "--ro-bind", "/usr", "/usr", "--symlink", "usr/bin", "/bin", "--symlink", "usr/lib", "/lib", "--symlink", "usr/lib64", "/lib64", "--ro-bind", "/etc", "/etc", "--proc", "/proc", "--dev", "/dev", "--tmpfs", "/tmp", "--bind", str(base), str(base), "--chdir", str(base)]
    if net:
        cmd[1:1] = ["--unshare-net"]
    for b in binds:
        cmd += ["--ro-bind", b, b]
    return cmd + argv


def prepare(a) -> int:
    base = Path(a.out)
    seed = base / "seed"
    data = seed / "data"
    home = seed / "home"
    projects = base / "proj"
    for d in (data, home, projects):
        d.mkdir(parents=True, exist_ok=True)
    for p in ("pa", "pb"):
        (projects / p).mkdir(exist_ok=True)
        subprocess.run(["git", "init", "-qb", "main", str(projects / p)], check=True)
        subprocess.run(["git", "-C", str(projects / p), "-c", "user.name=t", "-c", "user.email=t@t", "commit", "-q", "--allow-empty", "-m", "one"], check=True)
    write_config(data, projects, LISTEN["rust"])
    binds = [str(Path(a.rust_bin).parent)]
    make_shims(seed / "bin", seed / "shims.log")
    fake_herdr(home)
    env = {"HOME": str(home), "PATH": f"{seed / 'bin'}:/usr/bin:/bin", "TERM": "xterm", "TZ": "UTC", "TMPDIR": str(seed)}
    proc = subprocess.Popen(sandbox_cmd(base, binds, [a.rust_bin, "serve", "--config", str(data / "config.toml")], net=True), env=env, stdout=open(seed / "prep.log", "w"), stderr=subprocess.STDOUT)
    time.sleep(a.prep_seconds)
    daemon = child_pid(proc.pid)
    if daemon:
        os.kill(daemon, signal.SIGTERM)
        for _ in range(300):
            if not Path(f"/proc/{daemon}").exists():
                break
            time.sleep(0.1)
        if Path(f"/proc/{daemon}").exists():
            os.kill(daemon, signal.SIGKILL)
    try:
        proc.wait(timeout=60)
    except subprocess.TimeoutExpired:
        proc.kill()
        proc.wait()
    import sqlite3
    con = sqlite3.connect(str(data / "agents-manager.sqlite3"))
    con.executescript(Path(a.seed_sql).read_text())
    con.commit()
    con.close()
    for role in ("go", "rust"):
        dst = base / role / "data"
        if dst.exists():
            shutil.rmtree(dst)
        shutil.copytree(data, dst)
        role_home = base / role / "home"
        role_home.mkdir(parents=True, exist_ok=True)
        write_config(dst, projects, LISTEN[role])
        write_fixtures(role_home, dst)
    print(json.dumps({"prepared": str(base), "exit": proc.returncode}))
    return 0


EXEC_RE = re.compile(r'execve(?:at)?\((?:[^,]*, )?"([^"]*)", \[([^\]]*)\]')
CONN_INET_RE = re.compile(r'connect\([^,]*, \{sa_family=AF_INET6?, sin6?_port=htons\((\d+)\), sin6?_addr=inet_pton\(AF_INET6?, "([^"]*)"\)?.*?\}[^)]*\) = (-?\d+|\w+)')
CONN_INET4_RE = re.compile(r'connect\([^,]*, \{sa_family=AF_INET, sin_port=htons\((\d+)\), sin_addr=inet_addr\("([^"]*)"\)\}, \d+\) = (-?\d+ ?\w*)')
CONN_UNIX_RE = re.compile(r'connect\([^,]*, \{sa_family=AF_UNIX, sun_path="([^"]*)"\}, \d+\) = (-?\d+ ?\w*)')


def norm(s: str, out: Path) -> str:
    s = s.replace(str(out), "<OUT>")
    s = re.sub(r"tmp\.[A-Za-z0-9]+", "tmp.X", s)
    return re.sub(r"/proc/\d+", "/proc/N", s)


def events(role: str, base: Path):
    res = []
    rec_path = base / role / "recorder.jsonl"
    if rec_path.exists():
        for ln in rec_path.read_text().splitlines():
            e = json.loads(ln)
            if e.get("kind") == "http":
                if e["method"] == "CONNECT":
                    res.append((f"CONNECT {e['host']}:{e['port']}", "", e["t"]))
                else:
                    q = ",".join(e["query_keys"])
                    port = f":{e['port']}" if e.get("port") else ""
                    auth = "auth=Y" if e.get("auth_headers") else "auth=N"
                    res.append((f"{e['method']} {e['host']}{port}{e['path']} [{auth}]" + (f" ?{q}" if q else ""), "", e["t"]))
    sh = base / role / "shims.log"
    if sh.exists():
        for ln in sh.read_text().splitlines():
            t, name, args = (ln.split("\t") + ["", ""])[:3]
            res.append((f"exec-shim {name} {args[:120]}", "", float(t) - float(os.environ.get("AOC_T0", "0"))))
    st = base / role / "strace.log"
    if st.exists():
        for ln in st.read_text(errors="replace").splitlines():
            m = EXEC_RE.search(ln)
            if m and ln.rstrip().endswith("= 0"):
                argv = m.group(2).replace('", "', " ").strip('"')
                res.append((f"exec {os.path.basename(m.group(1))} {norm(argv, base / role)[:140]}", "", 0.0))
                continue
            m = CONN_UNIX_RE.search(ln)
            if m:
                res.append((f"connect unix {norm(m.group(1), base / role)} => {m.group(2)}", "", 0.0))
                continue
            m = CONN_INET4_RE.search(ln)
            if m:
                ip = m.group(2)
                if ip.startswith("127."):
                    continue
                res.append((f"connect tcp {ip}:{m.group(1)} => {m.group(3)}", "", 0.0))
    return res


def analyze(a) -> int:
    base = Path(a.out)
    counts = {}
    for role in ("go", "rust"):
        c = collections.Counter(k for k, _, _ in events(role, base))
        counts[role] = c
    keys = sorted(set(counts["go"]) | set(counts["rust"]))
    rows = []
    for k in keys:
        g, r = counts["go"][k], counts["rust"][k]
        rows.append((k, g, r))
    lines = ["| 出口 | Go | Rust | 只有一邊／次數不同 |", "|---|---:|---:|---|"]
    for k, g, r in rows:
        flag = "只有 Go" if r == 0 else "只有 Rust" if g == 0 else ("次數不同" if g != r else "")
        lines.append(f"| {k} | {g} | {r} | {flag} |")
    (base / "summary.md").write_text("\n".join(lines) + "\n")
    print("\n".join(lines))
    return 0


def run(a) -> int:
    base = Path(a.out)
    base.mkdir(parents=True, exist_ok=True)
    bindir = base / "bin"
    bindir.mkdir(exist_ok=True)
    harness = bindir / "outside_calls.py"
    shutil.copy(__file__, harness)
    t0 = time.time() + a.start_delay
    procs = {}
    for role, binary in (("go", a.go_bin), ("rust", a.rust_bin)):
        cmd = [
            "bwrap", "--unshare-net", "--unshare-pid",
            "--ro-bind", "/usr", "/usr", "--symlink", "usr/bin", "/bin", "--symlink", "usr/lib", "/lib", "--symlink", "usr/lib64", "/lib64",
            "--ro-bind", "/etc", "/etc", "--proc", "/proc", "--dev", "/dev", "--tmpfs", "/tmp",
            "--ro-bind", str(Path(a.go_bin).parent), str(Path(a.go_bin).parent),
            "--bind", str(base), str(base), "--chdir", str(base),
            "python3", str(harness), "--child", "--role", role, "--bin", binary,
            "--out", str(base / role), "--t0", repr(t0), "--minutes", str(a.minutes),
        ]
        procs[role] = subprocess.Popen(cmd, stdout=open(base / f"{role}.wrapper.log", "w"), stderr=subprocess.STDOUT, start_new_session=True)
    (base / "pids.json").write_text(json.dumps({r: p.pid for r, p in procs.items()}))
    print(json.dumps({"t0": t0, "pids": {r: p.pid for r, p in procs.items()}, "out": str(base)}))
    return 0


def main() -> int:
    p = argparse.ArgumentParser()
    p.add_argument("mode", choices=["run", "analyze", "prepare"], nargs="?", default="run")
    p.add_argument("--child", action="store_true")
    p.add_argument("--role", choices=["go", "rust"])
    p.add_argument("--bin")
    p.add_argument("--go-bin")
    p.add_argument("--rust-bin")
    p.add_argument("--out", required=True)
    p.add_argument("--t0", type=float, default=0.0)
    p.add_argument("--minutes", type=float, default=30.0)
    p.add_argument("--start-delay", type=float, default=30.0)
    p.add_argument("--prep-seconds", type=float, default=25.0)
    p.add_argument("--seed-sql")
    a = p.parse_args()
    if a.child:
        return child(a)
    if a.mode == "prepare":
        return prepare(a)
    if a.mode == "analyze":
        return analyze(a)
    return run(a)


if __name__ == "__main__":
    sys.exit(main())
