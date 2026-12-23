#!/bin/bash
set -u
HERE="$(cd "$(dirname "$0")" && pwd)"
. "$HERE/ops-test-guard.sh"
ops_test_guard
PASS=0
FAIL=0
. "$HERE/disk-gc-testlib.sh"

run_go() { PATH="$BIN:${AM_CANARY_DIR:+$AM_CANARY_DIR:}/usr/bin:/bin" AGM_REPO="$REPO" DF_BIN="$BIN/df" AGM_BIN="$BIN/agm" DISK_GC_GH_BIN="$BIN/gh-none" DISK_GC_LOG="$LOG" DISK_GC_GO_CACHE_MB="${CAP_MB:-1}" bash "$AGM_DIR/bin/disk-gc.sh" >/dev/null 2>&1; echo $?; }
fill() {
  blob "$1/00/week-a" 700; hours_old 200 "$1/00/week-a"
  blob "$1/ab/threeday-d" 700; hours_old 72 "$1/ab/threeday-d"
  blob "$1/ab/day-a" 700; hours_old 36 "$1/ab/day-a"
  blob "$1/ff/today-d" 700; hours_old 6 "$1/ff/today-d"
}

setup
mk_go_cache "$GOC"; fill "$GOC"
equals "預設上限（60 GB）沒超過 exit 0" "$(run)" "0"
exists "沒超過上限：最舊的項目也不刪" "$GOC/00/week-a"
check_no "沒超過上限：不記修剪" "修剪 Go 快取" "$LOG"
teardown

setup
mk_go_cache "$GOC"; fill "$GOC"
blob "$GOC/not-a-shard/old" 10; hours_old 200 "$GOC/not-a-shard/old"
hours_old 200 "$GOC/README" "$GOC/trim.txt"
equals "超過上限 exit 0" "$(CAP_MB=2 run_go)" "0"
gone   "超過上限：超過 2 天沒用的項目刪掉" "$GOC/00/week-a"
gone   "超過上限：3 天沒用的也刪" "$GOC/ab/threeday-d"
exists "刪到上限以下就停：1 天多的留著" "$GOC/ab/day-a"
exists "今天用過的留著" "$GOC/ff/today-d"
exists "README 不刪" "$GOC/README"
exists "trim.txt 不刪" "$GOC/trim.txt"
exists "兩位十六進位目錄以外的東西不碰" "$GOC/not-a-shard/old"
check  "log 記前後大小與上限" "修剪 Go 快取 .*go-build：.* MB → .* MB（上限 2 MB" "$LOG"
exists "記下這次量過的時間" "$AGM_DIR/disk-gc.go-cache.stamp"
teardown

setup
mk_go_cache "$GOC"; fill "$GOC"
equals "刪完 2 天的仍超過 exit 0" "$(CAP_MB=1 run_go)" "0"
gone   "仍超過：退到 1 天，36 小時沒用的刪掉" "$GOC/ab/day-a"
exists "1 天內用過的永遠不刪" "$GOC/ff/today-d"
teardown

setup
mk_go_cache "$GOC"
blob "$GOC/ff/today-a" 1500; hours_old 3 "$GOC/ff/today-a"
blob "$GOC/ff/today-d" 1500; hours_old 6 "$GOC/ff/today-d"
equals "全是今天用過的 exit 0" "$(CAP_MB=1 run_go)" "0"
exists "全是今天用過的：一個都不刪" "$GOC/ff/today-a"
check  "log 說明仍超過上限" "仍超過上限 1 MB" "$LOG"
teardown

setup
SANDBOX="$HOME/.cache/agents-manager/go-local/gocache"
mk_go_cache "$SANDBOX"; fill "$SANDBOX"
equals "沙箱快取 exit 0" "$(CAP_MB=2 run_go)" "0"
gone   "沙箱的 Go 快取也照同一條規則修剪" "$SANDBOX/00/week-a"
teardown

setup
mk_go_cache "$GOC"; fill "$GOC"
equals "第一次 exit 0" "$(CAP_MB=2 run_go)" "0"
blob "$GOC/00/week-b" 3000; hours_old 200 "$GOC/00/week-b"
equals "6 小時內再跑 exit 0" "$(CAP_MB=2 run_go)" "0"
exists "6 小時內不重量、不重刪（每小時 du 一次太貴）" "$GOC/00/week-b"
hours_old 7 "$AGM_DIR/disk-gc.go-cache.stamp"
equals "過了間隔 exit 0" "$(CAP_MB=2 run_go)" "0"
gone   "過了間隔才再修剪" "$GOC/00/week-b"
teardown

