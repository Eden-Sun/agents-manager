#!/bin/bash
set -u
HERE="$(cd "$(dirname "$0")" && pwd)"
. "$HERE/ops-test-guard.sh"
ops_test_guard
PASS=0
FAIL=0
. "$HERE/disk-gc-testlib.sh"

if [ ! -r /proc/self/cwd ] && [ ! -L /proc/self/cwd ]; then
  echo "skip - 此環境沒有 /proc：worktree 清理與容量上限案例略過"
  echo "$PASS passed, $FAIL failed"
  exit 0
fi

if command -v flock >/dev/null 2>&1 && { [ -r /proc/self/cwd ] || [ -L /proc/self/cwd ]; }; then
blob() { mkdir -p "${1%/*}"; head -c $(($2 * 1024)) /dev/zero > "$1"; }
run_cap() { PATH="$BIN:${AM_CANARY_DIR:+$AM_CANARY_DIR:}/usr/bin:/bin" AGM_REPO="$REPO" DF_BIN="$BIN/df" AGM_BIN="$BIN/agm" DISK_GC_GH_BIN="$BIN/gh-none" DISK_GC_LOG="$LOG" DISK_GC_CI_TARGET_MB=1 DISK_GC_DEPLOY_TARGET_MB=1 bash "$AGM_DIR/bin/disk-gc.sh" >/dev/null 2>&1; echo $?; }
hold_lock() { ( exec flock "$1" sleep 30 ) >/dev/null 2>&1 & SLEEPERS="$SLEEPERS $!"; for _ in $(seq 1 2000); do flock -n "$1" true 2>/dev/null || return 0; done; }

setup
CIT="$HOME/.cache/agents-manager/ci/repo/target"
DT="$HOME/.cache/agents-manager/deploy-checkout/target"
WT="$REPO/.claude/worktrees/release/target"
RT="$RC/archive/shared/target"
blob "$CIT/release/agents-managerd" 1500
blob "$DT/release/agents-managerd-go" 1500
blob "$WT/release/agents-managerd.bak-old" 1
blob "$RT/release/agents-managerd-go.prev-old" 1
mkdir -p "$WT/debug/.fingerprint"
old "$WT/debug/.fingerprint" "$RC/archive"
equals "daemon retention" "$(run_cap)" "0"
exists "CI Rust" "$CIT/release/agents-managerd"
exists "deploy Go" "$DT/release/agents-managerd-go"
exists "worktree backup" "$WT/release/agents-managerd.bak-old"
exists "pool previous" "$RT/release/agents-managerd-go.prev-old"
teardown

setup
CIT="$HOME/.cache/agents-manager/ci/repo/target"
blob "$CIT/debug/deps/a" 400; blob "$CIT/debug/incremental/c/x" 1200; blob "$CIT/x86_64-unknown-linux-gnu/release/incremental/c/y" 100
equals "CI 超過上限 exit 0" "$(run_cap)" "0"
exists "CI 超過上限：先刪 incremental，deps 留著" "$CIT/debug/deps/a"
gone   "CI 超過上限：debug/incremental 刪掉" "$CIT/debug/incremental"
gone   "CI 超過上限：triple 底下的 incremental 也刪" "$CIT/x86_64-unknown-linux-gnu/release/incremental"
check  "CI 修剪記一行 log" "修剪 .*ci/repo/target：.*刪 incremental" "$LOG"
blob "$CIT/debug/deps/b" 1200
equals "CI 仍超過 exit 0" "$(run_cap)" "0"
gone   "CI 刪完 incremental 仍超過：整個 target 刪掉" "$CIT"
check  "CI 刪整個 target 記 log" "仍超過：刪整個 target" "$LOG"
teardown

setup
CIT="$HOME/.cache/agents-manager/ci/repo/target"
blob "$CIT/debug/deps/a" 1500; blob "$CIT/debug/incremental/c/x" 1200
hold_lock "$HOME/.cache/agents-manager/ci/lock"
equals "CI 鎖被持有 exit 0" "$(run_cap)" "0"
exists "CI 鎖被持有：一個檔都不碰" "$CIT/debug/incremental/c/x"
check  "CI 鎖被持有：log 記下跳過" "ubuntu-ci 正在跑" "$LOG"
teardown

