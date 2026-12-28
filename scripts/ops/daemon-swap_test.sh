#!/bin/bash
set -u
REAL_HERE="$(cd "$(dirname "$0")" && pwd)"
. "$REAL_HERE/ops-test-guard.sh"
ops_test_guard
. "$REAL_HERE/daemon-swap-testlib.sh"

setup 10 10
printf 'old-backup-1\n' > "$DAEMON_DB.bak-20000101-0000"
printf 'old-backup-2\n' > "$DAEMON_DB.bak-20010101-0000"
printf 'stale-bak\n' > "$AGM_REPO/target/release/agents-managerd-go.bak-0000dead"
printf 'stale-prev\n' > "$AGM_REPO/target/release/agents-managerd-go.prev-0000dead-20000101-000000-1"
ln -s "$SCRIPT" "$AGM_REPO/target/release/agents-managerd-go.bak-0000link"
rc=$(run)
check_eq "順利時 rc=0" "0" "$rc"
check_file "成功後清掉舊的 .bak- binary 備份" no "$AGM_REPO/target/release/agents-managerd-go.bak-0000dead"
check_file "成功後清掉舊的 .prev- binary 備份" no "$AGM_REPO/target/release/agents-managerd-go.prev-0000dead-20000101-000000-1"
check_file "binary 備份只清一般檔，符號連結不碰" yes "$AGM_REPO/target/release/agents-managerd-go.bak-0000link"
check_file "成功後保留這趟的 .bak- 備份" yes "$AGM_REPO/target/release/agents-managerd-go.bak-$OLD"
check_eq "成功後只剩這趟的 .prev- 備份" "1" "$(ls "$AGM_REPO"/target/release/agents-managerd-go.prev-* 2>/dev/null | wc -l | tr -d ' ')"
check "預期版本從 checkout 讀出來" "checkout SCHEMA_VERSION=10, db user_version=10, bumped=no" "$SWAP_LOG"
check "有換上新 binary" "new-binary" "$AGM_DIR/started-binary.log"
check_eq ".built 寫的是這次的 sha" "$(echo "$SHA" | cut -c1-8)" "$(cat "$AGM_DIR/daemon-update.built")"
check "啟動走 launchd（nice 0）" "submit -l am-daemon-swap" "$AGM_DIR/launchctl.log"
check "停機前用原持有權續約 restart lease" "lease renew restart --owner bot-me --fence 9 --ttl 900" "$AGM_DIR/calls.log"
check_no "不是在 pane 裡直接背景起" "nohup" "$SCRIPT"
check_file "成功後保留這趟 DB 備份" yes "$(logged_db_backup)"
check_file "成功後刪除較舊 DB 備份" no "$DAEMON_DB.bak-20000101-0000"
check_file "成功後刪除另一份較舊 DB 備份" no "$DAEMON_DB.bak-20010101-0000"
check_eq "成功後只保留一份 DB 備份" "1" "$(db_backup_count)"
teardown

setup 10 10
export STUB_RENEW_FAIL=1
rc=$(run)
check_eq "停機前 lease renew 失敗就 defer（rc=4）" "4" "$rc"
check "失敗的續約已留下錯誤" "換版前 restart lease 續約失敗" "$SWAP_LOG"
check "續約失敗後仍嘗試歸還窗口" "lease release restart" "$AGM_DIR/calls.log"
check_eq "續約失敗沒有重啟 daemon" "0" "$(wc -l < "$AGM_DIR/starts.log" | tr -d ' ')"
check_eq "續約失敗保留舊 binary" "old-binary" "$(cat "$AGM_REPO/target/release/agents-managerd-go")"
teardown

setup 10 10
mkdir "$AGM_DIR/daemon-update.built"
rc=$(run)
check_eq "built marker 寫入失敗回報 rc=13" "13" "$rc"
check "built marker 寫入失敗明確記錄" "部署成功但寫入 daemon-update.built 失敗" "$SWAP_LOG"
check "健康的新 binary 保持在線" "new-binary" "$AGM_DIR/started-binary.log"
check_no "marker 失敗不回滾健康 binary" "ROLLBACK requested" "$SWAP_LOG"
teardown

setup 10 10
( umask 022; rc=$(run); check_eq "備份權限：順利時 rc=0" "0" "$rc" )
BK=$(logged_db_backup)
MODE=$(stat -c '%a' "$BK" 2>/dev/null || stat -f '%Lp' "$BK")
check_eq "DB 備份檔權限是 600（呼叫端 umask 022 也一樣）" "600" "$MODE"
teardown

setup 10 10
printf 'precious-pre-migration-backup\n' > "$DAEMON_DB.bak-samestamp"
rc=$(SWAP_BACKUP_STAMP=samestamp run)
check_eq "備份檔已存在：rc=5" "5" "$rc"
check_eq "既有的備份一個字都沒動" "precious-pre-migration-backup" "$(cat "$DAEMON_DB.bak-samestamp")"
check_eq "沒有重啟 daemon" "0" "$(wc -l < "$AGM_DIR/starts.log" | tr -d ' ')"
teardown

setup 10 10
rc=$(STUB_BACKUP_FAIL=1 run)
check_eq "備份失敗：rc=5" "5" "$rc"
check "備份失敗要交還窗口" "lease release restart" "$AGM_DIR/calls.log"
check_eq "沒有重啟 daemon" "0" "$(wc -l < "$AGM_DIR/starts.log" | tr -d ' ')"
teardown

setup 10 11
rc=$(run)
check_eq "DB 比目標 binary 新：rc=3" "3" "$rc"
check "log 講明是 schema 比 binary 新" "比要換上的" "$SWAP_LOG"
check_eq "沒有重啟 daemon" "0" "$(wc -l < "$AGM_DIR/starts.log" | tr -d ' ')"
check_eq "線上 binary 沒被動" "old-binary" "$(cat "$AGM_REPO/target/release/agents-managerd-go")"
check_eq "沒有拍備份" "0" "$(db_backup_count)"
teardown

