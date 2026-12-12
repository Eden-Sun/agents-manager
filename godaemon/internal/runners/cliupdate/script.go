package cliupdate

import (
	"errors"
	"strconv"
	"strings"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/hosts"
)

const (
	CodexInstall      = "curl --proto '=https' --proto-redir '=https' -fsSL https://chatgpt.com/codex/install.sh | CODEX_NON_INTERACTIVE=1 sh"
	CodexInstallLock  = "$HOME/.agents-manager-codex-install.lock"
	ClaudeInstallLock = "$HOME/.agents-manager-claude-install.lock"
	MuseInstall       = "MUSE_NO_AUTO_UPDATE=0 MUSE_SYNC_UPDATE=1 muse --version"
	MuseInstallLock   = "$HOME/.agents-manager-muse-install.lock"

	LockedExit = 75
	LockedMark = "AM_CODEX_INSTALL_LOCKED"

	installTimeoutDefault = 300 * time.Second
	installTimeoutMuse    = 900 * time.Second
	versionEnvPrefix      = "MUSE_NO_AUTO_UPDATE=1"
	tailChars             = 1500
)

const lockValueCheck = `read_lock_value() {
  path=$1
  if [ -L "$path" ]; then
    value=$(readlink "$path" 2>/dev/null)
    if [ -n "$value" ]; then
      printf '%s\n' "$value"
      return 0
    fi
    # ` + "`" + `-L` + "`" + ` 與 ` + "`" + `readlink` + "`" + ` 之間鎖可能剛被釋放（owner 的 cleanup 在同一刻 ` + "`" + `rm -f` + "`" + `）：已經不在就是「沒有鎖」，不是讀不出來。
    [ -L "$path" ] && return 2
    [ -e "$path" ] && return 2
    return 1
  fi
  [ -e "$path" ] && return 2
  return 1
}`

const lockOwnerCheck = `lock_owner_alive() {
  owner=$1
  case "$owner" in *:*) pgid=${owner%%:*}; nonce=${owner#*:} ;; *) return 1 ;; esac
  case "$nonce" in ''|*:* ) return 1 ;; esac
  case "$pgid" in ''|0|*[!0-9]*) return 1 ;; esac
  rows=$(ps -A -o pid= -o pgid= 2>/dev/null) || return 2
  members=$(printf '%s\n' "$rows" | awk -v pgid="$pgid" '
    NF == 0 { next }
    NF != 2 || $1 !~ /^[0-9]+$/ || $2 !~ /^[0-9]+$/ { bad=1; next }
    { seen=1; if ($2 == pgid) print $1 }
    END { if (bad || !seen) exit 2 }
  ') || return 2
  [ -n "$members" ] || return 1
  for member in $members; do
    # 列出來之後、查指令之前就結束的成員：ps 回非 0／空字串（macOS 夜間 #1964 因此把「已結束」判成 unknown）。
    # 行程還在卻讀不到指令才是真的不確定；已經不在了就不可能是 owner，略過。
    cmd=$(ps -ww -p "$member" -o command= 2>/dev/null) || cmd=""
    if [ -z "$cmd" ]; then kill -0 "$member" 2>/dev/null && return 2; continue; fi
    case "$cmd" in *"AM_CODEX_INSTALL_OWNER=$nonce"*) return 0 ;; esac
  done
  return 1
}`

