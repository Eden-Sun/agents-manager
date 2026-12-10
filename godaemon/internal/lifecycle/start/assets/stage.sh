set -e
umask 077
OLD={old}
NEW={new}
K={key}
N={name}
T=
DT=
cleanup() { [ -z "$T" ] || rm -f "$T"; [ -z "$DT" ] || rm -f "$DT"; }
trap cleanup EXIT HUP INT TERM
am_missing() { printf 'AM_MISSING\n'; exit 0; }
am_mkdir_failed() { printf 'AM_MKDIR_FAILED\n'; exit 0; }
am_copy_failed() { printf 'AM_COPY_FAILED\n'; exit 0; }
# 第二個參數是 `/dev/fd/N`（已開啟的檔案）時，BSD（macOS）的 `stat` 回的是 devfs 的裝置編號、不是檔案所在的磁碟，
# 跟路徑那邊永遠對不上——2026-10-04 mac_builder 十顆 claude bot 更新 Claude 重啟時全部被當成「紀錄檔不見」、開了新對話。
# 所以 fd 一律用 `fstat` 讀（python3，跟下面附屬目錄複製同一個相依）；GNU 的 `/dev/fd/N` 是指向真檔的連結，`-ef` 照舊。
am_fd_is() {
  python3 - "$@" <<'AM_FD_PY'
import os, sys
fd = int(sys.argv[2])
st = os.fstat(fd)
if sys.argv[1] == "nlink1":
    sys.exit(0 if st.st_nlink == 1 else 1)
p = os.stat(sys.argv[3])
sys.exit(0 if (p.st_dev, p.st_ino) == (st.st_dev, st.st_ino) else 1)
AM_FD_PY
}
am_same() {
  if stat -c %Y "$1" >/dev/null 2>&1; then [ "$1" -ef "$2" ]; return; fi
  case "$2" in /dev/fd/[0-9]*) am_fd_is same "${2#/dev/fd/}" "$1"; return;; esac
  a=$(stat -L -f '%d %i' "$1" 2>/dev/null) || return 1; b=$(stat -L -f '%d %i' "$2" 2>/dev/null) || return 1; [ "$a" = "$b" ]
}
am_singlelink() {
  if stat -L -c %h "$1" >/dev/null 2>&1; then l=$(stat -L -c %h "$1" 2>/dev/null) || return 1; [ "$l" = 1 ]; return; fi
  case "$1" in /dev/fd/[0-9]*) am_fd_is nlink1 "${1#/dev/fd/}"; return;; esac
  l=$(stat -L -f %l "$1" 2>/dev/null) || return 1
  [ "$l" = 1 ]
}
am_size() {
  if stat -L -c %s "$1" >/dev/null 2>&1; then stat -L -c %s "$1"
  else stat -L -f %z "$1"; fi
}
case "$K" in ''|.|..|*/*|*[[:cntrl:]]*) am_missing;; esac
case "$N" in ''|.|..|*/*|*[[:cntrl:]]*) am_missing;; esac
case "$N" in *.jsonl) ;; *) am_missing;; esac
# 兩個身份共用同一個 projects（一邊是指向另一邊的 symlink；mac_builder 的 `~/.claude-cc1/projects` → `~/.claude/projects`）：
# 檔案本來就在新身份讀得到的位置，不用搬。2026-10-13 ops-web 從 cc1 換回 cc0，來源那邊是 symlink，被下面
# 「來源不能是 symlink」擋成 AM_MISSING、開了新對話；反方向（目的是 symlink）一直都回 AM_SAME。
# 只在兩邊解析後是同一個目錄時才放行，而且那個檔本身仍然不能是 symlink——沒有任何東西被複製。
if [ -d "$OLD" ] && [ -d "$NEW" ]; then
  o=$(cd -- "$OLD" 2>/dev/null && pwd -P) || o=
  n=$(cd -- "$NEW" 2>/dev/null && pwd -P) || n=
  if [ -n "$o" ] && [ "$o" = "$n" ] && [ -d "$o/$K" ] && [ ! -L "$o/$K" ] && [ -f "$o/$K/$N" ] && [ ! -L "$o/$K/$N" ]; then
    printf 'AM_SAME\n'; exit 0
  fi
