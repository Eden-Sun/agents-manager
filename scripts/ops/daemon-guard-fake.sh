#!/bin/bash

guard_free_port() {
    python3 -c 'import socket; s = socket.socket(); s.bind(("127.0.0.1", 0)); print(s.getsockname()[1])'
}

guard_fake_install() {
    local bin="$1" dir="$2"
    mkdir -p "$(dirname "$bin")" "$dir"
    cp -L "$(command -v python3)" "$bin"
    cat > "$dir/serve" <<'PY'
import fcntl, os, signal, socket, time
if os.environ.get("FAKE_NOLOCK", "0") != "1":
    lock = open(os.path.join(os.environ["FAKE_DATA"], "daemon.lock"), "a+")
    fcntl.flock(lock.fileno(), fcntl.LOCK_EX | fcntl.LOCK_NB)
if os.environ.get("FAKE_LISTEN", "1") == "1":
    srv = socket.socket()
    srv.setsockopt(socket.SOL_SOCKET, socket.SO_REUSEADDR, 1)
    srv.bind(("127.0.0.1", int(os.environ["FAKE_PORT"])))
    srv.listen(8)
def caught(signum, _frame):
    with open(os.environ["FAKE_MARKS"], "a") as f:
        f.write(str(signum) + "\n")
    os._exit(0)
for sig in (signal.SIGTERM, signal.SIGINT, signal.SIGHUP):
    signal.signal(sig, caught)
while True:
    time.sleep(0.2)
PY
}

guard_fake_start() {
    local bin="$1" dir="$2" data="$3" port="$4" marks="$5" listen="${6:-1}" i=0
    (cd "$dir" && PYTHONHOME=/usr FAKE_LISTEN="$listen" FAKE_DATA="$data" FAKE_PORT="$port" FAKE_MARKS="$marks" exec "$bin" serve) >/dev/null 2>&1 &
    GUARD_FAKE_PID=$!
    if [ "$listen" != 1 ]; then
        sleep 1
        return 0
    fi
    while [ "$i" -lt 100 ]; do
        if (exec 3<>"/dev/tcp/127.0.0.1/${port}") 2>/dev/null; then return 0; fi
        sleep 0.1
        i=$((i + 1))
    done
    return 1
}