func shellLockPath(lock string) string {
	path, ok := strings.CutPrefix(lock, "$HOME/")
	if !ok {
		return hosts.SHQuote(lock)
	}
	return `"$HOME/` + strings.NewReplacer(`\`, `\\`, `$`, `\$`, "`", "\\`", `"`, `\"`).Replace(path) + `"`
}

func LockedScript(lock, inner string) string {
	return lockedScript(lock, inner, db.NewULID())
}

func lockedScript(lockPath, command, nonce string) string {
	lock := shellLockPath(lockPath)
	inner := hosts.SHQuote(command)
	reclaim := hosts.SHQuote(lockValueCheck +
		`
` +
		lockOwnerCheck +
		`
p=$(read_lock_value "$L")
read_status=$?
if [ "$read_status" -eq 0 ]; then
  lock_owner_alive "$p"
  owner_status=$?
  if [ "$owner_status" -eq 0 ]; then echo "` +
		LockedMark +
		` pid=${p%%:*}" >&2; exit ` +
		strconv.Itoa(LockedExit) +
		`; fi
  if [ "$owner_status" -gt 1 ]; then echo "` +
		LockedMark +
		` owner probe unavailable" >&2; exit ` +
		strconv.Itoa(LockedExit) +
		`; fi
elif [ "$read_status" -gt 1 ]; then
  echo "` +
		LockedMark +
		` owner probe unavailable" >&2
  exit ` +
		strconv.Itoa(LockedExit) +
		`
fi
rm -f "$L"
ln -s "$GROUP_ID:$LOCK_NONCE" "$L" 2>/dev/null || { p=$(readlink "$L" 2>/dev/null); echo "` +
		LockedMark +
		` pid=${p%%:*}" >&2; exit ` +
		strconv.Itoa(LockedExit) +
		`; }
`)
	worker := hosts.SHQuote(`LOCK_NONCE='` +
		nonce +
		`'
L=` +
		lock +
		`
OUT=$2
PARENT_PID=$1
GROUP_ID=$(ps -p "$$" -o pgid= 2>/dev/null | tr -d '[:space:]')
[ "$GROUP_ID" = "$$" ] || { echo "Could not isolate installer process group" >&2; exit 70; }
AM_CODEX_INSTALL_OWNER=` +
		nonce +
		`
export AM_CODEX_INSTALL_OWNER
` +
		lockOwnerCheck +
		`
cleanup() {
  [ "$(readlink "$L" 2>/dev/null)" = "$GROUP_ID:$LOCK_NONCE" ] && rm -f "$L"
  kill -0 "$PARENT_PID" 2>/dev/null || rm -f "$OUT"
}
trap cleanup EXIT
trap '' HUP INT TERM
if ! ln -s "$GROUP_ID:$LOCK_NONCE" "$L" 2>/dev/null; then
  # 複數 reaper 不能在「確認舊鎖過期」後各自 unlink；後來者可能刪掉先取得的新鎖。
  # ` + "`" + `$^F` + "`" + ` 讓 flock fd 經過 exec 繼承：若 Perl reaper 被中止，檢查／替換中的 shell 仍持有同一把鎖。
  export L GROUP_ID LOCK_NONCE
  perl -e 'use Fcntl qw(:flock); $^F = 255; open my $f, ">>", $ARGV[0] or exit 70; flock($f, LOCK_EX) or exit 70; system("/bin/sh", "-c", $ARGV[1]); exit($? == -1 ? 70 : (($? & 127) ? 70 : $? >> 8));' "$L.reaper" ` +
		reclaim +
		`
  status=$?
  [ "$status" -eq 0 ] || exit "$status"
fi
AM_CODEX_INSTALL_OWNER="$LOCK_NONCE" /bin/sh -c 'trap ":" EXIT; eval "$1"' "AM_CODEX_INSTALL_OWNER=$LOCK_NONCE" ` +
		inner +
		`
`)
	return `L=` +
		lock +
		`
LOCK_NONCE='` +
		nonce +
		`'
OUT=$(mktemp "${TMPDIR:-/tmp}/am-codex-install.XXXXXX") || exit 70
umask 077
# Perl forks a child, puts it in its own process group, then execs the lock worker.
AM_CODEX_INSTALL_OWNER="$LOCK_NONCE" nohup perl -e 'my $pid = fork(); die "fork: $!" unless defined $pid; if ($pid) { waitpid($pid, 0); my $status = $?; exit(($status & 127) ? 128 + ($status & 127) : $status >> 8); } setpgrp(0, 0) or die "setpgrp: $!"; exec @ARGV or die "exec: $!";' /bin/sh -c ` +
		worker +
		` am-codex-install "$$" "$OUT" > "$OUT" 2>&1 < /dev/null &
worker_pid=$!
trap 'exit 129' HUP
trap 'exit 130' INT
trap 'exit 143' TERM
wait "$worker_pid"
status=$?
# 失敗的輸出走 stderr：遠端 ` + "`" + `ssh_exec` + "`" + ` 失敗時只帶 stderr 回來，印到 stdout 會變成 ` + "`" + `no stderr` + "`" + `（#1044）。
# 成功的輸出仍在 stdout（` + "`" + `agy_install` + "`" + ` 靠 stdout 的 AM_AGY_INSTALLED 標記）。
if [ "$status" -eq 0 ]; then cat "$OUT"; else cat "$OUT" >&2; fi
rm -f "$OUT"
exit "$status"
`
}

func probeScript(lockPath string) string {
	lock := shellLockPath(lockPath)
	return `L=` +
		lock +
		`; ` +
		lockValueCheck +
		`; ` +
		lockOwnerCheck +
		`; p=$(read_lock_value "$L"); read_status=$?; if [ "$read_status" -eq 1 ]; then echo free; elif [ "$read_status" -gt 1 ]; then echo unknown; exit 70; else lock_owner_alive "$p"; status=$?; if [ "$status" -eq 0 ]; then echo "busy ${p%%:*}"; elif [ "$status" -eq 1 ]; then echo free; else echo unknown; exit 70; fi; fi`
}

func parseProbe(out string) (bool, error) {
	if fields := strings.Fields(out); len(fields) > 0 {
		switch fields[0] {
		case "busy":
			return true, nil
		case "free":
			return false, nil
		}
	}
	return false, errors.New("看不懂安裝鎖的探測結果：" + strings.TrimSpace(out))
}

type InstallError struct {
	Locked  bool
	Message string
}

func (e *InstallError) Error() string { return e.Message }

func classifyInstallError(message string) *InstallError {
	return &InstallError{Locked: strings.Contains(message, LockedMark), Message: message}
}

func installLock(kind string) (string, bool) {
	switch kind {
	case "codex":
		return CodexInstallLock, true
	case "claude":
		return ClaudeInstallLock, true
	case "muse":
		return MuseInstallLock, true
	}
	return "", false
}

func claudeInstallCommand(target string) (string, bool) {
	v, ok := versionString(target)
	if !ok {
		return "", false
	}
	return "claude install " + v, true
}

func installCommand(kind, target string) (string, bool) {
	switch kind {
	case "codex":
		return CodexInstall, true
	case "claude":
		return claudeInstallCommand(target)
	case "muse":
		return MuseInstall, true
	}
	return "", false
}

func supportedKind(kind string) bool {
	return kind == "codex" || kind == "claude" || kind == "muse"
}

func installTimeout(kind string) time.Duration {
	if kind == "muse" {
		return installTimeoutMuse
	}
	return installTimeoutDefault
}

func tail(s string) string {
	t := strings.TrimSpace(s)
	runes := []rune(t)
	if len(runes) <= tailChars {
		return t
	}
	return "…" + string(runes[len(runes)-tailChars:])
}
