package baseline

const agyRTKProbeSH = `
bl_agy_rtk=na
if [ -d "$HOME/.gemini" ] || command -v agy >/dev/null 2>&1; then
  bl_rp=$(printf '%s\n' "$bl_paths" | sed -n 's/^AM_BLP rtk //p' | tail -1)
  case "$bl_rp" in /*) [ -x "$bl_rp" ] || bl_rp="" ;; *) bl_rp="" ;; esac
  [ -n "$bl_rp" ] || bl_rp=$(command -v rtk 2>/dev/null)
  case "$bl_rp" in /*) [ -x "$bl_rp" ] || bl_rp="" ;; *) bl_rp="" ;; esac
  if [ -n "$bl_rp" ]; then
    bl_cur=$(head -n 1 "$HOME/.config/agents-manager/agy-rtk" 2>/dev/null)
    case "$bl_cur" in /*) if [ -x "$bl_cur" ]; then bl_agy_rtk=1; else bl_agy_rtk=0; fi ;; *) bl_agy_rtk=0 ;; esac
  fi
fi
printf 'AM_BL agy-rtk %s\n' "$bl_agy_rtk"
`

const baselineSHTemplate = `
printf 'AM_BL begin\n'
printf 'AM_BL os %s\n' "$(uname -s 2>/dev/null)"
# 工具一次問完：每次 ` + "`" + `$SHELL -lic` + "`" + ` 都要讀完整個 rc（nvm／conda 動輒數秒），PROBE_SH 自己已經開了好幾次，
# 再各開一次會把整趟探測推過 ssh 的 30 秒上限，連原本的 tools 偵測都跟著失敗。只認絕對路徑（alias 的字串不算，#666）。
# HISTFILE=/dev/null：macOS /bin/sh 是 bash 3.2，-i 會把 history 寫進 $HOME。這支腳本必須只讀。
bl_paths=$( HISTFILE=/dev/null "${SHELL:-/bin/sh}" -lic 'for t in __AM_TOOLS_INNER__; do printf "AM_BLP %s %s\n" "$t" "$(command -v "$t" 2>/dev/null | tail -1)"; done' 2>/dev/null </dev/null | grep '^AM_BLP ' )
bl_jq_path=$(printf '%s\n' "$bl_paths" | sed -n 's/^AM_BLP jq //p' | tail -1)
case "$bl_jq_path" in /*) [ -x "$bl_jq_path" ] || bl_jq_path="" ;; *) bl_jq_path=$(command -v jq 2>/dev/null || true) ;; esac
for t in __AM_TOOLS__; do
  p=$(printf '%s\n' "$bl_paths" | sed -n "s/^AM_BLP $t //p" | tail -1)
  case "$p" in /*) ;; *) p="" ;; esac
  [ -n "$p" ] || p=$(command -v "$t" 2>/dev/null)
  case "$p" in /*) ;; *) p="" ;; esac
  printf 'AM_BL tool %s %s\n' "$t" "$p"
done
bl_has() { [ -e "$1" ] && printf 1 || printf 0; }
bl_plugin() { [ -f "$1" ] && grep -Eq "\"$2@[^\"]*\"[[:space:]]*:[[:space:]]*true" "$1" 2>/dev/null && printf 1 || printf 0; }
# 點號路徑（` + "`" + `permissions.defaultMode` + "`" + `）的每一段都要是物件裡的鍵。
bl_key() {
  [ -f "$1" ] || { printf 0; return; }
  [ -n "$bl_jq_path" ] && [ -x "$bl_jq_path" ] || { printf '?'; return; }
  # jq 退出碼：0＝有、1＝沒有，其他（5＝不是合法 JSON）＝x。讀不懂不能算成沒有那個鍵。
  "$bl_jq_path" -e --arg p "$2" 'def bl_h($ks): if ($ks | length) == 0 then true elif type == "object" and has($ks[0]) then (.[$ks[0]] | bl_h($ks[1:])) else false end; bl_h($p | split("."))' "$1" >/dev/null 2>&1
  case $? in 0) printf 1 ;; 1) printf 0 ;; *) printf x ;; esac
}
# TOML 裡有 ` + "`" + `<鍵> =` + "`" + `（任何值、任何表）。不開 login shell。
bl_toml_has() {
  [ -f "$1" ] && grep -Eq "^[[:space:]]*$2[[:space:]]*=" "$1" 2>/dev/null && printf 1 || printf 0
}
# ` + "`" + `<表>.<鍵> = true` + "`" + `，或 ` + "`" + `[<表>]` + "`" + ` 表裡的 ` + "`" + `<鍵> = true` + "`" + `。false／沒寫＝0。不開 login shell。
bl_toml_true() {
  [ -f "$1" ] || { printf 0; return; }
  /usr/bin/awk -v t="$2" -v k="$3" '
    BEGIN { root = 1 }
    {
      line = $0
      sub(/\r$/, "", line)
      sub(/^[[:blank:]]*/, "", line)
      if (line == "" || line ~ /^#/) next
      if (line ~ /^\[/) {
        in_table = (line ~ ("^\\[" t "\\][[:blank:]]*(#.*)?$"))
        root = 0
        next
      }
      sub(/[[:blank:]]+#.*/, "", line)
      if ((root && line ~ ("^" t "\\." k "[[:blank:]]*=[[:blank:]]*true[[:blank:]]*$")) ||
          (in_table && line ~ ("^" k "[[:blank:]]*=[[:blank:]]*true[[:blank:]]*$"))) found = 1
    }
    END { exit !found }
  ' "$1" && printf 1 || printf 0
}
# 同一個目錄只查一次。身份名只認一般字元；路徑不印出來。
bl_seen="|"
bl_claude() {
  d=$1
  n=$2
  case "$n" in *[!A-Za-z0-9_.-]*) return ;; esac
  [ -n "$d" ] && [ -d "$d" ] || return
  case "$bl_seen" in *"|$d|"*) return ;; esac
  bl_seen="${bl_seen}${d}|"
  printf 'AM_BL claude-dir %s\n' "$n"
  for f in __AM_CLAUDE_FILES__; do
    printf 'AM_BL claude-file %s %s %s\n' "$n" "$f" "$(bl_has "$d/$f")"
  done
  for k in __AM_CLAUDE_KEYS__; do
    printf 'AM_BL claude-key %s %s %s\n' "$n" "${k%%=*}" "$(bl_key "$d/settings.json" "${k#*=}")"
  done
  for pl in __AM_MAC_ONLY_PLUGINS__; do
    printf 'AM_BL claude-plugin %s %s %s\n' "$n" "$pl" "$(bl_plugin "$d/settings.json" "$pl")"
  done
}
for d in "${CLAUDE_CONFIG_DIR:-}" "$HOME/.claude" "$HOME"/.claude-cc[0-9]*; do
  [ -n "$d" ] && [ -d "$d" ] || continue
  case "$d" in "$HOME/.claude") n=default ;; "$HOME"/.claude-cc*) n=${d##*/.claude-} ;; *) n=custom ;; esac
  bl_claude "$d" "$n"
done
# 登入 shell 的 alias（PROBE_SH 留在 $al；單獨跑這段時改讀 ~/.zshrc，不再開一次 login shell）。
# cc0–cc6 若 CLAUDE_CONFIG_DIR 不在上面的 glob（例如 ~/.claude-work）也要查。
[ -n "${al:-}" ] || al=$(cat "$HOME/.zshrc" 2>/dev/null || true)
printf '%s\n' "$al" | grep -E '(^|[[:space:]])(alias[[:space:]]+)?cc[0-6]=' | while IFS= read -r line; do
  name=$(printf '%s\n' "$line" | sed -n 's/.*\(cc[0-6]\)=.*/\1/p' | head -1)
  dir=$(printf '%s\n' "$line" | sed -n 's/.*CLAUDE_CONFIG_DIR=["'\'']\{0,1\}\([^[:space:]"'\'']*\).*/\1/p' | head -1)
  case "$dir" in
    '${HOME}/'*) dir="$HOME/${dir#'${HOME}/'}" ;;
    \$HOME/*) dir="$HOME/${dir#\$HOME/}" ;;
    "~/"*) dir="$HOME/${dir#~/}" ;;
  esac
  case "$dir" in /*) ;; *) continue ;; esac
  [ -n "$name" ] || continue
  bl_claude "$dir" "$name"
done
CX="${CODEX_HOME:-$HOME/.codex}"
for f in __AM_CODEX_FILES__; do
  printf 'AM_BL codex-file %s %s\n' "$f" "$(bl_has "$CX/$f")"
done
for bl_k in __AM_CODEX_KEYS__; do
  case "$bl_k" in
    present:*) bl_v=$(bl_toml_has "$CX/config.toml" "${bl_k#present:}") ;;
    true:*) bl_n=${bl_k#true:}; bl_v=$(bl_toml_true "$CX/config.toml" "${bl_n%%.*}" "${bl_n#*.}") ;;
    *) continue ;;
  esac
  printf 'AM_BL codex-key %s %s\n' "${bl_k#*:}" "$bl_v"
done
for f in __AM_HERDR_FILES__; do
  printf 'AM_BL herdr-file %s %s\n' "$f" "$(bl_has "${XDG_CONFIG_HOME:-$HOME/.config}/herdr/$f")"
done
if [ -f "$HOME/.gitconfig" ] && grep -Eq 'https?://([^/@[:space:]]+:[^/@[:space:]]+|(gh[pousr]_|github_pat_|glpat-)[A-Za-z0-9_-]+)@' "$HOME/.gitconfig" 2>/dev/null; then
  printf 'AM_BL gitconfig-token 1\n'
else
  printf 'AM_BL gitconfig-token 0\n'
fi
__AM_AGY_RTK__
printf 'AM_BL end\n'
`
