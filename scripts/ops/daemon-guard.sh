#!/bin/bash

dg_fail() {
    printf 'daemon-guard: 拒絕停 pid %s：%s\n' "$1" "$2" >&2
    return 1
}

dg_real() {
    realpath -m -- "$1" 2>/dev/null || printf '%s\n' "$1"
}

dg_lock_key() {
    local lock="$1" st dev maj min
    [ -f "$lock" ] && [ ! -L "$lock" ] || return 1
    st=$(stat -Lc '%D %i' -- "$lock" 2>/dev/null) || return 1
    set -- $st
    [ "$#" -eq 2 ] || return 1
    dev=$((16#$1))
    maj=$(( (dev >> 8) & 0xfff ))
    min=$(( (dev & 0xff) | ((dev >> 12) & 0xfff00) ))
    printf '%02x:%02x:%s\n' "$maj" "$min" "$2"
}

dg_proc_locks_holders() {
    awk -v key="$1" '$2 == "FLOCK" && $6 == key { print $5 }' /proc/locks
}

dg_fdinfo_holds() {
    awk -v pid="$1" -v key="$2" '$1 == "lock:" && $3 == "FLOCK" && $5 == "WRITE" && $6 == pid && $7 == key { found = 1 } END { exit !found }' /proc/"$1"/fdinfo/* 2>/dev/null
}

dg_lock_holders() {
    local lock="$1" pid="${2:-}" key h n=0
    if [ ! -r /proc/locks ]; then
        dg_probe_locked "$lock" || return 0
        lsof -t -- "$lock" 2>/dev/null || true
        return 0
    fi
    key=$(dg_lock_key "$lock") || return 1
    if [ -n "$pid" ] && dg_fdinfo_holds "$pid" "$key"; then
        printf '%s\n' "$pid"
        return 0
    fi
    while :; do
        h=$(dg_proc_locks_holders "$key")
        if [ -n "$h" ]; then
            printf '%s\n' "$h"
            return 0
        fi
        n=$((n + 1))
        [ "$n" -ge "${DG_LOCK_READS:-5}" ] && return 0
        sleep "${DG_LOCK_GAP:-0.2}"
    done
}

dg_probe_locked() {
    python3 -c 'import fcntl, sys
f = open(sys.argv[1], "a+")
try:
    fcntl.flock(f.fileno(), fcntl.LOCK_EX | fcntl.LOCK_NB)
except BlockingIOError:
    raise SystemExit(0)
raise SystemExit(1)' "$1"
}

dg_port_pids() {
    lsof -nP -t -iTCP:"$1" -sTCP:LISTEN 2>/dev/null | sort -un || true
}

dg_exe() {
    local p
    if [ -e "/proc/$1/exe" ]; then
        p=$(readlink "/proc/$1/exe" 2>/dev/null) || return 1
        printf '%s\n' "${p% (deleted)}"
        return 0
    fi
    return 1
}

dg_verify() {
    local pid="$1" data="$2" port="$3" explicit_data="$4" explicit_port="$5"
    shift 5
    local prod_data="${HOME:-}/.config/agents-manager" holders listeners exe want ok=0
    case "$pid" in
        '' | *[!0-9]*) dg_fail "$pid" "pid 不是數字"; return 1 ;;
    esac
    kill -0 "$pid" 2>/dev/null || { dg_fail "$pid" "行程已不存在"; return 1; }
    if [ "$data" != "$prod_data" ] && [ "$explicit_port" != 1 ]; then
        dg_fail "$pid" "資料目錄 ${data} 不是正式目錄，必須明確指定埠（AM_PORT_SWAP 或 --port）"
        return 1
    fi
    if [ "$port" != 7788 ] && [ "$explicit_data" != 1 ]; then
        dg_fail "$pid" "埠 ${port} 不是正式埠 7788，必須明確指定資料目錄（AM_DATA 或 --data-dir）"
        return 1
    fi
    holders=$(dg_lock_holders "${data}/daemon.lock" "$pid") || {
        dg_fail "$pid" "讀不到 ${data}/daemon.lock 的持有者（需要 Linux 的 /proc/locks）"
        return 1
    }
    [ "$holders" = "$pid" ] || {
        dg_fail "$pid" "${data}/daemon.lock 的實際 flock 持有者是 ${holders:-沒有人}"
        return 1
    }
    listeners=$(dg_port_pids "$port")
    if [ -n "$listeners" ] && [ "$listeners" != "$pid" ]; then
        dg_fail "$pid" "埠 ${port} 被別的行程監聽：${listeners}"
        return 1
    fi
    exe=$(dg_exe "$pid") || { dg_fail "$pid" "讀不到執行檔路徑"; return 1; }
    dg_exe_expected "$exe" "$@" || { dg_fail "$pid" "執行檔 $(dg_real "$exe") 不在預期清單內"; return 1; }
    return 0
}

dg_exe_expected() {
    local exe want dir base
    exe=$(dg_real "$1")
    shift
    for want in "$@"; do
        [ "$(dg_real "$want")" = "$exe" ] && return 0
    done
    for want in "$@"; do
        want=$(dg_real "$want")
        dir=$(dirname "$want")
        base=$(basename "$want")
        case "$exe" in
            "$dir/$base".prev-* | "$dir/$base".bak-*) return 0 ;;
        esac
    done
    return 1
}

dg_note() { printf 'daemon-guard: %s\n' "$*" >&2; }

dg_escape_ere() {
    printf '%s' "$1" | sed 's/[][(){}.+*?^$|\\]/\\&/g'
}

dg_daemon_pid_pattern() {
    local suffix='target/release/agents-managerd( serve|-go( (-|serve).*)?| --live( .*)?)$'
    local pat="^\./${suffix}"
    if [ -n "$1" ]; then
        pat="${pat}|^$(dg_escape_ere "$1")/${suffix}"
    fi
    if [ -n "${AM_GO_BIN:-}" ]; then
        pat="${pat}|^$(dg_escape_ere "${AM_GO_BIN}")( (-|serve).*)?$"
    fi
    printf '%s\n' "$pat"
}

dg_pid_count() { printf '%s\n' "$1" | awk 'NF { n++ } END { print n + 0 }'; }

dg_daemon_pids() {
    local found rows roots look=0
    while :; do
        found=$("${PGREP_BIN:-pgrep}" -f "$(dg_daemon_pid_pattern "$1")" 2>/dev/null || true)
        [ "$(dg_pid_count "$found")" -gt 1 ] || { roots=$found; break; }
        rows=$(LC_ALL=C "${PS_BIN:-ps}" -o pid= -o ppid= -o lstart= -o comm= -p "$(printf '%s\n' "$found" | paste -s -d , -)" 2>/dev/null || true)
        roots=$({ printf '%s\n' "$rows" | sed 's/^/ps /'; printf '%s\n' "$found" | sed 's/^/pid /'; } | awk '
            $1 == "ps" { parent[$2] = $3 }
            $1 == "pid" { pid[++n] = $2; matched[$2] = 1 }
            END { for (i = 1; i <= n; i++) if (!(parent[pid[i]] in matched)) print pid[i] }')
        [ "$(dg_pid_count "$roots")" -gt 1 ] || break
        look=$((look + 1))
        if [ "$look" -ge 5 ]; then
            dg_note_matches "$found" "$rows"
            break
        fi
        sleep 0.3
    done
    [ -z "$roots" ] || printf '%s\n' "$roots"
}

dg_note_matches() {
    local pid
    for pid in $1; do
        dg_note "matching daemon process: $(printf '%s\n' "$2" | awk -v pid="$pid" '
            $1 == pid { seen = 1; line = "pid=" $1 " ppid=" $2 " start=" $3 " " $4 " " $5 " " $6 " " $7 " program=" $8 }
            END { print (seen ? line : "pid=" pid " ppid=? start=? (already gone)") }')"
    done
}