setup
DT="$HOME/.cache/agents-manager/deploy-checkout/target"
blob "$DT/release/deps/a" 400; blob "$DT/release/incremental/c/x" 1200
equals "部署超過上限 exit 0" "$(run_cap)" "0"
exists "部署超過上限：deps 留著" "$DT/release/deps/a"
gone   "部署超過上限：incremental 刪掉" "$DT/release/incremental"
gone   "部署修剪完放掉部署鎖" "$AGM_DIR/daemon-update.lock"
check  "部署修剪記一行 log" "修剪 .*deploy-checkout/target" "$LOG"
teardown

setup
DT="$HOME/.cache/agents-manager/deploy-checkout/target"
blob "$DT/release/deps/a" 1500; blob "$DT/release/incremental/c/x" 1200
hold_lock "$AGM_DIR/daemon-update.lock.guard"
equals "部署 guard 被持有 exit 0" "$(run_cap)" "0"
exists "部署 guard 被持有：不碰" "$DT/release/incremental/c/x"
teardown

setup
DT="$HOME/.cache/agents-manager/deploy-checkout/target"
blob "$DT/release/deps/a" 1500; blob "$DT/release/incremental/c/x" 1200
mkdir -p "$AGM_DIR/daemon-update.lock"; echo "1 0" > "$AGM_DIR/daemon-update.lock/owner"
equals "部署鎖目錄存在 exit 0" "$(run_cap)" "0"
exists "部署鎖目錄存在：不碰" "$DT/release/incremental/c/x"
exists "部署鎖目錄存在：別人的鎖不刪" "$AGM_DIR/daemon-update.lock/owner"
check  "部署鎖目錄存在：log 記下跳過" "部署正在建置" "$LOG"
teardown

setup
DT="$HOME/.cache/agents-manager/deploy-checkout/target"
blob "$DT/release/incremental/c/x" 500
equals "部署未超過 exit 0" "$(run_cap)" "0"
exists "部署未超過上限：不動" "$DT/release/incremental/c/x"
teardown

setup
mkdir -p "$HOME/.config/agents-manager"
printf 'preserved\n' > "$HOME/.config/agents-manager/agents-manager.sqlite3.failed-abcd1234-20260101-000000"
printf 'wal\n' > "$HOME/.config/agents-manager/agents-manager.sqlite3.failed-abcd1234-20260101-000000-wal"
touch -d '90 days ago' "$HOME/.config/agents-manager/agents-manager.sqlite3.failed-abcd1234-20260101-000000" "$HOME/.config/agents-manager/agents-manager.sqlite3.failed-abcd1234-20260101-000000-wal"
equals "GC 跑完 exit 0" "$(run_cap)" "0"
exists "換版失敗另存的 DB 不被 GC 刪（歸 swap prune 管）" "$HOME/.config/agents-manager/agents-manager.sqlite3.failed-abcd1234-20260101-000000"
exists "另存 DB 的 WAL 不被 GC 刪" "$HOME/.config/agents-manager/agents-manager.sqlite3.failed-abcd1234-20260101-000000-wal"
teardown
fi

age_wt() {
  local gd
  gd=$(git -C "$1" rev-parse --absolute-git-dir)
  old "$1" "$gd/HEAD" "$gd/logs/HEAD"
  [ -f "$gd/index" ] && old "$gd/index"
}
mk_wt() { git -C "$REPO" worktree add -q "$REPO/.claude/worktrees/$1" -b "$1"; }

