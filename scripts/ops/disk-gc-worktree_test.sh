#!/bin/bash
set -u
HERE="$(cd "$(dirname "$0")" && pwd)"
. "$HERE/ops-test-guard.sh"
ops_test_guard
PASS=0
FAIL=0
. "$HERE/disk-gc-testlib.sh"

if [ ! -r /proc/self/cwd ] && [ ! -L /proc/self/cwd ]; then
  echo "skip - 此環境沒有 /proc：worktree 清理案例略過"
  echo "$PASS passed, $FAIL failed"
  exit 0
fi

setup
mkdir -p "$HOME/.config/agents-manager"
printf 'preserved\n' > "$HOME/.config/agents-manager/agents-manager.sqlite3.failed-abcd1234-20260101-000000"
printf 'wal\n' > "$HOME/.config/agents-manager/agents-manager.sqlite3.failed-abcd1234-20260101-000000-wal"
touch -d '90 days ago' "$HOME/.config/agents-manager/agents-manager.sqlite3.failed-abcd1234-20260101-000000" "$HOME/.config/agents-manager/agents-manager.sqlite3.failed-abcd1234-20260101-000000-wal"
equals "GC 跑完 exit 0" "$(run)" "0"
exists "換版失敗另存的 DB 不被 GC 刪（歸 swap prune 管）" "$HOME/.config/agents-manager/agents-manager.sqlite3.failed-abcd1234-20260101-000000"
exists "另存 DB 的 WAL 不被 GC 刪" "$HOME/.config/agents-manager/agents-manager.sqlite3.failed-abcd1234-20260101-000000-wal"
teardown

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
mk_wt touched1; age_wt "$REPO/.claude/worktrees/touched1"
cat > "$BIN/gh-touch" <<STUB
#!/bin/bash
case "\$*" in
  *issue\ list*) echo 42 ;;
  *issue\ view*) printf '<!-- agm:issue-claim {"worktree":".claude/worktrees/touched1"} -->\n<!-- agm:issue-progress {"bot":"b"} -->\n' ;;
esac
STUB
chmod 755 "$BIN/gh-touch"
equals "exit 0" "$(PATH="$BIN:${AM_CANARY_DIR:+$AM_CANARY_DIR:}/usr/bin:/bin" AGM_REPO="$REPO" DF_BIN="$BIN/df" AGM_BIN="$BIN/agm" DISK_GC_GH_BIN="$BIN/gh-touch" DISK_GC_LOG="$LOG" bash "$AGM_DIR/bin/disk-gc.sh" >/dev/null 2>&1; echo $?)" "0"
exists "touch 之後 claim 的 worktree 仍不刪" "$REPO/.claude/worktrees/touched1"
check  "touch 之後 log 記下 claim" "open issue claim" "$LOG"
teardown

setup
mk_wt many31; age_wt "$REPO/.claude/worktrees/many31"
cat > "$BIN/gh-many" <<STUB
#!/bin/bash
limit=30
prev=
for a in "\$@"; do [ "\$prev" = --limit ] && limit=\$a; prev=\$a; done
case "\$*" in
  *issue\ list*) seq 1 31 | head -n "\$limit" ;;
  *issue\ view\ 31\ *) printf '<!-- agm:issue-claim {"worktree":".claude/worktrees/many31"} -->\n' ;;
esac
STUB
chmod 755 "$BIN/gh-many"
equals "exit 0" "$(PATH="$BIN:${AM_CANARY_DIR:+$AM_CANARY_DIR:}/usr/bin:/bin" AGM_REPO="$REPO" DF_BIN="$BIN/df" AGM_BIN="$BIN/agm" DISK_GC_GH_BIN="$BIN/gh-many" DISK_GC_LOG="$LOG" bash "$AGM_DIR/bin/disk-gc.sh" >/dev/null 2>&1; echo $?)" "0"
exists "第 31 張 wip 票的 claim worktree 不刪" "$REPO/.claude/worktrees/many31"
teardown