setup 10 10
: > "$ROOT/uv"
rc=$(run)
check_eq "讀不到 user_version：rc=3" "3" "$rc"
check_eq "沒有重啟 daemon" "0" "$(wc -l < "$AGM_DIR/starts.log" | tr -d ' ')"
teardown

setup 10 10
NEWER=$(/usr/bin/git -C "$CHECKOUT" commit -q --allow-empty -m newer && /usr/bin/git -C "$CHECKOUT" rev-parse HEAD)
/usr/bin/git -C "$CHECKOUT" checkout -q "$SHA"
export OLD="$NEWER"
rc=$(run)
check_eq "目標較舊時 swap rc=3" "3" "$rc"
check "說明不會降版" "不是要換上的 $SHA 的祖先或同一顆，無法確認不是降版" "$SWAP_LOG"
check_no "沒有切換 binary" "new-binary" "$AGM_DIR/started-binary.log"
check_file "沒有備份正式 binary" no "$AGM_REPO/target/release/agents-managerd-go.bak-$OLD"
teardown

setup 10 10
export STUB_SWAP_BINARY_ON_ACQUIRE=1
rc=$(run)
check_eq "窗口前 live 改變時 swap rc=3" "3" "$rc"
check "說明 live 已改變並重讀" "取得 restart 窗口後線上 binary 已改變" "$SWAP_LOG"
check "歸還 restart 窗口" "restart 窗口已交還（線上 binary 已改變）" "$SWAP_LOG"
check_no "沒有啟動較舊 binary" "new-binary" "$AGM_DIR/started-binary.log"
check_eq "保留取得窗口時的 live" "newer-live-binary" "$(cat "$AGM_REPO/target/release/agents-managerd-go")"
teardown

setup 11 10
rc=$(run)
check_eq "升 schema 也是 rc=0" "0" "$rc"
check "認得出這批升了 schema" "SCHEMA_VERSION=11, db user_version=10, bumped=yes" "$SWAP_LOG"
check "用 checkout 的版本比對，不是寫死的數字" "user_version=11 (expected 11)" "$SWAP_LOG"
check_no "不會把 migrate 成功當成失敗回滾" "ROLLBACK" "$SWAP_LOG"
check_eq "成功換版寫下 outcome=deployed" "deployed" "$(last_attempt .outcome)"
check_eq "成功紀錄帶候選 sha" "$SHA" "$(last_attempt .sha)"
check_eq "成功紀錄帶套用的 supervisor 規則" "compared" "$(last_attempt .supervisor_rule)"
check_eq "成功紀錄有開始與結束時間" "true" "$(last_attempt '(.started_at|type=="string") and (.finished_at|type=="string")')"
check_eq "成功紀錄沒有原因" "null" "$(last_attempt .reason)"
teardown

setup 11 10
export STUB_SUPERVISOR_BEFORE=idle STUB_SUPERVISOR=stopped
rc=$(run)
check_eq "往前修之後以 rc=6 結束（不是回滾）" "6" "$rc"
check_eq "往前修紀錄 outcome=forward_fixed" "forward_fixed" "$(last_attempt .outcome)"
check "講清楚往前修的理由" "先往前修（舊 binary 開不了這個 DB）" "$SWAP_LOG"
check "往前修成功就停在新 binary" "forward-fix ok" "$SWAP_LOG"
check_no "沒有還原 DB" "db restored" "$SWAP_LOG"
check_eq "線上留著新 binary" "new-binary" "$(tail -1 "$AGM_DIR/started-binary.log")"
teardown

setup 10 10
printf 'older-backup\n' > "$DAEMON_DB.bak-20000101-0000"
printf 'stale-bak\n' > "$AGM_REPO/target/release/agents-managerd-go.bak-0000dead"
printf 'stale-prev\n' > "$AGM_REPO/target/release/agents-managerd-go.prev-0000dead-20000101-000000-1"
export STUB_SUPERVISOR_BEFORE=idle STUB_SUPERVISOR=stopped
rc=$(run)
check_eq "沒升 schema 的失敗走回滾（rc=7）" "7" "$rc"
check_file "回滾不清舊的 .bak- binary 備份" yes "$AGM_REPO/target/release/agents-managerd-go.bak-0000dead"
check_file "回滾不清舊的 .prev- binary 備份" yes "$AGM_REPO/target/release/agents-managerd-go.prev-0000dead-20000101-000000-1"
check_no "不會講往前修" "forward-fix" "$SWAP_LOG"
check_no "沒升 schema 不還原 DB" "db restored" "$SWAP_LOG"
check "說明 DB 原樣保留" "db left as is" "$SWAP_LOG"
check_eq "binary 換回舊的" "old-binary" "$(cat "$AGM_REPO/target/release/agents-managerd-go")"
check "swap 回滾時先持久化 rejected sha" "$SHA" "$AGM_DIR/daemon-update.rejected"
check_eq "回滾紀錄 outcome=rolled_back" "rolled_back" "$(last_attempt .outcome)"
check_eq "回滾紀錄帶候選 sha" "$SHA" "$(last_attempt .sha)"
check_eq "回滾紀錄帶失敗階段" "supervisor" "$(last_attempt .stage)"
check_eq "回滾紀錄帶原因" "supervisor status 不健康或未知（stopped）" "$(last_attempt .reason)"
check_eq "回滾紀錄有結束時間" "string" "$(last_attempt '.finished_at|type')"
check_eq "DB 沒被動" "db@10" "$(cat "$DAEMON_DB")"
check_eq "-wal 原樣保留" "stale-wal" "$(cat "$DAEMON_DB-wal" 2>/dev/null)"
check_eq "-shm 原樣保留" "stale-shm" "$(cat "$DAEMON_DB-shm" 2>/dev/null)"
check_file "回滾後保留這趟 DB 備份" yes "$(logged_db_backup)"
check_file "回滾後保留舊 DB 備份" yes "$DAEMON_DB.bak-20000101-0000"
check_eq "回滾後保留新舊兩份 DB 備份" "2" "$(db_backup_count)"
teardown

