package baseline

const tomlAwk = `
function keyname(l,   i, p) { i = index(l, "="); if (i == 0) return ""; p = substr(l, 1, i - 1); sub(/[[:blank:]]+$/, "", p); return p }
BEGIN { t = ENVIRON["AM_T"]; k = ENVIRON["AM_K"]; v = ENVIRON["AM_V"]; root = 1; intab = 0; found = 0; tabline = 0; first = 0 }
{
  lines[NR] = $0
  l = $0
  sub(/\r$/, "", l)
  sub(/^[[:blank:]]+/, "", l)
  if (l == "" || l ~ /^#/) next
  if (l ~ /^\[/) {
    if (!first) first = NR
    root = 0
    h = l
    sub(/\][[:blank:]]*(#.*)?$/, "]", h)
    gsub(/[[:blank:]]/, "", h)
    intab = (t != "" && h == "[" t "]")
    if (intab && !tabline) tabline = NR
    next
  }
  n = keyname(l)
  gsub(/[[:blank:]]/, "", n)
  if (t == "") { if (root && n == k) found = 1 }
  else if ((root && (n == t "." k || n == t)) || (intab && n == k)) found = 1
}
END {
  if (found) exit 3
  if (t != "" && tabline) at = tabline + 1
  else at = first ? first : NR + 1
  line = (t != "" && !tabline) ? t "." k " = " v : k " = " v
  for (i = 1; i <= NR; i++) {
    if (i == at) print line
    print lines[i]
  }
  if (at > NR) print line
}
`

const applySh = `
printf 'AM_BA begin\n'
ba_end() { printf 'AM_BA end\n'; exit 0; }
case "$HOME" in /*) ;; *) printf 'AM_BA error no_home\n'; ba_end ;; esac
ba_awk='__AM_TOML_AWK__'
ba_jq=$(command -v jq 2>/dev/null || true)
case "$ba_jq" in /*) [ -x "$ba_jq" ] || ba_jq="" ;; *) ba_jq="" ;; esac
ba_dir=""
ba_seen="|"
ba_n=0
ba_stop=0
# 第一次真的要寫才建備份目錄；同一個檔只備份一次。manifest：每行 ` + "`" + `file <編號> <原本在不在> <權限> <目標>` + "`" + `。
ba_backup() {
  case "$ba_seen" in *"|$1|"*) return 0 ;; esac
  if [ -z "$ba_dir" ]; then
    ba_root_ok || return 1
    mkdir -p "$ba_root" 2>/dev/null && chmod 700 "$ba_root" 2>/dev/null || return 1
    ba_new="$ba_root/$ba_id"
    mkdir "$ba_new" 2>/dev/null && mkdir "$ba_new/files" 2>/dev/null || return 1
    chmod 700 "$ba_new" "$ba_new/files" 2>/dev/null || return 1
    { printf 'am-baseline-backup 1\n'; printf 'id %s\n' "$ba_id"; printf 'plan_rev %s\n' "$ba_rev"; } > "$ba_new/manifest" 2>/dev/null || return 1
    chmod 600 "$ba_new/manifest" 2>/dev/null || return 1
    ba_dir=$ba_new
  fi
  ba_n=$((ba_n + 1))
  if [ -n "$2" ]; then
    cp "$2" "$ba_dir/files/$ba_n" 2>/dev/null && chmod 600 "$ba_dir/files/$ba_n" 2>/dev/null || return 1
    printf 'file %s 1 %s %s\n' "$ba_n" "$(ba_mode "$2")" "$1" >> "$ba_dir/manifest" 2>/dev/null || return 1
  else
    printf 'file %s 0 - %s\n' "$ba_n" "$1" >> "$ba_dir/manifest" 2>/dev/null || return 1
  fi
  ba_seen="$ba_seen$1|"
}
ba_key() { printf 'AM_BA key %s %s\n' "$@"; }
# ba_one <編號> <目標> toml <表> <鍵> <值> ｜ ba_one <編號> <目標> json <點號路徑> <JSON 值>
ba_one() {
  ba_i=$1
  ba_tok=$2
  if [ "$ba_stop" = 1 ]; then ba_key "$ba_i" "skipped aborted"; return; fi
  ba_f=$(ba_path "$ba_tok") || { ba_key "$ba_i" "skipped bad_target"; return; }
  ba_d=$(dirname "$ba_f")
  if [ -L "$ba_f" ] || [ -L "$ba_d" ]; then ba_key "$ba_i" "skipped symlink"; return; fi
  [ -f "$ba_f" ] || { ba_key "$ba_i" "skipped file_missing"; return; }
  if [ "$3" = json ] && [ -z "$ba_jq" ]; then ba_key "$ba_i" "manual no_jq"; return; fi
  ba_tmp=$(mktemp "$ba_d/.am-baseline.XXXXXX" 2>/dev/null) || { ba_key "$ba_i" "skipped write_failed"; return; }
  if [ "$3" = toml ]; then
    AM_T=$4 AM_K=$5 AM_V=$6 /usr/bin/awk "$ba_awk" "$ba_f" > "$ba_tmp" 2>/dev/null
    ba_rc=$?
  else
    "$ba_jq" -e --arg p "$4" 'def bl_h($ks): if ($ks | length) == 0 then true elif type == "object" and has($ks[0]) then (.[$ks[0]] | bl_h($ks[1:])) else false end; bl_h($p | split("."))' "$ba_f" >/dev/null 2>&1
    case $? in
      0) ba_rc=3 ;;
      1) "$ba_jq" --arg p "$4" --argjson v "$5" 'setpath($p | split("."); $v)' "$ba_f" > "$ba_tmp" 2>/dev/null && ba_rc=0 || ba_rc=4 ;;
      *) ba_rc=5 ;;
    esac
  fi
  case $ba_rc in
    0) ;;
    3) rm -f "$ba_tmp"; ba_key "$ba_i" present; return ;;
    5) rm -f "$ba_tmp"; ba_key "$ba_i" "skipped invalid_json"; return ;;
    *) rm -f "$ba_tmp"; ba_key "$ba_i" "skipped conflict"; return ;;
  esac
  if ! ba_backup "$ba_tok" "$ba_f"; then
    rm -f "$ba_tmp"
    ba_stop=1
    printf 'AM_BA error backup_failed\n'
    ba_key "$ba_i" "skipped backup_failed"
    return
  fi
  ba_m=$(ba_mode "$ba_f")
  ba_sync "$ba_tmp"
  [ "$ba_m" = - ] || chmod "$ba_m" "$ba_tmp" 2>/dev/null
  if mv -f "$ba_tmp" "$ba_f" 2>/dev/null; then ba_key "$ba_i" applied; else rm -f "$ba_tmp"; ba_key "$ba_i" "skipped write_failed"; fi
}
`