setup
mk_wt old1; age_wt "$REPO/.claude/worktrees/old1"
equals "worktree 自動清理 exit 0" "$(run)" "0"
gone   "乾淨已合入夠舊的 worktree 被刪" "$REPO/.claude/worktrees/old1"
check  "log 記下刪除" "worktree 已刪" "$LOG"
if git -C "$REPO" worktree list --porcelain | grep -qxF "worktree $REPO/.claude/worktrees/old1"; then echo "FAIL - 刪掉的 worktree 還登記在 list 上"; FAIL=$((FAIL + 1)); else echo "ok   - worktree list 已無該路徑"; PASS=$((PASS + 1)); fi
teardown

setup
mk_wt old2; age_wt "$REPO/.claude/worktrees/old2"
PATH="$BIN:${AM_CANARY_DIR:+$AM_CANARY_DIR:}/usr/bin:/bin" DF_BIN="$BIN/df" AGM_BIN="$BIN/agm" DISK_GC_GH_BIN="$BIN/gh-none" DISK_GC_LOG="$LOG" bash "$AGM_DIR/bin/disk-gc.sh" >/dev/null 2>&1
gone   "沒設 AGM_REPO 時用預設值（AGM_REPO）也刪" "$REPO/.claude/worktrees/old2"
teardown

setup
mk_wt busy1; age_wt "$REPO/.claude/worktrees/busy1"
( cd "$REPO/.claude/worktrees/busy1" && exec sleep 30 ) >/dev/null 2>&1 & SLEEPERS="$SLEEPERS $!"
sleep 0.5
equals "exit 0" "$(run)" "0"
exists "有行程 cwd 在底下的 worktree 不刪" "$REPO/.claude/worktrees/busy1"
check  "log 記下行程原因" "有行程 cwd" "$LOG"
teardown

setup
mk_wt lock1; git -C "$REPO" worktree lock "$REPO/.claude/worktrees/lock1"; age_wt "$REPO/.claude/worktrees/lock1"
equals "exit 0" "$(run)" "0"
exists "locked 的 worktree 不刪" "$REPO/.claude/worktrees/lock1"
check  "log 記下 locked" "（locked）" "$LOG"
teardown

setup
git -C "$REPO" worktree add -q "$HOME/project/realwt" -b realwt
age_wt "$HOME/project/realwt"
ln -s "$HOME/project/realwt" "$REPO/.claude/worktrees/linkwt"
equals "exit 0" "$(run)" "0"
exists "symlink 的 worktree 本身留著" "$REPO/.claude/worktrees/linkwt"
exists "symlink 指到的登記 worktree 不經 symlink 被刪" "$HOME/project/realwt"
check  "log 記下 symlink" "symlink 或不是目錄" "$LOG"
teardown

setup
mkdir -p "$REPO/.claude/worktrees/plain"; old "$REPO/.claude/worktrees/plain"
equals "exit 0" "$(run)" "0"
exists "未登記的目錄不刪（git 會拿主樹回答）" "$REPO/.claude/worktrees/plain"
check  "log 記下未登記" "未登記在 git worktree list" "$LOG"
teardown

setup
mk_wt claimed1; age_wt "$REPO/.claude/worktrees/claimed1"
cat > "$BIN/gh-claim" <<STUB
#!/bin/bash
case "\$*" in
  *issue\ list*) echo 42 ;;
  *issue\ view*) printf '<!-- agm:issue-claim {"worktree":".claude/worktrees/claimed1"} -->\n' ;;
esac
STUB
chmod 755 "$BIN/gh-claim"
equals "exit 0" "$(PATH="$BIN:${AM_CANARY_DIR:+$AM_CANARY_DIR:}/usr/bin:/bin" AGM_REPO="$REPO" DF_BIN="$BIN/df" AGM_BIN="$BIN/agm" DISK_GC_GH_BIN="$BIN/gh-claim" DISK_GC_LOG="$LOG" bash "$AGM_DIR/bin/disk-gc.sh" >/dev/null 2>&1; echo $?)" "0"
exists "有 open issue claim 的 worktree 不刪" "$REPO/.claude/worktrees/claimed1"
check  "log 記下 claim" "open issue claim" "$LOG"
teardown