setup 10 10
export STUB_SUPERVISOR_BEFORE=idle STUB_SUPERVISOR=stopped STUB_SESSION_OK_AFTER_ROLLBACK=""
rc=$(run)
check_eq "回滾後舊 daemon 沒起來：rc=12（不是已回滾的 7）" "12" "$rc"
check "log 講明回滾後 daemon 沒有在服務" "回滾後 daemon 沒有在服務" "$SWAP_LOG"
check_no "沒起來時不說已回滾" "rolled back pid" "$SWAP_LOG"
check_eq "回復失敗紀錄 outcome=rollback_failed" "rollback_failed" "$(last_attempt .outcome)"
check_eq "回復失敗紀錄保留觸發回滾的原因" "supervisor status 不健康或未知（stopped）" "$(last_attempt .reason)"
check "回復失敗紀錄寫下回復為何失敗" "回滾後 daemon 沒有在服務" <(last_attempt .detail)
check_file "failed old start arms recovery" yes "$AGM_DIR/daemon-swap.recovery"
check_eq "舊 binary 確實被起過" "old-binary" "$(tail -1 "$AGM_DIR/started-binary.log")"
teardown

setup 10 10
export STUB_SUPERVISOR_BEFORE=idle STUB_SUPERVISOR=stopped STUB_MUTATE_DB=1
rc=$(run)
check_eq "沒升 schema 的回滾 rc=7" "7" "$rc"
check_eq "新 daemon 寫過的 DB 內容保留" "mutated-by-new-binary" "$(cat "$DAEMON_DB")"
check_eq "舊 binary 被起回來" "old-binary" "$(tail -1 "$AGM_DIR/started-binary.log")"
teardown
unset STUB_MUTATE_DB

unset STUB_MUTATE_DB

setup 11 10
export STUB_SUPERVISOR_BEFORE=idle STUB_SUPERVISOR=stopped STUB_SESSION_OK_AFTER_FORWARD="" STUB_MUTATE_DB=1
rc=$(run)
check_eq "原子還原：回滾 rc=7" "7" "$rc"
check_eq "DB 內容是備份的（新版寫的被還原掉）" "db@10" "$(cat "$DAEMON_DB")"
check_file "還原後 -wal 清掉" no "$DAEMON_DB-wal"
check_file "還原後 -shm 清掉" no "$DAEMON_DB-shm"
check_eq "還原後的 DB 權限 600" "600" "$(stat -c '%a' "$DAEMON_DB" 2>/dev/null || stat -f '%Lp' "$DAEMON_DB")"
SETASIDE=$(ls "$DAEMON_DB".failed-* 2>/dev/null | grep -v -e '-wal$' -e '-shm$' | head -1)
check_eq "升版後的 DB 已另存（備份後寫入的列還在）" "mutated-by-new-binary" "$(cat "$SETASIDE" 2>/dev/null)"
check_eq "另存檔權限 600" "600" "$(stat -c '%a' "$SETASIDE" 2>/dev/null || stat -f '%Lp' "$SETASIDE")"
check "log 寫明另存路徑" "preserved migrated DB as" "$SWAP_LOG"
check_eq "last-attempt 紀錄有另存路徑" "true" "$(last_attempt '.detail // "" | contains("failed-")')"
LEFT=$(ls "$ROOT" | grep -c 'restore' || true)
check_eq "沒有留下暫存檔" "0" "$LEFT"
teardown

setup 11 10
export STUB_SUPERVISOR_BEFORE=idle STUB_SUPERVISOR=stopped STUB_SESSION_OK_AFTER_FORWARD="" STUB_ACQUIRE_WRITES_DB=1
rc=$(run)
check_eq "舊 daemon 停機前寫入的列在回滾後還在 rc=7" "7" "$rc"
check "還原後的 DB 含停機前寫入" "old-daemon-late-write" "$DAEMON_DB"
check "log 講明備份延到停穩後再做" "DB 備份改到舊 daemon 停穩後再做" "$SWAP_LOG"
unset STUB_ACQUIRE_WRITES_DB
teardown

setup 11 10
export STUB_SUPERVISOR_BEFORE=idle STUB_SUPERVISOR=stopped STUB_SESSION_OK_AFTER_FORWARD="" STUB_MUTATE_DB=1
mkdir -p "$ROOT/fakemv"
cat > "$ROOT/fakemv/mv" <<'STUB'
#!/bin/bash
for a in "$@"; do dest=$a; done
case "$dest" in *".failed-"*) exit 1 ;; esac
exec /bin/mv "$@"
STUB
chmod +x "$ROOT/fakemv/mv"
rc=$(PATH="$ROOT/fakemv:$PATH" run)
check_eq "另存失敗停手 rc=11" "11" "$rc"
check_eq "停手時 DB 還在原位（新版寫的內容沒被搬走）" "mutated-by-new-binary" "$(cat "$DAEMON_DB")"
check_eq "停手時 binary 還是新版的（沒換回舊的）" "new-binary" "$(tail -1 "$AGM_DIR/started-binary.log")"
check "log 講明另存失敗停手" "無法把升版後的 DB 另存保留，已停手" "$SWAP_LOG"
check_file "failed DB preservation never arms recovery" no "$AGM_DIR/daemon-swap.recovery"
check_eq "last-attempt 是 rollback_failed" "rollback_failed" "$(last_attempt .outcome)"
teardown
unset STUB_MUTATE_DB

