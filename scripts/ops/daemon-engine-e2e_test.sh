#!/bin/bash
set -u
HERE="$(cd "$(dirname "$0")" && pwd)"
. "${HERE}/ops-test-guard.sh"
ops_test_guard
if [ "${AGM_E2E_ISOLATED:-}" != 1 ]; then
    echo "e2e: 只准在 3060 的隔離環境跑（要求 AGM_E2E_ISOLATED=1）" >&2
    exit 3
fi
for v in AGM_E2E_RUST_BIN AGM_E2E_GO_BIN AGM_E2E_CHECKOUT AGM_E2E_HERDR AGM_E2E_RUST_DB_RS; do
    [ -n "$(eval echo "\${$v:-}")" ] || { echo "e2e: 缺 $v" >&2; exit 2; }
done

PASS=0
FAIL=0
ok() { echo "ok   - $1"; PASS=$((PASS + 1)); }
bad() { echo "FAIL - $1"; FAIL=$((FAIL + 1)); }
check_eq() { if [ "$2" = "$3" ]; then ok "$1"; else bad "$1（預期 '$2'，實際 '$3'）"; fi; }
check_cmp() { if cmp -s "$2" "$3"; then ok "$1"; else bad "$1（內容被改動）"; fi; }

TMP=$(mktemp -d "${TMPDIR:-/tmp}/daemon-e2e.XXXXXX")
REAL_HOME="$HOME"
export XDG_RUNTIME_DIR="${XDG_RUNTIME_DIR:-/run/user/$(id -u)}"
reap_e2e() {
    local p e
    for p in $(pgrep -x agents-managerd 2>/dev/null; pgrep -x agents-managerd-go 2>/dev/null); do
        e=$(readlink "/proc/$p/exe" 2>/dev/null)
        case "$e" in
            /tmp/daemon-e2e.*) kill -TERM "$p" 2>/dev/null || true ;;
        esac
    done
    sleep 2
    for p in $(pgrep -x agents-managerd 2>/dev/null; pgrep -x agents-managerd-go 2>/dev/null); do
        e=$(readlink "/proc/$p/exe" 2>/dev/null)
        case "$e" in
            /tmp/daemon-e2e.*) kill -KILL "$p" 2>/dev/null || true ;;
        esac
    done
}
cleanup() {
    local p
    reap_e2e
    for p in $(pgrep -f "herdr --session e2e-[a-z-]*-$$" 2>/dev/null || true); do kill -KILL "$p" 2>/dev/null || true; done
    if [ "${AGM_E2E_KEEP:-}" != 1 ]; then rm -rf "$TMP"; else echo "e2e: 保留 $TMP" >&2; fi
}
trap cleanup EXIT

BIN="$TMP/bin"
mkdir -p "$BIN"
cat > "$BIN/sqlite3" <<'PY'
#!/usr/bin/env python3
import sqlite3, sys
args = [a for a in sys.argv[1:] if not a.startswith("-")]
db = args[0] if args else ":memory:"
sql = " ".join(args[1:]) if len(args) > 1 else sys.stdin.read()
con = sqlite3.connect(db)
if sql.startswith(".backup "):
    dst = sqlite3.connect(sql.split(None, 1)[1].strip())
    con.backup(dst)
    dst.close()
    raise SystemExit(0)
cur = con.executescript(sql) if sql.count(";") > 1 and not sql.lstrip().upper().startswith("SELECT") else None
if cur is None:
    for r in (con.execute(sql).fetchall() if sql.strip() else []):
        print("|".join("" if v is None else str(v) for v in r))
con.commit()
PY
chmod +x "$BIN/sqlite3"
cat > "$BIN/agm" <<'STUB'
#!/bin/bash
echo "$*" >> "$AGM_DIR/calls.log"
sub=""; op=""
for a in "$@"; do
  case "$a" in --*) continue ;; esac
  if [ -z "$sub" ]; then sub="$a"; elif [ -z "$op" ]; then op="$a"; fi