const agyRTKSh = `
ba_agy_rtk() {
  ba_i=$1
  if [ "$ba_stop" = 1 ]; then ba_key "$ba_i" "skipped aborted"; return; fi
  ba_r=""
  for ba_c in "$(command -v rtk 2>/dev/null)" "$HOME/.local/bin/rtk" /opt/homebrew/bin/rtk /usr/local/bin/rtk "$HOME/.cargo/bin/rtk"; do
    case "$ba_c" in /*) if [ -x "$ba_c" ]; then ba_r=$ba_c; break; fi ;; esac
  done
  [ -n "$ba_r" ] || { ba_key "$ba_i" "skipped rtk_missing"; return; }
  ba_f="$HOME/.config/agents-manager/agy-rtk"
  ba_d=$(dirname "$ba_f")
  if [ -L "$ba_d" ] || [ -L "$ba_f" ]; then ba_key "$ba_i" "skipped symlink"; return; fi
  if [ -f "$ba_f" ] && [ "$(head -n 1 "$ba_f" 2>/dev/null)" = "$ba_r" ]; then ba_key "$ba_i" present; return; fi
  mkdir -p "$ba_d" 2>/dev/null || { ba_key "$ba_i" "skipped write_failed"; return; }
  ba_tmp=$(mktemp "$ba_d/.am-baseline.XXXXXX" 2>/dev/null) || { ba_key "$ba_i" "skipped write_failed"; return; }
  printf '%s\n' "$ba_r" > "$ba_tmp" 2>/dev/null && chmod 600 "$ba_tmp" 2>/dev/null || { rm -f "$ba_tmp"; ba_key "$ba_i" "skipped write_failed"; return; }
  if [ -f "$ba_f" ] && ! ba_backup agy/rtk-rewrite "$ba_f"; then
    rm -f "$ba_tmp"
    ba_stop=1
    printf 'AM_BA error backup_failed\n'
    ba_key "$ba_i" "skipped backup_failed"
    return
  fi
  if mv -f "$ba_tmp" "$ba_f" 2>/dev/null; then ba_key "$ba_i" applied; else rm -f "$ba_tmp"; ba_key "$ba_i" "skipped write_failed"; fi
}
`

