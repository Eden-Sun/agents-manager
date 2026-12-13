#!/bin/bash
set -u

DIR="$(cd "$(dirname "$0")/.." && pwd)"
LOG="${DISK_GC_LOG:-$DIR/disk-gc.log}"
AGM_REPO="${AGM_REPO:-$HOME/project/agents-manager}"
AGM="${AGM_BIN:-$DIR/bin/agm}"
DF="${DF_BIN:-df}"
GIT="${DISK_GC_GIT:-git}"
CI_ROOT="${AGM_CI_ROOT:-$HOME/.cache/agents-manager/ci}"
REMOTE_DAYS="${DISK_GC_REMOTE_CARGO_DAYS:-7}"
INC_DAYS="${DISK_GC_INCREMENTAL_DAYS:-2}"
POOL_HOURS="${DISK_GC_POOL_INCREMENTAL_HOURS:-6}"
TARGET_DAYS="${DISK_GC_TARGET_DAYS:-7}"
ALERT_PCT="${DISK_GC_ALERT_PCT:-85}"
ALERT_FREE_GB="${DISK_GC_ALERT_FREE_GB:-20}"
DEPLOY="${AGM_DEPLOY_CHECKOUT:-$HOME/.cache/agents-manager/deploy-checkout}"
KICK_DIR="${DISK_GC_KICK_DIR:-$DIR}"
CI_CAP_MB="${DISK_GC_CI_TARGET_MB:-25600}"
DEPLOY_CAP_MB="${DISK_GC_DEPLOY_TARGET_MB:-15360}"
for v in REMOTE_DAYS INC_DAYS TARGET_DAYS POOL_HOURS ALERT_PCT ALERT_FREE_GB CI_CAP_MB DEPLOY_CAP_MB; do
  case "${!v}" in ''|*[!0-9]*) echo "disk-gc: ${v} 不是數字（${!v}）" >&2; exit 2 ;; esac
done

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
remove() {
  local kb
  [ ! -L "$1" ] && [ -e "$1" ] || return 1
  kb=$(kb_of "$1"); kb=${kb:-0}
  rm -rf -- "$1" || return 1
  FREED_KB=$((FREED_KB + kb))
}

if [ "$PROC_OK" != 1 ]; then
  log "讀不到 /proc，無法確認有沒有行程在用，這輪不刪任何東西"
  skip "沒有 /proc"