done
case "$sub:$op" in
  lease:acquire) echo '{"lease":{"held":true,"fence":"f-e2e"},"approval":{"id":"ap-e2e"},"safety":{"escalated":false},"lease_token":"tok-e2e"}' ;;
  lease:safety) echo '{"safe":true,"status":"idle"}' ;;
  lease:renew | lease:release) echo '{"ok":true}' ;;
  lease:status) echo '{"held":true}' ;;
  state:*) echo '{"bots":[{"id":"b1","name":"alpha"}]}' ;;
  supervisor:*) python3 -c 'import json,os,urllib.request
tok = open(os.path.join(os.environ["AM_DATA"], "ui-token")).read().strip()
req = urllib.request.Request("http://127.0.0.1:%s/api/supervisor" % os.environ["AM_PORT_SWAP"], headers={"X-AM-Token": tok})
d = json.load(urllib.request.urlopen(req, timeout=5))
sup = d.get("supervisor") if isinstance(d.get("supervisor"), dict) else d
st = sup.get("status")
print(json.dumps({"status": "idle" if st in (None, "", "not_configured") else st, "last_deploy":d.get("last_deploy") or sup.get("last_deploy") or {}}))' ;;
  health:*) exit "${STUB_HEALTH_RC:-0}" ;;
  *) echo '{}' ;;
esac
exit 0
STUB
chmod +x "$BIN/agm"
cat > "$BIN/cap" <<'STUB'
#!/bin/sh
echo bootstrap
STUB
chmod +x "$BIN/cap"

new_scenario() {
    reap_e2e
    S="$TMP/$1"
    H="$S/home"
    DATA="$H/.config/agents-manager"
    REPO="$S/repo"
    SESS="e2e-$1-$$"
    PORT=$(python3 -c 'import socket; s = socket.socket(); s.bind(("127.0.0.1", 0)); print(s.getsockname()[1])')
    mkdir -p "$DATA" "$REPO/target/release" "$REPO/crates/am-base/src" "$S/agm" "$H/.local/bin" "$S/bin"
    ln -sf "$AGM_E2E_HERDR" "$H/.local/bin/herdr"
    cp "$AGM_E2E_RUST_DB_RS" "$REPO/crates/am-base/src/db.rs"
    cp -L "$AGM_E2E_RUST_BIN" "$REPO/target/release/agents-managerd"
    cp -L "$AGM_E2E_GO_BIN" "$REPO/target/release/agents-managerd-go"
    printf "[server]\nlisten = '127.0.0.1:%s'\nherdr_session = '%s'\nexternal_access = false\n" "$PORT" "$SESS" > "$DATA/config.toml"
    cat > "$S/bin/herdr" <<WRAP
#!/bin/bash
exec $AGM_E2E_HERDR --session $SESS "\$@"
WRAP
    chmod +x "$S/bin/herdr"
    cat > "$S/bin/systemd-run" <<WRAP
#!/bin/bash
exec /usr/bin/systemd-run --setenv=HOME=$H --setenv=PATH=$H/.local/bin:/usr/bin:/bin --setenv=XDG_RUNTIME_DIR=$XDG_RUNTIME_DIR "\$@"
WRAP
    chmod +x "$S/bin/systemd-run"
    export HOME="$H" AGM_DIR="$S/agm" AGM_REPO="$REPO" AM_DATA="$DATA" DAEMON_DB="$DATA/agents-manager.sqlite3"
    export DAEMON_LOG="$DATA/daemon.log" SWAP_LOG="$S/swap.log" AM_PORT_SWAP="$PORT" AM_PORT_CHECK="$PORT"
    export AGM_BIN="$BIN/agm" SQLITE_BIN="$BIN/sqlite3" CURL_BIN=curl PGREP_BIN=pgrep PYTHON_BIN=python3
    export SYSTEMD_RUN_BIN="$S/bin/systemd-run" HERDR_BIN="$S/bin/herdr" AGM_OPS_PLATFORM=linux
    export SWAP_CAP_CMD="$BIN/cap" SWAP_SKIP_PROBE=1 SWAP_SETTLE_SECS=0 SWAP_WINDOW_TRIES=1 SWAP_WINDOW_WAIT_SECS=0
    export SWAP_PROBE_SETTLE_TRIES=1 SWAP_PROBE_SETTLE_WAIT_SECS=0 STUB_HEALTH_RC=0
    export AM_RUST_BIN="$REPO/target/release/agents-managerd" AM_GO_BIN="$REPO/target/release/agents-managerd-go"
    export AM_GO_LIVE_ARGS="--live --port $PORT --data-dir $DATA"
    unset AM_DATA_DIR AM_DAEMON_ENGINE
    export DAEMON_ENGINE_WAIT_SECS=60
}

