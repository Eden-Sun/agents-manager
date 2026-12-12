#!/usr/bin/env python3
import argparse
import base64
import http.client
import json
import os
import re
import shutil
import socket
import socketserver
import statistics
import subprocess
import sys
import threading
import time
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
from pathlib import Path

DB_NAME = "agents-manager.sqlite3"
HOOK_TOKEN = "fake-soak-hook"
CLK = os.sysconf("SC_CLK_TCK")
READ_PATHS = {
    "state": "/api/state",
    "messages": "/api/bots/fixture-01/messages?limit=100",
    "lineage": "/api/projects/fixture/lineage",
    "translate_records": "/api/translate-records",
    "assignments": "/api/supervisor/assignments",
    "schedules": "/api/projects/fixture/schedules",
    "quota": "/api/quota",
}


def free_port():
    s = socket.socket()
    s.bind(("127.0.0.1", 0))
    port = s.getsockname()[1]
    s.close()
    if port in (7788, 7791):
        return free_port()
    return port


class Stub(BaseHTTPRequestHandler):
    hits = 0

    def do_GET(self):
        Stub.hits += 1
        self.send_response(502)
        self.end_headers()

    do_POST = do_GET
    do_PUT = do_GET
    do_DELETE = do_GET

    def log_message(self, *a):
        pass


def start_stub():
    srv = ThreadingHTTPServer(("127.0.0.1", 0), Stub)
    threading.Thread(target=srv.serve_forever, daemon=True).start()
    return srv


class FakeHerdr(socketserver.ThreadingUnixStreamServer):
    daemon_threads = True


class FakeHerdrHandler(socketserver.StreamRequestHandler):
    def handle(self):
        line = self.rfile.readline()
        if not line:
            return
        try:
            req = json.loads(line)
        except ValueError:
            req = {}
        result = {"version": "0.0.0-soak", "protocol": 1} if req.get("method") == "ping" else {}
        self.wfile.write((json.dumps({"id": req.get("id"), "result": result}) + "\n").encode())


def start_fake_herdr(sock_path):
    Path(sock_path).parent.mkdir(parents=True, exist_ok=True)
    if os.path.exists(sock_path):
        os.unlink(sock_path)
    srv = FakeHerdr(sock_path, FakeHerdrHandler)
    threading.Thread(target=srv.serve_forever, daemon=True).start()
    return srv


def write_fakebin(bindir):
    bindir.mkdir(parents=True, exist_ok=True)
    for name in ("claude", "codex", "grok", "agy", "herdr"):
        p = bindir / name
        p.write_text("#!/bin/sh\nexit 0\n")
        p.chmod(0o755)


