#!/bin/bash
set -u
HERE="$(cd "$(dirname "$0")" && pwd)"
. "${HERE}/ops-test-guard.sh"
ops_test_guard
if [ "${AGM_E2E_ISOLATED:-}" != 1 ]; then
    echo "e2e: 只准在 3060 的隔離環境跑（要求 AGM_E2E_ISOLATED=1）" >&2
    exit 3
fi
E2E_SEL="${AGM_E2E_TESTS:-swap_manual health_fail engine_mv engine_stuck engine_slowstop boot go_swap go_health_fail go_manual go_copy_fail go_rename_fail go_schema_new go_lease_busy go_broken go_lease_force go_force_held go_deploy_lock}"
E2E_NEED="AGM_E2E_GO_BIN AGM_E2E_CHECKOUT AGM_E2E_HERDR"
case " ${E2E_SEL} " in *" swap_manual "* | *" health_fail "* | *" engine_mv "* | *" engine_stuck "* | *" engine_slowstop "* | *" boot "*) E2E_NEED="${E2E_NEED} AGM_E2E_RUST_BIN AGM_E2E_RUST_DB_RS" ;; esac
case " ${E2E_SEL} " in *" go_"*) E2E_NEED="${E2E_NEED} AGM_E2E_GO_NEW_BIN AGM_E2E_OLD_SHA AGM_E2E_NEW_SHA AGM_E2E_OLD_CHECKOUT" ;; esac
for v in $E2E_NEED; do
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
    herdr_server_stop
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
  lease:safety) echo '{"safe":'"${STUB_SAFE:-true}"',"working":'"${STUB_WORKING:-[]}"',"delivering":[],"in_flight":[],"held_leases":'"${STUB_HELD:-[]}"',"unreadable":[],"status":"idle"}' ;;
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
SRC_OPS="$HERE"
INST_AGM="$TMP/inst/AGM"
mkdir -p "$INST_AGM"
if ! bash "$SRC_OPS/ops-install.sh" --repo "${AGM_E2E_OPS_REPO:-$AGM_E2E_CHECKOUT}" --ref "${AGM_E2E_OPS_REF:-HEAD}" --dir "$INST_AGM" --platform linux >"$TMP/ops-install.out" 2>&1; then
    echo "e2e: ops-install 失敗" >&2; cat "$TMP/ops-install.out" >&2; exit 2
fi
HERE="$INST_AGM/bin"
MISSING=""
for f in daemon-guard.sh daemon-engine.sh daemon-health.sh daemon-start.py daemon-swap.sh daemon-boot.sh kick-common.sh post-swap-check.sh; do
    [ -f "$HERE/$f" ] || MISSING="$MISSING $f"
done
if [ -z "$MISSING" ]; then ok "ops-install 裝出的 bin 有全部換版／開機腳本（之後所有情境都從這裡跑）"; else bad "ops-install 缺：$MISSING"; fi

new_scenario() {
    reap_e2e
    S="$TMP/$1"
    H="$S/home"
    DATA="$H/.config/agents-manager"
    REPO="$S/repo"
    SESS="e2e-$$-$RANDOM"
    PORT=$(python3 -c 'import socket; s = socket.socket(); s.bind(("127.0.0.1", 0)); print(s.getsockname()[1])')
    mkdir -p "$DATA" "$REPO/target/release" "$REPO/crates/am-base/src" "$S/agm" "$H/.local/bin" "$S/bin"
    ln -sf "$AGM_E2E_HERDR" "$H/.local/bin/herdr"
    [ -n "${AGM_E2E_RUST_DB_RS:-}" ] && cp "$AGM_E2E_RUST_DB_RS" "$REPO/crates/am-base/src/db.rs"
    [ -n "${AGM_E2E_RUST_BIN:-}" ] && cp -L "$AGM_E2E_RUST_BIN" "$REPO/target/release/agents-managerd"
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
    unset AM_DATA_DIR AM_DAEMON_ENGINE SWAP_NEWBIN
    export DAEMON_ENGINE_WAIT_SECS=60
    herdr_server_stop
    "$S/bin/herdr" server >"$S/herdr-server.log" 2>&1 &
    HERDR_SRV_PID=$!
    local hi=0
    while [ "$hi" -lt 30 ] && ! "$S/bin/herdr" pane list >/dev/null 2>&1; do sleep 1; hi=$((hi + 1)); done
}

