package baseline

import (
	"sort"
	"strconv"
	"strings"
	"time"
)

const BackupRootRel = ".config/agents-manager/baseline-backup"

const KeepBackups = 10

const commonSh = `umask 077
ba_root="$HOME/.config/agents-manager/baseline-backup"
# 只認這幾個目標（宣告檔的 codex config.toml、claude settings.json，和 agy 的 rtk 啟用檔）；不收絕對路徑、` + "`" + `..` + "`" + `、空白。
ba_token_ok() {
  case "$1" in ''|/*|*..*|*//*|*' '*) return 1 ;; esac
  case "$1" in
    codex/config.toml|agy/rtk-rewrite) return 0 ;;
    claude-*/*)
      ba_tkf=${1#*/}
      case "$ba_tkf" in settings.json|CLAUDE.md|RTK.md|statusline-command.sh) ;; *) return 1 ;; esac
      ba_tkd=${1%%/*}
      case "$ba_tkd" in
        claude-default) return 0 ;;
        claude-cc*)
          ba_tkn=${ba_tkd#claude-cc}
          case "$ba_tkn" in ''|*[!0-9]*) return 1 ;; esac
          return 0 ;;
      esac ;;
  esac
  return 1
}
ba_path() {
  ba_token_ok "$1" || return 1
  case "$1" in
    codex/config.toml) printf '%s/config.toml' "${CODEX_HOME:-$HOME/.codex}" ;;
    agy/rtk-rewrite) printf '%s/.config/agents-manager/agy-rtk' "$HOME" ;;
    claude-default/*) printf '%s/.claude/%s' "$HOME" "${1#*/}" ;;
    *) printf '%s/.%s/%s' "$HOME" "${1%%/*}" "${1#*/}" ;;
  esac
}
# 權限（八進位三位）；讀不懂＝` + "`" + `-` + "`" + `（不 chmod）。
ba_mode() {
  ba_p=$(ls -ld "$1" 2>/dev/null | cut -c2-10)
  case "$ba_p" in [r-][w-][xsS-][r-][w-][xsS-][r-][w-][xtT-]) ;; *) printf -; return ;; esac
  ba_o=""
  for ba_i in 1 4 7; do
    ba_d=0
    [ "$(printf %s "$ba_p" | cut -c$ba_i)" = r ] && ba_d=$((ba_d + 4))
    [ "$(printf %s "$ba_p" | cut -c$((ba_i + 1)))" = w ] && ba_d=$((ba_d + 2))
    case "$(printf %s "$ba_p" | cut -c$((ba_i + 2)))" in x|s|t) ba_d=$((ba_d + 1)) ;; esac
    ba_o="$ba_o$ba_d"
  done
  printf %s "$ba_o"
}
ba_sync() { sync "$1" 2>/dev/null || sync; }
# 備份根目錄與它上面兩層不能是 symlink。
ba_root_ok() {
  for ba_q in "$HOME/.config" "$HOME/.config/agents-manager" "$ba_root"; do
    [ -L "$ba_q" ] && return 1
  done
  return 0
}
`

