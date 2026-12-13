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
expect_refuse() {
    if dg_verify "$@" 2>/dev/null; then return 1; fi
    return 0
}

BIN="$TMP/bin/agents-managerd"
guard_fake_install "$BIN" "$TMP/fake"
TMP_SR_LOG="$TMP/systemd-run.log"
mkdir -p "$TMP/stub" "$TMP/marks" "$TMP/data"
printf '#!/bin/bash\necho "$*" >> "%s"\nexit 0\n' "$TMP_SR_LOG" > "$TMP/stub/systemd-run"
chmod +x "$TMP/stub/systemd-run"
printf '#!/bin/bash\nexit 0\n' > "$TMP/stub/sleep"
chmod +x "$TMP/stub/sleep"

DATA="$TMP/data"
PORT="$(guard_free_port)"
MARKS="$TMP/marks/fake.log"
guard_fake_start "$BIN" "$TMP/fake" "$DATA" "$PORT" "$MARKS" || { echo "FAIL - 假 daemon 沒起來"; exit 1; }
PID="$GUARD_FAKE_PID"
PIDS="$PIDS $PID"

if dg_verify "$PID" "$DATA" "$PORT" 1 1 "$BIN" 2>/dev/null; then
    ok "鎖持有者、監聽者、執行檔都吻合 → 放行"
else
    bad "正確的 pid 被拒絕"
fi
if expect_refuse "$PID" "$DATA" "$PORT" 1 1 "$TMP/elsewhere/agents-managerd"; then
    ok "執行檔不在預期清單 → 拒絕"
else
    bad "執行檔不在預期清單卻放行"
fi
if expect_refuse "$PID" "$DATA" "$PORT" 1 0 "$BIN"; then
    ok "資料目錄不是正式目錄、埠沒明確給 → 拒絕"
else
    bad "資料目錄不是正式目錄卻沒明確給埠，仍放行"
fi
if expect_refuse "$PID" "$DATA" "$PORT" 0 1 "$BIN"; then
    ok "埠不是 7788、資料目錄沒明確給 → 拒絕"
else
    bad "埠不是 7788 卻沒明確給資料目錄，仍放行"
fi
if expect_refuse 999999 "$DATA" "$PORT" 1 1 "$BIN"; then
    ok "不存在的 pid → 拒絕"
else
    bad "不存在的 pid 卻放行"
fi
OTHER_DATA="$TMP/other-data"
mkdir -p "$OTHER_DATA"
if expect_refuse "$PID" "$OTHER_DATA" "$PORT" 1 1 "$BIN"; then
    ok "daemon.lock 不是它持有 → 拒絕"
else
    bad "鎖不是它持有的資料目錄卻放行"
fi
sleep 300 &
BYSTANDER=$!
PIDS="$PIDS $BYSTANDER"
if expect_refuse "$BYSTANDER" "$DATA" "$PORT" 1 1 "$BIN"; then
    ok "非鎖持有者的行程 → 拒絕"
else
    bad "不是鎖持有者的行程卻放行"
fi

NL_DATA="$TMP/nolisten-data"
NL_PORT="$(guard_free_port)"
NL_MARKS="$TMP/marks/nolisten.log"
mkdir -p "$NL_DATA"
guard_fake_start "$BIN" "$TMP/fake" "$NL_DATA" "$NL_PORT" "$NL_MARKS" 0 || true
NL_PID="$GUARD_FAKE_PID"
PIDS="$PIDS $NL_PID"
if dg_verify "$NL_PID" "$NL_DATA" "$NL_PORT" 1 1 "$BIN" 2>/dev/null; then
    ok "拿了鎖、還沒監聽、埠上沒有任何人 → 放行（卡住的 Go 也能退回）"
else
    bad "拿了鎖但還沒監聽的 daemon 被拒絕"
fi

python3 -c 'import socket, time
s = socket.socket(); s.setsockopt(socket.SOL_SOCKET, socket.SO_REUSEADDR, 1)
s.bind(("127.0.0.1", int(__import__("sys").argv[1]))); s.listen(4); time.sleep(300)' "$NL_PORT" &
INTRUDER=$!
PIDS="$PIDS $INTRUDER"
sleep 1
if expect_refuse "$NL_PID" "$NL_DATA" "$NL_PORT" 1 1 "$BIN"; then
    ok "埠被別的行程監聽（pid 不是監聽者）→ 拒絕"
else
    bad "埠被別的行程監聽卻放行"
fi
kill -KILL "$INTRUDER" 2>/dev/null || true

