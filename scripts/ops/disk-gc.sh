#!/bin/bash
set -u

DIR="$(cd "$(dirname "$0")/.." && pwd)"
LOG="${DISK_GC_LOG:-$DIR/disk-gc.log}"
AGM_REPO="${AGM_REPO:-$HOME/project/agents-manager}"
AGM="${AGM_BIN:-$DIR/bin/agm}"
DF="${DF_BIN:-df}"
GIT="${DISK_GC_GIT:-git}"
ALERT_PCT="${DISK_GC_ALERT_PCT:-85}"
ALERT_FREE_GB="${DISK_GC_ALERT_FREE_GB:-20}"
GO_CACHE_MB="${DISK_GC_GO_CACHE_MB:-61440}"
GO_CACHE_DAYS="${DISK_GC_GO_CACHE_DAYS:-2}"
GO_CACHE_EVERY_MIN="${DISK_GC_GO_CACHE_EVERY_MIN:-360}"
for v in ALERT_PCT ALERT_FREE_GB GO_CACHE_MB GO_CACHE_DAYS GO_CACHE_EVERY_MIN; do
  case "${!v}" in ''|*[!0-9]*) echo "disk-gc: ${v} 不是數字（${!v}）" >&2; exit 2 ;; esac
done
case "$(uname -s)" in
  Darwin) GO_BUILD_CACHE="$HOME/Library/Caches/go-build" ;;
  *) GO_BUILD_CACHE="${XDG_CACHE_HOME:-$HOME/.cache}/go-build" ;;
esac
GO_CACHES="${DISK_GC_GO_CACHES:-$GO_BUILD_CACHE:$HOME/.cache/agents-manager/go-local/gocache}"
GO_CACHE_STAMP="$DIR/disk-gc.go-cache.stamp"
DEPLOY_BUILDING="${DISK_GC_DEPLOY_BUILDING:-$HOME/.cache/agents-manager/deploy-building}"

log() { echo "$(date '+%F %T') $*" >> "$LOG"; }

HOME_REAL=$(cd "$HOME" 2>/dev/null && pwd -P) || { log "拒絕：無法解析 HOME"; exit 1; }
case "$HOME" in /*) ;; *) log "拒絕：HOME 不是絕對路徑"; exit 1 ;; esac

FREED_KB=0
SKIPPED=""
skip() { SKIPPED="${SKIPPED}${SKIPPED:+；}$1"; }

safe_dir() {
  local p="${1%/}" rest cur comp
  case "$p" in *..*) return 1 ;; "$HOME"/*) ;; *) return 1 ;; esac
  rest="${p#"$HOME"/}"; cur="$HOME"
  while [ -n "$rest" ]; do
    comp="${rest%%/*}"
    [ -n "$comp" ] || return 1
    cur="$cur/$comp"
    [ ! -L "$cur" ] || return 1
    case "$rest" in */*) rest="${rest#*/}" ;; *) rest= ;; esac
  done
  [ -d "$p" ] || return 1
  [ "$(cd "$p" 2>/dev/null && pwd -P)" = "$HOME_REAL${p#"$HOME"}" ]
}

