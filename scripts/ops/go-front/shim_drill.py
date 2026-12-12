#!/usr/bin/env python3
import argparse, hashlib, json, os, re, shutil, signal, socket, sqlite3, subprocess, sys, time, urllib.error, urllib.request
from pathlib import Path

HERE = Path(__file__).resolve().parent
PROJECT = Path()
ULID = re.compile(r"\b[0-9A-HJKMNP-TV-Z]{26}\b")
ISO = re.compile(r"\d{4}-\d{2}-\d{2}T[\d:.]+Z")
SHIMS = ("herdr", "cargo", "pkill", "killall", "agm")
AGM_READS = [["whoami"], ["peers"], ["ledger", "list"], ["requests", "--open"]]
AGM_WRITE = ["ledger", "claim", "L1", "--expect-version", "1"]
SPAWN = ["herdr", "agent", "start", "drill-kid", "--kind", "claude", "--pane", "w1:p2"]


def guard(work: Path) -> Path:
    root = (Path.home() / "agm-shimdrill").resolve()
    work = work.resolve()
    if root not in work.parents:
        sys.exit(f"refusing: work dir must be under {root} (got {work})")
    return work


def free_port() -> int:
    s = socket.socket()
    s.bind(("127.0.0.1", 0))
    port = s.getsockname()[1]
    s.close()
    return port


def rust_shims(repo: Path) -> dict:
    herdr = re.search(r'pub const SHIM_SH: &str = r##"(.*?)"##;', (repo / "crates/am-base/src/herdr_shim.rs").read_text(), re.S).group(1)
    cargo = re.search(r'pub const SHIM_SH: &str = r##"(.*?)"##;', (repo / "crates/am-base/src/cargo_shim.rs").read_text(), re.S).group(1)
    kill_src = (repo / "crates/am-base/src/kill_shim.rs").read_text()
    tmpl = re.search(r'const TEMPLATE: &str = r####"(.*?)"####;', kill_src, re.S).group(1)
    how = re.search(r'pub const HOW_TO: &str = "(.*?)";', (repo / "crates/am-base/src/kill_guard.rs").read_text()).group(1)
    kill = tmpl.replace("@AM_HOW_TO@", how).replace("@AM_DENIED_EXIT@", "2")
    return {"herdr": herdr, "cargo": cargo, "pkill": kill, "killall": kill, "agm": (repo / "scripts/agm.py").read_text()}


def snapshot(data: Path) -> dict:
    out = {}
    for binp in sorted((data / "bots").glob("*/bin")):
        for name in SHIMS:
            p = binp / name
            if p.exists():
                st = p.stat()
                out[f"{binp.parent.name}/{name}"] = {"sha": hashlib.sha256(p.read_bytes()).hexdigest(), "ino": st.st_ino, "mtime_ns": st.st_mtime_ns}
    return out


class Procs:
    def __init__(self, log_dir: Path):
        self.log_dir = log_dir
        self.live = {}

    def start(self, tag: str, argv, env, log_name: str) -> subprocess.Popen:
        log = open(self.log_dir / log_name, "w")
        p = subprocess.Popen(argv, env=env, stdout=log, stderr=subprocess.STDOUT)
        self.live[tag] = p
        (self.log_dir / f"{tag}.pid").write_text(str(p.pid))
        return p

    def stop(self, tag: str) -> None:
        p = self.live.pop(tag, None)
        if p is None or p.poll() is not None:
            return
        os.kill(p.pid, signal.SIGTERM)
        try:
            p.wait(timeout=20)
        except subprocess.TimeoutExpired:
            os.kill(p.pid, signal.SIGKILL)
            p.wait(timeout=10)

    def stop_all(self) -> None:
        for tag in list(self.live):
            self.stop(tag)


def wait_health(port: int, proc: subprocess.Popen, timeout: int = 60) -> None:
    deadline = time.time() + timeout
    while time.time() < deadline:
        if proc.poll() is not None:
            raise SystemExit(f"daemon on {port} exited early with {proc.returncode}")
        try:
            with urllib.request.urlopen(f"http://127.0.0.1:{port}/api/healthz", timeout=2) as r:
                if r.status == 200:
                    return
        except (urllib.error.URLError, OSError):
            pass
        time.sleep(0.5)
    raise SystemExit(f"healthz timeout on {port}")