const fileSh = `
ba_file() {
  ba_i=$1
  ba_tok=$2
  ba_md=$3
  if [ "$ba_stop" = 1 ]; then ba_key "$ba_i" "skipped aborted"; return; fi
  ba_f=$(ba_path "$ba_tok") || { ba_key "$ba_i" "skipped bad_target"; return; }
  ba_d=$(dirname "$ba_f")
  if [ -L "$ba_f" ] || [ -L "$ba_d" ]; then ba_key "$ba_i" "skipped symlink"; return; fi
  [ -d "$ba_d" ] || { ba_key "$ba_i" "skipped dir_missing"; return; }
  if [ -e "$ba_f" ]; then ba_key "$ba_i" present; return; fi
  ba_tmp=$(mktemp "$ba_d/.am-baseline.XXXXXX" 2>/dev/null) || { ba_key "$ba_i" "skipped write_failed"; return; }
  if ! { cat > "$ba_tmp" 2>/dev/null && chmod "$ba_md" "$ba_tmp" 2>/dev/null; }; then rm -f "$ba_tmp"; ba_key "$ba_i" "skipped write_failed"; return; fi
  if ! ba_backup "$ba_tok" ""; then
    rm -f "$ba_tmp"
    ba_stop=1
    printf 'AM_BA error backup_failed\n'
    ba_key "$ba_i" "skipped backup_failed"
    return
  fi
  ba_sync "$ba_tmp"
  if [ -e "$ba_f" ] || [ -L "$ba_f" ]; then rm -f "$ba_tmp"; ba_key "$ba_i" present; return; fi
  if mv -f "$ba_tmp" "$ba_f" 2>/dev/null; then ba_key "$ba_i" applied; else rm -f "$ba_tmp"; ba_key "$ba_i" "skipped write_failed"; fi
}
`

const installSh = `
ba_find() {
  for ba_c in "$(command -v "$1" 2>/dev/null)" "$HOME/.bun/bin/$1" "$HOME/.local/bin/$1" "/opt/homebrew/bin/$1" "/usr/local/bin/$1" "$HOME/.cargo/bin/$1" "/usr/bin/$1" "/bin/$1"; do
    case "$ba_c" in /*) if [ -x "$ba_c" ]; then printf '%s' "$ba_c"; return 0; fi ;; esac
  done
  return 1
}
ba_install() {
  ba_i=$1
  ba_tl=$2
  if [ "$ba_stop" = 1 ]; then ba_key "$ba_i" "skipped aborted"; return; fi
  if ba_find "$ba_tl" >/dev/null; then ba_key "$ba_i" present; return; fi
  PATH="/opt/homebrew/bin:/usr/local/bin:$HOME/.local/bin:$PATH"
  export PATH
  case "$3" in
    brew\ *) command -v brew >/dev/null 2>&1 || { ba_key "$ba_i" "skipped no_brew"; return; } ;;
  esac
  /bin/sh -c "$3" </dev/null >/dev/null 2>&1 || { ba_key "$ba_i" "skipped install_failed"; return; }
  ba_pt=$(ba_find "$ba_tl") || { ba_key "$ba_i" "skipped install_failed"; return; }
  "$ba_pt" --version </dev/null >/dev/null 2>&1 || { ba_key "$ba_i" "skipped version_check_failed"; return; }
  ba_key "$ba_i" applied
}
`

const applyTailSh = `
if [ -n "$ba_dir" ]; then
  ba_c=0
  for ba_x in "$ba_root"/[0-9]*T[0-9]*Z-*; do [ -d "$ba_x" ] && [ ! -L "$ba_x" ] && ba_c=$((ba_c + 1)); done
  for ba_x in "$ba_root"/[0-9]*T[0-9]*Z-*; do
    [ "$ba_c" -gt __AM_KEEP__ ] || break
    [ -d "$ba_x" ] && [ ! -L "$ba_x" ] || continue
    [ "$ba_x" = "$ba_dir" ] && continue
    rm -rf "$ba_x" && ba_c=$((ba_c - 1))
  done
  printf 'AM_BA backup\n'
fi
ba_end
`