RN_DATA="$TMP/rename-data"
RN_PORT="$(guard_free_port)"
RN_DIR="$TMP/release"
RN_BIN="$RN_DIR/agents-managerd"
mkdir -p "$RN_DATA" "$RN_DIR"
cp -L "$BIN" "$RN_BIN"
guard_fake_start "$RN_BIN" "$TMP/fake" "$RN_DATA" "$RN_PORT" "$TMP/marks/rename.log" || bad "改名測試的假 daemon 沒起來"
RN_PID="$GUARD_FAKE_PID"
PIDS="$PIDS $RN_PID"
mv "$RN_BIN" "$RN_BIN.prev-0000dead-20000101-000000-1"
cp -L "$BIN" "$RN_BIN"
if dg_verify "$RN_PID" "$RN_DATA" "$RN_PORT" 1 1 "$RN_BIN" 2>/dev/null; then
    ok "執行中的檔被 mv 成 .prev-* 、新檔換上：仍認得是預期的 daemon"
else
    bad "執行中的檔改名成 .prev-* 後被拒絕"
fi
mkdir -p "$TMP/elsewhere"
mv "$RN_BIN.prev-0000dead-20000101-000000-1" "$TMP/elsewhere/agents-managerd.prev-0000dead-20000101-000000-1"
if expect_refuse "$RN_PID" "$RN_DATA" "$RN_PORT" 1 1 "$RN_BIN"; then
    ok "執行中的檔被移出 release 目錄 → 拒絕"
else
    bad "執行檔搬出 release 目錄後仍放行"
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
    ok "執行檔已被 unlink（exe 顯示 deleted）仍比對得到原路徑"
else
    bad "執行檔被 unlink 後比對失敗"
fi

if alive "$PID" && [ ! -e "$MARKS" ] && [ ! -e "$TMP/marks/nolisten.log" ]; then
    ok "以上檢查都沒有送任何 signal"
else
    bad "檢查過程中假 daemon 被送了 signal"
fi

ENGINE="$HERE/daemon-engine.sh"
OLD_CHECKOUT="$TMP/old-checkout"
mkdir -p "$OLD_CHECKOUT/godaemon/internal/schemaguard" "$TMP/prev-bin" "$TMP/dest-bin"
printf 'package schemaguard\n\nconst PinnedVersion int64 = 124\n' > "$OLD_CHECKOUT/godaemon/internal/schemaguard/pinned_gen.go"
git -C "$OLD_CHECKOUT" init -q
git -C "$OLD_CHECKOUT" add -A
git -C "$OLD_CHECKOUT" -c user.email=guard@test -c user.name=guard commit -qm old >/dev/null
OLD_FULL="$(git -C "$OLD_CHECKOUT" rev-parse HEAD)"
printf '#!/bin/bash\nif [ "${1:-}" = --version ]; then echo "agents-managerd-go devel %s"; exit 0; fi\nexit 0\n' "$OLD_FULL" > "$TMP/prev-bin/agents-managerd-go"
chmod +x "$TMP/prev-bin/agents-managerd-go"
PREV_BIN="$TMP/prev-bin/agents-managerd-go"
OLD_HASH="$(shasum -a 256 "$PREV_BIN" | cut -c1-16)"
cp -L "$BIN" "$TMP/dest-bin/agents-managerd-go"
DEST_BIN="$TMP/dest-bin/agents-managerd-go"
cat > "$TMP/stub/agm" <<'AGMSTUB'
#!/bin/bash
printf '%s' '{"safe":true,"held_leases":[],"unreadable":[],"working":[],"delivering":[],"in_flight":[]}'
AGMSTUB
chmod +x "$TMP/stub/agm"
guard_db() {
    python3 -c 'import sqlite3, sys; c = sqlite3.connect(sys.argv[1]); c.execute("pragma user_version = 124"); c.commit(); c.close()' "$1/agents-manager.sqlite3"
}
ENG_DATA="$TMP/engine-data"
for p in $PID $BYSTANDER $NL_PID $RN_PID $DEL_PID; do kill -KILL "$p" 2>/dev/null || true; done
ENG_PORT="$(guard_free_port)"
: > "$TMP_SR_LOG"
ENG_MARKS="$TMP/marks/engine.log"
mkdir -p "$ENG_DATA"
guard_db "$ENG_DATA"
printf 'go\n' > "$ENG_DATA/daemon.engine"
cp "$ENG_DATA/daemon.engine" "$TMP/engine.before"
guard_fake_start "$BIN" "$TMP/fake" "$ENG_DATA" "$ENG_PORT" "$ENG_MARKS" 0 || bad "engine 用的假 daemon 沒起來"
ENG_PID="$GUARD_FAKE_PID"
PIDS="$PIDS $ENG_PID"
python3 -c 'import socket, sys, time
s = socket.socket(); s.setsockopt(socket.SOL_SOCKET, socket.SO_REUSEADDR, 1)
s.bind(("127.0.0.1", int(sys.argv[1]))); s.listen(4); time.sleep(300)' "$ENG_PORT" &
ENG_INTRUDER=$!
PIDS="$PIDS $ENG_INTRUDER"
sleep 1
PATH="$TMP/stub:$PATH" AM_RUST_BIN="$BIN" AM_GO_BIN="$DEST_BIN" AGM_BIN="$TMP/stub/agm" AGM_DIR="$TMP/supervisor" AM_DATA_DIR="$ENG_DATA" AM_PORT_CHECK="$ENG_PORT" \
    AGM_REPO="$TMP/repo" SYSTEMD_RUN_BIN="$TMP/stub/systemd-run" \
    bash "$ENGINE" rollback-go --prev "$PREV_BIN" --old-hash "$OLD_HASH" --old-checkout "$OLD_CHECKOUT" --wait 1 --data-dir "$ENG_DATA" --port "$ENG_PORT" >"$TMP/engine.out" 2>&1