class Daemon:
    def __init__(self, target, binpath, root, stub_port, pprof_port):
        self.target = target
        self.root = root
        self.home = root / "home"
        self.data = root / "data"
        self.bindir = root / "bin"
        self.port = free_port()
        self.pprof_port = pprof_port
        self.token = os.urandom(16).hex()
        self.binpath = binpath
        self.stub_port = stub_port
        self.proc = None

    def prepare(self, db_source):
        for d in (self.home, self.data, self.root / "run"):
            d.mkdir(parents=True, exist_ok=True)
        shutil.copyfile(db_source, self.data / DB_NAME)
        (self.data / "ui-token").write_text(self.token)
        (self.data / "ui-token").chmod(0o600)
        write_fakebin(self.bindir)
        start_fake_herdr(str(self.home / ".config" / "herdr" / "herdr.sock"))
        start_fake_herdr(str(self.home / ".config" / "herdr" / "sessions" / "agents-manager" / "herdr.sock"))
        base = Path(str(db_source) + ".config.toml").read_text(encoding="utf-8")
        (self.data / "config.toml").write_text(f'[server]\nlisten = "127.0.0.1:{self.port}"\n\n' + base)

    def start(self):
        env = {
            "HOME": str(self.home),
            "XDG_RUNTIME_DIR": str(self.root / "run"),
            "PATH": f"{self.bindir}:/usr/bin:/bin",
            "AM_DATA_DIR": str(self.data),
            "AGM_SOAK_PPROF": f"127.0.0.1:{self.pprof_port}",
            "LANG": "C.UTF-8",
        }
        if self.target == "go":
            argv = [self.binpath, "--live", "--port", str(self.port), "--data-dir", str(self.data)]
        else:
            argv = [self.binpath, "serve", "--config", str(self.data / "config.toml")]
        log = open(self.root / "daemon.log", "ab")
        self.proc = subprocess.Popen(argv, env=env, stdout=log, stderr=subprocess.STDOUT,
                                     cwd=str(self.root), start_new_session=True)
        self.t0 = time.time()

    def request(self, method, path, body=None, hook=False, timeout=30):
        conn = http.client.HTTPConnection("127.0.0.1", self.port, timeout=timeout)
        headers = {"X-AM-Token": self.token}
        data = None
        if body is not None:
            data = json.dumps(body).encode()
            headers["Content-Type"] = "application/json"
        if hook:
            headers["X-AM-Bot-Token"] = HOOK_TOKEN
        start = time.perf_counter()
        try:
            conn.request(method, path, body=data, headers=headers)
            resp = conn.getresponse()
            payload = resp.read()
            status = resp.status
        finally:
            conn.close()
        return status, payload, (time.perf_counter() - start) * 1000

    def sample(self):
        pid = self.proc.pid
        fields = open(f"/proc/{pid}/stat").read().rsplit(")", 1)[1].split()
        cpu = (int(fields[11]) + int(fields[12])) / CLK
        status = open(f"/proc/{pid}/status").read()
        rss = int(re.search(r"VmRSS:\s+(\d+)", status).group(1))
        threads = int(re.search(r"Threads:\s+(\d+)", status).group(1))
        fds = len(os.listdir(f"/proc/{pid}/fd"))
        wal = self.data / (DB_NAME + "-wal")
        return {
            "t": round(time.time() - self.t0, 1), "cpu_s": round(cpu, 2), "rss_mb": round(rss / 1024, 1),
            "threads": threads, "fds": fds, "wal_mb": round(wal.stat().st_size / 2**20, 2) if wal.exists() else 0,
            "goroutines": self.goroutines(),
        }

    def goroutines(self):
        if self.target != "go":
            return None
        try:
            conn = http.client.HTTPConnection("127.0.0.1", self.pprof_port, timeout=5)
            conn.request("GET", "/debug/pprof/goroutine?debug=1")
            first = conn.getresponse().readline().decode()
            conn.close()
            return int(re.search(r"total (\d+)", first).group(1))
        except (OSError, AttributeError, ValueError):
            return None

    def wait_ready(self, limit=300):
        deadline = time.time() + limit
        while time.time() < deadline:
            if self.proc.poll() is not None:
                raise RuntimeError(f"{self.target} exited during startup rc={self.proc.returncode}")
            try:
                if self.request("GET", "/api/healthz", timeout=5)[0] == 200:
                    ready_at = time.time() - self.t0
                    time.sleep(5)
                    if self.proc.poll() is None and self.request("GET", "/api/healthz", timeout=5)[0] == 200:
                        return ready_at
                    raise RuntimeError(f"{self.target} went down within 5s of ready rc={self.proc.poll()}")
            except OSError:
                pass
            time.sleep(0.05)
        raise RuntimeError(f"{self.target} not ready after {limit}s")

    def stop(self, limit=120):
        t0 = time.time()
        self.proc.terminate()
        try:
            rc = self.proc.wait(timeout=limit)
            return round(time.time() - t0, 3), rc, False
        except subprocess.TimeoutExpired:
            self.proc.kill()
            self.proc.wait()
            return round(time.time() - t0, 3), self.proc.returncode, True


def summarize(values):
    if not values:
        return {"n": 0}
    s = sorted(values)
    n = len(s)
    return {"n": n, "p50_ms": round(statistics.median(s), 2), "p95_ms": round(s[min(n - 1, int(round(0.95 * (n - 1))))], 2),
            "max_ms": round(s[-1], 2)}


def api_phase(d, n):
    out = {}
    for name, path in READ_PATHS.items():
        values, bad = [], 0
        for _ in range(n):
            status, _, ms = d.request("GET", path)
            if status != 200:
                bad += 1
            values.append(ms)
        out[name] = dict(summarize(values), non_200=bad)
    return out


