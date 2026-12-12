#!/bin/bash
set -u
HERE="$(cd "$(dirname "$0")" && pwd)"
. "${HERE}/ops-test-guard.sh"
ops_test_guard
. "${HERE}/daemon-guard.sh"
. "${HERE}/daemon-guard-fake.sh"

PASS=0
FAIL=0
PIDS=""
TMP="$(mktemp -d "${TMPDIR:-/tmp}/daemon-guard-test.XXXXXX")"
cleanup() {
    for p in $PIDS; do kill -KILL "$p" 2>/dev/null || true; done
    rm -rf "$TMP"
}
trap cleanup EXIT

ok() { echo "ok   - $1"; PASS=$((PASS + 1)); }
bad() { echo "FAIL - $1"; FAIL=$((FAIL + 1)); }
alive() { kill -0 "$1" 2>/dev/null; }

BIN="$TMP/bin/agents-managerd"
guard_fake_install "$BIN" "$TMP/fake"
TMP_SR_LOG="$TMP/systemd-run.log"
mkdir -p "$TMP/stub" "$TMP/marks" "$TMP/data"
printf '#!/bin/bash\necho "$*" >> "%s"\nexit 0\n' "$TMP_SR_LOG" > "$TMP/stub/systemd-run"
chmod +x "$TMP/stub/systemd-run"

DATA="$TMP/data"
PORT="$(guard_free_port)"
MARKS="$TMP/marks/fake.log"
guard_fake_start "$BIN" "$TMP/fake" "$DATA" "$PORT" "$MARKS" || { echo "FAIL - 假 daemon 沒起來"; exit 1; }
PID="$GUARD_FAKE_PID"
PIDS="$PIDS $PID"

if dg_verify "$PID" "$DATA" "$PORT" 1 1 "$BIN" 2>/dev/null; then
    ok "正確的 pid、鎖、埠、執行檔全部成立時放行"
else
    bad "正確的 pid 被拒絕"
fi

if dg_verify "$PID" "$DATA" "$PORT" 1 1 "$TMP/elsewhere/agents-managerd" 2>/dev/null; then
    bad "執行檔不在預期清單時卻放行"
else
    ok "執行檔不在預期清單時拒絕"
fi

if dg_verify "$PID" "$DATA" "$PORT" 1 0 "$BIN" 2>/dev/null; then
    bad "資料目錄不是正式目錄卻沒明確給埠，仍放行"
else
    ok "資料目錄不是正式目錄、埠沒明確給 → 拒絕"
fi

if dg_verify "$PID" "$DATA" "$PORT" 0 1 "$BIN" 2>/dev/null; then
    bad "埠不是 7788 卻沒明確給資料目錄，仍放行"
else
    ok "埠不是 7788、資料目錄沒明確給 → 拒絕"
fi

if dg_verify 999999 "$DATA" "$PORT" 1 1 "$BIN" 2>/dev/null; then
    bad "不存在的 pid 卻放行"
else
    ok "不存在的 pid → 拒絕"
fi

OTHER_DATA="$TMP/other-data"
mkdir -p "$OTHER_DATA"
if dg_verify "$PID" "$OTHER_DATA" "$PORT" 1 1 "$BIN" 2>/dev/null; then
    bad "鎖不是它持有的資料目錄卻放行"
else
    ok "daemon.lock 不是它持有 → 拒絕"
fi

sleep 300 &
BYSTANDER=$!
PIDS="$PIDS $BYSTANDER"
if dg_verify "$BYSTANDER" "$DATA" "$PORT" 1 1 "$BIN" 2>/dev/null; then
    bad "不是鎖持有者的行程卻放行"
else
    ok "非鎖持有者、非埠監聽者的行程 → 拒絕"
fi

if dg_verify "$PID" "$DATA" "$(guard_free_port)" 1 1 "$BIN" 2>/dev/null; then
    bad "埠上沒有它在監聽卻放行"
else
    ok "埠不是它在監聽 → 拒絕"
fi

DEL_DATA="$TMP/del-data"
DEL_PORT="$(guard_free_port)"
DEL_BIN="$TMP/gone/agents-managerd"
mkdir -p "$DEL_DATA" "$TMP/gone"
cp -L "$BIN" "$DEL_BIN"
guard_fake_start "$DEL_BIN" "$TMP/fake" "$DEL_DATA" "$DEL_PORT" "$TMP/marks/del.log" || bad "第二顆假 daemon 沒起來"
DEL_PID="$GUARD_FAKE_PID"
PIDS="$PIDS $DEL_PID"
rm -f "$DEL_BIN"
if dg_verify "$DEL_PID" "$DEL_DATA" "$DEL_PORT" 1 1 "$DEL_BIN" 2>/dev/null; then
    ok "執行檔已被換掉（exe 顯示 deleted）仍比對得到原路徑"