CWDS=$(mktemp "${TMPDIR:-/tmp}/disk-gc-cwd.XXXXXX") || exit 1
FDS=$(mktemp "${TMPDIR:-/tmp}/disk-gc-fd.XXXXXX") || exit 1
trap 'rm -f "$CWDS" "$FDS"' EXIT
if [ -r /proc/self/cwd ] || [ -L /proc/self/cwd ]; then
  for p in /proc/[0-9]*; do
    readlink "$p/cwd" 2>/dev/null
  done | grep '^/' > "$CWDS"
  for p in /proc/[0-9]*; do
    for f in "$p"/fd/*; do readlink "$f" 2>/dev/null; done
  done | grep '^/' > "$FDS"
  PROC_OK=1
else
  PROC_OK=0
fi
phys() { echo "$HOME_REAL${1#"$HOME"}"; }
under() {
  awk -v d="$2" '$0 == d || index($0, d "/") == 1 { f = 1; exit } END { exit !f }' "$1"
}
kb_of() { du -sk -- "$1" 2>/dev/null | awk '{print $1}'; }
trim_go_cache() {
  local c="${1%/}" cap_kb=$((GO_CACHE_MB * 1024)) kb0 kb1 days
  [ -e "$c" ] || [ -L "$c" ] || return 0
  if ! safe_dir "$c"; then skip "${c}（路徑不符預期或含 symlink）"; return 0; fi
  if ! grep -q 'Go build system' "$c/README" 2>/dev/null; then skip "${c}（沒有 Go 快取的 README，不當成 Go 快取）"; return 0; fi
  kb0=$(kb_of "$c"); kb0=${kb0:-0}
  [ "$kb0" -gt "$cap_kb" ] || return 0
  kb1=$kb0
  for days in "$GO_CACHE_DAYS" 1; do
    [ "$days" -ge 1 ] || continue
    find "$c"/[0-9a-f][0-9a-f] -mindepth 1 -maxdepth 1 -type f -mmin +$((days * 1440)) -delete 2>/dev/null
    kb1=$(kb_of "$c"); kb1=${kb1:-0}
    [ "$kb1" -gt "$cap_kb" ] || break
  done
  [ "$kb1" -lt "$kb0" ] && FREED_KB=$((FREED_KB + kb0 - kb1))
  log "修剪 Go 快取 ${c}：$((kb0 / 1024)) MB → $((kb1 / 1024)) MB（上限 ${GO_CACHE_MB} MB；只刪至少 1 天沒用到的項目）"
  [ "$kb1" -gt "$cap_kb" ] && skip "${c}（剩下的都是 1 天內用過的，仍超過上限 ${GO_CACHE_MB} MB）"
  return 0
}

if [ "$GO_CACHE_MB" -gt 0 ]; then
  if [ -n "$(find "$DEPLOY_BUILDING" -mmin -30 2>/dev/null)" ]; then
    skip "Go 快取（正式版建置中）"
  elif [ -z "$(find "$GO_CACHE_STAMP" -mmin -"$GO_CACHE_EVERY_MIN" 2>/dev/null)" ]; then
    : > "$GO_CACHE_STAMP" 2>/dev/null || true
    while IFS= read -r c; do
      [ -n "$c" ] && trim_go_cache "$c"
    done <<EOF_GO
$(printf '%s\n' "$GO_CACHES" | tr ':' '\n')
EOF_GO
  fi
fi

WT_AGE_SECS="${WORKTREE_GC_AGE_SECS:-86400}"
wt_run_bounded() {
  local limit="$1"; shift
  if command -v timeout >/dev/null 2>&1; then timeout "$limit" "$@"; else "$@"; fi
}
wt_stat_mtime() {
  local m
  m=$(stat -c %Y "$1" 2>/dev/null || stat -f %m "$1" 2>/dev/null || echo 0)
  case "$m" in ''|*[!0-9]*) echo 0 ;; *) echo "$m" ;; esac
}
if [ "$PROC_OK" != 1 ]; then
  log "worktree 自動清理跳過：讀不到 /proc，無法確認行程（整步放棄）"
elif case "$WT_AGE_SECS" in ''|*[!0-9]*) true ;; *) false ;; esac; then
  log "worktree 自動清理跳過：WORKTREE_GC_AGE_SECS 不是數字（${WT_AGE_SECS}）"
elif ! safe_dir "$AGM_REPO" || ! "$GIT" -C "$AGM_REPO" rev-parse --git-dir >/dev/null 2>&1; then
  log "worktree 自動清理跳過：${AGM_REPO} 路徑不符預期或不是 git checkout（整步放棄）"
elif ! "$GIT" -C "$AGM_REPO" rev-parse --verify origin/main >/dev/null 2>&1; then
  log "worktree 自動清理跳過：${AGM_REPO} 沒有 origin/main 可比對合入狀態（整步放棄）"
else
  WT_DIR="${AGM_REPO%/}/.claude/worktrees"
  WT_REGISTERED=$("$GIT" -C "$AGM_REPO" worktree list --porcelain 2>/dev/null | sed -n 's/^worktree //p')
  CLAIM_WTS=""
  CLAIM_UNKNOWN=0
  GH_BIN="${DISK_GC_GH_BIN:-gh}"
  if command -v "$GH_BIN" >/dev/null 2>&1; then
    claim_nums=$(cd "$AGM_REPO" && wt_run_bounded 20 "$GH_BIN" issue list --label wip --state open --limit 1000 --json number --jq '.[].number' 2>/dev/null) || { CLAIM_UNKNOWN=1; claim_nums=""; }
    for claim_n in $claim_nums; do
      claim_body=$(cd "$AGM_REPO" && wt_run_bounded 20 "$GH_BIN" issue view "$claim_n" --json comments --jq '[.comments[].body] | join("\n")' 2>/dev/null) || { CLAIM_UNKNOWN=1; continue; }
      [ -n "$claim_body" ] || continue
      claim_last=$(printf '%s\n' "$claim_body" | grep 'agm:issue-' | tail -n 1 || true)
      case "$claim_last" in *agm:issue-release*) continue ;; *agm:issue-claim*|*agm:issue-progress*) ;; *) continue ;; esac
      claim_wts=$(printf '%s\n' "$claim_body" | grep 'agm:issue-claim' | grep -o '"worktree"[[:space:]]*:[[:space:]]*"[^"]*"' | sed 's/.*"worktree"[[:space:]]*:[[:space:]]*"//; s/"$//')
      while IFS= read -r claim_wt; do
        [ -n "$claim_wt" ] && CLAIM_WTS="${CLAIM_WTS}$(basename "$claim_wt")
"
      done <<EOF_WT
$claim_wts
EOF_WT
    done
  fi
  now_ts=$(date +%s)
  wt_removed=0
  for wt in "$WT_DIR"/*; do
    [ -e "$wt" ] || [ -L "$wt" ] || continue
    if [ -L "$wt" ] || [ ! -d "$wt" ]; then log "worktree 跳過：${wt}（symlink 或不是目錄）"; continue; fi
    if ! safe_dir "$wt"; then log "worktree 跳過：${wt}（路徑不符預期或含 symlink）"; continue; fi
    if under "$CWDS" "$(phys "$wt")" || under "$FDS" "$(phys "$wt")"; then log "worktree 跳過：${wt}（有行程 cwd 或開著檔在底下）"; continue; fi
    printf '%s\n' "$WT_REGISTERED" | grep -qxF "$wt" || { log "worktree 跳過：${wt}（未登記在 git worktree list）"; continue; }
    gd=$("$GIT" -C "$wt" rev-parse --absolute-git-dir 2>/dev/null || true)
    [ -n "$gd" ] || { log "worktree 跳過：${wt}（gitdir 解析失敗）"; continue; }
    [ ! -e "$gd/locked" ] || { log "worktree 跳過：${wt}（locked）"; continue; }
    [ "$CLAIM_UNKNOWN" = 0 ] || { log "worktree 跳過：${wt}（claim 查詢失敗）"; continue; }
    if printf '%s\n' "$CLAIM_WTS" | grep -qxF "$(basename "$wt")"; then log "worktree 跳過：${wt}（有 open issue claim）"; continue; fi
    if ! wt_status=$("$GIT" --no-optional-locks -C "$wt" status --porcelain 2>/dev/null); then log "worktree 跳過：${wt}（git status 失敗）"; continue; fi
    [ -z "$wt_status" ] || { log "worktree 跳過：${wt}（工作樹不乾淨）"; continue; }
    wt_bad_ignored=""
    while IFS= read -r -d '' ig; do
      case "/$ig/" in */node_modules/*|*/dist/*|*/target/*|*/.cache/*|*/.next/*|*/__pycache__/*) continue ;; esac
      wt_bad_ignored="$ig"; break
    done < <("$GIT" -C "$wt" ls-files --others --ignored --exclude-standard -z 2>/dev/null)
    [ -z "$wt_bad_ignored" ] || { log "worktree 跳過：${wt}（ignored 檔 ${wt_bad_ignored} 不是已知可重建型）"; continue; }
    wt_head=$("$GIT" -C "$wt" rev-parse HEAD 2>/dev/null || true)
    [ -n "$wt_head" ] || { log "worktree 跳過：${wt}（讀不到 HEAD）"; continue; }
    "$GIT" -C "$AGM_REPO" merge-base --is-ancestor "$wt_head" origin/main >/dev/null 2>&1 || { log "worktree 跳過：${wt}（HEAD 未合入 origin/main）"; continue; }
    head_activity=0
    for f in "$gd/HEAD" "$gd/index" "$gd/logs/HEAD"; do
      m=$(wt_stat_mtime "$f")
      [ "$m" -gt "$head_activity" ] && head_activity=$m
    done
    activity=$head_activity
    m=$(wt_stat_mtime "$wt")
    [ "$m" -gt "$activity" ] && activity=$m
    if ! "$GIT" -C "$wt" symbolic-ref -q HEAD >/dev/null 2>&1 && [ $((now_ts - head_activity)) -lt "$WT_AGE_SECS" ]; then
      log "worktree 跳過：${wt}（detached HEAD 且近期有活動）"; continue
    fi
    if [ $((now_ts - activity)) -lt "$WT_AGE_SECS" ]; then
      log "worktree 跳過：${wt}（未滿 ${WT_AGE_SECS} 秒無活動，最近活動 ${activity}）"; continue
    fi
    kb=$(kb_of "$wt"); kb=${kb:-0}
    if "$GIT" -C "$AGM_REPO" worktree remove "$wt" >/dev/null 2>&1; then
      FREED_KB=$((FREED_KB + kb))
      wt_removed=$((wt_removed + 1))
      log "worktree 已刪：${wt}（${kb} KB，乾淨、已合入、登記中、無行程與 claim）"
    else
      log "worktree 跳過：${wt}（git worktree remove 失敗）"
    fi
  done
  if [ "$wt_removed" -gt 0 ]; then
    "$GIT" -C "$AGM_REPO" worktree prune >/dev/null 2>&1 || true
    log "清理已合入且乾淨的舊 worktree：${wt_removed} 個"
  fi
fi

freed_mb=$((FREED_KB / 1024))
log "釋放 ${freed_mb} MB${SKIPPED:+；跳過：$SKIPPED}"

cd / || true
line=$("$DF" -Pk "$HOME" 2>/dev/null | awk 'NR == 2')
if [ -n "$line" ]; then
  # shellcheck disable=SC2086
  set -- $line
  avail_kb="$4"; pct="${5%\%}"
  case "$avail_kb$pct" in *[!0-9]*|'') log "df 輸出看不懂：$line"; exit 0 ;; esac
  free_gb=$((avail_kb / 1048576))
  if [ "$pct" -ge "$ALERT_PCT" ] || [ "$free_gb" -lt "$ALERT_FREE_GB" ]; then
    detail="${HOME} 所在磁碟使用率 ${pct}%、剩 ${free_gb} GB（門檻 ${ALERT_PCT}%／${ALERT_FREE_GB} GB）；這輪釋放 ${freed_mb} MB。先看 Go 編譯快取（$(printf '%s' "$GO_CACHES" | tr ':' ' ')）與 .claude/worktrees 的大小"
    log "ALERT disk_low：$detail"
    if [ -x "$AGM" ] || command -v "$AGM" >/dev/null 2>&1; then
      "$AGM" --compact ops-alert --source disk-gc --reason disk_low --detail "$detail" >> "$LOG" 2>&1 || log "推 ops-alert 失敗，只留在這份 log"
    else
      log "找不到 agm（${AGM}），只留在這份 log"
    fi
  fi
fi
exit 0