fi
[ ! -L "$OLD" ] && [ -d "$OLD" ] || am_missing
cd -- "$OLD" 2>/dev/null || am_missing
[ ! -L "$OLD" ] && am_same "$OLD" . || am_missing
OLD_REAL=$(pwd -P)
[ ! -L "$K" ] && [ -d "$K" ] || am_missing
cd -- "$K" 2>/dev/null || am_missing
[ ! -L "$OLD/$K" ] && am_same "$OLD/$K" . || am_missing
[ ! -L "$N" ] && [ -f "$N" ] || am_missing
exec 3< "$N" || am_missing
am_same "$N" /dev/fd/3 && am_singlelink /dev/fd/3 || am_missing
SRC_DIR=$OLD/$K
SRC_NAME=$N
exec 5< . || am_missing
am_same "$SRC_DIR" /dev/fd/5 || am_missing
if [ -d "$NEW" ]; then
  NEW_REAL=$(cd -- "$NEW" 2>/dev/null && pwd -P) || am_missing
  [ "$NEW_REAL" = "$OLD_REAL" ] && { printf 'AM_SAME\n'; exit 0; }
fi
mkdir -p "$NEW" 2>/dev/null || am_mkdir_failed
[ ! -L "$NEW" ] && [ -d "$NEW" ] || am_mkdir_failed
cd -- "$NEW" 2>/dev/null || am_mkdir_failed
if [ -L "$NEW" ]; then
  NEW_REAL=$(pwd -P)
  [ "$NEW_REAL" = "$OLD_REAL" ] && { printf 'AM_SAME\n'; exit 0; }
  am_mkdir_failed
fi
am_same "$NEW" . || am_mkdir_failed
if [ -L "$K" ]; then am_mkdir_failed; fi
if [ ! -e "$K" ]; then mkdir -- "$K" 2>/dev/null || am_mkdir_failed; fi
[ -d "$K" ] && [ ! -L "$K" ] || am_mkdir_failed
cd -- "$K" 2>/dev/null || am_mkdir_failed
[ ! -L "$NEW/$K" ] && am_same "$NEW/$K" . || am_mkdir_failed
DEST=$N
exec 6< . || am_mkdir_failed
am_same "$NEW/$K" /dev/fd/6 || am_mkdir_failed
T=$(mktemp .stage-XXXXXX) || am_copy_failed
if ! cat <&3 > "$T"; then am_copy_failed; fi
chmod 600 "$T" || am_copy_failed
s=$(am_size "$T") || am_copy_failed
replace_old=
preserve_old=
if [ -e "$DEST" ] || [ -L "$DEST" ]; then
  [ ! -L "$DEST" ] && [ -f "$DEST" ] || am_missing
  exec 4< "$DEST" || am_missing
  am_same "$DEST" /dev/fd/4 && am_singlelink /dev/fd/4 || am_missing
  DT=$(mktemp .stage-dest-XXXXXX) || am_copy_failed
  if ! cat <&4 > "$DT"; then am_copy_failed; fi
  chmod 600 "$DT" || am_copy_failed
  d=$(am_size "$DT") || am_copy_failed
  if [ "$d" -ge "$s" ] && head -c "$s" "$DT" | cmp -s - "$T"; then printf 'AM_STAGED\n'; exit 0; fi
  replace_old=1
  if [ "$d" -lt "$s" ] && head -c "$d" "$T" | cmp -s - "$DT"; then preserve_old=; else preserve_old=1; fi
fi
BACKUP=
if [ -n "$replace_old" ]; then
  stamp=$(date +%s)
  BACKUP="$DEST.replaced-$stamp-$$"
  [ ! -e "$BACKUP" ] && [ ! -L "$BACKUP" ] || BACKUP="$DEST.replaced-$stamp-$$-1"
  mv "$DEST" "$BACKUP" || am_copy_failed
fi
if ! ln "$T" "$DEST"; then
  if [ -n "$BACKUP" ] && [ ! -e "$DEST" ] && [ ! -L "$DEST" ]; then mv "$BACKUP" "$DEST" || true; fi
  am_copy_failed
fi
rm -f "$T"
T=
if [ -n "$BACKUP" ] && [ -z "$preserve_old" ]; then rm -f "$BACKUP"; fi
{companion}printf 'AM_STAGED\n'