ENG_RC=$?
if [ "$ENG_RC" -ne 0 ] && grep -q '守門拒絕 pid' "$TMP/engine.out"; then
    ok "rollback-go 被守門擋下（rc=${ENG_RC}）"
else
    bad "rollback-go 沒有被守門擋下（rc=${ENG_RC}）：$(cat "$TMP/engine.out")"
fi
if cmp -s "$TMP/engine.before" "$ENG_DATA/daemon.engine"; then
    ok "守門拒絕時選擇檔逐位元組不變（仍是 go）"
else
    bad "守門拒絕時選擇檔被改動：$(cat "$ENG_DATA/daemon.engine")"
fi
if [ ! -e "$ENG_MARKS" ] && alive "$ENG_PID"; then
    ok "rollback-go 守門拒絕時沒有送任何 signal"
else
    bad "rollback-go 對假 daemon 送了 signal"
fi
if [ -s "$TMP_SR_LOG" ]; then
    bad "守門拒絕後仍然呼叫了 systemd-run"
else
    ok "守門拒絕後沒有呼叫 systemd-run"
fi
kill -KILL "$ENG_INTRUDER" 2>/dev/null || true

FS_DATA="$TMP/fail-data"
kill -KILL "$ENG_PID" 2>/dev/null || true
FS_PORT="$(guard_free_port)"
: > "$TMP_SR_LOG"
mkdir -p "$FS_DATA"
guard_db "$FS_DATA"
printf 'go\n' > "$FS_DATA/daemon.engine"
cp "$FS_DATA/daemon.engine" "$TMP/fail.before"
guard_fake_start "$BIN" "$TMP/fake" "$FS_DATA" "$FS_PORT" "$TMP/marks/fail.log" || bad "停止失敗測試的假 daemon 沒起來"
FS_PID="$GUARD_FAKE_PID"
PIDS="$PIDS $FS_PID"
printf '#!/bin/bash\nif [ "$1" = -0 ]; then exit 0; fi\necho "$*" >> "%s"\nexit 0\n' "$TMP/kill.log" > "$TMP/stub/kill-stub"
chmod +x "$TMP/stub/kill-stub"
PATH="$TMP/stub:$PATH" AM_RUST_BIN="$BIN" AM_GO_BIN="$DEST_BIN" AGM_BIN="$TMP/stub/agm" AGM_DIR="$TMP/supervisor" AM_DATA_DIR="$FS_DATA" AM_PORT_CHECK="$FS_PORT" KILL_BIN="$TMP/stub/kill-stub" \
    AGM_REPO="$TMP/repo" SYSTEMD_RUN_BIN="$TMP/stub/systemd-run" \
    bash "$ENGINE" rollback-go --prev "$PREV_BIN" --old-hash "$OLD_HASH" --old-checkout "$OLD_CHECKOUT" --wait 1 --data-dir "$FS_DATA" --port "$FS_PORT" >"$TMP/fail.out" 2>&1
FS_RC=$?
if [ "$FS_RC" -ne 0 ] && grep -q '無法停止既有 daemon' "$TMP/fail.out"; then
    ok "停止失敗（rc=${FS_RC}）"
else
    bad "停止失敗沒有報錯（rc=${FS_RC}）：$(cat "$TMP/fail.out")"
fi
if cmp -s "$TMP/fail.before" "$FS_DATA/daemon.engine"; then
    ok "停止失敗後選擇檔已還原（逐位元組與原本相同）"
else
    bad "停止失敗後選擇檔沒還原：$(cat "$FS_DATA/daemon.engine")"
fi
if [ -s "$TMP_SR_LOG" ]; then
    bad "停止失敗後仍然呼叫了 systemd-run"
else
    ok "停止失敗後沒有啟動舊 Go"
fi
kill -KILL "$FS_PID" 2>/dev/null || true