setup
mk_go_cache "$GOC"; fill "$GOC"
: > "$HOME/.cache/agents-manager/deploy-building"
equals "正式版建置中 exit 0" "$(CAP_MB=1 run_go)" "0"
exists "正式版建置中：不動 Go 快取" "$GOC/00/week-a"
check  "log 記下跳過" "Go 快取（正式版建置中）" "$LOG"
hours_old 2 "$HOME/.cache/agents-manager/deploy-building"
equals "建置標記過期 exit 0" "$(CAP_MB=1 run_go)" "0"
gone   "建置標記超過 30 分鐘：照常修剪" "$GOC/00/week-a"
teardown

setup
mk_go_cache "$GOC"; fill "$GOC"
equals "上限設 0 exit 0" "$(CAP_MB=0 run_go)" "0"
exists "DISK_GC_GO_CACHE_MB=0 關掉修剪" "$GOC/00/week-a"
teardown

setup
mk_go_cache "$ROOT/elsewhere"; fill "$ROOT/elsewhere"
ln -s "$ROOT/elsewhere" "$GOC"
equals "快取目錄是 symlink exit 0" "$(CAP_MB=1 run_go)" "0"
exists "symlink 指到的目錄裡的東西沒被刪" "$ROOT/elsewhere/00/week-a"
check  "log 記下拒絕" "go-build（路徑不符預期或含 symlink）" "$LOG"
teardown

setup
mkdir -p "$GOC/00"; blob "$GOC/00/week-a" 2000; hours_old 200 "$GOC/00/week-a"
equals "不是 Go 快取 exit 0" "$(CAP_MB=1 run_go)" "0"
exists "沒有 Go 的 README：不當成 Go 快取，不刪" "$GOC/00/week-a"
check  "log 記下原因" "沒有 Go 快取的 README" "$LOG"
teardown

setup
mk_go_cache "$GOC"; fill "$GOC"
mkdir -p "$ROOT/outside"; blob "$ROOT/outside/keep" 10; hours_old 200 "$ROOT/outside/keep"
ln -s "$ROOT/outside" "$GOC/cd"
equals "shard 是 symlink exit 0" "$(CAP_MB=1 run_go)" "0"
exists "shard 目錄是 symlink：不跟過去刪" "$ROOT/outside/keep"
teardown

setup
OUT="$ROOT/outside-home-cache"; mk_go_cache "$OUT"; fill "$OUT"
equals "HOME 之外 exit 0" "$(DISK_GC_GO_CACHES="$OUT" CAP_MB=1 run_go)" "0"
exists "HOME 之外的路徑不碰" "$OUT/00/week-a"
teardown

setup
mkdir -p "$REPO/target/release" "$REPO/.claude/worktrees/wt1/target/release"
blob "$REPO/target/release/agents-managerd-go" 10; blob "$REPO/.claude/worktrees/wt1/target/release/agents-managerd-go" 10
hours_old 2000 "$REPO/target/release/agents-managerd-go" "$REPO/.claude/worktrees/wt1/target/release/agents-managerd-go" "$REPO/.claude/worktrees/wt1/target"
equals "exit 0" "$(run)" "0"
exists "主樹的 target/ 不再由 disk-gc 管" "$REPO/target/release/agents-managerd-go"
exists "worktree 的 target/ 不再由 disk-gc 管（未登記的目錄整個不刪）" "$REPO/.claude/worktrees/wt1/target/release/agents-managerd-go"
teardown

setup
echo 90 > "$FIX/pct"
equals "90% exit 0" "$(run)" "0"
equals "90% 呼叫 ops-alert 一次" "$(grep -c 'ops-alert --source disk-gc --reason disk_low' "$FIX/agm.log")" "1"
check  "警報指向 Go 編譯快取，不再指向 remote-cargo" "先看 Go 編譯快取（.*go-build .*go-local/gocache）" "$FIX/agm.log"
check_no "警報不再提 remote-cargo" "remote-cargo" "$FIX/agm.log"
teardown
setup
echo 50 > "$FIX/pct"
equals "50% exit 0" "$(run)" "0"
equals "50% 不呼叫 agm" "$(wc -c < "$FIX/agm.log" | tr -d ' ')" "0"
teardown

echo "$PASS passed, $FAIL failed"
[ "$FAIL" -eq 0 ]