class Home:
    def __init__(self, root: Path):
        self.root = root
        self.home = root / "home"
        self.sock = self.home / ".config/herdr/sessions/agents-manager/herdr.sock"
        self.bin = root / "bin"
        self.sock.parent.mkdir(parents=True, exist_ok=True)
        self.bin.mkdir(parents=True, exist_ok=True)
        stub = self.bin / "systemctl"
        stub.write_text(f'#!/bin/sh\necho "systemctl $*" >>"{root}/fake-calls.log"\nexit 1\n')
        stub.chmod(0o755)

    def env(self) -> dict:
        return {"PATH": f"{self.bin}:/usr/bin:/bin", "HOME": str(self.home), "TMPDIR": str(self.home), "HERDR_SOCKET_PATH": str(self.sock)}


def start_herdr(procs: Procs, tag: str, home: Home) -> None:
    if home.sock.exists():
        home.sock.unlink()
    procs.start(tag, [sys.executable, str(HERE / "shim_drill_fake_herdr.py"), str(home.sock), str(home.root / "herdr-calls.log")], {"PATH": "/usr/bin:/bin"}, f"{tag}.log")
    for _ in range(40):
        if home.sock.exists():
            return
        time.sleep(0.1)
    raise SystemExit("fake herdr socket did not appear")


def write_config(root: Path, data: Path, port: int) -> Path:
    data.mkdir(parents=True, exist_ok=True)
    cfg = data / "config.toml"
    project = PROJECT
    cfg.write_text(
        f'[server]\nlisten = "127.0.0.1:{port}"\ndata_dir = "{data}"\n'
        f"[[projects]]\nid = 'p1'\nlabel = 'drill project'\nhost = 'local'\npath = '{project}'\n"
        "[[projects.bots]]\nid = 'b1'\nname = 'drill-bot-one'\nkind = 'claude'\n"
        "[[projects.bots]]\nid = 'b2'\nname = 'drill-bot-two'\nkind = 'claude'\n"
    )
    return cfg


def seed(data: Path, project_dir: Path) -> None:
    project_dir.mkdir(parents=True, exist_ok=True)
    c = sqlite3.connect(data / "agents-manager.sqlite3", timeout=10)
    ts = "2026-03-01T00:00:00.000Z"
    rows = c.execute("SELECT COUNT(*) FROM bots WHERE id IN ('b1','b2') AND project_id='p1'").fetchone()[0]
    if rows != 2:
        raise SystemExit(f"config projection did not create the drill bots (found {rows})")
    c.execute("UPDATE bots SET hook_token='tok-b1' WHERE id='b1'")
    c.execute("UPDATE bots SET hook_token='tok-b2' WHERE id='b2'")
    c.execute("INSERT INTO ledger_items (id, project_id, code_no, title, status, created_at, updated_at, version) VALUES ('li1','p1',1,'drill item one','following',?,?,1)", (ts, ts))
    c.commit()
    c.close()


def write_shims(data: Path, shims: dict) -> None:
    for bot in ("b1", "b2"):
        (data / "bots" / bot / "bin").mkdir(parents=True, exist_ok=True)
    for name in SHIMS:
        p = data / "bots/b1/bin" / name
        p.write_text(shims[name])
        p.chmod(0o755)
    stale = data / "bots/b2/bin/herdr"
    stale.write_text(shims["herdr"] + "# stale-drill\n")
    stale.chmod(0o755)


def runtime_dir(root: Path, port: int) -> Path:
    d = root / "agm-runtime"
    d.mkdir(parents=True, exist_ok=True)
    f = d / "runtime.json"
    f.write_text(json.dumps({"daemon_url": f"http://127.0.0.1:{port}", "token": "drill-user-token", "manager_bot_id": "b1"}))
    f.chmod(0o600)
    return d


def normalize(text: str, port: int, root: Path) -> str:
    text = text.replace(str(root), "<ROOT>").replace(f"127.0.0.1:{port}", "<DAEMON>")
    return ISO.sub("<TS>", ULID.sub("<ULID>", text))


def agm(repo: Path, root: Path, port: int, args: list) -> dict:
    env = {"PATH": "/usr/bin:/bin", "HOME": str(root / "home"), "AGM_RUNTIME_DIR": str(runtime_dir(root, port)), "AM_BOT_ID": "b1", "AM_BOT_TOKEN": "tok-b1", "AM_PROJECT_ID": "p1", "AM_DAEMON_URL": f"http://127.0.0.1:{port}"}
    p = subprocess.run([sys.executable, str(repo / "scripts/agm.py"), *args], env=env, capture_output=True, text=True, timeout=60)
    return {"args": args, "rc": p.returncode, "stdout": normalize(p.stdout, port, root), "stderr": normalize(p.stderr, port, root)}