setup
mk_wt young1
equals "exit 0" "$(run)" "0"
exists "剛建的 worktree 不刪" "$REPO/.claude/worktrees/young1"
check  "log 記下未滿門檻" "未滿 .* 秒無活動" "$LOG"
teardown

setup
mk_wt freshidx; age_wt "$REPO/.claude/worktrees/freshidx"
gd=$(git -C "$REPO/.claude/worktrees/freshidx" rev-parse --absolute-git-dir); touch "$gd/index"
equals "exit 0" "$(run)" "0"
exists "index 近期有活動的 worktree 不刪（不只看目錄 mtime）" "$REPO/.claude/worktrees/freshidx"
check  "log 記下未滿門檻" "未滿 .* 秒無活動" "$LOG"
teardown

setup
mk_wt detach1; git -C "$REPO/.claude/worktrees/detach1" checkout -q --detach HEAD
gd=$(git -C "$REPO/.claude/worktrees/detach1" rev-parse --absolute-git-dir)
old "$REPO/.claude/worktrees/detach1" "$gd/HEAD" "$gd/index"
equals "exit 0" "$(run)" "0"
exists "detached 且 reflog 近期有活動的 worktree 不刪" "$REPO/.claude/worktrees/detach1"
check  "log 記下 detached" "detached HEAD 且近期有活動" "$LOG"
teardown

setup
echo tracked > "$REPO/f.txt"; git -C "$REPO" add f.txt; git -C "$REPO" -c user.name=t -c user.email=t@t commit -qm add-f
git -C "$REPO" update-ref refs/remotes/origin/main HEAD
mk_wt dirty1; age_wt "$REPO/.claude/worktrees/dirty1"
echo change >> "$REPO/.claude/worktrees/dirty1/f.txt"; touch -d '30 days ago' "$REPO/.claude/worktrees/dirty1" 2>/dev/null || true
equals "exit 0" "$(run)" "0"
exists "不乾淨的 worktree 不刪" "$REPO/.claude/worktrees/dirty1"
check  "log 記下不乾淨" "工作樹不乾淨" "$LOG"
teardown

setup
mk_wt ignbad; age_wt "$REPO/.claude/worktrees/ignbad"
echo "notes.local" >> "$REPO/.git/info/exclude"
echo secret > "$REPO/.claude/worktrees/ignbad/notes.local"
equals "exit 0" "$(run)" "0"
exists "ignored 非重建型檔案在的 worktree 不刪" "$REPO/.claude/worktrees/ignbad"
check  "log 記下 ignored 檔名" "notes.local" "$LOG"
teardown

setup
mk_wt ignok
printf 'node_modules\ndist/\n' >> "$REPO/.git/info/exclude"
mkdir -p "$HOME/project/ignok-nm/node_modules/pkg" "$REPO/.claude/worktrees/ignok/dist"
echo x > "$HOME/project/ignok-nm/node_modules/pkg/index.js"; echo x > "$REPO/.claude/worktrees/ignok/dist/app.js"
ln -s "$HOME/project/ignok-nm/node_modules" "$REPO/.claude/worktrees/ignok/node_modules"
age_wt "$REPO/.claude/worktrees/ignok"
equals "exit 0" "$(run)" "0"
gone   "ignored 只有 node_modules/dist 的 worktree 照刪" "$REPO/.claude/worktrees/ignok"
teardown

setup
mk_wt unmerged1
echo new > "$REPO/.claude/worktrees/unmerged1/new.txt"
git -C "$REPO/.claude/worktrees/unmerged1" add new.txt; git -C "$REPO/.claude/worktrees/unmerged1" -c user.name=t -c user.email=t@t commit -qm work
age_wt "$REPO/.claude/worktrees/unmerged1"
equals "exit 0" "$(run)" "0"
exists "HEAD 未合入的 worktree 不刪" "$REPO/.claude/worktrees/unmerged1"
check  "log 記下未合入" "HEAD 未合入" "$LOG"
teardown

echo "$PASS passed, $FAIL failed"
[ "$FAIL" -eq 0 ]