setup 11 10
rc=$(STUB_BACKUP_FAIL=1 run)
check_eq "升版延後備份失敗：rc=5" "5" "$rc"
check "log 講明把舊 daemon 起回來" "升版備份失敗，把舊 daemon 起回來" "$SWAP_LOG"
check_eq "舊 daemon 已起回（最後啟動的是舊 binary）" "old-binary" "$(tail -1 "$AGM_DIR/started-binary.log")"
check_eq "binary 沒被換上" "old-binary" "$(cat "$AGM_REPO/target/release/agents-managerd-go")"
check_eq "DB 沒被動" "db@10" "$(cat "$DAEMON_DB")"
teardown

setup 11 10
export STUB_SUPERVISOR_BEFORE=idle STUB_SUPERVISOR=stopped STUB_SESSION_OK_AFTER_FORWARD="" STUB_MUTATE_DB=1
mkdir -p "$ROOT/fakecp"
cat > "$ROOT/fakecp/cp" <<'STUB'
#!/bin/bash
for a in "$@"; do dest=$a; done
case "$dest" in
  *restore*) printf 'half-written' > "$dest"; exit 1 ;;   # 還原用的暫存檔：寫一半就失敗
esac
exec /bin/cp "$@"
STUB
chmod +x "$ROOT/fakecp/cp"
rc=$(PATH="$ROOT/fakecp:$PATH" run)
check_eq "DB 還原失敗不起任何 daemon，以 rc=11 留給人處理（不是已回滾的 7）" "11" "$rc"
check_eq "DB 還原失敗時沒起舊 binary：最後一次還是換版那次" "new-binary" "$(tail -1 "$AGM_DIR/started-binary.log")"
SETASIDE=$(ls "$DAEMON_DB".failed-* 2>/dev/null | grep -v -e '-wal$' -e '-shm$' | head -1)
check_eq "新版 DB 已另存保留（內容還在）" "mutated-by-new-binary" "$(cat "$SETASIDE" 2>/dev/null)"
check_eq "另存的 WAL 還在" "stale-wal" "$(cat "$SETASIDE-wal" 2>/dev/null)"
check_eq "另存的 SHM 還在" "stale-shm" "$(cat "$SETASIDE-shm" 2>/dev/null)"
check_file "還原失敗時原 DB 路徑已移走（不會被誤啟動）" no "$DAEMON_DB"
LEFT=$(ls "$ROOT" | grep -c 'restore' || true)
check_eq "失敗後不留暫存檔" "0" "$LEFT"
check "log 講清楚 DB 還原失敗" "DB 還原失敗" "$SWAP_LOG"
check_no "失敗時不能說還原成功" "db restored from" "$SWAP_LOG"
teardown
unset STUB_MUTATE_DB

setup 10 10
mkdir -p "$ROOT/fakecp"
cat > "$ROOT/fakecp/cp" <<'STUB'
#!/bin/bash
for a in "$@"; do dest=$a; done
case "$dest" in
  *agents-managerd-go.new.*) printf 'half-written' > "$dest"; exit 1 ;;   # 換版用的暫存檔：寫一半就失敗
esac
exec /bin/cp "$@"
STUB
chmod +x "$ROOT/fakecp/cp"
rc=$(SWAP_BACKUP_STAMP=first PATH="$ROOT/fakecp:$PATH" run)
check_eq "換版 cp 失敗 rc=5" "5" "$rc"
check_eq "正式 binary 還是舊的" "old-binary" "$(cat "$AGM_REPO/target/release/agents-managerd-go")"
check_eq "舊 daemon 被起回來" "old-binary" "$(tail -1 "$AGM_DIR/started-binary.log")"
check_no "不能說已回滾" "rolled back" "$SWAP_LOG"
check "log 講清楚複製失敗" "新 binary 複製到 target/release 失敗" "$SWAP_LOG"
check_file "不留截斷的暫存檔" no "$AGM_REPO/target/release/agents-managerd-go.new.*"
check_file "沒有寫 .rejected" no "$AGM_DIR/daemon-update.rejected"
rc=$(SWAP_BACKUP_STAMP=second run)
check_eq "cp 恢復後再跑就成功（不是卡在 rc=3）" "0" "$rc"
check_eq "第二次換上新 binary" "new-binary" "$(tail -1 "$AGM_DIR/started-binary.log")"
teardown

setup 10 10
mkdir -p "$ROOT/fakecp"
cat > "$ROOT/fakecp/cp" <<'STUB'
#!/bin/bash
for a in "$@"; do dest=$a; done
case "$dest" in
  *agents-managerd-go.bak-*) printf 'half-written' > "$dest"; exit 1 ;;
esac
exec /bin/cp "$@"
STUB
chmod +x "$ROOT/fakecp/cp"
rc=$(SWAP_BACKUP_STAMP=first PATH="$ROOT/fakecp:$PATH" run)
check_eq "備份 cp 失敗 rc=3（什麼都沒動）" "3" "$rc"
check_file "沒有留下半截的 .bak-<old>" no "$AGM_REPO/target/release/agents-managerd-go.bak-$OLD"
check_eq "正式 binary 沒動" "old-binary" "$(cat "$AGM_REPO/target/release/agents-managerd-go")"
check_file "沒有啟動任何東西" no "$AGM_DIR/started-binary.log"
rc=$(SWAP_BACKUP_STAMP=second run)
check_eq "備份恢復正常後再跑就成功" "0" "$rc"
teardown

setup 10 10
mkdir -p "$ROOT/fakedf"
cat > "$ROOT/fakedf/df" <<'STUB'
#!/bin/sh
printf 'Filesystem 1024-blocks Used Available Capacity Mounted on\n/dev/x 100 99 0 100%% /\n'
STUB
chmod +x "$ROOT/fakedf/df"
rc=$(PATH="$ROOT/fakedf:$PATH" run)
check_eq "空間不足 rc=5" "5" "$rc"
check "log 講明空間不足" "不到新 binary 的兩倍" "$SWAP_LOG"
check_file "沒有啟動任何東西（daemon 沒被停）" no "$AGM_DIR/started-binary.log"
check_eq "正式 binary 沒動" "old-binary" "$(cat "$AGM_REPO/target/release/agents-managerd-go")"
teardown