def shim_call(root: Path, port: int, argv: list, extra: dict) -> dict:
    real = root / "bin/herdr-real"
    real.write_text("#!/bin/sh\necho \"real-herdr $*\"\nexit 5\n")
    real.chmod(0o755)
    env = {"PATH": f"{root / 'data/bots/b1/bin'}:/usr/bin:/bin", "HOME": str(root / "home"), "AM_REAL_HERDR": str(real), "AM_BOT_ID": "b1", "AM_BOT_TOKEN": "tok-b1"}
    if port:
        env["AM_PORT"] = str(port)
    env.update(extra)
    p = subprocess.run(argv, env=env, capture_output=True, text=True, timeout=60)
    return {"argv": argv, "rc": p.returncode, "stdout": normalize(p.stdout, port or 0, root), "stderr": normalize(p.stderr, port or 0, root)}


def db_state(data: Path) -> dict:
    c = sqlite3.connect(f"file:{data / 'agents-manager.sqlite3'}?mode=ro", uri=True)
    items = c.execute("SELECT code_no, status, owner_bot_id, version FROM ledger_items ORDER BY code_no").fetchall()
    events = c.execute("SELECT action, actor, from_owner, to_owner, version FROM ledger_events ORDER BY version, action").fetchall()
    c.close()
    return {"items": items, "events": events}


def daemon_round(kind: str, binp: Path, root: Path, procs: Procs, repo: Path, home: Home) -> dict:
    data = root / "data"
    port = free_port()
    write_config(root, data, port)
    start_herdr(procs, f"herdr-{kind}", home)
    pre = snapshot(data)
    argv = [str(binp), "serve", "--config", str(data / "config.toml")] if kind == "rust" else [str(binp), "--live", "--port", str(port), "--data-dir", str(data)]
    proc = procs.start(kind, argv, home.env(), f"{kind}.log")
    wait_health(port, proc)
    out = {"port": port, "pre_start": pre, "after_start": snapshot(data)}
    out["agm_reads"] = [agm(repo, root, port, a) for a in AGM_READS]
    out["agm_write"] = agm(repo, root, port, AGM_WRITE)
    out["agm_reads_after_write"] = [agm(repo, root, port, a) for a in AGM_READS]
    out["spawn_via_shim"] = shim_call(root, port, SPAWN, {})
    out["db"] = db_state(data)
    procs.stop(kind)
    procs.stop(f"herdr-{kind}")
    out["after_stop"] = snapshot(data)
    return out


def rollback_round(rust: Path, root: Path, procs: Procs, repo: Path, home: Home) -> dict:
    data = root / "data"
    port = free_port()
    write_config(root, data, port)
    start_herdr(procs, "herdr-rollback", home)
    pre = snapshot(data)
    proc = procs.start("rollback-rust", [str(rust), "serve", "--config", str(data / "config.toml")], home.env(), "rollback-rust.log")
    wait_health(port, proc)
    out = {"pre_start": pre, "after_start": snapshot(data)}
    out["agm_reads"] = [agm(repo, root, port, a) for a in AGM_READS]
    out["spawn_via_shim"] = shim_call(root, port, SPAWN, {})
    procs.stop("rollback-rust")
    procs.stop("herdr-rollback")
    return out


def local_shim_checks(root: Path) -> dict:
    return {
        "child_refused": shim_call(root, 0, ["herdr", "agent", "start", "drill-kid", "--kind", "claude", "--pane", "w1:p2"], {"AM_CHILD_OF": "p1"}),
        "pkill_denied": shim_call(root, 0, ["pkill", "-f", "drill-pattern"], {}),
        "no_daemon_spawn": shim_call(root, free_port(), SPAWN, {}),
    }