const listBackupsSh = `
printf 'AM_BK begin\n'
bk_end() { printf 'AM_BK skipped %s\n' "$bk_skipped"; printf 'AM_BK end\n'; exit 0; }
bk_skipped=0
bk_id_ok() {
  case "$1" in ????????T??????Z-????????-????-????-????-????????????) ;; *) return 1 ;; esac
  bk_stamp=${1%%-*}
  case "$bk_stamp" in *[!0123456789TZ]*) return 1 ;; esac
  bk_uuid=${1#????????T??????Z-}
  case "$bk_uuid" in *[!0123456789abcdef-]*) return 1 ;; esac
  return 0
}
case "$HOME" in /*) ;; *) bk_skipped=1; bk_end ;; esac
if ! ba_root_ok; then bk_skipped=1; bk_end; fi
if [ -L "$ba_root" ]; then bk_skipped=1; bk_end; fi
if [ ! -e "$ba_root" ]; then bk_end; fi
if [ ! -d "$ba_root" ]; then bk_skipped=1; bk_end; fi
for bk_dir in "$ba_root"/*; do
  [ -e "$bk_dir" ] || [ -L "$bk_dir" ] || continue
  bk_id=${bk_dir##*/}
  bk_id_ok "$bk_id" || continue
  bk_bad=0
  if [ -L "$bk_dir" ] || [ ! -d "$bk_dir" ]; then bk_bad=1; fi
  bk_files_dir="$bk_dir/files"
  bk_manifest="$bk_dir/manifest"
  if [ "$bk_bad" = 0 ] && { [ -L "$bk_files_dir" ] || [ ! -d "$bk_files_dir" ] || [ -L "$bk_manifest" ] || [ ! -f "$bk_manifest" ]; }; then bk_bad=1; fi
  bk_header=0
  bk_id_seen=0
  bk_plan_seen=0
  bk_count=0
  bk_seen="|"
  bk_file_ids="|"
  bk_meta=""
  if [ "$bk_bad" = 0 ]; then
    set -f
    while IFS= read -r bk_line || [ -n "$bk_line" ]; do
      if [ "$bk_header" = 0 ]; then
        [ "$bk_line" = "am-baseline-backup 1" ] || { bk_bad=1; break; }
        bk_header=1
        continue
      fi
      set -- $bk_line
      [ $# -gt 0 ] || { bk_bad=1; break; }
      case "$1" in
        id)
          [ $# -eq 2 ] && [ "$bk_id_seen" = 0 ] && [ "$2" = "$bk_id" ] || { bk_bad=1; break; }
          bk_id_seen=1
          ;;
        plan_rev)
          [ $# -eq 2 ] && [ "$bk_plan_seen" = 0 ] || { bk_bad=1; break; }
          bk_plan_seen=1
          ;;
        file)
          [ $# -eq 5 ] || { bk_bad=1; break; }
          case "$2" in ''|*[!0-9]*) bk_bad=1 ;; esac
          case "$3" in 0|1) ;; *) bk_bad=1 ;; esac
          case "$4" in -|[0-7][0-7][0-7]) ;; *) bk_bad=1 ;; esac
          ba_token_ok "$5" || bk_bad=1
          case "$bk_file_ids" in *"|$2|"*) bk_bad=1 ;; esac
          case "$bk_seen" in *"|$5|"*) bk_bad=1 ;; esac
          [ "$bk_bad" = 0 ] || break
          bk_file_ids="$bk_file_ids$2|"
          bk_seen="$bk_seen$5|"
          if [ "$3" = 1 ]; then
            [ -L "$bk_files_dir/$2" ] && bk_bad=1
            [ -f "$bk_files_dir/$2" ] || bk_bad=1
          fi
          bk_target=$(ba_path "$5") || bk_bad=1
          bk_target_dir=${bk_target%/*}
          if [ -L "$bk_target" ] || [ -L "$bk_target_dir" ] || [ ! -d "$bk_target_dir" ]; then bk_bad=1; fi
          if [ -e "$bk_target" ] && [ ! -f "$bk_target" ]; then bk_bad=1; fi
          [ "$bk_bad" = 0 ] || break
          if [ "$3" = 1 ]; then bk_action=overwrite; else bk_action=delete; fi
          bk_meta="$bk_meta"'AM_BK file '"$5"' '"$bk_action"'
'
          bk_count=$((bk_count + 1))
          ;;
        *) bk_bad=1; break ;;
      esac
    done < "$bk_manifest"
    set +f
  fi
  if [ "$bk_bad" = 0 ] && [ "$bk_header" = 1 ] && [ "$bk_id_seen" = 1 ] && [ "$bk_plan_seen" = 1 ] && [ "$bk_count" -gt 0 ]; then
    printf 'AM_BK backup %s\n' "$bk_id"
    printf '%s' "$bk_meta"
  else
    bk_skipped=$((bk_skipped + 1))
  fi
done
bk_end
`

type BackupFile struct {
	File    string `json:"file"`
	Restore string `json:"restore"`
}

type BackupSummary struct {
	BackupID  string       `json:"backup_id"`
	CreatedAt string       `json:"created_at"`
	Files     []BackupFile `json:"files"`
}

type BackupList struct {
	Backups []BackupSummary `json:"backups"`
	Skipped int             `json:"skipped"`
}

func RenderBackupListSh() string {
	return commonSh + listBackupsSh
}