else
    bad "執行檔被換掉後比對失敗"
fi

if alive "$PID" && [ ! -e "$MARKS" ]; then
    ok "以上檢查都沒有送任何 signal（假 daemon 還活著、沒有收到 TERM/INT/HUP）"
else
    bad "檢查過程中假 daemon 被送了 signal（marks: $(cat "$MARKS" 2>/dev/null)）"
fi

ENGINE="$HERE/daemon-engine.sh"
ENGINE_DATA="$TMP/engine-data"
ENGINE_MARKS="$TMP/marks/engine.log"
mkdir -p "$ENGINE_DATA"
ENGINE_PORT="$(guard_free_port)"
guard_fake_start "$BIN" "$TMP/fake" "$ENGINE_DATA" "$ENGINE_PORT" "$ENGINE_MARKS" || bad "engine 用的假 daemon 沒起來"
ENGINE_PID="$GUARD_FAKE_PID"
PIDS="$PIDS $ENGINE_PID"
ENGINE_OUT="$TMP/engine.out"
AM_RUST_BIN="$BIN" AM_DATA_DIR="$ENGINE_DATA" AM_PORT_CHECK="$ENGINE_PORT" \
    AGM_REPO="$TMP/repo" SYSTEMD_RUN_BIN="$TMP/stub/systemd-run" \
    bash "$ENGINE" rollback-rust --wait 1 --data-dir "$ENGINE_DATA" --port "$ENGINE_PORT" >"$ENGINE_OUT" 2>&1
ENGINE_RC=$?
if [ "$ENGINE_RC" -ne 0 ] && grep -q 'daemon-guard: 拒絕停' "$ENGINE_OUT"; then
    ok "rollback-rust 被守門擋下（rc=$ENGINE_RC）"
else
    bad "rollback-rust 沒有被守門擋下（rc=$ENGINE_RC）：$(cat "$ENGINE_OUT")"
fi
if alive "$ENGINE_PID" && [ ! -e "$ENGINE_MARKS" ]; then
    ok "rollback-rust 沒有對假 daemon 送任何 signal"
else
    bad "rollback-rust 對假 daemon 送了 signal（marks: $(cat "$ENGINE_MARKS" 2>/dev/null)）"
fi
if [ -s "$TMP_SR_LOG" ]; then
    bad "守門拒絕後仍然呼叫了 systemd-run"
else
    ok "守門拒絕後沒有呼叫 systemd-run"
fi

DEF_DATA="$TMP/default-data"
DEF_MARKS="$TMP/marks/default.log"
mkdir -p "$DEF_DATA"
if guard_fake_start "$BIN" "$TMP/fake" "$DEF_DATA" 7788 "$DEF_MARKS"; then
    DEF_PID="$GUARD_FAKE_PID"
    PIDS="$PIDS $DEF_PID"
    env -u AM_PORT_CHECK -u AM_PORT_SWAP AM_RUST_BIN="$BIN" AM_DATA_DIR="$DEF_DATA" \
        AGM_REPO="$TMP/repo" SYSTEMD_RUN_BIN="$TMP/stub/systemd-run" \
        bash "$ENGINE" rollback-rust --wait 1 --data-dir "$DEF_DATA" >"$TMP/default.out" 2>&1
    DEF_RC=$?
    if [ "$DEF_RC" -ne 0 ] && grep -q 'daemon-guard: 拒絕停' "$TMP/default.out" && alive "$DEF_PID" && [ ! -e "$DEF_MARKS" ]; then
        ok "資料目錄是暫存、埠沒明確給、預設 7788 有人監聽：rollback-rust 拒絕，沒有送任何 signal"
    else
        bad "預設埠情境沒有被擋下（rc=$DEF_RC）：$(cat "$TMP/default.out") marks=$(cat "$DEF_MARKS" 2>/dev/null)"
    fi
    kill -KILL "$DEF_PID" 2>/dev/null || true
else
    bad "預設埠的假 daemon 沒起來"
fi


echo "$PASS passed, $FAIL failed"
[ "$FAIL" -eq 0 ]