herdr_server_stop() {
    [ -n "${HERDR_SRV_PID:-}" ] && kill -TERM "$HERDR_SRV_PID" 2>/dev/null
    HERDR_SRV_PID=""
}

start_engine() {
    local eng="$1" extra=()
    if [ "$eng" = go ]; then extra=(--live-args "$AM_GO_LIVE_ARGS"); fi
    PATH="${AM_CANARY_DIR:+$AM_CANARY_DIR:}$PATH" python3 "$HERE/daemon-start.py" --engine "$eng" --data-dir "$DATA" --bin "$([ "$eng" = go ] && echo "$AM_GO_BIN" || echo "$AM_RUST_BIN")" "${extra[@]}" "$REPO" "$DAEMON_LOG"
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

probe_start() {
    PROBE_LABEL="$1"
    PROBE_FILE="$S/probe-$1.txt"
    python3 -c '
import sys, time, urllib.request
out = open(sys.argv[1], "w", buffering=1)
end = time.time() + 300
while time.time() < end:
    t = time.time()
    try:
        code = urllib.request.urlopen(sys.argv[2], timeout=0.5).status
    except Exception:
        code = 0
    out.write("%.4f %d\n" % (t, code))
    time.sleep(0.02)
' "$PROBE_FILE" "http://127.0.0.1:${PORT}/api/healthz" &
    PROBE_PID=$!
}

probe_stop() {
    kill "$PROBE_PID" 2>/dev/null
    wait "$PROBE_PID" 2>/dev/null
    python3 -c '
import sys
last = None; gap = 0.0; fails = 0; nfail = 0; oks = 0
for line in open(sys.argv[1]):
    parts = line.split()
    if len(parts) != 2:
        continue
    t, c = float(parts[0]), int(parts[1])
    if c == 200:
        oks += 1
        if last is not None and fails > 0:
            gap = max(gap, t - last)
        last = t; fails = 0
    else:
        fails += 1; nfail += 1
print("downtime %s: %.0f ms（最長一段無回應；失敗取樣 %d 次，成功 %d 次）" % (sys.argv[2], gap * 1000, nfail, oks))
' "$PROBE_FILE" "$1" | tee -a "$TMP/downtime.txt"
}

test_swap() {
    new_scenario swap-ok
    cp "$AM_RUST_BIN" "$S/old-rust"
    local old_hash
    old_hash=$(shasum -a 256 "$AM_RUST_BIN" | cut -c1-16)
    start_engine rust || { bad "Rust 起不來"; return; }
    check_eq "起始：Rust 在跑" rust "$(live_engine)"
    probe_start swap
    local sha
    sha=$(git -C "$AGM_E2E_CHECKOUT" rev-parse HEAD)
    local rc
    local old_sha
    old_sha=$(git -C "$AGM_E2E_CHECKOUT" rev-parse 9cba06c519dff52773ed8cce213fe2d05b8b934b 2>/dev/null || echo "$AGM_E2E_OLD_SHA")
    rc=$(cd "$S" && bash "$HERE/daemon-swap.sh" --sha "$sha" --old "$old_sha" --old-hash "$old_hash" --owner e2e --checkout "$AGM_E2E_CHECKOUT" --approval ap-e2e --engine go >"$S/swap.out" 2>&1; echo $?)
    probe_stop "換版成功（Rust→Go）"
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
    probe_start health
    export STUB_HEALTH_RC=1
    rc=$(cd "$S" && bash "$HERE/daemon-swap.sh" --sha "$sha" --old "$old_sha" --old-hash "$old_hash" --owner e2e --checkout "$AGM_E2E_CHECKOUT" --approval ap-e2e --engine go >"$S/swap.out" 2>&1; echo $?)
    export STUB_HEALTH_RC=0
    probe_stop "自動退回（health 失敗）"
    if [ "$rc" != 0 ]; then ok "Go 健康檢查失敗：換版回報失敗（rc=${rc}）"; else bad "Go 健康檢查失敗卻 rc=0"; fi
    check "log 寫明 health 失敗並退回" "ROLLBACK requested: health 失敗" "$S/swap.out"
    check_eq "退回後 Rust 在跑" rust "$(live_engine)"
    check_cmp "退回後 Rust 執行檔逐位元組與換版前相同" "$S/before.rust" "$AM_RUST_BIN"
    curl -s -m 3 -o /dev/null -w '%{http_code}' "http://127.0.0.1:${PORT}/api/session" | grep -q '^2' && ok "退回後 /api/session 可達" || bad "退回後 /api/session 不可達"
}

test_swap_manual() {
    test_swap
    local rc
    probe_start manual
    rc=$(bash "$HERE/daemon-engine.sh" rollback-rust --repo "$REPO" --data-dir "$DATA" --port "$PORT" --log "$DAEMON_LOG" --wait 60 >"$S/engine.out" 2>&1; echo $?)
    probe_stop "手動退回（rollback-rust）"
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
    if [ -n "$sp" ] && ! curl -s -m 2 -o /dev/null "http://127.0.0.1:${PORT}/api/session"; then ok "卡住的 Go：持鎖、不監聽"; else bad "卡住的 Go 沒有就位（pid=${sp}）"; fi
    rc=$(bash "$HERE/daemon-engine.sh" rollback-rust --repo "$REPO" --data-dir "$DATA" --port "$PORT" --log "$DAEMON_LOG" --wait 60 >"$S/engine.out" 2>&1; echo $?)
    check_eq "卡住不監聽時 rollback-rust 放行（rc=0）" 0 "$rc"
    check_eq "退回後 Rust 在跑" rust "$(live_engine)"
    kill -0 "$sp" 2>/dev/null && bad "卡住的 Go 沒有被停" || ok "卡住的 Go 已停"
}

test_engine_slowstop() {
    new_scenario engine-slowstop
    printf 'go\n' > "$DATA/daemon.engine"
    cp -L "$(command -v python3)" "$AM_GO_BIN"
    cat > "$S/slow.py" <<PY
import fcntl, signal, time
signal.signal(signal.SIGTERM, signal.SIG_IGN)
lock = open("$DATA/daemon.lock", "a+")
fcntl.flock(lock.fileno(), fcntl.LOCK_EX | fcntl.LOCK_NB)
open("$S/slow.started", "w").close()
time.sleep(40)
open("$S/slow.clean", "w").close()
PY
    PATH="${AM_CANARY_DIR:+$AM_CANARY_DIR:}$PATH" python3 "$HERE/daemon-start.py" --engine go --data-dir "$DATA" --bin "$AM_GO_BIN" --live-args "-I $S/slow.py" "$REPO" "$DAEMON_LOG" >/dev/null 2>&1
    sleep 2
    local sp rc
    sp=$(live_pid "$AM_GO_BIN")
    [ -n "$sp" ] && [ -e "$S/slow.started" ] && ok "卡住的 Go：無視 SIGTERM、持鎖" || bad "無視 SIGTERM 的 Go 沒有就位（pid=${sp}）"
    rc=$(bash "$HERE/daemon-engine.sh" rollback-rust --repo "$REPO" --data-dir "$DATA" --port "$PORT" --log "$DAEMON_LOG" --wait 60 >"$S/engine.out" 2>&1; echo $?)
    check_eq "等 60 秒內自己結束的 Go：rollback-rust 放行（rc=0）" 0 "$rc"
    [ -e "$S/slow.clean" ] && ok "Go 自己結束（沒有被 KILL 在 30 秒時砍掉）" || bad "Go 被提前 KILL（結束標記不存在）"
    check_eq "退回後 Rust 在跑" rust "$(live_engine)"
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

hash16() { shasum -a 256 "$1" 2>/dev/null | cut -c1-16; }

exe_hash() {
    local p
    p=$(live_pid "$AM_GO_BIN")
    [ -n "$p" ] && hash16 "/proc/$p/exe"
}

health_sha() {
    bash "$HERE/daemon-health.sh" --engine go --port "$PORT" --data-dir "$DATA" --require-sha "$1" >/dev/null 2>&1
}

go_api() {
    curl -s -m 5 -H "X-AM-Token: $(cat "$DATA/ui-token" 2>/dev/null)" -o "$S/api.out" -w '%{http_code}' "http://127.0.0.1:${PORT}$1" 2>/dev/null
}

bot_count() {
    local code
    code=$(go_api /api/bots)
    [ "$code" = 200 ] || { echo "http-${code}"; return; }
    python3 -c 'import json, sys
d = json.load(open(sys.argv[1]))
print(len(d.get("bots", [])) if isinstance(d, dict) else len(d))' "$S/api.out" 2>/dev/null || echo unreadable
}

go_start() {
    new_scenario "$1"
    printf 'go\n' > "$DATA/daemon.engine"
    GO_OLD_HASH=$(hash16 "$AM_GO_BIN")
    GO_NEW_HASH=$(hash16 "$AGM_E2E_GO_NEW_BIN")
    export SWAP_NEWBIN="$AGM_E2E_GO_NEW_BIN"
    start_engine go
}

go_swap_cmd() {
    cd "$S" && bash "$HERE/daemon-swap.sh" --sha "$AGM_E2E_NEW_SHA" --old "$AGM_E2E_OLD_SHA" --old-hash "$GO_OLD_HASH" --owner e2e --checkout "$AGM_E2E_CHECKOUT" --approval ap-e2e --engine go >"$S/swap.out" 2>&1
}

go_swap_run() {
    go_start "$1" || { bad "舊 Go 起不來"; return 1; }
    check_eq "起始：Go 在跑" go "$(live_engine)"
    health_sha "$AGM_E2E_OLD_SHA" && ok "起始：daemon 回報舊 sha" || bad "起始：daemon 沒有回報舊 sha"
    BOTS_BEFORE=$(bot_count)
    pgrep -af agents-managerd > "$S/pids-before-swap.txt" 2>/dev/null || true
    probe_start swap
    SWAP_RC=$(go_swap_cmd; echo $?)
    probe_stop "Go→Go 換版"
    [ "$SWAP_RC" = 0 ] || { echo "swap rc=${SWAP_RC}；pids:" >&2; cat "$S/pids-before-swap.txt" >&2; tail -8 "$S/swap.out" >&2; ls -li "$DATA/daemon.lock" >&2; grep FLOCK /proc/locks | head -20 >&2; ls -l "/proc/$(live_pid "$AM_GO_BIN")/fd" 2>&1 | head -30 >&2; }
    check_eq "Go→Go 換版 rc=0" 0 "$SWAP_RC"
    check_eq "換版後 Go 在跑" go "$(live_engine)"
    check_eq "換版後跑的是新 build（binary hash）" "$GO_NEW_HASH" "$(exe_hash)"
    health_sha "$AGM_E2E_NEW_SHA" && ok "換版後 daemon 回報新 sha" || bad "換版後 daemon 沒有回報新 sha"
    check_eq "選擇檔仍是 go" go "$(cat "$DATA/daemon.engine" 2>/dev/null)"
    check "換版日誌寫 DONE" "DONE" "$S/swap.out"
    check_eq "換版後 /api/quota 200" 200 "$(go_api /api/quota)"
    check_eq "換版後 /api/healthz 200" 200 "$(go_api /api/healthz)"
    check_eq "換版後 bot 數量不變" "$BOTS_BEFORE" "$(bot_count)"
}

test_go_swap() {
    go_swap_run go-swap
}

test_go_health_fail() {
    go_start go-health || { bad "舊 Go 起不來"; return; }
    check_eq "起始：Go 在跑" go "$(live_engine)"
    BOTS_BEFORE=$(bot_count)
    export STUB_HEALTH_RC=1
    probe_start health
    SWAP_RC=$(go_swap_cmd; echo $?)
    export STUB_HEALTH_RC=0
    probe_stop "Go→Go 自動退回（health 失敗）"
    if [ "$SWAP_RC" != 0 ]; then ok "新 Go 健康檢查失敗：換版回報失敗（rc=${SWAP_RC}）"; else bad "新 Go 健康檢查失敗卻 rc=0"; fi
    check "log 寫明 health 失敗並退回" "ROLLBACK requested: health 失敗" "$S/swap.out"
    local bak_line new_line
    bak_line=$(grep -n 'rollback binary' "$S/swap.out" | head -1 | cut -d: -f1)
    new_line=$(grep -n 'new pid' "$S/swap.out" | head -1 | cut -d: -f1)
    if [ -n "$bak_line" ] && [ -n "$new_line" ] && [ "$bak_line" -lt "$new_line" ]; then ok "回滾用的備份在覆寫新 binary 之前建好並驗過 hash"; else bad "備份不是在覆寫前建好（backup line=${bak_line:-none} new pid line=${new_line:-none}）"; fi
    check_eq "回滾備份檔 hash 等於舊版" "$GO_OLD_HASH" "$(hash16 "$AM_GO_BIN.bak-$AGM_E2E_OLD_SHA")"
    check_eq "退回後跑的是舊 Go（binary hash 等於舊檔，不是壞掉的新檔）" "$GO_OLD_HASH" "$(exe_hash)"
    check_eq "退回後不是 Rust" go "$(live_engine)"
    check_eq "退回後選擇檔仍是 go" go "$(cat "$DATA/daemon.engine" 2>/dev/null)"
    health_sha "$AGM_E2E_OLD_SHA" && ok "退回後 daemon 回報舊 sha" || bad "退回後 daemon 沒有回報舊 sha"
    check_eq "退回後 /api/session 200" 200 "$(go_api /api/session)"
    check_eq "退回後 bot 數量不變" "$BOTS_BEFORE" "$(bot_count)"
}

test_go_manual() {
    go_swap_run go-manual || return
    local prev_go wrong_pid rc
    prev_go=$(ls "$AM_GO_BIN".prev-"$AGM_E2E_OLD_SHA"-* 2>/dev/null | head -1)
    if [ -n "$prev_go" ] && [ "$(hash16 "$prev_go")" = "$GO_OLD_HASH" ]; then ok "換版時換下來的舊 Go 留在 ${prev_go##*/}（hash 正確）"; else bad "找不到換下來的舊 Go 備份"; fi
    wrong_pid=$(live_pid "$AM_GO_BIN")
    rc=$(bash "$HERE/daemon-engine.sh" rollback-go --repo "$REPO" --data-dir "$DATA" --port "$PORT" --log "$DAEMON_LOG" --wait 60 --prev "$prev_go" --old-hash 0000000000000000 --old-checkout "$AGM_E2E_OLD_CHECKOUT" >"$S/engine-bad.out" 2>&1; echo $?)
    check_eq "錯的 --old-hash 被拒絕（rc=1）" 1 "$rc"
    check_eq "被拒絕後新 Go 仍是原來那顆（沒被停）" "$wrong_pid" "$(live_pid "$AM_GO_BIN")"
    probe_start manual
    rc=$(bash "$HERE/daemon-engine.sh" rollback-go --repo "$REPO" --data-dir "$DATA" --port "$PORT" --log "$DAEMON_LOG" --wait 60 --prev "$prev_go" --old-hash "$GO_OLD_HASH" --old-checkout "$AGM_E2E_OLD_CHECKOUT" >"$S/engine.out" 2>&1; echo $?)
    probe_stop "手動退回 Go→舊 Go（rollback-go）"
    check_eq "手動退回 rc=0" 0 "$rc"
    check_eq "手動退回後跑的是舊 Go（binary hash）" "$GO_OLD_HASH" "$(exe_hash)"
    check_eq "手動退回後選擇檔仍是 go" go "$(cat "$DATA/daemon.engine" 2>/dev/null)"
    health_sha "$AGM_E2E_OLD_SHA" && ok "手動退回後 daemon 回報舊 sha" || bad "手動退回後 daemon 沒有回報舊 sha"
    check_eq "手動退回後 bot 數量不變" "$BOTS_BEFORE" "$(bot_count)"
}

find_prev() {
    ls "$AM_GO_BIN".prev-"$AGM_E2E_OLD_SHA"-* 2>/dev/null | head -1
}

test_go_copy_fail() {
    go_swap_run go-copy-fail || return
    local pid_before rc
    pid_before=$(live_pid "$AM_GO_BIN")
    chmod 0555 "$REPO/target/release"
    rc=$(bash "$HERE/daemon-engine.sh" rollback-go --repo "$REPO" --data-dir "$DATA" --port "$PORT" --log "$DAEMON_LOG" --wait 60 --prev "$(find_prev)" --old-hash "$GO_OLD_HASH" --old-checkout "$AGM_E2E_OLD_CHECKOUT" >"$S/engine-copy.out" 2>&1; echo $?)
    chmod 0755 "$REPO/target/release"
    check_eq "複製舊 build 失敗：rollback-go rc=1" 1 "$rc"
    check_eq "複製失敗後 daemon pid 不變（沒有停）" "$pid_before" "$(live_pid "$AM_GO_BIN")"
    check_eq "複製失敗後跑的仍是新 build" "$GO_NEW_HASH" "$(exe_hash)"
    check "複製失敗的 log 寫明沒有停 daemon" "沒有停任何 daemon" "$S/engine-copy.out"
    check_eq "複製失敗後沒留下 .restore 殘檔" 0 "$(ls "$AM_GO_BIN".restore.* 2>/dev/null | wc -l | tr -d ' ')"
}

test_go_rename_fail() {
    go_swap_run go-rename-fail || return
    local rc prev
    prev=$(find_prev)
    mkdir -p "$S/mvfail"
    cat > "$S/mvfail/mv" <<'STUB'
#!/bin/bash
src="${@: -2:1}"
dst="${@: -1}"
case "$src" in
  *.restore.*) [ "$dst" = "$MV_FAIL_DEST" ] && exit 1 ;;
esac
exec /bin/mv "$@"
STUB
    chmod +x "$S/mvfail/mv"
    probe_start rename
    rc=$(MV_FAIL_DEST="$AM_GO_BIN" PATH="$S/mvfail:$PATH" bash "$HERE/daemon-engine.sh" rollback-go --repo "$REPO" --data-dir "$DATA" --port "$PORT" --log "$DAEMON_LOG" --wait 60 --prev "$prev" --old-hash "$GO_OLD_HASH" --old-checkout "$AGM_E2E_OLD_CHECKOUT" >"$S/engine-rename.out" 2>&1; echo $?)
    probe_stop "第二次改名失敗後的恢復"
    check_eq "第二次改名失敗：rollback-go rc=1" 1 "$rc"
    check_eq "第二次改名失敗後 daemon 回到換下去前的新 build（binary hash）" "$GO_NEW_HASH" "$(exe_hash)"
    health_sha "$AGM_E2E_NEW_SHA" && ok "第二次改名失敗後 daemon 回報新 sha" || bad "第二次改名失敗後 daemon 沒有回報新 sha"
    check "log 寫明已把目前的 binary 放回並重啟" "已把目前的 binary 放回並重啟" "$S/engine-rename.out"
    check_eq "選擇檔仍是 go" go "$(cat "$DATA/daemon.engine" 2>/dev/null)"
}

test_go_schema_new() {
    go_swap_run go-schema-new || return
    local pid_before rc prev
    prev=$(find_prev)
    pid_before=$(live_pid "$AM_GO_BIN")
    "$BIN/sqlite3" "$DATA/agents-manager.sqlite3" "pragma user_version = 125"
    check_eq "測試前 DB user_version 已設成 125" 125 "$("$BIN/sqlite3" "$DATA/agents-manager.sqlite3" "pragma user_version")"
    rc=$(bash "$HERE/daemon-engine.sh" rollback-go --repo "$REPO" --data-dir "$DATA" --port "$PORT" --log "$DAEMON_LOG" --wait 60 --prev "$prev" --old-hash "$GO_OLD_HASH" --old-checkout "$AGM_E2E_OLD_CHECKOUT" >"$S/engine-schema.out" 2>&1; echo $?)
    check_eq "DB schema 比舊 build 新：rollback-go rc=1" 1 "$rc"
    check_eq "拒絕後 daemon pid 不變" "$pid_before" "$(live_pid "$AM_GO_BIN")"
    check_eq "拒絕後跑的仍是新 build" "$GO_NEW_HASH" "$(exe_hash)"
    check "schema 拒絕的 log 寫明版本" "比舊 build 支援的" "$S/engine-schema.out"
    check_eq "拒絕後 DB user_version 未被改動" 125 "$("$BIN/sqlite3" "$DATA/agents-manager.sqlite3" "pragma user_version")"
}

test_go_lease_busy() {
    go_swap_run go-lease-busy || return
    local pid_before rc prev
    prev=$(find_prev)
    pid_before=$(live_pid "$AM_GO_BIN")
    rc=$(STUB_SAFE=false bash "$HERE/daemon-engine.sh" rollback-go --repo "$REPO" --data-dir "$DATA" --port "$PORT" --log "$DAEMON_LOG" --wait 60 --prev "$prev" --old-hash "$GO_OLD_HASH" --old-checkout "$AGM_E2E_OLD_CHECKOUT" >"$S/engine-lease.out" 2>&1; echo $?)
    check_eq "restart lease 不安全：rollback-go rc=1" 1 "$rc"
    check_eq "lease 拒絕後 daemon pid 不變" "$pid_before" "$(live_pid "$AM_GO_BIN")"
    check "lease 拒絕的 log 寫明 bot 忙碌" "bot 忙碌中" "$S/engine-lease.out"
}

test_go_broken() {
    go_swap_run go-broken || return
    local rc bad_pid
    bad_pid=$(live_pid "$AM_GO_BIN")
    kill -STOP "$bad_pid"
    health_sha "$AGM_E2E_NEW_SHA" && bad "停住的新 build 仍回應健康檢查（測試前提不成立）" || ok "新 build 被 SIGSTOP，不回應健康檢查"
    rc=$(STUB_SAFE=false DAEMON_STOP_WAIT_SECS=3 bash "$HERE/daemon-engine.sh" rollback-go --repo "$REPO" --data-dir "$DATA" --port "$PORT" --log "$DAEMON_LOG" --wait 60 --prev "$(find_prev)" --old-hash "$GO_OLD_HASH" --old-checkout "$AGM_E2E_OLD_CHECKOUT" >"$S/engine-broken.out" 2>&1; echo $?)
    check_eq "新 build 不回應：rollback-go rc=0（lease 閘門略過，即使 agm 會說不安全）" 0 "$rc"
    check "log 寫明略過 lease 閘門" "略過 lease 閘門" "$S/engine-broken.out"
    check_eq "退回後跑的是舊 Go（binary hash）" "$GO_OLD_HASH" "$(exe_hash)"
    health_sha "$AGM_E2E_OLD_SHA" && ok "退回後 daemon 回報舊 sha" || bad "退回後 daemon 沒有回報舊 sha"
}

test_go_lease_force() {
    go_swap_run go-lease-force || return
    local rc
    rc=$(STUB_SAFE=false STUB_WORKING='[{"bot_id":"b1","name":"bot-a"}]' bash "$HERE/daemon-engine.sh" rollback-go --repo "$REPO" --data-dir "$DATA" --port "$PORT" --log "$DAEMON_LOG" --wait 60 --force --prev "$(find_prev)" --old-hash "$GO_OLD_HASH" --old-checkout "$AGM_E2E_OLD_CHECKOUT" >"$S/engine-force.out" 2>&1; echo $?)
    check_eq "bot 忙碌 + --force：rollback-go rc=0" 0 "$rc"
    check "log 寫明 --force 略過忙碌的 bot" "--force 略過忙碌的 bot" "$S/engine-force.out"
    check_eq "--force 退回後跑的是舊 Go（binary hash）" "$GO_OLD_HASH" "$(exe_hash)"
}

test_go_force_held() {
    go_swap_run go-force-held || return
    local rc pid_before
    pid_before=$(live_pid "$AM_GO_BIN")
    rc=$(STUB_SAFE=false STUB_HELD='[{"name":"other-swap","own":false}]' bash "$HERE/daemon-engine.sh" rollback-go --repo "$REPO" --data-dir "$DATA" --port "$PORT" --log "$DAEMON_LOG" --wait 60 --force --prev "$(find_prev)" --old-hash "$GO_OLD_HASH" --old-checkout "$AGM_E2E_OLD_CHECKOUT" >"$S/engine-held.out" 2>&1; echo $?)
    check_eq "別人持有 restart lease + --force：rollback-go rc=1" 1 "$rc"
    check_eq "持有 lease 拒絕後 daemon pid 不變" "$pid_before" "$(live_pid "$AM_GO_BIN")"
    check "log 寫明 --force 不略過 lease 持有" "--force 不略過" "$S/engine-held.out"
}

test_go_deploy_lock() {
    go_swap_run go-deploy-lock || return
    local rc pid_before
    pid_before=$(live_pid "$AM_GO_BIN")
    mkdir -p "$AGM_DIR/daemon-update.lock"
    printf '%s %s\n' "$$" "$(date +%s)" > "$AGM_DIR/daemon-update.lock/owner"
    rc=$(bash "$HERE/daemon-engine.sh" rollback-go --repo "$REPO" --data-dir "$DATA" --port "$PORT" --log "$DAEMON_LOG" --wait 60 --force --prev "$(find_prev)" --old-hash "$GO_OLD_HASH" --old-checkout "$AGM_E2E_OLD_CHECKOUT" >"$S/engine-deploy.out" 2>&1; echo $?)
    check_eq "部署鎖檔還在（owner 行程活著）+ --force：rollback-go rc=1" 1 "$rc"
    check_eq "部署鎖拒絕後 daemon pid 不變" "$pid_before" "$(live_pid "$AM_GO_BIN")"
    check "log 寫明鎖檔、--force 不略過" "--force 也不會略過" "$S/engine-deploy.out"
    rm -rf "${AGM_DIR:?}/daemon-update.lock"
}

for t in ${AGM_E2E_TESTS:-swap_manual health_fail engine_mv engine_stuck engine_slowstop boot go_swap go_health_fail go_manual go_copy_fail go_rename_fail go_schema_new go_lease_busy go_broken go_lease_force go_force_held go_deploy_lock}; do
    "test_${t}"
done

echo "$PASS passed, $FAIL failed"
[ "$FAIL" -eq 0 ]