start_engine() {
    local eng="$1" extra=()
    if [ "$eng" = go ]; then extra=(--live-args "$AM_GO_LIVE_ARGS"); fi
    python3 "$HERE/daemon-start.py" --engine "$eng" --data-dir "$DATA" --bin "$([ "$eng" = go ] && echo "$AM_GO_BIN" || echo "$AM_RUST_BIN")" "${extra[@]}" "$REPO" "$DAEMON_LOG"
    wait_port
}

wait_port() {
    local i=0
    while [ "$i" -lt 60 ]; do
        if curl -s -m 2 -o /dev/null -w '%{http_code}' "http://127.0.0.1:${PORT}/api/session" 2>/dev/null | grep -q '^2'; then return 0; fi
        sleep 1
        i=$((i + 1))
    done
    return 1
}

live_engine() {
    local p e found=none
    for p in $(pgrep -x agents-managerd 2>/dev/null; pgrep -x agents-managerd-go 2>/dev/null); do
        e=$(readlink "/proc/$p/exe" 2>/dev/null)
        case "$e" in
            "${REPO}/target/release/agents-managerd-go" | "${REPO}/target/release/agents-managerd-go (deleted)") found=go ;;
            "${REPO}/target/release/agents-managerd") found=rust ;;
        esac
    done
    echo "$found"
}

live_pid() {
    local p e
    for p in $(pgrep -x agents-managerd 2>/dev/null; pgrep -x agents-managerd-go 2>/dev/null); do
        e=$(readlink "/proc/$p/exe" 2>/dev/null)
        [ "$e" = "$1" ] && { echo "$p"; return 0; }
    done
}

test_swap() {
    new_scenario swap-ok
    cp "$AM_RUST_BIN" "$S/old-rust"
    local old_hash
    old_hash=$(shasum -a 256 "$AM_RUST_BIN" | cut -c1-16)
    start_engine rust || { bad "Rust 起不來"; return; }
    check_eq "起始：Rust 在跑" rust "$(live_engine)"
    local sha
    sha=$(git -C "$AGM_E2E_CHECKOUT" rev-parse HEAD)
    local rc
    local old_sha
    old_sha=$(git -C "$AGM_E2E_CHECKOUT" rev-parse 9cba06c519dff52773ed8cce213fe2d05b8b934b 2>/dev/null || echo "$AGM_E2E_OLD_SHA")
    rc=$(cd "$S" && bash "$HERE/daemon-swap.sh" --sha "$sha" --old "$old_sha" --old-hash "$old_hash" --owner e2e --checkout "$AGM_E2E_CHECKOUT" --approval ap-e2e --engine go >"$S/swap.out" 2>&1; echo $?)
    check_eq "Rust→Go 換版 rc=0" 0 "$rc"
    check_eq "換版後 Go 在跑" go "$(live_engine)"
    check_eq "選擇檔是 go" go "$(cat "$DATA/daemon.engine" 2>/dev/null)"
    check "換版日誌寫 DONE" "DONE" "$S/swap.out"
    check_eq ".built 寫入這次的 sha" "${sha:0:8}" "$(cat "$S/agm/daemon-update.built" 2>/dev/null)"
    curl -s -m 3 "http://127.0.0.1:${PORT}/api/healthz" >/dev/null && ok "換版後 healthz 可達" || bad "換版後 healthz 不可達"
}

