#!/bin/zsh
set -u
DIR="$(cd "$(dirname "$0")/.." && pwd)"
LOG="$DIR/outbox-gc.log"
MAX_AGE_MIN=${OUTBOX_MAX_AGE_MIN:-60}
CONFIG_FILE="$HOME/.config/agents-manager/config.toml"
config_data_dir() {
  [ -r "$CONFIG_FILE" ] || return 0
  awk '
    /^[[:space:]]*\[/ { sec = ($0 ~ /^[[:space:]]*\[server\][[:space:]]*(#.*)?$/) ? 1 : 0; next }
    sec && /^[[:space:]]*data_dir[[:space:]]*=/ {
      s = $0; sub(/^[^=]*=[[:space:]]*/, "", s)
      if (s ~ /^"/) { sub(/^"/, "", s); sub(/".*$/, "", s) }
      else if (s ~ /^\047/) { sub(/^\047/, "", s); sub(/\047.*$/, "", s) }
      else { sub(/[[:space:]]*#.*$/, "", s); sub(/[[:space:]]+$/, "", s) }
      print s; exit
    }' "$CONFIG_FILE" 2>/dev/null
}
config_expired_keep_days() {
  [ -r "$CONFIG_FILE" ] || return 0
  awk '
    /^[[:space:]]*\[/ { sec = ($0 ~ /^[[:space:]]*\[server\][[:space:]]*(#.*)?$/) ? 1 : 0; next }
    sec && /^[[:space:]]*outbox_expired_keep_days[[:space:]]*=/ {
      s = $0; sub(/^[^=]*=[[:space:]]*/, "", s)
      if (s ~ /^"/) { sub(/^"/, "", s); sub(/".*$/, "", s) }
      else if (s ~ /^\047/) { sub(/^\047/, "", s); sub(/\047.*$/, "", s) }
      else { sub(/[[:space:]]*#.*$/, "", s); sub(/[[:space:]]+$/, "", s) }
      print s; exit
    }' "$CONFIG_FILE" 2>/dev/null
}
DATA_DIR=$(config_data_dir)
if [ -n "$DATA_DIR" ]; then
  case "$DATA_DIR" in "~") DATA_DIR=$HOME ;; "~/"*) DATA_DIR="$HOME/${DATA_DIR#\~/}" ;; esac
  case "$DATA_DIR" in /*) ;; *) DATA_DIR="$HOME/.config/agents-manager/$DATA_DIR" ;; esac
elif [ -n "${AM_DATA_DIR:-}" ]; then
  DATA_DIR=$AM_DATA_DIR
  case "$DATA_DIR" in /*) ;; *) DATA_DIR="$PWD/$DATA_DIR" ;; esac
else
  DATA_DIR="$HOME/.config/agents-manager"
fi
while [ "$DATA_DIR" != "/" ] && [ "${DATA_DIR%/}" != "$DATA_DIR" ]; do DATA_DIR=${DATA_DIR%/}; done
OUTBOX="${AM_OUTBOX_ROOT:-$DATA_DIR/outbox}"
[ -d "$OUTBOX" ] || exit 0
reject_outbox() { echo "$(date '+%F %T') 拒絕：$1 $OUTBOX" >> "$LOG"; exit 1; }
case "$OUTBOX" in *..*) reject_outbox "OUTBOX 帶 .." ;; esac
while [ "$OUTBOX" != "/" ] && [ "${OUTBOX%/}" != "$OUTBOX" ]; do OUTBOX=${OUTBOX%/}; done
OUTBOX_BASE="$DATA_DIR/outbox"
case "$OUTBOX" in "$OUTBOX_BASE"|"$OUTBOX_BASE/"*) ;; *) reject_outbox "OUTBOX 不在預期路徑" ;; esac
for part in "$HOME/.config" "$HOME/.config/agents-manager" "$DATA_DIR" "$OUTBOX_BASE"; do
  [ ! -L "$part" ] || reject_outbox "OUTBOX 路徑含 symlink（${part}）"
done
remaining=${OUTBOX#"$OUTBOX_BASE"}
current="$OUTBOX_BASE"
while [ -n "$remaining" ]; do
  remaining=${remaining#/}
  component=${remaining%%/*}
  [ -n "$component" ] || break
  current="$current/$component"
  [ ! -L "$current" ] || reject_outbox "OUTBOX 路徑含 symlink（${current}）"
  case "$remaining" in */*) remaining=${remaining#*/} ;; *) remaining= ;; esac
done
DATA_REAL=$(cd "$DATA_DIR" 2>/dev/null && pwd -P) || reject_outbox "無法解析資料目錄"
EXPECTED_REAL="$DATA_REAL/outbox${OUTBOX#"$OUTBOX_BASE"}"
cd "$OUTBOX" 2>/dev/null || reject_outbox "無法進入 OUTBOX"
OUTBOX_REAL=$(pwd -P) || reject_outbox "無法解析 OUTBOX"
[ "$OUTBOX_REAL" = "$EXPECTED_REAL" ] || reject_outbox "OUTBOX 實際位置不符預期"
OUTBOX=.
EXPIRED_ABS="$DATA_DIR/outbox-expired"
if [ -e "$EXPIRED_ABS" ] || [ -L "$EXPIRED_ABS" ]; then
  [ ! -L "$EXPIRED_ABS" ] || reject_outbox "OUTBOX_EXPIRED 是 symlink"
  EXPIRED_REAL=$(cd "$EXPIRED_ABS" 2>/dev/null && pwd -P) || reject_outbox "無法解析 OUTBOX_EXPIRED"
  [ "$EXPIRED_REAL" = "$DATA_REAL/outbox-expired" ] || reject_outbox "OUTBOX_EXPIRED 實際位置不符預期"
fi
case "$MAX_AGE_MIN" in ''|*[!0-9]*) MAX_AGE_MIN=60 ;; esac
NOW=${OUTBOX_GC_NOW:-$(date +%s)}
CUTOFF=$((NOW - MAX_AGE_MIN * 60))
SHARE_KEEP_DAYS=${OUTBOX_SHARE_KEEP_DAYS:-14}
SHARE_CAP_BYTES=${OUTBOX_SHARE_CAP_BYTES:-524288000}
SHARE_CAP_FILES=${OUTBOX_SHARE_CAP_FILES:-1000}
case "$SHARE_KEEP_DAYS" in ''|*[!0-9]*) SHARE_KEEP_DAYS=14 ;; esac
case "$SHARE_CAP_BYTES" in ''|*[!0-9]*) SHARE_CAP_BYTES=524288000 ;; esac
case "$SHARE_CAP_FILES" in ''|*[!0-9]*) SHARE_CAP_FILES=1000 ;; esac
SHARE_CUTOFF=$((NOW - SHARE_KEEP_DAYS * 86400))
EXPIRED_KEEP_DAYS=${OUTBOX_EXPIRED_KEEP_DAYS:-$(config_expired_keep_days)}
case "$EXPIRED_KEEP_DAYS" in ''|*[!0-9]*) EXPIRED_KEEP_DAYS=7 ;; esac
[ "$EXPIRED_KEEP_DAYS" != "0" ] || EXPIRED_KEEP_DAYS=7
EXPIRED_CUTOFF=$((NOW - EXPIRED_KEEP_DAYS * 86400))
REF=$(mktemp "${TMPDIR:-/tmp}/outbox-gc-ref.XXXXXX") || exit 1
SHARE_REF=$(mktemp "${TMPDIR:-/tmp}/outbox-gc-share-ref.XXXXXX") || { rm -f "$REF"; exit 1; }
EXP_REF=$(mktemp "${TMPDIR:-/tmp}/outbox-gc-exp-ref.XXXXXX") || { rm -f "$REF" "$SHARE_REF"; exit 1; }
trap 'rm -f "$REF" "$SHARE_REF" "$EXP_REF"' EXIT
touch -t "$(date -r "$CUTOFF" +%Y%m%d%H%M.%S 2>/dev/null || date -d "@$CUTOFF" +%Y%m%d%H%M.%S)" "$REF" || exit 1
touch -t "$(date -r "$SHARE_CUTOFF" +%Y%m%d%H%M.%S 2>/dev/null || date -d "@$SHARE_CUTOFF" +%Y%m%d%H%M.%S)" "$SHARE_REF" || exit 1
touch -t "$(date -r "$EXPIRED_CUTOFF" +%Y%m%d%H%M.%S 2>/dev/null || date -d "@$EXPIRED_CUTOFF" +%Y%m%d%H%M.%S)" "$EXP_REF" || exit 1
SHARE_MARK=.am-share-keep
zmodload -F zsh/stat b:zstat 2>/dev/null
share_prune() {
  local d=$1 n=0 f count=0 total=0
  local -a st files
  n=$(find "$d" -type f ! -name "$SHARE_MARK" ! -newer "$SHARE_REF" ! -newercm "$SHARE_REF" -print -delete 2>/dev/null | wc -l | tr -d ' ')
  n=${n:-0}
  files=("$d"/**/*(.DNom))
  for f in $files; do
    [[ ${f:t} == $SHARE_MARK ]] && continue
    zstat -L -A st +size -- "$f" 2>/dev/null || continue
    count=$((count + 1))
    total=$((total + st[1]))
    if (( count > SHARE_CAP_FILES || total > SHARE_CAP_BYTES )); then
      rm -f -- "$f" && n=$((n + 1))
    fi
  done
  print -r -- "$n"
}
SHARE_DB="$DATA_DIR/agents-manager.sqlite3"
SHARE_SQL="SELECT r.bot_id FROM shared_bots r JOIN bots b ON b.id = r.bot_id AND b.deleted_at IS NULL JOIN projects p ON p.id = b.project_id AND p.deleted_at IS NULL;"
[ -f "$SHARE_DB" ] || { echo "$(date '+%F %T') 拒絕整輪清理：讀不到分享名單（$SHARE_DB 不存在），什麼都不刪" >> "$LOG"; exit 1; }
SHARE_IDS=$(sqlite3 -cmd '.timeout 5000' -batch -readonly "$SHARE_DB" "$SHARE_SQL" 2>> "$LOG") \
  || { echo "$(date '+%F %T') 拒絕整輪清理：讀分享名單失敗（sqlite3），什麼都不刪" >> "$LOG"; exit 1; }
SHARE_LIST=("${(@f)SHARE_IDS}")
expired_moved=0
expired_blocked=0
expired_skipped=0
expired_ready=0
expired_ensure() {
  local cur=$EXPIRED_ABS rest comp
  if [ "$expired_ready" = "0" ]; then
    [ ! -L "$EXPIRED_ABS" ] || return 1
    if [ ! -d "$EXPIRED_ABS" ]; then mkdir -m 0700 "$EXPIRED_ABS" 2>/dev/null || return 1; fi
    expired_ready=1
  fi
  rest=${1#$EXPIRED_ABS/}
  [ "$rest" != "$1" ] || rest=
  while [ -n "$rest" ]; do
    case "$rest" in */*) comp=${rest%%/*}; rest=${rest#*/} ;; *) comp=$rest; rest= ;; esac
    cur="$cur/$comp"
    if [ -L "$cur" ]; then return 1; fi
    if [ ! -d "$cur" ]; then mkdir -m 0700 "$cur" 2>/dev/null || return 1; fi
  done
}
am_blocked() {
  am_low=$(printf '/%s/' "$1" | LC_ALL=C tr 'A-Z' 'a-z')
  case "$am_low" in
    */.*|*.sqlite*|*.db/*|*.db-*|*.db.*) return 0 ;;
    *.pem/*|*.key/*|*.p12/*|*.pfx/*|*.jks/*|*.keystore/*|*.ppk/*|*.kdbx/*|*.env/*|*.token/*|*.keychain/*|*.keychain-db/*) return 0 ;;
    */auth.json/*|*/credentials.json/*|*/application_default_credentials.json/*|*/hosts.yml/*|*/ui-token/*) return 0 ;;
    */id_rsa*|*/id_ed25519*|*/id_ecdsa*|*/id_dsa*) return 0 ;;
  esac
  am_head=$(head -c 64 < "$2" 2>/dev/null | od -An -v -tx1 | tr -s ' \n' ' ')
  case "$am_head" in
    " 53 51 4c 69 74 65 20 66 6f 72 6d 61 74 20 33 00 "*) return 0 ;;
    " 2d 2d 2d 2d 2d 42 45 47 49 4e"*" 50 52 49 56 41 54 45 20 4b 45 59 "*) return 0 ;;
  esac
  return 1
}
expired_move_one() {
  local f=$1 rel=${f#./} destdir dest base stem ext n
  if am_blocked "$rel" "$f"; then
    rm -f -- "$f" && expired_blocked=$((expired_blocked + 1))
    return 0
  fi
  if [ "${rel%/*}" = "$rel" ]; then destdir=$EXPIRED_ABS; else destdir=$EXPIRED_ABS/${rel%/*}; fi
  expired_ensure "$destdir" || { expired_skipped=$((expired_skipped + 1)); return 0; }
  base=${rel:t}
  stem=$base; ext=
  case "$base" in *.*) stem=${base%.*}; ext=.${base##*.} ;; esac
  case "$stem" in '') stem=$base; ext= ;; esac
  dest=$destdir/$base
  n=1
  while [ -e "$dest" ] || [ -L "$dest" ]; do n=$((n + 1)); dest=$destdir/$stem\ \($n\)$ext; done
  if mv "$f" "$dest" 2>/dev/null; then
    chmod 600 "$dest" 2>/dev/null
    touch "$dest" 2>/dev/null
    expired_moved=$((expired_moved + 1))
  else
    expired_skipped=$((expired_skipped + 1))
  fi
}
removed_share=0
for d in "$OUTBOX"/*(N/); do
  name=${d:t}
  if (( ${SHARE_LIST[(Ie)$name]} )); then
    n=$(share_prune "$d")
    removed_share=$((removed_share + ${n:-0}))
    continue
  fi
  find "$d" -type f ! -newer "$REF" ! -newercm "$REF" -path $'*\n*' -delete 2>/dev/null
  while IFS= read -r f; do expired_move_one "$f"; done < <(find "$d" -type f ! -newer "$REF" ! -newercm "$REF" -print 2>/dev/null)
done
find "$OUTBOX" -mindepth 1 -type d -empty -delete 2>/dev/null
expired_purged=0
if [ -d "$EXPIRED_ABS" ] && [ ! -L "$EXPIRED_ABS" ]; then
  expired_purged=$(find "$EXPIRED_ABS" -mindepth 2 -type f ! -newer "$EXP_REF" ! -newercm "$EXP_REF" -print -delete 2>/dev/null | wc -l | tr -d ' ')
  find "$EXPIRED_ABS" -mindepth 1 -type d -empty -delete 2>/dev/null
fi
[ "$expired_moved" != "0" ] && echo "$(date '+%F %T') 移到過期保留區 $expired_moved 個超過 ${MAX_AGE_MIN} 分鐘的檔案" >> "$LOG"
[ "$expired_blocked" != "0" ] && echo "$(date '+%F %T') 直接刪掉 $expired_blocked 個超過 ${MAX_AGE_MIN} 分鐘、依規則不可叫回的檔案" >> "$LOG"
[ "$expired_skipped" != "0" ] && echo "$(date '+%F %T') 移到過期保留區時跳過 $expired_skipped 個路徑有問題的檔案" >> "$LOG"
[ "$expired_purged" != "0" ] && echo "$(date '+%F %T') 清掉 $expired_purged 個超過 ${EXPIRED_KEEP_DAYS} 天保留期的過期檔案" >> "$LOG"
[ "$removed_share" != "0" ] && echo "$(date '+%F %T') 分享保留政策清掉 $removed_share 個檔案（${SHARE_KEEP_DAYS} 天／${SHARE_CAP_FILES} 檔／${SHARE_CAP_BYTES} 位元組）" >> "$LOG"
exit 0