func ValidBackupID(id string) bool {
	b := []byte(id)
	if len(b) != 53 {
		return false
	}
	digits := func(lo, hi int) bool {
		for _, c := range b[lo:hi] {
			if c < '0' || c > '9' {
				return false
			}
		}
		return true
	}
	if !(digits(0, 8) && b[8] == 'T' && digits(9, 15) && b[15] == 'Z' && b[16] == '-') {
		return false
	}
	for i, c := range b[17:] {
		switch i {
		case 8, 13, 18, 23:
			if c != '-' {
				return false
			}
		default:
			if !((c >= '0' && c <= '9') || (c >= 'a' && c <= 'f')) {
				return false
			}
		}
	}
	return true
}

func backupCreatedAt(id string) (string, bool) {
	if !ValidBackupID(id) {
		return "", false
	}
	t, err := time.Parse("20060102T150405Z", id[:16])
	if err != nil {
		return "", false
	}
	return t.Format("2006-01-02T15:04:05Z"), true
}

func TokenOK(t string) bool {
	if t == "codex/config.toml" || t == "agy/rtk-rewrite" {
		return true
	}
	dir, file, ok := strings.Cut(t, "/")
	if !ok {
		return false
	}
	switch file {
	case "settings.json", "CLAUDE.md", "RTK.md", "statusline-command.sh":
	default:
		return false
	}
	if dir == "claude-default" {
		return true
	}
	n, ok := strings.CutPrefix(dir, "claude-cc")
	if !ok || n == "" {
		return false
	}
	for i := 0; i < len(n); i++ {
		if n[i] < '0' || n[i] > '9' {
			return false
		}
	}
	return true
}

func rustLines(s string) []string {
	if s == "" {
		return nil
	}
	parts := strings.Split(s, "\n")
	if parts[len(parts)-1] == "" {
		parts = parts[:len(parts)-1]
	}
	for i, p := range parts {
		parts[i] = strings.TrimSuffix(p, "\r")
	}
	return parts
}

func ParseBackupList(out string) (BackupList, bool) {
	lines := rustLines(out)
	ended := false
	for _, l := range lines {
		if strings.TrimRight(l, " \t\n\r\v\f") == "AM_BK end" {
			ended = true
			break
		}
	}
	if !ended {
		return BackupList{}, false
	}
	var backups []BackupSummary
	var current *BackupSummary
	protocolSkipped := -1
	parserSkipped := 0
	flush := func() {
		if current == nil {
			return
		}
		if len(current.Files) == 0 {
			parserSkipped++
		} else {
			backups = append(backups, *current)
		}
		current = nil
	}
	for _, line := range lines {
		f := strings.Split(strings.TrimRight(line, " \t\n\r\v\f"), " ")
		if len(f) == 0 || f[0] != "AM_BK" {
			continue
		}
		switch {
		case len(f) == 2 && (f[1] == "begin" || f[1] == "end"):
		case len(f) == 3 && f[1] == "backup":
			flush()
			created, ok := backupCreatedAt(f[2])
			if !ok {
				parserSkipped++
				continue
			}
			current = &BackupSummary{BackupID: f[2], CreatedAt: created, Files: []BackupFile{}}
		case len(f) == 4 && f[1] == "file":
			if current == nil {
				continue
			}
			if !TokenOK(f[2]) || (f[3] != "overwrite" && f[3] != "delete") {
				return BackupList{}, false
			}
			for _, x := range current.Files {
				if x.File == f[2] {
					return BackupList{}, false
				}
			}
			current.Files = append(current.Files, BackupFile{File: f[2], Restore: f[3]})
		case len(f) == 3 && f[1] == "skipped":
			n, err := strconv.ParseUint(f[2], 10, 64)
			if err != nil {
				return BackupList{}, false
			}
			protocolSkipped = int(n)
		default:
			return BackupList{}, false
		}
	}
	flush()
	if protocolSkipped < 0 {
		return BackupList{}, false
	}
	sort.SliceStable(backups, func(i, j int) bool { return backups[i].BackupID > backups[j].BackupID })
	dedup := backups[:0]
	for _, b := range backups {
		if len(dedup) > 0 && dedup[len(dedup)-1].BackupID == b.BackupID {
			continue
		}
		dedup = append(dedup, b)
	}
	if len(dedup) > KeepBackups {
		dedup = dedup[:KeepBackups]
	}
	if dedup == nil {
		dedup = []BackupSummary{}
	}
	return BackupList{Backups: dedup, Skipped: protocolSkipped + parserSkipped}, true
}