def ws_listen(port, token, record, stop):
    sock = socket.create_connection(("127.0.0.1", port), timeout=5)
    key = base64.b64encode(os.urandom(16)).decode()
    sock.sendall((f"GET /ws?token={token} HTTP/1.1\r\nHost: 127.0.0.1:{port}\r\nUpgrade: websocket\r\nConnection: Upgrade\r\n"
                  f"Sec-WebSocket-Key: {key}\r\nSec-WebSocket-Version: 13\r\n\r\n").encode())
    head = b""
    while b"\r\n\r\n" not in head:
        chunk = sock.recv(1)
        if not chunk:
            raise RuntimeError("ws closed during handshake")
        head += chunk
    if b" 101 " not in head.split(b"\r\n", 1)[0]:
        raise RuntimeError("ws handshake refused: " + head.split(b"\r\n", 1)[0].decode(errors="replace"))
    sock.settimeout(1)

    def recv_exact(n):
        buf = b""
        while len(buf) < n:
            if stop.is_set():
                raise EOFError
            try:
                chunk = sock.recv(n - len(buf))
            except socket.timeout:
                continue
            if not chunk:
                raise EOFError
            buf += chunk
        return buf

    try:
        while not stop.is_set():
            b0, b1 = recv_exact(2)
            op = b0 & 0x0F
            length = b1 & 0x7F
            if length == 126:
                length = int.from_bytes(recv_exact(2), "big")
            elif length == 127:
                length = int.from_bytes(recv_exact(8), "big")
            payload = recv_exact(length) if length else b""
            if op == 1:
                record(payload.decode(errors="replace"), time.perf_counter())
    except EOFError:
        pass
    finally:
        sock.close()


def burst_phase(d, rounds, bots, round_base=0):
    results = []
    for rnd in range(round_base + 1, round_base + rounds + 1):
        keys = {b: f"reply live-soak-{rnd}-{b}" for b in bots}
        seen_ws, seen_msg = {}, {}
        ws_stop = threading.Event()
        lock = threading.Lock()

        def on_frame(text, when):
            with lock:
                for b, key in keys.items():
                    if key in text and b not in seen_ws:
                        seen_ws[b] = when

        ws_thread = threading.Thread(target=ws_listen, args=(d.port, d.token, on_frame, ws_stop), daemon=True)
        ws_thread.start()
        time.sleep(0.3)
        for b in bots:
            d.request("POST", "/hook/claude", body={
                "bot_id": b, "provider": "claude", "run_id": f"{b}-current", "received_at": "2025-01-03T00:00:00Z",
                "payload": {"hook_event_name": "UserPromptSubmit", "session_id": f"{b}-session",
                            "prompt_id": f"live-soak-{rnd}-{b}", "prompt": f"question live-soak-{rnd}-{b}"},
            }, hook=True)
        sent, acks, saved = {}, {}, {}
        go = threading.Barrier(len(bots) + 1)

        def send_stop(b):
            go.wait()
            sent[b] = time.perf_counter()
            status, _, ms = d.request("POST", "/hook/claude", body={
                "bot_id": b, "provider": "claude", "run_id": f"{b}-current", "received_at": "2025-01-03T00:00:01Z",
                "payload": {"hook_event_name": "Stop", "session_id": f"{b}-session",
                            "prompt_id": f"live-soak-{rnd}-{b}", "last_assistant_message": keys[b]},
            }, hook=True)
            acks[b] = (status, ms)

        threads = [threading.Thread(target=send_stop, args=(b,)) for b in bots]
        for t in threads:
            t.start()
        go.wait()
        deadline = time.time() + 30
        while time.time() < deadline:
            pending = [b for b in bots if b not in seen_msg]
            for b in pending:
                status, payload, _ = d.request("GET", f"/api/bots/{b}/messages?limit=5")
                if status == 200 and keys[b].encode() in payload:
                    seen_msg[b] = time.perf_counter()
            with lock:
                done = len(seen_ws) == len(bots) and len(seen_msg) == len(bots)
            if done:
                break
            time.sleep(0.05)
        for t in threads:
            t.join()
        ws_stop.set()
        ws_thread.join(timeout=5)
        with lock:
            ws_ok = len(seen_ws)
        results.append({
            "round": rnd, "bots": len(bots), "ack_non_200": sum(1 for s, _ in acks.values() if s != 200),
            "stop_ack": summarize([ms for _, ms in acks.values()]),
            "ws_push": summarize([(seen_ws[b] - sent[b]) * 1000 for b in bots if b in seen_ws and b in sent]),
            "messages_visible": summarize([(seen_msg[b] - sent[b]) * 1000 for b in bots if b in seen_msg and b in sent]),
            "ws_seen": ws_ok, "messages_seen": len(seen_msg),
        })
    return results


def fetch_cpu(port, seconds, path):
    conn = http.client.HTTPConnection("127.0.0.1", port, timeout=seconds + 30)
    conn.request("GET", f"/debug/pprof/profile?seconds={seconds}")
    path.write_bytes(conn.getresponse().read())
    conn.close()