check() {
    if grep -q -- "$2" "$3" 2>/dev/null; then ok "$1"; else bad "$1（找不到 '$2'）"; fi
}

test_health_fail() {
    new_scenario swap-health
    local old_hash old_sha rc
    old_hash=$(shasum -a 256 "$AM_RUST_BIN" | cut -c1-16)
    cp -p "$AM_RUST_BIN" "$S/before.rust"
    start_engine rust || { bad "Rust 起不來"; return; }
    old_sha=$(git -C "$AGM_E2E_CHECKOUT" rev-parse 9cba06c519dff52773ed8cce213fe2d05b8b934b)
    local sha
    sha=$(git -C "$AGM_E2E_CHECKOUT" rev-parse HEAD)
    export STUB_HEALTH_RC=1
    rc=$(cd "$S" && bash "$HERE/daemon-swap.sh" --sha "$sha" --old "$old_sha" --old-hash "$old_hash" --owner e2e --checkout "$AGM_E2E_CHECKOUT" --approval ap-e2e --engine go >"$S/swap.out" 2>&1; echo $?)
    export STUB_HEALTH_RC=0
    if [ "$rc" != 0 ]; then ok "Go 健康檢查失敗：換版回報失敗（rc=$rc）"; else bad "Go 健康檢查失敗卻 rc=0"; fi
    check "log 寫明 health 失敗並退回" "ROLLBACK requested: health 失敗" "$S/swap.out"
    check_eq "退回後 Rust 在跑" rust "$(live_engine)"
    check_cmp "退回後 Rust 執行檔逐位元組與換版前相同" "$S/before.rust" "$AM_RUST_BIN"
    curl -s -m 3 -o /dev/null -w '%{http_code}' "http://127.0.0.1:${PORT}/api/session" | grep -q '^2' && ok "退回後 /api/session 可達" || bad "退回後 /api/session 不可達"
}

test_swap_manual() {
    test_swap
    local rc
    rc=$(bash "$HERE/daemon-engine.sh" rollback-rust --repo "$REPO" --data-dir "$DATA" --port "$PORT" --log "$DAEMON_LOG" --wait 60 >"$S/engine.out" 2>&1; echo $?)
    check_eq "換版後手動 rollback-rust 放行（rc=0）" 0 "$rc"
    check_eq "手動退回後 Rust 在跑" rust "$(live_engine)"
    check_eq "手動退回後選擇檔是 rust" rust "$(cat "$DATA/daemon.engine" 2>/dev/null)"
    check_cmp "手動退回後 Rust 執行檔逐位元組與換版前相同" "$S/old-rust" "$AM_RUST_BIN"
}

test_engine_mv() {
    new_scenario engine-mv
    printf 'go\n' > "$DATA/daemon.engine"
    start_engine go || { bad "Go 起不來"; return; }
    check_eq "起始：Go 在跑（daemon-start 依選擇檔）" go "$(live_engine)"
    local gp
    gp=$(live_pid "$AM_GO_BIN")
    mv "$AM_GO_BIN" "$AM_GO_BIN.prev-0000e2e-20261212-000000-e2e"
    cp -L "$AGM_E2E_GO_BIN" "$AM_GO_BIN"
    check_eq "執行中的 Go 檔已改名成 .prev-*（/proc exe 跟著改名）" "$AM_GO_BIN.prev-0000e2e-20261212-000000-e2e" "$(readlink "/proc/$gp/exe")"
    rc=$(bash "$HERE/daemon-engine.sh" rollback-rust --repo "$REPO" --data-dir "$DATA" --port "$PORT" --log "$DAEMON_LOG" --wait 60 >"$S/engine.out" 2>&1; echo $?)
    check_eq "改名後 rollback-rust 仍放行（rc=0）" 0 "$rc"
    check_eq "退回後 Rust 在跑" rust "$(live_engine)"
    check_eq "選擇檔已是 rust" rust "$(cat "$DATA/daemon.engine")"
    kill -0 "$gp" 2>/dev/null && bad "改名後的 Go 行程沒有被停" || ok "改名後的 Go 行程已停"
}