PRE_DATA="$TMP/pre-data"
PRE_PORT="$(guard_free_port)"
PRE_MARKS="$TMP/marks/pre.log"
mkdir -p "$PRE_DATA"
guard_db "$PRE_DATA"
printf 'go\n' > "$PRE_DATA/daemon.engine"
cp "$PRE_DATA/daemon.engine" "$TMP/pre.before"
guard_fake_start "$BIN" "$TMP/fake" "$PRE_DATA" "$PRE_PORT" "$PRE_MARKS" || bad "預檢測試的持鎖 daemon 沒起來"
PRE_HOLDER="$GUARD_FAKE_PID"
PIDS="$PIDS $PRE_HOLDER"
(cd "$TMP/fake" && PYTHONHOME=/usr FAKE_NOLOCK=1 FAKE_LISTEN=0 FAKE_DATA="$PRE_DATA" FAKE_PORT="$PRE_PORT" FAKE_MARKS="$PRE_MARKS" exec "$BIN" serve) >/dev/null 2>&1 &
PRE_STRAY=$!
PIDS="$PIDS $PRE_STRAY"
sleep 1
PATH="$TMP/stub:$PATH" AM_RUST_BIN="$BIN" AM_GO_BIN="$DEST_BIN" AGM_BIN="$TMP/stub/agm" AGM_DIR="$TMP/supervisor" AM_DATA_DIR="$PRE_DATA" AM_PORT_CHECK="$PRE_PORT" \
    AGM_REPO="$TMP/repo" SYSTEMD_RUN_BIN="$TMP/stub/systemd-run" \
    bash "$ENGINE" rollback-go --prev "$PREV_BIN" --old-hash "$OLD_HASH" --old-checkout "$OLD_CHECKOUT" --wait 1 --data-dir "$PRE_DATA" --port "$PRE_PORT" >"$TMP/pre.out" 2>&1
PRE_RC=$?
if [ "$PRE_RC" -ne 0 ] && grep -q '守門拒絕 pid' "$TMP/pre.out"; then
    ok "有一個 pid 不通過（沒拿鎖的同名行程）→ 整批拒絕"
else
    bad "整批沒有因為一個 pid 不通過而拒絕（rc=${PRE_RC}）：$(cat "$TMP/pre.out")"
fi
if [ ! -e "$PRE_MARKS" ] && alive "$PRE_HOLDER"; then
    ok "預檢拒絕時，合格的那顆也沒被 signal（先驗完全部才停）"
else
    bad "預檢拒絕前已對合格的 daemon 送了 signal：$(cat "$PRE_MARKS" 2>/dev/null)"
fi
if cmp -s "$TMP/pre.before" "$PRE_DATA/daemon.engine"; then
    ok "預檢拒絕時選擇檔不變"
else
    bad "預檢拒絕時選擇檔被改動"
fi
kill -KILL "$PRE_HOLDER" "$PRE_STRAY" 2>/dev/null || true


DEF_DATA="$TMP/default-data"
DEF_MARKS="$TMP/marks/default.log"
mkdir -p "$DEF_DATA"
guard_db "$DEF_DATA"
if guard_fake_start "$BIN" "$TMP/fake" "$DEF_DATA" 7788 "$DEF_MARKS"; then
    DEF_PID="$GUARD_FAKE_PID"
    PIDS="$PIDS $DEF_PID"
    env -u AM_PORT_CHECK -u AM_PORT_SWAP PATH="$TMP/stub:$PATH" AM_RUST_BIN="$BIN" AM_GO_BIN="$DEST_BIN" AGM_BIN="$TMP/stub/agm" AGM_DIR="$TMP/supervisor" AM_DATA_DIR="$DEF_DATA" \
        AGM_REPO="$TMP/repo" SYSTEMD_RUN_BIN="$TMP/stub/systemd-run" \
        bash "$ENGINE" rollback-go --prev "$PREV_BIN" --old-hash "$OLD_HASH" --old-checkout "$OLD_CHECKOUT" --wait 1 --data-dir "$DEF_DATA" >"$TMP/default.out" 2>&1
    DEF_RC=$?
    if [ "$DEF_RC" -ne 0 ] && grep -q '守門拒絕 pid' "$TMP/default.out" && alive "$DEF_PID" && [ ! -e "$DEF_MARKS" ]; then
        ok "資料目錄是暫存、埠沒明確給、預設 7788 有人監聽：rollback-go 拒絕，沒有送任何 signal"
    else
        bad "預設埠情境沒有被擋下（rc=${DEF_RC}）：$(cat "$TMP/default.out") marks=$(cat "$DEF_MARKS" 2>/dev/null)"
    fi
    kill -KILL "$DEF_PID" 2>/dev/null || true
else
    bad "預設埠的假 daemon 沒起來"
fi

echo "$PASS passed, $FAIL failed"
[ "$FAIL" -eq 0 ]
