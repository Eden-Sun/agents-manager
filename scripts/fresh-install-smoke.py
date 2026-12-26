#!/usr/bin/env python3
"""Start a built agents-managerd with an empty HOME on Linux or macOS and check that a new install works.

Usage: fresh-install-smoke.py <agents-managerd>

It needs port 7788 and refuses to run when something already listens there. Everything it writes goes to a temporary HOME.
"""
import json
import os
import pathlib
import shutil
import signal
import socket
import stat
import subprocess
import sys
import tempfile
import time
import urllib.request

PORT = 7788
BASE = f"http://127.0.0.1:{PORT}"


def fetch(path, token=None):
    headers = {"X-AM-Token": token} if token else {}
    with urllib.request.urlopen(urllib.request.Request(BASE + path, headers=headers), timeout=10) as res:
        return res.status, res.read().decode("utf-8", "replace")


def listening(address):
    with socket.socket(socket.AF_INET, socket.SOCK_STREAM) as probe:
        probe.settimeout(2)
        return probe.connect_ex((address, PORT)) == 0


def lan_address():
    with socket.socket(socket.AF_INET, socket.SOCK_DGRAM) as probe:
        try:
            probe.connect(("192.0.2.1", 9))
        except OSError:
            return None
        return probe.getsockname()[0]


def environment(home):
    return {"HOME": str(home), "PATH": "/usr/bin:/bin:/usr/sbin:/sbin", "LANG": "C.UTF-8"}


def mode(path):
    return stat.S_IMODE(path.stat().st_mode)


def first_or_later_start(exe, home, data):
    log = home / "serve.log"
    with log.open("wb") as out:
        proc = subprocess.Popen([exe, "serve"], env=environment(home), cwd=home, stdin=subprocess.DEVNULL, stdout=out, stderr=subprocess.STDOUT)
    try:
        deadline = time.monotonic() + 60
        while True:
            assert proc.poll() is None, f"serve exited with {proc.returncode}"
            try:
                if fetch("/api/healthz")[0] == 200:
                    break
            except OSError:
                pass
            assert time.monotonic() < deadline, "timed out waiting for /api/healthz"
            time.sleep(0.2)
        status, page = fetch("/")
        assert status == 200 and '<div id="root">' in page, f"web UI: {status} {page[:300]}"
        token = json.loads(fetch("/api/session")[1])["token"]
        assert token and token == (data / "ui-token").read_text().strip(), "the page must get the token on disk"
        state = json.loads(fetch("/api/state", token)[1])
        assert state["projects"] == [], state["projects"]
        assert "external_access = false" in (data / "config.toml").read_text(), "a new install must keep network access off"
        lan = lan_address()
        assert lan is None or lan.startswith("127.") or not listening(lan), f"a new install listens on {lan}"
        proc.send_signal(signal.SIGTERM)
        code = proc.wait(60)
        assert code == 0, f"serve did not shut down cleanly: {code}"
    finally:
        if proc.poll() is None:
            proc.kill()
            proc.wait(30)
        print(log.read_text("utf-8", "replace"))


def refuse(exe, home, *wanted):
    done = subprocess.run([exe, "serve"], env=environment(home), cwd=home, stdin=subprocess.DEVNULL, stdout=subprocess.PIPE, stderr=subprocess.STDOUT, timeout=60)
    text = done.stdout.decode("utf-8", "replace")
    print(text)
    assert done.returncode == 1 and all(word in text for word in wanted), (done.returncode, text)


def hand_written(exe):
    for linked in (False, True):
        home = pathlib.Path(tempfile.mkdtemp(prefix="am-smoke-", dir="/tmp"))
        data = home / ".config" / "agents-manager"
        try:
            data.mkdir(parents=True, mode=0o700)
            config = data / "config.toml"
            target = home / "dotfiles.toml" if linked else config
            target.write_text(f'# my notes\n[server]\nlisten = "127.0.0.1:{PORT}" # keep\n')
            if linked:
                config.symlink_to(target)
            with socket.create_server(("127.0.0.1", PORT)):
                refuse(exe, home, "address already in use")
            first_or_later_start(exe, home, data)
            text = target.read_text()
            assert "# my notes" in text and "# keep" in text, text
            assert config.is_symlink() == linked, "the config link must stay a link"
        finally:
            shutil.rmtree(home)


def main():
    exe = str(pathlib.Path(sys.argv[1]).resolve())
    if listening("127.0.0.1"):
        sys.exit(f"port {PORT} is in use: this test starts its own daemon there")
    home = pathlib.Path(tempfile.mkdtemp(prefix="am-smoke-", dir="/tmp"))
    data = home / ".config" / "agents-manager"
    try:
        with socket.create_server(("127.0.0.1", PORT)):
            refuse(exe, home, "address already in use")
        for _ in range(2):
            first_or_later_start(exe, home, data)
        assert mode(data) == 0o700, oct(mode(data))
        for path in data.rglob("*"):
            assert mode(path) & 0o077 == 0, f"{path}: {oct(mode(path))}"
        (data / "config.toml").unlink()
        refuse(exe, home, "config.toml", "拒絕啟動")
        assert not (data / "config.toml").exists(), "an existing install must not get an empty config"
    finally:
        shutil.rmtree(home)
    hand_written(exe)
    print("fresh install: ok")


if __name__ == "__main__":
    main()