test_engine_stuck() {
    new_scenario engine-stuck
    printf 'go\n' > "$DATA/daemon.engine"
    cp -L "$(command -v python3)" "$AM_GO_BIN"
    cat > "$S/stuck.py" <<PY
import fcntl, os, time
lock = open("$DATA/daemon.lock", "a+")
fcntl.flock(lock.fileno(), fcntl.LOCK_EX | fcntl.LOCK_NB)
while True:
    time.sleep(1000)
PY
    AM_GO_LIVE_ARGS="-I $S/stuck.py" start_engine go >/dev/null 2>&1
    sleep 2
    local sp
    sp=$(live_pid "$AM_GO_BIN")
    if [ -n "$sp" ] && ! curl -s -m 2 -o /dev/null "http://127.0.0.1:${PORT}/api/session"; then ok "卡住的 Go：持鎖、不監聽"; else bad "卡住的 Go 沒有就位（pid=$sp）"; fi
    rc=$(bash "$HERE/daemon-engine.sh" rollback-rust --repo "$REPO" --data-dir "$DATA" --port "$PORT" --log "$DAEMON_LOG" --wait 60 >"$S/engine.out" 2>&1; echo $?)
    check_eq "卡住不監聽時 rollback-rust 放行（rc=0）" 0 "$rc"
    check_eq "退回後 Rust 在跑" rust "$(live_engine)"
    kill -0 "$sp" 2>/dev/null && bad "卡住的 Go 沒有被停" || ok "卡住的 Go 已停"
}

test_boot() {
    new_scenario boot
    local BOOT_ENV=(env AGM_REPO="$REPO" AM_DATA_DIR="$DATA" AM_PORT_CHECK="$PORT" AGM_START_PY="$HERE/daemon-start.py"
        AM_GO_BIN="$AM_GO_BIN" AM_GO_LIVE_ARGS="$AM_GO_LIVE_ARGS" AM_RUST_BIN="$AM_RUST_BIN" DAEMON_LOG="$DAEMON_LOG"
        DAEMON_BOOT_LOG="$S/boot.log" DAEMON_BOOT_WAIT_SECS=60 AGM_BIN="$BIN/agm" SYSTEMD_RUN_BIN="$S/bin/systemd-run" CURL_BIN=curl)
    printf 'go\n' > "$DATA/daemon.engine"
    "${BOOT_ENV[@]}" bash "$HERE/daemon-boot.sh" >"$S/boot1.out" 2>&1
    check_eq "選擇檔 go：開機起的是 Go" go "$(live_engine)"
    local gp
    gp=$(live_pid "$AM_GO_BIN")
    [ -n "$gp" ] && kill -TERM "$gp" 2>/dev/null
    sleep 3
    printf 'rust\n' > "$DATA/daemon.engine"
    "${BOOT_ENV[@]}" bash "$HERE/daemon-boot.sh" >"$S/boot2.out" 2>&1
    check_eq "選擇檔 rust：開機起的是 Rust" rust "$(live_engine)"
}

for t in ${AGM_E2E_TESTS:-swap_manual health_fail engine_mv engine_stuck boot}; do
    "test_${t}"
done

echo "$PASS passed, $FAIL failed"
[ "$FAIL" -eq 0 ]