def main() -> int:
    ap = argparse.ArgumentParser()
    ap.add_argument("--work", required=True)
    ap.add_argument("--rust", required=True)
    ap.add_argument("--go", required=True)
    ap.add_argument("--repo", required=True)
    args = ap.parse_args()
    work = guard(Path(args.work))
    repo = Path(args.repo).resolve()
    rust, go = Path(args.rust), Path(args.go)
    if work.exists():
        shutil.rmtree(work)
    work.mkdir(parents=True)
    global PROJECT
    PROJECT = work / "fixture" / "project"
    shims = rust_shims(repo)
    report = {"work": str(work), "canonical": {k: hashlib.sha256(v.encode()).hexdigest() for k, v in shims.items()}}
    procs = Procs(work)
    try:
        fixture = work / "fixture"
        fhome = Home(fixture)
        fport = free_port()
        write_config(fixture, fixture / "data", fport)
        start_herdr(procs, "herdr-fixture", fhome)
        proc = procs.start("fixture-rust", [str(rust), "serve", "--config", str(fixture / "data" / "config.toml")], fhome.env(), "fixture-rust.log")
        wait_health(fport, proc)
        seed(fixture / "data", fixture / "project")
        write_shims(fixture / "data", shims)
        procs.stop("fixture-rust")
        procs.stop("herdr-fixture")
        report["fixture_shims"] = snapshot(fixture / "data")
        rounds = {}
        for name, binp, kind in (("control-rust", rust, "rust"), ("test-go-live", go, "go")):
            root = work / name
            shutil.copytree(fixture, root, symlinks=True, ignore=shutil.ignore_patterns("*.sock"))
            rounds[name] = daemon_round(kind, binp, root, procs, repo, Home(root))
        report["rounds"] = rounds
        report["local_shim_checks"] = local_shim_checks(work / "control-rust")
        report["rollback"] = rollback_round(rust, work / "test-go-live", procs, repo, Home(work / "test-go-live"))
    finally:
        procs.stop_all()
    (work / "report.json").write_text(json.dumps(report, ensure_ascii=False, indent=2))
    print(json.dumps(summarize(report), ensure_ascii=False, indent=2))
    return 0


def same_entry(a: dict, b: dict) -> bool:
    return a == b


def canon(text: str) -> str:
    try:
        return json.dumps(json.loads(text), sort_keys=True, ensure_ascii=False)
    except ValueError:
        return text


def same_result(a: dict, b: dict, raw: bool) -> bool:
    if a["rc"] != b["rc"]:
        return False
    if raw:
        return a["stdout"] == b["stdout"] and a["stderr"] == b["stderr"]
    return canon(a["stdout"]) == canon(b["stdout"]) and canon(a["stderr"]) == canon(b["stderr"])


def summarize(report: dict) -> dict:
    fx = report["fixture_shims"]
    go = report["rounds"]["test-go-live"]
    ctrl = report["rounds"]["control-rust"]
    rb = report["rollback"]
    canon = report["canonical"]
    b1 = [k for k in fx if k.startswith("b1/")]
    go_untouched = all(same_entry(go["after_start"].get(k, {}), go["pre_start"].get(k, {})) for k in b1)
    stale_fixed = go["after_start"].get("b2/herdr", {}).get("sha") == canon["herdr"]
    rb_no_rewrite = rb["pre_start"] == rb["after_start"]

    def diff_idx(a: list, b: list, raw: bool) -> list:
        return [i for i, (x, y) in enumerate(zip(a, b)) if not same_result(x, y, raw)] + ([] if len(a) == len(b) else ["len"])

    return {
        "go_start_left_b1_shims_untouched": go_untouched,
        "go_start_fixed_stale_b2_herdr": stale_fixed,
        "rollback_rust_start_rewrote_nothing": rb_no_rewrite,
        "agm_reads_rc": {"control": [x["rc"] for x in ctrl["agm_reads"]], "go": [x["rc"] for x in go["agm_reads"]], "rollback": [x["rc"] for x in rb["agm_reads"]]},
        "agm_reads_diff_idx": diff_idx(ctrl["agm_reads"], go["agm_reads"], False),
        "agm_reads_raw_diff_idx": diff_idx(ctrl["agm_reads"], go["agm_reads"], True),
        "agm_write_same": same_result(ctrl["agm_write"], go["agm_write"], False),
        "agm_write_raw_same": same_result(ctrl["agm_write"], go["agm_write"], True),
        "agm_reads_after_write_diff_idx": diff_idx(ctrl["agm_reads_after_write"], go["agm_reads_after_write"], False),
        "db_same": ctrl["db"] == go["db"],
        "spawn_via_shim_same": ctrl["spawn_via_shim"] == go["spawn_via_shim"],
        "spawn_via_shim_rollback_same": go["spawn_via_shim"] == rb["spawn_via_shim"],
        "local_shim_rc": {k: v["rc"] for k, v in report["local_shim_checks"].items()},
    }


if __name__ == "__main__":
    sys.exit(main())