setup 10 10
export STUB_SUPERVISOR_BEFORE=idle STUB_SUPERVISOR=stopped
mkdir -p "$ROOT/fakecp"
cat > "$ROOT/fakecp/cp" <<'STUB'
#!/bin/bash
for a in "$@"; do dest=$a; done
case "$dest" in
  *agents-managerd-go.restore.*|*/agents-managerd-go) printf 'half-written' > "$dest"; exit 1 ;;
esac
exec /bin/cp "$@"
STUB
chmod +x "$ROOT/fakecp/cp"
rc=$(PATH="$ROOT/fakecp:$PATH" run)
check_eq "cp 寫一半也能靠 .prev- 回滾（rc=7）" "7" "$rc"
check_eq "舊 binary 完整" "old-binary" "$(cat "$AGM_REPO/target/release/agents-managerd-go")"
check "有說回滾完成" "rolled back" "$SWAP_LOG"
teardown

setup 10 10
export STUB_SUPERVISOR_BEFORE=idle STUB_SUPERVISOR=stopped
mkdir -p "$ROOT/fakecp" "$ROOT/fakemv"
cat > "$ROOT/fakecp/cp" <<'STUB'
#!/bin/bash
for a in "$@"; do dest=$a; done
case "$dest" in
  *agents-managerd-go.restore.*) printf 'half-written' > "$dest"; exit 1 ;;
esac
exec /bin/cp "$@"
STUB
cat > "$ROOT/fakemv/mv" <<'STUB'
#!/bin/bash
if [ "$1" = "-f" ] && [[ "$2" == *agents-managerd-go.prev-* ]]; then exit 1; fi
exec /bin/mv "$@"
STUB
chmod +x "$ROOT/fakecp/cp" "$ROOT/fakemv/mv"
rc=$(PATH="$ROOT/fakecp:$ROOT/fakemv:$PATH" run)
check_eq "舊 binary 還原不了 rc=11（不是 7）" "11" "$rc"
check_no "不能說已回滾" "rolled back" "$SWAP_LOG"
check "log 講明還原失敗" "舊 binary 還原失敗" "$SWAP_LOG"
check_eq "沒再啟動任何 daemon（最後一次還是換版那次）" "new-binary" "$(tail -1 "$AGM_DIR/started-binary.log")"
check_file "留著備份可手動還原" yes "$AGM_REPO/target/release/agents-managerd-go.bak-$OLD"
teardown
unset STUB_SUPERVISOR

unset STUB_MUTATE_DB

setup 11 10
export STUB_SUPERVISOR_BEFORE=idle STUB_SUPERVISOR=stopped STUB_SESSION_OK_AFTER_FORWARD="" STUB_MUTATE_DB=1
mkdir -p "$ROOT/fakemv"
cat > "$ROOT/fakemv/mv" <<'STUB'
#!/bin/bash
for a in "$@"; do dest=$a; done
if [ "$dest" = "$DAEMON_DB" ]; then exit 1; fi
exec /bin/mv "$@"
STUB
chmod +x "$ROOT/fakemv/mv"
rc=$(PATH="$ROOT/fakemv:$PATH" run)
check_eq "rename 還原失敗不起任何 daemon，以 rc=11 留給人處理（不是已回滾的 7）" "11" "$rc"
check_eq "rename 還原失敗時沒起舊 binary：最後一次還是換版那次" "new-binary" "$(tail -1 "$AGM_DIR/started-binary.log")"
SETASIDE=$(ls "$DAEMON_DB".failed-* 2>/dev/null | grep -v -e '-wal$' -e '-shm$' | head -1)
check_eq "rename 失敗保留新版 DB（已另存）" "mutated-by-new-binary" "$(cat "$SETASIDE" 2>/dev/null)"
check_eq "rename 失敗保留 WAL（已另存）" "stale-wal" "$(cat "$SETASIDE-wal" 2>/dev/null)"
check_eq "rename 失敗保留 SHM（已另存）" "stale-shm" "$(cat "$SETASIDE-shm" 2>/dev/null)"
check "rename 失敗有講清楚 DB 還原失敗" "DB 還原失敗" "$SWAP_LOG"
teardown
unset STUB_MUTATE_DB

setup 10 10
mkdir -p "$ROOT/fakedate"
cat > "$ROOT/fakedate/date" <<'STUB'
#!/bin/bash
case "$*" in
  *%Y%m%d-%H%M%S*) echo 20000101-000000 ;;
  *) exec /bin/date "$@" ;;
esac
STUB
chmod +x "$ROOT/fakedate/date"
export SWAP_PREV_NONCE=fixed
rc=$(SWAP_BACKUP_STAMP=first PATH="$ROOT/fakedate:$PATH" run)
check_eq "同一秒第一趟換版 rc=0" "0" "$rc"
check_eq "第一趟換上新 binary" "new-binary" "$(tail -1 "$AGM_DIR/started-binary.log")"
STARTS1=$(wc -l < "$AGM_DIR/started-binary.log")
cp "$AGM_REPO/target/release/agents-managerd-go.bak-$OLD" "$AGM_REPO/target/release/agents-managerd-go"
rc=$(SWAP_BACKUP_STAMP=second PATH="$ROOT/fakedate:$PATH" run)
unset SWAP_PREV_NONCE
check_eq "同一秒第二趟照樣換版 rc=0（不撞名）" "0" "$rc"
check_eq "第二趟真的又啟動了 daemon" "yes" "$([ "$(wc -l < "$AGM_DIR/started-binary.log")" -gt "$STARTS1" ] && echo yes || echo no)"
check_eq "第二趟換上新 binary" "new-binary" "$(tail -1 "$AGM_DIR/started-binary.log")"
check "正式 binary 是新的" "new-binary" "$AGM_REPO/target/release/agents-managerd-go"
teardown