def pprof_capture(d, pdir, seconds):
    cpu = threading.Thread(target=fetch_cpu, args=(d.pprof_port, seconds, pdir / "cpu.pb.gz"), daemon=True)
    cpu.start()
    n = 0
    end = time.time() + seconds
    with open(pdir / "goroutines.txt", "w") as out:
        while time.time() < end:
            try:
                conn = http.client.HTTPConnection("127.0.0.1", d.pprof_port, timeout=5)
                conn.request("GET", "/debug/pprof/goroutine?debug=2")
                body = conn.getresponse().read().decode(errors="replace")
                conn.close()
                out.write(f"=== snapshot {n} t={time.time():.3f}\n{body}\n")
                n += 1
            except OSError:
                pass
            time.sleep(0.05)
    cpu.join(timeout=seconds + 40)


def sample_loop(d, seconds, label, samples, every):
    end = time.time() + seconds
    while time.time() < end:
        time.sleep(min(every, max(0.0, end - time.time())))
        s = d.sample()
        s["phase"] = label
        samples.append(s)


def main():
    p = argparse.ArgumentParser()
    p.add_argument("--target", choices=["go", "rust"], required=True)
    p.add_argument("--bin", required=True)
    p.add_argument("--db", required=True, help="synthetic database to copy for this run")
    p.add_argument("--work", required=True)
    p.add_argument("--out", required=True)
    p.add_argument("--phases", default="ready,idle,api,shutdown")
    p.add_argument("--idle-seconds", type=int, default=600)
    p.add_argument("--sample-every", type=float, default=15)
    p.add_argument("--api-n", type=int, default=50)
    p.add_argument("--burst-rounds", type=int, default=3)
    p.add_argument("--burst-bots", type=int, default=20)
    p.add_argument("--long-minutes", type=int, default=60)
    p.add_argument("--pprof-dir", default="")
    p.add_argument("--long-burst-every", type=int, default=5)
    a = p.parse_args()
    phases = a.phases.split(",")
    root = Path(a.work) / f"{a.target}-{int(time.time())}"
    stub = start_stub()
    d = Daemon(a.target, a.bin, root, stub.server_address[1], free_port())
    d.prepare(a.db)
    result = {"target": a.target, "bin": a.bin, "root": str(root), "stub_port": stub.server_address[1]}

    def save():
        Path(a.out).write_text(json.dumps(result, indent=1))

    d.start()
    if "ready" in phases:
        result["ready_s"] = round(d.wait_ready(), 3)
        result["after_ready"] = d.sample()
        save()
    samples = []
    if "idle" in phases:
        sample_loop(d, a.idle_seconds, "idle", samples, a.sample_every)
        first, last = samples[0], samples[-1]
        result["idle"] = {
            "seconds": a.idle_seconds,
            "cpu_pct_one_core": round(100 * (last["cpu_s"] - result["after_ready"]["cpu_s"]) / max(1e-9, last["t"] - result["after_ready"]["t"]), 2),
            "rss_mb_first": first["rss_mb"], "rss_mb_last": last["rss_mb"], "rss_mb_max": max(s["rss_mb"] for s in samples),
            "samples": samples,
        }
        save()
    if "api" in phases:
        result["api"] = api_phase(d, a.api_n)
        save()
    if "burst" in phases:
        bots = [f"fixture-{i:02d}" for i in range(1, a.burst_bots + 1)]
        prof_threads = []
        if a.pprof_dir and a.target == "go":
            pdir = Path(a.pprof_dir)
            pdir.mkdir(parents=True, exist_ok=True)
            prof_threads.append(threading.Thread(target=pprof_capture, args=(d, pdir, a.burst_rounds * 12), daemon=True))
            prof_threads[-1].start()
        result["burst"] = burst_phase(d, a.burst_rounds, bots)
        for t in prof_threads:
            t.join(timeout=60)
        save()
    result["stub_hits"] = Stub.hits
    if "long" in phases:
        bots = [f"fixture-{i:02d}" for i in range(1, a.burst_bots + 1)]
        long_samples, long_bursts = [], []
        end = time.time() + a.long_minutes * 60
        next_burst = time.time()
        rnd = 0
        while time.time() < end:
            if time.time() >= next_burst:
                long_bursts.extend(burst_phase(d, 1, bots, round_base=rnd))
                rnd += 1
                next_burst += a.long_burst_every * 60
            s = d.sample()
            s["phase"] = "long"
            long_samples.append(s)
            time.sleep(max(0.0, 60 - (time.time() % 60)))
        result["long"] = {"minutes": a.long_minutes, "burst_every_min": a.long_burst_every, "samples": long_samples, "bursts": long_bursts}
        save()
    if "shutdown" in phases:
        secs, rc, killed = d.stop()
        result["shutdown_s"] = secs
        result["exit_code"] = rc
        result["killed"] = killed
        save()
    stub.shutdown()
    print(json.dumps({k: v for k, v in result.items() if k not in ("idle",)}, indent=1))


if __name__ == "__main__":
    main()
