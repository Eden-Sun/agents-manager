#!/usr/bin/env python3
"""Put the newly built agents-managerd.exe over the last published Windows release and keep using the same install.

Usage: windows-smoke-upgrade.py <new agents-managerd.exe> <release tag>

Needs herdr, claude and an authenticated gh on the PATH. The data directory in APPDATA is set aside first.
"""
import hashlib
import json
import os
import pathlib
import re
import runpy
import shutil
import sqlite3
import subprocess
import sys
import tempfile
import zipfile

smoke = runpy.run_path(str(pathlib.Path(__file__).with_name("windows-smoke.py")))
ok = smoke["ok"]
request = smoke["request"]
wait = smoke["wait"]
DATA = pathlib.Path(os.environ["APPDATA"]) / "agents-manager"
DATABASE = DATA / "agents-manager.sqlite3"


def stop_herdr():
    subprocess.run(["herdr", "--session", "agents-manager", "server", "stop"], capture_output=True, timeout=30)


def published(tag, root):
    name = f"agents-managerd-{tag}-windows-x64.zip"
    subprocess.run(["gh", "release", "download", tag, "--pattern", name + "*", "--dir", str(root)], check=True, timeout=60)
    expected = (root / (name + ".sha256")).read_text("utf-8").split()[0]
    actual = hashlib.sha256((root / name).read_bytes()).hexdigest()
    assert actual == expected, f"published checksum mismatch: {actual} != {expected}"
    with zipfile.ZipFile(root / name) as archive:
        member = next(item for item in archive.namelist() if item.endswith("agents-managerd.exe"))
        (root / "old.exe").write_bytes(archive.read(member))
    return root / "old.exe"


def set_aside(root):
    stop_herdr()
    if DATA.exists():
        shutil.move(str(DATA), str(root / "earlier-data"))


def start(exe, log):
    os.environ["AM_NO_BROWSER"] = "1"
    daemon = smoke["Daemon"](str(exe), log)
    daemon.wait_healthy()
    wait("the address line", lambda: "Agents Manager is at http://127.0.0.1:7788" in daemon.text())
    return daemon


def page_assets():
    status, page = request("GET", "/")
    assert status == 200 and "<div id=\"root\">" in page, f"web UI: {status} {page[:300]}"
    return sorted(set(re.findall(r"/assets/[A-Za-z0-9._-]+\.(?:js|css)", page)))


def schema():
    db = sqlite3.connect(DATABASE.as_uri() + "?mode=ro", uri=True)
    try:
        return db.execute("PRAGMA user_version").fetchone()[0], db.execute("PRAGMA quick_check").fetchone()[0]
    finally:
        db.close()


def inventory(token):
    state = ok("GET", "/api/state", token=token)
    return sorted((p["id"], p["label"], sorted((b["id"], b["name"], b["kind"]) for b in p["bots"])) for p in state["projects"])


def daemon_processes():
    listed = subprocess.run(["tasklist", "/fo", "csv", "/nh"], capture_output=True, text=True, timeout=30).stdout
    return [line for line in listed.splitlines() if line.lower().startswith('"agents-managerd')]


def start_and_stop_bot(token, bot):
    status, text = request("POST", f"/api/bots/{bot}/start", {}, token, timeout=90)
    assert 200 <= status < 300, f"bot start after the upgrade: {status} {text[:1000]}"

    def screen():
        status, text = request("GET", f"/api/bots/{bot}/terminal", token=token)
        return status == 200 and len(json.loads(text).get("text", "").strip()) > 40

    wait("the claude screen", screen, 45)
    ok("POST", f"/api/bots/{bot}/stop", {}, token)


def main():
    sys.stdout.reconfigure(encoding="utf-8")
    new_exe, tag = pathlib.Path(sys.argv[1]).resolve(), sys.argv[2]
    root = pathlib.Path(tempfile.mkdtemp(prefix="am-upgrade-"))
    old_exe = published(tag, root)
    installed = root / "install" / "agents-managerd.exe"
    installed.parent.mkdir()
    shutil.copy2(old_exe, installed)
    version = lambda exe: subprocess.run([str(exe), "--version"], capture_output=True, text=True, check=True, timeout=60).stdout.strip()
    print("old:", version(installed), "| new:", version(new_exe))
    set_aside(root)
    logs = []
    try:
        old = start(installed, root / "old.log")
        logs.append(old)
        token = smoke["session"]()
        bot = smoke["claude_bot"](token)
        before, before_assets, before_schema = inventory(token), page_assets(), schema()[0]
        secret = (DATA / "ui-token").read_bytes()

        try:
            shutil.copy2(new_exe, installed)
            raise AssertionError("Windows let the running program file be overwritten")
        except PermissionError as refused:
            print("copying over the running exe is refused by Windows:", refused.strerror)
        mistake = subprocess.run([str(new_exe)], stdin=subprocess.DEVNULL, capture_output=True, timeout=60)
        said = mistake.stdout.decode("utf-8", "replace").strip()
        print(f"new exe while the old one runs: rc={mistake.returncode}: {said}")
        assert mistake.returncode == 0 and "already running" in said, (mistake.returncode, said, mistake.stderr)
        assert old.proc.poll() is None and inventory(token) == before and page_assets() == before_assets, "the running old daemon must be untouched"
        wait("one daemon process", lambda: len(daemon_processes()) == 1, 20)

        old.stop()
        old.close()
        shutil.copy2(new_exe, installed)
        new = start(installed, root / "new.log")
        logs.append(new)
        assert (DATA / "ui-token").read_bytes() == secret, "the access token changed"
        assert inventory(token) == before, ("projects and bots changed", before, inventory(token))
        after_schema, check = schema()
        backups = sorted(path.name for path in DATA.glob(DATABASE.name + ".v*.bak"))
        print(f"schema {before_schema} -> {after_schema}, quick_check {check}, backups {backups}")
        assert check == "ok" and after_schema >= before_schema, (before_schema, after_schema, check)
        if after_schema != before_schema:
            assert any(name.startswith(f"{DATABASE.name}.v{before_schema}.") for name in backups), "schema changed without a backup"
        after_assets = page_assets()
        built = pathlib.Path("web/dist/index.html").read_text("utf-8")
        assert all(asset in built for asset in after_assets) and after_assets != before_assets, ("the served page is not the new one", before_assets, after_assets)
        errors = [line for line in new.text().splitlines() if " ERROR " in line]
        print("ERROR lines after the upgrade:", errors[:10])
        assert not any("schema" in line.lower() or "sqlite" in line.lower() for line in errors), errors
        start_and_stop_bot(token, bot)
        wait("one daemon process", lambda: len(daemon_processes()) == 1, 20)
        new.stop()
        print("upgrade: ok")
    finally:
        stop_herdr()
        for daemon in logs:
            daemon.close()
            print(daemon.text()[-8000:])


if __name__ == "__main__":
    main()