setup 10 10
printf 'package schemaguard\n' > "$CHECKOUT/godaemon/internal/schemaguard/pinned_gen.go"
rc=$(run)
check_eq "讀不到版本就中止（rc=3）" "3" "$rc"
check "講清楚不要用上一輪的數字" "不要用上一輪的數字猜" "$SWAP_LOG"
check_no "沒有動到 binary" "submit" "$AGM_DIR/launchctl.log"
teardown

REAL_PINNED="$REAL_HERE/../../godaemon/internal/schemaguard/pinned_gen.go"
REAL_UV=$(sed -n 's/.*PinnedVersion[[:space:]][[:space:]]*int64[[:space:]]*=[[:space:]]*\([0-9]*\).*/\1/p' "$REAL_PINNED" | head -1)
case "$REAL_UV" in
  ''|*[!0-9]*) echo "FAIL - 從真的 pinned_gen.go 算不出版本（拿到 '$REAL_UV'）"; FAIL=$((FAIL + 1)) ;;
  *) echo "ok   - 從真的 pinned_gen.go 算出版本 $REAL_UV" ; PASS=$((PASS + 1)) ;;
esac
setup "$REAL_UV" "$REAL_UV"
cp "$REAL_PINNED" "$CHECKOUT/godaemon/internal/schemaguard/pinned_gen.go"
rc=$(run)
check "真的 pinned_gen.go：腳本讀到的版本跟獨立算法一樣" "checkout SCHEMA_VERSION=$REAL_UV, db user_version=$REAL_UV, bumped=no" "$SWAP_LOG"
check_no "真的 pinned_gen.go：沒有走到讀不到的 ABORT" "讀不到 checkout 的 SCHEMA_VERSION" "$SWAP_LOG"
teardown

setup 12 12
cat > "$CHECKOUT/godaemon/internal/schemaguard/pinned_gen.go" <<'GO'
package schemaguard
const PinnedVersion int64 = 12
GO
rc=$(run)
check "pinned_gen.go 的版本被讀到" "checkout SCHEMA_VERSION=12, db user_version=12, bumped=no" "$SWAP_LOG"
check_no "版本相等時不會被當成「DB 比 binary 還新」" "比要換上的 binary 認得的" "$SWAP_LOG"
teardown

setup 10 10
printf 'someone-elses-binary\n' > "$AGM_REPO/target/release/agents-managerd-go.bak-$OLD"
rc=$(run)
check_eq "回滾點不對就中止（rc=3）" "3" "$rc"
check "講出實際的 sha256" "不是 $OLDHASH" "$SWAP_LOG"
teardown

setup 10 10
export STUB_ACQUIRE_HELD=false
rc=$(run)
check_eq "拿不到窗口以 rc=4 結束" "4" "$rc"
check "記成延後" "DEFER" "$SWAP_LOG"
check_no "沒有重啟" "submit" "$AGM_DIR/launchctl.log"
teardown

setup 10 10
export STUB_SAFE=false
rc=$(run)
check_eq "複查不安全就中止（rc=4）" "4" "$rc"
check "窗口要交還" "lease release restart" "$AGM_DIR/calls.log"
check_no "沒有重啟" "submit" "$AGM_DIR/launchctl.log"
teardown

setup 10 10
export STUB_AGM_STATE_FAIL=before
rc=$(run)
check_eq "換版前 agm state 失敗要中止（rc=3）" "3" "$rc"
check "明講換版前名單不可用" "換版前 agm state 讀取失敗或 bot 名單為空" "$SWAP_LOG"
check "中止前歸還 restart lease" "lease release restart" "$AGM_DIR/calls.log"
check_no "名單讀不到時不能換 binary" "submit" "$AGM_DIR/launchctl.log"
teardown

setup 10 10
export STUB_NAMES_BEFORE='[]'
rc=$(run)
check_eq "換版前空名單要中止（rc=3）" "3" "$rc"
check_no "空名單不能放行換版" "submit" "$AGM_DIR/launchctl.log"
teardown

setup 10 10
export STUB_AGM_STATE_FAIL=after
rc=$(run)
check_eq "換版後 agm state 失敗要 rollback（rc=7）" "7" "$rc"
check "明講新版後名單不可用" "新版後 agm state 讀取失敗或 bot 名單為空" "$SWAP_LOG"
check_eq "失敗後還原舊 binary" "old-binary" "$(cat "$AGM_REPO/target/release/agents-managerd-go")"
teardown

setup 10 10
export STUB_AGM_SUPERVISOR_FAIL=1
rc=$(run)
check_eq "agm supervisor 失敗要 rollback（rc=7）" "7" "$rc"
check "命令回錯時不能接受它輸出的 idle" "agm supervisor 讀取失敗" "$SWAP_LOG"
check_eq "supervisor 讀取失敗後還原舊 binary" "old-binary" "$(cat "$AGM_REPO/target/release/agents-managerd-go")"
teardown

setup 10 10
export STUB_AGM_SUPERVISOR_FAIL_AT=2
rc=$(run)
check_eq "新 daemon provenance 讀取失敗即回滾（rc=7）" "7" "$rc"
check "provenance 讀取失敗原因清楚" "新 daemon 的 agm supervisor 讀取失敗" "$SWAP_LOG"
check_eq "provenance 讀取失敗後還原舊 binary" "old-binary" "$(cat "$AGM_REPO/target/release/agents-managerd-go")"
teardown

setup 10 10
export STUB_SUPERVISOR=""
rc=$(run)
check_eq "空 supervisor status 要 rollback（rc=7）" "7" "$rc"
check "空 status 要當成讀取失敗" "agm supervisor 讀取失敗" "$SWAP_LOG"
check_eq "空 status 後還原舊 binary" "old-binary" "$(cat "$AGM_REPO/target/release/agents-managerd-go")"
teardown