else
  RC="$HOME/.cache/agents-manager/remote-cargo"
  has_daemon() {
    local file
    for file in "$1"/release/agents-managerd{,-go}{,.bak*,.prev*}; do
      if [ -e "$file" ] || [ -L "$file" ]; then return 0; fi
    done
    return 1
  }

  if [ -e "$RC" ] || [ -L "$RC" ]; then
    if safe_dir "$RC" && cd "$RC" 2>/dev/null; then
      while IFS= read -r -d '' d; do
        name="${d#./}"
        if under "$CWDS" "$(phys "$RC/$name")" || under "$FDS" "$(phys "$RC/$name")"; then skip "remote-cargo/${name}（有行程在用）"; continue; fi
        protected=0
        for target in "$d"/target "$d"/shared*/target; do
          if has_daemon "$target"; then protected=1; break; fi
        done
        if [ "$protected" = 1 ]; then skip "remote-cargo/$name (daemon)"; continue; fi
        remove "./$name" || skip "remote-cargo/${name}（刪除失敗）"
      done < <(find . -mindepth 1 -maxdepth 1 -type d -mmin +$((REMOTE_DAYS * 1440)) -print0 2>/dev/null)
    else
      skip "remote-cargo（路徑不符預期或含 symlink，整步放棄）"
    fi
  fi

  if [ -d "$RC" ] && [ ! -L "$RC" ] && safe_dir "$RC" && cd "$RC" 2>/dev/null; then
    for h in ./*/; do
      h="${h%/}"; [ -d "$h" ] && [ ! -L "$h" ] || continue
      for s in "$h"/shared*; do
        [ -e "$s" ] || [ -L "$s" ] || continue
        if [ -L "$s" ] || ! safe_dir "$RC/${s#./}"; then skip "remote-cargo/${s#./}（路徑不符預期或含 symlink）"; continue; fi
        [ -d "$s" ] || continue
        for pr in "$s"/target/*; do
          [ -d "$pr" ] && [ ! -L "$pr" ] || continue
          inc="$pr/incremental"
          [ -d "$inc" ] && [ ! -L "$inc" ] || continue
          while IFS= read -r -d '' x; do
            name="${x#./}"
            if under "$CWDS" "$(phys "$RC/$name")" || under "$FDS" "$(phys "$RC/$name")"; then skip "remote-cargo/${name}（有行程在用）"; continue; fi
            recent=$(find "$x" -mmin -$((POOL_HOURS * 60)) -print -quit 2>/dev/null); rc=$?
            if [ -n "$recent" ] || [ "$rc" -ne 0 ]; then continue; fi
            remove "$x" || skip "remote-cargo/${name}（刪除失敗）"
          done < <(find "$inc" -mindepth 1 -maxdepth 1 -type d -print0 2>/dev/null)
        done
      done
    done
  fi

  gc_tree() {
    local tree="$1" kind="$2" prof inc profname
    [ -e "$tree/target" ] || return 0
    if ! safe_dir "$tree" || ! safe_dir "$tree/target"; then skip "${tree}（路徑不符預期或含 symlink）"; return 0; fi
    if [ "$kind" = worktree ] && under "$CWDS" "$(phys "$tree")"; then skip "${tree}（有行程的 cwd 在底下）"; return 0; fi
    if under "$FDS" "$(phys "$tree/target")"; then skip "${tree}（target/ 底下有行程開著檔）"; return 0; fi
    cd "$tree/target" || return 0
    [ "$(pwd -P)" = "$HOME_REAL${tree#"$HOME"}/target" ] || { skip "${tree}（實際位置不符）"; return 0; }
    if [ "$kind" = worktree ]; then
      local have=0 recent=0 unreadable=0 fp out rc
      for fp in ./*/.fingerprint; do
        [ -d "$fp" ] && [ ! -L "$fp" ] || continue
        have=1
        out=$(find "$fp" -maxdepth 2 -mmin -$((TARGET_DAYS * 1440)) -print -quit 2>/dev/null); rc=$?
        if [ -n "$out" ]; then recent=1
        elif [ "$rc" -ne 0 ]; then unreadable=1
        fi
      done
      if [ "$unreadable" = 1 ]; then
        skip "${tree}/target（.fingerprint 讀不完，不能證明久沒用，整棵保留）"
      elif [ "$have" = 1 ] && [ "$recent" = 0 ]; then
        cd "$tree" || return 0
        has_daemon ./target && { skip "$tree/target (daemon)"; return 0; }
        remove ./target || skip "${tree}/target（刪除失敗）"
        return 0
      fi
    fi
    for prof in ./*/; do
      profname="${prof%/}"
      [ -d "$profname" ] && [ ! -L "$profname" ] || continue
      inc="$profname/incremental"
      [ -d "$inc" ] && [ ! -L "$inc" ] || continue
      while IFS= read -r -d '' x; do
        remove "$x" || skip "${tree}/target/${x#./}（刪除失敗）"
      done < <(find "$inc" -mindepth 1 -maxdepth 1 -type d -mmin +$((INC_DAYS * 1440)) -print0 2>/dev/null)
    done
  }

  if safe_dir "$AGM_REPO"; then
    gc_tree "${AGM_REPO%/}" main
    GT_DONE=""
    if WTS=$("$GIT" -C "$AGM_REPO" worktree list --porcelain 2>/dev/null); then
      while IFS= read -r line; do
        case "$line" in "worktree "*) ;; *) continue ;; esac
        w="${line#worktree }"
        [ "$w" = "${AGM_REPO%/}" ] && continue
        GT_DONE="${GT_DONE}${w}
"
        gc_tree "$w" worktree
      done <<EOF_WTS
$WTS
EOF_WTS
    else
      skip "git worktree list 失敗，只掃 .claude/worktrees"
    fi
    WT="${AGM_REPO%/}/.claude/worktrees"
    if [ -e "$WT" ] || [ -L "$WT" ]; then
      if safe_dir "$WT"; then
        for w in "$WT"/*; do
          [ -d "$w" ] && [ ! -L "$w" ] || continue
          printf '%s\n' "$GT_DONE" | grep -qxF "$w" && continue
          gc_tree "$w" worktree
        done
      else
        skip "${WT}（路徑不符預期或含 symlink）"
      fi
    fi
  else
    skip "${AGM_REPO}（路徑不符預期，整步放棄）"
  fi
  CI_REPO="${CI_ROOT}/repo"
  if [ -e "$CI_REPO" ] || [ -L "$CI_REPO" ]; then
    gc_tree "$CI_REPO" main
  fi

  over_cap() {
    local kb
    [ "$2" -gt 0 ] && [ -d "$1/target" ] && [ ! -L "$1/target" ] || return 1
    kb=$(kb_of "$1/target"); [ "${kb:-0}" -gt $(($2 * 1024)) ]
  }
  cap_tree() {
    local tree="$1" cap_mb="$2" t="$1/target" kb0 kb1 why inc
    if ! safe_dir "$tree" || ! safe_dir "$t"; then skip "${t}（路徑不符預期或含 symlink）"; return 0; fi
    if under "$CWDS" "$(phys "$t")" || under "$FDS" "$(phys "$t")"; then skip "${t}（有行程在用）"; return 0; fi
    kb0=$(kb_of "$t"); kb0=${kb0:-0}
    [ "$kb0" -gt $((cap_mb * 1024)) ] || return 0
    for inc in "$t"/*/incremental "$t"/*/*/incremental; do
      [ -d "$inc" ] && [ ! -L "$inc" ] || continue
      remove "$inc" || skip "${inc}（刪除失敗）"
    done
    why="超過上限 ${cap_mb} MB：刪 incremental"
    kb1=$(kb_of "$t"); kb1=${kb1:-0}
    if [ "$kb1" -gt $((cap_mb * 1024)) ]; then
      has_daemon "$t" && { skip "$t (daemon)"; return 0; }
      if remove "$t"; then why="${why}；仍超過：刪整個 target"; kb1=0; else skip "${t}（刪除失敗）"; fi
    fi
    log "修剪 ${t}：$((kb0 / 1024)) MB → $((kb1 / 1024)) MB（${why}）"
  }
  if over_cap "$CI_REPO" "$CI_CAP_MB"; then
    if [ ! -L "${CI_ROOT}/lock" ] && exec 7>>"${CI_ROOT}/lock" && flock -n 7; then
      date +%s > "${CI_ROOT}/running-since" 2>/dev/null
      cap_tree "$CI_REPO" "$CI_CAP_MB"
      exec 7>&-
    else
      exec 7>&- 2>/dev/null
      skip "${CI_REPO}/target（ubuntu-ci 正在跑，拿不到 ${CI_ROOT}/lock）"
    fi
  fi
  if over_cap "$DEPLOY" "$DEPLOY_CAP_MB"; then
    KLOCK="$KICK_DIR/daemon-update.lock"
    if [ -d "$KICK_DIR" ] && [ ! -L "$KLOCK.guard" ] && exec 8>>"$KLOCK.guard" && flock -n 8; then
      if mkdir "$KLOCK" 2>/dev/null; then
        echo "$$ $(date +%s)" > "$KLOCK/owner"
        cap_tree "$DEPLOY" "$DEPLOY_CAP_MB"
        rm -rf "$KLOCK"
      else
        skip "${DEPLOY}/target（部署正在建置，${KLOCK} 存在）"
      fi
      exec 8>&-
    else
      exec 8>&- 2>/dev/null
      skip "${DEPLOY}/target（部署正在建置，拿不到 ${KLOCK}.guard）"
    fi
  fi
  cd / || true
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
  GH_BIN="${DISK_GC_GH_BIN:-gh}"
  if command -v "$GH_BIN" >/dev/null 2>&1; then
    claim_nums=$(wt_run_bounded 20 "$GH_BIN" issue list --label wip --state open --json number --jq '.[].number' 2>/dev/null || true)
    for claim_n in $claim_nums; do
      claim_body=$(wt_run_bounded 20 "$GH_BIN" issue view "$claim_n" --json comments --jq '[.comments[].body] | join("\n")' 2>/dev/null || true)
      [ -n "$claim_body" ] || continue
      claim_last=$(printf '%s\n' "$claim_body" | grep 'agm:issue-' | tail -n 1 || true)
      case "$claim_last" in *agm:issue-release*) continue ;; *agm:issue-claim*|*agm:issue-progress*) ;; *) continue ;; esac
      claim_wt=$(printf '%s' "$claim_last" | grep -o '"worktree"[[:space:]]*:[[:space:]]*"[^"]*"' | head -n 1 | sed 's/.*"worktree"[[:space:]]*:[[:space:]]*"//; s/"$//')
      [ -n "$claim_wt" ] && CLAIM_WTS="${CLAIM_WTS}$(basename "$claim_wt")
"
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
    detail="${HOME} 所在磁碟使用率 ${pct}%、剩 ${free_gb} GB（門檻 ${ALERT_PCT}%／${ALERT_FREE_GB} GB）；這輪釋放 ${freed_mb} MB。到 agm-host 查 ~/.cache/agents-manager/remote-cargo 與各 worktree 的 target/"
    log "ALERT disk_low：$detail"
    if [ -x "$AGM" ] || command -v "$AGM" >/dev/null 2>&1; then
      "$AGM" --compact ops-alert --source disk-gc --reason disk_low --detail "$detail" >> "$LOG" 2>&1 || log "推 ops-alert 失敗，只留在這份 log"
    else
      log "找不到 agm（${AGM}），只留在這份 log"
    fi
  fi
fi
exit 0