setup
mk_wt outside1; age_wt "$REPO/.claude/worktrees/outside1"
mk_wt holder1; age_wt "$REPO/.claude/worktrees/holder1"
mk_wt free1; age_wt "$REPO/.claude/worktrees/free1"
cat > "$BIN/gh-repo" <<STUB
#!/bin/bash
git rev-parse --git-dir >/dev/null 2>&1 || exit 1
case "\$*" in
  *issue\ list*) echo 42 ;;
  *issue\ view*) printf '<!-- agm:issue-claim {"worktree":".claude/worktrees/holder1"} -->\n<!-- agm:issue-claim {"worktree":".claude/worktrees/outside1"} -->\n' ;;
esac
STUB
chmod 755 "$BIN/gh-repo"
equals "exit 0" "$(cd "$HOME" && PATH="$BIN:${AM_CANARY_DIR:+$AM_CANARY_DIR:}/usr/bin:/bin" AGM_REPO="$REPO" DF_BIN="$BIN/df" AGM_BIN="$BIN/agm" DISK_GC_GH_BIN="$BIN/gh-repo" DISK_GC_LOG="$LOG" bash "$AGM_DIR/bin/disk-gc.sh" >/dev/null 2>&1; echo $?)" "0"
exists "從 repo 外啟動：先認領者的 worktree 不刪" "$REPO/.claude/worktrees/holder1"
exists "從 repo 外啟動：後認領者的 worktree 不刪" "$REPO/.claude/worktrees/outside1"
gone   "從 repo 外啟動：沒認領的 worktree 照刪" "$REPO/.claude/worktrees/free1"
teardown

setup
mk_wt winner1; age_wt "$REPO/.claude/worktrees/winner1"
cat > "$BIN/gh-race" <<STUB
#!/bin/bash
case "\$*" in
  *issue\ list*) echo 42 ;;
  *issue\ view*) printf '<!-- agm:issue-claim {"bot":"a","worktree":".claude/worktrees/winner1"} -->\n<!-- agm:issue-claim {"bot":"b","worktree":".claude/worktrees/loser1"} -->\n<!-- agm:issue-release {"bot":"b"} -->\n' ;;
esac
STUB
chmod 755 "$BIN/gh-race"
equals "exit 0" "$(PATH="$BIN:${AM_CANARY_DIR:+$AM_CANARY_DIR:}/usr/bin:/bin" AGM_REPO="$REPO" DF_BIN="$BIN/df" AGM_BIN="$BIN/agm" DISK_GC_GH_BIN="$BIN/gh-race" DISK_GC_LOG="$LOG" bash "$AGM_DIR/bin/disk-gc.sh" >/dev/null 2>&1; echo $?)" "0"
exists "輸掉認領競賽的 release 不解除持有者的保護" "$REPO/.claude/worktrees/winner1"
check  "release 之後 log 記下 claim" "open issue claim" "$LOG"
teardown

for failing in list view; do
  setup
  mk_wt ghfail; age_wt "$REPO/.claude/worktrees/ghfail"
  cat > "$BIN/gh-fail" <<STUB
#!/bin/bash
case "\$*" in
  *issue\ $failing*) exit 1 ;;
  *issue\ list*) echo 42 ;;
esac
STUB
  chmod 755 "$BIN/gh-fail"
  equals "exit 0" "$(PATH="$BIN:${AM_CANARY_DIR:+$AM_CANARY_DIR:}/usr/bin:/bin" AGM_REPO="$REPO" DF_BIN="$BIN/df" AGM_BIN="$BIN/agm" DISK_GC_GH_BIN="$BIN/gh-fail" DISK_GC_LOG="$LOG" bash "$AGM_DIR/bin/disk-gc.sh" >/dev/null 2>&1; echo $?)" "0"
  exists "gh issue $failing 失敗時不刪 worktree" "$REPO/.claude/worktrees/ghfail"
  check  "log 記下 claim 查詢失敗" "claim 查詢失敗" "$LOG"
  teardown
done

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