for status in waiting_quota unknown; do
  setup 10 10
  export STUB_SUPERVISOR_BEFORE="idle" STUB_SUPERVISOR="$status"
  rc=$(run)
  check_eq "換版前 idle、換版後 ${status} 要 rollback（rc=7）" "7" "$rc"
  check "拒絕 supervisor 非健康／未知狀態" "supervisor status 不健康或未知" "$SWAP_LOG"
  teardown
done

setup 10 10
export STUB_SUPERVISOR_BEFORE="idle" STUB_SUPERVISOR="waiting_quota" STUB_QUOTA_RESET_AT="2999-01-01T00:00:00Z"
rc=$(run)
check_eq "換版後 waiting_quota 帶未來重置時間不回滾（rc=0）" "0" "$rc"
check "log 講明是額度閘門" "額度閘門擋著（重置 2999-01-01T00:00:00Z）" "$SWAP_LOG"
check_no "沒有 ROLLBACK" "ROLLBACK requested" "$SWAP_LOG"
teardown

setup 10 10
export STUB_SUPERVISOR_BEFORE="idle" STUB_SUPERVISOR="waiting_quota" STUB_QUOTA_RESET_AT="2000-01-01T00:00:00Z"
rc=$(run)
check_eq "換版後 waiting_quota、重置時間已過要 rollback（rc=7）" "7" "$rc"
teardown

setup 10 10
export STUB_SUPERVISOR_BEFORE="unknown" STUB_SUPERVISOR="unknown"
rc=$(run)
check_eq "換版前後都 unknown 仍要 rollback（rc=7）" "7" "$rc"
teardown

setup 10 10
export STUB_SUPERVISOR_BEFORE="" STUB_SUPERVISOR="waiting_quota"
rc=$(run)
check_eq "換版前 status 讀不到、換版後 waiting_quota 要 rollback（rc=7）" "7" "$rc"
teardown

setup 10 10
export STUB_SUPERVISOR_BEFORE="waiting_quota" STUB_SUPERVISOR="waiting_quota"
rc=$(run)
check_eq "換版前後都 waiting_quota 不回滾（rc=0）" "0" "$rc"
check "log 講明是換版前就存在的額度等待" "換版前就是 waiting_quota" "$SWAP_LOG"
check_no "沒有 ROLLBACK" "ROLLBACK requested" "$SWAP_LOG"
check_eq "新 binary 留在線上" "new-binary" "$(tail -1 "$AGM_REPO/target/release/agents-managerd-go")"
teardown

for status in stopped failed unknown; do
  setup 10 10
  export STUB_SUPERVISOR_BEFORE="waiting_quota" STUB_SUPERVISOR="$status"
  rc=$(run)
  check_eq "換版前 waiting_quota、換版後 ${status}：照樣 rollback（rc=7）" "7" "$rc"
  check_eq "額度等待中壞掉的版本（${status}）還原舊 binary" "old-binary" "$(cat "$AGM_REPO/target/release/agents-managerd-go")"
  teardown
done

setup 10 10
export STUB_SUPERVISOR_BEFORE="" STUB_SUPERVISOR="stopped" STUB_DESIRED=false
rc=$(run)
check_eq "換版前讀不到、新 daemon desired_running=false 不回滾（rc=0）" "0" "$rc"
check "log 寫明套用 desired_running=false" "supervisor 狀態值不比對：套用 desired_running=false（status=stopped）" "$SWAP_LOG"
check "略過比對仍有浸泡檢查" "soak ok: pid" "$SWAP_LOG"
check_eq "AGM 停用時新 binary 留在線上" "new-binary" "$(tail -1 "$AGM_REPO/target/release/agents-managerd-go")"
teardown

setup 10 10
export STUB_SUPERVISOR_BEFORE="stopped" STUB_SUPERVISOR="stopped" STUB_DESIRED=true
rc=$(run)
check_eq "desired_running=true 卻 stopped 要 rollback（rc=7）" "7" "$rc"
check "應運行卻 stopped 講明不健康" "supervisor status 不健康或未知（stopped）" "$SWAP_LOG"
check_no "desired true 不走 PRE_SUP 退回" "PRE_SUP 退回" "$SWAP_LOG"
teardown

setup 10 10
export STUB_SUPERVISOR_BEFORE="not_configured" STUB_SUPERVISOR="not_configured" STUB_CONFIGURED=false STUB_DESIRED=true
rc=$(run)
check_eq "not_configured 不回滾（rc=0）" "0" "$rc"
check "log 寫明套用 not_configured" "supervisor 狀態值不比對：套用 not_configured" "$SWAP_LOG"
teardown

setup 10 10
export STUB_SUPERVISOR_BEFORE="stopped" STUB_SUPERVISOR="stopped"
rc=$(run)
check_eq "新 daemon 缺 desired_running、換版前後都 stopped：PRE_SUP 退回不回滾（rc=0）" "0" "$rc"
check "log 寫明套用 PRE_SUP 退回" "supervisor 狀態值不比對：套用 PRE_SUP 退回" "$SWAP_LOG"
teardown

for case in "|stopped" "idle|stopped" "busy|stopped" "stopped|failed"; do
  IFS='|' read -r pre post <<< "$case"
  setup 10 10
  export STUB_SUPERVISOR_BEFORE="$pre" STUB_SUPERVISOR="$post"
  rc=$(run)
  check_eq "新 daemon 缺 desired_running、換版前 ${pre:-讀不到}、換版後 ${post} 要 rollback（rc=7）" "7" "$rc"
  check_no "沒有規則可套用就比對（${case}）" "supervisor 狀態值不比對" "$SWAP_LOG"
  teardown
done