const restoreSh = `
printf 'AM_BR begin\n'
br_end() { printf 'AM_BR end\n'; exit 0; }
br_fail() { printf 'AM_BR error %s\n' "$1"; br_end; }
case "$HOME" in /*) ;; *) br_fail no_home ;; esac
br_dir="$ba_root/$br_id"
ba_root_ok || br_fail symlink
for br_q in "$br_dir" "$br_dir/files" "$br_dir/manifest"; do [ -L "$br_q" ] && br_fail symlink; done
[ -d "$br_dir" ] || br_fail not_found
[ -f "$br_dir/manifest" ] || br_fail manifest_invalid
set -f
# 第一趟：整份 manifest 驗過才動手。任一行不對＝整個拒絕，什麼都不寫。
br_hdr=0
br_count=0
br_seen="|"
while IFS= read -r br_l || [ -n "$br_l" ]; do
  if [ "$br_hdr" = 0 ]; then
    [ "$br_l" = "am-baseline-backup 1" ] || br_fail manifest_invalid
    br_hdr=1
    continue
  fi
  set -- $br_l
  case "$1" in
    id) [ $# -eq 2 ] && [ "$2" = "$br_id" ] || br_fail manifest_invalid ;;
    plan_rev) [ $# -eq 2 ] || br_fail manifest_invalid ;;
    file)
      [ $# -eq 5 ] || br_fail manifest_invalid
      case "$2" in ''|*[!0-9]*) br_fail manifest_invalid ;; esac
      case "$3" in 0|1) ;; *) br_fail manifest_invalid ;; esac
      case "$4" in -|[0-7][0-7][0-7]) ;; *) br_fail manifest_invalid ;; esac
      ba_token_ok "$5" || br_fail manifest_invalid
      case "$br_seen" in *"|$5|"*) br_fail manifest_invalid ;; esac
      br_seen="$br_seen$5|"
      if [ "$3" = 1 ]; then
        [ -L "$br_dir/files/$2" ] && br_fail symlink
        [ -f "$br_dir/files/$2" ] || br_fail manifest_invalid
      fi
      br_f=$(ba_path "$5") || br_fail manifest_invalid
      br_d=$(dirname "$br_f")
      if [ -L "$br_f" ] || [ -L "$br_d" ]; then br_fail symlink; fi
      [ -d "$br_d" ] || br_fail target_dir_missing
      if [ -e "$br_f" ] && [ ! -f "$br_f" ]; then br_fail not_a_file; fi
      br_count=$((br_count + 1))
      ;;
    *) br_fail manifest_invalid ;;
  esac
done < "$br_dir/manifest"
[ "$br_hdr" = 1 ] && [ "$br_count" -gt 0 ] || br_fail manifest_invalid
# 第二趟：照驗過的內容還原。原本在的檔：同目錄暫存檔＋sync＋原權限＋mv；原本不在的：刪掉後來建的。
br_hdr=0
while IFS= read -r br_l || [ -n "$br_l" ]; do
  if [ "$br_hdr" = 0 ]; then br_hdr=1; continue; fi
  set -- $br_l
  [ "$1" = file ] || continue
  br_f=$(ba_path "$5")
  if [ "$3" = 0 ]; then
    if [ -f "$br_f" ] && rm -f "$br_f" 2>/dev/null; then printf 'AM_BR file %s deleted\n' "$5"; else printf 'AM_BR file %s absent\n' "$5"; fi
    continue
  fi
  br_d=$(dirname "$br_f")
  br_tmp=$(mktemp "$br_d/.am-baseline.XXXXXX" 2>/dev/null) || { printf 'AM_BR file %s failed\n' "$5"; continue; }
  if cat "$br_dir/files/$2" > "$br_tmp" 2>/dev/null; then
    ba_sync "$br_tmp"
    [ "$4" = - ] || chmod "$4" "$br_tmp" 2>/dev/null
    if mv -f "$br_tmp" "$br_f" 2>/dev/null; then printf 'AM_BR file %s restored\n' "$5"; continue; fi
  fi
  rm -f "$br_tmp"
  printf 'AM_BR file %s failed\n' "$5"
done < "$br_dir/manifest"
br_end
`