setup 10 10
export STUB_SUPERVISOR_BEFORE="stopped" STUB_SUPERVISOR="stopped" STUB_DESIRED=false STUB_PID_AFTER_SOAK=88888
rc=$(run)
check_eq "浸泡後 daemon pid 換了要 rollback（rc=7）" "7" "$rc"
check "講明浸泡後 pid 換了" "秒後 daemon pid 不是 99999（現在 88888）" "$SWAP_LOG"
teardown

setup 10 10
export STUB_SUPERVISOR_BEFORE="stopped" STUB_SUPERVISOR="stopped" STUB_DESIRED=false STUB_HEALTH_OK_CALLS=1
rc=$(run)
check_eq "浸泡後 health 失敗要 rollback（rc=7）" "7" "$rc"
check "講明浸泡後 health 失敗" "秒後 health 失敗" "$SWAP_LOG"
teardown

setup 10 10
export STUB_SUPERVISOR_BEFORE="stopped" STUB_SUPERVISOR="stopped" STUB_DESIRED=false STUB_DAEMON_SHA="0000000000000000000000000000000000000bad"
rc=$(run)
check_eq "desired_running=false 但新 daemon sha 不符仍 rollback（rc=7）" "7" "$rc"
teardown
export STUB_DAEMON_SHA="$SHA"

setup 10 10
export STUB_SUPERVISOR_BEFORE="stopped" STUB_SUPERVISOR="stopped" STUB_DESIRED=false STUB_NAMES_AFTER='["a"]'
rc=$(run)
check_eq "desired_running=false 但 bot 不見仍 rollback（rc=7）" "7" "$rc"
check "bot 不見講明" "有 bot 不見了" "$SWAP_LOG"
teardown

setup 10 10
export STUB_SUPERVISOR_BEFORE="stopped" STUB_SUPERVISOR="stopped" STUB_DESIRED=true SWAP_SKIP_SUPERVISOR=1
rc=$(run)
check_eq "緊急 env SWAP_SKIP_SUPERVISOR=1 不回滾（rc=0）" "0" "$rc"
check "log 寫明套用 env" "supervisor 狀態值不比對：套用 env SWAP_SKIP_SUPERVISOR=1" "$SWAP_LOG"
teardown

for pre in idle busy ""; do
  setup 10 10
  export STUB_SUPERVISOR_BEFORE="$pre" STUB_SUPERVISOR="stopped"
  rc=$(run)
  check_eq "換版前 ${pre:-讀不到}、換版後 stopped 要 rollback（rc=7）" "7" "$rc"
  check "換版前 ${pre:-讀不到} 變 stopped 講明不健康" "supervisor status 不健康或未知（stopped）" "$SWAP_LOG"
  check_eq "換版前 ${pre:-讀不到} 變 stopped 還原舊 binary" "old-binary" "$(cat "$AGM_REPO/target/release/agents-managerd-go")"
  teardown
done

setup 10 10
export STUB_ACQUIRE_FAIL_TIMES=1 SWAP_WINDOW_TRIES=1 SWAP_WINDOW_WAIT_SECS=0
export STUB_ACQUIRE_BLOCKERS='{"working":[],"delivering":[{"name":"deliv-bot"}],"calls":[{"name":"phone-bot"}],"unreadable":[{"name":"blind-bot"}],"held_leases":[{"owner":"other-ops","own":false}]}'
rc=$(run)
check_eq "各種擋住者沒拿到窗口回 DEFER（rc=4）" "4" "$rc"
check "no window yet 列出 delivering" "delivering=deliv-bot" "$SWAP_LOG"
check "no window yet 列出 calls" "calls=phone-bot" "$SWAP_LOG"
check "no window yet 列出 unreadable" "unreadable=blind-bot" "$SWAP_LOG"
check "no window yet 列出 foreign leases" "leases=other-ops" "$SWAP_LOG"
teardown

setup 10 10
export STUB_WINDOW_ESCALATED_BY="ap-auto-1" STUB_RECHECK_CALL="phone-bot"
rc=$(run)
check_eq "3a 複查有進行中通話且未允許中斷時中止（rc=4）" "4" "$rc"
check "3a 複查中止前歸還窗口" "lease release restart" "$AGM_DIR/calls.log"
check "3a 複查印出通話名單" "calls=\['phone-bot'\]" "$SWAP_LOG"
teardown

setup 10 10
export STUB_RECHECK_CALL="phone-bot" STUB_RECHECK_CALL_ALLOWED=1
rc=$(run)
check_eq "使用者明講要中斷通話時照換（rc=0）" "0" "$rc"
teardown

for broken in mktemp cp; do
  for back in 1 ""; do
    setup 10 10
    export STUB_SESSION_OK_AFTER_ROLLBACK="$back"
    rc=$(
      mktemp() { case "$*" in *.prev-*) return 1 ;; esac; command mktemp "$@"; }
      cp() { case "$*" in *.new.*) return 1 ;; esac; command cp "$@"; }
      export -f "${broken?}"
      run
    )
    check_eq "停機後 ${broken} 失敗：舊 daemon 有起回舊 binary" "old-binary" "$(cat "$AGM_DIR/started-binary.log")"
    check "停機後 ${broken} 失敗：歸還窗口" "lease release restart" "$AGM_DIR/calls.log"
    if [ -n "$back" ]; then
      check_eq "停機後 ${broken} 失敗、舊 daemon 起得來（rc=5）" "5" "$rc"
    else
      check_eq "停機後 ${broken} 失敗、舊 daemon 起不來（rc=11）" "11" "$rc"
      check "停機後 ${broken} 失敗、起不來有明講" "舊 daemon 也沒起來" "$SWAP_LOG"
      check_eq "停機後 ${broken} 失敗、起不來記進上次嘗試" "rollback_failed" "$(last_attempt .outcome)"
    fi
    teardown
  done
done

echo "$PASS passed, $FAIL failed"
[ "$FAIL" -eq 0 ]
